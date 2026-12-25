package partners

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	gcontext "github.com/hmmdlthf/golaravel/pkg/context"
	"log/slog"
	"net/mail"
	"slices"
	"strings"
	"time"

	"github.com/golaravel/gofilament-saas/saas"
	"github.com/hmmdlthf/golaravel/pkg/events"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
	"github.com/hmmdlthf/golaravel/pkg/ledger"
	"github.com/hmmdlthf/golaravel/pkg/payment"
)

// Config is what the app supports. Kinds left off are not mounted at all.
type Config struct {
	Distributors bool
	Resellers    bool
	Agents       bool
}

// Options configure a Manager.
type Options struct {
	Store  Store
	Config Config
	// Billing is the SaaS billing whose paid invoices earn commissions.
	Billing *saas.Billing
	// Ledger records commissions, clawbacks and payouts (platform scope).
	Ledger *ledger.Ledger
	// Payments checks payout accounts for the onboarding step; default
	// Billing.Payments().
	Payments *payment.Manager
	// Events receives partner events and is where the manager listens for
	// invoice and payment events: pass the dispatcher billing uses; default
	// the global one.
	Events *events.Dispatcher
	// BaseURL is the app's public URL (referral and invitation links);
	// Prefix is where Routes mounts the application form (default
	// "/partners").
	BaseURL string
	Prefix  string
	// LandingURL is where /r/{code} sends visitors; default BaseURL.
	LandingURL string
	// CookieName is the attribution cookie; default "partner_ref".
	CookieName string
	// ProvisionTenant creates the partner org's tenant (and its first
	// user) when an application is approved, returning the tenant id.
	ProvisionTenant func(ctx context.Context, p *Partner) (string, error)
	// ProvisionCustomer creates the tenant (and first user) of a customer a
	// reseller creates, returning the tenant id. Without it resellers can
	// only invite existing customers.
	ProvisionCustomer func(ctx context.Context, p *Partner, c NewCustomer) (string, error)
	// CustomerURL is the link in a reseller's invitation to a customer:
	// the customer's billing page where it accepts.
	CustomerURL func(i *CustomerInvite) string
	// Archive stores a copy of an accepted agreement (a PDF in golaravel
	// storage, say) and returns its path.
	Archive func(ctx context.Context, a *Acceptance) (string, error)
	// CustomerTax decides the tax of a partner-billed reseller's invoice to
	// a customer (VAT by the customer's country, reverse charge ...); nil
	// uses the reseller's own Partner.Tax.
	CustomerTax func(ctx context.Context, p *Partner, c *saas.Customer) *invoice.Tax
	// StatementTax is the tax on the platform's statements to a partner;
	// nil adds none. A distributor's statements to its resellers use the
	// distributor's Partner.Tax.
	StatementTax func(ctx context.Context, buyer *Partner) *invoice.Tax
	// AccessRoles are the customer panel's roles partners may ask for in a
	// delegated access request (role name → label); empty allows any.
	AccessRoles map[string]string
	// NewCustomerAccess is the access a reseller has, from the start, to the
	// panel of a customer it creates, to set it up: nobody is there yet to
	// approve a request. The customer sees it on "Your partner" and can end
	// it at any time. nil: resellers ask for access there as everywhere.
	NewCustomerAccess *NewCustomerAccess
	// CardGatewayID is the gateway partners save cards with; default
	// billing's gateway.
	CardGatewayID string
	// BrandDisk is the golaravel storage disk uploaded brand images are on
	// (default "public"); their URLs come from it.
	BrandDisk string
	// Domains serves partners' verified custom domains on the app's hosting
	// (GopleskDomains, or your own); nil leaves routing to you.
	Domains DomainProvisioner
	// DomainTarget is what partners point their domain at (a CNAME), shown
	// on their Brand screen; default the host of BaseURL.
	DomainTarget string
	// LookupTXT reads a domain's TXT records for VerifyDomain; default the
	// system resolver.
	LookupTXT func(ctx context.Context, name string) ([]string, error)
	// LinkKey signs the pay links of resellers' invoices to their
	// customers (CustomerPayLink).
	LinkKey []byte
	// InviteDays is how long invitations last (default 14).
	InviteDays int
	// RenderApply renders the application page (an HTML document) in the
	// app's own look; nil (or an empty result) uses the built-in page. The form posts back to
	// the same address with the fields ApplyPage.V names.
	RenderApply func(c *gcontext.Context, page *ApplyPage) (string, error)
	Now         func() time.Time
	Logger      *slog.Logger
}

// Manager runs the partner programs.
type Manager struct {
	store             Store
	cfg               Config
	billing           *saas.Billing
	ledger            *ledger.Ledger
	payments          *payment.Manager
	listen            func(name string, l events.Listener)
	dispatch          func(name string, payload any)
	baseURL           string
	prefix            string
	landing           string
	cookie            string
	provision         func(ctx context.Context, p *Partner) (string, error)
	archive           func(ctx context.Context, a *Acceptance) (string, error)
	provisionCustomer func(ctx context.Context, p *Partner, c NewCustomer) (string, error)
	customerURL       func(i *CustomerInvite) string
	inviteTTL         time.Duration
	renderApplyFn     func(c *gcontext.Context, page *ApplyPage) (string, error)
	linkKey           []byte
	customerTax       func(ctx context.Context, p *Partner, c *saas.Customer) *invoice.Tax
	statementTax      func(ctx context.Context, buyer *Partner) *invoice.Tax
	cardGateway       string
	accessRoles       map[string]string
	newAccess         *NewCustomerAccess
	lookupTXT         func(ctx context.Context, name string) ([]string, error)
	brandDisk         string
	domains           DomainProvisioner
	domainTarget      string
	hosts             *hostCache
	now               func() time.Time
	log               *slog.Logger
}

// New returns a Manager and starts listening for paid and credited
// invoices and refunds (when Billing and Ledger are set).
func New(opts Options) (*Manager, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("%w: Store is required", ErrInvalid)
	}
	if (opts.Config.Agents || opts.Config.Resellers) && (opts.Billing == nil || opts.Ledger == nil) {
		return nil, fmt.Errorf("%w: agents and resellers need Billing and Ledger", ErrInvalid)
	}
	if a := opts.NewCustomerAccess; a != nil {
		if a.Role == "" || a.Days <= 0 {
			return nil, fmt.Errorf("%w: NewCustomerAccess needs a role and days", ErrInvalid)
		}
		if _, ok := opts.AccessRoles[a.Role]; len(opts.AccessRoles) > 0 && !ok {
			return nil, fmt.Errorf("%w: NewCustomerAccess role %q is not one of AccessRoles", ErrInvalid, a.Role)
		}
	}
	m := &Manager{store: opts.Store, cfg: opts.Config, billing: opts.Billing, ledger: opts.Ledger, payments: opts.Payments,
		baseURL: strings.TrimRight(opts.BaseURL, "/"), prefix: "/" + strings.Trim(payment.Pick(opts.Prefix, "/partners"), "/"),
		landing: opts.LandingURL, cookie: payment.Pick(opts.CookieName, "partner_ref"), provision: opts.ProvisionTenant,
		archive: opts.Archive, provisionCustomer: opts.ProvisionCustomer, customerURL: opts.CustomerURL, linkKey: opts.LinkKey, customerTax: opts.CustomerTax, statementTax: opts.StatementTax,
		cardGateway: opts.CardGatewayID, accessRoles: opts.AccessRoles, newAccess: opts.NewCustomerAccess, lookupTXT: opts.LookupTXT, hosts: &hostCache{},
		brandDisk: payment.Pick(opts.BrandDisk, "public"), domains: opts.Domains, domainTarget: opts.DomainTarget, renderApplyFn: opts.RenderApply, inviteTTL: time.Duration(max(opts.InviteDays, 0)) * 24 * time.Hour, now: opts.Now, log: opts.Logger}
	if m.inviteTTL == 0 {
		m.inviteTTL = 14 * 24 * time.Hour
	}
	if m.payments == nil && m.billing != nil {
		m.payments = m.billing.Payments()
	}
	if m.landing == "" {
		m.landing = payment.Pick(m.baseURL, "/")
	}
	if m.now == nil {
		m.now = time.Now
	}
	if m.log == nil {
		m.log = slog.Default()
	}
	if d := opts.Events; d != nil {
		m.listen, m.dispatch = d.Listen, func(n string, p any) { _ = d.Dispatch(n, p) }
	} else {
		m.listen, m.dispatch = events.Listen, func(n string, p any) { _ = events.Dispatch(n, p) }
	}
	if m.billing != nil && m.ledger != nil {
		m.subscribeEvents()
		// a transfer due at a renewal happens before it, so the new period is
		// billed to the right partner (or to the customer)
		m.billing.BeforeRenewal(func(ctx context.Context, s *saas.Subscription) {
			list, _, err := find[Transfer](ctx, m.store, kindTransfer, Filter{K1: s.TenantID, K2: string(TransferScheduled)})
			if err != nil {
				return
			}
			for _, t := range list {
				if !t.EffectiveAt.After(s.CurrentPeriodEnd) {
					if _, err := m.completeTransfer(ctx, t.ID); err != nil {
						m.log.Error("partners: transfer at renewal", "transfer", t.ID, "error", err)
					}
				}
			}
		})
		// partner-price resellers' customers pay the reseller's prices
		m.billing.UsePricer(m.pricer)
	}
	return m, nil
}

// Enabled reports whether the app supports a partner kind (Config).
func (m *Manager) Enabled(k Kind) bool {
	switch k {
	case Distributor:
		return m.cfg.Distributors
	case Reseller:
		return m.cfg.Resellers
	case Agent:
		return m.cfg.Agents
	}
	return false
}

// EnabledKinds lists the kinds the app supports.
func (m *Manager) EnabledKinds() []Kind {
	var out []Kind
	for _, k := range Kinds {
		if m.Enabled(k) {
			out = append(out, k)
		}
	}
	return out
}

// Now is the manager's clock.
func (m *Manager) Now() time.Time { return m.now() }

// Billing returns the billing the manager earns commissions on.
func (m *Manager) Billing() *saas.Billing { return m.billing }

// Ledger returns the ledger.
func (m *Manager) Ledger() *ledger.Ledger { return m.ledger }

func newID(prefix string) string {
	buf := make([]byte, 12)
	_, _ = rand.Read(buf)
	return prefix + "_" + hex.EncodeToString(buf)
}

func (m *Manager) fire(p *Partner, from Status, reason string) {
	ev := Event{Partner: p, From: from, Reason: reason}
	m.dispatch(EventPartnerUpdated, ev)
	if from != p.Status {
		m.dispatch("partners.partner."+string(p.Status), ev)
	}
}

func (p *Partner) log(at time.Time, by, text string) {
	p.Log = append(p.Log, LogLine{At: at, By: by, Text: text})
}

// ---- settings ---------------------------------------------------------------------

var defaultFreeDomains = []string{"gmail.com", "googlemail.com", "yahoo.com", "outlook.com", "hotmail.com", "live.com",
	"icloud.com", "me.com", "aol.com", "proton.me", "protonmail.com", "gmx.com", "yandex.com", "mail.com"}

// Settings returns the run-time settings, with defaults filled in.
func (m *Manager) Settings(ctx context.Context) (*Settings, error) {
	s, err := get[Settings](ctx, m.store, kindSettings, "settings")
	if errors.Is(err, ErrNotFound) {
		s, err = &Settings{}, nil
	}
	if err != nil {
		return nil, err
	}
	if s.ReapplyDays <= 0 {
		s.ReapplyDays = 30
	}
	if s.DowngradeAfter <= 0 {
		s.DowngradeAfter = 2
	}
	if s.RateNoticeDays <= 0 {
		s.RateNoticeDays = 30
	}
	if s.PriceNoticeDays <= 0 {
		s.PriceNoticeDays = 14
	}
	if s.ResignDays <= 0 {
		s.ResignDays = 30
	}
	s.Reminders = s.Reminders.withDefaults()
	if s.TierReview == "" {
		s.TierReview = "month"
	}
	if len(s.FreeEmailDomains) == 0 {
		s.FreeEmailDomains = defaultFreeDomains
	}
	return s, nil
}

// UpdateSettings changes the settings.
func (m *Manager) UpdateSettings(ctx context.Context, fn func(s *Settings) error) (*Settings, error) {
	for range 8 {
		s, err := get[Settings](ctx, m.store, kindSettings, "settings")
		fresh := errors.Is(err, ErrNotFound)
		if fresh {
			s, err = &Settings{}, nil
		}
		if err != nil {
			return nil, err
		}
		if err := fn(s); err != nil {
			return nil, err
		}
		if s.TierReview != "" && s.TierReview != "month" && s.TierReview != "quarter" {
			return nil, fmt.Errorf("%w: tier review %q (month or quarter)", ErrInvalid, s.TierReview)
		}
		s.UpdatedAt = m.now()
		if fresh {
			err = m.create(ctx, s)
			if errors.Is(err, ErrDuplicate) {
				continue
			}
		} else {
			err = m.save(ctx, s)
			if errors.Is(err, ErrConflict) {
				continue
			}
		}
		if err != nil {
			return nil, err
		}
		return m.Settings(ctx)
	}
	return nil, ErrConflict
}

// JoinMode is how partners of a kind join.
func (s *Settings) JoinMode(k Kind) JoinMode {
	if j := s.Join[k]; j != "" {
		return j
	}
	return JoinInvite
}

// StepsFor is a kind's onboarding checklist.
func (s *Settings) StepsFor(k Kind) []Step {
	if steps := s.Steps[k]; len(steps) > 0 {
		return steps
	}
	return DefaultSteps(k)
}

func (s *Settings) freeDomain(d string) bool { return slices.Contains(s.FreeEmailDomains, d) }

func domainOf(email string) string {
	if i := strings.LastIndex(email, "@"); i >= 0 {
		return strings.ToLower(strings.TrimSpace(email[i+1:]))
	}
	return ""
}

// ---- applications ------------------------------------------------------------------

// Application is what an applicant submits.
type Application struct {
	Kind    Kind              `json:"kind"`
	Name    string            `json:"name"` // company
	Contact string            `json:"contact"`
	Email   string            `json:"email"`
	Phone   string            `json:"phone"`
	Country string            `json:"country"`
	Website string            `json:"website"`
	TaxID   string            `json:"tax_id"`
	Address string            `json:"address"`
	Fields  map[string]string `json:"fields"`
	// Invite is the invitation token, when applying by invitation.
	Invite string `json:"invite"`
}

// Apply records an application. Open sign-up must be allowed for the kind
// (Settings.Join), or the application must carry a valid invitation. A
// rejected applicant can apply again after Settings.ReapplyDays.
func (m *Manager) Apply(ctx context.Context, a Application) (*Partner, error) {
	if !m.Enabled(a.Kind) {
		return nil, fmt.Errorf("%w: %s partners", ErrDisabled, a.Kind)
	}
	set, err := m.Settings(ctx)
	if err != nil {
		return nil, err
	}
	if set.Paused[a.Kind] {
		return nil, fmt.Errorf("%w: the %s program isn't taking applications", ErrDisabled, a.Kind)
	}
	a.Name, a.Email = strings.TrimSpace(a.Name), strings.ToLower(strings.TrimSpace(a.Email))
	if a.Name == "" {
		return nil, fmt.Errorf("%w: the company name is required", ErrInvalid)
	}
	if _, err := mail.ParseAddress(a.Email); err != nil {
		return nil, fmt.Errorf("%w: a valid email is required", ErrInvalid)
	}
	for _, f := range set.Fields[a.Kind] {
		if f.Required && strings.TrimSpace(a.Fields[f.Name]) == "" {
			return nil, fmt.Errorf("%w: %s is required", ErrInvalid, payment.Pick(f.Label, f.Name))
		}
	}
	now := m.now()
	var inv *Invite
	if a.Invite != "" {
		inv, err = get[Invite](ctx, m.store, kindInvite, a.Invite)
		if err != nil || !inv.UsedAt.IsZero() || !inv.CanceledAt.IsZero() || now.After(inv.ExpiresAt) || inv.Kind != a.Kind {
			return nil, fmt.Errorf("%w: the invitation is not valid any more", ErrInvalid)
		}
		a.Email = inv.Email // the invitation's address
	} else if mode := set.JoinMode(a.Kind); mode == JoinInvite {
		return nil, fmt.Errorf("%w: %s partners join by invitation", ErrDisabled, a.Kind)
	}
	// one open application or partnership per email and kind
	prev, _, err := find[Partner](ctx, m.store, kindPartner, Filter{K1: string(a.Kind), K4: a.Email})
	if err != nil {
		return nil, err
	}
	for _, p := range prev {
		switch {
		case p.Status == Rejected && now.Before(p.ReapplyAfter):
			return nil, fmt.Errorf("%w: you can apply again after %s", ErrStatus, p.ReapplyAfter.Format("2 Jan 2006"))
		case p.Status != Rejected && p.Status != Terminated:
			return nil, fmt.Errorf("%w: an application with this email exists", ErrDuplicate)
		}
	}
	p := &Partner{ID: newID("ptn"), Kind: a.Kind, Status: Applied, Name: a.Name, Contact: strings.TrimSpace(a.Contact),
		Email: a.Email, Phone: strings.TrimSpace(a.Phone), Country: strings.ToUpper(strings.TrimSpace(a.Country)),
		Website: strings.TrimSpace(a.Website), TaxID: strings.TrimSpace(a.TaxID), Address: strings.TrimSpace(a.Address),
		Fields: a.Fields, AppliedAt: now, CreatedAt: now, UpdatedAt: now}
	if inv != nil {
		p.InviteID, p.ParentID = inv.ID, inv.ParentID
		if p.ParentID != "" {
			p.BillingMode = PartnerBills // a distributor's reseller buys from it
		}
	}
	p.log(now, a.Email, "Applied")
	if err := m.create(ctx, p); err != nil {
		return nil, err
	}
	if inv != nil {
		_, _ = change[Invite](ctx, m, kindInvite, inv.ID, func(i *Invite) error {
			i.UsedAt, i.PartnerID = now, p.ID
			return nil
		})
	}
	ev := Event{Partner: p, Reason: "applied", Invite: inv}
	m.dispatch(EventPartnerUpdated, ev)
	m.dispatch("partners.partner."+string(Applied), ev)
	return p, nil
}

// Invite creates an invitation to apply, with no offer (the defaults),
// and fires EventInvited with its link, for the app to email.
func (m *Manager) Invite(ctx context.Context, kind Kind, email, name, by string) (*Invite, string, error) {
	return m.InviteWith(ctx, InviteRequest{Kind: kind, Email: email, Name: name, By: by})
}

// InviteLink is the application form link of an invitation.
func (m *Manager) InviteLink(i *Invite) string {
	return m.baseURL + m.prefix + "/apply/" + string(i.Kind) + "?invite=" + i.ID
}

// InviteByID returns an invitation.
func (m *Manager) InviteByID(ctx context.Context, id string) (*Invite, error) {
	return get[Invite](ctx, m.store, kindInvite, id)
}

// Invites lists invitations, newest first.
func (m *Manager) Invites(ctx context.Context, f Filter) ([]*Invite, int, error) {
	return find[Invite](ctx, m.store, kindInvite, f)
}

// ---- partners and the lifecycle ----------------------------------------------------

// Partner returns a partner.
func (m *Manager) Partner(ctx context.Context, id string) (*Partner, error) {
	return get[Partner](ctx, m.store, kindPartner, id)
}

// PartnerByTenant returns the partner whose org is the tenant.
func (m *Manager) PartnerByTenant(ctx context.Context, tenantID string) (*Partner, error) {
	if tenantID == "" {
		return nil, ErrNotFound
	}
	list, _, err := find[Partner](ctx, m.store, kindPartner, Filter{K3: tenantID, PerPage: 1})
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, ErrNotFound
	}
	return list[0], nil
}

// PartnerQuery filters Partners.
type PartnerQuery struct {
	Kind     Kind
	Status   Status
	Statuses []Status
	Search   string
	// Oldest lists the oldest first (waiting applications).
	Oldest  bool
	Page    int
	PerPage int
}

// Partners lists partners, newest first, and the total.
func (m *Manager) Partners(ctx context.Context, q PartnerQuery) ([]*Partner, int, error) {
	f := Filter{K1: string(q.Kind), K2: string(q.Status), Search: q.Search, Oldest: q.Oldest, Page: q.Page, PerPage: q.PerPage}
	for _, s := range q.Statuses {
		f.K2In = append(f.K2In, string(s))
	}
	return find[Partner](ctx, m.store, kindPartner, f)
}

// UpdatePartner changes a partner's profile (not its status or tier: use
// the lifecycle methods). It rechecks onboarding.
func (m *Manager) UpdatePartner(ctx context.Context, id, by string, fn func(p *Partner) error) (*Partner, error) {
	var from Status
	p, err := change[Partner](ctx, m, kindPartner, id, func(p *Partner) error {
		from = p.Status
		status, tier, pin := p.Status, p.TierID, p.Pin
		if err := fn(p); err != nil {
			return err
		}
		p.Status, p.TierID, p.Pin = status, tier, pin
		p.Email = strings.ToLower(strings.TrimSpace(p.Email))
		p.Country = strings.ToUpper(strings.TrimSpace(p.Country))
		p.UpdatedAt = m.now()
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrDuplicate) {
			return nil, fmt.Errorf("%w: another partner has this tenant", ErrInvalid)
		}
		return nil, err
	}
	m.fire(p, from, "profile updated")
	return m.Refresh(ctx, p.ID)
}

// transition moves a partner between statuses.
func (m *Manager) transition(ctx context.Context, id, by, reason string, allowed []Status, to Status,
	fn func(p *Partner) error) (*Partner, error) {
	var from Status
	p, err := change[Partner](ctx, m, kindPartner, id, func(p *Partner) error {
		if !slices.Contains(allowed, p.Status) {
			return fmt.Errorf("%w: the partner is %s", ErrStatus, p.Status)
		}
		from = p.Status
		if fn != nil {
			if err := fn(p); err != nil {
				return err
			}
		}
		p.Status, p.StatusReason, p.UpdatedAt = to, reason, m.now()
		text := "Status: " + string(to)
		if reason != "" {
			text += " (" + reason + ")"
		}
		p.log(p.UpdatedAt, by, text)
		return nil
	})
	if err != nil {
		return nil, err
	}
	m.fire(p, from, reason)
	return p, nil
}

// StartReview moves an application to under review.
func (m *Manager) StartReview(ctx context.Context, id, by string) (*Partner, error) {
	return m.transition(ctx, id, by, "", []Status{Applied}, UnderReview, func(p *Partner) error {
		p.ReviewedBy = by
		return nil
	})
}

// ApproveRequest are the choices made when approving.
type ApproveRequest struct {
	// TierID is the starting tier; default the kind's lowest.
	TierID string
	// ProgramID is an agent's commission program; default the default
	// program.
	ProgramID string
	// BillingMode of a reseller; default PlatformBills.
	BillingMode BillingMode
	// TermsKind is "tier", "fixed" (Terms) or blank: as the invitation
	// offered (fixed when Terms is set).
	TermsKind string
	Terms     *Terms
	Note      string
	By        string
}

// Approve accepts an application: the partner starts onboarding on the
// chosen tier, the org's tenant is provisioned (Options.ProvisionTenant),
// and agents get a referral code. Blank choices take the invitation's
// offer; what differs from it is recorded in Partner.OfferChanges.
func (m *Manager) Approve(ctx context.Context, id string, req ApproveRequest) (*Partner, error) {
	p, err := m.Partner(ctx, id)
	if err != nil {
		return nil, err
	}
	var offer *Offer
	invited := false
	if p.InviteID != "" {
		if inv, err := m.InviteByID(ctx, p.InviteID); err == nil {
			offer, invited = inv.Offer, true
		}
	}
	o := Offer{}
	if offer != nil {
		o = *offer
	}
	req.TierID = payment.Pick(req.TierID, o.TierID)
	req.ProgramID = payment.Pick(req.ProgramID, o.ProgramID)
	if req.BillingMode == "" {
		req.BillingMode = o.BillingMode
	}
	terms := o.Terms
	switch req.TermsKind {
	case "tier":
		terms = nil
	case "fixed":
		if req.Terms == nil && o.Terms == nil {
			return nil, fmt.Errorf("%w: give the fixed rates", ErrInvalid)
		}
		if req.Terms != nil {
			terms = req.Terms
		}
	case "":
		if req.Terms != nil {
			terms = req.Terms
		}
	default:
		return nil, fmt.Errorf("%w: terms %q", ErrInvalid, req.TermsKind)
	}
	if terms != nil {
		if !validRate(terms.SetupRate) || !validRate(terms.MonthlyRate) {
			return nil, fmt.Errorf("%w: rates are between 0%% and 100%%", ErrInvalid)
		}
		t := *terms
		t.Since, t.By = m.now(), req.By
		terms = &t
	}
	var changes []string
	if invited {
		changes = m.offerChanges(ctx, p.Kind, offer, &Offer{TierID: req.TierID, Terms: terms, BillingMode: req.BillingMode,
			ProgramID: req.ProgramID})
	}
	tierID := req.TierID
	if tierID == "" {
		if t, err := m.lowestTier(ctx, p.Kind); err == nil {
			tierID = t.ID
		}
	} else if t, err := m.Tier(ctx, tierID); err != nil || t.Kind != p.Kind {
		return nil, fmt.Errorf("%w: tier %q is not a %s tier", ErrInvalid, tierID, p.Kind)
	}
	if req.ProgramID != "" {
		if _, err := m.Program(ctx, req.ProgramID); err != nil {
			return nil, fmt.Errorf("%w: program %q", ErrInvalid, req.ProgramID)
		}
	}
	p, err = m.transition(ctx, id, req.By, "", []Status{Applied, UnderReview}, Onboarding, func(p *Partner) error {
		now := m.now()
		p.ApprovedAt, p.ReviewedBy, p.ReviewNote, p.ProgramID = now, req.By, req.Note, req.ProgramID
		p.Terms, p.OfferChanges = terms, changes
		if p.Kind != Agent && req.BillingMode != "" {
			if !validMode(req.BillingMode) {
				return fmt.Errorf("%w: billing mode %q", ErrInvalid, req.BillingMode)
			}
			if req.BillingMode == PartnerPrice && p.Kind != Reseller {
				return fmt.Errorf("%w: only resellers can set their prices", ErrInvalid)
			}
			p.BillingMode = req.BillingMode
		}
		if tierID != "" {
			p.TierID = tierID
			p.TierHistory = append(p.TierHistory, TierChange{To: tierID, At: now, Reason: "approved"})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if p.TenantID == "" && m.provision != nil {
		tid, err := m.provision(ctx, p)
		if err != nil {
			m.log.Error("partners: provision tenant", "partner", p.ID, "error", err)
		} else if tid != "" {
			p, err = change[Partner](ctx, m, kindPartner, p.ID, func(p *Partner) error { p.TenantID = tid; return nil })
			if err != nil {
				return nil, err
			}
		}
	}
	if err := m.ensureWholesale(ctx, p); err != nil {
		m.log.Error("partners: wholesale price list", "partner", p.ID, "error", err)
	}
	if p.Kind == Agent {
		if codes, _ := m.Codes(ctx, p.ID); len(codes) == 0 {
			if _, err := m.CreateCode(ctx, p.ID, "", "Default"); err != nil {
				m.log.Error("partners: referral code", "partner", p.ID, "error", err)
			}
		}
	}
	return m.Refresh(ctx, p.ID)
}

// Reject turns an application down and tells the applicant why; it can
// apply again after Settings.ReapplyDays.
func (m *Manager) Reject(ctx context.Context, id, reason, by string) (*Partner, error) {
	return m.RejectWith(ctx, id, RejectRequest{Reason: reason, Share: true, By: by})
}

// RejectRequest is a rejection: the reason, and whether the applicant is
// told it.
type RejectRequest struct {
	Reason string
	Share  bool
	By     string
}

// RejectWith turns an application down.
func (m *Manager) RejectWith(ctx context.Context, id string, req RejectRequest) (*Partner, error) {
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		return nil, fmt.Errorf("%w: give a reason", ErrInvalid)
	}
	set, err := m.Settings(ctx)
	if err != nil {
		return nil, err
	}
	return m.transition(ctx, id, req.By, reason, []Status{Applied, UnderReview}, Rejected, func(p *Partner) error {
		p.RejectReason, p.RejectShared, p.ReviewedBy = reason, req.Share, req.By
		p.ReapplyAfter = m.now().AddDate(0, 0, set.ReapplyDays)
		return nil
	})
}

// Suspend stops a partner from new orders and referrals. Customers and
// money already owed are untouched.
func (m *Manager) Suspend(ctx context.Context, id, reason, by string) (*Partner, error) {
	return m.transition(ctx, id, by, reason, []Status{Onboarding, Active}, Suspended, nil)
}

// Reactivate lifts a suspension; the partner goes back to onboarding or
// active depending on its checklist.
func (m *Manager) Reactivate(ctx context.Context, id, by string) (*Partner, error) {
	if _, err := m.transition(ctx, id, by, "reactivated", []Status{Suspended}, Onboarding, nil); err != nil {
		return nil, err
	}
	return m.Refresh(ctx, id)
}

// Terminate ends a partnership: its attributions end, so it earns nothing
// on new invoices. Commissions already earned stay owed and can be paid
// out.
func (m *Manager) Terminate(ctx context.Context, id, reason, by string) (*Partner, error) {
	p, err := m.transition(ctx, id, by, reason, []Status{Onboarding, Active, Suspended}, Terminated, nil)
	if err != nil {
		return nil, err
	}
	attrs, _, err := find[Attribution](ctx, m.store, kindAttribution, Filter{K2: "live", K3: id})
	if err != nil {
		return nil, err
	}
	for _, a := range attrs {
		if _, err := m.EndAttribution(ctx, a.ID, "partner terminated: "+reason); err != nil {
			return nil, err
		}
	}
	if err := m.endAllAccess(ctx, id, "", "partner terminated"); err != nil {
		return nil, err
	}
	if p.Brand != nil && !p.Brand.DomainServedAt.IsZero() {
		m.unserveDomain(ctx, p, p.Brand.Domain)
	}
	return p, nil
}

// Duplicate is another partner that looks like the same organisation.
type Duplicate struct {
	Partner *Partner
	Reason  string
}

// Duplicates finds partners sharing an email domain (not a free mail
// domain), tax ID or payout account with p.
func (m *Manager) Duplicates(ctx context.Context, id string) ([]Duplicate, error) {
	p, err := m.Partner(ctx, id)
	if err != nil {
		return nil, err
	}
	set, err := m.Settings(ctx)
	if err != nil {
		return nil, err
	}
	all, _, err := find[Partner](ctx, m.store, kindPartner, Filter{})
	if err != nil {
		return nil, err
	}
	dom := domainOf(p.Email)
	norm := func(s string) string {
		return strings.ToUpper(strings.NewReplacer(" ", "", "-", "", ".", "").Replace(s))
	}
	var out []Duplicate
	for _, o := range all {
		if o.ID == p.ID {
			continue
		}
		var why []string
		if dom != "" && !set.freeDomain(dom) && domainOf(o.Email) == dom {
			why = append(why, "same email domain")
		}
		if p.TaxID != "" && norm(o.TaxID) == norm(p.TaxID) {
			why = append(why, "same tax ID")
		}
		if p.PayoutAccountID != "" && o.PayoutAccountID == p.PayoutAccountID {
			why = append(why, "same payout account")
		}
		if len(why) > 0 {
			out = append(out, Duplicate{Partner: o, Reason: strings.Join(why, ", ")})
		}
	}
	return out, nil
}

// ---- onboarding -------------------------------------------------------------------

// StepState is a checklist step and whether it is done.
type StepState struct {
	Step
	Done   bool      `json:"done"`
	DoneAt time.Time `json:"done_at,omitzero"`
	// Auto steps are checked by the manager; the rest are marked done.
	Auto bool `json:"auto"`
	// Hint says what is missing.
	Hint string `json:"hint,omitempty"`
}

// Checklist returns a partner's onboarding steps and their state.
func (m *Manager) Checklist(ctx context.Context, id string) ([]StepState, error) {
	p, err := m.Partner(ctx, id)
	if err != nil {
		return nil, err
	}
	set, err := m.Settings(ctx)
	if err != nil {
		return nil, err
	}
	return m.checklist(ctx, p, set)
}

func (m *Manager) checklist(ctx context.Context, p *Partner, set *Settings) ([]StepState, error) {
	var out []StepState
	steps := set.StepsFor(p.Kind)
	if p.Kind == Reseller && p.Mode() == PartnerBills && len(set.Steps[p.Kind]) == 0 {
		// it pays rather than gets paid: billing setup instead of a payout account
		var adj []Step
		for _, s := range steps {
			if s.Key == StepPayoutAccount {
				s = Step{Key: StepBilling, Label: "Billing setup", Required: true}
			}
			adj = append(adj, s)
		}
		steps = adj
	}
	if p.Kind == Reseller && p.Mode() == PartnerPrice && len(set.Steps[p.Kind]) == 0 {
		// it sets its own prices before selling
		var adj []Step
		for _, s := range steps {
			adj = append(adj, s)
			if s.Key == StepPayoutAccount {
				adj = append(adj, Step{Key: StepPrices, Label: "Your prices", Required: true})
			}
		}
		steps = adj
	}
	for _, s := range steps {
		st := StepState{Step: s}
		if at, ok := p.Steps[s.Key]; ok {
			st.Done, st.DoneAt = true, at
		}
		switch s.Key {
		case StepAgreement:
			st.Auto = true
			pending, err := m.PendingAgreements(ctx, p.ID)
			if err != nil {
				return nil, err
			}
			st.Done = len(pending) == 0
			if !st.Done {
				st.Hint = "Accept " + pending[0].Title
			}
		case StepProfile:
			st.Auto = true
			var miss []string
			for _, f := range []struct{ v, name string }{{p.Name, "company name"}, {p.Email, "email"}, {p.Country, "country"},
				{p.Address, "address"}} {
				if strings.TrimSpace(f.v) == "" {
					miss = append(miss, f.name)
				}
			}
			if p.Kind != Agent && strings.TrimSpace(p.TaxID) == "" {
				miss = append(miss, "tax ID")
			}
			st.Done = len(miss) == 0
			if !st.Done {
				st.Hint = "Missing: " + strings.Join(miss, ", ")
			}
		case StepPrices:
			st.Auto = true
			st.Done = len(p.SellPrices) > 0
			if !st.Done {
				st.Hint = "Set what your customers pay"
			}
		case StepPayoutAccount:
			if st.Done {
				break // staff approved manual bank details
			}
			st.Auto = true
			if p.PayoutAccountID == "" {
				st.Hint = "Add a payout account"
				break
			}
			if m.payments != nil {
				if a, err := m.payments.PayoutAccount(payment.ForPlatform(ctx), p.PayoutAccountID); err == nil {
					st.Done = a.Status == payment.AccountActive
					if !st.Done {
						st.Hint = "The payout account is " + string(a.Status)
					}
				} else {
					st.Hint = "The payout account was not found"
				}
			}
		case StepFirstCustomer:
			if !st.Done {
				st.Auto = true
				_, n, err := find[Attribution](ctx, m.store, kindAttribution, Filter{K3: p.ID, PerPage: 1})
				if err != nil {
					return nil, err
				}
				st.Done = n > 0
			}
		}
		out = append(out, st)
	}
	return out, nil
}

// CompleteStep marks a manual step done (or not done, with done false):
// training, billing setup, or a manual payout account staff approved.
func (m *Manager) CompleteStep(ctx context.Context, id, key string, done bool, by string) (*Partner, error) {
	set, err := m.Settings(ctx)
	if err != nil {
		return nil, err
	}
	p, err := change[Partner](ctx, m, kindPartner, id, func(p *Partner) error {
		known := slices.ContainsFunc(set.StepsFor(p.Kind), func(s Step) bool { return s.Key == key }) ||
			(p.Kind == Reseller && key == StepBilling)
		if !known {
			return fmt.Errorf("%w: no step %q for %s partners", ErrInvalid, key, p.Kind)
		}
		if p.Steps == nil {
			p.Steps = map[string]time.Time{}
		}
		now := m.now()
		if done {
			p.Steps[key] = now
			p.log(now, by, "Step done: "+key)
		} else {
			delete(p.Steps, key)
			p.log(now, by, "Step reopened: "+key)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return m.Refresh(ctx, p.ID)
}

// Refresh moves an onboarding partner to active once every required step
// is done.
func (m *Manager) Refresh(ctx context.Context, id string) (*Partner, error) {
	p, err := m.Partner(ctx, id)
	if err != nil {
		return nil, err
	}
	if p.Status != Onboarding {
		return p, nil
	}
	set, err := m.Settings(ctx)
	if err != nil {
		return nil, err
	}
	steps, err := m.checklist(ctx, p, set)
	if err != nil {
		return nil, err
	}
	for _, s := range steps {
		if s.Required && !s.Done {
			return p, nil
		}
	}
	return m.transition(ctx, id, "", "onboarding complete", []Status{Onboarding}, Active, func(p *Partner) error {
		if p.ActivatedAt.IsZero() {
			p.ActivatedAt = m.now()
		}
		return nil
	})
}

// SetPayoutAccount links a golaravel payout account to the partner.
func (m *Manager) SetPayoutAccount(ctx context.Context, id, accountID, by string) (*Partner, error) {
	return m.UpdatePartner(ctx, id, by, func(p *Partner) error {
		p.PayoutAccountID = accountID
		p.log(m.now(), by, "Payout account set")
		return nil
	})
}

// CanEarn reports whether a partner can take new referrals or orders:
// active, its kind not paused, and no required agreement overdue.
func (m *Manager) CanEarn(ctx context.Context, p *Partner) (bool, string) {
	if p.Status != Active {
		return false, "the partner is " + string(p.Status)
	}
	if set, err := m.Settings(ctx); err == nil && set.Paused[p.Kind] {
		return false, "the " + string(p.Kind) + " program is paused"
	}
	if r, _ := m.Restricted(ctx, p.ID); r != "" {
		return false, r
	}
	return true, ""
}
