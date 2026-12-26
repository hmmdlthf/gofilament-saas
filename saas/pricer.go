package saas

import (
	"context"
	"strconv"
	"time"

	"github.com/hmmdlthf/golaravel/pkg/invoice"
)

// costsOf adds up the cost tags of lines.
func costsOf(lines []invoice.Line) LineCosts {
	var out LineCosts
	for _, l := range lines {
		if v, err := strconv.ParseInt(l.Meta[LineCost], 10, 64); err == nil {
			out.Cost += v
		}
		if v, err := strconv.ParseInt(l.Meta[LineUpstream], 10, 64); err == nil {
			out.Upstream += v
		}
	}
	return out
}

// tagCosts sets c's cost tags on l (zero tags are left off).
func tagCosts(l invoice.Line, c LineCosts) invoice.Line {
	if c.Cost == 0 && c.Upstream == 0 {
		return l
	}
	if l.Meta == nil {
		l.Meta = map[string]string{}
	}
	if c.Cost != 0 {
		l.Meta[LineCost] = strconv.FormatInt(c.Cost, 10)
	}
	if c.Upstream != 0 {
		l.Meta[LineUpstream] = strconv.FormatInt(c.Upstream, 10)
	}
	return l
}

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

// PriceFor is p as s pays it for a period starting at at: a copy with the
// amounts its partner set, or p itself. An offer s holds is not in it
// (OfferPrice).
func (b *Billing) PriceFor(ctx context.Context, s *Subscription, p *Price, at time.Time) *Price {
	p, _, _ = b.priced(ctx, s, p, at)
	return p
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
	return tagCosts(l, LineCosts{Cost: scale(amount, o.Cost, o.Amount), Upstream: scale(amount, o.Upstream, o.Amount)})
}

// scale is amount × part / whole rounded half away from zero.
func scale(amount, part, whole int64) int64 {
	n := amount * part
	if n < 0 {
		return -((-n*2 + whole) / (whole * 2))
	}
	return (n*2 + whole) / (whole * 2)
}
