package panels

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/infolists"
	"github.com/golaravel/gofilament/pkg/tables"
	"github.com/golaravel/gofilament/pkg/widgets"
	"github.com/hmmdlthf/golaravel/pkg/payment"
)

// AgentOptions configure the partner's own screens.
type AgentOptions struct {
	// PartnerOf is the partner the request is for; default the partner
	// whose org is the panel's tenant (ctx.Tenant()).
	PartnerOf func(ctx *filament.Context) (*partners.Partner, error)
	// NavigationGroup puts every screen in one group. Without it, the
	// panel gets a side menu with several (see partnerMenu).
	NavigationGroup string
	// OpenCustomer builds the link that opens a customer's panel with a
	// delegated access token (what DelegatedAccess returns). Without it
	// resellers can ask for access but not open the panel. "" for a token
	// whose role has no panel to open.
	OpenCustomer func(token string) string
	// ShareMessage goes with a referral link when the agent shares it,
	// e.g. "Try Acme free for 14 days".
	ShareMessage string
	// ShareText is the referral links widget's description.
	ShareText string
	// Themes lets partners choose how their panel looks, and resellers and
	// distributors how their customers' and resellers' panels look. nil:
	// no such screens.
	Themes *ThemeOptions
	// AI is what AI apps need to read and change the brand screens
	// ("partner-brand", "reseller-brands") through the panel's connector:
	// what the provider (ResellerTools, DistributorTools) gets.
	AI ToolOptions
}

// AgentResources are an agent's (or any partner's) own screens.
type AgentResources struct {
	Program     *filament.BaseResource[*PartnerRow]
	Agreements  *filament.BaseResource[*MyAgreementRow]
	Codes       *filament.BaseResource[*CodeRow]
	Customers   *filament.BaseResource[*ReferredRow]
	Commissions *filament.BaseResource[*CommissionRow]
	Payouts     *filament.BaseResource[*PayoutRow]
	Statement   *filament.BaseResource[*StatementRow]
	Account     *filament.BaseResource[*PayoutAccountRow]
	Stats       *widgets.StatsOverviewWidget
	Progress    *widgets.ProgressWidget
	// Share lists the agent's active referral links to copy, share or
	// scan (agent program only).
	Share *widgets.ShareWidget
	// Themes is there with AgentOptions.Themes.
	Themes ThemeResources
}

// Agent adds an agent's screens to the partner org's panel (a tenant panel
// whose tenant is the partner org): its program (status, tier, onboarding
// checklist, profile), agreements to accept, referral codes and links,
// referred customers (with privacy-safe details), commissions, payouts and
// statement, plus a dashboard of balances and progress to the next tier.
func Agent(p *filament.Panel, m *partners.Manager, opts ...AgentOptions) AgentResources {
	var o AgentOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	o = o.withDefaults(m)
	group := payment.Pick(o.NavigationGroup, "Partner program")
	c := commonScreens(m, o, group)
	r := AgentResources{Program: c.program, Agreements: c.agreements, Codes: myCodes(m, o, group), Customers: myCustomers(m, o, group),
		Commissions: c.commissions, Payouts: c.payouts, Statement: c.statement, Stats: c.stats, Progress: c.progress,
		Account: myPayoutAccount(m, o, group), Share: myShareLinks(m, o)}
	p.Resource(r.Program).Resource(r.Agreements)
	if m.Enabled(partners.Agent) {
		p.Resource(r.Codes)
	}
	p.Resource(r.Customers).Resource(r.Commissions).Resource(r.Payouts).Resource(r.Statement).Resource(r.Account)
	r.Themes = addThemes(p, m, o, partners.Agent)
	gs, gp := gettingStarted(m, o)
	p.Widgets(gs, gp, r.Stats, r.Progress)
	if m.Enabled(partners.Agent) {
		p.Widgets(r.Share)
	}
	partnerMenu(p, o, AgentMenu()...)
	partnerWorkflow(p, o, AgentMap())
	return r
}

// myShareLinks is the agent's active referral links, each with copy, the
// share sheet and a QR code.
func myShareLinks(m *partners.Manager, o AgentOptions) *widgets.ShareWidget {
	return widgets.NewShareWidget("Your referral links").
		Description(payment.Pick(o.ShareText, "Share a link; customers who sign up through it are credited to you.")).
		EmptyText("Create a referral link to share it here.").
		Items(func(ctx *filament.Context) []widgets.ShareItem {
			pt, err := o.PartnerOf(ctx)
			if err != nil {
				return nil
			}
			codes, err := m.Codes(ctx.GoContext(), pt.ID)
			if err != nil {
				return nil
			}
			var out []widgets.ShareItem
			for _, c := range codes {
				if !c.Active {
					continue
				}
				out = append(out, widgets.ShareItem{Label: payment.Pick(c.Label, c.ID), URL: m.ReferralLink(c.ID), Message: o.ShareMessage,
					Subtitle: fmt.Sprintf("%s · %d clicks · %d sign-ups", c.ID, c.Clicks, c.Signups)})
			}
			return out
		}).Span(3).Key("partner-share")
}

// AgentOptions defaults.
func (o AgentOptions) withDefaults(m *partners.Manager) AgentOptions {
	if o.PartnerOf == nil {
		o.PartnerOf = func(ctx *filament.Context) (*partners.Partner, error) {
			return m.PartnerByTenant(ctx.GoContext(), ctx.Tenant())
		}
	}
	return o
}

// common are the screens every partner panel has.
type common struct {
	program     *filament.BaseResource[*PartnerRow]
	agreements  *filament.BaseResource[*MyAgreementRow]
	commissions *filament.BaseResource[*CommissionRow]
	payouts     *filament.BaseResource[*PayoutRow]
	statement   *filament.BaseResource[*StatementRow]
	stats       *widgets.StatsOverviewWidget
	progress    *widgets.ProgressWidget
}

func commonScreens(m *partners.Manager, o AgentOptions, group string) *common {
	partnerID := func(ctx *filament.Context) string {
		if pt, err := o.PartnerOf(ctx); err == nil {
			return pt.ID
		}
		return ""
	}
	r := &common{
		program: myProgram(m, o, group), agreements: myAgreements(m, o, group),
		commissions: commissionsResource(m, "").NavigationGroup(group).NavigationSort(6).
			CanView(func(ctx *filament.Context, c *CommissionRow) bool { return c.PartnerID == partnerID(ctx) }),
		payouts: payoutsResource(m, "").NavigationGroup(group).NavigationSort(7).
			CanView(func(ctx *filament.Context, x *PayoutRow) bool { return x.PartnerID == partnerID(ctx) }),
		statement: myStatement(m, o, group),
	}
	// the partner's own commissions and payouts, without staff actions
	r.commissions.Table(func(t *tables.Table[*CommissionRow]) *tables.Table[*CommissionRow] {
		return t.Columns(
			tables.TextColumn[*CommissionRow]("created").Label("Date"),
			tables.TextColumn[*CommissionRow]("kind_label").Label("Kind"),
			tables.TextColumn[*CommissionRow]("invoice_number").Label("Invoice"),
			tables.TextColumn[*CommissionRow]("customer").Label("Customer"),
			tables.TextColumn[*CommissionRow]("net_text").Label("Commission"),
			tables.BadgeColumn[*CommissionRow]("status").Label("Status").Colors(commissionStatusColors),
			tables.TextColumn[*CommissionRow]("hold").Label("Approved on"),
		).Actions(tables.ViewAction[*CommissionRow]())
	})
	r.commissions.OnList(func(ctx *filament.Context, search, _, _ string, page, perPage int, filters map[string]string) ([]*CommissionRow, int, error) {
		id := partnerID(ctx)
		if id == "" {
			return nil, 0, nil
		}
		list, n, err := m.Commissions(ctx.GoContext(), partners.CommissionQuery{PartnerID: id, Status: partners.CommissionStatus(filters["status"]),
			Search: search, Page: page, PerPage: perPage})
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*CommissionRow, len(list))
		for i, c := range list {
			rows[i] = commissionRow(ctx.GoContext(), m, c)
		}
		return rows, n, nil
	})
	r.payouts.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*PayoutRow, int, error) {
		id := partnerID(ctx)
		if id == "" {
			return nil, 0, nil
		}
		list, n, err := m.Payouts(ctx.GoContext(), id, page, perPage)
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*PayoutRow, len(list))
		for i, x := range list {
			rows[i] = payoutRow(ctx.GoContext(), m, x)
		}
		return rows, n, nil
	})
	r.stats = widgets.NewStatsOverviewWidget(func(ctx *filament.Context) []widgets.Stat {
		pt, err := o.PartnerOf(ctx)
		if err != nil {
			return nil
		}
		c := ctx.GoContext()
		owed, held := map[string]int64{}, map[string]int64{}
		if bals, err := m.Balances(c, pt.ID); err == nil {
			for _, b := range bals {
				owed[b.Currency], held[b.Currency] = b.Payable, b.Pending
			}
		}
		_, live, _ := m.Attributions(c, partners.AttributionQuery{PartnerID: pt.ID, Live: true, PerPage: 1})
		tier := "–"
		if t, err := m.Tier(c, pt.TierID); err == nil {
			tier = t.Name
		}
		return []widgets.Stat{
			*widgets.NewStat("Owed to you", moneyList(owed)).Description("Approved commissions, paid out next").Color("success"),
			*widgets.NewStat("On hold", moneyList(held)).Description("Approved after the refund window"),
			*widgets.NewStat("Customers", strconv.Itoa(live)).Description("Customers you look after"),
			*widgets.NewStat("Tier", tier).Description(strings.ReplaceAll(string(pt.Status), "_", " ")).Color("info"),
		}
	}).Span(3).Key("partner-stats")
	r.progress = widgets.NewProgressWidget("Next tier").Items(func(ctx *filament.Context) []widgets.ProgressItem {
		pt, err := o.PartnerOf(ctx)
		if err != nil {
			return nil
		}
		pr, err := m.Progress(ctx.GoContext(), pt.ID)
		if err != nil || pr.Next == nil {
			return nil
		}
		var out []widgets.ProgressItem
		for i, l := range pr.Lines {
			pct := 100.0
			if l.Target > 0 {
				pct = min(100, float64(l.Current)*100/float64(l.Target))
			}
			color := "sky"
			if l.Met {
				color = "emerald"
			}
			it := widgets.ProgressItem{Label: pr.Next.Name + ": " + l.Label, Current: float64(l.Current), Max: float64(l.Target),
				Percentage: pct, Color: color, Subtitle: l.Text}
			// money criteria are kept in minor units: show them in major
			// units with the currency, as the subtitle does
			if i < len(pr.Next.Criteria) {
				if c := pr.Next.Criteria[i]; c.Metric == partners.Revenue12M || c.Metric == partners.RevenueQuarter {
					it.Current, it.Max, it.Unit = majorUnits(l.Current, c.Currency), majorUnits(l.Target, c.Currency), strings.ToUpper(c.Currency)
				}
			}
			out = append(out, it)
		}
		return out
	})
	return r
}

// majorUnits is an amount in minor units as a number of major units.
func majorUnits(amount int64, currency string) float64 {
	return float64(amount) / math.Pow10(payment.Exponent(currency))
}

func readOnly[T any](res *filament.BaseResource[T]) *filament.BaseResource[T] {
	return res.CanCreate(func(*filament.Context) bool { return false }).
		CanEdit(func(*filament.Context, T) bool { return false }).
		CanDelete(func(*filament.Context, T) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
}

var errNoPartner = errors.New("this organisation is not in the partner program")

// myProgram is the partner's own record: status, tier, checklist, profile.
func myProgram(m *partners.Manager, o AgentOptions, group string) *filament.BaseResource[*PartnerRow] {
	res := filament.NewResource[*PartnerRow]("partner-program").
		ModelName("My program").PluralModelName("My program").
		NavigationGroup(group).NavigationIcon("heroicon-identification").NavigationSort(1).
		RecordID(func(p *PartnerRow) string { return p.ID }).
		CanCreate(func(*filament.Context) bool { return false }).
		CanDelete(func(*filament.Context, *PartnerRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*PartnerRow]) *tables.Table[*PartnerRow] {
		return t.Columns(
			tables.TextColumn[*PartnerRow]("name").Label("Company").Weight("bold"),
			tables.BadgeColumn[*PartnerRow]("status").Label("Status").Colors(partnerStatusColors),
			tables.TextColumn[*PartnerRow]("tier_name").Label("Tier"),
			tables.TextColumn[*PartnerRow]("restricted").Label("Action needed"),
		).Actions(tables.ViewAction[*PartnerRow](), tables.EditAction[*PartnerRow]())
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(forms.Section("Company profile").Description("Needed for onboarding and on your statements.").Columns(2).Schema(
			forms.TextInput("contact").Label("Contact name"),
			forms.TextInput("phone").Label("Phone"),
			forms.TextInput("country").Label("Country (2 letters)").Required(),
			forms.TextInput("website").Label("Website"),
			forms.TextInput("tax_id").Label("Tax ID"),
			forms.Textarea("address").Label("Address").Required(),
			help(forms.Select("gateway_id").Label("Payment gateway for your customers").OptionsUsing(func(ctx context.Context) []forms.Option {
				fc := filament.FromContext(ctx)
				if fc == nil || m.Billing() == nil {
					return nil
				}
				pt, err := o.PartnerOf(fc)
				if err != nil || pt.Mode() != partners.PartnerBills {
					return nil
				}
				gs, _ := m.Billing().Payments().GatewayConfigs(payment.ForTenant(ctx, pt.TenantID))
				var out []forms.Option
				for _, g := range gs {
					out = append(out, forms.Option{Value: g.ID, Label: payment.Pick(g.Name, g.ID)})
				}
				return out
			}), "Partner-billed resellers: your customers pay your invoices through it."),
		), forms.Section("Tax on your invoices").Description("Partner-billed resellers and distributors: added to the invoices you issue.").
			Columns(3).Schema(taxFields()...))
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(
			infolists.Section("Program").Columns(3).Schema(
				infolists.TextEntry("name").Label("Company").Weight("bold"), infolists.TextEntry("kind_label").Label("Partner type"),
				infolists.TextEntry("status").Label("Status"), infolists.TextEntry("tier_name").Label("Tier"),
				infolists.TextEntry("restricted").Label("Action needed"), infolists.TextEntry("balance_text").Label("Balance"),
			),
			infolists.Section("Onboarding").Schema(infolists.TextEntry("checklist_text").Label("")),
			infolists.Section("Profile").Columns(3).Schema(
				infolists.TextEntry("contact").Label("Contact"), infolists.TextEntry("email").Label("Email"),
				infolists.TextEntry("phone").Label("Phone"), infolists.TextEntry("country").Label("Country"),
				infolists.TextEntry("tax_id").Label("Tax ID"), infolists.TextEntry("address").Label("Address"),
			),
		)
	})
	mine := func(ctx *filament.Context, id string) (*partners.Partner, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, errNoPartner
		}
		if id != "" && id != p.ID {
			return nil, fmt.Errorf("record not found")
		}
		return p, nil
	}
	res.OnUpdate(func(ctx *filament.Context, id string, data map[string]any) error {
		p, err := mine(ctx, id)
		if err != nil {
			return err
		}
		tax, taxSent, err := readTax(data)
		if err != nil {
			return err
		}
		_, err = m.UpdatePartner(ctx.GoContext(), p.ID, actor(ctx.GoContext()), func(p *partners.Partner) error {
			// a partial update: fields not sent keep their value
			for key, dst := range map[string]*string{"contact": &p.Contact, "phone": &p.Phone, "country": &p.Country,
				"website": &p.Website, "tax_id": &p.TaxID, "address": &p.Address} {
				if v, ok := data[key]; ok {
					*dst = str(v)
				}
			}
			if g, ok := data["gateway_id"]; ok && p.Mode() == partners.PartnerBills {
				p.GatewayID = str(g)
			}
			if taxSent {
				p.Tax = tax
			}
			return nil
		})
		if err != nil {
			return pFieldErr("country", err)
		}
		return nil
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, _, _ int, _ map[string]string) ([]*PartnerRow, int, error) {
		p, err := mine(ctx, "")
		if err != nil {
			return nil, 0, nil
		}
		return []*PartnerRow{partnerRow(ctx.GoContext(), m, p, false)}, 1, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*PartnerRow, error) {
		p, err := mine(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		row := partnerRow(ctx.GoContext(), m, p, true)
		row.Duplicates, row.LogText, row.ReviewNote = "", "", "" // staff only
		return row, nil
	})
	return res
}

// MyAgreementRow is an agreement as the partner sees it: rendered for them.
type MyAgreementRow struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	VersionNo int    `json:"version_no"`
	Text      string `json:"text"`
	State     string `json:"state"`
	Due       string `json:"due"`
	Accepted  string `json:"accepted"`
	pending   bool
}

func myAgreements(m *partners.Manager, o AgentOptions, group string) *filament.BaseResource[*MyAgreementRow] {
	rows := func(ctx *filament.Context) ([]*MyAgreementRow, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, nil
		}
		c := ctx.GoContext()
		cur, err := m.CurrentAgreements(c, p)
		if err != nil {
			return nil, err
		}
		pending, err := m.PendingAgreements(c, p.ID)
		if err != nil {
			return nil, err
		}
		acc, err := m.Acceptances(c, p.ID)
		if err != nil {
			return nil, err
		}
		var out []*MyAgreementRow
		for _, a := range cur {
			r := &MyAgreementRow{ID: a.ID, Title: a.Title, VersionNo: a.VersionNo, Text: m.Render(c, a, p), State: "Accepted", Due: day(a.Deadline)}
			for _, x := range pending {
				if x.ID == a.ID {
					r.State, r.pending = "To accept", true
				}
			}
			for _, x := range acc {
				if x.Key == a.Key && r.Accepted == "" {
					r.Accepted = fmt.Sprintf("Version %d on %s by %s", x.VersionNo, day(x.AcceptedAt), payPick(x.UserName, x.UserID))
				}
			}
			out = append(out, r)
		}
		return out, nil
	}
	res := readOnly(filament.NewResource[*MyAgreementRow]("partner-agreements").
		ModelName("Agreement").PluralModelName("Agreements").
		NavigationGroup(group).NavigationIcon("heroicon-document-check").NavigationSort(2).
		RecordID(func(a *MyAgreementRow) string { return a.ID }))
	res.Table(func(t *tables.Table[*MyAgreementRow]) *tables.Table[*MyAgreementRow] {
		return t.Columns(
			tables.TextColumn[*MyAgreementRow]("title").Label("Agreement").Weight("bold"),
			tables.TextColumn[*MyAgreementRow]("version_no").Label("Version"),
			tables.BadgeColumn[*MyAgreementRow]("state").Label("State").Colors(map[string]string{"Accepted": "success", "To accept": "warning"}),
			tables.TextColumn[*MyAgreementRow]("due").Label("Accept by"),
			tables.TextColumn[*MyAgreementRow]("accepted").Label("Accepted"),
		).Actions(
			tables.ViewAction[*MyAgreementRow](),
			tables.Action[*MyAgreementRow]("accept").Label("Accept").Icon("heroicon-check").Color("success").
				Visible(func(a *MyAgreementRow) bool { return a.pending || a.State == "To accept" }).
				RequiresConfirmation().ModalHeading("Accept the agreement").
				ModalDescription("Accept only once you have read it: its text is on its page (View). Accepting records your name, the time and your IP address.").
				Handle(func(ctx context.Context, a *MyAgreementRow, _ map[string]any) error {
					fc := filament.FromContext(ctx)
					if fc == nil {
						return errNoPartner
					}
					p, err := o.PartnerOf(fc)
					if err != nil {
						return errNoPartner
					}
					info := partners.AcceptInfo{UserID: "user", UserName: actor(ctx)}
					if u := fc.User(); u != nil {
						info.UserID = u.GetAuthIdentifier()
					}
					if fc.Context != nil && fc.Request != nil {
						info.IP, info.UserAgent = fc.ClientIP(), fc.Request.UserAgent()
					}
					_, err = m.Accept(ctx, p.ID, a.ID, info)
					return pErr(err)
				}).SuccessMessage("Accepted"),
		)
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(
			infolists.Section("Agreement").Columns(3).Schema(
				infolists.TextEntry("title").Label("Agreement").Weight("bold"), infolists.TextEntry("version_no").Label("Version"),
				infolists.TextEntry("state").Label("State"), infolists.TextEntry("accepted").Label("Accepted"),
			),
			infolists.Section("Text").Schema(infolists.TextEntry("text").Label("")),
		)
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*MyAgreementRow, int, error) {
		list, err := rows(ctx)
		return pageOf(list, page, perPage), len(list), err
	})
	res.OnFind(func(ctx *filament.Context, id string) (*MyAgreementRow, error) {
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

// CodeRow is a referral code as the agent sees it.
type CodeRow struct {
	*partners.Code
	Link  string `json:"link"`
	State string `json:"state"`
}

func myCodes(m *partners.Manager, o AgentOptions, group string) *filament.BaseResource[*CodeRow] {
	row := func(c *partners.Code) *CodeRow {
		r := &CodeRow{Code: c, Link: m.ReferralLink(c.ID), State: "Active"}
		if !c.Active {
			r.State = "Off"
		}
		return r
	}
	res := filament.NewResource[*CodeRow]("referral-codes").
		ModelName("Referral link").PluralModelName("Referral links").
		NavigationGroup(group).NavigationIcon("heroicon-link").NavigationSort(3).
		RecordID(func(c *CodeRow) string { return c.ID }).
		CanEdit(func(*filament.Context, *CodeRow) bool { return false }).
		CanDelete(func(*filament.Context, *CodeRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	toggle := func(active bool) func(ctx context.Context, c *CodeRow, _ map[string]any) error {
		return func(ctx context.Context, c *CodeRow, _ map[string]any) error {
			fc := filament.FromContext(ctx)
			if fc == nil {
				return errNoPartner
			}
			if p, err := o.PartnerOf(fc); err != nil || p.ID != c.PartnerID {
				return errNoPartner
			}
			_, err := m.SetCodeActive(ctx, c.ID, active)
			return pErr(err)
		}
	}
	res.Table(func(t *tables.Table[*CodeRow]) *tables.Table[*CodeRow] {
		return t.Columns(
			tables.TextColumn[*CodeRow]("id").Label("Code").Weight("bold").Copyable(),
			tables.TextColumn[*CodeRow]("link").Label("Share link").Copyable(),
			tables.TextColumn[*CodeRow]("label").Label("Label"),
			tables.TextColumn[*CodeRow]("clicks").Label("Clicks"),
			tables.TextColumn[*CodeRow]("signups").Label("Sign-ups"),
			tables.BadgeColumn[*CodeRow]("state").Label("State").Colors(map[string]string{"Active": "success", "Off": "gray"}),
		).Actions(
			tables.Action[*CodeRow]("off").Label("Turn off").Icon("heroicon-pause").Visible(func(c *CodeRow) bool { return c.Active }).
				Handle(toggle(false)).SuccessMessage("Turned off"),
			tables.Action[*CodeRow]("on").Label("Turn on").Icon("heroicon-play").Visible(func(c *CodeRow) bool { return !c.Active }).
				Handle(toggle(true)).SuccessMessage("Turned on"),
		)
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(forms.Section("New referral link").Columns(2).Schema(
			forms.TextInput("code").Label("Code").HelperText("3–32 lowercase letters, digits and dashes. Blank: one is made for you."),
			forms.TextInput("label").Label("Label").HelperText("Where you use it, e.g. Newsletter"),
		))
	})
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return errNoPartner
		}
		if _, err := m.CreateCode(ctx.GoContext(), p.ID, str(data["code"]), str(data["label"])); err != nil {
			return pFieldErr("code", err)
		}
		return nil
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*CodeRow, int, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, 0, nil
		}
		list, err := m.Codes(ctx.GoContext(), p.ID)
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*CodeRow, len(list))
		for i, c := range list {
			rows[i] = row(c)
		}
		return pageOf(rows, page, perPage), len(rows), nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*CodeRow, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		c, err := m.Code(ctx.GoContext(), id)
		if err != nil || c.PartnerID != p.ID {
			return nil, fmt.Errorf("record not found")
		}
		return row(c), nil
	})
	return res
}

// ReferredRow is a referred customer, with only what the partner may see.
type ReferredRow struct {
	ID       string `json:"id"`
	Customer string `json:"customer"`
	Since    string `json:"since"`
	Until    string `json:"until,omitempty"`
	Source   string `json:"source"`
	Plan     string `json:"plan"`
	Status   string `json:"status"`
}

func referredRow(ctx context.Context, m *partners.Manager, a *partners.Attribution) *ReferredRow {
	r := &ReferredRow{ID: a.ID, Customer: a.CustomerLabel, Since: day(a.StartedAt), Until: day(a.EndedAt), Source: string(a.Source),
		Status: "No subscription"}
	if !a.Live() {
		r.Status = "No longer yours"
		return r
	}
	if b := m.Billing(); b != nil {
		if s, err := b.LiveSubscription(ctx, a.TenantID); err == nil {
			r.Status = statusText(s.Status)
			if pl, err := b.Plan(ctx, s.PlanID); err == nil {
				r.Plan = pl.Name
			}
		}
	}
	return r
}

func statusText(s saas.Status) string {
	switch s {
	case saas.Trialing:
		return "Trial"
	case saas.Active:
		return "Paying"
	case saas.PastDue:
		return "Payment late"
	}
	return string(s)
}

func myCustomers(m *partners.Manager, o AgentOptions, group string) *filament.BaseResource[*ReferredRow] {
	res := readOnly(filament.NewResource[*ReferredRow]("referred-customers").
		ModelName("Customer").PluralModelName("Customers").
		NavigationGroup(group).NavigationIcon("heroicon-users").NavigationSort(4).
		RecordID(func(r *ReferredRow) string { return r.ID }))
	res.Table(func(t *tables.Table[*ReferredRow]) *tables.Table[*ReferredRow] {
		return t.Columns(
			tables.TextColumn[*ReferredRow]("customer").Label("Customer").Weight("bold"),
			tables.TextColumn[*ReferredRow]("plan").Label("Plan"),
			tables.BadgeColumn[*ReferredRow]("status").Label("Status").
				Colors(map[string]string{"Paying": "success", "Trial": "info", "Payment late": "warning", "No longer yours": "gray"}),
			tables.TextColumn[*ReferredRow]("since").Label("Since"),
			tables.TextColumn[*ReferredRow]("source").Label("Via"),
		)
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*ReferredRow, int, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, 0, nil
		}
		list, n, err := m.Attributions(ctx.GoContext(), partners.AttributionQuery{PartnerID: p.ID, Page: page, PerPage: perPage})
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*ReferredRow, len(list))
		for i, a := range list {
			rows[i] = referredRow(ctx.GoContext(), m, a)
		}
		return rows, n, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*ReferredRow, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		a, err := m.Attribution(ctx.GoContext(), id)
		if err != nil || a.PartnerID != p.ID {
			return nil, fmt.Errorf("record not found")
		}
		return referredRow(ctx.GoContext(), m, a), nil
	})
	return res
}

// StatementRow is one line of the partner's statement.
type StatementRow struct {
	ID          string `json:"id"`
	Date        string `json:"date"`
	Description string `json:"description"`
	Amount      string `json:"amount"`
	Balance     string `json:"balance"`
}

func myStatement(m *partners.Manager, o AgentOptions, group string) *filament.BaseResource[*StatementRow] {
	res := readOnly(filament.NewResource[*StatementRow]("partner-statement").
		ModelName("Statement line").PluralModelName("Statement").
		NavigationGroup(group).NavigationIcon("heroicon-document-chart-bar").NavigationSort(8).
		RecordID(func(r *StatementRow) string { return r.ID }))
	res.Table(func(t *tables.Table[*StatementRow]) *tables.Table[*StatementRow] {
		return t.Columns(
			tables.TextColumn[*StatementRow]("date").Label("Date"),
			tables.TextColumn[*StatementRow]("description").Label("Description"),
			tables.TextColumn[*StatementRow]("amount").Label("Amount"),
			tables.TextColumn[*StatementRow]("balance").Label("Balance"),
		)
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*StatementRow, int, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, 0, nil
		}
		c := ctx.GoContext()
		bals, err := m.Balances(c, p.ID)
		if err != nil {
			return nil, 0, err
		}
		now := time.Now()
		var rows []*StatementRow
		for _, b := range bals {
			st, err := m.Statement(c, p.ID, b.Currency, now.AddDate(-1, 0, 0), now.Add(time.Minute))
			if err != nil {
				return nil, 0, err
			}
			for i := len(st.Lines) - 1; i >= 0; i-- {
				l := st.Lines[i]
				rows = append(rows, &StatementRow{ID: l.TxID, Date: day(l.PostedAt), Description: l.Description,
					Amount: payment.FormatMoney(l.Amount, b.Currency), Balance: payment.FormatMoney(l.Balance, b.Currency)})
			}
		}
		return pageOf(rows, page, perPage), len(rows), nil
	})
	return res
}
