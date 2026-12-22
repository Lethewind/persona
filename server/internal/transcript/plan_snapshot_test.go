package transcript

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/jsonsubset"
	"github.com/nwverse/persona/server/internal/proto"
)

// planSnapshotCases are spec/fixtures/plan-snapshot's cases: plan calls with their results, and the plan each result carries
// (Item.PlanSnapshot, #29553; null: the call changed nothing).
type planSnapshotCases struct {
	Cases []struct {
		Name  string `json:"name"`
		Input struct {
			Calls []struct {
				ToolUseID string          `json:"tool_use_id"`
				Tool      string          `json:"tool"`
				Input     json.RawMessage `json:"input"`
				Result    *string         `json:"result"`
				IsError   bool            `json:"is_error"`
			} `json:"calls"`
		} `json:"input"`
		Expected struct {
			PlanSnapshots []json.RawMessage `json:"plan_snapshots"`
		} `json:"expected"`
	} `json:"cases"`
}

func readPlanSnapshotCases(t *testing.T) planSnapshotCases {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "fixtures", "plan-snapshot", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var c planSnapshotCases
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	if len(c.Cases) == 0 {
		t.Fatal("no cases")
	}
	return c
}

// sameJSON says whether a and b are the same JSON value.
func sameJSON(t *testing.T, a, b []byte) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatalf("%s: %v", a, err)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	return reflect.DeepEqual(x, y)
}

// Each result carries the whole plan as it left it, counted as Session.plan counts it and holding to
// schema/wire/plan-snapshot.schema.json; a call that changed nothing carries none. A folded run carries its last call's.
func TestPlanSnapshotFixtures(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "schema", "wire", "plan-snapshot.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	root, err := jsonsubset.Compile(data)
	if err != nil {
		t.Fatal(err)
	}
	schema, _ := root["$defs"].(map[string]any)["PlanSnapshot"].(map[string]any)
	if schema == nil {
		t.Fatal("no PlanSnapshot in the schema")
	}
	for _, c := range readPlanSnapshotCases(t).Cases {
		t.Run(c.Name, func(t *testing.T) {
			if len(c.Expected.PlanSnapshots) != len(c.Input.Calls) {
				t.Fatalf("%d calls, %d expected plans", len(c.Input.Calls), len(c.Expected.PlanSnapshots))
			}
			var m Meta
			var p planLines
			t0 := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
			var items []proto.Item
			got := map[string]*proto.PlanSnapshot{}
			for i, call := range c.Input.Calls {
				items = append(items, ParseLine(p.n+1, []byte(p.call(call.ToolUseID, call.Tool, string(call.Input), t0)), &m)...)
				t0 = t0.Add(time.Second)
				if call.Result == nil {
					continue
				}
				for _, it := range ParseLine(p.n+1, []byte(p.result(call.ToolUseID, *call.Result, call.IsError, t0)), &m) {
					if it.Kind == proto.KindToolResult && it.ToolUseID == call.ToolUseID {
						got[call.ToolUseID] = it.PlanSnapshot
					}
					items = append(items, it)
				}
				plan := got[call.ToolUseID]
				want := c.Expected.PlanSnapshots[i]
				if string(want) == "null" {
					if plan != nil {
						t.Fatalf("%s changed nothing, yet carries %+v", call.ToolUseID, plan)
					}
					continue
				}
				b, err := json.Marshal(plan)
				if err != nil {
					t.Fatal(err)
				}
				if !sameJSON(t, b, want) {
					t.Fatalf("%s carries\n%s\nwant\n%s", call.ToolUseID, b, want)
				}
				decoded, err := jsonsubset.Decode(b)
				if err != nil {
					t.Fatal(err)
				}
				if msg := jsonsubset.ValidateAt(root, schema, decoded, "$", 0); msg != "" {
					t.Fatalf("%s: %s", call.ToolUseID, msg)
				}
				// the same counts as Session.plan, which has no plan for an empty list
				if plan.Total == 0 {
					if m.Plan != nil {
						t.Fatalf("%s: an empty plan, yet Meta.Plan %+v", call.ToolUseID, m.Plan)
					}
				} else if m.Plan == nil || m.Plan.Done != plan.Done || m.Plan.Total != plan.Total || m.Plan.Current != plan.Current {
					t.Fatalf("%s: %d/%d %q, Meta.Plan %+v", call.ToolUseID, plan.Done, plan.Total, plan.Current, m.Plan)
				}
			}
			for _, it := range FoldWork(items) {
				if it.Kind != proto.KindFold {
					continue
				}
				var last *proto.PlanSnapshot
				for _, x := range items {
					if x.Seq >= it.Seq && x.Seq <= it.Fold.ThroughSeq && x.PlanSnapshot != nil {
						last = x.PlanSnapshot
					}
				}
				if it.Fold.PlanSnapshot != last {
					t.Fatalf("fold through %d carries %+v, want its last call's %+v", it.Fold.ThroughSeq, it.Fold.PlanSnapshot, last)
				}
			}
		})
	}
}

// A long subject or active form is clipped, and a long list carries its first PlanSnapshotItemsMax items while total counts
// them all.
func TestPlanSnapshotBounds(t *testing.T) {
	var m Meta
	var p planLines
	t0 := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	entries := make([]string, 0, proto.PlanSnapshotItemsMax+5)
	for i := range proto.PlanSnapshotItemsMax + 5 {
		status := "pending"
		if i == 0 {
			status = "completed"
		}
		content, activeForm := fmt.Sprintf("Step %d", i), ""
		if i == 0 {
			content, activeForm = strings.Repeat("é", proto.PlanSnapshotTextMaxRunes+1), strings.Repeat("a", 2*proto.PlanSnapshotTextMaxRunes)
		}
		entries = append(entries, todo(content, status, activeForm))
	}
	ParseLine(1, []byte(p.call("toolu_1", "TodoWrite", todos(entries...), t0)), &m)
	items := ParseLine(2, []byte(p.result("toolu_1", "ok", false, t0)), &m)
	if len(items) != 1 || items[0].PlanSnapshot == nil {
		t.Fatalf("items %+v", items)
	}
	plan := items[0].PlanSnapshot
	if plan.Total != proto.PlanSnapshotItemsMax+5 || plan.Done != 1 || len(plan.Items) != proto.PlanSnapshotItemsMax {
		t.Fatalf("%d/%d with %d items", plan.Done, plan.Total, len(plan.Items))
	}
	for _, s := range []string{plan.Items[0].Subject, plan.Items[0].ActiveForm} {
		if r := []rune(s); len(r) != proto.PlanSnapshotTextMaxRunes || r[len(r)-1] != '…' {
			t.Fatalf("%d runes: %q", len(r), s)
		}
	}
}

// A big transcript opened cold is parsed from a window at its end (window.go): the plan calls before the window still
// count, so a result in the window, also one whose call came before it, carries the whole transcript's plan, as a full
// read gives it, and so do the results of the older windows parsed later.
func TestPlanSnapshotOfAWindowCountsTheLinesBeforeIt(t *testing.T) {
	defer func(w int64) { windowBytes = w }(windowBytes)
	var p planLines
	t0 := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	var lines []string
	add := func(s string) int { lines = append(lines, s); return len(lines) }
	step := func(id, tool, input, output string) {
		add(p.call(id, tool, input, t0))
		add(p.result(id, output, false, t0))
	}
	filler := func(n int) {
		for range n {
			p.n++
			add(fmt.Sprintf(`{"type":"assistant","uuid":"u%d","timestamp":"2026-12-11T09:00:00Z","message":{"role":"assistant","id":"m%d","content":[{"type":"text","text":"%s"}]}}`,
				p.n, p.n, strings.Repeat("working ", 20)))
		}
	}
	step("toolu_1", "TaskCreate", `{"subject":"Reproduce the crash","activeForm":"Reproducing the crash"}`, "Task #1 created successfully: Reproduce the crash")
	step("toolu_2", "TaskCreate", `{"subject":"Fix the layout"}`, "Task #2 created successfully: Fix the layout")
	filler(200)
	step("toolu_3", "TaskCreate", `{"subject":"Open a PR"}`, "Task #3 created successfully: Open a PR")
	step("toolu_4", "TaskUpdate", `{"taskId":"1","status":"completed"}`, "Updated task #1 status")
	filler(200)
	add(p.call("toolu_5", "TaskUpdate", `{"taskId":"2","status":"in_progress"}`, t0))
	resultLine := add(p.result("toolu_5", "Updated task #2 status", false, t0))
	filler(5)
	step("toolu_6", "TaskUpdate", `{"taskId":"3","status":"in_progress"}`, "Updated task #3 status")
	data := []byte(strings.Join(lines, "\n") + "\n")
	path := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	plans := func(items []proto.Item) map[string]*proto.PlanSnapshot {
		out := map[string]*proto.PlanSnapshot{}
		for _, it := range items {
			if it.Kind == proto.KindToolResult {
				out[it.ToolUseID] = it.PlanSnapshot
			}
		}
		return out
	}
	windowBytes = 1 << 40
	full := NewFile(path)
	if _, err := full.Refresh(); err != nil {
		t.Fatal(err)
	}
	all, _, _ := full.Page(0, 1000)
	want := plans(all)
	if len(want) != 6 || want["toolu_5"] == nil || want["toolu_5"].Total != 3 || want["toolu_6"].Done != 1 {
		t.Fatalf("full read: %+v", want)
	}

	// the window starts at toolu_5's result: its call is in the lines before
	start := 0
	for i := range resultLine - 1 {
		start += len(lines[i]) + 1
	}
	windowBytes = int64(len(data) - start - 1)
	f := NewFile(path)
	if _, err := f.Refresh(); err != nil {
		t.Fatal(err)
	}
	if f.base != resultLine-1 {
		t.Fatalf("the window starts after line %d, want %d", f.base, resultLine-1)
	}
	page, _, _ := f.Page(0, 20)
	got := plans(page)
	for _, id := range []string{"toolu_5", "toolu_6"} {
		if !reflect.DeepEqual(got[id], want[id]) {
			t.Fatalf("%s in the window carries %+v, a full read %+v", id, got[id], want[id])
		}
	}
	if pl := f.meta.Plan; pl == nil || pl.Done != 1 || pl.Total != 3 {
		t.Fatalf("the window's plan: %+v", pl)
	}
	f.mu.Lock()
	for f.base > 0 && f.loadOlder() > 0 { // back to the first line, a window at a time
	}
	base, older := f.base, slices.Clone(f.items)
	f.mu.Unlock()
	if base != 0 {
		t.Fatalf("parsed back to line %d", base)
	}
	if got := plans(older); !reflect.DeepEqual(got, want) {
		t.Fatalf("older windows carry %+v, a full read %+v", got, want)
	}
}

// planSeed gives up on a call whose result does not come within planSeedLookahead lines (an interrupted turn), and
// reads only the lines it needs.
func TestPlanSeedUnansweredCall(t *testing.T) {
	var p planLines
	t0 := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	lines := map[int]string{
		1: p.call("toolu_1", "TaskCreate", `{"subject":"Read the log"}`, t0),
		2: p.result("toolu_1", "Task #1 created successfully: Read the log", false, t0),
		3: p.call("toolu_2", "TaskCreate", `{"subject":"Never answered"}`, t0),
	}
	far := 3 + planSeedLookahead + 1
	lines[far] = p.result("toolu_2", "Task #2 created successfully: Never answered", false, t0)
	var read []int
	m := planSeed([]int{1, 3}, far+1, false, false, func(n int) []byte {
		read = append(read, n)
		if s, ok := lines[n]; ok {
			return []byte(s)
		}
		return []byte(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"x"}]}}`)
	}, func(int) int64 { return 100 })
	if m.Plan == nil || m.Plan.Total != 1 || len(m.planUses) != 0 {
		t.Fatalf("plan %+v, waiting %v", m.Plan, m.planUses)
	}
	if read[0] != 1 || read[1] != 2 || read[2] != 3 || read[len(read)-1] != 3+planSeedLookahead {
		t.Fatalf("read lines %v…%v", read[:3], read[len(read)-1])
	}
}

// The window scan finds the call of every plan tool trackPlan follows (planSeed reads only those lines), and not a
// line that only names a tool starting with "Task" or quotes a task's result.
func TestScanFindsEveryPlanToolCall(t *testing.T) {
	names := slices.Sorted(maps.Keys(planTools))
	lines := []string{`{"type":"user","message":{"role":"user","content":"Plan the fix"}}`}
	var want []int
	for i, name := range names {
		lines = append(lines, fmt.Sprintf(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t%d","name":%q,"input":{}}]}}`, i, name))
		want = append(want, len(lines))
		lines = append(lines, fmt.Sprintf(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t%d","content":"Task #1 created successfully: TaskList"}]}}`, i))
	}
	lines = append(lines, `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"o","name":"TaskOutput","input":{}}]}}`)
	path := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fh, err := openTranscript(path)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	st, err := statOpenedTranscript(fh)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, _, _, plan, _, _, err := scanLines(fh, st.Size())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(plan, want) {
		t.Fatalf("plan calls on lines %v, want %v (%v)", plan, want, names)
	}
}

// taskFields.str reads a field as the decoder does: a string as its text (a plain one without the decoder), a number
// or a boolean as written, anything else as none.
func TestTaskFieldsStrMatchesTheDecoder(t *testing.T) {
	want := func(raw string) *string {
		var value any
		if json.Unmarshal([]byte(raw), &value) != nil {
			return nil
		}
		switch v := value.(type) {
		case string:
			return &v
		case float64, bool:
			return &raw
		}
		return nil
	}
	for _, raw := range []string{`"Fix the layout"`, `"修复布局"`, `"a\"b"`, `"line\nbreak"`, `"été"`, `"tab	in"`,
		"\"bad \xff utf8\"", `"`, `""`, `"unterminated`, `12`, `-1.5`, `true`, `false`, `null`, `{"a":1}`, `[1]`, ``, `x`} {
		got := taskFields{"k": json.RawMessage(raw)}.str("k")
		w := want(raw)
		if (got == nil) != (w == nil) || got != nil && *got != *w {
			t.Errorf("str(%q) = %v, the decoder %v", raw, deref(got), deref(w))
		}
	}
}

func deref(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}
