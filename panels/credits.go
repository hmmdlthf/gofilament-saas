package panels

import (
	"context"
	"errors"
	"fmt"

	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament/pkg/aicredits"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/tables"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
	"github.com/hmmdlthf/golaravel/pkg/payment"
)

// CreditPacksSlug is the buying screen's slug, for a "Buy credits" link.
const CreditPacksSlug = "ai-buy"

// CreditPackRow is a pack of AI credits a tenant can buy.
type CreditPackRow struct {
	Key         string `json:"key"`
	Name        string `json:"name"`
	CreditsText string `json:"credits_text"`
	PriceText   string `json:"price_text"`
	Status      string `json:"status"` // "available", "to_pay", "confirming"
	PayURL      string `json:"-"`
}

// CreditPacks is the tenant's screen to buy AI credits: the packs, Buy, then
// Pay. Add it to the tenants' panel with p.Resource. payURL makes the link to
// pay an order; nil uses Billing.PayLink.
func CreditPacks(b *saas.Billing, sales *saas.CreditSales, o CustomerOptions,
	payURL func(ctx *filament.Context, inv *invoice.Invoice) string) *filament.BaseResource[*CreditPackRow] {
	o = o.defaults()
	if payURL == nil {
		payURL = func(_ *filament.Context, inv *invoice.Invoice) string { return b.PayLink(inv.ID) }
	}
	res := filament.NewResource[*CreditPackRow](CreditPacksSlug).
		ModelName("AI credit pack").PluralModelName("Buy AI credits").
		NavigationGroup(payment.Pick(o.NavigationGroup, "Billing")).NavigationIcon("heroicon-sparkles").NavigationSort(4).
		RecordID(func(r *CreditPackRow) string { return r.Key }).
		CanCreate(func(*filament.Context) bool { return false }).
		CanEdit(func(*filament.Context, *CreditPackRow) bool { return false }).
		CanDelete(func(*filament.Context, *CreditPackRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*CreditPackRow]) *tables.Table[*CreditPackRow] {
		return t.Columns(
			tables.TextColumn[*CreditPackRow]("name").Label("Pack").Weight("bold"),
			tables.TextColumn[*CreditPackRow]("credits_text").Label("Credits"),
			tables.TextColumn[*CreditPackRow]("price_text").Label("Price"),
			tables.BadgeColumn[*CreditPackRow]("status").Label("Order").
				Labels(map[string]string{"available": "Not ordered", "to_pay": "To pay", "confirming": "Payment being checked"}).
				Colors(map[string]string{"available": "gray", "to_pay": "warning", "confirming": "info"}),
		).Actions(
			tables.Action[*CreditPackRow]("buy").Label("Buy").Icon("heroicon-shopping-cart").Color("primary").
				Visible(func(r *CreditPackRow) bool { return r.Status == "available" }).
				RequiresConfirmation().
				ModalDescription("You get an invoice for this pack. The credits are added as soon as it is paid, and they keep until you use them.").
				Handle(func(ctx context.Context, r *CreditPackRow, _ map[string]any) error {
					fc := filament.FromContext(ctx)
					if fc == nil {
						return errors.New("sign in again")
					}
					tenant := o.TenantOf(fc)
					if tenant == "" {
						return errors.New("choose a workspace first")
					}
					details := o.NewCustomer(fc)
					details.TenantID = tenant
					if _, err := b.EnsureCustomer(ctx, details); err != nil {
						return plainErr(err)
					}
					_, err := sales.Buy(ctx, tenant, r.Key)
					return plainErr(err)
				}).SuccessMessage("Ordered. Press Pay to get the credits."),
			tables.Action[*CreditPackRow]("pay").Label("Pay").Icon("heroicon-banknotes").Color("primary").
				Visible(func(r *CreditPackRow) bool { return r.PayURL != "" }).
				URL(func(r *CreditPackRow) string { return r.PayURL }),
			tables.Action[*CreditPackRow]("cancel").Label("Cancel order").Icon("heroicon-x-circle").Color("danger").
				Visible(func(r *CreditPackRow) bool { return r.Status == "to_pay" }).
				RequiresConfirmation().
				Handle(func(ctx context.Context, r *CreditPackRow, _ map[string]any) error {
					fc := filament.FromContext(ctx)
					if fc == nil {
						return errors.New("sign in again")
					}
					return plainErr(sales.CancelOrder(ctx, o.TenantOf(fc), r.Key))
				}).SuccessMessage("Order canceled"),
		)
	})
	rows := func(ctx *filament.Context) ([]*CreditPackRow, error) {
		tenant := o.TenantOf(ctx)
		if tenant == "" {
			return nil, nil
		}
		if err := sales.Settle(ctx.GoContext(), tenant); err != nil {
			return nil, err
		}
		offers, err := sales.Offers(ctx.GoContext(), tenant)
		if err != nil {
			return nil, err
		}
		var open []string
		for _, of := range offers {
			if of.Open != nil {
				open = append(open, of.Open.ID)
			}
		}
		waiting, err := b.WaitingPayments(ctx.GoContext(), open...)
		if err != nil {
			return nil, err
		}
		out := make([]*CreditPackRow, 0, len(offers))
		for _, of := range offers {
			r := &CreditPackRow{Key: of.Key, Name: of.Name, CreditsText: aicredits.Number(of.Credits),
				PriceText: aicredits.Money(of.Currency, of.Price), Status: "available"}
			if of.Open != nil {
				r.Status, r.PayURL = "to_pay", payURL(ctx, of.Open)
				if waiting[of.Open.ID].Count > 0 {
					r.Status = "confirming"
				}
			}
			out = append(out, r)
		}
		return out, nil
	}
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*CreditPackRow, int, error) {
		all, err := rows(ctx)
		return pageOf(all, page, perPage), len(all), err
	})
	res.OnFind(func(ctx *filament.Context, id string) (*CreditPackRow, error) {
		all, err := rows(ctx)
		if err != nil {
			return nil, err
		}
		for _, r := range all {
			if r.Key == id {
				return r, nil
			}
		}
		return nil, fmt.Errorf("record not found")
	})
	return res
}
