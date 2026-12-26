package saas

import (
	"context"
	"fmt"
	"net/http"
	"time"

	gcontext "github.com/hmmdlthf/golaravel/pkg/context"
	"github.com/hmmdlthf/golaravel/pkg/features"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
	"github.com/hmmdlthf/golaravel/pkg/payment"
)

// Payments, Invoices and Features return the managers Billing works with.
func (b *Billing) Payments() *payment.Manager  { return b.payments }
func (b *Billing) Invoices() *invoice.Manager  { return b.invoices }
func (b *Billing) Features() *features.Manager { return b.features }

// GatewayID is the default gateway (Options.GatewayID).
func (b *Billing) GatewayID() string { return b.gateway }

// IssuerID is the platform's invoice issuer.
func (b *Billing) IssuerID() string { return b.issuer }

// UseFeatures sets the features manager plans are checked against. The
// manager usually needs Billing first (Options.Plans: b.FeaturePlans()), so
// create Billing, then the manager, then call UseFeatures.
func (b *Billing) UseFeatures(m *features.Manager) { b.features = m }

// InvoiceContext scopes ctx for reading the customer invoices from
// Invoices() (they are the platform's).
func InvoiceContext(ctx context.Context) context.Context { return ictx(ctx) }

// PaymentContext scopes ctx for the platform's payments from Payments().
func PaymentContext(ctx context.Context) context.Context { return pctx(ctx) }

// InvoiceLink is a signed link to an invoice's printable page.
func (b *Billing) InvoiceLink(invoiceID string) string { return b.link("invoice", invoiceID) }

func (b *Billing) handleInvoice(c *gcontext.Context) error {
	id, ok := b.verify("invoice", c.Request.URL.Query())
	if !ok {
		return linkGone(c)
	}
	c.Response.Header().Set("Content-Type", "text/html; charset=utf-8")
	c.Response.Header().Set("Cache-Control", "private, no-store")
	if err := b.invoices.HTML(ictx(c.Context()), id, &c.Response); err != nil {
		return c.String(http.StatusNotFound, "Not found")
	}
	return nil
}

// RetryNow charges a past-due or incomplete card subscription's open
// invoice straight away, without waiting for the dunning schedule (after
// the customer says they fixed their card, say).
func (b *Billing) RetryNow(ctx context.Context, subID string) (*Subscription, error) {
	s, err := b.store.Subscription(ctx, subID)
	if err != nil {
		return nil, err
	}
	if s.Collection != CollectCard || (s.Status != PastDue && s.Status != Incomplete) || s.LatestInvoiceID == "" {
		return nil, fmt.Errorf("%w: only past-due or incomplete card subscriptions are retried", ErrStatus)
	}
	inv, err := b.invoices.Invoice(ictx(ctx), s.LatestInvoiceID)
	if err != nil {
		return nil, err
	}
	if inv.Status == invoice.Paid {
		return b.invoicePaid(ctx, inv.ID)
	}
	return b.collect(ctx, s.ID, inv)
}

// Metrics are the numbers on the super admin dashboard.
type Metrics struct {
	// MRR is monthly recurring revenue per currency: active and past-due
	// subscriptions, yearly prices divided by 12, at the offer price while
	// one runs.
	MRR      map[string]int64 `json:"mrr"`
	ByStatus map[Status]int   `json:"by_status"`
	// Churned counts subscriptions that ended or were canceled in the last
	// 30 days; New counts those started in it.
	Churned int `json:"churned"`
	New     int `json:"new"`
}

// Metrics computes the dashboard numbers. It reads every subscription, so
// cache it on large installs.
func (b *Billing) Metrics(ctx context.Context) (*Metrics, error) {
	subs, _, err := b.store.Subscriptions(ctx, SubscriptionQuery{})
	if err != nil {
		return nil, err
	}
	m := &Metrics{MRR: map[string]int64{}, ByStatus: map[Status]int{}}
	since := b.now().Add(-30 * 24 * time.Hour)
	prices := map[string]*Price{}
	for _, s := range subs {
		m.ByStatus[s.Status]++
		if s.CreatedAt.After(since) && s.Status != Incomplete {
			m.New++
		}
		if (s.Status == Canceled || s.Status == Ended) && s.EndedAt.After(since) {
			m.Churned++
		}
		if s.Status != Active && s.Status != PastDue {
			continue
		}
		p, ok := prices[s.PriceID]
		if !ok {
			if p, err = b.store.Price(ctx, s.PriceID); err != nil {
				continue
			}
			prices[s.PriceID] = p
		}
		months := int64(max(p.IntervalCount, 1))
		if p.Interval == Yearly {
			months *= 12
		}
		m.MRR[p.Currency] += (totalOf(b.PriceFor(ctx, s, p, s.CurrentPeriodStart), s.Quantity)-b.offerOff(ctx, s, p))/months + b.addonMRR(ctx, s, p)
	}
	return m, nil
}

// Month is one calendar month (UTC) of History.
type Month struct {
	Start time.Time `json:"start"`
	// New counts the subscriptions started in the month (incomplete ones
	// left out), Churned those that were canceled or ended in it.
	New     int `json:"new"`
	Churned int `json:"churned"`
	// Collected is the money of the platform's invoices paid in the month,
	// per currency in minor units, tax included.
	Collected map[string]int64 `json:"collected,omitempty"`
}

// History returns the last n months, oldest first and this one included. It
// reads every subscription and paid invoice, so cache it on large installs.
func (b *Billing) History(ctx context.Context, n int) ([]Month, error) {
	n = max(n, 1)
	now := b.now().UTC()
	out := make([]Month, n)
	for i := range out {
		out[i] = Month{Start: time.Date(now.Year(), now.Month()-time.Month(n-1-i), 1, 0, 0, 0, 0, time.UTC), Collected: map[string]int64{}}
	}
	first := out[0].Start
	at := func(t time.Time) *Month {
		t = t.UTC()
		i := (t.Year()-first.Year())*12 + int(t.Month()) - int(first.Month())
		if t.IsZero() || i < 0 || i >= n {
			return nil
		}
		return &out[i]
	}
	subs, _, err := b.store.Subscriptions(ctx, SubscriptionQuery{})
	if err != nil {
		return nil, err
	}
	for _, s := range subs {
		if m := at(s.CreatedAt); m != nil && s.Status != Incomplete {
			m.New++
		}
		if m := at(s.EndedAt); m != nil && (s.Status == Canceled || s.Status == Ended) {
			m.Churned++
		}
	}
	paid, _, err := b.invoices.Invoices(ictx(ctx), invoice.Query{IssuerID: b.IssuerID(), Kind: invoice.KindInvoice, Status: invoice.Paid})
	if err != nil {
		return nil, err
	}
	for _, inv := range paid {
		if m := at(inv.PaidAt); m != nil && inv.AmountPaid > 0 {
			m.Collected[inv.Currency] += inv.AmountPaid
		}
	}
	return out, nil
}

// PlanCount is how many live subscriptions a plan has.
type PlanCount struct {
	Plan *Plan `json:"plan"`
	Live int   `json:"live"`
}

// PlanCounts counts the live subscriptions (trials included) of every plan
// that has any, in the plans' order.
func (b *Billing) PlanCounts(ctx context.Context) ([]PlanCount, error) {
	subs, _, err := b.store.Subscriptions(ctx, SubscriptionQuery{Live: true})
	if err != nil {
		return nil, err
	}
	live := map[string]int{}
	for _, s := range subs {
		live[s.PlanID]++
	}
	plans, err := b.Plans(ctx)
	if err != nil {
		return nil, err
	}
	var out []PlanCount
	for _, p := range plans {
		if live[p.ID] > 0 {
			out = append(out, PlanCount{Plan: p, Live: live[p.ID]})
		}
	}
	return out, nil
}
