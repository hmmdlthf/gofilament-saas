package partners

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DomainProvisioner makes the app's hosting serve (and stop serving) a
// partner's custom domain: route it to the app and give it a certificate.
// GopleskDomains does it on Goplesk; implement it for other hosting.
type DomainProvisioner interface {
	AddDomain(ctx context.Context, domain string) error
	RemoveDomain(ctx context.Context, domain string) error
}

// GopleskDomains serves partners' domains as aliases of the app on
// Goplesk (POST/DELETE /api/v1/apps/{app}/domains), with the app's domain
// token, which can do nothing else: create it once with
// POST /api/v1/apps/{app}/domain-token. Goplesk then gets each domain a
// certificate once its DNS points at the server.
type GopleskDomains struct {
	// BaseURL is the Goplesk control plane, e.g. https://cp.example.com:8443.
	BaseURL string
	// App is the app's name on Goplesk.
	App string
	// Token is the app's domain token (gpd_…).
	Token string
	// Client defaults to one with a 15s timeout.
	Client *http.Client
}

func (g GopleskDomains) do(ctx context.Context, method, path string, body any) error {
	if g.BaseURL == "" || g.App == "" || g.Token == "" {
		return errors.New("goplesk: BaseURL, App and Token are required")
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(g.BaseURL, "/")+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+g.Token)
	req.Header.Set("Content-Type", "application/json")
	c := g.Client
	if c == nil {
		c = &http.Client{Timeout: 15 * time.Second}
	}
	res, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("goplesk: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 2048))
		return fmt.Errorf("goplesk: %s: %s", res.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}

// AddDomain routes domain to the app.
func (g GopleskDomains) AddDomain(ctx context.Context, domain string) error {
	return g.do(ctx, http.MethodPost, "/api/v1/apps/"+url.PathEscape(g.App)+"/domains", map[string]string{"domain": domain})
}

// RemoveDomain stops routing domain to the app (a domain it doesn't have
// is not an error).
func (g GopleskDomains) RemoveDomain(ctx context.Context, domain string) error {
	err := g.do(ctx, http.MethodDelete, "/api/v1/apps/"+url.PathEscape(g.App)+"/domains/"+url.PathEscape(domain), nil)
	if err != nil && strings.Contains(err.Error(), "404") {
		return nil
	}
	return err
}

// BrandDisk is the storage disk brand images are uploaded to.
func (m *Manager) BrandDisk() string { return m.brandDisk }

// DomainTarget is what partners point their custom domain at (a CNAME).
func (m *Manager) DomainTarget() string {
	if m.domainTarget != "" {
		return m.domainTarget
	}
	if u, err := url.Parse(m.baseURL); err == nil {
		return u.Hostname()
	}
	return ""
}

// ServeDomain asks the hosting to serve a partner's verified domain now
// (VerifyDomain does; RunDue retries failures every hour).
func (m *Manager) ServeDomain(ctx context.Context, partnerID string) (*Partner, error) {
	p, err := m.Partner(ctx, partnerID)
	if err != nil {
		return nil, err
	}
	if p.Brand == nil || p.Brand.Domain == "" || p.Brand.DomainVerifiedAt.IsZero() {
		return nil, fmt.Errorf("%w: verify the domain first", ErrStatus)
	}
	if m.domains == nil {
		return p, nil
	}
	domain := p.Brand.Domain
	serr := m.domains.AddDomain(ctx, domain)
	return change[Partner](ctx, m, kindPartner, partnerID, func(p *Partner) error {
		if p.Brand == nil || p.Brand.Domain != domain {
			return nil // changed meanwhile
		}
		p.Brand.DomainTriedAt = m.now()
		if serr != nil {
			p.Brand.DomainError = serr.Error()
			return nil
		}
		p.Brand.DomainError = ""
		if p.Brand.DomainServedAt.IsZero() {
			p.Brand.DomainServedAt = m.now()
			p.log(m.now(), "", "Domain served: "+domain)
		}
		return nil
	})
}

// unserveDomain stops serving a domain the partner no longer uses.
func (m *Manager) unserveDomain(ctx context.Context, p *Partner, domain string) {
	if m.domains == nil || domain == "" {
		return
	}
	if err := m.domains.RemoveDomain(ctx, domain); err != nil {
		m.log.Error("partners: stop serving a domain", "partner", p.ID, "domain", domain, "error", err)
	}
}

// retryDomains serves verified domains whose last try failed over an hour
// ago.
func (m *Manager) retryDomains(ctx context.Context) {
	if m.domains == nil {
		return
	}
	all, _, err := find[Partner](ctx, m.store, kindPartner, Filter{K2In: []string{string(Onboarding), string(Active)}})
	if err != nil {
		return
	}
	for _, p := range all {
		b := p.Brand
		if b == nil || b.Domain == "" || b.DomainVerifiedAt.IsZero() || !b.DomainServedAt.IsZero() || m.now().Sub(b.DomainTriedAt) < time.Hour {
			continue
		}
		if _, err := m.ServeDomain(ctx, p.ID); err != nil {
			m.log.Error("partners: serving a domain", "partner", p.ID, "error", err)
		}
	}
}
