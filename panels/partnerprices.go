package panels

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/tables"
	"github.com/golaravel/golaravel/pkg/payment"
)

// partnerPrice reports whether the panel's partner sets its own prices.
func partnerPrice(ctx *filament.Context, o AgentOptions) bool {
	p, err := o.PartnerOf(ctx)
	return err == nil && p.Kind == partners.Reseller && p.Mode() == partners.PartnerPrice
}

// SellPriceRow is one price a partner-price reseller sells.
type SellPriceRow struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	List      string `json:"list"`
	Wholesale string `json:"wholesale"`
	Price     string `json:"your_price"`
	Setup     string `json:"your_setup"`
	Yours     string `json:"yours"`
	Since     string `json:"since"`
	// form values
	PriceEdit string `json:"price"`
	SetupEdit string `json:"setup_fee"`
}

// mySellPrices is a partner-price reseller's "Your prices" screen: what its
// customers pay for each price it may sell, and what of it is its own.
func mySellPrices(m *partners.Manager, o AgentOptions, group string) *filament.BaseResource[*SellPriceRow] {
	b := m.Billing()
	rows := func(ctx *filament.Context) ([]*SellPriceRow, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, nil
		}
		c := ctx.GoContext()
		plans, err := b.Plans(c)
		if err != nil {
			return nil, err
		}
		var out []*SellPriceRow
		for _, pl := range plans {
			if pl.Archived {
				continue
			}
			prices, _ := b.Prices(c, pl.ID)
			for _, pr := range prices {
				if pr.Archived || pr.Collection == saas.CollectGateway {
					continue
				}
				floor, err := m.Wholesale(c, p, pr)
				if err != nil {
					continue // not on its wholesale list: not for sale
				}
				r := &SellPriceRow{ID: pr.ID, Name: pl.Name + " · " + pr.Label(), List: payment.FormatMoney(pr.Amount, pr.Currency),
					Wholesale: payment.FormatMoney(floor, pr.Currency), Price: "Not set", Setup: "–", Yours: "–", Since: "–"}
				if h := p.SellPrices[pr.ID]; len(h) > 0 {
					last := h[len(h)-1]
					r.Price, r.Setup = payment.FormatMoney(last.Amount, pr.Currency), payment.FormatMoney(last.SetupFee, pr.Currency)
					r.Yours, r.Since = payment.FormatMoney(last.Amount-floor, pr.Currency), day(last.At)
					r.PriceEdit, r.SetupEdit = payment.Decimal(last.Amount, pr.Currency), payment.Decimal(last.SetupFee, pr.Currency)
				}
				out = append(out, r)
			}
		}
		return out, nil
	}
	res := filament.NewResource[*SellPriceRow]("your-prices").
		ModelName("Price").PluralModelName("Your prices").
		NavigationGroup(group).NavigationIcon("heroicon-tag").NavigationSort(5).
		RecordID(func(r *SellPriceRow) string { return r.ID }).
		CanViewAny(func(ctx *filament.Context) bool { return partnerPrice(ctx, o) }).
		CanCreate(func(*filament.Context) bool { return false }).
		CanDelete(func(*filament.Context, *SellPriceRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*SellPriceRow]) *tables.Table[*SellPriceRow] {
		return t.Columns(
			tables.TextColumn[*SellPriceRow]("name").Label("Plan and price").Weight("bold"),
			tables.TextColumn[*SellPriceRow]("list").Label("Our price"),
			tables.TextColumn[*SellPriceRow]("wholesale").Label("Wholesale"),
			tables.TextColumn[*SellPriceRow]("your_price").Label("Your price"),
			tables.TextColumn[*SellPriceRow]("your_setup").Label("Your setup fee"),
			tables.TextColumn[*SellPriceRow]("yours").Label("Yours each period"),
			tables.TextColumn[*SellPriceRow]("since").Label("Since"),
		).Actions(tables.EditAction[*SellPriceRow]())
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(forms.Section("Your price").
			Description("Before tax. We keep the wholesale amount each period and pay you the rest, and the whole setup fee. "+
				"Existing customers are told and pay a new price from a renewal at least 14 days away.").
			Columns(2).Schema(
			forms.TextInput("price").Label("Price per period").Required(),
			forms.TextInput("setup_fee").Label("Setup fee").HelperText("Charged once per customer. 0 for none."),
		))
	})
	res.OnUpdate(func(ctx *filament.Context, id string, data map[string]any) error {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return errNoPartner
		}
		pr, err := b.Price(ctx.GoContext(), id)
		if err != nil {
			return fmt.Errorf("record not found")
		}
		amount, err := payment.ParseDecimal(str(data["price"]), pr.Currency)
		if err != nil || amount < 0 {
			return pFieldErr("price", errors.New("enter a price, e.g. 120.00"))
		}
		setup := int64(0)
		if v := str(data["setup_fee"]); v != "" {
			if setup, err = payment.ParseDecimal(v, pr.Currency); err != nil || setup < 0 {
				return pFieldErr("setup_fee", errors.New("enter a fee, e.g. 300.00, or 0"))
			}
		}
		if _, err := m.SetSellPrice(ctx.GoContext(), p.ID, id, amount, setup, actor(ctx.GoContext())); err != nil {
			return pFieldErr("price", err)
		}
		return nil
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*SellPriceRow, int, error) {
		list, err := rows(ctx)
		return pageOf(list, page, perPage), len(list), err
	})
	res.OnFind(func(ctx *filament.Context, id string) (*SellPriceRow, error) {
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
	})
	return res
}

// MoneyRow is what was collected for a partner-price reseller, for one
// customer or (Customer "All customers") in total.
type MoneyRow struct {
	ID        string `json:"id"`
	Customer  string `json:"customer"`
	Collected string `json:"collected"`
	Held      string `json:"held"`
	Cleared   string `json:"cleared"`
	Available string `json:"available"`
	PaidOut   string `json:"paid_out"`
}

// myMoney is a partner-price reseller's Money screen: what we collected
// for it, what is on hold for the refund window, what is available for the
// next payout and what was paid out, in total and per customer.
func myMoney(m *partners.Manager, o AgentOptions, group string) *filament.BaseResource[*MoneyRow] {
	rows := func(ctx *filament.Context) ([]*MoneyRow, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, nil
		}
		c := ctx.GoContext()
		list, _, err := m.Commissions(c, partners.CommissionQuery{PartnerID: p.ID, PerPage: 100000})
		if err != nil {
			return nil, err
		}
		type sums struct{ collected, held, cleared int64 }
		by := map[string]map[string]*sums{} // tenant → currency
		labels := map[string]string{}
		for _, x := range list {
			if x.Kind != partners.KindCollection || x.Status == partners.Voided {
				continue
			}
			if by[x.TenantID] == nil {
				by[x.TenantID] = map[string]*sums{}
				labels[x.TenantID] = x.TenantID
				if a, err := m.Attribution(c, x.AttributionID); err == nil && a.CustomerLabel != "" {
					labels[x.TenantID] = a.CustomerLabel
				}
			}
			s := by[x.TenantID][x.Currency]
			if s == nil {
				s = &sums{}
				by[x.TenantID][x.Currency] = s
			}
			s.collected += x.Net()
			if x.Status == partners.Pending {
				s.held += x.Net()
			} else {
				s.cleared += x.Net()
			}
		}
		var out []*MoneyRow
		bals, err := m.Balances(c, p.ID)
		if err != nil {
			return nil, err
		}
		paid := map[string]int64{}
		if pays, _, err := m.Payouts(c, p.ID, 1, 100000); err == nil {
			for _, x := range pays {
				if x.State == "paid" || (x.State == "" && x.Status == "") {
					paid[x.Currency] += x.Amount
				}
			}
		}
		for _, bal := range bals {
			var collected, cleared int64
			for _, cur := range by {
				if s := cur[bal.Currency]; s != nil {
					collected += s.collected
					cleared += s.cleared
				}
			}
			out = append(out, &MoneyRow{ID: "total-" + bal.Currency, Customer: "All customers (" + bal.Currency + ")",
				Collected: payment.FormatMoney(collected, bal.Currency), Held: payment.FormatMoney(bal.Pending, bal.Currency),
				Available: payment.FormatMoney(bal.Payable, bal.Currency), PaidOut: payment.FormatMoney(paid[bal.Currency], bal.Currency),
				Cleared: payment.FormatMoney(cleared, bal.Currency)})
		}
		var tenants []string
		for t := range by {
			tenants = append(tenants, t)
		}
		sort.Slice(tenants, func(i, j int) bool { return labels[tenants[i]] < labels[tenants[j]] })
		for _, t := range tenants {
			for cur, s := range by[t] {
				out = append(out, &MoneyRow{ID: t + "-" + cur, Customer: labels[t], Collected: payment.FormatMoney(s.collected, cur),
					Held: payment.FormatMoney(s.held, cur), Cleared: payment.FormatMoney(s.cleared, cur), Available: "–", PaidOut: "–"})
			}
		}
		return out, nil
	}
	res := readOnly(filament.NewResource[*MoneyRow]("partner-money").
		ModelName("Money").PluralModelName("Money").
		NavigationGroup(group).NavigationIcon("heroicon-banknotes").NavigationSort(6).
		RecordID(func(r *MoneyRow) string { return r.ID }).
		CanViewAny(func(ctx *filament.Context) bool { return partnerPrice(ctx, o) }))
	res.Table(func(t *tables.Table[*MoneyRow]) *tables.Table[*MoneyRow] {
		return t.Columns(
			tables.TextColumn[*MoneyRow]("customer").Label("Customer").Weight("bold"),
			tables.TextColumn[*MoneyRow]("collected").Label("Collected for you"),
			tables.TextColumn[*MoneyRow]("held").Label("On hold"),
			tables.TextColumn[*MoneyRow]("cleared").Label("Cleared"),
			tables.TextColumn[*MoneyRow]("available").Label("Available"),
			tables.TextColumn[*MoneyRow]("paid_out").Label("Paid out"),
		)
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*MoneyRow, int, error) {
		list, err := rows(ctx)
		return pageOf(list, page, perPage), len(list), err
	})
	res.OnFind(func(ctx *filament.Context, id string) (*MoneyRow, error) {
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
	})
	return res
}

// platformLists are the platform's price lists for everyone or a tier
// (templates).
func platformLists(m *partners.Manager) func(ctx context.Context) []forms.Option {
	return func(ctx context.Context) []forms.Option {
		var out []forms.Option
		lists, _ := m.PriceLists(ctx, "")
		for _, l := range lists {
			if l.PartnerID == "" {
				out = append(out, forms.Option{Value: l.ID, Label: l.Name})
			}
		}
		return out
	}
}

// parseFees reads "USD 0.30, EUR 0.25" into minor units per currency.
func parseFees(s string) (map[string]int64, error) {
	out := map[string]int64{}
	for _, part := range strings.Split(s, ",") {
		f := strings.Fields(part)
		if len(f) == 0 {
			continue
		}
		if len(f) != 2 {
			return nil, errors.New(`write a currency and an amount, e.g. "USD 0.30"`)
		}
		cur := strings.ToUpper(f[0])
		v, err := payment.ParseDecimal(f[1], cur)
		if err != nil || v < 0 {
			return nil, fmt.Errorf("%q isn't an amount", f[1])
		}
		out[cur] = v
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// formatFees is parseFees's input for fees.
func formatFees(by map[string]int64) string {
	var parts []string
	for cur, v := range by {
		parts = append(parts, cur+" "+payment.Decimal(v, cur))
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}
