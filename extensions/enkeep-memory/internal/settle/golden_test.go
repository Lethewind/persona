package settle

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// goldenWant is the asserted projection of a GoldenCase.
type goldenWant struct {
	CurrentValues    []string         `json:"current_values"`
	CurrentConfirmed []bool           `json:"current_confirmed,omitempty"`
	CurrentSingleASR []bool           `json:"current_single_asr,omitempty"`
	Closed           []ClosedInterval `json:"closed"`
	DisputedValues   []string         `json:"disputed_values"`
	Dropped          []DroppedRecord  `json:"dropped"`
	AbsentIDs        []string         `json:"absent_ids,omitempty"`
}

type goldenCase struct {
	ID    string     `json:"id"`
	Name  string     `json:"name"`
	Input Input      `json:"input"`
	Want  goldenWant `json:"want"`
}

type goldenFile struct {
	Cases []goldenCase `json:"cases"`
}

func loadGoldenCases(t *testing.T) []goldenCase {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "golden", "cases.json"))
	if err != nil {
		t.Fatalf("read golden cases: %v", err)
	}
	var gf goldenFile
	if err := json.Unmarshal(raw, &gf); err != nil {
		t.Fatalf("parse golden cases: %v", err)
	}
	return gf.Cases
}

func decisionIDSet(d Decision) map[string]bool {
	ids := map[string]bool{}
	for _, cv := range d.Current {
		ids[cv.RecordID] = true
	}
	for _, c := range d.Closed {
		ids[c.ID] = true
	}
	for _, dp := range d.Disputed {
		for _, id := range dp.RecordIDs {
			ids[id] = true
		}
	}
	for _, dr := range d.Dropped {
		ids[dr.ID] = true
	}
	return ids
}

// TestGoldenTable runs every declarative synthetic golden case in
// testdata/golden/cases.json (case-01 through case-14).
func TestGoldenTable(t *testing.T) {
	cases := loadGoldenCases(t)
	seen := map[string]bool{}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.ID, func(t *testing.T) {
			seen[tc.ID] = true
			d := Settle(tc.Input)

			gotValues := make([]string, 0, len(d.Current))
			gotConfirmed := make([]bool, 0, len(d.Current))
			gotSingleASR := make([]bool, 0, len(d.Current))
			for _, cv := range d.Current {
				gotValues = append(gotValues, cv.Value)
				gotConfirmed = append(gotConfirmed, cv.Confirmed)
				gotSingleASR = append(gotSingleASR, cv.SingleASR)
			}
			if !reflect.DeepEqual(gotValues, tc.Want.CurrentValues) {
				t.Errorf("[%s] current values = %v, want %v\n decision=%+v", tc.ID, gotValues, tc.Want.CurrentValues, d)
			}
			if tc.Want.CurrentConfirmed != nil && !reflect.DeepEqual(gotConfirmed, tc.Want.CurrentConfirmed) {
				t.Errorf("[%s] current confirmed = %v, want %v", tc.ID, gotConfirmed, tc.Want.CurrentConfirmed)
			}
			if tc.Want.CurrentSingleASR != nil && !reflect.DeepEqual(gotSingleASR, tc.Want.CurrentSingleASR) {
				t.Errorf("[%s] current single_asr = %v, want %v", tc.ID, gotSingleASR, tc.Want.CurrentSingleASR)
			}
			if !reflect.DeepEqual(d.Closed, tc.Want.Closed) {
				t.Errorf("[%s] closed = %+v, want %+v", tc.ID, d.Closed, tc.Want.Closed)
			}
			gotDisputed := make([]string, 0, len(d.Disputed))
			for _, dp := range d.Disputed {
				gotDisputed = append(gotDisputed, dp.Value)
			}
			if !reflect.DeepEqual(gotDisputed, tc.Want.DisputedValues) {
				t.Errorf("[%s] disputed values = %v, want %v", tc.ID, gotDisputed, tc.Want.DisputedValues)
			}
			if !reflect.DeepEqual(d.Dropped, tc.Want.Dropped) {
				t.Errorf("[%s] dropped = %+v, want %+v", tc.ID, d.Dropped, tc.Want.Dropped)
			}
			ids := decisionIDSet(d)
			for _, absent := range tc.Want.AbsentIDs {
				if ids[absent] {
					t.Errorf("[%s] record %q must be absent from the decision but appeared: %+v", tc.ID, absent, d)
				}
			}
		})
	}

	// Coverage manifest: every declarative case in the JSON fixture set must be present.
	// Core tombstone, anchor, as-of/lifecycle, ASR, weak-evidence, and replay properties have dedicated tests.
	required := []string{"case-01", "case-02", "case-03", "case-04", "case-05", "case-06", "case-07", "case-08", "case-09", "case-10", "case-11", "case-12", "case-13", "case-14"}
	for _, id := range required {
		if !seen[id] {
			t.Errorf("golden case %s missing from testdata/golden/cases.json", id)
		}
	}
}

// TestGolden_CorrectionTombstoneNoResurrection verifies correction tombstones end to end with the
// synthetic event file testdata/correction_events.jsonl: a face-to-face C1
// correction flips the slot, closes the old interval and writes the value
// tombstone; replaying the old answer under a different surface wording but the
// same canonical value is dropped at the entry and never resurrects the old
// value.
func TestGolden_CorrectionTombstoneNoResurrection(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "correction_events.jsonl"))
	if err != nil {
		t.Fatalf("read g5 fixture: %v", err)
	}
	events, issues := DecodeCorrections(bytes.NewReader(raw))
	if len(issues) != 0 {
		t.Fatalf("decode g5 fixture issues: %+v", issues)
	}
	if len(events) != 1 {
		t.Fatalf("g5 events = %d, want 1", len(events))
	}
	corr := events[0]
	slot := "self|career.level"
	corr.ValueFP = Fingerprint(slot, "synth-level-b") // wire the real double-key fingerprint

	oldRec := Record{
		ID: "case-15-old-typed", Slot: slot, Value: "synth-level-b", Kind: entry.KindState,
		Evs: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-case-15-old", Day: "2026-11-20", N: 8,
			Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
		}},
	}
	in1 := Input{Slot: slot, AsOf: "2026-12-05", Records: []Record{oldRec}, Corrections: []CorrectionEvent{corr}}
	d1 := Settle(in1)

	if len(d1.Current) != 1 || d1.Current[0].Value != "synth-level-c" || !d1.Current[0].Confirmed {
		t.Fatalf("case-15 phase1 current = %+v, want one confirmed synth-level-c", d1.Current)
	}
	if !hasDropped(d1, "case-15-old-typed", DropTombstone) {
		t.Errorf("case-15 phase1 old record not dropped tombstone: %+v", d1.Dropped)
	}
	if !hasClosed(d1, "case-15-old-typed", "2026-12-05") {
		t.Errorf("case-15 phase1 closure = %+v, want case-15-old-typed -> 2026-12-05", d1.Closed)
	}

	// Replay: the stored old answer is re-fed with a reworded quote/surface but
	// the same canonical slot value; the corrected new value is also present.
	replayRec := Record{
		ID: "case-15-replay-reworded", Slot: slot, Value: "synth-level-b", Kind: entry.KindState,
		Evs: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-case-15-old", Day: "2026-11-20", N: 8,
			Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
			Quote: "synthetic replayed wording with a different surface sentence",
		}},
	}
	newRec := Record{
		ID: "case-15-new-confirmed", Slot: slot, Value: "synth-level-c", Kind: entry.KindState,
		Evs: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-case-15-correction-line", Day: "2026-12-05", N: 14,
			Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection,
		}},
	}
	in2 := Input{Slot: slot, AsOf: "2026-12-05", Records: []Record{replayRec, newRec}, Corrections: []CorrectionEvent{corr}}
	d2 := Settle(in2)

	if len(d2.Current) != 1 || d2.Current[0].Value != "synth-level-c" {
		t.Fatalf("case-15 replay current = %+v, want only synth-level-c", d2.Current)
	}
	if !hasDropped(d2, "case-15-replay-reworded", DropTombstone) {
		t.Errorf("case-15 replayed old answer must be dropped tombstone: %+v", d2.Dropped)
	}
	for _, dp := range d2.Disputed {
		if dp.Value == "synth-level-b" {
			t.Errorf("case-15 old value synth-level-b must not even be disputed after tombstone: %+v", d2.Disputed)
		}
	}
	// Repeated replay is byte-identical.
	b1 := mustMarshalDecision(t, d2)
	b2 := mustMarshalDecision(t, Settle(in2))
	if !bytes.Equal(b1, b2) {
		t.Error("case-15 repeated settlement produced different decision bytes")
	}
}

// TestGolden_BirthYearAnchorAge verifies that the birth year anchor stays the
// single stored record across year boundaries while the generic age derivation
// changes; no per-year records are created.
func TestGolden_BirthYearAnchorAge(t *testing.T) {
	spec, ok := CoreSlot("bio.birth_year")
	if !ok {
		t.Fatal("bio.birth_year missing from core table")
	}
	if spec.Derive != DeriveAge || spec.Cardinality != CardinalitySingle || spec.Stability != StabilityStable {
		t.Fatalf("bio.birth_year spec = %+v, want single/stable/derive=age", spec)
	}
	birth := Record{
		ID: "case-16-birth-year", Slot: "self|bio.birth_year", Value: "1901", Kind: entry.KindState,
		Evs: []entry.Evidence{{Source: entry.SrcAbout, Ref: "about/me", Day: "2020-01-01", Who: entry.WhoSelf, Authority: entry.AuthDirectSelfStatement}},
	}
	wantAge := map[string]string{"2026-01-01": "125", "2026-12-05": "125", "2027-01-01": "126", "2030-06-01": "129"}
	for asOf, want := range wantAge {
		d := Settle(Input{Slot: "self|bio.birth_year", AsOf: asOf, Records: []Record{birth}})
		if len(d.Current) != 1 || d.Current[0].Value != "1901" {
			t.Fatalf("case-16 asOf=%s current = %+v, want the single anchor 1901", asOf, d.Current)
		}
		got, ok := DeriveValue(spec, birth, asOf)
		if !ok || got != want {
			t.Errorf("case-16 age at %s = %q,%v want %q", asOf, got, ok, want)
		}
	}

	// The generic tenure registry works for any interval-anchored slot and is
	// not tied to the birth-year attribute name.
	tenureSpec := SlotSpec{Slot: "career.employer", Cardinality: CardinalitySingle, Derive: DeriveTenure}
	employer := Record{
		ID: "case-16-employer", Slot: "self|career.employer", Value: "synth-employer", Kind: entry.KindState,
		Vt: &entry.ValidTime{F: "2018-06", P: entry.VTPrecMonth, B: entry.VTBasisStated},
	}
	if got, ok := DeriveValue(tenureSpec, employer, "2026-12-05"); !ok || got != "8" {
		t.Errorf("tenure derive = %q,%v want 8", got, ok)
	}
	if _, ok := DeriveValue(SlotSpec{Derive: "unknown-derive"}, birth, "2026-12-05"); ok {
		t.Error("unknown derive name must return ok=false")
	}
}

// TestGolden_RecordingCorrectionStaysASR verifies the ASR speech floor: a
// recording row carrying correction authority and "not A, but B" wording is
// still derived as C3 asr and can never become C1; at settlement it cannot flip
// an established typed current.
func TestGolden_RecordingCorrectionStaysASR(t *testing.T) {
	recEv := entry.Evidence{
		Source: entry.SrcRecording, Ref: "recordings/synth-case-17-rec", Day: "2026-12-05", N: 3,
		Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection,
		Quote: "synthetic transcript correction statement",
	}
	if got := ChannelOf(recEv, entry.UnitMeta{}); got != entry.ChannelASR {
		t.Fatalf("case-17 ChannelOf = %q, want asr (speech floor)", got)
	}
	// The settle wrapper must agree with the entry implementation.
	if got := ChannelOf(recEv, entry.UnitMeta{Kind: "recordings"}); got != entry.ChannelASR {
		t.Fatalf("case-17 meta-kind channel = %q, want asr", got)
	}

	old := Record{
		ID: "case-17-typed-current", Slot: "self|career.level", Value: "synth-level-b", Kind: entry.KindState,
		Evs: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-case-17-typed", Day: "2026-10-01", N: 8, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement}},
	}
	chal := Record{
		ID: "case-17-rec-correction", Slot: "self|career.level", Value: "synth-level-c", Kind: entry.KindState,
		Evs: []entry.Evidence{recEv},
	}
	d := Settle(Input{Slot: "self|career.level", AsOf: "2026-12-05", Records: []Record{old, chal}})
	if len(d.Current) != 1 || d.Current[0].Value != "synth-level-b" {
		t.Fatalf("case-17 current = %+v, want synth-level-b unchanged", d.Current)
	}
	if len(d.Disputed) != 1 || d.Disputed[0].Value != "synth-level-c" || d.Disputed[0].Channel != entry.ChannelASR {
		t.Fatalf("case-17 disputed = %+v, want synth-level-c/asr", d.Disputed)
	}
}

// TestGolden_PropertySingleWeakEvidence verifies that for every
// one of the 15 locked core slots, any single C3 or C4 evidence row (eight
// synthetic shapes) must not change the established confirmed current value.
// For single slots the Current set stays exactly the seed; for the two multi
// slots the seed stays confirmed and the weak challenger is never confirmed.
func TestGolden_PropertySingleWeakEvidence(t *testing.T) {
	variants := []struct {
		name  string
		value string
		ev    entry.Evidence
		meta  entry.UnitMeta
	}{
		{"c3_recording_self", "synth-case-18-asr", entry.Evidence{Source: entry.SrcRecording, Ref: "recordings/synth-case-18", Day: "2026-12-01", N: 2, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement}, entry.UnitMeta{}},
		{"c3_recording_correction_authority", "synth-case-18-asr-corr", entry.Evidence{Source: entry.SrcRecording, Ref: "recordings/synth-case-18-corr", Day: "2026-12-01", N: 3, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection}, entry.UnitMeta{}},
		{"c3_transcribed_chat_voice", "synth-case-18-voice", entry.Evidence{Source: entry.SrcChat, Ref: "chats/synth-case-18-voice", Day: "2026-12-01", N: 4, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement}, entry.UnitMeta{Transcribed: true}},
		{"c3_single_uncertain", "synth-case-18-unc", entry.Evidence{Source: entry.SrcRecording, Ref: "recordings/synth-case-18-unc", Day: "2026-12-01", N: 5, Who: entry.WhoSelf, Role: "user", Unc: true}, entry.UnitMeta{}},
		{"c4_reported_other", "synth-case-18-reported", entry.Evidence{Source: entry.SrcChat, Ref: "chats/synth-case-18-group", Day: "2026-12-01", N: 6, Who: "person:synth-other", Role: "other", Reported: true, Authority: entry.AuthReportedByOther}, entry.UnitMeta{Kind: "group"}},
		{"c4_assistant_inferred", "synth-case-18-assistant", entry.Evidence{Source: entry.SrcAssistant, Ref: "chats/persona-synth-case-18-ai", Day: "2026-12-01", N: 7, Role: "assistant", Authority: entry.AuthAIInferred}, entry.UnitMeta{}},
		{"c4_topic_page", "synth-case-18-topic", entry.Evidence{Source: entry.SrcKB, Ref: "topics/synth-case-18-topic", Day: "2026-12-01", N: 1}, entry.UnitMeta{}},
		{"c4_scheduled_session", "synth-case-18-cron", entry.Evidence{Source: entry.SrcAssistant, Ref: "chats/persona-synth-case-18-cron", Day: "2026-12-01", N: 8, Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionScheduled, Authority: entry.AuthDirectSelfStatement}, entry.UnitMeta{}},
	}

	if len(CoreSlots) != 15 {
		t.Fatalf("core table has %d rows, want exactly 15", len(CoreSlots))
	}
	for _, spec := range CoreSlots {
		spec := spec
		slot := "self|" + spec.Slot
		seed := Record{
			ID: "case-18-seed-" + spec.Slot, Slot: slot, Value: "synth-seed-value", Kind: entry.KindState,
			Evs: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-case-18-seed", Day: "2026-09-01", N: 1, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement}},
		}
		for _, v := range variants {
			v := v
			t.Run(spec.Slot+"/"+v.name, func(t *testing.T) {
				chal := Record{ID: "case-18-chal-" + v.name, Slot: slot, Value: v.value, Kind: entry.KindState, Meta: v.meta, Evs: []entry.Evidence{v.ev}}
				d := Settle(Input{Slot: slot, AsOf: "2026-12-05", Records: []Record{seed, chal}})

				seedConfirmed := false
				for _, cv := range d.Current {
					if cv.Value == "synth-seed-value" && cv.Confirmed {
						seedConfirmed = true
					}
				}
				if !seedConfirmed {
					t.Fatalf("seed current lost for %s/%s: current=%+v disputed=%+v dropped=%+v", spec.Slot, v.name, d.Current, d.Disputed, d.Dropped)
				}
				if spec.IsSingle() {
					if len(d.Current) != 1 || d.Current[0].Value != "synth-seed-value" {
						t.Fatalf("single slot %s changed under %s: current=%+v", spec.Slot, v.name, d.Current)
					}
				} else {
					for _, cv := range d.Current {
						if cv.Value == v.value && cv.Confirmed {
							t.Fatalf("multi slot %s let weak challenger %s become confirmed: %+v", spec.Slot, v.name, cv)
						}
					}
				}
			})
		}
	}
}

// TestGolden_IdempotentReplayZeroModel verifies that repeated settlement of
// the frozen replay corpus is byte-identical, a JSON round-trip of the input
// reproduces the decision, and replaying the same stored answers under a rule
// table change stays deterministic with no model call (the package imports no
// model/clock/IO core dependency; see TestPackagePurity).
func TestGolden_IdempotentReplayZeroModel(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "replay_window.json"))
	if err != nil {
		t.Fatalf("read g18 fixture: %v", err)
	}
	var in Input
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatalf("parse g18 input: %v", err)
	}

	d1 := Settle(in)
	b1 := mustMarshalDecision(t, d1)
	for i := 0; i < 3; i++ {
		b := mustMarshalDecision(t, Settle(in))
		if !bytes.Equal(b, b1) {
			t.Fatalf("case-24 repeat %d decision bytes differ", i+1)
		}
	}

	// JSON round-trip of the whole input (the way stored answers are replayed).
	inBytes, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var inRT Input
	if err := json.Unmarshal(inBytes, &inRT); err != nil {
		t.Fatal(err)
	}
	if b := mustMarshalDecision(t, Settle(inRT)); !bytes.Equal(b, b1) {
		t.Error("case-24 JSON round-trip input produced different decision bytes")
	}

	// Rule-table change that does not touch adjudication (self-card projection
	// flag is a self-card surface concern): settlement output stays byte-identical.
	inRuleProjection := in
	inRuleProjection.Spec = SlotSpec{Slot: in.Slot, Cardinality: CardinalitySingle, Stability: StabilityVolatile, ProjectToSelfCard: false}
	if b := mustMarshalDecision(t, Settle(inRuleProjection)); !bytes.Equal(b, b1) {
		t.Error("case-24 projection-flag rule change altered settlement decision bytes")
	}

	// A real adjudication rule change (single → multi cardinality) replays the
	// same stored answers through the pure engine and is itself deterministic
	// across repeats; no model is involved anywhere in this package.
	inRuleCard := in
	inRuleCard.Spec = SlotSpec{Slot: in.Slot, Cardinality: CardinalityMulti}
	dCard1 := Settle(inRuleCard)
	bCard1 := mustMarshalDecision(t, dCard1)
	if bCard2 := mustMarshalDecision(t, Settle(inRuleCard)); !bytes.Equal(bCard1, bCard2) {
		t.Error("case-24 cardinality rule variant not idempotent")
	}
	if len(dCard1.Current) < len(d1.Current) {
		t.Fatalf("multi variant should coexist at least as many values: single=%d multi=%d", len(d1.Current), len(dCard1.Current))
	}
}

// TestPackagePurity statically enforces the settle package's purity constraint:
// every non-test Go file in the settle package imports only the standard library
// and internal/entry — no os/net/time/exec and no model/curate packages. The
// codec is allowed io/bufio/encoding-json. This is the machine-checked half of
// the "zero I/O core, zero clock, zero model" guarantee.
func TestPackagePurity(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	dir := filepath.Dir(thisFile)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, ent := range entries {
		name := ent.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		imports := extractImports(string(src))
		for _, imp := range imports {
			switch {
			case strings.HasPrefix(imp, "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"):
				continue
			case isStdlibImport(imp):
				switch imp {
				case "time", "os", "net", "net/http", "os/exec", "database/sql", "syscall":
					t.Errorf("%s imports forbidden core dependency %q (settle core must be I/O/clock/model free)", name, imp)
				}
				continue
			default:
				t.Errorf("%s imports non-allowlisted package %q", name, imp)
			}
		}
	}
}

func extractImports(src string) []string {
	var out []string
	inBlock := false
	for _, line := range strings.Split(src, "\n") {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "import (") {
			inBlock = true
			continue
		}
		if inBlock {
			if trim == ")" {
				inBlock = false
				continue
			}
			if i := strings.Index(trim, "\""); i >= 0 {
				j := strings.Index(trim[i+1:], "\"")
				if j >= 0 {
					out = append(out, trim[i+1:i+1+j])
				}
			}
			continue
		}
		if strings.HasPrefix(trim, "import ") {
			if i := strings.Index(trim, "\""); i >= 0 {
				j := strings.Index(trim[i+1:], "\"")
				if j >= 0 {
					out = append(out, trim[i+1:i+1+j])
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

func isStdlibImport(p string) bool {
	if strings.HasPrefix(p, "github.com/") || strings.HasPrefix(p, "golang.org/") || strings.HasPrefix(p, "gopkg.in/") {
		return false
	}
	return true
}

func mustMarshalDecision(t *testing.T, d Decision) []byte {
	t.Helper()
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatalf("marshal decision: %v", err)
	}
	return b
}

func hasDropped(d Decision, id string, reason DropReason) bool {
	for _, dr := range d.Dropped {
		if dr.ID == id && dr.Reason == reason {
			return true
		}
	}
	return false
}

func hasClosed(d Decision, id, validTo string) bool {
	for _, c := range d.Closed {
		if c.ID == id && c.ValidTo == validTo {
			return true
		}
	}
	return false
}
