package usageattrib

import (
	"testing"
	"time"
)

func TestValidateDays(t *testing.T) {
	for _, d := range []int{1, 3, 7} {
		if err := ValidateDays(d); err != nil {
			t.Fatalf("days=%d rejected: %v", d, err)
		}
	}
	for _, d := range []int{0, 2, 5, 30, 31, 140} {
		if err := ValidateDays(d); err == nil {
			t.Fatalf("days=%d must be rejected", d)
		}
	}
}

func TestDayWindowShanghai(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skip("tzdata unavailable")
	}
	// 2026-12-16 16:20 +08:00 == 08:20 UTC.
	now := time.Date(2026, 12, 16, 16, 20, 0, 0, loc)
	from, to, err := DayWindow(now, loc, 3)
	if err != nil {
		t.Fatal(err)
	}
	// 3 local days: 12-14 00:00 +08 == 12-13 16:00 UTC, end 12-17 00:00 +08 == 12-16 16:00 UTC.
	if want := "2026-12-13T16:00:00Z"; from.Format(time.RFC3339) != want {
		t.Fatalf("from = %s, want %s", from.Format(time.RFC3339), want)
	}
	if want := "2026-12-16T16:00:00Z"; to.Format(time.RFC3339) != want {
		t.Fatalf("to = %s, want %s", to.Format(time.RFC3339), want)
	}
}

func TestRFC3339Empty(t *testing.T) {
	if got := RFC3339(time.Time{}); got != "" {
		t.Fatalf("zero time formatted %q, want empty", got)
	}
}
