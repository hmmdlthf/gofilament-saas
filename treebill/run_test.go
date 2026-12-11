package treebill_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/gofilament-saas/treebill"
	"github.com/golaravel/golaravel/pkg/events"
	"github.com/golaravel/golaravel/pkg/invoice"
)

// fakeMeter returns daily(day) for each day asked, and records the calls.
type fakeMeter struct {
	mu    sync.Mutex
	daily func(day treebill.Date) int
	calls []string // "tenant from to zone"
}

func fixed(n int) func(treebill.Date) int { return func(treebill.Date) int { return n } }

func (m *fakeMeter) DailyUnits(_ context.Context, tenant string, from, to treebill.Date, loc *time.Location) ([]int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, fmt.Sprintf("%s %s %s %s", tenant, from, to, loc))
	var out []int
	for day := from; day.Before(to); day = day.AddDays(1) {
		out = append(out, m.daily(day))
	}
	return out, nil
}

func (m *fakeMeter) ActiveUnits(context.Context, string) (int, error) { return 0, nil }

type runEnv struct {
	*env
	meter *fakeMeter
	fs    *flakyStore
	ev    *events.Dispatcher
	hook  func(context.Context, *invoice.Invoice) error
}

func newRunEnv(t *testing.T, meter *fakeMeter) *runEnv {
	t.Helper()
	re := &runEnv{meter: meter, fs: &flakyStore{Store: partners.NewMemoryStore()}, ev: events.NewDispatcher()}
	clk := &clock{t: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)}
	inv := invoice.New(invoice.Options{Now: clk.now, Events: re.ev})
	opts := treebill.Options{Store: re.fs, Invoices: inv, Tree: fakeTree{"2": "1", "3": "2"}, Now: clk.now, Events: re.ev,
		BeforeFinalize: func(ctx context.Context, i *invoice.Invoice) error {
			if re.hook != nil {
				return re.hook(ctx, i)
			}
			return nil
		}}
	if meter != nil {
		opts.Meter = meter
	}
	b, err := treebill.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	re.env = &env{b: b, inv: inv, clock: clk}
	return re
}

// at sets the clock to a Riyadh wall time.
func (e *runEnv) at(t *testing.T, y int, m time.Month, day, h, min int) {
	t.Helper()
	loc, _ := time.LoadLocation("Asia/Riyadh")
	e.clock.set(time.Date(y, m, day, h, min, 0, 0, loc))
}

func (e *runEnv) run(t *testing.T) treebill.RunResult {
	t.Helper()
	res, err := e.b.RunDue(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func (e *runEnv) unitDays(t *testing.T, start treebill.Date, end *treebill.Date) *treebill.Agreement {
	t.Helper()
	e.profile(t, "1")
	a, err := e.b.CreateAgreement(context.Background(), treebill.Agreement{IssuerID: "1", PayerID: "2", Name: "Units", Kind: treebill.KindUnitDays,
		DailyRate: 50, Start: start, End: end})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (e *runEnv) invoices(t *testing.T, q treebill.InvoiceQuery) []*invoice.Invoice {
	t.Helper()
	list, _, err := e.b.Invoices(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func byRef(t *testing.T, list []*invoice.Invoice, ref string) *invoice.Invoice {
	t.Helper()
	for _, i := range list {
		if i.Ref == ref {
			return i
		}
	}
	t.Fatalf("no invoice with ref %s in %d invoices", ref, len(list))
	return nil
}

func TestMonthlyInvoiceUnitDays(t *testing.T) {
	e := newRunEnv(t, &fakeMeter{daily: fixed(4)})
	e.unitDays(t, d(2026, 11, 1), nil)
	e.at(t, 2026, 12, 1, 0, 5)
	var fired []string
	e.ev.Listen(treebill.EventInvoiceIssued, func(p any) error {
		fired = append(fired, p.(treebill.Event).Invoice.Ref)
		return nil
	})
	res := e.run(t)
	if res.Invoices != 1 || len(res.Errors) != 0 {
		t.Fatalf("res = %+v", res)
	}
	list := e.invoices(t, treebill.InvoiceQuery{IssuerID: "1", PayerID: "2"})
	if len(list) != 1 {
		t.Fatalf("invoices = %d", len(list))
	}
	inv := list[0]
	if inv.Status != invoice.Open || inv.Ref != "treebill:1:2:2026-11:SAR" || inv.Currency != "SAR" || inv.IssuerID != "iss_tree_1" ||
		inv.Meta[treebill.MetaKind] != "monthly" || inv.Meta[treebill.MetaIssuer] != "1" || inv.Meta[treebill.MetaPayer] != "2" {
		t.Errorf("invoice = %+v", inv)
	}
	if len(inv.Lines) != 1 {
		t.Fatalf("lines = %+v", inv.Lines)
	}
	l := inv.Lines[0]
	if l.Description != "Units — Unit-days 2026-11-01 – 2026-11-30" || l.Quantity != 120 || l.UnitAmount != 50 || l.Tax == nil || l.Tax.Name != "VAT" || l.Tax.Rate != 1500 {
		t.Errorf("line = %+v", l)
	}
	if inv.Customer.Name != "Tenant 2" {
		t.Errorf("customer = %+v", inv.Customer)
	}
	if len(fired) != 1 || fired[0] != inv.Ref {
		t.Errorf("events = %v", fired)
	}
	if got := e.invoices(t, treebill.InvoiceQuery{IssuerID: "1", PayerID: "9"}); len(got) != 0 {
		t.Errorf("payer filter returned %d", len(got))
	}
	if got := e.invoices(t, treebill.InvoiceQuery{IssuerID: "1", Status: invoice.Draft}); len(got) != 0 {
		t.Errorf("status filter returned %d", len(got))
	}
}

func TestUnitDaysClippedToAgreementDates(t *testing.T) {
	e := newRunEnv(t, &fakeMeter{daily: fixed(4)})
	end := d(2026, 11, 20)
	e.unitDays(t, d(2026, 11, 15), &end)
	e.at(t, 2026, 12, 1, 0, 5)
	e.run(t)
	inv := byRef(t, e.invoices(t, treebill.InvoiceQuery{IssuerID: "1"}), "treebill:1:2:2026-11:SAR")
	l := inv.Lines[0]
	if l.Description != "Units — Unit-days 2026-11-15 – 2026-11-19" || l.Quantity != 20 {
		t.Errorf("line = %+v", l)
	}
}

func TestRunDueTwiceIssuesOnce(t *testing.T) {
	e := newRunEnv(t, &fakeMeter{daily: fixed(4)})
	e.unitDays(t, d(2026, 11, 1), nil)
	e.at(t, 2026, 12, 1, 0, 5)
	if r := e.run(t); r.Invoices != 1 {
		t.Fatalf("first run = %+v", r)
	}
	if r := e.run(t); r.Invoices != 0 || r.Periods != 0 {
		t.Errorf("same instant = %+v", r)
	}
	e.clock.add(time.Hour)
	if r := e.run(t); r.Invoices != 0 {
		t.Errorf("an hour later = %+v", r)
	}
	if n := len(e.invoices(t, treebill.InvoiceQuery{IssuerID: "1"})); n != 1 {
		t.Errorf("invoices = %d", n)
	}
}

func TestRunDueNotDueBeforeMonthEnds(t *testing.T) {
	e := newRunEnv(t, &fakeMeter{daily: fixed(4)})
	e.unitDays(t, d(2026, 11, 1), nil)
	e.at(t, 2026, 11, 30, 23, 59)
	e.run(t)
	if n := len(e.invoices(t, treebill.InvoiceQuery{IssuerID: "1"})); n != 0 {
		t.Errorf("billed November before it ended: %d", n)
	}
}

func TestRunDueResumesAfterDraft(t *testing.T) {
	e := newRunEnv(t, &fakeMeter{daily: fixed(4)})
	e.unitDays(t, d(2026, 11, 1), nil)
	e.at(t, 2026, 12, 1, 0, 5)
	// a crash left this draft behind
	draft, err := e.inv.CreateDraft(context.Background(), invoice.Invoice{IssuerID: "iss_tree_1", Currency: "SAR", Ref: "treebill:1:2:2026-11:SAR",
		Customer: invoice.Party{ID: "2", Name: "Tenant 2"},
		Lines:    []invoice.Line{{Description: "Units — Unit-days 2026-11-01 – 2026-11-30", Quantity: 120, UnitAmount: 50}},
		Meta:     map[string]string{treebill.MetaIssuer: "1", treebill.MetaPayer: "2", treebill.MetaKind: "monthly"}})
	if err != nil {
		t.Fatal(err)
	}
	res := e.run(t)
	if res.Invoices != 1 {
		t.Errorf("res = %+v", res)
	}
	list := e.invoices(t, treebill.InvoiceQuery{IssuerID: "1"})
	if len(list) != 1 || list[0].ID != draft.ID || list[0].Status != invoice.Open {
		t.Errorf("invoices = %+v", list)
	}
	if len(e.meter.calls) != 0 {
		t.Errorf("a resumed draft asked the meter: %v", e.meter.calls)
	}
}

func (e *runEnv) block(t *testing.T, start treebill.Date, iv treebill.Interval, price int64, ov treebill.Overage) *treebill.Agreement {
	t.Helper()
	e.profile(t, "1")
	a, err := e.b.CreateAgreement(context.Background(), treebill.Agreement{IssuerID: "1", PayerID: "2", Name: "Block", Kind: treebill.KindUnitBlock,
		Units: 10, UnitPrice: price, Interval: iv, Overage: ov, DailyRate: 40, Start: start})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestBlockBilledInAdvance(t *testing.T) {
	e := newRunEnv(t, nil)
	a := e.block(t, d(2026, 12, 11), treebill.IntervalYearly, 120000, treebill.OverageBlock)
	e.at(t, 2026, 12, 11, 12, 0)
	res := e.run(t)
	if res.Invoices != 1 || len(res.Errors) != 0 {
		t.Fatalf("res = %+v", res)
	}
	inv := byRef(t, e.invoices(t, treebill.InvoiceQuery{IssuerID: "1"}), "treebill:period:"+a.ID+":2026-12-11")
	if inv.Meta[treebill.MetaKind] != "period" || inv.Status != invoice.Open || len(inv.Lines) != 1 {
		t.Fatalf("invoice = %+v", inv)
	}
	if l := inv.Lines[0]; l.Quantity != 10 || l.UnitAmount != 120000 || l.Tax == nil || l.Tax.Rate != 1500 {
		t.Errorf("line = %+v", l)
	}
	got, _ := e.b.Agreement(context.Background(), a.ID)
	if got.PeriodStart != d(2026, 12, 11) || got.PeriodEnd != d(2027, 12, 11) {
		t.Errorf("period = %s - %s", got.PeriodStart, got.PeriodEnd)
	}
	if r := e.run(t); r.Invoices != 0 {
		t.Errorf("second run = %+v", r)
	}
}

func novemberUnits(day treebill.Date) int {
	if day.Month == time.November && day.Day <= 10 {
		return 12
	}
	return 9
}

func TestBlockOverageBilledMonthly(t *testing.T) {
	e := newRunEnv(t, &fakeMeter{daily: novemberUnits})
	e.block(t, d(2026, 11, 1), treebill.IntervalYearly, 120000, treebill.OverageBill)
	e.at(t, 2026, 12, 1, 0, 5)
	e.run(t)
	inv := byRef(t, e.invoices(t, treebill.InvoiceQuery{IssuerID: "1"}), "treebill:1:2:2026-11:SAR")
	if len(inv.Lines) != 1 || inv.Lines[0].Description != "Block — Overage" || inv.Lines[0].Quantity != 20 || inv.Lines[0].UnitAmount != 40 {
		t.Errorf("lines = %+v", inv.Lines)
	}
}

func TestBlockOverageBlockModeNeverBills(t *testing.T) {
	e := newRunEnv(t, &fakeMeter{daily: novemberUnits})
	e.block(t, d(2026, 11, 1), treebill.IntervalYearly, 120000, treebill.OverageBlock)
	e.at(t, 2026, 12, 1, 0, 5)
	e.run(t)
	for _, i := range e.invoices(t, treebill.InvoiceQuery{IssuerID: "1"}) {
		if i.Meta[treebill.MetaKind] == "monthly" {
			t.Errorf("monthly invoice for a block-mode agreement: %+v", i)
		}
	}
	if len(e.meter.calls) != 0 {
		t.Errorf("meter called: %v", e.meter.calls)
	}
}

func TestPendingUnitsApplyAtRenewal(t *testing.T) {
	e := newRunEnv(t, nil)
	a := e.block(t, d(2026, 12, 1), treebill.IntervalMonthly, 3000, treebill.OverageBlock)
	e.at(t, 2026, 12, 11, 12, 0)
	e.run(t)
	if _, err := e.b.ChangeUnits(context.Background(), a.ID, 8, "ops"); err != nil {
		t.Fatal(err)
	}
	e.run(t)
	if got, _ := e.b.Agreement(context.Background(), a.ID); got.Units != 10 || got.PendingUnits != 8 {
		t.Fatalf("mid-period units = %d pending %d", got.Units, got.PendingUnits)
	}
	e.at(t, 2027, 1, 1, 0, 5)
	res := e.run(t)
	if res.Invoices != 1 || res.Periods != 1 {
		t.Fatalf("res = %+v", res)
	}
	inv := byRef(t, e.invoices(t, treebill.InvoiceQuery{IssuerID: "1"}), "treebill:period:"+a.ID+":2027-01-01")
	if inv.Lines[0].Quantity != 8 {
		t.Errorf("renewal quantity = %d", inv.Lines[0].Quantity)
	}
	if got, _ := e.b.Agreement(context.Background(), a.ID); got.Units != 8 || got.PendingUnits != 0 {
		t.Errorf("units = %d pending %d", got.Units, got.PendingUnits)
	}
}

func TestMonthEndClamp(t *testing.T) {
	e := newRunEnv(t, nil)
	e.profile(t, "1")
	a, err := e.b.CreateAgreement(context.Background(), treebill.Agreement{IssuerID: "1", PayerID: "2", Name: "Fee", Kind: treebill.KindFixed,
		Amount: 5000, Interval: treebill.IntervalMonthly, Start: d(2027, 1, 31)})
	if err != nil {
		t.Fatal(err)
	}
	e.at(t, 2027, 3, 31, 12, 0)
	res := e.run(t)
	if res.Invoices != 3 || res.Periods != 2 {
		t.Fatalf("res = %+v", res)
	}
	list := e.invoices(t, treebill.InvoiceQuery{IssuerID: "1"})
	for _, day := range []string{"2027-01-31", "2027-02-28", "2027-03-31"} {
		byRef(t, list, "treebill:period:"+a.ID+":"+day)
	}
	f := byRef(t, list, "treebill:period:"+a.ID+":2027-02-28").Lines[0]
	if f.Quantity != 1 || f.UnitAmount != 5000 {
		t.Errorf("fixed line = %+v", f)
	}
}

func TestBlockCatchUpIssuesOnePerMissedPeriod(t *testing.T) {
	e := newRunEnv(t, nil)
	a := e.block(t, d(2026, 11, 1), treebill.IntervalMonthly, 3000, treebill.OverageBlock)
	e.at(t, 2027, 1, 15, 12, 0)
	res := e.run(t)
	if res.Invoices != 3 || res.Periods != 2 {
		t.Fatalf("res = %+v", res)
	}
	list := e.invoices(t, treebill.InvoiceQuery{IssuerID: "1"})
	for _, day := range []string{"2026-11-01", "2026-12-01", "2027-01-01"} {
		byRef(t, list, "treebill:period:"+a.ID+":"+day)
	}
	if got, _ := e.b.Agreement(context.Background(), a.ID); got.PeriodStart != d(2027, 1, 1) || got.PeriodEnd != d(2027, 2, 1) {
		t.Errorf("period = %s - %s", got.PeriodStart, got.PeriodEnd)
	}
}

func TestEndStopsPeriodsAndMarksEnded(t *testing.T) {
	e := newRunEnv(t, nil)
	e.profile(t, "1")
	end := d(2026, 12, 15)
	a, err := e.b.CreateAgreement(context.Background(), treebill.Agreement{IssuerID: "1", PayerID: "2", Name: "Fee", Kind: treebill.KindFixed,
		Amount: 5000, Interval: treebill.IntervalMonthly, Start: d(2026, 11, 1), End: &end})
	if err != nil {
		t.Fatal(err)
	}
	e.at(t, 2027, 1, 10, 12, 0)
	res := e.run(t)
	if res.Invoices != 2 {
		t.Fatalf("res = %+v", res)
	}
	list := e.invoices(t, treebill.InvoiceQuery{IssuerID: "1"})
	byRef(t, list, "treebill:period:"+a.ID+":2026-11-01")
	dec := byRef(t, list, "treebill:period:"+a.ID+":2026-12-01")
	if dec.Lines[0].UnitAmount != 5000 {
		t.Errorf("the last period was prorated: %+v", dec.Lines[0])
	}
	if got, _ := e.b.Agreement(context.Background(), a.ID); got.Status != treebill.StatusEnded || got.PeriodStart != d(2026, 12, 1) {
		t.Errorf("agreement = %+v", got)
	}
}

func TestChargesGoOnMonthlyInvoice(t *testing.T) {
	e := newRunEnv(t, &fakeMeter{daily: fixed(1)})
	e.unitDays(t, d(2026, 11, 1), nil)
	e.at(t, 2026, 11, 10, 12, 0)
	ctx := context.Background()
	c, err := e.b.AddCharge(ctx, treebill.Charge{IssuerID: "1", PayerID: "2", Description: "Setup", Amount: 2500, Ref: "setup-1"})
	if err != nil {
		t.Fatal(err)
	}
	e.at(t, 2026, 12, 1, 0, 5)
	e.run(t)
	inv := byRef(t, e.invoices(t, treebill.InvoiceQuery{IssuerID: "1"}), "treebill:1:2:2026-11:SAR")
	if len(inv.Lines) != 2 || inv.Lines[1].Description != "Setup" || inv.Lines[1].Quantity != 1 || inv.Lines[1].UnitAmount != 2500 || inv.Lines[1].Tax == nil {
		t.Fatalf("lines = %+v", inv.Lines)
	}
	list, _, _ := e.b.Charges(ctx, treebill.ChargeQuery{IssuerID: "1"})
	if len(list) != 1 || list[0].ID != c.ID || list[0].InvoiceID != inv.ID {
		t.Errorf("charge = %+v, invoice %s", list, inv.ID)
	}
	// a charge made after the November invoice waits for December's
	late, _ := e.b.AddCharge(ctx, treebill.Charge{IssuerID: "1", PayerID: "2", Description: "Late", Amount: 100, Ref: "late-1"})
	e.at(t, 2026, 12, 20, 12, 0)
	if r := e.run(t); r.Invoices != 0 {
		t.Fatalf("res = %+v", r)
	}
	e.at(t, 2027, 1, 1, 0, 5)
	e.run(t)
	jan := byRef(t, e.invoices(t, treebill.InvoiceQuery{IssuerID: "1"}), "treebill:1:2:2026-12:SAR")
	found := false
	for _, l := range jan.Lines {
		found = found || l.Description == "Late"
	}
	if !found {
		t.Errorf("the late charge %s is not on %+v", late.ID, jan.Lines)
	}
}

func TestChargeInAnotherCurrencyGetsItsOwnInvoice(t *testing.T) {
	e := newRunEnv(t, nil)
	e.profile(t, "1")
	ctx := context.Background()
	e.at(t, 2026, 11, 10, 12, 0)
	if _, err := e.b.AddCharge(ctx, treebill.Charge{IssuerID: "1", PayerID: "2", Description: "In riyals", Amount: 100, Ref: "a"}); err != nil {
		t.Fatal(err)
	}
	p := validProfile("1")
	p.Currency = "USD"
	if _, err := e.b.SaveProfile(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err := e.b.AddCharge(ctx, treebill.Charge{IssuerID: "1", PayerID: "2", Description: "In dollars", Amount: 200, Ref: "b"}); err != nil {
		t.Fatal(err)
	}
	e.at(t, 2026, 12, 1, 0, 5)
	res := e.run(t)
	if res.Invoices != 2 {
		t.Fatalf("res = %+v", res)
	}
	list := e.invoices(t, treebill.InvoiceQuery{IssuerID: "1"})
	if sar := byRef(t, list, "treebill:1:2:2026-11:SAR"); sar.Currency != "SAR" || sar.Lines[0].Description != "In riyals" {
		t.Errorf("SAR = %+v", sar)
	}
	if usd := byRef(t, list, "treebill:1:2:2026-11:USD"); usd.Currency != "USD" || usd.Lines[0].Description != "In dollars" {
		t.Errorf("USD = %+v", usd)
	}
}

func TestBeforeFinalizeErrorLeavesDraft(t *testing.T) {
	e := newRunEnv(t, &fakeMeter{daily: fixed(4)})
	e.unitDays(t, d(2026, 11, 1), nil)
	ctx := context.Background()
	if _, err := e.b.AddCharge(ctx, treebill.Charge{IssuerID: "1", PayerID: "2", Description: "Setup", Amount: 2500, Ref: "s"}); err != nil {
		t.Fatal(err)
	}
	e.at(t, 2026, 12, 1, 0, 5)
	e.hook = func(context.Context, *invoice.Invoice) error { return errors.New("not yet") }
	res := e.run(t)
	if res.Invoices != 0 || len(res.Errors) != 1 || !strings.Contains(res.Errors[0].Error(), "not yet") {
		t.Fatalf("res = %+v", res)
	}
	list := e.invoices(t, treebill.InvoiceQuery{IssuerID: "1"})
	if len(list) != 1 || list[0].Status != invoice.Draft {
		t.Fatalf("invoices = %+v", list)
	}
	if cs, _, _ := e.b.Charges(ctx, treebill.ChargeQuery{IssuerID: "1", Uninvoiced: true}); len(cs) != 1 {
		t.Errorf("the charge was marked on a draft")
	}
	e.hook = nil
	res = e.run(t)
	if res.Invoices != 1 || len(res.Errors) != 0 {
		t.Fatalf("retry = %+v", res)
	}
	list = e.invoices(t, treebill.InvoiceQuery{IssuerID: "1"})
	if len(list) != 1 || list[0].Status != invoice.Open {
		t.Errorf("after retry = %+v", list)
	}
	if cs, _, _ := e.b.Charges(ctx, treebill.ChargeQuery{IssuerID: "1", Uninvoiced: true}); len(cs) != 0 {
		t.Errorf("the charge is still uninvoiced")
	}
}

func TestTimeZoneOfIssuer(t *testing.T) {
	e := newRunEnv(t, &fakeMeter{daily: fixed(4)})
	p := validProfile("1")
	p.TimeZone = "UTC"
	if _, err := e.b.SaveProfile(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if _, err := e.b.CreateAgreement(context.Background(), treebill.Agreement{IssuerID: "1", PayerID: "2", Name: "U", Kind: treebill.KindUnitDays,
		DailyRate: 50, Start: d(2026, 11, 1)}); err != nil {
		t.Fatal(err)
	}
	e.clock.set(time.Date(2026, 11, 30, 21, 5, 0, 0, time.UTC)) // Dec 1 in Riyadh, still Nov 30 in UTC
	if r := e.run(t); r.Invoices != 0 {
		t.Fatalf("billed before the UTC month ended: %+v", r)
	}
	e.clock.set(time.Date(2026, 12, 1, 0, 5, 0, 0, time.UTC))
	if r := e.run(t); r.Invoices != 1 {
		t.Fatalf("res = %+v", r)
	}
	if len(e.meter.calls) != 1 || e.meter.calls[0] != "2 2026-11-01 2026-12-01 UTC" {
		t.Errorf("meter calls = %v", e.meter.calls)
	}
}

func TestEndedAgreementLastMonth(t *testing.T) {
	e := newRunEnv(t, &fakeMeter{daily: fixed(4)})
	a := e.unitDays(t, d(2026, 11, 1), nil)
	e.at(t, 2026, 11, 20, 12, 0)
	if _, err := e.b.EndAgreement(context.Background(), a.ID, d(2026, 11, 15), "ops"); err != nil {
		t.Fatal(err)
	}
	e.at(t, 2026, 12, 1, 0, 5)
	e.run(t)
	inv := byRef(t, e.invoices(t, treebill.InvoiceQuery{IssuerID: "1"}), "treebill:1:2:2026-11:SAR")
	if l := inv.Lines[0]; l.Description != "Units — Unit-days 2026-11-01 – 2026-11-14" || l.Quantity != 56 {
		t.Errorf("line = %+v", l)
	}
	e.at(t, 2027, 1, 1, 0, 5)
	if r := e.run(t); r.Invoices != 0 {
		t.Errorf("billed an ended agreement again: %+v", r)
	}
	if n := len(e.invoices(t, treebill.InvoiceQuery{IssuerID: "1"})); n != 1 {
		t.Errorf("invoices = %d", n)
	}
}

func TestRunDueEndsAgreementWhenDatePasses(t *testing.T) {
	e := newRunEnv(t, &fakeMeter{daily: fixed(4)})
	end := d(2026, 12, 20)
	a := e.unitDays(t, d(2026, 11, 1), &end)
	e.at(t, 2026, 12, 21, 12, 0)
	e.run(t)
	if got, _ := e.b.Agreement(context.Background(), a.ID); got.Status != treebill.StatusEnded {
		t.Errorf("status = %s", got.Status)
	}
}

func TestEmptyMonthIsRecordedAndNotRecomputed(t *testing.T) {
	e := newRunEnv(t, &fakeMeter{daily: fixed(0)})
	e.unitDays(t, d(2026, 11, 1), nil)
	e.at(t, 2026, 12, 1, 0, 5)
	if r := e.run(t); r.Invoices != 0 || len(r.Errors) != 0 {
		t.Fatalf("res = %+v", r)
	}
	if len(e.meter.calls) != 1 {
		t.Fatalf("meter calls = %v", e.meter.calls)
	}
	e.clock.add(time.Hour)
	e.run(t)
	if len(e.meter.calls) != 1 {
		t.Errorf("an empty month was computed again: %v", e.meter.calls)
	}
	if n := len(e.invoices(t, treebill.InvoiceQuery{IssuerID: "1"})); n != 0 {
		t.Errorf("invoices = %d", n)
	}
}

func TestNilMeterIsAnErrorForThatPairOnly(t *testing.T) {
	e := newRunEnv(t, nil)
	e.at(t, 2026, 11, 10, 12, 0)
	e.profile(t, "1")
	ctx := context.Background()
	if _, err := e.b.CreateAgreement(ctx, treebill.Agreement{IssuerID: "1", PayerID: "2", Name: "U", Kind: treebill.KindUnitDays, DailyRate: 50, Start: d(2026, 11, 1)}); err != nil {
		t.Fatal(err)
	}
	// payer 3's parent is 2, so give issuer 2 a profile and a fixed fee for 3
	e.profile(t, "2")
	if _, err := e.b.CreateAgreement(ctx, treebill.Agreement{IssuerID: "2", PayerID: "3", Name: "F", Kind: treebill.KindFixed, Amount: 900,
		Interval: treebill.IntervalMonthly, Start: d(2026, 11, 1)}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.b.AddCharge(ctx, treebill.Charge{IssuerID: "2", PayerID: "3", Description: "Setup", Amount: 100, Ref: "x"}); err != nil {
		t.Fatal(err)
	}
	e.at(t, 2026, 12, 1, 0, 5)
	res := e.run(t)
	if len(res.Errors) != 1 {
		t.Fatalf("errors = %v", res.Errors)
	}
	if res.Invoices != 3 { // issuer 2: Nov period + Dec period + monthly charge invoice
		t.Errorf("invoices = %d", res.Invoices)
	}
	if n := len(e.invoices(t, treebill.InvoiceQuery{IssuerID: "1"})); n != 0 {
		t.Errorf("issuer 1 invoices = %d", n)
	}
	// a failed month is not recorded as empty: the next run reports it again
	if r := e.run(t); len(r.Errors) != 1 {
		t.Errorf("second run errors = %v", r.Errors)
	}
}

func TestRunDueSyncsRaiseChargesAndDropsThemAtRenewal(t *testing.T) {
	e := newRunEnv(t, nil)
	ctx := context.Background()
	a := e.block(t, d(2026, 12, 1), treebill.IntervalMonthly, 3000, treebill.OverageBlock)
	e.fs.failCharges = true
	if _, err := e.b.ChangeUnits(ctx, a.ID, 15, "ops"); err == nil {
		t.Fatal("charge failure not reported")
	}
	e.fs.failCharges = false
	e.run(t)
	if cs, _, _ := e.b.Charges(ctx, treebill.ChargeQuery{IssuerID: "1"}); len(cs) != 1 {
		t.Fatalf("charges after run = %d", len(cs))
	}
	if got, _ := e.b.Agreement(ctx, a.ID); len(got.Raises) != 1 {
		t.Fatalf("raises dropped too early: %+v", got.Raises)
	}
	e.at(t, 2027, 1, 1, 0, 5)
	e.run(t)
	if got, _ := e.b.Agreement(ctx, a.ID); len(got.Raises) != 0 || got.Units != 15 {
		t.Errorf("after renewal: units %d raises %+v", got.Units, got.Raises)
	}
	inv := byRef(t, e.invoices(t, treebill.InvoiceQuery{IssuerID: "1"}), "treebill:period:"+a.ID+":2027-01-01")
	if inv.Lines[0].Quantity != 15 {
		t.Errorf("renewal quantity = %d", inv.Lines[0].Quantity)
	}
}

func TestEndedBeforeFirstRunStillInvoicesItsPeriod(t *testing.T) {
	e := newRunEnv(t, nil)
	a := e.block(t, d(2026, 12, 1), treebill.IntervalMonthly, 3000, treebill.OverageBlock)
	if _, err := e.b.EndAgreement(context.Background(), a.ID, d(2026, 12, 11), "ops"); err != nil {
		t.Fatal(err)
	}
	res := e.run(t)
	if res.Invoices != 1 || res.Periods != 0 || len(res.Errors) != 0 {
		t.Fatalf("res = %+v", res)
	}
	inv := byRef(t, e.invoices(t, treebill.InvoiceQuery{IssuerID: "1"}), "treebill:period:"+a.ID+":2026-12-01")
	if inv.Lines[0].Description != "Block — 10 units, 2026-12-01 – 2026-12-31" {
		t.Errorf("description = %q", inv.Lines[0].Description)
	}
	e.at(t, 2027, 2, 1, 0, 5) // an ended agreement never rolls
	if r := e.run(t); r.Invoices != 0 || r.Periods != 0 {
		t.Errorf("later run = %+v", r)
	}
}
