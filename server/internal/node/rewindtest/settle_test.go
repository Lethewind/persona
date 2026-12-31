//go:build !windows

package rewindtest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// settling is the managers of one conversation, on the real store and node: what they raise and tell of rewound messages. A message
// "sup" and one after it are task supervision's, "rel" is another conversation's.
type settling struct {
	c     *computer
	host  *branchesHost
	did   []string
	looks logicalhistory.Host // what SettleRewinds runs on
	keep  bool                // what becomes of a signal or a notice can be kept
}

func newSettling(t *testing.T) *settling {
	at := time.Now().Add(-time.Hour).UTC()
	var lines []any
	parent := ""
	supervision, peer := &proto.MessageSource{Kind: proto.SourceSupervision}, &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "conv-2"}
	for i, turn := range []struct {
		id, text string
	}{
		{"own", "an owner's question"},
		{"sup", prompts.RelayMessageText("a task asks", supervision, "relay-sup")},
		{"rel", prompts.RelayMessageText("please look", peer, "relay-rel")},
		{"late", prompts.RelayMessageText("a task asks again", supervision, "relay-late")},
	} {
		user, answer := line("user", turn.id, parent, turn.text), line("assistant", turn.id+"A", turn.id, "ok")
		user["timestamp"], answer["timestamp"] = at.Add(time.Duration(i)*time.Minute).Format(time.RFC3339), at.Add(time.Duration(i)*time.Minute+time.Second).Format(time.RFC3339)
		lines, parent = append(lines, user, answer), turn.id+"A"
	}
	c := newManagedComputer(t, lines)
	s := &settling{c: c, host: &branchesHost{FakeBase: platformtest.NewBase(t), c: c}, keep: true}
	s.looks = s.host
	m := s.manager(s.host)
	signal := func(slots ...string) map[string]json.RawMessage {
		out := map[string]json.RawMessage{}
		for _, slot := range slots {
			out[slot] = json.RawMessage(`"` + slot + `"`)
		}
		return out
	}
	m.NoteTold(t.Context(), conversation, "relay-sup", at.Add(time.Minute), signal("one", "two"))
	m.NoteTold(t.Context(), conversation, "relay-late", at.Add(3*time.Minute), signal("two", "three"))
	return s
}

// manager is one that starts now: it knows the store alone.
func (s *settling) manager(host logicalhistory.Host) *logicalhistory.Component {
	return logicalhistory.New(host, logicalhistory.WithRewound(&sync.Mutex{}, func(_ context.Context, to string, signal json.RawMessage, told time.Time) bool {
		s.did = append(s.did, fmt.Sprintf("raise %s of %s", signal, to))
		return s.keep && !told.IsZero()
	}, func(_ context.Context, sender, to, id string, sent time.Time) bool {
		s.did = append(s.did, fmt.Sprintf("tell %s of %s in %s", sender, id, to))
		return s.keep && !sent.IsZero()
	}))
}

func (s *settling) rewind(devices ports.Devices, target string) error {
	_, err := s.manager(&lateHost{s.host, devices}).Rewind(s.c.t.Context(), machine, devicewire.NodeCall{MachineID: machine, Method: assistantwire.DeviceSessionRewind,
		Params: json.RawMessage(`{"session_id":"` + conversation + `","target_item_id":"` + target + `#0","restore":"conversation","reason":"rewind"}`)})
	return err
}

// settles has a manager that starts now look at the rewinds, asked for ago before, and checks what it did.
func (s *settling) settles(when string, ago time.Duration, want ...string) {
	t := s.c.t
	t.Helper()
	all := s.unsettled()
	for _, r := range all {
		r["asked"] = time.Now().Add(-ago).UTC()
	}
	if err := s.c.store.PutSetting(t.Context(), "assistant.rewinds", all); err != nil {
		t.Fatal(err)
	}
	s.did = nil
	s.manager(s.looks).SettleRewinds(t.Context())
	slices.Sort(s.did)
	if !slices.Equal(s.did, want) {
		t.Fatalf("%s: did %q, want %q", when, s.did, want)
	}
}

func (s *settling) unsettled() (all map[string]map[string]any) {
	if _, err := s.c.store.Setting(s.c.t.Context(), "assistant.rewinds", &all); err != nil {
		s.c.t.Fatal(err)
	}
	return all
}

func (s *settling) done(when string) {
	s.c.t.Helper()
	if all := s.unsettled(); len(all) != 0 {
		s.c.t.Fatalf("%s: not settled %v", when, all)
	}
}

const raised, toldPeer = `raise "%s" of ` + conversation, `tell conv-2 of relay-rel in ` + conversation

// What a rewind took out is raised and told once, whether its answer came or was lost, by a manager that starts after it, also when the
// same rewind is asked for again.
func TestWhatARewindTookOutIsSettledOnce(t *testing.T) {
	want := []string{fmt.Sprintf(raised, "one"), fmt.Sprintf(raised, "three"), fmt.Sprintf(raised, "two"), toldPeer}
	for _, lost := range []bool{false, true} {
		t.Run(map[bool]string{false: "answered", true: "answer lost"}[lost], func(t *testing.T) {
			s := newSettling(t)
			direct := s.c.remote.(managed).d
			if err := s.rewind(&readsLate{Devices: direct, before: func() {}, lost: lost}, "sup"); (err != nil) != lost {
				t.Fatal(err)
			}
			if lost {
				_ = s.rewind(direct, "sup") // the client asks again: the point is gone by now
			}
			s.settles("at once", 0)
			s.keep = false
			s.settles("while nothing can be kept", time.Minute, want...)
			s.keep = true
			s.settles("then", time.Minute, want...)
			s.done("then")
			_ = s.rewind(direct, "sup")
			s.settles("asked for again", time.Hour)
			s.done("asked for again")
		})
	}
}

// Only what went is settled. A signal that a later message told, which is still there, is not raised.
func TestARewindThatLeavesTheRest(t *testing.T) {
	s := newSettling(t)
	if err := s.rewind(s.c.remote.(managed).d, "late"); err != nil {
		t.Fatal(err)
	}
	s.settles("the last turn went", time.Minute, fmt.Sprintf(raised, "three"), fmt.Sprintf(raised, "two"))
	s.done("the last turn went")

	s = newSettling(t)
	all := map[string]any{conversation: map[string]any{"machine": machine, "asked": time.Now().UTC(), "messages": []map[string]any{{"id": "relay-sup", "at": time.Now().Add(-59 * time.Minute)}, {"id": "relay-cut", "at": time.Now().Add(-time.Hour)}}}}
	s.manager(s.host).NoteTold(t.Context(), conversation, "relay-cut", time.Now().Add(-2*time.Hour), map[string]json.RawMessage{"one": json.RawMessage(`"one"`), "four": json.RawMessage(`"four"`)})
	if err := s.c.store.PutSetting(t.Context(), "assistant.rewinds", all); err != nil {
		t.Fatal(err)
	}
	s.settles("an earlier message that is not there", time.Minute, fmt.Sprintf(raised, "four"), fmt.Sprintf(raised, "one"))
}

// holding is the store while the computer holds messages to send them once more. A node that has them would be sending them meanwhile.
type holding struct {
	*branchesHost
	held string
}

type holdingStore struct {
	*db.DB
	held string
}

func (h *holding) Store() platform.Store { return &holdingStore{h.c.store, h.held} }

func (s *holdingStore) NodeSessionStop(ctx context.Context, m, id string) (db.NodeSession, bool, error) {
	row, found, err := s.DB.NodeSessionStop(ctx, m, id)
	row.RewindHeld = json.RawMessage(s.held)
	return row, found, err
}

// A message the computer holds to send it once more is not gone, and a conversation that cannot be read says nothing about it.
func TestAMessageThatGoesInAgainIsNotRaised(t *testing.T) {
	s := newSettling(t)
	if err := s.rewind(s.c.remote.(managed).d, "rel"); err != nil {
		t.Fatal(err)
	}
	s.looks = &holding{s.host, `[{"id":"x","text":"please look","once_id":"relay-rel"},{"id":"y","text":"again","once_id":"relay-late"}]`}
	s.settles("held", time.Minute)
	s.looks = s.host
	s.c.stop()
	s.settles("the computer is off", time.Minute)
	s.c.start()
	s.c.until("the computer to list the conversation", func() bool { return s.c.row().SessionID == conversation })
	s.settles("no longer held", time.Minute, fmt.Sprintf(raised, "three"), fmt.Sprintf(raised, "two"), toldPeer)
}

// An A2A request goes into an idle conversation, and waits when Claude Code has just begun a turn of its own. One that started as it was
// taken back is cut, and held to go in again: the node knows it by its client_msg_id alone. Its sender is not told that it was rewound,
// neither while it is held nor once it is in.
func TestAnA2ARequestThatGoesInAgainIsNotToldRewound(t *testing.T) {
	c := newManagedComputer(t, sourced())
	s := &settling{c: c, host: &branchesHost{FakeBase: platformtest.NewBase(t), c: c}, keep: true}
	s.looks = s.host
	c.send("a question")
	c.until("its answer", func() bool { return len(c.lines()) == 10 })
	const id = proto.A2ADeliveryPrefix + "task-0"
	source := relaypriority.A2AMessageSource(machine, "conv-2")
	method, params := relaypriority.A2AParams(conversation, prompts.RelayMessageText("please look", source, id), id, source, false, false)
	c.put("own", "a turn")
	c.put("late", "waiting")
	c.until("the request to be taken", func() bool { return c.try(method, params, nil) == nil })
	c.until("the request to wait", func() bool { return c.preview("sch").Waiting == 1 })
	c.set(func() { c.noLauncher = true })
	if _, err := s.manager(s.host).Rewind(t.Context(), machine, devicewire.NodeCall{MachineID: machine, Method: assistantwire.DeviceSessionRewind,
		Params: json.RawMessage(`{"session_id":"` + conversation + `","target_item_id":"sch#0","restore":"conversation","reason":"rewind","stop":true}`)}); err != nil {
		t.Fatal(err)
	}
	c.until("the request to be held", func() bool { return len(c.storedHeld()) == 1 })
	if held := c.storedHeld()[0]; held.ClientMsgID != id || held.OnceID != "" {
		t.Fatalf("held %+v", held)
	}
	if written, _ := json.Marshal(s.unsettled()); !strings.Contains(string(written), id) {
		t.Fatalf("written down: %s", written)
	}
	s.settles("held", time.Minute)
	if err := os.Remove(filepath.Join(c.home, "own")); err != nil {
		t.Fatal(err)
	}
	c.set(func() { c.noLauncher = false })
	c.until("the request to go in", func() bool { return len(c.taken()) == 2 && len(c.storedHeld()) == 0 })
	s.settles("in again", time.Hour)
	s.done("in again")
}
