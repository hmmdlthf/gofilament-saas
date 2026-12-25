package partnerpanels_test

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/golaravel/gofilament-affiliates/partners"
)

func TestOverviewScreens(t *testing.T) {
	a := newPartnerApp(t)
	ctx := context.Background()
	m := a.m
	a.ok(t, "central", "", "POST", "partner-agreements", map[string]any{"kind": "agent", "key": "partner", "title": "Terms", "body": "x"})
	a.ok(t, "central", "", "PUT", "partner-settings/settings", map[string]any{"join_agent": "open",
		"remind_onboarding": "2, 5", "remind_review": "1", "remind_agreement": "3"})
	set, _ := m.Settings(ctx)
	if r := set.Reminders; len(r.OnboardingDays) != 2 || r.OnboardingDays[1] != 5 || r.ReviewWorkingDays != 1 ||
		len(r.AgreementDays) != 1 || r.InviteUnusedDays != 3 {
		t.Fatalf("reminders %+v", r)
	}
	if code, _ := a.call(t, "central", "", "PUT", "partner-settings/settings", map[string]any{"remind_onboarding": "soon"}); code == 200 {
		t.Fatal("bad days accepted")
	}
	if _, view := a.call(t, "central", "", "GET", "partner-settings/settings", nil); !strings.Contains(view, `"remind_onboarding":"2, 5"`) {
		t.Fatalf("settings view: %s", view)
	}
	// an invited applicant: the funnel and its timeline
	inv, _, _ := m.Invite(ctx, partners.Agent, "pat@agency.test", "Agency", "Sam")
	p, err := m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "Agency", Email: "pat@agency.test", Invite: inv.ID, Country: "us"})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "http://example.com/central/api/widgets", nil)
	req.Header.Set("Authorization", "Bearer t")
	rec := httptest.NewRecorder()
	a.app.ServeHTTP(rec, req)
	w := rec.Body.String()
	if !strings.Contains(w, "Partner funnel") || !strings.Contains(w, "Needs attention") || !strings.Contains(w, `"invited":1`) {
		t.Fatalf("dashboard: %s", w)
	}
	if _, view := a.call(t, "central", "", "GET", "partners/"+p.ID, nil); !strings.Contains(view, "Invited") ||
		!strings.Contains(view, "— Sam") || !strings.Contains(view, "Applied") {
		t.Fatalf("timeline: %s", view)
	}
}
