package panels

import (
	"strings"
	"testing"

	"github.com/golaravel/gofilament-saas/treebill"
)

// Sentences built from parts are translated whole, as format keys, so a
// translation can order the parts as its language needs.
func TestTreeSentencesAreTranslatedWhole(t *testing.T) {
	var asked []string
	tr := func(k string) string { asked = append(asked, k); return "{" + k + "}" }
	a := &treebill.Agreement{Kind: treebill.KindUnitBlock, Currency: "SAR", Units: 10, UnitPrice: 15000, Interval: treebill.IntervalMonthly,
		PendingUnits: 8, Overage: treebill.OverageBill, DailyRate: 250}
	got := treeTerms(tr, a)
	for _, k := range []string{"%d units at %s per unit, %s", "monthly", "; %d from the next period", "; extra units %s per unit-day"} {
		if !strings.Contains(strings.Join(asked, "|"), k) {
			t.Errorf("terms never asked for %q (asked %q)", k, asked)
		}
	}
	if !strings.Contains(got, "{10 units at") || strings.Contains(got, "%") {
		t.Errorf("terms = %q", got)
	}
	err := tbOver(tr, "amount", 200, 100, "SAR")
	if err == nil || !strings.Contains(err.Error(), "{that is more than the") {
		t.Errorf("tbOver = %v", err)
	}
}
