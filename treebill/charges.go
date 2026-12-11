package treebill

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/golaravel/pkg/invoice"
)

func (c *Charge) doc() partners.Doc {
	body, _ := json.Marshal(c)
	return partners.Doc{Kind: kindCharge, ID: c.ID, K1: c.IssuerID, K2: c.PayerID, K3: c.InvoiceID, K4: c.Ref,
		Uniq: c.IssuerID + "|" + c.Ref, Search: strings.ToLower(c.Description + " " + c.Ref), CreatedAt: c.CreatedAt, Body: body}
}

// AddCharge records a one-off amount the issuer bills its child on the next
// run. The currency is the issuer profile's. A Ref already used by this
// issuer returns the charge it made then, unchanged.
func (b *Billing) AddCharge(ctx context.Context, c Charge) (*Charge, error) {
	c.Ref, c.Description = strings.TrimSpace(c.Ref), strings.TrimSpace(c.Description)
	if c.Ref == "" || c.Description == "" || c.Amount <= 0 {
		return nil, invalid("a charge needs a ref, a description and a positive amount")
	}
	if err := b.requireParent(ctx, c.IssuerID, c.PayerID); err != nil {
		return nil, err
	}
	prof, err := b.Profile(ctx, c.IssuerID)
	if err != nil {
		return nil, err
	}
	if existing, err := b.chargeByRef(ctx, c.IssuerID, c.Ref); err != nil || existing != nil {
		return existing, err
	}
	c.ID, c.Currency, c.InvoiceID, c.CreatedAt = invoice.NewID("chg"), prof.Currency, "", b.now()
	d := c.doc()
	if err := b.store.Create(ctx, &d); err != nil {
		if errors.Is(err, partners.ErrDuplicate) { // lost a race with the same Ref
			return b.chargeByRef(ctx, c.IssuerID, c.Ref)
		}
		return nil, err
	}
	return &c, nil
}

// chargeByRef returns the issuer's charge with ref, or nil.
func (b *Billing) chargeByRef(ctx context.Context, issuer, ref string) (*Charge, error) {
	out, _, err := list[Charge](ctx, b, kindCharge, partners.Filter{K1: issuer, K4: ref}, nil, 0, 1)
	if err != nil || len(out) == 0 {
		return nil, err
	}
	return out[0], nil
}

// Charges lists charges, newest first, and the number that match.
func (b *Billing) Charges(ctx context.Context, q ChargeQuery) ([]*Charge, int, error) {
	var keep func(*Charge) bool
	if q.Uninvoiced {
		keep = func(c *Charge) bool { return c.InvoiceID == "" }
	}
	return list[Charge](ctx, b, kindCharge, partners.Filter{K1: q.IssuerID, K2: q.PayerID}, keep, q.Offset, q.Limit)
}
