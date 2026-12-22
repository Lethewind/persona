package settle

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// History-era settlement golden cases: history-era evidence isolation at the
// pure settlement boundary. The JSON fixture is fully synthetic; this test runs
// every case and additionally pins deterministic repeated settlement.

type historyEraWantCurrent struct {
	Value     string `json:"value"`
	Era       string `json:"era"`
	Confirmed bool   `json:"confirmed"`
	SingleASR bool   `json:"single_asr"`
	VtF       string `json:"vt_f"`
}

type historyEraWant struct {
	Current    []historyEraWantCurrent `json:"current"`
	Historical []historyEraWantCurrent `json:"historical"`
	Closed     []ClosedInterval        `json:"closed"`
	Dropped    []DroppedRecord         `json:"dropped"`
}

type historyEraCase struct {
	ID    string         `json:"id"`
	Desc  string         `json:"desc"`
	Input Input          `json:"input"`
	Want  historyEraWant `json:"want"`
}

type historyEraFile struct {
	Cases []historyEraCase `json:"cases"`
}

func loadHistoryEraCases(t *testing.T) []historyEraCase {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "golden", "history_cases.json"))
	if err != nil {
		t.Fatalf("read history golden fixture: %v", err)
	}
	var gf historyEraFile
	if err := json.Unmarshal(raw, &gf); err != nil {
		t.Fatalf("parse history golden fixture: %v", err)
	}
	if len(gf.Cases) < 7 {
		t.Fatalf("history fixture has %d cases, want at least 7", len(gf.Cases))
	}
	return gf.Cases
}

func findCurrent(d Decision, value string) *CurrentValue {
	for i := range d.Current {
		if d.Current[i].Value == value {
			return &d.Current[i]
		}
	}
	return nil
}

func findHistorical(d Decision, value string) *HistoricalValue {
	for i := range d.Historical {
		if d.Historical[i].Value == value {
			return &d.Historical[i]
		}
	}
	return nil
}

func closedSet(d Decision) map[string]string {
	m := map[string]string{}
	for _, c := range d.Closed {
		m[c.ID] = c.ValidTo
	}
	return m
}

func droppedSet(d Decision) map[string]DropReason {
	m := map[string]DropReason{}
	for _, dr := range d.Dropped {
		m[dr.ID] = dr.Reason
	}
	return m
}

// TestHistoryEraGolden runs the declarative history-era fixture table.
func TestHistoryEraGolden(t *testing.T) {
	cases := loadHistoryEraCases(t)
	for _, tc := range cases {
		tc := tc
		t.Run(tc.ID, func(t *testing.T) {
			d := Settle(tc.Input)

			if len(d.Current) != len(tc.Want.Current) {
				t.Fatalf("current count = %d (%+v), want %d; decision=%+v",
					len(d.Current), d.Current, len(tc.Want.Current), d)
			}
			for _, w := range tc.Want.Current {
				cv := findCurrent(d, w.Value)
				if cv == nil {
					t.Errorf("current value %q missing; got %+v", w.Value, d.Current)
					continue
				}
				if cv.Era != w.Era {
					t.Errorf("current %q era = %q, want %q", w.Value, cv.Era, w.Era)
				}
				if cv.Confirmed != w.Confirmed {
					t.Errorf("current %q confirmed = %v, want %v", w.Value, cv.Confirmed, w.Confirmed)
				}
				if cv.SingleASR != w.SingleASR {
					t.Errorf("current %q single_asr = %v, want %v", w.Value, cv.SingleASR, w.SingleASR)
				}
				if w.VtF != "" && (cv.Vt == nil || cv.Vt.F != w.VtF) {
					got := ""
					if cv.Vt != nil {
						got = cv.Vt.F
					}
					t.Errorf("current %q vt.f = %q, want %q (historical date mark)", w.Value, got, w.VtF)
				}
			}

			if len(d.Historical) != len(tc.Want.Historical) {
				t.Fatalf("historical count = %d (%+v), want %d",
					len(d.Historical), d.Historical, len(tc.Want.Historical))
			}
			for _, w := range tc.Want.Historical {
				hv := findHistorical(d, w.Value)
				if hv == nil {
					t.Errorf("historical value %q missing; got %+v", w.Value, d.Historical)
					continue
				}
				if hv.Era != entry.EraHistory {
					t.Errorf("historical %q era = %q, want %q", w.Value, hv.Era, entry.EraHistory)
				}
				if hv.Confirmed != w.Confirmed {
					t.Errorf("historical %q confirmed = %v, want %v", w.Value, hv.Confirmed, w.Confirmed)
				}
			}
			for _, hv := range d.Historical {
				if hv.Era != entry.EraHistory {
					t.Errorf("every Historical row must carry era=history, got %+v", hv)
				}
			}

			gotClosed := closedSet(d)
			wantClosed := map[string]string{}
			for _, c := range tc.Want.Closed {
				wantClosed[c.ID] = c.ValidTo
			}
			if !reflect.DeepEqual(gotClosed, wantClosed) {
				t.Errorf("closed = %v, want %v", gotClosed, wantClosed)
			}

			gotDropped := droppedSet(d)
			wantDropped := map[string]DropReason{}
			for _, dr := range tc.Want.Dropped {
				wantDropped[dr.ID] = dr.Reason
			}
			if !reflect.DeepEqual(gotDropped, wantDropped) {
				t.Errorf("dropped = %v, want %v", gotDropped, wantDropped)
			}
		})
	}
}

// TestHistoryEraDeterministicReplay repeats the stable-fill case and asserts
// the decisions are byte-identical for the history settlement path.
func TestHistoryEraDeterministicReplay(t *testing.T) {
	cases := loadHistoryEraCases(t)
	var tc *historyEraCase
	for i := range cases {
		if cases[i].ID == "case-30-stable-empty-slot-filled-by-history-with-date-mark" {
			tc = &cases[i]
		}
	}
	if tc == nil {
		t.Fatal("stable-empty-slot history case not found")
	}
	d1 := Settle(tc.Input)
	d2 := Settle(tc.Input)
	b1, _ := json.Marshal(d1)
	b2, _ := json.Marshal(d2)
	if string(b1) != string(b2) {
		t.Fatalf("repeated settlement differs:\n%s\n%s", b1, b2)
	}
	// Slices must be non-nil and sorted for stable JSON.
	if d1.Historical == nil || d1.Current == nil {
		t.Fatalf("decision slices must be non-nil: %+v", d1)
	}
}

// TestHistoryEraPartitionClassifiesEra records the partition predicate contract.
func TestHistoryEraPartitionClassifiesEra(t *testing.T) {
	hist := Record{ID: "h", Evs: []entry.Evidence{{Era: entry.EraHistory}, {Era: entry.EraHistory}}}
	live := Record{ID: "l", Evs: []entry.Evidence{{}}}
	mixed := Record{ID: "m", Evs: []entry.Evidence{{Era: entry.EraHistory}, {}}}
	noEv := Record{ID: "n"}
	if !recordHistoryEra(hist) {
		t.Error("all-history record must classify as history")
	}
	if recordHistoryEra(live) || recordHistoryEra(mixed) || recordHistoryEra(noEv) {
		t.Error("live/mixed/empty records must classify as live")
	}
	livePart, histPart := partitionHistoryRecords([]Record{live, hist, mixed, noEv})
	gotLive := []string{}
	for _, r := range livePart {
		gotLive = append(gotLive, r.ID)
	}
	gotHist := []string{}
	for _, r := range histPart {
		gotHist = append(gotHist, r.ID)
	}
	sort.Strings(gotLive)
	sort.Strings(gotHist)
	if !reflect.DeepEqual(gotLive, []string{"l", "m", "n"}) {
		t.Errorf("live partition = %v", gotLive)
	}
	if !reflect.DeepEqual(gotHist, []string{"h"}) {
		t.Errorf("history partition = %v", gotHist)
	}
}
