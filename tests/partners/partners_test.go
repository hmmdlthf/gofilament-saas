package partners_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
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

	"github.com/golaravel/gofilament-affiliates/partners"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/hmmdlthf/golaravel/pkg/database"
	"github.com/hmmdlthf/golaravel/pkg/events"
	"github.com/hmmdlthf/golaravel/pkg/golaravel"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
	"github.com/hmmdlthf/golaravel/pkg/ledger"
	"github.com/hmmdlthf/golaravel/pkg/payment"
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

func newEnv(t *testing.T, cfg partners.Config, set ...func(*partners.Options)) *env {
	t.Helper()
	tt = t
	ctx := context.Background()
	ev := events.NewDispatcher()
	reg := payment.NewRegistry()
	reg.Register(payment.TestDriver())
	reg.Register(payment.ManualPayoutDriver())
	clk := &clock{t: time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)}
	pay := payment.NewManager(payment.Options{Registry: reg, BaseURL: "https://app.test", Events: ev})
	if err := pay.SaveGateway(ctx, &payment.GatewayConfig{ID: "test", Driver: "test", Enabled: true,
		Settings: map[string]string{"signing_secret": "s"}}); err != nil {
		t.Fatal(err)
	}
	if err := pay.SaveGateway(ctx, &payment.GatewayConfig{ID: "bank", Driver: "manual_payout", Name: "Bank transfer", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	inv := invoice.New(invoice.Options{Events: ev, Now: clk.now})
	iss, _ := inv.SaveIssuer(ctx, &invoice.Issuer{Party: invoice.Party{Name: "Acme SaaS"}})
	b, err := saas.New(saas.Options{Store: saas.NewMemoryStore(), Payments: pay, Invoices: inv, IssuerID: iss.ID,
		GatewayID: "test", Events: ev, Now: clk.now, LinkKey: []byte("k"), BaseURL: "https://app.test"})
	if err != nil {
		t.Fatal(err)
	}
	opts := partners.Options{Store: newStore(t), Config: cfg, Billing: b,
		Ledger: ledger.New(ledger.Options{Now: clk.now}), Events: ev, BaseURL: "https://app.test", Now: clk.now,
		ProvisionTenant: func(_ context.Context, p *partners.Partner) (string, error) { return "org-" + p.ID, nil },
		ProvisionCustomer: func(_ context.Context, _ *partners.Partner, c partners.NewCustomer) (string, error) {
			return "cust-" + strings.ReplaceAll(strings.Split(c.Email, "@")[0], ".", "-"), nil
		},
		CustomerURL: func(i *partners.CustomerInvite) string { return "https://app.test/app/billing/partner?invite=" + i.ID },
		LinkKey:     []byte("partner-links"),
		AccessRoles: map[string]string{"support": "Support", "billing": "Billing admin"},
		Domains:     hosting,
		LookupTXT: func(_ context.Context, name string) ([]string, error) {
			dnsMu.Lock()
			defer dnsMu.Unlock()
			if r, ok := dnsRecords[name]; ok {
				return r, nil
			}
			return nil, errors.New("no such host")
		},
		StatementTax: func(_ context.Context, buyer *partners.Partner) *invoice.Tax {
			if buyer.Meta["vat"] == "1" {
				return &invoice.Tax{Name: "VAT", Rate: 2000}
			}
			return nil
		}}
	for _, fn := range set {
		fn(&opts)
	}
	m, err := partners.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{m: m, b: b, pay: pay, inv: inv, ev: ev, clock: clk}
	for _, n := range []string{partners.EventTierChanged, partners.EventTierWarning, partners.EventAttributionRefused,
		partners.EventCommissionCreated, "partners.partner.active", partners.EventInvited, partners.EventCustomerInvited, partners.EventOrder,
		partners.EventStatementIssued, partners.EventCustomersAtRisk, partners.EventCustomerInvoiced,
		partners.EventTopUp, partners.EventCardSaved, partners.EventStatementChargeFailed,
		partners.EventTransferDisputed, partners.EventTransferCompleted, partners.EventAccessEnded,
		partners.EventPayoutUpdated, partners.EventPayoutAccountReady} {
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

// fakeHosting records the domains the app is asked to serve.
type fakeHosting struct {
	mu     sync.Mutex
	served map[string]bool
	fail   error
}

var hosting = &fakeHosting{served: map[string]bool{}}

func (h *fakeHosting) AddDomain(_ context.Context, d string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.fail != nil {
		return h.fail
	}
	h.served[d] = true
	return nil
}

func (h *fakeHosting) RemoveDomain(_ context.Context, d string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.served, d)
	return nil
}

func (h *fakeHosting) has(d string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.served[d]
}

func (h *fakeHosting) failWith(err error) {
	h.mu.Lock()
	h.fail = err
	h.mu.Unlock()
}

// dnsRecords are the TXT records the tests' resolver answers with.
var (
	dnsMu      sync.Mutex
	dnsRecords = map[string][]string{}
)

func setTXT(name string, v ...string) {
	dnsMu.Lock()
	dnsRecords[name] = v
	dnsMu.Unlock()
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
		"tiers": TestTiers, "reseller": TestResellerReplacesAgent, "platform_bills": TestResellerPlatformBills,
		"partner_bills": TestPartnerBills, "distributors": TestDistributors, "partner_pay": TestPartnerTaxCardAndPrepaid,
		"transfers": TestTransfers, "access": TestAccessGrants, "auto_payouts": TestAutomatedPayouts,
		"white_label": TestWhiteLabel, "brand_domains": TestBrandUploadsAndDomains, "links": TestReferralLinksAndApplyForm,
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
	step := partners.StepPayoutAccount
	if p.Mode() == partners.PartnerBills {
		step = partners.StepBilling // it pays rather than gets paid
	}
	if p.Mode() == partners.PartnerPrice {
		// it sets its prices before it can sell: Pro at $120, $300 setup
		p = must(m.SetSellPrice(ctx, p.ID, e.pro.ID, 12000, 30000, "r1"))
	}
	p = must(m.CompleteStep(ctx, p.ID, step, true, "staff"))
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
}

// partnerBillsEnv has reseller and distributor tiers and a $200 "team" price.
func partnerBillsEnv(t *testing.T, set ...func(*partners.Options)) (*env, *saas.Price) {
	e := newEnv(t, partners.Config{Distributors: true, Resellers: true}, set...)
	ctx := context.Background()
	must(e.m.SaveTier(ctx, &partners.Tier{Kind: partners.Reseller, Key: "registered", Name: "Registered", Rank: 1, Discount: 2000,
		PaymentTermsDays: 15}))
	must(e.m.SaveTier(ctx, &partners.Tier{Kind: partners.Distributor, Key: "dist", Name: "Distributor", Rank: 1, Discount: 3000,
		PaymentTermsDays: 30}))
	plan := must(e.b.SavePlan(ctx, &saas.Plan{Key: "team", Name: "Team"}))
	team := must(e.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 20000, Collection: saas.CollectInvoice}))
	return e, team
}

func TestPartnerBills(t *testing.T) {
	e, team := partnerBillsEnv(t)
	ctx := context.Background()
	m := e.m
	r := e.activeReseller(t, "Wholesale", "buy@wholesale.test", partners.PartnerBills)
	r = must(m.UpdatePartner(ctx, r.ID, "staff", func(p *partners.Partner) error {
		p.Prices, p.GatewayID = map[string]int64{e.pro.ID: 12000}, "test"
		return nil
	}))
	if steps := must(m.Checklist(ctx, r.ID)); !strings.Contains(fmt.Sprint(steps), "Billing setup") || strings.Contains(fmt.Sprint(steps), "Payout") {
		t.Fatalf("partner-billed checklist %+v", steps)
	}
	c, _ := must2(m.CreateCustomer(ctx, r.ID, partners.NewCustomer{Name: "Beta Co", Email: "it@beta.test"}))
	s := must(m.Order(ctx, r.ID, c.TenantID, partners.OrderRequest{PriceID: e.pro.ID}))
	if s.BilledTo != r.ID || s.LatestInvoiceID != "" || s.Status != saas.Active {
		t.Fatalf("partner-billed subscription %+v", s)
	}
	// the reseller is charged its cost (list less 20%) ...
	charges, _ := must2(m.Charges(ctx, partners.ChargeQuery{BuyerID: r.ID}))
	if len(charges) != 1 || charges[0].Amount != 8000 || charges[0].SellerID != "" || charges[0].Kind != "period" {
		t.Fatalf("charges %+v", charges)
	}
	// ... and invoices its customer at its own price, payable through its gateway
	invs, _ := must2(m.CustomerInvoices(ctx, r.ID, 1, 10))
	if len(invs) != 1 || invs[0].Total != 12000 || invs[0].Customer.Name != "Beta Co" || !strings.HasPrefix(invs[0].Number, "WHOLES-") {
		t.Fatalf("customer invoices %+v", invs)
	}
	if e.count(partners.EventCustomerInvoiced) != 1 {
		t.Fatal("no invoiced event")
	}
	link := m.CustomerPayLink(r.ID, invs[0].ID)
	rec := httptest.NewRecorder()
	e.app.ServeHTTP(rec, httptest.NewRequest("GET", strings.TrimPrefix(link, "https://app.test"), nil))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("pay link %d %s", rec.Code, rec.Body.String())
	}
	pays, _ := must2(e.pay.Payments(payment.ForTenant(ctx, r.TenantID), payment.PaymentQuery{}))
	if len(pays) != 1 || pays[0].Metadata["partner_invoice"] != invs[0].ID {
		t.Fatalf("payments %+v", pays)
	}
	must(e.pay.HandleWebhook(ctx, "test", httptest.NewRequest("POST", "/", nil), payment.TestWebhookBody("s", pays[0].GatewayRef, "pay")))
	if inv := must(e.inv.Invoice(invoice.ForTenant(ctx, r.TenantID), invs[0].ID)); inv.Status != invoice.Paid {
		t.Fatalf("customer invoice %s", inv.Status)
	}
	bad := strings.Replace(link, "&s=", "&s=0", 1)
	rec = httptest.NewRecorder()
	e.app.ServeHTTP(rec, httptest.NewRequest("GET", strings.TrimPrefix(bad, "https://app.test"), nil))
	if rec.Code != http.StatusGone {
		t.Fatalf("tampered link %d", rec.Code)
	}

	// a change halfway: credit half the old cost, charge half the new one
	e.clock.add(15*24*time.Hour + 12*time.Hour) // Jan 25 24:00 of Jan 10 – Feb 10
	must(m.ChangeOrder(ctx, r.ID, s.ID, saas.ChangeRequest{PriceID: team.ID}))
	charges, _ = must2(m.Charges(ctx, partners.ChargeQuery{BuyerID: r.ID}))
	var sum int64
	for _, ch := range charges {
		sum += ch.Amount
	}
	if len(charges) != 3 || sum != 8000-4000+8000 {
		t.Fatalf("prorated charges %d = %d", len(charges), sum)
	}
	if invs, _ = must2(m.CustomerInvoices(ctx, r.ID, 1, 10)); len(invs) != 2 || invs[0].Total != 4000 {
		t.Fatalf("change invoice %+v", invs[0])
	}
	// the credit limit refuses an order past it
	r = must(m.UpdatePartner(ctx, r.ID, "staff", func(p *partners.Partner) error {
		p.CreditLimit = map[string]int64{"USD": 20000}
		return nil
	}))
	c2, _ := must2(m.CreateCustomer(ctx, r.ID, partners.NewCustomer{Name: "Gamma", Email: "ops@gamma.test"}))
	if _, err := m.Order(ctx, r.ID, c2.TenantID, partners.OrderRequest{PriceID: team.ID}); !errors.Is(err, partners.ErrCreditLimit) {
		t.Fatalf("over the limit: %v", err)
	}
	must(m.Order(ctx, r.ID, c2.TenantID, partners.OrderRequest{PriceID: e.pro.ID})) // 12000 + 8000 = 20000: fits

	// the month closes: one statement for January
	e.clock.add(8 * 24 * time.Hour) // Feb 3
	res := must(m.RunDue(ctx))
	sts, _ := must2(m.Statements(ctx, partners.StatementQuery{BuyerID: r.ID}))
	if res.Statements != 1 || len(sts) != 1 || sts[0].Total != 20000 || sts[0].Lines != 4 || sts[0].Month != "2026-01" {
		t.Fatalf("statements %+v %+v", res, sts)
	}
	st := sts[0]
	if !st.DueAt.Equal(st.IssuedAt.AddDate(0, 0, 15)) || m.StatementPayLink(st) == "" || e.count(partners.EventStatementIssued) != 1 {
		t.Fatalf("statement %+v", st)
	}
	if again := must(m.RunDue(ctx)); again.Statements != 0 {
		t.Fatal("statement issued twice")
	}
	if exp := must(m.Exposure(ctx, r.ID)); exp["USD"] != 20000 {
		t.Fatalf("exposure %+v", exp)
	}
	// unpaid past due + grace: suspended; customers at risk after their grace
	e.clock.add(23 * 24 * time.Hour)
	if res = must(m.RunDue(ctx)); res.Suspended != 1 {
		t.Fatalf("not suspended %+v", res)
	}
	if r = must(m.Partner(ctx, r.ID)); r.Status != partners.Suspended {
		t.Fatalf("status %s", r.Status)
	}
	if _, err := m.Order(ctx, r.ID, c2.TenantID, partners.OrderRequest{PriceID: e.pro.ID}); !errors.Is(err, partners.ErrStatus) {
		t.Fatalf("suspended reseller ordered: %v", err)
	}
	e.clock.add(15 * 24 * time.Hour)
	must(m.RunDue(ctx))
	must(m.RunDue(ctx))
	if e.count(partners.EventCustomersAtRisk) != 1 {
		t.Fatalf("at-risk events %d", e.count(partners.EventCustomersAtRisk))
	}
	// paying the statement lifts the suspension
	must(e.inv.RecordPayment(invoice.ForPlatform(ctx), st.InvoiceID, invoice.PaymentRecord{Ref: "wire-1", Amount: 20000}))
	if r = must(m.Partner(ctx, r.ID)); r.Status != partners.Active {
		t.Fatalf("after paying: %s (%s)", r.Status, r.StatusReason)
	}
	if st = must(m.StatementByID(ctx, st.ID)); st.Status != partners.StatementPaid {
		t.Fatalf("statement %s", st.Status)
	}
	// a customer moved to direct billing is invoiced by the platform from its next renewal
	if n := must(m.MoveToDirect(ctx, r.ID, c.TenantID, "staff")); n != 1 {
		t.Fatalf("moved %d", n)
	}
	s = must(e.b.Subscription(ctx, s.ID))
	if s.BilledTo != "" {
		t.Fatal("still billed to the reseller")
	}
	if _, err := m.AttributionFor(ctx, c.TenantID); !errors.Is(err, partners.ErrNotFound) {
		t.Fatalf("still attributed: %v", err)
	}
	e.clock.add(31 * 24 * time.Hour)
	must(e.b.RunDue(ctx))
	if s = must(e.b.Subscription(ctx, s.ID)); s.LatestInvoiceID == "" {
		t.Fatal("not invoiced directly")
	}
}

func TestDistributors(t *testing.T) {
	e, _ := partnerBillsEnv(t)
	ctx := context.Background()
	m := e.m
	open(t, m, partners.Distributor)
	must(m.PublishAgreement(ctx, partners.Agreement{Kind: partners.Distributor, Title: "Distribution", Body: "{{partner.name}}"}))
	d := must(m.Apply(ctx, partners.Application{Kind: partners.Distributor, Name: "Dist Co", Email: "ops@dist.test", Country: "DE",
		TaxID: "DE1"}))
	d = must(m.Approve(ctx, d.ID, partners.ApproveRequest{}))
	d = must(m.UpdatePartner(ctx, d.ID, "d", func(p *partners.Partner) error { p.Address = "Hauptstr. 1"; return nil }))
	must(m.Accept(ctx, d.ID, must(m.CurrentAgreements(ctx, d))[0].ID, partners.AcceptInfo{UserID: "d1"}))
	d = must(m.CompleteStep(ctx, d.ID, partners.StepBilling, true, "staff"))
	if d.Status != partners.Active {
		t.Fatalf("distributor %s", d.Status)
	}
	// the distributor prices pro for its resellers
	if _, err := m.SavePriceList(ctx, &partners.PriceList{Name: "Bad", OwnerID: "nope", Items: map[string]int64{e.pro.ID: 1}}); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("bad owner: %v", err)
	}
	must(m.SavePriceList(ctx, &partners.PriceList{Name: "Dist resellers", OwnerID: d.ID, Items: map[string]int64{e.pro.ID: 7500}}))
	// and the platform has a special price for the distributor
	must(m.SavePriceList(ctx, &partners.PriceList{Name: "Platform to Dist", PartnerID: d.ID, Items: map[string]int64{e.pro.ID: 6500}}))

	// it invites a reseller of its own
	inv, link := must2(m.InviteReseller(ctx, d.ID, "shop@reseller.test", "Shop"))
	if inv.ParentID != d.ID || !strings.Contains(link, inv.ID) {
		t.Fatalf("invite %+v", inv)
	}
	r := must(m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: "Shop", Email: "shop@reseller.test", Country: "DE",
		TaxID: "DE2", Address: "Weg 2", Invite: inv.ID}))
	if r.ParentID != d.ID || r.Mode() != partners.PartnerBills {
		t.Fatalf("reseller %+v", r)
	}
	r = must(m.Approve(ctx, r.ID, partners.ApproveRequest{}))
	if list, _, _ := m.Agreements(ctx, partners.AgreementQuery{Kind: partners.Reseller}); len(list) == 0 {
		must(m.PublishAgreement(ctx, partners.Agreement{Kind: partners.Reseller, Title: "Reseller", Body: "x"}))
	}
	must(m.Accept(ctx, r.ID, must(m.CurrentAgreements(ctx, r))[0].ID, partners.AcceptInfo{UserID: "r1"}))
	r = must(m.CompleteStep(ctx, r.ID, partners.StepBilling, true, "dist"))
	if resellers := must(m.Resellers(ctx, d.ID)); len(resellers) != 1 || resellers[0].ID != r.ID {
		t.Fatalf("resellers %+v", resellers)
	}
	c, _ := must2(m.CreateCustomer(ctx, r.ID, partners.NewCustomer{Name: "End User", Email: "it@enduser.test"}))
	must(m.Order(ctx, r.ID, c.TenantID, partners.OrderRequest{PriceID: e.pro.ID}))
	// the reseller pays the distributor 75.00; the distributor pays the platform 65.00
	rc, _ := must2(m.Charges(ctx, partners.ChargeQuery{BuyerID: r.ID}))
	dc, _ := must2(m.Charges(ctx, partners.ChargeQuery{BuyerID: d.ID}))
	if len(rc) != 1 || rc[0].SellerID != d.ID || rc[0].Amount != 7500 || len(dc) != 1 || dc[0].SellerID != "" || dc[0].Amount != 6500 {
		t.Fatalf("charges %+v %+v", rc, dc)
	}
	e.clock.add(25 * 24 * time.Hour)
	must(m.RunDue(ctx))
	rs, _ := must2(m.Statements(ctx, partners.StatementQuery{BuyerID: r.ID}))
	ds, _ := must2(m.Statements(ctx, partners.StatementQuery{BuyerID: d.ID}))
	if len(rs) != 1 || rs[0].SellerID != d.ID || rs[0].Total != 7500 || len(ds) != 1 || ds[0].Total != 6500 || !ds[0].DueAt.Equal(ds[0].IssuedAt.AddDate(0, 0, 30)) {
		t.Fatalf("statements %+v %+v", rs, ds)
	}
	// the distributor's statement to its reseller is the distributor's invoice
	dinv := must(e.inv.Invoice(invoice.ForTenant(ctx, d.TenantID), rs[0].InvoiceID))
	if dinv.Issuer == nil || dinv.Issuer.Name != "Dist Co" || dinv.Customer.Name != "Shop" {
		t.Fatalf("distributor invoice %+v", dinv.Issuer)
	}
	if m.StatementPayLink(rs[0]) != "" || m.StatementPayLink(ds[0]) == "" {
		t.Fatal("pay links: a distributor's statement is paid to the distributor")
	}
	// only distributors invite resellers
	if _, _, err := m.InviteReseller(ctx, r.ID, "x@y.test", ""); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("reseller invited a reseller: %v", err)
	}
}

func TestPartnerTaxCardAndPrepaid(t *testing.T) {
	e, team := partnerBillsEnv(t)
	ctx := context.Background()
	m := e.m
	_ = team

	// tax: the reseller's own VAT on its customer invoices, the platform's on statements
	r := e.activeReseller(t, "Prepaid Co", "pay@prepaid.test", partners.PartnerBills)
	r = must(m.UpdatePartner(ctx, r.ID, "staff", func(p *partners.Partner) error {
		p.Prices, p.Tax, p.Meta = map[string]int64{e.pro.ID: 12000}, &invoice.Tax{Name: "VAT", Rate: 2000}, map[string]string{"vat": "1"}
		return nil
	}))
	// prepaid: nothing ordered until the balance covers it
	r = must(m.SetPayBy(ctx, r.ID, partners.PayByPrepaid, "staff"))
	c1, _ := must2(m.CreateCustomer(ctx, r.ID, partners.NewCustomer{Name: "One", Email: "one@one.test"}))
	if _, err := m.Order(ctx, r.ID, c1.TenantID, partners.OrderRequest{PriceID: e.pro.ID}); !errors.Is(err, partners.ErrCreditLimit) ||
		!strings.Contains(err.Error(), "top up") {
		t.Fatalf("ordering without a balance: %v", err)
	}
	topup, link := must2(m.TopUp(ctx, r.ID, 10000, "usd"))
	if link == "" || len(must(m.OpenTopUps(ctx, r.ID))) != 1 {
		t.Fatalf("top-up %+v %q", topup, link)
	}
	must(e.inv.RecordPayment(invoice.ForPlatform(ctx), topup.ID, invoice.PaymentRecord{Ref: "card-1", Amount: 10000}))
	if bal := must(m.PrepaidBalance(ctx, r.ID, "USD")); bal != 10000 || e.count(partners.EventTopUp) != 1 {
		t.Fatalf("balance %d", bal)
	}
	s1 := must(m.Order(ctx, r.ID, c1.TenantID, partners.OrderRequest{PriceID: e.pro.ID})) // costs 80.00
	invs, _ := must2(m.CustomerInvoices(ctx, r.ID, 1, 10))
	if len(invs) != 1 || invs[0].Subtotal != 12000 || invs[0].TaxTotal != 2400 || invs[0].Total != 14400 {
		t.Fatalf("taxed customer invoice %+v", invs[0])
	}
	c2, _ := must2(m.CreateCustomer(ctx, r.ID, partners.NewCustomer{Name: "Two", Email: "two@two.test"}))
	if _, err := m.Order(ctx, r.ID, c2.TenantID, partners.OrderRequest{PriceID: e.pro.ID}); !errors.Is(err, partners.ErrCreditLimit) {
		t.Fatalf("20.00 available for an 80.00 order: %v", err)
	}
	if err := m.RecordTopUp(ctx, r.ID, 9000, "USD", "", "staff"); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("top-up without a reference: %v", err)
	}
	if err := m.RecordTopUp(ctx, r.ID, 9000, "USD", "wire-9", "staff"); err != nil {
		t.Fatal(err)
	}
	must(0, m.RecordTopUp(ctx, r.ID, 9000, "USD", "wire-9", "staff")) // the same transfer again: once
	if bal := must(m.PrepaidBalance(ctx, r.ID, "USD")); bal != 19000 {
		t.Fatalf("balance after a transfer %d", bal)
	}
	must(m.Order(ctx, r.ID, c2.TenantID, partners.OrderRequest{PriceID: e.pro.ID}))
	_ = s1
	// the month closes: the statement (160.00 + 20% VAT) is paid from the balance as far as it goes
	e.clock.add(25 * 24 * time.Hour)
	must(m.RunDue(ctx))
	st, _ := must2(m.Statements(ctx, partners.StatementQuery{BuyerID: r.ID}))
	stmt := must(e.inv.Invoice(invoice.ForPlatform(ctx), st[0].InvoiceID))
	if stmt.Total != 19200 || stmt.TaxTotal != 3200 || stmt.AmountPaid != 19000 || stmt.AmountDue != 200 {
		t.Fatalf("statement %d tax %d paid %d due %d", stmt.Total, stmt.TaxTotal, stmt.AmountPaid, stmt.AmountDue)
	}
	if bal := must(m.PrepaidBalance(ctx, r.ID, "USD")); bal != 0 {
		t.Fatalf("balance %d", bal)
	}
	// a top-up settles the rest
	if err := m.RecordTopUp(ctx, r.ID, 1000, "USD", "wire-10", "staff"); err != nil {
		t.Fatal(err)
	}
	if st0 := must(m.StatementByID(ctx, st[0].ID)); st0.Status != partners.StatementPaid {
		t.Fatalf("statement %s", st0.Status)
	}
	if bal := must(m.PrepaidBalance(ctx, r.ID, "USD")); bal != 800 {
		t.Fatalf("balance left %d", bal)
	}

	// card: saved through the card link, statements charged when issued
	r2 := e.activeReseller(t, "Card Co", "pay@card.test", partners.PartnerBills)
	if _, err := m.SetPayBy(ctx, r2.ID, partners.PayByCard, "staff"); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("card without a card: %v", err)
	}
	rec := httptest.NewRecorder()
	e.app.ServeHTTP(rec, httptest.NewRequest("GET", strings.TrimPrefix(m.CardLink(r2.ID), "https://app.test"), nil))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("card link %d %s", rec.Code, rec.Body.String())
	}
	pmID := strings.TrimSuffix(rec.Header().Get("Location")[strings.LastIndex(strings.TrimSuffix(rec.Header().Get("Location"), "/pay"), "/")+1:], "/pay")
	pm := must(e.pay.PaymentMethod(payment.ForPlatform(ctx), pmID))
	must(e.pay.HandleWebhook(ctx, "test", httptest.NewRequest("POST", "/", nil), payment.TestWebhookBody("s", pm.GatewayRef, "pay")))
	if r2 = must(m.Partner(ctx, r2.ID)); r2.Paying() != partners.PayByCard || r2.PaymentMethodID != pm.ID || e.count(partners.EventCardSaved) != 1 {
		t.Fatalf("card %+v", r2)
	}
	c3, _ := must2(m.CreateCustomer(ctx, r2.ID, partners.NewCustomer{Name: "Three", Email: "three@three.test"}))
	must(m.Order(ctx, r2.ID, c3.TenantID, partners.OrderRequest{PriceID: e.pro.ID}))
	// a price list makes its other order cost 10.13, which the test card declines
	cheap := must(e.b.CreatePrice(ctx, saas.Price{PlanID: e.pro.PlanID, Currency: "EUR", Amount: 2000, Collection: saas.CollectInvoice}))
	must(m.SavePriceList(ctx, &partners.PriceList{Name: "Card Co", PartnerID: r2.ID, Items: map[string]int64{cheap.ID: 1013}}))
	c4, _ := must2(m.CreateCustomer(ctx, r2.ID, partners.NewCustomer{Name: "Four", Email: "four@four.test"}))
	must(m.Order(ctx, r2.ID, c4.TenantID, partners.OrderRequest{PriceID: cheap.ID}))
	e.clock.add(31 * 24 * time.Hour)
	must(m.RunDue(ctx))
	sts, _ := must2(m.Statements(ctx, partners.StatementQuery{BuyerID: r2.ID}))
	byCur := map[string]*partners.Statement{}
	for _, x := range sts {
		byCur[x.Currency] = x
	}
	if usd := byCur["USD"]; usd == nil || usd.Status != partners.StatementPaid {
		t.Fatalf("card statement %+v", usd)
	}
	eur := byCur["EUR"]
	if eur == nil || eur.Status != partners.StatementOpen || eur.ChargeTries != 1 || eur.ChargeFailure == "" ||
		e.count(partners.EventStatementChargeFailed) != 1 {
		t.Fatalf("declined statement %+v", eur)
	}
	// retried once a day, up to 4 tries
	must(m.RunDue(ctx))
	if eur = must(m.StatementByID(ctx, eur.ID)); eur.ChargeTries != 1 {
		t.Fatalf("retried within the day: %d", eur.ChargeTries)
	}
	for range 5 {
		e.clock.add(24 * time.Hour)
		must(m.RunDue(ctx))
	}
	if eur = must(m.StatementByID(ctx, eur.ID)); eur.ChargeTries != 4 {
		t.Fatalf("tries %d", eur.ChargeTries)
	}
}

func TestTransfers(t *testing.T) {
	e, _ := partnerBillsEnv(t)
	ctx := context.Background()
	m := e.m
	a := e.activeReseller(t, "Alpha", "ops@alpha.test", partners.PartnerBills)
	b := e.activeReseller(t, "Beta", "ops@beta.test", partners.PartnerBills)
	c, _ := must2(m.CreateCustomer(ctx, a.ID, partners.NewCustomer{Name: "Cust One", Email: "boss@one.test"}))
	s := must(m.Order(ctx, a.ID, c.TenantID, partners.OrderRequest{PriceID: e.pro.ID}))

	// Beta asks to take the customer over; the customer declines
	tr := must(m.RequestTransfer(ctx, partners.TransferRequest{Email: "BOSS@one.test", ToPartnerID: b.ID, ByKind: partners.ByPartner, By: "beta-rep"}))
	if tr.Status != partners.TransferRequested || tr.FromPartnerID != a.ID || tr.TenantID != c.TenantID {
		t.Fatalf("request %+v", tr)
	}
	if _, err := m.RequestTransfer(ctx, partners.TransferRequest{TenantID: c.TenantID, ToPartnerID: b.ID, ByKind: partners.ByPartner}); !errors.Is(err, partners.ErrDuplicate) {
		t.Fatalf("second request: %v", err)
	}
	if _, err := m.RequestTransfer(ctx, partners.TransferRequest{TenantID: c.TenantID, ByKind: partners.ByCustomer, Immediate: true}); err == nil {
		t.Fatal("an immediate move without staff")
	}
	if _, err := m.AcceptTransfer(ctx, tr.ID, "someone-else", "x"); !errors.Is(err, partners.ErrNotFound) {
		t.Fatalf("another tenant accepted: %v", err)
	}
	must(m.DeclineTransfer(ctx, tr.ID, c.TenantID, "boss"))
	// again; Alpha disputes; staff let it go ahead; the customer accepts
	tr = must(m.RequestTransfer(ctx, partners.TransferRequest{TenantID: c.TenantID, ToPartnerID: b.ID, ByKind: partners.ByPartner, By: "beta-rep"}))
	if _, err := m.DisputeTransfer(ctx, tr.ID, b.ID, "no", "x"); !errors.Is(err, partners.ErrNotFound) {
		t.Fatalf("the new partner disputed: %v", err)
	}
	tr = must(m.DisputeTransfer(ctx, tr.ID, a.ID, "invoice 12 unpaid", "alpha-rep"))
	if tr.Status != partners.TransferDisputed || e.count(partners.EventTransferDisputed) != 1 {
		t.Fatalf("dispute %+v", tr)
	}
	tr = must(m.ResolveDispute(ctx, tr.ID, true, "paid since", "staff"))
	if tr.Status != partners.TransferRequested {
		t.Fatalf("after resolving %s", tr.Status)
	}
	tr = must(m.AcceptTransfer(ctx, tr.ID, c.TenantID, "boss"))
	if tr.Status != partners.TransferScheduled || !tr.EffectiveAt.Equal(s.CurrentPeriodEnd) {
		t.Fatalf("scheduled %+v", tr)
	}
	if r := must(m.RunDue(ctx)); r.Transfers != 0 {
		t.Fatal("moved before the renewal")
	}
	// the renewal moves it first, so Beta pays the new period
	e.clock.add(32 * 24 * time.Hour)
	must(e.b.RunDue(ctx))
	if tr = must(m.Transfer(ctx, tr.ID)); tr.Status != partners.TransferCompleted || e.count(partners.EventTransferCompleted) != 1 {
		t.Fatalf("not completed: %s", tr.Status)
	}
	if att := must(m.AttributionFor(ctx, c.TenantID)); att.PartnerID != b.ID || att.Source != partners.SourceTransfer {
		t.Fatalf("attribution %+v", att)
	}
	if s = must(e.b.Subscription(ctx, s.ID)); s.BilledTo != b.ID {
		t.Fatalf("billed to %s", s.BilledTo)
	}
	bc, _ := must2(m.Charges(ctx, partners.ChargeQuery{BuyerID: b.ID}))
	ac, _ := must2(m.Charges(ctx, partners.ChargeQuery{BuyerID: a.ID}))
	if len(bc) != 1 || bc[0].Kind != "period" || len(ac) != 1 {
		t.Fatalf("charges: alpha %d, beta %d", len(ac), len(bc))
	}

	// staff move another customer at once: Alpha credited, Beta charged the rest
	c2, _ := must2(m.CreateCustomer(ctx, a.ID, partners.NewCustomer{Name: "Cust Two", Email: "two@two.test"}))
	must(m.Order(ctx, a.ID, c2.TenantID, partners.OrderRequest{PriceID: e.pro.ID}))
	e.clock.add(15 * 24 * time.Hour)
	tr2 := must(m.RequestTransfer(ctx, partners.TransferRequest{TenantID: c2.TenantID, ToPartnerID: b.ID, ByKind: partners.ByStaff, By: "staff", Immediate: true}))
	if tr2.Status != partners.TransferCompleted {
		t.Fatalf("immediate %+v", tr2)
	}
	var credit, charge int64
	for _, ch := range must2first(m.Charges(ctx, partners.ChargeQuery{BuyerID: a.ID})) {
		if ch.Kind == "proration" {
			credit += ch.Amount
		}
	}
	for _, ch := range must2first(m.Charges(ctx, partners.ChargeQuery{BuyerID: b.ID})) {
		if ch.Kind == "proration" {
			charge += ch.Amount
		}
	}
	if credit >= 0 || charge != -credit {
		t.Fatalf("split: alpha %d, beta %d", credit, charge)
	}

	// the customer goes direct: from the next renewal the platform invoices it
	tr3 := must(m.RequestTransfer(ctx, partners.TransferRequest{TenantID: c.TenantID, ByKind: partners.ByCustomer, By: "boss"}))
	if tr3.Status != partners.TransferScheduled || tr3.ToPartnerID != "" {
		t.Fatalf("go direct %+v", tr3)
	}
	e.clock.add(20 * 24 * time.Hour)
	must(e.b.RunDue(ctx))
	if s = must(e.b.Subscription(ctx, s.ID)); s.BilledTo != "" || s.LatestInvoiceID == "" {
		t.Fatalf("direct: billed to %q, invoice %q", s.BilledTo, s.LatestInvoiceID)
	}
	if _, err := m.AttributionFor(ctx, c.TenantID); !errors.Is(err, partners.ErrNotFound) {
		t.Fatalf("still attributed: %v", err)
	}
	// a partner leaving: all its customers move
	if n := must(m.TransferAll(ctx, b.ID, a.ID, true, "staff")); n != 1 {
		t.Fatalf("moved %d", n)
	}
	if att := must(m.AttributionFor(ctx, c2.TenantID)); att.PartnerID != a.ID {
		t.Fatalf("after moving all: %s", att.PartnerID)
	}
}

func must2first[A, B any](a A, b B, err error) A {
	tt.Helper()
	if err != nil {
		tt.Fatal(err)
	}
	return a
}

func TestAccessGrants(t *testing.T) {
	e, _ := partnerBillsEnv(t)
	ctx := context.Background()
	m := e.m
	r := e.activeReseller(t, "Alpha", "ops@alpha.test", partners.PartnerBills)
	other := e.activeReseller(t, "Beta", "ops@beta.test", partners.PartnerBills)
	c, _ := must2(m.CreateCustomer(ctx, r.ID, partners.NewCustomer{Name: "Cust One", Email: "boss@one.test"}))
	tenant := c.TenantID
	if _, err := m.RequestAccess(ctx, r.ID, tenant, "root", 30, "", "rep"); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("unknown role: %v", err)
	}
	if _, err := m.RequestAccess(ctx, r.ID, tenant, "support", 400, "", "rep"); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("too long: %v", err)
	}
	if _, err := m.RequestAccess(ctx, other.ID, tenant, "support", 30, "", "rep"); !errors.Is(err, partners.ErrNotFound) {
		t.Fatalf("not its customer: %v", err)
	}
	g := must(m.RequestAccess(ctx, r.ID, tenant, "support", 30, "set up users", "rep"))
	if _, err := m.RequestAccess(ctx, r.ID, tenant, "support", 30, "", "rep"); !errors.Is(err, partners.ErrDuplicate) {
		t.Fatalf("duplicate: %v", err)
	}
	user := partners.Delegate{ID: "u7", Name: "Pat Lee", Email: "pat@alpha.test"}
	if _, err := m.DelegationToken(ctx, g.ID, user); !errors.Is(err, partners.ErrStatus) {
		t.Fatalf("token before approval: %v", err)
	}
	if _, err := m.ApproveAccess(ctx, g.ID, "other", "boss"); !errors.Is(err, partners.ErrNotFound) {
		t.Fatalf("another tenant approved: %v", err)
	}
	g = must(m.ApproveAccess(ctx, g.ID, tenant, "boss"))
	if g.Status != partners.AccessActive || !g.ExpiresAt.Equal(e.clock.now().AddDate(0, 0, 30)) {
		t.Fatalf("grant %+v", g)
	}
	tok := must(m.DelegationToken(ctx, g.ID, user))
	d := must(m.VerifyDelegation(ctx, tok))
	if d.Role != "support" || d.TenantID != tenant || d.PartnerName != "Alpha" || d.Delegate.Name != "Pat Lee" || d.TenantName != "Cust One" ||
		!d.ExpiresAt.Equal(e.clock.now().Add(12*time.Hour).Truncate(time.Second)) {
		t.Fatalf("delegation %+v", d)
	}
	// change the signature's last character (to a different one: setting
	// it to a fixed character left the token as it was 1 run in 64)
	last := "0"
	if strings.HasSuffix(tok, last) {
		last = "1"
	}
	if _, err := m.VerifyDelegation(ctx, tok[:len(tok)-1]+last); err == nil {
		t.Fatal("tampered token")
	}
	// a suspended partner can't act; reactivated, it can
	must(m.Suspend(ctx, r.ID, "audit", "staff"))
	if _, err := m.VerifyDelegation(ctx, tok); err == nil {
		t.Fatal("suspended partner acted")
	}
	must(m.Reactivate(ctx, r.ID, "staff"))
	must(m.VerifyDelegation(ctx, tok))
	// tokens expire after 12 hours
	e.clock.add(13 * time.Hour)
	if _, err := m.VerifyDelegation(ctx, tok); err == nil {
		t.Fatal("old token")
	}
	tok = must(m.DelegationToken(ctx, g.ID, user))
	// the customer revokes
	must(m.RevokeAccess(ctx, g.ID, tenant, "", "boss", "done"))
	if _, err := m.VerifyDelegation(ctx, tok); err == nil {
		t.Fatal("revoked access works")
	}
	// a change of partner ends access
	g2 := must(m.RequestAccess(ctx, r.ID, tenant, "billing", 10, "", "rep"))
	must(m.ApproveAccess(ctx, g2.ID, tenant, "boss"))
	tok = must(m.DelegationToken(ctx, g2.ID, user))
	must(m.RequestTransfer(ctx, partners.TransferRequest{TenantID: tenant, ToPartnerID: other.ID, ByKind: partners.ByStaff, Immediate: true}))
	if g2 = must(m.Access(ctx, g2.ID)); g2.Status != partners.AccessRevoked {
		t.Fatalf("after the transfer: %s", g2.Status)
	}
	if _, err := m.VerifyDelegation(ctx, tok); err == nil {
		t.Fatal("old partner acted after the transfer")
	}
	// grants expire
	g3 := must(m.RequestAccess(ctx, other.ID, tenant, "support", 1, "", "rep"))
	must(m.ApproveAccess(ctx, g3.ID, tenant, "boss"))
	e.clock.add(25 * time.Hour)
	if res := must(m.RunDue(ctx)); res.AccessExpired != 1 {
		t.Fatalf("expired %d", res.AccessExpired)
	}
}

func TestAutomatedPayouts(t *testing.T) {
	e := newEnv(t, partners.Config{Agents: true})
	ctx := context.Background()
	m := e.m
	must(m.SaveProgram(ctx, &partners.Program{Name: "P", Default: true, HoldDays: 30,
		Rules: []partners.Rule{{Type: partners.Percent, Rate: 2000}}}))
	earn := func(name, tenant string) *partners.Partner {
		a := e.activeAgent(t, name, "rep@"+strings.ToLower(name)+".test")
		code := must(m.Codes(ctx, a.ID))[0]
		c := e.customer(t, tenant)
		must(m.Attribute(ctx, partners.AttributeRequest{TenantID: tenant, Code: code.ID}))
		s := must(e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: e.pro.ID}))
		e.payNext(t, s.ID) // 20.00 commission
		return a
	}
	noAccount, viaGateway, failing := earn("Alpha", "t1"), earn("Beta", "t2"), earn("Gamma", "t3")
	e.clock.add(31 * 24 * time.Hour)
	must(m.RunDue(ctx))
	// Gamma's balance becomes 1.13: the test gateway fails payouts ending in .13
	com := e.comms(partners.CommissionQuery{PartnerID: failing.ID})[0]
	must(m.Clawback(ctx, com.ID, 1887, "adjustment", "staff"))

	// payout accounts on the test gateway (open active)
	if gws := must(m.PayoutGateways(ctx)); len(gws) != 2 {
		t.Fatalf("payout gateways %d", len(gws))
	}
	if fields := must(m.PayoutFields(ctx, "bank")); len(fields) == 0 || fields[0].Name != "account_holder" {
		t.Fatalf("bank fields %+v", fields)
	}
	for _, p := range []*partners.Partner{viaGateway, failing} {
		a := must(m.SetUpPayoutAccount(ctx, p.ID, "test", "USD", nil, "rep"))
		if a.Status != payment.AccountActive {
			t.Fatalf("account %s", a.Status)
		}
	}
	// a draft batch of the partners with active accounts; Alpha is skipped
	res, skipped := must2(m.CreatePayoutBatches(ctx, "January", "staff"))
	if len(res) != 1 || len(res[0].Payouts) != 2 || len(skipped) != 1 || skipped[0].Partner.ID != noAccount.ID {
		t.Fatalf("batches %+v skipped %+v", res, skipped)
	}
	if b := e.balance(t, viaGateway.ID); b.Payable != 0 || b.InTransit != 2000 {
		t.Fatalf("reserved %+v", b)
	}
	if again, _ := must2(m.CreatePayoutBatches(ctx, "again", "staff")); len(again) != 0 {
		t.Fatalf("paid twice: %+v", again)
	}
	if _, err := m.SendPayoutBatch(ctx, res[0].Batch.ID, ""); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("send without approver: %v", err)
	}
	must(m.SendPayoutBatch(ctx, res[0].Batch.ID, "cfo"))
	// Gamma's payout failed at once: back in its balance
	if b := e.balance(t, failing.ID); b.Payable != 113 || b.InTransit != 0 {
		t.Fatalf("failed payout %+v", b)
	}
	// Beta's is paid when the gateway says so
	bp := must(m.BatchPayouts(ctx, res[0].Batch.ID))
	var beta *partners.Payout
	for _, p := range bp {
		if p.PartnerID == viaGateway.ID {
			beta = p
		}
	}
	po := must(e.pay.Payout(payment.ForPlatform(ctx), beta.PaymentPayoutID))
	must(e.pay.HandleWebhook(ctx, "test", httptest.NewRequest("POST", "/", nil), payment.TestWebhookBody("s", po.GatewayRef, "paid")))
	beta = must(m.Payout(ctx, beta.ID))
	if beta.Status != "paid" || !beta.Done() || beta.PaidAt.IsZero() {
		t.Fatalf("paid %+v", beta)
	}
	if b := e.balance(t, viaGateway.ID); b.Payable != 0 || b.InTransit != 0 {
		t.Fatalf("after paying %+v", b)
	}
	st := must(m.Statement(ctx, viaGateway.ID, "USD", time.Time{}, e.clock.now().Add(time.Hour)))
	if st.Closing != 0 || !strings.Contains(fmt.Sprint(st.Lines), "Payout") {
		t.Fatalf("statement %+v", st)
	}
	// a returned payout (a bounced transfer) is owed again
	must(e.pay.HandleWebhook(ctx, "test", httptest.NewRequest("POST", "/", nil), payment.TestWebhookBody("s", po.GatewayRef, "returned")))
	if b := e.balance(t, viaGateway.ID); b.Payable != 2000 || b.InTransit != 0 {
		t.Fatalf("returned %+v", b)
	}
	// manual transfers: Alpha gives bank details; a canceled batch gives the money back
	must(m.SetUpPayoutAccount(ctx, noAccount.ID, "bank", "USD", map[string]string{"account_holder": "Alpha Ltd", "iban": "GB00TEST"}, "rep"))
	res, _ = must2(m.CreatePayoutBatches(ctx, "February", "staff"))
	var bank string
	for _, r := range res {
		if r.Batch.GatewayID == "bank" {
			bank = r.Batch.ID
		}
	}
	if len(res) != 2 || bank == "" {
		t.Fatalf("batches %+v", res)
	}
	if b := e.balance(t, noAccount.ID); b.InTransit != 2000 {
		t.Fatalf("reserved %+v", b)
	}
	must(m.CancelPayoutBatch(ctx, bank, "staff"))
	if b := e.balance(t, noAccount.ID); b.Payable != 2000 || b.InTransit != 0 {
		t.Fatalf("canceled %+v", b)
	}
	if e.count(partners.EventPayoutUpdated) == 0 {
		t.Fatal("no payout events")
	}
}

func TestWhiteLabel(t *testing.T) {
	e, _ := partnerBillsEnv(t)
	ctx := context.Background()
	m := e.m
	gold := must(m.SaveTier(ctx, &partners.Tier{Kind: partners.Reseller, Key: "gold", Name: "Gold", Rank: 5, Discount: 3000, WhiteLabel: true}))
	r := e.activeReseller(t, "Resell", "ops@resell.test", partners.PartnerBills)
	c, _ := must2(m.CreateCustomer(ctx, r.ID, partners.NewCustomer{Name: "Cust", Email: "cust@cust.test"}))

	// validation
	for _, bad := range []partners.Brand{{Name: "R", PrimaryColor: "red"}, {Name: "R", LogoURL: "javascript:alert(1)"},
		{Name: "R", EmailFromAddress: "nope"}, {Name: "R", Domain: "not a domain"}, {Name: "R", FontFamily: "x</style>"}} {
		if _, err := m.SaveBrand(ctx, r.ID, bad, "rep"); !errors.Is(err, partners.ErrInvalid) {
			t.Fatalf("%+v accepted: %v", bad, err)
		}
	}
	r = must(m.SaveBrand(ctx, r.ID, partners.Brand{Name: "Resell Cloud", LogoURL: "https://cdn.resell.test/logo.png", PrimaryColor: "#E11D48",
		EmailFromName: "Resell Support", EmailFromAddress: "support@resell.test", InvoiceFooter: "Resell Ltd, VAT GB1",
		Domain: "Portal.Resell.test."}, "rep"))
	if r.Brand.Domain != "portal.resell.test" || r.Brand.DomainToken == "" || !r.Brand.DomainVerifiedAt.IsZero() {
		t.Fatalf("brand %+v", r.Brand)
	}
	// not in its tier yet
	if ok, why := m.WhiteLabelAllowed(ctx, r); ok || !strings.Contains(why, "tier") {
		t.Fatalf("allowed without the tier: %s", why)
	}
	if _, b := m.BrandForTenant(ctx, c.TenantID); b != nil {
		t.Fatal("brand without the tier")
	}
	must(m.PinTier(ctx, r.ID, gold.ID, "launch", time.Time{}, "staff"))
	p, b := m.BrandForTenant(ctx, c.TenantID)
	if b == nil || p.ID != r.ID || b.Name != "Resell Cloud" {
		t.Fatalf("customer brand %+v", b)
	}
	if name, addr, ok := m.EmailSender(ctx, c.TenantID); !ok || name != "Resell Support" || addr != "support@resell.test" {
		t.Fatalf("sender %q %q", name, addr)
	}
	if _, b := m.BrandForPartnerTenant(ctx, r.TenantID); b == nil {
		t.Fatal("no brand in its own panel")
	}
	// its invoices to customers carry the brand
	must(m.Order(ctx, r.ID, c.TenantID, partners.OrderRequest{PriceID: e.pro.ID}))
	invs, _ := must2(m.CustomerInvoices(ctx, r.ID, 1, 10))
	if len(invs) != 1 || invs[0].Issuer == nil || invs[0].Issuer.LogoURL != "https://cdn.resell.test/logo.png" ||
		invs[0].Issuer.Footer != "Resell Ltd, VAT GB1" || invs[0].Issuer.Name != "Resell Cloud" {
		t.Fatalf("invoice issuer %+v", invs[0].Issuer)
	}
	// the custom domain works once the TXT record proves it
	if _, b := m.BrandForHost(ctx, "portal.resell.test:443"); b != nil {
		t.Fatal("unverified domain used")
	}
	if _, err := m.VerifyDomain(ctx, r.ID); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("no record: %v", err)
	}
	setTXT(partners.DomainRecord("portal.resell.test"), "something else")
	if _, err := m.VerifyDomain(ctx, r.ID); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("wrong record: %v", err)
	}
	setTXT(partners.DomainRecord("portal.resell.test"), "v=spf1", r.Brand.DomainToken)
	r = must(m.VerifyDomain(ctx, r.ID))
	if p, b := m.BrandForHost(ctx, "Portal.Resell.test:443"); b == nil || p.ID != r.ID {
		t.Fatal("verified domain not used")
	}
	// another partner can't take the domain
	r2 := e.activeReseller(t, "Copycat", "ops@copycat.test", partners.PartnerBills)
	r2 = must(m.SaveBrand(ctx, r2.ID, partners.Brand{Name: "Copycat", Domain: "portal.resell.test"}, "rep"))
	setTXT(partners.DomainRecord("portal.resell.test"), r.Brand.DomainToken, r2.Brand.DomainToken)
	if _, err := m.VerifyDomain(ctx, r2.ID); !errors.Is(err, partners.ErrDuplicate) {
		t.Fatalf("domain taken twice: %v", err)
	}
	// staff block a brand; allowing it brings it back
	must(m.BlockBrand(ctx, r.ID, true, "trademark complaint", "staff"))
	if _, b := m.BrandForHost(ctx, "portal.resell.test"); b != nil {
		t.Fatal("blocked brand on its domain")
	}
	if _, b := m.BrandForTenant(ctx, c.TenantID); b != nil {
		t.Fatal("blocked brand for customers")
	}
	if inv := must(e.inv.Issuer(invoice.ForTenant(ctx, r.TenantID), r.IssuerID)); inv.LogoURL != "" || inv.Name != "Resell" {
		t.Fatalf("blocked brand on invoices %+v", inv)
	}
	if _, err := m.SaveBrand(ctx, r.ID, partners.Brand{Name: "Sneaky"}, "rep"); err != nil {
		t.Fatal(err)
	}
	if r = must(m.Partner(ctx, r.ID)); !r.Brand.Blocked {
		t.Fatal("the partner lifted the block")
	}
	must(m.BlockBrand(ctx, r.ID, false, "", "staff"))
	if _, b := m.BrandForTenant(ctx, c.TenantID); b == nil || b.Name != "Sneaky" {
		t.Fatal("brand not back")
	}
	// a suspended partner loses its brand
	must(m.Suspend(ctx, r.ID, "audit", "staff"))
	if _, b := m.BrandForTenant(ctx, c.TenantID); b != nil {
		t.Fatal("suspended partner's brand")
	}

	// for everyone: a distributor's resellers without a brand show the distributor's
	must(m.UpdateSettings(ctx, func(s *partners.Settings) error { s.WhiteLabelForAll = true; return nil }))
	open(t, m, partners.Distributor)
	must(m.PublishAgreement(ctx, partners.Agreement{Kind: partners.Distributor, Title: "D", Body: "x"}))
	d := must(m.Apply(ctx, partners.Application{Kind: partners.Distributor, Name: "Dist", Email: "ops@dist.test", Country: "DE", TaxID: "D", Address: "x"}))
	d = must(m.Approve(ctx, d.ID, partners.ApproveRequest{}))
	must(m.Accept(ctx, d.ID, must(m.CurrentAgreements(ctx, d))[0].ID, partners.AcceptInfo{UserID: "d1"}))
	d = must(m.CompleteStep(ctx, d.ID, partners.StepBilling, true, "staff"))
	must(m.SaveBrand(ctx, d.ID, partners.Brand{Name: "Dist Cloud"}, "d"))
	inv, _ := must2(m.InviteReseller(ctx, d.ID, "shop@shop.test", "Shop"))
	_ = inv
	if _, b := m.BrandForPartnerTenant(ctx, d.TenantID); b == nil || b.Name != "Dist Cloud" {
		t.Fatal("distributor brand")
	}
	shop := must(m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: "Shop", Email: "shop@shop.test", Invite: inv.ID}))
	shop = must(m.Approve(ctx, shop.ID, partners.ApproveRequest{}))
	if _, b := m.BrandForPartnerTenant(ctx, shop.TenantID); b == nil || b.Name != "Dist Cloud" {
		t.Fatal("the reseller doesn't inherit its distributor's brand")
	}
}

func TestBrandUploadsAndDomains(t *testing.T) {
	e, _ := partnerBillsEnv(t)
	ctx := context.Background()
	m := e.m
	must(m.UpdateSettings(ctx, func(s *partners.Settings) error { s.WhiteLabelForAll = true; return nil }))
	r := e.activeReseller(t, "Uploads", "ops@uploads.test", partners.PartnerBills)
	c, _ := must2(m.CreateCustomer(ctx, r.ID, partners.NewCustomer{Name: "Cust", Email: "boss@up.test"}))

	// an uploaded logo (a path on the brand disk) becomes its URL; an address wins
	if _, err := m.SaveBrand(ctx, r.ID, partners.Brand{Name: "Up", LogoPath: "../../etc/passwd"}, "rep"); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("bad path: %v", err)
	}
	must(m.SaveBrand(ctx, r.ID, partners.Brand{Name: "Up", LogoPath: "partner-brands/logo.png", FaviconPath: "partner-brands/fav.ico",
		FaviconURL: "https://cdn.up.test/fav.ico"}, "rep"))
	_, b := m.BrandForTenant(ctx, c.TenantID)
	if b == nil || !strings.HasSuffix(b.LogoURL, "/partner-brands/logo.png") || strings.HasPrefix(b.LogoURL, "http") ||
		b.FaviconURL != "https://cdn.up.test/fav.ico" {
		t.Fatalf("resolved %+v", b)
	}
	must(m.Order(ctx, r.ID, c.TenantID, partners.OrderRequest{PriceID: e.pro.ID}))
	invs, _ := must2(m.CustomerInvoices(ctx, r.ID, 1, 10))
	if logo := invs[0].Issuer.LogoURL; !strings.HasPrefix(logo, "https://app.test/") || !strings.HasSuffix(logo, "/partner-brands/logo.png") {
		t.Fatalf("invoice logo %q", logo)
	}

	// a verified domain is served by the hosting
	if m.DomainTarget() != "app.test" {
		t.Fatalf("target %q", m.DomainTarget())
	}
	r = must(m.SaveBrand(ctx, r.ID, partners.Brand{Name: "Up", Domain: "portal.up.test"}, "rep"))
	if hosting.has("portal.up.test") {
		t.Fatal("served before verification")
	}
	setTXT(partners.DomainRecord("portal.up.test"), r.Brand.DomainToken)
	r = must(m.VerifyDomain(ctx, r.ID))
	if !hosting.has("portal.up.test") || r.Brand.DomainServedAt.IsZero() || r.Brand.DomainError != "" {
		t.Fatalf("not served: %+v", r.Brand)
	}
	// a new domain: the old one stops being served; a hosting failure is retried
	hosting.failWith(errors.New("goplesk: 503"))
	r = must(m.SaveBrand(ctx, r.ID, partners.Brand{Name: "Up", Domain: "app.up.test"}, "rep"))
	if hosting.has("portal.up.test") || !r.Brand.DomainServedAt.IsZero() {
		t.Fatal("old domain still served")
	}
	setTXT(partners.DomainRecord("app.up.test"), r.Brand.DomainToken)
	r = must(m.VerifyDomain(ctx, r.ID))
	if r.Brand.DomainError == "" || hosting.has("app.up.test") {
		t.Fatalf("failure not recorded: %+v", r.Brand)
	}
	// it still shows on the domain (the app answers if it is reached)
	if _, b := m.BrandForHost(ctx, "app.up.test"); b == nil {
		t.Fatal("verified domain not branded")
	}
	hosting.failWith(nil)
	must(m.RunDue(ctx))
	if hosting.has("app.up.test") {
		t.Fatal("retried within the hour")
	}
	e.clock.add(61 * time.Minute)
	must(m.RunDue(ctx))
	if r = must(m.Partner(ctx, r.ID)); !hosting.has("app.up.test") || r.Brand.DomainError != "" || r.Brand.DomainServedAt.IsZero() {
		t.Fatalf("not retried: %+v", r.Brand)
	}
	// terminating the partner stops serving its domain
	must(m.Terminate(ctx, r.ID, "left", "staff"))
	if hosting.has("app.up.test") {
		t.Fatal("terminated partner's domain still served")
	}
}

func TestGopleskDomains(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gpd_tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		calls = append(calls, r.Method+" "+r.URL.Path+" "+string(body))
		switch {
		case r.Method == "POST":
			w.WriteHeader(http.StatusCreated)
		case strings.HasSuffix(r.URL.Path, "/gone.test"):
			http.Error(w, "not one of the app's domains", http.StatusNotFound)
		case strings.HasSuffix(r.URL.Path, "/taken.test"):
			http.Error(w, "domain is already routed to another app", http.StatusConflict)
		}
	}))
	defer srv.Close()
	g := partners.GopleskDomains{BaseURL: srv.URL + "/", App: "saas", Token: "gpd_tok"}
	ctx := context.Background()
	if err := g.AddDomain(ctx, "portal.p.test"); err != nil {
		t.Fatal(err)
	}
	if err := g.RemoveDomain(ctx, "portal.p.test"); err != nil {
		t.Fatal(err)
	}
	if err := g.RemoveDomain(ctx, "gone.test"); err != nil {
		t.Fatalf("removing a missing domain: %v", err)
	}
	if err := g.RemoveDomain(ctx, "taken.test"); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("errors pass through: %v", err)
	}
	if len(calls) < 2 || calls[0] != `POST /api/v1/apps/saas/domains {"domain":"portal.p.test"}` || calls[1] != "DELETE /api/v1/apps/saas/domains/portal.p.test " {
		t.Fatalf("calls %q", calls)
	}
	bad := partners.GopleskDomains{BaseURL: srv.URL, App: "saas", Token: "wrong"}
	if err := bad.AddDomain(ctx, "x.test"); err == nil {
		t.Fatal("unauthorized accepted")
	}
	if err := (partners.GopleskDomains{}).AddDomain(ctx, "x.test"); err == nil {
		t.Fatal("unconfigured accepted")
	}
}

func TestNewCustomerAccess(t *testing.T) {
	if _, err := partners.New(partners.Options{Store: partners.NewMemoryStore(), AccessRoles: map[string]string{"support": "Support"},
		NewCustomerAccess: &partners.NewCustomerAccess{Role: "root", Days: 14}}); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("a role that can't be delegated: %v", err)
	}
	e, _ := partnerBillsEnv(t, func(o *partners.Options) {
		o.NewCustomerAccess = &partners.NewCustomerAccess{Role: "support", Days: 14}
	})
	ctx := context.Background()
	r := e.activeReseller(t, "Alpha", "ops@alpha.test", partners.PartnerBills)
	other := e.activeReseller(t, "Beta", "ops@beta.test", partners.PartnerBills)
	c, _ := must2(e.m.CreateCustomer(ctx, r.ID, partners.NewCustomer{Name: "Cust One", Email: "boss@one.test"}))
	gs, _, err := e.m.AccessGrants(ctx, partners.AccessQuery{TenantID: c.TenantID})
	if err != nil || len(gs) != 1 || gs[0].PartnerID != r.ID || gs[0].Role != "support" || !gs[0].Live(e.clock.now()) ||
		!gs[0].ExpiresAt.Equal(e.clock.now().AddDate(0, 0, 14)) {
		t.Fatalf("access %+v %v", gs, err)
	}
	u := partners.Delegate{ID: "u7", Name: "Pat"}
	if ds := must(e.m.Delegations(ctx, r.ID, u)); len(ds) != 1 || ds[0].TenantID != c.TenantID {
		t.Fatalf("delegations %+v", ds)
	}
	if ds := must(e.m.Delegations(ctx, other.ID, u)); len(ds) != 0 {
		t.Fatalf("another reseller's %+v", ds)
	}
	// the customer ends it
	must(e.m.RevokeAccess(ctx, gs[0].ID, c.TenantID, "", "boss", ""))
	if ds := must(e.m.Delegations(ctx, r.ID, u)); len(ds) != 0 {
		t.Fatalf("after the customer ended it %+v", ds)
	}
}
