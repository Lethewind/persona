//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Each finished purpose call is counted, and the list gives a category its own calls and those of its unlisted uses.
func TestModelUsageCountedAndListedByPurpose(t *testing.T) {
	f := newFakeHub().withMachine()
	f.ownModels = true
	st := &usageStore{downStore: &downStore{memStore: &memStore{}}}
	s := newServiceOn(t, f, st)
	usage := ai.Usage{InputTokens: 14, OutputTokens: 7, CacheReadInputTokens: 95, CacheCreationInputTokens: 83}
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "relay-model", "usage": usage,
			"content": []map[string]string{{"type": "text", "text": "ok"}}})
	}))
	defer relay.Close()
	f.hello.Models.AI = ai.Config{BaseURL: relay.URL, APIKey: "test-key", Model: "relay-model"}

	ctx := context.Background()
	for _, c := range []*ai.Client{s.models().PurposeModelFor(purposeTriage, "inbox_group"), s.models().PurposeModel("inbox.judge")} {
		if _, err := c.Complete(ctx, "", "x", 16); err != nil {
			t.Fatal(err)
		}
	}
	// a call its caller stopped is neither answered nor failed
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.models().PurposeModel("inbox.judge").Complete(stopped, "", "x", 16); err == nil {
		t.Fatal("a stopped call answered")
	}
	s.waitWorkEvents()
	wantTriage := db.ModelCall{Purpose: "inbox.triage", Route: "api", Provider: "legacy.kb",
		Model: "relay-model", InputTokens: 14, OutputTokens: 7, CacheReadInputTokens: 95, CacheCreationInputTokens: 83}
	if len(st.calls) != 2 || !slices.Contains(st.calls, wantTriage) ||
		!slices.ContainsFunc(st.calls, func(c db.ModelCall) bool { return c.Purpose == "inbox.judge" }) {
		t.Fatalf("counted: %+v", st.calls)
	}

	r := modelRequest(s, "GET", "", "")
	var body struct{ Purposes []models.ModelPurpose }
	if err := json.Unmarshal(r.Body.Bytes(), &body); err != nil {
		t.Fatal(r.Body.String())
	}
	for _, p := range body.Purposes {
		switch {
		case p.ID == "inbox.triage":
			if p.Usage == nil || *p.Usage != (db.ModelUsage{Calls: 2, InputTokens: 28, OutputTokens: 14, CacheReadInputTokens: 190, CacheCreationInputTokens: 166}) {
				t.Fatalf("inbox.triage usage: %+v", p.Usage)
			}
		case p.Usage != nil:
			t.Fatalf("%s has usage without calls: %+v", p.ID, p.Usage)
		}
	}
}

// Best-effort calls with a short timeout budget (< ai.MinNormalTimeoutBudget) that hit DeadlineExceeded
// log result=timeout_fallback and are excluded from model_usage.failures and purpose_circuit trips,
// while non-timeout errors and normal-budget timeouts still count as failures.
func TestBestEffortShortBudgetTimeoutExemptFromFailuresAndCircuit(t *testing.T) {
	f := newFakeHub().withMachine()
	f.ownModels = true
	st := &usageStore{downStore: &downStore{memStore: &memStore{}}}
	s := newServiceOn(t, f, st)
	setSettings(t, s, func(v *Settings) { v.MachineID = "server" })
	var logs logBuffer
	s.logf = logs.logf

	s.models().PurposeHealthState().WindowSize = 6
	s.models().PurposeHealthState().MinSamples = 3
	s.models().PurposeHealthState().Cooldown = 15 * time.Minute

	ctx := context.Background()
	if err := s.models().SaveModelRecord(ctx, "inbox.triage", 0, ModelBinding{Provider: "launcher.claude", Model: "m-best-effort"}); err != nil {
		t.Fatal(err)
	}
	devs := &viaDevs{run: true, err: &rpc.Error{Code: proto.CodeModelRunTimeout, Message: "timed out"}}
	s.devs = devs

	// 5 consecutive short-budget (the outbound budget, 3s by default and compressed in tests) timeouts must not record failures or trip purpose_circuit.
	for range 5 {
		shortCtx, cancel := context.WithTimeout(ctx, infoTagExitTimeout)
		_, err := s.models().PurposeModel(models.PurposeInfoTag).Complete(shortCtx, "", "x", 16)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("short-budget timeout err = %v, want DeadlineExceeded", err)
		}
	}
	s.waitWorkEvents()

	if len(st.calls) != 0 {
		t.Fatalf("short-budget timeouts wrote model_usage calls: %+v", st.calls)
	}
	if snaps := s.models().PurposeHealthState().Snapshots(models.PurposeInfoTag); len(snaps) != 0 {
		t.Fatalf("short-budget timeouts recorded purpose_circuit entries: %+v", snaps)
	}
	if got := logs.String(); strings.Count(got, "WARN model_usage purpose=info.tag operation= route=cli provider=launcher.claude model=m-best-effort result=timeout_fallback ") != 5 {
		t.Fatalf("expected 5 WARN result=timeout_fallback log lines with bare identifiers, got:\n%s", got)
	}

	// Half-open probe with a short-budget timeout releases the probe without leaking or re-tripping.
	key := models.PurposeHealthKey{Purpose: models.PurposeInfoTag, Provider: "launcher.claude", Model: "m-best-effort"}
	s.models().PurposeHealthState().Mu.Lock()
	if s.models().PurposeHealthState().Entries == nil {
		s.models().PurposeHealthState().Entries = map[models.PurposeHealthKey]*models.PurposeHealthEntry{}
	}
	s.models().PurposeHealthState().Entries[key] = &models.PurposeHealthEntry{
		State:     assistantwire.PurposeCircuitOpen,
		OpenUntil: time.Now().Add(-time.Minute),
		TripCount: 1,
	}
	s.models().PurposeHealthState().Mu.Unlock()
	shortProbeCtx, cancel := context.WithTimeout(ctx, infoTagExitTimeout)
	_, err := s.models().PurposeModel(models.PurposeInfoTag).Complete(shortProbeCtx, "", "probe", 16)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("short-budget probe err = %v, want DeadlineExceeded", err)
	}
	s.models().PurposeHealthState().Mu.Lock()
	e := s.models().PurposeHealthState().Entries[key]
	probing, tripCount := e.Probing, e.TripCount
	s.models().PurposeHealthState().Mu.Unlock()
	if probing || tripCount != 1 {
		t.Fatalf("short-budget probe state: probing=%v tripCount=%d, want false and 1", probing, tripCount)
	}

	// Reset circuit and verify a normal-budget (30s) timeout DOES count in model_usage and purpose_circuit.
	s.models().PurposeHealthState().Mu.Lock()
	delete(s.models().PurposeHealthState().Entries, key)
	s.models().PurposeHealthState().Mu.Unlock()
	normalCtx, cancel := context.WithTimeout(ctx, *infoTagTurnTimeout)
	_, err = s.models().PurposeModel(models.PurposeInfoTag).Complete(normalCtx, "", "normal", 16)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("normal-budget timeout err = %v, want DeadlineExceeded", err)
	}
	// Short-budget non-timeout failure also counts as a real failure.
	devs.err = errors.New("upstream 500")
	shortErrCtx, cancel := context.WithTimeout(ctx, infoTagExitTimeout)
	_, err = s.models().PurposeModel(models.PurposeInfoTag).Complete(shortErrCtx, "", "err", 16)
	cancel()
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("short-budget non-timeout err = %v, want upstream error", err)
	}
	s.waitWorkEvents()

	if len(st.calls) != 2 || !st.calls[0].Failed || !st.calls[1].Failed {
		t.Fatalf("expected 2 failed model_usage calls, got: %+v", st.calls)
	}
	snap := s.models().PurposeHealthState().PurposeSnapshot(key.Purpose, key.Provider, key.Model)
	if snap == nil || snap.TotalFailures != 2 {
		t.Fatalf("purposeHealth after normal timeout + upstream error = %+v, want TotalFailures=2", snap)
	}
}
