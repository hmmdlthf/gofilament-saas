package partners

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// TermsProposal is a change of a partner's terms or billing mode that
// applies when the partner accepts AgreementID.
type TermsProposal struct {
	// Terms are the proposed fixed terms (nil: tier terms).
	Terms       *Terms      `json:"terms,omitempty"`
	BillingMode BillingMode `json:"billing_mode,omitempty"`
	AgreementID string      `json:"agreement_id"`
	Deadline    time.Time   `json:"deadline"`
	By          string      `json:"by,omitempty"`
	At          time.Time   `json:"at"`
}

// changeTerms applies a change of terms or billing mode at once, or, for a
// partner that has accepted an agreement, proposes it: a partner-only
// required copy of its partner agreement, rendered with the new terms, to
// accept within Settings.ResignDays (restricted after that). Accepting it
// applies the change.
func (m *Manager) changeTerms(ctx context.Context, partnerID, by string, apply func(p *Partner) error) (*Partner, error) {
	p, err := m.Partner(ctx, partnerID)
	if err != nil {
		return nil, err
	}
	next := *p
	if p.Proposal != nil { // a new change builds on the pending one
		next.Terms, next.BillingMode = p.Proposal.Terms, p.Proposal.BillingMode
	}
	if err := apply(&next); err != nil {
		return nil, err
	}
	base, err := m.resignBase(ctx, p)
	if err != nil {
		return nil, err
	}
	if base == nil { // nothing signed: the change applies at once
		return m.UpdatePartner(ctx, partnerID, by, func(p *Partner) error {
			p.Proposal = nil
			return apply(p)
		})
	}
	if sameTerms(p.Terms, next.Terms) && p.Mode() == next.Mode() {
		// back to what the partner signed: nothing to accept
		if p.Proposal == nil {
			return p, nil
		}
		return m.WithdrawProposal(ctx, partnerID, by)
	}
	set, err := m.Settings(ctx)
	if err != nil {
		return nil, err
	}
	deadline := m.now().AddDate(0, 0, set.ResignDays)
	a, err := m.PublishAgreement(ctx, Agreement{Kind: p.Kind, Key: base.Key, PartnerID: p.ID, Title: base.Title, Body: base.Body,
		Vars: base.Vars, Required: true, Deadline: deadline, Resign: true, PublishedBy: by})
	if err != nil {
		return nil, err
	}
	prop := &TermsProposal{Terms: next.Terms, BillingMode: next.BillingMode, AgreementID: a.ID, Deadline: deadline, By: by, At: m.now()}
	p, err = change[Partner](ctx, m, kindPartner, partnerID, func(p *Partner) error {
		p.Proposal = prop
		p.log(prop.At, by, "Proposed new terms: to accept by "+deadline.Format("2 Jan 2006"))
		return nil
	})
	if err != nil {
		return nil, err
	}
	m.dispatch(EventTermsProposed, Event{Partner: p, Agreement: a})
	return p, nil
}

// resignBase is the partner agreement a partner re-signs for changed
// terms: its current partner agreement, if it has accepted any agreement;
// nil when changes apply at once.
func (m *Manager) resignBase(ctx context.Context, p *Partner) (*Agreement, error) {
	acc, err := m.Acceptances(ctx, p.ID)
	if err != nil || len(acc) == 0 {
		return nil, err
	}
	cur, err := m.CurrentAgreements(ctx, p)
	if err != nil {
		return nil, err
	}
	for _, a := range cur {
		if a.Key == AgreementKeyPartner && !a.Resign {
			return a, nil
		}
	}
	return nil, nil
}

func sameTerms(a, b *Terms) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.SetupRate == b.SetupRate && a.MonthlyRate == b.MonthlyRate && a.Duration == b.Duration && a.Months == b.Months
}

// WithdrawProposal drops a partner's pending change of terms; its agreement
// no longer applies.
func (m *Manager) WithdrawProposal(ctx context.Context, partnerID, by string) (*Partner, error) {
	p, err := change[Partner](ctx, m, kindPartner, partnerID, func(p *Partner) error {
		if p.Proposal == nil {
			return fmt.Errorf("%w: no change of terms is pending", ErrStatus)
		}
		p.Proposal = nil
		p.log(m.now(), by, "Withdrew the proposed terms")
		return nil
	})
	if err != nil {
		return nil, err
	}
	m.dispatch(EventPartnerUpdated, Event{Partner: p, Reason: "withdrawn"})
	return p, nil
}

// applyProposal applies the pending change when its agreement is accepted.
func (m *Manager) applyProposal(ctx context.Context, partnerID, agreementID, by string) error {
	applied := false
	p, err := change[Partner](ctx, m, kindPartner, partnerID, func(p *Partner) error {
		if p.Proposal == nil || p.Proposal.AgreementID != agreementID {
			return errNoChange
		}
		p.Terms, p.BillingMode = p.Proposal.Terms, p.Proposal.BillingMode
		if p.Terms != nil {
			p.Terms.Since = m.now()
		}
		p.Proposal, applied = nil, true
		p.log(m.now(), by, "New terms apply")
		return nil
	})
	if errors.Is(err, errNoChange) || (err == nil && !applied) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := m.ensureWholesale(ctx, p); err != nil {
		m.log.Error("partners: wholesale price list", "partner", p.ID, "error", err)
	}
	m.dispatch(EventPartnerUpdated, Event{Partner: p, Reason: "applied"})
	return nil
}

var errNoChange = errors.New("partners: no change")

// proposed is the partner as it would be under its pending change, for
// rendering that change's agreement.
func proposed(p *Partner, a *Agreement) *Partner {
	if a == nil || p.Proposal == nil || p.Proposal.AgreementID != a.ID {
		return p
	}
	c := *p
	c.Terms, c.BillingMode = p.Proposal.Terms, p.Proposal.BillingMode
	return &c
}
