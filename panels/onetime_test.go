package panels_test

import (
	"context"
	"strings"
	"testing"

	"github.com/golaravel/gofilament-saas/saas"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
)

func TestOneTimeAddonScreens(t *testing.T) {
	a := newApp(t)
	ctx := context.Background()
	if code, out := a.call(t, "central", "", "POST", "addons", map[string]any{"key": "reports", "name": "Reports", "currency": "USD",
		"monthly": "0", "yearly": "0", "once": "50.00", "public": true, "features_text": `{"reports": true}`}); code >= 300 {
		t.Fatalf("create: %d %s", code, out)
	}
	if _, out := a.call(t, "central", "", "GET", "addons", nil); !strings.Contains(out, "USD 50.00 once") {
		t.Errorf("the add-ons: %s", out)
	}
	plan, _ := a.b.SavePlan(ctx, &saas.Plan{Key: "lite", Name: "Lite", Public: true})
	price, _ := a.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 900, Collection: saas.CollectInvoice})
	c, _ := a.b.EnsureCustomer(ctx, saas.Customer{TenantID: "acme", Name: "Acme"})
	sub, err := a.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: price.ID})
	if err != nil {
		t.Fatal(err)
	}
	shows := func(want string) {
		t.Helper()
		if _, out := a.call(t, "app", "acme", "GET", "addon-choices", nil); !strings.Contains(out, want) {
			t.Errorf("no %s in %s", want, out)
		}
	}
	shows(`"status":"available"`)

	// it can't be switched on without paying
	for _, call := range []struct {
		path string
		data map[string]any
	}{{"addon-choices/reports/actions/add", nil}, {"billing/" + sub.ID + "/actions/manage_addons", map[string]any{"addons": []string{"reports"}}}} {
		if code, out := a.call(t, "app", "acme", "POST", call.path, call.data); code != 422 {
			t.Errorf("%s: %d %s", call.path, code, out)
		}
	}
	if s, _ := a.b.Subscription(ctx, sub.ID); len(s.Addons) != 0 {
		t.Fatalf("free add-on: %v", s.Addons)
	}

	if code, out := a.call(t, "app", "acme", "POST", "addon-choices/reports/actions/buy", nil); code != 200 {
		t.Fatalf("buy: %d %s", code, out)
	}
	shows(`"status":"to_pay"`)
	inv, err := a.b.AddonOrder(ctx, "acme", "reports")
	if err != nil || inv == nil {
		t.Fatal(err)
	}
	if _, err := a.b.Invoices().RecordPayment(invoice.ForPlatform(ctx), inv.ID, invoice.PaymentRecord{Ref: "bank", Amount: inv.AmountDue}); err != nil {
		t.Fatal(err)
	}
	shows(`"status":"owned"`)
}
