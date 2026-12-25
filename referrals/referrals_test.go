package referrals_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"github.com/hmmdlthf/golaravel/pkg/ai/credits"
	"github.com/hmmdlthf/golaravel/pkg/database"
	"github.com/hmmdlthf/golaravel/pkg/events"
	"github.com/hmmdlthf/golaravel/pkg/golaravel"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
	"github.com/hmmdlthf/golaravel/pkg/payment"

	"github.com/golaravel/gofilament-saas/referrals"
	"github.com/golaravel/gofilament-saas/saas"
)

var ctx = context.Background()

type env struct {
	t      *testing.T
	now    time.Time
	b      *saas.Billing
	inv    *invoice.Manager
	pay    *payment.Manager
	m      *referrals.Manager
	meter  *credits.Meter
	price  *saas.Price
	mu     sync.Mutex
	events []string
	out    map[string]bool // accounts that can't take part
	fail   error           // from giving bill credit
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db, err := sql.Open("sqlite3", t.TempDir()+"/r.db?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	e := &env{t: t, now: time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC), out: map[string]bool{}}
	clock := func() time.Time { return e.now }
	ev := events.NewDispatcher()
	reg := payment.NewRegistry()
	reg.Register(payment.TestDriver())
	e.pay = payment.NewManager(payment.Options{Registry: reg, BaseURL: "https://app.test", Events: ev})
	if err := e.pay.SaveGateway(ctx, &payment.GatewayConfig{ID: "test", Driver: "test", Enabled: true,
		Settings: map[string]string{"signing_secret": "s"}}); err != nil {
		t.Fatal(err)
	}
	e.inv = invoice.New(invoice.Options{Events: ev, Now: clock})
	iss, _ := e.inv.SaveIssuer(ctx, &invoice.Issuer{Party: invoice.Party{Name: "Acme SaaS"}, PaymentTermsDays: 7})
	bs, err := saas.NewSQLStore(db, database.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := credits.NewSQLStore(db, database.SQLite)
	rs, err := referrals.NewSQLStore(db, database.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	for _, mig := range []func(context.Context) error{bs.Migrate, cs.Migrate, rs.Migrate, rs.Migrate} {
		if err := mig(ctx); err != nil {
			t.Fatal(err)
		}
	}
	e.b, err = saas.New(saas.Options{Store: bs, Payments: e.pay, Invoices: e.inv, IssuerID: iss.ID, GatewayID: "test",
		Events: ev, Now: clock, LinkKey: []byte("k"), BaseURL: "https://app.test"})
	if err != nil {
		t.Fatal(err)
	}
	if e.meter, err = credits.New(credits.Config{Store: cs, Prices: credits.Claude(), CreditValue: 1_000_000}); err != nil {
		t.Fatal(err)
	}
	plan, _ := e.b.SavePlan(ctx, &saas.Plan{Key: "lite", Name: "Lite", Public: true})
	if e.price, err = e.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "LKR", Amount: 250000,
		Collection: saas.CollectInvoice}); err != nil {
		t.Fatal(err)
	}
	bill := referrals.BillCredit(e.b)
	give := bill.Give
	bill.Give = func(ctx context.Context, g referrals.Grant) error {
		if e.fail != nil {
			return e.fail
		}
		return give(ctx, g)
	}
	e.m, err = referrals.New(referrals.Options{Store: rs, Billing: e.b, Events: ev, Now: clock, BaseURL: "https://app.test/",
		Landing: "https://app.test/signup", Kinds: []referrals.Kind{bill, referrals.AICredits(e.meter)},
		Eligible: func(_ context.Context, a string) (bool, error) { return !e.out[a], nil },
		Defaults: referrals.Settings{Enabled: true, HoldDays: 14, LinkDays: 60, YearLimit: 12,
			Referrer: referrals.Reward{Kind: referrals.KindBillCredit, Amounts: map[string]int64{"LKR": 150000}},
			Friend:   referrals.Reward{Kind: referrals.KindBillCredit, Amounts: map[string]int64{"LKR": 100000}}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{referrals.EventJoined, referrals.EventComing, referrals.EventGiven, referrals.EventReview, referrals.EventRefused} {
		ev.Listen(n, func(p any) error {
			e.mu.Lock()
			defer e.mu.Unlock()
			s := strings.TrimPrefix(n, "referrals.")
			if p.(referrals.Event).ToFriend {
				s += " friend"
			}
			e.events = append(e.events, s)
			return nil
		})
	}
	return e
}

func (e *env) days(n int) { e.now = e.now.Add(time.Duration(n) * 24 * time.Hour) }

// shop makes an account with a billing customer.
func (e *env) shop(name, email string) string {
	e.t.Helper()
	id := strings.ToLower(name)
	if _, err := e.b.EnsureCustomer(ctx, saas.Customer{TenantID: id, Name: name, Email: email, Currency: "LKR"}); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) code(account string) string {
	e.t.Helper()
	m, err := e.m.Member(ctx, account)
	if err != nil {
		e.t.Fatal(err)
	}
	return m.Code
}

func (e *env) join(friend, code string) *referrals.Referral {
	e.t.Helper()
	r, err := e.m.Join(ctx, referrals.JoinRequest{Friend: friend, Code: code})
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

// bill subscribes an account and returns its first invoice.
func (e *env) bill(account string) *invoice.Invoice {
	e.t.Helper()
	c, err := e.b.CustomerByTenant(ctx, account)
	if err != nil {
		e.t.Fatal(err)
	}
	s, err := e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: e.price.ID})
	if err != nil {
		e.t.Fatal(err)
	}
	inv, err := e.inv.Invoice(saas.InvoiceContext(ctx), s.LatestInvoiceID)
	if err != nil {
		e.t.Fatal(err)
	}
	return inv
}

func (e *env) paid(inv *invoice.Invoice, ref string) {
	e.t.Helper()
	if _, err := e.inv.RecordPayment(saas.InvoiceContext(ctx), inv.ID, invoice.PaymentRecord{Ref: ref, Amount: inv.AmountDue}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) run() {
	e.t.Helper()
	if _, err := e.m.RunDue(ctx); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) credit(account string) int64 {
	e.t.Helper()
	c, err := e.b.CustomerByTenant(ctx, account)
	if err != nil {
		e.t.Fatal(err)
	}
	return c.Credit["LKR"]
}

func (e *env) get(id string) *referrals.Referral {
	e.t.Helper()
	r, err := e.m.Referral(ctx, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func (e *env) want(id string, st referrals.Status, referrer int64) {
	e.t.Helper()
	r := e.get(id)
	if got := e.credit(r.Referrer); r.Status != st || got != referrer {
		e.t.Fatalf("status %s and credit %d, want %s and %d (%+v)", r.Status, got, st, referrer, r)
	}
}

func TestFromSignUpToReward(t *testing.T) {
	e := newEnv(t)
	owner, friend := e.shop("Nimal", "nimal@gmail.com"), e.shop("Kamala", "kamala@gmail.com")
	code := e.code(owner)
	if !strings.HasPrefix(code, "NIMAL-") || e.code(owner) != code {
		t.Fatalf("code %q", code)
	}
	r := e.join(friend, " "+strings.ToLower(code)+" ")
	if e.credit(friend) != 100000 || r.FriendReward.GivenAt.IsZero() || r.Source != "code" {
		t.Fatalf("welcome credit %d, %+v", e.credit(friend), r)
	}
	inv := e.bill(friend)
	if inv.AmountDue != 150000 {
		t.Fatalf("first bill %d", inv.AmountDue)
	}
	e.want(r.ID, referrals.Joined, 0)
	e.paid(inv, "bank-1")
	e.want(r.ID, referrals.Coming, 0)
	if due := e.get(r.ID).DueAt; !due.Equal(e.now.AddDate(0, 0, 14)) {
		t.Fatalf("due %s", due)
	}
	e.days(13)
	e.run()
	e.want(r.ID, referrals.Coming, 0)
	e.days(1)
	e.run()
	e.want(r.ID, referrals.Rewarded, 150000)
	e.days(3)
	e.run()
	e.want(r.ID, referrals.Rewarded, 150000)
	if got := strings.Join(e.events, ","); got != "joined,given friend,coming,given" {
		t.Fatalf("events %s", got)
	}
	// and it comes off the owner's bill
	if inv := e.bill(owner); inv.AmountDue != 100000 {
		t.Fatalf("owner's bill %d", inv.AmountDue)
	}
}

func TestRefundTakesTheRewardBack(t *testing.T) {
	e := newEnv(t)
	owner, friend := e.shop("Nimal", "n@gmail.com"), e.shop("Kamala", "k@gmail.com")
	r := e.join(friend, e.code(owner))
	inv := e.bill(friend)
	e.paid(inv, "bank-1")
	e.want(r.ID, referrals.Coming, 0)
	if _, _, err := e.inv.CreditNote(saas.InvoiceContext(ctx), inv.ID, nil, "changed their mind"); err != nil {
		t.Fatal(err)
	}
	e.want(r.ID, referrals.Joined, 0)
	e.days(20)
	e.run()
	e.want(r.ID, referrals.Joined, 0)
	// the next bill it pays starts the wait again
	e.days(15)
	if _, err := e.b.RunDue(ctx); err != nil {
		t.Fatal(err)
	}
	list, _, err := e.inv.Invoices(saas.InvoiceContext(ctx), invoice.Query{CustomerID: friend, Status: invoice.Open})
	if err != nil || len(list) != 1 {
		t.Fatalf("renewal: %d %v", len(list), err)
	}
	e.paid(list[0], "bank-2")
	e.want(r.ID, referrals.Coming, 0)
	e.days(14)
	e.run()
	e.want(r.ID, referrals.Rewarded, 150000)
}

// A bill that credit covered whole isn't a payment.
func TestFreeBillDoesNotCount(t *testing.T) {
	e := newEnv(t)
	owner, friend := e.shop("Nimal", "n@gmail.com"), e.shop("Kamala", "k@gmail.com")
	r := e.join(friend, e.code(owner))
	if _, err := e.b.AddCredit(ctx, friend, "LKR", 900000, "gift", ""); err != nil {
		t.Fatal(err)
	}
	if inv := e.bill(friend); inv.Status != invoice.Paid || inv.AmountPaid != 0 {
		t.Fatalf("invoice %s paid %d", inv.Status, inv.AmountPaid)
	}
	e.days(30)
	e.run()
	e.want(r.ID, referrals.Joined, 0)
}

func TestWhoCanRefer(t *testing.T) {
	e := newEnv(t)
	owner := e.shop("Nimal", "nimal.perera+shop@gmail.com")
	code := e.code(owner)
	twin := e.shop("Twin", "nimalperera@gmail.com")
	if _, err := e.m.Join(ctx, referrals.JoinRequest{Friend: twin, Code: code}); !errors.Is(err, referrals.ErrSelf) {
		t.Fatalf("same mailbox: %v", err)
	}
	if _, err := e.m.Join(ctx, referrals.JoinRequest{Friend: owner, Code: code}); !errors.Is(err, referrals.ErrSelf) {
		t.Fatalf("same account: %v", err)
	}
	if _, err := e.m.Join(ctx, referrals.JoinRequest{Friend: e.shop("X", "x@x.lk"), Code: "NOBODY-1234"}); !errors.Is(err, referrals.ErrNotFound) {
		t.Fatalf("unknown code: %v", err)
	}
	friend := e.shop("Kamala", "k@gmail.com")
	if _, err := e.m.Join(ctx, referrals.JoinRequest{Friend: friend, Code: code, ClickedAt: e.now.AddDate(0, 0, -61)}); !errors.Is(err, referrals.ErrInvalid) {
		t.Fatalf("old link: %v", err)
	}
	e.out[friend] = true
	if _, err := e.m.Join(ctx, referrals.JoinRequest{Friend: friend, Code: code}); !errors.Is(err, referrals.ErrNotEligible) {
		t.Fatalf("a partner's customer: %v", err)
	}
	delete(e.out, friend)
	if err := e.m.Block(ctx, owner, true); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Join(ctx, referrals.JoinRequest{Friend: friend, Code: code}); !errors.Is(err, referrals.ErrNotFound) {
		t.Fatalf("blocked: %v", err)
	}
	if err := e.m.Block(ctx, owner, false); err != nil {
		t.Fatal(err)
	}
	r := e.join(friend, code)
	other := e.shop("Other", "o@gmail.com")
	if _, err := e.m.Join(ctx, referrals.JoinRequest{Friend: friend, Code: e.code(other)}); !errors.Is(err, referrals.ErrDuplicate) {
		t.Fatalf("second referrer: %v", err)
	}
	// it moves to a partner before the reward is given
	e.paid(e.bill(friend), "bank")
	e.out[friend] = true
	e.days(14)
	e.run()
	e.want(r.ID, referrals.Refused, 0)
}

func TestSameCompanyWaitsForStaff(t *testing.T) {
	e := newEnv(t)
	owner, friend := e.shop("Nimal", "a@nimalstores.lk"), e.shop("Branch", "b@nimalstores.lk")
	r := e.join(friend, e.code(owner))
	if r.Review == "" || e.credit(friend) != 0 {
		t.Fatalf("review %q, credit %d", r.Review, e.credit(friend))
	}
	e.paid(e.bill(friend), "bank")
	e.days(20)
	e.run()
	e.want(r.ID, referrals.Coming, 0)
	if list, n, _ := e.m.Referrals(ctx, referrals.Query{Review: true, Search: "BRANCH"}); n != 1 || list[0].ID != r.ID {
		t.Fatalf("waiting for staff: %d", n)
	}
	if _, err := e.m.Approve(ctx, r.ID, "staff@app.test"); err != nil {
		t.Fatal(err)
	}
	e.want(r.ID, referrals.Rewarded, 150000)
	if e.credit(friend) != 100000 {
		t.Fatalf("friend's credit %d", e.credit(friend))
	}
	if _, err := e.m.Refuse(ctx, r.ID, "staff", "late"); !errors.Is(err, referrals.ErrStatus) {
		t.Fatalf("refusing a given reward: %v", err)
	}
}

func TestRefuse(t *testing.T) {
	e := newEnv(t)
	owner, friend := e.shop("Nimal", "n@gmail.com"), e.shop("Kamala", "k@gmail.com")
	r := e.join(friend, e.code(owner))
	if _, err := e.m.Refuse(ctx, r.ID, "staff", "Same person"); err != nil {
		t.Fatal(err)
	}
	e.paid(e.bill(friend), "bank")
	e.days(30)
	e.run()
	e.want(r.ID, referrals.Refused, 0)
}

func TestYearLimit(t *testing.T) {
	e := newEnv(t)
	if err := e.m.UpdateSettings(ctx, func(s *referrals.Settings) error { s.YearLimit = 2; return nil }); err != nil {
		t.Fatal(err)
	}
	owner := e.shop("Nimal", "n@gmail.com")
	var last string
	for _, n := range []string{"A1", "B2", "C3"} {
		f := e.shop(n, n+"@gmail.com")
		last = e.join(f, e.code(owner)).ID
		e.paid(e.bill(f), "bank-"+n)
		e.days(14)
		e.run()
	}
	e.want(last, referrals.Coming, 300000)
	if e.get(last).Review == "" {
		t.Fatal("the third should wait for staff")
	}
	if _, err := e.m.Approve(ctx, last, "staff"); err != nil {
		t.Fatal(err)
	}
	e.want(last, referrals.Rewarded, 450000)
}

func TestPromisesAreKept(t *testing.T) {
	e := newEnv(t)
	owner, friend := e.shop("Nimal", "n@gmail.com"), e.shop("Kamala", "k@gmail.com")
	r := e.join(friend, e.code(owner))
	if err := e.m.UpdateSettings(ctx, func(s *referrals.Settings) error {
		s.Enabled, s.HoldDays, s.Referrer.Amounts["LKR"] = false, 90, 1
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Join(ctx, referrals.JoinRequest{Friend: e.shop("Late", "l@gmail.com"), Code: r.Code}); !errors.Is(err, referrals.ErrDisabled) {
		t.Fatalf("switched off: %v", err)
	}
	e.paid(e.bill(friend), "bank")
	e.days(14)
	e.run()
	e.want(r.ID, referrals.Rewarded, 150000)
	if err := e.m.UpdateSettings(ctx, func(s *referrals.Settings) error { s.Friend.Kind = "gold"; return nil }); !errors.Is(err, referrals.ErrInvalid) {
		t.Fatalf("unknown kind: %v", err)
	}
}

func TestFailedRewardIsTriedAgain(t *testing.T) {
	e := newEnv(t)
	owner, friend := e.shop("Nimal", "n@gmail.com"), e.shop("Kamala", "k@gmail.com")
	e.fail = errors.New("database is down")
	r := e.join(friend, e.code(owner))
	if e.get(r.ID).LastError == "" {
		t.Fatal("the failure should show")
	}
	e.fail = nil
	e.run() // not before an hour
	if e.credit(friend) != 0 {
		t.Fatal("too early")
	}
	e.now = e.now.Add(time.Hour)
	e.run()
	if got := e.get(r.ID); e.credit(friend) != 100000 || got.LastError != "" {
		t.Fatalf("credit %d, error %q", e.credit(friend), got.LastError)
	}
	e.fail = errors.New("down again")
	e.paid(e.bill(friend), "bank")
	e.days(14)
	if _, err := e.m.RunDue(ctx); err == nil {
		t.Fatal("RunDue should report it")
	}
	e.want(r.ID, referrals.Rewarded, 0)
	e.fail = nil
	e.days(1)
	e.run()
	e.run()
	e.want(r.ID, referrals.Rewarded, 150000)
}

func TestAICreditsAfterPaying(t *testing.T) {
	e := newEnv(t)
	if err := e.m.UpdateSettings(ctx, func(s *referrals.Settings) error {
		s.Friend = referrals.Reward{Kind: referrals.KindAICredits, Amounts: map[string]int64{"": 2000}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	owner, friend := e.shop("Nimal", "n@gmail.com"), e.shop("Kamala", "k@gmail.com")
	r := e.join(friend, e.code(owner))
	if got := e.m.Text(r.FriendReward); got != "2,000 AI credits" {
		t.Fatalf("text %q", got)
	}
	bal, _ := e.meter.Balance(ctx, friend)
	if bal.Bought != 0 {
		t.Fatal("given before paying")
	}
	e.paid(e.bill(friend), "bank")
	if bal, _ = e.meter.Balance(ctx, friend); bal.Bought != 2000*credits.Credit {
		t.Fatalf("balance %+v", bal)
	}
}

func TestOfferThatDoesNotCombine(t *testing.T) {
	e := newEnv(t)
	owner, friend := e.shop("Nimal", "n@gmail.com"), e.shop("Kamala", "k@gmail.com")
	r, err := e.m.Join(ctx, referrals.JoinRequest{Friend: friend, Code: e.code(owner), NoFriendReward: true})
	if err != nil {
		t.Fatal(err)
	}
	e.paid(e.bill(friend), "bank")
	e.days(14)
	e.run()
	e.want(r.ID, referrals.Rewarded, 150000)
	if e.credit(friend) != 0 {
		t.Fatal("the friend has an offer already")
	}
}

// Payments, sign-ups and the timer meet: every reward is given once.
func TestAtTheSameTime(t *testing.T) {
	e := newEnv(t)
	owner, friend := e.shop("Nimal", "n@gmail.com"), e.shop("Kamala", "k@gmail.com")
	r := e.join(friend, e.code(owner))
	e.paid(e.bill(friend), "bank")
	e.days(14)
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() { _, _ = e.m.RunDue(ctx) })
	}
	wg.Wait()
	e.days(1)
	e.run()
	e.want(r.ID, referrals.Rewarded, 150000)
	n := 0
	for _, ev := range e.events {
		if ev == "given" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("told %d times", n)
	}
}

func TestLink(t *testing.T) {
	e := newEnv(t)
	owner := e.shop("Nimal", "n@gmail.com")
	mem, _ := e.m.Member(ctx, owner)
	if e.m.Link(mem) != "https://app.test/i/"+mem.Code {
		t.Fatal(e.m.Link(mem))
	}
	app := golaravel.New()
	e.m.Routes(app.Router)
	open := func(code string) *http.Response {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest("GET", "/i/"+code, nil))
		return w.Result()
	}
	res := open(strings.ToLower(mem.Code))
	if res.StatusCode != 302 || res.Header.Get("Location") != "https://app.test/signup" || len(res.Cookies()) != 1 {
		t.Fatalf("%d %v", res.StatusCode, res.Header)
	}
	req := httptest.NewRequest("GET", "/signup", nil)
	req.AddCookie(res.Cookies()[0])
	if c, ok := e.m.From(req); !ok || c.Code != mem.Code || !c.At.Equal(e.now) {
		t.Fatalf("click %+v %v", c, ok)
	}
	if res := open("NOPE-1234"); res.StatusCode != 302 || len(res.Cookies()) != 0 {
		t.Fatalf("unknown code: %d %v", res.StatusCode, res.Cookies())
	}
	inv, err := e.m.Invitation(ctx, mem.Code, "LKR")
	if err != nil || inv.Name != "Nimal" || inv.Reward != "LKR 1,000 off" {
		t.Fatalf("invitation %+v %v", inv, err)
	}
}
