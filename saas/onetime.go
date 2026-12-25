package saas

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/hmmdlthf/golaravel/pkg/invoice"
)

// metaAddon names the one-time add-on an invoice sells, in its Meta.
const metaAddon = "saas_addon"

// BuyAddon orders a one-time add-on (AddonPrice.Once) for a tenant with a live
// subscription and returns the invoice to pay. Once it is paid, however it is
// paid, the customer owns the add-on: FeaturePlans gives its features with
// every later plan, and nothing is billed again. An unpaid order at the same
// price is returned instead of a second one.
//
// A credit note doesn't take the add-on back: remove it from
// Customer.OwnedAddons with UpdateCustomer.
func (b *Billing) BuyAddon(ctx context.Context, tenant, key string) (*invoice.Invoice, error) {
	b.orders.Lock() // a double click makes one invoice
	defer b.orders.Unlock()
	a, err := b.store.AddonByKey(ctx, key)
	if err != nil {
		return nil, err
	}
	s, err := b.LiveSubscription(ctx, tenant)
	if errors.Is(err, ErrNotFound) {
		return nil, fmt.Errorf("%w: an add-on needs a subscription first", ErrStatus)
	} else if err != nil {
		return nil, err
	}
	c, err := b.store.Customer(ctx, s.CustomerID)
	if err != nil {
		return nil, err
	}
	plan, err := b.store.Plan(ctx, s.PlanID)
	if err != nil {
		return nil, err
	}
	price := a.Prices[s.Currency].Once
	switch {
	case a.IncludedIn(plan):
		return nil, fmt.Errorf("%w: %s is included in the plan", ErrStatus, a.Name)
	case !c.OwnedAddons[key].IsZero() || slices.Contains(s.Addons, key):
		return nil, fmt.Errorf("%w: %s is already active", ErrStatus, a.Name)
	case a.Archived || price <= 0:
		return nil, fmt.Errorf("%w: %s is not for sale in %s", ErrInvalid, a.Name, s.Currency)
	}
	open, err := b.AddonOrder(ctx, tenant, key)
	if err != nil {
		return nil, err
	}
	if open != nil {
		waits, err := b.paymentWaits(ctx, open.ID)
		if err != nil {
			return nil, err
		}
		if waits || open.AmountPaid > 0 || (open.Currency == s.Currency && len(open.Lines) == 1 && open.Lines[0].UnitAmount == price) {
			return open, nil
		}
		if err := b.voidOrder(ctx, open.ID, "Replaced by a new order"); err != nil {
			return nil, err
		}
	}
	line := invoice.Line{Description: a.Name, Quantity: 1, UnitAmount: price}
	if b.tax != nil {
		line.Tax = b.tax(ctx, c)
	}
	draft, err := b.invoices.CreateDraft(ictx(ctx), invoice.Invoice{IssuerID: b.issuer, Currency: s.Currency,
		Customer: partyOf(c), Ref: addonRef(tenant, key), Lines: []invoice.Line{line},
		Meta: map[string]string{"saas_customer": c.ID, metaAddon: key}})
	if err != nil {
		return nil, err
	}
	return b.invoices.Finalize(ictx(ctx), draft.ID)
}

// AddonOrder is the tenant's unpaid order of a one-time add-on, or nil.
func (b *Billing) AddonOrder(ctx context.Context, tenant, key string) (*invoice.Invoice, error) {
	list, _, err := b.invoices.Invoices(ictx(ctx), invoice.Query{CustomerID: tenant, Ref: addonRef(tenant, key),
		Status: invoice.Open, Limit: 1})
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return list[0], nil
}

// CancelAddonOrder voids the tenant's unpaid order of a one-time add-on. An
// order with a payment on it, or one waiting to be confirmed, stays.
func (b *Billing) CancelAddonOrder(ctx context.Context, tenant, key string) error {
	b.orders.Lock()
	defer b.orders.Unlock()
	inv, err := b.AddonOrder(ctx, tenant, key)
	if err != nil || inv == nil {
		return err
	}
	if inv.AmountPaid > 0 {
		return fmt.Errorf("%w: part of this order is paid", ErrStatus)
	}
	return b.voidOrder(ctx, inv.ID, "Canceled by the customer")
}

// addonPaid gives the customer the one-time add-on a paid invoice sold.
func (b *Billing) addonPaid(ctx context.Context, inv *invoice.Invoice) error {
	key, customer := inv.Meta[metaAddon], inv.Meta["saas_customer"]
	if key == "" || customer == "" || inv.Status != invoice.Paid {
		return nil
	}
	added := false
	c, err := b.UpdateCustomer(ctx, customer, func(c *Customer) error {
		if added = c.OwnedAddons[key].IsZero(); added {
			if c.OwnedAddons == nil {
				c.OwnedAddons = map[string]time.Time{}
			}
			c.OwnedAddons[key] = b.now()
		}
		return nil
	})
	if err != nil || !added {
		return err
	}
	if s, err := b.LiveSubscription(ctx, c.TenantID); err == nil {
		b.dispatch(EventSubscriptionUpdated, Event{Subscription: s, From: s.Status, Reason: "addon_bought"})
	}
	return nil
}

func addonRef(tenant, key string) string { return "addon-order:" + key + ":" + tenant }
