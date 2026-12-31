//go:build !windows

package rewindtest_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/undelivered"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// These tests put the manager's own books behind the node: its undelivered messages and its branches, on the same store.

type undeliveredHost struct {
	*platformtest.FakeBase
	store *db.DB
}

func (h *undeliveredHost) Store() platform.Store                   { return h.store }
func (*undeliveredHost) AppLang(context.Context, string) i18n.Lang { return i18n.Default }
func (*undeliveredHost) ClaimSupervisorSettleLocked(undelivered.KeptMessage) func(context.Context) {
	return func(context.Context) {}
}
func (*undeliveredHost) Computers() ports.Devices                                    { return nil }
func (*undeliveredHost) ConversationAvailable(context.Context, string, string) error { return nil }
func (*undeliveredHost) DrainQueued(string, string)                                  {}
func (*undeliveredHost) ForgetOwnerRelayLater(context.Context, string, string)       {}
func (*undeliveredHost) Hub() ports.Hub                                              { return nil }
func (*undeliveredHost) LogicalOwnerAction(http.ResponseWriter, *http.Request, string, string, bool) bool {
	return false
}
func (*undeliveredHost) LogicalSwitchUnderWay(context.Context, string, string) bool           { return false }
func (*undeliveredHost) MarkSupervisorSettleKept(assistantwire.SessionRef, string, time.Time) {}
func (*undeliveredHost) MessageParams(context.Context, assistantwire.SendParams, bool) (map[string]any, error) {
	return nil, nil
}
func (*undeliveredHost) ReapSupervisorSettles(time.Time)                              {}
func (*undeliveredHost) RelayLaterOwnerOutcome(context.Context, string, string, bool) {}
func (*undeliveredHost) VoidHumanSend(string, string)                                 {}
func (*undeliveredHost) WithOwnerRelayLater(context.Context, string, string, string, map[string]any, bool) (func(bool), error) {
	return func(bool) {}, nil
}

// storedHeld is the held messages the store has of the conversation.
func (c *computer) storedHeld() (held []assistantwire.RewindHeld) {
	c.t.Helper()
	if raw := c.saved()[conversation].RewindHeld; len(raw) > 0 {
		if err := json.Unmarshal(raw, &held); err != nil {
			c.t.Fatal(err)
		}
	}
	return held
}

// givenUpStore says when the node asks whether a message it gave up is stored, before it tries the one behind it.
type givenUpStore struct {
	*db.DB
	asked func()
}

func (s *givenUpStore) NodeSessionStop(ctx context.Context, m, id string) (db.NodeSession, bool, error) {
	row, found, err := s.DB.NodeSessionStop(ctx, m, id)
	if strings.Contains(string(row.RewindHeld), `"refused":`) {
		s.asked()
	}
	return row, found, err
}

// A held message keeps failing over a restart. When its five minutes are up the manager's own book lists it as not delivered, by
// itself, and the conversation goes on: the one behind it, a newer one, and the next.
func TestTheManagerListsAHeldMessageThatNeverWentIn(t *testing.T) {
	c := runningOn(newManagedComputer(t, sourced()), "the first one", "the second one")
	c.set(func() { c.noLauncher = true })
	if _, err := c.rewind("sch", true, c.preview("sch").Boundary); err != nil {
		t.Fatal(err)
	}
	c.until("the first failure to be stored", func() bool { held := c.storedHeld(); return len(held) == 2 && held[0].FailedAt > 0 })
	since := c.storedHeld()[0].FailedAt
	c.restart()
	err := c.try("assistant.send", newer, nil)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "busy" || !strings.Contains(string(re.Data), `"delivered":"none"`) {
		t.Fatalf("a newer one: %v", err)
	}
	if held := c.storedHeld(); len(held) != 2 || held[0].FailedAt != since {
		t.Fatalf("after a restart %+v, want it to fail since %d", held, since)
	}

	c.stop()
	saved, held := c.saved()[conversation], c.storedHeld()
	held[0].FailedAt = time.Now().Add(2*time.Second - 5*time.Minute).Unix()
	saved.RewindHeld, _ = json.Marshal(held)
	if err := c.store.PutNodeSession(t.Context(), machine, conversation, saved); err != nil {
		t.Fatal(err)
	}
	book := undelivered.New(&undeliveredHost{FakeBase: platformtest.NewBase(t), store: c.store}, &sync.Mutex{})
	c.set(func() {
		c.manager = func(ctx context.Context, method string, params json.RawMessage) (any, bool, error) {
			if method != assistantwire.NodeHeldRefused {
				return nil, false, nil
			}
			err := book.KeepRefused(ctx, machine, params)
			if err == nil {
				c.set(func() { c.noLauncher = false })
			}
			return struct{}{}, true, err
		}
	})
	c.states = &givenUpStore{DB: c.store, asked: func() { c.set(func() { c.noLauncher = false }) }}
	c.start()
	c.got("the running question", "the second one")
	c.until("the first one to be listed", func() bool { views, ok := book.Views(t.Context()); return ok && len(views[conversation]) > 0 })
	views, ok := book.Views(t.Context())
	if !ok || len(views[conversation]) != 1 {
		t.Fatalf("not delivered: %+v", views)
	}
	if shown := views[conversation][0].Shown(); shown.State != proto.UndeliveredFailed || shown.Text != "the first one" || book.HasWaiting(conversation) {
		t.Fatalf("shown as %+v", shown)
	}
	c.call("assistant.send", newer, nil)
	c.got("the running question", "the second one", "a newer one")
	c.until("nothing to be left", func() bool { return len(c.storedHeld()) == 0 && c.saved()[conversation].PendingRewindAnchor == "" })
}

// A node that ends between two held messages sends the second one in its next life, and the first one not again.
func TestARestartBetweenTwoHeldMessages(t *testing.T) {
	c := runningOn(newManagedComputer(t, sourced()), "the first one", "the second one")
	release := c.hold()
	defer release()
	if _, err := c.rewind("sch", true, c.preview("sch").Boundary); err != nil {
		t.Fatal(err)
	}
	c.stop()
	release()
	_ = os.Remove(filepath.Join(c.home, "hold")) // the next runs answer what they get
	var asked atomic.Int32
	second := make(chan struct{})
	c.set(func() {
		c.manager = func(ctx context.Context, method string, _ json.RawMessage) (any, bool, error) {
			if method != "assistant.model" || asked.Add(1) < 2 {
				return nil, false, nil
			}
			if asked.Load() == 2 {
				close(second)
			}
			<-ctx.Done()
			return nil, true, ctx.Err()
		}
	})
	c.start()
	select {
	case <-second:
	case <-time.After(20 * time.Second):
		t.Fatal("the second one was not tried")
	}
	c.until("the store to have only the second one", func() bool { held := c.storedHeld(); return len(held) == 1 && held[0].Text == "the second one" })
	c.stop()
	c.set(func() { c.manager = nil })
	c.start()
	c.call("assistant.send", newer, nil)
	c.got("the running question", "the first one", "the second one", "a newer one")
}

// A node from before rewinds were stored leaves them out of what it puts, which clears them: it cannot apply them, and they must not
// come back with the next one.
func TestAnOlderNodeClearsAStoredRewind(t *testing.T) {
	c := newManagedComputer(t, sourced())
	c.stop()
	if err := c.store.PutNodeSession(t.Context(), machine, conversation, db.NodeSession{Launcher: "claude", Cwd: "/tmp/assistant", StartedAt: time.Now(),
		PendingRewindAnchor: "a1", PendingRewindCutUUID: "u2", PendingRewindReset: true, PendingRewindCut: json.RawMessage(`{"from":"u2","last":"a3"}`),
		RewindCuts: json.RawMessage(`[{"from":"u0","last":"a0"}]`), RewindHeld: json.RawMessage(`[{"text":"held"}]`)}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	put := make(chan struct{})
	var nodes sync.WaitGroup
	d := devices.New(devices.Options{Store: c.store, Hub: managerHub{}, DialNode: func(string) func(context.Context) (net.Conn, error) {
		return func(context.Context) (net.Conn, error) {
			ours, its := net.Pipe()
			p := rpc.New("older", its)
			p.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
				if method == "node.info" {
					return map[string]any{"os": "linux", "arch": "amd64"}, nil
				}
				return nil, errors.New("unknown method " + method)
			}
			nodes.Go(func() { _ = p.Serve(ctx, its); _ = its.Close() })
			nodes.Go(func() {
				var loaded struct {
					Keeps bool `json:"keeps_rewinds"`
				}
				if err := p.Call(ctx, "state.load", map[string]any{}, &loaded); err != nil || !loaded.Keeps {
					t.Errorf("the manager says %+v, %v", loaded, err)
				}
				_ = p.Notify("state.put", map[string]any{"session_id": conversation, "state": map[string]any{"launcher": "claude", "cwd": "/tmp/assistant"}})
				_ = p.Call(ctx, "state.load", map[string]any{}, &loaded) // read after what was put before it
				close(put)
			})
			return ours, nil
		}
	}})
	raw, _ := json.Marshal(devices.MachineConfig{ID: machine, Kind: "local"})
	d.Configure(devicewire.Config{Machines: []json.RawMessage{raw}})
	ran := make(chan struct{})
	go func() { defer close(ran); _ = d.Run(ctx) }()
	defer func() { cancel(); <-ran; nodes.Wait() }()
	select {
	case <-put:
	case <-time.After(20 * time.Second):
		t.Fatal("the node did not put its state")
	}
	if got := c.saved()[conversation]; got.PendingRewindAnchor != "" || got.PendingRewindCutUUID != "" || got.PendingRewindReset ||
		len(got.PendingRewindCut)+len(got.RewindCuts)+len(got.RewindHeld) != 0 {
		t.Fatalf("still stored: %+v", got)
	}
}

// branchesHost is the manager's side of a rewind, with the node of a managed computer.
type branchesHost struct {
	*platformtest.FakeBase
	c     *computer
	feeds []assistantwire.FeedItem

	mu     sync.Mutex
	quotes []string
}

func (h *branchesHost) Store() platform.Store                                     { return h.c.store }
func (h *branchesHost) PhysicalDevices() ports.Devices                            { return h.c.remote.(managed).d }
func (*branchesHost) IsMain(context.Context, string, string) bool                 { return true }
func (*branchesHost) CachedFeed(string, []proto.FeedID) []assistantwire.FeedItem  { return nil }
func (*branchesHost) Canonical(m string) string                                   { return m }
func (*branchesHost) ConversationAvailable(context.Context, string, string) error { return nil }
func (*branchesHost) HiddenFromExtension(context.Context, string) bool            { return false }
func (*branchesHost) HistoryRewound(string, string)                               {}
func (*branchesHost) Hub() ports.Hub                                              { return nil }
func (*branchesHost) LogicalChanged()                                             {}
func (*branchesHost) MissingTranscript(error) bool                                { return false }
func (*branchesHost) PresentFeed(context.Context, []assistantwire.FeedItem)       {}
func (*branchesHost) Refusal(context.Context, string) error                       { return nil }
func (*branchesHost) Supervises(context.Context, string) bool                     { return false }
func (h *branchesHost) SupersedeQuotes(_ context.Context, _ string, ids []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.quotes = append(h.quotes, ids...)
}
func (h *branchesHost) RawFeed(context.Context, string, time.Time) ([]assistantwire.FeedItem, error) {
	return h.feeds, nil
}
func (*branchesHost) Handoff(string, []prompts.HandoffTurn, bool) (json.RawMessage, error) {
	return nil, nil
}
func (*branchesHost) HistoryAnswer(context.Context, string, string, json.RawMessage) (json.RawMessage, bool, error) {
	return nil, false, nil
}
func (*branchesHost) ListedSession(context.Context, string, string) (proto.Session, bool) {
	return proto.Session{}, false
}
func (*branchesHost) LogicalConversation(context.Context, ports.LogicalConversationStore, string, string) (*db.LogicalConversation, error) {
	return nil, nil
}
func (*branchesHost) LogicalRewind(context.Context, string, devicewire.NodeCall) (json.RawMessage, bool, error) {
	return nil, false, nil
}
func (*branchesHost) ReadPhysical(context.Context, string, string, any) (json.RawMessage, error) {
	return nil, nil
}
func (*branchesHost) UnwrittenSegmentReadable(context.Context, *db.LogicalConversation, logwire.Segment) bool {
	return false
}

// rewindKept rewinds c through the manager's branches, and returns the one it kept with the ids of its items.
func (h *branchesHost) rewindKept(params string) (br *db.ConversationBranch, ids []string) {
	t := h.c.t
	t.Helper()
	out, err := logicalhistory.New(h).Rewind(t.Context(), machine, devicewire.NodeCall{MachineID: machine, Method: assistantwire.DeviceSessionRewind,
		Params: json.RawMessage(`{"session_id":"` + conversation + `","restore":"conversation","reason":"rewind",` + params + `}`)})
	if err != nil {
		t.Fatal(err)
	}
	var ans struct {
		BranchID proto.BranchID `json:"branch_id"`
		Target   string         `json:"target_item_id"`
	}
	_ = json.Unmarshal(out, &ans)
	br, items, err := h.c.store.GetCommittedBranch(t.Context(), machine, conversation, ans.BranchID)
	if err != nil || br == nil || string(br.ReplacedItemID) != ans.Target {
		t.Fatalf("branch %+v, %v; answer %s", br, err, out)
	}
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	return br, ids
}

// The manager's branch, quotes and cards are of what the node left out, with the refused turn before the message that was asked for.
func TestTheManagerKeepsWhatTheNodeCut(t *testing.T) {
	at := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	stamped := func(l map[string]any, minute int) map[string]any {
		l["timestamp"] = at.Add(time.Duration(minute) * time.Minute).Format(time.RFC3339)
		return l
	}
	refusal := stamped(line("assistant", "a2", "u2", "API Error: refusal"), 1)
	refusal["isApiErrorMessage"], refusal["message"].(map[string]any)["stop_reason"] = true, "refusal"
	c := newManagedComputer(t, []any{stamped(line("user", "u1", "", "Hi"), 0), stamped(line("assistant", "a1", "u1", "Hello"), 0),
		stamped(line("user", "u2", "a1", "the refused question"), 1), refusal,
		stamped(line("user", "u3", "a2", "the next question"), 2), stamped(line("assistant", "a3", "u3", "refused too"), 2)})
	host := &branchesHost{FakeBase: platformtest.NewBase(t), c: c, feeds: []assistantwire.FeedItem{{ID: "before", At: at.Add(time.Second)},
		{ID: "refused", At: at.Add(time.Minute)}, {ID: "next", At: at.Add(2 * time.Minute)}}}
	want := []string{"u2#0", "a2#0", "u3#0", "a3#0"}
	br, ids := host.rewindKept(`"target_item_id":"u3#0"`)
	if br.AnchorItemID != "a1#0" || !slices.Equal(ids, want) || !slices.Equal(br.FeedIDs, []proto.FeedID{"refused", "next"}) || !slices.Equal(host.quotes, want) {
		t.Fatalf("kept %v after %s, cards %v, quotes %v", ids, br.AnchorItemID, br.FeedIDs, host.quotes)
	}
	c.shows("rewound", "u1", "a1")

	c.restart()
	c.shows("after a restart", "u1", "a1")
}

// And with everything a turn still wrote until it was stopped, which nobody had seen when the rewind was asked for.
func TestTheManagerKeepsWhatAStoppedTurnWrote(t *testing.T) {
	c := runningOn(newManagedComputer(t, sourced()))
	host := &branchesHost{FakeBase: platformtest.NewBase(t), c: c}
	before := c.lines()
	running := before[len(before)-1]
	c.put("written", "its last words")
	br, ids := host.rewindKept(`"target_item_id":"` + running + `#0","stop":true`)
	if !slices.Equal(ids, []string{running + "#0", "last#0"}) || !slices.Equal(host.quotes, ids) || br.AnchorItemID == "" {
		t.Fatalf("kept %v after %q, quotes %v", ids, br.AnchorItemID, host.quotes)
	}
	c.shows("rewound", before[:len(before)-1]...)
}
