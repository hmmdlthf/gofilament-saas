package saas

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/hmmdlthf/golaravel/pkg/invoice"
)

// SaveAddon creates or updates a feature add-on.
func (b *Billing) SaveAddon(ctx context.Context, a *Addon) (*Addon, error) {
	if a == nil {
		return nil, fmt.Errorf("%w: add-on is required", ErrInvalid)
	}
	c := *a
	c.Key = strings.TrimSpace(c.Key)
	c.Name = strings.TrimSpace(c.Name)
	if c.Key == "" || c.Name == "" {
		return nil, fmt.Errorf("%w: an add-on needs a key and a name", ErrInvalid)
	}
	if b.features != nil && len(c.Features) > 0 {
		if err := b.features.CheckPlanValues(c.Features); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
	}
	if c.Prices != nil {
		norm := make(map[string]AddonPrice, len(c.Prices))
		for k, pr := range c.Prices {
			cur := strings.ToUpper(strings.TrimSpace(pr.Currency))
			if cur == "" {
				cur = strings.ToUpper(strings.TrimSpace(k))
			}
			if len(cur) != 3 || pr.Monthly < 0 || pr.Yearly < 0 || pr.Once < 0 {
				return nil, fmt.Errorf("%w: invalid add-on price for %q", ErrInvalid, k)
			}
			if c.OneTime() && (pr.Monthly > 0 || pr.Yearly > 0) {
				return nil, fmt.Errorf("%w: an add-on is paid once, or monthly and yearly, not both", ErrInvalid)
			}
			pr.Currency = cur
			norm[cur] = pr
		}
		c.Prices = norm
	}

	now := b.now()
	c.UpdatedAt = now
	if c.ID == "" {
		c.ID, c.CreatedAt, c.Version = newID("addon"), now, 0
		if err := b.store.CreateAddon(ctx, &c); err != nil {
			if errors.Is(err, ErrDuplicate) {
				return nil, fmt.Errorf("%w: an add-on with the key %q exists", ErrInvalid, c.Key)
			}
			return nil, err
		}
		return &c, nil
	}
	prev, err := b.store.Addon(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	c.CreatedAt, c.Version = prev.CreatedAt, prev.Version
	if err := b.store.UpdateAddon(ctx, &c); err != nil {
		if errors.Is(err, ErrDuplicate) {
			return nil, fmt.Errorf("%w: an add-on with the key %q exists", ErrInvalid, c.Key)
		}
		return nil, err
	}
	return &c, nil
}

// Addon returns an add-on by ID.
func (b *Billing) Addon(ctx context.Context, id string) (*Addon, error) {
	return b.store.Addon(ctx, id)
}

// AddonName is the name of the add-on with key, "" when there is none
// (billing.Addons, for the partner screens).
func (b *Billing) AddonName(ctx context.Context, key string) string {
	a, err := b.AddonByKey(ctx, key)
	if err != nil {
		return ""
	}
	return a.Name
}

// AddonByKey returns an add-on by key.
func (b *Billing) AddonByKey(ctx context.Context, key string) (*Addon, error) {
	return b.store.AddonByKey(ctx, key)
}

// Addons lists every add-on, by Sort then Name.
func (b *Billing) Addons(ctx context.Context) ([]*Addon, error) { return b.store.Addons(ctx) }

// normalizeAddons deduplicates and validates add-on keys.
func (b *Billing) normalizeAddons(ctx context.Context, keys, keepExisting []string) ([]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	existing := map[string]bool{}
	for _, k := range keepExisting {
		existing[k] = true
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(keys))
	for _, raw := range keys {
		k := strings.TrimSpace(raw)
		if k == "" || seen[k] {
			continue
		}
		a, err := b.store.AddonByKey(ctx, k)
		if err != nil {
			return nil, fmt.Errorf("addon %q: %w", k, err)
		}
		if a.Archived && !existing[k] {
			return nil, fmt.Errorf("%w: add-on %q is archived", ErrInvalid, k)
		}
		seen[k] = true
		out = append(out, a.Key)
	}
	return out, nil
}

// SetSubscriptionAddons sets the add-ons attached to an existing subscription
// without changing its base Plan or Price. Add-ons whose features are already
// included in the base plan are free; others are billed on each renewal. A
// one-time add-on set here is a gift: nothing is billed (BuyAddon sells it).
func (b *Billing) SetSubscriptionAddons(ctx context.Context, subID string, keys []string) (*Subscription, error) {
	for attempt := 0; ; attempt++ {
		s, err := b.store.Subscription(ctx, subID)
		if err != nil {
			return nil, err
		}
		clean, err := b.normalizeAddons(ctx, keys, s.Addons)
		if err != nil {
			return nil, err
		}
		s.Addons = clean
		s.UpdatedAt = b.now()
		err = b.store.UpdateSubscription(ctx, s)
		if errors.Is(err, ErrConflict) && attempt < 8 {
			continue
		}
		if err != nil {
			return nil, err
		}
		b.dispatch(EventSubscriptionUpdated, Event{Subscription: s, From: s.Status, Reason: "addons_updated"})
		return s, nil
	}
}

// subscriptionAddonLines returns invoice lines for all add-ons attached to s
// that are not already included in plan and have a positive price for s's
// currency and interval.
func (b *Billing) subscriptionAddonLines(ctx context.Context, s *Subscription, plan *Plan, price *Price, from, to time.Time, tax *invoice.Tax) []invoice.Line {
	if s == nil || len(s.Addons) == 0 || price == nil {
		return nil
	}
	var lines []invoice.Line
	for _, key := range s.Addons {
		a, err := b.store.AddonByKey(ctx, key)
		if err != nil || a.IncludedIn(plan) {
			continue
		}
		amt, ok := a.PriceFor(s.Currency, price.Interval)
		if !ok || amt <= 0 {
			continue
		}
		lines = append(lines, invoice.Line{
			Description: a.Name + " (Add-on)",
			Quantity:    1,
			UnitAmount:  amt,
			Tax:         tax,
			PeriodStart: from,
			PeriodEnd:   to,
			Ref:         "addon:" + a.Key,
		})
	}
	return lines
}

// addonMRR returns the monthly recurring revenue contributed by billable add-ons
// on s in minor units of s.Currency.
func (b *Billing) addonMRR(ctx context.Context, s *Subscription, price *Price) int64 {
	if s == nil || len(s.Addons) == 0 || price == nil {
		return 0
	}
	plan, err := b.store.Plan(ctx, s.PlanID)
	if err != nil {
		return 0
	}
	months := int64(max(price.IntervalCount, 1))
	if price.Interval == Yearly {
		months *= 12
	}
	var total int64
	for _, key := range s.Addons {
		a, err := b.store.AddonByKey(ctx, key)
		if err != nil || a.IncludedIn(plan) {
			continue
		}
		if amt, ok := a.PriceFor(s.Currency, price.Interval); ok && amt > 0 {
			total += amt / months
		}
	}
	return total
}

func mergeAddonFeatures(base map[string]any, addons []*Addon) map[string]any {
	if len(addons) == 0 {
		return base
	}
	out := make(map[string]any, len(base)+len(addons)*2)
	maps.Copy(out, base)
	for _, a := range addons {
		if a == nil {
			continue
		}
		maps.Copy(out, a.Features)
	}
	return out
}
