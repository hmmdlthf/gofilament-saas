// Package saas is the billing core of a SaaS built on GoFilament: plans and
// prices that set each tenant's features, one billing customer per tenant,
// subscriptions with trials, proration and scheduled changes, a billing run
// with dunning, and invoices.
//
// It builds on golaravel: pkg/payment collects the money (a saved card the
// module charges each period, or a subscription the gateway runs),
// pkg/invoice issues the invoices, and pkg/features applies each plan's
// features through its plan layer.
//
//	b, _ := saas.New(saas.Options{Store: store, Payments: payments, Invoices: invoices, IssuerID: iss.ID})
//	features.New(features.Options{DB: db, Plans: b.FeaturePlans()})
//	sub, err := b.Subscribe(ctx, customer.ID, saas.SubscribeRequest{PriceID: proMonthly.ID})
//	// a scheduler calls b.RunDue(ctx) every few minutes
package saas

import (
	"errors"
	"time"

	"github.com/golaravel/gofilament-affiliates/billing"
)

var (
	// ErrNotFound is returned for a plan, price, customer or subscription
	// that does not exist.
	ErrNotFound = billing.ErrNotFound
	// ErrInvalid is returned for malformed input.
	ErrInvalid = billing.ErrInvalid
	// ErrConflict is returned by stores when a record changed since it was
	// read. Billing methods retry.
	ErrConflict = errors.New("saas: changed concurrently")
	// ErrStatus is returned when the subscription's status doesn't allow
	// the change.
	ErrStatus = billing.ErrStatus
	// ErrNoPaymentMethod is returned when a card-billed subscription has no
	// saved card to charge.
	ErrNoPaymentMethod = errors.New("saas: the customer has no saved card")
	// ErrDuplicate is returned by stores for a key that exists.
	ErrDuplicate = errors.New("saas: already exists")
)

// AddonPrice is what an add-on costs in one currency: monthly and yearly with
// the subscription, or Once.
type AddonPrice struct {
	Currency string `json:"currency"`
	Monthly  int64  `json:"monthly,omitempty"` // minor units per month
	Yearly   int64  `json:"yearly,omitempty"`  // minor units per year
	// Once makes it a one-time add-on: BuyAddon invoices it a single time
	// and the customer keeps it.
	Once int64 `json:"once,omitempty"` // minor units
}

// Addon is an optional feature pack (for example "ecommerce") that can be
// attached to a Subscription. When a subscription's base Plan already includes
// all of the add-on's features, the add-on is not billed separately.
type Addon struct {
	ID          string                `json:"id"`
	Key         string                `json:"key"`
	Name        string                `json:"name"`
	Description string                `json:"description,omitempty"`
	Features    map[string]any        `json:"features,omitempty"`
	Prices      map[string]AddonPrice `json:"prices,omitempty"` // currency -> monthly/yearly
	Public      bool                  `json:"public"`
	Archived    bool                  `json:"archived"`
	Sort        int                   `json:"sort"`
	CreatedAt   time.Time             `json:"created_at"`
	UpdatedAt   time.Time             `json:"updated_at"`
	Version     int                   `json:"version"`
}

// OneTime reports whether the add-on is paid once instead of with every
// renewal.
func (a *Addon) OneTime() bool {
	if a != nil {
		for _, pr := range a.Prices {
			if pr.Once > 0 {
				return true
			}
		}
	}
	return false
}

// PriceFor returns the minor-unit amount for currency and interval, if configured.
func (a *Addon) PriceFor(currency string, interval Interval) (int64, bool) {
	if a == nil || len(a.Prices) == 0 {
		return 0, false
	}
	for k, pr := range a.Prices {
		if k == currency || (currency != "" && len(k) == len(currency) && (k[0]|32) == (currency[0]|32) && eqFold(k, currency)) {
			if interval == Yearly {
				return pr.Yearly, pr.Yearly > 0
			}
			return pr.Monthly, pr.Monthly > 0
		}
	}
	return 0, false
}

func eqFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if ca >= 'A' && ca <= 'Z' {
			ca += 32
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 32
		}
		if ca != cb {
			return false
		}
	}
	return true
}

// IncludedIn reports whether all features granted by this add-on are already
// present on plan.
func (a *Addon) IncludedIn(plan *Plan) bool {
	if a == nil || plan == nil || len(a.Features) == 0 || len(plan.Features) == 0 {
		return false
	}
	for k, want := range a.Features {
		got, ok := plan.Features[k]
		if !ok {
			return false
		}
		if wb, ok := want.(bool); ok && wb {
			gb, gok := got.(bool)
			if !gok || !gb {
				return false
			}
		}
	}
	return true
}

// Events fired on Options.Events. Every status change fires
// EventSubscriptionUpdated and "saas.subscription." + the new status.
const (
	EventSubscriptionUpdated = "saas.subscription.updated"
	EventSubscriptionRenewed = "saas.subscription.renewed"
	EventPlanChanged         = billing.EventPlanChanged
	EventPaymentFailed       = "saas.subscription.payment_failed"
	EventTrialEnding         = "saas.subscription.trial_ending"
	// EventPeriodStarted fires when a partner-billed subscription (BilledTo)
	// starts a paid period: on subscribing, at the end of a trial, at every
	// renewal, and when a change of interval starts a new period.
	EventPeriodStarted = billing.EventPeriodStarted
)
