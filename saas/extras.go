package saas

import (
	"context"
	"fmt"
	"net/http"
	"time"

	gcontext "github.com/golaravel/golaravel/pkg/context"
	"github.com/golaravel/golaravel/pkg/features"
	"github.com/golaravel/golaravel/pkg/invoice"
	"github.com/golaravel/golaravel/pkg/payment"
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
	// subscriptions, yearly prices divided by 12.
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
		m.MRR[p.Currency] += p.total(s.Quantity)/months + b.addonMRR(ctx, s, p)
	}
	return m, nil
}
