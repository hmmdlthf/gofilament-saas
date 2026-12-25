package partners_test

import (
	"context"
	"testing"
	"time"

	"github.com/golaravel/gofilament-affiliates/partners"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
)

// setupEnv has an agent on a tier paying 20% monthly and 40% on setup
// fees, and two invoice-collected plans with setup fees: Standard ($100 a
// month, $500 setup) and Premium ($200, $750).
type setupEnv struct {
	*env
	std, premium *saas.Price
	agent        *partners.Partner
}

func newSetupEnv(t *testing.T, rule partners.Rule) *setupEnv {
	t.Helper()
	e := newEnv(t, partners.Config{Agents: true, Resellers: true})
	ctx := context.Background()
	must(e.m.SaveTier(ctx, &partners.Tier{Kind: partners.Agent, Key: "agent", Name: "Agent", Rank: 1,
		CommissionRate: 2000, SetupRate: 4000}))
	e.program(t, rule)
	mk := func(key string, amount, fee int64) *saas.Price {
		plan := must(e.b.SavePlan(ctx, &saas.Plan{Key: key, Name: key, Public: true}))
		return must(e.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: amount, SetupFee: fee,
			Collection: saas.CollectInvoice}))
	}
	se := &setupEnv{env: e, std: mk("std", 10000, 50000), premium: mk("premium", 20000, 75000)}
	se.agent = e.activeAgent(t, "Agency", "me@agency.test")
	return se
}

// referred is a customer the agent referred, subscribed to price.
func (se *setupEnv) referred(t *testing.T, tenant string, price *saas.Price) *saas.Subscription {
	t.Helper()
	ctx := context.Background()
	c := se.customer(t, tenant)
	code := must(se.m.Codes(ctx, se.agent.ID))[0]
	must(se.m.Attribute(ctx, partners.AttributeRequest{TenantID: tenant, Code: code.ID}))
	return must(se.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: price.ID}))
}

func checkCom(t *testing.T, c *partners.Commission, setupBase, setupAmount, base, amount int64) {
	t.Helper()
	if c.SetupBase != setupBase || c.SetupAmount != setupAmount || c.Base != base || c.Amount != amount {
		t.Fatalf("commission setup %d→%d, monthly %d, total %d: %+v", setupBase, setupAmount, base, amount, c)
	}
}

func TestCommissionSplitsSetup(t *testing.T) {
	se := newSetupEnv(t, partners.Rule{Type: partners.Percent, Duration: partners.Lifetime})
	s := se.referred(t, "acme", se.std)
	se.payNext(t, s.ID)
	list := se.comms(partners.CommissionQuery{PartnerID: se.agent.ID})
	if len(list) != 1 {
		t.Fatalf("%d commissions", len(list))
	}
	checkCom(t, list[0], 50000, 20000, 10000, 22000)
	if list[0].SetupRate != 4000 || list[0].Rate != 2000 {
		t.Fatalf("rates %+v", list[0])
	}
	// tier revenue counts the setup fee too
	if x := must(se.m.Metrics(context.Background(), se.agent.ID)); x.Revenue12M["USD"] != 60000 {
		t.Fatalf("revenue %v", x.Revenue12M)
	}
}

func TestMarginSplitsSetup(t *testing.T) {
	se := newSetupEnv(t, partners.Rule{Type: partners.Percent, Duration: partners.Lifetime})
	ctx := context.Background()
	must(se.m.SaveTier(ctx, &partners.Tier{Kind: partners.Reseller, Key: "resell", Name: "Resell", Rank: 1,
		Discount: 1500, SetupRate: 3000}))
	r := se.activeReseller(t, "Resell Ltd", "sales@resell.test", "")
	c := se.customer(t, "acme")
	must(se.m.AttributeManual(ctx, "acme", r.ID, "staff"))
	s := must(se.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: se.std.ID}))
	se.payNext(t, s.ID)
	list := se.comms(partners.CommissionQuery{PartnerID: r.ID})
	if len(list) != 1 {
		t.Fatalf("%d margins", len(list))
	}
	checkCom(t, list[0], 50000, 15000, 10000, 16500)
}

func TestCommissionPartPaid(t *testing.T) {
	se := newSetupEnv(t, partners.Rule{Type: partners.Percent, Duration: partners.Lifetime})
	s := se.referred(t, "acme", se.std)
	// half paid, the rest written off: the invoice counts as settled
	ctx := invoice.ForPlatform(context.Background())
	inv := must(se.inv.Invoice(ctx, must(se.b.Subscription(context.Background(), s.ID)).LatestInvoiceID))
	inv.AmountPaid = inv.Total / 2
	se.ev.Dispatch(invoice.EventPaid, invoice.Event{Invoice: inv})
	list := se.comms(partners.CommissionQuery{PartnerID: se.agent.ID})
	if len(list) != 1 {
		t.Fatalf("%d commissions", len(list))
	}
	checkCom(t, list[0], 25000, 10000, 5000, 11000)
}

func TestSetupEarnsAfterWindow(t *testing.T) {
	se := newSetupEnv(t, partners.Rule{Type: partners.Percent, Duration: partners.FirstPayment})
	ctx := context.Background()
	s := se.referred(t, "acme", se.std)
	se.payNext(t, s.ID)
	se.clock.add(5 * 24 * time.Hour)
	s = must(se.b.ChangePlan(ctx, s.ID, saas.ChangeRequest{PriceID: se.premium.ID}))
	se.payNext(t, s.ID)
	list := se.comms(partners.CommissionQuery{PartnerID: se.agent.ID})
	if len(list) != 2 {
		t.Fatalf("%d commissions after the upgrade", len(list))
	}
	var up *partners.Commission
	for _, c := range list {
		if c.SetupBase == 25000 {
			up = c
		}
	}
	if up == nil {
		t.Fatalf("no upgrade commission: %+v %+v", list[0], list[1])
	}
	checkCom(t, up, 25000, 10000, 0, 10000)
	// crediting the upgrade's prorated charge takes none of the setup part
	upInv := must(se.inv.Invoice(invoice.ForPlatform(ctx), up.InvoiceID))
	var prorated int64
	for _, l := range upInv.Lines {
		if l.Meta["fee"] != saas.FeeSetup {
			prorated += l.Net
		}
	}
	must2(se.inv.CreditNote(invoice.ForPlatform(ctx), upInv.ID, []invoice.Line{{Description: "Proration back", Amount: prorated}}, "proration"))
	for _, c := range se.comms(partners.CommissionQuery{PartnerID: se.agent.ID}) {
		if c.ID == up.ID && c.Net() != 10000 {
			t.Fatalf("setup commission clawed back by a monthly credit: net %d", c.Net())
		}
	}
	// a renewal has no setup fee: nothing
	se.clock.add(30 * 24 * time.Hour)
	if _, err := se.b.RunDue(ctx); err != nil {
		t.Fatal(err)
	}
	se.payNext(t, s.ID)
	if n := len(se.comms(partners.CommissionQuery{PartnerID: se.agent.ID})); n != 2 {
		t.Fatalf("renewal earned: %d commissions", n)
	}
}

func TestCreditLineReducesRecurring(t *testing.T) {
	se := newSetupEnv(t, partners.Rule{Type: partners.Percent, Duration: partners.Lifetime})
	ctx := context.Background()
	// the customer has $150 of credit from earlier plan changes
	c2 := se.customer(t, "beta")
	code := must(se.m.Codes(ctx, se.agent.ID))[0]
	must(se.m.Attribute(ctx, partners.AttributeRequest{TenantID: "beta", Code: code.ID}))
	must(se.b.UpdateCustomer(ctx, c2.ID, func(c *saas.Customer) error {
		c.Credit = map[string]int64{"USD": 15000}
		return nil
	}))
	s2 := must(se.b.Subscribe(ctx, c2.ID, saas.SubscribeRequest{PriceID: se.std.ID}))
	se.payNext(t, s2.ID)
	var got *partners.Commission
	for _, c := range se.comms(partners.CommissionQuery{PartnerID: se.agent.ID}) {
		if c.TenantID == "beta" {
			got = c
		}
	}
	if got == nil {
		t.Fatal("no commission")
	}
	// $500 setup + $100 monthly − $150 credit: the credit takes the monthly
	// part to 0 and $50 off the setup part
	checkCom(t, got, 45000, 18000, 0, 18000)
}

func TestClawbackPerPart(t *testing.T) {
	se := newSetupEnv(t, partners.Rule{Type: partners.Percent, Duration: partners.Lifetime})
	ctx := invoice.ForPlatform(context.Background())
	s := se.referred(t, "acme", se.std)
	inv := se.payNext(t, s.ID)
	// half the invoice, untagged: the monthly part first ($100, all of its
	// $20), then $200 of the $500 setup fee (40% of its $200: $80)
	must2(se.inv.CreditNote(ctx, inv.ID, []invoice.Line{{Description: "Half back", Amount: inv.Subtotal / 2}}, "half"))
	c := se.comms(partners.CommissionQuery{PartnerID: se.agent.ID})[0]
	if c.Net() != 12000 {
		t.Fatalf("after a half credit: net %d", c.Net())
	}
	// the setup fee alone credited back: the setup part goes, the monthly stays
	s2 := se.referred(t, "beta", se.std)
	inv2 := se.payNext(t, s2.ID)
	must2(se.inv.CreditNote(ctx, inv2.ID, []invoice.Line{{Description: "Setup fee waived", Amount: 50000,
		Meta: map[string]string{"fee": saas.FeeSetup}}}, "setup waived"))
	for _, c := range se.comms(partners.CommissionQuery{PartnerID: se.agent.ID}) {
		if c.InvoiceID == inv2.ID && c.Net() != 2000 {
			t.Fatalf("after the setup credit: net %d", c.Net())
		}
	}
	// an untagged credit of the whole invoice takes all of both parts
	s3 := se.referred(t, "gamma", se.std)
	inv3 := se.payNext(t, s3.ID)
	must2(se.inv.CreditNote(ctx, inv3.ID, []invoice.Line{{Description: "Refund", Amount: inv3.Subtotal}}, "refund"))
	for _, c := range se.comms(partners.CommissionQuery{PartnerID: se.agent.ID}) {
		if c.InvoiceID == inv3.ID && c.Net() != 0 {
			t.Fatalf("after a full refund: net %d", c.Net())
		}
	}
}

func TestOldInvoicesUnchanged(t *testing.T) {
	se := newSetupEnv(t, partners.Rule{Type: partners.Percent, Duration: partners.Lifetime})
	// an invoice from before line tags: one untagged line
	s := se.referred(t, "acme", se.pro)
	ctx := invoice.ForPlatform(context.Background())
	inv := must(se.inv.Invoice(ctx, must(se.b.Subscription(context.Background(), s.ID)).LatestInvoiceID))
	for i := range inv.Lines {
		delete(inv.Lines[i].Meta, "fee")
	}
	inv.AmountPaid, inv.Status = inv.Total, invoice.Paid
	se.ev.Dispatch(invoice.EventPaid, invoice.Event{Invoice: inv})
	c := se.comms(partners.CommissionQuery{PartnerID: se.agent.ID})[0]
	checkCom(t, c, 0, 0, 10000, 2000)
}
