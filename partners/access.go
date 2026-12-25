package partners

import (
	"context"
	"crypto/hmac"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Delegated admin access (GDAP-style): a reseller asks for a role in its
// customer's panel for some days; the customer approves (or declines) in
// its own panel and can revoke at any time. The access ends by itself when
// it expires, when the customer changes partner, and when the partner is
// suspended (paused) or terminated (revoked).
//
// Partner users open the customer's panel with a signed token
// (DelegationToken) that the customer panel checks on every request
// (VerifyDelegation, wired by panels.DelegatedAccess into gofilament's
// Panel.DelegatedAccess): they act as themselves, restricted to the role,
// with a banner, and the audit log records both identities.

// RequestAccess is a reseller asking for delegated access to a customer.
func (m *Manager) RequestAccess(ctx context.Context, partnerID, tenantID, role string, days int, note, by string) (*AccessGrant, error) {
	p, err := m.Partner(ctx, partnerID)
	if err != nil {
		return nil, err
	}
	if p.Kind != Reseller {
		return nil, fmt.Errorf("%w: resellers ask for access to their customers", ErrInvalid)
	}
	if ok, why := m.CanEarn(ctx, p); !ok {
		return nil, fmt.Errorf("%w: %s", ErrStatus, why)
	}
	if a, err := m.AttributionFor(ctx, tenantID); err != nil || a.PartnerID != p.ID {
		return nil, fmt.Errorf("%w: not your customer", ErrNotFound)
	}
	role = strings.TrimSpace(role)
	if role == "" {
		return nil, fmt.Errorf("%w: choose a role", ErrInvalid)
	}
	if len(m.accessRoles) > 0 {
		if _, ok := m.accessRoles[role]; !ok {
			return nil, fmt.Errorf("%w: role %q can't be delegated", ErrInvalid, role)
		}
	}
	set, err := m.Settings(ctx)
	if err != nil {
		return nil, err
	}
	maxDays := set.MaxAccessDays
	if maxDays <= 0 {
		maxDays = 90
	}
	if days <= 0 || days > maxDays {
		return nil, fmt.Errorf("%w: access lasts 1 to %d days", ErrInvalid, maxDays)
	}
	now := m.now()
	open, _, err := find[AccessGrant](ctx, m.store, kindAccess, Filter{K1: p.ID, K3: tenantID, K2In: []string{string(AccessRequested), string(AccessActive)}})
	if err != nil {
		return nil, err
	}
	for _, g := range open {
		if g.Role == role && (g.Status == AccessRequested || g.Live(now)) {
			return nil, fmt.Errorf("%w: you already have or asked for this access", ErrDuplicate)
		}
	}
	g := &AccessGrant{ID: newID("acs"), PartnerID: p.ID, TenantID: tenantID, Role: role, Days: days, Note: strings.TrimSpace(note),
		Status: AccessRequested, RequestedBy: by, CreatedAt: now}
	if err := m.create(ctx, g); err != nil {
		return nil, err
	}
	m.dispatch(EventAccessRequested, Event{Partner: p, Access: g})
	return g, nil
}

// NewCustomerAccess is the access a reseller has to a customer it creates
// (Options.NewCustomerAccess).
type NewCustomerAccess struct {
	Role string // one of Options.AccessRoles
	Days int
}

// grantNewCustomer gives the reseller that created a customer the app's
// NewCustomerAccess there.
func (m *Manager) grantNewCustomer(ctx context.Context, p *Partner, tenantID string) (*AccessGrant, error) {
	now := m.now()
	g := &AccessGrant{ID: newID("acs"), PartnerID: p.ID, TenantID: tenantID, Role: m.newAccess.Role, Days: m.newAccess.Days,
		Note: "Set up the new account", Status: AccessActive, RequestedBy: p.Name, ApprovedBy: "system", ApprovedAt: now,
		ExpiresAt: now.AddDate(0, 0, m.newAccess.Days), CreatedAt: now}
	if err := m.create(ctx, g); err != nil {
		return nil, err
	}
	m.dispatch(EventAccessApproved, Event{Partner: p, Access: g, Reason: "new customer"})
	return g, nil
}

// AccessRoles are the roles partners may ask for (Options.AccessRoles).
func (m *Manager) AccessRoles() map[string]string { return m.accessRoles }

// Access returns a grant.
func (m *Manager) Access(ctx context.Context, id string) (*AccessGrant, error) {
	return get[AccessGrant](ctx, m.store, kindAccess, id)
}

// AccessQuery filters AccessGrants.
type AccessQuery struct {
	PartnerID string
	TenantID  string
	Status    AccessStatus
	Page      int
	PerPage   int
}

// AccessGrants lists grants, newest first.
func (m *Manager) AccessGrants(ctx context.Context, q AccessQuery) ([]*AccessGrant, int, error) {
	return find[AccessGrant](ctx, m.store, kindAccess, Filter{K1: q.PartnerID, K2: string(q.Status), K3: q.TenantID, Page: q.Page,
		PerPage: q.PerPage})
}

// ApproveAccess is the customer approving a request: the access starts now
// and lasts the requested days.
func (m *Manager) ApproveAccess(ctx context.Context, id, tenantID, by string) (*AccessGrant, error) {
	g, err := change[AccessGrant](ctx, m, kindAccess, id, func(g *AccessGrant) error {
		if g.TenantID != tenantID {
			return ErrNotFound
		}
		if g.Status != AccessRequested {
			return fmt.Errorf("%w: the request is %s", ErrStatus, g.Status)
		}
		now := m.now()
		g.Status, g.ApprovedBy, g.ApprovedAt, g.ExpiresAt = AccessActive, by, now, now.AddDate(0, 0, g.Days)
		return nil
	})
	if err != nil {
		return nil, err
	}
	p, _ := m.Partner(ctx, g.PartnerID)
	m.dispatch(EventAccessApproved, Event{Partner: p, Access: g})
	return g, nil
}

// DeclineAccess is the customer declining a request.
func (m *Manager) DeclineAccess(ctx context.Context, id, tenantID, by string) (*AccessGrant, error) {
	return m.endAccess(ctx, id, func(g *AccessGrant) error {
		if g.TenantID != tenantID {
			return ErrNotFound
		}
		if g.Status != AccessRequested {
			return fmt.Errorf("%w: the request is %s", ErrStatus, g.Status)
		}
		return nil
	}, AccessDeclined, by, "declined")
}

// RevokeAccess ends a grant: by the customer (tenantID set), the partner
// (partnerID set) or staff (both empty).
func (m *Manager) RevokeAccess(ctx context.Context, id, tenantID, partnerID, by, reason string) (*AccessGrant, error) {
	return m.endAccess(ctx, id, func(g *AccessGrant) error {
		if (tenantID != "" && g.TenantID != tenantID) || (partnerID != "" && g.PartnerID != partnerID) {
			return ErrNotFound
		}
		if g.Status != AccessActive && g.Status != AccessRequested {
			return fmt.Errorf("%w: the access is %s", ErrStatus, g.Status)
		}
		return nil
	}, AccessRevoked, by, payPick(reason, "revoked"))
}

func (m *Manager) endAccess(ctx context.Context, id string, check func(g *AccessGrant) error, st AccessStatus, by, reason string) (*AccessGrant, error) {
	g, err := change[AccessGrant](ctx, m, kindAccess, id, func(g *AccessGrant) error {
		if err := check(g); err != nil {
			return err
		}
		g.Status, g.EndedBy, g.EndedAt, g.EndReason = st, by, m.now(), reason
		return nil
	})
	if err != nil {
		return nil, err
	}
	p, _ := m.Partner(ctx, g.PartnerID)
	m.dispatch(EventAccessEnded, Event{Partner: p, Access: g, Reason: reason})
	return g, nil
}

// endAllAccess revokes a partner's open grants (for one tenant, or all
// with tenantID "").
func (m *Manager) endAllAccess(ctx context.Context, partnerID, tenantID, reason string) error {
	list, _, err := find[AccessGrant](ctx, m.store, kindAccess, Filter{K1: partnerID, K3: tenantID,
		K2In: []string{string(AccessRequested), string(AccessActive)}})
	if err != nil {
		return err
	}
	for _, g := range list {
		if _, err := m.endAccess(ctx, g.ID, func(*AccessGrant) error { return nil }, AccessRevoked, "system", reason); err != nil &&
			!errors.Is(err, ErrStatus) {
			return err
		}
	}
	return nil
}

// expireAccess marks grants past their end expired.
func (m *Manager) expireAccess(ctx context.Context) (int, error) {
	list, _, err := find[AccessGrant](ctx, m.store, kindAccess, Filter{K2: string(AccessActive), DueBy: m.now()})
	if err != nil {
		return 0, err
	}
	for _, g := range list {
		if _, err := m.endAccess(ctx, g.ID, func(g *AccessGrant) error {
			if g.Status != AccessActive {
				return ErrStatus
			}
			return nil
		}, AccessExpired, "system", "expired"); err != nil && !errors.Is(err, ErrStatus) {
			return 0, err
		}
	}
	return len(list), nil
}

// ---- tokens ------------------------------------------------------------------------

// Delegate is the partner user who opens a customer's panel.
type Delegate struct {
	ID    string `json:"u"`
	Name  string `json:"n"`
	Email string `json:"e,omitempty"`
}

// Delegation is a verified delegated session (what gofilament's
// filament.Delegation is filled from).
type Delegation struct {
	GrantID     string
	Delegate    Delegate
	PartnerID   string
	PartnerName string
	TenantID    string
	TenantName  string
	Role        string
	ExpiresAt   time.Time
}

type tokenBody struct {
	Grant string `json:"g"`
	Delegate
	Exp int64 `json:"x"`
}

const tokenTTL = 12 * time.Hour

// DelegationToken is a signed token (valid 12 hours, never past the grant)
// for a partner user to open the customer's panel with an active grant.
// Options.LinkKey must be set.
func (m *Manager) DelegationToken(ctx context.Context, grantID string, u Delegate) (string, error) {
	if len(m.linkKey) == 0 {
		return "", fmt.Errorf("%w: Options.LinkKey is required to sign access tokens", ErrDisabled)
	}
	g, err := m.Access(ctx, grantID)
	if err != nil {
		return "", err
	}
	now := m.now()
	if !g.Live(now) {
		return "", fmt.Errorf("%w: the access is %s", ErrStatus, g.Status)
	}
	if u.ID == "" {
		return "", fmt.Errorf("%w: who opens the panel is required", ErrInvalid)
	}
	exp := now.Add(tokenTTL)
	if g.ExpiresAt.Before(exp) {
		exp = g.ExpiresAt
	}
	b, err := json.Marshal(tokenBody{Grant: g.ID, Delegate: u, Exp: exp.Unix()})
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(b)
	return payload + "." + m.sign("delegate", payload), nil
}

// VerifyDelegation checks a token on every request of a delegated session:
// its signature and expiry, that the grant is still active, and that the
// partner is live and still the customer's partner.
func (m *Manager) VerifyDelegation(ctx context.Context, token string) (*Delegation, error) {
	payload, sig, ok := strings.Cut(token, ".")
	if !ok || len(m.linkKey) == 0 || !hmac.Equal([]byte(sig), []byte(m.sign("delegate", payload))) {
		return nil, fmt.Errorf("%w: invalid token", ErrInvalid)
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid token", ErrInvalid)
	}
	var tb tokenBody
	if err := json.Unmarshal(raw, &tb); err != nil {
		return nil, fmt.Errorf("%w: invalid token", ErrInvalid)
	}
	now := m.now()
	if now.Unix() >= tb.Exp {
		return nil, fmt.Errorf("%w: the token expired", ErrStatus)
	}
	g, err := m.Access(ctx, tb.Grant)
	if err != nil || !g.Live(now) {
		return nil, fmt.Errorf("%w: the access has ended", ErrStatus)
	}
	p, err := m.Partner(ctx, g.PartnerID)
	if err != nil || !p.Status.Live() {
		return nil, fmt.Errorf("%w: the partner can't act now", ErrStatus)
	}
	if a, err := m.AttributionFor(ctx, g.TenantID); err != nil || a.PartnerID != p.ID {
		return nil, fmt.Errorf("%w: no longer the customer's partner", ErrStatus)
	}
	d := &Delegation{GrantID: g.ID, Delegate: tb.Delegate, PartnerID: p.ID, PartnerName: p.Name, TenantID: g.TenantID,
		TenantName: g.TenantID, Role: g.Role, ExpiresAt: time.Unix(tb.Exp, 0)}
	if m.billing != nil {
		if c, err := m.billing.CustomerByTenant(ctx, g.TenantID); err == nil && c.Name != "" {
			d.TenantName = c.Name
		}
	}
	return d, nil
}

// Delegations are the client workspaces partner partnerID can work in now,
// for its user u (an AI connector's delegated client tools): its active,
// unexpired grants whose customer it still looks after, as VerifyDelegation
// would accept them. A partner that can't act gets none.
func (m *Manager) Delegations(ctx context.Context, partnerID string, u Delegate) ([]*Delegation, error) {
	if u.ID == "" {
		return nil, fmt.Errorf("%w: who acts is required", ErrInvalid)
	}
	p, err := m.Partner(ctx, partnerID)
	if err != nil {
		return nil, err
	}
	if !p.Status.Live() {
		return nil, nil
	}
	grants, _, err := m.AccessGrants(ctx, AccessQuery{PartnerID: p.ID, Status: AccessActive})
	if err != nil {
		return nil, err
	}
	now := m.now()
	var out []*Delegation
	for _, g := range grants {
		if !g.Live(now) {
			continue
		}
		if a, err := m.AttributionFor(ctx, g.TenantID); err != nil || a.PartnerID != p.ID {
			continue
		}
		d := &Delegation{GrantID: g.ID, Delegate: u, PartnerID: p.ID, PartnerName: p.Name, TenantID: g.TenantID,
			TenantName: g.TenantID, Role: g.Role, ExpiresAt: g.ExpiresAt}
		if m.billing != nil {
			if c, err := m.billing.CustomerByTenant(ctx, g.TenantID); err == nil && c.Name != "" {
				d.TenantName = c.Name
			}
		}
		out = append(out, d)
	}
	return out, nil
}
