# Changelog

All notable changes to **gofilament-saas** are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.0.0/), and versions follow [Semantic Versioning](https://semver.org/).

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
