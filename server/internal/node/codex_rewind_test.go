//go:build !node_shard || node_codex

package node

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestCodexHistoryLineageExcludesAbandonedDatabaseRows(t *testing.T) {
	home := t.TempDir()
	base := writeAppRollout(t, home, remoteRaw, home, time.Now())
	segmentID := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	segment := strings.TrimSuffix(base, ".jsonl") + "_" + segmentID + ".jsonl"
	header := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"history_base":{"thread_id":%q,"end_ordinal_exclusive":14}}}`+"\n", remoteRaw, remoteRaw)
	if err := os.WriteFile(segment, []byte(header), 0o600); err != nil {
		t.Fatal(err)
	}
	writeCodexHistory(t, home, []historyTurn{
		{thread: remoteRaw, id: "a", ordinal: 1, status: "completed", items: [][2]string{userItem("a", "retained")}},
		{thread: remoteRaw, id: "b", ordinal: 14, status: "completed", items: [][2]string{userItem("b", "abandoned")}},
		{thread: segmentID, id: "c", ordinal: 16, status: "completed", items: [][2]string{userItem("c", "replacement")}},
	})
	p := filepath.Join(home, "canonical.jsonl")
	tt := appdb.Thread{ID: remoteRaw, Cwd: home, RolloutPath: segment, Paginated: true}
	if _, err := writeCodexAppHistory(context.Background(), filepath.Join(home, "thread_history_1.sqlite"), tt, p, codexhistory.Mark{Turn: -1}, false); err != nil {
		t.Fatal(err)
	}
	f := transcript.NewFile(p)
	items, err := f.Refresh()
	if text := historyText(items); err != nil || !strings.Contains(text, "retained") || !strings.Contains(text, "replacement") || strings.Contains(text, "abandoned") {
		t.Fatalf("lineage: %s %v", text, err)
	}
}

func paginatedCodex(t *testing.T, n *Node, home, raw string, turns []historyTurn) string {
	t.Helper()
	rollout := writeAppRollout(t, home, raw, home, time.Now())
	writeCodexApp(t, home, home, codexAppSchema+codexAppRow(raw, rollout, home, "Rewind example", time.Now(), 0)+
		`ALTER TABLE threads ADD COLUMN history_mode TEXT DEFAULT 'paginated';`)
	writeCodexHistory(t, home, turns)
	return n.registerCodex(home, raw, rollout)
}

func TestCodexRewindNativeAndLegacyMethod(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(map[bool]string{false: "revert", true: "rollback"}[legacy], func(t *testing.T) {
			n := remoteTestNode(t)
			home := t.TempDir()
			f, _ := connectRemoteFixture(t, n, home, "rewind", remoteRaw)
			turns := []historyTurn{
				{thread: remoteRaw, id: "a", ordinal: 0, status: "completed", items: [][2]string{userItem("ua", "first"), answerItem("aa", "First answer")}},
				{thread: remoteRaw, id: "b", ordinal: 1, status: "completed", items: [][2]string{userItem("ub", "second"), answerItem("ab", "Second answer")}},
			}
			id := paginatedCodex(t, n, home, remoteRaw, turns)
			f.mu.Lock()
			if legacy {
				f.reject, f.rejectCode = "thread/revert", -32601
			}
			f.response = func(method string, p map[string]any) (any, bool) {
				switch method {
				case "thread/turns/list":
					rows := []codexRewindTurn{}
					for _, turn := range turns {
						rows = append(rows, rewindTurn(turn.id, map[string]string{"a": "first", "b": "second"}[turn.id]))
					}
					// Exercise real cursor pagination with one turn per page.
					if p["cursor"] == "next" {
						return map[string]any{"data": rows[1:]}, true
					}
					if len(rows) > 1 {
						return map[string]any{"data": rows[:1], "nextCursor": "next"}, true
					}
					return map[string]any{"data": rows}, true
				case "thread/revert", "thread/rollback":
					keep := 1
					if p["beforeTurnId"] == "a" || p["numTurns"] == float64(1) && len(turns) == 1 {
						keep = 0
					}
					turns = turns[:keep]
					writeCodexHistory(t, home, turns)
					return map[string]any{}, true
				}
				return nil, false
			}
			f.mu.Unlock()
			before, err := n.file(id)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = before.Refresh(); err != nil {
				t.Fatal(err)
			}
			if !n.canRewindCodex(id) {
				t.Fatal("paginated native history was not supported")
			}
			for _, prompt := range []string{"second", "first"} {
				after := 0
				res, err := n.rewind(context.Background(), id, rewindOpts{Prompt: prompt, Occurrence: 1, PromptsAfter: &after, Restore: RestoreConversation})
				if err != nil || res["input_cleared"] != true || res["code_restored"] != false {
					t.Fatalf("%s: %v %v", prompt, res, err)
				}
				page, _, _ := before.Page(0, 100)
				if strings.Contains(historyText(page), prompt) {
					t.Fatalf("rewound history: %s", historyText(page))
				}
			}
			if f.count("thread/revert") != 2 || legacy && f.count("thread/rollback") != 2 || !legacy && f.count("thread/rollback") != 0 {
				t.Fatal("native method fallback")
			}
		})
	}
}

func TestCodexPaginatedHistoryKeepsThePrefixAndAnEmptyConversation(t *testing.T) {
	n := remoteTestNode(t)
	home := n.codexHome()
	turns := []historyTurn{{thread: remoteRaw, id: "a", ordinal: 0, status: "completed", items: [][2]string{userItem("u", "retained prefix")}}}
	id := paginatedCodex(t, n, home, remoteRaw, turns)
	src, _ := n.codexSource(id)
	segment := strings.TrimSuffix(src.path, ".jsonl") + "_" + remoteOther + ".jsonl"
	header := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"history_base":{"thread_id":%q,"end_ordinal_exclusive":1}}}`+"\n", remoteRaw, remoteRaw)
	if err := os.WriteFile(segment, []byte(header), 0o600); err != nil {
		t.Fatal(err)
	}
	writeCodexApp(t, home, home, fmt.Sprintf("UPDATE threads SET rollout_path = '%s'", segment))
	invalidateCodexPaginated(home)

	// The old rollout still exists and contains an abandoned branch.
	if err := os.WriteFile(src.path, []byte(`{"type":"session_meta","payload":{}}`+"\n"+`{"type":"event_msg","payload":{"type":"user_message","message":"abandoned raw rollout"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := n.file(id)
	if err != nil {
		t.Fatal(err)
	}
	if f.Where() == src.path || !strings.Contains(f.Where(), "codex-app-history") {
		t.Fatalf("read the old rollout: %s", f.Where())
	}
	got, err := f.Refresh()
	if err != nil || !strings.Contains(historyText(got), "retained prefix") {
		t.Fatalf("prefix: %s %v", historyText(got), err)
	}
	writeCodexHistory(t, home, nil)
	if err := n.refreshCodexAppHistory(id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.Where()); err != nil {
		t.Fatalf("the empty conversation disappeared: %v", err)
	}
	if b, _ := os.ReadFile(f.Where()); strings.Count(string(b), "\n") != 1 {
		t.Fatalf("want a header-only canonical history: %s", b)
	}
	// The continuation writes new turns under its own rollout ID, leaving the base segment's rows unchanged.
	turns[0].thread = remoteOther
	turns[0].id, turns[0].items = "replacement", [][2]string{userItem("new", "new branch")}
	writeCodexHistory(t, home, turns)
	n.refreshCodexAppHistory(id)
	fresh, err := transcript.NewFile(f.Where()).Refresh()
	if err != nil || !strings.Contains(historyText(fresh), "new branch") || strings.Contains(historyText(fresh), "retained prefix") {
		t.Fatalf("replacement: %s %v", historyText(fresh), err)
	}
	if _, err := os.Stat(filepath.Join(home, "state_5.sqlite")); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeNativeRewindCapability(t *testing.T) {
	n, _ := runtimeNode(t)
	hello := dshHello()
	hello["caps"].(map[string]any)["rewind"] = true
	h := dialRuntime(t, n, hello)
	h.mu.Lock()
	h.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.rewind" {
			return map[string]any{"prompt": "example", "input_cleared": true}, nil
		}
		return nil, &rpc.Error{Code: "unsupported", Message: "unsupported"}
	}
	h.mu.Unlock()
	_ = h.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": "rewind-example", "status": "idle"}}})
	waitFor(t, "rewind session listed", func() bool { _, ok := listed(t, n)["rewind-example"]; return ok })
	s := listed(t, n)["rewind-example"]
	if s.Capabilities.Rewind == nil || !*s.Capabilities.Rewind || s.Capabilities.RewindCode == nil || *s.Capabilities.RewindCode {
		t.Fatal("runtime rewind capabilities")
	}
	res, err := n.rewind(context.Background(), s.SessionID, rewindOpts{Prompt: "example", Occurrence: 1, Restore: RestoreConversation})
	if err != nil || res["input_cleared"] != true || len(h.got("session.rewind")) != 1 {
		t.Fatalf("runtime dispatch: %v %v", res, err)
	}
	if _, err := n.rewind(context.Background(), s.SessionID, rewindOpts{Prompt: "example", Occurrence: 1, Restore: RestoreCodeAndConv}); err == nil || len(h.got("session.rewind")) != 1 {
		t.Fatal("file rewind reached a conversation-only runtime")
	}

	// A row narrows the runtime's rewind for its own session, and offers the files with it (Paseo: what its provider can).
	_ = h.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": "rewind-example", "status": "idle", "capabilities": map[string]any{"rewind": true, "rewind_code": true}},
		{"session_id": "rewind-none", "status": "idle", "capabilities": map[string]any{"rewind": false, "rewind_code": true}},
	}})
	waitFor(t, "rows with their own rewind", func() bool { _, ok := listed(t, n)["rewind-none"]; return ok })
	rows := listed(t, n)
	if c := rows["rewind-example"].Capabilities; !*c.Rewind || c.RewindCode == nil || !*c.RewindCode {
		t.Fatal("a row offering the files with its rewind")
	}
	if c := rows["rewind-none"].Capabilities; *c.Rewind || *c.RewindCode {
		t.Fatal("a row without rewind offers none, files included")
	}
	if _, err := n.rewind(context.Background(), "rewind-example", rewindOpts{Prompt: "example", Occurrence: 1, Restore: RestoreCodeAndConv}); err != nil || len(h.got("session.rewind")) != 2 {
		t.Fatalf("file rewind on a row offering it: %v", err)
	}
	if _, err := n.rewind(context.Background(), "rewind-none", rewindOpts{Prompt: "example", Occurrence: 1, Restore: RestoreConversation}); err == nil || len(h.got("session.rewind")) != 2 {
		t.Fatal("rewind reached a row without it")
	}
}

func TestCodexOrdinaryPaginatedHistoryKeepsItsRollout(t *testing.T) {
	n := remoteTestNode(t)
	home := n.codexHome()
	id := paginatedCodex(t, n, home, remoteRaw, []historyTurn{{thread: remoteRaw, id: "a", ordinal: 0, status: "completed", items: [][2]string{userItem("a", "Indexed input")}}})
	src, _ := n.codexSource(id)
	file, err := n.file(id)
	if err != nil {
		t.Fatal(err)
	}
	if file.Where() != src.path {
		t.Fatalf("ordinary rollout replaced by %s", file.Where())
	}
	if _, err := os.Stat(n.codexAppHistoryFile(src)); !os.IsNotExist(err) {
		t.Fatalf("ordinary history was materialized: %v", err)
	}
}

func TestCodexRewindDismissesPendingPlan(t *testing.T) {
	for _, tc := range []struct {
		name          string
		legacy        bool
		failRevert    bool
		failAfterSync bool
	}{
		{name: "revert"},
		{name: "rollback", legacy: true},
		{name: "failed_revert_keeps_plan", failRevert: true},
		{name: "post_revert_sync_error_dismisses_plan", failAfterSync: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := remoteTestNode(t)
			hub := withFakeHub(t, n)
			answers := make(chan proto.Resolution, 1)
			t.Cleanup(func() { close(answers) })
			hub.mu.Lock()
			hub.answer = func(proto.Interaction) proto.Resolution { return <-answers }
			hub.mu.Unlock()

			home := t.TempDir()
			turns := []historyTurn{
				{thread: remoteRaw, id: "a", ordinal: 0, status: "completed", items: [][2]string{userItem("ua", "first"), answerItem("aa", "First answer")}},
				{thread: remoteRaw, id: "planning", ordinal: 1, status: "completed", items: [][2]string{userItem("up", "plan this"), answerItem("ap", "Plan proposed")}},
			}
			id := paginatedCodex(t, n, home, remoteRaw, turns)
			f, c := connectRemoteFixture(t, n, home, "rewind-plan", remoteRaw)
			if err := n.attachCodex(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			if !n.canRewindCodex(id) {
				t.Fatal("paginated native history was not supported")
			}

			reverted := false
			f.mu.Lock()
			if tc.legacy {
				f.reject, f.rejectCode = "thread/revert", -32601
			} else if tc.failRevert {
				f.reject, f.rejectCode = "thread/revert", -32000
			}
			f.response = func(method string, p map[string]any) (any, bool) {
				switch method {
				case "thread/turns/list":
					rows := make([]codexRewindTurn, 0, len(turns))
					for _, turn := range turns {
						prompt := map[string]string{"a": "first", "planning": "plan this"}[turn.id]
						rows = append(rows, rewindTurn(turn.id, prompt))
					}
					if tc.failAfterSync && reverted {
						// Return a mismatched turn list so post-revert verification fails after thread/revert succeeded.
						return map[string]any{"data": append(rows, rewindTurn("extra", "concurrent"))}, true
					}
					return map[string]any{"data": rows}, true
				case "thread/revert", "thread/rollback":
					reverted = true
					turns = turns[:1]
					writeCodexHistory(t, home, turns)
					return map[string]any{}, true
				}
				return nil, false
			}
			f.mu.Unlock()

			codexRemotePendingPlan(t, c, hub)
			if !n.activeAsks.Active(id) {
				t.Fatal("expected pending plan card to be active before rewind")
			}

			after := 0
			_, err := n.rewind(t.Context(), id, rewindOpts{Prompt: "plan this", Occurrence: 1, PromptsAfter: &after, Restore: RestoreConversation})
			if tc.failRevert {
				if err == nil || f.count("thread/revert") != 1 {
					t.Fatalf("expected rewind to fail at thread/revert, got err=%v count=%d", err, f.count("thread/revert"))
				}
				if !n.activeAsks.Active(id) {
					t.Fatal("failed rewind dismissed the pending plan card")
				}
				c.mu.Lock()
				plan := c.threads[remoteRaw].plan
				c.mu.Unlock()
				if plan == nil {
					t.Fatal("failed rewind cleared the pending plan")
				}
				answers <- proto.Resolution{Cancel: true}
				waitFor(t, "canceled plan card cleared", func() bool { return !n.activeAsks.Active(id) })
				return
			}
			if tc.failAfterSync {
				if err == nil {
					t.Fatal("expected rewind to fail when post-revert readback mismatches")
				}
			} else if err != nil {
				t.Fatalf("rewind failed: %v", err)
			}
			waitFor(t, "plan card withdrawn after rewind", func() bool { return !n.activeAsks.Active(id) })
			c.mu.Lock()
			plan := c.threads[remoteRaw].plan
			c.mu.Unlock()
			if plan != nil {
				t.Fatal("rewind retained the pending plan")
			}
			yes := true
			answers <- proto.Resolution{Approve: &yes}
			if f.count("thread/prepareApprovedPlan") != 0 || f.count("turn/start") != 0 || f.count("turn/steer") != 0 {
				t.Fatal("late approval continued a plan from a rewound turn")
			}
		})
	}
}

func TestCodexRewindTargetItemIDAndFreshExpectedHistory(t *testing.T) {
	setupPaginatedContinuation := func(t *testing.T, n *Node, home string, turns []historyTurn) string {
		t.Helper()
		id := paginatedCodex(t, n, home, remoteRaw, turns)
		src, _ := n.codexSource(id)
		segment := strings.TrimSuffix(src.path, ".jsonl") + "_" + remoteOther + ".jsonl"
		header := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"history_base":{"thread_id":%q,"end_ordinal_exclusive":100}}}`+"\n", remoteRaw, remoteRaw)
		if err := os.WriteFile(segment, []byte(header), 0o600); err != nil {
			t.Fatal(err)
		}
		writeCodexApp(t, home, home, fmt.Sprintf("UPDATE threads SET rollout_path = '%s'", segment))
		invalidateCodexPaginated(home)
		return id
	}

	t.Run("rejects stale expected_history after canonical refresh before thread/revert", func(t *testing.T) {
		n := remoteTestNode(t)
		home := t.TempDir()
		f, _ := connectRemoteFixture(t, n, home, "rewind-stale", remoteRaw)
		turns := []historyTurn{
			{thread: remoteRaw, id: "a", ordinal: 0, status: "completed", items: [][2]string{userItem("ua", "first"), answerItem("aa", "First answer")}},
			{thread: remoteRaw, id: "b", ordinal: 1, status: "completed", items: [][2]string{userItem("ub", "second"), answerItem("ab", "Second answer")}},
		}
		id := setupPaginatedContinuation(t, n, home, turns)
		before, err := n.file(id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := before.Refresh(); err != nil {
			t.Fatal(err)
		}
		staleHistory := before.End().History
		if staleHistory == "" {
			t.Fatal("expected non-empty initial history token")
		}
		itemsBefore, _, _ := before.Page(0, 100)
		var firstTargetID string
		for _, it := range itemsBefore {
			if it.Role == "user" && it.Text == "first" {
				firstTargetID = it.ID
				break
			}
		}
		if firstTargetID == "" {
			t.Fatalf("could not locate first user item id in %+v", itemsBefore)
		}

		advanced := false
		f.mu.Lock()
		f.response = func(method string, p map[string]any) (any, bool) {
			switch method {
			case "thread/read":
				if !advanced {
					// Simulate a concurrent rollback/replacement in SQLite after rewind() entered rewindCodex:
					// turn "b" is replaced by "b2", causing refreshCodexAppHistory to rewrite canonical history
					// with a new Span.History token.
					advanced = true
					turns = []historyTurn{
						turns[0],
						{
							thread: remoteRaw, id: "b2", ordinal: 1, status: "completed",
							items: [][2]string{userItem("ub2", "replaced second"), answerItem("ab2", "Replaced answer")},
						},
					}
					writeCodexHistory(t, home, turns)
				}
				return map[string]any{"thread": map[string]any{
					"id":     remoteRaw,
					"status": map[string]any{"type": "idle"},
				}}, true
			case "thread/turns/list":
				rows := make([]codexRewindTurn, 0, len(turns))
				for _, turn := range turns {
					prompt := map[string]string{"a": "first", "b": "second", "b2": "replaced second"}[turn.id]
					rows = append(rows, rewindTurn(turn.id, prompt))
				}
				return map[string]any{"data": rows}, true
			case "thread/revert", "thread/rollback":
				turns = turns[:0]
				writeCodexHistory(t, home, turns)
				return map[string]any{}, true
			}
			return nil, false
		}
		f.mu.Unlock()

		_, err = n.rewind(t.Context(), id, rewindOpts{
			TargetItemID:    firstTargetID,
			ExpectedHistory: staleHistory,
			Restore:         RestoreConversation,
		})
		if got := rewindCode(t, err); got != rewindMismatch {
			t.Fatalf("stale expected_history code = %q (%v), want %q", got, err, rewindMismatch)
		}
		if f.count("thread/revert") != 0 || f.count("thread/rollback") != 0 {
			t.Fatalf("native revert ran despite stale expected_history: revert=%d rollback=%d", f.count("thread/revert"), f.count("thread/rollback"))
		}
	})

	t.Run("resolves target_item_id when prompt is set with occurrence 0", func(t *testing.T) {
		n := remoteTestNode(t)
		home := t.TempDir()
		f, _ := connectRemoteFixture(t, n, home, "rewind-target-id", remoteRaw)
		turns := []historyTurn{
			{thread: remoteRaw, id: "a", ordinal: 0, status: "completed", items: [][2]string{userItem("ua", "first"), answerItem("aa", "First answer")}},
			{thread: remoteRaw, id: "b", ordinal: 1, status: "completed", items: [][2]string{userItem("ub", "second"), answerItem("ab", "Second answer")}},
		}
		id := setupPaginatedContinuation(t, n, home, turns)
		before, err := n.file(id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := before.Refresh(); err != nil {
			t.Fatal(err)
		}
		itemsBefore, _, _ := before.Page(0, 100)
		var secondTargetID string
		for _, it := range itemsBefore {
			if it.Role == "user" && it.Text == "second" {
				secondTargetID = it.ID
				break
			}
		}
		if secondTargetID == "" {
			t.Fatalf("could not locate second user item id in %+v", itemsBefore)
		}

		f.mu.Lock()
		f.response = func(method string, p map[string]any) (any, bool) {
			switch method {
			case "thread/turns/list":
				rows := make([]codexRewindTurn, 0, len(turns))
				for _, turn := range turns {
					prompt := map[string]string{"a": "first", "b": "second"}[turn.id]
					rows = append(rows, rewindTurn(turn.id, prompt))
				}
				return map[string]any{"data": rows}, true
			case "thread/revert", "thread/rollback":
				turns = turns[:1]
				writeCodexHistory(t, home, turns)
				return map[string]any{}, true
			}
			return nil, false
		}
		f.mu.Unlock()

		res, err := n.rewind(t.Context(), id, rewindOpts{
			TargetItemID:    secondTargetID,
			Prompt:          "second",
			Occurrence:      0,
			ExpectedHistory: before.End().History,
			Restore:         RestoreConversation,
		})
		if err != nil || res["prompt"] != "second" || f.count("thread/revert") != 1 {
			t.Fatalf("rewind with target_item_id + prompt + occurrence=0: res=%v err=%v revert=%d", res, err, f.count("thread/revert"))
		}
	})
}

// A Codex service that is recognized but whose revert call fails must keep the service error: the node must not
// degrade to typing /rewind into a terminal. There is no pane bound to the session here, so any fallback would fail
// with the terminal-unsupported error instead of the revert failure.
func TestCodexRewindServiceFailureDoesNotDegradeToKeys(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, _ := connectRemoteFixture(t, n, home, "rewind-fail", remoteRaw)
	turns := []historyTurn{
		{thread: remoteRaw, id: "a", ordinal: 0, status: "completed", items: [][2]string{userItem("ua", "first"), answerItem("aa", "First answer")}},
		{thread: remoteRaw, id: "b", ordinal: 1, status: "completed", items: [][2]string{userItem("ub", "second"), answerItem("ab", "Second answer")}},
	}
	id := paginatedCodex(t, n, home, remoteRaw, turns)
	f.mu.Lock()
	f.reject, f.rejectCode, f.rejectMessage = "thread/revert", -32000, "revert unavailable"
	f.response = func(method string, _ map[string]any) (any, bool) {
		if method == "thread/turns/list" {
			rows := []codexRewindTurn{rewindTurn("a", "first"), rewindTurn("b", "second")}
			return map[string]any{"data": rows}, true
		}
		return nil, false
	}
	f.mu.Unlock()
	after := 0
	_, err := n.rewind(context.Background(), id, rewindOpts{
		Prompt: "second", Occurrence: 1, PromptsAfter: &after, Restore: RestoreConversation,
	})
	if err == nil {
		t.Fatal("expected the Codex revert failure to be returned")
	}
	if !strings.Contains(err.Error(), "revert unavailable") {
		t.Fatalf("want the service failure, got %v", err)
	}
	if f.count("thread/revert") != 1 {
		t.Fatalf("revert calls = %d, want 1", f.count("thread/revert"))
	}
}
