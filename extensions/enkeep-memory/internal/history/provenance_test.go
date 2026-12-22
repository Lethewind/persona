package history

// Tests for the history-archive provenance and prompt-version fields.
// Fully synthetic English data only; zero model calls. They pin:
//
//   - RawEntry.provenance and RawEntry.prompt, plus ExtractDoneRecord.prompt,
//     are optional/omitempty: legacy lines decode cleanly and re-marshal
//     byte-for-byte unchanged, fresh extractions stamp schema.DailyPrompt, and
//     zero-model mode-transition replays preserve the original extraction's
//     prompt version (never overwriting with schema.DailyPrompt);
//   - the write-point helper uses the single shared internal/provenance
//     derivation (ref-prefix -> source-code table + metadata session-class
//     classifier moved equivalently from curate/preclean.go) and reads
//     space/tags/name through the KB adapter's kbsrc.DecodeMeta with SplitRef;
//   - unknown/empty refs return nil (no guessed S8, no empty {}), and non-empty
//     QueueItem.Source coexists cleanly with Provenance.System on DailyInput.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/provenance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona/sdk/go/wire"
)

type recordingMetaSource struct {
	kbsrc.Source
	details map[string]wire.KBDetail
	gets    []string
}

func (r *recordingMetaSource) Get(ctx context.Context, kind, id string) (wire.KBDetail, error) {
	key := kind + "/" + id
	r.gets = append(r.gets, key)
	if d, ok := r.details[key]; ok {
		return d, nil
	}
	if r.Source != nil {
		return r.Source.Get(ctx, kind, id)
	}
	return wire.KBDetail{}, kbsrc.ErrNotFound
}

// TestRawEntryProvenanceAndPromptRoundTrip appends one legacy-shape line and
// one current-format line with prompt + provenance, then streams the month back and verifies
// byte-identical round-trip for legacy lines.
func TestRawEntryProvenanceAndPromptRoundTrip(t *testing.T) {
	arch, err := NewMonthlyRawArchive(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const month = "2026-06"
	legacy := RawEntry{
		Key: "e2-legacy-key", Chat: "chats/synth-legacy", Day: "2026-06-01",
		At: "2026-06-01T08:00:00Z", Step: "daily", Text: `{"observations":[]}`,
	}
	freshProv := &schema.Provenance{System: "S8", Space: "synth-space", Workspace: "synth-ws", SessionClass: "direct_human"}
	fresh := RawEntry{
		Key: "e2-fresh-key", Chat: "chats/synth-fresh", Day: "2026-06-02",
		At: "2026-06-02T08:01:00Z", Step: "daily", Prompt: schema.DailyPrompt, Text: `{"observations":[]}`,
		Provenance: freshProv,
	}
	if err := arch.Append(month, legacy); err != nil {
		t.Fatalf("append legacy: %v", err)
	}
	if err := arch.Append(month, fresh); err != nil {
		t.Fatalf("append fresh: %v", err)
	}

	var got []RawEntry
	if err := arch.StreamMonth(month, func(e RawEntry) error {
		got = append(got, e)
		return nil
	}); err != nil {
		t.Fatalf("stream: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len(entries) = %d, want 2", len(got))
	}
	if got[0].Key != legacy.Key || got[0].Prompt != "" || got[0].Provenance != nil {
		t.Fatalf("legacy row changed: %+v", got[0])
	}
	if got[1].Prompt != schema.DailyPrompt || !reflect.DeepEqual(got[1].Provenance, freshProv) {
		t.Fatalf("fresh row = %+v, want prompt=%q prov=%+v", got[1], schema.DailyPrompt, freshProv)
	}

	// Literal legacy archive line decodes cleanly and re-marshals byte-for-byte identical.
	const oldLine = `{"key":"e2-old","chat":"chats/synth-old","day":"2026-06-01","at":"2026-06-01T08:00:00Z","step":"daily","text":"{\"observations\":[]}"}`
	var old RawEntry
	if err := json.Unmarshal([]byte(oldLine), &old); err != nil {
		t.Fatal(err)
	}
	if old.Prompt != "" || old.Provenance != nil {
		t.Fatalf("old archive line decoded unexpected prompt/provenance fields: %+v", old)
	}
	reEncoded, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	if string(reEncoded) != oldLine {
		t.Fatalf("old RawEntry round-trip changed bytes:\n got %s\nwant %s", reEncoded, oldLine)
	}

	freshJSON, _ := json.Marshal(fresh)
	for _, frag := range []string{
		`"prompt":"` + schema.DailyPrompt + `"`,
		`"provenance":{"system":"S8","space":"synth-space","workspace":"synth-ws","session_class":"direct_human"}`,
	} {
		if !strings.Contains(string(freshJSON), frag) {
			t.Fatalf("fresh RawEntry JSON missing %s: %s", frag, freshJSON)
		}
	}
}

// TestExtractDoneRecordPromptRoundTrip verifies that legacy extract-done lines
// decode with Prompt=="" and re-marshal byte-for-byte unchanged, while new
// records persist Prompt.
func TestExtractDoneRecordPromptRoundTrip(t *testing.T) {
	const oldDoneLine = `{"key":"synth-chat-1\u00002010-01-01\u0000fp-1","chat":"synth-chat-1","day":"2010-01-01","fingerprint":"fp-1","batch":"unit-test","mode":"shadow","at":"2026-12-05T02:00:00Z","month":"2010-01","archive_key":"h3/synth-chat-1/2010-01-01#fp-1","answer_bytes":42,"observations":1,"entries":1,"slots":1,"model_calls":1}`
	var rec ExtractDoneRecord
	if err := json.Unmarshal([]byte(oldDoneLine), &rec); err != nil {
		t.Fatalf("unmarshal legacy done record: %v", err)
	}
	if rec.Prompt != "" {
		t.Fatalf("legacy done record Prompt = %q, want empty", rec.Prompt)
	}
	reEncoded, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if string(reEncoded) != oldDoneLine {
		t.Fatalf("legacy ExtractDoneRecord round-trip changed bytes:\n got %s\nwant %s", reEncoded, oldDoneLine)
	}

	hs, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ds := hs.ExtractDone()
	recWithPrompt := rec
	recWithPrompt.Prompt = schema.DailyPrompt
	if err := ds.Append(recWithPrompt); err != nil {
		t.Fatal(err)
	}
	got, ok, err := hs.ExtractDone().Latest(rec.Chat, rec.Day, rec.Fingerprint)
	if err != nil || !ok {
		t.Fatalf("Latest = (%+v,%v,%v)", got, ok, err)
	}
	if got.Prompt != schema.DailyPrompt {
		t.Fatalf("reloaded done Prompt = %q, want %q", got.Prompt, schema.DailyPrompt)
	}
}

// TestHistoryFreshExtractAndModeTransitionReplayPrompt verifies prompt preservation:
//   - fresh extraction writes schema.DailyPrompt on BOTH RawEntry and ExtractDoneRecord;
//   - mode-transition replay (shadow -> pilot, 0 model calls) preserves the
//     original record's Prompt ("" for legacy shadow records; "daily/20" for
//     stamped daily/20 records) and never stamps schema.DailyPrompt onto replays.
func TestHistoryFreshExtractAndModeTransitionReplayPrompt(t *testing.T) {
	t.Run("fresh_shadow_writes_current_prompt_on_archive_and_done", func(t *testing.T) {
		hs, kb, q, items := setupExecutorStore(t, 1)
		kb.addDay(items[0].Chat, items[0].Day, []string{"09:00 Me: I have a degree in Synthetic Studies and graduated in 1904."}, "")

		caller := &fakeCaller{answer: synthEduAnswer}
		cfg := DefaultExecConfig()
		cfg.Mode = ModeShadow
		cfg.Now = fixedClock()
		cfg.Model = caller
		cfg.MaxUnitsPerRun = 5
		cfg.MemorySample = func() int64 { return 100 }

		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
		if err != nil {
			t.Fatalf("RunExecute shadow: %v", err)
		}
		if rep.ModelCalls != 1 || rep.Shadow != 1 {
			t.Fatalf("unexpected shadow report: %+v", rep)
		}

		// Verify archive RawEntry carries Prompt == schema.DailyPrompt.
		arch, err := hs.RawArchive()
		if err != nil {
			t.Fatal(err)
		}
		var rows []RawEntry
		if err := arch.StreamMonth(items[0].Day[:7], func(e RawEntry) error {
			rows = append(rows, e)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].Prompt != schema.DailyPrompt {
			t.Fatalf("archived rows = %+v, want 1 row with Prompt=%q", rows, schema.DailyPrompt)
		}
		if rows[0].Provenance == nil || rows[0].Provenance.System != entry.SrcChat {
			t.Fatalf("archived row provenance = %+v, want S8", rows[0].Provenance)
		}

		// Verify ExtractDoneRecord carries Prompt == schema.DailyPrompt.
		doneRec, ok, err := hs.ExtractDone().Latest(items[0].Chat, items[0].Day, items[0].Fingerprint)
		if err != nil || !ok {
			t.Fatalf("ExtractDone.Latest = (%+v,%v,%v)", doneRec, ok, err)
		}
		if doneRec.Prompt != schema.DailyPrompt || doneRec.Replayed {
			t.Fatalf("fresh done record = %+v, want Prompt=%q Replayed=false", doneRec, schema.DailyPrompt)
		}
	})

	for _, tc := range []struct {
		name           string
		existingPrompt string
	}{
		{"mode_transition_replay_pre_e2_empty_prompt_stays_empty", ""},
		{"mode_transition_replay_daily20_prompt_stays_daily20", "daily/20"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hs, kb, q, items := setupExecutorStore(t, 1)
			it := items[0]
			month := it.Day[:7]
			archKey := ArchiveKeyFor(it.Chat, it.Day, it.Fingerprint)

			arch, err := hs.RawArchive()
			if err != nil {
				t.Fatal(err)
			}
			if err := arch.Append(month, RawEntry{
				Key: archKey, Chat: it.Chat, Day: it.Day, At: "2026-12-05T01:00:00Z",
				Step: "daily", Prompt: tc.existingPrompt, Text: synthEduAnswer,
			}); err != nil {
				t.Fatal(err)
			}
			if err := hs.ExtractDone().Append(ExtractDoneRecord{
				Key: QueueKey(it.Chat, it.Day, it.Fingerprint), Chat: it.Chat, Day: it.Day,
				Fingerprint: it.Fingerprint, Batch: it.Batch, Mode: string(ModeShadow),
				Prompt: tc.existingPrompt, At: "2026-12-05T01:00:00Z", Month: month,
				ArchiveKey: archKey, AnswerBytes: len(synthEduAnswer), Observations: 1,
				Entries: 1, Slots: 1, ModelCalls: 1,
			}); err != nil {
				t.Fatal(err)
			}

			// Replay in pilot mode with failIfCalled=true: zero model calls, mode transitions shadow -> pilot.
			caller := &fakeCaller{failIfCalled: true}
			sink := &memorySink{}
			cfg := DefaultExecConfig()
			cfg.Mode = ModePilot
			cfg.Now = fixedClock()
			cfg.Model = caller
			cfg.Sink = sink
			cfg.MaxUnitsPerRun = 5
			cfg.MemorySample = func() int64 { return 100 }

			rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
			if err != nil {
				t.Fatalf("RunExecute pilot replay: %v", err)
			}
			if rep.ModelCalls != 0 || rep.Replayed != 1 || rep.Acked != 1 {
				t.Fatalf("unexpected replay report: %+v", rep)
			}
			latest, ok, err := hs.ExtractDone().Latest(it.Chat, it.Day, it.Fingerprint)
			if err != nil || !ok {
				t.Fatalf("ExtractDone.Latest = (%+v,%v,%v)", latest, ok, err)
			}
			if latest.Mode != string(ModePilot) || !latest.Replayed {
				t.Fatalf("expected replayed pilot marker, got %+v", latest)
			}
			if latest.Prompt != tc.existingPrompt {
				t.Fatalf("replayed done Prompt = %q, want original %q (must not stamp %q)", latest.Prompt, tc.existingPrompt, schema.DailyPrompt)
			}
			if tc.existingPrompt == "" {
				wireBytes, _ := json.Marshal(latest)
				if strings.Contains(string(wireBytes), `"prompt"`) {
					t.Fatalf("legacy replayed done record must omit prompt on wire: %s", wireBytes)
				}
			}
		})
	}
}

// TestProvenanceSystemCodeStrict pins the ONE shared ref-prefix -> source
// code table (internal/provenance.SystemCodeStrict) together with SplitRef on
// the history lane: bare chat IDs normalize in SplitRef, never
// inside SystemCodeStrict; empty/blank refs and unknown prefixes return "".
func TestProvenanceSystemCodeStrict(t *testing.T) {
	cases := []struct {
		ref  string
		kind string
		want string
	}{
		{"chats/persona-synth-1", "", entry.SrcAssistant},
		{"agents/synth-agent-1", "", entry.SrcAgent},
		{"segments/synth-seg-1", "", entry.SrcTools},
		{"chats/synth-seg", "segments", entry.SrcTools},
		{"", "segments", entry.SrcTools},
		{"asks/synth-ask-1", "", entry.SrcAsk},
		{"todos/synth-todo-1", "", entry.SrcTodo},
		{"about/synth-about", "", entry.SrcAbout},
		{"memory/synth-mem", "", entry.SrcMemory},
		{"recordings/synth-rec", "", entry.SrcRecording},
		{"ledger/synth-ledger", "", entry.SrcLedger},
		{"chats/synth-chat-dm", "", entry.SrcChat},
		{"persona-synth-1", "", ""},  // bare ID: normalized in SplitRef, not in shared table
		{"synth-bare-chat", "", ""},  // bare ID: normalized in SplitRef, not in shared table
		{"", "", ""},                 // empty reference: unknown, no guess
		{"   ", "", ""},              // blank reference
		{"external/synth-x", "", ""}, // unknown prefixed kind: strict empty
		{"synth-conn/123", "", ""},   // unknown connector prefix: strict empty
	}
	for _, tc := range cases {
		if got := provenance.SystemCodeStrict(tc.ref, tc.kind); got != tc.want {
			t.Errorf("SystemCodeStrict(%q,%q) = %q, want %q", tc.ref, tc.kind, got, tc.want)
		}
	}
}

// TestArchiveProvenanceFallbackFakeKB: a KB port that is not the production
// adapter yields only the derivable system code; no error and no invented fields.
func TestArchiveProvenanceFallbackFakeKB(t *testing.T) {
	deps := ExecDeps{KB: newFakeKB()}
	p := archiveProvenance(context.Background(), deps, QueueItem{Chat: "synth-chat-001", Day: "2026-06-01"}, KBDay{})
	if p == nil {
		t.Fatal("provenance block is nil; bare chat id resolves to S8")
	}
	if p.System != entry.SrcChat || p.Space != "" || p.Workspace != "" || p.SessionClass != "" {
		t.Fatalf("fallback provenance = %+v, want only system S8", p)
	}
}

// TestArchiveProvenanceAdapterEdges verifies provenance edge cases on the
// history adapter path: empty/unknown refs omit the block, prefixed refs split
// (kind, id) for meta lookup, by_persona applies only to agents, and S1 chats
// run the shared CheckS1Lines check (leaving SessionClass empty when no lines
// are available).
func TestArchiveProvenanceAdapterEdges(t *testing.T) {
	root := t.TempDir()
	chatDir := filepath.Join(root, "chats", "eng-e2")
	if err := os.MkdirAll(filepath.Join(chatDir, "messages"), 0o700); err != nil {
		t.Fatal(err)
	}
	meta := `{
  "id": "eng-e2",
  "source": "synth-chat-source",
  "kind": "dm",
  "name": "Synthetic E2 English DM",
  "space": "synth-space",
  "tags": ["workspace:synth-ws", "session_class:direct_human"],
  "messages": 1,
  "last_at": "2026-06-01T08:00:00Z"
}
`
	if err := os.WriteFile(filepath.Join(chatDir, "meta.json"), []byte(meta), 0o600); err != nil {
		t.Fatal(err)
	}
	fx, err := kbsrc.LoadFixture(root)
	if err != nil {
		t.Fatal(err)
	}
	src := &recordingMetaSource{
		Source: fx,
		details: map[string]wire.KBDetail{
			"agents/a1": {
				Kind: "agents", ID: "a1",
				Meta: json.RawMessage(`{"id":"a1","kind":"agent","name":"Synth Dispatched Agent","tags":["workspace:synth-agent-ws","by_persona"]}`),
			},
			"agents/a2": {
				Kind: "agents", ID: "a2",
				Meta: json.RawMessage(`{"id":"a2","kind":"agent","name":"Synth Untagged Agent","tags":["workspace:synth-agent-ws"]}`),
			},
			"chats/synth-dm-bypersona": {
				Kind: "chats", ID: "synth-dm-bypersona",
				Meta: json.RawMessage(`{"id":"synth-dm-bypersona","kind":"dm","name":"Synth DM","tags":["by_persona"]}`),
			},
			"chats/persona-cron-meta": {
				Kind: "chats", ID: "persona-cron-meta",
				Meta: json.RawMessage(`{"id":"persona-cron-meta","kind":"assistant","name":"Daily cron patrol"}`),
			},
		},
	}
	deps := ExecDeps{KB: NewKBSourceAdapter(src)}
	ctx := context.Background()

	// 1. Empty / blank / unknown prefixed refs -> nil (no guessed S8, no {}).
	for _, bad := range []string{"", "   ", "external/x", "synth-conn/123", "chats/", "/bad"} {
		if got := archiveProvenance(ctx, deps, QueueItem{Chat: bad, Day: "2026-06-01"}, KBDay{}); got != nil {
			t.Errorf("archiveProvenance(%q) = %+v, want nil", bad, got)
		}
	}

	// 2. Bare chat id and prefixed chats/<id> resolve identically via adapter split.
	wantChat := &schema.Provenance{
		System: entry.SrcChat, Space: "synth-space", Workspace: "synth-ws", SessionClass: string(entry.SessionDirectHuman),
	}
	for _, ref := range []string{"eng-e2", "chats/eng-e2"} {
		got := archiveProvenance(ctx, deps, QueueItem{Chat: ref, Day: "2026-06-01"}, KBDay{})
		if !reflect.DeepEqual(got, wantChat) {
			t.Errorf("archiveProvenance(%q) = %+v, want %+v", ref, got, wantChat)
		}
	}

	// 3. Prefixed agents/a1 splits into ("agents","a1") and classifies by_persona -> dispatched_task.
	gotA1 := archiveProvenance(ctx, deps, QueueItem{Chat: "agents/a1", Day: "2026-06-01"}, KBDay{})
	wantA1 := &schema.Provenance{System: entry.SrcAgent, Workspace: "synth-agent-ws", SessionClass: string(entry.SessionDispatchedTask)}
	if !reflect.DeepEqual(gotA1, wantA1) {
		t.Errorf("archiveProvenance(agents/a1) = %+v, want %+v", gotA1, wantA1)
	}

	// 4. Untagged agents/a2 keeps SessionClass empty (no S3 line heuristics on history lane).
	gotA2 := archiveProvenance(ctx, deps, QueueItem{Chat: "agents/a2", Day: "2026-06-01"}, KBDay{})
	wantA2 := &schema.Provenance{System: entry.SrcAgent, Workspace: "synth-agent-ws"}
	if !reflect.DeepEqual(gotA2, wantA2) {
		t.Errorf("archiveProvenance(agents/a2) = %+v, want %+v", gotA2, wantA2)
	}

	// 5. Plain chat carrying by_persona must NOT become dispatched_task (matches preclean.go).
	gotDM := archiveProvenance(ctx, deps, QueueItem{Chat: "chats/synth-dm-bypersona", Day: "2026-06-01"}, KBDay{})
	wantDM := &schema.Provenance{System: entry.SrcChat}
	if !reflect.DeepEqual(gotDM, wantDM) {
		t.Errorf("archiveProvenance(chats/synth-dm-bypersona) = %+v, want %+v", gotDM, wantDM)
	}

	// 6. S1 persona chat: bare id with human lines -> direct_human; without lines -> empty (no guess);
	// all-cron lines or scheduled meta name -> scheduled.
	humanDay := KBDay{Day: "2026-06-01", Messages: []KBMessage{{N: 1, Text: "09:00 Me: Summarize the release checklist."}}}
	cronDay := KBDay{Day: "2026-06-01", Messages: []KBMessage{{N: 1, Text: "09:00 Me: [cron] send the summary to the user"}}}
	if got := archiveProvenance(ctx, deps, QueueItem{Chat: "persona-synth-human", Day: "2026-06-01"}, humanDay); got == nil ||
		got.System != entry.SrcAssistant || got.SessionClass != string(entry.SessionDirectHuman) {
		t.Errorf("bare S1 with human lines = %+v, want S1 / direct_human", got)
	}
	if got := archiveProvenance(ctx, deps, QueueItem{Chat: "persona-synth-nolines", Day: "2026-06-01"}, KBDay{}); got == nil ||
		got.System != entry.SrcAssistant || got.SessionClass != "" {
		t.Errorf("bare S1 without lines = %+v, want S1 / empty session_class", got)
	}
	if got := archiveProvenance(ctx, deps, QueueItem{Chat: "chats/persona-synth-cron", Day: "2026-06-01"}, cronDay); got == nil ||
		got.System != entry.SrcAssistant || got.SessionClass != string(entry.SessionScheduled) {
		t.Errorf("S1 all-cron lines = %+v, want S1 / scheduled", got)
	}
	if got := archiveProvenance(ctx, deps, QueueItem{Chat: "chats/persona-cron-meta", Day: "2026-06-01"}, humanDay); got == nil ||
		got.System != entry.SrcAssistant || got.SessionClass != string(entry.SessionScheduled) {
		t.Errorf("S1 scheduled meta name = %+v, want S1 / scheduled", got)
	}

	// Confirm SplitRef actually passed ("agents","a1") and ("chats","eng-e2") to Src.Get.
	hasGet := func(want string) bool {
		for _, g := range src.gets {
			if g == want {
				return true
			}
		}
		return false
	}
	if !hasGet("chats/eng-e2") || !hasGet("agents/a1") {
		t.Errorf("expected split Src.Get calls for chats/eng-e2 and agents/a1, got %v", src.gets)
	}
}

// TestHistoryInputProvenanceMatchesArchiveRow verifies the provenance wiring for
// the history lane: the model input carries the same provenance block as the
// archive row, AND a non-empty QueueItem.Source stays unchanged as the top-level
// contract `source` while `provenance.system` carries the normalized S-code.
func TestHistoryInputProvenanceMatchesArchiveRow(t *testing.T) {
	root := t.TempDir()
	chatDir := filepath.Join(root, "chats", "eng-e2")
	if err := os.MkdirAll(filepath.Join(chatDir, "messages"), 0o700); err != nil {
		t.Fatal(err)
	}
	meta := `{
  "id": "eng-e2",
  "source": "synth-mail",
  "kind": "dm",
  "name": "Synthetic E2 English DM",
  "space": "synth-space",
  "tags": ["workspace:synth-ws", "session_class:direct_human"],
  "messages": 1,
  "last_at": "2026-06-01T08:00:00Z"
}
`
	if err := os.WriteFile(filepath.Join(chatDir, "meta.json"), []byte(meta), 0o600); err != nil {
		t.Fatal(err)
	}
	fx, err := kbsrc.LoadFixture(root)
	if err != nil {
		t.Fatal(err)
	}
	deps := ExecDeps{KB: NewKBSourceAdapter(fx)}
	item := QueueItem{Chat: "eng-e2", Day: "2026-06-01", Source: "synth-mail"}
	day := KBDay{Day: "2026-06-01", Messages: []KBMessage{
		{N: 1, Text: "09:00 SynthPol: Synthetic line about the rollback rule"},
	}}
	prov := archiveProvenance(context.Background(), deps, item, day)
	wantProv := &schema.Provenance{
		System:       entry.SrcChat,
		Space:        "synth-space",
		Workspace:    "synth-ws",
		SessionClass: string(entry.SessionDirectHuman),
	}
	if !reflect.DeepEqual(prov, wantProv) {
		t.Fatalf("shared provenance = %+v, want %+v", prov, wantProv)
	}
	in := BuildDailyInput(item, day, "dm", "en", prov)
	if in.Provenance != prov {
		t.Fatal("BuildDailyInput must attach the exact shared provenance pointer")
	}
	if in.Source != "synth-mail" {
		t.Fatalf("top-level Source = %q, want synth-mail (legacy field unchanged)", in.Source)
	}
	row := RawEntry{Key: "archive-key", Chat: item.Chat, Day: item.Day, Step: "daily",
		Prompt: schema.DailyPrompt, Text: `{"observations":[]}`, Provenance: prov}
	if !reflect.DeepEqual(in.Provenance, row.Provenance) {
		t.Fatalf("input provenance %+v != archive row provenance %+v", in.Provenance, row.Provenance)
	}
	req, err := RenderContractRequest(item, in)
	if err != nil {
		t.Fatal(err)
	}
	var wireIn struct {
		Source     string             `json:"source"`
		Provenance *schema.Provenance `json:"provenance"`
	}
	if err := json.Unmarshal([]byte(req.UserJSON), &wireIn); err != nil {
		t.Fatalf("decode request user JSON: %v", err)
	}
	if wireIn.Source != "synth-mail" {
		t.Fatalf("request wire source = %q, want synth-mail", wireIn.Source)
	}
	if !reflect.DeepEqual(wireIn.Provenance, wantProv) {
		t.Fatalf("request provenance = %+v, want %+v", wireIn.Provenance, wantProv)
	}
	for _, frag := range []string{`"source":"synth-mail"`, `"provenance":{`, `"system":"S8"`, `"space":"synth-space"`,
		`"workspace":"synth-ws"`, `"session_class":"direct_human"`} {
		if !strings.Contains(req.UserJSON, frag) {
			t.Errorf("history request JSON missing %s: %s", frag, req.UserJSON)
		}
	}
}

// TestHistoryBuildDailyInputLegacyJSONWithoutProvenance pins the byte-identical
// legacy request shape when no provenance block is supplied.
func TestHistoryBuildDailyInputLegacyJSONWithoutProvenance(t *testing.T) {
	item := QueueItem{Chat: "synth-chat-001", Day: "2026-06-01"}
	day := KBDay{Day: "2026-06-01", Messages: []KBMessage{
		{N: 1, Text: "09:00 SynthPol: Synthetic line"},
	}}
	in := BuildDailyInput(item, day, "dm", "en", nil)
	if in.Provenance != nil {
		t.Fatalf("nil provenance must stay unset, got %+v", in.Provenance)
	}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatal(err)
	}
	if _, ok := decoded["provenance"]; ok {
		t.Fatalf("legacy history input must omit provenance: %s", raw)
	}
	want := `{"day":"2026-06-01","chat":"synth-chat-001","chat_name":"synth-chat-001","kind":"dm","owner_names":null,"lines":[{"n":1,"time":"09:00","speaker":"SynthPol","text":"Synthetic line"}],"known_entities":null,"node_types":null,"predicates":null,"language":"en","graph":false,"user_word":"the user"}`
	if string(raw) != want {
		t.Fatalf("legacy BuildDailyInput JSON changed:\n got %s\nwant %s", raw, want)
	}
}
