package referrals

import (
	"context"
	"fmt"

	"github.com/hmmdlthf/golaravel/pkg/ai/credits"

	"github.com/golaravel/gofilament-saas/saas"
)

// Keys of the built-in kinds.
const (
	KindBillCredit = "bill_credit"
	KindAICredits  = "ai_credits"
)

// BillCredit takes money off the next invoices (Billing.AddCredit). A
// newcomer gets it at sign-up: it is worth nothing without a bill.
func BillCredit(b *saas.Billing) Kind {
	return Kind{Key: KindBillCredit, Label: "Money off bills", Money: true, Upfront: true,
		Text: func(n int64, cur string) string { return Money(cur, n) + " off" },
		Give: func(ctx context.Context, g Grant) error {
			_, err := b.AddCredit(ctx, g.Account, g.Currency, g.Amount, g.Key, g.Note)
			return err
		}}
}

// AICredits adds AI credits that keep until used.
func AICredits(meter *credits.Meter) Kind {
	return Kind{Key: KindAICredits, Label: "AI credits",
		Text: func(n int64, _ string) string { return Number(n) + " AI credits" },
		Give: func(ctx context.Context, g Grant) error {
			_, err := meter.Add(ctx, credits.Entry{ID: g.Key, Account: g.Account, Kind: credits.Given,
				Amount: credits.Amount(g.Amount) * credits.Credit, Note: g.Note})
			return err
		}}
}

// Money writes minor units, without cents when there are none.
func Money(currency string, minor int64) string {
	s := currency + " " + Number(minor/100)
	if c := minor % 100; c != 0 {
		s += fmt.Sprintf(".%02d", c)
	}
	return s
}

// Number writes n with thousands separated.
func Number(n int64) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
