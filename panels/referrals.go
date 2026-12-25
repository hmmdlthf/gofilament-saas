package panels

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/golaravel/gofilament-saas/referrals"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/tables"
	"github.com/golaravel/gofilament/pkg/widgets"
	"github.com/hmmdlthf/golaravel/pkg/payment"
)

// Slugs of the referral screens.
const (
	ReferSlug             = "refer"
	ReferralsSlug         = "referrals"
	ReferralSettingsSlug  = "referral-settings"
	referralDay           = "2 Jan 2006"
	referralSettingsID    = "settings"
	referralWaitingFilter = "review"
)

// ---- the customer's page --------------------------------------------------------------

// ReferOptions configure the customers' page.
type ReferOptions struct {
	// TenantOf is the customer the request is for; default the panel's tenant.
	TenantOf func(ctx *filament.Context) string
	// Visible says who sees the page, on top of customers who can refer or
	// have referred others.
	Visible func(ctx *filament.Context) bool
	// NavigationGroup, NavigationLabel ("Refer a friend") and NavigationSort
	// place it in the menu.
	NavigationGroup string
	NavigationLabel string
	NavigationSort  int
	// Newcomer and Newcomers name who is referred: "friend", "friends".
	Newcomer, Newcomers string
	// Message is what is shared with the link. reward is what the newcomer
	// gets ("LKR 1,000 off"), "" when nothing.
	Message func(ctx *filament.Context, reward string) string
}

// ReferPage is the customers' page: their link and code to share, what both
// sides get, and how far each newcomer is. It is a Flutter page: the client
// draws "refer" from GET <panel>/api/refer (ReferState).
type ReferPage struct {
	*filament.FlutterPageDef
	m *referrals.Manager
	o ReferOptions
}

// ReferState is what the page shows.
type ReferState struct {
	Active   bool   `json:"active"` // new referrals are taken
	Code     string `json:"code,omitempty"`
	Link     string `json:"link,omitempty"`
	WhatsApp string `json:"whatsapp,omitempty"`
	// Share is a share widget (widgets.ShareWidget) with the link and its QR.
	Share    map[string]any `json:"share,omitempty"`
	Newcomer string         `json:"newcomer"`
	// Newcomers in the plural.
	Newcomers    string `json:"newcomers"`
	YouGet       string `json:"you_get,omitempty"`
	TheyGet      string `json:"they_get,omitempty"`
	HoldDays     int    `json:"hold_days"`
	YearLimit    int    `json:"year_limit"`
	SignedUp     int    `json:"signed_up"`
	Coming       int    `json:"coming"`
	Given        int    `json:"given"`
	Earned       string `json:"earned,omitempty"`         // all rewards given
	CreditOnBill string `json:"credit_on_bill,omitempty"` // still to come off bills
	// Referrals, newest first.
	Referrals []ReferEntry `json:"referrals"`
}

// ReferEntry is one newcomer.
type ReferEntry struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "joined", "checking", "coming", "rewarded", "ended"
	Label  string `json:"label"`
	Detail string `json:"detail"`
	Reward string `json:"reward,omitempty"`
	Date   string `json:"date"` // when it signed up
}

// Refer makes the page. Add it with p.Page.
func Refer(m *referrals.Manager, o ReferOptions) *ReferPage {
	if o.TenantOf == nil {
		o.TenantOf = func(ctx *filament.Context) string { return ctx.Tenant() }
	}
	o.Newcomer, o.Newcomers = payment.Pick(o.Newcomer, "friend"), payment.Pick(o.Newcomers, "friends")
	pg := &ReferPage{m: m, o: o}
	pg.FlutterPageDef = filament.FlutterPage(ReferSlug, payment.Pick(o.NavigationLabel, "Refer a "+o.Newcomer)).
		Icon("gift").Group(o.NavigationGroup).Sort(o.NavigationSort).Visible(pg.visible)
	return pg
}

func (pg *ReferPage) visible(ctx *filament.Context) bool {
	if pg.o.Visible != nil && !pg.o.Visible(ctx) {
		return false
	}
	tenant := pg.o.TenantOf(ctx)
	if tenant == "" {
		return false
	}
	if pg.m.Active(ctx.GoContext(), tenant) {
		return true
	}
	_, n, err := pg.m.Referrals(ctx.GoContext(), referrals.Query{Referrer: tenant, PerPage: 1})
	return err == nil && n > 0
}

// ClientRoutes is the page's API.
func (pg *ReferPage) ClientRoutes() []filament.ClientRoute {
	return []filament.ClientRoute{{Method: http.MethodGet, Path: "/" + ReferSlug, Handle: func(ctx *filament.Context) error {
		st, err := pg.State(ctx)
		if err != nil {
			return err
		}
		return ctx.JSON(http.StatusOK, st)
	}}}
}

// State reads what the page shows.
func (pg *ReferPage) State(ctx *filament.Context) (*ReferState, error) {
	gctx, tenant := ctx.GoContext(), pg.o.TenantOf(ctx)
	st := &ReferState{Active: pg.m.Active(gctx, tenant), Newcomer: pg.o.Newcomer, Newcomers: pg.o.Newcomers, Referrals: []ReferEntry{}}
	terms, err := pg.m.Terms(gctx, pg.m.Currency(gctx, tenant))
	if err != nil {
		return nil, err
	}
	st.YouGet, st.TheyGet = pg.m.Text(terms.Referrer), pg.m.Text(terms.Friend)
	st.HoldDays, st.YearLimit = terms.HoldDays, terms.YearLimit
	if st.Active {
		mem, err := pg.m.Member(gctx, tenant)
		if err != nil {
			return nil, err
		}
		if mem.Blocked {
			st.Active = false
		} else {
			msg := "I'd like to invite you. Sign up with my link:"
			if st.TheyGet != "" {
				msg = "Sign up with my link and get " + st.TheyGet + ":"
			}
			if pg.o.Message != nil {
				msg = pg.o.Message(ctx, st.TheyGet)
			}
			st.Code, st.Link = mem.Code, pg.m.Link(mem)
			st.WhatsApp = "https://wa.me/?text=" + url.QueryEscape(strings.TrimSpace(msg+" "+st.Link))
			st.Share = widgets.NewShareWidget("Your link").Key("refer-share").Items(func(*filament.Context) []widgets.ShareItem {
				return []widgets.ShareItem{{Label: "Code: " + mem.Code, URL: st.Link, Message: msg}}
			}).ToWidgetDTO(ctx)
		}
	}
	list, n, err := pg.m.Referrals(gctx, referrals.Query{Referrer: tenant})
	if err != nil {
		return nil, err
	}
	st.SignedUp = n
	earned := map[string]referrals.Promise{}
	for _, r := range list {
		e := pg.entry(r)
		switch e.Status {
		case "coming", "checking":
			if r.Status == referrals.Coming {
				st.Coming++
			}
		case "rewarded":
			if r.ReferrerReward.Amount > 0 {
				st.Given++
				p := earned[r.ReferrerReward.Kind+r.ReferrerReward.Currency]
				p.Kind, p.Currency, p.Amount = r.ReferrerReward.Kind, r.ReferrerReward.Currency, p.Amount+r.ReferrerReward.Amount
				earned[p.Kind+p.Currency] = p
			}
		}
		st.Referrals = append(st.Referrals, e)
	}
	var texts []string
	for _, p := range earned {
		texts = append(texts, pg.m.Text(p))
	}
	slices.Sort(texts)
	st.Earned = strings.Join(texts, " + ")
	st.CreditOnBill = pg.m.CreditLeft(gctx, tenant)
	return st, nil
}

// entry says how far a newcomer is, without telling the customer about its
// payments or what staff are checking.
func (pg *ReferPage) entry(r *referrals.Referral) ReferEntry {
	e := ReferEntry{Name: payment.Pick(r.FriendName, "A new "+pg.o.Newcomer), Reward: pg.m.Text(r.ReferrerReward),
		Date: r.CreatedAt.Format(referralDay)}
	switch {
	case r.Status == referrals.Refused:
		e.Status, e.Label, e.Detail, e.Reward = "ended", "Not rewarded", "This sign-up doesn't count for a reward.", ""
	case r.Status == referrals.Rewarded && (r.ReferrerReward.Amount == 0 || !r.ReferrerReward.GivenAt.IsZero()):
		e.Status, e.Label, e.Detail = "rewarded", "Reward given", "Given on "+r.RewardedAt.Format(referralDay)+"."
		if e.Reward == "" {
			e.Label, e.Detail = "Done", "Became a customer."
		}
	case r.Review != "":
		e.Status, e.Label, e.Detail = "checking", "Being checked", "We check this sign-up before the reward is given."
	case r.Status == referrals.Joined:
		e.Status, e.Label, e.Detail = "joined", "Signed up", "Your reward starts when they pay their first bill."
	default:
		e.Status, e.Label = "coming", "Reward coming"
		e.Detail = "Comes on " + r.DueAt.Format(referralDay) + ", unless their payment is refunded."
	}
	return e
}

// ---- the platform's screens -----------------------------------------------------------

// ReferralsOptions configure the platform's screens.
type ReferralsOptions struct {
	NavigationGroup string // default "Billing"
	// CanSee and CanManage say who sees the referrals and who approves,
	// refuses and changes the rewards; default everybody on the panel.
	CanSee, CanManage func(ctx *filament.Context) bool
	// Currencies the money rewards are set in.
	Currencies []string
}

// ReferralRow is a referral as staff see it.
type ReferralRow struct {
	*referrals.Referral
	StatusKey      string `json:"status_key"`
	YouText        string `json:"referrer_reward_text"`
	FriendText     string `json:"friend_reward_text"`
	Signed         string `json:"signed"`
	Paid           string `json:"paid"`
	Due            string `json:"due"`
	Note           string `json:"note"`
	ReferrerActive bool   `json:"-"`
}

var referralLabels = map[string]string{"review": "To check", "joined": "Signed up", "coming": "Reward coming",
	"rewarded": "Reward given", "refused": "Refused"}

var referralColors = map[string]string{"review": "warning", "joined": "gray", "coming": "info", "rewarded": "success", "refused": "danger"}

// ReferralResources are the platform's screens.
type ReferralResources struct {
	Referrals *filament.BaseResource[*ReferralRow]
	Settings  *filament.BaseResource[*ReferralSettingsRow]
}

// Referrals adds the platform's screens: every referral, with Approve and
// Refuse, and the rewards.
func Referrals(p *filament.Panel, m *referrals.Manager, o ReferralsOptions) ReferralResources {
	o.NavigationGroup = payment.Pick(o.NavigationGroup, "Billing")
	all := func(*filament.Context) bool { return true }
	if o.CanSee == nil {
		o.CanSee = all
	}
	if o.CanManage == nil {
		o.CanManage = all
	}
	r := ReferralResources{Referrals: referralList(m, o), Settings: referralSettings(m, o)}
	p.Resource(r.Referrals).Resource(r.Settings)
	return r
}

func referralList(m *referrals.Manager, o ReferralsOptions) *filament.BaseResource[*ReferralRow] {
	row := func(ctx context.Context, r *referrals.Referral) *ReferralRow {
		out := &ReferralRow{Referral: r, StatusKey: string(r.Status), YouText: payment.Pick(m.Text(r.ReferrerReward), "–"),
			FriendText: payment.Pick(m.Text(r.FriendReward), "–"), Signed: r.CreatedAt.Format(referralDay),
			Note: payment.Pick(r.Review, r.LastError, r.Reason)}
		if r.Review != "" {
			out.StatusKey = "review"
		}
		if !r.PaidAt.IsZero() {
			out.Paid = r.PaidAt.Format(referralDay)
		}
		switch {
		case !r.ReferrerReward.GivenAt.IsZero():
			out.Due = "Given " + r.ReferrerReward.GivenAt.Format(referralDay)
		case r.Status == referrals.Coming:
			out.Due = r.DueAt.Format(referralDay)
		}
		if mem, err := m.ByCode(ctx, r.Code); err == nil {
			out.ReferrerActive = !mem.Blocked
		}
		return out
	}
	res := filament.NewResource[*ReferralRow](ReferralsSlug).
		ModelName("Referral").PluralModelName("Referrals").
		NavigationGroup(o.NavigationGroup).NavigationIcon("heroicon-gift").NavigationSort(20).
		RecordID(func(r *ReferralRow) string { return r.ID }).
		CanViewAny(o.CanSee).
		CanView(func(ctx *filament.Context, _ *ReferralRow) bool { return o.CanSee(ctx) }).
		CanCreate(func(*filament.Context) bool { return false }).
		CanEdit(func(*filament.Context, *ReferralRow) bool { return false }).
		CanDelete(func(*filament.Context, *ReferralRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.NavigationBadge(func(ctx *filament.Context) string {
		if !o.CanSee(ctx) {
			return ""
		}
		if _, n, err := m.Referrals(ctx.GoContext(), referrals.Query{Review: true, PerPage: 1}); err == nil && n > 0 {
			return strconv.Itoa(n)
		}
		return ""
	})
	may := func(ctx context.Context, _ *ReferralRow) bool {
		fc := filament.FromContext(ctx)
		return fc != nil && o.CanManage(fc)
	}
	res.Table(func(t *tables.Table[*ReferralRow]) *tables.Table[*ReferralRow] {
		return t.Columns(
			tables.TextColumn[*ReferralRow]("referrer_name").Label("Referred by").Weight("bold").Searchable(),
			tables.TextColumn[*ReferralRow]("friend_name").Label("New customer").Searchable(),
			tables.BadgeColumn[*ReferralRow]("status_key").Label("Status").Labels(referralLabels).Colors(referralColors),
			tables.TextColumn[*ReferralRow]("note").Label("Note"),
			tables.TextColumn[*ReferralRow]("signed").Label("Signed up"),
			tables.TextColumn[*ReferralRow]("paid").Label("Paid"),
			tables.TextColumn[*ReferralRow]("due").Label("Reward on"),
			tables.TextColumn[*ReferralRow]("referrer_reward_text").Label("Referrer gets"),
			tables.TextColumn[*ReferralRow]("friend_reward_text").Label("New customer gets"),
		).Filters(
			tables.SelectFilter("status").Label("Status").Options(referralLabels),
		).Actions(
			tables.Action[*ReferralRow]("approve").Label("Approve").Icon("heroicon-check-circle").Color("success").
				Visible(func(r *ReferralRow) bool { return r.StatusKey == "review" }).Authorize(may).
				RequiresConfirmation().
				ModalDescription("Both get what they were promised, once the new customer has paid and the wait is over.").
				Handle(func(ctx context.Context, r *ReferralRow, _ map[string]any) error {
					_, err := m.Approve(ctx, r.ID, actor(ctx))
					return referralErr(err)
				}).SuccessMessage("Approved"),
			tables.Action[*ReferralRow]("refuse").Label("Refuse").Icon("heroicon-x-circle").Color("danger").
				Visible(func(r *ReferralRow) bool {
					return r.Status == referrals.Joined || r.Status == referrals.Coming
				}).Authorize(may).
				ModalHeading("Refuse this referral?").
				ModalDescription("The customer who referred gets no reward. What the new customer already got stays.").
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(forms.Textarea("reason").Label("Why (only staff see this)").Rows(2).Required())
				}).
				Handle(func(ctx context.Context, r *ReferralRow, data map[string]any) error {
					_, err := m.Refuse(ctx, r.ID, actor(ctx), str(data["reason"]))
					return referralErr(err)
				}).SuccessMessage("Refused"),
			tables.Action[*ReferralRow]("block").Label("Stop this code").Icon("heroicon-no-symbol").
				Visible(func(r *ReferralRow) bool { return r.ReferrerActive }).Authorize(may).
				RequiresConfirmation().
				ModalDescription("The customer who referred can't bring anybody else. Referrals it made go on.").
				Handle(func(ctx context.Context, r *ReferralRow, _ map[string]any) error {
					return referralErr(m.Block(ctx, r.Referrer, true))
				}).SuccessMessage("The code is stopped"),
			tables.Action[*ReferralRow]("unblock").Label("Allow this code").Icon("heroicon-arrow-path").
				Visible(func(r *ReferralRow) bool { return !r.ReferrerActive }).Authorize(may).
				Handle(func(ctx context.Context, r *ReferralRow, _ map[string]any) error {
					return referralErr(m.Block(ctx, r.Referrer, false))
				}).SuccessMessage("The code works again"),
		)
	})
	res.OnList(func(ctx *filament.Context, search, _, _ string, page, perPage int, filters map[string]string) ([]*ReferralRow, int, error) {
		q := referrals.Query{Search: search, Page: page, PerPage: perPage}
		if s := filters["status"]; s == referralWaitingFilter {
			q.Review = true
		} else {
			q.Status = referrals.Status(s)
		}
		list, n, err := m.Referrals(ctx.GoContext(), q)
		if err != nil {
			return nil, 0, err
		}
		out := make([]*ReferralRow, len(list))
		for i, r := range list {
			out[i] = row(ctx.GoContext(), r)
		}
		return out, n, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*ReferralRow, error) {
		r, err := m.Referral(ctx.GoContext(), id)
		if errors.Is(err, referrals.ErrNotFound) {
			return nil, filament.ErrRecordNotFound
		}
		if err != nil {
			return nil, err
		}
		return row(ctx.GoContext(), r), nil
	})
	return res
}

func referralErr(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(strings.TrimPrefix(strings.TrimPrefix(err.Error(), "referrals: invalid: "), "referrals: "))
}

// ReferralSettingsRow is the one record of the settings screen.
type ReferralSettingsRow struct {
	ID       string `json:"id"`
	Enabled  string `json:"enabled_text"`
	Referrer string `json:"referrer_text"`
	Friend   string `json:"friend_text"`
	Hold     string `json:"hold_text"`

	data map[string]any
}

// MarshalJSON adds the form's fields.
func (r *ReferralSettingsRow) MarshalJSON() ([]byte, error) {
	out := map[string]any{"id": r.ID, "enabled_text": r.Enabled, "referrer_text": r.Referrer, "friend_text": r.Friend, "hold_text": r.Hold}
	for k, v := range r.data {
		out[k] = v
	}
	return json.Marshal(out)
}

func referralSettings(m *referrals.Manager, o ReferralsOptions) *filament.BaseResource[*ReferralSettingsRow] {
	kinds := map[string]string{"none": "Nothing"}
	for _, k := range m.Kinds() {
		kinds[k.Key] = k.Label
	}
	res := filament.NewResource[*ReferralSettingsRow](ReferralSettingsSlug).
		ModelName("Referral rewards").PluralModelName("Referral rewards").
		NavigationGroup(o.NavigationGroup).NavigationIcon("heroicon-adjustments-horizontal").NavigationSort(21).
		RecordID(func(r *ReferralSettingsRow) string { return r.ID }).
		CanViewAny(o.CanManage).
		CanView(func(ctx *filament.Context, _ *ReferralSettingsRow) bool { return o.CanManage(ctx) }).
		CanCreate(func(*filament.Context) bool { return false }).
		CanEdit(func(ctx *filament.Context, _ *ReferralSettingsRow) bool { return o.CanManage(ctx) }).
		CanDelete(func(*filament.Context, *ReferralSettingsRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	side := func(name, heading, kindLabel string) forms.Component {
		fields := []forms.Component{forms.Select(name + "_kind").Label(kindLabel).Required().Options(kinds)}
		for _, k := range m.Kinds() {
			for _, cur := range o.unitsOf(k) {
				label := k.Label
				if cur != "" {
					label = "Amount in " + cur
				}
				fields = append(fields, forms.TextInput(amountField(name, k.Key, cur)).Label(label).Numeric().
					VisibleWhen(name+"_kind", k.Key))
			}
		}
		return forms.Section(heading).Columns(2).Schema(fields...)
	}
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(
			forms.Toggle("enabled").Label("Customers can refer others").
				HelperText("Switching it off stops new referrals. Rewards already promised are still given."),
			side("referrer", "The customer who refers", "Gets"),
			side("friend", "The new customer", "Gets"),
			forms.Section("Rules").Columns(3).Schema(
				forms.TextInput("hold_days").Label("Days to wait after the new customer pays").Numeric().Required().
					HelperText("A refund in these days cancels the reward."),
				forms.TextInput("year_limit").Label("Rewards a customer gets in 12 months").Numeric().Required().
					HelperText("More than this wait for you to approve. 0 for no limit."),
				forms.TextInput("link_days").Label("Days an opened link counts").Numeric().Required(),
			),
		)
	})
	res.Table(func(t *tables.Table[*ReferralSettingsRow]) *tables.Table[*ReferralSettingsRow] {
		return t.Columns(
			tables.BadgeColumn[*ReferralSettingsRow]("enabled_text").Label("Referrals").
				Colors(map[string]string{"On": "success", "Off": "gray"}),
			tables.TextColumn[*ReferralSettingsRow]("referrer_text").Label("Customer who refers gets").Weight("bold"),
			tables.TextColumn[*ReferralSettingsRow]("friend_text").Label("New customer gets").Weight("bold"),
			tables.TextColumn[*ReferralSettingsRow]("hold_text").Label("Wait"),
		).Actions(tables.EditAction[*ReferralSettingsRow]())
	})
	find := func(ctx *filament.Context) (*ReferralSettingsRow, error) {
		if !o.CanManage(ctx) {
			return nil, filament.ErrRecordNotFound
		}
		s, err := m.Settings(ctx.GoContext())
		if err != nil {
			return nil, err
		}
		r := &ReferralSettingsRow{ID: referralSettingsID, Enabled: "Off", Hold: fmt.Sprintf("%d days", s.HoldDays),
			data: map[string]any{"enabled": s.Enabled, "hold_days": s.HoldDays, "year_limit": s.YearLimit, "link_days": s.LinkDays}}
		if s.Enabled {
			r.Enabled = "On"
		}
		for name, rw := range map[string]referrals.Reward{"referrer": s.Referrer, "friend": s.Friend} {
			r.data[name+"_kind"] = payment.Pick(rw.Kind, "none")
			var texts []string
			for _, k := range m.Kinds() {
				if k.Key != rw.Kind {
					continue
				}
				for _, cur := range o.unitsOf(k) {
					n := rw.Amounts[cur]
					if n <= 0 {
						continue
					}
					v := float64(n)
					if k.Money {
						v /= 100
					}
					r.data[amountField(name, k.Key, cur)] = v
					texts = append(texts, m.Text(referrals.Promise{Kind: k.Key, Amount: n, Currency: cur}))
				}
			}
			text := payment.Pick(strings.Join(texts, " or "), "Nothing")
			if name == "referrer" {
				r.Referrer = text
			} else {
				r.Friend = text
			}
		}
		return r, nil
	}
	res.OnList(func(ctx *filament.Context, _, _, _ string, _, _ int, _ map[string]string) ([]*ReferralSettingsRow, int, error) {
		if !o.CanManage(ctx) {
			return nil, 0, nil
		}
		r, err := find(ctx)
		if err != nil {
			return nil, 0, err
		}
		return []*ReferralSettingsRow{r}, 1, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*ReferralSettingsRow, error) {
		if id != referralSettingsID {
			return nil, filament.ErrRecordNotFound
		}
		return find(ctx)
	})
	res.OnUpdate(func(ctx *filament.Context, _ string, data map[string]any) error {
		err := m.UpdateSettings(ctx.GoContext(), func(s *referrals.Settings) error {
			if v, ok := data["enabled"]; ok {
				s.Enabled = truthy(v)
			}
			for field, at := range map[string]*int{"hold_days": &s.HoldDays, "year_limit": &s.YearLimit, "link_days": &s.LinkDays} {
				v, ok := data[field]
				if !ok {
					continue
				}
				n, err := strconv.ParseFloat(str(v), 64)
				if err != nil || n < 0 || n > 3650 || n != math.Trunc(n) || (field == "link_days" && n < 1) {
					return fieldErr(field, errors.New("Enter a whole number."))
				}
				*at = int(n)
			}
			for name, rw := range map[string]*referrals.Reward{"referrer": &s.Referrer, "friend": &s.Friend} {
				if err := o.fillReward(m, name, rw, data); err != nil {
					return err
				}
			}
			return nil
		})
		var bad *forms.ValidationError
		if errors.As(err, &bad) {
			return bad
		}
		return referralErr(err)
	})
	return res
}

// unitsOf are the currencies a kind's amounts are set in ("" for no money).
func (o ReferralsOptions) unitsOf(k referrals.Kind) []string {
	if k.Money {
		return o.Currencies
	}
	return []string{""}
}

func amountField(side, kind, currency string) string {
	if currency == "" {
		return side + "_" + kind
	}
	return side + "_" + kind + "_" + strings.ToLower(currency)
}

// fillReward puts the submitted fields in rw. Amounts in currencies the form
// doesn't have are kept.
func (o ReferralsOptions) fillReward(m *referrals.Manager, side string, rw *referrals.Reward, data map[string]any) error {
	if v, ok := data[side+"_kind"]; ok {
		kind := str(v)
		if kind == "none" {
			*rw = referrals.Reward{}
			return nil
		}
		if kind != rw.Kind {
			*rw = referrals.Reward{Kind: kind}
		}
	}
	if rw.Amounts == nil {
		rw.Amounts = map[string]int64{}
	}
	for _, k := range m.Kinds() {
		if k.Key != rw.Kind {
			continue
		}
		any, last := false, ""
		for _, cur := range o.unitsOf(k) {
			field := amountField(side, k.Key, cur)
			last = field
			if v, ok := data[field]; ok {
				t := strings.ReplaceAll(str(v), ",", "")
				if t == "" {
					t = "0"
				}
				n, err := strconv.ParseFloat(t, 64)
				if k.Money {
					n = math.Round(n * 100)
				}
				if err != nil || n < 0 || n > 1e12 || n != math.Trunc(n) {
					return fieldErr(field, errors.New("Enter an amount."))
				}
				if rw.Amounts[cur] = int64(n); n == 0 {
					delete(rw.Amounts, cur)
				}
			}
			any = any || rw.Amounts[cur] > 0
		}
		if !any && last != "" {
			return fieldErr(amountField(side, k.Key, o.unitsOf(k)[0]), errors.New("Enter an amount above zero, or choose Nothing."))
		}
	}
	return nil
}
