package treebill_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/golaravel/gofilament-saas/treebill"
	"github.com/golaravel/golaravel/pkg/invoice"
)

func TestCreateAgreementRefusesStartBeforeTheIssuersMonth(t *testing.T) {
	e := newEnv(t)
	e.profile(t, "1") // Asia/Riyadh
	ctx := context.Background()
	mk := func(start treebill.Date) error {
		_, err := e.b.CreateAgreement(ctx, treebill.Agreement{IssuerID: "1", PayerID: "2", Name: "F", Kind: treebill.KindFixed,
			Amount: 100, Interval: treebill.IntervalMonthly, Start: start})
		return err
	}
	err := mk(d(2026, 11, 30))
	if !errors.Is(err, treebill.ErrInvalid) || !strings.Contains(err.Error(), "2026-12-01") {
		t.Fatalf("Nov 30 start: err = %v, want ErrInvalid naming 2026-12-01", err)
	}
	if err := mk(d(2026, 12, 1)); err != nil {
		t.Fatalf("Dec 1 start: %v", err)
	}
	// 21:05 UTC on Nov 30 is already Dec 1 in Riyadh: November is closed there.
	e.clock.set(time.Date(2026, 11, 30, 21, 5, 0, 0, time.UTC))
	if err := mk(d(2026, 11, 30)); !errors.Is(err, treebill.ErrInvalid) {
		t.Errorf("Nov 30 start on Dec 1 in the issuer's zone: err = %v", err)
	}
}

func TestRunDueSkipsWhileAnotherRunHoldsTheLease(t *testing.T) {
	e := newRunEnv(t, nil)
	e.profile(t, "1")
	ctx := context.Background()
	if _, err := e.b.CreateAgreement(ctx, treebill.Agreement{IssuerID: "1", PayerID: "2", Name: "Fee", Kind: treebill.KindFixed,
		Amount: 5000, Interval: treebill.IntervalMonthly, Start: d(2026, 12, 1)}); err != nil {
		t.Fatal(err)
	}
	var inner treebill.RunResult
	nested := false
	e.hook = func(ctx context.Context, _ *invoice.Invoice) error {
		if !nested {
			nested = true
			var err error
			if inner, err = e.b.RunDue(ctx); err != nil {
				t.Errorf("inner RunDue: %v", err)
			}
		}
		return nil
	}
	outer := e.run(t)
	if !inner.Skipped || inner.Invoices != 0 || inner.Periods != 0 || len(inner.Errors) != 0 {
		t.Errorf("inner run = %+v, want skipped and empty", inner)
	}
	if outer.Skipped || outer.Invoices != 1 {
		t.Errorf("outer run = %+v", outer)
	}
	if n := len(e.invoices(t, treebill.InvoiceQuery{IssuerID: "1"})); n != 1 {
		t.Errorf("invoices = %d, want 1", n)
	}
	// released at the end: the next run goes ahead
	if r := e.run(t); r.Skipped {
		t.Errorf("a later run was skipped: %+v", r)
	}
}

func TestRunDueTakesOverAnExpiredLease(t *testing.T) {
	e := newRunEnv(t, nil)
	e.fs.failUpdateKind = "tree_lease" // the first holder never releases: it crashed
	e.run(t)
	e.fs.failUpdateKind = ""
	e.clock.add(29 * time.Minute)
	if r := e.run(t); !r.Skipped {
		t.Fatalf("a run within the lease went ahead: %+v", r)
	}
	e.clock.add(2 * time.Minute) // 31 minutes: expired
	if r := e.run(t); r.Skipped {
		t.Fatalf("an expired lease was not taken over: %+v", r)
	}
	if r := e.run(t); r.Skipped {
		t.Errorf("the taken-over lease was not released: %+v", r)
	}
}

func TestHasOpenBilling(t *testing.T) {
	e := newStEnv(t) // 1 > 2 > 3 > 4
	ctx := context.Background()
	has := func(tenant string) bool {
		t.Helper()
		ok, err := e.b.HasOpenBilling(ctx, tenant)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	for _, tn := range []string{"1", "2", "3", "4"} {
		if has(tn) {
			t.Errorf("%s has open billing with nothing", tn)
		}
	}
	a := e.block(t, "3", 5, treebill.OverageBlock, d(2026, 12, 1), nil) // 2 bills 3
	if !has("2") || !has("3") {
		t.Errorf("active agreement: issuer %v, payer %v", has("2"), has("3"))
	}
	if has("1") || has("4") {
		t.Error("an agreement counted for an account outside it")
	}
	if _, err := e.b.EndAgreement(ctx, a.ID, d(2026, 12, 11), "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.b.RunDue(ctx); err != nil {
		t.Fatal(err)
	}
	// the run invoiced the block's period: still open for both
	invs, _, _ := e.b.Invoices(ctx, treebill.InvoiceQuery{IssuerID: "2"})
	for _, inv := range invs {
		if inv.Status == invoice.Open {
			if !has("2") || !has("3") {
				t.Errorf("open invoice: issuer %v, payer %v", has("2"), has("3"))
			}
			if _, err := e.inv.Void(ctx, inv.ID, "test"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if has("2") || has("3") {
		t.Errorf("ended agreement, void invoices: issuer %v, payer %v", has("2"), has("3"))
	}
	inv := e.owe(t, "1", "2", d(2026, 12, 20)) // an open invoice of 1 to 2
	if !has("1") || !has("2") {
		t.Errorf("open invoice: issuer %v, payer %v", has("1"), has("2"))
	}
	if _, err := e.inv.RecordPayment(ctx, inv.ID, invoice.PaymentRecord{Ref: "p1", Amount: inv.AmountDue, At: e.clock.now()}); err != nil {
		t.Fatal(err)
	}
	if has("1") || has("2") {
		t.Error("a paid invoice counted as open")
	}
}

func TestCanMoveInsideABlockedAccountIsAllowed(t *testing.T) {
	e := newMoveEnv(t)                  // 1 > 2 > 3 > {4, 5}; 6 under 1
	e.owe(t, "2", "3", d(2026, 11, 20)) // 3, the fleet, is blocked
	e.setNow(2026, 12, 11)
	if s, _ := e.b.EffectiveStanding(context.Background(), "4"); !s.Level.Cascades() || s.Cause != "3" {
		t.Fatalf("standing of 4 = %+v", s)
	}
	if err := e.b.CanMove(context.Background(), "4", "5", 1); err != nil {
		t.Errorf("move between the blocked fleet's own branches: %v", err)
	}
	if err := e.b.CanMove(context.Background(), "3", "4", 1); err != nil {
		t.Errorf("move from the blocked fleet into its branch: %v", err)
	}
	var ae *treebill.ActivationError
	if err := e.b.CanMove(context.Background(), "6", "4", 1); !errors.As(err, &ae) || ae.Reason != "standing" || ae.Account != "3" {
		t.Errorf("move into the blocked fleet from outside: %#v", err)
	}
}
