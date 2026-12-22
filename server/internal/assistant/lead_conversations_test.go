//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A direction's lead conversation (#11392): kept listed however quiet, not deleted while it leads, still in the tree
// when its conversation is missing; notes saves that cannot overwrite each other and that reach the lead only when it
// is idle; an approval of assistant.leaders that compares the whole list. All ids, names and notes are placeholders.

// A current lead is kept listed on its direction record's computer (else the assistant's), on a fresh install with no
// setting touched, and leaves the set when its direction ends.
func TestProfileKeepsCurrentLeads(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	s := newTestService(t, f)
	setSettings(t, s, func(v *Settings) { v.Main, v.Leaders = "main-1", []string{"main-1", "lead-a", "lead-b"} })
	b := &s.directions
	b.mu.Lock()
	if !s.directionsLocked(ctx) {
		t.Fatal("directions unreadable")
	}
	b.m["lead-a"] = &direction{MachineID: "box", By: directionByUser, At: time.Now()} // lead-b has no record yet
	b.mu.Unlock()
	s.publish(ctx)
	want := []SessionRef{{MachineID: "server", SessionID: "main-1"}, {MachineID: "box", SessionID: "lead-a"},
		{MachineID: "server", SessionID: "lead-b"}}
	if p := f.lastSnapshot().Profile; p == nil || !slices.Equal(p.Keep, want) {
		t.Fatalf("keep: %+v", p)
	}
	mustEndDir(t, s, "lead-a")
	s.publish(ctx)
	want = []SessionRef{{MachineID: "server", SessionID: "main-1"}, {MachineID: "server", SessionID: "lead-b"}}
	if p := f.lastSnapshot().Profile; p == nil || !slices.Equal(p.Keep, want) {
		t.Fatalf("keep after the direction ended: %+v", p)
	}
}

func TestDeleteRefusesACurrentLead(t *testing.T) {
	ctx := context.Background()
	f := healthHub()
	s := newTestService(t, f)
	lead := "work-0000-0000"
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Main, v.Leaders = "server", "main-0000-0000", []string{lead} })
	path := "/api/v1/assistant/conversations/" + lead
	wayOut := map[i18n.Lang]string{i18n.En: "End this direction", i18n.ZhHans: "结束这个方向", i18n.Ja: "この方向を終了"}
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		f.mu.Lock()
		f.hello.Locale = string(l)
		f.mu.Unlock()
		w := serve(s, "DELETE", path, `{"machine_id":"server"}`)
		var body struct{ Code, Error string }
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != http.StatusBadRequest || body.Code != "conversation_protected" ||
			body.Error != i18n.T(l, "assistant-conversation_delete.lead_protected") || !strings.Contains(body.Error, wayOut[l]) {
			t.Fatalf("%s: %d %s", l, w.Code, w.Body)
		}
	}
	if !slices.ContainsFunc(s.view(ctx, false).Conversations, func(c proto.Session) bool { return c.SessionID == lead }) {
		t.Fatal("the refused delete took the lead off the list")
	}
	mustEndDir(t, s, lead)
	if w := serve(s, "DELETE", path, `{"machine_id":"server"}`); w.Code != http.StatusOK {
		t.Fatalf("delete after the direction ended: %d %s", w.Code, w.Body)
	}
}

// A missing inventory row keeps its direction and tasks. A durable deletion ends a legacy leader.
func TestDirectionTreeListsDirectionsWhoseConversationIsMissing(t *testing.T) {
	e := treeEnv(t) // leads conv_lead_a and conv_lead_b
	ctx := context.Background()
	e.leaders("conv_lead_a")
	e.f.setSessions("server", proto.Session{MachineID: "server", SessionID: "conv_lead_b", Assistant: true, Status: proto.StatusIdle})
	mustDo(t, e.s.deleteConversation(ctx, "server", "conv_lead_b"))
	e.leaders("conv_lead_a", "conv_lead_b")
	e.f.setSessions("server", proto.Session{MachineID: "server", SessionID: treeMain, Assistant: true, Status: proto.StatusIdle})
	a := e.task("A's task", supervisedBy("conv_lead_a"))
	b := e.task("B's task", supervisedBy("conv_lead_b"))
	e.syncLeaders()

	rec := httptest.NewRecorder()
	e.s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/directions/tree", nil))
	var tree directionTree
	if err := json.Unmarshal(rec.Body.Bytes(), &tree); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("tree: %d %s", rec.Code, rec.Body)
	}
	got := tree.Directions
	if len(got) != 2 || !got[1].Secretary {
		t.Fatalf("directions: %+v", got)
	}
	if got[0].ID != "conv_lead_a" || got[0].Name != "Android parity" || !slices.Equal(taskIDs(got[0]), []string{a}) {
		t.Fatalf("not listed: %+v", got[0])
	}
	if !slices.Contains(taskIDs(got[1]), b) {
		t.Fatalf("deleted: %+v", got[1])
	}
	if _, listed := e.s.session(ctx, "server", "conv_lead_a"); listed {
		t.Fatal("conv_lead_a is listed")
	}
	if err := e.s.conversationIDAvailable(ctx, "conv_lead_b"); convCode(err) != "conversation_deleted" {
		t.Fatalf("conv_lead_b is not deleted: %v", err)
	}
}

// notesAnswer is a notes PUT's answer: the notes kept and their time, or the 409's code and what is stored.
type notesAnswer struct {
	Code    string     `json:"code"`
	Error   string     `json:"error"`
	Notes   string     `json:"notes"`
	NotesAt *time.Time `json:"notes_at"`
}

func putNotesAnswer(t *testing.T, s *Service, body string, status int) notesAnswer {
	t.Helper()
	rec := putNotes(t, s, "conv_lead", body, false)
	var out notesAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &out); rec.Code != status || err != nil {
		t.Fatalf("PUT %s: %d %s, want %d", body, rec.Code, rec.Body, status)
	}
	return out
}

// listedNotesAt is conv_lead's notes_at exactly as GET /api/v1/assistant/leaders writes it.
func listedNotesAt(t *testing.T, s *Service) string {
	t.Helper()
	return strings.Trim(string(listedNotesAtRaw(t, s, "conv_lead")), `"`)
}

// listedNotesAtRaw is direction id's notes_at field as GET /api/v1/assistant/leaders writes it (nil: left out).
func listedNotesAtRaw(t *testing.T, s *Service, id string) json.RawMessage {
	t.Helper()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/leaders", nil))
	var list struct {
		Leaders []struct {
			ID      string          `json:"id"`
			NotesAt json.RawMessage `json:"notes_at"`
		} `json:"leaders"`
	}
	mustDo(t, json.Unmarshal(rec.Body.Bytes(), &list))
	for _, l := range list.Leaders {
		if l.ID == id {
			return l.NotesAt
		}
	}
	t.Fatalf("%s not listed: %s", id, rec.Body)
	return nil
}

// A notes save that says which notes_at it started from is refused with what is stored when that is no longer it,
// and changes nothing; the current value is accepted as listed and as a client writes it again at millisecond
// precision; without notes_at a save is not checked.
func TestDirectionNotesSaveChecksNotesAt(t *testing.T) {
	s, _ := notesEnv(t)
	ctx := context.Background()
	// Two editors open the direction with no notes (null); the first save wins, the second is refused.
	first := putNotesAnswer(t, s, `{"notes":"Readings: the store build number.","notes_at":null}`, http.StatusOK)
	if first.NotesAt == nil || first.NotesAt.Nanosecond()%int(time.Millisecond) != 0 {
		t.Fatalf("first save's time: %+v", first)
	}
	stale := putNotesAnswer(t, s, `{"notes":"Never deploy on Fridays.","notes_at":null}`, http.StatusConflict)
	if stale.Code != codeNotesChanged || stale.Error != i18n.T(i18n.Default, "assistant-direction_notes.changed") ||
		stale.Notes != "Readings: the store build number." || stale.NotesAt == nil || !stale.NotesAt.Equal(*first.NotesAt) {
		t.Fatalf("stale null: %+v", stale)
	}
	if d := s.directionOf("conv_lead"); d.Notes != "Readings: the store build number." || !d.NotesAt.Equal(*first.NotesAt) {
		t.Fatalf("a refused save changed the notes: %+v", d)
	}
	// The value as listed, and the same instant written again at millisecond precision in another zone.
	second := putNotesAnswer(t, s, `{"notes":"Readings: v2.","notes_at":"`+listedNotesAt(t, s)+`"}`, http.StatusOK)
	again := second.NotesAt.In(time.FixedZone("", 8*3600)).Format("2006-01-02T15:04:05.000Z07:00")
	third := putNotesAnswer(t, s, `{"notes":"Readings: v3.","notes_at":"`+again+`"}`, http.StatusOK)
	if !third.NotesAt.After(*second.NotesAt) || !second.NotesAt.After(*first.NotesAt) {
		t.Fatalf("times: %v %v %v", first.NotesAt, second.NotesAt, third.NotesAt)
	}
	// An editor that started from the first value is refused with the third.
	old := putNotesAnswer(t, s, `{"notes":"Readings: old.","notes_at":"`+first.NotesAt.Format(time.RFC3339Nano)+`"}`, http.StatusConflict)
	if old.Notes != "Readings: v3." || !old.NotesAt.Equal(*third.NotesAt) {
		t.Fatalf("stale time: %+v", old)
	}
	// Without notes_at: saved as before. A notes_at that is not a time: a bad request.
	if got := putNotesAnswer(t, s, `{"notes":"Readings: v4."}`, http.StatusOK); got.Notes != "Readings: v4." {
		t.Fatalf("unchecked: %+v", got)
	}
	putNotesAnswer(t, s, `{"notes":"x","notes_at":"yesterday"}`, http.StatusBadRequest)
	// A record from before (a finer time) still matches the value a client wrote again at millisecond precision.
	fine := time.Date(2026, 11, 20, 1, 2, 3, 456789123, time.UTC)
	s.directions.mu.Lock()
	s.directions.m["conv_lead"].NotesAt = &fine
	s.directions.mu.Unlock()
	putNotesAnswer(t, s, `{"notes":"Readings: v5.","notes_at":"2026-11-20T01:02:03.456Z"}`, http.StatusOK)
	// Cleared: an editor that still holds a time is refused with no notes (null).
	cleared := putNotesAnswer(t, s, `{"notes":""}`, http.StatusOK)
	if cleared.NotesAt != nil {
		t.Fatalf("cleared: %+v", cleared)
	}
	if got := putNotesAnswer(t, s, `{"notes":"x","notes_at":"`+again+`"}`, http.StatusConflict); got.Notes != "" || got.NotesAt != nil {
		t.Fatalf("stale after a clear: %+v", got)
	}
	// Two saves in the same millisecond never share a time.
	at := time.Date(2026, 11, 20, 1, 2, 3, 0, time.UTC)
	if next := nextNotesAt(&at, at.Add(300*time.Microsecond)); !next.Equal(at.Add(time.Millisecond)) {
		t.Fatalf("next = %v", next)
	}
	if _, _, err := s.setDirectionNotes(ctx, "nope", "x", nil); err != errNoDirection {
		t.Fatalf("unknown: %v", err)
	}
}

func TestDirectionNotesWaitForAnIdleLead(t *testing.T) {
	s, f := notesEnv(t)
	ctx := context.Background()
	lead := func(c proto.Session) {
		c.SessionID, c.MachineID, c.Assistant = "conv_lead", "server", true
		f.setSessions("server", c)
	}
	lead(proto.Session{Status: proto.StatusIdle})
	saveLeadNotes(t, s, "Readings: v1.")
	v1 := dispatchedPolicy(t, s, "conv_lead")
	if !strings.HasPrefix(v1, mustSupervisionRole(t, supervisionrole.RoleLeader())+"\n\n") || !strings.Contains(v1, "Readings: v1.") {
		t.Fatalf("idle: %q", v1)
	}
	saveLeadNotes(t, s, "Readings: v2.")
	for _, c := range []proto.Session{{Status: proto.StatusWorking}, {Status: proto.StatusBlocked}, {Status: proto.StatusIdle, Starting: true},
		{Status: proto.StatusIdle, PendingInteractions: 1}, {Status: proto.StatusIdle, Compaction: &proto.Compaction{State: proto.CompactionRunning}},
		{Status: proto.StatusIdle, Background: []proto.BackgroundTask{{ID: "bg1"}}}} {
		lead(c)
		wantDispatched(t, s, "conv_lead", v1, fmt.Sprintf("busy %+v", c))
	}
	lead(proto.Session{Status: proto.StatusWorking})
	s2 := newServiceOn(t, f, s.store())
	wantDispatched(t, s2, "conv_lead", v1, "after restart")
	lead(proto.Session{Status: proto.StatusIdle})
	v2 := dispatchedPolicy(t, s2, "conv_lead")
	if !strings.Contains(v2, "Readings: v2.") || strings.Contains(v2, "Readings: v1.") {
		t.Fatalf("first idle send: %q", v2)
	}
	lead(proto.Session{Status: proto.StatusWorking})
	wantDispatched(t, s2, "conv_lead", v2, "busy after idle send")
	if other := mustSupervisionInstructions(t, s2, ctx, "server", "conv_other"); other != mustSupervisionRole(t, supervisionrole.RoleLeader()) {
		t.Fatal("another leader's policy changed")
	}
}

// An assistant.leaders card raised against one list is refused as stale when the owner changed the list before
// approving. The list stays as the owner left it.
func TestLeadersApprovalComparesTheWholeList(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	s := newTestService(t, f)
	ids := make([]string, 6)
	var listed []proto.Session
	for i := range ids {
		ids[i] = leadID(i)
		listed = append(listed, proto.Session{SessionID: ids[i], MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	}
	f.setSessions("server", listed...)
	setSettings(t, s, func(v *Settings) { v.Main, v.Leaders = "main-1", slices.Clone(ids[:4]) })

	// propose has the assistant set value and, once the card is up, runs owner (the owner's own tap) and approves.
	propose := func(value []string, owner func()) string {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"action": "set", "key": "assistant.leaders", "value": value})
		out := make(chan string, 1)
		go func() {
			r := s.Tool(ctx, ToolCall{Name: "persona_settings", Arguments: raw, MachineID: "server", SessionID: "main-1"})
			out <- r.Content[0].Text
		}()
		q, ok := awaitCard(s)
		if !ok {
			t.Fatal("no card")
		}
		if owner != nil {
			owner()
		}
		allow := true
		answer, _ := json.Marshal(proto.Resolution{Allow: &allow})
		if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: q.ID, Answer: answer}); !answerEnded(err, map[bool]string{true: "approval_stale"}[owner != nil]) {
			t.Fatal(err)
		}
		select {
		case text := <-out:
			return text
		case <-time.After(5 * time.Second):
			t.Fatal("the tool did not return")
			return ""
		}
	}
	leaders := func() []string { return s.settings(ctx).Leaders }

	// Four leaders; the owner pins a fifth while the card waits.
	out := propose(append(slices.Clone(ids[:4]), ids[5]), func() {
		if _, err := s.makeDirection(ctx, ids[4], "", "", ""); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "changed after this card was prepared") || !slices.Equal(leaders(), ids[:5]) {
		t.Fatalf("pinned meanwhile: %s %v", out, leaders())
	}
	out = propose(slices.Clone(ids), func() { mustEndDir(t, s, ids[4]) })
	if !strings.Contains(out, "changed after this card was prepared") || !slices.Equal(leaders(), ids[:4]) {
		t.Fatalf("unpinned meanwhile: %s %v", out, leaders())
	}
	// Nothing changed meanwhile: the approval applies.
	want := append(slices.Clone(ids[:4]), ids[5])
	if out = propose(want, nil); !strings.HasPrefix(out, "assistant.leaders is") || !slices.Equal(leaders(), want) {
		t.Fatalf("approved: %s %v", out, leaders())
	}
}

// listLeads lists rows as Persona conversations on the assistant's computer (and nothing else there).
func listLeads(f *fakeHub, rows ...proto.Session) {
	for i := range rows {
		rows[i].MachineID, rows[i].Assistant = "server", true
	}
	f.setSessions("server", rows...)
}

// nodePolicy is the role policy the node's own next message to conversation id runs on (assistant.model), which is
// the block the lead is taken to run: asking moves nothing.
func nodePolicy(t *testing.T, s *Service, id string) string {
	t.Helper()
	out, ok, err := s.NodeAnswer(context.Background(), "server", "assistant.model", json.RawMessage(`{"session_id":"`+id+`"}`))
	if !ok || err != nil {
		t.Fatalf("assistant.model: %v %v", ok, err)
	}
	m, _ := out.(map[string]any)
	policy, _ := m["supervision_instructions"].(string)
	if policy == "" {
		t.Fatalf("assistant.model gave no role policy: %v", out)
	}
	return policy
}

// nodeRefuses is the node's answer to a send it refuses before it reaches the conversation, as it refuses a new role
// for a process at work.
func nodeRefuses(string, json.RawMessage) (any, error) {
	return nil, &rpc.Error{Code: "busy", Message: "busy", Data: json.RawMessage(`{"delivered":"none"}`)}
}

func superviseLeadTodo(t *testing.T, s *Service, sid, title, done string) {
	t.Helper()
	ctx := context.Background()
	todo, err := s.createTodo(ctx, title, "", sid, "")
	if err != nil {
		t.Fatal(err)
	}
	s.superviseTodo(ctx, todo.ID, sid, []string{done}, 30)
}

func wantDispatched(t *testing.T, s *Service, id, want, label string) {
	t.Helper()
	if got := dispatchedPolicy(t, s, id); got != want {
		t.Fatalf("%s: %q", label, got)
	}
}

func mustEndDir(t *testing.T, s *Service, id string) {
	t.Helper()
	if ended, err := s.endDirection(context.Background(), id); err != nil || !ended {
		t.Fatalf("end %s: %v %v", id, ended, err)
	}
}

func TestDirectionNotesInEffectFollowTheConversationAcrossItsEnd(t *testing.T) {
	s, f := notesEnv(t)
	leader, side := mustSupervisionRole(t, supervisionrole.RoleLeader()), mustSupervisionRole(t, supervisionrole.RoleSide())
	superviseLeadTodo(t, s, "conv_lead", "Ship the build", "Shipped")
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusIdle})
	saveLeadNotes(t, s, "Readings: the store build number.")
	if got := dispatchedPolicy(t, s, "conv_lead"); !strings.Contains(got, "Readings: the store build number.") {
		t.Fatalf("lead: %q", got)
	}
	mustEndDir(t, s, "conv_lead")
	wantDispatched(t, s, "conv_lead", side, "unpinned leader with remaining work")
	saveLeadNotes(t, s, "")
	if _, err := s.makeDirection(context.Background(), "conv_lead", "", "", ""); err != nil {
		t.Fatal(err)
	}
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusWorking})
	wantDispatched(t, s, "conv_lead", side, "pinned again while working")
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusIdle})
	if got := ownerPolicy(t, s, "conv_lead"); got != leader {
		t.Fatalf("idle send did not take leader role: %q", got)
	}
	hubSent(s, "conv_lead", assistantwire.ConversationFailed)
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusWorking})
	wantDispatched(t, s, "conv_lead", side, "refused role change rollback")
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusIdle})
	wantDispatched(t, s, "conv_lead", leader, "next idle send retries leader role")
}

func TestDirectionEndWaitsForAnIdleRoleChange(t *testing.T) {
	s, f := notesEnv(t)
	leader := mustSupervisionRole(t, supervisionrole.RoleLeader())
	superviseLeadTodo(t, s, "conv_lead", "Ship the build", "Shipped")
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusIdle})
	saveLeadNotes(t, s, "Readings: the store build number.")
	withNotes := dispatchedPolicy(t, s, "conv_lead")
	if !strings.HasPrefix(withNotes, leader) {
		t.Fatalf("lead: %q", withNotes)
	}
	mustEndDir(t, s, "conv_lead")
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusWorking})
	wantDispatched(t, s, "conv_lead", withNotes, "ending working direction")
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusIdle})
	wantDispatched(t, s, "conv_lead", mustSupervisionRole(t, supervisionrole.RoleSide()), "idle send becomes side")
}

func TestDirectionFirstPinWhileSideWorksKeepsItsRole(t *testing.T) {
	s, f := notesEnv(t)
	side := mustSupervisionRole(t, supervisionrole.RoleSide())
	superviseLeadTodo(t, s, "conv_side", "Keep the side work", "Kept")
	listLeads(f, proto.Session{SessionID: "conv_side", Status: proto.StatusIdle})
	wantDispatched(t, s, "conv_side", side, "side before first pin")
	listLeads(f, proto.Session{SessionID: "conv_side", Status: proto.StatusWorking})
	if _, err := s.makeDirection(context.Background(), "conv_side", "", "", ""); err != nil {
		t.Fatal(err)
	}
	wantDispatched(t, s, "conv_side", side, "first pin while working")
	listLeads(f, proto.Session{SessionID: "conv_side", Status: proto.StatusIdle})
	wantDispatched(t, s, "conv_side", mustSupervisionRole(t, supervisionrole.RoleLeader()), "idle send takes leader role")
}

func TestDirectionRoleBaselineFollowsLeaderCommit(t *testing.T) {
	s, f := notesEnv(t)
	ctx := context.Background()
	superviseLeadTodo(t, s, "conv_side", "Keep the side work", "Kept")
	listLeads(f, proto.Session{SessionID: "conv_side", Status: proto.StatusIdle})
	if got := dispatchedPolicy(t, s, "conv_side"); got != mustSupervisionRole(t, supervisionrole.RoleSide()) {
		t.Fatalf("side before its first pin: %q", got)
	}
	listLeads(f, proto.Session{SessionID: "conv_side", Status: proto.StatusWorking})
	checked, base := false, s.store()
	wrapped := &storeOver{Store: base, putSetting: func(ctx context.Context, key string, v any) error {
		stored, _ := v.(storedSettings) // read below as cfg.Leaders, the reference archguard/testdata/supervision_sites.txt freezes
		if cfg := stored.Value(); key == settingsKey && slices.Contains(cfg.Leaders, "conv_side") {
			checked = true
			s.directions.mu.Lock()
			d := s.directions.m["conv_side"]
			moved := d != nil && d.RoleInEffect != ""
			s.directions.mu.Unlock()
			if moved {
				t.Error("old-role baseline moved before the leader commit")
			}
		}
		return base.PutSetting(ctx, key, v)
	}}
	storeFn := func() Store { return wrapped }
	s.storeFn.Store(&storeFn)
	if _, err := s.makeDirection(ctx, "conv_side", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if record := s.directionOf("conv_side"); !checked || record == nil || record.RoleInEffect != "side" {
		t.Fatal("the leader commit did not preserve the working conversation's side role")
	}
}

func TestDirectionFirstEndWhileLegacyLeaderWorksKeepsItsRole(t *testing.T) {
	s, f := notesEnv(t)
	superviseLeadTodo(t, s, "conv_lead", "Keep the legacy lead", "Kept")
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusWorking})
	mustEndDir(t, s, "conv_lead")
	wantDispatched(t, s, "conv_lead", prompts.RenderSupervisionInstructions(), "first unpin working legacy leader")
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusIdle})
	wantDispatched(t, s, "conv_lead", mustSupervisionRole(t, supervisionrole.RoleSide()), "idle send selects side role")
}

func TestDirectionNotesFirstSaveWhileTheLeadWorks(t *testing.T) {
	s, f := notesEnv(t)
	ctx := context.Background()
	plain := mustSupervisionRole(t, supervisionrole.RoleLeader())
	at := time.Now().UTC()
	s.directions.mu.Lock()
	s.directions.m["conv_other"].Notes, s.directions.m["conv_other"].NotesAt = "Infra rule: back up first.", &at
	s.directions.m["conv_lead"].RoleInEffect, s.directions.m["conv_other"].RoleInEffect = "leader", "leader"
	s.directions.mu.Unlock()
	withOld := plain + "\n\n" + prompts.RenderDirectionNotes(s.directionPrompt(ctx, "conv_other"))
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusWorking}, proto.Session{SessionID: "conv_other", Status: proto.StatusWorking})
	saveLeadNotes(t, s, "Readings: v1.")
	if _, _, err := s.setDirectionNotes(ctx, "conv_other", "", nil); err != nil {
		t.Fatal(err)
	}
	wantDispatched(t, s, "conv_lead", plain, "first save while working")
	wantDispatched(t, s, "conv_other", withOld, "first clear while working")
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusIdle}, proto.Session{SessionID: "conv_other", Status: proto.StatusIdle})
	if got := dispatchedPolicy(t, s, "conv_lead"); !strings.Contains(got, "Readings: v1.") {
		t.Fatalf("idle: %q", got)
	}
	wantDispatched(t, s, "conv_other", plain, "idle after clear")
}

func TestNotesAtIsNeverIssuedTwiceAcrossAClear(t *testing.T) {
	s, _ := notesEnv(t)
	clock := time.Date(2026, 11, 20, 1, 2, 3, 0, time.UTC)
	setClock(s, clock)
	first := putNotesAnswer(t, s, `{"notes":"Readings: A."}`, http.StatusOK)
	putNotesAnswer(t, s, `{"notes":""}`, http.StatusOK)
	second := putNotesAnswer(t, s, `{"notes":"Readings: B."}`, http.StatusOK)
	if !second.NotesAt.After(*first.NotesAt) {
		t.Fatalf("issued again: %v then %v", first.NotesAt, second.NotesAt)
	}
	if stale := putNotesAnswer(t, s, `{"notes":"Readings: C.","notes_at":"`+first.NotesAt.Format(time.RFC3339Nano)+`"}`, http.StatusConflict); stale.Notes != "Readings: B." {
		t.Fatalf("stale editor: %+v", stale)
	}
	old := clock.Add(time.Hour)
	s.directions.mu.Lock()
	d := s.directions.m["conv_lead"]
	d.Notes, d.NotesAt, d.NotesLastAt = "Readings: old.", &old, nil
	s.directions.now = func() time.Time { return old }
	s.directions.mu.Unlock()
	putNotesAnswer(t, s, `{"notes":""}`, http.StatusOK)
	if again := putNotesAnswer(t, s, `{"notes":"Readings: D."}`, http.StatusOK); !again.NotesAt.After(old) {
		t.Fatalf("older record issued again: %v", again.NotesAt)
	}
}

func TestDirectionNotesCountAsGivenOnlyOnceTheNodeTookTheSend(t *testing.T) {
	s, f := notesEnv(t)
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusIdle})
	saveLeadNotes(t, s, "Readings: v1.")
	v1 := dispatchedPolicy(t, s, "conv_lead")
	saveLeadNotes(t, s, "Readings: v2.")
	if got := ownerPolicy(t, s, "conv_lead"); !strings.Contains(got, "Readings: v2.") {
		t.Fatalf("idle send: %q", got)
	}
	hubSent(s, "conv_lead", assistantwire.ConversationFailed)
	wantNodePolicy(t, s, f, v1, "after refused owner message")
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusIdle})
	f.answerNode(DeviceSessionSend, nodeRefuses)
	if _, err := managerSend(s, "conv_lead"); err == nil {
		t.Fatal("the refused send went")
	}
	wantNodePolicy(t, s, f, v1, "after refused manager send")
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusIdle})
	f.answerNode(DeviceSessionSend, nodeTakes)
	if _, err := managerSend(s, "conv_lead"); err != nil {
		t.Fatal(err)
	}
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusWorking})
	if got := nodePolicy(t, s, "conv_lead"); !strings.Contains(got, "Readings: v2.") {
		t.Fatalf("after taken send: %q", got)
	}
}

func TestDirectionNotesSettledByTheSendThatCarriedThem(t *testing.T) {
	for _, tc := range []struct {
		name         string
		managerTaken bool
		owner, want  string
	}{
		{"the earlier send taken then the later refused", true, assistantwire.ConversationFailed, "Readings: v1."},
		{"the earlier send refused then the later taken", false, assistantwire.ConversationDelivered, "Readings: v2."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := notesEnv(t)
			listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusIdle})
			saveLeadNotes(t, s, "Readings: v1.")
			v1 := dispatchedPolicy(t, s, "conv_lead")
			arrived, release := make(chan struct{}, 1), make(chan struct{})
			f.mu.Lock()
			f.beforeSend = func() { arrived <- struct{}{}; <-release }
			f.mu.Unlock()
			if tc.managerTaken {
				f.answerNode(DeviceSessionSend, nodeTakes)
			} else {
				f.answerNode(DeviceSessionSend, nodeRefuses)
			}
			type sent struct {
				policy string
				err    error
			}
			done := make(chan sent, 1)
			go func() {
				policy, err := managerSend(s, "conv_lead")
				done <- sent{policy, err}
			}()
			within(t, arrived, "the manager's send")
			saveLeadNotes(t, s, "Readings: v2.")
			if got := ownerPolicy(t, s, "conv_lead"); !strings.Contains(got, "Readings: v2.") {
				t.Fatalf("the owner's message: %q", got)
			}
			close(release)
			if m := within(t, done, "the node's answer"); m.policy != v1 || (m.err == nil) != tc.managerTaken {
				t.Fatalf("the manager's send: %v, carrying %q", m.err, m.policy)
			}
			hubSent(s, "conv_lead", tc.owner)
			listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusWorking})
			if got := nodePolicy(t, s, "conv_lead"); !strings.Contains(got, tc.want) {
				t.Fatalf("taken to run %q, want %s", strings.TrimPrefix(got, mustSupervisionRole(t, supervisionrole.RoleLeader())), tc.want)
			}
		})
	}
}

func TestDirectionNotesMovedOnlyBySendsThatReportTheirOutcome(t *testing.T) {
	ctx := context.Background()
	start := func(t *testing.T, row proto.Session) (*Service, *fakeHub, string) {
		t.Helper()
		s, f := notesEnv(t)
		row.SessionID, row.Agent = "conv_lead", "claude"
		listLeads(f, row)
		saveLeadNotes(t, s, "Readings: v1.")
		return s, f, dispatchedPolicy(t, s, "conv_lead")
	}
	working := func(f *fakeHub) {
		listLeads(f, proto.Session{SessionID: "conv_lead", Agent: "claude", Status: proto.StatusWorking})
	}
	t.Run("answer again", func(t *testing.T) {
		s, f, _ := start(t, proto.Session{Status: proto.StatusDone})
		const ask = "Summarize today's usage."
		if _, err := ownerParams(t, s, "conv_lead", map[string]any{"client_msg_id": "app-user-input", "text": ask}); err != nil {
			t.Fatal(err)
		}
		hubSent(s, "conv_lead", assistantwire.ConversationDelivered)
		saveLeadNotes(t, s, "Readings: v2.")
		f.setItems(
			proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: ask, ClientMsgID: "app-user-input"},
			proto.Item{ID: "t2#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tool", ToolName: "Bash"},
			proto.Item{ID: "r3#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "tool", Text: "24 requests"},
		)
		var again []string
		f.answerNode(assistantwire.DeviceAssistantAnswerAgain, func(_ string, raw json.RawMessage) (any, error) {
			var p struct {
				Policy string `json:"supervision_instructions"`
			}
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			again = append(again, p.Policy)
			return map[string]any{}, nil
		})
		s.assistantTurnSettled(ctx, "server", "conv_lead")
		if len(again) != 1 {
			t.Fatalf("answer_again sends: %d", len(again))
		}
		ownerPolicy(t, s, "conv_lead")
		hubSent(s, "conv_lead", assistantwire.ConversationFailed)
		working(f)
		wantNodePolicy(t, s, nil, again[0], "after answer_again")
	})
	t.Run("the owner's message refused before it left", func(t *testing.T) {
		s, f, v1 := start(t, proto.Session{Status: proto.StatusIdle})
		saveLeadNotes(t, s, "Readings: v2.")
		if _, err := ownerParams(t, s, "conv_lead", map[string]any{"text": "go on", "model": "not a model id!"}); err == nil {
			t.Fatal("a bad model was taken")
		}
		working(f)
		wantNodePolicy(t, s, nil, v1, "after refused owner message")
	})
	t.Run("the manager's send refused before it left", func(t *testing.T) {
		s, f, v1 := start(t, proto.Session{Status: proto.StatusIdle})
		saveLeadNotes(t, s, "Readings: v2.")
		f.mu.Lock()
		f.sessions["mac"], f.catalogNodes = nil, true
		f.mu.Unlock()
		addProvider(t, s, `{"name":"box","base_url":"https://gw.example.com","model":"m1","api_key":"sk-test-box-000000","share":"selected","scope_machines":["mac"]}`)
		if err := s.call(ctx, "server", DeviceSessionSend, map[string]any{"session_id": "conv_lead", "launcher": "box", "text": "a supervision message"}, nil); codeOf(err) != proto.CodeLauncherOutOfScope {
			t.Fatalf("launcher out of scope: %v", err)
		}
		working(f)
		wantNodePolicy(t, s, nil, v1, "after refused manager send")
	})
	t.Run("the node's own message", func(t *testing.T) {
		s, f, v1 := start(t, proto.Session{Status: proto.StatusIdle})
		saveLeadNotes(t, s, "Readings: v2.")
		own := nodePolicy(t, s, "conv_lead")
		if own != v1 {
			t.Fatalf("the node's own message moved the block: %q", own)
		}
		if got := ownerPolicy(t, s, "conv_lead"); !strings.Contains(got, "Readings: v2.") {
			t.Fatalf("the owner's message: %q", got)
		}
		hubSent(s, "conv_lead", assistantwire.ConversationFailed)
		working(f)
		wantNodePolicy(t, s, nil, own, "after node's own message")
	})
}

// saveLeadNotes saves notes for the lead, as the owner's editor does.
func saveLeadNotes(t *testing.T, s *Service, notes string) {
	t.Helper()
	if _, _, err := s.setDirectionNotes(context.Background(), "conv_lead", notes, nil); err != nil {
		t.Fatal(err)
	}
}

func setClock(s *Service, at time.Time) {
	s.directions.mu.Lock()
	s.directions.now = func() time.Time { return at }
	s.directions.mu.Unlock()
}

func notesEnvV1(t *testing.T, msg string, at *time.Time) (*Service, *fakeHub, string) {
	t.Helper()
	s, f := notesEnv(t)
	if at != nil {
		setClock(s, *at)
	}
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusIdle})
	saveLeadNotes(t, s, "Readings: v1.")
	v1 := ownerMessage(t, s, "conv_lead", msg)
	hubSentID(s, "conv_lead", msg, assistantwire.ConversationDelivered)
	return s, f, v1
}

func wantNodePolicy(t *testing.T, s *Service, f *fakeHub, want, label string) {
	t.Helper()
	if f != nil {
		listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusWorking})
	}
	if got := nodePolicy(t, s, "conv_lead"); got != want {
		t.Fatalf("%s: %q", label, strings.TrimPrefix(got, mustSupervisionRole(t, supervisionrole.RoleLeader())))
	}
}

func wantOwnerEq(t *testing.T, s *Service, msg, want, label string) {
	t.Helper()
	if got := ownerMessage(t, s, "conv_lead", msg); got != want {
		t.Fatalf("%s: %q", label, strings.TrimPrefix(got, mustSupervisionRole(t, supervisionrole.RoleLeader())))
	}
}

func wantOwnerSub(t *testing.T, s *Service, msg, sub string) string {
	t.Helper()
	got := ownerMessage(t, s, "conv_lead", msg)
	if !strings.Contains(got, sub) {
		t.Fatalf("%s: %q missing %q", msg, got, sub)
	}
	return got
}

func TestDirectionNotesOwnerNoticeSettlesItsOwnMessage(t *testing.T) {
	at := time.Date(2026, 11, 20, 1, 2, 3, 0, time.UTC)
	s, f, v1 := notesEnvV1(t, "m-1", &at)
	ownerMessage(t, s, "conv_lead", "m-2") // its notice never comes
	setClock(s, at.Add(time.Minute))
	saveLeadNotes(t, s, "Readings: v2.")
	wantOwnerSub(t, s, "m-3", "Readings: v2.")
	hubSentID(s, "conv_lead", "m-3", assistantwire.ConversationFailed)
	wantNodePolicy(t, s, f, v1, "after its own refusal")
	wantOwnerEq(t, s, "m-4", v1, "later message of turn")
	hubSentID(s, "conv_lead", "m-4", assistantwire.ConversationDelivered)
}

func TestDirectionNotesReplayedMessageMovesNothing(t *testing.T) {
	s, f, v1 := notesEnvV1(t, "m-1", nil)
	saveLeadNotes(t, s, "Readings: v2.")
	wantOwnerEq(t, s, "m-1", v1, "replay moved block")
	wantOwnerSub(t, s, "m-2", "Readings: v2.")
	hubSentID(s, "conv_lead", "m-2", assistantwire.ConversationFailed)
	wantNodePolicy(t, s, f, v1, "taken to run")
}

func TestDirectionNotesOlderHubNoticeWithoutAnID(t *testing.T) {
	s, f := notesEnv(t)
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusIdle})
	saveLeadNotes(t, s, "Readings: v1.")
	v1 := ownerMessage(t, s, "conv_lead", "m-1")
	hubSent(s, "conv_lead", assistantwire.ConversationDelivered)
	saveLeadNotes(t, s, "Readings: v2.")
	wantOwnerSub(t, s, "m-2", "Readings: v2.")
	hubSent(s, "conv_lead", assistantwire.ConversationFailed)
	wantNodePolicy(t, s, f, v1, "taken to run")
}

func TestDirectionNotesSendThatNeverReachedTheComputerIsNotTaken(t *testing.T) {
	fromBus := func(code string) error { return busError(&rpc.Error{Code: code, Message: code}) }
	for _, tc := range []struct {
		name  string
		err   error
		taken bool
	}{
		{"offline", fmt.Errorf("server: %w", apierr.ErrOffline), false},
		{"offline, from the bus", fromBus(CodeMachineOffline), false},
		{"reconnecting, as the devices layer answers it", &rpc.Error{Code: devicewire.CodeNodeReconnecting, Message: "reconnecting", Data: json.RawMessage(`{"delivered":"none","retryable":true}`)}, false},
		{"reconnecting, from the bus without its data", fromBus(devicewire.CodeNodeReconnecting), false},
		{"not one of the hub's", fmt.Errorf("%w %q", ErrNoDevice, "server"), false},
		{"not one of the hub's, from the bus", fromBus(CodeNoDevice), false},
		{"cancelled before it left", rpc.NotSent(context.Canceled), false},
		{"its time ran out before it left", rpc.NotSent(context.DeadlineExceeded), false},
		{"not written behind a long write", fmt.Errorf("%w (%w)", context.DeadlineExceeded, rpc.ErrNotWritten), false},
		{"the bus down", bus.ErrOffline, false},
		{"the bus suspended", rpc.ErrSuspended, false},
		{"node_outdated from the devices layer", &rpc.Error{Code: proto.CodeNodeOutdated, Message: "update Persona on this computer"}, false},
		{"the conversation is gone", errors.New("conversation conv_lead is gone"), false},
		{"cancelled after it was written", context.Canceled, true},
		{"its time ran out with the request out", context.DeadlineExceeded, true},
		{"the link dropped while it went", rpc.ErrDropped, true},
		{"the hub's deadline with the node on it", &rpc.Error{Code: devicewire.CodeDeadline, Message: "deadline"}, true},
		{"the node's link closed while it went, from the bus", fromBus(CodeNodeClosed), true},
		{"the node may have typed it", &rpc.Error{Code: "send_failed", Message: "send failed", Data: json.RawMessage(`{"delivered":"unknown"}`)}, true},
		{"a node error without a code", &rpc.Error{Message: "the pane closed"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := notesEnv(t)
			listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusIdle})
			saveLeadNotes(t, s, "Readings: v1.")
			v1 := dispatchedPolicy(t, s, "conv_lead")
			saveLeadNotes(t, s, "Readings: v2.")
			f.answerNode(DeviceSessionSend, func(string, json.RawMessage) (any, error) { return nil, tc.err })
			v2, err := managerSend(s, "conv_lead")
			if err == nil || !strings.Contains(v2, "Readings: v2.") {
				t.Fatalf("the send: %v, carrying %q", err, v2)
			}
			want := v1
			if tc.taken {
				want = v2
			}
			wantNodePolicy(t, s, f, want, "taken to run")
		})
	}
}

func TestDirectionNotesRetryTheHubSendsSettlesTheBlockItCarried(t *testing.T) {
	at := time.Date(2026, 11, 20, 1, 2, 3, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		later   time.Duration
		outcome string
		taken   bool
	}{
		{"the first attempt never claimed, the retry taken", 0, assistantwire.ConversationDelivered, true},
		{"the first attempt's notice lost, the retry taken late", 9 * time.Minute, assistantwire.ConversationDelivered, true},
		{"the retry refused", 0, assistantwire.ConversationFailed, false},
		{"the retry refused late", 9 * time.Minute, assistantwire.ConversationFailed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, v1 := notesEnvV1(t, "m-0", &at)
			saveLeadNotes(t, s, "Readings: v2.")
			v2 := wantOwnerSub(t, s, "m-1", "Readings: v2.")
			setClock(s, at.Add(tc.later))
			wantOwnerEq(t, s, "m-1", v2, "retry block")
			setClock(s, at.Add(tc.later+2*time.Minute))
			hubSentID(s, "conv_lead", "m-1", tc.outcome)
			want := v1
			if tc.taken {
				want = v2
			}
			wantNodePolicy(t, s, f, want, "taken to run")
			wantOwnerEq(t, s, "m-2", want, "later message of turn")
		})
	}
}

func TestDirectionNotesRetryAnsweredFromTheRecordMovesNothing(t *testing.T) {
	at := time.Date(2026, 11, 20, 1, 2, 3, 0, time.UTC)
	s, f, v1 := notesEnvV1(t, "m-0", &at)
	saveLeadNotes(t, s, "Readings: v2.")
	v2 := ownerMessage(t, s, "conv_lead", "m-1")
	saveLeadNotes(t, s, "Readings: v3.")
	setClock(s, at.Add(time.Minute))
	wantOwnerEq(t, s, "m-1", v2, "retry carries")
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusWorking})
	setClock(s, at.Add(notesOwnerWait))
	wantNodePolicy(t, s, nil, v1, "while a notice can still come")
	setClock(s, at.Add(time.Minute+notesOwnerWait))
	wantNodePolicy(t, s, nil, v2, "once none can")
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusIdle})
	wantOwnerSub(t, s, "m-2", "Readings: v3.")
}

func TestDirectionNotesRetryAfterALaterMessageWasTaken(t *testing.T) {
	s, f, _ := notesEnvV1(t, "m-0", nil)
	saveLeadNotes(t, s, "Readings: v2.")
	ownerMessage(t, s, "conv_lead", "m-1")
	saveLeadNotes(t, s, "Readings: v3.")
	v3 := ownerMessage(t, s, "conv_lead", "m-2")
	hubSentID(s, "conv_lead", "m-2", assistantwire.ConversationDelivered)
	wantOwnerEq(t, s, "m-1", v3, "retry carries")
	hubSentID(s, "conv_lead", "m-1", assistantwire.ConversationDelivered)
	wantNodePolicy(t, s, f, v3, "taken to run")
}

func TestDirectionNotesNoticeWithoutAnIDOnceTheHubNamesMessages(t *testing.T) {
	s, f := notesEnv(t)
	hub := newNoticeBus(t, s)
	hub.hello()
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusIdle})
	saveLeadNotes(t, s, "Readings: v1.")
	ownerMessage(t, s, "conv_lead", "m-0")
	hub.sent("m-0", assistantwire.ConversationDelivered)
	saveLeadNotes(t, s, "Readings: v2.")
	v2 := ownerMessage(t, s, "conv_lead", "m-1")
	hub.sent("", assistantwire.ConversationFailed)
	hub.sent("m-1", assistantwire.ConversationDelivered)
	wantNodePolicy(t, s, f, v2, "taken to run")
	late := hub.read("m-x", assistantwire.ConversationDelivered)
	hub.hello()
	hub.handle(late)
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusIdle})
	saveLeadNotes(t, s, "Readings: v3.")
	wantOwnerSub(t, s, "m-2", "Readings: v3.")
	hub.sent("", assistantwire.ConversationFailed)
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusWorking})
	wantOwnerEq(t, s, "m-3", v2, "after new connection")
	hub.sent("", assistantwire.ConversationDelivered)
}

func TestDirectionNotesMessagesWithAndWithoutIDs(t *testing.T) {
	const failed, delivered = assistantwire.ConversationFailed, assistantwire.ConversationDelivered
	for _, tc := range []struct {
		name, first, second, after, want string
		namedFirst                       bool
	}{
		{"the one without an id refused, then the other taken", failed, delivered, "v1", "v2", false},
		{"the one without an id taken, then the other refused", delivered, failed, "v3", "v3", false},
		{"the one with an id refused, then the other taken", failed, delivered, "v1", "v3", true},
		{"both refused", failed, failed, "v1", "v1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, _ := notesEnvV1(t, "m-0", nil)
			saveLeadNotes(t, s, "Readings: v2.")
			wantOwnerSub(t, s, "m-1", "Readings: v2.")
			saveLeadNotes(t, s, "Readings: v3.")
			if got := ownerPolicy(t, s, "conv_lead"); !strings.Contains(got, "Readings: v3.") {
				t.Fatalf("message without id: %q", got)
			}
			notice := func(named bool, outcome string) {
				if named {
					hubSentID(s, "conv_lead", "m-1", outcome)
				} else {
					hubSent(s, "conv_lead", outcome)
				}
			}
			expect := func(what, want string) {
				t.Helper()
				if got := nodePolicy(t, s, "conv_lead"); !strings.Contains(got, "Readings: "+want+".") {
					t.Fatalf("%s: %q want %s", what, got, want)
				}
			}
			listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusWorking})
			notice(tc.namedFirst, tc.first)
			expect("first notice", tc.after)
			notice(!tc.namedFirst, tc.second)
			expect("both notices", tc.want)
		})
	}
}

func TestDirectionNotesRetryWhileALaterMoveIsInFlight(t *testing.T) {
	for _, outcome := range []string{assistantwire.ConversationDelivered, assistantwire.ConversationFailed} {
		t.Run(outcome, func(t *testing.T) {
			s, f, _ := notesEnvV1(t, "m-0", nil)
			saveLeadNotes(t, s, "Readings: v2.")
			ownerMessage(t, s, "conv_lead", "m-1")
			saveLeadNotes(t, s, "Readings: v3.")
			v3 := ownerMessage(t, s, "conv_lead", "m-2")
			wantOwnerEq(t, s, "m-1", v3, "retry carries")
			hubSentID(s, "conv_lead", "m-1", outcome)
			hubSentID(s, "conv_lead", "m-2", assistantwire.ConversationDelivered)
			wantNodePolicy(t, s, f, v3, "taken to run")
		})
	}
}

func TestDirectionNotesRetryRefusedSettlesNothing(t *testing.T) {
	at := time.Date(2026, 11, 20, 1, 2, 3, 0, time.UTC)
	s, f, v1 := notesEnvV1(t, "m-0", &at)
	saveLeadNotes(t, s, "Readings: v2.")
	v2 := ownerMessage(t, s, "conv_lead", "m-1")
	setClock(s, at.Add(9*time.Minute))
	if _, err := ownerParams(t, s, "conv_lead", map[string]any{"text": "go on", "client_msg_id": "m-1", "model": "not a model id!"}); err == nil {
		t.Fatal("a bad model was taken")
	}
	wantNodePolicy(t, s, f, v1, "while the first attempt waits")
	setClock(s, at.Add(notesOwnerWait))
	wantNodePolicy(t, s, nil, v2, "once its notice can no longer come")
}

func TestDirectionNotesNoticeOfAnUnknownOutcomeKeepsTheBlock(t *testing.T) {
	s, f, _ := notesEnvV1(t, "m-0", nil)
	saveLeadNotes(t, s, "Readings: v2.")
	v2 := ownerMessage(t, s, "conv_lead", "m-1")
	hubSentID(s, "conv_lead", "m-1", assistantwire.ConversationUnknown)
	wantNodePolicy(t, s, f, v2, "taken to run")
	wantOwnerEq(t, s, "m-2", v2, "later message of turn")
}

func TestDirectionNotesSendWithoutAHandleTakesTheConfirmedBlock(t *testing.T) {
	for _, outcome := range []string{assistantwire.ConversationFailed, assistantwire.ConversationDelivered} {
		t.Run(outcome, func(t *testing.T) {
			s, f, v1 := notesEnvV1(t, "m-1", nil)
			saveLeadNotes(t, s, "Readings: v2.")
			v2 := ownerMessage(t, s, "conv_lead", "m-2")
			wantNodePolicy(t, s, nil, v1, "the node's own message took a block in flight")
			hubSentID(s, "conv_lead", "m-2", outcome)
			want := v1
			if outcome == assistantwire.ConversationDelivered {
				want = v2
			}
			wantNodePolicy(t, s, f, want, "taken to run")
		})
	}
}

func TestDirectionNotesKeptWhenTheOutcomeIsNeverLearned(t *testing.T) {
	at := time.Date(2026, 11, 20, 1, 2, 3, 0, time.UTC)
	s, f, v1 := notesEnvV1(t, "m-1", &at)
	saveLeadNotes(t, s, "Readings: v2.")
	v2 := ownerMessage(t, s, "conv_lead", "m-2")
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusWorking})
	setClock(s, at.Add(notesOwnerWait-time.Second))
	wantNodePolicy(t, s, nil, v1, "while its notice can still come")
	setClock(s, at.Add(notesOwnerWait))
	wantNodePolicy(t, s, nil, v2, "once it can no longer come")
	listLeads(f, proto.Session{SessionID: "conv_lead", Status: proto.StatusIdle})
	saveLeadNotes(t, s, "Readings: v3.")
	v3 := wantOwnerSub(t, s, "m-3", "Readings: v3.")
	s2 := newServiceOn(t, f, s.store())
	hubSentID(s2, "conv_lead", "m-3", assistantwire.ConversationFailed)
	wantNodePolicy(t, s2, f, v3, "after a restart")
}

func TestLeadersListNotesAtNullWithoutNotes(t *testing.T) {
	s, _ := notesEnv(t)
	listed := listedNotesAtRaw(t, s, "conv_lead")
	if listed == nil || string(listed) != "null" {
		t.Fatalf("notes_at without notes: %s, want null", listed)
	}
	putNotesAnswer(t, s, `{"notes":"Readings: A.","notes_at":`+string(listed)+`}`, http.StatusOK)
	if got := putNotesAnswer(t, s, `{"notes":"Readings: B.","notes_at":`+string(listed)+`}`, http.StatusConflict); got.Notes != "Readings: A." {
		t.Fatalf("second editor: %+v", got)
	}
}

func TestEndDirectionPreservesDisplayedTitle(t *testing.T) {
	ctx := context.Background()
	f := healthHub()
	s := newTestService(t, f)
	leadCustom := "lead-custom"
	leadPrefixed := "lead-prefixed"
	setSettings(t, s, func(v *Settings) {
		v.MachineID = "server"
		v.Main = "main-0"
		v.Leaders = []string{leadCustom, leadPrefixed}
	})
	f.setSessions("server",
		proto.Session{MachineID: "server", SessionID: "main-0", Assistant: true, Status: proto.StatusIdle},
		proto.Session{MachineID: "server", SessionID: leadCustom, Assistant: true, Status: proto.StatusIdle},
		proto.Session{MachineID: "server", SessionID: leadPrefixed, Assistant: true, Status: proto.StatusIdle},
	)

	s.titleSet("server", leadCustom, "1206 | 探索 | 自编译与多机升级方案落地", titleAuto)
	s.titleSet("server", leadPrefixed, "1206 | 探索 | ENFP成长追踪系统搭建", titleAuto)

	if _, err := s.makeDirection(ctx, leadCustom, "", "", ""); err != nil {
		t.Fatalf("makeDirection custom: %v", err)
	}
	if err := s.setDirectionName(ctx, leadCustom, "滚动升级", directionByUser); err != nil {
		t.Fatalf("setDirectionName: %v", err)
	}
	if _, err := s.makeDirection(ctx, leadPrefixed, "", "", ""); err != nil {
		t.Fatalf("makeDirection prefixed: %v", err)
	}

	mustEndDir(t, s, leadCustom)
	mustEndDir(t, s, leadPrefixed)

	titles, ok := s.conversationTitles()
	if !ok {
		t.Fatal("conversationTitles unavailable")
	}
	if got := titles[leadCustom]; got.title != "滚动升级" {
		t.Fatalf("custom title after endDirection = %+v, want title=%q", got, "滚动升级")
	}
	if by, _ := s.titleOf(leadCustom); by != titleByUser {
		t.Fatalf("custom title by after endDirection = %q, want %q", by, titleByUser)
	}
	if got := titles[leadPrefixed]; got.title != "ENFP成长追踪系统搭建" {
		t.Fatalf("prefixed title after endDirection = %+v, want title=%q", got, "ENFP成长追踪系统搭建")
	}
}
