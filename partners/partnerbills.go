package partners

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/golaravel/gofilament-saas/saas"
	gcontext "github.com/golaravel/golaravel/pkg/context"
	"github.com/golaravel/golaravel/pkg/invoice"
	"github.com/golaravel/golaravel/pkg/payment"
)

// Partner-billed resellers and distributors (CSP / 3CX style):
//
//   - The reseller orders for its customers; their subscriptions are billed
//     to it (saas Subscription.BilledTo), so the platform never invoices
//     the customer.
//   - Each period, and each plan change, becomes a Charge at the reseller's
//     cost: from its seller's price list, or list price less its tier
//     discount. Its seller is the platform, or the distributor it belongs
//     to, which in turn is charged at its own cost by the platform.
//   - Charges are collected each month onto one Statement per seller, buyer
//     and currency: a consolidated invoice with a line per subscription.
//   - Credit limits refuse orders past them; a statement unpaid
//     Settings.PartnerGraceDays after its due date suspends the partner, and
//     after Settings.CustomerGraceDays more its customers are flagged for a
//     move to direct billing.
//   - The reseller invoices its customers itself, at its own prices, through
//     its own issuer and payment gateway.

// ---- price lists and cost ----------------------------------------------------------------

// SavePriceList creates (empty ID) or updates a price list. Its owner is
// the platform ("") or a distributor.
func (m *Manager) SavePriceList(ctx context.Context, l *PriceList) (*PriceList, error) {
	c := *l
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" {
		return nil, fmt.Errorf("%w: the price list needs a name", ErrInvalid)
	}
	if c.OwnerID != "" {
		o, err := m.Partner(ctx, c.OwnerID)
		if err != nil || o.Kind != Distributor {
			return nil, fmt.Errorf("%w: a price list belongs to the platform or a distributor", ErrInvalid)
		}
	}
	if c.PartnerID != "" {
		p, err := m.Partner(ctx, c.PartnerID)
		if err != nil || p.Kind == Agent || p.ParentID != c.OwnerID {
			return nil, fmt.Errorf("%w: the partner doesn't buy from this price list's owner", ErrInvalid)
		}
	}
	if c.TierID != "" {
		if _, err := m.Tier(ctx, c.TierID); err != nil {
			return nil, fmt.Errorf("%w: tier %q", ErrInvalid, c.TierID)
		}
	}
	var owner *Partner
	if c.OwnerID != "" {
		owner, _ = m.Partner(ctx, c.OwnerID)
	}
	for id, v := range c.Items {
		if v < 0 {
			return nil, fmt.Errorf("%w: a cost can't be negative", ErrInvalid)
		}
		price, err := m.billing.Price(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("%w: price %q", ErrInvalid, id)
		}
		// a distributor sells to its resellers at no less than it pays
		if owner != nil {
			if _, own, err := m.Cost(ctx, owner, price, m.now()); err == nil && v < own {
				return nil, fmt.Errorf("%w: %s can't be below what you pay for it, %s", ErrInvalid, price.Label(),
					payment.FormatMoney(own, price.Currency))
			}
		}
	}
	now := m.now()
	c.UpdatedAt = now
	if c.ID == "" {
		c.ID, c.CreatedAt = newID("pl"), now
		return &c, m.create(ctx, &c)
	}
	prev, err := m.PriceList(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	if prev.OwnerID != c.OwnerID {
		return nil, fmt.Errorf("%w: a price list's owner can't change", ErrInvalid)
	}
	c.CreatedAt, c.Version = prev.CreatedAt, prev.Version
	if err := m.save(ctx, &c); err != nil {
		return nil, err
	}
	m.checkFloors(ctx, &c)
	return &c, nil
}

// PriceList returns a price list.
func (m *Manager) PriceList(ctx context.Context, id string) (*PriceList, error) {
	return get[PriceList](ctx, m.store, kindPriceList, id)
}

// PriceLists lists an owner's price lists ("" the platform's).
func (m *Manager) PriceLists(ctx context.Context, ownerID string) ([]*PriceList, error) {
	out, _, err := find[PriceList](ctx, m.store, kindPriceList, Filter{K1: "owner:" + ownerID, Oldest: true})
	return out, err
}

// Cost is what a partner pays per unit and period for a price at time t,
// and who it pays (its distributor, or "" the platform): the most specific
// price list of its seller (for the partner, then its tier, then everyone),
// else the list price less its tier discount.
func (m *Manager) Cost(ctx context.Context, buyer *Partner, price *saas.Price, t time.Time) (string, int64, error) {
	seller := buyer.ParentID
	lists, err := m.PriceLists(ctx, seller)
	if err != nil {
		return "", 0, err
	}
	tierID := buyer.tierAt(t)
	best, rank := int64(-1), 0
	for _, l := range lists {
		v, ok := l.Items[price.ID]
		if !ok {
			continue
		}
		r := 0
		switch {
		case l.PartnerID != "":
			if l.PartnerID != buyer.ID {
				continue
			}
			r = 3
		case l.TierID != "":
			if l.TierID != tierID {
				continue
			}
			r = 2
		default:
			r = 1
		}
		if r > rank {
			best, rank = v, r
		}
	}
	if best >= 0 {
		return seller, best, nil
	}
	disc := 0
	if tier, err := m.Tier(ctx, tierID); err == nil {
		disc = tier.Discount
	}
	return seller, price.Amount - share(price.Amount, int64(disc), 10000), nil
}

func units(p *saas.Price, qty int) int {
	if p.PerSeat {
		return max(qty, 1)
	}
	return 1
}

// ---- charges ----------------------------------------------------------------------------

func (m *Manager) addCharge(ctx context.Context, c *Charge) error {
	if c.Amount == 0 {
		return nil
	}
	c.ID, c.CreatedAt = newID("chg"), m.now()
	if err := m.create(ctx, c); err != nil && !errors.Is(err, ErrDuplicate) {
		return err
	}
	return nil
}

// chargeChain charges the buyer at its cost, and its distributor at the
// distributor's cost, for a share (part/whole) of a period of a price.
func (m *Manager) chargeChain(ctx context.Context, buyer *Partner, s *saas.Subscription, price *saas.Price, qty int, from, to time.Time,
	kind, ref string, part, whole int64, desc string) error {
	n := units(price, qty)
	for p := buyer; p != nil; {
		seller, unit, err := m.Cost(ctx, p, price, from)
		if err != nil {
			return err
		}
		amount := int64(n) * unit
		if whole > 0 {
			amount = share(amount, part, whole)
		}
		if err := m.addCharge(ctx, &Charge{SellerID: seller, BuyerID: p.ID, TenantID: s.TenantID, SubscriptionID: s.ID,
			PriceID: price.ID, PlanID: price.PlanID, Description: desc, Quantity: n, UnitCost: unit, Amount: amount,
			Currency: price.Currency, PeriodStart: from, PeriodEnd: to, Kind: kind, Ref: ref + ":" + p.ID}); err != nil {
			return err
		}
		if seller == "" {
			break
		}
		if p, err = m.Partner(ctx, seller); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) planLabel(ctx context.Context, s *saas.Subscription, price *saas.Price, qty int) string {
	name := price.PlanID
	if pl, err := m.billing.Plan(ctx, price.PlanID); err == nil {
		name = pl.Name
	}
	if price.PerSeat && qty > 1 {
		name += fmt.Sprintf(" (%d seats)", qty)
	}
	label := s.TenantID
	if c, err := m.billing.CustomerByTenant(ctx, s.TenantID); err == nil && c.Name != "" {
		label = c.Name
	}
	return label + ": " + name
}

// onPeriod charges a period of a partner-billed subscription and has the
// reseller invoice its customer.
func (m *Manager) onPeriod(ctx context.Context, s *saas.Subscription, from, to time.Time) error {
	buyer, err := m.Partner(ctx, s.BilledTo)
	if err != nil {
		return err
	}
	price, err := m.billing.Price(ctx, s.PriceID)
	if err != nil {
		return err
	}
	desc := m.planLabel(ctx, s, price, s.Quantity) + ", " + from.Format("2 Jan") + " – " + to.Format("2 Jan 2006")
	ref := "period:" + s.ID + ":" + strconv.FormatInt(from.Unix(), 10)
	if err := m.chargeChain(ctx, buyer, s, price, s.Quantity, from, to, "period", ref, 0, 0, desc); err != nil {
		return err
	}
	resale := price.Amount
	if v, ok := buyer.Prices[price.ID]; ok {
		resale = v
	}
	_, err = m.invoiceCustomer(ctx, buyer, s, ref, []invoice.Line{{Description: m.planLabel(ctx, s, price, s.Quantity),
		Quantity: int64(units(price, s.Quantity)), UnitAmount: resale, PeriodStart: from, PeriodEnd: to, Ref: "price:" + price.ID}})
	return err
}

// onChange prorates a plan change of a partner-billed subscription: a
// credit for what is left of the old price, a charge for the new one.
func (m *Manager) onChange(ctx context.Context, ev saas.Event) error {
	s := ev.Subscription
	if ev.Reason == "trial" || ev.FromPriceID == "" || ev.FromPeriodEnd.IsZero() {
		return nil
	}
	buyer, err := m.Partner(ctx, s.BilledTo)
	if err != nil {
		return err
	}
	old, err := m.billing.Price(ctx, ev.FromPriceID)
	if err != nil {
		return err
	}
	next, err := m.billing.Price(ctx, s.PriceID)
	if err != nil {
		return err
	}
	whole := ev.FromPeriodEnd.Sub(ev.FromPeriodStart).Milliseconds()
	left := max(ev.FromPeriodEnd.Sub(ev.At).Milliseconds(), 0)
	ref := "change:" + s.ID + ":" + strconv.FormatInt(ev.At.UnixNano(), 10)
	if err := m.chargeChain(ctx, buyer, s, old, ev.FromQuantity, ev.At, ev.FromPeriodEnd, "proration", ref+":credit", -left, whole,
		"Unused time on "+m.planLabel(ctx, s, old, ev.FromQuantity)); err != nil {
		return err
	}
	if ev.Reason == "new_period" {
		return nil // the new period is charged in full by onPeriod
	}
	if err := m.chargeChain(ctx, buyer, s, next, s.Quantity, ev.At, ev.FromPeriodEnd, "proration", ref+":charge", left, whole,
		"Remaining time on "+m.planLabel(ctx, s, next, s.Quantity)); err != nil {
		return err
	}
	// the reseller's customer pays the difference at the reseller's prices
	resale := func(p *saas.Price) int64 {
		if v, ok := buyer.Prices[p.ID]; ok {
			return v
		}
		return p.Amount
	}
	diff := share(resale(next)*int64(units(next, s.Quantity))-resale(old)*int64(units(old, ev.FromQuantity)), left, whole)
	if diff > 0 {
		_, err = m.invoiceCustomer(ctx, buyer, s, ref, []invoice.Line{{Description: "Change to " + m.planLabel(ctx, s, next, s.Quantity),
			Amount: diff, PeriodStart: ev.At, PeriodEnd: ev.FromPeriodEnd}})
	}
	return err
}

// ChargeQuery filters Charges.
type ChargeQuery struct {
	BuyerID  string
	SellerID *string
	// Unbilled lists charges not on a statement yet.
	Unbilled    bool
	StatementID string
	Page        int
	PerPage     int
}

// Charges lists charges, newest first.
func (m *Manager) Charges(ctx context.Context, q ChargeQuery) ([]*Charge, int, error) {
	f := Filter{K1: q.BuyerID, K4: q.StatementID, Page: q.Page, PerPage: q.PerPage}
	if q.SellerID != nil {
		f.K3 = "seller:" + *q.SellerID
	}
	if q.Unbilled {
		f.K2 = "open"
	}
	return find[Charge](ctx, m.store, kindCharge, f)
}

// ---- statements -----------------------------------------------------------------------

func monthStart(t time.Time) time.Time {
	y, mo, _ := t.UTC().Date()
	return time.Date(y, mo, 1, 0, 0, 0, 0, time.UTC)
}

func (p *Partner) party() invoice.Party {
	return invoice.Party{ID: p.ID, Name: p.Name, Email: p.Email, Address: p.Address, TaxID: p.TaxID, Country: p.Country}
}

// ictxFor is the invoice scope of what a seller issues: the platform's, or
// the partner org's.
func ictxFor(ctx context.Context, p *Partner) context.Context {
	if p == nil {
		return invoice.ForPlatform(ctx)
	}
	return invoice.ForTenant(ctx, p.TenantID)
}

// issuerOf returns (creating once) a partner's invoice issuer.
func (m *Manager) issuerOf(ctx context.Context, p *Partner) (string, error) {
	if p.IssuerID != "" {
		return p.IssuerID, nil
	}
	prefix := strings.ToUpper(slug(p.Name))
	if len(prefix) > 6 {
		prefix = prefix[:6]
	}
	iss, err := m.billing.Invoices().SaveIssuer(ictxFor(ctx, p), &invoice.Issuer{Party: p.party(),
		InvoicePrefix: strings.Trim(payPick(prefix, "P"), "-") + "-"})
	if err != nil {
		return "", err
	}
	q, err := change[Partner](ctx, m, kindPartner, p.ID, func(x *Partner) error {
		if x.IssuerID == "" {
			x.IssuerID = iss.ID
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	p.IssuerID = q.IssuerID
	if err := m.brandIssuer(ctx, q); err != nil {
		return "", err
	}
	return q.IssuerID, nil
}

// termsDays is how long a partner has to pay its statement.
func (m *Manager) termsDays(ctx context.Context, p *Partner) int {
	if t, err := m.Tier(ctx, p.TierID); err == nil {
		return t.PaymentTermsDays
	}
	return 0
}

// CloseStatements puts every unbilled charge of past months on a statement:
// one invoice per seller, buyer and currency, issued by the seller (the
// platform, or the distributor). Totals of zero or less are carried to the
// next month. RunDue calls it.
func (m *Manager) CloseStatements(ctx context.Context) (int, error) {
	cutoff := monthStart(m.now())
	open, _, err := find[Charge](ctx, m.store, kindCharge, Filter{K2: "open", Oldest: true})
	if err != nil {
		return 0, err
	}
	type key struct{ seller, buyer, cur string }
	groups := map[key][]*Charge{}
	var keys []key
	for _, c := range open {
		if !c.CreatedAt.Before(cutoff) {
			continue
		}
		k := key{c.SellerID, c.BuyerID, c.Currency}
		if groups[k] == nil {
			keys = append(keys, k)
		}
		groups[k] = append(groups[k], c)
	}
	n := 0
	month := cutoff.AddDate(0, -1, 0).Format("2006-01")
	for _, k := range keys {
		if err := m.issueStatement(ctx, k.seller, k.buyer, k.cur, month, groups[k]); err != nil {
			m.log.Error("partners: statement", "buyer", k.buyer, "seller", k.seller, "error", err)
			continue
		}
		n++
	}
	return n, nil
}

func (m *Manager) issueStatement(ctx context.Context, sellerID, buyerID, cur, month string, charges []*Charge) error {
	var total int64
	for _, c := range charges {
		total += c.Amount
	}
	if total <= 0 {
		return nil
	}
	buyer, err := m.Partner(ctx, buyerID)
	if err != nil {
		return err
	}
	var seller *Partner
	issuer := m.billing.IssuerID()
	if sellerID != "" {
		if seller, err = m.Partner(ctx, sellerID); err != nil {
			return err
		}
		if issuer, err = m.issuerOf(ctx, seller); err != nil {
			return err
		}
	}
	sum := sha256.Sum256([]byte(sellerID + "|" + buyerID + "|" + cur + "|" + month))
	id := "stm_" + hex.EncodeToString(sum[:12])
	ictx := ictxFor(ctx, seller)
	ref := "statement:" + id
	var inv *invoice.Invoice
	if list, _, err := m.billing.Invoices().Invoices(ictx, invoice.Query{Ref: ref, Limit: 1}); err == nil && len(list) > 0 {
		inv = list[0]
	} else {
		var tax *invoice.Tax
		switch {
		case seller != nil:
			tax = seller.Tax
		case m.statementTax != nil:
			tax = m.statementTax(ctx, buyer)
		}
		lines := make([]invoice.Line, 0, len(charges))
		for _, c := range charges {
			l := invoice.Line{Description: c.Description, PeriodStart: c.PeriodStart, PeriodEnd: c.PeriodEnd, Ref: "charge:" + c.ID, Tax: tax}
			if c.Kind == "period" {
				l.Quantity, l.UnitAmount = int64(c.Quantity), c.UnitCost
			} else {
				l.Amount = c.Amount
			}
			lines = append(lines, l)
		}
		draft, err := m.billing.Invoices().CreateDraft(ictx, invoice.Invoice{IssuerID: issuer, Currency: cur, Customer: buyer.party(),
			Ref: ref, Lines: lines, Notes: "Statement for " + month,
			Meta: map[string]string{"partner_statement": id, "partner": buyerID, "seller": sellerID}})
		if err != nil {
			return err
		}
		if inv, err = m.billing.Invoices().Finalize(ictx, draft.ID); err != nil {
			return err
		}
	}
	now := m.now()
	st := &Statement{ID: id, SellerID: sellerID, BuyerID: buyerID, Month: month, Currency: cur, InvoiceID: inv.ID,
		InvoiceNumber: inv.Number, Total: inv.Total, Lines: len(charges), Status: StatementOpen, IssuedAt: now,
		DueAt: now.AddDate(0, 0, m.termsDays(ctx, buyer)), CreatedAt: now}
	if inv.Status == invoice.Paid {
		st.Status, st.PaidAt = StatementPaid, inv.PaidAt
	}
	created := true
	if err := m.create(ctx, st); errors.Is(err, ErrDuplicate) {
		created = false
	} else if err != nil {
		return err
	}
	for _, c := range charges {
		if _, err := change[Charge](ctx, m, kindCharge, c.ID, func(c *Charge) error {
			if c.StatementID == "" {
				c.StatementID = id
			}
			return nil
		}); err != nil {
			return err
		}
	}
	if created {
		m.dispatch(EventStatementIssued, Event{Partner: buyer, Statement: st, Link: m.billing.PayLink(inv.ID)})
	}
	if st.Status == StatementOpen && sellerID == "" {
		if err := m.settle(ctx, st.ID); err != nil {
			m.log.Error("partners: settling a statement", "statement", st.ID, "error", err)
		}
	}
	return nil
}

// StatementByID returns a partner statement.
func (m *Manager) StatementByID(ctx context.Context, id string) (*Statement, error) {
	return get[Statement](ctx, m.store, kindStatement, id)
}

// StatementQuery filters Statements.
type StatementQuery struct {
	BuyerID  string
	SellerID *string
	Status   StatementStatus
	Page     int
	PerPage  int
}

// Statements lists partner statements, newest first.
func (m *Manager) Statements(ctx context.Context, q StatementQuery) ([]*Statement, int, error) {
	f := Filter{K1: q.BuyerID, K2: string(q.Status), Page: q.Page, PerPage: q.PerPage}
	if q.SellerID != nil {
		f.K3 = "seller:" + *q.SellerID
	}
	return find[Statement](ctx, m.store, kindStatement, f)
}

// RecordStatementPayment records a payment (a bank transfer, say) on a
// statement's invoice, in the seller's books.
func (m *Manager) RecordStatementPayment(ctx context.Context, statementID string, amount int64, reference, by string) error {
	st, err := m.StatementByID(ctx, statementID)
	if err != nil {
		return err
	}
	if amount <= 0 {
		return fmt.Errorf("%w: enter an amount", ErrInvalid)
	}
	var seller *Partner
	if st.SellerID != "" {
		if seller, err = m.Partner(ctx, st.SellerID); err != nil {
			return err
		}
	}
	ref := payPick(reference, "manual-"+strconv.FormatInt(m.now().UnixNano(), 36))
	_, err = m.billing.Invoices().RecordPayment(ictxFor(ctx, seller), st.InvoiceID, invoice.PaymentRecord{Ref: ref, Amount: amount,
		Method: "manual", At: m.now(), Note: "recorded by " + payPick(by, "staff")})
	return err
}

// StatementPayLink is where a partner pays a statement the platform issued
// (statements from a distributor are paid to the distributor).
func (m *Manager) StatementPayLink(st *Statement) string {
	if st.SellerID != "" || st.Status != StatementOpen {
		return ""
	}
	return m.billing.PayLink(st.InvoiceID)
}

// onStatementPaid marks a statement paid and lifts an overdue suspension
// once nothing else is overdue.
func (m *Manager) onStatementPaid(ctx context.Context, inv *invoice.Invoice) error {
	id := inv.Meta["partner_statement"]
	st, err := change[Statement](ctx, m, kindStatement, id, func(s *Statement) error {
		if s.Status == StatementOpen {
			s.Status, s.PaidAt = StatementPaid, payTime(inv.PaidAt, m.now())
		}
		return nil
	})
	if err != nil {
		return err
	}
	p, err := m.Partner(ctx, st.BuyerID)
	if err != nil {
		return err
	}
	m.dispatch(EventStatementPaid, Event{Partner: p, Statement: st})
	if p.Status == Suspended && strings.HasPrefix(p.StatusReason, overduePrefix) {
		if late, err := m.overdue(ctx, p.ID); err == nil && len(late) == 0 {
			if _, err := m.Reactivate(ctx, p.ID, "system"); err != nil {
				return err
			}
			_, _ = change[Partner](ctx, m, kindPartner, p.ID, func(p *Partner) error { p.AtRiskSent = false; return nil })
		}
	}
	return nil
}

func payTime(t, def time.Time) time.Time {
	if t.IsZero() {
		return def
	}
	return t
}

// ---- credit and overdue ------------------------------------------------------------------

// Exposure is what a partner owes or will owe its seller per currency:
// unpaid statements and unbilled charges.
func (m *Manager) Exposure(ctx context.Context, partnerID string) (map[string]int64, error) {
	out := map[string]int64{}
	charges, _, err := find[Charge](ctx, m.store, kindCharge, Filter{K1: partnerID, K2: "open"})
	if err != nil {
		return nil, err
	}
	for _, c := range charges {
		out[c.Currency] += c.Amount
	}
	sts, _, err := find[Statement](ctx, m.store, kindStatement, Filter{K1: partnerID, K2: string(StatementOpen)})
	if err != nil {
		return nil, err
	}
	for _, s := range sts {
		due := s.Total
		var seller *Partner
		if s.SellerID != "" {
			seller, _ = m.Partner(ctx, s.SellerID)
		}
		if inv, err := m.billing.Invoices().Invoice(ictxFor(ctx, seller), s.InvoiceID); err == nil {
			due = inv.AmountDue
		}
		out[s.Currency] += due
	}
	return out, nil
}

// CreditLimit is a partner's limit in a currency: its own, else its
// tier's; 0 means none.
func (m *Manager) CreditLimit(ctx context.Context, p *Partner, cur string) int64 {
	if v, ok := p.CreditLimit[cur]; ok {
		return v
	}
	if t, err := m.Tier(ctx, p.TierID); err == nil {
		return t.CreditLimit[cur]
	}
	return 0
}

// checkCredit refuses an order that would take the partner (or its
// distributor) past its credit limit.
func (m *Manager) checkCredit(ctx context.Context, buyer *Partner, price *saas.Price, qty int) error {
	for p := buyer; p != nil; {
		seller, unit, err := m.Cost(ctx, p, price, m.now())
		if err != nil {
			return err
		}
		cost := unit * int64(units(price, qty))
		if p.Paying() == PayByPrepaid && seller == "" {
			exp, err := m.Exposure(ctx, p.ID)
			if err != nil {
				return err
			}
			bal, err := m.PrepaidBalance(ctx, p.ID, price.Currency)
			if err != nil {
				return err
			}
			if avail := bal - exp[price.Currency]; cost > avail {
				return fmt.Errorf("%w: top up the prepaid balance (%s available, the order costs %s)", ErrCreditLimit,
					payment.FormatMoney(max(avail, 0), price.Currency), payment.FormatMoney(cost, price.Currency))
			}
		}
		if limit := m.CreditLimit(ctx, p, price.Currency); limit > 0 {
			exp, err := m.Exposure(ctx, p.ID)
			if err != nil {
				return err
			}
			if exp[price.Currency]+unit*int64(units(price, qty)) > limit {
				who := "your"
				if p.ID != buyer.ID {
					who = "your distributor's"
				}
				return fmt.Errorf("%w: this order takes %s balance past %s", ErrCreditLimit, who, payment.FormatMoney(limit, price.Currency))
			}
		}
		if seller == "" {
			break
		}
		if p, err = m.Partner(ctx, seller); err != nil {
			return err
		}
	}
	return nil
}

const overduePrefix = "overdue"

// overdue lists a partner's statements past due plus the grace period.
func (m *Manager) overdue(ctx context.Context, partnerID string) ([]*Statement, error) {
	set, err := m.Settings(ctx)
	if err != nil {
		return nil, err
	}
	grace := set.PartnerGraceDays
	if grace <= 0 {
		grace = 7
	}
	list, _, err := find[Statement](ctx, m.store, kindStatement, Filter{K1: partnerID, K2: string(StatementOpen),
		DueBy: m.now().AddDate(0, 0, -grace)})
	return list, err
}

// enforceOverdue suspends partners with statements unpaid past the grace
// period, and flags customers of partners suspended for too long.
func (m *Manager) enforceOverdue(ctx context.Context) (int, error) {
	late, err := m.overdue(ctx, "")
	if err != nil {
		return 0, err
	}
	n := 0
	seen := map[string]bool{}
	for _, st := range late {
		if seen[st.BuyerID] {
			continue
		}
		seen[st.BuyerID] = true
		p, err := m.Partner(ctx, st.BuyerID)
		if err != nil || !p.Status.Live() {
			continue
		}
		if _, err := m.transition(ctx, p.ID, "system", overduePrefix+": statement "+st.InvoiceNumber+" is unpaid",
			[]Status{Onboarding, Active}, Suspended, func(p *Partner) error {
				p.SuspendedAt, p.AtRiskSent = m.now(), false
				return nil
			}); err != nil {
			return n, err
		}
		n++
	}
	set, err := m.Settings(ctx)
	if err != nil {
		return n, err
	}
	days := set.CustomerGraceDays
	if days <= 0 {
		days = 14
	}
	sus, _, err := m.Partners(ctx, PartnerQuery{Status: Suspended})
	if err != nil {
		return n, err
	}
	for _, p := range sus {
		if p.AtRiskSent || !strings.HasPrefix(p.StatusReason, overduePrefix) || m.now().Before(p.SuspendedAt.AddDate(0, 0, days)) {
			continue
		}
		p, err := change[Partner](ctx, m, kindPartner, p.ID, func(p *Partner) error { p.AtRiskSent = true; return nil })
		if err != nil {
			return n, err
		}
		m.dispatch(EventCustomersAtRisk, Event{Partner: p, Reason: p.StatusReason})
	}
	return n, nil
}

// MoveToDirect moves a partner's customer (or every customer, with tenant
// "") to direct billing: from its next renewal the platform invoices it,
// and the partner stops being its partner of record.
func (m *Manager) MoveToDirect(ctx context.Context, partnerID, tenantID, by string) (int, error) {
	attrs, _, err := m.Attributions(ctx, AttributionQuery{PartnerID: partnerID, TenantID: tenantID, Live: true})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, a := range attrs {
		if s, err := m.billing.LiveSubscription(ctx, a.TenantID); err == nil && s.BilledTo != "" {
			if _, err := m.billing.SetBilledTo(ctx, s.ID, ""); err != nil {
				return n, err
			}
		}
		if _, err := m.EndAttribution(ctx, a.ID, "moved to direct billing by "+payPick(by, "staff")); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// ---- the reseller's own customer invoices -------------------------------------------------

// invoiceCustomer issues a partner-billed reseller's invoice to its
// customer, from the reseller's issuer, once per ref.
func (m *Manager) invoiceCustomer(ctx context.Context, p *Partner, s *saas.Subscription, ref string, lines []invoice.Line) (*invoice.Invoice, error) {
	if p.Kind != Reseller {
		return nil, nil
	}
	cust, err := m.billing.CustomerByTenant(ctx, s.TenantID)
	if err != nil {
		return nil, nil
	}
	issuer, err := m.issuerOf(ctx, p)
	if err != nil {
		return nil, err
	}
	tax := p.Tax
	if m.customerTax != nil {
		tax = m.customerTax(ctx, p, cust)
	}
	for i := range lines {
		lines[i].Tax = tax
	}
	ictx, iref := ictxFor(ctx, p), "partner-customer:"+ref
	if list, _, err := m.billing.Invoices().Invoices(ictx, invoice.Query{Ref: iref, Limit: 1}); err == nil && len(list) > 0 {
		return list[0], nil
	}
	draft, err := m.billing.Invoices().CreateDraft(ictx, invoice.Invoice{IssuerID: issuer, Currency: s.Currency,
		Customer: invoice.Party{ID: cust.TenantID, Name: cust.Name, Email: cust.Email, Address: cust.Address, TaxID: cust.TaxID,
			Country: cust.Country}, Ref: iref, Lines: lines,
		Meta: map[string]string{"partner_customer_invoice": "1", "partner": p.ID, "tenant": s.TenantID, "subscription": s.ID}})
	if err != nil {
		return nil, err
	}
	inv, err := m.billing.Invoices().Finalize(ictx, draft.ID)
	if err != nil {
		return nil, err
	}
	m.dispatch(EventCustomerInvoiced, Event{Partner: p, InvoiceID: inv.ID, Link: m.CustomerPayLink(p.ID, inv.ID)})
	return inv, nil
}

// CustomerInvoices lists the invoices a reseller issued to its customers.
func (m *Manager) CustomerInvoices(ctx context.Context, partnerID string, page, perPage int) ([]*invoice.Invoice, int, error) {
	p, err := m.Partner(ctx, partnerID)
	if err != nil || p.IssuerID == "" {
		return nil, 0, err
	}
	q := invoice.Query{IssuerID: p.IssuerID, Kind: invoice.KindInvoice}
	if perPage > 0 {
		q.Limit, q.Offset = perPage, (max(page, 1)-1)*perPage
	}
	list, n, err := m.billing.Invoices().Invoices(ictxFor(ctx, p), q)
	if err != nil {
		return nil, 0, err
	}
	out := list[:0]
	for _, inv := range list {
		if inv.Meta["partner_customer_invoice"] == "1" {
			out = append(out, inv)
		}
	}
	return out, n, nil
}

func (m *Manager) sign(parts ...string) string {
	mac := hmac.New(sha256.New, m.linkKey)
	mac.Write([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(mac.Sum(nil))[:32]
}

// CustomerPayLink is a signed link (valid 60 days) where a reseller's
// customer pays its invoice through the reseller's gateway. It is "" when
// Options.LinkKey is not set.
func (m *Manager) CustomerPayLink(partnerID, invoiceID string) string {
	if len(m.linkKey) == 0 {
		return ""
	}
	exp := strconv.FormatInt(m.now().Add(60*24*time.Hour).Unix(), 10)
	v := url.Values{"p": {partnerID}, "i": {invoiceID}, "e": {exp}, "s": {m.sign("pay", partnerID, invoiceID, exp)}}
	return m.baseURL + m.prefix + "/pay?" + v.Encode()
}

func (m *Manager) handleCustomerPay(c *gcontext.Context) error {
	q := c.Request.URL.Query()
	pid, iid, exp := q.Get("p"), q.Get("i"), q.Get("e")
	e, err := strconv.ParseInt(exp, 10, 64)
	if len(m.linkKey) == 0 || err != nil || m.now().Unix() > e || !hmac.Equal([]byte(q.Get("s")), []byte(m.sign("pay", pid, iid, exp))) {
		return c.String(http.StatusGone, "This link has expired. Ask your provider for a new one.")
	}
	ctx := c.Context()
	p, err := m.Partner(ctx, pid)
	if err != nil {
		return c.String(http.StatusGone, "This link has expired.")
	}
	inv, err := m.billing.Invoices().Invoice(ictxFor(ctx, p), iid)
	if err != nil || inv.Meta["partner"] != p.ID {
		return c.String(http.StatusGone, "This link has expired.")
	}
	if inv.Status != invoice.Open && inv.Status != invoice.Uncollectible {
		return c.String(http.StatusOK, "This invoice is paid. Thank you.")
	}
	if p.GatewayID == "" || m.payments == nil {
		return c.String(http.StatusServiceUnavailable, "Online payment isn't set up yet. Contact %s to pay.", p.Name)
	}
	back := payPick(m.baseURL, "/")
	pay, err := m.payments.Checkout(payment.ForTenant(ctx, p.TenantID), p.GatewayID, payment.CheckoutRequest{Reference: inv.Number,
		Amount: inv.AmountDue, Currency: inv.Currency, Description: "Invoice " + inv.Number + " from " + p.Name,
		SuccessURL: back, CancelURL: back, Customer: payment.Customer{FirstName: inv.Customer.Name, Email: inv.Customer.Email},
		Metadata: map[string]string{"partner_invoice": inv.ID, "partner": p.ID}})
	if err != nil {
		m.log.Error("partners: customer pay link", "invoice", iid, "error", err)
		return c.String(http.StatusBadGateway, "The payment page could not be opened. Try again shortly.")
	}
	return c.Redirect(http.StatusSeeOther, m.payments.PayURL(pay))
}

// onCustomerPayment records a payment through a pay link on the
// reseller's invoice.
func (m *Manager) onCustomerPayment(ctx context.Context, pay *payment.Payment) error {
	p, err := m.Partner(ctx, pay.Metadata["partner"])
	if err != nil {
		return err
	}
	_, err = m.billing.Invoices().RecordPayment(ictxFor(ctx, p), pay.Metadata["partner_invoice"], invoice.PaymentRecord{Ref: pay.ID,
		Amount: pay.Amount, Method: pay.GatewayID, At: m.now()})
	return err
}

// ---- distributors ----------------------------------------------------------------------

// InviteReseller is a distributor inviting a reseller of its own: once
// approved it buys from the distributor (partner bills).
func (m *Manager) InviteReseller(ctx context.Context, distributorID, email, name string) (*Invite, string, error) {
	return m.InviteResellerAs(ctx, distributorID, email, name, PartnerBills)
}

// InviteResellerAs is InviteReseller with how the reseller's customers are
// billed: PartnerBills (it buys from the distributor and bills them
// itself) or PartnerPrice (it sets its prices, the platform bills and
// collects, and the distributor earns its price list less its own cost).
func (m *Manager) InviteResellerAs(ctx context.Context, distributorID, email, name string, mode BillingMode) (*Invite, string, error) {
	if mode != PartnerBills && mode != PartnerPrice {
		return nil, "", fmt.Errorf("%w: a distributor's reseller bills its customers itself or sets its prices", ErrInvalid)
	}
	d, err := m.Partner(ctx, distributorID)
	if err != nil {
		return nil, "", err
	}
	if d.Kind != Distributor {
		return nil, "", fmt.Errorf("%w: only distributors have resellers", ErrInvalid)
	}
	if ok, why := m.CanEarn(ctx, d); !ok {
		return nil, "", fmt.Errorf("%w: %s", ErrStatus, why)
	}
	if !m.Enabled(Reseller) {
		return nil, "", fmt.Errorf("%w: reseller partners", ErrDisabled)
	}
	// it buys from the distributor: the offer says so
	return m.InviteWith(ctx, InviteRequest{Kind: Reseller, Email: email, Name: name, By: d.Name, ParentID: d.ID,
		Offer: &Offer{BillingMode: mode}})
}

// Resellers lists a distributor's resellers.
func (m *Manager) Resellers(ctx context.Context, distributorID string) ([]*Partner, error) {
	all, _, err := m.Partners(ctx, PartnerQuery{Kind: Reseller})
	if err != nil {
		return nil, err
	}
	var out []*Partner
	for _, p := range all {
		if p.ParentID == distributorID {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
