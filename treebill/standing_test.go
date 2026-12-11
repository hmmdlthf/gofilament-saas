package treebill_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/gofilament-saas/treebill"
	"github.com/golaravel/golaravel/pkg/events"
	"github.com/golaravel/golaravel/pkg/invoice"
	"github.com/golaravel/golaravel/pkg/storage"
)

// activeMeter reports a fixed ActiveUnits per tenant.
type activeMeter struct{ active map[string]int }

func (m activeMeter) DailyUnits(context.Context, string, treebill.Date, treebill.Date, *time.Location) ([]int, error) {
	return nil, nil
}
func (m activeMeter) ActiveUnits(_ context.Context, t string) (int, error) { return m.active[t], nil }

type stEnv struct {
	*env
	ev     *events.Dispatcher
	fired  map[string][]any
	active map[string]int
}

// newStEnv builds the tree 1 <- 2 <- 3 <- 4 with profiles for 1, 2 and 3.
func newStEnv(t *testing.T) *stEnv {
	t.Helper()
	return newStEnvTree(t, fakeTree{"2": "1", "3": "2", "4": "3"})
}

// newStEnvTree is newStEnv over another tree (child -> parent).
func newStEnvTree(t *testing.T, tree fakeTree) *stEnv {
	t.Helper()
	e := &stEnv{ev: events.NewDispatcher(), fired: map[string][]any{}, active: map[string]int{}}
	clk := &clock{t: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)}
	inv := invoice.New(invoice.Options{Now: clk.now, Events: e.ev})
	disk := "treebill-test-" + t.Name()
	storage.RegisterDisk(disk, storage.NewMemoryDriver())
	b, err := treebill.New(treebill.Options{Store: partners.NewMemoryStore(), Invoices: inv, Meter: activeMeter{e.active},
		Tree: tree, Now: clk.now, Events: e.ev, Files: disk})
	if err != nil {
		t.Fatal(err)
	}
	e.env = &env{b: b, inv: inv, clock: clk}
	for _, name := range []string{treebill.EventStandingChanged, treebill.EventInvoiceIssued, treebill.EventProofSubmitted,
		treebill.EventProofAccepted, treebill.EventProofRejected} {
		e.ev.Listen(name, func(p any) error { e.fired[name] = append(e.fired[name], p); return nil })
	}
	for _, tn := range []string{"1", "2", "3"} {
		e.profile(t, tn)
	}
	return e
}

// setNow sets the clock to noon UTC of a date (the same day in Riyadh).
func (e *stEnv) setNow(y int, m time.Month, day int) {
	e.clock.set(time.Date(y, m, day, 9, 0, 0, 0, time.UTC))
}

// owe issues an open invoice of issuer to payer whose due date is `due`
// (payment terms are 14 days), then leaves the clock at `due`.
func (e *stEnv) owe(t *testing.T, issuer, payer string, due treebill.Date) *invoice.Invoice {
	t.Helper()
	ctx := context.Background()
	e.setNow(due.Year, due.Month, due.Day)
	e.clock.add(-14 * 24 * time.Hour)
	draft, err := e.inv.CreateDraft(ctx, invoice.Invoice{IssuerID: "iss_tree_" + issuer, Currency: "SAR",
		Customer: invoice.Party{ID: payer, Name: "Tenant " + payer},
		Lines:    []invoice.Line{{Description: "Units", Quantity: 1, UnitAmount: 10000}},
		Meta:     map[string]string{treebill.MetaIssuer: issuer, treebill.MetaPayer: payer, treebill.MetaKind: "monthly"}})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := e.inv.Finalize(ctx, draft.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.setNow(due.Year, due.Month, due.Day)
	return inv
}

func (e *stEnv) level(t *testing.T, tenant string) treebill.Standing {
	t.Helper()
	s, err := e.b.Standing(context.Background(), tenant)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (e *stEnv) pay(t *testing.T, id string) {
	t.Helper()
	inv, err := e.inv.Invoice(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.inv.RecordPayment(context.Background(), id, invoice.PaymentRecord{Ref: "x", Amount: inv.AmountDue}); err != nil {
		t.Fatal(err)
	}
}

func TestStandingLevels(t *testing.T) {
	e := newStEnv(t)
	due := d(2026, 12, 1)
	inv := e.owe(t, "1", "2", due)
	if !inv.DueAt.Equal(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("due at %v", inv.DueAt)
	}
	for _, c := range []struct {
		day   int
		level treebill.Level
		days  int
	}{{1, treebill.LevelOK, 0}, {2, treebill.LevelWarning, 1}, {14, treebill.LevelWarning, 13}, {15, treebill.LevelBlocked, 14},
		{30, treebill.LevelBlocked, 29}, {31, treebill.LevelSuspended, 30}} {
		e.setNow(2026, 12, c.day)
		s := e.level(t, "2")
		if s.Level != c.level || (c.level != treebill.LevelOK && (s.DaysOverdue != c.days || s.InvoiceID != inv.ID || s.Number != inv.Number)) {
			t.Errorf("Dec %d: %+v, want %s (%d days)", c.day, s, c.level, c.days)
		}
	}
	e.pay(t, inv.ID)
	if s := e.level(t, "2"); s.Level != treebill.LevelOK {
		t.Errorf("paid: %+v", s)
	}
}

func TestStandingUsesIssuerTimeZone(t *testing.T) {
	e := newStEnv(t)
	e.owe(t, "1", "2", d(2026, 12, 1)) // due Dec 1 12:00 Riyadh... 09:00 UTC
	// 22:00 UTC on Dec 1 is already Dec 2 in Riyadh (UTC+3)
	e.clock.set(time.Date(2026, 12, 1, 22, 0, 0, 0, time.UTC))
	if s := e.level(t, "2"); s.Level != treebill.LevelWarning || s.DaysOverdue != 1 {
		t.Errorf("standing = %+v", s)
	}
}

func TestStandingOldestUnpaidWins(t *testing.T) {
	e := newStEnv(t)
	young := e.owe(t, "1", "2", d(2026, 12, 8))
	old := e.owe(t, "1", "2", d(2026, 11, 20))
	e.setNow(2026, 12, 11)
	s := e.level(t, "2")
	if s.Level != treebill.LevelBlocked || s.InvoiceID != old.ID || s.DaysOverdue != 21 {
		t.Fatalf("standing = %+v", s)
	}
	e.pay(t, old.ID)
	if s := e.level(t, "2"); s.Level != treebill.LevelWarning || s.InvoiceID != young.ID {
		t.Errorf("after paying the oldest: %+v", s)
	}
}

func TestStandingIgnoresForeignAndVoidInvoices(t *testing.T) {
	e := newStEnv(t)
	ctx := context.Background()
	// an invoice by another issuer id scheme, and a voided treebill invoice
	d1, _ := e.inv.SaveIssuer(ctx, &invoice.Issuer{ID: "other", Party: invoice.Party{Name: "Other"}, PaymentTermsDays: 1})
	e.setNow(2026, 10, 1)
	draft, _ := e.inv.CreateDraft(ctx, invoice.Invoice{IssuerID: d1.ID, Currency: "SAR", Customer: invoice.Party{ID: "2", Name: "x"},
		Lines: []invoice.Line{{Description: "x", Quantity: 1, UnitAmount: 100}}})
	if _, err := e.inv.Finalize(ctx, draft.ID); err != nil {
		t.Fatal(err)
	}
	v := e.owe(t, "1", "2", d(2026, 10, 15))
	if _, err := e.inv.Void(ctx, v.ID, "oops"); err != nil {
		t.Fatal(err)
	}
	e.setNow(2026, 12, 11)
	if s := e.level(t, "2"); s.Level != treebill.LevelOK {
		t.Errorf("standing = %+v", s)
	}
}

func TestPendingProofCapsAtWarning(t *testing.T) {
	e := newStEnv(t)
	ctx := context.Background()
	inv := e.owe(t, "1", "2", d(2026, 11, 1))
	e.setNow(2026, 12, 11) // 40 days overdue
	if s := e.level(t, "2"); s.Level != treebill.LevelSuspended || s.DaysOverdue != 40 {
		t.Fatalf("before: %+v", s)
	}
	p, err := e.b.SubmitProof(ctx, inv.ID, "2", bytesReader(pdfBytes), "t.pdf", "application/pdf", 0, 0, "ref", "u")
	if err != nil {
		t.Fatal(err)
	}
	if s := e.level(t, "2"); s.Level != treebill.LevelWarning || s.DaysOverdue != 40 {
		t.Errorf("pending: %+v", s)
	}
	if _, err := e.b.RejectProof(ctx, p.ID, "unreadable", "rev"); err != nil {
		t.Fatal(err)
	}
	if s := e.level(t, "2"); s.Level != treebill.LevelSuspended {
		t.Errorf("rejected: %+v", s)
	}
}

func TestEffectiveStandingCascades(t *testing.T) {
	e := newStEnv(t)
	ctx := context.Background()
	e.owe(t, "1", "2", d(2026, 11, 1)) // 2 owes 1, 40 days
	e.setNow(2026, 12, 11)
	s, err := e.b.EffectiveStanding(ctx, "4")
	if err != nil {
		t.Fatal(err)
	}
	if s.Level != treebill.LevelSuspended || s.Cause != "2" || s.TenantID != "4" {
		t.Errorf("effective = %+v", s)
	}
	if own := e.level(t, "4"); own.Level != treebill.LevelOK {
		t.Errorf("own = %+v", own)
	}

	e2 := newStEnv(t)
	e2.owe(t, "1", "2", d(2026, 12, 8)) // 3 days: warning only
	e2.setNow(2026, 12, 11)
	if s, _ := e2.b.EffectiveStanding(ctx, "4"); s.Level != treebill.LevelOK {
		t.Errorf("warning must not cascade: %+v", s)
	}
	if s, _ := e2.b.EffectiveStanding(ctx, "2"); s.Level != treebill.LevelWarning || s.Cause != "2" {
		t.Errorf("own warning: %+v", s)
	}
}

func TestEffectiveStandingWorstWins(t *testing.T) {
	e := newStEnv(t)
	e.owe(t, "1", "2", d(2026, 11, 1))  // 2: suspended
	e.owe(t, "2", "3", d(2026, 11, 25)) // 3: blocked (16 days)
	e.setNow(2026, 12, 11)
	s, _ := e.b.EffectiveStanding(context.Background(), "4")
	if s.Level != treebill.LevelSuspended || s.Cause != "2" {
		t.Errorf("effective = %+v", s)
	}
	s, _ = e.b.EffectiveStanding(context.Background(), "3")
	if s.Level != treebill.LevelSuspended || s.Cause != "2" {
		t.Errorf("3 effective = %+v", s)
	}
}

func (e *stEnv) block(t *testing.T, payer string, units int, ov treebill.Overage, start treebill.Date, end *treebill.Date) *treebill.Agreement {
	t.Helper()
	issuer := map[string]string{"2": "1", "3": "2", "5": "3"}[payer]
	a := treebill.Agreement{IssuerID: issuer, PayerID: payer, Name: "Block", Kind: treebill.KindUnitBlock, Units: units, UnitPrice: 100,
		Interval: treebill.IntervalMonthly, Overage: ov, Start: start, End: end}
	if ov == treebill.OverageBill {
		a.DailyRate = 5
	}
	got, err := e.createAgreement(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestCanActivateBlockUpTheTree(t *testing.T) {
	e := newStEnv(t)
	ctx := context.Background()
	e.block(t, "2", 5, treebill.OverageBlock, d(2026, 12, 1), nil)
	e.active["2"] = 5
	err := e.b.CanActivate(ctx, "4", 1)
	var ae *treebill.ActivationError
	if !errors.As(err, &ae) || ae.Reason != "block_full" || ae.Account != "2" || ae.Units != 5 || ae.Active != 5 {
		t.Fatalf("err = %#v", err)
	}
	if ae.Error() == "" {
		t.Error("empty message")
	}
	if err := e.b.CanActivate(ctx, "4", 0); err != nil {
		t.Errorf("adding none: %v", err)
	}
	e.active["2"] = 4
	if err := e.b.CanActivate(ctx, "4", 1); err != nil {
		t.Errorf("room for one: %v", err)
	}
	if err := e.b.CanActivate(ctx, "4", 2); err == nil {
		t.Error("room for one, asked two")
	}
}

func TestCanActivateOverageBillAndEndedBlock(t *testing.T) {
	e := newStEnv(t)
	ctx := context.Background()
	e.block(t, "2", 5, treebill.OverageBill, d(2026, 12, 1), nil)
	e.active["2"] = 5
	if err := e.b.CanActivate(ctx, "4", 1); err != nil {
		t.Errorf("bill overage: %v", err)
	}

	e2 := newStEnv(t)
	end := d(2026, 12, 11) // End <= today does not count
	e2.block(t, "2", 5, treebill.OverageBlock, d(2026, 11, 1), &end)
	e2.active["2"] = 5
	if err := e2.b.CanActivate(ctx, "4", 1); err != nil {
		t.Errorf("ended block: %v", err)
	}
	end2 := d(2026, 12, 12)
	e3 := newStEnv(t)
	e3.block(t, "2", 5, treebill.OverageBlock, d(2026, 11, 1), &end2)
	e3.active["2"] = 5
	if err := e3.b.CanActivate(ctx, "4", 1); err == nil {
		t.Error("a block ending tomorrow still counts")
	}
}

func TestCanActivateOwnBlocksFirst(t *testing.T) {
	e := newStEnv(t)
	e.block(t, "2", 5, treebill.OverageBlock, d(2026, 12, 1), nil)
	e.block(t, "3", 2, treebill.OverageBlock, d(2026, 12, 1), nil)
	e.active["2"], e.active["3"] = 9, 2
	var ae *treebill.ActivationError
	if err := e.b.CanActivate(context.Background(), "3", 1); !errors.As(err, &ae) || ae.Account != "3" {
		t.Errorf("err = %#v", err)
	}
	if err := e.b.CanActivate(context.Background(), "4", 1); !errors.As(err, &ae) || ae.Account != "3" {
		t.Errorf("nearest first: %#v", err)
	}
}

func TestCanActivateNilMeterWithBlockIsAnError(t *testing.T) {
	e := newEnv(t) // no Meter
	e.profile(t, "1")
	if _, err := e.createAgreement(context.Background(), treebill.Agreement{IssuerID: "1", PayerID: "2", Kind: treebill.KindUnitBlock,
		Units: 5, UnitPrice: 1, Interval: treebill.IntervalMonthly, Overage: treebill.OverageBlock}); err != nil {
		t.Fatal(err)
	}
	err := e.b.CanActivate(context.Background(), "3", 1)
	var ae *treebill.ActivationError
	if err == nil || errors.As(err, &ae) {
		t.Errorf("err = %v", err)
	}
	if err := e.b.CanActivate(context.Background(), "1", 1); err != nil { // no block above the root
		t.Errorf("root: %v", err)
	}
}

func TestCanActivateRefusedWhenBlocked(t *testing.T) {
	e := newStEnv(t)
	e.owe(t, "1", "2", d(2026, 11, 20)) // 21 days: blocked
	e.setNow(2026, 12, 11)
	var ae *treebill.ActivationError
	err := e.b.CanActivate(context.Background(), "4", 1)
	if !errors.As(err, &ae) || ae.Reason != "standing" || ae.Account != "2" || ae.Standing == nil || ae.Standing.Level != treebill.LevelBlocked {
		t.Fatalf("err = %#v", err)
	}
	if err := e.b.CanActivate(context.Background(), "1", 1); err != nil {
		t.Errorf("the issuer is unaffected: %v", err)
	}
}

func TestRunDueStoresStandingAndFiresOnChange(t *testing.T) {
	e := newStEnv(t)
	ctx := context.Background()
	inv := e.owe(t, "1", "2", d(2026, 12, 1))
	run := func() treebill.RunResult {
		res, err := e.b.RunDue(ctx)
		if err != nil || len(res.Errors) != 0 {
			t.Fatalf("run: %v %+v", err, res)
		}
		return res
	}
	run()
	if n := len(e.fired[treebill.EventStandingChanged]); n != 0 {
		t.Fatalf("ok -> ok fired %d", n)
	}
	e.setNow(2026, 12, 2)
	run()
	run() // a second run changes nothing
	ev := e.fired[treebill.EventStandingChanged]
	if len(ev) != 1 {
		t.Fatalf("events = %d", len(ev))
	}
	if se := ev[0].(treebill.StandingEvent); se.TenantID != "2" || se.From != treebill.LevelOK || se.To != treebill.LevelWarning {
		t.Errorf("event = %+v", se)
	}
	e.setNow(2026, 12, 20)
	run()
	if n := len(e.fired[treebill.EventStandingChanged]); n != 2 {
		t.Fatalf("events = %d", n)
	}
	e.pay(t, inv.ID)
	run() // fully paid: back to ok
	ev = e.fired[treebill.EventStandingChanged]
	if len(ev) != 3 {
		t.Fatalf("events = %d", len(ev))
	}
	if se := ev[2].(treebill.StandingEvent); se.From != treebill.LevelBlocked || se.To != treebill.LevelOK {
		t.Errorf("event = %+v", se)
	}
	run()
	if n := len(e.fired[treebill.EventStandingChanged]); n != 3 {
		t.Errorf("events after settling = %d", n)
	}
}

func TestTokenProofDoesNotCapStanding(t *testing.T) {
	e := newStEnv(t)
	ctx := context.Background()
	inv := e.owe(t, "1", "2", d(2026, 11, 1))
	e.setNow(2026, 12, 11) // 40 days
	if _, err := e.b.SubmitProof(ctx, inv.ID, "2", bytesReader(pngBytes), "a.png", "image/png", 0, 1, "", "u"); err != nil {
		t.Fatal(err)
	}
	if s := e.level(t, "2"); s.Level != treebill.LevelSuspended {
		t.Errorf("token proof: %+v", s)
	}
	// a second proof that makes the pending sum cover what is due caps it
	if _, err := e.b.SubmitProof(ctx, inv.ID, "2", bytesReader(pngBytes), "b.png", "image/png", 0, inv.AmountDue-1, "", "u"); err != nil {
		t.Fatal(err)
	}
	if s := e.level(t, "2"); s.Level != treebill.LevelWarning {
		t.Errorf("two proofs covering the amount: %+v", s)
	}
}

func TestFullProofCapsStanding(t *testing.T) {
	e := newStEnv(t)
	inv := e.owe(t, "1", "2", d(2026, 11, 1))
	e.setNow(2026, 12, 11)
	if _, err := e.b.SubmitProof(context.Background(), inv.ID, "2", bytesReader(pngBytes), "a.png", "image/png", 0, 0, "", "u"); err != nil {
		t.Fatal(err)
	}
	if s := e.level(t, "2"); s.Level != treebill.LevelWarning {
		t.Errorf("full proof: %+v", s)
	}
}

func TestOtherPayersInvoiceDoesNotAffect(t *testing.T) {
	e := newStEnv(t)
	e.owe(t, "2", "3", d(2026, 11, 1))
	e.setNow(2026, 12, 11)
	if s := e.level(t, "2"); s.Level != treebill.LevelOK {
		t.Errorf("payer 2: %+v", s)
	}
	if s := e.level(t, "3"); s.Level != treebill.LevelSuspended {
		t.Errorf("payer 3: %+v", s)
	}
}

func TestTwoIssuersWithDifferentRules(t *testing.T) {
	e := newStEnv(t)
	ctx := context.Background()
	p := validProfile("3")
	p.Rules = treebill.Rules{WarnDays: 1, BlockDays: 3, SuspendDays: 5}
	p.TimeZone = "Pacific/Auckland"
	if _, err := e.b.SaveProfile(ctx, p); err != nil {
		t.Fatal(err)
	}
	// payer 4 owes lax issuer 1 (rules 1/14/30) an older invoice and strict
	// issuer 3 (rules 1/3/5) a younger one; the strict one is the worse.
	lax := e.owe(t, "1", "4", d(2026, 12, 1))    // 10 days: warning
	strict := e.owe(t, "3", "4", d(2026, 12, 8)) // 3 days: blocked
	e.setNow(2026, 12, 11)
	s := e.level(t, "4")
	if s.Level != treebill.LevelBlocked || s.InvoiceID != strict.ID || s.DaysOverdue != 3 {
		t.Fatalf("standing = %+v (lax %s, strict %s)", s, lax.ID, strict.ID)
	}
	// once the strict invoice is paid, the lax one sets the level
	e.pay(t, strict.ID)
	if s := e.level(t, "4"); s.Level != treebill.LevelWarning || s.InvoiceID != lax.ID || s.DaysOverdue != 10 {
		t.Errorf("after paying strict: %+v", s)
	}
}

func TestIssuerWithoutProfileUsesDefaults(t *testing.T) {
	e := newStEnv(t)
	ctx := context.Background()
	d0, err := e.inv.SaveIssuer(ctx, &invoice.Issuer{ID: "iss_tree_9", Party: invoice.Party{Name: "Nine"}, PaymentTermsDays: 14})
	if err != nil {
		t.Fatal(err)
	}
	e.setNow(2026, 11, 1)
	draft, _ := e.inv.CreateDraft(ctx, invoice.Invoice{IssuerID: d0.ID, Currency: "SAR", Customer: invoice.Party{ID: "2", Name: "x"},
		Lines: []invoice.Line{{Description: "x", Quantity: 1, UnitAmount: 100}}})
	if _, err := e.inv.Finalize(ctx, draft.ID); err != nil {
		t.Fatal(err)
	}
	e.setNow(2026, 12, 11) // due Nov 15: 26 days
	if s := e.level(t, "2"); s.Level != treebill.LevelBlocked {
		t.Errorf("standing = %+v", s)
	}
}

// CanMove: 1 > 2 > 3 > {4, 5}, and 6 under 1 (outside 2's block).
func newMoveEnv(t *testing.T) *stEnv {
	return newStEnvTree(t, fakeTree{"2": "1", "3": "2", "4": "3", "5": "3", "6": "1"})
}

func TestCanMoveInsideTheSameFullBlockIsAllowed(t *testing.T) {
	e := newMoveEnv(t)
	e.block(t, "2", 5, treebill.OverageBlock, d(2026, 12, 1), nil)
	e.active["2"] = 5
	ctx := context.Background()
	if err := e.b.CanMove(ctx, "4", "5", 1); err != nil {
		t.Errorf("move between fleets under the same full block: %v", err)
	}
	if err := e.b.CanMove(ctx, "4", "3", 1); err != nil {
		t.Errorf("move up into an ancestor: %v", err)
	}
	// An empty from is an activation.
	var ae *treebill.ActivationError
	if err := e.b.CanMove(ctx, "", "5", 1); !errors.As(err, &ae) || ae.Reason != "block_full" || ae.Account != "2" {
		t.Errorf("empty from: %#v", err)
	}
}

func TestCanMoveFromOutsideIntoFullBlockIsRefused(t *testing.T) {
	e := newMoveEnv(t)
	e.block(t, "2", 5, treebill.OverageBlock, d(2026, 12, 1), nil)
	e.active["2"] = 5
	var ae *treebill.ActivationError
	if err := e.b.CanMove(context.Background(), "6", "4", 1); !errors.As(err, &ae) || ae.Reason != "block_full" || ae.Account != "2" || ae.Units != 5 || ae.Active != 5 {
		t.Fatalf("err = %#v", err)
	}
	e.active["2"] = 4
	if err := e.b.CanMove(context.Background(), "6", "4", 1); err != nil {
		t.Errorf("room for one: %v", err)
	}
}

func TestCanMoveIntoFleetWithItsOwnFullBlockIsRefused(t *testing.T) {
	e := newMoveEnv(t)
	e.block(t, "2", 9, treebill.OverageBlock, d(2026, 12, 1), nil)
	e.block(t, "5", 1, treebill.OverageBlock, d(2026, 12, 1), nil)
	e.active["2"], e.active["5"] = 3, 1
	var ae *treebill.ActivationError
	if err := e.b.CanMove(context.Background(), "4", "5", 1); !errors.As(err, &ae) || ae.Account != "5" {
		t.Fatalf("err = %#v", err)
	}
}

func TestCanMoveAppliesStanding(t *testing.T) {
	e := newMoveEnv(t)
	e.owe(t, "1", "2", d(2026, 11, 1)) // 2 suspended
	e.setNow(2026, 12, 11)
	var ae *treebill.ActivationError
	// into 2's subtree from outside it (6 is under 1): refused
	if err := e.b.CanMove(context.Background(), "6", "4", 1); !errors.As(err, &ae) || ae.Reason != "standing" || ae.Account != "2" {
		t.Fatalf("err = %#v", err)
	}
}
