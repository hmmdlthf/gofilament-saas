package saas

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/hmmdlthf/golaravel/pkg/invoice"
)

const (
	metaCreditKey  = "credit:"           // + key on the customer: credit already given
	metaCreditUsed = "saas_credit"       // on the invoice line that takes credit off
	metaCostUsed   = "saas_credit_cost"  // that credit's cost, see LineCosts
	metaUpUsed     = "saas_credit_upstr" // and its upstream cost
)

// AddCredit gives a tenant money off its next subscription invoices: amount
// in minor units of currency. What one invoice doesn't use stays for the
// next, and voiding an invoice gives its credit back.
//
// key says what the credit is for ("referral:42") and makes the call safe to
// repeat: a key that was given before adds nothing and returns false. The
// tenant needs a customer (EnsureCustomer).
//
// Credit is the seller's own cost. Don't give it to customers a partner
// bills or sells to at its own price: it would come out of the partner's
// margin. A gateway that runs the subscription itself always charges the full
// price, so credit waits until such a customer pays by invoice or card.
func (b *Billing) AddCredit(ctx context.Context, tenantID, currency string, amount int64, key, note string) (bool, error) {
	currency, key = strings.ToUpper(strings.TrimSpace(currency)), strings.TrimSpace(key)
	if currency == "" || key == "" || amount <= 0 {
		return false, fmt.Errorf("%w: credit needs a currency, an amount above zero and a key", ErrInvalid)
	}
	c, err := b.store.CustomerByTenant(ctx, tenantID)
	if err != nil {
		return false, err
	}
	added := false
	if _, err := b.UpdateCustomer(ctx, c.ID, func(c *Customer) error {
		added = false
		if _, given := c.Meta[metaCreditKey+key]; given {
			return nil
		}
		if c.Meta == nil {
			c.Meta = map[string]string{}
		}
		if c.Credit == nil {
			c.Credit = map[string]int64{}
		}
		c.Meta[metaCreditKey+key] = strings.TrimSpace(currency + " " + strconv.FormatInt(amount, 10) + " " + note)
		c.Credit[currency] += amount
		added = true
		return nil
	}); err != nil {
		return false, err
	}
	if added {
		b.log.Info("saas: credit given", "tenant", tenantID, "currency", currency, "amount", amount, "key", key)
	}
	return added, nil
}

// creditLine takes use off an invoice. It remembers what it used, so a
// voided invoice can give it back.
func creditLine(c *Customer, use int64, costs LineCosts) invoice.Line {
	desc := "Credit from earlier plan changes"
	for k := range c.Meta {
		if strings.HasPrefix(k, metaCreditKey) {
			desc = "Account credit"
			break
		}
	}
	l := tagCosts(invoice.Line{Description: desc, Amount: -use}, LineCosts{Cost: -costs.Cost, Upstream: -costs.Upstream})
	meta := make(map[string]string, len(l.Meta)+3)
	for k, v := range l.Meta {
		meta[k] = v
	}
	meta[metaCreditUsed] = strconv.FormatInt(use, 10)
	if costs.Cost != 0 || costs.Upstream != 0 {
		meta[metaCostUsed], meta[metaUpUsed] = strconv.FormatInt(costs.Cost, 10), strconv.FormatInt(costs.Upstream, 10)
	}
	l.Meta = meta
	return l
}

// creditVoided gives back the credit a voided invoice had used.
func (b *Billing) creditVoided(ctx context.Context, inv *invoice.Invoice) error {
	var back int64
	var costs LineCosts
	num := func(s string) int64 { n, _ := strconv.ParseInt(s, 10, 64); return n }
	for _, l := range inv.Lines {
		back += num(l.Meta[metaCreditUsed])
		costs.Cost += num(l.Meta[metaCostUsed])
		costs.Upstream += num(l.Meta[metaUpUsed])
	}
	if back <= 0 {
		return nil
	}
	_, err := b.UpdateCustomer(ctx, inv.Meta["saas_customer"], func(c *Customer) error {
		if c.Credit == nil {
			c.Credit = map[string]int64{}
		}
		c.Credit[inv.Currency] += back
		if costs.Cost != 0 || costs.Upstream != 0 {
			if c.CreditCosts == nil {
				c.CreditCosts = map[string]LineCosts{}
			}
			cc := c.CreditCosts[inv.Currency]
			cc.Cost, cc.Upstream = cc.Cost+costs.Cost, cc.Upstream+costs.Upstream
			c.CreditCosts[inv.Currency] = cc
		}
		return nil
	})
	return err
}
