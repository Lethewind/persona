package history

// Synthetic privacy and block-list regression tests. Every identifier, room
// label and message below is fictional; no real conversation text is used.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
)

func privacyTestConfig(mode RunMode, caller ContractCaller, sink HistorySink) ExecConfig {
	cfg := DefaultExecConfig()
	cfg.Mode = mode
	cfg.Now = fixedClock()
	cfg.Model = caller
	cfg.Sink = sink
	cfg.MaxUnitsPerRun = 10
	cfg.MemorySample = func() int64 { return 100 }
	return cfg
}

func runPrivacyTestRound(t *testing.T, hs *Store, kb *fakeKB, q *TypedQueue, cfg ExecConfig) *ExecReport {
	t.Helper()
	rep, err := RunExecute(t.Context(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil {
		t.Fatalf("RunExecute: %v", err)
	}
	return rep
}

func enqueueAgain(t *testing.T, q *TypedQueue, item QueueItem) {
	t.Helper()
	if _, err := q.EnqueueIfNew(item); err != nil {
		t.Fatalf("re-enqueue %s: %v", item.Chat, err)
	}
}

func TestBlockedChatSkipsArchivedReplayInEveryMode(t *testing.T) {
	for _, mode := range []RunMode{ModeShadow, ModePilot, ModeActive} {
		for _, byName := range []bool{false, true} {
			name := "id"
			if byName {
				name = "display-name"
			}
			t.Run(string(mode)+"/"+name, func(t *testing.T) {
				hs, kb, q, items := setupExecutorStore(t, 1)
				it := items[0]
				kb.addDay(it.Chat, it.Day, []string{"09:00 Me: synthetic public milestone line."}, "")
				kb.metas[it.Chat] = KBMeta{ID: it.Chat, Name: "Secret Synthesis Room", Source: "synth-im"}

				// Create a legacy shadow archive and done marker while unblocked.
				seed := &fakeCaller{answer: synthEduAnswer}
				seedCfg := privacyTestConfig(ModeShadow, seed, nil)
				seedRep := runPrivacyTestRound(t, hs, kb, q, seedCfg)
				if seedRep.DoneMarked != 1 || seedRep.Archived != 1 {
					t.Fatalf("seed shadow report = %+v, want one archive/done marker", seedRep)
				}
				doneBefore, err := hs.ExtractDone().Count()
				if err != nil {
					t.Fatal(err)
				}
				dayReadsBefore := kb.dayCallCount()

				caller := &fakeCaller{failIfCalled: true}
				sink := &memorySink{}
				cfg := privacyTestConfig(mode, caller, sink)
				if byName {
					cfg.BlockChats = []string{"  SECRET SYNTHESIS ROOM  "}
				} else {
					cfg.BlockChats = []string{"  " + strings.ToUpper(it.Chat) + "  "}
				}
				rep := runPrivacyTestRound(t, hs, kb, q, cfg)

				if rep.ExcludedByBlockedChat != 1 {
					t.Errorf("excluded_by_blocked_chat = %d, want 1", rep.ExcludedByBlockedChat)
				}
				if rep.ModelCalls != 0 || rep.Replayed != 0 || rep.Committed != 0 || rep.Acked != 0 {
					t.Errorf("blocked unit touched model/replay/commit/ack: %+v", rep)
				}
				if caller.calls.Load() != 0 {
					t.Errorf("model caller invoked %d times", caller.calls.Load())
				}
				if commits := sink.snapshot(); len(commits) != 0 {
					t.Errorf("sink commits = %d, want 0", len(commits))
				}
				if got := kb.dayCallCount(); got != dayReadsBefore {
					t.Errorf("day reads after block = %d, before = %d; blocked chat must not be scanned/read", got, dayReadsBefore)
				}
				doneAfter, err := hs.ExtractDone().Count()
				if err != nil {
					t.Fatal(err)
				}
				if doneAfter != doneBefore {
					t.Errorf("done markers changed from %d to %d", doneBefore, doneAfter)
				}
				pending, err := q.PendingCount()
				if err != nil {
					t.Fatal(err)
				}
				if pending != 1 {
					t.Errorf("pending = %d, want blocked item retained pending", pending)
				}
				if len(rep.Errors) != 0 {
					t.Errorf("policy exclusion recorded business errors: %v", rep.Errors)
				}
			})
		}
	}
}

func TestBlockedChatPrefilterDoesNotStarveAllowedItems(t *testing.T) {
	hs, kb, q, items := setupExecutorStore(t, 2)
	blocked, allowed := items[0], items[1]
	kb.addDay(blocked.Chat, blocked.Day, []string{"09:00 Me: blocked synthetic room line."}, "")
	kb.addDay(allowed.Chat, allowed.Day, []string{"09:00 Me: allowed synthetic room line."}, "")

	caller := &fakeCaller{answer: synthEduAnswer}
	sink := &memorySink{}
	cfg := privacyTestConfig(ModePilot, caller, sink)
	cfg.BlockChats = []string{blocked.Chat}
	cfg.MaxUnitsPerRun = 1
	rep := runPrivacyTestRound(t, hs, kb, q, cfg)

	if rep.ExcludedByBlockedChat != 1 || rep.ModelCalls != 1 || rep.Committed != 1 || rep.Acked != 1 {
		t.Fatalf("report = %+v, want one exclusion and one allowed unit", rep)
	}
	caller.mu.Lock()
	defer caller.mu.Unlock()
	if len(caller.reqs) != 1 || caller.reqs[0].Chat != allowed.Chat {
		t.Fatalf("requests = %+v, want only allowed chat %q", caller.reqs, allowed.Chat)
	}
	pending, err := q.Pending()
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Chat != blocked.Chat {
		t.Fatalf("pending = %+v, want only the blocked item", pending)
	}
}

func TestPrivacyAndBlockedSenderLinesRemovedBeforeModel(t *testing.T) {
	cases := []struct {
		name      string
		messages  []string
		forbidden string
		configure func(*ExecConfig)
	}{
		{
			name: "privacy-keyword",
			messages: []string{
				"09:00 Me: public alpha milestone line.",
				"09:01 Me: confidential needle-private detail.",
			},
			forbidden: "needle-private",
			configure: func(cfg *ExecConfig) { cfg.PrivacyKeywords = []string{"needle-private"} },
		},
		{
			name: "blocked-sender",
			messages: []string{
				"09:00 Me: public alpha milestone line.",
				"09:01 blocked-bot: blocked-sender needle-sender detail.",
			},
			forbidden: "needle-sender",
			configure: func(cfg *ExecConfig) { cfg.BlockSenders = []string{"  BLOCKED-BOT  "} },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hs, kb, q, items := setupExecutorStore(t, 1)
			it := items[0]
			kb.addDay(it.Chat, it.Day, tc.messages, "")
			caller := &fakeCaller{answer: synthEduAnswer}
			sink := &memorySink{}
			cfg := privacyTestConfig(ModePilot, caller, sink)
			tc.configure(&cfg)
			rep := runPrivacyTestRound(t, hs, kb, q, cfg)

			if rep.ModelCalls != 1 || rep.Committed != 1 {
				t.Fatalf("report = %+v, want one visible-line extraction", rep)
			}
			caller.mu.Lock()
			reqs := append([]ContractRequest(nil), caller.reqs...)
			caller.mu.Unlock()
			if len(reqs) != 1 {
				t.Fatalf("requests = %d, want 1", len(reqs))
			}
			if strings.Contains(reqs[0].UserJSON, tc.forbidden) {
				t.Fatalf("model JSON contains forbidden line text %q", tc.forbidden)
			}
			var in schema.DailyInput
			if err := json.Unmarshal([]byte(reqs[0].UserJSON), &in); err != nil {
				t.Fatalf("decode model input: %v", err)
			}
			if len(in.Lines) != 1 || !strings.Contains(in.Lines[0].Text, "public alpha milestone") {
				t.Fatalf("visible lines = %+v, want only the public line", in.Lines)
			}
		})
	}
}

func TestAllFilteredLinesSkipWithoutModelOrCommit(t *testing.T) {
	cases := []struct {
		name      string
		messages  []string
		configure func(*ExecConfig)
	}{
		{
			name:      "privacy-keyword",
			messages:  []string{"09:00 Me: only needle-private text is present."},
			configure: func(cfg *ExecConfig) { cfg.PrivacyKeywords = []string{"needle-private"} },
		},
		{
			name:      "blocked-sender",
			messages:  []string{"09:00 blocked-bot: only a blocked sender is present."},
			configure: func(cfg *ExecConfig) { cfg.BlockSenders = []string{"blocked-bot"} },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hs, kb, q, items := setupExecutorStore(t, 1)
			it := items[0]
			kb.addDay(it.Chat, it.Day, tc.messages, "")
			caller := &fakeCaller{answer: synthEduAnswer}
			sink := &memorySink{}
			cfg := privacyTestConfig(ModePilot, caller, sink)
			tc.configure(&cfg)
			rep := runPrivacyTestRound(t, hs, kb, q, cfg)

			if rep.SkippedByPrivacy != 1 || rep.Planned != 0 {
				t.Errorf("privacy skip/planned = %d/%d, want 1/0; report=%+v", rep.SkippedByPrivacy, rep.Planned, rep)
			}
			if rep.ModelCalls != 0 || rep.Committed != 0 || rep.Replayed != 0 || rep.Acked != 0 {
				t.Errorf("fully hidden unit touched model/replay/commit/ack: %+v", rep)
			}
			if caller.calls.Load() != 0 {
				t.Errorf("model caller invoked %d times", caller.calls.Load())
			}
			if commits := sink.snapshot(); len(commits) != 0 {
				t.Errorf("sink commits = %d, want 0", len(commits))
			}
			if n, err := hs.ExtractDone().Count(); err != nil || n != 0 {
				t.Errorf("done markers = %d, err=%v; want 0", n, err)
			}
			if len(rep.Errors) != 0 {
				t.Errorf("policy skip recorded errors: %v", rep.Errors)
			}
		})
	}
}

func TestPrivateChatIdentityIsBlankedInModelInput(t *testing.T) {
	t.Run("chat-id", func(t *testing.T) {
		hs, kb, q, items := setupExecutorStore(t, 1)
		it := items[0]
		caller := &fakeCaller{answer: synthEduAnswer}
		cfg := privacyTestConfig(ModePilot, caller, &memorySink{})
		cfg.PrivacyKeywords = []string{it.Chat}
		runPrivacyTestRound(t, hs, kb, q, cfg)

		req := onlyRequest(t, caller)
		if strings.Contains(req.UserJSON, it.Chat) {
			t.Fatal("model JSON still contains the private chat id")
		}
		var in schema.DailyInput
		if err := json.Unmarshal([]byte(req.UserJSON), &in); err != nil {
			t.Fatal(err)
		}
		if in.Chat != "" || in.ChatName != "" {
			t.Fatalf("chat fields = %q/%q, want both blank", in.Chat, in.ChatName)
		}
	})

	t.Run("readable-display-name", func(t *testing.T) {
		hs, kb, q, items := setupExecutorStore(t, 1)
		it := items[0]
		kb.metas[it.Chat] = KBMeta{ID: it.Chat, Name: "Secret Synthesis Room"}
		caller := &fakeCaller{answer: synthEduAnswer}
		cfg := privacyTestConfig(ModePilot, caller, &memorySink{})
		cfg.PrivacyKeywords = []string{"Secret Synthesis"}
		runPrivacyTestRound(t, hs, kb, q, cfg)

		req := onlyRequest(t, caller)
		if strings.Contains(req.UserJSON, "Secret Synthesis") {
			t.Fatal("model JSON contains the private display name")
		}
		var in schema.DailyInput
		if err := json.Unmarshal([]byte(req.UserJSON), &in); err != nil {
			t.Fatal(err)
		}
		if in.ChatName != "" {
			t.Fatalf("chat_name = %q, want blank", in.ChatName)
		}
		if in.Chat != it.Chat {
			t.Fatalf("chat id = %q, want unchanged %q", in.Chat, it.Chat)
		}
	})
}

func TestLegacyArchiveNotReplayedAfterContentGuards(t *testing.T) {
	cases := []struct {
		name      string
		messages  []string
		forbidden string
		configure func(*ExecConfig)
	}{
		{
			name: "privacy-keyword",
			messages: []string{
				"09:00 Me: public alpha milestone line.",
				"09:01 Me: confidential needle-private detail.",
			},
			forbidden: "needle-private",
			configure: func(cfg *ExecConfig) { cfg.PrivacyKeywords = []string{"needle-private"} },
		},
		{
			name: "blocked-sender",
			messages: []string{
				"09:00 Me: public alpha milestone line.",
				"09:01 blocked-bot: blocked-sender needle-sender detail.",
			},
			forbidden: "needle-sender",
			configure: func(cfg *ExecConfig) { cfg.BlockSenders = []string{"blocked-bot"} },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hs, kb, q, items := setupExecutorStore(t, 1)
			it := items[0]
			kb.addDay(it.Chat, it.Day, tc.messages, "")
			seed := &fakeCaller{answer: synthEduAnswer}
			seedCfg := privacyTestConfig(ModeShadow, seed, nil)
			if rep := runPrivacyTestRound(t, hs, kb, q, seedCfg); rep.DoneMarked != 1 {
				t.Fatalf("seed report = %+v", rep)
			}

			var logMu sync.Mutex
			var logs strings.Builder
			caller := &fakeCaller{failIfCalled: true}
			sink := &memorySink{}
			cfg := privacyTestConfig(ModePilot, caller, sink)
			tc.configure(&cfg)
			cfg.Logf = func(format string, args ...any) {
				logMu.Lock()
				defer logMu.Unlock()
				fmt.Fprintf(&logs, format, args...)
			}
			rep := runPrivacyTestRound(t, hs, kb, q, cfg)

			if rep.SkippedUnsafeArchive != 1 {
				t.Errorf("skipped_unsafe_archive = %d, want 1; report=%+v", rep.SkippedUnsafeArchive, rep)
			}
			if rep.ModelCalls != 0 || rep.Replayed != 0 || rep.Committed != 0 || rep.Acked != 0 {
				t.Errorf("unsafe legacy archive was used: %+v", rep)
			}
			if caller.calls.Load() != 0 || len(sink.snapshot()) != 0 {
				t.Errorf("caller/sink touched: calls=%d commits=%d", caller.calls.Load(), len(sink.snapshot()))
			}
			if len(rep.Errors) != 0 {
				t.Errorf("fail-closed policy skip recorded errors: %v", rep.Errors)
			}
			logMu.Lock()
			logText := logs.String()
			logMu.Unlock()
			if strings.Contains(logText, tc.forbidden) {
				t.Fatal("executor log captured the forbidden source text")
			}
			summaryBytes, err := os.ReadFile(hs.Path(LastRoundFileName))
			if err != nil {
				t.Fatalf("read last-round summary: %v", err)
			}
			if strings.Contains(string(summaryBytes), tc.forbidden) {
				t.Fatal("last-round summary contains forbidden source text")
			}
		})
	}
}

func TestFilteredArchiveCanReplayUnderSameGuard(t *testing.T) {
	hs, kb, q, items := setupExecutorStore(t, 1)
	it := items[0]
	kb.addDay(it.Chat, it.Day, []string{
		"09:00 Me: public alpha milestone line.",
		"09:01 Me: confidential needle-private detail.",
	}, "")
	privacy := []string{"needle-private"}

	firstCaller := &fakeCaller{answer: synthEduAnswer}
	firstSink := &memorySink{}
	firstCfg := privacyTestConfig(ModePilot, firstCaller, firstSink)
	firstCfg.PrivacyKeywords = privacy
	first := runPrivacyTestRound(t, hs, kb, q, firstCfg)
	if first.Committed != 1 || first.Acked != 1 || first.DoneMarked != 1 {
		t.Fatalf("first filtered run = %+v, want committed/acked/marked", first)
	}
	rec, has, err := hs.ExtractDone().Latest(it.Chat, it.Day, it.Fingerprint)
	if err != nil || !has {
		t.Fatalf("latest done record: has=%v err=%v", has, err)
	}
	if rec.PrivacyGuard == "" {
		t.Fatal("fresh filtered extraction did not persist its guard hash")
	}

	enqueueAgain(t, q, it)
	replayCaller := &fakeCaller{failIfCalled: true}
	replaySink := &memorySink{}
	secondCfg := privacyTestConfig(ModeActive, replayCaller, replaySink)
	secondCfg.PrivacyKeywords = append([]string(nil), privacy...)
	second := runPrivacyTestRound(t, hs, kb, q, secondCfg)
	if second.Replayed != 1 || second.ModelCalls != 0 || second.Committed != 1 {
		t.Fatalf("same-guard replay report = %+v, want one safe replay/commit", second)
	}
	if replayCaller.calls.Load() != 0 {
		t.Fatalf("replay caller invoked %d times", replayCaller.calls.Load())
	}
}

func TestEmptyPrivacyListsPreserveLegacyInputAndReplay(t *testing.T) {
	item := QueueItem{Chat: "synth-chat-empty", Day: "2025-06-15", Source: "synth-im"}
	day := KBDay{Messages: []KBMessage{{N: 1, Text: "09:00 Me: unchanged public line."}}}
	legacy := BuildDailyInput(item, day, "", "en", nil)
	zero := BuildDailyInput(item, day, "", "en", nil, InputPrivacy{})
	emptySlices := BuildDailyInput(item, day, "", "en", nil, InputPrivacy{
		Keywords:     []string{},
		BlockSenders: []string{},
	})
	if fmt.Sprintf("%#v", legacy) != fmt.Sprintf("%#v", zero) ||
		fmt.Sprintf("%#v", legacy) != fmt.Sprintf("%#v", emptySlices) {
		t.Fatalf("empty privacy changed input:\nlegacy=%#v\nzero=%#v\nempty=%#v", legacy, zero, emptySlices)
	}
	if legacy.Chat != item.Chat || legacy.ChatName != item.Chat || len(legacy.Lines) != 1 {
		t.Fatalf("legacy input shape changed: %+v", legacy)
	}
	if privacyGuardID(nil, nil) != "" || privacyGuardID([]string{}, []string{}) != "" {
		t.Fatal("empty lists must not create an archive guard id")
	}

	hs, kb, q, items := setupExecutorStore(t, 1)
	it := items[0]
	firstCfg := privacyTestConfig(ModePilot, &fakeCaller{answer: synthEduAnswer}, &memorySink{})
	if rep := runPrivacyTestRound(t, hs, kb, q, firstCfg); rep.Committed != 1 {
		t.Fatalf("first run = %+v", rep)
	}
	enqueueAgain(t, q, it)
	dayReadsBefore := kb.dayCallCount()
	metaReadsBefore := kb.getCount()
	replayCfg := privacyTestConfig(ModeActive, &fakeCaller{failIfCalled: true}, &memorySink{})
	replayCfg.PrivacyKeywords = []string{}
	replayCfg.BlockChats = []string{}
	replayCfg.BlockSenders = []string{}
	rep := runPrivacyTestRound(t, hs, kb, q, replayCfg)
	if rep.Replayed != 1 || rep.ModelCalls != 0 {
		t.Fatalf("empty-list replay = %+v, want zero-model replay", rep)
	}
	if got := kb.dayCallCount() - dayReadsBefore; got != 1 {
		t.Fatalf("day reads during empty-list replay = %d, want only the one planning-scan read", got)
	}
	if got := kb.getCount() - metaReadsBefore; got != 0 {
		t.Fatalf("metadata reads with empty block/privacy lists = %d, want 0", got)
	}
}

func requirePrivacySkipMarker(t *testing.T, hs *Store, item QueueItem, guard, reason string) {
	t.Helper()
	store := hs.PrivacySkips()
	if err := store.Load(); err != nil {
		t.Fatalf("load privacy skips: %v", err)
	}
	rec, ok := store.Match(QueueKey(item.Chat, item.Day, item.Fingerprint), guard)
	if !ok {
		t.Fatalf("missing privacy skip marker for %s", item.Chat)
	}
	if rec.Reason != reason {
		t.Fatalf("skip reason = %q, want %q", rec.Reason, reason)
	}
}

func TestUnsafeArchivesDoNotConsumeExecutionSlotsAcrossRounds(t *testing.T) {
	const badUnits = 3 // greater than MaxUnitsPerRun below
	hs, kb, q, badItems := setupExecutorStore(t, badUnits)
	for _, it := range badItems {
		kb.addDay(it.Chat, it.Day, []string{
			"09:00 Me: public alpha milestone line.",
			"09:01 blocked-bot: needle-sender detail.",
		}, "")
	}
	seed := &fakeCaller{answer: synthEduAnswer}
	seedCfg := privacyTestConfig(ModeShadow, seed, nil)
	if rep := runPrivacyTestRound(t, hs, kb, q, seedCfg); rep.DoneMarked != badUnits {
		t.Fatalf("seed done markers = %d, want %d; rep=%+v", rep.DoneMarked, badUnits, rep)
	}

	legal := QueueItem{
		Chat: "synth-chat-legal", Day: "2030-01-01", Fingerprint: "fp-legal",
		Era: EraHistory, Batch: "privacy-starvation-test",
	}
	kb.addDay(legal.Chat, legal.Day, []string{"09:00 Me: legal public progress line."}, "")
	if _, err := q.EnqueueIfNew(legal); err != nil {
		t.Fatal(err)
	}

	guard := privacyGuardID(nil, []string{"blocked-bot"})
	caller := &fakeCaller{answer: synthEduAnswer}
	sink := &memorySink{}
	cfg := privacyTestConfig(ModePilot, caller, sink)
	cfg.BlockSenders = []string{"blocked-bot"}
	cfg.MaxUnitsPerRun = 2
	rep := runPrivacyTestRound(t, hs, kb, q, cfg)
	if rep.SkippedUnsafeArchive != badUnits || rep.Planned != 1 {
		t.Fatalf("unsafe/planned = %d/%d, want %d/1; rep=%+v", rep.SkippedUnsafeArchive, rep.Planned, badUnits, rep)
	}
	if rep.ModelCalls != 1 || rep.Replayed != 0 || rep.Committed != 1 || rep.Acked != 1 {
		t.Fatalf("legal unit did not take the freed slot: %+v", rep)
	}
	for _, it := range badItems {
		requirePrivacySkipMarker(t, hs, it, guard, skipReasonUnsafeArchivedAnswer)
	}

	// The next round must remove all persisted skips before scanning: zero day
	// reads and zero model/archive work for the blocked backlog.
	beforeDayReads := kb.dayCallCount()
	quietCaller := &fakeCaller{failIfCalled: true}
	quietCfg := privacyTestConfig(ModePilot, quietCaller, &memorySink{})
	quietCfg.BlockSenders = []string{"blocked-bot"}
	quietCfg.MaxUnitsPerRun = 2
	third := runPrivacyTestRound(t, hs, kb, q, quietCfg)
	if third.Scanned != 0 || third.Planned != 0 || third.ModelCalls != 0 || third.Replayed != 0 {
		t.Fatalf("cached unsafe skips were not applied before scanning: %+v", third)
	}
	if third.SkippedUnsafeArchive != badUnits {
		t.Errorf("cached unsafe count = %d, want %d", third.SkippedUnsafeArchive, badUnits)
	}
	if got := kb.dayCallCount() - beforeDayReads; got != 0 {
		t.Fatalf("day reads for persisted skips = %d, want 0", got)
	}

	// A changed guard is a new policy identity, so the same pending units are
	// re-evaluated and their now-clean legacy archives can replay normally.
	replayCaller := &fakeCaller{failIfCalled: true}
	replaySink := &memorySink{}
	changedCfg := privacyTestConfig(ModePilot, replayCaller, replaySink)
	changedCfg.BlockSenders = []string{"other-bot"}
	changed := runPrivacyTestRound(t, hs, kb, q, changedCfg)
	if changed.Replayed != badUnits || changed.ModelCalls != 0 || changed.Committed != badUnits {
		t.Fatalf("guard change did not re-admit units: %+v", changed)
	}
}

func TestFullyFilteredUnitsDoNotConsumeRankScanLimitAcrossRounds(t *testing.T) {
	hs, kb, q, items := setupExecutorStore(t, 3)
	bad := items[:2] // exactly the configured scan window
	legal := items[2]
	for _, it := range bad {
		kb.addDay(it.Chat, it.Day, []string{"09:00 Me: only needle-private text."}, "")
	}
	kb.addDay(legal.Chat, legal.Day, []string{"09:00 Me: legal public progress line."}, "")

	guard := privacyGuardID([]string{"needle-private"}, nil)
	cfg := privacyTestConfig(ModePilot, &fakeCaller{answer: synthEduAnswer}, &memorySink{})
	cfg.PrivacyKeywords = []string{"needle-private"}
	cfg.RankScanLimit = len(bad)
	cfg.MaxUnitsPerRun = 1

	first := runPrivacyTestRound(t, hs, kb, q, cfg)
	if first.Scanned != len(bad) || first.SkippedByPrivacy != len(bad) || first.Planned != 0 {
		t.Fatalf("first round = %+v, want %d scanned/privacy-skipped and no planned units", first, len(bad))
	}
	if first.ModelCalls != 0 || first.Committed != 0 {
		t.Fatalf("hidden units touched model/commit: %+v", first)
	}
	for _, it := range bad {
		requirePrivacySkipMarker(t, hs, it, guard, skipReasonPrivacyNoVisibleLines)
	}
	before := kb.dayCallsSnapshot()

	second := runPrivacyTestRound(t, hs, kb, q, cfg)
	if second.Scanned != 1 || second.Planned != 1 || second.ModelCalls != 1 || second.Committed != 1 || second.Acked != 1 {
		t.Fatalf("legal unit did not advance after persisted skips: %+v", second)
	}
	if second.SkippedByPrivacy != len(bad) {
		t.Errorf("cached privacy skip count = %d, want %d", second.SkippedByPrivacy, len(bad))
	}
	after := kb.dayCallsSnapshot()
	for _, it := range bad {
		prefix := it.Chat + "/" + it.Day
		for _, call := range after[len(before):] {
			if call == prefix {
				t.Fatalf("persisted hidden unit was reread: %s", call)
			}
		}
	}
}

func TestBlockedChatMetadataErrorFailsClosed(t *testing.T) {
	hs, kb, q, items := setupExecutorStore(t, 1)
	it := items[0]
	kb.addDay(it.Chat, it.Day, []string{"09:00 Me: synthetic public line."}, "")
	kb.getErr[it.Chat] = errors.New("synthetic transient metadata failure")

	var logMu sync.Mutex
	var logs strings.Builder
	caller := &fakeCaller{failIfCalled: true}
	sink := &memorySink{}
	cfg := privacyTestConfig(ModePilot, caller, sink)
	cfg.BlockChats = []string{"Secret Synthesis Room"}
	cfg.Logf = func(format string, args ...any) {
		logMu.Lock()
		defer logMu.Unlock()
		fmt.Fprintf(&logs, format, args...)
	}
	beforeDayReads := kb.dayCallCount()
	rep := runPrivacyTestRound(t, hs, kb, q, cfg)

	if rep.ExcludedByChatMetaError != 1 || rep.ExcludedByBlockedChat != 0 {
		t.Errorf("meta-error/blocked counts = %d/%d, want 1/0; rep=%+v", rep.ExcludedByChatMetaError, rep.ExcludedByBlockedChat, rep)
	}
	if rep.ModelCalls != 0 || rep.Replayed != 0 || rep.Committed != 0 || rep.Acked != 0 {
		t.Errorf("metadata-fail-closed unit touched model/replay/commit/ack: %+v", rep)
	}
	if caller.calls.Load() != 0 || len(sink.snapshot()) != 0 {
		t.Errorf("caller/sink touched: calls=%d commits=%d", caller.calls.Load(), len(sink.snapshot()))
	}
	if kb.dayCallCount() != beforeDayReads {
		t.Error("metadata-fail-closed unit was read for its day")
	}
	if n, err := hs.ExtractDone().Count(); err != nil || n != 0 {
		t.Errorf("done markers = %d, err=%v; want 0", n, err)
	}
	pending, err := q.PendingCount()
	if err != nil || pending != 1 {
		t.Errorf("pending = %d, err=%v; want item retained", pending, err)
	}
	logMu.Lock()
	logText := logs.String()
	logMu.Unlock()
	if !strings.Contains(logText, "metadata was unavailable") {
		t.Errorf("missing nonfatal metadata diagnostic: %q", logText)
	}
}

func TestUnmatchedActiveFiltersAllowLegacyArchiveReplay(t *testing.T) {
	cases := []struct {
		name      string
		secret    string
		configure func(*ExecConfig)
		guard     func() string
	}{
		{
			name:   "privacy-keyword",
			secret: "needle-unmatched",
			configure: func(cfg *ExecConfig) {
				cfg.PrivacyKeywords = []string{"needle-unmatched"}
			},
			guard: func() string { return privacyGuardID([]string{"needle-unmatched"}, nil) },
		},
		{
			name:   "blocked-sender",
			secret: "other-bot",
			configure: func(cfg *ExecConfig) {
				cfg.BlockSenders = []string{"other-bot"}
			},
			guard: func() string { return privacyGuardID(nil, []string{"other-bot"}) },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hs, kb, q, items := setupExecutorStore(t, 1)
			it := items[0]
			kb.addDay(it.Chat, it.Day, []string{"09:00 Me: clean public line."}, "")
			seed := &fakeCaller{answer: synthEduAnswer}
			if rep := runPrivacyTestRound(t, hs, kb, q, privacyTestConfig(ModeShadow, seed, nil)); rep.DoneMarked != 1 {
				t.Fatalf("seed report = %+v", rep)
			}
			caller := &fakeCaller{failIfCalled: true}
			sink := &memorySink{}
			cfg := privacyTestConfig(ModePilot, caller, sink)
			tc.configure(&cfg)
			rep := runPrivacyTestRound(t, hs, kb, q, cfg)
			if rep.Replayed != 1 || rep.ModelCalls != 0 || rep.Committed != 1 {
				t.Fatalf("clean legacy archive was not replayed: %+v", rep)
			}
			if gid := tc.guard(); gid == "" || strings.Contains(gid, tc.secret) {
				t.Fatalf("guard id must be non-empty and hash-only, got %q", gid)
			}
		})
	}
}

func TestPrivateDisplayNameDoesNotInvalidateLegacyArchive(t *testing.T) {
	hs, kb, q, items := setupExecutorStore(t, 1)
	it := items[0]
	kb.addDay(it.Chat, it.Day, []string{"09:00 Me: clean public line."}, "")
	kb.metas[it.Chat] = KBMeta{ID: it.Chat, Name: "Secret Synthesis Room"}
	seed := &fakeCaller{answer: synthEduAnswer}
	if rep := runPrivacyTestRound(t, hs, kb, q, privacyTestConfig(ModeShadow, seed, nil)); rep.DoneMarked != 1 {
		t.Fatalf("seed report = %+v", rep)
	}

	caller := &fakeCaller{failIfCalled: true}
	cfg := privacyTestConfig(ModePilot, caller, &memorySink{})
	cfg.PrivacyKeywords = []string{"Secret Synthesis"}
	rep := runPrivacyTestRound(t, hs, kb, q, cfg)
	if rep.Replayed != 1 || rep.ModelCalls != 0 || rep.Committed != 1 || rep.SkippedUnsafeArchive != 0 {
		t.Fatalf("display name wrongly invalidated legacy archive: %+v", rep)
	}
}

func TestPrivacyOnlyNameLookupIsLazyAndBoundedToExecutionBatch(t *testing.T) {
	hs, kb, q, _ := setupExecutorStore(t, 2)
	caller := &fakeCaller{answer: synthEduAnswer}
	cfg := privacyTestConfig(ModePilot, caller, &memorySink{})
	cfg.PrivacyKeywords = []string{"needle-unmatched"}
	cfg.MaxUnitsPerRun = 1
	rep := runPrivacyTestRound(t, hs, kb, q, cfg)
	if rep.ModelCalls != 1 {
		t.Fatalf("model calls = %d, want 1", rep.ModelCalls)
	}
	if gets := kb.getCallsSnapshot(); len(gets) != 1 {
		t.Fatalf("metadata lookups = %v, want exactly one for the executed unit", gets)
	}
}

func onlyRequest(t *testing.T, caller *fakeCaller) ContractRequest {
	t.Helper()
	caller.mu.Lock()
	defer caller.mu.Unlock()
	if len(caller.reqs) != 1 {
		t.Fatalf("model requests = %d, want 1", len(caller.reqs))
	}
	return caller.reqs[0]
}
