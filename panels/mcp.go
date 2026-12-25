package panels

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
	"github.com/hmmdlthf/golaravel/pkg/mcp"
	"github.com/hmmdlthf/golaravel/pkg/payment"
)

// AI connector tools (gofilament Panel.MCP providers) over what the billing
// and partner screens show and do, for the panel each builder fills. Give them to the panel's MCPOptions.Providers:
//
//	admin.MCP(filament.MCPOptions{..., Providers: []mcp.Provider{panels.AdminTools(b)}})
//
// Every tool names a permission (ToolOptions.Ability, default the matching
// screen's "<slug>.viewAny") and an area (ToolOptions.Group, default the
// screens' menu group), so AI permissions per role, workspace and
// connection apply. They never return contact details, tax ids, card
// details or signed pay and card links. The billing tools are read-only.
// Resellers and distributors also get tools that change data (mcp_manage.go):
// they need AI change on ToolOptions.Change, and those that cost money or
// stop a service are Destructive, so the app's confirm policy asks first.

// ToolOptions configure a set of AI tools.
type ToolOptions struct {
	// Ability is the permission every tool of the set needs (one the app
	// already checks, e.g. "billing.view"); default each tool's screen
	// permission ("subscriptions.viewAny", ...).
	Ability string
	// Change is the permission the tools that change data need (AI change);
	// default each tool's screen permission ("partner-customers.create", ...).
	Change string
	// EmailOff reports that the app can't send email now. The tools that
	// only work through an email (a new customer's sign-in link, an
	// invitation) then refuse instead of leaving someone waiting.
	EmailOff func() bool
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
func (o ToolOptions) change(def string) string  { return payment.Pick(o.Change, def) }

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

// ---- partners ---------------------------------------------------------------------------

// partnerFor is the request's partner (AgentOptions.PartnerOf).
func partnerFor(ctx context.Context, o AgentOptions) (*partners.Partner, error) {
	fc := toolCtx(ctx)
	if fc == nil {
		return nil, errNoPartner
	}
	p, err := o.PartnerOf(fc)
	if err != nil {
		return nil, errNoPartner
	}
	return p, nil
}

// hasPartner: the tool's Allow for the partner's own tools.
func hasPartner(m *partners.Manager, o AgentOptions, kind partners.Kind) func(context.Context, *mcp.Caller) bool {
	return func(ctx context.Context, c *mcp.Caller) bool {
		fc := callerContext(ctx, c)
		if fc == nil {
			return false
		}
		p, err := o.PartnerOf(fc)
		return err == nil && (kind == "" || p.Kind == kind)
	}
}

// callerContext is the panel Context of a tool's Allow check.
func callerContext(ctx context.Context, c *mcp.Caller) *filament.Context {
	if fc := toolCtx(ctx); fc != nil {
		return fc
	}
	if c != nil && c.Values != nil {
		fc, _ := c.Values["filament.ctx"].(*filament.Context)
		return fc
	}
	return nil
}

func commissionItem(r *CommissionRow) map[string]any {
	it := map[string]any{"id": r.ID, "date": r.Created, "kind": r.KindLabel, "invoice": r.InvoiceNumber, "customer": r.Customer,
		"currency": r.Currency, "amount": money(r.Net(), r.Currency), "base": money(r.Base, r.Currency), "status": string(r.Status)}
	if r.Rate > 0 {
		it["rate"] = r.RateText
	}
	if r.Status == partners.Pending {
		it["approved_on"] = r.Hold
	}
	if r.Reversed != "" {
		it["reversals"] = r.Reversed
	}
	return it
}

func commissionsTool(m *partners.Manager, o AgentOptions, to ToolOptions, group string, allow func(context.Context, *mcp.Caller) bool) mcp.Tool {
	return mcp.Tool{
		Name: "commissions_list", Title: "List commissions", Group: group, Ability: to.ability("partner-commissions.viewAny"),
		Description: "What you earned on your customers' paid invoices, newest first: amount (decimal string in its currency), " +
			"status (pending until the refund window ends, then approved, or voided) and reversals. Returns {items, next_cursor, total}. Changes nothing.",
		Input: pagingProps(map[string]mcp.Schema{
			"status": mcp.Enum("Only commissions in this state", "pending", "approved", "voided"),
			"search": mcp.String("Text to search for, as in the list's search box"),
		}),
		Annotations: readOnlyTool,
		Allow:       allow,
		Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
			page, limit, bad := toolPage(a)
			if bad != nil {
				return *bad, nil
			}
			p, err := partnerFor(ctx, o)
			if err != nil {
				return mcp.Error(err.Error()), nil
			}
			list, n, err := m.Commissions(ctx, partners.CommissionQuery{PartnerID: p.ID, Status: partners.CommissionStatus(a.String("status")),
				Search: a.String("search"), Page: page, PerPage: limit})
			if err != nil {
				return mcp.Result{}, err
			}
			items := make([]map[string]any, 0, len(list))
			for _, c := range list {
				items = append(items, commissionItem(commissionRow(ctx, m, c)))
			}
			return listResult(items, page, limit, n), nil
		},
	}
}

func payoutsTool(m *partners.Manager, o AgentOptions, to ToolOptions, group string, allow func(context.Context, *mcp.Caller) bool) mcp.Tool {
	return mcp.Tool{
		Name: "payouts_list", Title: "List payouts", Group: group, Ability: to.ability("partner-payouts.viewAny"),
		Description: "The payouts sent to you, newest first: amount (decimal string in its currency), how and when it was paid, " +
			"and its status. Returns {items, next_cursor, total}. Changes nothing.",
		Input:       pagingProps(nil),
		Annotations: readOnlyTool,
		Allow:       allow,
		Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
			page, limit, bad := toolPage(a)
			if bad != nil {
				return *bad, nil
			}
			p, err := partnerFor(ctx, o)
			if err != nil {
				return mcp.Error(err.Error()), nil
			}
			list, n, err := m.Payouts(ctx, p.ID, page, limit)
			if err != nil {
				return mcp.Result{}, err
			}
			items := make([]map[string]any, 0, len(list))
			for _, x := range list {
				r := payoutRow(ctx, m, x)
				items = append(items, map[string]any{"id": x.ID, "amount": money(x.Amount, x.Currency), "currency": x.Currency,
					"method": x.Method, "status": r.StatusText, "paid": r.Paid, "created": day(x.CreatedAt)})
			}
			return listResult(items, page, limit, n), nil
		},
	}
}

// statementsTool lists a partner's monthly statements: the bills it got
// (from the platform or its distributor) and, with issued, the ones a
// distributor sent its resellers.
func statementsTool(m *partners.Manager, o AgentOptions, to ToolOptions, group string, issued bool, allow func(context.Context, *mcp.Caller) bool) mcp.Tool {
	desc := "Your monthly statements (bills for your customers' subscriptions), newest first: month, total (decimal string in " +
		"its currency), due date and state (open, overdue, paid, void)."
	input := map[string]mcp.Schema{"status": mcp.Enum("Only statements in this state", "open", "paid", "void")}
	if issued {
		desc += " With issued=true, the statements you sent your resellers instead."
		input["issued"] = mcp.Boolean("The statements you issued your resellers (default: the ones you received)")
	}
	return mcp.Tool{
		Name: "statements_list", Title: "List statements", Group: group, Ability: to.ability("partner-statements.viewAny"),
		Description: desc + " Returns {items, next_cursor, total}. Changes nothing.",
		Input:       pagingProps(input),
		Annotations: readOnlyTool,
		Allow:       allow,
		Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
			page, limit, bad := toolPage(a)
			if bad != nil {
				return *bad, nil
			}
			p, err := partnerFor(ctx, o)
			if err != nil {
				return mcp.Error(err.Error()), nil
			}
			status := partners.StatementStatus(a.String("status"))
			if status != "" && status != partners.StatementOpen && status != partners.StatementPaid && status != partners.StatementVoid {
				return mcp.Error(fmt.Sprintf("status %q is not one of open, paid, void", status)), nil
			}
			q := partners.StatementQuery{BuyerID: p.ID, Status: status, Page: page, PerPage: limit}
			if issued && a.Bool("issued") {
				q.BuyerID, q.SellerID = "", &p.ID
			}
			list, n, err := m.Statements(ctx, q)
			if err != nil {
				return mcp.Result{}, err
			}
			items := make([]map[string]any, 0, len(list))
			for _, st := range list {
				v := statementView(ctx, m, st, false)
				it := map[string]any{"id": st.ID, "month": st.Month, "invoice": st.InvoiceNumber, "from": v.Seller, "to": v.Buyer,
					"currency": st.Currency, "total": money(st.Total, st.Currency), "lines": st.Lines, "issued": v.Issued, "due": v.DueText,
					"state": strings.ToLower(v.State)}
				if !st.PaidAt.IsZero() {
					it["paid"] = day(st.PaidAt)
				}
				items = append(items, it)
			}
			return listResult(items, page, limit, n), nil
		},
	}
}

// ResellerTools are a reseller's tools: customers_list and customers_get
// (its customers with their plan, status and its access to their
// workspace) and, for resellers the platform pays, commissions_list and
// payouts_list (its Earnings and Payouts screens); for resellers a
// partner bills, statements_list (its Bills screen). It manages its
// customers with customers_create, customers_invite,
// customers_invitations_list, customers_invitations_withdraw, plans_list,
// customers_order, customers_change_plan, customers_cancel_plan,
// customers_keep_plan, customers_request_access and customers_end_access.
// The client workspaces'
// own tools come from ResellerDelegate. o is what Reseller got.
func ResellerTools(m *partners.Manager, o AgentOptions, opts ...ToolOptions) mcp.Provider {
	to := toolOpts(opts)
	o = o.withDefaults(m)
	group := payment.Pick(to.Group, o.NavigationGroup, "Partner program")
	b := m.Billing()
	reseller := hasPartner(m, o, partners.Reseller)
	earns := func(ctx context.Context, c *mcp.Caller) bool {
		fc := callerContext(ctx, c)
		return reseller(ctx, c) && fc != nil && !partnerBills(fc, o)
	}
	billed := func(ctx context.Context, c *mcp.Caller) bool {
		fc := callerContext(ctx, c)
		return reseller(ctx, c) && fc != nil && partnerBills(fc, o)
	}
	accessOf := func(ctx context.Context, partnerID, tenant string) map[string]any {
		grants, _, err := m.AccessGrants(ctx, partners.AccessQuery{PartnerID: partnerID, TenantID: tenant})
		if err != nil {
			return nil
		}
		for _, g := range grants {
			switch {
			case g.Live(m.Now()):
				return map[string]any{"state": "active", "role": payment.Pick(accessRoleOptions(m)[g.Role], g.Role), "until": day(g.ExpiresAt)}
			case g.Status == partners.AccessRequested:
				return map[string]any{"state": "requested", "role": payment.Pick(accessRoleOptions(m)[g.Role], g.Role)}
			}
		}
		return nil
	}
	customer := func(ctx context.Context, partnerID string, rc partners.ResellerCustomer) map[string]any {
		r := resellerCustomerRow(ctx, b, rc)
		it := map[string]any{"workspace": r.ID, "name": r.Name, "country": r.Country, "plan": r.Plan, "price": r.Price,
			"status": r.Status, "next": r.Renews, "customer_since": r.Since, "source": r.Source, "cancel_at_period_end": r.EndsAtPeriod}
		if acc := accessOf(ctx, partnerID, r.ID); acc != nil {
			it["access"] = acc
		}
		return it
	}
	return mcp.Set{Tools: append(customerManageTools(m, o, to, group), []mcp.Tool{
		{
			Name: "customers_list", Title: "List your customers", Group: group, Ability: to.ability("partner-customers.viewAny"),
			Description: "The customers you look after: plan, price, status, next renewal and the access you have to their workspace. " +
				"Contact details are not included. Returns {items, next_cursor, total}. Changes nothing.",
			Input:       pagingProps(map[string]mcp.Schema{"search": mcp.String("Text to search for in the name")}),
			Annotations: readOnlyTool,
			Allow:       reseller,
			Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				page, limit, bad := toolPage(a)
				if bad != nil {
					return *bad, nil
				}
				p, err := partnerFor(ctx, o)
				if err != nil {
					return mcp.Error(err.Error()), nil
				}
				list, _, err := m.ResellerCustomers(ctx, p.ID, 0, 0)
				if err != nil {
					return mcp.Result{}, err
				}
				q := strings.ToLower(strings.TrimSpace(a.String("search")))
				var items []map[string]any
				for _, rc := range list {
					it := customer(ctx, p.ID, rc)
					if q == "" || strings.Contains(strings.ToLower(fmt.Sprint(it["name"])), q) {
						items = append(items, it)
					}
				}
				return listResult(pageOf(items, page, limit), page, limit, len(items)), nil
			},
		},
		{
			Name: "customers_get", Title: "Get a customer", Group: group, Ability: to.ability("partner-customers.viewAny"),
			Description: "One of your customers: plan, price, status, next renewal, scheduled change, payment problems and your " +
				"access to their workspace. Changes nothing.",
			Input:       mcp.Object(map[string]mcp.Schema{"workspace": mcp.String("The customer's workspace key from customers_list")}, "workspace"),
			Annotations: readOnlyTool,
			Allow:       reseller,
			Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				p, err := partnerFor(ctx, o)
				if err != nil {
					return mcp.Error(err.Error()), nil
				}
				id := strings.TrimSpace(a.String("workspace"))
				at, err := m.AttributionFor(ctx, id)
				if err != nil || at.PartnerID != p.ID {
					return mcp.Error(fmt.Sprintf("%q is not one of your customers.", id), "call customers_list for their keys"), nil
				}
				rc := partners.ResellerCustomer{Attribution: at}
				rc.Customer, _ = b.CustomerByTenant(ctx, id)
				rc.Subscription, _ = b.LiveSubscription(ctx, id)
				out := customer(ctx, p.ID, rc)
				if rc.Subscription != nil {
					out["subscription"] = subscriptionItem(subscriptionRow(ctx, b, rc.Subscription))
				}
				return mcp.JSON(out), nil
			},
		},
		commissionsTool(m, o, to, group, earns),
		payoutsTool(m, o, to, group, earns),
		statementsTool(m, o, to, group, false, billed),
	}...)}
}

// ResellerDelegate gives a reseller panel's AI connector the client
// workspaces' tools (filament.MCPDelegate: clients_list and client_<tool>),
// through the access its customers approved: the grant's role, the
// workspace panel's refused screens and the grant's end apply, exactly as
// when it opens their panel. target is the customers' panel (with
// DelegatedAccess); o is what Reseller got. Set Prepare on the result when
// the app resolves the workspace itself (by host).
func ResellerDelegate(target *filament.Panel, m *partners.Manager, o AgentOptions) *filament.MCPDelegate {
	o = o.withDefaults(m)
	return &filament.MCPDelegate{
		Target: target,
		Grants: func(ctx *filament.Context) ([]*filament.Delegation, error) {
			p, err := o.PartnerOf(ctx)
			if err != nil || p.Kind != partners.Reseller {
				return nil, nil
			}
			u := delegateOf(ctx)
			if u.ID == "" {
				return nil, nil
			}
			list, err := m.Delegations(ctx.GoContext(), p.ID, u)
			if err != nil {
				return nil, err
			}
			out := make([]*filament.Delegation, len(list))
			for i, d := range list {
				out[i] = &filament.Delegation{ID: d.GrantID, UserID: d.PartnerID + ":" + d.Delegate.ID, UserName: d.Delegate.Name,
					UserEmail: d.Delegate.Email, OnBehalfOf: d.PartnerName, TenantID: d.TenantID, TenantName: d.TenantName, Role: d.Role,
					ExpiresAt: d.ExpiresAt}
			}
			return out, nil
		},
	}
}

// DistributorTools are a distributor's tools: resellers_list and
// resellers_get (its resellers, as its Resellers screen shows them, without
// contact details) and statements_list (the statements it got and, with
// issued, the ones it sent its resellers), and to add resellers:
// resellers_invite, resellers_invitations_list and
// resellers_invitations_withdraw. o is what Distributor got.
func DistributorTools(m *partners.Manager, o AgentOptions, opts ...ToolOptions) mcp.Provider {
	to := toolOpts(opts)
	o = o.withDefaults(m)
	group := payment.Pick(to.Group, o.NavigationGroup, "Partner program")
	distributor := hasPartner(m, o, partners.Distributor)
	item := func(ctx context.Context, p *partners.Partner) map[string]any {
		r := partnerRow(ctx, m, p, false)
		return map[string]any{"id": p.ID, "name": p.Name, "country": p.Country, "tier": r.TierName, "status": string(p.Status),
			"billing": string(p.Mode()), "applied": r.Applied}
	}
	mine := func(ctx context.Context) (*partners.Partner, *mcp.Result) {
		d, err := partnerFor(ctx, o)
		if err != nil || d.Kind != partners.Distributor {
			r := mcp.Error(errNoPartner.Error())
			return nil, &r
		}
		return d, nil
	}
	return mcp.Set{Tools: append(resellerManageTools(m, o, to, group), []mcp.Tool{
		statementsTool(m, o, to, group, true, distributor),
		{
			Name: "resellers_list", Title: "List your resellers", Group: group, Ability: to.ability("my-resellers.viewAny"),
			Description: "The resellers you supply: tier, status and how they are billed. Contact details are not included. " +
				"Returns {items, next_cursor, total}. Changes nothing.",
			Input:       pagingProps(nil),
			Annotations: readOnlyTool,
			Allow:       distributor,
			Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				page, limit, bad := toolPage(a)
				if bad != nil {
					return *bad, nil
				}
				d, res := mine(ctx)
				if res != nil {
					return *res, nil
				}
				list, err := m.Resellers(ctx, d.ID)
				if err != nil {
					return mcp.Result{}, err
				}
				items := make([]map[string]any, 0, len(list))
				for _, p := range list {
					items = append(items, item(ctx, p))
				}
				return listResult(pageOf(items, page, limit), page, limit, len(items)), nil
			},
		},
		{
			Name: "resellers_get", Title: "Get a reseller", Group: group, Ability: to.ability("my-resellers.viewAny"),
			Description: "One of your resellers: tier, status, billing and how many customers it looks after. Changes nothing.",
			Input:       mcp.Object(map[string]mcp.Schema{"id": mcp.String("Reseller id from resellers_list")}, "id"),
			Annotations: readOnlyTool,
			Allow:       distributor,
			Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				d, res := mine(ctx)
				if res != nil {
					return *res, nil
				}
				p, err := m.Partner(ctx, a.String("id"))
				if err != nil || p.ParentID != d.ID {
					return mcp.Error(fmt.Sprintf("%q is not one of your resellers.", a.String("id")), "call resellers_list for their ids"), nil
				}
				out := item(ctx, p)
				_, live, _ := m.Attributions(ctx, partners.AttributionQuery{PartnerID: p.ID, Live: true, PerPage: 1})
				out["customers"] = live
				return mcp.JSON(out), nil
			},
		},
	}...)}
}

// AgentTools are an agent's tools: referrals_list (the customers it
// referred, with only what the partner may see), commissions_summary (its
// balances, customers, tier and progress to the next tier, as its
// dashboard shows them), and commissions_list and payouts_list (its
// Commissions and Payouts screens). o is what Agent got.
func AgentTools(m *partners.Manager, o AgentOptions, opts ...ToolOptions) mcp.Provider {
	to := toolOpts(opts)
	o = o.withDefaults(m)
	group := payment.Pick(to.Group, o.NavigationGroup, "Partner program")
	agent := hasPartner(m, o, "")
	return mcp.Set{Tools: []mcp.Tool{
		commissionsTool(m, o, to, group, agent),
		payoutsTool(m, o, to, group, agent),
		{
			Name: "referrals_list", Title: "List your referrals", Group: group, Ability: to.ability("referred-customers.viewAny"),
			Description: "The customers you referred, newest first: plan, status (paying, trial, payment late, no longer yours), " +
				"since when and how they came. Returns {items, next_cursor, total}. Changes nothing.",
			Input:       pagingProps(nil),
			Annotations: readOnlyTool,
			Allow:       agent,
			Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				page, limit, bad := toolPage(a)
				if bad != nil {
					return *bad, nil
				}
				p, err := partnerFor(ctx, o)
				if err != nil {
					return mcp.Error(err.Error()), nil
				}
				list, n, err := m.Attributions(ctx, partners.AttributionQuery{PartnerID: p.ID, Page: page, PerPage: limit})
				if err != nil {
					return mcp.Result{}, err
				}
				items := make([]map[string]any, 0, len(list))
				for _, at := range list {
					r := referredRow(ctx, m, at)
					it := map[string]any{"id": r.ID, "customer": r.Customer, "plan": r.Plan, "status": r.Status, "since": r.Since, "via": r.Source}
					if r.Until != "" {
						it["until"] = r.Until
					}
					items = append(items, it)
				}
				return listResult(items, page, limit, n), nil
			},
		},
		{
			Name: "commissions_summary", Title: "Commissions summary", Group: group, Ability: to.ability("partner-commissions.viewAny"),
			Description: "Your balances per currency (owed to you and paid out next, on hold until the refund window ends, in " +
				"transit), how many customers you look after, your tier and what the next tier needs. Changes nothing.",
			Annotations: readOnlyTool,
			Allow:       agent,
			Handle: func(ctx context.Context, _ *mcp.Caller, _ mcp.Args) (mcp.Result, error) {
				p, err := partnerFor(ctx, o)
				if err != nil {
					return mcp.Error(err.Error()), nil
				}
				owed, held, transit := map[string]int64{}, map[string]int64{}, map[string]int64{}
				bals, err := m.Balances(ctx, p.ID)
				if err != nil {
					return mcp.Result{}, err
				}
				for _, bl := range bals {
					owed[bl.Currency], held[bl.Currency], transit[bl.Currency] = bl.Payable, bl.Pending, bl.InTransit
				}
				_, live, _ := m.Attributions(ctx, partners.AttributionQuery{PartnerID: p.ID, Live: true, PerPage: 1})
				out := map[string]any{"owed_to_you": moneyMap(owed), "on_hold": moneyMap(held), "in_transit": moneyMap(transit),
					"customers": live, "status": string(p.Status), "tier": nil}
				if t, err := m.Tier(ctx, p.TierID); err == nil {
					out["tier"] = t.Name
				}
				if pr, err := m.Progress(ctx, p.ID); err == nil && pr.Next != nil {
					var lines []map[string]any
					for _, l := range pr.Lines {
						lines = append(lines, map[string]any{"what": l.Label, "progress": l.Text, "met": l.Met})
					}
					out["next_tier"] = map[string]any{"name": pr.Next.Name, "needs": lines}
				}
				return mcp.JSON(out), nil
			},
		},
	}}
}
