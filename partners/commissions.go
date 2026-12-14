package partners

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/golaravel/pkg/invoice"
	"github.com/golaravel/golaravel/pkg/ledger"
	"github.com/golaravel/golaravel/pkg/payment"
)

// Ledger accounts (platform scope). Each partner has a pending account
// (commissions in their hold period) and a payable one (approved, owed),
// both liabilities; commissions are an expense; payouts leave cash.
const (
	AccountCommissionExpense = "partners:commission_expense"
	// AccountCollections is what partner-price resellers' customers paid
	// that is the resellers' (it comes off the platform's revenue).
	AccountCollections = "partners:collections"
	AccountPayoutCash  = "partners:payout_cash"
)

// PendingAccount and PayableAccount are a partner's ledger account codes.
func PendingAccount(partnerID string) string { return "partner:" + partnerID + ":pending" }
func PayableAccount(partnerID string) string { return "partner:" + partnerID + ":payable" }

func lctx(ctx context.Context) context.Context { return ledger.ForPlatform(ctx) }

func (m *Manager) subscribeEvents() {
	bg := context.Background()
	m.listen(invoice.EventPaid, func(p any) error {
		if e, ok := p.(invoice.Event); ok && e.Invoice != nil && e.Invoice.Meta["saas_customer"] != "" {
			if _, err := m.onInvoicePaid(bg, e.Invoice); err != nil {
				m.log.Error("partners: commission", "invoice", e.Invoice.ID, "error", err)
			}
		}
		return nil
	})
	m.listen(invoice.EventCredited, func(p any) error {
		if e, ok := p.(invoice.Event); ok && e.Invoice != nil && e.CreditNote != nil && e.Invoice.Total > 0 {
			if _, err := m.reverseCredit(bg, e.Invoice, e.CreditNote); err != nil {
				m.log.Error("partners: clawback", "invoice", e.Invoice.ID, "error", err)
			}
		}
		return nil
	})
	refund := func(p any) error {
		if e, ok := p.(payment.StatusEvent); ok && e.Payment != nil && e.Payment.Metadata["saas_invoice"] != "" {
			if err := m.onRefund(bg, e.Payment); err != nil {
				m.log.Error("partners: refund clawback", "payment", e.Payment.ID, "error", err)
			}
		}
		return nil
	}
	m.listen(saas.EventPeriodStarted, func(p any) error {
		if e, ok := p.(saas.Event); ok && e.Subscription != nil && e.Subscription.BilledTo != "" {
			if err := m.onPeriod(bg, e.Subscription, e.PeriodStart, e.PeriodEnd); err != nil {
				m.log.Error("partners: period charge", "subscription", e.Subscription.ID, "error", err)
			}
		}
		return nil
	})
	m.listen(saas.EventPlanChanged, func(p any) error {
		if e, ok := p.(saas.Event); ok && e.Subscription != nil && e.Subscription.BilledTo != "" {
			if err := m.onChange(bg, e); err != nil {
				m.log.Error("partners: change charge", "subscription", e.Subscription.ID, "error", err)
			}
		}
		return nil
	})
	m.listen(invoice.EventPaid, func(p any) error {
		if e, ok := p.(invoice.Event); ok && e.Invoice != nil && e.Invoice.Meta["partner_statement"] != "" {
			if err := m.onStatementPaid(bg, e.Invoice); err != nil {
				m.log.Error("partners: statement paid", "invoice", e.Invoice.ID, "error", err)
			}
		}
		if e, ok := p.(invoice.Event); ok && e.Invoice != nil && e.Invoice.Meta["partner_topup"] != "" {
			if err := m.onTopUpPaid(bg, e.Invoice); err != nil {
				m.log.Error("partners: top-up paid", "invoice", e.Invoice.ID, "error", err)
			}
		}
		return nil
	})
	m.listen("payment."+string(payment.StatusPaid), func(p any) error {
		e, ok := p.(payment.StatusEvent)
		if !ok || e.Payment == nil {
			return nil
		}
		var err error
		switch {
		case e.Payment.Metadata["partner_invoice"] != "":
			err = m.onCustomerPayment(bg, e.Payment)
		case e.Payment.Metadata["partner_statement_charge"] != "":
			err = m.recordCharge(bg, e.Payment)
		}
		if err != nil {
			m.log.Error("partners: payment", "payment", e.Payment.ID, "error", err)
		}
		return nil
	})
	m.listen("payment."+string(payment.StatusFailed), func(p any) error {
		if e, ok := p.(payment.StatusEvent); ok && e.Payment != nil && e.Payment.Metadata["partner_statement_charge"] != "" {
			if err := m.chargeFailed(bg, e.Payment.Metadata["partner_statement_charge"],
				payment.Pick(e.Payment.FailureReason, "The card was declined"), e.Payment.ID); err != nil {
				m.log.Error("partners: statement charge failed", "payment", e.Payment.ID, "error", err)
			}
		}
		return nil
	})
	m.listen(payment.EventPayoutUpdated, func(p any) error {
		if e, ok := p.(payment.PayoutStatusEvent); ok && e.Payout != nil && e.Payout.Metadata["partner"] != "" {
			if err := m.onPayoutEvent(bg, e.Payout); err != nil {
				m.log.Error("partners: payout", "payout", e.Payout.ID, "error", err)
			}
		}
		return nil
	})
	m.listen(payment.EventPayoutAccountUpdated, func(p any) error {
		if e, ok := p.(payment.PayoutAccountEvent); ok && e.Account != nil {
			if err := m.onPayoutAccount(bg, e.Account); err != nil {
				m.log.Error("partners: payout account", "account", e.Account.ID, "error", err)
			}
		}
		return nil
	})
	m.listen("payment_method.active", func(p any) error {
		if e, ok := p.(payment.MethodEvent); ok && e.Method != nil && e.Method.Metadata["partner_card"] != "" {
			if err := m.onPartnerCard(bg, e.Method); err != nil {
				m.log.Error("partners: saving a card", "method", e.Method.ID, "error", err)
			}
		}
		return nil
	})
	m.listen("payment."+string(payment.StatusRefunded), refund)
	m.listen("payment."+string(payment.StatusPartiallyRefunded), refund)
}

// pickRule is the most specific rule for a plan and tier.
func pickRule(rules []Rule, planID, tierID string) *Rule {
	best, score := -1, -1
	for i, r := range rules {
		if (r.PlanID != "" && r.PlanID != planID) || (r.TierID != "" && r.TierID != tierID) {
			continue
		}
		s := 0
		if r.PlanID != "" {
			s += 2
		}
		if r.TierID != "" {
			s++
		}
		if s > score {
			best, score = i, s
		}
	}
	if best < 0 {
		return nil
	}
	return &rules[best]
}

// lineBases splits an invoice's amount before tax into its setup fees
// (lines tagged saas.FeeSetup) and the rest. Credits (negative lines) come
// off the rest first, then off the setup fees; neither goes below 0.
func lineBases(inv *invoice.Invoice) (setup, recurring int64) {
	for _, l := range inv.Lines {
		if l.Meta["fee"] == saas.FeeSetup {
			setup += l.Net
		} else {
			recurring += l.Net
		}
	}
	if recurring < 0 {
		setup, recurring = setup+recurring, 0
	}
	if setup < 0 {
		recurring, setup = max(recurring+setup, 0), 0
	}
	return setup, recurring
}

// paidBases are lineBases scaled to what was paid of the invoice.
func paidBases(inv *invoice.Invoice) (setup, recurring int64) {
	s, r := lineBases(inv)
	paid := min(inv.AmountPaid, inv.Total)
	return share(s, paid, inv.Total), share(r, paid, inv.Total)
}

// share is amount × part / whole, rounded half away from zero (credits,
// with a negative part, round like charges).
func share(amount, part, whole int64) int64 {
	if whole <= 0 {
		return 0
	}
	n := amount * part
	if n < 0 {
		return -((-n*2 + whole) / (whole * 2))
	}
	return (n*2 + whole) / (whole * 2)
}

// onInvoicePaid earns the commission of a paid customer invoice for the
// customer's partner of record when it was paid.
func (m *Manager) onInvoicePaid(ctx context.Context, inv *invoice.Invoice) (*Commission, error) {
	if inv.Kind != "" && inv.Kind != invoice.KindInvoice {
		return nil, nil
	}
	if inv.Total <= 0 || inv.AmountPaid <= 0 {
		return nil, nil
	}
	cust, err := m.billing.Customer(ctx, inv.Meta["saas_customer"])
	if err != nil {
		return nil, nil
	}
	paidAt := inv.PaidAt
	if paidAt.IsZero() {
		paidAt = m.now()
	}
	a, err := m.attributionAt(ctx, cust.TenantID, paidAt)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p, err := m.Partner(ctx, a.PartnerID)
	if err != nil {
		return nil, err
	}
	if p.Status == Terminated {
		return nil, nil
	}
	issued := inv.IssuedAt
	if issued.IsZero() {
		issued = paidAt
	}
	planID := ""
	if s, err := m.billing.Subscription(ctx, inv.Meta["saas_subscription"]); err == nil {
		planID = s.PlanID
	}
	if p.Kind == Reseller {
		on := m.marginOn
		if a.Mode == PartnerPrice {
			on = m.collectionOn
		}
		c, err := on(ctx, p, a, cust, inv, issued, planID)
		if err != nil {
			return nil, err
		}
		if c != nil {
			if c, err = m.earn(ctx, p, c); err != nil {
				return nil, err
			}
		}
		if a.Mode == PartnerPrice && p.ParentID != "" {
			if err := m.supplyOn(ctx, p, a, cust, inv, issued, planID); err != nil {
				return c, err
			}
		}
		return c, nil
	}
	if p.Kind != Agent {
		return nil, nil // distributors earn on their resellers in a later phase
	}
	prog, err := m.Program(ctx, a.ProgramID)
	if err != nil {
		if prog, err = m.programOf(ctx, p); err != nil {
			return nil, nil
		}
	}
	rates, ok := m.ratesFor(ctx, p, prog, planID, issued)
	if !ok {
		return nil, nil
	}
	setupBase, base := paidBases(inv)
	if rates.Duration != Lifetime {
		prior, _, err := find[Commission](ctx, m.store, kindCommission, Filter{K4: a.ID})
		if err != nil {
			return nil, err
		}
		var first time.Time
		for _, c := range prior {
			if c.InvoiceID == inv.ID {
				return c, nil
			}
			if c.Status != Voided && (first.IsZero() || c.InvoiceDate.Before(first)) {
				first = c.InvoiceDate
			}
		}
		// past the earning window only the setup fee (of an upgrade) earns
		if !first.IsZero() && (rates.Duration == FirstPayment || !issued.Before(first.AddDate(0, rates.Months, 0))) {
			base = 0
		}
	}
	c := &Commission{ID: newID("com"), PartnerID: p.ID, TenantID: cust.TenantID, AttributionID: a.ID, ProgramID: prog.ID,
		TierID: rates.TierID, InvoiceID: inv.ID, InvoiceNumber: inv.Number, PlanID: planID, Currency: inv.Currency, Base: base,
		SetupBase: setupBase, Status: Pending, Flag: a.Flag, InvoiceDate: issued, CreatedAt: m.now()}
	if rates.Flat {
		if rates.Currency != inv.Currency {
			return nil, nil
		}
		if base > 0 {
			c.Amount = rates.MonthlyAmount
		}
		if setupBase > 0 {
			c.SetupAmount = rates.SetupAmount
		}
	} else {
		c.Rate, c.SetupRate = rates.Monthly, rates.Setup
		c.Amount, c.SetupAmount = share(base, int64(rates.Monthly), 10000), share(setupBase, int64(rates.Setup), 10000)
	}
	c.Amount += c.SetupAmount
	if c.Amount <= 0 {
		return nil, nil
	}
	c.HoldUntil = c.CreatedAt.Add(prog.hold())
	c.Test = m.testInvoice(ctx, inv)
	return m.earn(ctx, p, c)
}

// earn stores a new commission or margin and posts it.
func (m *Manager) earn(ctx context.Context, p *Partner, c *Commission) (*Commission, error) {
	if err := m.create(ctx, c); err != nil {
		if errors.Is(err, ErrDuplicate) {
			return nil, nil // the invoice already earned (a replayed event)
		}
		return nil, err
	}
	if err := m.syncLedger(ctx, c); err != nil {
		return nil, err
	}
	m.dispatch(EventCommissionCreated, Event{Partner: p, Commission: c})
	return c, nil
}

// testInvoice reports whether every payment of the invoice was a test-mode
// one.
func (m *Manager) testInvoice(ctx context.Context, inv *invoice.Invoice) bool {
	if m.payments == nil || len(inv.Payments) == 0 {
		return false
	}
	for _, r := range inv.Payments {
		p, err := m.payments.Payment(payment.ForPlatform(ctx), r.Ref)
		if err != nil || p.Mode != payment.ModeTest {
			return false
		}
	}
	return true
}

func (m *Manager) account(ctx context.Context, code, name string, t ledger.AccountType) (*ledger.Account, error) {
	return m.ledger.EnsureAccount(lctx(ctx), ledger.Account{Code: code, Name: name, Type: t})
}

// syncLedger posts every ledger transaction a commission implies. The keys
// are derived from the commission, so posting again is a no-op: call it
// after any change, or from RepairLedger.
func (m *Manager) syncLedger(ctx context.Context, c *Commission) error {
	expense, err := m.account(ctx, AccountCommissionExpense, "Partner commissions and margins", ledger.Expense)
	if c.Kind == KindCollection || c.Kind == KindSupply {
		expense, err = m.account(ctx, AccountCollections, "Collected for partners", ledger.Expense)
	}
	if err != nil {
		return err
	}
	pending, err := m.account(ctx, PendingAccount(c.PartnerID), "Earnings on hold: "+c.PartnerID, ledger.Liability)
	if err != nil {
		return err
	}
	payable, err := m.account(ctx, PayableAccount(c.PartnerID), "Earnings owed: "+c.PartnerID, ledger.Liability)
	if err != nil {
		return err
	}
	ref := "invoice:" + c.InvoiceID
	meta := map[string]string{"partner": c.PartnerID, "commission": c.ID}
	if c.Test {
		meta["test"] = "1"
	}
	post := func(key, desc string, amount int64, debit, credit *ledger.Account) error {
		if amount <= 0 {
			return nil
		}
		_, err := m.ledger.Post(lctx(ctx), ledger.Transaction{Key: key, Description: desc, Ref: ref, Meta: meta,
			Entries: []ledger.Entry{ledger.Debit(debit.ID, amount, c.Currency), ledger.Credit(credit.ID, amount, c.Currency)}})
		return err
	}
	num := payPick(c.InvoiceNumber, c.InvoiceID)
	label := c.Label()
	if err := post("commission:"+c.ID, label+" on "+num, c.Amount, expense, pending); err != nil {
		return err
	}
	var before int64 // reversals made while pending
	for _, r := range c.Reversals {
		key := "commission:" + c.ID + ":rev:" + r.Ref
		if r.Clawback {
			err = post(key, "Clawback on "+num+": "+r.Reason, r.Amount, payable, expense)
		} else {
			before += r.Amount
			err = post(key, "Reversal on "+num+": "+r.Reason, r.Amount, pending, expense)
		}
		if err != nil {
			return err
		}
	}
	if c.Status == Approved {
		return post("commission:"+c.ID+":approve", label+" approved on "+num, c.Amount-before, pending, payable)
	}
	return nil
}

// RepairLedger reposts the ledger transactions of every commission (only
// missing ones are written), after a failure between saving a commission
// and posting it.
func (m *Manager) RepairLedger(ctx context.Context) (int, error) {
	all, _, err := find[Commission](ctx, m.store, kindCommission, Filter{})
	if err != nil {
		return 0, err
	}
	for _, c := range all {
		if err := m.syncLedger(ctx, c); err != nil {
			return 0, fmt.Errorf("commission %s: %w", c.ID, err)
		}
	}
	return len(all), nil
}

// Commission returns a commission.
func (m *Manager) Commission(ctx context.Context, id string) (*Commission, error) {
	return get[Commission](ctx, m.store, kindCommission, id)
}

// CommissionQuery filters Commissions.
type CommissionQuery struct {
	PartnerID string
	Status    CommissionStatus
	InvoiceID string
	Search    string
	Page      int
	PerPage   int
}

// Commissions lists commissions, newest first.
func (m *Manager) Commissions(ctx context.Context, q CommissionQuery) ([]*Commission, int, error) {
	return find[Commission](ctx, m.store, kindCommission, Filter{K1: q.PartnerID, K2: string(q.Status), K3: q.InvoiceID,
		Search: q.Search, Page: q.Page, PerPage: q.PerPage})
}

// ApproveCommission moves a pending commission to the payable balance
// (staff approving a flagged one, or before its hold ends).
func (m *Manager) ApproveCommission(ctx context.Context, id, by string) (*Commission, error) {
	c, err := change[Commission](ctx, m, kindCommission, id, func(c *Commission) error {
		if c.Status != Pending {
			return fmt.Errorf("%w: the commission is %s", ErrStatus, c.Status)
		}
		c.Status, c.ApprovedAt = Approved, m.now()
		if by != "" && c.Flag != "" {
			c.Flag += " (approved by " + by + ")"
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := m.syncLedger(ctx, c); err != nil {
		return nil, err
	}
	m.dispatch(EventCommissionApproved, Event{Commission: c})
	return c, nil
}

// VoidCommission cancels a pending commission (staff rejecting a flagged
// referral, say).
func (m *Manager) VoidCommission(ctx context.Context, id, reason string) (*Commission, error) {
	if strings.TrimSpace(reason) == "" {
		return nil, fmt.Errorf("%w: give a reason", ErrInvalid)
	}
	c, err := change[Commission](ctx, m, kindCommission, id, func(c *Commission) error {
		if c.Status != Pending {
			return fmt.Errorf("%w: only pending commissions are voided; use a clawback", ErrStatus)
		}
		if net := c.Net(); net > 0 {
			c.Reversals = append(c.Reversals, Reversal{Ref: "void", Amount: net, At: m.now(), Reason: reason})
		}
		c.Status, c.VoidReason = Voided, reason
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := m.syncLedger(ctx, c); err != nil {
		return nil, err
	}
	m.dispatch(EventCommissionReversed, Event{Commission: c, Reason: reason})
	return c, nil
}

// reverse takes amount back from a commission under ref (once per ref).
// During the hold it lowers what will be approved (voiding it at zero);
// after approval it is a clawback against the payable balance, which may go
// negative and is carried forward.
func (m *Manager) reverse(ctx context.Context, id, ref string, amount func(c *Commission) int64, reason string) (*Commission, error) {
	changed := false
	c, err := change[Commission](ctx, m, kindCommission, id, func(c *Commission) error {
		changed = false
		for _, r := range c.Reversals {
			if r.Ref == ref {
				return nil
			}
		}
		if c.Status == Voided {
			return nil
		}
		n := min(amount(c), c.Net())
		if n <= 0 {
			return nil
		}
		changed = true
		c.Reversals = append(c.Reversals, Reversal{Ref: ref, Amount: n, At: m.now(), Reason: reason, Clawback: c.Status == Approved})
		if c.Status == Pending && c.Net() == 0 {
			c.Status, c.VoidReason = Voided, reason
		}
		return nil
	})
	if err != nil || !changed {
		return c, err
	}
	if err := m.syncLedger(ctx, c); err != nil {
		return nil, err
	}
	m.dispatch(EventCommissionReversed, Event{Commission: c, Reason: reason})
	return c, nil
}

// backOn is what giving back part/whole of the invoice takes from c: its
// share of it, or for a collection all of it before tax (the reseller bears
// refunds and credits, so the platform keeps its wholesale amount while it
// can), up to what c is worth.
func (c *Commission) backOn(part, whole int64) int64 {
	if c.Kind == KindCollection {
		return share(c.Base+c.SetupBase, part, whole)
	}
	return share(c.Amount, part, whole)
}

// ReverseInvoice takes back part/whole of every commission on an invoice
// (a credit note for part of whole). ref makes it idempotent.
func (m *Manager) ReverseInvoice(ctx context.Context, invoiceID, ref string, part, whole int64, reason string) ([]*Commission, error) {
	list, _, err := find[Commission](ctx, m.store, kindCommission, Filter{K3: invoiceID})
	if err != nil {
		return nil, err
	}
	var out []*Commission
	for _, c := range list {
		r, err := m.reverse(ctx, c.ID, ref, func(c *Commission) int64 { return c.backOn(part, whole) }, reason)
		if err != nil {
			return out, err
		}
		out = append(out, r)
	}
	return out, nil
}

// reverseCredit takes back what a credit note credits of an invoice's
// commissions. On an invoice with no setup fee: in proportion to the whole
// invoice. Otherwise each part in proportion to what the note credits of
// it: its setup lines credit the setup fee, its other lines the rest of
// the invoice first and the setup fee with what is left over (as credits
// count in lineBases).
func (m *Manager) reverseCredit(ctx context.Context, inv, note *invoice.Invoice) ([]*Commission, error) {
	ref, reason := "credit:"+note.ID, "credit note "+note.Number
	invSetup, invRest := lineBases(inv)
	if invSetup <= 0 {
		return m.ReverseInvoice(ctx, inv.ID, ref, note.Total, inv.Total, reason)
	}
	noteSetup, noteRest := lineBases(note)
	if over := noteRest - invRest; over > 0 {
		noteSetup, noteRest = noteSetup+over, invRest
	}
	list, _, err := find[Commission](ctx, m.store, kindCommission, Filter{K3: inv.ID})
	if err != nil {
		return nil, err
	}
	var out []*Commission
	for _, c := range list {
		r, err := m.reverse(ctx, c.ID, ref, func(c *Commission) int64 {
			if c.Kind == KindCollection {
				return c.backOn(note.Total, inv.Total)
			}
			return share(c.SetupAmount, min(noteSetup, invSetup), invSetup) + share(c.Amount-c.SetupAmount, min(noteRest, invRest), invRest)
		}, reason)
		if err != nil {
			return out, err
		}
		out = append(out, r)
	}
	return out, nil
}

// Clawback takes an amount back from one commission (a chargeback, say).
func (m *Manager) Clawback(ctx context.Context, id string, amount int64, reason, by string) (*Commission, error) {
	if amount <= 0 || strings.TrimSpace(reason) == "" {
		return nil, fmt.Errorf("%w: an amount and a reason are required", ErrInvalid)
	}
	if by != "" {
		reason += " (" + by + ")"
	}
	return m.reverse(ctx, id, "manual:"+strconv.FormatInt(m.now().UnixNano(), 36), func(*Commission) int64 { return amount }, reason)
}

// onRefund claws back the refunded share of a paid invoice's commissions.
func (m *Manager) onRefund(ctx context.Context, p *payment.Payment) error {
	inv, err := m.billing.Invoices().Invoice(saas.InvoiceContext(ctx), p.Metadata["saas_invoice"])
	if err != nil || inv.Total <= 0 {
		return nil
	}
	list, _, err := find[Commission](ctx, m.store, kindCommission, Filter{K3: inv.ID})
	if err != nil {
		return err
	}
	prefix := "refund:" + p.ID + ":"
	for _, c := range list {
		ref := prefix + strconv.FormatInt(p.Refunded, 10)
		_, err := m.reverse(ctx, c.ID, ref, func(c *Commission) int64 {
			var done int64
			for _, r := range c.Reversals {
				if strings.HasPrefix(r.Ref, prefix) {
					done += r.Amount
				}
			}
			return c.backOn(p.Refunded, inv.Total) - done
		}, "refund of "+payment.FormatMoney(p.Refunded, p.Currency))
		if err != nil {
			return err
		}
	}
	return nil
}

// approveDue approves pending commissions whose hold ended (flagged ones
// wait for staff).
func (m *Manager) approveDue(ctx context.Context) (int, error) {
	list, _, err := find[Commission](ctx, m.store, kindCommission, Filter{K2: string(Pending), DueBy: m.now(), Oldest: true})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, c := range list {
		if c.Flag != "" {
			continue
		}
		if _, err := m.ApproveCommission(ctx, c.ID, ""); err != nil {
			if errors.Is(err, ErrStatus) {
				continue
			}
			return n, err
		}
		n++
	}
	return n, nil
}

// DueResult is what RunDue did.
type DueResult struct {
	Approved      int
	TiersReviewed int
	Statements    int
	Suspended     int
	Transfers     int
	AccessExpired int
	Reminders     int
}

// RunDue approves commissions whose hold ended, issues last month's partner
// statements, suspends partners with overdue statements, and runs the tier
// review when it is due. Call it from a scheduler every few minutes.
func (m *Manager) RunDue(ctx context.Context) (DueResult, error) {
	var r DueResult
	var err error
	if err = m.promoteRates(ctx); err != nil {
		return r, err
	}
	if m.ledger != nil {
		if r.Approved, err = m.approveDue(ctx); err != nil {
			return r, err
		}
	}
	if m.billing != nil && (m.cfg.Resellers || m.cfg.Distributors) {
		if r.Statements, err = m.CloseStatements(ctx); err != nil {
			return r, err
		}
		// card retries and prepaid balances, then what is still overdue
		if err = m.settleOpen(ctx, ""); err != nil {
			return r, err
		}
		if r.Suspended, err = m.enforceOverdue(ctx); err != nil {
			return r, err
		}
	}
	if r.Transfers, err = m.completeDue(ctx); err != nil {
		return r, err
	}
	if r.AccessExpired, err = m.expireAccess(ctx); err != nil {
		return r, err
	}
	m.retryDomains(ctx)
	if r.Reminders, err = m.SendReminders(ctx); err != nil {
		return r, err
	}
	r.TiersReviewed, err = m.ReviewTiers(ctx, false)
	return r, err
}

// ---- balances, payouts, statements ----------------------------------------------------

// Balance is what a partner has on hold and is owed in one currency.
type Balance struct {
	Currency string `json:"currency"`
	Pending  int64  `json:"pending"`
	// Payable may be negative after a clawback; it is carried forward.
	Payable int64 `json:"payable"`
	// InTransit is in payouts sent and not yet paid.
	InTransit int64 `json:"in_transit"`
}

// Balances returns a partner's balances per currency.
func (m *Manager) Balances(ctx context.Context, partnerID string) ([]Balance, error) {
	by := map[string]*Balance{}
	for _, acct := range []struct {
		code string
		kind int // 0 pending, 1 payable, 2 in transit
	}{{PendingAccount(partnerID), 0}, {PayableAccount(partnerID), 1}, {InTransitAccount(partnerID), 2}} {
		a, err := m.ledger.AccountByCode(lctx(ctx), acct.code)
		if errors.Is(err, ledger.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		bals, err := m.ledger.Balances(lctx(ctx), a.ID)
		if err != nil {
			return nil, err
		}
		for _, b := range bals {
			x := by[b.Currency]
			if x == nil {
				x = &Balance{Currency: b.Currency}
				by[b.Currency] = x
			}
			switch acct.kind {
			case 0:
				x.Pending = b.Normal
			case 1:
				x.Payable = b.Normal
			default:
				x.InTransit = b.Normal
			}
		}
	}
	out := make([]Balance, 0, len(by))
	for _, b := range by {
		out = append(out, *b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Currency < out[j].Currency })
	return out, nil
}

// PayoutReady reports whether a partner can be paid: its payout account
// step is done (when its checklist has one).
func (m *Manager) PayoutReady(ctx context.Context, partnerID string) (bool, string, error) {
	steps, err := m.Checklist(ctx, partnerID)
	if err != nil {
		return false, "", err
	}
	for _, s := range steps {
		if s.Key == StepPayoutAccount && !s.Done {
			return false, payPick(s.Hint, "the payout account is not verified"), nil
		}
	}
	return true, "", nil
}

// PayoutRequest records a manual payout.
type PayoutRequest struct {
	PartnerID string
	Amount    int64
	Currency  string
	// Method is how it was paid: "bank_transfer" (default), "cheque", ...
	Method    string
	Reference string
	Note      string
	PaidAt    time.Time
	By        string
}

// RecordPayout records money paid to a partner by hand: it comes off the
// payable balance. The payout account must be verified and the amount at
// most the balance.
func (m *Manager) RecordPayout(ctx context.Context, req PayoutRequest) (*Payout, error) {
	req.Currency = strings.ToUpper(strings.TrimSpace(req.Currency))
	if req.Amount <= 0 || len(req.Currency) != 3 {
		return nil, fmt.Errorf("%w: a payout needs an amount and a currency", ErrInvalid)
	}
	p, err := m.Partner(ctx, req.PartnerID)
	if err != nil {
		return nil, err
	}
	if ok, why, err := m.PayoutReady(ctx, p.ID); err != nil {
		return nil, err
	} else if !ok {
		return nil, fmt.Errorf("%w: %s", ErrStatus, why)
	}
	bals, err := m.Balances(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	var payable int64
	for _, b := range bals {
		if b.Currency == req.Currency {
			payable = b.Payable
		}
	}
	if req.Amount > payable {
		return nil, fmt.Errorf("%w: %s is owed", ErrInsufficient, payment.FormatMoney(max(payable, 0), req.Currency))
	}
	now := m.now()
	po := &Payout{ID: newID("po"), PartnerID: p.ID, Amount: req.Amount, Currency: req.Currency,
		Method: payPick(req.Method, "bank_transfer"), Reference: strings.TrimSpace(req.Reference), Note: req.Note, By: req.By,
		PaidAt: req.PaidAt, CreatedAt: now}
	if po.PaidAt.IsZero() {
		po.PaidAt = now
	}
	payAcct, err := m.account(ctx, PayableAccount(p.ID), "Earnings owed: "+p.ID, ledger.Liability)
	if err != nil {
		return nil, err
	}
	cash, err := m.account(ctx, AccountPayoutCash, "Partner payouts", ledger.Asset)
	if err != nil {
		return nil, err
	}
	tx, err := m.ledger.Post(lctx(ctx), ledger.Transaction{Key: "payout:" + po.ID, Description: "Payout to " + p.Name,
		Ref: "payout:" + po.ID, PostedAt: po.PaidAt, Meta: map[string]string{"partner": p.ID, "reference": po.Reference},
		Entries: []ledger.Entry{ledger.Debit(payAcct.ID, po.Amount, po.Currency), ledger.Credit(cash.ID, po.Amount, po.Currency)}})
	if err != nil {
		return nil, err
	}
	po.LedgerTx = tx.ID
	if err := m.create(ctx, po); err != nil {
		return nil, err
	}
	_, _ = change[Partner](ctx, m, kindPartner, p.ID, func(p *Partner) error {
		p.log(now, req.By, "Payout "+payment.FormatMoney(po.Amount, po.Currency)+" "+po.Reference)
		return nil
	})
	m.dispatch(EventPayoutRecorded, Event{Partner: p, Reason: po.ID})
	return po, nil
}

// Payouts lists a partner's payouts (every partner's with ""), newest
// first.
func (m *Manager) Payouts(ctx context.Context, partnerID string, page, perPage int) ([]*Payout, int, error) {
	return find[Payout](ctx, m.store, kindPayout, Filter{K1: partnerID, Page: page, PerPage: perPage})
}

// Payout returns a payout.
func (m *Manager) Payout(ctx context.Context, id string) (*Payout, error) {
	return get[Payout](ctx, m.store, kindPayout, id)
}

// DuePayout is a partner owed at least its program's threshold.
type DuePayout struct {
	Partner  *Partner
	Currency string
	Amount   int64
	Ready    bool
	Reason   string
}

// DuePayouts lists partners whose payable balance reached their program's
// threshold (any positive balance without one).
func (m *Manager) DuePayouts(ctx context.Context) ([]DuePayout, error) {
	list, _, err := m.Partners(ctx, PartnerQuery{})
	if err != nil {
		return nil, err
	}
	var out []DuePayout
	for _, p := range list {
		bals, err := m.Balances(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		var th map[string]int64
		if prog, err := m.programOf(ctx, p); err == nil {
			th = prog.Threshold
		}
		for _, b := range bals {
			if b.Payable <= 0 || b.Payable < th[b.Currency] {
				continue
			}
			ready, why, err := m.PayoutReady(ctx, p.ID)
			if err != nil {
				return nil, err
			}
			out = append(out, DuePayout{Partner: p, Currency: b.Currency, Amount: b.Payable, Ready: ready, Reason: why})
		}
	}
	return out, nil
}

// Statement is a partner's payable account over a period: approved
// commissions, clawbacks and payouts, with opening and closing balances.
func (m *Manager) Statement(ctx context.Context, partnerID, currency string, from, to time.Time) (*ledger.Statement, error) {
	a, err := m.ledger.AccountByCode(lctx(ctx), PayableAccount(partnerID))
	if errors.Is(err, ledger.ErrNotFound) {
		return &ledger.Statement{Currency: strings.ToUpper(currency), From: from, To: to}, nil
	}
	if err != nil {
		return nil, err
	}
	return m.ledger.Statement(lctx(ctx), a.ID, currency, from, to)
}
