package partners

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/golaravel/pkg/payment"
)

// Partner's prices (BillingMode PartnerPrice): a reseller sets its own
// setup fee and price per plan price; the platform invoices and collects at
// them, keeps the reseller's wholesale amount (its own price list) and owes
// it the rest. A change reaches existing customers from their first renewal
// at least Settings.PriceNoticeDays later; new customers pay it at once.

// ownList is the platform's price list made for partner p alone.
func (m *Manager) ownList(ctx context.Context, p *Partner) (*PriceList, error) {
	lists, err := m.PriceLists(ctx, "")
	if err != nil {
		return nil, err
	}
	for _, l := range lists {
		if l.PartnerID == p.ID {
			return l, nil
		}
	}
	return nil, ErrNotFound
}

// ensureWholesale gives a partner-price reseller its own wholesale price
// list, copied from Settings.WholesaleListID, when it has none.
func (m *Manager) ensureWholesale(ctx context.Context, p *Partner) error {
	if p == nil || p.Mode() != PartnerPrice || m.billing == nil || p.ParentID != "" {
		return nil // a distributor's reseller buys on its distributor's price lists
	}
	if _, err := m.ownList(ctx, p); err == nil || !errors.Is(err, ErrNotFound) {
		return err
	}
	set, err := m.Settings(ctx)
	if err != nil {
		return err
	}
	items := map[string]int64{}
	if set.WholesaleListID != "" {
		tpl, err := m.PriceList(ctx, set.WholesaleListID)
		if err != nil {
			return fmt.Errorf("wholesale template: %w", err)
		}
		for k, v := range tpl.Items {
			items[k] = v
		}
	}
	_, err = m.SavePriceList(ctx, &PriceList{Name: p.Name + " wholesale", PartnerID: p.ID, Items: items})
	return err
}

// Wholesale is what is kept per unit and period of price from a
// partner-price reseller's customers: the reseller's own price list, or
// for a distributor's reseller what it pays its distributor (Cost). A
// price that isn't on the reseller's own list can't be sold at its prices.
func (m *Manager) Wholesale(ctx context.Context, p *Partner, price *saas.Price) (int64, error) {
	if p.ParentID != "" {
		_, v, err := m.Cost(ctx, p, price, m.now())
		return v, err
	}
	l, err := m.ownList(ctx, p)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return 0, err
	}
	if l != nil {
		if v, ok := l.Items[price.ID]; ok {
			return v, nil
		}
	}
	return 0, fmt.Errorf("%w: this price isn't on your wholesale price list yet", ErrInvalid)
}

// SetSellPrice sets what a partner-price reseller's customers pay for a
// price: amount per unit and period, and the setup fee, before tax. The
// amount can't be below the wholesale amount. Existing customers on the
// price are told (EventPriceChanged) when the change reaches them.
func (m *Manager) SetSellPrice(ctx context.Context, partnerID, priceID string, amount, setupFee int64, by string) (*Partner, error) {
	p, err := m.Partner(ctx, partnerID)
	if err != nil {
		return nil, err
	}
	if p.Kind != Reseller || p.Mode() != PartnerPrice {
		return nil, fmt.Errorf("%w: the partner doesn't set its own prices", ErrStatus)
	}
	price, err := m.billing.Price(ctx, priceID)
	if err != nil {
		return nil, fmt.Errorf("%w: price %q", ErrInvalid, priceID)
	}
	if price.Collection == saas.CollectGateway {
		return nil, fmt.Errorf("%w: this price is paid through a gateway subscription and can't be resold", ErrInvalid)
	}
	if amount < 0 || setupFee < 0 {
		return nil, fmt.Errorf("%w: a price can't be negative", ErrInvalid)
	}
	floor, err := m.Wholesale(ctx, p, price)
	if err != nil {
		return nil, err
	}
	if amount < floor {
		return nil, fmt.Errorf("%w: the price can't be below the wholesale amount of %s", ErrInvalid,
			payment.FormatMoney(floor, price.Currency))
	}
	return m.addSellPrice(ctx, p, price, SellPrice{Amount: amount, SetupFee: setupFee, At: m.now(), By: by})
}

// addSellPrice records a price step and tells the customers it reaches.
func (m *Manager) addSellPrice(ctx context.Context, p *Partner, price *saas.Price, step SellPrice) (*Partner, error) {
	before := p
	changed := false
	p, err := change[Partner](ctx, m, kindPartner, p.ID, func(p *Partner) error {
		hist := p.SellPrices[price.ID]
		if n := len(hist); n > 0 && hist[n-1].Amount == step.Amount && hist[n-1].SetupFee == step.SetupFee {
			changed = false
			return nil
		}
		changed = true
		if p.SellPrices == nil {
			p.SellPrices = map[string][]SellPrice{}
		}
		p.SellPrices[price.ID] = append(slices.Clone(hist), step)
		if p.Steps == nil {
			p.Steps = map[string]time.Time{}
		}
		if _, ok := p.Steps[StepPrices]; !ok {
			p.Steps[StepPrices] = step.At
		}
		p.log(step.At, step.By, fmt.Sprintf("Price for %s: %s, setup fee %s", price.Label(),
			payment.FormatMoney(step.Amount, price.Currency), payment.FormatMoney(step.SetupFee, price.Currency)))
		return nil
	})
	if err != nil || !changed {
		return p, err
	}
	m.dispatch(EventPartnerUpdated, Event{Partner: p, Reason: "prices"})
	if err := m.noticeCustomers(ctx, before, p, price); err != nil {
		m.log.Error("partners: price change notices", "partner", p.ID, "error", err)
	}
	_, _ = m.Refresh(ctx, p.ID)
	return p, nil
}

// noticeCustomers fires EventPriceChanged for each of the partner's
// partner-price customers on price whose next price differs.
func (m *Manager) noticeCustomers(ctx context.Context, before, after *Partner, price *saas.Price) error {
	set, err := m.Settings(ctx)
	if err != nil {
		return err
	}
	attrs, _, err := m.Attributions(ctx, AttributionQuery{PartnerID: after.ID, Live: true, PerPage: 10000})
	if err != nil {
		return err
	}
	earliest := m.now().AddDate(0, 0, set.PriceNoticeDays)
	for _, a := range attrs {
		if a.Mode != PartnerPrice {
			continue
		}
		s, err := m.billing.LiveSubscription(ctx, a.TenantID)
		if err != nil || s.PriceID != price.ID || s.PendingPriceID != "" && s.PendingPriceID != price.ID {
			continue
		}
		starts := s.CurrentPeriodEnd
		for starts.Before(earliest) {
			starts = nextPeriod(starts, price)
		}
		from, _ := m.sellAt(ctx, before, s, price, starts, set)
		to, _ := m.sellAt(ctx, after, s, price, starts, set)
		if from.Amount == to.Amount {
			continue
		}
		m.dispatch(EventPriceChanged, Event{Partner: after, Subscription: s, PriceChange: &PriceChange{TenantID: a.TenantID,
			SubscriptionID: s.ID, PriceID: price.ID, Currency: price.Currency, From: from.Amount, To: to.Amount, Starts: starts}})
	}
	return nil
}

// nextPeriod is the start of the period after one starting at t.
func nextPeriod(t time.Time, p *saas.Price) time.Time {
	n := max(p.IntervalCount, 1)
	if p.Interval == saas.Yearly {
		return t.AddDate(n, 0, 0)
	}
	return t.AddDate(0, n, 0)
}

// SellPriceAt is what s pays for price in a period starting at at under a
// partner-price reseller (before the wholesale floor): the newest step
// that is at least the notice period old by then, or that the customer
// subscribed under. False: the reseller set no price for it.
func (m *Manager) SellPriceAt(ctx context.Context, p *Partner, s *saas.Subscription, price *saas.Price, at time.Time) (SellPrice, bool) {
	set, err := m.Settings(ctx)
	if err != nil {
		return SellPrice{}, false
	}
	return m.sellAt(ctx, p, s, price, at, set)
}

func (m *Manager) sellAt(_ context.Context, p *Partner, s *saas.Subscription, price *saas.Price, at time.Time, set *Settings) (SellPrice, bool) {
	hist := p.SellPrices[price.ID]
	if len(hist) == 0 {
		return SellPrice{Amount: price.Amount, SetupFee: price.SetupFee}, false
	}
	notice := time.Duration(set.PriceNoticeDays) * 24 * time.Hour
	pick := -1
	for i, st := range hist {
		if !st.At.Add(notice).After(at) || !st.At.After(s.CreatedAt) {
			pick = i
		}
	}
	if pick < 0 {
		pick = 0 // priced before any step reached it: the first
	}
	return hist[pick], true
}

// pricer bills partner-price customers at their reseller's prices, never
// below the wholesale amount; prices the reseller can't sell (not on its
// wholesale list) bill the list price and earn it nothing.
func (m *Manager) pricer(ctx context.Context, s *saas.Subscription, price *saas.Price, at time.Time) (saas.PriceOverride, bool) {
	a, err := m.AttributionFor(ctx, s.TenantID)
	if err != nil || a.Mode != PartnerPrice {
		return saas.PriceOverride{}, false
	}
	p, err := m.Partner(ctx, a.PartnerID)
	if err != nil || p.Status == Terminated {
		return saas.PriceOverride{}, false
	}
	floor, err := m.Wholesale(ctx, p, price)
	if err != nil {
		return saas.PriceOverride{}, false
	}
	var upstream int64
	if p.ParentID != "" {
		if upstream, err = m.distributorCost(ctx, p, price, at); err != nil {
			return saas.PriceOverride{}, false
		}
	}
	sp, _ := m.SellPriceAt(ctx, p, s, price, at)
	if set, err := m.Settings(ctx); err == nil {
		sp = customerAt(a, s, price, at, set, sp)
	}
	return saas.PriceOverride{Amount: max(sp.Amount, floor), SetupFee: sp.SetupFee, Cost: floor, Upstream: upstream,
		Note: "Billed on behalf of " + p.Name + "."}, true
}

// distributorCost is what a distributor's reseller's distributor pays the
// platform per unit and period of price at t.
func (m *Manager) distributorCost(ctx context.Context, p *Partner, price *saas.Price, t time.Time) (int64, error) {
	d, err := m.Partner(ctx, p.ParentID)
	if err != nil {
		return 0, err
	}
	_, v, err := m.Cost(ctx, d, price, t)
	return v, err
}

// checkFloors raises the prices of the partner-price resellers a price
// list sells to that its change put below their wholesale amount, telling
// staff (EventFloorRaised) and customers.
func (m *Manager) checkFloors(ctx context.Context, l *PriceList) {
	var resellers []*Partner
	switch {
	case l.PartnerID != "":
		if p, err := m.Partner(ctx, l.PartnerID); err == nil {
			resellers = []*Partner{p}
		}
	case l.OwnerID != "":
		resellers, _ = m.Resellers(ctx, l.OwnerID)
	}
	for _, p := range resellers {
		if p.Mode() == PartnerPrice {
			m.raiseToFloor(ctx, p, l)
			m.raiseCustomersToFloor(ctx, p, l)
		}
	}
}

// raiseToFloor raises p's prices on l that are below p's wholesale amount.
func (m *Manager) raiseToFloor(ctx context.Context, p *Partner, l *PriceList) {
	for priceID, hist := range p.SellPrices {
		if _, ok := l.Items[priceID]; !ok || len(hist) == 0 {
			continue
		}
		price, err := m.billing.Price(ctx, priceID)
		if err != nil {
			continue
		}
		floor, err := m.Wholesale(ctx, p, price)
		if err != nil || hist[len(hist)-1].Amount >= floor {
			continue
		}
		last := hist[len(hist)-1]
		np, err := m.addSellPrice(ctx, p, price, SellPrice{Amount: floor, SetupFee: last.SetupFee, At: m.now(), By: "system"})
		if err != nil {
			m.log.Error("partners: raise price to wholesale", "partner", p.ID, "price", priceID, "error", err)
			continue
		}
		p = np
		m.dispatch(EventFloorRaised, Event{Partner: p, Reason: fmt.Sprintf("%s: %s → %s (wholesale)", price.Label(),
			payment.FormatMoney(last.Amount, price.Currency), payment.FormatMoney(floor, price.Currency))})
	}
}

// OwedToPartners is what the platform holds for partners, per currency:
// every partner's earnings on hold and owed (payable may be negative after
// a clawback, and is netted).
func (m *Manager) OwedToPartners(ctx context.Context) (map[string]int64, error) {
	out := map[string]int64{}
	list, _, err := m.Partners(ctx, PartnerQuery{PerPage: 100000})
	if err != nil {
		return nil, err
	}
	for _, p := range list {
		bals, err := m.Balances(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		for _, b := range bals {
			out[b.Currency] += b.Pending + b.Payable
		}
	}
	return out, nil
}

// customerAt applies a's own prices for price to sp, the reseller's
// default: the amount by the same notice rule as defaults, the setup fee
// from the newest step at or before at.
func customerAt(a *Attribution, s *saas.Subscription, price *saas.Price, at time.Time, set *Settings, sp SellPrice) SellPrice {
	hist := a.Prices[price.ID]
	if len(hist) == 0 {
		return sp
	}
	notice := time.Duration(set.PriceNoticeDays) * 24 * time.Hour
	amt, fee := -1, -1
	for i, st := range hist {
		if !st.At.Add(notice).After(at) || !st.At.After(s.CreatedAt) {
			amt = i
		}
		if !st.At.After(at) {
			fee = i
		}
	}
	if amt >= 0 && hist[amt].OwnAmount {
		sp.Amount = hist[amt].Amount
	}
	if fee >= 0 && hist[fee].OwnSetupFee {
		sp.SetupFee = hist[fee].SetupFee
	}
	return sp
}

// CustomerPriceRequest sets a reseller's prices for one customer and
// price. A nil amount uses the reseller's default; both nil clears.
type CustomerPriceRequest struct {
	PriceID  string
	Amount   *int64
	SetupFee *int64
	By       string
}

// SetCustomerPrice sets what one of a partner-price reseller's customers
// pays for a price: amount per unit and period (never below the wholesale
// amount) and the setup fee. A changed amount reaches a live subscription
// from a renewal at least the notice period away, and the customer is told
// (EventPriceChanged); a setup fee applies to the next first invoice.
func (m *Manager) SetCustomerPrice(ctx context.Context, partnerID, tenantID string, req CustomerPriceRequest) (*Attribution, error) {
	p, err := m.Partner(ctx, partnerID)
	if err != nil {
		return nil, err
	}
	if p.Kind != Reseller || p.Mode() != PartnerPrice {
		return nil, fmt.Errorf("%w: the partner doesn't set its own prices", ErrStatus)
	}
	a, err := m.AttributionFor(ctx, tenantID)
	if err != nil || a.PartnerID != p.ID {
		return nil, fmt.Errorf("%w: not your customer", ErrNotFound)
	}
	if a.Mode != PartnerPrice {
		return nil, fmt.Errorf("%w: this customer is billed at our prices", ErrStatus)
	}
	price, err := m.billing.Price(ctx, req.PriceID)
	if err != nil {
		return nil, fmt.Errorf("%w: price %q", ErrInvalid, req.PriceID)
	}
	floor, err := m.Wholesale(ctx, p, price)
	if err != nil {
		return nil, fmt.Errorf("%w: you can't sell this price", ErrInvalid)
	}
	step := CustomerPrice{At: m.now(), By: req.By}
	if req.Amount != nil {
		if *req.Amount < floor {
			return nil, fmt.Errorf("%w: the price can't be below the wholesale amount of %s", ErrInvalid,
				payment.FormatMoney(floor, price.Currency))
		}
		step.Amount, step.OwnAmount = *req.Amount, true
	}
	if req.SetupFee != nil {
		if *req.SetupFee < 0 {
			return nil, fmt.Errorf("%w: a setup fee can't be negative", ErrInvalid)
		}
		step.SetupFee, step.OwnSetupFee = *req.SetupFee, true
	}
	return m.addCustomerPrice(ctx, p, a, price, step)
}

// addCustomerPrice records a customer price step and tells the customer
// when its renewal price changes.
func (m *Manager) addCustomerPrice(ctx context.Context, p *Partner, a *Attribution, price *saas.Price, step CustomerPrice) (*Attribution, error) {
	before := a
	changed := false
	a, err := change[Attribution](ctx, m, kindAttribution, a.ID, func(a *Attribution) error {
		hist := a.Prices[price.ID]
		n := len(hist)
		if n == 0 && !step.Set() || n > 0 && hist[n-1].OwnAmount == step.OwnAmount && hist[n-1].OwnSetupFee == step.OwnSetupFee &&
			hist[n-1].Amount == step.Amount && hist[n-1].SetupFee == step.SetupFee {
			return nil
		}
		changed = true
		if a.Prices == nil {
			a.Prices = map[string][]CustomerPrice{}
		}
		a.Prices[price.ID] = append(slices.Clone(hist), step)
		return nil
	})
	if err != nil || !changed {
		return a, err
	}
	m.noticeCustomer(ctx, p, before, a, price)
	return a, nil
}

// noticeCustomer fires EventPriceChanged when a's next price for price
// differs between before and after.
func (m *Manager) noticeCustomer(ctx context.Context, p *Partner, before, after *Attribution, price *saas.Price) {
	set, err := m.Settings(ctx)
	if err != nil {
		return
	}
	s, err := m.billing.LiveSubscription(ctx, after.TenantID)
	if err != nil || s.PriceID != price.ID || s.PendingPriceID != "" && s.PendingPriceID != price.ID || s.LatestInvoiceID == "" {
		return
	}
	starts := s.CurrentPeriodEnd
	for starts.Before(m.now().AddDate(0, 0, set.PriceNoticeDays)) {
		starts = nextPeriod(starts, price)
	}
	def, _ := m.sellAt(ctx, p, s, price, starts, set)
	from := customerAt(before, s, price, starts, set, def)
	to := customerAt(after, s, price, starts, set, def)
	if from.Amount == to.Amount {
		return
	}
	m.dispatch(EventPriceChanged, Event{Partner: p, Subscription: s, PriceChange: &PriceChange{TenantID: after.TenantID,
		SubscriptionID: s.ID, PriceID: price.ID, Currency: price.Currency, From: from.Amount, To: to.Amount, Starts: starts}})
}

// CustomerPriceRow is one customer's own prices for one price.
type CustomerPriceRow struct {
	TenantID      string
	CustomerLabel string
	Price         *saas.Price
	Current       CustomerPrice
}

// CustomerPrices lists a reseller's customers' own prices that are set.
func (m *Manager) CustomerPrices(ctx context.Context, partnerID string) ([]CustomerPriceRow, error) {
	attrs, _, err := m.Attributions(ctx, AttributionQuery{PartnerID: partnerID, Live: true, PerPage: 100000})
	if err != nil {
		return nil, err
	}
	var out []CustomerPriceRow
	for _, a := range attrs {
		ids := make([]string, 0, len(a.Prices))
		for id := range a.Prices {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		for _, id := range ids {
			h := a.Prices[id]
			if len(h) == 0 || !h[len(h)-1].Set() {
				continue
			}
			price, err := m.billing.Price(ctx, id)
			if err != nil {
				continue
			}
			out = append(out, CustomerPriceRow{TenantID: a.TenantID, CustomerLabel: a.CustomerLabel, Price: price, Current: h[len(h)-1]})
		}
	}
	return out, nil
}

// raiseCustomersToFloor raises p's customers' own amounts on l that are
// below p's wholesale amount.
func (m *Manager) raiseCustomersToFloor(ctx context.Context, p *Partner, l *PriceList) {
	attrs, _, err := m.Attributions(ctx, AttributionQuery{PartnerID: p.ID, Live: true, PerPage: 100000})
	if err != nil {
		return
	}
	for _, a := range attrs {
		for priceID, hist := range a.Prices {
			if _, ok := l.Items[priceID]; !ok || len(hist) == 0 || !hist[len(hist)-1].OwnAmount {
				continue
			}
			price, err := m.billing.Price(ctx, priceID)
			if err != nil {
				continue
			}
			floor, err := m.Wholesale(ctx, p, price)
			last := hist[len(hist)-1]
			if err != nil || last.Amount >= floor {
				continue
			}
			step := last
			step.Amount, step.At, step.By = floor, m.now(), "system"
			na, err := m.addCustomerPrice(ctx, p, a, price, step)
			if err != nil {
				m.log.Error("partners: raise customer price to wholesale", "partner", p.ID, "tenant", a.TenantID, "error", err)
				continue
			}
			a = na
			m.dispatch(EventFloorRaised, Event{Partner: p, Reason: fmt.Sprintf("%s for %s: %s → %s (wholesale)", price.Label(),
				a.CustomerLabel, payment.FormatMoney(last.Amount, price.Currency), payment.FormatMoney(floor, price.Currency))})
		}
	}
}
