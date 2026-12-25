package referrals

import (
	"testing"
	"time"
)

// Dates are the customers', not the server's.
func TestDay(t *testing.T) {
	m := &Manager{o: Options{Location: time.FixedZone("Colombo", 5*3600+1800)}}
	if got := m.Day(time.Date(2027, 2, 7, 19, 30, 0, 0, time.UTC)); got != "8 Feb 2027" {
		t.Fatalf("got %s", got)
	}
}
