package panels

import (
	"context"
	"errors"
	"fmt"
	"strconv"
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

// ResellerResources are a reseller's own screens.
type ResellerResources struct {
	Program     *filament.BaseResource[*PartnerRow]
	Agreements  *filament.BaseResource[*MyAgreementRow]
	Customers   *filament.BaseResource[*ResellerCustomerRow]
	Invitations *filament.BaseResource[*CustomerInviteRow]
	Earnings    *filament.BaseResource[*CommissionRow]
	Payouts     *filament.BaseResource[*PayoutRow]
	Statement   *filament.BaseResource[*StatementRow]
	// Partner-billed resellers only (hidden from the others).
	MyPrices *filament.BaseResource[*MyPriceRow]
	// Partner-price resellers only: their prices and the money collected
	// for them.
	SellPrices       *filament.BaseResource[*SellPriceRow]
	CustomerPrices   *filament.BaseResource[*CustomerPriceRow]
	Money            *filament.BaseResource[*MoneyRow]
	Bills            *filament.BaseResource[*StatementRowView]
	CustomerInvoices *filament.BaseResource[*CustomerInvoiceRow]
	Payment          *filament.BaseResource[*PaymentRow]
	Transfers        *filament.BaseResource[*TransferRow]
	Account          *filament.BaseResource[*PayoutAccountRow]
	Brand            *filament.BaseResource[*BrandRow]
	Access           *filament.BaseResource[*AccessRow]
	// Themes are there with AgentOptions.Themes.
	Themes   ThemeResources
	Stats    *widgets.StatsOverviewWidget
	Progress *widgets.ProgressWidget
}

// Reseller adds a platform-bills reseller's screens to the partner org's
// panel: its program and agreements, its customers (create one, order,
// change, cancel or resume their subscriptions, forward a pay link),
// invitations to existing customers, its margin, payouts and statement.
func Reseller(p *filament.Panel, m *partners.Manager, opts ...AgentOptions) ResellerResources {
	var o AgentOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	o = o.withDefaults(m)
	group := payment.Pick(o.NavigationGroup, "Partner program")
	c := commonScreens(m, o, group)
	c.commissions.ModelName("Earning").PluralModelName("Earnings")
	r := ResellerResources{Program: c.program, Agreements: c.agreements, Customers: resellerCustomers(m, o, group),
		Invitations: customerInvitations(m, o, group), Earnings: c.commissions, Payouts: c.payouts, Statement: c.statement,
		Stats: c.stats, Progress: c.progress}
	r.MyPrices, r.CustomerInvoices = myPrices(m, o, group), myCustomerInvoices(m, o, group)
	r.SellPrices, r.Money = mySellPrices(m, o, group), myMoney(m, o, group)
	r.CustomerPrices = customerPrices(m, o, group)
	r.Bills = statementsResource(m, "partner-statements", "Bills", group, 7, func(ctx *filament.Context) (partners.StatementQuery, bool) {
		pt, err := o.PartnerOf(ctx)
		if err != nil {
			return partners.StatementQuery{}, false
		}
		return partners.StatementQuery{BuyerID: pt.ID}, true
	}, false)
	r.Bills.CanViewAny(func(ctx *filament.Context) bool { return partnerBills(ctx, o) })
	// what a platform-billed reseller earns
	r.Earnings.CanViewAny(func(ctx *filament.Context) bool { return !partnerBills(ctx, o) })
	r.Payouts.CanViewAny(func(ctx *filament.Context) bool { return !partnerBills(ctx, o) })
	r.Statement.CanViewAny(func(ctx *filament.Context) bool { return !partnerBills(ctx, o) })
	p.Resource(r.Program).Resource(r.Agreements).Resource(r.Customers).Resource(r.Invitations).
		Resource(r.Earnings).Resource(r.Payouts).Resource(r.Statement).Resource(r.MyPrices).Resource(r.Bills).
		Resource(r.CustomerInvoices).Resource(r.SellPrices).Resource(r.CustomerPrices).Resource(r.Money)
	r.Payment = myPayment(m, o, group)
	r.Transfers, r.Access = myTransfers(m, o, group), myAccess(m, o, group)
	r.Account, r.Brand = myPayoutAccount(m, o, group), myBrand(m, o, group)
	p.Resource(r.Payment).Resource(r.Transfers).Resource(r.Access).Resource(r.Account).Resource(r.Brand)
	r.Themes = addThemes(p, m, o, partners.Reseller)
	gs, gp := gettingStarted(m, o)
	p.Widgets(gs, gp, r.Stats, r.Progress)
	partnerMenu(p, o, ResellerMenu()...)
	partnerWorkflow(p, o, ResellerMap())
	return r
}

// ResellerCustomerRow is one of a reseller's customers.
type ResellerCustomerRow struct {
	ID           string `json:"id"` // the tenant
	Name         string `json:"name"`
	Email        string `json:"email"`
	Country      string `json:"country"`
	Since        string `json:"since"`
	Source       string `json:"source"`
	Plan         string `json:"plan"`
	Price        string `json:"price"`
	Status       string `json:"status"`
	Renews       string `json:"renews"`
	SubID        string `json:"subscription_id"`
	OpenLink     string `json:"open_link,omitempty"`
	PayLink      string `json:"pay_link"`
	EndsAtPeriod bool   `json:"cancel_at_period_end"`
}

func resellerCustomerRow(ctx context.Context, b *saas.Billing, rc partners.ResellerCustomer) *ResellerCustomerRow {
	a := rc.Attribution
	r := &ResellerCustomerRow{ID: a.TenantID, Name: a.CustomerLabel, Since: day(a.StartedAt), Source: string(a.Source), Status: "No plan"}
	if c := rc.Customer; c != nil {
		r.Name, r.Email, r.Country = c.Name, c.Email, c.Country
	}
	if s := rc.Subscription; s != nil {
		row := subscriptionRows(ctx, b, []*saas.Subscription{s})[0]
		r.Plan, r.Price, r.Renews, r.SubID, r.PayLink, r.EndsAtPeriod = row.PlanName, row.PriceText, row.Renews, s.ID, row.PayLink,
			s.CancelAtPeriodEnd
		r.Status = statusLabels[string(s.Status)]
		// an open invoice the reseller can forward
		if r.PayLink == "" && s.LatestInvoiceID != "" && s.Collection != saas.CollectGateway {
			if inv, err := b.Invoices().Invoice(saas.InvoiceContext(ctx), s.LatestInvoiceID); err == nil && inv.Status == invoice.Open {
				r.PayLink = b.PayLink(inv.ID)
			}
		}
	}
	return r
}

func resellerCustomers(m *partners.Manager, o AgentOptions, group string) *filament.BaseResource[*ResellerCustomerRow] {
	b := m.Billing()
	partnerOf := func(ctx context.Context) (*partners.Partner, error) {
		fc := filament.FromContext(ctx)
		if fc == nil {
			return nil, errNoPartner
		}
		p, err := o.PartnerOf(fc)
		if err != nil {
			return nil, errNoPartner
		}
		return p, nil
	}
	res := filament.NewResource[*ResellerCustomerRow]("partner-customers").
		ModelName("Customer").PluralModelName("Customers").
		NavigationGroup(group).NavigationIcon("heroicon-users").NavigationSort(3).
		RecordID(func(r *ResellerCustomerRow) string { return r.ID }).
		CanEdit(func(*filament.Context, *ResellerCustomerRow) bool { return false }).
		CanDelete(func(*filament.Context, *ResellerCustomerRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	hasSub := func(r *ResellerCustomerRow) bool { return r.SubID != "" }
	res.Table(func(t *tables.Table[*ResellerCustomerRow]) *tables.Table[*ResellerCustomerRow] {
		return t.Columns(
			tables.TextColumn[*ResellerCustomerRow]("name").Label("Customer").Weight("bold"),
			tables.TextColumn[*ResellerCustomerRow]("email").Label("Email"),
			tables.TextColumn[*ResellerCustomerRow]("plan").Label("Plan"),
			tables.BadgeColumn[*ResellerCustomerRow]("status").Label("Status").
				Colors(map[string]string{"Active": "success", "Trial": "info", "Past due": "warning", "Incomplete": "warning", "No plan": "gray"}),
			tables.TextColumn[*ResellerCustomerRow]("renews").Label("Renews"),
			tables.TextColumn[*ResellerCustomerRow]("since").Label("Your customer since"),
		).Actions(
			tables.ViewAction[*ResellerCustomerRow](),
			tables.Action[*ResellerCustomerRow]("order").Label("Order").Icon("heroicon-shopping-cart").Color("success").
				Visible(func(r *ResellerCustomerRow) bool { return r.SubID == "" }).
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(
						forms.Select("price_id").Label("Plan and price").Required().OptionsUsing(priceOptions(b, false)),
						forms.TextInput("quantity").Label("Seats").Numeric().Default("1"),
						forms.TextInput("trial_days").Label("Free trial days").Numeric().HelperText("Blank: the plan's trial."),
						forms.TextInput("customer_price").Label("Price for this customer").
							HelperText("If you set your own prices. Blank: your default."),
						forms.TextInput("customer_setup_fee").Label("Setup fee for this customer").
							HelperText("If you set your own prices. Blank: your default; 0 for none."),
					)
				}).
				Handle(func(ctx context.Context, r *ResellerCustomerRow, data map[string]any) error {
					p, err := partnerOf(ctx)
					if err != nil {
						return err
					}
					req := partners.OrderRequest{PriceID: str(data["price_id"]), By: actor(ctx)}
					if str(data["customer_price"]) != "" || str(data["customer_setup_fee"]) != "" {
						pr, err := b.Price(ctx, req.PriceID)
						if err != nil {
							return pFieldErr("price_id", errors.New("choose a plan and price"))
						}
						if req.Amount, err = parseOptionalMoney(str(data["customer_price"]), pr.Currency); err != nil {
							return pFieldErr("customer_price", err)
						}
						if req.SetupFee, err = parseOptionalMoney(str(data["customer_setup_fee"]), pr.Currency); err != nil {
							return pFieldErr("customer_setup_fee", err)
						}
					}
					req.Quantity, _ = strconv.Atoi(str(data["quantity"]))
					if v := str(data["trial_days"]); v != "" {
						n, err := strconv.Atoi(v)
						if err != nil || n < 0 {
							return pFieldErr("trial_days", errors.New("enter a number of days"))
						}
						req.TrialDays = &n
					}
					_, err = m.Order(ctx, p.ID, r.ID, req)
					return plainErr(pErr(err))
				}).SuccessMessage("Ordered"),
			tables.Action[*ResellerCustomerRow]("change").Label("Change plan").Icon("heroicon-arrows-right-left").Visible(hasSub).
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(
						forms.Select("price_id").Label("New plan and price").OptionsUsing(priceOptions(b, false)),
						forms.TextInput("quantity").Label("Seats").Numeric(),
						forms.Select("when").Label("When").Default("now").
							Options(map[string]string{"now": "Now (prorated)", "period_end": "At the next renewal"}),
					)
				}).
				Handle(func(ctx context.Context, r *ResellerCustomerRow, data map[string]any) error {
					p, err := partnerOf(ctx)
					if err != nil {
						return err
					}
					req := saas.ChangeRequest{PriceID: str(data["price_id"])}
					req.Quantity, _ = strconv.Atoi(str(data["quantity"]))
					atEnd := str(data["when"]) == "period_end"
					req.AtPeriodEnd = &atEnd
					_, err = m.ChangeOrder(ctx, p.ID, r.SubID, req)
					return plainErr(pErr(err))
				}).SuccessMessage("Changed"),
			tables.Action[*ResellerCustomerRow]("cancel").Label("Cancel").Icon("heroicon-x-circle").Color("danger").
				Visible(func(r *ResellerCustomerRow) bool { return r.SubID != "" && !r.EndsAtPeriod }).
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(
						forms.Select("when").Label("When").Required().Default("period_end").
							Options(map[string]string{"period_end": "At the end of the period", "now": "Now"}),
						forms.Textarea("reason").Label("Reason"),
					)
				}).
				Handle(func(ctx context.Context, r *ResellerCustomerRow, data map[string]any) error {
					p, err := partnerOf(ctx)
					if err != nil {
						return err
					}
					_, err = m.CancelOrder(ctx, p.ID, r.SubID, str(data["when"]) != "now", str(data["reason"]))
					return plainErr(pErr(err))
				}).SuccessMessage("Canceled"),
			tables.Action[*ResellerCustomerRow]("resume").Label("Keep").Icon("heroicon-arrow-uturn-left").
				Visible(func(r *ResellerCustomerRow) bool { return r.EndsAtPeriod }).
				Handle(func(ctx context.Context, r *ResellerCustomerRow, _ map[string]any) error {
					p, err := partnerOf(ctx)
					if err != nil {
						return err
					}
					_, err = m.ResumeOrder(ctx, p.ID, r.SubID)
					return plainErr(pErr(err))
				}).SuccessMessage("The subscription continues"),
			tables.Action[*ResellerCustomerRow]("pay").Label("Pay link").Icon("heroicon-link").
				Visible(func(r *ResellerCustomerRow) bool { return r.PayLink != "" }).
				URL(func(r *ResellerCustomerRow) string { return r.PayLink }),
			requestAccessAction(m, o),
			tables.Action[*ResellerCustomerRow]("open").Label("Open their panel").Icon("heroicon-arrow-top-right-on-square").
				Visible(func(r *ResellerCustomerRow) bool { return r.OpenLink != "" }).
				URL(func(r *ResellerCustomerRow) string { return r.OpenLink }),
		)
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(forms.Section("New customer").Description("Creates the customer's account. You become their partner and can order for them.").
			Columns(2).Schema(
			forms.TextInput("name").Label("Company").Required(),
			forms.TextInput("email").Label("Admin email").Email().Required(),
			forms.TextInput("country").Label("Country (2 letters)"),
			forms.TextInput("currency").Label("Currency").Default("USD"),
			forms.TextInput("tax_id").Label("Tax ID"),
			forms.Textarea("address").Label("Address"),
		))
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(infolists.Section("Customer").Columns(3).Schema(
			infolists.TextEntry("name").Label("Customer").Weight("bold"), infolists.TextEntry("email").Label("Email"),
			infolists.TextEntry("country").Label("Country"), infolists.TextEntry("plan").Label("Plan"),
			infolists.TextEntry("price").Label("Price"), infolists.TextEntry("status").Label("Status"),
			infolists.TextEntry("renews").Label("Renews"), infolists.TextEntry("since").Label("Your customer since"),
			infolists.TextEntry("pay_link").Label("Pay link").Copyable(),
		))
	})
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return errNoPartner
		}
		_, _, err = m.CreateCustomer(ctx.GoContext(), p.ID, partners.NewCustomer{Name: str(data["name"]), Email: str(data["email"]),
			Country: str(data["country"]), Currency: str(data["currency"]), TaxID: str(data["tax_id"]), Address: str(data["address"])})
		if err != nil {
			return pFieldErr("email", err)
		}
		return nil
	})
	res.OnList(func(ctx *filament.Context, search, _, _ string, page, perPage int, _ map[string]string) ([]*ResellerCustomerRow, int, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, 0, nil
		}
		list, _, err := m.ResellerCustomers(ctx.GoContext(), p.ID, 0, 0)
		if err != nil {
			return nil, 0, err
		}
		var rows []*ResellerCustomerRow
		q := strings.ToLower(strings.TrimSpace(search))
		for _, rc := range list {
			r := resellerCustomerRow(ctx.GoContext(), b, rc)
			r.OpenLink = openLink(ctx, m, o, p.ID, r.ID)
			if q == "" || strings.Contains(strings.ToLower(r.Name+" "+r.Email), q) {
				rows = append(rows, r)
			}
		}
		return pageOf(rows, page, perPage), len(rows), nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*ResellerCustomerRow, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		a, err := m.AttributionFor(ctx.GoContext(), id)
		if err != nil || a.PartnerID != p.ID {
			return nil, fmt.Errorf("record not found")
		}
		rc := partners.ResellerCustomer{Attribution: a}
		rc.Customer, _ = b.CustomerByTenant(ctx.GoContext(), id)
		rc.Subscription, _ = b.LiveSubscription(ctx.GoContext(), id)
		r := resellerCustomerRow(ctx.GoContext(), b, rc)
		r.OpenLink = openLink(ctx, m, o, p.ID, id)
		return r, nil
	})
	return res
}

// CustomerInviteRow is a reseller's invitation to a customer.
type CustomerInviteRow struct {
	*partners.CustomerInvite
	State   string `json:"state"`
	Sent    string `json:"sent"`
	Answer  string `json:"answer"`
	Partner string `json:"partner_name,omitempty"`
}

func customerInviteRow(m *partners.Manager, i *partners.CustomerInvite) *CustomerInviteRow {
	r := &CustomerInviteRow{CustomerInvite: i, Sent: day(i.CreatedAt), Answer: day(i.RespondedAt)}
	switch {
	case i.Status == partners.InvitePending && !i.Open(m.Now()):
		r.State = "Expired"
	default:
		r.State = map[partners.CustomerInviteStatus]string{partners.InvitePending: "Waiting", partners.InviteAccepted: "Accepted",
			partners.InviteDeclined: "Declined", partners.InviteCanceled: "Withdrawn"}[i.Status]
	}
	return r
}

func customerInvitations(m *partners.Manager, o AgentOptions, group string) *filament.BaseResource[*CustomerInviteRow] {
	res := filament.NewResource[*CustomerInviteRow]("customer-invitations").
		ModelName("Invitation").PluralModelName("Invitations").
		NavigationGroup(group).NavigationIcon("heroicon-envelope").NavigationSort(4).
		RecordID(func(r *CustomerInviteRow) string { return r.ID }).
		CanEdit(func(*filament.Context, *CustomerInviteRow) bool { return false }).
		CanDelete(func(*filament.Context, *CustomerInviteRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*CustomerInviteRow]) *tables.Table[*CustomerInviteRow] {
		return t.Columns(
			tables.TextColumn[*CustomerInviteRow]("email").Label("Customer").Weight("bold"),
			tables.TextColumn[*CustomerInviteRow]("name").Label("Company"),
			tables.BadgeColumn[*CustomerInviteRow]("state").Label("State").
				Colors(map[string]string{"Waiting": "info", "Accepted": "success", "Declined": "danger", "Withdrawn": "gray", "Expired": "gray"}),
			tables.TextColumn[*CustomerInviteRow]("sent").Label("Sent"),
			tables.TextColumn[*CustomerInviteRow]("answer").Label("Answered"),
		).Actions(
			tables.Action[*CustomerInviteRow]("withdraw").Label("Withdraw").Icon("heroicon-x-mark").Color("danger").
				Visible(func(r *CustomerInviteRow) bool { return r.State == "Waiting" }).
				Handle(func(ctx context.Context, r *CustomerInviteRow, _ map[string]any) error {
					fc := filament.FromContext(ctx)
					if fc == nil {
						return errNoPartner
					}
					p, err := o.PartnerOf(fc)
					if err != nil {
						return errNoPartner
					}
					_, err = m.CancelCustomerInvite(ctx, p.ID, r.ID)
					return pErr(err)
				}).SuccessMessage("Withdrawn"),
		)
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(forms.Section("Invite an existing customer").
			Description("The customer accepts in their billing page. Until then you can't see or order for them.").Columns(2).Schema(
			forms.TextInput("email").Label("Customer's billing or admin email").Email().Required(),
			forms.TextInput("name").Label("Company"),
			forms.Textarea("message").Label("Message"),
		))
	})
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return errNoPartner
		}
		_, err = m.InviteCustomer(ctx.GoContext(), p.ID, partners.CustomerInviteRequest{Email: str(data["email"]), Name: str(data["name"]),
			Message: str(data["message"])})
		if err != nil {
			return pFieldErr("email", err)
		}
		return nil
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*CustomerInviteRow, int, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, 0, nil
		}
		list, n, err := m.CustomerInvites(ctx.GoContext(), p.ID, page, perPage)
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*CustomerInviteRow, len(list))
		for i, x := range list {
			rows[i] = customerInviteRow(m, x)
		}
		return rows, n, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*CustomerInviteRow, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		i, err := m.CustomerInvite(ctx.GoContext(), id)
		if err != nil || i.PartnerID != p.ID {
			return nil, fmt.Errorf("record not found")
		}
		return customerInviteRow(m, i), nil
	})
	return res
}

// ---- the customer's side --------------------------------------------------------------

// PartnerLinkRow is the customer's partner, or an invitation it can answer.
type PartnerLinkRow struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"` // "partner" or "invitation"
	Partner string `json:"partner"`
	Type    string `json:"type"`
	Email   string `json:"email"`
	Since   string `json:"since"`
	Message string `json:"message"`
	State   string `json:"state"`
	// HasPartner: the customer has a current partner (an attribution),
	// who hears of a change of partner.
	HasPartner bool `json:"-"`
}

// CustomerPartner adds "Your partner" to the tenants' own panel: the
// partner looking after the customer, and resellers' invitations to accept
// or decline. opts.TenantOf defaults to the panel's tenant.
func CustomerPartner(p *filament.Panel, m *partners.Manager, opts ...CustomerOptions) *filament.BaseResource[*PartnerLinkRow] {
	var o CustomerOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	if o.TenantOf == nil {
		o.TenantOf = func(ctx *filament.Context) string { return ctx.Tenant() }
	}
	userEmail := func(ctx *filament.Context) string {
		if u := ctx.User(); u != nil {
			if e, ok := u.(interface{ GetEmail() string }); ok {
				return e.GetEmail()
			}
		}
		return ""
	}
	rows := func(ctx *filament.Context) ([]*PartnerLinkRow, error) {
		tenant := o.TenantOf(ctx)
		if tenant == "" {
			return nil, nil
		}
		if filament.DelegationOf(ctx) != nil {
			return nil, nil // a partner acting here doesn't manage its own access
		}
		c := ctx.GoContext()
		var out []*PartnerLinkRow
		if a, err := m.AttributionFor(c, tenant); err == nil {
			if pt, err := m.Partner(c, a.PartnerID); err == nil && pt.Kind != partners.Agent {
				out = append(out, &PartnerLinkRow{ID: a.ID, Kind: "partner", Partner: pt.Name, Type: pt.Kind.Label(), Email: pt.Email,
					Since: day(a.StartedAt), State: "Your partner"})
			}
		}
		invs, err := m.InvitesForCustomer(c, tenant, userEmail(ctx))
		if err != nil {
			return nil, err
		}
		for _, i := range invs {
			row := &PartnerLinkRow{ID: i.ID, Kind: "invitation", Since: day(i.CreatedAt), Message: i.Message, State: "Invitation"}
			if pt, err := m.Partner(c, i.PartnerID); err == nil {
				row.Partner, row.Type, row.Email = pt.Name, pt.Kind.Label(), pt.Email
			}
			out = append(out, row)
		}
		return partnerLinkExtras(ctx, m, tenant, out), nil
	}
	group := payment.Pick(o.NavigationGroup, "Billing")
	res := readOnly(filament.NewResource[*PartnerLinkRow]("billing-partner").
		ModelName("Partner").PluralModelName("Your partner").
		NavigationGroup(group).NavigationIcon("heroicon-user-group").NavigationSort(4).
		RecordID(func(r *PartnerLinkRow) string { return r.ID }))
	answer := func(accept bool) func(ctx context.Context, r *PartnerLinkRow, _ map[string]any) error {
		return func(ctx context.Context, r *PartnerLinkRow, _ map[string]any) error {
			fc := filament.FromContext(ctx)
			if fc == nil {
				return errors.New("no tenant")
			}
			tenant := o.TenantOf(fc)
			// the invitation must be one this tenant can answer
			mine, err := m.InvitesForCustomer(ctx, tenant, userEmail(fc))
			if err != nil {
				return err
			}
			ok := false
			for _, i := range mine {
				ok = ok || i.ID == r.ID
			}
			if !ok {
				return errors.New("this invitation is no longer open")
			}
			if accept {
				_, err = m.AcceptCustomerInvite(ctx, r.ID, tenant, actor(ctx))
			} else {
				_, err = m.DeclineCustomerInvite(ctx, r.ID, tenant, actor(ctx))
			}
			return pErr(err)
		}
	}
	res.Table(func(t *tables.Table[*PartnerLinkRow]) *tables.Table[*PartnerLinkRow] {
		return t.Columns(
			tables.TextColumn[*PartnerLinkRow]("partner").Label("Partner").Weight("bold"),
			tables.TextColumn[*PartnerLinkRow]("type").Label("Type"),
			tables.BadgeColumn[*PartnerLinkRow]("state").Label("").Colors(map[string]string{"Your partner": "success", "Invitation": "info"}),
			tables.TextColumn[*PartnerLinkRow]("message").Label("Message"),
			tables.TextColumn[*PartnerLinkRow]("since").Label("Since"),
		).Actions(append([]*tables.TableAction[*PartnerLinkRow]{
			tables.Action[*PartnerLinkRow]("accept").Label("Accept").Icon("heroicon-check").Color("success").
				Visible(func(r *PartnerLinkRow) bool { return r.Kind == "invitation" }).
				RequiresConfirmation().ModalHeading("Make them your partner").
				ModalDescription("They will see your subscription and can order, change and cancel plans for you. The bills still come from us.").
				Handle(answer(true)).SuccessMessage("They are now your partner"),
			tables.Action[*PartnerLinkRow]("decline").Label("Decline").Icon("heroicon-x-mark").Color("danger").
				Visible(func(r *PartnerLinkRow) bool { return r.Kind == "invitation" }).
				Handle(answer(false)).SuccessMessage("Declined"),
		}, customerTransferActions(m, o)...)...)
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*PartnerLinkRow, int, error) {
		list, err := rows(ctx)
		return pageOf(list, page, perPage), len(list), err
	})
	res.OnFind(func(ctx *filament.Context, id string) (*PartnerLinkRow, error) {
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
	p.Resource(res)
	return res
}

// openLink is the link that opens a customer's panel with the reseller's
// active access, for the signed-in partner user ("" without one).
func openLink(fc *filament.Context, m *partners.Manager, o AgentOptions, partnerID, tenantID string) string {
	if o.OpenCustomer == nil {
		return ""
	}
	ctx := fc.GoContext()
	gs, _, err := m.AccessGrants(ctx, partners.AccessQuery{PartnerID: partnerID, TenantID: tenantID, Status: partners.AccessActive})
	if err != nil {
		return ""
	}
	for _, g := range gs {
		if g.Live(m.Now()) {
			if tok, err := m.DelegationToken(ctx, g.ID, delegateOf(fc)); err == nil {
				// "": a role the app opens no panel for (AI apps only)
				if link := o.OpenCustomer(tok); link != "" {
					return link
				}
			}
		}
	}
	return ""
}
