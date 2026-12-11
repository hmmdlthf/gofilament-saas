package treebill_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/gofilament-saas/treebill"
	"github.com/golaravel/golaravel/pkg/invoice"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) set(t time.Time)     { c.mu.Lock(); c.t = t; c.mu.Unlock() }
func (c *clock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

// fakeTree is a map of child -> parent.
type fakeTree map[string]string

func (f fakeTree) Parent(_ context.Context, t string) (string, bool, error) {
	p, ok := f[t]
	return p, ok, nil
}

func (f fakeTree) Ancestors(_ context.Context, t string) ([]string, error) {
	var out []string
	for p, ok := f[t]; ok; p, ok = f[p] {
		out = append(out, p)
	}
	return out, nil
}

func (f fakeTree) Party(_ context.Context, t string) (treebill.Party, error) {
	return treebill.Party{Name: "Tenant " + t}, nil
}

type env struct {
	b     *treebill.Billing
	inv   *invoice.Manager
	clock *clock
}

// newEnv builds a Billing over a memory store with the tree 1 > 2 > 3.
func newEnv(t *testing.T) *env {
	t.Helper()
	clk := &clock{t: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)} // 12:00 in Riyadh
	inv := invoice.New(invoice.Options{Now: clk.now})
	b, err := treebill.New(treebill.Options{
		Store:    partners.NewMemoryStore(),
		Invoices: inv,
		Tree:     fakeTree{"2": "1", "3": "2"},
		Now:      clk.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &env{b: b, inv: inv, clock: clk}
}

func validProfile(tenant string) treebill.Profile {
	return treebill.Profile{TenantID: tenant, Name: "Issuer " + tenant, Address: "1 Main St", Country: "SA",
		Currency: "SAR", VATNumber: "300000000000003", VATRate: 1500, TimeZone: "Asia/Riyadh",
		Bank:  treebill.BankAccount{Bank: "Al Rajhi", AccountName: "Issuer Co", IBAN: "SA0380000000608010167519", SWIFT: "RJHISARI"},
		Rules: treebill.Rules{WarnDays: 1, BlockDays: 14, SuspendDays: 30}}
}

func (e *env) profile(t *testing.T, tenant string) {
	t.Helper()
	if _, err := e.b.SaveProfile(context.Background(), validProfile(tenant)); err != nil {
		t.Fatal(err)
	}
}

func TestNewRequiresStoreInvoicesTree(t *testing.T) {
	if _, err := treebill.New(treebill.Options{}); err == nil {
		t.Fatal("empty options accepted")
	}
}

func TestSaveProfileValidates(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	for name, mut := range map[string]func(*treebill.Profile){
		"lower-case currency": func(p *treebill.Profile) { p.Currency = "sar" },
		"vat over 100%":       func(p *treebill.Profile) { p.VATRate = 10001 },
		"negative vat":        func(p *treebill.Profile) { p.VATRate = -1 },
		"unknown zone":        func(p *treebill.Profile) { p.TimeZone = "Mars/Base" },
		"warn after block":    func(p *treebill.Profile) { p.Rules = treebill.Rules{WarnDays: 20, BlockDays: 10} },
		"no tenant":           func(p *treebill.Profile) { p.TenantID = "" },
		"negative terms":      func(p *treebill.Profile) { p.PaymentTermsDays = -1 },
	} {
		p := validProfile("1")
		mut(&p)
		if _, err := e.b.SaveProfile(ctx, p); !errors.Is(err, treebill.ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	p, err := e.b.SaveProfile(ctx, treebill.Profile{TenantID: "1", Currency: "SAR", VATRate: 1500, TimeZone: "Asia/Riyadh",
		Rules: treebill.Rules{WarnDays: 1, BlockDays: 14, SuspendDays: 30}})
	if err != nil {
		t.Fatal(err)
	}
	if p.PaymentTermsDays != 14 {
		t.Errorf("PaymentTermsDays = %d, want default 14", p.PaymentTermsDays)
	}
	got, err := e.b.Profile(ctx, "1")
	if err != nil || got.Currency != "SAR" || got.Version != p.Version {
		t.Errorf("Profile = %+v, %v", got, err)
	}
	if _, err := e.b.Profile(ctx, "nope"); !errors.Is(err, treebill.ErrNoProfile) {
		t.Errorf("missing profile: %v", err)
	}
}

func TestSaveProfileSavesInvoiceIssuer(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := validProfile("1")
	if _, err := e.b.SaveProfile(ctx, p); err != nil {
		t.Fatal(err)
	}
	iss, err := e.inv.Issuer(ctx, "iss_tree_1")
	if err != nil {
		t.Fatal(err)
	}
	if iss.Name != p.Name || iss.Address != p.Address || iss.TaxID != p.VATNumber || iss.Country != p.Country {
		t.Errorf("issuer party = %+v", iss.Party)
	}
	if !strings.Contains(iss.Footer, p.Bank.IBAN) || !strings.Contains(iss.Footer, p.Bank.SWIFT) {
		t.Errorf("footer = %q", iss.Footer)
	}
	if iss.PaymentTermsDays != 14 {
		t.Errorf("terms = %d", iss.PaymentTermsDays)
	}
	if iss.Meta["iban"] != p.Bank.IBAN {
		t.Errorf("meta = %v", iss.Meta)
	}
	// an empty bank field leaves no footer line
	p.Bank = treebill.BankAccount{IBAN: "SA1"}
	if _, err := e.b.SaveProfile(ctx, p); err != nil {
		t.Fatal(err)
	}
	iss, _ = e.inv.Issuer(ctx, "iss_tree_1")
	if strings.Contains(iss.Footer, "SWIFT") || !strings.Contains(iss.Footer, "SA1") {
		t.Errorf("footer = %q", iss.Footer)
	}
}

func TestCurrencyLockedWithActiveAgreements(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.profile(t, "1")
	a, err := e.createAgreement(ctx, treebill.Agreement{IssuerID: "1", PayerID: "2", Name: "Fleet", Kind: treebill.KindUnitDays,
		DailyRate: 100, Start: treebill.Date{Year: 2026, Month: 12, Day: 1}})
	if err != nil {
		t.Fatal(err)
	}
	p := validProfile("1")
	p.Currency = "USD"
	if _, err := e.b.SaveProfile(ctx, p); !errors.Is(err, treebill.ErrCurrencyLocked) {
		t.Fatalf("err = %v, want ErrCurrencyLocked", err)
	}
	p.Currency = "SAR"
	p.Name = "Renamed"
	if _, err := e.b.SaveProfile(ctx, p); err != nil {
		t.Fatalf("same currency: %v", err)
	}
	// once the agreement has ended the currency is free again
	if _, err := e.b.EndAgreement(ctx, a.ID, treebill.Date{Year: 2026, Month: 12, Day: 11}, "u"); err != nil {
		t.Fatal(err)
	}
	p.Currency = "USD"
	if _, err := e.b.SaveProfile(ctx, p); err != nil {
		t.Fatalf("after end: %v", err)
	}
}

func TestAddChargeIdempotentByRef(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.profile(t, "1")
	c1, err := e.b.AddCharge(ctx, treebill.Charge{IssuerID: "1", PayerID: "2", Description: "Setup", Amount: 5000, Ref: "setup:2"})
	if err != nil {
		t.Fatal(err)
	}
	if c1.ID == "" || c1.Currency != "SAR" || c1.CreatedAt.IsZero() || c1.InvoiceID != "" {
		t.Fatalf("charge = %+v", c1)
	}
	c2, err := e.b.AddCharge(ctx, treebill.Charge{IssuerID: "1", PayerID: "2", Description: "Setup again", Amount: 9999, Ref: "setup:2"})
	if err != nil {
		t.Fatal(err)
	}
	if c2.ID != c1.ID || c2.Amount != 5000 {
		t.Errorf("repeat Ref gave %+v, want the first charge", c2)
	}
	// the same Ref under another issuer is a different charge
	e.profile(t, "2")
	c3, err := e.b.AddCharge(ctx, treebill.Charge{IssuerID: "2", PayerID: "3", Description: "Setup", Amount: 100, Ref: "setup:2"})
	if err != nil || c3.ID == c1.ID {
		t.Fatalf("other issuer: %+v, %v", c3, err)
	}
	list, n, err := e.b.Charges(ctx, treebill.ChargeQuery{IssuerID: "1", Uninvoiced: true})
	if err != nil || n != 1 || len(list) != 1 {
		t.Fatalf("Charges = %d, %d, %v", len(list), n, err)
	}
	for name, c := range map[string]treebill.Charge{
		"no ref":    {IssuerID: "1", PayerID: "2", Description: "x", Amount: 1},
		"no amount": {IssuerID: "1", PayerID: "2", Description: "x", Ref: "r"},
		"no desc":   {IssuerID: "1", PayerID: "2", Amount: 1, Ref: "r"},
	} {
		if _, err := e.b.AddCharge(ctx, c); !errors.Is(err, treebill.ErrInvalid) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if _, err := e.b.AddCharge(ctx, treebill.Charge{IssuerID: "1", PayerID: "3", Description: "x", Amount: 1, Ref: "r"}); !errors.Is(err, treebill.ErrNotParent) {
		t.Errorf("non-child payer: %v", err)
	}
}

func TestSaveProfileDefaultsRules(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := validProfile("1")
	p.Rules = treebill.Rules{}
	got, err := e.b.SaveProfile(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if want := (treebill.Rules{WarnDays: 1, BlockDays: 14, SuspendDays: 30}); got.Rules != want {
		t.Errorf("default rules = %+v, want %+v", got.Rules, want)
	}
	p.Rules = treebill.Rules{WarnDays: 0, BlockDays: 7, SuspendDays: 7}
	if got, err = e.b.SaveProfile(ctx, p); err != nil || got.Rules != p.Rules {
		t.Errorf("explicit rules = %+v, %v", got, err)
	}
}

type brokenTree struct {
	fakeTree
	err error
}

func (b brokenTree) Party(context.Context, string) (treebill.Party, error) {
	return treebill.Party{}, b.err
}

func TestSaveProfileNameFallbackOnlyOnNotFound(t *testing.T) {
	ctx := context.Background()
	mk := func(err error) *treebill.Billing {
		b, e := treebill.New(treebill.Options{Store: partners.NewMemoryStore(), Invoices: invoice.New(invoice.Options{}),
			Tree: brokenTree{fakeTree{}, err}})
		if e != nil {
			t.Fatal(e)
		}
		return b
	}
	p := validProfile("1")
	p.Name = ""
	if got, err := mk(treebill.ErrNotFound).SaveProfile(ctx, p); err != nil || got.Name != "1" {
		t.Errorf("not found: %+v, %v", got, err)
	}
	boom := errors.New("tree down")
	if _, err := mk(boom).SaveProfile(ctx, p); !errors.Is(err, boom) {
		t.Errorf("other error: %v", err)
	}
}

// createAgreement creates a as its issuer would have in the month it starts:
// with the clock at noon UTC of Start when that is past, then put back.
// CreateAgreement refuses a Start before the issuer's current month.
func (e *env) createAgreement(ctx context.Context, a treebill.Agreement) (*treebill.Agreement, error) {
	now := e.clock.now()
	if at := a.Start.In(time.UTC).Add(9 * time.Hour); !a.Start.IsZero() && at.Before(now) {
		e.clock.set(at)
		defer e.clock.set(now)
	}
	return e.b.CreateAgreement(ctx, a)
}
