package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// permIs says fi has the permission bits want, where a FileInfo carries real ones (osproc.PosixFileMode, #33026).
func permIs(fi os.FileInfo, want os.FileMode) bool {
	return !osproc.PosixFileMode || fi.Mode().Perm() == want
}

func readWriteBoundaryRecord(t *testing.T, dir string) (writeBoundarySeed, bool) {
	t.Helper()
	info, err := os.Stat(execpolicy.SeedPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return writeBoundarySeed{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	if osproc.PosixFileMode && info.Mode().Perm() != 0o600 {
		t.Fatalf("record mode %v, want 0600", info.Mode().Perm())
	}
	raw, err := os.ReadFile(execpolicy.SeedPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	var seed writeBoundarySeed
	if err := json.Unmarshal(raw, &seed); err != nil {
		t.Fatal(err)
	}
	return seed, true
}

// A fetched policy is recorded in the node's directory with the manager it came from (0600, written whole, "off"
// included) once the manager is known; a fetch before that is recorded when it is (node.configure). An unowned node
// records nothing, the same record is not written again, and an older record never replaces a newer one.
func TestWriteBoundaryRecordedOnFetch(t *testing.T) {
	n, hub := runtimeNode(t)
	answer := proto.AssistantLark{WriteBoundary: proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, WritableRoots: []string{"/srv/notes"}}}
	hub.mu.Lock()
	hub.answer = func(method string, _ json.RawMessage) (any, error, bool) {
		if method == "assistant.lark" {
			return answer, nil, true
		}
		return nil, nil, false
	}
	hub.mu.Unlock()
	pull := func(t *testing.T) {
		t.Helper()
		if _, _, known := n.pullPolicy(context.Background()).Boundary(); !known {
			t.Fatal("the fetch did not commit")
		}
	}
	pull(t) // no manager known yet
	if _, ok := readWriteBoundaryRecord(t, n.dir); ok {
		t.Fatal("recorded a policy without a manager")
	}
	unowned := ""
	n.assistantManagerID.Store(&unowned)
	pull(t)
	if _, ok := readWriteBoundaryRecord(t, n.dir); ok {
		t.Fatal("an unowned node recorded a policy")
	}
	n.policy.Invalidate() // invalidated before the manager is known: still this Node's fetch
	manager := "m-1"
	n.assistantManagerID.Store(&manager)
	n.recordHeldWriteBoundary() // node.configure, after the fetch
	if seed, ok := readWriteBoundaryRecord(t, n.dir); !ok || seed.ManagerID != "m-1" || seed.WriteBoundary.Mode != proto.AssistantWriteEnforce ||
		len(seed.WriteBoundary.WritableRoots) != 0 {
		t.Fatalf("recorded %+v (%v), want the enforced boundary of m-1 without its directories", seed, ok)
	}
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(execpolicy.SeedPath(n.dir), old, old); err != nil {
		t.Fatal(err)
	}
	pull(t) // the same policy again
	if info, err := os.Stat(execpolicy.SeedPath(n.dir)); err != nil || !info.ModTime().Equal(old) {
		t.Fatalf("the same record was written again (%v)", err)
	}
	if err := os.Chmod(execpolicy.SeedPath(n.dir), 0o644); err != nil {
		t.Fatal(err)
	}
	pull(t) // the same policy, in a record others can read: written again, privately
	readWriteBoundaryRecord(t, n.dir)
	hub.mu.Lock()
	answer = proto.AssistantLark{} // turned off
	hub.mu.Unlock()
	pull(t)
	seed, ok := readWriteBoundaryRecord(t, n.dir)
	if !ok || seed.ManagerID != "m-1" || !seed.WriteBoundary.IsZero() {
		t.Fatalf("recorded %+v (%v), want the boundary off", seed, ok)
	}
	seq := n.policy.Snapshot().Sequence()
	n.recordWriteBoundary(proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}, seq-1) // an earlier fetch landing late
	if seed, _ := readWriteBoundaryRecord(t, n.dir); !seed.WriteBoundary.IsZero() {
		t.Fatalf("an older record replaced the newer one: %+v", seed)
	}
}

// A new Node that has fetched no policy goes by the one recorded on this computer, without its writable directories:
// protected conversations, fresh ones with no predecessor and the spare included, start with the boundary, and their
// writes are refused as unverifiable. It does so before the connection's manager is known; then a record of another
// manager is dropped. A record with the boundary off changes nothing; one that is not a well-formed record this node
// wrote counts as the boundary on, whatever manager it names; a policy already fetched goes first.
func TestWriteBoundarySeed(t *testing.T) {
	enforced := proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, WritableRoots: []string{"/srv/notes"}}
	seeded := proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce} // no writable directories before it is verified
	record := func(managerID string, policy proto.AssistantWriteBoundary) []byte {
		raw, _ := json.Marshal(writeBoundarySeed{ManagerID: managerID, WriteBoundary: policy, UpdatedAt: time.Now()})
		return raw
	}
	for _, tc := range []struct {
		name          string
		file          []byte
		link          bool // the record is a symlink to file
		manager       string
		fetched       bool
		before, after proto.AssistantWriteBoundary
	}{
		{name: "recorded by this manager", file: record("m-1", enforced), manager: "m-1", before: seeded, after: seeded},
		{name: "recorded by another manager", file: record("m-1", enforced), manager: "m-2", before: seeded},
		{name: "recorded with the boundary off", file: record("m-1", proto.AssistantWriteBoundary{}), manager: "m-1"},
		{name: "unparsable", file: []byte("{not json"), manager: "m-2", before: seeded, after: seeded},
		{name: "null", file: []byte("null"), manager: "m-1", before: seeded, after: seeded},
		{name: "empty object", file: []byte("{}"), manager: "m-1", before: seeded, after: seeded},
		{name: "no boundary", file: []byte(`{"manager_id":"m-1","write_boundary":null}`), manager: "m-1", before: seeded, after: seeded},
		{name: "a symlink", file: record("m-1", proto.AssistantWriteBoundary{}), link: true, manager: "m-1", before: seeded, after: seeded},
		{name: "no record", manager: "m-1"},
		{name: "a policy already fetched", file: record("m-1", enforced), manager: "m-1", fetched: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, hub := runtimeNode(t)
			hub.mu.Lock()
			hub.answer = func(method string, _ json.RawMessage) (any, error, bool) {
				if method == "assistant.lark" {
					return nil, errors.New("the manager cannot answer now"), true
				}
				return nil, nil, false
			}
			hub.mu.Unlock()
			if tc.file != nil {
				path := execpolicy.SeedPath(n.dir)
				if tc.link {
					path = filepath.Join(t.TempDir(), "elsewhere.json")
					if err := os.Symlink(path, execpolicy.SeedPath(n.dir)); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(path, tc.file, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.fetched {
				n.setPolicy(n.policyConfig(), time.Now()) // fetched, with the boundary off
			}
			policy := func() proto.AssistantWriteBoundary {
				n.mu.Lock()
				defer n.mu.Unlock()
				return n.policyConfig().WriteBoundary
			}
			n.seedWriteBoundaryPolicy() // a new Node
			if got := policy(); !got.Equal(tc.before) {
				t.Fatalf("policy before the manager is known %+v, want %+v", got, tc.before)
			}
			n.confirmWriteBoundarySeed(tc.manager) // node.configure
			if got := policy(); !got.Equal(tc.after) {
				t.Fatalf("policy once the manager is known %+v, want %+v", got, tc.after)
			}
			main := modelExecution{IsMain: true}
			if launch := n.launchWritePolicy(context.Background(), "fresh-conversation", main); launch.IsZero() != tc.after.IsZero() {
				t.Fatalf("a fresh main start takes %+v with policy %+v", launch, tc.after)
			}
			if spare := n.assistantWriteLaunchPolicy(context.Background(), main); spare.IsZero() != tc.after.IsZero() {
				t.Fatalf("the spare takes %+v with policy %+v", spare, tc.after)
			}
			if tc.after.IsZero() {
				return
			}
			raw, _ := json.Marshal(hookInput{HookEventName: "PreToolUse", ToolName: "Edit", SessionID: "fresh-conversation", Cwd: t.TempDir(),
				ToolInput: hookFixturePayload(map[string]any{"file_path": filepath.Join(t.TempDir(), "notes.txt"), "old_string": "a", "new_string": "b"})})
			resp, err := n.handleHook(context.Background(), sockRequest{Kind: "hook", Input: raw, WriteBoundary: true})
			if err != nil {
				t.Fatal(err)
			}
			var out struct {
				Specific struct {
					Decision string `json:"permissionDecision"`
					Reason   string `json:"permissionDecisionReason"`
				} `json:"hookSpecificOutput"`
			}
			b, _ := json.Marshal(resp)
			_ = json.Unmarshal(b, &out)
			if out.Specific.Decision != "deny" || out.Specific.Reason != unknownPolicyReason(context.Background()) {
				t.Fatalf("a protected write with only the recorded policy: %s, want refused as unverifiable", b)
			}
		})
	}
}

// While the node cannot verify its policy, a replacement does not lose the OS sandbox its predecessor had to the one
// taken from the record; otherwise the record's boundary is the policy, and one asking for the OS sandbox the
// predecessor lacked goes first.
func TestWriteBoundarySeedLeavesTheKeptSandbox(t *testing.T) {
	n, hub := runtimeNode(t)
	hub.mu.Lock()
	hub.answer = func(method string, _ json.RawMessage) (any, error, bool) {
		if method == "assistant.lark" {
			return nil, errors.New("the manager cannot answer now"), true
		}
		return nil, nil, false
	}
	hub.mu.Unlock()
	if err := os.WriteFile(execpolicy.SeedPath(n.dir), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	n.seedWriteBoundaryPolicy()
	own := proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, OSSandbox: true, WritableRoots: []string{"/srv/notes"}}
	n.policy.Keep("conv", own)
	main := modelExecution{IsMain: true}
	if got := n.launchWritePolicy(context.Background(), "conv", main); !got.Equal(own) {
		t.Fatalf("the replacement starts with %+v, want its predecessor's sandboxed %+v", got, own)
	}
	stillKept := n.policy.HasLaunch("conv")
	if !stillKept {
		t.Fatal("a start under a policy that cannot be verified forgot what was kept")
	}
	if got := n.launchWritePolicy(context.Background(), "other", main); got.IsZero() || got.OSSandbox {
		t.Fatalf("a fresh start takes %+v, want the recorded boundary", got)
	}

	// A record that asks for the OS sandbox the predecessor lacked goes first: nothing starts less confined than it.
	raw, _ := json.Marshal(writeBoundarySeed{ManagerID: "m-1", WriteBoundary: proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, OSSandbox: true}})
	sandboxed, _ := runtimeNode(t)
	if err := os.WriteFile(execpolicy.SeedPath(sandboxed.dir), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	sandboxed.seedWriteBoundaryPolicy()
	sandboxed.policy.Keep("conv", proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce})
	if got := sandboxed.launchWritePolicy(context.Background(), "conv", main); !got.OSSandbox {
		t.Fatalf("the replacement starts with %+v, want the recorded OS sandbox", got)
	}
}

// A resident node's next connection keeps the boundary taken from the record when the connection it follows held
// none (an unowned one, or one that never fetched): the hand-over does not leave it without a policy.
func TestWriteBoundarySeedKeptThroughAnEmptyHandOver(t *testing.T) {
	n, _ := runtimeNode(t)
	if err := os.WriteFile(execpolicy.SeedPath(n.dir), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	n.seedWriteBoundaryPolicy()
	k := newAssistantKeeper()
	k.mu.Lock()
	empty := execpolicy.Snapshot{}
	k.policy = &empty
	k.mu.Unlock()
	k.adopt(n)
	got, seeded := n.policyConfig().WriteBoundary, n.policy.Snapshot().Seeded()
	if got.IsZero() || !seeded {
		t.Fatalf("after an empty hand-over the policy is %+v (from the record: %v), want the recorded boundary", got, seeded)
	}
}

// A boundary taken from the record stays the record's through a resident hand-over: the next connection still drops
// it once its manager turns out to be another.
func TestWriteBoundarySeedCheckedAfterAHandOver(t *testing.T) {
	before, _ := runtimeNode(t)
	raw, _ := json.Marshal(writeBoundarySeed{ManagerID: "m-1", WriteBoundary: proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}})
	if err := os.WriteFile(execpolicy.SeedPath(before.dir), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	before.seedWriteBoundaryPolicy()
	k := newAssistantKeeper()
	before.mu.Lock()
	k.keep(before, map[string]*assistantProc{})
	before.mu.Unlock()
	after, _ := runtimeNode(t)
	k.adopt(after)
	after.confirmWriteBoundarySeed("m-2")
	got := after.policyConfig().WriteBoundary
	if !got.IsZero() {
		t.Fatalf("another manager's record went through the hand-over: %+v", got)
	}
}

// A Node's own reading of an unreadable record goes first over a readable one an earlier connection handed over: it
// stays, whatever manager the connection turns out to have.
func TestWriteBoundarySeedUnreadableOverAHandOver(t *testing.T) {
	before, _ := runtimeNode(t)
	raw, _ := json.Marshal(writeBoundarySeed{ManagerID: "m-1", WriteBoundary: proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}})
	if err := os.WriteFile(execpolicy.SeedPath(before.dir), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	before.seedWriteBoundaryPolicy()
	k := newAssistantKeeper()
	before.mu.Lock()
	k.keep(before, map[string]*assistantProc{})
	before.mu.Unlock()
	after, _ := runtimeNode(t)
	if err := os.WriteFile(execpolicy.SeedPath(after.dir), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	after.seedWriteBoundaryPolicy()
	k.adopt(after)
	after.confirmWriteBoundarySeed("m-2")
	got, invalid := after.policyConfig().WriteBoundary, after.policy.Snapshot().Invalid()
	if got.IsZero() || invalid {
		t.Fatalf("after the hand-over the policy is %+v (invalidated: %v), want the unreadable record's boundary, not invalidated", got, invalid)
	}
}

// A boundary only read from the record stays usable through a transport loss: never fetched, it has nothing to
// invalidate, so a start under its OS sandbox is not refused as "policy unavailable". A Codex process started under
// the OS sandbox keeps its launch directories under a record that lacks it.
func TestWriteBoundarySeedThroughATransportLoss(t *testing.T) {
	n, fh, cwd, _ := newMainWriteBoundaryNode(t, proto.AssistantWriteEnforce)
	fh.mu.Lock()
	fh.larkErr = errors.New("the manager cannot answer now")
	fh.mu.Unlock()
	if err := os.WriteFile(execpolicy.SeedPath(n.dir), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	n.editPolicy(func(c *proto.AssistantLark) { c.WriteBoundary = proto.AssistantWriteBoundary{} })
	n.setPolicy(n.policyConfig(), time.Time{})
	n.mu.Unlock()
	n.seedWriteBoundaryPolicy()
	n.policy.Invalidate()
	invalid, held := n.policy.Snapshot().Invalid(), n.policyConfig().WriteBoundary
	if invalid || held.IsZero() {
		t.Fatalf("after a transport loss: invalid %v, policy %+v; want the record's boundary, not invalidated", invalid, held)
	}
	confined := proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, OSSandbox: true}
	roots, err := n.codexBoundaryRoots(t.Context(), true, cwd, confined)
	if err != nil || len(roots) == 0 {
		t.Fatalf("roots of a confined Codex process under the record's boundary: %v, %v; want its launch directories", roots, err)
	}
}

// What a connection fetched stays invalid through further hand-overs and transport losses, even under a boundary read
// from the record: its old command settings never count as current again until a fetch.
func TestWriteBoundarySeedKeepsAFetchedConfigInvalid(t *testing.T) {
	first, _ := runtimeNode(t)
	first.mu.Lock()
	first.setPolicy(proto.AssistantLark{}, time.Now()) // fetched, with the boundary off
	k := newAssistantKeeper()
	k.keep(first, map[string]*assistantProc{})
	first.mu.Unlock()
	second, _ := runtimeNode(t) // fetches nothing
	k.adopt(second)
	second.mu.Lock()
	k.keep(second, map[string]*assistantProc{})
	second.mu.Unlock()
	third, _ := runtimeNode(t)
	if err := os.WriteFile(execpolicy.SeedPath(third.dir), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	third.seedWriteBoundaryPolicy()
	k.adopt(third)
	invalid := third.policy.Snapshot().Invalid()
	third.policy.Invalidate()
	invalidAfterLoss := third.policy.Snapshot().Invalid()
	if !invalid || !invalidAfterLoss {
		t.Fatalf("a fetched configuration two hand-overs on: invalid %v, after a transport loss %v; want both invalid", invalid, invalidAfterLoss)
	}
}

type writeBoundarySeed struct {
	ManagerID     string                       `json:"manager_id"`
	WriteBoundary proto.AssistantWriteBoundary `json:"write_boundary"`
	UpdatedAt     time.Time                    `json:"updated_at"`
}
