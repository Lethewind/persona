package logicalhistory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
)

var errNoSource = errors.New("the source was asked")

// storedHost is durable history's Host for a conversation its machine lists no more: the stored pages answer it.
type storedHost struct{ *platformtest.FakeBase }

func (storedHost) ConversationAvailable(context.Context, string, string) error { return nil }
func (storedHost) Eligible(context.Context, string, string) bool               { return true }
func (storedHost) ListedSession(context.Context, string, string) (proto.Session, bool) {
	return proto.Session{}, false
}
func (storedHost) ListedSessions(context.Context, string) ([]proto.Session, bool) { return nil, false }
func (storedHost) LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return nil, nil
}
func (storedHost) ObserveLogical(context.Context, string, string, string, string, int, int64) error {
	return nil
}
func (storedHost) PhysicalAliases(machine string) []string { return []string{machine} }
func (storedHost) SameMachine(a, b string) bool            { return a == b }
func (storedHost) Shadows(context.Context) func(string, string) bool {
	return func(string, string) bool { return false }
}

// turnPageHost is logical history's Host over the real durable history component.
type turnPageHost struct {
	fakeHost
	answer func(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, bool, error)
}

func (h turnPageHost) HistoryAnswer(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, bool, error) {
	return h.answer(ctx, machine, method, raw)
}

func (turnPageHost) ReadPhysical(context.Context, string, string, any) (json.RawMessage, error) {
	return nil, errNoSource
}

// turnPages is one logical conversation of a single live segment, stored in Postgres.
type turnPages struct {
	store   *db.DB
	durable *durablehistory.Component
	logical *Component
	conv    *db.LogicalConversation
	sources inputStore
}

func newTurnPages(tb testing.TB, session string) *turnPages {
	tb.Helper()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		tb.Skip(dbtest.Env + " not set")
	}
	store, err := db.Open(tb.Context(), dsn, db.ManagerSet)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(store.Close)
	p := &turnPages{store: store, conv: &db.LogicalConversation{MachineID: "box", SessionID: session, History: "public", Epoch: 1,
		Segments: []logwire.Segment{{ID: "one", Ordinal: 1, State: "active", MachineID: "box", SessionID: session, Engine: "codex", SourceHistory: "h1"}}}}
	p.sources = inputStore{conv: p.conv}
	base := platformtest.NewBase(tb)
	base.SetStore(store)
	base.HandleCalls(func(context.Context, string, string, any) (any, error) { return nil, errNoSource })
	p.durable = durablehistory.New(storedHost{base})
	p.logical = New(turnPageHost{fakeHost{base}, p.durable.Answer})
	return p
}

// turnItems are lines source lines, a prompt opening every turn lines, the rest a tool call and its result in one
// line with a body of about 1 KB.
func turnItems(from, through, turn int) []proto.Item {
	body := strings.Repeat("output ", 150)
	items := make([]proto.Item, 0, 2*(through-from+1))
	for seq := from; seq <= through; seq++ {
		if turn > 0 && seq%turn == 1 {
			items = append(items, proto.Item{ID: fmt.Sprintf("%d#0", seq), Seq: seq, Role: "user", Kind: proto.KindText, Text: fmt.Sprintf("Question %d", seq)})
			continue
		}
		use := fmt.Sprintf("t%d", seq)
		items = append(items,
			proto.Item{ID: fmt.Sprintf("%d#0", seq), Seq: seq, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: use, ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"date"}`)},
			proto.Item{ID: fmt.Sprintf("%d#1", seq), Seq: seq, Role: "user", Kind: proto.KindToolResult, ToolUseID: use, Text: body})
	}
	return items
}

func (p *turnPages) put(tb testing.TB, from, through int, items []proto.Item) {
	tb.Helper()
	page := db.ConversationPage{MachineID: "box", SessionID: p.conv.SessionID, History: "h1", Revision: int64(through),
		FromSeq: from, ThroughSeq: through, Tail: true, Items: items}
	if from > 0 {
		page.ExpectedHistory = "h1"
	}
	if err := p.store.PutConversationPage(tb.Context(), page); err != nil {
		tb.Fatal(err)
	}
}

func (p *turnPages) call(ctx context.Context, params map[string]any) (json.RawMessage, error) {
	params["session_id"] = p.conv.SessionID
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	return p.logical.Call(ctx, p.sources, p.conv, assistantwire.DeviceSessionItems, raw)
}

func BenchmarkTurnPage(b *testing.B) {
	for _, bench := range []struct {
		name        string
		lines, turn int
		direct      bool
		params      map[string]any
	}{
		{"last turn of a long conversation", 6000, 20, false, map[string]any{"turns": 1, "lazy_images": true}},
		{"three turns of a long conversation", 6000, 20, false, map[string]any{"turns": 3, "lazy_images": true}},
		{"ten turns of a long conversation", 6000, 20, false, map[string]any{"turns": 10, "lazy_images": true}},
		{"ten folded turns read from durable history", 6000, 20, true, map[string]any{"turns": 10, "lazy_images": true, "fold_background": true}},
		{"one turn longer than the page", 6000, 0, false, map[string]any{"turns": 1, "lazy_images": true}},
		{"newest 80 rows", 6000, 20, false, map[string]any{"limit": 80, "lazy_images": true}},
	} {
		b.Run(bench.name, func(b *testing.B) {
			p := newTurnPages(b, strings.ReplaceAll(bench.name, " ", "-"))
			p.put(b, 0, bench.lines, turnItems(1, bench.lines, bench.turn))
			read := p.call
			if bench.direct {
				read = func(ctx context.Context, params map[string]any) (json.RawMessage, error) {
					params["session_id"] = p.conv.SessionID
					raw, _ := json.Marshal(params)
					out, handled, err := p.durable.Answer(ctx, "box", assistantwire.DeviceSessionItems, raw)
					if !handled {
						return nil, errNoSource
					}
					return out, err
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := read(b.Context(), bench.params); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
