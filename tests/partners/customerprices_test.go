package partners_test

import (
	"context"
	"errors"
	"testing"

	"github.com/golaravel/gofilament-affiliates/partners"
)

func ptr(v int64) *int64 { return &v }

func TestCustomerPrices(t *testing.T) {
	e, _ := priceEnv(t)
	ctx := context.Background()
	m := e.m
	r := e.activeReseller(t, "Own Prices", "a@own.test", partners.PartnerPrice) // $120, $300 setup; wholesale $80

	// acme: no setup fee, the reseller's default monthly price
	e.customer(t, "acme")
	must(m.AttributeManual(ctx, "acme", r.ID, "staff"))
	must(m.SetCustomerPrice(ctx, r.ID, "acme", partners.CustomerPriceRequest{PriceID: e.pro.ID, SetupFee: ptr(0), By: "r1"}))
	s := must(m.Order(ctx, r.ID, "acme", partners.OrderRequest{PriceID: e.pro.ID, By: "r1"}))
	if inv := e.payNext(t, s.ID); inv.Total != 12000 {
		t.Fatalf("acme's first invoice %d, want 12000", inv.Total)
	}

	// beta: both set on the order
	e.customer(t, "beta")
	must(m.AttributeManual(ctx, "beta", r.ID, "staff"))
	s = must(m.Order(ctx, r.ID, "beta", partners.OrderRequest{PriceID: e.pro.ID, Amount: ptr(10000), SetupFee: ptr(5000), By: "r1"}))
	inv := e.payNext(t, s.ID)
	if inv.Total != 15000 {
		t.Fatalf("beta's first invoice %d, want 15000", inv.Total)
	}
	var col *partners.Commission
	for _, c := range e.comms(partners.CommissionQuery{PartnerID: r.ID}) {
		if c.InvoiceID == inv.ID {
			col = c
		}
	}
	if col == nil || col.Base != 10000 || col.Cost != 8000 || col.SetupAmount != 5000 {
		t.Fatalf("beta's collection %+v", col)
	}

	rows := must(m.CustomerPrices(ctx, r.ID))
	if len(rows) != 2 {
		t.Fatalf("rows %+v", rows)
	}
	// clearing goes back to the defaults
	must(m.SetCustomerPrice(ctx, r.ID, "beta", partners.CustomerPriceRequest{PriceID: e.pro.ID, By: "r1"}))
	rows = must(m.CustomerPrices(ctx, r.ID))
	if len(rows) != 1 || rows[0].TenantID != "acme" || !rows[0].Current.OwnSetupFee || rows[0].Current.OwnAmount {
		t.Fatalf("rows after clearing %+v", rows)
	}
	// never below wholesale
	if _, err := m.SetCustomerPrice(ctx, r.ID, "acme", partners.CustomerPriceRequest{PriceID: e.pro.ID, Amount: ptr(7000)}); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("below wholesale: %v", err)
	}
	if _, err := m.SetCustomerPrice(ctx, r.ID, "acme", partners.CustomerPriceRequest{PriceID: e.pro.ID, SetupFee: ptr(-1)}); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("negative fee: %v", err)
	}
}

func TestCustomerPriceNotice(t *testing.T) {
	e, _ := priceEnv(t)
	ctx := context.Background()
	w := watchPrices(e)
	r, s := priceCustomer(t, e)
	e.payNext(t, s.ID)
	must(e.m.SetCustomerPrice(ctx, r.ID, "acme", partners.CustomerPriceRequest{PriceID: e.pro.ID, Amount: ptr(9000), By: "r1"}))
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.changes) != 1 || w.changes[0].From != 12000 || w.changes[0].To != 9000 || w.changes[0].TenantID != "acme" {
		t.Fatalf("changes %+v", w.changes)
	}
}

func TestCustomerPricesRefused(t *testing.T) {
	e, _ := priceEnv(t)
	ctx := context.Background()
	m := e.m
	r := e.activeReseller(t, "Own Prices", "a@own.test", partners.PartnerPrice)
	other := e.activeReseller(t, "Other", "b@other.test", partners.PartnerPrice)
	e.customer(t, "acme")
	must(m.AttributeManual(ctx, "acme", other.ID, "staff"))
	if _, err := m.SetCustomerPrice(ctx, r.ID, "acme", partners.CustomerPriceRequest{PriceID: e.pro.ID, SetupFee: ptr(0)}); !errors.Is(err, partners.ErrNotFound) {
		t.Fatalf("someone else's customer: %v", err)
	}
	pb := e.activeReseller(t, "We Bill", "c@bill.test", partners.PartnerBills)
	e.customer(t, "beta")
	must(m.AttributeManual(ctx, "beta", pb.ID, "staff"))
	if _, err := m.SetCustomerPrice(ctx, pb.ID, "beta", partners.CustomerPriceRequest{PriceID: e.pro.ID, SetupFee: ptr(0)}); !errors.Is(err, partners.ErrStatus) {
		t.Fatalf("partner_bills reseller: %v", err)
	}
}

func TestCustomerPriceFloor(t *testing.T) {
	e, _ := priceEnv(t)
	ctx := context.Background()
	w := watchPrices(e)
	r, _ := priceCustomer(t, e)
	must(e.m.SetCustomerPrice(ctx, r.ID, "acme", partners.CustomerPriceRequest{PriceID: e.pro.ID, Amount: ptr(9000), By: "r1"}))
	l := ownList(t, e, r)
	l.Items[e.pro.ID] = 9500
	must(e.m.SavePriceList(ctx, l))
	a := must(e.m.AttributionFor(ctx, "acme"))
	h := a.Prices[e.pro.ID]
	if len(h) == 0 || h[len(h)-1].Amount != 9500 || !h[len(h)-1].OwnAmount {
		t.Fatalf("customer price not raised: %+v", h)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.floors) == 0 {
		t.Fatal("staff not told")
	}
}
