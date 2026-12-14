package saas

import (
	"context"
	"time"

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

// reserveSetup records on the customer what an invoice of s charges for
// price's setup fee (what it adds to what was already charged) and returns
// the line, or nil when nothing is owed. It also notes that the customer was
// invoiced now; a new subscription more than the setup window after the
// last invoice starts again from nothing. Partner-billed subscriptions owe
// none here.
func (b *Billing) reserveSetup(ctx context.Context, c *Customer, s *Subscription, price *Price, tax *invoice.Tax) (*invoice.Line, error) {
	now := b.now()
	owes := price != nil && price.SetupFee > 0 && s.BilledTo == ""
	stale := s.LatestInvoiceID == "" && !c.SetupLastActive.IsZero() && now.Sub(c.SetupLastActive) > b.setupWindow
	if !owes && !stale && now.Sub(c.SetupLastActive) < 24*time.Hour {
		return nil, nil // nothing to record (SetupLastActive is fresh enough)
	}
	var due int64
	_, err := b.UpdateCustomer(ctx, c.ID, func(c *Customer) error {
		due = 0
		if s.LatestInvoiceID == "" && !c.SetupLastActive.IsZero() && now.Sub(c.SetupLastActive) > b.setupWindow {
			delete(c.SetupCharged, s.Currency) // back after a long time: a new customer again
		}
		c.SetupLastActive = now
		if owes {
			if d := price.SetupFee - c.SetupCharged[s.Currency]; d > 0 {
				if c.SetupCharged == nil {
					c.SetupCharged = map[string]int64{}
				}
				c.SetupCharged[s.Currency] += d
				due = d
			}
		}
		if len(c.SetupCharged) == 0 {
			c.SetupCharged = nil
		}
		return nil
	})
	if err != nil || due == 0 {
		return nil, err
	}
	return &invoice.Line{Description: "Setup fee", Quantity: 1, UnitAmount: due, Tax: tax, Ref: "setup:" + price.ID,
		Meta: map[string]string{"fee": FeeSetup}}, nil
}

// setupOwed reports whether moving s to price owes a setup fee (a peek:
// reserveSetup decides).
func (b *Billing) setupOwed(c *Customer, s *Subscription, price *Price) bool {
	return s.BilledTo == "" && price.SetupFee > c.SetupCharged[s.Currency]
}

// releaseSetup gives back a reserved setup fee whose invoice wasn't issued.
func (b *Billing) releaseSetup(ctx context.Context, customerID, currency string, fee int64) error {
	_, err := b.UpdateCustomer(ctx, customerID, func(c *Customer) error {
		if c.SetupCharged == nil {
			return nil
		}
		c.SetupCharged[currency] = max(c.SetupCharged[currency]-fee, 0)
		if c.SetupCharged[currency] == 0 {
			delete(c.SetupCharged, currency)
		}
		if len(c.SetupCharged) == 0 {
			c.SetupCharged = nil
		}
		return nil
	})
	return err
}

// setupVoided gives back the setup fee of a voided invoice, so the next
// invoice that owes one charges it.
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
	return b.releaseSetup(ctx, inv.Meta["saas_customer"], inv.Currency, fee)
}
