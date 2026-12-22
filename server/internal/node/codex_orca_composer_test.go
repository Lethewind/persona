//go:build !node_shard || node_codex

package node

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

func writeOrcaCodexRollout(t *testing.T, home, cwd string, lines ...string) string {
	t.Helper()
	day := time.Now()
	dir := filepath.Join(home, ".codex", "sessions", day.Format("2006"), day.Format("01"), day.Format("02"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	meta := fmt.Sprintf(`{"timestamp":"2026-11-01T13:40:00.000Z","type":"session_meta","payload":{"id":"%s","cwd":%q,"cli_version":"0.167.0"}}`, cxID, cwd)
	all := append([]string{meta}, lines...)
	path := filepath.Join(dir, "rollout-2026-11-01T21-40-06-"+cxID+".jsonl")
	if err := os.WriteFile(path, []byte(cxToday(strings.Join(all, "\n"))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func assertCodexLiveWritable(t *testing.T, n *Node, wantPane string) {
	t.Helper()
	// Use sessionList directly so asserting does not trigger another refreshHosts call.
	m := byID(n.sessionList(context.Background(), false))
	row, ok := m[cxID]
	if !ok {
		t.Fatalf("codex session %s missing from sessionList: %+v", cxID, m)
	}
	if row.PaneID != wantPane {
		t.Fatalf("codex session PaneID=%q SourceKind=%q Status=%q, want live PaneID=%q", row.PaneID, row.SourceKind, row.Status, wantPane)
	}
	if row.SourceKind != "" {
		t.Fatalf("live codex session regressed to SourceKind=%q", row.SourceKind)
	}
	if row.Capabilities == nil || !row.Capabilities.Send {
		t.Fatalf("live codex session became read-only: caps=%+v", row.Capabilities)
	}
}

// Delaying an older empty terminal-host snapshot until after a newer live snapshot commits
// must never overwrite the live Codex binding with read-only history or a stale layout (#2133).
func TestRefreshHostsDropsStaleOutOfOrderOrcaSnapshot(t *testing.T) {
	ctx := context.Background()
	n, _, o, procs, home := orcaNode(t)
	writeOrcaCodexRollout(t, home, orcaCwd, cxUserLine("hello"))

	codexTerm := orcaTerm("term_1", "tab1", "leaf1", "codex")
	procs.set("tab1:leaf1", orcaProc{pid: 5151, agent: "codex"})
	n.mu.Lock()
	n.panes["orca:tab1:leaf1"] = cxID
	n.mu.Unlock()
	o.SetWorktrees(orcarttest.Worktree("repo::"+orcaCwd, orcaCwd, "refs/heads/feature-x",
		orcarttest.Agent("tab1:leaf1", "codex", "done")))

	// Prime layout cache so the delayed snapshot performs a single terminal.list call.
	o.SetTerminals()
	if err := n.refreshHosts(ctx); err != nil {
		t.Fatalf("prime refreshHosts: %v", err)
	}

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var listCalls atomic.Int32
	var termClosed atomic.Bool
	o.Handle("terminal.list", func(map[string]any) any {
		if listCalls.Add(1) == 1 {
			close(firstStarted)
			<-releaseFirst
			return map[string]any{"terminals": []any{}}
		}
		if termClosed.Load() {
			return map[string]any{"terminals": []any{}}
		}
		return map[string]any{"terminals": []any{codexTerm}}
	})

	errCh := make(chan error, 1)
	go func() {
		errCh <- n.refreshHosts(ctx)
	}()
	<-firstStarted

	// Newer live snapshot arrives and commits while snapshot #1 is still delayed.
	if err := n.refreshHosts(ctx); err != nil {
		t.Fatalf("newer refreshHosts: %v", err)
	}
	assertCodexLiveWritable(t, n, "orca:tab1:leaf1")

	// Release the older delayed empty snapshot: it must be dropped as stale.
	close(releaseFirst)
	if err := <-errCh; err != nil {
		t.Fatalf("older refreshHosts returned unexpected error: %v", err)
	}
	assertCodexLiveWritable(t, n, "orca:tab1:leaf1")

	n.mu.Lock()
	paneCount := len(n.layouts[host.Orca].panes)
	n.mu.Unlock()
	if paneCount != 1 {
		t.Fatalf("orca layout panes=%d after stale snapshot, want 1", paneCount)
	}

	// A genuinely newer empty snapshot must still apply once the terminal actually closes.
	termClosed.Store(true)
	o.SetWorktrees()
	procs.set("tab1:leaf1")
	if err := n.refreshHosts(ctx); err != nil {
		t.Fatalf("subsequent empty refreshHosts: %v", err)
	}
	n.mu.Lock()
	_, stillLive := n.agents[cxID]
	afterPaneCount := len(n.layouts[host.Orca].panes)
	n.mu.Unlock()
	if stillLive || afterPaneCount != 0 {
		t.Fatalf("newer empty snapshot did not apply: stillLive=%v panes=%d", stillLive, afterPaneCount)
	}
}

// A delayed strict pane refresh must also yield to a newer snapshot instead of clobbering it (#2133).
func TestRefreshHostForPaneStrictDropsStaleSnapshot(t *testing.T) {
	ctx := context.Background()
	n, _, o, procs, home := orcaNode(t)
	writeOrcaCodexRollout(t, home, orcaCwd, cxUserLine("hello"))

	codexTerm := orcaTerm("term_1", "tab1", "leaf1", "codex")
	procs.set("tab1:leaf1", orcaProc{pid: 5152, agent: "codex"})
	n.mu.Lock()
	n.panes["orca:tab1:leaf1"] = cxID
	n.mu.Unlock()
	o.SetWorktrees(orcarttest.Worktree("repo::"+orcaCwd, orcaCwd, "refs/heads/feature-x",
		orcarttest.Agent("tab1:leaf1", "codex", "done")))

	// Prime the layout cache so the delayed call issues a single terminal.list.
	o.SetTerminals()
	h := n.hosts.Get(host.Orca)
	if err := n.refreshHosts(ctx, h); err != nil {
		t.Fatalf("prime refreshHosts: %v", err)
	}

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var listCalls atomic.Int32
	o.Handle("terminal.list", func(map[string]any) any {
		if listCalls.Add(1) == 1 {
			close(firstStarted)
			<-releaseFirst
			return map[string]any{"terminals": []any{}}
		}
		return map[string]any{"terminals": []any{codexTerm}}
	})

	errCh := make(chan error, 1)
	go func() {
		errCh <- n.refreshHostForPaneStrict(ctx, h, "orca:tab1:leaf1")
	}()
	<-firstStarted

	if err := n.refreshHosts(ctx, h); err != nil {
		t.Fatalf("newer refreshHosts: %v", err)
	}
	assertCodexLiveWritable(t, n, "orca:tab1:leaf1")

	close(releaseFirst)
	if err := <-errCh; err != nil {
		t.Fatalf("older strict refresh returned unexpected error: %v", err)
	}
	assertCodexLiveWritable(t, n, "orca:tab1:leaf1")

	oh := h.(*orcaHost)
	before := listCalls.Load()
	cachedTerm, err := oh.Terminal(t.Context(), "tab1:leaf1", false)
	if err != nil {
		t.Fatal(err)
	}
	if cachedTerm.Handle != "term_1" || listCalls.Load() != before {
		t.Fatalf("stale terminal.list clobbered orcaHost.terms cache: %+v", cachedTerm)
	}
}

// setAgentsAtGen must refuse to commit when a newer hostAgents generation has already been published (#2133).
func TestSetAgentsAtGenDropsSupersededCommit(t *testing.T) {
	n, _, _ := herdrNode(t)
	n.mu.Lock()
	epoch := n.engEpoch
	n.agentsGen, n.agentsCommitted = 2, 2
	n.agents[cxID] = host.Agent{Agent: "codex", PaneID: "orca:tab1:leaf1", Cwd: orcaCwd}
	n.mu.Unlock()

	committed, epochChanged := n.setAgentsAtGen(nil, epoch, 1, map[string]bool{host.Orca: true})
	if committed || epochChanged {
		t.Fatalf("superseded gen committed=%v epochChanged=%v, want false, false", committed, epochChanged)
	}
	n.mu.Lock()
	got := n.agents[cxID]
	n.mu.Unlock()
	if got.PaneID != "orca:tab1:leaf1" {
		t.Fatalf("superseded setAgentsAtGen overwrote newer live binding: %+v", got)
	}
}

// A merge taken before a newer one that is still running commits: dropped for it, its refresh's caller would read the
// agents from before both, none right after an engine switch (#17826). The newer one, written next, still wins, and
// the older one after it is dropped.
func TestSetAgentsAtGenCommitsBeforeANewerRunningMerge(t *testing.T) {
	n, _, _ := herdrNode(t)
	n.mu.Lock()
	epoch := n.engEpoch
	n.agentsGen = 2 // merges 1 and 2 are taken; neither is written
	n.agents[cxID] = host.Agent{Agent: "codex", PaneID: "orca:tab1:leaf1", Cwd: orcaCwd}
	n.mu.Unlock()
	heard := map[string]bool{host.Orca: true}

	if committed, changed := n.setAgentsAtGen(nil, epoch, 1, heard); !committed || changed {
		t.Fatalf("merge 1 before a running merge 2: committed=%v epochChanged=%v, want true, false", committed, changed)
	}
	if _, ok := n.agent(cxID); ok {
		t.Fatal("merge 1 did not replace the agents from before it")
	}
	if committed, _ := n.setAgentsAtGen(nil, epoch, 2, heard); !committed {
		t.Fatal("merge 2 after merge 1 was dropped")
	}
	if committed, changed := n.setAgentsAtGen(nil, epoch, 1, heard); committed || changed {
		t.Fatalf("merge 1 after merge 2: committed=%v epochChanged=%v, want false, false", committed, changed)
	}
}

// A refresh whose snapshot a newer one superseded, while that newer one is still merging, returns with the newer
// snapshot's agents listed, never its own older ones: its caller (sessions.list, the list engine.use sends) reads the
// agents next, and before #17826 it got the ones from before both refreshes, none right after an engine switch.
func TestRefreshHostsSupersededSnapshotListsTheNewerOne(t *testing.T) {
	ctx := context.Background()
	n, _, o, procs, home := orcaNode(t)
	writeOrcaCodexRollout(t, home, orcaCwd, cxUserLine("hello"))
	procs.set("tab1:leaf1", orcaProc{pid: 5153, agent: "codex"})
	n.mu.Lock()
	n.panes["orca:tab1:leaf1"] = cxID
	n.mu.Unlock()
	o.SetWorktrees(orcarttest.Worktree("repo::"+orcaCwd, orcaCwd, "refs/heads/feature-x",
		orcarttest.Agent("tab1:leaf1", "codex", "done")))
	o.SetTerminals() // nothing listed yet; the layout cache primed, so the older refresh lists once
	if err := n.refreshHosts(ctx); err != nil {
		t.Fatalf("prime refreshHosts: %v", err)
	}

	codexTerm := orcaTerm("term_1", "tab1", "leaf1", "codex")
	olderStarted, releaseOlder := make(chan struct{}), make(chan struct{})
	var listCalls atomic.Int32
	o.Handle("terminal.list", func(map[string]any) any {
		if listCalls.Add(1) == 1 {
			close(olderStarted)
			<-releaseOlder
			return map[string]any{"terminals": []any{}}
		}
		return map[string]any{"terminals": []any{codexTerm}}
	})
	errCh := make(chan error, 1)
	go func() { errCh <- n.refreshHosts(ctx) }()
	<-olderStarted

	// A newer refresh's first half (refreshHostInventoryWithFailures): its snapshot is in hostAgents and its merge is
	// taken, not yet written.
	h := n.hosts.Get(host.Orca)
	n.mu.Lock()
	epoch, seq := n.engEpoch, n.nextHostSnapSeqLocked(host.Orca)
	n.mu.Unlock()
	agents, _, err := n.lookAtSnapshot(ctx, h, epoch, seq, false, "")
	if err != nil || len(agents) == 0 {
		t.Fatalf("newer snapshot: %v, %d agents", err, len(agents))
	}
	n.mu.Lock()
	n.hostAgentsSeq[host.Orca], n.hostAgents[host.Orca] = seq, agents
	n.agentsGen++
	n.mu.Unlock()

	close(releaseOlder)
	if err := <-errCh; err != nil {
		t.Fatalf("older refreshHosts: %v", err)
	}
	assertCodexLiveWritable(t, n, "orca:tab1:leaf1")
	n.mu.Lock()
	kept := len(n.hostAgents[host.Orca])
	n.mu.Unlock()
	if kept == 0 {
		t.Fatal("the older empty snapshot replaced the newer one in hostAgents")
	}
}

// Orca can return the paste as a separate draft (#2133) or inline above
// the status row once Codex hides its shortcuts hint (#33588).
func TestOrcaCodexAsyncQuestionActiveFooterAndPasteConfirmation(t *testing.T) {
	oldStep, oldPoll, oldConfirm := codexStep, codexPoll, codexConfirm
	codexStep, codexPoll, codexConfirm = 5*time.Millisecond, 10*time.Millisecond, time.Second
	t.Cleanup(func() { codexStep, codexPoll, codexConfirm = oldStep, oldPoll, oldConfirm })

	const active = "• Working (12s • esc to interrupt) · 1 background terminal running\n\n" +
		"• Queued follow-up inputs\n  ? 1 question\n    ⇧← to answer\n\n›\n" +
		"  GPT-6.1-Sol xhigh · /work/repo · feature-x\n  tab to queue message · 92% context left"
	const status = "  GPT-6 high · ~/work/project · Banner"
	const idle = "› Ask Codex to do anything\n" + status + "\n  ← for agents · ? for shortcuts"
	for _, tc := range []struct {
		name        string
		working     bool
		queued      bool
		draft       string
		wrongAnswer bool
	}{
		{name: "active_turn_footer_and_numbered_paste_chip", working: true},
		{name: "orca_genuine_draft_is_protected", working: true, draft: "half typed answer"},
		{name: "idle_direct"},
		{name: "idle_queued", queued: true},
		{name: "idle_different_reply", queued: true, wrongAnswer: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, initial := "done", idle
			if tc.working {
				state, initial = "working", active
			}
			n, _, o, procs, home := orcaNode(t)
			rollout := writeOrcaCodexRollout(t, home, orcaCwd, cxAsyncCall, cxAsyncOut)
			o.SetTerminals(orcaTerm("term_1", "tab1", "leaf1", "codex"))
			o.SetWorktrees(orcarttest.Worktree("repo::"+orcaCwd, orcaCwd, "refs/heads/feature-x",
				orcarttest.Agent("tab1:leaf1", "codex", state)))
			procs.set("tab1:leaf1", orcaProc{pid: 5153, agent: "codex"})
			n.mu.Lock()
			n.panes["orca:tab1:leaf1"] = cxID
			n.mu.Unlock()
			if err := n.refreshHosts(t.Context()); err != nil {
				t.Fatal(err)
			}
			assertCodexLiveWritable(t, n, "orca:tab1:leaf1")
			o.Reset()
			o.SetBoxScreen("term_1", initial, tc.draft)
			card := onlyCard(t, n)
			if tc.queued && !card.ix.CanQueueAnswer {
				t.Fatal("expected a queueable question")
			}
			answer := proto.Resolution{Answers: map[string]string{"Which color should the banner be?": "Blue"}}
			msg, err := codexReplyText(&card, answer)
			if err != nil {
				t.Fatal(err)
			}
			o.Handle("terminal.send", func(p map[string]any) any {
				text := str(p["text"])
				switch text {
				case pasteStart + msg + pasteEnd:
					switch {
					case tc.working:
						o.SetBoxScreen("term_1", active, fmt.Sprintf("[Pasted Content %d chars] #2", len([]rune(msg))))
					case tc.wrongAnswer:
						o.SetScreen("term_1", "› "+strings.Replace(msg, "Blue", "Red", 1))
					default:
						wrapped := strings.Replace(msg, "the banner", "the\n  banner", 1)
						o.SetScreen("term_1", "› "+wrapped+"\n"+status)
					}
				case "\r":
					appendLine(t, rollout, cxUserLine(msg))
					o.SetScreen("term_1", initial)
				}
				return map[string]any{"send": map[string]any{"handle": "term_1", "accepted": true, "bytesWritten": len(text)}}
			})
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			err = n.codexAnswerAtDelivery(ctx, cxID, card.ix.ID, card.ix.CreatedAt, answer, tc.queued, tc.queued)
			w := orcaWritten(o)
			switch {
			case tc.draft != "":
				if refusalCode(err) != screen.InputDraft || len(w) != 0 {
					t.Fatalf("expected draft refusal without writes, got %q, %v", w, err)
				}
			case tc.wrongAnswer:
				if !maybeDelivered(err) || len(w) != 1 || w[0] != pasteStart+msg+pasteEnd {
					t.Fatalf("expected an unconfirmed paste without Enter, got %q, %v", w, err)
				}
			default:
				if err != nil || len(w) != 2 || w[0] != pasteStart+msg+pasteEnd || w[1] != "\r" {
					t.Fatalf("expected one paste and one Enter, got %q, %v", w, err)
				}
				if cards := n.codexCardsNow(ctx, cxID); len(cards) != 0 {
					t.Fatalf("question still open after answer: %+v", cards)
				}
			}
		})
	}
}
