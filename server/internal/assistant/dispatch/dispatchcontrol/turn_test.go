package dispatchcontrol

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestDispatchNativeRoundReplay(t *testing.T) {
	const action = "same_action_same_result"
	const promise = "repeated_promise_unfulfilled"
	const open = `{"todos":[{"content":"private goal","status":"in_progress","activeForm":"working"}]}`
	const done = `{"todos":[{"content":"private goal","status":"completed","activeForm":"working"}]}`
	const args = `{"command":"grep foo path1"}`
	type operation struct{ round, name, input, result string }
	a := operation{"r1", "Bash", args, "one match"}
	b := operation{"r2", "Bash", args, "one match"}
	x := operation{"r1", "TodoWrite", open, "Todos have been modified successfully."}
	y := operation{"r2", "TodoWrite", open, x.result}
	z := operation{"r3", "TodoWrite", done, x.result}
	create := operation{"r0", "TaskCreate", `{"subject":"Reproduce the crash","description":"In landscape","activeForm":"Reproducing the crash"}`, "Task #1 created successfully: Reproduce the crash"}
	u := operation{"r1", "TaskUpdate", `{"taskId":"1","status":"in_progress"}`, "Updated task #1 status"}
	v := u
	v.round = "r2"
	wait := operation{"r1", "Bash", `{"command":"sleep 1 && echo waiting"}`, "waiting"}
	wait2 := wait
	wait2.round = "r2"
	for _, tc := range []struct {
		name, want string
		ops        []operation
	}{
		{"unknown shell wait", "", []operation{wait, wait2}},
		{"task update", promise, []operation{create, u, v}},
		{"task delivery", "", []operation{create, u, v, {"r3", "TaskUpdate", `{"taskId":"1","status":"completed"}`, "Updated task #1 status"}}},
		{"empty plan reply", "", []operation{x, {"r2", "TodoWrite", open, ""}}},
		{"parallel new evidence", "", []operation{a, b, {"r2", "Bash", args, "new evidence"}}},
		{"same message parallel", "", []operation{a, a}},
		{"different messages same timestamp", action, []operation{a, b}},
		{"new evidence", "", []operation{a, {"r2", "Bash", args, "two matches"}}},
		{"changed parameters", "", []operation{a, {"r2", "Bash", `{"command":"grep foo path2"}`, "one match"}}},
		{"missing message", "", []operation{a, {"", "Bash", args, "one match"}}},
		{"missing result", "", []operation{a, {"r2", "Bash", args, ""}}},
		{"waiting", "", []operation{a, {"rw", "wait_until", `{"until":"4m"}`, "registered"}, b}},
		{"progress", "", []operation{a, b, {"r3", "Edit", `{"file_path":"a"}`, "updated"}}},
		{"parallel commitments", "", []operation{x, x}},
		{"repeated commitment", promise, []operation{x, y}},
		{"delivery clears", "", []operation{x, y, z}},
		{"delivery between", "", []operation{x, z, y}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var meta transcript.Meta
			var items []proto.Item
			for i, op := range tc.ops {
				use := fmt.Sprintf(`{"type":"assistant","uuid":"u%d","timestamp":"2026-12-16T01:01:01Z","message":{"id":%q,"role":"assistant","content":[{"type":"tool_use","name":%q,"id":"tool%d","input":%s}]}}`, i, op.round, op.name, i, op.input)
				result := fmt.Sprintf(`{"type":"user","uuid":"v%d","timestamp":"2026-12-16T01:01:01Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool%d","content":%q}]}}`, i, i, op.result)
				items = append(items, transcript.ParseLine(i*2+1, []byte(use), &meta)...)
				items = append(items, transcript.ParseLine(i*2+2, []byte(result), &meta)...)
			}
			if len(items) != 2*len(tc.ops) {
				t.Fatal("fixture lost source records")
			}
			st := &sampleMemory{mode: `{"mode":"shadow","provider":"dispatch-policy"}`}
			ok, err := Turn(t.Context(), st, "t", "p", "m", "s", time.Unix(1, 0), items)
			if err != nil || ok != (tc.want != "") {
				t.Fatal(ok, err, tc.want)
			}
			if ok {
				var row sample
				if json.Unmarshal(st.raw, &row) != nil || row.Pattern != tc.want || row.Action != "keep" || row.Proposal != "keep" || len(row.Rounds) != 2 || row.Rounds[0] == row.Rounds[1] || strings.Contains(string(st.raw), "private") {
					t.Fatal("bad sample")
				}
				if s, err := Samples(t.Context(), st); err != nil || !strings.Contains(s, `"stall_samples":1`) {
					t.Fatal(s, err)
				}
			}
		})
	}
}

func TestDispatchNoPluginOriginalRoute(t *testing.T) {
	raw := `{"mode":"shadow","provider":"dispatch-policy"}`
	report := make(chan map[string]any, 1)
	after := Start(t.Context(), nil, "core", nil, func(context.Context) (string, error) { return raw, nil }, func(context.Context, Config) (Snapshot, error) {
		return WithActionKey(Snapshot{Todo: "t", Kind: "complex_plan", Phase: "initial"}), nil
	}, func(_, _, _ string, d map[string]any) { report <- d }, func(context.Context, Snapshot, Proposal) error { t.Error("unexpected write"); return nil })
	if after == nil {
		t.Fatal("expected observation")
	}
	after("m", "s", "original", "none")
	select {
	case row := <-report:
		if row["status"] != "unavailable" || row["requested_model"] != "original" || row["action"] != "" {
			t.Fatal(row)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no fallback")
	}
}
