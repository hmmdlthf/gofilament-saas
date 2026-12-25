package partnerpanels_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/golaravel/gofilament-affiliates/partnerpanels"
	"github.com/golaravel/gofilament-affiliates/partners"
	"github.com/golaravel/gofilament-saas/panels"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/hmmdlthf/golaravel/pkg/auth"
	"github.com/hmmdlthf/golaravel/pkg/events"
	"github.com/hmmdlthf/golaravel/pkg/golaravel"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
	"github.com/hmmdlthf/golaravel/pkg/ledger"
	"github.com/hmmdlthf/golaravel/pkg/mcp"
	"github.com/hmmdlthf/golaravel/pkg/mcp/oauth"
	"github.com/hmmdlthf/golaravel/pkg/payment"
	"github.com/hmmdlthf/golaravel/pkg/ratelimit"
)

// aiUser is a user of an app with its own permissions.
type aiUser struct {
	id    string
	perms []string
	// change is AI change, off by default as on role screens.
	change bool
}

func (u *aiUser) GetAuthIdentifier() string { return u.id }
func (u *aiUser) GetEmail() string          { return u.id + "@example.test" }
func (u *aiUser) HasPermission(p string) bool {
	return slices.Contains(u.perms, "*") || slices.Contains(u.perms, p)
}

func (u *aiUser) AIEnabled() bool { return true }
func (u *aiUser) HasAIPermission(p string, change bool) bool {
	return u.HasPermission(p) && (!change || u.change)
}

type aiCall struct {
	Result struct {
		IsError bool `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	} `json:"result"`
	Error *struct{ Message string } `json:"error"`
}

func (o aiCall) text() string {
	if len(o.Result.Content) == 0 {
		if o.Error != nil {
			return o.Error.Message
		}
		return ""
	}
	return o.Result.Content[0].Text
}

type aiClient struct {
	t      *testing.T
	url    string
	secret string
}

func (c *aiClient) rpc(method string, params any) aiCall {
	c.t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	req, _ := http.NewRequest(http.MethodPost, c.url, strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+c.secret)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	var out aiCall
	_ = json.NewDecoder(res.Body).Decode(&out)
	return out
}

func (c *aiClient) tools() []string {
	c.t.Helper()
	var names []string
	for _, tl := range c.rpc("tools/list", nil).Result.Tools {
		names = append(names, tl.Name)
	}
	return names
}

func (c *aiClient) call(tool string, args map[string]any) aiCall {
	c.t.Helper()
	return c.rpc("tools/call", map[string]any{"name": tool, "arguments": args})
}

// ok calls tool, fails on an error, and returns its JSON text.
func (c *aiClient) ok(tool string, args map[string]any) string {
	c.t.Helper()
	out := c.call(tool, args)
	if out.Result.IsError || out.Error != nil {
		c.t.Fatalf("%s: %s", tool, out.text())
	}
	return out.text()
}

func TestAITools(t *testing.T) {
	_ = ratelimit.Clear()
	ctx := context.Background()
	now := time.Now()
	clock := func() time.Time { return now }
	ev := events.NewDispatcher()
	reg := payment.NewRegistry()
	reg.Register(payment.TestDriver())
	pay := payment.NewManager(payment.Options{Registry: reg, BaseURL: "https://app.test", Events: ev})
	_ = pay.SaveGateway(ctx, &payment.GatewayConfig{ID: "test", Driver: "test", Enabled: true, Settings: map[string]string{"signing_secret": "s"}})
	inv := invoice.New(invoice.Options{Events: ev})
	iss, _ := inv.SaveIssuer(ctx, &invoice.Issuer{Party: invoice.Party{Name: "Acme SaaS"}})
	b, err := saas.New(saas.Options{Store: saas.NewMemoryStore(), Payments: pay, Invoices: inv, IssuerID: iss.ID, GatewayID: "test",
		Events: ev, LinkKey: []byte("k"), BaseURL: "https://app.test"})
	if err != nil {
		t.Fatal(err)
	}
	m, err := partners.New(partners.Options{Store: partners.NewMemoryStore(), Config: partners.Config{Agents: true, Resellers: true, Distributors: true},
		Billing: b, Ledger: ledger.New(ledger.Options{}), Events: ev, BaseURL: "https://app.test", LinkKey: []byte("links"), Now: func() time.Time { return clock() },
		AccessRoles:     map[string]string{"support": "Support"},
		ProvisionTenant: func(_ context.Context, p *partners.Partner) (string, error) { return "org-" + p.ID, nil },
		ProvisionCustomer: func(_ context.Context, _ *partners.Partner, c partners.NewCustomer) (string, error) {
			return "cust-" + strings.Split(c.Email, "@")[0], nil
		}})
	if err != nil {
		t.Fatal(err)
	}

	// users: an operator, a workspace owner, partner staff, and someone without billing
	users := map[string]*aiUser{
		"op":    {id: "op", perms: []string{"*"}},
		"pat":   {id: "pat", perms: []string{"*"}},
		"clerk": {id: "clerk", perms: []string{"things.viewAny"}},
	}
	load := func(_ *filament.Context, id string) (auth.Authenticatable, error) { return users[id], nil }
	api := func(*filament.Context, string) (auth.Authenticatable, error) {
		return &filament.PanelUser{ID: "7", Login: "pat"}, nil
	}
	tenancy := func() *filament.TenantConfig {
		return &filament.TenantConfig{CanAccessTenant: func(*filament.Context, string) bool { return true }}
	}
	store := oauth.NewMemoryStore()
	secret := []byte(strings.Repeat("s", 32))
	ai := func(p *filament.Panel, providers []mcp.Provider, d *filament.MCPDelegate) {
		p.MCP(filament.MCPOptions{Store: store, SignInSecret: secret, User: load, Providers: providers, Delegate: d, Resources: true})
	}

	central := filament.NewPanel("central").Path("/central").TokenValidator(api)
	panels.Admin(central, b)
	partnerpanels.PartnersAdmin(central, m)
	ai(central, []mcp.Provider{panels.AdminTools(b)}, nil)

	// the customers' panel: roles, a resource partners may help with, billing
	roles := filament.NewMemoryRoleStore()
	_ = roles.SaveRole(ctx, filament.RoleDef{Name: "owner", Permissions: []string{"*"}})
	_ = roles.SaveRole(ctx, filament.RoleDef{Name: "support", Permissions: []string{"things.viewAny", "things.view"}})
	_ = roles.AddBinding(ctx, filament.RoleBinding{UserID: "pat", Role: "owner", Panel: "*", Tenant: "*"})
	app := filament.NewPanel("app").Path("/app").TokenValidator(api).Tenancy(tenancy()).Roles(roles)
	things := filament.NewResource[*thing]("things").ModelName("Thing").RecordID(func(x *thing) string { return x.ID }).MCP()
	things.OnList(func(ctx *filament.Context, _, _, _ string, _, _ int, _ map[string]string) ([]*thing, int, error) {
		return []*thing{{ID: "1", Tenant: ctx.Tenant()}}, 1, nil
	})
	app.Resource(things)
	co := panels.CustomerOptions{NavigationGroup: "Settings"}
	panels.Customer(app, b, co)
	partnerpanels.CustomerPartner(app, m)
	open := partnerpanels.DelegatedAccess(app, m)
	ai(app, []mcp.Provider{panels.CustomerTools(b, co)}, nil)

	ao := partnerpanels.AgentOptions{OpenCustomer: open}
	resellerPanel := filament.NewPanel("reseller").Path("/reseller").TokenValidator(api).Tenancy(tenancy())
	partnerpanels.Reseller(resellerPanel, m, ao)
	emailOff := false
	manage := partnerpanels.ToolOptions{EmailOff: func() bool { return emailOff }}
	ai(resellerPanel, []mcp.Provider{partnerpanels.ResellerTools(m, ao, manage)}, partnerpanels.ResellerDelegate(app, m, ao))
	agentPanel := filament.NewPanel("partner").Path("/partner").TokenValidator(api).Tenancy(tenancy())
	partnerpanels.Agent(agentPanel, m, ao)
	ai(agentPanel, []mcp.Provider{partnerpanels.AgentTools(m, ao)}, nil)
	distPanel := filament.NewPanel("dist").Path("/dist").TokenValidator(api).Tenancy(tenancy())
	partnerpanels.Distributor(distPanel, m, ao)
	ai(distPanel, []mcp.Provider{partnerpanels.DistributorTools(m, ao, manage)}, nil)

	eng := golaravel.New()
	m.Routes(eng.Router)
	for _, p := range []*filament.Panel{central, app, resellerPanel, agentPanel, distPanel} {
		if err := p.Register(eng); err != nil {
			t.Fatal(err)
		}
	}
	hs := httptest.NewServer(eng)
	t.Cleanup(hs.Close)
	a := &partnerApp{app: eng, m: m, b: b, inv: inv}
	scopes := []string{"read"}
	client := func(p *filament.Panel, user, tenant string) *aiClient {
		t.Helper()
		url := hs.URL + p.MCPPath()
		sec, _, err := p.MCPAuth().CreateStaticToken(ctx, oauth.StaticToken{Identity: oauth.Identity{UserID: user, TenantID: tenant},
			Audience: url, Scopes: scopes})
		if err != nil {
			t.Fatal(err)
		}
		return &aiClient{t: t, url: url, secret: sec}
	}

	// a workspace on a plan, with an open invoice
	plan, _ := b.SavePlan(ctx, &saas.Plan{Key: "pro", Name: "Pro", Public: true, Features: map[string]any{}})
	price, _ := b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 4900, Collection: saas.CollectInvoice})
	acme, err := b.EnsureCustomer(ctx, saas.Customer{TenantID: "acme", Name: "Acme Ltd", Email: "boss@acme.test", TaxID: "GB999", Address: "1 Secret St"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Subscribe(ctx, acme.ID, saas.SubscribeRequest{PriceID: price.ID, TrialDays: new(int)}); err != nil {
		t.Fatal(err)
	}

	t.Run("platform", func(t *testing.T) {
		c := client(central, "op", "")
		names := c.tools()
		for _, want := range []string{"workspaces_list", "workspaces_get", "plans_list", "subscriptions_list", "invoices_list", "revenue_summary"} {
			if !slices.Contains(names, want) {
				t.Fatalf("platform tools %v: no %s", names, want)
			}
		}
		if out := c.ok("workspaces_list", nil); !strings.Contains(out, `"workspace":"acme"`) || !strings.Contains(out, `"plan":"Pro"`) ||
			strings.Contains(out, "boss@acme.test") || strings.Contains(out, "GB999") {
			t.Fatalf("workspaces_list: %s", out)
		}
		out := c.ok("workspaces_get", map[string]any{"workspace": "acme"})
		if !strings.Contains(out, `"plan":"Pro"`) || !strings.Contains(out, `"latest_invoices":[{`) || !strings.Contains(out, `"total":"49.00"`) ||
			strings.Contains(out, "Secret St") || strings.Contains(out, "/pay") {
			t.Fatalf("workspaces_get: %s", out)
		}
		if out := c.call("workspaces_get", map[string]any{"workspace": "nope"}); !out.Result.IsError {
			t.Fatalf("unknown workspace: %s", out.text())
		}
		if out := c.ok("plans_list", nil); !strings.Contains(out, `"key":"pro"`) || !strings.Contains(out, `"amount":"49.00"`) {
			t.Fatalf("plans_list: %s", out)
		}
		if out := c.ok("subscriptions_list", map[string]any{"status": "active"}); !strings.Contains(out, `"workspace":"acme"`) {
			t.Fatalf("subscriptions_list: %s", out)
		}
		if out := c.ok("subscriptions_list", map[string]any{"status": "past_due"}); !strings.Contains(out, `"total":0`) {
			t.Fatalf("past due: %s", out)
		}
		if out := c.ok("invoices_list", map[string]any{"status": "open", "workspace": "acme"}); !strings.Contains(out, `"amount_due":"49.00"`) {
			t.Fatalf("invoices_list: %s", out)
		}
		if out := c.call("invoices_list", map[string]any{"cursor": "x"}); !out.Result.IsError {
			t.Fatalf("bad cursor: %s", out.text())
		}
		if out := c.ok("revenue_summary", nil); !strings.Contains(out, `"USD":"49.00"`) || !strings.Contains(out, `"paying":1`) {
			t.Fatalf("revenue_summary: %s", out)
		}
		// without the screens' permission the tools are gone
		c = client(central, "clerk", "")
		if names := c.tools(); slices.Contains(names, "workspaces_list") || slices.Contains(names, "revenue_summary") {
			t.Fatalf("clerk tools: %v", names)
		}
	})

	t.Run("workspace billing", func(t *testing.T) {
		c := client(app, "pat", "acme")
		out := c.ok("billing_status", nil)
		if !strings.Contains(out, `"plan":"Pro"`) || !strings.Contains(out, `"open_invoices":1`) || !strings.Contains(out, `"USD":"49.00"`) {
			t.Fatalf("billing_status: %s", out)
		}
		if out := c.ok("billing_invoices_list", nil); !strings.Contains(out, `"workspace":"acme"`) || !strings.Contains(out, `"total":1`) {
			t.Fatalf("billing_invoices_list: %s", out)
		}
		// another workspace sees only its own
		if out := client(app, "pat", "globex").ok("billing_invoices_list", nil); strings.Contains(out, "acme") {
			t.Fatalf("globex sees: %s", out)
		}
	})

	// partners: agreements for every kind, open joining
	a.ok(t, "central", "", "PUT", "partner-settings/settings", map[string]any{"join_reseller": "open", "join_agent": "open", "max_access_days": "30"})
	for _, k := range []string{"agent", "reseller", "distributor"} {
		a.ok(t, "central", "", "POST", "partner-agreements", map[string]any{"kind": k, "key": "partner", "title": "Terms", "body": "x"})
	}
	a.ok(t, "central", "", "POST", "partner-tiers", map[string]any{"kind": "agent", "name": "Bronze", "key": "bronze", "rank": "1",
		"commission_rate_pct": "10"})
	a.ok(t, "central", "", "POST", "partner-tiers", map[string]any{"kind": "agent", "name": "Gold", "key": "gold", "rank": "2",
		"commission_rate_pct": "25", "criteria_items": []any{map[string]any{"metric": "active_customers", "min": "5"}}})
	a.ok(t, "central", "", "POST", "partner-programs", map[string]any{"name": "Standard", "default": true, "hold_days": "14",
		"rule_items": []any{map[string]any{"type": "percent", "rate": "20", "duration": "recurring", "months": "12"}}})
	mk := func(kind partners.Kind, name, email string) *partners.Partner {
		t.Helper()
		appl := partners.Application{Kind: kind, Name: name, Email: email, Country: "GB", TaxID: "GB1", Address: "1 St"}
		if kind == partners.Distributor {
			iv, _, _ := m.Invite(ctx, kind, email, name, "staff")
			appl.Invite = iv.ID
		}
		p, err := m.Apply(ctx, appl)
		if err != nil {
			t.Fatal(err)
		}
		if p, err = m.Approve(ctx, p.ID, partners.ApproveRequest{}); err != nil {
			t.Fatalf("approve %s: %v", name, err)
		}
		cur, _ := m.CurrentAgreements(ctx, p)
		_, _ = m.Accept(ctx, p.ID, cur[0].ID, partners.AcceptInfo{UserID: "u"})
		for _, s := range []string{partners.StepPayoutAccount, partners.StepBilling, partners.StepProfile} {
			if q, err := m.CompleteStep(ctx, p.ID, s, true, "staff"); err == nil {
				p = q
			}
		}
		p, _ = m.Partner(ctx, p.ID)
		if !p.Status.Live() {
			t.Fatalf("%s is %s", name, p.Status)
		}
		return p
	}

	t.Run("reseller", func(t *testing.T) {
		r := mk(partners.Reseller, "Alpha", "ops@alpha.test")
		a.ok(t, "reseller", r.TenantID, "POST", "partner-customers", map[string]any{"name": "Cust", "email": "boss@cust.test"})
		tenant := "cust-boss"
		c := client(resellerPanel, "pat", r.TenantID)
		names := c.tools()
		for _, want := range []string{"customers_list", "customers_get", "commissions_list", "payouts_list"} {
			if !slices.Contains(names, want) {
				t.Fatalf("reseller tools %v: no %s", names, want)
			}
		}
		// the platform pays it: earnings, not bills
		if slices.Contains(names, "statements_list") {
			t.Fatalf("reseller the platform pays has statements_list: %v", names)
		}
		if slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(n, "client_") }) {
			t.Fatalf("client tools without access: %v", names)
		}
		if out := c.ok("customers_list", nil); !strings.Contains(out, `"workspace":"`+tenant+`"`) || strings.Contains(out, "boss@cust.test") {
			t.Fatalf("customers_list: %s", out)
		}
		if out := c.call("customers_get", map[string]any{"workspace": "acme"}); !out.Result.IsError {
			t.Fatalf("someone else's customer: %s", out.text())
		}
		if out := c.ok("commissions_list", nil); !strings.Contains(out, `"items":[]`) {
			t.Fatalf("commissions_list: %s", out)
		}
		c.ok("payouts_list", nil)

		// the customer approves access as support: client tools appear
		g, err := m.RequestAccess(ctx, r.ID, tenant, "support", 10, "help", "pat")
		if err != nil {
			t.Fatal(err)
		}
		if out := c.ok("customers_get", map[string]any{"workspace": tenant}); !strings.Contains(out, `"state":"requested"`) {
			t.Fatalf("requested access: %s", out)
		}
		if _, err := m.ApproveAccess(ctx, g.ID, tenant, "boss"); err != nil {
			t.Fatal(err)
		}
		names = c.tools()
		if !slices.Contains(names, "clients_list") || !slices.Contains(names, "client_things_list") || slices.Contains(names, "client_billing_status") {
			t.Fatalf("client tools: %v", names)
		}
		if out := c.ok("clients_list", nil); !strings.Contains(out, `"workspace":"`+tenant+`"`) || !strings.Contains(out, `"role":"support"`) {
			t.Fatalf("clients_list: %s", out)
		}
		if out := c.ok("client_things_list", map[string]any{"workspace": tenant}); !strings.Contains(out, `"total":1`) {
			t.Fatalf("client_things_list: %s", out)
		}
		if out := c.call("client_billing_status", map[string]any{"workspace": tenant}); !out.Result.IsError && out.Error == nil {
			t.Fatalf("support role read billing: %s", out.text())
		}
		if out := c.ok("customers_get", map[string]any{"workspace": tenant}); !strings.Contains(out, `"state":"active"`) {
			t.Fatalf("active access: %s", out)
		}
		// the grant ends: the client tools go
		now = now.Add(11 * 24 * time.Hour)
		if out := c.call("client_things_list", map[string]any{"workspace": tenant}); !out.Result.IsError && out.Error == nil {
			t.Fatalf("expired grant: %s", out.text())
		}
		if names := c.tools(); slices.Contains(names, "client_things_list") {
			t.Fatalf("tools after expiry: %v", names)
		}
		now = time.Now()
	})

	t.Run("agent", func(t *testing.T) {
		ag := mk(partners.Agent, "Ann", "ann@agents.test")
		if _, err := m.AttributeManual(ctx, "acme", ag.ID, "staff"); err != nil {
			t.Fatal(err)
		}
		c := client(agentPanel, "pat", ag.TenantID)
		names := c.tools()
		for _, want := range []string{"referrals_list", "commissions_summary", "commissions_list", "payouts_list"} {
			if !slices.Contains(names, want) {
				t.Fatalf("agent tools %v: no %s", names, want)
			}
		}
		if slices.Contains(names, "customers_list") || slices.Contains(names, "statements_list") {
			t.Fatalf("agent tools: %v", names)
		}
		if out := c.ok("commissions_list", map[string]any{"status": "pending"}); !strings.Contains(out, `"items":[]`) {
			t.Fatalf("commissions_list: %s", out)
		}
		if out := c.ok("payouts_list", nil); !strings.Contains(out, `"items":[]`) {
			t.Fatalf("payouts_list: %s", out)
		}
		if out := c.ok("referrals_list", nil); !strings.Contains(out, `"total":1`) || !strings.Contains(out, `"plan":"Pro"`) || strings.Contains(out, "boss@acme.test") {
			t.Fatalf("referrals_list: %s", out)
		}
		if out := c.ok("commissions_summary", nil); !strings.Contains(out, `"customers":1`) || !strings.Contains(out, `"owed_to_you"`) {
			t.Fatalf("commissions_summary: %s", out)
		}
		// a workspace that is no partner gets none of them
		if names := client(agentPanel, "pat", "acme").tools(); slices.Contains(names, "referrals_list") {
			t.Fatalf("not a partner: %v", names)
		}
	})

	t.Run("distributor", func(t *testing.T) {
		d := mk(partners.Distributor, "Dist", "ops@dist.test")
		iv, _, err := m.InviteReseller(ctx, d.ID, "shop@shop.test", "Shop")
		if err != nil {
			t.Fatal(err)
		}
		shop, err := m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: "Shop", Email: "shop@shop.test", Invite: iv.ID})
		if err != nil {
			t.Fatal(err)
		}
		c := client(distPanel, "pat", d.TenantID)
		if names := c.tools(); !slices.Contains(names, "statements_list") || slices.Contains(names, "commissions_list") {
			t.Fatalf("distributor tools: %v", names)
		}
		for _, args := range []map[string]any{nil, {"issued": true, "status": "open"}} {
			if out := c.ok("statements_list", args); !strings.Contains(out, `"items":[]`) {
				t.Fatalf("statements_list %v: %s", args, out)
			}
		}
		if out := c.call("statements_list", map[string]any{"status": "late"}); !out.Result.IsError && out.Error == nil {
			t.Fatalf("bad status accepted: %s", out.text())
		}
		if out := c.ok("resellers_list", nil); !strings.Contains(out, `"name":"Shop"`) || strings.Contains(out, "shop@shop.test") {
			t.Fatalf("resellers_list: %s", out)
		}
		if out := c.ok("resellers_get", map[string]any{"id": shop.ID}); !strings.Contains(out, `"customers":0`) {
			t.Fatalf("resellers_get: %s", out)
		}
		other := mk(partners.Reseller, "Other", "ops@other.test")
		if out := c.call("resellers_get", map[string]any{"id": other.ID}); !out.Result.IsError {
			t.Fatalf("someone else's reseller: %s", out.text())
		}
	})

	// ---- tools that change data ----
	scopes = []string{"read", "write"}
	// refused calls a tool that must fail with text.
	refused := func(t *testing.T, c *aiClient, tool string, args map[string]any, text string) {
		t.Helper()
		if out := c.call(tool, args); (!out.Result.IsError && out.Error == nil) || !strings.Contains(out.text(), text) {
			t.Fatalf("%s %v: want an error with %q, got %s", tool, args, text, out.text())
		}
	}

	t.Run("reseller manages customers", func(t *testing.T) {
		r1, r2 := mk(partners.Reseller, "Manager One", "ops@one.test"), mk(partners.Reseller, "Manager Two", "ops@two.test")
		c, other := client(resellerPanel, "pat", r1.TenantID), client(resellerPanel, "pat", r2.TenantID)
		c.t, other.t = t, t

		// changes need AI change, which is off until someone gives it
		refused(t, c, "customers_create", map[string]any{"name": "Bakery", "email": "owner@bakery.test"}, "AI change is off")
		users["pat"].change = true

		emailOff = true
		refused(t, c, "customers_create", map[string]any{"name": "Bakery", "email": "owner@bakery.test"}, "can't send email")
		refused(t, c, "customers_invite", map[string]any{"email": "boss@acme.test"}, "can't send email")
		emailOff = false
		if out := c.ok("customers_create", map[string]any{"name": "Bakery", "email": "bakery@shop.test", "country": "LK", "currency": "USD"}); !strings.Contains(out, `"workspace":"cust-bakery"`) {
			t.Fatalf("customers_create: %s", out)
		}
		refused(t, c, "customers_create", map[string]any{"name": "Bad", "email": "nope"}, "valid email")

		// order, change, cancel, keep
		if out := c.ok("plans_list", nil); !strings.Contains(out, price.ID) || !strings.Contains(out, `"amount":"49.00"`) {
			t.Fatalf("plans_list: %s", out)
		}
		big, _ := b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 9900, PerSeat: true, Collection: saas.CollectInvoice})
		ws := map[string]any{"workspace": "cust-bakery"}
		with := func(more map[string]any) map[string]any {
			out := map[string]any{"workspace": "cust-bakery"}
			for k, v := range more {
				out[k] = v
			}
			return out
		}
		refused(t, c, "customers_cancel_plan", with(map[string]any{"when": "now"}), "no plan")
		refused(t, c, "customers_order", with(map[string]any{"price_id": "nope"}), "no such price")
		refused(t, c, "customers_order", with(map[string]any{"price_id": price.ID, "quantity": 0}), "1 or more")
		// a reseller at our prices can't name its own
		refused(t, c, "customers_order", with(map[string]any{"price_id": price.ID, "customer_price": "10.00"}), "its own prices")
		if out := c.ok("customers_order", with(map[string]any{"price_id": price.ID, "trial_days": 0})); !strings.Contains(out, `"plan":"Pro"`) || !strings.Contains(out, `"status":"active"`) {
			t.Fatalf("customers_order: %s", out)
		}
		refused(t, c, "customers_order", with(map[string]any{"price_id": price.ID}), "already has a plan")
		refused(t, c, "customers_change_plan", with(map[string]any{"when": "now"}), "price_id")
		if c.ok("customers_change_plan", with(map[string]any{"price_id": big.ID, "quantity": 3, "when": "now"})); true {
			if s, err := b.LiveSubscription(ctx, "cust-bakery"); err != nil || s.PriceID != big.ID || s.Quantity != 3 {
				t.Fatalf("changed: %+v %v", s, err)
			}
		}
		if out := c.ok("customers_cancel_plan", with(map[string]any{"when": "period_end"})); !strings.Contains(out, `"cancel_at_period_end":true`) {
			t.Fatalf("cancel: %s", out)
		}
		if out := c.ok("customers_keep_plan", ws); !strings.Contains(out, `"cancel_at_period_end":false`) {
			t.Fatalf("keep: %s", out)
		}

		// access: ask, and end it
		c.ok("customers_request_access", with(map[string]any{"role": "support", "days": 5}))
		if gs, _, _ := m.AccessGrants(ctx, partners.AccessQuery{TenantID: "cust-bakery"}); len(gs) != 1 || gs[0].Status != partners.AccessRequested || gs[0].Days != 5 {
			t.Fatalf("access: %+v", gs)
		}
		refused(t, c, "customers_request_access", with(map[string]any{"role": "owner"}), "owner")

		// nobody else's customers: another reseller's, or one with no partner of ours
		for _, id := range []string{"cust-bakery", "acme", ""} {
			for tool, args := range map[string]map[string]any{
				"customers_order": {"price_id": price.ID}, "customers_change_plan": {"quantity": 9, "when": "now"},
				"customers_cancel_plan": {"when": "now"}, "customers_keep_plan": {}, "customers_request_access": {"role": "support"},
				"customers_end_access": {}, "customers_get": {},
			} {
				a := map[string]any{"workspace": id}
				for k, v := range args {
					a[k] = v
				}
				refused(t, other, tool, a, "not one of your customers")
			}
		}
		if s, _ := b.LiveSubscription(ctx, "cust-bakery"); s == nil || s.Quantity != 3 || s.CancelAtPeriodEnd {
			t.Fatalf("another reseller changed it: %+v", s)
		}
		c.ok("customers_end_access", ws)
		if gs, _, _ := m.AccessGrants(ctx, partners.AccessQuery{TenantID: "cust-bakery", Status: partners.AccessRequested}); len(gs) != 0 {
			t.Fatalf("still asked: %+v", gs)
		}
		refused(t, c, "customers_end_access", ws, "no access")

		// invitations
		c.ok("customers_invite", map[string]any{"email": "owner@cafe.test", "name": "Cafe"})
		out := c.ok("customers_invitations_list", nil)
		if !strings.Contains(out, "o***@cafe.test") || strings.Contains(out, "owner@cafe.test") || !strings.Contains(out, `"state":"Waiting"`) {
			t.Fatalf("invitations: %s", out)
		}
		if out := other.ok("customers_invitations_list", nil); !strings.Contains(out, `"total":0`) {
			t.Fatalf("other's invitations: %s", out)
		}
		invs, _, _ := m.CustomerInvites(ctx, r1.ID, 1, 10)
		refused(t, other, "customers_invitations_withdraw", map[string]any{"id": invs[0].ID}, "not found")
		c.ok("customers_invitations_withdraw", map[string]any{"id": invs[0].ID})

		// its brand
		c.ok("partner_brand_update", map[string]any{"id": r1.ID, "values": map[string]any{"name": "One Retail", "primary_color": "#112233", "domain": "portal.one.test"}})
		if out := c.ok("partner_brand_get", map[string]any{"id": r1.ID}); !strings.Contains(out, `"One Retail"`) || !strings.Contains(out, "TXT _gofilament-verify.portal.one.test = ") {
			t.Fatalf("brand: %s", out)
		}
		refused(t, other, "partner_brand_update", map[string]any{"id": r1.ID, "values": map[string]any{"name": "Taken"}}, "")
		if p, _ := m.Partner(ctx, r1.ID); p.Brand == nil || p.Brand.Name != "One Retail" {
			t.Fatalf("brand: %+v", p.Brand)
		}

		// a suspended partner can't act
		if _, err := m.Suspend(ctx, r1.ID, "late", "staff"); err != nil {
			t.Fatal(err)
		}
		refused(t, c, "customers_cancel_plan", with(map[string]any{"when": "now"}), "Nothing was changed")
	})

	t.Run("distributor manages resellers", func(t *testing.T) {
		d1, d2 := mk(partners.Distributor, "Dist One", "ops@d1.test"), mk(partners.Distributor, "Dist Two", "ops@d2.test")
		c, other := client(distPanel, "pat", d1.TenantID), client(distPanel, "pat", d2.TenantID)
		c.t, other.t = t, t
		out := c.ok("resellers_invite", map[string]any{"email": "shop@r1.test", "name": "R One", "billing": "partner_price"})
		invs, _, _ := m.Invites(ctx, partners.Filter{})
		i := slices.IndexFunc(invs, func(x *partners.Invite) bool { return x.Email == "shop@r1.test" })
		if i < 0 || invs[i].ParentID != d1.ID || invs[i].Offer.BillingMode != partners.PartnerPrice {
			t.Fatalf("invitation: %+v", invs)
		}
		inv := invs[i]
		if strings.Contains(out, inv.ID) {
			t.Fatalf("the invitation's token is in the answer: %s", out)
		}
		out = c.ok("resellers_invitations_list", nil)
		if !strings.Contains(out, "s***@r1.test") || strings.Contains(out, inv.ID) || strings.Contains(out, "shop@r1.test") {
			t.Fatalf("invitations: %s", out)
		}
		if out := other.ok("resellers_invitations_list", nil); !strings.Contains(out, `"total":0`) {
			t.Fatalf("other's invitations: %s", out)
		}
		var list struct {
			Items []struct{ Invitation string }
		}
		_ = json.Unmarshal([]byte(out), &list)
		ref := map[string]any{"invitation": list.Items[0].Invitation}
		refused(t, other, "resellers_invitations_withdraw", ref, "Not one of your invitations")
		c.ok("resellers_invitations_withdraw", ref)
		if _, err := m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: "R One", Email: "shop@r1.test", Invite: inv.ID}); err == nil {
			t.Fatal("applied with a withdrawn invitation")
		}

		// its resellers' brands
		iv, _, _ := m.InviteReseller(ctx, d1.ID, "shop@r2.test", "R Two")
		r, err := m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: "R Two", Email: "shop@r2.test", Invite: iv.ID})
		if err != nil {
			t.Fatal(err)
		}
		brand := map[string]any{"id": r.ID, "values": map[string]any{"name": "Two Retail"}}
		c.ok("reseller_brands_update", brand)
		if p, _ := m.Partner(ctx, r.ID); p.Brand == nil || p.Brand.Name != "Two Retail" {
			t.Fatalf("brand: %+v", p.Brand)
		}
		if out := c.ok("reseller_brands_list", nil); !strings.Contains(out, `"R Two"`) || !strings.Contains(out, `"total":1`) {
			t.Fatalf("reseller_brands_list: %s", out)
		}
		brand["values"] = map[string]any{"name": "Taken"}
		refused(t, other, "reseller_brands_update", brand, "")
		refused(t, other, "reseller_brands_get", map[string]any{"id": r.ID}, "")
		// not through its own brand's tool either
		refused(t, c, "partner_brand_update", brand, "")
		// and nobody but a distributor has it
		if names := client(resellerPanel, "pat", mk(partners.Reseller, "Plain", "ops@plain.test").TenantID).tools(); slices.ContainsFunc(names, func(n string) bool {
			return strings.HasPrefix(n, "reseller_brands") || strings.HasPrefix(n, "resellers_")
		}) {
			t.Fatalf("reseller tools: %v", names)
		}
	})
}
