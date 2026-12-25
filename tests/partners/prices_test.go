package partners_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/golaravel/gofilament-affiliates/partners"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
)

// priceEnv is a reseller program whose wholesale template sells Pro
// ($100 list) at $80 wholesale.
func priceEnv(t *testing.T) (*env, *partners.PriceList) {
	t.Helper()
	e := newEnv(t, partners.Config{Agents: true, Resellers: true})
	ctx := context.Background()
	must(e.m.SaveTier(ctx, &partners.Tier{Kind: partners.Reseller, Key: "registered", Name: "Registered", Rank: 1, Discount: 1000}))
	tpl := must(e.m.SavePriceList(ctx, &partners.PriceList{Name: "Wholesale", Items: map[string]int64{e.pro.ID: 8000}}))
	must(e.m.UpdateSettings(ctx, func(s *partners.Settings) error { s.WholesaleListID = tpl.ID; return nil }))
	return e, tpl
}

// ownList is the reseller's own wholesale list.
func ownList(t *testing.T, e *env, p *partners.Partner) *partners.PriceList {
	t.Helper()
	for _, l := range must(e.m.PriceLists(context.Background(), "")) {
		if l.PartnerID == p.ID {
			return l
		}
	}
	t.Fatalf("%s has no wholesale list", p.Name)
	return nil
}

// priceEvents records EventPriceChanged and EventFloorRaised payloads.
type priceEvents struct {
	mu      sync.Mutex
	changes []partners.PriceChange
	floors  []string
}

func watchPrices(e *env) *priceEvents {
	w := &priceEvents{}
	e.ev.Listen(partners.EventPriceChanged, func(p any) error {
		if ev, ok := p.(partners.Event); ok && ev.PriceChange != nil {
			w.mu.Lock()
			w.changes = append(w.changes, *ev.PriceChange)
			w.mu.Unlock()
		}
		return nil
	})
	e.ev.Listen(partners.EventFloorRaised, func(p any) error {
		if ev, ok := p.(partners.Event); ok {
			w.mu.Lock()
			w.floors = append(w.floors, ev.Reason)
			w.mu.Unlock()
		}
		return nil
	})
	return w
}

func periodLine(inv *invoice.Invoice) *invoice.Line {
	for i := range inv.Lines {
		if inv.Lines[i].Meta["fee"] != saas.FeeSetup && inv.Lines[i].Amount > 0 {
			return &inv.Lines[i]
		}
	}
	return nil
}

func TestApprovePartnerPriceCopiesWholesale(t *testing.T) {
	e, tpl := priceEnv(t)
	ctx := context.Background()
	open(t, e.m, partners.Reseller)
	p := must(e.m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: "Own Prices", Email: "a@own.test", Country: "gb", TaxID: "GB1"}))
	p = must(e.m.Approve(ctx, p.ID, partners.ApproveRequest{BillingMode: partners.PartnerPrice}))
	l := ownList(t, e, p)
	if l.ID == tpl.ID || l.Items[e.pro.ID] != 8000 {
		t.Fatalf("own list %+v", l)
	}
	steps := must(e.m.Checklist(ctx, p.ID))
	found := false
	for _, s := range steps {
		if s.Key == partners.StepPrices {
			found = s.Required && !s.Done
		}
	}
	if !found {
		t.Fatalf("no required prices step: %+v", steps)
	}
	// an agent or a distributor's reseller can't be put on it
	if _, err := e.m.SetBillingMode(ctx, e.activeAgent(t, "Ag", "ag@ag.test").ID, partners.PartnerPrice, "staff"); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("agent on partner prices: %v", err)
	}
}

func TestSellPriceFloor(t *testing.T) {
	e, _ := priceEnv(t)
	ctx := context.Background()
	r := e.activeReseller(t, "Own Prices", "a@own.test", partners.PartnerPrice)
	if _, err := e.m.SetSellPrice(ctx, r.ID, e.pro.ID, 7999, 0, "r1"); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("below wholesale: %v", err)
	}
	if _, err := e.m.SetSellPrice(ctx, r.ID, e.card.ID, 9000, 0, "r1"); !errors.Is(err, partners.ErrInvalid) {
		t.Fatalf("not on the list: %v", err)
	}
	if _, err := e.m.SetSellPrice(ctx, r.ID, e.pro.ID, 8000, 0, "r1"); err != nil {
		t.Fatalf("at wholesale: %v", err)
	}
	plain := e.activeReseller(t, "Plain", "a@plain.test", "")
	if _, err := e.m.SetSellPrice(ctx, plain.ID, e.pro.ID, 9000, 0, "r1"); !errors.Is(err, partners.ErrStatus) {
		t.Fatalf("platform-bills reseller: %v", err)
	}
	if r = must(e.m.Partner(ctx, r.ID)); r.Status != partners.Active {
		t.Fatalf("status %s", r.Status)
	}
}

func TestSellPriceNotice(t *testing.T) {
	e, _ := priceEnv(t)
	ctx := context.Background()
	w := watchPrices(e)
	r := e.activeReseller(t, "Own Prices", "a@own.test", partners.PartnerPrice) // Pro at $120, $300 setup
	e.customer(t, "acme")
	must(e.m.AttributeManual(ctx, "acme", r.ID, "staff"))
	c := must(e.b.CustomerByTenant(ctx, "acme"))
	s := must(e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: e.pro.ID}))
	first := must(e.inv.Invoice(invoice.ForPlatform(ctx), s.LatestInvoiceID))
	if l := periodLine(first); l == nil || l.Net != 12000 || l.Meta[saas.LineCost] != "8000" {
		t.Fatalf("first period line %+v", l)
	}
	e.payNext(t, s.ID)

	// ten days in, the reseller raises Pro to $130: the renewal 20 days
	// later is only 20 days off, so the $130 starts the period after it
	e.clock.add(10 * 24 * time.Hour)
	must(e.m.SetSellPrice(ctx, r.ID, e.pro.ID, 13000, 30000, "r1"))
	if len(w.changes) != 1 {
		t.Fatalf("price change events %+v", w.changes)
	}
	ch := w.changes[0]
	if ch.TenantID != "acme" || ch.From != 12000 || ch.To != 13000 || !ch.Starts.Equal(s.CurrentPeriodEnd) {
		// the renewal is 21 days away (≥ 14): it starts then
		t.Fatalf("change %+v (period end %s)", ch, s.CurrentPeriodEnd)
	}
	// a new customer pays $130 at once, with no notice
	e.customer(t, "beta")
	must(e.m.AttributeManual(ctx, "beta", r.ID, "staff"))
	cb := must(e.b.CustomerByTenant(ctx, "beta"))
	sb := must(e.b.Subscribe(ctx, cb.ID, saas.SubscribeRequest{PriceID: e.pro.ID}))
	if l := periodLine(must(e.inv.Invoice(invoice.ForPlatform(ctx), sb.LatestInvoiceID))); l == nil || l.Net != 13000 {
		t.Fatalf("new customer line %+v", l)
	}
	if len(w.changes) != 1 {
		t.Fatalf("new customer was noticed: %+v", w.changes)
	}
	// the renewal is at $130
	e.clock.t = s.CurrentPeriodEnd.Add(time.Hour)
	must(e.b.RunDue(ctx))
	s = must(e.b.Subscription(ctx, s.ID))
	if l := periodLine(must(e.inv.Invoice(invoice.ForPlatform(ctx), s.LatestInvoiceID))); l == nil || l.Net != 13000 {
		t.Fatalf("renewal line %+v", l)
	}
}

func TestSellPriceNoticeTooShort(t *testing.T) {
	e, _ := priceEnv(t)
	ctx := context.Background()
	r := e.activeReseller(t, "Own Prices", "a@own.test", partners.PartnerPrice)
	e.customer(t, "acme")
	must(e.m.AttributeManual(ctx, "acme", r.ID, "staff"))
	c := must(e.b.CustomerByTenant(ctx, "acme"))
	s := must(e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: e.pro.ID}))
	e.payNext(t, s.ID)
	// 25 days in, the renewal is 6 days off: it stays at $120
	e.clock.add(25 * 24 * time.Hour)
	must(e.m.SetSellPrice(ctx, r.ID, e.pro.ID, 13000, 30000, "r1"))
	e.clock.t = s.CurrentPeriodEnd.Add(time.Hour)
	must(e.b.RunDue(ctx))
	s = must(e.b.Subscription(ctx, s.ID))
	if l := periodLine(must(e.inv.Invoice(invoice.ForPlatform(ctx), s.LatestInvoiceID))); l == nil || l.Net != 12000 {
		t.Fatalf("renewal inside the notice period %+v", l)
	}
}

func TestFloorRaised(t *testing.T) {
	e, _ := priceEnv(t)
	ctx := context.Background()
	w := watchPrices(e)
	r := e.activeReseller(t, "Own Prices", "a@own.test", partners.PartnerPrice) // $120
	e.customer(t, "acme")
	must(e.m.AttributeManual(ctx, "acme", r.ID, "staff"))
	c := must(e.b.CustomerByTenant(ctx, "acme"))
	s := must(e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: e.pro.ID}))
	e.payNext(t, s.ID)
	l := ownList(t, e, r)
	l.Items[e.pro.ID] = 12500
	must(e.m.SavePriceList(ctx, l))
	if len(w.floors) != 1 || len(w.changes) != 1 || w.changes[0].To != 12500 {
		t.Fatalf("floors %v changes %+v", w.floors, w.changes)
	}
	r = must(e.m.Partner(ctx, r.ID))
	if h := r.SellPrices[e.pro.ID]; h[len(h)-1].Amount != 12500 || h[len(h)-1].By != "system" {
		t.Fatalf("history %+v", h)
	}
	// never below wholesale, even inside the notice period
	e.clock.t = s.CurrentPeriodEnd.Add(time.Hour)
	must(e.b.RunDue(ctx))
	s = must(e.b.Subscription(ctx, s.ID))
	if l := periodLine(must(e.inv.Invoice(invoice.ForPlatform(ctx), s.LatestInvoiceID))); l == nil || l.Net != 12500 {
		t.Fatalf("renewal below wholesale %+v", l)
	}
}
