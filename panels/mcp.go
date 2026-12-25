package panels

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
	"github.com/hmmdlthf/golaravel/pkg/mcp"
	"github.com/hmmdlthf/golaravel/pkg/payment"
)

// AI connector tools (gofilament Panel.MCP providers): read-only tools over
// what the billing and partner screens show, for the panel each builder
// fills. Give them to the panel's MCPOptions.Providers:
//
//	admin.MCP(filament.MCPOptions{..., Providers: []mcp.Provider{panels.AdminTools(b)}})
//
// Every tool names a permission (ToolOptions.Ability, default the matching
// screen's "<slug>.viewAny") and an area (ToolOptions.Group, default the
// screens' menu group), so AI permissions per role, workspace and
// connection apply. They never return contact details, tax ids, card
// details or signed pay and card links. Nothing here changes data: money
// and access stay in the panels.

// ToolOptions configure a set of AI tools.
type ToolOptions struct {
	// Ability is the permission every tool of the set needs (one the app
	// already checks, e.g. "billing.view"); default each tool's screen
	// permission ("subscriptions.viewAny", ...).
	Ability string
	// Group is the tools' area (AI permissions); default the screens' menu
	// group.
	Group string
}

func toolOpts(opts []ToolOptions) ToolOptions {
	if len(opts) > 0 {
		return opts[0]
	}
	return ToolOptions{}
}

func (o ToolOptions) ability(def string) string { return payment.Pick(o.Ability, def) }

// ---- shared ----------------------------------------------------------------------

const maxToolRows = 50

// page reads limit (1–50, default 20) and cursor (a page number).
func toolPage(a mcp.Args) (page, limit int, bad *mcp.Result) {
	limit = 20
	if n, ok := a.Int64("limit"); ok && n > 0 {
		limit = int(min(n, maxToolRows))
	}
	page = 1
	if cur := a.String("cursor"); cur != "" {
		n, err := strconv.Atoi(cur)
		if err != nil || n < 1 {
			r := mcp.Error("invalid cursor; use next_cursor from the previous result, or leave it out for the first page")
			return 0, 0, &r
		}
		page = n
	}
	return page, limit, nil
}

func listResult(items []map[string]any, page, limit, total int) mcp.Result {
	if items == nil {
		items = []map[string]any{}
	}
	next := ""
	if page*limit < total {
		next = strconv.Itoa(page + 1)
	}
	return mcp.JSON(map[string]any{"items": items, "next_cursor": next, "total": total})
}

func pagingProps(extra map[string]mcp.Schema) mcp.Schema {
	props := map[string]mcp.Schema{
		"limit":  mcp.Integer("How many to return, 1 to 50 (default 20)"),
		"cursor": mcp.String("next_cursor from the previous page"),
	}
	for k, v := range extra {
		props[k] = v
	}
	return mcp.Object(props)
}

// money is a decimal string ("29.00"); currency goes next to it.
func money(amount int64, currency string) string { return payment.Decimal(amount, currency) }

func moneyMap(by map[string]int64) map[string]string {
	out := map[string]string{}
	for cur, v := range by {
		out[cur] = money(v, cur)
	}
	return out
}

var readOnlyTool = mcp.Annotations{ReadOnly: true, Idempotent: true}

func toolCtx(ctx context.Context) *filament.Context { return filament.MCPContext(ctx) }

func enumKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// subscriptionItem is a subscription for an AI app (no links).
func subscriptionItem(r *SubscriptionRow) map[string]any {
	return map[string]any{"id": r.ID, "workspace": r.TenantID, "customer": r.CustomerName, "plan": r.PlanName, "price": r.PriceText,
		"add_ons": r.AddonsText, "status": string(r.Status), "next": r.Renews, "period": r.PeriodText, "scheduled_change": r.PendingText,
		"cancel_at_period_end": r.CancelAtPeriodEnd, "collection": string(r.Collection), "last_payment_problem": r.LastFailure,
		"failed_attempts": r.FailedAttempts}
}

// invoiceItem is an invoice for an AI app (no links, no billing address).
func invoiceItem(inv *invoice.Invoice) map[string]any {
	it := map[string]any{"id": inv.ID, "number": inv.Number, "workspace": inv.Customer.ID, "customer": inv.Customer.Name,
		"status": string(inv.Status), "currency": inv.Currency, "total": money(inv.Total, inv.Currency),
		"amount_due": money(inv.AmountDue, inv.Currency), "amount_paid": money(inv.AmountPaid, inv.Currency)}
	if !inv.IssuedAt.IsZero() {
		it["issued"] = inv.IssuedAt.Format(timeLayout)
	}
	if !inv.DueAt.IsZero() && inv.Status == invoice.Open {
		it["due"] = inv.DueAt.Format(timeLayout)
	}
	return it
}

// invoicePage lists one tenant's (or, with tenant "", every customer's)
// subscription invoices as the invoice screens do, without drafts.
func invoicePage(ctx context.Context, b *saas.Billing, tenant string, status invoice.Status, page, limit int) ([]map[string]any, int, error) {
	q := invoice.Query{CustomerID: tenant, Kind: invoice.KindInvoice, Status: status, Limit: limit, Offset: (page - 1) * limit}
	list, n, err := b.Invoices().Invoices(saas.InvoiceContext(ctx), q)
	if err != nil {
		return nil, 0, err
	}
	var items []map[string]any
	for _, inv := range list {
		if inv.Status != invoice.Draft {
			items = append(items, invoiceItem(inv))
		}
	}
	return items, n, nil
}

var invoiceStatusArg = mcp.Enum("Only invoices in this state", enumKeys(invoiceStatusLabels)...)

// ---- platform (super admin) -------------------------------------------------------------

// AdminTools are the super admin's billing tools: workspaces_list,
// workspaces_get, plans_list, subscriptions_list, invoices_list and
// revenue_summary (the dashboard's MRR, subscriptions by status, new and
// churned). A workspace is a billing customer (its tenant).
func AdminTools(b *saas.Billing, opts ...ToolOptions) mcp.Provider {
	o := toolOpts(opts)
	group := payment.Pick(o.Group, Group)
	workspace := func(ctx context.Context, c *saas.Customer) map[string]any {
		r := customerRow(ctx, b, c)
		return map[string]any{"workspace": c.TenantID, "customer_id": c.ID, "name": c.Name, "country": c.Country,
			"currency": c.Currency, "plan": r.PlanName, "subscription_status": r.SubStatus, "credit": moneyMap(c.Credit),
			"since": c.CreatedAt.Format(timeLayout)}
	}
	return mcp.Set{Tools: []mcp.Tool{
		{
			Name: "workspaces_list", Title: "List workspaces", Group: group, Ability: o.ability("customers.viewAny"),
			Description: "Workspaces (billing customers) with their plan and subscription status. Returns {items, next_cursor, total}. " +
				"Contact details are not included. Changes nothing.",
			Input:       pagingProps(map[string]mcp.Schema{"search": mcp.String("Text to search for in the name, as in the list's search box")}),
			Annotations: readOnlyTool,
			Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				page, limit, bad := toolPage(a)
				if bad != nil {
					return *bad, nil
				}
				list, n, err := b.Customers(ctx, saas.CustomerQuery{Search: a.String("search"), Page: page, PerPage: limit})
				if err != nil {
					return mcp.Result{}, err
				}
				items := make([]map[string]any, 0, len(list))
				for _, c := range list {
					items = append(items, workspace(ctx, c))
				}
				return listResult(items, page, limit, n), nil
			},
		},
		{
			Name: "workspaces_get", Title: "Get a workspace", Group: group, Ability: o.ability("customers.viewAny"),
			Description: "One workspace's billing: its subscription (plan, price, status, next renewal, scheduled change, " +
				"payment problems) and latest invoices. Changes nothing.",
			Input:       mcp.Object(map[string]mcp.Schema{"workspace": mcp.String("Workspace (tenant) key or customer id from workspaces_list")}, "workspace"),
			Annotations: readOnlyTool,
			Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				key := strings.TrimSpace(a.String("workspace"))
				c, err := b.CustomerByTenant(ctx, key)
				if err != nil {
					if c, err = b.Customer(ctx, key); err != nil {
						return mcp.Error(fmt.Sprintf("No workspace %q.", key), "call workspaces_list for the keys"), nil
					}
				}
				out := workspace(ctx, c)
				if s, err := b.LiveSubscription(ctx, c.TenantID); err == nil {
					out["subscription"] = subscriptionItem(subscriptionRow(ctx, b, s))
				}
				invs, _, err := invoicePage(ctx, b, c.TenantID, "", 1, 5)
				if err != nil {
					return mcp.Result{}, err
				}
				if invs == nil {
					invs = []map[string]any{}
				}
				out["latest_invoices"] = invs
				return mcp.JSON(out), nil
			},
		},
		{
			Name: "plans_list", Title: "List plans", Group: group, Ability: o.ability("plans.viewAny"),
			Description: "The plans with their prices, trial, features and whether customers can pick them. Changes nothing.",
			Input:       mcp.Object(map[string]mcp.Schema{"include_archived": mcp.Boolean("Also list archived plans")}),
			Annotations: readOnlyTool,
			Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				plans, err := b.Plans(ctx)
				if err != nil {
					return mcp.Result{}, err
				}
				items := []map[string]any{}
				for _, p := range plans {
					if p.Archived && !a.Bool("include_archived") {
						continue
					}
					r := planRow(ctx, b, p)
					var prices []map[string]any
					if list, err := b.Prices(ctx, p.ID); err == nil {
						for _, pr := range list {
							if !pr.Archived {
								prices = append(prices, map[string]any{"id": pr.ID, "price": pr.Label(), "currency": pr.Currency,
									"amount": money(pr.Amount, pr.Currency), "setup_fee": money(pr.SetupFee, pr.Currency),
									"interval": string(pr.Interval), "per_seat": pr.PerSeat})
							}
						}
					}
					items = append(items, map[string]any{"id": p.ID, "key": p.Key, "name": p.Name, "description": p.Description,
						"shown": r.Visibility, "trial_days": p.TrialDays, "prices": prices, "features": p.Features})
				}
				return mcp.JSON(map[string]any{"items": items, "total": len(items)}), nil
			},
		},
		{
			Name: "subscriptions_list", Title: "List subscriptions", Group: group, Ability: o.ability("subscriptions.viewAny"),
			Description: "Subscriptions with their workspace, plan, price, status and next renewal. Returns {items, next_cursor, total}. Changes nothing.",
			Input: pagingProps(map[string]mcp.Schema{
				"status": mcp.Enum("Only subscriptions in this state", enumKeys(statusLabels)...),
				"search": mcp.String("Text to search for, as in the list's search box"),
			}),
			Annotations: readOnlyTool,
			Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				page, limit, bad := toolPage(a)
				if bad != nil {
					return *bad, nil
				}
				st := a.String("status")
				if st == "none" {
					return listResult(nil, page, limit, 0), nil
				}
				list, n, err := b.Subscriptions(ctx, saas.SubscriptionQuery{Search: a.String("search"), Status: saas.Status(st), Page: page, PerPage: limit})
				if err != nil {
					return mcp.Result{}, err
				}
				items := make([]map[string]any, 0, len(list))
				for _, r := range subscriptionRows(ctx, b, list) {
					items = append(items, subscriptionItem(r))
				}
				return listResult(items, page, limit, n), nil
			},
		},
		{
			Name: "invoices_list", Title: "List invoices", Group: group, Ability: o.ability("invoices.viewAny"),
			Description: "Subscription invoices, newest first, with totals and amounts due as decimal strings in their currency. " +
				"Returns {items, next_cursor, total}. Changes nothing.",
			Input: pagingProps(map[string]mcp.Schema{
				"status":    invoiceStatusArg,
				"workspace": mcp.String("Only this workspace's invoices (tenant key from workspaces_list)"),
			}),
			Annotations: readOnlyTool,
			Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				page, limit, bad := toolPage(a)
				if bad != nil {
					return *bad, nil
				}
				items, n, err := invoicePage(ctx, b, strings.TrimSpace(a.String("workspace")), invoice.Status(a.String("status")), page, limit)
				if err != nil {
					return mcp.Result{}, err
				}
				return listResult(items, page, limit, n), nil
			},
		},
		{
			Name: "revenue_summary", Title: "Revenue summary", Group: group, Ability: o.ability("subscriptions.viewAny"),
			Description: "The billing dashboard: monthly recurring revenue per currency (active and past-due subscriptions, yearly " +
				"prices divided by 12), subscriptions by status, and subscriptions started and ended in the last 30 days. Changes nothing.",
			Annotations: readOnlyTool,
			Handle: func(ctx context.Context, _ *mcp.Caller, _ mcp.Args) (mcp.Result, error) {
				m, err := b.Metrics(ctx)
				if err != nil {
					return mcp.Result{}, err
				}
				by := map[string]int{}
				for s, n := range m.ByStatus {
					by[string(s)] = n
				}
				return mcp.JSON(map[string]any{"mrr": moneyMap(m.MRR), "subscriptions_by_status": by,
					"paying": m.ByStatus[saas.Active] + m.ByStatus[saas.PastDue], "new_last_30_days": m.New,
					"churned_last_30_days": m.Churned}), nil
			},
		},
	}}
}

// ---- the workspace's own billing --------------------------------------------------------

// CustomerTools are a workspace's tools for its own subscription:
// billing_status and billing_invoices_list (named so they don't clash with
// an app's own invoices). o is what the billing screens got (Customer).
func CustomerTools(b *saas.Billing, o CustomerOptions, opts ...ToolOptions) mcp.Provider {
	to := toolOpts(opts)
	if o.TenantOf == nil {
		o.TenantOf = func(ctx *filament.Context) string { return ctx.Tenant() }
	}
	group := payment.Pick(to.Group, o.NavigationGroup, "Billing")
	tenant := func(ctx context.Context) string {
		if fc := toolCtx(ctx); fc != nil {
			return o.TenantOf(fc)
		}
		return ""
	}
	return mcp.Set{Tools: []mcp.Tool{
		{
			Name: "billing_status", Title: "Subscription status", Group: group, Ability: to.ability("billing.viewAny"),
			Description: "This workspace's subscription: plan, add-ons, price, status, current period, next renewal, scheduled " +
				"changes, payment problems, and what its open invoices still ask for. Changes nothing.",
			Annotations: readOnlyTool,
			Handle: func(ctx context.Context, _ *mcp.Caller, _ mcp.Args) (mcp.Result, error) {
				t := tenant(ctx)
				if t == "" {
					return mcp.Error("No workspace."), nil
				}
				list, _, err := b.Subscriptions(ctx, saas.SubscriptionQuery{TenantID: t})
				if err != nil {
					return mcp.Result{}, err
				}
				var sub *saas.Subscription
				for _, s := range list {
					if s.Status.Live() || s.Status == saas.Incomplete {
						sub = s
						break
					}
				}
				if sub == nil && len(list) > 0 {
					sub = list[0]
				}
				out := map[string]any{"subscription": nil}
				if sub != nil {
					out["subscription"] = subscriptionItem(subscriptionRow(ctx, b, sub))
				}
				due := map[string]int64{}
				open, _, err := b.Invoices().Invoices(saas.InvoiceContext(ctx), invoice.Query{CustomerID: t, Kind: invoice.KindInvoice, Status: invoice.Open})
				if err != nil {
					return mcp.Result{}, err
				}
				for _, inv := range open {
					due[inv.Currency] += inv.AmountDue
				}
				out["open_invoices"], out["amount_due"] = len(open), moneyMap(due)
				return mcp.JSON(out), nil
			},
		},
		{
			Name: "billing_invoices_list", Title: "List subscription invoices", Group: group, Ability: to.ability("billing-invoices.viewAny"),
			Description: "This workspace's subscription invoices (what it pays for the service), newest first. " +
				"Returns {items, next_cursor, total}. Changes nothing.",
			Input:       pagingProps(map[string]mcp.Schema{"status": invoiceStatusArg}),
			Annotations: readOnlyTool,
			Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				page, limit, bad := toolPage(a)
				if bad != nil {
					return *bad, nil
				}
				t := tenant(ctx)
				if t == "" {
					return listResult(nil, page, limit, 0), nil
				}
				items, n, err := invoicePage(ctx, b, t, invoice.Status(a.String("status")), page, limit)
				if err != nil {
					return mcp.Result{}, err
				}
				return listResult(items, page, limit, n), nil
			},
		},
	}}
}
