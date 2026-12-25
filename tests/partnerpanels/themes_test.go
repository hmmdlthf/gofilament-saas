package partnerpanels_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hmmdlthf/golaravel/pkg/database"
	"github.com/hmmdlthf/golaravel/pkg/paneltheme"

	"github.com/golaravel/gofilament/pkg/panelthemes"

	"github.com/golaravel/gofilament-affiliates/partners"
	_ "github.com/mattn/go-sqlite3"
)

func themeStore(t *testing.T) *panelthemes.Themes {
	t.Helper()
	db, err := sql.Open("sqlite3", t.TempDir()+"/themes.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s, err := panelthemes.NewSQLStore(db, database.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return panelthemes.New(s)
}

// A distributor chooses the look of its resellers, a reseller that of its
// customers; each only for its own, and an own choice wins.
func TestPartnerThemes(t *testing.T) {
	a, ctx := newPartnerApp(t), context.Background()
	a.ok(t, "central", "", "PUT", "partner-settings/settings", map[string]any{"join_reseller": "open", "join_agent": "open"})
	for _, k := range []string{"reseller", "distributor", "agent"} {
		a.ok(t, "central", "", "POST", "partner-agreements", map[string]any{"kind": k, "key": "partner", "title": "Terms", "body": "x"})
	}
	org := func(app partners.Application) *partners.Partner {
		t.Helper()
		app.Country, app.TaxID, app.Address = "GB", "GB1", "1 St"
		p, err := a.m.Apply(ctx, app)
		if err != nil {
			t.Fatal(err)
		}
		if p, err = a.m.Approve(ctx, p.ID, partners.ApproveRequest{}); err != nil {
			t.Fatal(err)
		}
		if cur, _ := a.m.CurrentAgreements(ctx, p); len(cur) > 0 {
			_, _ = a.m.Accept(ctx, p.ID, cur[0].ID, partners.AcceptInfo{UserID: "u"})
		}
		for _, s := range []string{partners.StepPayoutAccount, partners.StepBilling} {
			if q, err := a.m.CompleteStep(ctx, p.ID, s, true, "staff"); err == nil {
				p = q
			}
		}
		return p
	}
	dinv, _, err := a.m.Invite(ctx, partners.Distributor, "ops@dist.test", "Dist", "staff")
	if err != nil {
		t.Fatal(err)
	}
	dist := org(partners.Application{Kind: partners.Distributor, Name: "Dist", Email: "ops@dist.test", Invite: dinv.ID})
	rinv, _, err := a.m.InviteReseller(ctx, dist.ID, "ops@leaf.test", "Leaf")
	if err != nil {
		t.Fatal(err)
	}
	leaf := org(partners.Application{Kind: partners.Reseller, Name: "Leaf", Email: "ops@leaf.test", Invite: rinv.ID})
	other := org(partners.Application{Kind: partners.Reseller, Name: "Other", Email: "ops@other.test"})
	for _, c := range []string{"shop", "lite"} {
		if _, _, err := a.m.CreateCustomer(ctx, leaf.ID, partners.NewCustomer{Name: "The " + c, Email: c + "@cust.test"}); err != nil {
			t.Fatal(err)
		}
	}

	primary := func(panel, tenant string) string {
		t.Helper()
		req := httptest.NewRequest("GET", "http://example.com/"+panel+"/api/schema", nil)
		req.Header.Set("Authorization", "Bearer t")
		req.Header.Set("X-Tenant-ID", tenant)
		rec := httptest.NewRecorder()
		a.app.ServeHTTP(rec, req)
		var out struct {
			Brand struct {
				Primary string `json:"primary_color"`
			} `json:"brand"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 {
			t.Fatalf("schema %d: %.200s", rec.Code, rec.Body)
		}
		return out.Brand.Primary
	}
	looks := func(panel, tenant, key string) {
		t.Helper()
		want := ""
		if key != "" {
			p, _ := paneltheme.Find(key)
			want = p.Theme.Primary
		}
		if got := primary(panel, tenant); got != want {
			t.Fatalf("%s of %s: %q, want %s %q", panel, tenant, got, key, want)
		}
	}
	use := func(panel, tenant, path string, body map[string]any) {
		t.Helper()
		if body == nil {
			body = map[string]any{}
		}
		a.ok(t, panel, tenant, "POST", path, body)
	}
	looks("app", "cust-shop", "")

	// the distributor, for all its resellers and then for this one
	use("dist", dist.TenantID, "panel-themes/ocean/actions/use_for_customers", nil)
	looks("reseller", leaf.TenantID, "ocean")
	looks("reseller", other.TenantID, "")
	if list := a.ok(t, "dist", dist.TenantID, "GET", "customer-themes", nil); !strings.Contains(list, "Leaf") || strings.Contains(list, "Other") {
		t.Fatalf("the distributor's resellers: %s", list)
	}
	use("dist", dist.TenantID, "customer-themes/"+leaf.TenantID+"/actions/choose", map[string]any{"theme": "sand"})
	looks("reseller", leaf.TenantID, "sand")
	looks("app", "cust-shop", "sand") // reaches the reseller's customers too

	// the reseller, for its customers
	use("reseller", leaf.TenantID, "panel-themes/forest/actions/use_for_customers", nil)
	looks("app", "cust-shop", "forest")
	if list := a.ok(t, "reseller", leaf.TenantID, "GET", "customer-themes", nil); !strings.Contains(list, "The shop") {
		t.Fatalf("the reseller's customers: %s", list)
	}
	use("reseller", leaf.TenantID, "customer-themes/cust-shop/actions/choose", map[string]any{"theme": "plum"})
	use("reseller", leaf.TenantID, "customer-themes/cust-lite/actions/choose", map[string]any{"theme": "plum"})
	looks("app", "cust-shop", "plum")

	// nobody reaches the accounts of somebody else
	for _, x := range [][3]string{{"reseller", other.TenantID, "cust-shop"}, {"dist", dist.TenantID, other.TenantID}, {"dist", dist.TenantID, "cust-shop"},
		{"reseller", leaf.TenantID, leaf.TenantID}} {
		if code, out := a.call(t, x[0], x[1], "POST", "customer-themes/"+x[2]+"/actions/choose", map[string]any{"theme": "rose"}); code != 404 {
			t.Fatalf("%v: %d %s", x, code, out)
		}
	}
	// a customer's own choice wins, unless it may not have one
	for _, c := range []string{"cust-shop", "cust-lite"} {
		if err := a.themes.Themes.Use(ctx, c, "teal"); err != nil {
			t.Fatal(err)
		}
	}
	looks("app", "cust-shop", "teal")
	looks("app", "cust-lite", "plum")

	// a blocked brand reaches nobody; the distributor's still does
	if _, err := a.m.BlockBrand(ctx, leaf.ID, true, "copies a bank", "staff"); err != nil {
		t.Fatal(err)
	}
	looks("app", "cust-lite", "ocean")

	// agents theme their own panel only
	agent := org(partners.Application{Kind: partners.Agent, Name: "Ann", Email: "ann@agent.test"})
	use("partner", agent.TenantID, "panel-themes/rose/actions/use", nil)
	if code, _ := a.call(t, "partner", agent.TenantID, "GET", "customer-themes", nil); code != 404 {
		t.Fatalf("agents have customer themes: %d", code)
	}
}
