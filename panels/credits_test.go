package panels_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/golaravel/gofilament-saas/panels"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/hmmdlthf/golaravel/pkg/ai/credits"
	"github.com/hmmdlthf/golaravel/pkg/auth"
	"github.com/hmmdlthf/golaravel/pkg/database"
	"github.com/hmmdlthf/golaravel/pkg/golaravel"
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

func TestCreditPacksScreen(t *testing.T) {
	a, ctx := newApp(t), context.Background()
	m, err := credits.New(credits.Config{Store: creditStore(t), Prices: credits.Claude(), CreditValue: 1_000_000})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.UpdateSettings(ctx, func(s *credits.Settings) error {
		s.Packs = []credits.Pack{{Key: "small", Name: "Small pack", Credits: 1000, Prices: map[string]int64{"LKR": 35000}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	shop := filament.NewPanel("shop").Path("/shop").
		TokenValidator(func(*filament.Context, string) (auth.Authenticatable, error) {
			return &filament.PanelUser{ID: "1", Login: "owner"}, nil
		}).
		Tenancy(&filament.TenantConfig{CanAccessTenant: func(*filament.Context, string) bool { return true }})
	shop.Resource(panels.CreditPacks(a.b, a.b.SellCredits(m), panels.CustomerOptions{}, nil))
	app := golaravel.New()
	if err := shop.Register(app); err != nil {
		t.Fatal(err)
	}
	a.app = app

	_, out := a.call(t, "shop", "acme", "GET", "ai-buy", nil)
	if !strings.Contains(out, "LKR 350.00") || !strings.Contains(out, `"available"`) {
		t.Fatalf("packs: %s", out)
	}
	if code, out := a.call(t, "shop", "acme", "POST", "ai-buy/small/actions/buy", map[string]any{}); code != 200 {
		t.Fatalf("buy: %d %s", code, out)
	}
	_, out = a.call(t, "shop", "acme", "GET", "ai-buy", nil)
	if !strings.Contains(out, `"to_pay"`) || !strings.Contains(out, "/pay") {
		t.Fatalf("after buying: %s", out)
	}
	// another tenant doesn't see the order
	if _, out := a.call(t, "shop", "other", "GET", "ai-buy", nil); strings.Contains(out, `"to_pay"`) {
		t.Fatalf("another tenant: %s", out)
	}
	list, _, err := a.b.Invoices().Invoices(saas.InvoiceContext(ctx), invoice.Query{CustomerID: "acme"})
	if err != nil || len(list) != 1 {
		t.Fatalf("invoices: %d %v", len(list), err)
	}
	if _, err := a.b.Invoices().RecordPayment(saas.InvoiceContext(ctx), list[0].ID,
		invoice.PaymentRecord{Ref: "bank", Amount: list[0].AmountDue}); err != nil {
		t.Fatal(err)
	}
	if bal, err := m.Balance(ctx, "acme"); err != nil || bal.Bought != 1000*credits.Credit {
		t.Fatalf("balance %+v %v", bal, err)
	}
	if _, out := a.call(t, "shop", "acme", "GET", "ai-buy", nil); !strings.Contains(out, `"available"`) {
		t.Fatalf("a paid order makes room for the next: %s", out)
	}
}
