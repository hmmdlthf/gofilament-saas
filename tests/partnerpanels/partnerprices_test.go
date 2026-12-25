package partnerpanels_test

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/golaravel/gofilament-affiliates/partners"
	"github.com/golaravel/gofilament-saas/saas"
)

func TestPartnerPricePanels(t *testing.T) {
	a := newPartnerApp(t)
	ctx := context.Background()
	m := a.m
	a.ok(t, "central", "", "POST", "partner-tiers", map[string]any{"kind": "reseller", "name": "Base", "key": "base", "rank": "1", "discount_pct": "20"})
	a.ok(t, "central", "", "POST", "partner-agreements", map[string]any{"kind": "reseller", "key": "partner", "title": "Terms", "body": "{{partner.name}}"})
	plan, _ := a.b.SavePlan(ctx, &saas.Plan{Key: "pro", Name: "Pro"})
	price, _ := a.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 10000, Collection: saas.CollectInvoice})
	// staff make the wholesale template and the fees
	a.ok(t, "central", "", "POST", "partner-price-lists", map[string]any{"name": "Wholesale",
		"items_data": []any{map[string]any{"price_id": price.ID, "cost": "80.00"}}})
	lists, _ := m.PriceLists(ctx, "")
	a.ok(t, "central", "", "PUT", "partner-settings/settings", map[string]any{"wholesale_list_id": lists[0].ID,
		"collection_fee_rate": "2.9", "collection_fee_fixed": "USD 0.30", "price_notice_days": "21"})
	set, _ := m.Settings(ctx)
	if set.WholesaleListID != lists[0].ID || set.CollectionFeeRate != 290 || set.CollectionFeeFixed["USD"] != 30 || set.PriceNoticeDays != 21 {
		t.Fatalf("settings %+v", set)
	}
	if code, _ := a.call(t, "central", "", "PUT", "partner-settings/settings", map[string]any{"collection_fee_fixed": "0.30"}); code == 200 {
		t.Fatal("a fee without a currency was accepted")
	}

	// a reseller approved on its own prices
	inv, _, _ := m.Invite(ctx, partners.Reseller, "sell@own.test", "Own", "staff")
	r, _ := m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: "Own", Email: "sell@own.test", Invite: inv.ID})
	a.ok(t, "central", "", "POST", "partner-applications/"+r.ID+"/actions/approve", map[string]any{"billing_mode": "partner_price"})
	r, _ = m.Partner(ctx, r.ID)
	if r.Mode() != partners.PartnerPrice {
		t.Fatalf("mode %s", r.Mode())
	}
	widgets := func() string {
		req := httptest.NewRequest("GET", "http://example.com/reseller/api/widgets", nil)
		req.Header.Set("Authorization", "Bearer t")
		req.Header.Set("X-Tenant-ID", r.TenantID)
		rec := httptest.NewRecorder()
		a.app.ServeHTTP(rec, req)
		return rec.Body.String()
	}
	if w := widgets(); !strings.Contains(w, "Your prices") || !strings.Contains(w, `"url":"/reseller/resources/your-prices"`) {
		t.Fatalf("getting started: %s", w)
	}
	_, list := a.call(t, "reseller", r.TenantID, "GET", "your-prices", nil)
	if !strings.Contains(list, "USD 80.00") || !strings.Contains(list, "Not set") {
		t.Fatalf("your prices: %s", list)
	}
	if code, out := a.call(t, "reseller", r.TenantID, "PUT", "your-prices/"+price.ID, map[string]any{"price": "79.00"}); code == 200 ||
		!strings.Contains(out, "wholesale") {
		t.Fatalf("below wholesale: %d %s", code, out)
	}
	a.ok(t, "reseller", r.TenantID, "PUT", "your-prices/"+price.ID, map[string]any{"price": "120.00", "setup_fee": "300.00"})
	if r, _ = m.Partner(ctx, r.ID); len(r.SellPrices[price.ID]) != 1 || r.SellPrices[price.ID][0].SetupFee != 30000 {
		t.Fatalf("sell prices %+v", r.SellPrices)
	}
	if _, list = a.call(t, "reseller", r.TenantID, "GET", "your-prices", nil); !strings.Contains(list, "USD 40.00") {
		t.Fatalf("yours each period: %s", list)
	}
	if w := widgets(); strings.Contains(w, `"label":"Your prices","badge":"To do"`) {
		t.Fatalf("prices step still to do: %s", w)
	}
	// prices for one customer
	if _, err := a.b.EnsureCustomer(ctx, saas.Customer{TenantID: "acme", Name: "Acme", Email: "o@acme.test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.AttributeManual(ctx, "acme", r.ID, "staff"); err != nil {
		t.Fatal(err)
	}
	a.ok(t, "reseller", r.TenantID, "POST", "customer-prices", map[string]any{"tenant_id": "acme", "price_id": price.ID, "setup_fee": "0"})
	if _, list = a.call(t, "reseller", r.TenantID, "GET", "customer-prices", nil); !strings.Contains(list, "Your default") ||
		!strings.Contains(list, "USD 0.00") {
		t.Fatalf("customer prices: %s", list)
	}
	id := "acme~" + price.ID
	a.ok(t, "reseller", r.TenantID, "PUT", "customer-prices/"+id, map[string]any{"price": "95.00", "setup_fee": "0"})
	if at, _ := m.AttributionFor(ctx, "acme"); len(at.Prices[price.ID]) != 2 || at.Prices[price.ID][1].Amount != 9500 {
		t.Fatalf("customer prices %+v", at.Prices)
	}
	if code, _ := a.call(t, "reseller", r.TenantID, "PUT", "customer-prices/"+id, map[string]any{"price": "70.00"}); code == 200 {
		t.Fatal("a customer price below wholesale was accepted")
	}
	a.ok(t, "reseller", r.TenantID, "DELETE", "customer-prices/"+id, nil)
	if rows, _ := m.CustomerPrices(ctx, r.ID); len(rows) != 0 {
		t.Fatalf("rows after delete %+v", rows)
	}
	// money: nothing collected yet, the screen is there
	if code, _ := a.call(t, "reseller", r.TenantID, "GET", "partner-money", nil); code != 200 {
		t.Fatalf("money screen %d", code)
	}
	// a platform-billed reseller sees neither
	inv2, _, _ := m.Invite(ctx, partners.Reseller, "plain@plain.test", "Plain", "staff")
	r2, _ := m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: "Plain", Email: "plain@plain.test", Invite: inv2.ID})
	a.ok(t, "central", "", "POST", "partner-applications/"+r2.ID+"/actions/approve", map[string]any{})
	r2, _ = m.Partner(ctx, r2.ID)
	for _, res := range []string{"your-prices", "partner-money"} {
		if code, _ := a.call(t, "reseller", r2.TenantID, "GET", res, nil); code == 200 {
			t.Fatalf("a platform-billed reseller sees %s", res)
		}
	}
	// staff see what is owed to partners
	req := httptest.NewRequest("GET", "http://example.com/central/api/widgets", nil)
	req.Header.Set("Authorization", "Bearer t")
	rec := httptest.NewRecorder()
	a.app.ServeHTTP(rec, req)
	if w := rec.Body.String(); !strings.Contains(w, "Owed to partners") {
		t.Fatalf("admin widgets: %s", w)
	}
}
