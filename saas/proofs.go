package saas

import (
	"context"
	"fmt"

	"github.com/hmmdlthf/golaravel/pkg/invoice/proofs"
)

// Proofs are the payments customers report on their invoices, such as bank
// transfers (Options.Proofs); nil when the app doesn't take them.
func (b *Billing) Proofs() *proofs.Manager { return b.proofs }

// WaitingPayments is what customers reported on each of the invoices given and
// staff have not decided yet. An invoice with nothing waiting is left out.
func (b *Billing) WaitingPayments(ctx context.Context, invoiceIDs ...string) (map[string]proofs.Totals, error) {
	if b.proofs == nil {
		return nil, nil
	}
	return b.proofs.WaitingByInvoice(ictx(ctx), invoiceIDs...)
}

// paymentWaits reports whether the customer says they paid an invoice, so it
// must not be voided or replaced before staff looked.
func (b *Billing) paymentWaits(ctx context.Context, invoiceID string) (bool, error) {
	w, err := b.WaitingPayments(ctx, invoiceID)
	return w[invoiceID].Count > 0, err
}

// voidOrder voids an unpaid order, unless a payment on it is waiting.
func (b *Billing) voidOrder(ctx context.Context, invoiceID, reason string) error {
	waits, err := b.paymentWaits(ctx, invoiceID)
	if err != nil {
		return err
	}
	if waits {
		return fmt.Errorf("%w: you sent a payment for this order, and it is waiting to be confirmed", ErrStatus)
	}
	_, err = b.invoices.Void(ictx(ctx), invoiceID, reason)
	return err
}
