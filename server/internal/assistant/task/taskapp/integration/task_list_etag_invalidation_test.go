package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestTasks304InvalidatesOnEveryTaskMutation verifies that GET /api/v1/tasks never serves a stale
// 304 Not Modified after any task field edit, lifecycle transition, settings/direction change, or
// linked agent run state change, while returning 304 on unchanged conditional requests.
func TestTasks304InvalidatesOnEveryTaskMutation(t *testing.T) {
	svc := newService(assistant.Options{Hub: cardsNode{}, Logf: func(string, ...any) {}})
	t.Cleanup(svc.Close)

	do := func(method, target, body, inm string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set(w.RoleHeader, "full")
		if inm != "" {
			req.Header.Set("If-None-Match", inm)
		}
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, req)
		return rec
	}
	must := func(method, target, body string) *httptest.ResponseRecorder {
		t.Helper()
		rec := do(method, target, body, "")
		if rec.Code != http.StatusOK && rec.Code != http.StatusCreated && rec.Code != http.StatusNoContent {
			t.Fatalf("%s %s -> %d %s", method, target, rec.Code, rec.Body)
		}
		return rec
	}

	assertFreshAndSteady := func(label, prevETag string) (string, w.TaskList) {
		t.Helper()
		res := do(http.MethodGet, "/api/v1/tasks", "", prevETag)
		if res.Code != http.StatusOK {
			t.Fatalf("%s: conditional GET with previous ETag %q returned %d, want 200 (stale 304!)", label, prevETag, res.Code)
		}
		newETag := res.Header().Get("ETag")
		if newETag == "" || newETag == prevETag {
			t.Fatalf("%s: ETag did not advance (prev=%q, new=%q)", label, prevETag, newETag)
		}
		var list w.TaskList
		if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil {
			t.Fatalf("%s: decode TaskList: %v", label, err)
		}
		res304 := do(http.MethodGet, "/api/v1/tasks", "", newETag)
		if res304.Code != http.StatusNotModified {
			t.Fatalf("%s: steady conditional GET with new ETag %q returned %d, want 304", label, newETag, res304.Code)
		}
		return newETag, list
	}

	// Seed one task and establish baseline ETag.
	var created w.TaskWriteReply
	if err := json.Unmarshal(must(http.MethodPost, "/api/v1/tasks", `{"title":"Baseline task"}`).Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	id := created.Task.ID.String()
	etag, list := assertFreshAndSteady("initial", "")
	if list.Counts.Open != 1 || list.Counts.Closed != 0 {
		t.Fatalf("initial counts = %+v", list.Counts)
	}

	// 1. Title edit
	must(http.MethodPatch, "/api/v1/tasks/"+id, `{"title":"Renamed task"}`)
	etag, list = assertFreshAndSteady("title_edit", etag)
	if len(list.Tasks) != 1 || string(list.Tasks[0].Title) != "Renamed task" {
		t.Fatalf("title_edit list = %+v", list.Tasks)
	}

	// 2. Priority edit
	must(http.MethodPatch, "/api/v1/tasks/"+id, `{"priority":"high"}`)
	etag, list = assertFreshAndSteady("priority_edit", etag)
	if list.Tasks[0].Priority != w.CoreTaskPriorityHigh {
		t.Fatalf("priority_edit got %q", list.Tasks[0].Priority)
	}

	// 3. Due time edit
	due := time.Date(2027, 5, 1, 12, 0, 0, 0, time.UTC).Format(time.RFC3339)
	must(http.MethodPatch, "/api/v1/tasks/"+id, `{"due_at":"`+due+`"}`)
	etag, list = assertFreshAndSteady("due_at_edit", etag)
	if list.Tasks[0].DueAt.IsZero() {
		t.Fatal("due_at_edit did not populate DueAt")
	}

	// 4. Quiet toggle
	must(http.MethodPut, "/api/v1/tasks/"+id+"/quiet", `{"quiet":true}`)
	etag, list = assertFreshAndSteady("quiet_on", etag)
	if !list.Tasks[0].Quiet {
		t.Fatal("quiet_on did not set Quiet=true")
	}

	// 5. Seen timestamp
	must(http.MethodPut, "/api/v1/tasks/"+id+"/seen", "")
	etag, list = assertFreshAndSteady("seen_mark", etag)
	if list.Tasks[0].SeenAt.IsZero() {
		t.Fatal("seen_mark did not populate SeenAt")
	}

	// 6. Direction membership & task-list settings change
	must(http.MethodPatch, "/api/v1/tasks/"+id, `{"direction_id":"dir_alpha"}`)
	etag, list = assertFreshAndSteady("direction_assign", etag)
	if string(list.Tasks[0].DirectionID) != "dir_alpha" {
		t.Fatalf("direction_assign got %q", list.Tasks[0].DirectionID)
	}
	prevRev := do(http.MethodGet, "/api/v1/tasks", "", "").Header().Get(w.TaskRevisionHeader)
	must(http.MethodPut, "/api/v1/assistant", `{"direction_decisions_wait":true}`)
	revRec := do(http.MethodGet, "/api/v1/tasks/revision", "", prevRev)
	if revRec.Code != http.StatusOK {
		t.Fatalf("settings_change /api/v1/tasks/revision with prev revision %q returned %d, want 200", prevRev, revRec.Code)
	}
	if newRev := revRec.Header().Get(w.TaskRevisionHeader); newRev == "" || newRev == prevRev {
		t.Fatalf("settings_change did not advance %s: %q -> %q", w.TaskRevisionHeader, prevRev, newRev)
	}

	// 7. Lifecycle transitions: done -> reopen -> cancel
	must(http.MethodPatch, "/api/v1/tasks/"+id, `{"done":true}`)
	etag, list = assertFreshAndSteady("mark_done", etag)
	if list.Counts.Open != 0 || list.Counts.Closed != 1 {
		t.Fatalf("mark_done counts = %+v", list.Counts)
	}

	must(http.MethodPatch, "/api/v1/tasks/"+id, `{"done":false}`)
	etag, list = assertFreshAndSteady("reopen", etag)
	if list.Counts.Open != 1 || list.Counts.Closed != 0 {
		t.Fatalf("reopen counts = %+v", list.Counts)
	}

	must(http.MethodPost, "/api/v1/todos/"+id+"/cancel", `{"reason":"Superseded"}`)
	etag, list = assertFreshAndSteady("cancel", etag)
	if list.Counts.Open != 0 || list.Counts.Closed != 1 || list.Tasks[0].CancelledAt.IsZero() {
		t.Fatalf("cancel list = %+v", list)
	}

	// 8. Creating a second task and deleting it must each invalidate ETag.
	var second w.TaskWriteReply
	if err := json.Unmarshal(must(http.MethodPost, "/api/v1/tasks", `{"title":"Second task"}`).Body.Bytes(), &second); err != nil {
		t.Fatal(err)
	}
	etag, list = assertFreshAndSteady("create_second", etag)
	if list.Counts.Open != 1 || list.Counts.Closed != 1 {
		t.Fatalf("create_second counts = %+v", list.Counts)
	}
	must(http.MethodDelete, "/api/v1/tasks/"+second.Task.ID.String(), "")
	_, list = assertFreshAndSteady("delete_second", etag)
	if list.Counts.Open != 0 || list.Counts.Closed != 1 {
		t.Fatalf("delete_second counts = %+v", list.Counts)
	}
}

// TestTasks304SettleWindowFastPathAndConcurrentIsolation verifies at production scale (104 open + 2,308 closed):
//  1. Steady conditional 304 takes 0 heavy store queries.
//  2. Inside the post-MarkMachine settle window, after one fresh 200 build, subsequent conditional 304s take
//     0 heavy queries, and a second run transition immediately invalidates 304 back to 200.
//  3. An external cold-row edit (seq + ColdHeaderVersion change) immediately invalidates cold cache and surfaces the edit.
//  4. Concurrent conditional 304s on /api/v1/tasks do not block behind a slow/stalled /api/v1/todos 200 build.
func TestTasks304SettleWindowFastPathAndConcurrentIsolation(t *testing.T) {
	ctx := context.Background()
	svc, st, devs := newScale2400Service(t)

	// 1. Cold build + steady 304 with 0 heavy queries.
	cold := doScaleReq(svc, "/api/v1/tasks", "")
	if cold.Code != http.StatusOK {
		t.Fatalf("cold = %d %s", cold.Code, cold.Body)
	}
	etag := cold.Header().Get("ETag")
	st.resetCounts()
	if res := doScaleReq(svc, "/api/v1/tasks", etag); res.Code != http.StatusNotModified {
		t.Fatalf("steady 304 = %d", res.Code)
	}
	if got := st.totalHeavyQueries(); got != 0 {
		t.Fatalf("steady 304 ran %d heavy queries, want 0", got)
	}

	// 2. Linked-run state transition (working -> needs_you) arms Settle:
	//    first conditional GET with old ETag must return 200 with needs_you=1.
	now := time.Now().UTC()
	asking := []proto.Session{{
		SessionID:           "run_linked",
		Title:               "Linked worker",
		State:               proto.StateNeedsYou,
		Status:              proto.StatusBlocked,
		PendingInteractions: 1,
		Asks:                "Approve plan?",
		StateSince:          now,
		UpdatedAt:           now,
	}}
	devs.setSessions("mac", asking)
	svc.SessionsChanged(ctx, w.DeviceSessions{MachineID: "mac", Sessions: asking})

	fresh := doScaleReq(svc, "/api/v1/tasks", etag)
	if fresh.Code != http.StatusOK {
		t.Fatalf("post-MarkMachine GET with old ETag = %d, want 200", fresh.Code)
	}
	var list w.TaskList
	if err := json.Unmarshal(fresh.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Counts.NeedsYou != 1 {
		t.Fatalf("post-MarkMachine needs_you = %d, want 1", list.Counts.NeedsYou)
	}
	etag2 := fresh.Header().Get("ETag")
	if etag2 == "" || etag2 == etag {
		t.Fatalf("ETag did not change after run transition: %q -> %q", etag, etag2)
	}

	// Subsequent conditional GETs during the same settle window must hit early 304 with 0 heavy queries.
	st.resetCounts()
	for range 5 {
		if res := doScaleReq(svc, "/api/v1/tasks", etag2); res.Code != http.StatusNotModified {
			t.Fatalf("settle-window 304 = %d, want 304", res.Code)
		}
	}
	if got := st.totalHeavyQueries(); got != 0 {
		t.Fatalf("settle-window 304 ran %d heavy queries, want 0", got)
	}

	// A second run transition (needs_you -> working) during the same settle window must immediately invalidate 304.
	resumed := []proto.Session{{
		SessionID:  "run_linked",
		Title:      "Linked worker",
		State:      proto.StateWorking,
		Status:     proto.StatusWorking,
		StateSince: now.Add(time.Second),
		UpdatedAt:  now.Add(time.Second),
		Activity:   "resumed",
	}}
	devs.setSessions("mac", resumed)
	svc.SessionsChanged(ctx, w.DeviceSessions{MachineID: "mac", Sessions: resumed})

	afterSecond := doScaleReq(svc, "/api/v1/tasks", etag2)
	if afterSecond.Code != http.StatusOK {
		t.Fatalf("second MarkMachine GET with settle ETag = %d, want 200", afterSecond.Code)
	}
	var list2 w.TaskList
	if err := json.Unmarshal(afterSecond.Body.Bytes(), &list2); err != nil {
		t.Fatal(err)
	}
	if list2.Counts.NeedsYou != 0 {
		t.Fatalf("after resume needs_you = %d, want 0", list2.Counts.NeedsYou)
	}

	// 3. External cold-row mutation with UNCHANGED seq (e.g. second connection writing assistant.todo_stages,
	//    todo_agents, todo_spaces, or todo_images outside todo_list_seq triggers) must still invalidate the
	//    cold-header cache via ColdHeaderVersion and surface the updated cold row.
	st.mu.Lock()
	coldRow := st.todos["todo_closed_0000"]
	coldRow.Title = "Externally stage-updated historical task"
	st.todos["todo_closed_0000"] = coldRow
	st.mu.Unlock()
	st.coldVerEpoch.Add(1)

	afterUntrackedColdEdit := doScaleReq(svc, "/api/v1/tasks?status=closed&q=stage-updated", "")
	if afterUntrackedColdEdit.Code != http.StatusOK {
		t.Fatalf("untracked-seq cold edit GET = %d, want 200", afterUntrackedColdEdit.Code)
	}
	if !strings.Contains(afterUntrackedColdEdit.Body.String(), "Externally stage-updated historical task") {
		t.Fatal("cold-header cache served stale title when ColdHeaderVersion changed without seq bump")
	}

	// External cold-row mutation with seq + ColdHeaderVersion change also invalidates cleanly.
	st.mu.Lock()
	coldRow = st.todos["todo_closed_0000"]
	coldRow.Title = "Externally renamed historical task"
	st.todos["todo_closed_0000"] = coldRow
	st.mu.Unlock()
	st.coldVerEpoch.Add(1)
	st.seq.Add(1)

	afterColdEdit := doScaleReq(svc, "/api/v1/tasks?status=closed&q=Externally+renamed", "")
	if afterColdEdit.Code != http.StatusOK {
		t.Fatalf("cold edit GET = %d, want 200", afterColdEdit.Code)
	}
	if !strings.Contains(afterColdEdit.Body.String(), "Externally renamed historical task") {
		t.Fatal("cold-header cache served stale title after ColdHeaderVersion changed")
	}

	// Re-warm default page ETag for concurrent isolation check.
	warm := doScaleReq(svc, "/api/v1/tasks", "")
	if warm.Code != http.StatusOK {
		t.Fatalf("re-warm = %d", warm.Code)
	}
	warmETag := warm.Header().Get("ETag")

	// 4. Block an uncached /api/v1/todos 200 build inside TodoStagesByID and prove concurrent
	//    conditional 304s on /api/v1/tasks finish immediately without blocking on the slow 200 build.
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	st.mu.Lock()
	st.onStagesRead = func() {
		once.Do(func() {
			close(entered)
			<-release
		})
	}
	st.mu.Unlock()

	slowDone := make(chan int, 1)
	go func() {
		res := doScaleReq(svc, "/api/v1/todos?closed_limit=50", "")
		slowDone <- res.Code
	}()

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("slow /api/v1/todos build did not enter TodoStagesByID")
	}

	fastDone := make(chan struct{})
	go func() {
		defer close(fastDone)
		var wg sync.WaitGroup
		for range 12 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				res := doScaleReq(svc, "/api/v1/tasks", warmETag)
				if res.Code != http.StatusNotModified {
					t.Errorf("concurrent 304 = %d, want 304", res.Code)
				}
			}()
		}
		wg.Wait()
	}()

	select {
	case <-fastDone:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("conditional 304 requests blocked behind slow /api/v1/todos 200 build")
	}

	close(release)
	if code := <-slowDone; code != http.StatusOK {
		t.Fatalf("slow /api/v1/todos build = %d, want 200", code)
	}
}
