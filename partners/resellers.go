package partners

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strconv"
	"strings"
	"time"

	"github.com/golaravel/gofilament-saas/saas"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
)

// Resellers under PlatformBills (this phase):
//
//   - a reseller invites a customer, who accepts in its billing page (consent,
//     as in Microsoft CSP), or creates a new customer itself;
//   - it orders, changes and cancels the customer's subscriptions at list
//     price, and the platform bills the customer;
//   - every paid invoice earns it a margin: the list price less its partner
//     cost, i.e. its tier's discount, held for the refund window and posted
//     to the ledger like an agent's commission.

// resellerOf checks a partner is a reseller that may take customers.
func (m *Manager) resellerOf(ctx context.Context, partnerID string) (*Partner, error) {
	p, err := m.Partner(ctx, partnerID)
	if err != nil {
		return nil, err
	}
	if p.Kind != Reseller {
		return nil, fmt.Errorf("%w: only resellers manage customers", ErrInvalid)
	}
	if ok, why := m.CanEarn(ctx, p); !ok {
		return nil, fmt.Errorf("%w: %s", ErrStatus, why)
	}
	return p, nil
}

// SetBillingMode sets how a reseller's customers are billed.
func (m *Manager) SetBillingMode(ctx context.Context, partnerID string, mode BillingMode, by string) (*Partner, error) {
	if !validMode(mode) {
		return nil, fmt.Errorf("%w: billing mode %q", ErrInvalid, mode)
	}
	p, err := m.changeTerms(ctx, partnerID, by, func(p *Partner) error {
		if p.Kind == Agent {
			return fmt.Errorf("%w: agents don't bill", ErrInvalid)
		}
		if mode == PartnerPrice && p.Kind != Reseller {
			return fmt.Errorf("%w: only resellers can set their prices", ErrInvalid)
		}
		if p.BillingMode != mode {
			p.BillingMode = mode
			p.log(m.now(), by, "Billing mode: "+string(mode))
		}
		return nil
	})
	if err == nil {
		err = m.ensureWholesale(ctx, p)
	}
	return p, err
}

// ---- invitations and consent -----------------------------------------------------------

// CustomerInviteRequest is a reseller inviting a customer.
type CustomerInviteRequest struct {
	Email string
	Name  string
	// TenantID, when the reseller knows the customer's tenant.
	TenantID string
	Message  string
}

// InviteCustomer asks a customer to make the reseller its partner. It fires
// EventCustomerInvited with a link to the customer's billing page
// (Options.CustomerURL) for the app to email. A customer that already has a
// reseller can't be invited (moving between partners is a later phase).
func (m *Manager) InviteCustomer(ctx context.Context, partnerID string, req CustomerInviteRequest) (*CustomerInvite, error) {
	p, err := m.resellerOf(ctx, partnerID)
	if err != nil {
		return nil, err
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if _, err := mail.ParseAddress(email); err != nil {
		return nil, fmt.Errorf("%w: a valid email is required", ErrInvalid)
	}
	if email == p.Email || (req.TenantID != "" && req.TenantID == p.TenantID) {
		return nil, fmt.Errorf("%w: a reseller can't be its own customer", ErrSelfReferral)
	}
	if req.TenantID != "" {
		if a, err := m.AttributionFor(ctx, req.TenantID); err == nil {
			if a.PartnerID == p.ID {
				return nil, fmt.Errorf("%w: already your customer", ErrDuplicate)
			}
			if a.PartnerKind != Agent {
				return nil, fmt.Errorf("%w: the customer already has a partner", ErrDuplicate)
			}
		}
	}
	// one open invitation per reseller and customer
	open, _, err := find[CustomerInvite](ctx, m.store, kindCustInvite, Filter{K1: p.ID, K2: string(InvitePending), K4: email})
	if err != nil {
		return nil, err
	}
	now := m.now()
	for _, i := range open {
		if i.Open(now) {
			return nil, fmt.Errorf("%w: an invitation to %s is waiting", ErrDuplicate, email)
		}
	}
	inv := &CustomerInvite{ID: newID("cinv"), PartnerID: p.ID, TenantID: req.TenantID, Email: email, Name: strings.TrimSpace(req.Name),
		Message: strings.TrimSpace(req.Message), Status: InvitePending, ExpiresAt: now.Add(m.inviteTTL), CreatedAt: now}
	if err := m.create(ctx, inv); err != nil {
		return nil, err
	}
	link := ""
	if m.customerURL != nil {
		link = m.customerURL(inv)
	}
	m.dispatch(EventCustomerInvited, Event{Partner: p, CustomerInvite: inv, Link: link})
	return inv, nil
}

// CustomerInvite returns an invitation.
func (m *Manager) CustomerInvite(ctx context.Context, id string) (*CustomerInvite, error) {
	return get[CustomerInvite](ctx, m.store, kindCustInvite, id)
}

// CustomerInvites lists a reseller's invitations (every reseller's with
// ""), newest first.
func (m *Manager) CustomerInvites(ctx context.Context, partnerID string, page, perPage int) ([]*CustomerInvite, int, error) {
	return find[CustomerInvite](ctx, m.store, kindCustInvite, Filter{K1: partnerID, Page: page, PerPage: perPage})
}

// InvitesForCustomer lists the open invitations a customer can answer: for
// its tenant, or for any of its emails (the billing email, the user's).
func (m *Manager) InvitesForCustomer(ctx context.Context, tenantID string, emails ...string) ([]*CustomerInvite, error) {
	seen := map[string]bool{}
	var out []*CustomerInvite
	add := func(f Filter) error {
		f.K2 = string(InvitePending)
		list, _, err := find[CustomerInvite](ctx, m.store, kindCustInvite, f)
		if err != nil {
			return err
		}
		now := m.now()
		for _, i := range list {
			if !seen[i.ID] && i.Open(now) && (i.TenantID == "" || i.TenantID == tenantID) {
				seen[i.ID] = true
				out = append(out, i)
			}
		}
		return nil
	}
	if tenantID != "" {
		if err := add(Filter{K3: tenantID}); err != nil {
			return nil, err
		}
	}
	if m.billing != nil && tenantID != "" {
		if c, err := m.billing.CustomerByTenant(ctx, tenantID); err == nil && c.Email != "" {
			emails = append(emails, c.Email)
		}
	}
	for _, e := range emails {
		if e = strings.ToLower(strings.TrimSpace(e)); e != "" {
			if err := add(Filter{K4: e}); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// AcceptCustomerInvite records the customer's consent: the reseller becomes
// its partner of record (replacing an agent; refused when another reseller
// has it). Other open invitations to the customer are left to expire.
func (m *Manager) AcceptCustomerInvite(ctx context.Context, inviteID, tenantID, by string) (*Attribution, error) {
	if tenantID == "" {
		return nil, fmt.Errorf("%w: the accepting tenant is required", ErrInvalid)
	}
	inv, err := m.CustomerInvite(ctx, inviteID)
	if err != nil {
		return nil, err
	}
	if !inv.Open(m.now()) || (inv.TenantID != "" && inv.TenantID != tenantID) {
		return nil, fmt.Errorf("%w: the invitation is no longer open", ErrStatus)
	}
	p, err := m.resellerOf(ctx, inv.PartnerID)
	if err != nil {
		return nil, err
	}
	a, _, err := m.attribute(ctx, p, nil, AttributeRequest{TenantID: tenantID, Source: SourceInvitation, CustomerEmail: inv.Email})
	if err != nil {
		return nil, err
	}
	inv, err = change[CustomerInvite](ctx, m, kindCustInvite, inv.ID, func(i *CustomerInvite) error {
		if i.Status != InvitePending {
			return fmt.Errorf("%w: the invitation was %s", ErrStatus, i.Status)
		}
		i.Status, i.RespondedAt, i.RespondedBy, i.AcceptedTenant, i.AttributionID = InviteAccepted, m.now(), by, tenantID, a.ID
		return nil
	})
	if err != nil {
		return nil, err
	}
	// a partner-billed reseller pays for the subscription from its next renewal
	if p.Mode() == PartnerBills {
		if s, err := m.billing.LiveSubscription(ctx, tenantID); err == nil && s.BilledTo == "" && s.Collection != saas.CollectGateway {
			if _, err := m.billing.SetBilledTo(ctx, s.ID, p.ID); err != nil {
				return nil, err
			}
		}
	}
	m.dispatch(EventCustomerAccepted, Event{Partner: p, CustomerInvite: inv, Attribution: a})
	return a, nil
}

// DeclineCustomerInvite records the customer saying no.
func (m *Manager) DeclineCustomerInvite(ctx context.Context, inviteID, tenantID, by string) (*CustomerInvite, error) {
	inv, err := change[CustomerInvite](ctx, m, kindCustInvite, inviteID, func(i *CustomerInvite) error {
		if !i.Open(m.now()) || (i.TenantID != "" && i.TenantID != tenantID) {
			return fmt.Errorf("%w: the invitation is no longer open", ErrStatus)
		}
		i.Status, i.RespondedAt, i.RespondedBy = InviteDeclined, m.now(), by
		return nil
	})
	if err != nil {
		return nil, err
	}
	p, _ := m.Partner(ctx, inv.PartnerID)
	m.dispatch(EventCustomerDeclined, Event{Partner: p, CustomerInvite: inv})
	return inv, nil
}

// CancelCustomerInvite withdraws a reseller's open invitation.
func (m *Manager) CancelCustomerInvite(ctx context.Context, partnerID, inviteID string) (*CustomerInvite, error) {
	return change[CustomerInvite](ctx, m, kindCustInvite, inviteID, func(i *CustomerInvite) error {
		if i.PartnerID != partnerID {
			return ErrNotFound
		}
		if i.Status != InvitePending {
			return fmt.Errorf("%w: the invitation was %s", ErrStatus, i.Status)
		}
		i.Status, i.RespondedAt = InviteCanceled, m.now()
		return nil
	})
}

// ---- customers the reseller creates -------------------------------------------------------

// NewCustomer is a customer a reseller creates.
type NewCustomer struct {
	Name     string
	Email    string
	Country  string
	Address  string
	TaxID    string
	Currency string
}

// CreateCustomer makes a new customer for a reseller: Options.
// ProvisionCustomer creates its tenant (and first user), the billing
// customer is set up, and the reseller is its partner of record, with
// Options.NewCustomerAccess to its panel.
func (m *Manager) CreateCustomer(ctx context.Context, partnerID string, req NewCustomer) (*saas.Customer, *Attribution, error) {
	p, err := m.resellerOf(ctx, partnerID)
	if err != nil {
		return nil, nil, err
	}
	if m.provisionCustomer == nil {
		return nil, nil, fmt.Errorf("%w: the app doesn't let resellers create customers (Options.ProvisionCustomer)", ErrDisabled)
	}
	req.Name, req.Email = strings.TrimSpace(req.Name), strings.ToLower(strings.TrimSpace(req.Email))
	if req.Name == "" {
		return nil, nil, fmt.Errorf("%w: the customer needs a name", ErrInvalid)
	}
	if _, err := mail.ParseAddress(req.Email); err != nil {
		return nil, nil, fmt.Errorf("%w: a valid email is required", ErrInvalid)
	}
	if req.Email == p.Email {
		return nil, nil, fmt.Errorf("%w: a reseller can't be its own customer", ErrSelfReferral)
	}
	tenantID, err := m.provisionCustomer(ctx, p, req)
	if err != nil {
		return nil, nil, err
	}
	if tenantID == "" {
		return nil, nil, fmt.Errorf("%w: ProvisionCustomer returned no tenant", ErrInvalid)
	}
	c, err := m.billing.EnsureCustomer(ctx, saas.Customer{TenantID: tenantID, Name: req.Name, Email: req.Email,
		Country: strings.ToUpper(req.Country), Address: req.Address, TaxID: req.TaxID, Currency: strings.ToUpper(req.Currency)})
	if err != nil {
		return nil, nil, err
	}
	a, _, err := m.attribute(ctx, p, nil, AttributeRequest{TenantID: tenantID, Source: SourceCreated, CustomerEmail: req.Email,
		CustomerLabel: req.Name})
	if err != nil {
		return nil, nil, err
	}
	if m.newAccess != nil {
		// the customer exists: without this the reseller asks for access
		if _, err := m.grantNewCustomer(ctx, p, tenantID); err != nil {
			m.log.Error("partners: access to a new customer", "tenant", tenantID, "error", err)
		}
	}
	return c, a, nil
}

// ---- the reseller's customers and orders --------------------------------------------------

// ResellerCustomer is a reseller's customer with its live subscription.
type ResellerCustomer struct {
	Attribution  *Attribution
	Customer     *saas.Customer
	Subscription *saas.Subscription
}

// ResellerCustomers lists a reseller's current customers. Unlike agents,
// resellers manage them, so they see the billing details.
func (m *Manager) ResellerCustomers(ctx context.Context, partnerID string, page, perPage int) ([]ResellerCustomer, int, error) {
	attrs, n, err := m.Attributions(ctx, AttributionQuery{PartnerID: partnerID, Live: true, Page: page, PerPage: perPage})
	if err != nil {
		return nil, 0, err
	}
	out := make([]ResellerCustomer, 0, len(attrs))
	for _, a := range attrs {
		rc := ResellerCustomer{Attribution: a}
		if m.billing != nil {
			rc.Customer, _ = m.billing.CustomerByTenant(ctx, a.TenantID)
			rc.Subscription, _ = m.billing.LiveSubscription(ctx, a.TenantID)
		}
		out = append(out, rc)
	}
	return out, n, nil
}

// customerOf checks the tenant is the reseller's current customer and
// returns its billing customer (created on first order when missing).
func (m *Manager) customerOf(ctx context.Context, p *Partner, tenantID string) (*saas.Customer, error) {
	a, err := m.AttributionFor(ctx, tenantID)
	if err != nil || a.PartnerID != p.ID {
		return nil, fmt.Errorf("%w: not your customer", ErrNotFound)
	}
	c, err := m.billing.CustomerByTenant(ctx, tenantID)
	if errors.Is(err, saas.ErrNotFound) {
		return nil, fmt.Errorf("%w: the customer has no billing details yet", ErrInvalid)
	}
	return c, err
}

// OrderRequest is a reseller ordering a subscription for a customer.
type OrderRequest struct {
	PriceID   string
	Quantity  int
	TrialDays *int
	// Amount and SetupFee are this customer's own prices for PriceID, for a
	// partner-price reseller (nil: its default); saved before subscribing.
	Amount   *int64
	SetupFee *int64
	By       string
}

// Order subscribes a reseller's customer to a price, billed by the
// platform at list price.
func (m *Manager) Order(ctx context.Context, partnerID, tenantID string, req OrderRequest) (*saas.Subscription, error) {
	p, err := m.resellerOf(ctx, partnerID)
	if err != nil {
		return nil, err
	}
	c, err := m.customerOf(ctx, p, tenantID)
	if err != nil {
		return nil, err
	}
	if req.Amount != nil || req.SetupFee != nil {
		if _, err := m.SetCustomerPrice(ctx, p.ID, tenantID, CustomerPriceRequest{PriceID: req.PriceID,
			Amount: req.Amount, SetupFee: req.SetupFee, By: req.By}); err != nil {
			return nil, err
		}
	}
	sreq := saas.SubscribeRequest{PriceID: req.PriceID, Quantity: req.Quantity, TrialDays: req.TrialDays,
		Meta: map[string]string{"partner": p.ID, "ordered_by": req.By}}
	if p.Mode() == PartnerBills {
		price, err := m.billing.Price(ctx, req.PriceID)
		if err != nil {
			return nil, err
		}
		if err := m.checkCredit(ctx, p, price, max(req.Quantity, 1)); err != nil {
			return nil, err
		}
		sreq.BilledTo = p.ID
	}
	s, err := m.billing.Subscribe(ctx, c.ID, sreq)
	if err != nil {
		return nil, err
	}
	m.dispatch(EventOrder, Event{Partner: p, Subscription: s, Reason: "subscribed"})
	return s, nil
}

// subscriptionOf checks a subscription belongs to the reseller's customer.
func (m *Manager) subscriptionOf(ctx context.Context, partnerID, subID string) (*Partner, *saas.Subscription, error) {
	p, err := m.resellerOf(ctx, partnerID)
	if err != nil {
		return nil, nil, err
	}
	s, err := m.billing.Subscription(ctx, subID)
	if err != nil {
		return nil, nil, err
	}
	if _, err := m.customerOf(ctx, p, s.TenantID); err != nil {
		return nil, nil, err
	}
	return p, s, nil
}

// ChangeOrder changes a customer's plan or seats.
func (m *Manager) ChangeOrder(ctx context.Context, partnerID, subID string, req saas.ChangeRequest) (*saas.Subscription, error) {
	p, cur, err := m.subscriptionOf(ctx, partnerID, subID)
	if err != nil {
		return nil, err
	}
	if cur.BilledTo != "" {
		price, err := m.billing.Price(ctx, payPick(req.PriceID, cur.PriceID))
		if err != nil {
			return nil, err
		}
		qty := req.Quantity
		if qty <= 0 {
			qty = cur.Quantity
		}
		if err := m.checkCredit(ctx, p, price, qty); err != nil {
			return nil, err
		}
	}
	s, err := m.billing.ChangePlan(ctx, subID, req)
	if err != nil {
		return nil, err
	}
	m.dispatch(EventOrder, Event{Partner: p, Subscription: s, Reason: "changed"})
	return s, nil
}

// CancelOrder cancels a customer's subscription, now or at period end.
func (m *Manager) CancelOrder(ctx context.Context, partnerID, subID string, atPeriodEnd bool, reason string) (*saas.Subscription, error) {
	p, _, err := m.subscriptionOf(ctx, partnerID, subID)
	if err != nil {
		return nil, err
	}
	s, err := m.billing.Cancel(ctx, subID, atPeriodEnd, payPick(reason, "canceled by partner "+p.Name))
	if err != nil {
		return nil, err
	}
	m.dispatch(EventOrder, Event{Partner: p, Subscription: s, Reason: "canceled"})
	return s, nil
}

// ResumeOrder undoes a cancel at period end.
func (m *Manager) ResumeOrder(ctx context.Context, partnerID, subID string) (*saas.Subscription, error) {
	p, _, err := m.subscriptionOf(ctx, partnerID, subID)
	if err != nil {
		return nil, err
	}
	s, err := m.billing.Resume(ctx, subID)
	if err != nil {
		return nil, err
	}
	m.dispatch(EventOrder, Event{Partner: p, Subscription: s, Reason: "resumed"})
	return s, nil
}

// ---- margin -----------------------------------------------------------------------------

// marginOn earns a platform-bills reseller its margin on a paid invoice:
// the tier discount (at the invoice's issue date) of the paid amount
// before tax.
func (m *Manager) marginOn(ctx context.Context, p *Partner, a *Attribution, cust *saas.Customer, inv *invoice.Invoice,
	issued time.Time, planID string) (*Commission, error) {
	if p.Mode() != PlatformBills {
		return nil, nil
	}
	rates, _ := m.ratesFor(ctx, p, nil, planID, issued)
	set, err := m.Settings(ctx)
	if err != nil {
		return nil, err
	}
	hold := set.ResellerHoldDays
	if hold <= 0 {
		hold = 30
	}
	setupBase, base := paidBases(inv)
	c := &Commission{ID: newID("mrg"), Kind: KindMargin, PartnerID: p.ID, TenantID: cust.TenantID, AttributionID: a.ID,
		TierID: rates.TierID, InvoiceID: inv.ID, InvoiceNumber: inv.Number, PlanID: planID, Currency: inv.Currency, Base: base,
		Rate: rates.Monthly, Amount: share(base, int64(rates.Monthly), 10000), SetupBase: setupBase, SetupRate: rates.Setup,
		SetupAmount: share(setupBase, int64(rates.Setup), 10000), Status: Pending, Flag: a.Flag, InvoiceDate: issued,
		CreatedAt: m.now()}
	c.Amount += c.SetupAmount
	if c.Amount <= 0 {
		return nil, nil
	}
	c.HoldUntil = c.CreatedAt.AddDate(0, 0, hold)
	c.Test = m.testInvoice(ctx, inv)
	return c, nil
}

// collectionOn is what a paid invoice of a partner-price customer owes its
// reseller: each priced line less its cost (the wholesale amount), and the
// whole setup fee, scaled to what was paid, less the collection fee
// (Settings.CollectionFeeRate and CollectionFeeFixed). Add-ons and other
// unpriced lines are the platform's.
func (m *Manager) collectionOn(ctx context.Context, p *Partner, a *Attribution, cust *saas.Customer, inv *invoice.Invoice,
	issued time.Time, planID string) (*Commission, error) {
	set, err := m.Settings(ctx)
	if err != nil {
		return nil, err
	}
	var base, cost, setup int64
	for _, l := range inv.Lines {
		switch {
		case l.Meta["fee"] == saas.FeeSetup:
			setup += l.Net
		case l.Meta[saas.LineCost] != "":
			v, err := strconv.ParseInt(l.Meta[saas.LineCost], 10, 64)
			if err != nil {
				continue
			}
			base += l.Net
			cost += v
		}
	}
	paid := min(inv.AmountPaid, inv.Total)
	base, cost, setup = share(base, paid, inv.Total), share(cost, paid, inv.Total), share(max(setup, 0), paid, inv.Total)
	fee := share(paid, int64(set.CollectionFeeRate), 10000) + set.CollectionFeeFixed[inv.Currency]
	monthly := max(base-cost, 0)
	takeM := min(fee, monthly)
	takeS := min(fee-takeM, setup)
	hold := set.ResellerHoldDays
	if hold <= 0 {
		hold = 30
	}
	c := &Commission{ID: newID("col"), Kind: KindCollection, PartnerID: p.ID, TenantID: cust.TenantID, AttributionID: a.ID,
		TierID: p.tierAt(issued), InvoiceID: inv.ID, InvoiceNumber: inv.Number, PlanID: planID, Currency: inv.Currency,
		Base: base, Cost: cost, Fee: takeM + takeS, SetupBase: setup, SetupAmount: setup - takeS,
		Amount: monthly - takeM + setup - takeS, Status: Pending, Flag: a.Flag, InvoiceDate: issued, CreatedAt: m.now()}
	if c.Amount <= 0 {
		return nil, nil
	}
	c.HoldUntil = c.CreatedAt.AddDate(0, 0, hold)
	c.Test = m.testInvoice(ctx, inv)
	return c, nil
}

// supplyOn earns a distributor its share of an invoice its partner-price
// reseller's customer paid: the lines' wholesale amount (what the reseller
// pays it) less its own cost (LineUpstream), on the paid share, held like
// the reseller's collection. Fees and credits are the reseller's.
func (m *Manager) supplyOn(ctx context.Context, p *Partner, a *Attribution, cust *saas.Customer, inv *invoice.Invoice,
	issued time.Time, planID string) error {
	d, err := m.Partner(ctx, p.ParentID)
	if err != nil || d.Status == Terminated {
		return nil
	}
	set, err := m.Settings(ctx)
	if err != nil {
		return err
	}
	var cost, upstream int64
	for _, l := range inv.Lines {
		c, err1 := strconv.ParseInt(l.Meta[saas.LineCost], 10, 64)
		u, err2 := strconv.ParseInt(l.Meta[saas.LineUpstream], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		cost += c
		upstream += u
	}
	paid := min(inv.AmountPaid, inv.Total)
	cost, upstream = share(cost, paid, inv.Total), share(upstream, paid, inv.Total)
	amount := cost - upstream
	if amount <= 0 {
		return nil
	}
	hold := set.ResellerHoldDays
	if hold <= 0 {
		hold = 30
	}
	c := &Commission{ID: newID("sup"), Kind: KindSupply, PartnerID: d.ID, TenantID: cust.TenantID, AttributionID: a.ID,
		TierID: d.tierAt(issued), InvoiceID: inv.ID, InvoiceNumber: inv.Number, PlanID: planID, Currency: inv.Currency,
		Base: cost, Cost: upstream, Amount: amount, Status: Pending, Flag: a.Flag, InvoiceDate: issued, CreatedAt: m.now()}
	c.HoldUntil = c.CreatedAt.AddDate(0, 0, hold)
	c.Test = m.testInvoice(ctx, inv)
	_, err = m.earn(ctx, d, c)
	return err
}
