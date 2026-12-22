package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitaudit"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

func synthGlobalRule(t *testing.T, id, text string, timeBound *entry.ClaimTime) *entry.Entry {
	t.Helper()
	mainRow := entry.ClaimCoord{
		S: entry.SrcAssistant, RK: "chats",
		Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user",
	}
	e := &entry.Entry{
		ID: id, Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
		Text: text, Choice: text, Count: 3, First: "2026-12-01", Last: "2026-12-05",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-" + id, Day: "2026-12-01",
			SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
			Role: "user", Who: entry.WhoSelf, Quote: text,
		}},
	}
	e.Claims = buildAppClaims(t, e,
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true, T: timeBound},
		[]entry.ClaimCoord{mainRow},
	)
	return e
}

// TestAppMidRequestHotReloadSingleSnapshotAndNoCachePoisoning verifies that
// when claims_read is hot-reloaded mid-request right after the single entry
// snapshot, the in-flight request (memoryPageCtx, exitTraces, and self-card
// surface freeze) finishes consistently with its entry snapshot AND never
// poisons caches under the new generation's key.
func TestAppMidRequestHotReloadSingleSnapshotAndNoCachePoisoning(t *testing.T) {
	t.Setenv(curate.ClaimsReadEnv, "")
	memsrc.ClearPagePoolCache()

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	eExp := synthGlobalRule(t, "synth-s1-exp", "Store dormant tubers in dry peat", &entry.ClaimTime{U: "2026-12-10"})
	eAct := synthGlobalRule(t, "synth-s1-act", "Rinse seed trays before planting", nil)
	st.S.Entries[eExp.ID] = eExp
	st.S.Entries[eAct.ID] = eAct
	st.S.ActiveDays = []string{"2026-12-15"}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	cfg := curate.Defaults()
	cfg.ClaimsRead = curate.ClaimsReadOn
	a.c = &curate.Curator{
		St: st, Cfg: cfg, Loc: time.UTC, Live: &curate.Live{},
		Now: func() time.Time { return time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC) },
	}
	a.c.Publish()

	hasID := func(res memsrc.Result, id string) bool {
		for _, ent := range res.Entries {
			if ent.ID == id {
				return true
			}
		}
		return false
	}
	pageParams := memsrc.Params{Contribution: memorySourceID, Limit: 50, ResidentBytes: 4096, AsOfDay: "2026-12-15"}

	// 1. memoryPageCtx: hot-reload on -> off immediately after entry snapshot.
	var flipped atomic.Bool
	a.onAfterClaimsSnapshot = func() {
		if flipped.CompareAndSwap(false, true) {
			if err := a.UpdateConfig(json.RawMessage(`{"claims_read":"off"}`)); err != nil {
				t.Errorf("mid-request UpdateConfig(off): %v", err)
			}
		}
	}
	inFlightPage, _, err := a.memoryPageCtx(context.Background(), pageParams)
	if err != nil {
		t.Fatalf("in-flight memoryPageCtx: %v", err)
	}
	a.onAfterClaimsSnapshot = nil
	if !flipped.Load() {
		t.Fatal("precondition failed: onAfterClaimsSnapshot hook did not fire")
	}
	if hasID(inFlightPage, eExp.ID) || !hasID(inFlightPage, eAct.ID) {
		t.Fatalf("in-flight memoryPageCtx must finish with entry snapshot (on): exp=%v act=%v",
			hasID(inFlightPage, eExp.ID), hasID(inFlightPage, eAct.ID))
	}
	// Very next request MUST reflect new "off" mode with zero stale cache poisoning.
	nextPage, _, err := a.memoryPageCtx(context.Background(), pageParams)
	if err != nil {
		t.Fatalf("post-flip memoryPageCtx: %v", err)
	}
	if !hasID(nextPage, eExp.ID) || !hasID(nextPage, eAct.ID) {
		t.Fatalf("post-flip memoryPageCtx under off was poisoned by in-flight on cache: exp=%v act=%v",
			hasID(nextPage, eExp.ID), hasID(nextPage, eAct.ID))
	}

	// 2. exitTraces: hot-reload on -> off mid-trace finishes with entry snapshot ("on")
	// and subsequent trace reflects "off".
	if err := a.UpdateConfig(json.RawMessage(`{"claims_read":"on"}`)); err != nil {
		t.Fatal(err)
	}
	var traceFlipped atomic.Bool
	a.onAfterClaimsSnapshot = func() {
		if traceFlipped.CompareAndSwap(false, true) {
			if err := a.UpdateConfig(json.RawMessage(`{"claims_read":"off"}`)); err != nil {
				t.Errorf("mid-trace UpdateConfig(off): %v", err)
			}
		}
	}
	_, tracesInFlight := a.exitTraces(st.S)
	a.onAfterClaimsSnapshot = nil
	if !traceFlipped.Load() {
		t.Fatal("precondition failed: exitTraces did not trigger onAfterClaimsSnapshot hook")
	}
	findTraceReason := func(items []entry.ExitTraceItem, id string) (string, bool) {
		for _, it := range items {
			if it.ID == id {
				return it.ExcludeReason, true
			}
		}
		return "", false
	}
	if reason, ok := findTraceReason(tracesInFlight, eExp.ID); !ok || reason != entry.ExitReasonApplicabilityExpired {
		t.Fatalf("in-flight exitTraces(on) for %s = (%q, ok=%v), want %q", eExp.ID, reason, ok, entry.ExitReasonApplicabilityExpired)
	}
	_, tracesAfter := a.exitTraces(st.S)
	if reason, ok := findTraceReason(tracesAfter, eExp.ID); !ok || reason != "" {
		t.Fatalf("post-flip exitTraces(off) for %s = (%q, ok=%v), want empty exclude reason", eExp.ID, reason, ok)
	}
}

// TestAppUpdateConfigNormalizedClaimsReadNoOpDoesNotInvalidateCache verifies that
// updating claims_read from "" to "off" (or "OFF") is a normalized no-op and
// MUST NOT bump memCacheGeneration.
func TestAppUpdateConfigNormalizedClaimsReadNoOpDoesNotInvalidateCache(t *testing.T) {
	t.Setenv(curate.ClaimsReadEnv, "")
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = &curate.Curator{St: st, Cfg: curate.Defaults(), Loc: time.UTC, Live: &curate.Live{}}
	a.c.Publish()

	gen0 := a.memCacheGeneration()
	if err := a.UpdateConfig(json.RawMessage(`{"claims_read":"off"}`)); err != nil {
		t.Fatalf("UpdateConfig(off): %v", err)
	}
	if got := a.memCacheGeneration(); got != gen0 {
		t.Fatalf("normalized no-op \"\" -> \"off\" bumped memCache.gen: %d -> %d", gen0, got)
	}
	if err := a.UpdateConfig(json.RawMessage(`{"claims_read":"OFF"}`)); err != nil {
		t.Fatalf("UpdateConfig(OFF): %v", err)
	}
	if got := a.memCacheGeneration(); got != gen0 {
		t.Fatalf("normalized no-op \"off\" -> \"OFF\" bumped memCache.gen: %d -> %d", gen0, got)
	}
	if err := a.UpdateConfig(json.RawMessage(`{"claims_read":"on"}`)); err != nil {
		t.Fatalf("UpdateConfig(on): %v", err)
	}
	if got := a.memCacheGeneration(); got <= gen0 {
		t.Fatalf("real change \"off\" -> \"on\" must bump memCache.gen: %d -> %d", gen0, got)
	}
}

// TestAppShadowZeroDiskReadsAndZeroStatCalls verifies that under both "off"
// and "shadow", correctionLogStat, buildSharedClaimsInputWithStat,
// memoryPageCtx, and selfCardSlotInputsFromStateWithSharedClaims perform ZERO
// os.Stat calls and ZERO correction-log reads (with a positive control under
// "on").
func TestAppShadowZeroDiskReadsAndZeroStatCalls(t *testing.T) {
	t.Setenv(curate.ClaimsReadEnv, "")
	memsrc.ClearPagePoolCache()

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := synthGlobalRule(t, "synth-s4-1", "Label ceramic seed markers", nil)
	st.S.Entries[e.ID] = e
	st.S.ActiveDays = []string{"2026-12-15"}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	ev := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At: "2026-12-02T00:00:00Z", Type: settle.ApplicabilityNotHere,
		Group: e.ID, Dimension: settle.CorrectionDimensionPlace,
		Place: &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
		By:    settle.ApplicabilityByUser,
		Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/u-s4", Day: "2026-12-02", N: 1},
	})
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{ev}); err != nil {
		t.Fatal(err)
	}

	var statCalls atomic.Int64
	countingStat := func(p string) (os.FileInfo, error) {
		statCalls.Add(1)
		return os.Stat(p)
	}

	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.statCorrectionLog = countingStat
	a.c = &curate.Curator{St: st, Cfg: curate.Defaults(), Loc: time.UTC, Live: &curate.Live{}}
	a.c.Publish()

	for _, mode := range []string{curate.ClaimsReadOff, curate.ClaimsReadShadow} {
		statCalls.Store(0)
		if err := a.UpdateConfig(json.RawMessage(`{"claims_read":"` + mode + `"}`)); err != nil {
			t.Fatal(err)
		}
		if sz, mod := a.correctionLogStat(mode); sz != 0 || mod != 0 {
			t.Fatalf("%s correctionLogStat = (%d, %d), want (0, 0)", mode, sz, mod)
		}
		claimsIn := buildSharedClaimsInputWithStat(st.S, dir, mode, nil, nil, false, countingStat)
		if claimsIn.CorrectionsLoaded {
			t.Fatalf("mode %s loaded correction log unexpectedly", mode)
		}
		if _, _, err := a.memoryPageCtx(context.Background(), memsrc.Params{
			Contribution: memorySourceID, Limit: 50, ResidentBytes: 4096, AsOfDay: "2026-12-15",
		}); err != nil {
			t.Fatalf("%s memoryPageCtx: %v", mode, err)
		}
		_ = selfCardSlotInputsFromStateWithSharedClaims(st.S, dir, "2026-12-15", claimsIn, nil)
		if statCalls.Load() != 0 {
			t.Fatalf("mode %s performed %d os.Stat calls on correction log, want 0", mode, statCalls.Load())
		}
	}

	// Positive control under "on": both stat and correction-log loading are exercised.
	statCalls.Store(0)
	if err := a.UpdateConfig(json.RawMessage(`{"claims_read":"on"}`)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.memoryPageCtx(context.Background(), memsrc.Params{
		Contribution: memorySourceID, Limit: 50, ResidentBytes: 4096, AsOfDay: "2026-12-15",
	}); err != nil {
		t.Fatalf("on memoryPageCtx: %v", err)
	}
	claimsOn := buildSharedClaimsInputWithStat(st.S, dir, curate.ClaimsReadOn, nil, nil, false, countingStat)
	_ = selfCardSlotInputsFromStateWithSharedClaims(st.S, dir, "2026-12-15", claimsOn, nil)
	if statCalls.Load() == 0 || !claimsOn.CorrectionsLoaded {
		t.Fatalf("positive control under on failed: statCalls=%d correctionsLoaded=%v, want >0 and true",
			statCalls.Load(), claimsOn.CorrectionsLoaded)
	}
}

// TestOfflineCLIsClaimsReadFlagEnvDefaultAndPrecedence verifies all four
// offline commands (exit-audit, exit-gate, exits, applicability-import) across
// all three claims_read sources (default, env, flag), flag-over-env precedence,
// strict non-zero errors on unknown flag or env values, removal of -config /
// <state-dir>/config.json persistence, and explicit claims_audit=not_applicable
// when exit-audit runs under off or shadow.
func TestOfflineCLIsClaimsReadFlagEnvDefaultAndPrecedence(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := synthGlobalRule(t, "synth-cli-1", "Store dry beans in glass jars", nil)
	st.S.Entries[e.ID] = e
	st.S.ActiveDays = []string{"2026-12-15"}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	stateFile := filepath.Join(dir, "state.json")
	inPath := writeSynthJSON(t, map[string]any{
		"events": []map[string]any{{
			"label":     "proj-excl",
			"entry":     e.ID,
			"type":      "not_applicable_here",
			"dimension": "place",
			"place":     map[string]any{"system": "persona", "project": "project-compost"},
			"by":        "user",
			"basis":     userBasis("chats/synth-cli-u1"),
		}},
	})

	captureCLI := func(t *testing.T, fn func() error) (stdoutStr, stderrStr string, runErr error) {
		t.Helper()
		outFile, err := os.CreateTemp(t.TempDir(), "stdout-*")
		if err != nil {
			t.Fatal(err)
		}
		errFile, err := os.CreateTemp(t.TempDir(), "stderr-*")
		if err != nil {
			outFile.Close()
			t.Fatal(err)
		}
		origOut, origErr := os.Stdout, os.Stderr
		os.Stdout, os.Stderr = outFile, errFile
		runErr = fn()
		os.Stdout, os.Stderr = origOut, origErr
		_ = outFile.Close()
		_ = errFile.Close()
		outB, err := os.ReadFile(outFile.Name())
		if err != nil {
			t.Fatal(err)
		}
		errB, err := os.ReadFile(errFile.Name())
		if err != nil {
			t.Fatal(err)
		}
		return string(outB), string(errB), runErr
	}
	firstLine := func(s string) string {
		line, _, _ := strings.Cut(strings.TrimRight(s, "\r\n"), "\n")
		return line
	}

	// 1. All 4 commands x 3 sources (default, env, flag) with hand-written expectations.
	t.Run("exit_audit_three_sources", func(t *testing.T) {
		cases := []struct {
			name        string
			env         string
			flagArgs    []string
			wantMode    string
			wantSource  string
			wantStatus  string
			wantReason  string
			wantStderr1 string
		}{
			{
				name:        "default_on",
				env:         "",
				wantMode:    "on",
				wantSource:  "default",
				wantStatus:  "evaluated",
				wantReason:  "",
				wantStderr1: "audited with claims_read=on (source: default)",
			},
			{
				name:        "env_shadow",
				env:         "shadow",
				wantMode:    "shadow",
				wantSource:  "env",
				wantStatus:  "not_applicable",
				wantReason:  "claims_read=shadow",
				wantStderr1: "audited with claims_read=shadow (source: env)",
			},
			{
				name:        "flag_off",
				env:         "",
				flagArgs:    []string{"-claims-read", "off"},
				wantMode:    "off",
				wantSource:  "flag",
				wantStatus:  "not_applicable",
				wantReason:  "claims_read=off",
				wantStderr1: "audited with claims_read=off (source: flag)",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv(curate.ClaimsReadEnv, tc.env)
				args := append([]string{"-state", dir, "-today", "2026-12-15", "-lang", "en", "-resident-bytes", "4096"}, tc.flagArgs...)
				outStr, errStr, err := captureCLI(t, func() error { return exitAuditCmd(args) })
				if err != nil {
					t.Fatalf("exitAuditCmd(%v): %v\nstderr=%s", args, err, errStr)
				}
				if got := firstLine(errStr); got != tc.wantStderr1 {
					t.Fatalf("stderr first line = %q, want %q", got, tc.wantStderr1)
				}
				var rep exitaudit.Report
				if err := json.Unmarshal([]byte(outStr), &rep); err != nil {
					t.Fatalf("decode exit-audit JSON: %v\n%s", err, outStr)
				}
				if !rep.Pass || rep.ClaimsRead != tc.wantMode || rep.ClaimsReadSource != tc.wantSource {
					t.Fatalf("exit-audit head = (pass=%v mode=%q source=%q), want (true, %q, %q)",
						rep.Pass, rep.ClaimsRead, rep.ClaimsReadSource, tc.wantMode, tc.wantSource)
				}
				if rep.ClaimsAudit == nil || rep.ClaimsAudit.Status != tc.wantStatus || rep.ClaimsAudit.Reason != tc.wantReason {
					t.Fatalf("exit-audit claims_audit = %+v, want status=%q reason=%q",
						rep.ClaimsAudit, tc.wantStatus, tc.wantReason)
				}
				if tc.name == "default_on" {
					hasHistoryNotSeen := false
					for _, ns := range rep.NotSeen {
						if strings.HasPrefix(ns, "history_lane_projection:") {
							hasHistoryNotSeen = true
							break
						}
					}
					if !hasHistoryNotSeen {
						t.Fatalf("exit-audit NotSeen missing history_lane_projection: %v", rep.NotSeen)
					}
				}
				if tc.name == "flag_off" {
					caJSON, err := json.Marshal(rep.ClaimsAudit)
					if err != nil {
						t.Fatal(err)
					}
					const wantOffClaimsAuditJSON = `{"status":"not_applicable","reason":"claims_read=off"}`
					if string(caJSON) != wantOffClaimsAuditJSON ||
						!strings.Contains(outStr, `"claims_audit": {`) ||
						!strings.Contains(outStr, `"status": "not_applicable"`) ||
						!strings.Contains(outStr, `"reason": "claims_read=off"`) {
						t.Fatalf("exit-audit -claims-read off claims_audit JSON = %s, want %s\nfull:\n%s", caJSON, wantOffClaimsAuditJSON, outStr)
					}
				}
			})
		}
	})

	t.Run("exit_gate_three_sources", func(t *testing.T) {
		cases := []struct {
			name        string
			env         string
			flagArgs    []string
			wantMode    string
			wantSource  string
			wantStderr1 string
		}{
			{
				name:        "default_on",
				env:         "",
				wantMode:    "on",
				wantSource:  "default",
				wantStderr1: "audited with claims_read=on (source: default)",
			},
			{
				name:        "env_shadow",
				env:         "shadow",
				wantMode:    "shadow",
				wantSource:  "env",
				wantStderr1: "audited with claims_read=shadow (source: env)",
			},
			{
				name:        "flag_off",
				env:         "",
				flagArgs:    []string{"-claims-read", "off"},
				wantMode:    "off",
				wantSource:  "flag",
				wantStderr1: "audited with claims_read=off (source: flag)",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv(curate.ClaimsReadEnv, tc.env)
				args := append([]string{"-state", dir, "-lang", "en", "-today", "2026-12-15"}, tc.flagArgs...)
				outStr, errStr, err := captureCLI(t, func() error { return exitGateCmd(args) })
				if err != nil {
					t.Fatalf("exitGateCmd(%v): %v\nstderr=%s", args, err, errStr)
				}
				if got := firstLine(errStr); got != tc.wantStderr1 {
					t.Fatalf("stderr first line = %q, want %q", got, tc.wantStderr1)
				}
				var rep memsrc.ExitGateReport
				if err := json.Unmarshal([]byte(outStr), &rep); err != nil {
					t.Fatalf("decode exit-gate JSON: %v\n%s", err, outStr)
				}
				if !rep.Pass || rep.ClaimsRead != tc.wantMode || rep.ClaimsReadSource != tc.wantSource {
					t.Fatalf("exit-gate head = (pass=%v mode=%q source=%q), want (true, %q, %q)",
						rep.Pass, rep.ClaimsRead, rep.ClaimsReadSource, tc.wantMode, tc.wantSource)
				}
			})
		}
	})

	t.Run("exits_three_sources", func(t *testing.T) {
		cases := []struct {
			name        string
			env         string
			flagArgs    []string
			wantStdout1 string
		}{
			{name: "default_off", env: "", wantStdout1: "claims_read: off (source: default)"},
			{name: "env_shadow", env: "shadow", wantStdout1: "claims_read: shadow (source: env)"},
			{name: "flag_on", env: "", flagArgs: []string{"-claims-read", "on"}, wantStdout1: "claims_read: on (source: flag)"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv(curate.ClaimsReadEnv, tc.env)
				outDir := filepath.Join(t.TempDir(), "out")
				args := append([]string{"-state", stateFile, "-out", outDir, "-lang", "en"}, tc.flagArgs...)
				outStr, errStr, err := captureCLI(t, func() error { return exitsCmd(args) })
				if err != nil {
					t.Fatalf("exitsCmd(%v): %v\nstderr=%s", args, err, errStr)
				}
				if got := firstLine(outStr); got != tc.wantStdout1 {
					t.Fatalf("exits stdout first line = %q, want %q\nfull:\n%s", got, tc.wantStdout1, outStr)
				}
			})
		}
	})

	t.Run("applicability_import_three_sources", func(t *testing.T) {
		cases := []struct {
			name       string
			env        string
			flagArgs   []string
			wantMode   string
			wantSource string
		}{
			{name: "default_off", env: "", wantMode: "off", wantSource: "default"},
			{name: "env_shadow", env: "shadow", wantMode: "shadow", wantSource: "env"},
			{name: "flag_on", env: "", flagArgs: []string{"-claims-read", "on"}, wantMode: "on", wantSource: "flag"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv(curate.ClaimsReadEnv, tc.env)
				args := append([]string{"-state", dir, "-in", inPath, "-day", "2026-12-15"}, tc.flagArgs...)
				outStr, errStr, err := captureCLI(t, func() error { return applicabilityImportCmd(args) })
				if err != nil {
					t.Fatalf("applicabilityImportCmd(%v): %v\nstderr=%s", args, err, errStr)
				}
				var rep applicabilityImportReport
				if err := json.Unmarshal([]byte(outStr), &rep); err != nil {
					t.Fatalf("decode applicability-import JSON: %v\n%s", err, outStr)
				}
				if rep.ClaimsRead != tc.wantMode || rep.ClaimsReadSource != tc.wantSource {
					t.Fatalf("applicability-import mode/source = (%q, %q), want (%q, %q)",
						rep.ClaimsRead, rep.ClaimsReadSource, tc.wantMode, tc.wantSource)
				}
			})
		}
	})

	// 2. Flag overrides ENKEEP_CLAIMS_READ across all four commands.
	t.Run("flag_overrides_env", func(t *testing.T) {
		t.Setenv(curate.ClaimsReadEnv, "off")
		outAudit, errAudit, err := captureCLI(t, func() error {
			return exitAuditCmd([]string{"-state", dir, "-today", "2026-12-15", "-lang", "en", "-resident-bytes", "4096", "-claims-read", "on"})
		})
		if err != nil {
			t.Fatalf("exitAuditCmd(flag over env): %v", err)
		}
		if got := firstLine(errAudit); got != "audited with claims_read=on (source: flag)" {
			t.Fatalf("exit-audit stderr = %q, want audited with claims_read=on (source: flag)", got)
		}
		var auditRep exitaudit.Report
		if err := json.Unmarshal([]byte(outAudit), &auditRep); err != nil {
			t.Fatal(err)
		}
		if auditRep.ClaimsRead != "on" || auditRep.ClaimsReadSource != "flag" || auditRep.ClaimsAudit == nil || auditRep.ClaimsAudit.Status != "evaluated" {
			t.Fatalf("exit-audit flag over env mismatch: mode=%q source=%q claims_audit=%+v", auditRep.ClaimsRead, auditRep.ClaimsReadSource, auditRep.ClaimsAudit)
		}

		outGate, errGate, err := captureCLI(t, func() error {
			return exitGateCmd([]string{"-state", dir, "-lang", "en", "-today", "2026-12-15", "-claims-read", "on"})
		})
		if err != nil {
			t.Fatalf("exitGateCmd(flag over env): %v", err)
		}
		if got := firstLine(errGate); got != "audited with claims_read=on (source: flag)" {
			t.Fatalf("exit-gate stderr = %q, want audited with claims_read=on (source: flag)", got)
		}
		var gateRep memsrc.ExitGateReport
		if err := json.Unmarshal([]byte(outGate), &gateRep); err != nil {
			t.Fatal(err)
		}
		if gateRep.ClaimsRead != "on" || gateRep.ClaimsReadSource != "flag" {
			t.Fatalf("exit-gate flag over env mismatch: mode=%q source=%q", gateRep.ClaimsRead, gateRep.ClaimsReadSource)
		}

		outExits, _, err := captureCLI(t, func() error {
			return exitsCmd([]string{"-state", stateFile, "-out", filepath.Join(t.TempDir(), "out"), "-lang", "en", "-claims-read", "on"})
		})
		if err != nil {
			t.Fatalf("exitsCmd(flag over env): %v", err)
		}
		if got := firstLine(outExits); got != "claims_read: on (source: flag)" {
			t.Fatalf("exits stdout = %q, want claims_read: on (source: flag)", got)
		}

		outImp, _, err := captureCLI(t, func() error {
			return applicabilityImportCmd([]string{"-state", dir, "-in", inPath, "-day", "2026-12-15", "-claims-read", "on"})
		})
		if err != nil {
			t.Fatalf("applicabilityImportCmd(flag over env): %v", err)
		}
		var impRep applicabilityImportReport
		if err := json.Unmarshal([]byte(outImp), &impRep); err != nil {
			t.Fatal(err)
		}
		if impRep.ClaimsRead != "on" || impRep.ClaimsReadSource != "flag" {
			t.Fatalf("applicability-import flag over env mismatch: mode=%q source=%q", impRep.ClaimsRead, impRep.ClaimsReadSource)
		}
	})

	// 3. Unknown -claims-read flag value fails non-zero on all four commands.
	t.Run("unknown_flag_value_errors", func(t *testing.T) {
		t.Setenv(curate.ClaimsReadEnv, "")
		if err := exitAuditCmd([]string{"-state", dir, "-today", "2026-12-15", "-resident-bytes", "4096", "-claims-read", "bogus"}); err == nil || !strings.Contains(err.Error(), "-claims-read") {
			t.Fatalf("exit-audit unknown flag = %v, want -claims-read error", err)
		}
		if err := exitGateCmd([]string{"-state", dir, "-lang", "en", "-today", "2026-12-15", "-claims-read", "bogus"}); err == nil || !strings.Contains(err.Error(), "-claims-read") {
			t.Fatalf("exit-gate unknown flag = %v, want -claims-read error", err)
		}
		if err := exitsCmd([]string{"-state", stateFile, "-out", filepath.Join(t.TempDir(), "out"), "-claims-read", "bogus"}); err == nil || !strings.Contains(err.Error(), "-claims-read") {
			t.Fatalf("exits unknown flag = %v, want -claims-read error", err)
		}
		if err := applicabilityImportCmd([]string{"-state", dir, "-in", inPath, "-claims-read", "bogus"}); err == nil || !strings.Contains(err.Error(), "-claims-read") {
			t.Fatalf("applicability-import unknown flag = %v, want -claims-read error", err)
		}
	})

	// 4. Unknown ENKEEP_CLAIMS_READ env value fails non-zero on all four commands.
	t.Run("unknown_env_value_errors", func(t *testing.T) {
		t.Setenv(curate.ClaimsReadEnv, "bogus")
		if err := exitAuditCmd([]string{"-state", dir, "-today", "2026-12-15", "-resident-bytes", "4096"}); err == nil || !strings.Contains(err.Error(), curate.ClaimsReadEnv) {
			t.Fatalf("exit-audit unknown env = %v, want %s error", err, curate.ClaimsReadEnv)
		}
		if err := exitGateCmd([]string{"-state", dir, "-lang", "en", "-today", "2026-12-15"}); err == nil || !strings.Contains(err.Error(), curate.ClaimsReadEnv) {
			t.Fatalf("exit-gate unknown env = %v, want %s error", err, curate.ClaimsReadEnv)
		}
		if err := exitsCmd([]string{"-state", stateFile, "-out", filepath.Join(t.TempDir(), "out")}); err == nil || !strings.Contains(err.Error(), curate.ClaimsReadEnv) {
			t.Fatalf("exits unknown env = %v, want %s error", err, curate.ClaimsReadEnv)
		}
		if err := applicabilityImportCmd([]string{"-state", dir, "-in", inPath}); err == nil || !strings.Contains(err.Error(), curate.ClaimsReadEnv) {
			t.Fatalf("applicability-import unknown env = %v, want %s error", err, curate.ClaimsReadEnv)
		}
	})

	// 5. Removed -config flag is rejected on all four offline commands, and a
	// stray config.json in the state directory is never read.
	t.Run("no_saved_config_or_config_flag", func(t *testing.T) {
		t.Setenv(curate.ClaimsReadEnv, "")
		strayCfg := filepath.Join(dir, "config.json")
		if err := os.WriteFile(strayCfg, []byte(`{"claims_read":"off"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(strayCfg) })
		rep, err := runExitAudit(exitAuditOpts{State: dir, Today: "2026-12-15", Lang: "en", ResidentBytes: 4096})
		if err != nil {
			t.Fatalf("runExitAudit with stray config.json: %v", err)
		}
		if rep.ClaimsRead != "on" || rep.ClaimsReadSource != "default" {
			t.Fatalf("exit-audit must ignore stray config.json and default to (on, default), got (%q, %q)", rep.ClaimsRead, rep.ClaimsReadSource)
		}
		if _, _, err := captureCLI(t, func() error {
			return exitAuditCmd([]string{"-state", dir, "-config", strayCfg, "-resident-bytes", "4096"})
		}); err == nil {
			t.Fatal("exit-audit must reject removed -config flag")
		}
		if _, _, err := captureCLI(t, func() error {
			return exitGateCmd([]string{"-state", dir, "-config", strayCfg})
		}); err == nil {
			t.Fatal("exit-gate must reject removed -config flag")
		}
		if _, _, err := captureCLI(t, func() error {
			return exitsCmd([]string{"-state", stateFile, "-out", filepath.Join(t.TempDir(), "out"), "-config", strayCfg})
		}); err == nil {
			t.Fatal("exits must reject removed -config flag")
		}
		if _, _, err := captureCLI(t, func() error {
			return applicabilityImportCmd([]string{"-state", dir, "-in", inPath, "-config", strayCfg})
		}); err == nil {
			t.Fatal("applicability-import must reject removed -config flag")
		}
	})
}

// TestAppPersonPortraitsAndExitAuditEnforceUserPartialExclusions verifies
// end-to-end: under claims_read=on, person portrait cards omit entries carrying
// user-grade partial exclusions regardless of wire_applicability, memory.entries
// omits them when wire is unavailable and attaches wire triples when wire is
// active, and exit-audit reports exact reason/ID telemetry with zero entry text.
func TestAppPersonPortraitsAndExitAuditEnforceUserPartialExclusions(t *testing.T) {
	t.Setenv(curate.ClaimsReadEnv, "")
	t.Setenv(curate.WireApplicabilityEnv, "")
	memsrc.ClearPagePoolCache()

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	mainRow := entry.ClaimCoord{
		S: entry.SrcAssistant, RK: "chats",
		Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user",
	}
	makePersonFact := func(id, dim, text string) *entry.Entry {
		e := &entry.Entry{
			ID: id, Facet: entry.People, Grain: entry.Class, Person: "person:p1",
			Part: entry.PartFact, Type: dim, Text: text, Status: entry.Stable,
			Count: 3, First: "2026-12-01", Last: "2026-12-10",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/" + id, Day: "2026-12-01", N: 1,
				Who: "person:p1", Quote: text,
				SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement, Role: "user",
			}},
		}
		e.Claims = buildAppClaims(t, e,
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
			[]entry.ClaimCoord{mainRow},
		)
		return e
	}

	fKeep := makePersonFact("synth-pp-keep", "role", "Lead seed archivist")
	fPartialWhere := makePersonFact("synth-pp-where", "projects", "Coordinates compost bed schedules")
	fReadingOnly := makePersonFact("synth-pp-read", "interests", "Grows winter saffron bulbs")
	rPartialWhere := synthGlobalRule(t, "synth-ca-rwhere", "Keep potting soil covered overnight", nil)
	rPartialWho := synthGlobalRule(t, "synth-ca-rwho", "Check greenhouse gauges before dusk", nil)
	rKeep := synthGlobalRule(t, "synth-ca-rkeep", "Keep watering cans filled overnight", nil)

	st.S.Exits = &entry.Exits{
		Projects: []entry.KBProject{
			{ID: "project-shed", Name: "project-shed"},
		},
	}
	st.S.Contacts["person:p1"] = &entry.Contact{
		Person: "person:p1", Name: "Lin Archivist", Score: 12,
		First: "2026-12-01", Last: "2026-12-10", PortraitTier: entry.PortraitTierFocus,
	}
	for _, e := range []*entry.Entry{fKeep, fPartialWhere, fReadingOnly, rPartialWhere, rPartialWho, rKeep} {
		st.S.Entries[e.ID] = e
	}
	st.S.ActiveDays = []string{"2026-12-15"}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	corrEvents := []settle.ApplicabilityLogEvent{
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-12-02T00:00:00Z", Type: settle.ApplicabilityNotHere,
			Group: fPartialWhere.ID, Dimension: settle.CorrectionDimensionPlace,
			Place: &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
			By:    settle.ApplicabilityByUser,
			Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/u-p1", Day: "2026-12-02", N: 1},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-12-02T00:01:00Z", Type: settle.ApplicabilityNotHere,
			Group: fReadingOnly.ID, Dimension: settle.CorrectionDimensionPlace,
			Place: &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
			By:    settle.ApplicabilityByReading,
			Basis: settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: "draft/r-p1", Day: "2026-12-02"},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-12-02T00:01:30Z", Type: settle.ApplicabilityNotHere,
			Group: rPartialWhere.ID, Dimension: settle.CorrectionDimensionPlace,
			Place: &settle.Place{System: settle.SystemPersona, Project: "project-shed"},
			By:    settle.ApplicabilityByUser,
			Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/u-p1b", Day: "2026-12-02", N: 1},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-12-02T00:02:00Z", Type: settle.ApplicabilityNotHere,
			Group: rPartialWho.ID, Dimension: settle.CorrectionDimensionActor, Actor: settle.ActorWorker,
			By:    settle.ApplicabilityByUser,
			Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/u-p2", Day: "2026-12-02", N: 1},
		}),
	}
	if _, _, err := store.AppendApplicabilityCorrections(dir, corrEvents); err != nil {
		t.Fatal(err)
	}

	fullCaps := []string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded}
	for _, wireOn := range []bool{false, true} {
		a := newApp()
		t.Cleanup(a.Close)
		a.dataDir = dir
		if wireOn {
			a.setHubCapabilities(fullCaps)
		}
		cfg := curate.Defaults()
		cfg.ClaimsRead = curate.ClaimsReadOn
		cfg.WireApplicability = wireOn
		a.c = &curate.Curator{
			St: st, Cfg: cfg, Loc: time.UTC, Live: &curate.Live{},
			Now: func() time.Time { return time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC) },
		}
		a.c.Publish()

		// Person portraits MUST omit fPartialWhere in BOTH wireOn=false and wireOn=true.
		claimsIn := a.claimsInputForState(st.S)
		ppKey := a.personPortraitsKey(st.S, a.memCacheGeneration(), "2026-12-15", claimsIn)
		cards := a.cachedPersonPortraits(st.S, ppKey, claimsIn)
		if len(cards) != 1 {
			t.Fatalf("wireOn=%v: expected 1 person portrait, got %d", wireOn, len(cards))
		}
		cardJSON, _ := json.Marshal(cards[0])
		if strings.Contains(string(cardJSON), "compost bed schedules") {
			t.Fatalf("wireOn=%v: person card surfaced user-partial-excluded text: %s", wireOn, cardJSON)
		}
		if !strings.Contains(string(cardJSON), "Lead seed archivist") || !strings.Contains(string(cardJSON), "winter saffron bulbs") {
			t.Fatalf("wireOn=%v: person card dropped allowed/reading-only facts: %s", wireOn, cardJSON)
		}

		// memory.entries omits rPartialWho when wire is off, emits with Who triple when wire is on.
		res, _, err := a.memoryPageCtx(context.Background(), memsrc.Params{
			Contribution: memorySourceID, Limit: 50, ResidentBytes: 4096, AsOfDay: "2026-12-15",
		})
		if err != nil {
			t.Fatalf("wireOn=%v memoryPageCtx: %v", wireOn, err)
		}
		byID := map[string]memsrc.Entry{}
		for _, ent := range res.Entries {
			byID[ent.ID] = ent
		}
		if !wireOn {
			if _, ok := byID[rPartialWhere.ID]; ok {
				t.Fatalf("wireOn=false surfaced user place partial exclusion rule %s", rPartialWhere.ID)
			}
			if _, ok := byID[rPartialWho.ID]; ok {
				t.Fatalf("wireOn=false surfaced user actor partial exclusion rule %s", rPartialWho.ID)
			}
			if _, ok := byID[rKeep.ID]; !ok {
				t.Fatalf("wireOn=false dropped unexcluded rule %s", rKeep.ID)
			}
		} else {
			// Place exclusion IS expressible on wire -> emitted with Where triple.
			entW, ok := byID[rPartialWhere.ID]
			if !ok || entW.Where == nil || len(entW.Where.Excluded) != 1 || entW.Where.Excluded[0].ID != "project-shed" {
				t.Fatalf("wireOn=true must emit %s with Where exclusion triple, got ok=%v ent=%+v", rPartialWhere.ID, ok, entW)
			}
			// Actor exclusion is non-expressible on Hub wire -> conservatively omitted even with wireOn=true.
			if _, surfaced := byID[rPartialWho.ID]; surfaced {
				t.Fatalf("wireOn=true surfaced non-expressible user actor exclusion %s", rPartialWho.ID)
			}
		}
	}

	// Offline exit-audit under claims_read=on reports partial-exclusion counts & IDs with zero raw text.
	t.Setenv(curate.ClaimsReadEnv, curate.ClaimsReadOn)
	rep, err := runExitAudit(exitAuditOpts{
		State: dir, Today: "2026-12-15", Lang: "en", ResidentBytes: 4096, List: memsrc.StandingProfileLegacy,
	})
	if err != nil {
		t.Fatalf("runExitAudit: %v", err)
	}
	if rep.ClaimsAudit == nil || rep.ClaimsAudit.UserPartialExclusionCount != 3 {
		t.Fatalf("expected ClaimsAudit.UserPartialExclusionCount=3, got %+v", rep.ClaimsAudit)
	}
	if rep.ClaimsAudit.UserPartialExclusionByReason[settle.UserPartialExclusionWhere] != 2 || rep.ClaimsAudit.UserPartialExclusionByReason[settle.UserPartialExclusionWho] != 1 {
		t.Fatalf("unexpected UserPartialExclusionByReason: %+v", rep.ClaimsAudit.UserPartialExclusionByReason)
	}
	if rep.ClaimsAudit.PersonCardFilteredCount != 1 || !reflect.DeepEqual(rep.ClaimsAudit.PersonCardFilteredIDs, []string{fPartialWhere.ID}) {
		t.Fatalf("unexpected PersonCardFiltered telemetry: count=%d ids=%v",
			rep.ClaimsAudit.PersonCardFilteredCount, rep.ClaimsAudit.PersonCardFilteredIDs)
	}
	gotWU := slices.Clone(rep.ClaimsAudit.WireUnavailableFilteredIDs)
	slices.Sort(gotWU)
	wantWU := []string{fPartialWhere.ID, rPartialWhere.ID, rPartialWho.ID}
	slices.Sort(wantWU)
	if rep.ClaimsAudit.WireUnavailableFilteredCount != 3 || !reflect.DeepEqual(gotWU, wantWU) {
		t.Fatalf("unexpected WireUnavailableFiltered telemetry: count=%d ids=%v want %v",
			rep.ClaimsAudit.WireUnavailableFilteredCount, gotWU, wantWU)
	}
	caJSON, _ := json.Marshal(rep.ClaimsAudit)
	for _, forbidden := range []string{"compost bed", "greenhouse gauges", "saffron", "archivist"} {
		if strings.Contains(string(caJSON), forbidden) {
			t.Fatalf("ClaimsAudit JSON exposed raw text %q: %s", forbidden, caJSON)
		}
	}
}

// TestCorrectionLogFailClosedFourCasesAndStatusAndAudit verifies fail-closed
// correction-log handling across all four correction-log shapes:
//  1. normal valid log -> claims_read=on active, wire triples attached, status clean, exit-audit passes;
//  2. middle bad JSON line -> fail-closed off (valid line 1 NOT applied!), zero wire triples,
//     enkeep_rerun_status reports unreadable, exit-audit fails log_unreadable;
//  3. truncated last line -> fail-closed off, zero wire triples, status unreadable, exit-audit fails log_unreadable;
//  4. oversized line (>1 MiB) -> fail-closed off, zero wire triples, status unreadable+stopped, exit-audit fails log_unreadable.
func TestCorrectionLogFailClosedFourCasesAndStatusAndAudit(t *testing.T) {
	t.Setenv(curate.ClaimsReadEnv, "")
	t.Setenv(curate.WireApplicabilityEnv, "")
	memsrc.ClearPagePoolCache()

	fullCaps := []string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded}

	line1Ev := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At: "2026-12-02T00:00:00Z", Type: settle.ApplicabilityNotHere,
		Group: "synth-fc-target", Dimension: settle.CorrectionDimensionPlace, All: true,
		By:    settle.ApplicabilityByUser,
		Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/u-fc1", Day: "2026-12-02", N: 1},
	})
	line3Ev := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At: "2026-12-02T01:00:00Z", Type: settle.ApplicabilityNotHere,
		Group: "synth-fc-other", Dimension: settle.CorrectionDimensionPlace, All: true,
		By:    settle.ApplicabilityByUser,
		Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/u-fc3", Day: "2026-12-02", N: 1},
	})
	b1, err := json.Marshal(line1Ev)
	if err != nil {
		t.Fatal(err)
	}
	b3, err := json.Marshal(line3Ev)
	if err != nil {
		t.Fatal(err)
	}
	oversized := `{"v":1,"reason":"` + strings.Repeat("a", settle.MaxApplicabilityLogLineBytes+128) + "\"}\n"

	cases := []struct {
		name        string
		logBody     string
		wantOK      bool
		wantStopped bool
	}{
		{name: "normal", logBody: string(b1) + "\n", wantOK: true, wantStopped: false},
		{name: "middle_bad_json", logBody: string(b1) + "\n{not-valid-json\n" + string(b3) + "\n", wantOK: false, wantStopped: false},
		{name: "truncated_last_line", logBody: string(b1) + "\n" + string(b3)[:24], wantOK: false, wantStopped: false},
		{name: "oversized_line", logBody: string(b1) + "\n" + oversized, wantOK: false, wantStopped: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			memsrc.ClearPagePoolCache()
			dir := t.TempDir()
			st, err := store.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			eTarget := synthGlobalRule(t, "synth-fc-target", "Keep rain barrels covered in autumn", nil)
			eKeep := synthGlobalRule(t, "synth-fc-keep", "Wash pruning blades after use", nil)
			st.S.Entries[eTarget.ID] = eTarget
			st.S.Entries[eKeep.ID] = eKeep
			st.S.ActiveDays = []string{"2026-12-15"}
			if err := st.Save(); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, store.ApplicabilityCorrectionsFile), []byte(tc.logBody), 0o600); err != nil {
				t.Fatal(err)
			}

			a := newApp()
			t.Cleanup(a.Close)
			a.dataDir = dir
			a.setHubCapabilities(fullCaps)
			cfg := curate.Defaults()
			cfg.ClaimsRead = curate.ClaimsReadOn
			cfg.WireApplicability = true
			a.c = &curate.Curator{
				St: st, Cfg: cfg, Loc: time.UTC, Live: &curate.Live{},
				Now: func() time.Time { return time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC) },
			}
			a.c.Publish()

			res, _, err := a.memoryPageCtx(context.Background(), memsrc.Params{
				Contribution: memorySourceID, Limit: 50, ResidentBytes: 4096, AsOfDay: "2026-12-15",
			})
			if err != nil {
				t.Fatalf("memoryPageCtx: %v", err)
			}
			byID := map[string]memsrc.Entry{}
			for _, ent := range res.Entries {
				byID[ent.ID] = ent
			}
			statusLine := a.claimsCorrectionLogStatusLine()

			t.Setenv(curate.ClaimsReadEnv, curate.ClaimsReadOn)
			auditRep, err := runExitAudit(exitAuditOpts{
				State: dir, Today: "2026-12-15", Lang: "en", ResidentBytes: 4096, List: memsrc.StandingProfileLegacy,
			})
			if err != nil {
				t.Fatalf("runExitAudit: %v", err)
			}
			hasLogUnreadable := false
			for _, f := range auditRep.Failures {
				if f.Check == exitaudit.CheckLogUnreadable {
					hasLogUnreadable = true
				}
			}

			if tc.wantOK {
				if _, present := byID[eTarget.ID]; present {
					t.Fatalf("normal log must hide excluded %s", eTarget.ID)
				}
				if keepEnt, ok := byID[eKeep.ID]; !ok || keepEnt.Where == nil {
					t.Fatalf("normal log must attach wire triple on %s, got ok=%v ent=%+v", eKeep.ID, ok, keepEnt)
				}
				if statusLine != "" {
					t.Fatalf("normal log status line = %q, want empty", statusLine)
				}
				if hasLogUnreadable {
					t.Fatalf("normal log must not fail %s: %+v", exitaudit.CheckLogUnreadable, auditRep.Failures)
				}
			} else {
				// Fail-closed: valid line 1 MUST NOT be applied, wire triples MUST be withheld!
				if _, present := byID[eTarget.ID]; !present {
					t.Fatalf("%s must fail-closed to off without applying valid line 1 (%s disappeared!)", tc.name, eTarget.ID)
				}
				for _, ent := range res.Entries {
					if ent.Where != nil || ent.Who != nil || ent.When != nil {
						t.Fatalf("%s must withhold wire triples when log is unreadable, got %+v", tc.name, ent)
					}
				}
				if !strings.Contains(statusLine, "unreadable") {
					t.Fatalf("%s expected unreadable status line, got %q", tc.name, statusLine)
				}
				if tc.wantStopped && !strings.Contains(statusLine, "stopped=true") {
					t.Fatalf("%s expected stopped=true in status line, got %q", tc.name, statusLine)
				}
				if !hasLogUnreadable {
					t.Fatalf("%s exit-audit must fail %s hard check, got failures=%+v", tc.name, exitaudit.CheckLogUnreadable, auditRep.Failures)
				}
			}
		})
	}
}

// TestAppSelfCardDurableFreezeClaimsReadSameDayBreakAndRollbackLiteral verifies that:
//   - off and shadow share the exact same pre-upgrade durable freeze ledger key
//     (zero re-freeze under shadow, no claims fields persisted under off/shadow);
//   - under claims_read=on, appending a user exclusion breaks same-day freeze
//     immediately and removes the excluded entry;
//   - switching on -> off same day breaks freeze immediately and serves output
//     byte-identical to the initial off baseline.
func TestAppSelfCardDurableFreezeClaimsReadSameDayBreakAndRollbackLiteral(t *testing.T) {
	t.Setenv(curate.ClaimsReadEnv, "")
	t.Setenv(curate.SelfcardAtlasEnv, "")
	memsrc.ClearPagePoolCache()

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	mainRow := entry.ClaimCoord{
		S: entry.SrcAssistant, RK: "chats",
		Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user",
	}
	coreSlot := &entry.Entry{
		ID: "synth-frz-slot", Facet: entry.Persona, Type: "role", Kind: entry.KindState,
		Status: entry.Stable, Origin: entry.SelfReport, Predicate: "self|career.level",
		Text: "synthetic-level-a", Choice: "synthetic-level-a",
		Count: 3, First: "2026-12-01", Last: "2026-12-05",
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-frz-slot", Day: "2026-12-01",
			SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
			Role: "user", Who: entry.WhoSelf, Quote: "synthetic-level-a",
		}},
	}
	coreSlot.Claims = buildAppClaims(t, coreSlot,
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		[]entry.ClaimCoord{mainRow},
	)
	rKeep := synthGlobalRule(t, "synth-frz-keep", "Keep potting bench swept at dusk", nil)
	rExcl := synthGlobalRule(t, "synth-frz-excl", "Oil copper watering spouts monthly", nil)

	for _, e := range []*entry.Entry{coreSlot, rKeep, rExcl} {
		st.S.Entries[e.ID] = e
	}
	st.S.ActiveDays = []string{"2026-12-15"}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	cfg := curate.Defaults()
	cfg.SelfcardAtlas = true
	cfg.ClaimsRead = curate.ClaimsReadOff
	a.c = &curate.Curator{
		St: st, Cfg: cfg, Loc: time.UTC, Live: &curate.Live{},
		Now: func() time.Time { return time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC) },
	}
	a.c.Publish()

	params := memsrc.Params{Contribution: memorySourceID, Limit: 50, ResidentBytes: 4096, AsOfDay: "2026-12-15"}

	// 1. Initial publish under "off".
	resOff, _, err := a.memoryPageCtx(context.Background(), params)
	if err != nil {
		t.Fatalf("off memoryPageCtx: %v", err)
	}
	offJSON, _ := json.Marshal(resOff)
	if !strings.Contains(string(offJSON), "Oil copper watering spouts monthly") {
		t.Fatalf("precondition failed: off self-card and atlas response missing %s: %s", rExcl.ID, offJSON)
	}
	ledger1, err := memsrc.LoadFreezeLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	if ledger1.PublishCount != 1 || ledger1.FrozenClaimsMode != "" || ledger1.FrozenClaimsCorrVersion != "" {
		t.Fatalf("off freeze ledger unexpected: %+v", ledger1)
	}

	// 2. Switch to "shadow" same day: MUST NOT re-freeze (PublishCount stays 1)
	// and output stays byte-identical to off.
	if err := a.UpdateConfig(json.RawMessage(`{"claims_read":"shadow","selfcard_atlas":true}`)); err != nil {
		t.Fatal(err)
	}
	resShadow, _, err := a.memoryPageCtx(context.Background(), params)
	if err != nil {
		t.Fatalf("shadow memoryPageCtx: %v", err)
	}
	shadowJSON, _ := json.Marshal(resShadow)
	if string(shadowJSON) != string(offJSON) {
		t.Fatalf("shadow self-card and atlas output diverged from off:\nshadow: %s\noff: %s", shadowJSON, offJSON)
	}
	ledger2, err := memsrc.LoadFreezeLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	if ledger2.PublishCount != 1 {
		t.Fatalf("shadow must share off freeze key without re-freezing, PublishCount=%d want 1", ledger2.PublishCount)
	}

	// 3. Switch to "on" same day -> breaks freeze with claims_read_change.
	if err := a.UpdateConfig(json.RawMessage(`{"claims_read":"on","selfcard_atlas":true}`)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.memoryPageCtx(context.Background(), params); err != nil {
		t.Fatalf("on1 memoryPageCtx: %v", err)
	}
	ledger3, err := memsrc.LoadFreezeLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	if ledger3.PublishCount != 2 || ledger3.LastReason != memsrc.FreezeReasonClaimsChange || ledger3.FrozenClaimsMode != curate.ClaimsReadOn {
		t.Fatalf("on1 freeze ledger = %+v, want PublishCount=2 reason=%q mode=on", ledger3, memsrc.FreezeReasonClaimsChange)
	}

	// 4. Append user-grade exclusion on rExcl while "on" -> breaks same-day
	// freeze immediately (claims_correction_change) and omits rExcl from output!
	exclEv := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At: "2026-12-15T06:00:00Z", Type: settle.ApplicabilityNotHere,
		Group: rExcl.ID, Dimension: settle.CorrectionDimensionPlace, All: true,
		By:    settle.ApplicabilityByUser,
		Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/u-frz", Day: "2026-12-15", N: 1},
	})
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{exclEv}); err != nil {
		t.Fatal(err)
	}
	resOnAfter, _, err := a.memoryPageCtx(context.Background(), params)
	if err != nil {
		t.Fatalf("on2 memoryPageCtx: %v", err)
	}
	foundKeep := false
	for _, ent := range resOnAfter.Entries {
		if ent.ID == rExcl.ID || strings.Contains(ent.Text, "Oil copper watering spouts monthly") {
			t.Fatalf("same-day user exclusion under on did not take effect on self-card and atlas surface (including profile:*): surfaced %+v", ent)
		}
		if ent.ID == rKeep.ID && strings.Contains(ent.Text, "Keep potting bench swept at dusk") {
			foundKeep = true
		}
	}
	if !foundKeep {
		t.Fatalf("unrelated rule %s vanished from self-card and atlas surface: %+v", rKeep.ID, resOnAfter.Entries)
	}
	ledger4, err := memsrc.LoadFreezeLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	if ledger4.PublishCount != 3 || ledger4.LastReason != memsrc.FreezeReasonClaimsCorrection {
		t.Fatalf("on2 freeze ledger = %+v, want PublishCount=3 reason=%q", ledger4, memsrc.FreezeReasonClaimsCorrection)
	}

	// 5. Switch back "on" -> "off" same day -> breaks freeze immediately and
	// restores byte-identical output to initial off baseline.
	if err := a.UpdateConfig(json.RawMessage(`{"claims_read":"off","selfcard_atlas":true}`)); err != nil {
		t.Fatal(err)
	}
	resBackOff, _, err := a.memoryPageCtx(context.Background(), params)
	if err != nil {
		t.Fatalf("back-off memoryPageCtx: %v", err)
	}
	backOffJSON, _ := json.Marshal(resBackOff)
	if string(backOffJSON) != string(offJSON) {
		t.Fatalf("same-day rollback on->off diverged from initial off:\nback: %s\ninit: %s", backOffJSON, offJSON)
	}
	for _, wantSub := range []string{
		`"id":"w2:selfcard:career.level"`,
		`synthetic-level-a`,
		`Keep potting bench swept at dusk`,
		`Oil copper watering spouts monthly`,
	} {
		if !strings.Contains(string(backOffJSON), wantSub) {
			t.Fatalf("rollback off self-card and atlas output missing literal %q:\n%s", wantSub, backOffJSON)
		}
		if !strings.Contains(string(shadowJSON), wantSub) {
			t.Fatalf("shadow self-card and atlas output missing literal %q:\n%s", wantSub, shadowJSON)
		}
	}
	ledger5, err := memsrc.LoadFreezeLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	if ledger5.PublishCount != 4 || ledger5.LastReason != memsrc.FreezeReasonClaimsChange || ledger5.FrozenClaimsMode != "" || ledger5.FrozenClaimsCorrVersion != "" {
		t.Fatalf("rollback freeze ledger = %+v, want PublishCount=4 reason=%q empty claims fields", ledger5, memsrc.FreezeReasonClaimsChange)
	}
}

// TestShadowModeByteIdenticalHandWrittenLiteralMemoryEntries verifies that
// under claims_read=shadow, memory.entries output matches a hand-written literal
// baseline (exact IDs, content, no wire triples) and is byte-identical to off,
// even when persisted Claims and applicability-corrections.jsonl carry active
// exclusions that would remove entries under on.
func TestShadowModeByteIdenticalHandWrittenLiteralMemoryEntries(t *testing.T) {
	t.Setenv(curate.ClaimsReadEnv, "")
	t.Setenv(curate.WireApplicabilityEnv, "")
	memsrc.ClearPagePoolCache()

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	e1 := synthGlobalRule(t, "synth-r8-keep", "Store garden twine in cedar boxes", nil)
	e2 := synthGlobalRule(t, "synth-r8-excl", "Dry lavender bundles in the attic", &entry.ClaimTime{U: "2026-12-10"})
	st.S.Entries[e1.ID] = e1
	st.S.Entries[e2.ID] = e2
	st.S.ActiveDays = []string{"2026-12-15"}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	ev := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At: "2026-12-02T00:00:00Z", Type: settle.ApplicabilityNotHere,
		Group: e1.ID, Dimension: settle.CorrectionDimensionPlace, All: true,
		By:    settle.ApplicabilityByUser,
		Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/u-r8", Day: "2026-12-02", N: 1},
	})
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{ev}); err != nil {
		t.Fatal(err)
	}

	run := func(mode string) (memsrc.Result, []byte) {
		t.Helper()
		a := newApp()
		t.Cleanup(a.Close)
		a.dataDir = dir
		cfg := curate.Defaults()
		cfg.ClaimsRead = mode
		a.c = &curate.Curator{
			St: st, Cfg: cfg, Loc: time.UTC, Live: &curate.Live{},
			Now: func() time.Time { return time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC) },
		}
		a.c.Publish()
		res, _, err := a.memoryPageCtx(context.Background(), memsrc.Params{
			Contribution: memorySourceID, Limit: 50, ResidentBytes: 4096, AsOfDay: "2026-12-15",
		})
		if err != nil {
			t.Fatalf("memoryPageCtx(%s): %v", mode, err)
		}
		b, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		return res, b
	}

	offRes, offB := run(curate.ClaimsReadOff)
	shadowRes, shadowB := run(curate.ClaimsReadShadow)
	// Hand-written full JSON literal covering ALL emitted entries (curated AND
	// profile:overview / profile:interaction, zero profile:* skips) and zero wire
	// applicability fields. Both off and shadow MUST match byte-for-byte.
	const wantShadowLiteralJSON = `{"entries":[` +
		`{"id":"synth-r8-excl","text":"Dry lavender bundles in the attic","facet":"interaction","status":"active","standing":true,"rank":989,"subjects":["Dry","lavender","bundles","attic"]},` +
		`{"id":"synth-r8-keep","text":"Store garden twine in cedar boxes","facet":"interaction","status":"active","standing":true,"rank":988,"subjects":["Store","garden","twine","cedar","boxes"]},` +
		`{"id":"profile:overview","text":"用户侧写汇总（我是怎样的人）：和 AI 协作：Dry lavender bundles in the attic。","facet":"persona","status":"active","rank":995,"subjects":["用户侧写","我是怎样的人","关于我","profile","summary","个人","生活","life","track:portrait"]},` +
		`{"id":"profile:interaction","text":"用户侧写·和AI交互：Dry lavender bundles in the attic；Store garden twine in cedar boxes。","facet":"interaction","status":"active","rank":990,"subjects":["用户侧写","和AI交互","偏好","规矩","interaction"]}` +
		`],"tagged":true,"has_more":false}`
	if string(offB) != wantShadowLiteralJSON {
		t.Fatalf("off memory.entries diverged from hand-written full literal:\ngot:  %s\nwant: %s", offB, wantShadowLiteralJSON)
	}
	if string(shadowB) != wantShadowLiteralJSON {
		t.Fatalf("shadow memory.entries diverged from hand-written full literal:\ngot:  %s\nwant: %s", shadowB, wantShadowLiteralJSON)
	}
	for _, ent := range append(offRes.Entries, shadowRes.Entries...) {
		if ent.Where != nil || ent.Who != nil || ent.When != nil {
			t.Fatalf("off/shadow must not attach wire triples: %+v", ent)
		}
	}
	// Positive control: under "on", BOTH curated entries AND synthesized profile:*
	// entries backed by them are omitted (e1 excluded everywhere, e2 expired).
	onRes, onB := run(curate.ClaimsReadOn)
	if len(onRes.Entries) != 0 {
		t.Fatalf("positive control: claims_read=on must omit all curated AND profile:* entries, got %s", onB)
	}
}

// TestShadowModeByteIdenticalLedgerOverviewPortraitLiteral verifies shadow mode
// across overview, rule-ledger, and portrait exit carriers on BOTH the production
// default UnifiedLine=false path AND UnifiedLine=true: under off and shadow,
// every carrier output and the combined HubPageWith page match full hand-written
// JSON literals byte-for-byte even when the backing entry carries a user
// exclusion that takes effect under on.
func TestShadowModeByteIdenticalLedgerOverviewPortraitLiteral(t *testing.T) {
	t.Setenv(curate.ClaimsReadEnv, "")
	t.Setenv(ledger.RecallTier1Env, "0")
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	eBack := synthGlobalRule(t, "synth-lop-back", "Label ceramic seed jars by harvest year", nil)
	st.S.Entries[eBack.ID] = eBack
	st.S.ActiveDays = []string{"2026-12-15"}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	ev := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At: "2026-12-02T00:00:00Z", Type: settle.ApplicabilityNotHere,
		Group: eBack.ID, Dimension: settle.CorrectionDimensionPlace, All: true,
		By:    settle.ApplicabilityByUser,
		Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/u-lop", Day: "2026-12-02", N: 1},
	})
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{ev}); err != nil {
		t.Fatal(err)
	}

	ovState := &overview.State{
		Patterns: map[string]*overview.Pattern{
			"ov:synth-lop": {
				ID:          "ov:synth-lop",
				Facet:       string(entry.Interaction),
				Kind:        overview.KindPrinciple,
				Lifecycle:   overview.Core,
				Text:        "Label ceramic seed jars by harvest year",
				EvidenceIDs: []string{eBack.ID},
				UpdatedAt:   "2026-12-10",
			},
		},
	}
	ledState := &ledger.State{
		Rules: map[string]*ledger.LedgerRule{
			"lr:synth-lop": {
				ID:             "lr:synth-lop",
				Kind:           ledger.KindRule,
				Status:         ledger.StatusActive,
				Text:           "Label ceramic seed jars by harvest year",
				EvidenceIDs:    []string{eBack.ID},
				EvidenceCount:  3,
				FirstSeen:      "2026-12-01",
				LastEvidenceAt: "2026-12-10",
			},
		},
	}
	pt := &portrait.Portrait{
		Version:     portrait.CurrentVersion,
		GeneratedAt: "2026-12-15T00:00:00Z",
		DataThrough: "2026-12-15",
		Sections: []portrait.DimensionSection{{
			Dimension: entry.PortraitDimIdentityStage,
			Group:     portrait.GroupGeneral,
			Claims: []portrait.PortraitClaim{{
				ID:          "pc:synth-lop",
				Dimension:   entry.PortraitDimIdentityStage,
				Text:        "Label ceramic seed jars by harvest year",
				Status:      entry.PortraitStatusConfirmed,
				SourceKind:  portrait.SourceSelfStatement,
				Confidence:  portrait.ConfidenceHigh,
				EvidenceIDs: []string{eBack.ID},
				UpdatedAt:   "2026-12-10",
			}},
		}},
	}

	const wantPortraitJSON = `{"generated_at":"2026-12-15T00:00:00Z","data_through":"2026-12-15","claims":[{"id":"pc:synth-lop","dimension":"identity_stage","text":"Label ceramic seed jars by harvest year","status":"confirmed","source_kind":"self_statement","confidence":"high","evidence_ids":["synth-lop-back"],"subjects":["我的画像","身份与转型处境","identity_stage"],"updated_at":"2026-12-10"}]}`
	const wantLedgerJSON = `[{"id":"lr:synth-lop","kind":"rule","scope":"global","text":"Label ceramic seed jars by harvest year","status":"active","evidence_count":3,"covered_ids":["synth-lop-back"],"last_evidence_at":"2026-12-10","standing_disqualified":true,"rank_score":0.4458333333333333,"memory_class_v06":"universal_contract"}]`

	for _, tc := range []struct {
		name         string
		unified      bool
		wantOvJSON   string
		wantPageJSON string
	}{
		{
			name:       "default_unified_false",
			unified:    false,
			wantOvJSON: `[{"Entry":{"id":"ov:pattern:synth-lop","text":"跨事模式（和 AI 打交道）：Label ceramic seed jars by harvest year","facet":"interaction","status":"active","rank":950,"subjects":["Label","ceramic","seed","jars","harvest","year"]},"Last":"","Score":30,"Kind":"rules","Evidence":["synth-lop-back"],"L1Kind":"principle","Hard":false,"Polarity":"","Dimension":"","Group":"","Quotes":0,"Body":"Label ceramic seed jars by harvest year","Suffix":"","CoveredIDs":["synth-lop-back"],"Prefix":"","Situation":"","Exception":"","Poles":null,"ViolationCount":0,"GuardrailExempt":false,"LedgerItems":null,"Portrait":null,"PersonPortraits":null,"RejectedLineages":null}]`,
			wantPageJSON: `{"entries":[` +
				`{"id":"pc:synth-lop","text":"[画]Label ceramic seed jars by harvest year","facet":"persona","status":"active","standing":true,"rank":989,"subjects":["我的画像","我是谁","身份","处境","关于我","portrait","identity","身份与转型处境","identity_stage"]},` +
				`{"id":"portrait:identity_stage","text":"我的画像·身份与转型处境：Label ceramic seed jars by harvest year。","facet":"persona","status":"active","rank":985,"subjects":["我的画像","我是谁","身份","处境","关于我","portrait","identity","身份与转型处境","identity_stage"]},` +
				`{"id":"ov:pattern:synth-lop","text":"跨事模式（和 AI 打交道）：Label ceramic seed jars by harvest year","facet":"interaction","status":"active","rank":950,"subjects":["Label","ceramic","seed","jars","harvest","year"]},` +
				`{"id":"lr:synth-lop","text":"Label ceramic seed jars by harvest year","facet":"interaction","status":"active","rank":910,"subjects":["Label","ceramic","seed","jars","harvest","year"]},` +
				`{"id":"synth-lop-back","text":"Label ceramic seed jars by harvest year 原话：「Label ceramic seed jars by harvest year」（2026-12-01）","facet":"interaction","status":"active","rank":820,"subjects":["Label","ceramic","seed","jars","harvest","year"]}` +
				`],"tagged":true,"has_more":false}`,
		},
		{
			name:       "unified_true",
			unified:    true,
			wantOvJSON: `[{"Entry":{"id":"ov:pattern:synth-lop","text":"跨事模式（和 AI 打交道）：Label ceramic seed jars by harvest year","facet":"interaction","status":"active","rank":950,"subjects":["Label","ceramic","seed","jars","harvest","year"]},"Last":"","Score":30,"Kind":"rules","Evidence":["synth-lop-back"],"L1Kind":"principle","Hard":false,"Polarity":"","Dimension":"","Group":"","Quotes":0,"Body":"Label ceramic seed jars by harvest year","Suffix":"","CoveredIDs":["synth-lop-back"],"Prefix":"跨事模式（和 AI 打交道）：","Situation":"","Exception":"","Poles":null,"ViolationCount":0,"GuardrailExempt":false,"LedgerItems":null,"Portrait":null,"PersonPortraits":null,"RejectedLineages":null}]`,
			wantPageJSON: `{"entries":[` +
				`{"id":"pc:synth-lop","text":"[画]Label ceramic seed jars by harvest year〔出自persona / 2026-12-01 / chats/synth-synth-lop-back〕","facet":"persona","status":"active","standing":true,"rank":989,"subjects":["我的画像","我是谁","身份","处境","关于我","portrait","identity","身份与转型处境","identity_stage"]},` +
				`{"id":"portrait:identity_stage","text":"我的画像·身份与转型处境：Label ceramic seed jars by harvest year〔出自persona / 2026-12-01 / chats/synth-synth-lop-back〕。","facet":"persona","status":"active","rank":985,"subjects":["我的画像","我是谁","身份","处境","关于我","portrait","identity","身份与转型处境","identity_stage"]},` +
				`{"id":"ov:pattern:synth-lop","text":"跨事模式（和 AI 打交道）：Label ceramic seed jars by harvest year〔出自persona / 2026-12-01 / chats/synth-synth-lop-back〕","facet":"interaction","status":"active","rank":950,"subjects":["Label","ceramic","seed","jars","harvest","year"]},` +
				`{"id":"lr:synth-lop","text":"Label ceramic seed jars by harvest year〔出自persona / 2026-12-01 / chats/synth-synth-lop-back〕","facet":"interaction","status":"active","rank":910,"subjects":["Label","ceramic","seed","jars","harvest","year"]},` +
				`{"id":"synth-lop-back","text":"Label ceramic seed jars by harvest year〔出自persona / 2026-12-01 / chats/synth-synth-lop-back〕","facet":"interaction","status":"active","rank":820,"subjects":["Label","ceramic","seed","jars","harvest","year"]}` +
				`],"tagged":true,"has_more":false}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runCarriers := func(mode string) ([]byte, []byte, []byte, []byte) {
				t.Helper()
				memsrc.ClearPagePoolCache()
				in := buildSharedClaimsInput(st.S, dir, mode, nil, nil, false)
				ovOut := overview.ExitsWithOptions(st.S, ovState, overview.ExitOptions{
					UnifiedLine: tc.unified, ClaimsCtx: in.Base, ClaimsSource: in.Source,
				})
				ledOut := ledState.ExportResidentWithOptions(st.S, "2026-12-15", ledger.Policy{}, ledger.ExportOptions{
					UnifiedLine: tc.unified, ClaimsCtx: in.Base, ClaimsSource: in.Source,
				})
				ptOut := pt.ExportViewWithOptions(st.S, portrait.ExportOptions{
					UnifiedLine: tc.unified, ClaimsCtx: in.Base, ClaimsSource: in.Source,
				})
				extras := append([]memsrc.Extra{}, ovOut...)
				extras = append(extras, memsrc.Extra{LedgerItems: ledOut, Portrait: &ptOut})
				res, _, err := memsrc.HubPageWith(st.S, nil, extras, memsrc.Params{
					Contribution: memorySourceID, Limit: 50, ResidentBytes: 8192, AsOfDay: "2026-12-15",
					UnifiedLine: tc.unified, ClaimsSource: in.Source,
				})
				if err != nil {
					t.Fatalf("HubPageWith(%s): %v", mode, err)
				}
				bOv, _ := json.Marshal(ovOut)
				bLed, _ := json.Marshal(ledOut)
				bPt, _ := json.Marshal(ptOut)
				bPage, _ := json.Marshal(res)
				return bOv, bLed, bPt, bPage
			}

			ovOff, ledOff, ptOff, pageOff := runCarriers(curate.ClaimsReadOff)
			ovShadow, ledShadow, ptShadow, pageShadow := runCarriers(curate.ClaimsReadShadow)

			for label, pair := range map[string][3]string{
				"overview": {string(ovOff), string(ovShadow), tc.wantOvJSON},
				"ledger":   {string(ledOff), string(ledShadow), wantLedgerJSON},
				"portrait": {string(ptOff), string(ptShadow), wantPortraitJSON},
				"page":     {string(pageOff), string(pageShadow), tc.wantPageJSON},
			} {
				if pair[0] != pair[2] {
					t.Fatalf("%s off diverged from hand-written literal:\ngot:  %s\nwant: %s", label, pair[0], pair[2])
				}
				if pair[1] != pair[2] {
					t.Fatalf("%s shadow diverged from hand-written literal:\ngot:  %s\nwant: %s", label, pair[1], pair[2])
				}
			}

			// Positive control: under "on", HubPageWith filters out the excluded
			// backing entry across curated, overview, ledger, and portrait items.
			_, _, _, pageOn := runCarriers(curate.ClaimsReadOn)
			const wantOnEmptyPage = `{"entries":[],"tagged":true,"has_more":false}`
			if string(pageOn) != wantOnEmptyPage {
				t.Fatalf("positive control: claims_read=on page mismatch:\ngot:  %s\nwant: %s", pageOn, wantOnEmptyPage)
			}
		})
	}
}

// TestPortraitOverviewAndDimClaimsReadSynthesisFilteringAndOffShadowLiteral
// verifies that under claims_read=on (regardless of wire_applicability),
// portrait:overview filters sentence-by-sentence when BioSentences is populated
// (keeping user_edited claims, dropping claims backed by excluded entries or
// untraceable empty-EvidenceIDs claims), falls back to omitting the whole
// paragraph when BioSentences is empty and any confirmed general claim is
// excluded, and filters portrait:<dim> claims point-by-point; under off and
// shadow, outputs stay byte-identical to exact hand-written literals.
func TestPortraitOverviewAndDimClaimsReadSynthesisFilteringAndOffShadowLiteral(t *testing.T) {
	t.Setenv(curate.ClaimsReadEnv, "")
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	eKeep := synthGlobalRule(t, "synth-pt-keep", "Prefers morning pruning schedules", nil)
	eExcl := synthGlobalRule(t, "synth-pt-excl", "Avoids peat moss in compost beds", nil)
	st.S.Entries[eKeep.ID] = eKeep
	st.S.Entries[eExcl.ID] = eExcl
	st.S.ActiveDays = []string{"2026-12-15"}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	evExcl := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At: "2026-12-02T00:00:00Z", Type: settle.ApplicabilityNotHere,
		Group: eExcl.ID, Dimension: settle.CorrectionDimensionPlace,
		Place: &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
		By:    settle.ApplicabilityByUser,
		Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/u-pt", Day: "2026-12-02", N: 1},
	})
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{evExcl}); err != nil {
		t.Fatal(err)
	}

	t.Run("sentence_level_bio_sentences", func(t *testing.T) {
		pt := &portrait.Portrait{
			Version:     portrait.CurrentVersion,
			GeneratedAt: "2026-12-15T00:00:00Z",
			DataThrough: "2026-12-15",
			BioOverview: "Prefers morning pruning schedules. Avoids peat moss in compost beds. User authored garden note. Untraceable model bio line.",
			BioSentences: []portrait.BioSentence{
				{Text: "Prefers morning pruning schedules.", ClaimIDs: []string{"pc:keep"}},
				{Text: "Avoids peat moss in compost beds.", ClaimIDs: []string{"pc:excl"}},
				{Text: "User authored garden note.", ClaimIDs: []string{"pc:user"}},
				{Text: "Untraceable model bio line.", ClaimIDs: []string{"pc:untrace"}},
			},
			Sections: []portrait.DimensionSection{{
				Dimension: entry.PortraitDimIdentityStage,
				Group:     portrait.GroupGeneral,
				Claims: []portrait.PortraitClaim{
					{ID: "pc:keep", Dimension: entry.PortraitDimIdentityStage, Text: "Prefers morning pruning schedules", Status: entry.PortraitStatusConfirmed, SourceKind: portrait.SourceSelfStatement, Confidence: portrait.ConfidenceHigh, EvidenceIDs: []string{eKeep.ID}, UpdatedAt: "2026-12-10"},
					{ID: "pc:excl", Dimension: entry.PortraitDimIdentityStage, Text: "Avoids peat moss in compost beds", Status: entry.PortraitStatusConfirmed, SourceKind: portrait.SourceSelfStatement, Confidence: portrait.ConfidenceHigh, EvidenceIDs: []string{eExcl.ID}, UpdatedAt: "2026-12-10"},
					{ID: "pc:user", Dimension: entry.PortraitDimIdentityStage, Text: "User authored garden note", Status: entry.PortraitStatusConfirmed, SourceKind: portrait.SourceUserEdited, Confidence: portrait.ConfidenceHigh, UpdatedAt: "2026-12-10"},
					{ID: "pc:untrace", Dimension: entry.PortraitDimIdentityStage, Text: "Untraceable model bio line", Status: entry.PortraitStatusConfirmed, SourceKind: portrait.SourceSelfStatement, Confidence: portrait.ConfidenceHigh, UpdatedAt: "2026-12-10"},
				},
			}},
		}
		pv := pt.ExportView()
		runMode := func(mode string, wireOn bool) map[string]string {
			memsrc.ClearPagePoolCache()
			in := buildSharedClaimsInput(st.S, dir, mode, nil, nil, false)
			in.Source.KnownProjects = []string{"project-compost"}
			res, _, err := memsrc.HubPageWith(st.S, nil, []memsrc.Extra{{Portrait: &pv}}, memsrc.Params{
				Contribution:      memorySourceID,
				Limit:             50,
				ResidentBytes:     4096,
				AsOfDay:           "2026-12-15",
				ClaimsSource:      in.Source,
				WireApplicability: wireOn,
				WireSource:        in.Source,
			})
			if err != nil {
				t.Fatalf("HubPageWith(%s, wire=%v): %v", mode, wireOn, err)
			}
			got := map[string]string{}
			for _, ent := range res.Entries {
				if strings.HasPrefix(ent.ID, "portrait:") {
					got[ent.ID] = ent.Text
				}
			}
			return got
		}

		identityCardID := memsrc.PortraitDimCardID(entry.PortraitDimIdentityStage, "pc:keep")
		wantOff := map[string]string{
			"portrait:overview": "我的画像总览：Prefers morning pruning schedules. Avoids peat moss in compost beds. User authored garden note. Untraceable model bio line.",
			identityCardID:      "我的画像·身份与转型处境：Prefers morning pruning schedules；Avoids peat moss in compost beds；User authored garden note；Untraceable model bio line。",
		}
		if gotOff := runMode(curate.ClaimsReadOff, false); !reflect.DeepEqual(gotOff, wantOff) {
			t.Fatalf("off portrait mismatch:\n got=%+v\nwant=%+v", gotOff, wantOff)
		}
		if gotShadow := runMode(curate.ClaimsReadShadow, false); !reflect.DeepEqual(gotShadow, wantOff) {
			t.Fatalf("shadow portrait mismatch:\n got=%+v\nwant=%+v", gotShadow, wantOff)
		}

		// Under claims_read=on (BOTH wire=false and wire=true): excluded claim AND
		// untraceable non-user claim drop; kept claim AND user_edited claim survive.
		wantOn := map[string]string{
			"portrait:overview": "我的画像总览：Prefers morning pruning schedules. User authored garden note.",
			identityCardID:      "我的画像·身份与转型处境：Prefers morning pruning schedules；User authored garden note。",
		}
		for _, wireOn := range []bool{false, true} {
			if gotOn := runMode(curate.ClaimsReadOn, wireOn); !reflect.DeepEqual(gotOn, wantOn) {
				t.Fatalf("on(wire=%v) portrait mismatch:\n got=%+v\nwant=%+v", wireOn, gotOn, wantOn)
			}
		}
	})

	t.Run("paragraph_fallback_without_bio_sentences", func(t *testing.T) {
		pt := &portrait.Portrait{
			Version:     portrait.CurrentVersion,
			GeneratedAt: "2026-12-15T00:00:00Z",
			DataThrough: "2026-12-15",
			BioOverview: "Combined paragraph mixing excluded compost rule.",
			Sections: []portrait.DimensionSection{{
				Dimension: entry.PortraitDimIdentityStage,
				Group:     portrait.GroupGeneral,
				Claims: []portrait.PortraitClaim{
					{ID: "pc:keep2", Dimension: entry.PortraitDimIdentityStage, Text: "Prefers morning pruning schedules", Status: entry.PortraitStatusConfirmed, SourceKind: portrait.SourceSelfStatement, Confidence: portrait.ConfidenceHigh, EvidenceIDs: []string{eKeep.ID}, UpdatedAt: "2026-12-10"},
					{ID: "pc:excl2", Dimension: entry.PortraitDimIdentityStage, Text: "Avoids peat moss in compost beds", Status: entry.PortraitStatusConfirmed, SourceKind: portrait.SourceSelfStatement, Confidence: portrait.ConfidenceHigh, EvidenceIDs: []string{eExcl.ID}, UpdatedAt: "2026-12-10"},
				},
			}},
		}
		pv := pt.ExportView()
		runOverview := func(mode string, wireOn bool) (string, bool) {
			memsrc.ClearPagePoolCache()
			in := buildSharedClaimsInput(st.S, dir, mode, nil, nil, false)
			in.Source.KnownProjects = []string{"project-compost"}
			res, _, err := memsrc.HubPageWith(st.S, nil, []memsrc.Extra{{Portrait: &pv}}, memsrc.Params{
				Contribution:      memorySourceID,
				Limit:             50,
				ResidentBytes:     4096,
				AsOfDay:           "2026-12-15",
				ClaimsSource:      in.Source,
				WireApplicability: wireOn,
				WireSource:        in.Source,
			})
			if err != nil {
				t.Fatalf("HubPageWith(%s, wire=%v): %v", mode, wireOn, err)
			}
			for _, ent := range res.Entries {
				if ent.ID == "portrait:overview" {
					return ent.Text, true
				}
			}
			return "", false
		}

		const wantOffText = "我的画像总览：Combined paragraph mixing excluded compost rule."
		if txt, ok := runOverview(curate.ClaimsReadOff, false); !ok || txt != wantOffText {
			t.Fatalf("off portrait:overview = (%q, %v), want (%q, true)", txt, ok, wantOffText)
		}
		if txt, ok := runOverview(curate.ClaimsReadShadow, false); !ok || txt != wantOffText {
			t.Fatalf("shadow portrait:overview = (%q, %v), want (%q, true)", txt, ok, wantOffText)
		}
		for _, wireOn := range []bool{false, true} {
			if txt, ok := runOverview(curate.ClaimsReadOn, wireOn); ok {
				t.Fatalf("on(wire=%v): untraced portrait:overview over general dim with excluded claim surfaced: %q", wireOn, txt)
			}
		}
	})
}

// TestSelfCardSlotsOmitUserPartialExclusionUnderOnAndPreserveOffShadowLiteral
// verifies that under claims_read=on (regardless of wire_applicability),
// any self-fact entry carrying a user-grade partial exclusion MUST NOT enter a
// self-card slot; under off and shadow, both slots emit byte-identically.
func TestSelfCardSlotsOmitUserPartialExclusionUnderOnAndPreserveOffShadowLiteral(t *testing.T) {
	t.Setenv(curate.ClaimsReadEnv, "")
	t.Setenv(curate.WireApplicabilityEnv, "")
	t.Setenv(curate.SelfcardAtlasEnv, "")
	memsrc.ClearPagePoolCache()

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	mainRow := entry.ClaimCoord{
		S: entry.SrcAssistant, RK: "chats",
		Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user",
	}
	makeSlot := func(id, pred, val string) *entry.Entry {
		e := &entry.Entry{
			ID: id, Facet: entry.Persona, Type: "role", Kind: entry.KindState,
			Status: entry.Stable, Origin: entry.SelfReport, Predicate: pred,
			Text: val, Choice: val, Count: 3, First: "2026-12-01", Last: "2026-12-05",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/" + id, Day: "2026-12-01",
				SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
				Role: "user", Who: entry.WhoSelf, Quote: val,
			}},
		}
		e.Claims = buildAppClaims(t, e,
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
			[]entry.ClaimCoord{mainRow},
		)
		return e
	}

	slotKeep := makeSlot("synth-w2sc-keep", "self|career.level", "synthetic-level-keep")
	slotExcl := makeSlot("synth-w2sc-excl", "self|loc.city", "synthetic-city-excl")
	st.S.Entries[slotKeep.ID] = slotKeep
	st.S.Entries[slotExcl.ID] = slotExcl
	st.S.ActiveDays = []string{"2026-12-15"}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	evExcl := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At: "2026-12-02T00:00:00Z", Type: settle.ApplicabilityNotHere,
		Group: slotExcl.ID, Dimension: settle.CorrectionDimensionPlace,
		Place: &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
		By:    settle.ApplicabilityByUser,
		Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/u-w2sc", Day: "2026-12-02", N: 1},
	})
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{evExcl}); err != nil {
		t.Fatal(err)
	}

	fullCaps := []string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded}
	runSelfCardSurface := func(mode string, wireOn bool) (map[string]string, []byte) {
		t.Helper()
		memsrc.ClearPagePoolCache()
		a := newApp()
		t.Cleanup(a.Close)
		a.dataDir = dir
		if wireOn {
			a.setHubCapabilities(fullCaps)
		}
		cfg := curate.Defaults()
		cfg.SelfcardAtlas = true
		cfg.ClaimsRead = mode
		cfg.WireApplicability = wireOn
		a.c = &curate.Curator{
			St: st, Cfg: cfg, Loc: time.UTC, Live: &curate.Live{},
			Now: func() time.Time { return time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC) },
		}
		a.c.Publish()
		res, _, err := a.memoryPageCtx(context.Background(), memsrc.Params{
			Contribution: memorySourceID, Limit: 50, ResidentBytes: 4096, AsOfDay: "2026-12-15",
		})
		if err != nil {
			t.Fatalf("memoryPageCtx(%s, wire=%v): %v", mode, wireOn, err)
		}
		sc := map[string]string{}
		for _, ent := range res.Entries {
			if strings.HasPrefix(ent.ID, "w2:selfcard:") {
				sc[ent.ID] = ent.Text
			}
		}
		raw, _ := json.Marshal(res)
		return sc, raw
	}

	offSlots, offRaw := runSelfCardSurface(curate.ClaimsReadOff, false)
	shadowSlots, shadowRaw := runSelfCardSurface(curate.ClaimsReadShadow, false)
	if string(offRaw) != string(shadowRaw) {
		t.Fatalf("shadow self-card and atlas output diverged from off:\nshadow: %s\noff: %s", shadowRaw, offRaw)
	}
	if _, ok := offSlots["w2:selfcard:career.level"]; !ok || !strings.Contains(offSlots["w2:selfcard:career.level"], "synthetic-level-keep") {
		t.Fatalf("off self-card missing kept slot: %+v", offSlots)
	}
	if _, ok := offSlots["w2:selfcard:loc.city"]; !ok || !strings.Contains(offSlots["w2:selfcard:loc.city"], "synthetic-city-excl") {
		t.Fatalf("off self-card missing excluded slot baseline: %+v", offSlots)
	}
	if !reflect.DeepEqual(offSlots, shadowSlots) {
		t.Fatalf("shadow self-card slots diverged from off: %+v vs %+v", shadowSlots, offSlots)
	}

	// Under claims_read=on (BOTH wire=false and wire=true): slotExcl MUST NOT
	// enter the self-card surface, while slotKeep stays present.
	for _, wireOn := range []bool{false, true} {
		onSlots, _ := runSelfCardSurface(curate.ClaimsReadOn, wireOn)
		if _, ok := onSlots["w2:selfcard:career.level"]; !ok || !strings.Contains(onSlots["w2:selfcard:career.level"], "synthetic-level-keep") {
			t.Fatalf("on(wire=%v) self-card dropped unrelated slotKeep: %+v", wireOn, onSlots)
		}
		if txt, surfaced := onSlots["w2:selfcard:loc.city"]; surfaced {
			t.Fatalf("on(wire=%v) self-card surfaced user-partially-excluded slot loc.city: %q", wireOn, txt)
		}
	}
}

// TestUIPeopleCardInputUnfilteredUnderClaimsReadOn verifies that the extension's
// own UI (peopleCardInput, cardPage, and peopleTab) intentionally remains
// unfiltered under claims_read=on so the user always sees their full own data
// including facts carrying user-grade partial exclusions, while outward curator
// accessors (PersonCard) on the same state filter them out.
func TestUIPeopleCardInputUnfilteredUnderClaimsReadOn(t *testing.T) {
	t.Setenv(curate.ClaimsReadEnv, "")
	const (
		today = "2026-12-15"
		pUI   = "person:p-ui-own"
	)
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.S.ActiveDays = []string{today}
	st.S.Switches = map[string]entry.SwitchSetting{
		entry.K14People:   {Value: "on"},
		entry.K15Inferred: {Value: "on"},
	}
	st.S.Contacts[pUI] = &entry.Contact{
		Person: pUI, Name: "Synth Contact UI Own", PortraitTier: entry.PortraitTierFocus,
		Ties: map[string]int{people.TieDM: 5}, Score: 12, First: "2026-12-01", Last: "2026-12-10",
	}

	makeUIFact := func(id, text, ref, day, parent string) *entry.Entry {
		ev := []entry.Evidence{{
			Source: entry.SrcChat, Ref: ref, Day: day, N: 1,
			Who: pUI, Speaker: "Synth Contact UI Own", Quote: text,
		}}
		e := &entry.Entry{
			ID: id, Facet: entry.People, Grain: entry.Action, Status: entry.Stable,
			Origin: entry.Behavior, Person: pUI, Part: entry.PartFact, Type: "role",
			Text: text, Parent: parent, Count: 1, First: day, Last: day, Evidence: ev,
		}
		e.Claims = buildAppClaims(t, e,
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
			[]entry.ClaimCoord{{S: entry.SrcChat, RK: "chats", Ro: "user"}},
		)
		return e
	}

	const (
		keptFactText = "Synthetic UI kept greenhouse fact"
		exclFactText = "Synthetic UI user-excluded cellar fact"
		summaryText  = "Synthetic UI portrait summary"
	)
	eKeep := makeUIFact("act-ui-keep", keptFactText, "chats/synth-ui-1", "2026-12-01", "cls-ui-a-keep")
	eExcl := makeUIFact("act-ui-excl", exclFactText, "chats/synth-ui-2", "2026-12-02", "cls-ui-b-excl")
	cKeep := &entry.Entry{
		ID: "cls-ui-a-keep", Facet: entry.People, Grain: entry.Class, Status: entry.Stable,
		Person: pUI, Part: entry.PartFact, Type: "role", Text: keptFactText,
		Members: []string{eKeep.ID}, Count: 1, First: "2026-12-01", Last: "2026-12-01",
	}
	cExcl := &entry.Entry{
		ID: "cls-ui-b-excl", Facet: entry.People, Grain: entry.Class, Status: entry.Stable,
		Person: pUI, Part: entry.PartFact, Type: "role", Text: exclFactText,
		Members: []string{eExcl.ID}, Count: 1, First: "2026-12-02", Last: "2026-12-02",
	}
	eSum := &entry.Entry{
		ID: "sum-ui-a", Facet: entry.People, Grain: entry.Class, Status: entry.Stable,
		Person: pUI, Part: people.PartPortraitSummary, Text: summaryText,
		Count: 1, First: "2026-12-03", Last: "2026-12-03",
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/synth-ui-sum", Day: "2026-12-03", Who: pUI}},
	}
	for _, e := range []*entry.Entry{eKeep, eExcl, cKeep, cExcl, eSum} {
		st.S.Entries[e.ID] = e
	}

	evExcl := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-04T00:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     eExcl.ID,
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/u-ui-excl", Day: "2026-12-04", N: 1},
	})
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{evExcl}); err != nil {
		t.Fatal(err)
	}

	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	cfg := curate.Defaults()
	cfg.ClaimsRead = curate.ClaimsReadOn
	a.c = &curate.Curator{
		St: st, Cfg: cfg, Loc: time.UTC, Live: &curate.Live{},
		Now: func() time.Time { return time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC) },
	}

	in := a.peopleCardInput(st.S, today)
	if in.ClaimsSource != nil {
		t.Fatalf("UI peopleCardInput must remain unfiltered (ClaimsSource == nil) under claims_read=on, got %+v", in.ClaimsSource)
	}
	// Direct card build from UI input preserves both the kept and user-excluded facts plus summary.
	uiCard := people.BuildCard(in, pUI)
	var uiFactTexts []string
	for _, l := range uiCard.Parts[people.SecFacts] {
		uiFactTexts = append(uiFactTexts, l.Text)
	}
	if !slices.Equal(uiFactTexts, []string{keptFactText, exclFactText}) {
		t.Fatalf("UI BuildCard under claims_read=on facts = %v, want [%q, %q]", uiFactTexts, keptFactText, exclFactText)
	}
	if uiCard.PortraitSummary != summaryText+"（仅供参考）。" {
		t.Fatalf("UI BuildCard PortraitSummary = %q, want %q", uiCard.PortraitSummary, summaryText+"（仅供参考）。")
	}

	// Rendered UI cardPage and peopleTab both retain the user-excluded fact and full item count.
	view := a.cardPage(trOf("en"), st.S, page{Tab: tabPeople, Open: "card:" + pUI}, pUI)
	viewJSON, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(viewJSON), keptFactText) || !strings.Contains(string(viewJSON), exclFactText) || !strings.Contains(string(viewJSON), summaryText) {
		t.Fatalf("UI cardPage under claims_read=on must display kept fact, user-excluded fact, and summary; got: %s", viewJSON)
	}
	secs, _ := a.peopleTab(trOf("en"), st.S, page{Tab: tabPeople})
	secsJSON, err := json.Marshal(secs)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(secsJSON), summaryText) || !strings.Contains(string(secsJSON), "2 items") {
		t.Fatalf("UI peopleTab under claims_read=on must retain summary and unfiltered item count (2 items); got: %s", secsJSON)
	}

	// Positive contrast: outward curator PersonCard on the same state/config filters out the user-excluded fact and untraced summary.
	outCard := a.c.PersonCard(pUI, today)
	var outFactTexts []string
	for _, l := range outCard.Parts[people.SecFacts] {
		outFactTexts = append(outFactTexts, l.Text)
	}
	if !slices.Equal(outFactTexts, []string{keptFactText}) {
		t.Fatalf("outward PersonCard under claims_read=on facts = %v, want [%q]", outFactTexts, keptFactText)
	}
	if outCard.PortraitSummary != "" {
		t.Fatalf("outward PersonCard under claims_read=on PortraitSummary = %q, want empty", outCard.PortraitSummary)
	}
}

// TestOfflineDiagnosticOutputsModeProvenanceLiterals pins the intentional
// mode/source provenance fields added to offline diagnostic outputs under
// default off mode:
//   - exits stdout first line: "claims_read: off (source: default)";
//   - review-bundle summary-v04.json fields: "claims_read": "off" and
//     "claims_read_source": "default" (and invalid ENKEEP_CLAIMS_READ errors).
func TestOfflineDiagnosticOutputsModeProvenanceLiterals(t *testing.T) {
	t.Setenv(curate.ClaimsReadEnv, "")
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := synthGlobalRule(t, "synth-diag-1", "Label watering cans by greenhouse bay", nil)
	st.S.Entries[e.ID] = e
	st.S.ActiveDays = []string{"2026-12-15"}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	stateFile := filepath.Join(dir, "state.json")

	// 1. exits CLI stdout includes exact mode provenance line under default off.
	exitsOutDir := filepath.Join(t.TempDir(), "exits-out")
	outFile, err := os.CreateTemp(t.TempDir(), "exits-stdout-*")
	if err != nil {
		t.Fatal(err)
	}
	origOut := os.Stdout
	os.Stdout = outFile
	runErr := exitsCmd([]string{"-state", stateFile, "-out", exitsOutDir, "-lang", "en"})
	os.Stdout = origOut
	_ = outFile.Close()
	if runErr != nil {
		t.Fatalf("exitsCmd: %v", runErr)
	}
	outBytes, err := os.ReadFile(outFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	outStr := string(outBytes)
	gotFirstLine, _, _ := strings.Cut(strings.TrimRight(outStr, "\r\n"), "\n")
	const wantExitsFirstLine = "claims_read: off (source: default)"
	if gotFirstLine != wantExitsFirstLine {
		t.Fatalf("exits stdout first line = %q, want %q\nfull:\n%s", gotFirstLine, wantExitsFirstLine, outStr)
	}

	// 2. review-bundle summary-v04.json includes exact claims_read and
	// claims_read_source provenance fields under default off.
	rbOutDir := filepath.Join(t.TempDir(), "rb-out")
	sum, err := GenerateReviewBundle(dir, rbOutDir, "en", 4096, "2026-12-15")
	if err != nil {
		t.Fatalf("GenerateReviewBundle: %v", err)
	}
	if sum.ClaimsRead != "off" || sum.ClaimsReadSource != "default" {
		t.Fatalf("ReviewBundleSummary = (claims_read=%q source=%q), want (off, default)", sum.ClaimsRead, sum.ClaimsReadSource)
	}
	rawSum, err := os.ReadFile(filepath.Join(rbOutDir, "summary-v04.json"))
	if err != nil {
		t.Fatalf("read summary-v04.json: %v", err)
	}
	var sumMap map[string]any
	if err := json.Unmarshal(rawSum, &sumMap); err != nil {
		t.Fatalf("unmarshal summary-v04.json: %v", err)
	}
	provJSON, err := json.Marshal(struct {
		ClaimsRead       any `json:"claims_read"`
		ClaimsReadSource any `json:"claims_read_source"`
	}{
		ClaimsRead:       sumMap["claims_read"],
		ClaimsReadSource: sumMap["claims_read_source"],
	})
	if err != nil {
		t.Fatal(err)
	}
	const wantSummaryProvenanceJSON = `{"claims_read":"off","claims_read_source":"default"}`
	if string(provJSON) != wantSummaryProvenanceJSON {
		t.Fatalf("summary-v04.json provenance = %s, want %s\nfull:\n%s", provJSON, wantSummaryProvenanceJSON, rawSum)
	}

	// 3. Invalid ENKEEP_CLAIMS_READ fails review-bundle non-zero (unlike online
	// runtime which normalizes unknown values to off).
	t.Setenv(curate.ClaimsReadEnv, "invalid_mode")
	if _, err := GenerateReviewBundle(dir, filepath.Join(t.TempDir(), "rb-bad"), "en", 4096, "2026-12-15"); err == nil || !strings.Contains(err.Error(), curate.ClaimsReadEnv) {
		t.Fatalf("GenerateReviewBundle with invalid env = %v, want %s error", err, curate.ClaimsReadEnv)
	}
}
