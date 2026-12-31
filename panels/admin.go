// Package panels puts gofilament-saas billing in GoFilament panels:
//
//   - Admin adds the super admin screens to a central panel: Plans (with
//     their feature values), Prices, Customers, Subscriptions, Invoices and
//     a dashboard of MRR, churn and subscriptions by status.
//   - Customer adds the billing screens to the tenants' own panel: their
//     subscription (change plan, cancel, resume, card), the plans they can
//     choose, and their invoices (view, pay).
//
// They are ordinary resources, so the web panel and the Flutter admin get
// them alike.
package panels

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/infolists"
	"github.com/golaravel/gofilament/pkg/tables"
	"github.com/golaravel/gofilament/pkg/widgets"
	"github.com/hmmdlthf/golaravel/pkg/features"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
	"github.com/hmmdlthf/golaravel/pkg/payment"
)

// Group is the navigation group of the admin screens.
var Group = "Billing"

const timeLayout = "2006-01-02"

// AdminResources are the super admin screens.
type AdminResources struct {
	Plans  *filament.BaseResource[*PlanRow]
	Addons *filament.BaseResource[*AddonRow]
	Prices *filament.BaseResource[*PriceRow]
	Offers *filament.BaseResource[*OfferRow]
	// Customers and Subscriptions are nil with AdminOptions.OnTenant.
	Customers     *filament.BaseResource[*CustomerRow]
	Subscriptions *filament.BaseResource[*SubscriptionRow]
	Invoices      *filament.BaseResource[*InvoiceRow]
	// Payments is "Payments to confirm"; nil without saas.Options.Proofs.
	Payments *filament.BaseResource[*ProofRow]
	// Business is who runs the platform: registered name, number, address.
	Business  *filament.BaseResource[*BusinessRow]
	Dashboard *widgets.StatsOverviewWidget
}

// AdminOptions configure Admin.
type AdminOptions struct {
	// OnTenant leaves out the Customers and Subscriptions screens
	// (AdminResources.Customers and Subscriptions are nil), for an app that
	// shows them on its own tenant screen with TenantTabs.
	OnTenant bool
	// Location is the time zone offers' opening and closing times are shown
	// in, and web forms are read in; default UTC.
	Location *time.Location
	// OfferLink is the link that signs someone up on an offer, for staff to
	// share; nil shows none.
	OfferLink func(o *saas.Offer) string
}

// Admin adds the billing screens to a central (super admin) panel.
func Admin(p *filament.Panel, b *saas.Billing, opts ...AdminOptions) AdminResources {
	var o AdminOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	r := AdminResources{Plans: PlansResource(b), Addons: AddonsResource(b), Prices: PricesResource(b), Offers: OffersResource(b, o),
		Invoices: InvoicesResource(b, nil), Business: BusinessResource(b), Dashboard: DashboardWidget(b)}
	p.Resource(r.Plans).Resource(r.Addons).Resource(r.Prices).Resource(r.Offers)
	if !o.OnTenant {
		r.Customers, r.Subscriptions = CustomersResource(b), SubscriptionsResource(b)
		p.Resource(r.Customers).Resource(r.Subscriptions)
	}
	p.Resource(r.Invoices)
	if b.Proofs() != nil {
		r.Payments = PaymentsResource(b)
		p.Resource(r.Payments)
	}
	p.Resource(r.Business)
	p.Widgets(r.Dashboard)
	return r
}

// truthy reads a toggle: true from JSON, "1", "true" or "on" from a web form.
func truthy(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	switch strings.ToLower(str(v)) {
	case "1", "true", "on", "yes":
		return true
	}
	return false
}

func str(v any) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func fieldErr(field string, err error) error {
	msg := err.Error()
	for _, p := range []string{"saas: invalid: ", "saas: offer: ", "saas: ", "payment: ", "invoice: "} {
		msg = strings.TrimPrefix(msg, p)
	}
	return &forms.ValidationError{Errors: map[string]string{field: msg}}
}

func plainErr(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	for _, p := range []string{"saas: not allowed in this status: ", "saas: invalid: ", "saas: offer: ", "saas: ", "payment: ", "invoice: "} {
		msg = strings.TrimPrefix(msg, p)
	}
	return errors.New(msg)
}

func actor(ctx context.Context) string {
	if fc := filament.FromContext(ctx); fc != nil && fc.User() != nil {
		if u, ok := fc.User().(interface{ GetEmail() string }); ok && u.GetEmail() != "" {
			return u.GetEmail()
		}
		return fc.User().GetAuthIdentifier()
	}
	return "staff"
}

func moneyList(by map[string]int64) string {
	curs := make([]string, 0, len(by))
	for c := range by {
		curs = append(curs, c)
	}
	sort.Strings(curs)
	var parts []string
	for _, c := range curs {
		parts = append(parts, payment.FormatMoney(by[c], c))
	}
	if len(parts) == 0 {
		return "–"
	}
	return strings.Join(parts, ", ")
}

// ---- plans ------------------------------------------------------------------------

// PlanRow is a plan as the panel shows it.
type PlanRow struct {
	*saas.Plan
	PriceList   string `json:"price_list"`
	FeatureList string `json:"feature_list"`
	Visibility  string `json:"visibility"`
}

// MarshalJSON adds the form's feature fields, so the edit form fills in.
func (p *PlanRow) MarshalJSON() ([]byte, error) {
	m := planData(p.Plan)
	m["price_list"], m["feature_list"], m["visibility"] = p.PriceList, p.FeatureList, p.Visibility
	return json.Marshal(m)
}

func planRow(ctx context.Context, b *saas.Billing, p *saas.Plan) *PlanRow {
	row := &PlanRow{Plan: p, Visibility: "Staff only"}
	if p.Public {
		row.Visibility = "Public"
	}
	if p.Archived {
		row.Visibility = "Archived"
	}
	if prices, err := b.Prices(ctx, p.ID); err == nil {
		var parts []string
		for _, pr := range prices {
			if !pr.Archived {
				parts = append(parts, pr.LabelWithSetup())
			}
		}
		row.PriceList = strings.Join(parts, ", ")
	}
	keys := make([]string, 0, len(p.Features))
	for k := range p.Features {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s: %v", k, p.Features[k]))
	}
	row.FeatureList = strings.Join(parts, "\n")
	return row
}

const featPrefix = "feature__"

// featureFields builds one field per registered feature; blank means the
// plan leaves it at the default.
func featureFields(fm *features.Manager) []forms.Component {
	if fm == nil {
		ta := forms.Textarea("features_json").Label("Features (JSON)")
		ta.HelperText(`Feature key → value, e.g. {"users.max": 20}.`)
		return []forms.Component{ta}
	}
	var out []forms.Component
	for _, d := range fm.Definitions() {
		name := featPrefix + d.Key
		label := payment.Pick(d.Label, d.Key)
		help := fmt.Sprintf("Default: %v. Leave blank to keep the default.", d.Default)
		switch d.Type {
		case features.TypeBool:
			s := forms.Select(name).Label(label).Options(map[string]string{"true": "On", "false": "Off"})
			s.HelperText(help)
			out = append(out, s)
		case features.TypeEnum:
			opts := map[string]string{}
			for _, o := range d.Options {
				opts[o] = o
			}
			s := forms.Select(name).Label(label).Options(opts)
			s.HelperText(help)
			out = append(out, s)
		case features.TypeInt:
			out = append(out, forms.TextInput(name).Label(label).Numeric().HelperText(help))
		case features.TypeJSON:
			ta := forms.Textarea(name).Label(label)
			ta.HelperText(help + " JSON.")
			out = append(out, ta)
		default:
			out = append(out, forms.TextInput(name).Label(label).HelperText(help))
		}
	}
	return out
}

// planFeatures reads the feature fields of a submitted form.
func planFeatures(fm *features.Manager, data map[string]any) (map[string]any, error) {
	out := map[string]any{}
	if fm == nil {
		raw := str(data["features_json"])
		if raw == "" {
			return out, nil
		}
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			return nil, fieldErr("features_json", errors.New("not valid JSON"))
		}
		return out, nil
	}
	for _, d := range fm.Definitions() {
		raw := str(data[featPrefix+d.Key])
		if raw == "" {
			continue
		}
		switch d.Type {
		case features.TypeBool:
			out[d.Key] = raw == "true"
		case features.TypeInt:
			n, err := strconv.Atoi(raw)
			if err != nil {
				return nil, fieldErr(featPrefix+d.Key, errors.New("enter a whole number"))
			}
			out[d.Key] = n
		case features.TypeJSON:
			var v any
			if err := json.Unmarshal([]byte(raw), &v); err != nil {
				return nil, fieldErr(featPrefix+d.Key, errors.New("not valid JSON"))
			}
			out[d.Key] = v
		default:
			out[d.Key] = raw
		}
	}
	return out, nil
}

// planData flattens a plan for its edit form.
func planData(p *saas.Plan) map[string]any {
	b, _ := json.Marshal(p)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	for k, v := range p.Features {
		switch x := v.(type) {
		case bool:
			m[featPrefix+k] = strconv.FormatBool(x)
		case map[string]any, []any:
			j, _ := json.Marshal(x)
			m[featPrefix+k] = string(j)
		default:
			m[featPrefix+k] = fmt.Sprint(x)
		}
	}
	if len(p.Features) > 0 {
		j, _ := json.Marshal(p.Features)
		m["features_json"] = string(j)
	}
	return m
}

// PlansResource is the "Plans" resource.
func PlansResource(b *saas.Billing) *filament.BaseResource[*PlanRow] {
	res := filament.NewResource[*PlanRow]("plans").
		ModelName("Plan").PluralModelName("Plans").
		NavigationGroup(Group).NavigationIcon("heroicon-rectangle-stack").NavigationSort(10).
		RecordID(func(p *PlanRow) string { return p.ID }).
		CanDelete(func(*filament.Context, *PlanRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })

	res.Table(func(t *tables.Table[*PlanRow]) *tables.Table[*PlanRow] {
		return t.Columns(
			tables.TextColumn[*PlanRow]("name").Label("Plan").Weight("bold").Searchable(),
			tables.TextColumn[*PlanRow]("key").Label("Key").Copyable(),
			tables.TextColumn[*PlanRow]("price_list").Label("Prices"),
			tables.BadgeColumn[*PlanRow]("visibility").Label("Shown").
				Colors(map[string]string{"Public": "success", "Staff only": "gray", "Archived": "danger"}),
			tables.TextColumn[*PlanRow]("trial_days").Label("Trial days").ToggledHiddenByDefault(true),
		).Actions(tables.ViewAction[*PlanRow](), tables.EditAction[*PlanRow]())
	})
	res.Form(func(f *forms.Form) *forms.Form {
		feats := featureFields(b.Features())
		return f.Schema(
			forms.Section("Plan").Columns(2).Schema(
				forms.TextInput("name").Label("Name").Required(),
				forms.TextInput("key").Label("Key").Required().HelperText("Lowercase, e.g. pro. Tenants on the plan get its feature values."),
				forms.Textarea("description").Label("Description"),
				forms.TextInput("trial_days").Label("Free trial (days)").Numeric(),
				forms.Toggle("public").Label("Customers can choose it"),
				forms.Toggle("archived").Label("Archived (no new subscribers)"),
				forms.TextInput("sort").Label("Order").Numeric(),
			),
			forms.Section("Features").Description("What tenants on this plan get. Blank fields keep the app's default; a tenant's own override still wins.").
				Columns(2).Schema(feats...),
		)
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(infolists.Section("Plan").Columns(3).Schema(
			infolists.TextEntry("name").Label("Plan").Weight("bold"),
			infolists.TextEntry("key").Label("Key").Copyable(),
			infolists.TextEntry("visibility").Label("Shown"),
			infolists.TextEntry("price_list").Label("Prices"),
			infolists.TextEntry("trial_days").Label("Trial days"),
			infolists.TextEntry("feature_list").Label("Features"),
		))
	})
	save := func(ctx *filament.Context, id string, data map[string]any) error {
		feats, err := planFeatures(b.Features(), data)
		if err != nil {
			return err
		}
		trial, _ := strconv.Atoi(str(data["trial_days"]))
		sortN, _ := strconv.Atoi(str(data["sort"]))
		_, err = b.SavePlan(ctx.GoContext(), &saas.Plan{ID: id, Key: str(data["key"]), Name: str(data["name"]),
			Description: str(data["description"]), Features: feats, Public: truthy(data["public"]),
			Archived: truthy(data["archived"]), TrialDays: trial, Sort: sortN})
		if err != nil {
			field := "key"
			if strings.Contains(err.Error(), "features") || strings.Contains(err.Error(), "must be") {
				field = "name"
				for k := range feats {
					if strings.Contains(err.Error(), k) {
						field = featPrefix + k
					}
				}
			}
			return fieldErr(field, err)
		}
		return nil
	}
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error { return save(ctx, "", data) })
	res.OnUpdate(func(ctx *filament.Context, id string, data map[string]any) error { return save(ctx, id, data) })
	res.OnList(func(ctx *filament.Context, search, _, _ string, page, perPage int, _ map[string]string) ([]*PlanRow, int, error) {
		plans, err := b.Plans(ctx.GoContext())
		if err != nil {
			return nil, 0, err
		}
		var rows []*PlanRow
		for _, p := range plans {
			if search == "" || strings.Contains(strings.ToLower(p.Name+" "+p.Key), strings.ToLower(search)) {
				rows = append(rows, planRow(ctx.GoContext(), b, p))
			}
		}
		return pageOf(rows, page, perPage), len(rows), nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*PlanRow, error) {
		p, err := b.Plan(ctx.GoContext(), id)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		return planRow(ctx.GoContext(), b, p), nil
	})
	return res
}

func pageOf[T any](rows []T, page, perPage int) []T {
	if perPage <= 0 {
		return rows
	}
	if page < 1 {
		page = 1
	}
	from := (page - 1) * perPage
	if from >= len(rows) {
		return nil
	}
	return rows[from:min(from+perPage, len(rows))]
}

// ---- prices --------------------------------------------------------------------------

// PriceRow is a price as the panel shows it.
type PriceRow struct {
	*saas.Price
	PlanName  string `json:"plan_name"`
	PriceText string `json:"price_text"`
	State     string `json:"state"`
}

func priceRow(ctx context.Context, b *saas.Billing, p *saas.Price) *PriceRow {
	row := &PriceRow{Price: p, PriceText: p.LabelWithSetup(), State: "Active"}
	if p.Archived {
		row.State = "Archived"
	}
	if pl, err := b.Plan(ctx, p.PlanID); err == nil {
		row.PlanName = pl.Name
	}
	return row
}

var collectionLabels = map[string]string{string(saas.CollectCard): "Saved card (we bill)",
	string(saas.CollectGateway): "Gateway subscription", string(saas.CollectInvoice): "Invoice (pay by any means)"}

const setupFeeHelp = "Charged once per customer on its first invoice, e.g. 250.00; an upgrade pays the difference. Blank: none. Not for gateway subscriptions."

// setupFee reads the setup_fee field (blank is none).
func setupFee(data map[string]any, currency string) (int64, error) {
	s := strings.TrimSpace(str(data["setup_fee"]))
	if s == "" {
		return 0, nil
	}
	v, err := payment.ParseDecimal(s, currency)
	if err != nil || v < 0 {
		return 0, fieldErr("setup_fee", errors.New("enter an amount, e.g. 250.00"))
	}
	return v, nil
}

// PricesResource is the "Prices" resource. Prices aren't edited (subscribers
// renew at them): archive one and add another.
func PricesResource(b *saas.Billing) *filament.BaseResource[*PriceRow] {
	res := filament.NewResource[*PriceRow]("prices").
		ModelName("Price").PluralModelName("Prices").
		NavigationGroup(Group).NavigationIcon("heroicon-currency-dollar").NavigationSort(11).
		RecordID(func(p *PriceRow) string { return p.ID }).
		CanEdit(func(*filament.Context, *PriceRow) bool { return false }).
		CanDelete(func(*filament.Context, *PriceRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*PriceRow]) *tables.Table[*PriceRow] {
		return t.Columns(
			tables.TextColumn[*PriceRow]("plan_name").Label("Plan").Weight("bold"),
			tables.TextColumn[*PriceRow]("price_text").Label("Price"),
			tables.TextColumn[*PriceRow]("collection").Label("Collected by"),
			tables.TextColumn[*PriceRow]("gateway_id").Label("Gateway"),
			tables.BadgeColumn[*PriceRow]("state").Label("State").Colors(map[string]string{"Active": "success", "Archived": "gray"}),
		).Actions(
			tables.ViewAction[*PriceRow](),
			tables.Action[*PriceRow]("archive").Label("Archive").Icon("heroicon-archive-box").Color("danger").
				Visible(func(p *PriceRow) bool { return !p.Archived }).
				RequiresConfirmation().ModalDescription("No new subscriptions at this price. Current subscribers keep it.").
				Handle(func(ctx context.Context, p *PriceRow, _ map[string]any) error {
					_, err := b.ArchivePrice(ctx, p.ID, true)
					return plainErr(err)
				}).SuccessMessage("Archived"),
			tables.Action[*PriceRow]("restore").Label("Restore").Icon("heroicon-arrow-uturn-left").
				Visible(func(p *PriceRow) bool { return p.Archived }).
				Handle(func(ctx context.Context, p *PriceRow, _ map[string]any) error {
					_, err := b.ArchivePrice(ctx, p.ID, false)
					return plainErr(err)
				}).SuccessMessage("Restored"),
			tables.Action[*PriceRow]("setup_fee").Label("Setup fee").Icon("heroicon-wrench-screwdriver").
				Visible(func(p *PriceRow) bool { return !p.Archived && p.Collection != saas.CollectGateway }).
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(forms.TextInput("setup_fee").Label("Setup fee").HelperText(setupFeeHelp))
				}).
				Handle(func(ctx context.Context, p *PriceRow, data map[string]any) error {
					fee, err := setupFee(data, p.Currency)
					if err != nil {
						return err
					}
					_, err = b.SetPriceSetupFee(ctx, p.ID, fee)
					return plainErr(err)
				}).SuccessMessage("Setup fee saved"),
		)
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(forms.Section("Price").Columns(2).Schema(
			forms.Select("plan_id").Label("Plan").Required().OptionsUsing(func(ctx context.Context) []forms.Option {
				plans, _ := b.Plans(ctx)
				var out []forms.Option
				for _, p := range plans {
					out = append(out, forms.Option{Value: p.ID, Label: p.Name})
				}
				return out
			}),
			forms.TextInput("currency").Label("Currency").Required().Default("USD"),
			forms.TextInput("amount").Label("Amount").Required().HelperText("Per period (and per seat), e.g. 29.00"),
			forms.TextInput("setup_fee").Label("Setup fee").HelperText(setupFeeHelp),
			forms.Select("interval").Label("Every").Required().Default("month").Options(map[string]string{"month": "Month", "year": "Year"}),
			forms.TextInput("interval_count").Label("Number of months or years").Numeric().Default("1"),
			forms.Toggle("per_seat").Label("Per seat"),
			forms.Select("collection").Label("Collected by").Required().Default("card").Options(collectionLabels),
			forms.Select("gateway_id").Label("Gateway").OptionsUsing(func(ctx context.Context) []forms.Option {
				gs, _ := b.Payments().GatewayConfigs(saas.PaymentContext(ctx))
				var out []forms.Option
				for _, g := range gs {
					if d, ok := b.Payments().Registry().Driver(g.Driver); ok && !d.Features.PayoutsOnly {
						out = append(out, forms.Option{Value: g.ID, Label: g.Name})
					}
				}
				return out
			}),
		))
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(infolists.Section("Price").Columns(3).Schema(
			infolists.TextEntry("plan_name").Label("Plan"),
			infolists.TextEntry("price_text").Label("Price").Weight("bold"),
			infolists.TextEntry("collection").Label("Collected by"),
			infolists.TextEntry("gateway_id").Label("Gateway"),
			infolists.TextEntry("state").Label("State"),
			infolists.TextEntry("id").Label("Price ID").Copyable(),
		))
	})
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error {
		cur := strings.ToUpper(str(data["currency"]))
		amount, err := payment.ParseDecimal(str(data["amount"]), cur)
		if err != nil {
			return fieldErr("amount", errors.New("enter an amount, e.g. 29.00"))
		}
		fee, err := setupFee(data, cur)
		if err != nil {
			return err
		}
		n, _ := strconv.Atoi(str(data["interval_count"]))
		_, err = b.CreatePrice(ctx.GoContext(), saas.Price{PlanID: str(data["plan_id"]), Currency: cur, Amount: amount, SetupFee: fee,
			Interval: saas.Interval(str(data["interval"])), IntervalCount: n, PerSeat: truthy(data["per_seat"]),
			Collection: saas.Collection(str(data["collection"])), GatewayID: str(data["gateway_id"])})
		if err != nil {
			return fieldErr("plan_id", err)
		}
		return nil
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*PriceRow, int, error) {
		prices, err := b.Prices(ctx.GoContext(), "")
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*PriceRow, len(prices))
		for i, p := range prices {
			rows[i] = priceRow(ctx.GoContext(), b, p)
		}
		return pageOf(rows, page, perPage), len(rows), nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*PriceRow, error) {
		p, err := b.Price(ctx.GoContext(), id)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		return priceRow(ctx.GoContext(), b, p), nil
	})
	return res
}

// priceOptions lists the prices a subscription can move to (public plans
// only for customers).
func priceOptions(b *saas.Billing, publicOnly bool) forms.OptionsFunc {
	return func(ctx context.Context) []forms.Option {
		plans, _ := b.Plans(ctx)
		var out []forms.Option
		for _, pl := range plans {
			if pl.Archived || (publicOnly && !pl.Public) {
				continue
			}
			prices, _ := b.Prices(ctx, pl.ID)
			for _, pr := range prices {
				if !pr.Archived {
					out = append(out, forms.Option{Value: pr.ID, Label: pl.Name + " · " + pr.LabelWithSetup()})
				}
			}
		}
		return out
	}
}

// ---- customers -----------------------------------------------------------------------

// CustomerRow is a customer as the panel shows it.
type CustomerRow struct {
	*saas.Customer
	PlanName   string `json:"plan_name"`
	SubStatus  string `json:"sub_status"`
	CardOnFile string `json:"card_on_file"`
	CreditText string `json:"credit_text"`
	CardLink   string `json:"card_link"`
}

func customerRow(ctx context.Context, b *saas.Billing, c *saas.Customer) *CustomerRow {
	row := &CustomerRow{Customer: c, SubStatus: "none", CardOnFile: "No", CreditText: moneyList(c.Credit), CardLink: b.CardLink(c.ID)}
	if s, err := b.LiveSubscription(ctx, c.TenantID); err == nil {
		row.SubStatus = string(s.Status)
		if p, err := b.Plan(ctx, s.PlanID); err == nil {
			row.PlanName = p.Name
		}
	}
	if c.PaymentMethodID != "" {
		row.CardOnFile = "Yes"
		if pm, err := b.Payments().PaymentMethod(saas.PaymentContext(ctx), c.PaymentMethodID); err == nil {
			row.CardOnFile = pm.Display()
		}
	}
	return row
}

var statusColors = map[string]string{"incomplete": "warning", "trialing": "info", "active": "success", "past_due": "danger",
	"canceled": "gray", "ended": "gray", "none": "gray"}

var statusLabels = map[string]string{"incomplete": "Incomplete", "trialing": "Trial", "active": "Active", "past_due": "Past due",
	"canceled": "Canceled", "ended": "Ended", "none": "No plan"}

// customerFields are a customer's billing details, as invoices show them.
func customerFields() []forms.Component {
	return []forms.Component{
		forms.TextInput("name").Label("Name").Required(),
		forms.TextInput("email").Label("Billing email").Email(),
		forms.TextInput("country").Label("Country"),
		forms.TextInput("tax_id").Label("Tax ID"),
		forms.TextInput("currency").Label("Currency"),
		forms.Textarea("address").Label("Address"),
	}
}

func updateCustomer(ctx *filament.Context, b *saas.Billing, id string, data map[string]any) error {
	_, err := b.UpdateCustomer(ctx.GoContext(), id, func(c *saas.Customer) error {
		c.Name, c.Email, c.Country, c.TaxID, c.Address = str(data["name"]), str(data["email"]), str(data["country"]),
			str(data["tax_id"]), str(data["address"])
		c.Currency = strings.ToUpper(str(data["currency"]))
		return nil
	})
	if err != nil {
		return fieldErr("name", err)
	}
	return nil
}

// CustomersResource is the "Customers" resource.
func CustomersResource(b *saas.Billing) *filament.BaseResource[*CustomerRow] {
	res := filament.NewResource[*CustomerRow]("customers").
		ModelName("Customer").PluralModelName("Customers").
		NavigationGroup(Group).NavigationIcon("heroicon-building-office").NavigationSort(12).
		RecordID(func(c *CustomerRow) string { return c.ID }).
		CanDelete(func(*filament.Context, *CustomerRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*CustomerRow]) *tables.Table[*CustomerRow] {
		return t.Columns(
			tables.TextColumn[*CustomerRow]("name").Label("Customer").Weight("bold").Searchable(),
			tables.TextColumn[*CustomerRow]("tenant_id").Label("Tenant").Searchable().Copyable(),
			tables.TextColumn[*CustomerRow]("plan_name").Label("Plan"),
			tables.BadgeColumn[*CustomerRow]("sub_status").Label("Status").Colors(statusColors).Labels(statusLabels),
			tables.TextColumn[*CustomerRow]("email").Label("Email").ToggledHiddenByDefault(true),
			tables.TextColumn[*CustomerRow]("card_on_file").Label("Card").ToggledHiddenByDefault(true),
		).Actions(
			tables.ViewAction[*CustomerRow](), tables.EditAction[*CustomerRow](),
			cardLinkAction(),
		)
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(forms.Section("Customer").Columns(2).Schema(append([]forms.Component{
			forms.TextInput("tenant_id").Label("Tenant").Required().HelperText("The tenant key this customer pays for. Can't be changed later."),
		}, customerFields()...)...))
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(infolists.Section("Customer").Columns(3).Schema(
			infolists.TextEntry("name").Label("Customer").Weight("bold"),
			infolists.TextEntry("tenant_id").Label("Tenant").Copyable(),
			infolists.TextEntry("email").Label("Email").Copyable(),
			infolists.TextEntry("plan_name").Label("Plan"),
			infolists.BadgeEntry("sub_status").Colors(statusColors),
			infolists.TextEntry("card_on_file").Label("Card"),
			infolists.TextEntry("credit_text").Label("Credit"),
			infolists.TextEntry("tax_id").Label("Tax ID"),
			infolists.TextEntry("card_link").Label("Card link (send it to the customer)").Copyable(),
		))
	})
	subs := filament.NewRelationManager[*SubscriptionRow]("subscriptions", "Subscriptions").
		Icon("heroicon-arrow-path").RecordID(func(s *SubscriptionRow) string { return s.ID }).
		Table(subscriptionColumns).
		OnList(func(ctx *filament.Context, parentID, _, _, _ string, page, perPage int) ([]*SubscriptionRow, int, error) {
			list, n, err := b.Subscriptions(ctx.GoContext(), saas.SubscriptionQuery{CustomerID: parentID, Page: page, PerPage: perPage})
			if err != nil {
				return nil, 0, err
			}
			return subscriptionRows(ctx.GoContext(), b, list), n, nil
		})
	invs := filament.NewRelationManager[*InvoiceRow]("invoices", "Invoices").
		Icon("heroicon-document-text").RecordID(func(i *InvoiceRow) string { return i.ID }).
		Table(invoiceColumns).
		OnList(func(ctx *filament.Context, parentID, _, _, _ string, page, perPage int) ([]*InvoiceRow, int, error) {
			c, err := b.Customer(ctx.GoContext(), parentID)
			if err != nil {
				return nil, 0, err
			}
			return listInvoices(ctx.GoContext(), b, c.TenantID, "", page, perPage)
		})
	res.Relations(subs, invs)
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error {
		tenant := str(data["tenant_id"])
		if _, err := b.CustomerByTenant(ctx.GoContext(), tenant); err == nil {
			return fieldErr("tenant_id", errors.New("this tenant already has a customer"))
		}
		_, err := b.EnsureCustomer(ctx.GoContext(), saas.Customer{TenantID: tenant, Name: str(data["name"]), Email: str(data["email"]),
			Country: str(data["country"]), TaxID: str(data["tax_id"]), Currency: str(data["currency"]), Address: str(data["address"])})
		if err != nil {
			return fieldErr("tenant_id", err)
		}
		return nil
	})
	res.OnUpdate(func(ctx *filament.Context, id string, data map[string]any) error {
		return updateCustomer(ctx, b, id, data)
	})
	res.OnList(func(ctx *filament.Context, search, _, _ string, page, perPage int, _ map[string]string) ([]*CustomerRow, int, error) {
		list, n, err := b.Customers(ctx.GoContext(), saas.CustomerQuery{Search: search, Page: page, PerPage: perPage})
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*CustomerRow, len(list))
		for i, c := range list {
			rows[i] = customerRow(ctx.GoContext(), b, c)
		}
		return rows, n, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*CustomerRow, error) {
		c, err := b.Customer(ctx.GoContext(), id)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		return customerRow(ctx.GoContext(), b, c), nil
	})
	return res
}

// ---- subscriptions ------------------------------------------------------------------

// SubscriptionRow is a subscription as the panel shows it.
type SubscriptionRow struct {
	*saas.Subscription
	CustomerName string `json:"customer_name"`
	PlanName     string `json:"plan_name"`
	AddonsText   string `json:"addons_text"`
	PriceText    string `json:"price_text"`
	HasOffer     bool   `json:"has_offer"`
	PeriodText   string `json:"period_text"`
	Renews       string `json:"renews"`
	PendingText  string `json:"pending_text"`
	CheckoutLink string `json:"checkout_link"`
	PayLink      string `json:"pay_link"`
	// customer screens only
	CardLink string `json:"card_link,omitempty"`
	CardText string `json:"card_text,omitempty"`
}

func subscriptionRows(ctx context.Context, b *saas.Billing, list []*saas.Subscription) []*SubscriptionRow {
	rows := make([]*SubscriptionRow, len(list))
	for i, s := range list {
		rows[i] = subscriptionRow(ctx, b, s)
	}
	return rows
}

func subscriptionRow(ctx context.Context, b *saas.Billing, s *saas.Subscription) *SubscriptionRow {
	row := &SubscriptionRow{Subscription: s}
	if c, err := b.Customer(ctx, s.CustomerID); err == nil {
		row.CustomerName = payment.Pick(c.Name, c.TenantID)
	}
	if p, err := b.Plan(ctx, s.PlanID); err == nil {
		row.PlanName = p.Name
	}
	if len(s.Addons) > 0 {
		names := make([]string, 0, len(s.Addons))
		for _, k := range s.Addons {
			if a, err := b.AddonByKey(ctx, k); err == nil {
				names = append(names, a.Name)
			} else {
				names = append(names, k)
			}
		}
		row.AddonsText = strings.Join(names, ", ")
	}
	if pr, err := b.Price(ctx, s.PriceID); err == nil {
		row.PriceText, row.HasOffer = priceText(ctx, b, s, pr)
		if pr.PerSeat {
			row.PriceText += fmt.Sprintf(" × %d", s.Quantity)
		}
	}
	if !s.CurrentPeriodEnd.IsZero() {
		row.PeriodText = s.CurrentPeriodStart.Format(timeLayout) + " – " + s.CurrentPeriodEnd.Format(timeLayout)
		row.Renews = nextText(s)
	}
	if s.PendingPriceID != "" {
		if pr, err := b.Price(ctx, s.PendingPriceID); err == nil {
			name := ""
			if p, err := b.Plan(ctx, pr.PlanID); err == nil {
				name = p.Name + " · "
			}
			row.PendingText = "Changes to " + name + b.PriceFor(ctx, s, pr, s.CurrentPeriodEnd).Label()
			if s.PendingPaymentSubID != "" {
				row.PendingText += " once the new checkout is finished"
			} else {
				row.PendingText += " at the next renewal"
			}
		}
	}
	if s.CheckoutURL != "" {
		row.CheckoutLink = b.CheckoutLink(s.ID)
	}
	if (s.Status == saas.PastDue || s.Status == saas.Incomplete) && s.LatestInvoiceID != "" && s.Collection != saas.CollectGateway {
		row.PayLink = b.PayLink(s.LatestInvoiceID)
	}
	return row
}

func subscriptionColumns(t *tables.Table[*SubscriptionRow]) *tables.Table[*SubscriptionRow] {
	return t.Columns(
		tables.TextColumn[*SubscriptionRow]("customer_name").Label("Customer").Weight("bold"),
		tables.TextColumn[*SubscriptionRow]("plan_name").Label("Plan"),
		tables.TextColumn[*SubscriptionRow]("addons_text").Label("Add-ons"),
		tables.TextColumn[*SubscriptionRow]("price_text").Label("Price"),
		tables.BadgeColumn[*SubscriptionRow]("status").Label("Status").Colors(statusColors).Labels(statusLabels),
		tables.TextColumn[*SubscriptionRow]("renews").Label("Next"),
	)
}

// subscribeFields are the fields of a new subscription, besides whose it is.
func subscribeFields(b *saas.Billing) []forms.Component {
	return []forms.Component{
		forms.Select("price_id").Label("Plan and price").Required().OptionsUsing(priceOptions(b, false)),
		forms.Select("addons").Label("Add-ons").Multiple().OptionsUsing(addonOptions(b, false)),
		forms.TextInput("quantity").Label("Seats").Numeric().Default("1"),
		forms.TextInput("trial_days").Label("Trial days").Numeric().HelperText("Blank uses the plan's trial."),
	}
}

// subscribe starts a subscription from subscribeFields; a refusal is shown
// on errField.
func subscribe(ctx *filament.Context, b *saas.Billing, customerID, errField string, data map[string]any) error {
	q, _ := strconv.Atoi(str(data["quantity"]))
	req := saas.SubscribeRequest{PriceID: str(data["price_id"]), Addons: parseAddonKeys(data["addons"]), Quantity: q, Meta: map[string]string{"created_by": actor(ctx.GoContext())}}
	if t := str(data["trial_days"]); t != "" {
		n, err := strconv.Atoi(t)
		if err != nil || n < 0 {
			return fieldErr("trial_days", errors.New("enter a number of days"))
		}
		req.TrialDays = &n
	}
	if _, err := b.Subscribe(ctx.GoContext(), customerID, req); err != nil {
		return fieldErr(errField, err)
	}
	return nil
}

// SubscriptionsResource is the "Subscriptions" resource.
func SubscriptionsResource(b *saas.Billing) *filament.BaseResource[*SubscriptionRow] {
	res := filament.NewResource[*SubscriptionRow]("subscriptions").
		ModelName("Subscription").PluralModelName("Subscriptions").
		NavigationGroup(Group).NavigationIcon("heroicon-arrow-path-rounded-square").NavigationSort(13).
		RecordID(func(s *SubscriptionRow) string { return s.ID }).
		CanEdit(func(*filament.Context, *SubscriptionRow) bool { return false }).
		CanDelete(func(*filament.Context, *SubscriptionRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*SubscriptionRow]) *tables.Table[*SubscriptionRow] {
		return subscriptionColumns(t).Filters(
			tables.SelectFilter("status").Label("Status").Options(statusLabels),
		).Actions(append([]*tables.TableAction[*SubscriptionRow]{tables.ViewAction[*SubscriptionRow]()},
			subscriptionActions(b, false)...)...)
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(forms.Section("Subscribe a customer").Columns(2).Schema(append([]forms.Component{
			forms.Select("customer_id").Label("Customer").Required().OptionsUsing(func(ctx context.Context) []forms.Option {
				list, _, _ := b.Customers(ctx, saas.CustomerQuery{PerPage: 1000})
				var out []forms.Option
				for _, c := range list {
					out = append(out, forms.Option{Value: c.ID, Label: payment.Pick(c.Name, c.TenantID), Description: c.TenantID})
				}
				return out
			}),
		}, subscribeFields(b)...)...))
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(infolists.Section("Subscription").Columns(3).Schema(
			infolists.TextEntry("customer_name").Label("Customer").Weight("bold"),
			infolists.TextEntry("plan_name").Label("Plan"),
			infolists.BadgeEntry("status").Colors(statusColors),
			infolists.TextEntry("price_text").Label("Price"),
			infolists.TextEntry("collection").Label("Collected by"),
			infolists.TextEntry("period_text").Label("Current period"),
			infolists.TextEntry("renews").Label("Next"),
			infolists.TextEntry("pending_text").Label("Scheduled change"),
			infolists.TextEntry("last_failure").Label("Last payment problem"),
			infolists.TextEntry("failed_attempts").Label("Failed attempts"),
			infolists.TextEntry("cancel_reason").Label("Cancel reason"),
			infolists.TextEntry("pay_link").Label("Pay link").Copyable(),
		))
	})
	invs := filament.NewRelationManager[*InvoiceRow]("invoices", "Invoices").
		Icon("heroicon-document-text").RecordID(func(i *InvoiceRow) string { return i.ID }).
		Table(invoiceColumns).
		OnList(func(ctx *filament.Context, parentID, _, _, _ string, page, perPage int) ([]*InvoiceRow, int, error) {
			s, err := b.Subscription(ctx.GoContext(), parentID)
			if err != nil {
				return nil, 0, err
			}
			return listInvoices(ctx.GoContext(), b, s.TenantID, s.ID, page, perPage)
		})
	res.Relations(invs)
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error {
		return subscribe(ctx, b, str(data["customer_id"]), "customer_id", data)
	})
	res.OnList(func(ctx *filament.Context, search, _, _ string, page, perPage int, filters map[string]string) ([]*SubscriptionRow, int, error) {
		list, n, err := b.Subscriptions(ctx.GoContext(), saas.SubscriptionQuery{Search: search, Status: saas.Status(filters["status"]),
			Page: page, PerPage: perPage})
		if err != nil {
			return nil, 0, err
		}
		return subscriptionRows(ctx.GoContext(), b, list), n, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*SubscriptionRow, error) {
		s, err := b.Subscription(ctx.GoContext(), id)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		return subscriptionRow(ctx.GoContext(), b, s), nil
	})
	res.NavigationBadge(func(ctx *filament.Context) string {
		_, n, err := b.Subscriptions(ctx.GoContext(), saas.SubscriptionQuery{Status: saas.PastDue, PerPage: 1})
		if err != nil || n == 0 {
			return ""
		}
		return fmt.Sprint(n) // past due
	})
	return res
}

// subscriptionActions are the row actions on a subscription; customer
// limits them to what a tenant may do itself.
func subscriptionActions(b *saas.Billing, customer bool) []*tables.TableAction[*SubscriptionRow] {
	whenOpts := map[string]string{"now": "Now (prorated)", "period_end": "At the next renewal"}
	acts := []*tables.TableAction[*SubscriptionRow]{
		tables.Action[*SubscriptionRow]("change_plan").Label("Change plan").Icon("heroicon-arrows-right-left").Color("primary").
			Visible(func(s *SubscriptionRow) bool { return s.Status.Live() && s.PendingPaymentSubID == "" }).
			ModalHeading("Change plan").
			ModalDescription("Upgrades start now and the rest of the period is charged; downgrades start at the next renewal.").
			Form(func(f *forms.Form) *forms.Form {
				when := forms.Select("when").Label("When").Options(whenOpts)
				when.HelperText("Blank: upgrades now, downgrades at the renewal.")
				return f.Schema(
					forms.Select("price_id").Label("New plan").Required().OptionsUsing(priceOptions(b, customer)),
					forms.TextInput("quantity").Label("Seats").Numeric().HelperText("Blank keeps the number of seats."),
					when,
				)
			}).
			Handle(func(ctx context.Context, s *SubscriptionRow, data map[string]any) error {
				q, _ := strconv.Atoi(str(data["quantity"]))
				req := saas.ChangeRequest{PriceID: str(data["price_id"]), Quantity: q}
				switch str(data["when"]) {
				case "now":
					f := false
					req.AtPeriodEnd = &f
				case "period_end":
					t := true
					req.AtPeriodEnd = &t
				}
				_, err := b.ChangePlan(ctx, s.ID, req)
				return plainErr(err)
			}).SuccessMessage("Plan changed"),
		tables.Action[*SubscriptionRow]("manage_addons").Label("Add-ons").Icon("heroicon-squares-plus").Color("info").
			Visible(func(s *SubscriptionRow) bool { return s.Status.Live() }).
			ModalHeading("Manage add-ons").
			ModalDescription("Select feature add-ons for this subscription without changing its base plan. Add-ons included in the base plan are free.").
			Form(func(f *forms.Form) *forms.Form {
				return f.Schema(
					forms.Select("addons").Label("Add-ons").Multiple().OptionsUsing(addonOptions(b, customer)),
				)
			}).
			Handle(func(ctx context.Context, s *SubscriptionRow, data map[string]any) error {
				keys := parseAddonKeys(data["addons"])
				if customer {
					var err error
					if keys, err = customerAddonKeys(ctx, b, s.Subscription, keys); err != nil {
						return plainErr(err)
					}
				}
				_, err := b.SetSubscriptionAddons(ctx, s.ID, keys)
				return plainErr(err)
			}).SuccessMessage("Add-ons updated"),
		tables.Action[*SubscriptionRow]("cancel").Label("Cancel").Icon("heroicon-x-circle").Color("danger").
			Visible(func(s *SubscriptionRow) bool {
				return (s.Status.Live() && !s.CancelAtPeriodEnd) || s.Status == saas.Incomplete
			}).
			ModalHeading("Cancel the subscription").
			Form(func(f *forms.Form) *forms.Form {
				opts := map[string]string{"period_end": "At the end of the period"}
				if !customer {
					opts["now"] = "Now (no refund)"
				}
				return f.Schema(
					forms.Select("when").Label("When").Required().Default("period_end").Options(opts),
					forms.Textarea("reason").Label("Why are you canceling?"),
				)
			}).
			Handle(func(ctx context.Context, s *SubscriptionRow, data map[string]any) error {
				reason := str(data["reason"])
				if !customer {
					reason = strings.TrimSpace(reason + " (by " + actor(ctx) + ")")
				}
				_, err := b.Cancel(ctx, s.ID, str(data["when"]) != "now" || customer, reason)
				return plainErr(err)
			}).SuccessMessage("Canceled"),
		tables.Action[*SubscriptionRow]("resume").Label("Keep my plan").Icon("heroicon-arrow-uturn-left").Color("success").
			Visible(func(s *SubscriptionRow) bool { return s.Status.Live() && s.CancelAtPeriodEnd }).
			RequiresConfirmation().ModalDescription("Undo the cancellation: the subscription renews as usual.").
			Handle(func(ctx context.Context, s *SubscriptionRow, _ map[string]any) error {
				_, err := b.Resume(ctx, s.ID)
				return plainErr(err)
			}).SuccessMessage("The subscription continues"),
		tables.Action[*SubscriptionRow]("pay").Label("Pay now").Icon("heroicon-banknotes").Color("primary").
			Visible(func(s *SubscriptionRow) bool { return s.PayLink != "" }).
			URL(func(s *SubscriptionRow) string { return s.PayLink }),
		tables.Action[*SubscriptionRow]("checkout").Label("Finish checkout").Icon("heroicon-arrow-top-right-on-square").Color("primary").
			Visible(func(s *SubscriptionRow) bool { return s.CheckoutLink != "" }).
			URL(func(s *SubscriptionRow) string { return s.CheckoutLink }),
	}
	if !customer {
		acts = append(acts, tables.Action[*SubscriptionRow]("retry").Label("Retry payment").Icon("heroicon-arrow-path").
			Visible(func(s *SubscriptionRow) bool {
				return s.Collection == saas.CollectCard && (s.Status == saas.PastDue || s.Status == saas.Incomplete)
			}).
			RequiresConfirmation().ModalDescription("Charge the customer's card for the open invoice now.").
			Handle(func(ctx context.Context, s *SubscriptionRow, _ map[string]any) error {
				_, err := b.RetryNow(ctx, s.ID)
				return plainErr(err)
			}).SuccessMessage("Charged again"))
		acts = append(acts, offerSubscriptionActions(b)...)
	}
	return acts
}

// ---- invoices --------------------------------------------------------------------------

// InvoiceRow is a customer invoice as the panel shows it.
type InvoiceRow struct {
	*invoice.Invoice
	CustomerName string `json:"customer_name"`
	TotalText    string `json:"total_text"`
	DueText      string `json:"due_text"`
	Issued       string `json:"issued"`
	Due          string `json:"due"`
	ViewLink     string `json:"view_link"`
	PayLink      string `json:"pay_link"`
	// Waiting counts the payments the customer reported that staff have not
	// decided yet; WaitingText is their sum.
	Waiting     int    `json:"waiting"`
	WaitingText string `json:"waiting_text"`
}

var invoiceStatusColors = map[string]string{"draft": "gray", "open": "warning", "paid": "success", "void": "gray", "uncollectible": "danger"}

var invoiceStatusLabels = map[string]string{"draft": "Draft", "open": "Open", "paid": "Paid", "void": "Void", "uncollectible": "Uncollectible"}

// withoutCosts is a copy of inv without what the platform keeps of its lines
// at a partner's prices: a row reaches the customer's browser whole.
func withoutCosts(inv *invoice.Invoice) *invoice.Invoice {
	c := *inv
	c.Lines = slices.Clone(inv.Lines)
	for i := range c.Lines {
		m := maps.Clone(c.Lines[i].Meta)
		delete(m, saas.LineCost)
		delete(m, saas.LineUpstream)
		c.Lines[i].Meta = m
	}
	return &c
}

func invoiceRow(b *saas.Billing, inv *invoice.Invoice) *InvoiceRow {
	inv = withoutCosts(inv)
	row := &InvoiceRow{Invoice: inv, CustomerName: inv.Customer.Name, TotalText: payment.FormatMoney(inv.Total, inv.Currency),
		DueText: payment.FormatMoney(inv.AmountDue, inv.Currency), ViewLink: b.InvoiceLink(inv.ID)}
	if !inv.IssuedAt.IsZero() {
		row.Issued = inv.IssuedAt.Format(timeLayout)
	}
	if !inv.DueAt.IsZero() && inv.Status == invoice.Open {
		row.Due = inv.DueAt.Format(timeLayout)
	}
	if inv.Status == invoice.Open || inv.Status == invoice.Uncollectible {
		row.PayLink = b.PayLink(inv.ID)
	}
	return row
}

func invoiceColumns(t *tables.Table[*InvoiceRow]) *tables.Table[*InvoiceRow] {
	return t.Columns(
		tables.TextColumn[*InvoiceRow]("number").Label("Invoice").Weight("bold").Searchable(),
		tables.TextColumn[*InvoiceRow]("customer_name").Label("Customer"),
		tables.TextColumn[*InvoiceRow]("total_text").Label("Total"),
		tables.BadgeColumn[*InvoiceRow]("status").Label("Status").Colors(invoiceStatusColors).Labels(invoiceStatusLabels),
		tables.TextColumn[*InvoiceRow]("issued").Label("Issued"),
		tables.TextColumn[*InvoiceRow]("due").Label("Due"),
	)
}

// listInvoices lists a tenant's subscription invoices (every customer's
// with tenant ""), newest first.
func listInvoices(ctx context.Context, b *saas.Billing, tenant, subID string, page, perPage int) ([]*InvoiceRow, int, error) {
	q := invoice.Query{CustomerID: tenant, Kind: invoice.KindInvoice, Limit: perPage}
	if perPage > 0 && page > 1 {
		q.Offset = (page - 1) * perPage
	}
	list, n, err := b.Invoices().Invoices(saas.InvoiceContext(ctx), q)
	if err != nil {
		return nil, 0, err
	}
	var rows []*InvoiceRow
	for _, inv := range list {
		if inv.Status == invoice.Draft || inv.Meta["saas_subscription"] == "" || (subID != "" && inv.Meta["saas_subscription"] != subID) {
			continue
		}
		rows = append(rows, invoiceRow(b, inv))
	}
	return rows, n, nil
}

// waitingColumns are the invoice columns, with what waits to be confirmed when
// customers report payments.
func waitingColumns(b *saas.Billing, t *tables.Table[*InvoiceRow]) *tables.Table[*InvoiceRow] {
	invoiceColumns(t)
	if b.Proofs() != nil {
		t.Columns(append(t.GetColumns(), tables.TextColumn[*InvoiceRow]("waiting_text").Label("Waiting to be confirmed"))...)
	}
	return t
}

// invoiceActions are the row actions on an invoice; staff adds what a
// customer can't do itself.
func invoiceActions(b *saas.Billing, staff bool) []*tables.TableAction[*InvoiceRow] {
	acts := []*tables.TableAction[*InvoiceRow]{
		tables.Action[*InvoiceRow]("open").Label("Open invoice").Icon("heroicon-document-arrow-down").
			Visible(func(i *InvoiceRow) bool { return i.ViewLink != "" }).
			URL(func(i *InvoiceRow) string { return i.ViewLink }),
		tables.Action[*InvoiceRow]("pay").Label("Pay").Icon("heroicon-banknotes").Color("primary").
			Visible(func(i *InvoiceRow) bool { return i.PayLink != "" }).
			URL(func(i *InvoiceRow) string { return i.PayLink }),
	}
	if staff {
		acts = append(acts,
			tables.Action[*InvoiceRow]("mark_paid").Label("Record payment").Icon("heroicon-check-circle").Color("success").
				Visible(func(i *InvoiceRow) bool {
					// a reported payment is confirmed, not typed in again
					return (i.Status == invoice.Open || i.Status == invoice.Uncollectible) && i.Waiting == 0
				}).
				ModalHeading("Record a payment received outside the gateway").
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(
						forms.TextInput("reference").Label("Reference (bank transfer, cheque)").Required(),
						forms.TextInput("amount").Label("Amount").HelperText("Blank: the whole amount due."),
					)
				}).
				Handle(func(ctx context.Context, i *InvoiceRow, data map[string]any) error {
					amount := i.AmountDue
					if a := str(data["amount"]); a != "" {
						v, err := payment.ParseDecimal(a, i.Currency)
						if err != nil {
							return errors.New("enter an amount, e.g. 29.00")
						}
						amount = v
					}
					_, err := b.Invoices().RecordPayment(saas.InvoiceContext(ctx), i.ID, invoice.PaymentRecord{
						Ref: str(data["reference"]), Amount: amount, Method: "manual", Note: "Recorded by " + actor(ctx)})
					return plainErr(err)
				}).SuccessMessage("Payment recorded"),
			tables.Action[*InvoiceRow]("void").Label("Void").Icon("heroicon-no-symbol").Color("danger").
				Visible(func(i *InvoiceRow) bool { return i.Status == invoice.Open && i.AmountPaid == 0 && i.Waiting == 0 }).
				Form(func(f *forms.Form) *forms.Form { return f.Schema(forms.Textarea("reason").Label("Why").Required()) }).
				Handle(func(ctx context.Context, i *InvoiceRow, data map[string]any) error {
					_, err := b.Invoices().Void(saas.InvoiceContext(ctx), i.ID, str(data["reason"])+" ("+actor(ctx)+")")
					return plainErr(err)
				}).SuccessMessage("Voided"),
			tables.Action[*InvoiceRow]("credit").Label("Credit note").Icon("heroicon-receipt-refund").Color("danger").
				Visible(func(i *InvoiceRow) bool {
					return (i.Status == invoice.Paid || i.Status == invoice.Open) && i.AmountCredited < i.Total
				}).
				ModalHeading("Credit the whole invoice").
				ModalDescription("Issues a credit note for what isn't credited yet. Refund a paid invoice from the payments screen.").
				Form(func(f *forms.Form) *forms.Form { return f.Schema(forms.Textarea("reason").Label("Why").Required()) }).
				Handle(func(ctx context.Context, i *InvoiceRow, data map[string]any) error {
					_, _, err := b.Invoices().CreditNote(saas.InvoiceContext(ctx), i.ID, nil, str(data["reason"]))
					return plainErr(err)
				}).SuccessMessage("Credit note issued"),
		)
	}
	return acts
}

// invoiceList lists a tenant's invoices of every kind (all customers' with
// tenant ""), newest first, without drafts.
func invoiceList(ctx context.Context, b *saas.Billing, tenant string, status invoice.Status, page, perPage int) ([]*InvoiceRow, int, error) {
	q := invoice.Query{CustomerID: tenant, Kind: invoice.KindInvoice, Status: status, Limit: perPage}
	if perPage > 0 && page > 1 {
		q.Offset = (page - 1) * perPage
	}
	list, n, err := b.Invoices().Invoices(saas.InvoiceContext(ctx), q)
	if err != nil {
		return nil, 0, err
	}
	rows := make([]*InvoiceRow, 0, len(list))
	for _, inv := range list {
		if inv.Status != invoice.Draft {
			rows = append(rows, invoiceRow(b, inv))
		}
	}
	return rows, n, markWaiting(ctx, b, rows...)
}

// InvoicesResource is the "Invoices" resource: every customer's, or one
// tenant's when tenantOf is set (the customer billing screens).
func InvoicesResource(b *saas.Billing, tenantOf func(ctx *filament.Context) string) *filament.BaseResource[*InvoiceRow] {
	slug := "invoices"
	if tenantOf != nil {
		slug = "billing-invoices"
	}
	res := filament.NewResource[*InvoiceRow](slug).
		ModelName("Invoice").PluralModelName("Invoices").
		NavigationGroup(Group).NavigationIcon("heroicon-document-text").NavigationSort(14).
		RecordID(func(i *InvoiceRow) string { return i.ID }).
		CanCreate(func(*filament.Context) bool { return false }).
		CanEdit(func(*filament.Context, *InvoiceRow) bool { return false }).
		CanDelete(func(*filament.Context, *InvoiceRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	staff := tenantOf == nil
	if m := b.Proofs(); m != nil {
		var may func(ctx context.Context) bool
		if staff {
			may = mayFor(res)
		}
		res.Relations(invoiceProofs(m, may))
	}
	res.Table(func(t *tables.Table[*InvoiceRow]) *tables.Table[*InvoiceRow] {
		acts := append([]*tables.TableAction[*InvoiceRow]{tables.ViewAction[*InvoiceRow]()}, invoiceActions(b, staff)...)
		return waitingColumns(b, t).Filters(
			tables.SelectFilter("status").Label("Status").Options(invoiceStatusLabels),
		).Actions(acts...)
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(forms.Section("Invoice").Schema(forms.TextInput("number").Label("Invoice").Disabled()))
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(infolists.Section("Invoice").Columns(3).Schema(
			infolists.TextEntry("number").Label("Invoice").Weight("bold").Copyable(),
			infolists.BadgeEntry("status").Colors(invoiceStatusColors),
			infolists.TextEntry("customer_name").Label("Customer"),
			infolists.TextEntry("total_text").Label("Total").Weight("bold"),
			infolists.TextEntry("due_text").Label("Amount due"),
			infolists.TextEntry("issued").Label("Issued"),
			infolists.TextEntry("due").Label("Due"),
			infolists.TextEntry("view_link").Label("Invoice link").Copyable(),
			infolists.TextEntry("pay_link").Label("Pay link").Copyable(),
		))
	})
	tenantFilter := func(ctx *filament.Context) string {
		if tenantOf == nil {
			return ""
		}
		return tenantOf(ctx)
	}
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, filters map[string]string) ([]*InvoiceRow, int, error) {
		tenant := tenantFilter(ctx)
		if tenantOf != nil && tenant == "" {
			return nil, 0, nil
		}
		return invoiceList(ctx.GoContext(), b, tenant, invoice.Status(filters["status"]), page, perPage)
	})
	res.OnFind(func(ctx *filament.Context, id string) (*InvoiceRow, error) {
		inv, err := b.Invoices().Invoice(saas.InvoiceContext(ctx.GoContext()), id)
		if err != nil || (tenantOf != nil && inv.Customer.ID != tenantFilter(ctx)) {
			return nil, fmt.Errorf("record not found")
		}
		row := invoiceRow(b, inv)
		return row, markWaiting(ctx.GoContext(), b, row)
	})
	return res
}

// ---- dashboard ---------------------------------------------------------------------------

// DashboardWidget shows MRR, subscriptions by status and 30-day churn.
func DashboardWidget(b *saas.Billing) *widgets.StatsOverviewWidget {
	return widgets.NewStatsOverviewWidget(func(ctx *filament.Context) []widgets.Stat {
		m, err := b.Metrics(ctx.GoContext())
		if err != nil {
			return nil
		}
		active := m.ByStatus[saas.Active] + m.ByStatus[saas.PastDue]
		return []widgets.Stat{
			*widgets.NewStat("MRR", moneyList(m.MRR)).Description("Active and past-due subscriptions").Color("success"),
			*widgets.NewStat("Paying subscriptions", strconv.Itoa(active)).
				Description(fmt.Sprintf("%d in trial, %d new in 30 days", m.ByStatus[saas.Trialing], m.New)),
			*widgets.NewStat("Past due", strconv.Itoa(m.ByStatus[saas.PastDue])).Description("Payment being retried").Color("danger"),
			*widgets.NewStat("Churn (30 days)", strconv.Itoa(m.Churned)).Description("Canceled or ended").Color("warning"),
		}
	}).Span(3).Key("saas-billing")
}
