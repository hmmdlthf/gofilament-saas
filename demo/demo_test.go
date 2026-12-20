package main

import (
	"context"

	"encoding/json"
	"github.com/golaravel/gofilament-saas/partners"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func mustBuild(t *testing.T) *App {
	t.Helper()
	app, err := Build(time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC), nil)
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func serve(app *App, req *http.Request) *httptest.ResponseRecorder {
	if req.RemoteAddr == "" || req.RemoteAddr == "192.0.2.1:1234" {
		req.RemoteAddr = "198.51.100.4:5000"
	}
	rec := httptest.NewRecorder()
	app.Handler.ServeHTTP(rec, req)
	return rec
}

func post(app *App, path string, body any) (int, string) {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", path, strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	rec := serve(app, req)
	return rec.Code, rec.Body.String()
}

func get(app *App, path string, s Seat) (int, string) {
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("Authorization", "Bearer demo-"+s.Key)
	if s.Tenant != "" {
		req.Header.Set("X-Tenant-ID", s.Tenant)
	}
	rec := serve(app, req)
	return rec.Code, rec.Body.String()
}

func TestEverySeatSignsInOnItsPanel(t *testing.T) {
	app := mustBuild(t)
	for _, s := range Seats {
		code, body := post(app, "/"+s.Panel+"/api/login", map[string]string{"email": s.Email, "password": "demo"})
		if code != 200 || !strings.Contains(body, "demo-"+s.Key) {
			t.Errorf("%s: login = %d %s", s.Key, code, body)
		}
	}
}

func TestSeatRefusedOnOtherPanels(t *testing.T) {
	app := mustBuild(t)
	if code, _ := post(app, "/platform/api/login", map[string]string{"email": "ari@agents.test", "password": "demo"}); code < 400 {
		t.Fatalf("agent signed in on /platform: %d", code)
	}
}

func TestEveryPanelServesItsSchema(t *testing.T) {
	app := mustBuild(t)
	for _, s := range Seats {
		if code, body := get(app, "/"+s.Panel+"/api/schema", s); code != 200 {
			t.Errorf("%s schema = %d %s", s.Key, code, body)
		}
	}
}

func TestSandboxHeaders(t *testing.T) {
	app := mustBuild(t)
	rec := serve(app, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Header().Get("X-Robots-Tag") != "noindex, nofollow" || rec.Body.String() != "ok" {
		t.Fatalf("healthz = %q, robots %q", rec.Body.String(), rec.Header().Get("X-Robots-Tag"))
	}
}

// A tenant the seat does not own is ignored, not honoured: the panel falls
// back to no active tenant.
func TestSeatCannotUseAnotherTenant(t *testing.T) {
	app := mustBuild(t)
	tenantFor := func(header string) string {
		req := httptest.NewRequest("GET", "/app/api/schema", nil)
		req.Header.Set("Authorization", "Bearer demo-owner")
		req.Header.Set("X-Tenant-ID", header)
		var out struct {
			Active string `json:"active_tenant"`
		}
		_ = json.Unmarshal(serve(app, req).Body.Bytes(), &out)
		return out.Active
	}
	if got := tenantFor("northwind"); got != "northwind" {
		t.Fatalf("own tenant: active_tenant = %q", got)
	}
	if got := tenantFor("bluebird"); got != "" {
		t.Fatalf("another seat's tenant: active_tenant = %q", got)
	}
}

func TestPartnerSeatTenantsFollowEmail(t *testing.T) {
	app := mustBuild(t)
	ctx := context.Background()
	if _, err := app.Partners.UpdateSettings(ctx, func(s *partners.Settings) error {
		s.Join = map[partners.Kind]partners.JoinMode{partners.Agent: partners.JoinOpen}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	apply := func(kind partners.Kind, name, email string) *partners.Partner {
		p, err := app.Partners.Apply(ctx, partners.Application{Kind: kind, Name: name, Email: email, Country: "DE"})
		if err != nil {
			t.Fatal(err)
		}
		p, err = app.Partners.Approve(ctx, p.ID, partners.ApproveRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := apply(partners.Agent, "Ari Agency", "ari@agents.test"); p.TenantID != "org-p-ari" {
		t.Fatalf("seat partner tenant = %q", p.TenantID)
	}
	if p := apply(partners.Agent, "Other Agency", "other@agents.test"); p.TenantID != "org-"+p.ID {
		t.Fatalf("other partner tenant = %q (id %s)", p.TenantID, p.ID)
	}
}

func TestCustomerTenantsNeverCollide(t *testing.T) {
	n := newTenantNamer()
	seen := map[string]bool{"northwind": true, "bluebird": true}
	for _, name := range []string{"Northwind", "Northwind", "Bluebird", "Acme Co", "Acme Co"} {
		id := n.customer(name)
		if seen[id] {
			t.Fatalf("%q got %q twice or a seat's tenant", name, id)
		}
		seen[id] = true
	}
	if n.customer("Northwind") == "northwind" {
		t.Fatal("seat tenant handed out")
	}
}
