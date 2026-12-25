package panels_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/golaravel/gofilament-saas/saas"
)

func TestOffersScreen(t *testing.T) {
	a := newApp(t)
	ctx := context.Background()
	pl, err := a.b.SavePlan(ctx, &saas.Plan{Key: "lite", Name: "Lite", Public: true, TrialDays: 14})
	if err != nil {
		t.Fatal(err)
	}
	pr, err := a.b.CreatePrice(ctx, saas.Price{PlanID: pl.ID, Currency: "LKR", Amount: 250000, Collection: saas.CollectInvoice})
	if err != nil {
		t.Fatal(err)
	}
	ends := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
	form := func(change map[string]any) map[string]any {
		m := map[string]any{"name": "Christmas offer!", "months": "12", "ends_at": ends.Format(time.RFC3339), "public": true,
			"deals": []any{map[string]any{"price_id": pr.ID, "kind": "price", "value": "1500"}}}
		for k, v := range change {
			m[k] = v
		}
		return m
	}
	for field, bad := range map[string]map[string]any{
		"ends_at": {"ends_at": time.Now().Add(-time.Hour).Format(time.RFC3339)},
		"months":  {"months": "0"},
		"deals":   {"deals": []any{map[string]any{"price_id": pr.ID, "kind": "price", "value": "2600"}}},
	} {
		if code, out := a.call(t, "central", "", "POST", "offers", form(bad)); code != 422 || !strings.Contains(out, `"`+field+`"`) {
			t.Fatalf("%s: %d %s", field, code, out)
		}
	}
	if code, out := a.call(t, "central", "", "POST", "offers", form(nil)); code >= 300 {
		t.Fatalf("create: %d %s", code, out)
	}
	o, err := a.b.OfferByKey(ctx, "christmas-offer")
	if err != nil || !o.EndsAt.Equal(ends) || o.Deals[0].Value != 150000 || o.WithReferral {
		t.Fatalf("offer %+v %v", o, err)
	}
	// the edit form gets back what it saved
	_, out := a.call(t, "central", "", "GET", "offers/"+o.ID, nil)
	if !strings.Contains(out, `"value":"1500.00"`) || !strings.Contains(out, "23 hours 59 minutes left") || !strings.Contains(out, "instead of") {
		t.Fatalf("record: %s", out)
	}
	act := func(name string, data map[string]any) *saas.Offer {
		t.Helper()
		if code, out := a.call(t, "central", "", "POST", "offers/"+o.ID+"/actions/"+name, data); code >= 300 {
			t.Fatalf("%s: %d %s", name, code, out)
		}
		got, _ := a.b.Offer(ctx, o.ID)
		return got
	}
	if got := act("extend", map[string]any{"by": "6h"}); !got.EndsAt.Equal(ends.Add(6 * time.Hour)) {
		t.Fatalf("extended to %s", got.EndsAt)
	}
	if got := act("pause", nil); !got.Paused {
		t.Fatal("not paused")
	}
	if got := act("resume", nil); got.Paused {
		t.Fatal("still paused")
	}
	if got := act("close", nil); got.State(time.Now()) != saas.OfferClosed {
		t.Fatal("still open")
	}
	at := time.Now().Add(72 * time.Hour).UTC().Truncate(time.Second)
	if got := act("extend", map[string]any{"ends_at": at.Format(time.RFC3339)}); !got.EndsAt.Equal(at) || got.State(time.Now()) != saas.OfferLive {
		t.Fatalf("reopened until %s", got.EndsAt)
	}

	// on a subscription: given by staff, shown to both, and ended
	c, err := a.b.EnsureCustomer(ctx, saas.Customer{TenantID: "acme", Name: "Acme", Email: "a@x.test"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := a.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: pr.ID})
	if err != nil {
		t.Fatal(err)
	}
	if code, out := a.call(t, "central", "", "POST", "subscriptions/"+s.ID+"/actions/give_offer",
		map[string]any{"offer_id": o.ID}); code >= 300 {
		t.Fatalf("give: %d %s", code, out)
	}
	_, out = a.call(t, "app", "acme", "GET", "billing", nil)
	if !strings.Contains(out, "Christmas offer!") || !strings.Contains(out, " until ") || !strings.Contains(out, "1,500.00 / month") {
		t.Fatalf("shop's subscription: %s", out)
	}
	if code, _ := a.call(t, "app", "acme", "POST", "billing/"+s.ID+"/actions/give_offer",
		map[string]any{"offer_id": o.ID}); code < 400 {
		t.Fatal("a customer gave itself an offer")
	}
	if code, out := a.call(t, "central", "", "POST", "subscriptions/"+s.ID+"/actions/end_offer", map[string]any{}); code >= 300 {
		t.Fatalf("end: %d %s", code, out)
	}
	if s, _ = a.b.Subscription(ctx, s.ID); s.Offer != nil {
		b, _ := json.Marshal(s.Offer)
		t.Fatalf("offer left: %s", b)
	}
}
