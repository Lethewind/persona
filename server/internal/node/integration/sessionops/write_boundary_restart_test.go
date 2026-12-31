package sessionops_test

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// loses has the manager unable to say where the main conversation may write, from now on.
func (n *testNode) loses(m *manager) {
	n.t.Helper()
	m.says(errAway)
	n.must("assistant.lark.invalidate", map[string]any{})
}

func (n *testNode) data() string { return filepath.Dir(n.socket) }

// resident is a node that outlives the manager's connection.
func resident(t *testing.T, prep func(data string)) *testNode {
	t.Helper()
	return startNodeWithPrep(t, builtins(t), nil, prep)
}

func builtins(t *testing.T) *agentexec.Registry {
	t.Helper()
	drivers := &agentexec.Registry{}
	if err := agentexec.RegisterBuiltins(drivers); err != nil {
		t.Fatal(err)
	}
	return drivers
}

func asSaved(map[string]any) {}

// belongs says which manager the connection is of.
func (n *testNode) belongs(id any) {
	n.t.Helper()
	n.must("node.configure", map[string]any{"manager_id": id})
}

// seed is the record of the boundary the node last read, and of the manager it read it from.
type seed struct {
	ManagerID     string                       `json:"manager_id"`
	WriteBoundary proto.AssistantWriteBoundary `json:"write_boundary"`
	UpdatedAt     time.Time                    `json:"updated_at"`
}

func seedOf(manager string, policy proto.AssistantWriteBoundary) []byte {
	raw, _ := json.Marshal(seed{ManagerID: manager, WriteBoundary: policy, UpdatedAt: time.Now()})
	return raw
}

func writes(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
}

var damaged = []byte("{not json")

// protectedStarts is the record of the conversations the node started as the main one, with their boundaries.
func protectedStarts(starts map[string]proto.AssistantWriteBoundary) []byte {
	conversations := map[string]any{}
	for id, policy := range starts {
		conversations[id] = map[string]any{"write_boundary": policy, "started_at": time.Now()}
	}
	raw, _ := json.Marshal(map[string]any{"conversations": conversations})
	return raw
}

// vouchedEdit is the node's answer to an edit outside, in a process started with the boundary the node does not know.
func (n *testNode) vouchedEdit() verdict {
	n.t.Helper()
	return n.hooked(toolCall{id: "fresh-conversation", dir: n.t.TempDir(), tool: "Edit", vouched: true,
		input: map[string]any{"file_path": filepath.Join(n.t.TempDir(), "notes.txt"), "old_string": "a", "new_string": "b"}})
}

// A process says of itself that it was started with the boundary. That alone holds it to it, when the node knows nothing
// of its conversation, and only ever tightens: what the boundary allows is not allowed by it. While the node has no
// policy to go by, the writes of such a process are refused as not verified.
func TestWriteBoundaryOfAProcessThatSaysSo(t *testing.T) {
	quietSkills(t)
	n := startNode(t, nil)
	n.configure()
	manager := n.managed()
	cwd, outside := t.TempDir(), filepath.Join(t.TempDir(), "notes.txt")
	edit := map[string]any{"file_path": outside, "old_string": "a", "new_string": "b"}
	asks := func(tool string, input map[string]any, vouched bool) verdict {
		t.Helper()
		return n.hooked(toolCall{id: "wb-unknown-state", dir: cwd, tool: tool, input: input, vouched: vouched})
	}
	for tool, input := range map[string]map[string]any{"Edit": edit, "Bash": command("touch " + outside)} {
		if got := asks(tool, input, true); !got.unverified(t) {
			t.Errorf("%s without a policy: %s", tool, got.whole)
		}
		if got := asks(tool, input, false); got.refused() {
			t.Errorf("%s of another process without a policy: %s", tool, got.whole)
		}
	}
	n.sets(manager, noBoundary)
	if got := asks("Edit", edit, true); got.refused() {
		t.Fatalf("Edit with the boundary off: %s", got.whole)
	}
	n.sets(manager, enforced)
	for _, c := range []struct {
		name, tool string
		input      map[string]any
		vouched    bool
		want       string
	}{
		{"Edit outside", "Edit", edit, true, "deny"},
		{"Write in the assistant's directory", "Write", map[string]any{"file_path": filepath.Join(startAssistantDir(), "notes.md"), "content": "x"}, true, ""},
		{"Bash", "Bash", command("touch " + outside), true, "deny"},
		{"PowerShell", "PowerShell", command("Set-Content -Path '" + outside + "' -Value x"), true, "deny"},
		{"Edit outside by another process", "Edit", edit, false, ""},
		{"Bash of another process", "Bash", command("touch " + outside), false, ""},
	} {
		if got := asks(c.tool, c.input, c.vouched); got.decision != c.want || got.whole == goesOn {
			t.Errorf("%s: %s, want %q", c.name, got.whole, c.want)
		}
	}
}

// After the node started anew without any record of the policy, and while the manager cannot say it, Codex's main
// conversation still starts with its write hook, by the record of its own start. What it writes is refused as not
// verified, its approvals included, and nobody is asked. Confined by the operating system it keeps its directories.
// Once the policy is known to be off, it writes.
func TestWriteBoundaryOfCodexWithoutAPolicy(t *testing.T) {
	quietSkills(t)
	confinesWrites(t)
	for name, policy := range map[string]proto.AssistantWriteBoundary{"not confined": enforced, "confined": sandboxed(proto.AssistantWriteEnforce)} {
		t.Run(name, func(t *testing.T) {
			n := startNode(t, nil)
			n.configure()
			manager := n.managed()
			n.sets(manager, policy)
			c := n.codexMain(manager)
			manager.says(errAway)
			n.restart(func(map[string]any) {
				if err := os.Remove(execpolicy.SeedPath(n.data())); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
			})
			n.configure()
			before := c.codex.count("thread/resume")
			c.begins("again")
			opened := c.codex.got("thread/resume")
			if len(opened) != before+1 || !strings.Contains(opened[before], `"hooks.state":{"here":{"trusted_hash":"sha256:sample"}}`) || !strings.Contains(opened[before], `"approvalPolicy":"on-request"`) {
				t.Fatalf("the thread was opened without its write hook: %s", opened)
			}
			var turn struct {
				Policy struct {
					Roots []string `json:"writableRoots"`
				} `json:"sandboxPolicy"`
			}
			turns := c.codex.got("turn/start")
			_ = json.Unmarshal([]byte(turns[len(turns)-1]), &turn)
			if slices.Contains(turn.Policy.Roots, c.dir) != policy.OSSandbox { // what Codex itself confines goes by its mode
				t.Fatalf("the turn may write in %q: %s", turn.Policy.Roots, turns[len(turns)-1])
			}
			unverified := i18n.T(i18n.From(t.Context()), "node-write-boundary.policy_unknown")
			outside := filepath.Join(t.TempDir(), "source.cc")
			for tool, line := range map[string]string{"Bash": "git clone https://example.com/repo", applyPatch: patch(outside)} {
				if got := c.preTool(codexThread, tool, line); got.Allowed() || got.Reason() != unverified {
					t.Errorf("%s: %+v, want it refused as not verified", tool, got)
				}
			}
			if got := c.edits(7, "approval-edit", outside); got != "decline" {
				t.Fatalf("the approval of an edit: %q", got)
			}
			reply := c.codex.answered(8, "item/permissions/requestApproval", map[string]any{"turnId": "turn-1", "itemId": "approval-permissions", "cwd": c.dir,
				"permissions": map[string]any{"fileSystem": map[string]any{"write": []string{filepath.Dir(outside)}}}})
			var granted struct {
				Permissions map[string]any `json:"permissions"`
			}
			if _ = json.Unmarshal(reply.Result, &granted); len(granted.Permissions) != 0 || len(manager.asked()) != 0 {
				t.Fatalf("a request for permissions: %s %s, %d cards", reply.Result, reply.Error, len(manager.asked()))
			}
			n.sets(manager, noBoundary)
			if got := c.preTool(codexThread, "Bash", "git clone https://example.com/repo"); !got.Allowed() {
				t.Fatalf("once the boundary is off: %+v", got)
			}
		})
	}
}

// The states a manager saved do not say which conversation is the main one. The next connection goes by the process: it
// was started with the boundary.
func TestWriteBoundaryOfCodexOnTheNextConnection(t *testing.T) {
	quietSkills(t)
	confinesWrites(t)
	for name, policy := range map[string]proto.AssistantWriteBoundary{"not confined": enforced, "confined": sandboxed(proto.AssistantWriteEnforce)} {
		t.Run(name, func(t *testing.T) {
			n := resident(t, nil)
			n.configure()
			manager := n.managed()
			n.sets(manager, policy)
			c := n.codexMain(manager)
			n.reconnect(func(saved map[string]any) {
				for _, state := range saved {
					delete(state.(map[string]any), "is_main")
				}
			})
			n.configure()
			if got := c.preTool(codexThread, "Bash", "git status"); got.Allowed() != policy.OSSandbox {
				t.Fatalf("a shell: %+v", got)
			}
			if got := c.preTool(codexThread, applyPatch, patch(filepath.Join(t.TempDir(), "a.cc"))); got.Allowed() {
				t.Fatalf("an edit outside: %+v", got)
			}
			if len(c.codex.all()) != 1 {
				t.Fatal("the conversation was started again")
			}
		})
	}
}

// protected says whether the process was started with the boundary: it tells the node so with each hook.
func (r *cliRun) protected() bool {
	return r.env("PERSONA_MAIN_WRITE_BOUNDARY") == "1" || r.boundaryKey() != ""
}

// A process of the main conversation leaves the boundary it had for the next one while the node cannot tell what the
// boundary is now, however the process ended and however often the next one is started. A known policy goes first, and
// what was left is forgotten.
func TestWriteBoundaryOfTheNextProcess(t *testing.T) {
	quietSkills(t)
	over := func(n *testNode, c *talks) {
		n.until("the process's end", func() bool { s := n.row(c.id).Status; return s == "" || s == proto.StatusOffline })
	}
	crashes := func(n *testNode, c *talks) {
		c.cli.last().exits()
		over(n, c)
	}
	for _, launcher := range []string{"claude", "codex"} {
		for _, c := range []struct {
			name string
			ends func(n *testNode, c *talks)
			next map[string]any // what the message that starts the next one says beside
		}{
			{"crashed", crashes, nil},
			{"replaced", func(*testNode, *talks) {}, tagged("health")},
			{"crashed before the next connection", func(n *testNode, c *talks) {
				crashes(n, c)
				n.reconnect(asSaved)
				n.configure()
			}, nil},
			{"crashed between two connections", func(n *testNode, c *talks) {
				n.leave()
				c.cli.last().exits()
				n.reconnect(asSaved)
				n.configure()
				over(n, c)
			}, nil},
		} {
			t.Run(launcher+" "+c.name, func(t *testing.T) {
				n := resident(t, nil)
				n.configure()
				manager := n.managed()
				n.sets(manager, enforced)
				talk := n.talk(launcher, n.prepares(".persona/assistant", []string{}))
				first := talk.says("hello", mainAsks())
				if !first.protected() {
					t.Fatal("the first process has no boundary")
				}
				if err := os.Remove(execpolicy.StartsPath(n.data())); err != nil { // what the next connection would read
					t.Fatal(err)
				}
				n.sets(manager, noBoundary)
				if got := n.vouchedEdit(); got.refused() {
					t.Fatalf("the policy was not read: %s", got.whole)
				}
				n.loses(manager)
				c.ends(n, talk)
				last := first
				for range 2 { // one that fails does not use it up
					run := talk.says("again", mainAsks(c.next))
					if run == last || !run.protected() {
						t.Fatalf("a new process %v, started with the boundary %v", run != last, run.protected())
					}
					last = run
					crashes(n, talk)
				}
				n.sets(manager, noBoundary)
				if talk.says("off", mainAsks(c.next)).protected() {
					t.Fatal("started with the boundary when it is off")
				}
				crashes(n, talk)
				n.loses(manager)
				if talk.says("unknown again", mainAsks(c.next)).protected() {
					t.Fatal("started with a boundary that was forgotten")
				}
			})
		}
	}
}

// What the node last read of the boundary is recorded on this computer with the manager that said it, for that user
// alone and without its directories, also when it is off. That is once the node belongs to a manager; one that belongs to
// none records nothing. The same record is not written again.
func TestWriteBoundaryIsRecorded(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	manager := n.managed()
	path := execpolicy.SeedPath(n.data())
	record := func() (seed, bool) {
		t.Helper()
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			return seed{}, false
		}
		raw, readErr := os.ReadFile(path)
		var got seed
		if err != nil || readErr != nil || json.Unmarshal(raw, &got) != nil {
			t.Fatalf("the record: %s (%v)", raw, err)
		}
		if osproc.PosixFileMode && info.Mode().Perm() != 0o600 {
			t.Fatalf("the record's mode is %v", info.Mode().Perm())
		}
		return got, true
	}
	reads := func(policy proto.AssistantWriteBoundary) {
		t.Helper()
		n.sets(manager, policy)
		if got := n.vouchedEdit(); got.unverified(t) || got.refused() == policy.IsZero() {
			t.Fatalf("the policy was not read: %s", got.whole)
		}
	}
	on := proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, WritableRoots: []string{"/srv/notes"}}
	reads(on)
	if got, ok := record(); ok {
		t.Fatalf("recorded before the manager is known: %+v", got)
	}
	n.belongs(nil)
	reads(on)
	if got, ok := record(); ok {
		t.Fatalf("a node of no manager recorded %+v", got)
	}
	n.must("assistant.lark.invalidate", map[string]any{})
	n.belongs("m-1")
	if got, ok := record(); !ok || got.ManagerID != "m-1" || got.WriteBoundary.Mode != proto.AssistantWriteEnforce || len(got.WriteBoundary.WritableRoots) != 0 {
		t.Fatalf("recorded %+v (%v)", got, ok)
	}
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	reads(on)
	if info, err := os.Stat(path); err != nil || !info.ModTime().Equal(old) {
		t.Fatalf("the same record was written again (%v)", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	reads(on) // others could read it: written again
	record()
	reads(noBoundary)
	if got, ok := record(); !ok || got.ManagerID != "m-1" || !got.WriteBoundary.IsZero() {
		t.Fatalf("recorded %+v (%v), want the boundary off", got, ok)
	}
}

// A node that starts while the manager cannot say the boundary goes by the record: the main conversation, the process
// kept ready for it included, starts with a boundary that grants no directory, and what it writes is refused as not
// verified. That is so before the node knows whose connection it is; another manager's record is dropped then. A record
// that is damaged, or not this node's, counts as a boundary, whoever's it is. A policy that was read goes first.
func TestWriteBoundaryFromTheRecord(t *testing.T) {
	quietSkills(t)
	on := proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, WritableRoots: []string{"/srv/notes"}}
	for _, c := range []struct {
		name          string
		file          []byte
		link          bool // the record is a link to file
		manager       string
		read          bool // the policy was read, with the boundary off
		before, after bool // held to a boundary before the manager is known, and after
	}{
		{name: "of this manager", file: seedOf("m-1", on), manager: "m-1", before: true, after: true},
		{name: "of another manager", file: seedOf("m-1", on), manager: "m-2", before: true},
		{name: "off", file: seedOf("m-1", proto.AssistantWriteBoundary{}), manager: "m-1"},
		{name: "damaged", file: damaged, manager: "m-2", before: true, after: true},
		{name: "null", file: []byte("null"), manager: "m-1", before: true, after: true},
		{name: "empty", file: []byte("{}"), manager: "m-1", before: true, after: true},
		{name: "no boundary", file: []byte(`{"manager_id":"m-1","write_boundary":null}`), manager: "m-1", before: true, after: true},
		{name: "a link", file: seedOf("m-1", proto.AssistantWriteBoundary{}), link: true, manager: "m-1", before: true, after: true},
		{name: "none", manager: "m-1"},
		{name: "a policy that was read", file: seedOf("m-1", on), manager: "m-1", read: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := startNodeWithPrep(t, nil, nil, func(data string) {
				path := execpolicy.SeedPath(data)
				if c.link {
					path = filepath.Join(t.TempDir(), "elsewhere.json")
					if err := os.Symlink(path, execpolicy.SeedPath(data)); err != nil {
						t.Fatal(err)
					}
				}
				if c.file != nil {
					writes(t, path, c.file)
				}
			})
			manager := n.managed()
			n.configure()
			if c.read {
				n.sets(manager, noBoundary)
			}
			talk := n.talk("claude", n.prepares(".persona/assistant", []string{}))
			starts := func(when string, want bool) {
				t.Helper()
				other := *talk
				other.id = ""
				if spare := other.warms(mainAsks()); spare.protected() != want {
					t.Fatalf("%s: the process kept ready has a boundary %v", when, spare.protected())
				}
				run := other.says(when, mainAsks())
				if run.protected() != want || run.env(confinedTo) != unknownIn {
					t.Fatalf("%s: the main conversation has a boundary %v, confined to %s", when, run.protected(), run.env(confinedTo))
				}
				if got := other.hook(t.TempDir(), "Edit", file("notes.txt")); got.unverified(t) != want {
					t.Fatalf("%s: its write: %s", when, got.whole)
				}
			}
			starts("before the manager is known", c.before)
			n.belongs(c.manager)
			starts("once the manager is known", c.after)
		})
	}
}

// While the policy cannot be verified, a conversation keeps the confinement it had when the record lacks it, and gets
// the record's when it had none. The record of its start grants it no directory. Another conversation goes by the policy's
// record alone.
func TestWriteBoundaryFromBothRecords(t *testing.T) {
	quietSkills(t)
	confinesWrites(t)
	if runtime.GOOS != "linux" {
		t.Skip("reads back the confinement the node starts a process with")
	}
	const known = "0a0b0c0d-0000-4000-8000-000000000001"
	for _, c := range []struct {
		name            string
		policy          []byte
		start           proto.AssistantWriteBoundary
		confined, other bool
	}{
		{"the start's", damaged, sandboxed(proto.AssistantWriteEnforce, "/srv/notes"), true, false},
		{"the policy's", seedOf("m-1", sandboxed(proto.AssistantWriteEnforce)), enforced, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := startNodeWithPrep(t, nil, nil, func(data string) {
				writes(t, execpolicy.SeedPath(data), c.policy)
				writes(t, execpolicy.StartsPath(data), protectedStarts(map[string]proto.AssistantWriteBoundary{known: c.start}))
			})
			n.managed()
			n.configure()
			n.must("assistant.lark.invalidate", map[string]any{}) // a boundary that was never read is not made invalid
			talk := n.talk("claude", n.prepares(".persona/assistant", []string{}))
			talk.id = known
			run := talk.says("hello", mainAsks())
			if (run.env(confinedTo) != unknownIn) != c.confined || run.mayWrite("/srv/notes") || !run.protected() {
				t.Fatalf("it may write in %s", run.env(confinedTo))
			}
			other := *talk
			other.id = ""
			if run := other.says("another main conversation", mainAsks()); (run.env(confinedTo) != unknownIn) != c.other || !run.protected() {
				t.Fatalf("the other one may write in %s", run.env(confinedTo))
			}
		})
	}
}

// A resident node's next connection reads the record itself, and gets what the one before went by. Its own reading of a
// damaged record goes first; a record of the connection before stays one: another manager's is dropped.
func TestWriteBoundaryFromTheRecordOnTheNextConnection(t *testing.T) {
	remove := func(t *testing.T, n *testNode) {
		if err := os.Remove(execpolicy.SeedPath(n.data())); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name          string
		first         []byte // the record the first connection reads
		meanwhile     func(t *testing.T, n *testNode)
		before, after bool // held to a boundary before the manager m-2 is known, and after
	}{
		{"none before", nil, func(t *testing.T, n *testNode) { writes(t, execpolicy.SeedPath(n.data()), damaged) }, true, true},
		{"another manager's before", seedOf("m-1", enforced), remove, true, false},
		{"damaged since", seedOf("m-1", enforced), func(t *testing.T, n *testNode) { writes(t, execpolicy.SeedPath(n.data()), damaged) }, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := resident(t, func(data string) {
				if c.first != nil {
					writes(t, execpolicy.SeedPath(data), c.first)
				}
			})
			n.managed()
			n.configure()
			c.meanwhile(t, n)
			n.reconnect(asSaved)
			n.configure()
			if got := n.startsProtected("before"); got != c.before {
				t.Fatalf("before the manager is known: protected %v", got)
			}
			n.belongs("m-2")
			if got := n.startsProtected("after"); got != c.after {
				t.Fatalf("once the manager is known: protected %v", got)
			}
		})
	}
}

// startsProtected says whether a new main conversation is started with a boundary.
func (n *testNode) startsProtected(text string) bool {
	n.t.Helper()
	quietSkills(n.t)
	return n.talk("claude", n.prepares(".persona/assistant", []string{})).says(text, mainAsks()).protected()
}

// What a connection read of the policy is not current again until it is read again, two connections on and with a
// boundary from the record: a process that is to be confined does not start by it.
func TestWriteBoundaryReadByAnEarlierConnection(t *testing.T) {
	quietSkills(t)
	confinesWrites(t)
	const known = "0a0b0c0d-0000-4000-8000-000000000001"
	n := resident(t, nil)
	n.configure()
	manager := n.managed()
	n.sets(manager, noBoundary)
	if got := n.vouchedEdit(); got.refused() {
		t.Fatalf("the policy was not read: %s", got.whole)
	}
	manager.says(errAway)
	n.reconnect(asSaved)
	n.configure()
	writes(t, execpolicy.SeedPath(n.data()), damaged)
	writes(t, execpolicy.StartsPath(n.data()), protectedStarts(map[string]proto.AssistantWriteBoundary{known: sandboxed(proto.AssistantWriteEnforce)}))
	n.reconnect(asSaved)
	n.configure()
	talk := n.talk("claude", n.prepares(".persona/assistant", []string{}))
	talk.id = known
	for range 2 {
		if got := talk.sends("hello", mainAsks()); !strings.Contains(got.message, "write policy is unavailable") || len(talk.cli.all()) != 0 {
			t.Fatalf("started by a policy that is not current: %+v", got)
		}
		n.must("assistant.lark.invalidate", map[string]any{})
	}
}

// Who a conversation is after the node started anew, while the manager cannot say: the record of its start tells that it
// is the main one, so what starts it without a message starts it with its boundary. That is a compaction, and the news
// that its background work was lost. A conversation not in the record is another one.
func TestWriteBoundaryOfAStartTheManagerDoesNotDecide(t *testing.T) {
	quietSkills(t)
	confinesWrites(t)
	const known, other = "0a0b0c0d-0000-4000-8000-000000000001", "0a0b0c0d-0000-4000-8000-000000000002"
	for _, lost := range []bool{false, true} {
		t.Run(map[bool]string{false: "a compaction", true: "lost work"}[lost], func(t *testing.T) {
			saved := map[string]any{}
			n := startNodeWithPrep(t, nil, saved, func(data string) {
				for _, id := range []string{known, other} {
					state := map[string]any{"cwd": filepath.Join(data, "assistant"), "launcher": "claude", "origin_known": true}
					if lost {
						state["tasks"] = []string{"build"}
					}
					saved[id] = state
					writeClaudeTranscript(t, os.Getenv("HOME"), startAssistantDir(), id, claudeUserLine(startAssistantDir(), "hello"))
				}
				writes(t, execpolicy.StartsPath(data), protectedStarts(map[string]proto.AssistantWriteBoundary{known: sandboxed(proto.AssistantWriteEnforce)}))
			})
			n.managed()
			claude := n.installClaude(func(*cliRun, string) {})
			n.configure()
			for i, id := range []string{known, other} {
				if !lost {
					read(t, n.ask(compactAssistant, id, nil), done)
					n.until("the process it runs in", func() bool { return len(claude.all()) == i+1 })
				}
			}
			n.until("both to be told", func() bool {
				told := 0
				for _, run := range claude.all() {
					told += len(run.users())
				}
				return told == 2
			})
			for _, run := range claude.all() {
				id := run.flag("--resume")
				if id != known && id != other {
					t.Fatalf("started %q: %q", id, run.Args)
				}
				if run.protected() != (id == known) || runtime.GOOS == "linux" && (run.env(confinedTo) != unknownIn) != (id == known) {
					t.Fatalf("%s: started with a boundary %v, confined to %s", id, run.protected(), run.env(confinedTo))
				}
			}
		})
	}
}

// Through the client the process runs: while no manager is connected, a process started with the boundary is refused its
// shell writes, as when there is no node, and any other one is left to its terminal. The event waits for the manager.
func TestWriteBoundaryWithoutAManager(t *testing.T) {
	for _, c := range []struct {
		name, vouched string
		session       any
		refused, kept bool
	}{
		{"with the boundary", "1", "0a0b0c0d-0000-4000-8000-000000000001", true, true},
		{"without it", "", "0a0b0c0d-0000-4000-8000-000000000001", false, true},
		{"an event the node cannot read", "1", 7, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := alone(t)
			t.Setenv("PERSONA_HOME", n.data())
			t.Setenv("PERSONA_MAIN_WRITE_BOUNDARY", c.vouched)
			if err := os.Symlink(filepath.Join(n.data(), "hook.sock"), nodeclient.SocketPath()); err != nil {
				t.Fatal(err)
			}
			event, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "session_id": c.session, "tool_name": "Bash", "cwd": "/work/project",
				"tool_input": command("touch /work/project/notes.txt")})
			out := nodeclient.Hook(t.Context(), event, "w1:p1")
			if kept := len(hooks.OpenSpool(filepath.Join(n.data(), hooks.SpoolFile)).Load()); (kept == 1) != c.kept {
				t.Fatalf("%d events wait for the manager", kept)
			}
			var answer struct {
				Output struct {
					Decision string `json:"permissionDecision"`
					Reason   string `json:"permissionDecisionReason"`
				} `json:"hookSpecificOutput"`
			}
			_ = json.Unmarshal(out, &answer)
			if !c.refused && out != nil || c.refused && (answer.Output.Decision != "deny" || answer.Output.Reason != i18n.T(i18n.From(t.Context()), "node-write-boundary.unavailable")) {
				t.Fatalf("the hook printed %s", out)
			}
		})
	}
}

// alone is a resident node no manager is connected to yet.
func alone(t *testing.T) *testNode {
	t.Helper()
	n := resident(t, nil)
	n.leave()
	var up net.Conn
	n.until("the node to answer hooks", func() (ok bool) {
		var err error
		up, err = net.Dial("unix", filepath.Join(n.data(), "hook.sock"))
		return err == nil
	})
	_ = up.Close()
	return n
}
