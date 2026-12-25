package saas_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "github.com/mattn/go-sqlite3"

	"github.com/golaravel/gofilament-saas/saas"
	"github.com/hmmdlthf/golaravel/pkg/database"
	"github.com/hmmdlthf/golaravel/pkg/events"
	"github.com/hmmdlthf/golaravel/pkg/features"
	"github.com/hmmdlthf/golaravel/pkg/golaravel"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
	"github.com/hmmdlthf/golaravel/pkg/payment"
	"github.com/hmmdlthf/golaravel/pkg/privacy"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

type env struct {
	b        *saas.Billing
	pay      *payment.Manager
	inv      *invoice.Manager
	feat     *features.Manager
	seats    *features.Feature[int]
	reports  *features.Feature[bool]
	clock    *clock
	starter  *saas.Price
	pro      *saas.Price
	proYear  *saas.Price
	cheap    *saas.Price // $10.13: the test gateway declines it
	trialing *saas.Price
	ev       *events.Dispatcher
	app      *golaravel.Engine
	events   []string
	mu       sync.Mutex
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ev := events.NewDispatcher()
	reg := payment.NewRegistry()
	reg.Register(payment.TestDriver())
	pay := payment.NewManager(payment.Options{Registry: reg, BaseURL: "https://app.test", Events: ev})
	ctx := context.Background()
	if err := pay.SaveGateway(ctx, &payment.GatewayConfig{ID: "test", Driver: "test", Enabled: true,
		Settings: map[string]string{"signing_secret": "s"}}); err != nil {
		t.Fatal(err)
	}
	clk := &clock{t: time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)}
	inv := invoice.New(invoice.Options{Events: ev, Now: clk.now})
	iss, _ := inv.SaveIssuer(ctx, &invoice.Issuer{Party: invoice.Party{Name: "Acme SaaS"}, PaymentTermsDays: 7})
	e := &env{pay: pay, inv: inv, clock: clk, ev: ev}
	e.seats = features.Int("users.max", 1)
	e.reports = features.Bool("reports", false)
	b, err := saas.New(saas.Options{Store: newStore(t), Payments: pay, Invoices: inv, IssuerID: iss.ID,
		GatewayID: "test", Events: ev, Now: e.clock.now, LinkKey: []byte("k"), BaseURL: "https://app.test"})
	if err != nil {
		t.Fatal(err)
	}
	e.b = b
	e.feat = features.NewInMemory(features.Options{Plans: b.FeaturePlans(), Events: ev})
	if err := e.feat.Register(e.seats, e.reports); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{saas.EventSubscriptionRenewed, saas.EventPaymentFailed, saas.EventPlanChanged, "saas.subscription.canceled"} {
		ev.Listen(n, func(name string) events.Listener {
			return func(any) error { e.mu.Lock(); e.events = append(e.events, name); e.mu.Unlock(); return nil }
		}(n))
	}
	starter, _ := b.SavePlan(ctx, &saas.Plan{Key: "starter", Name: "Starter", Public: true, Features: map[string]any{"users.max": 3}})
	pro, err := b.SavePlan(ctx, &saas.Plan{Key: "pro", Name: "Pro", Public: true, Features: map[string]any{"users.max": 20, "reports": true}})
	if err != nil {
		t.Fatal(err)
	}
	trial, _ := b.SavePlan(ctx, &saas.Plan{Key: "trial", Name: "Team", TrialDays: 14})
	cheap, _ := b.SavePlan(ctx, &saas.Plan{Key: "cheap", Name: "Cheap"})
	e.starter, _ = b.CreatePrice(ctx, saas.Price{PlanID: starter.ID, Currency: "USD", Amount: 900})
	e.pro, _ = b.CreatePrice(ctx, saas.Price{PlanID: pro.ID, Currency: "USD", Amount: 3000})
	e.proYear, _ = b.CreatePrice(ctx, saas.Price{PlanID: pro.ID, Currency: "USD", Amount: 30000, Interval: saas.Yearly})
	e.cheap, _ = b.CreatePrice(ctx, saas.Price{PlanID: cheap.ID, Currency: "USD", Amount: 1013})
	e.trialing, _ = b.CreatePrice(ctx, saas.Price{PlanID: trial.ID, Currency: "USD", Amount: 2000})
	e.app = golaravel.New()
	pay.Routes(e.app.Router)
	b.Routes(e.app.Router)
	return e
}

func (e *env) customer(t *testing.T, tenant string) *saas.Customer {
	t.Helper()
	c, err := e.b.EnsureCustomer(context.Background(), saas.Customer{TenantID: tenant, Name: strings.ToUpper(tenant), Email: tenant + "@x.test"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// card saves a card for the customer through the test gateway.
func (e *env) card(t *testing.T, c *saas.Customer) {
	t.Helper()
	pm, _, err := e.b.SaveCard(context.Background(), c.ID, "", "https://app.test/ok", "https://app.test/no")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.pay.HandleWebhook(context.Background(), "test", httptest.NewRequest("POST", "/", nil),
		payment.TestWebhookBody("s", pm.GatewayRef, "pay")); err != nil {
		t.Fatal(err)
	}
}

func (e *env) invoice(t *testing.T, id string) *invoice.Invoice {
	t.Helper()
	inv, err := e.inv.Invoice(invoice.ForPlatform(context.Background()), id)
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

func (e *env) sub(t *testing.T, id string) *saas.Subscription {
	t.Helper()
	s, err := e.b.Subscription(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (e *env) count(name string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, x := range e.events {
		if x == name {
			n++
		}
	}
	return n
}

func TestCardSubscriptionLifecycle(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.customer(t, "acme")
	tenant := privacy.WithTenantID(ctx, "acme")
	if v := e.seats.Value(tenant); v != 1 {
		t.Fatalf("no plan yet: %d", v)
	}

	// no card yet: incomplete, with the first invoice open
	s, err := e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: e.starter.ID})
	if err != nil {
		t.Fatal(err)
	}
	if s.Status != saas.Incomplete || s.LatestInvoiceID == "" || !strings.Contains(s.LastFailure, "card") {
		t.Fatalf("without a card %+v", s)
	}
	if _, err := e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: e.pro.ID}); !errors.Is(err, saas.ErrStatus) {
		t.Fatalf("second subscription: %v", err)
	}
	// saving the card charges the waiting invoice
	e.card(t, c)
	s = e.sub(t, s.ID)
	if s.Status != saas.Active || e.invoice(t, s.LatestInvoiceID).Status != invoice.Paid {
		t.Fatalf("after the card %+v", s)
	}
	if v := e.seats.Value(tenant); v != 3 {
		t.Fatalf("starter features: %d", v)
	}

	// mid-period upgrade: credit for unused starter time, charge for pro
	e.clock.add(15 * 24 * time.Hour) // Jan 25 of a Jan 10 – Feb 10 period
	s, err = e.b.ChangePlan(ctx, s.ID, saas.ChangeRequest{PriceID: e.pro.ID})
	if err != nil {
		t.Fatal(err)
	}
	up := e.invoice(t, s.LatestInvoiceID)
	// 16 of 31 days left: −9.00×16/31 = −4.65, +30.00×16/31 = 15.48
	if up.Status != invoice.Paid || up.Total != 1548-465 || len(up.Lines) != 2 {
		t.Fatalf("proration invoice %+v", up)
	}
	if !features.Enabled(tenant, e.reports) || e.seats.Value(tenant) != 20 {
		t.Fatal("pro features after the upgrade")
	}
	if !s.CurrentPeriodEnd.Equal(time.Date(2026, 2, 10, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("the period moved: %s", s.CurrentPeriodEnd)
	}

	// a downgrade waits for the renewal
	s, err = e.b.ChangePlan(ctx, s.ID, saas.ChangeRequest{PriceID: e.starter.ID})
	if err != nil || s.PendingPriceID != e.starter.ID || s.PriceID != e.pro.ID {
		t.Fatalf("scheduled downgrade %+v %v", s, err)
	}

	// renewal: the downgrade applies, the new period is invoiced and paid
	e.clock.add(17 * 24 * time.Hour)
	if n, err := e.b.RunDue(ctx); err != nil || n != 1 {
		t.Fatalf("run %d %v", n, err)
	}
	s = e.sub(t, s.ID)
	renewal := e.invoice(t, s.LatestInvoiceID)
	if s.PriceID != e.starter.ID || s.PendingPriceID != "" || renewal.Total != 900 || renewal.Status != invoice.Paid ||
		!s.CurrentPeriodStart.Equal(time.Date(2026, 2, 10, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("renewal %+v %+v", s, renewal)
	}
	if n, _ := e.b.RunDue(ctx); n != 0 {
		t.Fatalf("renewed twice: %d", n)
	}
	if e.count(saas.EventSubscriptionRenewed) < 2 {
		t.Fatalf("renewed events %v", e.events)
	}

	// immediate downgrade: the difference becomes credit for the next invoice
	e.clock.add(14 * 24 * time.Hour)
	if s, err = e.b.ChangePlan(ctx, s.ID, saas.ChangeRequest{PriceID: e.pro.ID}); err != nil {
		t.Fatal(err)
	}
	now := false
	if s, err = e.b.ChangePlan(ctx, s.ID, saas.ChangeRequest{PriceID: e.starter.ID, AtPeriodEnd: &now}); err != nil {
		t.Fatal(err)
	}
	cust, _ := e.b.Customer(ctx, c.ID)
	if cust.Credit["USD"] <= 0 {
		t.Fatalf("no credit after an immediate downgrade: %+v", cust)
	}
	e.clock.add(15 * 24 * time.Hour)
	_, _ = e.b.RunDue(ctx)
	s = e.sub(t, s.ID)
	next := e.invoice(t, s.LatestInvoiceID)
	left, _ := e.b.Customer(ctx, c.ID)
	if want := max(0, 900-cust.Credit["USD"]); next.Total != want || left.Credit["USD"] != max(0, cust.Credit["USD"]-900) ||
		next.Status != invoice.Paid {
		t.Fatalf("credit not used: total %d (want %d), credit %d → %d", next.Total, want, cust.Credit["USD"], left.Credit["USD"])
	}

	// cancel at period end, resume, cancel again, then it ends
	if s, err = e.b.Cancel(ctx, s.ID, true, "too expensive"); err != nil || !s.CancelAtPeriodEnd || s.Status != saas.Active {
		t.Fatalf("cancel at period end %+v %v", s, err)
	}
	if s, err = e.b.Resume(ctx, s.ID); err != nil || s.CancelAtPeriodEnd {
		t.Fatalf("resume %+v %v", s, err)
	}
	_, _ = e.b.Cancel(ctx, s.ID, true, "too expensive")
	e.clock.add(40 * 24 * time.Hour)
	_, _ = e.b.RunDue(ctx)
	if s = e.sub(t, s.ID); s.Status != saas.Ended {
		t.Fatalf("after the period %s", s.Status)
	}
	if v := e.seats.Value(privacy.WithTenantID(context.Background(), "acme")); v != 1 {
		t.Fatalf("an ended subscription keeps its features: %d", v)
	}
}

func TestDunningCancelsAfterRetries(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.customer(t, "globex")
	e.card(t, c)
	s, err := e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: e.cheap.ID}) // declined
	if err != nil {
		t.Fatal(err)
	}
	if s.Status != saas.Incomplete {
		t.Fatalf("a declined first charge: %s", s.Status)
	}
	// switch it to a good price for the first period, then make renewals fail
	s2, _ := e.b.Cancel(ctx, s.ID, false, "")
	_ = s2
	s, err = e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: e.starter.ID})
	if err != nil || s.Status != saas.Active {
		t.Fatalf("subscribe %+v %v", s, err)
	}
	if _, err := e.b.ChangePlan(ctx, s.ID, saas.ChangeRequest{PriceID: e.cheap.ID, AtPeriodEnd: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	e.clock.add(32 * 24 * time.Hour)
	_, _ = e.b.RunDue(ctx)
	s = e.sub(t, s.ID)
	if s.Status != saas.PastDue || s.FailedAttempts != 1 || s.NextRetryAt.IsZero() {
		t.Fatalf("after a failed renewal %+v", s)
	}
	tenant := privacy.WithTenantID(ctx, "globex")
	if _, err := e.feat.Plan(tenant); err != nil {
		t.Fatal(err)
	}
	if p, _ := e.feat.Plan(features.WithMemo(tenant)); p != "cheap" {
		t.Fatalf("past due keeps the plan: %q", p)
	}
	for i := 0; i < 3; i++ {
		e.clock.add(6 * 24 * time.Hour)
		_, _ = e.b.RunDue(ctx)
	}
	s = e.sub(t, s.ID)
	if s.Status != saas.Canceled || e.invoice(t, s.LatestInvoiceID).Status != invoice.Uncollectible {
		t.Fatalf("after dunning %+v", s)
	}
	if e.count(saas.EventPaymentFailed) != 5 || e.count("saas.subscription.canceled") == 0 {
		t.Fatalf("events %v", e.events)
	}
}

func TestPastDueRecoversWithANewCard(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.customer(t, "initech")
	s, _ := e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: e.trialing.ID})
	if s.Status != saas.Trialing || s.TrialEnd.IsZero() {
		t.Fatalf("trial %+v", s)
	}
	if p, _ := e.feat.Plan(privacy.WithTenantID(ctx, "initech")); p != "trial" {
		t.Fatalf("trial gives the plan: %q", p)
	}
	e.clock.add(15 * 24 * time.Hour)
	_, _ = e.b.RunDue(ctx) // no card at the end of the trial
	s = e.sub(t, s.ID)
	if s.Status != saas.PastDue || s.LatestInvoiceID == "" {
		t.Fatalf("trial over without a card %+v", s)
	}
	e.card(t, c)
	if s = e.sub(t, s.ID); s.Status != saas.Active || s.FailedAttempts != 0 {
		t.Fatalf("after adding a card %+v", s)
	}
}

func TestInvoiceCollection(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	plan, _ := e.b.Plan(ctx, e.pro.PlanID)
	bank, err := e.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 50000, Collection: saas.CollectInvoice})
	if err != nil {
		t.Fatal(err)
	}
	c := e.customer(t, "umbrella")
	s, err := e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: bank.ID})
	if err != nil || s.Status != saas.Active || e.invoice(t, s.LatestInvoiceID).Status != invoice.Open {
		t.Fatalf("invoice-collected %+v %v", s, err)
	}
	// paid by bank transfer: recorded on the invoice
	if _, err := e.inv.RecordPayment(invoice.ForPlatform(ctx), s.LatestInvoiceID, invoice.PaymentRecord{Ref: "bank-1", Amount: 50000}); err != nil {
		t.Fatal(err)
	}
	if s = e.sub(t, s.ID); !s.NextRetryAt.IsZero() {
		t.Fatalf("paid but still chased: %+v", s)
	}
	// next period unpaid past its due date: past due
	e.clock.add(32 * 24 * time.Hour)
	_, _ = e.b.RunDue(ctx)
	e.clock.add(8 * 24 * time.Hour)
	_, _ = e.b.RunDue(ctx)
	if s = e.sub(t, s.ID); s.Status != saas.PastDue {
		t.Fatalf("overdue invoice %+v", s)
	}
	// the pay link takes the customer to a checkout for the invoice
	rec := httptest.NewRecorder()
	e.app.ServeHTTP(rec, httptest.NewRequest("GET", strings.TrimPrefix(e.b.PayLink(s.LatestInvoiceID), "https://app.test"), nil))
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "/payments/pay_") {
		t.Fatalf("pay link: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	// pay it through the checkout
	list, _, _ := e.pay.Payments(payment.ForPlatform(ctx), payment.PaymentQuery{})
	if _, err := e.pay.HandleWebhook(ctx, "test", httptest.NewRequest("POST", "/", nil),
		payment.TestWebhookBody("s", list[0].GatewayRef, "pay")); err != nil {
		t.Fatal(err)
	}
	if s = e.sub(t, s.ID); s.Status != saas.Active {
		t.Fatalf("after paying by link %+v", s)
	}
	// a tampered link is refused
	rec = httptest.NewRecorder()
	e.app.ServeHTTP(rec, httptest.NewRequest("GET", "/billing/pay?id="+s.LatestInvoiceID+"&exp=9999999999&sig=00", nil))
	if rec.Code != http.StatusGone {
		t.Fatalf("tampered link: %d", rec.Code)
	}
}

func TestGatewayRunSubscription(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	plan, _ := e.b.Plan(ctx, e.pro.PlanID)
	gw, _ := e.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 3000, Collection: saas.CollectGateway})
	gw2, _ := e.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 5000, Collection: saas.CollectGateway, PerSeat: true})
	c := e.customer(t, "hooli")
	s, err := e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: gw.ID, SuccessURL: "https://app.test/ok"})
	if err != nil || s.Status != saas.Incomplete || s.CheckoutURL == "" || s.PaymentSubscriptionID == "" {
		t.Fatalf("gateway subscribe %+v %v", s, err)
	}
	ps, _ := e.pay.Subscription(payment.ForPlatform(ctx), s.PaymentSubscriptionID)
	deliver := func(ref, outcome string) {
		t.Helper()
		if _, err := e.pay.HandleWebhook(ctx, "test", httptest.NewRequest("POST", "/", nil), payment.TestWebhookBody("s", ref, outcome)); err != nil {
			t.Fatal(err)
		}
	}
	deliver(ps.GatewayRef, "pay") // the customer finished the checkout
	s = e.sub(t, s.ID)
	if s.Status != saas.Active || s.CheckoutURL != "" || e.invoice(t, s.LatestInvoiceID).Status != invoice.Paid {
		t.Fatalf("after the gateway checkout %+v", s)
	}
	first := s.LatestInvoiceID
	deliver(ps.GatewayRef, "renew")
	s = e.sub(t, s.ID)
	if s.LatestInvoiceID == first || e.invoice(t, s.LatestInvoiceID).Status != invoice.Paid {
		t.Fatalf("after a gateway renewal %+v", s)
	}
	// the billing run leaves it to the gateway
	e.clock.add(40 * 24 * time.Hour)
	if n, _ := e.b.RunDue(ctx); n != 0 {
		t.Fatalf("the run touched a gateway subscription: %d", n)
	}
	// a plan change goes through a new checkout; the old one keeps running
	s, err = e.b.ChangePlan(ctx, s.ID, saas.ChangeRequest{PriceID: gw2.ID, Quantity: 2})
	if err != nil || s.PendingPaymentSubID == "" || s.PriceID != gw.ID || s.CheckoutURL == "" {
		t.Fatalf("gateway plan change %+v %v", s, err)
	}
	old := s.PaymentSubscriptionID
	next, _ := e.pay.Subscription(payment.ForPlatform(ctx), s.PendingPaymentSubID)
	if next.Amount != 10000 {
		t.Fatalf("2 seats at 50.00: %d", next.Amount)
	}
	deliver(next.GatewayRef, "pay")
	s = e.sub(t, s.ID)
	if s.PriceID != gw2.ID || s.Quantity != 2 || s.PaymentSubscriptionID != next.ID || s.PendingPaymentSubID != "" {
		t.Fatalf("after the new checkout %+v", s)
	}
	if was, _ := e.pay.Subscription(payment.ForPlatform(ctx), old); was.Status != payment.SubCanceled {
		t.Fatalf("the replaced gateway subscription is %s", was.Status)
	}
	// the gateway gives up: canceled
	deliver(next.GatewayRef, "cancel")
	if s = e.sub(t, s.ID); s.Status != saas.Canceled {
		t.Fatalf("gateway canceled: %s", s.Status)
	}
}

func TestConcurrentRunsBillOnce(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.customer(t, "stark")
	e.card(t, c)
	s, _ := e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: e.pro.ID})
	e.clock.add(32 * 24 * time.Hour)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = e.b.RunDue(ctx) }()
	}
	wg.Wait()
	list, _, _ := e.inv.Invoices(invoice.ForPlatform(ctx), invoice.Query{CustomerID: "stark"})
	if len(list) != 2 {
		t.Fatalf("%d invoices for 2 periods", len(list))
	}
	pays, _, _ := e.pay.Payments(payment.ForPlatform(ctx), payment.PaymentQuery{})
	if len(pays) != 2 {
		t.Fatalf("%d charges for 2 periods", len(pays))
	}
	if s = e.sub(t, s.ID); s.Status != saas.Active {
		t.Fatalf("status %s", s.Status)
	}
}

func TestPlansValidateFeatures(t *testing.T) {
	ev := events.NewDispatcher()
	feat := features.NewInMemory(features.Options{Events: ev})
	_ = feat.Register(features.Int("users.max", 1).Rules(features.Range(1, 100)))
	inv := invoice.New(invoice.Options{Events: ev})
	iss, _ := inv.SaveIssuer(context.Background(), &invoice.Issuer{Party: invoice.Party{Name: "x"}})
	b, _ := saas.New(saas.Options{Store: saas.NewMemoryStore(), Payments: payment.NewManager(payment.Options{Events: ev}),
		Invoices: inv, IssuerID: iss.ID, GatewayID: "test", Features: feat, Events: ev})
	if _, err := b.SavePlan(context.Background(), &saas.Plan{Key: "x", Name: "X", Features: map[string]any{"users.max": 500}}); !errors.Is(err, saas.ErrInvalid) {
		t.Fatalf("out of range: %v", err)
	}
	if _, err := b.SavePlan(context.Background(), &saas.Plan{Key: "Bad Key", Name: "X"}); !errors.Is(err, saas.ErrInvalid) {
		t.Fatalf("bad key: %v", err)
	}
	if _, err := b.SavePlan(context.Background(), &saas.Plan{Key: "x", Name: "X"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.SavePlan(context.Background(), &saas.Plan{Key: "x", Name: "Y"}); !errors.Is(err, saas.ErrInvalid) {
		t.Fatalf("duplicate key: %v", err)
	}
}

func ptr[T any](v T) *T { return &v }

// newStore is the store the tests run on: memory, or SQLite in TestSQLStore.
var newStore = func(t *testing.T) saas.Store { return saas.NewMemoryStore() }

// TestSQLStore runs the billing tests on SQLite, and on MySQL and Postgres
// when SAAS_TEST_MYSQL_DSN / SAAS_TEST_POSTGRES_DSN are set (CI sets them).
func TestSQLStore(t *testing.T) {
	backends := []struct{ name, driver, dsn string }{{"sqlite", "sqlite3", ""}}
	if dsn := os.Getenv("SAAS_TEST_MYSQL_DSN"); dsn != "" {
		backends = append(backends, struct{ name, driver, dsn string }{"mysql", "mysql", dsn})
	}
	if dsn := os.Getenv("SAAS_TEST_POSTGRES_DSN"); dsn != "" {
		backends = append(backends, struct{ name, driver, dsn string }{"postgres", "pgx", dsn})
	}
	for _, be := range backends {
		t.Run(be.name, func(t *testing.T) { runSQL(t, be.driver, be.dsn) })
	}
}

func runSQL(t *testing.T, driver, dsn string) {
	prev := newStore
	t.Cleanup(func() { newStore = prev })
	n := 0
	newStore = func(t *testing.T) saas.Store {
		dialect, open := database.SQLite, dsn
		switch driver {
		case "mysql":
			dialect = database.MySQL
		case "pgx":
			dialect = database.Postgres
		default:
			open = "file:" + filepath.Join(t.TempDir(), "saas.db") + "?_busy_timeout=5000&_txlock=immediate"
		}
		db, err := sql.Open(driver, open)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		n++
		prefix := fmt.Sprintf("t%d%d_", time.Now().UnixNano()%1e9, n)
		s, err := saas.NewSQLStore(db, dialect, prefix)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			for _, tb := range []string{"saas_plans", "saas_addons", "saas_offers", "saas_prices", "saas_customers", "saas_subscriptions"} {
				_, _ = db.Exec("DROP TABLE IF EXISTS " + prefix + tb)
			}
		})
		for i := 0; i < 2; i++ {
			if err := s.Migrate(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		return s
	}
	for name, fn := range map[string]func(*testing.T){
		"lifecycle": TestCardSubscriptionLifecycle, "dunning": TestDunningCancelsAfterRetries,
		"recover": TestPastDueRecoversWithANewCard, "invoice": TestInvoiceCollection,
		"gateway": TestGatewayRunSubscription, "concurrent": TestConcurrentRunsBillOnce, "billed_to": TestPartnerBilledSubscription,
		"offer_year": TestOfferYear, "offer_window": TestOfferWindow, "offer_limit": TestOfferLimitIsExact, "offer_give": TestGiveAndEndOffer,
	} {
		t.Run(name, fn)
	}
}

func TestPartnerBilledSubscription(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.customer(t, "acme")
	if _, err := e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: e.pro.ID, BilledTo: "ptn_1"}); err != nil {
		t.Fatal(err)
	}
	s, _ := e.b.LiveSubscription(ctx, "acme")
	if s.Status != saas.Active || s.LatestInvoiceID != "" || s.BilledTo != "ptn_1" {
		t.Fatalf("billed to a partner %+v", s)
	}
	if list, n, _ := e.inv.Invoices(invoice.ForPlatform(ctx), invoice.Query{}); n != 0 {
		t.Fatalf("the customer was invoiced: %+v", list)
	}
	if v := e.seats.Value(privacy.WithTenantID(ctx, "acme")); v != 20 {
		t.Fatalf("pro features: %d", v)
	}
	// renewal: a new period, no invoice
	e.clock.add(32 * 24 * time.Hour)
	if _, err := e.b.RunDue(ctx); err != nil {
		t.Fatal(err)
	}
	s, _ = e.b.Subscription(ctx, s.ID)
	if !s.CurrentPeriodStart.After(s.CreatedAt) || s.LatestInvoiceID != "" {
		t.Fatalf("renewed %+v", s)
	}
	// a change switches now, without invoices
	if s, _ = e.b.ChangePlan(ctx, s.ID, saas.ChangeRequest{PriceID: e.starter.ID, AtPeriodEnd: ptr(false)}); s.PriceID != e.starter.ID {
		t.Fatalf("changed %+v", s)
	}
	if _, n, _ := e.inv.Invoices(invoice.ForPlatform(ctx), invoice.Query{}); n != 0 {
		t.Fatal("a change invoiced the customer")
	}
	// moved to direct billing: the next renewal invoices the customer
	if _, err := e.b.SetBilledTo(ctx, s.ID, ""); err != nil {
		t.Fatal(err)
	}
	e.clock.add(32 * 24 * time.Hour)
	_, _ = e.b.RunDue(ctx)
	if s, _ = e.b.Subscription(ctx, s.ID); s.LatestInvoiceID == "" {
		t.Fatal("not invoiced after moving to direct billing")
	}
	gw, _ := e.b.CreatePrice(ctx, saas.Price{PlanID: e.pro.PlanID, Currency: "USD", Amount: 100, Collection: saas.CollectGateway})
	c2 := e.customer(t, "beta")
	if _, err := e.b.Subscribe(ctx, c2.ID, saas.SubscribeRequest{PriceID: gw.ID, BilledTo: "ptn_1"}); !errors.Is(err, saas.ErrInvalid) {
		t.Fatalf("gateway billed to partner: %v", err)
	}
}
