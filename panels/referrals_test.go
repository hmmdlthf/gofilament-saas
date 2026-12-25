package panels_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/golaravel/gofilament-saas/panels"
	"github.com/golaravel/gofilament-saas/referrals"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/hmmdlthf/golaravel/pkg/auth"
	"github.com/hmmdlthf/golaravel/pkg/database"
	"github.com/hmmdlthf/golaravel/pkg/golaravel"
)

func TestReferralScreens(t *testing.T) {
	a, ctx := newApp(t), context.Background()
	db, err := sql.Open("sqlite3", t.TempDir()+"/r.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store, err := referrals.NewSQLStore(db, database.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	gold := referrals.Kind{Key: "gold", Label: "Gold coins", Give: func(context.Context, referrals.Grant) error { return nil }}
	m, err := referrals.New(referrals.Options{Store: store, Billing: a.b, BaseURL: "https://app.test",
		Kinds: []referrals.Kind{referrals.BillCredit(a.b), gold}, Defaults: referrals.Settings{HoldDays: 14, LinkDays: 60, YearLimit: 12}})
	if err != nil {
		t.Fatal(err)
	}
	user := func(*filament.Context, string) (auth.Authenticatable, error) {
		return &filament.PanelUser{ID: "1", Login: "owner"}, nil
	}
	shop := filament.NewPanel("shop").Path("/shop").TokenValidator(user).
		Tenancy(&filament.TenantConfig{CanAccessTenant: func(*filament.Context, string) bool { return true }})
	shop.Page(panels.Refer(m, panels.ReferOptions{Newcomer: "shop", Newcomers: "shops",
		Message: func(_ *filament.Context, reward string) string { return "Join us: " + reward }}))
	staff := filament.NewPanel("staff").Path("/staff").TokenValidator(user)
	manages := true
	panels.Referrals(staff, m, panels.ReferralsOptions{Currencies: []string{"LKR", "USD"},
		CanManage: func(*filament.Context) bool { return manages }})
	app := golaravel.New()
	for _, p := range []*filament.Panel{shop, staff} {
		if err := p.Register(app); err != nil {
			t.Fatal(err)
		}
	}
	a.app = app
	for _, id := range []string{"nimal", "kamala"} {
		if _, err := a.b.EnsureCustomer(ctx, saas.Customer{TenantID: id, Name: "Shop " + id, Email: id + "@stores.lk", Currency: "LKR"}); err != nil {
			t.Fatal(err)
		}
	}
	page := func(tenant string) (int, panels.ReferState) {
		req := httptest.NewRequest("GET", "http://example.com/shop/api/refer", nil)
		req.Header.Set("Authorization", "Bearer t")
		req.Header.Set("X-Tenant-ID", tenant)
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		var st panels.ReferState
		_ = json.Unmarshal(rec.Body.Bytes(), &st)
		return rec.Code, st
	}

	// off until staff switch it on
	if code, _ := page("nimal"); code != 403 {
		t.Fatalf("the page while switched off: %d", code)
	}
	if _, out := a.call(t, "staff", "", "GET", "referral-settings", nil); !strings.Contains(out, `"Off"`) || !strings.Contains(out, "Nothing") {
		t.Fatalf("settings: %s", out)
	}
	save := func(d map[string]any) (int, string) {
		return a.call(t, "staff", "", "PUT", "referral-settings/settings", d)
	}
	if code, out := save(map[string]any{"enabled": true, "referrer_kind": "bill_credit", "referrer_bill_credit_lkr": "0",
		"friend_kind": "none", "hold_days": "14", "year_limit": "12", "link_days": "60"}); code != 422 || !strings.Contains(out, "referrer_bill_credit_lkr") {
		t.Fatalf("no amount: %d %s", code, out)
	}
	if code, out := save(map[string]any{"enabled": true, "referrer_kind": "bill_credit", "referrer_bill_credit_lkr": "1500",
		"referrer_bill_credit_usd": "", "friend_kind": "gold", "friend_gold": "25", "hold_days": "7", "year_limit": "12",
		"link_days": "60"}); code >= 300 {
		t.Fatalf("save: %d %s", code, out)
	}
	_, out := a.call(t, "staff", "", "GET", "referral-settings", nil)
	for _, want := range []string{`"On"`, "LKR 1,500 off", "25 Gold coins", "7 days", `"referrer_bill_credit_lkr":1500`} {
		if !strings.Contains(out, want) {
			t.Fatalf("settings lack %s: %s", want, out)
		}
	}

	code, st := page("nimal")
	if code != 200 || !st.Active || st.YouGet != "LKR 1,500 off" || st.TheyGet != "25 Gold coins" ||
		st.Link != "https://app.test/i/"+st.Code || !strings.Contains(st.WhatsApp, "Join+us%3A+25+Gold+coins") || st.Share["items"] == nil {
		t.Fatalf("page: %d %+v", code, st)
	}

	// same company email: staff look at it first
	r, err := m.Join(ctx, referrals.JoinRequest{Friend: "kamala", Code: st.Code})
	if err != nil {
		t.Fatal(err)
	}
	if _, st := page("nimal"); st.SignedUp != 1 || st.Referrals[0].Status != "checking" || strings.Contains(st.Referrals[0].Detail, "stores.lk") {
		t.Fatalf("page: %+v", st)
	}
	if _, st := page("kamala"); len(st.Referrals) != 0 {
		t.Fatalf("somebody else's referrals: %+v", st)
	}
	if _, out := a.call(t, "staff", "", "GET", "referrals?filter_status=review", nil); !strings.Contains(out, "stores.lk") || !strings.Contains(out, "Shop kamala") {
		t.Fatalf("to check: %s", out)
	}
	manages = false
	if code, _ := a.call(t, "staff", "", "POST", "referrals/"+r.ID+"/actions/approve", map[string]any{}); code < 400 {
		t.Fatalf("approve without permission: %d", code)
	}
	manages = true
	if code, out := a.call(t, "staff", "", "POST", "referrals/"+r.ID+"/actions/approve", map[string]any{}); code != 200 {
		t.Fatalf("approve: %d %s", code, out)
	}
	if _, st := page("nimal"); st.Referrals[0].Status != "joined" || st.Referrals[0].Reward != "LKR 1,500 off" {
		t.Fatalf("page: %+v", st)
	}
	if code, out := a.call(t, "staff", "", "POST", "referrals/"+r.ID+"/actions/refuse", map[string]any{"reason": "Same owner"}); code != 200 {
		t.Fatalf("refuse: %d %s", code, out)
	}
	if _, st := page("nimal"); st.Referrals[0].Status != "ended" || strings.Contains(st.Referrals[0].Detail, "Same owner") {
		t.Fatalf("page: %+v", st)
	}
	if code, _ := a.call(t, "staff", "", "POST", "referrals/"+r.ID+"/actions/block", map[string]any{}); code != 200 {
		t.Fatal(code)
	}
	if _, st := page("nimal"); st.Active || st.Link != "" || len(st.Referrals) != 1 {
		t.Fatalf("a stopped code: %+v", st)
	}
}
