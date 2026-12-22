package models

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type recordCandidateGateway struct {
	name        string
	model       string
	answer      string
	hits        atomic.Int32
	status      atomic.Int32
	unavailable atomic.Bool
	server      *httptest.Server
}

func newRecordCandidateGateway(t *testing.T, name, model, answer string) *recordCandidateGateway {
	t.Helper()
	g := &recordCandidateGateway{name: name, model: model, answer: answer}
	g.server = httptest.NewServer(noCatalog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.hits.Add(1)
		if g.unavailable.Load() {
			status := g.status.Load()
			if status == 0 {
				status = http.StatusNotFound
			}
			w.WriteHeader(int(status))
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"not_found_error","code":"model_not_found","message":"unknown model"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": model, "stop_reason": "end_turn",
			"content": []map[string]string{{"type": "text", "text": answer}},
		})
	})))
	t.Cleanup(g.server.Close)
	return g
}

func putRecordCandidateGateways(t *testing.T, s *Component, gateways ...*recordCandidateGateway) {
	t.Helper()
	list := make([]StoredLauncher, 0, len(gateways))
	for _, g := range gateways {
		key, err := s.SealKey("candidate-key-" + g.name)
		if err != nil {
			t.Fatal(err)
		}
		list = append(list, StoredLauncher{KeySealed: key, ManagedLauncher: proto.ManagedLauncher{
			Name: g.name, Kind: "api", BaseURL: g.server.URL, Model: g.model,
		}})
	}
	putLaunchers(t, s, list...)
}

func TestModelConfigCandidatesRoundTripAndSparseSave(t *testing.T) {
	ctx := context.Background()
	primary := newRecordCandidateGateway(t, "primary", "primary-m", "primary answer")
	backup := newRecordCandidateGateway(t, "backup", "backup-m", "backup answer")
	f := newFakeHub().withMachine()
	f.ownModels = true
	s := newServiceOn(t, f, newMemStoreL3())
	putRecordCandidateGateways(t, s, primary, backup)

	legacy := assistantwire.ModelBinding{Provider: "launcher.primary", Model: "primary-m"}
	if err := s.SaveModelRecord(ctx, PurposeTranslate, 0, legacy); err != nil {
		t.Fatal(err)
	}
	record, err := s.ModelRecord(ctx, PurposeTranslate)
	if err != nil || record.Candidates != nil {
		t.Fatalf("legacy record = %+v, %v", record, err)
	}
	encoded, err := json.Marshal(record)
	if err != nil || strings.Contains(string(encoded), `"candidates"`) {
		t.Fatalf("legacy encoding = %s, %v", encoded, err)
	}

	body := `{"revision":0,"provider":"launcher.primary","model":"primary-m","candidates":{"mode":"custom","custom":[{"provider":"launcher.backup","model":"backup-m"}]}}`
	if res := modelRequest(s, http.MethodPatch, "kb", body); res.Code != http.StatusOK {
		t.Fatalf("save candidates: %d %s", res.Code, res.Body.String())
	}
	p := purposeOf(t, s, "kb")
	if p.Candidates == nil || p.Candidates.Mode != CandidatesCustom || len(p.Candidates.Custom) != 1 ||
		p.Candidates.Custom[0].Provider != "launcher.backup" || !p.Candidates.Custom[0].Available {
		t.Fatalf("serialized candidates = %+v", p.Candidates)
	}

	if res := modelRequest(s, http.MethodPatch, "kb", `{"revision":1,"model":"primary-m"}`); res.Code != http.StatusOK {
		t.Fatalf("sparse save: %d %s", res.Code, res.Body.String())
	}
	record, err = s.ModelRecord(ctx, "kb")
	if err != nil || record.Candidates == nil || len(record.Candidates.Custom) != 1 || record.Candidates.Custom[0] != (assistantwire.ModelBinding{Provider: "launcher.backup", Model: "backup-m"}) {
		t.Fatalf("candidates after sparse save = %+v, %v", record.Candidates, err)
	}
	if res := modelRequest(s, http.MethodPatch, "kb", `{"revision":2,"candidates":null}`); res.Code != http.StatusOK {
		t.Fatalf("clear candidates: %d %s", res.Code, res.Body.String())
	}
	record, err = s.ModelRecord(ctx, "kb")
	if err != nil || record.Candidates != nil {
		t.Fatalf("cleared candidates = %+v, %v", record.Candidates, err)
	}
	if p := purposeOf(t, s, "kb"); p.Candidates == nil || p.Candidates.Mode != candidatesOff || len(p.Candidates.Custom) != 0 {
		t.Fatalf("single-binding view = %+v", p.Candidates)
	}
}

func TestModelConfigCandidatesInheritAndDegradeInOrder(t *testing.T) {
	ctx := context.Background()
	primary := newRecordCandidateGateway(t, "primary", "primary-m", "primary answer")
	second := newRecordCandidateGateway(t, "second", "second-m", "second answer")
	third := newRecordCandidateGateway(t, "third", "third-m", "third answer")
	primary.unavailable.Store(true)
	second.status.Store(http.StatusBadRequest)
	second.unavailable.Store(true)
	f := newFakeHub().withMachine()
	f.ownModels = true
	s := newServiceOn(t, f, newMemStoreL3())
	putRecordCandidateGateways(t, s, primary, second, third)

	if err := s.SaveModelRecord(ctx, "kb", 0, assistantwire.ModelBinding{Provider: "launcher.primary", Model: "primary-m"}); err != nil {
		t.Fatal(err)
	}
	custom := &CandidateSetting{Mode: CandidatesCustom, Custom: []assistantwire.ModelBinding{
		{Provider: "launcher.second", Model: "second-m"},
		{Provider: "launcher.third", Model: "third-m"},
	}}
	if err := s.WriteModelRecord(ctx, PurposeTranslate, 0, assistantwire.ModelBinding{}, custom, true); err != nil {
		t.Fatal(err)
	}
	client := s.PurposeModel(PurposeTranslate)
	got, err := client.Complete(ctx, "", "hello", 32)
	if err != nil || got != "third answer" {
		t.Fatalf("ordered call = %q, %v", got, err)
	}
	if primary.hits.Load() != 1 || second.hits.Load() != 1 || third.hits.Load() != 1 {
		t.Fatalf("ordered hits = %d, %d, %d", primary.hits.Load(), second.hits.Load(), third.hits.Load())
	}
	for _, key := range []terminalCooldownKey{{Provider: "launcher.primary", Model: "primary-m"}, {Provider: "launcher.second", Model: "second-m"}} {
		if !s.terminalCooldown.CoolingDown(key) {
			t.Fatalf("expected terminal cooldown for %+v", key)
		}
	}
	logs := strings.Join(f.Logs(), "\n")
	if !strings.Contains(logs, "model fallback model_config.translate") || !strings.Contains(logs, "degrading to launcher.second/second-m") ||
		!strings.Contains(logs, "degrading to launcher.third/third-m") || !strings.Contains(logs, "HTTP 404") || !strings.Contains(logs, "HTTP 400") {
		t.Fatalf("fallback observations missing: %s", logs)
	}

	got, err = client.Complete(ctx, "", "again", 32)
	if err != nil || got != "third answer" || primary.hits.Load() != 1 || second.hits.Load() != 1 || third.hits.Load() != 2 {
		t.Fatalf("cooldown skip = %q, %v; hits %d, %d, %d", got, err, primary.hits.Load(), second.hits.Load(), third.hits.Load())
	}
	third.unavailable.Store(true)
	if _, err = client.Complete(ctx, "", "all fail", 32); !ai.IsModelUnavailable(err) {
		t.Fatalf("last available candidate error = %v", err)
	}
	before := [3]int32{primary.hits.Load(), second.hits.Load(), third.hits.Load()}
	if _, err = client.Complete(ctx, "", "all cool", 32); !ai.IsModelUnavailable(err) || !IsTerminalModelCooldown(err) {
		t.Fatalf("all unavailable error = %v", err)
	}
	after := [3]int32{primary.hits.Load(), second.hits.Load(), third.hits.Load()}
	if after != before {
		t.Fatalf("cooling-down candidates were called: before %v after %v", before, after)
	}
}

func TestModelProfileSwitchKeepsCandidateChain(t *testing.T) {
	for _, action := range []string{"activation", "rollback"} {
		t.Run(action, func(t *testing.T) {
			ctx := context.Background()
			primary := newRecordCandidateGateway(t, "primary", "primary-m", "primary answer")
			backup := newRecordCandidateGateway(t, "backup", "backup-m", "backup answer")
			s, f, st := modelServiceL3(t)
			f.ownModels = true
			putRecordCandidateGateways(t, s, primary, backup)
			candidates := &CandidateSetting{Mode: CandidatesCustom, Custom: []assistantwire.ModelBinding{{Provider: "launcher.backup", Model: "backup-m"}}}
			initial := ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.primary", Model: "primary-m"}, Candidates: candidates}
			if err := st.PutSetting(ctx, ModelRecordKey("kb"), initial); err != nil {
				t.Fatal(err)
			}
			selected := assistantwire.ModelBinding{Provider: "launcher.backup", Model: "backup-m"}
			storeProfiles(t, st, ModelProfile{ID: "selected", Name: "Selected", Purposes: map[string]assistantwire.ModelBinding{"kb": selected}})

			if _, err := s.ApplyModelProfile(ctx, "selected", ProfileActor{Kind: "hub"}); err != nil {
				t.Fatal(err)
			}
			want := selected
			if action == "rollback" {
				current, err := s.ModelRecord(ctx, "kb")
				if err != nil {
					t.Fatal(err)
				}
				current.Candidates = candidates
				if err := st.PutSetting(ctx, ModelRecordKey("kb"), current); err != nil {
					t.Fatal(err)
				}
				if _, err := s.RollbackModelProfile(ctx, ProfileActor{Kind: "hub"}); err != nil {
					t.Fatal(err)
				}
				want = initial.Binding
			}
			got, err := s.ModelRecord(ctx, "kb")
			if err != nil || got.Binding != want {
				t.Fatalf("binding after %s = %+v, %v; want %+v", action, got.Binding, err, want)
			}
			if got.Candidates == nil || got.Candidates.Mode != CandidatesCustom || len(got.Candidates.Custom) != 1 || got.Candidates.Custom[0] != candidates.Custom[0] {
				t.Fatalf("candidates after %s = %+v; want %+v", action, got.Candidates, candidates)
			}
		})
	}
}

func TestModelConfigCandidatesSkipOpenCircuitOnSharedPurpose(t *testing.T) {
	ctx := context.Background()
	primary := newRecordCandidateGateway(t, "primary", "primary-m", "primary answer")
	backup := newRecordCandidateGateway(t, "backup", "backup-m", "backup answer")
	f := newFakeHub().withMachine()
	f.ownModels = true
	s := newServiceOn(t, f, newMemStoreL3())
	putRecordCandidateGateways(t, s, primary, backup)
	binding := assistantwire.ModelBinding{Provider: "launcher.primary", Model: "primary-m"}
	if err := s.SaveModelRecord(ctx, "kb", 0, binding); err != nil {
		t.Fatal(err)
	}
	client := s.PurposeModel("kb.project")
	if got, err := client.Complete(ctx, "", "legacy", 32); err != nil || got != "primary answer" || backup.hits.Load() != 0 {
		t.Fatalf("legacy call = %q, %v", got, err)
	}

	custom := &CandidateSetting{Mode: CandidatesCustom, Custom: []assistantwire.ModelBinding{{Provider: "launcher.backup", Model: "backup-m"}}}
	if err := s.WriteModelRecord(ctx, "kb", 1, binding, custom, true); err != nil {
		t.Fatal(err)
	}
	primaryKey := PurposeHealthKey{Purpose: "kb.project", Provider: "launcher.primary", Model: "primary-m"}
	for range PurposeCircuitMinSamples {
		s.purposeHealth.Record(primaryKey, errors.New("upstream failure"), false, 0, false, nil)
	}
	before := primary.hits.Load()
	got, err := client.Complete(ctx, "", "fallback", 32)
	if err != nil || got != "backup answer" || primary.hits.Load() != before || backup.hits.Load() != 1 {
		t.Fatalf("circuit fallback = %q, %v; primary hits %d -> %d, backup %d", got, err, before, primary.hits.Load(), backup.hits.Load())
	}
	snap := s.purposeHealth.PurposeSnapshot(primaryKey.Purpose, primaryKey.Provider, primaryKey.Model)
	if snap == nil || snap.ActiveFallback != "launcher.backup/backup-m" || snap.FallbackRoutes == 0 {
		t.Fatalf("fallback health = %+v", snap)
	}
}

func TestModelConfigCandidatesSkipUnlistedLauncherDefaults(t *testing.T) {
	newService := func(t *testing.T) (*Component, *recordCandidateGateway, *recordCandidateGateway) {
		ctx := context.Background()
		primary := newRecordCandidateGateway(t, "primary", "primary-m", "primary answer")
		backup := newRecordCandidateGateway(t, "backup", "backup-m", "backup answer")
		f := newFakeHub().withMachine()
		f.ownModels = true
		s := newServiceOn(t, f, newMemStoreL3())
		putRecordCandidateGateways(t, s, primary, backup)
		stored := s.StoredLaunchers(ctx)
		for i := range stored {
			switch stored[i].Name {
			case "primary":
				stored[i].GatewayCatalog = gatewayCatalogForTest("other")
			case "backup":
				stored[i].GatewayCatalog = gatewayCatalogForTest("backup-m")
			}
		}
		stored = append(stored, StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
			Name: "auto-candidates", Kind: proto.KindFallback,
			Fallbacks: []proto.FallbackTarget{
				{Provider: "launcher.primary"},
				{Provider: "launcher.backup", Model: "backup-m"},
			},
		}})
		putLaunchers(t, s, stored...)
		return s, primary, backup
	}

	t.Run("purpose candidates", func(t *testing.T) {
		ctx := context.Background()
		s, primary, backup := newService(t)
		if err := s.SaveModelRecord(ctx, "kb", 0, assistantwire.ModelBinding{Provider: "launcher.primary"}); err != nil {
			t.Fatal(err)
		}
		custom := &CandidateSetting{Mode: CandidatesCustom, Custom: []assistantwire.ModelBinding{
			{Provider: "launcher.backup", Model: "backup-m"},
		}}
		if err := s.WriteModelRecord(ctx, PurposeTranslate, 0, assistantwire.ModelBinding{}, custom, true); err != nil {
			t.Fatal(err)
		}
		got, err := s.PurposeModel(PurposeTranslate).Complete(ctx, "", "hello", 32)
		if err != nil || got != "backup answer" {
			t.Fatalf("candidate chain = %q, %v; want backup answer", got, err)
		}
		if primary.hits.Load() != 0 || backup.hits.Load() != 1 {
			t.Fatalf("candidate hits = primary %d, backup %d; want 0, 1", primary.hits.Load(), backup.hits.Load())
		}
	})

	t.Run("fallback provider", func(t *testing.T) {
		ctx := context.Background()
		s, primary, backup := newService(t)
		if err := s.SaveModelRecord(ctx, "kb", 0, assistantwire.ModelBinding{Provider: "launcher.auto-candidates"}); err != nil {
			t.Fatal(err)
		}
		got, err := s.PurposeModel(PurposeTranslate).Complete(ctx, "", "hello", 32)
		if err != nil || got != "backup answer" {
			t.Fatalf("fallback chain = %q, %v; want backup answer", got, err)
		}
		if primary.hits.Load() != 0 || backup.hits.Load() != 1 {
			t.Fatalf("fallback hits = primary %d, backup %d; want 0, 1", primary.hits.Load(), backup.hits.Load())
		}
	})
}
