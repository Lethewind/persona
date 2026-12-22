//go:build !node_shard || node_codex

package node

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

const approvalScreenCommand = "echo example"
const approvalComposer = "› Ask Codex to do anything\n\n  Example model · /work\n  ? for shortcuts\n"

func codexApprovalCapture(t *testing.T, n *Node, id string, dialog bool, source, format string) map[string]any {
	t.Helper()
	res, err := request(t, n, "session.screen", map[string]any{
		"session_id": id, "lines": screen.DialogLines, "dialog": dialog, "source": source, "format": format,
	})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestCodexApprovalCaptureKeepsNativeOwnershipAfterAnswer(t *testing.T) {
	for _, child := range []bool{false, true} {
		name := "joined root"
		if child {
			name = "child and unjoined root"
		}
		t.Run(name, func(t *testing.T) {
			overlay := "  Would you like to run the following command?\n\n  $ " + approvalScreenCommand +
				"\n\n› 1. Yes, proceed (y)\n  2. No, continue without running it\n\n  Press enter to confirm or esc to cancel\n"
			pane := &fakePane{screens: []string{overlay}}
			n := remoteTestNode(t)
			n.hosts = herdrHosts(pane.serve(t))
			hub := withFakeHub(t, n)
			home := t.TempDir()
			f, remote := connectRemoteFixture(t, n, home, "approval-owner", remoteRaw, remoteOther)
			f.mu.Lock()
			f.response = func(method string, params map[string]any) (any, bool) {
				if method != "thread/read" || params["threadId"] != remoteOther {
					return nil, false
				}
				// The app-server publishes ancestry through the Thread source.
				return map[string]any{"thread": map[string]any{"id": remoteOther, "cwd": home,
					"source": map[string]any{"subAgent": map[string]any{"thread_spawn": map[string]any{"parent_thread_id": remoteRaw}}},
					"status": map[string]any{"type": "idle"}}}, true
			}
			f.mu.Unlock()
			if err := remote.refresh(); err != nil {
				t.Fatal(err)
			}
			rootID := n.registerCodex(home, remoteRaw, "")
			n.mu.Lock()
			n.agents[rootID] = host.Agent{Agent: "codex", Cwd: home, PaneID: "w1:p1", AgentStatus: proto.StatusBlocked, ForegroundPID: 7}
			n.mu.Unlock()
			checkFallback := func(want bool) {
				t.Helper()
				cards := n.codexCardsNow(t.Context(), rootID)
				if (len(cards) == 1 && strings.HasPrefix(cards[0].ix.ID, "cxa_")) != want {
					t.Fatalf("want terminal approval fallback %v: %+v", want, cards)
				}
			}
			requestThread := remoteRaw
			if child {
				requestThread = remoteOther
				if res := codexApprovalCapture(t, n, rootID, true, "", ""); res["codex_approval_owned"] != nil {
					t.Fatalf("an unjoined pane without request evidence must allow fallback: %v", res)
				}
				checkFallback(true)
			}
			requestSession := n.registerCodex(home, requestThread, "")
			if err := remote.join(t.Context(), requestSession, false); err != nil {
				t.Fatal(err)
			}
			answers := make(chan proto.Resolution, 1)
			t.Cleanup(func() { close(answers) })
			hub.mu.Lock()
			hub.answer = func(proto.Interaction) proto.Resolution { return <-answers }
			hub.mu.Unlock()

			m := codexRemoteAskMessage("item/commandExecution/requestApproval", map[string]any{
				"threadId": requestThread, "itemId": "command", "command": approvalScreenCommand,
			})
			remote.message(m)
			waitFor(t, "native permission request", func() bool { return len(hub.interactions()) == 1 })
			if ix := hub.interactions()[0]; ix.SessionID != requestSession || !strings.HasPrefix(ix.ID, "codex-") {
				t.Fatalf("wrong native card: %+v", ix)
			}
			checkOwned := func(want bool) {
				t.Helper()
				res := codexApprovalCapture(t, n, rootID, true, "", "")
				if (res["codex_approval_owned"] == true) != want || res["dialog_rev"] == nil {
					t.Fatalf("want ownership %v with a dialog revision: %v", want, res)
				}
			}
			checkOwned(true)
			checkFallback(false)
			yes := true
			answers <- proto.Resolution{Allow: &yes}
			waitFor(t, "app-server approval reply", func() bool { return f.replyCount() == 1 })
			// Codex's screen has not repainted yet. Capture between answer and
			// serverRequest/resolved, then again after the settlement arrived.
			checkOwned(true)
			oldCheckpoint := n.cx.childApprovalCheckpoint()
			params, err := json.Marshal(map[string]any{"threadId": requestThread, "requestId": 17})
			if err != nil {
				t.Fatal(err)
			}
			remote.message(codexMessage{Method: "serverRequest/resolved", Params: params})
			if child {
				a, _ := n.agent(rootID)
				n.codexOwnsApprovalScreen(rootID, a, screen.ReadCodex(approvalComposer), oldCheckpoint)
			}
			checkOwned(true)

			// An ordinary terminal read still has the dialog and no provenance
			// flag. Changing the screen to a pure menu still allows a card.
			for _, p := range []struct {
				dialog         bool
				source, format string
			}{{false, "", ""}, {true, "visible", "ansi"}, {true, "recent", ""}} {
				res := codexApprovalCapture(t, n, rootID, p.dialog, p.source, p.format)
				if res["text"] != overlay || res["codex_approval_owned"] != nil {
					t.Fatalf("ordinary terminal view was changed: %v", res)
				}
			}
			setScreen := func(text string) {
				pane.mu.Lock()
				pane.screens[0] = text
				pane.mu.Unlock()
			}
			setScreen("  Do you trust the files in this folder?\n\n› 1. Yes, proceed\n  2. No, exit\n\n  Press enter to confirm or esc to cancel\n")
			checkOwned(false)
			trust := codexApprovalCapture(t, n, rootID, true, "", "")
			if _, err := request(t, n, "session.keys", map[string]any{"session_id": rootID, "rev": trust["dialog_rev"], "option": "1"}); err != nil {
				t.Fatal(err)
			}
			pane.mu.Lock()
			answered := len(pane.keys) != 0
			pane.mu.Unlock()
			if !answered {
				t.Fatal("folder-trust answer did not reach the terminal")
			}
			setScreen("  Hooks need review\n  Hooks can run outside the sandbox after you trust them.\n\n" +
				"› 1. Review hooks\n  2. Trust all and continue\n  3. Continue without trusting (hooks won't run)\n\n  enter confirm · esc skip\n")
			checkOwned(false)
			setScreen("  Implement this plan?\n\n› 1. Yes, proceed\n  2. No, stay in Plan mode\n\n  Press enter to confirm or esc to cancel\n")
			checkOwned(false)
			if child {
				setScreen(strings.Replace(overlay, approvalScreenCommand, "echo another", 1))
				checkOwned(false)
				setScreen(overlay)
				checkOwned(true) // an intervening prompt does not prove the queued child dialog is gone
				setScreen(approvalComposer)
				if v := screen.ReadCodex(approvalComposer).View; v != screen.CodexComposer {
					t.Fatalf("invalid composer fixture: %v", v)
				}
				codexApprovalCapture(t, n, rootID, true, "", "")
				setScreen(overlay)
				checkOwned(false) // a fresh visible composer retires settled commands
				checkFallback(true)

				m.ID = json.RawMessage(`18`)
				remote.message(m)
				waitFor(t, "second native permission request", func() bool { return len(hub.interactions()) == 2 })
				setScreen(approvalComposer)
				codexApprovalCapture(t, n, rootID, true, "", "")
				setScreen(overlay)
				checkOwned(true) // an active request can still draw after the composer was read

				n.mu.Lock()
				a := n.agents[rootID]
				a.ForegroundPID++
				n.agents[rootID] = a
				n.mu.Unlock()
				checkOwned(false) // the replacement occupant does not inherit a stale command
				answers <- proto.Resolution{Allow: &yes}
				waitFor(t, "second app-server approval reply", func() bool { return f.replyCount() == 2 })
			} else {
				tall := strings.Replace(overlay, approvalScreenCommand, approvalScreenCommand+strings.Repeat("\n  echo continued", screen.DialogLines), 1)
				setScreen(tall)
				pane.mu.Lock()
				pane.plainCutOver = screen.DialogPaneLines
				pane.mu.Unlock()
				card := codexApprovalCapture(t, n, rootID, true, "", "")
				ordinary := codexApprovalCapture(t, n, rootID, false, "", "")
				if card["codex_approval_owned"] != true || card["text"] != ordinary["text"] ||
					card["dialog_rev"] != ordinary["dialog_rev"] || strings.Contains(card["text"].(string), "Would you like") {
					t.Fatalf("tall approval must stay native without changing the captured text/revision: %v", card)
				}
				setScreen(overlay)
			}
			remote.close()
			checkOwned(false)
		})
	}
}
