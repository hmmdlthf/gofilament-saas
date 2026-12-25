package panels

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/hmmdlthf/golaravel/pkg/mcp"
	"github.com/hmmdlthf/golaravel/pkg/payment"
)

// The partner tools that change data: what a reseller does on its Customers
// and Invitations screens and a distributor on its Resellers screen. They
// call the same Manager methods, for the signed-in partner only, and check
// first that the customer, invitation or access is that partner's.

var (
	changeTool = mcp.Annotations{}
	// moneyTool: it bills someone or stops what they pay for.
	moneyTool = mcp.Annotations{Destructive: true}
)

func toolErr(err error, hints ...string) mcp.Result {
	return mcp.Error("Nothing was changed: "+plainErr(pErr(err)).Error(), hints...)
}

func (o ToolOptions) noEmail() *mcp.Result {
	if o.EmailOff == nil || !o.EmailOff() {
		return nil
	}
	r := mcp.Error("Nothing was sent: this app can't send email now, and this needs one.", "ask the platform to set up email first")
	return &r
}

// maskEmail tells two addresses apart without giving either away.
func maskEmail(e string) string {
	name, host, ok := strings.Cut(e, "@")
	if !ok || name == "" {
		return ""
	}
	return string([]rune(name)[:1]) + "***@" + host
}

// partnerOfKind is the request's partner when it is of the kind.
func partnerOfKind(ctx context.Context, o AgentOptions, kind partners.Kind) (*partners.Partner, *mcp.Result) {
	p, err := partnerFor(ctx, o)
	if err != nil || p.Kind != kind {
		r := mcp.Error(errNoPartner.Error())
		return nil, &r
	}
	return p, nil
}

func customerManageTools(m *partners.Manager, o AgentOptions, to ToolOptions, group string) []mcp.Tool {
	b := m.Billing()
	reseller := hasPartner(m, o, partners.Reseller)
	const update = "partner-customers.update"
	workspaceArg := mcp.String("The customer's workspace key from customers_list")
	priceArg := mcp.String("price_id from plans_list")

	// mine is the signed-in reseller and its customer's workspace.
	mine := func(ctx context.Context, a mcp.Args) (*partners.Partner, string, *mcp.Result) {
		p, bad := partnerOfKind(ctx, o, partners.Reseller)
		if bad != nil {
			return nil, "", bad
		}
		id := strings.TrimSpace(a.String("workspace"))
		if at, err := m.AttributionFor(ctx, id); id == "" || err != nil || at.PartnerID != p.ID {
			r := mcp.Error(fmt.Sprintf("%q is not one of your customers.", id), "call customers_list for their keys")
			return nil, "", &r
		}
		return p, id, nil
	}
	// subscribed is mine with the customer's subscription.
	subscribed := func(ctx context.Context, a mcp.Args) (*partners.Partner, *saas.Subscription, *mcp.Result) {
		p, id, bad := mine(ctx, a)
		if bad != nil {
			return nil, nil, bad
		}
		s, err := b.LiveSubscription(ctx, id)
		if err != nil {
			r := mcp.Error("This customer has no plan.", "call customers_order to order one")
			return nil, nil, &r
		}
		return p, s, nil
	}
	done := func(ctx context.Context, s *saas.Subscription) mcp.Result {
		return mcp.JSON(map[string]any{"workspace": s.TenantID, "subscription": subscriptionItem(subscriptionRow(ctx, b, s))})
	}
	// priceName is a price for a confirmation ("Pro · USD 49.00 / month").
	priceName := func(id string) string {
		ctx := context.Background()
		pr, err := b.Price(ctx, id)
		if err != nil {
			return id
		}
		if pl, err := b.Plan(ctx, pr.PlanID); err == nil {
			return pl.Name + " · " + pr.LabelWithSetup()
		}
		return pr.LabelWithSetup()
	}
	seats := func(a mcp.Args) string {
		if n, ok := a.Int64("quantity"); ok && n > 1 {
			return fmt.Sprintf(" (%d seats)", n)
		}
		return ""
	}
	quantity := func(a mcp.Args) (int, *mcp.Result) {
		if !a.Has("quantity") {
			return 0, nil
		}
		n, ok := a.Int64("quantity")
		if !ok || n < 1 || n > 100000 {
			r := mcp.Error("quantity is a number of seats, 1 or more")
			return 0, &r
		}
		return int(n), nil
	}

	return []mcp.Tool{
		{
			Name: "customers_create", Title: "Create a customer", Group: group, Ability: to.change("partner-customers.create"), Allow: reseller,
			Description: "Creates a new customer's workspace, with you as their partner, and emails the owner a link to choose a password. " +
				"It has no plan yet: order one with customers_order. For a company that already has a workspace use customers_invite. " +
				"Returns the workspace key.",
			Input: mcp.Object(map[string]mcp.Schema{
				"name":     mcp.String("The company's name"),
				"email":    mcp.String("The owner's email address, as the user gave it"),
				"country":  mcp.String("Two-letter country code, e.g. LK"),
				"currency": mcp.String("Three-letter billing currency, e.g. LKR"),
				"tax_id":   mcp.String("Tax number for invoices"),
				"address":  mcp.String("Address for invoices"),
			}, "name", "email"),
			Annotations: changeTool,
			Summary: func(a mcp.Args) string {
				return fmt.Sprintf("Create a workspace for %s and email %s", a.String("name"), a.String("email"))
			},
			Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				p, bad := partnerOfKind(ctx, o, partners.Reseller)
				if bad == nil {
					bad = to.noEmail()
				}
				if bad != nil {
					return *bad, nil
				}
				_, at, err := m.CreateCustomer(ctx, p.ID, partners.NewCustomer{Name: a.String("name"), Email: a.String("email"),
					Country: a.String("country"), Currency: a.String("currency"), TaxID: a.String("tax_id"), Address: a.String("address")})
				if err != nil {
					return toolErr(err), nil
				}
				out := map[string]any{"workspace": at.TenantID, "name": at.CustomerLabel, "plan": nil}
				if gs, _, err := m.AccessGrants(ctx, partners.AccessQuery{PartnerID: p.ID, TenantID: at.TenantID, Status: partners.AccessActive}); err == nil {
					for _, g := range gs {
						if g.Live(m.Now()) {
							out["access"] = map[string]any{"role": payment.Pick(accessRoleOptions(m)[g.Role], g.Role), "until": day(g.ExpiresAt)}
						}
					}
				}
				return mcp.JSON(out), nil
			},
		},
		{
			Name: "customers_invite", Title: "Invite an existing customer", Group: group, Ability: to.change("customer-invitations.create"), Allow: reseller,
			Description: "Asks a company that already has a workspace to make you their partner, by email. Until they accept you can't " +
				"see them or order for them.",
			Input: mcp.Object(map[string]mcp.Schema{
				"email":   mcp.String("The customer's billing or admin email address, as the user gave it"),
				"name":    mcp.String("The company's name"),
				"message": mcp.String("A message for the email"),
			}, "email"),
			Annotations: changeTool,
			Summary:     func(a mcp.Args) string { return "Invite " + a.String("email") + " to be your customer" },
			Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				p, bad := partnerOfKind(ctx, o, partners.Reseller)
				if bad == nil {
					bad = to.noEmail()
				}
				if bad != nil {
					return *bad, nil
				}
				i, err := m.InviteCustomer(ctx, p.ID, partners.CustomerInviteRequest{Email: a.String("email"), Name: a.String("name"),
					Message: a.String("message")})
				if err != nil {
					return toolErr(err), nil
				}
				return mcp.JSON(map[string]any{"id": i.ID, "state": "Waiting", "expires": day(i.ExpiresAt)}), nil
			},
		},
		{
			Name: "customers_invitations_list", Title: "List customer invitations", Group: group, Ability: to.ability("customer-invitations.viewAny"), Allow: reseller,
			Description: "Your invitations to existing customers, newest first, and their answers. Email addresses are shortened. " +
				"Returns {items, next_cursor, total}. Changes nothing.",
			Input:       pagingProps(nil),
			Annotations: readOnlyTool,
			Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				page, limit, bad := toolPage(a)
				if bad != nil {
					return *bad, nil
				}
				p, bad := partnerOfKind(ctx, o, partners.Reseller)
				if bad != nil {
					return *bad, nil
				}
				list, n, err := m.CustomerInvites(ctx, p.ID, page, limit)
				if err != nil {
					return mcp.Result{}, err
				}
				items := make([]map[string]any, len(list))
				for i, x := range list {
					r := customerInviteRow(m, x)
					items[i] = map[string]any{"id": x.ID, "name": x.Name, "email": maskEmail(x.Email), "state": r.State, "sent": r.Sent, "answered": r.Answer}
				}
				return listResult(items, page, limit, n), nil
			},
		},
		{
			Name: "customers_invitations_withdraw", Title: "Withdraw a customer invitation", Group: group, Ability: to.change("customer-invitations.update"), Allow: reseller,
			Description: "Withdraws an invitation that was not answered yet: the customer can't accept it any more.",
			Input:       mcp.Object(map[string]mcp.Schema{"id": mcp.String("Invitation id from customers_invitations_list")}, "id"),
			Annotations: changeTool,
			Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				p, bad := partnerOfKind(ctx, o, partners.Reseller)
				if bad != nil {
					return *bad, nil
				}
				if _, err := m.CancelCustomerInvite(ctx, p.ID, a.String("id")); err != nil {
					return toolErr(err, "call customers_invitations_list for the ids"), nil
				}
				return mcp.JSON(map[string]any{"id": a.String("id"), "state": "Withdrawn"}), nil
			},
		},
		{
			Name: "plans_list", Title: "List plans to order", Group: group, Ability: to.ability("partner-customers.viewAny"), Allow: reseller,
			Description: "The plans and prices you can order for your customers. Amounts are decimal strings in their currency; " +
				"your_cost is what you pay, and your_price what your customers pay, when you set the prices. Changes nothing.",
			Annotations: readOnlyTool,
			Handle: func(ctx context.Context, _ *mcp.Caller, _ mcp.Args) (mcp.Result, error) {
				p, bad := partnerOfKind(ctx, o, partners.Reseller)
				if bad != nil {
					return *bad, nil
				}
				items, err := orderablePrices(ctx, m, p)
				if err != nil {
					return mcp.Result{}, err
				}
				return mcp.JSON(map[string]any{"items": items, "total": len(items)}), nil
			},
		},
		{
			Name: "customers_order", Title: "Order a plan for a customer", Group: group, Ability: to.change(update), Allow: reseller,
			Description: "Subscribes one of your customers to a plan. This starts billing, after the free trial if there is one. " +
				"The customer must have no plan yet: to change one use customers_change_plan.",
			Input: mcp.Object(map[string]mcp.Schema{
				"workspace":          workspaceArg,
				"price_id":           priceArg,
				"quantity":           mcp.Integer("Seats (default 1)"),
				"trial_days":         mcp.Integer("Free trial days; leave out for the plan's own trial"),
				"customer_price":     mcp.String("Price for this customer, e.g. 120.00; only if you set your own prices, leave out for your default"),
				"customer_setup_fee": mcp.String("Setup fee for this customer; only if you set your own prices"),
			}, "workspace", "price_id"),
			Annotations: moneyTool,
			Summary: func(a mcp.Args) string {
				s := fmt.Sprintf("Order %s%s for customer %s", priceName(a.String("price_id")), seats(a), a.String("workspace"))
				if v := a.String("customer_price"); v != "" {
					s += ", at the price " + v
				}
				if v := a.String("customer_setup_fee"); v != "" {
					s += ", with the setup fee " + v
				}
				if n, ok := a.Int64("trial_days"); ok {
					s += fmt.Sprintf(", with %d free trial days", n)
				}
				return s
			},
			Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				p, id, bad := mine(ctx, a)
				if bad != nil {
					return *bad, nil
				}
				if _, err := b.LiveSubscription(ctx, id); err == nil {
					return mcp.Error("Nothing was changed: this customer already has a plan.", "call customers_change_plan to change it"), nil
				}
				req := partners.OrderRequest{PriceID: a.String("price_id"), By: actor(ctx)}
				pr, err := b.Price(ctx, req.PriceID)
				if err != nil {
					return mcp.Error("Nothing was changed: no such price.", "call plans_list for the price ids"), nil
				}
				if req.Quantity, bad = quantity(a); bad != nil {
					return *bad, nil
				}
				req.Quantity = max(req.Quantity, 1)
				if req.Amount, err = parseOptionalMoney(a.String("customer_price"), pr.Currency); err != nil {
					return toolErr(err), nil
				}
				if req.SetupFee, err = parseOptionalMoney(a.String("customer_setup_fee"), pr.Currency); err != nil {
					return toolErr(err), nil
				}
				if a.Has("trial_days") {
					n, ok := a.Int64("trial_days")
					if !ok || n < 0 || n > 3650 {
						return mcp.Error("trial_days is a number of days, 0 or more"), nil
					}
					days := int(n)
					req.TrialDays = &days
				}
				s, err := m.Order(ctx, p.ID, id, req)
				if err != nil {
					return toolErr(err), nil
				}
				return done(ctx, s), nil
			},
		},
		{
			Name: "customers_change_plan", Title: "Change a customer's plan", Group: group, Ability: to.change(update), Allow: reseller,
			Description: "Moves a customer to another plan or price, or changes their seats: now (the difference is billed) or at the next renewal.",
			Input: mcp.Object(map[string]mcp.Schema{
				"workspace": workspaceArg,
				"price_id":  mcp.String("New price_id from plans_list; leave out to change only the seats"),
				"quantity":  mcp.Integer("New number of seats; leave out to keep them"),
				"when":      mcp.Enum("When it changes", "now", "period_end"),
			}, "workspace", "when"),
			Annotations: moneyTool,
			Summary: func(a mcp.Args) string {
				to := "the same plan"
				if id := a.String("price_id"); id != "" {
					to = priceName(id)
				}
				if n, ok := a.Int64("quantity"); ok {
					to += fmt.Sprintf(" (%d seats)", n)
				}
				when := "now"
				if a.String("when") == "period_end" {
					when = "at the next renewal"
				}
				return fmt.Sprintf("Change customer %s to %s, %s", a.String("workspace"), to, when)
			},
			Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				p, s, bad := subscribed(ctx, a)
				if bad != nil {
					return *bad, nil
				}
				atEnd, bad := periodEnd(a)
				if bad != nil {
					return *bad, nil
				}
				req := saas.ChangeRequest{PriceID: a.String("price_id"), AtPeriodEnd: &atEnd}
				if req.Quantity, bad = quantity(a); bad != nil {
					return *bad, nil
				}
				if req.PriceID == "" && req.Quantity == 0 {
					return mcp.Error("Nothing was changed: give a price_id, a quantity, or both."), nil
				}
				s, err := m.ChangeOrder(ctx, p.ID, s.ID, req)
				if err != nil {
					return toolErr(err), nil
				}
				return done(ctx, s), nil
			},
		},
		{
			Name: "customers_cancel_plan", Title: "Cancel a customer's plan", Group: group, Ability: to.change(update), Allow: reseller,
			Description: "Cancels a customer's subscription: at the end of the paid period, or now (they lose the plan at once).",
			Input: mcp.Object(map[string]mcp.Schema{
				"workspace": workspaceArg,
				"when":      mcp.Enum("When it ends", "period_end", "now"),
				"reason":    mcp.String("Why"),
			}, "workspace", "when"),
			Annotations: moneyTool,
			Summary: func(a mcp.Args) string {
				when := "now"
				if a.String("when") == "period_end" {
					when = "at the end of the paid period"
				}
				return fmt.Sprintf("Cancel the plan of customer %s, %s", a.String("workspace"), when)
			},
			Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				p, s, bad := subscribed(ctx, a)
				if bad != nil {
					return *bad, nil
				}
				atEnd, bad := periodEnd(a)
				if bad != nil {
					return *bad, nil
				}
				s, err := m.CancelOrder(ctx, p.ID, s.ID, atEnd, a.String("reason"))
				if err != nil {
					return toolErr(err), nil
				}
				return done(ctx, s), nil
			},
		},
		{
			Name: "customers_keep_plan", Title: "Keep a canceled plan", Group: group, Ability: to.change(update), Allow: reseller,
			Description: "Undoes a cancel at the end of the period: the subscription continues and renews.",
			Input:       mcp.Object(map[string]mcp.Schema{"workspace": workspaceArg}, "workspace"),
			Annotations: moneyTool,
			Summary: func(a mcp.Args) string {
				return "Keep the plan of customer " + a.String("workspace") + ": it renews again"
			},
			Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				p, s, bad := subscribed(ctx, a)
				if bad != nil {
					return *bad, nil
				}
				s, err := m.ResumeOrder(ctx, p.ID, s.ID)
				if err != nil {
					return toolErr(err), nil
				}
				return done(ctx, s), nil
			},
		},
		{
			Name: "customers_request_access", Title: "Ask for access to a customer's workspace", Group: group, Ability: to.change(update), Allow: reseller,
			Description: "Asks a customer to let you work in their workspace with a role, for some days. They approve it in their own panel; " +
				"then the client tools work there.",
			Input: mcp.Object(map[string]mcp.Schema{
				"workspace": workspaceArg,
				"role":      mcp.Enum("The role: "+roleList(accessRoleOptions(m)), enumKeys(accessRoleOptions(m))...),
				"days":      mcp.Integer("For how many days (default 30)"),
				"note":      mcp.String("Why, for the customer"),
			}, "workspace", "role"),
			Annotations: changeTool,
			Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				p, id, bad := mine(ctx, a)
				if bad != nil {
					return *bad, nil
				}
				days := 30
				if n, ok := a.Int64("days"); ok {
					days = int(min(max(n, 0), 100000))
				}
				g, err := m.RequestAccess(ctx, p.ID, id, a.String("role"), days, a.String("note"), actor(ctx))
				if err != nil {
					return toolErr(err), nil
				}
				return mcp.JSON(map[string]any{"workspace": id, "role": g.Role, "days": g.Days, "state": "requested",
					"next": "the customer approves it in their own panel"}), nil
			},
		},
		{
			Name: "customers_end_access", Title: "End your access to a customer's workspace", Group: group, Ability: to.change(update), Allow: reseller,
			Description: "Ends your access to a customer's workspace, and withdraws requests they have not answered. To work there again you ask again.",
			Input:       mcp.Object(map[string]mcp.Schema{"workspace": workspaceArg}, "workspace"),
			Annotations: changeTool,
			Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				p, id, bad := mine(ctx, a)
				if bad != nil {
					return *bad, nil
				}
				gs, _, err := m.AccessGrants(ctx, partners.AccessQuery{PartnerID: p.ID, TenantID: id})
				if err != nil {
					return mcp.Result{}, err
				}
				n := 0
				for _, g := range gs {
					if g.Status != partners.AccessRequested && !g.Live(m.Now()) {
						continue
					}
					if _, err := m.RevokeAccess(ctx, g.ID, "", p.ID, actor(ctx), "ended by the partner"); err != nil {
						return mcp.Result{}, err
					}
					n++
				}
				if n == 0 {
					return mcp.Error("Nothing was changed: you have no access to this workspace."), nil
				}
				return mcp.JSON(map[string]any{"workspace": id, "ended": n}), nil
			},
		},
	}
}

func periodEnd(a mcp.Args) (bool, *mcp.Result) {
	switch a.String("when") {
	case "period_end":
		return true, nil
	case "now":
		return false, nil
	}
	r := mcp.Error(`when is "now" or "period_end"`)
	return false, &r
}

// roleList is "manager (Runs the shop), cashier (The till)".
func roleList(roles map[string]string) string {
	out := make([]string, 0, len(roles))
	for _, k := range enumKeys(roles) {
		out = append(out, k+" = "+roles[k])
	}
	return strings.Join(out, "; ")
}

// orderablePrices are what a reseller can order: every price on sale, or
// for one that sets its prices those it can sell.
func orderablePrices(ctx context.Context, m *partners.Manager, p *partners.Partner) ([]map[string]any, error) {
	b := m.Billing()
	plans, err := b.Plans(ctx)
	if err != nil {
		return nil, err
	}
	items := []map[string]any{}
	for _, pl := range plans {
		if pl.Archived {
			continue
		}
		prices, err := b.Prices(ctx, pl.ID)
		if err != nil {
			return nil, err
		}
		for _, pr := range prices {
			if pr.Archived {
				continue
			}
			it := map[string]any{"price_id": pr.ID, "plan": pl.Name, "description": pl.Description, "price": pr.Label(), "currency": pr.Currency,
				"amount": money(pr.Amount, pr.Currency), "setup_fee": money(pr.SetupFee, pr.Currency), "interval": string(pr.Interval),
				"per_seat": pr.PerSeat, "trial_days": pl.TrialDays}
			switch p.Mode() {
			case partners.PartnerBills:
				if pr.Collection == saas.CollectGateway {
					continue
				}
				_, cost, err := m.Cost(ctx, p, pr, m.Now())
				if err != nil {
					continue
				}
				yours, ok := p.Prices[pr.ID]
				if !ok {
					yours = pr.Amount
				}
				it["your_cost"], it["your_price"] = money(cost, pr.Currency), money(yours, pr.Currency)
			case partners.PartnerPrice:
				if pr.Collection == saas.CollectGateway {
					continue
				}
				cost, err := m.Wholesale(ctx, p, pr)
				if err != nil {
					continue // not on its price list
				}
				it["your_cost"] = money(cost, pr.Currency)
				if h := p.SellPrices[pr.ID]; len(h) > 0 {
					it["your_price"], it["your_setup_fee"] = money(h[len(h)-1].Amount, pr.Currency), money(h[len(h)-1].SetupFee, pr.Currency)
				}
			}
			items = append(items, it)
		}
	}
	return items, nil
}

func resellerManageTools(m *partners.Manager, o AgentOptions, to ToolOptions, group string) []mcp.Tool {
	distributor := hasPartner(m, o, partners.Distributor)
	// invites are the distributor's invitations, newest first.
	invites := func(ctx context.Context, d *partners.Partner) ([]*partners.Invite, error) {
		all, _, err := m.Invites(ctx, partners.Filter{})
		if err != nil {
			return nil, err
		}
		return slices.DeleteFunc(all, func(i *partners.Invite) bool { return i.ParentID != d.ID }), nil
	}
	return []mcp.Tool{
		{
			Name: "resellers_invite", Title: "Invite a reseller", Group: group, Ability: to.change("my-resellers.create"), Allow: distributor,
			Description: "Emails a company an invitation to become your reseller. They apply through the link; the platform reviews the application.",
			Input: mcp.Object(map[string]mcp.Schema{
				"email": mcp.String("The company's email address, as the user gave it"),
				"name":  mcp.String("The company's name"),
				"billing": mcp.Enum("How their customers are billed: partner_bills = by the reseller, at its prices (it buys from you); "+
					"partner_price = by the platform, at the reseller's prices (you earn your price list less your cost). Default partner_bills",
					string(partners.PartnerBills), string(partners.PartnerPrice)),
			}, "email"),
			Annotations: changeTool,
			Summary:     func(a mcp.Args) string { return "Invite " + a.String("email") + " to be your reseller" },
			Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				d, bad := partnerOfKind(ctx, o, partners.Distributor)
				if bad == nil {
					bad = to.noEmail()
				}
				if bad != nil {
					return *bad, nil
				}
				i, _, err := m.InviteResellerAs(ctx, d.ID, a.String("email"), a.String("name"), billingMode(a.String("billing")))
				if err != nil {
					return toolErr(err), nil
				}
				return mcp.JSON(map[string]any{"invitation": inviteRef(i), "state": "sent", "expires": day(i.ExpiresAt)}), nil
			},
		},
		{
			Name: "resellers_invitations_list", Title: "List reseller invitations", Group: group, Ability: to.ability("my-resellers.viewAny"), Allow: distributor,
			Description: "The invitations you sent to resellers and where each is: sent, applied, approved, rejected, expired or canceled. " +
				"Email addresses are shortened. Returns {items, next_cursor, total}. Changes nothing.",
			Input:       pagingProps(nil),
			Annotations: readOnlyTool,
			Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				page, limit, bad := toolPage(a)
				if bad != nil {
					return *bad, nil
				}
				d, bad := partnerOfKind(ctx, o, partners.Distributor)
				if bad != nil {
					return *bad, nil
				}
				list, err := invites(ctx, d)
				if err != nil {
					return mcp.Result{}, err
				}
				var items []map[string]any
				for _, i := range pageOf(list, page, limit) {
					items = append(items, map[string]any{"invitation": inviteRef(i), "name": i.Name, "email": maskEmail(i.Email),
						"state": string(m.InviteState(ctx, i)), "sent": day(i.CreatedAt), "expires": day(i.ExpiresAt)})
				}
				return listResult(items, page, limit, len(list)), nil
			},
		},
		{
			Name: "resellers_invitations_withdraw", Title: "Withdraw a reseller invitation", Group: group, Ability: to.change("my-resellers.update"), Allow: distributor,
			Description: "Withdraws an invitation nobody applied with yet: its link stops working.",
			Input:       mcp.Object(map[string]mcp.Schema{"invitation": mcp.String("invitation from resellers_invitations_list")}, "invitation"),
			Annotations: changeTool,
			Handle: func(ctx context.Context, _ *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				d, bad := partnerOfKind(ctx, o, partners.Distributor)
				if bad != nil {
					return *bad, nil
				}
				list, err := invites(ctx, d)
				if err != nil {
					return mcp.Result{}, err
				}
				for _, i := range list {
					if inviteRef(i) == a.String("invitation") {
						if _, err := m.CancelInvite(ctx, i.ID, actor(ctx)); err != nil {
							return toolErr(err), nil
						}
						return mcp.JSON(map[string]any{"invitation": inviteRef(i), "state": "canceled"}), nil
					}
				}
				return mcp.Error("Not one of your invitations.", "call resellers_invitations_list for them"), nil
			},
		},
	}
}

// inviteRef names an invitation without giving away its id, which is the
// token in the application link.
func inviteRef(i *partners.Invite) string {
	sum := sha256.Sum256([]byte("invitation:" + i.ID))
	return hex.EncodeToString(sum[:])[:16]
}
