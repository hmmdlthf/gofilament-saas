package partners

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/golaravel/golaravel/pkg/payment"
)

var tierKey = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// SaveTier creates (empty ID) or updates a tier.
func (m *Manager) SaveTier(ctx context.Context, t *Tier) (*Tier, error) {
	c := *t
	c.Key, c.Name = strings.TrimSpace(c.Key), strings.TrimSpace(c.Name)
	if !m.Enabled(c.Kind) {
		return nil, fmt.Errorf("%w: %s partners", ErrDisabled, c.Kind)
	}
	if !tierKey.MatchString(c.Key) || c.Name == "" {
		return nil, fmt.Errorf("%w: a tier needs a key (lowercase, e.g. gold) and a name", ErrInvalid)
	}
	if !validRate(c.CommissionRate) || !validRate(c.Discount) || !validRate(c.SetupRate) || c.PaymentTermsDays < 0 {
		return nil, fmt.Errorf("%w: rates are 0–100%% and terms 0 or more days", ErrInvalid)
	}
	for i, cr := range c.Criteria {
		if _, ok := MetricLabels[cr.Metric]; !ok {
			return nil, fmt.Errorf("%w: criterion %d: metric %q", ErrInvalid, i+1, cr.Metric)
		}
		if cr.Min < 0 {
			return nil, fmt.Errorf("%w: criterion %d: minimum below zero", ErrInvalid, i+1)
		}
		c.Criteria[i].Currency = strings.ToUpper(strings.TrimSpace(cr.Currency))
		if (cr.Metric == Revenue12M || cr.Metric == RevenueQuarter) && len(c.Criteria[i].Currency) != 3 {
			return nil, fmt.Errorf("%w: criterion %d: revenue needs a currency", ErrInvalid, i+1)
		}
	}
	now := m.now()
	c.UpdatedAt = now
	if c.ID == "" {
		c.ID, c.CreatedAt, c.Pending, c.RateHistory = newID("tier"), now, nil, nil
		if err := m.create(ctx, &c); err != nil {
			if errors.Is(err, ErrDuplicate) {
				return nil, fmt.Errorf("%w: a %s tier with the key %q exists", ErrInvalid, c.Kind, c.Key)
			}
			return nil, err
		}
		return &c, nil
	}
	prev, err := m.Tier(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	if prev.Kind != c.Kind {
		return nil, fmt.Errorf("%w: a tier's kind can't change", ErrInvalid)
	}
	c.CreatedAt, c.Version = prev.CreatedAt, prev.Version
	// rates change from the first of a month after the notice period
	prev.promote(now)
	asked := RateChange{SetupRate: c.SetupRate, CommissionRate: c.CommissionRate, Discount: c.Discount}
	c.SetupRate, c.CommissionRate, c.Discount = prev.SetupRate, prev.CommissionRate, prev.Discount
	c.Pending, c.RateHistory = prev.Pending, prev.RateHistory
	current := RateChange{SetupRate: prev.SetupRate, CommissionRate: prev.CommissionRate, Discount: prev.Discount}
	pending := c.Pending
	if pending != nil {
		pending = &RateChange{SetupRate: pending.SetupRate, CommissionRate: pending.CommissionRate, Discount: pending.Discount}
	}
	notify := false
	switch {
	case asked == current, pending != nil && asked == *pending:
		// rates as they are (or as already changing): a change waiting
		// stays; CancelRateChange drops it
	default:
		set, err := m.Settings(ctx)
		if err != nil {
			return nil, err
		}
		if len(c.RateHistory) == 0 {
			c.RateHistory = []RateChange{current} // in force since the start
		}
		asked.From = monthStartAfter(now.AddDate(0, 0, set.RateNoticeDays))
		c.Pending, notify = &asked, true
	}
	if err := m.save(ctx, &c); err != nil {
		if errors.Is(err, ErrDuplicate) {
			return nil, fmt.Errorf("%w: a %s tier with the key %q exists", ErrInvalid, c.Kind, c.Key)
		}
		return nil, err
	}
	if notify {
		list, err := m.tierTermsPartners(ctx, c.ID)
		if err != nil {
			return nil, err
		}
		m.dispatch(EventTierRatesChanged, Event{Tier: &c, EffectiveAt: c.Pending.From, Partners: list})
	}
	return &c, nil
}

// CancelRateChange drops a tier's waiting rate change.
func (m *Manager) CancelRateChange(ctx context.Context, tierID string) (*Tier, error) {
	t, err := m.Tier(ctx, tierID)
	if err != nil {
		return nil, err
	}
	if t.Pending == nil || !m.now().Before(t.Pending.From) {
		return nil, fmt.Errorf("%w: no rate change is waiting", ErrStatus)
	}
	t.Pending, t.UpdatedAt = nil, m.now()
	if len(t.RateHistory) == 1 {
		t.RateHistory = nil
	}
	if err := m.save(ctx, t); err != nil {
		return nil, err
	}
	return t, nil
}

// monthStartAfter is the first day of a month on or after t (UTC).
func monthStartAfter(t time.Time) time.Time {
	t = t.UTC()
	first := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
	if first.Before(t) {
		first = first.AddDate(0, 1, 0)
	}
	return first
}

// promote makes a pending rate change that has started the tier's rates.
func (t *Tier) promote(now time.Time) bool {
	if t.Pending == nil || now.Before(t.Pending.From) {
		return false
	}
	t.SetupRate, t.CommissionRate, t.Discount = t.Pending.SetupRate, t.Pending.CommissionRate, t.Pending.Discount
	t.RateHistory, t.Pending = append(t.RateHistory, *t.Pending), nil
	return true
}

// promoteRates saves the tiers whose pending rates have started.
func (m *Manager) promoteRates(ctx context.Context) error {
	for _, k := range []Kind{Agent, Reseller, Distributor} {
		if !m.Enabled(k) {
			continue
		}
		list, err := m.Tiers(ctx, k)
		if err != nil {
			return err
		}
		for _, t := range list {
			if !t.promote(m.now()) {
				continue
			}
			if err := m.save(ctx, t); err != nil && !errors.Is(err, ErrConflict) {
				return err
			}
		}
	}
	return nil
}

// tierTermsPartners are the partners on a tier that follow its rates (no
// fixed terms), apart from the rejected and terminated.
func (m *Manager) tierTermsPartners(ctx context.Context, tierID string) ([]*Partner, error) {
	list, _, err := m.Partners(ctx, PartnerQuery{Statuses: []Status{Onboarding, Active, Suspended}})
	if err != nil {
		return nil, err
	}
	var out []*Partner
	for _, p := range list {
		if p.TierID == tierID && p.Terms == nil {
			out = append(out, p)
		}
	}
	return out, nil
}

// Tier returns a tier.
func (m *Manager) Tier(ctx context.Context, id string) (*Tier, error) {
	return get[Tier](ctx, m.store, kindTier, id)
}

// Tiers lists a kind's tiers (all kinds with ""), lowest rank first.
func (m *Manager) Tiers(ctx context.Context, kind Kind) ([]*Tier, error) {
	out, _, err := find[Tier](ctx, m.store, kindTier, Filter{K1: string(kind)})
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Rank < out[j].Rank
	})
	return out, err
}

func (m *Manager) lowestTier(ctx context.Context, kind Kind) (*Tier, error) {
	ts, err := m.Tiers(ctx, kind)
	if err != nil {
		return nil, err
	}
	if len(ts) == 0 {
		return nil, ErrNotFound
	}
	return ts[0], nil
}

// PinTier keeps a partner on a tier (a launch partner, a strategic deal)
// until the pin is removed or Until passes.
func (m *Manager) PinTier(ctx context.Context, partnerID, tierID, reason string, until time.Time, by string) (*Partner, error) {
	if strings.TrimSpace(reason) == "" {
		return nil, fmt.Errorf("%w: give a reason", ErrInvalid)
	}
	t, err := m.Tier(ctx, tierID)
	if err != nil {
		return nil, err
	}
	var prev string
	p, err := change[Partner](ctx, m, kindPartner, partnerID, func(p *Partner) error {
		if t.Kind != p.Kind {
			return fmt.Errorf("%w: %s is not a %s tier", ErrInvalid, t.Name, p.Kind)
		}
		now := m.now()
		prev = p.TierID
		p.Pin = &TierPin{TierID: tierID, Reason: reason, Until: until, By: by}
		p.Misses = 0
		p.log(now, by, "Pinned to "+t.Name+": "+reason)
		if p.TierID != tierID {
			p.TierID = tierID
			p.TierHistory = append(p.TierHistory, TierChange{From: prev, To: tierID, At: now, Reason: "pinned: " + reason})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if prev != tierID {
		m.dispatch(EventTierChanged, Event{Partner: p, Reason: "pinned: " + reason})
	}
	return p, nil
}

// Unpin removes a manual tier; the next review evaluates the partner again.
func (m *Manager) Unpin(ctx context.Context, partnerID, by string) (*Partner, error) {
	return change[Partner](ctx, m, kindPartner, partnerID, func(p *Partner) error {
		if p.Pin != nil {
			p.Pin = nil
			p.log(m.now(), by, "Tier pin removed")
		}
		return nil
	})
}

// Metrics are a partner's numbers for tier criteria.
type Metrics struct {
	// Revenue12M and RevenueQuarter are per currency, minor units.
	Revenue12M      map[string]int64 `json:"revenue_12m"`
	RevenueQuarter  map[string]int64 `json:"new_revenue_quarter"`
	ActiveCustomers int              `json:"active_customers"`
	NewCustomers    int              `json:"new_customers"`
	Certified       bool             `json:"certified"`
	MonthsInProgram int              `json:"months_in_program"`
}

// Value is the metric for a criterion.
func (x *Metrics) Value(c Criterion) int64 {
	switch c.Metric {
	case Revenue12M:
		return x.Revenue12M[c.Currency]
	case RevenueQuarter:
		return x.RevenueQuarter[c.Currency]
	case ActiveCustomers:
		return int64(x.ActiveCustomers)
	case NewCustomers:
		return int64(x.NewCustomers)
	case Certified:
		if x.Certified {
			return 1
		}
		return 0
	case MonthsInProgram:
		return int64(x.MonthsInProgram)
	}
	return 0
}

// Metrics computes a partner's numbers: paid revenue of its customers from
// commission records (test-mode payments excluded), customers from its
// attributions.
func (m *Manager) Metrics(ctx context.Context, partnerID string) (*Metrics, error) {
	p, err := m.Partner(ctx, partnerID)
	if err != nil {
		return nil, err
	}
	now := m.now()
	x := &Metrics{Revenue12M: map[string]int64{}, RevenueQuarter: map[string]int64{}, Certified: !p.Steps[StepTraining].IsZero()}
	start := p.ActivatedAt
	if start.IsZero() {
		start = p.ApprovedAt
	}
	if !start.IsZero() {
		y, mo, _ := now.Date()
		sy, smo, _ := start.Date()
		x.MonthsInProgram = (y-sy)*12 + int(mo-smo)
		if now.Day() < start.Day() {
			x.MonthsInProgram--
		}
		x.MonthsInProgram = max(x.MonthsInProgram, 0)
	}
	attrs, _, err := find[Attribution](ctx, m.store, kindAttribution, Filter{K3: p.ID})
	if err != nil {
		return nil, err
	}
	yearAgo, quarterAgo := now.AddDate(-1, 0, 0), now.AddDate(0, -3, 0)
	newAttr := map[string]bool{}
	for _, a := range attrs {
		if a.StartedAt.After(quarterAgo) {
			x.NewCustomers++
			newAttr[a.ID] = true
		}
		if a.Live() && m.billing != nil {
			if s, err := m.billing.LiveSubscription(ctx, a.TenantID); err == nil && s != nil {
				x.ActiveCustomers++
			}
		}
	}
	comms, _, err := find[Commission](ctx, m.store, kindCommission, Filter{K1: p.ID})
	if err != nil {
		return nil, err
	}
	for _, c := range comms {
		if c.Status == Voided || c.Test || c.InvoiceDate.Before(yearAgo) {
			continue
		}
		base := c.Base + c.SetupBase
		if c.Amount > 0 {
			base = base * c.Net() / c.Amount
		}
		x.Revenue12M[c.Currency] += base
		if c.InvoiceDate.After(quarterAgo) && newAttr[c.AttributionID] {
			x.RevenueQuarter[c.Currency] += base
		}
	}
	return x, nil
}

// Qualifies reports whether metrics meet a tier's criteria (a tier with
// none always qualifies).
func (t *Tier) Qualifies(x *Metrics) bool {
	if len(t.Criteria) == 0 {
		return true
	}
	for _, c := range t.Criteria {
		ok := x.Value(c) >= c.Min
		if ok && t.MatchAny {
			return true
		}
		if !ok && !t.MatchAny {
			return false
		}
	}
	return !t.MatchAny
}

// Evaluate reviews one partner's tier: an upgrade applies at once; missing
// the current tier's criteria is a warning, and Settings.DowngradeAfter
// misses in a row downgrade. Pinned partners stay put until the pin ends.
// Tier changes apply to invoices issued from now on, never back-dated.
func (m *Manager) Evaluate(ctx context.Context, partnerID string) (*Partner, error) {
	set, err := m.Settings(ctx)
	if err != nil {
		return nil, err
	}
	p, err := m.Partner(ctx, partnerID)
	if err != nil {
		return nil, err
	}
	tiers, err := m.Tiers(ctx, p.Kind)
	if err != nil || len(tiers) == 0 {
		return p, err
	}
	x, err := m.Metrics(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	var best *Tier
	for _, t := range tiers {
		if t.Qualifies(x) {
			best = t
		}
	}
	if best == nil {
		best = tiers[0]
	}
	var event, reason string
	p, err = change[Partner](ctx, m, kindPartner, partnerID, func(p *Partner) error {
		now := m.now()
		event, reason = "", ""
		if p.Pin != nil {
			if p.Pin.Until.IsZero() || now.Before(p.Pin.Until) {
				p.Misses = 0
				return nil
			}
			p.log(now, "", "Tier pin ended")
			p.Pin = nil
		}
		var cur *Tier
		for _, t := range tiers {
			if t.ID == p.TierID {
				cur = t
			}
		}
		move := func(to *Tier, why string) {
			p.TierHistory = append(p.TierHistory, TierChange{From: p.TierID, To: to.ID, At: now, Reason: why})
			p.log(now, "", "Tier: "+to.Name+" ("+why+")")
			p.TierID, p.Misses, event, reason = to.ID, 0, EventTierChanged, why
		}
		switch {
		case cur == nil:
			move(best, "assigned")
		case best.Rank > cur.Rank:
			move(best, "upgrade")
		case cur.Qualifies(x) || cur.Rank == tiers[0].Rank:
			p.Misses = 0
		default:
			p.Misses++
			if p.Misses >= set.DowngradeAfter {
				move(best, "downgrade")
			} else {
				event, reason = EventTierWarning, fmt.Sprintf("below %s criteria (%d of %d reviews)", cur.Name, p.Misses, set.DowngradeAfter)
				p.log(now, "", "Tier warning: "+reason)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if event != "" {
		m.dispatch(event, Event{Partner: p, Reason: reason})
	}
	return p, nil
}

// ReviewTiers evaluates every approved partner when a review is due
// (Settings.TierReview), or now with force. It returns how many were
// reviewed.
func (m *Manager) ReviewTiers(ctx context.Context, force bool) (int, error) {
	set, err := m.Settings(ctx)
	if err != nil {
		return 0, err
	}
	now := m.now()
	months := 1
	if set.TierReview == "quarter" {
		months = 3
	}
	if !force && !set.LastTierReview.IsZero() && now.Before(set.LastTierReview.AddDate(0, months, 0)) {
		return 0, nil
	}
	if _, err := m.UpdateSettings(ctx, func(s *Settings) error { s.LastTierReview = now; return nil }); err != nil {
		return 0, err
	}
	list, _, err := m.Partners(ctx, PartnerQuery{Statuses: []Status{Onboarding, Active}})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, p := range list {
		if _, err := m.Evaluate(ctx, p.ID); err != nil {
			m.log.Error("partners: tier review", "partner", p.ID, "error", err)
			continue
		}
		n++
	}
	return n, nil
}

// ProgressLine is one criterion of the next tier, for the partner to see.
type ProgressLine struct {
	Label   string `json:"label"`
	Current int64  `json:"current"`
	Target  int64  `json:"target"`
	// Text is "$8,200.00 of $10,000.00".
	Text string `json:"text"`
	Met  bool   `json:"met"`
}

// Progress is where a partner stands against its next tier.
type Progress struct {
	Current *Tier          `json:"current,omitempty"`
	Next    *Tier          `json:"next,omitempty"`
	Lines   []ProgressLine `json:"lines"`
	Metrics *Metrics       `json:"metrics"`
}

// Progress shows a partner its tier and what the next one needs: "Gold:
// $8,200 of $10,000 in the last 12 months, 3 of 5 active customers".
func (m *Manager) Progress(ctx context.Context, partnerID string) (*Progress, error) {
	p, err := m.Partner(ctx, partnerID)
	if err != nil {
		return nil, err
	}
	x, err := m.Metrics(ctx, partnerID)
	if err != nil {
		return nil, err
	}
	out := &Progress{Metrics: x}
	tiers, err := m.Tiers(ctx, p.Kind)
	if err != nil {
		return nil, err
	}
	for i, t := range tiers {
		if t.ID == p.TierID {
			out.Current = t
			if i+1 < len(tiers) {
				out.Next = tiers[i+1]
			}
		}
	}
	if out.Current == nil && len(tiers) > 0 {
		out.Next = tiers[0]
	}
	if out.Next != nil {
		for _, c := range out.Next.Criteria {
			v := x.Value(c)
			l := ProgressLine{Label: MetricLabels[c.Metric], Current: v, Target: c.Min, Met: v >= c.Min}
			switch c.Metric {
			case Revenue12M, RevenueQuarter:
				l.Text = payment.FormatMoney(v, c.Currency) + " of " + payment.FormatMoney(c.Min, c.Currency)
			case Certified:
				l.Text = map[bool]string{true: "Done", false: "Not yet"}[v >= 1]
			default:
				l.Text = fmt.Sprintf("%d of %d", v, c.Min)
			}
			out.Lines = append(out.Lines, l)
		}
	}
	return out, nil
}
