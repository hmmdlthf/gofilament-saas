package saas_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/golaravel/gofilament-saas/saas"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
)

func (e *env) credit(t *testing.T, tenant string) int64 {
	t.Helper()
	c, err := e.b.CustomerByTenant(context.Background(), tenant)
	if err != nil {
		t.Fatal(err)
	}
	return c.Credit["USD"]
}

func give(t *testing.T, e *env, tenant string, amount int64, key string) bool {
	t.Helper()
	ok, err := e.b.AddCredit(context.Background(), tenant, "usd", amount, key, "Referral reward")
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestAddCredit(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	c := e.customer(t, "acme")
	e.card(t, c)

	if !give(t, e, "acme", 1200, "referral:1") || give(t, e, "acme", 1200, "referral:1") {
		t.Fatal("the same key adds credit once")
	}
	if got := e.credit(t, "acme"); got != 1200 {
		t.Fatalf("credit %d", got)
	}
	// $9.00 is free, $3.00 is left for the next one
	s, err := e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: e.starter.ID})
	if err != nil {
		t.Fatal(err)
	}
	inv := e.invoice(t, s.LatestInvoiceID)
	if s.Status != saas.Active || inv.Status != invoice.Paid || inv.Total != 0 || inv.AmountPaid != 0 {
		t.Fatalf("subscription %s, invoice %s total %d paid %d", s.Status, inv.Status, inv.Total, inv.AmountPaid)
	}
	if l := inv.Lines[len(inv.Lines)-1]; l.Description != "Account credit" || l.Amount != -900 {
		t.Fatalf("credit line %+v", l)
	}
	if got := e.credit(t, "acme"); got != 300 {
		t.Fatalf("left %d", got)
	}
	e.clock.add(32 * 24 * time.Hour)
	if _, err := e.b.RunDue(ctx); err != nil {
		t.Fatal(err)
	}
	if s, err = e.b.Subscription(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if inv = e.invoice(t, s.LatestInvoiceID); inv.Total != 600 || inv.AmountPaid != 600 {
		t.Fatalf("renewal total %d paid %d", inv.Total, inv.AmountPaid)
	}
	if got := e.credit(t, "acme"); got != 0 {
		t.Fatalf("left %d", got)
	}
}

func TestAddCreditRefused(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.customer(t, "acme")
	for _, bad := range []struct {
		cur    string
		amount int64
		key    string
	}{{"", 1, "k"}, {"USD", 0, "k"}, {"USD", -5, "k"}, {"USD", 5, " "}} {
		if _, err := e.b.AddCredit(ctx, "acme", bad.cur, bad.amount, bad.key, ""); !errors.Is(err, saas.ErrInvalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	if _, err := e.b.AddCredit(ctx, "nobody", "USD", 5, "k", ""); !errors.Is(err, saas.ErrNotFound) {
		t.Errorf("no customer: %v", err)
	}
}

func TestVoidedInvoiceGivesCreditBack(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	c := e.customer(t, "acme")
	give(t, e, "acme", 500, "gift")
	p, err := e.b.CreatePrice(ctx, saas.Price{PlanID: e.starter.PlanID, Currency: "USD", Amount: 900, Collection: saas.CollectInvoice, Interval: saas.Yearly})
	if err != nil {
		t.Fatal(err)
	}
	s, err := e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: p.ID})
	if err != nil {
		t.Fatal(err)
	}
	if inv := e.invoice(t, s.LatestInvoiceID); inv.AmountDue != 400 || e.credit(t, "acme") != 0 {
		t.Fatalf("due %d, credit %d", inv.AmountDue, e.credit(t, "acme"))
	}
	if _, err := e.inv.Void(invoice.ForPlatform(ctx), s.LatestInvoiceID, "mistake"); err != nil {
		t.Fatal(err)
	}
	if got := e.credit(t, "acme"); got != 500 {
		t.Fatalf("after void %d", got)
	}
}
