# Partner programs (`partners`, `panels`)

See it working in the [live demo](../demo/README.md).

Partner programs on top of the billing core: **distributors**, **resellers** and **agents** (referral partners). It covers:

- **the lifecycle every partner goes through:** applications, review, onboarding, agreements and tiers;
- **the agent program:** referral links, attribution, commissions with a hold period and clawback, manual payouts and statements;
- **resellers where the platform bills** (`platform_bills`): customer invitations and consent, customers the reseller creates, ordering for customers, and margin by tier;
- **resellers who bill their own customers** (`partner_bills`) **and distributors:**
  - price lists and partner cost;
  - monthly consolidated statements, credit limits, and suspension when a statement is overdue;
  - moving customers to direct billing;
  - the reseller's own prices, invoices and payment gateway;
- **changing partner:** transfers with the customer's consent, disputes, and effective dates;
- **delegated admin access:** a partner works in its customer's panel with an approved role, for a limited time;
- **white-label:** partners show their own brand to their customers, on their own domain, in emails and on their invoices.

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
	// let resellers create customers: make the tenant and its first user
	ProvisionCustomer: func(ctx context.Context, p *partners.Partner, c partners.NewCustomer) (string, error) { return createTenant(ctx, c) },
	// the link in a reseller's invitation: the customer's "Your partner" page
	CustomerURL: func(i *partners.CustomerInvite) string { return base + "/app/billing-partner" },
	// signs the pay links of partner-billed resellers' invoices to their customers,
	// and the links where partners save a card
	LinkKey: []byte(appKey),
	// optional: how custom domains are checked (default: the system DNS resolver)
	LookupTXT: net.DefaultResolver.LookupTXT,
	// serve partners' verified domains on your hosting: Goplesk aliases with the app's domain token
	Domains:      partners.GopleskDomains{BaseURL: "https://cp.example.com:8443", App: "saas", Token: os.Getenv("GOPLESK_DOMAIN_TOKEN")},
	DomainTarget: "app.example.com", // what partners point a CNAME at (default: BaseURL's host)
	BrandDisk:    "public",          // the golaravel storage disk brand images are uploaded to
	// the roles of the customers' panel partners may ask for
	AccessRoles: map[string]string{"support": "Support", "billing": "Billing admin"},
	// optional: tax on the platform's statements to a partner
	StatementTax: func(ctx context.Context, buyer *partners.Partner) *invoice.Tax { return vatFor(buyer.Country) },
	// optional: tax on a reseller's invoice to its customer (default: the reseller's own Partner.Tax)
	CustomerTax: func(ctx context.Context, p *partners.Partner, c *saas.Customer) *invoice.Tax { return p.Tax },
	// optional: keep a copy (a PDF) of every accepted agreement
	Archive: func(ctx context.Context, a *partners.Acceptance) (string, error) { return savePDF(ctx, a) },
})
m.Routes(app.Router)            // /r/:code and the public application form
app.Router.Use(m.TrackReferrals) // ?ref=CODE on any page sets the cookie

panels.PartnersAdmin(central, m)   // super admin screens
panels.Agent(agentPanel, m)        // an agent org's own panel (a tenant panel)
panels.Reseller(resellerPanel, m)  // a reseller org's own panel
panels.CustomerPartner(appPanel, m) // "Your partner" in the customers' panel: accept or decline resellers
panels.Distributor(distPanel, m)   // a distributor org's own panel

// delegated access: partners open the customers' panel (which needs Roles and Sessions)
open := panels.DelegatedAccess(appPanel, m, panels.DelegatedAccessOptions{ReturnURL: "/reseller"})
panels.Reseller(resellerPanel, m, panels.AgentOptions{OpenCustomer: open})

// white-label: partners' brands on the customers' panel and on their own panels
panels.WhiteLabel(appPanel, m)
panels.WhiteLabel(resellerPanel, m, panels.WhiteLabelOptions{Partners: true})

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
| `partners.payout.updated` | a sent payout changed status: paid, failed, canceled, returned (`Event.Payout`) |
| `partners.payout_account.ready` | a partner's payout account became active |
| `partners.customer.invited` / `.accepted` / `.declined` | a reseller invited a customer (`Event.Link` is the customer's page), and the answer |
| `partners.order` | a reseller ordered, changed, canceled or resumed a customer's subscription (`Event.Reason` says which) |
| `partners.statement.issued` / `.paid` | a partner's monthly statement was issued (`Event.Link` is the pay link of a platform statement), or paid |
| `partners.customer.invoiced` | a partner-billed reseller invoiced its customer (`Event.Link` is the customer's pay link) |
| `partners.card.saved` | a partner saved a card for its statements |
| `partners.statement.charge_failed` | charging a statement to the partner's card failed (`Event.Reason`) |
| `partners.prepaid.topped_up` | a prepaid partner's balance was topped up |
| `partners.transfer.requested` / `.scheduled` / `.disputed` / `.completed` / `.declined` / `.canceled` | a change of partner (`Event.Transfer`) |
| `partners.access.requested` / `.approved` / `.ended` | delegated access asked for, approved, or ended (declined, revoked or expired) (`Event.Access`) |
| `partners.brand.updated` / `.domain_verified` | a partner changed its brand, or its custom domain was verified |
| `partners.customers.at_risk` | a partner suspended for an overdue statement is still suspended after the customer grace period: move its customers (`MoveToDirect`) |

---

## 2. Applications

- **How partners join** is set per kind in *Program settings*:
  - invitation only (the default);
  - open sign-up through `/partners/apply/{kind}`;
  - or both.
- **Invitations** (`InviteWith`, or the *Invitations* screen) make a link with a token. An invitation can carry an
  **offer** (`Offer`): a starting tier, fixed rates or tier terms, a reseller's billing mode, an agent's program, and a
  personal note. `OfferText` says it in words ("You'd earn 40% of setup fees and 20% of monthly fees ..."). The
  *Invitations* screen shows each one's state (`InviteState`: sent, applied, approved, rejected, expired, canceled),
  and can *Resend* it (a new expiry, `Sends` counts) or *Cancel* it.
- **The application page** shows the offer and note, what happens next, and fixes the email to the invited one.
  `Options.RenderApply` renders it in the app's own look from an `ApplyPage`; the form posts back to the same address.
- **The form** asks for the company, contact, email, phone, country, website and tax ID, plus extra fields per kind (*Program settings → Extra application fields*). It also accepts JSON (`POST /partners/apply/agent` with `Content-Type: application/json`).
- **The review queue** (*Applications*) lists the oldest first, with how long each has waited, and shows:
  - the applicant's answers, and the invitation's offer and note;
  - possible duplicates: the same email domain (free mail domains ignored), tax ID or payout account as an existing partner.
- **Staff actions:** *Start review*, *Approve* or *Reject*.
  - *Approve*: blank fields keep the invitation's offer; whatever differs from it is recorded in
    `Partner.OfferChanges` ("Monthly rate: 20% → 18%") for the approval email. Without an invitation, blank means the
    kind's lowest tier and the default program.
  - *Reject* needs a reason; *Show the reason to the applicant* sets `Partner.RejectShared` (`RejectWith`).
- **Partner team emails** (*Program settings → Onboarding*, `Settings.NotifyEmails`) are where the app sends new
  applications. The applied event carries the invitation (`Event.Invite`).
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

While onboarding, the partner panel's dashboard opens on **Getting started**: each step with its state and a link to
the screen it is done on (training links to *Program settings → Training link*), and a bar of the required steps done.
It disappears once the partner is active.

When every required step is done, the partner becomes `active`. Only active partners take new referrals. Payouts need the payout account step.

### Reminders and the overview

`RunDue` also calls `SendReminders`, which fires one event per reminder; the app writes the emails:

| Event | When (defaults, `Settings.Reminders`) | To |
|---|---|---|
| `EventInviteReminder` | an invitation unused after 3 days; 1 day before it expires (again after a resend) | the invitee (`Event.Link`) |
| `EventReviewReminder` | an application waiting 2 working days | the partner team |
| `EventOnboardingReminder` | onboarding unfinished 3 and 7 days after approval (`Reminder.Steps` are what's left); 14 days (`Reminder.Staff`) | the partner; the partner team |
| `EventAgreementReminder` | a required agreement not accepted 7 and 1 days before its deadline | the partner |

Each reminder is recorded on the invitation or partner (`Reminded`) and goes once. One whose moment passed more than
two days ago is skipped, so turning reminders on doesn't send old ones. `Reminders.Off` stops them all.

`Funnel(since)` counts invited, applied, approved and active per kind; `NeedsAttention` lists applications and
onboarding past those times, invitations expiring within two days, agreements past their deadline and negative
balances; `Timeline(partner)` is how a partner joined. The program dashboard shows the funnel (90 days) and Needs
attention, and each partner's page its timeline.

## 4. Agreements

- **Versions.** Each kind has its documents (`key`: `partner` is the one needed for onboarding; add `dpa`, `brand` ... as you like). Publishing makes a new version, and versions are never edited.
- **Variables** in the Markdown text:
  - `{{partner.name}}`, `{{partner.kind}}`;
  - `{{tier.name}}`, `{{tier.discount}}`;
  - `{{commission.rate}}` (the monthly rate the agent actually earns);
  - `{{terms.setup_rate}}`, `{{terms.monthly_rate}}`, `{{terms.kind}}` (`tier` or `fixed`), `{{terms.tier_clause}}`
    ("These rates follow your tier…", empty on fixed terms) and `{{terms.rates_table}}` (a Plan | Setup | Monthly
    table when an agent's program pays differently per plan);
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
- **Re-signing changed terms.** When staff change the fixed rates (`SetTerms`) or billing mode (`SetBillingMode`) of a
  partner that has accepted an agreement, the change becomes a `Partner.Proposal`: a required copy of the partner's
  agreement, for that partner only and rendered with the new rates, to accept within *Days to accept changed terms*
  (`Settings.ResignDays`, default 30). `EventTermsProposed` carries it for the app to email. Accepting applies the
  change; after the deadline the partner is restricted until it does. *Withdraw proposed terms*
  (`WithdrawProposal`) drops it. Partners that haven't signed anything get the change at once.

## 5. Tiers

- **Benefits:**
  - monthly commission rate (for agents) and discount (for resellers: their margin), paid on everything but setup fees;
  - setup fee rate, paid on setup fees (`Price.SetupFee`, see [billing](billing.md));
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
- **Changing a tier's rates** doesn't apply at once: the new rates wait in `Tier.Pending` until the first of a month
  after the notice period (`Settings.RateNoticeDays`, default 30), and `EventTierRatesChanged` lists the partners on
  the tier's rates so the app can email them. Invoices keep the rates of their issue date. *Cancel rate change* drops
  a waiting change.
- **Fixed terms** (`SetTerms`, the partner's *Rates* section): a partner's own setup and monthly rates, above its tier
  and its program rules (the program's earning window still applies). Tier changes don't move them. `RatesAt` says
  what a partner earns on a plan at a date; `VarsMismatch` flags agreement variables that no longer match it.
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

### Payouts

Agents and platform-billed resellers are paid in one of two ways.

**Through a payout gateway** (golaravel's payout drivers: Stripe Connect, PayPal Payouts, or manual transfer):

- **Setting up.** The partner sets up its account in *Payout account* (`SetUpPayoutAccount`):
  - it picks one of the platform's payout gateways (`PayoutGateways`);
  - it fills in what that gateway asks for (`PayoutFields`): bank details for manual transfers, an email for PayPal, nothing for Stripe.
- **Stripe onboarding.** For Stripe, the partner finishes on Stripe's pages (*Finish at the gateway*, `PayoutOnboardingLink`).
- **Account status.** The gateway's webhooks keep the account's status up to date, or the partner can ask with *Check status* (`SyncPayoutAccount`). An active account completes the *payout account* onboarding step, and `partners.payout_account.ready` fires.
- **Batches.** Staff create batches (*Partner payout batches → New*, `CreatePayoutBatches`):
  - Each run makes one draft per gateway, of every partner owed at least its program's threshold with an active account.
  - Partners who can't be paid are listed with the reason; record a manual payout for them.
  - The amounts move from each payable balance to *in transit* (`partner:{id}:in_transit`) at once, so they are never paid twice.
- **Sending.** Staff review a draft, then *Approve and send* it (`SendPayoutBatch`, recording who approved) or *Cancel* it (`CancelPayoutBatch`, which returns the amounts).
- **Payout events update the ledger** (`partners.payout.updated` fires):
  - paid: the money goes out to cash;
  - failed or canceled: it returns to the payable balance (a retry that succeeds takes it out again);
  - returned (a bounced transfer): it is owed again.

  Manual transfers wait for staff to mark them paid in gofilament's *Payouts* screens.
- **Balances.** `Balances` shows pending, payable and in-transit amounts. Statements show each payout.

**Recorded by hand.** Staff record a payout they made outside the system (*Partners → Record payout*, `RecordPayout`). It comes off the payable balance, needs the payout account step done, and can't be more than the balance.

`DuePayouts` lists partners at or over their program's threshold.

---

## 7. Resellers (`platform_bills`)

The platform bills the customer at list price. The reseller manages the customer and earns its tier's discount as margin. Microsoft CSP and similar programs work the same way.

  - `platform_bills` (the default): the platform bills the customer;
  - `platform_bills` is the default and is available now;
  - `partner_bills`: the reseller buys and bills its customers itself (section 8).
- **Tiers** set the reseller's **discount**, which is its margin. The agreement can quote it with `{{tier.discount}}`.

### Getting customers

- **Inviting an existing customer** (*Invitations*, `InviteCustomer`):
  - The customer sees the invitation in *Your partner* in its own panel, matched by its tenant or by its billing or user email. It accepts or declines there.
  - Until it accepts, the reseller can't see the customer or order for it.
  - Accepting makes the reseller its partner of record. A reseller replaces an agent, and a customer that already has a reseller is refused. To take over another reseller's customer, use a transfer (section 9).
- **Creating a customer** (*Customers → New*, `CreateCustomer`):
  - Your `Options.ProvisionCustomer` makes the tenant and its first user.
  - The module adds the billing customer, and the reseller becomes its partner right away.

### Ordering

`Order`, `ChangeOrder`, `CancelOrder` and `ResumeOrder` (*Customers*: Order, Change plan, Cancel, Keep) work on billing subscriptions:

- only for the reseller's current customers;
- only while the reseller is active and not restricted.

Invoices go to the customer from the platform, at list price. *Pay link* gives the link of an open invoice, for the reseller to forward.

### Margin

- **What it earns.** Every paid invoice of a reseller's customer earns a `margin` record: the tier discount (at the invoice's issue date) of the paid amount before tax, and the tier's setup rate of its setup fee (fixed terms replace both).
- **How it's handled.** Margin goes through the same machinery as commissions:
  - a hold period (*reseller hold days*, default 30);
  - reversal and clawback on refunds and credit notes;
  - the same ledger accounts, payouts and statements.
- **Tier reviews.** Margin records count as the reseller's revenue at tier reviews, so its discount grows with its sales.

## 7a. Resellers who set their prices (`partner_price`)

Resellers can sell at **their own prices** while the platform invoices and collects. Staff choose the mode in the
offer, at approval or with `SetBillingMode`; a distributor chooses it when it invites a reseller
(`InviteResellerAs`); customers attributed while a reseller is in it
(`Attribution.Mode`) stay on it, and later customers follow a change of mode.

- **Wholesale.** Each such reseller has its own price list (`PriceList.PartnerID`), copied from
  `Settings.WholesaleListID` when it moves to the mode. `Wholesale` is what the platform keeps per unit and period; a
  price that isn't on the list can't be sold at the reseller's prices. Tiers don't move it. A distributor's reseller
  has no list of its own: its wholesale amount is what it pays its distributor (`Cost`, the distributor's price
  lists), which can't be below what the distributor pays the platform.
- **Prices.** `SetSellPrice(partner, price, amount, setupFee, by)` sets what customers pay before tax, never below
  wholesale. `Partner.SellPrices` keeps the history; the first one marks the "Your prices" onboarding step done.
- **Prices per customer.** `SetCustomerPrice(partner, tenant, CustomerPriceRequest{PriceID, Amount, SetupFee, By})`
  sets one customer's own amount and/or setup fee (nil: the reseller's default; both nil clears), kept on
  `Attribution.Prices`. Each amount is taken from the customer, then the reseller's default, then the list price. The
  amount can't be below wholesale and follows the same notice rule; a setup fee applies at once (charged on a first
  invoice). `OrderRequest.Amount` and `.SetupFee` set them while ordering; `CustomerPrices(partner)` lists them, and
  a wholesale rise raises customer amounts too. Resellers manage them on the *Customer prices* screen.
- **Invoices.** `saas.Billing.UsePricer` (registered by `New`) bills those customers at the reseller's price (and
  setup fee), at least wholesale, tags each priced line with its cost (`saas.LineCost`) and notes "Billed on behalf
  of …" on the invoice. Gateway-run prices can't be resold.
- **Notice.** A change reaches an existing customer from its first renewal at least `Settings.PriceNoticeDays`
  (default 14) later; `EventPriceChanged` fires once per customer with `Event.PriceChange` (old and new price, the
  renewal it starts from). New customers pay the current price at once. A wholesale rise above a reseller's price
  raises it to wholesale (`EventFloorRaised` for staff, and the customer notices).
- **Collections.** A paid invoice earns a `collection` (`Commission.Kind`): the priced lines less their cost, plus the
  whole setup fee, less the card and gateway fee (`Settings.CollectionFeeRate` and `CollectionFeeFixed`). It is held
  for `ResellerHoldDays` and paid out like a margin, posting from the "Collected for partners" account. Refunds and
  credits take back from the reseller first (before tax), up to what it got. `OwedToPartners` totals what is held
  for all partners.
- **Distributors' resellers.** Their priced lines also carry the distributor's own cost (`saas.LineUpstream`). A
  paid invoice then earns the distributor a `supply` ("From your resellers"): the reseller's wholesale amount less
  the distributor's cost, held like the reseller's collection. Fees and credits stay with the reseller; refunds take
  back the distributor's share in proportion. Distributors get Earnings, Payouts and Payout account screens for it.
- **Downgrade credit.** When a plan change leaves the customer credit (`Customer.Credit`), the credit remembers the
  cost in it (`Customer.CreditCosts`); the invoice it comes off tags the credit line with that cost, so the reseller
  gives back its part of the credit and the platform only its wholesale part.
- **Screens.** The reseller gets Your prices and Money (collected, on hold, available, paid out, per customer); staff
  get the Partner's prices settings and "Owed to partners" on the program dashboard.

## 8. Resellers who bill (`partner_bills`) and distributors

In this mode the partner buys from its seller and bills its own customers. Microsoft CSP (indirect) and 3CX work the same way. The seller is:

- the platform, for a reseller with no distributor and for a distributor;
- the distributor, for a reseller it brought in (`Partner.ParentID`).

### Partner-billed subscriptions

- **Who pays.** A partner-billed reseller's orders create billing subscriptions with `BilledTo` set to the reseller. The platform never invoices the customer, but the customer gets its plan's features as usual.
- **Billing events.** Billing fires `saas.subscription.period_started` for every paid period: on ordering, at the end of a trial, and at each renewal. Plan changes fire `saas.subscription.plan_changed`, with what the plan moved from and the old period.
- **Accepting an invitation.** When a customer accepts a partner-billed reseller's invitation, its existing subscription is billed to the reseller from the next renewal.

### Cost and price lists

- **Cost** (`Cost`) is what a partner pays per unit and period. It comes from the most specific matching price list owned by its seller:
  1. a list for the partner;
  2. a list for its tier;
  3. a list for everyone;
  4. otherwise, the list price less its tier's discount.
- **Who writes the lists.** Staff write the platform's lists (*Price lists*). A distributor writes the lists it sells to its resellers at, in its own panel.

### Charges and statements

- **Charges.**
  - Each period becomes a `Charge` at cost for the reseller.
  - When the reseller belongs to a distributor, the distributor also gets a charge at its own cost from the platform.
  - A plan change mid-period credits what's left of the old price and charges the rest at the new one. A change of interval credits the rest and starts a new full period.
- **Statements.** In the first `RunDue` of each month, last month's charges go onto one statement per seller, buyer and currency. Each statement is a consolidated invoice with a line per subscription:
  - the platform's issuer issues it to a partner;
  - the distributor's own issuer (in its tenant scope) issues it to the distributor's resellers.

  A total of zero or less is carried to the next month.
- **Due dates and payment.**
  - A statement is due after the buyer's tier payment terms. The statement record keeps this due date; the invoice shows the issuer's terms.
  - Platform statements can be paid through billing's pay link (`StatementPayLink`).
  - A distributor records its resellers' payments in its panel. Staff can record any payment (*Partner statements → Record payment*).

### Paying statements: invoice, card or prepaid

A partner chooses how it pays the platform's statements (`Partner.PayBy`; *Payment* in its panel, or *Pays statements* on the staff edit form):

| Pay by | How it works |
|---|---|
| `invoice` (default) | It pays by any means: the statement's pay link, or a bank transfer that staff record. |
| `card` | It saves a card through `CardLink` (*Save a card*). Saving one switches it to card. Each platform statement is charged to the card when it is issued. A failed charge fires `partners.statement.charge_failed` and is retried once a day by `RunDue`, up to 4 tries. After that the overdue rules apply. |
| `prepaid` | It tops up a balance: *Top up* issues a prepayment invoice with a pay link (`TopUp`), or staff record a transfer (`RecordTopUp`, idempotent on its reference). |

How the prepaid balance works:

- It is a ledger account (`partner:{id}:prepaid`) that can't go below zero.
- Statements are paid from it as far as it goes, when they are issued and again after each top-up.
- Orders are refused unless the balance covers what the partner already owes plus the new order.

Card and prepaid apply to the platform's statements. A distributor's statements to its resellers are settled between them.

### Tax

- **Reseller invoices to customers** carry the reseller's own tax (`Partner.Tax`: name, rate, prices inclusive or not), which it sets in *My program*. `Options.CustomerTax` can decide per customer instead (VAT by country, reverse charge).
- **The platform's statements** carry `Options.StatementTax(buyer)`.
- **A distributor's statements** to its resellers carry the distributor's own tax.

### Credit and overdue

- **Credit limits.** A credit limit per currency, set on the partner or on its tier, caps what it may owe: open statements plus unbilled charges.
  - An order or plan change that would go past the limit is refused with `ErrCreditLimit`.
  - A distributor's own limit is checked too.
  - No limit set means no limit.
- **Overdue statements.** A statement unpaid *partner grace days* (default 7) after its due date suspends the partner, so it can't take new orders.
- **Customers at risk.** Its customers keep service. After *customer grace days* (default 14), `partners.customers.at_risk` fires.
- **Moving customers.** *Move customers to direct billing* (`MoveToDirect`) stops billing a reseller's customers to it: the platform invoices them from their next renewal, and the reseller stops being their partner.
- **Paying up.** Paying the overdue statements lifts the suspension automatically.

### The reseller's own invoices

- **Invoicing.** For each period, and for each mid-period change that costs more, the reseller invoices its customer:
  - at its own prices (*My prices*; the list price when not set);
  - from its own invoice issuer, which is created with its company details;
  - numbered in its own sequence.
- **Payment.** `CustomerPayLink` is a signed link (`Options.LinkKey`). The customer pays through the reseller's own gateway (`Partner.GatewayID`, in the reseller's tenant scope), and the payment is recorded on the reseller's invoice.

### Distributors

- **Inviting resellers.** A distributor invites resellers from its panel (`InviteReseller`). They apply through the link and staff approve them.
- **Buying from the distributor.** These resellers are partner-billed, buy from the distributor, and are listed under *Resellers*.
- **Onboarding.** Distributors, and resellers who pay, have *billing setup* in their checklist instead of a payout account.

## 9. Changing partner

Changing partner follows Microsoft CSP partner transfers.

- **Who can ask** (`RequestTransfer`):
  - the customer, to go direct (*Leave this partner* in *Your partner*);
  - a reseller, to take over a customer of another partner or a direct one (*Transfers → New*, by the customer's billing email);
  - staff, for one customer or all of a partner's (*Move all customers*, `TransferAll`).
- **Consent.** A reseller's request waits for the customer to accept or decline it in *Your partner*. The customer's own requests and staff moves are consented already. There is one open transfer per customer.
- **The old partner** is told. It can **dispute** a transfer (*Dispute*, with a reason), which holds it for staff to *Let it go ahead* or *Decline it*. It can't block the move itself.
- **When it happens.**
  - By default, at the end of the current period. Billing runs a hook just before the renewal (`Billing.BeforeRenewal`), so the new period is already billed to the new partner, or to the customer.
  - With no live subscription, it happens at once.
  - Staff can make a transfer immediate (*Move now*, or an immediate staff move). Setting *Allow immediate transfers* lets customers and partners ask for that themselves. A partner-billed period is then split: the old partner is credited for what is left and the new partner charged for it.
- **On completion:**
  - the old partner-of-record period ends and a new one starts (`Source` *transfer*), so commissions and margin follow;
  - the subscription is billed to the new partner if it bills its customers, or else to the customer, from its next renewal;
  - the old partner's delegated access ends;
  - invoices already issued stay with whoever issued them.
- **Records.** Every step is in the transfer's history, which the customer, both partners and staff can see.

## 10. Delegated admin access

Delegated access follows Microsoft's GDAP.

- **Asking and approving.**
  - A reseller asks for a role in its customer's panel for some days (*Customers → Ask for access*, `RequestAccess`). Roles come from `Options.AccessRoles`, and the length is capped by *Longest delegated access* (default 90 days).
  - `Options.NewCustomerAccess` gives the reseller that creates a customer one role in its panel from the start, for some days, to set it up: nobody is there yet to approve a request. The customer sees it on *Your partner* and can end it.
  - The customer approves or declines in *Your partner*, and can revoke at any time.
- **When access ends.** Access ends when it expires (`RunDue`), when the customer changes partner, and when the partner is terminated. While the partner is suspended, the access is paused.
- **Opening the panel.** The reseller's *Open their panel* link carries a signed token (`DelegationToken`, valid 12 hours and never past the grant).
- **What gofilament checks on every request** (`Panel.DelegatedAccess`, through `VerifyDelegation`): the grant is active, the partner is live, and it is still the customer's partner.
- **What the partner user can do.**
  - They act as themselves, in that tenant only, with the role's permissions. Role management and account pages are never included.
  - A banner says who is acting for whom.
  - The activity log records the user and the partner.
  - *Your partner* is hidden from a delegate, so a partner can't approve its own access.
- **Requirements.**
  - The customer panel needs `Roles`, and `Sessions` for the web.
  - API and Flutter requests send the token in `X-Delegation-Token`.
  - It needs gofilament v1.58.0 or later.

## 11. White-label

Resellers and distributors can replace the platform's brand with their own (*Brand* in their panel, `SaveBrand`).

- **What a brand holds:**
  - name and tagline;
  - logo, dark-mode logo and favicon: each either uploaded or given as an `https://` address (the address wins when both are set);
  - main and accent colours (hex);
  - font;
  - support email and phone;
  - the email sender;
  - an invoice footer;
  - *hide "Powered by"*;
  - a custom domain.
- **Who may use one.** Staff decide: every partner (*Program settings → White-label*), or only partners on tiers with *Own brand* (`Tier.WhiteLabel`). Staff can *Block brand* with a reason, which partners can't lift, and *Allow* it again. A suspended or terminated partner's brand is not shown.
- **Where it shows** (`panels.WhiteLabel`, on gofilament's `Panel.BrandUsing`, so the web pages and the Flutter client both use it):
  - **The customers' panel:** the brand of the customer's partner of record (`BrandForTenant`). Agents never brand the product. A reseller without a brand shows its distributor's.
  - **The partner's own panel:** `WhiteLabelOptions{Partners: true}` (`BrandForPartnerTenant`).
  - **Its custom domain:** on any panel served there, including the login page before anyone signs in (`BrandForHost`).
- **Uploaded images:**
  - Logos and favicons are uploaded through gofilament's upload fields onto a golaravel storage disk (`Options.BrandDisk`, default `public`; local or S3). The upload base is golaravel's `pkg/storage`.
  - Logos take PNG, JPEG or WebP up to 1 MB; favicons PNG or ICO up to 256 KB.
  - SVG is refused, because a stored SVG can run scripts on the app's own domain.
  - The brand keeps the stored path (`LogoPath` ...) and resolves it to the disk's URL. On invoices the URL is made absolute with `BaseURL`.
- **Custom domains** are used only once verified:
  - Setting one gives a token. The partner adds a TXT record `_gofilament-verify.<domain>` holding it, then *Verify domain* (`VerifyDomain`).
  - A domain belongs to one partner only.
  - The *Brand* screen's View lists the records to create with copy buttons (`DomainRecords`): the TXT record, and a CNAME to `DomainTarget` (address records for a domain without a subdomain).
- **Serving custom domains** (`Options.Domains`, a `DomainProvisioner`):
  - Once a domain is verified, the module asks the hosting to serve it (`ServeDomain`):
    - `partners.GopleskDomains` adds it as an alias of the app on Goplesk (v1.6.0 or later);
    - Goplesk routes it to the app, and gets it a Let's Encrypt certificate at the first visit, once its DNS reaches the server.
  - Goplesk is called with the app's **domain token**, which can only manage that app's domains. Create it once with `POST /api/v1/apps/<app>/domain-token`.
  - A failure is shown on the *Brand* screen, retried every hour by `RunDue`, and can be retried with *Try again*.
  - Changing the domain stops serving the old one, and so does terminating the partner.
  - Without `Domains`, routing the domain is up to your deployment.
- **Emails.** `EmailSender(ctx, tenantID)` gives the sender name and address for a customer's emails when its partner set one. Your mailer must be allowed to send for that domain.
- **Invoices.** The invoices a partner issues carry its brand name, logo and invoice footer: partner-billed resellers' invoices to their customers, and distributors' statements. These are updated when the brand changes, is blocked or is allowed.
- **Requirements:** gofilament v1.59.0 or later, which brands the web pages per request.

### Themes

Partners can also choose how panels look: colours, dark mode, font, corners and spacing (gofilament's `pkg/panelthemes`).

```go
opts := panels.AgentOptions{Themes: &panels.ThemeOptions{Themes: themes, CanManage: isOwner, Write: writeWithAI, Changed: dropCachedBrands}}
panels.Reseller(resellerPanel, m, opts)       // Themes, and Customer themes
panels.Distributor(distributorPanel, m, opts) // Themes, and Reseller themes
panels.Agent(agentPanel, m, opts)             // Themes, for the agent's own panel only

panels.WhiteLabel(appPanel, m, panels.WhiteLabelOptions{Themes: themes, OwnTheme: planHasOwnColours})
```

- A customer's panel uses its own choice, else its reseller's, else the distributor's. A reseller's panel uses its own, else its distributor's.
- Themes need no white-label tier: they change colours, not the platform's name. A suspended or terminated partner's choices, and those of one whose brand is blocked, reach nobody.
- An app with its own `Panel.BrandUsing` asks `themes.Resolve(ctx, tenant, m.AccountsAbove(ctx, tenant)...)`.

## 12. Screens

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
| Partner payouts | every payout, recorded or sent, with its status |
| Partner payout batches | make draft batches of what is due; review, approve and send, or cancel (with agents or resellers) |
| Program settings | join mode and pause per kind, reapply days, tier review, downgrade after, reseller hold and grace days, extra application fields, onboarding steps |
| Price lists | the platform's partner costs, for everyone, a tier or a partner (with resellers or distributors) |
| Partner statements | every statement, with its lines; record a payment; pay link (with resellers or distributors) |

The Partners screen also edits a partner's:

- billing mode;
- distributor;
- credit limit.

It also has *Move customers to direct billing* and *Record top-up*. The edit form sets how the partner pays and its tax, and the partner view shows its prepaid balance.

A dashboard widget shows:

- waiting applications;
- active and onboarding partners;
- commissions on hold;
- payouts due.

**A reseller's own panel** (`panels.Reseller`) has the same program, agreements, payouts and statement screens as an agent's. It adds:

| Screen | What it does |
|---|---|
| Customers | its customers with full billing details, plan, status and renewal. Actions: create a customer, order, change plan, cancel, keep, pay link. |
| Invitations | invite an existing customer by email; see the answers; withdraw |
| Earnings | its margin per invoice (platform-billed resellers) |
| My prices | list price, its cost and its own price per plan; edit its price (partner-billed) |
| Bills | its statements, with a pay link for the platform's (partner-billed) |
| Customer invoices | the invoices it issued its customers, with pay links (partner-billed) |
| Payment | how it pays statements (invoice, card, prepaid), its card, prepaid balance and what it owes. Actions: save a card, change how it pays, top up, pay a top-up. Partner-billed resellers and distributors. |

Partner-billed resellers also choose the gateway their customers pay through, in *My program*. Platform-billed resellers don't see the partner-billed screens, and partner-billed ones don't see Earnings, Payouts or Statement.

**A distributor's own panel** (`panels.Distributor`): program and agreements, *Resellers* (invite one), *Price lists* (what its resellers pay), *Statements* (from the platform), and *Reseller statements* (what it issued; record payments).

**The customer's panel** (`panels.CustomerPartner`): *Your partner* shows:

- the reseller looking after it, with *Leave this partner*;
- reseller invitations and transfer requests, with Accept and Decline;
- access requests, with Approve and Decline;
- active access, with Revoke.

A reseller's panel also has:

- *Transfers*: take over a customer; see customers coming and leaving; dispute; withdraw.
- *Customer access*: its grants, with *Open their panel* and *Give up*.

On *Customers* it also gets *Ask for access* and *Open their panel*.

Resellers and distributors also get *Brand*: their brand (with logo and favicon uploads), the CNAME and TXT records to add for their domain, *Verify domain*, the serving state, and *Try again*. Staff can *Block brand* and *Allow brand* on a partner, set a tier's *Own brand*, and turn on white-label for everyone in settings.

Staff get *Transfers* (with a badge for disputes; let a transfer go ahead, decline it, move now, cancel), *Delegated access* (revoke), and *Move all customers* on a reseller.

**An agent's own panel** (`panels.Agent`): a tenant panel whose tenant is the partner org (`Partner.TenantID`), or set `AgentOptions.PartnerOf`. Each screen shows only that partner's records:

| Screen | What it does |
|---|---|
| My program | status, tier, what to do next, the onboarding checklist; edit the company profile |
| Agreements | read the version rendered for them; accept it (recorded with the user, IP and browser) |
| Referral links | share links, clicks and sign-ups; add a code; turn one off (agents) |
| Customers | referred customers with a masked name ("A*** L***"), plan and status; never their details |
| Commissions, Payouts, Statement | their money: owed, on hold, paid, and each payout's status |
| Payout account | set up how it is paid (gateway and details); finish at the gateway (a new tab, or the browser in the apps; the screen reloads when they come back); check status |

Widgets: what they are owed, what's on hold, customers and tier, progress to the next tier, and (agents) **Your referral links**: each active link with *Copy link*, *Share* (the system share sheet, with `AgentOptions.ShareMessage` as its text) and a QR code to scan, on the web and in the Flutter app. `AgentOptions.ShareText` replaces the widget's description.

---

## 13. Storage

`partners.Store` keeps every record as a JSON document with a few indexed lookup columns, in one table (`partner_docs`, with an optional prefix) on SQLite, MySQL or Postgres (`NewSQLStore`). `NewMemoryStore` is for tests. Updates are optimistic (a version per record), and every manager method retries on conflicts.

## 14. Not in this release

Each of these is either for the app to do or comes in a later phase:

- **Emails:** send them from the events.
- **PDF copies** of agreements and statements: use `Options.Archive` and `Statement`.
- **Document uploads** on the application form.
- **EU VAT number (VIES) validation.**
- **Prices a platform-billed reseller may set within limits:** later.
