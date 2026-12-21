//go:build !node_shard || node_runtime

package node

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func agyDedupCompanionHello() map[string]any {
	return map[string]any{
		"runtime": agyRuntimeID,
		"agent":   agyAgent,
		"name":    "Antigravity",
		"caps":    map[string]any{"send": true, "interrupt": true},
	}
}

// A local runtime session running Antigravity CLI (agy_conversation: Paseo's antigravity provider) is listed once, as
// the runtime's session, instead of beside the local Antigravity companion's agy-<conversation> row (#31599). Subagents
// of that conversation hang off the runtime's session and inherit its space, including blocked subagents whose parent
// moves to asking_parent_session_id and delegated Paseo parents whose root is their creator. While Paseo's row is
// offline (closed with a2a_wake_on_send), a resting companion row stays suppressed and messages still wake Paseo; if
// the companion itself actively drives the conversation, both rows appear until Paseo runs again.
func TestRuntimeSessionIsItsAgyConversation(t *testing.T) {
	const (
		conv       = "2586fbd7-0a15-45b4-88d9-c9900c30a2f1"
		sub        = "2586fbd7-0a15-45b4-88d9-c9900c30a2f2"
		deep       = "2586fbd7-0a15-45b4-88d9-c9900c30a2f3"
		blockedSub = "2586fbd7-0a15-45b4-88d9-c9900c30a2f4"
		other      = "2586fbd7-0a15-45b4-88d9-c9900c30a2f5"
		delegConv  = "2586fbd7-0a15-45b4-88d9-c9900c30a2f6"
		delegSub   = "2586fbd7-0a15-45b4-88d9-c9900c30a2f7"
	)
	agyID := agyAgent + "-" + conv
	subID := agyAgent + "-" + sub
	deepID := agyAgent + "-" + deep
	blockedID := agyAgent + "-" + blockedSub
	otherID := agyAgent + "-" + other
	delegAgyID := agyAgent + "-" + delegConv
	delegSubID := agyAgent + "-" + delegSub

	for _, tc := range []struct {
		name       string
		paseoFirst bool
	}{
		{name: "agy_before_paseo", paseoFirst: false},
		{name: "paseo_before_agy", paseoFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, _ := runtimeNode(t)
			var agyRT, paseoRT *fakeRuntime
			if tc.paseoFirst {
				paseoRT = dialRuntime(t, n, paseoHello())
				agyRT = dialRuntime(t, n, agyDedupCompanionHello())
			} else {
				agyRT = dialRuntime(t, n, agyDedupCompanionHello())
				paseoRT = dialRuntime(t, n, paseoHello())
			}
			if f, _ := paseoRT.helloR["features"].([]any); !slices.Contains(f, any("agy_conversation")) {
				t.Fatalf("features %v missing agy_conversation", paseoRT.helloR["features"])
			}

			var sentToPaseo []string
			paseoRT.answer = func(method string, params json.RawMessage) (any, error) {
				if method == "session.send" {
					var p struct {
						SessionID string `json:"session_id"`
					}
					_ = json.Unmarshal(params, &p)
					sentToPaseo = append(sentToPaseo, p.SessionID)
					return map[string]any{"ok": true}, nil
				}
				return map[string]any{"ok": true}, nil
			}

			pushAgy := func(status string, native bool, acpActive *bool) {
				parent := map[string]any{
					"session_id": agyID,
					"title":      "AGy Auto Title",
					"cwd":        "/w/app",
					"status":     status,
				}
				if native {
					parent["agy_native"] = true
					if acpActive != nil {
						parent["agy_acp_active"] = *acpActive
					}
				}
				_ = agyRT.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
					parent,
					{"session_id": subID, "title": "AGy Sub", "cwd": "/w/app", "status": "working", "is_subagent": true, "parent_session_id": agyID},
					{"session_id": deepID, "title": "AGy Deep", "cwd": "/w/app", "status": "idle", "is_subagent": true, "parent_session_id": subID},
					{"session_id": blockedID, "title": "AGy Asking", "cwd": "/w/app", "status": "blocked", "is_subagent": true, "parent_session_id": agyID},
					{"session_id": delegAgyID, "title": "AGy Delegated", "cwd": "/w/app", "status": "idle", "agy_native": true, "agy_acp_active": false},
					{"session_id": delegSubID, "title": "AGy Delegated Sub", "cwd": "/w/app", "status": "working", "is_subagent": true, "parent_session_id": delegAgyID},
					{"session_id": otherID, "title": "Unrelated AGy", "cwd": "/w/else", "status": "idle", "agy_native": true, "agy_acp_active": false},
				}})
			}

			pushPaseo := func(status string, named bool, wakeOnSend bool) {
				creator := map[string]any{
					"session_id": "paseo-o1", "agent": "claude", "title": "Orchestrator", "cwd": "/w/app",
					"status": "idle", "space_id": "prj_1", "space_name": "app", "repo_root": "/w/app",
				}
				ag := map[string]any{
					"session_id": "paseo-ag1", "agent": "paseo", "launcher": "antigravity", "agent_label": "Antigravity",
					"title": "Paseo Title", "cwd": "/w/app", "status": status,
					"space_id": "prj_1", "space_name": "app", "repo_root": "/w/app",
				}
				deleg := map[string]any{
					"session_id": "paseo-ag2", "agent": "paseo", "launcher": "antigravity", "agent_label": "Antigravity",
					"title": "Delegated AGy", "cwd": "/w/app", "status": status,
					"space_id": "prj_1", "space_name": "app", "repo_root": "/w/app",
					"is_subagent": true, "parent_session_id": "paseo-o1",
				}
				if named {
					// Uppercase UUID verifies normalization to lowercase when matching agy-<uuid>.
					ag["agy_conversation"] = strings.ToUpper(conv)
					deleg["agy_conversation"] = delegConv
				}
				if wakeOnSend {
					ag["capabilities"] = map[string]any{"a2a_wake_on_send": true}
				}
				_ = paseoRT.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{creator, ag, deleg}})
			}

			askingOf := func(s proto.Session) string { return s.AskingParentSessionID() }

			inactive, active := false, true
			pushAgy("idle", true, &inactive)
			pushPaseo("working", false, false)
			waitFor(t, "both rows listed without agy_conversation", func() bool {
				all := listed(t, n)
				_, hasPaseo := all["paseo-ag1"]
				_, hasAgy := all[agyID]
				return hasPaseo && hasAgy
			})
			if all := listed(t, n); all[subID].ParentSessionID != agyID || all[deepID].RootSessionID != agyID || askingOf(all[blockedID]) != agyID {
				t.Fatalf("without agy_conversation: sub parent=%q deep root=%q blocked asking=%q",
					all[subID].ParentSessionID, all[deepID].RootSessionID, askingOf(all[blockedID]))
			}

			// Named while Paseo is live: agy-<conv> is suppressed and its subagents hang off paseo-ag1
			// (and delegated Paseo parents propagate RootSessionID up to their creator).
			pushPaseo("working", true, false)
			waitFor(t, "agy rows suppressed when Paseo names them", func() bool {
				all := listed(t, n)
				_, twice1 := all[agyID]
				_, twice2 := all[delegAgyID]
				return !twice1 && !twice2
			})
			all := listed(t, n)
			if s := all["paseo-ag1"]; s.Title != "Paseo Title" || s.SpaceID != "prj_1" || s.SpaceKind != "paseo" {
				t.Fatalf("Paseo row unexpected: %+v", s)
			}
			if s := all[subID]; !s.IsSubagent || s.ParentSessionID != "paseo-ag1" || s.RootSessionID != "paseo-ag1" || s.SpaceID != "prj_1" || s.SpaceKind != "paseo" || s.RepoRoot != "/w/app" {
				t.Fatalf("subagent not reparented: %+v", s)
			}
			if s := all[deepID]; !s.IsSubagent || s.ParentSessionID != subID || s.RootSessionID != "paseo-ag1" || s.SpaceID != "prj_1" {
				t.Fatalf("deep subagent hierarchy broken: %+v", s)
			}
			if s := all[blockedID]; askingOf(s) != "paseo-ag1" {
				t.Fatalf("blocked subagent asking parent = %q, want paseo-ag1", askingOf(s))
			}
			if s := all[delegSubID]; !s.IsSubagent || s.ParentSessionID != "paseo-ag2" || s.RootSessionID != "paseo-o1" || s.SpaceID != "prj_1" {
				t.Fatalf("delegated Paseo subagent hierarchy broken: %+v", s)
			}
			if s, ok := all[otherID]; !ok || s.ParentSessionID != "" || s.IsSubagent {
				t.Fatalf("unrelated agy session affected: ok=%v row=%+v", ok, s)
			}

			// Paseo closed (offline + a2a_wake_on_send) while agy companion is idle: still one row, wakeable via Paseo.
			pushPaseo("offline", true, true)
			waitFor(t, "Paseo row offline", func() bool { return listed(t, n)["paseo-ag1"].Status == proto.StatusOffline })
			all = listed(t, n)
			if _, twice := all[agyID]; twice {
				t.Fatal("resting agy companion row reappeared beside offline Paseo agent")
			}
			if s := all["paseo-ag1"]; s.Capabilities == nil || !s.Capabilities.Send || !s.Capabilities.A2AWakeOnSend {
				t.Fatalf("offline Paseo row lost send/wake capability: %+v", s.Capabilities)
			}
			if all[subID].ParentSessionID != "paseo-ag1" || askingOf(all[blockedID]) != "paseo-ag1" {
				t.Fatalf("subagents lost Paseo parent while offline: sub=%q blocked=%q", all[subID].ParentSessionID, askingOf(all[blockedID]))
			}
			if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": "paseo-ag1", "text": "wake up"}); err != nil {
				t.Fatalf("send to offline Paseo row failed: %v", err)
			}
			if !slices.Equal(sentToPaseo, []string{"paseo-ag1"}) {
				t.Fatalf("sentToPaseo = %v, want [paseo-ag1]", sentToPaseo)
			}

			// Even if the native summary briefly reports working during Paseo wake-up with agy_acp_active=false,
			// the companion is not driving the turn so agy-<conv> stays suppressed.
			pushAgy("working", true, &inactive)
			waitFor(t, "companion pushed working with acp_active=false", func() bool {
				row, _, ok := n.runtimes.rowOf(agyID)
				return ok && row.Status == proto.StatusWorking
			})
			if _, twice := listed(t, n)[agyID]; twice {
				t.Fatal("agy row with agy_native=true and agy_acp_active=false flickered beside offline Paseo row")
			}

			// Companion itself actively driving the conversation (agy_acp_active=true) while Paseo is offline:
			// both rows appear and subagents attach to the active companion row.
			pushAgy("working", true, &active)
			waitFor(t, "active companion row shown beside offline Paseo row", func() bool {
				_, hasAgy := listed(t, n)[agyID]
				return hasAgy
			})
			all = listed(t, n)
			if _, hasPaseo := all["paseo-ag1"]; !hasPaseo {
				t.Fatal("Paseo row disappeared when companion became active")
			}
			if all[subID].ParentSessionID != agyID || all[deepID].RootSessionID != agyID || askingOf(all[blockedID]) != agyID {
				t.Fatalf("subagents did not attach to active agy row: sub=%q deep=%q blocked=%q",
					all[subID].ParentSessionID, all[deepID].RootSessionID, askingOf(all[blockedID]))
			}

			// Non-native persona-driven companion row working while Paseo is offline also stays visible,
			// then suppresses again once at rest.
			pushAgy("working", false, nil)
			waitFor(t, "non-native working companion row remains visible", func() bool {
				row, _, ok := n.runtimes.rowOf(agyID)
				return ok && row.Status == proto.StatusWorking && !n.runtimes.agyNativeRows()[agyID]
			})
			if _, hasAgy := listed(t, n)[agyID]; !hasAgy {
				t.Fatal("non-native working companion row suppressed beside offline Paseo row")
			}
			pushAgy("idle", false, nil)
			waitFor(t, "non-native resting companion row suppressed beside offline Paseo row", func() bool {
				_, twice := listed(t, n)[agyID]
				return !twice
			})

			// Paseo becomes live again: even if companion marks acp_active=true, live Paseo owns the single row.
			pushAgy("working", true, &active)
			waitFor(t, "active companion row visible again", func() bool { _, ok := listed(t, n)[agyID]; return ok })
			pushPaseo("working", true, false)
			waitFor(t, "single Paseo row once live again", func() bool { _, twice := listed(t, n)[agyID]; return !twice })

			// Paseo disconnects: agy-<conv> returns normally with its subagents.
			pushAgy("idle", true, &inactive)
			paseoRT.conn.Close()
			waitFor(t, "agy row returns after Paseo disconnects", func() bool {
				all := listed(t, n)
				_, hasPaseo := all["paseo-ag1"]
				_, hasAgy := all[agyID]
				return !hasPaseo && hasAgy && all[subID].ParentSessionID == agyID && askingOf(all[blockedID]) == agyID
			})
		})
	}
}

// Two runtime sessions naming one Antigravity conversation pick the live one, then the newest UpdatedAt, then the
// lower session id, deterministically across map iterations. Daemon and agy companion connections are ignored.
func TestAgyConversationNamedTwice(t *testing.T) {
	const conv = "2586fbd7-0a15-45b4-88d9-c9900c30a2f9"
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	reg := newRuntimeRegistry()
	h := reg.add(nil)
	h.hello, h.ready = runtimeHello{Runtime: "paseo", Name: "Paseo"}, true
	list := []proto.Session{
		{SessionID: "paseo-a", Status: proto.StatusOffline, UpdatedAt: at.Add(time.Hour)},
		{SessionID: "paseo-b", Status: proto.StatusIdle, UpdatedAt: at},
		{SessionID: "paseo-c", Status: proto.StatusIdle, UpdatedAt: at},
		{SessionID: "paseo-d", Status: proto.StatusWorking, UpdatedAt: at.Add(time.Minute)},
	}
	reg.setSessions(h, list)

	// Daemon and agy companion connections naming the same conversation must be ignored.
	daemon := reg.add(nil)
	daemon.hello, daemon.ready, daemon.daemon = runtimeHello{Runtime: "remote", Name: "Remote"}, true, "remote"
	reg.setSessions(daemon, []proto.Session{{SessionID: "remote.s1", Status: proto.StatusWorking, UpdatedAt: at.Add(2 * time.Hour)}})
	daemon.setAgyConversations(map[string]string{"remote.s1": conv})

	agyConn := reg.add(nil)
	agyConn.hello, agyConn.ready = runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent}, true
	reg.setSessions(agyConn, []proto.Session{{SessionID: "agy-self", Status: proto.StatusWorking, UpdatedAt: at.Add(3 * time.Hour)}})
	agyConn.setAgyConversations(map[string]string{"agy-self": conv})

	for _, c := range []struct {
		name     string
		named    []string
		want     string
		wantLive bool
	}{
		{"none", nil, "", false},
		{"offline only", []string{"paseo-a"}, "paseo-a", false},
		{"live beats newer offline", []string{"paseo-a", "paseo-b"}, "paseo-b", true},
		{"newer live beats older live", []string{"paseo-b", "paseo-d"}, "paseo-d", true},
		{"lower id breaks ties", []string{"paseo-c", "paseo-b"}, "paseo-b", true},
		{"unlisted session ignored", []string{"paseo-gone", "paseo-a"}, "paseo-a", false},
	} {
		m := map[string]string{}
		for _, id := range c.named {
			m[id] = conv
		}
		h.setAgyConversations(m)
		for range 20 {
			got := reg.agyConversations()[conv]
			if got.session != c.want || got.live != c.wantLive {
				t.Fatalf("%s: got %+v, want {session:%q live:%v}", c.name, got, c.want, c.wantLive)
			}
		}
	}
	if (*runtimeRegistry)(nil).agyConversations() != nil {
		t.Fatal("nil registry returned claims")
	}
}

// Assistant rows on the Antigravity companion are never suppressed, and a daemon's agy_conversation field is stripped
// and never suppresses a local Antigravity conversation.
func TestAgyConversationRespectsAssistantAndDaemonBoundaries(t *testing.T) {
	const (
		conv      = "2586fbd7-0a15-45b4-88d9-c9900c30a2e1"
		asstConv  = "2586fbd7-0a15-45b4-88d9-c9900c30a2e2"
		agyID     = agyAgent + "-" + conv
		asstAgyID = agyAgent + "-" + asstConv
	)
	d := startFakeDaemon(t, "tok-agy", map[string]any{"runtime": "remote", "caps": map[string]any{"send": true}})
	rh, _ := daemonHost(t, map[string]any{"id": "remote", "url": d.url(), "token": "tok-agy"})
	n, _ := runtimeNodeOn(t, rh)
	n.state.put(asstAgyID, sessionState{Cwd: "/w/app", Launcher: agyAgent, RuntimeAssistant: true})

	res, _, _ := d.hellod()
	if f, _ := res["features"].([]any); slices.Contains(f, any("agy_conversation")) {
		t.Fatalf("daemon hello features leaked agy_conversation: %v", f)
	}

	agyRT := dialRuntimeAt(t, rh.path, map[string]any{
		"runtime": agyRuntimeID, "agent": agyAgent, "name": "Antigravity",
		"caps": map[string]any{"send": true, "start": true, "assistant": true},
	})
	paseoRT := dialRuntimeAt(t, rh.path, paseoHello())

	_ = agyRT.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": agyID, "title": "Local AGy", "cwd": "/w/app", "status": "idle", "agy_native": true, "agy_acp_active": false},
		{"session_id": asstAgyID, "title": "Assistant AGy", "cwd": "/w/app", "status": "idle"},
	}})
	d.push(t, "runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": "s1", "title": "Daemon Row", "cwd": "/w/app", "status": "working", "agy_conversation": conv},
	}})
	_ = paseoRT.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": "paseo-asst-claim", "agent": "paseo", "title": "Claim Assistant", "cwd": "/w/app", "status": "working", "agy_conversation": asstConv},
	}})

	waitFor(t, "daemon, local agy, and assistant rows listed", func() bool {
		all := listed(t, n)
		_, hasDaemon := all["remote.s1"]
		_, hasLocal := all[agyID]
		_, hasAsst := all[asstAgyID]
		_, hasPaseo := all["paseo-asst-claim"]
		return hasDaemon && hasLocal && hasAsst && hasPaseo
	})

	h := daemonConn(rh, "remote")
	h.mu.Lock()
	daemonClaims := len(h.agyConversations)
	h.mu.Unlock()
	if daemonClaims != 0 {
		t.Fatalf("daemon kept %d agy_conversation claims, want 0", daemonClaims)
	}
}
