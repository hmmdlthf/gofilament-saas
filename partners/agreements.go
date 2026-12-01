package partners

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// AgreementKeyPartner is the partner agreement every partner accepts
// during onboarding.
const AgreementKeyPartner = "partner"

var agreementKey = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// PublishAgreement adds a new version of an agreement (kind, key and, for
// custom terms, partner or tier). Versions are never edited: partners who
// accepted an earlier one keep that record. With Required, partners must
// accept this version too, and are restricted after Deadline until they
// do.
func (m *Manager) PublishAgreement(ctx context.Context, a Agreement) (*Agreement, error) {
	a.Key = strings.TrimSpace(a.Key)
	if a.Key == "" {
		a.Key = AgreementKeyPartner
	}
	if !agreementKey.MatchString(a.Key) {
		return nil, fmt.Errorf("%w: agreement key %q", ErrInvalid, a.Key)
	}
	a.Title, a.Body = strings.TrimSpace(a.Title), strings.TrimSpace(a.Body)
	if a.Title == "" || a.Body == "" {
		return nil, fmt.Errorf("%w: an agreement needs a title and a text", ErrInvalid)
	}
	if a.PartnerID != "" {
		p, err := m.Partner(ctx, a.PartnerID)
		if err != nil {
			return nil, fmt.Errorf("%w: partner %q", ErrInvalid, a.PartnerID)
		}
		a.Kind = p.Kind
	}
	if !m.Enabled(a.Kind) {
		return nil, fmt.Errorf("%w: %s partners", ErrDisabled, a.Kind)
	}
	if a.TierID != "" {
		if t, err := m.Tier(ctx, a.TierID); err != nil || t.Kind != a.Kind {
			return nil, fmt.Errorf("%w: tier %q is not a %s tier", ErrInvalid, a.TierID, a.Kind)
		}
	}
	if !a.Deadline.IsZero() && !a.Required {
		return nil, fmt.Errorf("%w: a deadline needs the version to be required", ErrInvalid)
	}
	for range 8 {
		prev, _, err := find[Agreement](ctx, m.store, kindAgreement, Filter{K1: string(a.Kind), K2: a.Key, K3: a.PartnerID})
		if err != nil {
			return nil, err
		}
		n := 0
		for _, x := range prev {
			if x.PartnerID == a.PartnerID && x.TierID == a.TierID {
				n = max(n, x.VersionNo)
			}
		}
		c := a
		c.ID, c.VersionNo, c.CreatedAt = newID("agr"), n+1, m.now()
		err = m.create(ctx, &c)
		if errors.Is(err, ErrDuplicate) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return &c, nil
	}
	return nil, ErrConflict
}

// Agreement returns an agreement version.
func (m *Manager) Agreement(ctx context.Context, id string) (*Agreement, error) {
	return get[Agreement](ctx, m.store, kindAgreement, id)
}

// AgreementQuery filters Agreements.
type AgreementQuery struct {
	Kind      Kind
	Key       string
	PartnerID string
	Search    string
	Page      int
	PerPage   int
}

// Agreements lists agreement versions, newest first.
func (m *Manager) Agreements(ctx context.Context, q AgreementQuery) ([]*Agreement, int, error) {
	return find[Agreement](ctx, m.store, kindAgreement, Filter{K1: string(q.Kind), K2: q.Key, K3: q.PartnerID,
		Search: q.Search, Page: q.Page, PerPage: q.PerPage})
}

// CurrentAgreements are the latest version of each agreement that applies
// to the partner: its own custom terms first, then its tier's, then the
// kind's.
func (m *Manager) CurrentAgreements(ctx context.Context, p *Partner) ([]*Agreement, error) {
	all, _, err := find[Agreement](ctx, m.store, kindAgreement, Filter{K1: string(p.Kind)})
	if err != nil {
		return nil, err
	}
	best := map[string]*Agreement{}
	rank := func(a *Agreement) int {
		switch {
		case a.PartnerID != "":
			return 3
		case a.TierID != "":
			return 2
		}
		return 1
	}
	for _, a := range all {
		if (a.PartnerID != "" && a.PartnerID != p.ID) || (a.TierID != "" && a.TierID != p.TierID) {
			continue
		}
		cur := best[a.Key]
		if cur == nil || rank(a) > rank(cur) || (rank(a) == rank(cur) && a.VersionNo > cur.VersionNo) {
			best[a.Key] = a
		}
	}
	out := make([]*Agreement, 0, len(best))
	for _, a := range best {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].Key == AgreementKeyPartner) != (out[j].Key == AgreementKeyPartner) {
			return out[i].Key == AgreementKeyPartner
		}
		return out[i].Key < out[j].Key
	})
	return out, nil
}

// Acceptances lists a partner's acceptance records, newest first.
func (m *Manager) Acceptances(ctx context.Context, partnerID string) ([]*Acceptance, error) {
	out, _, err := find[Acceptance](ctx, m.store, kindAcceptance, Filter{K1: partnerID})
	return out, err
}

// AllAcceptances lists acceptance records (filter by K1 = partner id, K2 =
// agreement key).
func (m *Manager) AllAcceptances(ctx context.Context, f Filter) ([]*Acceptance, int, error) {
	return find[Acceptance](ctx, m.store, kindAcceptance, f)
}

// Acceptance returns an acceptance record.
func (m *Manager) Acceptance(ctx context.Context, id string) (*Acceptance, error) {
	return get[Acceptance](ctx, m.store, kindAcceptance, id)
}

// PendingAgreements are the current agreements the partner still has to
// accept: one never accepted in any version, or a required version not yet
// accepted.
func (m *Manager) PendingAgreements(ctx context.Context, partnerID string) ([]*Agreement, error) {
	p, err := m.Partner(ctx, partnerID)
	if err != nil {
		return nil, err
	}
	cur, err := m.CurrentAgreements(ctx, p)
	if err != nil {
		return nil, err
	}
	acc, err := m.Acceptances(ctx, partnerID)
	if err != nil {
		return nil, err
	}
	var out []*Agreement
	for _, a := range cur {
		ok := false
		for _, x := range acc {
			ok = ok || x.AgreementID == a.ID || (!a.Required && x.Key == a.Key)
		}
		if !ok {
			out = append(out, a)
		}
	}
	return out, nil
}

// Restricted says why a partner can't take new orders or referrals because
// a required agreement is past its deadline, or "".
func (m *Manager) Restricted(ctx context.Context, partnerID string) (string, error) {
	pending, err := m.PendingAgreements(ctx, partnerID)
	if err != nil {
		return "", err
	}
	now := m.now()
	for _, a := range pending {
		if a.Required && !a.Deadline.IsZero() && now.After(a.Deadline) {
			return fmt.Sprintf("%s (version %d) was due on %s", a.Title, a.VersionNo, a.Deadline.Format("2 Jan 2006")), nil
		}
	}
	return "", nil
}

func pct(bp int) string {
	s := fmt.Sprintf("%.2f", float64(bp)/100)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	return s + "%"
}

// Vars are the variables an agreement is rendered with for a partner.
func (m *Manager) Vars(ctx context.Context, p *Partner, a *Agreement) map[string]string {
	v := map[string]string{
		"partner.name": p.Name, "partner.kind": p.Kind.Label(), "partner.email": p.Email, "partner.country": p.Country,
		"partner.address": p.Address, "partner.tax_id": p.TaxID, "date": m.now().Format("2 January 2006"),
		"tier.name": "", "tier.discount": "0%", "commission.rate": "", "payment_terms": "Due on receipt",
	}
	tierRate := 0
	if t, err := m.Tier(ctx, p.TierID); err == nil {
		v["tier.name"], v["tier.discount"], tierRate = t.Name, pct(t.Discount), t.CommissionRate
		if t.PaymentTermsDays > 0 {
			v["payment_terms"] = fmt.Sprintf("Net %d", t.PaymentTermsDays)
		}
	}
	// the rate the agent earns: the program's general percent rule, or the
	// tier's rate when that rule leaves it to the tier (as commissions do)
	if p.Kind == Agent {
		if prog, err := m.programOf(ctx, p); err == nil {
			if r := pickRule(prog.Rules, "", p.TierID); r != nil && r.Type == Percent {
				if r.Rate > 0 {
					v["commission.rate"] = pct(r.Rate)
				} else if tierRate > 0 {
					v["commission.rate"] = pct(tierRate)
				}
			}
		}
	}
	if v["commission.rate"] == "" && tierRate > 0 {
		v["commission.rate"] = pct(tierRate)
	}
	if a != nil {
		for k, x := range a.Vars {
			v[k] = x
		}
	}
	for k, x := range p.Vars {
		v[k] = x
	}
	return v
}

var varRe = regexp.MustCompile(`\{\{\s*([a-zA-Z0-9_.]+)\s*\}\}`)

// Render is an agreement's text with the partner's variables filled in.
func (m *Manager) Render(ctx context.Context, a *Agreement, p *Partner) string {
	vars := m.Vars(ctx, p, a)
	return varRe.ReplaceAllStringFunc(a.Body, func(s string) string {
		k := varRe.FindStringSubmatch(s)[1]
		if v, ok := vars[k]; ok {
			return v
		}
		return s
	})
}

// AcceptInfo identifies who accepted, for the record.
type AcceptInfo struct {
	UserID    string
	UserName  string
	IP        string
	UserAgent string
}

// Accept records a partner user accepting an agreement version that
// applies to the partner. The rendered text and its SHA-256 are kept.
func (m *Manager) Accept(ctx context.Context, partnerID, agreementID string, info AcceptInfo) (*Acceptance, error) {
	p, err := m.Partner(ctx, partnerID)
	if err != nil {
		return nil, err
	}
	if !p.Status.Live() {
		return nil, fmt.Errorf("%w: the partner is %s", ErrStatus, p.Status)
	}
	if strings.TrimSpace(info.UserID) == "" {
		return nil, fmt.Errorf("%w: who accepted is required", ErrInvalid)
	}
	a, err := m.Agreement(ctx, agreementID)
	if err != nil {
		return nil, err
	}
	cur, err := m.CurrentAgreements(ctx, p)
	if err != nil {
		return nil, err
	}
	current := false
	for _, c := range cur {
		current = current || c.ID == a.ID
	}
	if !current {
		return nil, fmt.Errorf("%w: this is not the current version for the partner", ErrInvalid)
	}
	text := m.Render(ctx, a, p)
	sum := sha256.Sum256([]byte(text))
	acc := &Acceptance{ID: newID("acc"), PartnerID: p.ID, AgreementID: a.ID, Key: a.Key, VersionNo: a.VersionNo, Title: a.Title,
		Text: text, Hash: hex.EncodeToString(sum[:]), UserID: info.UserID, UserName: info.UserName, IP: info.IP,
		UserAgent: info.UserAgent, AcceptedAt: m.now()}
	if m.archive != nil {
		if path, err := m.archive(ctx, acc); err != nil {
			m.log.Error("partners: archive acceptance", "partner", p.ID, "agreement", a.ID, "error", err)
		} else {
			acc.CopyPath = path
		}
	}
	if err := m.create(ctx, acc); err != nil {
		return nil, err
	}
	_, _ = change[Partner](ctx, m, kindPartner, p.ID, func(p *Partner) error {
		p.log(acc.AcceptedAt, payPick(info.UserName, info.UserID), fmt.Sprintf("Accepted %s (version %d)", a.Title, a.VersionNo))
		return nil
	})
	m.dispatch(EventAgreementAccepted, Event{Partner: p, Acceptance: acc})
	if _, err := m.Refresh(ctx, p.ID); err != nil {
		return nil, err
	}
	return acc, nil
}

// Countersign records staff signing an acceptance.
func (m *Manager) Countersign(ctx context.Context, acceptanceID, by string) (*Acceptance, error) {
	return change[Acceptance](ctx, m, kindAcceptance, acceptanceID, func(a *Acceptance) error {
		if !a.CountersignedAt.IsZero() {
			return fmt.Errorf("%w: already countersigned", ErrStatus)
		}
		a.CountersignedBy, a.CountersignedAt = by, m.now()
		return nil
	})
}

// Verify reports whether an acceptance's text still matches its hash.
func (a *Acceptance) Verify() bool {
	sum := sha256.Sum256([]byte(a.Text))
	return hex.EncodeToString(sum[:]) == a.Hash
}

func payPick(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
