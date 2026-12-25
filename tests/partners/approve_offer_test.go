package partners_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/golaravel/gofilament-affiliates/partners"
)

func TestApplyPageShowsOffer(t *testing.T) {
	e := newEnv(t, partners.Config{Agents: true})
	ctx := context.Background()
	m := e.m
	must(m.SaveTier(ctx, &partners.Tier{Kind: partners.Agent, Key: "agent", Name: "Agent", Rank: 1, CommissionRate: 2000, SetupRate: 4000}))
	e.program(t, partners.Rule{Type: partners.Percent, Duration: partners.Lifetime})
	inv, _ := must2(m.InviteWith(ctx, partners.InviteRequest{Kind: partners.Agent, Email: "pat@agency.test", Name: "Agency",
		By: "Sam", Offer: &partners.Offer{Note: "Looking forward to it"}}))
	serve := func(req *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		e.app.ServeHTTP(rec, req)
		return rec
	}
	rec := serve(httptest.NewRequest("GET", "/partners/apply/agent?invite="+inv.ID, nil))
	body := rec.Body.String()
	for _, want := range []string{"40% of setup fees and 20% of monthly fees", "Looking forward to it", "Sam", "readonly",
		`value="pat@agency.test"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("page lacks %q: %s", want, body)
		}
	}
	// a different email posted with the invitation is ignored
	form := url.Values{"invite": {inv.ID}, "name": {"Agency"}, "email": {"someone@else.test"}}
	req := httptest.NewRequest("POST", "/partners/apply/agent", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if rec := serve(req); rec.Code != http.StatusCreated {
		t.Fatalf("apply: %d %s", rec.Code, rec.Body.String())
	}
	list, _ := must2(m.Partners(ctx, partners.PartnerQuery{Search: "Agency"}))
	if len(list) != 1 || list[0].Email != "pat@agency.test" {
		t.Fatalf("applicant: %+v", list)
	}
}

func TestApplicationsOldestFirst(t *testing.T) {
	e := newEnv(t, partners.Config{Agents: true})
	ctx := context.Background()
	m := e.m
	must(m.UpdateSettings(ctx, func(s *partners.Settings) error {
		s.Join = map[partners.Kind]partners.JoinMode{partners.Agent: partners.JoinOpen}
		return nil
	}))
	for _, n := range []string{"First", "Second", "Third"} {
		must(m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: n, Email: strings.ToLower(n) + "@x.test"}))
		e.clock.add(time.Hour)
	}
	list, _ := must2(m.Partners(ctx, partners.PartnerQuery{Statuses: []partners.Status{partners.Applied}, Oldest: true}))
	if len(list) != 3 || list[0].Name != "First" || list[2].Name != "Third" {
		t.Fatalf("order: %v", names(list))
	}
}

func names(ps []*partners.Partner) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Name)
	}
	return out
}

func TestApproveFromOffer(t *testing.T) {
	e := newEnv(t, partners.Config{Agents: true, Resellers: true})
	ctx := context.Background()
	m := e.m
	must(m.SaveTier(ctx, &partners.Tier{Kind: partners.Reseller, Key: "res", Name: "Res", Rank: 1, Discount: 1500, SetupRate: 3000}))
	gold := must(m.SaveTier(ctx, &partners.Tier{Kind: partners.Reseller, Key: "gold", Name: "Gold", Rank: 2, Discount: 2000, SetupRate: 3000,
		Criteria: []partners.Criterion{{Metric: partners.ActiveCustomers, Min: 50}}}))
	apply := func(email string, offer *partners.Offer) *partners.Partner {
		inv, _ := must2(m.InviteWith(ctx, partners.InviteRequest{Kind: partners.Reseller, Email: email, Offer: offer}))
		return must(m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: email, Email: email, Invite: inv.ID}))
	}

	// a blank approval takes the offer exactly: fixed rates, partner bills
	offer := &partners.Offer{TierID: gold.ID, Terms: &partners.Terms{SetupRate: 5000, MonthlyRate: 2500}, BillingMode: partners.PartnerBills}
	p := must(m.Approve(ctx, apply("a@r.test", offer).ID, partners.ApproveRequest{By: "staff"}))
	if p.TierID != gold.ID || p.Terms == nil || p.Terms.SetupRate != 5000 || p.Terms.MonthlyRate != 2500 ||
		p.Mode() != partners.PartnerBills || len(p.OfferChanges) != 0 || p.Terms.Since.IsZero() {
		t.Fatalf("approved as offered: %+v terms %+v changes %v", p, p.Terms, p.OfferChanges)
	}

	// one change is listed
	p = must(m.Approve(ctx, apply("b@r.test", offer).ID, partners.ApproveRequest{By: "staff",
		Terms: &partners.Terms{SetupRate: 5000, MonthlyRate: 2200}}))
	if !slices.Equal(p.OfferChanges, []string{"Monthly discount: 25% → 22%"}) {
		t.Fatalf("changes %q", p.OfferChanges)
	}
	// moving to tier terms and our billing
	p = must(m.Approve(ctx, apply("c@r.test", offer).ID, partners.ApproveRequest{By: "staff", TermsKind: "tier",
		BillingMode: partners.PlatformBills}))
	if p.Terms != nil || p.Mode() != partners.PlatformBills {
		t.Fatalf("tier terms: %+v", p)
	}
	want := []string{"Terms: fixed rates → tier terms", "Setup fee rate: 50% → 30%", "Monthly discount: 25% → 20%",
		"Billing: you bill your customers → we bill your customers"}
	if !slices.Equal(p.OfferChanges, want) {
		t.Fatalf("changes %q", p.OfferChanges)
	}
	// no invitation: nothing to compare with
	must(m.UpdateSettings(ctx, func(s *partners.Settings) error {
		s.Join = map[partners.Kind]partners.JoinMode{partners.Reseller: partners.JoinOpen}
		return nil
	}))
	open := must(m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: "Open", Email: "o@r.test"}))
	if p := must(m.Approve(ctx, open.ID, partners.ApproveRequest{By: "staff", TierID: gold.ID})); len(p.OfferChanges) != 0 {
		t.Fatalf("changes without an invitation: %q", p.OfferChanges)
	}
}

func TestRejectShare(t *testing.T) {
	e := newEnv(t, partners.Config{Agents: true})
	ctx := context.Background()
	m := e.m
	inv, _ := must2(m.Invite(ctx, partners.Agent, "a@x.test", "", "staff"))
	p := must(m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "A", Email: "a@x.test", Invite: inv.ID}))
	p = must(m.RejectWith(ctx, p.ID, partners.RejectRequest{Reason: "We have an agent in your city", Share: false, By: "staff"}))
	if p.RejectShared || p.RejectReason != "We have an agent in your city" || p.ReapplyAfter.IsZero() {
		t.Fatalf("rejected: %+v", p)
	}
	inv2, _ := must2(m.Invite(ctx, partners.Agent, "b@x.test", "", "staff"))
	p2 := must(m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "B", Email: "b@x.test", Invite: inv2.ID}))
	if p2 = must(m.Reject(ctx, p2.ID, "Not a fit", "staff")); !p2.RejectShared {
		t.Fatal("Reject should share the reason")
	}
}
