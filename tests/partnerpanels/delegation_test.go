package partnerpanels_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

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

type thing struct {
	ID     string `json:"id"`
	Tenant string `json:"tenant"`
}

func TestTransfersAndDelegatedAccessScreens(t *testing.T) {
	ctx := context.Background()
	ev := events.NewDispatcher()
	reg := payment.NewRegistry()
	reg.Register(payment.TestDriver())
	pay := payment.NewManager(payment.Options{Registry: reg, BaseURL: "https://app.test", Events: ev})
	_ = pay.SaveGateway(ctx, &payment.GatewayConfig{ID: "test", Driver: "test", Enabled: true, Settings: map[string]string{"signing_secret": "s"}})
	inv := invoice.New(invoice.Options{Events: ev})
	iss, _ := inv.SaveIssuer(ctx, &invoice.Issuer{Party: invoice.Party{Name: "Acme SaaS"}})
	b, _ := saas.New(saas.Options{Store: saas.NewMemoryStore(), Payments: pay, Invoices: inv, IssuerID: iss.ID, GatewayID: "test",
		Events: ev, LinkKey: []byte("k"), BaseURL: "https://app.test"})
	m, err := partners.New(partners.Options{Store: partners.NewMemoryStore(), Config: partners.Config{Resellers: true}, Billing: b,
		Ledger: ledger.New(ledger.Options{}), Events: ev, BaseURL: "https://app.test", LinkKey: []byte("links"),
		AccessRoles:     map[string]string{"support": "Support"},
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
	tenancy := func() *filament.TenantConfig {
		return &filament.TenantConfig{CanAccessTenant: func(*filament.Context, string) bool { return true }}
	}
	central := filament.NewPanel("central").Path("/central").TokenValidator(user)
	partnerpanels.PartnersAdmin(central, m)
	// the customers' panel: roles, and the things partners may help with
	roles := filament.NewMemoryRoleStore()
	_ = roles.SaveRole(ctx, filament.RoleDef{Name: "owner", Permissions: []string{"*"}})
	_ = roles.SaveRole(ctx, filament.RoleDef{Name: "support", Permissions: []string{"things.viewAny", "things.view"}})
	_ = roles.AddBinding(ctx, filament.RoleBinding{UserID: "pat", Role: "owner", Panel: "*", Tenant: "*"})
	app := filament.NewPanel("app").Path("/app").TokenValidator(user).Tenancy(tenancy()).Roles(roles)
	things := filament.NewResource[*thing]("things").ModelName("Thing").RecordID(func(x *thing) string { return x.ID })
	things.OnList(func(ctx *filament.Context, _, _, _ string, _, _ int, _ map[string]string) ([]*thing, int, error) {
		return []*thing{{ID: "1", Tenant: ctx.Tenant()}}, 1, nil
	})
	things.OnCreate(func(*filament.Context, map[string]any) error { return nil })
	app.Resource(things)
	partnerpanels.CustomerPartner(app, m)
	open := partnerpanels.DelegatedAccess(app, m, partnerpanels.DelegatedAccessOptions{ReturnURL: "/reseller"})
	resellerPanel := filament.NewPanel("reseller").Path("/reseller").TokenValidator(user).Tenancy(tenancy())
	partnerpanels.Reseller(resellerPanel, m, partnerpanels.AgentOptions{OpenCustomer: open})
	eng := golaravel.New()
	m.Routes(eng.Router)
	for _, p := range []*filament.Panel{central, app, resellerPanel} {
		if err := p.Register(eng); err != nil {
			t.Fatal(err)
		}
	}
	a := &partnerApp{app: eng, m: m, b: b, inv: inv}

	// two active resellers
	a.ok(t, "central", "", "PUT", "partner-settings/settings", map[string]any{"join_reseller": "open", "max_access_days": "30"})
	a.ok(t, "central", "", "POST", "partner-agreements", map[string]any{"kind": "reseller", "key": "partner", "title": "Terms", "body": "x"})
	mk := func(name, email string) *partners.Partner {
		p, err := m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: name, Email: email, Country: "GB", TaxID: "GB1",
			Address: "1 St"})
		if err != nil {
			t.Fatal(err)
		}
		p, _ = m.Approve(ctx, p.ID, partners.ApproveRequest{})
		cur, _ := m.CurrentAgreements(ctx, p)
		_, _ = m.Accept(ctx, p.ID, cur[0].ID, partners.AcceptInfo{UserID: "u"})
		p, _ = m.CompleteStep(ctx, p.ID, partners.StepPayoutAccount, true, "staff")
		return p
	}
	r1, r2 := mk("Alpha", "ops@alpha.test"), mk("Beta", "ops@beta.test")
	a.ok(t, "reseller", r1.TenantID, "POST", "partner-customers", map[string]any{"name": "Cust", "email": "boss@cust.test"})
	tenant := "cust-boss"

	// Alpha asks for access; the customer approves it
	if code, out := a.call(t, "reseller", r1.TenantID, "POST", "partner-customers/"+tenant+"/actions/access", map[string]any{"role": "support", "days": "60"}); code == 200 ||
		!strings.Contains(out, "1 to 30 days") {
		t.Fatalf("too long: %d %s", code, out)
	}
	a.ok(t, "reseller", r1.TenantID, "POST", "partner-customers/"+tenant+"/actions/access", map[string]any{"role": "support", "days": "10", "note": "users"})
	_, mine := a.call(t, "app", tenant, "GET", "billing-partner", nil)
	if !strings.Contains(mine, "Access requested") || !strings.Contains(mine, "Alpha") {
		t.Fatalf("customer sees: %s", mine)
	}
	grants, _, _ := m.AccessGrants(ctx, partners.AccessQuery{TenantID: tenant})
	a.ok(t, "app", tenant, "POST", "billing-partner/"+grants[0].ID+"/actions/approve_access", nil)

	// Alpha opens the customer's panel: the role's permissions, in that tenant
	_, list := a.call(t, "reseller", r1.TenantID, "GET", "partner-customers", nil)
	var rows struct {
		Data []struct {
			OpenLink string `json:"open_link"`
		} `json:"data"`
	}
	_ = json.Unmarshal([]byte(list), &rows)
	if len(rows.Data) != 1 || !strings.HasPrefix(rows.Data[0].OpenLink, "/app/delegate?token=") {
		t.Fatalf("open link: %s", list)
	}
	token, _ := url.QueryUnescape(strings.TrimPrefix(rows.Data[0].OpenLink, "/app/delegate?token="))
	asDelegate := func(method, path string, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://example.com/app/api/resources/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(filament.DelegationHeader, token)
		rec := httptest.NewRecorder()
		eng.ServeHTTP(rec, req)
		return rec
	}
	if rec := asDelegate("GET", "things", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"tenant":"`+tenant+`"`) {
		t.Fatalf("delegate lists: %d %s", rec.Code, rec.Body.String())
	}
	if rec := asDelegate("POST", "things", `{}`); rec.Code != http.StatusForbidden {
		t.Fatalf("delegate creates: %d", rec.Code)
	}
	if rec := asDelegate("GET", "billing-partner", ""); strings.Contains(rec.Body.String(), "Access active") {
		t.Fatal("a delegate sees the customer's access screen")
	}

	// Beta asks to take the customer over; Alpha disputes; staff let it go ahead
	a.ok(t, "reseller", r2.TenantID, "POST", "partner-transfers", map[string]any{"email": "boss@cust.test", "note": "better support"})
	_, mine = a.call(t, "app", tenant, "GET", "billing-partner", nil)
	if !strings.Contains(mine, "Change of partner") || !strings.Contains(mine, "Waiting for the customer") {
		t.Fatalf("customer sees: %s", mine)
	}
	// the customer has a partner (Alpha): its Accept says Alpha is told
	if !strings.Contains(mine, `"accept_transfer_partner"`) || strings.Contains(mine, `"accept_transfer"`) {
		t.Fatalf("accept actions of a customer with a partner: %s", mine)
	}
	trs, _, _ := m.Transfers(ctx, partners.TransferQuery{TenantID: tenant})
	tr := trs[0]
	a.ok(t, "reseller", r1.TenantID, "POST", "partner-transfers/"+tr.ID+"/actions/dispute", map[string]any{"reason": "unpaid"})
	if code, _ := a.call(t, "reseller", r2.TenantID, "POST", "partner-transfers/"+tr.ID+"/actions/dispute", map[string]any{"reason": "x"}); code == 200 {
		t.Fatal("the new partner disputed")
	}
	a.ok(t, "central", "", "POST", "partner-transfers/"+tr.ID+"/actions/allow", map[string]any{"note": "settled"})
	a.ok(t, "app", tenant, "POST", "billing-partner/"+tr.ID+"/actions/accept_transfer_partner", nil)
	// no live subscription: accepting moves the customer at once
	if att, err := m.AttributionFor(ctx, tenant); err != nil || att.PartnerID != r2.ID {
		t.Fatalf("after the transfer %+v %v", att, err)
	}
	// Alpha's access ended with the move
	if rec := asDelegate("GET", "things", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("old partner still in: %d", rec.Code)
	}
	if _, list := a.call(t, "central", "", "GET", "partner-access", nil); !strings.Contains(list, "Revoked") {
		t.Fatalf("admin access list: %s", list)
	}
	// the customer can leave Beta for direct billing
	_, mine = a.call(t, "app", tenant, "GET", "billing-partner", nil)
	var lr struct {
		Data []struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
		} `json:"data"`
	}
	_ = json.Unmarshal([]byte(mine), &lr)
	for _, row := range lr.Data {
		if row.Kind == "partner" {
			a.ok(t, "app", tenant, "POST", "billing-partner/"+row.ID+"/actions/go_direct", nil)
		}
	}
	if trs, _, _ := m.Transfers(ctx, partners.TransferQuery{TenantID: tenant, Open: true}); len(trs) != 0 {
		// no live subscription: it happens at once
		t.Fatalf("still open %+v", trs)
	}
	if _, err := m.AttributionFor(ctx, tenant); err == nil {
		t.Fatal("still with a partner")
	}
}
