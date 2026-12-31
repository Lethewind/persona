package curate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/convsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/relay"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	srcs "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestRunDailyRefusalRetryBackoffPrivacyBlockFiltersUnitsRefusedAndRelays covers R2-P1-01:
// modifying BlockChats / BlockSenders / PrivateKeywords during retry backoff filters preserved
// units and refused entries BEFORE retry, snapshot re-save, and verifyRelays so newly blocked
// chats are never re-read, never re-saved, and cannot corroborate relay candidates.
func TestRunDailyRefusalRetryBackoffPrivacyBlockFiltersUnitsRefusedAndRelays(t *testing.T) {
	day := "2026-12-06"
	updated := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)
	const sharedQuote = "以后每次发布前必须双人复核隐私清单"

	for _, mode := range []string{"block_chat", "private_keyword"} {
		t.Run(mode, func(t *testing.T) {
			eAgent := wire.KBEntry{Kind: "agents", ID: "mac/sess-priv-relay", Name: "Agent Session", Updated: updated, Source: "agents"}
			dAgent := wire.KBDetail{
				Kind: "agents",
				ID:   "mac/sess-priv-relay",
				Meta: json.RawMessage(`{"id":"mac/sess-priv-relay","name":"Agent Session","kind":"agents","source":"agents","mine":true}`),
			}
			eCorrob, dCorrob := makeSynthAssistantEntry("persona-priv-corrob", "Persona 对话 · 佐证对话", updated)
			eRefBlocked, dRefBlocked := makeSynthAssistantEntry("persona-priv-ref-blocked", "Persona 对话 · 退避期屏蔽拒读", updated)
			eRefKeep, dRefKeep := makeSynthAssistantEntry("persona-priv-ref-keep", "Persona 对话 · 仍拒读", updated)

			c, src, _, stateDir, _ := newRefusalRetryFixture(
				t, day, updated,
				[]wire.KBEntry{eAgent, eCorrob, eRefBlocked, eRefKeep},
				map[string]wire.KBDetail{
					"agents/mac/sess-priv-relay":     dAgent,
					"chats/persona-priv-corrob":      dCorrob,
					"chats/persona-priv-ref-blocked": dRefBlocked,
					"chats/persona-priv-ref-keep":    dRefKeep,
				},
				map[string]wire.KBDayResult{
					"agents/mac/sess-priv-relay@" + day: {
						Day: day,
						Messages: []wire.KBDayMessage{
							{N: 1, Text: "18:00 " + srcs.SpeakerRelayCand + ": " + sharedQuote},
							{N: 2, Text: "18:01 Agent: 收到，继续处理。"},
						},
					},
					"persona-priv-corrob@" + day: {
						Day: day,
						Messages: []wire.KBDayMessage{
							{N: 1, Text: "17:50 我: " + sharedQuote},
							{N: 2, Text: "17:51 助手: 好的。"},
						},
					},
				},
				map[string]error{
					"persona-priv-ref-blocked": synthRefusedErr("bad_request", "Refused."),
					"persona-priv-ref-keep":    synthRefusedErr("bad_request", "Refused."),
				},
			)

			// Attempt 1 persists stage1-refusal-retry.json.gz with corrob + both refused entries.
			if _, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, 0); !errors.Is(err, ErrDailyReadRefusedRetry) {
				t.Fatalf("attempt 1 err=%v, want ErrDailyReadRefusedRetry", err)
			}

			// Mutate privacy config during backoff.
			if mode == "block_chat" {
				c.Cfg.BlockChats = append(c.Cfg.BlockChats, "persona-priv-corrob", "persona-priv-ref-blocked")
			} else {
				c.Cfg.BlockChats = append(c.Cfg.BlockChats, "persona-priv-ref-blocked")
				c.Cfg.PrivateKeywords = append(c.Cfg.PrivateKeywords, "双人复核隐私清单")
			}

			// Attempt 2: persona-priv-ref-blocked must NOT be re-read; re-saved snapshot must NOT hold blocked unit/refused entry.
			if _, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, 1); !errors.Is(err, ErrDailyReadRefusedRetry) {
				t.Fatalf("attempt 2 err=%v, want ErrDailyReadRefusedRetry", err)
			}
			if got := src.dayCallCount("persona-priv-ref-blocked"); got != 1 {
				t.Fatalf("blocked refused chat was re-read on attempt 2: calls=%d, want 1", got)
			}
			payload, err := readStage1EnvelopeFile(DailyCheckpointDir(stateDir, day), refusalRetrySnapshotPath(DailyCheckpointDir(stateDir, day)), dailyStage1RefusalRetryVersion)
			if err != nil {
				t.Fatalf("read re-saved refusal-retry snapshot failed: %v", err)
			}
			var reSnap dailyStage1RefusalRetrySnapshot
			if err := json.Unmarshal(payload, &reSnap); err != nil {
				t.Fatal(err)
			}
			for _, u := range reSnap.Units {
				if mode == "block_chat" && u.Ref == "chats/persona-priv-corrob" {
					t.Fatalf("blocked chat survived re-saved refusal-retry snapshot: %+v", u.Ref)
				}
				if mode == "private_keyword" && u.Ref == "chats/persona-priv-corrob" {
					for _, l := range u.Lines {
						if strings.Contains(l.Body, "双人复核隐私清单") {
							t.Fatalf("private keyword line survived re-saved refusal-retry snapshot: %+v", l)
						}
					}
				}
			}
			for _, r := range reSnap.RefusedEntries {
				if r.Entry.ID == "persona-priv-ref-blocked" {
					t.Fatalf("blocked refused entry survived re-saved refusal-retry snapshot")
				}
			}

			// Attempt 3: stop after S1 and verify the blocked/private quote did NOT corroborate the agent relay candidate.
			runCtx, cancel := context.WithCancel(context.Background())
			c.DailyStageHook = func(stage string) {
				if stage == DailyStageS1 {
					cancel()
				}
			}
			if _, err := c.RunDailyWithPriorRefusals(runCtx, day, false, DailyReadRefusalRetries); !errors.Is(err, context.Canceled) {
				t.Fatalf("attempt 3 S1-cancel err=%v, want context.Canceled", err)
			}
			cp := &dailyCheckpoint{dir: DailyCheckpointDir(stateDir, day), day: day, now: time.Now, logf: func(string, ...any) {}}
			s1Snap, err := cp.readStage1Snapshot(schema.DailyPrompt, schema.Ruleset)
			if err != nil {
				t.Fatalf("readStage1Snapshot failed: %v", err)
			}
			for _, fu := range s1Snap.Units {
				if fu.Ref == "agents/mac/sess-priv-relay" {
					for _, l := range fu.Lines {
						if strings.HasPrefix(l.Body, relay.RelayedMark) {
							t.Fatalf("blocked/private chat quote wrongfully corroborated relay line: %+v", l)
						}
					}
				}
			}
		})
	}
}

// TestRunDailyFormalS1SnapshotDirtyBaselinePreservesNewMarkOnS2Resume covers R2-P1-02:
// formal stage1-snapshot.json.gz carries DirtyBaseline; if a recording receives a new
// dirty mark while paused after S1 (or Store reopens while dirty), S2 resume must NOT
// clear the dirty mark or overwrite its cursor from the stale S1 snapshot.
func TestRunDailyFormalS1SnapshotDirtyBaselinePreservesNewMarkOnS2Resume(t *testing.T) {
	day := "2026-12-06"
	updated := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)

	eOK, dOK := makeSynthAssistantEntry("persona-s2b-ok", "Persona 对话 · 正常", updated)
	recTermEntry := wire.KBEntry{Kind: "recordings", ID: "rec-s2b-term", Name: "Terminal Rec", Updated: updated, BodyState: "restricted_l4"}
	recTermDetail := wire.KBDetail{
		Kind: "recordings",
		ID:   "rec-s2b-term",
		Meta: json.RawMessage(`{"id":"rec-s2b-term","name":"Terminal Rec","kind":"meeting","started_at":"2026-12-06T09:00:00Z","body_state":"restricted_l4","body_bytes":0}`),
	}
	recAdmitEntry := wire.KBEntry{Kind: "recordings", ID: "rec-s2b-admit", Name: "Admitted Rec", Updated: updated}
	recAdmitDetail := wire.KBDetail{
		Kind:    "recordings",
		ID:      "rec-s2b-admit",
		Meta:    json.RawMessage(`{"id":"rec-s2b-admit","name":"Admitted Rec","kind":"meeting","started_at":"2026-12-06T10:00:00Z"}`),
		Summary: "10:00 我: 讨论新版架构方案与灰度发布窗口。",
	}

	for _, reopen := range []bool{false, true} {
		name := "same_process_redirty_during_s1_pause"
		if reopen {
			name = "reopened_store_unverifiable_dirty_on_s2_resume"
		}
		t.Run(name, func(t *testing.T) {
			c, src, st, stateDir, _ := newRefusalRetryFixture(
				t, day, updated,
				[]wire.KBEntry{eOK, recTermEntry, recAdmitEntry},
				map[string]wire.KBDetail{
					"chats/persona-s2b-ok":     dOK,
					"recordings/rec-s2b-term":  recTermDetail,
					"recordings/rec-s2b-admit": recAdmitDetail,
				},
				map[string]wire.KBDayResult{
					"persona-s2b-ok@" + day: {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "18:00 我: 正常内容。"}}},
				},
				nil,
			)
			st.Lock()
			MarkRecordingDirty(st.S, "rec-s2b-term", "kb.changed")
			MarkRecordingDirty(st.S, "rec-s2b-admit", "kb.changed")
			_ = st.Save()
			st.Unlock()

			// Run S1 to completion, then cancel right before S2 so stage1-snapshot.json.gz is persisted.
			ctx1, cancel1 := context.WithCancel(context.Background())
			c.DailyStageHook = func(stage string) {
				if stage == DailyStageS1 {
					cancel1()
				}
			}
			if _, err := c.RunDaily(ctx1, day, false); !errors.Is(err, context.Canceled) {
				t.Fatalf("S1-cancel err=%v, want context.Canceled", err)
			}

			// Verify formal S1 snapshot carries DirtyBaseline and terminal RecordingRes.
			cp := &dailyCheckpoint{dir: DailyCheckpointDir(stateDir, day), day: day, now: time.Now, logf: func(string, ...any) {}}
			s1Snap, err := cp.readStage1Snapshot(schema.DailyPrompt, schema.Ruleset)
			if err != nil {
				t.Fatalf("readStage1Snapshot failed: %v", err)
			}
			if s1Snap.DirtyBaseline.StoreInstance == "" {
				t.Fatalf("formal S1 snapshot missing DirtyBaseline.StoreInstance")
			}
			foundTerm := false
			for _, r := range s1Snap.RecordingRes {
				if r.ID == "rec-s2b-term" && r.ClearDirty && strings.HasPrefix(r.Cursor, "bodystate:restricted_l4:") {
					foundTerm = true
				}
			}
			if !foundTerm {
				t.Fatalf("formal S1 snapshot missing terminal rec-s2b-term resolution: %+v", s1Snap.RecordingRes)
			}

			var resumeCur *Curator
			var resumeSt *store.Store
			if reopen {
				st2, oerr := store.Open(stateDir)
				if oerr != nil {
					t.Fatal(oerr)
				}
				cfg := Defaults()
				cfg.Mode = "shadow"
				resumeSt = st2
				resumeCur = &Curator{
					Src:   src,
					Model: &stub.Model{},
					St:    st2,
					Cfg:   cfg,
					Loc:   time.UTC,
					Now:   c.Now,
					Live:  &Live{},
				}
			} else {
				// Mark both recordings dirty again while paused between S1 and S2.
				if err := st.MarkRecordingsDirtyDurable(map[string]string{
					"rec-s2b-term":  "kb.changed",
					"rec-s2b-admit": "kb.changed",
				}); err != nil {
					t.Fatalf("MarkRecordingsDirtyDurable failed: %v", err)
				}
				c.DailyStageHook = nil
				resumeCur = c
				resumeSt = st
			}

			run, err := resumeCur.RunDaily(context.Background(), day, false)
			if err != nil {
				t.Fatalf("S2 resume failed: %v", err)
			}
			if run == nil || run.Finished == "" {
				t.Fatalf("expected completed run after S2 resume, got %+v", run)
			}
			resumeSt.Lock()
			termDirty := resumeSt.S.DirtyRecordings["rec-s2b-term"]
			termCur := resumeSt.S.Cursors[RecordingCursorKey("rec-s2b-term")]
			admitDirty := resumeSt.S.DirtyRecordings["rec-s2b-admit"]
			admitCur := resumeSt.S.Cursors[RecordingCursorKey("rec-s2b-admit")]
			resumeSt.Unlock()

			if termDirty == "" {
				t.Errorf("rec-s2b-term dirty mark was wrongfully cleared by stale S1 snapshot resolution")
			}
			if termCur != "" {
				t.Errorf("rec-s2b-term stale cursor %q was wrongfully written on S2 resume", termCur)
			}
			if admitDirty == "" {
				t.Errorf("rec-s2b-admit dirty mark was wrongfully cleared by stale S1 snapshot unit")
			}
			if admitCur != "" {
				t.Errorf("rec-s2b-admit stale cursor %q was wrongfully written on S2 resume", admitCur)
			}
		})
	}
}

// TestRunDailySymlinkCheckpointDirFullLifecycleUntouched covers R2-P1-03:
// when the checkpoint root or day directory is a symlink, openDailyCheckpoint,
// removeStage1RefusalRetrySnapshot, removeStage1Snapshot, and cp.finish() must never
// chmod, remove, or modify anything in the symlink target directory.
func TestRunDailySymlinkCheckpointDirFullLifecycleUntouched(t *testing.T) {
	day := "2026-12-06"
	updated := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)

	for _, symRoot := range []bool{false, true} {
		name := "symlink_day_dir"
		if symRoot {
			name = "symlink_checkpoints_root"
		}
		t.Run(name, func(t *testing.T) {
			targetDir := filepath.Join(t.TempDir(), "external-target")
			if err := os.MkdirAll(targetDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(targetDir, 0o755); err != nil {
				t.Fatal(err)
			}
			sentinel := filepath.Join(targetDir, "sentinel.txt")
			if err := os.WriteFile(sentinel, []byte("keep-me"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(sentinel, 0o644); err != nil {
				t.Fatal(err)
			}
			fakeRetry := filepath.Join(targetDir, dailyStage1RefusalRetryFile)
			if err := os.WriteFile(fakeRetry, []byte("target-file"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(fakeRetry, 0o644); err != nil {
				t.Fatal(err)
			}

			eOK, dOK := makeSynthAssistantEntry("persona-sym-ok", "Persona 对话 · 正常", updated)
			c, _, _, stateDir, _ := newRefusalRetryFixture(
				t, day, updated,
				[]wire.KBEntry{eOK},
				map[string]wire.KBDetail{"chats/persona-sym-ok": dOK},
				map[string]wire.KBDayResult{
					"persona-sym-ok@" + day: {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "18:00 我: 正常内容。"}}},
				},
				nil,
			)

			ckptRoot := filepath.Join(stateDir, DailyCheckpointRoot)
			ckptDay := DailyCheckpointDir(stateDir, day)
			if symRoot {
				if err := os.Symlink(targetDir, ckptRoot); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			} else {
				if err := os.MkdirAll(ckptRoot, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(targetDir, ckptDay); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			}

			// 1. openDailyCheckpoint must refuse the symlinked directory.
			if cp, err := openDailyCheckpoint(stateDir, day, false, time.Now, func(string, ...any) {}); err == nil || cp != nil {
				t.Fatalf("openDailyCheckpoint must fail on symlinked dir, got cp=%v err=%v", cp, err)
			}

			// 2. Direct cleanup helpers on a handle pointing to the symlinked dir must NOT touch target files.
			unsafeCP := &dailyCheckpoint{dir: ckptDay, day: day, now: time.Now, logf: func(string, ...any) {}}
			unsafeCP.removeStage1RefusalRetrySnapshot()
			unsafeCP.removeStage1Snapshot()
			unsafeCP.removeStage1Sources()
			unsafeCP.finish()

			// 3. Full RunDailyWithPriorRefusals falls back to running without checkpoint and leaves target untouched.
			if _, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, 0); err != nil {
				t.Fatalf("RunDaily fallback without checkpoint failed: %v", err)
			}

			// Verify target directory permissions, sentinel file, and fakeRetry inside targetDir are untouched.
			if di, err := os.Lstat(targetDir); err != nil {
				t.Fatalf("targetDir missing: %v", err)
			} else if di.Mode().Perm() != 0o755 {
				t.Fatalf("targetDir perm mutated = %o, want 0755", di.Mode().Perm())
			}
			if b, err := os.ReadFile(sentinel); err != nil || string(b) != "keep-me" {
				t.Fatalf("sentinel file modified or removed: content=%q err=%v", string(b), err)
			}
			if fi, err := os.Lstat(fakeRetry); err != nil || fi.Mode().Perm() != 0o644 {
				t.Fatalf("target file inside symlink target was removed or chmodded: fi=%v err=%v", fi, err)
			}
		})
	}
}

// TestRunDailyStage1ErrorSanitizationScrubsLogsAndMetaLastError covers R2-P1-04:
// platform error prose/titles/paths injected into RPC errors during Stage-1 retry or
// extra-recording scan must NEVER leak into returned errors, logs, or meta.LastError,
// while sentinel classifications (convsrc.ErrAway, context.Canceled, ErrDailyStage1ReadTimeout)
// remain preserved via errors.Is.
func TestRunDailyStage1ErrorSanitizationScrubsLogsAndMetaLastError(t *testing.T) {
	const sentinel = "SECRET_SENTINEL_TITLE_AND_PATH_8842"
	day := "2026-12-06"
	updated := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)

	t.Run("retry_rpc_error_scrubbed_in_err_logs_and_meta_last_error", func(t *testing.T) {
		eRef, dRef := makeSynthAssistantEntry("persona-san-ref", "Persona 对话 · 拒读", updated)
		eOK, dOK := makeSynthAssistantEntry("persona-san-ok", "Persona 对话 · 正常", updated)
		c, src, _, stateDir, _ := newRefusalRetryFixture(
			t, day, updated,
			[]wire.KBEntry{eRef, eOK},
			map[string]wire.KBDetail{"chats/persona-san-ref": dRef, "chats/persona-san-ok": dOK},
			map[string]wire.KBDayResult{
				"persona-san-ok@" + day: {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "18:00 我: 正常内容。"}}},
			},
			map[string]error{"persona-san-ref": synthRefusedErr("bad_request", sentinel)},
		)
		var logMu sync.Mutex
		var logs []string
		c.Logf = func(format string, args ...any) {
			logMu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			logMu.Unlock()
		}

		if _, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, 0); !errors.Is(err, ErrDailyReadRefusedRetry) {
			t.Fatalf("attempt 1 err=%v, want ErrDailyReadRefusedRetry", err)
		}

		// Inject a non-refusal RPC error carrying the sensitive sentinel on attempt 2.
		src.synthRefusalSource.mu.Lock()
		src.synthRefusalSource.dayErrs["persona-san-ref"] = &ext.Error{Code: "internal", Message: "failed reading " + sentinel}
		src.synthRefusalSource.mu.Unlock()

		_, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, 1)
		if err == nil {
			t.Fatal("expected error on attempt 2, got nil")
		}
		if strings.Contains(err.Error(), sentinel) {
			t.Fatalf("returned error leaked sentinel: %q", err.Error())
		}
		if !strings.Contains(err.Error(), "code=internal") {
			t.Fatalf("returned error missing sanitized code=internal: %q", err.Error())
		}
		meta, merr := readDailyMeta(DailyCheckpointDir(stateDir, day))
		if merr != nil {
			t.Fatalf("readDailyMeta failed: %v", merr)
		}
		if strings.Contains(meta.LastError, sentinel) {
			t.Fatalf("meta.LastError leaked sentinel: %q", meta.LastError)
		}
		logMu.Lock()
		joined := strings.Join(logs, "\n")
		logMu.Unlock()
		if strings.Contains(joined, sentinel) {
			t.Fatalf("logs leaked sentinel:\n%s", joined)
		}
	})

	t.Run("extra_recording_scan_error_scrubbed_and_sentinels_preserved", func(t *testing.T) {
		for _, want := range []error{convsrc.ErrAway, context.Canceled, context.DeadlineExceeded, ErrDailyStage1ReadTimeout} {
			wrapped := fmt.Errorf("%w: %s", want, sentinel)
			got := sanitizeStage1ReadError(day, wrapped)
			if !errors.Is(got, want) {
				t.Errorf("sanitizeStage1ReadError lost errors.Is for %v: got %v", want, got)
			}
			if strings.Contains(got.Error(), sentinel) {
				t.Errorf("sanitizeStage1ReadError leaked sentinel for %v: %q", want, got.Error())
			}
		}

		eOK, dOK := makeSynthAssistantEntry("persona-recscan-ok", "Persona 对话 · 正常", updated)
		c, baseSrc, _, _, _ := newRefusalRetryFixture(
			t, day, updated,
			[]wire.KBEntry{eOK},
			map[string]wire.KBDetail{"chats/persona-recscan-ok": dOK},
			map[string]wire.KBDayResult{
				"persona-recscan-ok@" + day: {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "18:00 我: 正常内容。"}}},
			},
			nil,
		)
		c.Src = &extraRecListSource{
			Source: baseSrc,
			listRecs: []wire.KBEntry{
				{Kind: "recordings", ID: "rec-extra-err", Name: "Extra Rec", Updated: updated},
			},
			getErrs: map[string]error{
				"rec-extra-err": &ext.Error{Code: "unavailable", Message: "secret path " + sentinel},
			},
		}
		var logMu sync.Mutex
		var logs []string
		c.Logf = func(format string, args ...any) {
			logMu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			logMu.Unlock()
		}
		if _, err := c.RunDaily(context.Background(), day, false); err != nil {
			t.Fatalf("RunDaily failed: %v", err)
		}
		logMu.Lock()
		joined := strings.Join(logs, "\n")
		logMu.Unlock()
		if strings.Contains(joined, sentinel) {
			t.Fatalf("extra recording scan logs leaked sentinel:\n%s", joined)
		}
		if !strings.Contains(joined, "(code=unavailable)") {
			t.Fatalf("extra recording scan logs missing sanitized code=unavailable:\n%s", joined)
		}
	})
}

type extraRecListSource struct {
	kbsrc.Source
	mu       sync.Mutex
	listRecs []wire.KBEntry
	getErrs  map[string]error
	details  map[string]wire.KBDetail
}

func (s *extraRecListSource) List(ctx context.Context, kind string) ([]wire.KBEntry, error) {
	if kind == "recordings" {
		s.mu.Lock()
		out := slices.Clone(s.listRecs)
		s.mu.Unlock()
		return out, nil
	}
	return s.Source.List(ctx, kind)
}

func (s *extraRecListSource) Get(ctx context.Context, kind, id string) (wire.KBDetail, error) {
	if kind == "recordings" {
		s.mu.Lock()
		err, hasErr := s.getErrs[id]
		det, hasDet := s.details[id]
		s.mu.Unlock()
		if hasErr {
			return wire.KBDetail{}, err
		}
		if hasDet {
			return det, nil
		}
	}
	return s.Source.Get(ctx, kind, id)
}

// TestConvsrcSeedPreservesRawIDWithPersonaPrefix covers R2-P2-01:
// a raw conversation ID that itself starts with "persona-" (mapping to chat ID
// "persona-persona-nested") keeps its exact raw ID across Export/Seed and remains
// gated by Unverified=true after restart; mismatched ConvMeta.ID is rejected on load.
func TestConvsrcSeedPreservesRawIDWithPersonaPrefix(t *testing.T) {
	day := "2026-12-06"
	dayStart := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)

	reader := &restartConvReader{
		convsFn: func(ctx context.Context, since, until time.Time) ([]convsrc.Conversation, error) {
			return nil, nil
		},
		msgsFn: func(ctx context.Context, id string, since, until time.Time) ([]convsrc.Turn, error) {
			if id != "persona-nested" {
				t.Errorf("Messages received wrong raw id %q, want %q", id, "persona-nested")
			}
			return []convsrc.Turn{
				{At: dayStart.Add(time.Hour), User: true, Text: "[cron] scheduled check automated heartbeat"},
				{At: dayStart.Add(time.Hour + time.Minute), User: false, Text: "OK"},
			}, nil
		},
	}

	cs := convsrc.With(nil, reader, time.UTC)
	cs.SeedConversationMeta([]convsrc.ConversationSnapshot{
		{
			ID:         "persona-nested",
			Title:      "Nested Prefix Conv",
			Updated:    dayStart.Add(time.Hour),
			Origin:     "spawned",
			Space:      "ops",
			Unverified: true,
		},
	})
	exported, ok := cs.ExportConversationMeta(convsrc.Prefix + "persona-nested")
	if !ok || exported.ID != "persona-nested" || !exported.Unverified {
		t.Fatalf("ExportConversationMeta = (%+v, %v), want raw ID=persona-nested Unverified=true", exported, ok)
	}
	// Day() must enforce Unverified -> reject automated-only turns with ErrNotFound!
	if _, err := cs.Day(context.Background(), convsrc.Prefix+"persona-nested", day); !errors.Is(err, kbsrc.ErrNotFound) {
		t.Fatalf("Day(persona-persona-nested) err=%v, want kbsrc.ErrNotFound (unverified automated turns)", err)
	}

	// Snapshot reader must reject ConvMeta whose ID does not match Entry.ID.
	dir := t.TempDir()
	cp := &dailyCheckpoint{dir: dir, day: day, now: time.Now, logf: func(string, ...any) {}}
	exp := stage1RefusalRetryExpectation{
		PromptVersion: schema.DailyPrompt, Ruleset: schema.Ruleset,
		Since: "2026-12-06T00:00:00Z", Until: "2026-12-07T00:00:00Z", SourceConfigHash: "h1",
	}
	badSnap := dailyStage1RefusalRetrySnapshot{
		PromptVersion: exp.PromptVersion, Ruleset: exp.Ruleset,
		Since: exp.Since, Until: exp.Until, SourceConfigHash: exp.SourceConfigHash,
		Owner: []string{},
		RefusedEntries: []dailyRefusedEntry{{
			Entry:    wire.KBEntry{Kind: "chats", ID: "persona-persona-nested"},
			ConvMeta: &convsrc.ConversationSnapshot{ID: "nested", Unverified: true},
		}},
	}
	if err := cp.writeStage1RefusalRetrySnapshot(badSnap); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.readStage1RefusalRetrySnapshot(exp); err == nil {
		t.Fatalf("expected mismatched ConvMeta.ID to be rejected by readStage1RefusalRetrySnapshot")
	}
}

// TestRunDailyFreshCheckpointIgnoresAndCleansOrphanRefusalRetrySnapshot covers R2-P2-02:
// when a checkpoint is opened fresh (!cp.resumed), any orphan stage1-refusal-retry.json.gz
// is removed and NOT loaded.
func TestRunDailyFreshCheckpointIgnoresAndCleansOrphanRefusalRetrySnapshot(t *testing.T) {
	day := "2026-12-06"
	updated := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)

	eOK, dOK := makeSynthAssistantEntry("persona-orphan-ok", "Persona 对话 · 正常", updated)
	c, src, st, stateDir, _ := newRefusalRetryFixture(
		t, day, updated,
		[]wire.KBEntry{eOK},
		map[string]wire.KBDetail{"chats/persona-orphan-ok": dOK},
		map[string]wire.KBDayResult{
			"persona-orphan-ok@" + day: {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "18:00 我: 真实数据。"}}},
		},
		nil,
	)

	// Plant a valid-looking orphan stage1-refusal-retry.json.gz with NO meta.json.
	ckptDir := DailyCheckpointDir(stateDir, day)
	fakeCP := &dailyCheckpoint{dir: ckptDir, day: day, now: time.Now, logf: func(string, ...any) {}}
	st.Lock()
	cfgHash := stage1SourceConfigHash(st.S, c.Config(), c.recordingsEnabled())
	st.Unlock()
	if err := fakeCP.writeStage1RefusalRetrySnapshot(dailyStage1RefusalRetrySnapshot{
		PromptVersion:    schema.DailyPrompt,
		Ruleset:          schema.Ruleset,
		Since:            "2026-12-06T00:00:00Z",
		Until:            "2026-12-07T00:00:00Z",
		SourceConfigHash: cfgHash,
		Owner:            []string{},
		RefusedEntries:   []dailyRefusedEntry{{Entry: wire.KBEntry{Kind: "chats", ID: "persona-ghost"}}},
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, 0); err != nil {
		t.Fatalf("fresh RunDaily with orphan refusal snapshot failed: %v", err)
	}
	if got := src.dayCallCount("persona-orphan-ok"); got != 1 {
		t.Fatalf("fresh checkpoint must perform full Stage-1 read (persona-orphan-ok calls=%d, want 1)", got)
	}
	if got := src.dayCallCount("persona-ghost"); got != 0 {
		t.Fatalf("orphan refusal snapshot ghost entry must never be retried, got %d calls", got)
	}
}

// TestRunDailyExtraRecordingDirectRefusalCollectedLikeTimeoutRefusal covers R2-P2-03:
// an extra recording listed via kb.list("recordings") that returns ErrReadRefused on its
// first read is collected into refusedEntries, triggers ErrDailyReadRefusedRetry, and
// recovers on attempt 2 without re-reading the rest of the day.
func TestRunDailyExtraRecordingDirectRefusalCollectedLikeTimeoutRefusal(t *testing.T) {
	day := "2026-12-06"
	updated := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)

	eOK, dOK := makeSynthAssistantEntry("persona-xrec-ok", "Persona 对话 · 正常", updated)
	c, baseSrc, st, _, _ := newRefusalRetryFixture(
		t, day, updated,
		[]wire.KBEntry{eOK},
		map[string]wire.KBDetail{"chats/persona-xrec-ok": dOK},
		map[string]wire.KBDayResult{
			"persona-xrec-ok@" + day: {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "18:00 我: 正常内容。"}}},
		},
		nil,
	)
	xSrc := &extraRecListSource{
		Source: baseSrc,
		listRecs: []wire.KBEntry{
			{Kind: "recordings", ID: "rec-direct-ref", Name: "Direct Refused Rec", Updated: updated},
		},
		getErrs: map[string]error{
			"rec-direct-ref": synthRefusedErr("bad_request", "Temporarily refused."),
		},
		details: map[string]wire.KBDetail{
			"rec-direct-ref": {
				Kind:    "recordings",
				ID:      "rec-direct-ref",
				Meta:    json.RawMessage(`{"id":"rec-direct-ref","name":"Direct Refused Rec","kind":"meeting","started_at":"2026-12-06T11:00:00Z"}`),
				Summary: "11:00 我: 恢复后的额外录音纪要。",
			},
		},
	}
	c.Src = xSrc

	if _, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, 0); !errors.Is(err, ErrDailyReadRefusedRetry) {
		t.Fatalf("attempt 1 with directly refused extra recording err=%v, want ErrDailyReadRefusedRetry", err)
	}

	// Clear refusal for attempt 2.
	xSrc.mu.Lock()
	delete(xSrc.getErrs, "rec-direct-ref")
	xSrc.mu.Unlock()

	run, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, 1)
	if err != nil {
		t.Fatalf("attempt 2 recovery of extra recording failed: %v", err)
	}
	if run.Counts["read_refused_skipped"] != 0 {
		t.Fatalf("attempt 2 read_refused_skipped = %d, want 0", run.Counts["read_refused_skipped"])
	}
	if got := baseSrc.dayCallCount("persona-xrec-ok"); got != 1 {
		t.Fatalf("persona-xrec-ok re-read on extra-recording retry: calls=%d, want 1", got)
	}
	st.Lock()
	admitted := slices.Clone(st.S.Admitted[day])
	st.Unlock()
	if !slices.Contains(admitted, "recordings/rec-direct-ref") {
		t.Fatalf("recovered extra recording missing from Admitted: %v", admitted)
	}
}

// TestStage1SourceConfigHashNoDelimiterCollision covers R2-P2-04.
func TestStage1SourceConfigHashNoDelimiterCollision(t *testing.T) {
	st1 := &store.State{Switches: map[string]entry.SwitchSetting{
		"a": {Value: "b|sw:c=d"},
	}}
	st2 := &store.State{Switches: map[string]entry.SwitchSetting{
		"a": {Value: "b"},
		"c": {Value: "d"},
	}}
	cfg1 := Defaults()
	cfg1.IncludeMachines = []string{"m1,m2"}
	cfg2 := Defaults()
	cfg2.IncludeMachines = []string{"m1", "m2"}

	if stage1SourceConfigHash(st1, Defaults(), true) == stage1SourceConfigHash(st2, Defaults(), true) {
		t.Fatalf("switch delimiter collision detected in stage1SourceConfigHash")
	}
	if stage1SourceConfigHash(nil, cfg1, true) == stage1SourceConfigHash(nil, cfg2, true) {
		t.Fatalf("agent filter delimiter collision detected in stage1SourceConfigHash")
	}
}

// TestRunDailyRefusalRetryBodyStateSkipDedupAndReplacement covers R2-P2-05:
// re-reading a re-dirtied terminal recording replaces its prior body_state_skipped entry
// instead of double-counting (count stays 1, or drops to 0 when it recovers to content).
func TestRunDailyRefusalRetryBodyStateSkipDedupAndReplacement(t *testing.T) {
	day := "2026-12-06"
	updated := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)

	eRef, dRef := makeSynthAssistantEntry("persona-bs-ref", "Persona 对话 · 拒读", updated)
	eOK, dOK := makeSynthAssistantEntry("persona-bs-ok", "Persona 对话 · 正常", updated)
	recEntry := wire.KBEntry{Kind: "recordings", ID: "rec-bs-1", Name: "Pending Rec", Updated: updated, BodyState: "restricted_l4"}
	recTerm := wire.KBDetail{
		Kind: "recordings",
		ID:   "rec-bs-1",
		Meta: json.RawMessage(`{"id":"rec-bs-1","name":"Pending Rec","kind":"meeting","started_at":"2026-12-06T09:00:00Z","body_state":"restricted_l4","body_bytes":0}`),
	}

	c, _, st, _, _ := newRefusalRetryFixture(
		t, day, updated,
		[]wire.KBEntry{eRef, eOK, recEntry},
		map[string]wire.KBDetail{
			"chats/persona-bs-ref": dRef,
			"chats/persona-bs-ok":  dOK,
			"recordings/rec-bs-1":  recTerm,
		},
		map[string]wire.KBDayResult{
			"persona-bs-ok@" + day: {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "18:00 我: 正常内容。"}}},
		},
		map[string]error{"persona-bs-ref": synthRefusedErr("bad_request", "Refused.")},
	)
	st.Lock()
	MarkRecordingDirty(st.S, "rec-bs-1", "kb.changed")
	_ = st.Save()
	st.Unlock()

	if _, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, 0); !errors.Is(err, ErrDailyReadRefusedRetry) {
		t.Fatalf("attempt 1 err=%v, want ErrDailyReadRefusedRetry", err)
	}
	// Mark rec-bs-1 dirty again during backoff so attempt 3 re-reads it and hits restricted_l4 a second time.
	if err := st.MarkRecordingsDirtyDurable(map[string]string{"rec-bs-1": "kb.changed"}); err != nil {
		t.Fatal(err)
	}

	run, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, DailyReadRefusalRetries)
	if err != nil {
		t.Fatalf("attempt 3 failed: %v", err)
	}
	if got := run.Counts["body_state_skipped:restricted_l4"]; got != 1 {
		t.Fatalf("body_state_skipped:restricted_l4 = %d, want 1 (must replace, not double-count)", got)
	}
}

// TestForgetInCommittedCheckpointPropagatesReadDirError covers R2-P2-06.
func TestForgetInCommittedCheckpointPropagatesReadDirError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses chmod 000 directory read restrictions")
	}
	dir := filepath.Join(t.TempDir(), "daily-2026-12-06")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	if err := forgetInCommittedCheckpoint(dir, func(string) bool { return false }); err == nil {
		t.Fatalf("expected forgetInCommittedCheckpoint to propagate os.ReadDir error, got nil")
	}
}

// TestRetryRefusedUnitsCarriesHadDocObsRecAcrossTimeoutRetry covers R2-P2-07:
// a refused doc pickup with HadDocObsRec=true that times out once during retryRefusedUnits
// must carry HadDocObsRec through the timeout queue so it is NOT dropped by docObsPickupCap
// on timeout recovery and preserves HadDocObsRec=true if refused again on timeout retry.
func TestRetryRefusedUnitsCarriesHadDocObsRecAcrossTimeoutRetry(t *testing.T) {
	day := "2026-12-06"
	dayStart := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	olderWritten := dayStart.Add(-48 * time.Hour)
	observedOnDay := dayStart.Add(6 * time.Hour)

	eDoc := wire.KBEntry{
		Kind:                "docs",
		ID:                  "doc-hadrec-timeout",
		Name:                "Existing Pickup",
		Updated:             olderWritten,
		BodySourceUpdatedAt: observedOnDay,
		BodyState:           "ready",
		BodyBytes:           100,
	}
	meta, _ := json.Marshal(map[string]any{
		"id":      "doc-hadrec-timeout",
		"kind":    "document",
		"name":    "Existing Pickup",
		"title":   "Existing Pickup",
		"signals": []string{"authored"},
	})
	dDoc := wire.KBDetail{Kind: "docs", ID: "doc-hadrec-timeout", Meta: meta, Summary: "Updated content."}

	c, baseSrc, _, _, _ := newRefusalRetryFixture(
		t, day, observedOnDay, nil,
		map[string]wire.KBDetail{"docs/doc-hadrec-timeout": dDoc},
		nil, nil,
	)

	var calls atomic.Int32
	c.Src = &flakyDocGetSource{
		Source: baseSrc,
		getFn: func(ctx context.Context, kind, id string) (wire.KBDetail, error) {
			if kind == "docs" && id == "doc-hadrec-timeout" && calls.Add(1) == 1 {
				return wire.KBDetail{}, context.DeadlineExceeded
			}
			return baseSrc.Get(ctx, kind, id)
		},
	}

	s1Ctx := withStage1ReadBudget(context.Background(), day, 500*time.Millisecond)
	recovered, stillRefused, finalPickups, err := c.retryRefusedUnits(s1Ctx, day, []dailyRefusedEntry{
		{Entry: eDoc, Pickup: true, FP: entryFingerprint(eDoc), HadDocObsRec: true},
	}, docObsPickupCap, nil)
	if err != nil {
		t.Fatalf("retryRefusedUnits failed: %v", err)
	}
	if len(stillRefused) != 0 {
		t.Fatalf("expected 0 stillRefused, got %+v", stillRefused)
	}
	if finalPickups != docObsPickupCap {
		t.Fatalf("finalPickups = %d, want %d (HadDocObsRec must not consume cap)", finalPickups, docObsPickupCap)
	}
	if len(recovered) != 1 || recovered[0].Ref != "docs/doc-hadrec-timeout" {
		t.Fatalf("recovered = %+v, want [docs/doc-hadrec-timeout] (must not be capped after timeout retry)", recovered)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 Get calls (timeout + retry), got %d", calls.Load())
	}
}

type flakyDocGetSource struct {
	kbsrc.Source
	getFn func(ctx context.Context, kind, id string) (wire.KBDetail, error)
}

func (s *flakyDocGetSource) Get(ctx context.Context, kind, id string) (wire.KBDetail, error) {
	return s.getFn(ctx, kind, id)
}
