# Partner programs (`partners`, `panels`)

Partner programs on top of the billing core: **distributors**, **resellers** and **agents** (referral partners). This phase covers:

- **the lifecycle every partner goes through:** applications, review, onboarding, agreements and tiers;
- **the agent program:** referral links, attribution, commissions with a hold period and clawback, manual payouts and statements.

Resellers and distributors can already apply, be approved, sign agreements and move between tiers. What they sell and how they are billed comes in the next phases.

Money is recorded in golaravel's double-entry ledger (`pkg/ledger`). Commissions come from paid `saas` invoices.

---

## 1. Wiring

```go
store, _ := partners.NewSQLStore(db, database.Postgres) // or MySQL, SQLite
_ = store.Migrate(ctx)

m, _ := partners.New(partners.Options{
	Store:   store,
	Config:  partners.Config{Agents: true, Resellers: true}, // kinds the app supports; others aren't mounted
	Billing: billing,                                        // the saas.Billing whose paid invoices earn commission
	Ledger:  ledger.New(ledger.Options{Store: ledgerStore}),
	Events:  ev,                                             // the dispatcher billing uses
	BaseURL: "https://app.example.com",
	// create the partner org's tenant (and its first user) on approval
	ProvisionTenant: func(ctx context.Context, p *partners.Partner) (string, error) { return createOrg(ctx, p) },
	// optional: keep a copy (a PDF) of every accepted agreement
	Archive: func(ctx context.Context, a *partners.Acceptance) (string, error) { return savePDF(ctx, a) },
})
m.Routes(app.Router)            // /r/:code and the public application form
app.Router.Use(m.TrackReferrals) // ?ref=CODE on any page sets the cookie

panels.PartnersAdmin(central, m) // super admin screens
panels.Agent(partnerPanel, m)    // the partner org's own panel (a tenant panel)

// every few minutes, next to billing.RunDue:
m.RunDue(ctx) // approves commissions whose hold ended, runs the tier review when due
```

At signup, once the customer's tenant exists:

```go
// a code typed in the form ("referral_code") wins over the cookie
if _, err := m.AttributeHTTP(ctx, r, tenantID, ownerEmail); err != nil && !errors.Is(err, partners.ErrNotFound) {
	log.Info("referral not attributed", "error", err) // self-referral, expired click, paused program ...
}
```

Mail is sent from events, the same way as the rest of the app. The module fires events and the app's listeners send the emails:

| Event | When |
|---|---|
| `partners.invited` | staff invited someone (`Event.Link` is the application link) |
| `partners.partner.<status>` | applied, under_review, rejected, onboarding (approved), active, suspended, terminated |
| `partners.agreement.accepted` | a partner accepted an agreement version |
| `partners.tier.changed`, `partners.tier.warning` | a tier changed, or the partner missed its criteria at a review |
| `partners.attribution.created` / `.ended` / `.refused` | a customer was attributed, moved, or refused (self-referral, already attributed) |
| `partners.commission.created` / `.approved` / `.reversed` | a commission was earned, approved, or partly taken back |
| `partners.payout.recorded` | staff recorded a payout |

---

## 2. Applications

- **How partners join** is set per kind in *Program settings*:
  - invitation only (the default);
  - open sign-up through `/partners/apply/{kind}`;
  - or both.
- **Invitations** (`Invite`, or the *Invitations* screen) make a link with a token. The application form fills in the invited email.
- **The form** asks for the company, contact, email, phone, country, website and tax ID, plus extra fields per kind (*Program settings → Extra application fields*). It also accepts JSON (`POST /partners/apply/agent` with `Content-Type: application/json`).
- **The review queue** (*Applications*) shows:
  - the applicant's answers;
  - possible duplicates: the same email domain (free mail domains ignored), tax ID or payout account as an existing partner.
- **Staff actions:** *Start review*, *Approve* (pick the starting tier and, for agents, the program) or *Reject* (a reason is required).
- **After a rejection** the same email can apply again after *reapply days* (default 30).
- **Statuses:** `applied → under_review → onboarding → active`, or `rejected`. Later a partner can be `suspended` (and reactivated) or `terminated`.

## 3. Onboarding

After approval the partner works through a checklist. *Program settings → Onboarding steps* overrides the default steps per kind:

| Step | Done when |
|---|---|
| `agreement` | every current agreement is accepted (automatic) |
| `profile` | company name, email, country and address are filled in (plus the tax ID for resellers and distributors) (automatic) |
| `payout_account` | the linked golaravel payout account is `active`. For manual bank details, staff mark the step done. |
| `billing`, `gateway`, `training` | staff mark them done |
| `first_customer` | the partner has a customer (automatic) |

When every required step is done, the partner becomes `active`. Only active partners take new referrals. Payouts need the payout account step.

## 4. Agreements

- **Versions.** Each kind has its documents (`key`: `partner` is the one needed for onboarding; add `dpa`, `brand` ... as you like). Publishing makes a new version, and versions are never edited.
- **Variables** in the Markdown text:
  - `{{partner.name}}`, `{{partner.kind}}`;
  - `{{tier.name}}`, `{{tier.discount}}`;
  - `{{commission.rate}}` (the rate the agent actually earns);
  - `{{payment_terms}}`, `{{date}}`;
  - extra variables set on the version.
- **Custom terms.**
  - A version can be for one partner. It then replaces the kind's version for that partner.
  - A version can also be for one tier.
  - A partner's own *agreement variables* (e.g. `commission.rate → 30%`) override the defaults.
- **Required versions with a deadline.** Partners who accepted an earlier version must accept this one too. After the deadline they are restricted (no new referrals or orders) until they accept. A version that isn't required doesn't ask partners who already accepted that document again.
- **The acceptance record** (clickwrap) keeps:
  - the text exactly as rendered for the partner, and its SHA-256 (`Acceptance.Verify()` checks it);
  - the user, time, IP address and user agent;
  - the path of a stored copy, when `Options.Archive` is set.
  
  Records are never deleted. Staff can countersign.

## 5. Tiers

- **Benefits:**
  - commission rate (for agents);
  - discount (for resellers);
  - credit limit and payment terms;
  - free deal registrations, support level, badge.
- **Criteria**, all of them or any one:

  | Metric | Measures |
  |---|---|
  | `revenue_12m` | paid revenue of the partner's customers over 12 months, in a currency. Test-mode payments don't count. |
  | `new_revenue_quarter` | paid revenue from customers won in the last 3 months |
  | `active_customers` | customers with a live subscription |
  | `new_customers` | customers won in the last 3 months |
  | `certified` | the training step is done |
  | `months_in_program` | whole months since activation |

- **The review** runs monthly or quarterly from `RunDue`, or on demand (*Review tier*):
  - upgrades apply at once;
  - missing the current tier's criteria is a warning, and *downgrade after* misses in a row (default 2) downgrades;
  - changes apply to invoices issued from then on and are never back-dated: commissions already earned keep their rate.
- **A pin** keeps a partner on a tier, with a reason and an optional end date. When the end date passes, the next review evaluates the partner again.
- **Progress** (`Progress`, the *Next tier* widget) shows the partner, for example "USD 8,200.00 of USD 10,000.00" or "3 of 5".

## 6. Agents

### Links and attribution

- **Codes.** Each agent gets a code on approval and can add more (*Referral links*). The link is `/r/{code}`, and `?ref={code}` works on any page once `TrackReferrals` is installed.
- **The cookie** (`partner_ref`) keeps the code and the click time for the program's attribution window (default 60 days). By default the last click wins; with first touch, the first click is kept.
- **At signup** the attribution is fixed:
  - **Refused:** inactive codes or partners, paused programs, clicks older than the window, and self-referrals (the partner's own tenant or email).
  - **Flagged:** customers sharing the partner's email domain (free domains ignored). Their commissions are not approved automatically: staff approve or void them.
- **One partner of record per customer.** A customer that already has a partner keeps it, except that a reseller replaces an agent (logged). An agent can't take a reseller's customer.
- **Terminating a partner** ends its attributions.

### Commissions

- **Programs** hold the rules, the attribution window, the hold period (default 30 days) and the smallest payout per currency. The default program applies to agents that have none.
- **Rules** are a percent (blank uses the tier's rate) or a flat amount in a currency. Each earns:
  - on the first payment;
  - recurring for N months from the first commission;
  - or for the customer's lifetime.

  A rule can be limited to a plan and/or a tier, and the most specific matching rule wins.
- **Each paid invoice** of an attributed customer earns one commission:
  - it is on the paid amount before tax;
  - it starts `pending` until its hold ends, when `RunDue` approves it;
  - replayed events earn nothing more.
- **Refunds and credit notes** take back their share:
  - during the hold, the pending amount goes down, and the commission is voided at zero;
  - after approval it is a clawback on the payable balance, which may go negative and is carried forward. Nothing is clawed back below zero.

  Staff can also approve early, void, or claw back an amount (a chargeback, say). If your app both refunds a payment and issues a credit note for it, the same money is taken back twice: do one or the other.

### Ledger

| Account (platform scope) | Type | Holds |
|---|---|---|
| `partners:commission_expense` | expense | every commission, less reversals |
| `partner:{id}:pending` | liability | commissions in their hold |
| `partner:{id}:payable` | liability | approved commissions, less clawbacks and payouts |
| `partners:payout_cash` | asset | money paid out |

- Every posting has a key derived from the commission, so `RepairLedger` can repost after a failure without doubling anything.
- `Balances` reads a partner's pending and payable balances.
- `Statement` gives the payable account's lines with opening and closing balances, for a period.

### Payouts (manual)

- **Recording.** Staff record a payout (*Partners → Record payout*) after paying by bank transfer, cheque or another method. It comes off the payable balance.
- **Checks.** A payout needs the payout account step done and can't be more than the balance.
- **What's due.** `DuePayouts` lists partners at or over their program's threshold.
- **Automated payouts** through Stripe Connect and PayPal Payouts come in a later phase. They will use golaravel's payout drivers.

---

## 7. Screens

**Super admin** (`panels.PartnersAdmin`), group *Partners*:

| Screen | What it does |
|---|---|
| Applications | the review queue (a badge counts waiting applications): answers, duplicates, review, approve, reject |
| Partners | profile, checklist, tier and pin, balances, history. Actions: mark a step, pin or unpin a tier, review the tier, record a payout, suspend, reactivate, terminate. |
| Invitations | invite by email; copy the link |
| Tiers | benefits and criteria |
| Agreements | publish versions (Markdown, per kind, partner or tier, required with a deadline) |
| Acceptances | the records, with an integrity check, and countersigning |
| Commission programs | rules, window, hold, payout threshold (agents only) |
| Commissions | filter by status; approve, void, claw back |
| Partner payouts | every manual payout |
| Program settings | join mode and pause per kind, reapply days, tier review, downgrade after, extra application fields, onboarding steps |

A dashboard widget shows:

- waiting applications;
- active and onboarding partners;
- commissions on hold;
- payouts due.

**The partner's own panel** (`panels.Agent`): a tenant panel whose tenant is the partner org (`Partner.TenantID`), or set `AgentOptions.PartnerOf`. Each screen shows only that partner's records:

| Screen | What it does |
|---|---|
| My program | status, tier, what to do next, the onboarding checklist; edit the company profile |
| Agreements | read the version rendered for them; accept it (recorded with the user, IP and browser) |
| Referral links | share links, clicks and sign-ups; add a code; turn one off (agents) |
| Customers | referred customers with a masked name ("A*** L***"), plan and status; never their details |
| Commissions, Payouts, Statement | their money: owed, on hold, paid |

Widgets: what they are owed, what's on hold, customers and tier, and progress to the next tier.

---

## 8. Storage

`partners.Store` keeps every record as a JSON document with a few indexed lookup columns, in one table (`partner_docs`, with an optional prefix) on SQLite, MySQL or Postgres (`NewSQLStore`). `NewMemoryStore` is for tests. Updates are optimistic (a version per record), and every manager method retries on conflicts.

## 9. Not in this phase

Each of these is either for the app to do or comes in a later phase:

- **Emails:** send them from the events.
- **PDF copies** of agreements and statements: use `Options.Archive` and `Statement`.
- **Document uploads** on the application form.
- **EU VAT number (VIES) validation.**
- **Reseller ordering and margin, consolidated partner invoices, credit limits:** phases 3 and 4.
- **Partner transfers and delegated access:** phase 5.
- **Automated payouts:** phase 6.
- **White-label:** phase 7.
