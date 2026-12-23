package saas

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	gcontext "github.com/hmmdlthf/golaravel/pkg/context"
	"github.com/hmmdlthf/golaravel/pkg/features"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
	"github.com/hmmdlthf/golaravel/pkg/payment"
	"github.com/hmmdlthf/golaravel/pkg/router"
)

// FeaturePlans gives golaravel's features manager each tenant's plan: the
// plan of its live subscription (trialing, active or past due), with the
// subscription's add-ons and the one-time ones the customer owns.
//
//	features.New(features.Options{DB: db, Plans: billing.FeaturePlans()})
func (b *Billing) FeaturePlans() features.Plans {
	return features.PlansFunc(func(ctx context.Context, tenant string) (string, map[string]any, error) {
		s, err := b.LiveSubscription(ctx, tenant)
		if errors.Is(err, ErrNotFound) {
			return "", nil, nil
		}
		if err != nil {
			return "", nil, err
		}
		p, err := b.store.Plan(ctx, s.PlanID)
		if err != nil {
			return "", nil, err
		}
		keys := slices.Clone(s.Addons)
		if c, err := b.store.Customer(ctx, s.CustomerID); err == nil {
			keys = append(keys, slices.Sorted(maps.Keys(c.OwnedAddons))...)
		} else if !errors.Is(err, ErrNotFound) {
			return "", nil, err
		}
		if len(keys) == 0 {
			return p.Key, p.Features, nil
		}
		addons := make([]*Addon, 0, len(keys))
		for _, k := range keys {
			if a, err := b.store.AddonByKey(ctx, k); err == nil {
				addons = append(addons, a)
			}
		}
		return p.Key, mergeAddonFeatures(p.Features, addons), nil
	})
}

// Links
//
// Customers act on their billing from links the module signs: save a card,
// pay an open invoice, finish a gateway checkout. A link names its record
// and expires; Routes serves them, so they work from emails, the customer
// billing screens and the Flutter app alike.

// linkTTL is how long a signed link works.
const linkTTL = 7 * 24 * time.Hour

func (b *Billing) sign(kind, id string, exp int64) string {
	m := hmac.New(sha256.New, b.linkKey)
	m.Write([]byte(kind + "|" + id + "|" + strconv.FormatInt(exp, 10)))
	return hex.EncodeToString(m.Sum(nil))
}

func (b *Billing) link(kind, id string) string {
	if len(b.linkKey) == 0 {
		return ""
	}
	exp := b.now().Add(linkTTL).Unix()
	q := url.Values{"id": {id}, "exp": {strconv.FormatInt(exp, 10)}, "sig": {b.sign(kind, id, exp)}}
	return b.baseURL + b.prefix + "/" + kind + "?" + q.Encode()
}

func (b *Billing) verify(kind string, q url.Values) (string, bool) {
	if len(b.linkKey) == 0 {
		return "", false
	}
	id := q.Get("id")
	exp, err := strconv.ParseInt(q.Get("exp"), 10, 64)
	if err != nil || id == "" || b.now().Unix() > exp {
		return "", false
	}
	return id, hmac.Equal([]byte(q.Get("sig")), []byte(b.sign(kind, id, exp)))
}

// CardLink is a link where the customer saves (or replaces) their card.
func (b *Billing) CardLink(customerID string) string { return b.link("card", customerID) }

// PayLink is a link where the customer pays an open invoice.
func (b *Billing) PayLink(invoiceID string) string { return b.link("pay", invoiceID) }

// CheckoutLink is a link to finish a gateway-run subscription's checkout.
func (b *Billing) CheckoutLink(subID string) string { return b.link("checkout", subID) }

func (b *Billing) back(c *Customer) string {
	if b.returnURL != nil && c != nil {
		if u := b.returnURL(c); u != "" {
			return u
		}
	}
	return payment.Pick(b.baseURL, "/")
}

// Routes mounts the link endpoints under Prefix (default /billing):
//
//	GET /billing/card      save a card
//	GET /billing/pay       pay an invoice
//	GET /billing/checkout  finish a gateway checkout
//	GET /billing/invoice   an invoice's printable page
func (b *Billing) Routes(r router.RouteRegistrar) {
	r.GET(b.prefix+"/card", b.handleCard)
	r.GET(b.prefix+"/pay", b.handlePay)
	r.GET(b.prefix+"/checkout", b.handleCheckout)
	r.GET(b.prefix+"/invoice", b.handleInvoice)
}

func linkGone(c *gcontext.Context) error {
	return c.String(http.StatusGone, "This link has expired. Open your billing page for a new one.")
}

func (b *Billing) handleCard(c *gcontext.Context) error {
	id, ok := b.verify("card", c.Request.URL.Query())
	if !ok {
		return linkGone(c)
	}
	cust, err := b.store.Customer(c.Context(), id)
	if err != nil {
		return linkGone(c)
	}
	_, payURL, err := b.SaveCard(c.Context(), id, "", b.back(cust), b.back(cust))
	if err != nil {
		b.log.Error("saas: card link", "customer", id, "error", err)
		return c.String(http.StatusBadGateway, "The card page could not be opened. Try again shortly.")
	}
	return c.Redirect(http.StatusSeeOther, payURL)
}

func (b *Billing) handlePay(c *gcontext.Context) error {
	id, ok := b.verify("pay", c.Request.URL.Query())
	if !ok {
		return linkGone(c)
	}
	ctx := c.Context()
	inv, err := b.invoices.Invoice(ictx(ctx), id)
	if err != nil {
		return linkGone(c)
	}
	cust, _ := b.store.Customer(ctx, inv.Meta["saas_customer"])
	if inv.Status != invoice.Open && inv.Status != invoice.Uncollectible {
		return c.Redirect(http.StatusSeeOther, b.back(cust))
	}
	gw := b.gateway
	if s, err := b.store.Subscription(ctx, inv.Meta["saas_subscription"]); err == nil {
		if p, err := b.store.Price(ctx, s.PriceID); err == nil && p.GatewayID != "" && p.Collection != CollectGateway {
			gw = p.GatewayID
		}
	}
	req := payment.CheckoutRequest{Reference: inv.Number, Amount: inv.AmountDue, Currency: inv.Currency,
		Description: "Invoice " + inv.Number, SuccessURL: b.back(cust), CancelURL: b.back(cust),
		Metadata: map[string]string{"saas_invoice": inv.ID, "saas_subscription": inv.Meta["saas_subscription"]}}
	if cust != nil {
		req.Customer = payment.Customer{FirstName: cust.Name, Email: cust.Email}
	}
	p, err := b.payments.Checkout(pctx(ctx), gw, req)
	if err != nil {
		b.log.Error("saas: pay link", "invoice", id, "error", err)
		return c.String(http.StatusBadGateway, "The payment page could not be opened. Try again shortly.")
	}
	return c.Redirect(http.StatusSeeOther, b.payments.PayURL(p))
}

func (b *Billing) handleCheckout(c *gcontext.Context) error {
	id, ok := b.verify("checkout", c.Request.URL.Query())
	if !ok {
		return linkGone(c)
	}
	s, err := b.store.Subscription(c.Context(), id)
	if err != nil {
		return linkGone(c)
	}
	if s.CheckoutURL == "" {
		cust, _ := b.store.Customer(c.Context(), s.CustomerID)
		return c.Redirect(http.StatusSeeOther, b.back(cust))
	}
	return c.Redirect(http.StatusSeeOther, s.CheckoutURL)
}
