package assistant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/assistant/todo/topology"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/spacedoc/spacedocadapt"
	"github.com/nwverse/persona/server/internal/workspaceboard"
)

const (
	askTodoKeep   = askround.Keep
	askTodoPrefix = askround.Prefix
)

var askClaimHold = askround.ClaimHold

// testSpaceKindOwner is the extension the hub says contributes the space kind (extmgr/track_kinds.go).
const testSpaceKindOwner = "space-conversations"

// testTrackKinds is the declarative contribution the old track tests exercise.
// Production has no built-in domain-space kind; it comes from the extension.
type testTrackKinds struct{}

func (testTrackKinds) DomainTrackKindsJSON(context.Context) (json.RawMessage, error) {
	return json.Marshal([]struct {
		ID        string                        `json:"id"`
		Title     string                        `json:"title"`
		Config    assistantwire.TrackKindConfig `json:"config"`
		Extension string                        `json:"extension"`
	}{{ID: trackKindSpace, Title: "空间", Extension: testSpaceKindOwner, Config: assistantwire.TrackKindConfig{
		Schema: assistantwire.TrackKindSchema, Template: trackTemplateSpace, UserInstructions: "space_md", Context: "track",
		DefaultCategories: []string{}, TagFocus: []string{}, Rhythms: []assistantwire.TrackRhythm{},
		Attention:   assistantwire.TrackAttention{PushCap: assistantwire.LevelP0, DeepDefault: "quick", EnterMode: "none"},
		Supervision: "none", Usage: []assistantwire.TrackUsageRule{}, Assembly: "track", CaptureTarget: true,
		Channels: []string{"topics", "single"}, Sidebar: assistantwire.TrackSidebar{Group: "spaces"},
	}}})
}

func installTestTrackKinds(s *Service) { s.trackKindsExt = testTrackKinds{} }

// admissionHub builds a storeless service on two reachable machines: "busy" (over every line) and "idle" (healthy),
// with a resourceDevs feeding crafted metrics. The admission cache is pinned so tests never depend on a setting read.
func admissionHub(t *testing.T) (*Service, *fakeHub, *resourceDevs) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.devices = []Device{
		{ID: "busy", Name: "Busy", Home: "/home/me", Online: true, Reachable: true},
		{ID: "idle", Name: "Idle", Home: "/home/me", Online: true, Reachable: true},
	}
	// The hub fake only answers node RPCs for machines in its session table; fs.stat then confirms any directory,
	// which is what makes a flexible reroute eligible.
	f.sessions["busy"], f.sessions["idle"] = nil, nil
	// The tasks name launcher "work": every machine must offer it for a reroute to be eligible (launcherOn).
	f.launcherList = []proto.Launcher{{Name: "work"}}
	s := newStorelessService(t, f)
	d := &resourceDevs{fleetDevs: newFleetDevs(),
		machines: map[string]*proto.Machine{}, samples: map[string]*proto.MetricSample{}, versions: map[string]*bool{}}
	d.add("busy", "Busy")
	d.add("idle", "Idle")
	s.devs = d
	// Pin the code defaults explicitly so every test sees the documented lines, and start from a clean claim book so
	// tests never inherit another's in-flight reservations.
	on := true
	s.admission.cached = &AdmissionSettings{Enabled: &on}
	s.admission.at = time.Now()
	s.admission.machineClaims = map[string]int{}
	s.admission.directionClaims = map[string]int{}
	return s, f, d
}

func admissionSample(load float64, memTotal, memUsed, procs int64) *proto.MetricSample {
	p := int(procs)
	return &proto.MetricSample{
		T: time.Now().Unix(), Load: &load, MemTotal: memTotal, MemUsed: memUsed, ClaudeProcs: &p,
	}
}

func admissionMachine(cores int) *proto.Machine {
	return &proto.Machine{System: &proto.System{Cores: cores}}
}

func admissionPlanTask(machine, policy string) *PlanTask {
	return &PlanTask{
		Title: "Ship it", Prompt: "do the work", Machine: machine, Cwd: "/home/me/code/app",
		MachinePolicy: policy, Launcher: "work", TodoID: "todo-1", Supervisor: "dir-1",
	}
}

// healthyIdle gives the idle machine 8 cores, light load, 10 GiB free and two claude processes.
func healthyIdle(d *resourceDevs) {
	d.machines["idle"] = admissionMachine(8)
	// 16 GiB total, 6 GiB used: 10 GiB available.
	d.samples["idle"] = admissionSample(0.5, 16*1024*1024*1024, 6*1024*1024*1024, 2)
}

// admissionMarkWorking puts the sessions into the fleet snapshot the gate reads (fleetPrevious) as working, the same
// rows a node's session list would carry.
func admissionMarkWorking(s *Service, machine string, sessionIDs ...string) {
	rows := make([]proto.Session, 0, len(sessionIDs))
	for _, id := range sessionIDs {
		rows = append(rows, proto.Session{SessionID: id, Status: proto.StatusWorking, State: proto.StateWorking})
	}
	s.fleetKeepPrevious(machine, rows)
}

// admissionDirTask builds one open, supervised task of direction with a linked agent.
func admissionDirTask(id, direction, machine, session string, extra func(*Todo)) *Todo {
	t := &Todo{ID: id, Supervision: &Supervision{Supervisor: direction},
		Agents: []TodoAgent{{MachineID: machine, SessionID: session}}}
	if extra != nil {
		extra(t)
	}
	return t
}

// admissionText renders an admission i18n key (short name) in the test service's language, matching how the gate
// words errors.
func admissionText(s *Service, key string, args ...i18n.Args) string {
	return i18n.T(s.lang(context.Background()), "assistant-tasks."+key, args...)
}

// The launcher group the tests configure: the tasks' launcher "work" and a second member "work-2" share one budget of
// two running tasks; "free" is a launcher outside every group.
var testPool = models.LauncherGroup{Name: "pool", Launchers: []string{"work", "work-2"}, Cap: 2}

// withLauncherGroups pins an admission setting carrying groups (the cache stands in for the stored setting).
func withLauncherGroups(s *Service, groups ...models.LauncherGroup) {
	on := true
	s.admission.mu.Lock()
	s.admission.cached = &AdmissionSettings{Enabled: &on, LauncherGroups: groups}
	s.admission.at = time.Now()
	s.admission.mu.Unlock()
}

// fleetRow is one session row of a node's list: its launcher and whether it is working a turn.
type fleetRow struct {
	id, launcher string
	working      bool
}

// admissionFleet replaces machine's fleet snapshot with rows, as a node's session list would.
func admissionFleet(s *Service, machine string, rows ...fleetRow) {
	list := make([]proto.Session, 0, len(rows))
	for _, r := range rows {
		status := proto.StatusIdle
		if r.working {
			status = proto.StatusWorking
		}
		list = append(list, proto.Session{SessionID: r.id, Status: status, Launcher: r.launcher})
	}
	s.fleetKeepPrevious(machine, list)
}

// runningTask puts an open task of direction with one linked agent into the todo book.
func runningTask(t *testing.T, s *Service, id, direction, machine, session string) {
	t.Helper()
	if err := s.ensureTodosLoaded(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.todos.mu.Lock()
	s.todos.todos[id] = admissionDirTask(id, direction, machine, session, nil)
	s.todos.mu.Unlock()
}

// fullPoolQueued queues a task of launcher "work" behind a one-slot group held by a task on the idle computer.
func fullPoolQueued(t *testing.T, s *Service, d *resourceDevs) *TaskPlan {
	t.Helper()
	healthyIdle(d)
	busyHealthy(d)
	one := testPool
	one.Cap = 1
	withLauncherGroups(s, one)
	runningTask(t, s, "holder", "dir-9", "idle", "sh")
	admissionFleet(s, "idle", fleetRow{"sh", "work-2", true})
	p, _ := queuedStart(t, s, "busy")
	if q := p.Tasks[0].Queue; q == nil || q.Key != admissionGroupFullKey {
		t.Fatalf("precondition: the task waits on the group: %+v", q)
	}
	return p
}

func mustMarshal(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

const gib = int64(1024 * 1024 * 1024)

// swapSampleOS sets a healthy 8-core machine with explicit OS, total RAM, used RAM and swap figures.
func swapSampleOS(d *resourceDevs, osName string, memTotal, memUsed, swapUsed, swapTotal int64) {
	m := admissionMachine(8)
	m.System.OS = osName
	d.machines["busy"] = m
	s := admissionSample(1.0, memTotal, memUsed, 2)
	s.SwapUsed, s.SwapTotal = swapUsed, swapTotal
	d.samples["busy"] = s
}

// Reject real database writes, not an adapter method: acceptance must also survive failures inside its transaction.
func rejectExpiredAnswerWrite(t *testing.T, database *db.DB, table, condition string) func() {
	t.Helper()
	exec := func(sql string) {
		t.Helper()
		if err := database.Transaction(context.Background(), func(tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), sql)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	exec(fmt.Sprintf(`CREATE FUNCTION test_reject_expired_answer() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF %s THEN RAISE EXCEPTION 'synthetic expired answer write failure'; END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER test_reject_expired_answer BEFORE INSERT OR UPDATE ON %s
			FOR EACH ROW EXECUTE FUNCTION test_reject_expired_answer()`, condition, table))
	remove := func() {
		exec("DROP TRIGGER IF EXISTS test_reject_expired_answer ON " + table +
			"; DROP FUNCTION IF EXISTS test_reject_expired_answer()")
	}
	t.Cleanup(remove)
	return remove
}

const askTodoArgs = `{"why_owner":"priority","prior_decision":"none","new_context":"new fixture context","questions":[{"question":"Merge the release PR now?","header":"Merge","recommend":"Merge (Recommended)","options":[` +
	`{"label":"Merge (Recommended)","description":"CI is green"},{"label":"Wait","description":"until the review is in"}]}]}`

// askTodoEnv is threadEnv (a paired bot, the main conversation m1 and the conversation c1x1x1 on server) where c1x1x1 asks.
type askTodoEnv struct{ *threadEnv }

func newAskTodoEnv(t *testing.T, st Store) *askTodoEnv {
	t.Helper()
	e := &askTodoEnv{newThreadEnv(t, st)}
	e.f.mu.Lock()
	e.f.known["c1x1x1"], e.f.known["m1"] = true, true
	e.f.mu.Unlock()
	e.sessions("server", proto.Session{SessionID: "m1", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "c1x1x1", Title: "Release chat", Assistant: true, Status: proto.StatusIdle})
	return e
}

// ask has c1x1x1 ask with ask_user and hands its question answer (what askOnPhone hands it when the card ends) once its
// card is out; it returns the card and the tool's result.
func (e *askTodoEnv) ask(answer string) (proto.Interaction, string) {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan string, 1)
	go func() {
		text, err := e.s.toolAskUser(ctx, "server", "c1x1x1", json.RawMessage(askTodoArgs))
		if err != nil {
			text = "error: " + err.Error()
		}
		done <- text
	}()
	var ix proto.Interaction
	waitFor(e.t, "the question out", func() bool {
		if qs := e.s.pendingQuestions(); len(qs) == 1 {
			ix = qs[0]
			return true
		}
		return false
	})
	if answer == "user spoke" {
		e.s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "c1x1x1"})
	} else if _, err := e.s.Action(ctx, Action{Op: "answer", InteractionID: ix.ID, Answer: json.RawMessage(answer)}); err != nil {
		e.t.Fatal(err)
	}
	select {
	case text := <-done:
		return ix, text
	case <-ctx.Done():
		e.t.Fatal("ask_user did not return")
		return ix, ""
	}
}

// expire is ask with the expiry askOnPhone hands the question when its card expires unanswered.
func (e *askTodoEnv) expire() (proto.Interaction, string) {
	return e.ask(`{"dismiss":true,"reason":"` + proto.DismissedExpired + `"}`)
}

// askTodos are the to-dos that came from a question.
func (e *askTodoEnv) askTodos() []Todo {
	var out []Todo
	for _, t := range e.list() {
		if isAskTodo(t.ID) {
			out = append(out, t)
		}
	}
	return out
}

func (e *askTodoEnv) onlyAskTodo() Todo {
	e.t.Helper()
	list := e.askTodos()
	if len(list) != 1 {
		e.t.Fatalf("%d to-dos from the question, want 1: %+v", len(list), list)
	}
	return list[0]
}

// told are the messages sent into conversation id (through the relay queue, assistant.send).
func (e *askTodoEnv) told(id string) []string {
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	var out []string
	for _, a := range e.f.sends {
		if a["session_id"] == id {
			text, _ := a["text"].(string)
			out = append(out, text)
		}
	}
	return out
}

func agentChoiceMessage(t *testing.T, s *Service, r SessionRef, text string) {
	t.Helper()
	raw, err := json.Marshal(assistantwire.UserSpokeParams{SessionRef: r, Text: text})
	if err != nil {
		t.Fatal(err)
	}
	b := &BusHub{svc: s}
	if err := b.event(context.Background(), busEvent{name: assistantwire.EventUserSpoke, params: raw}); err != nil {
		t.Fatal(err)
	}
}

func dispatchSupervisionNow(t *testing.T, s *Service, signals ...superviseSignal) {
	t.Helper()
	// pendingDecisionReply keeps automatic delivery asleep; this explicit dispatch uses an expired gather window.
	s.superviseTimes.gather = time.Millisecond
	b := &s.supervise
	pending := make(map[string]superviseSignal, len(signals))
	for _, signal := range signals {
		pending[signal.id()] = superviseSignal{Todo: signal.Todo, Kind: signal.Kind, Key: signal.Key,
			At: time.Now().Add(-time.Minute), Machine: signal.Machine, Session: signal.Session, Detail: signal.Detail}
	}
	b.dedupMu.Lock()
	b.mu.Lock()
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	b.timerAt = time.Time{}
	b.pending = pending
	b.sent = map[string]string{}
	b.last = time.Time{}
	b.mu.Unlock()
	b.dedupMu.Unlock()
	t.Cleanup(func() {
		b.dedupMu.Lock()
		b.mu.Lock()
		if b.timer != nil {
			b.timer.Stop()
			b.timer = nil
		}
		b.mu.Unlock()
		b.dedupMu.Unlock()
	})
	s.sendDigest(context.Background())
}

func pendingDecisionReply(t *testing.T, s *Service, todo Todo) superviseSignal {
	t.Helper()
	a := askOf(s, todo.ID)
	if a == nil {
		t.Fatal("decision ask is missing")
	}
	// Keep this fixture's signal pending until dispatchSupervisionNow explicitly releases it. Acquire the same lock
	// order as sendDigest so an already scheduled digest cannot race the metadata-only owner event.
	s.superviseTimes.gather = time.Hour
	b := &s.supervise
	b.dedupMu.Lock()
	b.mu.Lock()
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	b.timerAt = time.Time{}
	b.pending = map[string]superviseSignal{}
	b.mu.Unlock()
	b.dedupMu.Unlock()
	s.UserSpoke(context.Background(), SessionRef{MachineID: a.MachineID, SessionID: a.SessionID})
	waitFor(t, "pending decision reply", func() bool {
		return strings.Contains(strings.Join(pendingKinds(s, todo.ID), ","), sigDecisionReply)
	})
	s.supervise.mu.Lock()
	if s.supervise.timer != nil {
		s.supervise.timer.Stop()
		s.supervise.timer = nil
	}
	s.supervise.timerAt = time.Time{}
	g := s.supervise.pending[todo.ID+"|"+sigDecisionReply]
	s.supervise.mu.Unlock()
	if g.Kind != sigDecisionReply {
		t.Fatalf("pending signal = %+v", g)
	}
	return g
}

func setSupervisorWorking(f *fakeHub) {
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
}

func decisionAgentReplyService(t *testing.T) (*Service, *fakeHub, Todo) {
	t.Helper()
	presenceTimes(t, 0, 0)
	ownerTurnTimes(t, 0, 0)
	s, f, todo := newSupervisedService(t)
	waitsForReview(t, s, f, todo.ID, "The agent needs a choice between two rollout options.")
	if _, err := reviewErr(s, todo.ID, rolloutDecision()); err != nil {
		t.Fatal(err)
	}
	return s, f, todo
}

// parseRenderedCard decodes a botcard.Card JSON payload into its Feishu CardKit 2.0 wire structure.
type renderedCard struct {
	Schema string `json:"schema"`
	Header *struct {
		Title struct {
			Content string `json:"content"`
		} `json:"title"`
		Template    string `json:"template"`
		TextTagList []struct {
			Tag  string `json:"tag"`
			Text struct {
				Content string `json:"content"`
			} `json:"text"`
			Color string `json:"color"`
		} `json:"text_tag_list"`
	} `json:"header"`
	Body struct {
		Elements []map[string]any `json:"elements"`
	} `json:"body"`
}

var cardFontTagRe = regexp.MustCompile(`</?font[^>]*>`)

func visibleCardMarkdownRunes(raw string) int {
	plain := cardFontTagRe.ReplaceAllString(raw, "")
	plain = html.UnescapeString(plain)
	return utf8.RuneCountInString(plain)
}

// assertNoMidWordCut verifies that any ellipsis in text follows a clean word, CJK, or punctuation boundary
// rather than slicing through the middle of an ASCII word, version, or URL token.
func assertNoMidWordCut(t *testing.T, label, text, source string) {
	t.Helper()
	plain := html.UnescapeString(cardFontTagRe.ReplaceAllString(text, ""))
	for _, line := range strings.Split(plain, "\n") {
		idx := strings.Index(line, "…")
		if idx < 0 {
			continue
		}
		prefix := line[:idx]
		if prefix == "" {
			continue
		}
		// Extract the last ASCII/Latin token right before "…".
		runes := []rune(prefix)
		end := len(runes)
		start := end
		for start > 0 && isTokenRune(runes[start-1]) {
			start--
		}
		if start == end {
			continue // ended on CJK, space, or punctuation
		}
		tok := string(runes[start:end])
		// Every trailing ASCII token before "…" must exist as a complete token in source (not a truncated prefix).
		if !containsWholeToken(source, tok) {
			t.Errorf("%s appears mid-word truncated at %q in line %q", label, tok+"…", line)
		}
	}
}

func containsWholeToken(source, tok string) bool {
	if tok == "" {
		return true
	}
	sr := []rune(source)
	tr := []rune(tok)
	for i := 0; i+len(tr) <= len(sr); i++ {
		match := true
		for j := range tr {
			if unicode.ToLower(sr[i+j]) != unicode.ToLower(tr[j]) {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		leftOK := i == 0 || !isTokenRune(sr[i-1])
		rightOK := i+len(tr) == len(sr) || !isTokenRune(sr[i+len(tr)])
		if leftOK && rightOK {
			return true
		}
	}
	return false
}

// countFeishuCardComponents counts all Feishu Card JSON 2.0 components in a card body, matching
// botcard's recursive component counter (including collapsible_panel header title and standard_icon).
func countFeishuCardComponents(els []any) int {
	n := 0
	for _, raw := range els {
		el, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		n++
		switch el["tag"] {
		case "table":
			rows, _ := el["rows"].([]any)
			cols, _ := el["columns"].([]any)
			n += (len(rows) + 1) * len(cols)
		case "column_set":
			cols, _ := el["columns"].([]any)
			for _, rawCol := range cols {
				col, _ := rawCol.(map[string]any)
				n++
				inner, _ := col["elements"].([]any)
				n += countFeishuCardComponents(inner)
			}
		case "collapsible_panel":
			if hdr, ok := el["header"].(map[string]any); ok {
				if hdr["title"] != nil {
					n++
				}
				if hdr["icon"] != nil {
					n++
				}
			}
			inner, _ := el["elements"].([]any)
			n += countFeishuCardComponents(inner)
		case "form", "interactive_container":
			inner, _ := el["elements"].([]any)
			n += countFeishuCardComponents(inner)
		}
	}
	return n
}

// assertStyledDecisionPanelAndCardLimits verifies Feishu Card JSON 2.0 validity: overflow invariant,
// byte limit (<= botcard.MaxBytes), component limit (<= 200), and that every collapsible_panel uses
// botcard.Panel styling (rounded grey border, padding, and right-side down-small-ccm_outlined chevron).
func assertStyledDecisionPanelAndCardLimits(t *testing.T, cardJSON string, expectPanel bool) {
	t.Helper()
	if err := botcard.ValidateOverflowActions(cardJSON); err != nil {
		t.Fatalf("card violated overflow invariant: %v\n%s", err, cardJSON)
	}
	if len(cardJSON) > botcard.MaxBytes {
		t.Fatalf("card JSON = %d bytes, exceeds MaxBytes %d", len(cardJSON), botcard.MaxBytes)
	}
	var root map[string]any
	if err := json.Unmarshal([]byte(cardJSON), &root); err != nil {
		t.Fatalf("unmarshal card JSON: %v\n%s", err, cardJSON)
	}
	body, _ := root["body"].(map[string]any)
	els, _ := body["elements"].([]any)
	if total := countFeishuCardComponents(els); total > 200 {
		t.Fatalf("card component count = %d, exceeds Feishu limit 200", total)
	}
	panelCount := 0
	for _, raw := range els {
		el, ok := raw.(map[string]any)
		if !ok || el["tag"] != "collapsible_panel" {
			continue
		}
		panelCount++
		hdr, _ := el["header"].(map[string]any)
		titleObj, _ := hdr["title"].(map[string]any)
		hdrTitle, _ := titleObj["content"].(string)
		// The standalone screenshot group is open; a budget-driven fallback can keep images in
		// the collapsed details panel, whose title is the details title instead.
		isShots := hdrTitle == "Visual captures" || hdrTitle == "可视化截图" || hdrTitle == "スクリーンショット"
		if exp, ok := el["expanded"].(bool); !ok || exp != isShots {
			t.Errorf("collapsible_panel %q expanded = %v, want %v", hdrTitle, el["expanded"], isShots)
		}
		border, _ := el["border"].(map[string]any)
		if border["color"] != "grey" || border["corner_radius"] != "6px" {
			t.Errorf("collapsible_panel border = %v, want color=grey corner_radius=6px", el["border"])
		}
		if pad, _ := el["padding"].(string); pad == "" {
			t.Errorf("collapsible_panel missing padding:\n%s", cardJSON)
		}
		icon, _ := hdr["icon"].(map[string]any)
		if icon["tag"] != "standard_icon" || icon["token"] != "down-small-ccm_outlined" {
			t.Errorf("collapsible_panel header.icon = %v, want standard_icon down-small-ccm_outlined", hdr["icon"])
		}
		if hdr["icon_position"] != "right" {
			t.Errorf("collapsible_panel header.icon_position = %v, want right", hdr["icon_position"])
		}
	}
	if expectPanel && panelCount == 0 {
		t.Fatalf("expected at least one styled collapsible_panel:\n%s", cardJSON)
	}
}

// pastDeadline moves task id's decision deadline into the past, as if it had passed.
func pastDeadline(t *testing.T, s *Service, id string) {
	t.Helper()
	s.accept.mu.Lock()
	defer s.accept.mu.Unlock()
	a := s.accept.asks[id]
	if a == nil || a.Deadline.IsZero() {
		t.Fatalf("task %s has no decision with a deadline: %+v", id, a)
	}
	a.Deadline = time.Now().Add(-time.Minute)
}

const askDeadlineArgsJSON = `{"why_owner":"priority","prior_decision":"none","new_context":"new fixture context","deadline":"%s","reversible":%s,"questions":[{"question":"Merge the release PR now?","header":"Merge",` +
	`"recommend":"Merge","options":[{"label":"Merge","description":"CI is green"},{"label":"Wait"}]}]}`

// askWith is askTodoEnv.ask with args, the card expiring unanswered.
func (e *askTodoEnv) expireWith(args string) (proto.Interaction, string) {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan string, 1)
	go func() {
		text, err := e.s.toolAskUser(ctx, "server", "c1x1x1", json.RawMessage(args))
		if err != nil {
			text = "error: " + err.Error()
		}
		done <- text
	}()
	var ix proto.Interaction
	waitFor(e.t, "the question card", func() bool {
		select {
		case text := <-done: // refused before any card
			e.t.Fatalf("ask_user returned before a card: %s", text)
		default:
		}
		if qs := e.s.pendingQuestions(); len(qs) == 1 {
			ix = qs[0]
			return true
		}
		return false
	})
	if _, err := e.s.Action(ctx, Action{Op: "answer", InteractionID: ix.ID,
		Answer: json.RawMessage(`{"dismiss":true,"reason":"` + proto.DismissedExpired + `"}`)}); err != nil {
		e.t.Fatal(err)
	}
	select {
	case text := <-done:
		return ix, text
	case <-ctx.Done():
		e.t.Fatal("ask_user did not return")
		return ix, ""
	}
}

// rolloutDecision is a complete needs_user review: a call on priority, which can be undone.
func rolloutDecision() map[string]any {
	return map[string]any{"verdict": "needs_user", "why_owner": "priority", "reason": "先灰度还是直接全量", "recommend": "先灰度 10%",
		"options": []map[string]string{
			{"label": "先灰度 10%", "leads_to": "今天放 10%，明天看数据再全量"},
			{"label": "直接全量", "leads_to": "今天全部用户都用上，出问题要整体回滚"},
		},
		"cost_of_waiting": "新版本每天晚一天上线", "prior_decision": fixturePriorDecision, "new_context": fixtureNewContext}
}

// dropTableDecision is a complete needs_user review of a step that cannot be undone.
func dropTableDecision() map[string]any {
	return map[string]any{"verdict": "needs_user", "why_owner": "irreversible", "reason": "删不删旧表", "recommend": "删掉旧表",
		"options": []map[string]string{
			{"label": "删掉旧表", "leads_to": "旧数据不能恢复，释放 40 GB"},
			{"label": "先留着", "leads_to": "继续占空间，迁移算没收尾"},
			{"label": "先导出再删", "leads_to": "多花半天，数据留一份备份"},
		},
		"cost_of_waiting": "磁盘两周后写满", "prior_decision": fixturePriorDecision, "new_context": fixtureNewContext}
}

// reviewErr is task_review with args as given (nothing filled in), and its error.
func reviewErr(s *Service, todo string, args map[string]any) (string, error) {
	args["todo_id"] = todo
	raw, _ := json.Marshal(args)
	return s.runTool(context.Background(), "server", "conv1", "task_review", raw)
}

// answerAsk posts body to the accept route of to-do id for the round that waits now.
func answerAsk(s *Service, id string, body map[string]string) *httptest.ResponseRecorder {
	if a := askOf(s, id); a != nil {
		body["asked_at"] = a.AskedAt.Format(timeKeyLayout)
	}
	raw, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/todos/"+id+"/accept", strings.NewReader(string(raw))))
	return rec
}

// signalled says the supervisor was or is about to be told signal kind of task id: it waits to go out, or a
// supervision message with text went.
func signalled(s *Service, f *fakeHub, id, kind, text string) bool {
	b := &s.supervise
	b.mu.Lock()
	_, waiting := b.pending[id+"|"+kind]
	b.mu.Unlock()
	return waiting || slices.ContainsFunc(f.notices(), func(n string) bool { return strings.Contains(n, text) })
}

// forgetSignals has the supervision book forget what waits and what it told, as a restart of the assistant does, once
// what waited went out: what is told "once" must not come again from the state that is kept.
func forgetSignals(t *testing.T, s *Service) {
	t.Helper()
	b := &s.supervise
	waitFor(t, "the supervision message", func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		return len(b.pending) == 0
	})
	b.mu.Lock()
	b.sent = map[string]string{}
	b.mu.Unlock()
}

func pendingKinds(s *Service, id string) (out []string) {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	for k := range b.pending {
		if strings.HasPrefix(k, id+"|") {
			out = append(out, strings.TrimPrefix(k, id+"|"))
		}
	}
	slices.Sort(out)
	return out
}

// notesEnv is outcomeEnv's assistant (a knowledge base whose project 天气-app holds box:/code/weather) with
// conv_lead a leader filed under that project, and conv_other a leader filed under none.
func notesEnv(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	s, f, _ := outcomeEnv(t, nil, outcomeReply)
	e := kbEng(t, s)
	p, _ := e.Store.Project("天气-app")
	p.Goal = "Ship the weather app on iOS and Android"
	if err := e.Store.PutProject(p); err != nil {
		t.Fatal(err)
	}
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"conv_lead", "conv_other"} })
	b := &s.directions
	b.mu.Lock()
	if !s.directionsLocked(context.Background()) {
		t.Fatal("directions unreadable")
	}
	b.m["conv_lead"] = &direction{MachineID: "server", Project: "天气-app", By: directionByUser, At: time.Now(), Name: "Weather"}
	b.m["conv_other"] = &direction{MachineID: "server", By: directionByUser, At: time.Now(), Name: "Infra"}
	b.mu.Unlock()
	return s, f
}

func putNotes(t *testing.T, s *Service, id, body string, readonly bool) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/assistant/directions/"+id+"/notes", strings.NewReader(body))
	if readonly {
		req.Header.Set(RoleHeader, "readonly")
	}
	s.ServeHTTP(rec, req)
	return rec
}

func mustTodo(t *testing.T, s *Service, title string) Todo {
	t.Helper()
	td, ok := todoByTitle(s, title)
	if !ok {
		t.Fatalf("no to-do %q", title)
	}
	return td
}

func (e *todoEventEnv) changedNames() []assistantwire.LeaderChangedEvent { return e.syncLeaders() }

// directionSettingCall is one persona_settings call whose card may keep it waiting.
type directionSettingCall struct {
	text  string
	isErr bool
}

func callDirectionSetting(s *Service, session, args string) directionSettingCall {
	r := s.Tool(context.Background(), ToolCall{Name: "persona_settings", MachineID: "server", SessionID: session,
		Arguments: json.RawMessage(args)})
	return directionSettingCall{text: r.Content[0].Text, isErr: r.IsError}
}

func setDirectionSetting(s *Service, session, value string) chan directionSettingCall {
	done := make(chan directionSettingCall, 1)
	go func() {
		done <- callDirectionSetting(s, session, `{"action":"set","key":"direction.conv_lead.prompt","value":`+value+`}`)
	}()
	return done
}

func answerDirectionSettingCard(t *testing.T, s *Service, id string, allow bool, want ...string) {
	t.Helper()
	if _, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: id, Answer: standingJSON(t, proto.Resolution{Allow: &allow})}); !answerEnded(err, strings.Join(want, "")) {
		t.Fatal(err)
	}
}

func waitDirectionSetting(t *testing.T, done <-chan directionSettingCall) directionSettingCall {
	t.Helper()
	select {
	case got := <-done:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("persona_settings did not return")
		return directionSettingCall{}
	}
}

// Seed the persisted records directly so setup has no asynchronous direction sync
// publishing a snapshot on behalf of the name-change operation under test.
func directionTitleEnv(t *testing.T) *todoEventEnv {
	t.Helper()
	e := directionEnv(t, &memStore{})
	e.s.titleSet("server", "lead0001", "1117 | 文档 | Handoff notes", titleByAssistant)
	e.s.titleSet("server", "side0001", "1117 | 研究 | A question", titleByAssistant)
	e.s.titleSet("server", "conv_main", "1117 | 探索 | Main history", titleByAssistant)
	setSettings(t, e.s, func(v *Settings) {
		v.MachineID, v.Main = "server", "conv_main"
		v.Leaders = []string{"lead0001", "conv_main"}
	})
	cfg := e.s.settings(t.Context())
	e.f.setSessions(cfg.MachineID,
		proto.Session{MachineID: cfg.MachineID, SessionID: "conv_main", Assistant: true, Agent: "codex"},
		proto.Session{MachineID: cfg.MachineID, SessionID: "lead0001", Assistant: true, Agent: "codex"},
		proto.Session{MachineID: cfg.MachineID, SessionID: "side0001", Assistant: true, Agent: "codex"})
	b := &e.s.directions
	b.mu.Lock()
	if !e.s.directionsLocked(t.Context()) {
		b.mu.Unlock()
		t.Fatal("direction records unavailable")
	}
	b.m["lead0001"] = &direction{MachineID: cfg.MachineID, By: directionByUser, At: time.Now(),
		Name: "Platform supervisor", NameBy: directionByAssistant}
	b.mu.Unlock()
	return e
}

const treeMain = "conv_main"

// treeEnv is directionEnv with a main conversation and two current leaders, A and B.
func treeEnv(t *testing.T) *todoEventEnv {
	t.Helper()
	e := directionEnv(t, &memStore{})
	setSettings(t, e.s, func(v *Settings) { v.Main = treeMain })
	e.title("conv_lead_a", "1110 | 功能 | Android parity")
	e.title("conv_lead_b", "1110 | 功能 | Push relay")
	e.leaders("conv_lead_a", "conv_lead_b")
	e.syncLeaders()
	return e
}

// task is a new to-do changed by fn.
func (e *todoEventEnv) task(title string, fn func(*Todo)) string {
	e.t.Helper()
	id := e.create(title).ID
	e.s.todos.mu.Lock()
	if fn != nil {
		todo := e.s.todos.todos[id]
		e.s.todos.indexTodoLocked(todo, false)
		fn(todo)
		e.s.todos.indexTodoLocked(todo, true)
	}
	e.s.todos.mu.Unlock()
	return id
}

func supervisedBy(sup string) func(*Todo) {
	return func(t *Todo) {
		t.DirectionID = sup
		t.Supervision = &Supervision{Supervisor: sup}
	}
}

func (e *todoEventEnv) tree() directionTree {
	e.t.Helper()
	return e.s.directionTree(context.Background(), time.Now())
}

func taskIDs(d treeDirection) []string {
	var out []string
	for _, t := range d.Tasks {
		out = append(out, t.ID)
	}
	return out
}

func (e *todoEventEnv) directionsEvents() int {
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	n := 0
	for _, ev := range e.f.events {
		if ev == "directions" {
			n++
		}
	}
	return n
}

// askTask is an open to-do as an expired question becomes one (ask_todo.go): its id starts with askTodoPrefix.
func (e *todoEventEnv) askTask(title string) string {
	e.t.Helper()
	id := e.task(title, nil)
	e.s.todos.mu.Lock()
	t := e.s.todos.todos[id]
	delete(e.s.todos.todos, id)
	t.ID = askTodoPrefix + "q1"
	e.s.todos.todos[t.ID] = t
	e.s.todos.mu.Unlock()
	return t.ID
}

// directionEnv is the assistant on a hub that takes the extensions' events, over a store that outlives it (restart).
func directionEnv(t *testing.T, st *memStore) *todoEventEnv {
	t.Helper()
	e := newTodoEventEnv(t, st)
	if err := e.s.ensureTodosLoaded(context.Background()); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *todoEventEnv) title(id, title string) {
	b := &e.s.titles
	b.mu.Lock()
	defer b.mu.Unlock()
	if !e.s.titlesLocked(context.Background()) {
		e.t.Fatal("titles not readable")
	}
	b.m[id] = &convTitle{MachineID: "m", Title: title, By: titleByUser, Started: time.Now()}
}

func (e *todoEventEnv) leaders(ids ...string) {
	setSettings(e.t, e.s, func(v *Settings) { v.Leaders = ids })
	ctx := context.Background()
	machine := e.s.settings(ctx).MachineID
	var rows []db.ConversationSpace
	for _, id := range ids {
		if id != "" {
			rows = append(rows, db.ConversationSpace{MachineID: machine, SessionID: id})
			e.f.listSession(machine, id) // a direction's conversation is listed: its space is read from it (#34853)
		}
	}
	e.s.noteConversationSpaces(ctx, rows)
}

// syncLeaders compares the leaders now and returns the leader.changed events it told.
func (e *todoEventEnv) syncLeaders() []assistantwire.LeaderChangedEvent {
	e.t.Helper()
	e.s.directionsSync(context.Background())
	var out []assistantwire.LeaderChangedEvent
	for _, ev := range e.told() {
		if ev.name != assistantwire.EventLeaderChanged {
			continue
		}
		var c assistantwire.LeaderChangedEvent
		if err := json.Unmarshal(ev.raw, &c); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

type orchPolicyMemStore struct {
	*memStore
	repos map[string]repository.TaskSet
	plans []db.TaskPlanRow
}

func (m *orchPolicyMemStore) TodoRepositories(_ context.Context, id string) (repository.TaskSet, error) {
	if set, ok := m.repos[id]; ok {
		return set, nil
	}
	return repository.TaskSet{TodoID: id}, nil
}

func (m *orchPolicyMemStore) CreateTodoWithRepositories(context.Context, db.TodoRow, repository.CreateBindings) error {
	return nil
}

func (m *orchPolicyMemStore) SetTodoRepositories(context.Context, string, repository.SetInput) (repository.TaskSet, error) {
	return repository.TaskSet{}, nil
}

func (m *orchPolicyMemStore) SetTodoRepositoryLinks(context.Context, string, string, repository.LinksInput) (repository.TaskSet, error) {
	return repository.TaskSet{}, nil
}

func (m *orchPolicyMemStore) TaskPlansQueued(_ context.Context, _ time.Time) ([]db.TaskPlanRow, error) {
	return append([]db.TaskPlanRow(nil), m.plans...), nil
}

func (m *orchPolicyMemStore) CreateTaskPlan(_ context.Context, row db.TaskPlanRow) error {
	m.plans = append(m.plans, row)
	return nil
}

func (m *orchPolicyMemStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	for i := range m.plans {
		if m.plans[i].ID == id {
			cp := m.plans[i]
			return &cp, nil
		}
	}
	return nil, nil
}

func (m *orchPolicyMemStore) TaskPlans(_ context.Context, conv string) ([]db.TaskPlanRow, error) {
	var out []db.TaskPlanRow
	for _, r := range m.plans {
		if r.Conversation == conv {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *orchPolicyMemStore) UpdateTaskPlan(_ context.Context, id, fromState, toState string, tasks json.RawMessage, at time.Time) (bool, error) {
	for i := range m.plans {
		if m.plans[i].ID == id && (fromState == "" || m.plans[i].State == fromState) {
			m.plans[i].State = toState
			m.plans[i].Tasks = tasks
			m.plans[i].UpdatedAt = at
			return true, nil
		}
	}
	return false, nil
}

func (m *orchPolicyMemStore) AppendFeed(context.Context, db.FeedRow) error { return nil }

func (m *orchPolicyMemStore) Feed(context.Context, string, time.Time, int) ([]db.FeedRow, error) {
	return nil, nil
}

// memOutbox is OutboxStore in memory.
type memOutbox struct {
	mu    sync.Mutex
	seq   int64
	items []db.OutboxItem
}

func (m *memOutbox) OutboxAdd(_ context.Context, it db.OutboxItem, keep int, staleBefore time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if slices.ContainsFunc(m.items, func(x db.OutboxItem) bool { return x.ID == it.ID }) {
		return nil
	}
	m.seq++
	it.Seq = m.seq
	if it.CreatedAt.IsZero() {
		it.CreatedAt = time.Now()
	}
	m.items = append(m.items, it)
	m.items = slices.DeleteFunc(m.items, func(x db.OutboxItem) bool { return x.Kind == outboxBroadcast && x.CreatedAt.Before(staleBefore) })
	n := 0
	for i := len(m.items) - 1; i >= 0; i-- {
		if m.items[i].Kind == it.Kind {
			if n++; n > keep {
				m.items = slices.Delete(m.items, i, i+1)
			}
		}
	}
	return nil
}

func (m *memOutbox) OutboxCount(context.Context) (int, error) { return m.len(), nil }

func (m *memOutbox) OutboxItems(ctx context.Context, limit int) ([]db.OutboxItem, error) {
	return m.OutboxItemsAfter(ctx, 0, limit)
}

func (m *memOutbox) OutboxItemsAfter(_ context.Context, after int64, limit int) ([]db.OutboxItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	start := 0
	for start < len(m.items) && m.items[start].Seq <= after {
		start++
	}
	return slices.Clone(m.items[start:min(start+limit, len(m.items))]), nil
}

func (m *memOutbox) OutboxDone(_ context.Context, ids []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items = slices.DeleteFunc(m.items, func(x db.OutboxItem) bool { return slices.Contains(ids, x.ID) })
	return nil
}

func (m *memOutbox) len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.items)
}

// outboxHub is a hub on the bus that can be away (dials refused), and records what reaches it, in order.
type outboxHub struct {
	srv         *httptest.Server
	up          atomic.Bool
	legacy      bool // answers manager.outbox unknown_method, like a hub from before it
	notifyReply json.RawMessage
	failN       atomic.Int32
	freeze      bool // guarded by mu: notify.request gets no answer

	mu   sync.Mutex
	got  []string // "push <id>", "broadcast <type>", in the order taken
	conn *websocket.Conn
}

func newOutboxHub(t *testing.T) *outboxHub {
	h := &outboxHub{notifyReply: json.RawMessage(`{"ok":true}`)}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !h.up.Load() {
			http.Error(w, "away", http.StatusServiceUnavailable)
			return
		}
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		h.mu.Lock()
		h.conn = ws
		h.mu.Unlock()
		conn := bus.NewConn(r.Context(), ws)
		p := rpc.New("h", conn)
		p.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case assistantwire.MethodHello, assistantwire.MethodSnapshot:
				return map[string]any{}, nil
			case assistantwire.MethodNotify:
				h.mu.Lock()
				frozen := h.freeze
				h.mu.Unlock()
				if frozen {
					time.Sleep(time.Second) // sleep-ok: longer than the caller waits; moved unchanged from outbox_test.go (#22546)
				}
				var n NotifyRequest
				if err := json.Unmarshal(params, &n); err != nil {
					return nil, &rpc.Error{Code: bus.CodeInvalidParams, Message: err.Error()}
				}
				h.take(itemString(assistantwire.OutboxItem{Notification: &n.Notification}))
				return h.notifyReply, nil
			case assistantwire.MethodOutbox:
				if h.legacy {
					return nil, &rpc.Error{Code: bus.CodeUnknownMethod, Message: "unknown method " + method}
				}
				var o assistantwire.Outbox
				_ = json.Unmarshal(params, &o)
				res := assistantwire.OutboxResult{Done: []string{}}
				for _, it := range o.Items {
					h.take(itemString(it))
					res.Done = append(res.Done, it.ID)
				}
				if h.failN.Add(-1) >= 0 {
					return nil, &rpc.Error{Code: "busy", Message: "taken, but the answer is lost"}
				}
				return res, nil
			}
			return nil, &rpc.Error{Code: "not_found", Message: method}
		}
		p.OnEvent = func(event string, params json.RawMessage) {
			if event == assistantwire.EventBroadcast {
				var b Broadcast
				_ = json.Unmarshal(params, &b)
				h.take(itemString(assistantwire.OutboxItem{Message: b.Message}))
			}
		}
		_ = p.Serve(r.Context(), conn)
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func itemString(it assistantwire.OutboxItem) string {
	if n := it.Notification; n != nil {
		if n.Kind == assistantwire.NotifyReply {
			return "reply " + n.ID
		}
		return "push " + n.ID
	}
	var m struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(it.Message, &m)
	return "broadcast " + m.Type
}

func (h *outboxHub) take(s string) {
	h.mu.Lock()
	h.got = append(h.got, s)
	h.mu.Unlock()
}

func (h *outboxHub) taken() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.got)
}

// drop cuts the connection and keeps dials refused: the hub is away.
func (h *outboxHub) drop() {
	h.up.Store(false)
	h.mu.Lock()
	c := h.conn
	h.mu.Unlock()
	if c != nil {
		_ = c.CloseNow()
	}
}

func (h *outboxHub) waitFor(t *testing.T, want []string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !slices.Equal(slices.DeleteFunc(h.taken(), func(s string) bool { return s == "broadcast directions" }), want) {
		if time.Now().After(deadline) {
			t.Fatalf("the hub took %q, want %q", h.taken(), want)
		}
		time.Sleep(20 * time.Millisecond) // sleep-ok: poll interval of a deadline loop; moved unchanged from outbox_test.go (#22546)
	}
}

func startOutboxManager(t *testing.T, h *outboxHub, out OutboxStore, ext ...Extensions) *BusHub {
	t.Helper()
	o := BusOptions{Hub: h.srv.URL, Token: "jb_x", Logf: testLogf(t), Backoff: 20 * time.Millisecond, Outbox: out}
	if len(ext) > 0 {
		o.Extensions = ext[0]
	}
	b := NewBusHub(o)
	b.client.MaxBackoff = 100 * time.Millisecond
	svc := New(Options{Hub: b, Store: func() Store { return &memStore{} }, Logf: testLogf(t)})
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- b.Serve(ctx, svc) }()
	t.Cleanup(func() {
		cancel()
		<-served
	})
	return b
}

// delayedWaitTestStore adds revision CAS only to the durable-wait fixtures. The shared memStore deliberately keeps
// its older, PutSetting-only capabilities because other APIs use those capabilities to reject unsupported writes.
type delayedWaitTestStore struct {
	Store
	mu sync.Mutex
}

func (st *delayedWaitTestStore) CompareSetting(ctx context.Context, key string, revision int64, value any) (bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	var current schedule.DelayedWaitDoc
	if _, err := st.Store.Setting(ctx, key, &current); err != nil {
		return false, err
	}
	if current.Revision != revision {
		return false, nil
	}
	if err := st.Store.PutSetting(ctx, key, value); err != nil {
		return false, err
	}
	return true, nil
}

func withDelayedWaitCAS(st Store) Store { return &delayedWaitTestStore{Store: st} }

// copyReceiptFixtureTasks mirrors the task/link snapshot that PostgreSQL reloads. planMemStore has no to-do tables;
// the new manager's receipt and turn-ledger memory deliberately stays separate.
func copyReceiptFixtureTasks(first, second *Service) {
	first.todos.mu.RLock()
	defer first.todos.mu.RUnlock()
	second.todos.mu.Lock()
	defer second.todos.mu.Unlock()
	second.todos.todos = map[string]*Todo{}
	for id, todo := range first.todos.todos {
		copy := copyTodoLocked(todo)
		second.todos.todos[id] = &copy
	}
	second.todos.activeBySession = map[[2]string]string{}
	for ref, id := range first.todos.activeBySession {
		second.todos.activeBySession[ref] = id
	}
	second.todos.spacesByKey = map[string]string{}
	for ref, id := range first.todos.spacesByKey {
		second.todos.spacesByKey[ref] = id
	}
	second.todos.loaded = true
}

type storedPlacementEntry struct {
	row db.PlacementRow
	dec placement
}

func storedPlacements(t *testing.T, st *memStore) []storedPlacementEntry {
	t.Helper()
	rows := make([]db.PlacementRow, 0, len(st.Placements()))
	for _, row := range st.Placements() {
		cp := row
		cp.Decision = slices.Clone(row.Decision)
		rows = append(rows, cp)
	}
	slices.SortFunc(rows, func(a, b db.PlacementRow) int {
		if c := a.At.Compare(b.At); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	out := make([]storedPlacementEntry, 0, len(rows))
	for _, row := range rows {
		var p placement
		if err := json.Unmarshal(row.Decision, &p); err != nil {
			t.Fatalf("unmarshal placement %s: %v", row.ID, err)
		}
		out = append(out, storedPlacementEntry{row: row, dec: p})
	}
	return out
}

func storedPlacementsForTask(t *testing.T, st *memStore, taskID string) []storedPlacementEntry {
	t.Helper()
	var out []storedPlacementEntry
	for _, e := range storedPlacements(t, st) {
		if e.dec.TaskID == taskID || e.row.TaskID == taskID {
			out = append(out, e)
		}
	}
	return out
}

type placementTaskStore struct {
	*profileTaskStore
}

func (st *placementTaskStore) TaskPlansQueued(_ context.Context, _ time.Time) ([]db.TaskPlanRow, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make([]db.TaskPlanRow, 0, len(st.plans))
	for _, row := range st.plans {
		out = append(out, row)
	}
	return out, nil
}

type placementTestEnv struct {
	s     *Service
	f     *todoEventHub
	d     *resourceDevs
	store *placementTaskStore
	mu    sync.Mutex
	now   time.Time
}

func (e *placementTestEnv) clockNow() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.now
}

func (e *placementTestEnv) advance(d time.Duration) {
	e.mu.Lock()
	e.now = e.now.Add(d)
	e.mu.Unlock()
}

func (e *placementTestEnv) placementEvents() []assistantwire.PlacementPendingEvent {
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	var out []assistantwire.PlacementPendingEvent
	for _, ev := range e.f.sent {
		if ev.name != assistantwire.EventPlacementPending {
			continue
		}
		var p assistantwire.PlacementPendingEvent
		if json.Unmarshal(ev.raw, &p) == nil {
			out = append(out, p)
		}
	}
	return out
}

func newPlacementTestEnv(t *testing.T) *placementTestEnv {
	t.Helper()
	base := newFakeHub().withMachine()
	base.devices = []Device{
		{ID: "hub-1", Name: "Hub", Kind: "local", Home: "/home/hub", Online: true, Reachable: true},
		{ID: "linux-heavy", Name: "Linux Heavy", Kind: "remote", Home: "/home/linux", Online: true, Reachable: true},
		{ID: "linux-idle", Name: "Linux Idle", Kind: "remote", Home: "/home/linux", Online: true, Reachable: true},
		{ID: "mac-1", Name: "Mac Mini", Kind: "remote", Home: "/Users/dev", Online: true, Reachable: true},
	}
	base.devicesFull = true
	base.launcherList = []proto.Launcher{
		{Name: "codex"},
		{Name: "claude"},
	}
	base.sessions["hub-1"] = []proto.Session{
		{SessionID: "conv_pub", Title: "Public Chat", Assistant: true},
		{SessionID: "conv_priv", Title: "Private Health Chat", Assistant: true, Space: SpaceHealth},
	}
	base.setItems(proto.Item{Role: "user", Kind: proto.KindText, Text: "Proceed"})
	base.sessions["linux-heavy"] = nil
	base.sessions["linux-idle"] = nil
	base.sessions["mac-1"] = nil
	th := &todoEventHub{Hub: base}

	d := &resourceDevs{
		fleetDevs: newFleetDevs(),
		machines: map[string]*proto.Machine{
			"hub-1":       {Kind: "local", OS: "linux", Arch: "amd64", System: &proto.System{OS: "linux", Arch: "amd64", Cores: 16}},
			"linux-heavy": {Kind: "remote", OS: "linux", Arch: "amd64", System: &proto.System{OS: "linux", Arch: "amd64", Cores: 8}},
			"linux-idle":  {Kind: "remote", OS: "linux", Arch: "amd64", System: &proto.System{OS: "linux", Arch: "amd64", Cores: 8}},
			"mac-1":       {Kind: "remote", OS: "darwin", Arch: "arm64", System: &proto.System{OS: "darwin", Arch: "arm64", Cores: 12}},
		},
		samples: map[string]*proto.MetricSample{
			"hub-1": admissionSample(0.2, 32<<30, 8<<30, 0), "linux-heavy": admissionSample(4.0, 32<<30, 20<<30, 2),
			"linux-idle": admissionSample(0.5, 32<<30, 6<<30, 0), "mac-1": admissionSample(1.0, 32<<30, 8<<30, 1),
		},
		versions: map[string]*bool{},
	}
	for _, dev := range base.devices {
		d.add(dev.ID, dev.Name)
		d.setSessions(dev.ID, base.sessions[dev.ID])
	}

	store := &placementTaskStore{profileTaskStore: &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
	env := &placementTestEnv{
		f: th, d: d, store: store, now: time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC),
	}
	s := New(Options{
		Hub: th, Store: func() Store { return store }, Logf: func(string, ...any) {},
	})
	env.s = s
	s.models().AllowAllDiscovered(true)
	t.Cleanup(func() {
		waitFor(t, "task starts settle", func() bool { return s.taskStarting.Load() == 0 })
	})
	s.devs = d
	s.models().HealthState().Loaded = true
	s.models().HealthState().Recheck = map[string]*models.HealthRecheck{}
	s.models().HealthState().RecheckAt = map[string]time.Time{}
	on := true
	s.admission.cached = &AdmissionSettings{Enabled: &on}
	s.admission.at = time.Now()
	s.admission.machineClaims = map[string]int{}
	s.admission.directionClaims = map[string]int{}
	setSettings(t, s, func(v *Settings) {
		v.Main = "conv_pub"
		v.MachineID = "hub-1"
	})

	s.placementSched.now = env.clockNow
	s.placementSched.manualSweep = true
	// Register public/private conversation spaces in the space book so todoVerdicts knows them immediately.
	s.noteConversationSpaces(context.Background(), []db.ConversationSpace{
		{MachineID: "hub-1", SessionID: "conv_pub", Space: ""},
		{MachineID: "hub-1", SessionID: "conv_priv", Space: SpaceHealth},
	})
	return env
}

func (e *placementTestEnv) doReq(method, path, role, extID, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	if role != "" {
		r.Header.Set(RoleHeader, role)
	}
	if extID != "" {
		r.Header.Set(ExtensionHeader, extID)
	}
	e.s.ServeHTTP(rec, r)
	return rec
}

func extractPlanID(t *testing.T, res string) string {
	t.Helper()
	id := regexp.MustCompile(`plan_[0-9a-f]+`).FindString(res)
	if id == "" {
		t.Fatalf("no plan id in response: %s", res)
	}
	return id
}

func (e *placementTestEnv) setDevicesOnline(online map[string]bool) {
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	for i := range e.f.Hub.(*fakeHub).devices {
		on := online[e.f.Hub.(*fakeHub).devices[i].ID]
		e.f.Hub.(*fakeHub).devices[i].Online = on
		e.f.Hub.(*fakeHub).devices[i].Reachable = on
	}
}

// Keep the placement policy goldens independent of random IDs, wall time and locale.
// Candidate order, filter keys, sort inputs and the winning target are observable decisions.
func checkPlacementGolden(t *testing.T, p *placement, want string) {
	t.Helper()
	if p == nil {
		t.Fatal("missing placement")
	}
	var got strings.Builder
	fmt.Fprintf(&got, "v%d %s %s -> %s (%s)", p.PolicyVersion, p.Mode, p.Requested, p.Choice, p.ReasonKey)
	for _, c := range p.Candidates {
		fmt.Fprintf(&got, " | %s", c.Machine)
		for _, h := range c.Hits {
			fmt.Fprintf(&got, " %s", h.Key)
		}
		if c.LoadPerCore != nil {
			fmt.Fprintf(&got, " load=%g free=%d", *c.LoadPerCore, *c.FreeBytes)
		}
		if c.HealthRank != nil {
			fmt.Fprintf(&got, " health=%d", *c.HealthRank)
		}
	}
	if got.String() != want {
		t.Fatalf("placement:\n got %s\nwant %s", got.String(), want)
	}
}

// The test store keeps placement rows under their IDs. A reconciliation must
// finish the row written at bind, so a second row is also a test failure.
func onlyStoredPlacement(t *testing.T, store models.SettingsPrefixStore) placement {
	t.Helper()
	records, err := store.SettingsPrefix(context.Background(), "placement.")
	if err != nil || len(records) != 1 {
		t.Fatalf("got %d placement records, %v", len(records), err)
	}
	var p placement
	for key, raw := range records {
		if err := json.Unmarshal(raw, &p); err != nil || key != "placement."+p.ID {
			t.Fatalf("invalid placement %s: %s, %v", key, raw, err)
		}
	}
	return p
}

// setTodoDue gives to-do id the deadline at.
func setTodoDue(t *testing.T, s *Service, id string, at time.Time) {
	t.Helper()
	at = at.UTC()
	if _, err := s.editTodo(context.Background(), id, db.TodoEdit{SetDue: true, DueAt: &at}); err != nil {
		t.Fatal(err)
	}
}

// planArgsWithStep is planArgs(false) with the task's owner_step set to step.
func planArgsWithStep(t *testing.T, step string) json.RawMessage {
	t.Helper()
	var in map[string]any
	if err := json.Unmarshal(planArgs(false), &in); err != nil {
		t.Fatal(err)
	}
	in["tasks"].([]any)[0].(map[string]any)["owner_step"] = step
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// setTodosV2Enabled writes the stored Labs preference used by rollback binaries.
func setTodosV2Enabled(t *testing.T, s *Service, on bool) {
	t.Helper()
	setSettings(t, s, func(v *Settings) {
		v.TodosV2 = &on
	})
}

// todoReadyRepoStore augments memStore with in-memory todoRepositoryStore bindings for offline delivery-role tests.
type todoReadyRepoStore struct {
	*memStore
	mu    sync.Mutex
	repos map[string]repository.TaskSet
	err   error
}

func (m *todoReadyRepoStore) setErr(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.err = err
}

func (m *todoReadyRepoStore) setRepo(id string, set repository.TaskSet) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.repos == nil {
		m.repos = map[string]repository.TaskSet{}
	}
	m.repos[id] = set
}

func (m *todoReadyRepoStore) TodoRepositories(_ context.Context, id string) (repository.TaskSet, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return repository.TaskSet{}, m.err
	}
	if set, ok := m.repos[id]; ok {
		return set, nil
	}
	return repository.TaskSet{TodoID: id}, nil
}

func (m *todoReadyRepoStore) CreateTodoWithRepositories(context.Context, db.TodoRow, repository.CreateBindings) error {
	return errors.New("not implemented")
}

func (m *todoReadyRepoStore) SetTodoRepositories(context.Context, string, repository.SetInput) (repository.TaskSet, error) {
	return repository.TaskSet{}, errors.New("not implemented")
}

func (m *todoReadyRepoStore) SetTodoRepositoryLinks(context.Context, string, string, repository.LinksInput) (repository.TaskSet, error) {
	return repository.TaskSet{}, errors.New("not implemented")
}

func newTodoReadyService(t *testing.T, st Store) (*Service, *fakeHub) {
	t.Helper()
	presenceTimes(t, 0, 0)
	ownerTurnTimes(t, 0, 0)
	s, f := newQuietServiceOn(t, st)
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{PublicURL: "https://persona.example"}, nil
	})
	return s, f
}

func sendsToConversation(f *fakeHub, sessionID string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, a := range f.sends {
		if a["session_id"] == sessionID {
			text, _ := a["text"].(string)
			out = append(out, text)
		}
	}
	return out
}

func createRequestAndPiece(t *testing.T, s *Service, origin, title, notes, partOf string, after []string) Todo {
	t.Helper()
	ctx := context.Background()
	var plan db.TodoEdit
	if partOf != "" {
		plan.PartOf = &partOf
	}
	if len(after) > 0 {
		a := append([]string(nil), after...)
		plan.After = &a
	}
	var (
		todo Todo
		err  error
	)
	if origin != "" {
		todo, err = s.createPieceTodo(ctx, origin, title, notes, plan)
	} else {
		todo, err = s.createPlainTodo(ctx, title, notes, plan)
	}
	if err != nil {
		t.Fatalf("create todo %q: %v", title, err)
	}
	return todo
}

// listedTodos is GET /api/v1/todos as the apps read it: each to-do as JSON, by id.
func listedTodos(t *testing.T, s *Service) map[string]map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/todos", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Todos []map[string]any `json:"todos"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	byID := map[string]map[string]any{}
	for _, x := range out.Todos {
		id, _ := x["id"].(string)
		byID[id] = x
	}
	return byID
}

// listedAsk is the `ask` of to-do id in GET /api/v1/todos (nil: none).
func listedAsk(t *testing.T, s *Service, id string) map[string]any {
	t.Helper()
	x, ok := listedTodos(t, s)[id]
	if !ok {
		t.Fatalf("to-do %s is not listed", id)
	}
	ask, _ := x["ask"].(map[string]any)
	if _, there := x["ask"]; there && ask == nil {
		t.Fatalf("to-do %s: ask %v", id, x["ask"])
	}
	for _, key := range []string{"question", "detail"} {
		if text, ok := ask[key].(string); ok {
			ask[key] = stripFixtureBrief(text)
		}
	}
	return ask
}
func decidePushes(t *testing.T, f *fakeHub) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, n := range f.pushed() {
		if n.Kind != "decide" {
			continue
		}
		raw, _ := json.Marshal(n)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		out = append(out, m)
	}
	return out
}

// viewRound is the time in the id of the ask to-do id's row lists with prefix: the round the replay answers.
func viewRound(t *testing.T, s *Service, id, prefix string) string {
	t.Helper()
	for _, ask := range rowAsks(t, s, id) {
		if round, ok := strings.CutPrefix(ask, prefix); ok {
			return round
		}
	}
	t.Fatalf("to-do %s lists no %s ask: %v", id, prefix, rowAsks(t, s, id))
	return ""
}

// answerTodoAsk posts body to the answer route of ask (one path segment, encoded) on to-do row's row.
func answerTodoAsk(s *Service, row, ask, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	path := "/api/v1/todos/" + url.PathEscape(row) + "/asks/" + url.PathEscape(ask) + "/answer"
	s.ServeHTTP(rec, httptest.NewRequest("POST", path, strings.NewReader(body)))
	return rec
}

// rowAsks are the ids of the asks to-do id's row lists in its view.
func rowAsks(t *testing.T, s *Service, id string) []string {
	t.Helper()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/todos/"+id, nil))
	var out struct{ Todo listedTodo }
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Todo.View == nil {
		t.Fatalf("GET /api/v1/todos/%s: %d %s", id, rec.Code, rec.Body)
	}
	var ids []string
	for _, a := range out.Todo.View.Asks {
		ids = append(ids, a.ID)
	}
	return ids
}

// slowAutoLink is the database with its automatic links held until release, so a test can act while one is on its
// way to the store.
type slowAutoLink struct {
	DB       *db.DB
	started  chan struct{}
	release  chan struct{}
	finished chan bool // whether the held link was inserted
}

func (s *slowAutoLink) AutoLinkUnlinkedTodoAgent(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, run *db.TodoRun) (bool, []string, error) {
	s.started <- struct{}{}
	select {
	case <-s.release:
	case <-ctx.Done():
		return false, nil, ctx.Err()
	}
	inserted, released, err := s.DB.AutoLinkUnlinkedTodoAgent(ctx, todoID, machineID, sessionID, title, cwd, agent, startError, source, via, linkedAt, run)
	s.finished <- inserted
	return inserted, released, err
}

const (
	batchPlansPieces = 300
	batchPlansPlain  = 600
	batchPlansClosed = 60
	batchPlansTotal  = 2*batchPlansPieces + batchPlansPlain // 300 roots, 300 pieces, 600 plain rows: 1200
)

type batchPlanCountKey struct{}

func withBatchPlanCount(ctx context.Context) context.Context {
	return context.WithValue(ctx, batchPlanCountKey{}, true)
}

func batchPlanCountEnabled(ctx context.Context) bool {
	enabled, _ := ctx.Value(batchPlanCountKey{}).(bool)
	return enabled
}

// countingBatchPlanStore counts the single-plan and batch reads of an in-memory plan store (planMemStore, the store a
// test's service uses), so a test can prove the list makes exactly one batch read and no single-plan reads.
type countingBatchPlanStore struct {
	planMemStore *planMemStore
	one          atomic.Int64
	batch        atomic.Int64
	batchIDs     atomic.Int64
	fail         atomic.Bool
}

func newCountingBatchPlanStore() *countingBatchPlanStore {
	c := &countingBatchPlanStore{planMemStore: &planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
	c.planMemStore.onTaskPlan = func(ctx context.Context) {
		if batchPlanCountEnabled(ctx) {
			c.one.Add(1)
		}
	}
	c.planMemStore.onTaskPlansByID = func(ctx context.Context, ids []string) error {
		if batchPlanCountEnabled(ctx) {
			c.batch.Add(1)
			c.batchIDs.Add(int64(len(ids)))
		}
		if c.fail.Load() {
			return errors.New("connection reset")
		}
		return nil
	}
	return c
}

func (c *countingBatchPlanStore) snapshot() (one, batch, ids int64) {
	return c.one.Load(), c.batch.Load(), c.batchIDs.Load()
}

func (c *countingBatchPlanStore) reset() {
	c.one.Store(0)
	c.batch.Store(0)
	c.batchIDs.Store(0)
}

// batchPlansService builds batchPlansTotal synthetic to-dos: batchPlansPieces request-gated pieces, each under its own
// RequireAcceptedAfter root and naming a distinct started plan, batchPlansPlain plain rows (the first batchPlansClosed
// closed), and one open decision ask. Every time is fixed, so the same build gives the same bytes on every read. With
// a nil store the plans live in the service's memory; otherwise they live in st.
func batchPlansService(tb testing.TB, st *countingBatchPlanStore) *Service {
	tb.Helper()
	f := newFakeHub().withMachine()
	var s *Service
	if st == nil {
		s = storelessService(tb, f)
	} else {
		s = newServiceOn(tb, f, st.planMemStore)
	}
	setSettings(tb, s, func(v *Settings) { v.Main = "conv1" })
	main := scopeSession("conv1", "Persona", "")
	main.Assistant = true
	f.setSessions("server", main)
	s.SessionsChanged(context.Background(), DeviceSessions{MachineID: "server", Sessions: []proto.Session{main}})
	// Neither store used here is a durable conversationSpaceStore, so SessionsChanged noted the spaces synchronously
	// (the "book alone" path): there is no writer goroutine and nothing to sleep-poll. A direct check keeps this
	// fixture off the waitFor helper, whose loop sleeps.
	if !s.listedSpacesWritten() {
		tb.Fatal("the in-memory store left listed spaces unwritten")
	}

	base := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	at := func(i int) time.Time { return base.Add(time.Duration(i) * time.Minute) }
	s.todos.mu.Lock()
	s.todos.todos = make(map[string]*Todo, batchPlansTotal)
	s.todos.activeBySession, s.todos.spacesByKey = map[[2]string]string{}, map[string]string{}
	s.todos.loaded = true
	for i := range batchPlansPieces {
		rootID := fmt.Sprintf("todo_root%06d", i)
		pieceID := fmt.Sprintf("todo_piece%06d", i)
		planID := fmt.Sprintf("plan_gate%06d", i)
		created := at(i)
		s.todos.todos[rootID] = &Todo{ID: rootID, Title: "Request root " + rootID, Origin: "conv1",
			CreatedAt: created, UpdatedAt: created, Spaces: []TodoSpace{}, RequireAcceptedAfter: true}
		pieceCreated := at(batchPlansPieces + i)
		s.todos.todos[pieceID] = &Todo{ID: pieceID, Title: "Gated piece " + pieceID, Origin: "conv1",
			CreatedAt: pieceCreated, UpdatedAt: pieceCreated, Spaces: []TodoSpace{}, PartOf: rootID, PlanID: planID}
		task := PlanTask{TodoID: pieceID, RequestGate: rootID, OwnerStarted: true}
		if st == nil {
			s.tasks.mu.Lock()
			if s.tasks.plans == nil {
				s.tasks.plans = map[string]*TaskPlan{}
			}
			s.tasks.plans[planID] = &TaskPlan{ID: planID, Conversation: "conv1", State: planStarted,
				Tasks: []PlanTask{task}, CreatedAt: pieceCreated, UpdatedAt: pieceCreated}
			s.tasks.mu.Unlock()
		} else {
			row := db.TaskPlanRow{ID: planID, Conversation: "conv1", State: planStarted,
				Tasks: marshalPlanTasks([]PlanTask{task}), CreatedAt: pieceCreated, UpdatedAt: pieceCreated}
			if err := st.planMemStore.CreateTaskPlan(context.Background(), row); err != nil {
				tb.Fatal(err)
			}
		}
	}
	for j := range batchPlansPlain {
		id := fmt.Sprintf("todo_plain%06d", j)
		created := at(2*batchPlansPieces + j)
		todo := &Todo{ID: id, Title: "Plain row " + id, Origin: "conv1",
			CreatedAt: created, UpdatedAt: created, Spaces: []TodoSpace{}}
		if j < batchPlansClosed {
			done := created.Add(30 * time.Minute)
			todo.DoneAt, todo.DoneBy, todo.UpdatedAt = &done, db.DoneByReview, done
		}
		s.todos.todos[id] = todo
	}
	// One open decision ask: a needs_user review on an open row, asked and not answered.
	askTodoID := fmt.Sprintf("todo_plain%06d", batchPlansPlain-1)
	askAt := at(2*batchPlansPieces + batchPlansPlain).Add(time.Minute)
	s.todos.todos[askTodoID].Supervision = &Supervision{State: reviewNeedsUser, UpdatedAt: askAt}
	s.todos.mu.Unlock()
	s.accept.mu.Lock()
	s.accept.loaded = true
	s.accept.asks = map[string]*acceptAsk{askTodoID: {
		Conclusion: true, Outcome: outcomeDecide, AskedAt: askAt, Reason: "Choose the rollout order", Recommend: "Use the first option",
	}}
	s.accept.mu.Unlock()
	return s
}

type todoReadScopeStore struct {
	Store    *repositorystore.Store
	mu       sync.Mutex
	full     int
	displays [][]string
	blockers [][]string
}

func (s *todoReadScopeStore) ListTodos(ctx context.Context) ([]db.TodoRow, error) {
	s.mu.Lock()
	s.full++
	s.mu.Unlock()
	return s.Store.ListTodos(ctx)
}

func (s *todoReadScopeStore) ListTodoStates(ctx context.Context, ids []string) (map[string]db.TodoStateRow, error) {
	s.mu.Lock()
	s.displays = append(s.displays, slices.Clone(ids))
	s.mu.Unlock()
	return s.Store.ListTodoStates(ctx, ids)
}

func (s *todoReadScopeStore) ListTodoReadinessBlockers(ctx context.Context, ids []string) ([]db.TodoBlockerRow, error) {
	s.mu.Lock()
	s.blockers = append(s.blockers, slices.Clone(ids))
	s.mu.Unlock()
	return s.Store.ListTodoReadinessBlockers(ctx, ids)
}

func storeTodoViewState(t *testing.T, st *db.DB, id string, next db.TodoStateRecord) {
	t.Helper()
	prior, err := st.ReadTodoState(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	next.ReopenEpoch, next.RunEpoch, next.RepoRevision = prior.State.ReopenEpoch, prior.State.RunEpoch, prior.State.RepoRevision
	if err := st.WriteTodoState(t.Context(), prior, next, db.TodoStateProjection{Todo: prior.Legacy}); err != nil {
		t.Fatal(err)
	}
}

func todoHandoffHTTPReq(t *testing.T, s *Service, method, path, body, role string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if role != "" {
		req.Header.Set(RoleHeader, role)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	return w
}

func setupHandoffFixture(t *testing.T, store Store, srcLauncher, srcAgent, srcPerm string, srcSess proto.Session) (*threadEnv, Todo, TaskBrief) {
	t.Helper()
	e := newThreadEnv(t, store)
	ctx := context.Background()
	e.f.mu.Lock()
	e.f.launcherList = []proto.Launcher{
		{Name: "claude", Agent: "claude"},
		{Name: "profiles-ag", Agent: "claude"},
		{Name: "codex", Agent: "codex"},
	}
	e.f.ownModels = true
	e.f.mu.Unlock()

	todo, err := e.s.createTaskTodo(ctx, "Fix auth token refresh race", "Investigate and fix the refresh race.", "m1", "", "")
	mustDo(t, err)
	brief, err := e.s.putTaskBrief(ctx, briefRecord{
		StartedBy: briefByOwner, Conversation: "m1", Goal: "Eliminate duplicate refresh calls under concurrent 401s",
		Request:  &BriefRequest{Text: "Fix the refresh race and add regression tests", At: time.Now().UTC()},
		DoneWhen: []string{"go test -race passes", "no duplicate refresh requests"}, OutOfBounds: []string{"Do not change wire schema"},
	}, todo.ID)
	mustDo(t, err)
	mustDo(t, e.s.linkTodoAgent(ctx, todo.ID, "box", srcSess.SessionID, todo.Title, "/code/app", srcAgent))
	if st := e.s.todoDB(); st != nil {
		_, err := st.InsertTodoDecision(ctx, db.TodoDecisionRow{
			ID: "dec_1", TodoID: todo.ID, Question: "How should refresh be serialized?", Choice: "Single-flight per token key",
			Reason: "Avoids lock contention across unrelated tokens", Source: db.DecisionCard, CreatedAt: time.Now().UTC(),
		})
		mustDo(t, err)
	}
	srcSess.MachineID = "box"
	srcSess.Cwd = "/code/app"
	srcSess.Agent = srcAgent
	srcSess.Launcher = srcLauncher
	srcSess.PermissionMode = srcPerm
	if srcSess.UpdatedAt.IsZero() {
		srcSess.UpdatedAt = time.Now().UTC()
	}
	e.sessions("box", srcSess)

	e.f.mu.Lock()
	e.f.nodes = map[string]nodeAnswer{
		DeviceSessionItems: func(_ string, _ json.RawMessage) (any, error) {
			return map[string]any{
				"items": []proto.Item{
					{Seq: 1, Role: "user", Kind: proto.KindText, Text: "Fix the refresh race in server/auth.go"},
					{Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Edit", ToolUseID: "t1",
						ToolInput: json.RawMessage(`{"file_path":"server/auth.go"}`)},
					{Seq: 3, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "t2",
						ToolInput: json.RawMessage(`{"command":"go test ./internal/auth"}`)},
					{Seq: 4, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t2", IsError: true,
						Text: "FAIL github.com/nwverse/persona/server/internal/auth\nexit code: 1"},
					{Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "Identified the race in refreshLocked; updating tests next."},
				},
				"has_more": false,
			}, nil
		},
		"git.review": func(_ string, _ json.RawMessage) (any, error) {
			return proto.GitReview{
				Root: "/code/app", Scope: proto.ReviewUncommitted,
				Base: proto.GitReviewBase{Hash: "1111222233334444", Short: "1111222", Subject: "base commit"},
				Head: &proto.GitReviewHead{Hash: "1111222233334444", Short: "1111222", Branch: "fix/auth-race"},
				Files: []proto.GitReviewFile{
					{Path: "server/auth.go", Status: "modified", Added: 18, Deleted: 4},
					{Path: ".env.local", Status: "modified", Refused: true},
				},
			}, nil
		},
	}
	e.f.mu.Unlock()
	return e, todoNow(e.s, todo.ID), brief
}

type failingHandoffStore struct {
	Store
	todoStore
	mu                 sync.Mutex
	rows               map[string]db.TodoContextHandoffRow
	byOp               map[string]string
	failUpdateDelivery error
	failLinkAgent      error
	linkAttempts       int
}

func newFailingHandoffStore(base Store, failUpdateDelivery, failLinkAgent error) *failingHandoffStore {
	if base == nil {
		base = &memStore{}
	}
	return &failingHandoffStore{
		Store: base, rows: map[string]db.TodoContextHandoffRow{}, byOp: map[string]string{}, failUpdateDelivery: failUpdateDelivery,
		failLinkAgent: failLinkAgent,
	}
}

func (f *failingHandoffStore) CreateTodoContextHandoff(_ context.Context, r db.TodoContextHandoffRow) (*db.TodoContextHandoffRow, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	opKey := r.TodoID + "|" + r.OperationID
	if id, exists := f.byOp[opKey]; exists {
		cp := f.rows[id]
		return &cp, false, nil
	}
	f.rows[r.ID] = r
	f.byOp[opKey] = r.ID
	cp := r
	return &cp, true, nil
}

func (f *failingHandoffStore) UpdateTodoContextHandoffDelivery(_ context.Context, id, targetMachine, targetSession, targetAgent, deliveryStatus, deliveryError string, at time.Time) (*db.TodoContextHandoffRow, error) {
	if f.failUpdateDelivery != nil {
		return nil, f.failUpdateDelivery
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.rows[id]
	if !ok {
		return nil, errors.New("not found")
	}
	if targetMachine != "" {
		r.TargetMachine = targetMachine
	}
	if targetSession != "" {
		r.TargetSession = targetSession
	}
	if targetAgent != "" {
		r.TargetAgent = targetAgent
	}
	r.DeliveryStatus = deliveryStatus
	r.DeliveryError = deliveryError
	r.UpdatedAt = at
	if deliveryStatus == handoffDeliveryAccepted && r.DeliveredAt == nil {
		r.DeliveredAt = &at
	}
	f.rows[id] = r
	cp := r
	return &cp, nil
}

func (f *failingHandoffStore) GetTodoContextHandoff(_ context.Context, id string) (*db.TodoContextHandoffRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.rows[id]; ok {
		cp := r
		return &cp, nil
	}
	return nil, nil
}

func (f *failingHandoffStore) GetTodoContextHandoffByOperation(_ context.Context, todoID, operationID string) (*db.TodoContextHandoffRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id, ok := f.byOp[todoID+"|"+operationID]; ok {
		cp := f.rows[id]
		return &cp, nil
	}
	return nil, nil
}

func (f *failingHandoffStore) ListTodoContextHandoffs(_ context.Context, todoID string) ([]db.TodoContextHandoffRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []db.TodoContextHandoffRow
	for _, r := range f.rows {
		if r.TodoID == todoID {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b db.TodoContextHandoffRow) int {
		if byTime := b.CreatedAt.Compare(a.CreatedAt); byTime != 0 {
			return byTime
		}
		return strings.Compare(b.ID, a.ID)
	})
	return out, nil
}

func (f *failingHandoffStore) ListTodoDecisions(_ context.Context, _ string, _ bool) ([]db.TodoDecisionRow, error) {
	return nil, nil
}

func (f *failingHandoffStore) LinkTodoAgentWithSource(_ context.Context, _, _, _, _, _, _, _, _, _ string, _ time.Time, _ ...*db.TodoRun) ([]string, error) {
	f.mu.Lock()
	f.linkAttempts++
	err := f.failLinkAgent
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return nil, nil
}

func setAllBatchSessions(f *fakeHub, todos []Todo, activeSession, status, text string) {
	sessions := make([]proto.Session, 0, len(todos))
	for _, td := range todos {
		if len(td.Agents) == 0 {
			continue
		}
		ag := td.Agents[0]
		sStatus, sState, lastText := proto.StatusIdle, proto.StateUnread, ""
		if ag.SessionID == activeSession {
			sStatus, lastText = status, text
			if status == proto.StatusWorking {
				sState = proto.StateWorking
			}
		}
		sessions = append(sessions, proto.Session{
			SessionID: ag.SessionID, MachineID: ag.MachineID, Cwd: ag.Cwd, Agent: "claude", Status: sStatus, State: sState,
			LastText: lastText, UpdatedAt: time.Now(),
		})
	}
	f.setSessions("box", sessions...)
}

func raiseDecision(t *testing.T, s *Service, f *fakeHub, todo Todo, allTodos []Todo, decision map[string]any) {
	t.Helper()
	ctx := context.Background()
	sid := todo.Agents[0].SessionID
	f.judge = `{"verdict":"done","reason":"Ready for a decision."}`
	setAllBatchSessions(f, allTodos, sid, proto.StatusWorking, "")
	s.taskWorking(ctx, "box", sid, startRow{})
	setAllBatchSessions(f, allTodos, sid, proto.StatusDone, "Ready for a decision.")
	s.taskTurnEnded(ctx, "box", sid)
	waitFor(t, "the review", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
	if _, err := reviewErr(s, todo.ID, decision); err != nil {
		t.Fatalf("reviewErr(%s): %v", todo.ID, err)
	}
	a, err := s.askRound(context.Background(), todo.ID, "")
	if err != nil || a == nil {
		t.Fatalf("expected pending decision on %s, got ask=%v err=%v", todo.ID, a, err)
	}
}

func todoDeliveryState(t *testing.T, s *Service, key todoruntime.Key) todoruntime.State {
	t.Helper()
	box, _ := s.todoOutbox()
	e, _, err := box.Lookup(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	return e.State()
}

func requireTodoDeliveryState(t *testing.T, s *Service, key todoruntime.Key, state todoruntime.State) todoruntime.Envelope {
	t.Helper()
	box, _ := s.todoOutbox()
	e, found, err := box.Lookup(t.Context(), key)
	if err != nil || !found || e.State() != state {
		t.Fatalf("delivery %v: found %t state %v, want %v, err %v", key, found, e.State(), state, err)
	}
	return e
}

func (e *todoEnv) todoAgentURL(title string) string {
	e.t.Helper()
	url := "/api/v1/todos/" + e.create(title).ID + "/agents/box/s1"
	e.must(http.MethodPut, url, "")
	return url
}

// recordedKBEvent is one event a test hub took: its name and its params as JSON.
type recordedKBEvent struct {
	name string
	raw  json.RawMessage
}

// todoEventHub is a hub that carries extensions: it takes the todo events.
type todoEventHub struct {
	Hub
	mu    sync.Mutex
	sent  []recordedKBEvent
	block chan struct{} // when set, the hub takes no event until it is closed
}

func (f *todoEventHub) TodoEvent(event string, params any) error {
	if f.block != nil {
		<-f.block
	}
	raw, _ := json.Marshal(params)
	f.mu.Lock()
	f.sent = append(f.sent, recordedKBEvent{event, raw})
	f.mu.Unlock()
	return nil
}

type todoEventEnv struct {
	*todoEnv
	hub   *todoEventHub
	clock *fakeClock
}

// newTodoEventEnv is the assistant on a hub that takes todo events, st its store (nil: in memory), and a clock that
// runs the one-second wait and the thread posts' waits only when advanced.
func newTodoEventEnv(t *testing.T, st Store, modulesOff ...string) *todoEventEnv {
	t.Helper()
	f := &todoEventHub{Hub: newFakeHub().withMachine()}
	opts := Options{Hub: f, Logf: testLogf(t), ModulesOff: modulesOff}
	if st != nil {
		opts.Store = func() Store { return st }
	}
	s := New(opts)
	clock := newFakeClock()
	clock.install(s)
	s.tevents.after = clock.After
	// Install before settings publish: a wall-clock callback left from setup can otherwise
	// re-arm the direction tree in the middle of a fake-clock scheduling assertion.
	s.directions.after, s.dtree.after = clock.After, clock.After
	s = withSettings(t, f.Hub.(*fakeHub), s)
	return &todoEventEnv{todoEnv: &todoEnv{t: t, s: s, f: f.Hub.(*fakeHub)}, hub: f, clock: clock}
}

// told waits for the queue to reach the hub and returns what it has been told since the last call.
func (e *todoEventEnv) told() []recordedKBEvent {
	e.t.Helper()
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until); time.Sleep(time.Millisecond) { // sleep-ok: poll interval of a deadline loop; moved unchanged from todo_events_test.go (#22546)
		q := &e.s.tevents
		q.qmu.Lock()
		idle := !q.running && len(q.pending) == 0
		q.qmu.Unlock()
		if idle {
			e.hub.mu.Lock()
			defer e.hub.mu.Unlock()
			out := e.hub.sent
			e.hub.sent = nil
			return out
		}
	}
	e.t.Fatal("the todo events did not settle")
	return nil
}

// settle lets the second after a change pass and returns what the extensions were told by it.
func (e *todoEventEnv) settle() []recordedKBEvent {
	e.t.Helper()
	e.clock.advance(todoChangedSettle)
	return e.told()
}

func changedOf(t *testing.T, ev recordedKBEvent) assistantwire.TodoChangedEvent {
	t.Helper()
	var c assistantwire.TodoChangedEvent
	if ev.name != assistantwire.EventTodoChanged || json.Unmarshal(ev.raw, &c) != nil {
		t.Fatalf("not a todo.changed: %s %s", ev.name, ev.raw)
	}
	return c
}

func todoEventStores(t *testing.T, body func(t *testing.T, e *todoEventEnv, database *db.DB)) {
	t.Run("memory", func(t *testing.T) { body(t, newTodoEventEnv(t, nil), nil) })
	t.Run("store", func(t *testing.T) {
		database := todoTestDB(t)
		body(t, newTodoEventEnv(t, database), database)
	})
}

func decisionOf(t *testing.T, ev recordedKBEvent) assistantwire.TodoDecisionEvent {
	t.Helper()
	var d assistantwire.TodoDecisionEvent
	if ev.name != assistantwire.EventTodoDecision || json.Unmarshal(ev.raw, &d) != nil {
		t.Fatalf("not a todo.decision: %s %s", ev.name, ev.raw)
	}
	return d
}

// doExt is an extension's request as the hub relays it: its role and which extension (the hub sets both, and it relays
// only the routes the extension's scopes open, extwire.RouteScopes).
func (e *todoEnv) doExt(ext, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set(RoleHeader, roleExtension)
	if ext != "" {
		r.Header.Set(ExtensionHeader, ext)
	}
	w := httptest.NewRecorder()
	e.s.ServeHTTP(w, r)
	return w
}

func externalRunBody(source string, id assistantwire.TodoExternalRunID, status assistantwire.TodoExternalRunStatus, at time.Time) string {
	raw, _ := json.Marshal(assistantwire.TodoExternalRun{
		Source: source, RunID: id, Status: status, Summary: "Release checks", UpdatedAt: at,
	})
	return string(raw)
}

const handoffCheck = "Verify the release candidate"

func handoffTestTodos(t *testing.T, store Store) (*Service, *fakeHub, Todo, Todo, Todo) {
	t.Helper()
	s, f := newQuietServiceOn(t, store)
	presenceTimes(t, 0, 0)
	ownerTurnTimes(t, 0, 0)
	ctx := context.Background()
	var runs []proto.Session
	add := func(title, sid string) Todo {
		task, err := s.createTodo(ctx, title, "", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		s.superviseTodo(ctx, task.ID, "conv1", []string{handoffCheck}, 120)
		if err = s.linkTodoAgent(ctx, task.ID, "box", sid, title, "/code/app", "codex"); err != nil {
			t.Fatal(err)
		}
		runs = append(runs, proto.Session{MachineID: "box", SessionID: sid, Status: proto.StatusIdle, State: proto.StateIdle,
			Agent: "codex", UpdatedAt: time.Now()})
		return todoNow(s, task.ID)
	}
	a, b, receiving := add("Candidate A", "origin-a"), add("Candidate B", "origin-b"), add("Release verification", "receiver")
	f.setSessions("box", runs...)
	f.mu.Lock()
	f.nodes = map[string]nodeAnswer{
		DeviceSessionSend: func(_ string, raw json.RawMessage) (any, error) {
			var params map[string]any
			if err := json.Unmarshal(raw, &params); err != nil {
				return nil, err
			}
			f.agentSent = append(f.agentSent, params)
			return map[string]bool{"ok": true, "queued": true}, nil
		},
	}
	f.mu.Unlock()
	return s, f, a, b, receiving
}

func sendHandoffTest(t *testing.T, s *Service, f *fakeHub, self, origin, receiving, head string) (map[string]string, error) {
	t.Helper()
	args, _ := json.Marshal(map[string]any{
		"machine": "box", "session_id": "receiver", "text": "Please run the release check.",
		"handoff": map[string]string{
			"todo_id": origin, "receiving_todo_id": receiving, "head": head, "check": handoffCheck, "until": "2h",
		},
	})
	_, err := s.runTool(context.Background(), "server", self, "agent_send", args)
	if err != nil {
		return nil, err
	}
	var receipt map[string]string
	for _, line := range strings.Split(strings.Join(sentToAgent(f), "\n"), "\n") {
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var fields map[string]string
		if json.Unmarshal([]byte(line), &fields) == nil && fields["todo_id"] == origin {
			// The latest request for this origin is the one its Agent just received.
			receipt = fields
		}
	}
	return receipt, nil
}

// heldRestartStore is an in-memory Store + todoStore so manager restarts can be exercised
// deterministically without Postgres while sharing todos, agents, decisions, and settings.
type heldRestartStore struct {
	*memStore
	todoStore
	mu        sync.Mutex
	todos     map[string]db.TodoRow
	agents    []db.TodoAgentRow
	decisions []db.TodoDecisionRow
}

func newHeldRestartStore() *heldRestartStore {
	return &heldRestartStore{
		memStore: &memStore{}, todos: map[string]db.TodoRow{},
	}
}

func (s *heldRestartStore) ListTodos(context.Context) ([]db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]db.TodoRow, 0, len(s.todos))
	for _, r := range s.todos {
		out = append(out, r)
	}
	return out, nil
}

func (s *heldRestartStore) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, nil
}

func (s *heldRestartStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.agents), nil
}

func (s *heldRestartStore) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return map[string]db.TodoThread{}, nil
}

func (s *heldRestartStore) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return map[string]db.TodoSource{}, nil
}

func (s *heldRestartStore) CreateTodo(_ context.Context, r db.TodoRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.todos[r.ID] = r
	return nil
}

func (s *heldRestartStore) EditTodo(_ context.Context, id string, edit db.TodoEdit, updatedAt time.Time) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.todos[id]
	if !ok {
		return nil, nil
	}
	if edit.Title != nil {
		r.Title = *edit.Title
	}
	if edit.Notes != nil {
		r.Notes = *edit.Notes
	}
	if edit.Done != nil {
		if *edit.Done {
			t := updatedAt
			r.DoneAt = &t
		} else {
			r.DoneAt = nil
		}
	}
	r.UpdatedAt = updatedAt
	s.todos[id] = r
	cp := r
	return &cp, nil
}

func (s *heldRestartStore) DeleteTodo(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.todos, id)
	s.agents = slices.DeleteFunc(s.agents, func(a db.TodoAgentRow) bool { return a.TodoID == id })
	return nil
}

func (s *heldRestartStore) LinkTodoAgentWithSource(_ context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, _ ...*db.TodoRun) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agents = append(s.agents, db.TodoAgentRow{
		TodoID: todoID, MachineID: machineID, SessionID: sessionID, LinkedAt: linkedAt, Title: title, Cwd: cwd, Agent: agent,
		StartError: startError, Source: source, Via: via,
	})
	return nil, nil
}

func (s *heldRestartStore) UpdateTodoAgentSnapshot(_ context.Context, machineID, sessionID, title, startError string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.agents {
		if s.agents[i].MachineID == machineID && s.agents[i].SessionID == sessionID {
			if title != "" {
				s.agents[i].Title = title
			}
			s.agents[i].StartError = startError
		}
	}
	return nil
}

func (s *heldRestartStore) InsertTodoDecision(_ context.Context, r db.TodoDecisionRow) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.decisions = append(s.decisions, r)
	return true, nil
}

func (s *heldRestartStore) ListTodoDecisions(_ context.Context, todoID string, _ bool) ([]db.TodoDecisionRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TodoDecisionRow
	for _, d := range s.decisions {
		if d.TodoID == todoID {
			out = append(out, d)
		}
	}
	return out, nil
}

// A to-do's pictures (#11084) use the existing image input ({id,mime,data}) and private media-read contract. The
// response carries metadata and a manager-relative URL, never the bytes or a machine-local path in every list row.
type todoImageView struct {
	ID     string `json:"id"`
	Mime   string `json:"mime"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	URL    string `json:"url"`
	Data   string `json:"data"`
	Path   string `json:"path"`
}

type todoWithImages struct {
	ID     string          `json:"id"`
	Title  string          `json:"title"`
	Notes  string          `json:"notes"`
	Images []todoImageView `json:"images"`
}

func todoImageInput(id, mime, data string) map[string]any {
	return map[string]any{"id": id, "mime": mime, "data": data}
}

func postTodoImages(t *testing.T, e *todoEnv, role, op string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/todos", bytes.NewReader(raw))
	if role != "" {
		r.Header.Set(RoleHeader, role)
	}
	if op != "" {
		r.Header.Set("X-Persona-Op-Id", op)
	}
	w := httptest.NewRecorder()
	e.s.ServeHTTP(w, r)
	return w
}

func decodeTodoWithImages(t *testing.T, raw []byte) todoWithImages {
	t.Helper()
	var out struct{ Todo todoWithImages }
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode to-do: %v: %s", err, raw)
	}
	return out.Todo
}

const importPath = "/api/v1/todos/import/reminders"

func importBatch(t *testing.T, e *todoEnv, body string) ImportResult {
	t.Helper()
	var res ImportResult
	if err := json.Unmarshal(e.must("POST", importPath, body).Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	return res
}

func todoTitled(e *todoEnv, title string) *Todo {
	for _, t := range e.s.todosOf(e.t.Context(), "") {
		if t.Title == title {
			return e.get(t.ID)
		}
	}
	return nil
}

// linkRoleTask is a supervised, merge-criterion task on a real Postgres store with the merged delivery gate.
func linkRoleTask(t *testing.T) (*Service, Todo, *fakeForge) {
	t.Helper()
	st := repositorystore.New(todoTestDB(t))
	s, _, todo := newSupervisedServiceOn(t, st)
	setDeliveryGate(t, s, deliveryGateMerged)
	forge := &fakeForge{} // nothing is merged or owned by default
	s.deploy.forge = forge
	s.deploy.hubBuild = func(context.Context) (string, string, error) { return "dev", "", nil }
	s.deploy.listPaths = []string{}
	return s, todo, forge
}

func linkRoles(t *testing.T, s *Service, todoID string) map[string]string {
	t.Helper()
	set, err := s.savedTodoRepositories(context.Background(), todoID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, row := range set.Repositories {
		for _, l := range row.Links {
			role := l.Role
			if role == "" {
				role = repository.LinkRoleDelivery
			}
			got[l.CanonicalURL] = role
		}
	}
	return got
}

func setTestTodoLinkRole(t *testing.T, s *Service, todoID, u, role string) {
	t.Helper()
	if _, err := s.store().(*repositorystore.Store).SetTodoRepositoryLinkRole(t.Context(), todoID, u, role); err != nil {
		t.Fatal(err)
	}
}

// outcomeEnv is an assistant with a knowledge base whose weather App project keeps its code in box:/code/weather, and a
// task (a todo from conversation conv1) whose agent box/s1 worked there and said reply last.
func outcomeEnv(t *testing.T, st Store, reply string) (*Service, *fakeHub, Todo) {
	t.Helper()
	return outcomeEnvWithLog(t, st, reply, testLogf(t))
}

func outcomeEnvWithLog(t *testing.T, st Store, reply string, logf func(string, ...any)) (*Service, *fakeHub, Todo) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.setSessions("box", proto.Session{SessionID: "s1", Title: "修登录", Cwd: "/code/weather/ios"})
	// The conversation that hands the task out, outside the health space: its outcome goes to a project (todo_scope.go).
	f.setSessions("server", proto.Session{SessionID: "conv1", Title: "Persona", Assistant: true})
	f.setItems(proto.Item{Kind: proto.KindText, Role: "assistant", Text: reply})
	if st == nil {
		st = &memStore{}
	}
	s := newKBServiceOnWithLog(t, f, st, logf)
	e := kbEng(t, s)
	if _, err := e.Apply(kb.KindProject, "天气 App", kb.Update{Dirs: []string{"box:/code/weather"}}); err != nil {
		t.Fatal(err)
	}
	p, _ := e.Store.Project("天气-app")
	p.OneLine = "天气 App 的 iOS 和安卓版"
	// Seed an owner-written legacy OneLine. Ordinary PutProject now preserves that field on existing projects.
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.Store.Path(kb.KindProject, p.Slug, "meta.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	todo, err := s.createTodo(ctx, "修 · 登录页横屏崩溃", "iPad 横屏时登录页崩溃，修好并补测试", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.linkTodoAgent(ctx, todo.ID, "box", "s1", "修登录", "/code/weather/ios", "claude"); err != nil {
		t.Fatal(err)
	}
	return s, f, todoNow(s, todo.ID)
}

const outcomeReply = "修好了：登录页在横屏时用了固定宽度。PR https://github.com/o/weather/pull/12 已合并。注意 iPad 模拟器要用原版的，瘦身的复现不了。"

// todoPageRows is a paginated answer decoded back into rows for assertions: the wire type keeps the rows as the
// json.RawMessage the handler already encoded, and decoding them here keeps these assertions on the row values.
type todoPageRows struct {
	Todos          []listedTodo                      `json:"todos"`
	Counts         assistantwire.TodoCounts          `json:"counts"`
	SharedBlockers []assistantwire.TodoSharedBlocker `json:"shared_blockers,omitempty"`
	assistantwire.TodoPageMetadata
}

// todoPageGet is GET /api/v1/todos with query, failing unless it answers 200.
func todoPageGet(t *testing.T, s *Service, query string) (todoPageRows, []byte) {
	t.Helper()
	w := serve(s, "GET", "/api/v1/todos"+query, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos%s: %d %s", query, w.Code, w.Body)
	}
	var p todoPageRows
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
		t.Fatalf("GET /api/v1/todos%s: %v", query, err)
	}
	return p, w.Body.Bytes()
}

func dbTodoDoneEdit(done bool) db.TodoEdit {
	return db.TodoEdit{Done: &done}
}

func pendingParentCloseout(s *Service, parentID string) (superviseSignal, bool) {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	g, ok := b.pending[(superviseSignal{Todo: parentID, Kind: sigParentCloseout}).id()]
	return g, ok
}

func pieceTool(t *testing.T, s *Service, self, name string, args map[string]any) string {
	t.Helper()
	out, err := runJSON(t, s, self, name, args)
	if err != nil {
		t.Fatalf("%s %v: %v", name, args, err)
	}
	return out
}

// projectEnv is todoEnv with a knowledge base that has two long-term projects, 社群运营 and 诊断能力, and a third one
// merged into the first.
func projectEnv(t *testing.T, database *db.DB) *todoEnv {
	t.Helper()
	f := newFakeHub().withMachine()
	var s *Service
	if database == nil {
		s = newKBService(t, f)
	} else {
		s = newKBServiceOn(t, f, database)
	}
	e := kbEng(t, s)
	for _, name := range []string{"社群运营", "诊断能力", "社区运营"} {
		if _, err := e.Apply(kb.KindProject, name, kb.Update{Name: name, Kind: "long"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.Apply(kb.KindProject, "社区运营", kb.Update{MergeInto: "社群运营"}); err != nil {
		t.Fatal(err)
	}
	return &todoEnv{t: t, s: s, f: f}
}

// projectStores runs body on projectEnv in memory and, when there is a test database, on it.
func projectStores(t *testing.T, body func(t *testing.T, e *todoEnv)) {
	t.Run("memory", func(t *testing.T) { body(t, projectEnv(t, nil)) })
	t.Run("store", func(t *testing.T) { body(t, projectEnv(t, todoTestDB(t))) })
}

func todoDoneEdit(done bool) db.TodoEdit {
	return db.TodoEdit{Done: &done}
}

const artifactPR = "https://github.com/example/project/pull/7"

func artifactTask(t *testing.T, s *Service, f *fakeHub) Todo {
	t.Helper()
	todo := agentTask(t, s, f)
	a := todo.Agents[0]
	s.workStarted(t.Context(), a.MachineID, a.SessionID, a.LinkedAt)
	return todo
}

func artifactTurnAt(todo Todo) time.Time {
	at := todo.Agents[0].LinkedAt
	for _, agent := range todo.Agents {
		if agent.LinkedAt.After(at) {
			at = agent.LinkedAt
		}
	}
	return at.Add(time.Second)
}

func artifactReportProof(f *fakeHub, todo Todo, text string, urls ...string) proto.Item {
	reply := proto.Item{Role: "assistant", Kind: proto.KindText, Text: text, TS: artifactTurnAt(todo)}
	f.setItems(append(artifactCreationItems(todo, urls...), reply)...)
	return reply
}

func artifactCreationItems(todo Todo, urls ...string) []proto.Item {
	items := []proto.Item{}
	at := artifactTurnAt(todo).Add(-time.Second)
	for i, url := range urls {
		items = append(items, proto.Item{ID: fmt.Sprint("created-", i), Role: "user", Kind: proto.KindToolResult,
			TS: at.Add(time.Millisecond), Outcome: &proto.ToolOutcome{
				Status: proto.OutcomeOK, Git: &proto.OutcomeGit{PR: &proto.OutcomePR{URL: url, Action: "created"}}}})
	}
	items = append(items, proto.Item{Kind: proto.KindNotice, TS: artifactTurnAt(todo)})
	return items
}

func artifactWork(todo Todo) db.SessionWork {
	a := todo.Agents[0]
	return db.SessionWork{MachineID: a.MachineID, SessionID: a.SessionID, TurnAt: artifactTurnAt(todo),
		Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, By: "rule",
			Artifacts: []proto.WorkArtifact{{Kind: "pr", Ref: artifactPR + "#issuecomment-1"},
				{Kind: "pr", Ref: "https://github.com/example/project/pull/8"}}}}
}

func savedArtifactURLs(t *testing.T, st todoRepositoryStore, id string) (repository.TaskSet, []string) {
	t.Helper()
	set, err := st.TodoRepositories(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	urls := []string{}
	for _, row := range set.Repositories {
		for _, link := range row.Links {
			urls = append(urls, link.CanonicalURL)
		}
	}
	slices.Sort(urls)
	return set, urls
}

func artifactNodeProof(f *fakeHub, url, author, viewer, branch, head, oid, localOID string) {
	f.answerNode("git.pr", func(_ string, args json.RawMessage) (any, error) {
		var in struct {
			Cwd       string `json:"cwd"`
			Ownership bool   `json:"ownership"`
		}
		if json.Unmarshal(args, &in) != nil || in.Cwd == "" || !in.Ownership {
			return nil, errors.New("ownership must use the actual session checkout")
		}
		return map[string]any{"branch": branch, "head_oid": localOID, "viewer": viewer,
			"pr": map[string]string{"url": url, "author": author, "head": head, "head_oid": oid}}, nil
	})
}

const (
	scopeAsk    = "Did the new dose help you sleep?"
	scopeAnswer = "Yes, much better"
	scopeReport = "Plotted the blood pressure readings against the new dose"
	scopeReply  = "Your resting heart rate dropped to 48 after the new dose"
	scopeTold   = "Resting heart rate was 48 all week"
)

// scopeSession is a session of the owner's, idle.
func scopeSession(id, title, cwd string) proto.Session {
	c := proto.Session{SessionID: id, Title: title, Cwd: cwd, Status: proto.StatusIdle, State: proto.StateIdle}
	if identity.InHealthSpace(cwd) {
		c.Space = SpaceHealth
	}
	return c
}

// scopeListed are the sessions server lists: the main conversation conv1, a health conversation h0, a health run h1
// whose last reply is scopeReply, a health run h3 in the Journal workspace and a run s1 outside the space.
func scopeListed() []proto.Session {
	health := identity.HealthDir("/home/owner")
	main, h0 := scopeSession("conv1", "Persona", ""), scopeSession("h0", "Health", health)
	main.Assistant, h0.Assistant = true, true
	h1, journal := scopeSession("h1", "Sleep log", health), scopeSession("h3", "Journal notes", health)
	h1.LastText, journal.SpaceName = scopeReply, "Journal"
	return []proto.Session{main, h0, h1, journal, scopeSession("s1", "Paperwork", "/home/owner/forms")}
}

// noneOf fails when body carries any of words.
func noneOf(t *testing.T, what string, body []byte, words ...string) {
	t.Helper()
	for _, w := range words {
		if bytes.Contains(body, []byte(w)) {
			t.Errorf("%s carries %q: %s", what, w, body)
		}
	}
}

// seedTodos puts todos in the store before the assistant reads it.
func seedTodos(t *testing.T, database *db.DB, rows ...db.TodoRow) {
	t.Helper()
	now := time.Now().UTC()
	for _, r := range rows {
		if r.CreatedAt.IsZero() {
			r.CreatedAt, r.UpdatedAt = now, now
		}
		if err := database.CreateTodo(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
}

// newTodo makes a todo through the API, its id.
func (e *todoEnv) newTodo(title string) string {
	return e.create(title).ID
}

// todoTool runs one of the todo tools from conversation conv1.
func (e *todoEnv) tool(name string, args map[string]any) (string, error) {
	e.t.Helper()
	return runJSON(e.t, e.s, "conv1", name, args)
}

// todoByID is the todo as the apps read it now.
func (e *todoEnv) todo(id string) (Todo, bool) {
	e.t.Helper()
	if row := e.get(id); row != nil {
		return *row, true
	}
	return Todo{}, false
}

func topologyPostgres(t *testing.T) (*todoEnv, *repositorystore.Store) {
	t.Helper()
	st := repositorystore.New(todoTestDB(t))
	e := newTodoEnv(t, st)
	return e, st
}

func rejectTopologyWrite(t *testing.T, st *repositorystore.Store, table, name, check string) func() {
	t.Helper()
	exec := func(sql string) {
		if err := st.Transaction(context.Background(), func(tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), sql)
			return err
		}); err != nil {
			t.Error(err)
		}
	}
	exec("ALTER TABLE " + table + " ADD CONSTRAINT " + name + " CHECK (" + check + ")")
	drop := func() { exec("ALTER TABLE " + table + " DROP CONSTRAINT IF EXISTS " + name) }
	t.Cleanup(drop)
	return drop
}

func lookupOf(list []proto.Session) triageLookup {
	return func(machine, session string) (proto.Session, bool) {
		i := slices.IndexFunc(list, func(s proto.Session) bool { return s.MachineID == machine && s.SessionID == session })
		if i < 0 {
			return proto.Session{}, false
		}
		return list[i], true
	}
}

// todoViewClock puts the views' clock, the pushes' settle and the direction tree on one fake clock, now.
func todoViewClock(e *todoEnv) *fakeClock {
	c := &fakeClock{now: time.Now()}
	e.s.tview.now, e.s.tview.after = c.Now, c.After
	e.s.tpush.SetAfter(c.After)
	e.s.dtree.after = c.After
	return c
}

// manyTodos is a manager holding n finished supervised tasks from the main conversation, each on a brief of its own,
// except that every fourth one took over the one before it (two to-dos on one brief, a lineage of two steps). All its
// times are fixed: the same n gives the same list, byte for byte.
func manyTodos(n int) *Service { return manyTodosOn(n, Options{Hub: newFakeHub()}) }

// manyTodosOn is manyTodos on a manager made with o (a fleet, a store), its log quiet.
func manyTodosOn(n int, o Options) *Service {
	o.Logf = func(string, ...any) {}
	s := New(o)
	base := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	b := &s.todos
	b.mu.Lock()
	b.todos = make(map[string]*Todo, n)
	b.activeBySession, b.spacesByKey = map[[2]string]string{}, map[string]string{}
	b.loaded = true
	tb := &s.tbriefs
	tb.mu.Lock()
	tb.init()
	brief := ""
	for i := range n {
		id := fmt.Sprintf("todo_bench%06d", i)
		at := base.Add(time.Duration(i) * time.Minute)
		done := at.Add(40 * time.Minute)
		b.todos[id] = &Todo{ID: id, Title: fmt.Sprintf("fix the login crash %d", i), Notes: "the login page crashes in landscape",
			CreatedAt: at, UpdatedAt: done, DoneAt: &done, Origin: "conv1", DoneBy: "review", DoneReason: "merged and covered by a UI test",
			Spaces: []TodoSpace{}, Stage: "merge", PRURL: fmt.Sprintf("https://github.com/o/r/pull/%d", i), StageKind: "code",
			Agents: []TodoAgent{{MachineID: "box", SessionID: fmt.Sprintf("s%06d", i), LinkedAt: at, Title: "fix the login crash",
				Cwd: "/code/app", Agent: "claude", Source: "plan"}},
			Check: &TodoCheck{Verdict: "done", Reason: "PR merged, test added", At: done, WorkSince: at},
			Supervision: &Supervision{Supervisor: "conv1", DoneWhen: []string{"PR merged to main", "a test covers landscape"},
				ExpectMinutes: 30, State: reviewAccepted, UpdatedAt: done, Reviews: []TaskReview{{At: done, Verdict: reviewAccepted,
					Note: "merged and covered by a UI test", Checks: []ReviewCheck{{Criterion: "PR merged to main", Met: true,
						Evidence: "merged at 3f2c1ab"}, {Criterion: "a test covers landscape", Met: true, Evidence: "LoginLandscapeUITests"}}}}}}
		link := taskBriefLink{At: at}
		if i%4 == 3 {
			link.Brief, link.Continues, link.Reason = brief, fmt.Sprintf("todo_bench%06d", i-1), "the first agent stopped"
		} else {
			brief = fmt.Sprintf("brief_bench%06d", i)
			link.Brief = brief
			req := &BriefRequest{Text: "the login page crashes in landscape on the iPad, please fix it and add a test", At: at}
			tb.briefs[brief] = &taskBrief{rec: briefRecord{ID: brief, CreatedAt: at, StartedBy: briefByOwner, Conversation: "conv1",
				Request: req, Goal: "the login page no longer crashes in landscape",
				DoneWhen: []string{"PR merged to main", "a test covers landscape"}, ExpectMinutes: 30}}
		}
		tb.links[id] = link
	}
	tb.mu.Unlock()
	b.mu.Unlock()
	return s
}

func mustCreateTodo(t testing.TB, ctx context.Context, s *Service, title, notes string) Todo {
	t.Helper()
	todo, err := s.createTodo(ctx, title, notes, "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	return todo
}

func mustAddTodoBlocker(t testing.TB, ctx context.Context, s *Service, todoID, kind, targetRef, condition string) *db.TodoBlockerRow {
	t.Helper()
	row, err := s.AddTodoBlocker(ctx, todoID, kind, targetRef, condition)
	if err != nil || row == nil {
		t.Fatalf("add blocker for %s: row=%+v err=%v", todoID, row, err)
	}
	return row
}

type blockerUpsertTestStore interface {
	UpsertTodoBlocker(context.Context, db.TodoBlockerRow) (*db.TodoBlockerRow, error)
}

func mustUpsertTodoBlocker(t testing.TB, ctx context.Context, st blockerUpsertTestStore, row db.TodoBlockerRow) {
	t.Helper()
	if _, err := st.UpsertTodoBlocker(ctx, row); err != nil {
		t.Fatal(err)
	}
}

// todoTestDB is a clean database for the tests that need Postgres; they skip without one.
func todoTestDB(t testing.TB) *db.DB {
	t.Helper()
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set (scripts/test/test-server.sh runs this on the hub machine)")
	}
	database, err := db.Open(context.Background(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	database.UseTodoState(statestore.Machine{})
	if err := database.TruncateForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	limitTestPool(t, database)
	return database
}

// todoEnv is the assistant on a fake hub, with st as its store (nil: in memory).
type todoEnv struct {
	t *testing.T
	s *Service
	f *fakeHub
}

func newTodoEnv(t *testing.T, st Store) *todoEnv {
	t.Helper()
	f := newFakeHub().withMachine()
	s := newStorelessService(t, f)
	if st != nil {
		s = newServiceOn(t, f, st)
	}
	return &todoEnv{t: t, s: s, f: f}
}

// todoStores runs body in memory and, when there is a test database, on it.
func todoStores(t *testing.T, body func(t *testing.T, e *todoEnv, database *db.DB)) {
	t.Run("memory", func(t *testing.T) { body(t, newTodoEnv(t, nil), nil) })
	t.Run("store", func(t *testing.T) {
		database := todoTestDB(t)
		body(t, newTodoEnv(t, database), database)
	})
}

// do is an app's request as the hub relays it, from a device with role ("" a full one).
func (e *todoEnv) doAs(role, method, path, body string) *httptest.ResponseRecorder {
	return e.doAsContext(context.Background(), role, method, path, body)
}

func (e *todoEnv) doAsContext(ctx context.Context, role, method, path, body string) *httptest.ResponseRecorder {
	r := asApp(httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body)))
	if role != "" {
		r.Header.Set(RoleHeader, role)
	}
	w := httptest.NewRecorder()
	e.s.ServeHTTP(w, r)
	return w
}

// asApp is r as the apps send it: they clip the feed themselves, so a read without since is a full one (#23048).
func asApp(r *http.Request) *http.Request {
	r.Header.Set(feedwindow.Header, feedwindow.Feature)
	return r
}

func (e *todoEnv) do(method, path, body string) *httptest.ResponseRecorder {
	return e.doAs("", method, path, body)
}

// must is do, failing the test on anything but 200.
func (e *todoEnv) must(method, path, body string) *httptest.ResponseRecorder {
	e.t.Helper()
	w := e.do(method, path, body)
	if w.Code != http.StatusOK {
		e.t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
	}
	return w
}

// linkUnlisted links run mid/sid, which its computer does not list, to to-do id as PUT …/agents/{mid}/{sid} does,
// without the route's check: the route refuses such a run on a computer that is on (#27110), but a to-do still holds
// one linked while its computer was off, or one its computer stopped listing after the link.
func (e *todoEnv) linkUnlisted(id, mid, sid string) {
	e.t.Helper()
	ctx := context.Background()
	if err := e.s.linkTodoAgent(ctx, id, mid, sid, "", "", ""); err != nil {
		e.t.Fatalf("link %s/%s to %s: %v", mid, sid, id, err)
	}
	e.s.superviseLinkedTodo(ctx, id)
}

// create makes a todo by hand.
func (e *todoEnv) create(title string) Todo {
	e.t.Helper()
	var res struct{ Todo Todo }
	_ = json.Unmarshal(e.must("POST", "/api/v1/todos", `{"title":"`+title+`"}`).Body.Bytes(), &res)
	return res.Todo
}

// list is GET /api/v1/todos.
func (e *todoEnv) list() []Todo {
	e.t.Helper()
	var res struct{ Todos []Todo }
	_ = json.Unmarshal(e.must("GET", "/api/v1/todos", "").Body.Bytes(), &res)
	return res.Todos
}

// get is todo id as the apps get it (nil when it is not listed).
func (e *todoEnv) get(id string) *Todo {
	for _, t := range e.list() {
		if t.ID == id {
			return &t
		}
	}
	return nil
}

// sessions is machine's node sending its list (sessions.changed).
func (e *todoEnv) sessions(machine string, list ...proto.Session) {
	copied := make([]proto.Session, len(list))
	for i, s := range list {
		s.MachineID = machine
		copied[i] = s
	}
	e.f.setSessions(machine, copied...)
	e.s.SessionsChanged(context.Background(), DeviceSessions{MachineID: machine, Sessions: copied})
	// The conversations' spaces it noted are in the store (conversation_space.go), as a while after a list.
	waitFor(e.t, "the listed conversations' spaces written", e.s.listedSpacesWritten)
}

// todoOf is the todo the agent works for, as the hub is told (the report: what its session list shows); "" for none.
func (e *todoEnv) todoOf(machine, sid string) string {
	for _, l := range e.s.todoReport(context.Background()).Links {
		if l.MachineID == machine && l.SessionID == sid {
			return l.TodoID
		}
	}
	return ""
}

// reload reads the todos from the store again (a restart).
func reloadTodos(t *testing.T, s *Service) {
	t.Helper()
	s.todos.mu.Lock()
	s.todos.loaded = false
	s.todos.mu.Unlock()
	if err := s.ensureTodosLoaded(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func agentOf(t Todo, sid string) *TodoAgent {
	for i := range t.Agents {
		if t.Agents[i].SessionID == sid {
			return &t.Agents[i]
		}
	}
	return nil
}

// limitTestPool caps database's pool at PERSONA_TEST_DB_MAX_CONNS connections when it is set (#18578): with 1, any
// path that holds a transaction across a node call or re-enters the store fails at once instead of only under load.
func limitTestPool(t testing.TB, database *db.DB) {
	t.Helper()
	raw := os.Getenv("PERSONA_TEST_DB_MAX_CONNS")
	if raw == "" {
		return
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		t.Fatalf("PERSONA_TEST_DB_MAX_CONNS=%q", raw)
	}
	if err := database.LimitPoolForTest(context.Background(), int32(n)); err != nil {
		t.Fatal(err)
	}
}

func putAssistantSettingsReq(s *Service, body string, withTarget bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if withTarget {
		r.Header.Set(assistantwire.ManagerHeader, s.managerIdentity())
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func waitForCondition(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	if cond() {
		return
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", desc)
		case <-ticker.C:
			if cond() {
				return
			}
		}
	}
}

// memBlockerStore embeds memStore and implements todoBlockerStore in memory so unit tests
// can exercise persistence and Service restarts cleanly without external dependencies.
type memBlockerStore struct {
	memStore
	bmu             sync.Mutex
	blockers        map[string]db.TodoBlockerRow
	listActiveCalls atomic.Int64 // ListTodoReadinessBlockers calls
}

func newMemBlockerStore() *memBlockerStore {
	return &memBlockerStore{
		blockers: make(map[string]db.TodoBlockerRow),
	}
}

func (m *memBlockerStore) UpsertTodoBlocker(_ context.Context, r db.TodoBlockerRow) (*db.TodoBlockerRow, error) {
	m.bmu.Lock()
	defer m.bmu.Unlock()
	return m.putBlockerLocked(r), nil
}

func (m *memBlockerStore) Blockers(ctx context.Context, id string) ([]db.TodoBlockerRow, error) {
	return m.ListTodoBlockersByTodo(ctx, id)
}

func (m *memBlockerStore) Bind(_ context.Context, r db.TodoBlockerRow) (*db.TodoBlockerRow, error) {
	m.bmu.Lock()
	defer m.bmu.Unlock()
	for _, saved := range m.blockers {
		if saved.TodoID == r.TodoID && saved.Kind == r.Kind && saved.State != db.TodoBlockerStateCancelled &&
			topology.SameTarget(r.Kind, saved.TargetRef, r.TargetRef) {
			saved.LegacyAfter = saved.LegacyAfter || r.LegacyAfter
			return m.putBlockerLocked(saved), nil
		}
	}
	return m.putBlockerLocked(r), nil
}

func (m *memBlockerStore) Remove(ctx context.Context, edge db.TodoBlockerRow, _ bool) (*db.TodoBlockerRow, error) {
	if edge.State == db.TodoBlockerStateSatisfied {
		m.bmu.Lock()
		delete(m.blockers, edge.ID)
		m.bmu.Unlock()
		return nil, nil
	}
	return m.CancelTodoBlocker(ctx, edge.ID, time.Now())
}

func (m *memBlockerStore) Observe(ctx context.Context, edge db.TodoBlockerRow, at time.Time, _ *db.TodoRow) (*db.TodoBlockerRow, error) {
	if at.Before(edge.CreatedAt) {
		return nil, nil
	}
	return m.ResolveTodoBlocker(ctx, edge.ID, at)
}

func (m *memBlockerStore) putBlockerLocked(r db.TodoBlockerRow) *db.TodoBlockerRow {
	if r.ConditionJSON == "" {
		r.ConditionJSON = "{}"
	}
	if r.State == "" {
		r.State = db.TodoBlockerStateActive
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now().UTC()
	}
	if r.UpdatedAt.IsZero() {
		r.UpdatedAt = r.CreatedAt
	}
	if r.EdgeEpoch == 0 {
		r.EdgeEpoch = 1
	}
	m.blockers[r.ID] = r
	return &r
}

func (m *memBlockerStore) listFiltered(keep func(db.TodoBlockerRow) bool) []db.TodoBlockerRow {
	m.bmu.Lock()
	defer m.bmu.Unlock()
	var out []db.TodoBlockerRow
	for _, r := range m.blockers {
		if keep(r) {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b db.TodoBlockerRow) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
}

func (m *memBlockerStore) ListActiveTodoBlockers(_ context.Context) ([]db.TodoBlockerRow, error) {
	return m.listFiltered(func(r db.TodoBlockerRow) bool { return r.State == db.TodoBlockerStateActive }), nil
}

func (m *memBlockerStore) ListTodoReadinessBlockers(_ context.Context, todoIDs []string) ([]db.TodoBlockerRow, error) {
	m.listActiveCalls.Add(1)
	return m.listFiltered(func(r db.TodoBlockerRow) bool {
		return slices.Contains(todoIDs, r.TodoID)
	}), nil
}

func (m *memBlockerStore) ListTodoBlockersByTodo(_ context.Context, todoID string) ([]db.TodoBlockerRow, error) {
	return m.listFiltered(func(r db.TodoBlockerRow) bool { return r.TodoID == todoID }), nil
}

func (m *memBlockerStore) ListActiveTodoBlockersByTarget(_ context.Context, targetRef string) ([]db.TodoBlockerRow, error) {
	want := strings.TrimSpace(targetRef)
	return m.listFiltered(func(r db.TodoBlockerRow) bool {
		return r.State == db.TodoBlockerStateActive && strings.EqualFold(r.TargetRef, want)
	}), nil
}

func (m *memBlockerStore) ResolveTodoBlocker(_ context.Context, id string, at time.Time) (*db.TodoBlockerRow, error) {
	m.bmu.Lock()
	defer m.bmu.Unlock()
	r, ok := m.blockers[id]
	if !ok || r.State != db.TodoBlockerStateActive {
		return nil, nil
	}
	r.State = db.TodoBlockerStateSatisfied
	r.ObservedAt = &at
	r.UpdatedAt = at
	if r.ResolvedAt == nil {
		t := at
		r.ResolvedAt = &t
	}
	m.blockers[id] = r
	cp := r
	return &cp, nil
}

func (m *memBlockerStore) CancelTodoBlocker(_ context.Context, id string, at time.Time) (*db.TodoBlockerRow, error) {
	m.bmu.Lock()
	defer m.bmu.Unlock()
	r, ok := m.blockers[id]
	if !ok || r.State != db.TodoBlockerStateActive {
		return nil, nil
	}
	r.State = db.TodoBlockerStateCancelled
	r.UpdatedAt = at
	if r.ResolvedAt == nil {
		t := at
		r.ResolvedAt = &t
	}
	m.blockers[id] = r
	cp := r
	return &cp, nil
}

func (m *memBlockerStore) IncrementTodoBlockerAttempts(_ context.Context, id string, at time.Time) (*db.TodoBlockerRow, error) {
	m.bmu.Lock()
	defer m.bmu.Unlock()
	r, ok := m.blockers[id]
	if !ok || r.State != db.TodoBlockerStateActive {
		return nil, nil
	}
	r.Attempts++
	r.UpdatedAt = at
	m.blockers[id] = r
	cp := r
	return &cp, nil
}

func newMergeTrainTask(t *testing.T, s *Service, title, prURL string) Todo {
	t.Helper()
	ctx := context.Background()
	task, err := s.createTodo(ctx, title, "Track merge train PR status.", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	s.superviseTodo(ctx, task.ID, "conv1", []string{"The PR is merged."}, 0)
	s.setTaskStage(ctx, task.ID, "review", prURL)
	return todoNow(s, task.ID)
}

func observeMergeTrainPR(t *testing.T, s *Service, task Todo, status TodoPRStatus) {
	t.Helper()
	if status.URL == "" {
		status.URL = task.PRURL
	}
	if status.CheckedAt.IsZero() {
		status.CheckedAt = time.Now()
	}
	if err := s.applyPRStatus(t.Context(), task, status); err != nil {
		t.Fatal(err)
	}
}

func intPtr(v int) *int { return &v }

func waitForTodoRelayDrain(t testing.TB, s *Service) {
	t.Helper()
	waitFor(t, "in-flight to-do relay", func() bool {
		r := &s.relays
		r.mu.Lock()
		defer r.mu.Unlock()
		for to := range r.draining {
			if q := r.st.Queue[to]; len(q) > 0 && q[0].TodoDeliveryID != "" {
				return false
			}
		}
		return true
	})
}

// trackConversationsService is an assistant on the server with two space tracks, qa-plain (no categories) and
// qa-finance (finance by default), on a store that keeps information categories and extension trust. qa-plain has
// three open conversations and an archived one; qa-finance one; the main space one.
func trackConversationsService(t *testing.T) (*Service, *trustMemStore) {
	t.Helper()
	f := healthHub()
	f.devices[0].Online = true
	plain := func(sid string, hours int, last string) proto.Session {
		return proto.Session{MachineID: "server", SessionID: sid, Cwd: "/home/me/.persona/tracks/qa-plain", Assistant: true,
			Space: "qa-plain", Title: "Plain " + sid, LastText: last, UpdatedAt: convDay.Add(time.Duration(hours) * time.Hour)}
	}
	old := plain("plain-03-0000", 9, "archived")
	old.Archived = true
	f.sessions["server"] = []proto.Session{
		{MachineID: "server", SessionID: "main-0000-0000", Cwd: "/home/me/.persona/assistant", Assistant: true, Title: "Persona",
			UpdatedAt: convDay.Add(8 * time.Hour)},
		plain("plain-00-0000", 1, "oldest"),
		plain("plain-01-0000", 5, strings.Repeat("é", 250)),
		plain("plain-02-0000", 3, "middle"),
		old,
		{MachineID: "server", SessionID: "fin-00-0000", Cwd: "/home/me/.persona/tracks/qa-finance", Assistant: true,
			Space: "qa-finance", Title: "Budget", LastText: "bills", UpdatedAt: convDay.Add(2 * time.Hour)},
	}
	st := &trustMemStore{infoCategoryMemStore: &infoCategoryMemStore{trackRegistryStore: &trackRegistryStore{memStore: &memStore{}, rows: []db.Track{
		{Slug: "qa-plain", Kind: trackKindSpace, Title: "QA plain", Template: trackTemplateSpace, Revision: 1},
		{Slug: "qa-finance", Kind: trackKindSpace, Title: "QA finance", Template: trackTemplateSpace, DefaultCategories: []string{categoryFinance}, Revision: 1},
		{Slug: "qa-health-like", Kind: trackKindSpace, Title: "QA health-like", Template: trackTemplateHealth, Revision: 1},
	}}}}
	s := newServiceOn(t, f, st)
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "server", "main-0000-0000" })
	return s, st
}

// serveExtension is a request an extension's token sent, as the hub relays it.
func serveExtension(s *Service, ext, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Header.Set(RoleHeader, roleExtension)
	r.Header.Set(ExtensionHeader, ext)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

// trackKindMemStore is a trackRegistryStore that also keeps the user's kinds and takes registry writes.
type trackKindMemStore struct {
	*trackRegistryStore
	kmu   sync.Mutex
	kinds []db.TrackKind
}

func (st *trackKindMemStore) TrackKinds(context.Context) ([]db.TrackKind, error) {
	st.kmu.Lock()
	defer st.kmu.Unlock()
	return slices.Clone(st.kinds), nil
}

func (st *trackKindMemStore) InsertTrack(_ context.Context, t db.Track) error {
	st.kmu.Lock()
	defer st.kmu.Unlock()
	for _, r := range st.rows {
		if r.Slug == t.Slug {
			return db.ErrTrackExists
		}
	}
	t.Revision = 1
	st.rows = append(st.rows, t)
	return nil
}

func (st *trackKindMemStore) UpdateTrack(_ context.Context, t db.Track, revision int64) (int64, error) {
	st.kmu.Lock()
	defer st.kmu.Unlock()
	for i, r := range st.rows {
		if r.Slug != t.Slug {
			continue
		}
		if r.Revision != revision {
			return 0, db.ErrTrackRevision
		}
		r.Title, r.Icon, r.Description, r.DefaultCategories, r.Template = t.Title, t.Icon, t.Description, t.DefaultCategories, t.Template
		r.ConfigOverride, r.ArchivedAt, r.Revision = t.ConfigOverride, t.ArchivedAt, r.Revision+1
		st.rows[i] = r
		return r.Revision, nil
	}
	return 0, db.ErrTrackNotFound
}

func (st *trackKindMemStore) InsertTrackKind(_ context.Context, k db.TrackKind) error {
	st.kmu.Lock()
	defer st.kmu.Unlock()
	for _, r := range st.kinds {
		if r.Slug == k.Slug {
			return db.ErrTrackExists
		}
	}
	k.Revision = 1
	st.kinds = append(st.kinds, k)
	return nil
}

func (st *trackKindMemStore) UpdateTrackKind(_ context.Context, k db.TrackKind, revision int64) (int64, error) {
	st.kmu.Lock()
	defer st.kmu.Unlock()
	for i, r := range st.kinds {
		if r.Slug != k.Slug {
			continue
		}
		if r.Revision != revision {
			return 0, db.ErrTrackRevision
		}
		r.Title, r.Config, r.Revision = k.Title, k.Config, r.Revision+1
		st.kinds[i] = r
		return r.Revision, nil
	}
	return 0, db.ErrTrackNotFound
}

// validKind is a valid kind config to change field by field.
func validKind() assistantwire.TrackKindConfig {
	return assistantwire.TrackKindConfig{
		Schema: assistantwire.TrackKindSchema, Template: trackTemplateSpace, UserInstructions: "space_md", Context: "track",
		DefaultCategories: []string{}, TagFocus: []string{}, Rhythms: []assistantwire.TrackRhythm{},
		Attention:   assistantwire.TrackAttention{PushCap: assistantwire.LevelP0, DeepDefault: "quick", EnterMode: "none"},
		Supervision: "none", Usage: []assistantwire.TrackUsageRule{}, Assembly: "track", CaptureTarget: true,
		Channels: []string{"topics", "single"}, Sidebar: assistantwire.TrackSidebar{Group: "spaces"},
	}
}

// trackRegistryStore is a memStore with a registry (assistant_tracks) of its own and, if feed is set, the
// conversations of each to-do's feed.
type trackRegistryStore struct {
	*memStore
	rows []db.Track
	fmu  sync.Mutex
	feed map[string][]string // FeedConversations' answer by to-do, under fmu (nil: memStore's)
}

func (st *trackRegistryStore) Tracks(context.Context) ([]db.Track, error) { return st.rows, nil }

func (st *trackRegistryStore) FeedConversations(ctx context.Context, refs, kinds []string) (map[string][]string, error) {
	st.fmu.Lock()
	defer st.fmu.Unlock()
	if st.feed == nil {
		return st.memStore.FeedConversations(ctx, refs, kinds)
	}
	out := map[string][]string{}
	for _, ref := range refs {
		if convs := st.feed[ref]; len(convs) > 0 {
			out[ref] = append([]string(nil), convs...)
		}
	}
	return out, nil
}

// qaKindConfig is the kind of acceptance item 23 (#13472): a space whose information carries emotion, with a daily
// rhythm, pushes capped at P1, reviewed by its own routine and listed under a group of its own.
func qaKindConfig() assistantwire.TrackKindConfig {
	c := validKind()
	c.DefaultCategories = []string{categoryEmotion}
	c.TagFocus = []string{categoryRelationships}
	c.Rhythms = []assistantwire.TrackRhythm{{Title: "Daily check-in", Cron: "0 21 * * *", Prompt: "Ask how the day went", TopicPolicy: "new", Enabled: true}}
	c.Attention.PushCap = assistantwire.LevelP1
	c.Supervision = "routine"
	c.Sidebar = assistantwire.TrackSidebar{Group: "Testing"}
	return c
}

// spaceMDNode is a fake node's SPACE.md of track qa-plain: what it holds, the calls it was made, and whether its
// computer is away.
type spaceMDNode struct {
	content string
	calls   []assistantwire.SpaceMDCall
	offline bool
}

func spaceMDService(t *testing.T) (*Service, *fakeHub, *spaceMDNode) {
	t.Helper()
	s, f := spaceTrackService(t)
	f.sessions["server"] = append(f.sessions["server"], proto.Session{SessionID: "plain-00-0000", Cwd: "/home/me/.persona/tracks/qa-plain",
		Assistant: true, Space: "qa-plain", Title: "QA plain", LastText: "budget"})
	fd := newFleetDevs()
	fd.add("server", "server").home = "/home/me"
	fd.setSessions("server", append([]proto.Session(nil), f.sessions["server"]...))
	s.devs = spaceDevs{fleetDevs: fd}
	n := &spaceMDNode{content: "# QA plain\n\n" + spaceStateBegin + "\n" + spaceStateEnd + "\n"}

	f.answerNode(assistantwire.DeviceAssistantSpaceMD, func(_ string, raw json.RawMessage) (any, error) {
		c := pureCoreJSON[assistantwire.SpaceMDCall](t, raw)
		n.calls = append(n.calls, c)
		if n.offline {
			return nil, fmt.Errorf("server: %w", apierr.ErrOffline)
		}
		switch c.Op {
		case assistantwire.SpaceMDPutHuman:
			n.content = c.Content
		case assistantwire.SpaceMDPutState:
			n.content = spacedocadapt.ApplyStateUpdate(n.content, c.State).Content
		}
		return assistantwire.SpaceMD{Content: n.content, Digest: spacedocadapt.Read(n.content).Digest}, nil
	})
	return s, f, n
}

// spaceDevs are the manager's computers, whose nodes keep track directories and their SPACE.md unless old (neither)
// or noSpaceMD (not SPACE.md) says otherwise.
type spaceDevs struct {
	*fleetDevs
	old, noSpaceMD bool
}

func (d spaceDevs) NodeAnnounced(_, capability string) bool {
	return !d.old && (capability == nodeproto.TrackSpaces || capability == nodeproto.TrackSpaceMD && !d.noSpaceMD)
}

// spaceTrackService is the health hub's assistant on a registry with a space track (qa-plain) and tracks that have
// no directory of their own here: one elsewhere, an archived one, one with another template.
func spaceTrackService(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	f := healthHub()
	f.devices[0].Online = true
	gone := time.Unix(1_800_000_000, 0)
	st := &trackKindMemStore{trackRegistryStore: &trackRegistryStore{memStore: &memStore{}, rows: []db.Track{
		{Slug: "qa-plain", Kind: trackKindSpace, Title: "QA plain", Template: trackTemplateSpace, Revision: 1},
		{Slug: "qa-elsewhere", Kind: trackKindSpace, Title: "QA elsewhere", Template: trackTemplateSpace, DirName: "kept/elsewhere", Revision: 1},
		{Slug: "qa-gone", Kind: trackKindSpace, Title: "QA gone", Template: trackTemplateSpace, ArchivedAt: &gone, Revision: 1},
		{Slug: "qa-health-like", Kind: trackKindSpace, Title: "QA health-like", Template: trackTemplateHealth, Revision: 1},
	}}}
	s := newServiceOn(t, f, st)
	setSettings(t, s, func(v *Settings) { v.MachineID = "server" })
	return s, f
}

// settingsBoardStore keeps the settings table in memory next to the board.
type settingsBoardStore struct {
	*memoryBoardStore
	smu      sync.Mutex
	settings map[string][]byte
}

func newSettingsBoardStore() *settingsBoardStore {
	return &settingsBoardStore{memoryBoardStore: newMemoryBoardStore(), settings: map[string][]byte{}}
}

func (s *settingsBoardStore) Setting(_ context.Context, key string, out any) (bool, error) {
	s.smu.Lock()
	defer s.smu.Unlock()
	raw, ok := s.settings[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (s *settingsBoardStore) PutSetting(_ context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	s.smu.Lock()
	defer s.smu.Unlock()
	s.settings[key] = raw
	return err
}

func (s *settingsBoardStore) WorkspaceBoardInUse(context.Context) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Revision > 0, nil
}

type memoryBoardStore struct {
	Store
	mu        sync.Mutex
	state     workspaceboard.State
	snapshots map[string]db.WorkspaceSnapshotRow
}

func newMemoryBoardStore() *memoryBoardStore {
	return &memoryBoardStore{Store: &memStore{}, state: workspaceboard.Default(), snapshots: map[string]db.WorkspaceSnapshotRow{}}
}

func (s *memoryBoardStore) WorkspaceBoard(context.Context) (workspaceboard.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, _ := json.Marshal(s.state)
	var out workspaceboard.State
	_ = json.Unmarshal(raw, &out)
	return out, nil
}

func (s *memoryBoardStore) SaveWorkspaceBoard(_ context.Context, expected int64, next workspaceboard.State) (workspaceboard.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Revision != expected {
		return workspaceboard.State{}, db.ErrWorkspaceBoardConflict
	}
	next.Revision = expected + 1
	s.state = next
	return next, nil
}

func (s *memoryBoardStore) ListWorkspaceSnapshots(context.Context) ([]db.WorkspaceSnapshotRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []db.WorkspaceSnapshotRow{}
	for _, v := range s.snapshots {
		v.Data = append([]byte(nil), v.Data...)
		out = append(out, v)
	}
	return out, nil
}

func (s *memoryBoardStore) SaveWorkspaceSnapshot(_ context.Context, mid string, data json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snapshots[mid] = db.WorkspaceSnapshotRow{MachineID: mid, Data: append([]byte(nil), data...), UpdatedAt: time.Now()}
	return nil
}

// boardDevs are the computers as the manager's devices have them, for the board: a node answering on each, whether it
// is connected, its sessions, and ids another one absorbed.
type boardDevs struct {
	Devices
	mu       sync.Mutex
	order    []string
	machines map[string]*boardDev
	absorbed map[string]string
}

type boardDev struct {
	id       string
	online   bool
	home     string
	homeReal string
	sessions []proto.Session
	fn       func(ctx context.Context, method string, raw json.RawMessage) (any, error)
}

func newBoardDevs() *boardDevs {
	return &boardDevs{machines: map[string]*boardDev{}, absorbed: map[string]string{}}
}

func (d *boardDevs) canon(id string) string {
	if to, ok := d.absorbed[id]; ok {
		return to
	}
	return id
}

func (d *boardDevs) Has(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.machines[d.canon(id)] != nil
}

func (d *boardDevs) Canonical(id string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.machines[d.canon(id)] != nil {
		return d.canon(id)
	}
	return id
}

func (d *boardDevs) List() []devices.Summary {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := []devices.Summary{}
	for _, id := range d.order {
		if m := d.machines[id]; m != nil {
			out = append(out, devices.Summary{ID: id, Name: id, Online: m.online, Reachable: m.online, Home: m.home, HomeReal: m.homeReal})
		}
	}
	return out
}

func (d *boardDevs) Summary(id string) (devices.Summary, bool) {
	return summaryIn(d.List(), d.Canonical(id))
}

func (d *boardDevs) MachineResources(string) (*proto.Machine, *proto.MetricSample, *bool) {
	return nil, nil, nil
}

func (d *boardDevs) ConnectedAt(string) time.Time { return time.Time{} }

func (d *boardDevs) AppendSessions(dst []proto.Session, id string) ([]proto.Session, bool) {
	list, ok := d.Sessions(id)
	return append(dst, list...), ok
}

func (d *boardDevs) Sessions(id string) ([]proto.Session, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	m := d.machines[d.canon(id)]
	if m == nil {
		return nil, false
	}
	return append([]proto.Session(nil), m.sessions...), true
}

// SessionsWhere reads the sessions in place, as the devices do: a measure of the board then counts no copy of the list.
func (d *boardDevs) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	m := d.machines[d.canon(id)]
	if m == nil {
		return nil, false
	}
	return keptWhere(m.sessions, keep), true
}

func (d *boardDevs) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	d.mu.Lock()
	m := d.machines[d.canon(id)]
	d.mu.Unlock()
	if m == nil {
		return nil, devices.ErrNoMachine
	}
	if !m.online || m.fn == nil {
		return nil, apierr.ErrOffline
	}
	out, err := m.fn(ctx, method, params)
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

// add is a computer whose node answers with fn (nil: never connected).
func (d *boardDevs) add(id string, fn func(context.Context, string, json.RawMessage) (any, error)) *boardDev {
	d.mu.Lock()
	defer d.mu.Unlock()
	m := &boardDev{id: id, online: fn != nil, fn: fn}
	d.machines[id] = m
	d.order = append(d.order, id)
	return m
}

func (d *boardDevs) setOnline(id string, on bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.machines[id].online = on
}

func (d *boardDevs) setSessions(id string, sessions []proto.Session) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.machines[id].sessions = sessions
}

// newBoardService is a manager with the board's store and computers (st nil: no database).
func newBoardService(t *testing.T, st Store, d *boardDevs) (*Service, *fakeHub) {
	t.Helper()
	f := &fakeHub{}
	o := Options{Hub: f, Logf: testLogf(t)}
	if st != nil {
		o.Store = func() Store { return st }
	}
	if d != nil {
		o.Devices = d
	}
	return New(o), f
}

func boardCall(s *Service, method, path, body string, role string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set(RoleHeader, role)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

// Discovery assertions explicitly refresh; the HTTP route serves cached data while
// refreshing asynchronously (covered by workspace_catalog_timeout_test.go).
func discoverBoardCatalog(s *Service) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", "/api/v1/workspaces", nil)
	r.Header.Set(RoleHeader, roleFull)
	w := httptest.NewRecorder()
	response, err := s.workspaceCatalog(r, s.store().(workspaceBoardStore), false)
	if err != nil {
		apierr.Write(w, 503, err)
	} else {
		apierr.WriteJSON(w, response)
	}
	return w
}

func boardState(t *testing.T, w *httptest.ResponseRecorder) workspaceboard.State {
	t.Helper()
	if w.Code != 200 {
		t.Fatalf("HTTP %d: %s", w.Code, w.Body)
	}
	var s workspaceboard.State
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func directoryNode(_ context.Context, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "workspaces.list":
		return proto.WorkspacesResponse{Workspaces: []proto.Workspace{{ID: "empty", Source: "herdr", SourceID: "empty", Title: "Weather", Cwd: "/work/weather", Available: true}}}, nil
	case "workspace.resolve":
		var p struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(raw, &p)
		if p.Path == "/missing" {
			return nil, errors.New("directory missing")
		}
		return proto.Workspace{ID: "/work/weather", Source: "directory", SourceID: "/work/weather", Title: "Weather", Cwd: "/work/weather", Available: true}, nil
	case "fs.stat":
		return map[string]any{"stats": []map[string]string{{"path": "/work/weather", "kind": "dir"}}}, nil
	default:
		return nil, errors.New("unexpected operation: " + method)
	}
}

// custodyWorld is a manager whose main conversation is "main", with a space "trip" whose lead is "lead" and whose
// member conversations are "research" and "writing", and a conversation "loner" in no space. Agents started before
// the custody table existed resolve through the older records: the subagent index and a to-do's supervision.
func custodyWorld(t *testing.T) *Service {
	t.Helper()
	f := newFakeHub().withMachine()
	s := newStorelessService(t, f)
	setSettings(t, s, func(v *Settings) { v.Main, v.Leaders = "main", []string{"writing"} }) // a direction lead is no space's
	spaceSupervised(s, "trip", "lead")
	var rows []proto.Session
	for _, id := range []string{"main", "research", "writing", "lead", "loner"} {
		rows = append(rows, proto.Session{MachineID: "server", SessionID: id, Assistant: true})
	}
	f.setSessions("server", rows...)
	s.convSpaces.mu.Lock()
	for _, id := range []string{"research", "writing", "lead"} {
		s.convSpaces.learnLocked(id, "trip")
	}
	s.convSpaces.mu.Unlock()
	ctx := context.Background()
	if err := s.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}
	s.recordSubagentLink("box", "by-main", "server", "main", proto.SubagentOriginA2A)
	s.recordSubagentLink("box", "by-research", "server", "research", proto.SubagentOriginDispatch)
	s.recordSubagentLink("box", "helper", "box", "by-research", proto.SubagentOriginSpawned)
	s.recordSubagentLink("box", "by-lead", "server", "lead", proto.SubagentOriginA2A)
	s.recordSubagentLink("box", "by-loner", "server", "loner", proto.SubagentOriginDispatch)
	s.todos.mu.Lock()
	s.todos.todos["todo_w"] = &Todo{ID: "todo_w", Title: "Draft the itinerary", Origin: "writing",
		Supervision: &Supervision{Supervisor: "writing"}}
	s.todos.activeBySession[[2]string{"box", "by-writing"}] = "todo_w"
	s.todos.mu.Unlock()
	return s
}

// spaceSupervised projects an active seat into the in-memory registry.
func spaceSupervised(s *Service, space, lead string) {
	s.trackReg.mu.Lock()
	defer s.trackReg.mu.Unlock()
	s.trackReg.list, s.trackReg.at = append(s.builtinTracks(), trackEntry{Slug: space, Config: assistantwire.TrackKindConfig{
		Supervision: "none"}, Supervisor: lead}), time.Now()
	s.directions.seats.Invalidate()
}

// privateSpace turns space's privacy on (SpacePrivacy), as the owner does in its settings.
func privateSpace(s *Service, space string) {
	s.trackReg.mu.Lock()
	for i := range s.trackReg.list {
		if s.trackReg.list[i].Slug == space {
			s.trackReg.list[i].Config.SpacePrivacy = true
		}
	}
	s.trackReg.mu.Unlock()
	s.directions.seats.Invalidate()
}

// briefingOn gives s one daily routine with facts on (enabled as given), due within the hour: what a held decision
// counts on.
func briefingOn(s *Service, enabled bool) {
	briefingIn(s, time.Hour, enabled)
}

// briefingIn is briefingOn with the routine's next run in (to the minute, earlier), and every day at that time.
func briefingIn(s *Service, in time.Duration, enabled bool) {
	at := time.Now().Add(in).In(s.location(context.Background()))
	setTasks(s, schedule.Task{ID: "morning", Title: "morning", Prompt: "p", Repeat: schedule.RepeatDaily, Time: at.Format("15:04"), Enabled: enabled, Facts: true})
}

// waitingDecision is rolloutDecision marked can_wait.
func waitingDecision() map[string]any {
	a := rolloutDecision()
	a["can_wait"] = true
	return a
}

// acceptPutFails returns a store that cannot write the asks.
func acceptPutFails() *memOver {
	m := &memOver{memStore: &memStore{}}
	m.putSetting = func(ctx context.Context, key string, v any) error {
		if key == acceptanceKey {
			return errors.New("the store is away")
		}
		return m.memStore.PutSetting(ctx, key, v)
	}
	return m
}

func (m *memStore) PlacementAudit(_ context.Context, since time.Time, limit int) ([]db.PlacementRow, error) {
	vals := m.RawPrefix("")
	values := make(map[string][]byte, len(vals))
	for key, raw := range vals {
		values[key] = slices.Clone(raw)
	}
	type rowAt struct {
		row db.PlacementRow
		at  time.Time
	}
	var selected []rowAt
	for key, raw := range values {
		if !strings.HasPrefix(key, "placement.") {
			continue
		}
		var p placement
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if p.SchedulerAction == "" {
			continue
		}
		at := p.SchedulerAt
		if at.IsZero() {
			at = p.At
		}
		if !since.IsZero() && at.Before(since) {
			continue
		}
		selected = append(selected, rowAt{row: db.PlacementRow{
			ID: strings.TrimPrefix(key, "placement."), TaskID: p.TaskID, Machine: firstNonEmpty(p.Choice, p.Target), SessionID: p.SessionID,
			At: p.At, Decision: json.RawMessage(raw),
		}, at: at})
	}
	slices.SortFunc(selected, func(a, b rowAt) int {
		switch {
		case a.at.After(b.at):
			return -1
		case a.at.Before(b.at):
			return 1
		default:
			return strings.Compare(a.row.ID, b.row.ID)
		}
	})
	if len(selected) > limit {
		selected = selected[:limit]
	}
	out := make([]db.PlacementRow, 0, len(selected))
	for _, item := range selected {
		out = append(out, item.row)
	}
	return out, nil
}

// planStartInfoStore combines durable plans with the known-track and information-category fakes needed by exitUse.
type planStartInfoStore struct {
	*profileTaskStore
	tracks []db.Track
	info   *infoCategoryMemStore
}

func (st *planStartInfoStore) Tracks(context.Context) ([]db.Track, error) { return st.tracks, nil }

func (st *planStartInfoStore) AddInfoCategories(ctx context.Context, kind, ref string, cats []string, by, model string) error {
	return st.info.AddInfoCategories(ctx, kind, ref, cats, by, model)
}

func (st *planStartInfoStore) RemoveInfoCategories(ctx context.Context, kind, ref string, cats []string) error {
	return st.info.RemoveInfoCategories(ctx, kind, ref, cats)
}

func (st *planStartInfoStore) InfoCategories(ctx context.Context, kind string, refs []string) (map[string][]db.InfoCategory, error) {
	return st.info.InfoCategories(ctx, kind, refs)
}

// directionFilingEnv has two current directions, a main chat, a background supervisor, ordinary chats in this
// manager's own and health spaces, and a chat belonging to another manager. All ids and titles are placeholders.
func directionFilingEnv(t *testing.T, st Store, modulesOff ...string) *todoEventEnv {
	t.Helper()
	if st == nil {
		st = &memStore{}
	}
	e := newTodoEventEnv(t, st, modulesOff...)
	if err := e.s.ensureTodosLoaded(context.Background()); err != nil {
		t.Fatal(err)
	}
	setSettings(t, e.s, func(v *Settings) {
		v.MachineID, v.Main = "server", treeMain
		v.Leaders = []string{"conv_lead_a", "conv_lead_b"}
		v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "conv_background", "server"
	})
	e.title("conv_lead_a", "1110 | 功能 | Android parity")
	e.title("conv_lead_b", "1110 | 功能 | Push relay")
	e.syncLeaders()
	directionFilingSetSessions(e)
	return e
}

func directionFilingSetSessions(e *todoEventEnv, extra ...proto.Session) {
	list := []proto.Session{
		{MachineID: "server", SessionID: treeMain, Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
		{MachineID: "server", SessionID: "conv_lead_a", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Android parity"},
		{MachineID: "server", SessionID: "conv_lead_b", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Push relay"},
		{MachineID: "server", SessionID: "conv_background", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Background"},
		{MachineID: "server", SessionID: "chat-a", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Title: "Original chat title"},
		{MachineID: "server", SessionID: "chat-b", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Title: "Second chat"},
		{MachineID: "server", SessionID: "chat-opened", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Title: "Opened by a leader"},
		{MachineID: "server", SessionID: "chat-health", Cwd: "/home/u/.persona/health", Assistant: true, Space: SpaceHealth, Status: proto.StatusIdle, Title: "Health chat"},
		{MachineID: "server", SessionID: "chat-other-manager", Cwd: "/home/u/.persona/assistant-m-0d0d0d", Assistant: true, Status: proto.StatusIdle, Title: "Another manager's chat"},
	}
	list = append(list, extra...)
	e.f.setSessions("server", list...)
}

func releaseDecision() map[string]any {
	return map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
		"verdict": "needs_user", "why_owner": "priority", "reason": "When should we ship?", "recommend": "Ship Friday",
		"options": []map[string]string{
			{"label": "Ship Friday", "leads_to": "Goes out before the weekend"},
			{"label": "Wait for Monday", "leads_to": "Safer monitoring window"},
		},
		"cost_of_waiting": "Release train slips by three days",
	}
}

const rolloutReason = "先灰度还是直接全量" // a decision's placeholder reason, for every shard

func deadlinePushes(f *fakeHub, id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, p := range f.pushes {
		if p.Todo != nil && p.Todo.ID == id {
			n++
		}
	}
	return n
}

// ryokanDecision is a complete needs_user review, the fixtures' "Which ryokan?", which can be undone.
func ryokanDecision() map[string]any {
	return map[string]any{"verdict": "needs_user", "why_owner": "priority", "reason": "Which ryokan?", "recommend": "Ryokan Hanami",
		"options": []map[string]string{
			{"label": "Ryokan Hanami", "leads_to": "Four minutes from Gion, with a late check-in"},
			{"label": "Kaede", "leads_to": "The cheapest, twenty minutes out"},
			{"label": "Tsuki", "leads_to": "The quietest, at the top of the budget"},
		},
		"cost_of_waiting": "Rooms for that weekend sell out", "prior_decision": fixturePriorDecision, "new_context": fixtureNewContext}
}

func ptrBool(b bool) *bool { return &b }

func useAdmissionSettings[T AdmissionSettings | string](t *testing.T, s *Service, setting T) {
	t.Helper()
	var cfg AdmissionSettings
	switch v := any(setting).(type) {
	case AdmissionSettings:
		cfg = v
	case string:
		if err := json.Unmarshal([]byte(v), &cfg); err != nil {
			t.Fatal(err)
		}
	}
	s.admission.cached, s.admission.at = &cfg, time.Now()
}

func armStopAnswer(e *todoEnv, err error) {
	e.t.Helper()
	e.f.answerNode(deviceSessionStop, func(string, json.RawMessage) (any, error) {
		return map[string]any{"stopped": false}, err
	})
}

// stopCallIDs reads every session.stop target from the fake's recorded calls (custom node answers do
// not populate f.stopped).
func stopCallIDs(e *todoEnv) []string {
	e.t.Helper()
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	var ids []string
	for _, c := range e.f.calls {
		if c.Method != deviceSessionStop {
			continue
		}
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(c.Params, &p)
		ids = append(ids, p.SessionID)
	}
	return ids
}

func assertOneStopFor(t *testing.T, e *todoEnv, wantID string) {
	t.Helper()
	ids := stopCallIDs(e)
	if len(ids) != 1 || ids[0] != wantID {
		t.Fatalf("session.stop targets = %v, want exactly [%s]", ids, wantID)
	}
}
