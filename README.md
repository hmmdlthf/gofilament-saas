# gofilament-saas

SaaS billing for [GoFilament](https://github.com/hmmdlthf/gofilament) apps, built on [golaravel](https://github.com/hmmdlthf/golaravel)'s payments, invoices, features and ledger, with partner programs for agents, resellers and distributors.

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

- **Partner programs** (`partners`):
  - applications by invitation or open sign-up, with a review queue and duplicate checks;
  - onboarding checklists;
  - versioned agreements with clickwrap acceptance records;
  - tiers reviewed on a schedule, with warnings before a downgrade and manual pins.
- **Agents:**
  - referral links and an attribution cookie;
  - self-referral checks;
  - commission programs and rules (percent or flat; first payment, recurring or lifetime);
  - a hold period, and clawback on refunds and credit notes;
  - automated payouts through Stripe Connect, PayPal Payouts or manual transfer, reviewed in batches, plus statements, all in golaravel's double-entry ledger;
  - a super admin section, and the partner's own panel.
- **Resellers** (the platform bills):
  - customer invitations with consent, and customers the reseller creates;
  - ordering for customers;
  - margin by tier discount;
  - a reseller panel, and *Your partner* in the customer's panel.
- **Resellers who bill their own customers, and distributors:**
  - price lists and partner cost;
  - monthly consolidated statements, credit limits and overdue suspension;
  - the reseller's own prices, invoices and gateway;
  - a distributor panel.
- **White-label:** partners' brands on their customers' panels, verified custom domains, email senders and invoices.
- **Changing partner and delegated access:**
  - transfers with consent, disputes and effective dates;
  - GDAP-style access to customers' panels, approved by the customer and time-limited.
- **AI connector tools** (for gofilament `Panel.MCP`): billing for the super admin and for a workspace (read-only), and each partner's customers, earnings and referrals; resellers manage their customers, distributors their resellers, and both their branding. A reseller's AI also works in client workspaces through their delegated access. See [docs/ai-tools.md](docs/ai-tools.md).

- **Accounting:** a journal and reports for the platform and for every partner, filled by billing, the partner program and the AI meter. See [docs/accounting.md](docs/accounting.md).

See **[docs/billing.md](docs/billing.md)** and **[docs/partners.md](docs/partners.md)**.

- **Tree billing:** each account in a tree bills the accounts directly below it, with proofs of payment and standing. See [docs/tree-billing.md](docs/tree-billing.md).

```go
billing, _ := saas.New(saas.Options{Store: store, Payments: payments, Invoices: invoices, IssuerID: iss.ID,
	GatewayID: "stripe", Events: ev, LinkKey: key, BaseURL: "https://app.example.com"})
feats, _ := features.New(features.Options{DB: db, Plans: billing.FeaturePlans()})
billing.UseFeatures(feats)
billing.Routes(app.Router)
panels.Admin(central, billing)
panels.Customer(appPanel, billing)
// every few minutes: billing.RunDue(ctx)

pm, _ := partners.New(partners.Options{Store: pstore, Config: partners.Config{Agents: true}, Billing: billing,
	Ledger: ledger.New(ledger.Options{Store: lstore}), Events: ev, BaseURL: "https://app.example.com"})
pm.Routes(app.Router)
app.Router.Use(pm.TrackReferrals)
panels.PartnersAdmin(central, pm)
panels.Agent(partnerPanel, pm)
// every few minutes: pm.RunDue(ctx); at signup: pm.AttributeHTTP(ctx, r, tenantID, email)
```

## Install

The module path is `github.com/golaravel/gofilament-saas`, served from this repository. gofilament is served from `github.com/hmmdlthf` the same way; golaravel is `github.com/hmmdlthf/golaravel` and needs no `replace`:

```
require github.com/golaravel/gofilament-saas v0.18.0

replace github.com/golaravel/gofilament-saas => github.com/hmmdlthf/gofilament-saas v0.18.0
replace github.com/golaravel/gofilament => github.com/hmmdlthf/gofilament v1.95.0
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

The last phase adds a demo app and Flutter screens. The demo, Cloudly, is live at <https://saas-demo.gofilament.elridhma.com> (see [demo/README.md](demo/README.md)).
