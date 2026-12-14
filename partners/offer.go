package partners

import (
	"context"
	"fmt"
	"net/mail"
	"strings"
)

// Offer is what an invitation offers the partner: the terms (a tier, or
// fixed rates), a reseller's billing mode, an agent's program and a
// personal note. It isn't binding: staff confirm or change it when they
// approve (ApproveRequest).
type Offer struct {
	// TierID is the starting tier; blank is the kind's lowest.
	TierID string `json:"tier_id,omitempty"`
	// Terms are fixed rates outside the tiers; nil is tier terms.
	Terms *Terms `json:"terms,omitempty"`
	// BillingMode of a reseller; blank is PlatformBills.
	BillingMode BillingMode `json:"billing_mode,omitempty"`
	// ProgramID is an agent's commission program; blank is the default.
	ProgramID string `json:"program_id,omitempty"`
	// Note is a personal note for the invitation email and page.
	Note string `json:"note,omitempty"`
}

// InviteRequest is an invitation with its offer.
type InviteRequest struct {
	Kind  Kind
	Email string
	Name  string
	By    string
	Offer *Offer
	// ParentID is the distributor inviting a reseller of its own.
	ParentID string
}

// InviteState is where an invitation is.
type InviteState string

// Invitation states.
const (
	InvitationSent     InviteState = "sent"
	InvitationApplied  InviteState = "applied"
	InvitationApproved InviteState = "approved"
	InvitationRejected InviteState = "rejected"
	InvitationExpired  InviteState = "expired"
	InvitationCanceled InviteState = "canceled"
)

// Label is the state for people.
func (s InviteState) Label() string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(string(s[:1])) + string(s[1:])
}

// InviteWith creates an invitation with an offer and fires EventInvited
// with its link, for the app to email.
func (m *Manager) InviteWith(ctx context.Context, req InviteRequest) (*Invite, string, error) {
	if !m.Enabled(req.Kind) {
		return nil, "", fmt.Errorf("%w: %s partners", ErrDisabled, req.Kind)
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if _, err := mail.ParseAddress(email); err != nil {
		return nil, "", fmt.Errorf("%w: a valid email is required", ErrInvalid)
	}
	offer, err := m.cleanOffer(ctx, req.Kind, req.Offer)
	if err != nil {
		return nil, "", err
	}
	now := m.now()
	i := &Invite{ID: newID("inv"), Kind: req.Kind, Email: email, Name: strings.TrimSpace(req.Name), By: req.By,
		Offer: offer, ParentID: req.ParentID, ExpiresAt: now.Add(m.inviteTTL), Sends: 1, CreatedAt: now}
	if err := m.create(ctx, i); err != nil {
		return nil, "", err
	}
	link := m.InviteLink(i)
	m.dispatch(EventInvited, Event{Invite: i, Link: link})
	return i, link, nil
}

// cleanOffer checks an offer for a kind; an empty one is nil.
func (m *Manager) cleanOffer(ctx context.Context, kind Kind, o *Offer) (*Offer, error) {
	if o == nil {
		return nil, nil
	}
	c := *o
	c.Note = strings.TrimSpace(c.Note)
	if c.TierID != "" {
		if t, err := m.Tier(ctx, c.TierID); err != nil || t.Kind != kind {
			return nil, fmt.Errorf("%w: tier %q is not a %s tier", ErrInvalid, c.TierID, kind)
		}
	}
	if c.Terms != nil {
		if !validRate(c.Terms.SetupRate) || !validRate(c.Terms.MonthlyRate) {
			return nil, fmt.Errorf("%w: rates are between 0%% and 100%%", ErrInvalid)
		}
		t := *c.Terms
		c.Terms = &t
	}
	switch c.BillingMode {
	case "":
	case PlatformBills, PartnerBills, PartnerPrice:
		if kind == Agent {
			return nil, fmt.Errorf("%w: agents have no billing mode", ErrInvalid)
		}
	default:
		return nil, fmt.Errorf("%w: billing mode %q", ErrInvalid, c.BillingMode)
	}
	if c.ProgramID != "" {
		if kind != Agent {
			return nil, fmt.Errorf("%w: only agents have a commission program", ErrInvalid)
		}
		if _, err := m.Program(ctx, c.ProgramID); err != nil {
			return nil, fmt.Errorf("%w: program %q", ErrInvalid, c.ProgramID)
		}
	}
	if c == (Offer{}) {
		return nil, nil
	}
	return &c, nil
}

// ResendInvite sends an unused invitation again with a new expiry; its
// link stays the same.
func (m *Manager) ResendInvite(ctx context.Context, id, by string) (*Invite, string, error) {
	i, err := change[Invite](ctx, m, kindInvite, id, func(i *Invite) error {
		if !i.CanceledAt.IsZero() {
			return fmt.Errorf("%w: the invitation was canceled", ErrStatus)
		}
		if !i.UsedAt.IsZero() {
			return fmt.Errorf("%w: the invitation was used", ErrStatus)
		}
		now := m.now()
		i.ExpiresAt, i.ResentAt, i.ResentBy = now.Add(m.inviteTTL), now, by
		i.Sends++
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	link := m.InviteLink(i)
	m.dispatch(EventInvited, Event{Invite: i, Link: link, Reason: "resent"})
	return i, link, nil
}

// CancelInvite withdraws an unused invitation: its link stops working.
func (m *Manager) CancelInvite(ctx context.Context, id, by string) (*Invite, error) {
	return change[Invite](ctx, m, kindInvite, id, func(i *Invite) error {
		if !i.UsedAt.IsZero() {
			return fmt.Errorf("%w: the invitation was used", ErrStatus)
		}
		if i.CanceledAt.IsZero() {
			i.CanceledAt, i.CanceledBy = m.now(), by
		}
		return nil
	})
}

// InviteState is where an invitation is: sent, applied, approved,
// rejected, expired or canceled.
func (m *Manager) InviteState(ctx context.Context, i *Invite) InviteState {
	switch {
	case !i.CanceledAt.IsZero():
		return InvitationCanceled
	case !i.UsedAt.IsZero():
		p, err := m.Partner(ctx, i.PartnerID)
		if err != nil {
			return InvitationApplied
		}
		switch p.Status {
		case Applied, UnderReview:
			return InvitationApplied
		case Rejected:
			return InvitationRejected
		}
		return InvitationApproved
	case m.now().After(i.ExpiresAt):
		return InvitationExpired
	}
	return InvitationSent
}

// OfferRates are the rates an offer gives: what a partner approved as
// offered would earn on a plan with no rule of its own.
func (m *Manager) OfferRates(ctx context.Context, kind Kind, o *Offer) Rates {
	p := &Partner{Kind: kind}
	if o != nil {
		p.TierID, p.ProgramID, p.Terms, p.BillingMode = o.TierID, o.ProgramID, o.Terms, o.BillingMode
	}
	if p.TierID == "" {
		if t, err := m.lowestTier(ctx, kind); err == nil {
			p.TierID = t.ID
		}
	}
	var prog *Program
	if kind == Agent {
		prog, _ = m.programOf(ctx, p)
	}
	r, _ := m.ratesFor(ctx, p, prog, "", m.now())
	return r
}

// OfferText says an offer in plain words, for the invitation email and the
// application page: "You'd earn 40% of setup fees and 20% of monthly fees
// on our tier terms."
func (m *Manager) OfferText(ctx context.Context, kind Kind, o *Offer) string {
	r := m.OfferRates(ctx, kind, o)
	on := "on our tier terms"
	switch {
	case o != nil && o.Terms != nil:
		on = "on fixed terms"
	case r.Source == SourceRule:
		on = "under our program"
	}
	both := func(verb, what string) string {
		if r.Setup > 0 {
			return fmt.Sprintf("%s %s of setup fees and %s of monthly fees%s %s.", verb, pct(r.Setup), pct(r.Monthly), what, on)
		}
		return fmt.Sprintf("%s %s of monthly fees%s %s.", verb, pct(r.Monthly), what, on)
	}
	mode := PlatformBills
	if o != nil && o.BillingMode != "" {
		mode = o.BillingMode
	}
	switch {
	case kind == Agent && r.Flat:
		return "You'd earn a fixed amount for each paying customer you refer " + on + "."
	case kind == Agent:
		return both("You'd earn", " from the customers you refer,")
	case kind == Reseller && mode == PlatformBills:
		return both("You'd keep", " as your margin,") + " We bill your customers."
	case kind == Reseller && mode == PartnerPrice:
		return "You'd set your own setup fee and monthly prices. We bill and collect from your customers, keep a fixed " +
			"wholesale amount each month and pay you the rest, the whole setup fee included."
	case kind == Reseller:
		return fmt.Sprintf("You'd buy at %s off our monthly prices and bill your customers yourself, at your own prices, %s.",
			pct(r.Monthly), on)
	}
	return fmt.Sprintf("You'd buy at %s off our monthly prices and supply your own resellers %s.", pct(r.Monthly), on)
}

// TermsText says an offer's terms for staff, in the third person: "30% of
// monthly fees and 40% of setup fees as commission, tier terms".
func (m *Manager) TermsText(ctx context.Context, kind Kind, o *Offer) string {
	r := m.OfferRates(ctx, kind, o)
	on := "tier terms"
	switch {
	case o != nil && o.Terms != nil:
		on = "fixed terms"
	case r.Source == SourceRule:
		on = "program rules"
	}
	rates := func(as string) string {
		if r.Setup > 0 {
			return fmt.Sprintf("%s of monthly fees and %s of setup fees %s, %s", pct(r.Monthly), pct(r.Setup), as, on)
		}
		return fmt.Sprintf("%s of monthly fees %s, %s", pct(r.Monthly), as, on)
	}
	mode := PlatformBills
	if o != nil && o.BillingMode != "" {
		mode = o.BillingMode
	}
	switch {
	case kind == Agent && r.Flat:
		return "a fixed amount per paying customer, " + on
	case kind == Agent:
		return rates("as commission")
	case kind == Reseller && mode == PlatformBills:
		return rates("as margin") + "; we bill its customers"
	case kind == Reseller && mode == PartnerPrice:
		return "sets its own prices; we bill its customers and keep a wholesale amount"
	case kind == Reseller:
		return fmt.Sprintf("buys at %s off and bills its customers itself, %s", pct(r.Monthly), on)
	}
	return fmt.Sprintf("buys at %s off and supplies its own resellers, %s", pct(r.Monthly), on)
}

// offerChanges lists what an approval changed from the offer, in words.
func (m *Manager) offerChanges(ctx context.Context, kind Kind, offer, got *Offer) []string {
	before, after := m.OfferRates(ctx, kind, offer), m.OfferRates(ctx, kind, got)
	var out []string
	tierName := func(id string) string {
		if t, err := m.Tier(ctx, id); err == nil {
			return t.Name
		}
		return "–"
	}
	termsOf := func(o *Offer) string {
		if o != nil && o.Terms != nil {
			return "fixed rates"
		}
		return "tier terms"
	}
	if a, b := termsOf(offer), termsOf(got); a != b {
		out = append(out, "Terms: "+a+" → "+b)
	}
	if before.TierID != after.TierID {
		out = append(out, "Tier: "+tierName(before.TierID)+" → "+tierName(after.TierID))
	}
	if before.Setup != after.Setup {
		out = append(out, "Setup fee rate: "+pct(before.Setup)+" → "+pct(after.Setup))
	}
	monthly := "Monthly rate"
	if kind != Agent {
		monthly = "Monthly discount"
	}
	if before.Monthly != after.Monthly {
		out = append(out, monthly+": "+pct(before.Monthly)+" → "+pct(after.Monthly))
	}
	mode := func(o *Offer) BillingMode {
		if o == nil || o.BillingMode == "" {
			return PlatformBills
		}
		return o.BillingMode
	}
	if kind == Reseller && mode(offer) != mode(got) {
		words := map[BillingMode]string{PlatformBills: "we bill your customers", PartnerBills: "you bill your customers",
			PartnerPrice: "we bill your customers at your prices"}
		out = append(out, "Billing: "+words[mode(offer)]+" → "+words[mode(got)])
	}
	return out
}
