//go:build !assistant_shard || assistant_task

package assistant

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestCoreRepositoryTaskLinksReadMemory(t *testing.T) {
	st := newMemRepoStore()
	e := newTodoEnv(t, st)
	enableCoreTaskReads(t, e.s)
	attachTaskMCPNode(t, e.s, e.f)
	td := e.create("Review repository work")
	ctx := t.Context()

	const pr = "https://github.com/example/project/pull/11"
	const mr = "https://gitlab.com/example/group/project/-/merge_requests/11"
	inputs := []repository.LinkInput{
		{URL: "https://github.com/example/project/issues/11", Role: "reference"},
		{URL: pr, Title: "Publish the draft"},
		{URL: "https://gitlab.com/example/group/project/-/issues/11"},
		{URL: mr, Title: "Review the draft", Role: "reference"},
	}
	repos, err := repository.MergeTaskLinkDetails(nil, inputs, repository.Catalog{}, repository.LinkProvenanceUnbound)
	if err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	st.sets[td.ID] = repository.TaskSet{TodoID: td.ID, Revision: 1, Repositories: repos}
	st.mu.Unlock()
	e.s.todos.mu.Lock()
	row := e.s.todos.todos[td.ID]
	row.PRURL, row.PRStatus = pr, &TodoPRStatus{URL: pr, State: "merged", CheckedAt: time.Now()}
	row.OtherPRs = []TodoPRStatus{{URL: mr, State: "open", CheckedAt: time.Now()}}
	e.s.todos.mu.Unlock()

	core := "/api/v1/tasks/" + td.ID
	list := decodeTaskReply[assistantwire.TaskLinksReply](t, e.must(http.MethodGet, core+"/links", "")).Links
	if len(list) != 4 {
		t.Fatalf("projected links = %+v", list)
	}
	for i, want := range []struct {
		kind, ref, label, role, state string
	}{
		{"github_issue", "example/project#11", "example/project#11", "reference", ""},
		{"github_pr", "example/project#11", "Publish the draft", "delivery", "merged"},
		{"gitlab_issue", "example/group/project#11", "example/group/project#11", "delivery", ""},
		{"gitlab_mr", "example/group/project#11", "Review the draft", "reference", ""},
	} {
		link := list[i]
		if !strings.HasPrefix(string(link.ID), "repo_link:") || string(link.Kind) != want.kind || link.ExternalRef != want.ref ||
			link.SourceExtension != "repository" || string(link.Role) != want.role || string(link.DeliveryState) != want.state ||
			link.Label != want.label || link.URL != inputs[i].URL {
			t.Errorf("link %d = %+v, want %+v with URL %s", i, link, want, inputs[i].URL)
		}
	}
	detail := decodeTaskReply[taskDetails](t, e.must(http.MethodGet, core, ""))
	got := func(name, extra string) []assistantwire.TaskLinkRecord {
		t.Helper()
		args := fmt.Sprintf(`{"id":%q%s}`, td.ID, extra)
		return taskMCPReply[assistantwire.TaskLinksReply](t, callAssistantMCP(t, ctx, e.s, "server", "owner", name, args)).Links
	}
	if !reflect.DeepEqual(detail.Links, list) || !reflect.DeepEqual(got("task_get", ""), list) ||
		!reflect.DeepEqual(got("task_links", `,"action":"list"`), list) {
		t.Fatal("Core task detail, HTTP link list and MCP link views differ")
	}
	outward, err := e.s.toolTaskGet(withOutwardReader(ctx), "", json.RawMessage(fmt.Sprintf(`{"id":%q}`, td.ID)))
	if err != nil || strings.Contains(outward, `"links"`) {
		t.Fatalf("outward task_get = %s (%v)", outward, err)
	}
	if outward, err := e.s.toolTaskLinks(withOutwardReader(ctx), "server", "owner", json.RawMessage(fmt.Sprintf(`{"id":%q,"action":"list"}`, td.ID))); err == nil {
		t.Fatalf("outward task_links list exposed records: %s", outward)
	}
	if private := decodeTaskReply[taskDetails](t, e.doAs(roleAnswer, http.MethodGet, core, "")); len(private.Links) != 0 {
		t.Fatalf("answer-only detail exposed links: %+v", private.Links)
	}
}
