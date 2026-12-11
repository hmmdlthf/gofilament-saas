package treebill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/golaravel/pkg/invoice"
)

// kindMonth marks a (issuer, payer, month, currency) as closed: invoiced, or
// found to have nothing to bill. Closed months are never computed again.
const kindMonth = "tree_month"

// RunResult is what one RunDue did. Invoices counts invoices finalized by
// this run, Periods the in-advance periods it opened. Errors holds a problem
// for one issuer, payer or agreement; the others went on.
type RunResult struct {
	Invoices, Periods int
	Errors            []error
	// Skipped is true when another run held the lease, so this one did nothing.
	Skipped bool
}

func (r *RunResult) fail(err error) { r.Errors = append(r.Errors, err) }

// RunDue does the billing that is due now, for every issuer with a profile:
// it raises pending charges, issues monthly invoices for each finished month
// not yet closed, opens and invoices in-advance periods, and ends agreements
// whose date has passed. It is safe to call at any time and any number of
// times, from any number of processes: a run holds a lease (30 minutes) while
// it works, and a run that finds the lease held does nothing and returns
// Skipped. A holder that dies keeps the lease until it expires. A problem
// with one issuer, payer or agreement is in RunResult.Errors and does not
// stop the others.
func (b *Billing) RunDue(ctx context.Context) (RunResult, error) {
	var res RunResult
	owner, ok, err := b.takeLease(ctx)
	if err != nil {
		return res, err
	}
	if !ok {
		b.log.InfoContext(ctx, "treebill: run skipped: another run holds the lease")
		res.Skipped = true
		return res, nil
	}
	defer func() {
		if err := b.releaseLease(context.WithoutCancel(ctx), owner); err != nil {
			b.log.ErrorContext(ctx, "treebill: releasing the run lease", "err", err)
		}
	}()
	profiles, _, err := list[Profile](ctx, b, kindProfile, partners.Filter{}, nil, 0, 0)
	if err != nil {
		return res, err
	}
	for _, p := range profiles {
		b.runIssuer(ctx, p, &res)
	}
	b.runStandings(ctx, &res)
	return res, nil
}

func (b *Billing) runIssuer(ctx context.Context, p *Profile, res *RunResult) {
	loc, today := p.location(), b.today(p.location())
	ags, _, err := list[Agreement](ctx, b, kindAgreement, partners.Filter{K1: p.TenantID}, nil, 0, 0)
	if err != nil {
		res.fail(err)
		return
	}
	for _, a := range ags {
		if len(a.Raises) > 0 {
			if err := b.SyncRaiseCharges(ctx, a.ID); err != nil {
				res.fail(fmt.Errorf("treebill: raises of %s: %w", a.ID, err))
			}
		}
	}
	// Months first, then periods. The order does not change what overage
	// costs: overage is priced each day against the units in force that day
	// (UnitsHistory), which a renewal applying a lower only extends.
	b.runMonthly(ctx, p, loc, today, ags, res)
	for _, a := range ags {
		if a.inAdvance() { // an ended agreement still gets its current period invoiced, but never rolls
			if err := b.runPeriods(ctx, p, loc, today, a.ID, res); err != nil {
				res.fail(fmt.Errorf("treebill: periods of %s: %w", a.ID, err))
			}
		}
	}
	for _, a := range ags {
		if a.Status == StatusActive && a.End != nil && !today.Before(*a.End) {
			if err := b.markEnded(ctx, a.ID, today); err != nil {
				res.fail(fmt.Errorf("treebill: ending %s: %w", a.ID, err))
			}
		}
	}
}

func (b *Billing) markEnded(ctx context.Context, id string, today Date) error {
	a, cur, err := b.loadAgreement(ctx, id)
	if err != nil || a.Status != StatusActive || a.End == nil || today.Before(*a.End) {
		return err
	}
	a.Status = StatusEnded
	return b.saveAgreement(ctx, a, cur)
}

// ---- in-advance periods -----------------------------------------------------

// periodIndex is n where AddIntervals(a.Start, a.Interval, n) == start.
func periodIndex(a *Agreement, start Date) int {
	n := 0
	for AddIntervals(a.Start, a.Interval, n).Before(start) {
		n++
	}
	return n
}

// runPeriods invoices the agreement's current period if that is missing,
// then, while the period has ended and the next one starts before End,
// applies a pending lower, opens the next period and invoices it. A period
// is always invoiced before the next one opens, so a failure here is
// retried by the next run from the same place.
func (b *Billing) runPeriods(ctx context.Context, p *Profile, loc *time.Location, today Date, id string, res *RunResult) error {
	a, cur, err := b.loadAgreement(ctx, id)
	if err != nil {
		return err
	}
	if !a.inAdvance() {
		return nil
	}
	if a.Status != StatusActive && a.PeriodStart.IsZero() {
		return nil // an ended agreement never opens a period
	}
	if a.PeriodStart.IsZero() {
		a.PeriodStart, a.PeriodEnd = a.Start, AddIntervals(a.Start, a.Interval, 1)
		if err := b.saveAgreement(ctx, a, cur); err != nil {
			return err
		}
		cur.Version = a.Version
	}
	for !today.Before(a.PeriodStart) {
		if a.End != nil && !a.PeriodStart.Before(*a.End) {
			return nil // no period starts on or after End
		}
		_, issued, err := b.issue(ctx, a.IssuerID, a.PayerID, kindPeriod, periodRef(a), func() (*invoice.Invoice, error) { return periodInvoice(p, loc, a), nil })
		if err != nil {
			return err
		}
		if issued {
			res.Invoices++
		}
		next := a.PeriodEnd
		if today.Before(next) || (a.End != nil && !next.Before(*a.End)) {
			return nil
		}
		keep := a.Raises[:0:0]
		for _, r := range a.Raises { // a raise whose charge exists is done
			c, err := b.chargeByRef(ctx, a.IssuerID, r.Ref)
			if err != nil {
				return err
			}
			if c == nil {
				keep = append(keep, r)
			}
		}
		a.Raises = keep
		if a.PendingUnits > 0 {
			a.Units, a.PendingUnits = a.PendingUnits, 0
			a.UnitsHistory = append(a.UnitsHistory, UnitsAt{From: next, Units: a.Units})
		}
		n := periodIndex(a, a.PeriodStart)
		a.PeriodStart, a.PeriodEnd = next, AddIntervals(a.Start, a.Interval, n+2)
		if err := b.saveAgreement(ctx, a, cur); err != nil {
			return err
		}
		cur.Version = a.Version
		res.Periods++
	}
	return nil
}

func periodRef(a *Agreement) string {
	return fmt.Sprintf("treebill:period:%s:%s", a.ID, a.PeriodStart)
}

func vat(p *Profile) *invoice.Tax { return &invoice.Tax{Name: "VAT", Rate: p.VATRate} }

func label(a *Agreement) string {
	if a.Name != "" {
		return a.Name
	}
	return a.ID
}

// periodInvoice is the in-advance invoice of a's current period.
func periodInvoice(p *Profile, loc *time.Location, a *Agreement) *invoice.Invoice {
	last := a.PeriodEnd.AddDays(-1)
	l := invoice.Line{PeriodStart: a.PeriodStart.In(loc), PeriodEnd: a.PeriodEnd.In(loc), Tax: vat(p), Ref: a.ID,
		Meta: map[string]string{metaAgreement: a.ID}}
	if a.Kind == KindUnitBlock {
		l.Description = fmt.Sprintf("%s — %d units, %s – %s", label(a), a.Units, a.PeriodStart, last)
		l.Quantity, l.UnitAmount = int64(a.Units), a.UnitPrice
	} else {
		l.Description = fmt.Sprintf("%s — %s – %s", label(a), a.PeriodStart, last)
		l.Quantity, l.UnitAmount = 1, a.Amount
	}
	return &invoice.Invoice{Currency: a.Currency, Lines: []invoice.Line{l}}
}

// ---- monthly invoices -------------------------------------------------------

type pairKey struct{ payer, currency string }

func monthRef(issuer string, k pairKey, month Date) string {
	return fmt.Sprintf("treebill:%s:%s:%04d-%02d:%s", issuer, k.payer, month.Year, int(month.Month), k.currency)
}

func monthID(issuer string, k pairKey, month Date) string {
	return strings.Join([]string{issuer, k.payer, fmt.Sprintf("%04d-%02d", month.Year, int(month.Month)), k.currency}, "|")
}

func firstOfMonth(d Date) Date { return Date{d.Year, d.Month, 1} }

func nextMonth(d Date) Date { return DateOf(time.Date(d.Year, d.Month+1, 1, 0, 0, 0, 0, time.UTC)) }

func minDate(a, b Date) Date {
	if b.Before(a) {
		return b
	}
	return a
}

func maxDate(a, b Date) Date {
	if a.Before(b) {
		return b
	}
	return a
}

// runMonthly issues, per payer and currency, the invoice of every finished
// month since the pair's first agreement or charge that is not closed yet.
// Uninvoiced charges go on the first invoice issued here.
func (b *Billing) runMonthly(ctx context.Context, p *Profile, loc *time.Location, today Date, ags []*Agreement, res *RunResult) {
	charges, _, err := b.Charges(ctx, ChargeQuery{IssuerID: p.TenantID, Uninvoiced: true})
	if err != nil {
		res.fail(err)
		return
	}
	slices.Reverse(charges) // oldest first
	byAgr := map[pairKey][]*Agreement{}
	byChg := map[pairKey][]*Charge{}
	first := map[pairKey]Date{}
	see := func(k pairKey, d Date) {
		if cur, ok := first[k]; !ok || d.Before(cur) {
			first[k] = d
		}
	}
	for _, a := range ags {
		k := pairKey{a.PayerID, a.Currency}
		byAgr[k] = append(byAgr[k], a)
		see(k, a.Start)
	}
	for _, c := range charges {
		k := pairKey{c.PayerID, c.Currency}
		byChg[k] = append(byChg[k], c)
		see(k, DateOf(c.CreatedAt.In(loc)))
	}
	keys := make([]pairKey, 0, len(first))
	for k := range first {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(x, y pairKey) int {
		return strings.Compare(x.payer+"|"+x.currency, y.payer+"|"+y.currency)
	})
	for _, k := range keys {
		pending := byChg[k]
		for m := firstOfMonth(first[k]); ; m = nextMonth(m) {
			end := nextMonth(m)
			if today.Before(end) { // the month is not over
				break
			}
			if err := b.runMonth(ctx, p, loc, k, m, end, byAgr[k], &pending, res); err != nil {
				res.fail(fmt.Errorf("treebill: %s: %w", monthRef(p.TenantID, k, m), err))
				break // later months wait, so charges and order stay right
			}
		}
	}
}

type monthDoc struct {
	State string `json:"state"` // "empty" or "invoiced"
}

func (b *Billing) runMonth(ctx context.Context, p *Profile, loc *time.Location, k pairKey, from, to Date, ags []*Agreement, charges *[]*Charge, res *RunResult) error {
	id := monthID(p.TenantID, k, from)
	if _, err := b.store.Get(ctx, kindMonth, id); err == nil {
		return nil
	} else if !errors.Is(err, partners.ErrNotFound) {
		return err
	}
	ref := monthRef(p.TenantID, k, from)
	inv, issued, err := b.issue(ctx, p.TenantID, k.payer, kindMonthly, ref, func() (*invoice.Invoice, error) {
		return b.monthInvoice(ctx, p, loc, k, from, to, ags, *charges)
	})
	if err != nil {
		return err
	}
	state := "empty"
	if inv != nil {
		if inv.Status == invoice.Draft {
			return nil
		}
		// A voided monthly invoice cancels its charges: they stay marked as
		// invoiced and are not billed again.
		marked, err := b.markCharges(ctx, inv)
		if err != nil {
			return err
		}
		*charges = slices.DeleteFunc(*charges, func(c *Charge) bool { return marked[c.ID] })
		state = "invoiced"
	}
	if issued {
		res.Invoices++
	}
	body, _ := json.Marshal(monthDoc{State: state})
	d := partners.Doc{Kind: kindMonth, ID: id, K1: p.TenantID, K2: k.payer, K3: from.String(), K4: k.currency, CreatedAt: b.now(), Body: body}
	if err := b.store.Create(ctx, &d); err != nil && !errors.Is(err, partners.ErrDuplicate) {
		return err
	}
	return nil
}

// monthInvoice builds the invoice of the month [from, to) for a payer and
// currency, or nil when there is nothing to bill.
func (b *Billing) monthInvoice(ctx context.Context, p *Profile, loc *time.Location, k pairKey, from, to Date, ags []*Agreement, charges []*Charge) (*invoice.Invoice, error) {
	var lines []invoice.Line
	for _, a := range ags {
		if a.Kind == KindFixed || (a.Kind == KindUnitBlock && a.Overage != OverageBill) {
			continue
		}
		lo, hi := maxDate(from, a.Start), to
		if a.End != nil {
			hi = minDate(hi, *a.End)
		}
		if !lo.Before(hi) {
			continue
		}
		if b.meter == nil {
			return nil, invalid("no Meter is configured, and %s needs unit counts", label(a))
		}
		counts, err := b.meter.DailyUnits(ctx, k.payer, lo, hi, loc)
		if err != nil {
			return nil, err
		}
		if len(counts) != hi.Sub(lo) {
			return nil, fmt.Errorf("treebill: the meter returned %d days for %d", len(counts), hi.Sub(lo))
		}
		var qty int64
		for i, n := range counts {
			if a.Kind == KindUnitBlock { // above the units in force that day
				qty += int64(max(n-a.unitsOn(lo.AddDays(i)), 0))
			} else {
				qty += int64(n)
			}
		}
		if qty == 0 {
			continue
		}
		l := invoice.Line{Quantity: qty, UnitAmount: a.DailyRate, Tax: vat(p), PeriodStart: lo.In(loc), PeriodEnd: hi.In(loc),
			Ref: a.ID, Meta: map[string]string{metaAgreement: a.ID}}
		l.Description = label(a) + " — Overage"
		if a.Kind == KindUnitDays {
			l.Description = fmt.Sprintf("%s — Unit-days %s – %s", label(a), lo, hi.AddDays(-1))
		}
		lines = append(lines, l)
	}
	for _, c := range charges {
		lines = append(lines, invoice.Line{Description: c.Description, Quantity: 1, UnitAmount: c.Amount, Tax: vat(p),
			Ref: c.Ref, Meta: map[string]string{metaCharge: c.ID}})
	}
	if len(lines) == 0 {
		return nil, nil
	}
	return &invoice.Invoice{Currency: k.currency, Lines: lines}, nil
}
