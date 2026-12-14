package saas_test

import (
	"context"
	"errors"
	"testing"

	"github.com/golaravel/gofilament-saas/saas"
)

func TestPriceSetupFee(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	plan, _ := e.b.SavePlan(ctx, &saas.Plan{Key: "setup", Name: "Setup", Public: true})
	p, err := e.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 1000, SetupFee: 2500000,
		Collection: saas.CollectInvoice})
	if err != nil || p.SetupFee != 2500000 {
		t.Fatalf("create with a setup fee: %v %+v", err, p)
	}
	if p, err = e.b.SetPriceSetupFee(ctx, p.ID, 3000000); err != nil || p.SetupFee != 3000000 {
		t.Fatalf("change the setup fee: %v %+v", err, p)
	}
	if got, _ := e.b.Price(ctx, p.ID); got.SetupFee != 3000000 {
		t.Fatalf("stored setup fee = %d", got.SetupFee)
	}
	if _, err := e.b.SetPriceSetupFee(ctx, p.ID, -1); !errors.Is(err, saas.ErrInvalid) {
		t.Fatalf("negative fee: %v", err)
	}
	if _, err := e.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 1000, SetupFee: -5,
		Collection: saas.CollectInvoice}); !errors.Is(err, saas.ErrInvalid) {
		t.Fatalf("negative fee at create: %v", err)
	}
	if _, err := e.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 1000, SetupFee: 500,
		Collection: saas.CollectGateway}); !errors.Is(err, saas.ErrInvalid) {
		t.Fatalf("gateway price with a setup fee: %v", err)
	}
	gw, err := e.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 1000, Collection: saas.CollectGateway})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.b.SetPriceSetupFee(ctx, gw.ID, 500); !errors.Is(err, saas.ErrInvalid) {
		t.Fatalf("setup fee on a gateway price: %v", err)
	}
}
