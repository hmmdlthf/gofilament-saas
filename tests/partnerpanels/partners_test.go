package partnerpanels_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/hmmdlthf/golaravel/pkg/storage"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/golaravel/gofilament-affiliates/partnerpanels"
	"github.com/golaravel/gofilament-affiliates/partners"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/hmmdlthf/golaravel/pkg/auth"
	"github.com/hmmdlthf/golaravel/pkg/events"
	"github.com/hmmdlthf/golaravel/pkg/golaravel"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
	"github.com/hmmdlthf/golaravel/pkg/ledger"
	"github.com/hmmdlthf/golaravel/pkg/payment"
)

type partnerApp struct {
	app http.Handler
	m   *partners.Manager
	b   *saas.Billing
	inv *invoice.Manager
	// themes are the screens to choose a panel's look
	themes *partnerpanels.ThemeOptions
}

func newPartnerApp(t *testing.T) *partnerApp {
	t.Helper()
	ctx := context.Background()
	ev := events.NewDispatcher()
	reg := payment.NewRegistry()
	reg.Register(payment.TestDriver())
	pay := payment.NewManager(payment.Options{Registry: reg, BaseURL: "https://app.test", Events: ev})
	_ = pay.SaveGateway(ctx, &payment.GatewayConfig{ID: "test", Driver: "test", Name: "Cards", Enabled: true,
		Settings: map[string]string{"signing_secret": "s"}})
	inv := invoice.New(invoice.Options{Events: ev})
	iss, _ := inv.SaveIssuer(ctx, &invoice.Issuer{Party: invoice.Party{Name: "Acme SaaS"}})
	b, err := saas.New(saas.Options{Store: saas.NewMemoryStore(), Payments: pay, Invoices: inv, IssuerID: iss.ID,
		GatewayID: "test", Events: ev, LinkKey: []byte("k"), BaseURL: "https://app.test"})
	if err != nil {
		t.Fatal(err)
	}
	m, err := partners.New(partners.Options{Store: partners.NewMemoryStore(), Config: partners.Config{Agents: true, Resellers: true, Distributors: true},
		LinkKey: []byte("links"),
		Billing: b, Ledger: ledger.New(ledger.Options{}), Events: ev, BaseURL: "https://app.test",
		ProvisionTenant: func(_ context.Context, p *partners.Partner) (string, error) { return "org-" + p.ID, nil },
		ProvisionCustomer: func(_ context.Context, _ *partners.Partner, c partners.NewCustomer) (string, error) {
			return "cust-" + strings.Split(c.Email, "@")[0], nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	user := func(*filament.Context, string) (auth.Authenticatable, error) {
		return &filament.PanelUser{ID: "7", Login: "pat"}, nil
	}
	central := filament.NewPanel("central").Path("/central").TokenValidator(user)
	partnerpanels.PartnersAdmin(central, m)
	partnerPanel := filament.NewPanel("partner").Path("/partner").TokenValidator(user).
		Tenancy(&filament.TenantConfig{CanAccessTenant: func(*filament.Context, string) bool { return true }})
	themes := &partnerpanels.ThemeOptions{Themes: themeStore(t)}
	partnerpanels.Agent(partnerPanel, m, partnerpanels.AgentOptions{Themes: themes})
	tenancy := func() *filament.TenantConfig {
		return &filament.TenantConfig{CanAccessTenant: func(*filament.Context, string) bool { return true }}
	}
	resellerPanel := filament.NewPanel("reseller").Path("/reseller").TokenValidator(user).Tenancy(tenancy())
	partnerpanels.Reseller(resellerPanel, m, partnerpanels.AgentOptions{Themes: themes})
	customerPanel := filament.NewPanel("app").Path("/app").TokenValidator(user).Tenancy(tenancy())
	partnerpanels.CustomerPartner(customerPanel, m)
	partnerpanels.WhiteLabel(customerPanel, m, partnerpanels.WhiteLabelOptions{Themes: themes.Themes,
		OwnTheme: func(ctx *filament.Context) bool { return ctx.Tenant() != "cust-lite" }})
	partnerpanels.WhiteLabel(resellerPanel, m, partnerpanels.WhiteLabelOptions{Partners: true, Themes: themes.Themes})
	distPanel := filament.NewPanel("dist").Path("/dist").TokenValidator(user).Tenancy(tenancy())
	partnerpanels.Distributor(distPanel, m, partnerpanels.AgentOptions{Themes: themes})
	app := golaravel.New()
	m.Routes(app.Router)
	for _, p := range []*filament.Panel{central, partnerPanel, resellerPanel, customerPanel, distPanel} {
		if err := p.Register(app); err != nil {
			t.Fatal(err)
		}
	}
	return &partnerApp{app: app, m: m, b: b, inv: inv, themes: themes}
}

func (a *partnerApp) call(t *testing.T, panel, tenant, method, path string, body any) (int, string) {
	t.Helper()
	var buf strings.Builder
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, "http://example.com/"+panel+"/api/resources/"+path, strings.NewReader(buf.String()))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer t")
	req.Header.Set("User-Agent", "PanelTest/1")
	req.RemoteAddr = "198.51.100.4:5000"
	if tenant != "" {
		req.Header.Set("X-Tenant-ID", tenant)
	}
	rec := httptest.NewRecorder()
	a.app.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func (a *partnerApp) ok(t *testing.T, panel, tenant, method, path string, body any) string {
	t.Helper()
	code, out := a.call(t, panel, tenant, method, path, body)
	if code >= 300 {
		t.Fatalf("%s %s: %d %s", method, path, code, out)
	}
	return out
}

func TestPartnerScreens(t *testing.T) {
	a := newPartnerApp(t)
	ctx := context.Background()
	m := a.m

	// settings: open agent sign-up
	a.ok(t, "central", "", "PUT", "partner-settings/settings", map[string]any{"join_agent": "open", "join_reseller": "invite",
		"reapply_days": "10", "tier_review": "quarter", "downgrade_after": "3"})
	set, _ := m.Settings(ctx)
	if set.JoinMode(partners.Agent) != partners.JoinOpen || set.TierReview != "quarter" || set.ReapplyDays != 10 {
		t.Fatalf("settings %+v", set)
	}
	if code, out := a.call(t, "central", "", "PUT", "partner-settings/settings", map[string]any{"fields_json": "{"}); code != 422 ||
		!strings.Contains(out, "fields_json") {
		t.Fatalf("bad JSON: %d %s", code, out)
	}
	// tiers with criteria, a program with rules, an agreement
	a.ok(t, "central", "", "POST", "partner-tiers", map[string]any{"kind": "agent", "name": "Bronze", "key": "bronze", "rank": "1",
		"commission_rate_pct": "10"})
	a.ok(t, "central", "", "POST", "partner-tiers", map[string]any{"kind": "agent", "name": "Gold", "key": "gold", "rank": "2",
		"commission_rate_pct": "25", "criteria_items": []any{map[string]any{"metric": "revenue_12m", "min": "1000.00", "currency": "usd"},
			map[string]any{"metric": "active_customers", "min": "5"}}})
	tiers, _ := m.Tiers(ctx, partners.Agent)
	if len(tiers) != 2 || tiers[1].CommissionRate != 2500 || len(tiers[1].Criteria) != 2 || tiers[1].Criteria[0].Min != 100000 {
		t.Fatalf("tiers %+v", tiers)
	}
	if _, rec := a.call(t, "central", "", "GET", "partner-tiers/"+tiers[1].ID, nil); !strings.Contains(rec, `"min":"1000.00"`) ||
		!strings.Contains(rec, `"commission_rate_pct":"25"`) {
		t.Fatalf("tier edit data: %s", rec)
	}
	a.ok(t, "central", "", "POST", "partner-programs", map[string]any{"name": "Standard", "default": true, "hold_days": "14",
		"threshold":  map[string]any{"USD": "5000"},
		"rule_items": []any{map[string]any{"type": "percent", "rate": "20", "duration": "recurring", "months": "12"}}})
	progs, _ := m.Programs(ctx)
	if len(progs) != 1 || progs[0].Rules[0].Rate != 2000 || progs[0].Threshold["USD"] != 5000 || !progs[0].Default {
		t.Fatalf("programs %+v", progs)
	}
	if code, _ := a.call(t, "central", "", "POST", "partner-programs", map[string]any{"name": "Bad",
		"rule_items": []any{map[string]any{"type": "flat", "duration": "lifetime"}}}); code != 422 {
		t.Fatalf("flat without amount: %d", code)
	}
	a.ok(t, "central", "", "POST", "partner-agreements", map[string]any{"kind": "agent", "key": "partner", "title": "Agent terms",
		"body": "{{partner.name}} earns {{commission.rate}}."})

	// an application arrives and is approved from the queue
	p, err := m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "Agency", Email: "me@agency.test", Country: "US"})
	if err != nil {
		t.Fatal(err)
	}
	if _, list := a.call(t, "central", "", "GET", "partner-applications", nil); !strings.Contains(list, "Agency") {
		t.Fatalf("queue: %s", list)
	}
	a.ok(t, "central", "", "POST", "partner-applications/"+p.ID+"/actions/review", nil)
	a.ok(t, "central", "", "POST", "partner-applications/"+p.ID+"/actions/approve", map[string]any{"note": "welcome"})
	p, _ = m.Partner(ctx, p.ID)
	if p.Status != partners.Onboarding || p.TierID != tiers[0].ID || p.ReviewedBy != "pat" {
		t.Fatalf("approved %+v", p)
	}
	org := p.TenantID
	if _, view := a.call(t, "central", "", "GET", "partners/"+p.ID, nil); !strings.Contains(view, "Accept the partner agreement") {
		t.Fatalf("partner view: %s", view)
	}

	// the agent's own panel: program, profile, agreement, links
	if _, list := a.call(t, "partner", org, "GET", "partner-program", nil); !strings.Contains(list, "Agency") {
		t.Fatalf("my program: %s", list)
	}
	if _, list := a.call(t, "partner", "someone-else", "GET", "partner-program", nil); strings.Contains(list, "Agency") {
		t.Fatal("another tenant sees the program")
	}
	a.ok(t, "partner", org, "PUT", "partner-program/"+p.ID, map[string]any{"country": "us", "address": "1 Main St"})
	// while onboarding the dashboard opens on Getting started: each step,
	// its state and the screen it is done on
	widgetsOf := func() string {
		req := httptest.NewRequest("GET", "http://example.com/partner/api/widgets", nil)
		req.Header.Set("Authorization", "Bearer t")
		req.Header.Set("X-Tenant-ID", org)
		rec := httptest.NewRecorder()
		a.app.ServeHTTP(rec, req)
		return rec.Body.String()
	}
	if w := widgetsOf(); !strings.Contains(w, "Getting started") || !strings.Contains(w, `"url":"/partner/resources/partner-agreements"`) ||
		!strings.Contains(w, `"badge":"To do"`) || !strings.Contains(w, `"badge":"Done"`) || !strings.Contains(w, "Required steps") {
		t.Fatalf("getting started: %s", w)
	}
	_, ags := a.call(t, "partner", org, "GET", "partner-agreements", nil)
	if !strings.Contains(ags, "To accept") {
		t.Fatalf("agreements: %s", ags)
	}
	cur, _ := m.CurrentAgreements(ctx, p)
	if _, view := a.call(t, "partner", org, "GET", "partner-agreements/"+cur[0].ID, nil); !strings.Contains(view, "Agency earns 20%.") {
		t.Fatalf("rendered agreement: %s", view)
	}
	a.ok(t, "partner", org, "POST", "partner-agreements/"+cur[0].ID+"/actions/accept", nil)
	acc, _ := m.Acceptances(ctx, p.ID)
	if len(acc) != 1 || acc[0].UserID != "pat" || acc[0].IP != "198.51.100.4" || acc[0].UserAgent != "PanelTest/1" {
		t.Fatalf("acceptance %+v", *acc[0])
	}
	// staff approve the manual bank details: active
	a.ok(t, "central", "", "POST", "partners/"+p.ID+"/actions/step", map[string]any{"step": "payout_account", "done": "1"})
	if p, _ = m.Partner(ctx, p.ID); p.Status != partners.Active {
		t.Fatalf("not active: %s", p.Status)
	}
	a.ok(t, "partner", org, "POST", "referral-codes", map[string]any{"code": "agency-news", "label": "Newsletter"})
	if _, list := a.call(t, "partner", org, "GET", "referral-codes", nil); !strings.Contains(list, "https://app.test/r/agency-news") {
		t.Fatalf("codes: %s", list)
	}
	// the dashboard's share widget: the link to copy, share or scan
	req := httptest.NewRequest("GET", "http://example.com/partner/api/widgets", nil)
	req.Header.Set("Authorization", "Bearer t")
	req.Header.Set("X-Tenant-ID", org)
	rec := httptest.NewRecorder()
	a.app.ServeHTTP(rec, req)
	if w := rec.Body.String(); strings.Contains(w, "Getting started") {
		t.Fatalf("an active partner still sees Getting started: %s", w)
	}
	if w := rec.Body.String(); !strings.Contains(w, `"type":"share"`) || !strings.Contains(w, `"url":"https://app.test/r/agency-news"`) ||
		!strings.Contains(w, `"label":"Newsletter"`) || !strings.Contains(w, `"qr":["`) {
		t.Fatalf("share widget: %s", w)
	}

	// a referred customer pays; the agent sees a masked name and the commission
	c, _ := a.b.EnsureCustomer(ctx, saas.Customer{TenantID: "acme", Name: "Acme Labs", Email: "it@acme.test"})
	if _, err := m.Attribute(ctx, partners.AttributeRequest{TenantID: "acme", Code: "agency-news"}); err != nil {
		t.Fatal(err)
	}
	plan, _ := a.b.SavePlan(ctx, &saas.Plan{Key: "pro", Name: "Pro"})
	price, _ := a.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 10000, Collection: saas.CollectInvoice})
	s, err := a.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: price.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.inv.RecordPayment(invoice.ForPlatform(ctx), s.LatestInvoiceID, invoice.PaymentRecord{Ref: "b1", Amount: 10000}); err != nil {
		t.Fatal(err)
	}
	_, custs := a.call(t, "partner", org, "GET", "referred-customers", nil)
	if !strings.Contains(custs, "A*** L***") || strings.Contains(custs, "Acme Labs") || !strings.Contains(custs, "Paying") {
		t.Fatalf("customers: %s", custs)
	}
	_, mine := a.call(t, "partner", org, "GET", "partner-commissions", nil)
	if !strings.Contains(mine, "USD 20.00") {
		t.Fatalf("my commissions: %s", mine)
	}
	com, _, _ := m.Commissions(ctx, partners.CommissionQuery{PartnerID: p.ID})
	// staff approve it early and pay it out
	a.ok(t, "central", "", "POST", "partner-commissions/"+com[0].ID+"/actions/approve", nil)
	if code, _ := a.call(t, "partner", org, "POST", "partner-commissions/"+com[0].ID+"/actions/approve", nil); code == 200 {
		t.Fatal("the agent approved its own commission")
	}
	if code, out := a.call(t, "central", "", "POST", "partners/"+p.ID+"/actions/payout", map[string]any{"amount": "25.00", "currency": "USD"}); code == 200 ||
		!strings.Contains(out, "is owed") {
		t.Fatalf("overpaying: %d %s", code, out)
	}
	a.ok(t, "central", "", "POST", "partners/"+p.ID+"/actions/payout", map[string]any{"amount": "20.00", "currency": "USD", "reference": "WIRE-9"})
	if _, list := a.call(t, "partner", org, "GET", "partner-payouts", nil); !strings.Contains(list, "WIRE-9") {
		t.Fatalf("my payouts: %s", list)
	}
	if _, st := a.call(t, "partner", org, "GET", "partner-statement", nil); !strings.Contains(st, "Payout to Agency") ||
		!strings.Contains(st, "Commission approved") {
		t.Fatalf("statement: %s", st)
	}
	// another partner can't open this one's records
	r, _ := m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "Other", Email: "o@other.test"})
	r, _ = m.Approve(ctx, r.ID, partners.ApproveRequest{})
	if code, _ := a.call(t, "partner", r.TenantID, "GET", "partner-commissions/"+com[0].ID, nil); code == 200 {
		t.Fatal("another partner sees the commission")
	}
	if code, _ := a.call(t, "partner", r.TenantID, "GET", "referral-codes/agency-news", nil); code == 200 {
		t.Fatal("another partner sees the code")
	}
	// staff screens
	for _, path := range []string{"partners", "partner-invites", "partner-acceptances", "partner-commissions", "partner-payouts"} {
		if code, _ := a.call(t, "central", "", "GET", path, nil); code != 200 {
			t.Fatalf("%s: %d", path, code)
		}
	}
	a.ok(t, "central", "", "POST", "partner-invites", map[string]any{"kind": "reseller", "email": "sales@resell.test"})
	if _, list := a.call(t, "central", "", "GET", "partner-invites", nil); !strings.Contains(list, "/partners/apply/reseller?invite=") {
		t.Fatalf("invites: %s", list)
	}
	a.ok(t, "central", "", "POST", "partners/"+p.ID+"/actions/pin", map[string]any{"tier_id": tiers[1].ID, "reason": "launch", "until": "2099-01-01"})
	if p, _ = m.Partner(ctx, p.ID); p.TierID != tiers[1].ID || p.Pin == nil {
		t.Fatalf("pin %+v", p.Pin)
	}
	a.ok(t, "central", "", "POST", "partners/"+p.ID+"/actions/suspend", map[string]any{"reason": "audit"})
	if p, _ = m.Partner(ctx, p.ID); p.Status != partners.Suspended {
		t.Fatalf("suspend: %s", p.Status)
	}
}

func TestResellerScreens(t *testing.T) {
	a := newPartnerApp(t)
	ctx := context.Background()
	m := a.m
	a.ok(t, "central", "", "POST", "partner-tiers", map[string]any{"kind": "reseller", "name": "Registered", "key": "registered",
		"rank": "1", "discount_pct": "15"})
	a.ok(t, "central", "", "POST", "partner-agreements", map[string]any{"kind": "reseller", "key": "partner", "title": "Reseller terms",
		"body": "{{partner.name}} gets {{tier.discount}} off."})
	inv, _, err := m.Invite(ctx, partners.Reseller, "sales@resell.test", "Resell", "staff")
	if err != nil {
		t.Fatal(err)
	}
	r, err := m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: "Resell", Email: "sales@resell.test", Country: "GB",
		TaxID: "GB1", Invite: inv.ID})
	if err != nil {
		t.Fatal(err)
	}
	a.ok(t, "central", "", "POST", "partner-applications/"+r.ID+"/actions/approve", map[string]any{"billing_mode": "platform_bills"})
	r, _ = m.Partner(ctx, r.ID)
	org := r.TenantID
	a.ok(t, "reseller", org, "PUT", "partner-program/"+r.ID, map[string]any{"country": "GB", "address": "2 High St", "tax_id": "GB1"})
	cur, _ := m.CurrentAgreements(ctx, r)
	if _, v := a.call(t, "reseller", org, "GET", "partner-agreements/"+cur[0].ID, nil); !strings.Contains(v, "Resell gets 15% off.") {
		t.Fatalf("agreement: %s", v)
	}
	a.ok(t, "reseller", org, "POST", "partner-agreements/"+cur[0].ID+"/actions/accept", nil)
	a.ok(t, "central", "", "POST", "partners/"+r.ID+"/actions/step", map[string]any{"step": "payout_account", "done": "1"})
	if r, _ = m.Partner(ctx, r.ID); r.Status != partners.Active {
		t.Fatalf("reseller %s", r.Status)
	}

	// invite an existing customer; it accepts in its billing page
	c, _ := a.b.EnsureCustomer(ctx, saas.Customer{TenantID: "acme", Name: "Acme Labs", Email: "it@acme.test"})
	a.ok(t, "reseller", org, "POST", "customer-invitations", map[string]any{"email": "it@acme.test", "message": "Hello Acme"})
	if _, list := a.call(t, "reseller", org, "GET", "partner-customers", nil); strings.Contains(list, "Acme") {
		t.Fatal("customer visible before consent")
	}
	_, mine := a.call(t, "app", "acme", "GET", "billing-partner", nil)
	if !strings.Contains(mine, "Hello Acme") || !strings.Contains(mine, "Invitation") {
		t.Fatalf("customer sees: %s", mine)
	}
	if _, other := a.call(t, "app", "globex", "GET", "billing-partner", nil); strings.Contains(other, "Hello Acme") {
		t.Fatal("another tenant sees the invitation")
	}
	invs, _, _ := m.CustomerInvites(ctx, r.ID, 0, 0)
	if code, _ := a.call(t, "app", "globex", "POST", "billing-partner/"+invs[0].ID+"/actions/accept", nil); code == 200 {
		t.Fatal("another tenant accepted")
	}
	a.ok(t, "app", "acme", "POST", "billing-partner/"+invs[0].ID+"/actions/accept", nil)
	if _, mine = a.call(t, "app", "acme", "GET", "billing-partner", nil); !strings.Contains(mine, "Your partner") || !strings.Contains(mine, "Resell") {
		t.Fatalf("after accepting: %s", mine)
	}

	// the reseller orders for it, at list price, and earns margin
	plan, _ := a.b.SavePlan(ctx, &saas.Plan{Key: "pro", Name: "Pro"})
	price, _ := a.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 10000, Collection: saas.CollectInvoice})
	a.ok(t, "reseller", org, "POST", "partner-customers/acme/actions/order", map[string]any{"price_id": price.ID, "quantity": "1"})
	s, err := a.b.LiveSubscription(ctx, "acme")
	if err != nil || s.CustomerID != c.ID {
		t.Fatalf("ordered %+v %v", s, err)
	}
	_, list := a.call(t, "reseller", org, "GET", "partner-customers", nil)
	if !strings.Contains(list, "Acme Labs") || !strings.Contains(list, "Pro") || !strings.Contains(list, "/billing/pay?") {
		t.Fatalf("customers: %s", list)
	}
	if _, err := a.inv.RecordPayment(invoice.ForPlatform(ctx), s.LatestInvoiceID, invoice.PaymentRecord{Ref: "b", Amount: 10000}); err != nil {
		t.Fatal(err)
	}
	if _, earn := a.call(t, "reseller", org, "GET", "partner-commissions", nil); !strings.Contains(earn, "Margin") || !strings.Contains(earn, "USD 15.00") {
		t.Fatalf("earnings: %s", earn)
	}
	a.ok(t, "reseller", org, "POST", "partner-customers/acme/actions/cancel", map[string]any{"when": "period_end"})
	if s, _ = a.b.Subscription(ctx, s.ID); !s.CancelAtPeriodEnd {
		t.Fatal("not canceled")
	}
	a.ok(t, "reseller", org, "POST", "partner-customers/acme/actions/resume", nil)
	// create a new customer from the panel
	a.ok(t, "reseller", org, "POST", "partner-customers", map[string]any{"name": "Beta Co", "email": "it@beta.test", "currency": "USD"})
	if att, err := m.AttributionFor(ctx, "cust-it"); err != nil || att.PartnerID != r.ID {
		t.Fatalf("created customer %+v %v", att, err)
	}
	// another reseller can't see or touch the customer
	r2, _ := m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: "Other", Email: "o@other.test", Invite: mustInvite(t, m)})
	r2, _ = m.Approve(ctx, r2.ID, partners.ApproveRequest{})
	if code, _ := a.call(t, "reseller", r2.TenantID, "GET", "partner-customers/acme", nil); code == 200 {
		t.Fatal("another reseller sees the customer")
	}
	if code, _ := a.call(t, "reseller", r2.TenantID, "POST", "partner-customers/acme/actions/cancel", map[string]any{"when": "now"}); code == 200 {
		t.Fatal("another reseller canceled")
	}
}

func mustInvite(t *testing.T, m *partners.Manager) string {
	t.Helper()
	i, _, err := m.Invite(context.Background(), partners.Reseller, "o@other.test", "Other", "staff")
	if err != nil {
		t.Fatal(err)
	}
	return i.ID
}

// activate takes an approved partner through onboarding with the screens.
func (a *partnerApp) activate(t *testing.T, panel string, p *partners.Partner, step string) *partners.Partner {
	t.Helper()
	ctx := context.Background()
	a.ok(t, panel, p.TenantID, "PUT", "partner-program/"+p.ID, map[string]any{"country": "DE", "address": "Weg 1", "tax_id": "DE1"})
	cur, _ := a.m.CurrentAgreements(ctx, p)
	a.ok(t, panel, p.TenantID, "POST", "partner-agreements/"+cur[0].ID+"/actions/accept", nil)
	a.ok(t, "central", "", "POST", "partners/"+p.ID+"/actions/step", map[string]any{"step": step, "done": "1"})
	p, _ = a.m.Partner(ctx, p.ID)
	if p.Status != partners.Active {
		t.Fatalf("%s not active: %s", p.Name, p.Status)
	}
	return p
}

func TestPartnerBillsScreens(t *testing.T) {
	a := newPartnerApp(t)
	ctx := context.Background()
	m := a.m
	for _, k := range []string{"reseller", "distributor"} {
		a.ok(t, "central", "", "POST", "partner-tiers", map[string]any{"kind": k, "name": "Base", "key": "base", "rank": "1", "discount_pct": "20",
			"payment_terms_days": "30"})
		a.ok(t, "central", "", "POST", "partner-agreements", map[string]any{"kind": k, "key": "partner", "title": "Terms", "body": "{{partner.name}}"})
	}
	plan, _ := a.b.SavePlan(ctx, &saas.Plan{Key: "pro", Name: "Pro"})
	price, _ := a.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 10000, Collection: saas.CollectInvoice})

	// a partner-billed reseller, approved from the queue
	inv, _, _ := m.Invite(ctx, partners.Reseller, "buy@whole.test", "Whole", "staff")
	r, _ := m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: "Whole", Email: "buy@whole.test", Invite: inv.ID})
	a.ok(t, "central", "", "POST", "partner-applications/"+r.ID+"/actions/approve", map[string]any{"billing_mode": "partner_bills"})
	r, _ = m.Partner(ctx, r.ID)
	r = a.activate(t, "reseller", r, "billing")
	// staff give it a platform price list and a credit limit
	a.ok(t, "central", "", "POST", "partner-price-lists", map[string]any{"name": "Whole special", "partner_id": r.ID,
		"items_data": []any{map[string]any{"price_id": price.ID, "cost": "70.00"}}})
	if _, cost, _ := m.Cost(ctx, r, price, time.Now()); cost != 7000 {
		t.Fatalf("cost %d", cost)
	}
	a.ok(t, "central", "", "PUT", "partners/"+r.ID, map[string]any{"name": "Whole", "email": "buy@whole.test", "billing_mode": "partner_bills",
		"credit_limit_data": map[string]any{"usd": "100000"}})
	if r, _ = m.Partner(ctx, r.ID); r.CreditLimit["USD"] != 100000 {
		t.Fatalf("credit limit %+v", r.CreditLimit)
	}
	// its panel: its prices, no earnings
	_, prices := a.call(t, "reseller", r.TenantID, "GET", "my-prices", nil)
	if !strings.Contains(prices, "USD 70.00") || !strings.Contains(prices, "USD 100.00") {
		t.Fatalf("my prices: %s", prices)
	}
	a.ok(t, "reseller", r.TenantID, "PUT", "my-prices/"+price.ID, map[string]any{"price": "125.00"})
	if code, _ := a.call(t, "reseller", r.TenantID, "GET", "partner-commissions", nil); code == 200 {
		t.Fatal("a partner-billed reseller sees earnings")
	}
	a.ok(t, "reseller", r.TenantID, "PUT", "partner-program/"+r.ID, map[string]any{"country": "DE", "address": "Weg 1", "gateway_id": "test"})
	if r, _ = m.Partner(ctx, r.ID); r.GatewayID != "test" || r.Prices[price.ID] != 12500 {
		t.Fatalf("reseller settings %+v %+v", r.GatewayID, r.Prices)
	}
	// it creates a customer and orders: billed to it, the customer invoiced at its price
	a.ok(t, "reseller", r.TenantID, "POST", "partner-customers", map[string]any{"name": "Beta", "email": "it@beta.test"})
	a.ok(t, "reseller", r.TenantID, "POST", "partner-customers/cust-it/actions/order", map[string]any{"price_id": price.ID})
	if s, _ := a.b.LiveSubscription(ctx, "cust-it"); s == nil || s.BilledTo != r.ID {
		t.Fatalf("subscription %+v", s)
	}
	_, cinv := a.call(t, "reseller", r.TenantID, "GET", "customer-invoices", nil)
	if !strings.Contains(cinv, "USD 125.00") || !strings.Contains(cinv, "/partners/pay?") {
		t.Fatalf("customer invoices: %s", cinv)
	}
	if code, _ := a.call(t, "reseller", r.TenantID, "GET", "partner-statements", nil); code != 200 {
		t.Fatalf("bills: %d", code)
	}

	// a distributor with its own price list and a reseller of its own
	dinv, _, _ := m.Invite(ctx, partners.Distributor, "ops@dist.test", "Dist", "staff")
	d, _ := m.Apply(ctx, partners.Application{Kind: partners.Distributor, Name: "Dist", Email: "ops@dist.test", Invite: dinv.ID})
	a.ok(t, "central", "", "POST", "partner-applications/"+d.ID+"/actions/approve", nil)
	d, _ = m.Partner(ctx, d.ID)
	d = a.activate(t, "dist", d, "billing")
	a.ok(t, "dist", d.TenantID, "POST", "partner-price-lists", map[string]any{"name": "For my resellers",
		"items_data": []any{map[string]any{"price_id": price.ID, "cost": "85.00"}}})
	if lists, _ := m.PriceLists(ctx, d.ID); len(lists) != 1 || lists[0].Items[price.ID] != 8500 {
		t.Fatalf("distributor lists %+v", lists)
	}
	if _, platform := a.call(t, "central", "", "GET", "partner-price-lists", nil); strings.Contains(platform, "For my resellers") {
		t.Fatal("the platform screen shows a distributor's list")
	}
	a.ok(t, "dist", d.TenantID, "POST", "my-resellers", map[string]any{"email": "shop@shop.test", "name": "Shop"})
	invs, _, _ := m.Invites(ctx, partners.Filter{})
	var shopInvite *partners.Invite
	for _, i := range invs {
		if i.Email == "shop@shop.test" {
			shopInvite = i
		}
	}
	// or one that sets its own prices, which we bill
	a.ok(t, "dist", d.TenantID, "POST", "my-resellers", map[string]any{"email": "own@shop.test", "name": "Own", "billing_mode": "partner_price"})
	invs, _, _ = m.Invites(ctx, partners.Filter{})
	for _, i := range invs {
		if i.Email == "own@shop.test" && (i.Offer == nil || i.Offer.BillingMode != partners.PartnerPrice) {
			t.Fatalf("own-prices invite %+v", i)
		}
	}
	for _, path := range []string{"partner-commissions", "partner-payouts"} {
		if code, body := a.call(t, "dist", d.TenantID, "GET", path, nil); code != 200 {
			t.Fatalf("distributor %s: %d %s", path, code, body)
		}
	}
	if shopInvite == nil || shopInvite.ParentID != d.ID {
		t.Fatalf("invite %+v", shopInvite)
	}
	shop, _ := m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: "Shop", Email: "shop@shop.test", Invite: shopInvite.ID})
	if _, list := a.call(t, "dist", d.TenantID, "GET", "my-resellers", nil); !strings.Contains(list, "Shop") {
		t.Fatalf("my resellers: %s", list)
	}
	if code, _ := a.call(t, "dist", "other-org", "GET", "my-resellers/"+shop.ID, nil); code == 200 {
		t.Fatal("another org sees the reseller")
	}
	for _, path := range []string{"partner-statements", "reseller-statements"} {
		if code, _ := a.call(t, "dist", d.TenantID, "GET", path, nil); code != 200 {
			t.Fatalf("%s: %d", path, code)
		}
	}
	if code, _ := a.call(t, "central", "", "GET", "partner-statements", nil); code != 200 {
		t.Fatalf("admin statements: %d", code)
	}
	// move the reseller's customers to direct billing
	a.ok(t, "central", "", "POST", "partners/"+r.ID+"/actions/direct", nil)
	if s, _ := a.b.LiveSubscription(ctx, "cust-it"); s.BilledTo != "" {
		t.Fatal("not moved")
	}
}

func TestPartnerPaymentScreens(t *testing.T) {
	a := newPartnerApp(t)
	ctx := context.Background()
	m := a.m
	a.ok(t, "central", "", "POST", "partner-tiers", map[string]any{"kind": "reseller", "name": "Base", "key": "base", "rank": "1", "discount_pct": "20"})
	a.ok(t, "central", "", "POST", "partner-agreements", map[string]any{"kind": "reseller", "key": "partner", "title": "Terms", "body": "x"})
	inv, _, _ := m.Invite(ctx, partners.Reseller, "buy@whole.test", "Whole", "staff")
	r, _ := m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: "Whole", Email: "buy@whole.test", Invite: inv.ID})
	a.ok(t, "central", "", "POST", "partner-applications/"+r.ID+"/actions/approve", map[string]any{"billing_mode": "partner_bills"})
	r, _ = m.Partner(ctx, r.ID)
	r = a.activate(t, "reseller", r, "billing")

	// the reseller sets its own VAT
	a.ok(t, "reseller", r.TenantID, "PUT", "partner-program/"+r.ID, map[string]any{"tax_name": "VAT", "tax_rate": "20", "tax_inclusive": false})
	if r, _ = m.Partner(ctx, r.ID); r.Tax == nil || r.Tax.Rate != 2000 || r.Tax.Name != "VAT" || r.TenantID == "" {
		t.Fatalf("tax %+v tenant %q", r.Tax, r.TenantID)
	}
	if _, v := a.call(t, "reseller", r.TenantID, "GET", "partner-program/"+r.ID, nil); !strings.Contains(v, `"tax_rate":"20"`) {
		t.Fatalf("tax on the form: %s", v)
	}
	// its payment screen: card link, pay by, top-up
	_, pay := a.call(t, "reseller", r.TenantID, "GET", "partner-payment", nil)
	if !strings.Contains(pay, "By invoice") || !strings.Contains(pay, "/partners/card?") {
		t.Fatalf("payment: %s", pay)
	}
	if code, out := a.call(t, "reseller", r.TenantID, "POST", "partner-payment/"+r.ID+"/actions/payby", map[string]any{"pay_by": "card"}); code == 200 ||
		!strings.Contains(out, "save a card") {
		t.Fatalf("card without a card: %d %s", code, out)
	}
	a.ok(t, "reseller", r.TenantID, "POST", "partner-payment/"+r.ID+"/actions/payby", map[string]any{"pay_by": "prepaid"})
	a.ok(t, "reseller", r.TenantID, "POST", "partner-payment/"+r.ID+"/actions/topup", map[string]any{"amount": "500.00", "currency": "USD"})
	if _, pay = a.call(t, "reseller", r.TenantID, "GET", "partner-payment", nil); !strings.Contains(pay, "Prepaid balance") || !strings.Contains(pay, "/billing/pay?") {
		t.Fatalf("after top-up: %s", pay)
	}
	// staff record a transfer
	a.ok(t, "central", "", "POST", "partners/"+r.ID+"/actions/topup", map[string]any{"amount": "250.00", "currency": "USD", "reference": "WIRE-1"})
	if bal, _ := m.PrepaidBalance(ctx, r.ID, "USD"); bal != 25000 {
		t.Fatalf("balance %d", bal)
	}
	if _, v := a.call(t, "central", "", "GET", "partners/"+r.ID, nil); !strings.Contains(v, "Prepaid: USD 250.00") {
		t.Fatalf("admin view: %s", v)
	}
	// platform-billed resellers and other orgs don't see it
	if code, _ := a.call(t, "reseller", "other-org", "GET", "partner-payment", nil); code == 200 {
		t.Fatal("another org sees payment")
	}
}

func TestPayoutScreens(t *testing.T) {
	a := newPartnerApp(t)
	ctx := context.Background()
	m := a.m
	pay := a.b.Payments()
	a.ok(t, "central", "", "PUT", "partner-settings/settings", map[string]any{"join_agent": "open"})
	a.ok(t, "central", "", "POST", "partner-agreements", map[string]any{"kind": "agent", "key": "partner", "title": "Terms", "body": "x"})
	a.ok(t, "central", "", "POST", "partner-programs", map[string]any{"name": "P", "default": true,
		"rule_items": []any{map[string]any{"type": "percent", "rate": "25", "duration": "lifetime"}}})
	p, _ := m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "Agency", Email: "me@agency.test", Country: "US", Address: "1 St"})
	p, _ = m.Approve(ctx, p.ID, partners.ApproveRequest{})
	cur, _ := m.CurrentAgreements(ctx, p)
	a.ok(t, "partner", p.TenantID, "POST", "partner-agreements/"+cur[0].ID+"/actions/accept", nil)
	// the agent sets up payouts: the account is ready, onboarding is done
	_, acct := a.call(t, "partner", p.TenantID, "GET", "partner-payout-account", nil)
	if !strings.Contains(acct, "Not set up") {
		t.Fatalf("account: %s", acct)
	}
	a.ok(t, "partner", p.TenantID, "POST", "partner-payout-account/"+p.ID+"/actions/setup", map[string]any{"gateway_id": "test", "currency": "USD"})
	if p, _ = m.Partner(ctx, p.ID); p.Status != partners.Active || p.PayoutAccountID == "" {
		t.Fatalf("after setting up payouts: %s %q", p.Status, p.PayoutAccountID)
	}
	if _, acct = a.call(t, "partner", p.TenantID, "GET", "partner-payout-account", nil); !strings.Contains(acct, "Ready") {
		t.Fatalf("account: %s", acct)
	}
	// finishing at the gateway reloads the screen on return
	req := httptest.NewRequest("GET", "http://example.com/partner/api/schema", nil)
	req.Header.Set("Authorization", "Bearer t")
	req.Header.Set("X-Tenant-ID", p.TenantID)
	rec := httptest.NewRecorder()
	a.app.ServeHTTP(rec, req)
	if schema := rec.Body.String(); !strings.Contains(schema, `"name":"onboard","label":"Finish at the gateway"`) ||
		!regexp.MustCompile(`"name":"onboard"[^}]*"refresh_on_return":true`).MatchString(schema) {
		t.Fatalf("schema: %.3000s", schema)
	}
	// it earns 25.00, approved early
	code, _ := m.Codes(ctx, p.ID)
	c, _ := a.b.EnsureCustomer(ctx, saas.Customer{TenantID: "acme", Name: "Acme", Email: "it@acme.test"})
	if _, err := m.Attribute(ctx, partners.AttributeRequest{TenantID: "acme", Code: code[0].ID}); err != nil {
		t.Fatal(err)
	}
	plan, _ := a.b.SavePlan(ctx, &saas.Plan{Key: "pro", Name: "Pro"})
	price, _ := a.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 10000, Collection: saas.CollectInvoice})
	s, _ := a.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: price.ID})
	if _, err := a.inv.RecordPayment(invoice.ForPlatform(ctx), s.LatestInvoiceID, invoice.PaymentRecord{Ref: "b", Amount: 10000}); err != nil {
		t.Fatal(err)
	}
	com, _, _ := m.Commissions(ctx, partners.CommissionQuery{PartnerID: p.ID})
	a.ok(t, "central", "", "POST", "partner-commissions/"+com[0].ID+"/actions/approve", nil)
	// staff batch and send it
	a.ok(t, "central", "", "POST", "partner-payout-batches", map[string]any{"note": "December"})
	if code, out := a.call(t, "central", "", "POST", "partner-payout-batches", map[string]any{"note": "again"}); code != 422 ||
		!strings.Contains(out, "Nobody") {
		t.Fatalf("second batch: %d %s", code, out)
	}
	batches, _, _ := m.PayoutBatches(ctx, 1, 10)
	if _, v := a.call(t, "central", "", "GET", "partner-payout-batches/"+batches[0].ID, nil); !strings.Contains(v, "Agency: USD 25.00") {
		t.Fatalf("batch view: %s", v)
	}
	a.ok(t, "central", "", "POST", "partner-payout-batches/"+batches[0].ID+"/actions/send", nil)
	if _, list := a.call(t, "partner", p.TenantID, "GET", "partner-payouts", nil); !strings.Contains(list, "On its way") {
		t.Fatalf("payouts: %s", list)
	}
	pos, _ := m.BatchPayouts(ctx, batches[0].ID)
	po, _ := pay.Payout(payment.ForPlatform(ctx), pos[0].PaymentPayoutID)
	if _, err := pay.HandleWebhook(ctx, "test", httptest.NewRequest("POST", "/", nil), payment.TestWebhookBody("s", po.GatewayRef, "paid")); err != nil {
		t.Fatal(err)
	}
	if _, list := a.call(t, "partner", p.TenantID, "GET", "partner-payouts", nil); !strings.Contains(list, `"status_text":"Paid"`) {
		t.Fatalf("payouts after paying: %s", list)
	}
}

func TestWhiteLabelScreens(t *testing.T) {
	a := newPartnerApp(t)
	ctx := context.Background()
	m := a.m
	a.ok(t, "central", "", "POST", "partner-tiers", map[string]any{"kind": "reseller", "name": "Gold", "key": "gold", "rank": "1",
		"discount_pct": "20", "white_label": true})
	if tiers, _ := m.Tiers(ctx, partners.Reseller); !tiers[0].WhiteLabel {
		t.Fatal("tier white-label not saved")
	}
	a.ok(t, "central", "", "POST", "partner-agreements", map[string]any{"kind": "reseller", "key": "partner", "title": "Terms", "body": "x"})
	inv, _, _ := m.Invite(ctx, partners.Reseller, "ops@resell.test", "Resell", "staff")
	r, _ := m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: "Resell", Email: "ops@resell.test", Invite: inv.ID})
	a.ok(t, "central", "", "POST", "partner-applications/"+r.ID+"/actions/approve", nil)
	r, _ = m.Partner(ctx, r.ID)
	r = a.activate(t, "reseller", r, "payout_account")
	// the reseller sets its brand
	if code, out := a.call(t, "reseller", r.TenantID, "PUT", "partner-brand/"+r.ID, map[string]any{"name": "Resell Cloud", "primary_color": "blue"}); code == 200 ||
		!strings.Contains(out, "hex colour") {
		t.Fatalf("bad colour: %d %s", code, out)
	}
	a.ok(t, "reseller", r.TenantID, "PUT", "partner-brand/"+r.ID, map[string]any{"name": "Resell Cloud", "primary_color": "#E11D48",
		"logo_url": "https://cdn.resell.test/logo.png", "domain": "portal.resell.test"})
	_, view := a.call(t, "reseller", r.TenantID, "GET", "partner-brand/"+r.ID, nil)
	if !strings.Contains(view, `"_gofilament-verify.portal"`) || !strings.Contains(view, "gofilament-verify=") || !strings.Contains(view, "In use") {
		t.Fatalf("brand view: %s", view)
	}
	// its customer's panel shows its brand (schema, for web and Flutter)
	a.ok(t, "reseller", r.TenantID, "POST", "partner-customers", map[string]any{"name": "Cust", "email": "boss@cust.test"})
	schema := func(tenant string) string {
		req := httptest.NewRequest("GET", "http://example.com/app/api/schema", nil)
		req.Header.Set("Authorization", "Bearer t")
		req.Header.Set("X-Tenant-ID", tenant)
		rec := httptest.NewRecorder()
		a.app.ServeHTTP(rec, req)
		return rec.Body.String()
	}
	if s := schema("cust-boss"); !strings.Contains(s, `"brand_name":"Resell Cloud"`) || !strings.Contains(s, "cdn.resell.test/logo.png") {
		t.Fatalf("customer schema brand: %.400s", s)
	}
	if s := schema("someone-else"); strings.Contains(s, "Resell Cloud") {
		t.Fatal("another customer sees the brand")
	}
	// the reseller's own panel too
	if code, s := a.call(t, "reseller", r.TenantID, "GET", "partner-brand", nil); code != 200 || !strings.Contains(s, "Resell Cloud") {
		t.Fatalf("own panel: %d", code)
	}
	// staff block it
	a.ok(t, "central", "", "POST", "partners/"+r.ID+"/actions/block_brand", map[string]any{"reason": "trademark"})
	if s := schema("cust-boss"); strings.Contains(s, "Resell Cloud") {
		t.Fatal("blocked brand shown")
	}
	a.ok(t, "central", "", "POST", "partners/"+r.ID+"/actions/allow_brand", nil)
	// the public boot payload (login screens) uses the verified domain
	boot := func(host string) string {
		req := httptest.NewRequest("GET", "http://"+host+"/app/api/boot", nil)
		rec := httptest.NewRecorder()
		a.app.ServeHTTP(rec, req)
		return rec.Body.String()
	}
	if strings.Contains(boot("portal.resell.test"), "Resell Cloud") {
		t.Fatal("unverified domain branded")
	}
}

func TestBrandLogoUpload(t *testing.T) {
	dir := t.TempDir()
	drv, err := storage.NewLocalDriver(dir, "/storage/public")
	if err != nil {
		t.Fatal(err)
	}
	drv.SetVisibility(storage.VisibilityPublic)
	storage.RegisterDisk("public", drv)
	a := newPartnerApp(t)
	ctx := context.Background()
	m := a.m
	a.ok(t, "central", "", "PUT", "partner-settings/settings", map[string]any{"white_label_for_all": true})
	a.ok(t, "central", "", "POST", "partner-agreements", map[string]any{"kind": "reseller", "key": "partner", "title": "Terms", "body": "x"})
	inv, _, _ := m.Invite(ctx, partners.Reseller, "ops@logo.test", "Logo Co", "staff")
	r, _ := m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: "Logo Co", Email: "ops@logo.test", Invite: inv.ID})
	a.ok(t, "central", "", "POST", "partner-applications/"+r.ID+"/actions/approve", nil)
	r, _ = m.Partner(ctx, r.ID)
	r = a.activate(t, "reseller", r, "payout_account")

	upload := func(field, name string, content []byte) (int, string) {
		var body bytes.Buffer
		w := multipart.NewWriter(&body)
		fw, _ := w.CreateFormFile("file", name)
		_, _ = fw.Write(content)
		_ = w.Close()
		req := httptest.NewRequest("POST", "http://example.com/reseller/api/resources/partner-brand/uploads?field="+field, &body)
		req.Header.Set("Content-Type", w.FormDataContentType())
		req.Header.Set("Authorization", "Bearer t")
		req.Header.Set("X-Tenant-ID", r.TenantID)
		rec := httptest.NewRecorder()
		a.app.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, fmt.Sprint(out["value"])
	}
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89")
	if code, _ := upload("logo_file", "evil.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)); code != 422 {
		t.Fatalf("an SVG logo (scripts on our origin) accepted: %d", code)
	}
	code, value := upload("logo_file", "logo.png", png)
	if code != 201 || !strings.HasPrefix(value, "tmp:") {
		t.Fatalf("upload: %d %s", code, value)
	}
	a.ok(t, "reseller", r.TenantID, "PUT", "partner-brand/"+r.ID, map[string]any{"name": "Logo Cloud", "logo_file": value})
	r, _ = m.Partner(ctx, r.ID)
	if r.Brand == nil || !strings.HasPrefix(r.Brand.LogoPath, "partner-brands/") || r.Brand.LogoURL != "" {
		t.Fatalf("stored %+v", r.Brand)
	}
	if _, err := os.Stat(filepath.Join(dir, r.Brand.LogoPath)); err != nil {
		t.Fatalf("file not moved into place: %v", err)
	}
	// its customers see the uploaded logo
	a.ok(t, "reseller", r.TenantID, "POST", "partner-customers", map[string]any{"name": "Cust", "email": "boss@logo-cust.test"})
	req := httptest.NewRequest("GET", "http://example.com/app/api/schema", nil)
	req.Header.Set("Authorization", "Bearer t")
	req.Header.Set("X-Tenant-ID", "cust-boss")
	rec := httptest.NewRecorder()
	a.app.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), "/storage/public/"+r.Brand.LogoPath) {
		t.Fatalf("customer schema: %.300s", rec.Body.String())
	}
	// an address wins over the upload
	a.ok(t, "reseller", r.TenantID, "PUT", "partner-brand/"+r.ID, map[string]any{"logo_url": "https://cdn.logo.test/l.png"})
	if _, b := m.BrandForTenant(ctx, "cust-boss"); b == nil || b.LogoURL != "https://cdn.logo.test/l.png" {
		t.Fatalf("address: %+v", b)
	}

	// a custom domain comes with the DNS records to create, until it is verified
	a.ok(t, "reseller", r.TenantID, "PUT", "partner-brand/"+r.ID, map[string]any{"domain": "portal.logo.lk"})
	r, _ = m.Partner(ctx, r.ID)
	brandView := func() string {
		req := httptest.NewRequest("GET", "http://example.com/reseller/api/resources/partner-brand/"+r.ID, nil)
		req.Header.Set("Authorization", "Bearer t")
		req.Header.Set("X-Tenant-ID", r.TenantID)
		rec := httptest.NewRecorder()
		a.app.ServeHTTP(rec, req)
		return rec.Body.String()
	}
	if v := brandView(); !strings.Contains(v, "Connect portal.logo.lk") || !strings.Contains(v, `"_gofilament-verify.portal"`) || !strings.Contains(v, `"`+r.Brand.DomainToken+`"`) {
		t.Fatalf("no DNS steps: %s", v)
	}
}

// widgetsJSON is a panel's dashboard widgets as a tenant sees them.
func (a *partnerApp) widgetsJSON(t *testing.T, panel, tenant string) []map[string]any {
	t.Helper()
	req := httptest.NewRequest("GET", "http://example.com/"+panel+"/api/widgets", nil)
	req.Header.Set("Authorization", "Bearer t")
	req.Header.Set("X-Tenant-ID", tenant)
	rec := httptest.NewRecorder()
	a.app.ServeHTTP(rec, req)
	var out struct {
		Widgets []map[string]any `json:"widgets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("widgets: %v %s", err, rec.Body.String())
	}
	return out.Widgets
}

// progressItems are the items of a panel's "Next tier" widget.
func (a *partnerApp) progressItems(t *testing.T, panel, tenant string) []map[string]any {
	t.Helper()
	for _, w := range a.widgetsJSON(t, panel, tenant) {
		if w["type"] == "progress" && w["heading"] == "Next tier" {
			items, _ := w["items"].([]any)
			out := make([]map[string]any, 0, len(items))
			for _, it := range items {
				out = append(out, it.(map[string]any))
			}
			return out
		}
	}
	return nil
}

// "Next tier" shows money in major units with the currency, as its
// subtitle does, not the minor units (cents) the criteria are kept in.
func TestNextTierShowsMoneyInMajorUnits(t *testing.T) {
	a := newPartnerApp(t)
	ctx := context.Background()
	for _, tier := range []*partners.Tier{
		{Kind: partners.Agent, Key: "bronze", Name: "Bronze", Rank: 1, CommissionRate: 1000},
		{Kind: partners.Agent, Key: "gold", Name: "Gold", Rank: 2, CommissionRate: 2500, Criteria: []partners.Criterion{
			{Metric: partners.Revenue12M, Min: 100000, Currency: "USD"}, {Metric: partners.ActiveCustomers, Min: 5}}},
	} {
		if _, err := a.m.SaveTier(ctx, tier); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.m.UpdateSettings(ctx, func(s *partners.Settings) error {
		s.Join = map[partners.Kind]partners.JoinMode{partners.Agent: partners.JoinOpen}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	p, err := a.m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "Agency", Email: "me@agency.test", Country: "US"})
	if err != nil {
		t.Fatal(err)
	}
	if p, err = a.m.Approve(ctx, p.ID, partners.ApproveRequest{}); err != nil {
		t.Fatal(err)
	}
	items := a.progressItems(t, "partner", p.TenantID)
	if len(items) != 2 {
		t.Fatalf("progress items %+v", items)
	}
	if rev := items[0]; rev["max"] != 1000.0 || rev["unit"] != "USD" || rev["subtitle"] != "USD 0.00 of USD 1,000.00" {
		t.Errorf("revenue line %+v", rev)
	}
	if n := items[1]; n["max"] != 5.0 || n["unit"] != nil {
		t.Errorf("customers line %+v", n)
	}
}

// actionModal finds a row action in a panel's schema and returns its
// confirmation text.
func (a *partnerApp) actionModal(t *testing.T, panel, action string) string {
	t.Helper()
	req := httptest.NewRequest("GET", "http://example.com/"+panel+"/api/schema", nil)
	req.Header.Set("Authorization", "Bearer t")
	rec := httptest.NewRecorder()
	a.app.ServeHTTP(rec, req)
	var schema any
	if err := json.Unmarshal(rec.Body.Bytes(), &schema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	var find func(v any) (string, bool)
	find = func(v any) (string, bool) {
		switch x := v.(type) {
		case map[string]any:
			if x["name"] == action {
				if d, ok := x["modal_description"].(string); ok {
					return d, true
				}
			}
			for _, e := range x {
				if d, ok := find(e); ok {
					return d, true
				}
			}
		case []any:
			for _, e := range x {
				if d, ok := find(e); ok {
					return d, true
				}
			}
		}
		return "", false
	}
	d, ok := find(schema)
	if !ok {
		t.Fatalf("no %s action on %s", action, panel)
	}
	return d
}

// The accept dialog can't show the agreement (its text is static), so it
// says where the text is rather than "open it", which it doesn't do.
func TestAgreementAcceptDialogSaysWhereTheTextIs(t *testing.T) {
	a := newPartnerApp(t)
	if d := a.actionModal(t, "partner", "accept"); strings.Contains(d, "Open it to read it first") || !strings.Contains(d, "(View)") {
		t.Fatalf("accept dialog: %q", d)
	}
}

// The transfer dialog is the same for a direct customer, who has no
// current partner to tell.
func TestTransferAcceptDialogFitsADirectCustomer(t *testing.T) {
	a := newPartnerApp(t)
	if d := a.actionModal(t, "app", "accept_transfer"); strings.Contains(d, "current partner") || !strings.Contains(d, "next renewal") {
		t.Fatalf("accept transfer dialog: %q", d)
	}
}

// A distributor's dashboard has the partner stats and its progress to the
// next tier, as an agent's and a reseller's have; not just getting
// started, which is empty once it is active.
func TestDistributorDashboard(t *testing.T) {
	a := newPartnerApp(t)
	ctx := context.Background()
	m := a.m
	for _, tier := range []*partners.Tier{
		{Kind: partners.Distributor, Key: "distributor", Name: "Distributor", Rank: 1, Discount: 3000},
		{Kind: partners.Distributor, Key: "premier", Name: "Premier", Rank: 2, Discount: 3500,
			Criteria: []partners.Criterion{{Metric: partners.MonthsInProgram, Min: 24}}},
	} {
		if _, err := m.SaveTier(ctx, tier); err != nil {
			t.Fatal(err)
		}
	}
	a.ok(t, "central", "", "POST", "partner-agreements", map[string]any{"kind": "distributor", "key": "partner", "title": "Distribution terms",
		"body": "{{partner.name}} distributes."})
	inv, _, _ := m.Invite(ctx, partners.Distributor, "ops@dist.test", "Dist", "staff")
	d, err := m.Apply(ctx, partners.Application{Kind: partners.Distributor, Name: "Dist", Email: "ops@dist.test", Invite: inv.ID})
	if err != nil {
		t.Fatal(err)
	}
	a.ok(t, "central", "", "POST", "partner-applications/"+d.ID+"/actions/approve", nil)
	d, _ = m.Partner(ctx, d.ID)
	d = a.activate(t, "dist", d, "billing")
	ids := map[string]bool{}
	for _, w := range a.widgetsJSON(t, "dist", d.TenantID) {
		if id, _ := w["id"].(string); id != "" {
			ids[id] = true
		}
	}
	if !ids["partner-stats"] {
		t.Errorf("no partner stats on the distributor's dashboard: %v", ids)
	}
	if items := a.progressItems(t, "dist", d.TenantID); len(items) != 1 || items[0]["max"] != 24.0 {
		t.Errorf("distributor's next tier %+v", items)
	}
}

// "Finish at the gateway" brings the partner back to its payout account
// screen in its own panel, not to the app's base URL.
func TestPayoutOnboardingReturnsToThePanel(t *testing.T) {
	a := newPartnerApp(t)
	ctx := context.Background()
	m, pay := a.m, a.b.Payments()
	if _, err := m.UpdateSettings(ctx, func(s *partners.Settings) error {
		s.Join = map[partners.Kind]partners.JoinMode{partners.Agent: partners.JoinOpen}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	p, err := m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "Agency", Email: "me@agency.test", Country: "US"})
	if err != nil {
		t.Fatal(err)
	}
	if p, err = m.Approve(ctx, p.ID, partners.ApproveRequest{}); err != nil {
		t.Fatal(err)
	}
	acct, err := pay.CreatePayoutAccount(payment.ForPlatform(ctx), "test", payment.PayoutAccountRequest{
		Recipient: payment.Recipient{OwnerType: "partner", OwnerID: p.ID, Name: p.Name, Email: p.Email, Country: "US", Currency: "USD"},
		Data:      map[string]string{payment.TestScenarioKey: payment.TestScenarioOnboarding}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.SetPayoutAccount(ctx, p.ID, acct.ID, p.Email); err != nil {
		t.Fatal(err)
	}
	if _, list := a.call(t, "partner", p.TenantID, "GET", "partner-payout-account", nil); !strings.Contains(list, `"onboard_link"`) {
		t.Fatalf("account: %s", list)
	}
	got, err := m.PayoutAccountOf(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	// the address is the web panel's real page: it opens
	back := got.Data["return_url"]
	if !strings.HasPrefix(back, "/partner/") || !strings.HasSuffix(back, "partner-payout-account") {
		t.Fatalf("return URL %q", back)
	}
	req := httptest.NewRequest("GET", "http://example.com"+back, nil)
	req.Header.Set("Authorization", "Bearer t")
	req.Header.Set("X-Tenant-ID", p.TenantID)
	rec := httptest.NewRecorder()
	a.app.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("GET %s = %d", back, rec.Code)
	}
}

// A customer with a current partner is told that partner hears of the
// change; the Accept it gets is accept_transfer_partner.
func TestTransferAcceptDialogTellsACustomerWithAPartner(t *testing.T) {
	a := newPartnerApp(t)
	if d := a.actionModal(t, "app", "accept_transfer_partner"); d != "You move to this partner at your next renewal. Your current partner is told." {
		t.Fatalf("accept transfer dialog: %q", d)
	}
}
