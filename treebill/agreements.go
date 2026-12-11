package treebill

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/golaravel/pkg/invoice"
)

func validInterval(iv Interval) bool { return iv == IntervalMonthly || iv == IntervalYearly }

// validate checks an agreement's fields against its kind.
func (a *Agreement) validate() error {
	switch a.Kind {
	case KindUnitDays:
		if a.DailyRate <= 0 {
			return invalid("a unit_days agreement needs a daily rate")
		}
	case KindUnitBlock:
		if a.Units <= 0 || a.UnitPrice < 0 {
			return invalid("a unit_block agreement needs units and a unit price")
		}
		if !validInterval(a.Interval) {
			return invalid("a unit_block agreement needs an interval")
		}
		switch a.Overage {
		case OverageBill:
			if a.DailyRate <= 0 {
				return invalid("billing overage needs a daily rate")
			}
		case OverageBlock:
		default:
			return invalid("a unit_block agreement needs an overage mode")
		}
	case KindFixed:
		if a.Amount <= 0 || !validInterval(a.Interval) {
			return invalid("a fixed agreement needs an amount and an interval")
		}
	default:
		return invalid("unknown agreement kind %q", a.Kind)
	}
	return nil
}

func (a *Agreement) setVersion(v int) { a.Version = v }

func (a *Agreement) inAdvance() bool { return a.Kind == KindUnitBlock || a.Kind == KindFixed }

func (a *Agreement) doc(version int, created time.Time) partners.Doc {
	body, _ := json.Marshal(a)
	return partners.Doc{Kind: kindAgreement, ID: a.ID, Version: version, K1: a.IssuerID, K2: a.PayerID, K3: a.Status,
		Search: strings.ToLower(a.Name + " " + a.IssuerID + " " + a.PayerID), CreatedAt: created, Body: body}
}

// CreateAgreement opens an agreement of the issuer with its child. The
// currency is the issuer profile's. In-advance kinds (unit_block, fixed) get
// their first period at once: Start up to one Interval later.
func (b *Billing) CreateAgreement(ctx context.Context, a Agreement) (*Agreement, error) {
	if err := b.requireParent(ctx, a.IssuerID, a.PayerID); err != nil {
		return nil, err
	}
	prof, err := b.Profile(ctx, a.IssuerID)
	if err != nil {
		return nil, err
	}
	if err := a.validate(); err != nil {
		return nil, err
	}
	if a.Start.IsZero() {
		a.Start = b.today(prof.location())
	}
	if a.End != nil && !a.Start.Before(*a.End) {
		return nil, invalid("the agreement must end after it starts")
	}
	if a.End != nil {
		end := *a.End
		a.End = &end
	}
	a.ID, a.Name, a.Currency, a.Status, a.PendingUnits, a.Version = invoice.NewID("agr"), strings.TrimSpace(a.Name), prof.Currency, StatusActive, 0, 0
	a.PeriodStart, a.PeriodEnd = Date{}, Date{}
	if a.inAdvance() {
		a.PeriodStart, a.PeriodEnd = a.Start, AddIntervals(a.Start, a.Interval, 1)
	}
	d := a.doc(0, b.now())
	if err := b.store.Create(ctx, &d); err != nil {
		return nil, err
	}
	return &a, nil
}

func (b *Billing) loadAgreement(ctx context.Context, id string) (*Agreement, *partners.Doc, error) {
	var a Agreement
	d, err := b.get(ctx, kindAgreement, id, &a)
	if err != nil {
		return nil, nil, err
	}
	a.Version = d.Version
	return &a, d, nil
}

func (b *Billing) saveAgreement(ctx context.Context, a *Agreement, cur *partners.Doc) error {
	d := a.doc(cur.Version, cur.CreatedAt)
	if err := b.store.Update(ctx, &d); err != nil {
		return err
	}
	a.Version = d.Version
	return nil
}

// Agreement returns an agreement by id.
func (b *Billing) Agreement(ctx context.Context, id string) (*Agreement, error) {
	a, _, err := b.loadAgreement(ctx, id)
	return a, err
}

// Agreements lists agreements, newest first, and the number that match.
func (b *Billing) Agreements(ctx context.Context, q AgreementQuery) ([]*Agreement, int, error) {
	return list[Agreement](ctx, b, kindAgreement, partners.Filter{K1: q.IssuerID, K2: q.PayerID, K3: q.Status}, nil, q.Offset, q.Limit)
}

// issuerLocation is the time zone of the issuer's profile.
func (b *Billing) issuerLocation(ctx context.Context, issuer string) (*time.Location, error) {
	p, err := b.Profile(ctx, issuer)
	if err != nil {
		return nil, err
	}
	return p.location(), nil
}

// ChangeUnits sets a unit_block agreement's units. A raise applies at once
// and charges the extra units for the rest of the current period (remaining
// days over period days, rounded half up), unless the agreement has not
// started yet, when it only updates Units. A lower is kept as PendingUnits
// and takes effect at the next period. Asking for the current units
// withdraws a pending lower. by is who asked, for the log.
func (b *Billing) ChangeUnits(ctx context.Context, id string, units int, by string) (*Agreement, error) {
	a, cur, err := b.loadAgreement(ctx, id)
	if err != nil {
		return nil, err
	}
	if a.Kind != KindUnitBlock || a.Status != StatusActive {
		return nil, invalid("units can only change on an active unit_block agreement")
	}
	if units <= 0 {
		return nil, invalid("units must be positive")
	}
	loc, err := b.issuerLocation(ctx, a.IssuerID)
	if err != nil {
		return nil, err
	}
	was := a.Units
	switch {
	case units < a.Units:
		a.PendingUnits = units
	case units == a.Units:
		a.PendingUnits = 0
	default:
		today := b.today(loc)
		if !today.Before(a.Start) { // started: charge the rest of the period
			if err := b.chargeRaise(ctx, a, units, today); err != nil {
				return nil, err
			}
		}
		a.Units, a.PendingUnits = units, 0
	}
	if err := b.saveAgreement(ctx, a, cur); err != nil {
		return nil, err
	}
	b.log.InfoContext(ctx, "treebill: units changed", "agreement", a.ID, "from", was, "to", units, "by", by)
	return a, nil
}

// chargeRaise adds the prorated charge for raising a to units. It runs
// before the agreement is saved, and its Ref makes a retry harmless. A second
// raise on the same day gets its own Ref, so it is not mistaken for the first.
func (b *Billing) chargeRaise(ctx context.Context, a *Agreement, units int, today Date) error {
	periodDays := a.PeriodEnd.Sub(a.PeriodStart)
	remaining := max(a.PeriodEnd.Sub(today), 0)
	if periodDays <= 0 || remaining == 0 {
		return nil
	}
	extra := int64(units - a.Units)
	amount := (extra*a.UnitPrice*int64(remaining)*2 + int64(periodDays)) / (2 * int64(periodDays))
	if amount <= 0 {
		return nil
	}
	desc := fmt.Sprintf("%s: %d to %d units, %d of %d days", a.Name, a.Units, units, remaining, periodDays)
	ref := fmt.Sprintf("agreement:%s:raise:%s", a.ID, today)
	for {
		c, err := b.AddCharge(ctx, Charge{IssuerID: a.IssuerID, PayerID: a.PayerID, Description: desc, Amount: amount, Ref: ref})
		if err != nil {
			return err
		}
		if c.Description == desc {
			return nil
		}
		ref += "+" // taken by another raise of the day
	}
}

// EndAgreement sets the date an agreement ends. It becomes "ended" at once
// when that date is today or past; a later date keeps it active until then.
// The date cannot be before the agreement starts.
func (b *Billing) EndAgreement(ctx context.Context, id string, at Date, by string) (*Agreement, error) {
	a, cur, err := b.loadAgreement(ctx, id)
	if err != nil {
		return nil, err
	}
	if a.Status != StatusActive {
		return nil, invalid("the agreement has ended")
	}
	if at.Before(a.Start) {
		return nil, invalid("the agreement cannot end before it starts")
	}
	loc, err := b.issuerLocation(ctx, a.IssuerID)
	if err != nil {
		return nil, err
	}
	a.End = &at
	if !b.today(loc).Before(at) {
		a.Status = StatusEnded
	}
	if err := b.saveAgreement(ctx, a, cur); err != nil {
		return nil, err
	}
	b.log.InfoContext(ctx, "treebill: agreement ended", "agreement", a.ID, "at", at.String(), "by", by)
	return a, nil
}
