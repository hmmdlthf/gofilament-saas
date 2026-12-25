package saas

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hmmdlthf/golaravel/pkg/events"
	"github.com/hmmdlthf/golaravel/pkg/features"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
	"github.com/hmmdlthf/golaravel/pkg/invoice/proofs"
	"github.com/hmmdlthf/golaravel/pkg/payment"
)

// Options configure Billing.
type Options struct {
	Store Store
	// Payments collects the money. The platform's own gateways are used
	// (payment.ForPlatform), so a manager with tenancy works too.
	Payments *payment.Manager
	// Invoices issues the customer invoices.
	Invoices *invoice.Manager
	// Proofs, when set, takes the payments customers report on their
	// invoices (golaravel pkg/invoice/proofs), and the admin screens let
	// staff confirm or reject them. It must use the same Invoices.
	Proofs *proofs.Manager
	// IssuerID is the platform's invoice issuer.
	IssuerID string
	// GatewayID is the gateway prices use when they name none.
	GatewayID string
	// Features, when set, checks each plan's feature values.
	Features *features.Manager
	// Tax returns the tax for a customer's invoice lines (VAT, GST), or nil.
	Tax func(ctx context.Context, c *Customer) *invoice.Tax
	// Dunning are the delays between retries of a failed renewal. After the
	// last retry fails the subscription is canceled. Default 1, 3 and 5
	// days.
	Dunning []time.Duration
	// InvoiceDays is how long invoice-collected subscriptions have to pay
	// (the invoice's due date); default 14.
	InvoiceDays int
	// OfferNotices are the days before an offer price ends when
	// EventOfferEnding fires; default 30 and 7.
	OfferNotices []int
	// Events receives billing events and is where Billing listens for
	// payment and invoice events. Pass the dispatcher the payment and
	// invoice managers use; default the global one (pkg/events).
	Events *events.Dispatcher
	// LinkKey signs the pay and card links (Links). Required for them.
	LinkKey []byte
	// BaseURL is the app's public URL, for those links; Prefix is where
	// Routes mounts them (default "/billing").
	BaseURL string
	Prefix  string
	// ReturnURL is where customers land after saving a card or paying an
	// invoice; default BaseURL.
	ReturnURL func(c *Customer) string
	// SetupWindow is how long after a customer was last billed a new
	// subscription still counts as a return and pays no setup fee again;
	// default 365 days.
	SetupWindow time.Duration
	Now         func() time.Time
	Logger      *slog.Logger
}

// Billing runs plans, customers and subscriptions.
type Billing struct {
	store     Store
	payments  *payment.Manager
	invoices  *invoice.Manager
	proofs    *proofs.Manager
	issuer    string
	gateway   string
	features  *features.Manager
	tax       func(ctx context.Context, c *Customer) *invoice.Tax
	dunning   []time.Duration
	invDays   int
	listen    func(name string, l events.Listener)
	dispatch  func(name string, payload any)
	linkKey   []byte
	baseURL   string
	prefix    string
	returnURL func(c *Customer) string
	now       func() time.Time
	log       *slog.Logger
	// setupWindow: see Options.SetupWindow.
	setupWindow time.Duration
	// beforeRenewal hooks run before a period is renewed (BeforeRenewal).
	beforeRenewal []func(ctx context.Context, s *Subscription)
	orders        sync.Mutex // one BuyAddon at a time
	// pricer overrides what subscriptions pay (UsePricer).
	pricer PriceFunc
	// notices are Options.OfferNotices, longest first; noticesAt is when
	// they were last looked for.
	notices   []int
	noticeMu  sync.Mutex
	noticesAt time.Time
}

// BeforeRenewal registers fn to run before each renewal, with the
// subscription as it is; the renewal then reloads it, so fn may change it
// (the partner module completes a transfer due at the renewal, which can
// change who the new period is billed to).
func (b *Billing) BeforeRenewal(fn func(ctx context.Context, s *Subscription)) {
	b.beforeRenewal = append(b.beforeRenewal, fn)
}

// New returns Billing and starts listening for payment and invoice events.
func New(opts Options) (*Billing, error) {
	if opts.Store == nil || opts.Payments == nil || opts.Invoices == nil || opts.IssuerID == "" {
		return nil, fmt.Errorf("%w: Store, Payments, Invoices and IssuerID are required", ErrInvalid)
	}
	b := &Billing{store: opts.Store, payments: opts.Payments, invoices: opts.Invoices, proofs: opts.Proofs, issuer: opts.IssuerID,
		gateway: opts.GatewayID, features: opts.Features, tax: opts.Tax, dunning: opts.Dunning, invDays: opts.InvoiceDays,
		linkKey: opts.LinkKey, baseURL: strings.TrimRight(opts.BaseURL, "/"), prefix: "/" + strings.Trim(opts.Prefix, "/"),
		returnURL: opts.ReturnURL, now: opts.Now, log: opts.Logger, setupWindow: opts.SetupWindow}
	if b.setupWindow <= 0 {
		b.setupWindow = 365 * 24 * time.Hour
	}
	if len(b.dunning) == 0 {
		b.dunning = []time.Duration{24 * time.Hour, 72 * time.Hour, 120 * time.Hour}
	}
	b.notices = slices.Clone(opts.OfferNotices)
	if len(b.notices) == 0 {
		b.notices = []int{30, 7}
	}
	slices.SortFunc(b.notices, func(x, y int) int { return y - x })
	if b.invDays <= 0 {
		b.invDays = 14
	}
	if opts.Prefix == "" {
		b.prefix = "/billing"
	}
	if b.now == nil {
		b.now = time.Now
	}
	if b.log == nil {
		b.log = slog.Default()
	}
	if d := opts.Events; d != nil {
		b.listen, b.dispatch = d.Listen, func(n string, p any) { _ = d.Dispatch(n, p) }
	} else {
		b.listen, b.dispatch = events.Listen, func(n string, p any) { _ = events.Dispatch(n, p) }
	}
	b.subscribeEvents()
	return b, nil
}

func newID(prefix string) string {
	buf := make([]byte, 12)
	_, _ = rand.Read(buf)
	return prefix + "_" + hex.EncodeToString(buf)
}

// pctx and ictx are the platform scopes of the payment and invoice
// managers: the platform bills its customers.
func pctx(ctx context.Context) context.Context { return payment.ForPlatform(ctx) }
func ictx(ctx context.Context) context.Context { return invoice.ForPlatform(ctx) }

func money(amount int64, currency string) string { return payment.FormatMoney(amount, currency) }

// ---- plans and prices ----------------------------------------------------------

var planKey = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// SavePlan creates a plan (empty ID) or updates one. Feature values are
// checked against Options.Features.
func (b *Billing) SavePlan(ctx context.Context, p *Plan) (*Plan, error) {
	c := *p
	c.Key, c.Name = strings.TrimSpace(c.Key), strings.TrimSpace(c.Name)
	if !planKey.MatchString(c.Key) {
		return nil, fmt.Errorf("%w: plan key %q (lowercase letters, digits, - and _)", ErrInvalid, c.Key)
	}
	if c.Name == "" {
		return nil, fmt.Errorf("%w: the plan needs a name", ErrInvalid)
	}
	if c.TrialDays < 0 {
		return nil, fmt.Errorf("%w: trial days", ErrInvalid)
	}
	if b.features != nil && len(c.Features) > 0 {
		if err := b.features.CheckPlanValues(c.Features); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
	}
	now := b.now()
	c.UpdatedAt = now
	if c.ID == "" {
		c.ID, c.CreatedAt, c.Version = newID("plan"), now, 0
		if err := b.store.CreatePlan(ctx, &c); err != nil {
			if errors.Is(err, ErrDuplicate) {
				return nil, fmt.Errorf("%w: a plan with the key %q exists", ErrInvalid, c.Key)
			}
			return nil, err
		}
		return &c, nil
	}
	prev, err := b.store.Plan(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	c.CreatedAt, c.Version = prev.CreatedAt, prev.Version
	if err := b.store.UpdatePlan(ctx, &c); err != nil {
		if errors.Is(err, ErrDuplicate) {
			return nil, fmt.Errorf("%w: a plan with the key %q exists", ErrInvalid, c.Key)
		}
		return nil, err
	}
	return &c, nil
}

// Plan returns a plan.
func (b *Billing) Plan(ctx context.Context, id string) (*Plan, error) { return b.store.Plan(ctx, id) }

// Plans lists every plan, by Sort then name.
func (b *Billing) Plans(ctx context.Context) ([]*Plan, error) { return b.store.Plans(ctx) }

// CreatePrice adds a price to a plan. Prices can't be edited once created
// (subscribers renew at them); archive one and add another instead.
func (b *Billing) CreatePrice(ctx context.Context, p Price) (*Price, error) {
	if _, err := b.store.Plan(ctx, p.PlanID); err != nil {
		return nil, fmt.Errorf("plan %q: %w", p.PlanID, err)
	}
	p.Currency = strings.ToUpper(strings.TrimSpace(p.Currency))
	if len(p.Currency) != 3 || p.Amount < 0 {
		return nil, fmt.Errorf("%w: a price needs a currency and an amount of zero or more", ErrInvalid)
	}
	switch p.Interval {
	case "":
		p.Interval = Monthly
	case Monthly, Yearly:
	default:
		return nil, fmt.Errorf("%w: interval %q (month or year)", ErrInvalid, p.Interval)
	}
	if p.IntervalCount <= 0 {
		p.IntervalCount = 1
	}
	switch p.Collection {
	case "":
		p.Collection = CollectCard
	case CollectCard, CollectGateway, CollectInvoice:
	default:
		return nil, fmt.Errorf("%w: collection %q", ErrInvalid, p.Collection)
	}
	if err := checkSetupFee(&p, p.SetupFee); err != nil {
		return nil, err
	}
	if p.Collection != CollectInvoice && payment.Pick(p.GatewayID, b.gateway) == "" {
		return nil, fmt.Errorf("%w: the price needs a gateway (or set Options.GatewayID)", ErrInvalid)
	}
	now := b.now()
	p.ID, p.CreatedAt, p.UpdatedAt, p.Version, p.Archived = newID("price"), now, now, 0, false
	if err := b.store.CreatePrice(ctx, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// ArchivePrice stops a price being chosen; subscribers keep it.
func (b *Billing) ArchivePrice(ctx context.Context, id string, archived bool) (*Price, error) {
	for attempt := 0; ; attempt++ {
		p, err := b.store.Price(ctx, id)
		if err != nil {
			return nil, err
		}
		p.Archived, p.UpdatedAt = archived, b.now()
		err = b.store.UpdatePrice(ctx, p)
		if errors.Is(err, ErrConflict) && attempt < 3 {
			continue
		}
		return p, err
	}
}

// SetPriceSetupFee changes a price's setup fee (prices are otherwise
// fixed). It applies to setup fees charged from now on.
func (b *Billing) SetPriceSetupFee(ctx context.Context, id string, fee int64) (*Price, error) {
	for attempt := 0; ; attempt++ {
		p, err := b.store.Price(ctx, id)
		if err != nil {
			return nil, err
		}
		if err := checkSetupFee(p, fee); err != nil {
			return nil, err
		}
		p.SetupFee, p.UpdatedAt = fee, b.now()
		err = b.store.UpdatePrice(ctx, p)
		if errors.Is(err, ErrConflict) && attempt < 3 {
			continue
		}
		return p, err
	}
}

func checkSetupFee(p *Price, fee int64) error {
	switch {
	case fee < 0:
		return fmt.Errorf("%w: a setup fee can't be negative", ErrInvalid)
	case fee > 0 && p.Collection == CollectGateway:
		return fmt.Errorf("%w: a gateway-run price can't have a setup fee", ErrInvalid)
	}
	return nil
}

// Price returns a price.
func (b *Billing) Price(ctx context.Context, id string) (*Price, error) {
	return b.store.Price(ctx, id)
}

// Prices lists a plan's prices (every plan's with planID "").
func (b *Billing) Prices(ctx context.Context, planID string) ([]*Price, error) {
	return b.store.Prices(ctx, planID)
}

// ---- customers -----------------------------------------------------------------

// EnsureCustomer returns the tenant's customer, creating it from c when the
// tenant has none.
func (b *Billing) EnsureCustomer(ctx context.Context, c Customer) (*Customer, error) {
	c.TenantID = strings.TrimSpace(c.TenantID)
	if c.TenantID == "" {
		return nil, fmt.Errorf("%w: the customer needs a tenant", ErrInvalid)
	}
	if got, err := b.store.CustomerByTenant(ctx, c.TenantID); err == nil {
		return got, nil
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	now := b.now()
	c.ID, c.CreatedAt, c.UpdatedAt, c.Version = newID("cus"), now, now, 0
	c.Currency = strings.ToUpper(c.Currency)
	if err := b.store.CreateCustomer(ctx, &c); err != nil {
		if errors.Is(err, ErrDuplicate) {
			return b.store.CustomerByTenant(ctx, c.TenantID)
		}
		return nil, err
	}
	return &c, nil
}

// UpdateCustomer changes a customer's details in fn.
func (b *Billing) UpdateCustomer(ctx context.Context, id string, fn func(c *Customer) error) (*Customer, error) {
	for attempt := 0; ; attempt++ {
		c, err := b.store.Customer(ctx, id)
		if err != nil {
			return nil, err
		}
		keep := *c
		if err := fn(c); err != nil {
			return nil, err
		}
		c.ID, c.TenantID, c.CreatedAt, c.Version, c.UpdatedAt = keep.ID, keep.TenantID, keep.CreatedAt, keep.Version, b.now()
		err = b.store.UpdateCustomer(ctx, c)
		if errors.Is(err, ErrConflict) && attempt < 5 {
			continue
		}
		return c, err
	}
}

// Customer returns a customer.
func (b *Billing) Customer(ctx context.Context, id string) (*Customer, error) {
	return b.store.Customer(ctx, id)
}

// CustomerByTenant returns a tenant's customer.
func (b *Billing) CustomerByTenant(ctx context.Context, tenantID string) (*Customer, error) {
	return b.store.CustomerByTenant(ctx, tenantID)
}

// Customers lists customers, newest first.
func (b *Billing) Customers(ctx context.Context, q CustomerQuery) ([]*Customer, int, error) {
	return b.store.Customers(ctx, q)
}

func partyOf(c *Customer) invoice.Party {
	return invoice.Party{ID: c.TenantID, Name: payment.Pick(c.Name, c.TenantID), Email: c.Email, Address: c.Address,
		TaxID: c.TaxID, Country: c.Country}
}

// SaveCard starts saving a card for the customer at gateway (empty: the
// default gateway). Send the customer to the returned method's PayURL;
// when the card is saved it becomes the customer's card, and a past-due
// subscription is charged again.
func (b *Billing) SaveCard(ctx context.Context, customerID, gatewayID, successURL, cancelURL string) (*payment.PaymentMethod, string, error) {
	c, err := b.store.Customer(ctx, customerID)
	if err != nil {
		return nil, "", err
	}
	gw := payment.Pick(gatewayID, b.gateway)
	pm, err := b.payments.SavePaymentMethod(pctx(ctx), gw, payment.PreapprovalRequest{
		CustomerRef: c.ID, Customer: payment.Customer{FirstName: c.Name, Email: c.Email},
		Currency: c.Currency, Description: "Card for your subscription", SuccessURL: successURL, CancelURL: cancelURL,
		Metadata: map[string]string{"saas_customer": c.ID}})
	if err != nil {
		return nil, "", err
	}
	return pm, b.payments.URL(pm.ID + "/pay"), nil
}

// ---- subscriptions --------------------------------------------------------------

// Subscribe subscribes a customer to a price. A customer has one live
// subscription at a time; change it with ChangePlan.
//
//   - Card: with a trial it starts trialing; otherwise the first period is
//     invoiced and charged to the customer's card (it stays incomplete when
//     there is no card or the charge fails).
//   - Gateway: the subscription is incomplete until the customer finishes
//     the gateway's checkout at CheckoutURL.
//   - Invoice: active at once, with an open invoice for the first period.
func (b *Billing) Subscribe(ctx context.Context, customerID string, req SubscribeRequest) (*Subscription, error) {
	c, err := b.store.Customer(ctx, customerID)
	if err != nil {
		return nil, err
	}
	price, plan, err := b.choosable(ctx, req.PriceID)
	if err != nil {
		return nil, err
	}
	if live, _, _ := b.store.Subscriptions(ctx, SubscriptionQuery{CustomerID: c.ID, Live: true, PerPage: 1}); len(live) > 0 {
		return nil, fmt.Errorf("%w: the customer already has a subscription; change its plan instead", ErrStatus)
	}
	if open, _, _ := b.store.Subscriptions(ctx, SubscriptionQuery{CustomerID: c.ID, Status: Incomplete, PerPage: 1}); len(open) > 0 {
		return nil, fmt.Errorf("%w: the customer has an incomplete subscription; finish or cancel it first", ErrStatus)
	}
	if req.Quantity <= 0 {
		req.Quantity = 1
	}
	trial := plan.TrialDays
	if req.TrialDays != nil {
		trial = *req.TrialDays
	}
	addons, err := b.normalizeAddons(ctx, req.Addons, nil)
	if err != nil {
		return nil, err
	}
	now := b.now()
	var offer *SubscriptionOffer
	if req.OfferID != "" {
		if req.BilledTo != "" || price.Collection == CollectGateway {
			return nil, fmt.Errorf("%w: a subscription billed by a partner or run by a gateway can't have an offer", ErrInvalid)
		}
		if offer, err = b.takeOffer(ctx, req.OfferID, price, req.OfferSeen, now.AddDate(0, 0, max(trial, 0)), false); err != nil {
			return nil, err
		}
	}
	s := &Subscription{ID: newID("sub"), CustomerID: c.ID, TenantID: c.TenantID, PlanID: plan.ID, PriceID: price.ID,
		Addons: addons, Quantity: req.Quantity, Collection: price.Collection, Currency: price.Currency, Meta: req.Meta, BilledTo: req.BilledTo, Offer: offer,
		CreatedAt: now, UpdatedAt: now}
	if s.BilledTo != "" {
		if price.Collection == CollectGateway {
			return nil, fmt.Errorf("%w: a gateway-run price can't be billed to a partner", ErrInvalid)
		}
		s.Status, s.CurrentPeriodStart, s.CurrentPeriodEnd = Active, now, advance(now, price)
		if trial > 0 {
			s.Status, s.CurrentPeriodEnd, s.TrialEnd = Trialing, now.AddDate(0, 0, trial), now.AddDate(0, 0, trial)
		}
		if err := b.store.CreateSubscription(ctx, s); err != nil {
			return nil, err
		}
		b.fire(s, "", "")
		if s.Status == Active {
			b.dispatch(EventPeriodStarted, Event{Subscription: s, PeriodStart: s.CurrentPeriodStart, PeriodEnd: s.CurrentPeriodEnd})
		}
		return s, nil
	}
	switch {
	case price.Collection == CollectGateway:
		s.Status = Incomplete
		s.CurrentPeriodStart = now
	case trial > 0:
		s.Status, s.CurrentPeriodStart = Trialing, now
		s.CurrentPeriodEnd, s.TrialEnd = now.AddDate(0, 0, trial), now.AddDate(0, 0, trial)
	default:
		s.Status, s.CurrentPeriodStart, s.CurrentPeriodEnd = Incomplete, now, advance(now, price)
		if price.Collection == CollectInvoice {
			s.Status = Active
		}
	}
	if err := b.store.CreateSubscription(ctx, s); err != nil {
		if offer != nil {
			b.releaseOffer(ctx, offer.OfferID)
		}
		return nil, err
	}
	b.fire(s, "", "")
	switch {
	case price.Collection == CollectGateway:
		return b.startGateway(ctx, s, c, price, plan, req.SuccessURL, req.CancelURL, false)
	case s.Status == Trialing:
		return s, nil
	}
	inv, err := b.periodInvoice(ctx, s, c, price, plan, s.Quantity, s.CurrentPeriodStart, s.CurrentPeriodEnd, nil)
	if err != nil {
		return nil, err
	}
	s, err = b.change(ctx, s.ID, "invoiced", func(s *Subscription) error {
		s.LatestInvoiceID = inv.ID
		if price.Collection == CollectInvoice {
			s.NextRetryAt = inv.DueAt
		}
		return nil
	})
	if err != nil || price.Collection == CollectInvoice || inv.Status == invoice.Paid {
		if err == nil && inv.Status == invoice.Paid {
			return b.invoicePaid(ctx, inv.ID)
		}
		return s, err
	}
	return b.collect(ctx, s.ID, inv)
}

// choosable returns a price customers may subscribe to and its plan.
func (b *Billing) choosable(ctx context.Context, priceID string) (*Price, *Plan, error) {
	price, err := b.store.Price(ctx, priceID)
	if err != nil {
		return nil, nil, fmt.Errorf("price %q: %w", priceID, err)
	}
	plan, err := b.store.Plan(ctx, price.PlanID)
	if err != nil {
		return nil, nil, err
	}
	if price.Archived || plan.Archived {
		return nil, nil, fmt.Errorf("%w: the price or plan is archived", ErrInvalid)
	}
	return price, plan, nil
}

// advance is the end of a period starting at t.
func advance(t time.Time, p *Price) time.Time {
	n := max(p.IntervalCount, 1)
	if p.Interval == Yearly {
		return t.AddDate(n, 0, 0)
	}
	return t.AddDate(0, n, 0)
}

func totalOf(p *Price, qty int) int64 {
	if p.PerSeat {
		return p.Amount * int64(max(qty, 1))
	}
	return p.Amount
}

// Subscription returns a subscription.
func (b *Billing) Subscription(ctx context.Context, id string) (*Subscription, error) {
	return b.store.Subscription(ctx, id)
}

// Subscriptions lists subscriptions, newest first.
func (b *Billing) Subscriptions(ctx context.Context, q SubscriptionQuery) ([]*Subscription, int, error) {
	return b.store.Subscriptions(ctx, q)
}

// LiveSubscription is the tenant's trialing, active or past-due
// subscription (ErrNotFound when it has none).
func (b *Billing) LiveSubscription(ctx context.Context, tenantID string) (*Subscription, error) {
	list, _, err := b.store.Subscriptions(ctx, SubscriptionQuery{TenantID: tenantID, Live: true, PerPage: 1})
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, ErrNotFound
	}
	return list[0], nil
}

// change applies fn to a subscription and stores it, retrying when it
// changed concurrently, then fires the status events.
func (b *Billing) change(ctx context.Context, id, reason string, fn func(s *Subscription) error) (*Subscription, error) {
	for attempt := 0; ; attempt++ {
		s, err := b.store.Subscription(ctx, id)
		if err != nil {
			return nil, err
		}
		from, ver := s.Status, s.Version
		if err := fn(s); err != nil {
			return nil, err
		}
		s.Version, s.UpdatedAt = ver, b.now()
		err = b.store.UpdateSubscription(ctx, s)
		if errors.Is(err, ErrConflict) && attempt < 8 {
			continue
		}
		if err != nil {
			return nil, err
		}
		if s.Status != from {
			b.fire(s, from, reason)
		}
		return s, nil
	}
}

func (b *Billing) fire(s *Subscription, from Status, reason string) {
	ev := Event{Subscription: s, From: from, Reason: reason}
	b.dispatch(EventSubscriptionUpdated, ev)
	b.dispatch("saas.subscription."+string(s.Status), ev)
}

// ---- invoices and collection ------------------------------------------------------

// periodInvoice issues (or finds) the invoice of one period. Its Ref names
// the subscription and period, so the billing run never invoices a period
// twice.
func (b *Billing) periodInvoice(ctx context.Context, s *Subscription, c *Customer, price *Price, plan *Plan, qty int,
	from, to time.Time, extra []invoice.Line) (*invoice.Invoice, error) {
	ref := "subscription:" + s.ID + ":" + strconv.FormatInt(from.Unix(), 10)
	if list, _, err := b.invoices.Invoices(ictx(ctx), invoice.Query{Ref: ref, Kind: invoice.KindInvoice, Limit: 5}); err == nil {
		for _, inv := range list {
			if inv.Status != invoice.Void {
				return inv, nil
			}
		}
	}
	var tax *invoice.Tax
	if b.tax != nil {
		tax = b.tax(ctx, c)
	}
	price, over, overridden := b.priced(ctx, s, price, from)
	desc := plan.Name
	if price.PerSeat && qty > 1 {
		desc += fmt.Sprintf(" (%d seats)", qty)
	}
	lines := []invoice.Line{{Description: desc, Quantity: int64(max(qty, 1)), UnitAmount: price.Amount, Tax: tax,
		PeriodStart: from, PeriodEnd: to, Ref: "price:" + price.ID}}
	if !price.PerSeat {
		lines[0].Quantity = 1
	}
	if price.Amount == 0 {
		lines[0].UnitAmount, lines[0].Amount = 0, 0
		lines[0].Quantity = 1
	}
	if off := b.moneyOff(ctx, s, price, overridden, qty, from); off > 0 {
		lines[0].Description += " (" + s.Offer.Name + ")"
		lines[0].Discount = off
	}
	lines[0] = costLine(lines[0], lines[0].UnitAmount*lines[0].Quantity, over, overridden)
	lines = append(lines, b.subscriptionAddonLines(ctx, s, plan, price, from, to, tax)...)
	lines = append(lines, extra...)
	// a setup fee is due on a subscription's first invoice and on a renewal
	// that moves to another price; ordinary renewals owe none
	var setupPrice *Price
	if s.LatestInvoiceID == "" || price.ID != s.PriceID {
		setupPrice = price
	}
	return b.issue(ctx, s, c, ref, lines, setupPrice)
}

// issue creates, credits and finalizes an invoice for a subscription.
//
// With setupPrice, the setup fee that price still owes the customer is
// reserved on the customer (one versioned write, so two invoices issued at
// once can't both charge it) and added as a line; it is released if the
// invoice isn't issued. With no lines and no setup fee owed it issues
// nothing (nil, nil).
func (b *Billing) issue(ctx context.Context, s *Subscription, c *Customer, ref string, lines []invoice.Line,
	setupPrice *Price) (inv *invoice.Invoice, err error) {
	if fresh, err := b.store.Customer(ctx, c.ID); err == nil {
		c = fresh
	}
	var tax *invoice.Tax
	if b.tax != nil {
		tax = b.tax(ctx, c)
	}
	setup, err := b.reserveSetup(ctx, c, s, setupPrice, tax)
	if err != nil {
		return nil, err
	}
	if setup != nil {
		defer func() {
			if err != nil {
				if rerr := b.releaseSetup(ctx, c.ID, s.Currency, setup.UnitAmount); rerr != nil {
					b.log.Error("saas: release setup fee", "customer", c.ID, "error", rerr)
				}
			}
		}()
	}
	lines = tagRecurring(lines)
	if setup != nil {
		lines = append(lines, *setup)
	}
	if len(lines) == 0 {
		return nil, nil
	}
	if fresh, err := b.store.Customer(ctx, c.ID); err == nil {
		c = fresh
	}
	draft, err := b.invoices.CreateDraft(ictx(ctx), invoice.Invoice{IssuerID: b.issuer, Currency: s.Currency,
		Customer: partyOf(c), Ref: ref, Lines: lines, Notes: b.priceNote(ctx, s),
		Meta: map[string]string{"saas_subscription": s.ID, "saas_customer": c.ID}})
	if err != nil {
		return nil, err
	}
	// the customer's credit (from downgrades, or given with AddCredit) comes off
	// first, except where the gateway has charged the full price already
	if credit := c.Credit[s.Currency]; credit > 0 && draft.Total > 0 && s.Collection != CollectGateway {
		use := min(credit, draft.Total)
		var costs LineCosts
		if _, err := b.UpdateCustomer(ctx, c.ID, func(c *Customer) error {
			have := c.Credit[s.Currency]
			if have < use {
				use = have
			}
			if cc, ok := c.CreditCosts[s.Currency]; ok && have > 0 {
				costs = LineCosts{Cost: scale(cc.Cost, use, have), Upstream: scale(cc.Upstream, use, have)}
				cc.Cost, cc.Upstream = cc.Cost-costs.Cost, cc.Upstream-costs.Upstream
				if cc.Cost == 0 && cc.Upstream == 0 {
					delete(c.CreditCosts, s.Currency)
				} else {
					c.CreditCosts[s.Currency] = cc
				}
			}
			c.Credit[s.Currency] -= use
			return nil
		}); err != nil {
			return nil, err
		}
		if use > 0 {
			if draft, err = b.invoices.UpdateDraft(ictx(ctx), draft.ID, func(inv *invoice.Invoice) error {
				inv.Lines = append(inv.Lines, creditLine(c, use, costs))
				return nil
			}); err != nil {
				return nil, err
			}
		}
	}
	return b.invoices.Finalize(ictx(ctx), draft.ID)
}

// collect charges an open invoice to the customer's card and records the
// outcome on the subscription.
func (b *Billing) collect(ctx context.Context, subID string, inv *invoice.Invoice) (*Subscription, error) {
	c, err := b.store.Customer(ctx, inv.Meta["saas_customer"])
	if err != nil {
		return nil, err
	}
	if inv.Status == invoice.Paid {
		return b.invoicePaid(ctx, inv.ID)
	}
	if c.PaymentMethodID == "" {
		return b.paymentFailed(ctx, subID, ErrNoPaymentMethod.Error())
	}
	p, err := b.payments.Charge(pctx(ctx), c.PaymentMethodID, payment.ChargeRequest{
		Reference: inv.Number, Amount: inv.AmountDue, Currency: inv.Currency, Description: "Invoice " + inv.Number,
		Metadata: map[string]string{"saas_invoice": inv.ID, "saas_subscription": subID}})
	if err != nil {
		return b.paymentFailed(ctx, subID, err.Error())
	}
	switch {
	case p.Status.Successful():
		if _, err := b.invoices.RecordPayment(ictx(ctx), inv.ID, invoice.PaymentRecord{Ref: p.ID, Amount: inv.AmountDue,
			Method: p.Driver}); err != nil && !errors.Is(err, invoice.ErrStatus) {
			return nil, err
		}
		return b.invoicePaid(ctx, inv.ID)
	case p.Status == payment.StatusPending || p.Status == payment.StatusAuthorized:
		return b.store.Subscription(ctx, subID) // a webhook settles it
	}
	return b.paymentFailedBy(ctx, subID, payment.Pick(p.FailureReason, "The card was declined"), p.ID)
}

// invoicePaid brings the invoice's subscription up to date once paid.
func (b *Billing) invoicePaid(ctx context.Context, invoiceID string) (*Subscription, error) {
	inv, err := b.invoices.Invoice(ictx(ctx), invoiceID)
	if err != nil {
		return nil, err
	}
	subID := inv.Meta["saas_subscription"]
	if subID == "" {
		return nil, b.addonPaid(ctx, inv)
	}
	renewed := false
	s, err := b.change(ctx, subID, "paid", func(s *Subscription) error {
		renewed = false
		if s.LatestInvoiceID != inv.ID || s.Meta["paid_invoice"] == inv.ID {
			return nil // an older invoice, or seen already
		}
		if s.Meta == nil {
			s.Meta = map[string]string{}
		}
		s.Meta["paid_invoice"] = inv.ID
		s.FailedAttempts, s.NextRetryAt, s.LastFailure = 0, time.Time{}, ""
		if s.Status == PastDue || s.Status == Incomplete {
			s.Status, renewed = Active, true
		} else if s.Status == Active {
			renewed = true
		}
		return nil
	})
	if err == nil && renewed {
		b.dispatch(EventSubscriptionRenewed, Event{Subscription: s, InvoiceID: inv.ID})
	}
	return s, err
}

// paymentFailed starts or continues dunning.
func (b *Billing) paymentFailed(ctx context.Context, subID, reason string) (*Subscription, error) {
	return b.paymentFailedBy(ctx, subID, reason, "")
}

// paymentFailedBy is paymentFailed for a payment, counted once however
// often its failure is reported.
func (b *Billing) paymentFailedBy(ctx context.Context, subID, reason, paymentID string) (*Subscription, error) {
	var give, repeat bool
	s, err := b.change(ctx, subID, "payment_failed", func(s *Subscription) error {
		give, repeat = false, false
		if paymentID != "" {
			if s.Meta["failed_payment"] == paymentID {
				repeat = true
				return nil
			}
			if s.Meta == nil {
				s.Meta = map[string]string{}
			}
			s.Meta["failed_payment"] = paymentID
		}
		s.LastFailure = reason
		if s.Status == Incomplete {
			return nil // the customer is still signing up: nothing to retry
		}
		s.FailedAttempts++
		if s.FailedAttempts > len(b.dunning) {
			give = true
			s.Status, s.CanceledAt, s.EndedAt, s.CancelReason = Canceled, b.now(), b.now(), "Payment failed: "+reason
			s.NextRetryAt = time.Time{}
			return nil
		}
		s.Status, s.NextRetryAt = PastDue, b.now().Add(b.dunning[s.FailedAttempts-1])
		return nil
	})
	if err != nil || repeat {
		return s, err
	}
	b.dispatch(EventPaymentFailed, Event{Subscription: s, InvoiceID: s.LatestInvoiceID, Reason: reason})
	if give && s.LatestInvoiceID != "" {
		if _, err := b.invoices.MarkUncollectible(ictx(ctx), s.LatestInvoiceID, "Payment failed after retries"); err != nil &&
			!errors.Is(err, invoice.ErrStatus) {
			b.log.Warn("saas: could not write off the invoice", "invoice", s.LatestInvoiceID, "error", err)
		}
	}
	return s, nil
}

// ---- plan changes ---------------------------------------------------------------

// ChangePlan moves a subscription to another price or seat count.
//
// For card-billed subscriptions an upgrade happens now: the unused time on
// the old price is credited, the rest of the period at the new price is
// invoiced and charged. A downgrade waits for the next renewal unless
// AtPeriodEnd is false, in which case the difference becomes credit for
// the next invoices. A change of interval (monthly to yearly) starts a new
// period now. Trialing subscriptions just switch.
//
// Gateway-run subscriptions switch through a new checkout: the current one
// keeps running until the customer finishes it at CheckoutURL.
func (b *Billing) ChangePlan(ctx context.Context, subID string, req ChangeRequest) (*Subscription, error) {
	s, err := b.store.Subscription(ctx, subID)
	if err != nil {
		return nil, err
	}
	if !s.Status.Live() {
		return nil, fmt.Errorf("%w: a %s subscription can't change plan", ErrStatus, s.Status)
	}
	old, err := b.store.Price(ctx, s.PriceID)
	if err != nil {
		return nil, err
	}
	next, plan := old, (*Plan)(nil)
	if req.PriceID != "" && req.PriceID != s.PriceID {
		if next, plan, err = b.choosable(ctx, req.PriceID); err != nil {
			return nil, err
		}
	} else if plan, err = b.store.Plan(ctx, s.PlanID); err != nil {
		return nil, err
	}
	qty := req.Quantity
	if qty <= 0 {
		qty = s.Quantity
	}
	if next.ID == old.ID && qty == s.Quantity {
		return s, nil
	}
	if next.Currency != s.Currency {
		return nil, fmt.Errorf("%w: the new price is in %s, the subscription in %s", ErrInvalid, next.Currency, s.Currency)
	}
	if next.Collection != s.Collection {
		return nil, fmt.Errorf("%w: the new price is collected by %s, the subscription by %s", ErrInvalid, next.Collection, s.Collection)
	}
	c, err := b.store.Customer(ctx, s.CustomerID)
	if err != nil {
		return nil, err
	}
	if s.Collection == CollectGateway && s.BilledTo == "" {
		return b.startGateway(ctx, s, c, next, plan, req.SuccessURL, req.CancelURL, true, qty)
	}
	now := b.now()
	old, oldOver, oldOK := b.priced(ctx, s, old, now)
	next, nextOver, nextOK := b.priced(ctx, s, next, now)
	oldTotal, newTotal := totalOf(old, s.Quantity), totalOf(next, qty)
	sameInterval := sameEvery(old, next)
	later := newTotal < oldTotal && sameInterval // downgrades wait by default
	if req.AtPeriodEnd != nil {
		later = *req.AtPeriodEnd
	}
	if s.Status == Trialing {
		later = false
	}
	if s.BilledTo != "" && !later {
		return b.changeBilledTo(ctx, s, old, next, qty, sameInterval)
	}
	if later {
		s, err = b.change(ctx, s.ID, "change_scheduled", func(s *Subscription) error {
			s.PendingPriceID, s.PendingQuantity = next.ID, qty
			return nil
		})
		if err == nil {
			b.dispatch(EventPlanChanged, Event{Subscription: s, Reason: "scheduled"})
		}
		return s, err
	}
	if s.Status == Trialing {
		s, err = b.change(ctx, s.ID, "plan_changed", func(s *Subscription) error {
			s.PlanID, s.PriceID, s.Quantity, s.PendingPriceID, s.PendingQuantity = next.PlanID, next.ID, qty, "", 0
			return nil
		})
		if err == nil {
			b.dispatch(EventPlanChanged, Event{Subscription: s})
		}
		return s, err
	}

	// up or down goes by the normal prices; the money by what an offer makes
	// of them, as at the start of the period being changed
	oldTotal -= b.moneyOff(ctx, s, old, oldOK, s.Quantity, s.CurrentPeriodStart)
	newTotal -= b.moneyOff(ctx, s, next, nextOK, qty, s.CurrentPeriodStart)
	leaves := b.leavesOffer(ctx, s, next)

	// prorate the rest of the current period
	span := s.CurrentPeriodEnd.Sub(s.CurrentPeriodStart).Seconds()
	left := s.CurrentPeriodEnd.Sub(now).Seconds()
	frac := 0.0
	if span > 0 && left > 0 {
		frac = left / span
	}
	credit := int64(math.Round(float64(oldTotal) * frac))
	if s.Collection == CollectInvoice || s.Status == PastDue {
		// the old period isn't paid yet: nothing to credit
		if inv, err := b.invoices.Invoice(ictx(ctx), s.LatestInvoiceID); err == nil && inv.Status != invoice.Paid {
			credit = 0
		}
	}
	periodStart, periodEnd := s.CurrentPeriodStart, s.CurrentPeriodEnd
	var lines []invoice.Line
	if credit > 0 {
		lines = append(lines, costLine(invoice.Line{Description: "Unused time on " + b.planName(ctx, s.PlanID), Amount: -credit,
			PeriodStart: now, PeriodEnd: periodEnd}, -credit, oldOver, oldOK))
	}
	var tax *invoice.Tax
	if b.tax != nil {
		tax = b.tax(ctx, c)
	}
	if sameInterval {
		if charge := int64(math.Round(float64(newTotal) * frac)); charge > 0 {
			lines = append(lines, costLine(invoice.Line{Description: "Remaining time on " + plan.Name, Amount: charge, Tax: tax,
				PeriodStart: now, PeriodEnd: periodEnd, Ref: "price:" + next.ID}, charge, nextOver, nextOK))
		}
	} else {
		periodStart, periodEnd = now, advance(now, next)
		lines = append(lines, costLine(invoice.Line{Description: plan.Name, Amount: newTotal, Tax: tax,
			PeriodStart: periodStart, PeriodEnd: periodEnd, Ref: "price:" + next.ID}, newTotal, nextOver, nextOK))
	}
	var net int64
	for _, l := range lines {
		net += l.Amount
	}
	if net < 0 {
		// worth less than what was paid: credit the difference, no invoice
		if _, err := b.UpdateCustomer(ctx, c.ID, func(c *Customer) error {
			if c.Credit == nil {
				c.Credit = map[string]int64{}
			}
			c.Credit[s.Currency] += -net
			// the credit's cost, kept positive like the credit
			if lc := costsOf(lines); lc.Cost != 0 || lc.Upstream != 0 {
				if c.CreditCosts == nil {
					c.CreditCosts = map[string]LineCosts{}
				}
				cc := c.CreditCosts[s.Currency]
				cc.Cost, cc.Upstream = cc.Cost-lc.Cost, cc.Upstream-lc.Upstream
				c.CreditCosts[s.Currency] = cc
			}
			return nil
		}); err != nil {
			return nil, err
		}
		lines = nil
	}
	s, err = b.change(ctx, s.ID, "plan_changed", func(s *Subscription) error {
		s.PlanID, s.PriceID, s.Quantity, s.PendingPriceID, s.PendingQuantity = next.PlanID, next.ID, qty, "", 0
		s.CurrentPeriodStart, s.CurrentPeriodEnd = periodStart, periodEnd
		if leaves {
			s.Offer = nil
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	b.dispatch(EventPlanChanged, Event{Subscription: s})
	// a higher setup fee is invoiced even when the change itself left credit
	// (the credit then comes off it)
	if len(lines) == 0 && !b.setupOwed(c, s, next) {
		return s, nil
	}
	ref := "change:" + s.ID + ":" + strconv.FormatInt(now.UnixNano(), 10)
	inv, err := b.issue(ctx, s, c, ref, lines, next)
	if err != nil {
		return nil, err
	}
	if inv == nil {
		return s, nil
	}
	if s, err = b.change(ctx, s.ID, "invoiced", func(s *Subscription) error {
		s.LatestInvoiceID = inv.ID
		if s.Collection == CollectInvoice {
			s.NextRetryAt = inv.DueAt
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if s.Collection == CollectCard {
		return b.collect(ctx, s.ID, inv)
	}
	return s, nil
}

// changeBilledTo switches a partner-billed subscription now. Nothing is
// invoiced: EventPlanChanged says what it moved from and what is left of
// the period, for the partner module to prorate. A change of interval
// starts a new period (EventPeriodStarted).
func (b *Billing) changeBilledTo(ctx context.Context, s *Subscription, old, next *Price, qty int, sameInterval bool) (*Subscription, error) {
	now, fromPrice, fromQty, trialing := b.now(), s.PriceID, s.Quantity, s.Status == Trialing
	fromStart, fromEnd := s.CurrentPeriodStart, s.CurrentPeriodEnd
	s, err := b.change(ctx, s.ID, "plan_changed", func(s *Subscription) error {
		s.PlanID, s.PriceID, s.Quantity, s.PendingPriceID, s.PendingQuantity = next.PlanID, next.ID, qty, "", 0
		if !sameInterval && !trialing {
			s.CurrentPeriodStart, s.CurrentPeriodEnd = now, advance(now, next)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	ev := Event{Subscription: s, FromPriceID: fromPrice, FromQuantity: fromQty, At: now, PeriodStart: now, PeriodEnd: s.CurrentPeriodEnd,
		FromPeriodStart: fromStart, FromPeriodEnd: fromEnd}
	if !sameInterval && !trialing {
		ev.Reason = "new_period" // the old period ends now; the new one is its own period
	}
	if trialing {
		ev.Reason = "trial"
	}
	b.dispatch(EventPlanChanged, ev)
	if ev.Reason == "new_period" {
		b.dispatch(EventPeriodStarted, Event{Subscription: s, PeriodStart: s.CurrentPeriodStart, PeriodEnd: s.CurrentPeriodEnd})
	}
	return s, nil
}

// SetBilledTo moves a subscription to or from a partner's billing. The
// current period stays as it was paid; the next renewal invoices the
// customer (partnerID "") or the partner.
func (b *Billing) SetBilledTo(ctx context.Context, subID, partnerID string) (*Subscription, error) {
	return b.change(ctx, subID, "billed_to", func(s *Subscription) error {
		if !s.Status.Live() {
			return fmt.Errorf("%w: the subscription is %s", ErrStatus, s.Status)
		}
		if partnerID != "" && s.Collection == CollectGateway {
			return fmt.Errorf("%w: a gateway-run subscription can't be billed to a partner", ErrInvalid)
		}
		s.BilledTo = partnerID
		return nil
	})
}

func (b *Billing) planName(ctx context.Context, id string) string {
	if p, err := b.store.Plan(ctx, id); err == nil {
		return p.Name
	}
	return "the previous plan"
}

// ---- cancel ------------------------------------------------------------------------

// Cancel ends a subscription: at the end of the period (the customer keeps
// the plan until then; Resume undoes it), or now.
func (b *Billing) Cancel(ctx context.Context, subID string, atPeriodEnd bool, reason string) (*Subscription, error) {
	s, err := b.change(ctx, subID, "canceled", func(s *Subscription) error {
		if !s.Status.Live() && s.Status != Incomplete {
			return fmt.Errorf("%w: the subscription is %s", ErrStatus, s.Status)
		}
		s.CancelReason = reason
		if atPeriodEnd && s.Status != Incomplete {
			s.CancelAtPeriodEnd = true
			return nil
		}
		s.Status, s.CanceledAt, s.EndedAt, s.CancelAtPeriodEnd = Canceled, b.now(), b.now(), false
		return nil
	})
	if err != nil {
		return nil, err
	}
	if s.Status == Canceled && s.PaymentSubscriptionID != "" {
		if _, err := b.payments.CancelSubscription(pctx(ctx), s.PaymentSubscriptionID); err != nil {
			b.log.Warn("saas: could not cancel the gateway subscription", "subscription", s.ID, "error", err)
		}
	}
	return s, nil
}

// Resume undoes a cancel at period end.
func (b *Billing) Resume(ctx context.Context, subID string) (*Subscription, error) {
	return b.change(ctx, subID, "resumed", func(s *Subscription) error {
		if !s.Status.Live() || !s.CancelAtPeriodEnd {
			return fmt.Errorf("%w: nothing to resume", ErrStatus)
		}
		s.CancelAtPeriodEnd = false
		return nil
	})
}

// ---- billing run -----------------------------------------------------------------

// RunDue renews subscriptions whose period ended, ends trials, retries
// failed payments and ends subscriptions canceled at period end. Run it
// every few minutes from a scheduler; concurrent runs don't bill twice.
func (b *Billing) RunDue(ctx context.Context) (int, error) {
	now := b.now()
	b.offerNotices(ctx, now)
	list, err := b.store.DueSubscriptions(ctx, now, 500)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, s := range list {
		if _, err := b.process(ctx, s.ID, now); err != nil {
			b.log.Error("saas: billing run", "subscription", s.ID, "error", err)
			continue
		}
		n++
	}
	return n, nil
}

func (b *Billing) process(ctx context.Context, id string, now time.Time) (*Subscription, error) {
	s, err := b.store.Subscription(ctx, id)
	if err != nil || !due(s, now) {
		return s, err
	}
	// a retry (or an overdue invoice) comes before the period
	if !s.NextRetryAt.IsZero() && !s.NextRetryAt.After(now) {
		return b.retry(ctx, s)
	}
	if s.CancelAtPeriodEnd {
		s, err = b.change(ctx, s.ID, "ended", func(s *Subscription) error {
			if !due(s, now) || !s.CancelAtPeriodEnd {
				return nil
			}
			s.Status, s.EndedAt, s.CancelAtPeriodEnd = Ended, s.CurrentPeriodEnd, false
			return nil
		})
		if err == nil && s.PaymentSubscriptionID != "" {
			_, _ = b.payments.CancelSubscription(pctx(ctx), s.PaymentSubscriptionID)
		}
		return s, err
	}
	if s.Collection == CollectGateway {
		return s, nil // the gateway renews it
	}
	return b.renew(ctx, s)
}

// renew starts the next period: a scheduled change applies, the period is
// invoiced and (for cards) charged.
func (b *Billing) renew(ctx context.Context, s *Subscription) (*Subscription, error) {
	if len(b.beforeRenewal) > 0 {
		for _, fn := range b.beforeRenewal {
			fn(ctx, s)
		}
		var err error
		if s, err = b.store.Subscription(ctx, s.ID); err != nil {
			return nil, err
		}
		if !s.Status.Live() {
			return s, nil
		}
	}
	c, err := b.store.Customer(ctx, s.CustomerID)
	if err != nil {
		return nil, err
	}
	priceID, qty := s.PriceID, s.Quantity
	if s.PendingPriceID != "" {
		priceID = s.PendingPriceID
	}
	if s.PendingQuantity > 0 {
		qty = s.PendingQuantity
	}
	price, err := b.store.Price(ctx, priceID)
	if err != nil {
		return nil, err
	}
	plan, err := b.store.Plan(ctx, price.PlanID)
	if err != nil {
		return nil, err
	}
	from := s.CurrentPeriodEnd
	to := advance(from, price)
	// claim the renewal, so concurrent runs don't invoice it twice; a claim
	// left by a run that died expires
	key, now := strconv.FormatInt(from.Unix(), 10), b.now()
	claimed := false
	if s, err = b.change(ctx, s.ID, "", func(s *Subscription) error {
		claimed = false
		if !s.CurrentPeriodEnd.Equal(from) {
			return nil // renewed already
		}
		if s.Meta["renewing"] == key {
			if at, err := time.Parse(time.RFC3339Nano, s.Meta["renewing_at"]); err == nil && now.Sub(at) < 10*time.Minute {
				return nil // another run is on it
			}
		}
		if s.Meta == nil {
			s.Meta = map[string]string{}
		}
		s.Meta["renewing"], s.Meta["renewing_at"] = key, now.Format(time.RFC3339Nano)
		claimed = true
		return nil
	}); err != nil || !claimed {
		return s, err
	}
	leaves := b.leavesOffer(ctx, s, price)
	var inv *invoice.Invoice
	if s.BilledTo == "" {
		if inv, err = b.periodInvoice(ctx, s, c, price, plan, qty, from, to, nil); err != nil {
			return nil, err
		}
	}
	won := false
	s, err = b.change(ctx, s.ID, "renewed", func(s *Subscription) error {
		won = false
		if !s.CurrentPeriodEnd.Equal(from) {
			return nil // another run renewed it
		}
		won = true
		delete(s.Meta, "renewing")
		delete(s.Meta, "renewing_at")
		s.PlanID, s.PriceID, s.Quantity, s.PendingPriceID, s.PendingQuantity = plan.ID, price.ID, qty, "", 0
		s.CurrentPeriodStart, s.CurrentPeriodEnd = from, to
		if leaves {
			s.Offer = nil
		}
		if s.Status == Trialing {
			s.Status = Active
		}
		if inv != nil {
			s.LatestInvoiceID = inv.ID
			if s.Collection == CollectInvoice {
				s.NextRetryAt = inv.DueAt
			}
		}
		return nil
	})
	if err != nil || !won {
		return s, err
	}
	if inv == nil {
		b.dispatch(EventPeriodStarted, Event{Subscription: s, PeriodStart: from, PeriodEnd: to})
		return s, nil
	}
	switch {
	case inv.Status == invoice.Paid:
		return b.invoicePaid(ctx, inv.ID)
	case s.Collection == CollectCard:
		return b.collect(ctx, s.ID, inv)
	}
	return s, nil
}

// retry charges the open invoice again (cards), or moves an unpaid
// invoice-collected subscription along the dunning schedule.
func (b *Billing) retry(ctx context.Context, s *Subscription) (*Subscription, error) {
	inv, err := b.invoices.Invoice(ictx(ctx), s.LatestInvoiceID)
	if err != nil {
		return nil, err
	}
	if inv.Status == invoice.Paid {
		return b.invoicePaid(ctx, inv.ID)
	}
	at := s.NextRetryAt
	claimed := false
	if _, err := b.change(ctx, s.ID, "retry", func(s *Subscription) error {
		claimed = s.NextRetryAt.Equal(at)
		if claimed {
			s.NextRetryAt = time.Time{} // ours; paymentFailed sets the next one
		}
		return nil
	}); err != nil || !claimed {
		return s, err
	}
	if s.Collection == CollectCard {
		return b.collect(ctx, s.ID, inv)
	}
	return b.paymentFailed(ctx, s.ID, "Invoice "+inv.Number+" is overdue")
}
