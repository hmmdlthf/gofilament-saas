package panels

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/infolists"
	"github.com/golaravel/gofilament/pkg/tables"
	"github.com/golaravel/golaravel/pkg/payment"
)

// DelegatedAccessOptions configure DelegatedAccess.
type DelegatedAccessOptions struct {
	// ReturnURL is where a delegate goes after ending the session (the
	// partner panel); default the customer panel's login page.
	ReturnURL string
}

// DelegatedAccess lets partner users open the customers' panel with the
// access their customers approved (gofilament's Panel.DelegatedAccess,
// checked by partners.Manager on every request). The panel needs Roles
// (the delegate gets the granted role's permissions) and Sessions for the
// web. It returns the link builder to give the partner panels
// (AgentOptions.OpenCustomer).
func DelegatedAccess(customerPanel *filament.Panel, m *partners.Manager, opts ...DelegatedAccessOptions) func(token string) string {
	var o DelegatedAccessOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	customerPanel.DelegatedAccess(filament.DelegatedAccess{
		ReturnURL: o.ReturnURL,
		Verify: func(ctx *filament.Context, token string) (*filament.Delegation, error) {
			d, err := m.VerifyDelegation(ctx.GoContext(), token)
			if err != nil {
				return nil, err
			}
			return &filament.Delegation{ID: d.GrantID, UserID: d.PartnerID + ":" + d.Delegate.ID, UserName: d.Delegate.Name,
				UserEmail: d.Delegate.Email, OnBehalfOf: d.PartnerName, TenantID: d.TenantID, TenantName: d.TenantName, Role: d.Role,
				ExpiresAt: d.ExpiresAt}, nil
		},
	})
	return customerPanel.DelegateURL
}

// delegateOf is the signed-in partner user, for an access token.
func delegateOf(fc *filament.Context) partners.Delegate {
	if fc == nil || fc.User() == nil {
		return partners.Delegate{}
	}
	u := fc.User()
	d := partners.Delegate{ID: u.GetAuthIdentifier()}
	if e, ok := u.(interface{ GetEmail() string }); ok {
		d.Email = e.GetEmail()
	}
	if n, ok := u.(interface{ GetName() string }); ok {
		d.Name = n.GetName()
	}
	d.Name = payment.Pick(d.Name, d.Email, d.ID)
	return d
}

func accessRoleOptions(m *partners.Manager) map[string]string {
	if r := m.AccessRoles(); len(r) > 0 {
		return r
	}
	return map[string]string{"support": "Support", "admin": "Admin"}
}

// ---- transfers ---------------------------------------------------------------------

// TransferRow is a transfer as the panels show it.
type TransferRow struct {
	*partners.Transfer
	From      string `json:"from"`
	To        string `json:"to"`
	Direction string `json:"direction"`
	Effective string `json:"effective"`
	State     string `json:"state"`
	LogText   string `json:"log_text"`
}

var transferStates = map[partners.TransferStatus]string{partners.TransferRequested: "Waiting for the customer",
	partners.TransferScheduled: "Scheduled", partners.TransferDisputed: "Disputed", partners.TransferCompleted: "Completed",
	partners.TransferDeclined: "Declined", partners.TransferCanceled: "Canceled"}

var transferColors = map[string]string{"Waiting for the customer": "info", "Scheduled": "warning", "Disputed": "danger",
	"Completed": "success", "Declined": "gray", "Canceled": "gray"}

func transferRow(ctx context.Context, m *partners.Manager, t *partners.Transfer, me string) *TransferRow {
	name := func(id string) string {
		if id == "" {
			return "Direct billing"
		}
		if p, err := m.Partner(ctx, id); err == nil {
			return p.Name
		}
		return id
	}
	r := &TransferRow{Transfer: t, From: name(t.FromPartnerID), To: name(t.ToPartnerID), State: transferStates[t.Status],
		Effective: day(t.EffectiveAt)}
	if t.Immediate && t.EffectiveAt.IsZero() {
		r.Effective = "At once, on consent"
	}
	switch me {
	case "":
	case t.FromPartnerID:
		r.Direction = "Leaving you"
	case t.ToPartnerID:
		r.Direction = "Coming to you"
	}
	var lines []string
	for _, l := range t.Log {
		line := l.At.Format("2006-01-02 15:04") + "  " + l.Text
		if l.By != "" {
			line += " — " + l.By
		}
		lines = append(lines, line)
	}
	r.LogText = strings.Join(lines, "\n")
	return r
}

func transferColumns(t *tables.Table[*TransferRow]) *tables.Table[*TransferRow] {
	return t.Columns(
		tables.TextColumn[*TransferRow]("customer_label").Label("Customer").Weight("bold"),
		tables.TextColumn[*TransferRow]("from").Label("From"),
		tables.TextColumn[*TransferRow]("to").Label("To"),
		tables.TextColumn[*TransferRow]("direction").Label(""),
		tables.BadgeColumn[*TransferRow]("state").Label("State").Colors(transferColors),
		tables.TextColumn[*TransferRow]("effective").Label("Effective"),
	)
}

func transferInfolist(i *infolists.Infolist) *infolists.Infolist {
	return i.Schema(
		infolists.Section("Transfer").Columns(3).Schema(
			infolists.TextEntry("customer_label").Label("Customer").Weight("bold"), infolists.TextEntry("from").Label("From"),
			infolists.TextEntry("to").Label("To"), infolists.TextEntry("state").Label("State"),
			infolists.TextEntry("effective").Label("Effective"), infolists.TextEntry("requested_by").Label("Asked by"),
			infolists.TextEntry("dispute").Label("Dispute"), infolists.TextEntry("resolution").Label("Resolution"),
			infolists.TextEntry("note").Label("Note"),
		),
		infolists.Section("History").Schema(infolists.TextEntry("log_text").Label("")),
	)
}

// myTransfers is a reseller's transfers: customers it asked to take over,
// and its customers leaving (dispute).
func myTransfers(m *partners.Manager, o AgentOptions, group string) *filament.BaseResource[*TransferRow] {
	mine := func(ctx context.Context) (*partners.Partner, error) {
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
	res := filament.NewResource[*TransferRow]("partner-transfers").
		ModelName("Transfer").PluralModelName("Transfers").
		NavigationGroup(group).NavigationIcon("heroicon-arrows-right-left").NavigationSort(5).
		RecordID(func(r *TransferRow) string { return r.ID }).
		CanEdit(func(*filament.Context, *TransferRow) bool { return false }).
		CanDelete(func(*filament.Context, *TransferRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*TransferRow]) *tables.Table[*TransferRow] {
		return transferColumns(t).Actions(
			tables.ViewAction[*TransferRow](),
			tables.Action[*TransferRow]("dispute").Label("Dispute").Icon("heroicon-exclamation-triangle").Color("danger").
				Visible(func(r *TransferRow) bool {
					return r.Direction == "Leaving you" && (r.Status == partners.TransferRequested || r.Status == partners.TransferScheduled)
				}).
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(help(forms.Textarea("reason").Label("Why").Required(), "Staff review it. A dispute can't stop the customer leaving."))
				}).
				Handle(func(ctx context.Context, r *TransferRow, data map[string]any) error {
					p, err := mine(ctx)
					if err != nil {
						return err
					}
					_, err = m.DisputeTransfer(ctx, r.ID, p.ID, str(data["reason"]), actor(ctx))
					return pErr(err)
				}).SuccessMessage("Disputed: staff will review it"),
			tables.Action[*TransferRow]("cancel").Label("Withdraw").Icon("heroicon-x-mark").
				Visible(func(r *TransferRow) bool {
					return r.Direction == "Coming to you" && r.RequestedBy == partners.ByPartner && r.Open()
				}).
				Handle(func(ctx context.Context, r *TransferRow, _ map[string]any) error {
					p, err := mine(ctx)
					if err != nil {
						return err
					}
					_, err = m.CancelTransfer(ctx, r.ID, p.ID, actor(ctx))
					return pErr(err)
				}).SuccessMessage("Withdrawn"),
		)
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(forms.Section("Take over a customer").
			Description("For a customer with another partner, or billed directly. The customer accepts in its billing page; its current partner is told.").
			Columns(2).Schema(
			forms.TextInput("email").Label("Customer's billing email").Email().Required(),
			forms.Textarea("note").Label("Message"),
		))
	})
	res.Infolist(transferInfolist)
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return errNoPartner
		}
		_, err = m.RequestTransfer(ctx.GoContext(), partners.TransferRequest{Email: str(data["email"]), ToPartnerID: p.ID,
			ByKind: partners.ByPartner, By: actor(ctx.GoContext()), Note: str(data["note"])})
		if err != nil {
			return pFieldErr("email", err)
		}
		return nil
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*TransferRow, int, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, 0, nil
		}
		list, n, err := m.Transfers(ctx.GoContext(), partners.TransferQuery{PartnerID: p.ID, Page: page, PerPage: perPage})
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*TransferRow, len(list))
		for i, t := range list {
			rows[i] = transferRow(ctx.GoContext(), m, t, p.ID)
		}
		return rows, n, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*TransferRow, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		t, err := m.Transfer(ctx.GoContext(), id)
		if err != nil || (t.FromPartnerID != p.ID && t.ToPartnerID != p.ID) {
			return nil, fmt.Errorf("record not found")
		}
		return transferRow(ctx.GoContext(), m, t, p.ID), nil
	})
	return res
}

// ---- delegated access ---------------------------------------------------------------

// AccessRow is an access grant as the panels show it.
type AccessRow struct {
	*partners.AccessGrant
	Partner  string `json:"partner"`
	Customer string `json:"customer"`
	RoleName string `json:"role_name"`
	State    string `json:"state"`
	Until    string `json:"until"`
	OpenLink string `json:"open_link,omitempty"`
}

var accessStates = map[partners.AccessStatus]string{partners.AccessRequested: "Requested", partners.AccessActive: "Active",
	partners.AccessDeclined: "Declined", partners.AccessRevoked: "Revoked", partners.AccessExpired: "Expired"}

var accessColors = map[string]string{"Requested": "info", "Active": "success", "Declined": "gray", "Revoked": "danger", "Expired": "gray"}

func accessRow(ctx context.Context, m *partners.Manager, g *partners.AccessGrant) *AccessRow {
	r := &AccessRow{AccessGrant: g, Customer: g.TenantID, RoleName: payment.Pick(accessRoleOptions(m)[g.Role], g.Role),
		State: accessStates[g.Status], Until: day(g.ExpiresAt)}
	if g.Status == partners.AccessActive && !g.Live(m.Now()) {
		r.State = "Expired"
	}
	if p, err := m.Partner(ctx, g.PartnerID); err == nil {
		r.Partner = p.Name
	}
	if c, err := m.Billing().CustomerByTenant(ctx, g.TenantID); err == nil {
		r.Customer = c.Name
	}
	return r
}

// myAccess is a reseller's delegated access to its customers' panels.
func myAccess(m *partners.Manager, o AgentOptions, group string) *filament.BaseResource[*AccessRow] {
	res := readOnly(filament.NewResource[*AccessRow]("partner-access").
		ModelName("Access").PluralModelName("Customer access").
		NavigationGroup(group).NavigationIcon("heroicon-key").NavigationSort(6).
		RecordID(func(r *AccessRow) string { return r.ID }))
	res.Table(func(t *tables.Table[*AccessRow]) *tables.Table[*AccessRow] {
		return t.Columns(
			tables.TextColumn[*AccessRow]("customer").Label("Customer").Weight("bold"),
			tables.TextColumn[*AccessRow]("role_name").Label("Role"),
			tables.BadgeColumn[*AccessRow]("state").Label("State").Colors(accessColors),
			tables.TextColumn[*AccessRow]("until").Label("Until"),
		).Actions(
			tables.Action[*AccessRow]("open").Label("Open their panel").Icon("heroicon-arrow-top-right-on-square").
				Visible(func(r *AccessRow) bool { return r.OpenLink != "" }).URL(func(r *AccessRow) string { return r.OpenLink }),
			tables.Action[*AccessRow]("end").Label("Give up").Icon("heroicon-x-mark").Color("danger").
				Visible(func(r *AccessRow) bool {
					return r.Status == partners.AccessActive || r.Status == partners.AccessRequested
				}).
				RequiresConfirmation().
				Handle(func(ctx context.Context, r *AccessRow, _ map[string]any) error {
					fc := filament.FromContext(ctx)
					if fc == nil {
						return errNoPartner
					}
					p, err := o.PartnerOf(fc)
					if err != nil {
						return errNoPartner
					}
					_, err = m.RevokeAccess(ctx, r.ID, "", p.ID, actor(ctx), "given up by the partner")
					return pErr(err)
				}).SuccessMessage("Access ended"),
		)
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*AccessRow, int, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, 0, nil
		}
		list, n, err := m.AccessGrants(ctx.GoContext(), partners.AccessQuery{PartnerID: p.ID, Page: page, PerPage: perPage})
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*AccessRow, len(list))
		for i, g := range list {
			rows[i] = accessRow(ctx.GoContext(), m, g)
			if o.OpenCustomer != nil && g.Live(m.Now()) {
				if tok, err := m.DelegationToken(ctx.GoContext(), g.ID, delegateOf(ctx)); err == nil {
					rows[i].OpenLink = o.OpenCustomer(tok)
				}
			}
		}
		return rows, n, nil
	})
	return res
}

// requestAccessAction asks for delegated access from a customer row.
func requestAccessAction(m *partners.Manager, o AgentOptions) *tables.TableAction[*ResellerCustomerRow] {
	return tables.Action[*ResellerCustomerRow]("access").Label("Ask for access").Icon("heroicon-key").
		Form(func(f *forms.Form) *forms.Form {
			return f.Schema(
				forms.Select("role").Label("Role in their panel").Required().Options(accessRoleOptions(m)),
				forms.TextInput("days").Label("For (days)").Numeric().Required().Default("30"),
				forms.Textarea("note").Label("Why"),
			)
		}).
		Handle(func(ctx context.Context, r *ResellerCustomerRow, data map[string]any) error {
			fc := filament.FromContext(ctx)
			if fc == nil {
				return errNoPartner
			}
			p, err := o.PartnerOf(fc)
			if err != nil {
				return errNoPartner
			}
			days, _ := strconv.Atoi(str(data["days"]))
			_, err = m.RequestAccess(ctx, p.ID, r.ID, str(data["role"]), days, str(data["note"]), actor(ctx))
			return pErr(err)
		}).SuccessMessage("Asked: the customer approves it in its billing page")
}

// ---- the customer's side -----------------------------------------------------------------

// partnerLinkExtras adds transfers and access to the customer's "Your
// partner" rows.
func partnerLinkExtras(ctx *filament.Context, m *partners.Manager, tenant string, out []*PartnerLinkRow) []*PartnerLinkRow {
	c := ctx.GoContext()
	if ts, _, err := m.Transfers(c, partners.TransferQuery{TenantID: tenant, Open: true}); err == nil {
		_, aerr := m.AttributionFor(c, tenant)
		for _, t := range ts {
			row := transferRow(c, m, t, "")
			r := &PartnerLinkRow{ID: t.ID, Kind: "transfer", Partner: row.To, Type: "Change of partner", Since: day(t.CreatedAt),
				Message: t.Note, State: row.State, HasPartner: aerr == nil}
			if t.Status == partners.TransferScheduled {
				r.Message = strings.TrimSpace("Moves on " + row.Effective + ". " + t.Note)
			}
			out = append(out, r)
		}
	}
	if gs, _, err := m.AccessGrants(c, partners.AccessQuery{TenantID: tenant}); err == nil {
		for _, g := range gs {
			if g.Status != partners.AccessRequested && !g.Live(m.Now()) {
				continue
			}
			row := accessRow(c, m, g)
			r := &PartnerLinkRow{ID: g.ID, Kind: "access", Partner: row.Partner, Type: "Access: " + row.RoleName, Since: day(g.CreatedAt),
				Message: g.Note, State: "Access requested"}
			if g.Status == partners.AccessActive {
				r.State, r.Message = "Access active", "Until "+row.Until
			} else {
				r.Message = strings.TrimSpace(fmt.Sprintf("For %d days. %s", g.Days, g.Note))
			}
			out = append(out, r)
		}
	}
	return out
}

func customerTransferActions(m *partners.Manager, o CustomerOptions) []*tables.TableAction[*PartnerLinkRow] {
	tenantOf := func(ctx context.Context) (string, error) {
		fc := filament.FromContext(ctx)
		if fc == nil {
			return "", errors.New("no tenant")
		}
		return o.TenantOf(fc), nil
	}
	acceptTransfer := func(ctx context.Context, r *PartnerLinkRow, _ map[string]any) error {
		t, err := tenantOf(ctx)
		if err != nil {
			return err
		}
		_, err = m.AcceptTransfer(ctx, r.ID, t, actor(ctx))
		return pErr(err)
	}
	requested := func(r *PartnerLinkRow) bool {
		return r.Kind == "transfer" && r.State == transferStates[partners.TransferRequested]
	}
	// Two Accepts, as a confirmation's text is one per panel: a customer
	// with a current partner is told that partner hears of it; a direct
	// customer isn't.
	return []*tables.TableAction[*PartnerLinkRow]{
		tables.Action[*PartnerLinkRow]("accept_transfer").Label("Accept").Icon("heroicon-check").Color("success").
			Visible(func(r *PartnerLinkRow) bool { return requested(r) && !r.HasPartner }).
			RequiresConfirmation().ModalHeading("Change partner").
			ModalDescription("You move to this partner at your next renewal.").
			Handle(acceptTransfer).SuccessMessage("Accepted"),
		tables.Action[*PartnerLinkRow]("accept_transfer_partner").Label("Accept").Icon("heroicon-check").Color("success").
			Visible(func(r *PartnerLinkRow) bool { return requested(r) && r.HasPartner }).
			RequiresConfirmation().ModalHeading("Change partner").
			ModalDescription("You move to this partner at your next renewal. Your current partner is told.").
			Handle(acceptTransfer).SuccessMessage("Accepted"),
		tables.Action[*PartnerLinkRow]("decline_transfer").Label("Decline").Icon("heroicon-x-mark").Color("danger").
			Visible(func(r *PartnerLinkRow) bool {
				return r.Kind == "transfer" && r.State == transferStates[partners.TransferRequested]
			}).
			Handle(func(ctx context.Context, r *PartnerLinkRow, _ map[string]any) error {
				t, err := tenantOf(ctx)
				if err != nil {
					return err
				}
				_, err = m.DeclineTransfer(ctx, r.ID, t, actor(ctx))
				return pErr(err)
			}).SuccessMessage("Declined"),
		tables.Action[*PartnerLinkRow]("approve_access").Label("Approve").Icon("heroicon-check").Color("success").
			Visible(func(r *PartnerLinkRow) bool { return r.Kind == "access" && r.State == "Access requested" }).
			RequiresConfirmation().ModalHeading("Give your partner access").
			ModalDescription("Their people can work in your account with this role until it ends. You can revoke it at any time.").
			Handle(func(ctx context.Context, r *PartnerLinkRow, _ map[string]any) error {
				t, err := tenantOf(ctx)
				if err != nil {
					return err
				}
				_, err = m.ApproveAccess(ctx, r.ID, t, actor(ctx))
				return pErr(err)
			}).SuccessMessage("Access given"),
		tables.Action[*PartnerLinkRow]("decline_access").Label("Decline").Icon("heroicon-x-mark").
			Visible(func(r *PartnerLinkRow) bool { return r.Kind == "access" && r.State == "Access requested" }).
			Handle(func(ctx context.Context, r *PartnerLinkRow, _ map[string]any) error {
				t, err := tenantOf(ctx)
				if err != nil {
					return err
				}
				_, err = m.DeclineAccess(ctx, r.ID, t, actor(ctx))
				return pErr(err)
			}).SuccessMessage("Declined"),
		tables.Action[*PartnerLinkRow]("revoke_access").Label("Revoke").Icon("heroicon-no-symbol").Color("danger").
			Visible(func(r *PartnerLinkRow) bool { return r.Kind == "access" && r.State == "Access active" }).
			RequiresConfirmation().
			Handle(func(ctx context.Context, r *PartnerLinkRow, _ map[string]any) error {
				t, err := tenantOf(ctx)
				if err != nil {
					return err
				}
				_, err = m.RevokeAccess(ctx, r.ID, t, "", actor(ctx), "revoked by the customer")
				return pErr(err)
			}).SuccessMessage("Access revoked"),
		tables.Action[*PartnerLinkRow]("go_direct").Label("Leave this partner").Icon("heroicon-arrow-right-on-rectangle").Color("danger").
			Visible(func(r *PartnerLinkRow) bool { return r.Kind == "partner" }).
			RequiresConfirmation().ModalHeading("Be billed by us directly").
			ModalDescription("From your next renewal we bill you directly and your partner no longer manages your account. They are told.").
			Handle(func(ctx context.Context, r *PartnerLinkRow, _ map[string]any) error {
				t, err := tenantOf(ctx)
				if err != nil {
					return err
				}
				_, err = m.RequestTransfer(ctx, partners.TransferRequest{TenantID: t, ByKind: partners.ByCustomer, By: actor(ctx)})
				return pErr(err)
			}).SuccessMessage("You'll be billed directly from your next renewal"),
	}
}

// ---- the super admin's side --------------------------------------------------------------

func transfersResource(m *partners.Manager) *filament.BaseResource[*TransferRow] {
	res := readOnly(filament.NewResource[*TransferRow]("partner-transfers").
		ModelName("Transfer").PluralModelName("Transfers").
		NavigationGroup(PartnersGroup).NavigationIcon("heroicon-arrows-right-left").NavigationSort(11).
		RecordID(func(r *TransferRow) string { return r.ID }).
		NavigationBadge(func(ctx *filament.Context) string {
			_, n, _ := m.Transfers(ctx.GoContext(), partners.TransferQuery{Status: partners.TransferDisputed, PerPage: 1})
			if n == 0 {
				return ""
			}
			return strconv.Itoa(n)
		}))
	res.Table(func(t *tables.Table[*TransferRow]) *tables.Table[*TransferRow] {
		states := map[string]string{}
		for k, v := range transferStates {
			states[string(k)] = v
		}
		return transferColumns(t).Filters(tables.SelectFilter("status").Label("State").Options(states)).Actions(
			tables.ViewAction[*TransferRow](),
			tables.Action[*TransferRow]("allow").Label("Let it go ahead").Icon("heroicon-check").Color("success").
				Visible(func(r *TransferRow) bool { return r.Status == partners.TransferDisputed }).
				Form(func(f *forms.Form) *forms.Form { return f.Schema(forms.Textarea("note").Label("Note")) }).
				Handle(func(ctx context.Context, r *TransferRow, data map[string]any) error {
					_, err := m.ResolveDispute(ctx, r.ID, true, str(data["note"]), actor(ctx))
					return pErr(err)
				}).SuccessMessage("The transfer goes ahead"),
			tables.Action[*TransferRow]("refuse").Label("Decline it").Icon("heroicon-x-mark").Color("danger").
				Visible(func(r *TransferRow) bool { return r.Status == partners.TransferDisputed }).
				Form(func(f *forms.Form) *forms.Form { return f.Schema(forms.Textarea("note").Label("Why").Required()) }).
				Handle(func(ctx context.Context, r *TransferRow, data map[string]any) error {
					_, err := m.ResolveDispute(ctx, r.ID, false, str(data["note"]), actor(ctx))
					return pErr(err)
				}).SuccessMessage("Declined"),
			tables.Action[*TransferRow]("now").Label("Move now").Icon("heroicon-bolt").
				Visible(func(r *TransferRow) bool { return r.Open() && !r.Immediate }).
				RequiresConfirmation().ModalDescription("The current period is split: the old partner is credited for what is left, the new one charged.").
				Handle(func(ctx context.Context, r *TransferRow, _ map[string]any) error {
					_, err := m.MakeImmediate(ctx, r.ID, actor(ctx))
					return pErr(err)
				}).SuccessMessage("Done"),
			tables.Action[*TransferRow]("cancel").Label("Cancel").Icon("heroicon-x-circle").
				Visible(func(r *TransferRow) bool { return r.Open() }).RequiresConfirmation().
				Handle(func(ctx context.Context, r *TransferRow, _ map[string]any) error {
					_, err := m.CancelTransfer(ctx, r.ID, "", actor(ctx))
					return pErr(err)
				}).SuccessMessage("Canceled"),
		)
	})
	res.Infolist(transferInfolist)
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, filters map[string]string) ([]*TransferRow, int, error) {
		list, n, err := m.Transfers(ctx.GoContext(), partners.TransferQuery{Status: partners.TransferStatus(filters["status"]), Page: page, PerPage: perPage})
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*TransferRow, len(list))
		for i, t := range list {
			rows[i] = transferRow(ctx.GoContext(), m, t, "")
		}
		return rows, n, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*TransferRow, error) {
		t, err := m.Transfer(ctx.GoContext(), id)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		return transferRow(ctx.GoContext(), m, t, ""), nil
	})
	return res
}

func accessResource(m *partners.Manager) *filament.BaseResource[*AccessRow] {
	res := readOnly(filament.NewResource[*AccessRow]("partner-access").
		ModelName("Access").PluralModelName("Delegated access").
		NavigationGroup(PartnersGroup).NavigationIcon("heroicon-key").NavigationSort(12).
		RecordID(func(r *AccessRow) string { return r.ID }))
	res.Table(func(t *tables.Table[*AccessRow]) *tables.Table[*AccessRow] {
		return t.Columns(
			tables.TextColumn[*AccessRow]("partner").Label("Partner").Weight("bold"),
			tables.TextColumn[*AccessRow]("customer").Label("Customer"),
			tables.TextColumn[*AccessRow]("role_name").Label("Role"),
			tables.BadgeColumn[*AccessRow]("state").Label("State").Colors(accessColors),
			tables.TextColumn[*AccessRow]("until").Label("Until"),
		).Actions(tables.Action[*AccessRow]("revoke").Label("Revoke").Icon("heroicon-no-symbol").Color("danger").
			Visible(func(r *AccessRow) bool {
				return r.Status == partners.AccessActive || r.Status == partners.AccessRequested
			}).
			Form(func(f *forms.Form) *forms.Form { return f.Schema(forms.Textarea("reason").Label("Why").Required()) }).
			Handle(func(ctx context.Context, r *AccessRow, data map[string]any) error {
				_, err := m.RevokeAccess(ctx, r.ID, "", "", actor(ctx), str(data["reason"]))
				return pErr(err)
			}).SuccessMessage("Revoked"))
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*AccessRow, int, error) {
		list, n, err := m.AccessGrants(ctx.GoContext(), partners.AccessQuery{Page: page, PerPage: perPage})
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*AccessRow, len(list))
		for i, g := range list {
			rows[i] = accessRow(ctx.GoContext(), m, g)
		}
		return rows, n, nil
	})
	return res
}

// moveAllAction moves every customer of a partner (staff).
func moveAllAction(m *partners.Manager) *tables.TableAction[*PartnerRow] {
	return tables.Action[*PartnerRow]("move_all").Label("Move all customers").Icon("heroicon-users").Color("danger").
		Visible(func(p *PartnerRow) bool { return p.Kind == partners.Reseller }).
		Form(func(f *forms.Form) *forms.Form {
			return f.Schema(
				forms.Select("to").Label("To").OptionsUsing(func(ctx context.Context) []forms.Option {
					list, _, _ := m.Partners(ctx, partners.PartnerQuery{Kind: partners.Reseller, Status: partners.Active})
					out := []forms.Option{{Value: "direct", Label: "Direct billing"}}
					for _, p := range list {
						out = append(out, forms.Option{Value: p.ID, Label: p.Name})
					}
					sort.SliceStable(out[1:], func(i, j int) bool { return out[i+1].Label < out[j+1].Label })
					return out
				}).Required(),
				forms.Toggle("immediate").Label("Now (split the current periods) instead of at each renewal"),
			)
		}).
		Handle(func(ctx context.Context, p *PartnerRow, data map[string]any) error {
			to := str(data["to"])
			if to == "direct" {
				to = ""
			}
			if to == p.ID {
				return pFieldErr("to", errors.New("choose another partner"))
			}
			_, err := m.TransferAll(ctx, p.ID, to, truthy(data["immediate"]), actor(ctx))
			return pErr(err)
		}).SuccessMessage("Customers moved or scheduled to move")
}
