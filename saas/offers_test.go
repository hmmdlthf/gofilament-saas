package saas_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/golaravel/gofilament-saas/saas"
)

const day = 24 * time.Hour

// offerPrices are LKR-like prices: monthly 2500 and 6500, and 25000 a year.
func offerPrices(t *testing.T, e *env, trial int) (lite, pro, liteYear *saas.Price) {
	t.Helper()
	ctx := context.Background()
	mk := func(plan *saas.Plan, amount int64, every saas.Interval) *saas.Price {
		p, err := e.b.CreatePrice(ctx, saas.Price{PlanID: plan.ID, Currency: "USD", Amount: amount, Interval: every, Collection: saas.CollectInvoice})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	l, err := e.b.SavePlan(ctx, &saas.Plan{Key: "lite-o", Name: "Lite", Public: true, TrialDays: trial})
	if err != nil {
		t.Fatal(err)
	}
	p, err := e.b.SavePlan(ctx, &saas.Plan{Key: "pro-o", Name: "ProO", Public: true, TrialDays: trial})
	if err != nil {
		t.Fatal(err)
	}
	return mk(l, 2500, saas.Monthly), mk(p, 6500, saas.Monthly), mk(l, 25000, saas.Yearly)
}

func (e *env) offer(t *testing.T, o saas.Offer) *saas.Offer {
	t.Helper()
	if o.Key == "" {
		o.Key = "christmas"
	}
	if o.Name == "" {
		o.Name = "Christmas offer"
	}
	if o.Months == 0 {
		o.Months = 12
	}
	if o.EndsAt.IsZero() {
		o.EndsAt = e.clock.now().Add(day)
	}
	got, err := e.b.SaveOffer(context.Background(), &o)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// bills runs billing day by day for days, paying every invoice, and returns
// what each new bill came to.
func (e *env) bills(t *testing.T, id string, days int) []int64 {
	t.Helper()
	ctx := context.Background()
	var out []int64
	last := e.sub(t, id).LatestInvoiceID
	for range days {
		e.clock.add(day)
		if _, err := e.b.RunDue(ctx); err != nil {
			t.Fatal(err)
		}
		if s := e.sub(t, id); s.LatestInvoiceID != last {
			last = s.LatestInvoiceID
			out = append(out, e.invoice(t, last).Total)
			e.payInvoice(t, last)
		}
	}
	return out
}

func (e *env) offerNotices(t *testing.T) *[]string {
	t.Helper()
	out := &[]string{}
	e.ev.Listen(saas.EventOfferEnding, func(v any) error {
		*out = append(*out, v.(saas.Event).Reason)
		return nil
	})
	return out
}

// Signing up on the last day, with a 14-day trial, gives 12 bills at the
// offer price and then the normal price.
func TestOfferYear(t *testing.T) {
	for _, start := range []time.Time{
		time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC),
		time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC), // the first bill is on the 31st
	} {
		e := newEnv(t)
		e.clock.t = start
		ctx := context.Background()
		lite, pro, _ := offerPrices(t, e, 14)
		told := e.offerNotices(t)
		o := e.offer(t, saas.Offer{Deals: []saas.OfferDeal{{PriceID: lite.ID, Kind: saas.DealPrice, Value: 1500},
			{PriceID: pro.ID, Kind: saas.DealPercent, Value: 40}}})
		s, err := e.b.Subscribe(ctx, e.customer(t, "a").ID, saas.SubscribeRequest{PriceID: lite.ID, OfferID: o.ID})
		if err != nil {
			t.Fatal(err)
		}
		if s.Offer == nil || !s.Offer.From.Equal(s.TrialEnd) || !s.Offer.RefusesReferral || s.Offer.Prices[pro.ID] != 3900 {
			t.Fatalf("held offer %+v", s.Offer)
		}
		if v, until, then, ok := e.b.OfferPrice(ctx, s); !ok || v != 1500 || then.Amount != 2500 || !until.Equal(s.Offer.Until) {
			t.Fatalf("offer price %d %v %v", v, until, ok)
		}
		// the offer changing or closing doesn't touch who has it
		o.Deals[0].Value, o.Months = 2000, 1
		if o, err = e.b.SaveOffer(ctx, o); err != nil {
			t.Fatal(err)
		}
		if _, err := e.b.SetOfferEnd(ctx, o.ID, e.clock.now()); err != nil {
			t.Fatal(err)
		}
		got := e.bills(t, s.ID, 14+366+62)
		if len(got) < 14 {
			t.Fatalf("%s: %d bills %v", start, len(got), got)
		}
		for i, v := range got {
			if want := map[bool]int64{true: 1500, false: 2500}[i < 12]; v != want {
				t.Fatalf("%s: bill %d is %d, want %d (%v)", start, i+1, v, want, got)
			}
		}
		if len(*told) != 2 || (*told)[0] != "30" || (*told)[1] != "7" {
			t.Fatalf("notices %v", *told)
		}
		if _, _, _, ok := e.b.OfferPrice(ctx, e.sub(t, s.ID)); ok {
			t.Fatal("the offer price still shows after its end")
		}
	}
}

func TestOfferLines(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	lite, _, _ := offerPrices(t, e, 0)
	o := e.offer(t, saas.Offer{Deals: []saas.OfferDeal{{PriceID: lite.ID, Kind: saas.DealAmount, Value: 1000}}})
	s, err := e.b.Subscribe(ctx, e.customer(t, "a").ID, saas.SubscribeRequest{PriceID: lite.ID, OfferID: o.ID})
	if err != nil {
		t.Fatal(err)
	}
	l := e.invoice(t, s.LatestInvoiceID).Lines[0]
	if l.Description != "Lite (Christmas offer)" || l.UnitAmount != 2500 || l.Discount != 1000 || l.Net != 1500 {
		t.Fatalf("line %+v", l)
	}
	m, err := e.b.Metrics(ctx)
	if err != nil || m.MRR["USD"] != 1500 {
		t.Fatalf("mrr %v %v", m.MRR, err)
	}
	// a reseller's own price wins over the offer
	e.b.UsePricer(func(context.Context, *saas.Subscription, *saas.Price, time.Time) (saas.PriceOverride, bool) {
		return saas.PriceOverride{Amount: 4000, Cost: 2000}, true
	})
	e.payInvoice(t, s.LatestInvoiceID)
	if got := e.bills(t, s.ID, 32); len(got) != 1 || got[0] != 4000 {
		t.Fatalf("reseller bill %v", got)
	}
}

func TestOfferWindow(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	lite, pro, _ := offerPrices(t, e, 14)
	now := e.clock.now()
	deal := []saas.OfferDeal{{PriceID: lite.ID, Kind: saas.DealPrice, Value: 1500}}
	o := e.offer(t, saas.Offer{Deals: deal, Public: true, StartsAt: now.Add(day), EndsAt: now.Add(2 * day)})
	state := func(want saas.OfferState, live int) {
		t.Helper()
		got, err := e.b.OfferByKey(ctx, " Christmas ")
		if err != nil || got.State(e.clock.now()) != want {
			t.Fatalf("state %v %v, want %s", got, err, want)
		}
		if l, _ := e.b.LiveOffers(ctx); len(l) != live {
			t.Fatalf("%d live offers, want %d", len(l), live)
		}
	}
	refused := func(priceID string, seen time.Time) {
		t.Helper()
		if err := e.b.CheckOffer(ctx, o.ID, priceID, seen); !errors.Is(err, saas.ErrOffer) {
			t.Fatalf("check: %v", err)
		}
	}
	state(saas.OfferScheduled, 0)
	refused(lite.ID, time.Time{})
	e.clock.add(day)
	state(saas.OfferLive, 1)
	refused(pro.ID, time.Time{})
	if _, err := e.b.PauseOffer(ctx, o.ID, true); err != nil {
		t.Fatal(err)
	}
	state(saas.OfferPaused, 0)
	refused(lite.ID, time.Time{})
	if _, err := e.b.PauseOffer(ctx, o.ID, false); err != nil {
		t.Fatal(err)
	}
	opened := e.clock.now().Add(day - time.Minute)
	e.clock.add(day)
	state(saas.OfferClosed, 0)
	refused(lite.ID, time.Time{})
	// opened just before it closed, sent just after
	if err := e.b.CheckOffer(ctx, o.ID, lite.ID, opened); err != nil {
		t.Fatal(err)
	}
	c := e.customer(t, "a")
	if _, err := e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: lite.ID, OfferID: o.ID}); !errors.Is(err, saas.ErrOffer) {
		t.Fatalf("closed offer: %v", err)
	}
	// extending opens it again
	if _, err := e.b.SetOfferEnd(ctx, o.ID, e.clock.now().Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	state(saas.OfferLive, 1)
	if _, err := e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: lite.ID, OfferID: o.ID}); err != nil {
		t.Fatal(err)
	}

	for name, bad := range map[string]saas.Offer{
		"dearer":     {Key: "a", Name: "a", Months: 1, EndsAt: now, Deals: []saas.OfferDeal{{PriceID: lite.ID, Kind: saas.DealPrice, Value: 2500}}},
		"below zero": {Key: "a", Name: "a", Months: 1, EndsAt: now, Deals: []saas.OfferDeal{{PriceID: lite.ID, Kind: saas.DealAmount, Value: 2501}}},
		"percent":    {Key: "a", Name: "a", Months: 1, EndsAt: now, Deals: []saas.OfferDeal{{PriceID: lite.ID, Kind: saas.DealPercent, Value: 101}}},
		"twice":      {Key: "a", Name: "a", Months: 1, EndsAt: now, Deals: append(deal, deal...)},
		"no end":     {Key: "a", Name: "a", Months: 1, Deals: deal},
		"no months":  {Key: "a", Name: "a", EndsAt: now, Deals: deal},
		"backwards":  {Key: "a", Name: "a", Months: 1, StartsAt: now, EndsAt: now, Deals: deal},
		"used key":   {Key: "christmas", Name: "a", Months: 1, EndsAt: now, Deals: deal},
		"bad key":    {Key: "a b", Name: "a", Months: 1, EndsAt: now, Deals: deal},
		"no deals":   {Key: "a", Name: "a", Months: 1, EndsAt: now},
	} {
		if _, err := e.b.SaveOffer(ctx, &bad); !errors.Is(err, saas.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Only MaxTaken customers get it, however many sign up at once.
func TestOfferLimitIsExact(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	lite, _, _ := offerPrices(t, e, 14)
	o := e.offer(t, saas.Offer{MaxTaken: 3, Deals: []saas.OfferDeal{{PriceID: lite.ID, Kind: saas.DealPrice, Value: 1500}}})
	var ids []string
	for i := range 8 {
		ids = append(ids, e.customer(t, string(rune('a'+i))).ID)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	got := 0
	for _, id := range ids {
		wg.Go(func() {
			_, err := e.b.Subscribe(ctx, id, saas.SubscribeRequest{PriceID: lite.ID, OfferID: o.ID})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				got++
			} else if !errors.Is(err, saas.ErrOffer) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	o, err := e.b.Offer(ctx, o.ID)
	if err != nil || got != 3 || o.Taken != 3 || o.State(e.clock.now()) != saas.OfferFull {
		t.Fatalf("%d got it, taken %d, %v", got, o.Taken, err)
	}
}

func TestOfferPlanChanges(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	lite, pro, year := offerPrices(t, e, 0)
	o := e.offer(t, saas.Offer{Deals: []saas.OfferDeal{{PriceID: lite.ID, Kind: saas.DealPrice, Value: 1500},
		{PriceID: pro.ID, Kind: saas.DealPrice, Value: 3900}, {PriceID: year.ID, Kind: saas.DealPrice, Value: 20000}}})
	s, err := e.b.Subscribe(ctx, e.customer(t, "a").ID, saas.SubscribeRequest{PriceID: lite.ID, OfferID: o.ID})
	if err != nil {
		t.Fatal(err)
	}
	e.payInvoice(t, s.LatestInvoiceID)
	// halfway: both sides of the change are at the offer's prices
	half := s.CurrentPeriodEnd.Sub(s.CurrentPeriodStart) / 2
	e.clock.add(half)
	if s, err = e.b.ChangePlan(ctx, s.ID, saas.ChangeRequest{PriceID: pro.ID}); err != nil {
		t.Fatal(err)
	}
	if inv := e.invoice(t, s.LatestInvoiceID); inv.Total != (3900-1500)/2 {
		t.Fatalf("upgrade bill %d %+v", inv.Total, inv.Lines)
	}
	e.payInvoice(t, s.LatestInvoiceID)
	if got := e.bills(t, s.ID, 17); len(got) != 1 || got[0] != 3900 {
		t.Fatalf("next bill %v", got)
	}
	// going yearly mid-offer leaves it, or the discount would run far longer
	now := false
	if s, err = e.b.ChangePlan(ctx, s.ID, saas.ChangeRequest{PriceID: year.ID, AtPeriodEnd: &now}); err != nil {
		t.Fatal(err)
	}
	if l := lineOf(e.invoice(t, s.LatestInvoiceID), "Lite"); l == nil || l.Net != 25000 || s.Offer != nil {
		t.Fatalf("yearly line %+v offer %+v", l, s.Offer)
	}

	// in the trial the customer may still choose: the first yearly bill has it
	trial := 14
	s, err = e.b.Subscribe(ctx, e.customer(t, "b").ID, saas.SubscribeRequest{PriceID: lite.ID, OfferID: o.ID, TrialDays: &trial, OfferSeen: s.CreatedAt})
	if err != nil {
		t.Fatal(err)
	}
	if s, err = e.b.ChangePlan(ctx, s.ID, saas.ChangeRequest{PriceID: year.ID}); err != nil {
		t.Fatal(err)
	}
	if got := e.bills(t, s.ID, 14+366); len(got) != 2 || got[0] != 20000 || got[1] != 25000 {
		t.Fatalf("yearly bills %v", got)
	}
}

func TestGiveAndEndOffer(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	lite, _, _ := offerPrices(t, e, 0)
	o := e.offer(t, saas.Offer{Months: 3, EndsAt: e.clock.now().Add(-day), Deals: []saas.OfferDeal{{PriceID: lite.ID, Kind: saas.DealPrice, Value: 1500}}})
	s, err := e.b.Subscribe(ctx, e.customer(t, "a").ID, saas.SubscribeRequest{PriceID: lite.ID})
	if err != nil {
		t.Fatal(err)
	}
	e.payInvoice(t, s.LatestInvoiceID)
	// staff can give a closed offer; the period already billed stays
	if s, err = e.b.GiveOffer(ctx, s.ID, o.ID); err != nil {
		t.Fatal(err)
	}
	if !s.Offer.From.Equal(s.CurrentPeriodEnd) {
		t.Fatalf("starts %s", s.Offer.From)
	}
	if _, err := e.b.GiveOffer(ctx, s.ID, o.ID); !errors.Is(err, saas.ErrInvalid) {
		t.Fatalf("given twice: %v", err)
	}
	if got := e.bills(t, s.ID, 31); len(got) != 1 || got[0] != 1500 {
		t.Fatalf("first offer bill %v", got)
	}
	if s, err = e.b.EndOffer(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if got := e.bills(t, s.ID, 31); len(got) != 1 || got[0] != 2500 {
		t.Fatalf("bill after ending %v", got)
	}
	if _, err := e.b.EndOffer(ctx, s.ID); !errors.Is(err, saas.ErrStatus) {
		t.Fatalf("ended twice: %v", err)
	}
	// given and taken back before it started
	if _, err = e.b.GiveOffer(ctx, s.ID, o.ID); err != nil {
		t.Fatal(err)
	}
	if s, err = e.b.EndOffer(ctx, s.ID); err != nil || s.Offer != nil {
		t.Fatalf("%v %v", s.Offer, err)
	}
	if _, err := e.b.Cancel(ctx, s.ID, false, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.b.GiveOffer(ctx, s.ID, o.ID); !errors.Is(err, saas.ErrStatus) {
		t.Fatalf("given to a canceled one: %v", err)
	}
}
