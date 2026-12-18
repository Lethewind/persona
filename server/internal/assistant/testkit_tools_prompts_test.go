package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/mcpdiscovery/mcpdiscoverytest"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/mcptoolgolden"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ruleCard is a card the manager's own rules ask with about sid's turn on box (wakes run out, a usage limit refused
// again, a closeout's unblock: user), as actOn opens it. The triage model never opens a card (#22121), so a test about
// what a card does (its answer, its deferral, its restart) starts from one of these.
func ruleCard(t *testing.T, s *Service, sid, line string, qs ...proto.Question) proto.Interaction {
	t.Helper()
	return ruleWorkCard(t, s, sid, proto.WorkState{Line: line, Questions: qs})
}

// ruleWorkCard is ruleCard for a wait w names (its Line, Questions, Wait, Then…): blocked on the user, by the rules.
func ruleWorkCard(t *testing.T, s *Service, sid string, w proto.WorkState) proto.Interaction {
	t.Helper()
	ctx := context.Background()
	v := s.newWorkView(ctx)
	c, ok := v.session("box", sid)
	if !ok {
		t.Fatalf("no session %s", sid)
	}
	w.Phase, w.On, w.By, w.TurnAt, w.At = proto.WorkBlocked, proto.WaitUser, workByRule, c.UpdatedAt, time.Now().UTC()
	e := db.SessionWork{MachineID: "box", SessionID: sid, TurnAt: c.UpdatedAt, Work: w}
	e.InteractionID = s.openCard("box", c, w)
	e.Work.InteractionID = wireids.InteractionID(e.InteractionID)
	s.putWork(ctx, e)
	s.workEvent("box", sid, "triaged", map[string]any{"phase": string(w.Phase), "on": w.On, "by": workByRule, "line": w.Line})
	s.work.mu.Lock()
	ix, ok := s.work.cards[e.InteractionID]
	s.work.mu.Unlock()
	if !ok {
		t.Fatalf("rule card for %s did not open", sid)
	}
	return ix
}

// choice is a question with one option per label.
func choice(q string, labels ...string) proto.Question {
	out := proto.Question{Question: q}
	for _, l := range labels {
		out.Options = append(out.Options, proto.QuestionOption{Label: l})
	}
	return out
}

// fakeGitLab is the GitLab API as GitLabReview reads it: one state for every merge request, the reads it was asked.
type fakeGitLab struct {
	mu     sync.Mutex
	state  string
	err    error
	asked  []string // instance path!iid token
	tokens []string
}

func (f *fakeGitLab) read(_ context.Context, id repository.Identity, link repository.TaskLink, token string) (repository.ReviewStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, id.InstanceURL+" "+id.Path+"!"+link.Number)
	f.tokens = append(f.tokens, token)
	if f.err != nil {
		return repository.ReviewStatus{}, f.err
	}
	return repository.ReviewStatus{State: f.state}, nil
}

func (f *fakeGitLab) set(state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state = state
}

// gitlabConfig writes a manager.json naming instance with a token file holding token, for s.
func gitlabConfig(t *testing.T, s *Service, instance, token string) {
	t.Helper()
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "gitlab.token")
	if err := os.WriteFile(tokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.repositoryConfig = filepath.Join(dir, "manager.json")
	body := `{"gitlab":{"instances":[{"instance_url":"` + instance + `","token_file":"` + tokenFile + `"}]}}`
	if err := os.WriteFile(s.repositoryConfig, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// mergeRequestProvider is Acme Code with merge requests under /merge_requests/N, whose describe says state (""
// none) or fails with describeErr.
type mergeRequestProvider struct {
	*acmeProvider
	mu          sync.Mutex
	state       string
	describeErr error
}

func (f *mergeRequestProvider) RepositoryLink(_ context.Context, repo repository.Identity, in repository.LinkInput) (repository.TaskLink, error) {
	f.call("link")
	rest := strings.Split(strings.TrimPrefix(in.URL, repo.CanonicalURL+"/"), "/")
	if len(rest) != 2 || rest[0] != "merge_requests" && rest[0] != "issues" {
		return repository.TaskLink{}, &repository.ProviderError{Code: "not_found", Provider: "Acme Code"}
	}
	kind := map[string]string{"merge_requests": "pull_request", "issues": "issue"}[rest[0]]
	return repository.CheckLinkAnswer(repo, in, repository.LinkAnswer{Kind: kind, Number: rest[1], CanonicalURL: in.URL})
}

func (f *mergeRequestProvider) RepositoryDescribe(_ context.Context, _, canonicalURL string) (repository.Description, error) {
	f.call("describe")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.describeErr != nil {
		return repository.Description{}, f.describeErr
	}
	return repository.CheckDescribeAnswer("Review", f.state), nil
}

const acmeMR = "https://code.acme.test/team/app/merge_requests/3"

// prStatusProvider is mergeRequestProvider declaring pr_status: repo.pr_status says prState, repo.describe the state.
type prStatusProvider struct {
	*mergeRequestProvider
	prState string
}

func (f *prStatusProvider) RepositoryProviderForHost(host string) (repository.ProviderInfo, bool) {
	info, ok := f.mergeRequestProvider.RepositoryProviderForHost(host)
	info.Capabilities = []string{"pr_status"}
	return info, ok
}

func (f *prStatusProvider) RepositoryPRStatus(_ context.Context, provider, canonicalURL string) (repository.ReviewStatus, error) {
	f.call("pr_status")
	if provider != acmeProviderID || canonicalURL != acmeMR {
		return repository.ReviewStatus{}, &repository.ProviderError{Code: "not_found", Provider: "Acme Code"}
	}
	return repository.ReviewStatus{State: f.prState}, nil
}

const promptSizeBaseline = "testdata/prompt_sizes.json"

// fixedPrefixKey starts the keys of the per-role fixed prefixes: what every request of a role's conversation carries
// before the owner's first word, summed from the pieces (the shared instructions golden the role runs on, its
// guided supervision policy as supervisionPolicy renders it, and every eager tool of the assistant list: toolfold.LegacyCoreTools, plus
// toolfold.LegacyLeaderCoreTools for a leader). A prefix is a sum of other entries, so it stays out of the pieces' total, and it may
// never grow, not even by a move: text moved between pieces of one role must not make that role's requests heavier.
const fixedPrefixKey = "fixed_prefix."

// promptSizePieces returns the UTF-8 size in bytes of every piece the ratchet watches, keyed by a stable name:
// each "## " section of the assistant_claude_md goldens ("assistant_claude_md.full#<heading>", with the part before
// the first heading as "#head"), each tool of the assistant MCP list ("mcp_tools.assistant#<tool>", the compact
// json.Marshal of the whole tool object: description and input schema both count), and each supervision event
// golden as a whole ("supervise.<event>"). The sizes of one file's sections add up to the file's size.
func promptSizePieces(t *testing.T) map[string]int {
	t.Helper()
	sizes := map[string]int{}
	set := func(key string, size int) {
		if _, dup := sizes[key]; dup {
			t.Fatalf("duplicate prompt size key %q", key)
		}
		sizes[key] = size
	}

	// The shared instructions, one entry per "## " section.
	files, err := filepath.Glob(filepath.Join("testdata", "prompts", "assistant_claude_md.*.golden"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		name := strings.TrimSuffix(filepath.Base(path), ".golden")
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if len(content) == 0 {
			t.Fatalf("%s is empty", path)
		}
		sectionKeys := []string{name + "#head"}
		sectionStarts := []int{0}
		for lineStart := 0; lineStart < len(content); {
			lineEnd := bytes.IndexByte(content[lineStart:], '\n')
			end := len(content)
			if lineEnd >= 0 {
				end = lineStart + lineEnd
			}
			if line := content[lineStart:end]; bytes.HasPrefix(line, []byte("## ")) {
				sectionKeys = append(sectionKeys, name+"#"+strings.TrimSpace(string(line[3:])))
				sectionStarts = append(sectionStarts, lineStart)
			}
			if lineEnd < 0 {
				break
			}
			lineStart = end + 1
		}
		for i, start := range sectionStarts {
			end := len(content)
			if i+1 < len(sectionStarts) {
				end = sectionStarts[i+1]
			}
			set(sectionKeys[i], end-start)
		}
	}

	// The assistant's MCP tools, one entry per tool object, from the hub's goldens (one file a tool since #11252).
	toolsDir := filepath.Join("..", "hub", mcptoolgolden.Dir)
	toolsPath := filepath.Join(toolsDir, "assistant") // for messages: the list's index and tool files
	toolSizes := map[string]int{}
	raw, err := mcptoolgolden.Load(toolsDir, "assistant")
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // numbers re-marshal exactly as written
	var tools []any
	if err := dec.Decode(&tools); err != nil {
		t.Fatalf("%s: %v", toolsPath, err)
	}
	for _, tool := range tools {
		obj, ok := tool.(map[string]any)
		if !ok {
			t.Fatalf("%s: tool is not an object: %T", toolsPath, tool)
		}
		name, _ := obj["name"].(string)
		if name == "" {
			t.Fatalf("%s: tool without a name", toolsPath)
		}
		compact, err := json.Marshal(obj)
		if err != nil {
			t.Fatalf("%s: %v", toolsPath, err)
		}
		set("mcp_tools.assistant#"+name, len(compact))
		toolSizes[name] = len(compact)
	}

	// The supervision events, one entry per golden.
	events, err := filepath.Glob(filepath.Join("testdata", "prompts", "supervise.*.golden"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range events {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		set(strings.TrimSuffix(filepath.Base(path), ".golden"), len(content))
	}
	policy, err := os.ReadFile(filepath.Join("testdata", "prompts", "supervision_instructions.golden"))
	if err != nil {
		t.Fatal(err)
	}
	set("supervision_instructions", len(policy))

	// The fixed prefix of each role (fixedPrefixKey). Tools missing from the list (a connector's Lark tools) weigh nothing.
	eager := func(names ...[]string) int {
		total := 0
		for _, list := range names {
			for _, name := range list {
				total += toolSizes[name]
			}
		}
		return total
	}
	md := func(variant string) int {
		total := 0
		for key, size := range sizes {
			if strings.HasPrefix(key, "assistant_claude_md."+variant+"#") {
				total += size
			}
		}
		if total == 0 {
			t.Fatalf("no assistant_claude_md.%s golden for the fixed prefixes", variant)
		}
		return total
	}
	for _, r := range []struct {
		name, variant string
		role          supervisionrole.Role
		tools         [][]string
	}{
		{"main", "full", supervisionrole.RoleMain(), [][]string{toolfold.LegacyCoreTools}},
		{"leader", "full", supervisionrole.RoleLeader(), [][]string{toolfold.LegacyCoreTools, toolfold.LegacyLeaderCoreTools}},
		{"side", "full", supervisionrole.RoleSide(), [][]string{toolfold.LegacyCoreTools}},
		{"background", "background", supervisionrole.RoleBackground(), [][]string{toolfold.LegacyCoreTools}},
	} {
		set(fixedPrefixKey+r.name, md(r.variant)+len(supervisionPolicy(r.role))+eager(r.tools...))
	}
	return sizes
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", "prompts", name+".golden")
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := writeGolden(path, got); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s: %v (UPDATE_GOLDEN=1 writes it)", name, err)
	}
	if got != string(want) {
		t.Errorf("%s differs from %s\n--- got ---\n%s\n--- want ---\n%s", name, path, got, want)
	}
}

// writeGolden does not let a narrowly selected partition's incomplete render erase a real fixture (#12482).
func writeGolden(path, got string) error {
	if got == "" {
		if old, err := os.ReadFile(path); err == nil && len(old) > 0 {
			return fmt.Errorf("%s: refusing to replace a nonempty golden with an empty render", path)
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(got), 0o644)
}

var promptLocales = []string{"en", "ja"}

// fakeRuleEvidence is the answers a suggested rule is counted from, without a database; like the database it returns
// only what is inside the window.
type fakeRuleEvidence struct {
	decisions []db.TodoDecisionRow
	plans     []*TaskPlan
	events    []db.WorkEvent
}

func (f *fakeRuleEvidence) TodoDecisionsSince(_ context.Context, since time.Time) ([]db.TodoDecisionRow, error) {
	var out []db.TodoDecisionRow
	for _, r := range f.decisions {
		if !r.CreatedAt.Before(since) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (f *fakeRuleEvidence) TaskPlansMadeSince(_ context.Context, since time.Time) ([]db.TaskPlanRow, error) {
	var out []db.TaskPlanRow
	for _, p := range f.plans {
		if p.CreatedAt.Before(since) || p.State == planOpen {
			continue
		}
		raw, _ := json.Marshal(p.Tasks)
		out = append(out, db.TaskPlanRow{ID: p.ID, Conversation: p.Conversation, Tasks: raw, State: p.State, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt})
	}
	return out, nil
}

func (f *fakeRuleEvidence) WorkEventsBetween(_ context.Context, since, _ time.Time, kinds []string) ([]db.WorkEvent, error) {
	var out []db.WorkEvent
	for _, e := range f.events {
		if !e.At.Before(since) && slices.Contains(kinds, e.Kind) {
			out = append(out, e)
		}
	}
	return out, nil
}

// ruleStore is memStore with the revision-checked write standing authorizations need.
type ruleStore struct{ *memStore }

func (m ruleStore) CompareSetting(ctx context.Context, key string, revision int64, value any) (bool, error) {
	var cur struct {
		Revision int64 `json:"revision"`
	}
	if _, err := m.Setting(ctx, key, &cur); err != nil || cur.Revision != revision {
		return false, err
	}
	return true, m.PutSetting(ctx, key, value)
}

func newRuleService(t *testing.T) (*Service, *fakeRuleEvidence) {
	t.Helper()
	s, _ := newTaskServiceOn(t, ruleStore{&memStore{}})
	ev := &fakeRuleEvidence{}
	s.rules.evidence = ev
	return s, ev
}

func ruleRequest(s *Service, role, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, path, nil)
	if role != "" {
		r.Header.Set(RoleHeader, role)
	}
	s.ServeHTTP(w, r)
	return w
}

func exampleRulebook() assistantwire.RulebookConfig {
	return assistantwire.RulebookConfig{Slug: "example-book", Title: "Example rules", Groups: []string{"style", "safety"},
		HeaderNotice: "Read-only view.", Writers: assistantwire.RulebookWriters{Roles: []string{"main", "leader:example-project"}, AppUI: true}}
}

func exampleRule(id, group, key string, priority int, text string) proto.AssistantEntry {
	return proto.AssistantEntry{ID: proto.AssistantEntryID(id), Type: "rule", Text: text, Status: "active",
		Rule: &proto.AssistantEntryRule{Rulebook: "example-book", Key: key, Group: group, Priority: priority}}
}

type changeWhileReading struct {
	once func()
	io.Reader
}

func (r *changeWhileReading) Read(p []byte) (int, error) {
	if r.once != nil {
		r.once()
		r.once = nil
	}
	return r.Reader.Read(p)
}

func visibilityDiscovery(t *testing.T, s *Service, ctx context.Context, input string) assistantwire.MCPToolsReply {
	t.Helper()
	return mcpdiscoverytest.Success(t, requestVisibilityDiscovery(t, s, ctx, input))
}

func requestVisibilityDiscovery(t *testing.T, s *Service, ctx context.Context, input string) assistantwire.MCPToolsReply {
	t.Helper()
	return mcpdiscoverytest.Request(t, ctx, s.NodeRequest, "mac", input)
}

// runTool runs one of the assistant's tools for conversation self on machine mac: its text, or the error it said.
func runTool(s *Service, self, name string, args any) (string, error) {
	raw, _ := json.Marshal(args)
	r := s.Tool(context.Background(), ToolCall{Name: name, Arguments: raw, MachineID: "mac", SessionID: self})
	var b strings.Builder
	for _, c := range r.Content {
		b.WriteString(c.Text)
	}
	if r.IsError {
		return "", errors.New(b.String())
	}
	return b.String(), nil
}

// answerService is an assistant whose hub has machine mac with an agent (abcdef12-agent) whose question "Send?" waits,
// and the assistant's own conversation conv-assistant there.
func answerService(t *testing.T) (*Service, *fakeHub, *fakeQueue, proto.Interaction) {
	t.Helper()
	f := newFakeHub()
	f.sessions["mac"] = []proto.Session{
		{SessionID: "abcdef12-agent", MachineID: "mac", Title: "修登录", Cwd: "/code/app", Status: proto.StatusWorking, UpdatedAt: time.Now().UTC()},
		{SessionID: "conv-assistant", MachineID: "mac", Title: "Persona", Assistant: true, UpdatedAt: time.Now().UTC()},
	}
	ix := askOn("ix_ask1", "发吗？", false, "发", "不发")
	q := f.withQueue(ix)
	return newTestService(t, f), f, q, ix
}

// askOn is abcdef12-agent's question on mac, waiting for an hour.
func askOn(id, text string, multi bool, options ...string) proto.Interaction {
	q := proto.Question{Question: text, MultiSelect: multi}
	for _, o := range options {
		q.Options = append(q.Options, proto.QuestionOption{Label: o})
	}
	return proto.Interaction{ID: id, MachineID: "mac", SessionID: "abcdef12-agent", Kind: proto.IxQuestion, Questions: []proto.Question{q},
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour).UTC()}
}

func answerArgs(id string, answers any) map[string]any {
	return map[string]any{"machine": "mac", "session_id": "abcdef12", "interaction_id": id, "answers": answers}
}

// shortAgentStartTimeout makes the start wait and adoption pause expire in milliseconds, not the production bounds.
func shortAgentStartTimeout(t *testing.T) { agentStartTimeoutOf(t, 30*time.Millisecond) }

// agentStartTimeoutOf sets the start wait for one test. A test whose start records its task in Postgres takes a
// longer one: the task record shares the wait, and on a busy machine 30 ms runs out before the slow start does.
func agentStartTimeoutOf(t *testing.T, d time.Duration) {
	t.Helper()
	oldTimeout, oldRetry := agentStartTimeout, agentStartAdoptRetry
	agentStartTimeout, agentStartAdoptRetry = d, 5*time.Millisecond
	t.Cleanup(func() { agentStartTimeout, agentStartAdoptRetry = oldTimeout, oldRetry })
}

func discoveryTools(t *testing.T, out map[string]any) ([]proto.Tool, string) {
	t.Helper()
	return mcpdiscoverytest.Tools(t, out)
}

func requireWatchEvent(t *testing.T, events chan string, want string) {
	t.Helper()
	mcpdiscoverytest.WatchEvent(t, events, want)
}
