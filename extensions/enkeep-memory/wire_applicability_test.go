package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func testAppPerEntryWireReader(byID map[string][]settle.ClaimsCorrection) memsrc.WireEntriesReader {
	return func(_ *exitline.ClaimsSource, id string, entries []*entry.Entry, base settle.ClaimsContext) exitline.ResolvedReading {
		cs := byID[id]
		base.Corrections = cs
		return exitline.ResolvedReading{
			Reading:             exitline.ReadingFromEntries(id, entries, base),
			Corrections:         cs,
			PerEntryCorrections: true,
		}
	}
}

func newWireApplicabilityTestApp(t *testing.T, count int, hubCaps []string, reader memsrc.WireEntriesReader, readerKey string) *app {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	a := newApp()
	a.setHubCapabilities(hubCaps)
	a.wireReader = reader
	a.wireReaderKey = readerKey
	t.Cleanup(a.Close)
	a.c = &curate.Curator{
		St:   st,
		Cfg:  curate.Defaults(),
		Loc:  time.UTC,
		Live: &curate.Live{},
		Lang: "zh-Hans",
	}

	st.Lock()
	st.S.Exits = &entry.Exits{Projects: []entry.KBProject{{ID: "orchard-alpha", Name: "Orchard Alpha"}}}
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("e-botanical-%03d", i)
		st.S.Entries[id] = &entry.Entry{
			ID:     id,
			Facet:  entry.Workflow,
			Text:   fmt.Sprintf("Inspect nursery glasshouse valve %d before sunrise", i),
			Status: entry.Stable,
			Count:  1,
			First:  "2026-08-01",
			Last:   "2026-08-10",
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "orchard-alpha"}},
			Evidence: []entry.Evidence{{
				Source:    entry.SrcAgent,
				Ref:       fmt.Sprintf("agent/orchard-alpha-%03d", i),
				Day:       "2026-08-10",
				Workspace: "orchard-alpha",
				Space:     "botanical",
			}},
		}
	}
	a.c.Publish()
	st.Unlock()
	return a
}

func TestManifestWireApplicabilityDefaultOffAndEnvOverride(t *testing.T) {
	t.Setenv(curate.WireApplicabilityEnv, "")
	if curate.Defaults().WireApplicability {
		t.Fatal("curate.Defaults().WireApplicability must default to false")
	}
	if curate.Defaults().WireApplicabilityOn() {
		t.Fatal("WireApplicabilityOn must default to false when env is empty")
	}

	// Verify manifest schema declares wire_applicability as boolean defaulting to false.
	var m struct {
		Configuration struct {
			Properties map[string]struct {
				Type        string `json:"type"`
				Default     any    `json:"default"`
				Title       string `json:"title"`
				Description string `json:"description"`
			} `json:"properties"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	prop, ok := m.Configuration.Properties["wire_applicability"]
	if !ok {
		t.Fatal("manifest missing configuration.properties.wire_applicability")
	}
	if prop.Type != "boolean" || prop.Default != false || prop.Title == "" || prop.Description == "" {
		t.Fatalf("unexpected wire_applicability manifest property: %+v", prop)
	}

	// Env override takes precedence over saved config; unrecognized tokens fall back to config.
	cfgOff := curate.Defaults()
	t.Setenv(curate.WireApplicabilityEnv, "1")
	if !cfgOff.WireApplicabilityOn() {
		t.Error("ENKEEP_WIRE_APPLICABILITY=1 should enable switch")
	}
	t.Setenv(curate.WireApplicabilityEnv, "invalid-token")
	if cfgOff.WireApplicabilityOn() {
		t.Error("invalid env token should fall back to config false")
	}

	cfgOn := curate.Defaults()
	cfgOn.WireApplicability = true
	t.Setenv(curate.WireApplicabilityEnv, "0")
	if cfgOn.WireApplicabilityOn() {
		t.Error("ENKEEP_WIRE_APPLICABILITY=0 should override config true")
	}
	t.Setenv(curate.WireApplicabilityEnv, "")
	if !cfgOn.WireApplicabilityOn() {
		t.Error("empty env should honor config true")
	}
}

// TestAppWireApplicabilityDefaultProductionReaderStaysInertByteIdentical proves
// that on the baseline shared reader (exitline.ReadingFromEntriesResolved,
// PerEntryCorrections=false), enabling both the extension switch and Hub capabilities
// keeps memory.entries byte-for-byte identical to off mode while recording the
// inactive reason in the snapshot audit and status line.
func TestAppWireApplicabilityDefaultProductionReaderStaysInertByteIdentical(t *testing.T) {
	t.Setenv(curate.WireApplicabilityEnv, "")
	memsrc.ClearPagePoolCache()

	a := newWireApplicabilityTestApp(t, 12,
		[]string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded},
		nil, "")

	readPage := func() []byte {
		t.Helper()
		res, _, err := a.memoryPage(memsrc.Params{
			Contribution: memorySourceID,
			Limit:        50,
			AsOfDay:      "2026-08-15",
		})
		if err != nil {
			t.Fatalf("memoryPage: %v", err)
		}
		raw, err := json.Marshal(res)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return raw
	}

	rawOff := readPage()
	if a.wireApplicabilityStatusLine() != "" {
		t.Fatalf("off mode status line must be empty, got %q", a.wireApplicabilityStatusLine())
	}
	if a.latestWireApplicabilityAudit() != nil {
		t.Fatalf("off mode must not store wire audit, got %+v", a.latestWireApplicabilityAudit())
	}

	if err := a.UpdateConfig(json.RawMessage(`{"wire_applicability":true}`)); err != nil {
		t.Fatalf("UpdateConfig(true): %v", err)
	}
	rawOnDefaultReader := readPage()
	if !bytes.Equal(rawOff, rawOnDefaultReader) {
		t.Fatalf("without per-entry corrections reader, wire output must stay byte-identical to off mode")
	}
	audit := a.latestWireApplicabilityAudit()
	if audit == nil || !audit.InactiveNoCorrections || audit.SkippedNoCorrections != 12 || audit.Evaluated != 0 {
		t.Fatalf("expected inactive snapshot audit with SkippedNoCorrections=12, got %+v", audit)
	}
	status := a.wireApplicabilityStatusLine()
	if !strings.Contains(status, "reader lacks per-entry corrections") || strings.Contains(status, "Inspect nursery") {
		t.Fatalf("unexpected status line: %q", status)
	}
}

func TestAppWireApplicabilityHotReloadNextPageNoCacheBleed(t *testing.T) {
	t.Setenv(curate.WireApplicabilityEnv, "")
	memsrc.ClearPagePoolCache()

	// >64 entries so pagePoolView takes the O(1) poolFastKey path on warm reads;
	// inject per-entry reader with PerEntryCorrections=true so hot-reload activates emission.
	a := newWireApplicabilityTestApp(t, 72,
		[]string{wire.HubCapabilityMemoryApplicability},
		testAppPerEntryWireReader(nil), "test-empty-corr")

	readPage := func() (memsrc.Result, []byte) {
		t.Helper()
		res, _, err := a.memoryPage(memsrc.Params{
			Contribution: memorySourceID,
			Limit:        20,
			AsOfDay:      "2026-08-15",
		})
		if err != nil {
			t.Fatalf("memoryPage: %v", err)
		}
		raw, err := json.Marshal(res)
		if err != nil {
			t.Fatalf("marshal page: %v", err)
		}
		return res, raw
	}

	// 1. Default off: zero where/who/when fields on page 1 even when Hub advertises capability.
	resOff1, rawOff1 := readPage()
	if len(resOff1.Entries) != 20 {
		t.Fatalf("off page 1 len = %d, want 20", len(resOff1.Entries))
	}
	if bytes.Contains(rawOff1, []byte(`"where":`)) || bytes.Contains(rawOff1, []byte(`"who":`)) || bytes.Contains(rawOff1, []byte(`"when":`)) {
		t.Fatalf("off mode must not emit where/who/when: %s", string(rawOff1))
	}

	// 2. Hot-reload via UpdateConfig(wire_applicability=true): the very next page must carry where/who/when.
	if err := a.UpdateConfig(json.RawMessage(`{"wire_applicability":true}`)); err != nil {
		t.Fatalf("UpdateConfig(true): %v", err)
	}
	active, reincluded := a.wireApplicabilityFlags()
	if !active || reincluded {
		t.Fatalf("flags = (active=%v, reincluded=%v), want (true, false)", active, reincluded)
	}
	resOn, _ := readPage()
	if len(resOn.Entries) != 20 {
		t.Fatalf("on page 1 len = %d, want 20", len(resOn.Entries))
	}
	checkedCurated := 0
	for _, ent := range resOn.Entries {
		if strings.HasPrefix(ent.ID, "profile:") {
			if ent.Where != nil || ent.Who != nil || ent.When != nil {
				t.Fatalf("pure synthetic %s must omit applicability blocks: %+v", ent.ID, ent)
			}
			continue
		}
		checkedCurated++
		if ent.Where == nil || ent.Where.Mode != settle.WireModeLimited || ent.Who == nil || ent.When == nil {
			t.Fatalf("entry %s missing folded applicability after hot-reload: %+v", ent.ID, ent)
		}
	}
	if checkedCurated == 0 {
		t.Fatal("expected curated entries with folded applicability on page 1")
	}

	// Snapshot audit must count all 72 entries once (never 20, never 144 on repeat reads).
	audit1 := a.latestWireApplicabilityAudit()
	if audit1 == nil || audit1.Evaluated != 72 || audit1.Attached != 72 {
		t.Fatalf("expected snapshot audit Evaluated=72 Attached=72, got %+v", audit1)
	}
	// Reading multiple pages / calling memoryReading repeatedly must NOT accumulate counts.
	_ = a.memoryReading()
	_ = a.memoryReading()
	audit2 := a.latestWireApplicabilityAudit()
	if audit2 == nil || audit2.Evaluated != 72 || audit2.Attached != 72 {
		t.Fatalf("repeated multi-page reads must not accumulate counts: got %+v", audit2)
	}

	// 3. Hot-reload back to false: the very next page must be byte-for-byte identical to initial off output.
	if err := a.UpdateConfig(json.RawMessage(`{"wire_applicability":false}`)); err != nil {
		t.Fatalf("UpdateConfig(false): %v", err)
	}
	if a.wireApplicabilityActive() {
		t.Fatal("wireApplicabilityActive must be false after UpdateConfig(false)")
	}
	if a.latestWireApplicabilityAudit() != nil {
		t.Fatalf("UpdateConfig(false) cache invalidation must clear latest audit, got %+v", a.latestWireApplicabilityAudit())
	}
	_, rawOff2 := readPage()
	if !bytes.Equal(rawOff1, rawOff2) {
		t.Fatalf("page after hot-reload rollback differs from initial off-mode bytes")
	}
}

func TestAppWireApplicabilityCapabilityGatingPerEntryExclusionsAndStatus(t *testing.T) {
	t.Setenv(curate.WireApplicabilityEnv, "")
	memsrc.ClearPagePoolCache()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	reincCorrections := []settle.ClaimsCorrection{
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
	over32Corrections := make([]settle.ClaimsCorrection, 0, 33)
	for i := 0; i < 33; i++ {
		over32Corrections = append(over32Corrections, settle.ClaimsCorrection{
			Event: settle.ApplicabilityCorrection{
				ID:         fmt.Sprintf("corr-over32-%02d", i),
				At:         "2026-08-05",
				Type:       settle.ApplicabilityNotHere,
				Dimension:  settle.CorrectionDimensionPlace,
				Place:      &settle.Place{System: settle.SystemPersona, Project: fmt.Sprintf("plot-%02d", i)},
				DirectUser: true,
			},
		})
	}
	cleanExclusion := []settle.ClaimsCorrection{{
		Event: settle.ApplicabilityCorrection{
			ID:         "corr-excl-storage",
			At:         "2026-08-05",
			Type:       settle.ApplicabilityNotHere,
			Dimension:  settle.CorrectionDimensionPlace,
			Place:      &settle.Place{System: settle.SystemPersona, Space: "storage"},
			DirectUser: true,
		},
	}}
	perEntryReader := testAppPerEntryWireReader(map[string][]settle.ClaimsCorrection{
		"e-botanical-clean":  cleanExclusion,
		"e-botanical-cap":    reincCorrections,
		"e-botanical-over32": over32Corrections,
	})

	initWith := func(t *testing.T, build int64, caps []string, cfgJSON string) *app {
		t.Helper()
		a := newApp()
		a.readOnly = true
		a.wireReader = perEntryReader
		a.wireReaderKey = "cap-test-per-entry"
		t.Cleanup(a.Close)
		initParams := &ext.Init{
			InitializeParams: wire.InitializeParams{
				Protocol: 1,
				Hub: wire.HubInfo{
					Build:        build,
					Timezone:     "UTC",
					Locale:       "en",
					Capabilities: caps,
				},
				Extension: &wire.ExtensionInfo{
					ID:      "enkeep-memory",
					DataDir: t.TempDir(),
				},
				Config: json.RawMessage(cfgJSON),
			},
		}
		if _, err := a.init(ctx, initParams, &ext.Hub{}); err != nil {
			t.Fatalf("app.init: %v", err)
		}
		a.c.St.Lock()
		a.c.St.S.Exits = &entry.Exits{Projects: []entry.KBProject{{ID: "orchard-alpha", Name: "Orchard Alpha"}}}
		a.c.St.S.Entries["e-botanical-clean"] = &entry.Entry{
			ID:     "e-botanical-clean",
			Facet:  entry.Workflow,
			Text:   "Oil wooden spade handles before winter storage",
			Status: entry.Stable,
			Origin: entry.SelfReport,
			Count:  1,
			First:  "2026-08-01",
			Last:   "2026-08-10",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAbout,
				Ref:    "about/botanical-00",
				Day:    "2026-08-01",
			}},
		}
		a.c.St.S.Entries["e-botanical-cap"] = &entry.Entry{
			ID:     "e-botanical-cap",
			Facet:  entry.Workflow,
			Text:   "Record soil moisture before misting seedlings",
			Status: entry.Stable,
			Origin: entry.SelfReport,
			Count:  1,
			First:  "2026-08-01",
			Last:   "2026-08-10",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAbout,
				Ref:    "about/botanical-01",
				Day:    "2026-08-01",
			}},
		}
		a.c.St.S.Entries["e-botanical-over32"] = &entry.Entry{
			ID:     "e-botanical-over32",
			Facet:  entry.Workflow,
			Text:   "Spread pine bark mulch three inches deep around berry bushes",
			Status: entry.Stable,
			Origin: entry.SelfReport,
			Count:  1,
			First:  "2026-08-01",
			Last:   "2026-08-10",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAbout,
				Ref:    "about/botanical-02",
				Day:    "2026-08-01",
			}},
		}
		a.c.Publish()
		a.c.St.Unlock()
		return a
	}

	readEntries := func(t *testing.T, a *app) (map[string]memsrc.Entry, []byte) {
		t.Helper()
		res, _, err := a.memoryPage(memsrc.Params{
			Contribution: memorySourceID,
			Limit:        20,
			AsOfDay:      "2026-08-15",
		})
		if err != nil {
			t.Fatalf("memoryPage: %v", err)
		}
		raw, err := json.Marshal(res)
		if err != nil {
			t.Fatalf("marshal result: %v", err)
		}
		byID := make(map[string]memsrc.Entry, len(res.Entries))
		for _, ent := range res.Entries {
			byID[ent.ID] = ent
		}
		return byID, raw
	}

	// 1. Switch off + high Hub build + both caps: byte-for-byte legacy.
	aOff := initWith(t, 202612090000, []string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded}, `{}`)
	if aOff.wireApplicabilityActive() || aOff.wireHubReincluded() {
		t.Fatalf("switch off must keep applicability inactive even with caps")
	}
	byIDOff, rawOff := readEntries(t, aOff)
	for _, wantID := range []string{"e-botanical-clean", "e-botanical-cap", "e-botanical-over32"} {
		if _, ok := byIDOff[wantID]; !ok {
			t.Fatalf("switch off missing expected curated entry %s: %+v", wantID, byIDOff)
		}
	}
	if bytes.Contains(rawOff, []byte(`"where":`)) || bytes.Contains(rawOff, []byte(`"who":`)) || bytes.Contains(rawOff, []byte(`"when":`)) {
		t.Fatalf("switch off emitted applicability keys: %s", string(rawOff))
	}

	// 2. Switch on + high Hub build + NO memory_applicability capability (legacy Hub):
	// byte-for-byte identical to switch off, status reports hub lacks capability.
	aLegacyHub := initWith(t, 202612090000, []string{"inbox_group", "tool_views"}, `{"wire_applicability":true}`)
	if !aLegacyHub.wireApplicabilityEnabled() || aLegacyHub.wireApplicabilityActive() || aLegacyHub.wireHubReincluded() {
		t.Fatalf("legacy hub must not activate wire applicability despite high build number")
	}
	_, rawLegacy := readEntries(t, aLegacyHub)
	if !bytes.Equal(rawOff, rawLegacy) {
		t.Fatalf("legacy hub output must be byte-for-byte identical to off mode")
	}
	if !strings.Contains(aLegacyHub.wireApplicabilityStatusLine(), "hub lacks memory_applicability") {
		t.Fatalf("unexpected legacy hub status line: %q", aLegacyHub.wireApplicabilityStatusLine())
	}

	// 3. Switch on + ONLY memory_applicability_reincluded (missing memory_applicability): stays inactive.
	aReincOnly := initWith(t, 0, []string{wire.HubCapabilityMemoryApplicabilityReincluded}, `{"wire_applicability":true}`)
	if aReincOnly.wireApplicabilityActive() || aReincOnly.wireHubReincluded() {
		t.Fatalf("reincluded cap alone without memory_applicability must stay inactive")
	}
	_, rawReincOnly := readEntries(t, aReincOnly)
	if !bytes.Equal(rawOff, rawReincOnly) {
		t.Fatalf("reincluded-only hub must match off mode byte-for-byte")
	}

	// 4. Switch on + Hub.Build==0 + memory_applicability ONLY:
	// - e-botanical-clean attaches with its plain exclusion [space:storage];
	// - e-botanical-cap (excluded + reopened descendant) is omitted whole as exclusion_not_expressible;
	// - e-botanical-over32 (33 user exclusions) is omitted whole as user_exclusions_over_32.
	aCapOnly := initWith(t, 0, []string{wire.HubCapabilityMemoryApplicability}, `{"wire_applicability":true}`)
	byIDCapOnly, _ := readEntries(t, aCapOnly)
	if _, leaked := byIDCapOnly["e-botanical-over32"]; leaked {
		t.Fatalf("entry with 33 user exclusions must be omitted whole from page")
	}
	if _, leaked := byIDCapOnly["e-botanical-cap"]; leaked {
		t.Fatalf("entry with non-expressible dropped exclusion must be omitted whole when Hub lacks reincluded cap")
	}
	entCleanCapOnly, ok := byIDCapOnly["e-botanical-clean"]
	if !ok || entCleanCapOnly.Where == nil || len(entCleanCapOnly.Where.Excluded) != 1 || entCleanCapOnly.Where.Excluded[0].ID != "storage" {
		t.Fatalf("expected sibling e-botanical-clean attached with [space:storage] exclusion: %+v", entCleanCapOnly)
	}
	auditCapOnly := aCapOnly.latestWireApplicabilityAudit()
	if auditCapOnly == nil || auditCapOnly.Evaluated != 3 || auditCapOnly.Attached != 1 || auditCapOnly.NoSend != 2 ||
		auditCapOnly.NoSendReasons[memsrc.WireNoSendExclusionNotExpressible] != 1 ||
		auditCapOnly.NoSendReasons[settle.FoldNoSendUserExclusionsOver32] != 1 {
		t.Fatalf("unexpected cap-only audit: %+v", auditCapOnly)
	}

	// 5. Switch on + Hub.Build==0 + BOTH capabilities:
	// e-botanical-clean and e-botanical-cap (with excluded+reincluded) attach;
	// e-botanical-over32 omitted whole; latest audit and status line report counts
	// + omitted ID and ZERO entry text.
	aBothCaps := initWith(t, 0, []string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded}, `{"wire_applicability":true}`)
	byIDBoth, _ := readEntries(t, aBothCaps)
	if _, leaked := byIDBoth["e-botanical-over32"]; leaked {
		t.Fatalf("entry with 33 user exclusions must be omitted whole from page")
	}
	if entClean, ok := byIDBoth["e-botanical-clean"]; !ok || entClean.Where == nil || len(entClean.Where.Excluded) != 1 || entClean.Where.Excluded[0].ID != "storage" {
		t.Fatalf("expected e-botanical-clean with [space:storage] exclusion, got %+v", entClean)
	}
	entBoth, ok := byIDBoth["e-botanical-cap"]
	if !ok || entBoth.Where == nil || len(entBoth.Where.Excluded) != 1 || entBoth.Where.Excluded[0].ID != "botanical" {
		t.Fatalf("expected excluded [space:botanical] with both capabilities, got %+v", entBoth.Where)
	}
	if len(entBoth.Where.Reincluded) != 1 || entBoth.Where.Reincluded[0].ID != "orchard-alpha" {
		t.Fatalf("expected reincluded [project:orchard-alpha] with both capabilities, got %+v", entBoth.Where)
	}
	audit := aBothCaps.latestWireApplicabilityAudit()
	if audit == nil || audit.Evaluated != 3 || audit.Attached != 2 || audit.NoSend != 1 || audit.UserExclusionsOver32 != 1 {
		t.Fatalf("unexpected snapshot audit: %+v", audit)
	}
	if !slices.Equal(audit.NoSendIDs, []string{"e-botanical-over32"}) ||
		!slices.Equal(audit.UserExclusionsOver32IDs, []string{"e-botanical-over32"}) {
		t.Fatalf("unexpected omitted IDs in audit: %+v", audit)
	}
	status := aBothCaps.wireApplicabilityStatusLine()
	for _, wantSub := range []string{
		"active (reincluded=true)",
		"snapshot=",
		"standard/legacy/",
		"evaluated=3",
		"attached=2",
		"no_send=1",
		"user_exclusions_over_32=1",
		"no_send_ids=[e-botanical-over32]",
	} {
		if !strings.Contains(status, wantSub) {
			t.Errorf("status line %q missing %q", status, wantSub)
		}
	}
	if strings.Contains(status, "pine bark mulch") {
		t.Fatalf("status line must NEVER contain entry text: %q", status)
	}
}

// TestAppWireApplicabilityHardcodedBaselineAllFiveOffCombinations pins all five
// non-emitting (switch, capabilities, reader-readiness) combinations against one
// hand-written legacy wire JSON literal, plus a sixth positive control where all
// three gates are satisfied and applicability triples attach.
func TestAppWireApplicabilityHardcodedBaselineAllFiveOffCombinations(t *testing.T) {
	t.Setenv(curate.WireApplicabilityEnv, "")
	memsrc.ClearPagePoolCache()

	const wantBaselineJSON = `{"entries":[` +
		`{"id":"profile:overview","text":"用户侧写汇总（我是怎样的人）：做事方式：Check drip valves along south orchard terrace before sunrise；人和事：Cover tender plum grafts with straw before autumn frost。","facet":"persona","status":"active","rank":995,"subjects":["用户侧写","我是怎样的人","关于我","profile","summary","个人","生活","life","track:portrait"]},` +
		`{"id":"profile:workflow","text":"用户侧写·处理流程与方式：Check drip valves along south orchard terrace before sunrise。","facet":"workflow","status":"active","rank":990,"subjects":["用户侧写","做事方式","处理流程","workflow","orchard-alpha","track:work"]},` +
		`{"id":"profile:world","text":"用户侧写·实体与来往的人：Cover tender plum grafts with straw before autumn frost；Keep cedar watering cans under the north shed bench。","facet":"world","status":"active","rank":990,"subjects":["用户侧写","项目","实体","联系人","world","track:work"]},` +
		`{"id":"e-base-03","text":"Check drip valves along south orchard terrace before sunrise","facet":"workflow","status":"active","rank":750,"subjects":["orchard-alpha","scope:project:orchard-alpha","track:work"]},` +
		`{"id":"e-base-02","text":"Cover tender plum grafts with straw before autumn frost","facet":"world","status":"active","rank":234,"subjects":["track:work"]},` +
		`{"id":"e-base-01","text":"Keep cedar watering cans under the north shed bench","facet":"world","status":"active","rank":234,"subjects":["track:work"]}` +
		`],"tagged":true,"has_more":false}`

	buildBaselineApp := func(t *testing.T, enabled bool, caps []string, reader memsrc.WireEntriesReader, readerKey string) *app {
		t.Helper()
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		a := newApp()
		a.setHubCapabilities(caps)
		a.setWirePlaceIndex(memsrc.BuildWirePlaceIndex(
			[]entry.KBProject{{ID: "orchard-alpha", Name: "Orchard Alpha"}},
			map[string][]string{"orchard-alpha": {"/work/orchard-alpha"}},
			map[string]memsrc.WireSessionPlace{"sess-01": {Found: true, LogicalID: "conv-root-01", Space: "botanical", Project: "orchard-alpha"}},
			map[string]memsrc.WireConversationPlace{"conv-01": {Space: "botanical", Project: "orchard-alpha"}},
		))
		a.wireReader = reader
		a.wireReaderKey = readerKey
		t.Cleanup(a.Close)
		cfg := curate.Defaults()
		cfg.WireApplicability = enabled
		a.c = &curate.Curator{
			St:   st,
			Cfg:  cfg,
			Loc:  time.UTC,
			Live: &curate.Live{},
			Lang: "zh-Hans",
		}
		st.Lock()
		st.S.Exits = &entry.Exits{Projects: []entry.KBProject{{ID: "orchard-alpha", Name: "Orchard Alpha"}}}
		st.S.Entries["e-base-01"] = &entry.Entry{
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
		st.S.Entries["e-base-02"] = &entry.Entry{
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
		st.S.Entries["e-base-03"] = &entry.Entry{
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
		a.c.Publish()
		st.Unlock()
		return a
	}

	bothCaps := []string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded}
	readyReader := testAppPerEntryWireReader(nil)

	offCases := []struct {
		name      string
		enabled   bool
		caps      []string
		reader    memsrc.WireEntriesReader
		readerKey string
	}{
		{"off_no_caps_ready_reader", false, nil, readyReader, "base-ready"},
		{"off_both_caps_ready_reader", false, bothCaps, readyReader, "base-ready"},
		{"on_no_caps_ready_reader", true, []string{"inbox_group"}, readyReader, "base-ready"},
		{"on_reincluded_only_ready_reader", true, []string{wire.HubCapabilityMemoryApplicabilityReincluded}, readyReader, "base-ready"},
		{"on_both_caps_default_non_correction_reader", true, bothCaps, nil, ""},
	}
	for _, tc := range offCases {
		t.Run(tc.name, func(t *testing.T) {
			a := buildBaselineApp(t, tc.enabled, tc.caps, tc.reader, tc.readerKey)
			res, _, err := a.memoryPage(memsrc.Params{
				Contribution: memorySourceID,
				Limit:        50,
				AsOfDay:      "2026-08-15",
			})
			if err != nil {
				t.Fatalf("memoryPage: %v", err)
			}
			gotRaw, err := json.Marshal(res)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if string(gotRaw) != wantBaselineJSON {
				t.Fatalf("%s JSON mismatch:\n got=%s\nwant=%s", tc.name, string(gotRaw), wantBaselineJSON)
			}
		})
	}

	// Positive control: all three gates true (switch on + Hub caps + ready per-entry reader) attaches triples
	// to all 3 curated entries while keeping the 3 pure synthetic profile:* entries without triples.
	aOn := buildBaselineApp(t, true, bothCaps, readyReader, "base-ready")
	resOn, _, err := aOn.memoryPage(memsrc.Params{
		Contribution: memorySourceID,
		Limit:        50,
		AsOfDay:      "2026-08-15",
	})
	if err != nil {
		t.Fatalf("memoryPage on: %v", err)
	}
	if len(resOn.Entries) != 6 {
		t.Fatalf("expected 6 entries (3 profile + 3 curated), got %d", len(resOn.Entries))
	}
	curatedWithTriples := 0
	for _, ent := range resOn.Entries {
		if strings.HasPrefix(ent.ID, "profile:") {
			if ent.Where != nil || ent.Who != nil || ent.When != nil {
				t.Errorf("pure synthetic %s must omit applicability blocks: %+v", ent.ID, ent)
			}
			continue
		}
		curatedWithTriples++
		if ent.Where == nil || ent.Who == nil || ent.When == nil {
			t.Errorf("entry %s missing attached applicability triple: %+v", ent.ID, ent)
		}
	}
	if curatedWithTriples != 3 {
		t.Fatalf("expected 3 curated entries with triples, got %d", curatedWithTriples)
	}
}

// TestAppWireApplicabilityConcurrentHotReloadReadsAndAudit exercises concurrent
// UpdateConfig toggles, memoryPage reads, warmMemoryPoolForSnapshot builds,
// wireApplicabilityFlags snapshots, and latestWireApplicabilityAudit / status
// queries under -race, verifying consistent per-call snapshots and zero torn pairs.
func TestAppWireApplicabilityConcurrentHotReloadReadsAndAudit(t *testing.T) {
	t.Setenv(curate.WireApplicabilityEnv, "")
	memsrc.ClearPagePoolCache()

	a := newWireApplicabilityTestApp(t, 24,
		[]string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded},
		testAppPerEntryWireReader(nil), "concurrent-reader")

	const iterations = 120
	var wg sync.WaitGroup
	errCh := make(chan string, 16)
	reportErr := func(msg string) {
		select {
		case errCh <- msg:
		default:
		}
	}

	// Writer goroutine flipping wire_applicability via UpdateConfig.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < iterations; i++ {
			raw := `{"wire_applicability":true}`
			if i%2 == 1 {
				raw = `{"wire_applicability":false}`
			}
			if err := a.UpdateConfig(json.RawMessage(raw)); err != nil {
				reportErr(fmt.Sprintf("UpdateConfig(%s): %v", raw, err))
				return
			}
		}
	}()

	// Reader goroutines asserting atomic flag invariant + consistent pages + race-free audit reads.
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				active, reincluded := a.wireApplicabilityFlags()
				if active != reincluded {
					reportErr(fmt.Sprintf("torn flags with both caps: active=%v reincluded=%v", active, reincluded))
					return
				}
				res, _, err := a.memoryPage(memsrc.Params{
					Contribution: memorySourceID,
					Limit:        20,
					AsOfDay:      "2026-08-15",
				})
				if err != nil {
					reportErr(fmt.Sprintf("memoryPage: %v", err))
					return
				}
				// Within one page, curated entries must either all carry triples or all omit them.
				sawWith, sawWithout := false, false
				for _, ent := range res.Entries {
					if strings.HasPrefix(ent.ID, "profile:") {
						continue
					}
					if ent.Where != nil {
						sawWith = true
					} else {
						sawWithout = true
					}
				}
				if sawWith && sawWithout {
					reportErr("mixed page: curated entries partially attached within one page")
					return
				}
				if audit := a.latestWireApplicabilityAudit(); audit != nil {
					if audit.Evaluated < 0 || audit.Attached > audit.Evaluated {
						reportErr(fmt.Sprintf("corrupt audit snapshot: %+v", audit))
						return
					}
				}
				_ = a.wireApplicabilityStatusLine()
			}
		}()
	}

	// Background pool warm goroutine running alongside config flips.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < iterations/2; i++ {
			snap := a.c.Live.Snapshot()
			if snap != nil && snap.State != nil {
				a.warmMemoryPoolForSnapshot(snap.State)
			}
		}
	}()

	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Fatal(msg)
	}
}

// TestWireApplicabilitySingleReadSelfProofAgainstTornFlags proves that a naive
// two-read implementation (reading wire_applicability twice per request) can
// observe the illegal torn pair (active=false, reincluded=true) when UpdateConfig
// flips the switch between the two reads, whereas app.wireApplicabilityFlags
// snapshots the switch once and can never return a torn pair.
func TestWireApplicabilitySingleReadSelfProofAgainstTornFlags(t *testing.T) {
	t.Setenv(curate.WireApplicabilityEnv, "")
	a := newWireApplicabilityTestApp(t, 2,
		[]string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded},
		nil, "")

	// Simulate an unprotected two-read sequence paused between read 1 and read 2:
	// read 1 sees false, UpdateConfig flips to true, read 2 sees true -> torn (false, true).
	tornActive := a.wireApplicabilityActive()
	if err := a.UpdateConfig(json.RawMessage(`{"wire_applicability":true}`)); err != nil {
		t.Fatalf("UpdateConfig(true): %v", err)
	}
	tornReincluded := a.wireHubReincluded()
	if !(!tornActive && tornReincluded) {
		t.Fatalf("self-proof control failed: expected split two-read to tear as (false, true), got (%v, %v)", tornActive, tornReincluded)
	}

	// By contrast, the protected single-read wireApplicabilityFlags never tears under either state.
	for _, want := range []bool{false, true} {
		raw := fmt.Sprintf(`{"wire_applicability":%t}`, want)
		if err := a.UpdateConfig(json.RawMessage(raw)); err != nil {
			t.Fatalf("UpdateConfig(%t): %v", want, err)
		}
		active, reincluded := a.wireApplicabilityFlags()
		if active != want || reincluded != want {
			t.Fatalf("wireApplicabilityFlags() = (%v, %v), want (%v, %v)", active, reincluded, want, want)
		}
	}
}

// TestAppWireApplicabilityAuditTracksPoolsSeparatelyAndMonotonicSnapshots verifies
// that distinct pools (for example, 4096B vs 16384B rooms) on the same snapshot
// coexist with their pool identities in status output without oscillating, and
// that a late audit write from an older snapshot sequence cannot overwrite a
// newer snapshot's counts.
func TestAppWireApplicabilityAuditTracksPoolsSeparatelyAndMonotonicSnapshots(t *testing.T) {
	t.Setenv(curate.WireApplicabilityEnv, "")
	memsrc.ClearPagePoolCache()

	a := newWireApplicabilityTestApp(t, 4,
		[]string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded},
		testAppPerEntryWireReader(nil), "multi-pool")
	if err := a.UpdateConfig(json.RawMessage(`{"wire_applicability":true}`)); err != nil {
		t.Fatalf("UpdateConfig(true): %v", err)
	}

	// Read two distinct resident-byte pools on snapshot 1.
	for _, room := range []int{4096, 16384} {
		if _, _, err := a.memoryPage(memsrc.Params{
			Contribution:  memorySourceID,
			Limit:         20,
			ResidentBytes: room,
			AsOfDay:       "2026-08-15",
		}); err != nil {
			t.Fatalf("memoryPage(%dB): %v", room, err)
		}
	}
	seq1, pools1 := a.latestWireApplicabilityPoolAudits()
	if seq1 != 1 || len(pools1) != 2 {
		t.Fatalf("expected snapshot=1 with 2 coexisting pools, got seq=%d pools=%+v", seq1, pools1)
	}
	status1 := a.wireApplicabilityStatusLine()
	for _, want := range []string{"snapshot=1", "standard/legacy/4096B:", "standard/legacy/16384B:"} {
		if !strings.Contains(status1, want) {
			t.Errorf("status1 %q missing %q", status1, want)
		}
	}

	// Publish snapshot 2 (add a 5th entry) and read once -> board advances to snapshot=2.
	a.c.St.Lock()
	a.c.St.S.Entries["e-botanical-extra"] = &entry.Entry{
		ID:     "e-botanical-extra",
		Facet:  entry.Workflow,
		Text:   "Stack cedar stakes beside the south greenhouse door",
		Status: entry.Stable,
		Count:  1,
		First:  "2026-08-01",
		Last:   "2026-08-11",
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "orchard-alpha"}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAgent, Ref: "agent/orchard-alpha-extra", Day: "2026-08-11",
			Workspace: "orchard-alpha", Space: "botanical",
		}},
	}
	a.c.Publish()
	a.c.St.Unlock()

	if _, _, err := a.memoryPage(memsrc.Params{
		Contribution:  memorySourceID,
		Limit:         20,
		ResidentBytes: 4096,
		AsOfDay:       "2026-08-15",
	}); err != nil {
		t.Fatalf("memoryPage snapshot 2: %v", err)
	}
	seq2, pools2 := a.latestWireApplicabilityPoolAudits()
	if seq2 != 2 || len(pools2) != 1 || pools2[0].Audit.Evaluated != 5 {
		t.Fatalf("expected snapshot=2 with 1 pool Evaluated=5, got seq=%d pools=%+v", seq2, pools2)
	}

	// A stale late write from snapshot 1 (same epoch) must NOT overwrite snapshot 2.
	curEpoch := a.wireAuditEpoch.Load()
	a.recordWireApplicabilityAudit(curEpoch, 1, "standard/legacy/4096B", &memsrc.WireApplicabilityAudit{Evaluated: 999, Attached: 999})
	seqAfter, poolsAfter := a.latestWireApplicabilityPoolAudits()
	if seqAfter != 2 || len(poolsAfter) != 1 || poolsAfter[0].Audit.Evaluated != 5 {
		t.Fatalf("stale snapshot=1 write clobbered snapshot=2: seq=%d pools=%+v", seqAfter, poolsAfter)
	}

	// Cross-epoch older-snapshot write ({epoch: curEpoch+1, snapSeq: 1} against
	// board {epoch: curEpoch, snapSeq: 2}) must ALSO be rejected because
	// Snapshot.Seq is globally monotonic across epochs.
	a.recordWireApplicabilityAudit(curEpoch+1, 1, "standard/legacy/4096B", &memsrc.WireApplicabilityAudit{Evaluated: 888, Attached: 888})
	seqCross, poolsCross := a.latestWireApplicabilityPoolAudits()
	if seqCross != 2 || len(poolsCross) != 1 || poolsCross[0].Audit.Evaluated != 5 || poolsCross[0].Audit.Attached != 5 {
		t.Fatalf("cross-epoch older-snapshot write regressed board: seq=%d pools=%+v", seqCross, poolsCross)
	}

	// Mutating returned pool audits must NOT affect the stored immutable board.
	poolsAfter[0].Audit.Evaluated = 777
	poolsAfter[0].Audit.NoSendIDs = append(poolsAfter[0].Audit.NoSendIDs, "mutated-id")
	if latest := a.latestWireApplicabilityAudit(); latest == nil || latest.Evaluated != 5 || len(latest.NoSendIDs) != 0 {
		t.Fatalf("mutating reader copy affected stored board: %+v", latest)
	}

	// Clearing the board bumps the epoch so a pre-invalidation in-flight write cannot resurrect it.
	a.clearWireApplicabilityAudit()
	if latest := a.latestWireApplicabilityAudit(); latest != nil {
		t.Fatalf("expected nil latest audit after clear, got %+v", latest)
	}
	a.recordWireApplicabilityAudit(curEpoch, 2, "standard/legacy/4096B", &memsrc.WireApplicabilityAudit{Evaluated: 5, Attached: 5})
	if latest := a.latestWireApplicabilityAudit(); latest != nil {
		t.Fatalf("stale pre-clear epoch write resurrected cleared board: %+v", latest)
	}

	// Epoch read before a new Publish + clear: a write carrying (oldEpoch, newSeq=3)
	// must be rejected, and the next real read must record snapshot 3 normally.
	a.c.OnPublish = func(*store.State) { a.invalidateMemoryCaches() }
	prePublishEpoch := a.wireAuditEpoch.Load()
	a.c.St.Lock()
	a.c.St.S.Entries["e-botanical-third"] = &entry.Entry{
		ID:     "e-botanical-third",
		Facet:  entry.Workflow,
		Text:   "Label grafted quince scions in the east cold frame",
		Status: entry.Stable,
		Count:  1,
		First:  "2026-08-01",
		Last:   "2026-08-12",
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "orchard-alpha"}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAgent, Ref: "agent/orchard-alpha-third", Day: "2026-08-12",
			Workspace: "orchard-alpha", Space: "botanical",
		}},
	}
	a.c.Publish()
	a.c.St.Unlock()

	if snap3 := a.c.Live.Snapshot(); snap3 == nil || snap3.Seq != 3 {
		t.Fatalf("expected published snapshot seq=3, got %+v", snap3)
	}
	if a.wireAuditEpoch.Load() <= prePublishEpoch {
		t.Fatalf("expected OnPublish invalidation to bump wireAuditEpoch past %d, got %d", prePublishEpoch, a.wireAuditEpoch.Load())
	}
	if latest := a.latestWireApplicabilityAudit(); latest != nil {
		t.Fatalf("expected cleared audit board immediately after Publish, got %+v", latest)
	}
	a.recordWireApplicabilityAudit(prePublishEpoch, 3, "standard/legacy/4096B", &memsrc.WireApplicabilityAudit{Evaluated: 666, Attached: 666})
	if latest := a.latestWireApplicabilityAudit(); latest != nil {
		t.Fatalf("old-epoch new-snapshot write must be rejected, got %+v", latest)
	}
	if _, _, err := a.memoryPage(memsrc.Params{
		Contribution:  memorySourceID,
		Limit:         20,
		ResidentBytes: 4096,
		AsOfDay:       "2026-08-15",
	}); err != nil {
		t.Fatalf("memoryPage snapshot 3: %v", err)
	}
	seq3, pools3 := a.latestWireApplicabilityPoolAudits()
	if seq3 != 3 || len(pools3) != 1 || pools3[0].Pool != "standard/legacy/4096B" || pools3[0].SnapshotSeq != 3 || pools3[0].Audit.Evaluated != 6 || pools3[0].Audit.Attached != 6 {
		t.Fatalf("expected snapshot=3 with 1 pool Evaluated=6 Attached=6, got seq=%d pools=%+v", seq3, pools3)
	}
}

// TestAppWireApplicabilityStatusExcludesNonServingPoolWhenSelfcardAtlasActive verifies
// that when selfcard_atlas is enabled, warmMemoryPoolForSnapshot
// still warms the shared wireBacking=true poolBase (so the first self-card surface read
// hits the poolBase cache with zero cold rebuild) while skipping audit board
// publication for the non-serving standard pool so enkeep_rerun_status lists
// only the self-card pool actually served to the Hub.
func TestAppWireApplicabilityStatusExcludesNonServingPoolWhenSelfcardAtlasActive(t *testing.T) {
	t.Setenv(curate.WireApplicabilityEnv, "")
	t.Setenv(curate.SelfcardAtlasEnv, "")
	memsrc.ClearPagePoolCache()

	a := newWireApplicabilityTestApp(t, 4,
		[]string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded},
		testAppPerEntryWireReader(nil), "w2-status-only")
	a.asOfDay = "2026-08-15"
	if err := a.UpdateConfig(json.RawMessage(`{"wire_applicability":true,"selfcard_atlas":true}`)); err != nil {
		t.Fatalf("UpdateConfig(wire+w2): %v", err)
	}

	snap := a.c.Live.Snapshot()
	if snap == nil || snap.State == nil {
		t.Fatal("expected initial snapshot")
	}

	// Background warm populates the shared wireBacking=true poolBase once,
	// without recording a non-serving standard pool onto the audit board.
	_, _, buildsBefore := memsrc.PagePoolCacheStats()
	a.warmMemoryPoolForSnapshot(snap.State)
	_, _, buildsAfterWarm := memsrc.PagePoolCacheStats()
	if buildsAfterWarm != buildsBefore+1 {
		t.Fatalf("warm must build poolBase once: before=%d after=%d", buildsBefore, buildsAfterWarm)
	}
	if _, poolsBefore := a.latestWireApplicabilityPoolAudits(); len(poolsBefore) != 0 {
		t.Fatalf("warm under selfcard_atlas must not record non-serving pool, got %+v", poolsBefore)
	}
	if stBefore := a.wireApplicabilityStatusLine(); strings.Contains(stBefore, "standard/") || !strings.Contains(stBefore, "no snapshot evaluated yet") {
		t.Fatalf("unexpected pre-serve status under selfcard_atlas: %q", stBefore)
	}

	// First Hub self-card surface page hits the warmed poolBase (zero additional cold
	// poolBase build) and records only the serving w2/legacy/4096B pool.
	if _, _, err := a.memoryPage(memsrc.Params{
		Contribution:  memorySourceID,
		Limit:         20,
		ResidentBytes: 4096,
	}); err != nil {
		t.Fatalf("memoryPage under selfcard_atlas: %v", err)
	}
	_, _, buildsAfterServe := memsrc.PagePoolCacheStats()
	if buildsAfterServe != buildsAfterWarm {
		t.Fatalf("first self-card surface read missed warmed poolBase cache: afterWarm=%d afterServe=%d", buildsAfterWarm, buildsAfterServe)
	}
	surfacePoolSeq, surfacePools := a.latestWireApplicabilityPoolAudits()
	if surfacePoolSeq != 1 || len(surfacePools) != 1 || surfacePools[0].Pool != "w2/legacy/4096B" {
		t.Fatalf("expected single serving pool w2/legacy/4096B on snapshot=1, got seq=%d pools=%+v", surfacePoolSeq, surfacePools)
	}

	// A subsequent background warm still reuses poolBase and does not add standard/... beside w2/....
	a.warmMemoryPoolForSnapshot(snap.State)
	_, _, buildsAfterWarm2 := memsrc.PagePoolCacheStats()
	if buildsAfterWarm2 != buildsAfterWarm {
		t.Fatalf("repeat warm rebuilt poolBase unexpectedly: afterWarm=%d afterWarm2=%d", buildsAfterWarm, buildsAfterWarm2)
	}
	seqAfter, poolsAfter := a.latestWireApplicabilityPoolAudits()
	if seqAfter != 1 || len(poolsAfter) != 1 || poolsAfter[0].Pool != "w2/legacy/4096B" {
		t.Fatalf("post-serve warm leaked non-serving pool: seq=%d pools=%+v", seqAfter, poolsAfter)
	}
	stAfter := a.wireApplicabilityStatusLine()
	if !strings.Contains(stAfter, "w2/legacy/4096B:") || strings.Contains(stAfter, "standard/") {
		t.Fatalf("status under selfcard_atlas must list only w2/legacy/4096B, got %q", stAfter)
	}
}

// TestAppWirePlaceIndexSwapAndOffModeByteIdentical verifies that swapping the
// app's immutable WirePlaceIndex takes effect on the next memoryPage without
// cache bleed while wire_applicability=false ignores the index completely.
func TestAppWirePlaceIndexSwapAndOffModeByteIdentical(t *testing.T) {
	t.Setenv(curate.WireApplicabilityEnv, "")
	memsrc.ClearPagePoolCache()

	a := newWireApplicabilityTestApp(t, 1,
		[]string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded},
		testAppPerEntryWireReader(nil), "place-idx-swap")
	a.asOfDay = "2026-08-15"

	a.c.St.Lock()
	a.c.St.S.Entries["e-botanical-000"].Scopes = []entry.Scope{{Kind: entry.ScopeProject, Name: "orchard-wt"}}
	a.c.St.S.Entries["e-botanical-000"].Evidence[0].Workspace = "orchard-wt"
	a.c.Publish()
	a.c.St.Unlock()

	idx1 := memsrc.BuildWirePlaceIndex(
		[]entry.KBProject{{ID: "orchard-alpha", Name: "Orchard Alpha"}},
		map[string][]string{"orchard-alpha": {"/work/orchard-wt"}},
		nil, nil,
	)
	idx2 := memsrc.BuildWirePlaceIndex(
		[]entry.KBProject{{ID: "orchard-beta", Name: "Orchard Beta"}},
		map[string][]string{"orchard-beta": {"/work/orchard-wt"}},
		nil, nil,
	)

	// Off mode must be byte-for-byte identical with nil vs populated WirePlaceIndex.
	resOffNil, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 20})
	if err != nil {
		t.Fatalf("off nil idx: %v", err)
	}
	a.setWirePlaceIndex(idx1)
	resOffIdx, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 20})
	if err != nil {
		t.Fatalf("off populated idx: %v", err)
	}
	bOffNil, _ := json.Marshal(resOffNil)
	bOffIdx, _ := json.Marshal(resOffIdx)
	if !bytes.Equal(bOffNil, bOffIdx) {
		t.Fatalf("off mode drifted when WirePlaceIndex populated:\nnil=%s\nidx=%s", string(bOffNil), string(bOffIdx))
	}

	// Enable wire_applicability (syncs published state projects when turning on),
	// then install idx1 and verify orchard-wt -> orchard-alpha alignment.
	if err := a.UpdateConfig(json.RawMessage(`{"wire_applicability":true}`)); err != nil {
		t.Fatalf("UpdateConfig(true): %v", err)
	}
	a.setWirePlaceIndex(idx1)
	res1, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 20})
	if err != nil {
		t.Fatalf("on idx1: %v", err)
	}
	findEntry := func(res memsrc.Result, id string) (memsrc.Entry, bool) {
		for _, ent := range res.Entries {
			if ent.ID == id {
				return ent, true
			}
		}
		return memsrc.Entry{}, false
	}
	if ent, ok := findEntry(res1, "e-botanical-000"); !ok || ent.Where == nil || len(ent.Where.Places) != 1 || ent.Where.Places[0].ID != "orchard-alpha" {
		t.Fatalf("idx1 entry where = %+v, want project:orchard-alpha", ent)
	}

	// Swap atomic WirePlaceIndex -> idx2 takes effect immediately on next page (cache key includes index version).
	a.setWirePlaceIndex(idx2)
	res2, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 20})
	if err != nil {
		t.Fatalf("on idx2: %v", err)
	}
	if ent, ok := findEntry(res2, "e-botanical-000"); !ok || ent.Where == nil || len(ent.Where.Places) != 1 || ent.Where.Places[0].ID != "orchard-beta" {
		t.Fatalf("idx2 entry where = %+v, want project:orchard-beta", ent)
	}
}
