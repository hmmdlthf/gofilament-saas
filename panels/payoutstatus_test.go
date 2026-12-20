package panels

import (
	"testing"

	"github.com/golaravel/gofilament-saas/partners"
)

// A failed payout's reason follows a colon; without one it reads "Failed".
func TestPayoutStatusTextFailed(t *testing.T) {
	for reason, want := range map[string]string{"The bank account is closed (test)": "Failed: The bank account is closed (test)", "": "Failed", "  ": "Failed"} {
		if got := payoutStatusText(&partners.Payout{Status: "failed", Failure: reason}); got != want {
			t.Errorf("reason %q: %q, want %q", reason, got, want)
		}
	}
}
