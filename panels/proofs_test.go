package panels_test

import (
	"context"
	"strings"
	"testing"

	"github.com/golaravel/gofilament-saas/panels"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/hmmdlthf/golaravel/pkg/ai/credits"
	"github.com/hmmdlthf/golaravel/pkg/auth"
	"github.com/hmmdlthf/golaravel/pkg/golaravel"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
	"github.com/hmmdlthf/golaravel/pkg/invoice/proofs"
	"github.com/hmmdlthf/golaravel/pkg/storage"
)

// testDisk is a private disk of its own for the receipts.
func testDisk(t *testing.T) string {
	t.Helper()
	d, err := storage.NewLocalDriver(t.TempDir(), "/storage", "secret")
	if err != nil {
		t.Fatal(err)
	}
	storage.RegisterDisk("proofs-"+t.Name(), d)
	return "proofs-" + t.Name()
}

func (a *testApp) openInvoice(t *testing.T, tenant string, total int64) *invoice.Invoice {
	t.Helper()
	ctx := saas.InvoiceContext(context.Background())
	list, _ := a.b.Invoices().Issuers(ctx)
	inv, err := a.b.Invoices().CreateDraft(ctx, invoice.Invoice{IssuerID: list[0].ID, Currency: "LKR",
		Customer: invoice.Party{ID: tenant, Name: "Shop " + tenant}, Lines: []invoice.Line{{Description: "Credits", UnitAmount: total}}})
	if err == nil {
		inv, err = a.b.Invoices().Finalize(ctx, inv.ID)
	}
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

func (a *testApp) want(t *testing.T, code int, panel, tenant, method, path string, body any, parts ...string) string {
	t.Helper()
	got, out := a.call(t, panel, tenant, method, path, body)
	if got != code {
		t.Fatalf("%s %s: %d, want %d: %s", method, path, got, code, out)
	}
	for _, p := range parts {
		if !strings.Contains(out, p) {
			t.Fatalf("%s %s lacks %s: %s", method, path, p, out)
		}
	}
	return out
}

var slip = append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 32)...)

func TestConfirmReportedPayments(t *testing.T) {
	a, ctx := newApp(t), saas.InvoiceContext(context.Background())
	inv, other := a.openInvoice(t, "acme", 35000), a.openInvoice(t, "other", 5000)
	a.want(t, 200, "central", "", "GET", "invoices/"+inv.ID, nil, `"waiting":0`)

	send := func(s proofs.Submission) *proofs.Proof {
		t.Helper()
		p, err := a.b.Proofs().Submit(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	first := send(proofs.Submission{InvoiceID: inv.ID, CustomerID: "acme", Amount: 20000, Reference: "BOC-1",
		Files: []proofs.Upload{{Name: "slip.png", Data: slip}, {Name: "bank.pdf", Data: []byte("%PDF-1.4 x")}}})
	second := send(proofs.Submission{InvoiceID: inv.ID, CustomerID: "acme", Reference: "BOC-2"})
	foreign := send(proofs.Submission{InvoiceID: other.ID, Reference: "HNB-9"})

	// staff see them on the invoice and in one list
	a.want(t, 200, "central", "", "GET", "invoices", nil, "LKR 350.00", `"waiting_text"`)
	tab := "invoices/" + inv.ID + "/relations/payments"
	out := a.want(t, 200, "central", "", "GET", tab, nil, "BOC-1", "BOC-2", "LKR 200.00", "LKR 150.00", "/storage/payment-proofs/")
	if strings.Contains(out, "HNB-9") {
		t.Fatal("another invoice's payment is on this one")
	}
	a.want(t, 200, "central", "", "GET", panels.PaymentsSlug+"?search=boc-2", nil, "BOC-2", `"total":1`)
	a.want(t, 200, "central", "", "GET", panels.PaymentsSlug+"/"+first.ID, nil, "slip.png, bank.pdf")

	// while they wait, nobody records them again by hand or voids the invoice
	for _, act := range []string{"mark_paid", "void"} {
		if code, _ := a.call(t, "central", "", "POST", "invoices/"+inv.ID+"/actions/"+act,
			map[string]any{"reference": "x", "reason": "x"}); code == 200 {
			t.Fatalf("%s ran while payments wait", act)
		}
	}

	// the customer sees where they stand and can't decide
	mine := "billing-invoices/" + inv.ID + "/relations/payments"
	a.want(t, 200, "app", "acme", "GET", mine, nil, "BOC-1", `"pending"`)
	for _, act := range []string{"confirm", "reject"} {
		if code, out := a.call(t, "app", "acme", "POST", mine+"/"+first.ID+"/actions/"+act, map[string]any{"reason": "x"}); code == 200 {
			t.Fatalf("a customer ran %s: %s", act, out)
		}
	}
	if code, out := a.call(t, "app", "other", "GET", mine, nil); code == 200 {
		t.Fatalf("another tenant sees the payments: %s", out)
	}
	// nor can staff decide another invoice's payment through this one
	if code, _ := a.call(t, "central", "", "POST", tab+"/"+foreign.ID+"/actions/confirm", nil); code == 200 {
		t.Fatal("confirmed a payment of another invoice")
	}

	a.want(t, 200, "central", "", "POST", tab+"/"+first.ID+"/actions/confirm", map[string]any{}, "Payment confirmed")
	got, _ := a.b.Invoices().Invoice(ctx, inv.ID)
	if got.Status != invoice.Open || got.AmountDue != 15000 || len(got.Payments) != 1 {
		t.Fatalf("after the first: %+v", got)
	}
	if code, _ := a.call(t, "central", "", "POST", tab+"/"+first.ID+"/actions/confirm", nil); code == 200 {
		t.Fatal("confirmed twice")
	}
	path := panels.PaymentsSlug + "/" + second.ID + "/actions/"
	a.want(t, 422, "central", "", "POST", path+"reject", map[string]any{"reason": ""})
	a.want(t, 200, "central", "", "POST", path+"reject", map[string]any{"reason": "Not in our account"})
	a.want(t, 200, "app", "acme", "GET", mine, nil, "Not in our account")

	third := send(proofs.Submission{InvoiceID: inv.ID, CustomerID: "acme", Reference: "BOC-2"})
	path = panels.PaymentsSlug + "/" + third.ID + "/actions/confirm"
	a.want(t, 422, "central", "", "POST", path, map[string]any{"amount": "abc"})
	a.want(t, 200, "central", "", "POST", path, map[string]any{"amount": "150.00"})
	if got, _ = a.b.Invoices().Invoice(ctx, inv.ID); got.Status != invoice.Paid {
		t.Fatalf("in the end: %s, %d due", got.Status, got.AmountDue)
	}
}

// Staff the app doesn't let see the invoices can't decide through the API.
func TestDecidingNeedsTheRightToSee(t *testing.T) {
	a, ctx := newApp(t), saas.InvoiceContext(context.Background())
	inv := a.openInvoice(t, "acme", 1000)
	p, err := a.b.Proofs().Submit(ctx, proofs.Submission{InvoiceID: inv.ID, Reference: "r"})
	if err != nil {
		t.Fatal(err)
	}
	no := func(*filament.Context) bool { return false }
	panel := filament.NewPanel("closed").Path("/closed").
		TokenValidator(func(*filament.Context, string) (auth.Authenticatable, error) {
			return &filament.PanelUser{ID: "1", Login: "helper"}, nil
		})
	r := panels.Admin(panel, a.b)
	r.Invoices.CanViewAny(no)
	r.Payments.CanViewAny(no)
	app := golaravel.New()
	if err := panel.Register(app); err != nil {
		t.Fatal(err)
	}
	a.app = app
	for _, u := range []string{"invoices/" + inv.ID + "/relations/payments/" + p.ID, panels.PaymentsSlug + "/" + p.ID} {
		if code, out := a.call(t, "closed", "", "POST", u+"/actions/confirm", nil); code == 200 {
			t.Fatalf("%s: %s", u, out)
		}
	}
}

func TestCreditPackWaitsForItsPayment(t *testing.T) {
	a, ctx := newApp(t), context.Background()
	m, err := credits.New(credits.Config{Store: creditStore(t), Prices: credits.Claude(), CreditValue: 1_000_000})
	if err != nil {
		t.Fatal(err)
	}
	pack := func(price int64) {
		if err := m.UpdateSettings(ctx, func(s *credits.Settings) error {
			s.Packs = []credits.Pack{{Key: "small", Name: "Small", Credits: 1000, Prices: map[string]int64{"LKR": price}}}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	pack(35000)
	sales := a.b.SellCredits(m)
	shop := filament.NewPanel("shop").Path("/shop").
		TokenValidator(func(*filament.Context, string) (auth.Authenticatable, error) {
			return &filament.PanelUser{ID: "1", Login: "owner"}, nil
		}).
		Tenancy(&filament.TenantConfig{CanAccessTenant: func(*filament.Context, string) bool { return true }})
	shop.Resource(panels.CreditPacks(a.b, sales, panels.CustomerOptions{}, nil))
	a.app = golaravel.New()
	if err := shop.Register(a.app.(*golaravel.Engine)); err != nil {
		t.Fatal(err)
	}
	a.want(t, 200, "shop", "acme", "POST", "ai-buy/small/actions/buy", map[string]any{})
	offers, err := sales.Offers(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	inv := offers[0].Open
	p, err := a.b.Proofs().Submit(saas.InvoiceContext(ctx), proofs.Submission{InvoiceID: inv.ID, CustomerID: "acme", Reference: "BOC-1"})
	if err != nil {
		t.Fatal(err)
	}
	a.want(t, 200, "shop", "acme", "GET", "ai-buy", nil, `"confirming"`)
	// the money may be on its way: the order can't be canceled or replaced
	if err := sales.CancelOrder(ctx, "acme", "small"); err == nil {
		t.Fatal("canceled an order with a payment waiting")
	}
	pack(40000)
	if again, err := sales.Buy(ctx, "acme", "small"); err != nil || again.ID != inv.ID {
		t.Fatalf("a new order: %+v %v", again, err)
	}
	if _, err := a.b.Proofs().Accept(saas.InvoiceContext(ctx), p.ID, 0, "staff"); err != nil {
		t.Fatal(err)
	}
	if bal, err := m.Balance(ctx, "acme"); err != nil || bal.Bought != 1000*credits.Credit {
		t.Fatalf("balance %+v %v", bal, err)
	}
}
