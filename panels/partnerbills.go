package panels

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/infolists"
	"github.com/golaravel/gofilament/pkg/tables"
	"github.com/golaravel/gofilament/pkg/widgets"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
	"github.com/hmmdlthf/golaravel/pkg/payment"
)

// ---- price lists ------------------------------------------------------------------------

// PriceListRow is a price list as the panels show it.
type PriceListRow struct {
	*partners.PriceList
	Owner     string           `json:"owner"`
	For       string           `json:"for"`
	ItemsText string           `json:"items_text"`
	ItemsData []map[string]any `json:"items_data"`
}

func priceListRow(ctx context.Context, m *partners.Manager, l *partners.PriceList) *PriceListRow {
	r := &PriceListRow{PriceList: l, Owner: "Platform", For: "Everyone"}
	if o, err := m.Partner(ctx, l.OwnerID); err == nil {
		r.Owner = o.Name
	}
	if p, err := m.Partner(ctx, l.PartnerID); err == nil {
		r.For = p.Name
	} else if t, err := m.Tier(ctx, l.TierID); err == nil {
		r.For = t.Kind.Label() + "s on " + t.Name
	}
	ids := make([]string, 0, len(l.Items))
	for id := range l.Items {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var lines []string
	for _, id := range ids {
		cur, label := "USD", id
		if pr, err := m.Billing().Price(ctx, id); err == nil {
			cur, label = pr.Currency, priceName(ctx, m.Billing(), pr)
		}
		lines = append(lines, label+": "+payment.FormatMoney(l.Items[id], cur))
		r.ItemsData = append(r.ItemsData, map[string]any{"price_id": id, "cost": payment.Decimal(l.Items[id], cur)})
	}
	r.ItemsText = strings.Join(lines, "\n")
	return r
}

func priceName(ctx context.Context, b *saas.Billing, p *saas.Price) string {
	name := p.PlanID
	if pl, err := b.Plan(ctx, p.PlanID); err == nil {
		name = pl.Name
	}
	return name + " · " + p.Label()
}

// MarshalJSON flattens the row so the edit form fills in.
func (r *PriceListRow) MarshalJSON() ([]byte, error) {
	return marshalWith(r.PriceList, map[string]any{"owner": r.Owner, "for": r.For, "items_text": r.ItemsText, "items_data": r.ItemsData})
}

// priceListsResource manages the price lists an owner sells at: the
// platform's (owner "" in the super admin) or a distributor's (ownerOf).
func priceListsResource(m *partners.Manager, group string, ownerOf func(ctx *filament.Context) (string, error)) *filament.BaseResource[*PriceListRow] {
	b := m.Billing()
	res := filament.NewResource[*PriceListRow]("partner-price-lists").
		ModelName("Price list").PluralModelName("Price lists").
		NavigationGroup(group).NavigationIcon("heroicon-tag").NavigationSort(5).
		RecordID(func(r *PriceListRow) string { return r.ID }).
		CanDelete(func(*filament.Context, *PriceListRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*PriceListRow]) *tables.Table[*PriceListRow] {
		return t.Columns(
			tables.TextColumn[*PriceListRow]("name").Label("Price list").Weight("bold"),
			tables.TextColumn[*PriceListRow]("owner").Label("Sold by"),
			tables.TextColumn[*PriceListRow]("for").Label("For"),
			tables.TextColumn[*PriceListRow]("items_text").Label("Costs"),
		).Actions(tables.ViewAction[*PriceListRow](), tables.EditAction[*PriceListRow]())
	})
	buyers := func(ctx context.Context) []forms.Option {
		fc := filament.FromContext(ctx)
		owner := ""
		if fc != nil {
			owner, _ = ownerOf(fc)
		}
		var out []forms.Option
		all, _, _ := m.Partners(ctx, partners.PartnerQuery{Statuses: []partners.Status{partners.Onboarding, partners.Active, partners.Suspended}})
		for _, p := range all {
			if p.Kind != partners.Agent && p.ParentID == owner {
				out = append(out, forms.Option{Value: p.ID, Label: p.Name + " (" + p.Kind.Label() + ")"})
			}
		}
		return out
	}
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(
			forms.Section("Price list").Description("What partners pay per unit and period. Prices not listed cost the list price less the buyer's tier discount.").
				Columns(3).Schema(
				forms.TextInput("name").Label("Name").Required(),
				forms.Select("partner_id").Label("Only for a partner").OptionsUsing(buyers),
				forms.Select("tier_id").Label("Only for a tier").OptionsUsing(tierOptions(m, "")),
			),
			forms.Section("Costs").Schema(
				forms.Repeater("items_data").Label("Costs").Grid(2).AddActionLabel("Add a price").Schema(
					forms.Select("price_id").Label("Price").Required().OptionsUsing(priceOptions(b, false)),
					forms.TextInput("cost").Label("Partner cost").Required().HelperText("Per unit and period, e.g. 75.00"),
				),
			),
		)
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(infolists.Section("Price list").Columns(3).Schema(
			infolists.TextEntry("name").Label("Price list").Weight("bold"), infolists.TextEntry("owner").Label("Sold by"),
			infolists.TextEntry("for").Label("For"), infolists.TextEntry("items_text").Label("Costs"),
		))
	})
	save := func(ctx *filament.Context, id string, data map[string]any) error {
		owner, err := ownerOf(ctx)
		if err != nil {
			return err
		}
		l := &partners.PriceList{ID: id, OwnerID: owner, Name: str(data["name"]), PartnerID: str(data["partner_id"]),
			TierID: str(data["tier_id"]), Items: map[string]int64{}}
		for _, it := range items(data["items_data"]) {
			pr, err := b.Price(ctx.GoContext(), str(it["price_id"]))
			if err != nil {
				return pFieldErr("items_data", errors.New("choose a price"))
			}
			v, err := payment.ParseDecimal(str(it["cost"]), pr.Currency)
			if err != nil {
				return pFieldErr("items_data", errors.New("enter a cost, e.g. 75.00"))
			}
			l.Items[pr.ID] = v
		}
		if id != "" {
			prev, err := m.PriceList(ctx.GoContext(), id)
			if err != nil || prev.OwnerID != owner {
				return fmt.Errorf("record not found")
			}
		}
		if _, err := m.SavePriceList(ctx.GoContext(), l); err != nil {
			return pFieldErr("name", err)
		}
		return nil
	}
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error { return save(ctx, "", data) })
	res.OnUpdate(func(ctx *filament.Context, id string, data map[string]any) error { return save(ctx, id, data) })
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*PriceListRow, int, error) {
		owner, err := ownerOf(ctx)
		if err != nil {
			return nil, 0, nil
		}
		list, err := m.PriceLists(ctx.GoContext(), owner)
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*PriceListRow, len(list))
		for i, l := range list {
			rows[i] = priceListRow(ctx.GoContext(), m, l)
		}
		return pageOf(rows, page, perPage), len(rows), nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*PriceListRow, error) {
		owner, err := ownerOf(ctx)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		l, err := m.PriceList(ctx.GoContext(), id)
		if err != nil || l.OwnerID != owner {
			return nil, fmt.Errorf("record not found")
		}
		return priceListRow(ctx.GoContext(), m, l), nil
	})
	return res
}

// ---- statements -----------------------------------------------------------------------

// StatementRowView is a partner statement as the panels show it.
type StatementRowView struct {
	*partners.Statement
	Buyer      string `json:"buyer"`
	Seller     string `json:"seller"`
	TotalText  string `json:"total_text"`
	DueText    string `json:"due_text"`
	Issued     string `json:"issued"`
	State      string `json:"state"`
	PayLink    string `json:"pay_link"`
	LinesText  string `json:"lines_text"`
	InvoiceURL string `json:"invoice_url"`
}

func statementView(ctx context.Context, m *partners.Manager, st *partners.Statement, detail bool) *StatementRowView {
	r := &StatementRowView{Statement: st, Seller: "Platform", TotalText: payment.FormatMoney(st.Total, st.Currency),
		DueText: day(st.DueAt), Issued: day(st.IssuedAt), PayLink: m.StatementPayLink(st)}
	if p, err := m.Partner(ctx, st.BuyerID); err == nil {
		r.Buyer = p.Name
	}
	if p, err := m.Partner(ctx, st.SellerID); err == nil {
		r.Seller = p.Name
	}
	switch {
	case st.Status == partners.StatementPaid:
		r.State = "Paid"
	case st.Status == partners.StatementVoid:
		r.State = "Void"
	case m.Now().After(st.DueAt):
		r.State = "Overdue"
	default:
		r.State = "Open"
	}
	if st.SellerID == "" {
		r.InvoiceURL = m.Billing().InvoiceLink(st.InvoiceID)
	}
	if detail {
		charges, _, _ := m.Charges(ctx, partners.ChargeQuery{StatementID: st.ID})
		var lines []string
		for _, c := range charges {
			lines = append(lines, c.Description+": "+payment.FormatMoney(c.Amount, c.Currency))
		}
		r.LinesText = strings.Join(lines, "\n")
	}
	return r
}

var statementColors = map[string]string{"Open": "info", "Overdue": "danger", "Paid": "success", "Void": "gray"}

// statementsResource lists statements: every one (staff), a partner's own
// (as buyer), or the ones a distributor issued (as seller, with Record
// payment).
func statementsResource(m *partners.Manager, slug, label, group string, sort int,
	query func(ctx *filament.Context) (partners.StatementQuery, bool), canRecord bool) *filament.BaseResource[*StatementRowView] {
	res := readOnly(filament.NewResource[*StatementRowView](slug).
		ModelName("Statement").PluralModelName(label).
		NavigationGroup(group).NavigationIcon("heroicon-document-currency-dollar").NavigationSort(sort).
		RecordID(func(r *StatementRowView) string { return r.ID }))
	res.Table(func(t *tables.Table[*StatementRowView]) *tables.Table[*StatementRowView] {
		acts := []*tables.TableAction[*StatementRowView]{
			tables.ViewAction[*StatementRowView](),
			tables.Action[*StatementRowView]("pay").Label("Pay").Icon("heroicon-credit-card").
				Visible(func(r *StatementRowView) bool { return r.PayLink != "" }).URL(func(r *StatementRowView) string { return r.PayLink }),
		}
		if canRecord {
			acts = append(acts, tables.Action[*StatementRowView]("record").Label("Record payment").Icon("heroicon-banknotes").
				Visible(func(r *StatementRowView) bool { return r.Status == partners.StatementOpen }).
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(forms.TextInput("amount").Label("Amount").Required(), forms.TextInput("reference").Label("Reference"))
				}).
				Handle(func(ctx context.Context, r *StatementRowView, data map[string]any) error {
					fc := filament.FromContext(ctx)
					if fc == nil {
						return errNoPartner
					}
					if q, ok := query(fc); !ok || (q.SellerID != nil && *q.SellerID != r.SellerID) {
						return errNoPartner
					}
					amount, err := payment.ParseDecimal(str(data["amount"]), r.Currency)
					if err != nil {
						return pFieldErr("amount", errors.New("enter an amount"))
					}
					return pErr(m.RecordStatementPayment(ctx, r.ID, amount, str(data["reference"]), actor(ctx)))
				}).SuccessMessage("Payment recorded"))
		}
		return t.Columns(
			tables.TextColumn[*StatementRowView]("invoice_number").Label("Invoice").Weight("bold"),
			tables.TextColumn[*StatementRowView]("buyer").Label("Partner"),
			tables.TextColumn[*StatementRowView]("seller").Label("From"),
			tables.TextColumn[*StatementRowView]("month").Label("Month"),
			tables.TextColumn[*StatementRowView]("total_text").Label("Total"),
			tables.TextColumn[*StatementRowView]("due_text").Label("Due"),
			tables.BadgeColumn[*StatementRowView]("state").Label("State").Colors(statementColors),
		).Filters(tables.SelectFilter("status").Label("Status").Options(map[string]string{"open": "Open", "paid": "Paid"})).Actions(acts...)
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(
			infolists.Section("Statement").Columns(3).Schema(
				infolists.TextEntry("invoice_number").Label("Invoice").Weight("bold"), infolists.TextEntry("buyer").Label("Partner"),
				infolists.TextEntry("seller").Label("From"), infolists.TextEntry("month").Label("Month"),
				infolists.TextEntry("total_text").Label("Total"), infolists.TextEntry("due_text").Label("Due"),
				infolists.TextEntry("state").Label("State"), infolists.TextEntry("pay_link").Label("Pay link").Copyable(),
				infolists.TextEntry("invoice_url").Label("Invoice").Copyable(),
			),
			infolists.Section("Lines").Schema(infolists.TextEntry("lines_text").Label("")),
		)
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, filters map[string]string) ([]*StatementRowView, int, error) {
		q, ok := query(ctx)
		if !ok {
			return nil, 0, nil
		}
		q.Page, q.PerPage = page, perPage
		if s := filters["status"]; s != "" {
			q.Status = partners.StatementStatus(s)
		}
		list, n, err := m.Statements(ctx.GoContext(), q)
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*StatementRowView, len(list))
		for i, s := range list {
			rows[i] = statementView(ctx.GoContext(), m, s, false)
		}
		return rows, n, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*StatementRowView, error) {
		q, ok := query(ctx)
		st, err := m.StatementByID(ctx.GoContext(), id)
		if !ok || err != nil || (q.BuyerID != "" && st.BuyerID != q.BuyerID) || (q.SellerID != nil && st.SellerID != *q.SellerID) {
			return nil, fmt.Errorf("record not found")
		}
		return statementView(ctx.GoContext(), m, st, true), nil
	})
	return res
}

// ---- a partner-billed reseller's own prices and customer invoices ------------------------------

// MyPriceRow is a price with the reseller's cost and its own price.
type MyPriceRow struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	List      string `json:"list"`
	Cost      string `json:"cost"`
	MyPrice   string `json:"my_price"`
	Margin    string `json:"margin"`
	PriceEdit string `json:"price"`
}

func myPrices(m *partners.Manager, o AgentOptions, group string) *filament.BaseResource[*MyPriceRow] {
	b := m.Billing()
	rows := func(ctx *filament.Context) ([]*MyPriceRow, *partners.Partner, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, nil, nil
		}
		c := ctx.GoContext()
		plans, err := b.Plans(c)
		if err != nil {
			return nil, nil, err
		}
		var out []*MyPriceRow
		for _, pl := range plans {
			if pl.Archived {
				continue
			}
			prices, _ := b.Prices(c, pl.ID)
			for _, pr := range prices {
				if pr.Archived || pr.Collection == saas.CollectGateway {
					continue
				}
				_, cost, err := m.Cost(c, p, pr, m.Now())
				if err != nil {
					return nil, nil, err
				}
				mine, ok := p.Prices[pr.ID]
				if !ok {
					mine = pr.Amount
				}
				out = append(out, &MyPriceRow{ID: pr.ID, Name: pl.Name + " · " + pr.Label(), List: payment.FormatMoney(pr.Amount, pr.Currency),
					Cost: payment.FormatMoney(cost, pr.Currency), MyPrice: payment.FormatMoney(mine, pr.Currency),
					Margin: payment.FormatMoney(mine-cost, pr.Currency), PriceEdit: payment.Decimal(mine, pr.Currency)})
			}
		}
		return out, p, nil
	}
	res := filament.NewResource[*MyPriceRow]("my-prices").
		ModelName("Price").PluralModelName("My prices").
		NavigationGroup(group).NavigationIcon("heroicon-tag").NavigationSort(5).
		RecordID(func(r *MyPriceRow) string { return r.ID }).
		CanViewAny(func(ctx *filament.Context) bool { return partnerBills(ctx, o) }).
		CanCreate(func(*filament.Context) bool { return false }).
		CanDelete(func(*filament.Context, *MyPriceRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*MyPriceRow]) *tables.Table[*MyPriceRow] {
		return t.Columns(
			tables.TextColumn[*MyPriceRow]("name").Label("Plan and price").Weight("bold"),
			tables.TextColumn[*MyPriceRow]("list").Label("List price"),
			tables.TextColumn[*MyPriceRow]("cost").Label("Your cost"),
			tables.TextColumn[*MyPriceRow]("my_price").Label("Your price"),
			tables.TextColumn[*MyPriceRow]("margin").Label("Your margin"),
		).Actions(tables.EditAction[*MyPriceRow]())
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(forms.Section("Your price").Description("What your customers pay per unit and period. You are billed your cost.").Schema(
			forms.TextInput("price").Label("Price").Required(),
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
		v, err := payment.ParseDecimal(str(data["price"]), pr.Currency)
		if err != nil || v < 0 {
			return pFieldErr("price", errors.New("enter a price, e.g. 120.00"))
		}
		_, err = m.UpdatePartner(ctx.GoContext(), p.ID, actor(ctx.GoContext()), func(p *partners.Partner) error {
			if p.Prices == nil {
				p.Prices = map[string]int64{}
			}
			p.Prices[id] = v
			return nil
		})
		return pErr(err)
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*MyPriceRow, int, error) {
		list, _, err := rows(ctx)
		return pageOf(list, page, perPage), len(list), err
	})
	res.OnFind(func(ctx *filament.Context, id string) (*MyPriceRow, error) {
		list, _, err := rows(ctx)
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

func partnerBills(ctx *filament.Context, o AgentOptions) bool {
	p, err := o.PartnerOf(ctx)
	return err == nil && p.Mode() == partners.PartnerBills
}

// CustomerInvoiceRow is an invoice a reseller issued to its customer.
type CustomerInvoiceRow struct {
	ID       string `json:"id"`
	Number   string `json:"number"`
	Customer string `json:"customer"`
	Total    string `json:"total"`
	Due      string `json:"due"`
	Status   string `json:"status"`
	Issued   string `json:"issued"`
	PayLink  string `json:"pay_link"`
}

func myCustomerInvoices(m *partners.Manager, o AgentOptions, group string) *filament.BaseResource[*CustomerInvoiceRow] {
	row := func(p *partners.Partner, inv *invoice.Invoice) *CustomerInvoiceRow {
		r := &CustomerInvoiceRow{ID: inv.ID, Number: inv.Number, Customer: inv.Customer.Name, Total: payment.FormatMoney(inv.Total, inv.Currency),
			Due: payment.FormatMoney(inv.AmountDue, inv.Currency), Status: string(inv.Status), Issued: day(inv.IssuedAt)}
		if inv.Status == invoice.Open {
			r.PayLink = m.CustomerPayLink(p.ID, inv.ID)
		}
		return r
	}
	res := readOnly(filament.NewResource[*CustomerInvoiceRow]("customer-invoices").
		ModelName("Invoice").PluralModelName("Customer invoices").
		NavigationGroup(group).NavigationIcon("heroicon-document-text").NavigationSort(6).
		RecordID(func(r *CustomerInvoiceRow) string { return r.ID }).
		CanViewAny(func(ctx *filament.Context) bool { return partnerBills(ctx, o) }))
	res.Table(func(t *tables.Table[*CustomerInvoiceRow]) *tables.Table[*CustomerInvoiceRow] {
		return t.Columns(
			tables.TextColumn[*CustomerInvoiceRow]("number").Label("Invoice").Weight("bold"),
			tables.TextColumn[*CustomerInvoiceRow]("customer").Label("Customer"),
			tables.TextColumn[*CustomerInvoiceRow]("total").Label("Total"),
			tables.TextColumn[*CustomerInvoiceRow]("due").Label("Due"),
			tables.BadgeColumn[*CustomerInvoiceRow]("status").Label("Status").Colors(map[string]string{"open": "info", "paid": "success", "void": "gray"}),
			tables.TextColumn[*CustomerInvoiceRow]("issued").Label("Issued"),
		).Actions(tables.Action[*CustomerInvoiceRow]("pay").Label("Pay link").Icon("heroicon-link").
			Visible(func(r *CustomerInvoiceRow) bool { return r.PayLink != "" }).URL(func(r *CustomerInvoiceRow) string { return r.PayLink }))
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*CustomerInvoiceRow, int, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, 0, nil
		}
		list, n, err := m.CustomerInvoices(ctx.GoContext(), p.ID, page, perPage)
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*CustomerInvoiceRow, len(list))
		for i, inv := range list {
			rows[i] = row(p, inv)
		}
		return rows, n, nil
	})
	return res
}

// ---- the distributor's panel ---------------------------------------------------------------

// DistributorResources are a distributor's own screens.
type DistributorResources struct {
	Program           *filament.BaseResource[*PartnerRow]
	Agreements        *filament.BaseResource[*MyAgreementRow]
	Resellers         *filament.BaseResource[*PartnerRow]
	PriceLists        *filament.BaseResource[*PriceListRow]
	Statements        *filament.BaseResource[*StatementRowView]
	ResellerStatement *filament.BaseResource[*StatementRowView]
	Payment           *filament.BaseResource[*PaymentRow]
	Brand             *filament.BaseResource[*BrandRow]
	// ResellerBrands: its resellers' brands, set for them.
	ResellerBrands *filament.BaseResource[*BrandRow]
	// Earnings, Payouts and Account: what it earns on its resellers who set
	// their own prices (the platform bills those customers and pays it).
	Earnings *filament.BaseResource[*CommissionRow]
	Payouts  *filament.BaseResource[*PayoutRow]
	Account  *filament.BaseResource[*PayoutAccountRow]
	// Stats and Progress: the dashboard's balances, customers and tier,
	// and its progress to the next tier.
	Stats    *widgets.StatsOverviewWidget
	Progress *widgets.ProgressWidget
	// Themes are there with AgentOptions.Themes.
	Themes ThemeResources
}

// Distributor adds a distributor's screens to its org's panel: its program
// and agreements, its resellers (invite one) and their brands, the price lists it sells to
// them at, the statements the platform sends it, and the statements it
// issued its resellers (record their payments), and what it earns on
// resellers who set their own prices (earnings, payouts, payout account).
func Distributor(p *filament.Panel, m *partners.Manager, opts ...AgentOptions) DistributorResources {
	var o AgentOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	o = o.withDefaults(m)
	group := payment.Pick(o.NavigationGroup, "Partner program")
	me := func(ctx *filament.Context) (*partners.Partner, bool) {
		d, err := o.PartnerOf(ctx)
		return d, err == nil && d.Kind == partners.Distributor
	}
	c := commonScreens(m, o, group)
	r := DistributorResources{Program: c.program, Agreements: c.agreements, Resellers: myResellers(m, o, group),
		Earnings: c.commissions, Payouts: c.payouts, Account: myPayoutAccount(m, o, group), Stats: c.stats, Progress: c.progress,
		PriceLists: priceListsResource(m, group, func(ctx *filament.Context) (string, error) {
			if d, ok := me(ctx); ok {
				return d.ID, nil
			}
			return "", errNoPartner
		}),
		Statements: statementsResource(m, "partner-statements", "Statements", group, 7, func(ctx *filament.Context) (partners.StatementQuery, bool) {
			d, ok := me(ctx)
			if !ok {
				return partners.StatementQuery{}, false
			}
			return partners.StatementQuery{BuyerID: d.ID}, true
		}, false),
		ResellerStatement: statementsResource(m, "reseller-statements", "Reseller statements", group, 8,
			func(ctx *filament.Context) (partners.StatementQuery, bool) {
				d, ok := me(ctx)
				if !ok {
					return partners.StatementQuery{}, false
				}
				return partners.StatementQuery{SellerID: &d.ID}, true
			}, true),
	}
	r.Payment, r.Brand, r.ResellerBrands = myPayment(m, o, group), myBrand(m, o, group), resellerBrands(m, o, group)
	p.Resource(r.Brand).Resource(r.ResellerBrands).Resource(r.Program).Resource(r.Agreements).Resource(r.Resellers).Resource(r.PriceLists).Resource(r.Statements).
		Resource(r.ResellerStatement).Resource(r.Payment).Resource(r.Earnings).Resource(r.Payouts).Resource(r.Account)
	r.Themes = addThemes(p, m, o, partners.Distributor)
	gs, gp := gettingStarted(m, o)
	p.Widgets(gs, gp, r.Stats, r.Progress)
	partnerMenu(p, o, DistributorMenu()...)
	partnerWorkflow(p, o, DistributorMap())
	return r
}

func myResellers(m *partners.Manager, o AgentOptions, group string) *filament.BaseResource[*PartnerRow] {
	res := filament.NewResource[*PartnerRow]("my-resellers").
		ModelName("Reseller").PluralModelName("Resellers").
		NavigationGroup(group).NavigationIcon("heroicon-building-storefront").NavigationSort(3).
		RecordID(func(p *PartnerRow) string { return p.ID }).
		CanEdit(func(*filament.Context, *PartnerRow) bool { return false }).
		CanDelete(func(*filament.Context, *PartnerRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*PartnerRow]) *tables.Table[*PartnerRow] {
		return t.Columns(
			tables.TextColumn[*PartnerRow]("name").Label("Reseller").Weight("bold"),
			tables.TextColumn[*PartnerRow]("email").Label("Email"),
			tables.TextColumn[*PartnerRow]("tier_name").Label("Tier"),
			tables.BadgeColumn[*PartnerRow]("status").Label("Status").Colors(partnerStatusColors),
		).Actions(tables.ViewAction[*PartnerRow]())
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(forms.Section("Invite a reseller").Description("They apply through the link; we review the application.").Columns(2).Schema(
			forms.TextInput("email").Label("Email").Email().Required(),
			forms.TextInput("name").Label("Company"),
			forms.Select("billing_mode").Label("Their customers are billed").Options(map[string]string{
				string(partners.PartnerBills): "By the reseller, at its prices (it buys from you)",
				string(partners.PartnerPrice): "By us, at the reseller's prices (you earn your price list less your cost)",
			}).Default(string(partners.PartnerBills)),
		))
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(infolists.Section("Reseller").Columns(3).Schema(
			infolists.TextEntry("name").Label("Reseller").Weight("bold"), infolists.TextEntry("email").Label("Email"),
			infolists.TextEntry("country").Label("Country"), infolists.TextEntry("tier_name").Label("Tier"),
			infolists.TextEntry("status").Label("Status"), infolists.TextEntry("applied").Label("Applied"),
		))
	})
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error {
		d, err := o.PartnerOf(ctx)
		if err != nil {
			return errNoPartner
		}
		if _, _, err := m.InviteResellerAs(ctx.GoContext(), d.ID, str(data["email"]), str(data["name"]), billingMode(data["billing_mode"])); err != nil {
			return pFieldErr("email", err)
		}
		return nil
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*PartnerRow, int, error) {
		d, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, 0, nil
		}
		list, err := m.Resellers(ctx.GoContext(), d.ID)
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*PartnerRow, len(list))
		for i, p := range list {
			rows[i] = partnerRow(ctx.GoContext(), m, p, false)
		}
		return pageOf(rows, page, perPage), len(rows), nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*PartnerRow, error) {
		d, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		p, err := m.Partner(ctx.GoContext(), id)
		if err != nil || p.ParentID != d.ID {
			return nil, fmt.Errorf("record not found")
		}
		return partnerRow(ctx.GoContext(), m, p, false), nil
	})
	return res
}

// marshalWith flattens v to JSON and adds extra fields.
func marshalWith(v any, extra map[string]any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	for k, x := range extra {
		m[k] = x
	}
	return json.Marshal(m)
}

// billingMode is a form's billing mode, partner bills when unset.
func billingMode(v any) partners.BillingMode {
	if m := partners.BillingMode(str(v)); m != "" {
		return m
	}
	return partners.PartnerBills
}
