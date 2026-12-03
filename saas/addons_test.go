package saas_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/golaravel/pkg/database"
	_ "github.com/mattn/go-sqlite3"
)

func TestAddonsBillingAndFeatures(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	// Save a feature add-on for "reports" (which starter lacks, but pro already includes).
	reportsAddon, err := e.b.SaveAddon(ctx, &saas.Addon{
		Key:         "reports",
		Name:        "Advanced Reports",
		Description: "Unlock full reporting.",
		Public:      true,
		Features:    map[string]any{"reports": true},
		Prices: map[string]saas.AddonPrice{
			"USD": {Currency: "USD", Monthly: 500, Yearly: 5000},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if reportsAddon.ID == "" {
		t.Fatal("expected addon ID")
	}

	// Add-ons must NOT appear in Plans().
	plans, err := e.b.Plans(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range plans {
		if p.Key == "reports" {
			t.Fatal("addon appeared in Plans()")
		}
	}

	// 1. Basic plan ("starter", $9) + "reports" add-on ($5) -> grants feature AND bills $14 on initial + renewal.
	c1 := e.customer(t, "t-basic")
	e.card(t, c1)
	sub1, err := e.b.Subscribe(ctx, c1.ID, saas.SubscribeRequest{
		PriceID: e.starter.ID,
		Addons:  []string{"reports"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if sub1.PlanID != e.starter.PlanID || len(sub1.Addons) != 1 || sub1.Addons[0] != "reports" {
		t.Fatalf("unexpected sub1: %+v", sub1)
	}

	planKey, feats, err := e.b.FeaturePlans().PlanFor(ctx, "t-basic")
	if err != nil || planKey != "starter" || feats["reports"] != true {
		t.Fatalf("expected starter plan with reports feature, got key=%q feats=%v err=%v", planKey, feats, err)
	}

	inv1, err := e.b.Invoices().Invoice(saas.InvoiceContext(ctx), sub1.LatestInvoiceID)
	if err != nil {
		t.Fatal(err)
	}
	// starter is 900 + reports monthly 500 = 1400.
	if inv1.Total != 1400 || len(inv1.Lines) != 2 {
		t.Fatalf("expected total 1400 with 2 lines, got total=%d lines=%d", inv1.Total, len(inv1.Lines))
	}

	// Advance clock 1 month and run recurring renewal -> still bills 1400.
	e.clock.add(32 * 24 * time.Hour)
	if _, err := e.b.RunDue(ctx); err != nil {
		t.Fatal(err)
	}
	sub1After, err := e.b.Subscription(ctx, sub1.ID)
	if err != nil {
		t.Fatal(err)
	}
	inv2, err := e.b.Invoices().Invoice(saas.InvoiceContext(ctx), sub1After.LatestInvoiceID)
	if err != nil {
		t.Fatal(err)
	}
	if inv2.ID == inv1.ID || inv2.Total != 1400 {
		t.Fatalf("expected new renewal invoice of 1400, got id=%s total=%d", inv2.ID, inv2.Total)
	}

	// 2. Pro plan already includes "reports: true" -> selecting "reports" add-on adds $0.
	c2 := e.customer(t, "t-pro")
	e.card(t, c2)
	sub2, err := e.b.Subscribe(ctx, c2.ID, saas.SubscribeRequest{
		PriceID: e.pro.ID,
		Addons:  []string{"reports"},
	})
	if err != nil {
		t.Fatal(err)
	}
	proInv, err := e.b.Invoices().Invoice(saas.InvoiceContext(ctx), sub2.LatestInvoiceID)
	if err != nil {
		t.Fatal(err)
	}
	if proInv.Total != e.pro.Amount || len(proInv.Lines) != 1 {
		t.Fatalf("pro plan includes reports, expected total=%d with 1 line, got total=%d lines=%d", e.pro.Amount, proInv.Total, len(proInv.Lines))
	}

	// 3. SetSubscriptionAddons toggles add-ons without changing base PlanID/PriceID.
	updated, err := e.b.SetSubscriptionAddons(ctx, sub1.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if updated.PlanID != e.starter.PlanID || updated.PriceID != e.starter.ID || len(updated.Addons) != 0 {
		t.Fatalf("SetSubscriptionAddons altered base plan or kept addons: %+v", updated)
	}
	_, featsAfter, _ := e.b.FeaturePlans().PlanFor(ctx, "t-basic")
	if featsAfter["reports"] == true {
		t.Fatalf("expected reports feature removed after clearing addon, got %v", featsAfter)
	}
}

func TestAddonsSQLStore(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	st, err := saas.NewSQLStore(db, database.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	a := &saas.Addon{
		ID:     "addon_1",
		Key:    "ecommerce",
		Name:   "Online Store",
		Public: true,
		Prices: map[string]saas.AddonPrice{"LKR": {Currency: "LKR", Monthly: 250000}},
	}
	if err := st.CreateAddon(ctx, a); err != nil {
		t.Fatal(err)
	}
	got, err := st.AddonByKey(ctx, "ecommerce")
	if err != nil || got.Name != "Online Store" {
		t.Fatalf("AddonByKey: %+v err=%v", got, err)
	}
	got.Name = "Online Store Pro"
	if err := st.UpdateAddon(ctx, got); err != nil {
		t.Fatal(err)
	}
	list, err := st.Addons(ctx)
	if err != nil || len(list) != 1 || list[0].Name != "Online Store Pro" {
		t.Fatalf("Addons: %+v err=%v", list, err)
	}
}
