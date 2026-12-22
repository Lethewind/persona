package proto

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// A typed line's sender query, whatever its length (#28730): a line under SenderShortMinRunes, which SenderQueryFor
// gives none, is asked about by its whole words without whitespace, within SenderShortLookback, delivered only; a
// longer line keeps SenderQueryFor's runs; a line with no words has no query.
func TestLineSenderQueryFor(t *testing.T) {
	at := time.Date(2026, 12, 10, 8, 20, 9, 0, time.UTC)
	short := int(SenderShortLookback / time.Second)
	for _, c := range []struct {
		words     string
		windows   []string
		lookback  int
		delivered bool
	}{
		{"ok", []string{"ok"}, short, true},
		{" o k\n", []string{"ok"}, short, true},
		{"合", []string{"合"}, short, true},
		{"开始", []string{"开始"}, short, true},
		{"looks", []string{"looks"}, short, true},
		{"再表达一次呢", []string{"再表达一次呢"}, short, false},
		{"Rename the export button now", []string{"Renametheexportbuttonnow"}, short, false},
	} {
		q, ok := LineSenderQueryFor("k", at, "s1", "w1:p2", c.words)
		if !ok || !slices.Equal(q.Windows, c.windows) || q.Lookback != c.lookback || q.Delivered != c.delivered ||
			q.Key != "k" || !q.At.Equal(at) || q.Session != "s1" || q.Pane != "w1:p2" {
			t.Errorf("%q: %+v (ok %v), want windows %q, lookback %d, delivered %v", c.words, q, ok, c.windows, c.lookback, c.delivered)
		}
		if !(SendersRequest{Lines: []SenderQuery{q}}).Valid() {
			t.Errorf("%q: the query is not a valid request", c.words)
		}
		if _, long := SenderQueryFor("k", at, "s1", "", c.words); long == c.delivered {
			t.Errorf("%q: SenderQueryFor has a query %v, want it only for a line that is not short", c.words, long)
		}
	}
	for _, words := range []string{"", "  \n"} {
		if q, ok := LineSenderQueryFor("k", at, "s1", "", words); ok {
			t.Errorf("%q has a query: %+v", words, q)
		}
	}
	if q, ok := ShortSenderQueryFor("k", at, "s1", "", "再表达一次呢"); ok {
		t.Errorf("a six-rune line has a short query: %+v", q)
	}
}

func TestSenderWindowsDeduplicatesNonAdjacentWindows(t *testing.T) {
	pad := strings.Repeat("a", SenderWindowRunes)
	words := pad + "X" + pad // 49 runes: first == last == pad, mid contains X
	got, lookback := SenderWindows(words)
	if lookback != SenderLookback {
		t.Fatalf("lookback = %v, want %v", lookback, SenderLookback)
	}
	wantMid := string([]rune(words)[(len(words)-SenderWindowRunes)/2 : (len(words)-SenderWindowRunes)/2+SenderWindowRunes])
	want := []string{pad, wantMid}
	if !slices.Equal(got, want) {
		t.Fatalf("SenderWindows(%q) = %q, want %q", words, got, want)
	}

	// All identical windows collapse to one.
	allSame, _ := SenderWindows(strings.Repeat("b", 60))
	if wantOne := []string{strings.Repeat("b", SenderWindowRunes)}; !slices.Equal(allSame, wantOne) {
		t.Fatalf("SenderWindows(all same) = %q, want %q", allSame, wantOne)
	}
}
