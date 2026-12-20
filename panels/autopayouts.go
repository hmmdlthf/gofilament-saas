package panels

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/infolists"
	"github.com/golaravel/gofilament/pkg/tables"
	"github.com/golaravel/golaravel/pkg/payment"
)

// PayoutAccountRow is a partner's payout account.
type PayoutAccountRow struct {
	ID           string `json:"id"`
	Gateway      string `json:"gateway"`
	State        string `json:"state"`
	Requirements string `json:"requirements"`
	Details      string `json:"details"`
	OnboardLink  string `json:"onboard_link,omitempty"`
	Ready        bool   `json:"ready"`
}

var accountStates = map[payment.AccountStatus]string{payment.AccountOnboarding: "Finish setting up", payment.AccountVerifying: "Being verified",
	payment.AccountActive: "Ready", payment.AccountRestricted: "Restricted", payment.AccountDisabled: "Disabled"}

func payoutAccountRow(fc *filament.Context, m *partners.Manager, p *partners.Partner) *PayoutAccountRow {
	r := &PayoutAccountRow{ID: p.ID, State: "Not set up"}
	a, err := m.PayoutAccountOf(fc.GoContext(), p.ID)
	if err != nil {
		return r
	}
	r.State, r.Ready = payment.Pick(accountStates[a.Status], string(a.Status)), a.Status == payment.AccountActive
	r.Gateway = a.GatewayID
	if gs, err := m.PayoutGateways(fc.GoContext()); err == nil {
		for _, g := range gs {
			if g.ID == a.GatewayID {
				r.Gateway = payment.Pick(g.Name, g.ID)
			}
		}
	}
	r.Requirements = strings.Join(a.RequirementsDue, ", ")
	keys := make([]string, 0, len(a.Details))
	for k := range a.Details {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		if v := a.Details[k]; v != "" {
			parts = append(parts, k+": "+v) // secret ones come back masked
		}
	}
	r.Details = strings.Join(parts, "\n")
	if a.Status == payment.AccountOnboarding || a.Status == payment.AccountRestricted {
		// back from the gateway to this screen, in this panel
		if link, err := m.PayoutOnboardingLink(fc.GoContext(), p.ID, pageAddress(fc, "partner-payout-account")); err == nil {
			r.OnboardLink = link
		}
	}
	return r
}

// payoutFieldsForm is a field per payout detail any payout gateway asks
// for (each named d_<field>), with which gateway needs it.
func payoutFieldsForm(ctx context.Context, m *partners.Manager) []forms.Component {
	gs, _ := m.PayoutGateways(ctx)
	seen := map[string][]string{}
	var order []payment.Field
	for _, g := range gs {
		fields, _ := m.PayoutFields(ctx, g.ID)
		for _, f := range fields {
			if _, ok := seen[f.Name]; !ok {
				order = append(order, f)
			}
			seen[f.Name] = append(seen[f.Name], payment.Pick(g.Name, g.ID))
		}
	}
	var out []forms.Component
	for _, f := range order {
		helpText := "For " + strings.Join(seen[f.Name], ", ")
		if f.Help != "" {
			helpText += ". " + f.Help
		}
		if f.Type == payment.FieldTextarea {
			out = append(out, help(forms.Textarea("d_"+f.Name).Label(f.Label), helpText))
		} else {
			out = append(out, forms.TextInput("d_"+f.Name).Label(f.Label).HelperText(helpText))
		}
	}
	return out
}

// myPayoutAccount is where a partner that gets paid (an agent, a
// platform-billed reseller) sets up its payout account.
func myPayoutAccount(m *partners.Manager, o AgentOptions, group string) *filament.BaseResource[*PayoutAccountRow] {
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
	res := filament.NewResource[*PayoutAccountRow]("partner-payout-account").
		ModelName("Payout account").PluralModelName("Payout account").
		NavigationGroup(group).NavigationIcon("heroicon-building-library").NavigationSort(8).
		RecordID(func(r *PayoutAccountRow) string { return r.ID }).
		CanViewAny(func(ctx *filament.Context) bool { return !partnerBills(ctx, o) }).
		CanCreate(func(*filament.Context) bool { return false }).
		CanEdit(func(*filament.Context, *PayoutAccountRow) bool { return false }).
		CanDelete(func(*filament.Context, *PayoutAccountRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*PayoutAccountRow]) *tables.Table[*PayoutAccountRow] {
		return t.Columns(
			tables.TextColumn[*PayoutAccountRow]("gateway").Label("Paid through").Weight("bold"),
			tables.BadgeColumn[*PayoutAccountRow]("state").Label("State").
				Colors(map[string]string{"Ready": "success", "Not set up": "gray", "Finish setting up": "warning", "Being verified": "info",
					"Restricted": "danger", "Disabled": "danger"}),
			tables.TextColumn[*PayoutAccountRow]("requirements").Label("Still needed"),
		).Actions(
			tables.ViewAction[*PayoutAccountRow](),
			tables.Action[*PayoutAccountRow]("setup").Label("Set up payouts").Icon("heroicon-banknotes").Color("success").
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(
						forms.Section("How you are paid").Columns(2).Schema(
							forms.Select("gateway_id").Label("Paid through").Required().OptionsUsing(func(ctx context.Context) []forms.Option {
								gs, _ := m.PayoutGateways(ctx)
								var out []forms.Option
								for _, g := range gs {
									out = append(out, forms.Option{Value: g.ID, Label: payment.Pick(g.Name, g.ID)})
								}
								return out
							}),
							forms.TextInput("currency").Label("Currency").Default("USD"),
						),
						forms.Section("Details").Description("Only what your choice asks for. Stripe asks on its own pages.").
							Columns(2).Schema(payoutFieldsForm(context.Background(), m)...),
					)
				}).
				Handle(func(ctx context.Context, r *PayoutAccountRow, data map[string]any) error {
					p, err := mine(ctx)
					if err != nil {
						return err
					}
					gw := str(data["gateway_id"])
					fields, err := m.PayoutFields(ctx, gw)
					if err != nil {
						return pFieldErr("gateway_id", err)
					}
					details := map[string]string{}
					for _, f := range fields {
						v := str(data["d_"+f.Name])
						if f.Required && v == "" {
							return pFieldErr("d_"+f.Name, errors.New(f.Label+" is required"))
						}
						if v != "" {
							details[f.Name] = v
						}
					}
					_, err = m.SetUpPayoutAccount(ctx, p.ID, gw, str(data["currency"]), details, actor(ctx))
					return pErr(err)
				}).SuccessMessage("Payout account saved"),
			tables.Action[*PayoutAccountRow]("onboard").Label("Finish at the gateway").Icon("heroicon-arrow-top-right-on-square").
				Visible(func(r *PayoutAccountRow) bool { return r.OnboardLink != "" }).URL(func(r *PayoutAccountRow) string { return r.OnboardLink }).
				// The gateway's return route syncs the account; show it on return.
				RefreshOnReturn(),
			tables.Action[*PayoutAccountRow]("sync").Label("Check status").Icon("heroicon-arrow-path").
				Visible(func(r *PayoutAccountRow) bool { return r.Gateway != "" && !r.Ready }).
				Handle(func(ctx context.Context, r *PayoutAccountRow, _ map[string]any) error {
					p, err := mine(ctx)
					if err != nil {
						return err
					}
					_, err = m.SyncPayoutAccount(ctx, p.ID)
					return pErr(err)
				}).SuccessMessage("Updated"),
		)
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(infolists.Section("Payout account").Columns(2).Schema(
			infolists.TextEntry("gateway").Label("Paid through"), infolists.TextEntry("state").Label("State"),
			infolists.TextEntry("requirements").Label("Still needed"), infolists.TextEntry("details").Label("Details"),
		))
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, _, _ int, _ map[string]string) ([]*PayoutAccountRow, int, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, 0, nil
		}
		return []*PayoutAccountRow{payoutAccountRow(ctx, m, p)}, 1, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*PayoutAccountRow, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil || p.ID != id {
			return nil, fmt.Errorf("record not found")
		}
		return payoutAccountRow(ctx, m, p), nil
	})
	return res
}

// ---- staff: partner payout batches -------------------------------------------------------

// PayoutBatchRow is a payout batch with its partner payouts.
type PayoutBatchRow struct {
	*payment.PayoutBatch
	Gateway   string `json:"gateway"`
	Count     int    `json:"count"`
	TotalText string `json:"total_text"`
	State     string `json:"state"`
	Lines     string `json:"lines"`
}

func payoutBatchRow(ctx context.Context, m *partners.Manager, b *payment.PayoutBatch) *PayoutBatchRow {
	r := &PayoutBatchRow{PayoutBatch: b, Gateway: b.GatewayID, State: map[payment.BatchStatus]string{payment.BatchDraft: "Draft: review and send",
		payment.BatchSubmitted: "Sent", payment.BatchCanceled: "Canceled"}[b.Status]}
	if gs, err := m.PayoutGateways(ctx); err == nil {
		for _, g := range gs {
			if g.ID == b.GatewayID {
				r.Gateway = payment.Pick(g.Name, g.ID)
			}
		}
	}
	list, _ := m.BatchPayouts(ctx, b.ID)
	totals := map[string]int64{}
	var lines []string
	for _, p := range list {
		totals[p.Currency] += p.Amount
		name := p.PartnerID
		if pt, err := m.Partner(ctx, p.PartnerID); err == nil {
			name = pt.Name
		}
		line := name + ": " + payment.FormatMoney(p.Amount, p.Currency) + " — " + payoutStatusText(p)
		lines = append(lines, line)
	}
	r.Count, r.TotalText, r.Lines = len(list), moneyList(totals), strings.Join(lines, "\n")
	return r
}

func payoutStatusText(p *partners.Payout) string {
	switch p.Status {
	case "":
		return "Paid"
	case "pending":
		return "Waiting to be sent"
	case "processing":
		return "On its way"
	case "paid":
		return "Paid"
	case "failed":
		if reason := strings.TrimSpace(p.Failure); reason != "" {
			return "Failed: " + reason
		}
		return "Failed"
	case "canceled":
		return "Canceled"
	case "returned":
		return "Returned"
	}
	return p.Status
}

func payoutBatchesResource(m *partners.Manager) *filament.BaseResource[*PayoutBatchRow] {
	res := filament.NewResource[*PayoutBatchRow]("partner-payout-batches").
		ModelName("Payout batch").PluralModelName("Partner payout batches").
		NavigationGroup(PartnersGroup).NavigationIcon("heroicon-paper-airplane").NavigationSort(9).
		RecordID(func(r *PayoutBatchRow) string { return r.ID }).
		CanEdit(func(*filament.Context, *PayoutBatchRow) bool { return false }).
		CanDelete(func(*filament.Context, *PayoutBatchRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*PayoutBatchRow]) *tables.Table[*PayoutBatchRow] {
		return t.Columns(
			tables.TextColumn[*PayoutBatchRow]("gateway").Label("Through").Weight("bold"),
			tables.TextColumn[*PayoutBatchRow]("note").Label("Note"),
			tables.TextColumn[*PayoutBatchRow]("count").Label("Partners"),
			tables.TextColumn[*PayoutBatchRow]("total_text").Label("Total"),
			tables.BadgeColumn[*PayoutBatchRow]("state").Label("State").
				Colors(map[string]string{"Draft: review and send": "warning", "Sent": "success", "Canceled": "gray"}),
		).Actions(
			tables.ViewAction[*PayoutBatchRow](),
			tables.Action[*PayoutBatchRow]("send").Label("Approve and send").Icon("heroicon-paper-airplane").Color("success").
				Visible(func(r *PayoutBatchRow) bool { return r.Status == payment.BatchDraft }).
				RequiresConfirmation().ModalDescription("The payouts go out through the gateway. Manual transfers wait for you to mark them paid in Payouts.").
				Handle(func(ctx context.Context, r *PayoutBatchRow, _ map[string]any) error {
					_, err := m.SendPayoutBatch(ctx, r.ID, actor(ctx))
					return pErr(err)
				}).SuccessMessage("Sent"),
			tables.Action[*PayoutBatchRow]("cancel").Label("Cancel").Icon("heroicon-x-mark").Color("danger").
				Visible(func(r *PayoutBatchRow) bool { return r.Status == payment.BatchDraft }).
				RequiresConfirmation().ModalDescription("The amounts go back to the partners' balances.").
				Handle(func(ctx context.Context, r *PayoutBatchRow, _ map[string]any) error {
					_, err := m.CancelPayoutBatch(ctx, r.ID, actor(ctx))
					return pErr(err)
				}).SuccessMessage("Canceled"),
		)
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(forms.Section("Pay partners").
			Description("Makes a draft batch per payout gateway of every partner owed at least its program's threshold with a ready payout account. Their balances are held until you send or cancel it.").
			Schema(forms.TextInput("note").Label("Note").Default("Partner payouts")))
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(
			infolists.Section("Batch").Columns(3).Schema(
				infolists.TextEntry("gateway").Label("Through"), infolists.TextEntry("state").Label("State"),
				infolists.TextEntry("total_text").Label("Total"), infolists.TextEntry("created_by").Label("Created by"),
				infolists.TextEntry("approved_by").Label("Approved by"), infolists.TextEntry("note").Label("Note"),
			),
			infolists.Section("Payouts").Schema(infolists.TextEntry("lines").Label("")),
		)
	})
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error {
		res, skipped, err := m.CreatePayoutBatches(ctx.GoContext(), str(data["note"]), actor(ctx.GoContext()))
		if err != nil {
			return pFieldErr("note", err)
		}
		if len(res) == 0 {
			msg := "Nobody is due a payout with a ready account."
			if len(skipped) > 0 {
				msg = fmt.Sprintf("Nobody could be paid: %s (%s)", skipped[0].Partner.Name, skipped[0].Reason)
			}
			return pFieldErr("note", errors.New(msg))
		}
		return nil
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*PayoutBatchRow, int, error) {
		list, n, err := m.PayoutBatches(ctx.GoContext(), page, perPage)
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*PayoutBatchRow, 0, len(list))
		for _, b := range list {
			rows = append(rows, payoutBatchRow(ctx.GoContext(), m, b))
		}
		return rows, n, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*PayoutBatchRow, error) {
		b, err := m.Billing().Payments().PayoutBatch(payment.ForPlatform(ctx.GoContext()), id)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		return payoutBatchRow(ctx.GoContext(), m, b), nil
	})
	return res
}
