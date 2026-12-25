package partners_test

import (
	"context"
	"testing"
	"time"

	"github.com/golaravel/gofilament-affiliates/partners"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
)

// priceCustomer is a partner-price reseller (Pro at $120, $300 setup, $80
// wholesale) with customer acme subscribed to Pro.
func priceCustomer(t *testing.T, e *env) (*partners.Partner, *saas.Subscription) {
	t.Helper()
	ctx := context.Background()
	r := e.activeReseller(t, "Own Prices", "a@own.test", partners.PartnerPrice)
	e.customer(t, "acme")
	must(e.m.AttributeManual(ctx, "acme", r.ID, "staff"))
	c := must(e.b.CustomerByTenant(ctx, "acme"))
	return r, must(e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: e.pro.ID}))
}

func TestCollectionOnPaidInvoice(t *testing.T) {
	e, _ := priceEnv(t)
	ctx := context.Background()
	must(e.m.UpdateSettings(ctx, func(s *partners.Settings) error {
		s.CollectionFeeRate, s.CollectionFeeFixed = 300, map[string]int64{"USD": 30}
		return nil
	}))
	r, s := priceCustomer(t, e)
	inv := e.payNext(t, s.ID) // $120 + $300 setup
	list := e.comms(partners.CommissionQuery{PartnerID: r.ID})
	if len(list) != 1 {
		t.Fatalf("collections %+v", list)
	}
	c := list[0]
	// fee: 3% of $420 + $0.30 = $12.90, from the monthly share of $40
	if c.Kind != partners.KindCollection || c.Base != 12000 || c.Cost != 8000 || c.Fee != 1290 || c.SetupAmount != 30000 ||
		c.Amount != 32710 || c.Status != partners.Pending || c.Label() != "Collected for you" {
		t.Fatalf("collection %+v", c)
	}
	if b := e.balance(t, r.ID); b.Pending != 32710 {
		t.Fatalf("pending %+v", b)
	}
	e.clock.add(31 * 24 * time.Hour)
	must(e.m.RunDue(ctx))
	if b := e.balance(t, r.ID); b.Pending != 0 || b.Payable != 32710 {
		t.Fatalf("after the hold %+v", b)
	}
	// a full credit after approval takes it all back
	must2(e.inv.CreditNote(invoice.ForPlatform(ctx), inv.ID, []invoice.Line{{Description: "Refund", Amount: inv.Total}}, "refund"))
	if b := e.balance(t, r.ID); b.Payable != 0 {
		t.Fatalf("after a full credit %+v", b)
	}
}

func TestCollectionPartialCredit(t *testing.T) {
	e, _ := priceEnv(t)
	ctx := context.Background()
	r, s := priceCustomer(t, e)
	inv := e.payNext(t, s.ID) // $420 → $40 + $300 = $340 is the reseller's
	must2(e.inv.CreditNote(invoice.ForPlatform(ctx), inv.ID, []invoice.Line{{Description: "Goodwill", Amount: 4200}}, "goodwill"))
	// the reseller bears the whole $42, so we keep the wholesale amount
	c := e.comms(partners.CommissionQuery{PartnerID: r.ID})[0]
	if c.Net() != 34000-4200 {
		t.Fatalf("after a 10%% credit %+v", c)
	}
}

func TestCollectionPlanChange(t *testing.T) {
	e, tpl := priceEnv(t)
	ctx := context.Background()
	plan := must(e.b.SavePlan(ctx, &saas.Plan{Key: "max", Name: "Max", Public: true}))
	maxP := must(e.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 20000, Collection: saas.CollectInvoice}))
	tpl.Items[maxP.ID] = 15000
	must(e.m.SavePriceList(ctx, tpl))
	r, s := priceCustomer(t, e)
	// the reseller's own list was copied before Max existed: add it
	l := ownList(t, e, r)
	l.Items[maxP.ID] = 15000
	must(e.m.SavePriceList(ctx, l))
	must(e.m.SetSellPrice(ctx, r.ID, maxP.ID, 25000, 30000, "r1"))
	e.payNext(t, s.ID)
	e.clock.t = s.CurrentPeriodStart.Add(s.CurrentPeriodEnd.Sub(s.CurrentPeriodStart) / 2)
	now := false
	s = must(e.b.ChangePlan(ctx, s.ID, saas.ChangeRequest{PriceID: maxP.ID, AtPeriodEnd: &now}))
	e.payNext(t, s.ID)
	var change *partners.Commission
	for _, c := range e.comms(partners.CommissionQuery{PartnerID: r.ID}) {
		if c.InvoiceID == s.LatestInvoiceID {
			change = c
		}
	}
	// -$60 (cost -$40) for unused Pro, +$125 (cost $75) for Max: $30 is the reseller's
	if change == nil || change.Base != 6500 || change.Cost != 3500 || change.Amount != 3000 || change.SetupAmount != 0 {
		t.Fatalf("change collection %+v", change)
	}
}

func TestOwedToPartners(t *testing.T) {
	e, _ := priceEnv(t)
	_, s := priceCustomer(t, e)
	e.payNext(t, s.ID)
	owed := must(e.m.OwedToPartners(context.Background()))
	if owed["USD"] != 34000 {
		t.Fatalf("owed %+v", owed)
	}
}
