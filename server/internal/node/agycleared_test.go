//go:build !node_shard || node_agy

package node

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
)

// After session.clear restarts an Antigravity pane, the cleared set of pane suppresses the
// previous conversation until the terminal host refreshes. Companion stop, cross-pane
// contention, raw attribution, presence enrichment, and subagent resolution must all
// honor the cleared set of pane so the old conversation cannot kill or block the fresh pane.

// bindAgyReported has pane, listed by herdr with nothing of its own to say, bound to the conversation its hook reported.
func bindAgyReported(t *testing.T, n *Node, pane string) {
	t.Helper()
	row := host.Agent{Agent: agyAgent, PaneID: pane}
	id := otherSession(row)
	seedLiveAgent(n, id, row)
	seedHostAnswer(n, host.Herdr, 0, []host.Agent{row}, nil)
	look, _, ok := n.panes.LookAgy(id, pane)
	if !ok || n.panes.SettleAgy(id, pane, look, panes.NewAgyBinding(look.Pair().Hook(), true, look.Pair())) != panes.AgyTaken {
		t.Fatalf("pane %s did not take its reported conversation", pane)
	}
}

func TestAgyClearedDoesNotAttributeCompanionStop(t *testing.T) {
	withAgyPresenceHooks(t, func(string) agyLockState { return agyLockMissing }, nil)
	n, f, home := herdrNode(t)
	// Stale snapshot still carries agyTestID for agyTestPane even after /clear moved the pane on.
	f.reply("session.snapshot", snapshot(nil, nil, []any{agyTestAgent(agyTestPane, home, agyTestID)}, nil))
	listSessions(t, n)
	f.reset()

	seedAgyCleared(n, agyTestPane, agyTestID)
	seedAgyReport(n, agyTestPane, panes.NewAgyReport(agyTestID, "", "", time.Now()))

	_, err := request(t, n, "session.stop", map[string]any{"session_id": agyCompanionStopID})
	if code, _ := refusalOf(t, err); code != codeNotFound {
		t.Fatalf("cleared pane stop code = %q err=%v, want %s", code, err, codeNotFound)
	}
	if keys := f.trace("pane.send_keys"); len(keys) != 0 {
		t.Fatalf("stopping cleared old conversation must not Ctrl+C fresh pane: %v", keys)
	}
}

func TestAgyClearedFreshHookDoesNotVetoCompanionStopNotFound(t *testing.T) {
	withAgyPresenceHooks(t, func(string) agyLockState { return agyLockMissing }, nil)
	n, _, _ := herdrNode(t)
	seedAgyCleared(n, "w1:p9", agyTestID)
	seedAgyReport(n, "w1:p9", panes.NewAgyReport(agyTestID, "", "", time.Now()))

	_, err := request(t, n, "session.stop", map[string]any{"session_id": agyCompanionStopID})
	if code, _ := refusalOf(t, err); code != codeNotFound {
		t.Fatalf("cleared pane late hook stop code = %q err=%v, want %s", code, err, codeNotFound)
	}
}

func TestAgyClearedDoesNotContestOtherPane(t *testing.T) {
	n, f, home := herdrNode(t)
	const secondPane = "w1:p2"
	f.reply("session.snapshot", snapshot(nil, nil, []any{
		agyTestAgent(agyTestPane, home, agyTestID),
		agyTestAgent(secondPane, home, agyTestID),
	}, nil))
	listSessions(t, n)

	// Pane 1 was cleared away from agyTestID; pane 2 legitimately opened agyTestID.
	seedAgyCleared(n, agyTestPane, agyTestID)
	seedAgyReport(n, agyTestPane, panes.NewAgyReport(agyTestID, "", "", time.Now()))

	secondRow := otherSession(host.Agent{Agent: agyAgent, PaneID: secondPane})
	if got := n.agyConversation(secondRow, secondPane); got != agyTestID {
		t.Fatalf("pane 2 agyConversation = %q, want %q (cleared pane 1 must not contest)", got, agyTestID)
	}
	if got := n.agyConversation(agyTestRow, agyTestPane); got != "" {
		t.Fatalf("cleared pane 1 agyConversation = %q, want empty", got)
	}
}

func TestAgyClearedDoesNotVetoRawPaneAttribution(t *testing.T) {
	n, f, home := herdrNode(t)
	f.reply("session.snapshot", snapshot(nil, nil, []any{agyTestAgent(agyTestPane, home, agyTestID)}, nil))
	listSessions(t, n)

	seedAgyCleared(n, agyTestPane, agyTestID)
	seedAgyReport(n, agyTestPane, panes.NewAgyReport(agyTestID, "", "", time.Now()))

	if n.agyHasRawPaneAttribution(agyTestID) {
		t.Fatal("agyHasRawPaneAttribution returned true for cleared conversation on pane")
	}
}

func TestAgyClearedSubagentHookDoesNotRebindOrStop(t *testing.T) {
	withAgyPresenceHooks(t, func(string) agyLockState { return agyLockMissing }, nil)
	n, f, home := herdrNode(t)
	const subID = "22222222-3333-4444-8555-666666666666"
	agyTestFile(t, n.agyDataRoot(), agyTestID, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"parent"}`+"\n")
	agyTestFile(t, n.agyDataRoot(), subID, `{"step_index":0,"type":"SYSTEM_MESSAGE","content":"sender=`+agyTestID+`"}`+"\n")

	f.reply("session.snapshot", snapshot(nil, nil, []any{agyTestAgent(agyTestPane, home, "")}, nil))
	listSessions(t, n)
	f.reset()

	seedAgyCleared(n, agyTestPane, agyTestID)
	seedAgyReport(n, agyTestPane, panes.NewAgyReport(subID, "", "", time.Now()))

	if got := n.agyConversation(agyTestRow, agyTestPane); got != "" {
		t.Fatalf("late subagent of cleared parent rebound pane to %q, want empty", got)
	}
	_, err := request(t, n, "session.stop", map[string]any{"session_id": agyCompanionStopID})
	if code, _ := refusalOf(t, err); code != codeNotFound {
		t.Fatalf("late subagent of cleared parent stop code = %q err=%v, want %s", code, err, codeNotFound)
	}
}

type stubAgyPresenceHost struct {
	host.Host
	pids []int
}

func (s stubAgyPresenceHost) Kind() string { return host.Herdr }
func (s stubAgyPresenceHost) PaneProcesses(context.Context, host.PaneRef) ([]int, error) {
	return s.pids, nil
}

func TestAgyClearedAllowsPresenceEnrichmentForFreshSession(t *testing.T) {
	const freshID = "33333333-4444-4555-8666-777777777777"
	oldPresenceOf := agyPresenceOf
	t.Cleanup(func() { agyPresenceOf = oldPresenceOf })
	agyPresenceOf = func(_ context.Context, pid int) string {
		if pid == 4242 {
			return freshID
		}
		return ""
	}

	n, _, home := herdrNode(t)
	seedAgyCleared(n, agyTestPane, agyTestID)
	seedAgyReport(n, agyTestPane, panes.NewAgyReport(agyTestID, "", "", time.Now()))

	agents := []host.Agent{{
		Agent:       agyAgent,
		PaneID:      agyTestPane,
		Cwd:         home,
		AgentStatus: proto.StatusIdle,
		AgentSession: &host.AgentSession{
			Source: "herdr:antigravity_cli",
			Agent:  agyAgent,
			Kind:   "id",
			Value:  agyTestID,
		},
	}}
	n.enrichAgyPresence(context.Background(), stubAgyPresenceHost{pids: []int{4242}}, agents)
	if got := panebind.ReportedConversation(agents[0]); got != freshID {
		t.Fatalf("enrichAgyPresence kept stale cleared conversation %q, want fresh %q", got, freshID)
	}
}

func TestAgyClearedLifecycleCleanup(t *testing.T) {
	n, f, home := herdrNode(t)
	const freshID = "44444444-5555-4666-8777-888888888888"
	agyTestFile(t, n.agyDataRoot(), freshID, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"fresh"}`+"\n")

	// Start with a cleared mark, then move the pane to a verified new conversation.
	seedAgyCleared(n, agyTestPane, agyTestID)

	f.reply("session.snapshot", snapshot(nil, nil, []any{agyTestAgent(agyTestPane, home, freshID)}, nil))
	listSessions(t, n)

	if got := n.agyConversation(agyTestRow, agyTestPane); got != freshID {
		t.Fatalf("fresh conversation = %q, want %q", got, freshID)
	}
	// Refresh once more after binding; cleared mark for the old conversation should be evicted.
	listSessions(t, n)
	stillCleared := len(n.panes.View().AgyClearedSet(agyTestPane)) > 0
	if stillCleared {
		t.Fatal("the cleared conversation was not evicted after pane bound a verified new conversation")
	}

	// Switching to a non-agy agent in the same pane also evicts the cleared conversation.
	seedAgyCleared(n, agyTestPane, agyTestID)
	f.reply("session.snapshot", snapshot(nil, nil, []any{
		agentOf("claude", sidA, proto.StatusIdle, agyTestPane, "w1:t1", "w1", home, ""),
	}, nil))
	listSessions(t, n)
	stillCleared = len(n.panes.View().AgyClearedSet(agyTestPane)) > 0
	if stillCleared {
		t.Fatal("the cleared conversation was not evicted when pane switched to another agent")
	}
}

func TestAgyClearedPreEnrichmentStaleHerdrSurvivesMultipleRefreshes(t *testing.T) {
	const freshID = "55555555-6666-4777-8888-999999999999"
	oldPresenceOf := agyPresenceOf
	t.Cleanup(func() { agyPresenceOf = oldPresenceOf })
	presenceResult := freshID
	agyPresenceOf = func(_ context.Context, _ int) string { return presenceResult }

	n, f, home := herdrNode(t)
	agyTestFile(t, n.agyDataRoot(), freshID, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"fresh"}`+"\n")
	f.reply("pane.process_info", map[string]any{"process_info": map[string]any{"foreground_processes": []any{map[string]any{"pid": 4242, "name": "agy"}}}})
	// Classic herdr keeps reporting the stale pre-clear conversation across refreshes.
	f.reply("session.snapshot", snapshot(nil, nil, []any{agyTestAgent(agyTestPane, home, agyTestID)}, nil))

	seedAgyCleared(n, agyTestPane, agyTestID)

	for round := range 3 {
		listSessions(t, n)
		if got := n.agyConversation(agyTestRow, agyTestPane); got != freshID {
			t.Fatalf("round %d: agyConversation = %q, want %q", round, got, freshID)
		}
		stillCleared := n.panes.View().AgyCleared(agyTestPane, agyTestID)
		if !stillCleared {
			t.Fatalf("round %d: the cleared conversation evicted while classic herdr still reported stale %q", round, agyTestID)
		}
	}

	// Even if presence scan transiently returns empty, stale herdr must still be suppressed.
	presenceResult = ""
	listSessions(t, n)
	if got := n.agyConversation(agyTestRow, agyTestPane); got == agyTestID {
		t.Fatalf("stale cleared conversation %q resurfaced after presence transient miss", got)
	}

	// Once herdr itself moves to freshID, the cleared entry is evicted cleanly.
	f.reply("session.snapshot", snapshot(nil, nil, []any{agyTestAgent(agyTestPane, home, freshID)}, nil))
	listSessions(t, n)
	if got := n.agyConversation(agyTestRow, agyTestPane); got != freshID {
		t.Fatalf("after herdr caught up: agyConversation = %q, want %q", got, freshID)
	}
	listSessions(t, n)
	stillCleared := len(n.panes.View().AgyClearedSet(agyTestPane)) > 0
	if stillCleared {
		t.Fatal("the cleared conversation remained after herdr stopped reporting stale cleared conversation")
	}
}

func TestAgyClearedSurvivesRestartingAndPartialRefreshThenEvictsOnShellQuit(t *testing.T) {
	n, f, home := herdrNode(t)
	seedAgyCleared(n, agyTestPane, agyTestID)

	// Partial refresh for a different host must not evict herdr's cleared entry.
	n.setAgentsAt(nil, 0, map[string]bool{host.Orca: true})
	stillCleared := n.panes.View().AgyCleared(agyTestPane, agyTestID)
	if !stillCleared {
		t.Fatal("partial refresh for orca evicted herdr pane's the cleared conversation")
	}

	// While session.clear is restarting the pane, an empty host snapshot must NOT evict the cleared conversation.
	release, ok := n.switching().Occupy(agyTestRow, proto.Session{SessionID: agyTestRow, Agent: agyAgent, PaneID: agyTestPane})
	if !ok {
		t.Fatal("the row could not be occupied")
	}
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	listSessions(t, n)
	stillCleared = n.panes.View().AgyCleared(agyTestPane, agyTestID)
	if !stillCleared {
		t.Fatal("empty snapshot during restarting session.clear prematurely evicted the cleared conversation")
	}
	release()

	// Once the user quits agy back to a bare shell (not restarting, herdr answered with no agy row),
	// the cleared conversation is evicted so a manual `agy --conversation <old>` in the same pane works again.
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{map[string]any{"id": agyTestPane, "cwd": home}}))
	listSessions(t, n)
	stillCleared = len(n.panes.View().AgyClearedSet(agyTestPane)) > 0
	if stillCleared {
		t.Fatal("the cleared conversation was not evicted after agy quit back to shell")
	}
}

func TestAgyClearedLateHookAndSubagentHookDropped(t *testing.T) {
	n, _, _ := herdrNode(t)
	const freshID = "66666666-7777-4888-8999-aaaaaaaaaaaa"
	const subID = "77777777-8888-4999-8aaa-bbbbbbbbbbbb"
	agyTestFile(t, n.agyDataRoot(), agyTestID, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"old"}`+"\n")
	agyTestFile(t, n.agyDataRoot(), subID, `{"step_index":0,"type":"SYSTEM_MESSAGE","content":"sender=`+agyTestID+`"}`+"\n")

	seedAgyCleared(n, agyTestPane, agyTestID)
	seedAgyReport(n, agyTestPane, panes.NewAgyReport(freshID, "", "", time.Now()))

	// Late hook for the cleared conversation must be dropped without clobbering freshID.
	res := n.agyHookKind(sockRequest{
		Kind:  "agy.hook",
		Pane:  agyTestPane,
		Input: []byte(`{"event":"Stop","conversation":"` + agyTestID + `"}`),
	})
	if res["ok"] != true {
		t.Fatalf("late cleared hook res = %v, want ok=true", res)
	}
	// Late hook for a subagent of the cleared conversation must also be dropped.
	res = n.agyHookKind(sockRequest{
		Kind:  "agy.hook",
		Pane:  agyTestPane,
		Input: []byte(`{"event":"Stop","conversation":"` + subID + `"}`),
	})
	if res["ok"] != true {
		t.Fatalf("late subagent hook res = %v, want ok=true", res)
	}
	got := n.panes.View().AgyReport(agyTestPane).Conversation()
	if got != freshID {
		t.Fatalf("the report of %s = %q after late cleared/subagent hooks, want %q", agyTestPane, got, freshID)
	}
}

func TestAgyClearedUnverifiedFreshEvictionDropHostKindsAndBackToBack(t *testing.T) {
	n, f, home := herdrNode(t)
	const conv2 = "88888888-9999-4aaa-8bbb-cccccccccccc"
	const freshUnverified = "99999999-aaaa-4bbb-8ccc-dddddddddddd"

	// Back-to-back clears suppress both previous conversations simultaneously.
	seedAgyCleared(n, agyTestPane, agyTestID)
	seedAgyCleared(n, agyTestPane, conv2)
	both := n.panes.View().AgyCleared(agyTestPane, agyTestID) && n.panes.View().AgyCleared(agyTestPane, conv2)
	if !both {
		t.Fatal("back-to-back clears did not retain both cleared conversations")
	}

	// Binding an unverified fresh conversation (no transcript file yet) still evicts cleared entries once raw reports move on.
	f.reply("session.snapshot", snapshot(nil, nil, []any{agyTestAgent(agyTestPane, home, freshUnverified)}, nil))
	listSessions(t, n)
	if got := n.agyConversation(agyTestRow, agyTestPane); got != freshUnverified {
		t.Fatalf("unverified fresh agyConversation = %q, want %q", got, freshUnverified)
	}
	listSessions(t, n)
	stillCleared := len(n.panes.View().AgyClearedSet(agyTestPane)) > 0
	if stillCleared {
		t.Fatal("the cleared conversation remained after binding unverified fresh conversation")
	}

	// Removing the host cleans up its cleared entries and pre-enrichment raw snapshots.
	seedAgyCleared(n, agyTestPane, agyTestID)
	seedHostAnswer(n, host.Herdr, 1, nil, map[string]string{agyTestPane: agyTestID})
	n.detachHostViews([]string{host.Herdr})
	stillCleared = len(n.panes.View().AgyClearedSet(agyTestPane)) > 0
	stillRaw := len(slices.Collect(n.panes.View().AgyRawForPane(agyTestPane))) > 0
	if stillCleared || stillRaw {
		t.Fatalf("removed host kept agyCleared=%v hostAgyRaw=%v", stillCleared, stillRaw)
	}
}

func TestAgyClearedRound2EdgeCases(t *testing.T) {
	t.Run("stale setAgentsAtGen row carrying oldConv does not evict agyCleared", func(t *testing.T) {
		n, _, home := herdrNode(t)
		const freshID = "aaaa1111-2222-4333-8444-555555555555"
		seedAgyCleared(n, agyTestPane, agyTestID)
		seedAgyReport(n, agyTestPane, panes.NewAgyReport(freshID, "", "", time.Now()))
		bindAgyReported(t, n, agyTestPane)
		// Newer refresh already updated hostAgents/hostAgyRaw to freshID, while an older merge carries oldConv.
		seedHostAnswer(n, host.Herdr, 1, []host.Agent{{
			Agent: agyAgent, PaneID: agyTestPane, Cwd: home, AgentStatus: proto.StatusIdle,
			AgentSession: &host.AgentSession{Source: "herdr:antigravity_cli", Agent: agyAgent, Kind: "id", Value: freshID},
		}}, map[string]string{agyTestPane: freshID})

		staleAgents := []host.Agent{{
			Agent: agyAgent, PaneID: agyTestPane, Cwd: home, AgentStatus: proto.StatusIdle,
			AgentSession: &host.AgentSession{Source: "herdr:antigravity_cli", Agent: agyAgent, Kind: "id", Value: agyTestID},
		}}
		n.setAgentsAt(staleAgents, 0, map[string]bool{host.Herdr: true})

		stillCleared := n.panes.View().AgyCleared(agyTestPane, agyTestID)
		if !stillCleared {
			t.Fatal("stale setAgentsAtGen publishing oldConv prematurely evicted the cleared conversation")
		}
	})

	t.Run("subagent of cleared parent with missing parent transcript is dropped by hook and agyConversation", func(t *testing.T) {
		n, f, home := herdrNode(t)
		const subMissingParent = "bbbb1111-2222-4333-8444-555555555555"
		// Do NOT write agyTestID's own transcript; only write the subagent's SYSTEM_MESSAGE referencing sender=agyTestID.
		agyTestFile(t, n.agyDataRoot(), subMissingParent, `{"step_index":0,"type":"SYSTEM_MESSAGE","content":"sender=`+agyTestID+`"}`+"\n")

		seedAgyCleared(n, agyTestPane, agyTestID)

		res := n.agyHookKind(sockRequest{
			Kind:  "agy.hook",
			Pane:  agyTestPane,
			Input: []byte(`{"event":"Stop","conversation":"` + subMissingParent + `"}`),
		})
		if res["ok"] != true {
			t.Fatalf("hook res = %v, want ok=true", res)
		}
		hookConv := n.panes.View().AgyReport(agyTestPane).Conversation()
		if hookConv != "" {
			t.Fatalf("hook recorded subagent %q of cleared parent with missing transcript", hookConv)
		}

		// Even if herdr itself reports subMissingParent (or a child listed in cleared parent's transcript),
		// agyConversation must refuse to bind it to the pane.
		f.reply("session.snapshot", snapshot(nil, nil, []any{agyTestAgent(agyTestPane, home, subMissingParent)}, nil))
		listSessions(t, n)
		if got := n.agyConversation(agyTestRow, agyTestPane); got != "" {
			t.Fatalf("agyConversation bound subagent %q of cleared parent, want empty", got)
		}
	})

	t.Run("rememberAgyPanes does not resurrect agyShown for cleared conversation", func(t *testing.T) {
		n, _, _ := herdrNode(t)
		seedAgyCleared(n, agyTestPane, agyTestID)

		n.rememberAgyPanes(map[string]string{agyTestRow: agyTestID}, time.Now())
		n.mu.Lock()
		shown := n.agyShown[agyTestRow]
		n.mu.Unlock()
		if shown.Conversation() != "" {
			t.Fatalf("rememberAgyPanes resurrected cleared agyShown = %q, want empty", shown.Conversation())
		}
	})

	t.Run("back-to-back clear rollback preserves prior clear suppression", func(t *testing.T) {
		n, f, cwd, id := clearAgyNode(t)
		const conv1 = agySwitchConv
		const conv2 = "cccc1111-2222-4333-8444-555555555555"
		agyTestFile(t, n.agyDataRoot(), conv1,
			`{"step_index":0,"type":"USER_INPUT","content":"first"}`+"\n"+
				`{"step_index":1,"type":"PLANNER_RESPONSE","content":"done1"}`+"\n")
		agyTestFile(t, n.agyDataRoot(), conv2,
			`{"step_index":0,"type":"USER_INPUT","content":"second"}`+"\n"+
				`{"step_index":1,"type":"PLANNER_RESPONSE","content":"done2"}`+"\n")

		// Simulate post-Clear-#1 state: conv1 is suppressed in the cleared set of clearPaneID,
		// conv2 is active via Persona hook, while classic herdr still reports stale conv1.
		seedAgyCleared(n, clearPaneID, conv1)
		seedAgyReport(n, clearPaneID, panes.NewAgyReport(conv2, "", "", time.Now()))
		bindAgyReported(t, n, clearPaneID)
		seedHostAnswer(n, host.Herdr, 1, nil, map[string]string{clearPaneID: conv1})

		f.reply("session.snapshot", snapshot(nil, nil, []any{agyAgentRow(proto.StatusIdle, clearPaneID, "w1:t1", "w1", cwd, conv1)}, nil))
		listSessions(t, n)
		if got := n.agyConversation(id, clearPaneID); got != conv2 {
			t.Fatalf("pre-clear2 agyConversation = %q, want %q", got, conv2)
		}

		// Clear #2 fails its fresh start and rolls back to conv2 (while classic herdr STILL reports stale conv1).
		f.after(func(c herdrCall) {
			if c.Method != "pane.send_input" {
				return
			}
			if !strings.Contains(str(c.Params["text"]), "--conversation "+conv2) {
				f.setScreens(clearPaneID, "CLI error: could not start\n", "CLI error: could not start\n")
				return
			}
			f.setScreens(clearPaneID, "? for shortcuts\n", "? for shortcuts\n")
			f.reply("session.snapshot", snapshot(nil, nil, []any{agyAgentRow(proto.StatusIdle, clearPaneID, "w1:t1", "w1", cwd, conv1)}, nil))
			n.agyHookKind(sockRequest{
				Kind:  "agy.hook",
				Pane:  clearPaneID,
				Input: []byte(`{"event":"SessionStart","conversation":"` + conv2 + `"}`),
			})
		})
		checkClearRollback(t, n, f, id)

		conv1Cleared := n.panes.View().AgyCleared(clearPaneID, conv1)
		conv2Cleared := n.panes.View().AgyCleared(clearPaneID, conv2)
		if !conv1Cleared || conv2Cleared {
			t.Fatalf("after clear #2 rollback: conv1Cleared=%v conv2Cleared=%v, want true/false", conv1Cleared, conv2Cleared)
		}
		if got := n.agyConversation(id, clearPaneID); got != conv2 {
			t.Fatalf("after clear #2 rollback agyConversation = %q, want %q", got, conv2)
		}
	})
}

// A clear that comes as a look at the pane is settled ends the conversation with the alias of its row: requests that name
// the row do not reach the conversation left behind once the row is gone.
func TestAgyClearEndsTheAliasOfALookUnderWay(t *testing.T) {
	n := &Node{state: newRecords()}
	a := host.Agent{Agent: agyAgent, PaneID: agyTestPane, AgentSession: &host.AgentSession{Source: "herdr:antigravity_cli", Agent: agyAgent, Kind: "id", Value: agyTestID}}
	seedLiveAgent(n, agyTestRow, a)
	seedHostAnswer(n, host.Herdr, 1, []host.Agent{a}, nil)
	deps := n.paneFSMDeps()
	look, _, ok := deps.Look(agyTestRow, agyTestPane)
	if !ok {
		t.Fatal("nothing to look at")
	}
	n.mu.Lock() // as restartClearedSession has it
	done := crossing(func() { deps.Settle(agyTestRow, agyTestPane, look, panes.NewAgyBinding(agyTestID, true, look.Pair())) })
	n.panes.ClearAgyPane(n.paneGrants(), agyTestPane, agyTestRow, agyTestID)
	delete(n.agyShown, agyTestRow)
	n.mu.Unlock()
	<-done
	deleteLiveAgent(n, agyTestRow)
	if to := n.resolveSessionAlias("session.items", agyTestRow); to != agyTestRow || n.panes.View().AgyBound(agyTestPane) != (panes.AgyBinding{}) {
		t.Fatalf("the cleared row reaches %s, bound to %q", to, n.panes.View().AgyBound(agyTestPane).Conversation())
	}
}

// What a stop goes by is who runs where as it looks, not as its helpers were put together.
func TestAgyCompanionStopLooksAtThePanesNow(t *testing.T) {
	n := &Node{state: newRecords()}
	deps := n.agyCompanionStopDeps()
	seedLiveAgent(n, agyTestRow, host.Agent{Agent: agyAgent, PaneID: agyTestPane})
	seedAgyReport(n, agyTestPane, panes.NewAgyReport(agyTestID, "", "", time.Now()))
	if attributed, _ := agy.CompanionAttributedPanes(deps, agyTestID); len(attributed) != 1 {
		t.Fatalf("the conversation is in %v", attributed)
	}
}
