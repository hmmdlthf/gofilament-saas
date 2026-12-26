package panels

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/infolists"
	"github.com/golaravel/gofilament/pkg/tables"
	"github.com/hmmdlthf/golaravel/pkg/payment"
)

// OfferRow is an offer as the panel shows it.
type OfferRow struct {
	*saas.Offer
	Deals      []map[string]any `json:"deals"`
	DealsText  string           `json:"deals_text"`
	State      string           `json:"state"`
	OpensText  string           `json:"opens_text"`
	ClosesText string           `json:"closes_text"`
	LeftText   string           `json:"left_text"`
	TakenText  string           `json:"taken_text"`
	Lasts      string           `json:"lasts"`
	Link       string           `json:"link"`
}

var (
	offerColors = map[string]string{"scheduled": "info", "live": "success", "paused": "warning", "full": "gray", "closed": "gray"}
	offerLabels = map[string]string{"scheduled": "Not open yet", "live": "Open", "paused": "Paused", "full": "Fully taken", "closed": "Closed"}
	dealLabels  = map[string]string{"price": "New price", "percent": "Percent off", "amount": "Amount off"}
	extendBy    = []forms.Option{{Value: "1h", Label: "1 hour"}, {Value: "3h", Label: "3 hours"}, {Value: "6h", Label: "6 hours"},
		{Value: "12h", Label: "12 hours"}, {Value: "24h", Label: "24 hours"}, {Value: "48h", Label: "2 days"},
		{Value: "72h", Label: "3 days"}, {Value: "168h", Label: "1 week"}}
	notKey = regexp.MustCompile(`[^a-z0-9]+`)
)

const offerTime = "2 Jan 2006, 15:04"

// leftText is how long until t: "2 days 3 hours left".
func leftText(now, t time.Time) string {
	d := t.Sub(now)
	if d <= 0 {
		return ""
	}
	unit := func(n int, s string) string {
		if n == 1 {
			return "1 " + s
		}
		return strconv.Itoa(n) + " " + s + "s"
	}
	days, hours, mins := int(d.Hours())/24, int(d.Hours())%24, int(d.Minutes())%60
	switch {
	case days > 0 && hours > 0:
		return unit(days, "day") + " " + unit(hours, "hour") + " left"
	case days > 0:
		return unit(days, "day") + " left"
	case hours > 0 && mins > 0:
		return unit(hours, "hour") + " " + unit(mins, "minute") + " left"
	case hours > 0:
		return unit(hours, "hour") + " left"
	}
	return unit(max(mins, 1), "minute") + " left"
}

func offerRow(ctx context.Context, b *saas.Billing, o AdminOptions, of *saas.Offer) *OfferRow {
	now := b.Now()
	r := &OfferRow{Offer: of, State: string(of.State(now)), OpensText: "At once", ClosesText: of.EndsAt.In(o.Location).Format(offerTime),
		LeftText: leftText(now, of.EndsAt), TakenText: strconv.Itoa(of.Taken), Lasts: fmt.Sprintf("%d months", of.Months)}
	if of.Months == 1 {
		r.Lasts = "1 month"
	}
	if !of.StartsAt.IsZero() {
		r.OpensText = of.StartsAt.In(o.Location).Format(offerTime)
	}
	if of.MaxTaken > 0 {
		r.TakenText += fmt.Sprintf(" of %d", of.MaxTaken)
	}
	if o.OfferLink != nil {
		r.Link = o.OfferLink(of)
	}
	var parts []string
	for _, d := range of.Deals {
		item := map[string]any{"price_id": d.PriceID, "kind": string(d.Kind), "value": strconv.FormatInt(d.Value, 10)}
		if p, err := b.Price(ctx, d.PriceID); err == nil {
			if d.Kind != saas.DealPercent {
				item["value"] = payment.Decimal(d.Value, p.Currency)
			}
			name := ""
			if pl, err := b.Plan(ctx, p.PlanID); err == nil {
				name = pl.Name + ": "
			}
			amount, _ := of.Amount(p)
			lower := *p
			lower.Amount = amount
			parts = append(parts, name+lower.Label()+" instead of "+payment.FormatMoney(p.Amount, p.Currency))
		}
		r.Deals = append(r.Deals, item)
	}
	r.DealsText = strings.Join(parts, " · ")
	return r
}

// offerAt reads a date and time field: with its zone from the apps, or a
// clock time in loc from a web form.
func offerAt(v any, loc *time.Location) (time.Time, error) {
	s := str(v)
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	for _, l := range []string{"2006-01-02T15:04", "2006-01-02T15:04:05", "2006-01-02 15:04", "2006-01-02 15:04:05"} {
		if t, err := time.ParseInLocation(l, s, loc); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, errors.New("choose a date and time")
}

// offerPrices are the prices an offer can lower.
func offerPriceOptions(b *saas.Billing) forms.OptionsFunc {
	return func(ctx context.Context) []forms.Option {
		var out []forms.Option
		for _, o := range priceOptions(b, false)(ctx) {
			if p, err := b.Price(ctx, o.Value); err == nil && p.Collection != saas.CollectGateway && p.Amount > 0 {
				out = append(out, o)
			}
		}
		return out
	}
}

func offerDeals(ctx context.Context, b *saas.Billing, v any) ([]saas.OfferDeal, error) {
	rows, _ := v.([]any)
	var out []saas.OfferDeal
	for _, r := range rows {
		m, _ := r.(map[string]any)
		d := saas.OfferDeal{PriceID: str(m["price_id"]), Kind: saas.DealKind(payment.Pick(str(m["kind"]), "price"))}
		p, err := b.Price(ctx, d.PriceID)
		if err != nil {
			return nil, errors.New("choose a plan for every line")
		}
		if d.Kind == saas.DealPercent {
			d.Value, err = strconv.ParseInt(strings.TrimSuffix(str(m["value"]), "%"), 10, 64)
		} else {
			d.Value, err = payment.ParseDecimal(str(m["value"]), p.Currency)
		}
		if err != nil {
			return nil, errors.New("enter a number for every plan, e.g. 1500")
		}
		out = append(out, d)
	}
	return out, nil
}

// OffersResource is "Offers": limited-time lower prices for new
// subscriptions, with their closing time.
func OffersResource(b *saas.Billing, opts ...AdminOptions) *filament.BaseResource[*OfferRow] {
	var o AdminOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	if o.Location == nil {
		o.Location = time.UTC
	}
	res := filament.NewResource[*OfferRow]("offers").
		ModelName("Offer").PluralModelName("Offers").
		NavigationGroup(Group).NavigationIcon("heroicon-gift").NavigationSort(12).
		RecordID(func(r *OfferRow) string { return r.ID }).
		CanDelete(func(*filament.Context, *OfferRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*OfferRow]) *tables.Table[*OfferRow] {
		return t.Columns(
			tables.TextColumn[*OfferRow]("name").Label("Name").Weight("bold"),
			tables.BadgeColumn[*OfferRow]("state").Label("Status").Colors(offerColors).Labels(offerLabels),
			tables.TextColumn[*OfferRow]("closes_text").Label("Closes"),
			tables.TextColumn[*OfferRow]("left_text").Label("Time left"),
			tables.TextColumn[*OfferRow]("deals_text").Label("Prices"),
			tables.TextColumn[*OfferRow]("lasts").Label("Price lasts"),
			tables.TextColumn[*OfferRow]("taken_text").Label("Taken"),
			tables.IconColumn[*OfferRow]("public").Label("On the website").Boolean(),
		).Actions(append([]*tables.TableAction[*OfferRow]{tables.ViewAction[*OfferRow](), tables.EditAction[*OfferRow]()}, offerActions(b, o)...)...)
	})
	res.Form(func(f *forms.Form) *forms.Form {
		opens := forms.DateTimePicker("starts_at").Label("Opens")
		opens.HelperText("Blank opens it at once.")
		closes := forms.DateTimePicker("ends_at").Label("Closes").Required()
		closes.HelperText("The same moment for everyone. You can extend it later, even after it has closed.")
		return f.Schema(
			forms.Section("Offer").Columns(2).Schema(
				forms.TextInput("name").Label("Name").Required().HelperText("Shown on the website and on bills, e.g. Christmas offer"),
				forms.TextInput("key").Label("Link name").HelperText("Used in the offer's link, e.g. christmas. Blank makes one from the name."),
				forms.Textarea("message").Label("Message on the website"),
				forms.TextInput("months").Label("Months at the offer price").Numeric().Required().Default("12").
					HelperText("Counted from the first bill, after the free trial. Then the normal price."),
			),
			forms.Section("When").Columns(2).Schema(opens, closes),
			forms.Section("Prices").Schema(
				forms.Repeater("deals").Label("Plans in the offer").MinItems(1).AddActionLabel("Add a plan").Grid(3).Schema(
					forms.Select("price_id").Label("Plan").Required().OptionsUsing(offerPriceOptions(b)),
					forms.Select("kind").Label("How").Required().Default("price").Options(dealLabels),
					forms.TextInput("value").Label("Price, percent or amount").Required(),
				),
			),
			forms.Section("Who gets it").Columns(2).Schema(
				forms.Toggle("public").Label("Show on the website").Default(true).
					HelperText("Off: only people with the link get it."),
				forms.TextInput("max_taken").Label("Only for the first").Numeric().HelperText("How many customers can take it. Blank is no limit."),
				forms.Toggle("with_referral").Label("Can be combined with a referral reward").
					HelperText("Off: a new customer who takes this offer gets no referral reward as well. The one who referred them still does."),
			),
		)
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(infolists.Section("Offer").Columns(3).Schema(
			infolists.TextEntry("name").Label("Name").Weight("bold"),
			infolists.BadgeEntry("state").Colors(offerColors),
			infolists.TextEntry("taken_text").Label("Taken"),
			infolists.TextEntry("opens_text").Label("Opens"),
			infolists.TextEntry("closes_text").Label("Closes"),
			infolists.TextEntry("left_text").Label("Time left"),
			infolists.TextEntry("deals_text").Label("Prices"),
			infolists.TextEntry("lasts").Label("Price lasts"),
			infolists.TextEntry("message").Label("Message"),
			infolists.TextEntry("link").Label("Link to share").Copyable(),
		))
	})
	save := func(ctx context.Context, id string, data map[string]any) error {
		of := &saas.Offer{ID: id, Name: str(data["name"]), Key: str(data["key"]), Message: str(data["message"]),
			Public: truthy(data["public"]), WithReferral: truthy(data["with_referral"])}
		if id != "" {
			old, err := b.Offer(ctx, id)
			if err != nil {
				return errNoRecord
			}
			of.Paused = old.Paused
		}
		if of.Key == "" {
			of.Key = strings.Trim(notKey.ReplaceAllString(strings.ToLower(of.Name), "-"), "-")
		}
		var err error
		if of.Months, err = strconv.Atoi(str(data["months"])); err != nil {
			return fieldErr("months", errors.New("enter a number of months"))
		}
		if v := str(data["max_taken"]); v != "" {
			if of.MaxTaken, err = strconv.Atoi(v); err != nil {
				return fieldErr("max_taken", errors.New("enter a whole number"))
			}
		}
		if of.StartsAt, err = offerAt(data["starts_at"], o.Location); err != nil {
			return fieldErr("starts_at", err)
		}
		if of.EndsAt, err = offerAt(data["ends_at"], o.Location); err != nil {
			return fieldErr("ends_at", err)
		}
		if id == "" && !of.EndsAt.After(b.Now()) {
			return fieldErr("ends_at", errors.New("choose a closing time that is still to come"))
		}
		if of.Deals, err = offerDeals(ctx, b, data["deals"]); err != nil {
			return fieldErr("deals", err)
		}
		if _, err = b.SaveOffer(ctx, of); err != nil {
			field := "deals"
			switch msg := err.Error(); {
			case strings.Contains(msg, "link name"):
				field = "key"
			case strings.Contains(msg, "closing time"):
				field = "ends_at"
			case strings.Contains(msg, "months"):
				field = "months"
			case strings.Contains(msg, "limit"):
				field = "max_taken"
			}
			return fieldErr(field, err)
		}
		return nil
	}
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error { return save(ctx.GoContext(), "", data) })
	res.OnUpdate(func(ctx *filament.Context, id string, data map[string]any) error {
		return save(ctx.GoContext(), id, data)
	})
	res.OnList(func(ctx *filament.Context, search, _, _ string, page, perPage int, _ map[string]string) ([]*OfferRow, int, error) {
		list, err := b.Offers(ctx.GoContext())
		if err != nil {
			return nil, 0, err
		}
		rows := []*OfferRow{}
		for _, of := range list {
			if strings.Contains(strings.ToLower(of.Key+" "+of.Name), strings.ToLower(search)) {
				rows = append(rows, offerRow(ctx.GoContext(), b, o, of))
			}
		}
		return pageSlice(rows, page, perPage), len(rows), nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*OfferRow, error) {
		of, err := b.Offer(ctx.GoContext(), id)
		if err != nil {
			return nil, errNoRecord
		}
		return offerRow(ctx.GoContext(), b, o, of), nil
	})
	return res
}

func offerActions(b *saas.Billing, o AdminOptions) []*tables.TableAction[*OfferRow] {
	open := func(r *OfferRow) bool { return r.State != string(saas.OfferClosed) }
	return []*tables.TableAction[*OfferRow]{
		tables.Action[*OfferRow]("extend").Label("Extend").Icon("heroicon-clock").Color("primary").
			ModalHeading("Extend the offer").
			ModalDescription("Move the closing time for everyone. A closed offer opens again.").
			Form(func(f *forms.Form) *forms.Form {
				by := forms.Select("by").Label("By").OptionsUsing(func(context.Context) []forms.Option { return extendBy })
				by.HelperText("Added to the closing time, or to now when it has closed.")
				at := forms.DateTimePicker("ends_at").Label("Or a new closing time")
				return f.Schema(by, at)
			}).
			Handle(func(ctx context.Context, r *OfferRow, data map[string]any) error {
				at, err := offerAt(data["ends_at"], o.Location)
				if err != nil {
					return fieldErr("ends_at", err)
				}
				if at.IsZero() {
					by, err := time.ParseDuration(str(data["by"]))
					if err != nil || by <= 0 {
						return fieldErr("by", errors.New("choose how long, or a new closing time"))
					}
					at = r.EndsAt
					if now := b.Now(); at.Before(now) {
						at = now
					}
					at = at.Add(by)
				} else if !at.After(b.Now()) {
					return fieldErr("ends_at", errors.New("choose a closing time that is still to come"))
				}
				_, err = b.SetOfferEnd(ctx, r.ID, at)
				return plainErr(err)
			}).SuccessMessage("Closing time moved"),
		tables.Action[*OfferRow]("pause").Label("Pause").Icon("heroicon-pause").Color("warning").
			Visible(func(r *OfferRow) bool { return open(r) && !r.Paused }).
			RequiresConfirmation().ModalDescription("Nobody new can take the offer until you resume it. The closing time stays the same.").
			Handle(func(ctx context.Context, r *OfferRow, _ map[string]any) error {
				_, err := b.PauseOffer(ctx, r.ID, true)
				return plainErr(err)
			}).SuccessMessage("Paused"),
		tables.Action[*OfferRow]("resume").Label("Resume").Icon("heroicon-play").Color("success").
			Visible(func(r *OfferRow) bool { return r.Paused }).
			Handle(func(ctx context.Context, r *OfferRow, _ map[string]any) error {
				_, err := b.PauseOffer(ctx, r.ID, false)
				return plainErr(err)
			}).SuccessMessage("The offer is on again"),
		tables.Action[*OfferRow]("close").Label("Close now").Icon("heroicon-x-circle").Color("danger").
			Visible(open).
			RequiresConfirmation().ModalDescription("The offer closes for everyone now. Customers who already have it keep their price.").
			Handle(func(ctx context.Context, r *OfferRow, _ map[string]any) error {
				_, err := b.SetOfferEnd(ctx, r.ID, b.Now())
				return plainErr(err)
			}).SuccessMessage("Closed"),
	}
}

// offerSubscriptionActions give a subscription an offer and take it back
// (staff only).
func offerSubscriptionActions(b *saas.Billing) []*tables.TableAction[*SubscriptionRow] {
	return []*tables.TableAction[*SubscriptionRow]{
		tables.Action[*SubscriptionRow]("give_offer").Label("Give an offer").Icon("heroicon-gift").
			Visible(func(s *SubscriptionRow) bool {
				return s.Status.Live() && s.BilledTo == "" && s.Collection != saas.CollectGateway && !s.HasOffer
			}).
			ModalHeading("Give an offer").
			ModalDescription("The lower price starts with the next bill. Closed offers can be given too.").
			Form(func(f *forms.Form) *forms.Form {
				return f.Schema(forms.Select("offer_id").Label("Offer").Required().OptionsUsing(func(ctx context.Context) []forms.Option {
					list, _ := b.Offers(ctx)
					var out []forms.Option
					for _, of := range list {
						r := offerRow(ctx, b, AdminOptions{Location: time.UTC}, of)
						out = append(out, forms.Option{Value: of.ID, Label: of.Name, Description: r.DealsText + " · " + r.Lasts})
					}
					return out
				}))
			}).
			Handle(func(ctx context.Context, s *SubscriptionRow, data map[string]any) error {
				_, err := b.GiveOffer(ctx, s.ID, str(data["offer_id"]))
				return plainErr(err)
			}).SuccessMessage("Offer given"),
		tables.Action[*SubscriptionRow]("end_offer").Label("End the offer").Icon("heroicon-x-mark").Color("danger").
			Visible(func(s *SubscriptionRow) bool { return s.HasOffer && s.CurrentPeriodEnd.Before(s.Offer.Until) }).
			RequiresConfirmation().ModalDescription("The next bill is at the normal price. The period already billed stays as it is.").
			Handle(func(ctx context.Context, s *SubscriptionRow, _ map[string]any) error {
				_, err := b.EndOffer(ctx, s.ID)
				return plainErr(err)
			}).SuccessMessage("The offer ends with this period"),
	}
}

// priceText is what a subscription pays: its price, or the offer price with
// when it goes back to normal.
func priceText(ctx context.Context, b *saas.Billing, s *saas.Subscription, pr *saas.Price) (string, bool) {
	amount, until, then, ok := b.OfferPrice(ctx, s)
	if !ok {
		return b.PriceFor(ctx, s, pr, s.CurrentPeriodStart).Label(), false
	}
	lower := *pr
	lower.Amount = amount
	if s.Status != saas.Trialing && s.CurrentPeriodStart.Before(s.Offer.From) {
		return fmt.Sprintf("%s, then %s from %s to %s (%s)", pr.Label(), payment.FormatMoney(amount, pr.Currency),
			s.Offer.From.Format(timeLayout), until.Format(timeLayout), s.Offer.Name), true
	}
	return fmt.Sprintf("%s until %s, then %s (%s)", lower.Label(), until.Format(timeLayout),
		payment.FormatMoney(then.Amount, pr.Currency), s.Offer.Name), true
}
