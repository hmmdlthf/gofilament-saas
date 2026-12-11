package panels_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golaravel/gofilament-saas/panels"
	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/gofilament-saas/treebill"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/golaravel/pkg/auth"
	"github.com/golaravel/golaravel/pkg/golaravel"
	"github.com/golaravel/golaravel/pkg/invoice"
	"github.com/golaravel/golaravel/pkg/storage"
)

// tbTree is the account tree 1 > 2 > 3, with 9 on its own.
type tbTree map[string]string

func (f tbTree) Parent(_ context.Context, t string) (string, bool, error) {
	p, ok := f[t]
	return p, ok, nil
}
func (f tbTree) Ancestors(_ context.Context, t string) ([]string, error) {
	var out []string
	for p, ok := f[t]; ok; p, ok = f[p] {
		out = append(out, p)
	}
	return out, nil
}
func (f tbTree) Party(_ context.Context, t string) (treebill.Party, error) {
	return treebill.Party{Name: "Tenant " + t}, nil
}

type tbMeter struct{}

func (tbMeter) DailyUnits(_ context.Context, _ string, from, to treebill.Date, _ *time.Location) ([]int, error) {
	n := to.Sub(from)
	out := make([]int, n)
	for i := range out {
		out[i] = i + 1
	}
	return out, nil
}
func (tbMeter) ActiveUnits(context.Context, string) (int, error) { return 3, nil }

type tbApp struct {
	app          http.Handler
	b            *treebill.Billing
	inv          *invoice.Manager
	res          panels.TreeBillingResources
	panel        *filament.Panel
	canIssue     atomic.Bool
	canPay       atomic.Bool
	canEdit      atomic.Bool
	billingToUse *treebill.Billing
	now          atomic.Int64 // the clock, Unix nanoseconds
}

func newTBApp(t *testing.T) *tbApp {
	t.Helper()
	a := &tbApp{}
	a.canIssue.Store(true)
	a.canPay.Store(true)
	a.canEdit.Store(true)
	a.now.Store(time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC).UnixNano())
	clk := func() time.Time { return time.Unix(0, a.now.Load()).UTC() }
	disk := "tb-" + t.Name()
	storage.RegisterDisk(disk, storage.NewMemoryDriver())
	a.inv = invoice.New(invoice.Options{Now: clk})
	b, err := treebill.New(treebill.Options{Store: partners.NewMemoryStore(), Invoices: a.inv, Tree: tbTree{"2": "1", "3": "2"},
		Meter: tbMeter{}, Now: clk, Files: disk})
	if err != nil {
		t.Fatal(err)
	}
	a.b = b
	for _, tn := range []string{"1", "2"} {
		if _, err := b.SaveProfile(context.Background(), treebill.Profile{TenantID: tn, Name: "Issuer " + tn, Address: "1 Main St", Country: "SA",
			Currency: "SAR", VATRate: 1500, TimeZone: "Asia/Riyadh"}); err != nil {
			t.Fatal(err)
		}
	}
	user := func(*filament.Context, string) (auth.Authenticatable, error) {
		return &filament.PanelUser{ID: "7", Login: "pat"}, nil
	}
	p := filament.NewPanel("tree").Path("/tree").TokenValidator(user).
		Tenancy(&filament.TenantConfig{CanAccessTenant: func(*filament.Context, string) bool { return true }})
	kids := map[string][]string{"1": {"2"}, "2": {"3"}}
	a.res = panels.TreeBilling(p, b, panels.TreeBillingOptions{
		TenantOf:        func(c *filament.Context) (string, bool) { return c.Tenant(), c.Tenant() != "" },
		NameOf:          func(_ context.Context, t string) string { return "Tenant " + t },
		Children:        func(_ context.Context, t string) ([]string, error) { return kids[t], nil },
		CanIssue:        func(*filament.Context) bool { return a.canIssue.Load() },
		CanEditProfile:  func(*filament.Context) bool { return a.canEdit.Load() },
		CanPay:          func(*filament.Context) bool { return a.canPay.Load() },
		NavigationGroup: "Reseller billing",
		LinkKey:         []byte("k"),
	})
	a.panel = p
	app := golaravel.New()
	panels.TreeBillingRoutes(app.Router, b, panels.TreeBillingOptions{LinkKey: []byte("k")})
	if err := p.Register(app); err != nil {
		t.Fatal(err)
	}
	a.app = app
	return a
}

func (a *tbApp) do(method, path, tenant string, body any) (int, string) {
	var buf strings.Builder
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, "http://example.com/tree/api/"+path, strings.NewReader(buf.String()))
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

func (a *tbApp) must(t *testing.T, method, path, tenant string, body any) string {
	t.Helper()
	code, out := a.do(method, path, tenant, body)
	if code >= 300 {
		t.Fatalf("%s %s as %s: %d %s", method, path, tenant, code, out)
	}
	return out
}

// refused asserts the call failed and returns the body.
func (a *tbApp) refused(t *testing.T, method, path, tenant string, body any) string {
	t.Helper()
	code, out := a.do(method, path, tenant, body)
	if code < 400 {
		t.Fatalf("%s %s as %s was allowed: %d %s", method, path, tenant, code, out)
	}
	return out
}

// open issues an open invoice of issuer to payer for amount and returns it.
func (a *tbApp) open(t *testing.T, issuer, payer string, amount int64) *invoice.Invoice {
	t.Helper()
	ctx := context.Background()
	d, err := a.inv.CreateDraft(ctx, invoice.Invoice{IssuerID: "iss_tree_" + issuer, Currency: "SAR",
		Customer: invoice.Party{ID: payer, Name: "Tenant " + payer},
		Lines:    []invoice.Line{{Description: "Units", Quantity: 1, UnitAmount: amount}},
		Meta:     map[string]string{treebill.MetaIssuer: issuer, treebill.MetaPayer: payer, treebill.MetaKind: "monthly"}})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := a.inv.Finalize(ctx, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

var tbPDF = []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\n")

// stage uploads a proof file to the Bills form and returns its tmp: value.
func (a *tbApp) stage(t *testing.T, tenant, name string, content []byte) (int, string) {
	t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	fw, _ := w.CreateFormFile("file", name)
	_, _ = fw.Write(content)
	_ = w.Close()
	req := httptest.NewRequest("POST", "http://example.com/tree/api/resources/tree-bills/uploads?field=proof_file", &body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Authorization", "Bearer t")
	req.Header.Set("X-Tenant-ID", tenant)
	rec := httptest.NewRecorder()
	a.app.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, fmt.Sprint(out["value"])
}

func (a *tbApp) upload(t *testing.T, tenant, invoiceID string, extra map[string]any) (int, string) {
	t.Helper()
	code, tmp := a.stage(t, tenant, "slip.pdf", tbPDF)
	if code != 201 {
		return code, tmp
	}
	data := map[string]any{"invoice_id": invoiceID, "proof_file": tmp}
	for k, v := range extra {
		data[k] = v
	}
	return a.do("POST", "resources/tree-bills", tenant, data)
}

func (a *tbApp) proofs(t *testing.T, q treebill.ProofQuery) []*treebill.Proof {
	t.Helper()
	ps, _, err := a.b.Proofs(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	return ps
}

func TestTreeBillingRegistersOnly(t *testing.T) {
	a := newTBApp(t)
	if got := len(a.panel.GetResources()); got != 6 {
		t.Fatalf("registered %d resources, want 6", got)
	}
	slugs := map[string]bool{}
	for _, r := range a.panel.GetResources() {
		slugs[r.Slug()] = true
	}
	for _, s := range []string{"tree-profile", "tree-agreements", "tree-charges", "tree-issued", "tree-bills", "tree-usage"} {
		if !slugs[s] {
			t.Errorf("resource %s not registered: %v", s, slugs)
		}
	}
	if a.res.Profile == nil || a.res.Agreements == nil || a.res.Charges == nil || a.res.Issued == nil || a.res.Bills == nil || a.res.Usage == nil {
		t.Fatalf("resources %+v", a.res)
	}
	req := httptest.NewRequest("GET", "http://example.com/tree/api/schema", nil)
	req.Header.Set("Authorization", "Bearer t")
	req.Header.Set("X-Tenant-ID", "1")
	rec := httptest.NewRecorder()
	a.app.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), "Reseller billing") {
		t.Fatalf("navigation group missing: %.400s", rec.Body.String())
	}
}

func TestBillsListsOnlyOwnInvoices(t *testing.T) {
	a := newTBApp(t)
	i12 := a.open(t, "1", "2", 10000)
	i23 := a.open(t, "2", "3", 20000)
	out := a.must(t, "GET", "resources/tree-bills", "2", nil)
	if !strings.Contains(out, i12.ID) || strings.Contains(out, i23.ID) {
		t.Fatalf("tenant 2 bills: %s", out)
	}
	out = a.must(t, "GET", "resources/tree-bills", "3", nil)
	if !strings.Contains(out, i23.ID) || strings.Contains(out, i12.ID) {
		t.Fatalf("tenant 3 bills: %s", out)
	}
	// a forged id is not found for the wrong tenant
	a.refused(t, "GET", "resources/tree-bills/"+i12.ID, "3", nil)
	a.must(t, "GET", "resources/tree-bills/"+i12.ID, "2", nil)
}

func TestIssuedListsOnlyOwnIssued(t *testing.T) {
	a := newTBApp(t)
	i12 := a.open(t, "1", "2", 10000)
	i23 := a.open(t, "2", "3", 20000)
	out := a.must(t, "GET", "resources/tree-issued", "1", nil)
	if !strings.Contains(out, i12.ID) || strings.Contains(out, i23.ID) {
		t.Fatalf("tenant 1 issued: %s", out)
	}
	out = a.must(t, "GET", "resources/tree-issued", "2", nil)
	if !strings.Contains(out, i23.ID) || strings.Contains(out, i12.ID) {
		t.Fatalf("tenant 2 issued: %s", out)
	}
	a.refused(t, "GET", "resources/tree-issued/"+i12.ID, "2", nil)
	a.canIssue.Store(false)
	a.refused(t, "GET", "resources/tree-issued", "1", nil)
}

func TestUploadProofAction(t *testing.T) {
	a := newTBApp(t)
	i12 := a.open(t, "1", "2", 10000) // SAR 100.00, no tax
	code, out := a.upload(t, "2", i12.ID, map[string]any{"amount": "50.00", "reference": "TRF-1"})
	if code >= 300 {
		t.Fatalf("upload: %d %s", code, out)
	}
	ps := a.proofs(t, treebill.ProofQuery{InvoiceID: i12.ID})
	if len(ps) != 1 || ps[0].Amount != 5000 || ps[0].Reference != "TRF-1" || ps[0].PayerID != "2" || ps[0].Status != treebill.ProofPending {
		t.Fatalf("proofs %+v", ps)
	}
	// the bill shows the proof's status
	if got := a.must(t, "GET", "resources/tree-bills/"+i12.ID, "2", nil); !strings.Contains(strings.ToLower(got), "waiting for review") {
		t.Errorf("bill does not show the proof: %s", got)
	}
	// an amount above what is due is refused
	if code, _ := a.upload(t, "2", i12.ID, map[string]any{"amount": "999999.00"}); code < 400 {
		t.Errorf("over-due proof accepted")
	}
	// another payer cannot upload a proof for this invoice, even with its id
	if code, _ := a.upload(t, "3", i12.ID, nil); code < 400 {
		t.Errorf("a proof for another payer's invoice accepted: %d", code)
	}
	if n := len(a.proofs(t, treebill.ProofQuery{InvoiceID: i12.ID})); n != 1 {
		t.Errorf("%d proofs, want 1", n)
	}
}

func TestUploadProofForbiddenWithoutCanPay(t *testing.T) {
	a := newTBApp(t)
	i12 := a.open(t, "1", "2", 10000)
	a.canPay.Store(false)
	if code, out := a.upload(t, "2", i12.ID, nil); code < 400 {
		t.Fatalf("upload without CanPay: %d %s", code, out)
	}
	if n := len(a.proofs(t, treebill.ProofQuery{})); n != 0 {
		t.Fatalf("%d proofs stored", n)
	}
}

func TestReviewProofReject(t *testing.T) {
	a := newTBApp(t)
	i12 := a.open(t, "1", "2", 10000)
	if code, out := a.upload(t, "2", i12.ID, map[string]any{"amount": "100.00"}); code >= 300 {
		t.Fatalf("upload: %d %s", code, out)
	}
	path := "resources/tree-issued/" + i12.ID + "/actions/review_proof"
	// the payer and an unrelated tenant cannot review, even with the invoice id
	a.refused(t, "POST", path, "2", map[string]any{"decision": "accept"})
	a.refused(t, "POST", path, "3", map[string]any{"decision": "accept"})
	a.canIssue.Store(false)
	a.refused(t, "POST", path, "1", map[string]any{"decision": "accept"})
	a.canIssue.Store(true)
	// a reason is required to reject
	code, out := a.do("POST", path, "1", map[string]any{"decision": "reject"})
	if code != 422 {
		t.Fatalf("reject without a reason: %d %s", code, out)
	}
	if ps := a.proofs(t, treebill.ProofQuery{InvoiceID: i12.ID}); ps[0].Status != treebill.ProofPending {
		t.Fatalf("status %s", ps[0].Status)
	}
	a.must(t, "POST", path, "1", map[string]any{"decision": "reject", "reason": "blurry"})
	ps := a.proofs(t, treebill.ProofQuery{InvoiceID: i12.ID})
	if ps[0].Status != treebill.ProofRejected || ps[0].Reason != "blurry" {
		t.Fatalf("proof %+v", ps[0])
	}
	// the payer sees the reason
	if got := a.must(t, "GET", "resources/tree-bills/"+i12.ID, "2", nil); !strings.Contains(got, "blurry") {
		t.Errorf("reason not shown: %s", got)
	}
}

func TestReviewProofAccept(t *testing.T) {
	a := newTBApp(t)
	i12 := a.open(t, "1", "2", 10000)
	if code, out := a.upload(t, "2", i12.ID, map[string]any{"amount": "100.00"}); code >= 300 {
		t.Fatalf("upload: %d %s", code, out)
	}
	a.must(t, "POST", "resources/tree-issued/"+i12.ID+"/actions/review_proof", "1", map[string]any{"decision": "accept", "amount": "40.00"})
	got, _ := a.inv.Invoice(context.Background(), i12.ID)
	if got.AmountPaid != 4000 {
		t.Fatalf("paid %d, want 4000", got.AmountPaid)
	}
	if ps := a.proofs(t, treebill.ProofQuery{InvoiceID: i12.ID}); ps[0].Status != treebill.ProofAccepted {
		t.Fatalf("proof %+v", ps[0])
	}
}

func TestRecordPaymentAction(t *testing.T) {
	a := newTBApp(t)
	i12 := a.open(t, "1", "2", 10000)
	path := "resources/tree-issued/" + i12.ID + "/actions/record_payment"
	a.refused(t, "POST", path, "2", map[string]any{"reference": "x"})
	a.refused(t, "POST", path, "3", map[string]any{"reference": "x"})
	if code, _ := a.do("POST", path, "1", map[string]any{}); code != 422 {
		t.Errorf("no reference: %d", code)
	}
	a.must(t, "POST", path, "1", map[string]any{"reference": "wire", "amount": "100.00"})
	got, _ := a.inv.Invoice(context.Background(), i12.ID)
	if got.Status != invoice.Paid {
		t.Fatalf("status %s", got.Status)
	}
}

func TestAgreementCreateOnlyForChildren(t *testing.T) {
	a := newTBApp(t)
	body := func(payer string) map[string]any {
		return map[string]any{"payer_id": payer, "name": "Seats", "kind": "unit_block", "units": "10", "unit_price": "150.00",
			"interval": "monthly", "overage": "bill", "daily_rate": "2.50"}
	}
	a.refused(t, "POST", "resources/tree-agreements", "1", body("3")) // a grandchild
	a.refused(t, "POST", "resources/tree-agreements", "1", body("9")) // not in the tree
	a.refused(t, "POST", "resources/tree-agreements", "1", body("1")) // itself
	a.canIssue.Store(false)
	a.refused(t, "POST", "resources/tree-agreements", "1", body("2"))
	a.canIssue.Store(true)
	if _, n, _ := a.b.Agreements(context.Background(), treebill.AgreementQuery{}); n != 0 {
		t.Fatalf("%d agreements stored by refused calls", n)
	}
	a.must(t, "POST", "resources/tree-agreements", "1", body("2"))
	ags, _, _ := a.b.Agreements(context.Background(), treebill.AgreementQuery{})
	if len(ags) != 1 || ags[0].IssuerID != "1" || ags[0].PayerID != "2" || ags[0].UnitPrice != 15000 || ags[0].DailyRate != 250 || ags[0].Units != 10 {
		t.Fatalf("agreements %+v", ags)
	}
}

func TestAgreementViewsAndRowActions(t *testing.T) {
	a := newTBApp(t)
	ctx := context.Background()
	ag, err := a.b.CreateAgreement(ctx, treebill.Agreement{IssuerID: "1", PayerID: "2", Name: "Seats", Kind: treebill.KindUnitBlock,
		Units: 10, UnitPrice: 15000, Interval: treebill.IntervalMonthly, Overage: treebill.OverageBlock})
	if err != nil {
		t.Fatal(err)
	}
	other, err := a.b.CreateAgreement(ctx, treebill.Agreement{IssuerID: "2", PayerID: "3", Name: "Other", Kind: treebill.KindFixed,
		Amount: 5000, Interval: treebill.IntervalMonthly})
	if err != nil {
		t.Fatal(err)
	}
	// issuer, payer and the role
	if out := a.must(t, "GET", "resources/tree-agreements", "1", nil); !strings.Contains(out, ag.ID) || strings.Contains(out, other.ID) {
		t.Fatalf("issuer view: %s", out)
	}
	out := a.must(t, "GET", "resources/tree-agreements", "2", nil)
	if !strings.Contains(out, ag.ID) || !strings.Contains(out, other.ID) {
		t.Fatalf("tenant 2 sees both roles: %s", out)
	}
	if !strings.Contains(out, "Payer") || !strings.Contains(out, "Issuer") {
		t.Errorf("role not shown: %s", out)
	}
	a.refused(t, "GET", "resources/tree-agreements/"+ag.ID, "9", nil)
	// the payer's view is read-only; another tenant's id is not found
	units := map[string]any{"units": "12"}
	a.refused(t, "POST", "resources/tree-agreements/"+ag.ID+"/actions/change_units", "2", units)
	a.refused(t, "POST", "resources/tree-agreements/"+ag.ID+"/actions/change_units", "3", units)
	a.refused(t, "POST", "resources/tree-agreements/"+ag.ID+"/actions/end", "2", map[string]any{})
	a.canIssue.Store(false)
	a.refused(t, "POST", "resources/tree-agreements/"+ag.ID+"/actions/change_units", "1", units)
	a.canIssue.Store(true)
	if got, _ := a.b.Agreement(ctx, ag.ID); got.Units != 10 || got.Status != treebill.StatusActive {
		t.Fatalf("refused calls changed it: %+v", got)
	}
	a.must(t, "POST", "resources/tree-agreements/"+ag.ID+"/actions/change_units", "1", units)
	if got, _ := a.b.Agreement(ctx, ag.ID); got.Units != 12 {
		t.Fatalf("units %d", got.Units)
	}
	a.must(t, "POST", "resources/tree-agreements/"+ag.ID+"/actions/end", "1", map[string]any{"end": "2026-12-11"})
	if got, _ := a.b.Agreement(ctx, ag.ID); got.Status != treebill.StatusEnded {
		t.Fatalf("status %s", got.Status)
	}
}

func TestChargesIssuerOnlyForChildren(t *testing.T) {
	a := newTBApp(t)
	a.refused(t, "POST", "resources/tree-charges", "1", map[string]any{"payer_id": "3", "description": "Setup", "amount": "50.00"})
	a.canIssue.Store(false)
	a.refused(t, "GET", "resources/tree-charges", "1", nil)
	a.refused(t, "POST", "resources/tree-charges", "1", map[string]any{"payer_id": "2", "description": "Setup", "amount": "50.00"})
	a.canIssue.Store(true)
	a.must(t, "POST", "resources/tree-charges", "1", map[string]any{"payer_id": "2", "description": "Setup", "amount": "50.00"})
	cs, _, _ := a.b.Charges(context.Background(), treebill.ChargeQuery{})
	if len(cs) != 1 || cs[0].Amount != 5000 || cs[0].IssuerID != "1" || cs[0].PayerID != "2" {
		t.Fatalf("charges %+v", cs)
	}
	if out := a.must(t, "GET", "resources/tree-charges", "1", nil); !strings.Contains(out, "Setup") {
		t.Errorf("charge not listed: %s", out)
	}
	if out := a.must(t, "GET", "resources/tree-charges", "2", nil); strings.Contains(out, "Setup") {
		t.Errorf("tenant 2 sees tenant 1's charge: %s", out)
	}
}

func TestProfileHiddenWithoutCanEditProfile(t *testing.T) {
	a := newTBApp(t)
	a.must(t, "GET", "resources/tree-profile", "1", nil)
	a.canEdit.Store(false)
	a.refused(t, "GET", "resources/tree-profile", "1", nil)
	a.refused(t, "GET", "resources/tree-profile/1", "1", nil)
	a.refused(t, "PUT", "resources/tree-profile/1", "1", map[string]any{"name": "Evil"})
	a.canEdit.Store(true)
	// a forged id edits nothing of another tenant's
	a.refused(t, "PUT", "resources/tree-profile/2", "1", map[string]any{"name": "Evil"})
	a.must(t, "PUT", "resources/tree-profile/1", "1", map[string]any{"name": "Acme Billing", "currency": "SAR", "time_zone": "Asia/Riyadh",
		"vat_rate_pct": "15", "payment_terms_days": "30", "bank_iban": "SA03", "warn_days": "2", "block_days": "10", "suspend_days": "20"})
	p, _ := a.b.Profile(context.Background(), "1")
	if p.Name != "Acme Billing" || p.VATRate != 1500 || p.PaymentTermsDays != 30 || p.Bank.IBAN != "SA03" || p.Rules != (treebill.Rules{WarnDays: 2, BlockDays: 10, SuspendDays: 20}) {
		t.Fatalf("profile %+v", p)
	}
	if p2, _ := a.b.Profile(context.Background(), "2"); p2.Name != "Issuer 2" {
		t.Fatalf("tenant 2's profile changed: %+v", p2)
	}
	if out := a.must(t, "GET", "resources/tree-profile", "1", nil); !strings.Contains(out, "Acme Billing") {
		t.Errorf("preview missing: %s", out)
	}
	// an invalid zone is a field error
	if code, _ := a.do("PUT", "resources/tree-profile/1", "1", map[string]any{"time_zone": "Mars/Base"}); code != 422 {
		t.Errorf("bad zone: %d", code)
	}
}

func TestUsageListsSixtyDays(t *testing.T) {
	a := newTBApp(t)
	out := a.must(t, "GET", "resources/tree-usage?per_page=100", "2", nil)
	if !strings.Contains(out, "2026-12-11") || !strings.Contains(out, "2026-10-13") || strings.Contains(out, "2026-10-12") {
		t.Fatalf("usage: %.600s", out)
	}
	a.refused(t, "GET", "resources/tree-usage", "", nil) // no tenant
}

func TestDownloadLinks(t *testing.T) {
	a := newTBApp(t)
	i12 := a.open(t, "1", "2", 10000)
	if code, out := a.upload(t, "2", i12.ID, nil); code >= 300 {
		t.Fatalf("upload: %d %s", code, out)
	}
	p := a.proofs(t, treebill.ProofQuery{InvoiceID: i12.ID})[0]
	opts := panels.TreeBillingOptions{LinkKey: []byte("k"), BaseURL: "https://app.test"}
	get := func(raw string) (int, string, string) {
		u, _ := url.Parse(raw)
		req := httptest.NewRequest("GET", "http://example.com"+u.RequestURI(), nil)
		rec := httptest.NewRecorder()
		a.app.ServeHTTP(rec, req)
		return rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()
	}
	code, ct, body := get(panels.TreeBillingLink(opts, "invoice", i12.ID))
	if code != 200 || !strings.Contains(ct, "text/html") || !strings.Contains(body, i12.Number) {
		t.Fatalf("invoice link: %d %s %.100s", code, ct, body)
	}
	code, ct, body = get(panels.TreeBillingLink(opts, "proof", p.ID))
	if code != 200 || ct != "application/pdf" || body != string(tbPDF) {
		t.Fatalf("proof link: %d %s %.60q", code, ct, body)
	}
	// a link signed for one thing does not open another, and a bad signature is refused
	l := panels.TreeBillingLink(opts, "invoice", i12.ID)
	if code, _, _ := get(strings.Replace(l, "/invoice", "/proof", 1)); code != 404 {
		t.Errorf("link reused for a proof: %d", code)
	}
	if code, _, _ := get(l[:len(l)-3] + "000"); code != 404 {
		t.Errorf("bad signature: %d", code)
	}
}

// get fetches a link's path from the app.
func (a *tbApp) get(raw string) *httptest.ResponseRecorder {
	u, _ := url.Parse(raw)
	req := httptest.NewRequest("GET", "http://example.com"+u.RequestURI(), nil)
	rec := httptest.NewRecorder()
	a.app.ServeHTTP(rec, req)
	return rec
}

func TestInvoiceDownloadIsSandboxed(t *testing.T) {
	a := newTBApp(t)
	i12 := a.open(t, "1", "2", 10000)
	rec := a.get(panels.TreeBillingLink(panels.TreeBillingOptions{LinkKey: []byte("k")}, "invoice", i12.ID))
	if rec.Code != 200 {
		t.Fatalf("invoice: %d %s", rec.Code, rec.Body)
	}
	if h := rec.Header(); h.Get("Content-Security-Policy") != "sandbox" || h.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("headers = %v", h)
	}
}

func TestInvoiceDownloadRenderErrorIsNotFound(t *testing.T) {
	inv := invoice.New(invoice.Options{Renderer: invoice.RendererFunc(func(context.Context, io.Writer, *invoice.Invoice) error {
		return errors.New("template broke")
	})})
	b, err := treebill.New(treebill.Options{Store: partners.NewMemoryStore(), Invoices: inv, Tree: tbTree{"2": "1"}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := b.SaveProfile(ctx, treebill.Profile{TenantID: "1", Name: "Issuer 1", Currency: "SAR", VATRate: 1500, TimeZone: "UTC"}); err != nil {
		t.Fatal(err)
	}
	d, err := inv.CreateDraft(ctx, invoice.Invoice{IssuerID: "iss_tree_1", Currency: "SAR", Customer: invoice.Party{ID: "2"},
		Lines: []invoice.Line{{Description: "Units", Quantity: 1, UnitAmount: 100}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inv.Finalize(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	app := golaravel.New()
	o := panels.TreeBillingOptions{LinkKey: []byte("k")}
	panels.TreeBillingRoutes(app.Router, b, o)
	u, _ := url.Parse(panels.TreeBillingLink(o, "invoice", d.ID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest("GET", "http://example.com"+u.RequestURI(), nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("a failed render answered %d %q, want 404", rec.Code, rec.Body)
	}
}

func TestLinksAreSignedWithTheTreebillPrefix(t *testing.T) {
	a := newTBApp(t)
	i12 := a.open(t, "1", "2", 10000)
	exp := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	sign := func(msg string) string {
		m := hmac.New(sha256.New, []byte("k"))
		m.Write([]byte(msg))
		return hex.EncodeToString(m.Sum(nil))
	}
	link := func(sig string) string {
		return "/tree-billing/invoice?" + url.Values{"id": {i12.ID}, "exp": {exp}, "sig": {sig}}.Encode()
	}
	if rec := a.get(link(sign("treebill|invoice|" + i12.ID + "|" + exp))); rec.Code != 200 {
		t.Errorf("prefixed signature: %d", rec.Code)
	}
	if rec := a.get(link(sign("invoice|" + i12.ID + "|" + exp))); rec.Code != 404 {
		t.Errorf("unprefixed signature accepted: %d", rec.Code)
	}
}

func TestDaysOverdueCountedInTheIssuersZone(t *testing.T) {
	a := newTBApp(t)
	// issued Nov 25 22:00 UTC with 14 days' terms: due Dec 9 22:00 UTC, which
	// is Dec 10 01:00 in Riyadh, the issuer's zone. On Dec 11 that is 1 day.
	a.now.Store(time.Date(2026, 11, 25, 22, 0, 0, 0, time.UTC).UnixNano())
	i12 := a.open(t, "1", "2", 10000)
	a.now.Store(time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC).UnixNano())
	if due := i12.DueAt.UTC(); due.Day() != 9 || due.Hour() != 22 {
		t.Fatalf("due = %s", due)
	}
	days := func(path, tenant string) []float64 {
		t.Helper()
		var out struct {
			Data []map[string]any `json:"data"`
		}
		if err := json.Unmarshal([]byte(a.must(t, "GET", path, tenant, nil)), &out); err != nil {
			t.Fatal(err)
		}
		var ds []float64
		for _, r := range out.Data {
			if r["id"] == i12.ID {
				ds = append(ds, r["days_overdue"].(float64))
			}
		}
		return ds
	}
	if got := days("resources/tree-issued", "1"); len(got) != 1 || got[0] != 1 {
		t.Errorf("Issued days overdue = %v, want [1]", got)
	}
	if got := days("resources/tree-bills", "2"); len(got) != 1 || got[0] != 1 {
		t.Errorf("Bills days overdue = %v, want [1]", got)
	}
}
