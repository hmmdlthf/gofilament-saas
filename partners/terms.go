package partners

import (
	"context"
	"fmt"
	"time"
)

// Terms are a partner's own fixed rates (basis points): SetupRate on the
// setup fees of its customers' invoices, MonthlyRate on the rest. Duration
// and Months, when set, replace the program's earning window for an agent.
type Terms struct {
	SetupRate   int       `json:"setup_rate"`
	MonthlyRate int       `json:"monthly_rate"`
	Duration    Duration  `json:"duration,omitempty"`
	Months      int       `json:"months,omitempty"`
	Since       time.Time `json:"since"`
	By          string    `json:"by,omitempty"`
}

// Rate sources.
const (
	SourceFixed = "fixed"
	SourceRule  = "rule"
	SourceTier  = "tier"
)

// Rates are what a partner earns on an invoice: Setup on its setup fee and
// Monthly on the rest (basis points), or, for a flat program rule, the
// amounts in Currency.
type Rates struct {
	Source        string   `json:"source"`
	TierID        string   `json:"tier_id,omitempty"`
	Setup         int      `json:"setup"`
	Monthly       int      `json:"monthly"`
	Flat          bool     `json:"flat,omitempty"`
	SetupAmount   int64    `json:"setup_amount,omitempty"`
	MonthlyAmount int64    `json:"monthly_amount,omitempty"`
	Currency      string   `json:"currency,omitempty"`
	Duration      Duration `json:"duration,omitempty"`
	Months        int      `json:"months,omitempty"`
}

func validRate(bp int) bool { return bp >= 0 && bp <= 10000 }

// RatesAt are the rates a partner earns on a plan's invoices issued at t:
// its fixed terms, else (agents) its program's rule for the plan, else its
// tier's. An agent whose program has no rule for the plan earns nothing
// (ErrNotFound).
func (m *Manager) RatesAt(ctx context.Context, p *Partner, planID string, at time.Time) (Rates, error) {
	var prog *Program
	if p.Kind == Agent {
		prog, _ = m.programOf(ctx, p)
	}
	r, ok := m.ratesFor(ctx, p, prog, planID, at)
	if !ok {
		return r, fmt.Errorf("%w: no commission rule for the plan", ErrNotFound)
	}
	return r, nil
}

// ratesFor is RatesAt with the program the customer was referred under.
func (m *Manager) ratesFor(ctx context.Context, p *Partner, prog *Program, planID string, at time.Time) (Rates, bool) {
	tierID := p.tierAt(at)
	var setup, commission, discount int
	if t, err := m.Tier(ctx, tierID); err == nil {
		setup, commission, discount = t.ratesAt(at)
	}
	var rule *Rule
	if prog != nil {
		rule = pickRule(prog.Rules, planID, tierID)
	}
	if t := p.Terms; t != nil {
		r := Rates{Source: SourceFixed, TierID: tierID, Setup: t.SetupRate, Monthly: t.MonthlyRate,
			Duration: t.Duration, Months: t.Months}
		if r.Duration == "" {
			r.Duration = Lifetime
			if rule != nil {
				r.Duration, r.Months = rule.Duration, rule.Months
			}
		}
		return r, true
	}
	if p.Kind != Agent {
		return Rates{Source: SourceTier, TierID: tierID, Setup: setup, Monthly: discount, Duration: Lifetime}, true
	}
	if rule == nil {
		return Rates{TierID: tierID}, false
	}
	r := Rates{Source: SourceTier, TierID: tierID, Duration: rule.Duration, Months: rule.Months}
	if rule.Type == Flat {
		r.Source, r.Flat, r.MonthlyAmount, r.SetupAmount, r.Currency = SourceRule, true, rule.Amount, rule.SetupAmount, rule.Currency
		return r, true
	}
	r.Setup, r.Monthly = setup, commission
	if rule.Rate > 0 {
		r.Monthly, r.Source = rule.Rate, SourceRule
	}
	if rule.SetupRate > 0 {
		r.Setup, r.Source = rule.SetupRate, SourceRule
	}
	return r, true
}

// ratesAt are the tier's setup, commission and discount rates for invoices
// issued at t.
func (t *Tier) ratesAt(time.Time) (setup, commission, discount int) {
	return t.SetupRate, t.CommissionRate, t.Discount
}

// SetTerms gives a partner fixed rates, or with nil returns it to its
// tier's.
func (m *Manager) SetTerms(ctx context.Context, partnerID string, t *Terms, by string) (*Partner, error) {
	if t != nil {
		c := *t
		if !validRate(c.SetupRate) || !validRate(c.MonthlyRate) {
			return nil, fmt.Errorf("%w: rates are 0–100%%", ErrInvalid)
		}
		switch c.Duration {
		case "", FirstPayment, Lifetime:
			c.Months = 0
		case Recurring:
			if c.Months <= 0 {
				return nil, fmt.Errorf("%w: recurring needs a number of months", ErrInvalid)
			}
		default:
			return nil, fmt.Errorf("%w: duration %q", ErrInvalid, c.Duration)
		}
		c.Since, c.By = m.now(), by
		t = &c
	}
	return m.UpdatePartner(ctx, partnerID, by, func(p *Partner) error {
		p.Terms = t
		return nil
	})
}
