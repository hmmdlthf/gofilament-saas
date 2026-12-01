package panels

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/infolists"
	"github.com/golaravel/gofilament/pkg/tables"
	"github.com/golaravel/golaravel/pkg/invoice"
	"github.com/golaravel/golaravel/pkg/payment"
)

var payByLabels = map[string]string{string(partners.PayByInvoice): "By invoice (bank transfer or pay link)",
	string(partners.PayByCard):    "Saved card, charged when a statement is issued",
	string(partners.PayByPrepaid): "Prepaid balance"}

// PaymentRow is how a partner pays the platform.
type PaymentRow struct {
	ID         string `json:"id"`
	PayBy      string `json:"pay_by"`
	PayByText  string `json:"pay_by_text"`
	Card       string `json:"card"`
	Prepaid    string `json:"prepaid"`
	Owed       string `json:"owed"`
	CardLink   string `json:"card_link"`
	TopUpLink  string `json:"topup_link"`
	TopUpText  string `json:"topup_text"`
	LastCharge string `json:"last_charge"`
}

func paymentRow(ctx context.Context, m *partners.Manager, p *partners.Partner) *PaymentRow {
	r := &PaymentRow{ID: p.ID, PayBy: string(p.Paying()), PayByText: payByLabels[string(p.Paying())], Card: "No card saved",
		CardLink: m.CardLink(p.ID)}
	if p.PaymentMethodID != "" && m.Billing() != nil {
		r.Card = "Card saved"
		if pm, err := m.Billing().Payments().PaymentMethod(payment.ForPlatform(ctx), p.PaymentMethodID); err == nil {
			if pm.Brand != "" || pm.Last4 != "" {
				r.Card = strings.TrimSpace(pm.Brand + " •••• " + pm.Last4)
			}
			if pm.Status != payment.MethodActive {
				r.Card += " (" + string(pm.Status) + ")"
			}
		}
	}
	if bal, err := m.PrepaidBalances(ctx, p.ID); err == nil {
		r.Prepaid = moneyList(bal)
	}
	if exp, err := m.Exposure(ctx, p.ID); err == nil {
		r.Owed = moneyList(exp)
	}
	if open, err := m.OpenTopUps(ctx, p.ID); err == nil && len(open) > 0 {
		r.TopUpLink = m.Billing().PayLink(open[0].ID)
		r.TopUpText = payment.FormatMoney(open[0].AmountDue, open[0].Currency) + " (" + open[0].Number + ")"
	}
	sts, _, _ := m.Statements(ctx, partners.StatementQuery{BuyerID: p.ID, Status: partners.StatementOpen})
	for _, st := range sts {
		if st.ChargeFailure != "" {
			r.LastCharge = st.InvoiceNumber + ": " + st.ChargeFailure
			break
		}
	}
	return r
}

// myPayment is how a paying partner (a partner-billed reseller or a
// distributor) pays the platform: by invoice, saved card or prepaid
// balance, with its card and top-ups.
func myPayment(m *partners.Manager, o AgentOptions, group string) *filament.BaseResource[*PaymentRow] {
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
	res := filament.NewResource[*PaymentRow]("partner-payment").
		ModelName("Payment").PluralModelName("Payment").
		NavigationGroup(group).NavigationIcon("heroicon-credit-card").NavigationSort(9).
		RecordID(func(r *PaymentRow) string { return r.ID }).
		CanViewAny(func(ctx *filament.Context) bool {
			p, err := o.PartnerOf(ctx)
			return err == nil && (p.Kind == partners.Distributor || p.Mode() == partners.PartnerBills)
		}).
		CanCreate(func(*filament.Context) bool { return false }).
		CanEdit(func(*filament.Context, *PaymentRow) bool { return false }).
		CanDelete(func(*filament.Context, *PaymentRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*PaymentRow]) *tables.Table[*PaymentRow] {
		return t.Columns(
			tables.TextColumn[*PaymentRow]("pay_by_text").Label("You pay").Weight("bold"),
			tables.TextColumn[*PaymentRow]("card").Label("Card"),
			tables.TextColumn[*PaymentRow]("prepaid").Label("Prepaid balance"),
			tables.TextColumn[*PaymentRow]("owed").Label("Owed"),
			tables.TextColumn[*PaymentRow]("last_charge").Label("Last card problem"),
		).Actions(
			tables.ViewAction[*PaymentRow](),
			tables.Action[*PaymentRow]("card").Label("Save a card").Icon("heroicon-credit-card").
				Visible(func(r *PaymentRow) bool { return r.CardLink != "" }).URL(func(r *PaymentRow) string { return r.CardLink }),
			tables.Action[*PaymentRow]("payby").Label("Change how I pay").Icon("heroicon-arrows-right-left").
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(forms.Select("pay_by").Label("Pay statements").Required().Options(payByLabels))
				}).
				Handle(func(ctx context.Context, r *PaymentRow, data map[string]any) error {
					p, err := mine(ctx)
					if err != nil {
						return err
					}
					_, err = m.SetPayBy(ctx, p.ID, partners.PayBy(str(data["pay_by"])), actor(ctx))
					return pErr(err)
				}).SuccessMessage("Saved"),
			tables.Action[*PaymentRow]("topup").Label("Top up").Icon("heroicon-plus-circle").Color("success").
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(
						forms.TextInput("amount").Label("Amount").Required().HelperText("e.g. 500.00"),
						forms.TextInput("currency").Label("Currency").Required().Default("USD"),
					)
				}).
				Handle(func(ctx context.Context, r *PaymentRow, data map[string]any) error {
					p, err := mine(ctx)
					if err != nil {
						return err
					}
					cur := strings.ToUpper(str(data["currency"]))
					amount, err := payment.ParseDecimal(str(data["amount"]), cur)
					if err != nil || amount <= 0 {
						return pFieldErr("amount", errors.New("enter an amount, e.g. 500.00"))
					}
					_, _, err = m.TopUp(ctx, p.ID, amount, cur)
					return pErr(err)
				}).SuccessMessage("Top-up invoice created: pay it with Pay top-up"),
			tables.Action[*PaymentRow]("paytopup").Label("Pay top-up").Icon("heroicon-banknotes").
				Visible(func(r *PaymentRow) bool { return r.TopUpLink != "" }).URL(func(r *PaymentRow) string { return r.TopUpLink }),
		)
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(infolists.Section("Payment").Columns(2).Schema(
			infolists.TextEntry("pay_by_text").Label("You pay"), infolists.TextEntry("card").Label("Card"),
			infolists.TextEntry("prepaid").Label("Prepaid balance"), infolists.TextEntry("owed").Label("Owed (statements and this month)"),
			infolists.TextEntry("topup_text").Label("Top-up to pay"), infolists.TextEntry("last_charge").Label("Last card problem"),
		))
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, _, _ int, _ map[string]string) ([]*PaymentRow, int, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, 0, nil
		}
		return []*PaymentRow{paymentRow(ctx.GoContext(), m, p)}, 1, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*PaymentRow, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil || p.ID != id {
			return nil, fmt.Errorf("record not found")
		}
		return paymentRow(ctx.GoContext(), m, p), nil
	})
	return res
}

// taxFields edit a partner's own tax (on the invoices it issues).
func taxFields() []forms.Component {
	return []forms.Component{
		forms.TextInput("tax_name").Label("Tax name").HelperText("On the invoices you issue, e.g. VAT. Blank: no tax."),
		forms.TextInput("tax_rate").Label("Tax rate (%)"),
		forms.Toggle("tax_inclusive").Label("Your prices include the tax"),
	}
}

// readTax reads taxFields; ok is false when none were sent.
func readTax(data map[string]any) (*invoice.Tax, bool, error) {
	name, sent := data["tax_name"]
	if !sent {
		return nil, false, nil
	}
	if str(name) == "" {
		return nil, true, nil
	}
	rate, err := bp(data["tax_rate"])
	if err != nil {
		return nil, true, pFieldErr("tax_rate", err)
	}
	return &invoice.Tax{Name: str(name), Rate: rate, Inclusive: truthy(data["tax_inclusive"])}, true, nil
}

func taxData(t *invoice.Tax) (string, string, bool) {
	if t == nil {
		return "", "", false
	}
	return t.Name, strings.TrimSuffix(pctText(t.Rate), "%"), t.Inclusive
}
