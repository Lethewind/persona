package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/rulebook"
)

func newJobTestApp(t *testing.T) (*app, *fakeRulebookHub, string) {
	t.Helper()
	a, st := toolApp(t)
	a.dataDir = st.Dir
	fh := newFakeRulebookHub()
	fh.configs[0].Writers = hubapi.RulebookWriters{
		Roles: []string{"main"},
		AppUI: true,
	}
	a.rb = rulebook.NewService(fh, nil, time.UTC)
	return a, fh, st.Dir
}

func writeJobFile(t *testing.T, dir, name string, payload any) string {
	t.Helper()
	pendingDir := filepath.Join(dir, rulebookJobsDir, rulebookJobsPending)
	if err := os.MkdirAll(pendingDir, 0o700); err != nil {
		t.Fatalf("mkdir pending: %v", err)
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		t.Fatalf("marshal job: %v", err)
	}
	path := filepath.Join(pendingDir, name)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write job: %v", err)
	}
	return path
}

func readJobResult(t *testing.T, path string) rulebookJobResult {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat result %s: %v", path, err)
	}
	if mode := fi.Mode().Perm(); mode != 0o600 {
		t.Fatalf("result file %s mode = %o, want 0600", path, mode)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read result %s: %v", path, err)
	}
	var out rulebookJobResult
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode result %s: %v\n%s", path, err, string(raw))
	}
	return out
}

func TestRulebookJobQueueImportIdempotentAndMainSessionResolve(t *testing.T) {
	a, fh, dir := newJobTestApp(t)
	var resolveCalls atomic.Int32
	a.mainSessionResolver = func(context.Context) (string, error) {
		resolveCalls.Add(1)
		return "conv-main-synthetic", nil
	}

	// Hidden and .tmp files in pending/ must be ignored.
	pendingDir := filepath.Join(dir, rulebookJobsDir, rulebookJobsPending)
	if err := os.MkdirAll(pendingDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pendingDir, ".tmp-partial.json"), []byte(`{"op":"import"`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pendingDir, "draft.json.tmp"), []byte(`{"op":"import"`), 0o600); err != nil {
		t.Fatal(err)
	}

	jobPayload := map[string]any{
		"job_id":   "import-batch-1",
		"op":       "import",
		"rulebook": "demo-handbook",
		"skip_llm": true,
		"items": []map[string]any{
			{
				"key":      "ops.one",
				"group":    "ops",
				"priority": 90,
				"text":     "Always run automated smoke tests before deployment.",
				"ext_id":   "ext:demo:ops.one:v1",
			},
			{
				"key":      "release.two",
				"group":    "release",
				"priority": 75,
				"text":     "Tag release artifacts with checksum verification.",
				"ext_id":   "ext:demo:release.two:v1",
			},
		},
	}
	writeJobFile(t, dir, "01-import.json", jobPayload)

	if n := a.processRulebookJobsOnce(t.Context()); n != 1 {
		t.Fatalf("processed = %d, want 1", n)
	}
	if resolveCalls.Load() != 1 {
		t.Fatalf("mainSessionResolver calls = %d, want 1", resolveCalls.Load())
	}
	if fh.writeCalls != 2 {
		t.Fatalf("hub writeCalls = %d, want 2", fh.writeCalls)
	}
	if fh.lastWriteReq.CallerSession != "conv-main-synthetic" {
		t.Fatalf("CallerSession = %q, want %q", fh.lastWriteReq.CallerSession, "conv-main-synthetic")
	}

	// Original pending file moved to done/, .tmp files untouched in pending/.
	if _, err := os.Stat(filepath.Join(pendingDir, "01-import.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected pending job moved out, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(pendingDir, ".tmp-partial.json")); err != nil {
		t.Fatalf("expected .tmp-partial.json untouched: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, rulebookJobsDir, rulebookJobsDone, "01-import.json")); err != nil {
		t.Fatalf("expected archived job in done/: %v", err)
	}

	res := readJobResult(t, filepath.Join(dir, rulebookJobsDir, rulebookJobsDone, "import-batch-1.result.json"))
	if res.Status != "ok" || len(res.Ops) != 1 || !res.Ops[0].OK || res.Ops[0].Import == nil {
		t.Fatalf("unexpected import job result: %+v", res)
	}
	if rep := res.Ops[0].Import; rep.Total != 2 || rep.Created != 2 || rep.Skipped != 0 || rep.Failed != 0 {
		t.Fatalf("unexpected import counts: %+v", rep)
	}

	// Second idempotent replay skips both rules with zero additional Hub writes.
	jobPayload["job_id"] = "import-batch-2"
	writeJobFile(t, dir, "02-import-replay.json", jobPayload)
	if n := a.processRulebookJobsOnce(t.Context()); n != 1 {
		t.Fatalf("replay processed = %d, want 1", n)
	}
	if fh.writeCalls != 2 {
		t.Fatalf("replay wrote to hub: writeCalls=%d, want 2", fh.writeCalls)
	}
	replay := readJobResult(t, filepath.Join(dir, rulebookJobsDir, rulebookJobsDone, "import-batch-2.result.json"))
	if replay.Status != "ok" || replay.Ops[0].Import == nil {
		t.Fatalf("unexpected replay result: %+v", replay)
	}
	if rep := replay.Ops[0].Import; rep.Created != 0 || rep.Skipped != 2 || rep.Failed != 0 {
		t.Fatalf("unexpected replay counts: %+v", rep)
	}
}

func TestRulebookJobQueueMultiOpsLifecycleAndBudgetError(t *testing.T) {
	a, fh, dir := newJobTestApp(t)
	fh.configs[0].MaxBytes = 512
	a.mainSessionResolver = func(context.Context) (string, error) {
		return "conv-main-multi", nil
	}

	// Sequential ops: upsert v1 -> supersede v2 -> duplicate noop -> retire mark_wrong -> list all -> render.
	writeJobFile(t, dir, "01-lifecycle.json", map[string]any{
		"job_id":   "lifecycle-1",
		"rulebook": "demo-handbook",
		"ops": []map[string]any{
			{
				"op":       "upsert",
				"key":      "ops.smoke",
				"group":    "ops",
				"priority": 80,
				"text":     "Smoke check version one.",
			},
			{
				"op":       "upsert",
				"key":      "ops.smoke",
				"group":    "ops",
				"priority": 85,
				"text":     "Smoke check version two.",
			},
			{
				"op":       "upsert",
				"key":      "ops.smoke",
				"group":    "ops",
				"priority": 85,
				"text":     "Smoke check version two.",
			},
			{
				"op":         "retire",
				"keys":       []string{"ops.smoke"},
				"reason":     "cleanup synthetic check",
				"mark_wrong": true,
			},
			{
				"op":     "list",
				"status": "all",
			},
			{
				"op":              "render",
				"include_history": true,
			},
		},
	})

	if n := a.processRulebookJobsOnce(t.Context()); n != 1 {
		t.Fatalf("processed = %d, want 1", n)
	}
	res := readJobResult(t, filepath.Join(dir, rulebookJobsDir, rulebookJobsDone, "lifecycle-1.result.json"))
	if res.Status != "ok" || len(res.Ops) != 6 {
		t.Fatalf("unexpected lifecycle result: %+v", res)
	}
	if res.Ops[0].Action != rulebook.ActionCreated {
		t.Fatalf("op[0] action = %q, want created", res.Ops[0].Action)
	}
	if res.Ops[1].Action != rulebook.ActionSuperseded {
		t.Fatalf("op[1] action = %q, want superseded", res.Ops[1].Action)
	}
	if res.Ops[2].Action != rulebook.ActionNoop {
		t.Fatalf("op[2] action = %q, want noop", res.Ops[2].Action)
	}
	if res.Ops[3].Action != "wrong" || res.Ops[3].Retire == nil || len(res.Ops[3].Retire.Retired) != 1 {
		t.Fatalf("op[3] retire unexpected: %+v", res.Ops[3])
	}
	if res.Ops[4].List == nil || res.Ops[4].List.ActiveCount != 0 {
		t.Fatalf("op[4] list active_count = %+v, want 0", res.Ops[4].List)
	}
	if res.Ops[5].Render == nil || res.Ops[5].Render.ActiveCount != 0 {
		t.Fatalf("op[5] render unexpected: %+v", res.Ops[5].Render)
	}

	// Dry-run budget overflow returns structured budget_exceeded in failed/.
	writeJobFile(t, dir, "02-overbudget.json", map[string]any{
		"job_id":   "overbudget-1",
		"op":       "upsert",
		"rulebook": "demo-handbook",
		"key":      "ops.huge",
		"group":    "ops",
		"text":     strings.Repeat("word ", 140),
		"dry_run":  true,
	})
	if n := a.processRulebookJobsOnce(t.Context()); n != 1 {
		t.Fatalf("overbudget processed = %d, want 1", n)
	}
	failed := readJobResult(t, filepath.Join(dir, rulebookJobsDir, rulebookJobsFailed, "overbudget-1.result.json"))
	if failed.Status != "failed" || len(failed.Ops) != 1 || failed.Ops[0].Action != rulebook.ActionBudgetExceeded {
		t.Fatalf("expected budget_exceeded failure, got %+v", failed)
	}
	if failed.Ops[0].Upsert == nil || failed.Ops[0].Upsert.Budget.WithinBudget {
		t.Fatalf("expected structured over-budget report, got %+v", failed.Ops[0].Upsert)
	}
}

func TestRulebookJobQueueGuardsAndWorkerShutdown(t *testing.T) {
	a, fh, dir := newJobTestApp(t)
	pendingDir := filepath.Join(dir, rulebookJobsDir, rulebookJobsPending)
	if err := os.MkdirAll(pendingDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// 1. Oversized file (> 2 MiB) moves to failed/ without decoding.
	bigPath := filepath.Join(pendingDir, "01-oversize.json")
	if err := os.WriteFile(bigPath, make([]byte, rulebookJobMaxBytes+64), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Invalid JSON moves to failed/.
	if err := os.WriteFile(filepath.Join(pendingDir, "02-badjson.json"), []byte(`{not json`), 0o600); err != nil {
		t.Fatal(err)
	}

	// 3. Rulebook without "main" in writers.roles rejects omitted caller_session, accepts explicit one.
	fh.configs[0].Writers = hubapi.RulebookWriters{Roles: []string{"leader"}, AppUI: true}
	writeJobFile(t, dir, "03-no-main-role.json", map[string]any{
		"job_id":   "no-main-role",
		"op":       "upsert",
		"rulebook": "demo-handbook",
		"key":      "ops.guard",
		"group":    "ops",
		"text":     "Should fail when main is not in writers.roles.",
	})
	writeJobFile(t, dir, "04-explicit-session.json", map[string]any{
		"job_id":         "explicit-session",
		"caller_session": "leader-conv-1",
		"op":             "upsert",
		"rulebook":       "demo-handbook",
		"key":            "ops.explicit",
		"group":          "ops",
		"text":           "Explicit caller session works.",
	})

	if n := a.processRulebookJobsOnce(t.Context()); n != 4 {
		t.Fatalf("processed = %d, want 4", n)
	}

	r1 := readJobResult(t, filepath.Join(dir, rulebookJobsDir, rulebookJobsFailed, "01-oversize.result.json"))
	if !strings.Contains(r1.Error, "exceeds") {
		t.Fatalf("oversize error = %q", r1.Error)
	}
	r2 := readJobResult(t, filepath.Join(dir, rulebookJobsDir, rulebookJobsFailed, "02-badjson.result.json"))
	if !strings.Contains(r2.Error, "decode job JSON") {
		t.Fatalf("badjson error = %q", r2.Error)
	}
	r3 := readJobResult(t, filepath.Join(dir, rulebookJobsDir, rulebookJobsFailed, "no-main-role.result.json"))
	if len(r3.Ops) != 1 || !strings.Contains(r3.Ops[0].Error, `writers.roles`) {
		t.Fatalf("no-main-role error = %+v", r3)
	}
	r4 := readJobResult(t, filepath.Join(dir, rulebookJobsDir, rulebookJobsDone, "explicit-session.result.json"))
	if r4.Status != "ok" || fh.lastWriteReq.CallerSession != "leader-conv-1" {
		t.Fatalf("explicit-session result=%+v caller=%q", r4, fh.lastWriteReq.CallerSession)
	}

	// 4. Background polling worker processes newly dropped jobs and shuts down cleanly on Close().
	a.rbJobsInterval = 20 * time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a.startRulebookJobWorker(ctx)

	writeJobFile(t, dir, "05-polled.json", map[string]any{
		"job_id":   "polled-list",
		"op":       "list",
		"rulebook": "demo-handbook",
	})
	deadline := time.Now().Add(2 * time.Second)
	polledResult := filepath.Join(dir, rulebookJobsDir, rulebookJobsDone, "polled-list.result.json")
	for time.Now().Before(deadline) {
		if _, err := os.Stat(polledResult); err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	r5 := readJobResult(t, polledResult)
	if r5.Status != "ok" || len(r5.Ops) != 1 || r5.Ops[0].List == nil || r5.Ops[0].List.ActiveCount != 1 {
		t.Fatalf("polled result = %+v", r5)
	}
	a.Close()
}
