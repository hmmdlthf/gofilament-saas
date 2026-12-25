package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"sort"
	"time"

	"github.com/golaravel/gofilament-affiliates/partners"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
)

// Seed fills a fresh App with the sample data: three plans, a few dozen
// customers in every state, and the partners with their history. It
// replays about a year on the App's clock, so every record is made by the
// managers' own calls at a date relative to now, and the result is the
// same on every reset (a fixed random seed picks names and amounts).
//
// Partners, plans and tiers get their IDs from the managers; look them up
// by email or key.
func Seed(ctx context.Context, a *App, now time.Time) error {
	s := &seeder{ctx: ctx, a: a, b: a.Billing, m: a.Partners, now: now,
		rnd: rand.New(rand.NewPCG(2026, 1220)), prices: map[string]*saas.Price{}, plans: map[string]*saas.Plan{}}
	s.names = s.rnd.Perm(len(companyNames))
	thisMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	s.lastMonth = thisMonth.AddDate(0, -1, 0)

	s.at(now.AddDate(-1, 0, 0))
	for _, step := range []func() error{s.setupBilling, s.setupProgram, s.onboard} {
		if err := step(); err != nil {
			return err
		}
	}
	s.direct()
	s.agentHistory()
	s.resellerHistory()
	s.distributorHistory()
	s.secondAgent()
	if err := s.run(); err != nil {
		return err
	}
	s.at(now)
	return s.finish()
}

// seeder carries the seed's state.
type seeder struct {
	ctx       context.Context
	a         *App
	b         *saas.Billing
	m         *partners.Manager
	now       time.Time
	lastMonth time.Time // the first of last month
	rnd       *rand.Rand
	names     []int // a shuffled order of companyNames
	next      int
	events    []event

	plans              map[string]*saas.Plan  // by key
	prices             map[string]*saas.Price // "starter/month"
	silver             *partners.Tier
	ari, rae, dan, sub *partners.Partner
	bea                *partners.Partner // a second agent, not a seat
}

// event is one dated step of the history.
type event struct {
	at   time.Time
	name string
	fn   func() error
}

func (s *seeder) at(t time.Time) { s.a.clock.set(t) }

// ago is now less days.
func (s *seeder) ago(days int) time.Time { return s.now.AddDate(0, 0, -days) }

// on schedules fn at t.
func (s *seeder) on(t time.Time, name string, fn func() error) {
	s.events = append(s.events, event{at: t, name: name, fn: fn})
}

// run plays the events in date order with the clock at each one's date.
func (s *seeder) run() error {
	sort.SliceStable(s.events, func(i, j int) bool { return s.events[i].at.Before(s.events[j].at) })
	for _, e := range s.events {
		s.at(e.at)
		if err := e.fn(); err != nil {
			return fmt.Errorf("seed: %s: %w", e.name, err)
		}
	}
	return nil
}

// company is the next fictional company name.
func (s *seeder) company() string {
	n := companyNames[s.names[s.next%len(s.names)]]
	s.next++
	return n
}

// days is a whole number of days in [lo, hi].
func (s *seeder) days(lo, hi int) int { return lo + s.rnd.IntN(hi-lo+1) }

// plan is a random plan key, starter the likeliest.
func (s *seeder) plan() string {
	switch n := s.rnd.IntN(10); {
	case n < 5:
		return "starter"
	case n < 8:
		return "team"
	default:
		return "business"
	}
}

var noTrial = new(int)

func (s *seeder) setupBilling() error {
	for i, p := range []struct {
		key, name, desc string
		monthly         int64
	}{
		{"starter", "Starter", "For small teams getting started", 1900},
		{"team", "Team", "Collaboration for growing teams", 4900},
		{"business", "Business", "Advanced controls and priority support", 12900},
	} {
		plan, err := s.b.SavePlan(s.ctx, &saas.Plan{Key: p.key, Name: p.name, Description: p.desc, Public: true, TrialDays: 14, Sort: i})
		if err != nil {
			return err
		}
		s.plans[p.key] = plan
		for _, pr := range []saas.Price{
			{PlanID: plan.ID, Currency: "USD", Amount: p.monthly, Interval: saas.Monthly},
			{PlanID: plan.ID, Currency: "USD", Amount: p.monthly * 10, Interval: saas.Yearly},
		} {
			price, err := s.b.CreatePrice(s.ctx, pr)
			if err != nil {
				return err
			}
			s.prices[p.key+"/"+string(pr.Interval)] = price
		}
	}
	return nil
}

// customer is a new direct customer of a company.
func (s *seeder) customer(name string) (*saas.Customer, error) {
	tenant := s.a.names.customer(name)
	return s.b.EnsureCustomer(s.ctx, saas.Customer{TenantID: tenant, Name: name, Email: "billing@" + tenant + ".test",
		Country: countries[s.rnd.IntN(len(countries))], Currency: "USD"})
}

// subscribe subscribes a customer without a trial and pays the first
// invoice by bank transfer.
func (s *seeder) subscribe(c *saas.Customer, price string) (*saas.Subscription, error) {
	sub, err := s.b.Subscribe(s.ctx, c.ID, saas.SubscribeRequest{PriceID: s.prices[price].ID, TrialDays: noTrial})
	if err != nil {
		return nil, err
	}
	return sub, s.pay(sub.ID)
}

// pay records the subscription's open invoice as paid by bank transfer:
// a live payment, not the test gateway's, so commissions on it count.
func (s *seeder) pay(subID string) error {
	sub, err := s.b.Subscription(s.ctx, subID)
	if err != nil {
		return err
	}
	ictx := invoice.ForPlatform(s.ctx)
	inv, err := s.b.Invoices().Invoice(ictx, sub.LatestInvoiceID)
	if err != nil {
		return err
	}
	if inv.Status != invoice.Open {
		return nil
	}
	_, err = s.b.Invoices().RecordPayment(ictx, inv.ID, invoice.PaymentRecord{Ref: "bank-" + inv.ID, Amount: inv.AmountDue,
		Method: "bank_transfer", Note: "Bank transfer"})
	return err
}

// direct schedules the platform's own customers: northwind, and others
// trialing, active, past due and canceled.
func (s *seeder) direct() {
	s.on(s.ago(12), "northwind", func() error {
		c, err := s.b.EnsureCustomer(s.ctx, saas.Customer{TenantID: "northwind", Name: "Northwind Traders",
			Email: "owner@northwind.test", Country: "US", Currency: "USD"})
		if err != nil {
			return err
		}
		_, err = s.subscribe(c, "starter/month")
		return err
	})
	start := func(name string, at time.Time, fn func(c *saas.Customer) error) {
		company := s.company()
		s.on(at, name+" "+company, func() error {
			c, err := s.customer(company)
			if err != nil {
				return err
			}
			return fn(c)
		})
	}
	for range 6 { // active, monthly
		price := s.plan() + "/month"
		start("monthly", s.ago(s.days(1, 27)), func(c *saas.Customer) error { _, err := s.subscribe(c, price); return err })
	}
	for range 4 { // active, yearly
		price := s.plan() + "/year"
		start("yearly", s.ago(s.days(30, 300)), func(c *saas.Customer) error { _, err := s.subscribe(c, price); return err })
	}
	for i := range 4 { // trialing; one moves up a plan during the trial
		price := s.plan() + "/month"
		var sub *saas.Subscription
		start("trial", s.ago(s.days(2, 12)), func(c *saas.Customer) error {
			var err error
			sub, err = s.b.Subscribe(s.ctx, c.ID, saas.SubscribeRequest{PriceID: s.prices[price].ID})
			return err
		})
		if i == 0 {
			s.on(s.ago(1), "trial upgrade", func() error {
				_, err := s.b.ChangePlan(s.ctx, sub.ID, saas.ChangeRequest{PriceID: s.prices["business/month"].ID})
				return err
			})
		}
	}
	for _, d := range []int{40, 38} { // past due: the renewal finds no card
		price := s.plan() + "/month"
		start("past due", s.ago(d), func(c *saas.Customer) error { _, err := s.subscribe(c, price); return err })
	}
	s.on(s.ago(7), "renewals", func() error { _, err := s.b.RunDue(s.ctx); return err })
	for i, d := range []int{20, 16, 25} { // canceled, and one canceling at the period end
		var sub *saas.Subscription
		atEnd := i == 2
		start("canceled", s.ago(d), func(c *saas.Customer) error {
			var err error
			sub, err = s.subscribe(c, "starter/month")
			return err
		})
		s.on(s.ago(d-10), "cancel", func() error {
			reason := "Moved to another tool"
			if atEnd {
				reason = "Budget cuts"
			}
			_, err := s.b.Cancel(s.ctx, sub.ID, atEnd, reason)
			return err
		})
	}
}

// finish runs what happens today: statements close, a payout batch is
// drafted.
func (s *seeder) finish() error {
	if _, err := s.m.CloseStatements(s.ctx); err != nil {
		return err
	}
	if _, _, err := s.m.CreatePayoutBatches(s.ctx, "Partner payouts "+s.now.Format("January 2006"), staff); err != nil {
		return err
	}
	return nil
}

const staff = "admin@cloudly.test"

var countries = []string{"US", "GB", "DE", "NL", "CA", "AU", "IE", "SE"}

// companyNames are obviously fictional companies.
var companyNames = []string{
	"Acorn & Ash Bakery", "Brightwater Labs", "Copperleaf Design", "Driftwood Analytics", "Ember Lane Coffee",
	"Foxglove Studio", "Granite Peak Outfitters", "Hollow Oak Games", "Inkwell Press", "Juniper Health",
	"Kestrel Logistics", "Lantern Bay Hotels", "Mossy Stone Gardens", "Nimbus Kite Co", "Orchard Row Legal",
	"Pebblebrook Dental", "Quillfeather Books", "Redfern Robotics", "Saltmarsh Surf", "Tidewater Clinics",
	"Umber Fox Media", "Velvet Moth Records", "Willowbend Farms", "Xylo Music School", "Yellowpine Realty",
	"Zephyr Bikes", "Amberline Travel", "Bramblewood Tea", "Cinderhill Pottery", "Dappled Light Photo",
	"Evergale Energy", "Fernhollow Yoga", "Gildedwing Events", "Harborlight Supply", "Ironbark Fitness",
	"Jadecrest Finance", "Kindlewood Toys", "Lumenfield Optics", "Marigold Kitchens", "Northstar Pickles",
}
