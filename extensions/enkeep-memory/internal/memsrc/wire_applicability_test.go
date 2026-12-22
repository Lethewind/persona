package memsrc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

func finalizeFoldedWire(id string, r settle.ClaimsReading, corrections []settle.ClaimsCorrection, w settle.WireApplicability, opts WireFoldOptions, audit *WireApplicabilityAudit) WireFoldResult {
	// Direct callers without raw corrections conservatively treat
	// FoldInexactExclusionDrop as user-grade.
	return finalizeFoldedWireWithContext(id, r, corrections, w, nil, true, opts, audit)
}

// ValidateWireTripleForHub validates all three wire applicability blocks in
// tests by delegating where checks to collectWireWhereBoundsIssues (plus the
// Hub <= 32 caps on excluded and reincluded enforced by resolveWireWhereIssue)
// and who/when checks to validateWireWhoWhenForHub, avoiding any second copy
// of production where validation rules.
func ValidateWireTripleForHub(where *settle.WireWhere, who *settle.WireWho, when *settle.WireWhen) (whereReasons, whoReasons, whenReasons []string) {
	appendUnique := func(dst []string, reason string) []string {
		if reason == "" || slices.Contains(dst, reason) {
			return dst
		}
		return append(dst, reason)
	}
	if where != nil {
		var issues wireWhereIssues
		collectWireWhereBoundsIssues(where, &issues)
		for _, r := range issues.wholeWhereReasons {
			whereReasons = appendUnique(whereReasons, r)
		}
		for _, f := range issues.badExcluded {
			whereReasons = appendUnique(whereReasons, f.reason)
		}
		for _, f := range issues.badReincluded {
			whereReasons = appendUnique(whereReasons, f.reason)
		}
		if len(where.Excluded) > wirePlacesMax {
			whereReasons = appendUnique(whereReasons, WireDegradeWhereOtherBounds)
		}
		if len(where.Reincluded) > wirePlacesMax {
			whereReasons = appendUnique(whereReasons, WireDegradeReincludedOver32)
		}
	}
	whoReasons, whenReasons = validateWireWhoWhenForHub(who, when)
	return whereReasons, whoReasons, whenReasons
}

func synthWireEntry(id, text, scopeKind, scopeName string, ev []entry.Evidence) *entry.Entry {
	e := &entry.Entry{
		ID:       id,
		Facet:    entry.Workflow,
		Text:     text,
		Status:   entry.Stable,
		Count:    max(1, len(ev)),
		First:    "2026-08-01",
		Last:     "2026-08-10",
		Evidence: ev,
	}
	if scopeKind != "" {
		e.Scopes = []entry.Scope{{Kind: scopeKind, Name: scopeName}}
	}
	return e
}

func testPerEntryWireReader(byID map[string][]settle.ClaimsCorrection) WireEntriesReader {
	return func(_ *exitline.ClaimsSource, id string, entries []*entry.Entry, base settle.ClaimsContext) exitline.ResolvedReading {
		cs := byID[id]
		ctx := base
		ctx.Corrections = cs
		return exitline.ResolvedReading{
			Reading:             exitline.ReadingFromEntries(id, entries, ctx),
			Corrections:         cs,
			PerEntryCorrections: true,
		}
	}
}

func testReadyWireReader() WireEntriesReader {
	return testPerEntryWireReader(nil)
}

func TestFoldEntriesForWireDelegatesToSettleFoldForWire(t *testing.T) {
	now := "2026-08-15"
	projEntry := synthWireEntry(
		"e-orchard-irrigate",
		"Irrigate orchard terrace plots before sunrise",
		entry.ScopeProject, "orchard-alpha",
		[]entry.Evidence{{
			Source:    entry.SrcAgent,
			Ref:       "agent/orchard-alpha-01",
			Day:       "2026-08-10",
			Workspace: "orchard-alpha",
			Space:     "botanical",
		}},
	)
	globalEntry := synthWireEntry(
		"e-greenhouse-log",
		"Label every glasshouse tray with cultivar and sowing day",
		entry.ScopeGlobal, "",
		[]entry.Evidence{{
			Source: entry.SrcAbout,
			Ref:    "about/profile-01",
			Day:    "2026-08-05",
		}},
	)
	globalEntry.Origin = entry.SelfReport

	unstatedEntry := synthWireEntry(
		"e-bakery-oven",
		"Preheat stone hearth deck for forty minutes before proofing",
		"", "",
		[]entry.Evidence{{
			Source:    entry.SrcAgent,
			Ref:       "agent/bakery-north-02",
			Day:       "2026-08-09",
			Workspace: "bakery-north",
			Space:     "kitchen",
		}},
	)

	opts := WireFoldOptions{Now: now, Reader: testReadyWireReader()}
	var audit WireApplicabilityAudit

	for _, tc := range []struct {
		name          string
		e             *entry.Entry
		wantWhereJSON string
		wantWhoJSON   string
		wantWhenJSON  string
	}{
		{
			name:          "project_limited",
			e:             projEntry,
			wantWhereJSON: `{"mode":"limited","places":[{"kind":"project","id":"orchard-alpha","name":"orchard-alpha"}]}`,
			wantWhoJSON:   `{"mode":"unstated"}`,
			wantWhenJSON:  `{"mode":"unstated"}`,
		},
		{
			name:          "self_report_global",
			e:             globalEntry,
			wantWhereJSON: `{"mode":"any"}`,
			wantWhoJSON:   `{"mode":"unstated"}`,
			wantWhenJSON:  `{"mode":"unstated"}`,
		},
		{
			name:          "unstated_with_origin",
			e:             unstatedEntry,
			wantWhereJSON: `{"mode":"unstated","places":[{"kind":"project","id":"bakery-north","name":"bakery-north"}]}`,
			wantWhoJSON:   `{"mode":"unstated"}`,
			wantWhenJSON:  `{"mode":"unstated"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := FoldEntriesForWire(tc.e.ID, []*entry.Entry{tc.e}, opts, &audit)
			if got.NoSend {
				t.Fatalf("unexpected NoSend for %s", tc.name)
			}
			if got.Where == nil || got.Who == nil || got.When == nil {
				t.Fatalf("expected non-nil where/who/when blocks, got %+v", got)
			}
			gotWhereJSON, _ := json.Marshal(got.Where)
			gotWhoJSON, _ := json.Marshal(got.Who)
			gotWhenJSON, _ := json.Marshal(got.When)
			// Hardcoded wire expectations (non-tautological).
			if string(gotWhereJSON) != tc.wantWhereJSON {
				t.Errorf("where JSON mismatch:\n got=%s\nwant=%s", string(gotWhereJSON), tc.wantWhereJSON)
			}
			if string(gotWhoJSON) != tc.wantWhoJSON {
				t.Errorf("who JSON mismatch:\n got=%s\nwant=%s", string(gotWhoJSON), tc.wantWhoJSON)
			}
			if string(gotWhenJSON) != tc.wantWhenJSON {
				t.Errorf("when JSON mismatch:\n got=%s\nwant=%s", string(gotWhenJSON), tc.wantWhenJSON)
			}
			// Must also match direct settle.FoldForWire output using the shared reader.
			directReading := exitline.ReadingFromEntries(tc.e.ID, []*entry.Entry{tc.e}, settle.ClaimsContext{ID: tc.e.ID})
			wantWire := settle.FoldForWire(directReading, nil, now, false)
			wantWhereDirect, _ := json.Marshal(wantWire.Where)
			if !bytes.Equal(gotWhereJSON, wantWhereDirect) {
				t.Errorf("where differs from settle.FoldForWire:\n got=%s\nwant=%s", string(gotWhereJSON), string(wantWhereDirect))
			}
			wErrs, whoErrs, whenErrs := ValidateWireTripleForHub(got.Where, got.Who, got.When)
			if len(wErrs) > 0 || len(whoErrs) > 0 || len(whenErrs) > 0 {
				t.Errorf("Hub validation errors: where=%v who=%v when=%v", wErrs, whoErrs, whenErrs)
			}
		})
	}

	if audit.Evaluated != 3 || audit.Attached != 3 || audit.NoSend != 0 || audit.DegradedEntries != 0 {
		t.Errorf("audit summary mismatch: %+v", audit)
	}
}

// TestWireEntryExactJSONLiteralAndTypes pins exact field names, omitempty rules,
// and JSON value types (object / array / string) against hardcoded JSON literals
// and a typed Hub wire mirror to prevent silent per-entry drops at decode time.
func TestWireEntryExactJSONLiteralAndTypes(t *testing.T) {
	// 1. Nil applicability blocks must serialize identically to the legacy literal.
	plain := Entry{ID: "e-plain-01", Text: "Dry lavender stems in shaded shed", Status: "active"}
	plainRaw, err := json.Marshal(plain)
	if err != nil {
		t.Fatalf("marshal plain entry: %v", err)
	}
	wantPlain := `{"id":"e-plain-01","text":"Dry lavender stems in shaded shed","status":"active"}`
	if string(plainRaw) != wantPlain {
		t.Fatalf("plain entry JSON mismatch:\n got=%s\nwant=%s", string(plainRaw), wantPlain)
	}

	// 2. Full populated triple must match the hardcoded JSON literal byte-for-byte.
	full := Entry{
		ID:       "e-full-01",
		Text:     "Inspect cellar barrels on Monday mornings",
		Status:   "active",
		Standing: true,
		Rank:     900,
		Where: &settle.WireWhere{
			Mode:       settle.WireModeLimited,
			Places:     []settle.WirePlace{{Kind: settle.WirePlaceProject, ID: "orchard-alpha", Name: "Orchard Alpha"}},
			Excluded:   []settle.WirePlace{{Kind: settle.WirePlaceSpace, ID: "botanical"}},
			Reincluded: []settle.WirePlace{{Kind: settle.WirePlaceProject, ID: "orchard-alpha"}},
		},
		Who: &settle.WireWho{
			Mode:      settle.WireModeLimited,
			Executors: []string{"main", "worker"},
		},
		When: &settle.WireWhen{
			Mode:  settle.WireModeLimited,
			Start: "2026-08-01",
			End: &settle.WireWhenEnd{
				Date:  "2026-12-31",
				Event: "todo_closed",
				Ref:   "todo-harvest-7",
				Label: "Close autumn harvest",
			},
		},
	}
	fullRaw, err := json.Marshal(full)
	if err != nil {
		t.Fatalf("marshal full entry: %v", err)
	}
	wantFull := `{"id":"e-full-01","text":"Inspect cellar barrels on Monday mornings","status":"active","standing":true,"rank":900,"where":{"mode":"limited","places":[{"kind":"project","id":"orchard-alpha","name":"Orchard Alpha"}],"excluded":[{"kind":"space","id":"botanical"}],"reincluded":[{"kind":"project","id":"orchard-alpha"}]},"who":{"mode":"limited","executors":["main","worker"]},"when":{"mode":"limited","start":"2026-08-01","end":{"date":"2026-12-31","event":"todo_closed","ref":"todo-harvest-7","label":"Close autumn harvest"}}}`
	if string(fullRaw) != wantFull {
		t.Fatalf("full entry JSON mismatch:\n got=%s\nwant=%s", string(fullRaw), wantFull)
	}

	// 3. Degraded where emits explicit bare {"mode":"unstated"} (omitting places/excluded/reincluded)
	// while valid sibling who/when keep their exact objects.
	degraded := Entry{
		ID:     "e-degraded-01",
		Text:   "Check skylight latch in upper conservatory",
		Status: "active",
		Where:  &settle.WireWhere{Mode: settle.WireModeUnstated},
		Who:    &settle.WireWho{Mode: settle.WireModeAny},
		When:   &settle.WireWhen{Mode: settle.WireModeLimited, Start: "2026-08-01", End: &settle.WireWhenEnd{Date: "2026-09-30"}},
	}
	degradedRaw, err := json.Marshal(degraded)
	if err != nil {
		t.Fatalf("marshal degraded entry: %v", err)
	}
	wantDegraded := `{"id":"e-degraded-01","text":"Check skylight latch in upper conservatory","status":"active","where":{"mode":"unstated"},"who":{"mode":"any"},"when":{"mode":"limited","start":"2026-08-01","end":{"date":"2026-09-30"}}}`
	if string(degradedRaw) != wantDegraded {
		t.Fatalf("degraded entry JSON mismatch:\n got=%s\nwant=%s", string(degradedRaw), wantDegraded)
	}

	// 4. Pin every JSON value type (object vs array vs string) and verify typed decode
	// against a strict local mirror of the Hub's MemoryEntry wire types.
	var rawMap map[string]any
	if err := json.Unmarshal(fullRaw, &rawMap); err != nil {
		t.Fatalf("unmarshal fullRaw into map: %v", err)
	}
	whereObj, ok := rawMap["where"].(map[string]any)
	if !ok {
		t.Fatalf("where must be JSON object, got %T", rawMap["where"])
	}
	if _, ok := whereObj["mode"].(string); !ok {
		t.Fatalf("where.mode must be JSON string, got %T", whereObj["mode"])
	}
	for _, listKey := range []string{"places", "excluded", "reincluded"} {
		arr, ok := whereObj[listKey].([]any)
		if !ok || len(arr) != 1 {
			t.Fatalf("where.%s must be 1-element JSON array, got %T %v", listKey, whereObj[listKey], whereObj[listKey])
		}
		itemObj, ok := arr[0].(map[string]any)
		if !ok {
			t.Fatalf("where.%s[0] must be JSON object, got %T", listKey, arr[0])
		}
		if _, ok := itemObj["kind"].(string); !ok {
			t.Fatalf("where.%s[0].kind must be JSON string, got %T", listKey, itemObj["kind"])
		}
		if _, ok := itemObj["id"].(string); !ok {
			t.Fatalf("where.%s[0].id must be JSON string, got %T", listKey, itemObj["id"])
		}
	}
	whoObj, ok := rawMap["who"].(map[string]any)
	if !ok {
		t.Fatalf("who must be JSON object, got %T", rawMap["who"])
	}
	if _, ok := whoObj["mode"].(string); !ok {
		t.Fatalf("who.mode must be JSON string, got %T", whoObj["mode"])
	}
	execArr, ok := whoObj["executors"].([]any)
	if !ok || len(execArr) != 2 {
		t.Fatalf("who.executors must be 2-element JSON array, got %T", whoObj["executors"])
	}
	for i, v := range execArr {
		if _, ok := v.(string); !ok {
			t.Fatalf("who.executors[%d] must be JSON string, got %T", i, v)
		}
	}
	whenObj, ok := rawMap["when"].(map[string]any)
	if !ok {
		t.Fatalf("when must be JSON object, got %T", rawMap["when"])
	}
	if _, ok := whenObj["mode"].(string); !ok {
		t.Fatalf("when.mode must be JSON string, got %T", whenObj["mode"])
	}
	if _, ok := whenObj["start"].(string); !ok {
		t.Fatalf("when.start must be JSON string, got %T", whenObj["start"])
	}
	endObj, ok := whenObj["end"].(map[string]any)
	if !ok {
		t.Fatalf("when.end must be JSON object, got %T", whenObj["end"])
	}
	for _, k := range []string{"date", "event", "ref", "label"} {
		if _, ok := endObj[k].(string); !ok {
			t.Fatalf("when.end.%s must be JSON string, got %T", k, endObj[k])
		}
	}

	// Mirror of Hub wire.MemoryEntry with DisallowUnknownFields to catch any field drift.
	type hubPlaceRef struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
		Name string `json:"name,omitempty"`
	}
	type hubWhere struct {
		Mode       string        `json:"mode"`
		Places     []hubPlaceRef `json:"places,omitempty"`
		Excluded   []hubPlaceRef `json:"excluded,omitempty"`
		Reincluded []hubPlaceRef `json:"reincluded,omitempty"`
	}
	type hubWho struct {
		Mode      string   `json:"mode"`
		Executors []string `json:"executors,omitempty"`
	}
	type hubWhenEnd struct {
		Date  string `json:"date,omitempty"`
		Event string `json:"event,omitempty"`
		Ref   string `json:"ref,omitempty"`
		Label string `json:"label,omitempty"`
	}
	type hubWhen struct {
		Mode  string      `json:"mode"`
		Start string      `json:"start,omitempty"`
		End   *hubWhenEnd `json:"end,omitempty"`
	}
	type hubMemoryEntry struct {
		ID          string    `json:"id"`
		Text        string    `json:"text"`
		Facet       string    `json:"facet,omitempty"`
		Status      string    `json:"status"`
		OriginSpace string    `json:"origin_space,omitempty"`
		Categories  []string  `json:"categories,omitempty"`
		Standing    bool      `json:"standing,omitempty"`
		Rank        int       `json:"rank,omitempty"`
		Subjects    []string  `json:"subjects,omitempty"`
		Where       *hubWhere `json:"where,omitempty"`
		Who         *hubWho   `json:"who,omitempty"`
		When        *hubWhen  `json:"when,omitempty"`
	}
	dec := json.NewDecoder(bytes.NewReader(fullRaw))
	dec.DisallowUnknownFields()
	var decoded hubMemoryEntry
	if err := dec.Decode(&decoded); err != nil {
		t.Fatalf("strict Hub wire mirror rejected fullRaw: %v", err)
	}
	if decoded.Where == nil || decoded.Who == nil || decoded.When == nil || decoded.When.End == nil {
		t.Fatalf("strict Hub wire mirror decoded nil block: %+v", decoded)
	}
}

// TestValidateAndDegradeEveryHubRuleBound constructs out-of-bounds inputs for
// every rule in the Hub Decode/Validate contract (and positive boundary controls)
// and asserts hardcoded expected JSON outputs and distinct degradation reason codes.
func TestValidateAndDegradeEveryHubRuleBound(t *testing.T) {
	validWhere := func() *settle.WireWhere {
		return &settle.WireWhere{
			Mode:   settle.WireModeLimited,
			Places: []settle.WirePlace{{Kind: settle.WirePlaceProject, ID: "orchard-alpha", Name: "Orchard Alpha"}},
		}
	}
	validWho := func() *settle.WireWho {
		return &settle.WireWho{Mode: settle.WireModeLimited, Executors: []string{"main", "worker"}}
	}
	validWhen := func() *settle.WireWhen {
		return &settle.WireWhen{
			Mode:  settle.WireModeLimited,
			Start: "2026-08-01",
			End:   &settle.WireWhenEnd{Date: "2026-12-31"},
		}
	}
	makeValidPlaces := func(n int) []settle.WirePlace {
		ps := make([]settle.WirePlace, n)
		for i := range ps {
			ps[i] = settle.WirePlace{Kind: settle.WirePlaceProject, ID: fmt.Sprintf("plot-%02d", i)}
		}
		return ps
	}

	const (
		validWhereJSON   = `{"mode":"limited","places":[{"kind":"project","id":"orchard-alpha","name":"Orchard Alpha"}]}`
		validWhoJSON     = `{"mode":"limited","executors":["main","worker"]}`
		validWhenJSON    = `{"mode":"limited","start":"2026-08-01","end":{"date":"2026-12-31"}}`
		unstatedBareJSON = `{"mode":"unstated"}`
	)

	rune128 := strings.Repeat("梨", 128) // 128 multibyte runes (>128 bytes): valid by rune count
	rune129 := strings.Repeat("梨", 129) // 129 multibyte runes: over 128-rune limit

	cases := []struct {
		name          string
		where         *settle.WireWhere
		who           *settle.WireWho
		when          *settle.WireWhen
		wantDegraded  bool
		wantReasons   map[string]int
		wantWhereJSON string
		wantWhoJSON   string
		wantWhenJSON  string
	}{
		// --- Positive boundary controls (opaque place IDs + max bounds) ---
		{
			name: "positive_exact_max_bounds_opaque_ids_rune128_year_month_day",
			where: &settle.WireWhere{
				Mode: settle.WireModeLimited,
				Places: []settle.WirePlace{
					{Kind: settle.WirePlaceProject, ID: rune128, Name: rune128},
					{Kind: settle.WirePlaceProject, ID: "demo app", Name: "Demo App"},
					{Kind: settle.WirePlaceProject, ID: "示例项目", Name: "示例项目"},
					{Kind: settle.WirePlaceProject, ID: ".dotfiles-demo"},
					{Kind: settle.WirePlaceProject, ID: "_draft-plot"},
					{Kind: settle.WirePlaceProject, ID: "client@v2"},
					{Kind: settle.WirePlaceProject, ID: "a+b#sandbox"},
					{Kind: settle.WirePlaceTask, ID: "chats/c0ffee-0001"},
					{Kind: settle.WirePlaceSystem, ID: "chat export"},
				},
				Excluded:   makeValidPlaces(32),
				Reincluded: makeValidPlaces(32),
			},
			who: &settle.WireWho{Mode: settle.WireModeLimited, Executors: []string{"main", "leader", "worker", "background"}},
			when: &settle.WireWhen{
				Mode:  settle.WireModeLimited,
				Start: "2026",
				End:   &settle.WireWhenEnd{Date: "2026-12", Event: "todo_closed", Ref: rune128, Label: rune128},
			},
			wantDegraded: false,
		},
		// --- where.mode ---
		{
			name:          "where_invalid_mode",
			where:         &settle.WireWhere{Mode: "everywhere"},
			who:           validWho(),
			when:          validWhen(),
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeWhereOtherBounds: 1},
			wantWhereJSON: unstatedBareJSON,
			wantWhoJSON:   validWhoJSON,
			wantWhenJSON:  validWhenJSON,
		},
		// --- where collection limits (32 each) ---
		{
			name:          "where_places_over_32",
			where:         &settle.WireWhere{Mode: settle.WireModeLimited, Places: makeValidPlaces(33)},
			who:           validWho(),
			when:          validWhen(),
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradePlacesOver32: 1},
			wantWhereJSON: unstatedBareJSON,
			wantWhoJSON:   validWhoJSON,
			wantWhenJSON:  validWhenJSON,
		},
		{
			name:          "where_reincluded_over_32",
			where:         &settle.WireWhere{Mode: settle.WireModeAny, Reincluded: makeValidPlaces(33)},
			who:           validWho(),
			when:          validWhen(),
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeReincludedOver32: 1},
			wantWhereJSON: unstatedBareJSON,
			wantWhoJSON:   validWhoJSON,
			wantWhenJSON:  validWhenJSON,
		},
		// --- place.kind ---
		{
			name:          "where_invalid_place_kind",
			where:         &settle.WireWhere{Mode: settle.WireModeLimited, Places: []settle.WirePlace{{Kind: "folder", ID: "orchard-alpha"}}},
			who:           validWho(),
			when:          validWhen(),
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeWhereOtherBounds: 1},
			wantWhereJSON: unstatedBareJSON,
			wantWhoJSON:   validWhoJSON,
			wantWhenJSON:  validWhenJSON,
		},
		// --- place.id opaque string rejections (control chars, blank, >128 runes, invalid UTF-8) ---
		{
			name:          "where_invalid_task_id_control_char_unstated_drops_all_nodes",
			where:         &settle.WireWhere{Mode: settle.WireModeUnstated, Places: []settle.WirePlace{{Kind: settle.WirePlaceProject, ID: "orchard-alpha"}, {Kind: settle.WirePlaceTask, ID: "chats/line1\nline2"}}},
			who:           validWho(),
			when:          validWhen(),
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeInvalidTaskPlaceID: 1},
			wantWhereJSON: unstatedBareJSON,
			wantWhoJSON:   validWhoJSON,
			wantWhenJSON:  validWhenJSON,
		},
		{
			name:          "where_invalid_project_id_empty",
			where:         &settle.WireWhere{Mode: settle.WireModeLimited, Places: []settle.WirePlace{{Kind: settle.WirePlaceProject, ID: ""}}},
			who:           validWho(),
			when:          validWhen(),
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeInvalidProjectPlaceID: 1},
			wantWhereJSON: unstatedBareJSON,
			wantWhoJSON:   validWhoJSON,
			wantWhenJSON:  validWhenJSON,
		},
		{
			name:          "where_invalid_project_id_whitespace_only",
			where:         &settle.WireWhere{Mode: settle.WireModeLimited, Places: []settle.WirePlace{{Kind: settle.WirePlaceProject, ID: "   \u00a0  "}}},
			who:           validWho(),
			when:          validWhen(),
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeInvalidProjectPlaceID: 1},
			wantWhereJSON: unstatedBareJSON,
			wantWhoJSON:   validWhoJSON,
			wantWhenJSON:  validWhenJSON,
		},
		{
			name:          "where_invalid_project_id_tab_control",
			where:         &settle.WireWhere{Mode: settle.WireModeLimited, Places: []settle.WirePlace{{Kind: settle.WirePlaceProject, ID: "orchard\talpha"}}},
			who:           validWho(),
			when:          validWhen(),
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeInvalidProjectPlaceID: 1},
			wantWhereJSON: unstatedBareJSON,
			wantWhoJSON:   validWhoJSON,
			wantWhenJSON:  validWhenJSON,
		},
		{
			name:          "where_invalid_project_id_nul_control",
			where:         &settle.WireWhere{Mode: settle.WireModeLimited, Places: []settle.WirePlace{{Kind: settle.WirePlaceProject, ID: "orchard\x00alpha"}}},
			who:           validWho(),
			when:          validWhen(),
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeInvalidProjectPlaceID: 1},
			wantWhereJSON: unstatedBareJSON,
			wantWhoJSON:   validWhoJSON,
			wantWhenJSON:  validWhenJSON,
		},
		{
			name:          "where_invalid_project_id_del_control",
			where:         &settle.WireWhere{Mode: settle.WireModeLimited, Places: []settle.WirePlace{{Kind: settle.WirePlaceProject, ID: "orchard\x7falpha"}}},
			who:           validWho(),
			when:          validWhen(),
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeInvalidProjectPlaceID: 1},
			wantWhereJSON: unstatedBareJSON,
			wantWhoJSON:   validWhoJSON,
			wantWhenJSON:  validWhenJSON,
		},
		{
			name:          "where_invalid_project_id_over_128_runes",
			where:         &settle.WireWhere{Mode: settle.WireModeLimited, Places: []settle.WirePlace{{Kind: settle.WirePlaceProject, ID: rune129}}},
			who:           validWho(),
			when:          validWhen(),
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeInvalidProjectPlaceID: 1},
			wantWhereJSON: unstatedBareJSON,
			wantWhoJSON:   validWhoJSON,
			wantWhenJSON:  validWhenJSON,
		},
		{
			name:          "where_invalid_project_id_bad_utf8",
			where:         &settle.WireWhere{Mode: settle.WireModeLimited, Places: []settle.WirePlace{{Kind: settle.WirePlaceProject, ID: string([]byte{0xff, 0xfe})}}},
			who:           validWho(),
			when:          validWhen(),
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeInvalidProjectPlaceID: 1},
			wantWhereJSON: unstatedBareJSON,
			wantWhoJSON:   validWhoJSON,
			wantWhenJSON:  validWhenJSON,
		},
		// --- place.id: other (system/space) ---
		{
			name:          "where_invalid_system_id_control_char",
			where:         &settle.WireWhere{Mode: settle.WireModeLimited, Places: []settle.WirePlace{{Kind: settle.WirePlaceSystem, ID: "chat\rexport"}}},
			who:           validWho(),
			when:          validWhen(),
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeInvalidOtherPlaceID: 1},
			wantWhereJSON: unstatedBareJSON,
			wantWhoJSON:   validWhoJSON,
			wantWhenJSON:  validWhenJSON,
		},
		// --- place.name > 128 runes ---
		{
			name:          "where_place_name_over_128_runes",
			where:         &settle.WireWhere{Mode: settle.WireModeLimited, Places: []settle.WirePlace{{Kind: settle.WirePlaceProject, ID: "orchard-alpha", Name: rune129}}},
			who:           validWho(),
			when:          validWhen(),
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeWhereOtherBounds: 1},
			wantWhereJSON: unstatedBareJSON,
			wantWhoJSON:   validWhoJSON,
			wantWhenJSON:  validWhenJSON,
		},
		// --- who rules ---
		{
			name:          "who_invalid_mode",
			where:         validWhere(),
			who:           &settle.WireWho{Mode: "all"},
			when:          validWhen(),
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeWhoBounds: 1},
			wantWhereJSON: validWhereJSON,
			wantWhoJSON:   unstatedBareJSON,
			wantWhenJSON:  validWhenJSON,
		},
		{
			name:          "who_executors_over_4",
			where:         validWhere(),
			who:           &settle.WireWho{Mode: settle.WireModeLimited, Executors: []string{"main", "leader", "worker", "background", "main"}},
			when:          validWhen(),
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeWhoBounds: 1},
			wantWhereJSON: validWhereJSON,
			wantWhoJSON:   unstatedBareJSON,
			wantWhenJSON:  validWhenJSON,
		},
		{
			name:          "who_unknown_executor",
			where:         validWhere(),
			who:           &settle.WireWho{Mode: settle.WireModeLimited, Executors: []string{"reviewer"}},
			when:          validWhen(),
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeWhoBounds: 1},
			wantWhereJSON: validWhereJSON,
			wantWhoJSON:   unstatedBareJSON,
			wantWhenJSON:  validWhenJSON,
		},
		// --- when rules ---
		{
			name:          "when_invalid_mode",
			where:         validWhere(),
			who:           validWho(),
			when:          &settle.WireWhen{Mode: "forever"},
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeWhenBounds: 1},
			wantWhereJSON: validWhereJSON,
			wantWhoJSON:   validWhoJSON,
			wantWhenJSON:  unstatedBareJSON,
		},
		{
			name:          "when_start_invalid_month",
			where:         validWhere(),
			who:           validWho(),
			when:          &settle.WireWhen{Mode: settle.WireModeLimited, Start: "2026-13"},
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeWhenBounds: 1},
			wantWhereJSON: validWhereJSON,
			wantWhoJSON:   validWhoJSON,
			wantWhenJSON:  unstatedBareJSON,
		},
		{
			name:          "when_start_invalid_calendar_day",
			where:         validWhere(),
			who:           validWho(),
			when:          &settle.WireWhen{Mode: settle.WireModeLimited, Start: "2026-02-30"},
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeWhenBounds: 1},
			wantWhereJSON: validWhereJSON,
			wantWhoJSON:   validWhoJSON,
			wantWhenJSON:  unstatedBareJSON,
		},
		{
			name:          "when_start_timestamp_rejected",
			where:         validWhere(),
			who:           validWho(),
			when:          &settle.WireWhen{Mode: settle.WireModeLimited, Start: "2026-08-01T00:00:00Z"},
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeWhenBounds: 1},
			wantWhereJSON: validWhereJSON,
			wantWhoJSON:   validWhoJSON,
			wantWhenJSON:  unstatedBareJSON,
		},
		{
			name:          "when_end_empty",
			where:         validWhere(),
			who:           validWho(),
			when:          &settle.WireWhen{Mode: settle.WireModeLimited, End: &settle.WireWhenEnd{}},
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeWhenBounds: 1},
			wantWhereJSON: validWhereJSON,
			wantWhoJSON:   validWhoJSON,
			wantWhenJSON:  unstatedBareJSON,
		},
		{
			name:          "when_end_invalid_non_leap_day",
			where:         validWhere(),
			who:           validWho(),
			when:          &settle.WireWhen{Mode: settle.WireModeLimited, End: &settle.WireWhenEnd{Date: "2026-02-29"}},
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeWhenBounds: 1},
			wantWhereJSON: validWhereJSON,
			wantWhoJSON:   validWhoJSON,
			wantWhenJSON:  unstatedBareJSON,
		},
		{
			name:          "when_end_unknown_event",
			where:         validWhere(),
			who:           validWho(),
			when:          &settle.WireWhen{Mode: settle.WireModeLimited, End: &settle.WireWhenEnd{Event: "project_closed"}},
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeWhenBounds: 1},
			wantWhereJSON: validWhereJSON,
			wantWhoJSON:   validWhoJSON,
			wantWhenJSON:  unstatedBareJSON,
		},
		{
			name:          "when_end_ref_over_128_runes",
			where:         validWhere(),
			who:           validWho(),
			when:          &settle.WireWhen{Mode: settle.WireModeLimited, End: &settle.WireWhenEnd{Event: "todo_closed", Ref: rune129}},
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeWhenBounds: 1},
			wantWhereJSON: validWhereJSON,
			wantWhoJSON:   validWhoJSON,
			wantWhenJSON:  unstatedBareJSON,
		},
		{
			name:          "when_end_label_over_128_runes",
			where:         validWhere(),
			who:           validWho(),
			when:          &settle.WireWhen{Mode: settle.WireModeLimited, End: &settle.WireWhenEnd{Event: "todo_closed", Label: rune129}},
			wantDegraded:  true,
			wantReasons:   map[string]int{WireDegradeWhenBounds: 1},
			wantWhereJSON: validWhereJSON,
			wantWhoJSON:   validWhoJSON,
			wantWhenJSON:  unstatedBareJSON,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var audit WireApplicabilityAudit
			gotWhere, gotWho, gotWhen, noSend, degraded, _, _ := applyWireBoundaryGuardWithMeta("e-bound-"+tc.name, tc.where, tc.who, tc.when, wireWhereGradeMeta{}, wireWhereIssues{}, &audit)
			if noSend {
				t.Fatalf("unexpected noSend=true for %s (audit=%+v)", tc.name, audit)
			}
			if degraded != tc.wantDegraded {
				t.Fatalf("degraded = %v, want %v (audit=%+v)", degraded, tc.wantDegraded, audit)
			}
			// Every emitted output MUST satisfy all mirrored Hub validation rules with zero errors.
			wErrs, whoErrs, whenErrs := ValidateWireTripleForHub(gotWhere, gotWho, gotWhen)
			if len(wErrs) > 0 || len(whoErrs) > 0 || len(whenErrs) > 0 {
				t.Fatalf("guarded output still fails Hub validation: where=%v who=%v when=%v", wErrs, whoErrs, whenErrs)
			}
			if tc.wantReasons != nil && !reflect.DeepEqual(audit.DegradedReasons, tc.wantReasons) {
				t.Errorf("DegradedReasons = %+v, want %+v", audit.DegradedReasons, tc.wantReasons)
			}
			if tc.wantWhereJSON != "" {
				b, _ := json.Marshal(gotWhere)
				if string(b) != tc.wantWhereJSON {
					t.Errorf("where JSON = %s, want %s", string(b), tc.wantWhereJSON)
				}
			}
			if tc.wantWhoJSON != "" {
				b, _ := json.Marshal(gotWho)
				if string(b) != tc.wantWhoJSON {
					t.Errorf("who JSON = %s, want %s", string(b), tc.wantWhoJSON)
				}
			}
			if tc.wantWhenJSON != "" {
				b, _ := json.Marshal(gotWhen)
				if string(b) != tc.wantWhenJSON {
					t.Errorf("when JSON = %s, want %s", string(b), tc.wantWhenJSON)
				}
			}
		})
	}
}

func TestFoldReadingForWireNoSend(t *testing.T) {
	now := "2026-08-15"
	var audit WireApplicabilityAudit

	// 1. Empty reading produces NoSend.
	resEmpty := FoldResolvedReadingForWire("synth-empty", exitline.ResolvedReading{Reading: settle.ClaimsReading{ID: "synth-empty"}, PerEntryCorrections: true}, WireFoldOptions{Now: now}, &audit)
	if !resEmpty.NoSend {
		t.Fatalf("expected NoSend for empty reading, got %+v", resEmpty)
	}
	if resEmpty.Where != nil || resEmpty.Who != nil || resEmpty.When != nil {
		t.Errorf("NoSend result must leave wire blocks nil: %+v", resEmpty)
	}

	// 2. Live entry with all places excluded by user correction produces NoSend.
	e := synthWireEntry(
		"e-orchard-excluded-all",
		"Prune winter dormant pear branches in late January",
		entry.ScopeProject, "orchard-alpha",
		[]entry.Evidence{{
			Source:    entry.SrcAgent,
			Ref:       "agent/orchard-alpha-02",
			Day:       "2026-08-10",
			Workspace: "orchard-alpha",
			Space:     "botanical",
		}},
	)
	excludeAll := []settle.ClaimsCorrection{{
		Event: settle.ApplicabilityCorrection{
			ID:         "corr-exclude-all",
			At:         "2026-08-12",
			Type:       settle.ApplicabilityNotHere,
			Dimension:  settle.CorrectionDimensionPlace,
			All:        true,
			DirectUser: true,
		},
	}}
	resExcl := FoldEntriesForWire(e.ID, []*entry.Entry{e}, WireFoldOptions{
		Now:    now,
		Reader: testPerEntryWireReader(map[string][]settle.ClaimsCorrection{e.ID: excludeAll}),
	}, &audit)
	if !resExcl.NoSend {
		t.Fatalf("expected NoSend when every group is excluded everywhere, got %+v", resExcl)
	}
	if resExcl.Where != nil || resExcl.Who != nil || resExcl.When != nil {
		t.Errorf("NoSend result must leave wire blocks nil: %+v", resExcl)
	}

	if audit.Evaluated != 2 || audit.NoSend != 2 || audit.Attached != 0 ||
		audit.NoSendReasons[settle.FoldNoSendNoGroups] != 1 ||
		audit.NoSendReasons[settle.FoldNoSendExcludedEverywhere] != 1 {
		t.Errorf("audit counts = %+v, want Evaluated=2 NoSend=2 Attached=0 no_groups=1 excluded_everywhere=1", audit)
	}
	wantIDs := []string{"e-orchard-excluded-all", "synth-empty"}
	if !reflect.DeepEqual(audit.NoSendIDs, wantIDs) {
		t.Errorf("audit.NoSendIDs = %v, want %v", audit.NoSendIDs, wantIDs)
	}
	// Audit JSON must carry omitted entry IDs and never entry text.
	auditRaw, err := json.Marshal(audit)
	if err != nil {
		t.Fatalf("marshal audit: %v", err)
	}
	if strings.Contains(string(auditRaw), "Prune winter dormant") {
		t.Fatalf("audit JSON must never carry entry text: %s", string(auditRaw))
	}
}

func TestFoldReadingForWireReincludedFlag(t *testing.T) {
	now := "2026-08-15"
	e := synthWireEntry(
		"e-botanical-reinclude",
		"Measure potting soil moisture before misting seedlings",
		entry.ScopeGlobal, "",
		[]entry.Evidence{{
			Source: entry.SrcAbout,
			Ref:    "about/botanical-01",
			Day:    "2026-08-01",
		}},
	)
	e.Origin = entry.SelfReport

	cs := []settle.ClaimsCorrection{
		{
			Event: settle.ApplicabilityCorrection{
				ID:         "corr-excl-space",
				At:         "2026-08-05",
				Type:       settle.ApplicabilityNotHere,
				Dimension:  settle.CorrectionDimensionPlace,
				Place:      &settle.Place{System: settle.SystemPersona, Space: "botanical"},
				DirectUser: true,
			},
		},
		{
			Event: settle.ApplicabilityCorrection{
				ID:         "corr-reinc-proj",
				At:         "2026-08-08",
				Type:       settle.ApplicabilityHereToo,
				Dimension:  settle.CorrectionDimensionPlace,
				Place:      &settle.Place{System: settle.SystemPersona, Space: "botanical", Project: "orchard-alpha"},
				DirectUser: true,
			},
		},
	}

	var auditOff, auditOn WireApplicabilityAudit
	reader := testPerEntryWireReader(map[string][]settle.ClaimsCorrection{e.ID: cs})
	// When the Hub lacks memory_applicability_reincluded, settle drops the
	// exclusion (exclusion_not_expressible), so the wire boundary omits the
	// whole entry rather than delivering it without its exclusion.
	resOff := FoldEntriesForWire(e.ID, []*entry.Entry{e}, WireFoldOptions{
		Now:           now,
		HubReincluded: false,
		Reader:        reader,
	}, &auditOff)
	if !resOff.NoSend || resOff.Where != nil || resOff.Who != nil || resOff.When != nil {
		t.Fatalf("HubReincluded=false with dropped exclusion must omit whole entry, got %+v", resOff)
	}
	if auditOff.NoSend != 1 || auditOff.Attached != 0 || !reflect.DeepEqual(auditOff.NoSendIDs, []string{e.ID}) {
		t.Errorf("auditOff omission mismatch: %+v", auditOff)
	}
	if auditOff.NoSendReasons[WireNoSendExclusionNotExpressible] != 1 {
		t.Errorf("auditOff NoSendReasons = %+v, want %s=1", auditOff.NoSendReasons, WireNoSendExclusionNotExpressible)
	}
	if auditOff.Inexact[settle.FoldInexactExclusionDrop] != 1 {
		t.Errorf("HubReincluded=false must count %s, got %+v", settle.FoldInexactExclusionDrop, auditOff.Inexact)
	}

	resOn := FoldEntriesForWire(e.ID, []*entry.Entry{e}, WireFoldOptions{
		Now:           now,
		HubReincluded: true,
		Reader:        reader,
	}, &auditOn)
	if resOn.NoSend || resOn.Where == nil {
		t.Fatalf("expected attached wire block with HubReincluded=true, got %+v", resOn)
	}
	if len(resOn.Where.Excluded) != 1 || resOn.Where.Excluded[0].ID != "botanical" {
		t.Errorf("HubReincluded=true excluded = %+v, want [space:botanical]", resOn.Where.Excluded)
	}
	if len(resOn.Where.Reincluded) != 1 || resOn.Where.Reincluded[0].ID != "orchard-alpha" {
		t.Errorf("HubReincluded=true reincluded = %+v, want [project:orchard-alpha]", resOn.Where.Reincluded)
	}
	if wErrs, whoErrs, whenErrs := ValidateWireTripleForHub(resOn.Where, resOn.Who, resOn.When); len(wErrs) > 0 || len(whoErrs) > 0 || len(whenErrs) > 0 {
		t.Errorf("Hub validation errors: where=%v who=%v when=%v", wErrs, whoErrs, whenErrs)
	}
}

func TestWireBoundaryPerDimensionDegradation(t *testing.T) {
	now := "2026-08-15"

	t.Run("user_exclusions_over_32_omits_whole_entry_and_records_id_only", func(t *testing.T) {
		e := synthWireEntry(
			"e-orchard-many-excl",
			"Check irrigation valves before dawn during harvest window",
			entry.ScopeGlobal, "",
			[]entry.Evidence{{
				Source: entry.SrcAbout,
				Ref:    "about/orchard-01",
				Day:    "2026-08-01",
			}},
		)
		e.Origin = entry.SelfReport
		e.Vt = &entry.ValidTime{F: "2026-08-01", T: "2026-10-01"}

		// Build 33 user-grade place exclusions: must omit the whole entry rather
		// than degrading where to unstated (which would violate direct user exclusions).
		cs := make([]settle.ClaimsCorrection, 0, 33)
		for i := 0; i < 33; i++ {
			cs = append(cs, settle.ClaimsCorrection{
				Event: settle.ApplicabilityCorrection{
					ID:         fmt.Sprintf("corr-excl-%02d", i),
					At:         "2026-08-05",
					Type:       settle.ApplicabilityNotHere,
					Dimension:  settle.CorrectionDimensionPlace,
					Place:      &settle.Place{System: settle.SystemPersona, Project: fmt.Sprintf("plot-%02d", i)},
					DirectUser: true,
				},
			})
		}

		// Positive control: exactly 32 user-grade place exclusions attaches cleanly.
		var audit32 WireApplicabilityAudit
		res32 := FoldEntriesForWire(e.ID, []*entry.Entry{e}, WireFoldOptions{
			Now:    now,
			Reader: testPerEntryWireReader(map[string][]settle.ClaimsCorrection{e.ID: cs[:32]}),
		}, &audit32)
		if res32.NoSend || res32.Degraded || res32.Where == nil || len(res32.Where.Excluded) != 32 {
			t.Fatalf("32 user exclusions must attach cleanly, got %+v (audit=%+v)", res32, audit32)
		}

		// 33 user-grade place exclusions omits the whole entry.
		var audit WireApplicabilityAudit
		res := FoldEntriesForWire(e.ID, []*entry.Entry{e}, WireFoldOptions{
			Now:    now,
			Reader: testPerEntryWireReader(map[string][]settle.ClaimsCorrection{e.ID: cs}),
		}, &audit)
		if !res.NoSend || res.Degraded {
			t.Fatalf("expected whole-entry NoSend (not degraded), got %+v", res)
		}
		if res.Where != nil || res.Who != nil || res.When != nil {
			t.Errorf("NoSend result must leave wire blocks nil, got %+v", res)
		}
		if audit.NoSend != 1 || audit.Attached != 0 || audit.DegradedEntries != 0 {
			t.Errorf("audit counts = %+v, want NoSend=1 Attached=0 DegradedEntries=0", audit)
		}
		if audit.UserExclusionsOver32 != 1 {
			t.Errorf("audit.UserExclusionsOver32 = %d, want 1", audit.UserExclusionsOver32)
		}
		if !reflect.DeepEqual(audit.NoSendIDs, []string{e.ID}) {
			t.Errorf("audit.NoSendIDs = %v, want [%s]", audit.NoSendIDs, e.ID)
		}
		if !reflect.DeepEqual(audit.UserExclusionsOver32IDs, []string{e.ID}) {
			t.Errorf("audit.UserExclusionsOver32IDs = %v, want [%s]", audit.UserExclusionsOver32IDs, e.ID)
		}
		if audit.TotalViolations() != 0 || audit.NoSendReasons[settle.FoldNoSendUserExclusionsOver32] != 1 {
			t.Errorf("expected TotalViolations=0 and NoSendReasons[%s]=1, got %+v", settle.FoldNoSendUserExclusionsOver32, audit)
		}
		// Verify HubPageWith with per-entry reader omits ONLY e while keeping valid sibling eKeep.
		eKeep := synthWireEntry(
			"e-orchard-keep",
			"Rinse grafting shears between rows",
			entry.ScopeProject, "orchard-alpha",
			[]entry.Evidence{{
				Source:    entry.SrcAgent,
				Ref:       "agent/orchard-alpha-keep",
				Day:       "2026-08-10",
				Workspace: "orchard-alpha",
				Space:     "botanical",
			}},
		)
		st := &store.State{
			Entries: map[string]*entry.Entry{e.ID: e, eKeep.ID: eKeep},
			Exits:   &entry.Exits{Projects: []entry.KBProject{{ID: "orchard-alpha", Name: "Orchard Alpha"}}},
		}
		var pageAudit WireApplicabilityAudit
		resPage, _, err := HubPageWith(st, nil, nil, Params{
			Contribution:      "memory",
			Limit:             50,
			AsOfDay:           now,
			WireApplicability: true,
			WireReader:        testPerEntryWireReader(map[string][]settle.ClaimsCorrection{e.ID: cs}),
			WireAudit:         &pageAudit,
		})
		if err != nil {
			t.Fatalf("HubPageWith over-32 exclusions: %v", err)
		}
		if len(resPage.Entries) != 1 || resPage.Entries[0].ID != eKeep.ID || resPage.Entries[0].Where == nil {
			t.Fatalf("expected only %s with attached triple on page, got %+v", eKeep.ID, resPage.Entries)
		}
		if pageAudit.Evaluated != 2 || pageAudit.Attached != 1 || pageAudit.UserExclusionsOver32 != 1 || pageAudit.NoSend != 1 {
			t.Errorf("pageAudit = %+v, want Evaluated=2 Attached=1 UserExclusionsOver32=1 NoSend=1", pageAudit)
		}
		if !reflect.DeepEqual(pageAudit.NoSendIDs, []string{e.ID}) {
			t.Errorf("pageAudit.NoSendIDs = %v, want [%s]", pageAudit.NoSendIDs, e.ID)
		}
		auditBytes, _ := json.Marshal(pageAudit)
		if strings.Contains(string(auditBytes), e.Text) {
			t.Fatalf("pageAudit JSON must never include omitted entry text: %s", string(auditBytes))
		}
	})

	t.Run("opaque_place_ids_pass_and_control_or_over128_ids_degrade_where_only", func(t *testing.T) {
		// Under opaque place ID rules, '/' and Chinese/space IDs pass Hub validation without degrading.
		eSlash := synthWireEntry(
			"e-slash-task",
			"Check skylight latch in upper conservatory",
			"", "",
			[]entry.Evidence{{
				Source: entry.SrcAgent,
				Ref:    "agents/host-demo/terrace-9",
				Day:    "2026-08-10",
			}},
		)
		eSlash.Vt = &entry.ValidTime{F: "2026-08-01", T: "2026-10-01"}

		eCJK := synthWireEntry(
			"e-cjk-project",
			"Rotate glazed clay pots in north nursery",
			entry.ScopeProject, "果园 北区",
			[]entry.Evidence{{
				Source:    entry.SrcAgent,
				Ref:       "agent/nursery-1",
				Day:       "2026-08-10",
				Workspace: "果园 北区",
				Space:     "botanical",
			}},
		)
		eCJK.Vt = &entry.ValidTime{F: "2026-08-01", T: "2026-10-01"}

		// Over-128-rune project ID -> degrades where only under invalid_project_place_id.
		longProject := strings.Repeat("茶", 129)
		eLongProj := synthWireEntry(
			"e-long-project",
			"Record rainwater barrel depth every evening",
			entry.ScopeProject, longProject,
			[]entry.Evidence{{
				Source:    entry.SrcAgent,
				Ref:       "agent/orchard-alpha-05",
				Day:       "2026-08-10",
				Workspace: longProject,
				Space:     "botanical",
			}},
		)
		eLongProj.Vt = &entry.ValidTime{F: "2026-08-01", T: "2026-10-01"}

		// Over-128-rune task ref -> degrades where only under invalid_task_place_id.
		longTask := "chats/" + strings.Repeat("t", 125)
		eLongTask := synthWireEntry(
			"e-long-task",
			"Inspect cedar roof gutter after autumn rain",
			"", "",
			[]entry.Evidence{{
				Source: entry.SrcAgent,
				Ref:    longTask,
				Day:    "2026-08-10",
			}},
		)
		eLongTask.Vt = &entry.ValidTime{F: "2026-08-01", T: "2026-10-01"}

		var audit WireApplicabilityAudit
		readyOpts := WireFoldOptions{Now: now, Reader: testReadyWireReader()}
		for _, okEntry := range []*entry.Entry{eSlash, eCJK} {
			res := FoldEntriesForWire(okEntry.ID, []*entry.Entry{okEntry}, readyOpts, &audit)
			if res.NoSend || res.Degraded {
				t.Fatalf("%s: opaque place ID should pass without degrading, got %+v", okEntry.ID, res)
			}
			// Exclusive end 2026-10-01 must convert to inclusive 2026-09-30.
			if res.When == nil || res.When.End == nil || res.When.End.Date != "2026-09-30" {
				t.Errorf("%s: when.end.date = %+v, want 2026-09-30", okEntry.ID, res.When)
			}
		}

		for _, bad := range []*entry.Entry{eLongTask, eLongProj} {
			res := FoldEntriesForWire(bad.ID, []*entry.Entry{bad}, readyOpts, &audit)
			if res.NoSend || !res.Degraded {
				t.Fatalf("%s: expected degraded attached result, got %+v", bad.ID, res)
			}
			if res.Where == nil || res.Where.Mode != settle.WireModeUnstated || len(res.Where.Places) != 0 {
				t.Errorf("%s: where must degrade whole to explicit bare unstated (no nodes), got %+v", bad.ID, res.Where)
			}
			// Sibling valid when block must survive degradation intact (with inclusive end date).
			if res.When == nil || res.When.Mode != settle.WireModeLimited || res.When.End == nil || res.When.End.Date != "2026-09-30" {
				t.Errorf("%s: valid when block must survive where degradation with inclusive end 2026-09-30, got %+v", bad.ID, res.When)
			}
			if wErrs, whoErrs, whenErrs := ValidateWireTripleForHub(res.Where, res.Who, res.When); len(wErrs) > 0 || len(whoErrs) > 0 || len(whenErrs) > 0 {
				t.Errorf("%s: degraded output failed Hub validation: where=%v who=%v when=%v", bad.ID, wErrs, whoErrs, whenErrs)
			}
		}

		// Audit must separate task vs project invalid place IDs and report exact degraded ratio (2/4).
		if audit.Evaluated != 4 || audit.Attached != 4 || audit.DegradedEntries != 2 {
			t.Fatalf("audit counts = %+v, want Evaluated=4 Attached=4 DegradedEntries=2", audit)
		}
		if audit.DegradedReasons[WireDegradeInvalidTaskPlaceID] != 1 {
			t.Errorf("invalid_task_place_id = %d, want 1 (full=%+v)", audit.DegradedReasons[WireDegradeInvalidTaskPlaceID], audit.DegradedReasons)
		}
		if audit.DegradedReasons[WireDegradeInvalidProjectPlaceID] != 1 {
			t.Errorf("invalid_project_place_id = %d, want 1 (full=%+v)", audit.DegradedReasons[WireDegradeInvalidProjectPlaceID], audit.DegradedReasons)
		}
		if math.Abs(audit.DegradedRatio()-0.5) > 1e-9 {
			t.Errorf("DegradedRatio = %f, want 0.5", audit.DegradedRatio())
		}
	})

	t.Run("when_bounds_degrade_independently_of_valid_where_through_FoldReadingForWire", func(t *testing.T) {
		longTodoRef := strings.Repeat("b", 130)
		eLongWhen := synthWireEntry(
			"e-long-todo-ref",
			"Maintain greenhouse shade cloth until canopy repair finishes",
			entry.ScopeProject, "orchard-alpha",
			[]entry.Evidence{{
				Source:    entry.SrcAgent,
				Ref:       "agent/orchard-alpha-09",
				Day:       "2026-08-10",
				Workspace: "orchard-alpha",
				Space:     "botanical",
			}},
		)
		reading := exitline.ReadingFromEntries(eLongWhen.ID, []*entry.Entry{eLongWhen}, settle.ClaimsContext{ID: eLongWhen.ID})
		reading.Groups[0].App.Time.Value = settle.TriLimited
		reading.Groups[0].App.Time.TodoEnd = &settle.TodoEndRef{TodoID: longTodoRef}

		var audit WireApplicabilityAudit
		res := FoldResolvedReadingForWire(eLongWhen.ID, exitline.ResolvedReading{Reading: reading, PerEntryCorrections: true}, WireFoldOptions{Now: now}, &audit)
		if res.NoSend || !res.Degraded {
			t.Fatalf("expected degraded attached result, got %+v", res)
		}
		if res.Where == nil || res.Where.Mode != settle.WireModeLimited {
			t.Errorf("valid where must stay limited when only when degrades, got %+v", res.Where)
		}
		if res.When == nil || res.When.Mode != settle.WireModeUnstated || res.When.End != nil || res.When.Start != "" {
			t.Errorf("over-bound when must degrade whole to explicit unstated, got %+v", res.When)
		}
		if audit.DegradedReasons[WireDegradeWhenBounds] != 1 || audit.DegradedEntries != 1 {
			t.Errorf("expected when_bounds=1 DegradedEntries=1, got %+v", audit)
		}
	})
}

func TestFoldEntriesForWireAuditCounts(t *testing.T) {
	now := "2026-08-15"

	t.Run("system_mapping_mismatch_falls_back_to_unstated", func(t *testing.T) {
		e := synthWireEntry(
			"e-orchard-map-check",
			"Check irrigation valve pressure before opening north gate",
			entry.ScopeProject, "orchard-alpha",
			[]entry.Evidence{{
				Source:    entry.SrcAgent,
				Ref:       "agent/orchard-alpha-03",
				Day:       "2026-08-10",
				Workspace: "orchard-alpha",
				Space:     "botanical",
			}},
		)
		var audit WireApplicabilityAudit
		res := FoldEntriesForWire(e.ID, []*entry.Entry{e}, WireFoldOptions{
			Now:                 now,
			ExpectedHubSystemID: "other-hub-system",
			Reader:              testReadyWireReader(),
		}, &audit)
		if res.NoSend || !res.Degraded || res.Where == nil {
			t.Fatalf("expected degraded fallback unstated where, got %+v", res)
		}
		if res.Where.Mode != settle.WireModeUnstated || len(res.Where.Places) != 0 || len(res.Where.Excluded) != 0 {
			t.Errorf("mismatched system id must degrade where to bare unstated, got %+v", res.Where)
		}
		if audit.SystemMappingMismatch != 1 || audit.DegradedEntries != 1 || audit.DegradedReasons[WireDegradeSystemMapping] != 1 {
			t.Errorf("audit mismatch: %+v", audit)
		}

		// Matching system id preserves the folded limited block without counting mismatch.
		var auditOK WireApplicabilityAudit
		resOK := FoldEntriesForWire(e.ID, []*entry.Entry{e}, WireFoldOptions{
			Now:                 now,
			ExpectedHubSystemID: settle.HubSystemPersona,
			Reader:              testReadyWireReader(),
		}, &auditOK)
		if resOK.Degraded || resOK.Where == nil || resOK.Where.Mode != settle.WireModeLimited {
			t.Errorf("matching system id should keep limited mode, got %+v", resOK)
		}
		if auditOK.SystemMappingMismatch != 0 || auditOK.DegradedEntries != 0 {
			t.Errorf("auditOK mismatch: %+v", auditOK)
		}
	})

	t.Run("groups_over_16_and_unreadable_claims", func(t *testing.T) {
		ev := []entry.Evidence{{
			Source:    entry.SrcAgent,
			Ref:       "agent/orchard-alpha-10",
			Day:       "2026-08-10",
			Workspace: "orchard-alpha",
			Space:     "botanical",
		}}
		makeClaimsWithN := func(n int) *entry.Claims {
			c := entry.NewClaims()
			for i := 0; i < n; i++ {
				obs, err := entry.NewClaimObs(
					entry.ClaimKey{
						Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: fmt.Sprintf("plot-%02d", i)}},
						Ss: entry.ClaimStated,
					},
					"", "",
					fmt.Sprintf("agent/plot-%02d", i),
					"2026-08-10",
					false,
					[]entry.ClaimCoord{{S: entry.SrcAgent, RK: "agent", Ws: fmt.Sprintf("plot-%02d", i)}},
				)
				if err != nil {
					t.Fatalf("NewClaimObs(%d): %v", i, err)
				}
				if err := c.Apply(obs); err != nil {
					t.Fatalf("Apply(%d): %v", i, err)
				}
			}
			c.SetSeen(ev)
			return c
		}

		// 16 groups: within threshold.
		readyOpts := WireFoldOptions{Now: now, Reader: testReadyWireReader()}
		e16 := synthWireEntry("e-16-groups", "Harvest early plums from terrace rows", entry.ScopeProject, "orchard-alpha", ev)
		e16.Claims = makeClaimsWithN(16)
		var audit16 WireApplicabilityAudit
		FoldEntriesForWire(e16.ID, []*entry.Entry{e16}, readyOpts, &audit16)
		if audit16.GroupsOver16 != 0 || audit16.TotalUnreadable() != 0 {
			t.Errorf("16 valid groups should not warn: %+v", audit16)
		}

		// 17 groups: counted under GroupsOver16.
		e17 := synthWireEntry("e-17-groups", "Harvest late pears from terrace rows", entry.ScopeProject, "orchard-alpha", ev)
		e17.Claims = makeClaimsWithN(17)
		var audit17 WireApplicabilityAudit
		FoldEntriesForWire(e17.ID, []*entry.Entry{e17}, readyOpts, &audit17)
		if audit17.GroupsOver16 != 1 || audit17.TotalUnreadable() != 0 {
			t.Errorf("17 valid groups should count GroupsOver16=1 only: %+v", audit17)
		}

		// Version mismatch.
		eVer := synthWireEntry("e-ver-mismatch", "Check kiln vents before firing glaze batch", entry.ScopeProject, "orchard-alpha", ev)
		eVer.Claims = makeClaimsWithN(1)
		eVer.Claims.V = entry.ClaimsVersion + 1

		// Seen digest mismatch.
		eSeen := synthWireEntry("e-seen-mismatch", "Sweep sawdust from carpentry bench nightly", entry.ScopeProject, "orchard-alpha", ev)
		eSeen.Claims = makeClaimsWithN(1)
		eSeen.Claims.Seen = "e1-0000000000000000"

		// Rejected sighting.
		eRej := synthWireEntry("e-key-rejected", "Store cedar shingles dry under roof eaves", entry.ScopeProject, "orchard-alpha", ev)
		eRej.Claims = makeClaimsWithN(1)
		eRej.Claims.Reject()

		// Corrupt groups (out-of-order group ids).
		eCorrupt := synthWireEntry("e-groups-corrupt", "Rotate seed jars to shaded north shelf", entry.ScopeProject, "orchard-alpha", ev)
		eCorrupt.Claims = makeClaimsWithN(2)
		eCorrupt.Claims.G[0], eCorrupt.Claims.G[1] = eCorrupt.Claims.G[1], eCorrupt.Claims.G[0]

		var auditBad WireApplicabilityAudit
		for _, bad := range []*entry.Entry{eVer, eSeen, eRej, eCorrupt} {
			FoldEntriesForWire(bad.ID, []*entry.Entry{bad}, readyOpts, &auditBad)
		}
		for _, wantReason := range []string{
			entry.ClaimsUnreadableVersion,
			entry.ClaimsUnreadableSeen,
			entry.ClaimsUnreadableRejected,
			entry.ClaimsUnreadableGroups,
		} {
			if auditBad.UnreadableClaims[wantReason] != 1 {
				t.Errorf("UnreadableClaims[%q] = %d, want 1 (full=%+v)", wantReason, auditBad.UnreadableClaims[wantReason], auditBad.UnreadableClaims)
			}
		}
		if auditBad.UnreadableClaims[entry.ClaimsUnreadableAbsent] != 0 {
			t.Errorf("absent claims must not be counted as unreadable: %+v", auditBad.UnreadableClaims)
		}
	})

	t.Run("external_system_inner_inexact_reason", func(t *testing.T) {
		e := synthWireEntry(
			"e-legacy-bench",
			"File dried seed packets in cedar index drawers",
			entry.ScopeProject, "legacy-greenhouse",
			[]entry.Evidence{{
				Source:    "legacy-platform",
				Ref:       "threads/legacy-greenhouse-01",
				Day:       "2026-08-02",
				Workspace: "legacy-greenhouse",
			}},
		)
		var audit WireApplicabilityAudit
		res := FoldEntriesForWire(e.ID, []*entry.Entry{e}, WireFoldOptions{Now: now, Reader: testReadyWireReader()}, &audit)
		if res.NoSend || res.Where == nil {
			t.Fatalf("expected attached where block, got %+v", res)
		}
		if res.Where.Mode != settle.WireModeLimited || len(res.Where.Places) != 1 || res.Where.Places[0].Kind != settle.WirePlaceSystem {
			t.Errorf("external limited entry should fold to system node only, got %+v", res.Where)
		}
		if audit.Inexact[settle.FoldInexactExternalInner] == 0 {
			t.Errorf("expected inexact %s count, got %+v", settle.FoldInexactExternalInner, audit.Inexact)
		}
	})

	t.Run("no_backing_entries_keeps_nil_blocks", func(t *testing.T) {
		var audit WireApplicabilityAudit
		dead := synthWireEntry("e-dead", "Archived terrace note", entry.ScopeGlobal, "", nil)
		dead.Status = entry.Retired
		res := FoldEntriesForWire("profile:summary", []*entry.Entry{dead}, WireFoldOptions{Now: now}, &audit)
		if res.NoSend || res.Where != nil || res.Who != nil || res.When != nil {
			t.Errorf("no live backing entries must return nil blocks with NoSend=false, got %+v", res)
		}
		if audit.NoBacking != 1 || audit.Evaluated != 0 {
			t.Errorf("audit = %+v, want NoBacking=1 Evaluated=0", audit)
		}
	})
}

func TestHubPageWithWireApplicabilityOffByteIdenticalAndOnBehavior(t *testing.T) {
	ClearPagePoolCache()
	now := "2026-08-15"

	entries := map[string]*entry.Entry{}
	// Populate >64 entries so pagePoolView exercises its O(1) fast-key cache path.
	for i := 0; i < 70; i++ {
		id := fmt.Sprintf("e-terrace-%03d", i)
		entries[id] = synthWireEntry(
			id,
			fmt.Sprintf("Inspect orchard irrigation line %d before sunrise", i),
			entry.ScopeProject, "orchard-alpha",
			[]entry.Evidence{{
				Source:    entry.SrcAgent,
				Ref:       fmt.Sprintf("agent/orchard-alpha-%03d", i),
				Day:       "2026-08-10",
				Workspace: "orchard-alpha",
				Space:     "botanical",
			}},
		)
	}
	eGlobal := synthWireEntry(
		"e-orchard-global",
		"Log every grafted sapling lot number in the orchard binder",
		entry.ScopeGlobal, "",
		[]entry.Evidence{{
			Source: entry.SrcAbout,
			Ref:    "about/orchard-binder",
			Day:    "2026-08-05",
		}},
	)
	eGlobal.Origin = entry.SelfReport
	entries[eGlobal.ID] = eGlobal

	st := &store.State{
		Entries: entries,
		Exits:   &entry.Exits{Projects: []entry.KBProject{{ID: "orchard-alpha", Name: "Orchard Alpha"}}},
	}
	sum := &profile.Summary{
		Version:     1,
		GeneratedAt: "2026-08-14T10:00:00Z",
		Day:         "2026-08-14",
		SourceCount: 3,
		Overview:    "Synthetic botanical nursery and bakery workshop overview.",
	}
	extras := []Extra{
		{
			Entry: Entry{
				ID:     "ov:orchard-rule",
				Text:   "Check drip line filters before opening greenhouse misting",
				Facet:  string(entry.Workflow),
				Status: "active",
				Rank:   910,
			},
			Last:     "2026-08-10",
			Kind:     entry.KindRules,
			Score:    5,
			Evidence: []string{"e-terrace-000"},
		},
		{
			LedgerItems: []entry.ResidentLedgerItem{{
				ID:             "lr-orchard-01",
				Kind:           entry.LedgerKindRule,
				Scope:          "project:orchard-alpha",
				Text:           "Rinse copper sprayers after every citrus oil batch",
				Status:         entry.LedgerStatusActive,
				Origin:         "extracted",
				CoveredIDs:     []string{"e-terrace-001"},
				LastEvidenceAt: "2026-08-10",
			}},
			Portrait: &entry.PortraitExportView{
				GeneratedAt: "2026-08-14T10:00:00Z",
				BioOverview: "Synthetic botanical steward.",
				Claims: []entry.PortraitExportClaim{{
					ID:          "pc-orchard-01",
					Dimension:   entry.PortraitDimThinkingDecision,
					Text:        "Records soil pH before selecting compost blend",
					Status:      entry.PortraitStatusConfirmed,
					SourceKind:  "self_statement",
					Confidence:  "high",
					EvidenceIDs: []string{eGlobal.ID},
					UpdatedAt:   "2026-08-10",
				}},
			},
		},
	}

	// 1. Off mode: zero-value Params and explicit WireApplicability=false are byte-for-byte identical
	// and omit where/who/when completely.
	resZero, _, err := HubPageWith(st, sum, extras, Params{
		Contribution: "memory",
		Limit:        200,
		AsOfDay:      now,
		ExtrasGen:    1,
	})
	if err != nil {
		t.Fatalf("HubPageWith zero: %v", err)
	}
	resOff, _, err := HubPageWith(st, sum, extras, Params{
		Contribution:      "memory",
		Limit:             200,
		AsOfDay:           now,
		ExtrasGen:         1,
		WireApplicability: false,
	})
	if err != nil {
		t.Fatalf("HubPageWith off: %v", err)
	}
	rawZero, _ := json.Marshal(resZero)
	rawOff, _ := json.Marshal(resOff)
	if !bytes.Equal(rawZero, rawOff) {
		t.Fatalf("WireApplicability=false differs from zero-value Params")
	}
	if bytes.Contains(rawOff, []byte(`"where":`)) || bytes.Contains(rawOff, []byte(`"who":`)) || bytes.Contains(rawOff, []byte(`"when":`)) {
		t.Fatalf("off mode must not emit where/who/when fields")
	}

	// 2. On mode on the SAME state & ExtrasGen (cache-isolation check: no fast-key bleed from off mode).
	var audit WireApplicabilityAudit
	resOn, _, err := HubPageWith(st, sum, extras, Params{
		Contribution:      "memory",
		Limit:             200,
		AsOfDay:           now,
		ExtrasGen:         1,
		WireApplicability: true,
		WireReader:        testReadyWireReader(),
		WireReaderKey:     "test-ready",
		WireAudit:         &audit,
	})
	if err != nil {
		t.Fatalf("HubPageWith on: %v", err)
	}

	byID := make(map[string]Entry, len(resOn.Entries))
	for _, ent := range resOn.Entries {
		byID[ent.ID] = ent
		// Every emitted entry must pass Hub validation with zero errors.
		if wErrs, whoErrs, whenErrs := ValidateWireTripleForHub(ent.Where, ent.Who, ent.When); len(wErrs) > 0 || len(whoErrs) > 0 || len(whenErrs) > 0 {
			t.Errorf("emitted entry %s failed Hub validation: where=%v who=%v when=%v", ent.ID, wErrs, whoErrs, whenErrs)
		}
	}

	// Curated limited entry carries limited where.
	if ent, ok := byID["e-terrace-000"]; !ok || ent.Where == nil || ent.Where.Mode != settle.WireModeLimited {
		t.Errorf("e-terrace-000 want limited where, got ok=%v ent=%+v", ok, ent)
	}
	// Curated self-report global entry carries any where.
	if ent, ok := byID[eGlobal.ID]; !ok || ent.Where == nil || ent.Where.Mode != settle.WireModeAny {
		t.Errorf("%s want any where, got ok=%v ent=%+v", eGlobal.ID, ok, ent)
	}
	// Overview extra backed by e-terrace-000 carries limited where.
	if ent, ok := byID["ov:orchard-rule"]; !ok || ent.Where == nil || ent.Where.Mode != settle.WireModeLimited {
		t.Errorf("ov:orchard-rule want limited where, got ok=%v ent=%+v", ok, ent)
	}
	// Ledger item backed by e-terrace-001 carries limited where.
	if ent, ok := byID["lr-orchard-01"]; !ok || ent.Where == nil || ent.Where.Mode != settle.WireModeLimited {
		t.Errorf("lr-orchard-01 want limited where, got ok=%v ent=%+v", ok, ent)
	}
	// Portrait dimension item backed by eGlobal carries any where.
	var portraitDimEnt Entry
	var portraitDimOK bool
	for id, ent := range byID {
		if strings.HasPrefix(id, "portrait:dim:"+entry.PortraitDimThinkingDecision+":") {
			portraitDimEnt = ent
			portraitDimOK = true
			break
		}
	}
	if !portraitDimOK || portraitDimEnt.Where == nil || portraitDimEnt.Where.Mode != settle.WireModeAny {
		t.Errorf("portrait dim want any where, got ok=%v ent=%+v", portraitDimOK, portraitDimEnt)
	}
	// Pure synthetic summary items without backing entries must be present and omit where/who/when.
	for _, synthID := range []string{"profile:overview", "portrait:overview"} {
		ent, ok := byID[synthID]
		if !ok {
			t.Errorf("expected pure synthetic %s to be emitted", synthID)
			continue
		}
		if ent.Where != nil || ent.Who != nil || ent.When != nil {
			t.Errorf("pure synthetic %s must omit where/who/when, got %+v", synthID, ent)
		}
	}
	if audit.NoBacking != 2 || audit.NoSend != 0 || audit.Attached != audit.Evaluated || audit.Evaluated+audit.NoBacking != len(resOn.Entries) {
		t.Errorf("exact audit invariant mismatch: audit=%+v totalEntries=%d", audit, len(resOn.Entries))
	}

	// 3. NoSend entries are omitted when WireApplicability=true.
	excludeAll := []settle.ClaimsCorrection{{
		Event: settle.ApplicabilityCorrection{
			ID:         "corr-all-hide",
			At:         "2026-08-12",
			Type:       settle.ApplicabilityNotHere,
			Dimension:  settle.CorrectionDimensionPlace,
			All:        true,
			DirectUser: true,
		},
	}}
	allExcludedMap := make(map[string][]settle.ClaimsCorrection, len(st.Entries))
	for id := range st.Entries {
		allExcludedMap[id] = excludeAll
	}
	var auditNoSend WireApplicabilityAudit
	resNoSend, _, err := HubPageWith(st, nil, nil, Params{
		Contribution:      "memory",
		Limit:             200,
		AsOfDay:           now,
		ExtrasGen:         1,
		WireApplicability: true,
		WireReader:        testPerEntryWireReader(allExcludedMap),
		WireReaderKey:     "test-all-excluded",
		WireAudit:         &auditNoSend,
	})
	if err != nil {
		t.Fatalf("HubPageWith NoSend: %v", err)
	}
	if len(resNoSend.Entries) != 0 {
		t.Errorf("all-excluded curated entries must be omitted when WireApplicability=true, got %d", len(resNoSend.Entries))
	}
	if auditNoSend.NoSend != len(st.Entries) || len(auditNoSend.NoSendIDs) != len(st.Entries) {
		t.Errorf("auditNoSend = %+v, want NoSend=%d and %d unique NoSendIDs", auditNoSend, len(st.Entries), len(st.Entries))
	}

	// 4. Switching back to WireApplicability=false stays byte-identical to initial off output.
	resOffAgain, _, err := HubPageWith(st, sum, extras, Params{
		Contribution:      "memory",
		Limit:             200,
		AsOfDay:           now,
		ExtrasGen:         1,
		WireApplicability: false,
	})
	if err != nil {
		t.Fatalf("HubPageWith off again: %v", err)
	}
	rawOffAgain, _ := json.Marshal(resOffAgain)
	if !bytes.Equal(rawOff, rawOffAgain) {
		t.Fatalf("toggling off after on drifted from initial off-mode bytes")
	}
}

func TestSelfCardSurfaceWireApplicability(t *testing.T) {
	ClearPagePoolCache()
	now := "2026-08-15"
	eBacked := synthWireEntry(
		"e-w2-orchard",
		"Prune espalier apple shoots in late summer",
		entry.ScopeProject, "orchard-alpha",
		[]entry.Evidence{{
			Source:    entry.SrcAgent,
			Ref:       "agent/orchard-alpha-w2",
			Day:       "2026-08-10",
			Workspace: "orchard-alpha",
			Space:     "botanical",
		}},
	)
	st := &store.State{
		Entries: map[string]*entry.Entry{eBacked.ID: eBacked},
		Exits:   &entry.Exits{Projects: []entry.KBProject{{ID: "orchard-alpha", Name: "Orchard Alpha"}}},
	}
	selfCardSurface := &SelfCardSurface{
		AsOf: now,
		Entries: []Entry{
			{ID: "w2:selfcard:overview", Text: "Botanical workshop steward", Status: "active", Standing: true, Rank: 1000},
			{ID: eBacked.ID, Text: eBacked.Text, Status: "active", Standing: true, Rank: 980},
		},
	}

	resOff, _, err := HubPageWith(st, nil, nil, Params{
		Contribution:      "memory",
		Limit:             50,
		AsOfDay:           now,
		SelfCardSurface:   selfCardSurface,
		WireApplicability: false,
	})
	if err != nil {
		t.Fatalf("self-card surface off: %v", err)
	}
	for _, ent := range resOff.Entries {
		if ent.Where != nil || ent.Who != nil || ent.When != nil {
			t.Fatalf("self-card surface off must emit nil applicability blocks: %+v", ent)
		}
	}

	var audit WireApplicabilityAudit
	resOn, _, err := HubPageWith(st, nil, nil, Params{
		Contribution:      "memory",
		Limit:             50,
		AsOfDay:           now,
		SelfCardSurface:   selfCardSurface,
		WireApplicability: true,
		WireReader:        testReadyWireReader(),
		WireReaderKey:     "test-w2-ready",
		WireAudit:         &audit,
	})
	if err != nil {
		t.Fatalf("self-card surface on: %v", err)
	}
	byID := map[string]Entry{}
	for _, ent := range resOn.Entries {
		byID[ent.ID] = ent
	}
	if ent := byID["w2:selfcard:overview"]; ent.Where != nil || ent.Who != nil || ent.When != nil {
		t.Errorf("pure synthetic self-card surface entry must omit applicability blocks, got %+v", ent)
	}
	if ent := byID[eBacked.ID]; ent.Where == nil || ent.Where.Mode != settle.WireModeLimited {
		t.Errorf("backed self-card surface entry %s must carry limited where, got %+v", eBacked.ID, ent)
	}
	if audit.NoBacking != 1 || audit.Attached != 1 {
		t.Errorf("self-card surface audit = %+v, want NoBacking=1 Attached=1", audit)
	}

	// Snapshot caching: multiple paginated and repeated requests on the same
	// snapshot + SelfCardSurface must build wirePoolState ONCE (zero per-request rebuild),
	// and must rebuild cleanly when the snapshot changes.
	eExtra := synthWireEntry(
		"e-w2-orchard-2",
		"Mulch raspberry canes with oak leaves in November",
		entry.ScopeProject, "orchard-alpha",
		[]entry.Evidence{{
			Source:    entry.SrcAgent,
			Ref:       "agent/orchard-alpha-w2-2",
			Day:       "2026-08-11",
			Workspace: "orchard-alpha",
			Space:     "botanical",
		}},
	)
	stMulti := &store.State{
		Entries: map[string]*entry.Entry{eBacked.ID: eBacked, eExtra.ID: eExtra},
		Exits:   &entry.Exits{Projects: []entry.KBProject{{ID: "orchard-alpha", Name: "Orchard Alpha"}}},
	}
	var readerCalls atomic.Int64
	countingReader := func(src *exitline.ClaimsSource, id string, entries []*entry.Entry, base settle.ClaimsContext) exitline.ResolvedReading {
		readerCalls.Add(1)
		return testReadyWireReader()(src, id, entries, base)
	}
	after := ""
	pages := 0
	for {
		resPage, countsPage, err := HubPageWith(stMulti, nil, nil, Params{
			Contribution:      "memory",
			Limit:             1,
			After:             after,
			AsOfDay:           now,
			SelfCardSurface:   selfCardSurface,
			WireApplicability: true,
			WireReader:        countingReader,
			WireReaderKey:     "w2-cache-count",
		})
		if err != nil {
			t.Fatalf("self-card surface page %d: %v", pages, err)
		}
		pages++
		if countsPage.WireAudit == nil || countsPage.WireAudit.Evaluated != 2 || countsPage.WireAudit.Attached != 2 || countsPage.WireAudit.NoBacking != 1 {
			t.Fatalf("self-card surface page %d audit = %+v, want Evaluated=2 Attached=2 NoBacking=1", pages, countsPage.WireAudit)
		}
		if !resPage.HasMore {
			break
		}
		after = resPage.After
	}
	if pages != 3 {
		t.Fatalf("self-card surface pages = %d, want 3 (1 selfcard + 2 backed)", pages)
	}
	// Repeat read of page 1 on the same snapshot must hit cache with zero extra reader calls.
	if _, _, err := HubPageWith(stMulti, nil, nil, Params{
		Contribution:      "memory",
		Limit:             1,
		AsOfDay:           now,
		SelfCardSurface:   selfCardSurface,
		WireApplicability: true,
		WireReader:        countingReader,
		WireReaderKey:     "w2-cache-count",
	}); err != nil {
		t.Fatalf("self-card surface repeat page 1: %v", err)
	}
	if got := readerCalls.Load(); got != 2 {
		t.Fatalf("self-card surface wire state rebuilt across requests: readerCalls = %d, want 2 (1 per unique backed item)", got)
	}
	// Switching to a new snapshot rebuilds once for the new snapshot.
	stNext := &store.State{
		Entries: map[string]*entry.Entry{eBacked.ID: eBacked},
		Exits:   &entry.Exits{Projects: []entry.KBProject{{ID: "orchard-alpha", Name: "Orchard Alpha"}}},
	}
	if _, countsNext, err := HubPageWith(stNext, nil, nil, Params{
		Contribution:      "memory",
		Limit:             50,
		AsOfDay:           now,
		SelfCardSurface:   selfCardSurface,
		WireApplicability: true,
		WireReader:        countingReader,
		WireReaderKey:     "w2-cache-count",
	}); err != nil {
		t.Fatalf("new self-card surface snapshot: %v", err)
	} else if countsNext.WireAudit == nil || countsNext.WireAudit.Evaluated != 1 {
		t.Fatalf("new self-card surface snapshot audit = %+v, want Evaluated=1", countsNext.WireAudit)
	}
	if got := readerCalls.Load(); got != 3 {
		t.Fatalf("new self-card surface snapshot readerCalls = %d, want 3 (+1 for new snapshot)", got)
	}
}

func TestWireApplicabilityAuditCloneAndMerge(t *testing.T) {
	a := &WireApplicabilityAudit{
		Evaluated:               3,
		Attached:                2,
		NoSend:                  1,
		NoSendIDs:               []string{"e-omitted-1"},
		UserExclusionsOver32:    1,
		UserExclusionsOver32IDs: []string{"e-omitted-1"},
		DegradedEntries:         1,
		GroupsOver16:            1,
		SystemMappingMismatch:   1,
		DegradedReasons:         map[string]int{WireDegradeInvalidTaskPlaceID: 1},
		UnreadableClaims:        map[string]int{entry.ClaimsUnreadableSeen: 1},
		Inexact:                 map[string]int{settle.FoldInexactExternalInner: 2},
		Violations:              map[string]int{settle.FoldViolationNarrower: 1},
	}
	cp := a.Clone()
	cp.Inexact[settle.FoldInexactExternalInner] = 99
	cp.DegradedReasons[WireDegradeInvalidTaskPlaceID] = 88
	cp.NoSendIDs[0] = "mutated"
	cp.UserExclusionsOver32IDs[0] = "mutated"
	if a.Inexact[settle.FoldInexactExternalInner] != 2 ||
		a.DegradedReasons[WireDegradeInvalidTaskPlaceID] != 1 ||
		a.NoSendIDs[0] != "e-omitted-1" ||
		a.UserExclusionsOver32IDs[0] != "e-omitted-1" {
		t.Fatalf("Clone must deep-copy maps and slices; original mutated: %+v", a)
	}

	b := &WireApplicabilityAudit{
		Evaluated:               1,
		NoSend:                  1,
		NoSendIDs:               []string{"e-omitted-1", "e-omitted-2"},
		UserExclusionsOver32:    1,
		UserExclusionsOver32IDs: []string{"e-omitted-2"},
	}
	var merged WireApplicabilityAudit
	merged.Merge(a)
	merged.Merge(b)
	if merged.Evaluated != 4 || merged.Attached != 2 || merged.NoSend != 2 ||
		merged.UserExclusionsOver32 != 2 ||
		!reflect.DeepEqual(merged.NoSendIDs, []string{"e-omitted-1", "e-omitted-2"}) ||
		!reflect.DeepEqual(merged.UserExclusionsOver32IDs, []string{"e-omitted-1", "e-omitted-2"}) ||
		merged.DegradedEntries != 1 || merged.GroupsOver16 != 1 || merged.SystemMappingMismatch != 1 ||
		merged.DegradedReasons[WireDegradeInvalidTaskPlaceID] != 1 ||
		merged.TotalInexact() != 2 || merged.TotalViolations() != 1 || merged.TotalUnreadable() != 1 {
		t.Errorf("merged audit mismatch: %+v", merged)
	}
}

func TestHubCapabilityHelpers(t *testing.T) {
	cases := []struct {
		name           string
		caps           []string
		wantApp        bool
		wantReincluded bool
	}{
		{"nil_caps", nil, false, false},
		{"unrelated_caps", []string{"inbox_group", "tool_views"}, false, false},
		{"applicability_only", []string{"inbox_group", wire.HubCapabilityMemoryApplicability}, true, false},
		{"reincluded_only", []string{wire.HubCapabilityMemoryApplicabilityReincluded}, false, true},
		{"both_caps", []string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded}, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := HubSupportsWireApplicability(tc.caps); got != tc.wantApp {
				t.Errorf("HubSupportsWireApplicability(%v) = %v, want %v", tc.caps, got, tc.wantApp)
			}
			if got := HubSupportsWireReincluded(tc.caps); got != tc.wantReincluded {
				t.Errorf("HubSupportsWireReincluded(%v) = %v, want %v", tc.caps, got, tc.wantReincluded)
			}
		})
	}
}

// TestWireEndDateInclusiveConversion pins the exclusive-to-inclusive (-1 day)
// conversion at the wire boundary across normal days, month starts (leap and
// non-leap), year starts, month-only and year-only precisions, underflow
// non-widening omission, and combined date + todo_closed ends.
func TestWireEndDateInclusiveConversion(t *testing.T) {
	unitCases := []struct {
		name          string
		raw           string
		want          string
		wantUnderflow bool
		wantOK        bool
	}{
		{"empty", "", "", false, true},
		{"normal_day", "2026-05-10", "2026-05-09", false, true},
		{"month_start_non_leap_march", "2026-03-01", "2026-02-28", false, true},
		{"month_start_leap_march", "2024-03-01", "2024-02-29", false, true},
		{"month_start_may", "2026-05-01", "2026-04-30", false, true},
		{"year_start", "2026-01-01", "2025-12-31", false, true},
		{"month_precision_may", "2026-05", "2026-04-30", false, true},
		{"month_precision_non_leap_march", "2026-03", "2026-02-28", false, true},
		{"month_precision_leap_march", "2024-03", "2024-02-29", false, true},
		{"month_precision_jan", "2026-01", "2025-12-31", false, true},
		{"year_precision_2026", "2026", "2025-12-31", false, true},
		{"year_precision_2025", "2025", "2024-12-31", false, true},
		{"underflow_day", "0001-01-01", "", true, true},
		{"underflow_month", "0001-01", "", true, true},
		{"underflow_year", "0001", "", true, true},
		{"underflow_zero_year", "0000", "", true, true},
		{"malformed_calendar_day", "2026-02-30", "", false, false},
		{"malformed_month", "2026-13", "", false, false},
		{"malformed_timestamp", "2026-08-01T00:00:00Z", "", false, false},
	}
	for _, tc := range unitCases {
		t.Run(tc.name, func(t *testing.T) {
			got, underflow, ok := WireEndDateInclusive(tc.raw)
			if got != tc.want || underflow != tc.wantUnderflow || ok != tc.wantOK {
				t.Errorf("WireEndDateInclusive(%q) = (%q, underflow=%v, ok=%v), want (%q, underflow=%v, ok=%v)",
					tc.raw, got, underflow, ok, tc.want, tc.wantUnderflow, tc.wantOK)
			}
		})
	}

	// Verify day-for-day parity between settle.Valid exclusive [F, T) and Hub
	// inclusive [Start, End.Date] across month/year/leap boundaries.
	parityCases := []struct {
		exclusiveT string
		lastValid  string
		firstOut   string
	}{
		{"2026-03-01", "2026-02-28", "2026-03-01"},
		{"2024-03-01", "2024-02-29", "2024-03-01"},
		{"2026-01-01", "2025-12-31", "2026-01-01"},
		{"2026-05", "2026-04-30", "2026-05-01"},
		{"2026-01", "2025-12-31", "2026-01-01"},
		{"2026", "2025-12-31", "2026-01-01"},
	}
	for _, pc := range parityCases {
		inc, underflow, ok := WireEndDateInclusive(pc.exclusiveT)
		if !ok || underflow {
			t.Fatalf("WireEndDateInclusive(%q) failed: ok=%v underflow=%v", pc.exclusiveT, ok, underflow)
		}
		vt := &entry.ValidTime{T: pc.exclusiveT}
		if !settle.Valid(vt, settle.TimePoint(pc.lastValid)) {
			t.Fatalf("settle.Valid(%q, %q) = false, want true", pc.exclusiveT, pc.lastValid)
		}
		if settle.Valid(vt, settle.TimePoint(pc.firstOut)) {
			t.Fatalf("settle.Valid(%q, %q) = true, want false", pc.exclusiveT, pc.firstOut)
		}
		if !(pc.lastValid <= inc) || (pc.firstOut <= inc) {
			t.Errorf("inclusive %q disagrees with exclusive %q on (%q, %q)", inc, pc.exclusiveT, pc.lastValid, pc.firstOut)
		}
	}

	// End-to-end FoldEntriesForWire checks: year/month/day, empty half-open window,
	// underflow NoSend (never widens), and combined date + todo_closed event.
	// Evidence day precedes all F bounds so entry.NormalizeClaimKey retains Start.
	baseEv := []entry.Evidence{{
		Source:    entry.SrcAgent,
		Ref:       "agent/orchard-alpha-time",
		Day:       "2023-12-01",
		Workspace: "orchard-alpha",
		Space:     "botanical",
	}}
	for _, tc := range []struct {
		name      string
		vt        *entry.ValidTime
		wantStart string
		wantEnd   string
	}{
		{"day_month_start", &entry.ValidTime{F: "2026-01-01", T: "2026-03-01"}, "2026-01-01", "2026-02-28"},
		{"day_leap_march", &entry.ValidTime{F: "2024-01-01", T: "2024-03-01"}, "2024-01-01", "2024-02-29"},
		{"day_year_start", &entry.ValidTime{F: "2025-06-01", T: "2026-01-01"}, "2025-06-01", "2025-12-31"},
		{"month_precision", &entry.ValidTime{F: "2026-01", T: "2026-05"}, "2026-01", "2026-04-30"},
		{"year_precision", &entry.ValidTime{F: "2025", T: "2026"}, "2025", "2025-12-31"},
		{"empty_half_open_window_never_widens", &entry.ValidTime{F: "2026-05-10", T: "2026-05-10"}, "2026-05-10", "2026-05-09"},
	} {
		t.Run("fold_"+tc.name, func(t *testing.T) {
			e := synthWireEntry("e-time-"+tc.name, "Water terrace saplings", entry.ScopeProject, "orchard-alpha", baseEv)
			e.Vt = tc.vt
			var audit WireApplicabilityAudit
			res := FoldEntriesForWire(e.ID, []*entry.Entry{e}, WireFoldOptions{Now: "2026-02-01", Reader: testReadyWireReader()}, &audit)
			if res.NoSend || res.Degraded || res.When == nil || res.When.End == nil {
				t.Fatalf("unexpected fold result: %+v", res)
			}
			if res.When.Start != tc.wantStart || res.When.End.Date != tc.wantEnd {
				t.Errorf("when = {Start:%q End:%q}, want {Start:%q End:%q}",
					res.When.Start, res.When.End.Date, tc.wantStart, tc.wantEnd)
			}
			// settle.FoldForWire itself remains unmodified (still holds raw exclusive date).
			if res.Raw.When.End == nil || res.Raw.When.End.Date != tc.vt.T {
				t.Errorf("raw settle.FoldForWire end date = %+v, want untouched %q", res.Raw.When.End, tc.vt.T)
			}
		})
	}

	t.Run("underflow_year_0001_omits_entry_without_widening", func(t *testing.T) {
		e := synthWireEntry("e-time-underflow", "Ancient terrace log", entry.ScopeProject, "orchard-alpha", baseEv)
		e.Vt = &entry.ValidTime{T: "0001"}
		var audit WireApplicabilityAudit
		res := FoldEntriesForWire(e.ID, []*entry.Entry{e}, WireFoldOptions{Now: "2026-02-01", Reader: testReadyWireReader()}, &audit)
		if !res.NoSend || res.Where != nil || res.When != nil {
			t.Fatalf("underflow end date must omit entry whole without widening, got %+v", res)
		}
		if audit.NoSend != 1 || !reflect.DeepEqual(audit.NoSendIDs, []string{e.ID}) || audit.NoSendReasons[WireNoSendEndDateUnderflow] != 1 {
			t.Errorf("audit = %+v, want NoSend=1 NoSendIDs=[%s] NoSendReasons[%s]=1", audit, e.ID, WireNoSendEndDateUnderflow)
		}
	})

	t.Run("date_and_todo_closed_preserves_event_ref", func(t *testing.T) {
		e := synthWireEntry("e-time-todo-combo", "Keep cloche closed until frost passes", entry.ScopeProject, "orchard-alpha", baseEv)
		e.Vt = &entry.ValidTime{F: "2026-01-01", T: "2026-03-01"}
		reading := exitline.ReadingFromEntries(e.ID, []*entry.Entry{e}, settle.ClaimsContext{ID: e.ID})
		reading.Groups[0].App.Time.TodoEnd = &settle.TodoEndRef{TodoID: "todo-frost-09"}
		var audit WireApplicabilityAudit
		res := FoldResolvedReadingForWire(e.ID, exitline.ResolvedReading{Reading: reading, PerEntryCorrections: true}, WireFoldOptions{Now: "2026-02-01"}, &audit)
		if res.NoSend || res.Degraded || res.When == nil || res.When.End == nil {
			t.Fatalf("unexpected result: %+v", res)
		}
		if res.When.End.Date != "2026-02-28" || res.When.End.Event != "todo_closed" || res.When.End.Ref != "todo-frost-09" {
			t.Errorf("when.end = %+v, want Date=2026-02-28 Event=todo_closed Ref=todo-frost-09", res.When.End)
		}
	})
}

// TestWireMainConversationFoldingContract pins the main-conversation wire place
// geometry:
//   - a main-conversation provenance origin emits the system root node
//     {kind:"system", id:"persona"} (never {kind:"space", id:"main"}, which the
//     Hub treats as a descendant of the main system root);
//   - only explicit exclusion or reinclusion of the main space emits
//     {kind:"space", id:"main"}.
func TestWireMainConversationFoldingContract(t *testing.T) {
	now := "2026-08-15"

	t.Run("main_origin_emits_system_root_not_space_main", func(t *testing.T) {
		for _, rawSpace := range []string{"", "main"} {
			e := synthWireEntry(
				"e-main-origin-"+rawSpace,
				"Sort harvested apples by variety in wooden orchard crates",
				"", "",
				[]entry.Evidence{{
					Source:       entry.SrcAssistant,
					Ref:          "chats/persona-main-01",
					Day:          "2026-08-10",
					Space:        rawSpace,
					SessionClass: entry.SessionDirectHuman,
				}},
			)
			var audit WireApplicabilityAudit
			res := FoldEntriesForWire(e.ID, []*entry.Entry{e}, WireFoldOptions{Now: now, Reader: testReadyWireReader()}, &audit)
			if res.NoSend || res.Degraded || res.Where == nil {
				t.Fatalf("space=%q: unexpected result: %+v", rawSpace, res)
			}
			if res.Where.Mode != settle.WireModeUnstated {
				t.Fatalf("space=%q: where.mode = %q, want %q", rawSpace, res.Where.Mode, settle.WireModeUnstated)
			}
			wantPlaces := []settle.WirePlace{{Kind: settle.WirePlaceSystem, ID: settle.HubSystemPersona}}
			if !reflect.DeepEqual(res.Where.Places, wantPlaces) {
				t.Errorf("space=%q: where.places = %+v, want %+v (must not emit space:main)", rawSpace, res.Where.Places, wantPlaces)
			}
			if len(res.Where.Excluded) != 0 || len(res.Where.Reincluded) != 0 {
				t.Errorf("space=%q: unexpected excluded/reincluded: %+v", rawSpace, res.Where)
			}
		}
	})

	t.Run("explicit_main_space_exclusion_emits_space_main", func(t *testing.T) {
		e := synthWireEntry(
			"e-main-excluded",
			"Count sprouted tomato flats in the south greenhouse bench",
			entry.ScopeGlobal, "",
			[]entry.Evidence{{
				Source: entry.SrcAbout,
				Ref:    "about/orchard-01",
				Day:    "2026-08-01",
			}},
		)
		e.Origin = entry.SelfReport
		cs := []settle.ClaimsCorrection{{
			Event: settle.ApplicabilityCorrection{
				ID:         "corr-excl-main",
				At:         "2026-08-05",
				Type:       settle.ApplicabilityNotHere,
				Dimension:  settle.CorrectionDimensionPlace,
				Place:      &settle.Place{System: settle.SystemPersona, Space: "main"},
				DirectUser: true,
			},
		}}
		var audit WireApplicabilityAudit
		res := FoldEntriesForWire(e.ID, []*entry.Entry{e}, WireFoldOptions{
			Now:    now,
			Reader: testPerEntryWireReader(map[string][]settle.ClaimsCorrection{e.ID: cs}),
		}, &audit)
		if res.NoSend || res.Degraded || res.Where == nil {
			t.Fatalf("unexpected result: %+v", res)
		}
		if len(res.Where.Excluded) != 1 || res.Where.Excluded[0].Kind != settle.WirePlaceSpace || res.Where.Excluded[0].ID != "main" {
			t.Errorf("where.excluded = %+v, want [{kind:space id:main}]", res.Where.Excluded)
		}
	})

	t.Run("explicit_main_space_exclusion_and_task_reinclusion", func(t *testing.T) {
		e := synthWireEntry(
			"e-main-excl-task-reinc",
			"Check terracotta pot soil moisture on the east bench",
			entry.ScopeGlobal, "",
			[]entry.Evidence{{
				Source: entry.SrcAbout,
				Ref:    "about/orchard-02",
				Day:    "2026-08-01",
			}},
		)
		e.Origin = entry.SelfReport
		cs := []settle.ClaimsCorrection{
			{
				Event: settle.ApplicabilityCorrection{
					ID:         "corr-excl-main",
					At:         "2026-08-05",
					Type:       settle.ApplicabilityNotHere,
					Dimension:  settle.CorrectionDimensionPlace,
					Place:      &settle.Place{System: settle.SystemPersona, Space: "main"},
					DirectUser: true,
				},
			},
			{
				Event: settle.ApplicabilityCorrection{
					ID:         "corr-reinc-main-task",
					At:         "2026-08-08",
					Type:       settle.ApplicabilityHereToo,
					Dimension:  settle.CorrectionDimensionPlace,
					Place:      &settle.Place{System: settle.SystemPersona, Space: "main", Task: "chats/persona-main-01"},
					DirectUser: true,
				},
			},
		}
		var audit WireApplicabilityAudit
		res := FoldEntriesForWire(e.ID, []*entry.Entry{e}, WireFoldOptions{
			Now:           now,
			HubReincluded: true,
			Reader:        testPerEntryWireReader(map[string][]settle.ClaimsCorrection{e.ID: cs}),
		}, &audit)
		if res.NoSend || res.Degraded || res.Where == nil {
			t.Fatalf("unexpected result: %+v", res)
		}
		if len(res.Where.Excluded) != 1 || res.Where.Excluded[0].Kind != settle.WirePlaceSpace || res.Where.Excluded[0].ID != "main" {
			t.Errorf("where.excluded = %+v, want [{kind:space id:main}]", res.Where.Excluded)
		}
		if len(res.Where.Reincluded) != 1 || res.Where.Reincluded[0].Kind != settle.WirePlaceTask || res.Where.Reincluded[0].ID != "chats/persona-main-01" {
			t.Errorf("where.reincluded = %+v, want [{kind:task id:chats/persona-main-01}]", res.Where.Reincluded)
		}
	})

	t.Run("exclude_all_then_reinclude_main_space_emits_space_main", func(t *testing.T) {
		e := synthWireEntry(
			"e-main-reincluded",
			"Spread fleece blankets over terrace seedlings before frost",
			entry.ScopeGlobal, "",
			[]entry.Evidence{{
				Source: entry.SrcAbout,
				Ref:    "about/orchard-03",
				Day:    "2026-08-01",
			}},
		)
		e.Origin = entry.SelfReport
		cs := []settle.ClaimsCorrection{
			{
				Event: settle.ApplicabilityCorrection{
					ID:         "corr-excl-all",
					At:         "2026-08-05",
					Type:       settle.ApplicabilityNotHere,
					Dimension:  settle.CorrectionDimensionPlace,
					All:        true,
					DirectUser: true,
				},
			},
			{
				Event: settle.ApplicabilityCorrection{
					ID:         "corr-reinc-main",
					At:         "2026-08-08",
					Type:       settle.ApplicabilityHereToo,
					Dimension:  settle.CorrectionDimensionPlace,
					Place:      &settle.Place{System: settle.SystemPersona, Space: "main"},
					DirectUser: true,
				},
			},
		}
		var audit WireApplicabilityAudit
		res := FoldEntriesForWire(e.ID, []*entry.Entry{e}, WireFoldOptions{
			Now:           now,
			HubReincluded: true,
			Reader:        testPerEntryWireReader(map[string][]settle.ClaimsCorrection{e.ID: cs}),
		}, &audit)
		if res.NoSend || res.Degraded || res.Where == nil {
			t.Fatalf("unexpected result: %+v", res)
		}
		if res.Where.Mode != settle.WireModeLimited {
			t.Errorf("where.mode = %q, want %q", res.Where.Mode, settle.WireModeLimited)
		}
		if len(res.Where.Places) != 1 || res.Where.Places[0].Kind != settle.WirePlaceSpace || res.Where.Places[0].ID != "main" {
			t.Errorf("where.places = %+v, want [{kind:space id:main}]", res.Where.Places)
		}
	})
}

// TestWireWhereExclusionSafetyAndViolationOmission pins the single wire-boundary
// where-issue disposal path, non-expressible exclusion omission, fold self-check
// violation omission (with non-blocking Inexact negative control), and invalid
// calendar end-date omission.
func TestWireWhereExclusionSafetyAndViolationOmission(t *testing.T) {
	ClearPagePoolCache()
	now := "2026-08-15"
	longProject := strings.Repeat("梨", 129)

	makeGlobal := func(id, text string) *entry.Entry {
		e := synthWireEntry(id, text, entry.ScopeGlobal, "", []entry.Evidence{{
			Source: entry.SrcAbout,
			Ref:    "about/" + id,
			Day:    "2026-08-01",
		}})
		e.Origin = entry.SelfReport
		return e
	}

	makeBadPlaceEntry := func(id, text string) *entry.Entry {
		return synthWireEntry(id, text, entry.ScopeProject, longProject, []entry.Evidence{{
			Source:    entry.SrcAgent,
			Ref:       "agent/" + id,
			Day:       "2026-08-10",
			Workspace: longProject,
			Space:     "botanical",
		}})
	}

	// 1. Bad node in Excluded (>128 runes, control char, blank/whitespace) -> whole-entry NoSend, ID only.
	t.Run("bad_excluded_node_omits_whole_entry_id_only", func(t *testing.T) {
		eOver128 := makeGlobal("e-excl-over128", "Stack split birch firewood along the stone garden wall")
		eCtrl := makeGlobal("e-excl-ctrl", "Sharpen pruning loppers on the whetstone before spring")
		eKeep := makeGlobal("e-excl-keep", "Store terracotta saucers upright in the potting shed")

		csMap := map[string][]settle.ClaimsCorrection{
			eOver128.ID: {{
				Event: settle.ApplicabilityCorrection{
					ID:         "corr-excl-129",
					At:         "2026-08-05",
					Type:       settle.ApplicabilityNotHere,
					Dimension:  settle.CorrectionDimensionPlace,
					Place:      &settle.Place{System: settle.SystemPersona, Project: longProject},
					DirectUser: true,
				},
			}},
			eCtrl.ID: {{
				Event: settle.ApplicabilityCorrection{
					ID:         "corr-excl-ctrl",
					At:         "2026-08-05",
					Type:       settle.ApplicabilityNotHere,
					Dimension:  settle.CorrectionDimensionPlace,
					Place:      &settle.Place{System: settle.SystemPersona, Project: "orchard\x07bed"},
					DirectUser: true,
				},
			}},
		}
		st := &store.State{Entries: map[string]*entry.Entry{
			eOver128.ID: eOver128,
			eCtrl.ID:    eCtrl,
			eKeep.ID:    eKeep,
		}}
		var pageAudit WireApplicabilityAudit
		res, _, err := HubPageWith(st, nil, nil, Params{
			Contribution:      "memory",
			Limit:             50,
			AsOfDay:           now,
			WireApplicability: true,
			WireReader:        testPerEntryWireReader(csMap),
			WireAudit:         &pageAudit,
		})
		if err != nil {
			t.Fatalf("HubPageWith: %v", err)
		}
		if len(res.Entries) != 1 || res.Entries[0].ID != eKeep.ID {
			t.Fatalf("expected only %s on page, got %+v", eKeep.ID, res.Entries)
		}
		if pageAudit.NoSend != 2 || pageAudit.Attached != 1 || pageAudit.DegradedEntries != 0 {
			t.Fatalf("pageAudit = %+v, want NoSend=2 Attached=1 DegradedEntries=0", pageAudit)
		}
		if pageAudit.NoSendReasons[WireNoSendExcludedWhereBounds] != 2 {
			t.Errorf("NoSendReasons = %+v, want %s=2", pageAudit.NoSendReasons, WireNoSendExcludedWhereBounds)
		}
		for _, wantID := range []string{eOver128.ID, eCtrl.ID} {
			if !strings.Contains(strings.Join(pageAudit.NoSendIDs, ","), wantID) {
				t.Errorf("NoSendIDs %v missing %s", pageAudit.NoSendIDs, wantID)
			}
		}
		rawAudit, _ := json.Marshal(pageAudit)
		for _, forbidden := range []string{"birch firewood", "pruning loppers"} {
			if strings.Contains(string(rawAudit), forbidden) {
				t.Fatalf("audit JSON must never include entry text (%q): %s", forbidden, string(rawAudit))
			}
		}

		// Boundary check for blank/NBSP-only node in Excluded directly via finalizeFoldedWire.
		var blankAudit WireApplicabilityAudit
		resBlank := finalizeFoldedWire("e-excl-blank", settle.ClaimsReading{}, nil, settle.WireApplicability{
			Where: settle.WireWhere{
				Mode:     settle.WireModeAny,
				Excluded: []settle.WirePlace{{Kind: settle.WirePlaceProject, ID: "  \u00a0  "}},
			},
			Who:  settle.WireWho{Mode: settle.WireModeUnstated},
			When: settle.WireWhen{Mode: settle.WireModeUnstated},
		}, WireFoldOptions{Now: now}, &blankAudit)
		if !resBlank.NoSend || resBlank.Where != nil || blankAudit.NoSend != 1 ||
			!reflect.DeepEqual(blankAudit.NoSendIDs, []string{"e-excl-blank"}) ||
			blankAudit.NoSendReasons[WireNoSendExcludedWhereBounds] != 1 {
			t.Fatalf("blank Excluded node must omit whole entry, got res=%+v audit=%+v", resBlank, blankAudit)
		}
	})

	// 2. Bad node in Places WITH non-empty Excluded -> whole-entry NoSend, ID only.
	t.Run("bad_places_with_excluded_omits_whole_entry", func(t *testing.T) {
		eBadWithExcl := makeBadPlaceEntry("e-places-bad-with-excl", "Oil brass hose fittings before winter storage")
		cs := []settle.ClaimsCorrection{{
			Event: settle.ApplicabilityCorrection{
				ID:         "corr-excl-sub",
				At:         "2026-08-11",
				Type:       settle.ApplicabilityNotHere,
				Dimension:  settle.CorrectionDimensionPlace,
				Place:      &settle.Place{System: settle.SystemPersona, Space: "botanical", Project: "north-plot"},
				DirectUser: true,
			},
		}}
		st := &store.State{
			Entries: map[string]*entry.Entry{eBadWithExcl.ID: eBadWithExcl},
			Exits:   &entry.Exits{Projects: []entry.KBProject{{ID: "north-plot", Name: "North Plot"}}},
		}
		var audit WireApplicabilityAudit
		res, _, err := HubPageWith(st, nil, nil, Params{
			Contribution:      "memory",
			Limit:             50,
			AsOfDay:           now,
			WireApplicability: true,
			WireReader:        testPerEntryWireReader(map[string][]settle.ClaimsCorrection{eBadWithExcl.ID: cs}),
			WireAudit:         &audit,
		})
		if err != nil {
			t.Fatalf("HubPageWith: %v", err)
		}
		if len(res.Entries) != 0 {
			t.Fatalf("bad Places with active Excluded must omit entry from page, got %+v", res.Entries)
		}
		if audit.NoSend != 1 || audit.DegradedEntries != 0 ||
			!reflect.DeepEqual(audit.NoSendIDs, []string{eBadWithExcl.ID}) ||
			audit.NoSendReasons[WireNoSendExcludedWhereBounds] != 1 {
			t.Fatalf("unexpected audit: %+v", audit)
		}
		rawAudit, _ := json.Marshal(audit)
		if strings.Contains(string(rawAudit), "brass hose fittings") {
			t.Fatalf("audit JSON must never include entry text: %s", string(rawAudit))
		}
	})

	// 3. System-mapping mismatch WITH non-empty Excluded -> whole-entry NoSend, ID only.
	t.Run("system_mapping_mismatch_with_excluded_omits_whole_entry", func(t *testing.T) {
		eMapExcl := makeGlobal("e-map-mismatch-excl", "Tie climbing rose canes to cedar trellises in October")
		cs := []settle.ClaimsCorrection{{
			Event: settle.ApplicabilityCorrection{
				ID:         "corr-excl-space",
				At:         "2026-08-05",
				Type:       settle.ApplicabilityNotHere,
				Dimension:  settle.CorrectionDimensionPlace,
				Place:      &settle.Place{System: settle.SystemPersona, Space: "botanical"},
				DirectUser: true,
			},
		}}
		st := &store.State{Entries: map[string]*entry.Entry{eMapExcl.ID: eMapExcl}}
		var audit WireApplicabilityAudit
		res, _, err := HubPageWith(st, nil, nil, Params{
			Contribution:      "memory",
			Limit:             50,
			AsOfDay:           now,
			WireApplicability: true,
			WireSystemID:      "other-hub-system",
			WireReader:        testPerEntryWireReader(map[string][]settle.ClaimsCorrection{eMapExcl.ID: cs}),
			WireAudit:         &audit,
		})
		if err != nil {
			t.Fatalf("HubPageWith: %v", err)
		}
		if len(res.Entries) != 0 {
			t.Fatalf("system mismatch with active Excluded must omit entry from page, got %+v", res.Entries)
		}
		if audit.NoSend != 1 || audit.SystemMappingMismatch != 1 || audit.DegradedEntries != 0 ||
			!reflect.DeepEqual(audit.NoSendIDs, []string{eMapExcl.ID}) ||
			audit.NoSendReasons[WireNoSendExcludedWhereBounds] != 1 {
			t.Fatalf("unexpected audit: %+v", audit)
		}
		rawAudit, _ := json.Marshal(audit)
		if strings.Contains(string(rawAudit), "climbing rose canes") {
			t.Fatalf("audit JSON must never include entry text: %s", string(rawAudit))
		}
	})

	// 4. Negative control: SAME bad node in Places with NO Excluded -> degrades to bare unstated and emits.
	t.Run("bad_places_without_excluded_degrades_and_emits", func(t *testing.T) {
		eBadNoExcl := makeBadPlaceEntry("e-places-bad-no-excl", "Flush rainwater catch basin after autumn leaves fall")
		st := &store.State{Entries: map[string]*entry.Entry{eBadNoExcl.ID: eBadNoExcl}}
		var audit WireApplicabilityAudit
		res, _, err := HubPageWith(st, nil, nil, Params{
			Contribution:      "memory",
			Limit:             50,
			AsOfDay:           now,
			WireApplicability: true,
			WireReader:        testReadyWireReader(),
			WireAudit:         &audit,
		})
		if err != nil {
			t.Fatalf("HubPageWith: %v", err)
		}
		if len(res.Entries) != 1 || res.Entries[0].ID != eBadNoExcl.ID {
			t.Fatalf("bad Places without exclusions must still emit, got %+v", res.Entries)
		}
		gotWhere, _ := json.Marshal(res.Entries[0].Where)
		if string(gotWhere) != `{"mode":"unstated"}` {
			t.Errorf("degraded where = %s, want {\"mode\":\"unstated\"}", string(gotWhere))
		}
		if audit.NoSend != 0 || audit.Attached != 1 || audit.DegradedEntries != 1 ||
			audit.DegradedReasons[WireDegradeInvalidProjectPlaceID] != 1 {
			t.Fatalf("unexpected audit: %+v", audit)
		}
	})

	// 5. Non-expressible exclusion drop (HubReincluded=false with reopened descendant) omits entry from HubPageWith.
	t.Run("exclusion_not_expressible_omits_whole_entry_on_page", func(t *testing.T) {
		eDrop := makeGlobal("e-excl-drop", "Turn compost bins every second Saturday morning")
		eClean := makeGlobal("e-excl-clean", "Sweep fallen petals from the brick courtyard path")
		csMap := map[string][]settle.ClaimsCorrection{
			eDrop.ID: {
				{
					Event: settle.ApplicabilityCorrection{
						ID:         "corr-drop-excl",
						At:         "2026-08-05",
						Type:       settle.ApplicabilityNotHere,
						Dimension:  settle.CorrectionDimensionPlace,
						Place:      &settle.Place{System: settle.SystemPersona, Space: "botanical"},
						DirectUser: true,
					},
				},
				{
					Event: settle.ApplicabilityCorrection{
						ID:         "corr-drop-reinc",
						At:         "2026-08-08",
						Type:       settle.ApplicabilityHereToo,
						Dimension:  settle.CorrectionDimensionPlace,
						Place:      &settle.Place{System: settle.SystemPersona, Space: "botanical", Project: "orchard-alpha"},
						DirectUser: true,
					},
				},
			},
		}
		st := &store.State{Entries: map[string]*entry.Entry{eDrop.ID: eDrop, eClean.ID: eClean}}
		var audit WireApplicabilityAudit
		res, _, err := HubPageWith(st, nil, nil, Params{
			Contribution:      "memory",
			Limit:             50,
			AsOfDay:           now,
			WireApplicability: true,
			WireHubReincluded: false,
			WireReader:        testPerEntryWireReader(csMap),
			WireAudit:         &audit,
		})
		if err != nil {
			t.Fatalf("HubPageWith: %v", err)
		}
		if len(res.Entries) != 1 || res.Entries[0].ID != eClean.ID {
			t.Fatalf("expected only %s on page, got %+v", eClean.ID, res.Entries)
		}
		if audit.NoSend != 1 || audit.Attached != 1 ||
			!reflect.DeepEqual(audit.NoSendIDs, []string{eDrop.ID}) ||
			audit.NoSendReasons[WireNoSendExclusionNotExpressible] != 1 ||
			audit.Inexact[settle.FoldInexactExclusionDrop] != 1 {
			t.Fatalf("unexpected audit: %+v", audit)
		}
	})

	// 6. Fold self-check violations omit whole entry per kind, while pure non-exclusion Inexact still emits.
	t.Run("fold_violations_omit_entry_and_pure_inexact_still_emits", func(t *testing.T) {
		var audit WireApplicabilityAudit
		for _, v := range []string{
			settle.FoldViolationNarrower,
			settle.FoldViolationOffLine,
			settle.FoldViolationReadingDirect,
			settle.FoldViolationCiteMismatch,
		} {
			id := "e-viol-" + v
			res := finalizeFoldedWire(id, settle.ClaimsReading{}, nil, settle.WireApplicability{
				Where:      settle.WireWhere{Mode: settle.WireModeAny},
				Who:        settle.WireWho{Mode: settle.WireModeUnstated},
				When:       settle.WireWhen{Mode: settle.WireModeUnstated},
				Violations: []string{v},
			}, WireFoldOptions{Now: now}, &audit)
			if !res.NoSend || res.Where != nil || res.Who != nil || res.When != nil {
				t.Fatalf("violation %s must omit whole entry, got %+v", v, res)
			}
			if audit.Violations[v] != 1 || audit.NoSendReasons[v] != 1 {
				t.Errorf("violation %s not counted in Violations/NoSendReasons: %+v", v, audit)
			}
		}
		if audit.NoSend != 4 || audit.Attached != 0 || len(audit.NoSendIDs) != 4 {
			t.Fatalf("violation audit summary mismatch: %+v", audit)
		}

		// Negative control: pure non-exclusion Inexact (including distinct cite_node_without_space
		// and same_name_project_in_two_spaces) still emits and counts each reason separately.
		resInexact := finalizeFoldedWire("e-inexact-ok", settle.ClaimsReading{}, nil, settle.WireApplicability{
			Where:   settle.WireWhere{Mode: settle.WireModeLimited, Places: []settle.WirePlace{{Kind: settle.WirePlaceSystem, ID: "legacy-platform"}}},
			Who:     settle.WireWho{Mode: settle.WireModeUnstated},
			When:    settle.WireWhen{Mode: settle.WireModeUnstated},
			Inexact: []string{settle.FoldInexactExternalInner, settle.FoldInexactWider, settle.FoldInexactCiteNodeWithoutSpace, settle.FoldInexactSameNameProject},
		}, WireFoldOptions{Now: now}, &audit)
		if resInexact.NoSend || resInexact.Where == nil {
			t.Fatalf("pure non-exclusion Inexact must still emit, got %+v", resInexact)
		}
		if audit.Attached != 1 || audit.NoSend != 4 ||
			audit.Inexact[settle.FoldInexactExternalInner] != 1 ||
			audit.Inexact[settle.FoldInexactWider] != 1 ||
			audit.Inexact[settle.FoldInexactCiteNodeWithoutSpace] != 1 ||
			audit.Inexact[settle.FoldInexactSameNameProject] != 1 {
			t.Fatalf("unexpected audit after inexact control: %+v", audit)
		}
	})

	// 7. Invalid calendar end date omits whole entry rather than widening time window.
	t.Run("invalid_calendar_end_date_omits_without_widening", func(t *testing.T) {
		var audit WireApplicabilityAudit
		res := finalizeFoldedWire("e-bad-end-date", settle.ClaimsReading{}, nil, settle.WireApplicability{
			Where: settle.WireWhere{Mode: settle.WireModeAny},
			Who:   settle.WireWho{Mode: settle.WireModeUnstated},
			When:  settle.WireWhen{Mode: settle.WireModeLimited, End: &settle.WireWhenEnd{Date: "2026-02-30"}},
		}, WireFoldOptions{Now: now}, &audit)
		if !res.NoSend || res.Where != nil || res.When != nil {
			t.Fatalf("malformed end date must omit whole entry, got %+v", res)
		}
		if audit.NoSend != 1 || !reflect.DeepEqual(audit.NoSendIDs, []string{"e-bad-end-date"}) ||
			audit.NoSendReasons[WireNoSendEndDateInvalid] != 1 {
			t.Fatalf("unexpected audit for invalid end date: %+v", audit)
		}
	})

	// 8. User-grade actor exclusion (actor_exclusion_not_expressible) routes through
	// the single resolveWireWhereIssue disposal function and omits the whole entry
	// (ID only, never text); reading-grade actor exclusion still emits and counts in Inexact.
	t.Run("actor_exclusion_not_expressible_omits_whole_entry_and_reading_grade_emits", func(t *testing.T) {
		eUserActor := makeGlobal("e-actor-user-excl", "Store brass watering nozzles inside the wooden cabinet")
		eReadingActor := makeGlobal("e-actor-reading-excl", "Sweep dried thyme stems off the potting table")
		csMap := map[string][]settle.ClaimsCorrection{
			eUserActor.ID: {{
				Event: settle.ApplicabilityCorrection{
					ID:         "corr-actor-user",
					At:         "2026-08-05",
					Type:       settle.ApplicabilityNotHere,
					Dimension:  settle.CorrectionDimensionActor,
					Actor:      settle.ActorBackground,
					DirectUser: true,
				},
			}},
			eReadingActor.ID: {{
				Event: settle.ApplicabilityCorrection{
					ID:        "corr-actor-reading",
					At:        "2026-08-05",
					Type:      settle.ApplicabilityNotHere,
					Dimension: settle.CorrectionDimensionActor,
					Actor:     settle.ActorBackground,
				},
				Reading: true,
			}},
		}
		st := &store.State{Entries: map[string]*entry.Entry{
			eUserActor.ID:    eUserActor,
			eReadingActor.ID: eReadingActor,
		}}
		var audit WireApplicabilityAudit
		res, _, err := HubPageWith(st, nil, nil, Params{
			Contribution:      "memory",
			Limit:             50,
			AsOfDay:           now,
			WireApplicability: true,
			WireHubReincluded: true,
			WireReader:        testPerEntryWireReader(csMap),
			WireAudit:         &audit,
		})
		if err != nil {
			t.Fatalf("HubPageWith actor exclusion: %v", err)
		}
		if len(res.Entries) != 1 || res.Entries[0].ID != eReadingActor.ID {
			t.Fatalf("expected only reading-grade entry %s on page, got %+v", eReadingActor.ID, res.Entries)
		}
		if audit.NoSend != 1 || audit.Attached != 1 ||
			!reflect.DeepEqual(audit.NoSendIDs, []string{eUserActor.ID}) ||
			audit.NoSendReasons[WireNoSendActorExclusionNotExpressible] != 1 ||
			audit.Inexact[settle.FoldInexactActorExclusion] != 1 ||
			audit.Inexact[settle.FoldInexactReadingActor] != 1 {
			t.Fatalf("unexpected actor exclusion audit: %+v", audit)
		}
		rawAudit, _ := json.Marshal(audit)
		if strings.Contains(string(rawAudit), "brass watering nozzles") {
			t.Fatalf("audit JSON must never include omitted entry text: %s", string(rawAudit))
		}
	})

	// 9. Portrait dimension backing slice is NOT allocated when wireBacking is false.
	t.Run("portrait_dim_backing_gated_behind_wire_backing", func(t *testing.T) {
		pv := []*entry.PortraitExportView{{
			GeneratedAt: "2026-08-14T10:00:00Z",
			Claims: []entry.PortraitExportClaim{{
				ID:          "pc-gate-01",
				Dimension:   entry.PortraitDimThinkingDecision,
				Text:        "Checks cellar humidity before stacking crates",
				Status:      entry.PortraitStatusConfirmed,
				EvidenceIDs: []string{"e-backing-1"},
				UpdatedAt:   "2026-08-10",
			}},
		}}
		offItems := portraitPoolItemsWithUnified(&store.State{}, pv, nil, map[string]bool{}, false, exitline.Options{}, false)
		onItems := portraitPoolItemsWithUnified(&store.State{}, pv, nil, map[string]bool{}, false, exitline.Options{}, true)
		findDim := func(items []item) (item, bool) {
			for _, it := range items {
				if strings.HasPrefix(it.id(), "portrait:dim:"+entry.PortraitDimThinkingDecision+":") {
					return it, true
				}
			}
			return item{}, false
		}
		offDim, ok := findDim(offItems)
		if !ok || offDim.backingIDs != nil {
			t.Fatalf("wireBacking=false must leave portrait dim backingIDs nil, got ok=%v backing=%v", ok, offDim.backingIDs)
		}
		onDim, ok := findDim(onItems)
		if !ok || !reflect.DeepEqual(onDim.backingIDs, []string{"e-backing-1"}) {
			t.Fatalf("wireBacking=true must populate portrait dim backingIDs, got ok=%v backing=%v", ok, onDim.backingIDs)
		}
	})
}

// TestWireReaderReadinessAndSnapshotDeduplicatedAudit verifies that:
//   - the shared reader (exitline.ReadingFromEntriesResolved) keeps
//     FoldEntriesForWire inert without attaching triples and leaves ClaimsSource
//     callbacks unread when claims_read is off/shadow (PerEntryCorrections=false),
//     and activates wire folding when claims_read is on with CorrectionsLoaded=true;
//   - FoldResolvedReadingForWire directly accepts exitline.ResolvedReading, staying
//     inert when PerEntryCorrections=false, emitting exclusions when true, and
//     omitting whole entries when 33 user exclusions exceed the Hub limit;
//   - multi-page HubPageWith reads on one snapshot evaluate each pool item once
//     (never accumulating across pages or requests) and replace counts cleanly on
//     a new snapshot.
func TestWireReaderReadinessAndSnapshotDeduplicatedAudit(t *testing.T) {
	ClearPagePoolCache()
	now := "2026-08-15"

	e0 := synthWireEntry("e-read-0", "Label dormant fig cuttings in sand trays", entry.ScopeProject, "orchard-alpha", []entry.Evidence{{
		Source: entry.SrcAgent, Ref: "agent/orchard-alpha-0", Day: "2026-08-10", Workspace: "orchard-alpha", Space: "botanical",
	}})
	// When claims_read is off or shadow (or CorrectionsLoaded is false),
	// ReadingFromEntriesResolved leaves ClaimsSource callbacks unread, clears
	// base.Corrections, and returns PerEntryCorrections=false, Corrections=nil.
	for _, mode := range []string{exitline.ClaimsReadOff, exitline.ClaimsReadShadow} {
		lookupCalled := false
		groupCalled := false
		inactiveSrc := &exitline.ClaimsSource{
			Mode:              mode,
			Lookup:            func(string) *entry.Entry { lookupCalled = true; return nil },
			CorrectionsLoaded: true,
			GroupOf:           func(id string) string { groupCalled = true; return id },
			MainSpaceNames:    []string{"main"},
			TodoClosed:        map[string]string{"todo-1": "2026-08-01"},
		}
		rrInactive := exitline.ReadingFromEntriesResolved(inactiveSrc, e0.ID, []*entry.Entry{e0}, settle.ClaimsContext{
			Corrections: []settle.ClaimsCorrection{{Event: settle.ApplicabilityCorrection{ID: "ignored", DirectUser: true}}},
		})
		if rrInactive.PerEntryCorrections || len(rrInactive.Corrections) != 0 {
			t.Fatalf("mode %s: ReadingFromEntriesResolved must return PerEntryCorrections=false and nil Corrections, got %+v", mode, rrInactive)
		}
		if lookupCalled || groupCalled {
			t.Fatalf("mode %s: ReadingFromEntriesResolved must not read ClaimsSource callbacks (lookup=%v group=%v)", mode, lookupCalled, groupCalled)
		}
		var inertAudit WireApplicabilityAudit
		resInert := FoldEntriesForWire(e0.ID, []*entry.Entry{e0}, WireFoldOptions{Now: now, Source: inactiveSrc}, &inertAudit)
		if resInert.NoSend || resInert.Where != nil || resInert.Who != nil || resInert.When != nil {
			t.Fatalf("mode %s: default nil reader (PerEntryCorrections=false) must stay inert, got %+v", mode, resInert)
		}
		if !inertAudit.InactiveNoCorrections || inertAudit.SkippedNoCorrections != 1 || inertAudit.Evaluated != 0 {
			t.Fatalf("mode %s: unexpected inert audit: %+v", mode, inertAudit)
		}
	}

	// When claims_read is on and CorrectionsLoaded is true, ReadingFromEntriesResolved
	// reports PerEntryCorrections=true and activates FoldEntriesForWire.
	activeSrc := &exitline.ClaimsSource{
		Mode:              exitline.ClaimsReadOn,
		CorrectionsLoaded: true,
		MainSpaceNames:    []string{"main"},
	}
	var activeAudit WireApplicabilityAudit
	resActive := FoldEntriesForWire(e0.ID, []*entry.Entry{e0}, WireFoldOptions{Now: now, Source: activeSrc}, &activeAudit)
	if resActive.NoSend || resActive.Where == nil || resActive.Who == nil || resActive.When == nil {
		t.Fatalf("claims_read=on with CorrectionsLoaded=true must emit wire triple, got %+v", resActive)
	}
	if activeAudit.InactiveNoCorrections || activeAudit.Evaluated != 1 || activeAudit.Attached != 1 {
		t.Fatalf("unexpected active audit: %+v", activeAudit)
	}

	// Direct FoldResolvedReadingForWire contract with constructed ResolvedReading values.
	eGlobal := synthWireEntry("e-resolved-global", "Store spare glass cloches on the west bench", entry.ScopeGlobal, "", []entry.Evidence{{
		Source: entry.SrcAbout, Ref: "about/orchard-cloche", Day: "2026-08-01",
	}})
	eGlobal.Origin = entry.SelfReport

	// (a) PerEntryCorrections=false stays inert.
	var directOffAudit WireApplicabilityAudit
	resDirectOff := FoldResolvedReadingForWire(eGlobal.ID, exitline.ResolvedReading{
		Reading:             exitline.ReadingFromEntries(eGlobal.ID, []*entry.Entry{eGlobal}, settle.ClaimsContext{ID: eGlobal.ID}),
		PerEntryCorrections: false,
	}, WireFoldOptions{Now: now}, &directOffAudit)
	if resDirectOff.NoSend || resDirectOff.Where != nil || !directOffAudit.InactiveNoCorrections || directOffAudit.SkippedNoCorrections != 1 {
		t.Fatalf("FoldResolvedReadingForWire(PerEntryCorrections=false) must stay inert, got res=%+v audit=%+v", resDirectOff, directOffAudit)
	}

	// (b) PerEntryCorrections=true with exclusion emits exclusion on the wire.
	oneExcl := []settle.ClaimsCorrection{{
		Event: settle.ApplicabilityCorrection{
			ID:         "corr-resolved-excl",
			At:         "2026-08-05",
			Type:       settle.ApplicabilityNotHere,
			Dimension:  settle.CorrectionDimensionPlace,
			Place:      &settle.Place{System: settle.SystemPersona, Space: "botanical"},
			DirectUser: true,
		},
	}}
	var directOnAudit WireApplicabilityAudit
	resDirectOn := FoldResolvedReadingForWire(eGlobal.ID, exitline.ResolvedReading{
		Reading:             exitline.ReadingFromEntries(eGlobal.ID, []*entry.Entry{eGlobal}, settle.ClaimsContext{ID: eGlobal.ID, Corrections: oneExcl}),
		Corrections:         oneExcl,
		PerEntryCorrections: true,
	}, WireFoldOptions{Now: now}, &directOnAudit)
	if resDirectOn.NoSend || resDirectOn.Where == nil || len(resDirectOn.Where.Excluded) != 1 || resDirectOn.Where.Excluded[0].ID != "botanical" {
		t.Fatalf("FoldResolvedReadingForWire(PerEntryCorrections=true) must emit exclusion, got res=%+v", resDirectOn)
	}
	if directOnAudit.Evaluated != 1 || directOnAudit.Attached != 1 || directOnAudit.NoSend != 0 {
		t.Fatalf("unexpected directOnAudit: %+v", directOnAudit)
	}

	// (c) PerEntryCorrections=true with 33 user exclusions omits whole entry and records ID only.
	over32 := make([]settle.ClaimsCorrection, 0, 33)
	for i := 0; i < 33; i++ {
		over32 = append(over32, settle.ClaimsCorrection{
			Event: settle.ApplicabilityCorrection{
				ID:         fmt.Sprintf("corr-rr-over32-%02d", i),
				At:         "2026-08-05",
				Type:       settle.ApplicabilityNotHere,
				Dimension:  settle.CorrectionDimensionPlace,
				Place:      &settle.Place{System: settle.SystemPersona, Project: fmt.Sprintf("bed-%02d", i)},
				DirectUser: true,
			},
		})
	}
	var directOver32Audit WireApplicabilityAudit
	resDirectOver32 := FoldResolvedReadingForWire(eGlobal.ID, exitline.ResolvedReading{
		Reading:             exitline.ReadingFromEntries(eGlobal.ID, []*entry.Entry{eGlobal}, settle.ClaimsContext{ID: eGlobal.ID, Corrections: over32}),
		Corrections:         over32,
		PerEntryCorrections: true,
	}, WireFoldOptions{Now: now}, &directOver32Audit)
	if !resDirectOver32.NoSend || resDirectOver32.Where != nil ||
		directOver32Audit.NoSend != 1 || directOver32Audit.UserExclusionsOver32 != 1 ||
		!reflect.DeepEqual(directOver32Audit.NoSendIDs, []string{eGlobal.ID}) {
		t.Fatalf("FoldResolvedReadingForWire(33 exclusions) must omit whole entry, got res=%+v audit=%+v", resDirectOver32, directOver32Audit)
	}

	makeState := func(n int) *store.State {
		m := make(map[string]*entry.Entry, n)
		for i := 0; i < n; i++ {
			id := fmt.Sprintf("e-snap-%02d", i)
			m[id] = synthWireEntry(id, fmt.Sprintf("Inspect berry trellis wire %d", i), entry.ScopeProject, "orchard-alpha", []entry.Evidence{{
				Source: entry.SrcAgent, Ref: fmt.Sprintf("agent/orchard-alpha-%02d", i), Day: "2026-08-10", Workspace: "orchard-alpha", Space: "botanical",
			}})
		}
		return &store.State{
			Entries: m,
			Exits:   &entry.Exits{Projects: []entry.KBProject{{ID: "orchard-alpha", Name: "Orchard Alpha"}}},
		}
	}

	// Snapshot 1 (6 entries): read across 3 pages of Limit=2 -> every page reports deduplicated Evaluated=6.
	st1 := makeState(6)
	after := ""
	pages := 0
	for {
		res, counts, err := HubPageWith(st1, nil, nil, Params{
			Contribution:      "memory",
			Limit:             2,
			After:             after,
			AsOfDay:           now,
			WireApplicability: true,
			WireReader:        testReadyWireReader(),
			WireReaderKey:     "snap-dedupe",
		})
		if err != nil {
			t.Fatalf("page %d: %v", pages, err)
		}
		pages++
		if counts.WireAudit == nil || counts.WireAudit.Evaluated != 6 || counts.WireAudit.Attached != 6 {
			t.Fatalf("page %d audit = %+v, want snapshot-dedup Evaluated=6 Attached=6", pages, counts.WireAudit)
		}
		if !res.HasMore {
			break
		}
		after = res.After
	}
	if pages != 3 {
		t.Fatalf("pages = %d, want 3", pages)
	}

	// Snapshot 2 (4 entries): counts replace cleanly to Evaluated=4 (never 6+4=10).
	st2 := makeState(4)
	_, counts2, err := HubPageWith(st2, nil, nil, Params{
		Contribution:      "memory",
		Limit:             2,
		AsOfDay:           now,
		WireApplicability: true,
		WireReader:        testReadyWireReader(),
		WireReaderKey:     "snap-dedupe",
	})
	if err != nil {
		t.Fatalf("snapshot 2: %v", err)
	}
	if counts2.WireAudit == nil || counts2.WireAudit.Evaluated != 4 || counts2.WireAudit.Attached != 4 {
		t.Fatalf("snapshot 2 audit = %+v, want Evaluated=4 Attached=4", counts2.WireAudit)
	}
}

// TestWireApplicabilityHardcodedLiteralBaseline pins a representative 3-entry
// synthetic page (plain fact, deadline entry, project-scoped rule) against a
// hand-written legacy wire JSON literal so off-mode and inert-reader outputs are
// verified against a fixed baseline rather than only against each other.
func TestWireApplicabilityHardcodedLiteralBaseline(t *testing.T) {
	ClearPagePoolCache()
	now := "2026-08-15"

	ePlain := &entry.Entry{
		ID:     "e-base-01",
		Facet:  entry.World,
		Type:   "fact",
		Text:   "Keep cedar watering cans under the north shed bench",
		Status: entry.Stable,
		Count:  1,
		First:  "2026-08-01",
		Last:   "2026-08-10",
		Evidence: []entry.Evidence{{
			Source:    entry.SrcAgent,
			Ref:       "agent/shed-01",
			Day:       "2026-08-10",
			Workspace: "orchard-alpha",
			Space:     "botanical",
		}},
	}
	eDeadline := &entry.Entry{
		ID:     "e-base-02",
		Facet:  entry.World,
		Type:   "fact",
		Text:   "Cover tender plum grafts with straw before autumn frost",
		Status: entry.Stable,
		Count:  1,
		First:  "2026-08-01",
		Last:   "2026-08-11",
		Vt:     &entry.ValidTime{F: "2026-08-01", T: "2026-10-01"},
		Evidence: []entry.Evidence{{
			Source:    entry.SrcAgent,
			Ref:       "agent/shed-02",
			Day:       "2026-08-11",
			Workspace: "orchard-alpha",
			Space:     "botanical",
		}},
	}
	eProject := &entry.Entry{
		ID:     "e-base-03",
		Facet:  entry.Workflow,
		Text:   "Check drip valves along south orchard terrace before sunrise",
		Status: entry.Stable,
		Count:  1,
		First:  "2026-08-01",
		Last:   "2026-08-12",
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "orchard-alpha"}},
		Evidence: []entry.Evidence{{
			Source:    entry.SrcAgent,
			Ref:       "agent/orchard-alpha-03",
			Day:       "2026-08-12",
			Workspace: "orchard-alpha",
			Space:     "botanical",
		}},
	}
	st := &store.State{
		Entries: map[string]*entry.Entry{
			ePlain.ID:    ePlain,
			eDeadline.ID: eDeadline,
			eProject.ID:  eProject,
		},
		Exits: &entry.Exits{Projects: []entry.KBProject{{ID: "orchard-alpha", Name: "Orchard Alpha"}}},
	}

	const wantBaselineJSON = `{"entries":[` +
		`{"id":"e-base-03","text":"Check drip valves along south orchard terrace before sunrise","facet":"workflow","status":"active","rank":750,"subjects":["orchard-alpha","scope:project:orchard-alpha","track:work"]},` +
		`{"id":"e-base-02","text":"Cover tender plum grafts with straw before autumn frost","facet":"world","status":"active","rank":234,"subjects":["track:work"]},` +
		`{"id":"e-base-01","text":"Keep cedar watering cans under the north shed bench","facet":"world","status":"active","rank":234,"subjects":["track:work"]}` +
		`],"tagged":true,"has_more":false}`

	populatedPlaceIdx := BuildWirePlaceIndex(
		[]entry.KBProject{{ID: "orchard-alpha", Name: "Orchard Alpha"}},
		map[string][]string{"orchard-alpha": {"/work/orchard-alpha"}},
		map[string]WireSessionPlace{"sess-01": {Found: true, LogicalID: "conv-root-01", Space: "botanical", Project: "orchard-alpha"}},
		map[string]WireConversationPlace{"conv-01": {Space: "botanical", Project: "orchard-alpha"}},
	)

	// Switch-off (with or without a populated WirePlaceIndex) and switch-on with
	// the default non-correction reader must match the hardcoded literal byte-for-byte.
	for _, tc := range []struct {
		name   string
		params Params
	}{
		{
			name:   "switch_off",
			params: Params{Contribution: "memory", Limit: 50, AsOfDay: now, WireApplicability: false},
		},
		{
			name:   "switch_off_with_populated_place_index",
			params: Params{Contribution: "memory", Limit: 50, AsOfDay: now, WireApplicability: false, WirePlaceIndex: populatedPlaceIdx},
		},
		{
			name:   "switch_on_default_reader_without_corrections",
			params: Params{Contribution: "memory", Limit: 50, AsOfDay: now, WireApplicability: true, WireHubReincluded: true, WirePlaceIndex: populatedPlaceIdx},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, _, err := HubPageWith(st, nil, nil, tc.params)
			if err != nil {
				t.Fatalf("HubPageWith: %v", err)
			}
			gotRaw, err := json.Marshal(res)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if string(gotRaw) != wantBaselineJSON {
				t.Fatalf("baseline JSON mismatch:\n got=%s\nwant=%s", string(gotRaw), wantBaselineJSON)
			}
		})
	}

	// Positive control: with a ready per-entry reader, triples attach (including inclusive end date 2026-09-30).
	resOn, _, err := HubPageWith(st, nil, nil, Params{
		Contribution:      "memory",
		Limit:             50,
		AsOfDay:           now,
		WireApplicability: true,
		WireHubReincluded: true,
		WireReader:        testReadyWireReader(),
		WireReaderKey:     "baseline-ready",
	})
	if err != nil {
		t.Fatalf("HubPageWith ready: %v", err)
	}
	byID := map[string]Entry{}
	for _, ent := range resOn.Entries {
		byID[ent.ID] = ent
	}
	if ent := byID["e-base-03"]; ent.Where == nil || ent.Where.Mode != settle.WireModeLimited || len(ent.Where.Places) != 1 || ent.Where.Places[0].ID != "orchard-alpha" {
		t.Errorf("e-base-03 where = %+v, want limited project:orchard-alpha", ent.Where)
	}
	if ent := byID["e-base-02"]; ent.When == nil || ent.When.End == nil || ent.When.End.Date != "2026-09-30" {
		t.Errorf("e-base-02 when = %+v, want inclusive end 2026-09-30", ent.When)
	}
	if ent := byID["e-base-01"]; ent.Where == nil || ent.Where.Mode != settle.WireModeUnstated {
		t.Errorf("e-base-01 where = %+v, want unstated", ent.Where)
	}
}

// TestWireFoldChecksAllPartialExclusionDimensions verifies that wire folding
// inspects every user-grade partial exclusion dimension rather than stopping at
// the first enforceable dimension: when an entry has BOTH an enforceable user
// where-exclusion AND a user-grade when bound that degrades at the Hub boundary
// (to-do ref > 128 runes), the whole entry MUST be omitted with the when reason.
func TestWireFoldChecksAllPartialExclusionDimensions(t *testing.T) {
	longTodo := "todo-" + strings.Repeat("x", 125) // 130 runes > wireWhenRefMax (128)
	ev := []entry.Evidence{{
		Source: entry.SrcAssistant, Ref: "chats/synth-multi-dim", Day: "2026-12-01",
		SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
		Role: "user", Who: entry.WhoSelf,
	}}
	c := entry.NewClaims()
	obs, err := entry.NewClaimObs(
		entry.ClaimKey{
			Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}},
			Ss: entry.ClaimStated,
			D:  true,
			T:  &entry.ClaimTime{Todo: longTodo},
		},
		"", "", "chats/synth-multi-dim", "2026-12-01", false,
		[]entry.ClaimCoord{{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
	)
	if err != nil {
		t.Fatalf("NewClaimObs: %v", err)
	}
	if _, err := c.Observe(obs); err != nil {
		t.Fatalf("Observe: %v", err)
	}
	c.SetSeen(ev)

	corrs := []settle.ClaimsCorrection{{
		Event: settle.ApplicabilityCorrection{
			ID: "u-multi-where", At: "2026-12-02T00:00:00Z", Type: settle.ApplicabilityNotHere,
			Dimension: settle.CorrectionDimensionPlace, DirectUser: true,
			Place: &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
		},
	}}
	r := settle.ReadClaims(c, settle.ClaimsContext{
		ID:            "synth-multi-dim",
		KnownProjects: []string{"project-compost"},
		Corrections:   corrs,
	})
	var audit WireApplicabilityAudit
	res := FoldResolvedReadingForWire("synth-multi-dim", exitline.ResolvedReading{
		Reading:             r,
		Corrections:         corrs,
		PerEntryCorrections: true,
	}, WireFoldOptions{Now: "2026-12-05"}, &audit)
	if !res.NoSend {
		t.Fatalf("expected NoSend=true when second user-grade dimension (when) degrades, got NoSend=false where=%+v when=%+v", res.Where, res.When)
	}
	if audit.NoSend != 1 || audit.NoSendReasons[settle.UserPartialExclusionWhen] != 1 || !slices.Contains(audit.NoSendIDs, "synth-multi-dim") {
		t.Fatalf("audit = %+v, want NoSend=1 with reason %q and ID synth-multi-dim", audit, settle.UserPartialExclusionWhen)
	}
}

// TestWireDifferingDeadlinesClauseNeverTruncatesAndOmitsOnOverflow verifies:
//   - when body + deadlines clause exceeds MaxText, the body is shortened while
//     the condition clause remains 100% intact within MaxText;
//   - when the condition clause itself cannot fit within MaxText for user-grade
//     differing deadlines, the entry is omitted whole (NoSend=true) with reason
//     "deadlines_clause_over_max_text" rather than emitting the widest window bare.
func TestWireDifferingDeadlinesClauseNeverTruncatesAndOmitsOnOverflow(t *testing.T) {
	ClearPagePoolCache()
	const asOf = "2026-12-05"

	// Subcase A: 4085-rune body + 2 differing direct deadlines -> body shortened,
	// full condition clause preserved intact, total <= MaxText (4096 runes).
	evLong := []entry.Evidence{
		{Source: entry.SrcAssistant, Ref: "chats/synth-dl-a1", Day: "2026-12-01", Workspace: "project-compost", SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf},
		{Source: entry.SrcAssistant, Ref: "chats/synth-dl-a2", Day: "2026-12-02", Workspace: "project-garden", SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf},
	}
	cLong := entry.NewClaims()
	for _, spec := range []struct {
		proj string
		end  string
		unit string
		day  string
	}{
		{"project-compost", "2026-12-10", "chats/synth-dl-a1", "2026-12-01"},
		{"project-garden", "2026-12-25", "chats/synth-dl-a2", "2026-12-02"},
	} {
		o, err := entry.NewClaimObs(
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: spec.proj}}, Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: spec.end}},
			"", "", spec.unit, spec.day, false,
			[]entry.ClaimCoord{{S: entry.SrcAssistant, RK: "chats", Ws: spec.proj, Cls: string(entry.SessionDirectHuman), Ro: "user"}},
		)
		if err != nil {
			t.Fatalf("NewClaimObs long: %v", err)
		}
		if _, err := cLong.Observe(o); err != nil {
			t.Fatalf("Observe long: %v", err)
		}
	}
	cLong.SetSeen(evLong)
	eLong := &entry.Entry{
		ID: "synth-dl-long", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
		Text: strings.Repeat("a", 4085), Count: 3, First: "2026-12-01", Last: "2026-12-02",
		Evidence: evLong, Claims: cLong,
	}
	stLong := &store.State{Entries: map[string]*entry.Entry{eLong.ID: eLong}}
	srcLong := &exitline.ClaimsSource{
		Mode:              exitline.ClaimsReadOn,
		CorrectionsLoaded: true,
		KnownProjects:     []string{"project-compost", "project-garden"},
	}
	resLong, _, err := HubPageWith(stLong, nil, nil, Params{
		Contribution:      "memory",
		Limit:             50,
		ResidentBytes:     4096,
		AsOfDay:           asOf,
		ClaimsSource:      srcLong,
		WireApplicability: true,
		WireSource:        srcLong,
		WireBase:          WireReadingBase{KnownProjects: []string{"project-compost", "project-garden"}},
	})
	if err != nil {
		t.Fatalf("HubPageWith long: %v", err)
	}
	const wantClause = "（适用：project-compost：截至2026-12-10前）"
	var gotLong *Entry
	for i := range resLong.Entries {
		if resLong.Entries[i].ID == eLong.ID {
			gotLong = &resLong.Entries[i]
			break
		}
	}
	if gotLong == nil {
		t.Fatalf("expected synth-dl-long to emit with shortened body + intact clause, entries=%+v", resLong.Entries)
	}
	if n := utf8.RuneCountInString(gotLong.Text); n > MaxText {
		t.Fatalf("synth-dl-long text rune len = %d > MaxText (%d)", n, MaxText)
	}
	if !strings.HasSuffix(gotLong.Text, wantClause) {
		t.Fatalf("synth-dl-long text missing intact suffix %q (tail=%q)", wantClause, gotLong.Text[max(0, len(gotLong.Text)-96):])
	}

	// Subcase B: 31 direct project deadlines (120-char valid project slugs <= 128)
	// plus 1 open project (total 32 <= wirePlacesMax) so the condition clause
	// itself exceeds MaxText (4096 runes). MUST omit whole (NoSend=true) with
	// dedicated reason "deadlines_clause_over_max_text".
	var evOver []entry.Evidence
	var knownOver []string
	cOver := entry.NewClaims()
	for i := 1; i <= 31; i++ {
		proj := fmt.Sprintf("project-dl-%02d-%s", i, strings.Repeat("p", 106)) // 120 chars <= 128
		knownOver = append(knownOver, proj)
		unit := fmt.Sprintf("chats/synth-dl-o-%02d", i)
		evOver = append(evOver, entry.Evidence{
			Source: entry.SrcAssistant, Ref: unit, Day: "2026-12-01",
			Workspace: proj, SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf,
		})
		o, err := entry.NewClaimObs(
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: proj}}, Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-10"}},
			"", "", unit, "2026-12-01", false,
			[]entry.ClaimCoord{{S: entry.SrcAssistant, RK: "chats", Ws: proj, Cls: string(entry.SessionDirectHuman), Ro: "user"}},
		)
		if err != nil {
			t.Fatalf("NewClaimObs over %d: %v", i, err)
		}
		if _, err := cOver.Observe(o); err != nil {
			t.Fatalf("Observe over %d: %v", i, err)
		}
	}
	knownOver = append(knownOver, "project-dl-wide")
	evOver = append(evOver, entry.Evidence{
		Source: entry.SrcAssistant, Ref: "chats/synth-dl-o-wide", Day: "2026-12-02",
		Workspace: "project-dl-wide", SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf,
	})
	oWide, err := entry.NewClaimObs(
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-dl-wide"}}, Ss: entry.ClaimStated, D: true},
		"", "", "chats/synth-dl-o-wide", "2026-12-02", false,
		[]entry.ClaimCoord{{S: entry.SrcAssistant, RK: "chats", Ws: "project-dl-wide", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
	)
	if err != nil {
		t.Fatalf("NewClaimObs wide: %v", err)
	}
	if _, err := cOver.Observe(oWide); err != nil {
		t.Fatalf("Observe wide: %v", err)
	}
	cOver.SetSeen(evOver)

	rOver := settle.ReadClaims(cOver, settle.ClaimsContext{ID: "synth-dl-over", KnownProjects: knownOver})
	var overAudit WireApplicabilityAudit
	foldRes := FoldResolvedReadingForWire("synth-dl-over", exitline.ResolvedReading{
		Reading:             rOver,
		PerEntryCorrections: true,
	}, WireFoldOptions{Now: asOf}, &overAudit)
	if !foldRes.NoSend {
		t.Fatalf("expected NoSend=true when user-grade deadlines clause exceeds MaxText, got NoSend=false deadlines=%d", len(foldRes.Raw.Deadlines))
	}
	if overAudit.NoSend != 1 || overAudit.NoSendReasons["deadlines_clause_over_max_text"] != 1 || !slices.Contains(overAudit.NoSendIDs, "synth-dl-over") {
		t.Fatalf("overflow audit = %+v, want NoSend=1 with reason deadlines_clause_over_max_text and ID synth-dl-over", overAudit)
	}

	eOver := &entry.Entry{
		ID: "synth-dl-over", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
		Text: "Synthetic overflow deadlines rule.", Count: 3, First: "2026-12-01", Last: "2026-12-02",
		Evidence: evOver, Claims: cOver,
	}
	stOver := &store.State{Entries: map[string]*entry.Entry{eOver.ID: eOver}}
	srcOver := &exitline.ClaimsSource{
		Mode:              exitline.ClaimsReadOn,
		CorrectionsLoaded: true,
		KnownProjects:     knownOver,
	}
	resOver, _, err := HubPageWith(stOver, nil, nil, Params{
		Contribution:      "memory",
		Limit:             50,
		ResidentBytes:     4096,
		AsOfDay:           asOf,
		ClaimsSource:      srcOver,
		WireApplicability: true,
		WireSource:        srcOver,
		WireBase:          WireReadingBase{KnownProjects: knownOver},
	})
	if err != nil {
		t.Fatalf("HubPageWith over: %v", err)
	}
	for _, ent := range resOver.Entries {
		if ent.ID == eOver.ID {
			t.Fatalf("HubPageWith must omit synth-dl-over when deadlines clause exceeds MaxText, got entry=%+v", ent)
		}
	}
}

// TestWirePlaceIndexVersionBustsPoolCache verifies that when all other pool
// cache inputs (UnifiedLine, WireBase, WireReaderKey, HubReincluded, system ID)
// stay constant, changing only WirePlaceIndex.Version misses the pool cache and
// rebuilds wire coordinates, while reusing the same index hits the cache.
func TestWirePlaceIndexVersionBustsPoolCache(t *testing.T) {
	ClearPagePoolCache()
	const asOf = "2026-12-05"

	e := synthWireEntry(
		"e-idx-cache-miss",
		"Check north trellis latches after gusty nights",
		entry.ScopeProject, "shared-wt",
		[]entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/persona-conv-cache-1", Day: "2026-12-01",
			Workspace: "shared-wt", Space: "botanical",
		}},
	)
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}

	idxA := BuildWirePlaceIndex(
		[]entry.KBProject{{ID: "orchard-alpha", Name: "Orchard Alpha", Dirs: []string{"/work/shared-wt"}}},
		nil, nil, nil,
	)
	idxB := BuildWirePlaceIndex(
		[]entry.KBProject{{ID: "orchard-beta", Name: "Orchard Beta", Dirs: []string{"/work/shared-wt"}}},
		nil, nil, nil,
	)
	if idxA.Version == idxB.Version {
		t.Fatalf("expected distinct versions, got %q", idxA.Version)
	}

	var reads atomic.Int32
	countingReader := func(src *exitline.ClaimsSource, id string, backing []*entry.Entry, base settle.ClaimsContext) exitline.ResolvedReading {
		reads.Add(1)
		return exitline.ResolvedReading{
			Reading:             exitline.ReadingFromEntries(id, backing, base),
			PerEntryCorrections: true,
		}
	}
	baseParams := func(idx *WirePlaceIndex) Params {
		return Params{
			Contribution:      "memory",
			Limit:             20,
			AsOfDay:           asOf,
			UnifiedLine:       true,
			WireApplicability: true,
			WireHubReincluded: true,
			WireSystemID:      settle.HubSystemPersona,
			WireBase:          WireReadingBase{KnownProjects: []string{"shared-wt"}, MainSpaceNames: []string{"main"}},
			WireReader:        countingReader,
			WireReaderKey:     "same-reader-key",
			WirePlaceIndex:    idx,
		}
	}

	res1, _, err := HubPageWith(st, nil, nil, baseParams(idxA))
	if err != nil {
		t.Fatalf("HubPageWith idxA #1: %v", err)
	}
	if reads.Load() != 1 {
		t.Fatalf("reads after idxA #1 = %d, want 1", reads.Load())
	}
	if len(res1.Entries) != 1 || res1.Entries[0].Where == nil || len(res1.Entries[0].Where.Places) != 1 || res1.Entries[0].Where.Places[0].ID != "orchard-alpha" {
		t.Fatalf("idxA #1 entries = %+v, want orchard-alpha", res1.Entries)
	}

	// Same WirePlaceIndex hits cache (reader not invoked again).
	res1Hit, _, err := HubPageWith(st, nil, nil, baseParams(idxA))
	if err != nil {
		t.Fatalf("HubPageWith idxA #2: %v", err)
	}
	if reads.Load() != 1 {
		t.Fatalf("reads after idxA cache hit = %d, want 1", reads.Load())
	}
	if len(res1Hit.Entries) != 1 || res1Hit.Entries[0].Where.Places[0].ID != "orchard-alpha" {
		t.Fatalf("idxA #2 entries = %+v, want orchard-alpha", res1Hit.Entries)
	}

	// Changing ONLY WirePlaceIndex.Version misses cache and emits orchard-beta.
	res2, _, err := HubPageWith(st, nil, nil, baseParams(idxB))
	if err != nil {
		t.Fatalf("HubPageWith idxB: %v", err)
	}
	if reads.Load() != 2 {
		t.Fatalf("reads after idxB cache miss = %d, want 2", reads.Load())
	}
	if len(res2.Entries) != 1 || res2.Entries[0].Where == nil || len(res2.Entries[0].Where.Places) != 1 || res2.Entries[0].Where.Places[0].ID != "orchard-beta" {
		t.Fatalf("idxB entries = %+v, want orchard-beta", res2.Entries)
	}
}

// TestWireAlignUnalignedPositiveScopeUserAndSeedNoSendVsReadingWiden verifies
// that when positive limited places fail node-ID alignment and degrade to
// unstated:
//   - pure-seed limited place scopes omit the whole entry (seed_limited_scope_where);
//   - user-grade partial place exclusions narrowed to a limited positive scope
//     omit the whole entry (user_partial_exclusion_where);
//   - reading-grade limited place scopes widen to unstated and emit normally.
func TestWireAlignUnalignedPositiveScopeUserAndSeedNoSendVsReadingWiden(t *testing.T) {
	const asOf = "2026-12-05"
	emptyIdx := BuildWirePlaceIndex(nil, nil, nil, nil)

	t.Run("pure_seed_limited_scope_unaligned_omits_whole", func(t *testing.T) {
		ev := []entry.Evidence{{
			Source: "seed", Ref: "seed/persona/proj-unmapped", Day: "2026-12-01",
		}}
		c := entry.NewClaims()
		obs, err := entry.NewClaimObs(
			entry.ClaimKey{
				Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "unmapped-seed-proj"}},
				Ss: entry.ClaimStated,
				B:  entry.ClaimBornSeedConfirmed,
			},
			"", "", "seed/persona/proj-unmapped", "2026-12-01", false,
			[]entry.ClaimCoord{{S: "seed", RK: "seed/persona", T: "seed/persona/proj-unmapped"}},
		)
		if err != nil {
			t.Fatalf("NewClaimObs: %v", err)
		}
		if _, err := c.Observe(obs); err != nil {
			t.Fatalf("Observe: %v", err)
		}
		c.SetSeen(ev)
		r := settle.ReadClaims(c, settle.ClaimsContext{
			ID:            "e-seed-unaligned",
			KnownProjects: []string{"unmapped-seed-proj"},
			Seed:          &entry.SeedInfo{Source: "persona", ID: "proj-unmapped", Kind: "rule", Confirmed: "2026-12-01"},
		})

		var audit WireApplicabilityAudit
		res := FoldResolvedReadingForWire("e-seed-unaligned", exitline.ResolvedReading{
			Reading:             r,
			PerEntryCorrections: true,
		}, WireFoldOptions{Now: asOf, PlaceIndex: emptyIdx}, &audit)
		if !res.NoSend {
			t.Fatalf("pure-seed limited positive scope with unaligned project must omit whole, got res=%+v audit=%+v", res, audit)
		}
		if audit.NoSend != 1 || audit.NoSendReasons[settle.SeedLimitedScopeWhere] != 1 {
			t.Fatalf("audit = %+v, want NoSend=1 reason=%s", audit, settle.SeedLimitedScopeWhere)
		}
		if audit.Inexact[settle.FoldInexactSystemUnknown] != 0 {
			t.Fatalf("unexpected system_unknown_sent_unstated in audit = %+v", audit)
		}
		if audit.AlignedNoSend != 1 || !slices.Equal(audit.AlignedNoSendIDs, []string{"e-seed-unaligned"}) {
			t.Fatalf("audit alignment omission = %+v, want AlignedNoSend=1 ID=[e-seed-unaligned]", audit)
		}
	})

	t.Run("user_grade_limited_scope_with_user_exclusion_unaligned_omits_whole", func(t *testing.T) {
		// Entry is limited to unmapped-keep-proj while user also explicitly excluded
		// aligned other-proj: alignment fails on unmapped-keep-proj; with a surviving
		// user exclusion, resolveWireWhereIssue omits whole (never widening into other-proj).
		idxWithOther := BuildWirePlaceIndex([]entry.KBProject{{ID: "other-proj", Name: "other-proj"}}, nil, nil, nil)
		ev := []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/persona-c1", Day: "2026-12-01",
			Workspace: "unmapped-keep-proj", SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf,
		}}
		c := entry.NewClaims()
		obs, err := entry.NewClaimObs(
			entry.ClaimKey{
				Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "unmapped-keep-proj"}},
				Ss: entry.ClaimStated,
				D:  true,
			},
			"", "", "chats/persona-c1", "2026-12-01", false,
			[]entry.ClaimCoord{{S: entry.SrcAssistant, RK: "chats", Ws: "unmapped-keep-proj", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
		)
		if err != nil {
			t.Fatalf("NewClaimObs: %v", err)
		}
		if _, err := c.Observe(obs); err != nil {
			t.Fatalf("Observe: %v", err)
		}
		c.SetSeen(ev)
		corrs := []settle.ClaimsCorrection{{
			Event: settle.ApplicabilityCorrection{
				ID: "u-excl-other-proj", At: "2026-12-02T00:00:00Z", Type: settle.ApplicabilityNotHere,
				Dimension: settle.CorrectionDimensionPlace, DirectUser: true,
				Place: &settle.Place{System: settle.SystemPersona, Project: "other-proj"},
			},
		}}
		r := settle.ReadClaims(c, settle.ClaimsContext{
			ID:            "e-user-limited-unaligned",
			KnownProjects: []string{"unmapped-keep-proj", "other-proj"},
			Corrections:   corrs,
		})

		var audit WireApplicabilityAudit
		res := FoldResolvedReadingForWire("e-user-limited-unaligned", exitline.ResolvedReading{
			Reading:             r,
			Corrections:         corrs,
			PerEntryCorrections: true,
		}, WireFoldOptions{Now: asOf, PlaceIndex: idxWithOther}, &audit)
		if !res.NoSend {
			t.Fatalf("user-grade limited scope with aligned user exclusion and unaligned positive project must omit whole, got res=%+v audit=%+v", res, audit)
		}
		if audit.NoSend != 1 || audit.NoSendReasons[WireNoSendExcludedWhereBounds] != 1 {
			t.Fatalf("audit = %+v, want NoSend=1 reason=%s", audit, WireNoSendExcludedWhereBounds)
		}
		if audit.AlignedNoSend != 1 || !slices.Equal(audit.AlignedNoSendIDs, []string{"e-user-limited-unaligned"}) {
			t.Fatalf("audit alignment omission = %+v, want AlignedNoSend=1 ID=[e-user-limited-unaligned]", audit)
		}

		// Also verify the post-guard ReadingUserPartialExclusionReasons backstop directly
		// when folded Where carries only limited positive places (no Excluded node)
		// alongside a user-grade place exclusion on r: degrading limited -> unstated
		// omits whole with user_partial_exclusion_where and AlignedNoSend=1.
		var backstopAudit WireApplicabilityAudit
		backstopRes := finalizeFoldedWireWithContext(
			"e-user-backstop-unaligned",
			r, corrs,
			settle.WireApplicability{
				Where: settle.WireWhere{
					Mode:   settle.WireModeLimited,
					Places: []settle.WirePlace{{Kind: settle.WirePlaceProject, ID: "unmapped-keep-proj"}},
				},
				Who:  settle.WireWho{Mode: settle.WireModeUnstated},
				When: settle.WireWhen{Mode: settle.WireModeUnstated},
			},
			nil, false,
			WireFoldOptions{Now: asOf, PlaceIndex: idxWithOther},
			&backstopAudit,
		)
		if !backstopRes.NoSend {
			t.Fatalf("post-guard backstop must omit whole when limited positive degrades under user exclusion, got res=%+v audit=%+v", backstopRes, backstopAudit)
		}
		if backstopAudit.NoSend != 1 || backstopAudit.NoSendReasons[settle.UserPartialExclusionWhere] != 1 {
			t.Fatalf("backstopAudit = %+v, want NoSend=1 reason=%s", backstopAudit, settle.UserPartialExclusionWhere)
		}
		if backstopAudit.AlignedNoSend != 1 || !slices.Equal(backstopAudit.AlignedNoSendIDs, []string{"e-user-backstop-unaligned"}) {
			t.Fatalf("backstopAudit alignment omission = %+v, want AlignedNoSend=1 ID=[e-user-backstop-unaligned]", backstopAudit)
		}
	})

	t.Run("reading_grade_limited_scope_unaligned_widens_and_emits", func(t *testing.T) {
		ev := []entry.Evidence{{
			Source: entry.SrcAgent, Ref: "agents/node-north/sess-read-1", Day: "2026-12-01",
			Workspace: "unmapped-read-proj",
		}}
		c := entry.NewClaims()
		obs, err := entry.NewClaimObs(
			entry.ClaimKey{
				Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "unmapped-read-proj"}},
				Ss: entry.ClaimStated,
			},
			"", "", "agents/node-north/sess-read-1", "2026-12-01", false,
			[]entry.ClaimCoord{{S: entry.SrcAgent, RK: "agents", Ws: "unmapped-read-proj"}},
		)
		if err != nil {
			t.Fatalf("NewClaimObs: %v", err)
		}
		if _, err := c.Observe(obs); err != nil {
			t.Fatalf("Observe: %v", err)
		}
		c.SetSeen(ev)
		r := settle.ReadClaims(c, settle.ClaimsContext{
			ID:            "e-reading-unaligned",
			KnownProjects: []string{"unmapped-read-proj"},
		})

		var audit WireApplicabilityAudit
		res := FoldResolvedReadingForWire("e-reading-unaligned", exitline.ResolvedReading{
			Reading:             r,
			PerEntryCorrections: true,
		}, WireFoldOptions{Now: asOf, PlaceIndex: emptyIdx}, &audit)
		if res.NoSend || !res.Degraded || res.Where == nil || res.Where.Mode != settle.WireModeUnstated || len(res.Where.Places) != 0 {
			t.Fatalf("reading-grade limited scope with unaligned project must widen to unstated and emit, got res=%+v audit=%+v", res, audit)
		}
		if audit.AlignedDegraded != 1 || audit.AlignedNoSend != 0 || audit.DegradedReasons[WireDegradeUnalignedProject] != 1 {
			t.Fatalf("audit = %+v, want AlignedDegraded=1 AlignedNoSend=0 unaligned_project=1", audit)
		}
	})
}

func TestWireApplicabilityDeadlinesClauseCountsRunesNotBytes(t *testing.T) {
	// 1. Multi-place deadlines clause with ~2,000 CJK runes (~6,000 UTF-8 bytes > MaxText bytes,
	//    yet < MaxText runes) must NOT trigger WireNoSendDeadlinesClauseOverflow.
	makeDeadlines := func(count, nameRunes int) []settle.WireDeadline {
		dls := make([]settle.WireDeadline, 0, count)
		for i := 0; i < count; i++ {
			proj := fmt.Sprintf("工程线%02d-%s", i, strings.Repeat("项", nameRunes))
			dls = append(dls, settle.WireDeadline{
				Place: settle.Place{System: settle.SystemPersona, Project: proj},
				When:  settle.WireWhen{Mode: settle.WireModeLimited, End: &settle.WireWhenEnd{Date: "2026-12-31"}},
			})
		}
		return dls
	}

	dls2000 := makeDeadlines(20, 90)
	clause2000 := exitline.FormatWireDeadlinesClause(dls2000, "")
	if len(clause2000) <= MaxText {
		t.Fatalf("fixture bug: expected CJK deadlines clause byte len > %d, got %d", MaxText, len(clause2000))
	}
	if rc := utf8.RuneCountInString(clause2000); rc >= MaxText {
		t.Fatalf("fixture bug: expected CJK deadlines clause rune len < %d, got %d", MaxText, rc)
	}

	rUserDeadline := settle.ClaimsReading{
		ID: "e-dl-2000",
		Groups: []settle.ClaimGroupReading{{
			Group: entry.ClaimGroup{
				K: entry.ClaimKey{B: entry.ClaimBornAboutMe},
			},
			App: settle.Applicability{
				Place: settle.PlaceApplicability{Value: settle.TriUnlimited},
				Actor: settle.ActorApplicability{Value: settle.TriUnlimited},
				Time: settle.TimeApplicability{
					Value: settle.TriLimited,
					Vt:    &entry.ValidTime{T: "2026-12-31"},
				},
			},
		}},
	}
	var audit2000 WireApplicabilityAudit
	res2000 := finalizeFoldedWire(
		"e-dl-2000",
		rUserDeadline,
		nil,
		settle.WireApplicability{
			Where:     settle.WireWhere{Mode: settle.WireModeAny},
			Who:       settle.WireWho{Mode: settle.WireModeAny},
			When:      settle.WireWhen{Mode: settle.WireModeLimited, End: &settle.WireWhenEnd{Date: "2026-12-31"}},
			Deadlines: dls2000,
		},
		WireFoldOptions{Now: "2026-12-10", UnifiedLine: false},
		&audit2000,
	)
	if res2000.NoSend || len(res2000.Raw.Deadlines) != len(dls2000) {
		t.Fatalf("2,000-rune CJK deadlines clause must not overflow MaxText runes: res=%+v audit=%+v", res2000, audit2000)
	}
	if audit2000.NoSendReasons[WireNoSendDeadlinesClauseOverflow] != 0 {
		t.Fatalf("unexpected overflow reason on 2,000-rune CJK deadlines clause: %+v", audit2000)
	}

	// 2. User-grade deadlines clause >= MaxText runes must omit whole with WireNoSendDeadlinesClauseOverflow.
	dlsOver := makeDeadlines(45, 95)
	clauseOver := exitline.FormatWireDeadlinesClause(dlsOver, "")
	if rc := utf8.RuneCountInString(clauseOver); rc < MaxText {
		t.Fatalf("fixture bug: expected CJK deadlines clause rune len >= %d, got %d", MaxText, rc)
	}
	var auditOver WireApplicabilityAudit
	resOver := finalizeFoldedWire(
		"e-dl-over",
		rUserDeadline,
		nil,
		settle.WireApplicability{
			Where:     settle.WireWhere{Mode: settle.WireModeAny},
			Who:       settle.WireWho{Mode: settle.WireModeAny},
			When:      settle.WireWhen{Mode: settle.WireModeLimited, End: &settle.WireWhenEnd{Date: "2026-12-31"}},
			Deadlines: dlsOver,
		},
		WireFoldOptions{Now: "2026-12-10", UnifiedLine: false},
		&auditOver,
	)
	if !resOver.NoSend || auditOver.NoSendReasons[WireNoSendDeadlinesClauseOverflow] != 1 {
		t.Fatalf("deadlines clause >= MaxText runes must omit whole with %s: res=%+v audit=%+v", WireNoSendDeadlinesClauseOverflow, resOver, auditOver)
	}
}
