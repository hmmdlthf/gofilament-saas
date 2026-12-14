// Package partners runs partner programs on top of gofilament-saas billing:
// distributors, resellers and agents (referral partners).
//
// Every partner kind shares one lifecycle:
//
//   - Applications: open sign-up or invitation, a review queue with
//     duplicate checks, approve (with a starting tier) or reject (with a
//     reason and a waiting period before reapplying).
//   - Onboarding: a checklist per kind (accept the agreement, company
//     profile, payout account, training ...). The partner becomes active
//     when every required step is done.
//   - Agreements: versioned Markdown templates with variables, per kind or
//     per partner (custom terms), and a clickwrap acceptance record that is
//     never deleted (rendered text, SHA-256, time, IP, user agent).
//   - Tiers: benefits (commission rate, discount, credit limit, payment
//     terms) and criteria (revenue, customers, certification, time in the
//     program), evaluated on a schedule: upgrades at once, downgrades after a
//     warning, and staff can pin a tier.
//
// For agents it adds referral codes and links, an attribution cookie,
// attribution at signup with self-referral checks, programs of commission
// rules, commissions on every paid customer invoice with a hold period and
// clawback on credit notes, manual payouts and statements, all posted to
// golaravel's double-entry ledger.
//
//	m, _ := partners.New(partners.Options{Store: store, Billing: billing, Ledger: l, BaseURL: "https://app.example"})
//	m.Routes(app.Router)                 // /r/{code}, the application form
//	app.Router.Use(m.TrackReferrals)     // ?ref=CODE on any page
//	// at signup: m.AttributeRequest(ctx, r, tenantID, customerEmail)
//	// a scheduler calls m.RunDue(ctx) every few minutes
package partners

import (
	"errors"
	"time"

	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/golaravel/pkg/invoice"
)

var (
	// ErrNotFound is returned for a record that does not exist.
	ErrNotFound = errors.New("partners: not found")
	// ErrInvalid is returned for malformed input.
	ErrInvalid = errors.New("partners: invalid")
	// ErrConflict is returned by stores when a record changed since it was
	// read. Manager methods retry.
	ErrConflict = errors.New("partners: changed concurrently")
	// ErrDuplicate is returned by stores for an id or unique key in use.
	ErrDuplicate = errors.New("partners: already exists")
	// ErrStatus is returned when the partner's status doesn't allow the
	// change.
	ErrStatus = errors.New("partners: not allowed in this status")
	// ErrDisabled is returned when a partner kind is not enabled in Config,
	// or a program is paused.
	ErrDisabled = errors.New("partners: not enabled")
	// ErrSelfReferral is returned when a partner refers itself.
	ErrSelfReferral = errors.New("partners: self-referral")
	// ErrInsufficient is returned for a payout larger than the balance.
	ErrInsufficient = errors.New("partners: balance too low")
	// ErrCreditLimit is returned for an order that takes a partner over
	// its credit limit.
	ErrCreditLimit = errors.New("partners: over the credit limit")
)

// Kind is a kind of partner.
type Kind string

const (
	Distributor Kind = "distributor"
	Reseller    Kind = "reseller"
	Agent       Kind = "agent"
)

// Kinds are the partner kinds, in order.
var Kinds = []Kind{Distributor, Reseller, Agent}

// Label is "Distributor", "Reseller" or "Agent".
func (k Kind) Label() string {
	switch k {
	case Distributor:
		return "Distributor"
	case Reseller:
		return "Reseller"
	case Agent:
		return "Agent"
	}
	return string(k)
}

// Status is where a partner stands in the lifecycle.
type Status string

const (
	Applied     Status = "applied"
	UnderReview Status = "under_review"
	Rejected    Status = "rejected"
	// Onboarding: approved; working through the checklist.
	Onboarding Status = "onboarding"
	Active     Status = "active"
	Suspended  Status = "suspended"
	Terminated Status = "terminated"
)

// Partner is an organisation in a partner program.
type Partner struct {
	ID     string `json:"id"`
	Kind   Kind   `json:"kind"`
	Status Status `json:"status"`
	// TenantID is the partner org's gofilament tenant (its partner or
	// agent panel), set on approval by Options.ProvisionTenant or by staff.
	TenantID string `json:"tenant_id,omitempty"`
	Name     string `json:"name"`
	Contact  string `json:"contact,omitempty"`
	Email    string `json:"email"`
	Phone    string `json:"phone,omitempty"`
	Country  string `json:"country,omitempty"`
	Website  string `json:"website,omitempty"`
	TaxID    string `json:"tax_id,omitempty"`
	Address  string `json:"address,omitempty"`
	// Fields are the application form's other answers (expected volume,
	// regions, uploaded document paths ...).
	Fields map[string]string `json:"fields,omitempty"`
	// InviteID is the invitation the partner applied with.
	InviteID string `json:"invite_id,omitempty"`

	TierID string `json:"tier_id,omitempty"`
	// Pin keeps the partner on a tier regardless of evaluation.
	Pin *TierPin `json:"pin,omitempty"`
	// Misses counts consecutive reviews below the current tier's criteria
	// (one is a warning; Settings.DowngradeAfter downgrades).
	Misses      int          `json:"misses,omitempty"`
	TierHistory []TierChange `json:"tier_history,omitempty"`
	// ProgramID is the commission program of an agent (default: the
	// default program).
	ProgramID string `json:"program_id,omitempty"`
	// Terms, when set, are the partner's own fixed rates: they replace its
	// tier's and its program's, and tier changes don't move them. Nil
	// follows the tier (and, for agents, the program).
	Terms *Terms `json:"terms,omitempty"`
	// Proposal is a change of terms or billing waiting for the partner to
	// accept its agreement (partners who signed an agreement re-sign).
	Proposal *TermsProposal `json:"proposal,omitempty"`
	// Vars override agreement variables for this partner (negotiated
	// terms): "commission.rate" → "25%".
	Vars map[string]string `json:"vars,omitempty"`
	// Steps are onboarding steps marked done, by key.
	Steps map[string]time.Time `json:"steps,omitempty"`
	// Reminded records the reminders sent, by key, so each goes once.
	Reminded map[string]time.Time `json:"reminded,omitempty"`
	// PayoutAccountID is the golaravel payout account (pkg/payment).
	PayoutAccountID string `json:"payout_account_id,omitempty"`
	// BillingMode is how a reseller's customers are billed (default
	// PlatformBills).
	BillingMode BillingMode `json:"billing_mode,omitempty"`
	// ParentID is the distributor a reseller buys from ("" buys from the
	// platform).
	ParentID string `json:"parent_id,omitempty"`
	// CreditLimit per currency overrides the tier's: what a partner-billed
	// partner may owe (open statements and unbilled charges) before new
	// orders are refused. None set means no limit.
	CreditLimit map[string]int64 `json:"credit_limit,omitempty"`
	// Prices are what a partner-billed reseller charges its customers, per
	// price id (per unit and period); unset prices sell at list price.
	Prices map[string]int64 `json:"prices,omitempty"`
	// SellPrices are a partner-price reseller's prices by price id, oldest
	// first (SetSellPrice).
	SellPrices map[string][]SellPrice `json:"sell_prices,omitempty"`
	// GatewayID is the gateway the reseller's customers pay its invoices
	// through (pkg/payment, in the reseller's tenant scope).
	GatewayID string `json:"gateway_id,omitempty"`
	// IssuerID is the partner's invoice issuer (for its own invoices).
	IssuerID string `json:"issuer_id,omitempty"`
	// Tax is the tax a partner-billed reseller (or a distributor) adds to
	// the invoices it issues; nil adds none. Options.CustomerTax can
	// decide per customer instead.
	Tax *invoice.Tax `json:"tax,omitempty"`
	// PayBy is how the partner pays the platform's statements: by invoice
	// (default), by its saved card (charged when a statement is issued), or
	// from a prepaid balance.
	PayBy PayBy `json:"pay_by,omitempty"`
	// PaymentMethodID is its saved card (pkg/payment, platform scope).
	PaymentMethodID string `json:"payment_method_id,omitempty"`
	// Brand is the partner's white-label brand (Phase 7): its customers'
	// and its own panels, emails and invoices.
	Brand *Brand `json:"brand,omitempty"`
	// SuspendedAt is when the partner was last suspended; AtRiskSent says
	// EventCustomersAtRisk fired for that suspension.
	SuspendedAt time.Time `json:"suspended_at,omitzero"`
	AtRiskSent  bool      `json:"at_risk_sent,omitempty"`

	ReviewNote   string `json:"review_note,omitempty"`
	RejectReason string `json:"reject_reason,omitempty"`
	// RejectShared: the applicant is told RejectReason.
	RejectShared bool `json:"reject_shared,omitempty"`
	// OfferChanges are what approval changed from the invitation's offer
	// ("Monthly rate: 20% → 18%"), for the approval email.
	OfferChanges []string  `json:"offer_changes,omitempty"`
	ReapplyAfter time.Time `json:"reapply_after,omitzero"`
	StatusReason string    `json:"status_reason,omitempty"`
	AppliedAt    time.Time `json:"applied_at"`
	ApprovedAt   time.Time `json:"approved_at,omitzero"`
	ActivatedAt  time.Time `json:"activated_at,omitzero"`
	ReviewedBy   string    `json:"reviewed_by,omitempty"`
	Log          []LogLine `json:"log,omitempty"`

	Meta      map[string]string `json:"meta,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
	UpdatedAt time.Time         `json:"updated_at"`
	Version   int               `json:"version"`
}

// LogLine is one entry in a partner's history.
type LogLine struct {
	At   time.Time `json:"at"`
	By   string    `json:"by,omitempty"`
	Text string    `json:"text"`
}

// TierPin is a manual tier override.
type TierPin struct {
	TierID string    `json:"tier_id"`
	Reason string    `json:"reason"`
	Until  time.Time `json:"until,omitzero"`
	By     string    `json:"by,omitempty"`
}

// TierChange is one tier move in a partner's history.
type TierChange struct {
	From   string    `json:"from,omitempty"`
	To     string    `json:"to"`
	At     time.Time `json:"at"`
	Reason string    `json:"reason"`
}

// tierAt is the tier in effect at t: changes apply from the moment they
// are made, never back-dated, so an invoice issued before a change earns at
// the earlier tier.
func (p *Partner) tierAt(t time.Time) string {
	id := p.TierID
	if len(p.TierHistory) > 0 {
		id = p.TierHistory[0].To
	}
	for _, c := range p.TierHistory {
		if c.At.After(t) {
			break
		}
		id = c.To
	}
	return id
}

// BillingMode is how a reseller's customers are billed.
type BillingMode string

const (
	// PlatformBills: the platform invoices the customer at list price; the
	// reseller earns its tier's discount as margin.
	PlatformBills BillingMode = "platform_bills"
	// PartnerBills: the reseller buys at partner cost and invoices its
	// customers itself (a later phase).
	PartnerBills BillingMode = "partner_bills"
	// PartnerPrice: the reseller sets its own prices (SetSellPrice); the
	// platform invoices and collects at them, keeps the reseller's
	// wholesale amount and owes it the rest, setup fees included.
	PartnerPrice BillingMode = "partner_price"
)

// validMode reports whether m is a reseller billing mode.
func validMode(m BillingMode) bool {
	return m == PlatformBills || m == PartnerBills || m == PartnerPrice
}

// SellPrice is one of a partner-price reseller's prices, from At.
type SellPrice struct {
	// Amount per unit and period, and the setup fee, in minor units of the
	// price's currency, before tax.
	Amount   int64     `json:"amount"`
	SetupFee int64     `json:"setup_fee"`
	At       time.Time `json:"at"`
	By       string    `json:"by,omitempty"`
}

// CustomerPrice is a step in a reseller's prices for one customer. Each
// amount is the customer's own only when its Own flag is set; otherwise
// the reseller's default applies. A step with neither clears.
type CustomerPrice struct {
	Amount      int64     `json:"amount,omitempty"`
	SetupFee    int64     `json:"setup_fee,omitempty"`
	OwnAmount   bool      `json:"own_amount,omitempty"`
	OwnSetupFee bool      `json:"own_setup_fee,omitempty"`
	At          time.Time `json:"at"`
	By          string    `json:"by,omitempty"`
}

// Set reports whether the step sets anything.
func (c CustomerPrice) Set() bool { return c.OwnAmount || c.OwnSetupFee }

// PriceChange is a partner price change as one customer meets it.
type PriceChange struct {
	TenantID       string
	SubscriptionID string
	PriceID        string
	Currency       string
	// From and To are per unit and period; Starts is the renewal it
	// applies from.
	From, To int64
	Starts   time.Time
}

// PayBy is how a partner pays its statements.
type PayBy string

const (
	PayByInvoice PayBy = "invoice"
	PayByCard    PayBy = "card"
	PayByPrepaid PayBy = "prepaid"
)

// Paying is how the partner pays (PayByInvoice when unset).
func (p *Partner) Paying() PayBy {
	if p.PayBy == "" {
		return PayByInvoice
	}
	return p.PayBy
}

// Mode is the partner's billing mode, defaulting to PlatformBills.
func (p *Partner) Mode() BillingMode {
	if p.BillingMode == "" {
		return PlatformBills
	}
	return p.BillingMode
}

// Live reports whether the partner is approved and not suspended or
// terminated.
func (s Status) Live() bool { return s == Onboarding || s == Active }

// JoinMode is how partners of a kind join.
type JoinMode string

const (
	// JoinInvite: staff send an invitation link (the default).
	JoinInvite JoinMode = "invite"
	// JoinOpen: anyone can apply through the public form.
	JoinOpen JoinMode = "open"
	// JoinBoth: either.
	JoinBoth JoinMode = "both"
)

// Field is an extra application form field.
type Field struct {
	Name     string   `json:"name"`
	Label    string   `json:"label"`
	Type     string   `json:"type,omitempty"` // text (default), textarea, select, url, email, number
	Options  []string `json:"options,omitempty"`
	Required bool     `json:"required,omitempty"`
}

// Built-in onboarding step keys. Agreement, profile, payout account and
// first customer are checked automatically; the others are marked done.
const (
	StepAgreement     = "agreement"
	StepProfile       = "profile"
	StepPayoutAccount = "payout_account"
	StepBilling       = "billing"
	StepGateway       = "gateway"
	StepTraining      = "training"
	StepFirstCustomer = "first_customer"
	// StepPrices: a partner-price reseller set its prices.
	StepPrices = "prices"
)

// Step is an onboarding checklist step.
type Step struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Required bool   `json:"required"`
	// URL is a course or help link (training).
	URL string `json:"url,omitempty"`
}

// Settings are what staff change at run time.
type Settings struct {
	// Join is how each kind joins (default invite).
	Join map[Kind]JoinMode `json:"join,omitempty"`
	// Paused kinds take no applications and no new attributions; existing
	// relations and money owed are untouched.
	Paused map[Kind]bool `json:"paused,omitempty"`
	// ReapplyDays is how long a rejected applicant waits (default 30).
	ReapplyDays int `json:"reapply_days,omitempty"`
	// Fields are each kind's extra application fields.
	Fields map[Kind][]Field `json:"fields,omitempty"`
	// Steps are each kind's onboarding checklist (default DefaultSteps).
	Steps map[Kind][]Step `json:"steps,omitempty"`
	// TierReview is how often tiers are evaluated: "month" (default) or
	// "quarter".
	TierReview string `json:"tier_review,omitempty"`
	// DowngradeAfter is how many consecutive reviews below the criteria
	// downgrade a partner; the ones before are warnings. Default 2.
	DowngradeAfter int `json:"downgrade_after,omitempty"`
	// RateNoticeDays is the notice partners get of a change to their
	// tier's rates (default 30): it applies from the first of the month
	// after that.
	RateNoticeDays int       `json:"rate_notice_days,omitempty"`
	LastTierReview time.Time `json:"last_tier_review,omitzero"`
	// ResellerHoldDays is how long a reseller's margin is held before it is
	// approved (the refund window); default 30.
	ResellerHoldDays int `json:"reseller_hold_days,omitempty"`
	// PartnerGraceDays is how long past its due date a partner statement
	// may stay unpaid before the partner is suspended (default 7);
	// CustomerGraceDays is how long its customers then keep service before
	// EventCustomersAtRisk asks staff to move them (default 14).
	PartnerGraceDays  int `json:"partner_grace_days,omitempty"`
	CustomerGraceDays int `json:"customer_grace_days,omitempty"`
	// WhiteLabelForAll lets every partner use its own brand (otherwise
	// only tiers with WhiteLabel).
	WhiteLabelForAll bool `json:"white_label_for_all,omitempty"`
	// AllowImmediateTransfers lets transfers take effect at once (the
	// current period split between the partners) when staff approve it;
	// otherwise they wait for the next renewal.
	AllowImmediateTransfers bool `json:"allow_immediate_transfers,omitempty"`
	// MaxAccessDays caps a delegated access grant (default 90).
	MaxAccessDays int `json:"max_access_days,omitempty"`
	// FreeEmailDomains are not used for duplicate and self-referral checks
	// by domain (gmail.com, ...). Default a short list of common ones.
	FreeEmailDomains []string `json:"free_email_domains,omitempty"`
	// NotifyEmails are the partner team's addresses: new applications are
	// sent there (by the app). Empty: the app's default.
	NotifyEmails []string `json:"notify_emails,omitempty"`
	// TrainingURL is the training the Getting started page links to.
	TrainingURL string `json:"training_url,omitempty"`
	// ResignDays is how long a partner has to accept an agreement for
	// changed terms (default 30).
	ResignDays int `json:"resign_days,omitempty"`
	// WholesaleListID is the price list copied to a partner-price
	// reseller's own list when it moves to that mode.
	WholesaleListID string `json:"wholesale_list_id,omitempty"`
	// PriceNoticeDays is how long before a partner's price change reaches
	// an existing customer (default 14).
	PriceNoticeDays int `json:"price_notice_days,omitempty"`
	// CollectionFeeRate (basis points) and CollectionFeeFixed (per payment,
	// per currency) are the card and gateway fees taken from what is
	// collected for a partner-price reseller.
	CollectionFeeRate  int              `json:"collection_fee_rate,omitempty"`
	CollectionFeeFixed map[string]int64 `json:"collection_fee_fixed,omitempty"`
	// Reminders are when onboarding reminders go (defaults filled in).
	Reminders ReminderTimes `json:"reminders,omitzero"`
	UpdatedAt time.Time     `json:"updated_at"`
	Version   int           `json:"version"`
}

// DefaultSteps are the onboarding steps of a kind when Settings has none.
func DefaultSteps(k Kind) []Step {
	steps := []Step{
		{Key: StepAgreement, Label: "Accept the partner agreement", Required: true},
		{Key: StepProfile, Label: "Company profile and tax details", Required: true},
	}
	switch k {
	case Agent, Reseller:
		steps = append(steps, Step{Key: StepPayoutAccount, Label: "Payout account", Required: true})
	case Distributor:
		steps = append(steps, Step{Key: StepBilling, Label: "Billing setup", Required: true})
	}
	return append(steps, Step{Key: StepTraining, Label: "Training", Required: false},
		Step{Key: StepFirstCustomer, Label: "First customer or referral", Required: false})
}

// Invite is an invitation to apply.
type Invite struct {
	// ID is the token in the invitation link.
	ID        string    `json:"id"`
	Kind      Kind      `json:"kind"`
	Email     string    `json:"email"`
	Name      string    `json:"name,omitempty"`
	By        string    `json:"by,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
	UsedAt    time.Time `json:"used_at,omitzero"`
	PartnerID string    `json:"partner_id,omitempty"`
	// ParentID is the distributor inviting a reseller of its own.
	ParentID string `json:"parent_id,omitempty"`
	// Offer is what the invitation offers (nil: the defaults).
	Offer *Offer `json:"offer,omitempty"`
	// Sends counts the emails sent (1 + resends).
	Sends      int       `json:"sends,omitempty"`
	ResentAt   time.Time `json:"resent_at,omitzero"`
	ResentBy   string    `json:"resent_by,omitempty"`
	CanceledAt time.Time `json:"canceled_at,omitzero"`
	CanceledBy string    `json:"canceled_by,omitempty"`
	// Reminded records the reminders sent, by key, so each goes once.
	Reminded  map[string]time.Time `json:"reminded,omitempty"`
	CreatedAt time.Time            `json:"created_at"`
	Version   int                  `json:"version"`
}

// Agreement is one version of an agreement template.
type Agreement struct {
	ID   string `json:"id"`
	Kind Kind   `json:"kind"`
	// Key names the document: "partner" (the partner agreement, needed for
	// onboarding), "dpa", "brand" ...
	Key string `json:"key"`
	// PartnerID makes it custom terms for one partner.
	PartnerID string `json:"partner_id,omitempty"`
	// TierID limits it to partners on a tier.
	TierID    string `json:"tier_id,omitempty"`
	VersionNo int    `json:"version_no"`
	Title     string `json:"title"`
	// Body is Markdown with {{variables}}: partner.name, partner.kind,
	// tier.name, tier.discount, commission.rate, payment_terms, and Vars.
	Body string            `json:"body"`
	Vars map[string]string `json:"vars,omitempty"`
	// Required versions must be accepted even by partners who accepted an
	// earlier one; after Deadline they are restricted until they do.
	Required bool      `json:"required"`
	Deadline time.Time `json:"deadline,omitzero"`
	// Resign marks the agreement of a proposed change of terms: it applies
	// only while its partner's Proposal is pending.
	Resign      bool      `json:"resign,omitempty"`
	PublishedBy string    `json:"published_by,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	Version     int       `json:"version"`
}

// Acceptance is the record of a partner accepting an agreement version.
// It is never changed except to countersign, and never deleted.
type Acceptance struct {
	ID          string `json:"id"`
	PartnerID   string `json:"partner_id"`
	AgreementID string `json:"agreement_id"`
	Key         string `json:"key"`
	VersionNo   int    `json:"version_no"`
	Title       string `json:"title"`
	// Text is the agreement as rendered for the partner; Hash is its
	// SHA-256 (hex).
	Text            string    `json:"text"`
	Hash            string    `json:"hash"`
	UserID          string    `json:"user_id"`
	UserName        string    `json:"user_name,omitempty"`
	IP              string    `json:"ip,omitempty"`
	UserAgent       string    `json:"user_agent,omitempty"`
	AcceptedAt      time.Time `json:"accepted_at"`
	CountersignedBy string    `json:"countersigned_by,omitempty"`
	CountersignedAt time.Time `json:"countersigned_at,omitzero"`
	// CopyPath is where Options.Archive stored a copy (a PDF, say).
	CopyPath string `json:"copy_path,omitempty"`
	Version  int    `json:"version"`
}

// Metric is a tier criterion's measure.
type Metric string

const (
	// Revenue12M: paid revenue of the partner's customers over the trailing
	// 12 months, in the criterion's currency.
	Revenue12M Metric = "revenue_12m"
	// RevenueQuarter: paid revenue of customers won in the last 3 months.
	RevenueQuarter Metric = "new_revenue_quarter"
	// ActiveCustomers: customers with a live subscription.
	ActiveCustomers Metric = "active_customers"
	// NewCustomers: customers won in the last 3 months.
	NewCustomers Metric = "new_customers"
	// Certified: the training step is done (Min 1).
	Certified Metric = "certified"
	// MonthsInProgram: whole months since activation.
	MonthsInProgram Metric = "months_in_program"
)

// MetricLabels name the metrics.
var MetricLabels = map[Metric]string{
	Revenue12M: "Revenue, last 12 months", RevenueQuarter: "New revenue, last 3 months",
	ActiveCustomers: "Active customers", NewCustomers: "New customers, last 3 months",
	Certified: "Certification", MonthsInProgram: "Months in the program",
}

// Criterion is one tier requirement: Metric ≥ Min (minor units for
// revenue, in Currency).
type Criterion struct {
	Metric   Metric `json:"metric"`
	Min      int64  `json:"min"`
	Currency string `json:"currency,omitempty"`
}

// RateChange is a tier's rates from a date.
type RateChange struct {
	SetupRate      int       `json:"setup_rate"`
	CommissionRate int       `json:"commission_rate"`
	Discount       int       `json:"discount"`
	From           time.Time `json:"from"`
}

// Tier is a partner level with benefits and the criteria to reach it.
type Tier struct {
	ID   string `json:"id"`
	Kind Kind   `json:"kind"`
	Key  string `json:"key"`
	Name string `json:"name"`
	// Rank orders tiers: the higher, the better. The lowest-ranked tier is
	// where approved partners start unless staff pick another.
	Rank int `json:"rank"`
	// Benefits. Rates are basis points (2500 = 25%). CommissionRate (an
	// agent's) and Discount (a reseller's margin) are paid on the monthly
	// (recurring) part of an invoice; SetupRate on its setup fee.
	CommissionRate int `json:"commission_rate,omitempty"`
	Discount       int `json:"discount,omitempty"`
	SetupRate      int `json:"setup_rate,omitempty"`
	// Pending is a rate change staff made that applies from its From date
	// (the first of a month, after Settings.RateNoticeDays); RateHistory
	// are the rates the tier had and since when, so older invoices keep
	// the rates of their day.
	Pending          *RateChange      `json:"pending,omitempty"`
	RateHistory      []RateChange     `json:"rate_history,omitempty"`
	CreditLimit      map[string]int64 `json:"credit_limit,omitempty"`
	PaymentTermsDays int              `json:"payment_terms_days,omitempty"`
	FreeDeals        int              `json:"free_deals,omitempty"`
	// WhiteLabel lets partners on the tier use their own brand.
	WhiteLabel bool   `json:"white_label,omitempty"`
	Support    string `json:"support,omitempty"`
	Badge      string `json:"badge,omitempty"`
	// Criteria to reach (and keep) the tier; MatchAny needs only one.
	Criteria  []Criterion `json:"criteria,omitempty"`
	MatchAny  bool        `json:"match_any,omitempty"`
	CreatedAt time.Time   `json:"created_at"`
	UpdatedAt time.Time   `json:"updated_at"`
	Version   int         `json:"version"`
}

// CommissionType is how a rule computes a commission.
type CommissionType string

const (
	Percent CommissionType = "percent"
	Flat    CommissionType = "flat"
)

// Duration is how long a referral earns.
type Duration string

const (
	FirstPayment Duration = "first_payment"
	// Recurring earns for Months months from the first commission.
	Recurring Duration = "recurring"
	Lifetime  Duration = "lifetime"
)

// Rule is a commission rule. The most specific matching rule wins: plan and
// tier, then plan, then tier, then neither.
type Rule struct {
	PlanID string         `json:"plan_id,omitempty"`
	TierID string         `json:"tier_id,omitempty"`
	Type   CommissionType `json:"type"`
	// Rate in basis points for Percent; 0 uses the tier's commission rate.
	// SetupRate is paid on an invoice's setup fee; 0 uses the tier's setup
	// rate.
	Rate      int `json:"rate,omitempty"`
	SetupRate int `json:"setup_rate,omitempty"`
	// Amount and Currency for Flat (an invoice in another currency earns
	// nothing from the rule).
	// SetupAmount is paid once on an invoice with a setup fee.
	Amount      int64    `json:"amount,omitempty"`
	SetupAmount int64    `json:"setup_amount,omitempty"`
	Currency    string   `json:"currency,omitempty"`
	Duration    Duration `json:"duration"`
	Months      int      `json:"months,omitempty"`
}

// Touch picks which referral counts when a visitor clicked several.
type Touch string

const (
	LastTouch  Touch = "last"
	FirstTouch Touch = "first"
)

// Program is an agent commission program.
type Program struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Default programs apply to agents with no ProgramID.
	Default bool `json:"default"`
	// Paused programs attribute no new customers; commissions on existing
	// referrals continue.
	Paused bool `json:"paused"`
	// AttributionDays is the cookie window (default 60).
	AttributionDays int   `json:"attribution_days,omitempty"`
	Touch           Touch `json:"touch,omitempty"`
	// HoldDays is the refund window before a commission is approved
	// (default 30).
	HoldDays int `json:"hold_days,omitempty"`
	// Threshold is the smallest payout per currency.
	Threshold map[string]int64 `json:"threshold,omitempty"`
	Rules     []Rule           `json:"rules"`
	CreatedAt time.Time        `json:"created_at"`
	UpdatedAt time.Time        `json:"updated_at"`
	Version   int              `json:"version"`
}

// Code is a referral code (the link is /r/{code}).
type Code struct {
	// ID is the code itself, lowercase.
	ID        string    `json:"id"`
	PartnerID string    `json:"partner_id"`
	Label     string    `json:"label,omitempty"`
	Active    bool      `json:"active"`
	Clicks    int       `json:"clicks"`
	Signups   int       `json:"signups"`
	CreatedAt time.Time `json:"created_at"`
	Version   int       `json:"version"`
}

// Source is how an attribution was made.
type Source string

const (
	SourceLink   Source = "link"
	SourceCode   Source = "code"
	SourceManual Source = "manual"
	// SourceInvitation: the customer accepted a reseller's invitation.
	SourceInvitation Source = "invitation"
	// SourceCreated: the reseller created the customer.
	SourceCreated Source = "created"
	// SourceTransfer: the customer moved to the partner from another.
	SourceTransfer Source = "transfer"
)

// Attribution links a customer tenant to its partner of record for a
// period. Attributions are history: a new one ends the old, never edits it.
type Attribution struct {
	ID          string    `json:"id"`
	TenantID    string    `json:"tenant_id"`
	PartnerID   string    `json:"partner_id"`
	PartnerKind Kind      `json:"partner_kind"`
	ProgramID   string    `json:"program_id,omitempty"`
	Code        string    `json:"code,omitempty"`
	Source      Source    `json:"source"`
	StartedAt   time.Time `json:"started_at"`
	EndedAt     time.Time `json:"ended_at,omitzero"`
	EndReason   string    `json:"end_reason,omitempty"`
	// Flag is set when the referral looks suspicious (same email domain as
	// the partner); its commissions wait for staff to approve them.
	Flag string `json:"flag,omitempty"`
	// CustomerLabel is a privacy-safe name shown to the partner.
	CustomerLabel string `json:"customer_label,omitempty"`
	// Mode is the reseller's billing mode when the customer was attributed:
	// customers stay on the mode they were sold under.
	Mode BillingMode `json:"mode,omitempty"`
	// Prices are a partner-price reseller's prices for this customer, per
	// price ID, oldest first (SetCustomerPrice).
	Prices    map[string][]CustomerPrice `json:"prices,omitempty"`
	CreatedAt time.Time                  `json:"created_at"`
	Version   int                        `json:"version"`
}

// Live reports whether the attribution is current.
func (a *Attribution) Live() bool { return a.EndedAt.IsZero() }

// CommissionStatus is where a commission stands.
type CommissionStatus string

const (
	// Pending: in the hold period (or flagged, waiting for staff).
	Pending CommissionStatus = "pending"
	// Approved: owed to the partner, in the payable balance.
	Approved CommissionStatus = "approved"
	// Voided: refunded or credited in full during the hold period, or
	// rejected by staff.
	Voided CommissionStatus = "voided"
)

// Reversal is part of a commission taken back (a credit note, refund or
// chargeback). Before approval it lowers the pending amount; after, it is
// a clawback netted against the next payout.
type Reversal struct {
	Ref    string    `json:"ref"`
	Amount int64     `json:"amount"`
	At     time.Time `json:"at"`
	Reason string    `json:"reason,omitempty"`
	// Clawback is true when the commission was already approved.
	Clawback bool `json:"clawback,omitempty"`
}

// CommissionKind tells an agent's commission from a reseller's margin.
type CommissionKind string

const (
	KindCommission CommissionKind = "commission"
	// KindMargin is a platform-bills reseller's margin: list price less its
	// partner cost (the tier discount).
	KindMargin CommissionKind = "margin"
	// KindCollection is what the platform collected for a partner-price
	// reseller: its customers' payments less the wholesale amount and the
	// collection fee, the whole setup fee included.
	KindCollection CommissionKind = "collection"
	// KindSupply is a distributor's share of what its partner-price
	// reseller's customers paid: the reseller's wholesale amount less the
	// distributor's own.
	KindSupply CommissionKind = "supply"
)

// Commission is what a partner earns on one paid customer invoice: an
// agent's commission or a reseller's margin.
type Commission struct {
	ID string `json:"id"`
	// Kind is commission (default) or margin.
	Kind          CommissionKind `json:"kind,omitempty"`
	PartnerID     string         `json:"partner_id"`
	TenantID      string         `json:"tenant_id"`
	AttributionID string         `json:"attribution_id"`
	ProgramID     string         `json:"program_id,omitempty"`
	TierID        string         `json:"tier_id,omitempty"`
	InvoiceID     string         `json:"invoice_id"`
	InvoiceNumber string         `json:"invoice_number,omitempty"`
	PlanID        string         `json:"plan_id,omitempty"`
	Currency      string         `json:"currency"`
	// Base is the paid amount before tax the commission is on, apart from
	// the setup fee: SetupBase is the paid setup fee, earning SetupRate
	// (basis points) as SetupAmount. Amount is the whole commission, setup
	// part included.
	Base int64 `json:"base"`
	// Rate (basis points) for percent rules.
	Rate        int   `json:"rate,omitempty"`
	SetupBase   int64 `json:"setup_base,omitempty"`
	SetupRate   int   `json:"setup_rate,omitempty"`
	SetupAmount int64 `json:"setup_amount,omitempty"`
	Amount      int64 `json:"amount"`
	// Cost is the wholesale amount kept from a collection's Base, and Fee
	// the card and gateway fee taken from it.
	Cost   int64            `json:"cost,omitempty"`
	Fee    int64            `json:"fee,omitempty"`
	Status CommissionStatus `json:"status"`
	Flag   string           `json:"flag,omitempty"`
	// Test is set when the invoice was paid in test (sandbox) mode; test
	// commissions don't count toward tiers.
	Test      bool       `json:"test,omitempty"`
	Reversals []Reversal `json:"reversals,omitempty"`
	// InvoiceDate is when the invoice was issued (for recurring rules).
	InvoiceDate time.Time `json:"invoice_date"`
	HoldUntil   time.Time `json:"hold_until"`
	ApprovedAt  time.Time `json:"approved_at,omitzero"`
	VoidReason  string    `json:"void_reason,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	Version     int       `json:"version"`
}

// Reversed is the total taken back.
func (c *Commission) Reversed() int64 {
	var n int64
	for _, r := range c.Reversals {
		n += r.Amount
	}
	return n
}

// Net is what the commission is worth after reversals.
func (c *Commission) Net() int64 { return c.Amount - c.Reversed() }

// Label is "Commission" or "Margin".
func (c *Commission) Label() string {
	switch c.Kind {
	case KindMargin:
		return "Margin"
	case KindCollection:
		return "Collected for you"
	case KindSupply:
		return "From your resellers"
	}
	return "Commission"
}

// CustomerInviteStatus is where a reseller's invitation to a customer
// stands.
type CustomerInviteStatus string

const (
	InvitePending  CustomerInviteStatus = "pending"
	InviteAccepted CustomerInviteStatus = "accepted"
	InviteDeclined CustomerInviteStatus = "declined"
	InviteCanceled CustomerInviteStatus = "canceled"
)

// CustomerInvite is a reseller asking a customer to make it its partner.
// The customer must accept (in its billing page) before the reseller can
// manage it.
type CustomerInvite struct {
	ID        string `json:"id"`
	PartnerID string `json:"partner_id"`
	// TenantID is the customer's tenant, when the reseller knows it;
	// otherwise the invitation matches by Email.
	TenantID    string               `json:"tenant_id,omitempty"`
	Email       string               `json:"email"`
	Name        string               `json:"name,omitempty"`
	Message     string               `json:"message,omitempty"`
	Status      CustomerInviteStatus `json:"status"`
	ExpiresAt   time.Time            `json:"expires_at"`
	RespondedAt time.Time            `json:"responded_at,omitzero"`
	RespondedBy string               `json:"responded_by,omitempty"`
	// AcceptedTenant is the tenant that accepted.
	AcceptedTenant string    `json:"accepted_tenant,omitempty"`
	AttributionID  string    `json:"attribution_id,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	Version        int       `json:"version"`
}

// Open reports whether the invitation can still be answered.
func (i *CustomerInvite) Open(now time.Time) bool {
	return i.Status == InvitePending && now.Before(i.ExpiresAt)
}

// PriceList sets what partners pay for prices: owned by the platform ("")
// or by a distributor (for its resellers), for one partner, one tier, or
// everyone the owner sells to. Prices it doesn't list cost the list price
// less the buyer's tier discount.
type PriceList struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	OwnerID string `json:"owner_id,omitempty"`
	// TierID or PartnerID narrow who it is for.
	TierID    string `json:"tier_id,omitempty"`
	PartnerID string `json:"partner_id,omitempty"`
	// Items are the cost per price id (per unit and period, minor units,
	// in the price's currency).
	Items     map[string]int64 `json:"items"`
	CreatedAt time.Time        `json:"created_at"`
	UpdatedAt time.Time        `json:"updated_at"`
	Version   int              `json:"version"`
}

// Charge is one line a partner owes for a partner-billed subscription: a
// period at partner cost, or a prorated change. Charges are collected onto
// the partner's monthly statement.
type Charge struct {
	ID string `json:"id"`
	// SellerID is who bills it: "" the platform, or the distributor.
	SellerID       string    `json:"seller_id,omitempty"`
	BuyerID        string    `json:"buyer_id"`
	TenantID       string    `json:"tenant_id"`
	SubscriptionID string    `json:"subscription_id"`
	PriceID        string    `json:"price_id"`
	PlanID         string    `json:"plan_id"`
	Description    string    `json:"description"`
	Quantity       int       `json:"quantity"`
	UnitCost       int64     `json:"unit_cost"`
	Amount         int64     `json:"amount"` // negative for credits
	Currency       string    `json:"currency"`
	PeriodStart    time.Time `json:"period_start"`
	PeriodEnd      time.Time `json:"period_end"`
	// Kind is "period" or "proration".
	Kind string `json:"kind"`
	// Ref makes charges idempotent.
	Ref         string    `json:"ref"`
	StatementID string    `json:"statement_id,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	Version     int       `json:"version"`
}

// StatementStatus is where a partner statement stands.
type StatementStatus string

const (
	StatementOpen StatementStatus = "open"
	StatementPaid StatementStatus = "paid"
	StatementVoid StatementStatus = "void"
)

// Statement is the consolidated invoice a partner gets for a month's
// charges from its seller (the platform or its distributor).
type Statement struct {
	ID            string          `json:"id"`
	SellerID      string          `json:"seller_id,omitempty"`
	BuyerID       string          `json:"buyer_id"`
	Month         string          `json:"month"` // "2026-01"
	Currency      string          `json:"currency"`
	InvoiceID     string          `json:"invoice_id"`
	InvoiceNumber string          `json:"invoice_number"`
	Total         int64           `json:"total"`
	Lines         int             `json:"lines"`
	Status        StatementStatus `json:"status"`
	IssuedAt      time.Time       `json:"issued_at"`
	// DueAt follows the buyer's payment terms (tier or Settings).
	DueAt  time.Time `json:"due_at"`
	PaidAt time.Time `json:"paid_at,omitzero"`
	// Card charges: when the saved card was last charged, how many times,
	// and why the last one failed.
	ChargedAt     time.Time `json:"charged_at,omitzero"`
	ChargeTries   int       `json:"charge_tries,omitempty"`
	ChargeFailure string    `json:"charge_failure,omitempty"`
	// FailedPayment is the payment of the last failure (failures are
	// reported once per payment).
	FailedPayment string    `json:"failed_payment,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	Version       int       `json:"version"`
}

// TransferStatus is where a change of partner stands.
type TransferStatus string

const (
	// TransferRequested: waiting for the customer's consent.
	TransferRequested TransferStatus = "requested"
	// TransferScheduled: consented; it happens at EffectiveAt.
	TransferScheduled TransferStatus = "scheduled"
	// TransferDisputed: the old partner raised a dispute; staff decide.
	TransferDisputed  TransferStatus = "disputed"
	TransferCompleted TransferStatus = "completed"
	TransferDeclined  TransferStatus = "declined"
	TransferCanceled  TransferStatus = "canceled"
)

// Transfer moves a customer from one partner (or direct billing, "") to
// another (or to direct billing, ""). The customer consents; the old
// partner is told and can dispute but not block it; it takes effect at the
// next renewal, or at once when staff allow it (the current period is
// then split between the two partners).
type Transfer struct {
	ID            string         `json:"id"`
	TenantID      string         `json:"tenant_id"`
	CustomerLabel string         `json:"customer_label,omitempty"`
	FromPartnerID string         `json:"from_partner_id,omitempty"`
	ToPartnerID   string         `json:"to_partner_id,omitempty"`
	Status        TransferStatus `json:"status"`
	// RequestedBy is "customer", "partner" (the new one) or "staff".
	RequestedBy string `json:"requested_by"`
	Requester   string `json:"requester,omitempty"`
	Immediate   bool   `json:"immediate,omitempty"`
	// EffectiveAt is set on consent: the subscription's period end, or now.
	EffectiveAt time.Time `json:"effective_at,omitzero"`
	ConsentBy   string    `json:"consent_by,omitempty"`
	ConsentAt   time.Time `json:"consent_at,omitzero"`
	Dispute     string    `json:"dispute,omitempty"`
	DisputedAt  time.Time `json:"disputed_at,omitzero"`
	Resolution  string    `json:"resolution,omitempty"`
	CompletedAt time.Time `json:"completed_at,omitzero"`
	Note        string    `json:"note,omitempty"`
	Log         []LogLine `json:"log,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	Version     int       `json:"version"`
}

// Open reports whether the transfer can still happen.
func (t *Transfer) Open() bool {
	return t.Status == TransferRequested || t.Status == TransferScheduled || t.Status == TransferDisputed
}

// AccessStatus is where a delegated access grant stands.
type AccessStatus string

const (
	AccessRequested AccessStatus = "requested"
	AccessActive    AccessStatus = "active"
	AccessDeclined  AccessStatus = "declined"
	AccessRevoked   AccessStatus = "revoked"
	AccessExpired   AccessStatus = "expired"
)

// AccessGrant is a partner's delegated admin access to a customer's panel
// (GDAP-style): a role, for a number of days, approved by the customer and
// revocable at any time. It ends by itself at ExpiresAt, and when the
// customer changes partner or the partner is terminated.
type AccessGrant struct {
	ID        string       `json:"id"`
	PartnerID string       `json:"partner_id"`
	TenantID  string       `json:"tenant_id"`
	Role      string       `json:"role"`
	Days      int          `json:"days"`
	Note      string       `json:"note,omitempty"`
	Status    AccessStatus `json:"status"`
	// RequestedBy and ApprovedBy are users (partner side, customer side).
	RequestedBy string    `json:"requested_by,omitempty"`
	ApprovedBy  string    `json:"approved_by,omitempty"`
	ApprovedAt  time.Time `json:"approved_at,omitzero"`
	ExpiresAt   time.Time `json:"expires_at,omitzero"`
	EndedBy     string    `json:"ended_by,omitempty"`
	EndedAt     time.Time `json:"ended_at,omitzero"`
	EndReason   string    `json:"end_reason,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	Version     int       `json:"version"`
}

// Live reports whether the grant gives access at t.
func (g *AccessGrant) Live(t time.Time) bool {
	return g.Status == AccessActive && t.Before(g.ExpiresAt)
}

// Brand is a partner's white-label brand: shown to its customers (their
// panel, emails and the partner's own invoices) and in its own panel, on
// its verified custom domain or by tenant.
type Brand struct {
	Name    string `json:"name"`
	Tagline string `json:"tagline,omitempty"`
	// Images are an address (LogoURL ...) or a file uploaded to the brand
	// disk (LogoPath ...; Options.BrandDisk); an address wins.
	LogoURL      string `json:"logo_url,omitempty"`
	LogoDarkURL  string `json:"logo_dark_url,omitempty"`
	FaviconURL   string `json:"favicon_url,omitempty"`
	LogoPath     string `json:"logo_path,omitempty"`
	LogoDarkPath string `json:"logo_dark_path,omitempty"`
	FaviconPath  string `json:"favicon_path,omitempty"`
	PrimaryColor string `json:"primary_color,omitempty"`
	AccentColor  string `json:"accent_color,omitempty"`
	FontFamily   string `json:"font_family,omitempty"`
	SupportEmail string `json:"support_email,omitempty"`
	SupportPhone string `json:"support_phone,omitempty"`
	// EmailFromName and EmailFromAddress send its customers' emails (the
	// app's mailer must be allowed to send for the domain).
	EmailFromName    string `json:"email_from_name,omitempty"`
	EmailFromAddress string `json:"email_from_address,omitempty"`
	// InvoiceFooter is printed on the invoices the partner issues.
	InvoiceFooter string `json:"invoice_footer,omitempty"`
	HidePoweredBy bool   `json:"hide_powered_by,omitempty"`
	// Domain is the partner's custom domain (portal.partner.com), used once
	// the DNS TXT record proves it owns it (VerifyDomain).
	Domain           string    `json:"domain,omitempty"`
	DomainToken      string    `json:"domain_token,omitempty"`
	DomainVerifiedAt time.Time `json:"domain_verified_at,omitzero"`
	// DomainServedAt is when the hosting (Options.Domains) started serving
	// the domain; DomainError why it couldn't, retried by RunDue.
	DomainServedAt time.Time `json:"domain_served_at,omitzero"`
	DomainError    string    `json:"domain_error,omitempty"`
	DomainTriedAt  time.Time `json:"domain_tried_at,omitzero"`
	// Blocked is set by staff (a brand that breaks the rules); BlockReason
	// says why.
	Blocked     bool      `json:"blocked,omitempty"`
	BlockReason string    `json:"block_reason,omitempty"`
	UpdatedAt   time.Time `json:"updated_at,omitzero"`
}

// Payout is money paid to a partner: recorded by hand (RecordPayout, a
// bank transfer staff made), or sent through a golaravel payout driver in
// a batch (CreatePayoutBatches). Its amount comes off the payable balance.
type Payout struct {
	ID        string `json:"id"`
	PartnerID string `json:"partner_id"`
	Amount    int64  `json:"amount"`
	Currency  string `json:"currency"`
	// Method is "bank_transfer", "cheque" ... for recorded payouts, or the
	// payout driver ("stripe", "paypal", "manual_payout").
	Method    string `json:"method"`
	Reference string `json:"reference,omitempty"`
	Note      string `json:"note,omitempty"`
	By        string `json:"by,omitempty"`
	LedgerTx  string `json:"ledger_tx,omitempty"`
	// Sent payouts: the golaravel payout and batch, its status (pending,
	// processing, paid, failed, canceled, returned) and why it failed.
	PaymentPayoutID string `json:"payment_payout_id,omitempty"`
	BatchID         string `json:"batch_id,omitempty"`
	GatewayID       string `json:"gateway_id,omitempty"`
	Status          string `json:"status,omitempty"`
	Failure         string `json:"failure,omitempty"`
	// State is where the money is in the ledger: "reserved" (in transit),
	// "released" (back in the payable balance), "paid" or "returned"; Seq
	// counts the moves, for idempotent postings.
	State     string    `json:"state,omitempty"`
	Seq       int       `json:"seq,omitempty"`
	PaidAt    time.Time `json:"paid_at,omitzero"`
	CreatedAt time.Time `json:"created_at"`
	Version   int       `json:"version"`
}

// Done reports whether the money reached the partner.
func (p *Payout) Done() bool { return p.PaymentPayoutID == "" || p.Status == "paid" }

// Event is the payload of partner events.
type Event struct {
	Partner     *Partner
	From        Status
	Reason      string
	Commission  *Commission
	Attribution *Attribution
	Acceptance  *Acceptance
	Agreement   *Agreement
	Invite      *Invite
	// CustomerInvite is set on the customer invitation events.
	CustomerInvite *CustomerInvite
	// Subscription is set on EventOrder.
	Subscription *saas.Subscription
	// Statement is set on the statement events.
	Statement *Statement
	// InvoiceID is set on EventCustomerInvoiced.
	InvoiceID string
	// Payout is set on the payout events.
	Payout *Payout
	// Transfer and Access are set on their events.
	Transfer *Transfer
	Access   *AccessGrant
	// Link is set on EventInvited: the invitation link to email.
	Link string
	// Tier, EffectiveAt and Partners are set on EventTierRatesChanged: the
	// tier, when its new rates (Tier.Pending) apply, and the partners on
	// it that follow its rates.
	Tier        *Tier
	EffectiveAt time.Time
	Partners    []*Partner
	// PriceChange is set on EventPriceChanged.
	PriceChange *PriceChange
	// Reminder is set on the reminder events.
	Reminder *Reminder
}

// Events fired on Options.Events. Every status change fires
// EventPartnerUpdated and "partners.partner." + the new status.
const (
	EventPartnerUpdated    = "partners.partner.updated"
	EventInvited           = "partners.invited"
	EventTierChanged       = "partners.tier.changed"
	EventTierRatesChanged  = "partners.tier.rates_changed"
	EventTierWarning       = "partners.tier.warning"
	EventAgreementAccepted = "partners.agreement.accepted"
	// EventTermsProposed: a partner must accept an agreement for changed
	// terms (Event.Agreement) by its deadline. Reason "applied" or
	// "withdrawn" on EventPartnerUpdated ends it.
	EventTermsProposed = "partners.terms.proposed"
	// EventPriceChanged: a partner-price reseller's price change reaches a
	// customer from Event.PriceChange.Starts (fired when the change is
	// made, once per customer, for the app to email).
	EventPriceChanged = "partners.price.changed"
	// EventFloorRaised: a wholesale amount rose above a reseller's price;
	// the price was raised to it (Event.Reason names the price).
	EventFloorRaised        = "partners.price.floor_raised"
	EventAttributed         = "partners.attribution.created"
	EventAttributionEnded   = "partners.attribution.ended"
	EventAttributionRefused = "partners.attribution.refused"
	EventCommissionCreated  = "partners.commission.created"
	EventCommissionApproved = "partners.commission.approved"
	EventCommissionReversed = "partners.commission.reversed"
	EventPayoutRecorded     = "partners.payout.recorded"
	// EventPayoutUpdated fires when a sent payout changes status
	// (Event.Payout); EventPayoutAccountReady when a partner's payout
	// account becomes active.
	EventPayoutUpdated      = "partners.payout.updated"
	EventPayoutAccountReady = "partners.payout_account.ready"
	// EventBrandUpdated fires when a partner's brand changes;
	// EventDomainVerified when its custom domain is verified.
	EventBrandUpdated   = "partners.brand.updated"
	EventDomainVerified = "partners.brand.domain_verified"
	// EventCustomerInvited fires when a reseller invites a customer
	// (Event.CustomerInvite, Event.Link: the customer's billing page).
	EventCustomerInvited  = "partners.customer.invited"
	EventCustomerAccepted = "partners.customer.accepted"
	EventCustomerDeclined = "partners.customer.declined"
	// EventOrder fires when a reseller orders, changes or cancels a
	// customer's subscription (Event.Reason says what).
	EventOrder = "partners.order"
	// EventStatementIssued fires when a partner's monthly statement is
	// issued; EventStatementPaid when it is paid.
	EventStatementIssued = "partners.statement.issued"
	EventStatementPaid   = "partners.statement.paid"
	// EventCustomersAtRisk fires when a partner suspended for an overdue
	// statement is still suspended after Settings.CustomerGraceDays: staff
	// should move its customers to direct billing (MoveToDirect).
	EventCustomersAtRisk = "partners.customers.at_risk"
	// EventCustomerInvoiced fires when a partner-billed reseller invoices
	// its customer (Event.Link is the pay link).
	EventCustomerInvoiced = "partners.customer.invoiced"
	// EventCardSaved fires when a partner saves a card for its statements;
	// EventStatementChargeFailed when charging it failed (Event.Reason).
	EventCardSaved             = "partners.card.saved"
	EventStatementChargeFailed = "partners.statement.charge_failed"
	// Transfer events (Event.Transfer): requested, scheduled (consented),
	// disputed, completed, declined, canceled.
	EventTransferRequested = "partners.transfer.requested"
	EventTransferScheduled = "partners.transfer.scheduled"
	EventTransferDisputed  = "partners.transfer.disputed"
	EventTransferCompleted = "partners.transfer.completed"
	EventTransferDeclined  = "partners.transfer.declined"
	EventTransferCanceled  = "partners.transfer.canceled"
	// Access events (Event.Access): requested, approved, ended (declined,
	// revoked or expired).
	EventAccessRequested = "partners.access.requested"
	EventAccessApproved  = "partners.access.approved"
	EventAccessEnded     = "partners.access.ended"
	// EventTopUp fires when a prepaid partner's balance is topped up.
	EventTopUp = "partners.prepaid.topped_up"
)
