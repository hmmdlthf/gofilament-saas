package saas

import (
	"context"
	"fmt"
	"maps"
	"strings"
)

// Business is who runs the platform, as registered: the other party of its
// terms and agreements, and the sender of its invoices. It is kept on the
// platform's invoice issuer.
type Business struct {
	// Name is the registered name. Empty until staff fill it in; invoices
	// carry the issuer's own name until then.
	Name string `json:"name"`
	// Number is the registration number, empty for a business without one.
	Number  string `json:"number,omitempty"`
	Address string `json:"address,omitempty"`
	TaxID   string `json:"tax_id,omitempty"`
	// Email is for questions about terms and personal data.
	Email string `json:"email,omitempty"`
}

// Complete reports whether it can be named in a contract: it has a name and
// an address.
func (b Business) Complete() bool { return b.Name != "" && b.Address != "" }

const (
	metaBusinessName   = "business_name"
	metaBusinessNumber = "business_number"
)

// Business returns the details staff filled in.
func (b *Billing) Business(ctx context.Context) (Business, error) {
	iss, err := b.invoices.Issuer(ictx(ctx), b.issuer)
	if err != nil {
		return Business{}, err
	}
	return Business{Name: iss.Meta[metaBusinessName], Number: iss.Meta[metaBusinessNumber], Address: iss.Address, TaxID: iss.TaxID,
		Email: iss.Email}, nil
}

// SaveBusiness keeps the details. New invoices carry them; earlier ones stay
// as they were.
func (b *Billing) SaveBusiness(ctx context.Context, d Business) error {
	d = Business{Name: strings.Join(strings.Fields(d.Name), " "), Number: strings.TrimSpace(d.Number), Address: strings.TrimSpace(d.Address),
		TaxID: strings.TrimSpace(d.TaxID), Email: strings.TrimSpace(d.Email)}
	if d.Name == "" {
		return fmt.Errorf("%w: the business needs a name", ErrInvalid)
	}
	iss, err := b.invoices.Issuer(ictx(ctx), b.issuer)
	if err != nil {
		return err
	}
	c := *iss
	c.Meta = maps.Clone(iss.Meta)
	if c.Meta == nil {
		c.Meta = map[string]string{}
	}
	c.Name, c.Address, c.TaxID, c.Email = d.Name, d.Address, d.TaxID, d.Email
	c.Meta[metaBusinessName], c.Meta[metaBusinessNumber] = d.Name, d.Number
	_, err = b.invoices.SaveIssuer(ictx(ctx), &c)
	return err
}
