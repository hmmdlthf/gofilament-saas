# Changelog

All notable changes to **gofilament-saas** are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.0.0/), and versions follow [Semantic Versioning](https://semver.org/).

## [Unreleased]

### Added
- **Business details**: a screen where staff fill in the registered name, number, address, tax number and email of the
  business that runs the platform. `Billing.Business` and `SaveBusiness` read and keep them on the invoice issuer, so new
  invoices carry them, and an app can use them in its agreements and legal pages.
- **Arabic** for the screens of plans, billing, offers and referrals. The words are in `words/`; a gofilament panel with `Locales("en", "ar")` uses them by
  itself.
- `Billing.PriceFor(ctx, s, p, at)`: a price as one subscription pays it, with what its partner set. The plans and the
  subscription a tenant sees, its next price after an offer, and MRR use it. Invoice screens no longer carry the cost
  tags of the lines (`LineCost`, `LineUpstream`), which the tenant's browser received.
- **Wallet money in the platform's books**: `saasbooks.Options.Wallets` records what customers paid through your gateway for others (golaravel's `pkg/wallet`), its payouts, refunds and corrections. It shows as a debt to the shops; only a fee you keep is income. Test money stays out.
- **Referrals** (`referrals`, [docs/referrals.md](docs/referrals.md)): customers share a link or a code, the new customer
  gets a welcome reward, and the one who referred it gets one after the newcomer has paid and some days have passed.
  Rewards are money off bills, AI credits, or a kind of the app's own. Screens: `panels.Refer` for customers,
  `panels.Referrals` for staff. It is off until staff switch it on.
- **Money off a tenant's next invoices**: `Billing.AddCredit(ctx, tenant, currency, amount, key, note)`. It comes off
  subscription invoices as *Account credit*, what one invoice doesn't use stays for the next, and the same key never adds
  it twice.
- **Limited-time offers**: a lower price for new subscriptions for some months, closing at one moment for everyone that
  staff choose and can extend. *Offers* screen, `Billing.SaveOffer`, `LiveOffers`, `SetOfferEnd`, `PauseOffer`,
  `CheckOffer`, `GiveOffer`, `EndOffer`, `OfferPrice`, `SubscribeRequest.OfferID` and `EventOfferEnding`. The store has a
  new table, `saas_offers`; a `Store` of your own needs the offer methods. MRR counts the offer price.
- **A tenant's billing on the app's own tenant screen**: `panels.TenantTabs` gives its Subscription, Invoices and Billing
  contact tabs, with every action of the separate screens, and `panels.TenantPlan` its plan for a column of the list.
  `AdminOptions{OnTenant: true}` leaves out the Customers and Subscriptions screens they replace.
- **Accounting (`saasbooks`)**: journal entries for everything the SaaS earns and pays (invoices, payments, refunds, partner earnings and payouts, prepaid balances, the AI provider's cost by day), and books for every agent, reseller and distributor. See `docs/accounting.md`.
- **AI apps can manage partners' accounts** ([docs/ai-tools.md](docs/ai-tools.md)). `ResellerTools`: create and invite customers, see
  the plans, order, change, cancel and keep a customer's plan, ask for access and end it. `DistributorTools`: invite
  resellers and follow or withdraw the invitations. They need AI change on `ToolOptions.Change`; plan changes are
  confirmed first. `ToolOptions.EmailOff` refuses what needs an email while the app can't send one.
- The brand screens work for AI apps too (`partner_brand_*`, `AgentOptions.AI`).
- **Reseller brands** (`reseller-brands`): distributors set their resellers' brands for them, in the panel and through AI apps.
- `partners.Options.NewCustomerAccess`: a reseller can work in the panel of a customer it creates, for some days, with
  one role. The customer sees it on *Your partner* and can end it.
- The agent, reseller and distributor panels have a *Workflow* screen: the partner's work as blocks of tasks joined by
  arrows, each opening its screen. `AgentMap`, `ResellerMap` and `DistributorMap` return the maps. Declare one with
  blocks of your own added (`Panel.WorkflowMap`) before `Agent`, `Reseller` or `Distributor` and it is used instead.
  Panels with `AgentOptions.NavigationGroup` don't get it.
- **Payments customers report** (`saas.Options.Proofs`, golaravel's `pkg/invoice/proofs`): a bank transfer the customer
  made, with the amount, the reference and photos or PDFs of the receipts, as many as an invoice needs. Staff get
  *Payments to confirm*, with the number waiting in the menu, and a *Payments sent* tab on each invoice, with Confirm and
  Reject. While a payment waits, *Record payment* and *Void* are away and the customer can't cancel the order. Credit
  packs and one-time add-ons show *Payment being checked*. `Billing.Proofs`, `Billing.WaitingPayments`,
  `panels.PaymentsResource`.
- **One-time add-ons**: an add-on with a price paid once (`AddonPrice.Once`, "One-time price" on the platform). Customers
  buy it under Add-ons with an ordinary invoice, and own it as soon as that is paid: it stays through renewals, plan
  changes and new subscriptions. `Billing.BuyAddon`, `AddonOrder`, `CancelAddonOrder`, `Addon.OneTime` and
  `Customer.OwnedAddons`. Plans that include the add-on's features don't need it.
- Packs of AI credits, sold by invoice: `Billing.SellCredits(meter)` with golaravel's `pkg/ai/credits`, and the tenants'
  *Buy AI credits* screen, `panels.CreditPacks`. The credits are added once, when the invoice is paid.
- The *Brand* screen shows partners how to connect their custom domain step by step, with each DNS record ready to
  copy (`infolists.DomainSetup`). `Manager.DomainRecords` gives the records.
- Charts for the super admin dashboard, to add with `p.Widgets`: `panels.CollectedChart` (invoices paid each month, per
  currency), `panels.GrowthChart` (subscriptions started and lost each month) and `panels.PlansChart` (live
  subscriptions by plan).
- `Billing.History` and `Billing.PlanCounts`, the numbers behind them.

### Changed
- Voiding an invoice gives back the credit it had used.
- Subscriptions a gateway runs no longer use up the customer's credit: the gateway has charged the full price already.
- **Breaking for apps with partner programs:** agents, resellers, distributors and tree billing moved to
  [gofilament-affiliates](https://github.com/hmmdlthf/gofilament-affiliates), and gofilament-saas now depends on it.
  Tables, screen addresses, AI tool names, events and ledger accounts stay the same, so there is no data to migrate.
  To upgrade:
  - add `replace github.com/golaravel/gofilament-affiliates => github.com/hmmdlthf/gofilament-affiliates <version>`
    to `go.mod`;
  - import `gofilament-affiliates/partners` and `gofilament-affiliates/treebill` instead of `gofilament-saas/partners`
    and `gofilament-saas/treebill`;
  - take the partner screens and their AI tools from `gofilament-affiliates/partnerpanels` instead of `panels`:
    `PartnersAdmin`, `Agent`, `Reseller`, `Distributor`, `CustomerPartner`, `DelegatedAccess`, `WhiteLabel`,
    `TreeBilling`, `AgentMap`, `ResellerMap`, `DistributorMap`, `AgentTools`, `ResellerTools`, `ResellerDelegate`, `DistributorTools`, and the partner menus.
    `CustomerPartner` takes `partnerpanels.CustomerOptions`.

  Apps that only use billing change nothing but the `replace` line. `saas.Price`, `saas.Customer`,
  `saas.Subscription` and the other types those programs share are now aliases of the types in
  `gofilament-affiliates/billing`.
- Partner panels group their side menu by topic (Customers or Resellers, Prices & invoices, Earnings, My program)
  instead of one "Partner program" group. An app that sets `AgentOptions.NavigationGroup` or its own
  `Panel.NavigationLayout` keeps its menu. `AgentMenu`, `ResellerMenu` and
  `DistributorMenu` return the groups, to add your own to. Add `Panel.CollapsibleNavigationGroups()` for groups that open and close.
- Requires gofilament newer than v1.95.0 (with `pkg/aicredits` and `MapScreen`) and golaravel newer than v1.45.0 (with `pkg/ai/credits`).

## [v0.18.0] - 2026-12-23

### Changed
- **Breaking for apps:** requires golaravel v1.45.0, whose module path is now `github.com/hmmdlthf/golaravel`, and
  gofilament v1.93.0. Change `github.com/golaravel/golaravel` to the new path in your imports and remove its `replace`
  line from `go.mod`.

### Added
- Partner-price resellers can set a price and setup fee per customer (`SetCustomerPrice`, `CustomerPrices`,
  `OrderRequest.Amount` / `.SetupFee`): the customer's, then the reseller's default, then the list price. A
  *Customer prices* screen and two fields on Order.
- `DistributorResources.Stats` and `.Progress`: a distributor's dashboard shows its stats and next tier.
- A live demo with sample data, in `demo/`.

### Fixed
- Payout onboarding returns to the panel's payout account page.
- "Next tier" shows money in major units, not cents.
- A failed payout's reason follows a colon.
- The dialogs for accepting a transfer or an agreement say what applies to that customer or partner.

## [v0.17.0] - 2026-12-14

### Added
- Distributors' resellers can set their own prices (`InviteResellerAs`, or staff at approval). Their wholesale amount
  is the distributor's price list; the distributor earns that less its own cost on each paid invoice (`KindSupply`,
  "From your resellers"), with new Earnings, Payouts and Payout account screens. A distributor's price list can't go
  below what it pays, and raising it raises its resellers' prices that fall below it.
- `saas.LineUpstream`, `PriceOverride.Upstream`, `saas.LineCosts`, `Customer.CreditCosts`; `Manager.TermsText`.

### Fixed
- Downgrade credit on partner's prices came wholly out of the platform's wholesale amount; the reseller now gives
  back its part of it.
- Partner timeline: the invitation and approval lines use staff wording ("30% of monthly fees as commission, tier
  terms") instead of the offer's "You'd earn…".

## [v0.16.1] - 2026-12-14

### Fixed
- Dashboard links (Getting started steps, Needs attention rows) open in the panel: they were `#/resources/…`
  addresses, which the panel only reads on page load, so tapping them did nothing.
- Needs attention: shorter details that fit the table; invitation rows open the invitation.
- Partner timeline: approval reads "Approved as offered" or lists the changes, instead of repeating the offer.
- Money: the all-customers row shows the cleared total.

## [v0.16.0] - 2026-12-14

### Added
- **Onboarding reminders** (`partners`): `SendReminders`, run by `RunDue`, fires `EventInviteReminder` (unused,
  expiring), `EventReviewReminder` (application waiting, working days), `EventOnboardingReminder` (to the partner
  with the steps left; to staff after 14 days) and `EventAgreementReminder` (before a required agreement's deadline),
  each once (`Invite.Reminded`, `Partner.Reminded`), with `Event.Reminder`. Timings in `Settings.Reminders`.
- **Overview**: `Funnel`, `NeedsAttention` and `Timeline`; the program dashboard shows a 90-day funnel and Needs
  attention, the partner page a timeline, and settings get a Reminders section.

## [v0.15.0] - 2026-12-14

### Added
- **Partner's prices** (`partners`): a third reseller billing mode, `partner_price`. The reseller sets its own setup
  fee and price per plan price (`SetSellPrice`, history in `Partner.SellPrices`), never below the wholesale amount
  on its own price list (copied from `Settings.WholesaleListID`; `Wholesale`). Customers keep the mode they were
  sold under (`Attribution.Mode`). Changes reach existing customers from a renewal at least
  `Settings.PriceNoticeDays` (14) away, with `EventPriceChanged` per customer; a wholesale rise raises prices
  (`EventFloorRaised`). Offers, approval and `SetBillingMode` accept it for the platform's own resellers, who get a
  "Your prices" onboarding step.
- **Collections**: paid invoices of partner-price customers earn the reseller a `collection` (priced lines less their
  cost, the whole setup fee, less `Settings.CollectionFeeRate` / `CollectionFeeFixed`), held and paid out like a
  margin. Refunds and credits come off the reseller's share first. `OwedToPartners`.
- **Price hook** (`saas`): `Billing.UsePricer` bills a subscription at other amounts and setup fee, tags lines with
  their cost (`LineCost`) and adds a note to the invoice.
- **Screens** (`panels`): Your prices and Money for partner-price resellers; Partner's prices settings (wholesale
  list, notice days, fees); "Owed to partners" on the program dashboard.

## [v0.14.0] - 2026-12-14

### Added
- **Offers on invitations** (`partners`): `InviteWith(InviteRequest)` with an `Offer` (tier, fixed terms, billing mode,
  program, note); `OfferText` / `OfferRates` describe it. Invitations can be resent (`ResendInvite`, fires
  `EventInvited` with Reason "resent") and canceled (`CancelInvite`); `InviteState` says where each one is.
- **Application page**: shows the offer, the note and what happens next; the email is the invitation's.
  `Options.RenderApply` renders it in the app's look from an exported `ApplyPage`.
- **Approval from the offer**: `ApproveRequest.TermsKind` and `Terms`; blank choices take the invitation's offer and
  `Partner.OfferChanges` lists what changed. `RejectWith(RejectRequest{Reason, Share})` and `Partner.RejectShared`.
- Applications list oldest first with how long they've waited (`PartnerQuery.Oldest`).
- `Settings.NotifyEmails`, `TrainingURL`, `ResignDays`; the applied event carries `Event.Invite`.
- **Getting started** (`panels`): the partner dashboard lists the onboarding steps with links while onboarding.
- **Re-signing**: a signed partner's changed terms or billing mode become `Partner.Proposal` with a partner-only
  required agreement (`Agreement.Resign`) to accept by a deadline; accepting applies it, `WithdrawProposal` drops it.
  `EventTermsProposed` with `Event.Agreement`.

### Changed
- `SetTerms` and `SetBillingMode` propose the change instead of applying it when the partner has accepted an
  agreement. `Reject` now shares the reason with the applicant (as before, by email from the app).

## [v0.13.0] - 2026-12-14

### Added
- **Setup fees** (`saas`): `Price.SetupFee`, charged once per customer as its own invoice line on the first invoice
  (after a trial, the first paid one). An upgrade to a price with a higher fee charges the difference; downgrades
  refund nothing; a customer back within `Options.SetupWindow` (default 365 days) pays nothing again; a voided invoice
  gives its setup fee back. A fee is only due on a subscription's first invoice, a plan change, or a renewal onto
  another price: ordinary renewals owe none, so raising a price's fee (`SetPriceSetupFee`) doesn't bill current
  subscribers. The fee is reserved on the customer before the invoice is made (one versioned write) and released if
  the invoice isn't issued, so concurrent invoices can't both charge it. Gateway-run prices can't have one; partner-billed
  subscriptions get none. Invoice lines carry `Meta["fee"]` = `setup` or `recurring` (`saas.FeeSetup`, `FeeRecurring`);
  `Customer.SetupCharged` tracks what was charged. `Price.SetupLabel` / `LabelWithSetup` say "+ USD 250.00 setup".
- **Two rates** (`partners`): `Tier.SetupRate`, `Rule.SetupRate` and `Rule.SetupAmount` are paid on setup fees; a
  tier's `CommissionRate` (agents) and `Discount` (resellers) stay the monthly rate. Commissions and margins split each
  paid invoice into its setup fee and the rest (`Commission.SetupBase`, `SetupRate`, `SetupAmount`; `Amount` is the
  total); past an agent's earning window only a setup fee (an upgrade's) still earns. A credit note on an invoice with a
  setup fee takes back each part by what it credits of it: its setup lines from the setup part, its other lines from
  the monthly part first and the setup part with what is left over.
- **Fixed terms**: `Partner.Terms` and `SetTerms` give a partner its own setup and monthly rates, above its tier and
  program; `RatesAt` says what a partner earns on a plan's invoices at a date.
- **Dated tier rate changes**: editing an existing tier's rates stores them as `Tier.Pending`, applying from the first
  of a month after `Settings.RateNoticeDays` (default 30); invoices keep the rates of their issue date
  (`Tier.RateHistory`); `EventTierRatesChanged` lists the partners on the tier's rates; `CancelRateChange` drops it.
- Agreement variables `terms.setup_rate`, `terms.monthly_rate`, `terms.kind`, `terms.tier_clause` and
  `terms.rates_table`; `commission.rate` and `tier.discount` follow fixed terms. `VarsMismatch` lists a partner's
  agreement variables that no longer say what it is paid.
- Screens: setup fee on prices (and a Setup fee action), plans and the customer's plan choice; setup rate on tiers
  (with the waiting change and a Cancel rate change action) and program rules; a Rates section on partners (fixed
  rates) with an agreement check; setup parts on commissions.

### Changed
- `Commission.Base` is the paid amount apart from setup fees (it was the whole amount before tax); tier revenue
  counts `Base + SetupBase` as before.

## [v0.12.0] - 2026-12-11

### Added
- **Tree billing** (`treebill`): accounts in a tree bill the accounts directly below them with agreements (per unit-day, block of units, fixed fee) and one-off charges, issue monthly and in-advance invoices with `RunDue`, take bank-transfer payment proofs, and track each payer's standing (warning, blocked, suspended). See [docs/tree-billing.md](docs/tree-billing.md).
- `panels.TreeBilling`: screens for the billing profile, agreements (as issuer and as payer), charges, issued invoices (review proofs, record payments), bills (upload proofs) and usage; `panels.TreeBillingRoutes` serves the signed PDF and proof downloads.
- `treebill` accessors for the screens: `Files`, `Today`, `ZoneFor`, `DailyUnits`, `Invoice`, `InvoicePDF`, `InvoiceHTML`, `Proof` and `RecordPayment`.
- `RunDue` holds a 30-minute lease (a `tree_lease` record) while it works: an overlapping run returns `RunResult.Skipped` and does nothing; a crashed holder delays the next run until the lease expires.
- `Billing.HasOpenBilling`: an active agreement (as issuer or payer) or an open tree invoice (issued or owed), for hosts that refuse to delete such an account.
- `CreateAgreement` refuses a `Start` before the first day of the issuer's current month, in its zone (no back-issuing).
- `CanMove` lets units move inside an account that is blocked or suspended (the standing's cause is the source or one of its ancestors).
- Days overdue on Issued and Bills are counted in the issuer's time zone; the invoice download is served with `Content-Security-Policy: sandbox` and answers 404 when it cannot be rendered; download links sign `treebill|<kind>|<id>|<exp>`.

## [v0.11.0] - 2026-12-10

### Added
- AI connector tools for partners: `AgentTools` adds `commissions_list` and `payouts_list` (an agent's Commissions and
  Payouts screens); `DistributorTools` adds `statements_list` (the statements it got, or with `issued` the ones it sent
  its resellers); `ResellerTools` adds `statements_list` for resellers a partner bills (their Bills screen).

## [v0.10.0] - 2026-12-07

### Added
- **AI connector tools** (`panels`, read-only providers for gofilament `Panel.MCP`; see [docs/ai-tools.md](docs/ai-tools.md)):
  - `AdminTools`: `workspaces_list`, `workspaces_get`, `plans_list`, `subscriptions_list`, `invoices_list`, `revenue_summary`;
  - `CustomerTools`: `billing_status`, `billing_invoices_list` (a workspace's own subscription);
  - `ResellerTools`: `customers_list`, `customers_get`, `commissions_list`, `payouts_list`; `DistributorTools`: `resellers_list`, `resellers_get`; `AgentTools`: `referrals_list`, `commissions_summary`;
  - `ResellerDelegate`: a `filament.MCPDelegate` whose grants are the reseller's approved, unexpired access to its customers, so its AI gets `clients_list` and `client_<tool>`.
  - Each tool names a permission (`ToolOptions.Ability`, default the matching screen's `<slug>.viewAny`) and an area (`ToolOptions.Group`, default the screens' menu group). No contact details, tax ids, card details or signed links are returned.
- `partners.Manager.Delegations`: the client workspaces a partner user can work in now.

### Changed
- Requires golaravel v1.33.0 and gofilament v1.68.0.

## [v0.8.0] - 2026-12-01

### Added
- **Referral links share widget** in the agent panel (*Your referral links*). Each active link has *Copy link*, *Share* (the system share sheet) and a QR code, with clicks and sign-ups, on the web and in the Flutter app. `AgentOptions.ShareMessage` sets the text that goes with a shared link, and `ShareText` sets the widget's description.

### Changed
- **Payout account:** *Finish at the gateway* opens in a new tab on the web, or the system browser in the apps. The screen reloads when the partner comes back, already showing the account status the gateway's return route synced.
- Requires golaravel v1.27.0 and gofilament v1.60.0.

## [v0.7.0] - 2026-12-01

### Added
- **White-label** (`partners`, phase 7):
  - **Brands:** partner brands (`SaveBrand`, validated): name, logos, favicon, colours, font, support contacts, email sender, invoice footer, custom domain.
  - **Who may brand:** every partner (`Settings.WhiteLabelForAll`) or tiers with `Tier.WhiteLabel`. Staff can block a brand (`BlockBrand`), and suspended partners lose theirs.
  - **Custom domains:** verified by a DNS TXT record (`VerifyDomain`, `DomainRecord`, `Options.LookupTXT`), one partner per domain.
  - **Resolution:** `BrandForTenant` (the customer's partner, or that partner's distributor; never agents), `BrandForPartnerTenant` and `BrandForHost` (cached).
  - **Emails and invoices:** `EmailSender` for customers' emails. Partners' invoice issuers carry their brand name, logo and footer.
  - **Uploaded images:** logo, dark logo and favicon can be uploaded (gofilament upload fields on a golaravel storage disk, `Options.BrandDisk`), or given as an address, which wins. SVG is refused. Uploads resolve to the disk's URL, absolute on invoices.
  - **Serving custom domains:**
    - `Options.Domains` (a `DomainProvisioner`) serves verified domains on the app's hosting; `GopleskDomains` adds them as Goplesk aliases with the app's domain token;
    - failures are retried hourly by `RunDue` or with *Try again*;
    - changing a domain or terminating the partner stops serving it;
    - `DomainTarget` gives the CNAME partners create.
- **Screens:**
  - `panels.WhiteLabel` brands any panel (web and Flutter) by host, then tenant.
  - Resellers and distributors get *Brand*, with domain verification.
  - Staff get *Block brand* and *Allow brand*, the tier's *Own brand*, and the white-label-for-everyone setting.

### Changed
- Requires gofilament v1.59.0 (web pages use the per-request brand). Serving domains with `GopleskDomains` needs Goplesk v1.6.0 (app domain aliases).

## [v0.6.0] - 2026-12-01

### Added
- **Automated partner payouts** (`partners`, phase 6), through golaravel's payout drivers (Stripe Connect, PayPal Payouts, manual transfer):
  - **Accounts:** partners set up a payout account on a payout gateway (`SetUpPayoutAccount`, `PayoutFields`, `PayoutOnboardingLink`, `SyncPayoutAccount`). The gateway's account status completes the payout-account onboarding step.
  - **Batches:** `CreatePayoutBatches` makes draft batches per gateway, of partners due at least their threshold with an active account (it also returns who was skipped and why). `SendPayoutBatch` and `CancelPayoutBatch` send or cancel them.
  - **Ledger:**
    - batched amounts move to `partner:{id}:in_transit` at once;
    - payout events settle them (paid → cash; failed or canceled → back to payable; returned → owed again), with idempotent keys, and a retry after a failure is reserved again;
    - `Balances` gains `InTransit`.
  - **Payouts made elsewhere:** payouts sent from the payments screens are tracked too. `partners.payout.updated` and `partners.payout_account.ready` fire.
- **Screens:**
  - partners get *Payout account* (set up, finish at the gateway, check status) and a status on each payout;
  - staff get *Partner payout batches* (create, review, approve and send, cancel).

## [v0.5.0] - 2026-12-01

### Added
- **Changing partner** (`partners`, phase 5):
  - **Requests:** the customer goes direct, a reseller asks to take a customer over (consent needed), or staff move one or all of a partner's customers.
  - **Disputes:** the old partner can dispute; staff resolve the dispute.
  - **Timing:** a move happens at the next renewal (completed before it, via the new `Billing.BeforeRenewal`) or immediately, with the period split between the partners.
  - **On completion:** the partner of record, billing and the old partner's access all move.
- **Delegated admin access (GDAP-style):**
  - resellers ask for a role for some days; customers approve, decline or revoke;
  - access expires, and ends on a change of partner or termination;
  - signed tokens (`DelegationToken` / `VerifyDelegation`).
  - `panels.DelegatedAccess` wires the customers' panel to gofilament's new `Panel.DelegatedAccess`, and resellers get *Open their panel*.
- **Screens:**
  - Reseller: Transfers and Customer access, plus *Ask for access* and *Open their panel* on customers.
  - Customer: transfers and access in *Your partner*, and *Leave this partner*.
  - Staff: Transfers and Delegated access, *Move all customers*, and the immediate-transfer and access-length settings.

### Changed
- Requires gofilament v1.58.0 (delegated sessions).

## [v0.4.0] - 2026-12-01

### Added
- **Partner-billed subscriptions** (`saas`):
  - `Subscription.BilledTo` and `SubscribeRequest.BilledTo` bill a subscription to a partner, so the customer is never invoiced.
  - Events: `EventPeriodStarted` for each paid period, and `EventPlanChanged` with the price and period it moved from.
  - `SetBilledTo` moves a subscription to direct billing, or to a partner.
  - `Billing.IssuerID`.
- **Resellers who bill their own customers, and distributors** (`partners`, phase 4):
  - **Cost:** price lists from the platform or a distributor, for everyone, a tier or a partner; otherwise list price less the tier discount.
  - **Charges:** each period of a partner-billed subscription is charged at cost, up the chain (reseller, then distributor). Mid-period changes are prorated.
  - **Statements:** a monthly consolidated invoice per seller, buyer and currency, issued by the platform or by the distributor's own issuer. Due dates follow the tier's payment terms.
  - **Credit and overdue:** credit limits per partner or tier; suspension when a statement is overdue past a grace period, lifted when it is paid; an at-risk event for its customers; `MoveToDirect`.
  - **The reseller's own billing:** its own prices; invoices to its customers from its own issuer; signed pay links through its own gateway, with the payment recorded.
  - **Distributors:** they invite their own resellers, keep price lists for them, and record their payments.
  - **Tax:**
    - a reseller's own tax (or `Options.CustomerTax`) on its invoices to customers;
    - `Options.StatementTax` on the platform's statements;
    - a distributor's own tax on its statements.
  - **Paying statements by card:** `CardLink` and `SaveCard`. Statements are charged when issued and retried daily, up to 4 tries; the failure event fires once per payment.
  - **Paying statements from a prepaid balance:** `TopUp` (a prepayment invoice) or `RecordTopUp`. It is a ledger balance that pays statements as far as it goes, and orders past it are refused.
- **Screens:**
  - Super admin: Price lists and Partner statements; billing mode, distributor and credit limit on the partner edit form; *Move customers to direct billing*; reseller hold and grace settings.
  - Reseller panel: My prices, Bills, Customer invoices and a payment gateway setting for partner-billed resellers; Earnings, Payouts and Statement only for platform-billed ones.
  - `panels.Distributor`: Resellers, Price lists, Statements, Reseller statements.
  - A *Payment* screen for partners who pay (card, how they pay, top up) and tax fields on their profile. Staff can record a top-up and set how a partner pays and its tax.

### Fixed
- Saving a partner's profile without some fields no longer clears them (it cleared the partner's tenant when the field wasn't sent).
- The billing mode field was missing from the super admin's partner edit form.

## [v0.3.0] - 2026-12-01

### Added
- **Resellers where the platform bills** (`partners`, phase 3):
  - **Billing mode** per reseller: `platform_bills`, with `partner_bills` reserved for the next phase. It is set when approving or on the partner.
  - **Customer invitations with consent.** The customer accepts or declines in its own panel. Accepting makes the reseller its partner of record, replacing an agent.
  - **Customers the reseller creates,** through `Options.ProvisionCustomer`.
  - **Ordering for customers:** order, change plan, cancel and resume, at list price, billed by the platform.
  - **Margin:** the tier discount of every paid invoice, with a hold period, clawback, the ledger, payouts and statements shared with commissions. It counts toward tier reviews.
- **Screens:**
  - `panels.Reseller` for the reseller's own panel: Customers (with order actions and pay links), Invitations, Earnings, and the shared program, agreements, payouts and statement screens.
  - `panels.CustomerPartner` for the customer's panel: *Your partner*, to accept or decline a reseller.
  - The super admin approval and edit forms pick the billing mode. Commissions show whether each one is a commission or a margin.

## [v0.2.0] - 2026-12-01

### Added
- **Partner programs** (`partners`), for distributors, resellers and agents:
  - **Applications:**
    - open sign-up or invitation per kind, a public form with extra fields;
    - a review queue with duplicate checks (email domain, tax ID, payout account);
    - approve with a starting tier, or reject with a reason and a waiting period.
  - **Onboarding:** a checklist per kind (agreement, profile, payout account, training ...). Partners become active when the required steps are done.
  - **Agreements:**
    - versioned Markdown templates with variables, per kind, tier or partner (custom terms);
    - required versions with a deadline that restrict partners until they accept;
    - clickwrap acceptance records (rendered text, SHA-256, user, IP, user agent) and countersigning.
  - **Tiers:**
    - benefits, and criteria on revenue, customers, certification or time in the program;
    - monthly or quarterly reviews (upgrade at once, downgrade after warnings);
    - manual pins, and progress to the next tier.
  - **Agents:**
    - referral codes and `/r/{code}` links, a first- or last-touch attribution cookie;
    - attribution at signup with self-referral checks and flags;
    - one partner of record per customer (a reseller replaces an agent).
  - **Commissions:**
    - programs of rules (percent or flat; first payment, recurring N months or lifetime; per plan and tier);
    - a commission on every paid invoice, with a hold period;
    - reversal and clawback on refunds and credit notes, carried forward when negative.
  - **Money:** manual payouts, balances, statements and due payouts, all in golaravel's double-entry ledger (`RepairLedger` reposts safely).
  - **Stores:** a memory store, and a SQL store for SQLite, MySQL and Postgres.
- **Screens** (`panels`):
  - `PartnersAdmin` for the super admin: Applications, Partners, Invitations, Tiers, Agreements, Acceptances, Commission programs, Commissions, Partner payouts, Program settings, and a dashboard widget.
  - `Agent` for the partner's own panel: My program, Agreements, Referral links, Customers (masked), Commissions, Payouts, Statement, and balance and next-tier widgets.

## [v0.1.0] - 2026-12-01

Built on golaravel v1.26.1 and gofilament v1.57.0.

### Added
- **Billing core** (`saas`):
  - **Plans:** plans whose feature values apply to their tenants (`FeaturePlans`), and prices per currency and interval, optionally per seat.
  - **Collection:** by saved card, a gateway-run subscription, or invoice.
  - **Customers:** one per tenant, with a credit balance.
  - **Subscriptions:**
    - trials;
    - prorated upgrades, and downgrades at renewal or as credit;
    - interval changes;
    - cancel now or at period end, and resume.
  - **Billing run:** `RunDue` renews, ends trials, retries and ends subscriptions. Concurrent runs bill once. Dunning cancels after the last retry and writes off the invoice.
  - **Invoices:** every period, plan change and credit is an invoice through golaravel's `pkg/invoice`.
  - **Signed links:** for saving a card, paying an invoice, finishing a gateway checkout and viewing an invoice (`Routes`).
  - **Events and metrics:** billing events, plus metrics (MRR, subscriptions by status, churn).
  - **Stores:** a memory store, and a SQL store for SQLite, MySQL and Postgres.
- **Screens** (`panels`):
  - `Admin`: a dashboard, Plans (one field per feature), Prices, Customers, Subscriptions and Invoices, with their actions.
  - `Customer`: the tenant's Subscription, Plans and Invoices.
