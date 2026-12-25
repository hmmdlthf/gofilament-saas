package main

import (
	"fmt"
	"time"

	"github.com/golaravel/gofilament-affiliates/partners"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/hmmdlthf/golaravel/pkg/payment"
)

// The partner side of the seed: the program, the partners and what
// they did over the last months.

// setupProgram opens sign-up, publishes the agreements and saves the tiers
// and the agents' program.
func (s *seeder) setupProgram() error {
	ctx, m := s.ctx, s.m
	if _, err := m.UpdateSettings(ctx, func(set *partners.Settings) error {
		set.Join = map[partners.Kind]partners.JoinMode{partners.Agent: partners.JoinOpen, partners.Reseller: partners.JoinOpen,
			partners.Distributor: partners.JoinOpen}
		return nil
	}); err != nil {
		return err
	}
	for _, a := range []partners.Agreement{
		{Kind: partners.Agent, Title: "Cloudly agent agreement", Body: "{{partner.name}} refers customers to Cloudly and earns {{commission.rate}} of what they pay."},
		{Kind: partners.Reseller, Title: "Cloudly reseller agreement", Body: "{{partner.name}} resells Cloudly at {{tier.discount}} off list price."},
		{Kind: partners.Distributor, Title: "Cloudly distribution agreement", Body: "{{partner.name}} distributes Cloudly to its resellers."},
	} {
		if _, err := m.PublishAgreement(ctx, a); err != nil {
			return err
		}
	}
	revenue := func(min int64) []partners.Criterion {
		return []partners.Criterion{{Metric: partners.Revenue12M, Min: min, Currency: "USD"}}
	}
	for _, t := range []*partners.Tier{
		{Kind: partners.Agent, Key: "bronze", Name: "Bronze", Rank: 1, CommissionRate: 1500},
		{Kind: partners.Agent, Key: "silver", Name: "Silver", Rank: 2, CommissionRate: 2000, Criteria: revenue(500000)},
		{Kind: partners.Agent, Key: "gold", Name: "Gold", Rank: 3, CommissionRate: 2500, Criteria: revenue(2500000)},
		{Kind: partners.Reseller, Key: "registered", Name: "Registered", Rank: 1, Discount: 2000, PaymentTermsDays: 30},
		// The next tiers up, so Rae and Dan have one to work towards. Rae
		// bills her customers herself and Dan earns through his resellers,
		// so neither has revenue of their own: their criteria are customers
		// and time in the program, out of reach in the seed (and nothing
		// reviews tiers in the demo), so they stay on their first tiers.
		{Kind: partners.Reseller, Key: "preferred", Name: "Preferred", Rank: 2, Discount: 2500, PaymentTermsDays: 30,
			Criteria: []partners.Criterion{{Metric: partners.ActiveCustomers, Min: 10}, {Metric: partners.MonthsInProgram, Min: 12}}},
		{Kind: partners.Distributor, Key: "distributor", Name: "Distributor", Rank: 1, Discount: 3000, PaymentTermsDays: 30},
		{Kind: partners.Distributor, Key: "premier", Name: "Premier", Rank: 2, Discount: 3500, PaymentTermsDays: 45,
			Criteria: []partners.Criterion{{Metric: partners.MonthsInProgram, Min: 24}}},
	} {
		saved, err := m.SaveTier(ctx, t)
		if err != nil {
			return err
		}
		if saved.Key == "silver" {
			s.silver = saved
		}
	}
	_, err := m.SaveProgram(ctx, &partners.Program{Name: "Cloudly partner program", Default: true, AttributionDays: 90, HoldDays: 30,
		Threshold: map[string]int64{"USD": 5000}, Rules: []partners.Rule{{Type: partners.Percent, Duration: partners.Lifetime}}}) // at the tier's rate
	return err
}

// join takes a partner through applying, approval, the agreement and its
// last onboarding step (step "" sets up an active payout account on the
// test gateway instead), and checks it ends active.
func (s *seeder) join(app partners.Application, req partners.ApproveRequest, step string) (*partners.Partner, error) {
	ctx, m := s.ctx, s.m
	p, err := m.Apply(ctx, app)
	if err != nil {
		return nil, err
	}
	req.By = staff
	if p, err = m.Approve(ctx, p.ID, req); err != nil {
		return nil, err
	}
	cur, err := m.CurrentAgreements(ctx, p)
	if err != nil {
		return nil, err
	}
	for _, a := range cur {
		if _, err := m.Accept(ctx, p.ID, a.ID, partners.AcceptInfo{UserID: p.Email, IP: "203.0.113.10", UserAgent: "Cloudly demo"}); err != nil {
			return nil, err
		}
	}
	if step != "" {
		p, err = m.CompleteStep(ctx, p.ID, step, true, staff)
	} else if p, err = s.payoutAccount(p); err == nil {
		p, err = m.Refresh(ctx, p.ID)
	}
	if err != nil {
		return nil, err
	}
	if p.Status != partners.Active {
		steps, _ := m.Checklist(ctx, p.ID)
		return nil, fmt.Errorf("seed: %s is %s: %+v", p.Email, p.Status, steps)
	}
	return p, nil
}

// payoutAccount opens an active payout account on the test gateway.
func (s *seeder) payoutAccount(p *partners.Partner) (*partners.Partner, error) {
	if _, err := s.m.SetUpPayoutAccount(s.ctx, p.ID, "test", "USD", nil, p.Email); err != nil {
		return nil, err
	}
	return s.m.Partner(s.ctx, p.ID)
}

// onboard brings in Ari, Rae and Dan about a year ago.
func (s *seeder) onboard() error {
	ctx, m := s.ctx, s.m
	var err error
	s.at(s.ago(365))
	if s.ari, err = s.join(partners.Application{Kind: partners.Agent, Name: "Ari Agency", Contact: "Ari Agent", Email: "ari@agents.test",
		Country: "US", Address: "12 Referral Road, Portland"}, partners.ApproveRequest{}, ""); err != nil {
		return err
	}
	for _, c := range [][2]string{{"ari-cloudly", "Website"}, {"ari-podcast", "Podcast"}} {
		if _, err := m.CreateCode(ctx, s.ari.ID, c[0], c[1]); err != nil {
			return err
		}
	}
	s.at(s.ago(340))
	if s.ari, err = m.PinTier(ctx, s.ari.ID, s.silver.ID, "Launch partner", time.Time{}, staff); err != nil {
		return err
	}

	s.at(s.ago(330))
	if s.rae, err = s.join(partners.Application{Kind: partners.Reseller, Name: "StackShop", Contact: "Rae Reseller", Email: "rae@stackshop.test",
		Country: "GB", TaxID: "GB-DEMO-001", Address: "4 Market Lane, Leeds"}, partners.ApproveRequest{BillingMode: partners.PartnerBills},
		partners.StepBilling); err != nil {
		return err
	}
	if s.rae, err = s.payoutAccount(s.rae); err != nil {
		return err
	}

	s.at(s.ago(320))
	if s.dan, err = s.join(partners.Application{Kind: partners.Distributor, Name: "WideWave Distribution", Contact: "Dan Distributor",
		Email: "dan@widewave.test", Country: "DE", TaxID: "DE-DEMO-002", Address: "Wellenweg 8, Hamburg"}, partners.ApproveRequest{},
		partners.StepBilling); err != nil {
		return err
	}
	// Dan's payout account waits for onboarding at the (test) gateway: his
	// panel shows "Finish setting up" and "Finish at the gateway". (Rae
	// bills her customers herself, so her panel has no payout account
	// screen.)
	acct, err := s.a.Payments.CreatePayoutAccount(payment.ForPlatform(ctx), "test", payment.PayoutAccountRequest{
		Recipient: payment.Recipient{OwnerType: "partner", OwnerID: s.dan.ID, Name: s.dan.Name, Email: s.dan.Email,
			Country: s.dan.Country, Currency: "USD"},
		Data: map[string]string{payment.TestScenarioKey: payment.TestScenarioOnboarding}})
	if err != nil {
		return err
	}
	s.dan, err = m.SetPayoutAccount(ctx, s.dan.ID, acct.ID, s.dan.Email)
	return err
}

// agentHistory: customers Ari referred. The older ones' commissions were
// approved and partly paid out last month; what is left is owed, ending in
// .13 (the test gateway fails that payout); the newest are on hold.
func (s *seeder) agentHistory() {
	refer := func(at time.Time, price string, trial bool) {
		company := s.company()
		s.on(at, "referral "+company, func() error {
			c, err := s.customer(company)
			if err != nil {
				return err
			}
			if _, err := s.m.Attribute(s.ctx, partners.AttributeRequest{TenantID: c.TenantID, Code: "ari-cloudly",
				CustomerEmail: c.Email, CustomerLabel: c.Name}); err != nil {
				return err
			}
			if trial {
				_, err = s.b.Subscribe(s.ctx, c.ID, saas.SubscribeRequest{PriceID: s.prices[price].ID})
				return err
			}
			_, err = s.subscribe(c, price)
			return err
		})
	}
	l := s.lastMonth
	for i, d := range []int{60, 52, 44, 36} {
		price := []string{"team/year", "business/year"}[i%2]
		refer(l.AddDate(0, 0, -d), price, false)
	}
	s.on(l.AddDate(0, 0, 3), "approve commissions", func() error {
		list, _, err := s.m.Commissions(s.ctx, partners.CommissionQuery{PartnerID: s.ari.ID, Status: partners.Pending, PerPage: 100})
		if err != nil {
			return err
		}
		for _, c := range list {
			if _, err := s.m.ApproveCommission(s.ctx, c.ID, staff); err != nil {
				return err
			}
		}
		return nil
	})
	s.on(l.AddDate(0, 0, 12), "payout", func() error {
		var payable int64
		bals, err := s.m.Balances(s.ctx, s.ari.ID)
		if err != nil {
			return err
		}
		for _, b := range bals {
			if b.Currency == "USD" {
				payable = b.Payable
			}
		}
		left := max(payable/3, 5000)/100*100 + 13 // stays owed, and fails when sent
		if payable <= left {
			return fmt.Errorf("ari is owed only %d", payable)
		}
		_, err = s.m.RecordPayout(s.ctx, partners.PayoutRequest{PartnerID: s.ari.ID, Amount: payable - left, Currency: "USD",
			Method: "bank_transfer", Reference: "TRF-" + s.now.AddDate(0, -1, 0).Format("200601") + "-ARI", By: staff})
		return err
	})
	refer(s.ago(6), s.plan()+"/month", false)
	refer(s.ago(2), s.plan()+"/month", false)
	refer(s.ago(4), "team/month", true)
}

// resellerHistory: Rae's five customers (bluebird among them, billed to
// her), a customer she invited who hasn't answered, her access to
// bluebird, and her request to take northwind over.
func (s *seeder) resellerHistory() {
	l := s.lastMonth
	s.on(l.AddDate(0, 0, 1), "bluebird", func() error {
		c, err := s.b.EnsureCustomer(s.ctx, saas.Customer{TenantID: "bluebird", Name: "Bluebird Studio", Email: "owner@bluebird.test",
			Country: "GB", Currency: "USD"})
		if err != nil {
			return err
		}
		if _, err := s.m.AttributeManual(s.ctx, c.TenantID, s.rae.ID, staff); err != nil {
			return err
		}
		_, err = s.m.Order(s.ctx, s.rae.ID, c.TenantID, partners.OrderRequest{PriceID: s.prices["team/month"].ID, TrialDays: noTrial,
			By: s.rae.Email})
		return err
	})
	for _, d := range []int{4, 8, 13, 19} {
		s.order(func() *partners.Partner { return s.rae }, l.AddDate(0, 0, d))
	}
	invitee := s.company()
	s.on(s.ago(3), "invite "+invitee, func() error {
		_, err := s.m.InviteCustomer(s.ctx, s.rae.ID, partners.CustomerInviteRequest{Email: "hello@" + slug(invitee) + ".test",
			Name: invitee, Message: "We'd like to look after your Cloudly account."})
		return err
	})
	s.on(s.ago(2), "access to bluebird", func() error {
		g, err := s.m.RequestAccess(s.ctx, s.rae.ID, "bluebird", "owner", 30, "Setting up your workspace", s.rae.Email)
		if err != nil {
			return err
		}
		_, err = s.m.ApproveAccess(s.ctx, g.ID, "bluebird", "owner@bluebird.test")
		return err
	})
	s.on(s.ago(1), "transfer northwind", func() error {
		_, err := s.m.RequestTransfer(s.ctx, partners.TransferRequest{TenantID: "northwind", ToPartnerID: s.rae.ID,
			ByKind: partners.ByPartner, By: s.rae.Email, Note: "Northwind asked us to manage their account."})
		return err
	})
}

// order is a reseller (known by the time the order is due) creating a
// customer and ordering a plan for it.
func (s *seeder) order(reseller func() *partners.Partner, at time.Time) {
	company := s.company()
	price := s.plan() + "/month"
	if s.rnd.IntN(3) == 0 {
		price = s.plan() + "/year"
	}
	s.on(at, "order "+company, func() error {
		p, err := s.m.Partner(s.ctx, reseller().ID)
		if err != nil {
			return err
		}
		c, _, err := s.m.CreateCustomer(s.ctx, p.ID, partners.NewCustomer{Name: company, Email: "it@" + slug(company) + ".test",
			Country: countries[s.rnd.IntN(len(countries))], Currency: "USD"})
		if err != nil {
			return err
		}
		_, err = s.m.Order(s.ctx, p.ID, c.TenantID, partners.OrderRequest{PriceID: s.prices[price].ID, TrialDays: noTrial, By: p.Email})
		return err
	})
}

// distributorHistory: Dan's reseller joins, and orders for two customers
// last month, which closes into Dan's statement.
func (s *seeder) distributorHistory() {
	s.on(s.ago(200), "dan's reseller", func() error {
		inv, _, err := s.m.InviteResellerAs(s.ctx, s.dan.ID, "pat@pinecone.test", "Pinecone Resellers", partners.PartnerBills)
		if err != nil {
			return err
		}
		if s.sub, err = s.join(partners.Application{Kind: partners.Reseller, Name: "Pinecone Resellers", Contact: "Pat Pinecone",
			Email: "pat@pinecone.test", Country: "DE", TaxID: "DE-DEMO-003", Address: "Tannenstr. 3, Bremen", Invite: inv.ID},
			partners.ApproveRequest{}, partners.StepBilling); err != nil {
			return err
		}
		s.sub, err = s.payoutAccount(s.sub)
		return err
	})
	for _, d := range []int{6, 9} {
		s.order(func() *partners.Partner { return s.sub }, s.lastMonth.AddDate(0, 0, d))
	}
}

// secondAgent: Bea, an agent without a seat, so the payout batch has a
// payout that goes through next to Ari's .13 one. She joined in the
// spring and referred one yearly customer before last month; its
// commission is approved and owed (Bronze, 15% of 490.00: 73.50).
func (s *seeder) secondAgent() {
	s.on(s.ago(240), "bea joins", func() error {
		var err error
		if s.bea, err = s.join(partners.Application{Kind: partners.Agent, Name: "Bea Bridge Referrals", Contact: "Bea Bridge",
			Email: "bea@bridgereferrals.test", Country: "IE", Address: "7 Quay Street, Galway"}, partners.ApproveRequest{}, ""); err != nil {
			return err
		}
		_, err = s.m.CreateCode(s.ctx, s.bea.ID, "bea-bridge", "Newsletter")
		return err
	})
	company := s.company()
	s.on(s.lastMonth.AddDate(0, 0, -20), "bea's referral "+company, func() error {
		c, err := s.customer(company)
		if err != nil {
			return err
		}
		if _, err := s.m.Attribute(s.ctx, partners.AttributeRequest{TenantID: c.TenantID, Code: "bea-bridge",
			CustomerEmail: c.Email, CustomerLabel: c.Name}); err != nil {
			return err
		}
		_, err = s.subscribe(c, "team/year")
		return err
	})
	s.on(s.lastMonth.AddDate(0, 0, 3), "approve bea's commission", func() error {
		list, _, err := s.m.Commissions(s.ctx, partners.CommissionQuery{PartnerID: s.bea.ID, Status: partners.Pending, PerPage: 100})
		if err != nil {
			return err
		}
		for _, c := range list {
			if _, err := s.m.ApproveCommission(s.ctx, c.ID, staff); err != nil {
				return err
			}
		}
		return nil
	})
}
