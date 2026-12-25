package panels

import (
	"context"
	"errors"

	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/tables"
)

// TenantOptions configure TenantTabs.
type TenantOptions struct {
	// Customer gives the billing details of a tenant that has none yet, for
	// its first subscription; default only the tenant's key.
	Customer func(ctx context.Context, tenantID string) (saas.Customer, error)
}

// TenantTabs are a tenant's billing as tabs of the app's own tenant screen,
// so staff find all of a tenant in one place: its subscription (with every
// action of the Subscriptions screen), its invoices, and its billing details
// (a tenant has one billing customer). The screen's record ids must be the
// tenant keys billing uses:
//
//	tenants.Relations(append([]filament.RelationManager{users}, panels.TenantTabs(b)...)...)
//	panels.Admin(p, b, panels.AdminOptions{OnTenant: true})
//
// Who may open and change the tabs follows the tenant screen: seeing the
// tenant shows them, editing it allows everything in them.
func TenantTabs(b *saas.Billing, opts ...TenantOptions) []filament.RelationManager {
	var o TenantOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	return []filament.RelationManager{tenantSubscriptions(b, o), tenantInvoices(b), tenantDetails(b)}
}

// TenantPlan is a tenant's live plan in a few words, for a column of the
// tenants list: "Standard · Trial ends 2026-12-30" ("" without one).
func TenantPlan(ctx context.Context, b *saas.Billing, tenantID string) string {
	s, err := b.LiveSubscription(ctx, tenantID)
	if err != nil {
		return ""
	}
	name := "Plan"
	if p, err := b.Plan(ctx, s.PlanID); err == nil {
		name = p.Name
	}
	if next := nextText(s); next != "" {
		name += " · " + next
	}
	return name
}

var errNoRecord = errors.New("record not found")

func tenantSubscriptions(b *saas.Billing, o TenantOptions) filament.RelationManager {
	return filament.NewRelationManager[*SubscriptionRow]("subscriptions", "Subscription").
		Icon("heroicon-arrow-path").RecordID(func(s *SubscriptionRow) string { return s.ID }).
		Form(func(f *forms.Form) *forms.Form { return f.Schema(subscribeFields(b)...) }).
		Table(func(t *tables.Table[*SubscriptionRow]) *tables.Table[*SubscriptionRow] {
			return t.Columns(
				tables.TextColumn[*SubscriptionRow]("plan_name").Label("Plan").Weight("bold"),
				tables.BadgeColumn[*SubscriptionRow]("status").Label("Status").Colors(statusColors).Labels(statusLabels),
				tables.TextColumn[*SubscriptionRow]("price_text").Label("Price"),
				tables.TextColumn[*SubscriptionRow]("addons_text").Label("Add-ons"),
				tables.TextColumn[*SubscriptionRow]("renews").Label("Next"),
				tables.TextColumn[*SubscriptionRow]("pending_text").Label("Scheduled change"),
				tables.TextColumn[*SubscriptionRow]("last_failure").Label("Last payment problem"),
			).Actions(subscriptionActions(b, false)...)
		}).
		OnList(func(ctx *filament.Context, tenantID, _, _, _ string, page, perPage int) ([]*SubscriptionRow, int, error) {
			if tenantID == "" {
				return nil, 0, nil
			}
			list, n, err := b.Subscriptions(ctx.GoContext(), saas.SubscriptionQuery{TenantID: tenantID, Page: page, PerPage: perPage})
			if err != nil {
				return nil, 0, err
			}
			return subscriptionRows(ctx.GoContext(), b, list), n, nil
		}).
		OnFind(func(ctx *filament.Context, tenantID, id string) (*SubscriptionRow, error) {
			s, err := b.Subscription(ctx.GoContext(), id)
			if err != nil || s.TenantID != tenantID {
				return nil, errNoRecord
			}
			return subscriptionRow(ctx.GoContext(), b, s), nil
		}).
		OnCreate(func(ctx *filament.Context, tenantID string, data map[string]any) error {
			details := saas.Customer{}
			if o.Customer != nil {
				var err error
				if details, err = o.Customer(ctx.GoContext(), tenantID); err != nil {
					return err
				}
			}
			details.TenantID = tenantID
			c, err := b.EnsureCustomer(ctx.GoContext(), details)
			if err != nil {
				return fieldErr("price_id", err)
			}
			return subscribe(ctx, b, c.ID, "price_id", data)
		})
}

func tenantInvoices(b *saas.Billing) filament.RelationManager {
	return filament.NewRelationManager[*InvoiceRow]("invoices", "Invoices").
		Icon("heroicon-document-text").RecordID(func(i *InvoiceRow) string { return i.ID }).
		Table(func(t *tables.Table[*InvoiceRow]) *tables.Table[*InvoiceRow] {
			return waitingColumns(b, t).Actions(invoiceActions(b, true)...)
		}).
		OnList(func(ctx *filament.Context, tenantID, _, _, _ string, page, perPage int) ([]*InvoiceRow, int, error) {
			if tenantID == "" {
				return nil, 0, nil
			}
			return invoiceList(ctx.GoContext(), b, tenantID, "", page, perPage)
		}).
		OnFind(func(ctx *filament.Context, tenantID, id string) (*InvoiceRow, error) {
			inv, err := b.Invoices().Invoice(saas.InvoiceContext(ctx.GoContext()), id)
			if err != nil || tenantID == "" || inv.Customer.ID != tenantID {
				return nil, errNoRecord
			}
			row := invoiceRow(b, inv)
			return row, markWaiting(ctx.GoContext(), b, row)
		})
}

func tenantDetails(b *saas.Billing) filament.RelationManager {
	find := func(ctx context.Context, tenantID string) (*CustomerRow, error) {
		c, err := b.CustomerByTenant(ctx, tenantID)
		if err != nil {
			return nil, err
		}
		return customerRow(ctx, b, c), nil
	}
	return filament.NewRelationManager[*CustomerRow]("billing", "Billing contact").
		Icon("heroicon-credit-card").RecordID(func(c *CustomerRow) string { return c.ID }).
		Form(func(f *forms.Form) *forms.Form { return f.Schema(customerFields()...) }).
		Table(func(t *tables.Table[*CustomerRow]) *tables.Table[*CustomerRow] {
			return t.Columns(
				tables.TextColumn[*CustomerRow]("name").Label("Name on invoices").Weight("bold"),
				tables.TextColumn[*CustomerRow]("email").Label("Billing email").Copyable(),
				tables.TextColumn[*CustomerRow]("country").Label("Country"),
				tables.TextColumn[*CustomerRow]("tax_id").Label("Tax ID"),
				tables.TextColumn[*CustomerRow]("currency").Label("Currency"),
				tables.TextColumn[*CustomerRow]("card_on_file").Label("Card"),
				tables.TextColumn[*CustomerRow]("credit_text").Label("Credit"),
			).Actions(cardLinkAction())
		}).
		OnList(func(ctx *filament.Context, tenantID, _, _, _ string, _, _ int) ([]*CustomerRow, int, error) {
			row, err := find(ctx.GoContext(), tenantID)
			if errors.Is(err, saas.ErrNotFound) {
				return []*CustomerRow{}, 0, nil
			}
			if err != nil {
				return nil, 0, err
			}
			return []*CustomerRow{row}, 1, nil
		}).
		OnFind(func(ctx *filament.Context, tenantID, id string) (*CustomerRow, error) {
			row, err := find(ctx.GoContext(), tenantID)
			if err != nil || row.ID != id {
				return nil, errNoRecord
			}
			return row, nil
		}).
		OnUpdate(func(ctx *filament.Context, tenantID, id string, data map[string]any) error {
			row, err := find(ctx.GoContext(), tenantID)
			if err != nil || row.ID != id {
				return fieldErr("name", errors.New("this tenant has no such billing details"))
			}
			return updateCustomer(ctx, b, id, data)
		})
}

// nextText is what happens to a live subscription next, and when.
func nextText(s *saas.Subscription) string {
	if s.CurrentPeriodEnd.IsZero() || !s.Status.Live() {
		return ""
	}
	verb := "Renews "
	switch {
	case s.CancelAtPeriodEnd:
		verb = "Ends "
	case s.Status == saas.Trialing:
		verb = "Trial ends "
	}
	return verb + s.CurrentPeriodEnd.Format(timeLayout)
}

func cardLinkAction() *tables.TableAction[*CustomerRow] {
	return tables.Action[*CustomerRow]("card_link").Label("Card link").Icon("heroicon-credit-card").
		Visible(func(c *CustomerRow) bool { return c.CardLink != "" }).
		URL(func(c *CustomerRow) string { return c.CardLink })
}
