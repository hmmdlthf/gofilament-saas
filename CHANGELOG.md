# Changelog

All notable changes to **gofilament-saas** are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.0.0/), and versions follow [Semantic Versioning](https://semver.org/).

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
