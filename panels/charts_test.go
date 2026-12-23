package panels_test

import (
	"context"
	"testing"
	"time"

	"github.com/golaravel/gofilament-saas/panels"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
)

func TestBillingCharts(t *testing.T) {
	a := newApp(t)
	ctx := context.Background()
	plan, _ := a.b.SavePlan(ctx, &saas.Plan{Key: "pro", Name: "Pro"})
	// yen have no cents
	for tenant, p := range map[string]saas.Price{"one": {Currency: "USD", Amount: 2900}, "two": {Currency: "JPY", Amount: 5000}} {
		p.PlanID, p.Collection = plan.ID, saas.CollectInvoice
		price, err := a.b.CreatePrice(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		c, _ := a.b.EnsureCustomer(ctx, saas.Customer{TenantID: tenant, Name: tenant, Email: tenant + "@x.test"})
		s, err := a.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: price.ID})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.b.Invoices().RecordPayment(invoice.ForPlatform(ctx), s.LatestInvoiceID, invoice.PaymentRecord{Ref: tenant, Amount: p.Amount}); err != nil {
			t.Fatal(err)
		}
	}
	fc := &filament.Context{}

	money := panels.CollectedChart(a.b).EvaluateData(fc, "6")
	if len(money.Labels) != 6 || money.Labels[5] != time.Now().UTC().Format("Jan 2006") || len(money.Datasets) != 2 {
		t.Fatalf("collected %+v", money)
	}
	if jpy, usd := money.Datasets[0], money.Datasets[1]; jpy.Label != "JPY" || jpy.Data[5] != 5000 || usd.Label != "USD" || usd.Data[5] != 29 || usd.Data[4] != 0 {
		t.Fatalf("collected %+v", money.Datasets)
	}
	growth := panels.GrowthChart(a.b).EvaluateData(fc, "12")
	if len(growth.Labels) != 12 || growth.Datasets[0].Data[11] != 2 || growth.Datasets[1].Data[11] != 0 {
		t.Fatalf("growth %+v", growth)
	}
	plans := panels.PlansChart(a.b).EvaluateData(fc, "-")
	if len(plans.Labels) != 1 || plans.Labels[0] != "Pro" || plans.Datasets[0].Data[0] != 2 {
		t.Fatalf("plans %+v", plans)
	}
}
