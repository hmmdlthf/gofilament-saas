# Tree billing

`treebill` lets every account in a tree (platform, distributor, reseller, fleet) bill the accounts directly
below it. Each account that bills has a **profile** (who the invoices are from, currency, VAT, time zone,
late-payment rules). It bills a child through **agreements** (how) and one-off **charges**. `RunDue` turns them
into invoices. A child pays by bank transfer and uploads a **proof**; the issuer accepts or rejects it. Late
payers get a **standing** (warning, blocked, suspended) that your app can enforce. The `panels.TreeBilling` screens
put all of it in a panel.

Money is `int64` in minor units (15000 is 150.00). Invoices are golaravel invoices whose issuer is
`"iss_tree_" + <issuer tenant>` and whose customer id is the payer.

## Wiring

```go
b, err := treebill.New(treebill.Options{
    Store:    partners.NewSQLStore(db, d, "billing_tree_"), // its own tables
    Invoices: invoices,                                      // *invoice.Manager
    Tree:     myTree,                                        // see below
    Meter:    myMeter,                                       // nil if you only bill blocks and fixed fees
    Files:    "private",                                     // disk for proofs; default "public"
    BeforeFinalize: func(ctx context.Context, inv *invoice.Invoice) error { return nil },
})

// once a day (or hourly); overlapping runs skip (see Overlapping runs):
res, err := b.RunDue(ctx)
```

### Tree

```go
type Tree interface {
    Parent(ctx, tenant) (parent string, ok bool, err error)
    Ancestors(ctx, tenant) ([]string, error) // parent first, root last
    Party(ctx, tenant) (treebill.Party, error) // who an invoice is addressed to
}
```

An account can only bill its **direct** children (`ErrNotParent` otherwise). `Party` returns `ErrNotFound`
for an account it does not know; `treebill.ErrNotFound` is the error every lookup here returns for a missing record.

### Meter

```go
type Meter interface {
    // one count per day in [from, to): the unit-days of tenant's whole subtree, days taken in loc
    DailyUnits(ctx, tenant string, from, to treebill.Date, loc *time.Location) ([]int, error)
    // the units active now in tenant's whole subtree
    ActiveUnits(ctx, tenant string) (int, error)
}
```

Which units count is the host's choice (for example only units on end-customer accounts, not ones parked on a
reseller). `DailyUnits` must return exactly `to - from` values; any other length fails that invoice. A `Meter` is only
needed for agreements that bill from usage (`unit_days`, and a block with `OverageBill`) and for blocks that
refuse overage. Without one those fail with `ErrInvalid` and the rest of the run goes on.

## Overlapping runs

`RunDue` takes a **lease** before it works: one record in the store (kind `tree_lease`), created atomically or
taken over at its version, holding an owner and an expiry 30 minutes ahead. A run that finds the lease held and not
expired does nothing and returns `RunResult{Skipped: true}` (and logs it). The lease is released when the run ends.
So overlapping processes (two cron hosts, a manual run during the scheduled one) are safe: only one bills. The cost
is that a holder that crashes keeps the lease until it expires, which delays the next run by up to 30 minutes; the
next run after that takes the expired lease over. Every invoice also has a `Ref`, so a run repeated later does not
issue a second invoice for the same period. Call it at any time and as often as you like.

## Agreements

| Kind | Bills | When |
|---|---|---|
| `unit_days` | `DailyRate` per unit-day, from the Meter | on the monthly invoice |
| `unit_block` | `Units` at `UnitPrice` per `Interval`, in advance | at the start of each period |
| `fixed` | `Amount` per `Interval`, in advance | at the start of each period |

A block's `Overage` is `bill` (units above the block are billed per unit-day at `DailyRate`, on the monthly
invoice) or `block` (activation is refused: see `CanActivate`).

### Invoice timing

- **Monthly invoices** (usage and charges) are issued on the 1st, for the month that just ended, in the issuer's
  time zone. They carry every uninvoiced one-off charge. A month with nothing to bill is closed without an invoice.
- **Period invoices** (blocks and fixed fees) are issued at the start of the period, `Start` for the first one. The
  next period opens, and is invoiced, when today reaches its start; a lower `PendingUnits` takes effect then.
- **Catch-up:** if `RunDue` did not run for a while, the next run issues every month and period that is due, in
  order, oldest first. A failure stops that payer's later months so the order stays right; the next run retries
  from the same place.
- A raise of units mid-period is billed at once by a prorated charge (remaining days over period days, rounded
  half up) on the next monthly invoice.

### Overage is per day

Overage is counted **per day against the units in force that day**: `max(active that day - units that day, 0)`,
summed over the month. Changing units mid-month therefore changes the allowance from that day only, not for the
whole month.

### Voiding

A voided monthly invoice **cancels its charges**: they stay marked as invoiced and are not billed again. To bill
them again, add a new charge.

### No back-issuing

An agreement's `Start` may not be before the first day of the issuer's current month, in the issuer's time zone:
`CreateAgreement` refuses an older one with `ErrInvalid`. An amount for an earlier time is a one-off charge.

### Metered overlap

Two metered agreements (`unit_days`, or a block with `OverageBill`) of the same issuer and payer may not overlap in
time, because the same units would be billed twice. `CreateAgreement` refuses with `ErrInvalid`.

## Standing

A payer's own standing is the level of its worst open invoice issued through treebill, by days past the due date
and the issuer's `Rules` (warn, block and suspend days):

| Level | Meaning |
|---|---|
| `ok` | nothing overdue |
| `warning` | from `WarnDays` |
| `blocked` | from `BlockDays`; reaches the whole subtree |
| `suspended` | from `SuspendDays`; reaches the whole subtree |

- `Standing(tenant)` is the tenant's own level; `EffectiveStanding(tenant)` is the worst of its own and its
  ancestors' blocked or suspended levels (a warning stays with the account that has it). `Cause` names the account
  that sets it.
- **Proofs cap the level at a warning, only when they cover the invoice.** An invoice with pending proofs whose
  amounts add up to the full amount due counts as at most a warning while they wait for review. A proof for less
  than the full amount does not.
- `EventStandingChanged` fires when a level changes; `RunDue` also refreshes every payer. Your app decides what a
  level means (block sign-ins, refuse new units). `CanActivate(ctx, tenant, add)` checks standing and blocks that
  refuse overage and returns an `*ActivationError` (`standing` or `block_full`). `CanMove(ctx, from, to, n)` is the
  check for moving active units: a standing caused by `from` or one of its ancestors does not refuse (the units are
  already under that account), and only the blocks the units newly enter count.
- `HasOpenBilling(ctx, tenant)` is true while the tenant has an active agreement (as issuer or payer) or an open
  treebill invoice (issued or owed). Hosts use it to refuse deleting such an account.

## Payment proofs

`SubmitProof` stores a PDF, PNG or JPEG (checked by its bytes, at most 10 MB) on `Options.Files` for an open
invoice of the payer. `AcceptProof(amount)` records a `bank_transfer` payment on the invoice (once, however often it
is called); `RejectProof` needs a reason, which the payer sees. Events: `EventProofSubmitted`, `EventProofAccepted`,
`EventProofRejected`. `RecordPayment` records a payment the issuer received some other way.

## The BeforeFinalize hook

`Options.BeforeFinalize(ctx, inv)` runs on each draft invoice just before it is finalized; use it to add a note,
a purchase-order number or a last check. Return an error to **leave the draft**: nothing is issued, the error is in
`RunResult.Errors`, and the next run retries the same draft. It is not called for invoices that are already
finalized.

## Screens

```go
res := panels.TreeBilling(panel, b, panels.TreeBillingOptions{
    TenantOf:        func(c *filament.Context) (string, bool) { return c.Tenant(), c.Tenant() != "" },
    NameOf:          func(ctx context.Context, tenant string) string { return nameOf(ctx, tenant) },
    Children:        func(ctx context.Context, tenant string) ([]string, error) { return childrenOf(ctx, tenant) },
    CanIssue:        func(c *filament.Context) bool { return can(c, "billing.issue") },
    CanEditProfile:  func(c *filament.Context) bool { return can(c, "billing.profile") },
    CanPay:          func(c *filament.Context) bool { return can(c, "billing.pay") },
    NavigationGroup: "Billing",
    LinkKey:         key,              // signs the download links
    BaseURL:         "https://app.example.com",
})
panels.TreeBillingRoutes(app.Router, b, opts) // PDF and proof downloads
```

| Screen (slug) | Shows | Who |
|---|---|---|
| Billing profile (`tree-profile`) | edit the tenant's profile; shows how invoices will look | `CanEditProfile` |
| Agreements (`tree-agreements`) | agreements the tenant bills (*Issuer*) and pays (*Payer*), with a role column and filter. Create for a child, *Change units*, *End* | view: any tenant; actions and create: `CanIssue` |
| Charges (`tree-charges`) | add and list one-off charges | `CanIssue` |
| Issued invoices (`tree-issued`) | number, account, total, status, due, days overdue, a *Proof to review* badge; *Download PDF*, *View proof*, *Review proof* (accept with an amount, or reject with a reason), *Record payment* | `CanIssue` |
| Bills (`tree-bills`) | invoices the tenant must pay, with their proofs and rejection reasons; *Download PDF*; **New proof of payment** uploads a receipt (invoice, amount, reference, file) | view: any tenant; upload: `CanPay` |
| Usage (`tree-usage`) | the last 60 days of unit-days of the tenant's subtree as a table only (gofilament cannot put a chart inside a resource page, and a dashboard widget would show to every user of the host panel) | any tenant |

Rules the screens enforce on the server, whatever the request says:

- Accept, reject and record-payment only work on invoices whose issuer is the current tenant, and only with `CanIssue`.
- A proof is only uploaded for an invoice whose payer is the current tenant, and only with `CanPay`.
- Agreements and charges are only created for accounts `Children` returns for the tenant.
- Every row action reloads the record and re-checks its issuer or payer against `TenantOf`; ids in the request are never trusted.
- A nil permission function denies.
- Days overdue (Issued and Bills) count today and the due date in the issuer's time zone (`Billing.ZoneFor` of the
  invoice's issuer), as standing does.
- Usage days use the time zone of the nearest billing profile: the tenant's own, then its ancestors' (`Billing.ZoneFor`), else UTC.
- Money is shown with the invoice currency and two decimals, and typed in major units (`150.00` is 15000).

`TreeBillingRoutes` mounts `GET <RoutePrefix>/invoice` (the PDF, or the printable page when the invoice manager has
no PDF renderer) and `GET <RoutePrefix>/proof`. Links are signed with `LinkKey`, expire after an hour and are only
given out for rows of the user's own tenant. The signature covers `treebill|<kind>|<id>|<exp>`. Both downloads are
served with `Content-Security-Policy: sandbox` and `X-Content-Type-Options: nosniff`; an invoice that cannot be
rendered answers 404. Without a `LinkKey` the download actions are hidden.

### Translations

Labels are plain English strings, like the other panels; the host app translates them (for example with its
translations map). Sentences built from parts are translated whole: the screens look up a **format string** through
the request's translator (`ctx.Trans`) and fill it with `fmt.Sprintf`, so a translation can order the parts. Add these
keys, keeping the verbs (`%s`, `%d`) in the order the source gives them:

- `%s per unit-day`, `%d units at %s per unit, %s`, `monthly`, `yearly`, `; %d from the next period`,
  `; extra units %s per unit-day`, `; no extra units`, `%s, %s` (an agreement's Terms)
- `that is more than the %s due` (an amount above what is due)
- `%s · %s due` (an open bill in the proof form), `%s: %s` (a proof in Bills), `VAT number: %s` (the profile preview)

A key with no translation is shown as written.
