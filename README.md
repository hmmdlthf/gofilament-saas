# gofilament-saas

SaaS billing for [GoFilament](https://github.com/hmmdlthf/gofilament) apps, built on [golaravel](https://github.com/hmmdlthf/golaravel)'s payments, invoices and features. Partner programs come later.

- **Plans and prices.** A plan's feature values apply to every tenant on it, through golaravel's features plan layer.
- **Customers and subscriptions:**
  - trials, seats, and prorated upgrades;
  - downgrades at renewal, or as credit;
  - cancel at period end, and resume.
- **Three ways to collect:**
  - a saved card the module charges each period;
  - a subscription the gateway runs (Stripe Billing, PayPal, PayHere Recurring);
  - invoices paid by any means.
- **A billing run** renews, ends trials and retries failed payments (dunning). It never bills a period twice, even when runs overlap.
- **Invoices** for every period, plan change and credit (golaravel `pkg/invoice`).
- **Screens:**
  - a super admin panel: dashboard (MRR, churn), plans with feature values, prices, customers, subscriptions, invoices;
  - billing screens in the tenants' own panel: subscription, plans, invoices, card, pay. They work in the Flutter admin too.

See **[docs/billing.md](docs/billing.md)**.

```go
billing, _ := saas.New(saas.Options{Store: store, Payments: payments, Invoices: invoices, IssuerID: iss.ID,
	GatewayID: "stripe", Events: ev, LinkKey: key, BaseURL: "https://app.example.com"})
feats, _ := features.New(features.Options{DB: db, Plans: billing.FeaturePlans()})
billing.UseFeatures(feats)
billing.Routes(app.Router)
panels.Admin(central, billing)
panels.Customer(appPanel, billing)
// every few minutes: billing.RunDue(ctx)
```

## Install

The module path is `github.com/golaravel/gofilament-saas`, served from this repository. Its dependencies are served from `github.com/hmmdlthf` the same way:

```
require github.com/golaravel/gofilament-saas v0.1.0

replace github.com/golaravel/gofilament-saas => github.com/hmmdlthf/gofilament-saas v0.1.0
replace github.com/golaravel/gofilament => github.com/hmmdlthf/gofilament v1.55.0
replace github.com/golaravel/golaravel => github.com/hmmdlthf/golaravel v1.25.2
```

## Status

This is phase 1 of [the SaaS billing & partners plan](https://github.com/hmmdlthf/gofilament/blob/main/docs/plans/saas-billing-and-partners.md): the billing core. The next phases add:

- partner programs: agents, resellers and distributors;
- partner panels;
- commissions;
- partner payouts.
