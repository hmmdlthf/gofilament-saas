package panels

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/tables"
	"github.com/golaravel/golaravel/pkg/payment"
)

// CustomerPriceRow is a partner-price reseller's own prices for one
// customer and price.
type CustomerPriceRow struct {
	ID       string `json:"id"`
	Customer string `json:"customer"`
	Name     string `json:"name"`
	Price    string `json:"customer_price"`
	Setup    string `json:"customer_setup"`
	Since    string `json:"since"`
	// form values
	TenantID  string `json:"tenant_id"`
	PriceID   string `json:"price_id"`
	PriceEdit string `json:"price"`
	SetupEdit string `json:"setup_fee"`
}

// customerPriceID is a row's ID: the tenant and the price.
func customerPriceID(tenantID, priceID string) string { return tenantID + "~" + priceID }

// parseOptionalMoney reads an optional amount: nil when blank.
func parseOptionalMoney(v, currency string) (*int64, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil, nil
	}
	n, err := payment.ParseDecimal(v, currency)
	if err != nil || n < 0 {
		return nil, errors.New("enter an amount, e.g. 120.00, or leave it blank for your default")
	}
	return &n, nil
}

// sellableOptions are the prices a partner-price reseller may sell.
func sellableOptions(m *partners.Manager, o AgentOptions) forms.OptionsFunc {
	b := m.Billing()
	return func(ctx context.Context) []forms.Option {
		fc := filament.FromContext(ctx)
		if fc == nil {
			return nil
		}
		p, err := o.PartnerOf(fc)
		if err != nil {
			return nil
		}
		plans, _ := b.Plans(ctx)
		var out []forms.Option
		for _, pl := range plans {
			if pl.Archived {
				continue
			}
			prices, _ := b.Prices(ctx, pl.ID)
			for _, pr := range prices {
				if pr.Archived || pr.Collection == saas.CollectGateway {
					continue
				}
				if _, err := m.Wholesale(ctx, p, pr); err == nil {
					out = append(out, forms.Option{Value: pr.ID, Label: pl.Name + " · " + pr.Label()})
				}
			}
		}
		return out
	}
}

// priceCustomerOptions are a reseller's customers billed at its prices.
func priceCustomerOptions(m *partners.Manager, o AgentOptions) forms.OptionsFunc {
	return func(ctx context.Context) []forms.Option {
		fc := filament.FromContext(ctx)
		if fc == nil {
			return nil
		}
		p, err := o.PartnerOf(fc)
		if err != nil {
			return nil
		}
		attrs, _, _ := m.Attributions(ctx, partners.AttributionQuery{PartnerID: p.ID, Live: true, PerPage: 100000})
		var out []forms.Option
		for _, a := range attrs {
			if a.Mode == partners.PartnerPrice {
				out = append(out, forms.Option{Value: a.TenantID, Label: payment.Pick(a.CustomerLabel, a.TenantID)})
			}
		}
		return out
	}
}

// customerPrices is a partner-price reseller's "Customer prices" screen:
// prices for single customers, over its defaults.
func customerPrices(m *partners.Manager, o AgentOptions, group string) *filament.BaseResource[*CustomerPriceRow] {
	rows := func(ctx *filament.Context) ([]*CustomerPriceRow, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, nil
		}
		list, err := m.CustomerPrices(ctx.GoContext(), p.ID)
		if err != nil {
			return nil, err
		}
		out := make([]*CustomerPriceRow, 0, len(list))
		for _, x := range list {
			c, cur := x.Price.Currency, x.Current
			r := &CustomerPriceRow{ID: customerPriceID(x.TenantID, x.Price.ID), Customer: payment.Pick(x.CustomerLabel, x.TenantID),
				Name: x.Price.Label(), Price: "Your default", Setup: "Your default", Since: day(cur.At),
				TenantID: x.TenantID, PriceID: x.Price.ID}
			if cur.OwnAmount {
				r.Price, r.PriceEdit = payment.FormatMoney(cur.Amount, c), payment.Decimal(cur.Amount, c)
			}
			if cur.OwnSetupFee {
				r.Setup, r.SetupEdit = payment.FormatMoney(cur.SetupFee, c), payment.Decimal(cur.SetupFee, c)
			}
			out = append(out, r)
		}
		return out, nil
	}
	save := func(ctx *filament.Context, tenantID, priceID string, data map[string]any) error {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return errNoPartner
		}
		pr, err := m.Billing().Price(ctx.GoContext(), priceID)
		if err != nil {
			return pFieldErr("price_id", errors.New("choose a plan and price"))
		}
		amount, err := parseOptionalMoney(str(data["price"]), pr.Currency)
		if err != nil {
			return pFieldErr("price", err)
		}
		setup, err := parseOptionalMoney(str(data["setup_fee"]), pr.Currency)
		if err != nil {
			return pFieldErr("setup_fee", err)
		}
		_, err = m.SetCustomerPrice(ctx.GoContext(), p.ID, tenantID, partners.CustomerPriceRequest{PriceID: priceID,
			Amount: amount, SetupFee: setup, By: actor(ctx.GoContext())})
		if err != nil {
			return pFieldErr("price", err)
		}
		return nil
	}
	find := func(ctx *filament.Context, id string) (*CustomerPriceRow, error) {
		list, err := rows(ctx)
		if err != nil {
			return nil, err
		}
		for _, r := range list {
			if r.ID == id {
				return r, nil
			}
		}
		return nil, fmt.Errorf("record not found")
	}
	res := filament.NewResource[*CustomerPriceRow]("customer-prices").
		ModelName("Customer price").PluralModelName("Customer prices").
		NavigationGroup(group).NavigationIcon("heroicon-user-circle").NavigationSort(5).
		RecordID(func(r *CustomerPriceRow) string { return r.ID }).
		CanViewAny(func(ctx *filament.Context) bool { return partnerPrice(ctx, o) }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*CustomerPriceRow]) *tables.Table[*CustomerPriceRow] {
		return t.Columns(
			tables.TextColumn[*CustomerPriceRow]("customer").Label("Customer").Weight("bold"),
			tables.TextColumn[*CustomerPriceRow]("name").Label("Plan and price"),
			tables.TextColumn[*CustomerPriceRow]("customer_price").Label("Price"),
			tables.TextColumn[*CustomerPriceRow]("customer_setup").Label("Setup fee"),
			tables.TextColumn[*CustomerPriceRow]("since").Label("Since"),
		).Actions(tables.EditAction[*CustomerPriceRow](), tables.DeleteAction[*CustomerPriceRow]().Label("Use my defaults"))
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(forms.Section("Prices for this customer").
			Description("Before tax. Leave an amount blank to use your default. The price can't be below wholesale; "+
				"a new price reaches an existing subscription from a renewal at least 14 days away, and the customer is told. "+
				"The setup fee is charged once, on the customer's first invoice of the plan.").
			Columns(2).Schema(
			forms.Select("tenant_id").Label("Customer").Required().OptionsUsing(priceCustomerOptions(m, o)).HiddenOnEdit(),
			forms.Select("price_id").Label("Plan and price").Required().OptionsUsing(sellableOptions(m, o)).HiddenOnEdit(),
			forms.TextInput("price").Label("Price per period"),
			forms.TextInput("setup_fee").Label("Setup fee").HelperText("0 for none."),
		))
	})
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error {
		t, pid := str(data["tenant_id"]), str(data["price_id"])
		if t == "" {
			return pFieldErr("tenant_id", errors.New("choose a customer"))
		}
		if str(data["price"]) == "" && str(data["setup_fee"]) == "" {
			return pFieldErr("price", errors.New("enter a price or a setup fee"))
		}
		return save(ctx, t, pid, data)
	})
	res.OnUpdate(func(ctx *filament.Context, id string, data map[string]any) error {
		r, err := find(ctx, id)
		if err != nil {
			return err
		}
		return save(ctx, r.TenantID, r.PriceID, data)
	})
	res.OnDelete(func(ctx *filament.Context, id string) error {
		r, err := find(ctx, id)
		if err != nil {
			return err
		}
		return save(ctx, r.TenantID, r.PriceID, map[string]any{})
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*CustomerPriceRow, int, error) {
		list, err := rows(ctx)
		return pageOf(list, page, perPage), len(list), err
	})
	res.OnFind(find)
	return res
}
