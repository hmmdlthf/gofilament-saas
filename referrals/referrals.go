// Package referrals rewards customers who bring new customers: each customer
// has a code and a link to share, the new customer gets a welcome reward, and
// the one who referred it gets a reward once the newcomer has really paid.
//
// It is for ordinary customers. People and companies who sell for a
// commission belong to gofilament-affiliates.
//
// Rewards are kinds the app offers: BillCredit takes money off the next
// invoices, AICredits adds AI credits, and an app can add its own.
//
// What a referral goes through:
//
//	joined    the newcomer signed up; a reward that is given upfront is given
//	coming    it paid a subscription invoice; the reward waits HoldDays
//	rewarded  the wait is over and the invoice is still paid
//	refused   staff refused it, or the newcomer moved to a partner
//
// A refund during the wait takes it back to joined. Referrals that look like
// somebody referring themselves wait for staff (Referral.Review).
package referrals

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/hmmdlthf/golaravel/pkg/events"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
	"github.com/hmmdlthf/golaravel/pkg/payment"

	"github.com/golaravel/gofilament-saas/saas"
)

var (
	// ErrNotFound: no such code, referral or member.
	ErrNotFound = errors.New("referrals: not found")
	// ErrDisabled: the program is switched off.
	ErrDisabled = errors.New("referrals: referrals are switched off")
	// ErrInvalid wraps what is wrong with a request.
	ErrInvalid = errors.New("referrals: invalid")
	// ErrSelf: the customer referred itself.
	ErrSelf = errors.New("referrals: you can't refer yourself")
	// ErrNotEligible: one of the two can't take part (a partner's customer).
	ErrNotEligible = errors.New("referrals: not for this customer")
	// ErrDuplicate: the newcomer was referred already.
	ErrDuplicate = errors.New("referrals: this customer was referred already")
	// ErrStatus: too late for the change.
	ErrStatus = errors.New("referrals: not possible any more")
	// ErrConflict: the record changed meanwhile.
	ErrConflict = errors.New("referrals: changed concurrently")
)

// Status of a referral.
type Status string

const (
	Joined   Status = "joined"
	Coming   Status = "coming"
	Rewarded Status = "rewarded"
	Refused  Status = "refused"
)

// Events, with an Event as payload.
const (
	EventJoined  = "referrals.joined"  // somebody signed up through a customer
	EventComing  = "referrals.coming"  // it paid: the reward has a date
	EventGiven   = "referrals.given"   // a reward was given (Event.ToFriend says whose)
	EventReview  = "referrals.review"  // staff need to look at it
	EventRefused = "referrals.refused" // staff refused it
)

// Event is what listeners get.
type Event struct {
	Referral *Referral
	ToFriend bool // EventGiven: the newcomer's reward, not the referrer's
}

// Grant is a reward to hand out. Key is the same however often the grant is
// tried, so a kind can tell that it gave it already.
type Grant struct {
	Account  string
	Amount   int64
	Currency string // of a money kind
	Key      string
	Note     string
}

// Kind is a sort of reward.
type Kind struct {
	Key, Label string
	// Money amounts are set per currency, in minor units.
	Money bool
	// Upfront lets the newcomer have it at sign-up. Set it only for rewards
	// that are worth nothing until the newcomer pays.
	Upfront bool
	// Text writes an amount: "LKR 1,000 off".
	Text func(amount int64, currency string) string
	// Give hands out a reward. It must give nothing for a Key it has seen.
	Give func(ctx context.Context, g Grant) error
}

// Reward is what one side gets: a kind, and its amount in each currency
// (under "" for kinds that aren't money).
type Reward struct {
	Kind    string           `json:"kind"`
	Amounts map[string]int64 `json:"amounts,omitempty"`
}

// Settings are the program's rules. Changes apply to new referrals; running
// ones keep what was promised.
type Settings struct {
	Enabled  bool   `json:"enabled"`
	Referrer Reward `json:"referrer"`
	Friend   Reward `json:"friend"`
	// HoldDays the referrer's reward waits after the newcomer paid.
	HoldDays int `json:"hold_days"`
	// LinkDays a link counts after it was opened.
	LinkDays int `json:"link_days"`
	// YearLimit is how many rewards a customer gets in 12 months; the ones
	// above it wait for staff. 0: no limit.
	YearLimit int `json:"year_limit"`

	Version int `json:"version"`
}

// Promise is a reward as promised to one side of a referral.
type Promise struct {
	Kind     string    `json:"kind,omitempty"`
	Amount   int64     `json:"amount,omitempty"`
	Currency string    `json:"currency,omitempty"`
	GivenAt  time.Time `json:"given_at,omitzero"`
}

func (p Promise) waits() bool { return p.Amount > 0 && p.GivenAt.IsZero() }

// Member is a customer who can refer others.
type Member struct {
	Account   string    `json:"account"`
	Code      string    `json:"code"`
	CreatedAt time.Time `json:"created_at"`
	// Blocked members' codes don't work.
	Blocked bool `json:"blocked,omitempty"`
	Version int  `json:"version"`
}

// Referral is one newcomer brought by a customer.
type Referral struct {
	ID           string `json:"id"`
	Referrer     string `json:"referrer"`
	ReferrerName string `json:"referrer_name,omitempty"`
	Friend       string `json:"friend"`
	FriendName   string `json:"friend_name,omitempty"`
	Code         string `json:"code"`
	Source       string `json:"source"` // "link" or "code"
	Status       Status `json:"status"`
	// Review is why staff need to look at it before rewards are given.
	Review string `json:"review,omitempty"`
	// ApprovedBy is who approved it: it isn't held back again.
	ApprovedBy string `json:"approved_by,omitempty"`
	Reason     string `json:"reason,omitempty"` // of a refusal, or a refund

	ReferrerReward Promise `json:"referrer_reward,omitzero"`
	FriendReward   Promise `json:"friend_reward,omitzero"`
	HoldDays       int     `json:"hold_days"`

	InvoiceID  string    `json:"invoice_id,omitempty"` // the paid invoice
	PaidAt     time.Time `json:"paid_at,omitzero"`
	DueAt      time.Time `json:"due_at,omitzero"` // of the referrer's reward
	RewardedAt time.Time `json:"rewarded_at,omitzero"`
	LastError  string    `json:"last_error,omitempty"` // giving a reward failed; it is tried again

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Version   int       `json:"version"`
}

// Options configure New.
type Options struct {
	Store   *SQLStore
	Billing *saas.Billing
	Events  *events.Dispatcher // the one Billing's invoices and payments use
	Kinds   []Kind             // default BillCredit(Billing)
	// Defaults are the settings until staff save theirs.
	Defaults Settings
	// BaseURL is where Routes is served; links are BaseURL + "/i/CODE".
	BaseURL string
	// Landing is where a link leads; default BaseURL.
	Landing string
	// Name is an account's name as its friends know it; default the billing
	// customer's.
	Name func(ctx context.Context, account string) string
	// Emails of an account, to notice people who refer themselves; default
	// the billing customer's.
	Emails func(ctx context.Context, account string) []string
	// Eligible says whether an account takes part. Leave out customers a
	// partner bills or prices: credit would come out of the partner's margin.
	Eligible func(ctx context.Context, account string) (bool, error)
	// CodeTaken keeps new codes apart from other codes people can type in
	// the same field.
	CodeTaken func(ctx context.Context, code string) bool
	// Currency an account is billed in; default its customer's or
	// subscription's.
	Currency func(ctx context.Context, account string) string
	Now      func() time.Time
	// Location is where dates are shown; default time.Local.
	Location *time.Location
	Log      *slog.Logger
}

// Manager runs the program.
type Manager struct {
	o     Options
	store *SQLStore
	b     *saas.Billing
	log   *slog.Logger
}

// New makes the manager and listens for paid and refunded invoices. Call
// RunDue every few minutes.
func New(o Options) (*Manager, error) {
	if o.Store == nil || o.Billing == nil {
		return nil, fmt.Errorf("%w: Options.Store and Options.Billing are needed", ErrInvalid)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if len(o.Kinds) == 0 {
		o.Kinds = []Kind{BillCredit(o.Billing)}
	}
	o.BaseURL = strings.TrimRight(o.BaseURL, "/")
	m := &Manager{o: o, store: o.Store, b: o.Billing, log: o.Log}
	if err := m.check(o.Defaults); err != nil {
		return nil, err
	}
	if o.Events != nil {
		o.Events.Listen(invoice.EventPaid, m.onInvoice)
		o.Events.Listen(invoice.EventCredited, m.onInvoice)
		o.Events.Listen(payment.EventUpdated, m.onPayment)
	}
	return m, nil
}

// Day writes the date of t where the customers are: "8 Jan 2027".
func (m *Manager) Day(t time.Time) string {
	if m.o.Location != nil {
		return t.In(m.o.Location).Format("2 Jan 2006")
	}
	return t.Local().Format("2 Jan 2006")
}

// Kinds are the rewards on offer.
func (m *Manager) Kinds() []Kind { return m.o.Kinds }

func (m *Manager) kind(key string) (Kind, bool) {
	for _, k := range m.o.Kinds {
		if k.Key == key {
			return k, true
		}
	}
	return Kind{}, false
}

// Settings are the current rules.
func (m *Manager) Settings(ctx context.Context) (Settings, error) {
	s, err := m.store.settings(ctx)
	if errors.Is(err, ErrNotFound) {
		return m.o.Defaults, nil
	}
	return s, err
}

// UpdateSettings changes the rules in fn.
func (m *Manager) UpdateSettings(ctx context.Context, fn func(s *Settings) error) error {
	for attempt := 0; ; attempt++ {
		s, err := m.Settings(ctx)
		if err != nil {
			return err
		}
		ver := s.Version
		s.Referrer.Amounts, s.Friend.Amounts = clone(s.Referrer.Amounts), clone(s.Friend.Amounts)
		if err := fn(&s); err != nil {
			return err
		}
		if err := m.check(s); err != nil {
			return err
		}
		s.Version = ver
		if err = m.store.saveSettings(ctx, s); !errors.Is(err, ErrConflict) || attempt >= 5 {
			return err
		}
	}
}

func clone(in map[string]int64) map[string]int64 {
	out := make(map[string]int64, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (m *Manager) check(s Settings) error {
	for side, r := range map[string]Reward{"the referrer's reward": s.Referrer, "the friend's reward": s.Friend} {
		if r.Kind == "" && len(r.Amounts) == 0 {
			continue
		}
		if _, ok := m.kind(r.Kind); !ok {
			return fmt.Errorf("%w: %s has an unknown kind %q", ErrInvalid, side, r.Kind)
		}
		for _, n := range r.Amounts {
			if n < 0 {
				return fmt.Errorf("%w: %s can't be below zero", ErrInvalid, side)
			}
		}
	}
	if s.HoldDays < 0 || s.LinkDays < 0 || s.YearLimit < 0 {
		return fmt.Errorf("%w: days and limits can't be below zero", ErrInvalid)
	}
	return nil
}

// promise is what a reward is worth to an account billed in currency.
func (m *Manager) promise(r Reward, currency string) Promise {
	k, ok := m.kind(r.Kind)
	if !ok {
		return Promise{}
	}
	if !k.Money {
		currency = ""
	}
	n := r.Amounts[currency]
	if n <= 0 {
		return Promise{}
	}
	return Promise{Kind: k.Key, Amount: n, Currency: currency}
}

// Text writes a promise ("LKR 1,000 off"), "" when there is none.
func (m *Manager) Text(p Promise) string {
	k, ok := m.kind(p.Kind)
	if !ok || p.Amount <= 0 {
		return ""
	}
	if k.Text == nil {
		return fmt.Sprintf("%d %s", p.Amount, k.Label)
	}
	return k.Text(p.Amount, p.Currency)
}

// Terms are the rewards an account billed in currency would be promised now.
type Terms struct {
	Referrer, Friend Promise
	HoldDays         int
	YearLimit        int
}

// Terms of a referral made now.
func (m *Manager) Terms(ctx context.Context, currency string) (Terms, error) {
	s, err := m.Settings(ctx)
	if err != nil {
		return Terms{}, err
	}
	return Terms{Referrer: m.promise(s.Referrer, currency), Friend: m.promise(s.Friend, currency),
		HoldDays: s.HoldDays, YearLimit: s.YearLimit}, nil
}

// Active reports whether an account can refer others now.
func (m *Manager) Active(ctx context.Context, account string) bool {
	s, err := m.Settings(ctx)
	if err != nil || !s.Enabled {
		return false
	}
	ok, err := m.eligible(ctx, account)
	return err == nil && ok
}

func (m *Manager) eligible(ctx context.Context, account string) (bool, error) {
	if m.o.Eligible == nil {
		return true, nil
	}
	return m.o.Eligible(ctx, account)
}

// Currency an account is billed in.
func (m *Manager) Currency(ctx context.Context, account string) string {
	if m.o.Currency != nil {
		return strings.ToUpper(m.o.Currency(ctx, account))
	}
	if s, err := m.b.LiveSubscription(ctx, account); err == nil {
		return s.Currency
	}
	if c, err := m.b.CustomerByTenant(ctx, account); err == nil {
		return c.Currency
	}
	return ""
}

func (m *Manager) name(ctx context.Context, account string) string {
	if m.o.Name != nil {
		return m.o.Name(ctx, account)
	}
	if c, err := m.b.CustomerByTenant(ctx, account); err == nil {
		return c.Name
	}
	return ""
}

func (m *Manager) emails(ctx context.Context, account string) []string {
	if m.o.Emails != nil {
		return m.o.Emails(ctx, account)
	}
	if c, err := m.b.CustomerByTenant(ctx, account); err == nil && c.Email != "" {
		return []string{c.Email}
	}
	return nil
}

func (m *Manager) dispatch(name string, e Event) {
	if m.o.Events == nil {
		return
	}
	if err := m.o.Events.Dispatch(name, e); err != nil {
		m.log.Error("referrals: listener", "event", name, "error", err)
	}
}
