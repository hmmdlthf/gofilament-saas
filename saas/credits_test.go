package saas_test

import (
	"context"
	"database/sql"
	"sync"
	"testing"

	"github.com/golaravel/gofilament-saas/saas"
	"github.com/hmmdlthf/golaravel/pkg/ai/credits"
	"github.com/hmmdlthf/golaravel/pkg/database"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
	_ "github.com/mattn/go-sqlite3"
)

func creditStore(t *testing.T) *credits.SQLStore {
	t.Helper()
	db, err := sql.Open("sqlite3", t.TempDir()+"/credits.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s, err := credits.NewSQLStore(db, database.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s
}

func creditMeter(t *testing.T) *credits.Meter {
	t.Helper()
	m, err := credits.New(credits.Config{Store: creditStore(t), Prices: credits.Claude(), CreditValue: 1_000_000})
	if err != nil {
		t.Fatal(err)
	}
	setPacks(t, m, credits.Pack{Key: "small", Name: "1,000 credits", Credits: 1000, Prices: map[string]int64{"USD": 200, "LKR": 35000}},
		credits.Pack{Key: "old", Name: "Old", Credits: 10, Prices: map[string]int64{"USD": 100}, Hidden: true},
		credits.Pack{Key: "rupees", Name: "Rupees only", Credits: 10, Prices: map[string]int64{"LKR": 100}})
	return m
}

func setPacks(t *testing.T, m *credits.Meter, p ...credits.Pack) {
	t.Helper()
	if err := m.UpdateSettings(context.Background(), func(s *credits.Settings) error { s.Packs = p; return nil }); err != nil {
		t.Fatal(err)
	}
}

func bought(t *testing.T, m *credits.Meter, tenant string) credits.Amount {
	t.Helper()
	bal, err := m.Balance(context.Background(), tenant)
	if err != nil {
		t.Fatal(err)
	}
	return bal.Bought
}

func payInvoice(t *testing.T, e *env, inv *invoice.Invoice, ref string) {
	t.Helper()
	if _, err := e.inv.RecordPayment(invoice.ForPlatform(context.Background()), inv.ID,
		invoice.PaymentRecord{Ref: ref, Amount: inv.AmountDue}); err != nil {
		t.Fatal(err)
	}
}

func TestSellCredits(t *testing.T) {
	e, ctx := newEnv(t), context.Background()
	m := creditMeter(t)
	sales := e.b.SellCredits(m)
	c := e.customer(t, "shop")
	if _, err := e.b.UpdateCustomer(ctx, c.ID, func(c *saas.Customer) error { c.Currency = "USD"; return nil }); err != nil {
		t.Fatal(err)
	}
	offers, err := sales.Offers(ctx, "shop")
	if err != nil || len(offers) != 1 || offers[0].Key != "small" || offers[0].Price != 200 || offers[0].Currency != "USD" {
		t.Fatalf("only the visible pack with a price in the shop's currency is offered: %+v %v", offers, err)
	}
	for _, key := range []string{"old", "rupees", "nope"} {
		if _, err := sales.Buy(ctx, "shop", key); err == nil {
			t.Fatalf("%s is not for sale", key)
		}
	}

	// many clicks make one invoice
	ids := make([]string, 6)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			if inv, err := sales.Buy(ctx, "shop", "small"); err == nil {
				ids[i] = inv.ID
			}
		})
	}
	wg.Wait()
	for _, id := range ids {
		if id == "" || id != ids[0] {
			t.Fatalf("one order expected, got %v", ids)
		}
	}
	inv := e.invoice(t, ids[0])
	if inv.Status != invoice.Open || inv.Total != 200 {
		t.Fatalf("invoice: %s %d", inv.Status, inv.Total)
	}
	if bought(t, m, "shop") != 0 {
		t.Fatal("no credits before the payment")
	}
	payInvoice(t, e, inv, "bank-1")
	for range 3 { // reported again, and checked by the screen
		if err := sales.Settle(ctx, "shop"); err != nil {
			t.Fatal(err)
		}
	}
	if got := bought(t, m, "shop"); got != 1000*credits.Credit {
		t.Fatalf("1000 credits once, got %v", got)
	}
	// a second pack is a new order
	next, err := sales.Buy(ctx, "shop", "small")
	if err != nil || next.ID == inv.ID {
		t.Fatalf("a new order: %v", err)
	}
}

func TestCreditOrderChangedAndCanceled(t *testing.T) {
	e, ctx := newEnv(t), context.Background()
	m := creditMeter(t)
	sales := e.b.SellCredits(m)
	c := e.customer(t, "shop")
	if _, err := e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: e.trialing.ID}); err != nil {
		t.Fatal(err)
	}
	first, err := sales.Buy(ctx, "shop", "small") // the currency comes from the subscription
	if err != nil {
		t.Fatal(err)
	}
	// staff change the pack: the unpaid order at the old price goes
	setPacks(t, m, credits.Pack{Key: "small", Name: "1,000 credits", Credits: 1000, Prices: map[string]int64{"USD": 300}})
	second, err := sales.Buy(ctx, "shop", "small")
	if err != nil || second.ID == first.ID || second.Total != 300 {
		t.Fatalf("a new order at the new price: %+v %v", second, err)
	}
	if got := e.invoice(t, first.ID).Status; got != invoice.Void {
		t.Fatalf("the old order is %s", got)
	}
	// another shop can't cancel it
	if err := sales.CancelOrder(ctx, "other", "small"); err != nil || e.invoice(t, second.ID).Status != invoice.Open {
		t.Fatal("the order belongs to shop")
	}
	if err := sales.CancelOrder(ctx, "shop", "small"); err != nil || e.invoice(t, second.ID).Status != invoice.Void {
		t.Fatalf("canceled: %v", err)
	}
	if bought(t, m, "shop") != 0 {
		t.Fatal("no credits for canceled orders")
	}
}

// Credits paid for before SellCredits was listening (or while the credits
// store was down) are added the next time the shop looks.
func TestCreditsSettledLater(t *testing.T) {
	e, ctx := newEnv(t), context.Background()
	m := creditMeter(t)
	c := e.customer(t, "shop")
	if _, err := e.b.UpdateCustomer(ctx, c.ID, func(c *saas.Customer) error { c.Currency = "USD"; return nil }); err != nil {
		t.Fatal(err)
	}
	inv, err := e.b.SellCredits(m).Buy(ctx, "shop", "small")
	if err != nil {
		t.Fatal(err)
	}
	payInvoice(t, e, inv, "bank-1")
	other := creditMeter(t) // stands in for a store that missed the event
	if err := e.b.SellCredits(other).Settle(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if got := bought(t, other, "shop"); got != 1000*credits.Credit {
		t.Fatalf("got %v", got)
	}
}
