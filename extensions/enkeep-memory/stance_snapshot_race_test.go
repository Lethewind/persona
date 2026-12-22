package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func seedTestStanceFile(t *testing.T, dir, topic, summary string) string {
	t.Helper()
	st, err := stance.Load(dir)
	if err != nil {
		t.Fatalf("stance.Load: %v", err)
	}
	rec := stance.Record{
		Layer:         stance.LayerStance,
		Domain:        stance.DomainWork,
		Topic:         topic,
		Projects:      []string{"atlas-core"},
		StanceSummary: summary,
		SourceRefs: []stance.SourceRef{{
			Source:          "docs",
			Ref:             "docs/stance-note",
			Day:             "2026-12-15",
			Quote:           summary,
			SpeakerStatus:   stance.SpeakerVerifiedSelf,
			SpeakerVerified: true,
		}},
		UpdatedAt:  time.Now().UTC().Format(time.RFC3339Nano),
		Confidence: stance.ConfidenceHigh,
		Status:     stance.StatusActive,
	}
	rec.ID = stance.DeterministicID(rec.Layer, rec.Domain, rec.Topic, rec.StanceSummary)
	if _, err := st.Upsert(rec); err != nil {
		t.Fatalf("stance.Upsert: %v", err)
	}
	if err := stance.SaveAtomic(dir, st); err != nil {
		t.Fatalf("stance.SaveAtomic: %v", err)
	}
	return rec.ID
}

func TestStanceSnapshotIsolationAndConcurrentRace(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.Lock()
	st.S.Entries["rule-core"] = &entry.Entry{
		ID:     "rule-core",
		Facet:  entry.Interaction,
		Grain:  entry.Class,
		Status: entry.Stable,
		Text:   "Keep diffs minimal and focused",
		Last:   "2026-12-15",
	}
	st.Unlock()

	a := newApp()
	a.dataDir = dir
	a.c = &curate.Curator{
		St:   st,
		Cfg:  curate.Defaults(),
		Live: &curate.Live{},
		Now:  func() time.Time { return time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC) },
	}

	callMemory := func(raw string) memsrc.Result {
		t.Helper()
		ans, err := a.memory(context.Background(), "entries", json.RawMessage(raw))
		if err != nil {
			t.Fatalf("memory(%s) err: %v", raw, err)
		}
		res, ok := ans.(memsrc.Result)
		if !ok {
			t.Fatalf("memory(%s) returned %T, want memsrc.Result", raw, ans)
		}
		return res
	}

	stanceID := seedTestStanceFile(t, dir, "snapshot isolation", "Serve stances strictly from immutable Publish snapshots")

	// 1) Default stance_layer="off": Publish() does not load stances and memory() exposes zero stance entries.
	st.Lock()
	a.c.Publish()
	st.Unlock()
	if views, gen := a.c.StancesSnapshot(); len(views) != 0 || gen != 0 {
		t.Fatalf("under off, StancesSnapshot = (%d, %d), want (0, 0)", len(views), gen)
	}
	resOff := callMemory(`{"contribution":"memory","limit":50,"layers":["stance"]}`)
	if len(resOff.Entries) != 0 {
		t.Fatalf("memory(off) returned %d stance entries, want 0", len(resOff.Entries))
	}

	// 2) stance_layer="shadow": Publish() skips loading stances and serving omits stances.
	a.c.UpdateConfig(func(cf *curate.Config) { cf.StanceLayer = curate.StanceLayerShadow })
	st.Lock()
	a.c.Publish()
	st.Unlock()
	if views, gen := a.c.StancesSnapshot(); len(views) != 0 || gen != 0 {
		t.Fatalf("under shadow, StancesSnapshot = (%d, %d), want (0, 0)", len(views), gen)
	}
	a.invalidateLocalMemoryCaches()
	resShadow := callMemory(`{"contribution":"memory","limit":50,"layers":["stance"]}`)
	if len(resShadow.Entries) != 0 {
		t.Fatalf("memory(shadow) returned %d stance entries, want 0", len(resShadow.Entries))
	}

	// 3) stance_layer="on": serving exposes the published immutable stance snapshot.
	a.c.UpdateConfig(func(cf *curate.Config) { cf.StanceLayer = curate.StanceLayerOn })
	st.Lock()
	a.c.Publish()
	st.Unlock()
	a.invalidateLocalMemoryCaches()
	resOn := callMemory(`{"contribution":"memory","limit":50,"layers":["stance"],"projects":["atlas-core"]}`)
	if len(resOn.Entries) != 1 || resOn.Entries[0].ID != stanceID {
		t.Fatalf("memory(on) got %+v, want [%s]", resOn.Entries, stanceID)
	}
	if resOn.Entries[0].Standing {
		t.Errorf("served stance entry must have Standing=false")
	}

	// 4) Prove serving never performs synchronous disk reads: removing stances-state.json
	//    without calling Publish() must keep serving the published immutable snapshot intact.
	if err := os.Remove(stance.FilePath(dir)); err != nil {
		t.Fatalf("remove stances-state.json: %v", err)
	}
	a.invalidateLocalMemoryCaches()
	resCachedSnap := callMemory(`{"contribution":"memory","limit":50,"layers":["stance"]}`)
	if len(resCachedSnap.Entries) != 1 || resCachedSnap.Entries[0].ID != stanceID {
		t.Fatalf("expected published immutable snapshot to stay intact until next Publish(), got %+v", resCachedSnap.Entries)
	}

	// 5) Concurrent -race stress: readers calling memory() while writers mutate stances-state.json,
	//    call Publish() under store lock, and hot-toggle stance_layer via UpdateConfig.
	seedTestStanceFile(t, dir, "snapshot isolation", "Serve stances strictly from immutable Publish snapshots")
	var wg sync.WaitGroup
	stop := make(chan struct{})

	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_, err := a.memory(context.Background(), "entries", json.RawMessage(`{"contribution":"memory","limit":20,"layers":["stance","domain_principle"],"domain":"work"}`))
					if err != nil && !errors.Is(err, memsrc.ErrBadAfter) {
						t.Errorf("concurrent memory() error: %v", err)
						return
					}
				}
			}
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		modes := []string{curate.StanceLayerOn, curate.StanceLayerShadow, curate.StanceLayerOff, curate.StanceLayerOn}
		for i := 0; i < 20; i++ {
			seedTestStanceFile(t, dir, "concurrent topic", "Deterministic stance iteration "+string(rune('A'+(i%26))))
			mode := modes[i%len(modes)]
			a.c.UpdateConfig(func(cf *curate.Config) { cf.StanceLayer = mode })
			st.Lock()
			a.c.Publish()
			st.Unlock()
			a.invalidateLocalMemoryCaches()
		}
		close(stop)
	}()

	wg.Wait()
}

type fakeCLIStanceModel struct{}

func (fakeCLIStanceModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	if !r.StrictModels {
		return model.Response{}, errors.New("StrictModels not set")
	}
	for _, m := range r.Models {
		if !stance.IsAllowedStanceModel(m) {
			return model.Response{}, errors.New("disallowed model reached Complete")
		}
	}
	return model.Response{
		Text:  `{"candidates":[{"layer":"stance","domain":"work","topic":"cli testing","projects":["atlas-core"],"stance_summary":"Run deterministic offline CLI tests with fake models","quote":"run offline CLI tests with fake models","confidence":"high"}]}`,
		Model: "gemini-2.5-flash",
	}, nil
}

func TestStanceCLISubcommands(t *testing.T) {
	dir := t.TempDir()
	unitsFile := filepath.Join(dir, "units.json")
	units := []stance.Unit{{
		Source:           "docs",
		Ref:              "docs/cli-01",
		Day:              "2026-12-15",
		Body:             "Always run offline CLI tests with fake models before pushing.",
		HasSummaryOrBody: true,
		SpeakerStatus:    stance.SpeakerVerifiedSelf,
		SpeakerVerified:  true,
		Projects:         []string{"atlas-core"},
	}}
	raw, _ := json.Marshal(units)
	if err := os.WriteFile(unitsFile, raw, 0o600); err != nil {
		t.Fatalf("write units: %v", err)
	}

	// 1) Refuses GPT/o-series/unallowlisted models, forbidden providers, and forbidden CLI commands fail-closed.
	badInvocations := [][]string{
		{"-state", dir, "-units", unitsFile, "-model", "gpt-5.4"},
		{"-state", dir, "-units", unitsFile, "-model", "o3@2025"},
		{"-state", dir, "-units", unitsFile, "-model", "custom-alias"},
		{"-state", dir, "-units", unitsFile, "-pi", "-provider", "openai"},
		{"-state", dir, "-units", unitsFile, "-pi", "-provider", "azure-openai"},
		{"-state", dir, "-units", unitsFile, "-model-cmd", "codex"},
	}
	for _, argv := range badInvocations {
		var buf bytes.Buffer
		err := runStanceBackfillCommand(argv, fakeCLIStanceModel{}, &buf)
		if !errors.Is(err, stance.ErrNoAllowedModel) {
			t.Fatalf("argv=%v got err=%v, want ErrNoAllowedModel", argv, err)
		}
	}

	// 2) Runs backfill with injected model and writes stances-state.json.
	// Use a high memory-yield threshold because the full -race test binary's shadow RSS exceeds 240 MiB;
	// memory-pressure yielding itself is verified deterministically in internal/stance tests.
	var buf bytes.Buffer
	err := runStanceBackfillCommand([]string{"-state", dir, "-units", unitsFile, "-days", "30", "-memory-yield-mib", "16384"}, fakeCLIStanceModel{}, &buf)
	if err != nil {
		t.Fatalf("stance-backfill failed: %v", err)
	}
	if !strings.Contains(buf.String(), `"inserted": 1`) {
		t.Errorf("unexpected backfill output: %s", buf.String())
	}

	// 3) stance-status reports active=1 and default stance_layer=off.
	buf.Reset()
	if err := runStanceStatusCommand([]string{"-state", dir}, &buf); err != nil {
		t.Fatalf("stance-status failed: %v", err)
	}
	if !strings.Contains(buf.String(), `"state_file_exists": true`) || !strings.Contains(buf.String(), `"stance_layer": "off"`) {
		t.Errorf("unexpected stance-status output: %s", buf.String())
	}

	// 4) stance-audit passes with OK=true.
	buf.Reset()
	if err := runStanceAuditCommand([]string{"-state", dir}, &buf); err != nil {
		t.Fatalf("stance-audit failed: %v", err)
	}
	if !strings.Contains(buf.String(), `"ok": true`) {
		t.Errorf("unexpected stance-audit output: %s", buf.String())
	}

	// 5) Offline -model-dir replay (model.File returning Model="file") works cleanly:
	//    first pass writes <modelDir>/requests/<key>.json, then answering it under
	//    <modelDir>/answers/<key>.json allows replay to insert the record.
	fileStateDir := t.TempDir()
	modelDir := t.TempDir()
	buf.Reset()
	_ = runStanceBackfillCommand([]string{"-state", fileStateDir, "-units", unitsFile, "-days", "30", "-memory-yield-mib", "16384", "-model-dir", modelDir}, nil, &buf)
	reqEntries, err := os.ReadDir(filepath.Join(modelDir, "requests"))
	if err != nil || len(reqEntries) != 1 {
		t.Fatalf("expected 1 pending request in -model-dir, got entries=%d err=%v", len(reqEntries), err)
	}
	ansDir := filepath.Join(modelDir, "answers")
	if err := os.MkdirAll(ansDir, 0o700); err != nil {
		t.Fatalf("mkdir answers: %v", err)
	}
	ansBody := `{"candidates":[{"layer":"stance","domain":"work","topic":"file replay","projects":["atlas-core"],"stance_summary":"Use deterministic file replay for offline stance verification","quote":"run offline CLI tests with fake models","confidence":"high"}]}`
	if err := os.WriteFile(filepath.Join(ansDir, reqEntries[0].Name()), []byte(ansBody), 0o600); err != nil {
		t.Fatalf("write answer: %v", err)
	}
	buf.Reset()
	if err := runStanceBackfillCommand([]string{"-state", fileStateDir, "-units", unitsFile, "-days", "30", "-memory-yield-mib", "16384", "-model-dir", modelDir}, nil, &buf); err != nil {
		t.Fatalf("-model-dir replay failed: %v (out=%s)", err, buf.String())
	}
	if !strings.Contains(buf.String(), `"inserted": 1`) {
		t.Errorf("expected inserted=1 on -model-dir replay, got: %s", buf.String())
	}
}
