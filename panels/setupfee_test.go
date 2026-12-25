package panels_test

import (
	"context"
	"strings"
	"testing"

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
