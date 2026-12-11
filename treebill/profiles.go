package treebill

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/golaravel/pkg/invoice"
)

const defaultPaymentTerms = 14

var currencyRE = regexp.MustCompile(`^[A-Z]{3}$`)

// issuerID is the invoice issuer a tenant's profile keeps.
func issuerID(tenant string) string { return "iss_tree_" + tenant }

func (p *Profile) setVersion(v int) { p.Version = v }

func (p *Profile) location() *time.Location {
	loc, err := time.LoadLocation(p.TimeZone)
	if err != nil {
		return time.UTC
	}
	return loc
}

func (p *Profile) validate() error {
	if strings.TrimSpace(p.TenantID) == "" {
		return invalid("a profile needs a tenant")
	}
	if !currencyRE.MatchString(p.Currency) {
		return invalid("currency %q is not an ISO 4217 code", p.Currency)
	}
	if p.VATRate < 0 || p.VATRate > 10000 {
		return invalid("VAT rate must be 0 to 10000 basis points")
	}
	if p.PaymentTermsDays < 0 {
		return invalid("payment terms cannot be negative")
	}
	if _, err := time.LoadLocation(p.TimeZone); err != nil || p.TimeZone == "" || p.TimeZone == "Local" {
		return invalid("unknown time zone %q", p.TimeZone)
	}
	r := p.Rules
	if r.WarnDays < 0 || r.WarnDays > r.BlockDays || r.BlockDays > r.SuspendDays {
		return invalid("rules must satisfy 0 <= warn <= block <= suspend")
	}
	return nil
}

// footer lists the non-empty bank fields, one per line.
func (a BankAccount) footer() string {
	var lines []string
	for _, f := range []struct{ label, v string }{{"Bank", a.Bank}, {"Account name", a.AccountName}, {"IBAN", a.IBAN}, {"SWIFT", a.SWIFT}} {
		if f.v != "" {
			lines = append(lines, f.label+": "+f.v)
		}
	}
	return strings.Join(lines, "\n")
}

// SaveProfile creates or updates an account's billing profile and the
// invoice issuer behind it ("iss_tree_<tenant>"). The currency cannot change
// while the account has active agreements (ErrCurrencyLocked).
func (b *Billing) SaveProfile(ctx context.Context, p Profile) (*Profile, error) {
	p.TenantID = strings.TrimSpace(p.TenantID)
	p.Name = strings.TrimSpace(p.Name)
	if p.PaymentTermsDays == 0 {
		p.PaymentTermsDays = defaultPaymentTerms
	}
	if p.Rules == (Rules{}) {
		p.Rules = Rules{WarnDays: 1, BlockDays: 14, SuspendDays: 30}
	}
	if err := p.validate(); err != nil {
		return nil, err
	}
	if p.Name == "" { // an unnamed profile takes the account's own name
		party, err := b.tree.Party(ctx, p.TenantID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}
		p.Name = strings.TrimSpace(party.Name)
		if p.Name == "" {
			p.Name = p.TenantID
		}
	}

	var cur Profile
	doc, err := b.get(ctx, kindProfile, p.TenantID, &cur)
	switch {
	case errors.Is(err, ErrNotFound):
		doc = nil
	case err != nil:
		return nil, err
	}
	if doc != nil && cur.Currency != p.Currency {
		_, n, err := list[Agreement](ctx, b, kindAgreement, partners.Filter{K1: p.TenantID, K3: StatusActive}, nil, 0, 1)
		if err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, ErrCurrencyLocked
		}
	}

	if _, err := b.invoices.SaveIssuer(ctx, &invoice.Issuer{
		ID:               issuerID(p.TenantID),
		Party:            invoice.Party{ID: p.TenantID, Name: p.Name, Address: p.Address, TaxID: p.VATNumber, Country: p.Country},
		InvoicePrefix:    p.InvoicePrefix,
		PaymentTermsDays: p.PaymentTermsDays,
		Footer:           p.Bank.footer(),
		Meta: map[string]string{"bank": p.Bank.Bank, "account_name": p.Bank.AccountName,
			"iban": p.Bank.IBAN, "swift": p.Bank.SWIFT, "currency": p.Currency},
	}); err != nil {
		return nil, err
	}

	d := partners.Doc{Kind: kindProfile, ID: p.TenantID, Search: strings.ToLower(p.Name + " " + p.TenantID), CreatedAt: b.now()}
	if doc != nil {
		d.Version, d.CreatedAt = doc.Version, doc.CreatedAt
	}
	p.Version = d.Version
	if d.Body, err = json.Marshal(p); err != nil {
		return nil, err
	}
	if doc == nil {
		err = b.store.Create(ctx, &d)
	} else {
		err = b.store.Update(ctx, &d)
	}
	if err != nil {
		return nil, err
	}
	p.Version = d.Version
	return &p, nil
}

// Profile returns an account's billing profile, or ErrNoProfile.
func (b *Billing) Profile(ctx context.Context, tenant string) (*Profile, error) {
	var p Profile
	d, err := b.get(ctx, kindProfile, tenant, &p)
	if errors.Is(err, ErrNotFound) {
		return nil, ErrNoProfile
	}
	if err != nil {
		return nil, err
	}
	p.Version = d.Version
	return &p, nil
}
