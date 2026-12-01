package partners

import (
	"context"
	"crypto/hmac"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	gcontext "github.com/golaravel/golaravel/pkg/context"
	"github.com/golaravel/golaravel/pkg/invoice"
	"github.com/golaravel/golaravel/pkg/ledger"
	"github.com/golaravel/golaravel/pkg/payment"
)

// How partners pay the platform's statements (Partner.PayBy):
//
//   - invoice (default): any means; the statement's pay link, or staff
//     record a bank transfer;
//   - card: a card the partner saved (CardLink) is charged when a statement
//     is issued, and again once a day (up to 4 tries) while it fails;
//   - prepaid: the partner tops up a balance (TopUp, or staff record a
//     transfer with RecordTopUp); statements are paid from it when issued
//     and whenever it is topped up, and orders are refused when the balance
//     doesn't cover what the partner already owes plus the order.
//
// Statements from a distributor to its resellers are settled between them
// (the distributor records payments).

// Ledger accounts of prepaid balances (platform scope).
const (
	// AccountPrepaidReceipts is money partners prepaid.
	AccountPrepaidReceipts = "partners:prepaid_receipts"
	// AccountStatementIncome is statements paid from prepaid balances.
	AccountStatementIncome = "partners:statement_income"
)

// PrepaidAccount is a partner's prepaid balance account code.
func PrepaidAccount(partnerID string) string { return "partner:" + partnerID + ":prepaid" }

const maxChargeTries = 4

// SetPayBy sets how a partner pays its statements. Paying by card needs a
// saved card.
func (m *Manager) SetPayBy(ctx context.Context, partnerID string, by PayBy, who string) (*Partner, error) {
	if by != PayByInvoice && by != PayByCard && by != PayByPrepaid {
		return nil, fmt.Errorf("%w: pay by %q", ErrInvalid, by)
	}
	p, err := change[Partner](ctx, m, kindPartner, partnerID, func(p *Partner) error {
		if by == PayByCard && p.PaymentMethodID == "" {
			return fmt.Errorf("%w: save a card first", ErrInvalid)
		}
		if p.PayBy != by {
			p.PayBy = by
			p.log(m.now(), who, "Pays statements by "+string(by))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return p, m.settleOpen(ctx, p.ID)
}

// ---- cards -------------------------------------------------------------------------------

// CardLink is a signed link (valid 7 days) where a partner saves a card for
// its statements. "" without Options.LinkKey.
func (m *Manager) CardLink(partnerID string) string {
	if len(m.linkKey) == 0 {
		return ""
	}
	exp := strconv.FormatInt(m.now().Add(7*24*time.Hour).Unix(), 10)
	v := url.Values{"p": {partnerID}, "e": {exp}, "s": {m.sign("card", partnerID, exp)}}
	return m.baseURL + m.prefix + "/card?" + v.Encode()
}

// SaveCard starts saving a partner's card at the gateway and returns the
// page to send the partner to.
func (m *Manager) SaveCard(ctx context.Context, partnerID, returnURL string) (string, error) {
	p, err := m.Partner(ctx, partnerID)
	if err != nil {
		return "", err
	}
	if m.payments == nil {
		return "", fmt.Errorf("%w: no payments manager", ErrDisabled)
	}
	gw := payPick(m.cardGateway, m.billing.GatewayID())
	back := payPick(returnURL, m.baseURL, "/")
	pm, err := m.payments.SavePaymentMethod(payment.ForPlatform(ctx), gw, payment.PreapprovalRequest{CustomerRef: p.ID,
		Customer: payment.Customer{FirstName: p.Name, Email: p.Email}, Description: "Card for your partner statements",
		SuccessURL: back, CancelURL: back, Metadata: map[string]string{"partner_card": p.ID}})
	if err != nil {
		return "", err
	}
	return m.payments.URL(pm.ID + "/pay"), nil
}

func (m *Manager) handleCard(c *gcontext.Context) error {
	q := c.Request.URL.Query()
	pid, exp := q.Get("p"), q.Get("e")
	e, err := strconv.ParseInt(exp, 10, 64)
	if len(m.linkKey) == 0 || err != nil || m.now().Unix() > e || !hmac.Equal([]byte(q.Get("s")), []byte(m.sign("card", pid, exp))) {
		return c.String(http.StatusGone, "This link has expired. Open your billing page for a new one.")
	}
	to, err := m.SaveCard(c.Context(), pid, "")
	if err != nil {
		m.log.Error("partners: card link", "partner", pid, "error", err)
		return c.String(http.StatusBadGateway, "The card page could not be opened. Try again shortly.")
	}
	return c.Redirect(http.StatusSeeOther, to)
}

// onPartnerCard keeps a saved card, switches the partner to paying by card
// and charges its open statements.
func (m *Manager) onPartnerCard(ctx context.Context, pm *payment.PaymentMethod) error {
	p, err := change[Partner](ctx, m, kindPartner, pm.Metadata["partner_card"], func(p *Partner) error {
		p.PaymentMethodID, p.PayBy = pm.ID, PayByCard
		p.log(m.now(), "", "Card saved for statements")
		return nil
	})
	if err != nil {
		return err
	}
	// a new card gets fresh tries
	open, _, err := find[Statement](ctx, m.store, kindStatement, Filter{K1: p.ID, K2: string(StatementOpen), K3: "seller:"})
	if err != nil {
		return err
	}
	for _, st := range open {
		if _, err := change[Statement](ctx, m, kindStatement, st.ID, func(s *Statement) error {
			s.ChargeTries, s.ChargedAt = 0, time.Time{}
			return nil
		}); err != nil {
			return err
		}
	}
	m.dispatch(EventCardSaved, Event{Partner: p})
	return m.settleOpen(ctx, p.ID)
}

// chargeStatement charges a statement's amount due to the partner's card.
func (m *Manager) chargeStatement(ctx context.Context, p *Partner, st *Statement) error {
	now := m.now()
	if st.ChargeTries >= maxChargeTries || (!st.ChargedAt.IsZero() && now.Sub(st.ChargedAt) < 23*time.Hour) {
		return nil
	}
	inv, err := m.billing.Invoices().Invoice(invoice.ForPlatform(ctx), st.InvoiceID)
	if err != nil {
		return err
	}
	if inv.AmountDue <= 0 {
		return nil
	}
	// claim the try, so concurrent runs charge once
	claimed := false
	if _, err := change[Statement](ctx, m, kindStatement, st.ID, func(s *Statement) error {
		claimed = s.ChargedAt.Equal(st.ChargedAt) && s.Status == StatementOpen
		if claimed {
			s.ChargedAt, s.ChargeTries = now, s.ChargeTries+1
		}
		return nil
	}); err != nil || !claimed {
		return err
	}
	pay, err := m.payments.Charge(payment.ForPlatform(ctx), p.PaymentMethodID, payment.ChargeRequest{Reference: inv.Number,
		Amount: inv.AmountDue, Currency: inv.Currency, Description: "Statement " + inv.Number,
		Metadata: map[string]string{"partner_statement_charge": st.ID, "partner": p.ID}})
	switch {
	case err != nil:
		return m.chargeFailed(ctx, st.ID, err.Error(), "")
	case pay.Status.Successful():
		return m.recordCharge(ctx, pay)
	case pay.Status == payment.StatusPending || pay.Status == payment.StatusAuthorized:
		return nil // a webhook settles it
	}
	return m.chargeFailed(ctx, st.ID, payPick(pay.FailureReason, "The card was declined"), pay.ID)
}

func (m *Manager) recordCharge(ctx context.Context, pay *payment.Payment) error {
	st, err := m.StatementByID(ctx, pay.Metadata["partner_statement_charge"])
	if err != nil {
		return err
	}
	_, err = m.billing.Invoices().RecordPayment(invoice.ForPlatform(ctx), st.InvoiceID, invoice.PaymentRecord{Ref: pay.ID,
		Amount: pay.Amount, Method: "card", At: m.now()})
	if errors.Is(err, invoice.ErrStatus) {
		return nil // paid already
	}
	return err
}

func (m *Manager) chargeFailed(ctx context.Context, statementID, reason, paymentID string) error {
	seen := false
	st, err := change[Statement](ctx, m, kindStatement, statementID, func(s *Statement) error {
		seen = paymentID != "" && s.FailedPayment == paymentID
		s.ChargeFailure, s.FailedPayment = reason, paymentID
		return nil
	})
	if err != nil || seen {
		return err
	}
	p, _ := m.Partner(ctx, st.BuyerID)
	m.dispatch(EventStatementChargeFailed, Event{Partner: p, Statement: st, Reason: reason})
	return nil
}

// ---- prepaid balances ----------------------------------------------------------------------

// PrepaidBalance is a partner's prepaid balance in a currency.
func (m *Manager) PrepaidBalance(ctx context.Context, partnerID, currency string) (int64, error) {
	a, err := m.ledger.AccountByCode(lctx(ctx), PrepaidAccount(partnerID))
	if errors.Is(err, ledger.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	b, err := m.ledger.Balance(lctx(ctx), a.ID, currency)
	return b.Normal, err
}

// PrepaidBalances are a partner's prepaid balances per currency.
func (m *Manager) PrepaidBalances(ctx context.Context, partnerID string) (map[string]int64, error) {
	out := map[string]int64{}
	a, err := m.ledger.AccountByCode(lctx(ctx), PrepaidAccount(partnerID))
	if errors.Is(err, ledger.ErrNotFound) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	bals, err := m.ledger.Balances(lctx(ctx), a.ID)
	for _, b := range bals {
		out[b.Currency] = b.Normal
	}
	return out, err
}

// TopUp issues a prepayment invoice for a partner to pay (its pay link is
// returned); once paid, the amount is added to its prepaid balance.
func (m *Manager) TopUp(ctx context.Context, partnerID string, amount int64, currency string) (*invoice.Invoice, string, error) {
	p, err := m.Partner(ctx, partnerID)
	if err != nil {
		return nil, "", err
	}
	currency = strings.ToUpper(strings.TrimSpace(currency))
	if amount <= 0 || len(currency) != 3 {
		return nil, "", fmt.Errorf("%w: a top-up needs an amount and a currency", ErrInvalid)
	}
	ictx := invoice.ForPlatform(ctx)
	draft, err := m.billing.Invoices().CreateDraft(ictx, invoice.Invoice{IssuerID: m.billing.IssuerID(), Currency: currency,
		Customer: p.party(), Ref: "topup:" + p.ID, Notes: "Prepayment for future statements",
		Lines: []invoice.Line{{Description: "Prepaid balance", Amount: amount}},
		Meta:  map[string]string{"partner_topup": p.ID}})
	if err != nil {
		return nil, "", err
	}
	inv, err := m.billing.Invoices().Finalize(ictx, draft.ID)
	if err != nil {
		return nil, "", err
	}
	return inv, m.billing.PayLink(inv.ID), nil
}

// OpenTopUps lists a partner's unpaid top-up invoices.
func (m *Manager) OpenTopUps(ctx context.Context, partnerID string) ([]*invoice.Invoice, error) {
	list, _, err := m.billing.Invoices().Invoices(invoice.ForPlatform(ctx), invoice.Query{Ref: "topup:" + partnerID, Status: invoice.Open})
	return list, err
}

// RecordTopUp adds money a partner sent (a bank transfer) to its prepaid
// balance. ref makes it idempotent.
func (m *Manager) RecordTopUp(ctx context.Context, partnerID string, amount int64, currency, ref, by string) error {
	if strings.TrimSpace(ref) == "" {
		return fmt.Errorf("%w: give the transfer's reference", ErrInvalid)
	}
	return m.credit(ctx, partnerID, amount, strings.ToUpper(currency), "topup:manual:"+ref, "Top-up "+ref+" ("+payPick(by, "staff")+")")
}

func (m *Manager) credit(ctx context.Context, partnerID string, amount int64, currency, key, desc string) error {
	p, err := m.Partner(ctx, partnerID)
	if err != nil {
		return err
	}
	if amount <= 0 || len(currency) != 3 {
		return fmt.Errorf("%w: a top-up needs an amount and a currency", ErrInvalid)
	}
	pre, err := m.ledger.EnsureAccount(lctx(ctx), ledger.Account{Code: PrepaidAccount(p.ID), Name: "Prepaid: " + p.Name,
		Type: ledger.Liability, NoNegative: true})
	if err != nil {
		return err
	}
	cash, err := m.account(ctx, AccountPrepaidReceipts, "Partner prepayments received", ledger.Asset)
	if err != nil {
		return err
	}
	tx, err := m.ledger.Post(lctx(ctx), ledger.Transaction{Key: key, Description: desc, Meta: map[string]string{"partner": p.ID},
		Entries: []ledger.Entry{ledger.Debit(cash.ID, amount, currency), ledger.Credit(pre.ID, amount, currency)}})
	if err != nil {
		return err
	}
	if !tx.Duplicate {
		m.dispatch(EventTopUp, Event{Partner: p, Reason: payment.FormatMoney(amount, currency)})
	}
	return m.settleOpen(ctx, p.ID)
}

func (m *Manager) onTopUpPaid(ctx context.Context, inv *invoice.Invoice) error {
	return m.credit(ctx, inv.Meta["partner_topup"], inv.AmountPaid, inv.Currency, "topup:"+inv.ID, "Top-up invoice "+inv.Number)
}

// payFromPrepaid pays what it can of a statement from the prepaid balance.
func (m *Manager) payFromPrepaid(ctx context.Context, p *Partner, st *Statement) error {
	inv, err := m.billing.Invoices().Invoice(invoice.ForPlatform(ctx), st.InvoiceID)
	if err != nil || inv.AmountDue <= 0 {
		return err
	}
	bal, err := m.PrepaidBalance(ctx, p.ID, inv.Currency)
	if err != nil || bal <= 0 {
		return err
	}
	n := 0
	for _, r := range inv.Payments {
		if r.Method == "prepaid" {
			n++
		}
	}
	key := "prepaid:" + st.ID + ":" + strconv.Itoa(n)
	amount := min(bal, inv.AmountDue)
	pre, err := m.ledger.AccountByCode(lctx(ctx), PrepaidAccount(p.ID))
	if err != nil {
		return err
	}
	income, err := m.account(ctx, AccountStatementIncome, "Partner statements paid from prepaid balances", ledger.Revenue)
	if err != nil {
		return err
	}
	tx, err := m.ledger.Post(lctx(ctx), ledger.Transaction{Key: key, Description: "Statement " + inv.Number + " paid from prepaid balance",
		Ref: "statement:" + st.ID, Meta: map[string]string{"partner": p.ID},
		Entries: []ledger.Entry{ledger.Debit(pre.ID, amount, inv.Currency), ledger.Credit(income.ID, amount, inv.Currency)}})
	if errors.Is(err, ledger.ErrKeyConflict) {
		// posted before a crash, with the balance of then: record that
		if tx, err = m.ledger.TransactionByKey(lctx(ctx), key); err == nil && len(tx.Entries) > 0 {
			amount = max(tx.Entries[0].Amount, -tx.Entries[0].Amount)
		}
	}
	if err != nil {
		return err
	}
	_, err = m.billing.Invoices().RecordPayment(invoice.ForPlatform(ctx), st.InvoiceID, invoice.PaymentRecord{Ref: key, Amount: amount,
		Method: "prepaid", At: m.now()})
	if errors.Is(err, invoice.ErrStatus) {
		return nil
	}
	return err
}

// settle pays a platform statement by the partner's chosen means.
func (m *Manager) settle(ctx context.Context, statementID string) error {
	st, err := m.StatementByID(ctx, statementID)
	if err != nil || st.Status != StatementOpen || st.SellerID != "" {
		return err
	}
	p, err := m.Partner(ctx, st.BuyerID)
	if err != nil {
		return err
	}
	switch p.Paying() {
	case PayByCard:
		if p.PaymentMethodID != "" && m.payments != nil {
			return m.chargeStatement(ctx, p, st)
		}
	case PayByPrepaid:
		return m.payFromPrepaid(ctx, p, st)
	}
	return nil
}

// settleOpen settles a partner's open platform statements (every
// partner's with ""), oldest first.
func (m *Manager) settleOpen(ctx context.Context, partnerID string) error {
	open, _, err := find[Statement](ctx, m.store, kindStatement, Filter{K1: partnerID, K2: string(StatementOpen), K3: "seller:", Oldest: true})
	if err != nil {
		return err
	}
	for _, st := range open {
		if err := m.settle(ctx, st.ID); err != nil {
			m.log.Error("partners: settling a statement", "statement", st.ID, "error", err)
		}
	}
	return nil
}
