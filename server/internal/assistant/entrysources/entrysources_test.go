package entrysources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ledgerStore is the manager database's ledger on a MemStore: the entries a lookup finds, every append whole and in
// order, and every lookup, list and behavior event it was asked for, in order.
type ledgerStore struct {
	*platformtest.MemStore
	kept        map[string]proto.AssistantEntry // what AssistantEntry finds, by id
	getErr      error                           // what AssistantEntry answers instead
	appendErrAt int                             // the append (1-based) that fails; 0 for none
	behaviorErr error
	appended    []proto.AssistantEntry
	asked       []string // "get <id>", "list", "behavior <machine> <session> <card> <actor>"
}

var appendedAt = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// AppendAssistantEntry keeps e and answers it stamped, as the database does.
func (s *ledgerStore) AppendAssistantEntry(_ context.Context, e proto.AssistantEntry) (proto.AssistantEntry, error) {
	s.appended = append(s.appended, e)
	if s.appendErrAt == len(s.appended) {
		return proto.AssistantEntry{}, errors.New("append failed")
	}
	e.At = appendedAt
	return e, nil
}

// ListAssistantEntries is not the component's to call: the ledger's list goes through Host.ListEntries.
func (s *ledgerStore) ListAssistantEntries(context.Context, proto.AssistantEntriesParams, bool) (proto.AssistantEntriesResult, error) {
	s.asked = append(s.asked, "list")
	return proto.AssistantEntriesResult{}, errors.New("not the component's")
}

func (s *ledgerStore) AssistantEntry(_ context.Context, id string) (proto.AssistantEntry, error) {
	s.asked = append(s.asked, "get "+id)
	if s.getErr != nil {
		return proto.AssistantEntry{}, s.getErr
	}
	e, ok := s.kept[id]
	if !ok {
		return proto.AssistantEntry{}, errors.New("no such entry")
	}
	return e, nil
}

func (s *ledgerStore) RecordAskBehavior(_ context.Context, machine, session, card, actor string) error {
	s.asked = append(s.asked, strings.Join([]string{"behavior", machine, session, card, actor}, " "))
	return s.behaviorErr
}

// todoRow is a to-do as the book has it: what CardTodoScope answers.
type todoRow struct{ project, supervisor, direction string }

// fakeHost is the root's side: the settings, the guests, the to-do book, the leaders, the sessions, the ledger's list
// and the memory recall, each a value a test sets. It records every call but Store's, in order, with its arguments.
// RecallMemory and JournalMemory record each entry by its id (JournalMemory with its extension), marked "and more"
// when the entry carries any other field.
type fakeHost struct {
	query     RecallQuery
	project   string
	store     platform.Store
	owner     string
	guest     bool
	guestErr  error
	outward   bool
	active    map[[2]string]string // the to-do active in a machine's conversation
	todos     map[string]todoRow
	leaders   map[string]bool
	bound     map[string]string // a leader's bound project's slug
	sessions  map[[2]string]proto.Session
	page      proto.AssistantEntriesResult // what ListEntries answers
	listErr   error
	recall    func([]proto.AssistantEntry) []proto.AssistantEntry // RecallMemory; nil gives the page as it is
	extension []proto.AssistantEntry                              // what RecallExtensionMemory answers
	calls     []string
}

func (h *fakeHost) call(format string, args ...any) {
	h.calls = append(h.calls, fmt.Sprintf(format, args...))
}

func (h *fakeHost) Store() platform.Store { return h.store }
func (h *fakeHost) Logf(format string, args ...any) {
	h.call("Logf %s", fmt.Sprintf(format, args...))
}
func (h *fakeHost) Session(_ context.Context, machine, id string) (proto.Session, bool) {
	h.call("Session %s %s", machine, id)
	s, ok := h.sessions[[2]string{machine, id}]
	return s, ok
}
func (h *fakeHost) OwnerMachine(context.Context) string { h.call("OwnerMachine"); return h.owner }
func (h *fakeHost) Guest(_ context.Context, machine, session string) (bool, error) {
	h.call("Guest %s %s", machine, session)
	return h.guest, h.guestErr
}
func (h *fakeHost) OutwardReader(context.Context) bool { h.call("OutwardReader"); return h.outward }
func (h *fakeHost) CardTodoScope(_ context.Context, todo, machine, session string) (string, string, string, string) {
	h.call("CardTodoScope %q %s %s", todo, machine, session)
	if todo == "" {
		todo = h.active[[2]string{machine, session}]
	}
	if todo == "" {
		return "", "", "", ""
	}
	t, ok := h.todos[todo]
	if !ok {
		return todo, "", "", ""
	}
	return todo, t.project, t.supervisor, t.direction
}
func (h *fakeHost) IsLeader(_ context.Context, conversation string) bool {
	h.call("IsLeader %s", conversation)
	return h.leaders[conversation]
}
func (h *fakeHost) LeaderBoundProject(_ context.Context, session string) (string, string) {
	h.call("LeaderBoundProject %s", session)
	return h.bound[session], "name of " + h.bound[session]
}
func (h *fakeHost) ListEntries(_ context.Context, p proto.AssistantEntriesParams, personal bool) (proto.AssistantEntriesResult, error) {
	raw, _ := json.Marshal(p)
	h.call("ListEntries %s %t", raw, personal)
	return h.page, h.listErr
}
func (h *fakeHost) RecallMemory(_ context.Context, session string, entries []proto.AssistantEntry) []proto.AssistantEntry {
	h.call("RecallMemory %s %v", session, itemsOf(entries))
	if h.recall == nil {
		return entries
	}
	return h.recall(entries)
}
func (h *fakeHost) RecallExtensionMemory(_ context.Context, machine, session, project string, q RecallQuery) []proto.AssistantEntry {
	h.query, h.project = q, project
	h.call("RecallExtensionMemory %s %s %q %q", machine, session, project, q.Tag())
	return h.extension
}
func (h *fakeHost) JournalMemory(_ context.Context, session, role, scene string, entries []proto.AssistantEntry) {
	var delivered []string
	for _, e := range entries {
		item := string(e.ID) + "/" + e.MemoryExtension
		if !reflect.DeepEqual(e, proto.AssistantEntry{ID: e.ID, MemoryExtension: e.MemoryExtension}) {
			item += " and more"
		}
		delivered = append(delivered, item)
	}
	h.call("JournalMemory %s %q %s %v", session, role, scene, delivered)
}

// itemsOf is each entry's id, marked "and more" when the entry carries any other field.
func itemsOf(entries []proto.AssistantEntry) []string {
	items := []string{}
	for _, e := range entries {
		item := string(e.ID)
		if !reflect.DeepEqual(e, proto.AssistantEntry{ID: e.ID}) {
			item += " and more"
		}
		items = append(items, item)
	}
	return items
}

// rig is the component on a fake Host over a ledger, the owner's machine "box".
type rig struct {
	c     *Component
	host  *fakeHost
	store *ledgerStore
}

func newRig() *rig {
	st := &ledgerStore{MemStore: &platformtest.MemStore{}}
	h := &fakeHost{store: st, owner: "box"}
	return &rig{c: New(h), host: h, store: st}
}

func wantCalls(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if want == nil {
		want = []string{}
	}
	if got == nil {
		got = []string{}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s:\n got %q\nwant %q", what, got, want)
	}
}

var createdAt = time.Date(2026, 12, 8, 12, 0, 0, 999, time.UTC)

// expiry is createdAt, to the microsecond, and fourteen days.
var expiry = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

func releaseCard() proto.Interaction {
	yes := true
	return proto.Interaction{ID: "card-1", MachineID: "box", SessionID: "conv-main", Kind: proto.IxQuestion, CreatedAt: createdAt,
		Reversible: &yes, Questions: []proto.Question{
			{Question: "Which release path?", Options: []proto.QuestionOption{{Label: "Stage"}, {Label: "Release"}}},
			{Question: "Which checks?", MultiSelect: true, Options: []proto.QuestionOption{{Label: "Unit"}, {Label: "Race"}}},
			{Question: "Not answered?", Options: []proto.QuestionOption{{Label: "Yes"}}},
			{Question: "Answered blank?", Options: []proto.QuestionOption{{Label: "Yes"}}},
		}}
}

func TestCardDecisionsWriteEachAnsweredQuestionAsTheOwnersDecision(t *testing.T) {
	r := newRig()
	r.host.sessions = map[[2]string]proto.Session{{"box", "conv-main"}: {SessionID: "conv-main", Space: "finance"}}
	answer := proto.Resolution{Reason: "Keep a way back.", Answers: map[string]string{
		"Which release path?": "Stage", "Which checks?": "Unit, Race", "Answered blank?": "  "}}
	if err := r.c.CardDecisions(context.Background(), releaseCard(), answer, "resolved"); err != nil {
		t.Fatal(err)
	}
	yes := true
	entry := func(id, question, answer string, options, selected, rejected []string) proto.AssistantEntry {
		return proto.AssistantEntry{ID: proto.AssistantEntryID(id), Type: "decision", Text: question + ": " + answer, Quote: answer,
			OriginSpace: "finance", Source: proto.AssistantEntrySource{Machine: "box", Session: "conv-main", Card: "card-1"},
			Scope:     proto.AssistantEntryScope{Executor: "system", Machine: []string{"box"}, Personal: true},
			ExpiresAt: expiry, Trust: "user_verbatim", By: "user", Status: "active",
			Decision: &proto.AssistantEntryDecision{Options: options, Selected: selected, Rejected: rejected,
				Reason: "Keep a way back.", Reversible: &yes}}
	}
	want := []proto.AssistantEntry{
		// The ids are the card's, the same for the same card and question, so a replay appends nothing new.
		entry("entry_a6991dc048037068a5197e5c09bc4545", "Which release path?", "Stage",
			[]string{"Stage", "Release"}, []string{"Stage"}, []string{"Release"}),
		// A multi-selection or free answer is kept as it is, one more option, and nothing is rejected.
		entry("entry_ec10882b087181e8760206b7d080dbdf", "Which checks?", "Unit, Race",
			[]string{"Unit", "Race", "Unit, Race"}, []string{"Unit, Race"}, []string{}),
	}
	if !reflect.DeepEqual(r.store.appended, want) {
		t.Fatalf("appended:\n got %+v\nwant %+v", r.store.appended, want)
	}
	wantCalls(t, "ledger", r.store.asked, "behavior box conv-main card-1 owner")
	wantCalls(t, "host", r.host.calls, "Guest box conv-main",
		`CardTodoScope "" box conv-main`, "IsLeader conv-main", "Session box conv-main",
		`CardTodoScope "" box conv-main`, "IsLeader conv-main", "Session box conv-main")
}

func TestCardDecisionsWriteOnlyTheOwnersResolvedAnswers(t *testing.T) {
	answered := proto.Resolution{Answers: map[string]string{"Which release path?": "Stage"}}
	for _, tc := range []struct {
		name     string
		edit     func(r *rig, ix *proto.Interaction, res *proto.Resolution, status *string)
		appended int
		ledger   []string // the ledger's lookups and behavior events
		host     []string
	}{
		{"no ledger", func(r *rig, _ *proto.Interaction, _ *proto.Resolution, _ *string) { r.host.store = nil }, 0, nil, nil},
		{"a store without the ledger", func(r *rig, _ *proto.Interaction, _ *proto.Resolution, _ *string) {
			r.host.store = &platformtest.MemStore{}
		}, 0, nil, nil},
		{"an approval", func(_ *rig, ix *proto.Interaction, _ *proto.Resolution, _ *string) { ix.Kind = proto.IxPermission }, 0, nil, nil},
		{"a secret", func(_ *rig, ix *proto.Interaction, _ *proto.Resolution, _ *string) { ix.Secret = true }, 0, nil, nil},
		{"a form", func(_ *rig, ix *proto.Interaction, _ *proto.Resolution, _ *string) {
			ix.Fields = []proto.Field{{Key: "amount"}}
		}, 0, nil, nil},
		{"dismissed", func(_ *rig, _ *proto.Interaction, res *proto.Resolution, _ *string) { res.Dismiss = true }, 0, nil, nil},
		{"cancelled", func(_ *rig, _ *proto.Interaction, res *proto.Resolution, _ *string) { res.Cancel = true }, 0, nil, nil},
		{"expired unanswered", func(_ *rig, _ *proto.Interaction, _ *proto.Resolution, status *string) { *status = "expired" }, 0, nil, nil},
		{"failed", func(_ *rig, _ *proto.Interaction, _ *proto.Resolution, status *string) { *status = "failed" }, 0, nil, nil},
		// An expired card's default answer is an answer event, never the owner's decision.
		{"expired with the default", func(_ *rig, _ *proto.Interaction, res *proto.Resolution, status *string) {
			*status, res.AnsweredBy = "expired", proto.AnsweredByDefault
		}, 0, []string{"behavior box conv-main card-1 default"}, []string{"Guest box conv-main"}},
		{"answered by the assistant", func(_ *rig, _ *proto.Interaction, res *proto.Resolution, _ *string) {
			res.AnsweredBy = proto.AnsweredByAssistant
		}, 0, []string{"behavior box conv-main card-1 agent"}, []string{"Guest box conv-main"}},
		{"answered at the terminal", func(_ *rig, _ *proto.Interaction, res *proto.Resolution, _ *string) {
			res.AnsweredBy = proto.AnsweredByTerminal
		}, 0, []string{"behavior box conv-main card-1 system"}, []string{"Guest box conv-main"}},
		{"a guest's card", func(r *rig, _ *proto.Interaction, _ *proto.Resolution, _ *string) { r.host.guest = true },
			0, nil, []string{"Guest box conv-main"}},
		// A conversation the guests cannot be told about counts as the owner's own, with the error logged.
		{"guests unreadable", func(r *rig, _ *proto.Interaction, _ *proto.Resolution, _ *string) {
			r.host.guestErr = errors.New("guests unreadable")
		}, 1, []string{"behavior box conv-main card-1 owner"}, []string{"Guest box conv-main", "Logf assistant: guests unreadable",
			`CardTodoScope "" box conv-main`, "IsLeader conv-main", "Session box conv-main"}},
		// A card without an id records no answer event; its decision is still written.
		{"no card id", func(_ *rig, ix *proto.Interaction, _ *proto.Resolution, _ *string) { ix.ID = "" },
			1, nil, []string{"Guest box conv-main", `CardTodoScope "" box conv-main`, "IsLeader conv-main", "Session box conv-main"}},
		{"no answers", func(_ *rig, _ *proto.Interaction, res *proto.Resolution, _ *string) { res.Answers = nil },
			0, nil, []string{"Guest box conv-main"}},
		// An answer event that cannot be recorded is logged and the decision is still written.
		{"answer event refused", func(r *rig, _ *proto.Interaction, _ *proto.Resolution, _ *string) {
			r.store.behaviorErr = errors.New("refused")
		}, 1, []string{"behavior box conv-main card-1 owner"}, []string{"Guest box conv-main",
			"Logf entries: could not record answer event", `CardTodoScope "" box conv-main`, "IsLeader conv-main",
			"Session box conv-main"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig()
			ix, res, status := releaseCard(), answered, "resolved"
			ix.Questions = ix.Questions[:1]
			tc.edit(r, &ix, &res, &status)
			if err := r.c.CardDecisions(context.Background(), ix, res, status); err != nil {
				t.Fatal(err)
			}
			if len(r.store.appended) != tc.appended {
				t.Fatalf("appended %+v, want %d", r.store.appended, tc.appended)
			}
			wantCalls(t, "ledger", r.store.asked, tc.ledger...)
			wantCalls(t, "host", r.host.calls, tc.host...)
		})
	}
}

func TestCardDecisionsStopAtTheFirstAppendTheLedgerRefuses(t *testing.T) {
	r := newRig()
	r.store.appendErrAt = 1
	answer := proto.Resolution{Answers: map[string]string{"Which release path?": "Stage", "Which checks?": "Unit"}}
	if err := r.c.CardDecisions(context.Background(), releaseCard(), answer, "resolved"); err == nil || err.Error() != "append failed" {
		t.Fatalf("err = %v", err)
	}
	if len(r.store.appended) != 1 {
		t.Fatalf("appended after the refusal: %+v", r.store.appended)
	}
}

func TestACardDecisionTakesItsToDoProjectDirectionAndExpiry(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name               string
		ix                 proto.Interaction
		active             string
		todo               todoRow
		leaders            []string
		projects, tags     []string
		expiresAt          time.Time
		calls              []string
		noTodoInTheBookFor bool
	}{
		{name: "the to-do the card names, supervised by a leader",
			ix:   proto.Interaction{MachineID: "box", SessionID: "conv-main", TodoID: wireids.TodoID(" todo-1 "), CreatedAt: createdAt},
			todo: todoRow{project: " alpha ", supervisor: " lead ", direction: "dir-ignored"}, leaders: []string{"lead"},
			projects: []string{"alpha"}, tags: []string{"todo:todo-1", "direction:lead"}, expiresAt: expiry,
			calls: []string{`CardTodoScope "todo-1" box conv-main`, "IsLeader lead", "IsLeader conv-main"}},
		{name: "a leader's to-do without a project takes the leader's bound project",
			ix:   proto.Interaction{MachineID: "box", SessionID: "conv-main", ToolInput: json.RawMessage(`{"todo_id":"todo-1"}`)},
			todo: todoRow{supervisor: "lead"}, leaders: []string{"lead"},
			projects: []string{"lead-project"}, tags: []string{"todo:todo-1", "direction:lead"},
			calls: []string{`CardTodoScope "todo-1" box conv-main`, "IsLeader lead", "LeaderBoundProject lead", "IsLeader conv-main"}},
		{name: "a to-do supervised by no leader keeps its own direction",
			ix:       proto.Interaction{MachineID: "box", SessionID: "conv-main", TodoID: "todo-1", ExpiresAt: createdAt},
			todo:     todoRow{project: "alpha", supervisor: "conv-other", direction: " dir-1 "},
			projects: []string{"alpha"}, tags: []string{"todo:todo-1", "direction:dir-1"}, expiresAt: expiry,
			calls: []string{`CardTodoScope "todo-1" box conv-main`, "IsLeader conv-other", "IsLeader conv-main"}},
		{name: "an unsupervised to-do without a direction",
			ix:   proto.Interaction{MachineID: "box", SessionID: "conv-main", TodoID: "todo-1"},
			todo: todoRow{project: "alpha"}, projects: []string{"alpha"}, tags: []string{"todo:todo-1"},
			calls: []string{`CardTodoScope "todo-1" box conv-main`, "IsLeader conv-main"}},
		{name: "a to-do the book does not have keeps only its tag",
			ix: proto.Interaction{MachineID: "box", SessionID: "conv-main", TodoID: "todo-gone"}, noTodoInTheBookFor: true,
			tags:  []string{"todo:todo-gone"},
			calls: []string{`CardTodoScope "todo-gone" box conv-main`, "IsLeader conv-main"}},
		{name: "a card naming no to-do takes the one active in its conversation",
			ix:     proto.Interaction{MachineID: "box", SessionID: "conv-main", ToolInput: json.RawMessage(`{"todo_id":"  "}`)},
			active: "todo-1", todo: todoRow{project: "alpha"}, projects: []string{"alpha"}, tags: []string{"todo:todo-1"},
			calls: []string{`CardTodoScope "" box conv-main`, "IsLeader conv-main"}},
		{name: "a card from a leader's conversation takes its direction and bound project",
			ix: proto.Interaction{MachineID: "box", SessionID: "lead"}, leaders: []string{"lead"},
			projects: []string{"lead-project"}, tags: []string{"direction:lead"},
			calls: []string{`CardTodoScope "" box lead`, "IsLeader lead", "LeaderBoundProject lead"}},
		{name: "a leader's card on its own to-do names the direction once and keeps the to-do's project",
			ix:   proto.Interaction{MachineID: "box", SessionID: "lead", TodoID: "todo-1", CreatedAt: createdAt},
			todo: todoRow{project: "alpha", supervisor: "lead"}, leaders: []string{"lead"},
			projects: []string{"alpha"}, tags: []string{"todo:todo-1", "direction:lead"}, expiresAt: expiry,
			calls: []string{`CardTodoScope "todo-1" box lead`, "IsLeader lead", "IsLeader lead"}},
		{name: "a card of no to-do and no leader",
			ix:    proto.Interaction{MachineID: "box", SessionID: "conv-main", ToolInput: json.RawMessage(`not json`)},
			calls: []string{`CardTodoScope "" box conv-main`, "IsLeader conv-main"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig()
			r.host.bound = map[string]string{"lead": "lead-project"}
			r.host.leaders = map[string]bool{}
			for _, l := range tc.leaders {
				r.host.leaders[l] = true
			}
			r.host.active = map[[2]string]string{{"box", tc.ix.SessionID}: tc.active}
			if !tc.noTodoInTheBookFor {
				r.host.todos = map[string]todoRow{"todo-1": tc.todo}
			}
			projects, tags, expiresAt := r.c.cardDecisionScopeAndMeta(ctx, tc.ix)
			if !slices.Equal(projects, tc.projects) || !slices.Equal(tags, tc.tags) || !expiresAt.Equal(tc.expiresAt) {
				t.Fatalf("got (%q, %q, %v), want (%q, %q, %v)", projects, tags, expiresAt, tc.projects, tc.tags, tc.expiresAt)
			}
			wantCalls(t, "host", r.host.calls, tc.calls...)
		})
	}
	if cardDecisionDefaultTTL != 14*24*time.Hour || TodoTagPrefix != "todo:" || DirectionTagPrefix != "direction:" {
		t.Fatal("the decision's expiry or its tags changed")
	}
}

func TestTheEntriesToolIsTheOwnersOwnConversationsOnly(t *testing.T) {
	for _, tc := range []struct {
		name  string
		edit  func(h *fakeHost)
		calls []string
	}{
		{"a guest", func(h *fakeHost) { h.guest = true }, []string{"Guest box conv-main"}},
		{"guests unreadable", func(h *fakeHost) { h.guestErr = errors.New("unreadable") }, []string{"Guest box conv-main"}},
		{"an outward reader", func(h *fakeHost) { h.outward = true }, []string{"Guest box conv-main", "OutwardReader"}},
	} {
		for _, name := range []string{"decisions_query", "decision_record"} {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				r := newRig()
				tc.edit(r.host)
				out, err := r.c.Tool(context.Background(), "box", "conv-main", name, json.RawMessage(`{}`))
				if out != "" || err == nil || err.Error() != "entries are only available in the owner's assistant conversations" {
					t.Fatalf("got %q, %v", out, err)
				}
				wantCalls(t, "host", r.host.calls, tc.calls...)
				wantCalls(t, "ledger", r.store.asked)
				if len(r.store.appended) != 0 {
					t.Fatalf("appended %+v", r.store.appended)
				}
			})
		}
	}
}

func invalidParams(t *testing.T, err error, method string) {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != bus.CodeInvalidParams || !strings.HasPrefix(re.Message, method+": ") {
		t.Fatalf("err = %v, want %s's invalid params", err, method)
	}
}

func TestDecisionsQueryRecallsTheLedgersDecisionsAndTheMemoryExtensions(t *testing.T) {
	ctx := context.Background()
	page := proto.AssistantEntriesResult{Entries: []proto.AssistantEntry{{ID: "e1"}, {ID: "e2"}, {ID: "e3"}}, After: "cursor-1", HasMore: true}
	extension := []proto.AssistantEntry{
		{ID: "memory_ext:m1", Text: "Prefers <short> replies & links", MemoryExtension: "notes", Type: "fact"},
		{ID: "memory_ext:m2", Text: "Works on alpha", MemoryExtension: "notes"},
	}
	r := newRig()
	r.host.page, r.host.extension = page, extension
	r.host.recall = func(es []proto.AssistantEntry) []proto.AssistantEntry { return es[1:] }
	out, err := r.c.Tool(ctx, "box", "conv-main", "decisions_query", json.RawMessage(`{"tag":"deploy","project":" Alpha ","limit":3}`))
	if err != nil {
		t.Fatal(err)
	}
	// The page is the ledger's (its cursor and has_more), less what the recall leaves out; the memory extension's
	// entries come beside it, their id and text only.
	ledger, _ := json.Marshal(proto.AssistantEntriesResult{Entries: page.Entries[1:], After: "cursor-1", HasMore: true})
	want := strings.TrimSuffix(string(ledger), "}") + `,"memory":[{"id":"memory_ext:m1","text":"Prefers \u003cshort\u003e replies \u0026 links"},` +
		`{"id":"memory_ext:m2","text":"Works on alpha"}]}`
	if out != want {
		t.Fatalf("answer\n got %s\nwant %s", out, want)
	}
	wantCalls(t, "host", r.host.calls, "Guest box conv-main", "OutwardReader", "OwnerMachine",
		`ListEntries {"limit":3,"tag":"deploy","project":" Alpha ","type":"decision"} true`,
		"RecallMemory conv-main [e1 e2 e3]",
		`RecallExtensionMemory box conv-main " Alpha " "deploy"`,
		`JournalMemory conv-main "" recall [memory_ext:m1/notes memory_ext:m2/notes]`)
	wantCalls(t, "ledger", r.store.asked)
}

func TestDecisionsQueryLeavesTheMemoryExtensionOutWhereItHasNoPlace(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, machine, args string
		recalled            []proto.AssistantEntry
		omitted             string
		calls               []string
	}{
		{name: "another machine reads no personal entries and no memory", machine: "laptop", args: `{}`,
			calls: []string{"OwnerMachine", `ListEntries {"type":"decision"} false`, "RecallMemory conv-main []"}},
		{name: "no machine", machine: "", args: `{}`,
			calls: []string{`ListEntries {"type":"decision"} false`, "RecallMemory conv-main []"}},
		{name: "a later page", machine: "box", args: `{"after":"cursor-1"}`,
			calls: []string{"OwnerMachine", `ListEntries {"after":"cursor-1","type":"decision"} true`, "RecallMemory conv-main []"}},
		{name: "who wrote it", machine: "box", args: `{"by":"user"}`, omitted: "ledger_filters",
			calls: []string{"OwnerMachine", `ListEntries {"by":"user","type":"decision"} true`, "RecallMemory conv-main []"}},
		{name: "how far it is trusted", machine: "box", args: `{"trust":"inferred"}`, omitted: "ledger_filters",
			calls: []string{"OwnerMachine", `ListEntries {"trust":"inferred","type":"decision"} true`, "RecallMemory conv-main []"}},
		{name: "a status but active", machine: "box", args: `{"status":"wrong"}`, omitted: "ledger_filters",
			calls: []string{"OwnerMachine", `ListEntries {"status":"wrong","type":"decision"} true`, "RecallMemory conv-main []"}},
		// The active status is what the extension's entries are, so it recalls them; an empty recall is no memory.
		{name: "active", machine: "box", args: `{"status":"active"}`,
			calls: []string{"OwnerMachine", `ListEntries {"status":"active","type":"decision"} true`, "RecallMemory conv-main []",
				`RecallExtensionMemory box conv-main "" ""`}},
		{name: "nothing recalled", machine: "box", args: `{}`, recalled: []proto.AssistantEntry{},
			calls: []string{"OwnerMachine", `ListEntries {"type":"decision"} true`, "RecallMemory conv-main []",
				`RecallExtensionMemory box conv-main "" ""`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig()
			r.host.extension = tc.recalled
			out, err := r.c.Tool(ctx, tc.machine, "conv-main", "decisions_query", json.RawMessage(tc.args))
			if err != nil {
				t.Fatal(err)
			}
			want := `{"entries":[],"after":"","has_more":false}`
			if tc.omitted != "" {
				want = `{"entries":[],"after":"","has_more":false,"memory_omitted":"` + tc.omitted + `"}`
			}
			if out != want {
				t.Fatalf("answer %s, want %s", out, want)
			}
			wantCalls(t, "host", r.host.calls, append([]string{"Guest " + tc.machine + " conv-main", "OutwardReader"}, tc.calls...)...)
		})
	}
}

func TestDecisionsQueryRefusesWhatTheLedgerRefuses(t *testing.T) {
	ctx := context.Background()
	r := newRig()
	_, err := r.c.Tool(ctx, "box", "conv-main", "decisions_query", json.RawMessage(`{"tags":"deploy"}`))
	invalidParams(t, err, "decisions_query")
	wantCalls(t, "host", r.host.calls, "Guest box conv-main", "OutwardReader")

	r = newRig()
	r.host.listErr = errors.New("entries require the manager database")
	if out, err := r.c.Tool(ctx, "box", "conv-main", "decisions_query", nil); out != "" || err != r.host.listErr {
		t.Fatalf("got %q, %v", out, err)
	}
	wantCalls(t, "host", r.host.calls, "Guest box conv-main", "OutwardReader", "OwnerMachine",
		`ListEntries {"type":"decision"} true`)
}

func decisionArgs(extra string) json.RawMessage {
	return json.RawMessage(`{"entry":{"text":"Stage the example release.","decision":{"options":["Stage","Release"],` +
		`"selected":["Stage"],"rejected":["Release"],"reason":"Keep a way back."}` + extra + `}}`)
}

func TestDecisionRecordWritesTheModelsDecisionAndTheQuotesItCites(t *testing.T) {
	ctx := context.Background()
	r := newRig()
	r.host.sessions = map[[2]string]proto.Session{
		{"box", "conv-main"}: {SessionID: "conv-main"},
		{"box", "conv-src"}:  {SessionID: "conv-src", Space: "health"},
	}
	args := json.RawMessage(`{"entry":{"id":"from-the-model","by":"user","trust":"user_verbatim","status":"wrong","ext_id":"x",` +
		`"text":"Stage the example release.","decision":{"options":["Stage","Release"],"selected":["Stage"],"rejected":["Release"]},` +
		`"origin_space":"general"},` +
		`"user_quotes":[{"quote":"Use the example workflow.","source":{"machine":"box","session":"conv-main","msg_uuid":"message-1"},` +
		`"trust":"user_verbatim","by":"agent","status":"wrong","supersedes":"entry_x","ext_id":"y","origin_space":"general"},` +
		`{"type":"preference","text":"Short replies.","quote":"keep it short","source":{"machine":"box","session":"conv-src","msg_uuid":"message-2"},` +
		`"scope":{"executor":"any","personal":true}}]}`)
	out, err := r.c.Tool(ctx, "box", "conv-main", "decision_record", args)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.store.appended) != 3 {
		t.Fatalf("appended %+v", r.store.appended)
	}
	decision := r.store.appended[0]
	// The server decides who wrote it, how far it is trusted, its state and its space; the model does not. Its id is
	// the hash of the machine, the conversation and the whole normalized request.
	wantDecision := proto.AssistantEntry{ID: "entry_069afb927967edab8c408d31248e1e0c", Type: "decision", Text: "Stage the example release.", By: "agent",
		Trust: "agent", Status: "active", Category: []string{}, RelayedVia: []string{}, Tag: []string{},
		Source: proto.AssistantEntrySource{Machine: "box", Session: "conv-main"},
		Scope:  proto.AssistantEntryScope{Executor: "assistant", Machine: []string{}, Project: []string{}},
		Decision: &proto.AssistantEntryDecision{Options: []string{"Stage", "Release"}, Selected: []string{"Stage"},
			Rejected: []string{"Release"}}}
	if !reflect.DeepEqual(decision, wantDecision) {
		t.Fatalf("decision\n got %+v\nwant %+v", decision, wantDecision)
	}
	wantQuotes := []proto.AssistantEntry{
		// A quote the model cites is the user's words, inferred until its message verifies it, a fact by default.
		{ID: "entry_0f67f30817d0828e876adcc1c0824998", Type: "fact", Text: "Use the example workflow.", Quote: "Use the example workflow.",
			Source: proto.AssistantEntrySource{Machine: "box", Session: "conv-main", Message: "message-1"},
			Scope:  proto.AssistantEntryScope{Executor: "assistant"}, By: "user", Trust: "inferred", Status: "active"},
		// A quote from another conversation takes that conversation's space; the owner's machine may write a personal one.
		{ID: proto.AssistantEntryID(entrySourceID("quote", "box", "conv-src", "message-2", "keep it short")), Type: "preference",
			Text: "Short replies.", Quote: "keep it short", OriginSpace: "health",
			Source: proto.AssistantEntrySource{Machine: "box", Session: "conv-src", Message: "message-2"},
			Scope:  proto.AssistantEntryScope{Executor: "any", Personal: true}, By: "user", Trust: "inferred", Status: "active"},
	}
	if !reflect.DeepEqual(r.store.appended[1:], wantQuotes) {
		t.Fatalf("quotes\n got %+v\nwant %+v", r.store.appended[1:], wantQuotes)
	}
	stamped := decision
	stamped.At = appendedAt
	raw, _ := json.Marshal(map[string]any{"entry": stamped})
	if out != string(raw) {
		t.Fatalf("answer %s, want %s", out, raw)
	}
	// The second quote is personal, so the owner's machine is asked for it alone; each space is read when it is needed.
	wantCalls(t, "host", r.host.calls, "Guest box conv-main", "OutwardReader", "Session box conv-main", "OwnerMachine",
		"Session box conv-main", "Session box conv-src", "Session box conv-main")
	wantCalls(t, "ledger", r.store.asked)

	// The same request again is the same decision, so the ledger's idempotent append keeps one.
	again := newRig()
	again.host.sessions = r.host.sessions
	if _, err := again.c.Tool(ctx, "box", "conv-main", "decision_record", args); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again.store.appended, r.store.appended) {
		t.Fatalf("replay appended %+v, first %+v", again.store.appended, r.store.appended)
	}
	other := newRig()
	if _, err := other.c.Tool(ctx, "box", "conv-other", "decision_record", decisionArgs("")); err != nil {
		t.Fatal(err)
	}
	if other.store.appended[0].ID == decision.ID {
		t.Fatal("two requests share a decision id")
	}
}

func TestDecisionRecordTakesTheConversationsOwnSpaceFirst(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		sessions map[[2]string]proto.Session
		source   string
		space    string
		calls    []string
	}{
		{"the recording conversation's space", map[[2]string]proto.Session{
			{"box", "conv-space"}: {Space: "finance"}, {"box", "conv-src"}: {Space: "health"}},
			`,"source":{"machine":"box","session":"conv-src"}`, "finance", []string{"Session box conv-space"}},
		{"the source conversation's space", map[[2]string]proto.Session{{"box", "conv-src"}: {Space: "health"}},
			`,"source":{"machine":"box","session":"conv-src"}`, "health", []string{"Session box conv-space", "Session box conv-src"}},
		{"the conversation itself, in no space", map[[2]string]proto.Session{{"box", "conv-space"}: {}},
			``, "", []string{"Session box conv-space"}},
		{"a source not found", nil,
			`,"source":{"machine":"laptop","session":"conv-src"}`, "", []string{"Session box conv-space", "Session laptop conv-src"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig()
			r.host.sessions = tc.sessions
			if _, err := r.c.Tool(ctx, "box", "conv-space", "decision_record", decisionArgs(tc.source)); err != nil {
				t.Fatal(err)
			}
			if got := r.store.appended[0].OriginSpace; got != tc.space {
				t.Fatalf("space %q, want %q", got, tc.space)
			}
			wantCalls(t, "host", r.host.calls, append([]string{"Guest box conv-space", "OutwardReader"}, tc.calls...)...)
		})
	}
}

func TestDecisionRecordRefusesBeforeItWrites(t *testing.T) {
	ctx := context.Background()
	quotes := make([]string, 21)
	for i := range quotes {
		quotes[i] = fmt.Sprintf(`{"quote":"q%d","source":{"machine":"box","session":"conv-main","msg_uuid":"m%d"}}`, i, i)
	}
	for _, tc := range []struct {
		name, machine, args, err string
		invalid                  bool
		edit                     func(r *rig)
	}{
		{name: "an unknown field", machine: "box", args: `{"entry":{},"note":"x"}`, invalid: true},
		{name: "an unknown field in the entry", machine: "box", args: `{"entry":{"text":"x","note":"x"}}`, invalid: true},
		{name: "an unknown field in a quote", machine: "box", args: `{"entry":{},"user_quotes":[{"quote":"x","note":"x"}]}`, invalid: true},
		{name: "no ledger", machine: "box", args: string(decisionArgs("")), err: "entries require the manager database",
			edit: func(r *rig) { r.host.store = nil }},
		{name: "a personal entry off the owner's machine", machine: "laptop",
			args: string(decisionArgs(`,"scope":{"executor":"assistant","personal":true}`)), err: "personal entries require the owner's machine"},
		{name: "a personal quote off the owner's machine", machine: "laptop",
			args: `{"entry":` + strings.TrimPrefix(strings.TrimSuffix(string(decisionArgs("")), "}"), `{"entry":`) +
				`,"user_quotes":[{"quote":"q","source":{"machine":"box","session":"conv-main","msg_uuid":"m"},"scope":{"executor":"any","personal":true}}]}`,
			err: "personal quotes require the owner's machine"},
		{name: "too many quotes", machine: "box",
			args: `{"entry":` + strings.TrimPrefix(strings.TrimSuffix(string(decisionArgs("")), "}"), `{"entry":`) +
				`,"user_quotes":[` + strings.Join(quotes, ",") + `]}`, err: "at most 20 user_quotes"},
		{name: "a quote without its message", machine: "box",
			args: `{"entry":` + strings.TrimPrefix(strings.TrimSuffix(string(decisionArgs("")), "}"), `{"entry":`) +
				`,"user_quotes":[{"quote":"q","source":{"machine":"box","session":"conv-main"}}]}`, err: "user entries require a quote and source"},
		{name: "a decision without a choice", machine: "box", args: `{"entry":{"text":"x","decision":{"options":["a"]}}}`,
			err: "decisions require structured choices"},
		{name: "superseding a user's entry", machine: "box", args: string(decisionArgs(`,"supersedes":"entry_user"`)),
			err: "a model cannot supersede user or verified entries"},
		{name: "superseding an inferred entry", machine: "box", args: string(decisionArgs(`,"supersedes":"entry_inferred"`)),
			err: "a model cannot supersede user or verified entries"},
		{name: "superseding the user's words, however far trusted", machine: "box",
			args: string(decisionArgs(`,"supersedes":"entry_user_agent"`)), err: "a model cannot supersede user or verified entries"},
		{name: "superseding what the ledger cannot read", machine: "box", args: string(decisionArgs(`,"supersedes":"entry_agent"`)),
			err: "ledger down", edit: func(r *rig) { r.store.getErr = errors.New("ledger down") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig()
			r.store.kept = map[string]proto.AssistantEntry{
				"entry_user":       {ID: "entry_user", By: "user", Trust: "user_verbatim"},
				"entry_inferred":   {ID: "entry_inferred", By: "agent", Trust: "inferred"},
				"entry_user_agent": {ID: "entry_user_agent", By: "user", Trust: "agent"},
				"entry_agent":      {ID: "entry_agent", By: "agent", Trust: "agent"},
			}
			if tc.edit != nil {
				tc.edit(r)
			}
			out, err := r.c.Tool(ctx, tc.machine, "conv-main", "decision_record", json.RawMessage(tc.args))
			if tc.invalid {
				invalidParams(t, err, "decision_record")
			} else if err == nil || err.Error() != tc.err {
				t.Fatalf("err = %v, want %q", err, tc.err)
			}
			if out != "" || len(r.store.appended) != 0 {
				t.Fatalf("got %q, appended %+v", out, r.store.appended)
			}
		})
	}
}

func TestDecisionRecordSupersedesTheModelsOwnEntry(t *testing.T) {
	r := newRig()
	r.store.kept = map[string]proto.AssistantEntry{"entry_agent": {ID: "entry_agent", By: "agent", Trust: "agent"}}
	if _, err := r.c.Tool(context.Background(), "box", "conv-main", "decision_record",
		decisionArgs(`,"supersedes":"entry_agent","quote":"Stage it","source":{"msg_uuid":"message-1"}`)); err != nil {
		t.Fatal(err)
	}
	wantCalls(t, "ledger", r.store.asked, "get entry_agent")
	// A decision with the user's words is theirs, inferred until the message verifies it.
	if got := r.store.appended; len(got) != 1 || got[0].Supersedes != "entry_agent" || got[0].By != "user" || got[0].Trust != "inferred" {
		t.Fatalf("appended %+v", got)
	}
}

func TestDecisionRecordAnswersTheLedgersRefusal(t *testing.T) {
	for _, at := range []int{1, 2} {
		r := newRig()
		r.store.appendErrAt = at
		args := `{"entry":` + strings.TrimPrefix(strings.TrimSuffix(string(decisionArgs("")), "}"), `{"entry":`) +
			`,"user_quotes":[{"quote":"q","source":{"machine":"box","session":"conv-main","msg_uuid":"m"}},` +
			`{"quote":"r","source":{"machine":"box","session":"conv-main","msg_uuid":"n"}}]}`
		out, err := r.c.Tool(context.Background(), "box", "conv-main", "decision_record", json.RawMessage(args))
		if out != "" || err == nil || err.Error() != "append failed" || len(r.store.appended) != at {
			t.Fatalf("refusal at %d: %q, %v, appended %d", at, out, err, len(r.store.appended))
		}
	}
}

func TestDecisionsQueryWireAndToolSchema(t *testing.T) {
	// Wire struct JSON round-trip and omitempty semantics.
	emptyJSON, err := json.Marshal(proto.AssistantEntriesParams{Tag: "deploy"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(emptyJSON), `"project"`) {
		t.Fatalf("empty Project was not omitted: %s", emptyJSON)
	}
	withProjectJSON, err := json.Marshal(proto.AssistantEntriesParams{Tag: "deploy", Project: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	var decoded proto.AssistantEntriesParams
	if err := json.Unmarshal(withProjectJSON, &decoded); err != nil || decoded.Project != "alpha" || decoded.Tag != "deploy" {
		t.Fatalf("round-trip = %+v (%v) from %s", decoded, err, withProjectJSON)
	}
	// MCP tool definition exposes optional project: string and usage note.
	tool := prompts.Tool("decisions_query")
	if !strings.Contains(strings.ToLower(tool.Description), "project") {
		t.Fatalf("decisions_query description does not explain project: %q", tool.Description)
	}
	var schema struct {
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
		t.Fatal(err)
	}
	if schema.Properties["project"].Type != "string" || slices.Contains(schema.Required, "project") {
		t.Fatalf("decisions_query input_schema project = %+v, required = %v", schema.Properties["project"], schema.Required)
	}
	if schema.Properties["channel"].Type != "string" || slices.Contains(schema.Required, "channel") {
		t.Fatal("channel must be optional")
	}
}

func TestQueryChannels(t *testing.T) {
	entries := []memrecall.RecallEntry{}
	for _, id := range []string{"portrait:overview", "fact", "person:example", "work"} {
		tags := map[string][]string{"fact": {"track:life"}, "person:example": {"track:life"}, "work": {"track:work"}}[id]
		entries = append(entries, memrecall.NewRecallEntry(id, id, id, "world", tags, nil, "example", 800, len(entries)))
	}
	for _, tc := range []struct {
		args, project, first string
		resolve              bool
	}{
		{`{"scope":{"personal":true}}`, "", "portrait:overview", true},
		{`{"channel":"auto","scope":{"personal":true,"project":["","global"]}}`, "", "portrait:overview", true},
		{`{"channel":"work"}`, "", "work", true},
		{`{"channel":"portrait"}`, "", "portrait:overview", false},
		{`{"channel":"life"}`, "", "fact", false},
		{`{"channel":"people"}`, "", "person:example", false},
		{`{"channel":"all"}`, "", "portrait:overview", false},
		{`{"channel":"all","project":"demo"}`, "demo", "portrait:overview", true},
		{`{"scope":{"personal":true,"project":["","global"," Project:ALPHA ","beta"]}}`, "alpha", "work", true},
	} {
		r := newRig()
		_, err := r.c.Tool(t.Context(), "box", "conv-main", "decisions_query", json.RawMessage(tc.args))
		if err != nil || r.host.project != tc.project {
			t.Fatalf("%s: %q %v", tc.args, r.host.project, err)
		}
		called := false
		slug, name := ResolveRecallProject(t.Context(), "box", "conv-main", r.host.project, r.host.query, func(_ context.Context, _, _, project, _ string) (string, string) { called = true; return project, "" })
		got := r.host.query.Select(false, entries, slug, name, nil, "", 3072, nil)
		if called != tc.resolve || len(got) == 0 || got[0].ID() != tc.first {
			t.Fatalf("%s resolved=%v got=%v", tc.args, called, got)
		}
	}
	for _, args := range []string{`{"channel":"invalid"}`, `{"channel":"life","project":"alpha"}`, `{"channel":"people","scope":{"project":["alpha"]}}`, `{"channel":"portrait","project":"alpha"}`} {
		r := newRig()
		if _, err := r.c.Tool(t.Context(), "box", "conv-main", "decisions_query", json.RawMessage(args)); err == nil || strings.Contains(strings.Join(r.host.calls, " "), "ListEntries") {
			t.Fatalf("did not reject before reading: %s", args)
		}
	}
}

func TestDecisionsQuerySceneFilters(t *testing.T) {
	r := newRig()
	call := func(raw string) error {
		_, err := r.c.Tool(t.Context(), "box", "session", "decisions_query", json.RawMessage(raw))
		return err
	}
	if err := call(`{"domain":"work","project":"demo","layers":["stance","domain_principle"]}`); err != nil || r.host.query.Domain() != "work" || r.host.project != "demo" || !slices.Equal(r.host.query.Layers(), []string{"stance", "domain_principle"}) {
		t.Fatal(err, r.host.query)
	}
	for _, raw := range []string{`{"domain":"unknown"}`, `{"layers":["unknown"]}`, `{"space":"another"}`} {
		if call(raw) == nil {
			t.Fatal(raw)
		}
	}
}

func TestDecisionEntriesPreserveQuoteAndBudget(t *testing.T) {
	entries := []proto.AssistantEntry{
		{ID: "first", Text: "Keep both"},
		{ID: "repeat", Text: "keep both"},
		{ID: "large", Text: strings.Repeat("x", 100)},
		{ID: "latest", Text: "Approve", Quote: "Green only", At: appendedAt, Source: proto.AssistantEntrySource{Session: "main", Machine: "server"}},
	}
	const latest = `Approve (quote: "Green only")`
	want := []prompts.RecoveryEntry{
		{Text: latest, Source: "entry/latest trust= server/main at=2026-01-02T03:04:05Z"},
		{Text: "keep both", Source: "entry/repeat trust="},
	}
	for _, tc := range []struct {
		budget, limit int
		expected      []prompts.RecoveryEntry
	}{
		{len(latest) + len("keep both"), 3, want},
		{len(latest) + len("keep both") - 1, 3, want[:1]},
		{200, 1, want[:1]},
		{200, 4, []prompts.RecoveryEntry{want[0], {Text: entries[2].Text, Source: "entry/large trust="}, want[1]}},
	} {
		if got := DecisionEntries(entries, tc.budget, tc.limit, strings.ToLower); !reflect.DeepEqual(got, tc.expected) {
			t.Errorf("budget=%d limit=%d: got %+v, want %+v", tc.budget, tc.limit, got, tc.expected)
		}
	}
}
