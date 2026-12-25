package referrals

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hmmdlthf/golaravel/pkg/invoice"
	"github.com/hmmdlthf/golaravel/pkg/payment"

	"github.com/golaravel/gofilament-saas/saas"
)

// JoinRequest is a newcomer that signed up through a customer.
type JoinRequest struct {
	Friend string // the new account
	Code   string
	// ClickedAt is when the link was opened (Manager.From); zero for a code
	// that was typed.
	ClickedAt time.Time
	// Email the newcomer signed up with, checked with those on its account.
	Email string
	// NoFriendReward leaves out the newcomer's reward: it signed up with an
	// offer that doesn't combine. The referrer still gets theirs.
	NoFriendReward bool
}

// Join records a newcomer, once its account and billing customer exist, and
// gives it a reward that is given upfront.
func (m *Manager) Join(ctx context.Context, req JoinRequest) (*Referral, error) {
	s, err := m.Settings(ctx)
	if err != nil {
		return nil, err
	}
	if !s.Enabled {
		return nil, ErrDisabled
	}
	if req.Friend == "" {
		return nil, fmt.Errorf("%w: an account is needed", ErrInvalid)
	}
	mem, err := m.ByCode(ctx, req.Code)
	if err != nil {
		return nil, err
	}
	if mem.Blocked {
		return nil, ErrNotFound
	}
	if mem.Account == req.Friend {
		return nil, ErrSelf
	}
	now := m.o.Now()
	source := "code"
	if !req.ClickedAt.IsZero() {
		source = "link"
		if now.Sub(req.ClickedAt) > time.Duration(linkDays(s))*24*time.Hour {
			return nil, fmt.Errorf("%w: the link was opened too long ago", ErrInvalid)
		}
	}
	for _, a := range []string{mem.Account, req.Friend} {
		if ok, err := m.eligible(ctx, a); err != nil {
			return nil, err
		} else if !ok {
			return nil, ErrNotEligible
		}
	}
	if _, err := m.store.referral(ctx, "friend", req.Friend); err == nil {
		return nil, ErrDuplicate
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	review, err := selfCheck(m.emails(ctx, mem.Account), append(m.emails(ctx, req.Friend), req.Email))
	if err != nil {
		return nil, err
	}
	r := &Referral{ID: newID(), Referrer: mem.Account, ReferrerName: m.name(ctx, mem.Account), Friend: req.Friend,
		FriendName: m.name(ctx, req.Friend), Code: mem.Code, Source: source, Status: Joined, Review: review,
		ReferrerReward: m.promise(s.Referrer, m.Currency(ctx, mem.Account)), HoldDays: s.HoldDays, CreatedAt: now, UpdatedAt: now}
	if !req.NoFriendReward {
		r.FriendReward = m.promise(s.Friend, m.Currency(ctx, req.Friend))
	}
	if err := m.store.add(ctx, r, now); err != nil {
		if _, gerr := m.store.referral(ctx, "friend", req.Friend); gerr == nil {
			return nil, ErrDuplicate
		}
		return nil, err
	}
	m.dispatch(EventJoined, Event{Referral: r})
	if r.Review != "" {
		m.dispatch(EventReview, Event{Referral: r})
	}
	// the referral stands even if its reward can't be given now: RunDue
	// tries again
	got, err := m.settle(ctx, r.ID)
	if err != nil {
		m.log.Error("referrals: after a sign-up", "referral", r.ID, "error", err)
		return r, nil
	}
	return got, nil
}

// freeMail are domains anybody can have an address at.
var freeMail = []string{"gmail.com", "googlemail.com", "yahoo.com", "ymail.com", "rocketmail.com", "outlook.com", "hotmail.com",
	"live.com", "msn.com", "icloud.com", "me.com", "mac.com", "proton.me", "protonmail.com", "aol.com", "gmx.com", "gmx.net",
	"mail.com", "zoho.com", "yandex.com", "fastmail.com", "sltnet.lk"}

// selfCheck refuses a newcomer with the referrer's own email, and returns
// why staff should look when they share a company's email domain.
func selfCheck(referrer, friend []string) (string, error) {
	why := ""
	for _, a := range referrer {
		for _, b := range friend {
			a, b := plainEmail(a), plainEmail(b)
			if a == "" || b == "" {
				continue
			}
			if a == b {
				return "", ErrSelf
			}
			_, da, _ := strings.Cut(a, "@")
			_, db, _ := strings.Cut(b, "@")
			if da == db && !slices.Contains(freeMail, da) && !strings.HasPrefix(da, "yahoo.") {
				why = "Both use an email address at " + da
			}
		}
	}
	return why, nil
}

// plainEmail is the mailbox behind an address: "a.b+x@Gmail.com" is ab@gmail.com.
func plainEmail(s string) string {
	name, domain, ok := strings.Cut(strings.ToLower(strings.TrimSpace(s)), "@")
	if !ok || name == "" || domain == "" {
		return ""
	}
	name, _, _ = strings.Cut(name, "+")
	if domain == "gmail.com" || domain == "googlemail.com" {
		name, domain = strings.ReplaceAll(name, ".", ""), "gmail.com"
	}
	return name + "@" + domain
}

func newID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return "ref_" + hex.EncodeToString(b)
}

// change applies fn to a referral, retrying when it changed meanwhile.
func (m *Manager) change(ctx context.Context, id string, fn func(r *Referral) error) (*Referral, error) {
	for attempt := 0; ; attempt++ {
		r, err := m.store.referral(ctx, "id", id)
		if err != nil {
			return nil, err
		}
		if err := fn(r); err != nil {
			return nil, err
		}
		r.UpdatedAt = m.o.Now()
		if err = m.store.save(ctx, r, m.next(r)); errors.Is(err, ErrConflict) && attempt < 8 {
			continue
		}
		return r, err
	}
}

// next is when RunDue should look at a referral again (zero: never).
func (m *Manager) next(r *Referral) time.Time {
	now := m.o.Now()
	switch {
	case r.LastError != "":
		return now.Add(time.Hour)
	case r.Status == Refused:
		return time.Time{}
	case r.Status == Rewarded && !r.ReferrerReward.waits() && !r.FriendReward.waits():
		return time.Time{}
	case r.Status == Rewarded:
		return now
	case r.Status == Coming && r.Review == "":
		return r.DueAt
	case r.Status == Joined && now.Sub(r.CreatedAt) > 400*24*time.Hour:
		return time.Time{} // a payment still wakes it up
	}
	return now.Add(24 * time.Hour) // in case a payment or refund was missed
}

var errStale = errors.New("stale")

// settle moves a referral as far as it can go now. It is safe to call at any
// time, and any number of times.
func (m *Manager) settle(ctx context.Context, id string) (*Referral, error) {
	r, err := m.store.referral(ctx, "id", id)
	if err != nil {
		return nil, err
	}
	for range 10 { // each round is one step
		next, err := m.step(ctx, r)
		if errors.Is(err, errStale) {
			next, err = m.store.referral(ctx, "id", id) // somebody else moved it
		}
		if err != nil {
			if _, serr := m.change(ctx, id, func(r *Referral) error { r.LastError = err.Error(); return nil }); serr != nil {
				err = errors.Join(err, serr)
			}
			return nil, err
		}
		if next == nil {
			return m.change(ctx, id, func(r *Referral) error { r.LastError = ""; return nil }) // sets the next look
		}
		r = next
	}
	return r, nil
}

// step does one thing for r and returns it changed, nil when there is nothing
// to do, or errStale.
func (m *Manager) step(ctx context.Context, r *Referral) (*Referral, error) {
	if r.Status == Refused {
		return nil, nil
	}
	if r.Status == Joined || r.Status == Coming {
		if ok, err := m.eligible(ctx, r.Friend); err != nil {
			return nil, err
		} else if !ok {
			return m.move(ctx, r, func(r *Referral) {
				r.Status, r.Reason = Refused, "A partner looks after this customer now"
			}, EventRefused)
		}
		inv, err := m.paidInvoice(ctx, r)
		if err != nil {
			return nil, err
		}
		if inv == nil && r.Status == Coming {
			return m.move(ctx, r, func(r *Referral) {
				r.Status, r.Reason = Joined, "The payment was refunded"
				r.InvoiceID, r.PaidAt, r.DueAt = "", time.Time{}, time.Time{}
			}, "")
		}
		if inv != nil && inv.ID != r.InvoiceID {
			return m.move(ctx, r, func(r *Referral) {
				r.Status, r.InvoiceID, r.PaidAt, r.Reason = Coming, inv.ID, inv.PaidAt, ""
				r.DueAt = inv.PaidAt.Add(time.Duration(r.HoldDays) * 24 * time.Hour)
			}, EventComing)
		}
	}
	if k, ok := m.kind(r.FriendReward.Kind); r.Review == "" && r.FriendReward.waits() && (r.Status != Joined || (ok && k.Upfront)) {
		return m.give(ctx, r, true)
	}
	switch {
	case r.Status == Coming && r.Review == "" && !m.o.Now().Before(r.DueAt):
		s, err := m.Settings(ctx)
		if err != nil {
			return nil, err
		}
		if s.YearLimit > 0 && r.ApprovedBy == "" && r.ReferrerReward.Amount > 0 {
			n, err := m.rewardedSince(ctx, r.Referrer, m.o.Now().AddDate(-1, 0, 0))
			if err != nil {
				return nil, err
			}
			if n >= s.YearLimit {
				return m.move(ctx, r, func(r *Referral) {
					r.Review = fmt.Sprintf("%d rewards in 12 months already", n)
				}, EventReview)
			}
		}
		return m.move(ctx, r, func(r *Referral) { r.Status, r.RewardedAt = Rewarded, m.o.Now() }, "")
	case r.Status == Rewarded && r.ReferrerReward.waits():
		return m.give(ctx, r, false)
	}
	return nil, nil
}

// move changes r if nobody else did, then tells the listeners.
func (m *Manager) move(ctx context.Context, r *Referral, fn func(r *Referral), event string) (*Referral, error) {
	cp := *r
	fn(&cp)
	cp.UpdatedAt = m.o.Now()
	if err := m.store.save(ctx, &cp, m.next(&cp)); errors.Is(err, ErrConflict) {
		return nil, errStale
	} else if err != nil {
		return nil, err
	}
	if event != "" {
		m.dispatch(event, Event{Referral: &cp})
	}
	return &cp, nil
}

func (m *Manager) give(ctx context.Context, r *Referral, friend bool) (*Referral, error) {
	p, account, side, note := r.ReferrerReward, r.Referrer, "referrer", "For referring "+r.FriendName
	if friend {
		p, account, side, note = r.FriendReward, r.Friend, "friend", "Referred by "+r.ReferrerName
	}
	k, ok := m.kind(p.Kind)
	if !ok {
		return nil, fmt.Errorf("%w: unknown kind of reward %q", ErrInvalid, p.Kind)
	}
	if err := k.Give(ctx, Grant{Account: account, Amount: p.Amount, Currency: p.Currency,
		Key: "referral:" + r.ID + ":" + side, Note: strings.TrimSpace(note)}); err != nil {
		return nil, fmt.Errorf("giving the %s's reward: %w", side, err)
	}
	next, err := m.move(ctx, r, func(r *Referral) {
		if friend {
			r.FriendReward.GivenAt = m.o.Now()
		} else {
			r.ReferrerReward.GivenAt = m.o.Now()
		}
	}, "")
	if err == nil {
		m.dispatch(EventGiven, Event{Referral: next, ToFriend: friend})
	}
	return next, err
}

func (m *Manager) rewardedSince(ctx context.Context, referrer string, since time.Time) (int, error) {
	list, _, err := m.store.list(ctx, Query{Referrer: referrer, Status: Rewarded})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range list {
		if r.ReferrerReward.Amount > 0 && r.RewardedAt.After(since) {
			n++
		}
	}
	return n, nil
}

// paidInvoice is the subscription invoice the newcomer paid with real money
// and didn't get back: the one the referral has, else the first since it
// joined.
func (m *Manager) paidInvoice(ctx context.Context, r *Referral) (*invoice.Invoice, error) {
	ictx := saas.InvoiceContext(ctx)
	if r.InvoiceID != "" {
		inv, err := m.b.Invoices().Invoice(ictx, r.InvoiceID)
		if err != nil {
			return nil, err
		}
		if ok, err := m.stillPaid(ctx, inv); err != nil || ok {
			return inv, err
		}
	}
	list, _, err := m.b.Invoices().Invoices(ictx, invoice.Query{CustomerID: r.Friend, IssuerID: m.b.IssuerID(),
		Status: invoice.Paid, Limit: 200})
	if err != nil {
		return nil, err
	}
	var first *invoice.Invoice
	for _, inv := range list {
		if inv.Meta["saas_subscription"] == "" || inv.PaidAt.Before(r.CreatedAt) || (first != nil && !inv.PaidAt.Before(first.PaidAt)) {
			continue
		}
		if ok, err := m.stillPaid(ctx, inv); err != nil {
			return nil, err
		} else if ok {
			first = inv
		}
	}
	return first, nil
}

func (m *Manager) stillPaid(ctx context.Context, inv *invoice.Invoice) (bool, error) {
	if inv.Status != invoice.Paid || inv.AmountPaid <= 0 || inv.AmountCredited >= inv.Total {
		return false, nil
	}
	kept := inv.AmountPaid
	for _, rec := range inv.Payments {
		p, err := m.b.Payments().Payment(payment.ForPlatform(ctx), rec.Ref)
		if err != nil {
			if errors.Is(err, payment.ErrNotFound) {
				continue // a bank transfer, cash
			}
			return false, err
		}
		kept -= p.Refunded
	}
	return kept > 0, nil
}

func (m *Manager) onInvoice(p any) error {
	e, ok := p.(invoice.Event)
	if !ok || e.Invoice == nil || e.Invoice.Meta["saas_subscription"] == "" {
		return nil
	}
	m.look(e.Invoice.Customer.ID)
	return nil
}

func (m *Manager) onPayment(p any) error {
	e, ok := p.(payment.StatusEvent)
	if !ok || e.Payment == nil || e.Payment.Refunded == 0 || e.Payment.Metadata["saas_invoice"] == "" {
		return nil
	}
	inv, err := m.b.Invoices().Invoice(saas.InvoiceContext(context.Background()), e.Payment.Metadata["saas_invoice"])
	if err == nil {
		m.look(inv.Customer.ID)
	}
	return nil
}

// look settles the referral of an account whose invoices changed. Errors are
// logged and tried again by RunDue: they must not fail the payment.
func (m *Manager) look(account string) {
	ctx := context.Background()
	r, err := m.store.referral(ctx, "friend", account)
	if errors.Is(err, ErrNotFound) {
		return
	}
	if err == nil {
		_, err = m.settle(ctx, r.ID)
	}
	if err != nil {
		m.log.Error("referrals: after a payment", "account", account, "error", err)
	}
}

// RunDue gives the rewards whose wait is over and tries failed ones again.
// It returns how many referrals it looked at.
func (m *Manager) RunDue(ctx context.Context) (int, error) {
	ids, err := m.store.due(ctx, m.o.Now(), 200)
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		if _, serr := m.settle(ctx, id); serr != nil {
			err = errors.Join(err, fmt.Errorf("referral %s: %w", id, serr))
		}
	}
	return len(ids), err
}

// Approve lets a referral that waits for staff go on.
func (m *Manager) Approve(ctx context.Context, id, by string) (*Referral, error) {
	if _, err := m.change(ctx, id, func(r *Referral) error {
		if r.Review == "" || r.Status == Refused {
			return ErrStatus
		}
		r.Review, r.ApprovedBy = "", by
		return nil
	}); err != nil {
		return nil, err
	}
	return m.settle(ctx, id)
}

// Refuse ends a referral whose reward isn't given yet. A reward the newcomer
// has stays.
func (m *Manager) Refuse(ctx context.Context, id, by, reason string) (*Referral, error) {
	r, err := m.change(ctx, id, func(r *Referral) error {
		if r.Status == Refused || r.Status == Rewarded {
			return ErrStatus
		}
		r.Status, r.Review, r.LastError = Refused, "", ""
		r.Reason = strings.TrimSpace(strings.TrimSpace(reason) + " (" + by + ")")
		return nil
	})
	if err == nil {
		m.dispatch(EventRefused, Event{Referral: r})
	}
	return r, err
}

// Query lists referrals, newest first. PerPage 0 lists all.
type Query struct {
	Referrer      string
	Status        Status
	Review        bool // only those waiting for staff
	Search        string
	Page, PerPage int
}

// Referrals lists referrals and counts them all.
func (m *Manager) Referrals(ctx context.Context, q Query) ([]*Referral, int, error) {
	return m.store.list(ctx, q)
}

// Referral returns one.
func (m *Manager) Referral(ctx context.Context, id string) (*Referral, error) {
	return m.store.referral(ctx, "id", id)
}

// CreditLeft is the money that will still come off an account's bills
// ("LKR 1,500"), "" when there is none.
func (m *Manager) CreditLeft(ctx context.Context, account string) string {
	c, err := m.b.CustomerByTenant(ctx, account)
	if err != nil {
		return ""
	}
	var out []string
	for cur, n := range c.Credit {
		if n > 0 {
			out = append(out, Money(cur, n))
		}
	}
	slices.Sort(out)
	return strings.Join(out, " + ")
}
