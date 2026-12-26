package saas_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/golaravel/gofilament-saas/saas"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
)

func lineOf(inv *invoice.Invoice, desc string) *invoice.Line {
	for i := range inv.Lines {
		if strings.HasPrefix(inv.Lines[i].Description, desc) {
			return &inv.Lines[i]
		}
	}
	return nil
}

func TestPricerOverridesInvoices(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	std, pro, _ := setupPrices(t, e)
	// customer a is priced by the pricer, customer b isn't
	c := e.customer(t, "a")
	e.b.UsePricer(func(_ context.Context, s *saas.Subscription, p *saas.Price, _ time.Time) (saas.PriceOverride, bool) {
		if s.CustomerID != c.ID {
			return saas.PriceOverride{}, false
		}
		if p.ID == pro.ID {
			return saas.PriceOverride{Amount: 6000, SetupFee: 5000, Cost: 4000, Note: "Billed on behalf of Acme"}, true
		}
		return saas.PriceOverride{Amount: 3000, SetupFee: 5000, Cost: 2000, Note: "Billed on behalf of Acme"}, true
	})
	s, err := e.b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: std.ID})
	if err != nil {
		t.Fatal(err)
	}
	first := e.invoice(t, s.LatestInvoiceID)
	period := lineOf(first, "std")
	if period == nil || period.Net != 3000 || period.Meta[saas.LineCost] != "2000" {
		t.Fatalf("period line %+v", period)
	}
	if fee, _ := setupLines(first); fee != 5000 {
		t.Fatalf("setup fee %d", fee)
	}
	if !strings.Contains(first.Notes, "Billed on behalf of Acme") {
		t.Fatalf("notes %q", first.Notes)
	}
	e.payInvoice(t, first.ID)
	e.clock.add(32 * 24 * time.Hour)
	if _, err := e.b.RunDue(ctx); err != nil {
		t.Fatal(err)
	}
	s = e.sub(t, s.ID)
	renewal := e.invoice(t, s.LatestInvoiceID)
	if l := lineOf(renewal, "std"); l == nil || l.Net != 3000 || l.Meta[saas.LineCost] != "2000" {
		t.Fatalf("renewal line %+v", l)
	}
	e.payInvoice(t, renewal.ID)
	// halfway through the period, upgrade to pro
	e.clock.t = s.CurrentPeriodStart.Add(s.CurrentPeriodEnd.Sub(s.CurrentPeriodStart) / 2)
	up := false
	if s, err = e.b.ChangePlan(ctx, s.ID, saas.ChangeRequest{PriceID: pro.ID, AtPeriodEnd: &up}); err != nil {
		t.Fatal(err)
	}
	change := e.invoice(t, s.LatestInvoiceID)
	credit, charge := lineOf(change, "Unused time"), lineOf(change, "Remaining time")
	if credit == nil || charge == nil {
		t.Fatalf("change lines %+v", change.Lines)
	}
	if credit.Net != -1500 || credit.Meta[saas.LineCost] != "-1000" || charge.Net != 3000 || charge.Meta[saas.LineCost] != "2000" {
		t.Fatalf("credit %+v charge %+v", credit, charge)
	}
	if fee, _ := setupLines(change); fee != 0 {
		t.Fatalf("same setup fee charged again: %d", fee)
	}

	if p := e.b.PriceFor(ctx, s, std, s.CurrentPeriodStart); p.Amount != 3000 || std.Amount != 1000 {
		t.Fatalf("priced %d, the price itself %d", p.Amount, std.Amount)
	}
	if m, err := e.b.Metrics(ctx); err != nil || m.MRR[pro.Currency] != 6000 {
		t.Fatalf("MRR %v %v", m, err)
	}

	// a subscription the pricer declines pays the list price, untagged
	other, err := e.b.Subscribe(ctx, e.customer(t, "b").ID, saas.SubscribeRequest{PriceID: std.ID})
	if err != nil {
		t.Fatal(err)
	}
	inv := e.invoice(t, other.LatestInvoiceID)
	if l := lineOf(inv, "std"); l == nil || l.Net != 1000 || l.Meta[saas.LineCost] != "" || inv.Notes != "" {
		t.Fatalf("list price line %+v notes %q", l, inv.Notes)
	}
}
