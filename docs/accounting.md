# Accounting

`saasbooks` keeps the accounts of the SaaS and of its partners, on golaravel's `pkg/books`. The screens are gofilament's `pkg/accounting`.

```go
l := ledger.New(ledger.Options{Store: ledgerStore, Tenancy: true}) // tables of its own, not the partner program's
b := books.New(books.Options{Ledger: l, Settings: settingsStore, Chart: saasbooks.Chart})
acc, err := saasbooks.New(saasbooks.Options{
    Books: b, Invoices: invoices, Payments: payments, Events: dispatcher,
    Partners: partnerManager,                 // optional
    Wallets:  wallets, WalletOwner: shopName, // optional
    AI:       meter, AIProvider: "Anthropic", // optional
})
acc.Start(ctx, 10*time.Minute)
```

The platform's books are `books.ForPlatform(ctx)`, a partner's are `books.ForTenant(ctx, partner.TenantID)`.

## What is recorded

| What happened | Platform | Partner |
| --- | --- | --- |
| Invoice to a customer | Customers owe you / Subscriptions, AI credits, Setup fees, Tax | |
| It is paid | Bank, or Card payments on the way / Customers owe you | |
| Refund, credit note, void, never paid | Refunds; taken back; Bills never paid | |
| Partner earns | Commissions, or Partners' share of sales / Earnings on hold, then to pay out | Earnings on hold, then to receive / Commissions and margins |
| Payout | Earnings to pay out / on the way / Bank | Bank / Earnings to receive |
| Partner prepays | Bank or gateway / Prepaid by partners | Prepaid balance / Bank |
| Statement to a partner | Partner owes you / Sales to partners | Subscriptions you resell / Bills to pay |
| Partner's invoice to its customer | nothing: it isn't the platform's money | Customers owe you / Sales |
| A distributor's statement | nothing | both sides, in their own books |
| A sale paid into a shop's wallet | Card payments on the way / Customers' money in wallets, Fees on wallet sales | |
| It is sent on | Customers' money in wallets / Wallet payouts on the way / Bank | |
| Wallet refund, correction | the same taken back; Wallet corrections | |
| A day of AI calls | AI usage / AI provider, in US dollars | |

What the app can't know is entered by hand on the journal: paying the AI provider (money out for "AI provider"), hosting, fees, and card money arriving in the bank (a transfer).

## Rules

- Entries come from the state of the records, each with a key, so nothing is recorded twice and the first run brings in the history.
- Income counts on the day of the invoice. A yearly bill is not spread over the year. Orders (AI credits, add-ons, top-ups) count when they are paid.
- Invoices paid with test money are left out.
- A closed period stays closed: a late entry is dated the first open day, with its own date in the note.
- Money in wallets belongs to the shops, so it is a debt and never income. Only a fee you keep is income. What the gateway charges you is entered by hand, like other gateway fees.
- The partner program's ledger stays the source of balances and payouts. `saasbooks` only reads it.
