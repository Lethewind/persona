package usageattrib

import (
	"testing"
	"time"

	"pgregory.net/rapid"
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

func TestDayWindowMidnightSpringForward(t *testing.T) {
	havana, err := time.LoadLocation("America/Havana")
	if err != nil {
		t.Skip("tzdata unavailable")
	}
	// America/Havana sprang forward on 2025-03-09: 00:00 (-05:00) jumped to 01:00 (-04:00),
	// so 2025-03-09 began at 2025-03-09T05:00:00Z (01:00 CDT).
	mar8Late := time.Date(2025, 3, 8, 23, 30, 0, 0, havana)
	from, to, err := DayWindow(mar8Late, havana, 1)
	if err != nil {
		t.Fatal(err)
	}
	if wantFrom, wantTo := "2025-03-08T05:00:00Z", "2025-03-09T05:00:00Z"; from.Format(time.RFC3339) != wantFrom || to.Format(time.RFC3339) != wantTo {
		t.Fatalf("2025-03-08 23:30 (days=1) = [%s, %s), want [%s, %s)", from.Format(time.RFC3339), to.Format(time.RFC3339), wantFrom, wantTo)
	}
	if mar8Late.Before(from) || !mar8Late.Before(to) {
		t.Fatalf("2025-03-08 23:30 (%s) outside [%s, %s)", mar8Late.UTC().Format(time.RFC3339), from.Format(time.RFC3339), to.Format(time.RFC3339))
	}

	// On spring-forward day itself, late evening must remain inside the 23-hour day and 3-day window must start at 00:00 March 7.
	mar9Late := time.Date(2025, 3, 9, 23, 30, 0, 0, havana)
	from1, to1, err := DayWindow(mar9Late, havana, 1)
	if err != nil {
		t.Fatal(err)
	}
	if wantFrom, wantTo := "2025-03-09T05:00:00Z", "2025-03-10T04:00:00Z"; from1.Format(time.RFC3339) != wantFrom || to1.Format(time.RFC3339) != wantTo {
		t.Fatalf("2025-03-09 23:30 (days=1) = [%s, %s), want [%s, %s)", from1.Format(time.RFC3339), to1.Format(time.RFC3339), wantFrom, wantTo)
	}
	if !from1.Equal(to) {
		t.Fatalf("adjacent windows not contiguous: mar8.to=%s != mar9.from=%s", to.Format(time.RFC3339), from1.Format(time.RFC3339))
	}
	if mar9Late.Before(from1) || !mar9Late.Before(to1) {
		t.Fatalf("2025-03-09 23:30 (%s) outside [%s, %s)", mar9Late.UTC().Format(time.RFC3339), from1.Format(time.RFC3339), to1.Format(time.RFC3339))
	}

	from3, to3, err := DayWindow(mar9Late, havana, 3)
	if err != nil {
		t.Fatal(err)
	}
	if wantFrom, wantTo := "2025-03-07T05:00:00Z", "2025-03-10T04:00:00Z"; from3.Format(time.RFC3339) != wantFrom || to3.Format(time.RFC3339) != wantTo {
		t.Fatalf("2025-03-09 23:30 (days=3) = [%s, %s), want [%s, %s)", from3.Format(time.RFC3339), to3.Format(time.RFC3339), wantFrom, wantTo)
	}

	// 3-day window anchored on March 11 starts on March 9 (the spring-forward date).
	mar11 := time.Date(2025, 3, 11, 12, 0, 0, 0, havana)
	from3Later, to3Later, err := DayWindow(mar11, havana, 3)
	if err != nil {
		t.Fatal(err)
	}
	if wantFrom, wantTo := "2025-03-09T05:00:00Z", "2025-03-12T04:00:00Z"; from3Later.Format(time.RFC3339) != wantFrom || to3Later.Format(time.RFC3339) != wantTo {
		t.Fatalf("2025-03-11 12:00 (days=3) = [%s, %s), want [%s, %s)", from3Later.Format(time.RFC3339), to3Later.Format(time.RFC3339), wantFrom, wantTo)
	}
}

func TestDayWindowMidnightFallBackAndSkippedDay(t *testing.T) {
	havana, err := time.LoadLocation("America/Havana")
	if err != nil {
		t.Skip("tzdata unavailable")
	}
	// America/Havana fell back on 2025-11-02 at 01:00 (-04:00) -> 00:00 (-05:00); 00:00..00:59 occurred twice.
	first0030 := time.Date(2025, 11, 2, 4, 30, 0, 0, time.UTC).In(havana)
	second0030 := time.Date(2025, 11, 2, 5, 30, 0, 0, time.UTC).In(havana)
	for _, now := range []time.Time{first0030, second0030} {
		from, to, err := DayWindow(now, havana, 1)
		if err != nil {
			t.Fatal(err)
		}
		if wantFrom, wantTo := "2025-11-02T04:00:00Z", "2025-11-03T05:00:00Z"; from.Format(time.RFC3339) != wantFrom || to.Format(time.RFC3339) != wantTo {
			t.Fatalf("%s (days=1) = [%s, %s), want [%s, %s)", now.Format(time.RFC3339), from.Format(time.RFC3339), to.Format(time.RFC3339), wantFrom, wantTo)
		}
		if now.Before(from) || !now.Before(to) {
			t.Fatalf("%s outside [%s, %s)", now.Format(time.RFC3339), from.Format(time.RFC3339), to.Format(time.RFC3339))
		}
	}

	// Pacific/Apia skipped the entire calendar date 2011-12-30 crossing the International Date Line.
	apia, err := time.LoadLocation("Pacific/Apia")
	if err != nil {
		t.Skip("tzdata unavailable")
	}
	dec29Late := time.Date(2011, 12, 29, 23, 30, 0, 0, apia)
	from, to, err := DayWindow(dec29Late, apia, 1)
	if err != nil {
		t.Fatal(err)
	}
	if wantFrom, wantTo := "2011-12-29T10:00:00Z", "2011-12-30T10:00:00Z"; from.Format(time.RFC3339) != wantFrom || to.Format(time.RFC3339) != wantTo {
		t.Fatalf("Pacific/Apia 2011-12-29 23:30 (days=1) = [%s, %s), want [%s, %s)", from.Format(time.RFC3339), to.Format(time.RFC3339), wantFrom, wantTo)
	}
	if dec29Late.Before(from) || !dec29Late.Before(to) {
		t.Fatalf("Pacific/Apia 2011-12-29 23:30 outside [%s, %s)", from.Format(time.RFC3339), to.Format(time.RFC3339))
	}
	// 3-day window from 2012-01-01 targets calendar start 2011-12-30 (skipped), which must advance to 2011-12-31 00:00 +14:00.
	jan1 := time.Date(2012, 1, 1, 12, 0, 0, 0, apia)
	from3, to3, err := DayWindow(jan1, apia, 3)
	if err != nil {
		t.Fatal(err)
	}
	if wantFrom, wantTo := "2011-12-30T10:00:00Z", "2012-01-01T10:00:00Z"; from3.Format(time.RFC3339) != wantFrom || to3.Format(time.RFC3339) != wantTo {
		t.Fatalf("Pacific/Apia 2012-01-01 (days=3) = [%s, %s), want [%s, %s)", from3.Format(time.RFC3339), to3.Format(time.RFC3339), wantFrom, wantTo)
	}
}

func TestDayWindowEastOfUTCRepeatedMidnight(t *testing.T) {
	// 1. Asia/Amman 2021-10-29: 01:00 +03:00 (EEST) -> 00:00 +02:00 (EET) (25h day).
	amman, err := time.LoadLocation("Asia/Amman")
	if err != nil {
		t.Skip("tzdata unavailable")
	}
	ammanFirst0030 := time.Date(2021, 10, 28, 21, 30, 0, 0, time.UTC).In(amman)  // 2021-10-29 00:30:00 +0300
	ammanSecond0030 := time.Date(2021, 10, 28, 22, 30, 0, 0, time.UTC).In(amman) // 2021-10-29 00:30:00 +0200
	ammanPrevDay := time.Date(2021, 10, 28, 12, 0, 0, 0, amman)
	prevFrom, prevTo, err := DayWindow(ammanPrevDay, amman, 1)
	if err != nil {
		t.Fatal(err)
	}
	if wantPrevFrom, wantPrevTo := "2021-10-27T21:00:00Z", "2021-10-28T21:00:00Z"; prevFrom.Format(time.RFC3339) != wantPrevFrom || prevTo.Format(time.RFC3339) != wantPrevTo {
		t.Fatalf("Asia/Amman 2021-10-28 (days=1) = [%s, %s), want [%s, %s)", prevFrom.Format(time.RFC3339), prevTo.Format(time.RFC3339), wantPrevFrom, wantPrevTo)
	}
	for _, now := range []time.Time{ammanFirst0030, ammanSecond0030} {
		from, to, err := DayWindow(now, amman, 1)
		if err != nil {
			t.Fatal(err)
		}
		if now.Before(from) || !now.Before(to) {
			t.Fatalf("Asia/Amman %s outside [%s, %s)", now.Format(time.RFC3339), from.Format(time.RFC3339), to.Format(time.RFC3339))
		}
		if wantFrom, wantTo := "2021-10-28T21:00:00Z", "2021-10-29T22:00:00Z"; from.Format(time.RFC3339) != wantFrom || to.Format(time.RFC3339) != wantTo {
			t.Fatalf("Asia/Amman %s (days=1) = [%s, %s), want [%s, %s)", now.Format(time.RFC3339), from.Format(time.RFC3339), to.Format(time.RFC3339), wantFrom, wantTo)
		}
		if to.Sub(from) != 25*time.Hour {
			t.Fatalf("Asia/Amman 2021-10-29 duration = %s, want 25h", to.Sub(from))
		}
		if !prevTo.Equal(from) {
			t.Fatalf("Asia/Amman cross-day gap/overlap: prevTo=%s != from=%s", prevTo.Format(time.RFC3339), from.Format(time.RFC3339))
		}
	}
	// Multi-day windows anchored on the first pass (days=3, days=7) and later days looking back onto 2021-10-29.
	for _, tc := range []struct {
		now      time.Time
		days     int
		wantFrom string
		wantTo   string
	}{
		{ammanFirst0030, 3, "2021-10-26T21:00:00Z", "2021-10-29T22:00:00Z"},
		{ammanFirst0030, 7, "2021-10-22T21:00:00Z", "2021-10-29T22:00:00Z"},
		{time.Date(2021, 10, 31, 12, 0, 0, 0, amman), 3, "2021-10-28T21:00:00Z", "2021-10-31T22:00:00Z"},
		{time.Date(2021, 11, 4, 12, 0, 0, 0, amman), 7, "2021-10-28T21:00:00Z", "2021-11-04T22:00:00Z"},
	} {
		from, to, err := DayWindow(tc.now, amman, tc.days)
		if err != nil {
			t.Fatal(err)
		}
		if tc.now.Before(from) || !tc.now.Before(to) {
			t.Fatalf("Asia/Amman %s (days=%d) outside [%s, %s)", tc.now.Format(time.RFC3339), tc.days, from.Format(time.RFC3339), to.Format(time.RFC3339))
		}
		if from.Format(time.RFC3339) != tc.wantFrom || to.Format(time.RFC3339) != tc.wantTo {
			t.Fatalf("Asia/Amman %s (days=%d) = [%s, %s), want [%s, %s)", tc.now.Format(time.RFC3339), tc.days, from.Format(time.RFC3339), to.Format(time.RFC3339), tc.wantFrom, tc.wantTo)
		}
	}

	// 2. Asia/Gaza 2021-10-29: 01:00 +03:00 -> 00:00 +02:00 (25h day).
	gaza, err := time.LoadLocation("Asia/Gaza")
	if err != nil {
		t.Skip("tzdata unavailable")
	}
	gazaFirst0015 := time.Date(2021, 10, 28, 21, 15, 0, 0, time.UTC).In(gaza)
	gazaPrev := time.Date(2021, 10, 28, 12, 0, 0, 0, gaza)
	_, gazaPrevTo, err := DayWindow(gazaPrev, gaza, 1)
	if err != nil {
		t.Fatal(err)
	}
	gazaFrom, gazaTo, err := DayWindow(gazaFirst0015, gaza, 1)
	if err != nil {
		t.Fatal(err)
	}
	if gazaFirst0015.Before(gazaFrom) || !gazaFirst0015.Before(gazaTo) {
		t.Fatalf("Asia/Gaza %s outside [%s, %s)", gazaFirst0015.Format(time.RFC3339), gazaFrom.Format(time.RFC3339), gazaTo.Format(time.RFC3339))
	}
	if wantFrom, wantTo := "2021-10-28T21:00:00Z", "2021-10-29T22:00:00Z"; gazaFrom.Format(time.RFC3339) != wantFrom || gazaTo.Format(time.RFC3339) != wantTo {
		t.Fatalf("Asia/Gaza %s (days=1) = [%s, %s), want [%s, %s)", gazaFirst0015.Format(time.RFC3339), gazaFrom.Format(time.RFC3339), gazaTo.Format(time.RFC3339), wantFrom, wantTo)
	}
	if gazaTo.Sub(gazaFrom) != 25*time.Hour || !gazaPrevTo.Equal(gazaFrom) {
		t.Fatalf("Asia/Gaza contiguity/duration mismatch: prevTo=%s from=%s to=%s", gazaPrevTo.Format(time.RFC3339), gazaFrom.Format(time.RFC3339), gazaTo.Format(time.RFC3339))
	}
	gazaFrom3, _, err := DayWindow(gazaFirst0015, gaza, 3)
	if err != nil {
		t.Fatal(err)
	}
	if want := "2021-10-26T21:00:00Z"; gazaFrom3.Format(time.RFC3339) != want {
		t.Fatalf("Asia/Gaza (days=3) from = %s, want %s", gazaFrom3.Format(time.RFC3339), want)
	}

	// 3. Antarctica/Casey 2019-03-17: 03:00 +11:00 -> 00:00 +08:00 (27h day).
	casey, err := time.LoadLocation("Antarctica/Casey")
	if err != nil {
		t.Skip("tzdata unavailable")
	}
	caseyFirst0030 := time.Date(2019, 3, 16, 13, 30, 0, 0, time.UTC).In(casey)  // 2019-03-17 00:30 +1100
	caseySecond0030 := time.Date(2019, 3, 16, 16, 30, 0, 0, time.UTC).In(casey) // 2019-03-17 00:30 +0800
	_, caseyPrevTo, err := DayWindow(time.Date(2019, 3, 16, 12, 0, 0, 0, casey), casey, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, now := range []time.Time{caseyFirst0030, caseySecond0030} {
		from, to, err := DayWindow(now, casey, 1)
		if err != nil {
			t.Fatal(err)
		}
		if now.Before(from) || !now.Before(to) {
			t.Fatalf("Antarctica/Casey %s outside [%s, %s)", now.Format(time.RFC3339), from.Format(time.RFC3339), to.Format(time.RFC3339))
		}
		if wantFrom, wantTo := "2019-03-16T13:00:00Z", "2019-03-17T16:00:00Z"; from.Format(time.RFC3339) != wantFrom || to.Format(time.RFC3339) != wantTo {
			t.Fatalf("Antarctica/Casey %s (days=1) = [%s, %s), want [%s, %s)", now.Format(time.RFC3339), from.Format(time.RFC3339), to.Format(time.RFC3339), wantFrom, wantTo)
		}
		if to.Sub(from) != 27*time.Hour || !caseyPrevTo.Equal(from) {
			t.Fatalf("Antarctica/Casey contiguity/duration mismatch: prevTo=%s from=%s to=%s", caseyPrevTo.Format(time.RFC3339), from.Format(time.RFC3339), to.Format(time.RFC3339))
		}
	}
	caseyFrom7, _, err := DayWindow(caseyFirst0030, casey, 7)
	if err != nil {
		t.Fatal(err)
	}
	if want := "2019-03-10T13:00:00Z"; caseyFrom7.Format(time.RFC3339) != want {
		t.Fatalf("Antarctica/Casey (days=7) from = %s, want %s", caseyFrom7.Format(time.RFC3339), want)
	}

	// 4. Year-end 2026-12-31 23:30 -> 2027-01-01 00:30 contiguity in Asia/Amman and America/New_York.
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("tzdata unavailable")
	}
	for _, loc := range []*time.Location{amman, ny} {
		dec31 := time.Date(2026, 12, 31, 23, 30, 0, 0, loc)
		jan01 := time.Date(2027, 1, 1, 0, 30, 0, 0, loc)
		f1, t1, err := DayWindow(dec31, loc, 1)
		if err != nil {
			t.Fatal(err)
		}
		f2, t2, err := DayWindow(jan01, loc, 1)
		if err != nil {
			t.Fatal(err)
		}
		if dec31.Before(f1) || !dec31.Before(t1) || jan01.Before(f2) || !jan01.Before(t2) {
			t.Fatalf("%s year-end containment failed", loc)
		}
		if !t1.Equal(f2) {
			t.Fatalf("%s year-end not contiguous: dec31.to=%s != jan01.from=%s", loc, t1.Format(time.RFC3339), f2.Format(time.RFC3339))
		}
	}

	// 5. Leap-year 2024-02-28 -> 2024-02-29 -> 2024-03-01 contiguity.
	for _, loc := range []*time.Location{amman, ny} {
		feb28 := time.Date(2024, 2, 28, 23, 30, 0, 0, loc)
		feb29 := time.Date(2024, 2, 29, 0, 30, 0, 0, loc)
		mar01 := time.Date(2024, 3, 1, 0, 30, 0, 0, loc)
		f28, t28, err := DayWindow(feb28, loc, 1)
		if err != nil {
			t.Fatal(err)
		}
		f29, t29, err := DayWindow(feb29, loc, 1)
		if err != nil {
			t.Fatal(err)
		}
		f01, t01, err := DayWindow(mar01, loc, 1)
		if err != nil {
			t.Fatal(err)
		}
		if feb28.Before(f28) || !feb28.Before(t28) || feb29.Before(f29) || !feb29.Before(t29) || mar01.Before(f01) || !mar01.Before(t01) {
			t.Fatalf("%s leap-year containment failed", loc)
		}
		if !t28.Equal(f29) || !t29.Equal(f01) {
			t.Fatalf("%s leap-year not contiguous: t28=%s f29=%s t29=%s f01=%s", loc, t28.Format(time.RFC3339), f29.Format(time.RFC3339), t29.Format(time.RFC3339), f01.Format(time.RFC3339))
		}
	}
}

func TestRapidDayWindowInvariants(t *testing.T) {
	type zoneAnchor struct {
		zone   string
		anchor time.Time
	}
	candidates := []zoneAnchor{
		{"UTC", time.Date(2025, 3, 9, 0, 0, 0, 0, time.UTC)},
		{"Asia/Shanghai", time.Date(2025, 12, 16, 0, 0, 0, 0, time.UTC)},
		{"America/New_York", time.Date(2025, 3, 9, 7, 0, 0, 0, time.UTC)},
		{"America/Havana", time.Date(2025, 3, 9, 5, 0, 0, 0, time.UTC)},
		{"America/Havana", time.Date(2025, 11, 2, 5, 0, 0, 0, time.UTC)},
		{"America/Santiago", time.Date(2025, 4, 6, 3, 0, 0, 0, time.UTC)},
		{"America/Santiago", time.Date(2025, 9, 7, 4, 0, 0, 0, time.UTC)},
		{"America/Sao_Paulo", time.Date(2018, 2, 18, 2, 0, 0, 0, time.UTC)},
		{"America/Sao_Paulo", time.Date(2018, 11, 4, 3, 0, 0, 0, time.UTC)},
		{"Pacific/Apia", time.Date(2011, 12, 30, 10, 0, 0, 0, time.UTC)},
		{"Australia/Lord_Howe", time.Date(2025, 10, 5, 15, 30, 0, 0, time.UTC)},
		{"Asia/Amman", time.Date(2021, 10, 28, 21, 0, 0, 0, time.UTC)},
		{"Asia/Gaza", time.Date(2021, 10, 28, 21, 0, 0, 0, time.UTC)},
		{"Antarctica/Casey", time.Date(2019, 3, 16, 13, 0, 0, 0, time.UTC)},
	}
	type loadedAnchor struct {
		loc    *time.Location
		anchor time.Time
	}
	loaded := make([]loadedAnchor, 0, len(candidates))
	for _, c := range candidates {
		if loc, err := time.LoadLocation(c.zone); err == nil {
			loaded = append(loaded, loadedAnchor{loc: loc, anchor: c.anchor})
		}
	}
	if len(loaded) == 0 {
		t.Skip("tzdata unavailable")
	}
	calDate := func(ts time.Time, loc *time.Location) time.Time {
		y, m, d := ts.In(loc).Date()
		return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	}

	rapid.Check(t, func(rt *rapid.T) {
		sample := rapid.SampledFrom(loaded).Draw(rt, "zoneAnchor")
		loc := sample.loc
		days := rapid.SampledFrom(AllowedDays).Draw(rt, "days")
		// Sample within [-72h, +72h] around each transition to exercise before/on/after days tightly.
		offsetSec := rapid.Int64Range(-3*86400, 3*86400).Draw(rt, "offsetSec")
		now := sample.anchor.Add(time.Duration(offsetSec) * time.Second).In(loc)

		from, to, err := DayWindow(now, loc, days)
		if err != nil {
			rt.Fatalf("DayWindow(%s, %s, %d): %v", now, loc, days, err)
		}
		if from.Location() != time.UTC || to.Location() != time.UTC {
			rt.Fatalf("locations = (%s, %s), want UTC", from.Location(), to.Location())
		}
		if !from.Before(to) {
			rt.Fatalf("non-positive window [%s, %s) for now=%s loc=%s days=%d", from, to, now, loc, days)
		}
		if now.Before(from) || !now.Before(to) {
			rt.Fatalf("now=%s outside [%s, %s) in %s (days=%d)", now, from, to, loc, days)
		}

		todayDate := calDate(now, loc)
		startTarget := todayDate.AddDate(0, 0, -(days - 1))
		endTarget := todayDate.AddDate(0, 0, 1)

		// Boundary tightness: from is the earliest valid instant on or after startTarget;
		// to is the earliest valid instant on or after endTarget.
		if !calDate(from.Add(-time.Nanosecond), loc).Before(startTarget) {
			rt.Fatalf("from=%s not earliest instant >= %s in %s", from.In(loc), startTarget.Format("2006-01-02"), loc)
		}
		if calDate(from, loc).Before(startTarget) {
			rt.Fatalf("from=%s falls before target date %s in %s", from.In(loc), startTarget.Format("2006-01-02"), loc)
		}
		if !calDate(to.Add(-time.Nanosecond), loc).Before(endTarget) {
			rt.Fatalf("to=%s not earliest instant >= %s in %s", to.In(loc), endTarget.Format("2006-01-02"), loc)
		}
		if calDate(to, loc).Before(endTarget) {
			rt.Fatalf("to=%s falls before target date %s in %s", to.In(loc), endTarget.Format("2006-01-02"), loc)
		}

		// Adjacent single-day windows must partition time with no gap or overlap.
		if days == 1 {
			nextFrom, _, err := DayWindow(to, loc, 1)
			if err != nil {
				rt.Fatalf("DayWindow(to): %v", err)
			}
			if !nextFrom.Equal(to) {
				rt.Fatalf("non-contiguous day windows in %s: to=%s != next.from=%s", loc, to, nextFrom)
			}
		}
	})
}

func TestRFC3339Empty(t *testing.T) {
	if got := RFC3339(time.Time{}); got != "" {
		t.Fatalf("zero time formatted %q, want empty", got)
	}
}
