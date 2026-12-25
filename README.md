# gofilament-saas

SaaS billing for [GoFilament](https://github.com/hmmdlthf/gofilament) apps, built on [golaravel](https://github.com/hmmdlthf/golaravel)'s payments, invoices and features. It works with the partner programs of gofilament-affiliates.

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

- **Partner programs** for agents, resellers and distributors come from [gofilament-affiliates](https://github.com/hmmdlthf/gofilament-affiliates), which runs on this billing: commissions, margins, statements, payouts, white-label and delegated access. See [its guide](https://github.com/hmmdlthf/gofilament-affiliates/blob/main/docs/partners.md). Tree billing is there too.
- **AI connector tools** (read-only, for gofilament `Panel.MCP`): billing for the super admin and for a workspace. See [docs/ai-tools.md](docs/ai-tools.md).

<<<<<<< HEAD
See **[docs/billing.md](docs/billing.md)**.
=======
- **Accounting:** a journal and reports for the platform and for every partner, filled by billing, the partner program and the AI meter. See [docs/accounting.md](docs/accounting.md).

See **[docs/billing.md](docs/billing.md)** and **[docs/partners.md](docs/partners.md)**.

- **Tree billing:** each account in a tree bills the accounts directly below it, with proofs of payment and standing. See [docs/tree-billing.md](docs/tree-billing.md).
>>>>>>> origin/main

```go
billing, _ := saas.New(saas.Options{Store: store, Payments: payments, Invoices: invoices, IssuerID: iss.ID,
	GatewayID: "stripe", Events: ev, LinkKey: key, BaseURL: "https://app.example.com"})
feats, _ := features.New(features.Options{DB: db, Plans: billing.FeaturePlans()})
billing.UseFeatures(feats)
billing.Routes(app.Router)
panels.Admin(central, billing)
panels.Customer(appPanel, billing)
// every few minutes: billing.RunDue(ctx)

// partner programs, from gofilament-affiliates (partners, partnerpanels)
pm, _ := partners.New(partners.Options{Store: pstore, Config: partners.Config{Agents: true}, Billing: billing,
	Ledger: ledger.New(ledger.Options{Store: lstore}), Events: ev, BaseURL: "https://app.example.com"})
pm.Routes(app.Router)
app.Router.Use(pm.TrackReferrals)
partnerpanels.PartnersAdmin(central, pm)
partnerpanels.Agent(partnerPanel, pm)
// every few minutes: pm.RunDue(ctx); at signup: pm.AttributeHTTP(ctx, r, tenantID, email)
```

## Install

The module path is `github.com/golaravel/gofilament-saas`, served from this repository. gofilament is served from `github.com/hmmdlthf` the same way, and so is gofilament-affiliates; golaravel is `github.com/hmmdlthf/golaravel` and needs no `replace`:

```
require github.com/golaravel/gofilament-saas v0.18.0

replace github.com/golaravel/gofilament-saas => github.com/hmmdlthf/gofilament-saas v0.18.0
replace github.com/golaravel/gofilament => github.com/hmmdlthf/gofilament v1.95.0
replace github.com/golaravel/gofilament-affiliates => github.com/hmmdlthf/gofilament-affiliates v0.8.0 // after gofilament-saas v0.18.0
```

## Status

This covers phases 1 and 2 of [the SaaS billing & partners plan](https://github.com/hmmdlthf/gofilament/blob/main/docs/plans/saas-billing-and-partners.md):

- phase 1, the billing core;
- phase 2, the partner lifecycle and agents;
- phase 3, resellers where the platform bills;
- phase 4, resellers who bill their own customers, and distributors;
- phase 5, changing partner and delegated access;
- phase 6, automated partner payouts;
- phase 7, white-label.

The partner parts (phases 2 to 7) are in gofilament-affiliates since the release after v0.18.0.

The last phase adds a demo app and Flutter screens. The demo, Cloudly, is live at <https://saas-demo.gofilament.elridhma.com> (see [demo/README.md](demo/README.md)).
