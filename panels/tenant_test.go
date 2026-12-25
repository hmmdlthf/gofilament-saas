package panels_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/golaravel/gofilament-saas/panels"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/hmmdlthf/golaravel/pkg/auth"
	"github.com/hmmdlthf/golaravel/pkg/golaravel"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
)

type shopRow struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// tenantApp is a central panel whose own Shops screen shows the billing.
func tenantApp(t *testing.T) *testApp {
	t.Helper()
	a := newApp(t)
	p := filament.NewPanel("ops").Path("/ops").TokenValidator(func(*filament.Context, string) (auth.Authenticatable, error) {
		return &filament.PanelUser{ID: "1", Login: "ops"}, nil
	})
	shops := filament.NewResource[*shopRow]("shops").RecordID(func(s *shopRow) string { return s.ID }).
		OnFind(func(_ *filament.Context, id string) (*shopRow, error) {
			return &shopRow{ID: id, Name: strings.ToUpper(id)}, nil
		})
	shops.Relations(panels.TenantTabs(a.b, panels.TenantOptions{
		Customer: func(_ context.Context, id string) (saas.Customer, error) {
			return saas.Customer{Name: strings.ToUpper(id), Email: id + "@shops.test", Currency: "usd"}, nil
		},
	})...)
	p.Resource(shops)
	r := panels.Admin(p, a.b, panels.AdminOptions{OnTenant: true})
	if r.Customers != nil || r.Subscriptions != nil || r.Invoices == nil {
		t.Fatalf("screens left on their own: %+v", r)
	}
	app := golaravel.New()
	if err := p.Register(app); err != nil {
		t.Fatal(err)
	}
	a.app = app
	return a
}

func TestTenantTabs(t *testing.T) {
	a := tenantApp(t)
	ctx := context.Background()
	pro, _ := a.b.SavePlan(ctx, &saas.Plan{Key: "pro", Name: "Pro", Public: true})
	price, err := a.b.CreatePrice(ctx, saas.Price{PlanID: pro.ID, Currency: "USD", Amount: 2900, Collection: saas.CollectInvoice})
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path string, body any, want int) string {
		t.Helper()
		code, out := a.call(t, "ops", "", method, path, body)
		if code != want {
			t.Fatalf("%s %s: %d %s", method, path, code, out)
		}
		return out
	}

	for _, gone := range []string{"customers", "subscriptions"} {
		if code, _ := a.call(t, "ops", "", "GET", gone, nil); code != 404 {
			t.Errorf("%s still has a screen: %d", gone, code)
		}
	}

	// a tenant billing doesn't know yet: empty tabs, and a plan makes its
	// billing contact from the app's own details
	call("GET", "shops/acme/relations/billing", nil, 200)
	if got := panels.TenantPlan(ctx, a.b, "acme"); got != "" {
		t.Errorf("plan before any: %q", got)
	}
	call("POST", "shops/acme/relations/subscriptions", map[string]any{"price_id": price.ID, "trial_days": "0"}, 201)
	s, err := a.b.LiveSubscription(ctx, "acme")
	if err != nil || s.Status != saas.Active {
		t.Fatalf("subscription %+v %v", s, err)
	}
	c, err := a.b.CustomerByTenant(ctx, "acme")
	if err != nil || c.Name != "ACME" || c.Email != "acme@shops.test" {
		t.Fatalf("customer %+v %v", c, err)
	}
	if got := panels.TenantPlan(ctx, a.b, "acme"); got != "Pro · Renews "+s.CurrentPeriodEnd.Format("2006-01-02") {
		t.Errorf("plan: %q", got)
	}
	// one subscription at a time
	if code, out := a.call(t, "ops", "", "POST", "shops/acme/relations/subscriptions", map[string]any{"price_id": price.ID}); code != 422 ||
		!strings.Contains(out, "already has a subscription") {
		t.Errorf("second subscription: %d %s", code, out)
	}

	// the billing contact is edited in place
	call("PUT", "shops/acme/relations/billing/"+c.ID, map[string]any{"name": "Acme Ltd", "email": "pay@acme.test", "currency": "usd"}, 200)
	if out := call("GET", "shops/acme/relations/billing", nil, 200); !strings.Contains(out, "Acme Ltd") || !strings.Contains(out, "pay@acme.test") {
		t.Errorf("billing contact: %s", out)
	}

	// the invoice, paid by bank transfer
	inv, _, _ := a.b.Invoices().Invoices(saas.InvoiceContext(ctx), invoice.Query{CustomerID: "acme"})
	if len(inv) != 1 {
		t.Fatalf("invoices %+v", inv)
	}
	if out := call("GET", "shops/acme/relations/invoices", nil, 200); !strings.Contains(out, inv[0].Number) {
		t.Errorf("invoices: %s", out)
	}

	// nothing of acme's shows or changes under another tenant
	for _, tab := range []string{"subscriptions", "invoices", "billing"} {
		if out := call("GET", "shops/globex/relations/"+tab, nil, 200); strings.Contains(out, s.ID) || strings.Contains(out, inv[0].ID) || strings.Contains(out, c.ID) {
			t.Errorf("globex shows acme's %s: %s", tab, out)
		}
	}
	for path, body := range map[string]map[string]any{
		"subscriptions/" + s.ID + "/actions/cancel":    {"when": "now"},
		"invoices/" + inv[0].ID + "/actions/mark_paid": {"reference": "X"},
	} {
		if code, _ := a.call(t, "ops", "", "POST", "shops/globex/relations/"+path, body); code < 400 {
			t.Errorf("globex ran %s", path)
		}
	}
	if code, _ := a.call(t, "ops", "", "PUT", "shops/globex/relations/billing/"+c.ID, map[string]any{"name": "Taken"}); code < 400 {
		t.Error("globex changed acme's billing contact")
	}
	if c, _ = a.b.CustomerByTenant(ctx, "acme"); c.Name != "Acme Ltd" {
		t.Errorf("customer %+v", c)
	}

	call("POST", "shops/acme/relations/invoices/"+inv[0].ID+"/actions/mark_paid", map[string]any{"reference": "BANK-1"}, 200)
	if got, _ := a.b.Invoices().Invoice(saas.InvoiceContext(ctx), inv[0].ID); got.Status != invoice.Paid {
		t.Errorf("invoice after the payment: %s", got.Status)
	}
	call("POST", "shops/acme/relations/subscriptions/"+s.ID+"/actions/cancel", map[string]any{"when": "period_end"}, 200)
	if got := panels.TenantPlan(ctx, a.b, "acme"); got != fmt.Sprintf("Pro · Ends %s", s.CurrentPeriodEnd.Format("2006-01-02")) {
		t.Errorf("plan after canceling: %q", got)
	}
}
