package partners_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/golaravel/gofilament-affiliates/partners"
	"github.com/golaravel/gofilament-saas/saas"
)

// activeDistributor is Dist Co, active, buying Pro from the platform at
// $65 and selling it to its resellers at $75.
func activeDistributor(t *testing.T, e *env) *partners.Partner {
	t.Helper()
	ctx := context.Background()
	m := e.m
	open(t, m, partners.Distributor)
	must(m.PublishAgreement(ctx, partners.Agreement{Kind: partners.Distributor, Title: "Distribution", Body: "{{partner.name}}"}))
	d := must(m.Apply(ctx, partners.Application{Kind: partners.Distributor, Name: "Dist Co", Email: "ops@dist.test", Country: "DE",
		TaxID: "DE1", Address: "Hauptstr. 1"}))
	d = must(m.Approve(ctx, d.ID, partners.ApproveRequest{}))
	must(m.Accept(ctx, d.ID, must(m.CurrentAgreements(ctx, d))[0].ID, partners.AcceptInfo{UserID: "d1"}))
	d = must(m.CompleteStep(ctx, d.ID, partners.StepBilling, true, "staff"))
	must(m.SavePriceList(ctx, &partners.PriceList{Name: "Platform to Dist", PartnerID: d.ID, Items: map[string]int64{e.pro.ID: 6500}}))
	return d
}

func TestDistributorResellerOwnPrices(t *testing.T) {
	e, _ := partnerBillsEnv(t)
	ctx := context.Background()
	m := e.m
	d := activeDistributor(t, e)
	// it can't sell below what it pays
	if _, err := m.SavePriceList(ctx, &partners.PriceList{Name: "Too low", OwnerID: d.ID, Items: map[string]int64{e.pro.ID: 6000}}); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("below its own cost: %v", err)
	}
	dl := must(m.SavePriceList(ctx, &partners.PriceList{Name: "Dist resellers", OwnerID: d.ID, Items: map[string]int64{e.pro.ID: 7500}}))

	inv, _ := must2(m.InviteResellerAs(ctx, d.ID, "shop@reseller.test", "Shop", partners.PartnerPrice))
	r := must(m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: "Shop", Email: "shop@reseller.test", Country: "DE",
		TaxID: "DE2", Address: "Weg 2", Invite: inv.ID}))
	r = must(m.Approve(ctx, r.ID, partners.ApproveRequest{BillingMode: partners.PartnerPrice}))
	if r.ParentID != d.ID || r.Mode() != partners.PartnerPrice {
		t.Fatalf("reseller %+v", r)
	}
	// its wholesale amount is the distributor's price list
	if _, err := m.SetSellPrice(ctx, r.ID, e.pro.ID, 7400, 0, "r1"); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("below the distributor's price: %v", err)
	}
	must(m.SetSellPrice(ctx, r.ID, e.pro.ID, 12000, 30000, "r1"))
	if list, _, _ := m.Agreements(ctx, partners.AgreementQuery{Kind: partners.Reseller}); len(list) == 0 {
		must(m.PublishAgreement(ctx, partners.Agreement{Kind: partners.Reseller, Title: "Reseller", Body: "x"}))
	}
	must(m.Accept(ctx, r.ID, must(m.CurrentAgreements(ctx, r))[0].ID, partners.AcceptInfo{UserID: "r1"}))
	r = must(m.CompleteStep(ctx, r.ID, partners.StepPayoutAccount, true, "dist"))
	if r.Status != partners.Active {
		t.Fatalf("reseller %s", r.Status)
	}

	e.customer(t, "acme")
	must(m.AttributeManual(ctx, "acme", r.ID, "dist"))
	c := must(e.b.CustomerByTenant(ctx, "acme"))
	s := must(e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: e.pro.ID}))
	e.payNext(t, s.ID) // $120 + $300 setup
	rc := e.comms(partners.CommissionQuery{PartnerID: r.ID})
	dc := e.comms(partners.CommissionQuery{PartnerID: d.ID})
	// the reseller keeps $120 − $75 and the setup fee; the distributor $75 − $65; we keep $65
	if len(rc) != 1 || rc[0].Kind != partners.KindCollection || rc[0].Cost != 7500 || rc[0].Amount != 4500+30000 {
		t.Fatalf("reseller's collection %+v", rc)
	}
	if len(dc) != 1 || dc[0].Kind != partners.KindSupply || dc[0].Base != 7500 || dc[0].Cost != 6500 || dc[0].Amount != 1000 ||
		dc[0].Label() != "From your resellers" || dc[0].Status != partners.Pending {
		t.Fatalf("distributor's share %+v", dc)
	}
	if b := e.balance(t, d.ID); b.Pending != 1000 {
		t.Fatalf("distributor balance %+v", b)
	}
	e.clock.add(31 * 24 * time.Hour)
	must(m.RunDue(ctx))
	if b := e.balance(t, d.ID); b.Payable != 1000 {
		t.Fatalf("after the hold %+v", b)
	}

	// the distributor raising its price raises the reseller's too
	dl.Items[e.pro.ID] = 13000
	must(m.SavePriceList(ctx, dl))
	r = must(m.Partner(ctx, r.ID))
	if h := r.SellPrices[e.pro.ID]; h[len(h)-1].Amount != 13000 {
		t.Fatalf("price not raised: %+v", h)
	}
}

func TestDowngradeCreditFromReseller(t *testing.T) {
	e, tpl := priceEnv(t)
	ctx := context.Background()
	plan := must(e.b.SavePlan(ctx, &saas.Plan{Key: "lite", Name: "Lite", Public: true}))
	lite := must(e.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: 5000, Collection: saas.CollectInvoice}))
	tpl.Items[lite.ID] = 3000
	must(e.m.SavePriceList(ctx, tpl))
	r, s := priceCustomer(t, e) // Pro at $120 ($80 wholesale)
	l := ownList(t, e, r)
	l.Items[lite.ID] = 3000
	must(e.m.SavePriceList(ctx, l))
	must(e.m.SetSellPrice(ctx, r.ID, lite.ID, 6000, 0, "r1"))
	e.payNext(t, s.ID)
	// halfway through, down to Lite: $60 back for Pro ($40 of it wholesale), $30 for Lite ($15)
	e.clock.t = s.CurrentPeriodStart.Add(s.CurrentPeriodEnd.Sub(s.CurrentPeriodStart) / 2)
	now := false
	s = must(e.b.ChangePlan(ctx, s.ID, saas.ChangeRequest{PriceID: lite.ID, AtPeriodEnd: &now}))
	c := must(e.b.CustomerByTenant(ctx, "acme"))
	if c.Credit["USD"] != 3000 || c.CreditCosts["USD"].Cost != 2500 {
		t.Fatalf("credit %v, its cost %+v", c.Credit, c.CreditCosts)
	}
	// the renewal takes the $30 off: $25 of it was ours, $5 the reseller's
	e.clock.t = s.CurrentPeriodEnd.Add(time.Hour)
	must(e.b.RunDue(ctx))
	inv := e.payNext(t, s.ID)
	var col *partners.Commission
	for _, x := range e.comms(partners.CommissionQuery{PartnerID: r.ID}) {
		if x.InvoiceID == inv.ID {
			col = x
		}
	}
	// $60 − $30 credit; cost $30 − $25: the reseller gets $25, not $30
	if inv.Total != 3000 || col == nil || col.Base != 3000 || col.Cost != 500 || col.Amount != 2500 {
		t.Fatalf("renewal total %d, collection %+v", inv.Total, col)
	}
	if c = must(e.b.CustomerByTenant(ctx, "acme")); c.Credit["USD"] != 0 || len(c.CreditCosts) != 0 {
		t.Fatalf("credit left %v %+v", c.Credit, c.CreditCosts)
	}
}

func TestTimelineApprovedWithoutInvitation(t *testing.T) {
	e := newEnv(t, partners.Config{Agents: true})
	ctx := context.Background()
	e.program(t, partners.Rule{Type: partners.Percent, Rate: 3000})
	p := e.activeAgent(t, "Open", "o@open.test")
	var approved string
	for _, x := range must(e.m.Timeline(ctx, p.ID)) {
		if strings.HasPrefix(x.Text, "Approved") {
			approved = x.Text
		}
	}
	if !strings.HasPrefix(approved, "Approved: 30% of monthly fees as commission") || strings.Contains(approved, "You'd") {
		t.Fatalf("approval line %q", approved)
	}
}
