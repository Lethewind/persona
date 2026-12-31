package logicalhistory

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"slices"
	"testing"
	"time"
)

// toldHub keeps the live events told to the apps.
type toldHub struct {
	ports.Hub
	events []devicewire.NodeEvent
}

func (h *toldHub) Tell(_ string, params any) error {
	h.events = append(h.events, params.(devicewire.NodeEvent))
	return nil
}

// markServices keeps what the manager itself heard.
type markServices struct {
	DeviceServices
	HistoryFeedServices
	heard []string
}

func (*markServices) HistorySignal(string, string, json.RawMessage) {}

func (*markServices) PhysicalSameMachine(a, b string) bool { return a == b }

func (w *markServices) NodeEvent(_, _ string, raw json.RawMessage) bool {
	w.heard = append(w.heard, string(raw))
	return true
}

type markHost struct {
	fakeHost
	hub        *toldHub
	conv       *db.LogicalConversation
	supervises bool
}

func (h markHost) Hub() ports.Hub { return h.hub }

func (h markHost) Supervises(context.Context, string) bool { return h.supervises }

func (h markHost) LogicalConversation(context.Context, ports.LogicalConversationStore, string, string) (*db.LogicalConversation, error) {
	return h.conv, nil
}

type markLab struct {
	*testing.T
	c        *Component
	hub      *toldHub
	w        *markServices
	folds    bool
	detaches bool
	next     int
}

func newMarkLab(t *testing.T, supervises bool) *markLab {
	conv := &db.LogicalConversation{MachineID: "server", SessionID: "main", History: "logical:h1",
		Segments: []logwire.Segment{{ID: "seg-1", Ordinal: 1, MachineID: "server", SessionID: "live", SourceHistory: "h-live", Offset: 100, State: "active"}}}
	lab := &markLab{T: t, hub: &toldHub{}, w: &markServices{}, folds: true}
	base := platformtest.NewBase(t)
	base.SetStore(struct {
		*platformtest.MemStore
		ports.LogicalConversationStore
	}{base.MemStore(), nil})
	lab.c = New(markHost{fakeHost{base}, lab.hub, conv, supervises},
		WithDeviceServices(lab.w), WithHistoryFeedServices(lab.w),
		WithReplyMarks(
			func(context.Context) bool { return lab.folds }, func(context.Context) bool { return lab.detaches }))
	return lab
}

func (l *markLab) push(items ...proto.Item) {
	l.Helper()
	from := l.next
	for i := range items {
		items[i].Seq, items[i].TS = l.next, time.Unix(1700000000+int64(l.next), 0)
		l.next++
	}
	raw, err := json.Marshal(map[string]any{"session_id": "live", "history": "h-live", "from_seq": from, "to_seq": l.next, "items": items})
	if err != nil {
		l.Fatal(err)
	}
	heard := len(l.w.heard)
	l.c.NodeEvent("server", "session.items", raw)
	if len(l.w.heard) != heard+1 {
		l.Fatal("the push did not reach the manager")
	}
}

type markedPush struct {
	SessionID string       `json:"session_id"`
	History   string       `json:"history"`
	From      int          `json:"from_seq"`
	To        int          `json:"to_seq"`
	Items     []proto.Item `json:"items"`
}

// last decodes the last push told to the apps and the texts it marks.
func (l *markLab) last() (p markedPush, marked []string) {
	l.Helper()
	if err := json.Unmarshal(l.hub.events[len(l.hub.events)-1].Params, &p); err != nil {
		l.Fatal(err)
	}
	for _, it := range p.Items {
		if it.SupervisionUser {
			marked = append(marked, it.Text)
		}
	}
	return p, marked
}

func (l *markLab) wantMarks(want ...string) markedPush {
	l.Helper()
	p, got := l.last()
	if !slices.Equal(got, want) {
		l.Fatalf("marked %q, want %q", got, want)
	}
	return p
}

func markInput(id, kind string) proto.Item {
	return proto.Item{ID: id, Role: "user", Kind: proto.KindText, Text: "Automated input.", Source: &proto.MessageSource{Kind: kind}}
}

func markText(id, text string) proto.Item {
	return proto.Item{ID: id, Role: "assistant", Kind: proto.KindText, Text: text}
}

func markClose(id string) proto.Item {
	return proto.Item{ID: id, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{DurationMS: 5, Source: "test"}}
}

func markCall(id, name string) proto.Item {
	return proto.Item{ID: id, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: id, ToolName: name, ToolInput: json.RawMessage(`{}`)}
}

func markResult(id, call, text string) proto.Item {
	return proto.Item{ID: id, Role: "user", Kind: proto.KindToolResult, ToolUseID: call, Text: text}
}

// The reply streams unmarked, since it may still turn out to be progress of a silent round, and goes out marked by the
// push that closes the round: before an app that folds closed rounds by itself hides it (#38608).
func TestLivePushMarksTheReplyWhenItsRoundCloses(t *testing.T) {
	for _, kind := range []string{proto.SourceConversation, proto.SourceSupervision, proto.SourceNotice} {
		t.Run(kind, func(t *testing.T) {
			lab := newMarkLab(t, true)
			lab.push(markInput("u1", kind), markCall("read", "Bash"), markResult("r1", "read", "ok"))
			lab.push(markText("a1", "The delegated comparison is ready."))
			lab.wantMarks()
			lab.push(markClose("d1"))
			p := lab.wantMarks("The delegated comparison is ready.")
			if p.SessionID != "main" || p.History != "logical:h1" || p.From != 104 || p.To != 105 || len(p.Items) != 2 || p.Items[0].Seq != 103 {
				t.Fatalf("closing push = %+v", p)
			}
			lab.push(markInput("u2", kind))
			lab.wantMarks() // sent once
			for _, raw := range lab.w.heard {
				if containsMark(raw) {
					t.Fatalf("the manager's own copy is marked: %s", raw)
				}
			}
		})
	}
}

func containsMark(raw string) bool {
	var p markedPush
	return json.Unmarshal([]byte(raw), &p) == nil && slices.ContainsFunc(p.Items, func(it proto.Item) bool { return it.SupervisionUser })
}

func TestLivePushMarksARoundPushedWhole(t *testing.T) {
	lab := newMarkLab(t, true)
	lab.push(markInput("u1", proto.SourceConversation), markText("a1", "Whole reply."), markClose("d1"))
	if p := lab.wantMarks("Whole reply."); len(p.Items) != 3 {
		t.Fatalf("items = %+v", p.Items)
	}
}

func TestLivePushNeverMarksASilentRound(t *testing.T) {
	lab := newMarkLab(t, true)
	lab.push(markInput("u1", proto.SourceSupervision), markText("a1", "Nothing to report."))
	lab.push(markCall("fin", "mcp__persona__supervision_finish"), markResult("r1", "fin", `{"visibility":"silent"}`), markClose("d1"))
	lab.push(markInput("u2", proto.SourceSupervision))
	lab.c.settleReplyMarks("server", []proto.Session{{SessionID: "main", Status: proto.StatusIdle}})
	for _, ev := range lab.hub.events {
		if containsMark(string(ev.Params)) {
			t.Fatalf("silent round marked: %s", ev.Params)
		}
	}
}

// A runtime that writes no closing record settles the round by leaving its turn.
func TestSessionAtRestSettlesTheLastReply(t *testing.T) {
	lab := newMarkLab(t, true)
	lab.push(markInput("u1", proto.SourceConversation), markText("a1", "Done without a closing record."))
	told := len(lab.hub.events)
	rows := func(status string) []proto.Session { return []proto.Session{{SessionID: "main", Status: status}} }
	lab.c.settleReplyMarks("server", rows(proto.StatusWorking))
	if len(lab.hub.events) != told {
		t.Fatal("a running turn was settled")
	}
	lab.c.settleReplyMarks("server", rows(proto.StatusIdle))
	p := lab.wantMarks("Done without a closing record.")
	if len(lab.hub.events) != told+1 || p.From != p.To || p.History != "logical:h1" {
		t.Fatalf("settling push = %+v", p)
	}
	lab.c.settleReplyMarks("server", rows(proto.StatusIdle))
	if len(lab.hub.events) != told+1 {
		t.Fatal("the reply was sent again")
	}
}

// A push has no timeline_entries, so a round that failed while the app was open carries the mark instead (#45094).
func TestLivePushMarksAFailedRound(t *testing.T) {
	lab := newMarkLab(t, true)
	failed := markText("a1", "The remote endpoint timed out.")
	failed.IsError = true
	lab.push(markInput("u1", proto.SourcePatrol), markCall("sync", "Bash"), markResult("r1", "sync", "504"), failed)
	lab.wantMarks() // its turn may still go on
	lab.c.settleReplyMarks("server", []proto.Session{{SessionID: "main", Status: proto.StatusIdle}})
	lab.wantMarks("The remote endpoint timed out.")
}

// The settling push starts where the pushes ended: iOS 1.0.1 reads the whole page again for one behind its cursor.
func TestSettlingPushStaysAtTheAppsCursor(t *testing.T) {
	for name, trailing := range map[string]bool{"reply last": false, "a push without items after it": true} {
		t.Run(name, func(t *testing.T) {
			lab := newMarkLab(t, true)
			lab.push(markInput("u1", proto.SourceConversation), markText("a1", "Done without a closing record."))
			if trailing {
				lab.next += 3 // lines that show nothing
				lab.push()
			}
			var covered markedPush
			for _, ev := range lab.hub.events {
				if err := json.Unmarshal(ev.Params, &covered); err != nil {
					t.Fatal(err)
				}
			}
			lab.c.settleReplyMarks("server", []proto.Session{{SessionID: "main", Status: proto.StatusIdle}})
			if p := lab.wantMarks("Done without a closing record."); p.From != covered.To || p.To != covered.To {
				t.Fatalf("settling push spans %d..%d, the apps are at %d", p.From, p.To, covered.To)
			}
		})
	}
}

// The row can lag behind the push that opens the next round, whose first words may be progress of a silent round.
func TestARestingRowDoesNotSettleTheNextRound(t *testing.T) {
	lab := newMarkLab(t, true)
	lab.push(markInput("u1", proto.SourceConversation), markText("a1", "First reply."), markClose("d1"))
	lab.c.settleReplyMarks("server", []proto.Session{{SessionID: "main", Status: proto.StatusIdle}})
	lab.push(markInput("u2", proto.SourceSupervision))
	lab.push(markText("a2", "Checking the task."))
	lab.wantMarks()
}

func TestLivePushMarksTheOwnersReplyAfterAMidTurnNotice(t *testing.T) {
	lab := newMarkLab(t, true)
	lab.push(proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Compare the two samples."},
		markCall("read", "Bash"), markResult("r1", "read", "ok"), markInput("n1", proto.SourceNotice))
	lab.push(markText("a1", "The second sample is newer."), markClose("d1"))
	lab.wantMarks("The second sample is newer.")
}

func TestLivePushStaysAsItCameWithoutFolding(t *testing.T) {
	for name, set := range map[string]func(*markLab) *markLab{
		"folding off":           func(l *markLab) *markLab { l.folds = false; return l },
		"moved to Notification": func(l *markLab) *markLab { l.detaches = true; return l },
		"a worker":              func(l *markLab) *markLab { return newMarkLab(l.T, false) },
	} {
		t.Run(name, func(t *testing.T) {
			lab := set(newMarkLab(t, true))
			lab.push(markInput("u1", proto.SourceConversation), markText("a1", "A reply."), markClose("d1"))
			lab.wantMarks()
			if got := string(lab.hub.events[0].Params); got != lab.w.heard[0] {
				t.Fatalf("the push changed: %s", got)
			}
		})
	}
}

func TestDedicatedRequestOnSplitLiveReply(t *testing.T) {
	lab := newMarkLab(t, true)
	input := markInput("u1", proto.SourceSupervision)
	input.Source.TurnModel = "reviewer"
	lab.push(input)
	reply := markText("a1", "The review is ready.")
	reply.Model = "reviewer"
	lab.push(reply)
	if got := lab.wantMarks().Items[0].TurnModel; got != "reviewer" {
		t.Fatalf("stream request = %q", got)
	}
	lab.push(markClose("d1"))
	if got := lab.wantMarks(reply.Text).Items[0].TurnModel; got != "reviewer" {
		t.Fatalf("settled request = %q", got)
	}
	reply.ID = "a2"
	lab.push(proto.Item{ID: "u2", Role: "user", Kind: proto.KindText, Text: "Next"}, reply)
	if got := lab.wantMarks().Items[1].TurnModel; got != "" {
		t.Fatalf("owner inherited %q", got)
	}
}
