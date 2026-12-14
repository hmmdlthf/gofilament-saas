package partners

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	gcontext "github.com/golaravel/golaravel/pkg/context"
)

// ---- programs ----------------------------------------------------------------------

// SaveProgram creates (empty ID) or updates an agent commission program.
// Saving one as Default makes the others not default.
func (m *Manager) SaveProgram(ctx context.Context, p *Program) (*Program, error) {
	c := *p
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" {
		return nil, fmt.Errorf("%w: the program needs a name", ErrInvalid)
	}
	if c.AttributionDays < 0 || c.HoldDays < 0 {
		return nil, fmt.Errorf("%w: days can't be negative", ErrInvalid)
	}
	switch c.Touch {
	case "":
		c.Touch = LastTouch
	case LastTouch, FirstTouch:
	default:
		return nil, fmt.Errorf("%w: touch %q (first or last)", ErrInvalid, c.Touch)
	}
	th := map[string]int64{}
	for cur, v := range c.Threshold {
		if v < 0 || len(strings.TrimSpace(cur)) != 3 {
			return nil, fmt.Errorf("%w: payout threshold %s", ErrInvalid, cur)
		}
		th[strings.ToUpper(strings.TrimSpace(cur))] = v
	}
	c.Threshold = th
	for i := range c.Rules {
		r := &c.Rules[i]
		at := fmt.Sprintf("rule %d", i+1)
		switch r.Type {
		case Percent:
			if !validRate(r.Rate) || !validRate(r.SetupRate) {
				return nil, fmt.Errorf("%w: %s: rate is 0–100%%", ErrInvalid, at)
			}
		case Flat:
			r.Currency = strings.ToUpper(strings.TrimSpace(r.Currency))
			if r.Amount <= 0 || r.SetupAmount < 0 || len(r.Currency) != 3 {
				return nil, fmt.Errorf("%w: %s: a flat commission needs an amount and a currency", ErrInvalid, at)
			}
		default:
			return nil, fmt.Errorf("%w: %s: type %q (percent or flat)", ErrInvalid, at, r.Type)
		}
		switch r.Duration {
		case "":
			r.Duration = Lifetime
		case FirstPayment, Lifetime:
		case Recurring:
			if r.Months <= 0 {
				return nil, fmt.Errorf("%w: %s: recurring needs a number of months", ErrInvalid, at)
			}
		default:
			return nil, fmt.Errorf("%w: %s: duration %q", ErrInvalid, at, r.Duration)
		}
		if r.PlanID != "" && m.billing != nil {
			if _, err := m.billing.Plan(ctx, r.PlanID); err != nil {
				return nil, fmt.Errorf("%w: %s: plan %q", ErrInvalid, at, r.PlanID)
			}
		}
		if r.TierID != "" {
			if t, err := m.Tier(ctx, r.TierID); err != nil || t.Kind != Agent {
				return nil, fmt.Errorf("%w: %s: %q is not an agent tier", ErrInvalid, at, r.TierID)
			}
		}
	}
	now := m.now()
	c.UpdatedAt = now
	if c.ID == "" {
		c.ID, c.CreatedAt = newID("prog"), now
		if err := m.create(ctx, &c); err != nil {
			return nil, err
		}
	} else {
		prev, err := m.Program(ctx, c.ID)
		if err != nil {
			return nil, err
		}
		c.CreatedAt, c.Version = prev.CreatedAt, prev.Version
		if err := m.save(ctx, &c); err != nil {
			return nil, err
		}
	}
	if c.Default {
		others, _, err := find[Program](ctx, m.store, kindProgram, Filter{K1: "default"})
		if err != nil {
			return nil, err
		}
		for _, o := range others {
			if o.ID != c.ID {
				if _, err := change[Program](ctx, m, kindProgram, o.ID, func(p *Program) error { p.Default = false; return nil }); err != nil {
					return nil, err
				}
			}
		}
	}
	return &c, nil
}

// Program returns a program.
func (m *Manager) Program(ctx context.Context, id string) (*Program, error) {
	return get[Program](ctx, m.store, kindProgram, id)
}

// Programs lists the programs, oldest first.
func (m *Manager) Programs(ctx context.Context) ([]*Program, error) {
	out, _, err := find[Program](ctx, m.store, kindProgram, Filter{Oldest: true})
	return out, err
}

// programOf is the partner's program, or the default one.
func (m *Manager) programOf(ctx context.Context, p *Partner) (*Program, error) {
	if p.ProgramID != "" {
		return m.Program(ctx, p.ProgramID)
	}
	list, _, err := find[Program](ctx, m.store, kindProgram, Filter{K1: "default", PerPage: 1})
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("%w: no default program", ErrNotFound)
	}
	return list[0], nil
}

func (p *Program) attributionWindow() time.Duration {
	d := p.AttributionDays
	if d == 0 {
		d = 60
	}
	return time.Duration(d) * 24 * time.Hour
}

func (p *Program) hold() time.Duration {
	d := p.HoldDays
	if d == 0 {
		d = 30
	}
	return time.Duration(d) * 24 * time.Hour
}

// ---- codes ------------------------------------------------------------------------

var codeRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{2,31}$`)

func slug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
		if b.Len() >= 16 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

func randCode(n int) string {
	const alphabet = "abcdefghjkmnpqrstuvwxyz23456789"
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	for i := range buf {
		buf[i] = alphabet[int(buf[i])%len(alphabet)]
	}
	return string(buf)
}

// CreateCode adds a referral code for an agent; an empty code is made from
// the partner's name.
func (m *Manager) CreateCode(ctx context.Context, partnerID, code, label string) (*Code, error) {
	p, err := m.Partner(ctx, partnerID)
	if err != nil {
		return nil, err
	}
	if !p.Status.Live() {
		return nil, fmt.Errorf("%w: the partner is %s", ErrStatus, p.Status)
	}
	code = strings.ToLower(strings.TrimSpace(code))
	auto := code == ""
	for range 8 {
		if auto {
			base := slug(p.Name)
			if base == "" {
				base = "ref"
			}
			code = base + "-" + randCode(4)
		}
		if !codeRe.MatchString(code) {
			return nil, fmt.Errorf("%w: a code is 3–32 lowercase letters, digits and dashes", ErrInvalid)
		}
		c := &Code{ID: code, PartnerID: p.ID, Label: strings.TrimSpace(label), Active: true, CreatedAt: m.now()}
		err := m.create(ctx, c)
		if errors.Is(err, ErrDuplicate) {
			if auto {
				continue
			}
			return nil, fmt.Errorf("%w: the code %q is taken", ErrInvalid, code)
		}
		if err != nil {
			return nil, err
		}
		return c, nil
	}
	return nil, ErrConflict
}

// Code returns a referral code (case-insensitive).
func (m *Manager) Code(ctx context.Context, code string) (*Code, error) {
	return get[Code](ctx, m.store, kindCode, strings.ToLower(strings.TrimSpace(code)))
}

// Codes lists a partner's codes (every code with "").
func (m *Manager) Codes(ctx context.Context, partnerID string) ([]*Code, error) {
	out, _, err := find[Code](ctx, m.store, kindCode, Filter{K1: partnerID})
	return out, err
}

// SetCodeActive turns a code on or off.
func (m *Manager) SetCodeActive(ctx context.Context, code string, active bool) (*Code, error) {
	return change[Code](ctx, m, kindCode, strings.ToLower(code), func(c *Code) error { c.Active = active; return nil })
}

// ReferralLink is the share link of a code.
func (m *Manager) ReferralLink(code string) string { return m.baseURL + "/r/" + code }

// ---- attribution ------------------------------------------------------------------

// AttributeRequest attributes a new customer at signup.
type AttributeRequest struct {
	TenantID string
	// Code is the referral code (from the cookie or typed at signup).
	Code   string
	Source Source
	// ClickedAt is when the referral link was clicked (from the cookie);
	// it must be within the program's attribution window.
	ClickedAt time.Time
	// CustomerEmail is checked against the partner's (self-referral).
	CustomerEmail string
	// CustomerLabel is what the partner sees for the customer; default a
	// masked version of the billing customer's name.
	CustomerLabel string
}

// Attribute fixes a new customer's partner of record from a referral code.
// It refuses inactive codes and partners, paused programs, expired clicks
// and self-referrals (same tenant or email). A customer that already has a
// partner keeps it, except that a reseller replaces an agent (logged).
// Referrals from the partner's own email domain are flagged: their
// commissions wait for staff.
func (m *Manager) Attribute(ctx context.Context, req AttributeRequest) (*Attribution, error) {
	if req.TenantID == "" || req.Code == "" {
		return nil, fmt.Errorf("%w: a tenant and a code are required", ErrInvalid)
	}
	code, err := m.Code(ctx, req.Code)
	if err != nil || !code.Active {
		return nil, fmt.Errorf("%w: the referral code %q is not valid", ErrInvalid, req.Code)
	}
	p, err := m.Partner(ctx, code.PartnerID)
	if err != nil {
		return nil, err
	}
	if ok, why := m.CanEarn(ctx, p); !ok {
		return nil, fmt.Errorf("%w: %s", ErrDisabled, why)
	}
	var prog *Program
	if p.Kind == Agent {
		if prog, err = m.programOf(ctx, p); err != nil {
			return nil, err
		}
		if prog.Paused {
			return nil, fmt.Errorf("%w: the program is paused", ErrDisabled)
		}
		if !req.ClickedAt.IsZero() && m.now().Sub(req.ClickedAt) > prog.attributionWindow() {
			return nil, fmt.Errorf("%w: the referral click is older than the attribution window", ErrInvalid)
		}
	}
	if req.Source == "" {
		req.Source = SourceCode
	}
	req.Code = code.ID
	a, created, err := m.attribute(ctx, p, prog, req)
	if err != nil {
		return nil, err
	}
	if created {
		_, _ = change[Code](ctx, m, kindCode, code.ID, func(c *Code) error { c.Signups++; return nil })
	}
	return a, nil
}

// AttributeManual makes a partner the customer's partner of record (staff).
func (m *Manager) AttributeManual(ctx context.Context, tenantID, partnerID, by string) (*Attribution, error) {
	p, err := m.Partner(ctx, partnerID)
	if err != nil {
		return nil, err
	}
	if !p.Status.Live() {
		return nil, fmt.Errorf("%w: the partner is %s", ErrStatus, p.Status)
	}
	var prog *Program
	if p.Kind == Agent {
		prog, _ = m.programOf(ctx, p)
	}
	a, _, err := m.attribute(ctx, p, prog, AttributeRequest{TenantID: tenantID, Source: SourceManual})
	return a, err
}

func (m *Manager) attribute(ctx context.Context, p *Partner, prog *Program, req AttributeRequest) (*Attribution, bool, error) {
	if p.TenantID != "" && p.TenantID == req.TenantID {
		return nil, false, m.refuse(p, req, ErrSelfReferral, "the partner referred its own tenant")
	}
	set, err := m.Settings(ctx)
	if err != nil {
		return nil, false, err
	}
	email := strings.ToLower(strings.TrimSpace(req.CustomerEmail))
	label := req.CustomerLabel
	if m.billing != nil {
		if c, err := m.billing.CustomerByTenant(ctx, req.TenantID); err == nil {
			email = payPick(email, strings.ToLower(c.Email))
			label = payPick(label, mask(c.Name))
		}
	}
	label = payPick(label, "Customer "+mask(req.TenantID))
	flag := ""
	if email != "" {
		if email == p.Email {
			return nil, false, m.refuse(p, req, ErrSelfReferral, "the customer's email is the partner's")
		}
		if d := domainOf(email); d != "" && d == domainOf(p.Email) && !set.freeDomain(d) {
			flag = "same email domain as the partner"
		}
	}
	for range 4 {
		cur, err := m.AttributionFor(ctx, req.TenantID)
		switch {
		case errors.Is(err, ErrNotFound):
		case err != nil:
			return nil, false, err
		case cur.PartnerID == p.ID:
			return cur, false, nil
		case cur.PartnerKind == Agent && p.Kind != Agent:
			if _, err := m.EndAttribution(ctx, cur.ID, p.Kind.Label()+" "+p.Name+" became the partner of record"); err != nil {
				return nil, false, err
			}
		default:
			return nil, false, m.refuse(p, req, fmt.Errorf("%w: the customer already has a partner", ErrDuplicate), "already attributed to "+cur.PartnerID)
		}
		now := m.now()
		a := &Attribution{ID: newID("attr"), TenantID: req.TenantID, PartnerID: p.ID, PartnerKind: p.Kind, Code: req.Code,
			Source: req.Source, StartedAt: now, Flag: flag, CustomerLabel: label, CreatedAt: now}
		if prog != nil {
			a.ProgramID = prog.ID
		}
		if p.Kind == Reseller {
			a.Mode = p.Mode()
		}
		err = m.create(ctx, a)
		if errors.Is(err, ErrDuplicate) {
			continue // attributed concurrently: look again
		}
		if err != nil {
			return nil, false, err
		}
		m.dispatch(EventAttributed, Event{Partner: p, Attribution: a, Reason: flag})
		_, _ = m.Refresh(ctx, p.ID)
		return a, true, nil
	}
	return nil, false, ErrConflict
}

func (m *Manager) refuse(p *Partner, req AttributeRequest, err error, why string) error {
	m.dispatch(EventAttributionRefused, Event{Partner: p, Reason: why,
		Attribution: &Attribution{TenantID: req.TenantID, PartnerID: p.ID, Code: req.Code, Source: req.Source}})
	return err
}

// mask keeps the first letter of each word: "Acme Labs" → "A*** L***".
func mask(s string) string {
	words := strings.Fields(s)
	for i, w := range words {
		r := []rune(w)
		if len(r) > 1 {
			words[i] = string(r[0]) + strings.Repeat("*", min(len(r)-1, 6))
		}
	}
	return strings.Join(words, " ")
}

// EndAttribution closes a partner-of-record period.
func (m *Manager) EndAttribution(ctx context.Context, id, reason string) (*Attribution, error) {
	a, err := change[Attribution](ctx, m, kindAttribution, id, func(a *Attribution) error {
		if !a.Live() {
			return fmt.Errorf("%w: the attribution already ended", ErrStatus)
		}
		a.EndedAt, a.EndReason = m.now(), reason
		return nil
	})
	if err != nil {
		return nil, err
	}
	m.dispatch(EventAttributionEnded, Event{Attribution: a, Reason: reason})
	return a, nil
}

// AttributionFor is a customer's current partner of record.
func (m *Manager) AttributionFor(ctx context.Context, tenantID string) (*Attribution, error) {
	list, _, err := find[Attribution](ctx, m.store, kindAttribution, Filter{K1: tenantID, K2: "live", PerPage: 1})
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, ErrNotFound
	}
	return list[0], nil
}

// attributionAt is the attribution covering t for a customer.
func (m *Manager) attributionAt(ctx context.Context, tenantID string, t time.Time) (*Attribution, error) {
	list, _, err := find[Attribution](ctx, m.store, kindAttribution, Filter{K1: tenantID})
	if err != nil {
		return nil, err
	}
	for _, a := range list {
		if !a.StartedAt.After(t) && (a.EndedAt.IsZero() || a.EndedAt.After(t)) {
			return a, nil
		}
	}
	return nil, ErrNotFound
}

// AttributionQuery filters Attributions.
type AttributionQuery struct {
	PartnerID string
	TenantID  string
	Live      bool
	Search    string
	Page      int
	PerPage   int
}

// Attributions lists attributions, newest first.
func (m *Manager) Attributions(ctx context.Context, q AttributionQuery) ([]*Attribution, int, error) {
	f := Filter{K1: q.TenantID, K3: q.PartnerID, Search: q.Search, Page: q.Page, PerPage: q.PerPage}
	if q.Live {
		f.K2 = "live"
	}
	return find[Attribution](ctx, m.store, kindAttribution, f)
}

// Attribution returns one attribution.
func (m *Manager) Attribution(ctx context.Context, id string) (*Attribution, error) {
	return get[Attribution](ctx, m.store, kindAttribution, id)
}

// ---- the referral cookie -------------------------------------------------------------

// Referral is what the attribution cookie holds.
type Referral struct {
	Code      string
	ClickedAt time.Time
}

func (m *Manager) readCookie(r *http.Request) (Referral, bool) {
	ck, err := r.Cookie(m.cookie)
	if err != nil {
		return Referral{}, false
	}
	code, at, ok := strings.Cut(ck.Value, ".")
	ms, err := strconv.ParseInt(at, 10, 64)
	if !ok || err != nil || !codeRe.MatchString(code) {
		return Referral{}, false
	}
	return Referral{Code: code, ClickedAt: time.UnixMilli(ms)}, true
}

// ReferralFrom reads the attribution cookie of a request.
func (m *Manager) ReferralFrom(r *http.Request) (Referral, bool) { return m.readCookie(r) }

// track records a click on a code and sets the cookie (keeping an earlier
// one under first-touch programs). It reports whether the code was valid.
func (m *Manager) track(ctx context.Context, w http.ResponseWriter, r *http.Request, raw string) bool {
	code, err := m.Code(ctx, raw)
	if err != nil || !code.Active {
		return false
	}
	p, err := m.Partner(ctx, code.PartnerID)
	if err != nil || p.Status != Active {
		return false
	}
	window := 60 * 24 * time.Hour
	if p.Kind == Agent {
		prog, err := m.programOf(ctx, p)
		if err != nil || prog.Paused {
			return false
		}
		window = prog.attributionWindow()
		if prev, ok := m.readCookie(r); ok && prog.Touch == FirstTouch && m.now().Sub(prev.ClickedAt) < window {
			return true
		}
	}
	_, _ = change[Code](ctx, m, kindCode, code.ID, func(c *Code) error { c.Clicks++; return nil })
	http.SetCookie(w, &http.Cookie{Name: m.cookie, Value: code.ID + "." + strconv.FormatInt(m.now().UnixMilli(), 10),
		Path: "/", MaxAge: int(window.Seconds()), HttpOnly: true, Secure: r.TLS != nil || strings.HasPrefix(m.baseURL, "https://"),
		SameSite: http.SameSiteLaxMode})
	return true
}

// TrackReferrals is middleware that sets the attribution cookie for
// ?ref=CODE on any page.
func (m *Manager) TrackReferrals(c *gcontext.Context) error {
	if ref := c.Request.URL.Query().Get("ref"); ref != "" && c.Request.Method == http.MethodGet {
		m.track(c.Context(), &c.Response, c.Request, ref)
	}
	return c.Next()
}

// AttributeHTTP attributes a customer at signup from the request: a code
// typed in the signup form (field "referral_code") wins over the cookie.
func (m *Manager) AttributeHTTP(ctx context.Context, r *http.Request, tenantID, customerEmail string) (*Attribution, error) {
	if typed := strings.TrimSpace(r.FormValue("referral_code")); typed != "" {
		return m.Attribute(ctx, AttributeRequest{TenantID: tenantID, Code: typed, Source: SourceCode, CustomerEmail: customerEmail})
	}
	ref, ok := m.readCookie(r)
	if !ok {
		return nil, ErrNotFound
	}
	return m.Attribute(ctx, AttributeRequest{TenantID: tenantID, Code: ref.Code, Source: SourceLink, ClickedAt: ref.ClickedAt,
		CustomerEmail: customerEmail})
}
