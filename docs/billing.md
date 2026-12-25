# SaaS billing (`saas`, `panels`)

See it working in the [live demo](../demo/README.md).

The billing core of a SaaS built on GoFilament. It covers:

- plans and prices that set each tenant's features;
- one billing customer per tenant;
- subscriptions with trials, proration and scheduled changes;
- a billing run that retries failed payments (dunning);
- invoices;
- a super admin panel, and billing screens in the tenants' own panel.

It is built on golaravel, so payments, invoices and features behave the same as everywhere else in the app:

| golaravel | used for |
|---|---|
| `pkg/payment` | collecting money: a saved card the module charges, a subscription the gateway runs, or a pay link |
| `pkg/invoice` | every period, plan change and credit is an invoice |
| `pkg/features` (plans) | a plan's feature values apply to the tenants on it |

---

## 1. Wiring

```go
// golaravel managers you already have
payments := payment.NewManager(payment.Options{Store: paymentStore, Encrypter: enc, BaseURL: base, Events: ev})
invoices := invoice.New(invoice.Options{Store: invoiceStore, Events: ev, PDF: invoice.ChromePDF("")})
iss, _ := invoices.SaveIssuer(invoice.ForPlatform(ctx), &invoice.Issuer{Party: invoice.Party{Name: "Acme Cloud Ltd", TaxID: "GB123"}, PaymentTermsDays: 14})

store, _ := saas.NewSQLStore(db, database.Postgres) // or MySQL, SQLite
_ = store.Migrate(ctx)

billing, _ := saas.New(saas.Options{
	Store: store, Payments: payments, Invoices: invoices,
	IssuerID:  iss.ID,
	GatewayID: "stripe",      // the default gateway of prices
	Events:    ev,            // the dispatcher the payment and invoice managers use
	LinkKey:   []byte(appKey), // signs card, pay and invoice links
	BaseURL:   base,
	Tax: func(ctx context.Context, c *saas.Customer) *invoice.Tax { return &invoice.Tax{Name: "VAT", Rate: 2000} },
})

// features: each tenant gets its plan's values
feats, _ := features.New(features.Options{DB: db, Plans: billing.FeaturePlans()})
billing.UseFeatures(feats) // plan forms check values against the registered features

billing.Routes(app.Router) // /billing/card, /billing/pay, /billing/checkout, /billing/invoice

panels.Admin(centralPanel, billing)   // super admin: plans, prices, customers, subscriptions, invoices, dashboard
// optional charts for its dashboard: money collected, new and lost subscriptions, subscriptions by plan
centralPanel.Widgets(panels.CollectedChart(billing), panels.GrowthChart(billing), panels.PlansChart(billing))
panels.Customer(appPanel, billing)    // tenants: their subscription, plans, invoices

// every few minutes: renewals, trial ends, retries, cancellations
schedule.Every(5*time.Minute, func() { billing.RunDue(ctx) })
```

- **The events dispatcher:** Billing listens on `Options.Events` for payment, saved-card, gateway-subscription and invoice events. Pass the same dispatcher to the payment and invoice managers (or leave all three on golaravel's global dispatcher).
- **Scope:** the module bills as the platform. It uses `payment.ForPlatform` and `invoice.ForPlatform`, so managers with tenancy turned on work too.

## 2. Plans and prices

```go
pro, _ := billing.SavePlan(ctx, &saas.Plan{Key: "pro", Name: "Pro", Public: true, TrialDays: 14,
	Features: map[string]any{"users.max": 20, "reports": true}})
monthly, _ := billing.CreatePrice(ctx, saas.Price{PlanID: pro.ID, Currency: "USD", Amount: 2900})
yearly, _ := billing.CreatePrice(ctx, saas.Price{PlanID: pro.ID, Currency: "USD", Amount: 29000, Interval: saas.Yearly})
seats, _ := billing.CreatePrice(ctx, saas.Price{PlanID: pro.ID, Currency: "USD", Amount: 900, PerSeat: true})
```

- **Feature values:** a plan's `Features` become the plan layer of golaravel's features: *tenant override ?? plan value ?? default*. The admin's plan form has one field per registered feature.
- **Plan visibility:** **Public** plans are offered to tenants. Others are assigned by staff. **Archived** plans and prices take no new subscribers, and current ones keep them.
- **Prices are never edited**, because subscribers renew at them. Archive a price and add a new one.
- **Setup fees:** `Price.SetupFee` is charged once per customer, as a "Setup fee" line on its first invoice (after a
  trial, the first paid one). Moving to a price with a higher fee charges the difference; downgrades refund nothing; a
  customer back within `Options.SetupWindow` (default 365 days) of its last invoice pays nothing again; voiding an
  invoice gives its setup fee back. Ordinary renewals never owe one, so `SetPriceSetupFee` (the *Setup fee* action)
  only affects new subscriptions and plan changes.
  Gateway-run prices can't have one, and partner-billed subscriptions are charged none. Lines are tagged
  `Meta["fee"]` = `setup` or `recurring`, which partner commissions read.

### Add-ons paid once

An add-on with a one-time price (`AddonPrice.Once`) is bought with `BuyAddon`, or the Buy button on the customer's
Add-ons screen. That issues an ordinary invoice. Once it is paid the customer owns the add-on (`Customer.OwnedAddons`)
and `FeaturePlans` gives its features with every later plan or subscription, without billing it again. A customer still
needs a live subscription to use it. A plan that already has the add-on's features doesn't need it.

Staff can give one away: add it to the subscription's add-ons. A credit note doesn't take a bought add-on back.

### Limited-time offers

An offer is a lower price for new customers that lasts some months: "LKR 1,500 a month for a year, if you sign up by
Friday". Staff make them on the **Offers** screen, or your app does:

```go
offer, _ := billing.SaveOffer(ctx, &saas.Offer{Key: "christmas", Name: "Christmas offer", Months: 12, Public: true,
	EndsAt: friday, Deals: []saas.OfferDeal{{PriceID: monthly.ID, Kind: saas.DealPrice, Value: 150000}}})
billing.LiveOffers(ctx)                                  // the public ones open now, for a pricing page
billing.SetOfferEnd(ctx, offer.ID, friday.Add(24*time.Hour)) // extend it, also after it closed
sub, err := billing.Subscribe(ctx, customer.ID, saas.SubscribeRequest{PriceID: monthly.ID, OfferID: offer.ID})
```

- **One closing time for everyone** (`EndsAt`). `Subscribe` refuses a closed, paused or full offer with `ErrOffer`.
  Pass `OfferSeen`, when the customer opened your form, to accept a form sent just after closing. Only pass a time your
  server signed.
- **The subscription keeps a copy** (`Subscription.Offer`). Changing, extending or closing the offer never changes what
  someone already has.
- **The months count from the first bill**, after a trial. A period that starts within them gets the offer price; the
  bill shows the normal price and the discount on its line. So a yearly price gets it on its first bill.
- Only the plan's price is lowered, not add-ons or setup fees. Prices a gateway runs can't be in an offer.
- Subscriptions billed to a partner and those `UsePricer` prices don't get it. Commissions follow what the customer pays.
- Changing to another plan in the offer uses that plan's offer price, and a plan outside it is at its normal price.
  Moving between monthly and yearly after the first offer bill ends the offer.
- `EventOfferEnding` fires 30 and 7 days before the price goes back to normal (`Options.OfferNotices`): email the customer.
- Staff can give an offer to an existing subscription, from its next bill (`GiveOffer`), and end one (`EndOffer`).

### How a price is collected

| `Collection` | How | Plan changes | Trials |
|---|---|---|---|
| `card` (default) | The customer saves a card once. Each period is invoiced and the card charged by the billing run. Any gateway that saves cards works (Stripe, PayHere, the test gateway). | Prorated, right away | yes |
| `gateway` | The gateway runs the subscription (Stripe Billing, PayPal, PayHere Recurring). Each renewal it reports becomes a paid invoice. | Through a new checkout: the current subscription runs until the customer finishes it, then it's replaced | no |
| `invoice` | An invoice each period, paid by any means: a pay link, bank transfer, or a payment recorded by staff. Overdue invoices go through dunning. | Prorated | yes |

## 3. Subscriptions

```go
customer, _ := billing.EnsureCustomer(ctx, saas.Customer{TenantID: "acme", Name: "Acme Ltd", Email: "billing@acme.test"})
sub, err := billing.Subscribe(ctx, customer.ID, saas.SubscribeRequest{PriceID: monthly.ID})
```

A customer has one live subscription at a time. Statuses:

| Status | Meaning | Plan applies |
|---|---|---|
| `incomplete` | waiting for the first payment: a card to be saved, or a gateway checkout | no |
| `trialing` | in the free trial | yes |
| `active` | paid up | yes |
| `past_due` | a payment failed and is being retried | yes (grace) |
| `canceled` | ended early, or dunning gave up | no |
| `ended` | ran out after a cancel at period end | no |

- **Card, no card yet:** the subscription is `incomplete` with its first invoice open. When the customer saves a card (`CardLink`), the invoice is charged.
- **Card, with a trial:** it starts `trialing`. At the end of the trial the first period is charged. With no card it goes `past_due`, and adding a card recovers it.
- **Gateway:** `incomplete` until the customer finishes the checkout at `CheckoutLink(sub.ID)`.

### Changing plan

```go
billing.ChangePlan(ctx, sub.ID, saas.ChangeRequest{PriceID: yearly.ID})
billing.ChangePlan(ctx, sub.ID, saas.ChangeRequest{Quantity: 12})                       // seats
billing.ChangePlan(ctx, sub.ID, saas.ChangeRequest{PriceID: basic.ID, AtPeriodEnd: &no}) // downgrade now
```

- **Upgrades** happen now. The unused time on the old price is credited, and the rest of the period at the new price is invoiced and charged. The period doesn't move.
- **Downgrades** wait for the next renewal unless `AtPeriodEnd` is false. Then the difference becomes **credit** (`Customer.Credit`) that comes off the next invoices. On priced lines
  (`UsePricer`) the credit keeps its cost (`Customer.CreditCosts`), and the credit line on the next invoice carries
  it (`LineCost`, `LineUpstream`).
- **Money off for another reason** (a gift, a reward): `Billing.AddCredit(ctx, tenant, "LKR", 150000, "gift:42", "note")`.
  The key makes it safe to repeat. Credit comes off subscription invoices as *Account credit*; voiding an invoice gives
  it back. Subscriptions a gateway runs are charged in full, so their credit waits. Don't give it to customers a partner
  bills or prices: it would come out of the partner's margin.
- **A change of interval** (monthly to yearly) credits the unused time and starts a new period now.
- **Trialing** subscriptions just switch.

### Cancel

`Cancel(ctx, id, atPeriodEnd, reason)`:

- **At period end:** the customer keeps the plan until the period ends, and `Resume` undoes it.
- **Now:** ends the subscription immediately (staff only on the screens).
- **Gateway subscriptions:** they are canceled at the gateway too.

### The billing run and dunning

`RunDue` renews subscriptions whose period ended. A scheduled change applies first, then the period is invoiced and, for cards, charged. It also ends trials, retries failed payments, and ends subscriptions canceled at period end.

- **Concurrent runs:** a run claims a renewal before it invoices, so two runs at once never bill a period twice. A claim from a run that died expires after ten minutes.
- **Dunning:** a failed renewal makes the subscription `past_due` and schedules retries (`Options.Dunning`, by default after 1, 3 and 5 days). When the last retry fails, the subscription is `canceled` and its invoice written off.
- **Recovering from dunning:** a new card, a payment through the pay link, or staff recording a payment brings it back to `active`. Staff can also **Retry payment** at once.

## 4. Links

Customers act on their billing from signed links. They are valid for 7 days and served by `Routes`:

| Link | Does |
|---|---|
| `CardLink(customerID)` | saves (or replaces) the card at the gateway |
| `PayLink(invoiceID)` | pays an open invoice through a checkout |
| `CheckoutLink(subID)` | finishes a gateway subscription's checkout |
| `InvoiceLink(invoiceID)` | the invoice's printable page |

The customer screens and the admin screens show them. Put them in emails too.

## 5. Screens

**`panels.Admin(panel, billing)`**, for platform staff:

| Screen | What it does |
|---|---|
| Dashboard | MRR per currency, paying subscriptions, trials, past due, and churn and new subscriptions over 30 days |
| Plans | name, key, visibility, trial, and a field per feature |
| Prices | plan, currency, amount, interval, per seat, how it's collected and by which gateway; Archive and Restore |
| Offers | limited-time prices: plans, months, opening and closing time, limit; Extend, Pause, Resume, Close now |
| Customers | details, plan and status, card on file, credit and card link, with Subscriptions and Invoices tabs |
| Subscriptions | subscribe a customer; Change plan, Cancel (now or at period end), Keep, Retry payment, Give an offer, End the offer, pay and checkout links; badge for past due |
| Invoices | every customer invoice; Open, Pay link, Record payment (bank transfer), Void, Credit note |
| Payments to confirm | only with `Options.Proofs` (section 7): the payments customers reported; Open receipt, Confirm, Reject; badge for those waiting |

An app with a tenant screen of its own can show all this per tenant instead of on separate Customers and Subscriptions
screens. The screen's record ids must be the tenant keys billing uses:

```go
tenants.Relations(append([]filament.RelationManager{users}, panels.TenantTabs(billing)...)...)
panels.Admin(central, billing, panels.AdminOptions{OnTenant: true})
```

`AdminOptions.Location` is the time zone offers' times are shown in, and `OfferLink` the sign-up link staff can copy.

The tabs are **Subscription** (Add starts one), **Invoices** and **Billing contact**. Who may change them follows the right to edit
the tenant. `panels.TenantPlan` gives the plan and what happens next for a column of the tenants list.

**`panels.Customer(panel, billing)`**, for tenants, in their own panel (the tenant is `ctx.Tenant()`):

| Screen | What it does |
|---|---|
| Subscription | Change plan, Cancel at period end, Keep my plan, Card, Pay now, Finish checkout |
| Plans | the public plans; **Choose** subscribes, or changes the plan |
| Invoices | the tenant's invoices: Open and Pay |
| Buy AI credits | only with `panels.CreditPacks` (section 6) |

These are ordinary resources, so the Flutter admin gets them too.

## 6. Packs of AI credits

`Billing.SellCredits(meter)` sells the packs of a golaravel credits meter (`pkg/ai/credits`), whose accounts are the
tenants. The packs and their prices are the meter's settings, which staff edit on gofilament's `aicredits` screens.

```go
sales := billing.SellCredits(meter)
panel.Resource(panels.CreditPacks(billing, sales, panels.CustomerOptions{}, nil))
```

- **Buy** issues an ordinary invoice, with the platform's tax, that shows on every invoice screen. The credits are added
  when it is paid, by a pay link or a recorded bank transfer, and only once.
- A pack without a price in the customer's currency isn't offered.
- Buying the same pack again returns the unpaid order. If staff changed the pack since, the old order is voided.
- `CancelOrder` voids an unpaid order.
- `Settle` adds the credits of a paid order that were missed. The screen calls it.
- A credit note doesn't take credits back. Do that with an adjustment on the meter.

To sell credits by the month, make an add-on with a feature that your meter's `Free` reads.

## 7. Payments customers report

A customer who pays by bank transfer tells you: the amount, the reference, and photos or PDFs of the receipts. Staff check
the account and press **Confirm**, which records the payment on the invoice, or **Reject** with a reason. Give `Options` a
golaravel `proofs.Manager` that uses the same invoices:

```go
reported, _ := proofs.New(proofs.Options{Invoices: invoices, Store: proofStore, Events: ev})
billing, _ := saas.New(saas.Options{ /* … */ Invoices: invoices, Proofs: reported})
```

Your pay page takes the customer's form and calls `billing.Proofs().Submit(saas.InvoiceContext(ctx), …)`. Then:

- `panels.Admin` adds **Payments to confirm**, and each invoice has a **Payments sent** tab. Whoever may list the
  resource (`CanViewAny`) may confirm and reject on it.
- An invoice can have several payments, each with its own receipts and its own decision. Staff can confirm another amount
  than the customer entered.
- While one waits, staff can't record a payment by hand or void the invoice on the screens, and the customer can't cancel
  the order it pays.
- The tenants' invoices show the same tab without the buttons, with the reason of a rejected payment.
- Accepting pays the invoice like any payment, so subscriptions, credit packs and add-ons follow.

## 8. Events

On `Options.Events`, with payload `saas.Event{Subscription, From, InvoiceID, Reason, At}`:

| Event | When |
|---|---|
| `saas.subscription.updated` and `saas.subscription.<status>` | every status change |
| `saas.subscription.renewed` | a period was paid |
| `saas.subscription.plan_changed` | a plan change applied, or was scheduled |
| `saas.subscription.payment_failed` | a charge failed: send the "update your card" email with `CardLink` |
| `saas.offer.ending` | an offer price ends soon: `At` is when, `Reason` the days left |

## 9. Testing

Everything runs against golaravel's test gateway with no account:

- cards save at once through its webhook;
- charges of an amount ending in **.13** are declined, which is how to test dunning;
- gateway subscriptions renew with `payment.TestWebhookBody(secret, ref, "renew")`.

Run `RunDue` with your own `Options.Now` to move through periods.

The SQL store is tested on SQLite, MySQL 8.4 and Postgres 17. That includes concurrent billing runs.
