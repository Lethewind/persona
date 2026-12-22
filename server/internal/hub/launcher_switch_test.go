package hub

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// POST …/modes with a launcher (#5035) goes to the node's session.modes as it came, launcher and from included; a
// launcher or from that is not a string is refused before the node is asked, and so is any launcher to a node that has
// not announced launcher_switch (it would drop the launcher and switch the model where the Agent runs), or that its
// manager has not reported yet (after a hub restart: it may be such a node).
func TestSessionModesPassesTheLauncherSwitch(t *testing.T) {
	switching := &proto.NodeInfo{Version: "test", Protocol: 1, Capabilities: []string{nodeproto.Sessions, nodeproto.LauncherSwitch}}
	older := &proto.NodeInfo{Version: "old", Protocol: 1, Capabilities: []string{nodeproto.Sessions}}
	for _, tc := range []struct {
		name, body string
		info       *proto.NodeInfo
		status     int
		code       string
		want       map[string]any // what session.modes got; nil: not called
	}{
		{"switch", `{"launcher":"work","from":"claude","model":"opus","effort":"high"}`, switching, http.StatusOK, "",
			map[string]any{"session_id": "s1", "launcher": "work", "from": "claude", "model": "opus", "effort": "high"}},
		{"cancel", `{"launcher":"claude","from":"claude"}`, switching, http.StatusOK, "",
			map[string]any{"session_id": "s1", "launcher": "claude", "from": "claude"}},
		{"launcher not a string", `{"launcher":7}`, switching, http.StatusBadRequest, "", nil},
		{"from not a string", `{"launcher":"work","from":false}`, switching, http.StatusBadRequest, "", nil},
		{"older node", `{"launcher":"work","model":"opus"}`, older, http.StatusConflict, proto.CodeNodeOutdated, nil},
		{"node not reported yet", `{"launcher":"work"}`, nil, http.StatusConflict, proto.CodeNodeOutdated, nil},
		{"older node, no launcher", `{"model":"opus"}`, older, http.StatusOK, "", map[string]any{"session_id": "s1", "model": "opus"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHub(t)
			poolTestManager(t, h, "assistant", nil) // a manager from before agents.forks: not asked (session_side.go forks)
			var got map[string]any
			modelsNode(t, h, MachineConfig{ID: "box"}, func(method string, p map[string]any) (any, error) {
				if method == "session.modes" {
					got = p
				}
				return map[string]any{}, nil
			})
			if tc.info != nil {
				m := h.machineByID("box")
				m.mu.Lock()
				m.info = *tc.info
				m.mu.Unlock()
			}
			w := modelsRequest(h, "POST", "/api/v1/sessions/box/s1/modes", tc.body)
			if w.Code != tc.status || (tc.code != "" && !strings.Contains(w.Body.String(), `"code":"`+tc.code+`"`)) {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("session.modes got %v, want %v", got, tc.want)
			}
		})
	}
}

// A model picked with a launcher is remembered as used under that launcher, not the one the session runs on now.
func TestModesLauncher(t *testing.T) {
	s := proto.Session{Launcher: "mine"}
	for _, tc := range []struct {
		p    map[string]any
		s    proto.Session
		want string
	}{
		{map[string]any{"model": "opus", "launcher": "work"}, s, "work"},
		{map[string]any{"model": "opus", "launcher": " "}, s, "mine"},
		{map[string]any{"model": "opus"}, s, "mine"},
		{map[string]any{"model": "opus"}, proto.Session{}, "claude"},
	} {
		if got := modesLauncher(tc.p, tc.s); got != tc.want {
			t.Errorf("modesLauncher(%v, %q) = %q, want %q", tc.p, tc.s.Launcher, got, tc.want)
		}
	}
}

// The user's message that carries out a launcher switch (apply_switch) goes to the node's session.send with the flag;
// the hub waits for it longer than the node can take (clientop.SendWait).
func TestSendMessagePassesApplySwitch(t *testing.T) {
	h := newTestHub(t)
	poolTestManager(t, h, "assistant", nil) // a manager from before agents.forks: not asked (session_side.go forks)
	var got map[string]any
	modelsNode(t, h, MachineConfig{ID: "box"}, func(method string, p map[string]any) (any, error) {
		if method == "session.send" {
			got = p
		}
		return map[string]any{}, nil
	})
	w := modelsRequest(h, "POST", "/api/v1/sessions/box/s1/messages", `{"text":"hello","apply_switch":true}`)
	if w.Code != http.StatusOK || got["apply_switch"] != true || got["text"] != "hello" {
		t.Fatalf("%d %s; node got %v", w.Code, w.Body, got)
	}

}

// A node without engine_switch (#5054) refuses a pick of the other engine's launcher in its own words, which read as if
// the pick could never work: the apps are told the node needs an update instead (node_outdated). A node with it, and
// the node's other refusals, pass through as they came.
func TestSessionModesSaysAnOldNodeCannotSwitchEngines(t *testing.T) {
	launchers := []string{nodeproto.Sessions, nodeproto.LauncherSwitch}
	engines := append(slices.Clone(launchers), nodeproto.EngineSwitch)
	for _, tc := range []struct {
		name  string
		caps  []string
		agent string // the session's engine as listed
		code  string // the node's refusal
		want  string // the code the app gets
	}{
		{"claude picks codex on an old node", launchers, "claude", proto.CodeSwitchOtherAgent, proto.CodeNodeOutdated},
		{"codex picks claude on an old node", launchers, "codex", proto.CodeSwitchUnsupported, proto.CodeNodeOutdated},
		{"a claude session's own refusal on an old node", launchers, "claude", proto.CodeSwitchUnsupported, proto.CodeSwitchUnsupported},
		{"another refusal on an old node", launchers, "claude", proto.CodeSwitchConfigDir, proto.CodeSwitchConfigDir},
		{"a node that switches engines", engines, "claude", proto.CodeSwitchOtherAgent, proto.CodeSwitchOtherAgent},
		{"a codex refusal from a node that switches engines", engines, "codex", proto.CodeSwitchUnsupported, proto.CodeSwitchUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHub(t)
			poolTestManager(t, h, "assistant", nil) // a manager from before agents.forks: not asked (session_side.go forks)
			modelsNode(t, h, MachineConfig{ID: "box"}, func(method string, p map[string]any) (any, error) {
				return nil, &rpc.Error{Code: tc.code, Message: "the node's words", Data: json.RawMessage(`{"delivered":"none"}`)}
			})
			m := h.machineByID("box")
			m.mu.Lock()
			m.info = proto.NodeInfo{Version: "test", Protocol: 1, Capabilities: tc.caps}
			m.mu.Unlock()
			m.setSessions([]proto.Session{{SessionID: "s1", Agent: tc.agent}})
			w := modelsRequest(h, "POST", "/api/v1/sessions/box/s1/modes", `{"launcher":"cx","from":"claude","model":"gpt-5.5"}`)
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"`+tc.want+`"`) {
				t.Fatalf("%d %s, want %s", w.Code, w.Body, tc.want)
			}
		})
	}
}
