//go:build !node_shard || node_t3codebridge

package node

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// t3codeBackgroundTranscript writes the Claude transcript of a T3 thread whose turn started background commands with
// ids (Bash run_in_background, each answered with its task id) and was then stopped: no <task-notification> follows,
// so the transcript has them all running.
func t3codeBackgroundTranscript(t *testing.T, n *Node, id string, at time.Time, ids ...string) {
	t.Helper()
	t.Cleanup(freshOffline)
	stamp := at.UTC().Format(time.RFC3339Nano)
	line := func(kind, uuid, msg string) string {
		return `{"type":"` + kind + `","uuid":"` + uuid + `","sessionId":"` + id + `","entrypoint":"t3-code","cwd":"/code/demo",` +
			`"timestamp":"` + stamp + `","message":` + msg + `}`
	}
	lines := []string{line("user", "u1", `{"role":"user","content":"Run the checks in the background"}`)}
	for i, task := range ids {
		use := "toolu_bg" + task
		lines = append(lines,
			line("assistant", "a"+task, `{"role":"assistant","model":"claude-opus-5-5","content":[{"type":"tool_use","id":"`+use+
				`","name":"Bash","input":{"command":"sleep 7`+string(rune('0'+i))+`","description":"Wait `+task+`","run_in_background":true}}]}`),
			line("user", "r"+task, `{"role":"user","content":[{"tool_use_id":"`+use+`","type":"tool_result","content":"Command running in background with ID: `+
				task+`. Output is being written to: /nonexistent/`+task+`.output"}]}`))
	}
	lines = append(lines, line("user", "u2", `{"role":"user","content":[{"type":"text","text":"[Request interrupted by user]"}]}`),
		strings.Repeat(" ", 4096))
	writeTranscript(t, n.home, "/code/demo", id, at, lines...)
}

// runningIDs and endedIDs are the ids of a row's background commands still running, and of those it lists as ended.
func runningIDs(s proto.Session) []string {
	var out []string
	for _, b := range s.Background {
		out = append(out, string(b.ID))
	}
	slices.Sort(out)
	return out
}

func endedIDs(s proto.Session) []string {
	var out []string
	for _, b := range s.BackgroundEnded() {
		if b.Status == proto.BackgroundTaskStatusEnded && b.EndedAt != nil {
			out = append(out, string(b.ID))
		}
	}
	slices.Sort(out)
	return out
}

// Stop in T3 Code ends the thread's Claude session and the background commands it ran, and the transcript, with no
// notification for them, keeps them running: the stopped thread showed as working in the background, its held queue as
// waiting on a command long gone, timed from its start (#31310). T3 Code lists the background work it still holds; once
// no run of a thread is live, a background command its transcript has running that T3 Code no longer holds is ended.
// One T3 Code still holds stays running; while a run is live, and from a T3 Code that does not list the field, the
// transcript says alone, as before.
func TestT3CodeEndsTheBackgroundWorkItNoLongerHolds(t *testing.T) {
	const (
		stopped = "dddddddd-0000-4000-8000-0000000000b1" // stopped, T3 Code holds nothing
		older   = "dddddddd-0000-4000-8000-0000000000b2" // stopped, from a T3 Code that does not list the field
		live    = "dddddddd-0000-4000-8000-0000000000b3" // a run still live
		holding = "dddddddd-0000-4000-8000-0000000000b4" // finished, T3 Code still holds one of its two commands
	)
	sqlite3WithJSON(t)
	at := time.Now().Add(-time.Minute)
	updated := at.UTC().Format(time.RFC3339Nano)
	thread := func(id, status string, pending any) map[string]any {
		th := map[string]any{"threadId": id, "projectId": "proj-1", "title": id, "status": status,
			"providerInstanceId": "claudeAgent", "model": "claude-opus-5-5", "runtimeMode": "full-access",
			"interactionMode": "default", "latestRunId": "run:thread:" + id + ":ordinal:1", "itemCount": 3,
			"updatedAt": updated}
		if pending != nil {
			th["pendingBackgroundTasks"] = pending
		}
		return th
	}
	f := newFakeT3Code(t)
	f.threads = []map[string]any{
		thread("thr-stopped", "interrupted", []any{}),
		thread("thr-older", "interrupted", nil),
		thread("thr-live", "running", []any{}),
		thread("thr-holding", "completed", []any{map[string]any{"taskId": "bgtask0041", "kind": "command"}}),
	}
	useFakeT3Code(t, f)
	db := t3codeStateDBIn(t, filepath.Join(os.Getenv("T3CODE_HOME"), "userdata"))
	for th, native := range map[string]string{"thr-stopped": stopped, "thr-older": older, "thr-live": live, "thr-holding": holding} {
		t3codeProviderThread(t, db, th, "claudeAgent", "claudeAgent", native, 1, 1)
	}
	n, _ := runtimeNode(t)
	t3codeBackgroundTranscript(t, n, stopped, at, "bgtask0011")
	t3codeBackgroundTranscript(t, n, older, at, "bgtask0021")
	t3codeBackgroundTranscript(t, n, live, at, "bgtask0031")
	t3codeBackgroundTranscript(t, n, holding, at, "bgtask0041", "bgtask0042")
	if _, err := nodeCall(t, n, "engine.use", map[string]any{"engine": proto.EngineT3Code}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.runtimeHost.setT3CodeBridge(false) })

	waitFor(t, "the threads listed with their transcripts' background commands", func() bool {
		got := listed(t, n)
		for _, id := range []string{"t3code-thr-stopped", "t3code-thr-older", "t3code-thr-live", "t3code-thr-holding"} {
			if s := got[id]; len(s.Background)+len(s.BackgroundEnded()) == 0 {
				return false
			}
		}
		return true
	})
	freshOffline()
	got := listed(t, n)
	for id, want := range map[string]struct{ running, ended []string }{
		"t3code-thr-stopped": {nil, []string{"bgtask0011"}},
		"t3code-thr-older":   {[]string{"bgtask0021"}, nil},
		"t3code-thr-live":    {[]string{"bgtask0031"}, nil},
		"t3code-thr-holding": {[]string{"bgtask0041"}, []string{"bgtask0042"}},
	} {
		s := got[id]
		if r, e := runningIDs(s), endedIDs(s); !slices.Equal(r, want.running) || !slices.Equal(e, want.ended) {
			t.Errorf("%s (status %s): running %q ended %q, want running %q ended %q", id, s.Status, r, e, want.running, want.ended)
		}
	}
	stoppedRow := got["t3code-thr-stopped"]
	for _, b := range stoppedRow.BackgroundEnded() {
		if b.ID == "bgtask0011" && (b.EndedAt == nil || b.EndedAt.Before(b.StartedAt)) {
			t.Errorf("the stopped command ended at %v, before it started at %v", b.EndedAt, b.StartedAt)
		}
	}
}

// The ids a row names as held are kept as they were said, without blanks, repeats or ids with spaces; never nil.
func TestCleanBackgroundHeld(t *testing.T) {
	if got := cleanBackgroundHeld(nil); got == nil || len(got) != 0 {
		t.Fatalf("nil → %#v, want an empty list", got)
	}
	if got := cleanBackgroundHeld([]string{" b1 ", "", "b1", "has space", "b2"}); !slices.Equal(got, []string{"b1", "b2"}) {
		t.Fatalf("got %q", got)
	}
	many := make([]string, backgroundHeldMost+5)
	for i := range many {
		many[i] = "b" + strings.Repeat("x", i+1)
	}
	if got := cleanBackgroundHeld(many); len(got) != backgroundHeldMost {
		t.Fatalf("kept %d, want %d", len(got), backgroundHeldMost)
	}
}

// A push's background_held is read for rows that name a transcript only, [] included; a row without it is not in it.
func TestRuntimeRowExtrasReadsBackgroundHeld(t *testing.T) {
	const tr = `"0e000000-0000-4000-8000-0000000000ff"`
	x := runtimeRowExtras([]byte(`{"sessions":[`+
		`{"session_id":"t3code-a","transcript":`+tr+`,"background_held":["b1"]},`+
		`{"session_id":"t3code-b","transcript":`+tr+`,"background_held":[]},`+
		`{"session_id":"t3code-c","transcript":`+tr+`},`+
		`{"session_id":"t3code-d","background_held":["b2"]}]}`), 4)
	if !slices.Equal(x.held["t3code-a"], []string{"b1"}) {
		t.Errorf("a: %q", x.held["t3code-a"])
	}
	if b, ok := x.held["t3code-b"]; !ok || b == nil || len(b) != 0 {
		t.Errorf("b: %#v %v, want an empty list said", b, ok)
	}
	for _, id := range []string{"t3code-c", "t3code-d"} {
		if _, ok := x.held[id]; ok {
			t.Errorf("%s is in held: %q", id, x.held[id])
		}
	}
}
