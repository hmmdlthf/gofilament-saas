package panels

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/infolists"
	"github.com/golaravel/gofilament/pkg/tables"
	"github.com/golaravel/gofilament/pkg/widgets"
	"github.com/golaravel/golaravel/pkg/payment"
)

// PartnersGroup is the navigation group of the partner program screens.
var PartnersGroup = "Partners"

// PartnerAdminResources are the super admin's partner program screens.
type PartnerAdminResources struct {
	Applications *filament.BaseResource[*PartnerRow]
	Partners     *filament.BaseResource[*PartnerRow]
	Invites      *filament.BaseResource[*InviteRow]
	Tiers        *filament.BaseResource[*TierRow]
	Agreements   *filament.BaseResource[*AgreementRow]
	Acceptances  *filament.BaseResource[*AcceptanceRow]
	Programs     *filament.BaseResource[*ProgramRow] // nil without agents
	Commissions  *filament.BaseResource[*CommissionRow]
	Payouts      *filament.BaseResource[*PayoutRow]
	Settings     *filament.BaseResource[*SettingsRow]
	// PriceLists and Statements are there when resellers or distributors are.
	PriceLists *filament.BaseResource[*PriceListRow]
	Statements *filament.BaseResource[*StatementRowView]
	// Transfers and Access are there with resellers.
	Transfers *filament.BaseResource[*TransferRow]
	Access    *filament.BaseResource[*AccessRow]
	// PayoutBatches are there with agents or resellers.
	PayoutBatches *filament.BaseResource[*PayoutBatchRow]
	Dashboard     *widgets.StatsOverviewWidget
	// Funnel and Attention are the program dashboard's joining funnel
	// (90 days) and Needs attention list.
	Funnel    *widgets.TableWidget
	Attention *widgets.TableWidget
}

// PartnersAdmin adds the partner program screens to the super admin panel:
// the applications queue, partners (with their checklist, tier, balances
// and actions), invitations, tiers, agreements and acceptance records,
// commission programs, commissions, payouts and program settings.
func PartnersAdmin(p *filament.Panel, m *partners.Manager) PartnerAdminResources {
	r := PartnerAdminResources{Applications: applicationsResource(m), Partners: partnersResource(m), Invites: invitesResource(m),
		Tiers: tiersResource(m), Agreements: agreementsResource(m), Acceptances: acceptancesResource(m),
		Commissions: commissionsResource(m, ""), Payouts: payoutsResource(m, ""), Settings: settingsResource(m),
		Dashboard: partnersWidget(m), Funnel: funnelWidget(m), Attention: attentionWidget(m)}
	p.Resource(r.Applications).Resource(r.Partners).Resource(r.Invites).Resource(r.Tiers).Resource(r.Agreements).
		Resource(r.Acceptances)
	if m.Enabled(partners.Agent) {
		r.Programs = programsResource(m)
		p.Resource(r.Programs)
	}
	p.Resource(r.Commissions).Resource(r.Payouts).Resource(r.Settings)
	if m.Enabled(partners.Reseller) || m.Enabled(partners.Distributor) {
		r.PriceLists = priceListsResource(m, PartnersGroup, func(*filament.Context) (string, error) { return "", nil })
		r.Statements = statementsResource(m, "partner-statements", "Partner statements", PartnersGroup, 10,
			func(*filament.Context) (partners.StatementQuery, bool) { return partners.StatementQuery{}, true }, true)
		p.Resource(r.PriceLists).Resource(r.Statements)
	}
	if m.Enabled(partners.Agent) || m.Enabled(partners.Reseller) {
		r.PayoutBatches = payoutBatchesResource(m)
		p.Resource(r.PayoutBatches)
	}
	if m.Enabled(partners.Reseller) {
		r.Transfers, r.Access = transfersResource(m), accessResource(m)
		p.Resource(r.Transfers).Resource(r.Access)
	}
	p.Widgets(r.Dashboard, r.Attention, r.Funnel)
	return r
}

func pErr(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	for _, p := range []string{"partners: invalid: ", "partners: not allowed in this status: ", "partners: not enabled: ",
		"partners: already exists: ", "partners: balance too low: ", "partners: ", "ledger: "} {
		msg = strings.TrimPrefix(msg, p)
	}
	return errors.New(msg)
}

func pFieldErr(field string, err error) error {
	return &forms.ValidationError{Errors: map[string]string{field: pErr(err).Error()}}
}

func day(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(timeLayout)
}

// bp reads "12.5" (percent) as basis points.
func bp(v any) (int, error) {
	s := strings.TrimSuffix(str(v), "%")
	if s == "" {
		return 0, nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f < 0 || f > 100 {
		return 0, errors.New("enter a percentage from 0 to 100")
	}
	return int(math.Round(f * 100)), nil
}

func pctText(bp int) string {
	if bp == 0 {
		return ""
	}
	return strings.TrimSuffix(strings.TrimRight(strings.TrimRight(strconv.FormatFloat(float64(bp)/100, 'f', 2, 64), "0"), "."), ".") + "%"
}

func kindOptions(m *partners.Manager) map[string]string {
	out := map[string]string{}
	for _, k := range m.EnabledKinds() {
		out[string(k)] = k.Label()
	}
	return out
}

// items reads a repeater's value: a list of objects, from JSON or a JSON
// string.
func items(v any) []map[string]any {
	switch x := v.(type) {
	case []map[string]any:
		return x
	case []any:
		var out []map[string]any
		for _, i := range x {
			if m, ok := i.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	case string:
		var out []map[string]any
		_ = json.Unmarshal([]byte(x), &out)
		return out
	}
	return nil
}

// strMap reads a key-value field.
func strMap(v any) map[string]string {
	out := map[string]string{}
	switch x := v.(type) {
	case map[string]any:
		for k, v := range x {
			if k = strings.TrimSpace(k); k != "" {
				out[k] = str(v)
			}
		}
	case map[string]string:
		for k, v := range x {
			out[k] = v
		}
	case string:
		_ = json.Unmarshal([]byte(x), &out)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func dateArg(v any) (time.Time, error) {
	s := str(v)
	if s == "" {
		return time.Time{}, nil
	}
	for _, l := range []string{time.RFC3339, "2006-01-02T15:04", "2006-01-02 15:04:05", timeLayout} {
		if t, err := time.Parse(l, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, errors.New("enter a date, e.g. 2026-03-31")
}

func tierOptions(m *partners.Manager, kind partners.Kind) forms.OptionsFunc {
	return func(ctx context.Context) []forms.Option {
		ts, _ := m.Tiers(ctx, kind)
		var out []forms.Option
		for _, t := range ts {
			label := t.Name
			if kind == "" {
				label = t.Kind.Label() + ": " + t.Name
			}
			out = append(out, forms.Option{Value: t.ID, Label: label})
		}
		return out
	}
}

func programOptions(m *partners.Manager) forms.OptionsFunc {
	return func(ctx context.Context) []forms.Option {
		ps, _ := m.Programs(ctx)
		var out []forms.Option
		for _, p := range ps {
			out = append(out, forms.Option{Value: p.ID, Label: p.Name})
		}
		return out
	}
}

// ---- partners and applications ------------------------------------------------------

// PartnerRow is a partner as the panels show it.
type PartnerRow struct {
	*partners.Partner
	KindLabel     string            `json:"kind_label"`
	TierName      string            `json:"tier_name"`
	Applied       string            `json:"applied"`
	ChecklistText string            `json:"checklist_text"`
	BalanceText   string            `json:"balance_text"`
	Duplicates    string            `json:"duplicates"`
	FieldsText    string            `json:"fields_text"`
	LogText       string            `json:"log_text"`
	TimelineText  string            `json:"timeline_text"`
	PinText       string            `json:"pin_text"`
	Restricted    string            `json:"restricted"`
	VarsData      map[string]string `json:"vars_data,omitempty"`
	CreditData    map[string]string `json:"credit_limit_data,omitempty"`
	TaxName       string            `json:"tax_name"`
	TaxRate       string            `json:"tax_rate"`
	TaxInclusive  bool              `json:"tax_inclusive"`
	// Rates: what the partner earns, and its fixed terms for the form.
	RatesText    string `json:"rates_text"`
	VarsWarning  string `json:"vars_warning"`
	TermsFixed   bool   `json:"terms_fixed"`
	TermsSetup   string `json:"terms_setup_rate_pct"`
	TermsMonthly string `json:"terms_monthly_rate_pct"`
	// The invitation's offer, what approval changed, and how long an
	// application has waited.
	OfferText    string `json:"offer_text"`
	OfferNote    string `json:"offer_note"`
	ChangesText  string `json:"offer_changes_text"`
	Waiting      string `json:"waiting"`
	RejectShared string `json:"reject_shared_text"`
	// ProposalText: a change of terms waiting for the partner to sign.
	ProposalText string `json:"proposal_text"`
}

// saveTerms applies the Rates section of the partner form, when sent.
func saveTerms(ctx context.Context, m *partners.Manager, id string, data map[string]any) error {
	v, ok := data["terms_fixed"]
	if !ok {
		return nil
	}
	p, err := m.Partner(ctx, id)
	if err != nil {
		return err
	}
	if !truthy(v) {
		if p.Terms == nil {
			return nil
		}
		_, err = m.SetTerms(ctx, id, nil, actor(ctx))
		return pErr(err)
	}
	setup, err := bp(data["terms_setup_rate_pct"])
	if err != nil {
		return pFieldErr("terms_setup_rate_pct", err)
	}
	monthly, err := bp(data["terms_monthly_rate_pct"])
	if err != nil {
		return pFieldErr("terms_monthly_rate_pct", err)
	}
	t := &partners.Terms{SetupRate: setup, MonthlyRate: monthly}
	if c := p.Terms; c != nil {
		if c.SetupRate == setup && c.MonthlyRate == monthly {
			return nil
		}
		t.Duration, t.Months = c.Duration, c.Months
	}
	if _, err := m.SetTerms(ctx, id, t, actor(ctx)); err != nil {
		return pFieldErr("terms_setup_rate_pct", err)
	}
	return nil
}

// ratesText says what a partner earns: "Fixed: 35% setup, 18% monthly".
func ratesText(ctx context.Context, m *partners.Manager, p *partners.Partner) string {
	r, err := m.RatesAt(ctx, p, "", time.Now())
	if err != nil {
		return "No commission rule covers its plans"
	}
	label := map[string]string{partners.SourceFixed: "Fixed", partners.SourceRule: "Program", partners.SourceTier: "Tier"}[r.Source]
	if r.Flat {
		return label + ": " + payment.FormatMoney(r.MonthlyAmount, r.Currency) + " monthly, " +
			payment.FormatMoney(r.SetupAmount, r.Currency) + " on a setup fee"
	}
	return label + ": " + pct0(r.Setup) + " setup, " + pct0(r.Monthly) + " monthly"
}

func partnerRow(ctx context.Context, m *partners.Manager, p *partners.Partner, detail bool) *PartnerRow {
	row := &PartnerRow{Partner: p, KindLabel: p.Kind.Label(), Applied: day(p.AppliedAt), VarsData: p.Vars}
	row.TaxName, row.TaxRate, row.TaxInclusive = taxData(p.Tax)
	if len(p.CreditLimit) > 0 {
		row.CreditData = map[string]string{}
		for k, v := range p.CreditLimit {
			row.CreditData[k] = strconv.FormatInt(v, 10)
		}
	}
	if t, err := m.Tier(ctx, p.TierID); err == nil {
		row.TierName = t.Name
	}
	if p.Terms != nil {
		row.TermsFixed = true
		row.TermsSetup = strings.TrimSuffix(pct0(p.Terms.SetupRate), "%")
		row.TermsMonthly = strings.TrimSuffix(pct0(p.Terms.MonthlyRate), "%")
	}
	if p.Status == partners.Applied || p.Status == partners.UnderReview {
		days := int(m.Now().Sub(p.AppliedAt).Hours() / 24)
		row.Waiting = map[bool]string{true: "today", false: strconv.Itoa(days) + " days"}[days < 1]
		if days == 1 {
			row.Waiting = "1 day"
		}
	}
	if p.InviteID != "" {
		if inv, err := m.InviteByID(ctx, p.InviteID); err == nil {
			row.OfferText = m.OfferText(ctx, p.Kind, inv.Offer)
			if inv.Offer != nil {
				row.OfferNote = inv.Offer.Note
			}
		}
	}
	row.ChangesText = strings.Join(p.OfferChanges, "\n")
	if p.Proposal != nil {
		row.ProposalText = m.OfferText(ctx, p.Kind, &partners.Offer{TierID: p.TierID, Terms: p.Proposal.Terms,
			BillingMode: p.Proposal.BillingMode, ProgramID: p.ProgramID}) + " Waiting for the partner to accept, by " + day(p.Proposal.Deadline) + "."
	}
	if p.Status == partners.Rejected {
		row.RejectShared = map[bool]string{true: "Told the applicant", false: "Not shown to the applicant"}[p.RejectShared]
	}
	if p.Pin != nil {
		row.PinText = "Pinned: " + p.Pin.Reason
		if !p.Pin.Until.IsZero() {
			row.PinText += " (until " + day(p.Pin.Until) + ")"
		}
	}
	if !detail {
		return row
	}
	if steps, err := m.Checklist(ctx, p.ID); err == nil {
		var lines []string
		for _, s := range steps {
			mark := "☐"
			if s.Done {
				mark = "☑"
			}
			l := mark + " " + s.Label
			if !s.Required {
				l += " (optional)"
			}
			if !s.Done && s.Hint != "" {
				l += " — " + s.Hint
			}
			lines = append(lines, l)
		}
		row.ChecklistText = strings.Join(lines, "\n")
	}
	if bals, err := m.Balances(ctx, p.ID); err == nil {
		var parts []string
		for _, b := range bals {
			parts = append(parts, fmt.Sprintf("%s owed, %s on hold", payment.FormatMoney(b.Payable, b.Currency),
				payment.FormatMoney(b.Pending, b.Currency)))
		}
		if pre, err := m.PrepaidBalances(ctx, p.ID); err == nil && len(pre) > 0 {
			parts = append(parts, "Prepaid: "+moneyList(pre))
		}
		row.BalanceText = strings.Join(parts, "\n")
	}
	if dups, err := m.Duplicates(ctx, p.ID); err == nil {
		var parts []string
		for _, d := range dups {
			parts = append(parts, fmt.Sprintf("%s <%s> (%s): %s", d.Partner.Name, d.Partner.Email, d.Partner.Status, d.Reason))
		}
		row.Duplicates = strings.Join(parts, "\n")
	}
	keys := make([]string, 0, len(p.Fields))
	for k := range p.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var fl []string
	for _, k := range keys {
		fl = append(fl, k+": "+p.Fields[k])
	}
	row.FieldsText = strings.Join(fl, "\n")
	var ll []string
	for i := len(p.Log) - 1; i >= 0 && len(ll) < 30; i-- {
		l := p.Log[i]
		line := l.At.Format("2006-01-02 15:04") + "  " + l.Text
		if l.By != "" {
			line += " — " + l.By
		}
		ll = append(ll, line)
	}
	row.LogText = strings.Join(ll, "\n")
	if tl, err := m.Timeline(ctx, p.ID); err == nil {
		var lines []string
		for _, x := range tl {
			line := x.At.Format("2006-01-02 15:04") + "  " + x.Text
			if x.By != "" {
				line += " — " + x.By
			}
			lines = append(lines, line)
		}
		row.TimelineText = strings.Join(lines, "\n")
	}
	row.Restricted, _ = m.Restricted(ctx, p.ID)
	if p.Kind == partners.Agent || p.Mode() == partners.PlatformBills {
		row.RatesText = ratesText(ctx, m, p)
	}
	row.VarsWarning = strings.Join(m.VarsMismatch(ctx, p), "\n")
	return row
}

var partnerStatusColors = map[string]string{"applied": "info", "under_review": "warning", "rejected": "danger",
	"onboarding": "warning", "active": "success", "suspended": "danger", "terminated": "gray"}

func partnerColumns(t *tables.Table[*PartnerRow], extra ...tables.ColumnRenderer[*PartnerRow]) *tables.Table[*PartnerRow] {
	return t.Columns(append([]tables.ColumnRenderer[*PartnerRow]{
		tables.TextColumn[*PartnerRow]("name").Label("Partner").Weight("bold").Searchable(),
		tables.TextColumn[*PartnerRow]("kind_label").Label("Kind"),
		tables.TextColumn[*PartnerRow]("email").Label("Email").Copyable(),
		tables.TextColumn[*PartnerRow]("country").Label("Country"),
		tables.TextColumn[*PartnerRow]("tier_name").Label("Tier"),
		tables.BadgeColumn[*PartnerRow]("status").Label("Status").Colors(partnerStatusColors),
		tables.TextColumn[*PartnerRow]("applied").Label("Applied"),
	}, extra...)...)
}

func partnerInfolist(i *infolists.Infolist) *infolists.Infolist {
	return i.Schema(
		infolists.Section("Partner").Columns(3).Schema(
			infolists.TextEntry("name").Label("Company").Weight("bold"),
			infolists.TextEntry("kind_label").Label("Kind"),
			infolists.TextEntry("status").Label("Status"),
			infolists.TextEntry("contact").Label("Contact"),
			infolists.TextEntry("email").Label("Email").Copyable(),
			infolists.TextEntry("phone").Label("Phone"),
			infolists.TextEntry("country").Label("Country"),
			infolists.TextEntry("website").Label("Website"),
			infolists.TextEntry("tax_id").Label("Tax ID"),
			infolists.TextEntry("address").Label("Address"),
			infolists.TextEntry("tenant_id").Label("Tenant"),
			infolists.TextEntry("id").Label("Partner ID").Copyable(),
		),
		infolists.Section("Application").Columns(2).Schema(
			infolists.TextEntry("fields_text").Label("Answers"),
			infolists.TextEntry("duplicates").Label("Possible duplicates"),
			infolists.TextEntry("offer_text").Label("Invited with this offer"),
			infolists.TextEntry("offer_note").Label("Note in the invitation"),
			infolists.TextEntry("offer_changes_text").Label("Approved with these changes"),
			infolists.TextEntry("waiting").Label("Waiting"),
			infolists.TextEntry("reject_reason").Label("Rejected because"),
			infolists.TextEntry("reject_shared_text").Label("Reason"),
			infolists.TextEntry("review_note").Label("Review note"),
		),
		infolists.Section("Program").Columns(3).Schema(
			infolists.TextEntry("tier_name").Label("Tier"),
			infolists.TextEntry("rates_text").Label("Rates"),
			infolists.TextEntry("proposal_text").Label("Proposed change"),
			infolists.TextEntry("vars_warning").Label("Agreement check"),
			infolists.TextEntry("pin_text").Label("Tier pin"),
			infolists.TextEntry("restricted").Label("Restricted"),
			infolists.TextEntry("checklist_text").Label("Onboarding"),
			infolists.TextEntry("balance_text").Label("Balance"),
			infolists.TextEntry("payout_account_id").Label("Payout account"),
		),
		infolists.Section("Timeline").Schema(infolists.TextEntry("timeline_text").Label("")),
		infolists.Section("History").Schema(infolists.TextEntry("log_text").Label("")),
	)
}

func applicationsResource(m *partners.Manager) *filament.BaseResource[*PartnerRow] {
	res := filament.NewResource[*PartnerRow]("partner-applications").
		ModelName("Application").PluralModelName("Applications").
		NavigationGroup(PartnersGroup).NavigationIcon("heroicon-inbox-arrow-down").NavigationSort(1).
		RecordID(func(p *PartnerRow) string { return p.ID }).
		NavigationBadge(func(ctx *filament.Context) string {
			_, n, _ := m.Partners(ctx.GoContext(), partners.PartnerQuery{Statuses: []partners.Status{partners.Applied, partners.UnderReview}, PerPage: 1})
			if n == 0 {
				return ""
			}
			return strconv.Itoa(n)
		}).
		CanCreate(func(*filament.Context) bool { return false }).
		CanEdit(func(*filament.Context, *PartnerRow) bool { return false }).
		CanDelete(func(*filament.Context, *PartnerRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*PartnerRow]) *tables.Table[*PartnerRow] {
		return partnerColumns(t, tables.TextColumn[*PartnerRow]("waiting").Label("Waiting")).
			Filters(tables.SelectFilter("kind").Label("Kind").Options(kindOptions(m))).Actions(
			tables.ViewAction[*PartnerRow](),
			tables.Action[*PartnerRow]("review").Label("Start review").Icon("heroicon-eye").
				Visible(func(p *PartnerRow) bool { return p.Status == partners.Applied }).
				Handle(func(ctx context.Context, p *PartnerRow, _ map[string]any) error {
					_, err := m.StartReview(ctx, p.ID, actor(ctx))
					return pErr(err)
				}).SuccessMessage("Under review"),
			tables.Action[*PartnerRow]("approve").Label("Approve").Icon("heroicon-check").Color("success").
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(append(offerFields(m, true), forms.Textarea("note").Label("Review note (staff only)"))...)
				}).
				Handle(func(ctx context.Context, p *PartnerRow, data map[string]any) error {
					// blank fields keep the invitation's offer
					var base *partners.Offer
					if p.InviteID != "" {
						if inv, err := m.InviteByID(ctx, p.InviteID); err == nil {
							base = inv.Offer
						}
					}
					note := str(data["note"])
					delete(data, "note")
					o, err := offerFrom(data, base)
					if err != nil {
						return err
					}
					req := partners.ApproveRequest{TierID: o.TierID, ProgramID: o.ProgramID, BillingMode: o.BillingMode,
						TermsKind: "tier", Terms: o.Terms, Note: note, By: actor(ctx)}
					if o.Terms != nil {
						req.TermsKind = "fixed"
					}
					_, err = m.Approve(ctx, p.ID, req)
					return pErr(err)
				}).SuccessMessage("Approved: onboarding started"),
			tables.Action[*PartnerRow]("reject").Label("Reject").Icon("heroicon-x-mark").Color("danger").
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(forms.Textarea("reason").Label("Reason").Required(),
						forms.Toggle("share").Label("Show the reason to the applicant").Default(true))
				}).
				Handle(func(ctx context.Context, p *PartnerRow, data map[string]any) error {
					_, err := m.RejectWith(ctx, p.ID, partners.RejectRequest{Reason: str(data["reason"]), Share: truthy(data["share"]), By: actor(ctx)})
					return pErr(err)
				}).SuccessMessage("Rejected"),
		)
	})
	res.Infolist(partnerInfolist)
	res.OnList(func(ctx *filament.Context, search, _, _ string, page, perPage int, filters map[string]string) ([]*PartnerRow, int, error) {
		list, n, err := m.Partners(ctx.GoContext(), partners.PartnerQuery{Kind: partners.Kind(filters["kind"]), Search: search,
			Statuses: []partners.Status{partners.Applied, partners.UnderReview}, Oldest: true, Page: page, PerPage: perPage})
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*PartnerRow, len(list))
		for i, p := range list {
			rows[i] = partnerRow(ctx.GoContext(), m, p, false)
		}
		return rows, n, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*PartnerRow, error) {
		p, err := m.Partner(ctx.GoContext(), id)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		return partnerRow(ctx.GoContext(), m, p, true), nil
	})
	return res
}

var billingModes = map[string]string{string(partners.PlatformBills): "We bill the customer; the reseller earns margin",
	string(partners.PartnerBills): "The reseller buys at its cost and bills its customers",
	string(partners.PartnerPrice): "The reseller sets its prices; we bill, keep wholesale and pay it the rest"}

var managedStatuses = []partners.Status{partners.Onboarding, partners.Active, partners.Suspended, partners.Terminated, partners.Rejected}

func partnersResource(m *partners.Manager) *filament.BaseResource[*PartnerRow] {
	res := filament.NewResource[*PartnerRow]("partners").
		ModelName("Partner").PluralModelName("Partners").
		NavigationGroup(PartnersGroup).NavigationIcon("heroicon-building-office-2").NavigationSort(2).
		RecordID(func(p *PartnerRow) string { return p.ID }).
		CanCreate(func(*filament.Context) bool { return false }).
		CanDelete(func(*filament.Context, *PartnerRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	live := func(p *PartnerRow) bool { return p.Status.Live() }
	res.Table(func(t *tables.Table[*PartnerRow]) *tables.Table[*PartnerRow] {
		statuses := map[string]string{}
		for _, s := range managedStatuses {
			statuses[string(s)] = string(s)
		}
		return partnerColumns(t).Filters(
			tables.SelectFilter("kind").Label("Kind").Options(kindOptions(m)),
			tables.SelectFilter("status").Label("Status").Options(statuses),
		).Actions(append([]*tables.TableAction[*PartnerRow]{
			tables.ViewAction[*PartnerRow](), tables.EditAction[*PartnerRow](),
			tables.Action[*PartnerRow]("step").Label("Mark a step").Icon("heroicon-check-circle").Visible(live).
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(
						forms.Select("step").Label("Step").Required().Options(map[string]string{
							partners.StepPayoutAccount: "Payout account (manual bank details approved)",
							partners.StepBilling:       "Billing setup", partners.StepGateway: "Own payment gateway",
							partners.StepTraining: "Training / certification", partners.StepFirstCustomer: "First customer"}),
						forms.Select("done").Label("State").Default("1").Options(map[string]string{"1": "Done", "0": "Not done"}),
					)
				}).
				Handle(func(ctx context.Context, p *PartnerRow, data map[string]any) error {
					_, err := m.CompleteStep(ctx, p.ID, str(data["step"]), str(data["done"]) != "0", actor(ctx))
					return pErr(err)
				}).SuccessMessage("Checklist updated"),
			tables.Action[*PartnerRow]("withdraw_terms").Label("Withdraw proposed terms").Icon("heroicon-arrow-uturn-left").
				Visible(func(p *PartnerRow) bool { return p.Proposal != nil }).RequiresConfirmation().
				Handle(func(ctx context.Context, p *PartnerRow, _ map[string]any) error {
					_, err := m.WithdrawProposal(ctx, p.ID, actor(ctx))
					return pErr(err)
				}).SuccessMessage("Proposed terms withdrawn"),
			tables.Action[*PartnerRow]("pin").Label("Pin tier").Icon("heroicon-star").Visible(live).
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(
						forms.Select("tier_id").Label("Tier").Required().OptionsUsing(tierOptions(m, "")),
						forms.Textarea("reason").Label("Reason").Required(),
						forms.DatePicker("until").Label("Until (blank: until removed)"),
					)
				}).
				Handle(func(ctx context.Context, p *PartnerRow, data map[string]any) error {
					until, err := dateArg(data["until"])
					if err != nil {
						return pFieldErr("until", err)
					}
					_, err = m.PinTier(ctx, p.ID, str(data["tier_id"]), str(data["reason"]), until, actor(ctx))
					return pErr(err)
				}).SuccessMessage("Tier pinned"),
			tables.Action[*PartnerRow]("unpin").Label("Remove pin").Icon("heroicon-star").
				Visible(func(p *PartnerRow) bool { return p.Pin != nil }).
				Handle(func(ctx context.Context, p *PartnerRow, _ map[string]any) error {
					_, err := m.Unpin(ctx, p.ID, actor(ctx))
					return pErr(err)
				}).SuccessMessage("Pin removed"),
			tables.Action[*PartnerRow]("evaluate").Label("Review tier").Icon("heroicon-arrow-trending-up").Visible(live).
				Handle(func(ctx context.Context, p *PartnerRow, _ map[string]any) error {
					_, err := m.Evaluate(ctx, p.ID)
					return pErr(err)
				}).SuccessMessage("Tier reviewed"),
			tables.Action[*PartnerRow]("payout").Label("Record payout").Icon("heroicon-banknotes").
				Visible(func(p *PartnerRow) bool { return p.Status != partners.Rejected }).
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(
						forms.TextInput("amount").Label("Amount").Required().HelperText("e.g. 150.00, at most what is owed"),
						forms.TextInput("currency").Label("Currency").Required().Default("USD"),
						forms.Select("method").Label("Paid by").Default("bank_transfer").
							Options(map[string]string{"bank_transfer": "Bank transfer", "cheque": "Cheque", "cash": "Cash", "other": "Other"}),
						forms.TextInput("reference").Label("Reference"),
						forms.Textarea("note").Label("Note"),
					)
				}).
				Handle(func(ctx context.Context, p *PartnerRow, data map[string]any) error {
					cur := strings.ToUpper(str(data["currency"]))
					amount, err := payment.ParseDecimal(str(data["amount"]), cur)
					if err != nil {
						return pFieldErr("amount", errors.New("enter an amount, e.g. 150.00"))
					}
					_, err = m.RecordPayout(ctx, partners.PayoutRequest{PartnerID: p.ID, Amount: amount, Currency: cur,
						Method: str(data["method"]), Reference: str(data["reference"]), Note: str(data["note"]), By: actor(ctx)})
					return pErr(err)
				}).SuccessMessage("Payout recorded"),
			tables.Action[*PartnerRow]("topup").Label("Record top-up").Icon("heroicon-plus-circle").
				Visible(func(p *PartnerRow) bool { return p.Kind != partners.Agent }).
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(
						forms.TextInput("amount").Label("Amount received").Required(),
						forms.TextInput("currency").Label("Currency").Required().Default("USD"),
						forms.TextInput("reference").Label("Transfer reference").Required(),
					)
				}).
				Handle(func(ctx context.Context, p *PartnerRow, data map[string]any) error {
					cur := strings.ToUpper(str(data["currency"]))
					amount, err := payment.ParseDecimal(str(data["amount"]), cur)
					if err != nil || amount <= 0 {
						return pFieldErr("amount", errors.New("enter an amount"))
					}
					return pErr(m.RecordTopUp(ctx, p.ID, amount, cur, str(data["reference"]), actor(ctx)))
				}).SuccessMessage("Added to the prepaid balance"),
			moveAllAction(m),
			tables.Action[*PartnerRow]("direct").Label("Move customers to direct billing").Icon("heroicon-arrow-right-circle").Color("danger").
				Visible(func(p *PartnerRow) bool { return p.Kind == partners.Reseller }).
				RequiresConfirmation().
				ModalDescription("We bill its customers ourselves from their next renewal, and it stops being their partner.").
				Handle(func(ctx context.Context, p *PartnerRow, _ map[string]any) error {
					_, err := m.MoveToDirect(ctx, p.ID, "", actor(ctx))
					return pErr(err)
				}).SuccessMessage("Customers moved to direct billing"),
			tables.Action[*PartnerRow]("suspend").Label("Suspend").Icon("heroicon-pause").Color("danger").Visible(live).
				Form(func(f *forms.Form) *forms.Form { return f.Schema(forms.Textarea("reason").Label("Reason").Required()) }).
				Handle(func(ctx context.Context, p *PartnerRow, data map[string]any) error {
					_, err := m.Suspend(ctx, p.ID, str(data["reason"]), actor(ctx))
					return pErr(err)
				}).SuccessMessage("Suspended"),
			tables.Action[*PartnerRow]("reactivate").Label("Reactivate").Icon("heroicon-play").
				Visible(func(p *PartnerRow) bool { return p.Status == partners.Suspended }).
				Handle(func(ctx context.Context, p *PartnerRow, _ map[string]any) error {
					_, err := m.Reactivate(ctx, p.ID, actor(ctx))
					return pErr(err)
				}).SuccessMessage("Reactivated"),
			tables.Action[*PartnerRow]("terminate").Label("Terminate").Icon("heroicon-no-symbol").Color("danger").
				Visible(func(p *PartnerRow) bool { return p.Status.Live() || p.Status == partners.Suspended }).
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(help(forms.Textarea("reason").Label("Reason").Required(), "Its customers stop earning it commission. What it is owed stays owed."))
				}).
				Handle(func(ctx context.Context, p *PartnerRow, data map[string]any) error {
					_, err := m.Terminate(ctx, p.ID, str(data["reason"]), actor(ctx))
					return pErr(err)
				}).SuccessMessage("Terminated"),
		}, brandActions(m)...)...)
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(
			forms.Section("Company").Columns(2).Schema(
				forms.TextInput("name").Label("Company").Required(),
				forms.TextInput("contact").Label("Contact"),
				forms.TextInput("email").Label("Email").Email().Required(),
				forms.TextInput("phone").Label("Phone"),
				forms.TextInput("country").Label("Country (2 letters)"),
				forms.TextInput("website").Label("Website"),
				forms.TextInput("tax_id").Label("Tax ID"),
				forms.Textarea("address").Label("Address"),
			),
			forms.Section("Program").Columns(2).Schema(
				forms.TextInput("tenant_id").Label("Partner org tenant").HelperText("The tenant its partner or agent panel opens."),
				forms.TextInput("payout_account_id").Label("Payout account ID").HelperText("A payout account from Payments."),
				forms.Select("program_id").Label("Commission program (agents)").OptionsUsing(programOptions(m)),
				forms.Select("billing_mode").Label("Billing (resellers)").Options(billingModes),
				forms.Select("parent_id").Label("Buys from distributor").OptionsUsing(func(ctx context.Context) []forms.Option {
					list, _, _ := m.Partners(ctx, partners.PartnerQuery{Kind: partners.Distributor})
					var out []forms.Option
					for _, d := range list {
						out = append(out, forms.Option{Value: d.ID, Label: d.Name})
					}
					return out
				}),
				forms.Select("pay_by").Label("Pays statements").Options(payByLabels),
				help(forms.KeyValue("credit_limit_data").Label("Credit limit"),
					"Currency → amount in cents, e.g. USD → 500000. Blank: the tier's limit."),
				help(forms.KeyValue("vars_data").Label("Agreement variables"), "Negotiated terms for this partner, e.g. commission.rate → 30%. Publish custom terms to use them."),
			),
			forms.Section("Rates").Description("Fixed rates replace the tier's and the program's, and don't change with the tier. A partner that has signed an agreement is asked to accept the new rates (and is restricted if it hasn't by the deadline); they apply to invoices issued after it accepts. Otherwise they apply at once.").Columns(3).Schema(
				forms.Toggle("terms_fixed").Label("Fixed rates"),
				forms.TextInput("terms_setup_rate_pct").Label("Setup fee rate (%)"),
				forms.TextInput("terms_monthly_rate_pct").Label("Monthly rate (%)"),
			),
			forms.Section("Tax on its own invoices").Description("Partner-billed resellers and distributors.").Columns(3).Schema(taxFields()...),
		)
	})
	res.Infolist(partnerInfolist)
	res.OnUpdate(func(ctx *filament.Context, id string, data map[string]any) error {
		tax, taxSent, err := readTax(data)
		if err != nil {
			return err
		}
		if pb := partners.PayBy(str(data["pay_by"])); pb != "" {
			if p, err := m.Partner(ctx.GoContext(), id); err == nil && p.Paying() != pb {
				if _, err := m.SetPayBy(ctx.GoContext(), id, pb, actor(ctx.GoContext())); err != nil {
					return pFieldErr("pay_by", err)
				}
			}
		}
		_, err = m.UpdatePartner(ctx.GoContext(), id, actor(ctx.GoContext()), func(p *partners.Partner) error {
			// a partial update: fields not sent keep their value
			set := func(dst *string, key string) {
				if v, ok := data[key]; ok {
					*dst = str(v)
				}
			}
			set(&p.Name, "name")
			set(&p.Contact, "contact")
			set(&p.Email, "email")
			set(&p.Phone, "phone")
			set(&p.Country, "country")
			set(&p.Website, "website")
			set(&p.TaxID, "tax_id")
			set(&p.Address, "address")
			set(&p.TenantID, "tenant_id")
			set(&p.PayoutAccountID, "payout_account_id")
			set(&p.ProgramID, "program_id")
			if v, ok := data["vars_data"]; ok {
				p.Vars = strMap(v)
			}
			if p.Kind == partners.Reseller {
				set(&p.ParentID, "parent_id")
			}
			if taxSent {
				p.Tax = tax
			}
			raw, ok := data["credit_limit_data"]
			if !ok {
				return nil
			}
			p.CreditLimit = nil
			for cur, v := range strMap(raw) {
				n, err := strconv.ParseInt(v, 10, 64)
				if err != nil || n < 0 {
					return errors.New("credit limits are amounts in cents")
				}
				if p.CreditLimit == nil {
					p.CreditLimit = map[string]int64{}
				}
				p.CreditLimit[strings.ToUpper(cur)] = n
			}
			return nil
		})
		if err != nil {
			return pFieldErr("tenant_id", err)
		}
		if err := saveTerms(ctx.GoContext(), m, id, data); err != nil {
			return err
		}
		if mode := partners.BillingMode(str(data["billing_mode"])); mode != "" {
			if p, err := m.Partner(ctx.GoContext(), id); err == nil && p.Kind != partners.Agent && p.Mode() != mode {
				if _, err := m.SetBillingMode(ctx.GoContext(), id, mode, actor(ctx.GoContext())); err != nil {
					return pFieldErr("billing_mode", err)
				}
			}
		}
		return nil
	})
	res.OnList(func(ctx *filament.Context, search, _, _ string, page, perPage int, filters map[string]string) ([]*PartnerRow, int, error) {
		q := partners.PartnerQuery{Kind: partners.Kind(filters["kind"]), Search: search, Page: page, PerPage: perPage, Statuses: managedStatuses}
		if s := filters["status"]; s != "" {
			q.Statuses, q.Status = nil, partners.Status(s)
		}
		list, n, err := m.Partners(ctx.GoContext(), q)
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*PartnerRow, len(list))
		for i, p := range list {
			rows[i] = partnerRow(ctx.GoContext(), m, p, false)
		}
		return rows, n, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*PartnerRow, error) {
		p, err := m.Partner(ctx.GoContext(), id)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		return partnerRow(ctx.GoContext(), m, p, true), nil
	})
	return res
}

// ---- invitations ----------------------------------------------------------------------

// InviteRow is an invitation as the panel shows it.
type InviteRow struct {
	*partners.Invite
	KindLabel string `json:"kind_label"`
	Link      string `json:"link"`
	State     string `json:"state"`
	OfferText string `json:"offer_text"`
	Note      string `json:"note"`
	Expires   string `json:"expires"`
	Sent      string `json:"sent"`
}

// offerFields are the offer's form fields (invitation and approval). With
// asOffered, blank fields mean "as the invitation offered".
func offerFields(m *partners.Manager, asOffered bool) []forms.Component {
	terms := map[string]string{"tier": "Tier terms (move with the tier)", "fixed": "Fixed rates"}
	blank := ""
	if asOffered {
		terms[""] = "As offered"
		blank = " Blank: as offered."
	}
	termsSel := forms.Select("terms").Label("Terms").Options(terms)
	if !asOffered {
		termsSel = termsSel.Default("tier")
	}
	return []forms.Component{
		termsSel,
		help(forms.Select("tier_id").Label("Tier"), "Blank: the kind's lowest tier."+blank).OptionsUsing(tierOptions(m, "")),
		forms.TextInput("setup_rate_pct").Label("Setup fee rate (%)").HelperText("Fixed rates only." + blank),
		forms.TextInput("monthly_rate_pct").Label("Monthly rate (%)").HelperText("Fixed rates only." + blank),
		help(forms.Select("billing_mode").Label("Billing (resellers)").Options(billingModes), "Blank: we bill the customer."+blank),
		help(forms.Select("program_id").Label("Commission program (agents)"), "Blank: the default program."+blank).
			OptionsUsing(programOptions(m)),
	}
}

// offerFrom reads the offer fields. base is what blank fields keep (the
// invitation's offer when approving), nil for none.
func offerFrom(data map[string]any, base *partners.Offer) (*partners.Offer, error) {
	o := partners.Offer{}
	if base != nil {
		o = *base
	}
	if v := str(data["tier_id"]); v != "" {
		o.TierID = v
	}
	if v := str(data["billing_mode"]); v != "" {
		o.BillingMode = partners.BillingMode(v)
	}
	if v := str(data["program_id"]); v != "" {
		o.ProgramID = v
	}
	if v, ok := data["note"]; ok {
		o.Note = str(v)
	}
	switch str(data["terms"]) {
	case "tier":
		o.Terms = nil
	case "fixed":
		t := &partners.Terms{}
		if o.Terms != nil {
			*t = *o.Terms
		}
		if v := str(data["setup_rate_pct"]); v != "" || o.Terms == nil {
			r, err := bp(v)
			if err != nil {
				return nil, pFieldErr("setup_rate_pct", err)
			}
			t.SetupRate = r
		}
		if v := str(data["monthly_rate_pct"]); v != "" || o.Terms == nil {
			r, err := bp(v)
			if err != nil {
				return nil, pFieldErr("monthly_rate_pct", err)
			}
			t.MonthlyRate = r
		}
		o.Terms = t
	}
	return &o, nil
}

var inviteStateColors = map[string]string{"Sent": "info", "Applied": "warning", "Approved": "success", "Rejected": "danger",
	"Expired": "gray", "Canceled": "gray"}

func invitesResource(m *partners.Manager) *filament.BaseResource[*InviteRow] {
	row := func(ctx context.Context, i *partners.Invite) *InviteRow {
		r := &InviteRow{Invite: i, KindLabel: i.Kind.Label(), Link: m.InviteLink(i), State: m.InviteState(ctx, i).Label(),
			OfferText: m.OfferText(ctx, i.Kind, i.Offer), Expires: day(i.ExpiresAt), Sent: day(i.CreatedAt)}
		if i.Offer != nil {
			r.Note = i.Offer.Note
		}
		if !i.ResentAt.IsZero() {
			r.Sent = day(i.ResentAt) + fmt.Sprintf(" (sent %d times)", i.Sends)
		}
		return r
	}
	open := func(i *InviteRow) bool { return i.State == "Sent" || i.State == "Expired" }
	res := filament.NewResource[*InviteRow]("partner-invites").
		ModelName("Invitation").PluralModelName("Invitations").
		NavigationGroup(PartnersGroup).NavigationIcon("heroicon-envelope").NavigationSort(3).
		RecordID(func(i *InviteRow) string { return i.ID }).
		CanEdit(func(*filament.Context, *InviteRow) bool { return false }).
		CanDelete(func(*filament.Context, *InviteRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*InviteRow]) *tables.Table[*InviteRow] {
		return t.Columns(
			tables.TextColumn[*InviteRow]("email").Label("Email").Weight("bold").Searchable(),
			tables.TextColumn[*InviteRow]("kind_label").Label("Kind"),
			tables.TextColumn[*InviteRow]("offer_text").Label("Offer"),
			tables.TextColumn[*InviteRow]("by").Label("Sent by"),
			tables.TextColumn[*InviteRow]("sent").Label("Sent"),
			tables.BadgeColumn[*InviteRow]("state").Label("State").Colors(inviteStateColors),
		).Actions(tables.ViewAction[*InviteRow](),
			tables.Action[*InviteRow]("resend").Label("Resend").Icon("heroicon-paper-airplane").Visible(open).
				Handle(func(ctx context.Context, i *InviteRow, _ map[string]any) error {
					_, _, err := m.ResendInvite(ctx, i.ID, actor(ctx))
					return pErr(err)
				}).SuccessMessage("Sent again: the link works for another two weeks"),
			tables.Action[*InviteRow]("cancel").Label("Cancel").Icon("heroicon-x-mark").Color("danger").RequiresConfirmation().
				Visible(open).
				Handle(func(ctx context.Context, i *InviteRow, _ map[string]any) error {
					_, err := m.CancelInvite(ctx, i.ID, actor(ctx))
					return pErr(err)
				}).SuccessMessage("Canceled: the link no longer works"))
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(forms.Section("Invite a partner").Columns(2).Schema(
			forms.Select("kind").Label("Kind").Required().Options(kindOptions(m)),
			forms.TextInput("email").Label("Email").Email().Required(),
			forms.TextInput("name").Label("Company"),
		).Description("The invitation is emailed with the offer below and a link to apply."),
			forms.Section("Offer").Columns(2).Description("Shown in the invitation and on the application page. You confirm or change it when you approve.").
				Schema(offerFields(m, false)...),
			forms.Section("Personal note").Schema(forms.Textarea("note").Label("Note (in the email and on the page)")))
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(infolists.Section("Invitation").Columns(2).Schema(
			infolists.TextEntry("email").Label("Email"), infolists.TextEntry("kind_label").Label("Kind"),
			infolists.TextEntry("link").Label("Link").Copyable(), infolists.TextEntry("state").Label("State"),
			infolists.TextEntry("by").Label("Sent by"), infolists.TextEntry("sent").Label("Sent"),
			infolists.TextEntry("expires").Label("Expires"), infolists.TextEntry("partner_id").Label("Partner"),
		), infolists.Section("Offer").Schema(infolists.TextEntry("offer_text").Label(""), infolists.TextEntry("note").Label("Note")))
	})
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error {
		kind := partners.Kind(str(data["kind"]))
		offer, err := offerFrom(data, nil)
		if err != nil {
			return err
		}
		if kind == partners.Agent {
			offer.BillingMode = ""
		} else {
			offer.ProgramID = ""
		}
		_, _, err = m.InviteWith(ctx.GoContext(), partners.InviteRequest{Kind: kind, Email: str(data["email"]), Name: str(data["name"]),
			By: actor(ctx.GoContext()), Offer: offer})
		if err != nil {
			return pFieldErr("email", err)
		}
		return nil
	})
	res.OnList(func(ctx *filament.Context, search, _, _ string, page, perPage int, _ map[string]string) ([]*InviteRow, int, error) {
		list, n, err := m.Invites(ctx.GoContext(), partners.Filter{Search: search, Page: page, PerPage: perPage})
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*InviteRow, len(list))
		for i, x := range list {
			rows[i] = row(ctx.GoContext(), x)
		}
		return rows, n, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*InviteRow, error) {
		i, err := m.InviteByID(ctx.GoContext(), id)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		return row(ctx.GoContext(), i), nil
	})
	return res
}

// ---- tiers ----------------------------------------------------------------------------

// TierRow is a tier as the panel shows it.
type TierRow struct {
	*partners.Tier
	KindLabel    string           `json:"kind_label"`
	Benefits     string           `json:"benefits"`
	CriteriaText string           `json:"criteria_text"`
	RateText     string           `json:"commission_rate_pct"`
	DiscountText string           `json:"discount_pct"`
	SetupText    string           `json:"setup_rate_pct"`
	RateChange   string           `json:"rate_change_text"`
	CriteriaData []map[string]any `json:"criteria_items"`
}

// pct0 is pctText with "0%" for zero.
func pct0(bp int) string {
	if bp == 0 {
		return "0%"
	}
	return pctText(bp)
}

func criterionText(c partners.Criterion) string {
	switch c.Metric {
	case partners.Revenue12M, partners.RevenueQuarter:
		return partners.MetricLabels[c.Metric] + " ≥ " + payment.FormatMoney(c.Min, c.Currency)
	case partners.Certified:
		return "Certified"
	}
	return fmt.Sprintf("%s ≥ %d", partners.MetricLabels[c.Metric], c.Min)
}

func tierRow(t *partners.Tier) *TierRow {
	// the form shows the rates the tier is moving to, so saving it as it is
	// keeps that change
	setup, rate, disc := t.SetupRate, t.CommissionRate, t.Discount
	if c := t.Pending; c != nil {
		setup, rate, disc = c.SetupRate, c.CommissionRate, c.Discount
	}
	r := &TierRow{Tier: t, KindLabel: t.Kind.Label(), RateText: strings.TrimSuffix(pctText(rate), "%"),
		DiscountText: strings.TrimSuffix(pctText(disc), "%"), SetupText: strings.TrimSuffix(pctText(setup), "%")}
	if c := t.Pending; c != nil {
		monthly := pct0(c.CommissionRate) + " commission"
		if t.Kind != partners.Agent {
			monthly = pct0(c.Discount) + " discount"
		}
		r.RateChange = pct0(c.SetupRate) + " setup, " + monthly + " from " + day(c.From)
	}
	var b []string
	if t.SetupRate > 0 {
		b = append(b, pctText(t.SetupRate)+" on setup fees")
	}
	if t.CommissionRate > 0 {
		b = append(b, pctText(t.CommissionRate)+" commission")
	}
	if t.Discount > 0 {
		b = append(b, pctText(t.Discount)+" discount")
	}
	if t.PaymentTermsDays > 0 {
		b = append(b, fmt.Sprintf("net %d", t.PaymentTermsDays))
	}
	if t.WhiteLabel {
		b = append(b, "own brand")
	}
	r.Benefits = strings.Join(b, ", ")
	var c []string
	for _, x := range t.Criteria {
		c = append(c, criterionText(x))
		item := map[string]any{"metric": string(x.Metric), "min": strconv.FormatInt(x.Min, 10), "currency": x.Currency}
		if x.Metric == partners.Revenue12M || x.Metric == partners.RevenueQuarter {
			item["min"] = payment.Decimal(x.Min, x.Currency)
		}
		r.CriteriaData = append(r.CriteriaData, item)
	}
	join := " and "
	if t.MatchAny {
		join = " or "
	}
	r.CriteriaText = strings.Join(c, join)
	return r
}

// MarshalJSON flattens the row so the edit form fills in.
func (r *TierRow) MarshalJSON() ([]byte, error) {
	b, _ := json.Marshal(r.Tier)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	m["kind_label"], m["benefits"], m["criteria_text"] = r.KindLabel, r.Benefits, r.CriteriaText
	m["commission_rate_pct"], m["discount_pct"], m["criteria_items"] = r.RateText, r.DiscountText, r.CriteriaData
	m["setup_rate_pct"], m["rate_change_text"] = r.SetupText, r.RateChange
	return json.Marshal(m)
}

func tiersResource(m *partners.Manager) *filament.BaseResource[*TierRow] {
	metrics := map[string]string{}
	for k, v := range partners.MetricLabels {
		metrics[string(k)] = v
	}
	res := filament.NewResource[*TierRow]("partner-tiers").
		ModelName("Tier").PluralModelName("Tiers").
		NavigationGroup(PartnersGroup).NavigationIcon("heroicon-trophy").NavigationSort(4).
		RecordID(func(t *TierRow) string { return t.ID }).
		CanDelete(func(*filament.Context, *TierRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*TierRow]) *tables.Table[*TierRow] {
		return t.Columns(
			tables.TextColumn[*TierRow]("name").Label("Tier").Weight("bold"),
			tables.TextColumn[*TierRow]("kind_label").Label("Kind"),
			tables.TextColumn[*TierRow]("rank").Label("Rank"),
			tables.TextColumn[*TierRow]("benefits").Label("Benefits"),
			tables.TextColumn[*TierRow]("criteria_text").Label("To reach it"),
			tables.TextColumn[*TierRow]("rate_change_text").Label("Rate change"),
		).Actions(tables.ViewAction[*TierRow](), tables.EditAction[*TierRow](),
			tables.Action[*TierRow]("cancel_rate_change").Label("Cancel rate change").Icon("heroicon-x-circle").Color("danger").
				Visible(func(t *TierRow) bool { return t.Pending != nil }).
				RequiresConfirmation().ModalDescription("The tier keeps its current rates. Partners were told of the change by email, so tell them it is off.").
				Handle(func(ctx context.Context, t *TierRow, _ map[string]any) error {
					_, err := m.CancelRateChange(ctx, t.ID)
					return pErr(err)
				}).SuccessMessage("Rate change canceled"))
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(
			forms.Section("Tier").Columns(2).Schema(
				forms.Select("kind").Label("Kind").Required().Options(kindOptions(m)),
				forms.TextInput("name").Label("Name").Required(),
				forms.TextInput("key").Label("Key").Required().HelperText("Lowercase, e.g. gold"),
				forms.TextInput("rank").Label("Rank").Numeric().Required().HelperText("Higher is better. The lowest is where partners start."),
			),
			forms.Section("Benefits").Description("A change to an existing tier's rates applies from the first of a month after the notice period, and its partners are emailed. Partners on fixed rates are not affected.").Columns(2).Schema(
				forms.TextInput("commission_rate_pct").Label("Monthly commission rate (%)").HelperText("For agents, when a program rule has no rate."),
				forms.TextInput("discount_pct").Label("Monthly discount off list price (%)").HelperText("For resellers: their margin on monthly fees."),
				forms.TextInput("setup_rate_pct").Label("Setup fee rate (%)").HelperText("Paid on setup fees: agents' commission, resellers' margin."),
				forms.TextInput("payment_terms_days").Label("Payment terms (days)").Numeric(),
				forms.TextInput("free_deals").Label("Free deal registrations").Numeric(),
				forms.TextInput("support").Label("Support level"),
				forms.TextInput("badge").Label("Badge"),
				forms.Toggle("white_label").Label("Own brand (white-label)"),
			),
			forms.Section("Criteria").Description("What a partner needs to reach and keep this tier, checked at every review.").Schema(
				forms.Toggle("match_any").Label("Any one criterion is enough (otherwise all)"),
				forms.Repeater("criteria_items").Label("Criteria").Grid(3).AddActionLabel("Add a criterion").Schema(
					forms.Select("metric").Label("Measure").Required().Options(metrics),
					forms.TextInput("min").Label("At least").Required().HelperText("Money as 1000.00; counts as whole numbers."),
					forms.TextInput("currency").Label("Currency (revenue)"),
				),
			),
		)
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(infolists.Section("Tier").Columns(3).Schema(
			infolists.TextEntry("name").Label("Tier").Weight("bold"), infolists.TextEntry("kind_label").Label("Kind"),
			infolists.TextEntry("rank").Label("Rank"), infolists.TextEntry("benefits").Label("Benefits"),
			infolists.TextEntry("criteria_text").Label("To reach it"), infolists.TextEntry("support").Label("Support"),
			infolists.TextEntry("rate_change_text").Label("Rate change"),
		))
	})
	save := func(ctx *filament.Context, id string, data map[string]any) error {
		rate, err := bp(data["commission_rate_pct"])
		if err != nil {
			return pFieldErr("commission_rate_pct", err)
		}
		disc, err := bp(data["discount_pct"])
		if err != nil {
			return pFieldErr("discount_pct", err)
		}
		setup, err := bp(data["setup_rate_pct"])
		if err != nil {
			return pFieldErr("setup_rate_pct", err)
		}
		rank, _ := strconv.Atoi(str(data["rank"]))
		terms, _ := strconv.Atoi(str(data["payment_terms_days"]))
		deals, _ := strconv.Atoi(str(data["free_deals"]))
		t := &partners.Tier{ID: id, Kind: partners.Kind(str(data["kind"])), Key: str(data["key"]), Name: str(data["name"]), Rank: rank,
			CommissionRate: rate, Discount: disc, SetupRate: setup, PaymentTermsDays: terms, FreeDeals: deals, Support: str(data["support"]),
			Badge: str(data["badge"]), MatchAny: truthy(data["match_any"]), WhiteLabel: truthy(data["white_label"])}
		for _, it := range items(data["criteria_items"]) {
			c := partners.Criterion{Metric: partners.Metric(str(it["metric"])), Currency: strings.ToUpper(str(it["currency"]))}
			if c.Metric == partners.Revenue12M || c.Metric == partners.RevenueQuarter {
				v, err := payment.ParseDecimal(str(it["min"]), payPick(c.Currency, "USD"))
				if err != nil {
					return pFieldErr("criteria_items", errors.New("enter revenue as an amount, e.g. 1000.00"))
				}
				c.Min = v
			} else {
				v, err := strconv.ParseInt(str(it["min"]), 10, 64)
				if err != nil {
					return pFieldErr("criteria_items", errors.New("enter a whole number"))
				}
				c.Min = v
			}
			t.Criteria = append(t.Criteria, c)
		}
		if id != "" {
			prev, err := m.Tier(ctx.GoContext(), id)
			if err != nil {
				return err
			}
			t.Kind, t.CreditLimit = prev.Kind, prev.CreditLimit
		}
		if _, err := m.SaveTier(ctx.GoContext(), t); err != nil {
			return pFieldErr("key", err)
		}
		return nil
	}
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error { return save(ctx, "", data) })
	res.OnUpdate(func(ctx *filament.Context, id string, data map[string]any) error { return save(ctx, id, data) })
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*TierRow, int, error) {
		ts, err := m.Tiers(ctx.GoContext(), "")
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*TierRow, len(ts))
		for i, t := range ts {
			rows[i] = tierRow(t)
		}
		return pageOf(rows, page, perPage), len(rows), nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*TierRow, error) {
		t, err := m.Tier(ctx.GoContext(), id)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		return tierRow(t), nil
	})
	return res
}

func payPick(v ...string) string { return payment.Pick(v...) }

// help sets a field's helper text and returns the field.
func help[T any](c T, text string) T {
	switch f := any(c).(type) {
	case *forms.TextareaField:
		f.HelperText(text)
	case interface{ HelperText(string) *forms.BaseField }:
		f.HelperText(text)
	}
	return c
}

// ---- agreements and acceptances ----------------------------------------------------------

// AgreementRow is an agreement version as the panel shows it.
type AgreementRow struct {
	*partners.Agreement
	KindLabel   string `json:"kind_label"`
	AppliesTo   string `json:"applies_to"`
	DeadlineTxt string `json:"deadline_text"`
	Accepted    int    `json:"accepted"`
}

func agreementRow(ctx context.Context, m *partners.Manager, a *partners.Agreement) *AgreementRow {
	r := &AgreementRow{Agreement: a, KindLabel: a.Kind.Label(), AppliesTo: "All " + strings.ToLower(a.Kind.Label()) + "s",
		DeadlineTxt: day(a.Deadline)}
	if a.PartnerID != "" {
		r.AppliesTo = "Partner " + a.PartnerID
		if p, err := m.Partner(ctx, a.PartnerID); err == nil {
			r.AppliesTo = p.Name + " (custom terms)"
		}
	} else if a.TierID != "" {
		if t, err := m.Tier(ctx, a.TierID); err == nil {
			r.AppliesTo = t.Name + " tier"
		}
	}
	_, r.Accepted, _ = m.AllAcceptances(ctx, partners.Filter{K3: a.ID, PerPage: 1})
	return r
}

func agreementsResource(m *partners.Manager) *filament.BaseResource[*AgreementRow] {
	res := filament.NewResource[*AgreementRow]("partner-agreements").
		ModelName("Agreement").PluralModelName("Agreements").
		NavigationGroup(PartnersGroup).NavigationIcon("heroicon-document-text").NavigationSort(5).
		RecordID(func(a *AgreementRow) string { return a.ID }).
		CanEdit(func(*filament.Context, *AgreementRow) bool { return false }).
		CanDelete(func(*filament.Context, *AgreementRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*AgreementRow]) *tables.Table[*AgreementRow] {
		return t.Columns(
			tables.TextColumn[*AgreementRow]("title").Label("Agreement").Weight("bold").Searchable(),
			tables.TextColumn[*AgreementRow]("key").Label("Key"),
			tables.TextColumn[*AgreementRow]("version_no").Label("Version"),
			tables.TextColumn[*AgreementRow]("applies_to").Label("Applies to"),
			tables.TextColumn[*AgreementRow]("required").Label("Required"),
			tables.TextColumn[*AgreementRow]("deadline_text").Label("Deadline"),
			tables.TextColumn[*AgreementRow]("accepted").Label("Accepted by"),
		).Filters(tables.SelectFilter("kind").Label("Kind").Options(kindOptions(m))).Actions(tables.ViewAction[*AgreementRow]())
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(
			forms.Section("Publish a version").Description("Versions can't be edited: partners keep the version they accepted. Publish a new one to change the terms.").
				Columns(2).Schema(
				forms.Select("kind").Label("Kind").Required().Options(kindOptions(m)),
				forms.TextInput("key").Label("Document").Default(partners.AgreementKeyPartner).
					HelperText("partner = the partner agreement (onboarding). Others: dpa, brand ..."),
				forms.TextInput("title").Label("Title").Required(),
				forms.Select("partner_id").Label("Custom terms for one partner").OptionsUsing(func(ctx context.Context) []forms.Option {
					list, _, _ := m.Partners(ctx, partners.PartnerQuery{Statuses: []partners.Status{partners.Onboarding, partners.Active, partners.Suspended}})
					var out []forms.Option
					for _, p := range list {
						out = append(out, forms.Option{Value: p.ID, Label: p.Name + " (" + p.Kind.Label() + ")"})
					}
					return out
				}),
				forms.Select("tier_id").Label("Only for a tier").OptionsUsing(tierOptions(m, "")),
				forms.Toggle("required").Label("Everyone must accept this version").HelperText("Off: partners who accepted an earlier version are not asked again."),
				help(forms.DatePicker("deadline").Label("Accept by"), "After it, partners who haven't accepted can't take new orders or referrals."),
			),
			forms.Section("Text").Schema(
				forms.MarkdownEditor("body").Label("Agreement (Markdown)").Required().HelperText("Variables: {{partner.name}}, {{partner.kind}}, {{tier.name}}, {{tier.discount}}, {{commission.rate}}, {{payment_terms}}, {{date}}."),
				forms.KeyValue("vars").Label("Extra variables"),
			),
		)
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(
			infolists.Section("Agreement").Columns(3).Schema(
				infolists.TextEntry("title").Label("Title").Weight("bold"), infolists.TextEntry("version_no").Label("Version"),
				infolists.TextEntry("applies_to").Label("Applies to"), infolists.TextEntry("required").Label("Required"),
				infolists.TextEntry("deadline_text").Label("Deadline"), infolists.TextEntry("accepted").Label("Accepted by"),
			),
			infolists.Section("Text").Schema(infolists.TextEntry("body").Label("")),
		)
	})
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error {
		deadline, err := dateArg(data["deadline"])
		if err != nil {
			return pFieldErr("deadline", err)
		}
		_, err = m.PublishAgreement(ctx.GoContext(), partners.Agreement{Kind: partners.Kind(str(data["kind"])), Key: str(data["key"]),
			Title: str(data["title"]), Body: str(data["body"]), PartnerID: str(data["partner_id"]), TierID: str(data["tier_id"]),
			Required: truthy(data["required"]), Deadline: deadline, Vars: strMap(data["vars"]), PublishedBy: actor(ctx.GoContext())})
		if err != nil {
			return pFieldErr("title", err)
		}
		return nil
	})
	res.OnList(func(ctx *filament.Context, search, _, _ string, page, perPage int, filters map[string]string) ([]*AgreementRow, int, error) {
		list, n, err := m.Agreements(ctx.GoContext(), partners.AgreementQuery{Kind: partners.Kind(filters["kind"]), Search: search,
			Page: page, PerPage: perPage})
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*AgreementRow, len(list))
		for i, a := range list {
			rows[i] = agreementRow(ctx.GoContext(), m, a)
		}
		return rows, n, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*AgreementRow, error) {
		a, err := m.Agreement(ctx.GoContext(), id)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		return agreementRow(ctx.GoContext(), m, a), nil
	})
	return res
}

// AcceptanceRow is an acceptance record as the panel shows it.
type AcceptanceRow struct {
	*partners.Acceptance
	PartnerName string `json:"partner_name"`
	When        string `json:"when"`
	Intact      string `json:"intact"`
	Countersign string `json:"countersign"`
}

func acceptanceRow(ctx context.Context, m *partners.Manager, a *partners.Acceptance) *AcceptanceRow {
	r := &AcceptanceRow{Acceptance: a, When: a.AcceptedAt.Format("2006-01-02 15:04 MST"), Intact: "Text matches its hash"}
	if !a.Verify() {
		r.Intact = "TEXT CHANGED: does not match its hash"
	}
	if p, err := m.Partner(ctx, a.PartnerID); err == nil {
		r.PartnerName = p.Name
	}
	if !a.CountersignedAt.IsZero() {
		r.Countersign = a.CountersignedBy + ", " + day(a.CountersignedAt)
	}
	return r
}

func acceptancesResource(m *partners.Manager) *filament.BaseResource[*AcceptanceRow] {
	res := filament.NewResource[*AcceptanceRow]("partner-acceptances").
		ModelName("Acceptance").PluralModelName("Acceptances").
		NavigationGroup(PartnersGroup).NavigationIcon("heroicon-pencil-square").NavigationSort(6).
		RecordID(func(a *AcceptanceRow) string { return a.ID }).
		CanCreate(func(*filament.Context) bool { return false }).
		CanEdit(func(*filament.Context, *AcceptanceRow) bool { return false }).
		CanDelete(func(*filament.Context, *AcceptanceRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*AcceptanceRow]) *tables.Table[*AcceptanceRow] {
		return t.Columns(
			tables.TextColumn[*AcceptanceRow]("partner_name").Label("Partner").Weight("bold"),
			tables.TextColumn[*AcceptanceRow]("title").Label("Agreement").Searchable(),
			tables.TextColumn[*AcceptanceRow]("version_no").Label("Version"),
			tables.TextColumn[*AcceptanceRow]("user_name").Label("Accepted by"),
			tables.TextColumn[*AcceptanceRow]("when").Label("When"),
			tables.TextColumn[*AcceptanceRow]("countersign").Label("Countersigned"),
		).Actions(
			tables.ViewAction[*AcceptanceRow](),
			tables.Action[*AcceptanceRow]("countersign").Label("Countersign").Icon("heroicon-pencil").
				Visible(func(a *AcceptanceRow) bool { return a.CountersignedAt.IsZero() }).
				RequiresConfirmation().
				Handle(func(ctx context.Context, a *AcceptanceRow, _ map[string]any) error {
					_, err := m.Countersign(ctx, a.ID, actor(ctx))
					return pErr(err)
				}).SuccessMessage("Countersigned"),
		)
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(
			infolists.Section("Record").Columns(3).Schema(
				infolists.TextEntry("partner_name").Label("Partner"), infolists.TextEntry("title").Label("Agreement"),
				infolists.TextEntry("version_no").Label("Version"), infolists.TextEntry("user_name").Label("Accepted by"),
				infolists.TextEntry("user_id").Label("User ID"), infolists.TextEntry("when").Label("When"),
				infolists.TextEntry("ip").Label("IP address"), infolists.TextEntry("user_agent").Label("Browser"),
				infolists.TextEntry("countersign").Label("Countersigned"), infolists.TextEntry("hash").Label("SHA-256").Copyable(),
				infolists.TextEntry("intact").Label("Integrity"), infolists.TextEntry("copy_path").Label("Stored copy"),
			),
			infolists.Section("Text as accepted").Schema(infolists.TextEntry("text").Label("")),
		)
	})
	res.OnList(func(ctx *filament.Context, search, _, _ string, page, perPage int, _ map[string]string) ([]*AcceptanceRow, int, error) {
		list, n, err := m.AllAcceptances(ctx.GoContext(), partners.Filter{Search: search, Page: page, PerPage: perPage})
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*AcceptanceRow, len(list))
		for i, a := range list {
			rows[i] = acceptanceRow(ctx.GoContext(), m, a)
		}
		return rows, n, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*AcceptanceRow, error) {
		a, err := m.Acceptance(ctx.GoContext(), id)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		return acceptanceRow(ctx.GoContext(), m, a), nil
	})
	return res
}

// ---- programs ------------------------------------------------------------------------------

// ProgramRow is a commission program as the panel shows it.
type ProgramRow struct {
	*partners.Program
	RulesText string           `json:"rules_text"`
	RuleItems []map[string]any `json:"rule_items"`
	Threshold string           `json:"threshold_text"`
}

// MarshalJSON flattens the row so the edit form fills in.
func (r *ProgramRow) MarshalJSON() ([]byte, error) {
	b, _ := json.Marshal(r.Program)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	m["rules_text"], m["rule_items"], m["threshold_text"] = r.RulesText, r.RuleItems, r.Threshold
	return json.Marshal(m)
}

var durationLabels = map[string]string{string(partners.FirstPayment): "First payment only",
	string(partners.Recurring): "Recurring for some months", string(partners.Lifetime): "Every payment (lifetime)"}

func programRow(ctx context.Context, m *partners.Manager, p *partners.Program) *ProgramRow {
	r := &ProgramRow{Program: p}
	var lines []string
	for _, x := range p.Rules {
		var what string
		if x.Type == partners.Flat {
			what = payment.FormatMoney(x.Amount, x.Currency)
			if x.SetupAmount > 0 {
				what += " (+ " + payment.FormatMoney(x.SetupAmount, x.Currency) + " on setup fees)"
			}
		} else {
			what = "tier rate"
			if x.Rate > 0 {
				what = pctText(x.Rate)
			}
			if x.SetupRate > 0 {
				what += " (" + pctText(x.SetupRate) + " on setup fees)"
			}
		}
		when := durationLabels[string(x.Duration)]
		if x.Duration == partners.Recurring {
			when = fmt.Sprintf("for %d months", x.Months)
		}
		scope := ""
		if x.PlanID != "" {
			scope = " on plan " + x.PlanID
			if pl, err := m.Billing().Plan(ctx, x.PlanID); err == nil {
				scope = " on " + pl.Name
			}
		}
		if x.TierID != "" {
			if t, err := m.Tier(ctx, x.TierID); err == nil {
				scope += " at " + t.Name
			}
		}
		lines = append(lines, what+", "+strings.ToLower(when)+scope)
		item := map[string]any{"plan_id": x.PlanID, "tier_id": x.TierID, "type": string(x.Type), "rate": pctText(x.Rate),
			"setup_rate": pctText(x.SetupRate),
			"currency":   x.Currency, "duration": string(x.Duration), "months": strconv.Itoa(x.Months)}
		if x.Type == partners.Flat {
			item["amount"] = payment.Decimal(x.Amount, x.Currency)
			if x.SetupAmount > 0 {
				item["setup_amount"] = payment.Decimal(x.SetupAmount, x.Currency)
			}
		}
		r.RuleItems = append(r.RuleItems, item)
	}
	r.RulesText = strings.Join(lines, "\n")
	r.Threshold = moneyList(p.Threshold)
	return r
}

func programsResource(m *partners.Manager) *filament.BaseResource[*ProgramRow] {
	res := filament.NewResource[*ProgramRow]("partner-programs").
		ModelName("Commission program").PluralModelName("Commission programs").
		NavigationGroup(PartnersGroup).NavigationIcon("heroicon-receipt-percent").NavigationSort(7).
		RecordID(func(p *ProgramRow) string { return p.ID }).
		CanDelete(func(*filament.Context, *ProgramRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*ProgramRow]) *tables.Table[*ProgramRow] {
		return t.Columns(
			tables.TextColumn[*ProgramRow]("name").Label("Program").Weight("bold"),
			tables.TextColumn[*ProgramRow]("default").Label("Default"),
			tables.TextColumn[*ProgramRow]("paused").Label("Paused"),
			tables.TextColumn[*ProgramRow]("rules_text").Label("Commission"),
			tables.TextColumn[*ProgramRow]("hold_days").Label("Hold (days)"),
		).Actions(tables.ViewAction[*ProgramRow](), tables.EditAction[*ProgramRow]())
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(
			forms.Section("Program").Columns(2).Schema(
				forms.TextInput("name").Label("Name").Required(),
				forms.Toggle("default").Label("Default program for agents"),
				forms.Toggle("paused").Label("Paused (no new referrals; existing ones keep earning)"),
				forms.Select("touch").Label("When a visitor clicked several links").Default("last").
					Options(map[string]string{"last": "The last link counts", "first": "The first link counts"}),
				forms.TextInput("attribution_days").Label("Attribution window (days)").Numeric().Default("60"),
				forms.TextInput("hold_days").Label("Hold before approval (days)").Numeric().Default("30").HelperText("The refund window."),
				help(forms.KeyValue("threshold").Label("Smallest payout"), "Currency → amount in cents, e.g. USD → 5000."),
			),
			forms.Section("Commission rules").Description("The most specific rule wins: plan and tier, then plan, then tier, then neither.").Schema(
				forms.Repeater("rule_items").Label("Rules").Grid(4).AddActionLabel("Add a rule").Schema(
					forms.Select("type").Label("Type").Required().Default("percent").Options(map[string]string{"percent": "Percent", "flat": "Flat amount"}),
					forms.TextInput("rate").Label("Monthly rate (%)").HelperText("Blank: the agent's tier rate."),
					forms.TextInput("setup_rate").Label("Setup fee rate (%)").HelperText("Blank: the agent's tier rate."),
					forms.TextInput("amount").Label("Flat amount"),
					forms.TextInput("setup_amount").Label("Flat amount on a setup fee"),
					forms.TextInput("currency").Label("Currency (flat)"),
					forms.Select("duration").Label("Earns on").Required().Default("lifetime").Options(durationLabels),
					forms.TextInput("months").Label("Months (recurring)").Numeric(),
					forms.Select("plan_id").Label("Only on plan").OptionsUsing(func(ctx context.Context) []forms.Option {
						plans, _ := m.Billing().Plans(ctx)
						var out []forms.Option
						for _, p := range plans {
							out = append(out, forms.Option{Value: p.ID, Label: p.Name})
						}
						return out
					}),
					forms.Select("tier_id").Label("Only at tier").OptionsUsing(tierOptions(m, partners.Agent)),
				),
			),
		)
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(infolists.Section("Program").Columns(3).Schema(
			infolists.TextEntry("name").Label("Program").Weight("bold"), infolists.TextEntry("default").Label("Default"),
			infolists.TextEntry("paused").Label("Paused"), infolists.TextEntry("attribution_days").Label("Attribution window (days)"),
			infolists.TextEntry("touch").Label("Touch"), infolists.TextEntry("hold_days").Label("Hold (days)"),
			infolists.TextEntry("threshold_text").Label("Smallest payout"), infolists.TextEntry("rules_text").Label("Commission"),
		))
	})
	save := func(ctx *filament.Context, id string, data map[string]any) error {
		attr, _ := strconv.Atoi(str(data["attribution_days"]))
		hold, _ := strconv.Atoi(str(data["hold_days"]))
		p := &partners.Program{ID: id, Name: str(data["name"]), Default: truthy(data["default"]), Paused: truthy(data["paused"]),
			Touch: partners.Touch(str(data["touch"])), AttributionDays: attr, HoldDays: hold, Threshold: map[string]int64{}}
		for cur, v := range strMap(data["threshold"]) {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return pFieldErr("threshold", errors.New("amounts in cents, e.g. 5000"))
			}
			p.Threshold[cur] = n
		}
		for _, it := range items(data["rule_items"]) {
			r := partners.Rule{Type: partners.CommissionType(str(it["type"])), Duration: partners.Duration(str(it["duration"])),
				PlanID: str(it["plan_id"]), TierID: str(it["tier_id"]), Currency: strings.ToUpper(str(it["currency"]))}
			var err error
			if r.Rate, err = bp(it["rate"]); err != nil {
				return pFieldErr("rule_items", err)
			}
			if r.SetupRate, err = bp(it["setup_rate"]); err != nil {
				return pFieldErr("rule_items", err)
			}
			if r.Type == partners.Flat {
				if r.Amount, err = payment.ParseDecimal(str(it["amount"]), payPick(r.Currency, "USD")); err != nil {
					return pFieldErr("rule_items", errors.New("enter the flat amount, e.g. 50.00"))
				}
				if s := strings.TrimSpace(str(it["setup_amount"])); s != "" {
					if r.SetupAmount, err = payment.ParseDecimal(s, payPick(r.Currency, "USD")); err != nil {
						return pFieldErr("rule_items", errors.New("enter the setup amount, e.g. 100.00"))
					}
				}
			}
			r.Months, _ = strconv.Atoi(str(it["months"]))
			p.Rules = append(p.Rules, r)
		}
		if _, err := m.SaveProgram(ctx.GoContext(), p); err != nil {
			return pFieldErr("name", err)
		}
		return nil
	}
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error { return save(ctx, "", data) })
	res.OnUpdate(func(ctx *filament.Context, id string, data map[string]any) error { return save(ctx, id, data) })
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*ProgramRow, int, error) {
		list, err := m.Programs(ctx.GoContext())
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*ProgramRow, len(list))
		for i, p := range list {
			rows[i] = programRow(ctx.GoContext(), m, p)
		}
		return pageOf(rows, page, perPage), len(rows), nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*ProgramRow, error) {
		p, err := m.Program(ctx.GoContext(), id)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		return programRow(ctx.GoContext(), m, p), nil
	})
	return res
}

// ---- commissions and payouts ---------------------------------------------------------------

// CommissionRow is a commission as the panels show it.
type CommissionRow struct {
	*partners.Commission
	PartnerName string `json:"partner_name"`
	KindLabel   string `json:"kind_label"`
	AmountText  string `json:"amount_text"`
	NetText     string `json:"net_text"`
	BaseText    string `json:"base_text"`
	RateText    string `json:"rate_text"`
	SetupText   string `json:"setup_text"`
	Hold        string `json:"hold"`
	Created     string `json:"created"`
	Reversed    string `json:"reversed_text"`
	Customer    string `json:"customer"`
}

func commissionRow(ctx context.Context, m *partners.Manager, c *partners.Commission) *CommissionRow {
	r := &CommissionRow{Commission: c, KindLabel: c.Label(), AmountText: payment.FormatMoney(c.Amount, c.Currency), NetText: payment.FormatMoney(c.Net(), c.Currency),
		BaseText: payment.FormatMoney(c.Base, c.Currency), RateText: pctText(c.Rate), Created: day(c.CreatedAt), Hold: day(c.HoldUntil)}
	if c.SetupBase > 0 {
		r.SetupText = payment.FormatMoney(c.SetupAmount, c.Currency) + " on " + payment.FormatMoney(c.SetupBase, c.Currency)
		if c.SetupRate > 0 {
			r.SetupText += " (" + pctText(c.SetupRate) + ")"
		}
	}
	if p, err := m.Partner(ctx, c.PartnerID); err == nil {
		r.PartnerName = p.Name
	}
	if a, err := m.Attribution(ctx, c.AttributionID); err == nil {
		r.Customer = a.CustomerLabel
	}
	var rev []string
	for _, x := range c.Reversals {
		kind := "reversed"
		if x.Clawback {
			kind = "clawed back"
		}
		rev = append(rev, fmt.Sprintf("%s %s %s: %s", day(x.At), payment.FormatMoney(x.Amount, c.Currency), kind, x.Reason))
	}
	r.Reversed = strings.Join(rev, "\n")
	return r
}

var commissionStatusColors = map[string]string{"pending": "warning", "approved": "success", "voided": "gray"}

func commissionsResource(m *partners.Manager, _ string) *filament.BaseResource[*CommissionRow] {
	res := filament.NewResource[*CommissionRow]("partner-commissions").
		ModelName("Commission").PluralModelName("Commissions").
		NavigationGroup(PartnersGroup).NavigationIcon("heroicon-currency-dollar").NavigationSort(8).
		RecordID(func(c *CommissionRow) string { return c.ID }).
		CanCreate(func(*filament.Context) bool { return false }).
		CanEdit(func(*filament.Context, *CommissionRow) bool { return false }).
		CanDelete(func(*filament.Context, *CommissionRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*CommissionRow]) *tables.Table[*CommissionRow] {
		return t.Columns(
			tables.TextColumn[*CommissionRow]("partner_name").Label("Partner").Weight("bold"),
			tables.TextColumn[*CommissionRow]("kind_label").Label("Kind"),
			tables.TextColumn[*CommissionRow]("invoice_number").Label("Invoice").Searchable(),
			tables.TextColumn[*CommissionRow]("customer").Label("Customer"),
			tables.TextColumn[*CommissionRow]("net_text").Label("Amount"),
			tables.BadgeColumn[*CommissionRow]("status").Label("Status").Colors(commissionStatusColors),
			tables.TextColumn[*CommissionRow]("flag").Label("Flag"),
			tables.TextColumn[*CommissionRow]("hold").Label("Hold until"),
		).Filters(tables.SelectFilter("status").Label("Status").
			Options(map[string]string{"pending": "Pending", "approved": "Approved", "voided": "Voided"})).Actions(
			tables.ViewAction[*CommissionRow](),
			tables.Action[*CommissionRow]("approve").Label("Approve").Icon("heroicon-check").Color("success").
				Visible(func(c *CommissionRow) bool { return c.Status == partners.Pending }).
				RequiresConfirmation().ModalDescription("Moves it to the partner's payable balance now, before its hold ends.").
				Handle(func(ctx context.Context, c *CommissionRow, _ map[string]any) error {
					_, err := m.ApproveCommission(ctx, c.ID, actor(ctx))
					return pErr(err)
				}).SuccessMessage("Approved"),
			tables.Action[*CommissionRow]("void").Label("Void").Icon("heroicon-x-mark").Color("danger").
				Visible(func(c *CommissionRow) bool { return c.Status == partners.Pending }).
				Form(func(f *forms.Form) *forms.Form { return f.Schema(forms.Textarea("reason").Label("Reason").Required()) }).
				Handle(func(ctx context.Context, c *CommissionRow, data map[string]any) error {
					_, err := m.VoidCommission(ctx, c.ID, str(data["reason"]))
					return pErr(err)
				}).SuccessMessage("Voided"),
			tables.Action[*CommissionRow]("clawback").Label("Claw back").Icon("heroicon-arrow-uturn-left").Color("danger").
				Visible(func(c *CommissionRow) bool { return c.Status == partners.Approved && c.Net() > 0 }).
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(forms.TextInput("amount").Label("Amount").Required(), forms.Textarea("reason").Label("Reason").Required())
				}).
				Handle(func(ctx context.Context, c *CommissionRow, data map[string]any) error {
					amount, err := payment.ParseDecimal(str(data["amount"]), c.Currency)
					if err != nil {
						return pFieldErr("amount", errors.New("enter an amount, e.g. 10.00"))
					}
					_, err = m.Clawback(ctx, c.ID, amount, str(data["reason"]), actor(ctx))
					return pErr(err)
				}).SuccessMessage("Clawed back"),
		)
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(infolists.Section("Commission").Columns(3).Schema(
			infolists.TextEntry("partner_name").Label("Partner"), infolists.TextEntry("invoice_number").Label("Invoice"),
			infolists.TextEntry("customer").Label("Customer"), infolists.TextEntry("base_text").Label("On monthly fees (before tax)"),
			infolists.TextEntry("rate_text").Label("Monthly rate"), infolists.TextEntry("setup_text").Label("On the setup fee"),
			infolists.TextEntry("amount_text").Label("Earned"),
			infolists.TextEntry("net_text").Label("After reversals"), infolists.TextEntry("status").Label("Status"),
			infolists.TextEntry("hold").Label("Hold until"), infolists.TextEntry("flag").Label("Flag"),
			infolists.TextEntry("reversed_text").Label("Reversals"), infolists.TextEntry("void_reason").Label("Void reason"),
		))
	})
	res.OnList(func(ctx *filament.Context, search, _, _ string, page, perPage int, filters map[string]string) ([]*CommissionRow, int, error) {
		list, n, err := m.Commissions(ctx.GoContext(), partners.CommissionQuery{Status: partners.CommissionStatus(filters["status"]),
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
	res.OnFind(func(ctx *filament.Context, id string) (*CommissionRow, error) {
		c, err := m.Commission(ctx.GoContext(), id)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		return commissionRow(ctx.GoContext(), m, c), nil
	})
	return res
}

// PayoutRow is a payout as the panels show it.
type PayoutRow struct {
	*partners.Payout
	PartnerName string `json:"partner_name"`
	AmountText  string `json:"amount_text"`
	Paid        string `json:"paid"`
	StatusText  string `json:"status_text"`
}

func payoutRow(ctx context.Context, m *partners.Manager, p *partners.Payout) *PayoutRow {
	r := &PayoutRow{Payout: p, AmountText: payment.FormatMoney(p.Amount, p.Currency), Paid: day(p.PaidAt), StatusText: payoutStatusText(p)}
	if pt, err := m.Partner(ctx, p.PartnerID); err == nil {
		r.PartnerName = pt.Name
	}
	return r
}

func payoutsResource(m *partners.Manager, _ string) *filament.BaseResource[*PayoutRow] {
	res := filament.NewResource[*PayoutRow]("partner-payouts").
		ModelName("Partner payout").PluralModelName("Partner payouts").
		NavigationGroup(PartnersGroup).NavigationIcon("heroicon-banknotes").NavigationSort(9).
		RecordID(func(p *PayoutRow) string { return p.ID }).
		CanCreate(func(*filament.Context) bool { return false }).
		CanEdit(func(*filament.Context, *PayoutRow) bool { return false }).
		CanDelete(func(*filament.Context, *PayoutRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*PayoutRow]) *tables.Table[*PayoutRow] {
		return t.Columns(
			tables.TextColumn[*PayoutRow]("partner_name").Label("Partner").Weight("bold"),
			tables.TextColumn[*PayoutRow]("amount_text").Label("Amount"),
			tables.TextColumn[*PayoutRow]("method").Label("Paid by"),
			tables.BadgeColumn[*PayoutRow]("status_text").Label("Status").
				Colors(map[string]string{"Paid": "success", "On its way": "info", "Waiting to be sent": "warning", "Returned": "danger", "Canceled": "gray"}),
			tables.TextColumn[*PayoutRow]("reference").Label("Reference").Searchable(),
			tables.TextColumn[*PayoutRow]("paid").Label("Paid"),
			tables.TextColumn[*PayoutRow]("by").Label("Recorded by"),
		).Actions(tables.ViewAction[*PayoutRow]())
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(infolists.Section("Payout").Columns(3).Schema(
			infolists.TextEntry("partner_name").Label("Partner"), infolists.TextEntry("amount_text").Label("Amount"),
			infolists.TextEntry("method").Label("Paid by"), infolists.TextEntry("reference").Label("Reference"),
			infolists.TextEntry("paid").Label("Paid"), infolists.TextEntry("by").Label("Recorded by"),
			infolists.TextEntry("note").Label("Note"), infolists.TextEntry("ledger_tx").Label("Ledger transaction").Copyable(),
		))
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*PayoutRow, int, error) {
		list, n, err := m.Payouts(ctx.GoContext(), "", page, perPage)
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*PayoutRow, len(list))
		for i, p := range list {
			rows[i] = payoutRow(ctx.GoContext(), m, p)
		}
		return rows, n, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*PayoutRow, error) {
		p, err := m.Payout(ctx.GoContext(), id)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		return payoutRow(ctx.GoContext(), m, p), nil
	})
	return res
}

// ---- settings ------------------------------------------------------------------------------

// SettingsRow is the program settings as one editable record.
type SettingsRow struct {
	ID             string `json:"id"`
	Summary        string `json:"summary"`
	ReapplyDays    int    `json:"reapply_days"`
	TierReview     string `json:"tier_review"`
	DowngradeAfter int    `json:"downgrade_after"`
	HoldDays       int    `json:"reseller_hold_days"`
	PartnerGrace   int    `json:"partner_grace_days"`
	CustomerGrace  int    `json:"customer_grace_days"`
	Immediate      bool   `json:"allow_immediate_transfers"`
	WhiteLabelAll  bool   `json:"white_label_for_all"`
	MaxAccessDays  int    `json:"max_access_days"`
	LastReview     string `json:"last_review"`
	FieldsJSON     string `json:"fields_json"`
	NotifyEmails   string `json:"notify_emails"`
	TrainingURL    string `json:"training_url"`
	ResignDays     int    `json:"resign_days"`
	WholesaleList  string `json:"wholesale_list_id"`
	PriceNotice    int    `json:"price_notice_days"`
	FeeRate        string `json:"collection_fee_rate"`
	FeeFixed       string `json:"collection_fee_fixed"`
	StepsJSON      string `json:"steps_json"`
	RemindOff      bool   `json:"reminders_off"`
	RemindUnused   int    `json:"remind_invite_unused"`
	RemindExpiry   int    `json:"remind_invite_expiry"`
	RemindReview   int    `json:"remind_review"`
	RemindOnboard  string `json:"remind_onboarding"`
	RemindStaff    int    `json:"remind_onboarding_staff"`
	RemindAgree    string `json:"remind_agreement"`
	// join_<kind> and paused_<kind>
	PerKind map[string]any `json:"-"`
}

// MarshalJSON adds the per-kind fields.
func (s *SettingsRow) MarshalJSON() ([]byte, error) {
	type plain SettingsRow
	b, _ := json.Marshal((*plain)(s))
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	for k, v := range s.PerKind {
		m[k] = v
	}
	return json.Marshal(m)
}

func settingsRow(m *partners.Manager, s *partners.Settings) *SettingsRow {
	r := &SettingsRow{ID: "settings", ReapplyDays: s.ReapplyDays, TierReview: s.TierReview, DowngradeAfter: s.DowngradeAfter,
		LastReview: day(s.LastTierReview), PerKind: map[string]any{}, HoldDays: s.ResellerHoldDays, PartnerGrace: s.PartnerGraceDays,
		CustomerGrace: s.CustomerGraceDays, Immediate: s.AllowImmediateTransfers, MaxAccessDays: s.MaxAccessDays,
		WhiteLabelAll: s.WhiteLabelForAll, NotifyEmails: strings.Join(s.NotifyEmails, ", "), TrainingURL: s.TrainingURL,
		ResignDays: s.ResignDays, WholesaleList: s.WholesaleListID, PriceNotice: s.PriceNoticeDays,
		FeeRate: strconv.FormatFloat(float64(s.CollectionFeeRate)/100, 'f', -1, 64), FeeFixed: formatFees(s.CollectionFeeFixed),
		RemindOff: s.Reminders.Off, RemindUnused: s.Reminders.InviteUnusedDays, RemindExpiry: s.Reminders.InviteExpiryDays,
		RemindReview: s.Reminders.ReviewWorkingDays, RemindOnboard: joinDays(s.Reminders.OnboardingDays),
		RemindStaff: s.Reminders.OnboardingStaffDays, RemindAgree: joinDays(s.Reminders.AgreementDays)}
	var sum []string
	for _, k := range m.EnabledKinds() {
		r.PerKind["join_"+string(k)] = string(s.JoinMode(k))
		r.PerKind["paused_"+string(k)] = s.Paused[k]
		state := "join " + string(s.JoinMode(k))
		if s.Paused[k] {
			state = "paused"
		}
		sum = append(sum, k.Label()+"s: "+state)
	}
	r.Summary = strings.Join(sum, "; ")
	if len(s.Fields) > 0 {
		b, _ := json.MarshalIndent(s.Fields, "", "  ")
		r.FieldsJSON = string(b)
	}
	if len(s.Steps) > 0 {
		b, _ := json.MarshalIndent(s.Steps, "", "  ")
		r.StepsJSON = string(b)
	}
	return r
}

func settingsResource(m *partners.Manager) *filament.BaseResource[*SettingsRow] {
	res := filament.NewResource[*SettingsRow]("partner-settings").
		ModelName("Program settings").PluralModelName("Program settings").
		NavigationGroup(PartnersGroup).NavigationIcon("heroicon-cog-6-tooth").NavigationSort(20).
		RecordID(func(s *SettingsRow) string { return s.ID }).
		CanCreate(func(*filament.Context) bool { return false }).
		CanDelete(func(*filament.Context, *SettingsRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*SettingsRow]) *tables.Table[*SettingsRow] {
		return t.Columns(
			tables.TextColumn[*SettingsRow]("summary").Label("Programs"),
			tables.TextColumn[*SettingsRow]("tier_review").Label("Tier review"),
			tables.TextColumn[*SettingsRow]("last_review").Label("Last review"),
		).Actions(tables.EditAction[*SettingsRow]())
	})
	res.Form(func(f *forms.Form) *forms.Form {
		var perKind []forms.Component
		for _, k := range m.EnabledKinds() {
			perKind = append(perKind,
				forms.Select("join_"+string(k)).Label(k.Label()+"s join by").Options(map[string]string{
					"invite": "Invitation only", "open": "Open sign-up", "both": "Either"}),
				forms.Toggle("paused_"+string(k)).Label("Pause the "+strings.ToLower(k.Label())+" program"))
		}
		return f.Schema(
			forms.Section("Programs").Description("Pausing stops applications and new referrals. Existing customers and money owed are untouched.").
				Columns(2).Schema(perKind...),
			forms.Section("Onboarding").Columns(3).Schema(
				forms.TextInput("notify_emails").Label("Partner team emails").HelperText("New applications are emailed here. Separate with commas."),
				forms.TextInput("training_url").Label("Training link").HelperText("Shown on partners' Getting started page."),
				forms.TextInput("resign_days").Label("Days to accept changed terms").Numeric().HelperText("Default 30."),
			),
			forms.Section("Partner's prices").Description("Resellers who set their own prices: we bill and collect, keep the wholesale amount and pay them the rest.").
				Columns(2).Schema(
				help(forms.Select("wholesale_list_id").Label("Wholesale price list").OptionsUsing(platformLists(m)),
					"Copied to each reseller's own list when it moves to its own prices."),
				forms.TextInput("price_notice_days").Label("Notice of a price change (days)").Numeric().HelperText("Default 14."),
				forms.TextInput("collection_fee_rate").Label("Card and gateway fee (%)").HelperText("Taken from what we collect for them, e.g. 2.9."),
				forms.TextInput("collection_fee_fixed").Label("Plus per payment").HelperText("e.g. USD 0.30, EUR 0.25"),
			),
			forms.Section("Reminders").Description("Emails when joining stalls. Each goes once; blank fields take the defaults.").
				Columns(3).Schema(
				forms.Toggle("reminders_off").Label("Send no reminders"),
				forms.TextInput("remind_invite_unused").Label("Unused invitation after (days)").Numeric().HelperText("To the invitee. Default 3."),
				forms.TextInput("remind_invite_expiry").Label("Before an invitation expires (days)").Numeric().HelperText("Default 1."),
				forms.TextInput("remind_review").Label("Application waiting (working days)").Numeric().HelperText("To the partner team. Default 2."),
				forms.TextInput("remind_onboarding").Label("Onboarding unfinished after (days)").HelperText("To the partner. Default 3, 7."),
				forms.TextInput("remind_onboarding_staff").Label("Tell the partner team after (days)").Numeric().HelperText("Default 14."),
				forms.TextInput("remind_agreement").Label("Before an agreement is due (days)").HelperText("To the partner. Default 7, 1."),
			),
			forms.Section("Reviews").Columns(3).Schema(
				forms.TextInput("reapply_days").Label("Days before a rejected applicant can reapply").Numeric(),
				forms.Select("tier_review").Label("Tier review").Options(map[string]string{"month": "Monthly", "quarter": "Quarterly"}),
				forms.TextInput("downgrade_after").Label("Downgrade after this many missed reviews").Numeric(),
			),
			forms.Section("Resellers").Columns(3).Schema(
				forms.TextInput("reseller_hold_days").Label("Hold margin for (days)").Numeric().HelperText("Platform-billed resellers. Default 30."),
				forms.TextInput("partner_grace_days").Label("Suspend after a statement is overdue by (days)").Numeric().HelperText("Default 7."),
				forms.TextInput("customer_grace_days").Label("Then flag its customers after (days)").Numeric().HelperText("Default 14."),
			),
			forms.Section("Transfers and access").Columns(2).Schema(
				forms.Toggle("allow_immediate_transfers").Label("Customers and partners may ask for an immediate change of partner"),
				forms.TextInput("max_access_days").Label("Longest delegated access (days)").Numeric().HelperText("Default 90."),
			),
			forms.Section("White-label").Schema(
				forms.Toggle("white_label_for_all").Label("Every partner may use its own brand (otherwise only tiers with Own brand)"),
			),
			forms.Section("Advanced").Columns(2).Schema(
				help(forms.Textarea("fields_json").Label("Extra application fields (JSON)"), `{"reseller": [{"name": "regions", "label": "Regions you cover", "required": true}]}`),
				help(forms.Textarea("steps_json").Label("Onboarding steps (JSON)"), `{"agent": [{"key": "agreement", "label": "Accept the agreement", "required": true}]}. Blank: the defaults.`),
			),
		)
	})
	res.OnUpdate(func(ctx *filament.Context, _ string, data map[string]any) error {
		var fields map[partners.Kind][]partners.Field
		if raw := str(data["fields_json"]); raw != "" {
			if err := json.Unmarshal([]byte(raw), &fields); err != nil {
				return pFieldErr("fields_json", errors.New("not valid JSON"))
			}
		}
		var steps map[partners.Kind][]partners.Step
		if raw := str(data["steps_json"]); raw != "" {
			if err := json.Unmarshal([]byte(raw), &steps); err != nil {
				return pFieldErr("steps_json", errors.New("not valid JSON"))
			}
		}
		_, err := m.UpdateSettings(ctx.GoContext(), func(s *partners.Settings) error {
			s.Join, s.Paused = map[partners.Kind]partners.JoinMode{}, map[partners.Kind]bool{}
			for _, k := range m.EnabledKinds() {
				if j := str(data["join_"+string(k)]); j != "" {
					s.Join[k] = partners.JoinMode(j)
				}
				s.Paused[k] = truthy(data["paused_"+string(k)])
			}
			s.ReapplyDays, _ = strconv.Atoi(str(data["reapply_days"]))
			s.DowngradeAfter, _ = strconv.Atoi(str(data["downgrade_after"]))
			s.TierReview = str(data["tier_review"])
			s.ResellerHoldDays, _ = strconv.Atoi(str(data["reseller_hold_days"]))
			s.PartnerGraceDays, _ = strconv.Atoi(str(data["partner_grace_days"]))
			s.CustomerGraceDays, _ = strconv.Atoi(str(data["customer_grace_days"]))
			s.AllowImmediateTransfers = truthy(data["allow_immediate_transfers"])
			s.MaxAccessDays, _ = strconv.Atoi(str(data["max_access_days"]))
			s.WhiteLabelForAll = truthy(data["white_label_for_all"])
			s.Fields, s.Steps = fields, steps
			s.NotifyEmails = nil
			for _, e := range strings.Split(str(data["notify_emails"]), ",") {
				if e = strings.ToLower(strings.TrimSpace(e)); e != "" {
					s.NotifyEmails = append(s.NotifyEmails, e)
				}
			}
			s.TrainingURL = strings.TrimSpace(str(data["training_url"]))
			s.ResignDays, _ = strconv.Atoi(str(data["resign_days"]))
			s.WholesaleListID = str(data["wholesale_list_id"])
			s.PriceNoticeDays, _ = strconv.Atoi(str(data["price_notice_days"]))
			rem := partners.ReminderTimes{Off: truthy(data["reminders_off"])}
			rem.InviteUnusedDays, _ = strconv.Atoi(str(data["remind_invite_unused"]))
			rem.InviteExpiryDays, _ = strconv.Atoi(str(data["remind_invite_expiry"]))
			rem.ReviewWorkingDays, _ = strconv.Atoi(str(data["remind_review"]))
			rem.OnboardingStaffDays, _ = strconv.Atoi(str(data["remind_onboarding_staff"]))
			var err error
			if rem.OnboardingDays, err = parseDays(str(data["remind_onboarding"])); err != nil {
				return pFieldErr("remind_onboarding", err)
			}
			if rem.AgreementDays, err = parseDays(str(data["remind_agreement"])); err != nil {
				return pFieldErr("remind_agreement", err)
			}
			s.Reminders = rem
			s.CollectionFeeRate = 0
			if v := strings.TrimSpace(strings.TrimSuffix(str(data["collection_fee_rate"]), "%")); v != "" {
				f, err := strconv.ParseFloat(v, 64)
				if err != nil || f < 0 || f > 100 {
					return pFieldErr("collection_fee_rate", errors.New("enter a percentage, e.g. 2.9"))
				}
				s.CollectionFeeRate = int(f*100 + 0.5)
			}
			fixed, err := parseFees(str(data["collection_fee_fixed"]))
			if err != nil {
				return pFieldErr("collection_fee_fixed", err)
			}
			s.CollectionFeeFixed = fixed
			return nil
		})
		if err != nil {
			return pFieldErr("tier_review", err)
		}
		return nil
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, _, _ int, _ map[string]string) ([]*SettingsRow, int, error) {
		s, err := m.Settings(ctx.GoContext())
		if err != nil {
			return nil, 0, err
		}
		return []*SettingsRow{settingsRow(m, s)}, 1, nil
	})
	res.OnFind(func(ctx *filament.Context, _ string) (*SettingsRow, error) {
		s, err := m.Settings(ctx.GoContext())
		if err != nil {
			return nil, err
		}
		return settingsRow(m, s), nil
	})
	return res
}

func partnersWidget(m *partners.Manager) *widgets.StatsOverviewWidget {
	return widgets.NewStatsOverviewWidget(func(ctx *filament.Context) []widgets.Stat {
		c := ctx.GoContext()
		_, apps, _ := m.Partners(c, partners.PartnerQuery{Statuses: []partners.Status{partners.Applied, partners.UnderReview}, PerPage: 1})
		_, active, _ := m.Partners(c, partners.PartnerQuery{Status: partners.Active, PerPage: 1})
		_, onb, _ := m.Partners(c, partners.PartnerQuery{Status: partners.Onboarding, PerPage: 1})
		_, pending, _ := m.Commissions(c, partners.CommissionQuery{Status: partners.Pending, PerPage: 1})
		held, _ := m.OwedToPartners(c)
		owed := map[string]int64{}
		if due, err := m.DuePayouts(c); err == nil {
			for _, d := range due {
				owed[d.Currency] += d.Amount
			}
		}
		return []widgets.Stat{
			*widgets.NewStat("Applications", strconv.Itoa(apps)).Description("Waiting for review").Color("warning"),
			*widgets.NewStat("Active partners", strconv.Itoa(active)).Description(fmt.Sprintf("%d onboarding", onb)).Color("success"),
			*widgets.NewStat("Commissions on hold", strconv.Itoa(pending)).Description("Approved when the hold ends"),
			*widgets.NewStat("Payouts due", moneyList(owed)).Description("At or above the threshold").Color("info"),
			*widgets.NewStat("Owed to partners", moneyList(held)).Description("On hold and payable, collections included"),
		}
	}).Span(3).Key("partners-program")
}
