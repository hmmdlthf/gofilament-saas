package partners_test

import (
	"context"
	"errors"
	"testing"

	"github.com/golaravel/gofilament-affiliates/partners"
	"github.com/golaravel/gofilament-saas/saas"
)

func TestRatesAt(t *testing.T) {
	e := newEnv(t, partners.Config{Agents: true, Resellers: true})
	ctx := context.Background()
	m := e.m
	now := e.clock.now()
	must(m.SaveTier(ctx, &partners.Tier{Kind: partners.Agent, Key: "agent", Name: "Agent", Rank: 1,
		CommissionRate: 2000, SetupRate: 4000}))
	must(m.SaveTier(ctx, &partners.Tier{Kind: partners.Reseller, Key: "resell", Name: "Resell", Rank: 1,
		Discount: 1500, SetupRate: 3000}))
	other := must(e.b.SavePlan(ctx, &saas.Plan{Key: "other", Name: "Other"}))
	flat := must(e.b.SavePlan(ctx, &saas.Plan{Key: "flat", Name: "Flat"}))
	e.program(t,
		partners.Rule{Type: partners.Percent, Duration: partners.Recurring, Months: 12},
		partners.Rule{PlanID: other.ID, Type: partners.Percent, Rate: 2500, SetupRate: 3000, Duration: partners.Lifetime},
		partners.Rule{PlanID: flat.ID, Type: partners.Flat, Amount: 50000, SetupAmount: 100000, Currency: "LKR",
			Duration: partners.FirstPayment})
	agent := e.activeAgent(t, "Agency", "me@agency.test")

	check := func(name string, got partners.Rates, setup, monthly int, source string) {
		t.Helper()
		if got.Setup != setup || got.Monthly != monthly || got.Source != source {
			t.Fatalf("%s: %+v", name, got)
		}
	}
	check("tier", must(m.RatesAt(ctx, agent, e.pro.PlanID, now)), 4000, 2000, "tier")
	check("plan rule", must(m.RatesAt(ctx, agent, other.ID, now)), 3000, 2500, "rule")
	fl := must(m.RatesAt(ctx, agent, flat.ID, now))
	if !fl.Flat || fl.MonthlyAmount != 50000 || fl.SetupAmount != 100000 || fl.Currency != "LKR" || fl.Source != "rule" {
		t.Fatalf("flat rule: %+v", fl)
	}
	r := e.activeReseller(t, "Resell Ltd", "sales@resell.test", "")
	check("reseller", must(m.RatesAt(ctx, r, "", now)), 3000, 1500, "tier")

	// fixed terms beat rules and the tier, on any plan; the earning window
	// stays the program's unless the terms set one
	agent = signed(t, m, must(m.SetTerms(ctx, agent.ID, &partners.Terms{SetupRate: 3500, MonthlyRate: 1800}, "staff")))
	if agent.Terms == nil || agent.Terms.Since.IsZero() || agent.Terms.By != "staff" {
		t.Fatalf("terms %+v", agent.Terms)
	}
	for _, plan := range []string{e.pro.PlanID, other.ID, flat.ID} {
		got := must(m.RatesAt(ctx, agent, plan, now))
		check("fixed "+plan, got, 3500, 1800, "fixed")
		if got.Flat {
			t.Fatal("fixed terms paid a flat amount")
		}
	}
	if got := must(m.RatesAt(ctx, agent, e.pro.PlanID, now)); got.Duration != partners.Recurring || got.Months != 12 {
		t.Fatalf("fixed terms window: %+v", got)
	}
	// back to the tier
	agent = signed(t, m, must(m.SetTerms(ctx, agent.ID, nil, "staff")))
	check("tier again", must(m.RatesAt(ctx, agent, e.pro.PlanID, now)), 4000, 2000, "tier")

	for _, bad := range []partners.Terms{{SetupRate: -1}, {MonthlyRate: 10001}, {Duration: "weekly"}} {
		if _, err := m.SetTerms(ctx, agent.ID, &bad, "staff"); !errors.Is(err, partners.ErrInvalid) {
			t.Fatalf("terms %+v: %v", bad, err)
		}
	}
	if _, err := m.SaveTier(ctx, &partners.Tier{Kind: partners.Agent, Key: "bad", Name: "Bad", SetupRate: 10001}); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("tier setup rate: %v", err)
	}
	if _, err := m.SaveProgram(ctx, &partners.Program{Name: "Bad", Rules: []partners.Rule{{Type: partners.Percent,
		SetupRate: -5, Duration: partners.Lifetime}}}); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("rule setup rate: %v", err)
	}
}
