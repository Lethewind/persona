//go:build !node_shard || node_session

package node

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/usagezst/zsttest"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSessionInfoReportsSavedStopCause(t *testing.T) {
	for _, source := range []string{"archived rollout", "history unavailable"} {
		t.Run(source, func(t *testing.T) {
			n := remoteTestNode(t)
			if source == "archived rollout" {
				writeRollout(t, n.home, remoteRaw, n.home, time.Now(), time.Now())
				moveCodexRollout(t, n.codexHome(), remoteRaw, true)
				if rows := n.codexSessions(map[string]bool{}); len(rows) != 0 {
					t.Fatalf("archived rollout still listed: %+v", rows)
				}
			} else {
				n.codices.threads[remoteRaw] = codexSource{home: n.codexHome(), thread: remoteRaw}
			}
			for _, tc := range []struct {
				name  string
				cause proto.StopCause
				saved bool
			}{
				{"no saved state", proto.StopUnknown, false},
				{"completed", proto.StopTaskCompleted, true},
				{"idle", proto.StopIdle, true},
				{"restart", proto.StopRestart, true},
				{"user", proto.StopUser, true},
				{"unknown", proto.StopUnknown, true},
				{"unsupported", "future-cause", true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					if tc.saved {
						n.state.put(remoteRaw, sessionState{Launcher: "codex", Cwd: n.home, StopCause: tc.cause})
					}
					info, err := n.sessionInfo(t.Context(), remoteRaw)
					if err != nil {
						t.Fatal(err)
					}
					if got, present := info["stop_cause"]; !present || got != tc.cause {
						t.Fatalf("stop_cause=%v present=%v, want saved %q", got, present, tc.cause)
					}
					if source == "history unavailable" && info["history_unavailable"] != true {
						t.Fatalf("did not exercise missing-history reply: %v", info)
					}
					if got := n.stopCause(remoteRaw); got != tc.cause {
						t.Fatalf("info changed saved provenance: %q", got)
					}
				})
			}
		})
	}
}

// stoppedCodexFixture builds an unlisted retained launch and checks the full session.info RPC.
func stoppedCodexFixture(t *testing.T, ext string) (*Node, func(bool)) {
	t.Helper()
	n, f, _ := codexHistoryNode(t)
	n.codexHanded()
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	old := time.Now().Add(-8 * 24 * time.Hour)
	n.state.put(remoteRaw, sessionState{Launcher: "codex", Cwd: n.home, StartedAt: old, Pane: "gone", StopCause: proto.StopTaskCompleted})
	if ext != "" {
		path := filepath.Join(n.codexHome(), "archived_sessions", "rollout-test-"+remoteRaw+ext)
		zsttest.WriteRollout(t, path, zsttest.SyntheticCodexRollout(remoteRaw, n.home, old, "test", 1, time.Second), ext == ".jsonl.zst", old)
	}
	if _, listed := byID(listSessions(t, n))[remoteRaw]; listed {
		t.Fatal("archive was listed")
	}
	args := json.RawMessage(`{"session_id":"` + remoteRaw + `","check_stopped":true}`)
	return n, func(want bool) {
		t.Helper()
		raw, err := n.handle(t.Context(), "session.info", args)
		out, ok := raw.(devicewire.SessionStopCheck)
		if err != nil || !ok || out.ConfirmedStopped != want || string(out.SessionID) != remoteRaw || (out.History != nil) != (want && ext != "") {
			t.Fatalf("stop proof = %+v, %v, want stopped=%t", raw, err, want)
		}
	}
}

func TestSessionInfoCheckStopped(t *testing.T) {
	for _, ext := range []string{".jsonl", ".jsonl.zst", ""} {
		t.Run("history"+ext, func(t *testing.T) {
			n, check := stoppedCodexFixture(t, ext)
			check(true)
			if ext == "" {
				_, err := n.sessionInfo(t.Context(), remoteRaw)
				if rpcNotFoundReason(err) != proto.NotFoundNoTranscript {
					t.Fatalf("ordinary session.info: %v", err)
				}
			}
			n.rememberSessionProbeList(nil, true)
			check(false)
			alias := proto.Session{SessionID: "live"}
			alias.SetAliases([]string{remoteRaw})
			n.rememberSessionProbeList([]proto.Session{alias}, false)
			check(false)
			n.rememberSessionProbeList(nil, false)
			n.state.beginLoad()
			check(false)
			n.state.endLoad()
			n.takeovers.writers = func(codexSource) ([]codexWriter, error) {
				n.execution().Input().Arrive(remoteRaw)()
				return nil, nil
			}
			check(false)
			n.takeovers.writers = nil
			drop := n.startsBegun.begin(remoteRaw, n.startWait())
			check(false)
			drop()
			n.agents[remoteRaw] = host.Agent{Agent: "codex", PaneID: "live", AgentStatus: proto.StatusIdle}
			check(false)
			delete(n.agents, remoteRaw)
			n.panes["unmapped"] = remoteRaw
			check(false)
			delete(n.panes, "unmapped")
			n.codexClaims = map[string]string{remoteRaw: "binding"}
			check(false)
			n.codexClaims = nil
			n.takeovers.lockHeld = func(codexSource) bool { return true }
			check(false)
			n.takeovers.lockHeld = nil
			_, finish := n.beginExternalStartup(t.Context(), remoteRaw)
			check(false)
			finish()
			n.runtimes = newRuntimeRegistry()
			n.runtimes.known[remoteRaw] = knownSession{runtime: "worker", label: "Worker", at: time.Now()}
			if _, err := n.handle(t.Context(), "session.info", json.RawMessage(`{"session_id":"`+remoteRaw+`","check_stopped":true}`)); rpcCode(err) != "runtime_away" {
				t.Fatalf("expected runtime_away, got %v", err)
			}
			delete(n.runtimes.known, remoteRaw)
			h := &runtimeConn{ready: true, sessionsListed: true, sessions: []proto.Session{{SessionID: "worker"}}, codexThreads: map[string]string{"worker": remoteRaw}}
			n.runtimes.conns[0], n.runtimes.owner["worker"] = h, h
			check(false)
			delete(n.runtimes.conns, 0)
			delete(n.runtimes.owner, "worker")
			n.runtimes.leftRows(h, "worker")
			check(false)
			n.runtimes.backAgain("worker")
			check(true)
			n.takeovers.writers = func(codexSource) ([]codexWriter, error) { return []codexWriter{{}}, nil }
			check(false)
			n.takeovers.writers = nil
			n.codices.remotes["offline"] = &codexRemote{spec: proto.CodexServer{ID: "offline", Home: n.legacyCodexHome()}}
			check(false)
			delete(n.codices.remotes, "offline")
			check(true)
			n.codices.checked = func() ([]codexProcess, bool) { return nil, false }
			check(false)
			n.codices.checked = func() ([]codexProcess, bool) { n.startsBegun.begin(remoteRaw, n.startWait()); return nil, true }
			check(false)
		})
	}
}

func TestSessionInfoChecksUnlistedAppServerThreads(t *testing.T) {
	n, check := stoppedCodexFixture(t, ".jsonl")
	f, _ := connectRemoteFixture(t, n, n.legacyCodexHome(), "peer", "aaaa1111")
	check(true)
	f.mu.Lock()
	f.threads = append(f.threads, remoteRaw)
	f.mu.Unlock()
	check(false)
}
