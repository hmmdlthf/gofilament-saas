package treebill_test

import (
	"context"
	"errors"
	"testing"

	"github.com/golaravel/gofilament-saas/treebill"
	"github.com/golaravel/golaravel/pkg/invoice"
)

func TestZoneForUsesNearestProfile(t *testing.T) {
	e := newStEnv(t) // profiles for 1, 2, 3 in Asia/Riyadh; 4 has none
	ctx := context.Background()
	p := validProfile("2")
	p.TimeZone = "Asia/Dubai"
	if _, err := e.b.SaveProfile(ctx, p); err != nil {
		t.Fatal(err)
	}
	for tenant, want := range map[string]string{"2": "Asia/Dubai", "4": "Asia/Riyadh", "1": "Asia/Riyadh"} {
		loc, err := e.b.ZoneFor(ctx, tenant)
		if err != nil || loc.String() != want {
			t.Errorf("ZoneFor(%s) = %v, %v; want %s", tenant, loc, err, want)
		}
	}
	// 4's nearest is 3 (Riyadh); with no profile anywhere the zone is UTC
	bare := newEnv(t)
	if loc, err := bare.b.ZoneFor(ctx, "3"); err != nil || loc.String() != "UTC" {
		t.Errorf("no profile: %v, %v", loc, err)
	}
}

func TestRecordPaymentIssuerOnly(t *testing.T) {
	e := newStEnv(t)
	ctx := context.Background()
	inv := e.owe(t, "1", "2", d(2026, 12, 11))
	if _, err := e.b.RecordPayment(ctx, inv.ID, "2", 0, "x", "u"); !errors.Is(err, treebill.ErrNotFound) {
		t.Errorf("another issuer = %v", err)
	}
	if _, err := e.b.RecordPayment(ctx, inv.ID, "1", 0, " ", "u"); !errors.Is(err, treebill.ErrInvalid) {
		t.Errorf("no reference = %v", err)
	}
	if _, err := e.b.RecordPayment(ctx, inv.ID, "1", inv.AmountDue+1, "x", "u"); !errors.Is(err, treebill.ErrInvalid) {
		t.Errorf("overpay = %v", err)
	}
	got, err := e.b.RecordPayment(ctx, inv.ID, "1", 0, "wire-1", "u")
	if err != nil || got.Status != invoice.Paid {
		t.Fatalf("pay = %+v, %v", got, err)
	}
	if _, err := e.b.RecordPayment(ctx, inv.ID, "1", 0, "wire-2", "u"); !errors.Is(err, treebill.ErrInvalid) {
		t.Errorf("paid invoice = %v", err)
	}
}

func TestInvoiceOnlyTreebills(t *testing.T) {
	e := newStEnv(t)
	if _, err := e.inv.SaveIssuer(context.Background(), &invoice.Issuer{ID: "iss_other", Party: invoice.Party{Name: "Other"}}); err != nil {
		t.Fatal(err)
	}
	other, err := e.inv.CreateDraft(context.Background(), invoice.Invoice{IssuerID: "iss_other", Currency: "SAR",
		Customer: invoice.Party{ID: "2"}, Lines: []invoice.Line{{Description: "x", Quantity: 1, UnitAmount: 100}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.b.Invoice(context.Background(), other.ID); !errors.Is(err, treebill.ErrNotFound) {
		t.Errorf("foreign invoice = %v", err)
	}
}
