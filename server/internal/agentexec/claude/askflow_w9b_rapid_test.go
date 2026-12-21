package claude

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/transcript"
	"pgregory.net/rapid"
)

// validPluginDialog builds the exact "Turn it on" question the strict classifier
// accepts, with the cursor on the first choice and a trailing "Chat about this".
func validPluginDialog() *screen.Dialog {
	return &screen.Dialog{
		Header:   PluginAskHeader,
		Question: "Turn on the plugin persona@persona?",
		Detail:   PluginAskBody,
		Cursor:   "1",
		Options: []screen.Option{
			{Key: "1", Label: "Not now", Keys: []string{"1"}},
			{Key: "2", Label: "Turn it on", Keys: []string{"2"}},
			{Key: "3", Label: "Chat about this", Kind: screen.KindChat, Keys: []string{"3"}},
		},
	}
}

func TestAskflowPluginAskKeysExactQuestion(t *testing.T) {
	if got := PluginAskKeys(validPluginDialog(), "persona@persona"); !equalStrings(got, []string{"2"}) {
		t.Fatalf("valid question: keys %v", got)
	}
	// Cursor may rest on either answer choice.
	d := validPluginDialog()
	d.Cursor = "2"
	if got := PluginAskKeys(d, "persona@persona"); !equalStrings(got, []string{"2"}) {
		t.Fatalf("cursor on yes: keys %v", got)
	}
	// The chat row is optional.
	d = validPluginDialog()
	d.Options = d.Options[:2]
	if got := PluginAskKeys(d, "persona@persona"); !equalStrings(got, []string{"2"}) {
		t.Fatalf("no chat row: keys %v", got)
	}

	if got := PluginAskKeys(nil, "persona@persona"); got != nil {
		t.Fatalf("nil dialog: %v", got)
	}

	cases := map[string]func(*screen.Dialog){
		"empty id":   func(d *screen.Dialog) {},
		"no cursor":  func(d *screen.Dialog) { d.Cursor = "" },
		"multi":      func(d *screen.Dialog) { d.Multi = true },
		"steps":      func(d *screen.Dialog) { d.Steps = []screen.Step{{}} },
		"review":     func(d *screen.Dialog) { d.Review = true },
		"incomplete": func(d *screen.Dialog) { d.Incomplete = true },
		"command":    func(d *screen.Dialog) { d.Command = "git push" },
		"warning":    func(d *screen.Dialog) { d.Warning = "careful" },
		"description": func(d *screen.Dialog) {
			d.Description = "explain"
		},
		"other header": func(d *screen.Dialog) { d.Header = "Deploy" },
		"other plugin": func(d *screen.Dialog) {
			d.Question = "Turn on the plugin other@persona?"
		},
		"wrong body": func(d *screen.Dialog) { d.Detail = "This reloads your plugins." },
		"swapped choices": func(d *screen.Dialog) {
			d.Options[0], d.Options[1] = d.Options[1], d.Options[0]
		},
		"yes not key 2":  func(d *screen.Dialog) { d.Options[1].Keys = []string{"1"} },
		"cursor absent":  func(d *screen.Dialog) { d.Cursor = "9" },
		"option detail":  func(d *screen.Dialog) { d.Options[1].Detail = "extra" },
		"checked option": func(d *screen.Dialog) { d.Options[0].Checked = true },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			d := validPluginDialog()
			id := "persona@persona"
			if name == "empty id" {
				id = ""
			}
			mutate(d)
			if got := PluginAskKeys(d, id); got != nil {
				t.Fatalf("%s: expected nil, got %v", name, got)
			}
		})
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestAskflowVerdictCoresPrecedence(t *testing.T) {
	// Session verdict: a non-empty session why always wins; otherwise the pane
	// mismatch is reported; matching pane and no reason means proceed.
	if got := PluginAskSessionWhy("not a Claude Code pane", "p1", "p1"); got != "not a Claude Code pane" {
		t.Fatalf("session why precedence: %q", got)
	}
	if got := PluginAskSessionWhy("", "listed", "asked"); got != "the question is in pane asked, the session in listed" {
		t.Fatalf("pane mismatch: %q", got)
	}
	if got := PluginAskSessionWhy("", "same", "same"); got != "" {
		t.Fatalf("matching pane should proceed: %q", got)
	}

	keys := PluginAskKeys(validPluginDialog(), "persona@persona")
	d := validPluginDialog()
	d.Rev = "r1"
	if got := PluginAskRecheckWhy(d, "r1", "persona@persona", keys); got != "" {
		t.Fatalf("unchanged dialog: %q", got)
	}
	if got := PluginAskRecheckWhy(nil, "r1", "persona@persona", keys); got == "" {
		t.Fatal("nil dialog must block")
	}
	if got := PluginAskRecheckWhy(&screen.Dialog{Rev: "r2"}, "r1", "persona@persona", keys); got != "the question changed before the answer" {
		t.Fatalf("rev change: %q", got)
	}
	if got := PluginAskRecheckWhy(d, "r1", "persona@persona", []string{"3"}); got != "the question changed before the answer" {
		t.Fatalf("keys change: %q", got)
	}
}

func TestAskflowAnswerTextBuilder(t *testing.T) {
	ix := proto.Interaction{Questions: []proto.Question{{Question: "First\nline?"}, {Question: "Second?"}}}
	if got := OutsideAnswerText(ix, proto.Resolution{Answers: map[string]string{"Second?": "yes", "First\nline?": " "}}); !strings.Contains(got, "Second? → yes") ||
		strings.Contains(got, "First") {
		t.Fatalf("only answered questions: %q", got)
	}
	if got := OutsideAnswerText(ix, proto.Resolution{}); got != "" {
		t.Fatalf("no answers: %q", got)
	}
	got := OutsideAnswerText(ix, proto.Resolution{Answers: map[string]string{"First\nline?": "no"}, AnsweredBy: proto.AnsweredByAssistant, Reason: "your rule"})
	if !strings.Contains(got, "First line? → no") || !strings.Contains(got, "your rule") {
		t.Fatalf("assistant answer: %q", got)
	}
	if OneLineText("a\n b\t c") != "a b c" {
		t.Fatalf("one line fold: %q", OneLineText("a\n b\t c"))
	}
}

func askTranscriptLine(kind, uuid, ts, id, body string) string {
	return `{"type":"` + kind + `","uuid":"` + uuid + `","timestamp":"` + ts + `","sessionId":"` + id + `","message":` + body + `}`
}

func writeAskTranscript(t *testing.T, lines ...string) *transcript.File {
	t.Helper()
	p := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return transcript.NewFile(p)
}

const askQuestionInput = `{"questions":[{"question":"Which one?","header":"Pick","options":[{"label":"A"},{"label":"B"}]}]}`

func askUserLine(uuid, ts, id, content string) string {
	return askTranscriptLine("user", uuid, ts, id, `{"role":"user","content":"`+content+`"}`)
}

func askToolUseLine(uuid, ts, id, toolUseID, toolName, input string) string {
	return askTranscriptLine("assistant", uuid, ts, id,
		`{"role":"assistant","content":[{"type":"tool_use","id":"`+toolUseID+`","name":"`+toolName+`","input":`+input+`}]}`)
}

func askToolResultLine(uuid, ts, id, toolUseID string) string {
	return askTranscriptLine("user", uuid, ts, id,
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"`+toolUseID+`","content":"A"}]}`)
}

// TestAskflowReadPendingFileOpenAsk is the mutation target for the reader core:
// an open AskUserQuestion in the current turn is returned.
func TestAskflowReadPendingFileOpenAsk(t *testing.T) {
	f := writeAskTranscript(t,
		askUserLine("u1", "2026-11-04T09:00:00Z", "s1", "choose"),
		askToolUseLine("a1", "2026-11-04T09:00:09Z", "s1", "toolu_1", "AskUserQuestion", askQuestionInput),
	)
	item, err := ReadPendingOutsideAskFile(f)
	if err != nil {
		t.Fatal(err)
	}
	if item == nil || item.ToolUseID != "toolu_1" || item.ToolName != "AskUserQuestion" {
		t.Fatalf("open ask = %+v", item)
	}
	if cp := CopyItemPtr(item); cp == item {
		t.Fatal("CopyItemPtr must return a distinct pointer")
	}
}

func TestAskflowReadPendingFileClosesAndTurns(t *testing.T) {
	// Answered by a tool_result: no pending call.
	f := writeAskTranscript(t,
		askUserLine("u1", "2026-11-04T09:00:00Z", "s1", "choose"),
		askToolUseLine("a1", "2026-11-04T09:00:09Z", "s1", "toolu_1", "AskUserQuestion", askQuestionInput),
		askToolResultLine("r1", "2026-11-04T09:01:00Z", "s1", "toolu_1"),
	)
	if item, _ := ReadPendingOutsideAskFile(f); item != nil {
		t.Fatalf("answered ask returned: %+v", item)
	}

	// A newer genuine user prompt starts a new turn: the old ask is cleared.
	f = writeAskTranscript(t,
		askUserLine("u1", "2026-11-04T09:00:00Z", "s1", "choose"),
		askToolUseLine("a1", "2026-11-04T09:00:09Z", "s1", "toolu_1", "AskUserQuestion", askQuestionInput),
		askUserLine("u2", "2026-11-04T09:02:00Z", "s1", "new task"),
	)
	if item, _ := ReadPendingOutsideAskFile(f); item != nil {
		t.Fatalf("stale ask across new turn returned: %+v", item)
	}

	// A non-question tool call is not a card.
	f = writeAskTranscript(t,
		askUserLine("u1", "2026-11-04T09:00:00Z", "s1", "run"),
		askToolUseLine("a1", "2026-11-04T09:00:09Z", "s1", "toolu_bash", "Bash", `{"command":"ls"}`),
	)
	if item, _ := ReadPendingOutsideAskFile(f); item != nil {
		t.Fatalf("Bash call returned as ask: %+v", item)
	}
}

// TestRapidAskflowOneLineInvariant folds arbitrary whitespace into single
// spaces with no leading or trailing run.
func TestRapidAskflowOneLineInvariant(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s := rapid.String().Draw(t, "s")
		got := OneLineText(s)
		if got != strings.TrimSpace(got) {
			t.Fatalf("leading/trailing whitespace: %q", got)
		}
		if strings.Contains(got, "\n") || strings.Contains(got, "\t") {
			t.Fatalf("line break/tab survived: %q", got)
		}
		if strings.Contains(got, "  ") {
			t.Fatalf("double space: %q", got)
		}
	})
}

// TestRapidAskflowSessionVerdictPrecedence models the precedence of the pure
// session verdict: a non-empty reason always wins; otherwise equal panes pass.
func TestRapidAskflowSessionVerdictPrecedence(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		why := rapid.StringMatching(`[a-z ]{0,20}`).Draw(t, "why")
		listed := rapid.StringMatching(`[a-z0-9:]{1,8}`).Draw(t, "listed")
		pane := rapid.StringMatching(`[a-z0-9:]{1,8}`).Draw(t, "pane")
		got := PluginAskSessionWhy(why, listed, pane)
		switch {
		case why != "":
			if got != why {
				t.Fatalf("session why precedence: got %q want %q", got, why)
			}
		case listed == pane:
			if got != "" {
				t.Fatalf("equal panes must pass, got %q", got)
			}
		default:
			want := "the question is in pane " + pane + ", the session in " + listed
			if got != want {
				t.Fatalf("mismatch: got %q want %q", got, want)
			}
		}
	})
}

// TestAskflowAnswersForScan locks the pid + session-why precedence of the
// answersPluginAskFor scan moved into the sink.
func TestAskflowAnswersForScan(t *testing.T) {
	runPID := map[string]int{"a": 4242, "b": 4343}
	runOK := map[string]bool{"a": true, "b": true}
	session := func(id string) (string, int, string, string) {
		switch id {
		case "a":
			return "p1", 4242, "/cfg", ""
		case "b":
			return "p2", 4343, "/cfg2", "on the agents list"
		}
		return "", 0, "", "missing"
	}
	run := func(id string) (int, bool) { return runPID[id], runOK[id] }

	if !PluginAskAnswersFor(4242, []string{"b", "a"}, run, session) {
		t.Fatal("the matching live session with no why must answer")
	}
	// pid match but the session resolution rejects it.
	if PluginAskAnswersFor(4343, []string{"b"}, run, session) {
		t.Fatal("a session with a rejection why must not answer")
	}
	// The run pid differs from the requested pid.
	if PluginAskAnswersFor(9999, []string{"a"}, run, session) {
		t.Fatal("a non-matching pid must not answer")
	}
	if PluginAskAnswersFor(4242, nil, run, session) {
		t.Fatal("no ids must not answer")
	}
}

// TestAskflowOutsideAnswerFlowPrecedence walks the cancel/dismiss/card/empty/
// send/hold ordering of the moved outside-answer driver with fake seams.
func TestAskflowOutsideAnswerFlowPrecedence(t *testing.T) {
	ctx := context.Background()
	gone := errors.New("gone")

	t.Run("cancel rejected before any effect", func(t *testing.T) {
		dismissed, held, sent := 0, 0, 0
		err := OutsideAnswerFlow(ctx, "s", "c1", proto.Resolution{Cancel: true},
			func(string, string) { dismissed++ },
			func() *proto.Interaction { t.Fatal("findCard must not run on cancel"); return nil },
			func(context.Context) string { return "en" },
			func(context.Context, string) (bool, error) { sent++; return true, nil },
			func(string, string) { held++ },
			func() error { return gone },
		)
		if err == nil || !strings.Contains(err.Error(), "cancellation is unavailable") {
			t.Fatalf("cancel err = %v", err)
		}
		if dismissed != 0 || sent != 0 || held != 0 {
			t.Fatalf("effects after cancel: d=%d s=%d h=%d", dismissed, sent, held)
		}
	})

	t.Run("dismiss returns without card lookup", func(t *testing.T) {
		dismissed := 0
		err := OutsideAnswerFlow(ctx, "s", "c1", proto.Resolution{Dismiss: true},
			func(session, id string) {
				if session != "s" || id != "c1" {
					t.Fatalf("dismiss args %q %q", session, id)
				}
				dismissed++
			},
			func() *proto.Interaction { t.Fatal("findCard must not run on dismiss"); return nil },
			func(context.Context) string { return "en" },
			func(context.Context, string) (bool, error) { t.Fatal("send must not run"); return false, nil },
			func(string, string) {}, func() error { return gone },
		)
		if err != nil || dismissed != 1 {
			t.Fatalf("dismiss: err=%v dismissed=%d", err, dismissed)
		}
	})

	t.Run("missing card is gone refusal", func(t *testing.T) {
		called := false
		err := OutsideAnswerFlow(ctx, "s", "c1", proto.Resolution{},
			func(string, string) {}, func() *proto.Interaction { return nil },
			func(context.Context) string { return "en" },
			func(context.Context, string) (bool, error) { return true, nil },
			func(string, string) {}, func() error { called = true; return gone },
		)
		if !errors.Is(err, gone) || !called {
			t.Fatalf("want gone refusal, err=%v called=%v", err, called)
		}
	})

	t.Run("empty answer is the Chinese rejection", func(t *testing.T) {
		card := &proto.Interaction{Questions: []proto.Question{{Question: "Q?"}}}
		err := OutsideAnswerFlow(ctx, "s", "c1", proto.Resolution{},
			func(string, string) {}, func() *proto.Interaction { return card },
			func(context.Context) string { return "en" },
			func(context.Context, string) (bool, error) {
				t.Fatal("send must not run for empty text")
				return false, nil
			},
			func(string, string) {}, func() error { return gone },
		)
		if err == nil || err.Error() != "没有回答任何一道题" {
			t.Fatalf("empty answer err = %v", err)
		}
	})

	t.Run("handled answer sends and holds", func(t *testing.T) {
		card := &proto.Interaction{Questions: []proto.Question{{Question: "Q?"}}}
		var gotText string
		held := false
		err := OutsideAnswerFlow(ctx, "s", "c1",
			proto.Resolution{Answers: map[string]string{"Q?": "yes"}},
			func(string, string) {}, func() *proto.Interaction { return card },
			func(context.Context) string { return "en" },
			func(_ context.Context, text string) (bool, error) { gotText = text; return true, nil },
			func(string, string) { held = true }, func() error { return gone },
		)
		if err != nil || !held {
			t.Fatalf("success: err=%v held=%v text=%q", err, held, gotText)
		}
		if !strings.Contains(gotText, "Q? → yes") {
			t.Fatalf("sent text %q", gotText)
		}
	})

	t.Run("unhandled send is gone and does not hold", func(t *testing.T) {
		card := &proto.Interaction{Questions: []proto.Question{{Question: "Q?"}}}
		held := false
		err := OutsideAnswerFlow(ctx, "s", "c1",
			proto.Resolution{Answers: map[string]string{"Q?": "yes"}},
			func(string, string) {}, func() *proto.Interaction { return card },
			func(context.Context) string { return "en" },
			func(context.Context, string) (bool, error) { return false, nil },
			func(string, string) { held = true }, func() error { return gone },
		)
		if !errors.Is(err, gone) || held {
			t.Fatalf("unhandled: err=%v held=%v", err, held)
		}
	})
}

// TestAskflowPluginAskSessionFlow locks the lazy precedence of the session
// resolution moved whole into the sink, using primitive seams.
func TestAskflowPluginAskSessionFlow(t *testing.T) {
	const pane = "herdr-core:t1" // a polled engine pane
	type facts struct {
		agent, paneID string
		ok, onList    bool
		personaOnly   bool
		started       bool
		runPID        int
		start         string
		runOK         bool
		startMatch    bool
		dir           string
		dirOK         bool
	}
	base := facts{agent: "claude", paneID: pane, ok: true, runPID: 4242, runOK: true, startMatch: true, dir: "/cfg", dirOK: true}
	cases := map[string]struct {
		mutate  func(*facts)
		wantWhy string
	}{
		"unknown session":          {func(f *facts) { f.ok = false }, "not a Claude Code pane the node lists"},
		"wrong agent":              {func(f *facts) { f.agent = "codex" }, "not a Claude Code pane the node lists"},
		"empty pane":               {func(f *facts) { f.paneID = "" }, "not a Claude Code pane the node lists"},
		"unpolled pane":            {func(f *facts) { f.paneID = "tmux:%3" }, "its terminal is not one whose screen the node reads"},
		"agents list":              {func(f *facts) { f.onList = true }, "it is on Claude's agents list"},
		"persona only not started": {func(f *facts) { f.personaOnly = true; f.started = false }, "Persona shows only the sessions it started"},
		"no run":                   {func(f *facts) { f.runOK = false }, "no single live claude runs it"},
		"zero pid":                 {func(f *facts) { f.runPID = 0 }, "no single live claude runs it"},
		"exited":                   {func(f *facts) { f.start = "mark"; f.startMatch = false }, "its claude has exited"},
		"unknown config dir":       {func(f *facts) { f.dirOK = false }, "its claude's config directory is unknown"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := base
			tc.mutate(&f)
			gotPane, pid, dir, why := PluginAskSessionFlow("s1",
				func() (string, string, bool, bool) { return f.agent, f.paneID, f.ok, f.onList },
				func() bool { return f.personaOnly },
				func() bool { return f.started },
				func() (int, string, bool) { return f.runPID, f.start, f.runOK },
				func(int) string {
					if f.startMatch {
						return f.start
					}
					return "other-mark"
				},
				func(int) (string, bool) { return f.dir, f.dirOK },
			)
			if why != tc.wantWhy {
				t.Fatalf("why = %q, want %q", why, tc.wantWhy)
			}
			if why != "" && (gotPane != "" || pid != 0 || dir != "") {
				t.Fatalf("rejection must return zero location, got %q %d %q", gotPane, pid, dir)
			}
		})
	}

	t.Run("success resolves pane pid dir", func(t *testing.T) {
		f := base
		p, pid, dir, why := PluginAskSessionFlow("s1",
			func() (string, string, bool, bool) { return f.agent, f.paneID, f.ok, f.onList },
			func() bool { return f.personaOnly },
			func() bool { return f.started },
			func() (int, string, bool) { return f.runPID, f.start, f.runOK },
			func(int) string { return f.start },
			func(int) (string, bool) { return f.dir, f.dirOK },
		)
		if why != "" || p != pane || pid != 4242 || dir != "/cfg" {
			t.Fatalf("success = %q %d %q %q", p, pid, dir, why)
		}
	})

	// personaOnly with a started session passes that gate.
	t.Run("persona only started passes", func(t *testing.T) {
		f := base
		f.personaOnly, f.started = true, true
		_, _, _, why := PluginAskSessionFlow("s1",
			func() (string, string, bool, bool) { return f.agent, f.paneID, f.ok, f.onList },
			func() bool { return f.personaOnly },
			func() bool { return f.started },
			func() (int, string, bool) { return f.runPID, f.start, f.runOK },
			func(int) string { return "" },
			func(int) (string, bool) { return f.dir, f.dirOK },
		)
		if why != "" {
			t.Fatalf("started session must pass persona gate: %q", why)
		}
	})
}
