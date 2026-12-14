package partners

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/golaravel/golaravel/pkg/payment"
)

// Funnel counts one kind's partners at each stage of joining since a
// date: invitations sent, applications, approvals and activations.
type Funnel struct {
	Kind     Kind `json:"kind"`
	Invited  int  `json:"invited"`
	Applied  int  `json:"applied"`
	Approved int  `json:"approved"`
	Active   int  `json:"active"`
}

// Funnel returns the funnel of each enabled kind since a date.
func (m *Manager) Funnel(ctx context.Context, since time.Time) ([]Funnel, error) {
	by := map[Kind]*Funnel{}
	var out []Funnel
	for _, k := range m.EnabledKinds() {
		by[k] = &Funnel{Kind: k}
	}
	for page := 1; ; page++ {
		list, _, err := m.Invites(ctx, Filter{Page: page, PerPage: 200})
		if err != nil {
			return nil, err
		}
		for _, i := range list {
			if f := by[i.Kind]; f != nil && !i.CreatedAt.Before(since) {
				f.Invited++
			}
		}
		if len(list) < 200 {
			break
		}
	}
	err := m.eachPartner(ctx, nil, func(p *Partner) error {
		f := by[p.Kind]
		if f == nil {
			return nil
		}
		if !p.AppliedAt.Before(since) {
			f.Applied++
		}
		if !p.ApprovedAt.IsZero() && !p.ApprovedAt.Before(since) {
			f.Approved++
		}
		if !p.ActivatedAt.IsZero() && !p.ActivatedAt.Before(since) {
			f.Active++
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, k := range m.EnabledKinds() {
		out = append(out, *by[k])
	}
	return out, nil
}

// What needs attention.
const (
	AttentionApplication = "application" // waiting for review too long
	AttentionOnboarding  = "onboarding"  // onboarding stalled
	AttentionInvitation  = "invitation"  // unused and expiring soon
	AttentionAgreement   = "agreement"   // a required agreement past its deadline
	AttentionBalance     = "balance"     // a negative partner balance
)

// Attention is one thing for the partner team to look at.
type Attention struct {
	What      string    `json:"what"`
	PartnerID string    `json:"partner_id,omitempty"`
	InviteID  string    `json:"invite_id,omitempty"`
	Name      string    `json:"name"`
	Text      string    `json:"text"`
	Since     time.Time `json:"since"`
}

// NeedsAttention lists what the partner team should look at, oldest
// first: applications waiting past the review reminder, onboarding
// stalled past the staff reminder, invitations expiring within two days,
// required agreements past their deadline and negative balances.
func (m *Manager) NeedsAttention(ctx context.Context) ([]Attention, error) {
	set, err := m.Settings(ctx)
	if err != nil {
		return nil, err
	}
	r, now := set.Reminders, m.now()
	var out []Attention
	for page := 1; ; page++ {
		list, _, err := m.Invites(ctx, Filter{Page: page, PerPage: 200})
		if err != nil {
			return nil, err
		}
		for _, i := range list {
			if i.CanceledAt.IsZero() && i.UsedAt.IsZero() && now.Before(i.ExpiresAt) && i.ExpiresAt.Sub(now) <= 2*day {
				out = append(out, Attention{What: AttentionInvitation, InviteID: i.ID, Name: firstOf(i.Name, i.Email),
					Text: "Unused, expires " + i.ExpiresAt.Format("2 Jan 15:04"), Since: i.CreatedAt})
			}
		}
		if len(list) < 200 {
			break
		}
	}
	err = m.eachPartner(ctx, []Status{Applied, UnderReview, Onboarding, Active, Suspended}, func(p *Partner) error {
		switch p.Status {
		case Applied, UnderReview:
			if !now.Before(addWorkingDays(p.AppliedAt, r.ReviewWorkingDays)) {
				out = append(out, Attention{What: AttentionApplication, PartnerID: p.ID, Name: p.Name,
					Text: fmt.Sprintf("Waiting %d days", int(now.Sub(p.AppliedAt)/day)), Since: p.AppliedAt})
			}
		case Onboarding:
			if !now.Before(p.ApprovedAt.Add(time.Duration(r.OnboardingStaffDays) * day)) {
				out = append(out, Attention{What: AttentionOnboarding, PartnerID: p.ID, Name: p.Name,
					Text: fmt.Sprintf("Not finished after %d days", int(now.Sub(p.ApprovedAt)/day)), Since: p.ApprovedAt})
			}
		}
		if p.Status != Applied && p.Status != UnderReview {
			if why, err := m.Restricted(ctx, p.ID); err != nil {
				return err
			} else if why != "" {
				out = append(out, Attention{What: AttentionAgreement, PartnerID: p.ID, Name: p.Name, Text: why,
					Since: p.ApprovedAt})
			}
		}
		if m.ledger != nil {
			bals, err := m.Balances(ctx, p.ID)
			if err != nil {
				return err
			}
			for _, b := range bals {
				if b.Payable < 0 {
					out = append(out, Attention{What: AttentionBalance, PartnerID: p.ID, Name: p.Name,
						Text: "Balance " + payment.FormatMoney(b.Payable, b.Currency), Since: p.ApprovedAt})
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Since.Before(out[j].Since) })
	return out, nil
}

// TimelineEntry is one moment in a partner's joining.
type TimelineEntry struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
	By   string    `json:"by,omitempty"`
}

// Timeline is how a partner joined, oldest first: the invitation (who
// sent it, the offer's terms), the application, approval (its terms, or
// what it changed from the offer), each
// onboarding step, the agreements accepted and activation.
func (m *Manager) Timeline(ctx context.Context, partnerID string) ([]TimelineEntry, error) {
	p, err := m.Partner(ctx, partnerID)
	if err != nil {
		return nil, err
	}
	var out []TimelineEntry
	if p.InviteID != "" {
		if i, err := m.InviteByID(ctx, p.InviteID); err == nil {
			text := "Invited"
			if offer := m.TermsText(ctx, i.Kind, i.Offer); offer != "" {
				text += ": " + offer
			}
			out = append(out, TimelineEntry{At: i.CreatedAt, Text: text, By: i.By})
		}
	}
	out = append(out, TimelineEntry{At: p.AppliedAt, Text: "Applied"})
	if !p.ApprovedAt.IsZero() {
		text := "Approved"
		switch {
		case len(p.OfferChanges) > 0:
			text += " with changes to the offer: " + strings.Join(p.OfferChanges, "; ")
		case p.InviteID != "":
			text += " as offered"
		default:
			if terms := m.TermsText(ctx, p.Kind, &Offer{TierID: p.TierID, Terms: p.Terms, BillingMode: p.BillingMode,
				ProgramID: p.ProgramID}); terms != "" {
				text += ": " + terms
			}
		}
		out = append(out, TimelineEntry{At: p.ApprovedAt, Text: text})
	}
	if set, err := m.Settings(ctx); err == nil {
		if steps, err := m.checklist(ctx, p, set); err == nil {
			for _, s := range steps {
				if s.Done && !s.DoneAt.IsZero() && s.Key != StepAgreement {
					out = append(out, TimelineEntry{At: s.DoneAt, Text: "Done: " + s.Label})
				}
			}
		}
	}
	if acc, err := m.Acceptances(ctx, p.ID); err == nil {
		for _, a := range acc {
			out = append(out, TimelineEntry{At: a.AcceptedAt, Text: fmt.Sprintf("Accepted %s (version %d)", a.Title, a.VersionNo),
				By: firstOf(a.UserName, a.UserID)})
		}
	}
	if !p.ActivatedAt.IsZero() {
		out = append(out, TimelineEntry{At: p.ActivatedAt, Text: "Active"})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out, nil
}

func firstOf(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
