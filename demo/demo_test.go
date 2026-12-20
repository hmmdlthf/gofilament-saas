package main

import (
	"encoding/json"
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
