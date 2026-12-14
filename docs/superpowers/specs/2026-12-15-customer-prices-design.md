# Customer prices for resellers

Status: approved 15 Dec 2026.

## Why

A reseller who sets its own prices (billing mode `partner_price`) sells one way to everyone today. Real deals differ by
customer: an installer charges one customer for hardware and set-up and another nothing; a big customer gets a lower
monthly price. Resellers need a price per customer, falling back to their own default and then to ours.

## What it does

- **Three levels, per amount.** For each plan price, the monthly amount and the setup fee are each taken from the first
  that is set: this customer's price, the reseller's default (`SetSellPrice`), our list price.
- **Fixed amounts only.** The setup fee can be anything from 0; the amount can't be below the reseller's wholesale
  amount (the same floor as its defaults; billing never charges below it).
- **The setup fee** is charged on a customer's first invoice of a plan, as today. A customer setup fee applies as soon
  as it is set; changing it later only reaches plans the customer orders afterwards.
- **A monthly change** for an existing customer starts at a renewal at least `PriceNoticeDays` away and the customer is
  told (`EventPriceChanged`), like a change of the default. Set before the customer subscribes, it applies from the
  first invoice.
- **Money is unchanged:** we invoice, keep wholesale, the reseller gets the rest and the whole setup fee less the card
  fee; a distributor's reseller still earns its distributor cost less wholesale.
- **Only `partner_price` resellers,** distributors' resellers included. For `partner_bills` nothing changes.
- When a wholesale change puts a customer's amount below the floor, it is raised like the defaults are (staff told).

## What resellers see

- **Customer prices** screen next to Your prices: one row per customer and plan price with its own price or setup fee
  ("Your default" where not set). Add picks the customer and the price; each amount is optional (empty = use your
  default). Deleting the row goes back to the defaults.
- **Order** on Your customers gets two optional fields, "Price for this customer" and "Setup fee for this customer",
  saved as the customer's prices before the subscription is made, so the first invoice uses them.

## How

- `Attribution.Prices map[priceID][]CustomerPrice`, a history like `Partner.SellPrices`. `CustomerPrice{Amount,
  SetupFee int64; OwnAmount, OwnSetupFee bool; At; By}`; a step with neither own clears.
- `Manager.SetCustomerPrice(ctx, partnerID, tenantID, CustomerPriceRequest{PriceID; Amount, SetupFee *int64; By})`,
  `Manager.CustomerPrices(ctx, partnerID)` for the screen.
- The pricer applies the customer step after the reseller's default: the amount by the same notice rule as defaults,
  the setup fee from the newest step.
- `OrderRequest` gets `Amount, SetupFee *int64`.

## Approaches considered

1. **Per-customer history on the attribution (picked).** The attribution is already the customer-to-reseller link
   the pricer reads, so the lookup is one record and moving a customer to another partner drops their old prices.
2. A separate customer-price list record. More storage code and its own clean-up when a customer moves.
3. Percent of our or the default price. Dropped: the user wants fixed amounts only.

## Left out

- A staff screen: staff have no screen for resellers' default prices either; both can come together later.
- Agents setting their own setup fee (such a partner is a reseller with its own prices).
- Moving partners onto gofilament-affiliates: a later project, after the affiliate onboarding pieces.
