package sessionops_test

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// silent is a task's session on Antigravity's plugin that has rested for hours with a large context. The node has such a
// context compacted before the next message, which the user is not to notice in the list.
type silent struct {
	*testNode
	agy   *pluginConn
	id    string
	dir   string
	marks int
	rests time.Time     // when the session last did something
	holds chan struct{} // the next message to the session is answered once it is closed; nil answers it at once
}

var silentPolicy = assistantwire.AgyIdleCompaction{Enabled: true, IdleMinutes: 1, ContextTokens: 200_000}

func newSilent(t *testing.T) *silent { return newSilentOn(t, nil) }

// newSilentOn is newSilent on a node that is resident when it is given a capability registry.
func newSilentOn(t *testing.T, drivers *agentexec.Registry) *silent {
	t.Helper()
	const id = "agy-" + compactsNative
	saved := map[string]any{}
	s := &silent{testNode: startNodeWithPrep(t, drivers, saved, func(data string) {
		saved[id] = map[string]any{"launcher": "agy", "cwd": filepath.Join(filepath.Dir(data), "proj")}
	}), id: id, rests: time.Now().Add(-3 * time.Hour).Truncate(time.Second).UTC()}
	s.dir = filepath.Join(os.Getenv("HOME"), "proj")
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s.configure()
	s.follows(silentPolicy)
	s.joins()
	return s
}

func (s *silent) follows(policy assistantwire.AgyIdleCompaction) {
	s.t.Helper()
	s.must("node.configure", map[string]any{"agy_idle_compaction": policy})
}

func (s *silent) joins() {
	s.t.Helper()
	s.until("the node to take plugins", func() bool {
		conn, err := net.Dial("unix", s.socket)
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	})
	s.agy = s.connect(plugin{id: "agy", caps: map[string]bool{"driver_spi": false, "start": true, "send": true, "interrupt": true, "assistant": true, "rewind": true},
		answer: func(_ *pluginConn, method string, params json.RawMessage) (any, error) {
			s.mu.Lock()
			holds := s.holds
			s.mu.Unlock()
			if holds != nil && method == send && !strings.Contains(string(params), `"/compact"`) {
				<-holds
			}
			if method == "session.rewind" {
				return map[string]any{"prompt": "hello", "restore": "conversation", "code_restored": false, "input_cleared": true}, nil
			}
			return map[string]any{"ok": true}, nil
		}})
}

// shows has the plugin list the session and waits until the node read the list.
func (s *silent) shows(row proto.Session) proto.Session {
	s.t.Helper()
	s.marks++
	mark := fmt.Sprintf("list %d", s.marks)
	row.SessionID, row.Cwd = s.id, s.dir
	s.agy.tell("runtime.sessions", map[string]any{"sessions": []proto.Session{row, {SessionID: "agy-mark", Cwd: s.dir, Status: proto.StatusIdle, Title: mark, Rev: int64(s.marks)}}})
	s.until(mark, func() bool { return s.row("agy-mark").Title == mark })
	return s.row(s.id)
}

func (s *silent) atRest() proto.Session {
	s.t.Helper()
	return s.shows(proto.Session{Status: proto.StatusDone, Rev: 1, ContextTokens: 250_000, UpdatedAt: s.rests, LastText: "Business reply"})
}

func (s *silent) compactions() (n int) {
	for _, params := range s.agy.asked(send) {
		if strings.Contains(params, `"/compact"`) {
			n++
		}
	}
	return n
}

func (s *silent) messages(text string) (n int) {
	for _, params := range s.agy.asked(send) {
		if strings.Contains(params, text) {
			n++
		}
	}
	return n
}

func (s *silent) sends(text string) <-chan reply {
	done := make(chan reply, 1)
	go func() { done <- s.ask("session.send", s.id, map[string]any{"text": text}) }()
	return done
}

func taken(t *testing.T, done <-chan reply) {
	t.Helper()
	select {
	case got := <-done:
		if got.result == "" {
			t.Fatalf("the message was refused: %+v", got)
		}
	case <-time.After(patience):
		t.Fatal("the message was not answered")
	}
}

// While the context is compacted, and after it until the session does something, the list says what it said before: the
// session is done, with its last reply, at its time. What it does next is told at once.
func TestCompactSilently(t *testing.T) {
	s := newSilent(t)
	s.atRest()
	letGo := make(chan struct{})
	s.mu.Lock()
	s.holds = letGo
	s.mu.Unlock()
	message := s.sends("the next step")
	s.until("/compact", func() bool { return s.compactions() == 1 })
	unnoticed := func(when string, row proto.Session) {
		t.Helper()
		if row.Status != proto.StatusDone || row.LastText != "Business reply" || !row.UpdatedAt.Equal(s.rests) {
			t.Fatalf("%s: the list says %s, %q at %s", when, row.Status, row.LastText, row.UpdatedAt)
		}
	}
	during := s.shows(proto.Session{Status: proto.StatusWorking, Rev: 2, ContextTokens: 250_000, UpdatedAt: time.Now().UTC(), LastText: "Compacting"})
	unnoticed("while it compacts", during)
	if !during.Compaction.Running() || s.messages("the next step") != 0 {
		t.Fatalf("the compaction is %+v, %d messages", during.Compaction, s.messages("the next step"))
	}
	settled := time.Now().UTC()
	s.shows(proto.Session{Status: proto.StatusDone, Rev: 3, ContextTokens: 60_000, UpdatedAt: settled, LastText: "Context compacted"})
	s.until("the compaction to be over", func() bool {
		c := s.row(s.id).Compaction
		return c != nil && c.State == proto.CompactionDone && c.FinishedAt != nil
	})
	unnoticed("once it is over", s.row(s.id))
	unnoticed("a moment later", s.shows(proto.Session{Status: proto.StatusDone, Rev: 4, ContextTokens: 60_000, UpdatedAt: settled.Add(2 * time.Second), LastText: "Context compacted"}))
	s.until("the message", func() bool { return s.messages("the next step") == 1 })
	close(letGo)
	taken(t, message)

	works := settled.Add(time.Minute)
	if got := s.shows(proto.Session{Status: proto.StatusWorking, Rev: 5, ContextTokens: 65_000, UpdatedAt: works, LastText: "New work"}); got.LastText != "New work" || !got.UpdatedAt.Equal(works) {
		t.Fatalf("new work reads %q at %s", got.LastText, got.UpdatedAt)
	}
	replied := settled.Add(2 * time.Minute)
	if got := s.shows(proto.Session{Status: proto.StatusDone, Rev: 6, ContextTokens: 70_000, UpdatedAt: replied, LastText: "New reply"}); got.LastText != "New reply" || !got.UpdatedAt.Equal(replied) {
		t.Fatalf("the new reply reads %q at %s", got.LastText, got.UpdatedAt)
	}
}

// The plugin's word that the compaction is over lets the message in, also when its list does not say what the session
// does. An old row that says it still compacts is shown as such; the next one is ordinary work.
func TestCompactSilentlySettledByTheEvent(t *testing.T) {
	for _, status := range []string{proto.StatusUnknown, proto.StatusWorking} {
		t.Run(status, func(t *testing.T) {
			s := newSilent(t)
			s.atRest()
			message := s.sends("the next step")
			s.until("/compact", func() bool { return s.compactions() == 1 })
			row := proto.Session{Status: status, Rev: 1, ContextTokens: 250_000, UpdatedAt: s.rests}
			if status == proto.StatusWorking {
				row.Compaction = &proto.Compaction{State: proto.CompactionRunning, StartedAt: time.Now()}
			}
			s.shows(row)
			if s.messages("the next step") != 0 {
				t.Fatal("the message did not wait for the compaction")
			}
			s.agy.tell("session.compaction.settled", map[string]any{"session_id": s.id})
			taken(t, message)
			if s.messages("the next step") != 1 {
				t.Fatalf("%d messages", s.messages("the next step"))
			}
			if status != proto.StatusWorking {
				return
			}
			if got := s.row(s.id); !got.Compaction.Running() {
				t.Fatalf("the old row reads %+v", got.Compaction)
			}
			row.Compaction, row.Rev = nil, 2
			if got := s.shows(row); got.Status != proto.StatusWorking || got.Compaction.Running() {
				t.Fatalf("ordinary work reads %s, %+v", got.Status, got.Compaction)
			}
		})
	}
}

// A context that stays large is not compacted again before the session did something new, also when the node started
// anew. A row that moves a moment later is not something new.
func TestCompactSilentlyOnce(t *testing.T) {
	s := newSilent(t)
	s.atRest()
	message := s.sends("first")
	s.until("/compact", func() bool { return s.compactions() == 1 })
	settled := proto.Session{Status: proto.StatusDone, Rev: 3, ContextTokens: 250_000, UpdatedAt: s.rests.Add(5 * time.Minute)}
	s.shows(proto.Session{Status: proto.StatusWorking, Rev: 2, ContextTokens: 250_000, UpdatedAt: s.rests.Add(4 * time.Minute)})
	s.shows(settled)
	taken(t, message)
	s.shows(settled)
	s.untilStored("the compaction to be remembered", s.id, func(state map[string]any) bool { return state["agy_idle_compacted"] != nil })

	s.agy.conn.Close()
	s.restart(throughTheHub(t))
	s.configure()
	s.follows(silentPolicy)
	s.joins()
	goesIn := func(text string, row proto.Session) {
		t.Helper()
		s.shows(row)
		before := s.messages(text)
		taken(t, s.sends(text))
		if s.compactions() != 0 || s.messages(text) != before+1 {
			t.Fatalf("%s: %d compactions, %d messages", text, s.compactions(), s.messages(text))
		}
	}
	goesIn("nothing new", settled)
	settled.Rev, settled.UpdatedAt = 4, settled.UpdatedAt.Add(2*time.Second)
	goesIn("a moment later", settled)
	settled.Rev, settled.UpdatedAt = 5, s.rests.Add(2*time.Hour)
	s.shows(settled)
	message = s.sends("something new")
	s.until("/compact", func() bool { return s.compactions() == 1 })
	s.agy.tell("session.compaction.settled", map[string]any{"session_id": s.id})
	taken(t, message)
}

// The policy the manager set holds for a node that starts anew, before the manager says it again.
func TestCompactSilentlyByTheKeptPolicy(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("enabled=%v", enabled), func(t *testing.T) {
			s := newSilent(t)
			s.follows(assistantwire.AgyIdleCompaction{Enabled: enabled, IdleMinutes: 15, ContextTokens: 240_000})
			s.agy.conn.Close()
			s.restart(func(saved map[string]any) { saved[s.id] = map[string]any{"launcher": "agy", "cwd": s.dir} })
			s.joins()
			s.atRest()
			message := s.sends("the next step")
			if enabled {
				s.until("/compact", func() bool { return s.compactions() == 1 })
				s.agy.tell("session.compaction.settled", map[string]any{"session_id": s.id})
			}
			taken(t, message)
			if (s.compactions() == 1) != enabled {
				t.Fatalf("%d compactions", s.compactions())
			}
		})
	}
}

// A session started as a subagent keeps whose it is: in the answer, in its record, and in the list after a restart. One
// that asks is listed for itself, with the parent it asks for. Its context is not compacted before a message. An
// existing session cannot be made a subagent.
func TestStartSubagent(t *testing.T) {
	s := newSilent(t)
	s.agy.conn.Close()
	s.connect(plugin{id: "agy", many: true, caps: map[string]bool{"driver_spi": false, "start": true, "send": true, "assistant": true},
		answer: func(_ *pluginConn, method string, _ json.RawMessage) (any, error) {
			if method == "session.start" {
				return map[string]any{"session": proto.Session{SessionID: s.id, Cwd: s.dir, Status: proto.StatusWorking}}, nil
			}
			return map[string]any{"ok": true}, nil
		}})
	if got := s.call("session.start", map[string]any{"cwd": s.dir, "launcher": "agy", "resume_session_id": s.id, "is_subagent": true}); got.result != "" || !strings.Contains(got.message, "subagent") {
		t.Fatalf("an existing session was made a subagent: %+v", got)
	}
	got := s.call("session.start", map[string]any{"cwd": s.dir, "launcher": "agy", "is_subagent": true, "parent_session_id": "parent-sess-1",
		"parent_machine_id": "remote-box", "subagent_origin": proto.SubagentOriginDispatch, "prompt": "begin"})
	var started struct {
		Session proto.Session `json:"session"`
	}
	if json.Unmarshal([]byte(got.result), &started) != nil || started.Session.SessionID != s.id {
		t.Fatalf("session.start: %+v", got)
	}
	whose := func(when string, row proto.Session) {
		t.Helper()
		if !row.IsSubagent || row.ParentSessionID != "parent-sess-1" || row.ParentMachineID() != "remote-box" || row.SubagentOrigin() != proto.SubagentOriginDispatch {
			t.Fatalf("%s: %+v", when, row)
		}
	}
	whose("the answer", started.Session)
	s.restart(throughTheHub(t))
	s.configure()
	s.follows(silentPolicy)
	s.joins()
	whose("after a restart", s.atRest())
	taken(t, s.sends("the next step"))
	if s.compactions() != 0 {
		t.Fatal("a subagent's context was compacted")
	}
	asks := s.shows(proto.Session{Status: proto.StatusBlocked, Rev: 2, UpdatedAt: time.Now().UTC()})
	if asks.IsSubagent || asks.AskingParentSessionID() != "parent-sess-1" {
		t.Fatalf("one that asks is listed as a subagent %v, asking for %q", asks.IsSubagent, asks.AskingParentSessionID())
	}
}
