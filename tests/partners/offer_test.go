package partners_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/golaravel/gofilament-affiliates/partners"
)

func TestInviteOffer(t *testing.T) {
	e := newEnv(t, partners.Config{Agents: true, Resellers: true})
	ctx := context.Background()
	m := e.m
	must(m.SaveTier(ctx, &partners.Tier{Kind: partners.Agent, Key: "agent", Name: "Agent", Rank: 1, CommissionRate: 2000, SetupRate: 4000}))
	gold := must(m.SaveTier(ctx, &partners.Tier{Kind: partners.Agent, Key: "gold", Name: "Gold", Rank: 2, CommissionRate: 2500,
		Criteria: []partners.Criterion{{Metric: partners.ActiveCustomers, Min: 50}}}))
	res := must(m.SaveTier(ctx, &partners.Tier{Kind: partners.Reseller, Key: "res", Name: "Res", Rank: 1, Discount: 1500, SetupRate: 3000}))
	e.program(t, partners.Rule{Type: partners.Percent, Duration: partners.Lifetime})

	// tier terms, the kind's lowest tier
	inv, _ := must2(m.InviteWith(ctx, partners.InviteRequest{Kind: partners.Agent, Email: "a@x.test", By: "staff",
		Offer: &partners.Offer{Note: "  Great to meet you  "}}))
	if inv.Offer == nil || inv.Offer.Note != "Great to meet you" || inv.Sends != 1 {
		t.Fatalf("offer %+v", inv.Offer)
	}
	if got := m.OfferText(ctx, partners.Agent, inv.Offer); got != "You'd earn 40% of setup fees and 20% of monthly fees from the customers you refer, on our tier terms." {
		t.Fatalf("tier text: %q", got)
	}
	if got := m.OfferText(ctx, partners.Agent, &partners.Offer{TierID: gold.ID}); got != "You'd earn 25% of monthly fees from the customers you refer, on our tier terms." {
		t.Fatalf("gold text: %q", got)
	}
	// fixed terms
	fixed := &partners.Offer{Terms: &partners.Terms{SetupRate: 5000, MonthlyRate: 1800}}
	if got := m.OfferText(ctx, partners.Agent, fixed); got != "You'd earn 50% of setup fees and 18% of monthly fees from the customers you refer, on fixed terms." {
		t.Fatalf("fixed text: %q", got)
	}
	// resellers: margin, or buying at a discount
	if got := m.OfferText(ctx, partners.Reseller, &partners.Offer{TierID: res.ID}); got != "You'd keep 30% of setup fees and 15% of monthly fees as your margin, on our tier terms. We bill your customers." {
		t.Fatalf("reseller text: %q", got)
	}
	if got := m.OfferText(ctx, partners.Reseller, &partners.Offer{BillingMode: partners.PartnerBills}); got != "You'd buy at 15% off our monthly prices and bill your customers yourself, at your own prices, on our tier terms." {
		t.Fatalf("partner bills text: %q", got)
	}
	// an empty offer is none; bad offers are refused
	inv2, _ := must2(m.InviteWith(ctx, partners.InviteRequest{Kind: partners.Agent, Email: "b@x.test", Offer: &partners.Offer{}}))
	if inv2.Offer != nil {
		t.Fatalf("empty offer kept: %+v", inv2.Offer)
	}
	for name, o := range map[string]*partners.Offer{
		"other kind's tier": {TierID: res.ID},
		"rate over 100%":    {Terms: &partners.Terms{MonthlyRate: 10001}},
		"agent billing":     {BillingMode: partners.PartnerBills},
	} {
		if _, _, err := m.InviteWith(ctx, partners.InviteRequest{Kind: partners.Agent, Email: "c@x.test", Offer: o}); !errors.Is(err, partners.ErrInvalid) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestInviteResendCancel(t *testing.T) {
	e := newEnv(t, partners.Config{Agents: true, Resellers: true})
	ctx := context.Background()
	m := e.m
	must(m.SaveTier(ctx, &partners.Tier{Kind: partners.Agent, Key: "agent", Name: "Agent", Rank: 1, CommissionRate: 2000}))
	inv, link := must2(m.Invite(ctx, partners.Agent, "a@x.test", "A Co", "staff"))
	if s := m.InviteState(ctx, inv); s != partners.InvitationSent {
		t.Fatalf("state %s", s)
	}
	// it expires; a resend keeps the link and makes it work again
	e.clock.add(15 * 24 * time.Hour)
	if s := m.InviteState(ctx, inv); s != partners.InvitationExpired {
		t.Fatalf("state %s", s)
	}
	if _, err := m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "A Co", Email: "a@x.test", Invite: inv.ID}); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("expired invitation accepted: %v", err)
	}
	inv, link2 := must2(m.ResendInvite(ctx, inv.ID, "staff2"))
	if link2 != link || inv.Sends != 2 || inv.ResentBy != "staff2" || m.InviteState(ctx, inv) != partners.InvitationSent {
		t.Fatalf("resend: %+v", inv)
	}
	p := must(m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "A Co", Email: "a@x.test", Invite: inv.ID}))
	inv = must(m.InviteByID(ctx, inv.ID))
	if s := m.InviteState(ctx, inv); s != partners.InvitationApplied {
		t.Fatalf("state %s", s)
	}
	if _, _, err := m.ResendInvite(ctx, inv.ID, "staff"); !errors.Is(err, partners.ErrStatus) {
		t.Fatalf("resent a used invitation: %v", err)
	}
	must(m.Approve(ctx, p.ID, partners.ApproveRequest{By: "staff"}))
	if s := m.InviteState(ctx, inv); s != partners.InvitationApproved {
		t.Fatalf("state %s", s)
	}

	// a canceled invitation never works, even resent
	c, _ := must2(m.Invite(ctx, partners.Agent, "c@x.test", "C Co", "staff"))
	c = must(m.CancelInvite(ctx, c.ID, "staff"))
	if s := m.InviteState(ctx, c); s != partners.InvitationCanceled {
		t.Fatalf("state %s", s)
	}
	if _, err := m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "C Co", Email: "c@x.test", Invite: c.ID}); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("canceled invitation accepted: %v", err)
	}
	if _, _, err := m.ResendInvite(ctx, c.ID, "staff"); !errors.Is(err, partners.ErrStatus) {
		t.Fatalf("resent a canceled invitation: %v", err)
	}
}
