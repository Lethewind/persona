package todolist

import (
	"encoding/json"
	"testing"
	"time"
)

func TestContinueAfterNamesTopOrRow(t *testing.T) {
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	top, err := DecodePageCursor(ContinueAfter(time.Time{}, ""))
	if err != nil || !AfterCursor(at, "a", top) || !AfterCursor(time.Time{}, "a", top) {
		t.Fatalf("top cursor = %+v, %v; every row must follow it", top, err)
	}
	row, err := DecodePageCursor(ContinueAfter(at, "b"))
	if err != nil || AfterCursor(at, "a", row) || !AfterCursor(at, "c", row) || !AfterCursor(at.Add(-time.Second), "a", row) {
		t.Fatalf("row cursor = %+v, %v", row, err)
	}
}

func TestEncodePageLimitBudgetAndOversized(t *testing.T) {
	rows := []string{"aa", "bb", "cc"}
	encode := func(row string) ([]byte, error) { return json.Marshal(row) }
	page, last, more, oversized := EncodePage(rows, 2, 0, 20, encode)
	if len(page) != 2 || last != 1 || !more || oversized {
		t.Fatalf("limited page = %q, last %d, more %v, oversized %v", page, last, more, oversized)
	}
	page, last, more, oversized = EncodePage(rows, 3, 0, 7, encode)
	if len(page) != 1 || last != 0 || !more || oversized {
		t.Fatalf("budget page = %q, last %d, more %v, oversized %v", page, last, more, oversized)
	}
	page, last, more, oversized = EncodePage([]string{"long row"}, 1, 0, 2, encode)
	if len(page) != 1 || last != 0 || more || !oversized {
		t.Fatalf("oversized page = %q, last %d, more %v, oversized %v", page, last, more, oversized)
	}
}

func BenchmarkEncodePage5000(b *testing.B) {
	rows := make([]string, 5000)
	for i := range rows {
		rows[i] = "row"
	}
	encode := func(row string) ([]byte, error) { return json.Marshal(row) }
	b.ReportAllocs()
	for b.Loop() {
		page, last, _, _ := EncodePage(rows, len(rows), 0, 1<<20, encode)
		if len(page) != len(rows) || last != len(rows)-1 {
			b.Fatal(len(page), last)
		}
	}
}
