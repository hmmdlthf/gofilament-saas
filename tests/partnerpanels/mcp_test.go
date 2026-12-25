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
}

func (u *aiUser) GetAuthIdentifier() string { return u.id }
func (u *aiUser) GetEmail() string          { return u.id + "@example.test" }
func (u *aiUser) HasPermission(p string) bool {
	return slices.Contains(u.perms, "*") || slices.Contains(u.perms, p)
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
	ai(resellerPanel, []mcp.Provider{partnerpanels.ResellerTools(m, ao)}, partnerpanels.ResellerDelegate(app, m, ao))
	agentPanel := filament.NewPanel("partner").Path("/partner").TokenValidator(api).Tenancy(tenancy())
	partnerpanels.Agent(agentPanel, m, ao)
	ai(agentPanel, []mcp.Provider{partnerpanels.AgentTools(m, ao)}, nil)
	distPanel := filament.NewPanel("dist").Path("/dist").TokenValidator(api).Tenancy(tenancy())
	partnerpanels.Distributor(distPanel, m, ao)
	ai(distPanel, []mcp.Provider{partnerpanels.DistributorTools(m, ao)}, nil)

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
	client := func(p *filament.Panel, user, tenant string) *aiClient {
		t.Helper()
		url := hs.URL + p.MCPPath()
		sec, _, err := p.MCPAuth().CreateStaticToken(ctx, oauth.StaticToken{Identity: oauth.Identity{UserID: user, TenantID: tenant},
			Audience: url, Scopes: []string{"read"}})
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
}
