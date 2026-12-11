package treebill_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/gofilament-saas/treebill"
	"github.com/golaravel/golaravel/pkg/invoice"
)

func d(y int, m time.Month, day int) treebill.Date { return treebill.Date{Year: y, Month: m, Day: day} }

func TestDate(t *testing.T) {
	x := d(2026, 12, 11)
	if x.String() != "2026-12-11" {
		t.Errorf("String = %s", x)
	}
	if got := x.AddDays(21); got != d(2027, 1, 1) {
		t.Errorf("AddDays = %v", got)
	}
	loc, _ := time.LoadLocation("Asia/Riyadh")
	if got := x.In(loc); got.Hour() != 0 || got.Day() != 11 || got.Location() != loc {
		t.Errorf("In = %v", got)
	}
}

func TestAddIntervalsClampsFromStart(t *testing.T) {
	jan31 := d(2026, 1, 31)
	for n, want := range map[int]treebill.Date{1: d(2026, 2, 28), 2: d(2026, 3, 31), 3: d(2026, 4, 30), 13: d(2027, 2, 28)} {
		if got := treebill.AddIntervals(jan31, treebill.IntervalMonthly, n); got != want {
			t.Errorf("monthly +%d = %v, want %v", n, got, want)
		}
	}
	if got := treebill.AddIntervals(d(2024, 1, 31), treebill.IntervalMonthly, 1); got != d(2024, 2, 29) {
		t.Errorf("leap = %v", got)
	}
	if got := treebill.AddIntervals(d(2024, 2, 29), treebill.IntervalYearly, 1); got != d(2025, 2, 28) {
		t.Errorf("yearly leap day = %v", got)
	}
	if got := treebill.AddIntervals(d(2026, 12, 1), treebill.IntervalMonthly, 1); got != d(2027, 1, 1) {
		t.Errorf("year wrap = %v", got)
	}
}

func TestCreateAgreementRequiresParentIssuer(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.profile(t, "1")
	a := treebill.Agreement{IssuerID: "1", PayerID: "3", Name: "x", Kind: treebill.KindUnitDays, DailyRate: 10, Start: d(2026, 12, 1)}
	if _, err := e.b.CreateAgreement(ctx, a); !errors.Is(err, treebill.ErrNotParent) {
		t.Errorf("grandchild payer: %v", err)
	}
	a.PayerID = "9"
	if _, err := e.b.CreateAgreement(ctx, a); !errors.Is(err, treebill.ErrNotParent) {
		t.Errorf("unknown payer: %v", err)
	}
	// tenant 2 is a valid issuer parent of 3, but has no profile
	a.IssuerID, a.PayerID = "2", "3"
	if _, err := e.b.CreateAgreement(ctx, a); !errors.Is(err, treebill.ErrNoProfile) {
		t.Errorf("no profile: %v", err)
	}
}

func TestCreateAgreementValidatesKind(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.profile(t, "1")
	base := treebill.Agreement{IssuerID: "1", PayerID: "2", Name: "A", Start: d(2026, 12, 1), Currency: "USD"}
	bad := map[string]treebill.Agreement{
		"unit_days no rate":    {Kind: treebill.KindUnitDays},
		"block no units":       {Kind: treebill.KindUnitBlock, UnitPrice: 1, Interval: treebill.IntervalMonthly, Overage: treebill.OverageBlock},
		"block negative price": {Kind: treebill.KindUnitBlock, Units: 1, UnitPrice: -1, Interval: treebill.IntervalMonthly, Overage: treebill.OverageBlock},
		"block no interval":    {Kind: treebill.KindUnitBlock, Units: 1, Overage: treebill.OverageBlock},
		"block no overage":     {Kind: treebill.KindUnitBlock, Units: 1, Interval: treebill.IntervalMonthly},
		"block bill no rate":   {Kind: treebill.KindUnitBlock, Units: 1, Interval: treebill.IntervalMonthly, Overage: treebill.OverageBill},
		"fixed no amount":      {Kind: treebill.KindFixed, Interval: treebill.IntervalYearly},
		"fixed no interval":    {Kind: treebill.KindFixed, Amount: 10},
		"unknown kind":         {Kind: "weird"},
		"no kind":              {},
	}
	for name, v := range bad {
		a := base
		a.Kind, a.DailyRate, a.Units, a.UnitPrice, a.Amount, a.Interval, a.Overage = v.Kind, v.DailyRate, v.Units, v.UnitPrice, v.Amount, v.Interval, v.Overage
		if _, err := e.b.CreateAgreement(ctx, a); !errors.Is(err, treebill.ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	a := base
	a.End = &[]treebill.Date{d(2026, 11, 1)}[0]
	a.Kind, a.DailyRate = treebill.KindUnitDays, 5
	if _, err := e.b.CreateAgreement(ctx, a); !errors.Is(err, treebill.ErrInvalid) {
		t.Errorf("end before start: %v", err)
	}

	// valid ones: the currency comes from the profile; in-advance kinds get a first period
	ud := base
	ud.Kind, ud.DailyRate = treebill.KindUnitDays, 5
	got, err := e.b.CreateAgreement(ctx, ud)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID == "" || got.Currency != "SAR" || got.Status != "active" || !got.PeriodStart.IsZero() {
		t.Errorf("unit_days = %+v", got)
	}
	blk := base
	blk.Kind, blk.Units, blk.UnitPrice, blk.Interval, blk.Overage, blk.DailyRate = treebill.KindUnitBlock, 10, 3000, treebill.IntervalMonthly, treebill.OverageBlock, 150
	got, err = e.b.CreateAgreement(ctx, blk)
	if err != nil {
		t.Fatal(err)
	}
	if got.PeriodStart != d(2026, 12, 1) || got.PeriodEnd != d(2027, 1, 1) {
		t.Errorf("block period = %v..%v", got.PeriodStart, got.PeriodEnd)
	}
	fx := base
	fx.Kind, fx.Amount, fx.Interval = treebill.KindFixed, 100000, treebill.IntervalYearly
	fx.Start = d(2026, 1, 31)
	got, err = e.b.CreateAgreement(ctx, fx)
	if err != nil {
		t.Fatal(err)
	}
	if got.PeriodStart != d(2026, 1, 31) || got.PeriodEnd != d(2027, 1, 31) {
		t.Errorf("fixed period = %v..%v", got.PeriodStart, got.PeriodEnd)
	}
	back, err := e.b.Agreement(ctx, got.ID)
	if err != nil || back.Amount != 100000 || back.PeriodEnd != got.PeriodEnd {
		t.Errorf("Agreement = %+v, %v", back, err)
	}
	if _, err := e.b.Agreement(ctx, "nope"); !errors.Is(err, treebill.ErrNotFound) {
		t.Errorf("missing agreement: %v", err)
	}
	list, n, err := e.b.Agreements(ctx, treebill.AgreementQuery{IssuerID: "1", Status: "active"})
	if err != nil || n != 3 || len(list) != 3 {
		t.Errorf("Agreements = %d, %d, %v", len(list), n, err)
	}
	list, n, _ = e.b.Agreements(ctx, treebill.AgreementQuery{IssuerID: "1", Offset: 2, Limit: 5})
	if n != 3 || len(list) != 1 {
		t.Errorf("paged Agreements = %d of %d", len(list), n)
	}
	if _, n, _ = e.b.Agreements(ctx, treebill.AgreementQuery{PayerID: "3"}); n != 0 {
		t.Errorf("payer filter: %d", n)
	}
}

// block creates the monthly block of 10 units at 3000 used by the ChangeUnits tests.
func (e *env) block(t *testing.T, start treebill.Date) *treebill.Agreement {
	t.Helper()
	e.profile(t, "1")
	a, err := e.b.CreateAgreement(context.Background(), treebill.Agreement{IssuerID: "1", PayerID: "2", Name: "Block", Kind: treebill.KindUnitBlock,
		Units: 10, UnitPrice: 3000, Interval: treebill.IntervalMonthly, Overage: treebill.OverageBlock, Start: start})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestChangeUnitsRaiseChargesProrated(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.block(t, d(2026, 12, 1))
	// 22:00 UTC on the 10th is already the 11th in Riyadh
	e.clock.set(time.Date(2026, 12, 10, 22, 0, 0, 0, time.UTC))
	got, err := e.b.ChangeUnits(ctx, a.ID, 15, "ops")
	if err != nil {
		t.Fatal(err)
	}
	if got.Units != 15 || got.PendingUnits != 0 {
		t.Errorf("units = %d pending = %d", got.Units, got.PendingUnits)
	}
	list, n, err := e.b.Charges(ctx, treebill.ChargeQuery{IssuerID: "1", PayerID: "2"})
	if err != nil || n != 1 {
		t.Fatalf("charges = %d, %v", n, err)
	}
	c := list[0]
	want := int64((5*3000*21*2 + 31) / 62) // 5 units, 21 of 31 days left, half up
	if c.Ref != fmt.Sprintf("agreement:%s:raise:2026-12-11:v1", a.ID) || c.Amount != want || c.Currency != "SAR" || c.PayerID != "2" {
		t.Errorf("charge = %+v, want amount %d", c, want)
	}
	back, _ := e.b.Agreement(ctx, a.ID)
	if back.Units != 15 {
		t.Errorf("stored units = %d", back.Units)
	}
}

func TestChangeUnitsSameDayRaisesBothCharge(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.block(t, d(2026, 12, 1))
	e.clock.set(time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC))
	if _, err := e.b.ChangeUnits(ctx, a.ID, 15, "ops"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.b.ChangeUnits(ctx, a.ID, 20, "ops"); err != nil {
		t.Fatal(err)
	}
	list, n, _ := e.b.Charges(ctx, treebill.ChargeQuery{IssuerID: "1"})
	if n != 2 || list[0].Ref == list[1].Ref {
		t.Errorf("charges = %d, want two with distinct refs: %+v", n, list)
	}
}

func TestChangeUnitsLowerWaitsForRenewal(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.block(t, d(2026, 12, 1))
	got, err := e.b.ChangeUnits(ctx, a.ID, 8, "ops")
	if err != nil {
		t.Fatal(err)
	}
	if got.Units != 10 || got.PendingUnits != 8 {
		t.Errorf("units = %d pending = %d", got.Units, got.PendingUnits)
	}
	if _, n, _ := e.b.Charges(ctx, treebill.ChargeQuery{IssuerID: "1"}); n != 0 {
		t.Errorf("a lower made %d charges", n)
	}
	// back to the current units withdraws the pending lower
	got, err = e.b.ChangeUnits(ctx, a.ID, 10, "ops")
	if err != nil || got.PendingUnits != 0 || got.Units != 10 {
		t.Errorf("withdrawn = %+v, %v", got, err)
	}
	if _, err := e.b.ChangeUnits(ctx, a.ID, 0, "ops"); !errors.Is(err, treebill.ErrInvalid) {
		t.Errorf("zero units: %v", err)
	}
}

func TestChangeUnitsBeforeStartJustUpdates(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.block(t, d(2027, 1, 15))
	got, err := e.b.ChangeUnits(ctx, a.ID, 20, "ops")
	if err != nil || got.Units != 20 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, n, _ := e.b.Charges(ctx, treebill.ChargeQuery{IssuerID: "1"}); n != 0 {
		t.Errorf("future start made %d charges", n)
	}
}

func TestChangeUnitsOnlyForActiveBlocks(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.profile(t, "1")
	fx, _ := e.b.CreateAgreement(ctx, treebill.Agreement{IssuerID: "1", PayerID: "2", Name: "F", Kind: treebill.KindFixed, Amount: 100,
		Interval: treebill.IntervalMonthly, Start: d(2026, 12, 1)})
	if _, err := e.b.ChangeUnits(ctx, fx.ID, 5, "ops"); !errors.Is(err, treebill.ErrInvalid) {
		t.Errorf("fixed: %v", err)
	}
	a := e.block(t, d(2026, 12, 1))
	if _, err := e.b.EndAgreement(ctx, a.ID, d(2026, 12, 11), "ops"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.b.ChangeUnits(ctx, a.ID, 12, "ops"); !errors.Is(err, treebill.ErrInvalid) {
		t.Errorf("ended: %v", err)
	}
}

func TestEndAgreement(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.block(t, d(2026, 12, 1))
	if _, err := e.b.EndAgreement(ctx, a.ID, d(2026, 11, 1), "ops"); !errors.Is(err, treebill.ErrInvalid) {
		t.Errorf("end before start: %v", err)
	}
	got, err := e.b.EndAgreement(ctx, a.ID, d(2026, 12, 31), "ops")
	if err != nil || got.End == nil || *got.End != d(2026, 12, 31) || got.Status != "active" {
		t.Errorf("future end = %+v, %v", got, err)
	}
	got, err = e.b.EndAgreement(ctx, a.ID, d(2026, 12, 11), "ops")
	if err != nil || got.Status != "ended" || *got.End != d(2026, 12, 11) {
		t.Errorf("end today = %+v, %v", got, err)
	}
	if _, err := e.b.EndAgreement(ctx, a.ID, d(2026, 12, 12), "ops"); !errors.Is(err, treebill.ErrInvalid) {
		t.Errorf("already ended: %v", err)
	}
}

// flakyStore wraps a store: failCharges makes charge creation fail, and
// beforeUpdate runs just before an agreement update.
type flakyStore struct {
	partners.Store
	failCharges bool
	// failCreateKind and failUpdateKind make creating or updating docs of that kind fail
	failCreateKind, failUpdateKind string
	beforeUpdate                   func(d *partners.Doc)
}

func (f *flakyStore) Create(ctx context.Context, d *partners.Doc) error {
	if f.failCharges && d.Kind == "tree_charge" {
		return errors.New("disk on fire")
	}
	if f.failCreateKind != "" && d.Kind == f.failCreateKind {
		return errors.New("disk on fire")
	}
	return f.Store.Create(ctx, d)
}

func (f *flakyStore) Update(ctx context.Context, d *partners.Doc) error {
	if f.beforeUpdate != nil && d.Kind == "tree_agreement" {
		f.beforeUpdate(d)
	}
	if f.failUpdateKind != "" && d.Kind == f.failUpdateKind {
		return errors.New("disk on fire")
	}
	return f.Store.Update(ctx, d)
}

func flakyEnv(t *testing.T) (*env, *flakyStore) {
	t.Helper()
	fs := &flakyStore{Store: partners.NewMemoryStore()}
	clk := &clock{t: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)}
	b, err := treebill.New(treebill.Options{Store: fs, Invoices: invoice.New(invoice.Options{Now: clk.now}),
		Tree: fakeTree{"2": "1", "3": "2"}, Now: clk.now})
	if err != nil {
		t.Fatal(err)
	}
	return &env{b: b, clock: clk}, fs
}

func TestRaiseSurvivesAFailedChargeAndSyncs(t *testing.T) {
	e, fs := flakyEnv(t)
	ctx := context.Background()
	a := e.block(t, d(2026, 12, 1))
	fs.failCharges = true
	if _, err := e.b.ChangeUnits(ctx, a.ID, 15, "ops"); err == nil {
		t.Fatal("charge failure was not reported")
	}
	got, _ := e.b.Agreement(ctx, a.ID)
	if got.Units != 15 || len(got.Raises) != 1 {
		t.Fatalf("recorded = units %d, raises %+v", got.Units, got.Raises)
	}
	if _, n, _ := e.b.Charges(ctx, treebill.ChargeQuery{IssuerID: "1"}); n != 0 {
		t.Fatalf("charges before sync = %d", n)
	}
	fs.failCharges = false
	for i := 0; i < 2; i++ { // syncing twice still makes one charge
		if err := e.b.SyncRaiseCharges(ctx, a.ID); err != nil {
			t.Fatal(err)
		}
	}
	list, n, _ := e.b.Charges(ctx, treebill.ChargeQuery{IssuerID: "1"})
	if n != 1 || list[0].Ref != got.Raises[0].Ref || list[0].Amount != got.Raises[0].Amount {
		t.Errorf("charges = %+v", list)
	}
}

func TestChangeUnitsConflictWritesNoCharge(t *testing.T) {
	e, fs := flakyEnv(t)
	ctx := context.Background()
	a := e.block(t, d(2026, 12, 1))
	fs.beforeUpdate = func(d *partners.Doc) { // another writer gets in first
		fs.beforeUpdate = nil
		cur, _ := fs.Store.Get(ctx, d.Kind, d.ID)
		if err := fs.Store.Update(ctx, cur); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.b.ChangeUnits(ctx, a.ID, 15, "ops"); !errors.Is(err, partners.ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
	if _, n, _ := e.b.Charges(ctx, treebill.ChargeQuery{IssuerID: "1"}); n != 0 {
		t.Errorf("a lost save left %d charges", n)
	}
	// the retry sees fresh state and bills once
	if _, err := e.b.ChangeUnits(ctx, a.ID, 15, "ops"); err != nil {
		t.Fatal(err)
	}
	if _, n, _ := e.b.Charges(ctx, treebill.ChargeQuery{IssuerID: "1"}); n != 1 {
		t.Errorf("charges after retry = %d", n)
	}
}
