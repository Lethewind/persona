package t3code

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestT3IdleWithoutActivitySource(t *testing.T) {
	b := &t3codeBridge{}
	out, err := b.request(t.Context(), "runtime.check_idle", []byte("{}"))
	reply, ok := out.(map[string]bool)
	if err != nil || !ok || reply["idle"] {
		t.Fatalf("unverifiable bridge: %v %v", out, err)
	}
}

func TestT3IdleChecksUnfilteredPagesAndHeldQueue(t *testing.T) {
	for _, tc := range []struct {
		status                string
		queue, partial, quiet bool
		background            string
	}{
		{status: "completed", quiet: true},
		{status: "completed", background: "held"},
		{status: "completed", background: "unknown"},
		{status: "completed", background: "null"},
		{status: "running"}, {status: "future"}, {status: "completed", queue: true}, {status: "idle", partial: true},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				ID     string `json:"id"`
				Params struct {
					Name string         `json:"name"`
					Args map[string]any `json:"arguments"`
				} `json:"params"`
			}
			if json.NewDecoder(r.Body).Decode(&req) != nil {
				http.Error(w, "bad request", 400)
				return
			}
			data := map[string]any{}
			switch req.Params.Name {
			case "t3_thread_list":
				if req.Params.Args["includeSubagents"] != true {
					t.Error("subagents excluded")
				}
				thread := map[string]any{"threadId": "s", "status": tc.status}
				switch tc.background {
				case "held":
					thread["pendingBackgroundTasks"] = []any{map[string]any{"taskId": "held"}}
				case "null":
					thread["pendingBackgroundTasks"] = nil
				case "unknown": // An older server supplied no task inventory.
				default:
					thread["pendingBackgroundTasks"] = []any{}
				}
				data["threads"] = []any{thread}
				if tc.partial {
					data["nextCursor"] = 0
				}
			case "t3_queue":
				data["items"] = []any{}
				if tc.queue {
					data["items"] = []any{map[string]any{}}
				}
			default:
				t.Errorf("unexpected tool %q", req.Params.Name)
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"structuredContent": data}})
		}))
		b := &t3codeBridge{mcp: newT3CodeMCP(srv.URL, "fixture")}
		got := b.checkIdle(t.Context())
		srv.Close()
		if got != tc.quiet {
			t.Errorf("%+v got idle=%t", tc, got)
		}
	}
}
