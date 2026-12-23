package saas_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/golaravel/gofilament-saas/saas"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
)

func TestOneTimeAddon(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	reports := &saas.Addon{Key: "reports", Name: "Reports", Public: true, Features: map[string]any{"reports": true},
		Prices: map[string]saas.AddonPrice{"USD": {Once: 5000}}}
	reports, err := e.b.SaveAddon(ctx, reports)
	if err != nil || !reports.OneTime() {
		t.Fatal(reports, err)
	}
	mixed := *reports
	mixed.Prices = map[string]saas.AddonPrice{"USD": {Once: 5000, Monthly: 100}}
	if _, err := e.b.SaveAddon(ctx, &mixed); !errors.Is(err, saas.ErrInvalid) {
		t.Errorf("a one-time and monthly price: %v", err)
	}

	if _, err := e.b.BuyAddon(ctx, "shop", "reports"); !errors.Is(err, saas.ErrStatus) {
		t.Errorf("bought without a subscription: %v", err)
	}
	c := e.customer(t, "shop")
	e.card(t, c)
	sub, err := e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: e.starter.ID})
	if err != nil {
		t.Fatal(err)
	}
	has := func() bool {
		t.Helper()
		_, f, err := e.b.FeaturePlans().PlanFor(ctx, "shop")
		if err != nil {
			t.Fatal(err)
		}
		return f["reports"] == true
	}

	first, err := e.b.BuyAddon(ctx, "shop", "reports")
	if err != nil || first.Total != 5000 || first.DueAt.IsZero() {
		t.Fatalf("the order: %+v %v", first, err)
	}
	if again, err := e.b.BuyAddon(ctx, "shop", "reports"); err != nil || again.ID != first.ID {
		t.Errorf("ordered twice: %v", err)
	}
	if err := e.b.CancelAddonOrder(ctx, "shop", "reports"); err != nil {
		t.Fatal(err)
	}
	if o, err := e.b.AddonOrder(ctx, "shop", "reports"); o != nil || err != nil || has() {
		t.Error("the canceled order is still there")
	}

	old, err := e.b.BuyAddon(ctx, "shop", "reports")
	if err != nil {
		t.Fatal(err)
	}
	reports.Prices = map[string]saas.AddonPrice{"USD": {Once: 6000}}
	if _, err := e.b.SaveAddon(ctx, reports); err != nil {
		t.Fatal(err)
	}
	inv, err := e.b.BuyAddon(ctx, "shop", "reports")
	if err != nil || inv.ID == old.ID || inv.Total != 6000 {
		t.Fatalf("after a new price: %+v %v", inv, err)
	}
	if has() {
		t.Error("active before it is paid")
	}
	if _, err := e.inv.RecordPayment(invoice.ForPlatform(ctx), inv.ID, invoice.PaymentRecord{Ref: "bank", Amount: 6000}); err != nil {
		t.Fatal(err)
	}
	if !has() {
		t.Error("paid but not active")
	}
	if _, err := e.b.BuyAddon(ctx, "shop", "reports"); !errors.Is(err, saas.ErrStatus) {
		t.Errorf("bought twice: %v", err)
	}

	// renewals don't bill it, and a new subscription keeps it
	e.clock.add(32 * 24 * time.Hour)
	if _, err := e.b.RunDue(ctx); err != nil {
		t.Fatal(err)
	}
	if r := e.invoice(t, e.sub(t, sub.ID).LatestInvoiceID); r.ID == sub.LatestInvoiceID || r.Total != 900 {
		t.Errorf("the renewal: %d", r.Total)
	}
	if _, err := e.b.Cancel(ctx, sub.ID, false, ""); err != nil {
		t.Fatal(err)
	}
	if has() {
		t.Error("active without a subscription")
	}
	if _, err := e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: e.starter.ID}); err != nil {
		t.Fatal(err)
	}
	if !has() {
		t.Error("lost with the old subscription")
	}

	// a plan that includes it needs no purchase
	big := e.customer(t, "big")
	e.card(t, big)
	if _, err := e.b.Subscribe(ctx, big.ID, saas.SubscribeRequest{PriceID: e.pro.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.b.BuyAddon(ctx, "big", "reports"); !errors.Is(err, saas.ErrStatus) {
		t.Errorf("sold to a plan that includes it: %v", err)
	}
}
