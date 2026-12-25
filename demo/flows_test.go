package main

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/golaravel/gofilament-affiliates/partners"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
	"github.com/hmmdlthf/golaravel/pkg/payment"
)

// The flows of the spec, driven through the panels' HTTP API as the
// Flutter admin drives them: as a seat, with its token and no tenant
// header (the app sends one only once the user switches tenant), so the
// panel must find the seat's tenant itself.

// call sends a JSON request as a seat, as the app does.
func call(app *App, s Seat, method, path string, body any) (int, string) {
	var r *strings.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = strings.NewReader(string(b))
	} else {
		r = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, r)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer demo-"+s.Key)
	req.Header.Set("User-Agent", "DemoFlows/1")
	rec := serve(app, req)
	return rec.Code, rec.Body.String()
}

// appTenant signs a seat in and asks its panel for its tenants, as the app
// does on start; the seat's own tenant must be the one listed and the
// active one. It returns the token the app goes on with.
func appTenant(t *testing.T, app *App, s Seat) string {
	t.Helper()
	code, body := post(app, "/"+s.Panel+"/api/login", map[string]string{"email": s.Email, "password": demoPassword})
	var login struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(body), &login); code != 200 || err != nil || login.Token == "" {
		t.Fatalf("%s: login = %d %s", s.Key, code, body)
	}
	req := httptest.NewRequest("GET", "/"+s.Panel+"/api/tenants", nil)
	req.Header.Set("Authorization", "Bearer "+login.Token)
	rec := serve(app, req)
	var out struct {
		Active  string `json:"active_tenant"`
		Tenants []struct {
			Key string `json:"key"`
		} `json:"tenants"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); rec.Code != 200 || err != nil {
		t.Fatalf("%s: tenants = %d %s", s.Key, rec.Code, rec.Body.String())
	}
	if len(out.Tenants) != 1 || out.Tenants[0].Key != s.Tenant || out.Active != s.Tenant {
		t.Fatalf("%s: tenants %s, want only and active %q", s.Key, rec.Body.String(), s.Tenant)
	}
	return login.Token
}

// must is call that fails the test on anything but a 2xx.
func must(t *testing.T, app *App, s Seat, method, path string, body any) string {
	t.Helper()
	code, out := call(app, s, method, path, body)
	if code < 200 || code >= 300 {
		t.Fatalf("%s %s as %s: %d %s", method, path, s.Key, code, out)
	}
	return out
}

// rows decodes a resource list's data.
func rows(t *testing.T, body string) []map[string]any {
	t.Helper()
	var out struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("list: %v: %s", err, body)
	}
	return out.Data
}

func field(r map[string]any, k string) string {
	s, _ := r[k].(string)
	return s
}

// local strips the demo's base URL from a link.
func local(link string) string {
	if u, err := url.Parse(link); err == nil && u.Host != "" {
		return u.RequestURI()
	}
	return link
}

// browse GETs a page as a browser would, following redirects, and returns
// the last page.
func browse(t *testing.T, app *App, link string) string {
	t.Helper()
	page, _ := browseTo(t, app, link)
	return page
}

// browseTo is browse that also returns where the browser ended up.
func browseTo(t *testing.T, app *App, link string) (string, string) {
	t.Helper()
	path := local(link)
	for range 10 {
		rec := serve(app, httptest.NewRequest("GET", path, nil))
		if rec.Code >= 300 && rec.Code < 400 {
			path = local(rec.Header().Get("Location"))
			continue
		}
		if rec.Code != 200 {
			t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.String(), path
	}
	t.Fatalf("too many redirects from %s", link)
	return "", ""
}

var payButton = regexp.MustCompile(`<a class="btn pay" href="([^"]+)"`)

// payOnTestPage opens a link that leads to the test gateway's checkout page
// and presses its Pay button. It returns where the payer lands.
func payOnTestPage(t *testing.T, app *App, link string) string {
	t.Helper()
	page := browse(t, app, link)
	m := payButton.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no Pay button on the test page: %s", page)
	}
	_, landed := browseTo(t, app, html.UnescapeString(m[1]))
	return landed
}

func priceID(t *testing.T, app *App, plan string, interval saas.Interval) string {
	t.Helper()
	ctx := context.Background()
	plans, err := app.Billing.Plans(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range plans {
		if p.Key != plan {
			continue
		}
		prices, _ := app.Billing.Prices(ctx, p.ID)
		for _, pr := range prices {
			if pr.Interval == interval {
				return pr.ID
			}
		}
	}
	t.Fatalf("no %s %s price", plan, interval)
	return ""
}

// ---- the flows ------------------------------------------------------------------

// flowUpgradeAndPay: the owner moves northwind from Starter to Team now.
// Northwind has no card, so the prorated invoice stays open; the owner pays
// it from the invoices screen with the test card.
func flowUpgradeAndPay(t *testing.T, app *App) {
	t.Helper()
	ctx := context.Background()
	owner := seatByKey("owner")
	appTenant(t, app, owner)
	subs := rows(t, must(t, app, owner, "GET", "/app/api/resources/billing", nil))
	if len(subs) != 1 || field(subs[0], "plan_name") != "Starter" {
		t.Fatalf("northwind's subscription: %+v", subs)
	}
	subID := field(subs[0], "id")
	team := priceID(t, app, "team", saas.Monthly)
	must(t, app, owner, "POST", "/app/api/resources/billing/"+subID+"/actions/change_plan",
		map[string]any{"price_id": team, "when": "now"})

	s, err := app.Billing.Subscription(ctx, subID)
	if err != nil || s.PriceID != team {
		t.Fatalf("after the change %+v %v", s, err)
	}
	// the prorated invoice is open on the invoices screen, with a pay link
	var open map[string]any
	for _, r := range rows(t, must(t, app, owner, "GET", "/app/api/resources/billing-invoices", nil)) {
		if field(r, "id") == s.LatestInvoiceID {
			open = r
		}
	}
	if open == nil || field(open, "status") != "open" || field(open, "pay_link") == "" {
		t.Fatalf("the prorated invoice on the screen: %+v", open)
	}
	inv, err := app.Billing.Invoices().Invoice(invoice.ForPlatform(ctx), s.LatestInvoiceID)
	if err != nil || !strings.Contains(inv.Lines[len(inv.Lines)-1].Description, "Remaining time on Team") || inv.AmountDue <= 0 {
		t.Fatalf("prorated invoice %+v %v", inv, err)
	}

	// back in the customers' panel, not on the demo's start page
	if landed := payOnTestPage(t, app, field(open, "pay_link")); !strings.HasPrefix(landed, "/app/") {
		t.Fatalf("after paying the owner lands on %q", landed)
	}

	if inv, _ = app.Billing.Invoices().Invoice(invoice.ForPlatform(ctx), inv.ID); inv.Status != invoice.Paid {
		t.Fatalf("after paying: invoice %s", inv.Status)
	}
	if s, _ = app.Billing.Subscription(ctx, subID); s.Status != saas.Active {
		t.Fatalf("after paying: subscription %s", s.Status)
	}
	for _, r := range rows(t, must(t, app, owner, "GET", "/app/api/resources/billing-invoices", nil)) {
		if field(r, "id") == inv.ID && field(r, "status") != "paid" {
			t.Fatalf("invoices screen after paying: %+v", r)
		}
	}
}

func TestFlowUpgradeAndPay(t *testing.T) { flowUpgradeAndPay(t, mustBuild(t)) }

// flowPayoutBatch: the platform sends the draft batch of two payouts.
// Ari's ends in .13, which the test driver fails on sending; the other
// (Bea's) is processing until a status sync (Payments.SyncPayouts,
// standing in for the scheduler) reports it paid.
func flowPayoutBatch(t *testing.T, app *App) {
	t.Helper()
	ctx := context.Background()
	platform, agent := seatByKey("platform"), seatByKey("agent")
	ari := partnerByEmail(t, app, "ari@agents.test")
	var batchID string
	for _, r := range rows(t, must(t, app, platform, "GET", "/platform/api/resources/partner-payout-batches", nil)) {
		if field(r, "status") == string(payment.BatchDraft) {
			batchID = field(r, "id")
		}
	}
	if batchID == "" {
		t.Fatal("no draft batch on the screen")
	}
	pos, _ := app.Partners.BatchPayouts(ctx, batchID)
	if len(pos) != 2 {
		t.Fatalf("batch payouts %+v", pos)
	}
	var failing, paying string
	for _, p := range pos {
		if p.Amount%100 == 13 && p.PartnerID == ari.ID {
			failing = p.ID
		} else if p.Amount%100 != 13 {
			paying = p.ID
		}
	}
	if failing == "" || paying == "" {
		t.Fatalf("batch payouts %+v", pos)
	}
	must(t, app, platform, "POST", "/platform/api/resources/partner-payout-batches/"+batchID+"/actions/send", nil)
	if _, err := app.Payments.SyncPayouts(ctx, 100); err != nil {
		t.Fatal(err)
	}

	// staff see one paid and one failed
	status := map[string]string{}
	for _, r := range rows(t, must(t, app, platform, "GET", "/platform/api/resources/partner-payouts?per_page=100", nil)) {
		status[field(r, "id")] = field(r, "status_text")
	}
	if status[paying] != "Paid" || !strings.HasPrefix(status[failing], "Failed") {
		t.Fatalf("payouts on the staff screen: paying %q, failing %q", status[paying], status[failing])
	}
	// Ari sees his failed
	mine := map[string]string{}
	for _, r := range rows(t, must(t, app, agent, "GET", "/agent/api/resources/partner-payouts", nil)) {
		mine[field(r, "id")] = field(r, "status_text")
	}
	if !strings.HasPrefix(mine[failing], "Failed") {
		t.Fatalf("the .13 payout on Ari's screen: %v", mine)
	}
	if p, _ := app.Partners.Payout(ctx, failing); p.Status != "failed" {
		t.Fatalf("the .13 payout %+v", p)
	}
	if p, _ := app.Partners.Payout(ctx, paying); p.Status != "paid" {
		t.Fatalf("the other payout %+v", p)
	}
}

func TestFlowPayoutBatch(t *testing.T) { flowPayoutBatch(t, mustBuild(t)) }

// flowResellerOrders: Rae adds a client and orders Team for it. Rae bills
// her customers herself (partner_bills): the platform bills her the
// wholesale price, list less her tier's 20%, and she keeps the difference.
func flowResellerOrders(t *testing.T, app *App) {
	t.Helper()
	ctx := context.Background()
	reseller := seatByKey("reseller")
	rae := partnerByEmail(t, app, "rae@stackshop.test")
	appTenant(t, app, reseller)
	must(t, app, reseller, "POST", "/reseller/api/resources/partner-customers",
		map[string]any{"name": "Quartz Kiln Co", "email": "it@quartz-kiln.test", "country": "GB", "currency": "USD"})
	tenant := ""
	for _, r := range rows(t, must(t, app, reseller, "GET", "/reseller/api/resources/partner-customers", nil)) {
		if field(r, "name") == "Quartz Kiln Co" {
			tenant = field(r, "id")
		}
	}
	if tenant == "" {
		t.Fatal("the new client isn't on Rae's list")
	}
	team := priceID(t, app, "team", saas.Monthly)
	must(t, app, reseller, "POST", "/reseller/api/resources/partner-customers/"+tenant+"/actions/order",
		map[string]any{"price_id": team, "quantity": "1", "trial_days": "0"})

	s, err := app.Billing.LiveSubscription(ctx, tenant)
	if err != nil || s.PriceID != team || s.BilledTo != rae.ID || s.Status != saas.Active {
		t.Fatalf("ordered %+v %v", s, err)
	}
	for _, r := range rows(t, must(t, app, reseller, "GET", "/reseller/api/resources/partner-customers", nil)) {
		if field(r, "id") == tenant && (field(r, "plan") != "Team" || field(r, "status") != "Active") {
			t.Fatalf("the client on Rae's list: %+v", r)
		}
	}
	// what the platform bills Rae for it: list price less her discount
	all, _, err := app.Partners.Charges(ctx, partners.ChargeQuery{BuyerID: rae.ID, PerPage: 1000})
	var charges []*partners.Charge
	for _, c := range all {
		if c.TenantID == tenant {
			charges = append(charges, c)
		}
	}
	if err != nil || len(charges) != 1 || charges[0].Amount != 4900*80/100 {
		t.Fatalf("Rae's charges for the client %+v %v", charges, err)
	}
	// and her margin on Team, as her prices screen shows it
	margin := ""
	for _, r := range rows(t, must(t, app, reseller, "GET", "/reseller/api/resources/my-prices", nil)) {
		if field(r, "id") == team {
			margin = field(r, "margin")
		}
	}
	if margin != "USD 9.80" {
		t.Fatalf("Rae's margin on Team: %q", margin)
	}
}

func TestFlowResellerOrders(t *testing.T) { flowResellerOrders(t, mustBuild(t)) }

// northwindTransfer is the seeded request of Rae's to take northwind over.
func northwindTransfer(t *testing.T, app *App) string {
	t.Helper()
	for _, r := range rows(t, must(t, app, seatByKey("owner"), "GET", "/app/api/resources/billing-partner", nil)) {
		if field(r, "kind") == "transfer" {
			return field(r, "id")
		}
	}
	t.Fatal("no transfer on northwind's partner screen")
	return ""
}

// flowTransferAccept: the owner accepts. Northwind has a paid-up period, so
// the move is scheduled for its end; staff move it now, and Rae is
// northwind's partner of record.
func flowTransferAccept(t *testing.T, app *App) {
	t.Helper()
	ctx := context.Background()
	rae := partnerByEmail(t, app, "rae@stackshop.test")
	id := northwindTransfer(t, app)
	// northwind is a direct customer: its Accept doesn't mention a current
	// partner
	if list := must(t, app, seatByKey("owner"), "GET", "/app/api/resources/billing-partner", nil); !strings.Contains(list, `"accept_transfer"`) ||
		strings.Contains(list, `"accept_transfer_partner"`) {
		t.Fatalf("northwind's accept actions: %s", list)
	}
	must(t, app, seatByKey("owner"), "POST", "/app/api/resources/billing-partner/"+id+"/actions/accept_transfer", nil)
	tr, err := app.Partners.Transfer(ctx, id)
	if err != nil || tr.Status != partners.TransferScheduled || tr.ConsentBy == "" {
		t.Fatalf("after accepting %+v %v", tr, err)
	}
	must(t, app, seatByKey("platform"), "POST", "/platform/api/resources/partner-transfers/"+id+"/actions/now", nil)
	if tr, _ = app.Partners.Transfer(ctx, id); tr.Status != partners.TransferCompleted {
		t.Fatalf("after moving it now: %s", tr.Status)
	}
	if att, err := app.Partners.AttributionFor(ctx, "northwind"); err != nil || att.PartnerID != rae.ID {
		t.Fatalf("northwind's partner %+v %v", att, err)
	}
}

// flowTransferDecline: the owner says no. Northwind is a direct customer,
// so no partner can dispute; the customer's own refusal is "decline".
func flowTransferDecline(t *testing.T, app *App) {
	t.Helper()
	ctx := context.Background()
	id := northwindTransfer(t, app)
	must(t, app, seatByKey("owner"), "POST", "/app/api/resources/billing-partner/"+id+"/actions/decline_transfer", nil)
	if tr, _ := app.Partners.Transfer(ctx, id); tr.Status != partners.TransferDeclined {
		t.Fatalf("after declining: %s", tr.Status)
	}
	if att, err := app.Partners.AttributionFor(ctx, "northwind"); !errors.Is(err, partners.ErrNotFound) {
		t.Fatalf("northwind has a partner: %+v %v", att, err)
	}
}

func TestFlowTransferConsent(t *testing.T) { flowTransferAccept(t, mustBuild(t)) }
func TestFlowTransferDecline(t *testing.T) {
	app := mustBuild(t)
	flowTransferDecline(t, app)
	seatsWork(t, app)
}

// flowDelegatedAccess: Rae opens bluebird from her customers list. The
// delegation token works in bluebird's workspace and nowhere else.
func flowDelegatedAccess(t *testing.T, app *App) {
	t.Helper()
	link := ""
	for _, r := range rows(t, must(t, app, seatByKey("reseller"), "GET", "/reseller/api/resources/partner-customers", nil)) {
		if field(r, "id") == "bluebird" {
			link = field(r, "open_link")
		}
	}
	token, ok := strings.CutPrefix(link, "/app/delegate?token=")
	if !ok {
		t.Fatalf("bluebird's open link: %q", link)
	}
	token, _ = url.QueryUnescape(token)
	as := func(tenant, path string) (int, string) {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("X-Delegation-Token", token)
		if tenant != "" {
			req.Header.Set("X-Tenant-ID", tenant)
		}
		rec := serve(app, req)
		return rec.Code, rec.Body.String()
	}
	// with the tenant named, and without (as the app sends it)
	for _, tenant := range []string{"bluebird", ""} {
		code, body := as(tenant, "/app/api/schema")
		var schema struct {
			Active string `json:"active_tenant"`
		}
		_ = json.Unmarshal([]byte(body), &schema)
		if code != 200 || schema.Active != "bluebird" {
			t.Fatalf("delegate in bluebird (header %q): %d %.300s", tenant, code, body)
		}
		if code, body := as(tenant, "/app/api/tenants"); code != 200 || !strings.Contains(body, `"key":"bluebird"`) {
			t.Fatalf("delegate's tenants (header %q): %d %.300s", tenant, code, body)
		}
	}
	if code, body := as("", "/app/api/resources/billing"); code != 200 || !strings.Contains(body, "Team") {
		t.Fatalf("delegate reads bluebird's billing: %d %.300s", code, body)
	}
	// the token is for bluebird only: another tenant is refused
	for _, path := range []string{"/app/api/schema", "/app/api/resources/billing"} {
		if code, body := as("northwind", path); code != 403 {
			t.Fatalf("delegate in northwind %s: %d %.300s", path, code, body)
		}
	}
}

func TestFlowDelegatedAccess(t *testing.T) { flowDelegatedAccess(t, mustBuildToday(t)) }

// flowAgreementClickwrap: the platform publishes a new agent agreement that
// everyone must accept; Ari sees it pending and accepts it in his panel.
func flowAgreementClickwrap(t *testing.T, app *App) {
	t.Helper()
	ctx := context.Background()
	agent := seatByKey("agent")
	ari := partnerByEmail(t, app, "ari@agents.test")
	appTenant(t, app, agent)
	before, _ := app.Partners.Acceptances(ctx, ari.ID)
	must(t, app, seatByKey("platform"), "POST", "/platform/api/resources/partner-agreements", map[string]any{
		"kind": "agent", "key": partners.AgreementKeyPartner, "title": "Cloudly agent agreement (2027)", "required": true,
		"body": "{{partner.name}} refers customers to Cloudly and earns {{commission.rate}} of what they pay, from January 2027."})
	pending, err := app.Partners.PendingAgreements(ctx, ari.ID)
	if err != nil || len(pending) != 1 || pending[0].Title != "Cloudly agent agreement (2027)" {
		t.Fatalf("pending for Ari %+v %v", pending, err)
	}
	var row map[string]any
	for _, r := range rows(t, must(t, app, agent, "GET", "/agent/api/resources/partner-agreements", nil)) {
		if field(r, "id") == pending[0].ID {
			row = r
		}
	}
	if row == nil || !strings.Contains(must(t, app, agent, "GET", "/agent/api/resources/partner-agreements", nil), "To accept") {
		t.Fatalf("the new version on Ari's screen: %+v", row)
	}
	must(t, app, agent, "POST", "/agent/api/resources/partner-agreements/"+pending[0].ID+"/actions/accept", nil)
	after, _ := app.Partners.Acceptances(ctx, ari.ID)
	if len(after) != len(before)+1 {
		t.Fatalf("acceptances %d, then %d", len(before), len(after))
	}
	found := false
	for _, a := range after {
		if a.AgreementID == pending[0].ID {
			found = a.UserAgent == "DemoFlows/1" && a.IP != ""
		}
	}
	if !found {
		t.Fatal("no acceptance of the new version, with the browser's IP and agent")
	}
	if p, _ := app.Partners.PendingAgreements(ctx, ari.ID); len(p) != 0 {
		t.Fatalf("still pending %+v", p)
	}
}

func TestFlowAgreementClickwrap(t *testing.T) { flowAgreementClickwrap(t, mustBuild(t)) }

// flowDistributorResellers: Dan opens his panel and finds his reseller.
func flowDistributorResellers(t *testing.T, app *App) {
	t.Helper()
	dan := seatByKey("distributor")
	appTenant(t, app, dan)
	names := []string{}
	for _, r := range rows(t, must(t, app, dan, "GET", "/distributor/api/resources/my-resellers", nil)) {
		names = append(names, field(r, "name"))
	}
	if len(names) != 1 || names[0] != "Pinecone Resellers" {
		t.Fatalf("Dan's resellers: %v", names)
	}
}

func TestFlowDistributorResellers(t *testing.T) { flowDistributorResellers(t, mustBuild(t)) }

// Every flow on one App, as visitors would share it until the reset; then
// every seat still signs in and opens its dashboard.
func TestSeatsStillWorkAfterEveryFlow(t *testing.T) {
	app := mustBuildToday(t)
	// the upgrade before the transfer: once Rae bills northwind, its plan
	// changes are hers to bill
	flowUpgradeAndPay(t, app)
	flowPayoutBatch(t, app)
	flowResellerOrders(t, app)
	flowTransferAccept(t, app)
	flowDelegatedAccess(t, app)
	flowAgreementClickwrap(t, app)
	flowDistributorResellers(t, app)
	seatsWork(t, app)
}

// seatsWork: every seat signs in, finds its tenant, and gets its schema
// and dashboard widgets.
func seatsWork(t *testing.T, app *App) {
	t.Helper()
	for _, s := range Seats {
		if s.Tenant != "" {
			appTenant(t, app, s)
		}
		code, body := post(app, "/"+s.Panel+"/api/login", map[string]string{"email": s.Email, "password": demoPassword})
		if code != 200 || !strings.Contains(body, "demo-"+s.Key) {
			t.Errorf("%s: login = %d %s", s.Key, code, body)
		}
		if code, body := get(app, "/"+s.Panel+"/api/schema", s); code != 200 {
			t.Errorf("%s schema = %d %.300s", s.Key, code, body)
		}
		// the dashboard shows something, not "Nothing to show yet"
		shown := 0
		for _, n := range dashboard(t, app, s) {
			shown += n
		}
		if shown == 0 {
			t.Errorf("%s's dashboard is empty", s.Key)
		}
	}
}
