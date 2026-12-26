package panels

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/infolists"
	"github.com/golaravel/gofilament/pkg/tables"
	"github.com/hmmdlthf/golaravel/pkg/payment"
)

// CustomerOptions configure the customer billing screens.
type CustomerOptions struct {
	// TenantOf is the tenant the request bills; default the panel's tenant
	// (ctx.Tenant()).
	TenantOf func(ctx *filament.Context) string
	// NewCustomer fills in a tenant's billing details the first time it
	// picks a plan; default the tenant's name and the user's email.
	NewCustomer func(ctx *filament.Context) saas.Customer
	// NavigationGroup of the screens; default "Billing".
	NavigationGroup string
}

func (o CustomerOptions) defaults() CustomerOptions {
	if o.TenantOf == nil {
		o.TenantOf = func(ctx *filament.Context) string { return ctx.Tenant() }
	}
	if o.NewCustomer == nil {
		o.NewCustomer = func(ctx *filament.Context) saas.Customer {
			c := saas.Customer{}
			if t := ctx.TenantRecord(); t != nil {
				c.Name = t.GetTenantName()
			}
			if u := ctx.User(); u != nil {
				if e, ok := u.(interface{ GetEmail() string }); ok {
					c.Email = e.GetEmail()
				}
			}
			return c
		}
	}
	return o
}

// CustomerResources are the tenant's billing screens.
type CustomerResources struct {
	Subscription *filament.BaseResource[*SubscriptionRow]
	Plans        *filament.BaseResource[*PlanChoiceRow]
	Addons       *filament.BaseResource[*CustomerAddonRow]
	Invoices     *filament.BaseResource[*InvoiceRow]
}

// Customer adds the billing screens to the tenants' own panel: their
// subscription (change plan, cancel, keep, pay, card), the plans they can
// choose, and their invoices.
func Customer(p *filament.Panel, b *saas.Billing, opts ...CustomerOptions) CustomerResources {
	var o CustomerOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	o = o.defaults()
	group := payment.Pick(o.NavigationGroup, "Billing")
	r := CustomerResources{Subscription: mySubscription(b, o, group), Plans: planChoices(b, o, group),
		Addons: addonChoices(b, o, group), Invoices: InvoicesResource(b, o.TenantOf).NavigationGroup(group)}
	p.Resource(r.Subscription).Resource(r.Plans).Resource(r.Addons).Resource(r.Invoices)
	return r
}

func mySubscription(b *saas.Billing, o CustomerOptions, group string) *filament.BaseResource[*SubscriptionRow] {
	res := filament.NewResource[*SubscriptionRow]("billing").
		ModelName("Subscription").PluralModelName("Subscription").
		NavigationGroup(group).NavigationIcon("heroicon-credit-card").NavigationSort(1).
		RecordID(func(s *SubscriptionRow) string { return s.ID }).
		CanCreate(func(*filament.Context) bool { return false }).
		CanEdit(func(*filament.Context, *SubscriptionRow) bool { return false }).
		CanDelete(func(*filament.Context, *SubscriptionRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*SubscriptionRow]) *tables.Table[*SubscriptionRow] {
		acts := append([]*tables.TableAction[*SubscriptionRow]{tables.ViewAction[*SubscriptionRow]()}, subscriptionActions(b, true)...)
		acts = append(acts, tables.Action[*SubscriptionRow]("card").Label("Card").Icon("heroicon-credit-card").
			Visible(func(s *SubscriptionRow) bool { return s.CardLink != "" }).
			URL(func(s *SubscriptionRow) string { return s.CardLink }))
		return t.Columns(
			tables.TextColumn[*SubscriptionRow]("plan_name").Label("Plan").Weight("bold"),
			tables.TextColumn[*SubscriptionRow]("addons_text").Label("Add-ons"),
			tables.TextColumn[*SubscriptionRow]("price_text").Label("Price"),
			tables.BadgeColumn[*SubscriptionRow]("status").Label("Status").Colors(statusColors).Labels(statusLabels),
			tables.TextColumn[*SubscriptionRow]("renews").Label("Next"),
			tables.TextColumn[*SubscriptionRow]("pending_text").Label("Scheduled change"),
		).Actions(acts...)
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(infolists.Section("Your subscription").Columns(3).Schema(
			infolists.TextEntry("plan_name").Label("Plan").Weight("bold"),
			infolists.TextEntry("addons_text").Label("Add-ons"),
			infolists.BadgeEntry("status").Colors(statusColors),
			infolists.TextEntry("price_text").Label("Price"),
			infolists.TextEntry("period_text").Label("Current period"),
			infolists.TextEntry("renews").Label("Next"),
			infolists.TextEntry("pending_text").Label("Scheduled change"),
			infolists.TextEntry("card_text").Label("Card"),
			infolists.TextEntry("last_failure").Label("Payment problem"),
		))
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*SubscriptionRow, int, error) {
		tenant := o.TenantOf(ctx)
		if tenant == "" {
			return nil, 0, nil
		}
		list, _, err := b.Subscriptions(ctx.GoContext(), saas.SubscriptionQuery{TenantID: tenant})
		if err != nil {
			return nil, 0, err
		}
		// what matters now: live or incomplete subscriptions, then the latest
		// ended one
		var keep []*saas.Subscription
		for _, s := range list {
			if s.Status.Live() || s.Status == saas.Incomplete {
				keep = append(keep, s)
			}
		}
		if len(keep) == 0 && len(list) > 0 {
			keep = list[:1]
		}
		rows := customerSubRows(ctx.GoContext(), b, keep)
		return pageOf(rows, page, perPage), len(rows), nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*SubscriptionRow, error) {
		s, err := b.Subscription(ctx.GoContext(), id)
		if err != nil || s.TenantID == "" || s.TenantID != o.TenantOf(ctx) {
			return nil, fmt.Errorf("record not found")
		}
		return customerSubRows(ctx.GoContext(), b, []*saas.Subscription{s})[0], nil
	})
	res.NavigationBadge(func(ctx *filament.Context) string {
		if s, err := b.LiveSubscription(ctx.GoContext(), o.TenantOf(ctx)); err == nil && s.Status == saas.PastDue {
			return "!" // payment problem
		}
		return ""
	})
	return res
}

// CustomerAddonRow is an add-on as the tenant's billing portal shows it.
type CustomerAddonRow struct {
	ID          string `json:"id"`
	Key         string `json:"key"`
	Name        string `json:"name"`
	Description string `json:"description"`
	PriceText   string `json:"price_text"`
	Status      string `json:"status"` // "included", "active", "owned", "to_pay", "confirming", "available"
	SubID       string `json:"-"`
	CanToggle   bool   `json:"-"`
	CanBuy      bool   `json:"-"` // a one-time add-on
	PayURL      string `json:"-"`
}

func addonChoices(b *saas.Billing, o CustomerOptions, group string) *filament.BaseResource[*CustomerAddonRow] {
	res := filament.NewResource[*CustomerAddonRow]("addon-choices").
		ModelName("Add-on").PluralModelName("Add-ons").
		NavigationGroup(group).NavigationIcon("heroicon-squares-plus").NavigationSort(3).
		RecordID(func(r *CustomerAddonRow) string { return r.Key }).
		CanCreate(func(*filament.Context) bool { return false }).
		CanEdit(func(*filament.Context, *CustomerAddonRow) bool { return false }).
		CanDelete(func(*filament.Context, *CustomerAddonRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })

	statusLabels := map[string]string{"included": "Included in plan", "active": "Active", "owned": "Yours to keep", "to_pay": "To pay", "confirming": "Payment being checked", "available": "Available"}
	statusColors := map[string]string{"included": "success", "active": "primary", "owned": "success", "to_pay": "warning", "confirming": "info", "available": "gray"}

	res.Table(func(t *tables.Table[*CustomerAddonRow]) *tables.Table[*CustomerAddonRow] {
		return t.Columns(
			tables.TextColumn[*CustomerAddonRow]("name").Label("Add-on").Weight("bold"),
			tables.TextColumn[*CustomerAddonRow]("description").Label("Details"),
			tables.TextColumn[*CustomerAddonRow]("price_text").Label("Price"),
			tables.BadgeColumn[*CustomerAddonRow]("status").Label("Status").Labels(statusLabels).Colors(statusColors),
		).Actions(
			tables.Action[*CustomerAddonRow]("add").Label("Add to subscription").Icon("heroicon-plus-circle").Color("primary").
				Visible(func(r *CustomerAddonRow) bool { return r.Status == "available" && r.CanToggle }).
				Handle(func(ctx context.Context, r *CustomerAddonRow, _ map[string]any) error {
					sub, err := b.Subscription(ctx, r.SubID)
					if err != nil {
						return plainErr(err)
					}
					if slices.Contains(sub.Addons, r.Key) {
						return nil
					}
					next := append(slices.Clone(sub.Addons), r.Key)
					_, err = b.SetSubscriptionAddons(ctx, sub.ID, next)
					return plainErr(err)
				}).SuccessMessage("Add-on added to your subscription"),
			tables.Action[*CustomerAddonRow]("buy").Label("Buy").Icon("heroicon-shopping-cart").Color("primary").
				Visible(func(r *CustomerAddonRow) bool { return r.Status == "available" && r.CanBuy }).
				RequiresConfirmation().
				ModalDescription("You get an invoice, paid once. The add-on is yours as soon as it is paid.").
				Handle(func(ctx context.Context, r *CustomerAddonRow, _ map[string]any) error {
					fc := filament.FromContext(ctx)
					if fc == nil {
						return errors.New("sign in again")
					}
					_, err := b.BuyAddon(ctx, o.TenantOf(fc), r.Key)
					return plainErr(err)
				}).SuccessMessage("Ordered. Press Pay to get the add-on."),
			tables.Action[*CustomerAddonRow]("pay").Label("Pay").Icon("heroicon-banknotes").Color("primary").
				Visible(func(r *CustomerAddonRow) bool { return r.PayURL != "" }).
				URL(func(r *CustomerAddonRow) string { return r.PayURL }),
			tables.Action[*CustomerAddonRow]("cancel_order").Label("Cancel order").Icon("heroicon-x-circle").Color("danger").
				Visible(func(r *CustomerAddonRow) bool { return r.Status == "to_pay" }).
				RequiresConfirmation().
				Handle(func(ctx context.Context, r *CustomerAddonRow, _ map[string]any) error {
					fc := filament.FromContext(ctx)
					if fc == nil {
						return errors.New("sign in again")
					}
					return plainErr(b.CancelAddonOrder(ctx, o.TenantOf(fc), r.Key))
				}).SuccessMessage("Order canceled"),
			tables.Action[*CustomerAddonRow]("remove").Label("Remove").Icon("heroicon-minus-circle").Color("danger").
				Visible(func(r *CustomerAddonRow) bool { return r.Status == "active" && r.CanToggle }).
				RequiresConfirmation().
				Handle(func(ctx context.Context, r *CustomerAddonRow, _ map[string]any) error {
					sub, err := b.Subscription(ctx, r.SubID)
					if err != nil {
						return plainErr(err)
					}
					var kept []string
					for _, k := range sub.Addons {
						if k != r.Key {
							kept = append(kept, k)
						}
					}
					_, err = b.SetSubscriptionAddons(ctx, sub.ID, kept)
					return plainErr(err)
				}).SuccessMessage("Add-on removed from your subscription"),
		)
	})

	buildRows := func(ctx *filament.Context) ([]*CustomerAddonRow, error) {
		goCtx := ctx.GoContext()
		addons, err := b.Addons(goCtx)
		if err != nil {
			return nil, err
		}
		var sub *saas.Subscription
		var plan *saas.Plan
		var price *saas.Price
		var owned map[string]time.Time
		if c, err := b.CustomerByTenant(goCtx, o.TenantOf(ctx)); err == nil {
			owned = c.OwnedAddons
		}
		if s, err := b.LiveSubscription(goCtx, o.TenantOf(ctx)); err == nil && s != nil {
			sub = s
			plan, _ = b.Plan(goCtx, s.PlanID)
			price, _ = b.Price(goCtx, s.PriceID)
		}
		var out []*CustomerAddonRow
		for _, a := range addons {
			if a.Archived || !a.Public {
				continue
			}
			row := &CustomerAddonRow{
				ID:          a.ID,
				Key:         a.Key,
				Name:        a.Name,
				Description: a.Description,
				Status:      "available",
				PriceText:   addonRow(a).PricesText,
			}
			if sub != nil {
				row.SubID = sub.ID
				row.CanToggle = sub.Status.Live() && !a.OneTime()
				row.CanBuy = a.Prices[sub.Currency].Once > 0
				if price != nil {
					if amt, ok := a.PriceFor(sub.Currency, price.Interval); ok && amt > 0 {
						row.PriceText = fmt.Sprintf("+ %s %.2f / %s", sub.Currency, float64(amt)/100.0, price.Interval)
					}
				}
				switch {
				case a.IncludedIn(plan):
					row.Status = "included"
					row.PriceText = "Included in plan"
				case !owned[a.Key].IsZero():
					row.Status = "owned"
				case slices.Contains(sub.Addons, a.Key):
					row.Status = "active"
				case row.CanBuy:
					inv, err := b.AddonOrder(goCtx, o.TenantOf(ctx), a.Key)
					if err != nil {
						return nil, err
					}
					if inv != nil {
						row.Status, row.PayURL = "to_pay", b.PayLink(inv.ID)
						if w, err := b.WaitingPayments(goCtx, inv.ID); err != nil {
							return nil, err
						} else if w[inv.ID].Count > 0 {
							row.Status = "confirming"
						}
					}
				}
			}
			out = append(out, row)
		}
		return out, nil
	}

	res.OnList(func(ctx *filament.Context, search, _, _ string, page, perPage int, _ map[string]string) ([]*CustomerAddonRow, int, error) {
		rows, err := buildRows(ctx)
		if err != nil {
			return nil, 0, err
		}
		if search != "" {
			q := strings.ToLower(search)
			var filtered []*CustomerAddonRow
			for _, r := range rows {
				if strings.Contains(strings.ToLower(r.Name+" "+r.Key+" "+r.Description), q) {
					filtered = append(filtered, r)
				}
			}
			rows = filtered
		}
		return pageOf(rows, page, perPage), len(rows), nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*CustomerAddonRow, error) {
		rows, err := buildRows(ctx)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if r.Key == id || r.ID == id {
				return r, nil
			}
		}
		return nil, fmt.Errorf("record not found")
	})
	return res
}

func customerSubRows(ctx context.Context, b *saas.Billing, list []*saas.Subscription) []*SubscriptionRow {
	rows := subscriptionRows(ctx, b, list)
	for _, r := range rows {
		if r.Collection != saas.CollectCard || !(r.Status.Live() || r.Status == saas.Incomplete) {
			continue
		}
		r.CardLink = b.CardLink(r.CustomerID)
		r.CardText = "No card yet"
		if c, err := b.Customer(ctx, r.CustomerID); err == nil && c.PaymentMethodID != "" {
			if pm, err := b.Payments().PaymentMethod(saas.PaymentContext(ctx), c.PaymentMethodID); err == nil {
				r.CardText = pm.Display()
			}
		}
	}
	return rows
}

// PlanChoiceRow is a public plan price a tenant can pick.
type PlanChoiceRow struct {
	ID          string `json:"id"`
	PlanName    string `json:"plan_name"`
	Description string `json:"description"`
	PriceText   string `json:"price_text"`
	SetupText   string `json:"setup_fee_label"`
	Trial       string `json:"trial"`
	FeatureList string `json:"feature_list"`
	Current     string `json:"current"`
	planID      string
}

func planChoices(b *saas.Billing, o CustomerOptions, group string) *filament.BaseResource[*PlanChoiceRow] {
	res := filament.NewResource[*PlanChoiceRow]("billing-plans").
		ModelName("Plan").PluralModelName("Plans").
		NavigationGroup(group).NavigationIcon("heroicon-sparkles").NavigationSort(2).
		RecordID(func(p *PlanChoiceRow) string { return p.ID }).
		CanCreate(func(*filament.Context) bool { return false }).
		CanEdit(func(*filament.Context, *PlanChoiceRow) bool { return false }).
		CanDelete(func(*filament.Context, *PlanChoiceRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*PlanChoiceRow]) *tables.Table[*PlanChoiceRow] {
		return t.Columns(
			tables.TextColumn[*PlanChoiceRow]("plan_name").Label("Plan").Weight("bold"),
			tables.TextColumn[*PlanChoiceRow]("price_text").Label("Price"),
			tables.TextColumn[*PlanChoiceRow]("setup_fee_label").Label("Setup"),
			tables.TextColumn[*PlanChoiceRow]("trial").Label("Trial"),
			tables.TextColumn[*PlanChoiceRow]("description").Label("What you get"),
			tables.BadgeColumn[*PlanChoiceRow]("current").Label("").Colors(map[string]string{"Your plan": "success"}),
		).Actions(
			tables.ViewAction[*PlanChoiceRow](),
			tables.Action[*PlanChoiceRow]("choose").Label("Choose").Icon("heroicon-check").Color("primary").
				Visible(func(p *PlanChoiceRow) bool { return p.Current == "" }).
				RequiresConfirmation().
				ModalDescription("Switch to this plan. Upgrades start now (you pay the difference for the rest of the period); downgrades start at your next renewal.").
				Handle(func(ctx context.Context, p *PlanChoiceRow, _ map[string]any) error {
					fc := filament.FromContext(ctx)
					if fc == nil {
						return errors.New("sign in again")
					}
					return plainErr(choose(ctx, b, o, fc, p.ID))
				}).SuccessMessage("Done. Your subscription screen shows what's next."),
		)
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(infolists.Section("Plan").Columns(2).Schema(
			infolists.TextEntry("plan_name").Label("Plan").Weight("bold"),
			infolists.TextEntry("price_text").Label("Price"),
			infolists.TextEntry("trial").Label("Trial"),
			infolists.TextEntry("description").Label("What you get"),
			infolists.TextEntry("feature_list").Label("Includes"),
		))
	})
	list := func(ctx *filament.Context) []*PlanChoiceRow {
		gctx := ctx.GoContext()
		now, current := time.Now(), ""
		sub, err := b.LiveSubscription(gctx, o.TenantOf(ctx))
		if err != nil { // what it would pay if it chose now
			sub = &saas.Subscription{TenantID: o.TenantOf(ctx), CreatedAt: now}
		} else {
			current = sub.PriceID
		}
		plans, _ := b.Plans(gctx)
		var rows []*PlanChoiceRow
		for _, pl := range plans {
			if !pl.Public || pl.Archived {
				continue
			}
			prices, _ := b.Prices(gctx, pl.ID)
			for _, pr := range prices {
				if pr.Archived {
					continue
				}
				pr = b.PriceFor(gctx, sub, pr, now) // its partner may set the price
				row := &PlanChoiceRow{ID: pr.ID, PlanName: pl.Name, Description: pl.Description, PriceText: pr.Label(), SetupText: pr.SetupLabel(),
					FeatureList: planRow(gctx, b, pl).FeatureList, planID: pl.ID}
				if pl.TrialDays > 0 && pr.Collection != saas.CollectGateway {
					row.Trial = fmt.Sprintf("%d days free", pl.TrialDays)
				}
				if pr.ID == current {
					row.Current = "Your plan"
				}
				rows = append(rows, row)
			}
		}
		return rows
	}
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*PlanChoiceRow, int, error) {
		rows := list(ctx)
		return pageOf(rows, page, perPage), len(rows), nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*PlanChoiceRow, error) {
		for _, r := range list(ctx) {
			if r.ID == id {
				return r, nil
			}
		}
		return nil, fmt.Errorf("record not found")
	})
	return res
}

// choose subscribes the tenant to a public price, or moves its
// subscription to it.
func choose(ctx context.Context, b *saas.Billing, o CustomerOptions, fc *filament.Context, priceID string) error {
	tenant := o.TenantOf(fc)
	if tenant == "" {
		return errors.New("choose a workspace first")
	}
	pr, err := b.Price(ctx, priceID)
	if err != nil {
		return err
	}
	pl, err := b.Plan(ctx, pr.PlanID)
	if err != nil || !pl.Public || pl.Archived || pr.Archived {
		return errors.New("this plan can't be chosen")
	}
	if s, err := b.LiveSubscription(ctx, tenant); err == nil {
		_, err = b.ChangePlan(ctx, s.ID, saas.ChangeRequest{PriceID: priceID})
		return err
	}
	details := o.NewCustomer(fc)
	details.TenantID = tenant
	c, err := b.EnsureCustomer(ctx, details)
	if err != nil {
		return err
	}
	// an unfinished sign-up is replaced by the new choice
	if open, _, _ := b.Subscriptions(ctx, saas.SubscriptionQuery{CustomerID: c.ID, Status: saas.Incomplete}); len(open) > 0 {
		for _, s := range open {
			if _, err := b.Cancel(ctx, s.ID, false, "Chose another plan"); err != nil {
				return err
			}
		}
	}
	_, err = b.Subscribe(ctx, c.ID, saas.SubscribeRequest{PriceID: priceID})
	return err
}

// customerAddonKeys is what a customer may set on their subscription: a
// one-time add-on is bought, so new ones are refused and those staff gave stay.
func customerAddonKeys(ctx context.Context, b *saas.Billing, s *saas.Subscription, keys []string) ([]string, error) {
	var out []string
	for _, k := range s.Addons {
		if a, err := b.AddonByKey(ctx, k); err == nil && a.OneTime() {
			out = append(out, k)
		}
	}
	for _, k := range keys {
		if slices.Contains(out, k) {
			continue
		}
		if a, err := b.AddonByKey(ctx, k); err == nil && a.OneTime() {
			return nil, fmt.Errorf("%s is bought under Add-ons", a.Name)
		}
		out = append(out, k)
	}
	return out, nil
}
