package saas

import (
	"context"

	"github.com/golaravel/golaravel/pkg/invoice"
)

// Invoice line kinds, in Line.Meta["fee"]: partner commissions pay a setup
// rate on setup lines and a monthly rate on the rest.
const (
	FeeSetup     = "setup"
	FeeRecurring = "recurring"
)

// tagRecurring marks the lines that aren't tagged yet as recurring.
func tagRecurring(lines []invoice.Line) []invoice.Line {
	for i := range lines {
		if lines[i].Meta["fee"] != "" {
			continue
		}
		meta := make(map[string]string, len(lines[i].Meta)+1)
		for k, v := range lines[i].Meta {
			meta[k] = v
		}
		meta["fee"] = FeeRecurring
		lines[i].Meta = meta
	}
	return lines
}

// setupLine is the setup fee an invoice of s owes: what its price's fee
// adds to what the customer was already charged. A first invoice of a new
// subscription long after the customer was last invoiced starts again from
// nothing (reset). Partner-billed subscriptions owe none here.
func (b *Billing) setupLine(ctx context.Context, c *Customer, s *Subscription) (line *invoice.Line, reset bool) {
	if s.BilledTo != "" {
		return nil, false
	}
	price, err := b.store.Price(ctx, s.PriceID)
	if err != nil || price.SetupFee <= 0 {
		return nil, false
	}
	charged := c.SetupCharged[s.Currency]
	if s.LatestInvoiceID == "" && !c.SetupLastActive.IsZero() && b.now().Sub(c.SetupLastActive) > b.setupWindow {
		charged, reset = 0, true
	}
	due := price.SetupFee - charged
	if due <= 0 {
		return nil, reset
	}
	var tax *invoice.Tax
	if b.tax != nil {
		tax = b.tax(ctx, c)
	}
	return &invoice.Line{Description: "Setup fee", Quantity: 1, UnitAmount: due, Tax: tax, Ref: "setup:" + price.ID,
		Meta: map[string]string{"fee": FeeSetup}}, reset
}

// recordSetup notes an issued invoice: the setup fee it charged and that
// the customer was billed now.
func (b *Billing) recordSetup(ctx context.Context, customerID, currency string, setup *invoice.Line, reset bool) error {
	_, err := b.UpdateCustomer(ctx, customerID, func(c *Customer) error {
		if c.SetupCharged == nil {
			c.SetupCharged = map[string]int64{}
		}
		if reset {
			c.SetupCharged[currency] = 0
		}
		if setup != nil {
			c.SetupCharged[currency] += setup.UnitAmount
		}
		if c.SetupCharged[currency] == 0 {
			delete(c.SetupCharged, currency)
		}
		c.SetupLastActive = b.now()
		return nil
	})
	return err
}

// setupVoided gives back the setup fee of a voided invoice, so the next
// invoice charges it.
func (b *Billing) setupVoided(ctx context.Context, inv *invoice.Invoice) error {
	var fee int64
	for _, l := range inv.Lines {
		if l.Meta["fee"] == FeeSetup {
			fee += l.Amount
		}
	}
	if fee <= 0 {
		return nil
	}
	_, err := b.UpdateCustomer(ctx, inv.Meta["saas_customer"], func(c *Customer) error {
		c.SetupCharged[inv.Currency] = max(c.SetupCharged[inv.Currency]-fee, 0)
		if c.SetupCharged[inv.Currency] == 0 {
			delete(c.SetupCharged, inv.Currency)
		}
		return nil
	})
	return err
}
