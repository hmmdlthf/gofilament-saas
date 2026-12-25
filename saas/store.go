package saas

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"
)

// Store keeps plans, prices, customers and subscriptions. MemoryStore and
// SQLStore implement it. Updates are optimistic: Update* saves the record
// only if its stored Version is still the record's, then increments it;
// otherwise ErrConflict.
type Store interface {
	CreatePlan(ctx context.Context, p *Plan) error // ErrDuplicate for a used key
	UpdatePlan(ctx context.Context, p *Plan) error
	Plan(ctx context.Context, id string) (*Plan, error)
	PlanByKey(ctx context.Context, key string) (*Plan, error)
	Plans(ctx context.Context) ([]*Plan, error)

	CreateAddon(ctx context.Context, a *Addon) error // ErrDuplicate for a used key
	UpdateAddon(ctx context.Context, a *Addon) error
	Addon(ctx context.Context, id string) (*Addon, error)
	AddonByKey(ctx context.Context, key string) (*Addon, error)
	Addons(ctx context.Context) ([]*Addon, error)

	CreateOffer(ctx context.Context, o *Offer) error // ErrDuplicate for a used key
	UpdateOffer(ctx context.Context, o *Offer) error
	Offer(ctx context.Context, id string) (*Offer, error)
	OfferByKey(ctx context.Context, key string) (*Offer, error)
	Offers(ctx context.Context) ([]*Offer, error) // the last to close first

	CreatePrice(ctx context.Context, p *Price) error
	UpdatePrice(ctx context.Context, p *Price) error
	Price(ctx context.Context, id string) (*Price, error)
	Prices(ctx context.Context, planID string) ([]*Price, error)

	CreateCustomer(ctx context.Context, c *Customer) error // ErrDuplicate for a tenant with one
	UpdateCustomer(ctx context.Context, c *Customer) error
	Customer(ctx context.Context, id string) (*Customer, error)
	CustomerByTenant(ctx context.Context, tenantID string) (*Customer, error)
	Customers(ctx context.Context, q CustomerQuery) ([]*Customer, int, error)

	CreateSubscription(ctx context.Context, s *Subscription) error
	UpdateSubscription(ctx context.Context, s *Subscription) error
	Subscription(ctx context.Context, id string) (*Subscription, error)
	SubscriptionByPaymentSub(ctx context.Context, paymentSubID string) (*Subscription, error)
	Subscriptions(ctx context.Context, q SubscriptionQuery) ([]*Subscription, int, error)
	// DueSubscriptions lists live subscriptions whose period ended, and
	// past-due ones whose retry is due, by then.
	DueSubscriptions(ctx context.Context, now time.Time, limit int) ([]*Subscription, error)
}

// SubscriptionQuery filters Subscriptions.
type SubscriptionQuery struct {
	CustomerID string
	TenantID   string
	PlanID     string
	Status     Status
	// Live lists trialing, active and past-due subscriptions.
	Live    bool
	Search  string
	Page    int
	PerPage int
}

func (q SubscriptionQuery) match(s *Subscription) bool {
	return (q.CustomerID == "" || s.CustomerID == q.CustomerID) && (q.TenantID == "" || s.TenantID == q.TenantID) &&
		(q.PlanID == "" || s.PlanID == q.PlanID) && (q.Status == "" || s.Status == q.Status) &&
		(!q.Live || s.Status.Live()) && contains(q.Search, s.ID, s.TenantID)
}

// due: a live subscription with a retry due, or whose period ended (a
// gateway-run one only when it ends at period end: the gateway renews it).
func due(s *Subscription, now time.Time) bool {
	if !s.Status.Live() {
		return false
	}
	if !s.NextRetryAt.IsZero() && !s.NextRetryAt.After(now) {
		return true
	}
	if s.Collection == CollectGateway && !s.CancelAtPeriodEnd {
		return false
	}
	return !s.CurrentPeriodEnd.IsZero() && !s.CurrentPeriodEnd.After(now)
}

func contains(search string, fields ...string) bool {
	search = strings.ToLower(strings.TrimSpace(search))
	return search == "" || strings.Contains(strings.ToLower(strings.Join(fields, " ")), search)
}

// MemoryStore keeps everything in memory, for tests and demos.
type MemoryStore struct {
	mu        sync.RWMutex
	plans     map[string][]byte
	addons    map[string][]byte
	offers    map[string][]byte
	prices    map[string][]byte
	customers map[string][]byte
	subs      map[string][]byte
}

// NewMemoryStore returns an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{plans: map[string][]byte{}, addons: map[string][]byte{}, offers: map[string][]byte{}, prices: map[string][]byte{}, customers: map[string][]byte{}, subs: map[string][]byte{}}
}

func load[T any](m map[string][]byte, id string) (*T, error) {
	b, ok := m[id]
	if !ok {
		return nil, ErrNotFound
	}
	var v T
	return &v, json.Unmarshal(b, &v)
}

func all[T any](m map[string][]byte) []*T {
	out := make([]*T, 0, len(m))
	for _, b := range m {
		var v T
		if json.Unmarshal(b, &v) == nil {
			out = append(out, &v)
		}
	}
	return out
}

// put stores v under id. With check, the stored version must equal *ver
// (then *ver is incremented).
func put(m map[string][]byte, id string, v any, ver *int, update bool) error {
	if update {
		b, ok := m[id]
		if !ok {
			return ErrNotFound
		}
		var cur struct{ Version int }
		_ = json.Unmarshal(b, &cur)
		if cur.Version != *ver {
			return ErrConflict
		}
		*ver++
	} else if _, ok := m[id]; ok {
		return ErrDuplicate
	}
	b, err := json.Marshal(v)
	if err != nil {
		if update {
			*ver--
		}
		return err
	}
	m[id] = b
	return nil
}

func pageOf[T any](rows []*T, page, perPage int) []*T {
	if perPage <= 0 {
		return rows
	}
	if page < 1 {
		page = 1
	}
	from := (page - 1) * perPage
	if from >= len(rows) {
		return nil
	}
	return rows[from:min(from+perPage, len(rows))]
}

func (s *MemoryStore) CreatePlan(_ context.Context, p *Plan) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, x := range all[Plan](s.plans) {
		if x.Key == p.Key {
			return ErrDuplicate
		}
	}
	return put(s.plans, p.ID, p, &p.Version, false)
}

func (s *MemoryStore) UpdatePlan(_ context.Context, p *Plan) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, x := range all[Plan](s.plans) {
		if x.Key == p.Key && x.ID != p.ID {
			return ErrDuplicate
		}
	}
	return put(s.plans, p.ID, p, &p.Version, true)
}

func (s *MemoryStore) Plan(_ context.Context, id string) (*Plan, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return load[Plan](s.plans, id)
}

func (s *MemoryStore) PlanByKey(_ context.Context, key string) (*Plan, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range all[Plan](s.plans) {
		if p.Key == key {
			return p, nil
		}
	}
	return nil, ErrNotFound
}

func (s *MemoryStore) CreateAddon(_ context.Context, a *Addon) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.addons == nil {
		s.addons = map[string][]byte{}
	}
	for _, x := range all[Addon](s.addons) {
		if x.Key == a.Key {
			return ErrDuplicate
		}
	}
	return put(s.addons, a.ID, a, &a.Version, false)
}

func (s *MemoryStore) UpdateAddon(_ context.Context, a *Addon) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.addons == nil {
		s.addons = map[string][]byte{}
	}
	for _, x := range all[Addon](s.addons) {
		if x.Key == a.Key && x.ID != a.ID {
			return ErrDuplicate
		}
	}
	return put(s.addons, a.ID, a, &a.Version, true)
}

func (s *MemoryStore) Addon(_ context.Context, id string) (*Addon, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return load[Addon](s.addons, id)
}

func (s *MemoryStore) AddonByKey(_ context.Context, key string) (*Addon, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, a := range all[Addon](s.addons) {
		if a.Key == key {
			return a, nil
		}
	}
	return nil, ErrNotFound
}

func (s *MemoryStore) Addons(_ context.Context) ([]*Addon, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := all[Addon](s.addons)
	sortAddons(out)
	return out, nil
}

func sortAddons(out []*Addon) {
	sort.Slice(out, func(i, j int) bool {
		if out[i].Sort != out[j].Sort {
			return out[i].Sort < out[j].Sort
		}
		return out[i].Name < out[j].Name
	})
}

func sortPlans(out []*Plan) {
	sort.Slice(out, func(i, j int) bool {
		if out[i].Sort != out[j].Sort {
			return out[i].Sort < out[j].Sort
		}
		return out[i].Name < out[j].Name
	})
}

func (s *MemoryStore) Plans(_ context.Context) ([]*Plan, error) {
	s.mu.RLock()
	out := all[Plan](s.plans)
	s.mu.RUnlock()
	sortPlans(out)
	return out, nil
}

func (s *MemoryStore) CreatePrice(_ context.Context, p *Price) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return put(s.prices, p.ID, p, &p.Version, false)
}

func (s *MemoryStore) UpdatePrice(_ context.Context, p *Price) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return put(s.prices, p.ID, p, &p.Version, true)
}

func (s *MemoryStore) Price(_ context.Context, id string) (*Price, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return load[Price](s.prices, id)
}

func sortPrices(out []*Price) {
	sort.Slice(out, func(i, j int) bool {
		if out[i].Currency != out[j].Currency {
			return out[i].Currency < out[j].Currency
		}
		if out[i].Interval != out[j].Interval {
			return out[i].Interval < out[j].Interval
		}
		return out[i].Amount < out[j].Amount
	})
}

func (s *MemoryStore) Prices(_ context.Context, planID string) ([]*Price, error) {
	s.mu.RLock()
	var out []*Price
	for _, p := range all[Price](s.prices) {
		if planID == "" || p.PlanID == planID {
			out = append(out, p)
		}
	}
	s.mu.RUnlock()
	sortPrices(out)
	return out, nil
}

func (s *MemoryStore) CreateCustomer(_ context.Context, c *Customer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, x := range all[Customer](s.customers) {
		if x.TenantID == c.TenantID {
			return ErrDuplicate
		}
	}
	return put(s.customers, c.ID, c, &c.Version, false)
}

func (s *MemoryStore) UpdateCustomer(_ context.Context, c *Customer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return put(s.customers, c.ID, c, &c.Version, true)
}

func (s *MemoryStore) Customer(_ context.Context, id string) (*Customer, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return load[Customer](s.customers, id)
}

func (s *MemoryStore) CustomerByTenant(_ context.Context, tenantID string) (*Customer, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, c := range all[Customer](s.customers) {
		if c.TenantID == tenantID {
			return c, nil
		}
	}
	return nil, ErrNotFound
}

func (s *MemoryStore) Customers(_ context.Context, q CustomerQuery) ([]*Customer, int, error) {
	s.mu.RLock()
	var out []*Customer
	for _, c := range all[Customer](s.customers) {
		if contains(q.Search, c.ID, c.TenantID, c.Name, c.Email) {
			out = append(out, c)
		}
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return pageOf(out, q.Page, q.PerPage), len(out), nil
}

func (s *MemoryStore) CreateSubscription(_ context.Context, sub *Subscription) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return put(s.subs, sub.ID, sub, &sub.Version, false)
}

func (s *MemoryStore) UpdateSubscription(_ context.Context, sub *Subscription) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return put(s.subs, sub.ID, sub, &sub.Version, true)
}

func (s *MemoryStore) Subscription(_ context.Context, id string) (*Subscription, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return load[Subscription](s.subs, id)
}

func (s *MemoryStore) SubscriptionByPaymentSub(_ context.Context, id string) (*Subscription, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, x := range all[Subscription](s.subs) {
		if id != "" && (x.PaymentSubscriptionID == id || x.PendingPaymentSubID == id) {
			return x, nil
		}
	}
	return nil, ErrNotFound
}

func (s *MemoryStore) Subscriptions(_ context.Context, q SubscriptionQuery) ([]*Subscription, int, error) {
	s.mu.RLock()
	var out []*Subscription
	for _, x := range all[Subscription](s.subs) {
		if q.match(x) {
			out = append(out, x)
		}
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID > out[j].ID
	})
	return pageOf(out, q.Page, q.PerPage), len(out), nil
}

func (s *MemoryStore) DueSubscriptions(_ context.Context, now time.Time, limit int) ([]*Subscription, error) {
	s.mu.RLock()
	var out []*Subscription
	for _, x := range all[Subscription](s.subs) {
		if due(x, now) {
			out = append(out, x)
		}
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].CurrentPeriodEnd.Before(out[j].CurrentPeriodEnd) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *MemoryStore) CreateOffer(_ context.Context, o *Offer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, x := range all[Offer](s.offers) {
		if x.Key == o.Key {
			return ErrDuplicate
		}
	}
	return put(s.offers, o.ID, o, &o.Version, false)
}

func (s *MemoryStore) UpdateOffer(_ context.Context, o *Offer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, x := range all[Offer](s.offers) {
		if x.Key == o.Key && x.ID != o.ID {
			return ErrDuplicate
		}
	}
	return put(s.offers, o.ID, o, &o.Version, true)
}

func (s *MemoryStore) Offer(_ context.Context, id string) (*Offer, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return load[Offer](s.offers, id)
}

func (s *MemoryStore) OfferByKey(_ context.Context, key string) (*Offer, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, o := range all[Offer](s.offers) {
		if o.Key == key {
			return o, nil
		}
	}
	return nil, ErrNotFound
}

func (s *MemoryStore) Offers(_ context.Context) ([]*Offer, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := all[Offer](s.offers)
	sortOffers(out)
	return out, nil
}

func sortOffers(list []*Offer) {
	sort.Slice(list, func(i, j int) bool {
		if !list[i].EndsAt.Equal(list[j].EndsAt) {
			return list[i].EndsAt.After(list[j].EndsAt)
		}
		return list[i].ID < list[j].ID
	})
}
