package entry

import (
	"encoding/json"
	"strings"
	"testing"
)

// legacyEntryJSON is a frozen, synthetic legacy state.json Entry fragment: it
// carries none of the envelope keys (kind/vt/qual on Entry; ch/chg/unc on
// Evidence). It is written in the exact compact field order encoding/json emits for
// the struct tags. The test pins the zero-migration guarantee: load → re-serialize
// must be byte-for-byte identical (omitempty zero pollution).
const legacyEntryJSON = `{"id":"e-synth-legacy-0001","facet":"world","grain":"action","type":"career.level","text":"合成示例：用户陈述自己的职级为合成职级占位值。","subject":"self","predicate":"career.level","target":"synth-level-h","domain":"work","scopes":[{"kind":"global"}],"impact":{"moment":"every_turn","action":"answer career questions"},"evidence":[{"source":"S8","ref":"chats/synth-chat-0001","day":"2026-11-20","n":7,"speaker":"我","who":"self","role":"user","quote":"我现在是合成职级占位值","session_class":"direct_human","authority":"direct_self_statement"}],"first":"2026-11-20","last":"2026-11-20","count":1,"status":"stable","origin":"behavior","flags":["durable"],"updated":"2026-11-20T09:30:00Z"}`

// legacyEvidenceJSON is a frozen old-shape Evidence row (an S11 recording row as
// written before the channel fields existed).
const legacyEvidenceJSON = `{"source":"S11","ref":"recordings/synth-rec-0001","day":"2026-11-21","n":2,"speaker":"我","who":"self","role":"user","quote":"合成录音转写示例：这是一句普通陈述。","authority":"direct_self_statement"}`

func TestLegacyEntryJSONRoundTripByteStable(t *testing.T) {
	var e Entry
	if err := json.Unmarshal([]byte(legacyEntryJSON), &e); err != nil {
		t.Fatalf("unmarshal legacy entry: %v", err)
	}
	got, err := json.Marshal(&e)
	if err != nil {
		t.Fatalf("marshal entry: %v", err)
	}
	if string(got) != legacyEntryJSON {
		t.Fatalf("legacy Entry round-trip changed bytes\nwant: %s\ngot:  %s", legacyEntryJSON, string(got))
	}
	// The loaded values must still be usable and the new envelope fields stay zero.
	if e.Kind != "" || e.Vt != nil || e.Qual != "" {
		t.Fatalf("legacy entry picked up envelope fields: kind=%q vt=%+v qual=%q", e.Kind, e.Vt, e.Qual)
	}
	if len(e.Evidence) != 1 || e.Evidence[0].Ch != "" || e.Evidence[0].Chg || e.Evidence[0].Unc {
		t.Fatalf("legacy evidence picked up channel fields: %+v", e.Evidence)
	}
}

func TestLegacyEvidenceJSONRoundTripByteStable(t *testing.T) {
	var ev Evidence
	if err := json.Unmarshal([]byte(legacyEvidenceJSON), &ev); err != nil {
		t.Fatalf("unmarshal legacy evidence: %v", err)
	}
	got, err := json.Marshal(&ev)
	if err != nil {
		t.Fatalf("marshal evidence: %v", err)
	}
	if string(got) != legacyEvidenceJSON {
		t.Fatalf("legacy Evidence round-trip changed bytes\nwant: %s\ngot:  %s", legacyEvidenceJSON, string(got))
	}
}

// TestEnvelopeNewFieldsJSONShape pins the JSON field names and omitempty behavior
// for the envelope fields: populated records emit the expected keys and values; records
// without them emit none of the new keys.
func TestEnvelopeNewFieldsJSONShape(t *testing.T) {
	e := Entry{
		ID:     "e-synth-envelope-1",
		Facet:  World,
		Grain:  Action,
		Text:   "合成示例：带有效时间与口径的职级陈述。",
		Kind:   KindState,
		Vt:     &ValidTime{F: "2026-05", T: "2026-12", P: VTPrecMonth, B: VTBasisStated},
		Qual:   "按生效月口径，不含职级特例字段",
		Impact: Impact{Moment: "every_turn", Action: "answer career questions"},
		Evidence: []Evidence{{
			Source: SrcRecording, Ref: "recordings/synth-rec-9", Day: "2026-12-05",
			Who: WhoSelf, Role: "user", Ch: ChannelASR, Chg: true, Unc: true,
		}},
		First: "2026-12-05", Last: "2026-12-05", Count: 1,
		Status: Stable, Origin: Behavior, Updated: "2026-12-05T00:00:00Z",
	}
	b, err := json.Marshal(&e)
	if err != nil {
		t.Fatalf("marshal envelope entry: %v", err)
	}
	s := string(b)
	for _, want := range []string{
		`"kind":"state"`,
		`"vt":{"f":"2026-05","t":"2026-12","p":"month","b":"stated"}`,
		`"qual":"按生效月口径，不含职级特例字段"`,
		`"ch":"asr"`,
		`"chg":true`,
		`"unc":true`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("marshaled envelope entry missing %s\nfull: %s", want, s)
		}
	}

	// The new shape also survives a load → marshal cycle with values intact.
	var back Entry
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatalf("unmarshal envelope entry: %v", err)
	}
	if back.Kind != KindState || back.Qual != e.Qual || back.Vt == nil ||
		back.Vt.F != "2026-05" || back.Vt.T != "2026-12" || back.Vt.P != VTPrecMonth || back.Vt.B != VTBasisStated {
		t.Fatalf("envelope Entry values not preserved: kind=%q vt=%+v qual=%q", back.Kind, back.Vt, back.Qual)
	}
	ev := back.Evidence[0]
	if ev.Ch != ChannelASR || !ev.Chg || !ev.Unc {
		t.Fatalf("envelope Evidence values not preserved: %+v", ev)
	}

	// A legacy-shaped entry (no envelope values) must serialize with zero new keys.
	old := Entry{
		ID: "e-synth-old-1", Facet: World, Grain: Action, Text: "合成旧条目",
		Impact:   Impact{Moment: "kb_lookup", Action: "lookup"},
		Evidence: []Evidence{{Source: SrcChat, Ref: "chats/synth-old-1", Day: "2026-12-05"}},
		First:    "2026-12-05", Last: "2026-12-05", Count: 1,
		Status: Stable, Origin: Behavior, Updated: "2026-12-05T00:00:00Z",
	}
	ob, err := json.Marshal(&old)
	if err != nil {
		t.Fatalf("marshal legacy-shaped entry: %v", err)
	}
	for _, banned := range []string{`"kind"`, `"vt"`, `"qual"`, `"ch"`, `"chg"`, `"unc"`} {
		if strings.Contains(string(ob), banned) {
			t.Errorf("legacy-shaped entry contains new key %s: %s", banned, string(ob))
		}
	}
}
