package saasbooks_test

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hmmdlthf/golaravel/pkg/ai"
	"github.com/hmmdlthf/golaravel/pkg/ai/credits"
	"github.com/hmmdlthf/golaravel/pkg/books"
	"github.com/hmmdlthf/golaravel/pkg/database"
	"github.com/hmmdlthf/golaravel/pkg/events"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
	"github.com/hmmdlthf/golaravel/pkg/ledger"
	"github.com/hmmdlthf/golaravel/pkg/payment"
	"github.com/hmmdlthf/golaravel/pkg/wallet"
	_ "github.com/mattn/go-sqlite3"

	"github.com/golaravel/gofilament-affiliates/partners"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament-saas/saasbooks"
)

type env struct {
	t     *testing.T
	ctx   context.Context
	at    time.Time
	b     *saas.Billing
	m     *partners.Manager
	inv   *invoice.Manager
	pay   *payment.Manager
	meter *credits.Meter
	sales *saas.CreditSales
	books *books.Books
	s     *saasbooks.Service
	pro   *saas.Price
}

func ok[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func newEnv(t *testing.T, tenancy bool) *env {
	e := &env{t: t, ctx: context.Background(), at: time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)}
	now := func() time.Time { return e.at }
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ev := events.NewDispatcher()
	reg := payment.NewRegistry()
	reg.Register(payment.TestDriver())
	e.pay = payment.NewManager(payment.Options{Registry: reg, BaseURL: "https://app.test", Events: ev})
	check(e.pay.SaveGateway(e.ctx, &payment.GatewayConfig{ID: "test", Driver: "test", Enabled: true, Settings: map[string]string{"signing_secret": "s"}}))
	e.inv = invoice.New(invoice.Options{Events: ev, Now: now, Tenancy: tenancy})
	pctx := invoice.ForPlatform(e.ctx)
	iss := ok[*invoice.Issuer](t)(e.inv.SaveIssuer(pctx, &invoice.Issuer{Party: invoice.Party{Name: "Acme SaaS"}}))
	var err error
	e.b, err = saas.New(saas.Options{Store: saas.NewMemoryStore(), Payments: e.pay, Invoices: e.inv, IssuerID: iss.ID,
		GatewayID: "test", Events: ev, Now: now, LinkKey: []byte("k"), BaseURL: "https://app.test"})
	check(err)
	e.m, err = partners.New(partners.Options{Store: partners.NewMemoryStore(), Billing: e.b, Events: ev, BaseURL: "https://app.test", Now: now,
		Config: partners.Config{Agents: true, Resellers: true, Distributors: true},
		Ledger: ledger.New(ledger.Options{Now: now}), LinkKey: []byte("l"),
		ProvisionTenant: func(_ context.Context, p *partners.Partner) (string, error) { return "org-" + p.ID, nil },
		ProvisionCustomer: func(_ context.Context, _ *partners.Partner, c partners.NewCustomer) (string, error) {
			return "c-" + c.Email, nil
		}})
	check(err)
	db, err := sql.Open("sqlite3", t.TempDir()+"/credits.db")
	check(err)
	t.Cleanup(func() { db.Close() })
	store, err := credits.NewSQLStore(db, database.SQLite)
	check(err)
	check(store.Migrate(e.ctx))
	e.meter, err = credits.New(credits.Config{Store: store, Prices: credits.Claude(), CreditValue: 1_000_000, Now: now})
	check(err)
	check(e.meter.UpdateSettings(e.ctx, func(s *credits.Settings) error {
		s.Packs = []credits.Pack{{Key: "small", Name: "1,000 credits", Credits: 1000, Prices: map[string]int64{"USD": 200}}}
		return nil
	}))
	e.sales = e.b.SellCredits(e.meter)
	e.books = books.New(books.Options{Ledger: ledger.New(ledger.Options{Tenancy: true, Now: now}), Chart: saasbooks.Chart, Now: now})
	e.s, err = saasbooks.New(saasbooks.Options{Books: e.books, Invoices: e.inv, Payments: e.pay, Partners: e.m, AI: e.meter,
		AIProvider: "Anthropic", Events: ev, Now: now})
	check(err)
	plan := ok[*saas.Plan](t)(e.b.SavePlan(e.ctx, &saas.Plan{Key: "pro", Name: "Pro", Public: true}))
	e.pro = ok[*saas.Price](t)(e.b.CreatePrice(e.ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 10000, Collection: saas.CollectInvoice}))
	return e
}

func (e *env) sync() {
	e.t.Helper()
	if err := e.s.Sync(e.ctx); err != nil {
		e.t.Fatal(err)
	}
}

// owner is "" for the platform.
func (e *env) scope(owner string) context.Context {
	if owner == "" {
		return books.ForPlatform(e.ctx)
	}
	return books.ForTenant(e.ctx, owner)
}

// want checks every balance that isn't zero, "4000:-100.00".
func (e *env) want(owner, name string, want ...string) {
	e.t.Helper()
	tb, err := e.books.TrialBalance(e.scope(owner), time.Time{}, e.at.AddDate(1, 0, 0), "USD")
	if err != nil {
		e.t.Fatal(err)
	}
	var got []string
	for _, r := range tb.Rows {
		if r.Closing != 0 {
			got = append(got, fmt.Sprintf("%s:%.2f", r.Code, float64(r.Closing)/100))
		}
	}
	if g, w := strings.Join(got, " "), strings.Join(want, " "); g != w {
		e.t.Fatalf("%s\n got %s\nwant %s", name, g, w)
	}
}

func (e *env) partner(kind partners.Kind, name string, mode partners.BillingMode) *partners.Partner {
	e.t.Helper()
	do := ok[*partners.Partner](e.t)
	ok[*partners.Settings](e.t)(e.m.UpdateSettings(e.ctx, func(s *partners.Settings) error {
		s.Join = map[partners.Kind]partners.JoinMode{kind: partners.JoinOpen}
		return nil
	}))
	ok[*partners.Agreement](e.t)(e.m.PublishAgreement(e.ctx, partners.Agreement{Kind: kind, Title: "Agreement", Body: "Be nice."}))
	p := do(e.m.Apply(e.ctx, partners.Application{Kind: kind, Name: name, Email: "me@" + strings.ToLower(name) + ".test", Country: "gb", TaxID: "GB1"}))
	p = do(e.m.Approve(e.ctx, p.ID, partners.ApproveRequest{BillingMode: mode}))
	do(e.m.UpdatePartner(e.ctx, p.ID, "me", func(p *partners.Partner) error { p.Address = "1 Main St"; return nil }))
	for _, a := range ok[[]*partners.Agreement](e.t)(e.m.CurrentAgreements(e.ctx, p)) {
		ok[*partners.Acceptance](e.t)(e.m.Accept(e.ctx, p.ID, a.ID, partners.AcceptInfo{UserID: "u"}))
	}
	step := partners.StepPayoutAccount
	if mode == partners.PartnerBills {
		step = partners.StepBilling
	}
	p = do(e.m.CompleteStep(e.ctx, p.ID, step, true, "staff"))
	if p.Status != partners.Active {
		e.t.Fatalf("%s is %s", name, p.Status)
	}
	return p
}

func (e *env) payInvoice(id, ref, method string) {
	e.t.Helper()
	ctx := invoice.ForPlatform(e.ctx)
	inv := ok[*invoice.Invoice](e.t)(e.inv.Invoice(ctx, id))
	ok[*invoice.Invoice](e.t)(e.inv.RecordPayment(ctx, id, invoice.PaymentRecord{Ref: ref, Amount: inv.AmountDue, Method: method}))
}

func TestPlatformAndAgent(t *testing.T) {
	e := newEnv(t, false)
	ctx := e.ctx
	ok[*partners.Program](t)(e.m.SaveProgram(ctx, &partners.Program{Name: "P", Default: true, HoldDays: 30,
		Rules: []partners.Rule{{Type: partners.Percent, Rate: 2000}}}))
	a := e.partner(partners.Agent, "Alpha", "")
	code := ok[[]*partners.Code](t)(e.m.Codes(ctx, a.ID))[0]
	c := ok[*saas.Customer](t)(e.b.EnsureCustomer(ctx, saas.Customer{TenantID: "t1", Name: "Shop", Email: "s@shop.test"}))
	ok[*partners.Attribution](t)(e.m.Attribute(ctx, partners.AttributeRequest{TenantID: "t1", Code: code.ID}))
	sub := ok[*saas.Subscription](t)(e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: e.pro.ID}))

	e.sync()
	e.want("", "a bill was sent", "1200:100.00", "4000:-100.00")
	e.payInvoice(sub.LatestInvoiceID, "bank-1", "")
	e.sync()
	e.want("", "it was paid, the agent earned", "1000:100.00", "2310:-20.00", "4000:-100.00", "5100:20.00")
	e.want(a.TenantID, "the agent's books", "1410:20.00", "4100:-20.00")

	e.at = e.at.AddDate(0, 0, 31)
	ok[partners.DueResult](t)(e.m.RunDue(ctx))
	ok[*partners.Payout](t)(e.m.RecordPayout(ctx, partners.PayoutRequest{PartnerID: a.ID, Amount: 1500, Currency: "USD", Reference: "W1", By: "staff"}))
	e.sync()
	e.want("", "paid out", "1000:85.00", "2300:-5.00", "4000:-100.00", "5100:20.00")
	e.want(a.TenantID, "the agent was paid", "1000:15.00", "1400:5.00", "4100:-20.00")

	// AI credits: an order counts when it is paid; the real cost by day
	order := ok[*invoice.Invoice](t)(e.sales.Buy(ctx, "t1", "small"))
	var nano credits.Nano
	for range 3 {
		use, err := e.meter.Charge(ctx, "t1", "chat", "claude-opus-5-5", ai.Usage{InputTokens: 100_000, OutputTokens: 10_001})
		if err != nil {
			t.Fatal(err)
		}
		nano += use.Cost
	}
	e.sync()
	e.want("", "an unpaid order and an unfinished day change nothing", "1000:85.00", "2300:-5.00", "4000:-100.00", "5100:20.00")
	e.payInvoice(order.ID, "ph-1", "payhere")
	e.at = e.at.AddDate(0, 0, 1)
	e.sync()
	cost := float64(nano) / 1e9
	if cost < 1 {
		t.Fatalf("the calls cost %f", cost)
	}
	e.want("", "credits sold, AI cost", "1000:85.00", "1100:2.00", fmt.Sprintf("2100:%.2f", -cost), "2300:-5.00", "2310:-0.40",
		"4000:-100.00", "4010:-2.00", fmt.Sprintf("5000:%.2f", cost), "5100:20.40")

	// running again, also from nothing in memory, adds nothing
	_, n, _ := e.books.Entries(e.scope(""), books.JournalQuery{})
	again, err := saasbooks.New(saasbooks.Options{Books: e.books, Invoices: e.inv, Payments: e.pay, Partners: e.m, AI: e.meter})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := again.Sync(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, m, _ := e.books.Entries(e.scope(""), books.JournalQuery{}); m != n || n == 0 {
		t.Fatalf("%d entries became %d", n, m)
	}
}

func TestResellerThatBills(t *testing.T) {
	for _, tenancy := range []bool{false, true} {
		t.Run(fmt.Sprint("tenancy ", tenancy), func(t *testing.T) { resellerThatBills(t, tenancy) })
	}
}

func resellerThatBills(t *testing.T, tenancy bool) {
	e := newEnv(t, tenancy)
	ctx := e.ctx
	ok[*partners.Tier](t)(e.m.SaveTier(ctx, &partners.Tier{Kind: partners.Reseller, Key: "r", Name: "R", Rank: 1, Discount: 2000, PaymentTermsDays: 15}))
	r := e.partner(partners.Reseller, "Wholesale", partners.PartnerBills)
	r = ok[*partners.Partner](t)(e.m.UpdatePartner(ctx, r.ID, "staff", func(p *partners.Partner) error {
		p.Prices, p.PayBy = map[string]int64{e.pro.ID: 12000}, partners.PayByPrepaid
		return nil
	}))
	// it pays 50 ahead by bank and 40 on a top-up invoice
	if err := e.m.RecordTopUp(ctx, r.ID, 5000, "USD", "TT-1", "staff"); err != nil {
		t.Fatal(err)
	}
	top, _, err := e.m.TopUp(ctx, r.ID, 4000, "USD")
	if err != nil {
		t.Fatal(err)
	}
	e.sync()
	e.want("", "a transfer; the top-up invoice waits", "1000:50.00", "2400:-50.00")
	e.payInvoice(top.ID, "ph-top", "payhere")
	e.sync()
	e.want("", "both prepayments", "1000:50.00", "1100:40.00", "2400:-90.00")
	e.want(r.TenantID, "the reseller's prepaid balance", "1000:-90.00", "1500:90.00")

	c, _, err := e.m.CreateCustomer(ctx, r.ID, partners.NewCustomer{Name: "Beta", Email: "it@beta.test"})
	if err != nil {
		t.Fatal(err)
	}
	ok[*saas.Subscription](t)(e.m.Order(ctx, r.ID, c.TenantID, partners.OrderRequest{PriceID: e.pro.ID}))
	e.sync()
	e.want(r.TenantID, "its customer was billed 120", "1000:-90.00", "1200:120.00", "1500:90.00", "4000:-120.00")
	e.want("", "nothing of that is the platform's", "1000:50.00", "1100:40.00", "2400:-90.00")

	// the month's statement (80) is paid from the prepaid balance
	e.at = time.Date(2026, 2, 1, 6, 0, 0, 0, time.UTC)
	ok[partners.DueResult](t)(e.m.RunDue(ctx))
	e.sync()
	e.want("", "statement", "1000:50.00", "1100:40.00", "2400:-10.00", "4030:-80.00")
	e.want(r.TenantID, "statement received", "1000:-90.00", "1200:120.00", "1500:10.00", "4000:-120.00", "5200:80.00")
}

func TestTestPaymentsStayOut(t *testing.T) {
	e := newEnv(t, false)
	c := ok[*saas.Customer](t)(e.b.EnsureCustomer(e.ctx, saas.Customer{TenantID: "t1", Name: "Shop", Email: "s@shop.test"}))
	sub := ok[*saas.Subscription](t)(e.b.Subscribe(e.ctx, c.ID, saas.SubscribeRequest{PriceID: e.pro.ID}))
	e.sync()
	p, err := e.pay.Checkout(payment.ForPlatform(e.ctx), "test", payment.CheckoutRequest{Reference: "r1", Amount: 10000, Currency: "USD"})
	if err != nil {
		t.Fatal(err)
	}
	e.payInvoice(sub.LatestInvoiceID, p.ID, "test")
	e.sync()
	e.want("", "paid with test money")
	e.sync()
	e.want("", "still")
}

func TestStartFollowsEvents(t *testing.T) {
	e := newEnv(t, false)
	ctx, stop := context.WithCancel(e.ctx)
	defer stop()
	e.s.Start(ctx, time.Hour)
	c := ok[*saas.Customer](t)(e.b.EnsureCustomer(e.ctx, saas.Customer{TenantID: "t1", Name: "Shop", Email: "s@shop.test"}))
	ok[*saas.Subscription](t)(e.b.Subscribe(e.ctx, c.ID, saas.SubscribeRequest{PriceID: e.pro.ID}))
	for range 80 {
		if _, n, _ := e.books.Entries(e.scope(""), books.JournalQuery{}); n == 1 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the bill never reached the books")
}

// TestWallets: what customers paid for others is owed to them, and only the
// fee is income.
func TestWallets(t *testing.T) {
	e := newEnv(t, false)
	now := func() time.Time { return e.at }
	w := ok[*wallet.Wallets](t)(wallet.New(wallet.Options{Payments: e.pay, Ledger: ledger.New(ledger.Options{Now: now}), Now: now}))
	e.s = ok[*saasbooks.Service](t)(saasbooks.New(saasbooks.Options{Books: e.books, Invoices: e.inv, Payments: e.pay, Now: now,
		Wallets: w, WalletOwner: func(_ context.Context, id string) string { return "Shop " + id }}))
	post := func(mode payment.Mode, key string, lines map[string]int64) {
		t.Helper()
		tx := ledger.Transaction{Key: key, Description: key}
		for code, n := range lines {
			kind, owner, _ := strings.Cut(code, ":")
			typ := map[string]ledger.AccountType{wallet.Owner: ledger.Liability, wallet.Paying: ledger.Liability, wallet.Fees: ledger.Revenue}[kind]
			if typ == "" {
				typ = ledger.Asset
			}
			a, err := w.Ledger().EnsureAccount(ledger.ForPlatform(e.ctx), ledger.Account{Code: wallet.AccountCode(mode, kind, owner), Type: typ})
			if err != nil {
				t.Fatal(err)
			}
			tx.Entries = append(tx.Entries, ledger.Entry{AccountID: a.ID, Amount: n, Currency: "USD"})
		}
		if _, err := w.Ledger().Post(ledger.ForPlatform(e.ctx), tx); err != nil {
			t.Fatal(err)
		}
	}
	post(payment.ModeLive, "sale:1", map[string]int64{"received": 10000, "owner:s1": -9800, "fees": -200})
	post(payment.ModeTest, "sale:2", map[string]int64{"received": 5000, "owner:s1": -5000})
	e.sync()
	e.want("", "a sale", "1100:100.00", "2500:-98.00", "4040:-2.00")
	post(payment.ModeLive, "payout:1", map[string]int64{"owner:s1": 5000, "paying:s1": -5000})
	e.sync()
	e.want("", "on the way", "1100:100.00", "2500:-48.00", "2510:-50.00", "4040:-2.00")
	post(payment.ModeLive, "payout:1#2", map[string]int64{"paying:s1": 5000, "sent": -5000})
	if err := w.Adjust(e.ctx, "s1", payment.ModeLive, -800, "USD", "Chargeback", "staff", "c1"); err != nil {
		t.Fatal(err)
	}
	e.sync()
	e.sync()
	e.want("", "paid and corrected", "1000:-50.00", "1100:100.00", "2500:-40.00", "4040:-2.00", "5300:-8.00")
	list, n, err := e.books.Entries(e.scope(""), books.JournalQuery{})
	if err != nil || n != 4 || list[0].Party != "Shop s1" {
		t.Fatalf("%d %+v %v", n, list, err)
	}
}
