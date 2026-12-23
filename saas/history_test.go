package saas_test

import (
	"context"
	"testing"
	"time"

	"github.com/golaravel/gofilament-saas/saas"
)

func TestHistoryAndPlanCounts(t *testing.T) {
	e := newEnv(t) // 10 January 2026
	ctx := context.Background()
	paying := e.customer(t, "acme")
	e.card(t, paying)
	leaving, err := e.b.Subscribe(ctx, paying.ID, saas.SubscribeRequest{PriceID: e.starter.ID})
	if err != nil {
		t.Fatal(err)
	}
	// waiting for a card: not a subscription yet
	if _, err := e.b.Subscribe(ctx, e.customer(t, "nocard").ID, saas.SubscribeRequest{PriceID: e.pro.ID}); err != nil {
		t.Fatal(err)
	}
	e.clock.add(25 * 24 * time.Hour) // 4 February
	if _, err := e.b.Subscribe(ctx, e.customer(t, "trial").ID, saas.SubscribeRequest{PriceID: e.trialing.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.b.Cancel(ctx, leaving.ID, false, "closing"); err != nil {
		t.Fatal(err)
	}

	months, err := e.b.History(ctx, 3)
	if err != nil || len(months) != 3 {
		t.Fatalf("history %v %v", months, err)
	}
	// December 2025 comes from last year
	if s := months[0].Start; !s.Equal(time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC)) || months[0].New != 0 {
		t.Fatalf("first month %+v", months[0])
	}
	if m := months[1]; m.New != 1 || m.Churned != 0 || m.Collected["USD"] != 900 {
		t.Fatalf("January %+v", m)
	}
	if m := months[2]; m.New != 1 || m.Churned != 1 || len(m.Collected) != 0 {
		t.Fatalf("February %+v", m)
	}
	// older months fall off
	if one, _ := e.b.History(ctx, 1); len(one) != 1 || one[0].New != 1 || len(one[0].Collected) != 0 {
		t.Fatalf("this month only %+v", one)
	}

	counts, err := e.b.PlanCounts(ctx)
	if err != nil || len(counts) != 1 || counts[0].Plan.Key != "trial" || counts[0].Live != 1 {
		t.Fatalf("plan counts %+v %v", counts, err)
	}
}
