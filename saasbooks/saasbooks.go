package saasbooks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/hmmdlthf/golaravel/pkg/ai/credits"
	"github.com/hmmdlthf/golaravel/pkg/books"
	"github.com/hmmdlthf/golaravel/pkg/events"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
	"github.com/hmmdlthf/golaravel/pkg/ledger"
	"github.com/hmmdlthf/golaravel/pkg/payment"
	"github.com/hmmdlthf/golaravel/pkg/privacy"
	"github.com/hmmdlthf/golaravel/pkg/wallet"

	"github.com/golaravel/gofilament-affiliates/partners"
	"github.com/golaravel/gofilament-saas/saas"
)

// Options configure a Service.
type Options struct {
	// Books keep the entries: a ledger of their own with Tenancy on, and
	// Chart as their chart of accounts.
	Books *books.Books
	// Invoices are the platform's and the partners' invoices.
	Invoices *invoice.Manager
	// Payments, when set, brings in refunds, and leaves out invoices paid
	// with test money.
	Payments *payment.Manager
	// Partners, when set, brings in partners' earnings, payouts and prepaid
	// balances, and gives each partner books of its own.
	Partners *partners.Manager
	// Wallets, when set, brings in the money customers paid through the
	// platform's gateway for others, and its payouts. Test money stays out.
	Wallets *wallet.Wallets
	// WalletOwner names the owner of a wallet in the entries (default: the
	// owner's id).
	WalletOwner func(ctx context.Context, owner string) string
	// AI, when set, brings in the real cost of every day's AI calls, in US
	// dollars. AIProvider is who charges it (default "AI provider").
	AI         *credits.Meter
	AIProvider string
	// Events, when set, is the dispatcher billing uses: what happens is
	// recorded within seconds instead of at the next sweep.
	Events *events.Dispatcher
	// Money is the account a payment arrived in (or, for a statement a
	// partner paid, left from). Default MoneyAccount.
	Money  func(p invoice.PaymentRecord) string
	Now    func() time.Time
	Logger *slog.Logger
}

// Service records what happens in the SaaS.
type Service struct {
	o    Options
	wake chan struct{}

	run sync.Mutex // one Sync at a time

	mu      sync.Mutex
	queue   map[string]bool   // invoices to look at
	changed bool              // the partner or wallet ledger moved
	seen    map[string]string // invoice id → the state recorded
	mirror  map[string]bool   // their transactions recorded
	days    map[string]bool   // days whose AI cost is recorded
	filled  bool              // a full Sync finished once
}

// New returns a Service. Call Start to keep the books up to date.
func New(o Options) (*Service, error) {
	if o.Books == nil || o.Invoices == nil {
		return nil, errors.New("saasbooks: Books and Invoices are required")
	}
	if o.Money == nil {
		o.Money = MoneyAccount
	}
	if o.AIProvider == "" {
		o.AIProvider = "AI provider"
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	s := &Service{o: o, wake: make(chan struct{}, 1), queue: map[string]bool{}, seen: map[string]string{},
		mirror: map[string]bool{}, days: map[string]bool{}}
	s.listen()
	return s, nil
}

// Books are the books the service writes to.
func (s *Service) Books() *books.Books { return s.o.Books }

// MoneyAccount sorts payments by how they were made: bank transfers and
// payments staff recorded are in the bank, cash is cash, and what came
// through a payment gateway is on its way to the bank.
func MoneyAccount(p invoice.PaymentRecord) string {
	switch m := strings.ToLower(p.Method); {
	case m == "" || m == "manual" || m == "check" || m == "cheque" || strings.Contains(m, "bank") || strings.Contains(m, "transfer"):
		return books.Bank
	case m == "cash":
		return books.Cash
	}
	return books.Gateways
}

func (s *Service) listen() {
	if s.o.Events == nil {
		return
	}
	on := func(name string, fn func(any)) {
		s.o.Events.Listen(name, func(p any) error { fn(p); return nil })
	}
	inv := func(p any) {
		if e, ok := p.(invoice.Event); ok && e.Invoice != nil {
			s.look(e.Invoice.ID)
		}
	}
	for _, n := range []string{invoice.EventFinalized, invoice.EventPaid, invoice.EventPaymentAdded, invoice.EventVoided,
		invoice.EventUncollectible, invoice.EventCredited} {
		on(n, inv)
	}
	refund := func(p any) {
		if e, ok := p.(payment.StatusEvent); ok && e.Payment != nil {
			s.look(e.Payment.Metadata["saas_invoice"])
			s.look(e.Payment.Metadata["partner_invoice"])
		}
	}
	on("payment."+string(payment.StatusRefunded), refund)
	on("payment."+string(payment.StatusPartiallyRefunded), refund)
	moved := func(any) {
		s.mu.Lock()
		s.changed = true
		s.mu.Unlock()
		s.nudge()
	}
	if s.o.Wallets != nil {
		for _, st := range []payment.Status{payment.StatusPaid, payment.StatusRefunded, payment.StatusPartiallyRefunded} {
			on("payment."+string(st), func(p any) {
				if e, ok := p.(payment.StatusEvent); ok && e.Payment != nil && wallet.OwnerOf(e.Payment) != "" {
					moved(p)
				}
			})
		}
	}
	if s.o.Partners != nil {
		for _, n := range []string{partners.EventCommissionCreated, partners.EventCommissionApproved, partners.EventCommissionReversed,
			partners.EventPayoutRecorded, partners.EventPayoutUpdated, partners.EventTopUp} {
			on(n, moved)
		}
	}
}

// look puts an invoice on the list of the next quick run.
func (s *Service) look(id string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	s.queue[id] = true
	s.mu.Unlock()
	s.nudge()
}

func (s *Service) nudge() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Start keeps the books up to date until ctx ends: at once with everything
// so far, a moment after each event, and every interval (default 10 minutes)
// with whatever was missed. Once a day everything is checked again. Safe to
// run in every instance of the app.
func (s *Service) Start(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = 10 * time.Minute
	}
	go func() {
		full := func() {
			if err := s.Sync(ctx); err != nil && ctx.Err() == nil {
				s.o.Logger.Error("accounting: bringing the books up to date", "error", err)
			}
		}
		full()
		last := s.o.Now()
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			var err error
			select {
			case <-ctx.Done():
				return
			case <-s.wake:
				// what belongs together happens together: wait for the rest
				select {
				case <-ctx.Done():
					return
				case <-time.After(2 * time.Second):
				}
				err = s.quick(ctx)
			case <-tick.C:
				if s.o.Now().Sub(last) >= 24*time.Hour {
					last = s.o.Now()
					full()
					continue
				}
				err = s.sweep(ctx, false)
			}
			if err != nil && ctx.Err() == nil {
				s.o.Logger.Error("accounting: recording", "error", err)
			}
		}
	}()
}

// Sync records everything the books don't have yet.
func (s *Service) Sync(ctx context.Context) error { return s.sweep(ctx, true) }

// quick records what events announced.
func (s *Service) quick(ctx context.Context) error {
	s.run.Lock()
	defer s.run.Unlock()
	s.mu.Lock()
	ids, changed := s.queue, s.changed
	s.queue, s.changed = map[string]bool{}, false
	s.mu.Unlock()
	var errs []error
	for id := range ids {
		inv, err := s.o.Invoices.Invoice(privacy.WithBypassTenancy(ctx), id)
		if err == nil {
			err = s.invoice(ctx, inv)
		}
		if err != nil && !errors.Is(err, invoice.ErrNotFound) {
			errs = append(errs, err)
		}
	}
	if changed && s.o.Partners != nil {
		errs = append(errs, s.earnings(ctx, true)) // a payout can be dated in the past
	}
	if changed && s.o.Wallets != nil {
		errs = append(errs, s.wallets(ctx, false))
	}
	return errors.Join(errs...)
}

func (s *Service) sweep(ctx context.Context, full bool) error {
	s.run.Lock()
	defer s.run.Unlock()
	errs := []error{s.invoices(ctx, full)}
	if s.o.Partners != nil {
		errs = append(errs, s.earnings(ctx, full || !s.filled))
	}
	if s.o.Wallets != nil {
		errs = append(errs, s.wallets(ctx, full || !s.filled))
	}
	if s.o.AI != nil {
		errs = append(errs, s.ai(ctx, full || !s.filled))
	}
	err := errors.Join(errs...)
	s.filled = s.filled || err == nil
	return err
}

const pageSize = 200

// invoices records every invoice; unless full, only the ones that look
// different from last time.
func (s *Service) invoices(ctx context.Context, full bool) error {
	var errs []error
	for off := 0; ; off += pageSize {
		list, _, err := s.o.Invoices.Invoices(privacy.WithBypassTenancy(ctx), invoice.Query{Limit: pageSize, Offset: off})
		if err != nil {
			return errors.Join(append(errs, err)...)
		}
		for _, inv := range list {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			state := fmt.Sprint(inv.Status, inv.AmountPaid, len(inv.Payments), len(inv.CreditNotes), inv.UpdatedAt.UnixNano())
			if !full && s.seen[inv.ID] == state {
				continue
			}
			if err := s.invoice(ctx, inv); err != nil {
				errs = append(errs, err)
				continue
			}
			s.seen[inv.ID] = state
		}
		if len(list) < pageSize {
			return errors.Join(errs...)
		}
	}
}

// invoice records an invoice in the books of whoever sent it and, when a
// partner received it, in that partner's.
func (s *Service) invoice(ctx context.Context, inv *invoice.Invoice) error {
	if inv.Kind == invoice.KindCreditNote || inv.Status == invoice.Draft {
		return nil
	}
	m := inv.Meta
	statement, topUp := m["partner_statement"] != "", m["partner_topup"] != ""
	// an order nobody paid yet owes nothing: it counts when it is paid
	if (topUp || m["credit_pack"] != "" || m["saas_addon"] != "") && len(inv.Payments) == 0 {
		return nil
	}
	test, err := s.test(ctx, inv)
	if err != nil {
		return err
	}
	if test { // takes back what was recorded before the test payment
		c := *inv
		c.Status, c.VoidedAt = invoice.Void, inv.UpdatedAt
		inv = &c
	}
	// the seller
	seller, rules := "", s.rules()
	switch {
	case m["partner_customer_invoice"] != "":
		seller = m["partner"]
	case statement:
		seller = m["seller"]
	}
	if seller == "" {
		rules.Line = func(of *invoice.Invoice, ln invoice.Line) string { return platformLine(of, ln) }
	}
	rules.Money = func(_ *invoice.Invoice, p invoice.PaymentRecord) string {
		if p.Method == "prepaid" {
			return PartnerPrepaid
		}
		return s.o.Money(p)
	}
	if err := s.record(ctx, seller, inv, rules); err != nil {
		return err
	}
	// the buyer
	buyer := m["partner_topup"]
	if statement {
		buyer = m["partner"]
	}
	if buyer == "" || s.o.Partners == nil {
		return nil
	}
	p, err := s.partner(ctx, buyer)
	if p == nil || err != nil {
		return err
	}
	rules = s.rules()
	rules.Bought = true
	rules.Line = func(*invoice.Invoice, invoice.Line) string {
		if topUp {
			return books.Prepaid
		}
		return Resold
	}
	if p.Tax != nil { // registered for tax: it claims back what it paid
		rules.Tax = books.TaxPaid
	}
	rules.Money = func(_ *invoice.Invoice, p invoice.PaymentRecord) string {
		if p.Method == "prepaid" {
			return books.Prepaid
		}
		return books.Bank
	}
	return s.record(ctx, buyer, inv, rules)
}

func platformLine(inv *invoice.Invoice, ln invoice.Line) string {
	switch {
	case ln.Meta["fee"] == saas.FeeSetup:
		return SetupFees
	case inv.Meta["partner_topup"] != "":
		return PartnerPrepaid
	case inv.Meta["partner_statement"] != "":
		return PartnerStatements
	case inv.Meta["credit_pack"] != "":
		return AICredits
	}
	return Subscriptions
}

func (s *Service) rules() books.InvoiceRules {
	r := books.InvoiceRules{CreditNote: s.o.Invoices.Invoice}
	if s.o.Payments != nil {
		r.Refunded = books.PaymentRefunds(s.o.Payments)
	}
	return r
}

// record syncs an invoice into the books of a partner, or the platform's
// ("").
func (s *Service) record(ctx context.Context, partnerID string, inv *invoice.Invoice, r books.InvoiceRules) error {
	ctx = privacy.WithBypassTenancy(ctx)
	if partnerID == "" {
		_, err := s.o.Books.SyncInvoice(books.ForPlatform(ctx), inv, r)
		return err
	}
	p, err := s.partner(ctx, partnerID)
	if p == nil || err != nil {
		return err
	}
	_, err = s.o.Books.SyncInvoice(books.ForTenant(ctx, p.TenantID), inv, r)
	return err
}

// partner is a partner that can have books, or nil.
func (s *Service) partner(ctx context.Context, id string) (*partners.Partner, error) {
	if s.o.Partners == nil {
		return nil, nil
	}
	p, err := s.o.Partners.Partner(ctx, id)
	if errors.Is(err, partners.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if p.TenantID == "" {
		return nil, nil // not approved yet, or removed: nobody to keep books for
	}
	return p, nil
}

// test reports whether an invoice was paid with test money only.
func (s *Service) test(ctx context.Context, inv *invoice.Invoice) (bool, error) {
	if s.o.Payments == nil || len(inv.Payments) == 0 {
		return false, nil
	}
	for _, r := range inv.Payments {
		p, err := s.o.Payments.Payment(privacy.WithBypassTenancy(ctx), r.Ref)
		if errors.Is(err, payment.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if p.Mode != payment.ModeTest {
			return false, nil
		}
	}
	return true, nil
}

// earnings copies the partner program's ledger: commissions, reversals,
// payouts and prepaid transfers.
func (s *Service) earnings(ctx context.Context, full bool) error {
	return s.follow(ctx, s.o.Partners.Ledger(), "partners:", full, s.copy)
}

// follow hands every transaction of a ledger that isn't in the books yet to
// copy. Unless full it stops where everything is known already.
func (s *Service) follow(ctx context.Context, l *ledger.Ledger, prefix string, full bool,
	copy func(context.Context, *ledger.Transaction, map[string]string) error) error {
	pctx := ledger.ForPlatform(ctx)
	codes := map[string]string{}
	accounts, _, err := l.Accounts(pctx, ledger.AccountQuery{})
	if err != nil {
		return err
	}
	for _, a := range accounts {
		codes[a.ID] = a.Code
	}
	var errs []error
	for off := 0; ; off += pageSize {
		txs, _, err := l.Transactions(pctx, ledger.TxQuery{Limit: pageSize, Offset: off})
		if err != nil {
			return errors.Join(append(errs, err)...)
		}
		known := true
		for _, tx := range txs {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if s.mirror[prefix+tx.ID] {
				continue
			}
			known = false
			if err := copy(ctx, tx, codes); err != nil {
				errs = append(errs, err)
				continue
			}
			s.mirror[prefix+tx.ID] = true
		}
		if len(txs) < pageSize || (known && !full) {
			return errors.Join(errs...)
		}
	}
}

// platformCode and partnerCode translate the accounts of the partner
// program's ledger. "" means the books have it from somewhere else.
func platformCode(code string) string {
	switch code {
	case partners.AccountCommissionExpense:
		return Commissions
	case partners.AccountCollections:
		return CollectedFor
	case partners.AccountPayoutCash, partners.AccountPrepaidReceipts:
		return books.Bank
	}
	return ownCode(code, PartnersOnHold, PartnersOwed, PartnersOnTheWay, PartnerPrepaid)
}

func partnerCode(code string) string {
	switch code {
	case partners.AccountCommissionExpense, partners.AccountCollections:
		return Earnings
	case partners.AccountPayoutCash, partners.AccountPrepaidReceipts:
		return books.Bank
	}
	return ownCode(code, EarningsOnHold, EarningsOwed, EarningsOnTheWay, books.Prepaid)
}

func ownCode(code, pending, payable, transit, prepaid string) string {
	if !strings.HasPrefix(code, "partner:") {
		return ""
	}
	switch code[strings.LastIndexByte(code, ':')+1:] {
	case "pending":
		return pending
	case "payable":
		return payable
	case "in_transit":
		return transit
	case "prepaid":
		return prepaid
	}
	return ""
}

func (s *Service) copy(ctx context.Context, tx *ledger.Transaction, codes map[string]string) error {
	if tx.Meta["test"] != "" || strings.HasPrefix(tx.Key, "prepaid:") ||
		(strings.HasPrefix(tx.Key, "topup:") && !strings.HasPrefix(tx.Key, "topup:manual:")) {
		return nil // the statement and the top-up invoice bring these in
	}
	p, err := s.o.Partners.Partner(ctx, tx.Meta["partner"])
	if err != nil && !errors.Is(err, partners.ErrNotFound) {
		return err
	}
	// The transaction's id finds it in the program's ledger. Its Ref is an
	// invoice in the sense of that ledger, not one these entries belong to.
	e := books.Entry{Key: "partners:" + tx.ID, Date: tx.PostedAt, Description: tx.Description, Auto: true,
		Ref: "partner_tx:" + tx.ID, Meta: map[string]string{"partner": tx.Meta["partner"]}}
	if p != nil {
		e.Party = p.Name
	}
	lines := func(code func(string) string, sign int64) ([]books.Line, error) {
		var out []books.Line
		for _, x := range tx.Entries {
			c := code(codes[x.AccountID])
			if c == "" {
				return nil, fmt.Errorf("saasbooks: transaction %s uses the unknown account %q", tx.ID, codes[x.AccountID])
			}
			ln := books.Line{Account: c, Currency: x.Currency}
			if n := sign * x.Amount; n >= 0 {
				ln.Debit = n
			} else {
				ln.Credit = -n
			}
			out = append(out, ln)
		}
		return out, nil
	}
	if e.Lines, err = lines(platformCode, 1); err != nil {
		return err
	}
	if _, err := s.o.Books.Post(books.ForPlatform(ctx), e); err != nil {
		return fmt.Errorf("saasbooks: transaction %s: %w", tx.ID, err)
	}
	if p == nil || p.TenantID == "" {
		return nil
	}
	e.Party = ""
	if e.Lines, err = lines(partnerCode, -1); err != nil {
		return err
	}
	if _, err := s.o.Books.Post(books.ForTenant(ctx, p.TenantID), e); err != nil {
		return fmt.Errorf("saasbooks: transaction %s of partner %s: %w", tx.ID, p.ID, err)
	}
	return nil
}

// wallets copies the ledger of the wallets: what came in for others, what
// was sent on, refunds, fees and corrections.
func (s *Service) wallets(ctx context.Context, full bool) error {
	return s.follow(ctx, s.o.Wallets.Ledger(), "wallet:", full, s.copyWallet)
}

func walletCode(kind string) string {
	switch kind {
	case wallet.Received:
		return books.Gateways
	case wallet.Sent:
		return books.Bank
	case wallet.Owner:
		return WalletsOwed
	case wallet.Paying:
		return WalletsOnTheWay
	case wallet.Fees:
		return WalletFees
	case wallet.Adjustments:
		return WalletFixes
	}
	return ""
}

func (s *Service) copyWallet(ctx context.Context, tx *ledger.Transaction, codes map[string]string) error {
	e := books.Entry{Key: "wallet:" + tx.ID, Date: tx.PostedAt, Description: tx.Description, Auto: true, Ref: "wallet_tx:" + tx.ID}
	for _, x := range tx.Entries {
		mode, kind, owner, ok := wallet.ParseCode(codes[x.AccountID])
		c := walletCode(kind)
		if !ok || c == "" {
			return fmt.Errorf("saasbooks: transaction %s uses the unknown account %q", tx.ID, codes[x.AccountID])
		}
		if mode != payment.ModeLive {
			return nil
		}
		if owner != "" && e.Party == "" {
			e.Meta = map[string]string{"wallet": owner}
			e.Party = owner
			if s.o.WalletOwner != nil {
				e.Party = payment.Pick(s.o.WalletOwner(ctx, owner), owner)
			}
		}
		ln := books.Line{Account: c, Currency: x.Currency}
		if x.Amount >= 0 {
			ln.Debit = x.Amount
		} else {
			ln.Credit = -x.Amount
		}
		e.Lines = append(e.Lines, ln)
	}
	if _, err := s.o.Books.Post(books.ForPlatform(privacy.WithBypassTenancy(ctx)), e); err != nil {
		return fmt.Errorf("saasbooks: wallet transaction %s: %w", tx.ID, err)
	}
	return nil
}

const usd = "USD"

// ai records each finished day's AI cost. Days are the meter's. The day's
// amount is what the month cost so far less what the books have for it, so
// fractions of a cent add up instead of getting lost.
func (s *Service) ai(ctx context.Context, all bool) error {
	month, _ := s.o.AI.Month()
	now := s.o.Now().In(month.Location())
	// an hour's grace, for calls that ended around midnight
	today := now.Add(-time.Hour)
	today = time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, month.Location())
	from := month.AddDate(0, -1, 0)
	if all {
		_, n, err := s.o.AI.Uses(ctx, credits.Query{Limit: 1})
		if err != nil || n == 0 {
			return err
		}
		first, _, err := s.o.AI.Uses(ctx, credits.Query{Limit: 1, Offset: n - 1})
		if err != nil || len(first) == 0 {
			return err
		}
		at := first[0].At.In(month.Location())
		from = time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, month.Location())
	}
	for d := from; d.Before(today); d = d.AddDate(0, 0, 1) {
		key := d.Format("2006-01-02")
		if s.days[key] {
			continue
		}
		if err := s.aiDay(ctx, d, key); err != nil {
			return fmt.Errorf("saasbooks: the AI cost of %s: %w", key, err)
		}
		s.days[key] = true
	}
	return nil
}

func (s *Service) aiDay(ctx context.Context, d time.Time, key string) error {
	first := time.Date(d.Year(), d.Month(), 1, 0, 0, 0, 0, d.Location())
	end := d.AddDate(0, 0, 1)
	day, err := s.o.AI.Totals(ctx, credits.ByModel, credits.Query{From: d, To: end})
	if err != nil || len(day) == 0 {
		return err
	}
	bctx := books.ForPlatform(ctx)
	if _, err := s.o.Books.Ledger().TransactionByKey(bctx, "ai:"+key); err == nil {
		return nil
	} else if !errors.Is(err, ledger.ErrNotFound) {
		return err
	}
	totals, err := s.o.AI.Totals(ctx, credits.ByModel, credits.Query{From: first, To: end})
	if err != nil {
		return err
	}
	var nano float64
	for _, t := range totals {
		nano += float64(t.Cost)
	}
	cents := int64(math.Round(nano / 1e7))
	ref := "ai:" + first.Format("2006-01")
	have, _, err := s.o.Books.Ledger().Transactions(bctx, ledger.TxQuery{Ref: ref})
	if err != nil {
		return err
	}
	for _, tx := range have {
		for _, e := range tx.Entries {
			if e.Amount > 0 {
				cents -= e.Amount
			}
		}
	}
	if cents <= 0 {
		return nil
	}
	calls, models := 0, []string{}
	for _, t := range day {
		calls += t.Calls
		models = append(models, t.Key)
	}
	_, err = s.o.Books.Post(bctx, books.Entry{Key: "ai:" + key, Ref: ref, Date: end.Add(-time.Second), Auto: true, Party: s.o.AIProvider,
		Description: fmt.Sprintf("AI usage on %s (%d calls)", d.Format("2 Jan 2006"), calls), Note: strings.Join(models, ", "),
		Lines: []books.Line{{Account: AICost, Debit: cents, Currency: usd}, {Account: AIProvider, Credit: cents, Currency: usd}}})
	return err
}
