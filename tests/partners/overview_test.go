package partners_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/golaravel/gofilament-affiliates/partners"
)

func TestFunnel(t *testing.T) {
	e := newEnv(t, partners.Config{Agents: true, Resellers: true})
	ctx := context.Background()
	start := e.clock.now()
	inv, _ := must2(e.m.Invite(ctx, partners.Agent, "a@funnel.test", "A", "sam"))
	must(e.m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "A", Email: "a@funnel.test", Invite: inv.ID}))
	e.activeAgent(t, "B", "b@funnel.test")
	f := must(e.m.Funnel(ctx, start))
	if len(f) != 2 || f[0].Kind != partners.Reseller && f[1].Kind != partners.Reseller {
		t.Fatalf("kinds %+v", f)
	}
	var agents partners.Funnel
	for _, x := range f {
		if x.Kind == partners.Agent {
			agents = x
		}
	}
	if agents.Invited != 1 || agents.Applied != 2 || agents.Approved != 1 || agents.Active != 1 {
		t.Fatalf("agents %+v", agents)
	}
	if f := must(e.m.Funnel(ctx, e.clock.now().Add(time.Hour))); f[0].Applied+f[1].Applied != 0 {
		t.Fatalf("since later: %+v", f)
	}
}

func TestNeedsAttention(t *testing.T) {
	e := newEnv(t, partners.Config{Agents: true})
	ctx := context.Background()
	open(t, e.m, partners.Agent)
	must(e.m.PublishAgreement(ctx, partners.Agreement{Kind: partners.Agent, Title: "Agent agreement", Body: "x"}))
	active := e.activeAgent(t, "Active", "a@att.test")
	stalled := must(e.m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "Stalled", Email: "s@att.test", Country: "us"}))
	must(e.m.Approve(ctx, stalled.ID, partners.ApproveRequest{By: "staff"}))
	waiting := must(e.m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "Waiting", Email: "w@att.test", Country: "us"}))
	must(e.m.PublishAgreement(ctx, partners.Agreement{Kind: partners.Agent, Key: "dpa", Title: "Data processing", Body: "x",
		Required: true, Deadline: e.clock.now().Add(5 * day)}))
	if list := must(e.m.NeedsAttention(ctx)); len(list) != 0 {
		t.Fatalf("at once: %+v", list)
	}
	e.clock.add(15 * day)
	inv, _ := must2(e.m.Invite(ctx, partners.Agent, "i@att.test", "Invitee", "sam"))
	e.clock.add(13 * day)
	got := map[string]string{}
	for _, a := range must(e.m.NeedsAttention(ctx)) {
		got[a.What+" "+a.Name] = a.Text
	}
	for _, want := range []string{"application Waiting", "onboarding Stalled", "invitation Invitee", "agreement Active"} {
		if _, ok := got[want]; !ok {
			t.Fatalf("missing %q in %v", want, got)
		}
	}
	if !strings.Contains(got["agreement Active"], "Data processing") {
		t.Fatalf("agreement text %q", got["agreement Active"])
	}
	_, _, _ = active, waiting, inv
}

func TestTimeline(t *testing.T) {
	e := newEnv(t, partners.Config{Agents: true})
	ctx := context.Background()
	open(t, e.m, partners.Agent)
	must(e.m.PublishAgreement(ctx, partners.Agreement{Kind: partners.Agent, Title: "Agent agreement", Body: "x"}))
	inv, _ := must2(e.m.InviteWith(ctx, partners.InviteRequest{Kind: partners.Agent, Email: "t@time.test", Name: "Time", By: "Sam",
		Offer: &partners.Offer{Terms: &partners.Terms{SetupRate: 3000, MonthlyRate: 1500}}}))
	e.clock.add(day)
	p := must(e.m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "Time", Email: "t@time.test", Invite: inv.ID, Country: "us"}))
	e.clock.add(day)
	p = must(e.m.Approve(ctx, p.ID, partners.ApproveRequest{By: "staff"}))
	e.clock.add(day)
	p = must(e.m.UpdatePartner(ctx, p.ID, "agent", func(p *partners.Partner) error { p.Address = "1 Main St"; return nil }))
	cur := must(e.m.CurrentAgreements(ctx, p))
	must(e.m.Accept(ctx, p.ID, cur[0].ID, partners.AcceptInfo{UserID: "u1"}))
	e.clock.add(day)
	must(e.m.CompleteStep(ctx, p.ID, partners.StepPayoutAccount, true, "staff"))
	tl := must(e.m.Timeline(ctx, p.ID))
	var texts []string
	for _, x := range tl {
		texts = append(texts, x.Text)
	}
	joined := strings.Join(texts, " | ")
	for _, want := range []string{"Invited: ", "15% of monthly fees", "Applied", "Approved", "Approved as offered", "Accepted Agent agreement (version 1)", "Done: ", "Active"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("timeline lacks %q: %s", want, joined)
		}
	}
	if tl[0].By != "Sam" || !strings.HasPrefix(tl[0].Text, "Invited") || tl[len(tl)-1].Text != "Active" {
		t.Fatalf("order: %+v", tl)
	}
	for i := 1; i < len(tl); i++ {
		if tl[i].At.Before(tl[i-1].At) {
			t.Fatalf("not in order: %+v", tl)
		}
	}
}
