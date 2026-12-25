package partners_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hmmdlthf/golaravel/pkg/events"

	"github.com/golaravel/gofilament-affiliates/partners"
)

// signed accepts a partner's pending change of terms, if any.
func signed(t *testing.T, m *partners.Manager, p *partners.Partner) *partners.Partner {
	t.Helper()
	if p.Proposal == nil {
		return p
	}
	if _, err := m.Accept(context.Background(), p.ID, p.Proposal.AgreementID, partners.AcceptInfo{UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	return must(m.Partner(context.Background(), p.ID))
}

func TestResignOnChangedTerms(t *testing.T) {
	se := newSetupEnv(t, partners.Rule{Type: partners.Percent, Duration: partners.Lifetime})
	ctx := context.Background()
	m := se.m
	var proposed []partners.Event
	se.ev.Listen(partners.EventTermsProposed, events.Listener(func(p any) error {
		proposed = append(proposed, p.(partners.Event))
		return nil
	}))
	base := must(m.PublishAgreement(ctx, partners.Agreement{Kind: partners.Agent, Title: "Agent terms",
		Body: "{{partner.name}} earns {{terms.setup_rate}} of setup fees and {{terms.monthly_rate}} monthly."}))
	p := se.agent
	must(m.Accept(ctx, p.ID, base.ID, partners.AcceptInfo{UserID: "u1"}))

	// a signed partner's new terms wait for it to accept them
	p = must(m.SetTerms(ctx, p.ID, &partners.Terms{SetupRate: 3500, MonthlyRate: 1800}, "staff"))
	if p.Terms != nil || p.Proposal == nil || p.Proposal.Terms.MonthlyRate != 1800 {
		t.Fatalf("proposal %+v terms %+v", p.Proposal, p.Terms)
	}
	if want := se.clock.now().AddDate(0, 0, 30); !p.Proposal.Deadline.Equal(want) {
		t.Fatalf("deadline %s", p.Proposal.Deadline)
	}
	if len(proposed) != 1 || proposed[0].Agreement == nil || proposed[0].Agreement.ID != p.Proposal.AgreementID {
		t.Fatalf("event %+v", proposed)
	}
	pending := must(m.PendingAgreements(ctx, p.ID))
	if len(pending) != 1 || pending[0].ID != p.Proposal.AgreementID || !pending[0].Required || pending[0].PartnerID != p.ID {
		t.Fatalf("pending %+v", pending)
	}
	if text := m.Render(ctx, pending[0], p); !strings.Contains(text, "35% of setup fees and 18% monthly") {
		t.Fatalf("proposed text: %q", text)
	}
	if r := must(m.RatesAt(ctx, p, se.std.PlanID, se.clock.now())); r.Setup != 4000 {
		t.Fatalf("paid at the new rate before accepting: %+v", r)
	}
	// past the deadline the partner is restricted
	se.clock.add(31 * 24 * 3600e9)
	if why := must(m.Restricted(ctx, p.ID)); why == "" {
		t.Fatal("not restricted after the deadline")
	}
	// accepting applies the terms; the record keeps the new text
	acc := must(m.Accept(ctx, p.ID, p.Proposal.AgreementID, partners.AcceptInfo{UserID: "u1"}))
	if !strings.Contains(acc.Text, "18% monthly") {
		t.Fatalf("acceptance text %q", acc.Text)
	}
	p = must(m.Partner(ctx, p.ID))
	if p.Proposal != nil || p.Terms == nil || p.Terms.MonthlyRate != 1800 || p.Terms.Since.IsZero() {
		t.Fatalf("applied %+v", p.Terms)
	}
	if why := must(m.Restricted(ctx, p.ID)); why != "" || len(must(m.PendingAgreements(ctx, p.ID))) != 0 {
		t.Fatalf("still restricted: %s", why)
	}

	// a withdrawn proposal stops applying
	p = must(m.SetTerms(ctx, p.ID, nil, "staff"))
	if p.Proposal == nil {
		t.Fatal("no proposal for tier terms")
	}
	p = must(m.WithdrawProposal(ctx, p.ID, "staff"))
	if p.Proposal != nil || p.Terms == nil || len(must(m.PendingAgreements(ctx, p.ID))) != 0 {
		t.Fatalf("withdrawn: %+v", p)
	}
	if _, err := m.WithdrawProposal(ctx, p.ID, "staff"); !errors.Is(err, partners.ErrStatus) {
		t.Fatalf("withdraw twice: %v", err)
	}
	// setting what it already signed changes nothing
	if p = must(m.SetTerms(ctx, p.ID, &partners.Terms{SetupRate: 3500, MonthlyRate: 1800}, "staff")); p.Proposal != nil {
		t.Fatal("proposal for unchanged terms")
	}
}

func TestTermsApplyAtOnceBeforeSigning(t *testing.T) {
	se := newSetupEnv(t, partners.Rule{Type: partners.Percent, Duration: partners.Lifetime})
	ctx := context.Background()
	m := se.m
	inv, _ := must2(m.Invite(ctx, partners.Agent, "new@x.test", "", "staff"))
	p := must(m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "New", Email: "new@x.test", Invite: inv.ID}))
	p = must(m.Approve(ctx, p.ID, partners.ApproveRequest{By: "staff"}))
	p = must(m.SetTerms(ctx, p.ID, &partners.Terms{SetupRate: 3500, MonthlyRate: 1800}, "staff"))
	if p.Proposal != nil || p.Terms == nil || p.Terms.MonthlyRate != 1800 {
		t.Fatalf("not applied: %+v", p)
	}
}
