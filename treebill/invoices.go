package treebill

import (
	"context"
	"errors"
	"fmt"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/golaravel/pkg/invoice"
)

// Invoice Meta keys. MetaKind is "monthly" or "period".
const (
	MetaIssuer = "tree_issuer"
	MetaPayer  = "tree_payer"
	MetaKind   = "tree_kind"

	metaAgreement = "tree_agreement"
	metaCharge    = "tree_charge" // on a charge's line: the charge it bills
)

// Invoice kinds kept in MetaKind.
const (
	kindMonthly = "monthly"
	kindPeriod  = "period"
)

// EventInvoiceIssued fires after the run finalizes an invoice; its payload is an Event.
const EventInvoiceIssued = "treebill.invoice_issued"

// Event is the payload of billing events.
type Event struct {
	Invoice           *invoice.Invoice
	IssuerID, PayerID string
	Kind              string // "monthly" or "period"
}

// InvoiceQuery filters Invoices. Empty fields match anything; Limit 0 is no limit.
type InvoiceQuery struct {
	IssuerID, PayerID string
	Status            invoice.Status
	Offset, Limit     int
}

// Invoices lists the invoices the billing run issued, newest first, and the
// number that match. The invoice store cannot filter by Meta, so this asks
// it for the issuer's invoice issuer ("iss_tree_<IssuerID>", which is what
// Meta tree_issuer names) and the customer id (Meta tree_payer), both of
// which it does index.
func (b *Billing) Invoices(ctx context.Context, q InvoiceQuery) ([]*invoice.Invoice, int, error) {
	iq := invoice.Query{CustomerID: q.PayerID, Status: q.Status, Offset: q.Offset, Limit: q.Limit}
	if q.IssuerID != "" {
		iq.IssuerID = issuerID(q.IssuerID)
	}
	return b.invoices.Invoices(ctx, iq)
}

// invoiceByRef returns the issuer's invoice with ref, or nil.
func (b *Billing) invoiceByRef(ctx context.Context, issuer, ref string) (*invoice.Invoice, error) {
	list, _, err := b.invoices.Invoices(ctx, invoice.Query{IssuerID: issuerID(issuer), Ref: ref, Limit: 1})
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return list[0], nil
}

// issue finds the invoice with ref (a crash may have left a draft) or builds
// and drafts it, then runs the BeforeFinalize hook and finalizes it. build
// is only called when no invoice has the ref, and may return nil when there
// is nothing to bill. issued is true when this call finalized the invoice.
// A hook error leaves the draft for the next run.
func (b *Billing) issue(ctx context.Context, issuer, payer, kind, ref string, build func() (*invoice.Invoice, error)) (inv *invoice.Invoice, issued bool, err error) {
	inv, err = b.invoiceByRef(ctx, issuer, ref)
	if err != nil {
		return nil, false, err
	}
	if inv == nil {
		draft, err := build()
		if err != nil || draft == nil {
			return nil, false, err
		}
		party, err := b.tree.Party(ctx, payer)
		if err != nil {
			return nil, false, fmt.Errorf("treebill: party of %s: %w", payer, err)
		}
		draft.IssuerID, draft.Ref = issuerID(issuer), ref
		draft.Customer = invoice.Party{ID: payer, Name: party.Name, Email: party.Email, Address: party.Address, TaxID: party.TaxID, Country: party.Country}
		draft.Meta = map[string]string{MetaIssuer: issuer, MetaPayer: payer, MetaKind: kind}
		if draft, err = b.invoices.CreateDraft(ctx, *draft); err != nil {
			return nil, false, err
		}
		inv = draft
	}
	if inv.Status != invoice.Draft {
		return inv, false, nil
	}
	if b.beforeFinalize != nil {
		if err := b.beforeFinalize(ctx, inv); err != nil {
			return nil, false, fmt.Errorf("treebill: %s not finalized: %w", ref, err)
		}
	}
	if inv, err = b.invoices.Finalize(ctx, inv.ID); err != nil {
		return nil, false, err
	}
	b.dispatch(EventInvoiceIssued, Event{Invoice: inv, IssuerID: issuer, PayerID: payer, Kind: kind})
	return inv, true, nil
}

// markCharges sets InvoiceID on every charge billed by a line of inv, and
// returns their ids. It reads the lines, so it also finishes the job for an
// invoice a crash left finalized with its charges unmarked.
func (b *Billing) markCharges(ctx context.Context, inv *invoice.Invoice) (map[string]bool, error) {
	done := map[string]bool{}
	for _, l := range inv.Lines {
		id := l.Meta[metaCharge]
		if id == "" {
			continue
		}
		var c Charge
		cur, err := b.get(ctx, kindCharge, id, &c)
		if err != nil {
			return done, err
		}
		if c.InvoiceID == "" {
			c.InvoiceID = inv.ID
			d := c.doc()
			d.Version, d.CreatedAt = cur.Version, cur.CreatedAt
			if err := b.store.Update(ctx, &d); err != nil && !errors.Is(err, partners.ErrNotFound) {
				return done, err
			}
		}
		done[id] = true
	}
	return done, nil
}

// HasOpenBilling reports whether tenant is in open billing: an active
// agreement where it is the issuer or the payer, or an open (finalized,
// unpaid, not void) treebill invoice it issued or owes. An account in open
// billing should not be deleted.
func (b *Billing) HasOpenBilling(ctx context.Context, tenant string) (bool, error) {
	for _, f := range []partners.Filter{{K1: tenant, K3: StatusActive}, {K2: tenant, K3: StatusActive}} {
		f.PerPage = 1
		docs, _, err := b.store.Find(ctx, kindAgreement, f)
		if err != nil {
			return false, err
		}
		if len(docs) > 0 {
			return true, nil
		}
	}
	for _, q := range []invoice.Query{{IssuerID: issuerID(tenant), Status: invoice.Open}, {CustomerID: tenant, Status: invoice.Open}} {
		invs, _, err := b.invoices.Invoices(ctx, q)
		if err != nil {
			return false, err
		}
		for _, inv := range invs {
			if invoiceRelevant(inv) {
				return true, nil
			}
		}
	}
	return false, nil
}
