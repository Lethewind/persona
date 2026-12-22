package history

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCanonicalDayLinesNormalization(t *testing.T) {
	page := KBDay{Messages: []KBMessage{
		{N: 1, Text: "- 09:00 SynthPol: hi  \r\n- 09:01 Rho: hello\r\n"},
		{N: 2, Text: "  trailing spaces   "},
		{N: 3, Text: "\r\n"},
		{N: 4, Text: "second line\n  indented continuation"},
	}}
	got := CanonicalDayLines(page.Messages)
	if len(got) != 3 {
		t.Fatalf("canonical lines = %d (%v), want 3 non-empty messages", len(got), got)
	}
	if strings.Contains(got[0], "\r") || strings.HasSuffix(got[0], "  ") {
		t.Fatalf("CR/trailing spaces not normalized: %q", got[0])
	}
	if got[1] != "trailing spaces" {
		t.Fatalf("outer whitespace not trimmed: %q", got[1])
	}
	if got[2] != "second line\n  indented continuation" {
		t.Fatalf("inner indentation should be preserved: %q", got[2])
	}
}

func TestFingerprintDayStableAndSensitive(t *testing.T) {
	now := time.Date(2026, 12, 5, 1, 0, 0, 0, time.UTC)
	linesA := []string{"09:00 SynthPol: hello", "09:01 Rho: hi"}
	fpA := FingerprintDay("chat-a", "2025-06-15", linesA, now)
	fpA2 := FingerprintDay("chat-a", "2025-06-15", []string{"09:00 SynthPol: hello", "09:01 Rho: hi"}, now.Add(time.Hour))
	if fpA.Fingerprint != fpA2.Fingerprint {
		t.Fatal("fingerprint must be independent of ComputedAt")
	}
	if fpA.Lines != 2 || fpA.Bytes != len(linesA[0])+len(linesA[1]) {
		t.Fatalf("lines/bytes wrong: %+v", fpA)
	}
	if len(fpA.Fingerprint) != 64 {
		t.Fatalf("sha256 hex length = %d, want 64", len(fpA.Fingerprint))
	}
	// Same text under a different chat/day still hashes the same content; identity is the
	// (chat, day) key carried alongside, not the hash alone.
	fpSameText := FingerprintDay("chat-b", "2025-06-16", linesA, now)
	if fpSameText.Fingerprint != fpA.Fingerprint {
		t.Fatal("identical canonical text must hash identically")
	}
	// A tail append changes the fingerprint.
	appended := FingerprintDay("chat-a", "2025-06-15", append(append([]string{}, linesA...), "09:02 SynthPol: more"), now)
	if appended.Fingerprint == fpA.Fingerprint {
		t.Fatal("added line must change fingerprint")
	}
	// A middle insertion changes the fingerprint even if old lines survive.
	inserted := FingerprintDay("chat-a", "2025-06-15", []string{"09:00 SynthPol: hello", "09:00:30 Comet: inserted", "09:01 Rho: hi"}, now)
	if inserted.Fingerprint == fpA.Fingerprint {
		t.Fatal("middle insertion must change fingerprint")
	}
	// A text edit changes the fingerprint.
	edited := FingerprintDay("chat-a", "2025-06-15", []string{"09:00 SynthPol: hello edited", "09:01 Rho: hi"}, now)
	if edited.Fingerprint == fpA.Fingerprint {
		t.Fatal("edited text must change fingerprint")
	}
}

func TestStableBucketAndNightBucket(t *testing.T) {
	// Stable: same id always maps to the same bucket; distribution spreads a sample.
	b1 := StableBucket("openwechat.synthpol", 7)
	b2 := StableBucket("openwechat.synthpol", 7)
	if b1 != b2 || b1 < 0 || b1 >= 7 {
		t.Fatalf("stable bucket = %d/%d", b1, b2)
	}
	counts := map[int]int{}
	for i := 0; i < 700; i++ {
		counts[StableBucket("chat-"+strconv.Itoa(i), 7)]++
	}
	for b, n := range counts {
		if n < 40 {
			t.Fatalf("bucket %d only has %d ids (unbalanced hash)", b, n)
		}
	}
	// Night bucket advances one per UTC day and cycles with width 7.
	day1 := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	day2 := day1.AddDate(0, 0, 1)
	if NightBucket(day2, 7) != (NightBucket(day1, 7)+1)%7 {
		t.Fatal("night bucket must advance by one per day")
	}
	if NightBucket(day1.AddDate(0, 0, 7), 7) != NightBucket(day1, 7) {
		t.Fatal("night bucket must cycle every 7 days")
	}
}

func TestIsHistoryDay(t *testing.T) {
	horizon := "2026-03-01"
	cases := map[string]bool{
		"2025-12-31": true,
		"2026-02-28": true,
		"2026-03-01": false, // horizon day itself is current
		"2026-12-05": false,
		"bad-day":    false,
		"":           false,
	}
	for day, want := range cases {
		if got := IsHistoryDay(day, horizon); got != want {
			t.Errorf("IsHistoryDay(%q) = %v, want %v", day, got, want)
		}
	}
	if IsHistoryDay("2025-01-01", "") {
		t.Fatal("empty horizon must classify nothing as history")
	}
	if IsHistoryDay("2025-01-01", "not-a-date") {
		t.Fatal("malformed horizon must classify nothing as history")
	}
}
