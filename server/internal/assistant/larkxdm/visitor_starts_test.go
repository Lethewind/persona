package larkxdm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

var errLost = errors.New("the answer was lost")

// A start a visitor's tree makes is kept as theirs under the id the hub gives it before it is made; what is kept holds
// across a restart. A start that cannot be told whose it is, that would not run under that id (a runtime other than
// Claude, Claude's desktop app, a runtime engine's host, a node that does not take it), or whose book cannot be saved
// is not made; the owner's starts, a resume and a guest's are not looked at. While its tree cannot be told, only a
// Claude start that comes from somewhere is made, kept as come from there. An answer under another id is kept too,
// or the session stopped, unless that id is one the hub knows: then the start is refused, nothing kept or stopped. One
// no record it read knows while another cannot be read is stopped, nothing kept. A start is not sent while what the
// computer lists, or the to-dos, cannot be read; while the origins cannot be, it is. An unreadable book is no answer,
// and it is read again once it reads.
func TestVisitorStartsAreKept(t *testing.T) {
	ctx := context.Background()
	h := &stopHost{testHost: &testHost{store: &testStore{}}, stopped: &[]string{}}
	ids := 0
	h.nextSessionID = func() string { ids++; return fmt.Sprint("given-", ids) }
	s := &Service{newID: h.allocSessionID}
	s.Bind(h)
	runs := func(_ context.Context, machine, launcher string) (string, string, bool) {
		agent := map[string]string{"claude": "claude", "cc-relay": "claude", "claude-desktop": "claude", "codex": "codex"}[launcher]
		return agent, map[string]string{"paseo-mac": "paseo"}[machine], launcher == "claude-desktop" || machine == "old-node"
	}
	check := func(s *Service, id, root string) {
		t.Helper()
		if r, err := s.VisitorKept(ctx, id); r != root || err != nil {
			t.Errorf("VisitorKept(%s) = %q, %v; want %q", id, r, err, root)
		}
	}
	from, machine := "", "mac"
	// What the hub knows of the machine's sessions before a start is sent (KeepStart's before); unread: what the computer
	// lists, or the to-dos, cannot be read; unnoted: the origins cannot be, and an id it does not know is untold of.
	known, unread, unnoted := map[string]bool{"owner-main": true, "owner-agent": true}, false, false
	before := func(_ context.Context, m string) (func(string) (bool, error), error) {
		if unread {
			return nil, errLost
		}
		snapshot, untold := maps.Clone(known), map[bool]error{true: errLost}[unnoted]
		return func(id string) (bool, error) { return m != "mac" || snapshot[id], untold }, nil
	}
	start := func(s *Service, root, method string, p map[string]any) error {
		t.Helper()
		kept, answered, err := s.KeepStart(ctx, root, from, machine, method, p, runs, before)
		if want := map[bool]string{true: root, false: ""}[err == nil && root != Unsure]; root != Unsure && kept != want && p["launcher"] != nil {
			t.Errorf("KeepStart(%s, %v) kept under %q", root, p, kept)
		}
		if root == "" && answered != nil { // the owner's start's call returned (Service.call): no longer under way
			_, _ = answered("")
		}
		return err
	}
	if err := start(s, "full", "session.start", map[string]any{"launcher": "claude", "session_id": "asked"}); err != nil {
		t.Fatal(err)
	}
	conversation := map[string]any{"text": "hi"}
	if err := start(s, "full", "assistant.send", conversation); err != nil || conversation["new_session_id"] != "given-1" {
		t.Fatalf("a visitor's conversation was not given its id: %v %v", conversation, err)
	}
	relay := map[string]any{"launcher": "cc-relay"}
	if err := start(s, "full", "session.start", relay); err != nil || relay["session_id"] != "given-2" {
		t.Fatalf("a visitor's Agent was not given its id: %v %v", relay, err)
	}
	check(s, "asked", "full")
	check(s, "given-1", "full")
	check(s, "given-2", "full")
	check(s, "owner-agent", "")

	for _, p := range []map[string]any{{"launcher": "claude"}, {"resume_session_id": "asked"}, {"guest": map[string]any{}}} {
		root := map[bool]string{true: "", false: "full"}[p["launcher"] != nil]
		if err := start(s, root, "session.start", p); err != nil || p["session_id"] != nil {
			t.Errorf("a start not looked at (%v) was changed or refused: %v", p, err)
		}
	}
	refused := map[string]map[string]any{"codex": {"launcher": "codex"}, "an agent_type": {"agent_type": "codex"}, "unknown launcher": {"launcher": "mystery"},
		"Claude's desktop app": {"launcher": "claude-desktop"}, "a runtime engine's host": {"launcher": "claude", "host": "paseo"}}
	for name, p := range refused {
		if err := start(s, "full", "session.start", p); err == nil || !strings.Contains(err.Error(), "picks its own") || p["session_id"] != nil {
			t.Errorf("a visitor's start on %s was not refused: %v", name, err)
		}
	}
	for _, m := range []string{"paseo-mac", "old-node"} {
		machine = m
		agent := map[string]any{"launcher": "claude"}
		if err := start(s, "full", "session.start", agent); err == nil || agent["session_id"] != nil {
			t.Errorf("a visitor's Agent on %s was not refused: %v", m, err)
		}
	}
	machine = "paseo-mac" // a conversation runs headless, whatever engine starts the machine's Agents
	if err := start(s, "full", "assistant.send", map[string]any{"text": "hi"}); err != nil {
		t.Errorf("a visitor's conversation on a machine whose engine is a runtime: %v", err)
	}
	machine = "mac"
	if err := start(s, Unsure, "session.start", map[string]any{"launcher": "claude"}); err == nil || !strings.Contains(err.Error(), "try again") {
		t.Errorf("a start whose tree cannot be told, from nowhere, was made: %v", err)
	}
	// One that comes from somewhere while its tree cannot be told: a Claude one is kept as come from there (a to-do's
	// origin, or a task leader's Agent as machine/session); one that would pick its own id is refused, an owner's too.
	for _, from = range []string{"conv-of-the-todo", "mac/leader"} {
		unsure := map[string]any{"launcher": "claude"}
		if err := start(s, Unsure, "session.start", unsure); err != nil || unsure["session_id"] == nil {
			t.Errorf("a Claude start from %s while its tree cannot be told: %v %v", from, unsure, err)
		}
		check(s, unsure["session_id"].(string), startedFrom+from)
		for _, p := range []map[string]any{{"launcher": "codex"}, {"launcher": "claude-desktop"}} {
			if err := start(s, Unsure, "session.start", p); err == nil || !strings.Contains(err.Error(), "try again") || p["session_id"] != nil {
				t.Errorf("a start from %s on %v while its tree cannot be told was made: %v", from, p, err)
			}
		}
	}
	from = ""

	// A node that answered under another id than the one it was given: that one is the visitor's too, or stopped; one
	// the hub knew before the start was sent, keeps for any visitor, gave another start, or cannot tell of is refused
	// with nothing kept or stopped, and no answer to read it from.
	answer := func(s *Service, root, method, given, answered string) error {
		key := map[bool]string{true: "new_session_id", false: "session_id"}[method == "assistant.send"]
		res := json.RawMessage(fmt.Sprintf(map[bool]string{true: `{"session_id":%q}`, false: `{"session":{"session_id":%q}}`}[method == "assistant.send"], answered))
		snapshot, _ := before(ctx, "mac")
		if root == "" { // no visitor's start: nothing was taken before it
			snapshot = nil
		}
		got, err := s.KeepAnswer(ctx, root, "mac", method, map[string]any{key: given}, res, nil, snapshot)
		if (err == nil) != (string(got) == string(res)) || err != nil && got != nil {
			t.Errorf("KeepAnswer(%s, %s) answered %s with %v", root, answered, got, err)
		}
		return err
	}
	if got, err := s.KeepAnswer(ctx, "full", "mac", "session.start", map[string]any{"session_id": "given-2"}, nil, errLost, nil); got != nil || err != errLost {
		t.Errorf("a failed start's answer: %s %v", got, err)
	}
	for _, id := range []string{"owner-main", "owner-agent", "asked", "given-1"} { // known; kept, for this visitor too
		if err := answer(s, "full", "session.start", "given-2", id); err == nil || !strings.Contains(err.Error(), "already known") {
			t.Errorf("an answer under %s, an id the hub knows: %v", id, err)
		}
	}
	check(s, "owner-main", "")
	check(s, "owner-agent", "")
	if len(*h.stopped) != 0 {
		t.Errorf("a session the hub knows was stopped: %v", *h.stopped)
	}
	// Another start's id (the owner's, under way): refused too, whatever the snapshot says.
	if err := start(s, "", "session.start", map[string]any{"launcher": "claude", "session_id": "owners-start"}); err != nil {
		t.Fatal(err)
	}
	if err := answer(s, "full", "session.start", "given-2", "owners-start"); err == nil {
		t.Error("an answer under the id the owner's start was given was kept")
	}
	check(s, "owners-start", "")
	// While what the hub knows cannot be read, a visitor's start is not sent: nothing is given or kept.
	unread = true
	unsent := map[string]any{"launcher": "claude"}
	if err := start(s, "full", "session.start", unsent); err == nil || !strings.Contains(err.Error(), "cannot be read") || unsent["session_id"] != nil {
		t.Errorf("a visitor's start sent without knowing what the hub knew: %v %v", unsent, err)
	}
	unread = false
	// A session the computer listed, or the hub noted, after the start was sent is the start's own: the visitor's.
	snapshot, _ := before(ctx, "mac")
	known["listed-meanwhile"] = true
	if _, err := s.KeepAnswer(ctx, "full", "mac", "session.start", map[string]any{"session_id": "given-2"},
		json.RawMessage(`{"session":{"session_id":"listed-meanwhile"}}`), nil, snapshot); err != nil {
		t.Errorf("a session listed while its start went was refused: %v", err)
	}
	check(s, "listed-meanwhile", "full")
	if err := answer(s, "full", "session.start", "given-2", "node-picked"); err != nil {
		t.Errorf("an answer under another id: %v", err)
	}
	if err := answer(s, "full", "assistant.send", "given-1", "runtime-picked"); err != nil {
		t.Errorf("a conversation's answer under another id: %v", err)
	}
	check(s, "node-picked", "full")
	check(s, "runtime-picked", "full")
	for _, root := range []string{"", "full"} {
		if err := answer(s, root, "session.start", "asked", map[bool]string{true: "not-a-visitors", false: "asked"}[root == ""]); err != nil {
			t.Errorf("an answer not looked at (root %q): %v", root, err)
		}
	}
	check(s, "not-a-visitors", "")

	restarted := &Service{}
	restarted.Bind(h)
	check(restarted, "asked", "full")
	check(restarted, "node-picked", "full")
	check(restarted, "owner-agent", "")

	flaky := &flakyStore{testStore: h.store}
	down := &Service{newID: h.allocSessionID}
	down.Bind(storeHost{*h, flaky})
	flaky.unsaved = true
	if err := start(down, "full", "session.start", map[string]any{"launcher": "claude"}); err == nil {
		t.Error("a start whose session could not be kept was made")
	}
	if err := answer(down, "full", "session.start", "asked", "lost-one"); err == nil || len(*h.stopped) != 1 || (*h.stopped)[0] != "mac/lost-one" {
		t.Errorf("an answer under another id that could not be kept: %v, stopped %v", err, *h.stopped)
	}
	flaky.unsaved, flaky.down = false, true // the books cannot be read: an id nothing read knows is stopped, a known one not
	if err := answer(down, "full", "session.start", "asked", "untold-one"); err == nil || len(*h.stopped) != 2 || (*h.stopped)[1] != "mac/untold-one" {
		t.Errorf("an answer under an id that cannot be told of: %v, stopped %v", err, *h.stopped)
	}
	if err := answer(down, "full", "session.start", "asked", "owner-agent"); err == nil || !strings.Contains(err.Error(), "already known") || len(*h.stopped) != 2 {
		t.Errorf("an answer under an id the hub knows while the books cannot be read: %v, stopped %v", err, *h.stopped)
	}
	if _, err := down.VisitorKept(ctx, "owner-agent"); err == nil {
		t.Error("an unreadable book is read as saying nothing")
	}
	flaky.down = false
	if r, err := down.VisitorKept(ctx, "asked"); r != "full" || err != nil {
		t.Errorf("the book once it reads again: %q, %v", r, err)
	}
	if err := start(down, "full", "session.start", map[string]any{"launcher": "claude", "session_id": "later"}); err != nil {
		t.Errorf("a start once the book saves again: %v", err)
	}
	check(&Service{host: h}, "later", "full")
	if r, err := (&Service{}).VisitorKept(ctx, "x"); r != "" || err != nil {
		t.Errorf("no store: %q, %v", r, err)
	}
	s.Bind(h)
	full := &record{Key: "ou_v/oc_v", SessionID: "full", FullSession: true, At: time.Now()}
	s.larkxDMBook().records, s.larkxDMBook().loaded = map[string]*record{full.Key: full}, true
	check(s, "full", "full")
	if err := answer(s, "other", "session.start", "given-9", "full"); err == nil { // a visitor's full session
		t.Errorf("an answer under a full session's id was kept: %v", err)
	}

	// While the origins cannot be read a Claude start is still sent, a visitor's and one whose tree cannot be told that
	// comes from somewhere: one answered under its own id is kept; under an id the hub knows, refused with nothing
	// stopped; under one nothing read knows (it was not listed before), stopped and refused, nothing kept.
	unnoted, from = true, "conv-of-the-todo"
	for _, root := range []string{"full", Unsure} {
		sent := map[string]any{"launcher": "claude"}
		if err := start(s, root, "session.start", sent); err != nil || sent["session_id"] == nil {
			t.Fatalf("a Claude start (%s) while the origins cannot be read was not sent: %v %v", root, sent, err)
		}
		id, keeps := sent["session_id"].(string), map[bool]string{true: startedFrom + from, false: root}[root == Unsure]
		if err := answer(s, keeps, "session.start", id, id); err != nil {
			t.Errorf("an answer under the id it was given, while the origins cannot be read: %v", err)
		}
		check(s, id, keeps)
		stopped := len(*h.stopped)
		if err := answer(s, keeps, "session.start", id, "owner-main"); err == nil || !strings.Contains(err.Error(), "already known") || len(*h.stopped) != stopped {
			t.Errorf("an answer under an id the hub knows, while the origins cannot be read: %v, stopped %v", err, *h.stopped)
		}
		if err := answer(s, keeps, "session.start", id, "untold-"+root); err == nil || len(*h.stopped) != stopped+1 || (*h.stopped)[stopped] != "mac/untold-"+root {
			t.Errorf("an answer under an id nothing read knows, while the origins cannot be read: %v, stopped %v", err, *h.stopped)
		}
		check(s, "owner-main", "")
		check(s, "untold-"+root, "")
	}
	unnoted, unread, from = false, true, ""
	for _, method := range []string{"session.start", "assistant.send"} { // what the computer lists, or the to-dos, unread
		p := map[string]any{"launcher": "claude"}
		if err := start(s, "full", method, p); err == nil || !strings.Contains(err.Error(), "cannot be read") || p["session_id"] != nil || p["new_session_id"] != nil {
			t.Errorf("a visitor's %s sent while what the hub knows cannot be read: %v %v", method, p, err)
		}
	}
}

// storeHost is stopHost over another store.
type storeHost struct {
	stopHost
	st Store
}

func (h storeHost) Store() Store { return h.st }

// stopHost is testHost that stops sessions (WorkspaceHost), noting which.
type stopHost struct {
	*testHost
	stopped *[]string
}

func (h stopHost) AppCall(context.Context, string, string, any, any) error { return nil }
func (h stopHost) StopGuestSession(_ context.Context, machine, session string) bool {
	*h.stopped = append(*h.stopped, machine+"/"+session)
	return true
}

// flakyStore is a store whose reads and writes fail while down, and whose writes fail while unsaved.
type flakyStore struct {
	*testStore
	down, unsaved bool
}

func (f *flakyStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if f.down {
		return false, errLost
	}
	return f.testStore.Setting(ctx, key, out)
}

func (f *flakyStore) PutSetting(ctx context.Context, key string, v any) error {
	if f.down || f.unsaved {
		return errLost
	}
	return f.testStore.PutSetting(ctx, key, v)
}

// A typed start request is read as its node reads it, so that whose tree it is in is read from it as from a map; a
// map is itself, and a call that starts nothing is not read.
// An owner's start is under way on its computer from when it is sent until it answers: a visitor's start answered
// meanwhile under an id nothing knows (it may be the owner's) is stopped and refused, nothing kept, and the owner's
// answer under it is refused too (start it again); one answered later under the owner's answered id is refused with
// nothing stopped. One whose answer was lost stays under way, one not sent does not. So with the hub's starts for an
// app (asked of this manager first, their end reported, or their to-do linked). An owner's start answered under a
// session larkx keeps for a visitor is refused. A start whose answer was lost is found only by its id when larkx keeps
// it for a visitor, or cannot be read.
func TestOwnersStartsUnderWay(t *testing.T) {
	ctx := context.Background()
	h := &stopHost{testHost: &testHost{store: &testStore{}}, stopped: &[]string{}}
	ids := 0
	h.nextSessionID = func() string { ids++; return fmt.Sprint("given-", ids) }
	s := &Service{newID: h.allocSessionID}
	s.Bind(h)
	runs := func(context.Context, string, string) (string, string, bool) { return "claude", "", false }
	nothing := func(context.Context, string) (func(string) (bool, error), error) {
		return func(string) (bool, error) { return false, nil }, nil
	}
	answered := func(id string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"session":{"session_id":%q}}`, id))
	}
	visitor := func(id string) error { // a visitor's start on mac, answered under id
		t.Helper()
		p := map[string]any{"launcher": "claude"}
		root, known, err := s.KeepStart(ctx, "full", "", "mac", "session.start", p, runs, nothing)
		if err != nil || root != "full" {
			t.Fatalf("a visitor's start: %q %v", root, err)
		}
		_, err = s.KeepAnswer(ctx, root, "mac", "session.start", p, answered(id), nil, known)
		return err
	}
	owner := func(launcher string) func(json.RawMessage, error) (json.RawMessage, error) { // an owner's start sent to mac
		t.Helper()
		p := map[string]any{"launcher": launcher}
		root, known, err := s.KeepStart(ctx, "", "", "mac", "session.start", p, runs, nothing)
		if err != nil || root != "" || known == nil {
			t.Fatalf("an owner's start: %q %v", root, err)
		}
		return func(res json.RawMessage, err error) (json.RawMessage, error) {
			defer known("") // its call returns
			return s.KeepAnswer(ctx, "", "mac", "session.start", p, res, err, known)
		}
	}
	check := func(id, root string) {
		t.Helper()
		if r, err := s.VisitorKept(ctx, id); r != root || err != nil {
			t.Errorf("VisitorKept(%s) = %q, %v; want %q", id, r, err, root)
		}
	}
	// A visitor's start answered under an id nothing knows, with no owner's start under way: theirs.
	if err := visitor("node-picked"); err != nil {
		t.Fatalf("an answer under another id, nothing under way: %v", err)
	}
	check("node-picked", "full")
	// The owner's Codex start is under way when the visitor's start is answered under the id it will answer.
	codex := owner("codex")
	if err := visitor("owner-codex"); err == nil || !strings.Contains(err.Error(), "had not answered yet") ||
		len(*h.stopped) != 1 || (*h.stopped)[0] != "mac/owner-codex" {
		t.Errorf("an answer while an owner's start was under way: %v, stopped %v", err, *h.stopped)
	}
	check("owner-codex", "")
	if res, err := codex(answered("owner-codex"), nil); res != nil || err == nil || !strings.Contains(err.Error(), "start it again") {
		t.Errorf("the owner's answer under the session stopped as the visitor's: %s %v", res, err)
	}
	// Answered first: the visitor's start answered under the owner's id later is refused, nothing stopped.
	codex = owner("codex")
	if res, err := codex(answered("owner-codex-2"), nil); err != nil || string(res) != string(answered("owner-codex-2")) {
		t.Fatalf("the owner's answer: %s %v", res, err)
	}
	if err := visitor("owner-codex-2"); err == nil || !strings.Contains(err.Error(), "already known") || len(*h.stopped) != 1 {
		t.Errorf("an answer under the id an owner's start answered: %v, stopped %v", err, *h.stopped)
	}
	check("owner-codex-2", "")
	// Not sent, or refused by its computer: no longer under way. Its answer lost: under way still.
	_, _ = owner("codex")(nil, nil)
	if _, err := owner("codex")(nil, refused("no such launcher")); err == nil {
		t.Fatal("a refused owner's start was answered")
	}
	if err := visitor("after-the-owners"); err != nil {
		t.Errorf("an answer once no owner's start is under way: %v", err)
	}
	if _, err := owner("codex")(nil, errLost); err != errLost {
		t.Fatalf("a lost owner's answer: %v", err)
	}
	if err := visitor("while-one-was-lost"); err == nil || len(*h.stopped) != 2 {
		t.Errorf("an answer while an owner's start whose answer was lost may be under way: %v, stopped %v", err, *h.stopped)
	}
	s.starts.Owners = nil // that one's ownerStartingFor passes
	// An owner's start answered under a session kept for a visitor: refused, kept theirs.
	if _, err := owner("claude")(answered("node-picked"), nil); err == nil || !strings.Contains(err.Error(), "kept as theirs") {
		t.Errorf("an owner's answer under a visitor's session: %v", err)
	}
	check("node-picked", "full")
	// The hub's start for an app: under way from its params until the end of that start (its key) is reported, a
	// resume's not at all.
	s.OwnerStarting(assistantwire.AgentStartParams{MachineID: "mac", Start: "r", Params: map[string]any{"resume_session_id": "old"}})
	s.OwnerStarting(assistantwire.AgentStartParams{MachineID: "mac", Start: "r", Plan: &assistantwire.AgentStartIntent{ResumeSessionID: "old"}})
	if err := visitor("no-app-start"); err != nil {
		t.Errorf("an answer while only an app's resume was asked for: %v", err)
	}
	s.OwnerStarting(assistantwire.AgentStartParams{MachineID: "mac", Start: "app"})
	if err := visitor("app-start"); err == nil || len(*h.stopped) != 3 {
		t.Errorf("an answer while an app's start was under way: %v, stopped %v", err, *h.stopped)
	}
	s.OwnerStartEnded(assistantwire.StartEnded{MachineID: "mac", SessionID: "old", OK: true, Start: "r"}) // a resume's: not that one
	s.OwnerStartEnded(assistantwire.StartEnded{MachineID: "mac", OK: true, Start: "app", Result: &assistantwire.AgentStartResult{SessionID: "app-1"}})
	if err := visitor("app-1"); err == nil || !strings.Contains(err.Error(), "already known") || len(*h.stopped) != 3 {
		t.Errorf("an answer under the id an app's start answered: %v, stopped %v", err, *h.stopped)
	}
	if err := visitor("after-the-app"); err != nil {
		t.Errorf("an answer once no app's start is under way: %v", err)
	}
	// Each start ends alone, and once: Claude's desktop app's start for a to-do reports its session (started), and its
	// to-do's link names it again, while another start on that computer is still under way.
	s.OwnerStarting(assistantwire.AgentStartParams{MachineID: "mac", Start: "desk", Params: map[string]any{"todo_id": "todo-1"}})
	s.OwnerStarting(assistantwire.AgentStartParams{MachineID: "mac", Start: "codex"})
	s.OwnerStartEnded(assistantwire.StartEnded{MachineID: "mac", OK: true, Start: "desk", Started: &assistantwire.StartedSession{SessionID: "desk-1"}})
	s.OwnerLinked(assistantwire.TodoLinkParams{TodoID: "todo-1", MachineID: "mac", SessionID: "desk-1", Started: true, Start: "desk"})
	if err := visitor("under-the-codex"); err == nil || len(*h.stopped) != 4 {
		t.Errorf("an answer while another app's start was under way, once the first was reported twice: %v, stopped %v", err, *h.stopped)
	}
	s.OwnerStartEnded(assistantwire.StartEnded{MachineID: "mac", OK: true, Start: "codex", Result: &assistantwire.AgentStartResult{SessionID: "codex-1"}})
	for _, id := range []string{"desk-1", "codex-1"} {
		if err := visitor(id); err == nil || !strings.Contains(err.Error(), "already known") || len(*h.stopped) != 4 {
			t.Errorf("an answer under %s: %v, stopped %v", id, err, *h.stopped)
		}
	}
	// A to-do's start ends without saying its id: under way until its to-do's link names it.
	s.OwnerStarting(assistantwire.AgentStartParams{MachineID: "mac", Start: "todo", Params: map[string]any{"todo_id": "todo-2"}})
	s.OwnerStartEnded(assistantwire.StartEnded{MachineID: "mac", OK: true, Start: "todo"})
	if err := visitor("todo-start"); err == nil || len(*h.stopped) != 5 {
		t.Errorf("an answer while a to-do's start had ended without its id: %v, stopped %v", err, *h.stopped)
	}
	s.OwnerLinked(assistantwire.TodoLinkParams{MachineID: "mac", SessionID: "todo-start", Started: true, Start: "todo"})
	if err := visitor("after-the-todo"); err != nil {
		t.Errorf("an answer once the to-do's start was linked: %v", err)
	}
	// A report naming no start (an older hub's; a held start's link, reconciled late) ends the one start under way
	// there that names none, only when there is no other and its session names no start yet; a start the hub named it
	// never ends. Those it cannot end stay under way until ownerStartingFor.
	s.OwnerStarting(assistantwire.AgentStartParams{MachineID: "mac"})
	s.OwnerStartEnded(assistantwire.StartEnded{MachineID: "mac", OK: true, Started: &assistantwire.StartedSession{SessionID: "old-hub-1"}})
	if err := visitor("after-the-old-hub"); err != nil {
		t.Errorf("an answer once an older hub's only start was reported: %v", err)
	}
	s.OwnerStarting(assistantwire.AgentStartParams{MachineID: "mac"})
	s.OwnerLinked(assistantwire.TodoLinkParams{MachineID: "mac", SessionID: "old-hub-1", Started: true}) // the first's link, again
	if err := visitor("under-the-second"); err == nil || len(*h.stopped) != 6 {
		t.Errorf("an answer while an older hub's second start was under way, once the first's link came: %v, stopped %v", err, *h.stopped)
	}
	s.OwnerStarting(assistantwire.AgentStartParams{MachineID: "mac"})
	s.OwnerStartEnded(assistantwire.StartEnded{MachineID: "mac", OK: true, Result: &assistantwire.AgentStartResult{SessionID: "old-hub-2"}})
	s.starts.Owners = nil
	s.OwnerStarting(assistantwire.AgentStartParams{MachineID: "mac", Start: "named"})
	s.OwnerLinked(assistantwire.TodoLinkParams{MachineID: "mac", SessionID: "held-late", Started: true})
	if err := visitor("under-the-named"); err == nil || len(*h.stopped) != 7 {
		t.Errorf("an answer while a start the hub named was under way, once a link naming none came: %v, stopped %v", err, *h.stopped)
	}
	// One past ownerStartingFor is under way no more, and goes before a report picks the one it ends.
	s.starts.Owners = map[int]ownerStart{1: {Machine: "mac", At: time.Now().Add(-ownerStartingFor - time.Minute), Hub: true}}
	s.OwnerStarting(assistantwire.AgentStartParams{MachineID: "mac"})
	s.OwnerStartEnded(assistantwire.StartEnded{MachineID: "mac", OK: true, Result: &assistantwire.AgentStartResult{SessionID: "old-hub-3"}})
	if err := visitor("after-the-stale"); err != nil || len(s.starts.Owners) != 0 {
		t.Errorf("an answer once an older hub's start was reported beside a stale one: %v, under way %v", err, s.starts.Owners)
	}
	// A branch, side chat or cleared session the hub makes once agents.forks lets it (start): under way until its end
	// names it.
	fork := func(start assistantwire.StartKey, forks bool) bool {
		return s.OwnerForks(assistantwire.AgentForksParams{SessionRef: assistantwire.SessionRef{MachineID: "mac", SessionID: "owner-agent"},
			Start: start}, forks)
	}
	if !fork("", true) || fork("refused", false) {
		t.Error("agents.forks was not answered as asked")
	}
	if err := visitor("no-fork"); err != nil {
		t.Errorf("an answer while no fork was let start: %v", err)
	}
	fork("fork", true)
	if err := visitor("unknown-under-a-fork"); err == nil || len(*h.stopped) != 8 {
		t.Errorf("an answer while a fork was under way: %v, stopped %v", err, *h.stopped)
	}
	s.OwnerStartEnded(assistantwire.StartEnded{MachineID: "mac", OK: true, Start: "fork", Result: &assistantwire.AgentStartResult{SessionID: "branch-1"}})
	// The session a to-do's message went to (the thread a waiting Codex's first message began) is named too.
	s.OwnerLinked(assistantwire.TodoLinkParams{MachineID: "mac", SessionID: "codex-thread"})
	for _, id := range []string{"branch-1", "codex-thread"} {
		if err := visitor(id); err == nil || !strings.Contains(err.Error(), "already known") || len(*h.stopped) != 8 {
			t.Errorf("an answer under %s: %v, stopped %v", id, err, *h.stopped)
		}
	}
	if err := visitor("after-the-fork"); err != nil {
		t.Errorf("an answer once the fork was reported: %v", err)
	}
	// A conversation's next segment (assistant.segment.prepare, a call KeepStart does not read) is a start under way
	// until it answers, under the id it answers; another call is none.
	s.Starting("mac", "session.send")(nil, nil)
	if err := visitor("no-segment"); err != nil {
		t.Errorf("an answer while no segment was under way: %v", err)
	}
	ended := s.Starting("mac", "assistant.segment.prepare")
	if err := visitor("unknown-under-a-segment"); err == nil || len(*h.stopped) != 9 {
		t.Errorf("an answer while a segment was under way: %v, stopped %v", err, *h.stopped)
	}
	res, err := json.RawMessage(`{"session_id":"segment-2"}`), error(nil)
	if ended(&res, &err); err != nil || string(res) != `{"session_id":"segment-2"}` {
		t.Errorf("the segment's answer: %s %v", res, err)
	}
	if err := visitor("segment-2"); err == nil || !strings.Contains(err.Error(), "already known") || len(*h.stopped) != 9 {
		t.Errorf("an answer under the segment's session: %v, stopped %v", err, *h.stopped)
	}
	if err := visitor("after-the-segment"); err != nil {
		t.Errorf("an answer once the segment answered: %v", err)
	}
	// Found only by its id: a visitor's start (kept theirs), or while the books cannot be read.
	for id, only := range map[string]bool{"node-picked": true, "owner-codex-2": false, "": false} {
		if got := s.AdoptsOnlyByID(ctx, id); got != only {
			t.Errorf("AdoptsOnlyByID(%q) = %v, want %v", id, got, only)
		}
	}
	flaky := &flakyStore{testStore: h.store, down: true}
	down := &Service{}
	down.Bind(storeHost{*h, flaky})
	if !down.AdoptsOnlyByID(ctx, "anything") {
		t.Error("a lost answer's start is guessed while the books cannot be read")
	}
}

// ownerBookDown is a store whose owner's book cannot be read while down.
type ownerBookDown struct {
	*testStore
	down bool
}

func (o *ownerBookDown) Setting(ctx context.Context, key string, out any) (bool, error) {
	if o.down && key == ownersKey {
		return false, errLost
	}
	return o.testStore.Setting(ctx, key, out)
}

// What of the owner's starts KeepAnswer goes by is saved, so a manager that restarts still knows it: an owner's start
// under way on a computer (until ownerStartingFor), the ids starts were given or answered under, and the sessions
// stopped as a visitor's start's answer. A computer none was sent to has none under way. While the owner's book cannot
// be read, a visitor's start answered under another id is stopped and refused anywhere; what is noted meanwhile is kept
// and saved once it reads.
func TestOwnersStartsOutliveARestart(t *testing.T) {
	ctx := context.Background()
	store, stopped, ids := &ownerBookDown{testStore: &testStore{}}, &[]string{}, 0
	base := &testHost{store: store.testStore}
	base.nextSessionID = func() string { ids++; return fmt.Sprint("given-", ids) }
	boot := func() *Service { // the manager (re)started
		h := storeHost{stopHost{testHost: base, stopped: stopped}, store}
		s := &Service{newID: h.allocSessionID}
		s.Bind(h)
		return s
	}
	runs := func(context.Context, string, string) (string, string, bool) { return "claude", "", false }
	nothing := func(context.Context, string) (func(string) (bool, error), error) {
		return func(string) (bool, error) { return false, nil }, nil
	}
	visitor := func(s *Service, machine, id string) error { // a visitor's start on machine, answered under id
		t.Helper()
		p := map[string]any{"launcher": "claude"}
		root, known, err := s.KeepStart(ctx, "full", "", machine, "session.start", p, runs, nothing)
		if err != nil {
			t.Fatalf("a visitor's start: %v", err)
		}
		_, err = s.KeepAnswer(ctx, root, machine, "session.start", p, json.RawMessage(fmt.Sprintf(`{"session_id":%q}`, id)), nil, known)
		return err
	}
	s := boot()
	s.OwnerStarting(assistantwire.AgentStartParams{MachineID: "mac", Start: "across"}) // an app's start, then the manager restarts
	_, answered, _ := s.KeepStart(ctx, "", "", "mini", "session.start", map[string]any{}, runs, nothing)
	_ = answered // the manager's own, whose call the restart ends
	s = boot()
	for _, machine := range []string{"mac", "mini"} {
		if err := visitor(s, machine, "across-"+machine); err == nil || !strings.Contains(err.Error(), "had not answered yet") {
			t.Errorf("an answer on %s after a restart while an owner's start was under way there: %v", machine, err)
		}
	}
	if err := visitor(s, "other", "theirs-elsewhere"); err != nil {
		t.Errorf("an answer on a computer no owner's start was sent to, after a restart: %v", err)
	}
	s.OwnerStartEnded(assistantwire.StartEnded{MachineID: "mac", OK: true, Start: "across", Result: &assistantwire.AgentStartResult{SessionID: "across-mac"}})
	s = boot()
	if err := visitor(s, "mac", "across-mac"); err == nil || !strings.Contains(err.Error(), "already known") {
		t.Errorf("an answer under an id an app's start answered, after a restart: %v", err)
	}
	if err := visitor(s, "mac", "after-the-app"); err != nil {
		t.Errorf("an answer once the app's start answered, after a restart: %v", err)
	}
	if !s.starts.ownerAnswered(s.host, func(time.Time) int { return -1 }, "across-mini") {
		t.Error("a session stopped as a visitor's start's answer was forgotten across a restart")
	}
	store.down = true
	s = boot()
	s.OwnerStarting(assistantwire.AgentStartParams{MachineID: "studio"}) // noted while the book cannot be read
	if err := visitor(s, "other", "unread"); err == nil || !strings.Contains(err.Error(), errLost.Error()) {
		t.Errorf("an answer while the owner's book could not be read: %v", err)
	}
	store.down = false
	if err := visitor(s, "studio", "under-the-unread"); err == nil || !strings.Contains(err.Error(), "had not answered yet") {
		t.Errorf("an answer under an owner's start noted while the book could not be read: %v", err)
	}
	if err := visitor(boot(), "studio", "saved-once-read"); err == nil || !strings.Contains(err.Error(), "had not answered yet") {
		t.Errorf("an owner's start noted while the book could not be read was not saved once it read: %v", err)
	}
}

func TestStartRequestReadsATypedStart(t *testing.T) {
	type typed struct {
		Cwd      string `json:"cwd"`
		Launcher string `json:"launcher,omitempty"`
		TodoID   string `json:"todo_creation_id,omitempty"`
		Epoch    int64  `json:"epoch"`
	}
	s := &Service{}
	p := s.StartRequest(typed{Cwd: "/w", Launcher: "codex", TodoID: "todo_v", Epoch: 1<<62 + 1}, true)
	if p["launcher"] != "codex" || p["todo_creation_id"] != "todo_v" || fmt.Sprint(p["epoch"]) != fmt.Sprint(int64(1<<62+1)) {
		t.Errorf("a typed start read as %v", p)
	}
	m := map[string]any{"launcher": "claude"}
	if got := s.StartRequest(m, true); got == nil || fmt.Sprintf("%p", got) != fmt.Sprintf("%p", m) {
		t.Errorf("a map was read as %v", got)
	}
	if s.StartRequest(typed{Cwd: "/w"}, false) != nil || s.StartRequest(func() {}, true) != nil || s.StartRequest(nil, true) != nil {
		t.Error("a call that starts nothing, or a request that cannot be read, was read")
	}
}

// A session a start is answered under carries on a conversation when its row names it under other ids (an engine
// switch's earlier legs, its aliases): no session a start made. While a switch to another engine waits or is under way
// on the computer, or its sessions cannot be listed, whose a new id is cannot be told. VisitorOf walks the same ids.
func TestCarriesAndCameFrom(t *testing.T) {
	switched := proto.Session{SessionID: "codex-2"}
	switched.SetEngineHistory([]proto.EngineLeg{{SessionID: "claude-1", Agent: "claude"}})
	aliased := proto.Session{SessionID: "agy-pane"}
	aliased.SetAliases([]string{"agy-conv"})
	waiting := proto.Session{SessionID: "claude-3"}
	waiting.SetPendingChanges(&proto.PendingSwitch{Launcher: "codex", Agent: "codex"}, nil)
	sameEngine := proto.Session{SessionID: "claude-4"}
	sameEngine.SetPendingChanges(&proto.PendingSwitch{Launcher: "claude-work"}, nil)
	s := &Service{}
	for _, c := range []struct {
		rows    []proto.Session
		read    bool
		id      string
		carried bool
		err     string
	}{
		{[]proto.Session{switched, aliased, sameEngine}, true, "codex-2", true, ""},
		{[]proto.Session{switched, aliased}, true, "agy-conv", true, ""},
		{[]proto.Session{switched, aliased}, true, "agy-pane", true, ""},
		{[]proto.Session{switched, sameEngine, {SessionID: "fresh"}}, true, "fresh", false, ""},
		{[]proto.Session{switched, waiting}, true, "fresh", false, "had not answered yet"},
		{nil, false, "fresh", false, "could not be listed"},
	} {
		carried, err := s.Carries(c.rows, c.read)(c.id)
		if carried != c.carried || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("Carries(%d rows, read %v)(%s) = %v, %v; want %v, %q", len(c.rows), c.read, c.id, carried, err, c.carried, c.err)
		}
	}
	got := CameFrom("mac", aliased)
	switched.SetAliases([]string{"codex-2-old"})
	got = append(got, CameFrom("mac", switched)...)
	want := [][2]string{{"mac", ""}, {"mac", "agy-conv"}, {"mac", ""}, {"mac", "claude-1"}, {"mac", "codex-2-old"}}
	if !slices.Equal(got, want) {
		t.Errorf("CameFrom = %v, want %v", got, want)
	}
}
