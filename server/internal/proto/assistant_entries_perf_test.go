package proto

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sync"
	"testing"
	"time"
)

// decodeEntryAlwaysScanning is AssistantEntry's decoder as it was when every entry holding a null was scanned a second
// time, whether or not it had a deadline to clear. The current decoder must agree with it.
func decodeEntryAlwaysScanning(e *AssistantEntry, data []byte, strict bool) error {
	type alias AssistantEntry
	a := alias(*e)
	if strict {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&a); err != nil {
			return err
		}
		if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
			return errors.New("assistant entry: trailing data")
		}
	} else if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*e = AssistantEntry(a)
	if bytes.Contains(data, []byte("null")) && assistantEntryExpiresAtNull(data) {
		e.ExpiresAt = time.Time{}
	}
	return nil
}

// entryReceivers are the entries decoded into. Each call builds a new one, because a decode writes through the slices
// and pointers its receiver already holds.
var entryReceivers = []struct {
	name  string
	entry func() AssistantEntry
}{
	{"empty", func() AssistantEntry { return AssistantEntry{} }},
	{"deadline", func() AssistantEntry {
		return AssistantEntry{ExpiresAt: time.Date(2026, 12, 25, 8, 30, 0, 0, time.UTC)}
	}},
	{"zero instant off UTC", func() AssistantEntry {
		return AssistantEntry{ExpiresAt: time.Time{}.In(time.FixedZone("", 8*3600))}
	}},
	{"used", func() AssistantEntry {
		reversible := true
		return AssistantEntry{ID: "entry-0", Type: AssistantEntryTypeDecision, Text: "Stage it", Category: []string{"work"},
			Tag: []string{"import", "release"}, ExpiresAt: time.Date(2026, 12, 25, 8, 30, 0, 0, time.UTC),
			Decision: &AssistantEntryDecision{Options: []string{"a", "b"}, Selected: []string{"a"}, Reversible: &reversible}}
	}},
}

func checkEntryDecode(t *testing.T, data string) {
	t.Helper()
	for _, r := range entryReceivers {
		for _, strict := range []bool{false, true} {
			got, want := r.entry(), r.entry()
			gotErr := got.unmarshalJSON([]byte(data), strict)
			wantErr := decodeEntryAlwaysScanning(&want, []byte(data), strict)
			if g, w := fmt.Sprintf("%T %v", gotErr, gotErr), fmt.Sprintf("%T %v", wantErr, wantErr); g != w {
				t.Errorf("%s into %s, strict %v: error %s, want %s", data, r.name, strict, g, w)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s into %s, strict %v:\ngot  %+v\nwant %+v", data, r.name, strict, got, want)
			}
		}
	}
}

func TestAssistantEntryDecodeMatchesAlwaysScanning(t *testing.T) {
	for _, data := range []string{
		`{}`,
		`null`,
		` {"expires_at" : null } ` + "\n",
		`{"id":"entry-1"}`,
		`{"expires_at":"2027-01-02T03:04:05Z"}`,
		`{"expires_at":"2027-01-02T03:04:05+08:00","category":null}`,
		// Repeated names, in one case and across cases.
		`{"expires_at":"2027-01-02T03:04:05Z","expires_at":null}`,
		`{"expires_at":null,"expires_at":"2027-01-02T03:04:05Z"}`,
		`{"expires_at":null,"EXPIRES_AT":"2027-01-02T03:04:05Z","Expires_At":null}`,
		// Escaped names; U+017F folds to s.
		`{"expires\u005fat":null}`,
		`{"\u0045xpires_at":"2027-01-02T03:04:05Z","expires_a\u0074":null}`,
		`{"expire\u017f_at":null}`,
		"{\"expire\u017f_at\":null}",
		// Names that are not the deadline.
		`{"expiresat":null,"expires-at":null,"expires_at ":null}`,
		// The zero instant, with and without an offset.
		`{"expires_at":"0001-01-01T00:00:00Z"}`,
		`{"expires_at":"0001-01-01T08:00:00+08:00"}`,
		`{"expires_at":"0001-01-01T00:00:00Z","expires_at":null}`,
		`{"expires_at":"0001-01-01T08:00:00+08:00","expires_at":null}`,
		// A null in another field, or only in text.
		`{"decision":{"options":null,"selected":null,"rejected":null,"reason":"","reversible":null}}`,
		`{"source":{"machine":"m1","expires_at":null}}`,
		`{"future":{"expires_at":null}}`,
		`{"text":"null","quote":"\"expires_at\":null"}`,
		// Failures.
		``,
		`[null]`,
		`{"expires_at":null`,
		`{"expires_at":null}{"expires_at":null}`,
		`{"id":"entry-1","expires_at":null,"text":7}`,
		`{"expires_at":null,"expires_at":123}`,
		`{"expires_at":"null"}`,
	} {
		checkEntryDecode(t, data)
	}
}

// TestAssistantEntryNullDeadline states the outcomes themselves. Deadlines are compared with ==, not Equal: a cleared
// one is time.Time{}, without the location a zero instant written with an offset carries.
func TestAssistantEntryNullDeadline(t *testing.T) {
	deadline := time.Date(2026, 12, 25, 8, 30, 0, 0, time.UTC)
	zeroOffUTC := time.Time{}.In(time.FixedZone("", 8*3600))
	for _, tc := range []struct {
		name string
		have time.Time
		data string
		want time.Time
	}{
		{"null clears", deadline, `{"expires_at":null}`, time.Time{}},
		{"escaped name clears", deadline, `{"expires\u005fat":null}`, time.Time{}},
		{"folded name clears", deadline, `{"expire\u017f_at":null}`, time.Time{}},
		{"absent keeps", deadline, `{"id":"entry-1"}`, deadline},
		{"null in other fields keeps", deadline, `{"category":null,"decision":{"reversible":null}}`, deadline},
		{"no deadline stays none", time.Time{}, `{"expires_at":null}`, time.Time{}},
		{"zero instant with an offset, then null", time.Time{},
			`{"expires_at":"0001-01-01T08:00:00+08:00","expires_at":null}`, time.Time{}},
		{"null clears a held zero instant with an offset", zeroOffUTC, `{"expires_at":null}`, time.Time{}},
		{"absent keeps a held zero instant with an offset", zeroOffUTC, `{"category":null}`, zeroOffUTC},
	} {
		for _, strict := range []bool{false, true} {
			e := AssistantEntry{ExpiresAt: tc.have}
			if err := e.unmarshalJSON([]byte(tc.data), strict); err != nil {
				t.Fatalf("%s, strict %v: %v", tc.name, strict, err)
			}
			if e.ExpiresAt != tc.want {
				t.Errorf("%s, strict %v: deadline %#v, want %#v", tc.name, strict, e.ExpiresAt, tc.want)
			}
		}
	}
}

// Readers decode the same stored bytes at once (for -race).
func TestAssistantEntryDecodeConcurrently(t *testing.T) {
	data := storedEntryJSON(1, `["work"]`, "null")
	var want AssistantEntry
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 50 {
				got := AssistantEntry{ExpiresAt: time.Date(2026, 12, 25, 8, 30, 0, 0, time.UTC)}
				if err := json.Unmarshal(data, &got); err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("got %+v (%v), want %+v", got, err, want)
				}
			}
		})
	}
	wg.Wait()
}

// storedEntryJSON is an entry as the ledger's jsonb column returns it: spaced, with shorter keys first.
func storedEntryJSON(i int, category, expiresAt string) []byte {
	return fmt.Appendf(nil, `{"at": "2026-11-01T10:00:00.123456Z", "by": "user", "id": "entry-%03d", "tag": ["import", "release"], `+
		`"text": "Run the whole test suite before a release and post the result in the release thread.", "type": "decision", `+
		`"quote": "run everything before we ship", `+
		`"scope": {"machine": ["m1"], "project": ["app"], "executor": "any", "personal": false}, "trust": "user_verbatim", `+
		`"source": {"machine": "m1", "session": "s1", "msg_uuid": "u1"}, "status": "active", "category": %s, `+
		`"decision": {"reason": "a release broke", "options": ["all", "some"], "rejected": ["some"], "selected": ["all"], "reversible": true}, `+
		`"expires_at": %s, "supersedes": "", "relayed_via": [], "origin_space": "work"}`, i, category, expiresAt)
}

func benchmarkEntryDecode(b *testing.B, raw []byte) {
	b.ReportAllocs()
	for b.Loop() {
		var e AssistantEntry
		if err := json.Unmarshal(raw, &e); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkDecodeAssistantEntryNoDeadline decodes the usual stored entry: its only null is the absent deadline.
func BenchmarkDecodeAssistantEntryNoDeadline(b *testing.B) {
	benchmarkEntryDecode(b, storedEntryJSON(1, `["work"]`, `null`))
}

// BenchmarkDecodeAssistantEntryDeadlineAndNull decodes an entry with a deadline and a null elsewhere, which still needs
// the second scan.
func BenchmarkDecodeAssistantEntryDeadlineAndNull(b *testing.B) {
	benchmarkEntryDecode(b, storedEntryJSON(1, `null`, `"2027-01-02T03:04:05Z"`))
}

// BenchmarkDecodeAssistantEntryPage decodes a page of 200 stored entries, one in ten with a deadline, row by row as the
// ledger's list query does.
func BenchmarkDecodeAssistantEntryPage(b *testing.B) {
	rows := make([][]byte, 200)
	for i := range rows {
		expiresAt := `null`
		if i%10 == 0 {
			expiresAt = `"2027-01-02T03:04:05Z"`
		}
		rows[i] = storedEntryJSON(i, `["work"]`, expiresAt)
	}
	b.ReportAllocs()
	for b.Loop() {
		entries := []AssistantEntry{}
		for _, raw := range rows {
			var e AssistantEntry
			if err := json.Unmarshal(raw, &e); err != nil {
				b.Fatal(err)
			}
			entries = append(entries, e)
		}
	}
}
