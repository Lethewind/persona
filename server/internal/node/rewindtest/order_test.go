//go:build !windows

package rewindtest_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The order of a rewind's steps, on the manager's own device code and its store: what went is kept before anything can take it away,
// and a message is given up in the store before anything goes by that.

// readsLate is the manager's way to the node when whatever the manager asks after a rewind comes only once before is done; lost: the
// rewind's own answer does not come at all.
type readsLate struct {
	ports.Devices
	before func()
	lost   bool
	rewind atomic.Bool
}

func (d *readsLate) Request(ctx context.Context, method string, raw json.RawMessage) (any, bool, error) {
	var call devicewire.NodeCall
	if method != devicewire.MethodCall || json.Unmarshal(raw, &call) != nil {
		return d.Devices.Request(ctx, method, raw)
	}
	out, err := d.CallNode(ctx, call.MachineID, call.Method, call.Params)
	return out, true, err
}

func (d *readsLate) CallNode(ctx context.Context, m, method string, raw json.RawMessage) (json.RawMessage, error) {
	if d.rewind.Load() {
		d.before()
	}
	out, err := d.Devices.CallNode(ctx, m, method, raw)
	if method == assistantwire.DeviceSessionRewind && err == nil {
		d.rewind.Store(true)
		if d.lost {
			return nil, errors.New("the connection was lost")
		}
	}
	return out, err
}

type lateHost struct {
	*branchesHost
	devices ports.Devices
}

func (h *lateHost) PhysicalDevices() ports.Devices { return h.devices }

// A rewind to the first message starts the conversation anew with the message that waited, at once. What went, the last words of the
// stopped turn too, is one branch all the same: the manager's, or, when it never heard the answer, the one the computer lists.
func TestARewindToTheFirstMessageKeepsWhatWent(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(map[bool]string{false: "answered", true: "answer lost"}[lost], func(t *testing.T) {
			c := newManagedComputer(t, []any{line("user", "u1", "", "the first question"), line("assistant", "a1", "u1", "the first answer")})
			c.put("hold", "")
			c.send("the running question")
			c.until("the running turn", func() bool { return len(c.taken()) == 1 })
			c.send("the one that waits")
			c.until("the message to wait", func() bool { return c.preview("u1").Waiting == 1 })
			running := c.lines()[2]
			c.put("written", "its last words")
			host := &branchesHost{FakeBase: platformtest.NewBase(t), c: c}
			went := func() { c.got("the running question", "the one that waits") }
			late := &readsLate{Devices: c.remote.(managed).d, lost: lost, before: went}
			_, err := logicalhistory.New(&lateHost{host, late}).Rewind(t.Context(), machine, devicewire.NodeCall{MachineID: machine, Method: assistantwire.DeviceSessionRewind,
				Params: json.RawMessage(`{"session_id":"` + conversation + `","target_item_id":"u1#0","restore":"conversation","reason":"rewind","stop":true}`)})
			if (err != nil) != lost {
				t.Fatal(err)
			}
			went()
			want := []string{"u1#0", "a1#0", running + "#0", "last#0"}
			kept, err := c.store.ListCommittedBranches(t.Context(), machine, conversation)
			if err != nil || len(kept) != map[bool]int{false: 1, true: 0}[lost] || !lost && !slices.Equal(host.quotes, want) {
				t.Fatalf("kept %+v, %v, quotes %v", kept, err, host.quotes)
			}

			c.restart() // whoever reads it next knows the store and the files
			c.until("the new conversation", func() bool { return len(c.lines()) == 2 })
			lh := logicalhistory.New(host)
			params := json.RawMessage(`{"session_id":"` + conversation + `","limit":80}`)
			page, err := host.PhysicalDevices().CallNode(t.Context(), machine, assistantwire.DeviceSessionItems, params)
			if err != nil {
				t.Fatal(err)
			}
			var shown struct {
				Items []proto.Item          `json:"items"`
				Tails []proto.BranchSummary `json:"tail_branches"`
			}
			if err := json.Unmarshal(lh.OverlayBranches(t.Context(), machine, params, page), &shown); err != nil {
				t.Fatal(err)
			}
			if len(shown.Items) != 2 || len(shown.Tails) != 0 || shown.Items[0].BranchGroup == nil || len(shown.Items[0].BranchGroup.Versions) != 2 {
				t.Fatalf("shows %+v, tails %+v", shown.Items, shown.Tails)
			}
			branch := shown.Items[0].BranchGroup.Versions[0]
			if (branch.Source == proto.BranchSourceNode) != lost || branch.ItemCount != len(want) {
				t.Fatalf("the branch is %+v", branch)
			}
			if lost {
				var sub struct {
					Items []proto.Item `json:"items"`
				}
				c.call(assistantwire.DeviceSessionBranchSubtree, map[string]any{"session_id": conversation, "root_uuid": "u1", "unfolded": true}, &sub)
				var ids []string
				for _, it := range sub.Items {
					ids = append(ids, it.ID)
				}
				if !slices.Equal(ids, want) {
					t.Fatalf("the branch has %v", ids)
				}
			}
		})
	}
}

// Nobody waits for the manager to list a message that was given up: not the one behind it, not a newer one, not the ones of the next
// rewind.
func TestNothingWaitsForAGivenUpMessageToBeListed(t *testing.T) {
	c := runningOn(newManagedComputer(t, sourced()))
	notes := c.sendNamingFile()
	c.send("the second one")
	c.until("the messages to wait", func() bool { return c.preview("sch").Waiting == 2 })
	if err := os.Remove(notes); err != nil {
		t.Fatal(err)
	}
	asked := make(chan struct{}, 100)
	c.set(func() {
		c.manager = func(ctx context.Context, method string, _ json.RawMessage) (any, bool, error) {
			if method != assistantwire.NodeHeldRefused {
				return nil, false, nil
			}
			asked <- struct{}{}
			<-ctx.Done()
			return nil, true, ctx.Err()
		}
	})
	if _, err := c.rewind("sch", true, c.preview("sch").Boundary); err != nil {
		t.Fatal(err)
	}
	select {
	case <-asked:
	case <-time.After(20 * time.Second):
		t.Fatal("the manager was not asked to list it")
	}
	begun := time.Now()
	c.call("assistant.send", newer, nil)
	c.got("the running question", "the second one", "a newer one")
	if took := time.Since(begun); took > 5*time.Second {
		t.Fatalf("the newer one took %s", took)
	}
	if held := c.storedHeld(); len(held) != 1 || held[0].Refused == "" {
		t.Fatalf("held %+v", held)
	}
}

// fullStore is a store that cannot write a node's state while full.
type fullStore struct {
	*db.DB
	full atomic.Bool
}

func (s *fullStore) PutNodeSession(ctx context.Context, machine, session string, st db.NodeSession) error {
	if s.full.Load() {
		return errors.New("no space")
	}
	return s.DB.PutNodeSession(ctx, machine, session, st)
}

// A message is not listed as not delivered before the store has that it is given up. A node that ends until then starts from the
// store, where it still waits, and sends it: it ends once.
func TestAMessageIsGivenUpInTheStoreFirst(t *testing.T) {
	c := newManagedComputer(t, sourced())
	c.stop()
	store := &fullStore{DB: c.store}
	c.states = store
	c.start()
	runningOn(c)
	notes := c.sendNamingFile()
	c.until("the message to wait", func() bool { return c.preview("sch").Waiting == 1 })
	c.set(func() { c.noLauncher = true })
	if _, err := c.rewind("sch", true, c.preview("sch").Boundary); err != nil {
		t.Fatal(err)
	}
	c.until("the first failure to be stored", func() bool { held := c.storedHeld(); return len(held) == 1 && held[0].FailedAt > 0 })
	store.full.Store(true)
	if err := os.Remove(notes); err != nil {
		t.Fatal(err)
	}
	c.set(func() { c.noLauncher = false }) // the next try finds that its file is gone
	listed := func() int {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.kept)
	}
	end := time.Now().Add(15 * time.Second)
	for tick := time.NewTicker(50 * time.Millisecond); time.Now().Before(end) && listed() == 0; <-tick.C {
	}
	if n := listed(); n != 0 {
		t.Errorf("%d listed as not delivered, and the store still has %+v", n, c.storedHeld())
	}
	c.stop()
	store.full.Store(false)
	if err := os.WriteFile(notes, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.start()
	c.got("the running question", "read the notes")
	c.until("nothing to be left", func() bool { return len(c.storedHeld()) == 0 })
	if n := listed(); n != 0 || strings.Count(strings.Join(c.taken(), " "), "read the notes") != 1 {
		t.Fatalf("listed %d times, taken %v", n, c.taken())
	}
}
