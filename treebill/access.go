package treebill

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/golaravel/golaravel/pkg/invoice"
)

// Files is the storage disk payment proofs are kept on.
func (b *Billing) Files() string { return b.files }

// Today is the current date in loc, by Billing's clock.
func (b *Billing) Today(loc *time.Location) Date { return b.today(loc) }

// ZoneFor is the time zone a tenant's days are counted in: the zone of the
// nearest billing profile among the tenant itself, then its ancestors
// (parent first), and UTC when none has one.
func (b *Billing) ZoneFor(ctx context.Context, tenant string) (*time.Location, error) {
	ids := []string{tenant}
	anc, err := b.tree.Ancestors(ctx, tenant)
	if err != nil {
		return nil, err
	}
	for _, id := range append(ids, anc...) {
		p, err := b.Profile(ctx, id)
		if errors.Is(err, ErrNoProfile) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return p.location(), nil
	}
	return time.UTC, nil
}

// DailyUnits is Options.Meter's DailyUnits for tenant's subtree, or ErrInvalid
// when no Meter is set.
func (b *Billing) DailyUnits(ctx context.Context, tenant string, from, to Date, loc *time.Location) ([]int, error) {
	if b.meter == nil {
		return nil, invalid("no meter is configured")
	}
	return b.meter.DailyUnits(ctx, tenant, from, to, loc)
}

// Invoice returns an invoice this package issued, or ErrNotFound for any
// other invoice.
func (b *Billing) Invoice(ctx context.Context, id string) (*invoice.Invoice, error) {
	inv, err := b.invoices.Invoice(ctx, id)
	if err != nil {
		if errors.Is(err, invoice.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if !strings.HasPrefix(inv.IssuerID, issuerPrefix) {
		return nil, ErrNotFound
	}
	return inv, nil
}

// InvoicePDF writes an issued invoice as a PDF; invoice.ErrNoPDF when the
// invoice Manager has no PDF renderer.
func (b *Billing) InvoicePDF(ctx context.Context, id string, w io.Writer) error {
	if _, err := b.Invoice(ctx, id); err != nil {
		return err
	}
	return b.invoices.PDF(ctx, id, w)
}

// InvoiceHTML writes an issued invoice as its printable HTML page.
func (b *Billing) InvoiceHTML(ctx context.Context, id string, w io.Writer) error {
	if _, err := b.Invoice(ctx, id); err != nil {
		return err
	}
	return b.invoices.HTML(ctx, id, w)
}

// Proof returns a proof by id, or ErrNotFound.
func (b *Billing) Proof(ctx context.Context, id string) (*Proof, error) {
	p, _, err := b.loadProof(ctx, id)
	return p, err
}

// RecordPayment records a manual payment of amount (0: all that is due) on
// one of the issuer's open invoices, with the Ref reference, then refreshes
// the payer's standing. An invoice of another issuer is ErrNotFound.
func (b *Billing) RecordPayment(ctx context.Context, invoiceID, issuer string, amount int64, reference, by string) (*invoice.Invoice, error) {
	inv, err := b.Invoice(ctx, invoiceID)
	if err != nil {
		return nil, err
	}
	if issuer == "" || inv.IssuerID != issuerID(issuer) {
		return nil, ErrNotFound
	}
	if inv.Status != invoice.Open {
		return nil, invalid("a payment needs an open invoice; this one is %s", inv.Status)
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return nil, invalid("a payment needs a reference")
	}
	if amount <= 0 {
		amount = inv.AmountDue
	}
	if amount > inv.AmountDue {
		return nil, invalid("%d is more than the %d due", amount, inv.AmountDue)
	}
	out, err := b.invoices.RecordPayment(ctx, invoiceID, invoice.PaymentRecord{Ref: reference, Amount: amount,
		Method: "manual", At: b.now(), Note: "Recorded by " + by})
	if err != nil {
		if errors.Is(err, invoice.ErrOverpaid) {
			return nil, invalid("%v", err)
		}
		return nil, err
	}
	b.settleStanding(ctx, inv.Customer.ID)
	return out, nil
}
