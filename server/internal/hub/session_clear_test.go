package hub

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestSessionClearRoute(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		row        proto.Session
		rpcErr     error
		status     int
		code       string
		called     bool
	}{
		{"empty", "", proto.Session{}, nil, http.StatusOK, "", true},
		{"object", "{}", proto.Session{Title: "My agent", TitleManual: true}, nil, http.StatusOK, "", true},
		{"unexpected field", `{"title":"not allowed"}`, proto.Session{}, nil, http.StatusBadRequest, "bad_request", false},
		{"busy", "{}", proto.Session{}, &rpc.Error{Code: proto.CodeClearBusy, Message: "busy"}, http.StatusConflict, proto.CodeClearBusy, true},
		{"old node", "", proto.Session{}, &rpc.Error{Message: "unknown method session.clear"}, http.StatusConflict, proto.CodeNodeOutdated, true},
		{"read only", "", proto.Session{ReadOnlyReason: "external"}, nil, http.StatusConflict, proto.CodeClearUnsupported, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHub(t)
			poolTestManager(t, h, "assistant", nil) // a manager from before agents.forks: not asked (session_side.go forks)
			calls := make(chan map[string]any, 1)
			want := devicewire.SessionClearResult{OK: true, SessionID: "fresh", PreviousSessionID: "original"}
			modelsNode(t, h, MachineConfig{ID: "box"}, func(method string, p map[string]any) (any, error) {
				if method == nodeproto.MethodSessionClear {
					calls <- p
					return want, tc.rpcErr
				}
				return nil, nil
			})
			row := tc.row
			row.SessionID = "original"
			m := h.machineByID("box")
			m.mu.Lock()
			m.sessions = []proto.Session{row}
			m.mu.Unlock()
			w := modelsRequest(h, http.MethodPost, "/api/v1/sessions/box/original/clear", tc.body)
			if w.Code != tc.status || (tc.code != "" && !strings.Contains(w.Body.String(), `"code":"`+tc.code+`"`)) {
				t.Fatalf("clear response = %d %s", w.Code, w.Body)
			}
			select {
			case got := <-calls:
				if !tc.called || got["session_id"] != "original" || (row.Title != "" && got["title"] != row.Title) {
					t.Fatalf("forwarded %v", got)
				}
			default:
				if tc.called {
					t.Fatal("session.clear was not forwarded")
				}
			}
			if w.Code == http.StatusOK {
				var got devicewire.SessionClearResult
				if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got != want {
					t.Fatalf("got %+v, want %+v (decode: %v)", got, want, err)
				}
			}
		})
	}
}

func TestSessionClearOutdatedNamesExecutionComputer(t *testing.T) {
	h := newTestHub(t)
	poolTestManager(t, h, "assistant", nil) // a manager from before agents.forks: not asked (session_side.go forks)
	modelsNode(t, h, MachineConfig{ID: "root", Name: "Original computer"}, func(string, map[string]any) (any, error) {
		return nil, &rpc.Error{Code: proto.CodeNodeOutdated, Message: "The node is outdated.",
			Data: json.RawMessage(`{"reason":"session_clear","machine_name":"Execution computer"}`)}
	})
	w := modelsRequest(h, http.MethodPost, "/api/v1/sessions/root/session/clear", "{}")
	var got struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusConflict ||
		got.Code != proto.CodeNodeOutdated || !strings.Contains(got.Error, "Execution computer") ||
		strings.Contains(got.Error, "Original computer") {
		t.Fatalf("clear refusal: %d %s (decode: %v)", w.Code, w.Body, err)
	}
}

func TestSessionClearFeature(t *testing.T) {
	h := newTestHub(t)
	if !slices.Contains(h.features(), "session_clear") || !slices.Contains(nodeproto.Announced, nodeproto.SessionClear) {
		t.Fatal("session_clear is missing from the Hub or Node capabilities")
	}
}

func TestSessionClearCapabilityInMachineInventory(t *testing.T) {
	h := newTestHub(t)
	supported := proto.NodeInfo{Protocol: nodeproto.Version, Capabilities: []string{nodeproto.SessionClear}}
	report := devicewire.States{Machines: []devicewire.State{
		{Machine: proto.Machine{ID: "current", Online: true}, Info: supported, Connected: true},
		{Machine: proto.Machine{ID: "older", Online: true}, Info: proto.NodeInfo{Protocol: nodeproto.Version, Version: "0.9.1"}, Connected: true},
		{Machine: proto.Machine{ID: "away"}, Info: supported},
	}}
	check := func(currentSupport string) {
		t.Helper()
		h.applyDeviceStatesFrom(devicesOwner, report)
		w := modelsRequest(h, http.MethodGet, "/api/v1/machines", "")
		var inventory struct {
			Machines []struct {
				ID    string `json:"id"`
				Clear string `json:"session_clear"`
			} `json:"machines"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &inventory); w.Code != http.StatusOK || err != nil {
			t.Fatalf("machines: %d %s (decode: %v)", w.Code, w.Body, err)
		}
		if len(inventory.Machines) != 3 {
			t.Fatalf("expected three computers, got %s", w.Body)
		}
		for _, m := range inventory.Machines {
			want := "unsupported"
			if m.ID == "current" {
				want = currentSupport
			}
			if m.Clear != want {
				t.Errorf("%s: session_clear = %q, want %q", m.ID, m.Clear, want)
			}
		}
	}
	check("supported")
	report.Machines[0].WarmUntil = time.Now().Add(time.Minute)
	check("unsupported")
	report.Machines[0].WarmUntil = time.Time{}
	report.Machines[0].Machine.SessionClear = proto.SessionClearSupportUnsupported
	check("unsupported")
	report.Machines[0].Machine.SessionClear = proto.SessionClearSupportSupported
	check("supported")
}

func TestSessionClearKeepsCodexTitleFromNamingLedger(t *testing.T) {
	const machine, session, customTitle = "box", "codex-original", "My Codex agent"
	h := newTestHub(t)
	calls := make(chan map[string]any, 1)
	modelsNode(t, h, MachineConfig{ID: machine}, func(method string, params map[string]any) (any, error) {
		switch method {
		case "session.rename":
			return map[string]bool{"ok": true}, nil
		case nodeproto.MethodSessionClear:
			calls <- params
			return devicewire.SessionClearResult{OK: true, SessionID: "fresh", PreviousSessionID: session}, nil
		}
		return nil, nil
	})
	connectAssistant(t, h, newDetachMemStore())
	m := h.machineByID(machine)
	raw := proto.Session{SessionID: session, Agent: "codex", Title: "Review the changelog", Status: proto.StatusIdle}
	m.setSessions([]proto.Session{raw})

	checkClear := func(t *testing.T, wantTitle string) {
		t.Helper()
		w := modelsRequest(h, http.MethodPost, "/api/v1/sessions/"+machine+"/"+session+"/clear", "{}")
		if w.Code != http.StatusOK {
			t.Fatalf("clear response = %d %s", w.Code, w.Body)
		}
		select {
		case got := <-calls:
			title, _ := got["title"].(string)
			if got["session_id"] != session || title != wantTitle {
				t.Fatalf("clear params = %v, want session %q and title %q", got, session, wantTitle)
			}
		default:
			t.Fatal("session.clear was not forwarded")
		}
	}
	t.Run("native title without provenance is omitted", func(t *testing.T) { checkClear(t, "") })
	t.Run("manual title from the ledger is forwarded", func(t *testing.T) {
		userRenamed(t, h, machine, session, customTitle)
		// The hub can still have the raw Codex row when the manager has already saved the rename.
		editSessions(m, func([]proto.Session) []proto.Session { return []proto.Session{raw} })
		checkClear(t, customTitle)
	})
	t.Run("rename wins over a cached manual title", func(t *testing.T) {
		raw.Title, raw.TitleManual, raw.TitleSource = customTitle, true, proto.TitleSourceManual
		editSessions(m, func([]proto.Session) []proto.Session { return []proto.Session{raw} })
		userRenamed(t, h, machine, session, "Second title")
		checkClear(t, "Second title")
	})
}
