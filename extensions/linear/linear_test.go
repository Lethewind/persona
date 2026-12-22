package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

const testKey = "synthetic-linear-key"

// maxQueryComplexity is Linear's documented limit for a single query; it always rejects more.
const maxQueryComplexity = 10000

var (
	graphToken = regexp.MustCompile(`\([^()]*\)|[{}]|[_A-Za-z][_0-9A-Za-z]*|[^\s,]`)
	graphName  = regexp.MustCompile(`^[_A-Za-z]`)
	firstArg   = regexp.MustCompile(`\bfirst:\s*(\d+)`)
)

type graphField struct {
	name, args string
	children   []graphField // nil for a property
}

// queryComplexity scores a GraphQL document by the rule on linear.app/developers/rate-limiting:
// a property costs 0.1, an object 1, and a connection multiplies its children by its first:
// argument, or by 50 without one. It counts tenths and rounds the total up like Linear does.
func queryComplexity(doc string) (int, error) {
	toks := graphToken.FindAllString(doc, -1)
	start := slices.Index(toks, "{")
	if start < 0 {
		return 0, errors.New("no selection set")
	}
	fields, next, err := parseSelection(toks, start+1)
	if err != nil {
		return 0, err
	}
	if next != len(toks) {
		return 0, fmt.Errorf("unexpected %q after the operation", toks[next])
	}
	tenths := 0
	for _, f := range fields {
		tenths += fieldTenths(f)
	}
	return (tenths + 9) / 10, nil
}

// parseSelection reads fields up to the brace that closes the current selection set.
func parseSelection(toks []string, i int) ([]graphField, int, error) {
	var fields []graphField
	for i < len(toks) && toks[i] != "}" {
		if !graphName.MatchString(toks[i]) {
			return nil, 0, fmt.Errorf("unexpected %q in a selection set", toks[i])
		}
		f := graphField{name: toks[i]}
		i++
		if i < len(toks) && strings.HasPrefix(toks[i], "(") {
			f.args, i = toks[i], i+1
		}
		if i < len(toks) && toks[i] == "{" {
			children, next, err := parseSelection(toks, i+1)
			if err != nil {
				return nil, 0, err
			}
			if len(children) == 0 {
				return nil, 0, fmt.Errorf("empty selection set under %s", f.name)
			}
			f.children, i = children, next
		}
		fields = append(fields, f)
	}
	if i >= len(toks) {
		return nil, 0, errors.New("unclosed selection set")
	}
	return fields, i + 1, nil
}

func fieldTenths(f graphField) int {
	if f.children == nil {
		return 1
	}
	inner, connection := 0, false
	for _, c := range f.children {
		inner += fieldTenths(c)
		connection = connection || c.name == "nodes"
	}
	if m := firstArg.FindStringSubmatch(f.args); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n * inner
	}
	if connection {
		return 50 * inner
	}
	return 10 + inner
}

type fakeLinear struct {
	srv      *httptest.Server
	mu       sync.Mutex
	requests []graphRequest
}

func newFakeLinear(t *testing.T) *fakeLinear {
	f := &fakeLinear{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != testKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req graphRequest
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)
		f.mu.Lock()
		f.requests = append(f.requests, req)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if cost, err := queryComplexity(req.Query); err != nil || cost > maxQueryComplexity {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"errors":[{"message":"Query too complex","extensions":{"code":"INPUT_ERROR"}}]}`)
			return
		}
		switch {
		case strings.Contains(req.Query, "query Assigned"):
			fmt.Fprint(w, `{"data":{"viewer":{"assignedIssues":{"nodes":[{"id":"issue-uuid-1","identifier":"ENG-123","title":"Review offline reading","priority":2,"url":"https://linear.app/example/issue/ENG-123","dueDate":"2026-11-15","updatedAt":"2026-11-09T10:00:00Z","state":{"id":"state-started","name":"In Progress","type":"started"},"team":{"id":"team-eng","key":"ENG","name":"Engineering"},"assignee":{"id":"user-1","name":"Example User","displayName":"Example User"},"project":{"id":"project-reader","name":"Reader"}}],"pageInfo":{"hasNextPage":true,"endCursor":"cursor-next"}}}}}`)
		case strings.Contains(req.Query, "query Issue("):
			fmt.Fprint(w, `{"data":{"issue":{"id":"issue-uuid-1","identifier":"ENG-123","title":"Review offline reading","description":"Keep article context and notes together.","priority":2,"url":"https://linear.app/example/issue/ENG-123","dueDate":"2026-11-15","createdAt":"2026-11-01T10:00:00Z","updatedAt":"2026-11-09T10:00:00Z","state":{"id":"state-started","name":"In Progress","type":"started"},"team":{"id":"team-eng","key":"ENG","name":"Engineering"},"assignee":{"id":"user-1","displayName":"Example User"},"comments":{"nodes":[{"id":"comment-1","body":"Please preserve the reading context.","createdAt":"2026-11-09T11:00:00Z","user":{"id":"user-2","displayName":"Reviewer"}}]}}}}`)
		case strings.Contains(req.Query, "query Teams"):
			fmt.Fprint(w, `{"data":{"teams":{"nodes":[{"id":"team-eng","key":"ENG","name":"Engineering","states":{"nodes":[{"id":"state-started","name":"In Progress","type":"started","position":1},{"id":"state-done","name":"Done","type":"completed","position":2}],"pageInfo":{"hasNextPage":true,"endCursor":"eng-states-2"}}},{"id":"team-design","key":"DES","name":"Design","states":{"nodes":[{"id":"design-done","name":"Done","type":"completed","position":2}]}}]}}}`)
		case strings.Contains(req.Query, "query TeamStates"):
			if req.Variables["id"] != "team-eng" || req.Variables["after"] != "eng-states-2" {
				_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"message": "unexpected states page"}}})
				return
			}
			fmt.Fprint(w, `{"data":{"team":{"states":{"nodes":[{"id":"state-late","name":"Late Review","type":"started","position":51}],"pageInfo":{"hasNextPage":false,"endCursor":"eng-states-3"}}}}}`)
		case strings.Contains(req.Query, "query Issues"):
			if req.Variables["after"] == "cursor-next" {
				fmt.Fprint(w, `{"data":{"issues":{"nodes":[`+fakeIssueJSON("issue-uuid-3", "ENG-125", "Second page issue", "state-started", "In Progress", "started", 3)+`],"pageInfo":{"hasNextPage":false}}}}`)
				return
			}
			fmt.Fprint(w, `{"data":{"issues":{"nodes":[`+fakeIssueJSON("issue-uuid-1", "ENG-123", "Review offline reading", "state-started", "In Progress", "started", 2)+`,`+fakeIssueJSON("issue-uuid-2", "ENG-124", "Plan reading list", "state-todo", "Todo", "unstarted", 1)+`],"pageInfo":{"hasNextPage":true,"endCursor":"cursor-next"}}}}`)
		case strings.Contains(req.Query, "query Projects"):
			fmt.Fprint(w, `{"data":{"projects":{"nodes":[`+fakeProjectJSON("project-reader", "Reader rewrite with a deliberately long project name that must never be truncated", "ps-started", "In Progress", "started", "2026-11-01", "2027-02-15", 0.45)+`,`+fakeProjectJSON("project-home", "阅读实验室", "ps-planned", "Planned", "planned", "", "2027-01-20", 0)+`,`+fakeProjectJSON("project-nodates", "Field notes 2026", "ps-backlog", "Backlog", "backlog", "", "", 0)+`],"pageInfo":{"hasNextPage":false}}}}`)
		case strings.Contains(req.Query, "query Project("):
			fmt.Fprint(w, `{"data":{"project":`+strings.TrimSuffix(fakeProjectJSON("project-reader", "Reader rewrite", "ps-started", "In Progress", "started", "2026-11-01", "2027-02-15", 0.45), "}")+`,"content":"## Goal\nShip **offline** reading.","projectMilestones":{"nodes":[{"id":"ms-1","name":"Beta","targetDate":"2026-12-20","progress":0.5}]},"issues":{"nodes":[`+fakeIssueJSON("issue-uuid-1", "ENG-123", "Review offline reading", "state-started", "In Progress", "started", 2)+`]}}}}`)
		case strings.Contains(req.Query, "query Meta"):
			fmt.Fprint(w, `{"data":{"viewer":{"id":"user-1","name":"Example User","displayName":"Example User"},"projectStatuses":{"nodes":[{"id":"ps-backlog","name":"Backlog","type":"backlog","position":0},{"id":"ps-planned","name":"Planned","type":"planned","position":1},{"id":"ps-started","name":"In Progress","type":"started","position":2},{"id":"ps-paused","name":"Paused","type":"paused","position":3},{"id":"ps-completed","name":"Completed","type":"completed","position":4},{"id":"ps-canceled","name":"Canceled","type":"canceled","position":5}]},"users":{"nodes":[{"id":"user-1","name":"Example User","displayName":"Example User"},{"id":"user-2","name":"Reviewer","displayName":"Reviewer"}]},"issueLabels":{"nodes":[{"id":"label-bug","name":"Bug","team":{"id":"team-eng","name":"Engineering"}},{"id":"label-docs","name":"Docs"}]},"projects":{"nodes":[{"id":"project-reader","name":"Reader"}]},"cycles":{"nodes":[{"id":"cycle-7","number":7,"name":"","startsAt":"2026-12-07T00:00:00Z","endsAt":"2026-12-21T00:00:00Z","progress":0.3,"team":{"id":"team-eng","name":"Engineering"}},{"id":"cycle-design","number":2,"name":"Design 2","team":{"id":"team-design","name":"Design"}}]},"initiatives":{"nodes":[{"id":"init-1","name":"Reading 2027","status":"Active"}]}}}`)
		case strings.Contains(req.Query, "query Cycles"):
			fmt.Fprint(w, `{"data":{"cycles":{"nodes":[{"id":"cycle-7","number":7,"startsAt":"2026-12-07T00:00:00Z","endsAt":"2026-12-21T00:00:00Z","progress":0.3,"team":{"id":"team-eng","name":"Engineering"}}]}}}`)
		case strings.Contains(req.Query, "query Initiatives"):
			fmt.Fprint(w, `{"data":{"initiatives":{"nodes":[{"id":"init-1","name":"Reading 2027","status":"Active","targetDate":"2027-06-30","owner":{"id":"user-1","displayName":"Example User"},"projects":{"nodes":[{"id":"project-reader","name":"Reader"}]}}]}}}`)
		case strings.Contains(req.Query, "mutation ProjectCreate"):
			fmt.Fprint(w, `{"data":{"projectCreate":{"success":true,"project":{"id":"project-new","name":"New project","url":"https://linear.app/example/project/new"}}}}`)
		case strings.Contains(req.Query, "mutation ProjectUpdate"):
			fmt.Fprint(w, `{"data":{"projectUpdate":{"success":true,"project":{"id":"project-reader","name":"Reader"}}}}`)
		case strings.Contains(req.Query, "mutation InitiativeLink"):
			fmt.Fprint(w, `{"data":{"initiativeToProjectCreate":{"success":true}}}`)
		case strings.Contains(req.Query, "mutation MilestoneCreate"):
			fmt.Fprint(w, `{"data":{"projectMilestoneCreate":{"success":true,"projectMilestone":{"id":"ms-new","name":"GA"}}}}`)
		case strings.Contains(req.Query, "mutation Create"):
			fmt.Fprint(w, `{"data":{"issueCreate":{"success":true,"issue":{"id":"issue-new","identifier":"ENG-124","title":"New issue","url":"https://linear.app/example/issue/ENG-124"}}}}`)
		case strings.Contains(req.Query, "mutation Update"):
			fmt.Fprint(w, `{"data":{"issueUpdate":{"success":true}}}`)
		case strings.Contains(req.Query, "mutation Comment"):
			fmt.Fprint(w, `{"data":{"commentCreate":{"success":true}}}`)
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"message": "unexpected operation"}}})
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func fakeIssueJSON(id, ident, title, stateID, stateName, stateType string, priority int) string {
	return fmt.Sprintf(`{"id":%q,"identifier":%q,"title":%q,"priority":%d,"url":"https://linear.app/example/issue/%s","dueDate":"2026-12-01","updatedAt":"2026-12-09T10:00:00Z","state":{"id":%q,"name":%q,"type":%q},"team":{"id":"team-eng","key":"ENG","name":"Engineering"},"assignee":{"id":"user-1","displayName":"Example User"},"project":{"id":"project-reader","name":"Reader"},"cycle":{"id":"cycle-7","number":7},"labels":{"nodes":[{"id":"label-bug","name":"Bug"}]}}`, id, ident, title, priority, ident, stateID, stateName, stateType)
}

func fakeProjectJSON(id, name, statusID, statusName, statusType, start, target string, progress float64) string {
	return fmt.Sprintf(`{"id":%q,"name":%q,"description":"Synthetic project","url":"https://linear.app/example/project/%s","health":"atRisk","progress":%g,"startDate":%q,"targetDate":%q,"status":{"id":%q,"name":%q,"type":%q},"lead":{"id":"user-1","displayName":"Example User"},"teams":{"nodes":[{"id":"team-eng","key":"ENG","name":"Engineering"}]},"initiatives":{"nodes":[{"id":"init-1","name":"Reading 2027"}]}}`, id, name, id, progress, start, target, statusID, statusName, statusType)
}

func (f *fakeLinear) app() *app {
	return &app{client: newClient(f.srv.URL, testKey), receipts: newWriteStore("")}
}

func TestConformance(t *testing.T) {
	exttest.Check(t, manifest, exttest.Serve(t, program(newFakeLinear(t).app())))
}

func TestManifest(t *testing.T) {
	if err := wire.ValidateJSON("Manifest", manifest); err != nil {
		t.Fatal(err)
	}
	var m wire.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	if m.ID != "linear" || len(m.Secrets) != 1 || m.Secrets[0].Name != "api_key" {
		t.Fatalf("%+v", m)
	}
	if !slices.Equal(m.Permissions.Network, []string{"api.linear.app"}) {
		t.Fatal(m.Permissions.Network)
	}
	if len(m.Contributes.Connectors[0].ConfirmAlways) != 6 {
		t.Fatal("every write must be confirmed")
	}
}

func TestQueryComplexityMatchesLinearDocs(t *testing.T) {
	for doc, want := range map[string]int{
		`query WhoAmI { user(id: "me") { name } }`:                                                               2,
		`query MyCreatedIssues { user(id: "me") { createdIssues { nodes { id title createdAt } } } }`:            66,
		`query MyCreatedIssues { user(id: "me") { createdIssues(first: 10) { nodes { id title createdAt } } } }`: 14,
	} {
		if got, err := queryComplexity(doc); err != nil || got != want {
			t.Errorf("%s: got %d (%v), want %d", doc, got, err, want)
		}
	}
}

func TestQueriesStayUnderLinearComplexityLimit(t *testing.T) {
	for name, doc := range map[string]string{
		"assigned": assignedQuery, "issue": issueQuery, "teams": teamsQuery, "team states": teamStatesQuery,
		"create": createMutation, "update": updateMutation, "comment": commentMutation,
	} {
		if cost, err := queryComplexity(doc); err != nil || cost > maxQueryComplexity {
			t.Errorf("%s costs %d points (%v); Linear rejects more than %d", name, cost, err, maxQueryComplexity)
		}
	}
}

func TestTeamStatesPastFirstPage(t *testing.T) {
	a := newFakeLinear(t).app()
	text, err := a.callTool(t.Context(), "linear_teams", json.RawMessage(`{}`))
	if err != nil || !strings.Contains(text, "state-late") || !strings.Contains(text, "state-done") {
		t.Fatalf("%v %s", err, text)
	}
	teams, err := a.teamsRead(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := validState(teams, "team-eng", "state-late"); err != nil {
		t.Fatalf("a state on the second page was rejected: %v", err)
	}
}

func TestAssignedUsesFixedQueryAndCursor(t *testing.T) {
	f := newFakeLinear(t)
	text, err := f.app().callTool(t.Context(), "linear_assigned", json.RawMessage(`{"team":"ENG","query":"offline","cursor":"cursor-old"}`))
	if err != nil || !strings.Contains(text, "ENG-123") || !strings.Contains(text, "In Progress") || !strings.Contains(text, "cursor-next") {
		t.Fatalf("%v %s", err, text)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) != 1 || f.requests[0].Variables["after"] != "cursor-old" || strings.Contains(f.requests[0].Query, "mutation") {
		t.Fatal(f.requests)
	}
}

func TestIssueDetailsAndComments(t *testing.T) {
	f := newFakeLinear(t)
	text, err := f.app().callTool(t.Context(), "linear_issue", json.RawMessage(`{"id":"ENG-123"}`))
	if err != nil || !strings.Contains(text, "Keep article context") || !strings.Contains(text, "Please preserve") {
		t.Fatalf("%v %s", err, text)
	}
}

func TestTeamWorkflowIsScoped(t *testing.T) {
	f := newFakeLinear(t)
	a := f.app()
	text, err := a.callTool(t.Context(), "linear_teams", json.RawMessage(`{}`))
	if err != nil || !strings.Contains(text, "Engineering") || !strings.Contains(text, "state-done") {
		t.Fatalf("%v %s", err, text)
	}
	teams, err := a.teamsRead(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := validState(teams, "team-eng", "state-done"); err != nil {
		t.Fatal(err)
	}
	if err := validState(teams, "team-eng", "design-done"); err == nil {
		t.Fatal("another team's status was accepted")
	}
}

func TestCreateTypedFieldsAndPersistentReplay(t *testing.T) {
	f := newFakeLinear(t)
	a := f.app()
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a.receipts = store
	args := []byte(`{"team_id":"team-eng","title":"New issue","description":"Context","priority":2,"state_id":"state-started"}`)
	for range 2 {
		out, err := a.doAction(t.Context(), "create-1", "linear_create", args)
		if err != nil || !strings.Contains(out["text"].(string), "ENG-124") {
			t.Fatalf("%v %+v", err, out)
		}
	}
	a.receipts, err = openWriteStore(filepath.Dir(store.path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.doAction(t.Context(), "create-1", "linear_create", args); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	creates := 0
	for _, req := range f.requests {
		if strings.Contains(req.Query, "mutation Create") {
			creates++
		}
	}
	if creates != 1 {
		t.Fatal("replay created another issue")
	}
}

func TestStatusUpdateChecksIssueTeam(t *testing.T) {
	f := newFakeLinear(t)
	a := f.app()
	if _, err := a.doAction(t.Context(), "update-1", "linear_update", []byte(`{"id":"issue-uuid-1","state_id":"design-done"}`)); err == nil {
		t.Fatal("cross-team status accepted")
	}
	if _, err := a.doAction(t.Context(), "update-2", "linear_update", []byte(`{"id":"issue-uuid-1","state_id":"state-done"}`)); err != nil {
		t.Fatal(err)
	}
}

func TestCommentRequiresExplicitBodyAndDedupes(t *testing.T) {
	f := newFakeLinear(t)
	a := f.app()
	if _, err := a.doAction(t.Context(), "comment-1", "linear_comment", []byte(`{"id":"issue-uuid-1","body":""}`)); err == nil {
		t.Fatal("empty comment accepted")
	}
	for range 2 {
		if _, err := a.doAction(t.Context(), "comment-2", "linear_comment", []byte(`{"id":"issue-uuid-1","body":"Please keep context"}`)); err != nil {
			t.Fatal(err)
		}
	}
	comments := 0
	for _, req := range f.requests {
		if strings.Contains(req.Query, "mutation Comment") {
			comments++
		}
	}
	if comments != 1 {
		t.Fatal("comment replay wrote twice")
	}
}

func TestGraphQLErrorIsFailure(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"errors":[{"message":"synthetic GraphQL failure"}]}`))
	}))
	defer s.Close()
	if err := newClient(s.URL, testKey).call(t.Context(), `{ viewer { id } }`, nil, nil); err == nil || !strings.Contains(err.Error(), "GraphQL failure") {
		t.Fatal(err)
	}
}

func TestPartialUpdateDoesNotClearOtherFields(t *testing.T) {
	f := newFakeLinear(t)
	a := f.app()
	if _, err := a.doAction(t.Context(), "priority-1", "linear_update", []byte(`{"id":"issue-uuid-1","priority":1}`)); err != nil {
		t.Fatal(err)
	}
	var last graphRequest
	for _, req := range f.requests {
		if strings.Contains(req.Query, "mutation Update") {
			last = req
		}
	}
	input := last.Variables["input"].(map[string]any)
	if len(input) != 1 || input["priority"] != float64(1) {
		t.Fatal(input)
	}
}

func TestUnknownOutcomeStopsRetry(t *testing.T) {
	f := newFakeLinear(t)
	a := f.app()
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a.receipts = store
	args := []byte(`{"team_id":"team-eng","title":"Persistent issue"}`)
	if _, err := a.doAction(t.Context(), "persist-1", "linear_create", args); err != nil {
		t.Fatal(err)
	}
	key, _ := json.Marshal(map[string]any{"action": "linear_create", "input": map[string]any{"teamId": "team-eng", "title": "Persistent issue"}})
	raw, _ := json.Marshal(map[string]writeReceipt{"persist-1": {Key: string(key), Status: "pending", StartedAt: time.Now()}})
	if err := os.WriteFile(store.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	a.receipts, _ = openWriteStore(filepath.Dir(store.path))
	if _, err := a.doAction(t.Context(), "persist-1", "linear_create", args); err == nil || !strings.Contains(err.Error(), "inspect") {
		t.Fatal("uncertain create was repeated")
	}
}

func TestLocalizedViewsAndCreateReview(t *testing.T) {
	f := newFakeLinear(t)
	a := f.app()
	for _, locale := range []string{"en", "ja", "zh-Hans"} {
		for _, ui := range []int{1, 3, 6} {
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: ui}}
			v, err := a.render(t.Context(), r)
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s %d: %v", locale, ui, err)
			}
		}
	}
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-Hans", UIVersion: 6, State: ext.EncodeState(pageState{Mode: "create", DraftID: "draft-1"}), Action: "review-create", Values: map[string]string{"team_id": "team-eng", "title": "New issue", "description": "Details"}}}
	res, err := a.action(t.Context(), r)
	if err != nil || res.View == nil || !strings.Contains(res.View.State, "review") {
		t.Fatalf("%v %+v", err, res)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	r.State, r.Action = res.View.State, "confirm-create"
	res, err = a.action(t.Context(), r)
	if err != nil || !res.Pop || res.Toast == "" {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestDetailBounds(t *testing.T) {
	var item issue
	item.Identifier, item.Title, item.Description, item.URL = "ENG-1", "Title", strings.Repeat("context ", 2000), "https://linear.app/example/ENG-1"
	v := detailView(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{IssueID: "issue-uuid-1", Mode: "detail"}, item, nil, workspace{})
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
}

func TestPageLoadMoreAppendsNextPage(t *testing.T) {
	f := newFakeLinear(t)
	a := f.app()
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 18}}
	v, err := a.render(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if v.Sections[len(v.Sections)-1].More == nil {
		t.Fatal("no Load more on a page with a next cursor")
	}
	r.State, r.Action = v.State, "more"
	res, err := a.action(t.Context(), r)
	if err != nil || res.View == nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(res.View)
	for _, want := range []string{"ENG-123", "ENG-125"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("%s missing after Load more", want)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var afters []any
	for _, req := range f.requests {
		if strings.Contains(req.Query, "query Issues") {
			afters = append(afters, req.Variables["after"])
			if filter, _ := req.Variables["filter"].(map[string]any); filter["assignee"] == nil {
				t.Fatal("My issues did not filter by the current user")
			}
		}
	}
	if len(afters) != 2 || afters[0] != nil || afters[1] != "cursor-next" {
		t.Fatalf("first page should be cached and the next read with its cursor: %v", afters)
	}
}

func TestNoToken(t *testing.T) {
	a := newApp()
	if a.status()["state"] != "not_configured" {
		t.Fatal(a.status())
	}
	v, err := a.render(t.Context(), &ext.UIRequest{})
	if err != nil || !strings.Contains(v.Sections[0].Items[0].Title, "API key") {
		t.Fatalf("%v %+v", err, v)
	}
	if err := newClient("http://localhost", "").call(t.Context(), "x", nil, nil); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatal("missing API key was accepted")
	}
}
