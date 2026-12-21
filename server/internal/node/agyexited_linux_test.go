//go:build linux && (!node_shard || node_agy)

package node

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// One push from the Antigravity companion, read through the session list with the node's own lock probe (/proc/locks,
// #21257). A conversation it marks agy_native whose agy CLI exited (its presence lock file there, held by nobody) is
// offline, and so is one with no lock file whose folder is gone, both with an unknown stop cause. One a CLI holds, one
// with no lock file in a folder that is still there, and the ones Persona started or continued keep what the companion
// says. One the user closed from Persona stays stopped by the user (#14564).
func TestAgyExitedConversationsListOffline(t *testing.T) {
	if _, err := os.ReadFile(agyProcLocksPath); err != nil {
		t.Skipf("/proc/locks unreadable in this environment: %v", err)
	}
	n, _, home := herdrNode(t)
	root := filepath.Join(home, "agy")
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", root)
	project := filepath.Join(home, "project")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	removed := filepath.Join(home, "removed-worktree") // never created
	type conv struct {
		id, cwd, fields string // fields: what the companion says beyond the row
		lock            string // "left" (a CLI had it open and exited), "held", "" (never opened in a CLI)
		want            string
	}
	convs := []conv{
		{"aaaaaaaa-0000-4000-8000-000000000001", project, `"agy_native":true`, "left", proto.StatusOffline},
		{"aaaaaaaa-0000-4000-8000-000000000002", project, `"agy_native":true`, "held", proto.StatusDone},
		{"aaaaaaaa-0000-4000-8000-000000000003", project, `"agy_native":true`, "", proto.StatusDone},
		{"aaaaaaaa-0000-4000-8000-000000000004", removed, `"agy_native":true`, "", proto.StatusOffline},
		{"aaaaaaaa-0000-4000-8000-000000000005", project, "", "left", proto.StatusDone},                          // Persona continued it
		{"aaaaaaaa-0000-4000-8000-000000000006", project, `"started_by_persona":true`, "left", proto.StatusDone}, // Persona started it
		{"aaaaaaaa-0000-4000-8000-000000000007", project, `"agy_native":true`, "left", proto.StatusOffline},      // the user closed it
	}
	// The user closed the seventh from Persona: its pane's row went, and its own row is the companion's now (agystopped.go).
	n.agyStopped = map[string]agyStop{convs[6].id: {row: "agy-w1-p7", at: time.Now()}}
	causes := map[string]proto.StopCause{convs[6].id: proto.StopUser} // the others offline: unknown
	rows := make([]string, 0, len(convs))
	for _, c := range convs {
		agyTestFile(t, root, c.id, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Look at the logs"}`+"\n")
		switch c.lock {
		case "left":
			agyPresenceLockFile(t, root, c.id)() // the CLI took it and exited: the file stays, nobody holds it
		case "held":
			agyPresenceLockFile(t, root, c.id)
		}
		row := fmt.Sprintf(`{"session_id":"agy-%s","cwd":%q,"status":"done","title":"Look at the logs"`, c.id, c.cwd)
		if c.fields != "" {
			row += "," + c.fields
		}
		rows = append(rows, row+"}")
	}
	n.runtimes = newRuntimeRegistry()
	h := n.runtimes.add(nil)
	h.ready, h.hello.Runtime = true, agyRuntimeID
	(&RuntimeHost{reg: n.runtimes}).event(h, "runtime.sessions", json.RawMessage(`{"sessions":[`+strings.Join(rows, ",")+`]}`))

	listed := listed(t, n)
	for _, c := range convs {
		got, ok := listed["agy-"+c.id]
		if !ok {
			t.Fatalf("agy-%s is not listed: %v", c.id, listed)
		}
		if got.Status != c.want {
			t.Errorf("agy-%s (%s, lock %q, %s): %s, want %s", c.id, c.fields, c.lock, filepath.Base(c.cwd), got.Status, c.want)
		}
		if got.Status != proto.StatusOffline {
			continue
		}
		cause := proto.StopUnknown
		if got.Capabilities != nil {
			cause = got.Capabilities.StopCause
		}
		if want := causes[c.id]; cause != want {
			t.Errorf("agy-%s: stop cause %q, want %q", c.id, cause, want)
		}
	}
}

// The external CLI can exit without flushing task completion into its transcript or summary.
func TestAgyExternalBackgroundAfterCLIExit(t *testing.T) {
	if _, err := os.ReadFile(agyProcLocksPath); err != nil {
		t.Skipf("/proc/locks unreadable: %v", err)
	}
	n, _, home := herdrNode(t)
	root := filepath.Join(home, "agy")
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", root)
	withAgyExitProcesses(t, nil, nil, false)
	withAgyBrainOpen(t, nil, true)
	input := agyExitTestTranscript
	transcript := agyTestFile(t, root, agyTestID, input)
	meta, ok := n.agyTranscriptMeta(agyTestID)
	if !ok || meta.Turn().FinalSeq() != 3 || len(meta.background.Running()) != 1 {
		t.Fatalf("expected completed turn with one unfinished task, got %+v", meta)
	}

	n.runtimes = newRuntimeRegistry()
	h := n.runtimes.add(nil)
	h.ready, h.hello.Runtime = true, agyRuntimeID
	background, err := json.Marshal(meta.background.Running())
	if err != nil {
		t.Fatal(err)
	}
	const sid = "agy-" + agyTestID
	(&RuntimeHost{reg: n.runtimes}).event(h, "runtime.sessions", json.RawMessage(fmt.Sprintf(
		`{"sessions":[{"session_id":%q,"cwd":%q,"agy_native":true,"status":"working","background":%s}]}`, sid, home, background)))

	unlock := agyPresenceLockFile(t, root, agyTestID)
	if row := listed(t, n)[sid]; row.Status != proto.StatusWorking || len(row.Background) != 1 {
		t.Fatalf("live external CLI lost its work: status=%q background=%v", row.Status, row.Background)
	}
	unlock()
	row := listed(t, n)[sid]
	if row.SourceKind != proto.SourceRuntime || row.Status != proto.StatusOffline || len(row.Background) != 0 ||
		len(row.BackgroundEnded()) != 0 {
		t.Fatalf("after external CLI exit: source=%q status=%q background=%v completed=%v",
			row.SourceKind, row.Status, row.Background, row.BackgroundEnded())
	}
	for _, method := range []string{"session.info", "session.screen"} {
		result, err := request(t, n, method, map[string]any{"session_id": sid})
		if err != nil || result["status"] != proto.StatusOffline {
			t.Fatalf("%s after exit: %v, %v", method, result, err)
		}
	}
	if raw, err := os.ReadFile(transcript); err != nil || string(raw) != input {
		t.Fatalf("transcript changed, read error=%v", err)
	}
}
