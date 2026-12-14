package saas_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/golaravel/pkg/invoice"
)

func TestPriceSetupFee(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	plan, _ := e.b.SavePlan(ctx, &saas.Plan{Key: "setup", Name: "Setup", Public: true})
	p, err := e.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 1000, SetupFee: 2500000,
		Collection: saas.CollectInvoice})
	if err != nil || p.SetupFee != 2500000 {
		t.Fatalf("create with a setup fee: %v %+v", err, p)
	}
	if p, err = e.b.SetPriceSetupFee(ctx, p.ID, 3000000); err != nil || p.SetupFee != 3000000 {
		t.Fatalf("change the setup fee: %v %+v", err, p)
	}
	if got, _ := e.b.Price(ctx, p.ID); got.SetupFee != 3000000 {
		t.Fatalf("stored setup fee = %d", got.SetupFee)
	}
	if _, err := e.b.SetPriceSetupFee(ctx, p.ID, -1); !errors.Is(err, saas.ErrInvalid) {
		t.Fatalf("negative fee: %v", err)
	}
	if _, err := e.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 1000, SetupFee: -5,
		Collection: saas.CollectInvoice}); !errors.Is(err, saas.ErrInvalid) {
		t.Fatalf("negative fee at create: %v", err)
	}
	if _, err := e.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 1000, SetupFee: 500,
		Collection: saas.CollectGateway}); !errors.Is(err, saas.ErrInvalid) {
		t.Fatalf("gateway price with a setup fee: %v", err)
	}
	gw, err := e.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 1000, Collection: saas.CollectGateway})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.b.SetPriceSetupFee(ctx, gw.ID, 500); !errors.Is(err, saas.ErrInvalid) {
		t.Fatalf("setup fee on a gateway price: %v", err)
	}
}

// setupPrices are invoice-collected plans with setup fees: Standard
// (1000/month, 25000 setup), Pro (3000/month, 50000 setup) and a trial
// plan (2000/month, 40000 setup, 14 days).
func setupPrices(t *testing.T, e *env) (std, pro, trial *saas.Price) {
	t.Helper()
	ctx := context.Background()
	mk := func(key string, amount, fee int64, trialDays int) *saas.Price {
		plan, err := e.b.SavePlan(ctx, &saas.Plan{Key: key, Name: key, Public: true, TrialDays: trialDays})
		if err != nil {
			t.Fatal(err)
		}
		p, err := e.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: amount, SetupFee: fee,
			Collection: saas.CollectInvoice})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	return mk("std", 1000, 25000, 0), mk("pro2", 3000, 50000, 0), mk("tri", 2000, 40000, 14)
}

func setupLines(inv *invoice.Invoice) (setup int64, n int) {
	for _, l := range inv.Lines {
		if l.Meta["fee"] == saas.FeeSetup {
			setup += l.Amount
			n++
		}
	}
	return
}

func (e *env) payInvoice(t *testing.T, id string) {
	t.Helper()
	inv := e.invoice(t, id)
	if _, err := e.inv.RecordPayment(invoice.ForPlatform(context.Background()), id,
		invoice.PaymentRecord{Ref: "pay-" + id, Amount: inv.AmountDue}); err != nil {
		t.Fatal(err)
	}
}

func TestSetupFeeFirstInvoice(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	std, _, _ := setupPrices(t, e)
	s, err := e.b.Subscribe(ctx, e.customer(t, "a").ID, saas.SubscribeRequest{PriceID: std.ID})
	if err != nil {
		t.Fatal(err)
	}
	first := e.invoice(t, s.LatestInvoiceID)
	if fee, n := setupLines(first); fee != 25000 || n != 1 {
		t.Fatalf("first invoice setup = %d in %d lines: %+v", fee, n, first.Lines)
	}
	for _, l := range first.Lines {
		if l.Meta["fee"] == saas.FeeSetup && l.Description != "Setup fee" {
			t.Fatalf("setup line description %q", l.Description)
		}
		if l.Meta["fee"] != saas.FeeSetup && l.Meta["fee"] != saas.FeeRecurring {
			t.Fatalf("untagged line %+v", l)
		}
	}
	e.payInvoice(t, first.ID)
	e.clock.add(32 * 24 * time.Hour)
	if _, err := e.b.RunDue(ctx); err != nil {
		t.Fatal(err)
	}
	s = e.sub(t, s.ID)
	if s.LatestInvoiceID == first.ID {
		t.Fatal("no renewal invoice")
	}
	if fee, _ := setupLines(e.invoice(t, s.LatestInvoiceID)); fee != 0 {
		t.Fatalf("renewal charged setup %d", fee)
	}
}

func TestSetupFeeAfterTrial(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	_, _, trial := setupPrices(t, e)
	s, err := e.b.Subscribe(ctx, e.customer(t, "a").ID, saas.SubscribeRequest{PriceID: trial.ID})
	if err != nil || s.Status != saas.Trialing || s.LatestInvoiceID != "" {
		t.Fatalf("trial: %v %+v", err, s)
	}
	e.clock.add(15 * 24 * time.Hour)
	if _, err := e.b.RunDue(ctx); err != nil {
		t.Fatal(err)
	}
	s = e.sub(t, s.ID)
	if fee, _ := setupLines(e.invoice(t, s.LatestInvoiceID)); fee != 40000 {
		t.Fatalf("first invoice after the trial: setup %d", fee)
	}
}

func TestSetupFeeUpgradeDifference(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	std, pro, _ := setupPrices(t, e)
	s, _ := e.b.Subscribe(ctx, e.customer(t, "a").ID, saas.SubscribeRequest{PriceID: std.ID})
	e.payInvoice(t, s.LatestInvoiceID)
	first := s.LatestInvoiceID
	e.clock.add(5 * 24 * time.Hour)
	s, err := e.b.ChangePlan(ctx, s.ID, saas.ChangeRequest{PriceID: pro.ID})
	if err != nil || s.LatestInvoiceID == first {
		t.Fatalf("upgrade: %v", err)
	}
	if fee, n := setupLines(e.invoice(t, s.LatestInvoiceID)); fee != 25000 || n != 1 {
		t.Fatalf("upgrade setup = %d", fee)
	}
	e.payInvoice(t, s.LatestInvoiceID)
	up := s.LatestInvoiceID
	no := false
	s, err = e.b.ChangePlan(ctx, s.ID, saas.ChangeRequest{PriceID: std.ID, AtPeriodEnd: &no})
	if err != nil {
		t.Fatal(err)
	}
	if s.LatestInvoiceID != up {
		if fee, _ := setupLines(e.invoice(t, s.LatestInvoiceID)); fee != 0 {
			t.Fatalf("downgrade charged setup %d", fee)
		}
	}
	c, _ := e.b.Customer(ctx, s.CustomerID)
	if c.SetupCharged["USD"] != 50000 {
		t.Fatalf("setup charged = %d", c.SetupCharged["USD"])
	}
}

func TestSetupFeeResubscribeWindow(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	std, _, _ := setupPrices(t, e)
	c := e.customer(t, "a")
	s, _ := e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: std.ID})
	e.payInvoice(t, s.LatestInvoiceID)
	if _, err := e.b.Cancel(ctx, s.ID, false, "test"); err != nil {
		t.Fatal(err)
	}
	e.clock.add(60 * 24 * time.Hour)
	s, err := e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: std.ID})
	if err != nil {
		t.Fatal(err)
	}
	if fee, _ := setupLines(e.invoice(t, s.LatestInvoiceID)); fee != 0 {
		t.Fatalf("resubscribe after 2 months charged setup %d", fee)
	}
	e.payInvoice(t, s.LatestInvoiceID)
	if _, err := e.b.Cancel(ctx, s.ID, false, "test"); err != nil {
		t.Fatal(err)
	}
	e.clock.add(396 * 24 * time.Hour)
	s, err = e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: std.ID})
	if err != nil {
		t.Fatal(err)
	}
	if fee, _ := setupLines(e.invoice(t, s.LatestInvoiceID)); fee != 25000 {
		t.Fatalf("resubscribe after 13 months: setup %d", fee)
	}
}

func TestSetupFeeVoidedInvoice(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	std, _, _ := setupPrices(t, e)
	c := e.customer(t, "a")
	s, _ := e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: std.ID})
	if _, err := e.inv.Void(invoice.ForPlatform(ctx), s.LatestInvoiceID, "mistake"); err != nil {
		t.Fatal(err)
	}
	if c, _ = e.b.Customer(ctx, c.ID); c.SetupCharged["USD"] != 0 {
		t.Fatalf("voided invoice kept the setup fee: %d", c.SetupCharged["USD"])
	}
	if _, err := e.b.Cancel(ctx, s.ID, false, "voided"); err != nil {
		t.Fatal(err)
	}
	s, err := e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: std.ID})
	if err != nil {
		t.Fatal(err)
	}
	if fee, _ := setupLines(e.invoice(t, s.LatestInvoiceID)); fee != 25000 {
		t.Fatalf("next invoice after the void: setup %d", fee)
	}
}

func TestSetupFeeBilledToPartner(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	std, _, _ := setupPrices(t, e)
	c := e.customer(t, "a")
	s, err := e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: std.ID, BilledTo: "ptn_1"})
	if err != nil || s.LatestInvoiceID != "" {
		t.Fatalf("billed to a partner: %v %+v", err, s)
	}
	if c, _ = e.b.Customer(ctx, c.ID); len(c.SetupCharged) != 0 {
		t.Fatalf("setup recorded for a partner-billed subscription: %v", c.SetupCharged)
	}
}

func TestSetupFeeRaisedLater(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	std, _, _ := setupPrices(t, e)
	s, _ := e.b.Subscribe(ctx, e.customer(t, "a").ID, saas.SubscribeRequest{PriceID: std.ID})
	e.payInvoice(t, s.LatestInvoiceID)
	// a higher fee is for new customers: renewals don't charge the difference
	if _, err := e.b.SetPriceSetupFee(ctx, std.ID, 40000); err != nil {
		t.Fatal(err)
	}
	first := s.LatestInvoiceID
	e.clock.add(32 * 24 * time.Hour)
	if _, err := e.b.RunDue(ctx); err != nil {
		t.Fatal(err)
	}
	s = e.sub(t, s.ID)
	if s.LatestInvoiceID == first {
		t.Fatal("no renewal")
	}
	if fee, _ := setupLines(e.invoice(t, s.LatestInvoiceID)); fee != 0 {
		t.Fatalf("renewal charged a raised fee: %d", fee)
	}
}

func TestSetupFeeScheduledUpgrade(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	std, pro, _ := setupPrices(t, e)
	s, _ := e.b.Subscribe(ctx, e.customer(t, "a").ID, saas.SubscribeRequest{PriceID: std.ID})
	e.payInvoice(t, s.LatestInvoiceID)
	yes := true
	if _, err := e.b.ChangePlan(ctx, s.ID, saas.ChangeRequest{PriceID: pro.ID, AtPeriodEnd: &yes}); err != nil {
		t.Fatal(err)
	}
	e.clock.add(32 * 24 * time.Hour)
	if _, err := e.b.RunDue(ctx); err != nil {
		t.Fatal(err)
	}
	s = e.sub(t, s.ID)
	if s.PriceID != pro.ID {
		t.Fatalf("still on %s", s.PriceID)
	}
	if fee, _ := setupLines(e.invoice(t, s.LatestInvoiceID)); fee != 25000 {
		t.Fatalf("renewal onto the higher fee: setup %d", fee)
	}
}

func TestSetupFeeChangeLeavingCredit(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	std, _, _ := setupPrices(t, e)
	plan, _ := e.b.SavePlan(ctx, &saas.Plan{Key: "lean", Name: "Lean", Public: true})
	lean, err := e.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 500, SetupFee: 60000,
		Collection: saas.CollectInvoice})
	if err != nil {
		t.Fatal(err)
	}
	s, _ := e.b.Subscribe(ctx, e.customer(t, "a").ID, saas.SubscribeRequest{PriceID: std.ID})
	e.payInvoice(t, s.LatestInvoiceID)
	first := s.LatestInvoiceID
	// cheaper monthly, higher setup fee: the change leaves credit, the fee
	// difference is still invoiced, less that credit
	no := false
	s, err = e.b.ChangePlan(ctx, s.ID, saas.ChangeRequest{PriceID: lean.ID, AtPeriodEnd: &no})
	if err != nil {
		t.Fatal(err)
	}
	if s.LatestInvoiceID == first {
		t.Fatal("no invoice for the setup difference")
	}
	inv := e.invoice(t, s.LatestInvoiceID)
	if fee, _ := setupLines(inv); fee != 35000 || inv.Total >= 35000 || inv.Total <= 0 {
		t.Fatalf("setup %d, total %d: %+v", fee, inv.Total, inv.Lines)
	}
}
