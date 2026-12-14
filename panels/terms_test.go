package panels_test

import (
	"context"
	"strings"
	"testing"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/gofilament-saas/saas"
)

func TestSetupFeeScreens(t *testing.T) {
	a := newApp(t)
	ctx := context.Background()
	plan, _ := a.b.SavePlan(ctx, &saas.Plan{Key: "pro", Name: "Pro", Public: true})
	if code, out := a.call(t, "central", "", "POST", "prices", map[string]any{"plan_id": plan.ID, "currency": "usd",
		"amount": "29.00", "setup_fee": "250.00", "interval": "month", "collection": "invoice"}); code >= 300 {
		t.Fatalf("create price: %d %s", code, out)
	}
	prices, _ := a.b.Prices(ctx, plan.ID)
	if len(prices) != 1 || prices[0].SetupFee != 25000 {
		t.Fatalf("prices %+v", prices)
	}
	if _, out := a.call(t, "central", "", "GET", "prices", nil); !strings.Contains(out, "+ USD 250.00 setup") {
		t.Fatalf("prices list: %s", out)
	}
	if code, out := a.call(t, "central", "", "POST", "prices/"+prices[0].ID+"/actions/setup_fee",
		map[string]any{"setup_fee": "300.00"}); code >= 300 {
		t.Fatalf("change setup fee: %d %s", code, out)
	}
	if p, _ := a.b.Price(ctx, prices[0].ID); p.SetupFee != 30000 {
		t.Fatalf("setup fee %d", p.SetupFee)
	}
	if _, out := a.call(t, "central", "", "GET", "plans", nil); !strings.Contains(out, "+ USD 300.00 setup") {
		t.Fatalf("plans list: %s", out)
	}
	if _, out := a.call(t, "app", "acme", "GET", "billing-plans", nil); !strings.Contains(out, `"setup_fee_label":"+ USD 300.00 setup"`) {
		t.Fatalf("customer plans: %s", out)
	}
}

func TestTermsScreens(t *testing.T) {
	a := newPartnerApp(t)
	ctx := context.Background()
	a.ok(t, "central", "", "POST", "partner-tiers", map[string]any{"kind": "agent", "name": "Bronze", "key": "bronze", "rank": "1",
		"commission_rate_pct": "20", "setup_rate_pct": "40"})
	tiers, _ := a.m.Tiers(ctx, partners.Agent)
	if len(tiers) != 1 || tiers[0].SetupRate != 4000 || tiers[0].CommissionRate != 2000 {
		t.Fatalf("tier %+v", tiers)
	}
	id := tiers[0].ID
	// an edit waits for its date; the form shows the coming rates
	a.ok(t, "central", "", "PUT", "partner-tiers/"+id, map[string]any{"kind": "agent", "name": "Bronze", "key": "bronze", "rank": "1",
		"commission_rate_pct": "20", "setup_rate_pct": "30"})
	tier, _ := a.m.Tier(ctx, id)
	if tier.SetupRate != 4000 || tier.Pending == nil || tier.Pending.SetupRate != 3000 {
		t.Fatalf("pending %+v", tier)
	}
	if _, out := a.call(t, "central", "", "GET", "partner-tiers/"+id, nil); !strings.Contains(out, `"setup_rate_pct":"30"`) ||
		!strings.Contains(out, "30% setup, 20% commission from ") {
		t.Fatalf("tier record: %s", out)
	}
	a.ok(t, "central", "", "POST", "partner-tiers/"+id+"/actions/cancel_rate_change", nil)
	if tier, _ = a.m.Tier(ctx, id); tier.Pending != nil {
		t.Fatalf("not canceled: %+v", tier.Pending)
	}

	// program rules take a setup rate
	a.ok(t, "central", "", "POST", "partner-programs", map[string]any{"name": "Standard", "default": true, "hold_days": "14",
		"rule_items": []map[string]any{{"type": "percent", "rate": "25", "setup_rate": "45", "duration": "lifetime"}}})
	progs, _ := a.m.Programs(ctx)
	if len(progs) != 1 || progs[0].Rules[0].SetupRate != 4500 || progs[0].Rules[0].Rate != 2500 {
		t.Fatalf("program %+v", progs)
	}
	if _, out := a.call(t, "central", "", "GET", "partner-programs", nil); !strings.Contains(out, "25% (45% on setup fees)") {
		t.Fatalf("programs list: %s", out)
	}

	// a partner on fixed terms
	a.ok(t, "central", "", "PUT", "partner-settings/settings", map[string]any{"join_agent": "open"})
	p, err := a.m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "Agency", Email: "me@agency.test", Country: "us"})
	if err != nil {
		t.Fatal(err)
	}
	if p, err = a.m.Approve(ctx, p.ID, partners.ApproveRequest{By: "staff"}); err != nil {
		t.Fatal(err)
	}
	if _, out := a.call(t, "central", "", "GET", "partners/"+p.ID, nil); !strings.Contains(out, "Program: 45% setup, 25% monthly") ||
		!strings.Contains(out, `"terms_fixed":false`) {
		t.Fatalf("tier terms: %s", out)
	}
	a.ok(t, "central", "", "PUT", "partners/"+p.ID, map[string]any{"terms_fixed": true, "terms_setup_rate_pct": "35",
		"terms_monthly_rate_pct": "18"})
	if p, _ = a.m.Partner(ctx, p.ID); p.Terms == nil || p.Terms.SetupRate != 3500 || p.Terms.MonthlyRate != 1800 || p.Terms.By != "pat" {
		t.Fatalf("terms %+v", p.Terms)
	}
	if _, out := a.call(t, "central", "", "GET", "partners/"+p.ID, nil); !strings.Contains(out, "Fixed: 35% setup, 18% monthly") ||
		!strings.Contains(out, `"terms_setup_rate_pct":"35"`) {
		t.Fatalf("fixed terms: %s", out)
	}
	// agreement variables that no longer match are flagged
	a.ok(t, "central", "", "PUT", "partners/"+p.ID, map[string]any{"vars_data": map[string]string{"commission.rate": "30%"}})
	if _, out := a.call(t, "central", "", "GET", "partners/"+p.ID, nil); !strings.Contains(out, "the agreement says 30%, the partner is paid 18%") {
		t.Fatalf("mismatch: %s", out)
	}
	a.ok(t, "central", "", "PUT", "partners/"+p.ID, map[string]any{"terms_fixed": false})
	if p, _ = a.m.Partner(ctx, p.ID); p.Terms != nil {
		t.Fatalf("still fixed: %+v", p.Terms)
	}
}
