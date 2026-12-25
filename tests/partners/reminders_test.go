package partners_test

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/golaravel/gofilament-affiliates/partners"
)

type sentReminders struct {
	mu   sync.Mutex
	keys []string
	evs  []partners.Event
}

func watchReminders(e *env) *sentReminders {
	w := &sentReminders{}
	for _, n := range []string{partners.EventInviteReminder, partners.EventReviewReminder, partners.EventOnboardingReminder,
		partners.EventAgreementReminder} {
		e.ev.Listen(n, func(p any) error {
			ev := p.(partners.Event)
			w.mu.Lock()
			defer w.mu.Unlock()
			key := ev.Reminder.Key
			if ev.Reminder.Staff {
				key = "staff " + key
			}
			w.keys = append(w.keys, key)
			w.evs = append(w.evs, ev)
			return nil
		})
	}
	return w
}

// run sends the due reminders and returns the keys sent this time.
func (w *sentReminders) run(t *testing.T, e *env) []string {
	t.Helper()
	w.mu.Lock()
	n := len(w.keys)
	w.mu.Unlock()
	must(e.m.RunDue(context.Background()))
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.keys[n:])
}

func (w *sentReminders) last() partners.Event {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.evs[len(w.evs)-1]
}

func TestInviteReminders(t *testing.T) {
	e := newEnv(t, partners.Config{Agents: true, Resellers: true})
	ctx := context.Background()
	w := watchReminders(e)
	inv, _ := must2(e.m.Invite(ctx, partners.Agent, "a@agency.test", "Agency", "sam"))
	canceled, _ := must2(e.m.Invite(ctx, partners.Agent, "c@agency.test", "Canceled", "sam"))
	must(e.m.CancelInvite(ctx, canceled.ID, "sam"))
	if got := w.run(t, e); len(got) != 0 {
		t.Fatalf("sent at once: %v", got)
	}
	e.clock.add(3*day + time.Hour)
	if got := w.run(t, e); !slices.Equal(got, []string{"unused"}) {
		t.Fatalf("day 3: %v", got)
	}
	if ev := w.last(); ev.Invite.ID != inv.ID || ev.Link == "" || !ev.Reminder.Due.Equal(inv.ExpiresAt) {
		t.Fatalf("event %+v", ev)
	}
	if got := w.run(t, e); len(got) != 0 {
		t.Fatalf("sent twice: %v", got)
	}
	// a day before it expires (14 days)
	e.clock.add(10 * day)
	if got := w.run(t, e); !slices.Equal(got, []string{"expiring:" + itoa64(inv.ExpiresAt.Unix())}) {
		t.Fatalf("expiring: %v", got)
	}
	// a resend: a new expiry, so a new "expires tomorrow"; no new "unused"
	inv, _ = must2(e.m.ResendInvite(ctx, inv.ID, "sam"))
	e.clock.add(13 * day)
	if got := w.run(t, e); len(got) != 1 || got[0] != "expiring:"+itoa64(inv.ExpiresAt.Unix()) {
		t.Fatalf("after resend: %v", got)
	}
	// used invitations get none
	used, _ := must2(e.m.Invite(ctx, partners.Agent, "u@agency.test", "Used", "sam"))
	must(e.m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "Used", Email: "u@agency.test", Invite: used.ID}))
	e.clock.add(3*day + time.Hour)
	for _, k := range w.run(t, e) {
		if k == "unused" {
			t.Fatal("a used invitation was reminded")
		}
	}
}

func TestReviewReminderWorkingDays(t *testing.T) {
	e := newEnv(t, partners.Config{Agents: true})
	ctx := context.Background()
	w := watchReminders(e)
	open(t, e.m, partners.Agent)
	// Friday 16 January 2026, noon
	e.clock.add(6 * day)
	if wd := e.clock.now().Weekday(); wd != time.Friday {
		t.Fatalf("not a Friday: %s", wd)
	}
	p := must(e.m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "Wait", Email: "w@wait.test", Country: "us"}))
	e.clock.add(3 * day) // Monday: one working day
	if got := w.run(t, e); len(got) != 0 {
		t.Fatalf("monday: %v", got)
	}
	e.clock.add(day) // Tuesday: two
	if got := w.run(t, e); !slices.Equal(got, []string{"staff review"}) || w.last().Partner.ID != p.ID {
		t.Fatalf("tuesday: %v", got)
	}
	if got := w.run(t, e); len(got) != 0 {
		t.Fatalf("twice: %v", got)
	}
}

func TestOnboardingReminders(t *testing.T) {
	e := newEnv(t, partners.Config{Agents: true})
	ctx := context.Background()
	w := watchReminders(e)
	open(t, e.m, partners.Agent)
	must(e.m.PublishAgreement(ctx, partners.Agreement{Kind: partners.Agent, Title: "Agent agreement", Body: "x"}))
	p := must(e.m.Apply(ctx, partners.Application{Kind: partners.Agent, Name: "Slow", Email: "s@slow.test", Country: "us"}))
	p = must(e.m.Approve(ctx, p.ID, partners.ApproveRequest{By: "staff"}))
	done := e.activeAgent(t, "Quick", "q@quick.test")
	e.clock.add(3*day + time.Hour)
	if got := w.run(t, e); !slices.Equal(got, []string{"onboarding:3"}) {
		t.Fatalf("day 3: %v", got)
	}
	ev := w.last()
	if ev.Partner.ID != p.ID || len(ev.Reminder.Steps) == 0 {
		t.Fatalf("event %+v", ev.Reminder)
	}
	for _, s := range ev.Reminder.Steps {
		if s.Done {
			t.Fatalf("a done step listed: %+v", s)
		}
	}
	e.clock.add(4 * day)
	if got := w.run(t, e); !slices.Equal(got, []string{"onboarding:7"}) {
		t.Fatalf("day 7: %v", got)
	}
	e.clock.add(7 * day)
	if got := w.run(t, e); !slices.Equal(got, []string{"staff onboarding:staff"}) {
		t.Fatalf("day 14: %v", got)
	}
	if _, ok := must(e.m.Partner(ctx, done.ID)).Reminded["onboarding:3"]; ok {
		t.Fatal("an active partner was reminded")
	}
}

func TestAgreementReminders(t *testing.T) {
	e := newEnv(t, partners.Config{Agents: true})
	ctx := context.Background()
	w := watchReminders(e)
	p := e.activeAgent(t, "Sign", "s@sign.test")
	q := e.activeAgent(t, "Signed", "d@sign.test")
	a := must(e.m.PublishAgreement(ctx, partners.Agreement{Kind: partners.Agent, Key: "dpa", Title: "Data processing",
		Body: "x", Required: true, Deadline: e.clock.now().Add(10 * day)}))
	must(e.m.Accept(ctx, q.ID, a.ID, partners.AcceptInfo{UserID: "u"}))
	e.clock.add(3*day + time.Hour)
	if got := w.run(t, e); !slices.Equal(got, []string{"agreement:" + a.ID + ":7"}) || w.last().Partner.ID != p.ID ||
		w.last().Agreement.ID != a.ID {
		t.Fatalf("7 days before: %v", got)
	}
	e.clock.add(6 * day)
	if got := w.run(t, e); !slices.Equal(got, []string{"agreement:" + a.ID + ":1"}) {
		t.Fatalf("1 day before: %v", got)
	}
	e.clock.add(2 * day)
	if got := w.run(t, e); len(got) != 0 {
		t.Fatalf("after the deadline: %v", got)
	}
}

func TestRemindersCatchUp(t *testing.T) {
	e := newEnv(t, partners.Config{Agents: true})
	ctx := context.Background()
	must2(e.m.Invite(ctx, partners.Agent, "old@agency.test", "Old", "sam"))
	// reminders off while the invitation ages, then on
	must(e.m.UpdateSettings(ctx, func(s *partners.Settings) error { s.Reminders.Off = true; return nil }))
	w := watchReminders(e)
	e.clock.add(10 * day)
	if got := w.run(t, e); len(got) != 0 {
		t.Fatalf("sent while off: %v", got)
	}
	must(e.m.UpdateSettings(ctx, func(s *partners.Settings) error { s.Reminders.Off = false; return nil }))
	if got := w.run(t, e); len(got) != 0 {
		t.Fatalf("an old reminder caught up: %v", got)
	}
	e.clock.add(3 * day)
	if got := w.run(t, e); len(got) != 1 {
		t.Fatalf("the expiry reminder: %v", got)
	}
}

const day = 24 * time.Hour

func itoa64(n int64) string { return strconv.FormatInt(n, 10) }
