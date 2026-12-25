package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/golaravel/gofilament-affiliates/partners"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
	"github.com/hmmdlthf/golaravel/pkg/payment"
)

func mustBuild(t *testing.T) *App {
	t.Helper()
	app, err := Build(time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC), nil)
	if err != nil {
		t.Fatal(err)
	}
	return app
}

// mustBuildToday builds the demo at the real time, as the live one is.
// Delegated access needs it: gofilament checks a delegation's expiry against
// the wall clock, not the demo's.
func mustBuildToday(t *testing.T) *App {
	t.Helper()
	app, err := Build(time.Now(), nil)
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

// get GETs a path as a seat, with no tenant header, as the app does.
func get(app *App, path string, s Seat) (int, string) {
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("Authorization", "Bearer demo-"+s.Key)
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

// A tenant the seat does not own is ignored, not honoured: the panel stays
// on the seat's own tenant and shows none of the other one's data.
func TestSeatCannotUseAnotherTenant(t *testing.T) {
	app := mustBuild(t)
	as := func(header, path string) (string, string) {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", "Bearer demo-owner")
		req.Header.Set("X-Tenant-ID", header)
		rec := serve(app, req)
		var out struct {
			Active string `json:"active_tenant"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.Active, rec.Body.String()
	}
	if got, _ := as("northwind", "/app/api/schema"); got != "northwind" {
		t.Fatalf("own tenant: active_tenant = %q", got)
	}
	if got, _ := as("bluebird", "/app/api/schema"); got != "northwind" {
		t.Fatalf("another seat's tenant: active_tenant = %q", got)
	}
	// bluebird is on Team, northwind on Starter
	if _, body := as("bluebird", "/app/api/resources/billing"); !strings.Contains(body, "Starter") || strings.Contains(body, "Team") {
		t.Fatalf("owner asking for bluebird's billing: %.300s", body)
	}
}

// The Flutter app sends no tenant header until the user switches tenant,
// and offers a switch only with two tenants or more. So each tenant seat
// signs in, asks for its tenants, and gets its own data without a header.
func TestTenantSeatsFindTheirTenantWithoutAHeader(t *testing.T) {
	app := mustBuild(t)
	data := map[string]struct{ path, want string }{
		"owner":       {"/app/api/resources/billing", "Starter"},
		"client":      {"/app/api/resources/billing", "Team"},
		"agent":       {"/agent/api/resources/referral-codes", "ari-podcast"},
		"reseller":    {"/reseller/api/resources/partner-customers", "Bluebird Studio"},
		"distributor": {"/distributor/api/resources/my-resellers", "Pinecone Resellers"},
	}
	for _, s := range Seats {
		if s.Tenant == "" {
			continue
		}
		token := appTenant(t, app, s)
		d := data[s.Key]
		req := httptest.NewRequest("GET", d.path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		if rec := serve(app, req); rec.Code != 200 || !strings.Contains(rec.Body.String(), d.want) {
			t.Errorf("%s %s = %d %.300s, want %q", s.Key, d.path, rec.Code, rec.Body.String(), d.want)
		}
	}
	// Ari's dashboard: his stats and his referral links
	_, body := get(app, "/agent/api/widgets", seatByKey("agent"))
	var w struct {
		Widgets []struct {
			ID    string            `json:"id"`
			Stats []map[string]any  `json:"stats"`
			Items []json.RawMessage `json:"items"`
		} `json:"widgets"`
	}
	_ = json.Unmarshal([]byte(body), &w)
	got := map[string]int{}
	for _, x := range w.Widgets {
		got[x.ID] = len(x.Stats) + len(x.Items)
	}
	if got["partner-stats"] == 0 || got["partner-share"] < 2 {
		t.Fatalf("Ari's dashboard without a tenant header: %v", got)
	}
}

// Seat partners (seeded) get their seat's tenant; any other partner gets
// "org-" + its ID.
func TestPartnerSeatTenantsFollowEmail(t *testing.T) {
	app := mustBuild(t)
	ctx := context.Background()
	if p := partnerByEmail(t, app, "ari@agents.test"); p.TenantID != "org-p-ari" {
		t.Fatalf("seat partner tenant = %q", p.TenantID)
	}
	p, err := app.Partners.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "Other Agency", Email: "other@agents.test", Country: "DE"})
	if err != nil {
		t.Fatal(err)
	}
	if p, err = app.Partners.Approve(ctx, p.ID, partners.ApproveRequest{}); err != nil {
		t.Fatal(err)
	}
	if p.TenantID != "org-"+p.ID {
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

// seedNow is the fixed "now" of the seed tests.
var seedNow = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

func partnerByEmail(t *testing.T, app *App, email string) *partners.Partner {
	t.Helper()
	list, _, err := app.Partners.Partners(context.Background(), partners.PartnerQuery{PerPage: 1000})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range list {
		if strings.EqualFold(p.Email, email) {
			return p
		}
	}
	t.Fatalf("no partner %s", email)
	return nil
}

func seatByKey(key string) Seat {
	for _, s := range Seats {
		if s.Key == key {
			return s
		}
	}
	return Seat{}
}

// seedCounts are the customer and invoice counts of a seeded App.
func seedCounts(t *testing.T, app *App) (int, int) {
	t.Helper()
	ctx := context.Background()
	_, customers, err := app.Billing.Customers(ctx, saas.CustomerQuery{PerPage: 1})
	if err != nil {
		t.Fatal(err)
	}
	_, invoices, err := app.Billing.Invoices().Invoices(invoice.ForPlatform(ctx), invoice.Query{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	return customers, invoices
}

func TestSeedShape(t *testing.T) {
	app, err := Build(seedNow, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	b, m := app.Billing, app.Partners

	// plans: starter, team and business, each monthly and yearly
	plans, err := b.Plans(ctx)
	if err != nil || len(plans) != 3 {
		t.Fatalf("plans %d %v", len(plans), err)
	}
	planID := map[string]string{}
	for _, p := range plans {
		planID[p.Key] = p.ID
		prices, _ := b.Prices(ctx, p.ID)
		has := map[saas.Interval]bool{}
		for _, pr := range prices {
			has[pr.Interval] = true
		}
		if !has[saas.Monthly] || !has[saas.Yearly] {
			t.Errorf("plan %s prices %+v", p.Key, has)
		}
	}
	for _, k := range []string{"starter", "team", "business"} {
		if planID[k] == "" {
			t.Errorf("no plan %q", k)
		}
	}

	// customers in every state
	if _, n, _ := b.Customers(ctx, saas.CustomerQuery{PerPage: 1}); n < 30 {
		t.Errorf("customers %d", n)
	}
	subs, _, _ := b.Subscriptions(ctx, saas.SubscriptionQuery{PerPage: 1000})
	states := map[saas.Status]int{}
	for _, s := range subs {
		states[s.Status]++
	}
	for _, st := range []saas.Status{saas.Trialing, saas.Active, saas.PastDue, saas.Canceled} {
		if states[st] == 0 {
			t.Errorf("no %s subscription: %v", st, states)
		}
	}

	ari := partnerByEmail(t, app, "ari@agents.test")
	rae := partnerByEmail(t, app, "rae@stackshop.test")
	dan := partnerByEmail(t, app, "dan@widewave.test")
	for key, p := range map[string]*partners.Partner{"agent": ari, "reseller": rae, "distributor": dan} {
		if p.TenantID != seatByKey(key).Tenant || p.Status != partners.Active {
			t.Errorf("%s: tenant %q status %s", key, p.TenantID, p.Status)
		}
	}

	if s, err := b.LiveSubscription(ctx, "northwind"); err != nil || s.PlanID != planID["starter"] {
		t.Errorf("northwind %+v %v", s, err)
	}
	if s, err := b.LiveSubscription(ctx, "bluebird"); err != nil || s.BilledTo != rae.ID {
		t.Errorf("bluebird %+v %v", s, err)
	}

	// Ari: Silver, pinned; commissions on hold and paid, none test; last month's statement; two codes
	tier, err := m.Tier(ctx, ari.TierID)
	if err != nil || tier.Name != "Silver" || ari.Pin == nil || ari.Pin.TierID != ari.TierID {
		t.Errorf("ari tier %+v pin %+v %v", tier, ari.Pin, err)
	}
	comms, _, _ := m.Commissions(ctx, partners.CommissionQuery{PartnerID: ari.ID, PerPage: 1000})
	byStatus := map[partners.CommissionStatus]int{}
	for _, c := range comms {
		if c.Test {
			t.Errorf("test commission %s", c.ID)
		}
		byStatus[c.Status]++
	}
	if byStatus[partners.Pending] == 0 || byStatus[partners.Approved] == 0 {
		t.Errorf("ari commissions %v", byStatus)
	}
	if pos, _, _ := m.Payouts(ctx, ari.ID, 1, 10); len(pos) == 0 {
		t.Error("ari was never paid")
	}
	thisMonth := time.Date(seedNow.Year(), seedNow.Month(), 1, 0, 0, 0, 0, time.UTC)
	st, err := m.Statement(ctx, ari.ID, "USD", thisMonth.AddDate(0, -1, 0), thisMonth)
	if err != nil || len(st.Lines) == 0 {
		t.Errorf("ari last month's statement %+v %v", st, err)
	}
	if codes, _ := m.Codes(ctx, ari.ID); len(codes) < 2 {
		t.Errorf("ari codes %d", len(codes))
	}

	// Rae: 5 customers, 1 pending invitation
	if _, n, _ := m.ResellerCustomers(ctx, rae.ID, 1, 100); n != 5 {
		t.Errorf("rae customers %d", n)
	}
	invites, _, _ := m.CustomerInvites(ctx, rae.ID, 1, 100)
	pending := 0
	for _, i := range invites {
		if i.Status == partners.InvitePending {
			pending++
		}
	}
	if pending != 1 {
		t.Errorf("rae pending invitations %d", pending)
	}

	// Dan: the sub-reseller and one consolidated statement
	resellers, _ := m.Resellers(ctx, dan.ID)
	if len(resellers) != 1 {
		t.Fatalf("dan resellers %d", len(resellers))
	}
	sub := resellers[0]
	if sts, _, _ := m.Statements(ctx, partners.StatementQuery{BuyerID: dan.ID}); len(sts) != 1 {
		t.Errorf("dan statements %d", len(sts))
	}

	// a transfer of northwind to Rae waiting for consent
	trs, _, _ := m.Transfers(ctx, partners.TransferQuery{TenantID: "northwind", Status: partners.TransferRequested})
	if len(trs) != 1 || trs[0].ToPartnerID != rae.ID {
		t.Errorf("northwind transfers %+v", trs)
	}
	// Rae's access to bluebird
	grants, _, _ := m.AccessGrants(ctx, partners.AccessQuery{PartnerID: rae.ID, TenantID: "bluebird", Status: partners.AccessActive})
	if len(grants) != 1 {
		t.Errorf("rae grants on bluebird %d", len(grants))
	}

	// payout accounts on the test driver; Dan's waits for onboarding (Rae
	// bills her customers, so her panel has no payout account screen)
	for _, p := range []*partners.Partner{ari, rae, dan, sub} {
		acct, err := m.PayoutAccountOf(ctx, p.ID)
		if err != nil || acct.Driver != "test" {
			t.Errorf("%s payout account %+v %v", p.Email, acct, err)
			continue
		}
		if want := p.ID == dan.ID; want != (acct.Status == payment.AccountOnboarding) {
			t.Errorf("%s payout account %s", p.Email, acct.Status)
		}
	}

	// one draft batch of two payouts: Ari's ends in .13 (it fails), the
	// other goes through
	batches, _, _ := m.PayoutBatches(ctx, 1, 50)
	if len(batches) != 1 || batches[0].Status != payment.BatchDraft {
		t.Fatalf("batches %+v", batches)
	}
	pos, _ := m.BatchPayouts(ctx, batches[0].ID)
	fails := 0
	for _, p := range pos {
		if p.Amount%100 == 13 {
			fails++
			if p.PartnerID != ari.ID {
				t.Errorf("the .13 payout isn't Ari's: %+v", p)
			}
		}
	}
	if len(pos) != 2 || fails != 1 {
		t.Errorf("batch payouts %+v", pos)
	}

	// the same on every reset
	c1, i1 := seedCounts(t, app)
	again, err := Build(seedNow, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c2, i2 := seedCounts(t, again); c1 != c2 || i1 != i2 {
		t.Errorf("counts differ: %d/%d customers, %d/%d invoices", c1, c2, i1, i2)
	}
}

func mustLive(t *testing.T) *Live {
	t.Helper()
	l, err := NewLive(func(now time.Time) (*App, error) { return Build(now, nil) })
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func liveGet(l *Live, path, token string) int {
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.RemoteAddr = "198.51.100.4:5000"
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	return rec.Code
}

func TestResetRestoresTheSeed(t *testing.T) {
	l := mustLive(t)
	ctx := context.Background()
	b := l.app.Load().Billing
	starter := ""
	plans, _ := b.Plans(ctx)
	sub, err := b.LiveSubscription(ctx, "northwind")
	if err != nil {
		t.Fatal(err)
	}
	starter = sub.PlanID
	// The API path to cancel is awkward; cancel on the live App's manager.
	if _, err := b.Cancel(ctx, sub.ID, false, "test"); err != nil {
		t.Fatal(err)
	}
	if s, err := b.LiveSubscription(ctx, "northwind"); err == nil && s != nil && s.PlanID == starter {
		t.Fatalf("still live after cancel: %+v (%d plans)", s, len(plans))
	}
	if err := l.Reset(seedNow); err != nil {
		t.Fatal(err)
	}
	nb := l.app.Load().Billing
	if nb == b {
		t.Fatal("Reset kept the old App")
	}
	s, err := nb.LiveSubscription(ctx, "northwind")
	if err != nil {
		t.Fatal(err)
	}
	p, err := nb.Plan(ctx, s.PlanID)
	if err != nil || p.Key != "starter" {
		t.Fatalf("northwind plan = %+v %v", p, err)
	}
}

func TestTokenSurvivesReset(t *testing.T) {
	l := mustLive(t)
	if err := l.Reset(seedNow); err != nil {
		t.Fatal(err)
	}
	if code := liveGet(l, "/app/api/schema", "demo-owner"); code != 200 {
		t.Fatalf("schema after reset = %d", code)
	}
}

// A request that is in flight when Reset swaps the App finishes on the App
// it began on; the next request is served by the new one.
func TestResetDuringRequest(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	builds := 0
	l, err := NewLive(func(now time.Time) (*App, error) {
		a, err := Build(now, nil)
		if err != nil {
			return nil, err
		}
		builds++
		gen, real := builds, a.Handler
		a.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if gen == 1 {
				close(started)
				<-release // held until the swap is done
			}
			w.Header().Set("X-Gen", strconv.Itoa(gen))
			real.ServeHTTP(w, r)
		})
		return a, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	inflight := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest("GET", "/agent/api/schema", nil)
		req.Header.Set("Authorization", "Bearer demo-agent")
		req.RemoteAddr = "198.51.100.4:5000"
		rec := httptest.NewRecorder()
		l.ServeHTTP(rec, req)
		inflight <- rec
	}()
	<-started
	if err := l.Reset(seedNow); err != nil {
		t.Fatal(err)
	}
	close(release)
	rec := <-inflight
	if rec.Code != 200 || rec.Header().Get("X-Gen") != "1" {
		t.Fatalf("in-flight request = %d, served by gen %q; want 200 by gen 1", rec.Code, rec.Header().Get("X-Gen"))
	}
	req := httptest.NewRequest("GET", "/agent/api/schema", nil)
	req.Header.Set("Authorization", "Bearer demo-agent")
	req.RemoteAddr = "198.51.100.4:5000"
	after := httptest.NewRecorder()
	l.ServeHTTP(after, req)
	if after.Code != 200 || after.Header().Get("X-Gen") != "2" {
		t.Fatalf("request after reset = %d, gen %q; want 200 by gen 2", after.Code, after.Header().Get("X-Gen"))
	}
}

func TestNextReset(t *testing.T) {
	got := nextReset(time.Date(2026, 12, 20, 9, 15, 3, 0, time.UTC))
	if want := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("nextReset = %v", got)
	}
	got = nextReset(time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC))
	if want := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("on the hour: %v", got)
	}
}

// formPost posts a form the way a browser does: it first loads the start
// page for the CSRF cookie, then sends the cookie and the _token field,
// together with any extra cookies (the referral cookie).
func formPost(app *App, path string, form url.Values, extra ...*http.Cookie) *httptest.ResponseRecorder {
	return formPostFrom(app, "", path, form, extra...)
}

// formPostFrom is formPost from a given client address, to stay under the
// sandbox's per-IP write limit when a test posts many forms.
func formPostFrom(app *App, ip, path string, form url.Values, extra ...*http.Cookie) *httptest.ResponseRecorder {
	getHome := httptest.NewRequest("GET", "/", nil)
	getHome.RemoteAddr = ip
	home := serve(app, getHome)
	var token string
	var cookies []*http.Cookie
	for _, c := range home.Result().Cookies() {
		if c.Name == "XSRF-TOKEN" {
			token = c.Value
			cookies = append(cookies, c)
		}
	}
	f := url.Values{}
	for k, v := range form {
		f[k] = v
	}
	f.Set("_token", token)
	req := httptest.NewRequest("POST", path, strings.NewReader(f.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = ip
	for _, c := range append(cookies, extra...) {
		req.AddCookie(c)
	}
	return serve(app, req)
}

// referralCookies follows a partner's first referral link.
func referralCookies(t *testing.T, app *App, p *partners.Partner) []*http.Cookie {
	t.Helper()
	codes, err := app.Partners.Codes(context.Background(), p.ID)
	if err != nil || len(codes) == 0 {
		t.Fatalf("codes %v %v", codes, err)
	}
	u, err := url.Parse(app.Partners.ReferralLink(codes[0].ID))
	if err != nil {
		t.Fatal(err)
	}
	rec := serve(app, httptest.NewRequest("GET", u.Path, nil))
	if len(rec.Result().Cookies()) == 0 {
		t.Fatalf("referral link set no cookie: %d", rec.Code)
	}
	return rec.Result().Cookies()
}

func pendingCommissions(t *testing.T, app *App, p *partners.Partner) int {
	t.Helper()
	list, _, err := app.Partners.Commissions(context.Background(), partners.CommissionQuery{PartnerID: p.ID, PerPage: 10000})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range list {
		if c.Status == partners.Pending {
			n++
		}
	}
	return n
}

func allCommissions(t *testing.T, app *App, p *partners.Partner) int {
	t.Helper()
	_, total, err := app.Partners.Commissions(context.Background(), partners.CommissionQuery{PartnerID: p.ID, PerPage: 1})
	if err != nil {
		t.Fatal(err)
	}
	return total
}

func TestTrySignupCreditsTheAgent(t *testing.T) {
	app := mustBuild(t)
	ari := partnerByEmail(t, app, "ari@agents.test")
	before := pendingCommissions(t, app, ari)
	cookies := referralCookies(t, app, ari)
	rec := formPost(app, "/demo/signup", url.Values{"company": {"Test Co"}, "plan": {"team"}}, cookies...)
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "Signed up Test Co. Credited to Ari&#39;s referral link: a commission is now on hold.") {
		t.Fatalf("signup = %d %s", rec.Code, body)
	}
	if after := pendingCommissions(t, app, ari); after != before+1 {
		t.Fatalf("on-hold commissions %d -> %d", before, after)
	}
	c, err := app.Billing.CustomerByTenant(context.Background(), "try-1")
	if err != nil || c.Name != "Test Co" {
		t.Fatalf("customer %v %v", c, err)
	}
	sub, err := app.Billing.Subscription(context.Background(), mustSubID(t, app, c))
	if err != nil || sub.Status != saas.Active {
		t.Fatalf("subscription %+v %v", sub, err)
	}
}

func mustSubID(t *testing.T, app *App, c *saas.Customer) string {
	t.Helper()
	subs, _, err := app.Billing.Subscriptions(context.Background(), saas.SubscriptionQuery{CustomerID: c.ID})
	if err != nil || len(subs) != 1 {
		t.Fatalf("subscriptions %v %v", subs, err)
	}
	return subs[0].ID
}

func TestTrySignupWithoutReferral(t *testing.T) {
	app := mustBuild(t)
	ari := partnerByEmail(t, app, "ari@agents.test")
	before := allCommissions(t, app, ari)
	rec := formPost(app, "/demo/signup", url.Values{"company": {"Plain Co"}, "plan": {"starter"}})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "No referral link was used") {
		t.Fatalf("signup = %d %s", rec.Code, rec.Body.String())
	}
	if after := allCommissions(t, app, ari); after != before {
		t.Fatalf("commissions %d -> %d", before, after)
	}
}

func TestTrySignupCap(t *testing.T) {
	app := mustBuild(t)
	for i := range maxTrySignups {
		rec := formPostFrom(app, "198.51.100."+strconv.Itoa(10+i)+":5000", "/demo/signup", url.Values{"company": {"Co " + strconv.Itoa(i)}, "plan": {"starter"}})
		if rec.Code != 200 {
			t.Fatalf("signup %d = %d %s", i, rec.Code, rec.Body.String())
		}
	}
	rec := formPostFrom(app, "198.51.100.99:5000", "/demo/signup", url.Values{"company": {"One Too Many"}, "plan": {"starter"}})
	if rec.Code != 429 || !strings.Contains(rec.Body.String(), "The demo is full for this hour; it resets at 10:00 UTC.") {
		t.Fatalf("51st = %d %s", rec.Code, rec.Body.String())
	}
}

func TestTrySignupValidates(t *testing.T) {
	app := mustBuild(t)
	customers, _ := seedCounts(t, app)
	for _, f := range []url.Values{
		{"company": {""}, "plan": {"team"}},
		{"company": {"   "}, "plan": {"team"}},
		{"company": {strings.Repeat("x", 61)}, "plan": {"team"}},
		{"company": {"Fine Co"}, "plan": {"enterprise"}},
		{"company": {"Fine Co"}},
	} {
		if rec := formPost(app, "/demo/signup", f); rec.Code != 422 {
			t.Errorf("%v = %d", f, rec.Code)
		}
	}
	if after, _ := seedCounts(t, app); after != customers {
		t.Fatalf("customers %d -> %d", customers, after)
	}
}

func TestTrySignupNeedsCSRFToken(t *testing.T) {
	app := mustBuild(t)
	req := httptest.NewRequest("POST", "/demo/signup", strings.NewReader("company=Evil&plan=team"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if rec := serve(app, req); rec.Code != 403 {
		t.Fatalf("no token = %d", rec.Code)
	}
}

func TestOnboardVerifiesTheAccount(t *testing.T) {
	app := mustBuild(t)
	ctx := context.Background()
	dan := partnerByEmail(t, app, "dan@widewave.test")
	acct, err := app.Partners.PayoutAccountOf(ctx, dan.ID)
	if err != nil || acct.Status != payment.AccountOnboarding {
		t.Fatalf("before: %+v %v", acct, err)
	}
	if rec := serve(app, httptest.NewRequest("GET", "/demo/onboard?partner="+dan.ID+"&return=/distributor/", nil)); rec.Code != 200 ||
		!strings.Contains(rec.Body.String(), "Complete setup") {
		t.Fatalf("onboard page = %d %s", rec.Code, rec.Body.String())
	}
	rec := formPost(app, "/demo/onboard", url.Values{"partner": {dan.ID}, "return": {"/distributor/"}})
	if rec.Code != 303 || rec.Header().Get("Location") != "/distributor/" {
		t.Fatalf("redirect = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if acct, err = app.Partners.PayoutAccountOf(ctx, dan.ID); err != nil || acct.Status == payment.AccountOnboarding {
		t.Fatalf("after: %+v %v", acct, err)
	}
}

func TestOnboardOnlyFollowsLocalReturns(t *testing.T) {
	app := mustBuild(t)
	dan := partnerByEmail(t, app, "dan@widewave.test")
	for _, ret := range []string{"https://evil.test/", "//evil.test/", "/\\evil.test", "/\t/evil.test", "/\n/evil.test", "/\x7f/evil.test", "javascript:alert(1)", "", "reseller"} {
		rec := formPost(app, "/demo/onboard", url.Values{"partner": {dan.ID}, "return": {ret}})
		if rec.Code != 303 || rec.Header().Get("Location") != "/" {
			t.Errorf("return %q -> %d %q", ret, rec.Code, rec.Header().Get("Location"))
		}
	}
	if rec := formPost(app, "/demo/onboard", url.Values{"partner": {"nobody"}, "return": {"/"}}); rec.Code != 404 {
		t.Errorf("unknown partner = %d", rec.Code)
	}
}

func TestStartPageListsEverySeat(t *testing.T) {
	app := mustBuild(t)
	rec := serve(app, httptest.NewRequest("GET", "/", nil))
	body := rec.Body.String()
	if rec.Code != 200 {
		t.Fatalf("GET / = %d", rec.Code)
	}
	for _, s := range Seats {
		if !strings.Contains(body, s.Name) || !strings.Contains(body, `href="/`+s.Panel+`/"`) {
			t.Errorf("start page lacks %s (%s)", s.Name, s.Panel)
		}
	}
	for _, want := range []string{"Cloudly", "Sample data resets every hour", "Try a sign-up"} {
		if !strings.Contains(body, want) {
			t.Errorf("start page lacks %q", want)
		}
	}
}

func TestStatusEndpoint(t *testing.T) {
	app := mustBuild(t)
	rec := serve(app, httptest.NewRequest("GET", "/demo/status", nil))
	var got map[string]int
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got["reset_every_minutes"] != 60 || got["next_reset_minutes"] < 0 || got["next_reset_minutes"] > 60 {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestPanelOnboardingGoesThroughTheStandIn(t *testing.T) {
	app := mustBuild(t)
	ctx := context.Background()
	dan, seat := partnerByEmail(t, app, "dan@widewave.test"), seatByKey("distributor")
	account := func() map[string]any {
		t.Helper()
		list := rows(t, must(t, app, seat, "GET", "/distributor/api/resources/partner-payout-account", nil))
		if len(list) != 1 {
			t.Fatalf("Dan's payout account screen: %+v", list)
		}
		return list[0]
	}
	// the row Dan's panel shows, with "Finish at the gateway"
	row := account()
	link := field(row, "onboard_link")
	if field(row, "state") != "Finish setting up" || link == "" {
		t.Fatalf("Dan's payout account: %+v", row)
	}
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	rec := serve(app, httptest.NewRequest("GET", u.RequestURI(), nil))
	loc := rec.Header().Get("Location")
	if rec.Code != 303 || !strings.HasPrefix(loc, "/demo/onboard?") {
		t.Fatalf("return route = %d %q (link %s)", rec.Code, loc, link)
	}
	page := serve(app, httptest.NewRequest("GET", loc, nil))
	if page.Code != 200 || !strings.Contains(page.Body.String(), "Complete setup") {
		t.Fatalf("onboard page = %d %s", page.Code, page.Body.String())
	}
	lu, _ := url.Parse(loc)
	q := lu.Query()
	post := formPost(app, "/demo/onboard", url.Values{"account": {q.Get("account")}, "return": {q.Get("return")}})
	next := post.Header().Get("Location")
	if post.Code != 303 || !strings.Contains(next, "via=demo") {
		t.Fatalf("complete = %d %q", post.Code, next)
	}
	// the marked return route is the real one: it syncs and goes back to
	// Dan's payout account screen
	done := serve(app, httptest.NewRequest("GET", next, nil))
	back := done.Header().Get("Location")
	if done.Code != 303 || !strings.HasPrefix(back, "/distributor/") || !strings.HasSuffix(back, "partner-payout-account") {
		t.Fatalf("marked return = %d %q", done.Code, back)
	}
	// and that page opens for Dan (this build has no Flutter: the web panel)
	req := httptest.NewRequest("GET", back, nil)
	req.Header.Set("Authorization", "Bearer demo-"+seat.Key)
	if rec := serve(app, req); rec.Code != 200 {
		t.Fatalf("GET %s = %d", back, rec.Code)
	}
	acct, err := app.Partners.PayoutAccountOf(ctx, dan.ID)
	if err != nil || acct.Status == payment.AccountOnboarding {
		t.Fatalf("after: %+v %v", acct, err)
	}
	// and the panel, refreshed on return, shows it set up
	if row = account(); field(row, "state") == "Finish setting up" || field(row, "onboard_link") != "" {
		t.Fatalf("Dan's payout account after: %+v", row)
	}
}

// The live loop syncs payout statuses, as a deployment's scheduler would:
// a sent batch's paying payout reads paid without anyone pressing a button.
// It stops when its context ends.
func TestLiveSyncsPayouts(t *testing.T) {
	l := mustLive(t)
	l.syncEvery = 10 * time.Millisecond
	app := l.app.Load()
	ctx := context.Background()
	batches, _, _ := app.Partners.PayoutBatches(ctx, 1, 50)
	if len(batches) != 1 {
		t.Fatalf("batches %+v", batches)
	}
	must(t, app, seatByKey("platform"), "POST", "/platform/api/resources/partner-payout-batches/"+batches[0].ID+"/actions/send", nil)
	pos, _ := app.Partners.BatchPayouts(ctx, batches[0].ID)
	paying := ""
	for _, p := range pos {
		if p.Amount%100 != 13 {
			paying = p.ID
		}
	}
	if p, _ := app.Partners.Payout(ctx, paying); p == nil || p.Status == "paid" {
		t.Fatalf("before the loop: %+v", p)
	}

	run, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { l.loop(run); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if p, _ := app.Partners.Payout(ctx, paying); p != nil && p.Status == "paid" {
			break
		}
		if time.Now().After(deadline) {
			stop()
			t.Fatal("the paying payout never read paid")
		}
		time.Sleep(5 * time.Millisecond)
	}
	stop()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the loop did not stop")
	}
}

// widgetStats is the labels and values of a panel's stats widgets as a
// seat sees them.
func widgetStats(t *testing.T, app *App, s Seat) map[string]string {
	t.Helper()
	code, body := get(app, "/"+s.Panel+"/api/widgets", s)
	var w struct {
		Widgets []struct {
			Stats []struct {
				Label string `json:"label"`
				Value string `json:"value"`
			} `json:"stats"`
		} `json:"widgets"`
	}
	if err := json.Unmarshal([]byte(body), &w); code != 200 || err != nil {
		t.Fatalf("%s widgets = %d %s", s.Key, code, body)
	}
	out := map[string]string{}
	for _, x := range w.Widgets {
		for _, st := range x.Stats {
			out[st.Label] = st.Value
		}
	}
	return out
}

// The customers' dashboard shows the plan, its state and what is due.
func TestCustomerDashboard(t *testing.T) {
	app := mustBuild(t)
	if got := widgetStats(t, app, seatByKey("owner")); got["Plan"] != "Starter" || got["Amount due"] == "" {
		t.Errorf("Omar's dashboard %v", got)
	}
	if got := widgetStats(t, app, seatByKey("client")); got["Plan"] != "Team" {
		t.Errorf("Chloe's dashboard %v", got)
	}
}

// dashboard is a seat's widgets by heading (or ID when it has none), each
// with how many stats or items it shows.
func dashboard(t *testing.T, app *App, s Seat) map[string]int {
	t.Helper()
	code, body := get(app, "/"+s.Panel+"/api/widgets", s)
	var w struct {
		Widgets []struct {
			ID      string            `json:"id"`
			Heading string            `json:"heading"`
			Stats   []json.RawMessage `json:"stats"`
			Items   []json.RawMessage `json:"items"`
		} `json:"widgets"`
	}
	if err := json.Unmarshal([]byte(body), &w); code != 200 || err != nil {
		t.Fatalf("%s widgets = %d %.300s", s.Key, code, body)
	}
	out := map[string]int{}
	for _, x := range w.Widgets {
		out[payment.Pick(x.Heading, x.ID)] = len(x.Stats) + len(x.Items)
	}
	return out
}

// Every partner seat has a next tier to work towards, and stays on its
// own tier in the seed (Rae's discount, and so her margin, is her
// tier's). Dan's dashboard shows his stats.
func TestPartnerSeatsSeeANextTier(t *testing.T) {
	app := mustBuild(t)
	ctx := context.Background()
	for key, tier := range map[string]string{"agent": "Silver", "reseller": "Registered", "distributor": "Distributor"} {
		s := seatByKey(key)
		if d := dashboard(t, app, s); d["Next tier"] == 0 || d["partner-stats"] == 0 {
			t.Errorf("%s's dashboard %v", key, d)
		}
		p := partnerByEmail(t, app, s.Email)
		if got, err := app.Partners.Tier(ctx, p.TierID); err != nil || got.Name != tier {
			t.Errorf("%s's tier %+v %v, want %s", key, got, err, tier)
		}
	}
}

// With the Flutter build, the onboarding return is the Flutter client's
// page address for Dan's payout account screen.
func TestFlutterOnboardingReturnsToTheScreen(t *testing.T) {
	app, err := Build(time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC), fstest.MapFS{"index.html": {Data: []byte("<html><head></head><body></body></html>")}})
	if err != nil {
		t.Fatal(err)
	}
	dan := partnerByEmail(t, app, "dan@widewave.test")
	must(t, app, seatByKey("distributor"), "GET", "/distributor/api/resources/partner-payout-account", nil)
	acct, err := app.Partners.PayoutAccountOf(context.Background(), dan.ID)
	if err != nil || acct.Data["return_url"] != "/distributor/#/resources/partner-payout-account" {
		t.Fatalf("return URL %q %v", acct.Data["return_url"], err)
	}
}

func TestPublicURL(t *testing.T) {
	t.Setenv("DEMO_BASE_URL", "")
	if got := publicURL(); got != defaultBaseURL {
		t.Fatalf("without DEMO_BASE_URL, publicURL = %q, want %q", got, defaultBaseURL)
	}
	t.Setenv("DEMO_BASE_URL", "https://demo.example.test")
	if got := publicURL(); got != "https://demo.example.test" {
		t.Fatalf("publicURL = %q, want the DEMO_BASE_URL value", got)
	}
}

// An archived monthly price doesn't break "Try a sign-up": the plan reads
// as not available, no slot is used and no customer is made.
func TestTrySignupWithAnArchivedPrice(t *testing.T) {
	app := mustBuild(t)
	id := priceID(t, app, "starter", saas.Monthly)
	must(t, app, seatByKey("platform"), "POST", "/platform/api/resources/prices/"+id+"/actions/archive", nil)
	customers, _ := seedCounts(t, app)
	rec := formPost(app, "/demo/signup", url.Values{"company": {"Late Co"}, "plan": {"starter"}})
	if rec.Code != 422 || !strings.Contains(rec.Body.String(), "The Starter plan can&#39;t be signed up for right now. Pick another plan.") {
		t.Fatalf("signup = %d %s", rec.Code, rec.Body.String())
	}
	if after, _ := seedCounts(t, app); after != customers {
		t.Fatalf("customers %d -> %d", customers, after)
	}
	if n := app.tries.taken(); n != 0 {
		t.Fatalf("%d sign-up slots used", n)
	}
	// another plan still signs up, as try-1
	if rec := formPost(app, "/demo/signup", url.Values{"company": {"Team Co"}, "plan": {"team"}}); rec.Code != 200 {
		t.Fatalf("team signup = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := app.Billing.CustomerByTenant(context.Background(), "try-1"); err != nil {
		t.Fatalf("try-1: %v", err)
	}
}

// One address may sign up 5 companies per App; others still can, and the
// refused ones use none of the 50.
func TestTrySignupCapPerAddress(t *testing.T) {
	app := mustBuild(t)
	const ip = "203.0.113.7:5000"
	for i := range maxTrySignupsPerIP {
		if rec := formPostFrom(app, ip, "/demo/signup", url.Values{"company": {"Co " + strconv.Itoa(i)}, "plan": {"starter"}}); rec.Code != 200 {
			t.Fatalf("signup %d = %d %s", i, rec.Code, rec.Body.String())
		}
	}
	rec := formPostFrom(app, ip, "/demo/signup", url.Values{"company": {"Sixth Co"}, "plan": {"starter"}})
	if rec.Code != 429 || !strings.Contains(rec.Body.String(), "Your address has made 5 sign-ups this hour, the most the demo allows. It resets at 10:00 UTC.") {
		t.Fatalf("6th = %d %s", rec.Code, rec.Body.String())
	}
	if n := app.tries.taken(); n != maxTrySignupsPerIP {
		t.Fatalf("slots used = %d", n)
	}
	if rec := formPostFrom(app, "203.0.113.8:5000", "/demo/signup", url.Values{"company": {"Other Co"}, "plan": {"starter"}}); rec.Code != 200 {
		t.Fatalf("another address = %d %s", rec.Code, rec.Body.String())
	}
}

// "Verify domain" asks no DNS server: the demo says domains can't be
// verified here.
func TestVerifyDomainLooksNothingUp(t *testing.T) {
	app := mustBuild(t)
	rae, seat := partnerByEmail(t, app, "rae@stackshop.test"), seatByKey("reseller")
	must(t, app, seat, "PUT", "/reseller/api/resources/partner-brand/"+rae.ID,
		map[string]any{"name": "StackShop", "domain": "billing.stackshop.invalid"})
	code, body := call(app, seat, "POST", "/reseller/api/resources/partner-brand/"+rae.ID+"/actions/verify", nil)
	if code == 200 || !strings.Contains(body, "Domains can't be verified in the demo.") {
		t.Fatalf("verify = %d %s", code, body)
	}
	if p, err := app.Partners.Partner(context.Background(), rae.ID); err != nil || !p.Brand.DomainVerifiedAt.IsZero() {
		t.Fatalf("after verify: %+v %v", p, err)
	}
}

// A tick of the live loop that panics is logged and the loop goes on: a
// panicking payout sync doesn't stop the loop, and a panicking build keeps
// the old App and lets the next reset run.
func TestLiveLoopSurvivesPanics(t *testing.T) {
	good := mustBuild(t)
	builds := 0
	l := &Live{syncEvery: 2 * time.Millisecond, build: func(time.Time) (*App, error) {
		builds++
		if builds == 1 {
			panic("build blew up")
		}
		return good, nil
	}}
	broken := &App{} // nil Payments: SyncPayouts panics
	l.app.Store(broken)
	run, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { l.loop(run); close(done) }()
	time.Sleep(30 * time.Millisecond) // several panicking syncs
	stop()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the loop did not stop")
	}

	l.resetTick(seedNow)
	if l.app.Load() != broken {
		t.Fatal("a panicking build replaced the App")
	}
	l.resetTick(seedNow)
	if l.app.Load() != good {
		t.Fatal("the reset after a panic did not run")
	}
}

// The countdown is whole minutes rounded up, at most 60: 60 on the hour,
// 45 at 9:15:03, 1 a second before the reset.
func TestStatusCountdown(t *testing.T) {
	app := mustBuild(t)
	for at, want := range map[time.Time]int{
		time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC):  60,
		time.Date(2026, 12, 20, 9, 15, 3, 0, time.UTC):  45,
		time.Date(2026, 12, 20, 9, 59, 59, 0, time.UTC): 1,
	} {
		app.clock.set(at)
		rec := serve(app, httptest.NewRequest("GET", "/demo/status", nil))
		var got map[string]int
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got["next_reset_minutes"] != want {
			t.Errorf("at %s: %s, want %d minutes", at.Format("15:04:05"), rec.Body.String(), want)
		}
	}
}
