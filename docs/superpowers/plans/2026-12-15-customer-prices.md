# Customer prices Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Partner-price resellers can set a monthly price and setup fee per customer, falling back to their default and then to ours.

**Architecture:** A price history per customer on the `Attribution` (the customer-to-reseller link the pricer already reads); the pricer applies it after the reseller's default; a reseller screen and two order fields set it.

**Tech Stack:** Go, gofilament-saas `partners` and `panels`.

**Spec:** `docs/superpowers/specs/2026-12-15-customer-prices-design.md`

## Global Constraints

- Fixed amounts only; setup fee ≥ 0; amount ≥ the reseller's wholesale amount.
- Only `partner_price` resellers (distributors' resellers included).
- Amount changes for an existing subscription follow `PriceNoticeDays` and fire `EventPriceChanged`; setup fee steps apply at once.

## Review Focus

- A customer price set before the subscription exists → the first invoice uses it (TestCustomerPrices).
- Only the setup fee set → amount still the reseller default (TestCustomerPrices).
- Clearing (both nil) → back to defaults (TestCustomerPrices).
- A customer who isn't the reseller's → `ErrNotFound`/`ErrInvalid`, nothing saved (TestCustomerPricesRefused).
- Wholesale rise above a customer amount → raised, staff told (TestCustomerPriceFloor).

---

### Task 1: Engine

**Files:** Modify `partners/types.go`, `partners/prices.go`, `partners/resellers.go`; Test `partners/customerprices_test.go`

**Interfaces — Produces:**
- `type CustomerPrice struct { Amount, SetupFee int64; OwnAmount, OwnSetupFee bool; At time.Time; By string }`
- `Attribution.Prices map[string][]CustomerPrice` (json `prices,omitempty`)
- `type CustomerPriceRequest struct { PriceID string; Amount, SetupFee *int64; By string }`
- `func (m *Manager) SetCustomerPrice(ctx, partnerID, tenantID string, req CustomerPriceRequest) (*Attribution, error)`
- `type CustomerPriceRow struct { TenantID, CustomerLabel string; Price *saas.Price; Current CustomerPrice }`
- `func (m *Manager) CustomerPrices(ctx, partnerID string) ([]CustomerPriceRow, error)` — rows with an own amount or fee
- `OrderRequest.Amount, OrderRequest.SetupFee *int64` — saved via SetCustomerPrice before Subscribe

- [ ] Test `TestCustomerPrices`: priceCustomer-style reseller (default $120 / $300 setup, wholesale $80); attribute "acme" without subscribing; `SetCustomerPrice(SetupFee: 0)`; order Pro → first invoice total 12000 (no setup). Second customer "beta" with `Amount: 10000, SetupFee: 5000` via `OrderRequest` → invoice 15000. Clear beta (nil, nil) → `CustomerPrices` has only acme. Amount 7000 → `ErrInvalid`.
- [ ] Test `TestCustomerPricesRefused`: tenant attributed to another partner → error; partner_bills reseller → `ErrStatus`.
- [ ] Test `TestCustomerPriceFloor`: customer amount 9000, wholesale list to 9500 → customer's latest amount 9500 and an `EventFloorRaised`.
- [ ] Implement; pricer: after `SellPriceAt`, apply `customerAt(a, s, price, at, set)` — amount by the notice rule of `sellAt`, setup fee from the newest step at or before `at`. SetCustomerPrice on a live subscription with a different amount fires `EventPriceChanged`. `raiseToFloor` also raises customer amounts of p's attributions.
- [ ] `go test ./partners/ -run 'CustomerPrice' -v` passes; commit.

### Task 2: Screens and docs

**Files:** Create `panels/customerprices.go`; Modify `panels/reseller.go`, `panels/partners_test.go` (or new test), `docs/partners.md`, `CHANGELOG.md`

- [ ] Resource `customer-prices` ("Customer prices", after Your prices, visible when `partnerPrice`): columns Customer, Plan and price, Price ("Your default" if not own), Setup fee, Since; create form: customer select (the reseller's live partner-price customers), price select (prices it may sell), price and setup fee optional; edit the same two; delete clears.
- [ ] Order action form gets optional "Price for this customer" / "Setup fee for this customer", shown only for partner-price resellers.
- [ ] Panel test: POST customer-prices then GET list shows the row; commit.
- [ ] Full suite `GOWORK=off GOTMPDIR=$HOME/.cache/gotmp GOMAXPROCS=2 go test -count=1 -p 1 ./...`, gofmt, vet; commit docs.
