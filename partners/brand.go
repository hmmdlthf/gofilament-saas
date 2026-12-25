package partners

import (
	"context"
	"fmt"
	"net"
	"net/mail"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/hmmdlthf/golaravel/pkg/customdomain"
	"github.com/hmmdlthf/golaravel/pkg/storage"
)

// White-label (phase 7): a partner's brand replaces the platform's
//
//   - for its customers: their panel (by the customer's partner of record,
//     or on the partner's verified custom domain), the emails the app sends
//     them (EmailSender), and the invoices the partner issues them;
//   - in its own panel, and for a distributor's resellers that have no
//     brand of their own (they inherit the distributor's).
//
// Staff decide who may brand: every partner (Settings.WhiteLabelForAll) or
// tiers with WhiteLabel, and can block a brand. A custom domain is used
// only after a DNS TXT record proves the partner owns it.

var (
	hexColor = regexp.MustCompile(`^#([0-9a-fA-F]{3}|[0-9a-fA-F]{6})$`)
	hostname = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
)

// DomainRecord is the DNS TXT record name that verifies a partner domain.
func DomainRecord(domain string) string { return domainPrefix + "." + domain }

const domainPrefix = "_gofilament-verify"

// DomainRecords are the DNS records a partner creates for its custom domain:
// the TXT record holding token (Brand.DomainToken), and what points the
// domain at DomainTarget when that is known.
func (m *Manager) DomainRecords(ctx context.Context, domain, token string) []customdomain.Record {
	target := m.DomainTarget()
	records := customdomain.Config{Target: target, Prefix: domainPrefix}.Records(ctx, domain, token)
	if target == "" {
		return records[:1]
	}
	return records
}

func validURL(field, v string) error {
	if v == "" || strings.HasPrefix(v, "https://") || strings.HasPrefix(v, "http://") || (strings.HasPrefix(v, "/") && !strings.HasPrefix(v, "//")) {
		if strings.ContainsAny(v, "\"'<> ") {
			return fmt.Errorf("%w: %s is not a valid address", ErrInvalid, field)
		}
		return nil
	}
	return fmt.Errorf("%w: %s must start with https://", ErrInvalid, field)
}

// SaveBrand sets a partner's brand. Changing the domain needs a new DNS
// check. Staff blocks stay.
func (m *Manager) SaveBrand(ctx context.Context, partnerID string, b Brand, by string) (*Partner, error) {
	b.Name, b.Domain = strings.TrimSpace(b.Name), strings.ToLower(strings.TrimSuffix(strings.TrimSpace(b.Domain), "."))
	for _, c := range []struct{ name, v string }{{"the primary colour", b.PrimaryColor}, {"the accent colour", b.AccentColor}} {
		if c.v != "" && !hexColor.MatchString(c.v) {
			return nil, fmt.Errorf("%w: %s must be a hex colour like #4F46E5", ErrInvalid, c.name)
		}
	}
	for _, u := range []struct{ name, v string }{{"the logo", b.LogoURL}, {"the dark logo", b.LogoDarkURL}, {"the favicon", b.FaviconURL}} {
		if err := validURL(u.name, u.v); err != nil {
			return nil, err
		}
	}
	for _, p := range []string{b.LogoPath, b.LogoDarkPath, b.FaviconPath} {
		if strings.Contains(p, "..") || strings.HasPrefix(p, "/") || strings.ContainsAny(p, "\"<>") {
			return nil, fmt.Errorf("%w: an uploaded image path", ErrInvalid)
		}
	}
	for _, e := range []string{b.SupportEmail, b.EmailFromAddress} {
		if e != "" {
			if _, err := mail.ParseAddress(e); err != nil {
				return nil, fmt.Errorf("%w: %q is not an email address", ErrInvalid, e)
			}
		}
	}
	if strings.ContainsAny(b.FontFamily, "<>;{}\"") {
		return nil, fmt.Errorf("%w: the font name", ErrInvalid)
	}
	if b.Domain != "" && !hostname.MatchString(b.Domain) {
		return nil, fmt.Errorf("%w: %q is not a domain name", ErrInvalid, b.Domain)
	}
	oldServed := ""
	p, err := change[Partner](ctx, m, kindPartner, partnerID, func(p *Partner) error {
		prev := p.Brand
		if prev == nil {
			prev = &Brand{}
		}
		oldServed = ""
		b.Blocked, b.BlockReason = prev.Blocked, prev.BlockReason
		b.DomainToken, b.DomainVerifiedAt = prev.DomainToken, prev.DomainVerifiedAt
		b.DomainServedAt, b.DomainError, b.DomainTriedAt = prev.DomainServedAt, prev.DomainError, prev.DomainTriedAt
		if b.Domain != prev.Domain {
			if !prev.DomainServedAt.IsZero() {
				oldServed = prev.Domain
			}
			b.DomainToken, b.DomainVerifiedAt = "", time.Time{}
			b.DomainServedAt, b.DomainError, b.DomainTriedAt = time.Time{}, "", time.Time{}
			if b.Domain != "" {
				b.DomainToken = "gofilament-verify=" + randCode(24)
			}
		}
		b.UpdatedAt = m.now()
		p.Brand = &b
		p.log(b.UpdatedAt, by, "Brand updated")
		return nil
	})
	if err != nil {
		return nil, err
	}
	m.hosts.clear()
	m.unserveDomain(ctx, p, oldServed)
	if err := m.brandIssuer(ctx, p); err != nil {
		return nil, err
	}
	m.dispatch(EventBrandUpdated, Event{Partner: p})
	return p, nil
}

// BlockBrand lets staff block (or, with blocked false, allow) a partner's
// brand.
func (m *Manager) BlockBrand(ctx context.Context, partnerID string, blocked bool, reason, by string) (*Partner, error) {
	if blocked && strings.TrimSpace(reason) == "" {
		return nil, fmt.Errorf("%w: give a reason", ErrInvalid)
	}
	p, err := change[Partner](ctx, m, kindPartner, partnerID, func(p *Partner) error {
		if p.Brand == nil {
			p.Brand = &Brand{}
		}
		p.Brand.Blocked, p.Brand.BlockReason = blocked, reason
		text := "Brand allowed"
		if blocked {
			text = "Brand blocked: " + reason
		}
		p.log(m.now(), by, text)
		return nil
	})
	m.hosts.clear()
	if err == nil {
		err = m.brandIssuer(ctx, p)
	}
	return p, err
}

// VerifyDomain checks the DNS TXT record of a partner's custom domain
// (DomainRecord(domain) holding Brand.DomainToken). A domain can be one
// partner's only.
func (m *Manager) VerifyDomain(ctx context.Context, partnerID string) (*Partner, error) {
	p, err := m.Partner(ctx, partnerID)
	if err != nil {
		return nil, err
	}
	if p.Brand == nil || p.Brand.Domain == "" {
		return nil, fmt.Errorf("%w: set a domain first", ErrInvalid)
	}
	domain, token := p.Brand.Domain, p.Brand.DomainToken
	all, _, err := find[Partner](ctx, m.store, kindPartner, Filter{})
	if err != nil {
		return nil, err
	}
	for _, o := range all {
		if o.ID != p.ID && o.Brand != nil && o.Brand.Domain == domain && !o.Brand.DomainVerifiedAt.IsZero() {
			return nil, fmt.Errorf("%w: another partner uses %s", ErrDuplicate, domain)
		}
	}
	lookup := m.lookupTXT
	if lookup == nil {
		lookup = net.DefaultResolver.LookupTXT
	}
	records, err := lookup(ctx, DomainRecord(domain))
	if err != nil {
		return nil, fmt.Errorf("%w: no TXT record at %s yet (%v)", ErrInvalid, DomainRecord(domain), err)
	}
	ok := false
	for _, r := range records {
		ok = ok || strings.TrimSpace(r) == token
	}
	if !ok {
		return nil, fmt.Errorf("%w: the TXT record at %s doesn't hold %s", ErrInvalid, DomainRecord(domain), token)
	}
	p, err = change[Partner](ctx, m, kindPartner, partnerID, func(p *Partner) error {
		if p.Brand == nil || p.Brand.Domain != domain {
			return fmt.Errorf("%w: the domain changed", ErrConflict)
		}
		p.Brand.DomainVerifiedAt = m.now()
		p.log(m.now(), "", "Domain verified: "+domain)
		return nil
	})
	if err != nil {
		return nil, err
	}
	m.hosts.clear()
	m.dispatch(EventDomainVerified, Event{Partner: p})
	// have the hosting serve it (route and certificate)
	return m.ServeDomain(ctx, p.ID)
}

// WhiteLabelAllowed says whether a partner may use its brand now, and why
// not.
func (m *Manager) WhiteLabelAllowed(ctx context.Context, p *Partner) (bool, string) {
	if !p.Status.Live() {
		return false, "the partner is " + string(p.Status)
	}
	if p.Brand != nil && p.Brand.Blocked {
		return false, "blocked: " + p.Brand.BlockReason
	}
	if set, err := m.Settings(ctx); err == nil && set.WhiteLabelForAll {
		return true, ""
	}
	if t, err := m.Tier(ctx, p.TierID); err == nil && t.WhiteLabel {
		return true, ""
	}
	return false, "your tier doesn't include your own brand"
}

// resolved is a copy of b whose image addresses come from its uploaded
// files where no address is set.
func (m *Manager) resolved(b *Brand) *Brand {
	c := *b
	disk := storage.Disk(m.brandDisk)
	for _, f := range []struct {
		url  *string
		path string
	}{{&c.LogoURL, c.LogoPath}, {&c.LogoDarkURL, c.LogoDarkPath}, {&c.FaviconURL, c.FaviconPath}} {
		if *f.url == "" && f.path != "" && disk != nil {
			*f.url = disk.URL(f.path)
		}
	}
	return &c
}

// absolute makes a brand image address absolute (for invoices and emails).
func (m *Manager) absolute(u string) string {
	if strings.HasPrefix(u, "/") && !strings.HasPrefix(u, "//") {
		return m.baseURL + u
	}
	return u
}

// brandOf is the brand a partner shows: its own, else its distributor's.
func (m *Manager) brandOf(ctx context.Context, p *Partner) (*Partner, *Brand) {
	for range 2 {
		if p.Brand != nil && p.Brand.Name != "" {
			if ok, _ := m.WhiteLabelAllowed(ctx, p); ok {
				return p, m.resolved(p.Brand)
			}
		}
		if p.ParentID == "" {
			return nil, nil
		}
		parent, err := m.Partner(ctx, p.ParentID)
		if err != nil {
			return nil, nil
		}
		p = parent
	}
	return nil, nil
}

// BrandForTenant is the brand a customer sees: its partner of record's
// (or that partner's distributor's), or nil.
func (m *Manager) BrandForTenant(ctx context.Context, tenantID string) (*Partner, *Brand) {
	if tenantID == "" {
		return nil, nil
	}
	a, err := m.AttributionFor(ctx, tenantID)
	if err != nil || a.PartnerKind == Agent {
		return nil, nil // agents refer; they don't brand the product
	}
	p, err := m.Partner(ctx, a.PartnerID)
	if err != nil {
		return nil, nil
	}
	return m.brandOf(ctx, p)
}

// BrandForPartnerTenant is the brand of a partner org's own panel.
func (m *Manager) BrandForPartnerTenant(ctx context.Context, orgTenant string) (*Partner, *Brand) {
	p, err := m.PartnerByTenant(ctx, orgTenant)
	if err != nil {
		return nil, nil
	}
	return m.brandOf(ctx, p)
}

// AccountsAbove are the orgs whose choice of theme reaches a tenant's panel,
// nearest first: a customer's reseller and that reseller's distributor, or
// a partner org's distributor. Agents, partners who are no longer live and
// partners whose brand staff blocked are left out.
func (m *Manager) AccountsAbove(ctx context.Context, tenantID string) []string {
	if tenantID == "" {
		return nil
	}
	next := ""
	if p, err := m.PartnerByTenant(ctx, tenantID); err == nil {
		next = p.ParentID
	} else if a, err := m.AttributionFor(ctx, tenantID); err == nil && a.PartnerKind != Agent {
		next = a.PartnerID
	}
	var out []string
	for range 2 {
		if next == "" {
			break
		}
		p, err := m.Partner(ctx, next)
		if err != nil {
			break
		}
		if p.TenantID != "" && p.Status.Live() && (p.Brand == nil || !p.Brand.Blocked) {
			out = append(out, p.TenantID)
		}
		next = p.ParentID
	}
	return out
}

// BrandForHost is the brand of a verified custom domain (port ignored), or
// nil.
func (m *Manager) BrandForHost(ctx context.Context, host string) (*Partner, *Brand) {
	host = strings.ToLower(host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if host == "" {
		return nil, nil
	}
	id, ok := m.hosts.get(host, m.now())
	if !ok {
		all, _, err := find[Partner](ctx, m.store, kindPartner, Filter{})
		if err != nil {
			return nil, nil
		}
		id = ""
		for _, p := range all {
			if p.Brand != nil && p.Brand.Domain == host && !p.Brand.DomainVerifiedAt.IsZero() {
				id = p.ID
			}
		}
		m.hosts.put(host, id, m.now())
	}
	if id == "" {
		return nil, nil
	}
	p, err := m.Partner(ctx, id)
	if err != nil || p.Brand == nil || p.Brand.Domain != host || p.Brand.DomainVerifiedAt.IsZero() {
		return nil, nil
	}
	if ok, _ := m.WhiteLabelAllowed(ctx, p); !ok {
		return nil, nil
	}
	return p, m.resolved(p.Brand)
}

// EmailSender is who the app's emails to a customer come from: its
// partner's brand sender, or ok false for the platform's own.
func (m *Manager) EmailSender(ctx context.Context, tenantID string) (name, address string, ok bool) {
	_, b := m.BrandForTenant(ctx, tenantID)
	if b == nil || b.EmailFromAddress == "" {
		return "", "", false
	}
	return payPick(b.EmailFromName, b.Name), b.EmailFromAddress, true
}

// brandIssuer puts the brand's logo and footer on the partner's invoice
// issuer, when it has one (the brand is only applied while allowed).
func (m *Manager) brandIssuer(ctx context.Context, p *Partner) error {
	if p.IssuerID == "" || m.billing == nil {
		return nil
	}
	ictx := ictxFor(ctx, p)
	iss, err := m.billing.Invoices().Issuer(ictx, p.IssuerID)
	if err != nil {
		return nil
	}
	name, logo, footer := p.Name, "", ""
	if _, b := m.brandOf(ctx, p); b != nil {
		name, logo, footer = payPick(b.Name, p.Name), m.absolute(b.LogoURL), b.InvoiceFooter
	}
	if iss.Name == name && iss.LogoURL == logo && iss.Footer == footer {
		return nil
	}
	iss.Name, iss.LogoURL, iss.Footer = name, logo, footer
	_, err = m.billing.Invoices().SaveIssuer(ictx, iss)
	return err
}

// hostCache remembers which partner a host belongs to for a minute.
type hostCache struct {
	mu sync.Mutex
	m  map[string]hostEntry
}

type hostEntry struct {
	id string
	at time.Time
}

func (c *hostCache) get(host string, now time.Time) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[host]
	if !ok || now.Sub(e.at) > time.Minute {
		return "", false
	}
	return e.id, true
}

func (c *hostCache) put(host, id string, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]hostEntry{}
	}
	c.m[host] = hostEntry{id: id, at: now}
}

func (c *hostCache) clear() {
	c.mu.Lock()
	c.m = nil
	c.mu.Unlock()
}
