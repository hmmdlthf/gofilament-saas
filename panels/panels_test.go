package panels_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golaravel/gofilament-saas/panels"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/hmmdlthf/golaravel/pkg/auth"
	"github.com/hmmdlthf/golaravel/pkg/events"
	"github.com/hmmdlthf/golaravel/pkg/features"
	"github.com/hmmdlthf/golaravel/pkg/golaravel"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
	"github.com/hmmdlthf/golaravel/pkg/invoice/proofs"
	"github.com/hmmdlthf/golaravel/pkg/payment"
	"github.com/hmmdlthf/golaravel/pkg/privacy"
)

type testApp struct {
	app  http.Handler
	b    *saas.Billing
	pay  *payment.Manager
	feat *features.Manager
}

func newApp(t *testing.T) *testApp {
	t.Helper()
	ev := events.NewDispatcher()
	reg := payment.NewRegistry()
	reg.Register(payment.TestDriver())
	pay := payment.NewManager(payment.Options{Registry: reg, BaseURL: "https://app.test", Events: ev})
	ctx := context.Background()
	_ = pay.SaveGateway(ctx, &payment.GatewayConfig{ID: "test", Driver: "test", Name: "Cards", Enabled: true,
		Settings: map[string]string{"signing_secret": "s"}})
	inv := invoice.New(invoice.Options{Events: ev})
	iss, _ := inv.SaveIssuer(ctx, &invoice.Issuer{Party: invoice.Party{Name: "Acme SaaS"}})
	pr, err := proofs.New(proofs.Options{Invoices: inv, Disk: testDisk(t), Events: ev})
	if err != nil {
		t.Fatal(err)
	}
	b, err := saas.New(saas.Options{Store: saas.NewMemoryStore(), Payments: pay, Invoices: inv, IssuerID: iss.ID,
		GatewayID: "test", Events: ev, Proofs: pr, LinkKey: []byte("k"), BaseURL: "https://app.test"})
	if err != nil {
		t.Fatal(err)
	}
	feat := features.NewInMemory(features.Options{Events: ev, Plans: b.FeaturePlans()})
	_ = feat.Register(features.Int("users.max", 1).Label("Users"), features.Bool("reports", false).Label("Reports"))
	b.UseFeatures(feat)
	user := func(*filament.Context, string) (auth.Authenticatable, error) {
		return &filament.PanelUser{ID: "1", Login: "owner"}, nil
	}
	central := filament.NewPanel("central").Path("/central").TokenValidator(user)
	panels.Admin(central, b)
	shop := filament.NewPanel("app").Path("/app").TokenValidator(user).
		Tenancy(&filament.TenantConfig{CanAccessTenant: func(*filament.Context, string) bool { return true }})
	panels.Customer(shop, b)
	app := golaravel.New()
	pay.Routes(app.Router)
	b.Routes(app.Router)
	for _, p := range []*filament.Panel{central, shop} {
		if err := p.Register(app); err != nil {
			t.Fatal(err)
		}
	}
	return &testApp{app: app, b: b, pay: pay, feat: feat}
}

func (a *testApp) call(t *testing.T, panel, tenant, method, path string, body any) (int, string) {
	t.Helper()
	var buf strings.Builder
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, "http://example.com/"+panel+"/api/resources/"+path, strings.NewReader(buf.String()))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer t")
	if tenant != "" {
		req.Header.Set("X-Tenant-ID", tenant)
	}
	rec := httptest.NewRecorder()
	a.app.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func TestAdminScreens(t *testing.T) {
	a := newApp(t)
	ctx := context.Background()
	// the plan form has a field per feature
	code, form := a.call(t, "central", "", "GET", "plans/form", nil)
	if code != 200 || !strings.Contains(form, `"name":"feature__users.max"`) || !strings.Contains(form, `"name":"feature__reports"`) {
		t.Fatalf("plan form: %d %s", code, form)
	}
	if code, out := a.call(t, "central", "", "POST", "plans", map[string]any{"name": "Pro", "key": "pro", "public": true,
		"feature__users.max": "abc"}); code != 422 || !strings.Contains(out, "feature__users.max") {
		t.Fatalf("bad feature value: %d %s", code, out)
	}
	if code, out := a.call(t, "central", "", "POST", "plans", map[string]any{"name": "Pro", "key": "pro", "public": true,
		"trial_days": "0", "feature__users.max": "20", "feature__reports": "true"}); code >= 300 {
		t.Fatalf("create plan: %d %s", code, out)
	}
	plans, _ := a.b.Plans(ctx)
	if len(plans) != 1 || fmt.Sprint(plans[0].Features["users.max"]) != "20" || plans[0].Features["reports"] != true {
		t.Fatalf("plan %+v", plans)
	}
	// the edit form is filled with the plan's feature values
	_, rec := a.call(t, "central", "", "GET", "plans/"+plans[0].ID, nil)
	if !strings.Contains(rec, `"feature__users.max":"20"`) {
		t.Fatalf("plan record: %s", rec)
	}
	if code, out := a.call(t, "central", "", "POST", "prices", map[string]any{"plan_id": plans[0].ID, "currency": "usd",
		"amount": "29.00", "interval": "month", "collection": "card", "gateway_id": "test"}); code >= 300 {
		t.Fatalf("create price: %d %s", code, out)
	}
	prices, _ := a.b.Prices(ctx, plans[0].ID)
	if len(prices) != 1 || prices[0].Amount != 2900 || prices[0].Currency != "USD" {
		t.Fatalf("prices %+v", prices)
	}
	if code, out := a.call(t, "central", "", "POST", "customers", map[string]any{"tenant_id": "acme", "name": "Acme Ltd",
		"email": "billing@acme.test"}); code >= 300 {
		t.Fatalf("create customer: %d %s", code, out)
	}
	c, _ := a.b.CustomerByTenant(ctx, "acme")
	if code, out := a.call(t, "central", "", "POST", "subscriptions", map[string]any{"customer_id": c.ID, "price_id": prices[0].ID,
		"trial_days": "7"}); code >= 300 {
		t.Fatalf("subscribe: %d %s", code, out)
	}
	s, err := a.b.LiveSubscription(ctx, "acme")
	if err != nil || s.Status != saas.Trialing {
		t.Fatalf("subscription %+v %v", s, err)
	}
	if p, _ := a.feat.Plan(privacy.WithTenantID(ctx, "acme")); p != "pro" {
		t.Fatalf("tenant plan %q", p)
	}
	_, list := a.call(t, "central", "", "GET", "subscriptions", nil)
	if !strings.Contains(list, "Acme Ltd") || !strings.Contains(list, "Trial") {
		t.Fatalf("subscriptions list: %s", list)
	}
	// cancel now from the admin screen, with who did it
	if code, out := a.call(t, "central", "", "POST", "subscriptions/"+s.ID+"/actions/cancel", map[string]any{"when": "now", "reason": "test"}); code != 200 {
		t.Fatalf("cancel: %d %s", code, out)
	}
	if s, _ = a.b.Subscription(ctx, s.ID); s.Status != saas.Canceled || !strings.Contains(s.CancelReason, "by") {
		t.Fatalf("canceled %+v", s)
	}
	// the dashboard widget computes
	if code, _ := a.call(t, "central", "", "GET", "customers", nil); code != 200 {
		t.Fatalf("customers list %d", code)
	}
}

func TestCustomerScreens(t *testing.T) {
	a := newApp(t)
	ctx := context.Background()
	pro, _ := a.b.SavePlan(ctx, &saas.Plan{Key: "pro", Name: "Pro", Public: true, Features: map[string]any{"users.max": 20}})
	basic, _ := a.b.SavePlan(ctx, &saas.Plan{Key: "basic", Name: "Basic", Public: true})
	hidden, _ := a.b.SavePlan(ctx, &saas.Plan{Key: "vip", Name: "VIP"})
	proPrice, _ := a.b.CreatePrice(ctx, saas.Price{PlanID: pro.ID, Currency: "USD", Amount: 2900})
	basicPrice, _ := a.b.CreatePrice(ctx, saas.Price{PlanID: basic.ID, Currency: "USD", Amount: 900})
	vipPrice, _ := a.b.CreatePrice(ctx, saas.Price{PlanID: hidden.ID, Currency: "USD", Amount: 1})

	_, plans := a.call(t, "app", "acme", "GET", "billing-plans", nil)
	if !strings.Contains(plans, "Pro") || !strings.Contains(plans, "Basic") || strings.Contains(plans, "VIP") {
		t.Fatalf("plans offered: %s", plans)
	}
	if code, _ := a.call(t, "app", "acme", "POST", "billing-plans/"+vipPrice.ID+"/actions/choose", nil); code == 200 {
		t.Fatal("chose a staff-only plan")
	}
	// choose basic: no card yet, so the subscription waits for one
	if code, out := a.call(t, "app", "acme", "POST", "billing-plans/"+basicPrice.ID+"/actions/choose", nil); code != 200 {
		t.Fatalf("choose: %d %s", code, out)
	}
	s, _, err := a.b.Subscriptions(ctx, saas.SubscriptionQuery{TenantID: "acme"})
	if err != nil || len(s) != 1 || s[0].Status != saas.Incomplete {
		t.Fatalf("after choosing %+v %v", s, err)
	}
	_, mine := a.call(t, "app", "acme", "GET", "billing", nil)
	if !strings.Contains(mine, "Basic") || !strings.Contains(mine, `"card_link":"https://app.test/billing/card?`) {
		t.Fatalf("my subscription: %s", mine)
	}
	// the card link saves a card, and the waiting invoice is charged
	c, _ := a.b.CustomerByTenant(ctx, "acme")
	pm, _, err := a.b.SaveCard(ctx, c.ID, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.pay.HandleWebhook(ctx, "test", httptest.NewRequest("POST", "/", nil), payment.TestWebhookBody("s", pm.GatewayRef, "pay")); err != nil {
		t.Fatal(err)
	}
	live, err := a.b.LiveSubscription(ctx, "acme")
	if err != nil || live.Status != saas.Active {
		t.Fatalf("after the card %+v %v", live, err)
	}
	// upgrade from the plans screen
	if code, out := a.call(t, "app", "acme", "POST", "billing-plans/"+proPrice.ID+"/actions/choose", nil); code != 200 {
		t.Fatalf("upgrade: %d %s", code, out)
	}
	if live, _ = a.b.LiveSubscription(ctx, "acme"); live.PriceID != proPrice.ID {
		t.Fatalf("after the upgrade %+v", live)
	}
	_, invs := a.call(t, "app", "acme", "GET", "billing-invoices", nil)
	if !strings.Contains(invs, `"status":"paid"`) || !strings.Contains(invs, `"view_link":"https://app.test/billing/invoice?`) {
		t.Fatalf("my invoices: %s", invs)
	}
	// another tenant sees nothing of acme's
	_, other := a.call(t, "app", "globex", "GET", "billing", nil)
	_, otherInv := a.call(t, "app", "globex", "GET", "billing-invoices", nil)
	if strings.Contains(other, live.ID) || strings.Contains(otherInv, "INV-") {
		t.Fatalf("globex sees acme's billing: %s %s", other, otherInv)
	}
	if code, _ := a.call(t, "app", "globex", "POST", "billing/"+live.ID+"/actions/cancel", map[string]any{"when": "period_end"}); code == 200 {
		t.Fatal("globex canceled acme's subscription")
	}
	// customers cancel at period end only, and can keep their plan
	if code, _ := a.call(t, "app", "acme", "POST", "billing/"+live.ID+"/actions/cancel", map[string]any{"when": "now"}); code != 422 {
		t.Fatalf("a customer may cancel at once: %d", code)
	}
	if code, out := a.call(t, "app", "acme", "POST", "billing/"+live.ID+"/actions/cancel", map[string]any{"when": "period_end"}); code != 200 {
		t.Fatalf("cancel: %d %s", code, out)
	}
	if live, _ = a.b.Subscription(ctx, live.ID); live.Status != saas.Active || !live.CancelAtPeriodEnd {
		t.Fatalf("a customer canceled at once: %+v", live)
	}
	if code, out := a.call(t, "app", "acme", "POST", "billing/"+live.ID+"/actions/resume", nil); code != 200 {
		t.Fatalf("resume: %d %s", code, out)
	}
	// the invoice link renders the invoice
	inv, _, _ := a.b.Invoices().Invoices(saas.InvoiceContext(ctx), invoice.Query{CustomerID: "acme"})
	rec := httptest.NewRecorder()
	a.app.ServeHTTP(rec, httptest.NewRequest("GET", strings.TrimPrefix(a.b.InvoiceLink(inv[0].ID), "https://app.test"), nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), inv[0].Number) {
		t.Fatalf("invoice page: %d", rec.Code)
	}
}

func TestTogglesFromWebForms(t *testing.T) {
	a := newApp(t)
	for i, v := range []any{true, "1", "on", "true"} {
		key := fmt.Sprintf("p%d", i)
		if code, out := a.call(t, "central", "", "POST", "plans", map[string]any{"name": key, "key": key, "public": v}); code >= 300 {
			t.Fatalf("%v: %d %s", v, code, out)
		}
	}
	plans, _ := a.b.Plans(context.Background())
	for _, p := range plans {
		if !p.Public {
			t.Errorf("plan %s isn't public", p.Key)
		}
	}
}

// A shop whose partner sets its price sees that price everywhere, and never
// what the platform keeps of it.
func TestCustomerScreensAtAPartnersPrice(t *testing.T) {
	a := newApp(t)
	ctx := context.Background()
	pro, _ := a.b.SavePlan(ctx, &saas.Plan{Key: "pro", Name: "Pro", Public: true})
	price, _ := a.b.CreatePrice(ctx, saas.Price{PlanID: pro.ID, Currency: "USD", Amount: 2500})
	a.b.UsePricer(func(_ context.Context, s *saas.Subscription, p *saas.Price, _ time.Time) (saas.PriceOverride, bool) {
		return saas.PriceOverride{Amount: 10000, Cost: 2000, Note: "Price agreed with your partner."}, s.TenantID == "acme"
	})
	if _, plans := a.call(t, "app", "acme", "GET", "billing-plans", nil); !strings.Contains(plans, "100.00") || strings.Contains(plans, "25.00") {
		t.Fatalf("plans: %s", plans)
	}
	if _, plans := a.call(t, "app", "globex", "GET", "billing-plans", nil); !strings.Contains(plans, "25.00") {
		t.Fatalf("another shop's plans: %s", plans)
	}
	c, err := a.b.EnsureCustomer(ctx, saas.Customer{TenantID: "acme", Name: "Acme", Email: "a@acme.test"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := a.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: price.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, mine := a.call(t, "app", "acme", "GET", "billing", nil); !strings.Contains(mine, "100.00") || strings.Contains(mine, "25.00") {
		t.Fatalf("subscription: %s", mine)
	}
	for _, path := range []string{"billing-invoices", "billing-invoices/" + s.LatestInvoiceID} {
		if code, out := a.call(t, "app", "acme", "GET", path, nil); code != 200 || !strings.Contains(out, "100.00") || strings.Contains(out, saas.LineCost) {
			t.Fatalf("%s: %d %s", path, code, out)
		}
	}
	// the tag itself stays on the invoice
	inv, _ := a.b.Invoices().Invoice(saas.InvoiceContext(ctx), s.LatestInvoiceID)
	if inv.Lines[0].Meta[saas.LineCost] != "2000" {
		t.Fatalf("line %+v", inv.Lines[0])
	}
}
