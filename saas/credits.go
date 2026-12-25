package saas

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/hmmdlthf/golaravel/pkg/ai/credits"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
)

// What a credit invoice carries in its Meta.
const (
	metaPack    = "credit_pack"
	metaCredits = "credit_amount"
)

// CreditSales sells packs of AI credits (golaravel pkg/ai/credits) to
// customers. Buying a pack issues an ordinary invoice, paid like any other
// (a pay link, a bank transfer staff record), and the credits are added once
// it is paid, however many times the payment is reported.
//
// Credits stay when an invoice gets a credit note: take them back with an
// adjustment on the meter.
type CreditSales struct {
	b     *Billing
	meter *credits.Meter
	mu    sync.Mutex // one order at a time, so a double click makes one invoice
}

// SellCredits sells meter's packs through b's invoices. The packs and their
// prices are the meter's settings. The meter's accounts are the tenants.
func (b *Billing) SellCredits(meter *credits.Meter) *CreditSales {
	s := &CreditSales{b: b, meter: meter}
	b.listen(invoice.EventPaid, func(p any) error {
		if e, ok := p.(invoice.Event); ok && e.Invoice != nil && e.Invoice.Meta[metaPack] != "" {
			if err := s.settle(context.Background(), e.Invoice); err != nil {
				b.log.Error("saas: adding bought credits", "invoice", e.Invoice.ID, "error", err)
			}
		}
		return nil
	})
	return s
}

// CreditOffer is a pack as one customer can buy it.
type CreditOffer struct {
	credits.Pack
	Currency string
	Price    int64            // minor units, before tax
	Open     *invoice.Invoice // an unpaid order for this pack
}

// Offers are the packs on sale in the tenant's currency, with the unpaid
// order of each.
func (s *CreditSales) Offers(ctx context.Context, tenant string) ([]CreditOffer, error) {
	set, err := s.meter.Settings(ctx)
	if err != nil {
		return nil, err
	}
	cur, err := s.currency(ctx, tenant)
	if err != nil {
		return nil, err
	}
	open, err := s.open(ctx, tenant)
	if err != nil {
		return nil, err
	}
	var out []CreditOffer
	for _, p := range set.Packs {
		c, price := priceIn(p, cur)
		if p.Hidden || price <= 0 {
			continue
		}
		o := CreditOffer{Pack: p, Currency: c, Price: price}
		for _, inv := range open {
			if inv.Meta[metaPack] == p.Key {
				o.Open = inv
				break
			}
		}
		out = append(out, o)
	}
	return out, nil
}

// Buy orders a pack for a tenant that has a customer (EnsureCustomer) and
// returns the invoice to pay. An unpaid order of the same pack at the same
// price is returned instead of a second one.
func (s *CreditSales) Buy(ctx context.Context, tenant, pack string) (*invoice.Invoice, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.b.store.CustomerByTenant(ctx, tenant)
	if err != nil {
		return nil, err
	}
	offers, err := s.Offers(ctx, tenant)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(offers, func(o CreditOffer) bool { return o.Key == pack })
	if i < 0 {
		return nil, fmt.Errorf("%w: this pack is not for sale", ErrInvalid)
	}
	o := offers[i]
	amount := strconv.FormatInt(o.Credits, 10)
	if o.Open != nil {
		same := o.Open.Meta[metaCredits] == amount && o.Open.Currency == o.Currency &&
			len(o.Open.Lines) == 1 && o.Open.Lines[0].UnitAmount == o.Price
		waits, err := s.b.paymentWaits(ctx, o.Open.ID)
		if err != nil {
			return nil, err
		}
		if same || waits || o.Open.AmountPaid > 0 {
			return o.Open, nil
		}
		// the pack changed since: the old order would sell the old one
		if err := s.b.voidOrder(ctx, o.Open.ID, "Replaced by a new order"); err != nil {
			return nil, err
		}
	}
	line := invoice.Line{Description: o.Name, Quantity: 1, UnitAmount: o.Price}
	if s.b.tax != nil {
		line.Tax = s.b.tax(ctx, c)
	}
	draft, err := s.b.invoices.CreateDraft(ictx(ctx), invoice.Invoice{IssuerID: s.b.issuer, Currency: o.Currency,
		Customer: partyOf(c), Ref: creditRef(tenant), Lines: []invoice.Line{line},
		Meta: map[string]string{"saas_customer": c.ID, metaPack: o.Key, metaCredits: amount}})
	if err != nil {
		return nil, err
	}
	return s.b.invoices.Finalize(ictx(ctx), draft.ID)
}

// CancelOrder voids the tenant's unpaid order of a pack. An order with a
// payment on it, or one waiting to be confirmed, stays.
func (s *CreditSales) CancelOrder(ctx context.Context, tenant, pack string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	open, err := s.open(ctx, tenant)
	if err != nil {
		return err
	}
	for _, inv := range open {
		if inv.Meta[metaPack] != pack {
			continue
		}
		if inv.AmountPaid > 0 {
			return fmt.Errorf("%w: part of this order is paid", ErrStatus)
		}
		if err := s.b.voidOrder(ctx, inv.ID, "Canceled by the customer"); err != nil {
			return err
		}
	}
	return nil
}

// Settle adds the credits of the tenant's paid orders that are still
// missing: an order paid while the credits store was down. The buying screen
// calls it; it is cheap and safe to call again.
func (s *CreditSales) Settle(ctx context.Context, tenant string) error {
	paid, _, err := s.b.invoices.Invoices(ictx(ctx), invoice.Query{CustomerID: tenant, Ref: creditRef(tenant),
		Status: invoice.Paid, Limit: 20})
	if err != nil {
		return err
	}
	for _, inv := range paid {
		err = errors.Join(err, s.settle(ctx, inv))
	}
	return err
}

func (s *CreditSales) settle(ctx context.Context, inv *invoice.Invoice) error {
	n, err := strconv.ParseInt(inv.Meta[metaCredits], 10, 64)
	if err != nil {
		return fmt.Errorf("%w: credits on invoice %s", ErrInvalid, inv.ID)
	}
	tenant := strings.TrimPrefix(inv.Ref, creditRef(""))
	added, err := s.meter.Add(ctx, credits.Entry{ID: "invoice:" + inv.ID, Account: tenant, Kind: credits.Bought,
		Amount: credits.Amount(n) * credits.Credit, Note: inv.Number})
	if added {
		s.b.log.Info("saas: credits bought", "tenant", tenant, "invoice", inv.ID, "credits", n)
	}
	return err
}

func (s *CreditSales) open(ctx context.Context, tenant string) ([]*invoice.Invoice, error) {
	list, _, err := s.b.invoices.Invoices(ictx(ctx), invoice.Query{CustomerID: tenant, Ref: creditRef(tenant),
		Status: invoice.Open, Limit: 50})
	return list, err
}

func creditRef(tenant string) string { return "credits:" + tenant }

// currency is what the tenant is billed in ("" when nothing says).
func (s *CreditSales) currency(ctx context.Context, tenant string) (string, error) {
	if sub, err := s.b.LiveSubscription(ctx, tenant); err == nil {
		return sub.Currency, nil
	} else if !errors.Is(err, ErrNotFound) {
		return "", err
	}
	c, err := s.b.store.CustomerByTenant(ctx, tenant)
	if errors.Is(err, ErrNotFound) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	return c.Currency, nil
}

// priceIn is the pack's price in cur, or its only price when the customer
// has no currency yet.
func priceIn(p credits.Pack, cur string) (string, int64) {
	if cur != "" {
		return cur, p.Prices[cur]
	}
	if len(p.Prices) == 1 {
		for c, v := range p.Prices {
			return c, v
		}
	}
	return "", 0
}
