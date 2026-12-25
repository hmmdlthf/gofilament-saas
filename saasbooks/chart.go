// Package saasbooks keeps the accounts of a SaaS and of its partners with
// golaravel's pkg/books: it turns what billing, the partner program and the
// AI meter did into journal entries.
//
//   - The platform's books: invoices, payments, refunds and credit notes,
//     partners' earnings and payouts, prepaid balances, the money in
//     wallets, and what the AI provider charged.
//   - Each partner's books (agents, resellers, distributors): invoices they
//     sent, statements they received, their earnings and payouts, and their
//     prepaid balance.
//
// Entries come from the state of those records and are keyed by them, so
// Sync can run as often as wanted: it records what is missing, once, and the
// first run brings in the history.
package saasbooks

import (
	"github.com/hmmdlthf/golaravel/pkg/books"
	"github.com/hmmdlthf/golaravel/pkg/ledger"
)

// Accounts of the platform's books, next to the ones in pkg/books.
const (
	AIProvider       = "2100"
	PartnersOwed     = "2300"
	PartnersOnHold   = "2310"
	PartnersOnTheWay = "2320"
	PartnerPrepaid   = "2400"
	WalletsOwed      = "2500"
	WalletsOnTheWay  = "2510"

	Subscriptions     = books.Sales
	AICredits         = "4010"
	SetupFees         = "4020"
	PartnerStatements = "4030"
	WalletFees        = "4040"
	CollectedFor      = "4090"

	AICost      = "5000"
	Commissions = "5100"
	WalletFixes = "5300"
)

// Accounts of a partner's books.
const (
	EarningsOwed     = "1400"
	EarningsOnHold   = "1410"
	EarningsOnTheWay = "1420"

	CustomerSales = books.Sales
	Earnings      = "4100"
	Resold        = "5200"
)

// PlatformChart is the chart of accounts of the platform.
func PlatformChart() []books.Account {
	return books.WithAccounts(books.DefaultChart(),
		books.Account{Code: AIProvider, Name: "AI provider", Type: ledger.Liability,
			Help: "What you owe the AI provider. Below zero, you have paid ahead. Record money out to this account when you pay it."},
		books.Account{Code: PartnersOwed, Name: "Partner earnings to pay out", Type: ledger.Liability, Auto: true},
		books.Account{Code: PartnersOnHold, Name: "Partner earnings on hold", Type: ledger.Liability, Auto: true},
		books.Account{Code: PartnersOnTheWay, Name: "Partner payouts on the way", Type: ledger.Liability, Auto: true},
		books.Account{Code: PartnerPrepaid, Name: "Prepaid by partners", Type: ledger.Liability, Auto: true},
		books.Account{Code: WalletsOwed, Name: "Customers' money in wallets", Type: ledger.Liability, Auto: true,
			Help: "What customers paid your shops through your gateway. It belongs to the shops until you send it on."},
		books.Account{Code: WalletsOnTheWay, Name: "Wallet payouts on the way", Type: ledger.Liability, Auto: true},
		books.Account{Code: Subscriptions, Name: "Subscriptions", Type: ledger.Revenue},
		books.Account{Code: AICredits, Name: "AI credits sold", Type: ledger.Revenue},
		books.Account{Code: SetupFees, Name: "Setup fees", Type: ledger.Revenue},
		books.Account{Code: PartnerStatements, Name: "Sales to partners", Type: ledger.Revenue,
			Help: "Statements of partners that bill their own customers."},
		books.Account{Code: WalletFees, Name: "Fees on wallet sales", Type: ledger.Revenue, Auto: true},
		books.Account{Code: CollectedFor, Name: "Partners' share of sales", Type: ledger.Revenue, Auto: true,
			Help: "The part of customers' bills that belongs to the partner who set the price."},
		books.Account{Code: AICost, Name: "AI usage", Type: ledger.Expense, Direct: true, Auto: true,
			Help: "What the AI provider charges for every call, day by day."},
		books.Account{Code: Commissions, Name: "Partner commissions", Type: ledger.Expense, Direct: true, Auto: true},
		books.Account{Code: WalletFixes, Name: "Wallet corrections", Type: ledger.Expense, Auto: true,
			Help: "What staff added to or took from wallets by hand."},
	)
}

// PartnerChart is the chart of accounts of a partner.
func PartnerChart() []books.Account {
	return books.WithAccounts(books.DefaultChart(),
		books.Account{Code: EarningsOwed, Name: "Earnings to receive", Type: ledger.Asset, Auto: true},
		books.Account{Code: EarningsOnHold, Name: "Earnings on hold", Type: ledger.Asset, Auto: true,
			Help: "Yours once the waiting time for refunds has passed."},
		books.Account{Code: EarningsOnTheWay, Name: "Payouts on the way", Type: ledger.Asset, Auto: true},
		books.Account{Code: books.Prepaid, Name: "Prepaid balance", Type: ledger.Asset, Auto: true},
		books.Account{Code: CustomerSales, Name: "Sales to your customers", Type: ledger.Revenue},
		books.Account{Code: Earnings, Name: "Commissions and margins", Type: ledger.Revenue, Auto: true},
		books.Account{Code: Resold, Name: "Subscriptions you resell", Type: ledger.Expense, Direct: true, Auto: true},
	)
}

// Chart is the books.Options.Chart of a SaaS: the platform's own, and a
// partner's for every tenant.
func Chart(owner string) []books.Account {
	if owner == "" {
		return PlatformChart()
	}
	return PartnerChart()
}
