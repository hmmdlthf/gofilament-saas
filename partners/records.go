package partners

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// Doc kinds.
const (
	kindPartner     = "partner"
	kindInvite      = "invite"
	kindAgreement   = "agreement"
	kindAcceptance  = "acceptance"
	kindTier        = "tier"
	kindProgram     = "program"
	kindCode        = "code"
	kindAttribution = "attribution"
	kindCommission  = "commission"
	kindPayout      = "payout"
	kindSettings    = "settings"
	kindCustInvite  = "customer_invite"
	kindPriceList   = "price_list"
	kindCharge      = "charge"
	kindStatement   = "statement"
	kindTransfer    = "transfer"
	kindAccess      = "access"
)

// record is a type kept as a Doc.
type record interface {
	doc() Doc
	ver() *int
}

func lower(s ...string) string { return strings.ToLower(strings.Join(s, " ")) }

func (p *Partner) ver() *int { return &p.Version }
func (p *Partner) doc() Doc {
	d := Doc{Kind: kindPartner, ID: p.ID, K1: string(p.Kind), K2: string(p.Status), K3: p.TenantID,
		K4: strings.ToLower(p.Email), Search: lower(p.Name, p.Email, p.Country, p.TaxID, p.Contact), CreatedAt: p.CreatedAt}
	if p.TenantID != "" {
		d.Uniq = "tenant:" + p.TenantID
	}
	return d
}

func (i *Invite) ver() *int { return &i.Version }
func (i *Invite) doc() Doc {
	return Doc{Kind: kindInvite, ID: i.ID, K1: string(i.Kind), K2: strings.ToLower(i.Email), Search: lower(i.Email, i.Name),
		CreatedAt: i.CreatedAt}
}

func (a *Agreement) ver() *int { return &a.Version }
func (a *Agreement) doc() Doc {
	return Doc{Kind: kindAgreement, ID: a.ID, K1: string(a.Kind), K2: a.Key, K3: a.PartnerID, Search: lower(a.Title, a.Key),
		Uniq: string(a.Kind) + ":" + a.Key + ":" + a.PartnerID + ":" + a.TierID + ":" + itoa(a.VersionNo), CreatedAt: a.CreatedAt}
}

func (a *Acceptance) ver() *int { return &a.Version }
func (a *Acceptance) doc() Doc {
	return Doc{Kind: kindAcceptance, ID: a.ID, K1: a.PartnerID, K2: a.Key, K3: a.AgreementID, Search: lower(a.Title, a.UserName),
		CreatedAt: a.AcceptedAt}
}

func (t *Tier) ver() *int { return &t.Version }
func (t *Tier) doc() Doc {
	return Doc{Kind: kindTier, ID: t.ID, K1: string(t.Kind), Uniq: string(t.Kind) + ":" + t.Key, Search: lower(t.Name, t.Key),
		CreatedAt: t.CreatedAt}
}

func (p *Program) ver() *int { return &p.Version }
func (p *Program) doc() Doc {
	d := Doc{Kind: kindProgram, ID: p.ID, Search: lower(p.Name), CreatedAt: p.CreatedAt}
	if p.Default {
		d.K1 = "default"
	}
	return d
}

func (c *Code) ver() *int { return &c.Version }
func (c *Code) doc() Doc {
	return Doc{Kind: kindCode, ID: c.ID, K1: c.PartnerID, Search: lower(c.Label), CreatedAt: c.CreatedAt}
}

func (a *Attribution) ver() *int { return &a.Version }
func (a *Attribution) doc() Doc {
	d := Doc{Kind: kindAttribution, ID: a.ID, K1: a.TenantID, K2: "ended", K3: a.PartnerID, K4: a.Code,
		Search: lower(a.TenantID, a.CustomerLabel), CreatedAt: a.CreatedAt}
	if a.Live() {
		d.K2, d.Uniq = "live", a.TenantID
	}
	return d
}

func (c *Commission) ver() *int { return &c.Version }
func (c *Commission) doc() Doc {
	d := Doc{Kind: kindCommission, ID: c.ID, K1: c.PartnerID, K2: string(c.Status), K3: c.InvoiceID, K4: c.AttributionID,
		Uniq: c.InvoiceID + ":" + c.PartnerID, Search: lower(c.InvoiceNumber, c.TenantID), CreatedAt: c.CreatedAt}
	if c.Status == Pending {
		d.Due = c.HoldUntil
	}
	return d
}

func (p *Payout) ver() *int { return &p.Version }
func (p *Payout) doc() Doc {
	return Doc{Kind: kindPayout, ID: p.ID, K1: p.PartnerID, K2: p.Currency, K3: p.PaymentPayoutID, K4: p.BatchID,
		Search: lower(p.Reference, p.Method), CreatedAt: p.CreatedAt}
}

func (i *CustomerInvite) ver() *int { return &i.Version }
func (i *CustomerInvite) doc() Doc {
	return Doc{Kind: kindCustInvite, ID: i.ID, K1: i.PartnerID, K2: string(i.Status), K3: i.TenantID, K4: strings.ToLower(i.Email),
		Search: lower(i.Email, i.Name), CreatedAt: i.CreatedAt}
}

func (l *PriceList) ver() *int { return &l.Version }
func (l *PriceList) doc() Doc {
	return Doc{Kind: kindPriceList, ID: l.ID, K1: "owner:" + l.OwnerID, K2: l.TierID, K3: l.PartnerID, Search: lower(l.Name), CreatedAt: l.CreatedAt}
}

func (c *Charge) ver() *int { return &c.Version }
func (c *Charge) doc() Doc {
	st := "open"
	if c.StatementID != "" {
		st = "billed"
	}
	return Doc{Kind: kindCharge, ID: c.ID, K1: c.BuyerID, K2: st, K3: "seller:" + c.SellerID, K4: c.StatementID, Uniq: c.Ref,
		Search: lower(c.Description, c.TenantID), CreatedAt: c.CreatedAt}
}

func (s *Statement) ver() *int { return &s.Version }
func (s *Statement) doc() Doc {
	d := Doc{Kind: kindStatement, ID: s.ID, K1: s.BuyerID, K2: string(s.Status), K3: "seller:" + s.SellerID, K4: s.InvoiceID,
		Search: lower(s.InvoiceNumber, s.Month), CreatedAt: s.CreatedAt}
	if s.Status == StatementOpen {
		d.Due = s.DueAt
	}
	return d
}

func (t *Transfer) ver() *int { return &t.Version }
func (t *Transfer) doc() Doc {
	d := Doc{Kind: kindTransfer, ID: t.ID, K1: t.TenantID, K2: string(t.Status), K3: "from:" + t.FromPartnerID, K4: "to:" + t.ToPartnerID,
		Search: lower(t.CustomerLabel, t.TenantID), CreatedAt: t.CreatedAt}
	if t.Open() {
		d.Uniq = "open:" + t.TenantID // one open transfer per customer
	}
	if t.Status == TransferScheduled {
		d.Due = t.EffectiveAt
	}
	return d
}

func (g *AccessGrant) ver() *int { return &g.Version }
func (g *AccessGrant) doc() Doc {
	d := Doc{Kind: kindAccess, ID: g.ID, K1: g.PartnerID, K2: string(g.Status), K3: g.TenantID, Search: lower(g.Role, g.TenantID),
		CreatedAt: g.CreatedAt}
	if g.Status == AccessActive {
		d.Due = g.ExpiresAt
	}
	return d
}

func (s *Settings) ver() *int { return &s.Version }
func (s *Settings) doc() Doc  { return Doc{Kind: kindSettings, ID: "settings"} }

// ---- typed access over the Store -------------------------------------------------

func (m *Manager) create(ctx context.Context, r record) error {
	d := r.doc()
	if d.CreatedAt.IsZero() {
		d.CreatedAt = m.now()
	}
	*r.ver() = 0
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	d.Body = b
	return m.store.Create(ctx, &d)
}

func (m *Manager) save(ctx context.Context, r record) error {
	d := r.doc()
	d.Version = *r.ver()
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	d.Body = b
	if err := m.store.Update(ctx, &d); err != nil {
		return err
	}
	*r.ver() = d.Version
	return nil
}

func decode[T any, P interface {
	*T
	record
}](d *Doc) (P, error) {
	var v T
	p := P(&v)
	if err := json.Unmarshal(d.Body, p); err != nil {
		return nil, err
	}
	*p.ver() = d.Version
	return p, nil
}

func get[T any, P interface {
	*T
	record
}](ctx context.Context, s Store, kind, id string) (P, error) {
	if id == "" {
		return nil, ErrNotFound
	}
	d, err := s.Get(ctx, kind, id)
	if err != nil {
		return nil, err
	}
	return decode[T, P](d)
}

func find[T any, P interface {
	*T
	record
}](ctx context.Context, s Store, kind string, f Filter) ([]P, int, error) {
	docs, n, err := s.Find(ctx, kind, f)
	if err != nil {
		return nil, 0, err
	}
	out := make([]P, 0, len(docs))
	for _, d := range docs {
		v, err := decode[T, P](d)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, v)
	}
	return out, n, nil
}

// change loads a record, applies fn and saves it, retrying on conflicts.
func change[T any, P interface {
	*T
	record
}](ctx context.Context, m *Manager, kind, id string, fn func(v P) error) (P, error) {
	for range 8 {
		v, err := get[T, P](ctx, m.store, kind, id)
		if err != nil {
			return nil, err
		}
		if err := fn(v); err != nil {
			return nil, err
		}
		err = m.save(ctx, v)
		if errors.Is(err, ErrConflict) {
			continue
		}
		return v, err
	}
	return nil, ErrConflict
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}
