package saas

import "github.com/golaravel/gofilament-affiliates/billing"

// Billing is the billing gofilament-affiliates' partner programs run on
// (partners.Options.Billing).
var (
	_ billing.Service = (*Billing)(nil)
	_ billing.Addons  = (*Billing)(nil)
)

// The records the partner programs share with billing are declared in
// gofilament-affiliates' package billing, so partners needs no import of this
// module. They are the same types under both names.
type (
	// Plan is what is sold: "starter", "pro".
	Plan = billing.Plan
	// Price is what a plan costs in one currency and interval.
	Price = billing.Price
	// Interval is how often a price bills.
	Interval = billing.Interval
	// Collection is how a subscription is paid.
	Collection = billing.Collection
	// Customer is the billing side of one tenant.
	Customer = billing.Customer
	// CustomerQuery filters Customers.
	CustomerQuery = billing.CustomerQuery
	// Subscription is a customer's subscription to a plan's price.
	Subscription = billing.Subscription
	// SubscriptionOffer is an offer as a subscription holds it.
	SubscriptionOffer = billing.SubscriptionOffer
	// Status is where a subscription stands.
	Status = billing.Status
	// SubscribeRequest is what Subscribe takes.
	SubscribeRequest = billing.SubscribeRequest
	// ChangeRequest is what ChangePlan takes.
	ChangeRequest = billing.ChangeRequest
	// Event is the payload of billing events.
	Event = billing.Event
	// PriceOverride is what a PriceFunc bills a subscription instead of its
	// price's list amounts.
	PriceOverride = billing.PriceOverride
	// PriceFunc decides what a subscription pays for a price.
	PriceFunc = billing.PriceFunc
	// LineCosts are the LineCost and LineUpstream of an amount.
	LineCosts = billing.LineCosts
)

// Values of Interval, Collection and Status, and the tags of invoice lines:
// see package billing.
const (
	Monthly = billing.Monthly
	Yearly  = billing.Yearly

	CollectCard    = billing.CollectCard
	CollectGateway = billing.CollectGateway
	CollectInvoice = billing.CollectInvoice

	Incomplete = billing.Incomplete
	Trialing   = billing.Trialing
	Active     = billing.Active
	PastDue    = billing.PastDue
	Canceled   = billing.Canceled
	Ended      = billing.Ended

	FeeSetup     = billing.FeeSetup
	FeeRecurring = billing.FeeRecurring
	LineCost     = billing.LineCost
	LineUpstream = billing.LineUpstream
)
