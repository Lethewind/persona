package workspace

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRevisionConflictAndOverflow(tb *testing.T) {
	if err := CheckRevision(0, 0); err != nil {
		tb.Fatal(err)
	}
	for _, expected := range []Revision{41, 43} {
		var conflict *ErrRevisionConflict
		err := CheckRevision(42, expected)
		if !errors.As(err, &conflict) || conflict.Current != 42 || conflict.Expected != expected {
			tb.Fatalf("revision error: %v", err)
		}
	}
	last, err := Revision(math.MaxUint64 - 1).next()
	if err != nil || last != math.MaxUint64 {
		tb.Fatalf("last revision: %d, %v", last, err)
	}
	if _, err := last.next(); err == nil {
		tb.Fatal("revision wrapped to zero")
	}
}

func TestRequestHashBindsBaseRevisionAndOperation(tb *testing.T) {
	edit := Edit[map[string]int]{RequestID: "change-1", ExpectedRevision: 3, Operation: map[string]int{"one": 1, "two": 2}}
	original, err := edit.hash()
	if err != nil {
		tb.Fatal(err)
	}
	edit.Operation = map[string]int{"two": 2, "one": 1}
	if retry, err := edit.hash(); err != nil || retry != original {
		tb.Fatalf("equivalent operation hash: %s, %v", retry, err)
	}
	edit.ExpectedRevision++
	if changed, err := edit.hash(); err != nil || changed == original {
		tb.Fatalf("base revision omitted from digest: %s, %v", changed, err)
	}
	edit.ExpectedRevision--
	edit.Operation["two"]++
	if changed, err := edit.hash(); err != nil || changed == original {
		tb.Fatalf("operation omitted from digest: %s, %v", changed, err)
	}
	for _, invalid := range []string{"", "bad request", strings.Repeat("a", 129)} {
		edit.RequestID = invalid
		if _, err := edit.hash(); err == nil {
			tb.Errorf("accepted request ID %q", invalid)
		}
	}
	if _, err := (Edit[float64]{RequestID: "bad", Operation: math.NaN()}).hash(); err == nil {
		tb.Fatal("accepted an operation without a JSON representation")
	}
}

func TestReceiptLogCapacityExpiryAndReplay(tb *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	var log ReceiptLog
	for index := range maxReceipts + 1 {
		id := fmt.Sprintf("request-%d", index)
		result := ChangeSummary{Revision: Revision(index + 1), ChangedIDs: []ObjectID{"row_1"}, Summary: "updated"}
		if err := log.record(id, "hash", result, now); err != nil {
			tb.Fatal(err)
		}
		result.ChangedIDs[0] = "mutated"
	}
	if len(log) != maxReceipts {
		tb.Fatalf("log grew to %d receipts", len(log))
	}
	if _, ok, err := log.lookup("request-0", "hash", now); ok || err != nil {
		tb.Fatal("replayed evicted request")
	}
	if _, ok, err := log.lookup("request-1", "other", now); ok || !errors.Is(err, ErrIdempotencyConflict) {
		tb.Fatalf("request ID reuse: %v, %v", ok, err)
	}
	raw, err := json.Marshal(log)
	if err != nil {
		tb.Fatal(err)
	}
	var restored ReceiptLog
	if err := json.Unmarshal(raw, &restored); err != nil {
		tb.Fatal(err)
	}
	want := ChangeSummary{Revision: 2, ChangedIDs: []ObjectID{"row_1"}, Summary: "updated"}
	for range 2 {
		got, ok, err := restored.lookup("request-1", "hash", now.Add(receiptWindow-time.Nanosecond))
		if err != nil || !ok || !reflect.DeepEqual(got, want) {
			tb.Fatalf("replay: %+v, %v, %v", got, ok, err)
		}
		got.ChangedIDs[0] = "mutated"
	}
	later := now.Add(receiptWindow)
	if _, ok, err := restored.lookup("request-1", "other", later); ok || err != nil {
		tb.Fatal("expired receipt still blocks reuse")
	}
	if err := restored.record("next", "hash", want, later); err != nil || len(restored) != 1 {
		tb.Fatalf("expired receipts retained: %d, %v", len(restored), err)
	}
}

func TestReceiptRejectsUnboundedOrInvalidResults(tb *testing.T) {
	var log ReceiptLog
	for _, result := range []ChangeSummary{
		{Summary: strings.Repeat("x", 1025)}, {Summary: "\xff"},
		{ChangedIDs: []ObjectID{"../private"}}, {ChangedIDs: slices.Repeat([]ObjectID{"row"}, 129)},
	} {
		if err := log.record("id", "hash", result, time.Now()); err == nil || len(log) != 0 {
			tb.Fatalf("recorded invalid result: %v", err)
		}
	}
}
