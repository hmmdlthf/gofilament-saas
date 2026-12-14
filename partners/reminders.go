package partners

import (
	"context"
	"fmt"
	"strconv"
	"time"
)

// ReminderTimes are when onboarding reminders go. Zero values take the
// defaults; Off stops them all.
type ReminderTimes struct {
	// InviteUnusedDays after it was sent an unused invitation is
	// reminded (default 3); InviteExpiryDays before it expires, again
	// (default 1).
	InviteUnusedDays int `json:"invite_unused_days,omitempty"`
	InviteExpiryDays int `json:"invite_expiry_days,omitempty"`
	// ReviewWorkingDays an application may wait before the partner team
	// is reminded (default 2).
	ReviewWorkingDays int `json:"review_working_days,omitempty"`
	// OnboardingDays after approval an unfinished partner is reminded
	// (default 3 and 7); OnboardingStaffDays the partner team is
	// (default 14).
	OnboardingDays      []int `json:"onboarding_days,omitempty"`
	OnboardingStaffDays int   `json:"onboarding_staff_days,omitempty"`
	// AgreementDays before its deadline a partner is reminded to accept
	// a required agreement (default 7 and 1).
	AgreementDays []int `json:"agreement_days,omitempty"`
	Off           bool  `json:"off,omitempty"`
}

func (r ReminderTimes) withDefaults() ReminderTimes {
	if r.InviteUnusedDays <= 0 {
		r.InviteUnusedDays = 3
	}
	if r.InviteExpiryDays <= 0 {
		r.InviteExpiryDays = 1
	}
	if r.ReviewWorkingDays <= 0 {
		r.ReviewWorkingDays = 2
	}
	if len(r.OnboardingDays) == 0 {
		r.OnboardingDays = []int{3, 7}
	}
	if r.OnboardingStaffDays <= 0 {
		r.OnboardingStaffDays = 14
	}
	if len(r.AgreementDays) == 0 {
		r.AgreementDays = []int{7, 1}
	}
	return r
}

// Reminder is what a reminder event is about.
type Reminder struct {
	// Key names it: "unused", "expiring:…", "review", "onboarding:3",
	// "onboarding:staff", "agreement:<id>:7" …
	Key string
	// Days is the setting it was sent for (days waited, or days left).
	Days int
	// Due is when the invitation expires or the agreement is due.
	Due time.Time
	// Staff reminders go to the partner team, the others to the partner
	// or invitee.
	Staff bool
	// Steps are the onboarding steps still to do.
	Steps []StepState
}

// Reminder events: each carries Event.Reminder.
const (
	// EventInviteReminder: an invitation is unused or about to expire
	// (Invite, Link).
	EventInviteReminder = "partners.invite.reminder"
	// EventReviewReminder: an application has waited too long (Partner;
	// for staff).
	EventReviewReminder = "partners.review.reminder"
	// EventOnboardingReminder: onboarding isn't finished (Partner;
	// Reminder.Staff for the partner team's).
	EventOnboardingReminder = "partners.onboarding.reminder"
	// EventAgreementReminder: a required agreement is due soon (Partner,
	// Agreement).
	EventAgreementReminder = "partners.agreement.reminder"
)

// catchUp is how late a reminder may still go: one whose moment passed
// longer ago is skipped, so turning reminders on (or a long outage) does
// not send old ones.
const catchUp = 2 * 24 * time.Hour

const day = 24 * time.Hour

// due says whether a reminder whose moment is at goes now.
func due(at, now time.Time) bool { return !now.Before(at) && now.Sub(at) < catchUp }

// addWorkingDays is t plus n days, Saturdays and Sundays not counted.
func addWorkingDays(t time.Time, n int) time.Time {
	for n > 0 {
		t = t.Add(day)
		if wd := t.Weekday(); wd != time.Saturday && wd != time.Sunday {
			n--
		}
	}
	return t
}

// SendReminders sends the onboarding reminders that are due, each once,
// and returns how many went. RunDue calls it.
func (m *Manager) SendReminders(ctx context.Context) (int, error) {
	set, err := m.Settings(ctx)
	if err != nil {
		return 0, err
	}
	r := set.Reminders
	if r.Off {
		return 0, nil
	}
	now := m.now()
	sent := 0
	// invitations
	for page := 1; ; page++ {
		list, _, err := m.Invites(ctx, Filter{Page: page, PerPage: 200})
		if err != nil {
			return sent, err
		}
		for _, i := range list {
			if !i.CanceledAt.IsZero() || !i.UsedAt.IsZero() || !now.Before(i.ExpiresAt) {
				continue
			}
			expiring := i.ExpiresAt.Add(-time.Duration(r.InviteExpiryDays) * day)
			if at := i.CreatedAt.Add(time.Duration(r.InviteUnusedDays) * day); at.Before(expiring) && due(at, now) {
				n, err := m.remindInvite(ctx, i.ID, &Reminder{Key: "unused", Days: r.InviteUnusedDays, Due: i.ExpiresAt})
				if err != nil {
					return sent, err
				}
				sent += n
			}
			if due(expiring, now) {
				n, err := m.remindInvite(ctx, i.ID, &Reminder{Key: "expiring:" + strconv.FormatInt(i.ExpiresAt.Unix(), 10),
					Days: r.InviteExpiryDays, Due: i.ExpiresAt})
				if err != nil {
					return sent, err
				}
				sent += n
			}
		}
		if len(list) < 200 {
			break
		}
	}
	// applications, onboarding and agreements
	err = m.eachPartner(ctx, []Status{Applied, UnderReview, Onboarding, Active}, func(p *Partner) error {
		var todo []struct {
			event string
			r     *Reminder
			a     *Agreement
		}
		add := func(event string, rem *Reminder, a *Agreement) {
			todo = append(todo, struct {
				event string
				r     *Reminder
				a     *Agreement
			}{event, rem, a})
		}
		switch p.Status {
		case Applied, UnderReview:
			if due(addWorkingDays(p.AppliedAt, r.ReviewWorkingDays), now) {
				add(EventReviewReminder, &Reminder{Key: "review", Days: r.ReviewWorkingDays, Staff: true}, nil)
			}
		case Onboarding:
			base := p.ApprovedAt
			for _, d := range r.OnboardingDays {
				if due(base.Add(time.Duration(d)*day), now) {
					add(EventOnboardingReminder, &Reminder{Key: "onboarding:" + strconv.Itoa(d), Days: d}, nil)
				}
			}
			if due(base.Add(time.Duration(r.OnboardingStaffDays)*day), now) {
				add(EventOnboardingReminder, &Reminder{Key: "onboarding:staff", Days: r.OnboardingStaffDays, Staff: true}, nil)
			}
		}
		if p.Status == Onboarding || p.Status == Active {
			pending, err := m.PendingAgreements(ctx, p.ID)
			if err != nil {
				return err
			}
			for _, a := range pending {
				if !a.Required || a.Deadline.IsZero() || !now.Before(a.Deadline) {
					continue
				}
				for _, d := range r.AgreementDays {
					if due(a.Deadline.Add(-time.Duration(d)*day), now) {
						add(EventAgreementReminder, &Reminder{Key: fmt.Sprintf("agreement:%s:%d", a.ID, d), Days: d, Due: a.Deadline}, a)
					}
				}
			}
		}
		for _, x := range todo {
			if x.event == EventOnboardingReminder {
				steps, err := m.checklist(ctx, p, set)
				if err != nil {
					return err
				}
				for _, s := range steps {
					if !s.Done {
						x.r.Steps = append(x.r.Steps, s)
					}
				}
			}
			n, err := m.remindPartner(ctx, p.ID, x.event, x.r, x.a)
			if err != nil {
				return err
			}
			sent += n
		}
		return nil
	})
	return sent, err
}

// eachPartner calls fn for every partner in the statuses.
func (m *Manager) eachPartner(ctx context.Context, statuses []Status, fn func(p *Partner) error) error {
	for page := 1; ; page++ {
		list, _, err := m.Partners(ctx, PartnerQuery{Statuses: statuses, Page: page, PerPage: 200, Oldest: true})
		if err != nil {
			return err
		}
		for _, p := range list {
			if err := fn(p); err != nil {
				return err
			}
		}
		if len(list) < 200 {
			return nil
		}
	}
}

// remindInvite records the reminder on the invitation, then fires it;
// 0 when it was already sent.
func (m *Manager) remindInvite(ctx context.Context, id string, r *Reminder) (int, error) {
	fresh := false
	i, err := change[Invite](ctx, m, kindInvite, id, func(i *Invite) error {
		if _, ok := i.Reminded[r.Key]; ok {
			fresh = false
			return nil
		}
		if i.Reminded == nil {
			i.Reminded = map[string]time.Time{}
		}
		i.Reminded[r.Key], fresh = m.now(), true
		return nil
	})
	if err != nil || !fresh {
		return 0, err
	}
	m.dispatch(EventInviteReminder, Event{Invite: i, Link: m.InviteLink(i), Reminder: r})
	return 1, nil
}

// remindPartner records the reminder on the partner, then fires it; 0
// when it was already sent.
func (m *Manager) remindPartner(ctx context.Context, id, event string, r *Reminder, a *Agreement) (int, error) {
	fresh := false
	p, err := change[Partner](ctx, m, kindPartner, id, func(p *Partner) error {
		if _, ok := p.Reminded[r.Key]; ok {
			fresh = false
			return nil
		}
		if p.Reminded == nil {
			p.Reminded = map[string]time.Time{}
		}
		p.Reminded[r.Key], fresh = m.now(), true
		return nil
	})
	if err != nil || !fresh {
		return 0, err
	}
	m.dispatch(event, Event{Partner: p, Agreement: a, Reminder: r})
	return 1, nil
}
