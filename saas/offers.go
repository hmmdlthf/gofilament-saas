package saas

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// EventOfferEnding fires before a subscription's offer price ends
// (Options.OfferNotices). Its Event has the time the price goes back to
// normal in At and the days left in Reason.
const EventOfferEnding = "saas.offer.ending"

// ErrOffer is returned when an offer can't be taken: it is closed, not open
// yet, paused, full, or doesn't cover the price.
var ErrOffer = errors.New("saas: offer")

// DealKind is how an offer lowers a price.
type DealKind string

const (
	// DealPrice: the period costs Value (minor units).
	DealPrice DealKind = "price"
	// DealPercent: Value percent off.
	DealPercent DealKind = "percent"
	// DealAmount: Value (minor units) off.
	DealAmount DealKind = "amount"
)

// OfferDeal is what an offer does to one price.
type OfferDeal struct {
	PriceID string   `json:"price_id"`
	Kind    DealKind `json:"kind"`
	Value   int64    `json:"value"`
}

// amount is what p costs with the deal, per unit and period.
func (d OfferDeal) amount(p *Price) int64 {
	switch d.Kind {
	case DealPrice:
		return d.Value
	case DealPercent:
		return p.Amount - scale(p.Amount, d.Value, 100)
	case DealAmount:
		return p.Amount - d.Value
	}
	return p.Amount
}

// Offer is a limited-time lower price for new subscriptions: "LKR 1,500 a
// month for 12 months, for who signs up by Friday". A subscription started on
// it gets a copy (Subscription.Offer) and keeps it, whatever happens to the
// offer later. The months count from the first paid period, after a trial.
//
// It lowers the plan's price only: add-ons and setup fees stay as they are.
// Subscriptions billed to a partner, and those a PriceFunc prices, never get
// it, so a reseller's own prices and margin aren't touched.
type Offer struct {
	ID string `json:"id"`
	// Key names the offer in links ("christmas"). Unique.
	Key  string `json:"key"`
	Name string `json:"name"`
	// Message is the line shown with it on a website.
	Message string      `json:"message,omitempty"`
	Deals   []OfferDeal `json:"deals"`
	Months  int         `json:"months"`
	// StartsAt opens the offer (zero: at once) and EndsAt closes it for
	// everyone. Move EndsAt to extend it, also after it closed.
	StartsAt time.Time `json:"starts_at,omitzero"`
	EndsAt   time.Time `json:"ends_at"`
	// MaxTaken closes the offer after so many subscriptions (0: no limit).
	// Taken counts them.
	MaxTaken int `json:"max_taken,omitempty"`
	Taken    int `json:"taken"`
	// Public offers are shown to every visitor; others only work through
	// their link, or when staff give them.
	Public bool `json:"public"`
	// WithReferral lets a new customer have a referral reward as well.
	WithReferral bool      `json:"with_referral,omitempty"`
	Paused       bool      `json:"paused,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	Version      int       `json:"version"`
}

// OfferState is where an offer is.
type OfferState string

const (
	OfferScheduled OfferState = "scheduled"
	OfferLive      OfferState = "live"
	OfferPaused    OfferState = "paused"
	OfferFull      OfferState = "full"
	OfferClosed    OfferState = "closed"
)

// State is where the offer is at t.
func (o *Offer) State(t time.Time) OfferState {
	switch {
	case !t.Before(o.EndsAt):
		return OfferClosed
	case o.MaxTaken > 0 && o.Taken >= o.MaxTaken:
		return OfferFull
	case o.Paused:
		return OfferPaused
	case t.Before(o.StartsAt):
		return OfferScheduled
	}
	return OfferLive
}

// Amount is what price costs per unit and period with the offer; false when
// the offer doesn't cover it.
func (o *Offer) Amount(p *Price) (int64, bool) {
	for _, d := range o.Deals {
		if d.PriceID == p.ID {
			return d.amount(p), true
		}
	}
	return 0, false
}

// SaveOffer creates an offer (empty ID) or updates one. Subscriptions that
// already have it keep what they were promised.
func (b *Billing) SaveOffer(ctx context.Context, o *Offer) (*Offer, error) {
	c := *o
	c.Key, c.Name, c.Message = strings.ToLower(strings.TrimSpace(c.Key)), strings.TrimSpace(c.Name), strings.TrimSpace(c.Message)
	c.Deals = slices.Clone(c.Deals)
	switch {
	case !planKey.MatchString(c.Key):
		return nil, fmt.Errorf("%w: link name %q (lowercase letters, digits, - and _)", ErrInvalid, c.Key)
	case c.Name == "":
		return nil, fmt.Errorf("%w: the offer needs a name", ErrInvalid)
	case c.Months < 1 || c.Months > 120:
		return nil, fmt.Errorf("%w: the offer price lasts from 1 to 120 months", ErrInvalid)
	case c.EndsAt.IsZero():
		return nil, fmt.Errorf("%w: the offer needs a closing time", ErrInvalid)
	case !c.EndsAt.After(c.StartsAt):
		return nil, fmt.Errorf("%w: the closing time must be after the start", ErrInvalid)
	case c.MaxTaken < 0:
		return nil, fmt.Errorf("%w: the limit can't be negative", ErrInvalid)
	case len(c.Deals) == 0:
		return nil, fmt.Errorf("%w: the offer needs at least one price", ErrInvalid)
	}
	seen := map[string]bool{}
	for _, d := range c.Deals {
		if err := b.checkDeal(ctx, d); err != nil {
			return nil, err
		}
		if seen[d.PriceID] {
			return nil, fmt.Errorf("%w: a price is in the offer twice", ErrInvalid)
		}
		seen[d.PriceID] = true
	}
	now := b.now()
	c.UpdatedAt = now
	dup := fmt.Errorf("%w: an offer with the link name %q exists", ErrInvalid, c.Key)
	if c.ID == "" {
		c.ID, c.CreatedAt, c.Version, c.Taken = newID("offer"), now, 0, 0
		if err := b.store.CreateOffer(ctx, &c); err != nil {
			if errors.Is(err, ErrDuplicate) {
				return nil, dup
			}
			return nil, err
		}
		return &c, nil
	}
	saved, err := b.changeOffer(ctx, c.ID, func(prev *Offer) error {
		next := c
		next.CreatedAt, next.Taken, next.Version = prev.CreatedAt, prev.Taken, prev.Version
		*prev = next
		return nil
	})
	if errors.Is(err, ErrDuplicate) {
		return nil, dup
	}
	return saved, err
}

func (b *Billing) checkDeal(ctx context.Context, d OfferDeal) error {
	p, err := b.store.Price(ctx, d.PriceID)
	if err != nil {
		return fmt.Errorf("%w: choose a plan for every line", ErrInvalid)
	}
	if p.Collection == CollectGateway {
		return fmt.Errorf("%w: %s is run by the gateway and can't have an offer", ErrInvalid, p.Label())
	}
	switch d.Kind {
	case DealPrice, DealAmount:
	case DealPercent:
		if d.Value < 1 || d.Value > 100 {
			return fmt.Errorf("%w: a percentage off is between 1 and 100", ErrInvalid)
		}
	default:
		return fmt.Errorf("%w: offer kind %q", ErrInvalid, d.Kind)
	}
	if got := d.amount(p); d.Value < 0 || got < 0 || got >= p.Amount {
		return fmt.Errorf("%w: the offer must be lower than %s, and not below zero", ErrInvalid, p.Label())
	}
	return nil
}

// changeOffer applies fn to an offer and stores it, retrying when it changed
// concurrently.
func (b *Billing) changeOffer(ctx context.Context, id string, fn func(o *Offer) error) (*Offer, error) {
	for attempt := 0; ; attempt++ {
		o, err := b.store.Offer(ctx, id)
		if err != nil {
			return nil, err
		}
		if err := fn(o); err != nil {
			return nil, err
		}
		o.UpdatedAt = b.now()
		err = b.store.UpdateOffer(ctx, o)
		if errors.Is(err, ErrConflict) && attempt < 20 {
			continue
		}
		if err != nil {
			return nil, err
		}
		return o, nil
	}
}

// Now is the time billing runs on (Options.Now).
func (b *Billing) Now() time.Time { return b.now() }

// Offer returns an offer.
func (b *Billing) Offer(ctx context.Context, id string) (*Offer, error) {
	return b.store.Offer(ctx, id)
}

// OfferByKey returns the offer a link names.
func (b *Billing) OfferByKey(ctx context.Context, key string) (*Offer, error) {
	return b.store.OfferByKey(ctx, strings.ToLower(strings.TrimSpace(key)))
}

// Offers lists every offer, the last to close first.
func (b *Billing) Offers(ctx context.Context) ([]*Offer, error) { return b.store.Offers(ctx) }

// LiveOffers are the public offers open now, the first to close first.
func (b *Billing) LiveOffers(ctx context.Context) ([]*Offer, error) {
	list, err := b.store.Offers(ctx)
	if err != nil {
		return nil, err
	}
	now := b.now()
	out := slices.DeleteFunc(list, func(o *Offer) bool { return !o.Public || o.State(now) != OfferLive })
	sort.SliceStable(out, func(i, j int) bool { return out[i].EndsAt.Before(out[j].EndsAt) })
	return out, nil
}

// SetOfferEnd moves an offer's closing time: later extends it (also after it
// closed), now closes it.
func (b *Billing) SetOfferEnd(ctx context.Context, id string, at time.Time) (*Offer, error) {
	return b.changeOffer(ctx, id, func(o *Offer) error {
		if at.IsZero() {
			return fmt.Errorf("%w: choose a closing time", ErrInvalid)
		}
		if !o.StartsAt.IsZero() && !at.After(o.StartsAt) {
			// closing one that hasn't opened
			o.StartsAt = at.Add(-time.Second)
		}
		o.EndsAt = at
		return nil
	})
}

// PauseOffer stops an offer being taken until it is resumed.
func (b *Billing) PauseOffer(ctx context.Context, id string, paused bool) (*Offer, error) {
	return b.changeOffer(ctx, id, func(o *Offer) error { o.Paused = paused; return nil })
}

// CheckOffer reports whether a new subscription to priceID can take the
// offer, seen by the customer at seen (zero: now); otherwise an ErrOffer that
// says why.
func (b *Billing) CheckOffer(ctx context.Context, id, priceID string, seen time.Time) error {
	o, err := b.store.Offer(ctx, id)
	if err != nil {
		return err
	}
	p, err := b.store.Price(ctx, priceID)
	if err != nil {
		return err
	}
	return b.takeable(o, p, seen)
}

func (b *Billing) takeable(o *Offer, p *Price, seen time.Time) error {
	if now := b.now(); seen.IsZero() || seen.After(now) {
		seen = now
	}
	why := ""
	switch o.State(seen) {
	case OfferClosed:
		why = "has closed"
	case OfferScheduled:
		why = "has not opened yet"
	case OfferPaused:
		why = "is not available now"
	case OfferFull:
		why = "is fully taken"
	}
	if why == "" {
		if _, ok := o.Amount(p); !ok {
			why = "doesn't cover this plan"
		}
	}
	if why != "" {
		return fmt.Errorf("%w: %s %s", ErrOffer, o.Name, why)
	}
	return nil
}

// takeOffer counts one more subscription on the offer and returns the copy it
// holds, from when its first paid period starts. staff skips the window and
// the limit.
func (b *Billing) takeOffer(ctx context.Context, id string, price *Price, seen, from time.Time, staff bool) (*SubscriptionOffer, error) {
	o, err := b.changeOffer(ctx, id, func(o *Offer) error {
		if staff {
			if _, ok := o.Amount(price); !ok {
				return fmt.Errorf("%w: %s doesn't cover this plan", ErrOffer, o.Name)
			}
		} else if err := b.takeable(o, price, seen); err != nil {
			return err
		}
		o.Taken++
		return nil
	})
	if err != nil {
		return nil, err
	}
	held := &SubscriptionOffer{OfferID: o.ID, Name: o.Name, Prices: map[string]int64{}, Months: o.Months,
		From: from, Until: offerUntil(from, o.Months), RefusesReferral: !o.WithReferral}
	for _, d := range o.Deals {
		if p, err := b.store.Price(ctx, d.PriceID); err == nil {
			held.Prices[p.ID] = d.amount(p)
		}
	}
	return held, nil
}

// offerUntil is when a monthly subscription's months+1st period starts: it
// steps like the periods do, so month ends don't add or lose a month.
func offerUntil(from time.Time, months int) time.Time {
	for range months {
		from = advance(from, &Price{Interval: Monthly})
	}
	return from
}

func (b *Billing) releaseOffer(ctx context.Context, id string) {
	if _, err := b.changeOffer(ctx, id, func(o *Offer) error { o.Taken = max(o.Taken-1, 0); return nil }); err != nil {
		b.log.Error("saas: releasing an offer", "offer", id, "error", err)
	}
}

// GiveOffer puts a live subscription on an offer, open or not: from its next
// bill, or after its trial. One whose offer price is still running keeps it.
func (b *Billing) GiveOffer(ctx context.Context, subID, offerID string) (*Subscription, error) {
	s, err := b.store.Subscription(ctx, subID)
	if err != nil {
		return nil, err
	}
	check := func(s *Subscription) error {
		switch {
		case !s.Status.Live():
			return fmt.Errorf("%w: the subscription is %s", ErrStatus, s.Status)
		case s.BilledTo != "":
			return fmt.Errorf("%w: a partner bills this customer", ErrInvalid)
		case s.Collection == CollectGateway:
			return fmt.Errorf("%w: a gateway-run subscription can't have an offer", ErrInvalid)
		case s.Offer != nil && s.CurrentPeriodEnd.Before(s.Offer.Until) || offerRuns(s):
			return fmt.Errorf("%w: it has the offer %s until %s; let it finish, or end it first", ErrInvalid, s.Offer.Name, s.Offer.Until.Format(time.DateOnly))
		}
		return nil
	}
	if err := check(s); err != nil {
		return nil, err
	}
	priceID := s.PriceID
	if s.PendingPriceID != "" {
		priceID = s.PendingPriceID
	}
	price, err := b.store.Price(ctx, priceID)
	if err != nil {
		return nil, err
	}
	if _, _, ok := b.priced(ctx, s, price, s.CurrentPeriodEnd); ok {
		return nil, fmt.Errorf("%w: a partner sets this customer's price", ErrInvalid)
	}
	held, err := b.takeOffer(ctx, offerID, price, time.Time{}, s.CurrentPeriodEnd, true)
	if err != nil {
		return nil, err
	}
	s, err = b.change(ctx, subID, "offer_given", func(s *Subscription) error {
		if err := check(s); err != nil {
			return err
		}
		s.Offer = held
		return nil
	})
	if err != nil {
		b.releaseOffer(ctx, offerID)
		return nil, err
	}
	b.dispatch(EventSubscriptionUpdated, Event{Subscription: s, From: s.Status, Reason: "offer_given"})
	return s, nil
}

// EndOffer ends a subscription's offer price: the period already billed keeps
// it and the next bill is at the normal price.
func (b *Billing) EndOffer(ctx context.Context, subID string) (*Subscription, error) {
	s, err := b.change(ctx, subID, "offer_ended", func(s *Subscription) error {
		if s.Offer == nil || !s.CurrentPeriodEnd.Before(s.Offer.Until) {
			return fmt.Errorf("%w: no offer price to end", ErrStatus)
		}
		if !offerRuns(s) {
			s.Offer = nil // not started
			return nil
		}
		s.Offer.Until = s.CurrentPeriodEnd
		return nil
	})
	if err != nil {
		return nil, err
	}
	b.dispatch(EventSubscriptionUpdated, Event{Subscription: s, From: s.Status, Reason: "offer_ended"})
	return s, nil
}

// offerRuns: the current period was billed at the offer price.
func offerRuns(s *Subscription) bool {
	if s.Status == Trialing {
		return false
	}
	_, ok := s.Offer.PriceAt(s.PriceID, s.CurrentPeriodStart)
	return ok
}

// offerFor is what s pays for p, per unit, for a period starting at at under
// its offer. Once the offer price runs, moving to another interval leaves it.
func (b *Billing) offerFor(ctx context.Context, s *Subscription, p *Price, at time.Time) (int64, bool) {
	v, ok := s.Offer.PriceAt(p.ID, at)
	if !ok || s.BilledTo != "" || p.Collection == CollectGateway || v >= p.Amount || b.leavesOffer(ctx, s, p) {
		return 0, false
	}
	return v, true
}

// leavesOffer reports whether moving s to p ends its offer: a change between
// monthly and yearly after the first offer bill.
func (b *Billing) leavesOffer(ctx context.Context, s *Subscription, p *Price) bool {
	if s.Offer == nil || s.Status == Trialing || p.ID == s.PriceID || s.CurrentPeriodStart.Before(s.Offer.From) {
		return false
	}
	cur, err := b.store.Price(ctx, s.PriceID)
	return err == nil && !sameEvery(cur, p)
}

func sameEvery(a, b *Price) bool {
	return a.Interval == b.Interval && max(a.IntervalCount, 1) == max(b.IntervalCount, 1)
}

// moneyOff is how much s's offer takes off a whole period of p (already
// priced; overridden by a PriceFunc or not) starting at at.
func (b *Billing) moneyOff(ctx context.Context, s *Subscription, p *Price, overridden bool, qty int, at time.Time) int64 {
	if overridden {
		return 0
	}
	v, ok := b.offerFor(ctx, s, p, at)
	if !ok {
		return 0
	}
	off := p.Amount - v
	if p.PerSeat {
		off *= int64(max(qty, 1))
	}
	return off
}

// offerOff is what s's offer takes off its current period of p.
func (b *Billing) offerOff(ctx context.Context, s *Subscription, p *Price) int64 {
	if s.Offer == nil {
		return 0
	}
	_, _, over := b.priced(ctx, s, p, s.CurrentPeriodStart)
	return b.moneyOff(ctx, s, p, over, s.Quantity, s.CurrentPeriodStart)
}

// OfferPrice is what s pays per unit and period under its offer, now or once
// it starts, and until when; false without one, or once it is over. Then is
// what it pays after.
func (b *Billing) OfferPrice(ctx context.Context, s *Subscription) (amount int64, until time.Time, then *Price, ok bool) {
	if s.Offer == nil || !s.Status.Live() {
		return 0, time.Time{}, nil, false
	}
	p, err := b.store.Price(ctx, s.PriceID)
	if err != nil {
		return 0, time.Time{}, nil, false
	}
	at := s.CurrentPeriodStart
	if at.Before(s.Offer.From) {
		at = s.Offer.From
	}
	if _, _, over := b.priced(ctx, s, p, at); over {
		return 0, time.Time{}, nil, false
	}
	amount, ok = b.offerFor(ctx, s, p, at)
	return amount, s.Offer.Until, b.PriceFor(ctx, s, p, s.Offer.Until), ok
}

// offerNotices fires EventOfferEnding for the offer prices about to end. It
// reads every live subscription, so it runs once an hour.
func (b *Billing) offerNotices(ctx context.Context, now time.Time) {
	b.noticeMu.Lock()
	if !b.noticesAt.IsZero() && now.Sub(b.noticesAt) < time.Hour && !now.Before(b.noticesAt) {
		b.noticeMu.Unlock()
		return
	}
	b.noticesAt = now
	b.noticeMu.Unlock()
	subs, _, err := b.store.Subscriptions(ctx, SubscriptionQuery{Live: true})
	if err != nil {
		b.log.Error("saas: offer notices", "error", err)
		return
	}
	for _, s := range subs {
		if s.Offer == nil || s.CancelAtPeriodEnd || !now.Before(s.Offer.Until) {
			continue
		}
		if _, _, _, ok := b.OfferPrice(ctx, s); !ok {
			continue
		}
		send := 0
		saved, err := b.change(ctx, s.ID, "", func(s *Subscription) error {
			send = 0
			if s.Offer == nil {
				return errSkip
			}
			for _, d := range b.notices { // longest first
				day := s.Offer.Until.AddDate(0, 0, -d)
				if now.Before(day) || slices.Contains(s.Offer.Told, d) {
					continue
				}
				s.Offer.Told = append(s.Offer.Told, d)
				if s.Offer.From.AddDate(0, 0, d).Before(day) { // not on an offer barely longer than the notice
					send = d
				}
			}
			if send == 0 {
				return errSkip
			}
			return nil
		})
		if errors.Is(err, errSkip) {
			continue
		}
		if err != nil {
			b.log.Error("saas: offer notice", "subscription", s.ID, "error", err)
			continue
		}
		days := int(saved.Offer.Until.Sub(now).Hours()/24 + 0.5)
		b.dispatch(EventOfferEnding, Event{Subscription: saved, At: saved.Offer.Until, Reason: strconv.Itoa(days)})
	}
}

var errSkip = errors.New("skip")
