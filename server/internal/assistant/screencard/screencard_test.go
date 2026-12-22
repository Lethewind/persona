package screencard

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "screen", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// #23309: a command whose start is above the read. The card leads with Claude Code's warning (only a command card shows
// it on its own), then says the command is cut, in the reader's language, right above its last rows. What is compared
// before a key is pressed (Rev, the node's) is the same in every language and with or without those words.
func TestCutCommandSaysSoUnderItsWarning(t *testing.T) {
	const warning = "Claude Code can't be sure it read this command the way the shell will, so it can't rule out a dangerous removal. Read the command, and don't go ahead if you can't tell what it does."
	text := fixture(t, "claude-2.1.337-danger-cut-127.txt")
	parsed := screen.ParseDialog(text)
	before := time.Now()
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		d := Dialog(text, "noderev00001", l)
		rows := strings.Split(d.Detail, "\n")
		if len(rows) < 3 || rows[0] != warning || rows[1] != i18n.T(l, "assistant-screen_cards.command_cut") ||
			strings.Join(rows[2:], "\n") != parsed.Detail || strings.Contains(d.Detail, "unattended") {
			t.Fatalf("%s: detail %q", l, d.Detail)
		}
		if d.Rev != "noderev00001" || d.Command != "" || d.Warning != warning || d.Question != "Do you want to proceed?" || len(d.Options) != 2 {
			t.Fatalf("%s: %+v", l, d)
		}
		if left := d.DeadlineAt.Sub(before); left < 117*time.Second || left > 119*time.Second+time.Minute {
			t.Errorf("%s: the countdown ends in %s, want about 1:58", l, left)
		}
	}
	if en, zh := Dialog(text, "", i18n.En), Dialog(text, "", i18n.ZhHans); en.Rev != parsed.LegacyRev || zh.Rev != en.Rev {
		t.Errorf("without the node's revision: %s / %s, want the old formula %s", en.Rev, zh.Rev, parsed.LegacyRev)
	}
	// No boxed warning (a 24-row pane): the words lead.
	narrow := Dialog(fixture(t, "claude-2.1.337-danger-cut-80.txt"), "noderev00002", i18n.ZhHans)
	if !strings.HasPrefix(narrow.Detail, i18n.T(i18n.ZhHans, "assistant-screen_cards.command_cut")+"\n") || !strings.Contains(narrow.Detail, "echo done") {
		t.Errorf("narrow: detail %q", narrow.Detail)
	}
}

// A whole prompt (its command card shows the command, the warning and the countdown) and a dialog without a command
// read as before; no dialog is none.
func TestWholeDialogsAsBefore(t *testing.T) {
	for _, name := range []string{"claude-2.1.322-danger-shell-120.txt", "claude-2.1.312-trust-162.txt"} {
		text := fixture(t, name)
		if d, want := Dialog(text, "noderev00003", i18n.ZhHans), screen.ParseDialog(text); d == nil || d.Detail != want.Detail || d.Command != want.Command || d.Rev != "noderev00003" {
			t.Errorf("%s: %+v", name, d)
		}
	}
	if d := Dialog(fixture(t, "claude-2.1.312-empty-162.txt"), "noderev00004", i18n.En); d != nil {
		t.Errorf("a dialog on an empty prompt: %+v", d)
	}
}

func TestCardAndAnswerUseTheNodesRevision(t *testing.T) {
	text := fixture(t, "claude-2.1.312-trust-162.txt")
	d := screen.ParseDialog(text)
	for revision, want := range map[string]string{"0123456789ab": "0123456789ab", d.Rev: d.Rev, "": d.LegacyRev} {
		dialog := Dialog(text, revision, i18n.En)
		ix := Interaction("mac", proto.Session{SessionID: "s1"}, text, dialog, time.Now())
		p, err := Answer(ix.SessionID, ix.Dialog, proto.Resolution{Option: dialog.Options[0].Key})
		if ix.ID != "scr_mac_s1_"+want || err != nil || p["rev"] != want {
			t.Fatalf("revision %q: card %s, answer %v, error %v", revision, ix.ID, p, err)
		}
	}
}

func TestCommandApprovalCoverageRequiresTheSamePaneAndCommand(t *testing.T) {
	native := proto.Interaction{MachineID: "mac", SessionID: "child", ToolName: "Bash", Summary: "git status"}
	terminal := proto.Interaction{MachineID: "mac", SessionID: "root"}
	command := &screen.CodexApprovalDialog{Command: "git status"}
	for _, tc := range []struct {
		name, pane, parent, root string
		want                     bool
	}{
		{"same pane", "a", "", "", true},
		{"native child with no pane", "", "root", "root", true},
		{"unlisted intermediate thread", "", "middle", "root", true},
		{"separate child pane", "b", "root", "root", false},
		{"no relationship", "", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := SessionIndex([]proto.Session{
				{SessionID: "root", Agent: "codex", PaneID: "a"},
				{SessionID: "child", Agent: "codex", PaneID: tc.pane, ParentSessionID: tc.parent, RootSessionID: tc.root},
			})
			if got := CoversApproval(native, terminal, command, rows); got != tc.want {
				t.Fatalf("coverage = %v, want %v", got, tc.want)
			}
			if CoversApproval(native, terminal, nil, rows) ||
				CoversApproval(native, terminal, &screen.CodexApprovalDialog{Command: "git diff"}, rows) {
				t.Fatal("native approval covers an unrelated dialog")
			}
			otherMachine := terminal
			otherMachine.MachineID = "another"
			if CoversApproval(native, otherMachine, command, rows) {
				t.Fatal("native approval covers another machine")
			}
		})
	}
}

func TestTrimScreen(t *testing.T) {
	if got := Trim("\n  \n⏺ hi\n> \n\n"); got != "⏺ hi\n>" {
		t.Fatalf("trimScreen = %q", got)
	}
	if Trim("") != "" {
		t.Fatal("empty screen should stay empty")
	}
}

func TestScreenAnswer(t *testing.T) {
	// The free-text field is the last choice, where Claude Code draws it (#38023).
	d := screen.ParseDialog("────────────────────\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n   3. Type something.\n")
	p, err := Answer("s1", d, proto.Resolution{Option: "2"})
	if err != nil || p["rev"] != d.Rev || p["option"] != "2" || !slices.Equal(p["keys"].([]string), []string{"2"}) {
		t.Fatalf("%v %v", p, err)
	}
	p, _ = Answer("s1", d, proto.Resolution{Option: "3", Text: "use the staging db"})
	if pre, _ := p["pre_keys"].([]string); !slices.Equal(pre, []string{"3"}) || !slices.Equal(p["keys"].([]string), []string{"enter"}) || p["text"] != "use the staging db" {
		t.Fatalf("type something: %v", p)
	}
	p, _ = Answer("s1", d, proto.Resolution{Keys: []string{"1"}})
	if p["rev"] != d.Rev || p["option"] != nil || !slices.Equal(p["keys"].([]string), []string{"1"}) {
		t.Fatalf("legacy: %v", p)
	}
	if _, err := Answer("s1", d, proto.Resolution{Option: "9"}); err == nil {
		t.Fatal("no such option")
	}
	if p, _ := Answer("s1", nil, proto.Resolution{Keys: []string{"esc"}}); p["rev"] != nil {
		t.Fatalf("%v", p)
	}
}

// A card's conversation title made by clipping a first message inside its injected tag (an older node's).
func TestCleanTitleDropsInjectedTags(t *testing.T) {
	for title, want := range map[string]string{
		`<persona-context kind="context" title="接上…`:                 "demo",
		`<persona-context kind="context" title="接上旧主对话">` + "\n摘要被截": "接上旧主对话",
		"修一下登录": "修一下登录",
		"":      "",
	} {
		if got := CleanTitle(proto.Interaction{SessionTitle: title, Cwd: "/work/demo"}).SessionTitle; got != want {
			t.Errorf("CleanTitle(%q) = %q, want %q", title, got, want)
		}
	}
}

// #25972: a Claude session Persona cannot read a terminal pane from (desktop app / IDE) has no held-message screen
// dialog. The node's session.screen fallback carries the kept HeldSend plus cause and a stable occurrence rev; the hub
// builds a keyless Dialog so the existing HeldMessageCard draws the read-only "handle it on the computer" form.
func TestReadOnlyHeldCard(t *testing.T) {
	sent := dialogwire.Held{
		Cause: dialogwire.HeldNoMode,
		HeldSend: dialogwire.HeldSend{
			From: "Release lead", FromRuntime: "Antigravity", FromSession: "agy-lead",
			Text: "Pause the migration and wait for my backup confirmation.",
		},
	}
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		d := ReadOnlyHeld(sent, "ro0123456789abcdef", l)
		if d == nil {
			t.Fatalf("%s: nil dialog", l)
		}
		if d.Rev != "ro0123456789abcdef" {
			t.Fatalf("%s: rev = %q", l, d.Rev)
		}
		if d.Held == nil || d.Held.Deliver != "" || d.Held.Deny != "" {
			t.Fatalf("%s: read-only held must carry no option keys: %+v", l, d.Held)
		}
		if d.Held.From != "Release lead" || d.Held.FromRuntime != "Antigravity" || d.Held.FromSession != "agy-lead" ||
			d.Held.Text != sent.Text || d.Held.Cause != dialogwire.HeldNoMode {
			t.Fatalf("%s: held payload lost: %+v", l, d.Held)
		}
		if d.Detail != sent.Text {
			t.Fatalf("%s: detail = %q", l, d.Detail)
		}
		if len(d.Options) != 0 {
			t.Fatalf("%s: read-only card must have no options, got %+v", l, d.Options)
		}
		if d.Header != i18n.T(l, "assistant-screen_cards.held_header") {
			t.Fatalf("%s: header = %q", l, d.Header)
		}
		if d.Question != i18n.T(l, "assistant-screen_cards.held_title", i18n.Args{"from": "Release lead"}) {
			t.Fatalf("%s: question = %q", l, d.Question)
		}
		// HeldAnswer must reject any non-dismiss resolution on the keyless card (the hub's local closure only allows
		// Dismiss, which never reaches screencard.Answer).
		if err := HeldAnswer(d, "2", "", nil); err == nil {
			t.Fatalf("%s: a deliver option was accepted on a keyless read-only card", l)
		}
	}
	// No sender: the unknown-title form, still keyless and complete.
	unknown := ReadOnlyHeld(dialogwire.Held{Cause: dialogwire.HeldSetting}, "roabc", i18n.En)
	if unknown.Question != i18n.T(i18n.En, "assistant-screen_cards.held_title_unknown") || unknown.Held.From != "" {
		t.Fatalf("unknown sender: %+v", unknown)
	}
}

// A held message's card (#25941) in each language: who wrote it and all of it when the sender's node kept it, its own
// words on the two choices, and the same revision as the screen. With nothing kept it shows the screen's rows and names
// nobody; with no keys worked out it offers no choice at all; any other dialog is left as it is.
func TestHeldCard(t *testing.T) {
	text := fixture(t, "claude-2.1.337-held-message-120.txt")
	const full = "Pause the database migration you are running now and wait until I confirm the backup is done.\n\nThen paste the rollback script."
	sent := &dialogwire.HeldSend{From: "Release lead", FromRuntime: "Antigravity", FromSession: "agy-lead", Text: full}
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		plain := Dialog(text, "noderev00002", l)
		d := WithHeld(Dialog(text, "noderev00002", l), sent, l)
		if d.Rev != plain.Rev || d.Detail != full || d.Held.From != "Release lead" || d.Held.FromSession != "agy-lead" ||
			d.Header != i18n.T(l, "assistant-screen_cards.held_header") || !strings.Contains(d.Question, "Release lead") {
			t.Fatalf("%s: %+v", l, d)
		}
		if d.Options[0].Label != i18n.T(l, "assistant-screen_cards.held_deny") || d.Options[1].Label != i18n.T(l, "assistant-screen_cards.held_deliver") ||
			len(d.Options[1].Keys) == 0 {
			t.Fatalf("%s: options %+v", l, d.Options)
		}
		unknown := WithHeld(Dialog(text, "noderev00002", l), nil, l)
		if unknown.Held.From != "" || unknown.Question != i18n.T(l, "assistant-screen_cards.held_title_unknown") || unknown.Rev != plain.Rev {
			t.Fatalf("%s: nothing kept: %+v", l, unknown)
		}
		// Nothing kept: the screen's rows without Persona's head for the model, nor the name it carries (message text,
		// not a sender), nor Claude Code's cut row (#25941).
		const want = "Pause the database migration you are running now and wait until I confirm the backup is done (about 20 more…"
		if unknown.Detail != want {
			t.Fatalf("%s: nothing kept, detail %q", l, unknown.Detail)
		}
	}
	other := fixture(t, "claude-2.1.312-trust-162.txt")
	scoped := strings.Replace(strings.Replace(text, " ❯ Deny", "   Deny", 1), "   Deliver this message to Claude",
		"   Deliver this message to Claude\n ❯ Always deliver in this session", 1)
	if d := WithHeld(Dialog(scoped, "", i18n.En), sent, i18n.En); d == nil || d.Held == nil || d.Options == nil || len(d.Options) != 0 {
		t.Fatalf("no keys, yet choices (or options null, which the iPhone cannot read): %+v", d)
	}
	d := WithHeld(Dialog(text, "", i18n.En), sent, i18n.En)
	for _, bad := range []struct {
		option, text string
		keys         []string
	}{{"", "yes", nil}, {"", "", []string{"enter"}}, {"3", "", nil}, {"", "", nil}, {d.Held.Deliver, "", []string{"enter"}}} {
		if HeldAnswer(d, bad.option, bad.text, bad.keys) == nil {
			t.Errorf("answer %+v taken", bad)
		}
	}
	if HeldAnswer(d, d.Held.Deliver, "", nil) != nil || HeldAnswer(d, d.Held.Deny, "", nil) != nil || HeldAnswer(Dialog(other, "", i18n.En), "", "x", nil) != nil {
		t.Error("a deliver, a deny, or another dialog's answer refused")
	}
	if a, b := Dialog(other, "", i18n.En), WithHeld(Dialog(other, "", i18n.En), sent, i18n.En); b.Held != nil || b.Question != a.Question || b.Detail != a.Detail {
		t.Fatalf("another dialog changed: %+v", b)
	}
}
