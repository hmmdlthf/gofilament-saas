package saas

import (
	"context"
	"errors"
	"strconv"

	"github.com/hmmdlthf/golaravel/pkg/invoice"
	"github.com/hmmdlthf/golaravel/pkg/payment"
)

// startGateway opens the gateway subscription for s (or, for a plan change,
// a replacement that takes over once the customer finishes its checkout).
func (b *Billing) startGateway(ctx context.Context, s *Subscription, c *Customer, price *Price, plan *Plan,
	successURL, cancelURL string, change bool, qty ...int) (*Subscription, error) {
	q := s.Quantity
	if len(qty) > 0 && qty[0] > 0 {
		q = qty[0]
	}
	interval := payment.Month
	if price.Interval == Yearly {
		interval = payment.Year
	}
	ps, err := b.payments.Subscribe(pctx(ctx), payment.Pick(price.GatewayID, b.gateway), payment.SubscriptionRequest{
		Reference: s.ID, Amount: totalOf(price, q), Currency: price.Currency, Interval: interval,
		IntervalCount: max(price.IntervalCount, 1), Description: plan.Name, CustomerRef: c.ID,
		Customer:   payment.Customer{FirstName: c.Name, Email: c.Email},
		SuccessURL: successURL, CancelURL: cancelURL,
		Metadata: map[string]string{"saas_subscription": s.ID, "saas_price": price.ID, "saas_quantity": strconv.Itoa(q)}})
	if err != nil {
		return nil, err
	}
	checkout := b.payments.URL(ps.ID + "/pay")
	return b.change(ctx, s.ID, "checkout", func(s *Subscription) error {
		s.CheckoutURL = checkout
		if change {
			s.PendingPriceID, s.PendingQuantity, s.PendingPaymentSubID = price.ID, q, ps.ID
		} else {
			s.PaymentSubscriptionID = ps.ID
		}
		return nil
	})
}

// subscribeEvents listens for what the payment and invoice managers report.
func (b *Billing) subscribeEvents() {
	bg := context.Background()
	b.listen("payment.paid", func(p any) error {
		if e, ok := p.(payment.StatusEvent); ok && e.Payment != nil {
			b.onPayment(bg, e.Payment)
		}
		return nil
	})
	b.listen("payment.failed", func(p any) error {
		if e, ok := p.(payment.StatusEvent); ok && e.Payment != nil {
			b.onPayment(bg, e.Payment)
		}
		return nil
	})
	b.listen("payment_method.active", func(p any) error {
		if e, ok := p.(payment.MethodEvent); ok && e.Method != nil {
			b.onCard(bg, e.Method)
		}
		return nil
	})
	b.listen(payment.EventSubscriptionRenewed, func(p any) error {
		if e, ok := p.(payment.SubscriptionEvent); ok && e.Subscription != nil {
			b.onGatewayRenewal(bg, e.Subscription, e.Payment)
		}
		return nil
	})
	b.listen(payment.EventSubscriptionUpdated, func(p any) error {
		if e, ok := p.(payment.SubscriptionEvent); ok && e.Subscription != nil {
			b.onGatewayStatus(bg, e.Subscription)
		}
		return nil
	})
	b.listen(invoice.EventVoided, func(p any) error {
		if e, ok := p.(invoice.Event); ok && e.Invoice != nil && e.Invoice.Meta["saas_customer"] != "" {
			if err := errors.Join(b.setupVoided(bg, e.Invoice), b.creditVoided(bg, e.Invoice)); err != nil {
				b.log.Error("saas: invoice voided", "invoice", e.Invoice.ID, "error", err)
			}
		}
		return nil
	})
	b.listen(invoice.EventPaid, func(p any) error {
		if e, ok := p.(invoice.Event); ok && e.Invoice != nil &&
			(e.Invoice.Meta["saas_subscription"] != "" || e.Invoice.Meta[metaAddon] != "") {
			if _, err := b.invoicePaid(bg, e.Invoice.ID); err != nil {
				b.log.Error("saas: invoice paid", "invoice", e.Invoice.ID, "error", err)
			}
		}
		return nil
	})
}

// onPayment settles an invoice paid (or not) through a charge or a pay link.
func (b *Billing) onPayment(ctx context.Context, p *payment.Payment) {
	invID := p.Metadata["saas_invoice"]
	if invID == "" {
		return
	}
	inv, err := b.invoices.Invoice(ictx(ctx), invID)
	if err != nil {
		return
	}
	if p.Status.Successful() {
		amount := min(p.Amount, inv.AmountDue)
		if amount > 0 {
			if _, err := b.invoices.RecordPayment(ictx(ctx), inv.ID, invoice.PaymentRecord{Ref: p.ID, Amount: amount,
				Method: p.Driver}); err != nil && !errors.Is(err, invoice.ErrStatus) {
				b.log.Error("saas: recording a payment", "invoice", inv.ID, "payment", p.ID, "error", err)
				return
			}
		}
		if _, err := b.invoicePaid(ctx, inv.ID); err != nil {
			b.log.Error("saas: invoice paid", "invoice", inv.ID, "error", err)
		}
		return
	}
	if sub := p.Metadata["saas_subscription"]; sub != "" && p.PaymentMethodID != "" {
		// a charge that failed after a delay (a webhook); a failure seen at
		// once was handled by collect, and paymentFailed ignores repeats
		if _, err := b.paymentFailedBy(ctx, sub, payment.Pick(p.FailureReason, "The card was declined"), p.ID); err != nil {
			b.log.Error("saas: payment failed", "subscription", sub, "error", err)
		}
	}
}

// onCard makes a newly saved card the customer's, and charges what is
// waiting for it.
func (b *Billing) onCard(ctx context.Context, pm *payment.PaymentMethod) {
	cid := payment.Pick(pm.Metadata["saas_customer"], pm.CustomerRef)
	c, err := b.store.Customer(ctx, cid)
	if err != nil {
		return
	}
	if _, err := b.UpdateCustomer(ctx, c.ID, func(c *Customer) error {
		c.PaymentMethodID = pm.ID
		return nil
	}); err != nil {
		b.log.Error("saas: saving the card", "customer", c.ID, "error", err)
		return
	}
	subs, _, _ := b.store.Subscriptions(ctx, SubscriptionQuery{CustomerID: c.ID})
	for _, s := range subs {
		if s.Collection != CollectCard || (s.Status != Incomplete && s.Status != PastDue) || s.LatestInvoiceID == "" {
			continue
		}
		inv, err := b.invoices.Invoice(ictx(ctx), s.LatestInvoiceID)
		if err != nil || inv.Status != invoice.Open {
			continue
		}
		if _, err := b.collect(ctx, s.ID, inv); err != nil {
			b.log.Error("saas: charging after a card was saved", "subscription", s.ID, "error", err)
		}
	}
}

// onGatewayRenewal records a gateway-run period as a paid invoice.
func (b *Billing) onGatewayRenewal(ctx context.Context, ps *payment.Subscription, p *payment.Payment) {
	if p == nil || !p.Status.Successful() {
		return
	}
	s, err := b.store.SubscriptionByPaymentSub(ctx, ps.ID)
	if err != nil || s.Meta["renewal_payment"] == p.ID {
		return // not ours, or a repeated notification
	}
	c, err := b.store.Customer(ctx, s.CustomerID)
	if err != nil {
		return
	}
	switching := ps.ID == s.PendingPaymentSubID
	priceID, qty := s.PriceID, s.Quantity
	if switching {
		priceID, qty = s.PendingPriceID, max(s.PendingQuantity, 1)
	}
	price, err := b.store.Price(ctx, priceID)
	if err != nil {
		return
	}
	plan, err := b.store.Plan(ctx, price.PlanID)
	if err != nil {
		return
	}
	now := b.now()
	from := s.CurrentPeriodEnd
	if switching || s.Status == Incomplete || from.IsZero() {
		from = now // a new subscription starts its periods now
	}
	to := advance(from, price)
	inv, err := b.periodInvoice(ctx, s, c, price, plan, qty, from, to, nil)
	if err != nil {
		b.log.Error("saas: invoicing a gateway renewal", "subscription", s.ID, "error", err)
		return
	}
	if inv.Status != invoice.Paid {
		if _, err := b.invoices.RecordPayment(ictx(ctx), inv.ID, invoice.PaymentRecord{Ref: p.ID,
			Amount: min(p.Amount, inv.AmountDue), Method: p.Driver}); err != nil && !errors.Is(err, invoice.ErrStatus) {
			b.log.Error("saas: recording a gateway renewal", "invoice", inv.ID, "error", err)
		}
	}
	oldPaymentSub := ""
	s, err = b.change(ctx, s.ID, "renewed", func(s *Subscription) error {
		if s.LatestInvoiceID == inv.ID || s.Meta["renewal_payment"] == p.ID {
			return nil // seen already
		}
		if s.Meta == nil {
			s.Meta = map[string]string{}
		}
		s.Meta["renewal_payment"] = p.ID
		if switching {
			oldPaymentSub = s.PaymentSubscriptionID
			s.PaymentSubscriptionID, s.PendingPaymentSubID = ps.ID, ""
			s.PendingPriceID, s.PendingQuantity = "", 0
		}
		s.PlanID, s.PriceID, s.Quantity = plan.ID, price.ID, qty
		s.CurrentPeriodStart, s.CurrentPeriodEnd, s.LatestInvoiceID = from, to, inv.ID
		s.Status, s.CheckoutURL, s.FailedAttempts, s.LastFailure = Active, "", 0, ""
		return nil
	})
	if err != nil {
		b.log.Error("saas: gateway renewal", "subscription", s.ID, "error", err)
		return
	}
	if oldPaymentSub != "" {
		if _, err := b.payments.CancelSubscription(pctx(ctx), oldPaymentSub); err != nil {
			b.log.Warn("saas: could not cancel the replaced gateway subscription", "subscription", s.ID, "error", err)
		}
		b.dispatch(EventPlanChanged, Event{Subscription: s})
	}
	b.dispatch(EventSubscriptionRenewed, Event{Subscription: s, InvoiceID: inv.ID})
}

// onGatewayStatus follows a gateway-run subscription falling behind or
// ending.
func (b *Billing) onGatewayStatus(ctx context.Context, ps *payment.Subscription) {
	s, err := b.store.SubscriptionByPaymentSub(ctx, ps.ID)
	if err != nil {
		return
	}
	if ps.ID == s.PendingPaymentSubID {
		if ps.Status == payment.SubFailed || ps.Status == payment.SubCanceled {
			_, _ = b.change(ctx, s.ID, "change_abandoned", func(s *Subscription) error {
				s.PendingPaymentSubID, s.PendingPriceID, s.PendingQuantity, s.CheckoutURL = "", "", 0, ""
				return nil
			})
		}
		return
	}
	_, _ = b.change(ctx, s.ID, "gateway", func(s *Subscription) error {
		switch ps.Status {
		case payment.SubPastDue:
			if s.Status == Active {
				s.Status, s.LastFailure = PastDue, ps.FailureReason
				s.FailedAttempts++
			}
		case payment.SubActive:
			if s.Status == PastDue {
				s.Status, s.LastFailure = Active, ""
			}
		case payment.SubCanceled, payment.SubFailed, payment.SubCompleted:
			if s.Status.Live() || s.Status == Incomplete {
				s.Status, s.CanceledAt, s.EndedAt = Canceled, b.now(), b.now()
				s.CancelReason = payment.Pick(s.CancelReason, ps.FailureReason, "Ended at the gateway")
			}
		}
		return nil
	})
}
