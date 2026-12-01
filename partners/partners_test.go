package partners_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "github.com/mattn/go-sqlite3"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/golaravel/pkg/database"
	"github.com/golaravel/golaravel/pkg/events"
	"github.com/golaravel/golaravel/pkg/golaravel"
	"github.com/golaravel/golaravel/pkg/invoice"
	"github.com/golaravel/golaravel/pkg/ledger"
	"github.com/golaravel/golaravel/pkg/payment"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

type env struct {
	m     *partners.Manager
	b     *saas.Billing
	pay   *payment.Manager
	inv   *invoice.Manager
	ev    *events.Dispatcher
	clock *clock
	app   *golaravel.Engine
	pro   *saas.Price // $100 / month, invoice-collected
	card  *saas.Price // $50 / month, card
	fired []string
	mu    sync.Mutex
}

// newStore is the partner store the tests run on: memory, or SQL in
// TestSQLStore.
var newStore = func(t *testing.T) partners.Store { return partners.NewMemoryStore() }

func newEnv(t *testing.T, cfg partners.Config) *env {
	t.Helper()
	tt = t
	ctx := context.Background()
	ev := events.NewDispatcher()
	reg := payment.NewRegistry()
	reg.Register(payment.TestDriver())
	clk := &clock{t: time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)}
	pay := payment.NewManager(payment.Options{Registry: reg, BaseURL: "https://app.test", Events: ev})
	if err := pay.SaveGateway(ctx, &payment.GatewayConfig{ID: "test", Driver: "test", Enabled: true,
		Settings: map[string]string{"signing_secret": "s"}}); err != nil {
		t.Fatal(err)
	}
	inv := invoice.New(invoice.Options{Events: ev, Now: clk.now})
	iss, _ := inv.SaveIssuer(ctx, &invoice.Issuer{Party: invoice.Party{Name: "Acme SaaS"}})
	b, err := saas.New(saas.Options{Store: saas.NewMemoryStore(), Payments: pay, Invoices: inv, IssuerID: iss.ID,
		GatewayID: "test", Events: ev, Now: clk.now, LinkKey: []byte("k"), BaseURL: "https://app.test"})
	if err != nil {
		t.Fatal(err)
	}
	m, err := partners.New(partners.Options{Store: newStore(t), Config: cfg, Billing: b,
		Ledger: ledger.New(ledger.Options{Now: clk.now}), Events: ev, BaseURL: "https://app.test", Now: clk.now,
		ProvisionTenant: func(_ context.Context, p *partners.Partner) (string, error) { return "org-" + p.ID, nil },
		ProvisionCustomer: func(_ context.Context, _ *partners.Partner, c partners.NewCustomer) (string, error) {
			return "cust-" + strings.ReplaceAll(strings.Split(c.Email, "@")[0], ".", "-"), nil
		},
		CustomerURL: func(i *partners.CustomerInvite) string { return "https://app.test/app/billing/partner?invite=" + i.ID }})
	if err != nil {
		t.Fatal(err)
	}
	e := &env{m: m, b: b, pay: pay, inv: inv, ev: ev, clock: clk}
	for _, n := range []string{partners.EventTierChanged, partners.EventTierWarning, partners.EventAttributionRefused,
		partners.EventCommissionCreated, "partners.partner.active", partners.EventInvited, partners.EventCustomerInvited, partners.EventOrder} {
		ev.Listen(n, func(name string) events.Listener {
			return func(any) error { e.mu.Lock(); e.fired = append(e.fired, name); e.mu.Unlock(); return nil }
		}(n))
	}
	plan, _ := b.SavePlan(ctx, &saas.Plan{Key: "pro", Name: "Pro", Public: true})
	e.pro, _ = b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 10000, Collection: saas.CollectInvoice})
	e.card, _ = b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 5000})
	e.app = golaravel.New()
	pay.Routes(e.app.Router)
	b.Routes(e.app.Router)
	m.Routes(e.app.Router)
	return e
}

func (e *env) count(name string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, f := range e.fired {
		if f == name {
			n++
		}
	}
	return n
}

// tt is the running test, for must and must2.
var tt *testing.T

func must[T any](v T, err error) T {
	tt.Helper()
	if err != nil {
		tt.Fatal(err)
	}
	return v
}

func must2[A, B any](a A, b B, err error) (A, B) {
	tt.Helper()
	if err != nil {
		tt.Fatal(err)
	}
	return a, b
}

func open(t *testing.T, m *partners.Manager, k partners.Kind) {
	t.Helper()
	must(m.UpdateSettings(context.Background(), func(s *partners.Settings) error {
		s.Join = map[partners.Kind]partners.JoinMode{k: partners.JoinOpen}
		return nil
	}))
}

// activeAgent applies, approves and onboards an agent.
func (e *env) activeAgent(t *testing.T, name, email string) *partners.Partner {
	t.Helper()
	ctx := context.Background()
	m := e.m
	open(t, m, partners.Agent)
	if _, _, err := m.Agreements(ctx, partners.AgreementQuery{Kind: partners.Agent, Key: "partner"}); err != nil {
		t.Fatal(err)
	}
	if list, _, _ := m.Agreements(ctx, partners.AgreementQuery{Kind: partners.Agent}); len(list) == 0 {
		must(m.PublishAgreement(ctx, partners.Agreement{Kind: partners.Agent, Title: "Agent agreement",
			Body: "{{partner.name}} earns {{commission.rate}}."}))
	}
	p := must(m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: name, Email: email, Country: "us"}))
	p = must(m.Approve(ctx, p.ID, partners.ApproveRequest{By: "staff"}))
	p = must(m.UpdatePartner(ctx, p.ID, "agent", func(p *partners.Partner) error { p.Address = "1 Main St"; return nil }))
	cur := must(m.CurrentAgreements(ctx, p))
	must(m.Accept(ctx, p.ID, cur[0].ID, partners.AcceptInfo{UserID: "u1", IP: "203.0.113.9", UserAgent: "test"}))
	p = must(m.CompleteStep(ctx, p.ID, partners.StepPayoutAccount, true, "staff"))
	if p.Status != partners.Active {
		t.Fatalf("agent not active: %s", p.Status)
	}
	return p
}

func (e *env) program(t *testing.T, rules ...partners.Rule) *partners.Program {
	t.Helper()
	return must(e.m.SaveProgram(context.Background(), &partners.Program{Name: "Default", Default: true, HoldDays: 30,
		Threshold: map[string]int64{"USD": 1000}, Rules: rules}))
}

func (e *env) customer(t *testing.T, tenant string) *saas.Customer {
	t.Helper()
	return must(e.b.EnsureCustomer(context.Background(), saas.Customer{TenantID: tenant, Name: "Customer " + tenant,
		Email: "owner@" + tenant + ".test"}))
}

// payNext pays the subscription's open invoice by bank transfer.
func (e *env) payNext(t *testing.T, subID string) *invoice.Invoice {
	t.Helper()
	ctx := invoice.ForPlatform(context.Background())
	s := must(e.b.Subscription(context.Background(), subID))
	inv := must(e.inv.Invoice(ctx, s.LatestInvoiceID))
	if inv.Status != invoice.Open {
		t.Fatalf("invoice %s is %s", inv.ID, inv.Status)
	}
	return must(e.inv.RecordPayment(ctx, inv.ID, invoice.PaymentRecord{Ref: "bank-" + inv.ID, Amount: inv.AmountDue}))
}

func (e *env) comms(q partners.CommissionQuery) []*partners.Commission {
	list, _ := must2(e.m.Commissions(context.Background(), q))
	return list
}

func (e *env) balance(t *testing.T, partnerID string) partners.Balance {
	t.Helper()
	for _, b := range must(e.m.Balances(context.Background(), partnerID)) {
		if b.Currency == "USD" {
			return b
		}
	}
	return partners.Balance{Currency: "USD"}
}

func TestApplicationsAndOnboarding(t *testing.T) {
	e := newEnv(t, partners.Config{Agents: true, Resellers: true})
	ctx := context.Background()
	m := e.m
	if _, err := m.Apply(ctx, partners.Application{Kind: partners.Distributor, Name: "D", Email: "d@d.test"}); !errors.Is(err, partners.ErrDisabled) {
		t.Fatalf("distributors are off: %v", err)
	}
	// invitation only by default
	if _, err := m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: "R", Email: "r@r.test"}); !errors.Is(err, partners.ErrDisabled) {
		t.Fatalf("open sign-up refused: %v", err)
	}
	inv, link := must2(m.Invite(ctx, partners.Reseller, "sales@resell.test", "Resell Co", "staff"))
	if !strings.Contains(link, "/partners/apply/reseller?invite="+inv.ID) || e.count(partners.EventInvited) != 1 {
		t.Fatalf("invite link %s", link)
	}
	p := must(m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: "Resell Co", Email: "Sales@Resell.test", Invite: inv.ID}))
	if p.Status != partners.Applied || p.Email != "sales@resell.test" || p.InviteID != inv.ID {
		t.Fatalf("application %+v", p)
	}
	if _, err := m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: "X", Email: "x@x.test", Invite: inv.ID}); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("used invite: %v", err)
	}
	// open sign-up, a duplicate, rejection and the waiting period
	open(t, m, partners.Agent)
	a := must(m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "Agency", Email: "me@agency.test",
		TaxID: "US-123", Country: "US"}))
	if _, err := m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "Agency", Email: "me@agency.test"}); !errors.Is(err, partners.ErrDuplicate) {
		t.Fatalf("second application: %v", err)
	}
	b := must(m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "Agency 2", Email: "two@agency.test", TaxID: "us 123"}))
	dups := must(m.Duplicates(ctx, b.ID))
	if len(dups) != 1 || dups[0].Partner.ID != a.ID || !strings.Contains(dups[0].Reason, "domain") || !strings.Contains(dups[0].Reason, "tax ID") {
		t.Fatalf("duplicates %+v", dups)
	}
	must(m.StartReview(ctx, b.ID, "staff"))
	if _, err := m.Reject(ctx, b.ID, "", "staff"); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("reject without a reason: %v", err)
	}
	b = must(m.Reject(ctx, b.ID, "duplicate of Agency", "staff"))
	if _, err := m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "Agency 2", Email: "two@agency.test"}); !errors.Is(err, partners.ErrStatus) {
		t.Fatalf("reapply too soon: %v", err)
	}
	e.clock.add(31 * 24 * time.Hour)
	must(m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "Agency 2", Email: "two@agency.test"}))

	// approval: lowest tier, a tenant, a referral code
	bronze := must(m.SaveTier(ctx, &partners.Tier{Kind: partners.Agent, Key: "bronze", Name: "Bronze", Rank: 1, CommissionRate: 1000}))
	must(m.SaveTier(ctx, &partners.Tier{Kind: partners.Agent, Key: "gold", Name: "Gold", Rank: 3, CommissionRate: 2500}))
	e.program(t, partners.Rule{Type: partners.Percent})
	agr := must(m.PublishAgreement(ctx, partners.Agreement{Kind: partners.Agent, Title: "Agent agreement",
		Body: "{{partner.name}} ({{tier.name}}) earns {{commission.rate}} on {{partner.kind}} terms. {{unknown}}"}))
	a = must(m.Approve(ctx, a.ID, partners.ApproveRequest{By: "staff"}))
	if a.Status != partners.Onboarding || a.TierID != bronze.ID || a.TenantID != "org-"+a.ID {
		t.Fatalf("approved %+v", a)
	}
	if codes := must(m.Codes(ctx, a.ID)); len(codes) != 1 || !strings.HasPrefix(codes[0].ID, "agency-") {
		t.Fatalf("codes %+v", codes)
	}
	steps := must(m.Checklist(ctx, a.ID))
	state := map[string]partners.StepState{}
	for _, s := range steps {
		state[s.Key] = s
	}
	if state["agreement"].Done || state["profile"].Done || !strings.Contains(state["profile"].Hint, "address") ||
		state["payout_account"].Done || state["training"].Required {
		t.Fatalf("checklist %+v", steps)
	}
	// accepting keeps the rendered text and its hash
	acc := must(m.Accept(ctx, a.ID, agr.ID, partners.AcceptInfo{UserID: "u1", UserName: "Me", IP: "203.0.113.9", UserAgent: "UA"}))
	if acc.Text != "Agency (Bronze) earns 10% on Agent terms. {{unknown}}" || !acc.Verify() || acc.IP != "203.0.113.9" {
		t.Fatalf("acceptance %+v", acc)
	}
	must(m.UpdatePartner(ctx, a.ID, "me", func(p *partners.Partner) error { p.Address = "1 Main St"; return nil }))
	if a = must(m.Partner(ctx, a.ID)); a.Status != partners.Onboarding {
		t.Fatalf("payout account still missing: %s", a.Status)
	}
	a = must(m.CompleteStep(ctx, a.ID, partners.StepPayoutAccount, true, "staff"))
	if a.Status != partners.Active || a.ActivatedAt.IsZero() || e.count("partners.partner.active") != 1 {
		t.Fatalf("not active %+v", a)
	}
	// a new required version with a deadline restricts after it passes
	v2 := must(m.PublishAgreement(ctx, partners.Agreement{Kind: partners.Agent, Title: "Agent agreement", Body: "v2",
		Required: true, Deadline: e.clock.now().Add(7 * 24 * time.Hour)}))
	if v2.VersionNo != 2 {
		t.Fatalf("version %d", v2.VersionNo)
	}
	if ok, _ := m.CanEarn(ctx, a); !ok {
		t.Fatal("restricted before the deadline")
	}
	e.clock.add(8 * 24 * time.Hour)
	if ok, why := m.CanEarn(ctx, a); ok || !strings.Contains(why, "version 2") {
		t.Fatalf("not restricted after the deadline: %s", why)
	}
	must(m.Accept(ctx, a.ID, v2.ID, partners.AcceptInfo{UserID: "u1"}))
	if ok, why := m.CanEarn(ctx, a); !ok {
		t.Fatalf("still restricted: %s", why)
	}
	if _, err := m.Accept(ctx, a.ID, agr.ID, partners.AcceptInfo{UserID: "u1"}); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("accepting an old version: %v", err)
	}
	// custom terms for one partner win over the kind's
	custom := must(m.PublishAgreement(ctx, partners.Agreement{PartnerID: a.ID, Title: "Custom terms", Body: "{{commission.rate}}"}))
	if cur := must(m.CurrentAgreements(ctx, a)); len(cur) != 1 || cur[0].ID != custom.ID {
		t.Fatalf("current %+v", cur)
	}
	must(m.UpdatePartner(ctx, a.ID, "staff", func(p *partners.Partner) error {
		p.Vars = map[string]string{"commission.rate": "30%"}
		return nil
	}))
	a = must(m.Partner(ctx, a.ID))
	if acc := must(m.Accept(ctx, a.ID, custom.ID, partners.AcceptInfo{UserID: "u1"})); acc.Text != "30%" {
		t.Fatalf("custom vars: %q", acc.Text)
	}
	cs := must(m.Countersign(ctx, acc.ID, "ceo"))
	if cs.CountersignedBy != "ceo" {
		t.Fatalf("countersign %+v", cs)
	}
	// suspend, reactivate, terminate
	a = must(m.Suspend(ctx, a.ID, "late documents", "staff"))
	if ok, _ := m.CanEarn(ctx, a); ok {
		t.Fatal("suspended partner can earn")
	}
	if a = must(m.Reactivate(ctx, a.ID, "staff")); a.Status != partners.Active {
		t.Fatalf("reactivated: %s", a.Status)
	}
	if a = must(m.Terminate(ctx, a.ID, "left", "staff")); a.Status != partners.Terminated {
		t.Fatalf("terminated: %s", a.Status)
	}
}

func TestAgentCommissions(t *testing.T) {
	e := newEnv(t, partners.Config{Agents: true})
	ctx := context.Background()
	m := e.m
	e.program(t, partners.Rule{Type: partners.Percent, Rate: 2000, Duration: partners.Recurring, Months: 2})
	agent := e.activeAgent(t, "Agency", "me@agency.test")
	code := must(m.Codes(ctx, agent.ID))[0]

	// self-referral is refused; a stranger's tenant is attributed
	if _, err := m.Attribute(ctx, partners.AttributeRequest{TenantID: agent.TenantID, Code: code.ID}); !errors.Is(err, partners.ErrSelfReferral) {
		t.Fatalf("own tenant: %v", err)
	}
	if _, err := m.Attribute(ctx, partners.AttributeRequest{TenantID: "t1", Code: code.ID, CustomerEmail: "ME@agency.test"}); !errors.Is(err, partners.ErrSelfReferral) {
		t.Fatalf("own email: %v", err)
	}
	c := e.customer(t, "acme")
	a := must(m.Attribute(ctx, partners.AttributeRequest{TenantID: "acme", Code: strings.ToUpper(code.ID)}))
	if a.PartnerID != agent.ID || a.Flag != "" || a.CustomerLabel != "C****** a***" || a.Code != code.ID {
		t.Fatalf("attribution %+v", a)
	}
	if again := must(m.Attribute(ctx, partners.AttributeRequest{TenantID: "acme", Code: code.ID})); again.ID != a.ID {
		t.Fatal("attributed twice")
	}
	if code = must(m.Code(ctx, code.ID)); code.Signups != 1 {
		t.Fatalf("signups %d", code.Signups)
	}

	// paid invoice → pending commission: 20% of the paid amount
	s := must(e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: e.pro.ID}))
	inv1 := e.payNext(t, s.ID)
	list, _ := must2(m.Commissions(ctx, partners.CommissionQuery{PartnerID: agent.ID}))
	if len(list) != 1 || list[0].Amount != 2000 || list[0].Status != partners.Pending || list[0].Base != 10000 {
		t.Fatalf("commissions %+v", list)
	}
	com := list[0]
	if b := e.balance(t, agent.ID); b.Pending != 2000 || b.Payable != 0 {
		t.Fatalf("balance %+v", b)
	}
	// a replayed event earns nothing more
	e.ev.Dispatch(invoice.EventPaid, invoice.Event{Invoice: inv1})
	if _, n, _ := m.Commissions(ctx, partners.CommissionQuery{PartnerID: agent.ID}); n != 1 {
		t.Fatalf("replay: %d commissions", n)
	}
	// the hold ends → approved and payable
	e.clock.add(29 * 24 * time.Hour)
	if r := must(m.RunDue(ctx)); r.Approved != 0 {
		t.Fatal("approved during the hold")
	}
	e.clock.add(2 * 24 * time.Hour)
	if r := must(m.RunDue(ctx)); r.Approved != 1 {
		t.Fatalf("run %+v", r)
	}
	if b := e.balance(t, agent.ID); b.Pending != 0 || b.Payable != 2000 {
		t.Fatalf("after approval %+v", b)
	}
	// a credit note for a quarter after approval → clawback
	must2(e.inv.CreditNote(invoice.ForPlatform(ctx), inv1.ID,
		[]invoice.Line{{Description: "Goodwill", Amount: 2500}}, "goodwill"))
	com = must(m.Commission(ctx, com.ID))
	if com.Net() != 1500 || len(com.Reversals) != 1 || !com.Reversals[0].Clawback {
		t.Fatalf("clawback %+v", com)
	}
	if b := e.balance(t, agent.ID); b.Payable != 1500 {
		t.Fatalf("after clawback %+v", b)
	}
	// renewals: month 2 earns, month 3 is past the 2 recurring months
	must(e.b.RunDue(ctx))
	e.payNext(t, s.ID)
	e.clock.add(31 * 24 * time.Hour)
	must(e.b.RunDue(ctx))
	e.payNext(t, s.ID)
	if _, n, _ := m.Commissions(ctx, partners.CommissionQuery{PartnerID: agent.ID}); n != 2 {
		t.Fatalf("recurring 2 months: %d commissions", n)
	}
	// payouts: at most the payable balance
	if _, err := m.RecordPayout(ctx, partners.PayoutRequest{PartnerID: agent.ID, Amount: 1501, Currency: "usd"}); !errors.Is(err, partners.ErrInsufficient) {
		t.Fatalf("overpaying: %v", err)
	}
	due := must(m.DuePayouts(ctx))
	if len(due) != 1 || due[0].Amount != 1500 || !due[0].Ready {
		t.Fatalf("due payouts %+v", due)
	}
	po := must(m.RecordPayout(ctx, partners.PayoutRequest{PartnerID: agent.ID, Amount: 1500, Currency: "USD", Reference: "WIRE-1", By: "staff"}))
	if po.LedgerTx == "" || e.balance(t, agent.ID).Payable != 0 {
		t.Fatalf("payout %+v %+v", po, e.balance(t, agent.ID))
	}
	st := must(m.Statement(ctx, agent.ID, "USD", time.Time{}, e.clock.now().Add(time.Hour)))
	if st.Closing != 0 || len(st.Lines) != 3 { // approval, clawback, payout
		t.Fatalf("statement %+v", st)
	}
	// the ledger is whole: reposting adds nothing
	must(m.RepairLedger(ctx))
	if b := e.balance(t, agent.ID); b.Payable != 0 || b.Pending != 2000 {
		t.Fatalf("after repair %+v", b)
	}
	// a clawback after the payout carries a negative balance forward
	e.clock.add(31 * 24 * time.Hour)
	must(m.RunDue(ctx))
	first := must(m.Commission(ctx, com.ID))
	must(m.Clawback(ctx, first.ID, 1500, "chargeback", "staff"))
	if b := e.balance(t, agent.ID); b.Payable != 2000-1500 {
		t.Fatalf("negative carried: %+v", b)
	}
	if _, err := m.Clawback(ctx, first.ID, 1, "again", ""); err != nil {
		t.Fatal(err)
	}
	if first = must(m.Commission(ctx, first.ID)); first.Net() != 0 {
		t.Fatalf("clawed back below zero: %d", first.Net())
	}
}

func TestRefundDuringHoldAndFlags(t *testing.T) {
	e := newEnv(t, partners.Config{Agents: true})
	ctx := context.Background()
	m := e.m
	e.program(t, partners.Rule{Type: partners.Flat, Amount: 1000, Currency: "USD", Duration: partners.FirstPayment})
	agent := e.activeAgent(t, "Corp Partners", "rep@corp.test")
	code := must(m.Codes(ctx, agent.ID))[0]
	c := must(e.b.EnsureCustomer(ctx, saas.Customer{TenantID: "corpsub", Name: "Corp Sub", Email: "it@corp.test"}))
	a := must(m.Attribute(ctx, partners.AttributeRequest{TenantID: "corpsub", Code: code.ID}))
	if a.Flag == "" {
		t.Fatal("same domain not flagged")
	}
	// card subscription: saving the card pays the first invoice
	s := must(e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: e.card.ID}))
	pm, _, err := e.b.SaveCard(ctx, c.ID, "", "https://app.test/ok", "https://app.test/no")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.pay.HandleWebhook(ctx, "test", httptest.NewRequest("POST", "/", nil), payment.TestWebhookBody("s", pm.GatewayRef, "pay")); err != nil {
		t.Fatal(err)
	}
	inv := must(e.inv.Invoice(invoice.ForPlatform(ctx), must(e.b.Subscription(ctx, s.ID)).LatestInvoiceID))
	if inv.Status != invoice.Paid || len(inv.Payments) != 1 {
		t.Fatalf("invoice %+v", inv)
	}
	com := e.comms(partners.CommissionQuery{PartnerID: agent.ID})
	if len(com) != 1 || com[0].Amount != 1000 || com[0].Flag == "" || !com[0].Test {
		t.Fatalf("flagged flat commission %+v", com)
	}
	// refunds during the hold lower it, then void it
	pid := inv.Payments[0].Ref
	must(e.pay.Refund(payment.ForPlatform(ctx), pid, 2500, "half"))
	c0 := must(m.Commission(ctx, com[0].ID))
	if c0.Net() != 500 || c0.Status != partners.Pending {
		t.Fatalf("half refund %+v", c0)
	}
	must(e.pay.Refund(payment.ForPlatform(ctx), pid, 2500, "rest"))
	c0 = must(m.Commission(ctx, com[0].ID))
	if c0.Net() != 0 || c0.Status != partners.Voided {
		t.Fatalf("full refund %+v", c0)
	}
	if b := e.balance(t, agent.ID); b.Pending != 0 || b.Payable != 0 {
		t.Fatalf("balance %+v", b)
	}
	// flagged commissions wait for staff past the hold
	c2 := must(e.b.EnsureCustomer(ctx, saas.Customer{TenantID: "corp2", Name: "Corp Two", Email: "x@corp.test"}))
	must(m.Attribute(ctx, partners.AttributeRequest{TenantID: "corp2", Code: code.ID}))
	s2 := must(e.b.Subscribe(ctx, c2.ID, saas.SubscribeRequest{PriceID: e.pro.ID}))
	e.payNext(t, s2.ID)
	e.clock.add(40 * 24 * time.Hour)
	if r := must(m.RunDue(ctx)); r.Approved != 0 {
		t.Fatal("flagged commission approved automatically")
	}
	pending := e.comms(partners.CommissionQuery{PartnerID: agent.ID, Status: partners.Pending})
	if len(pending) != 1 {
		t.Fatalf("pending %+v", pending)
	}
	if _, err := m.VoidCommission(ctx, pending[0].ID, "self-dealing"); err != nil {
		t.Fatal(err)
	}
	// payouts need a verified payout account
	must(m.CompleteStep(ctx, agent.ID, partners.StepPayoutAccount, false, "staff"))
	if ok, _, _ := m.PayoutReady(ctx, agent.ID); ok {
		t.Fatal("payout ready without an account")
	}
}

func TestTiers(t *testing.T) {
	e := newEnv(t, partners.Config{Agents: true})
	ctx := context.Background()
	m := e.m
	bronze := must(m.SaveTier(ctx, &partners.Tier{Kind: partners.Agent, Key: "bronze", Name: "Bronze", Rank: 1, CommissionRate: 1000}))
	silver := must(m.SaveTier(ctx, &partners.Tier{Kind: partners.Agent, Key: "silver", Name: "Silver", Rank: 2, CommissionRate: 2000,
		Criteria: []partners.Criterion{{Metric: partners.Revenue12M, Min: 15000, Currency: "usd"}, {Metric: partners.ActiveCustomers, Min: 1}}}))
	if _, err := m.SaveTier(ctx, &partners.Tier{Kind: partners.Agent, Key: "silver", Name: "Dup"}); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("duplicate key: %v", err)
	}
	if _, err := m.SaveTier(ctx, &partners.Tier{Kind: partners.Agent, Key: "x", Name: "X",
		Criteria: []partners.Criterion{{Metric: partners.Revenue12M, Min: 1}}}); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("revenue without currency: %v", err)
	}
	// rate 0: the tier's commission rate applies
	e.program(t, partners.Rule{Type: partners.Percent})
	agent := e.activeAgent(t, "Agency", "me@agency.test")
	if agent.TierID != bronze.ID {
		t.Fatalf("start tier %s", agent.TierID)
	}
	code := must(m.Codes(ctx, agent.ID))[0]
	c := e.customer(t, "acme")
	must(m.Attribute(ctx, partners.AttributeRequest{TenantID: "acme", Code: code.ID}))
	s := must(e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: e.pro.ID}))
	e.payNext(t, s.ID)
	pr := must(m.Progress(ctx, agent.ID))
	if pr.Next == nil || pr.Next.ID != silver.ID || len(pr.Lines) != 2 || pr.Lines[0].Text != "USD 100.00 of USD 150.00" || !pr.Lines[1].Met {
		t.Fatalf("progress %+v", pr)
	}
	// $100 isn't enough; a second month makes it $200 → upgrade
	agent = must(m.Evaluate(ctx, agent.ID))
	if agent.TierID != bronze.ID {
		t.Fatal("upgraded too early")
	}
	e.clock.add(31 * 24 * time.Hour)
	must(e.b.RunDue(ctx))
	inv2 := e.payNext(t, s.ID)
	if _, err := m.ReviewTiers(ctx, true); err != nil {
		t.Fatal(err)
	}
	agent = must(m.Partner(ctx, agent.ID))
	if agent.TierID != silver.ID || e.count(partners.EventTierChanged) != 1 {
		t.Fatalf("not upgraded: %s", agent.TierID)
	}
	// invoices issued before the upgrade earn at the old rate
	com := e.comms(partners.CommissionQuery{InvoiceID: inv2.ID})
	if len(com) != 1 || com[0].Rate != 1000 {
		t.Fatalf("rate before upgrade %+v", com)
	}
	e.clock.add(31 * 24 * time.Hour)
	must(e.b.RunDue(ctx))
	inv3 := e.payNext(t, s.ID)
	if com = e.comms(partners.CommissionQuery{InvoiceID: inv3.ID}); com[0].Rate != 2000 {
		t.Fatalf("rate after upgrade %+v", com)
	}
	// the customer leaves; a year later revenue drops: a warning, then a downgrade
	must(e.b.Cancel(ctx, s.ID, false, "bye"))
	e.clock.add(366 * 24 * time.Hour)
	if n := must(m.ReviewTiers(ctx, false)); n != 1 {
		t.Fatalf("review due: %d", n)
	}
	if agent = must(m.Partner(ctx, agent.ID)); agent.TierID != silver.ID || agent.Misses != 1 || e.count(partners.EventTierWarning) != 1 {
		t.Fatalf("warning %+v", agent)
	}
	if n := must(m.ReviewTiers(ctx, false)); n != 0 {
		t.Fatal("reviewed again within the month")
	}
	e.clock.add(31 * 24 * time.Hour)
	must(m.ReviewTiers(ctx, false))
	if agent = must(m.Partner(ctx, agent.ID)); agent.TierID != bronze.ID {
		t.Fatalf("not downgraded: %s", agent.TierID)
	}
	// a pin holds against the review until it ends
	must(m.PinTier(ctx, agent.ID, silver.ID, "launch partner", e.clock.now().Add(40*24*time.Hour), "ceo"))
	e.clock.add(31 * 24 * time.Hour)
	must(m.ReviewTiers(ctx, true))
	if agent = must(m.Partner(ctx, agent.ID)); agent.TierID != silver.ID {
		t.Fatal("pin ignored")
	}
	e.clock.add(10 * 24 * time.Hour)
	must(m.ReviewTiers(ctx, true))
	must(m.ReviewTiers(ctx, true))
	if agent = must(m.Partner(ctx, agent.ID)); agent.TierID != bronze.ID || agent.Pin != nil {
		t.Fatalf("pin did not end: %+v", agent)
	}
}

func TestResellerReplacesAgent(t *testing.T) {
	e := newEnv(t, partners.Config{Agents: true, Resellers: true})
	ctx := context.Background()
	m := e.m
	e.program(t, partners.Rule{Type: partners.Percent, Rate: 1000})
	agent := e.activeAgent(t, "Agency", "me@agency.test")
	code := must(m.Codes(ctx, agent.ID))[0]
	e.customer(t, "acme")
	agentAttr := must(m.Attribute(ctx, partners.AttributeRequest{TenantID: "acme", Code: code.ID}))

	open(t, m, partners.Reseller)
	r := must(m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: "Resell", Email: "r@resell.test"}))
	must(m.Approve(ctx, r.ID, partners.ApproveRequest{}))
	ra := must(m.AttributeManual(ctx, "acme", r.ID, "staff"))
	if ra.PartnerKind != partners.Reseller {
		t.Fatalf("reseller attribution %+v", ra)
	}
	old := must(m.Attribution(ctx, agentAttr.ID))
	if old.Live() || !strings.Contains(old.EndReason, "Reseller Resell") {
		t.Fatalf("agent attribution not ended %+v", old)
	}
	// an agent can't take a reseller's customer
	if _, err := m.Attribute(ctx, partners.AttributeRequest{TenantID: "acme", Code: code.ID}); !errors.Is(err, partners.ErrDuplicate) ||
		e.count(partners.EventAttributionRefused) != 1 {
		t.Fatalf("agent over reseller: %v", err)
	}
	// the reseller's customer earns the agent nothing
	c := must(e.b.CustomerByTenant(ctx, "acme"))
	s := must(e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: e.pro.ID}))
	e.payNext(t, s.ID)
	if _, n, _ := m.Commissions(ctx, partners.CommissionQuery{}); n != 0 {
		t.Fatalf("%d commissions", n)
	}
}

func TestReferralLinksAndApplyForm(t *testing.T) {
	e := newEnv(t, partners.Config{Agents: true})
	ctx := context.Background()
	m := e.m
	must(m.SaveProgram(ctx, &partners.Program{Name: "P", Default: true, AttributionDays: 30,
		Rules: []partners.Rule{{Type: partners.Percent, Rate: 1000}}}))
	agent := e.activeAgent(t, "Agency", "me@agency.test")
	code := must(m.Codes(ctx, agent.ID))[0]
	if link := m.ReferralLink(code.ID); link != "https://app.test/r/"+code.ID {
		t.Fatalf("link %s", link)
	}
	do := func(method, target string, body url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		var req *http.Request
		if body != nil {
			req = httptest.NewRequest(method, target, strings.NewReader(body.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req = httptest.NewRequest(method, target, nil)
		}
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		e.app.ServeHTTP(rec, req)
		return rec
	}
	rec := do("GET", "/r/"+code.ID+"?to=/pricing", nil)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "https://app.test/pricing" {
		t.Fatalf("redirect %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if loc := do("GET", "/r/"+code.ID+"?to=//evil.test", nil).Header().Get("Location"); loc != "https://app.test" {
		t.Fatalf("open redirect: %s", loc)
	}
	ck := rec.Result().Cookies()
	if len(ck) != 1 || ck[0].Name != "partner_ref" || ck[0].MaxAge != 30*24*3600 || !ck[0].HttpOnly {
		t.Fatalf("cookie %+v", ck)
	}
	if code = must(m.Code(ctx, code.ID)); code.Clicks != 2 {
		t.Fatalf("clicks %d", code.Clicks)
	}
	// signup with the cookie attributes the customer
	req := httptest.NewRequest("POST", "/signup", nil)
	req.AddCookie(ck[0])
	a := must(m.AttributeHTTP(ctx, req, "acme", "owner@acme.test"))
	if a.Source != partners.SourceLink || a.PartnerID != agent.ID {
		t.Fatalf("attribution %+v", a)
	}
	// an old click is outside the window
	e.clock.add(31 * 24 * time.Hour)
	req = httptest.NewRequest("POST", "/signup", nil)
	req.AddCookie(ck[0])
	if _, err := m.AttributeHTTP(ctx, req, "late", "x@late.test"); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("expired click: %v", err)
	}

	// the public application form
	if rec := do("GET", "/partners/apply/agent", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Become an agent") {
		t.Fatalf("form %d", rec.Code)
	}
	must(m.UpdateSettings(ctx, func(s *partners.Settings) error {
		s.Fields = map[partners.Kind][]partners.Field{partners.Agent: {{Name: "audience", Label: "Your audience", Required: true}}}
		return nil
	}))
	rec = do("POST", "/partners/apply/agent", url.Values{"name": {"New Agency"}, "email": {"hi@new.test"}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Your audience is required") ||
		!strings.Contains(rec.Body.String(), `value="hi@new.test"`) {
		t.Fatalf("missing field %d %s", rec.Code, rec.Body.String())
	}
	rec = do("POST", "/partners/apply/agent", url.Values{"name": {"New Agency"}, "email": {"hi@new.test"}, "f_audience": {"Developers"}})
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), "we have your application") {
		t.Fatalf("submit %d", rec.Code)
	}
	ps, _ := must2(m.Partners(ctx, partners.PartnerQuery{Status: partners.Applied}))
	if len(ps) != 1 || ps[0].Fields["audience"] != "Developers" {
		t.Fatalf("applications %+v", ps)
	}
	// closed kinds 404
	must(m.UpdateSettings(ctx, func(s *partners.Settings) error { s.Paused = map[partners.Kind]bool{partners.Agent: true}; return nil }))
	if rec := do("GET", "/partners/apply/agent", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("paused: %d", rec.Code)
	}
}

// TestSQLStore runs the tests on SQLite, and on MySQL and Postgres when
// PARTNERS_TEST_MYSQL_DSN / PARTNERS_TEST_POSTGRES_DSN are set.
func TestSQLStore(t *testing.T) {
	backends := []struct{ name, driver, dsn string }{{"sqlite", "sqlite3", ""}}
	if dsn := os.Getenv("PARTNERS_TEST_MYSQL_DSN"); dsn != "" {
		backends = append(backends, struct{ name, driver, dsn string }{"mysql", "mysql", dsn})
	}
	if dsn := os.Getenv("PARTNERS_TEST_POSTGRES_DSN"); dsn != "" {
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
	newStore = func(t *testing.T) partners.Store {
		dialect, open := database.SQLite, dsn
		switch driver {
		case "mysql":
			dialect = database.MySQL
		case "pgx":
			dialect = database.Postgres
		default:
			open = "file:" + filepath.Join(t.TempDir(), "partners.db") + "?_busy_timeout=5000&_txlock=immediate"
		}
		db, err := sql.Open(driver, open)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		n++
		prefix := fmt.Sprintf("p%d%d_", time.Now().UnixNano()%1e9, n)
		s, err := partners.NewSQLStore(db, dialect, prefix)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + prefix + "partner_docs") })
		for range 2 {
			if err := s.Migrate(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		return s
	}
	for name, fn := range map[string]func(*testing.T){
		"applications": TestApplicationsAndOnboarding, "commissions": TestAgentCommissions, "refunds": TestRefundDuringHoldAndFlags,
		"tiers": TestTiers, "reseller": TestResellerReplacesAgent, "platform_bills": TestResellerPlatformBills, "links": TestReferralLinksAndApplyForm,
	} {
		t.Run(name, fn)
	}
}

// activeReseller applies, approves and onboards a reseller.
func (e *env) activeReseller(t *testing.T, name, email string, mode partners.BillingMode) *partners.Partner {
	t.Helper()
	ctx := context.Background()
	m := e.m
	open(t, m, partners.Reseller)
	if list, _, _ := m.Agreements(ctx, partners.AgreementQuery{Kind: partners.Reseller}); len(list) == 0 {
		must(m.PublishAgreement(ctx, partners.Agreement{Kind: partners.Reseller, Title: "Reseller agreement",
			Body: "{{partner.name}} buys at {{tier.discount}} off list price."}))
	}
	p := must(m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: name, Email: email, Country: "gb", TaxID: "GB1"}))
	p = must(m.Approve(ctx, p.ID, partners.ApproveRequest{BillingMode: mode}))
	p = must(m.UpdatePartner(ctx, p.ID, "r", func(p *partners.Partner) error { p.Address = "2 High St"; return nil }))
	cur := must(m.CurrentAgreements(ctx, p))
	acc := must(m.Accept(ctx, p.ID, cur[0].ID, partners.AcceptInfo{UserID: "r1"}))
	if !strings.Contains(acc.Text, "% off list price") {
		t.Fatalf("reseller agreement %q", acc.Text)
	}
	p = must(m.CompleteStep(ctx, p.ID, partners.StepPayoutAccount, true, "staff"))
	if p.Status != partners.Active {
		t.Fatalf("reseller not active: %s", p.Status)
	}
	return p
}

func TestResellerPlatformBills(t *testing.T) {
	e := newEnv(t, partners.Config{Agents: true, Resellers: true})
	ctx := context.Background()
	m := e.m
	must(m.SaveTier(ctx, &partners.Tier{Kind: partners.Reseller, Key: "registered", Name: "Registered", Rank: 1, Discount: 1000}))
	must(m.SaveTier(ctx, &partners.Tier{Kind: partners.Reseller, Key: "gold", Name: "Gold", Rank: 2, Discount: 2000,
		Criteria: []partners.Criterion{{Metric: partners.Revenue12M, Min: 10000, Currency: "USD"}}}))
	e.program(t, partners.Rule{Type: partners.Percent, Rate: 1000})
	agent := e.activeAgent(t, "Agency", "me@agency.test")
	r := e.activeReseller(t, "Resell Ltd", "sales@resell.test", "")
	if r.Mode() != partners.PlatformBills {
		t.Fatalf("mode %s", r.Mode())
	}

	// an agent's customer accepts the reseller's invitation: the reseller replaces the agent
	acme := e.customer(t, "acme")
	code := must(m.Codes(ctx, agent.ID))[0]
	agentAttr := must(m.Attribute(ctx, partners.AttributeRequest{TenantID: "acme", Code: code.ID}))
	if _, err := m.InviteCustomer(ctx, r.ID, partners.CustomerInviteRequest{Email: "sales@resell.test"}); !errors.Is(err, partners.ErrSelfReferral) {
		t.Fatalf("self invite: %v", err)
	}
	inv := must(m.InviteCustomer(ctx, r.ID, partners.CustomerInviteRequest{Email: acme.Email, Name: "Acme", Message: "We'll look after you"}))
	if _, err := m.InviteCustomer(ctx, r.ID, partners.CustomerInviteRequest{Email: acme.Email}); !errors.Is(err, partners.ErrDuplicate) {
		t.Fatalf("second invite: %v", err)
	}
	if e.count(partners.EventCustomerInvited) != 1 {
		t.Fatal("no invitation event")
	}
	// the customer sees it by its billing email, and accepts
	open := must(m.InvitesForCustomer(ctx, "acme"))
	if len(open) != 1 || open[0].ID != inv.ID {
		t.Fatalf("invites for acme %+v", open)
	}
	if _, err := m.AcceptCustomerInvite(ctx, inv.ID, "", "owner"); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("accept without tenant: %v", err)
	}
	a := must(m.AcceptCustomerInvite(ctx, inv.ID, "acme", "owner"))
	if a.PartnerID != r.ID || a.Source != partners.SourceInvitation {
		t.Fatalf("attribution %+v", a)
	}
	if old := must(m.Attribution(ctx, agentAttr.ID)); old.Live() {
		t.Fatal("agent still attributed")
	}
	if _, err := m.AcceptCustomerInvite(ctx, inv.ID, "acme", "owner"); !errors.Is(err, partners.ErrStatus) {
		t.Fatalf("accepted twice: %v", err)
	}
	if _, err := m.InviteCustomer(ctx, r.ID, partners.CustomerInviteRequest{Email: acme.Email, TenantID: "acme"}); !errors.Is(err, partners.ErrDuplicate) {
		t.Fatalf("invite own customer: %v", err)
	}
	// another reseller can't take it; a declined invitation stays declined
	r2 := e.activeReseller(t, "Other Resell", "hi@other.test", "")
	inv2 := must(m.InviteCustomer(ctx, r2.ID, partners.CustomerInviteRequest{Email: acme.Email}))
	if _, err := m.AcceptCustomerInvite(ctx, inv2.ID, "acme", "owner"); !errors.Is(err, partners.ErrDuplicate) {
		t.Fatalf("second reseller: %v", err)
	}
	must(m.DeclineCustomerInvite(ctx, inv2.ID, "acme", "owner"))
	if open := must(m.InvitesForCustomer(ctx, "acme")); len(open) != 0 {
		t.Fatalf("still open %+v", open)
	}

	// the reseller creates a customer and orders for it
	c2, a2 := must2(m.CreateCustomer(ctx, r.ID, partners.NewCustomer{Name: "Beta Co", Email: "it@beta.test", Country: "gb"}))
	if c2.TenantID != "cust-it" || a2.Source != partners.SourceCreated || a2.CustomerLabel != "Beta Co" {
		t.Fatalf("created %+v %+v", c2, a2)
	}
	s := must(m.Order(ctx, r.ID, "acme", partners.OrderRequest{PriceID: e.pro.ID, By: "rep"}))
	if s.Meta["partner"] != r.ID || e.count(partners.EventOrder) != 1 {
		t.Fatalf("order %+v", s)
	}
	if _, err := m.Order(ctx, r2.ID, "acme", partners.OrderRequest{PriceID: e.pro.ID}); !errors.Is(err, partners.ErrNotFound) {
		t.Fatalf("ordering for another's customer: %v", err)
	}
	if _, err := m.CancelOrder(ctx, r2.ID, s.ID, true, ""); !errors.Is(err, partners.ErrNotFound) {
		t.Fatalf("canceling another's order: %v", err)
	}
	if _, err := m.Order(ctx, agent.ID, "acme", partners.OrderRequest{PriceID: e.pro.ID}); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("agents don't order: %v", err)
	}

	// the platform bills list price; the reseller earns its 10% discount as margin
	e.payNext(t, s.ID)
	list := e.comms(partners.CommissionQuery{PartnerID: r.ID})
	if len(list) != 1 || list[0].Kind != partners.KindMargin || list[0].Amount != 1000 || list[0].Rate != 1000 {
		t.Fatalf("margin %+v", list)
	}
	if n := len(e.comms(partners.CommissionQuery{PartnerID: agent.ID})); n != 0 {
		t.Fatalf("agent earned on a reseller's customer: %d", n)
	}
	e.clock.add(31 * 24 * time.Hour)
	must(m.RunDue(ctx))
	if b := e.balance(t, r.ID); b.Payable != 1000 {
		t.Fatalf("margin payable %+v", b)
	}
	// revenue lifts the reseller to Gold; the next invoice earns 20%
	must(m.ReviewTiers(ctx, true))
	if r = must(m.Partner(ctx, r.ID)); r.TierID == "" || must(m.Tier(ctx, r.TierID)).Key != "gold" {
		t.Fatalf("tier %s", r.TierID)
	}
	must(e.b.RunDue(ctx))
	e.payNext(t, s.ID)
	if list = e.comms(partners.CommissionQuery{PartnerID: r.ID, Status: partners.Pending}); len(list) != 1 || list[0].Amount != 2000 {
		t.Fatalf("gold margin %+v", list)
	}
	// changes and cancels go through billing
	s = must(m.CancelOrder(ctx, r.ID, s.ID, true, ""))
	if !s.CancelAtPeriodEnd {
		t.Fatal("not canceled at period end")
	}
	s = must(m.ResumeOrder(ctx, r.ID, s.ID))
	if s.CancelAtPeriodEnd {
		t.Fatal("not resumed")
	}
	custs, n := must2(m.ResellerCustomers(ctx, r.ID, 1, 10))
	if n != 2 || len(custs) != 2 {
		t.Fatalf("customers %d", n)
	}
	// partner-billed resellers come later
	pb := e.activeReseller(t, "Wholesale", "buy@wholesale.test", partners.PartnerBills)
	if _, err := m.InviteCustomer(ctx, pb.ID, partners.CustomerInviteRequest{Email: "x@y.test"}); !errors.Is(err, partners.ErrDisabled) {
		t.Fatalf("partner bills: %v", err)
	}
}
