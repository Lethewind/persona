package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// linkedHomeHub is the grant fixture's hub for a computer whose home is a link (home -> real): it reports both, and
// resolves every workspace to resolved, as a node writes a directory in the spelling it prefers.
type linkedHomeHub struct {
	*larkGrantHub
	home, real, resolved string
}

func (h linkedHomeHub) DeviceCall(ctx context.Context, call w.DeviceCall) (json.RawMessage, error) {
	switch {
	case call.Method == w.DeviceDevicesList:
		return json.Marshal(map[string]any{"complete": true, "devices": []w.Device{
			{ID: "box", Name: "Box", Online: true, Reachable: true, Home: h.home, HomeReal: h.real},
			{ID: "server", Name: "Server", Online: true, Reachable: true},
		}})
	case call.Method == "workspace.resolve":
		return json.Marshal(proto.Workspace{ID: h.resolved, Cwd: h.resolved, Available: true, Online: true})
	}
	return h.larkGrantHub.DeviceCall(ctx, call)
}

// linkedHomeStore adds the write a refused start makes, so a regression fails on the assertion below.
type linkedHomeStore struct{ *larkGrantStore }

func (s linkedHomeStore) FailTodo(ctx context.Context, id, _ string, _ time.Time, _ ...*db.TodoRun) (*db.TodoRow, error) {
	return s.GetTodo(ctx, id)
}

// The owner grants execution in /code/app. A continuation naming that checkout as an existing workspace starts in the
// granted spelling whichever way the node writes it, and does not start when the node resolves it elsewhere.
func TestExistingWorkspaceContinuationStartsThroughLinkedHome(t *testing.T) {
	for _, tc := range []struct {
		name, home, real, asked, resolved string
		starts                            bool
	}{
		{"granted real, node writes the link", "/link", "/code", "/link/app", "/link/app", true},
		{"granted real, asked real, node writes the link", "/link", "/code", "/code/app", "/link/app", true},
		{"granted link, node writes the real path", "/code", "/data/code", "/data/code/app", "/data/code/app", true},
		{"node resolves another directory", "/link", "/code", "/code/app", "/srv/other", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, _, askedAt := newLarkGrantEnv(t, decisionSeed{})
			hub := linkedHomeHub{larkGrantHub: env.hub, home: tc.home, real: tc.real, resolved: tc.resolved}
			env.svc = newService(assistant.Options{
				Hub:   hub,
				Store: func() assistant.Store { return linkedHomeStore{env.store} },
				Logf:  safeTestLogf(t),
			})
			t.Cleanup(env.svc.Close)
			env.confirmInApp(askedAt)
			if res := env.callTaskScope(env.decisions()[0].ID); res.IsError {
				t.Fatalf("task_scope: %+v", res)
			}
			raw, err := json.Marshal(map[string]any{"tasks": []map[string]any{{
				"title": "Continue writable fix", "prompt": "Apply the approved fix.", "cwd": tc.asked,
				"workspace": map[string]any{"existing": tc.asked}, "role": "worker", "readonly": false,
				"permission": "default", "continues": env.todoID, "continues_why": "Continue with writable permission.",
				"user_requested": true,
			}}})
			if err != nil {
				t.Fatal(err)
			}
			res := env.svc.Tool(t.Context(), assistant.ToolCall{Name: "task_plan", MachineID: "server", SessionID: "m1", Arguments: raw})
			if !tc.starts {
				if !res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, permissionChangedText) || len(env.hub.recordedStarts()) != 0 {
					t.Fatalf("directory the owner did not grant: plan %+v, starts %+v", res, env.hub.recordedStarts())
				}
				return
			}
			if res.IsError {
				t.Fatalf("task_plan: %+v", res)
			}
			env.waitForContinuationStart("box", proto.ModeDefault)
			if cwd := env.hub.recordedStarts()[0].params["cwd"]; cwd != "/code/app" {
				t.Fatalf("started in %v, want the granted /code/app", cwd)
			}
		})
	}
}
