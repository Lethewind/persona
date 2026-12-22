package plancheck

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	dc "github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchcontrol"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func bindings(t *testing.T, database *db.DB) []db.WorkEvent {
	t.Helper()
	events, err := database.WorkEvents(t.Context(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var rows []db.WorkEvent
	for _, ev := range events {
		if ev.Kind == "dispatch_binding" {
			rows = append(rows, ev)
		}
	}
	return rows
}

func Recovered(t *testing.T, database *db.DB, key string) {
	rows := bindings(t, database)
	if len(rows) != 1 || rows[0].Detail["action_key"] != key || rows[0].SessionID != "already-launched" || rows[0].Detail["match"] != "unknown" || rows[0].Detail["requested_model"] != nil || rows[0].Detail["requested_effort"] != nil {
		t.Fatal("wrong recovered binding", rows)
	}
}

func QualityBinding(t *testing.T, database *db.DB, todo string, enable func(bool), replace func(context.Context) (*assistantwire.TodoContextHandoff, error)) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	if dc.RequestTarget(ctx, database, nil) != nil {
		t.Fatal("default collected")
	}
	enable(true)
	run, err := database.ReadTodoRun(ctx, todo)
	must(err)
	key := dc.Digest("proposal")
	initial := func(op, key string) error {
		return dc.RecordStart(ctx, database, todo, "box", "agent01", op, key, &run, &dc.Receipt{Model: "seed"})
	}
	must(initial("private-op", key))
	must(initial("private-op", key))
	second := secondQuality(t, database, todo, nil)
	h, err := replace(second)
	must(err)
	if h == nil || h.DeliveryStatus != "accepted" {
		t.Fatal("no accepted handoff")
	}
	must(initial("late", ""))
	replay := func() error {
		return dc.RecordReplacement(ctx, database, todo, string(h.OperationID), h, &dc.Receipt{Model: "different"}, &run)
	}
	must(replay())
	enable(false)
	if dc.RequestTarget(ctx, database, nil) != nil {
		t.Fatal("disabled collected")
	}
	must(dc.RecordStart(ctx, database, todo, string(h.TargetMachine), string(h.TargetSession), "closed", "", &run, &dc.Receipt{Model: "closed"}))
	rows := bindings(t, database)
	if len(rows) != 2 {
		t.Fatalf("bindings %d", len(rows))
	}
	a, b := rows[0].Detail, rows[1].Detail
	if a["action_key"] != key || b["action_kind"] != "quality_next" || b["action_key"] != dc.Digest("quality_next", todo, string(h.OperationID)) || b["attempt_id"] == a["attempt_id"] || b["requested_model"] != "gpt-5" || rows[1].SessionID != string(h.TargetSession) {
		t.Fatal("wrong target binding", a, b)
	}
	checkUnknown(t, rows)
}

func checkUnknown(t *testing.T, rows []db.WorkEvent) {
	t.Helper()
	for _, r := range rows {
		d := r.Detail
		if d["match"] != "unknown" || d["request_id"] != nil || d["served_model"] != nil || d["served_effort"] != nil {
			t.Fatal("invented receipt")
		}
	}
}

func OwnerReplay(t *testing.T, database *db.DB, todo string, request func(string, string, string) *httptest.ResponseRecorder, restart func(), starts func() int) {
	decode := func(w *httptest.ResponseRecorder) assistantwire.TodoContextHandoff {
		var result struct {
			Handoff assistantwire.TodoContextHandoff `json:"handoff"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result.Handoff
	}
	w := request("POST", "/api/v1/todos/"+todo+"/handoff",
		`{"operation_id":"op_pg_1","launcher":"codex","prompt":"Continue with Postgres persistence."}`)
	if w.Code != http.StatusOK {
		t.Fatalf("handoff = %d %s", w.Code, w.Body.String())
	}
	got := decode(w)
	// Reload in a brand new Service backed by the same database: handoff survives restarts
	// and preserves idempotency for op_pg_1.
	restart()
	listW := request("GET", "/api/v1/todos/"+todo+"/handoffs", "")
	if listW.Code != http.StatusOK {
		t.Fatalf("restarted GET handoffs = %d %s", listW.Code, listW.Body.String())
	}
	var listed struct {
		Handoffs []assistantwire.TodoContextHandoff `json:"handoffs"`
	}
	if err := json.Unmarshal(listW.Body.Bytes(), &listed); err != nil || len(listed.Handoffs) != 1 {
		t.Fatalf("restarted handoffs mismatch: %+v err=%v", listed, err)
	}
	if listed.Handoffs[0].ID != got.ID || listed.Handoffs[0].DeliveryStatus != "accepted" ||
		listed.Handoffs[0].Summary != got.Summary {
		t.Fatalf("restarted handoff did not preserve exact fields: %+v", listed.Handoffs[0])
	}
	if !strings.Contains(listed.Handoffs[0].Summary, "Single-flight per token key") {
		t.Fatalf("persisted handoff summary missing recorded decision:\n%s", listed.Handoffs[0].Summary)
	}
	// Retrying op_pg_1 after restart stays strictly idempotent via the Postgres unique index.
	startsBefore := starts()
	retryW := request("POST", "/api/v1/todos/"+todo+"/handoff",
		`{"operation_id":"op_pg_1","launcher":"codex","prompt":"Continue with Postgres persistence."}`)
	if retryW.Code != http.StatusOK {
		t.Fatalf("restarted idempotent retry = %d %s", retryW.Code, retryW.Body.String())
	}
	retried := decode(retryW)
	if retried.ID != got.ID {
		t.Fatalf("restarted retry created new handoff: %+v", retried)
	}
	if starts() != startsBefore {
		t.Fatalf("restarted retry started another worker: before=%d after=%d", startsBefore, starts())
	}
	if len(bindings(t, database)) != 0 {
		t.Fatal("ordinary handoff marked")
	}
}

func secondQuality(t *testing.T, database *db.DB, todo string, between func()) context.Context {
	t.Helper()
	ctx := t.Context()
	read := func(i int) (string, string, int, time.Time, []assistantwire.ReviewCheck) {
		return "rework", "quality_defect", i + 1, time.Unix(int64(i+1), 0), []assistantwire.ReviewCheck{{Criterion: "test", Evidence: []string{"one", "two"}[i]}}
	}
	first, _, err := dc.Quality(ctx, database, todo, "", 1, read)
	if err != nil {
		t.Fatal(err)
	}
	if between != nil {
		between()
	}
	second, _, err := dc.Quality(ctx, database, todo, "", 2, read)
	if err != nil {
		t.Fatal(err)
	}
	if dc.QualityNext(ctx, todo, "next", 1, 2) || dc.QualityNext(first, todo, "next", 1, 2) || dc.QualityNext(second, todo, "retry", 1, 2) || !dc.QualityNext(second, todo, "next", 1, 2) {
		t.Fatal("wrong quality marker")
	}
	return second
}

func replacementStart(t *testing.T, second context.Context, replace func(context.Context) (*assistantwire.TodoContextHandoff, error), starts func() []map[string]any) (*assistantwire.TodoContextHandoff, map[string]any, int) {
	t.Helper()
	before := len(starts())
	h, err := replace(second)
	if err != nil || h == nil || h.DeliveryStatus != "accepted" || h.OperationID == "" || h.ID == "" {
		t.Fatalf("replacement not accepted: %+v err=%v", h, err)
	}
	sent := starts()
	if len(sent) != before+1 {
		t.Fatalf("replacement starts: %d", len(sent)-before)
	}
	return h, sent[before], len(sent)
}

func ObservationDisabled(t *testing.T, database *db.DB, todo string, replace func(context.Context) (*assistantwire.TodoContextHandoff, error), starts func() []map[string]any) {
	t.Helper()
	replacementStart(t, secondQuality(t, database, todo, nil), replace, starts)
	if rows := bindings(t, database); len(rows) != 0 {
		t.Fatalf("disabled collection wrote %d bindings", len(rows))
	}
	raw, err := dc.Samples(t.Context(), database)
	if err != nil || !strings.Contains(raw, `"total":0`) || !strings.Contains(raw, `"first_stall_at":null`) {
		t.Fatalf("disabled observation: %s err=%v", raw, err)
	}
}

// QualityHandoff amends the brief between the two reviews and replays the accepted operation.
func QualityHandoff(t *testing.T, database *db.DB, todo string, original []string,
	amend func([]string) []string, replace func(context.Context) (*assistantwire.TodoContextHandoff, error),
	starts func() []map[string]any, replay func(string) (*assistantwire.TodoContextHandoff, int, error),
	audits func() ([]assistantwire.TodoContextHandoff, error)) {
	t.Helper()
	const added = "Gamma white-list requirement survives the second handoff"
	if len(original) != 2 {
		t.Fatalf("original criteria: %v", original)
	}
	want := append(slices.Clone(original), added)
	second := secondQuality(t, database, todo, func() {
		if got := amend(slices.Clone(want)); !slices.Equal(got, want) {
			t.Fatalf("effective criteria %v, want %v", got, want)
		}
	})
	h, payload, count := replacementStart(t, second, replace, starts)
	goal, _ := payload["goal"].(string)
	for _, criterion := range want {
		if !strings.Contains(goal, criterion) {
			t.Fatalf("replacement goal missing %q", criterion)
		}
	}
	if prompt, _ := payload["prompt"].(string); !strings.Contains(prompt, "continue") {
		t.Fatal("missing rework instruction")
	}
	again, code, err := replay(string(h.OperationID))
	if err != nil || code != http.StatusOK || again == nil || again.ID != h.ID {
		t.Fatalf("replay: %+v status=%d err=%v", again, code, err)
	}
	history, err := audits()
	if err != nil || len(history) != 1 || history[0].ID != h.ID {
		t.Fatalf("handoff audits: %d err=%v", len(history), err)
	}
	if len(starts()) != count {
		t.Fatal("operation replay launched a second replacement")
	}
	rows := bindings(t, database)
	if len(rows) != 1 || rows[0].Detail["action_kind"] != "quality_next" || rows[0].SessionID != string(h.TargetSession) {
		t.Fatalf("expected one replacement binding, got %v", rows)
	}
	checkUnknown(t, rows)
}

// LauncherSwitch checks the plan response, saved handoff and exact launch payload.
// The assistant fixture supplies the actual private plan, HTTP and link operations.
func LauncherSwitch(t *testing.T, todo, brief, launcher, roleExtension string,
	request func(string, string, string, string) *httptest.ResponseRecorder,
	plan func(json.RawMessage) (string, error), findPlan func(string) string,
	repeat func(string) error, errPlanNotOpen error, linked func() string, started func() []map[string]any) {
	t.Helper()
	off := request(http.MethodPost, "/api/v1/todos/"+todo+"/handoff", `{"preview":true,"launcher":"`+launcher+`"}`, "")
	if off.Code != http.StatusOK || !strings.Contains(off.Body.String(), "deterministic_v1") || strings.Contains(off.Body.String(), `"budget":`) {
		t.Fatalf("default handoff must keep its stable renderer: %d %s", off.Code, off.Body)
	}
	// The main conversation may select another provider as part of its existing dispatch
	// authority. user_requested records provenance; it is not an extra Start requirement.
	args, _ := json.Marshal(map[string]any{
		"tasks": []map[string]any{{
			"title":  "Continue auth fix on " + launcher,
			"prompt": "Finish the remaining auth refresh test and run go test -race.", "machine": "box", "cwd": "/code/app",
			"launcher": launcher, "permission": "acceptEdits", "role": "worker", "user_requested": true,
			"continues": todo, "continues_why": "Switch launcher to continue the same to-do",
		}},
	})
	planRes, err := plan(args)
	if err != nil {
		t.Fatalf("toolTaskPlan: %v", err)
	}
	if !strings.Contains(planRes, "without asking") {
		t.Fatalf("authorized cross-launcher continuation waited for Start: %s", planRes)
	}

	planID := findPlan(planRes)
	if planID == "" {
		t.Fatalf("no plan id in response: %s", planRes)
	}
	// Repeating the already-started plan must not dispatch or inject the handoff twice.
	if err := repeat(planID); !errors.Is(err, errPlanNotOpen) {
		t.Fatalf("repeated start must reject the closed plan: %v", err)
	}
	replacement := linked()
	// Inspect via GET /api/v1/todos/{id} and GET /api/v1/todos/{id}/handoffs.
	detailW := request("GET", "/api/v1/todos/"+todo, "", "")
	if detailW.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos/%s = %d %s", todo, detailW.Code, detailW.Body.String())
	}
	var detail struct {
		Handoff *assistantwire.TodoContextHandoff `json:"handoff"`
	}
	if err := json.Unmarshal(detailW.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode detail: %v", err)
	}
	if detail.Handoff == nil {
		t.Fatalf("expected optional handoff on to-do detail: %s", detailW.Body.String())
	}
	h := detail.Handoff
	if h.Generator != "deterministic_v2" || h.Strategy != "fresh_full_summary" {
		t.Fatalf("unexpected generator/strategy: %+v", h)
	}
	if h.DeliveryStatus != "accepted" || h.TargetSession.String() != replacement || h.DeliveredAt.IsZero() {
		t.Fatalf("delivery not recorded as accepted: %+v", h)
	}
	if h.SourceSession != "agent01" || h.SourceLauncher != "claude" || h.TargetLauncher != launcher {
		t.Fatalf("source/target metadata mismatch: %+v", h)
	}
	if !strings.HasPrefix(h.BriefRevision, brief+"@") {
		t.Fatalf("brief_revision mismatch: %q", h.BriefRevision)
	}
	if len(h.SourceRanges) == 0 || h.SourceRanges[0].FromSeq != 1 || h.SourceRanges[0].ToSeq != 5 || h.SourceRanges[0].ItemCount != 5 {
		t.Fatalf("source_ranges mismatch: %+v", h.SourceRanges)
	}
	if h.DiffRef == nil || h.DiffRef.Scope != proto.ReviewUncommitted || h.DiffRef.BaseShort != "1111222" || h.DiffRef.Branch != "fix/auth-race" {
		t.Fatalf("diff_ref mismatch: %+v", h.DiffRef)
	}
	if !strings.Contains(h.Summary, "server/auth.go (+18/-4)") || !strings.Contains(h.Summary, ".env.local [refused]") || !strings.Contains(h.Summary, "Initial task prompt:\nInvestigate and fix the refresh race.") {
		t.Fatalf("summary missing workspace snapshot or refused marker:\n%s", h.Summary)
	}
	if h.Budget == nil || h.Budget.KeptTokens+h.Budget.ReservedTokens > h.Budget.LimitTokens {
		t.Fatalf("summary exceeded cap: %d runes", utf8.RuneCountInString(h.Summary))
	}

	// Verify the replacement Agent received the EXACT saved handoff BEFORE the task prompt!
	starts := started()
	if len(starts) != 1 {
		t.Fatalf("expected 1 start, got %d", len(starts))
	}
	sentPrompt, _ := starts[0]["prompt"].(string)
	handoffIdx := strings.Index(sentPrompt, prompts.ContextBody(h.Summary))
	taskIdx := strings.Index(sentPrompt, "Finish the remaining auth refresh test")
	if !strings.HasPrefix(sentPrompt, `<persona-context kind="engine-switch"`) || !strings.Contains(sentPrompt, `handoff_id="`+string(h.ID)+`"`) ||
		starts[0]["compact_handoff_id"] != string(h.ID) || handoffIdx < 0 || taskIdx <= handoffIdx {
		t.Fatalf("saved handoff was not injected before the task prompt: handoffIdx=%d taskIdx=%d", handoffIdx, taskIdx)
	}
	if starts[0]["permission_mode"] != "acceptEdits" {
		t.Fatalf("switch changed permission mode: got %v, want acceptEdits", starts[0]["permission_mode"])
	}

	// GET /api/v1/todos/{id}/handoffs lists the same artifact.
	listW := request("GET", "/api/v1/todos/"+todo+"/handoffs", "", "")
	if listW.Code != http.StatusOK {
		t.Fatalf("GET handoffs = %d %s", listW.Code, listW.Body.String())
	}
	var listed struct {
		Handoffs []assistantwire.TodoContextHandoff `json:"handoffs"`
	}
	if err := json.Unmarshal(listW.Body.Bytes(), &listed); err != nil || len(listed.Handoffs) != 1 || listed.Handoffs[0].ID != h.ID {
		t.Fatalf("handoffs list mismatch: %+v err=%v", listed, err)
	}

	// Extensions cannot inspect handoff content or execute handoffs.
	extDetail := request("GET", "/api/v1/todos/"+todo, "", roleExtension)
	if extDetail.Code == http.StatusOK {
		var extBody struct {
			Handoff *assistantwire.TodoContextHandoff `json:"handoff"`
		}
		if err := json.Unmarshal(extDetail.Body.Bytes(), &extBody); err != nil {
			t.Fatal(err)
		}
		if extBody.Handoff != nil {
			t.Fatal("extension token received private handoff on to-do detail")
		}
	}
	if extList := request("GET", "/api/v1/todos/"+todo+"/handoffs", "", roleExtension); extList.Code != http.StatusForbidden {
		t.Fatalf("extension GET handoffs = %d, want 403", extList.Code)
	}
	if extPost := request("POST", "/api/v1/todos/"+todo+"/handoff", `{"launcher":"codex"}`, roleExtension); extPost.Code != http.StatusForbidden {
		t.Fatalf("extension POST handoff = %d, want 403", extPost.Code)
	}
}
