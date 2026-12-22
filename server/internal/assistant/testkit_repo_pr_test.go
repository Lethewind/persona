package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Test helpers of the repo_pr tests that tests in other files also use. A testkit_*_test.go file
// holds helpers only (no Test, Benchmark, Fuzz or Example functions) and carries no shard
// build tag, so every shard build of this package compiles it.

// fakeForge is GitHub as a deploy check sees it: one PR (merged or not, its merge commit) and which hub commits
// contain it.
type fakeForge struct {
	mu            sync.Mutex
	merged        bool
	sha           string
	contains      map[string]bool // by hub commit; a commit not in it is not in the repository
	err           error
	issueOnly     bool
	issueErr      error
	issueState    string            // default issue state ("open" when empty)
	issueStates   map[string]string // optional per-issue states keyed by "owner/repo#number"
	issueStateErr error
	// ownedPRs maps "owner/repo#number" to whether the viewer opened it; a missing key means ownership is unknown
	// (known=false), so the gate keeps its conservative delivery default.
	ownedPRs     map[string]bool
	calls        int
	compareCalls int
}

// PROwnedByViewer is githubForge.PROwnedByViewer in tests; a missing key reads as unknown, never foreign.
func (f *fakeForge) PROwnedByViewer(_ context.Context, repo string, number int) (bool, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	owned, known := f.ownedPRs[repo+"#"+strconv.Itoa(number)]
	return owned, known, nil
}

func (f *fakeForge) IssueState(_ context.Context, repo string, number int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.issueStateErr != nil {
		return "", f.issueStateErr
	}
	if f.issueStates != nil {
		if st, ok := f.issueStates[repo+"#"+strconv.Itoa(number)]; ok {
			return st, nil
		}
	}
	if f.issueState != "" {
		return f.issueState, nil
	}
	return "open", nil
}

func (f *fakeForge) IsPR(context.Context, string, int) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.issueOnly, f.issueErr
}

func (f *fakeForge) PRMerge(_ context.Context, repo string, number int) (bool, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return false, "", f.err
	}
	return f.merged, f.sha, nil
}

func (f *fakeForge) Contains(_ context.Context, repo, base, head string) (bool, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.compareCalls++
	if base != f.sha {
		return false, false, errors.New("unexpected base")
	}
	in, found := f.contains[head]
	return in, found, nil
}

// runningHub is the hub's commit as the deploy check reads it, changed by a deploy.
type runningHub struct {
	mu     sync.Mutex
	commit string
}

func (h *runningHub) build(context.Context) (string, string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return "v0.3.0-12-g" + h.commit[:7] + "-202611101200", h.commit + "-dirty", nil
}

func (h *runningHub) deploy(commit string) {
	h.mu.Lock()
	h.commit = commit
	h.mu.Unlock()
}

const (
	oldHub   = "aaaaaaa1111111111111111111111111111111aa"
	newHub   = "ccccccc3333333333333333333333333333333cc"
	mergeSHA = "bbbbbbb2222222222222222222222222222222bb"
)

// deployService is acceptService (owner-asked tasks are only the big ones) with the hub running oldHub and PR 9 of o/r
// merged as mergeSHA, in newHub and not in oldHub.
func deployService(t *testing.T) (*Service, *fakeHub, func() []string, *runningHub, *fakeForge) {
	t.Helper()
	s, f, posts := acceptService(t, repositorystore.New(todoTestDB(t)))
	artifactNodeProof(f, "https://github.com/o/r/pull/9", "contributor", "contributor", "fix/work", "fix/work", "abc", "abc")
	s.ownerVerifiesAll = false
	hub := &runningHub{commit: oldHub}
	forge := &fakeForge{merged: true, sha: mergeSHA, contains: map[string]bool{oldHub: false, newHub: true}}
	s.deploy.hubBuild, s.deploy.forge = hub.build, forge
	s.deploy.listPaths = []string{} // no deployed-commits file unless a test writes one (deployed_commits_test.go)
	return s, f, posts, hub, forge
}

// writeDeployed writes a deployed-commits file of repo o/r whose first commit is head, then the given lines.
func writeDeployed(t *testing.T, s *Service, head string, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), deployedCommitsName)
	text := deployedCommitsHeader + "\n# repo: o/r\n" + head + " fix: the deployed one (#20)\n" + strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	s.deploy.listPaths = []string{p}
	return p
}

const (
	fupPR   = "https://github.com/o/r/pull/77"
	fupTodo = "todo_followup_case"
	fupSup  = "conv_supervisor"
)

func init() { followupRecheck = 0 } // let every test sweep poll immediately rather than wait the real cadence

func followupRows(t *testing.T, s *Service) []repository.PRFollowup {
	t.Helper()
	rows, err := s.store().(prFollowupStore).ListPRFollowups(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// newLinkedDeliveryTask is a supervised task whose stage names no PR: its delivery PRs are only repository links.
func newLinkedDeliveryTask(t *testing.T, links ...repository.TaskLink) (*Service, *fakeHub, *todoReadyRepoStore, Todo) {
	t.Helper()
	st := &todoReadyRepoStore{memStore: &memStore{}}
	s, f := newQuietServiceOn(t, st)
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	ctx := context.Background()
	task, err := s.createTodo(ctx, "Fix the approval reminder", "Ship the reminder fix.", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	s.superviseTodo(ctx, task.ID, "conv1", []string{"The fix is merged and running."}, 0)
	st.setRepo(task.ID, repository.TaskSet{TodoID: task.ID, Repositories: []repository.TaskRepository{{Links: links}}})
	return s, f, st, todoNow(s, task.ID)
}

func pendingPRMerged(s *Service, id, url string) (superviseSignal, bool) {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, g := range b.pending {
		if g.Todo == id && g.Kind == sigPRMerged && normalizePRKey(g.PRURL) == normalizePRKey(url) {
			return g, true
		}
	}
	return superviseSignal{}, false
}

const (
	feedbackTestPullPath     = "/repos/example/app/pulls/12"
	feedbackTestCommentsPath = "/repos/example/app/issues/12/comments"
)

type feedbackTestForge struct {
	mu            sync.Mutex
	state         string
	head          string
	headAfterList string
	draft         bool
	reviews       []githubPRReview
	inline        map[int64][]githubPRInlineComment
	comments      []map[string]any
	requests      map[string]int
	failRequest   string
}

func newFeedbackTestForge(t *testing.T) (*feedbackTestForge, githubForge) {
	t.Helper()
	f := &feedbackTestForge{head: "head-one", requests: make(map[string]int)}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	return f, githubForge{base: server.URL, client: server.Client()}
}

func (f *feedbackTestForge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests[r.URL.RequestURI()]++
	if r.URL.RequestURI() == f.failRequest {
		http.Error(w, "temporary forge failure", http.StatusServiceUnavailable)
		return
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	var body any
	switch path := r.URL.Path; {
	case path == feedbackTestPullPath:
		state := cmp.Or(f.state, "open")
		body = map[string]any{
			"state": state, "merged": state == "merged", "draft": f.draft,
			"head": map[string]string{"sha": f.head}, "user": map[string]string{"login": "pr-author"},
		}
	case path == feedbackTestPullPath+"/reviews":
		body = feedbackTestPage(f.reviews, page)
		if f.headAfterList != "" {
			f.head, f.headAfterList = f.headAfterList, ""
		}
	case strings.HasPrefix(path, feedbackTestPullPath+"/reviews/") && strings.HasSuffix(path, "/comments"):
		id, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(path, feedbackTestPullPath+"/reviews/"), "/comments"), 10, 64)
		body = feedbackTestPage(f.inline[id], page)
	case path == feedbackTestCommentsPath:
		body = feedbackTestPage(f.comments, page)
	case strings.HasSuffix(path, "/status"):
		body = map[string]int{"total_count": 0}
	case strings.HasSuffix(path, "/check-runs"):
		body = map[string]int{"total_count": 0}
	case path == "/user":
		body = map[string]string{"login": "hub-poster"}
	default:
		http.NotFound(w, r)
		return
	}
	_ = json.NewEncoder(w).Encode(body)
}

func feedbackTestPage[T any](rows []T, page int) []T {
	start := min((max(page, 1)-1)*100, len(rows))
	return append([]T{}, rows[start:min(start+100, len(rows))]...)
}

func feedbackTestReview(id int64, at time.Time, body string) githubPRReview {
	r := githubPRReview{
		githubPRFeedbackPost: githubPRFeedbackPost{ID: id, Body: body, AuthorAssociation: "COLLABORATOR"},
		State:                "COMMENTED", SubmittedAt: at, CommitID: "head-one",
	}
	r.User.Login, r.User.Type = "reviewer", "User"
	return r
}

func feedbackTestComment(id int64, at time.Time, body string) map[string]any {
	return map[string]any{
		"id": id, "created_at": at, "updated_at": at, "body": body,
		"author_association": "COLLABORATOR", "user": map[string]string{"login": "reviewer", "type": "User"},
	}
}

func (f *feedbackTestForge) calls(uri string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[uri]
}

func turnPREventsRouteOn(t *testing.T, s *Service) {
	t.Helper()
	setSettings(t, s, func(v *Settings) { on := true; v.PREventsRouteToAgent = &on })
}

// prWorker is a PR task's Agent: a Claude worker on box in /code/app, idle, or stopped for the cause given.
func prWorker(id string, stopped ...proto.StopCause) proto.Session {
	c := proto.Session{SessionID: id, MachineID: "box", Cwd: "/code/app", Agent: "claude", Title: "worker",
		Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now()}
	for _, cause := range stopped {
		c.Status, c.State, c.ReadOnlyReason = proto.StatusOffline, proto.StateOffline, "stopped"
		c.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: cause}
	}
	return c
}

func newBoundPRTask(t *testing.T, st Store, agentSession proto.Session) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f := newQuietServiceOn(t, st)
	holdDigest(s)
	f.setSessions(agentSession.MachineID, agentSession)
	ctx := context.Background()
	task, err := s.createTodo(ctx, "Fix PR issues", "Keep PR green and address reviews.", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	s.superviseTodo(ctx, task.ID, "conv1", []string{"PR is merged cleanly"}, 0)
	if err := s.linkTodoAgent(ctx, task.ID, agentSession.MachineID, agentSession.SessionID, agentSession.Title, agentSession.Cwd, agentSession.Agent); err != nil {
		t.Fatal(err)
	}
	s.setTaskStage(ctx, task.ID, "review", "https://github.com/example/app/pull/12")
	return s, f, todoNow(s, task.ID)
}

func requirePREventState(t *testing.T, s *Service, event prRoutedEvent, state todoruntime.State, transport todoruntime.TransportKind) todoruntime.Envelope {
	t.Helper()
	box, ok := s.todoOutbox()
	if !ok {
		t.Fatal("missing Outbox")
	}
	e, found, err := box.Lookup(t.Context(), prEventDeliveryKey(event))
	if err != nil || !found || e.State() != state || e.Transport().Kind() != transport {
		t.Fatalf("PR event %s: found %t, state %v, transport %v, err %v", event.Kind, found, e.State(), e.Transport().Kind(), err)
	}
	return e
}

func feedbackTestSendReceipt(f *fakeHub, reply agentSendReply) {
	f.answerNode(DeviceSessionSend, func(_ string, raw json.RawMessage) (any, error) {
		var input map[string]any
		if err := json.Unmarshal(raw, &input); err != nil {
			return nil, err
		}
		f.agentSent = append(f.agentSent, input)
		return reply, nil
	})
}

func feedbackTestCursors(t *testing.T, st Store, task Todo) map[string]prFeedbackCursor {
	t.Helper()
	var saved prFeedbackCursors
	if _, err := st.Setting(t.Context(), prFeedbackCursorsKey, &saved); err != nil {
		t.Fatal(err)
	}
	return saved[prFeedbackKey(task.ID, task.PRURL)]
}

type feedbackTestBackend interface {
	Store
	todoruntime.Settings
	prStatusClaimStore
}

type feedbackTestFaultStore struct {
	feedbackTestBackend
	key  string
	fail atomic.Bool
}

func (s *feedbackTestFaultStore) PutSetting(ctx context.Context, key string, v any) error {
	if key == s.key && s.fail.Load() {
		return errors.New("injected write failure")
	}
	return s.feedbackTestBackend.PutSetting(ctx, key, v)
}

func (s *feedbackTestFaultStore) UpdateSetting(ctx context.Context, key string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	if s.key == relayKey && strings.HasPrefix(key, "assistant.todo_outbox/") && s.fail.Load() {
		return nil, errors.New("injected Outbox write failure")
	}
	return s.feedbackTestBackend.UpdateSetting(ctx, key, edit)
}

type statusForge struct {
	fakeForge
	status      TodoPRStatus
	statusErr   error
	statusCalls int
}

func (f *statusForge) PRStatus(context.Context, string, int) (TodoPRStatus, error) {
	f.statusCalls++
	return f.status, f.statusErr
}

// mergePark parks a task on the maintainers merging the PR at url, naming it as a supervisor does.
func mergePark(url string) map[string]any {
	return map[string]any{"verdict": "parked", "reason": "Waiting for the maintainers to review and merge " + url,
		"waiting_on": "someone_else", "until": "3d", "evidence": testParkEvidence("merge_review", "named maintainer", url,
			"The named maintainer submits a review or merges the PR")}
}

// pendingReviewSignal says whether a supervisor wake for task id's review is queued.
func pendingReviewSignal(s *Service, id string) bool {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, signal := range b.pending {
		if signal.Todo == id && signal.Kind == sigReview {
			return true
		}
	}
	return false
}

func newPRConflictTask(t *testing.T, st Store) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f := newQuietServiceOn(t, st)
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	ctx := context.Background()
	task, err := s.createTodo(ctx, "Resolve merge conflicts", "Keep the current task PR mergeable.", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	s.superviseTodo(ctx, task.ID, "conv1", []string{"The task PR is merged."}, 0)
	s.setTaskStage(ctx, task.ID, "review", "https://github.com/example/app/pull/12")
	return s, f, todoNow(s, task.ID)
}

func pendingPRConflict(s *Service, id string) (superviseSignal, bool) {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, g := range b.pending {
		if g.Todo == id && g.Kind == sigPRConflict {
			return g, true
		}
	}
	return superviseSignal{}, false
}

// Advance both the shared and recipient clocks without sleeps or a timer racing the state changes under test.
func sendPendingPRConflicts(t testing.TB, s *Service) {
	t.Helper()
	b := &s.supervise
	b.mu.Lock()
	if b.timer != nil {
		b.timer.Stop()
	}
	b.timer, b.timerAt = nil, time.Time{}
	clear(b.told)
	clear(b.batch)
	for id, g := range b.pending {
		g.batchTo, g.batchUntil = "", time.Time{}
		g.At, g.hold = time.Now().Add(-2*time.Hour), superviseSignal{}.hold // past any put-back's hold too
		b.pending[id] = g
	}
	b.last = time.Time{}
	b.mu.Unlock()
	s.sendDigest(context.Background())
	waitForTodoRelayDrain(t, s)
}

// prsForge answers each PR from its own facts, by number.
type prsForge struct {
	fakeForge
	byNumber map[int]TodoPRStatus
	calls    map[int]int
}

func (f *prsForge) PRStatus(_ context.Context, _ string, n int) (TodoPRStatus, error) {
	if f.calls == nil {
		f.calls = map[int]int{}
	}
	f.calls[n]++
	return f.byNumber[n], nil
}

func repositoryService(t *testing.T, store Store) (*Service, *int) {
	t.Helper()
	if database, ok := store.(*db.DB); ok {
		store = repositorystore.New(database)
	}
	s := New(Options{Hub: newFakeHub(), Store: func() Store { return store }})
	calls := new(int)
	s.repositoryCheck = func(context.Context, repository.Identity) error { *calls++; return nil }
	return s, calls
}

const repoBase = "/api/v1/assistant/repositories"

const repoExample = `{"url":"https://gitlab.example.com/example/subgroup/project.git","provider":"gitlab","name":"Example","aliases":["app"],"purpose":"Demo project"}`

func repositoryAddCall(ctx context.Context, s *Service, name, args string) proto.ToolResult {
	return s.Tool(ctx, ToolCall{Name: name, MachineID: "server", SessionID: "c1", Arguments: json.RawMessage(args)})
}

const acmeProviderID = "ext:acme-code/acme"

// acmeProvider is a repository provider extension on code.acme.test (ssh.acme.test for git): it answers like the
// extensions' manager does, re-checking its own answers, and records every call.
type acmeProvider struct {
	mu        sync.Mutex
	installed bool
	state     string
	checkErr  error
	calls     []string
	lookups   int
}

func newAcmeProvider() *acmeProvider {
	return &acmeProvider{installed: true, state: repository.ProviderAvailable}
}

func (f *acmeProvider) set(installed bool, state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.installed, f.state = installed, state
}

// asked are the provider's calls since the last time, forgotten.
func (f *acmeProvider) asked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

func (f *acmeProvider) looked() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := f.lookups
	f.lookups = 0
	return n
}

func (f *acmeProvider) info() repository.ProviderInfo {
	return repository.ProviderInfo{ID: acmeProviderID, Name: "Acme Code", Hosts: []string{"code.acme.test", "ssh.acme.test"}, State: f.state,
		LinkKinds: []repository.LinkLabel{{Kind: "pull_request", Label: "Review"}}}
}

func (f *acmeProvider) RepositoryProviders() []repository.ProviderInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.installed {
		return nil
	}
	archive := repository.ProviderInfo{ID: "ext:acme-code/archive", Name: "Acme Archive", Hosts: []string{"archive.acme.test"}, State: repository.ProviderOff}
	return []repository.ProviderInfo{f.info(), archive}
}

func (f *acmeProvider) RepositoryProvider(id string) (repository.ProviderInfo, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookups++
	return f.info(), f.installed && id == acmeProviderID
}

func (f *acmeProvider) RepositoryProviderForHost(host string) (repository.ProviderInfo, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookups++
	return f.info(), f.installed && slices.Contains(f.info().Hosts, host)
}

func (f *acmeProvider) call(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name)
}

func (f *acmeProvider) RepositoryParse(_ context.Context, provider, remote string) (repository.Parsed, error) {
	f.call("parse")
	path := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(remote, "https://code.acme.test/"), "git@ssh.acme.test:"), ".git")
	parts := strings.Split(path, "/")
	if len(parts) < 2 {
		return repository.Parsed{}, &repository.ProviderError{Code: "not_found", Provider: "Acme Code"}
	}
	path = parts[0] + "/" + parts[1]
	return repository.CheckParseAnswer(f.info(), repository.ParseAnswer{InstanceURL: "https://code.acme.test", Path: path,
		CanonicalURL: "https://code.acme.test/" + path, CloneURL: "git@ssh.acme.test:" + path + ".git", DisplayName: strings.ToUpper(parts[1][:1]) + parts[1][1:]})
}

func (f *acmeProvider) RepositoryCheck(context.Context, repository.Identity) error {
	f.call("check")
	return f.checkErr
}

func (f *acmeProvider) RepositoryLink(_ context.Context, repo repository.Identity, in repository.LinkInput) (repository.TaskLink, error) {
	f.call("link")
	kind, number := in.Kind, in.Number
	if in.URL != "" {
		rest := strings.Split(strings.TrimPrefix(in.URL, repo.CanonicalURL+"/"), "/")
		if len(rest) < 2 || rest[0] != "reviews" && rest[0] != "issues" {
			return repository.TaskLink{}, &repository.ProviderError{Code: "not_found", Provider: "Acme Code"}
		}
		kind, number = map[string]string{"reviews": "pull_request", "issues": "issue"}[rest[0]], rest[1]
	}
	segment := map[string]string{"pull_request": "reviews", "issue": "issues"}[kind]
	return repository.CheckLinkAnswer(repo, in, repository.LinkAnswer{Kind: kind, Number: number, CanonicalURL: repo.CanonicalURL + "/" + segment + "/" + number})
}

func (f *acmeProvider) RepositoryDescribe(_ context.Context, _, canonicalURL string) (repository.Description, error) {
	f.call("describe")
	return repository.CheckDescribeAnswer("Title of "+canonicalURL[strings.LastIndex(canonicalURL, "/")+1:], "open"), nil
}

func savedRepository(t *testing.T, s *Service, body string) RepositoryBinding {
	t.Helper()
	w := placeDo(s, "", "POST", repoBase, body)
	var saved struct{ Repository RepositoryBinding }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &saved) != nil {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	return saved.Repository
}

// todoRepositoriesOf is GET /todos/{id}/repositories.
func todoRepositoriesOf(t *testing.T, s *Service, id string) repository.TaskSet {
	t.Helper()
	w := placeDo(s, "", "GET", "/api/v1/todos/"+id+"/repositories", "")
	var set repository.TaskSet
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &set) != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return set
}

// linkPRs links the PRs to task id in role (delivery or reference).
func linkPRs(t *testing.T, store *repositorystore.Store, id, role string, urls ...string) {
	var links []repository.LinkInput
	for _, u := range urls {
		links = append(links, repository.LinkInput{URL: u, Role: role})
	}
	if _, _, err := store.ImportTodoRepositoryLinkDetails(t.Context(), id, links, "explicit"); err != nil {
		t.Fatal(err)
	}
}

// waitOnPR puts task id's Agent in its own wait on pr, from since.
func waitOnPR(s *Service, id, pr string, since time.Time) {
	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()
	w := s.todos.todos[id]
	w.Phase, w.runtimeAt = assistantwire.TaskPhaseWaiting, since
	w.WaitState = &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal, Target: assistantwire.TaskWaitTarget{Kind: "pr", Ref: pr}}
}
