# SaaS live demo ("Cloudly") — design

Phase 8 of the [SaaS billing & partners plan](https://github.com/hmmdlthf/gofilament/blob/main/docs/plans/saas-billing-and-partners.md): "demo app with all four panels, Flutter screens that need more than CRUD".

## Why

gofilament-saas has seven phases of billing and partner features but nothing anyone can try. The features (referral links, commissions on hold, payout batches, partner transfers, delegated access) are the kind people want to see working before they adopt them. A public live demo, next to the Apex Store demo, shows them end to end without anyone installing anything.

## Goals

- A public sandbox where a visitor can sign in as any of six seats with one click and see each panel with realistic data.
- The main flows work in the demo, not only the lists:
  - a customer buys or changes a plan;
  - a referral sign-up gives the agent a commission on hold;
  - staff run a payout batch;
  - a reseller orders for a customer;
  - a transfer waits for the customer's consent;
  - a reseller opens a customer's workspace through delegated access.
- Every panel is served in the Flutter admin, the way Apex Store is.
- The partner flows that need more than lists and forms are checked in Flutter, and whatever doesn't work there is fixed.
- Deployed to Goplesk by a workflow, like `gofilament/.github/workflows/demo.yml`.

## Non-goals

- No real money: golaravel's test driver only (`payment.TestDriver()`), for payments and payouts. (`paymenttest` is a test harness and cannot run in the server.)
- No mail and no sign-up. The demo logins are the only way in.
- No database: in-memory stores, reset every hour.
- Tree billing (`treebill`) stays out of this demo. It is a separate model with its own panels.
- Not a template for production apps. Code comments say where a real app differs.

## Anti-goals

- A visitor's action must never affect what the next visitor sees for long: the hourly reset is the bound, and nothing persists past it.
- The demo must not look broken from an empty state: every seat opens on screens with data.
- It must not send anything outward: no mail, no webhooks to outside hosts, no payment gateway calls.

## Constraints

- It lives in gofilament-saas as `demo/` (its own `main` package), on the `feat/demo` branch.
- gofilament-saas pins gofilament v1.68.0 and golaravel v1.33.0. **My call: the first step bumps it to gofilament v1.90.0 and golaravel v1.43.0**, as its own PR. The Flutter client has to come from a gofilament release, and any Flutter fixes will be later releases. Keeping the Go side on v1.68.0 would put the client and the server API on different versions.
- Sandbox rules match Apex Store's (`gofilament/demo/sandbox.go`): bodies capped at 1 MB, per IP 300 requests a minute of which 40 may be writes, `X-Robots-Tag: noindex`.
- The data comes from a generated seed that is the same on every reset.

## Approaches

1. **Public live demo with four panels in one binary** (picked). It is what Phase 8 asked for, and it reuses the Apex Store pattern (embedded Flutter build, sandbox middleware, hourly reset, Goplesk deploy). It costs a deploy, a domain and abuse limits.
2. **Local example only** (`go run ./demo`, no hosting). It's smaller, but nobody can see it without cloning, which misses the reason for the demo.
3. **Add SaaS to the Apex Store demo.** It reuses the existing deployment, but it mixes two products in one demo, and the Apex demo has no tenants, while SaaS needs several.

## The design

### What a visitor sees

- **Start page (`/`):** what Cloudly is, the six seats as buttons, and a line saying the data resets every hour.
- **Panels.** My call: five panels, not four. `panels.Agent` and `panels.Reseller` register the same resource slugs and don't check the partner's kind, so they can't share a panel. `docs/partners.md` also gives each kind its own panel.

| Path | Panel | Seats | Built with |
|---|---|---|---|
| `/platform` | Super admin | Platform admin | `panels.Admin`, `panels.PartnersAdmin` |
| `/app` | Customer workspace | Customer owner (direct), customer owner (reseller's client) | `panels.Customer`, `panels.CustomerPartner`, `panels.DelegatedAccess` |
| `/agent` | Agent | Agent | `panels.Agent` |
| `/reseller` | Reseller | Reseller | `panels.Reseller`, `panels.WhiteLabel` |
| `/distributor` | Distributor | Distributor | `panels.Distributor` |

- **Sign-in:** each panel's sign-in screen has one-click demo buttons (`DemoLogin` in Flutter) for its seats. The start page links to each panel's login with the seat preselected.
- **Flutter:** each panel runs in the Flutter admin (one web build; it reads the panel path from the URL).

### The seed

It's generated the same way every time, and its dates are relative to "now" so the data always looks current:

- three plans (Starter, Team, Business) with monthly and yearly prices, and features that differ by plan;
- about 30 customers on mixed plans and states (trial, active, past due, cancelled);
- invoices for about the last six months;
- three partners:
  - an agent on the Silver tier, with referral links, clicks, sign-ups, commissions both on hold and paid, and a statement;
  - a reseller where the platform bills, with five clients, one pending invitation and a margin;
  - a distributor with one reseller under it and a consolidated statement;
- one transfer waiting for the customer's consent, and one delegated-access grant;
- a payout account per partner on the test payout driver, one of them still at "Finish setting up";
- one draft payout batch for staff to review and send.

### Flows that must work in the demo

- **Plans:** a customer upgrades from Starter to Team, sees the prorated invoice, and pays it with the test card.
- **Referrals:** the agent copies a referral link and opens it in a private window. The start page has a small "Try a sign-up" form that only works in the demo. It takes a company name and a plan, creates the customer, and pays the first month at once with the test card. This is my call: a commission is only created when an invoice is paid, so the form pays to make the commission appear. The agent then sees the sign-up on the link and a new commission on hold. Commissions from test payments are marked test and don't count toward tiers, so the agent's Silver tier and earlier paid commissions come from the seed, written as live records.
- **Payouts:** staff send the draft batch, the test driver settles it, and the partner sees the payout as paid.
- **Reseller ordering:** the reseller orders a plan for a client, and the margin shows in the reseller's ledger.
- **Transfers:** the customer accepts or disputes the pending transfer from their workspace.
- **Delegated access:** the reseller opens a client's workspace, with the delegated-session banner, and leaves.
- **Payout onboarding:** "Finish at the gateway" opens a small demo page, `/demo/onboard`, that stands in for the gateway, because the test driver has no page of its own. Its "Complete setup" button returns to the panel, and the account shows as verified. **Payouts** settle when their status syncs. Amounts ending in .13 fail on the test driver, which the seed can use for one failed payout.

### Flutter checks

Go through the flows above in the Flutter build, through a browser, as a person would. Fix anything that's only a client-side problem in `gofilament/flutter/gofilament_admin` (a gofilament PR and release), and server-side problems in gofilament-saas. In particular, check the flows that are more than lists and forms: accepting an agreement (clickwrap), transfer consent, delegated access and the share widget.

### Running and deploying

- `go run ./demo` serves everything on `PORT` (default 8080). Without the Flutter build, the start page and API still work, as in Apex Store.
- A `demo.yml` workflow builds the Flutter web app, embeds it, compiles a static Linux binary, uploads it to Goplesk and deploys it blue/green after `/healthz` answers.
- The domain is `saas-demo.gofilament.elridhma.com` (a DNS A record at the `elridhma.com` host is set by the owner before the first deploy).
- My call on when it deploys: `feat/demo` merges to `main` by PR, and the workflow deploys when a gofilament-saas release is published, or by manual dispatch, as Apex Store's does. The Goplesk app is `gofilament-saas-demo` on its own free port pair: not 8095/8096, which clash on that server, and not 8098/8099, which Apex uses. The builder checks the server's ports before the first deploy.
- The repo needs the same secrets as gofilament's demo workflow, plus a read token for gofilament if the module is private.

## Left to the builder

- Store wiring and module layout inside `demo/`.
- Exact seed numbers and names (keep them obviously fictional).
- How the hourly reset swaps state (rebuilding the stores and managers, as Apex Store rebuilds its data).
- Test coverage. At least:
  - the app builds and every panel answers;
  - each seat's sign-in works;
  - the seed passes the partners and billing invariants;
  - the main flows above work through HTTP.
