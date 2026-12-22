package curate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
	"github.com/nwverse/persona/sdk/go/wire"
)

type recordingDirtyTestKB struct {
	*syntheticKB
	mu        sync.Mutex
	getCounts map[string]int
	getErrs   map[string]error
	onGet     func(kind, id string)
}

func (k *recordingDirtyTestKB) Get(ctx context.Context, kind, id string) (wire.KBDetail, error) {
	key := kind + "/" + id
	k.mu.Lock()
	if k.getCounts == nil {
		k.getCounts = map[string]int{}
	}
	k.getCounts[key]++
	err := k.getErrs[key]
	hook := k.onGet
	k.mu.Unlock()
	if hook != nil {
		hook(kind, id)
	}
	if err != nil {
		return wire.KBDetail{}, err
	}
	return k.syntheticKB.Get(ctx, kind, id)
}

func (k *recordingDirtyTestKB) gets(ref string) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.getCounts[ref]
}

func TestRunDailyClearsDeterministicNonAdmittedDirtyRecordingsAndSkipsRepeatGets(t *testing.T) {
	t1 := time.Date(2026, 9, 10, 8, 0, 0, 0, time.UTC)
	day := "2026-09-10"

	kb := &recordingDirtyTestKB{
		syntheticKB: &syntheticKB{
			owner: wire.KBOwner{Name: "Alex Mercer", Aliases: []string{"Alex"}},
			listed: map[string][]wire.KBEntry{
				"recordings": {
					{Kind: "recordings", ID: "rec-priv-tag", Name: "Tagged Private", Tags: []string{"private"}, Updated: t1},
					{Kind: "recordings", ID: "rec-priv-meta", Name: "Meta Private", Updated: t1},
					{Kind: "recordings", ID: "rec-term-denied", Name: "Denied Sync", Updated: t1},
					{Kind: "recordings", ID: "rec-term-l4", Name: "Restricted Vault", Updated: t1},
					{Kind: "recordings", ID: "rec-term-unsupported", Name: "Unsupported Clip", Updated: t1},
					{Kind: "recordings", ID: "rec-term-notfound-state", Name: "Missing Body", Updated: t1},
					{Kind: "recordings", ID: "rec-term-toolarge", Name: "Oversized Audio", Updated: t1},
					{Kind: "recordings", ID: "rec-wait-pending", Name: "Pending Sync", Updated: t1},
					{Kind: "recordings", ID: "rec-wait-nominutes", Name: "Awaiting Minutes", Updated: t1},
					{Kind: "recordings", ID: "rec-wait-unknown", Name: "Transcribing Audio", Updated: t1},
					{Kind: "recordings", ID: "rec-empty-complete", Name: "Empty Complete", Updated: t1},
					{Kind: "recordings", ID: "rec-empty-legacy", Name: "Empty Legacy", Updated: t1},
					{Kind: "recordings", ID: "rec-empty-legacy-first", Name: "Fresh Legacy", Updated: t1},
					{Kind: "recordings", ID: "rec-triage-blocked", Name: "Blocked Standup", Updated: t1},
					{Kind: "recordings", ID: "rec-triage-private-lines", Name: "Redacted Standup", Updated: t1},
					{Kind: "recordings", ID: "rec-transient-err", Name: "Flaky RPC", Updated: t1},
				},
			},
			details: map[string]wire.KBDetail{
				"recordings/rec-priv-meta": {
					Kind:    "recordings",
					ID:      "rec-priv-meta",
					Meta:    json.RawMessage(`{"id":"rec-priv-meta","private":true,"revision":1,"updated":"2026-09-10T08:00:00Z"}`),
					Summary: "Private recording summary",
				},
				"recordings/rec-term-denied": {
					Kind: "recordings",
					ID:   "rec-term-denied",
					Meta: json.RawMessage(`{"id":"rec-term-denied","body_state":"denied_permission"}`),
				},
				"recordings/rec-term-l4": {
					Kind: "recordings",
					ID:   "rec-term-l4",
					Meta: json.RawMessage(`{"id":"rec-term-l4","body_state":"restricted_l4"}`),
				},
				"recordings/rec-term-unsupported": {
					Kind: "recordings",
					ID:   "rec-term-unsupported",
					Meta: json.RawMessage(`{"id":"rec-term-unsupported","body_state":"unsupported_type"}`),
				},
				"recordings/rec-term-notfound-state": {
					Kind: "recordings",
					ID:   "rec-term-notfound-state",
					Meta: json.RawMessage(`{"id":"rec-term-notfound-state","body_state":"not_found"}`),
				},
				"recordings/rec-term-toolarge": {
					Kind: "recordings",
					ID:   "rec-term-toolarge",
					Meta: json.RawMessage(`{"id":"rec-term-toolarge","body_state":"too_large"}`),
				},
				"recordings/rec-wait-pending": {
					Kind: "recordings",
					ID:   "rec-wait-pending",
					Meta: json.RawMessage(`{"id":"rec-wait-pending","body_state":"pending_sync"}`),
				},
				"recordings/rec-wait-nominutes": {
					Kind: "recordings",
					ID:   "rec-wait-nominutes",
					Meta: json.RawMessage(`{"id":"rec-wait-nominutes","body_state":"no_minutes"}`),
				},
				"recordings/rec-wait-unknown": {
					Kind: "recordings",
					ID:   "rec-wait-unknown",
					Meta: json.RawMessage(`{"id":"rec-wait-unknown","body_state":"transcribing"}`),
				},
				"recordings/rec-empty-complete": {
					Kind: "recordings",
					ID:   "rec-empty-complete",
					Meta: json.RawMessage(`{"id":"rec-empty-complete","body_state":"complete","revision":2,"updated":"2026-09-10T08:00:00Z"}`),
				},
				"recordings/rec-empty-legacy": {
					Kind: "recordings",
					ID:   "rec-empty-legacy",
					Meta: json.RawMessage(`{"id":"rec-empty-legacy","revision":1,"updated":"2026-09-10T08:00:00Z"}`),
				},
				"recordings/rec-empty-legacy-first": {
					Kind: "recordings",
					ID:   "rec-empty-legacy-first",
					Meta: json.RawMessage(`{"id":"rec-empty-legacy-first","revision":1,"updated":"2026-09-10T08:00:00Z"}`),
				},
				"recordings/rec-triage-blocked": {
					Kind:    "recordings",
					ID:      "rec-triage-blocked",
					Meta:    json.RawMessage(`{"id":"rec-triage-blocked","title":"Blocked Standup","kind":"meeting","revision":1,"minutes_version":1,"updated":"2026-09-10T08:00:00Z"}`),
					Minutes: json.RawMessage(`{"title":"Blocked Standup","points":[{"text":"Workshop bench layout review"}]}`),
				},
				"recordings/rec-triage-private-lines": {
					Kind:    "recordings",
					ID:      "rec-triage-private-lines",
					Meta:    json.RawMessage(`{"id":"rec-triage-private-lines","title":"Redacted Standup","kind":"meeting","revision":1,"updated":"2026-09-10T08:00:00Z"}`),
					Summary: "Confidential vault-code discussion",
				},
			},
		},
		getErrs: map[string]error{
			"recordings/rec-transient-err": errors.New("rpc transport timeout"),
		},
	}

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	// Pre-seed cursor for rec-empty-legacy so its version is explicitly unchanged.
	CommitRecordingCursor(st.S, "rec-empty-legacy", "1|0||2026-09-10T08:00:00Z")

	clearedIDs := []string{
		"rec-deleted",
		"rec-priv-tag",
		"rec-priv-meta",
		"rec-term-denied",
		"rec-term-l4",
		"rec-term-unsupported",
		"rec-term-notfound-state",
		"rec-term-toolarge",
		"rec-empty-complete",
		"rec-empty-legacy",
		"rec-triage-blocked",
		"rec-triage-private-lines",
	}
	retainedIDs := []string{
		"rec-wait-pending",
		"rec-wait-nominutes",
		"rec-wait-unknown",
		"rec-empty-legacy-first",
		"rec-transient-err",
	}
	for _, id := range append(append([]string{}, clearedIDs...), retainedIDs...) {
		MarkRecordingDirty(st.S, id, "kb.changed:metadata")
	}
	if err := st.Save(); err != nil {
		t.Fatalf("seed Save: %v", err)
	}
	if _, err := st.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		t.Fatalf("MigrateToSplit: %v", err)
	}

	cfg := Defaults()
	cfg.Language = "en"
	cfg.BlockChats = []string{"rec-triage-blocked"}
	cfg.PrivateKeywords = []string{"vault-code"}

	c := &Curator{
		Src: kb,
		St:  st,
		Cfg: cfg,
		Loc: time.UTC,
		Now: func() time.Time { return t1 },
	}

	// Pass 1: clears all 5 deterministic non-admitted classes, keeps waiting & transient errors.
	run1, err := c.RunDaily(context.Background(), day, false)
	if err != nil {
		t.Fatalf("RunDaily pass 1: %v", err)
	}
	if run1.Counts["recording_dirty_cleared"] != len(clearedIDs) {
		t.Fatalf("recording_dirty_cleared = %d, want %d (counts=%v)", run1.Counts["recording_dirty_cleared"], len(clearedIDs), run1.Counts)
	}
	for _, id := range clearedIDs {
		if _, still := st.S.DirtyRecordings[id]; still {
			t.Errorf("pass 1 left deterministic non-admitted %s in DirtyRecordings", id)
		}
	}
	for _, id := range retainedIDs {
		if st.S.DirtyRecordings[id] == "" {
			t.Errorf("pass 1 prematurely cleared waiting/transient %s from DirtyRecordings", id)
		}
		if got := st.S.Cursors[RecordingCursorKey(id)]; got != "" {
			t.Errorf("pass 1 must not commit cursor for waiting/transient %s, got %q", id, got)
		}
	}
	// Verify disk persistence after reopen (both state.json and ledger/dirty-recordings.json).
	reloaded, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen after pass 1: %v", err)
	}
	for _, id := range clearedIDs {
		if _, still := reloaded.S.DirtyRecordings[id]; still {
			t.Errorf("reopened state still has cleared %s in DirtyRecordings", id)
		}
	}
	for _, id := range retainedIDs {
		if reloaded.S.DirtyRecordings[id] == "" {
			t.Errorf("reopened state lost waiting/transient %s from DirtyRecordings", id)
		}
	}

	// Snapshot Get counts after pass 1.
	getsAfterPass1 := map[string]int{}
	for _, id := range append(append([]string{}, clearedIDs...), retainedIDs...) {
		getsAfterPass1[id] = kb.gets("recordings/" + id)
	}

	// Pass 2: none of the cleared recordings should repeat kb.Get; waiting & transient ones MUST retry.
	if _, err := c.RunDaily(context.Background(), day, false); err != nil {
		t.Fatalf("RunDaily pass 2: %v", err)
	}
	for _, id := range clearedIDs {
		if delta := kb.gets("recordings/"+id) - getsAfterPass1[id]; delta != 0 {
			t.Errorf("pass 2 repeated kb.Get %d time(s) for cleared %s", delta, id)
		}
	}
	for _, id := range retainedIDs {
		if delta := kb.gets("recordings/"+id) - getsAfterPass1[id]; delta != 1 {
			t.Errorf("pass 2 did not retry kb.Get for %s (delta=%d, want 1)", id, delta)
		}
	}
}

func TestRunDailyDryRunPreservesDirtyRecordingsAndZeroDiskWrites(t *testing.T) {
	t1 := time.Date(2026, 9, 11, 8, 0, 0, 0, time.UTC)
	day := "2026-09-11"

	kb := &recordingDirtyTestKB{
		syntheticKB: &syntheticKB{
			owner: wire.KBOwner{Name: "Alex Mercer"},
			listed: map[string][]wire.KBEntry{
				"recordings": {
					{Kind: "recordings", ID: "rec-priv-meta", Name: "Meta Private", Updated: t1},
					{Kind: "recordings", ID: "rec-term-denied", Name: "Denied Sync", Updated: t1},
					{Kind: "recordings", ID: "rec-empty-complete", Name: "Empty Complete", Updated: t1},
					{Kind: "recordings", ID: "rec-triage-blocked", Name: "Blocked Standup", Updated: t1},
				},
			},
			details: map[string]wire.KBDetail{
				"recordings/rec-priv-meta": {
					Kind: "recordings",
					ID:   "rec-priv-meta",
					Meta: json.RawMessage(`{"id":"rec-priv-meta","private":true,"revision":1}`),
				},
				"recordings/rec-term-denied": {
					Kind: "recordings",
					ID:   "rec-term-denied",
					Meta: json.RawMessage(`{"id":"rec-term-denied","body_state":"denied_permission"}`),
				},
				"recordings/rec-empty-complete": {
					Kind: "recordings",
					ID:   "rec-empty-complete",
					Meta: json.RawMessage(`{"id":"rec-empty-complete","body_state":"complete","revision":1}`),
				},
				"recordings/rec-triage-blocked": {
					Kind:    "recordings",
					ID:      "rec-triage-blocked",
					Meta:    json.RawMessage(`{"id":"rec-triage-blocked","title":"Blocked Standup","kind":"meeting","revision":1}`),
					Minutes: json.RawMessage(`{"title":"Blocked Standup","points":[{"text":"Greenhouse audit"}]}`),
				},
			},
		},
	}

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ids := []string{"rec-deleted", "rec-priv-meta", "rec-term-denied", "rec-empty-complete", "rec-triage-blocked"}
	for _, id := range ids {
		MarkRecordingDirty(st.S, id, "kb.changed:metadata")
	}
	if err := st.Save(); err != nil {
		t.Fatalf("seed Save: %v", err)
	}
	beforeFiles := committedFiles(t, dir)

	cfg := Defaults()
	cfg.Language = "en"
	cfg.BlockChats = []string{"rec-triage-blocked"}

	c := &Curator{
		Src: kb,
		St:  st,
		Cfg: cfg,
		Loc: time.UTC,
		Now: func() time.Time { return t1 },
	}
	if _, err := c.RunDaily(context.Background(), day, true); err != nil {
		t.Fatalf("RunDaily dry=true: %v", err)
	}

	if diff := changedFiles(beforeFiles, committedFiles(t, dir)); len(diff) != 0 {
		t.Fatalf("dry-run modified disk files: %v", diff)
	}
	for _, id := range ids {
		if st.S.DirtyRecordings[id] != "kb.changed:metadata" {
			t.Errorf("dry-run mutated DirtyRecordings[%s] = %q, want kb.changed:metadata", id, st.S.DirtyRecordings[id])
		}
		if cur := st.S.Cursors[RecordingCursorKey(id)]; cur != "" {
			t.Errorf("dry-run mutated Cursors[%s] = %q, want empty", RecordingCursorKey(id), cur)
		}
	}
}

func TestRunDailyConcurrentDirtyMarkNotLostOnCommit(t *testing.T) {
	t1 := time.Date(2026, 9, 12, 9, 0, 0, 0, time.UTC)
	day := "2026-09-12"

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	MarkRecordingDirty(st.S, "rec-deleted-clean", "kb.changed:metadata")
	MarkRecordingDirty(st.S, "rec-empty-concurrent", "kb.changed:metadata")
	MarkRecordingDirty(st.S, "rec-private-concurrent", "kb.changed:metadata")
	MarkRecordingDirty(st.S, "rec-digested-redirty", "kb.changed:v1")
	if err := st.Save(); err != nil {
		t.Fatalf("seed Save: %v", err)
	}
	if _, err := st.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		t.Fatalf("MigrateToSplit: %v", err)
	}

	var onceEmpty, oncePriv, onceStage3 sync.Once
	kb := &recordingDirtyTestKB{
		syntheticKB: &syntheticKB{
			owner: wire.KBOwner{Name: "Alex Mercer", Aliases: []string{"Alex"}},
			listed: map[string][]wire.KBEntry{
				"recordings": {
					{Kind: "recordings", ID: "rec-empty-concurrent", Name: "Empty Clip", Updated: t1},
					{Kind: "recordings", ID: "rec-private-concurrent", Name: "Private Clip", Updated: t1},
					{Kind: "recordings", ID: "rec-digested-redirty", Name: "Digested Sync", Updated: t1},
				},
			},
			details: map[string]wire.KBDetail{
				"recordings/rec-empty-concurrent": {
					Kind: "recordings",
					ID:   "rec-empty-concurrent",
					Meta: json.RawMessage(`{"id":"rec-empty-concurrent","body_state":"complete","revision":1}`),
				},
				"recordings/rec-private-concurrent": {
					Kind: "recordings",
					ID:   "rec-private-concurrent",
					Meta: json.RawMessage(`{"id":"rec-private-concurrent","private":true,"revision":1}`),
				},
				"recordings/rec-digested-redirty": {
					Kind:    "recordings",
					ID:      "rec-digested-redirty",
					Meta:    json.RawMessage(`{"id":"rec-digested-redirty","title":"Digested Sync","kind":"meeting","started_at":"2026-09-12T09:00:00Z","revision":1,"minutes_version":1,"updated":"2026-09-12T09:00:00Z"}`),
					Minutes: json.RawMessage(`{"title":"Digested Sync","points":[{"text":"Alex Mercer confirmed the orchard pump delivery."}]}`),
				},
			},
		},
		onGet: func(kind, id string) {
			if kind != "recordings" {
				return
			}
			// Simulate concurrent kb.changed durable marks arriving mid-Stage-1 while Store.mu is unlocked by storeIO.
			if id == "rec-empty-concurrent" {
				onceEmpty.Do(func() {
					// Deliberately reuse the exact same reason string to prove sequence-based protection.
					_ = st.MarkRecordingsDirtyDurable(map[string]string{"rec-empty-concurrent": "kb.changed:metadata"})
				})
			}
			if id == "rec-private-concurrent" {
				oncePriv.Do(func() {
					_ = st.MarkRecordingsDirtyDurable(map[string]string{"rec-private-concurrent": "kb.changed:unmarked_private"})
				})
			}
		},
	}

	m := &funcModel{
		answer: func(step string, _ map[string]any) any {
			return map[string]any{}
		},
	}

	cfg := Defaults()
	cfg.Language = "en"
	c := &Curator{
		Src:   kb,
		St:    st,
		Model: m,
		Cfg:   cfg,
		Loc:   time.UTC,
		Now:   func() time.Time { return t1 },
		DailyStageHook: func(stage string) {
			if stage == DailyStageS2 {
				// Simulate a kb.changed arriving after Stage 2 already cleared rec-digested-redirty.
				onceStage3.Do(func() {
					_ = st.MarkRecordingsDirtyDurable(map[string]string{"rec-digested-redirty": "kb.changed:v2"})
				})
			}
		},
	}

	run, err := c.RunDaily(context.Background(), day, false)
	if err != nil {
		t.Fatalf("RunDaily: %v", err)
	}
	if _, still := st.S.DirtyRecordings["rec-deleted-clean"]; still {
		t.Errorf("rec-deleted-clean should be cleared: %+v", st.S.DirtyRecordings)
	}
	if run.Counts["recording_dirty_preserved_concurrent"] != 2 {
		t.Errorf("recording_dirty_preserved_concurrent = %d, want 2 (counts=%v)", run.Counts["recording_dirty_preserved_concurrent"], run.Counts)
	}
	for _, id := range []string{"rec-empty-concurrent", "rec-private-concurrent", "rec-digested-redirty"} {
		if st.S.DirtyRecordings[id] == "" {
			t.Errorf("%s lost from in-memory DirtyRecordings: %+v", id, st.S.DirtyRecordings)
		}
		if side := st.DirtyRecordingsSidecar(); side[id] == "" {
			t.Errorf("%s lost from dirty-recordings sidecar: %+v", id, side)
		}
	}
	// Concurrently dirtied non-admitted recordings must not commit stale skip cursors.
	for _, id := range []string{"rec-empty-concurrent", "rec-private-concurrent"} {
		if cur := st.S.Cursors[RecordingCursorKey(id)]; cur != "" {
			t.Errorf("concurrently dirtied %s should not commit skip cursor, got %q", id, cur)
		}
	}
	reloaded, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if _, still := reloaded.S.DirtyRecordings["rec-deleted-clean"]; still {
		t.Errorf("reopened state still has rec-deleted-clean")
	}
	for _, id := range []string{"rec-empty-concurrent", "rec-private-concurrent", "rec-digested-redirty"} {
		if reloaded.S.DirtyRecordings[id] == "" {
			t.Errorf("reopened state lost concurrent dirty mark for %s", id)
		}
	}
}

func TestRunDailyRecordingStatsSplitByMetaKind(t *testing.T) {
	t1 := time.Date(2026, 9, 14, 10, 0, 0, 0, time.UTC)
	day := "2026-09-14"

	const (
		dayWorkLine    = "Nebula Queue moved metadata compaction into the maintenance window."
		dayLifeLine    = "North Fence Garden added tulip bulbs beside the gate."
		meetingWorkA   = "Harbor Pipeline scheduled the weekly firmware build for Tuesday."
		meetingWorkB   = "Harbor Pipeline paused legacy webhook retries pending review."
		otherWorkClaim = "Workshop Drill Press completed calibration check."
		otherWorkLine  = "Alex Mercer: " + otherWorkClaim
	)

	// Guard rail check: isAllDayRecordingForExternalWorkGate must continue excluding kind="meeting"
	// even when wearable/all-day markers appear on source or tags.
	meetingWearable := &Unit{
		Ref:    "recordings/rec-meeting-guard",
		Entity: "recordings",
		Meta:   kbsrc.Meta{ID: "rec-meeting-guard", Kind: "meeting", Source: "wearable", Tags: []string{"all_day"}},
	}
	if isAllDayRecordingForExternalWorkGate(meetingWearable) {
		t.Fatal("isAllDayRecordingForExternalWorkGate must strictly exclude kind=meeting")
	}
	if got := recordingKindBucket(meetingWearable); got != "meeting" {
		t.Fatalf("recordingKindBucket(meetingWearable) = %q, want meeting", got)
	}

	kb := &recordingDirtyTestKB{
		syntheticKB: &syntheticKB{
			owner: wire.KBOwner{Name: "Alex Mercer", Aliases: []string{"Alex"}},
			listed: map[string][]wire.KBEntry{
				"recordings": {
					{Kind: "recordings", ID: "rec-kind-day", Name: "All Day Log", Updated: t1},
					{Kind: "recordings", ID: "rec-kind-meeting", Name: "Pipeline Sync", Updated: t1},
					{Kind: "recordings", ID: "rec-kind-other", Name: "Workshop Memo", Updated: t1},
				},
			},
			details: map[string]wire.KBDetail{
				"recordings/rec-kind-day": {
					Kind:   "recordings",
					ID:     "rec-kind-day",
					Meta:   json.RawMessage(`{"id":"rec-kind-day","title":"All Day Log","kind":"day","device":"watch","started_at":"2026-09-14T08:00:00Z","revision":1,"updated":"2026-09-14T10:00:00Z"}`),
					Recent: "Speaker A: " + dayWorkLine + "\nSpeaker B: " + dayLifeLine,
				},
				"recordings/rec-kind-meeting": {
					Kind:    "recordings",
					ID:      "rec-kind-meeting",
					Meta:    json.RawMessage(`{"id":"rec-kind-meeting","title":"Pipeline Sync","kind":"meeting","source":"wearable","started_at":"2026-09-14T09:00:00Z","revision":1,"minutes_version":1,"updated":"2026-09-14T10:00:00Z"}`),
					Minutes: json.RawMessage(`{"title":"Pipeline Sync","points":[{"text":"` + meetingWorkA + `"},{"text":"` + meetingWorkB + `"}]}`),
				},
				"recordings/rec-kind-other": {
					Kind:    "recordings",
					ID:      "rec-kind-other",
					Meta:    json.RawMessage(`{"id":"rec-kind-other","title":"Workshop Memo","kind":"memo","started_at":"2026-09-14T09:30:00Z","revision":1,"updated":"2026-09-14T10:00:00Z"}`),
					Summary: otherWorkLine,
				},
			},
		},
	}

	findLine := func(in map[string]any, substr string) int {
		rawLines, _ := in["lines"].([]any)
		for _, item := range rawLines {
			m, _ := item.(map[string]any)
			txt, _ := m["text"].(string)
			if strings.Contains(txt, substr) {
				if n, ok := m["n"].(float64); ok {
					return int(n)
				}
			}
		}
		return 1
	}

	m := &funcModel{
		answer: func(step string, in map[string]any) any {
			if step != "daily" {
				return map[string]any{}
			}
			chat, _ := in["chat"].(string)
			switch chat {
			case "recordings/rec-kind-day":
				nWork := findLine(in, dayWorkLine)
				nLife := findLine(in, dayLifeLine)
				return schema.DailyOutput{
					Facts: []schema.Item{
						{
							About:        "Nebula Queue",
							Kind:         "status",
							Claim:        dayWorkLine,
							Moment:       "kb_lookup",
							Impact:       "answer questions about Nebula Queue rollout state",
							ImpactObject: "Nebula Queue",
							Domain:       entry.Work,
							Confidence:   "high",
							Evidence:     []schema.Evidence{{N: nWork, Quote: dayWorkLine}},
						},
						{
							About:        "North Fence Garden",
							Kind:         "status",
							Claim:        dayLifeLine,
							Moment:       "kb_lookup",
							Impact:       "note neighborhood gardening update",
							ImpactObject: "North Fence Garden",
							Domain:       entry.Life,
							Confidence:   "high",
							Evidence:     []schema.Evidence{{N: nLife, Quote: dayLifeLine}},
						},
					},
				}
			case "recordings/rec-kind-meeting":
				nA := findLine(in, meetingWorkA)
				nB := findLine(in, meetingWorkB)
				return schema.DailyOutput{
					Facts: []schema.Item{
						{
							About:        "Harbor Pipeline",
							Kind:         "decision",
							Claim:        meetingWorkA,
							Moment:       "kb_lookup",
							Impact:       "track Harbor Pipeline firmware build schedule",
							ImpactObject: "Harbor Pipeline",
							Domain:       entry.Work,
							Confidence:   "high",
							Evidence:     []schema.Evidence{{N: nA, Quote: meetingWorkA}},
						},
						{
							About:        "Harbor Pipeline",
							Kind:         "status",
							Claim:        meetingWorkB,
							Moment:       "kb_lookup",
							Impact:       "track Harbor Pipeline webhook status",
							ImpactObject: "Harbor Pipeline",
							Domain:       entry.Work,
							Confidence:   "high",
							Evidence:     []schema.Evidence{{N: nB, Quote: meetingWorkB}},
						},
					},
				}
			case "recordings/rec-kind-other":
				nOther := findLine(in, otherWorkClaim)
				return schema.DailyOutput{
					Facts: []schema.Item{
						{
							About:        "Workshop Drill Press",
							Kind:         "status",
							Claim:        otherWorkClaim,
							Moment:       "kb_lookup",
							Impact:       "answer questions about the Workshop Drill Press calibration status",
							ImpactObject: "Workshop Drill Press",
							Domain:       entry.Work,
							Confidence:   "high",
							Evidence:     []schema.Evidence{{N: nOther, Quote: otherWorkClaim}},
						},
					},
				}
			}
			return schema.DailyOutput{}
		},
	}

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	var logs []string
	var probeS2 DailyProbe
	cfg := Defaults()
	cfg.Language = "en"
	c := &Curator{
		Src:   kb,
		St:    st,
		Model: m,
		Cfg:   cfg,
		Loc:   time.UTC,
		Now:   func() time.Time { return t1 },
		Logf: func(format string, args ...any) {
			logs = append(logs, fmt.Sprintf(format, args...))
		},
		DailyStageHook: func(stage string) {
			if stage == DailyStageS2 {
				probeS2 = ReadDailyProbe(dir)
			}
		},
	}

	// Silence unused import check when model package is referenced via funcModel.
	var _ model.Model = m

	run, err := c.RunDaily(context.Background(), day, false)
	if err != nil {
		t.Fatalf("RunDaily: %v", err)
	}

	// Verify per-kind split stats on store.Run.
	dayStats := run.RecordingByKind["day"]
	meetStats := run.RecordingByKind["meeting"]
	otherStats := run.RecordingByKind["other"]
	if dayStats == nil || meetStats == nil || otherStats == nil {
		t.Fatalf("expected day, meeting, and other buckets in RecordingByKind, got %+v", run.RecordingByKind)
	}
	if dayStats.Scanned != 1 || dayStats.Admitted != 1 || dayStats.Digested != 1 {
		t.Errorf("day funnel = %+v, want scanned=1 admitted=1 digested=1", dayStats)
	}
	if dayStats.Passed != 1 || dayStats.Rejected != 1 || dayStats.RejectByCode[verify.NotAboutOwner] != 1 {
		t.Errorf("day gate stats = %+v, want passed=1 rejected=1 NOT_ABOUT_OWNER=1 (life fact only)", dayStats)
	}
	if meetStats.Scanned != 1 || meetStats.Admitted != 1 || meetStats.Digested != 1 {
		t.Errorf("meeting funnel = %+v, want scanned=1 admitted=1 digested=1", meetStats)
	}
	if meetStats.Passed != 0 || meetStats.Rejected != 2 || meetStats.RejectByCode[verify.NotAboutOwner] != 2 {
		t.Errorf("meeting gate stats = %+v, want passed=0 rejected=2 NOT_ABOUT_OWNER=2", meetStats)
	}
	if otherStats.Scanned != 1 || otherStats.Admitted != 1 || otherStats.Digested != 1 || otherStats.Passed != 1 || otherStats.Rejected != 0 {
		t.Errorf("other stats = %+v, want scanned=1 admitted=1 digested=1 passed=1 rejected=0", otherStats)
	}

	// Top-level aggregate fields remain backward compatible.
	if run.Counts["passed"] != 2 || run.Counts["rejected"] != 3 {
		t.Errorf("top-level counts mismatch: passed=%d rejected=%d (counts=%v)", run.Counts["passed"], run.Counts["rejected"], run.Counts)
	}
	if f := st.S.Funnel[day]; f.Sources["recordings"] != 3 || f.RecordingKinds["day"] != 1 || f.RecordingKinds["meeting"] != 1 || f.RecordingKinds["other"] != 1 {
		t.Errorf("funnel recording counts mismatch: sources=%v recording_kinds=%v", f.Sources, f.RecordingKinds)
	}
	if run.Counts["recording_rejected:meeting:"+verify.NotAboutOwner] != 2 || run.Counts["recording_rejected:day:"+verify.NotAboutOwner] != 1 {
		t.Errorf("flat per-kind rejection counts mismatch: %v", run.Counts)
	}

	// Report markdown and daily summary log include per-kind breakdown.
	if !strings.Contains(run.Report, "| day | 1 | 1 | 1 | 1 | 0 | 1 |") || !strings.Contains(run.Report, "| meeting | 1 | 1 | 1 | 0 | 0 | 2 |") {
		t.Errorf("daily report missing expected per-kind rows:\n%s", run.Report)
	}
	foundLog := false
	for _, l := range logs {
		if strings.Contains(l, "recordings by kind:") && strings.Contains(l, "day(") && strings.Contains(l, "meeting(") {
			foundLog = true
			break
		}
	}
	if !foundLog {
		t.Errorf("expected per-kind recording summary log, got logs=%v", logs)
	}

	// Checkpoint probe at Stage 2 surfaces RecordingByKind for daily-status.
	if len(probeS2.Days) != 1 || probeS2.Days[0].RecordingByKind["meeting"] == nil || probeS2.Days[0].RecordingByKind["day"] == nil {
		t.Fatalf("Stage 2 DailyProbe missing RecordingByKind: %+v", probeS2)
	}
	if probeS2.Days[0].RecordingByKind["meeting"].RejectByCode[verify.NotAboutOwner] != 2 {
		t.Errorf("Stage 2 DailyProbe meeting NOT_ABOUT_OWNER = %d, want 2", probeS2.Days[0].RecordingByKind["meeting"].RejectByCode[verify.NotAboutOwner])
	}
}
