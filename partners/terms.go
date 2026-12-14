package partners

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/golaravel/golaravel/pkg/payment"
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
// issued at t: the last change from before t (a pending one included).
func (t *Tier) ratesAt(at time.Time) (setup, commission, discount int) {
	setup, commission, discount = t.SetupRate, t.CommissionRate, t.Discount
	changes := t.RateHistory
	if t.Pending != nil {
		changes = append(changes[:len(changes):len(changes)], *t.Pending)
	}
	if len(changes) == 0 {
		return
	}
	setup, commission, discount = changes[0].SetupRate, changes[0].CommissionRate, changes[0].Discount
	for _, c := range changes[1:] {
		if at.Before(c.From) {
			break
		}
		setup, commission, discount = c.SetupRate, c.CommissionRate, c.Discount
	}
	return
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

// tierClause is terms.tier_clause for partners on tier terms.
const tierClause = "These rates follow your tier and change with it under the tier rules."

// termsVars are the agreement variables of what a partner earns:
// terms.setup_rate, terms.monthly_rate, terms.kind (tier or fixed),
// terms.tier_clause, terms.rates_table (a Markdown table when an agent's
// rates differ by plan), and commission.rate (agents) or tier.discount
// (resellers and distributors), the monthly rate.
func (m *Manager) termsVars(ctx context.Context, p *Partner) map[string]string {
	v := map[string]string{"terms.kind": "tier", "terms.tier_clause": tierClause, "terms.rates_table": "",
		"terms.setup_rate": "", "terms.monthly_rate": ""}
	if p.Terms != nil {
		v["terms.kind"], v["terms.tier_clause"] = "fixed", ""
	}
	now := m.now()
	var prog *Program
	if p.Kind == Agent {
		prog, _ = m.programOf(ctx, p)
	}
	if r, ok := m.ratesFor(ctx, p, prog, "", now); ok && !r.Flat {
		v["terms.setup_rate"], v["terms.monthly_rate"] = pct(r.Setup), pct(r.Monthly)
		if p.Kind == Agent {
			v["commission.rate"] = pct(r.Monthly)
		} else {
			v["tier.discount"] = pct(r.Monthly)
		}
	} else if p.Kind != Agent {
		v["tier.discount"] = "0%"
	}
	if p.Kind == Agent && p.Terms == nil && prog != nil && m.billing != nil {
		v["terms.rates_table"] = m.ratesTable(ctx, p, prog, now)
	}
	return v
}

// ratesTable lists an agent's rates per plan when they differ by plan.
func (m *Manager) ratesTable(ctx context.Context, p *Partner, prog *Program, now time.Time) string {
	plans, err := m.billing.Plans(ctx)
	if err != nil {
		return ""
	}
	var rows []string
	seen := map[string]bool{}
	for _, pl := range plans {
		if pl.Archived {
			continue
		}
		r, ok := m.ratesFor(ctx, p, prog, pl.ID, now)
		if !ok {
			continue
		}
		setup, monthly := pct(r.Setup), pct(r.Monthly)
		if r.Flat {
			setup, monthly = payment.FormatMoney(r.SetupAmount, r.Currency), payment.FormatMoney(r.MonthlyAmount, r.Currency)
		}
		seen[setup+"|"+monthly] = true
		rows = append(rows, "| "+pl.Name+" | "+setup+" | "+monthly+" |")
	}
	if len(seen) < 2 {
		return ""
	}
	return "| Plan | Setup | Monthly |\n|---|---|---|\n" + strings.Join(rows, "\n")
}

// VarsMismatch lists the agreement variables staff set on a partner
// (Partner.Vars) that no longer say what it is paid.
func (m *Manager) VarsMismatch(ctx context.Context, p *Partner) []string {
	computed := m.termsVars(ctx, p)
	var out []string
	for _, k := range []string{"commission.rate", "tier.discount", "terms.setup_rate", "terms.monthly_rate"} {
		set, ok := p.Vars[k]
		if !ok || computed[k] == "" || strings.TrimSpace(set) == computed[k] {
			continue
		}
		out = append(out, fmt.Sprintf("%s: the agreement says %s, the partner is paid %s", k, set, computed[k]))
	}
	return out
}
