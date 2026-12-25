package partners_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/golaravel/gofilament-affiliates/partners"
	"github.com/hmmdlthf/golaravel/pkg/events"
)

func TestTierRateEditIsDated(t *testing.T) {
	se := newSetupEnv(t, partners.Rule{Type: partners.Percent, Duration: partners.Lifetime})
	ctx := context.Background()
	m := se.m
	var got []partners.Event
	se.ev.Listen(partners.EventTierRatesChanged, events.Listener(func(p any) error {
		got = append(got, p.(partners.Event))
		return nil
	}))
	fixed := se.activeAgent(t, "Fixed Co", "fixed@co.test")
	fixed = signed(t, m, must(m.SetTerms(ctx, fixed.ID, &partners.Terms{SetupRate: 5000, MonthlyRate: 2500}, "staff")))

	// today is 10 Jan: 30 days' notice → the change applies from 1 March
	tier := must(m.Tier(ctx, se.agent.TierID))
	tier.SetupRate = 3000
	tier = must(m.SaveTier(ctx, tier))
	if tier.SetupRate != 4000 || tier.Pending == nil || tier.Pending.SetupRate != 3000 ||
		!tier.Pending.From.Equal(time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("pending %+v (setup %d)", tier.Pending, tier.SetupRate)
	}
	if len(got) != 1 || len(got[0].Partners) != 1 || got[0].Partners[0].ID != se.agent.ID ||
		!got[0].EffectiveAt.Equal(tier.Pending.From) || got[0].Tier == nil {
		t.Fatalf("rate change event %+v", got)
	}
	before := must(m.RatesAt(ctx, se.agent, se.std.PlanID, time.Date(2026, 2, 28, 0, 0, 0, 0, time.UTC)))
	after := must(m.RatesAt(ctx, se.agent, se.std.PlanID, time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)))
	if before.Setup != 4000 || after.Setup != 3000 {
		t.Fatalf("setup before %d, after %d", before.Setup, after.Setup)
	}
	// fixed terms don't move
	if r := must(m.RatesAt(ctx, fixed, se.std.PlanID, time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC))); r.Setup != 5000 {
		t.Fatalf("fixed partner moved: %+v", r)
	}

	// a second edit before then replaces the pending one
	se.clock.add(10 * 24 * time.Hour)
	tier.SetupRate, tier.CommissionRate = 3500, 1800
	tier = must(m.SaveTier(ctx, tier))
	if tier.Pending == nil || tier.Pending.SetupRate != 3500 || tier.Pending.CommissionRate != 1800 || len(got) != 2 {
		t.Fatalf("second edit: %+v, %d events", tier.Pending, len(got))
	}
	// renaming the tier changes no rates and sends nothing
	tier.Name = "Agents"
	tier = must(m.SaveTier(ctx, tier))
	if tier.Pending == nil || tier.Pending.SetupRate != 3500 || len(got) != 2 {
		t.Fatalf("rename: %+v, %d events", tier.Pending, len(got))
	}

	// a change can be called off, and made again
	if tier = must(m.CancelRateChange(ctx, tier.ID)); tier.Pending != nil || len(tier.RateHistory) != 0 {
		t.Fatalf("cancel: %+v", tier)
	}
	tier.SetupRate, tier.CommissionRate = 3500, 1800
	tier = must(m.SaveTier(ctx, tier))
	if tier.Pending == nil || len(got) != 3 {
		t.Fatalf("made again: %+v", tier.Pending)
	}

	// invoices issued after 1 March earn the new rates
	se.clock.t = time.Date(2026, 3, 5, 9, 0, 0, 0, time.UTC)
	if _, err := m.RunDue(ctx); err != nil {
		t.Fatal(err)
	}
	tier = must(m.Tier(ctx, tier.ID))
	if tier.Pending != nil || tier.SetupRate != 3500 || tier.CommissionRate != 1800 || len(tier.RateHistory) != 2 {
		t.Fatalf("after 1 March: %+v", tier)
	}
	s := se.referred(t, "acme", se.std)
	se.payNext(t, s.ID)
	for _, c := range se.comms(partners.CommissionQuery{PartnerID: se.agent.ID}) {
		checkCom(t, c, 50000, 17500, 10000, 19300)
	}
	// rates for an invoice from before the change are still the old ones
	if r := must(m.RatesAt(ctx, se.agent, se.std.PlanID, time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC))); r.Setup != 4000 || r.Monthly != 2000 {
		t.Fatalf("history: %+v", r)
	}
}

func TestAgreementTermsVars(t *testing.T) {
	se := newSetupEnv(t, partners.Rule{Type: partners.Percent, Duration: partners.Lifetime})
	ctx := context.Background()
	m := se.m
	a := must(m.PublishAgreement(ctx, partners.Agreement{Kind: partners.Agent, Title: "Terms",
		Body: "Setup {{terms.setup_rate}}, monthly {{terms.monthly_rate}} ({{terms.kind}}). {{terms.tier_clause}}\n{{terms.rates_table}}"}))
	text := m.Render(ctx, a, se.agent)
	if !strings.Contains(text, "Setup 40%, monthly 20% (tier). These rates follow your tier") || strings.Contains(text, "| Plan") {
		t.Fatalf("tier terms: %q", text)
	}
	p := signed(t, m, must(m.SetTerms(ctx, se.agent.ID, &partners.Terms{SetupRate: 3500, MonthlyRate: 1800}, "staff")))
	if text = m.Render(ctx, a, p); !strings.Contains(text, "Setup 35%, monthly 18% (fixed). \n") {
		t.Fatalf("fixed terms: %q", text)
	}
	// a program that pays differently per plan shows a table
	p = signed(t, m, must(m.SetTerms(ctx, p.ID, nil, "staff")))
	must(m.SaveProgram(ctx, &partners.Program{ID: must(m.Programs(ctx))[0].ID, Name: "Default", Default: true, HoldDays: 30,
		Rules: []partners.Rule{{Type: partners.Percent, Duration: partners.Lifetime},
			{PlanID: se.premium.PlanID, Type: partners.Percent, Rate: 2500, SetupRate: 5000, Duration: partners.Lifetime}}}))
	text = m.Render(ctx, a, p)
	if !strings.Contains(text, "| Plan | Setup | Monthly |") || !strings.Contains(text, "| premium | 50% | 25% |") ||
		!strings.Contains(text, "| std | 40% | 20% |") {
		t.Fatalf("rates table: %q", text)
	}
}

func TestVarsMismatch(t *testing.T) {
	se := newSetupEnv(t, partners.Rule{Type: partners.Percent, Duration: partners.Lifetime})
	ctx := context.Background()
	p := must(se.m.UpdatePartner(ctx, se.agent.ID, "staff", func(p *partners.Partner) error {
		p.Vars = map[string]string{"commission.rate": "25%"}
		return nil
	}))
	got := se.m.VarsMismatch(ctx, p)
	if len(got) != 1 || got[0] != "commission.rate: the agreement says 25%, the partner is paid 20%" {
		t.Fatalf("mismatch %q", got)
	}
	p = must(se.m.UpdatePartner(ctx, p.ID, "staff", func(p *partners.Partner) error {
		p.Vars = map[string]string{"commission.rate": "20%"}
		return nil
	}))
	if got := se.m.VarsMismatch(ctx, p); len(got) != 0 {
		t.Fatalf("no mismatch expected: %q", got)
	}
}
