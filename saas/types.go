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
)

var (
	// ErrNotFound is returned for a plan, price, customer or subscription
	// that does not exist.
	ErrNotFound = errors.New("saas: not found")
	// ErrInvalid is returned for malformed input.
	ErrInvalid = errors.New("saas: invalid")
	// ErrConflict is returned by stores when a record changed since it was
	// read. Billing methods retry.
	ErrConflict = errors.New("saas: changed concurrently")
	// ErrStatus is returned when the subscription's status doesn't allow
	// the change.
	ErrStatus = errors.New("saas: not allowed in this status")
	// ErrNoPaymentMethod is returned when a card-billed subscription has no
	// saved card to charge.
	ErrNoPaymentMethod = errors.New("saas: the customer has no saved card")
	// ErrDuplicate is returned by stores for a key that exists.
	ErrDuplicate = errors.New("saas: already exists")
)

// Interval is how often a price bills.
type Interval string

const (
	Monthly Interval = "month"
	Yearly  Interval = "year"
)

// Collection is how a subscription is paid.
type Collection string

const (
	// CollectCard: the customer saves a card; the billing run invoices and
	// charges it every period. Plan changes are prorated.
	CollectCard Collection = "card"
	// CollectGateway: the gateway runs the subscription (Stripe Billing,
	// PayPal, PayHere Recurring); each renewal becomes a paid invoice. Plan
	// changes take effect at the next renewal.
	CollectGateway Collection = "gateway"
	// CollectInvoice: invoices are sent and paid by any means (bank
	// transfer, a pay link); nothing is charged automatically.
	CollectInvoice Collection = "invoice"
)

// Plan is what is sold: "starter", "pro". Its features are applied to the
// tenants subscribed to it through golaravel's features plan layer.
type Plan struct {
	ID          string `json:"id"`
	Key         string `json:"key"` // unique, used as the features plan key
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Features are feature key → value, checked against the features
	// manager when saved.
	Features map[string]any `json:"features,omitempty"`
	// Public plans are offered to customers; others are assigned by staff.
	Public bool `json:"public"`
	// Archived plans can't be chosen any more; existing subscribers keep
	// them.
	Archived  bool      `json:"archived"`
	TrialDays int       `json:"trial_days,omitempty"`
	Sort      int       `json:"sort"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Version   int       `json:"version"`
}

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

// Price is what a plan costs in one currency and interval.
type Price struct {
	ID            string     `json:"id"`
	PlanID        string     `json:"plan_id"`
	Currency      string     `json:"currency"`
	Amount        int64      `json:"amount"` // per unit and period, minor units
	Interval      Interval   `json:"interval"`
	IntervalCount int        `json:"interval_count"`
	Collection    Collection `json:"collection"`
	// GatewayID is the gateway that collects it (a card gateway for
	// CollectCard, the subscription gateway for CollectGateway). Empty uses
	// Options.GatewayID.
	GatewayID string `json:"gateway_id,omitempty"`
	// PerSeat prices multiply by the subscription's quantity.
	PerSeat bool `json:"per_seat,omitempty"`
	// SetupFee is charged once per customer (minor units, in Currency), on
	// the first invoice of its first subscription; an upgrade to a price
	// with a higher fee charges the difference. Gateway-run prices can't
	// have one.
	SetupFee  int64     `json:"setup_fee,omitempty"`
	Archived  bool      `json:"archived"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Version   int       `json:"version"`
}

// Label is "USD 29.00 / month".
func (p *Price) Label() string {
	every := string(p.Interval)
	if p.IntervalCount > 1 {
		every = itoa(p.IntervalCount) + " " + every + "s"
	}
	s := money(p.Amount, p.Currency) + " / " + every
	if p.PerSeat {
		s += " per seat"
	}
	return s
}

// SetupLabel is "+ $250.00 setup" for a price with a setup fee, else "".
func (p *Price) SetupLabel() string {
	if p.SetupFee <= 0 {
		return ""
	}
	return "+ " + money(p.SetupFee, p.Currency) + " setup"
}

// LabelWithSetup is Label followed by SetupLabel.
func (p *Price) LabelWithSetup() string {
	if s := p.SetupLabel(); s != "" {
		return p.Label() + " " + s
	}
	return p.Label()
}

// Customer is the billing side of one tenant.
type Customer struct {
	ID string `json:"id"`
	// TenantID is the gofilament tenant the customer pays for. Unique.
	TenantID string `json:"tenant_id"`
	Name     string `json:"name"`
	Email    string `json:"email"`
	Country  string `json:"country,omitempty"`
	Address  string `json:"address,omitempty"`
	TaxID    string `json:"tax_id,omitempty"`
	Currency string `json:"currency,omitempty"`
	// PaymentMethodID is the saved card card-billed subscriptions charge.
	PaymentMethodID string `json:"payment_method_id,omitempty"`
	// Credit is money owed to the customer per currency (from downgrades),
	// taken off the next invoices.
	Credit map[string]int64 `json:"credit,omitempty"`
	// CreditCosts is how much of Credit, per currency, was the seller's
	// cost (LineCosts of the lines it came from): taking the credit off an
	// invoice takes those costs back in proportion, so a reseller gives back
	// its share of the credit, not the platform.
	CreditCosts map[string]LineCosts `json:"credit_costs,omitempty"`
	// SetupCharged is the setup fee already charged per currency (on
	// invoices that weren't voided): a later subscription or upgrade pays
	// only what a higher fee adds. SetupLastActive is when the customer was
	// last invoiced; a new subscription more than Options.SetupWindow after
	// it pays the setup fee again.
	SetupCharged    map[string]int64 `json:"setup_charged,omitempty"`
	SetupLastActive time.Time        `json:"setup_last_active,omitzero"`
	// OwnedAddons are the one-time add-ons paid for, by key, with when. They
	// stay through plan changes and new subscriptions.
	OwnedAddons map[string]time.Time `json:"owned_addons,omitempty"`
	Meta        map[string]string    `json:"meta,omitempty"`
	CreatedAt   time.Time            `json:"created_at"`
	UpdatedAt   time.Time            `json:"updated_at"`
	Version     int                  `json:"version"`
}

// Status is where a subscription stands.
type Status string

const (
	// Incomplete: waiting for the first payment (a gateway checkout, or a
	// card that has to be saved first).
	Incomplete Status = "incomplete"
	// Trialing: in the free trial.
	Trialing Status = "trialing"
	// Active: paid up.
	Active Status = "active"
	// PastDue: a renewal failed; retries are scheduled (dunning). The
	// tenant keeps its features during the grace period.
	PastDue Status = "past_due"
	// Canceled: ended early, or after dunning gave up.
	Canceled Status = "canceled"
	// Ended: ran to the end after a cancel at period end.
	Ended Status = "ended"
)

// Live reports whether the subscription gives the tenant its plan.
func (s Status) Live() bool { return s == Trialing || s == Active || s == PastDue }

// Subscription is a customer's subscription to a plan's price.
type Subscription struct {
	ID         string     `json:"id"`
	CustomerID string     `json:"customer_id"`
	TenantID   string     `json:"tenant_id"`
	PlanID     string     `json:"plan_id"`
	PriceID    string     `json:"price_id"`
	Addons     []string   `json:"addons,omitempty"`
	Quantity   int        `json:"quantity"`
	Status     Status     `json:"status"`
	Collection Collection `json:"collection"`
	Currency   string     `json:"currency"`

	CurrentPeriodStart time.Time `json:"current_period_start"`
	CurrentPeriodEnd   time.Time `json:"current_period_end"`
	TrialEnd           time.Time `json:"trial_end,omitzero"`

	// CancelAtPeriodEnd ends the subscription when the period ends.
	CancelAtPeriodEnd bool      `json:"cancel_at_period_end,omitempty"`
	CanceledAt        time.Time `json:"canceled_at,omitzero"`
	EndedAt           time.Time `json:"ended_at,omitzero"`
	CancelReason      string    `json:"cancel_reason,omitempty"`

	// PendingPriceID and PendingQuantity take effect at the next renewal
	// (a downgrade, or any change of a gateway-run subscription).
	PendingPriceID  string `json:"pending_price_id,omitempty"`
	PendingQuantity int    `json:"pending_quantity,omitempty"`

	// LatestInvoiceID is the invoice of the current period.
	LatestInvoiceID string `json:"latest_invoice_id,omitempty"`
	// PaymentSubscriptionID is the pkg/payment subscription of a
	// gateway-run subscription.
	PaymentSubscriptionID string `json:"payment_subscription_id,omitempty"`
	// PendingPaymentSubID is the replacement gateway subscription of a plan
	// change, until its checkout is finished.
	PendingPaymentSubID string `json:"pending_payment_sub_id,omitempty"`
	// BilledTo is the partner that pays for the subscription (a reseller
	// that bills its customers itself). Such subscriptions never invoice the
	// customer: each period fires EventPeriodStarted and plan changes fire
	// EventPlanChanged, and the partner module bills the partner.
	BilledTo string `json:"billed_to,omitempty"`
	// CheckoutURL is where the customer finishes a gateway checkout while
	// the subscription is incomplete.
	CheckoutURL string `json:"checkout_url,omitempty"`

	// Dunning
	FailedAttempts int       `json:"failed_attempts,omitempty"`
	NextRetryAt    time.Time `json:"next_retry_at,omitzero"`
	LastFailure    string    `json:"last_failure,omitempty"`

	Meta      map[string]string `json:"meta,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
	UpdatedAt time.Time         `json:"updated_at"`
	Version   int               `json:"version"`
}

// Event is the payload of billing events.
type Event struct {
	Subscription *Subscription
	From         Status
	// InvoiceID is set for invoice events.
	InvoiceID string
	Reason    string
	// PeriodStart and PeriodEnd are the period of EventPeriodStarted, and
	// what is left of the period on EventPlanChanged.
	PeriodStart time.Time
	PeriodEnd   time.Time
	// FromPriceID and FromQuantity are what a plan change moved from; At is
	// when it took effect.
	FromPriceID  string
	FromQuantity int
	// FromPeriodStart and FromPeriodEnd are the period the change happened
	// in (before a change of interval started a new one).
	FromPeriodStart time.Time
	FromPeriodEnd   time.Time
	At              time.Time
}

// Events fired on Options.Events. Every status change fires
// EventSubscriptionUpdated and "saas.subscription." + the new status.
const (
	EventSubscriptionUpdated = "saas.subscription.updated"
	EventSubscriptionRenewed = "saas.subscription.renewed"
	EventPlanChanged         = "saas.subscription.plan_changed"
	EventPaymentFailed       = "saas.subscription.payment_failed"
	EventTrialEnding         = "saas.subscription.trial_ending"
	// EventPeriodStarted fires when a partner-billed subscription (BilledTo)
	// starts a paid period: on subscribing, at the end of a trial, at every
	// renewal, and when a change of interval starts a new period.
	EventPeriodStarted = "saas.subscription.period_started"
)

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}
