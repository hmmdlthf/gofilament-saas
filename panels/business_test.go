package panels_test

import (
	"context"
	"testing"

	"github.com/golaravel/gofilament-saas/saas"
)

func TestBusinessDetails(t *testing.T) {
	a := newApp(t)
	const path = "business-details/business"
	a.want(t, 200, "central", "", "GET", "business-details", nil, "Not filled in", "To fill in")
	a.want(t, 422, "central", "", "PUT", path, map[string]any{"name": " ", "address": "1 Main Street"})
	a.want(t, 422, "central", "", "PUT", path, map[string]any{"name": "Acme Cloud Ltd", "address": ""})
	a.want(t, 422, "central", "", "PUT", path, map[string]any{"name": "Acme Cloud Ltd", "address": "1 Main Street", "email": "nobody"})
	before := a.openInvoice(t, "acme", 1000)
	a.want(t, 200, "central", "", "PUT", path, map[string]any{"name": "Acme Cloud Ltd", "number": "PV 123", "address": "1 Main Street", "email": "legal@acme.test"})
	a.want(t, 200, "central", "", "GET", "business-details", nil, "Acme Cloud Ltd", "PV 123", "Complete")
	d, err := a.b.Business(context.Background())
	if want := (saas.Business{Name: "Acme Cloud Ltd", Number: "PV 123", Address: "1 Main Street", Email: "legal@acme.test"}); err != nil || d != want {
		t.Fatalf("%+v %v", d, err)
	}
	// the next invoice carries them, an earlier one doesn't change
	if inv := a.openInvoice(t, "acme", 1000); inv.Issuer.Name != d.Name || inv.Issuer.Address != d.Address {
		t.Errorf("invoice from %+v", inv.Issuer)
	}
	if inv, err := a.b.Invoices().Invoice(saas.InvoiceContext(context.Background()), before.ID); err != nil || inv.Issuer.Name == d.Name {
		t.Errorf("an earlier invoice changed: %+v %v", inv, err)
	}
	if code, _ := a.call(t, "app", "acme", "GET", "business-details", nil); code < 400 {
		t.Error("a tenant sees the platform's business details screen")
	}
}
