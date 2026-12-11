// Package treebill lets each account in a tree (platform, distributor,
// reseller, fleet) bill the accounts directly below it: issuer profiles,
// agreements that say how a child is billed, and one-off charges.
package treebill

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Errors.
var (
	// ErrNoProfile: the issuing account has no billing profile yet.
	ErrNoProfile = errors.New("treebill: no billing profile")
	// ErrNotParent: the issuer is not the payer's direct parent.
	ErrNotParent = errors.New("treebill: the issuer is not the payer's parent")
	// ErrInvalid: the input is not acceptable.
	ErrInvalid = errors.New("treebill: invalid")
	// ErrCurrencyLocked: the currency cannot change while agreements are active.
	ErrCurrencyLocked = errors.New("treebill: currency is locked by active agreements")
	// ErrNotFound: no such record.
	ErrNotFound = errors.New("treebill: not found")
)

// Interval is how often an in-advance agreement renews.
type Interval string

// Intervals.
const (
	IntervalMonthly Interval = "monthly"
	IntervalYearly  Interval = "yearly"
)

// Kind is how an agreement bills.
type Kind string

// Kinds.
const (
	KindUnitDays  Kind = "unit_days"
	KindUnitBlock Kind = "unit_block"
	KindFixed     Kind = "fixed"
)

// Overage says what happens above a block's units.
type Overage string

// Overage modes.
const (
	OverageBill  Overage = "bill"
	OverageBlock Overage = "block"
)

// Agreement statuses.
const (
	StatusActive = "active"
	StatusEnded  = "ended"
)

// Date is a civil date, with no time zone of its own.
type Date struct {
	Year  int
	Month time.Month
	Day   int
}

// DateOf returns the date t falls on in t's own location.
func DateOf(t time.Time) Date {
	y, m, d := t.Date()
	return Date{y, m, d}
}

// In returns midnight of the date in loc.
func (d Date) In(loc *time.Location) time.Time {
	return time.Date(d.Year, d.Month, d.Day, 0, 0, 0, 0, loc)
}

func (d Date) utc() time.Time { return d.In(time.UTC) }

// AddDays returns the date n days later (earlier if negative).
func (d Date) AddDays(n int) Date { return DateOf(d.utc().AddDate(0, 0, n)) }

// Sub returns the number of days from o to d.
func (d Date) Sub(o Date) int { return int(d.utc().Sub(o.utc()) / (24 * time.Hour)) }

// IsZero reports whether d is unset.
func (d Date) IsZero() bool { return d == Date{} }

// Before reports whether d is earlier than o.
func (d Date) Before(o Date) bool { return d.utc().Before(o.utc()) }

// String returns "2026-12-11".
func (d Date) String() string { return fmt.Sprintf("%04d-%02d-%02d", d.Year, int(d.Month), d.Day) }

// AddIntervals returns start plus n intervals. Months are counted from start
// and clamp to the month's end, so Jan 31 gives Feb 28, then Mar 31.
func AddIntervals(start Date, iv Interval, n int) Date {
	months := n
	if iv == IntervalYearly {
		months = 12 * n
	}
	idx := start.Year*12 + int(start.Month) - 1 + months
	y, m := idx/12, time.Month(idx%12+1)
	last := time.Date(y, m+1, 0, 0, 0, 0, 0, time.UTC).Day()
	return Date{y, m, min(start.Day, last)}
}

// BankAccount is where an issuer is paid.
type BankAccount struct{ Bank, AccountName, IBAN, SWIFT string }

// Rules are the standing rules for a payer, in days after an invoice's due date.
type Rules struct{ WarnDays, BlockDays, SuspendDays int }

// Profile is an issuing account's billing settings.
type Profile struct {
	TenantID, Name, Address, Country, Currency, VATNumber, TimeZone, InvoicePrefix string
	VATRate, PaymentTermsDays                                                      int // VATRate in basis points
	Bank                                                                           BankAccount
	Rules                                                                          Rules
	Version                                                                        int
}

// Agreement says how an issuer bills one payer.
type Agreement struct {
	ID, IssuerID, PayerID, Name string
	Kind                        Kind
	Currency                    string // copied from the issuer's profile at creation
	DailyRate                   int64  // unit_days: price per unit-day; unit_block with OverageBill: overage price per unit-day
	Units                       int    // unit_block
	UnitPrice                   int64  // unit_block: price per unit per Interval
	Amount                      int64  // fixed: fee per Interval
	Interval                    Interval
	Overage                     Overage
	Start                       Date
	End                         *Date     // nil: runs until ended
	PendingUnits                int       // unit_block: a lower takes effect at the next period
	Raises                      []Raise   // unit_block: units raised mid-period, each billed by one charge
	UnitsHistory                []UnitsAt // unit_block: the units in force from each date, oldest first; overage is priced per day against it
	Status                      string
	PeriodStart, PeriodEnd      Date // unit_block, fixed: the current in-advance period [start, end)
	Version                     int
}

// UnitsAt is the units a unit_block agreement has from a date on.
type UnitsAt struct {
	From  Date
	Units int
}

// Raise records one mid-period raise of units. Its charge has Ref as its Ref,
// so it is made exactly once however often it is synced.
type Raise struct {
	Ref         string
	Date        Date
	From, To    int
	Amount      int64
	Description string
}

// Charge is a one-off amount an issuer bills a payer.
type Charge struct {
	ID, IssuerID, PayerID, Description, Currency, Ref, InvoiceID string // Ref is unique per issuer; InvoiceID is set once invoiced
	Amount                                                       int64
	CreatedAt                                                    time.Time
}

// AgreementQuery filters Agreements. Empty fields match anything; Limit 0 is no limit.
type AgreementQuery struct {
	IssuerID, PayerID, Status string
	Offset, Limit             int
}

// ChargeQuery filters Charges. Empty fields match anything; Limit 0 is no limit.
type ChargeQuery struct {
	IssuerID, PayerID string
	Uninvoiced        bool
	Offset, Limit     int
}

// Party is who an invoice is addressed to.
type Party struct{ Name, Address, TaxID, Country, Email string }

// Tree is the account tree.
type Tree interface {
	Parent(ctx context.Context, tenant string) (parent string, ok bool, err error)
	Ancestors(ctx context.Context, tenant string) ([]string, error) // parent first, root last
	Party(ctx context.Context, tenant string) (Party, error)        // who an invoice is addressed to; ErrNotFound if unknown
}

// Meter counts what a subtree uses.
type Meter interface {
	// DailyUnits returns one count per day in [from, to): the unit-days of tenant's whole subtree, days taken in loc.
	DailyUnits(ctx context.Context, tenant string, from, to Date, loc *time.Location) ([]int, error)
	// ActiveUnits counts the units active now in tenant's whole subtree.
	ActiveUnits(ctx context.Context, tenant string) (int, error)
}
