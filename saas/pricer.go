package saas

import (
	"context"
	"strconv"
	"time"

	"github.com/golaravel/golaravel/pkg/invoice"
)

// LineCost is the invoice line meta key holding what a line costs its
// seller (minor units, scaled like the line's amount): set on lines priced
// by a PriceFunc that names a Cost, so a reseller's share of a line is its
// net amount less its cost.
const LineCost = "cost"

// PriceOverride is what a PriceFunc bills a subscription instead of its
// price's list amounts. Amounts are per unit and period, minor units, in the
// price's currency.
type PriceOverride struct {
	// Amount replaces the price's amount.
	Amount int64
	// SetupFee replaces the price's setup fee.
	SetupFee int64
	// Cost is what one unit costs the seller (tagged on lines as LineCost);
	// 0 tags nothing.
	Cost int64
	// Note is added to the invoice's notes ("Billed on behalf of Acme").
	Note string
}

// PriceFunc decides what a subscription pays for a price for a period
// starting at at. It returns false to bill the list price.
type PriceFunc func(ctx context.Context, s *Subscription, p *Price, at time.Time) (PriceOverride, bool)

// UsePricer bills subscriptions through fn (the partner module's resellers
// who set their own prices). Gateway-run prices are never overridden.
func (b *Billing) UsePricer(fn PriceFunc) { b.pricer = fn }

// priced is p as s pays it for a period starting at at: a copy with the
// override's amounts, and the override.
func (b *Billing) priced(ctx context.Context, s *Subscription, p *Price, at time.Time) (*Price, PriceOverride, bool) {
	if b.pricer == nil || p == nil || p.Collection == CollectGateway || s.BilledTo != "" {
		return p, PriceOverride{}, false
	}
	o, ok := b.pricer(ctx, s, p, at)
	if !ok {
		return p, PriceOverride{}, false
	}
	c := *p
	c.Amount, c.SetupFee = o.Amount, o.SetupFee
	return &c, o, true
}

// priceNote is the override note of s's current price, for its invoices.
func (b *Billing) priceNote(ctx context.Context, s *Subscription) string {
	if b.pricer == nil {
		return ""
	}
	p, err := b.store.Price(ctx, s.PriceID)
	if err != nil {
		return ""
	}
	_, o, ok := b.priced(ctx, s, p, b.now())
	if !ok {
		return ""
	}
	return o.Note
}

// costLine tags l with the cost of its amount at o's cost per amount.
func costLine(l invoice.Line, amount int64, o PriceOverride, ok bool) invoice.Line {
	if !ok || o.Cost <= 0 || o.Amount <= 0 {
		return l
	}
	if l.Meta == nil {
		l.Meta = map[string]string{}
	}
	l.Meta[LineCost] = strconv.FormatInt(scale(amount, o.Cost, o.Amount), 10)
	return l
}

// scale is amount × part / whole rounded half away from zero.
func scale(amount, part, whole int64) int64 {
	n := amount * part
	if n < 0 {
		return -((-n*2 + whole) / (whole * 2))
	}
	return (n*2 + whole) / (whole * 2)
}
