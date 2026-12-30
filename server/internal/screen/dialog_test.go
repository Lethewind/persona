package screen

import (
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const askScreen = ` Ran 1 shell command
────────────────────────────────────────────────
 ☐ 发布方式

 │第一次构建失败：镜像里缺一个依赖，补上以后
 │编译通过，修复也已推送（a1b2c3d）。

❯ 1. 取消这次发布 (Recommended)
     用修复后的 commit 重新发一次，
     旧的那次先撤掉。
  2. 先不取消
     我停在这里，什么都不动。
  3. Type something.
────────────────────────────────────────────────
  4. Chat about this

 Enter to select · ↑/↓ to navigate · Esc to cancel`

func TestParseAskUserQuestion(t *testing.T) {
	d := ParseDialog(askScreen)
	if d == nil {
		t.Fatal("no dialog")
	}
	if d.Header != "发布方式" || d.Question != "第一次构建失败：镜像里缺一个依赖，补上以后编译通过，修复也已推送（a1b2c3d）。" {
		t.Fatalf("header %q question %q", d.Header, d.Question)
	}
	keys := []string{}
	for _, o := range d.Options {
		keys = append(keys, o.Key)
	}
	if !slices.Equal(keys, []string{"1", "2", "3", "4"}) || d.Options[0].Label != "取消这次发布 (Recommended)" {
		t.Fatalf("options %+v", d.Options)
	}
	if d.Options[0].Detail != "用修复后的 commit 重新发一次，旧的那次先撤掉。" || d.Options[1].Detail != "我停在这里，什么都不动。" {
		t.Fatalf("details %q / %q", d.Options[0].Detail, d.Options[1].Detail)
	}
	if d.Options[2].Kind != KindTypeSomething || d.Options[2].Detail != "" || d.Options[3].Kind != KindChat {
		t.Fatalf("kinds %+v", d.Options)
	}
	if !slices.Equal(d.Options[1].Keys, []string{"2"}) || len(d.Rev) != 12 {
		t.Fatalf("keys %v rev %q", d.Options[1].Keys, d.Rev)
	}
}

const permissionScreen = `────────────────────────────────────────────────
 Bash command

   git push origin main
   Push the release commit

 Do you want to proceed?
 ❯ 1. Yes
   2. Yes, and don't ask again for git push commands in /code/app
   3. No, and tell Claude what to do differently (esc)`

func TestParsePermissionPrompt(t *testing.T) {
	d := ParseDialog(permissionScreen)
	if d == nil || d.Header != "" || d.Question != "Do you want to proceed?" || !strings.Contains(d.Detail, "git push origin main") {
		t.Fatalf("%+v", d)
	}
	if len(d.Options) != 3 || d.Options[0].Detail != "" {
		t.Fatalf("%+v", d.Options)
	}
}

// The revision follows what is asked, not where the cursor is or what moves around it.
func TestRevision(t *testing.T) {
	a := ParseDialog(permissionScreen)
	moved := strings.Replace(strings.Replace(permissionScreen, " ❯ 1. Yes", "   1. Yes", 1), "   2. Yes,", " ❯ 2. Yes,", 1)
	if b := ParseDialog("✻ Working… (3s)\n" + moved); b.Rev != a.Rev {
		t.Fatal("cursor or spinner changed the revision")
	}
	other := strings.Replace(permissionScreen, "git push origin main", "git push --force origin main", 1)
	if ParseDialog(other).Rev == a.Rev {
		t.Fatal("another command, same revision")
	}
}

func TestParseFixtures(t *testing.T) {
	trust := ParseDialog(Plain(fixture(t, "claude-2.1.312-trust-162.txt")))
	if trust == nil || len(trust.Options) != 2 || trust.Options[0].Label != "No, exit" || trust.Options[1].Label != "Yes, I trust this folder" {
		t.Fatalf("trust %+v", trust)
	}
	if !strings.HasPrefix(trust.Question, "Quick safety check: Is this a project you created or one you trust?") {
		t.Fatalf("trust question %q", trust.Question)
	}
	if !slices.Equal(trust.Options[0].Keys, []string{"enter"}) || !slices.Equal(trust.Options[1].Keys, []string{"down", "enter"}) {
		t.Fatalf("trust keys %v %v", trust.Options[0].Keys, trust.Options[1].Keys)
	}
	picker := ParseDialog(fixture(t, "claude-2.1.312-model-picker-162.txt"))
	if picker == nil || len(picker.Options) != 6 || !strings.HasPrefix(picker.Options[3].Label, "Sonnet") {
		t.Fatalf("picker %+v", picker)
	}
	rewind := ParseDialog(fixture(t, "claude-rewind-2.1.304-confirm-apple-restore-120.txt"))
	if rewind == nil || len(rewind.Options) != 4 || rewind.Options[3].Label != "Never mind" {
		t.Fatalf("rewind %+v", rewind)
	}
	for _, name := range []string{"claude-2.1.312-empty-162.txt", "claude-2.1.312-typed-162.txt"} {
		if d := ParseDialog(fixture(t, name)); d != nil {
			t.Fatalf("%s: %+v", name, d)
		}
	}
	if ParseDialog("> hello\n  some output") != nil {
		t.Fatal("no options, no dialog")
	}
}

// Claude Code 2.1.316's AskUserQuestion with multiSelect, and with several questions (recorded in herdr at 100 and 56
// columns, the text replaced by placeholders): check boxes are state, not label; the free-text field keeps its
// label with the typed text beside it; the Submit / Next row, the tab bar and the review tab are read; and none of
// what changes while answering (boxes, cursor, typed text, answered tabs) changes the revision.
func TestParseMultiSelect(t *testing.T) {
	parse := func(name string) *Dialog {
		t.Helper()
		d := ParseDialog(fixture(t, "claude-2.1.316-"+name+".txt"))
		if d == nil {
			t.Fatalf("%s: no dialog", name)
		}
		return d
	}
	checked := func(d *Dialog) []string {
		var keys []string
		for _, o := range d.Options {
			if o.Checked {
				keys = append(keys, o.Key)
			}
		}
		return keys
	}
	fresh := parse("multiselect-100")
	if !fresh.Multi || fresh.Submit != "Submit" || fresh.Header != "示例修复" || fresh.Question != "示例清单里哪些现在就做？" || fresh.Steps != nil {
		t.Fatalf("fresh %+v", fresh)
	}
	if len(fresh.Options) != 6 || fresh.Options[0].Label != "甲 低风险（推荐）" || fresh.Options[0].Detail != "示例说明一：只改服务端的推送频率，界面不变。" {
		t.Fatalf("options %+v", fresh.Options)
	}
	if o := fresh.Options[4]; o.Kind != KindTypeSomething || o.Label != "Type something" || o.Text != "" || o.Checked {
		t.Fatalf("free text %+v", o)
	}
	if o := fresh.Options[5]; o.Kind != KindChat || fresh.Cursor != "1" || len(checked(fresh)) != 0 {
		t.Fatalf("chat %+v, cursor %q, checked %v", o, fresh.Cursor, checked(fresh))
	}

	typed := parse("multiselect-typed-100")
	if !slices.Equal(checked(typed), []string{"1", "3", "5"}) || typed.Cursor != "5" {
		t.Fatalf("typed: checked %v cursor %q", checked(typed), typed.Cursor)
	}
	if o := typed.Options[4]; o.Kind != KindTypeSomething || o.Label != "Type something" || o.Text != "示例自由回答" {
		t.Fatalf("typed field %+v", o)
	}
	onSubmit := parse("multiselect-on-submit-100")
	if onSubmit.Cursor != CursorSubmit || !slices.Equal(checked(onSubmit), []string{"1", "3"}) {
		t.Fatalf("on submit: cursor %q checked %v", onSubmit.Cursor, checked(onSubmit))
	}
	if typed.Rev != fresh.Rev || onSubmit.Rev != fresh.Rev {
		t.Fatalf("answering moved the revision: %s %s %s", fresh.Rev, typed.Rev, onSubmit.Rev)
	}
	narrow := parse("multiselect-checked-56")
	if !narrow.Multi || !slices.Equal(checked(narrow), []string{"1", "3"}) || narrow.Cursor != "1" || narrow.Options[4].Kind != KindTypeSomething {
		t.Fatalf("56 columns %+v", narrow)
	}

	review := parse("multiselect-review-100")
	if !review.Review || review.Incomplete || review.Question != "Ready to submit your answers?" || len(review.Options) != 2 ||
		review.Options[0].Label != "Submit answers" || !strings.Contains(review.Detail, "→ 甲 低风险（推荐）, 丙 中等风险, 新的回答") {
		t.Fatalf("review %+v", review)
	}

	single := parse("questions-single-100")
	want := []Step{{Label: "环境", Done: false}, {Label: "平台", Done: false}, {Label: "通知", Done: false}}
	if single.Multi || single.Header != "" || !slices.Equal(single.Steps, want) || single.Question != "示例一：先发哪个环境？" {
		t.Fatalf("questions, single %+v", single)
	}
	if o := single.Options[2]; o.Kind != KindTypeSomething || len(single.Options) != 4 {
		t.Fatalf("questions, single: %+v", single.Options)
	}
	next := parse("questions-multi-next-100")
	if !next.Multi || next.Submit != "Next" || !slices.Equal(next.Steps, []Step{{Label: "环境", Done: true}, {Label: "平台", Done: true}, {Label: "通知", Done: false}}) ||
		!slices.Equal(checked(next), []string{"1", "3"}) || next.Cursor != "1" {
		t.Fatalf("questions, next %+v", next)
	}
	last := parse("questions-multi-last-100")
	if last.Submit != "Submit" || last.Cursor != CursorSubmit || !slices.Equal(checked(last), []string{"2"}) {
		t.Fatalf("questions, last %+v", last)
	}
	picked := parse("questions-picked-100")
	if picked.Options[0].Label != "预览" || !picked.Options[0].Checked || picked.Rev != single.Rev {
		t.Fatalf("questions, picked %+v (rev %s, unanswered %s)", picked.Options[0], picked.Rev, single.Rev)
	}
	incomplete := parse("questions-review-incomplete-100")
	if !incomplete.Review || !incomplete.Incomplete || !strings.Contains(incomplete.Detail, "● 示例二：哪些平台要一起发？") {
		t.Fatalf("questions, incomplete review %+v", incomplete)
	}
	if done := parse("questions-review-100"); !done.Review || done.Incomplete {
		t.Fatalf("questions, review %+v", done)
	}

	one := parse("single-100")
	oneTyped := parse("single-typed-100")
	if one.Header != "环境" || one.Multi || oneTyped.Options[2].Text != "示例文字" || oneTyped.Options[2].Label != "Type something." || oneTyped.Rev != one.Rev {
		t.Fatalf("single %+v / typed %+v", one, oneTyped.Options[2])
	}
}

// Claude Code 2.1.316's permission prompt for a dangerous rm in auto mode (a real capture; the command is a
// placeholder): a boxed warning, then a countdown to blocking the request by itself. The countdown moved the
// revision every second, so every answer was refused as a changed prompt (#564). Now the warning and the deadline
// are told apart from the question and stay out of the revision.
func TestParseDangerousCommandPrompt(t *testing.T) {
	d := ParseDialog(fixture(t, "claude-2.1.316-danger-rm-120.txt"))
	later := ParseDialog(fixture(t, "claude-2.1.316-danger-rm-later-120.txt"))
	if d == nil || later == nil {
		t.Fatal("no dialog")
	}
	if d.Question != "Do you want to proceed?" ||
		d.Detail != "Bash command\nDelete all files directly inside the lab scratch directory\nrm -f $LAB_SCRATCH/*" ||
		!strings.HasPrefix(d.Warning, "Dangerous rm operation on possibly-empty variable path: $LAB_SCRATCH/*") ||
		d.Deadline != "Claude Code will automatically block this request in 1:46, to avoid holding up an unattended session" {
		t.Fatalf("dialog: question %q\ndetail %q\nwarning %q\ndeadline %q", d.Question, d.Detail, d.Warning, d.Deadline)
	}
	if len(d.Options) != 2 || d.Options[0].Key != "1" || d.Options[0].Label != "Yes" || d.Options[1].Key != "2" || d.Options[1].Label != "No" {
		t.Fatalf("options %+v", d.Options)
	}
	if later.Deadline == d.Deadline || later.Rev != d.Rev {
		t.Fatalf("three seconds later: deadline %q, rev %s → %s", later.Deadline, d.Rev, later.Rev)
	}
	// Blocked when the countdown ran out: no dialog left, the card goes.
	if after := ParseDialog(fixture(t, "claude-2.1.316-danger-rm-blocked-120.txt")); after != nil {
		t.Fatalf("a dialog after the request was blocked: %+v", after)
	}
	// The same prompt without the clock (another mode): the same card.
	noClock := strings.Replace(fixture(t, "claude-2.1.316-danger-rm-120.txt"),
		" ⚠ Claude Code will automatically block this request in 1:46, to avoid holding up an unattended session\n", "", 1)
	if nd := ParseDialog(noClock); nd == nil || nd.Rev != d.Rev || nd.Deadline != "" {
		t.Fatalf("without the countdown: %+v", nd)
	}
	// A different command is a different card.
	other := strings.ReplaceAll(fixture(t, "claude-2.1.316-danger-rm-120.txt"), "$LAB_SCRATCH/*", "$OTHER/*")
	if od := ParseDialog(other); od == nil || od.Rev == d.Rev {
		t.Fatalf("another command, same rev: %+v", od)
	}
}

const borderlessBashScreen = `────────────────────────────────────────────────
 Bash command
   │ target=$WORKSPACE/example.tmp
   │ rm -- "$target"
 Clean the temporary
 workspace files

 │ Dangerous rm operation on statically-unresolvable target: $target
 │ Review the target before proceeding.

 Do you want to proceed?
 ❯ 1. Yes
   2. No`

func TestParseBorderlessCommandPrompt(t *testing.T) {
	const bashCommand = "target=$WORKSPACE/example.tmp\nrm -- \"$target\""
	const warning = "Dangerous rm operation on statically-unresolvable target: $target Review the target before proceeding."
	const powershellScreen = `────────────────────────────────────────────────
 PowerShell command

   │ $target = './example'
   │ Get-ChildItem -Path $target
 List the example files
 Do you want to proceed?
 ❯ 1. Yes
   2. No`
	withoutDescription := strings.Replace(borderlessBashScreen, " Clean the temporary\n workspace files\n", "", 1)
	for _, tc := range []struct {
		name, text, command, description, warning, risk string
	}{
		{"Bash", borderlessBashScreen, bashCommand, "Clean the temporary workspace files", warning, RiskDelete},
		{"Bash with an ASCII warning and no description", strings.ReplaceAll(withoutDescription, "\n │ ", "\n | "), bashCommand, "", warning, RiskDelete},
		{"PowerShell without a warning", powershellScreen, "$target = './example'\nGet-ChildItem -Path $target", "List the example files", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := ParseDialog(tc.text)
			if d == nil {
				t.Fatal("no dialog")
			}
			if d.Command != tc.command || d.Description != tc.description || d.Warning != tc.warning || d.Risk != tc.risk {
				t.Errorf("command %q, description %q, warning %q, risk %q", d.Command, d.Description, d.Warning, d.Risk)
			}
			if d.Question != "Do you want to proceed?" || len(d.Options) != 2 || d.Options[0].Label != "Yes" || d.Options[1].Label != "No" {
				t.Errorf("question %q, options %+v", d.Question, d.Options)
			}
			if !strings.Contains(d.Detail, tc.command) {
				t.Errorf("detail omits the command: %q", d.Detail)
			}
		})
	}
}

// A shell command's real line breaks and quoted spaces are part of its identity: squashing all
// whitespace let an old approval card answer another command (P1-2 of the ma-review on #50833).
func TestCommandRevKeepsLinesAndQuotedSpaces(t *testing.T) {
	// The revision itself distinguishes a two-line command from one line with two arguments.
	if got, want := commandRev("echo a\necho b"), "echo a\necho b"; got != want {
		t.Fatalf("commandRev(newline) = %q, want %q", got, want)
	}
	if commandRev("echo a\necho b") == commandRev("echo a echo b") {
		t.Fatalf("two commands share a revision: %q vs %q",
			commandRev("echo a\necho b"), commandRev("echo a echo b"))
	}
	// Whitespace inside quotes is data, not a token separator, and spaces before quotes/escapes stay intact.
	if got, want := commandRev(`echo "a  b"`), `echo "a  b"`; got != want {
		t.Fatalf("commandRev(quoted) = %q, want %q", got, want)
	}
	if commandRev(`echo "a  b"`) == commandRev(`echo "a b"`) {
		t.Fatalf("quoted spaces collapsed: %q vs %q",
			commandRev(`echo "a  b"`), commandRev(`echo "a b"`))
	}
	if commandRev(`echo "a" "b"`) == commandRev(`echo "a""b"`) {
		t.Fatalf("space between quoted args lost: %q vs %q",
			commandRev(`echo "a" "b"`), commandRev(`echo "a""b"`))
	}
	if commandRev(`echo "a\"  b"`) == commandRev(`echo "a\" b"`) {
		t.Fatalf("escaped quote closed double quotes early: %q vs %q",
			commandRev(`echo "a\"  b"`), commandRev(`echo "a\" b"`))
	}
	if got, want := commandRev(`echo 'a\' 'b'`), `echo 'a\' 'b'`; got != want {
		t.Fatalf("commandRev(single-quoted backslash) = %q, want %q", got, want)
	}
	if commandRev(`echo \a`) == commandRev(`echo\a`) {
		t.Fatalf("space before backslash lost: %q vs %q",
			commandRev(`echo \a`), commandRev(`echo\a`))
	}
	// Unquoted runs are still one separator, as the pane's wrap reconstruction joins them.
	if got := commandRev("echo   a\tb"); got != "echo a b" {
		t.Fatalf("unquoted whitespace not collapsed: %q", got)
	}

	// Through a parsed dialog the same differences move Rev, while the warning/question stay fixed.
	screen := func(cmd string) string {
		var b strings.Builder
		b.WriteString("────────────────────────────────────────────────\n Bash command\n\n")
		for _, row := range strings.Split(cmd, "\n") {
			b.WriteString("   │ ")
			b.WriteString(row)
			b.WriteByte('\n')
		}
		b.WriteString(" Print the result\n Do you want to proceed?\n ❯ 1. Yes\n   2. No")
		return b.String()
	}
	parseRev := func(cmd string) string {
		t.Helper()
		d := ParseDialog(screen(cmd))
		if d == nil || d.Command != cmd {
			t.Fatalf("command %q did not parse: %+v", cmd, d)
		}
		return d.Rev
	}
	multiLine := parseRev("echo a\necho b")
	singleLine := parseRev("echo a echo b")
	if multiLine == singleLine {
		t.Fatalf("two-line and one-line commands share Rev %q", multiLine)
	}
	quotedWide := parseRev(`echo "a  b"`)
	quotedNarrow := parseRev(`echo "a b"`)
	if quotedWide == quotedNarrow {
		t.Fatalf("quoted double vs single space share Rev %q", quotedWide)
	}
}

func TestBorderlessCommandRevision(t *testing.T) {
	first := ParseDialog(borderlessBashScreen)
	changedCommand := ParseDialog(strings.Replace(borderlessBashScreen, "example.tmp", "another.tmp", 1))
	changedWarning := ParseDialog(strings.Replace(borderlessBashScreen, "Review the target", "Check the target", 1))
	if first == nil || changedCommand == nil || changedWarning == nil {
		t.Fatal("no dialog")
	}
	if first.Rev == changedCommand.Rev {
		t.Errorf("different commands share revision %q", first.Rev)
	}
	if first.Rev != changedWarning.Rev {
		t.Errorf("changing the warning changed the revision from %q to %q", first.Rev, changedWarning.Rev)
	}
}

// Claude Code 2.1.322's safety check on a command its parser cannot read (real captures in a private pty, the command
// a placeholder), at 120, 100, 57 and 40 columns and a few seconds apart. 2.1.322 draws a │ before each of the
// command's rows, as before the warning under it, so the command was read as part of the warning: no client showed
// it, and it was not in Rev. On a narrow pane the countdown wraps ("… block this request in" / "1:53, to avoid …"),
// and its seconds went into Rev: every answer was refused as a changed dialog (#5265).
func TestParseShellSafetyCheck(t *testing.T) {
	const cmd = `cd ./dist && F=(${(f)"$(grep -oE '(src|href)="\./assets/[^"]+\.js"' index.html | sed -E 's/.*="\.\///; s/"$//' | sort -u)"}); echo "${#F[@]} files"; for k in alpha_name beta_name gamma_name delta_name epsilon_name; do echo "$k: $(cat "${F[@]}" | grep -o "$k" | wc -l | xargs)"; done`
	names := []string{"120", "later-120", "100", "57", "later-57", "40"}
	var rev string
	seconds := map[string]int{}
	for _, name := range names {
		screen := fixture(t, "claude-2.1.322-danger-shell-"+name+".txt")
		d := ParseDialog(screen)
		if d == nil {
			t.Fatalf("%s: no dialog", name)
		}
		if d.Question != "Do you want to proceed?" || d.Command != cmd || d.Description != "Count the example names in first-screen chunks" ||
			d.Warning != "Dangerous rm operation not ruled out — the shell may read this command differently than it was parsed" ||
			d.Risk != RiskDelete || d.DeadlineAction != DeadlineDeny ||
			!regexp.MustCompile(`^Claude Code will automatically block this request in 1:\d\d, to avoid holding up an unattended session$`).MatchString(d.Deadline) {
			t.Fatalf("%s: question %q\ncommand %q\ndescription %q\nwarning %q\nrisk %q\ndeadline %q (%s)", name, d.Question, d.Command,
				d.Description, d.Warning, d.Risk, d.Deadline, d.DeadlineAction)
		}
		// Older clients show Detail: the command is in it again, the countdown is not.
		if !strings.HasPrefix(d.Detail, "Bash command\nCount the example names in") || !strings.Contains(squash(d.Detail), squash(cmd)) ||
			strings.Contains(d.Detail, "unattended") {
			t.Fatalf("%s: detail %q", name, d.Detail)
		}
		if len(d.Options) != 2 || d.Options[0].Label != "Yes" || d.Options[1].Label != "No" || !slices.Equal(d.Options[0].Keys, []string{"1"}) {
			t.Fatalf("%s: options %+v", name, d.Options)
		}
		seconds[name] = d.DeadlineIn
		// The same dialog as the clock runs and at every width.
		if rev == "" {
			rev = d.Rev
		} else if d.Rev != rev {
			t.Errorf("%s: rev %s, at 120 columns %s", name, d.Rev, rev)
		}
	}
	if s := seconds["120"]; s < 100 || s > 120 || seconds["later-120"] >= s || seconds["later-57"] >= seconds["57"] {
		t.Errorf("seconds left %v", seconds)
	}
	narrow := fixture(t, "claude-2.1.322-danger-shell-57.txt")
	// Another command, or another question, is another dialog.
	at := strings.LastIndex(narrow, "epsilon_name") // the box's, not the conversation's above it
	if d := ParseDialog(narrow[:at] + "omega_name" + narrow[at+len("epsilon_name"):]); d == nil || d.Rev == rev || !strings.Contains(d.Command, "omega_name") {
		t.Errorf("another command: %+v", d)
	}
	if d := ParseDialog(strings.Replace(narrow, "Do you want to proceed?", "Do you want to run it?", 1)); d == nil || d.Rev == rev {
		t.Errorf("another question: %+v", d)
	}
	// The countdown gone (another mode), or the warning reworded: the same command asked about.
	noClock := strings.Replace(narrow, " ⚠ Claude Code will automatically block this request in\n 1:53, to avoid holding up an unattended session\n", "", 1)
	if d := ParseDialog(noClock); noClock == narrow || d == nil || d.Rev != rev || d.Deadline != "" || d.DeadlineAction != "" {
		t.Errorf("without the countdown: %+v", d)
	}
	// The countdown over three rows (40 columns) reads the same, and a row after it is no part of it.
	d := ParseDialog(fixture(t, "claude-2.1.322-danger-shell-40.txt"))
	if d.DeadlineIn != 114 {
		t.Errorf("40 columns: %d s left, want 114", d.DeadlineIn)
	}
}

// The countdown's rows: one, or wrapped onto several, ending with its sentence; anything else is not one.
func TestDeadlineRows(t *testing.T) {
	for _, c := range []struct {
		rows []string
		n    int
		in   int
		act  string
	}{
		{[]string{"⚠ Claude Code will automatically block this request in 1:58, to avoid holding up an unattended session", "", "Do you want to proceed?"}, 1, 118, DeadlineDeny},
		{[]string{"⚠ Claude Code will automatically block this request in 1:58, to avoid holding up an unattended", "session", "", ""}, 2, 118, DeadlineDeny},
		{[]string{"⚠ Claude Code will automatically block", "this request in 1:54, to avoid", "holding up an unattended session", "Do you want to proceed?"}, 3, 114, DeadlineDeny},
		{[]string{"⚠ Claude Code will automatically deny this request in 0:42, to avoid holding up an unattended session", "Another row"}, 1, 42, DeadlineDeny},
		{[]string{"Claude Code will automatically approve this in 10:05"}, 1, 605, DeadlineAllow},
		{[]string{"⚠ Something else entirely", "on two rows"}, 0, 0, ""},
		{[]string{"⚠ Claude Code will automatically block this request in", "Do you want to proceed? 1:00"}, 0, 0, ""},
	} {
		text, n := deadlineRows(c.rows)
		if n != c.n || n > 0 && (deadlineSeconds(text) != c.in || deadlineAction(text) != c.act || strings.HasPrefix(text, "⚠")) {
			t.Errorf("%q: %d rows %q (%d s, %s), want %d rows, %d s, %s", c.rows, n, text, deadlineSeconds(text), deadlineAction(text), c.n, c.in, c.act)
		}
	}
}

// withoutCountdown is a screen with Claude Code's countdown rows taken out (the same prompt outside auto mode).
func withoutCountdown(t *testing.T, text string) string {
	t.Helper()
	var kept []string
	for _, row := range strings.Split(text, "\n") {
		if !strings.Contains(row, "will automatically") && strings.TrimSpace(row) != "up an unattended session" {
			kept = append(kept, row)
		}
	}
	if out := strings.Join(kept, "\n"); out != text {
		return out
	}
	t.Fatal("no countdown to take out")
	return ""
}

// Claude Code 2.1.337's safety check on a command taller than the dialog read (real screens, the command a
// placeholder): the read starts inside the command's box, under the prompt's title and the box's opening rule; on a
// 24-row pane at 80 columns a notice follows the box and the countdown wraps. The box's closing rule was taken for an
// opening one, so the command's rows in view were read as the warning, which is not in Rev, and every row under the
// rule as a command row: the countdown's seconds moved Rev and every answer was refused, while another command ending
// in the same rows' place had the same Rev without a countdown (#23309).
func TestParseCutCommandPrompt(t *testing.T) {
	const warning = "Claude Code can't be sure it read this command the way the shell will, so it can't rule out a dangerous removal. Read the command, and don't go ahead if you can't tell what it does."
	const notice = "This shell -c script runs rm and could not be checked"
	deadline := regexp.MustCompile(`^Claude Code will automatically block this request in \d:\d\d, to avoid holding up an unattended session$`)
	for _, c := range []struct {
		name, later, warning, notice string
		in, laterIn                  int
	}{
		{"claude-2.1.337-danger-cut-127.txt", "claude-2.1.337-danger-cut-later-127.txt", warning, "", 118, 77},
		{"claude-2.1.337-danger-cut-80.txt", "claude-2.1.337-danger-cut-later-80.txt", "", notice, 120, 107},
	} {
		t.Run(c.name, func(t *testing.T) {
			text := fixture(t, c.name)
			d, later := ParseDialog(text), ParseDialog(fixture(t, c.later))
			if d == nil || later == nil {
				t.Fatal("no dialog")
			}
			if d.Question != "Do you want to proceed?" || d.Warning != c.warning || d.Command != "" || !d.CommandCut || d.DeadlineAction != DeadlineDeny ||
				d.DeadlineIn != c.in || later.DeadlineIn != c.laterIn || !deadline.MatchString(d.Deadline) {
				t.Fatalf("question %q\nwarning %q\ncommand %q\ndeadline %q (%s, %d s; later %d s)", d.Question, d.Warning, d.Command,
					d.Deadline, d.DeadlineAction, d.DeadlineIn, later.DeadlineIn)
			}
			// What is asked: the command's rows in view (and a notice under its box), never the countdown. No Command:
			// without the prompt's title the box may be another one (a diff), and only its end is in view.
			if !strings.Contains(d.Detail, "mkdir -p ./out && node snap.mjs") || !strings.Contains(d.Detail, "echo done") ||
				strings.Contains(d.Detail, "unattended") || !strings.Contains(d.Detail, c.notice) {
				t.Fatalf("detail %q", d.Detail)
			}
			if len(d.Options) != 2 || d.Options[0].Label != "Yes" || d.Options[1].Label != "No" || !slices.Equal(d.Options[0].Keys, []string{"1"}) {
				t.Fatalf("options %+v", d.Options)
			}
			if later.Rev != d.Rev {
				t.Errorf("the clock moved the revision: %s → %s", d.Rev, later.Rev)
			}
			noClock := withoutCountdown(t, text)
			if nd := ParseDialog(noClock); nd == nil || nd.Rev != d.Rev || nd.Deadline != "" {
				t.Errorf("without the countdown: %+v", nd)
			}
			// Still refused, with the countdown and without it: another command row in view (the first, a middle, the
			// last), another question, another option, one more option.
			for _, screen := range []string{text, noClock} {
				base := ParseDialog(screen).Rev
				for what, other := range map[string]string{
					"the first command row": strings.Replace(screen, strings.SplitN(screen, "\n", 2)[0], " │ echo another", 1),
					"a command row":         strings.Replace(screen, `"SNAP: "`, `"SHOT: "`, 1),
					"the last command row":  strings.Replace(screen, " │ echo done", " │ echo finished", 1),
					"the question":          strings.Replace(screen, "Do you want to proceed?", "Do you want to run it?", 1),
					"an option":             strings.Replace(screen, "   2. No", "   2. No, and tell Claude what to do differently", 1),
					"one more option":       strings.Replace(screen, "   2. No", "   2. Yes, and don't ask again\n   3. No", 1),
				} {
					if o := ParseDialog(other); other == screen || o == nil || o.Rev == base {
						t.Errorf("%s changed, same revision %s (countdown shown: %v)", what, base, screen == text)
					}
				}
			}
		})
	}
}

// #23309's prompt on a pane tall enough to show it whole (68 rows, the prompt 62): its command's first 18 rows are in
// view, above the bottom 40 rows a dialog used to be read from. DialogRead reads it from its top rule, a whole prompt:
// its command from the first row, all of it in Rev, so a command that starts otherwise is refused (#23323). Its bottom
// 40 rows alone are what a card made from the old read holds: the cut prompt of TestParseCutCommandPrompt, whose
// revision is another one, so neither read's card is ever taken for the other's. A pane that does not show the
// prompt's top rule, or shows the conversation between it and the bottom rows, keeps the bottom rows.
func TestDialogReadTakesATallPromptWhole(t *testing.T) {
	pane := fixture(t, "claude-2.1.337-danger-tall-120.txt")
	rows := strings.Split(strings.TrimSuffix(pane, "\n"), "\n")
	bottom := strings.Join(rows[len(rows)-DialogLines:], "\n") + "\n"
	read, whole := DialogRead(pane)
	if !whole || !strings.HasPrefix(read, strings.Repeat("─", 120)+"\n Bash command\n") || !strings.HasSuffix(pane, read) {
		t.Fatalf("read from %q", strings.SplitN(read, "\n", 2)[0])
	}
	d := ParseDialog(read)
	if d == nil {
		t.Fatal("no dialog")
	}
	if d.CommandCut || !strings.HasPrefix(d.Command, "cd ./site && python3 - <<'EOF'") || !strings.HasSuffix(d.Command, "echo done") ||
		d.Description != "Rebuild the page and snap one PNG per section" || d.Question != "Do you want to proceed?" ||
		d.DeadlineAction != DeadlineDeny || d.DeadlineIn != 118 || len(d.Options) != 2 || d.Options[1].Label != "No" {
		t.Fatalf("cut %v\ncommand %q\ndescription %q\nquestion %q\ndeadline %q (%s, %d s)\noptions %+v", d.CommandCut, d.Command,
			d.Description, d.Question, d.Deadline, d.DeadlineAction, d.DeadlineIn, d.Options)
	}
	if all := read + d.Detail; strings.Contains(all, "one screenshot per section") || strings.Contains(all, "+35 lines") {
		t.Fatalf("the conversation above the prompt read as part of it:\n%s", all)
	}
	for what, other := range map[string]string{
		"the first command row":                  strings.Replace(pane, " │ cd ./site && python3 - <<'EOF'", " │ cd ./other && python3 - <<'EOF'", 1),
		"a command row above the bottom 40":      strings.Replace(pane, "--bar-height: 44px", "--bar-height: 0px", 1),
		"a command row in the bottom 40":         strings.Replace(pane, `"SNAP: "`, `"SHOT: "`, 1),
		"the description":                        strings.Replace(pane, " Rebuild the page and snap one PNG per section\n╌", " Rebuild the page\n╌", 1),
		"one more command row above the bottom":  strings.Replace(pane, " │ import json\n", " │ import json\n │ import os\n", 1),
		"one command row fewer above the bottom": strings.Replace(pane, " │ import json\n", "", 1),
	} {
		if r, whole := DialogRead(other); other == pane || !whole || ParseDialog(r) == nil || ParseDialog(r).Rev == d.Rev {
			t.Errorf("%s changed, same revision %s (read whole: %v)", what, d.Rev, whole)
		}
	}
	if r, _ := DialogRead(strings.Replace(pane, " in 1:58,", " in 1:17,", 1)); ParseDialog(r) == nil || ParseDialog(r).Rev != d.Rev {
		t.Errorf("the clock moved the revision: %+v", ParseDialog(r))
	}
	if old := ParseDialog(bottom); old == nil || !old.CommandCut || old.Rev == d.Rev {
		t.Errorf("the bottom %d rows alone: %+v", DialogLines, old)
	}
	// The pane cuts the prompt (its top rows are above the pane), or shows the conversation between its rule and the
	// bottom rows: the bottom rows, as before.
	for what, other := range map[string]string{
		"the prompt's top above the pane": strings.Join(rows[12:], "\n") + "\n",
		"the conversation in between":     strings.Replace(pane, " │ data = json.loads", "⏺ data = json.loads", 1),
	} {
		if got, whole := DialogRead(other); whole || !strings.HasSuffix(other, got) || strings.Count(got, "\n") != DialogLines {
			t.Errorf("%s: read %d rows from %q", what, strings.Count(got, "\n"), strings.SplitN(got, "\n", 2)[0])
		}
	}
	// A pane of the bottom rows or fewer is read as it is.
	for _, short := range []string{bottom, fixture(t, "claude-2.1.322-danger-shell-120.txt")} {
		if got, whole := DialogRead(short); whole || got != short {
			t.Errorf("a pane of %d rows read as %q", strings.Count(short, "\n"), got)
		}
	}
}

// DialogRead keeps the bottom DialogLines rows of every other pane: every fixture with a dialog, alone and under more
// conversation (a numbered list, a drawn table), reads as its bottom rows read, the same revisions and fields, so no
// row of the conversation is taken for part of a dialog that rows above the old read would let in: one with no rule
// over it (a rewind list, a model picker, a Codex approval) or one cut at the top. The tall prompt is the one that
// reads otherwise (TestDialogReadTakesATallPromptWhole).
func TestDialogReadKeepsTheBottomRowsOfEveryOtherDialog(t *testing.T) {
	answer := "⏺ I read the build script and the two tests that use its output.\n\n" +
		"  The build writes everything under ./dist, and both tests read ./dist/index.html:\n\n" +
		"  1. scripts/build.sh runs the bundler and copies the static files.\n" +
		"  2. tests/page.test.ts opens ./dist/index.html in a headless browser.\n" +
		"  3. tests/size.test.ts checks the size of each first-screen chunk.\n\n" +
		"⏺ Read(scripts/build.sh)\n  ⎿  Read 42 lines\n\n" +
		"⏺ Bash(npm run build)\n  ⎿  > site@1.0.0 build\n     > vite build\n     ✓ 212 modules transformed.\n" +
		"     … +9 lines (ctrl+o to expand)\n\n"
	table := "⏺ The first-screen chunks:\n\n" +
		"  ┌──────────────┬────────┐\n  │ chunk        │ bytes  │\n  ├──────────────┼────────┤\n" +
		"  │ index.js     │ 41,220 │\n  ├──────────────┼────────┤\n  │ vendor.js    │ 88,104 │\n" +
		"  └──────────────┴────────┘\n" + strings.Repeat("  ──────────────────────────\n", 2) + "\n"
	conversations := map[string]string{"nothing": "", "an answer with a list": strings.Repeat(answer, 3),
		"a table": answer + table, "a table right above": answer + answer + table}
	files, err := filepath.Glob(filepath.Join("testdata", "*.txt"))
	if err != nil {
		t.Fatal(err)
	}
	read := 0
	for _, f := range files {
		name := filepath.Base(f)
		if name == "claude-2.1.337-danger-tall-120.txt" {
			continue
		}
		for what, above := range conversations {
			pane := above + fixture(t, name)
			rows := strings.Split(strings.TrimSuffix(pane, "\n"), "\n")
			bottom := strings.Join(rows[max(0, len(rows)-DialogLines):], "\n") + "\n"
			d := ParseDialog(bottom)
			if d == nil {
				continue
			}
			if what == "nothing" {
				read++
			}
			r, whole := DialogRead(pane)
			o := ParseDialog(r)
			if whole || o == nil || o.Rev != d.Rev || o.LegacyRev != d.LegacyRev || o.Question != d.Question || o.Header != d.Header ||
				o.Detail != d.Detail || o.Command != d.Command || o.Description != d.Description || o.Warning != d.Warning ||
				o.Deadline != d.Deadline || o.CommandCut != d.CommandCut || o.Multi != d.Multi || o.Cursor != d.Cursor ||
				!slices.EqualFunc(o.Options, d.Options, func(a, b Option) bool {
					return a.Key == b.Key && a.Label == b.Label && a.Detail == b.Detail && a.Kind == b.Kind
				}) {
				t.Errorf("%s under %s reads otherwise:\nbottom rows %+v\nread %+v", name, what, d, o)
			}
		}
	}
	if read < 40 {
		t.Fatalf("only %d fixtures show a dialog", read)
	}
}

// What moves on a dialog's screen by itself never moves Rev, and each of these is left out by a rule of its own:
//   - Claude Code's countdown read as the countdown (Deadline): not in what is asked (TestParseDangerousCommandPrompt,
//     TestParseShellSafetyCheck, TestParseCutCommandPrompt);
//   - its clock, wherever else a row of it is read (a layout describe does not know): stoppedClocks;
//   - Claude Code's status row above the dialog (its spinner glyph and elapsed time): above the dialog's top rule, not
//     read as part of it.
//
// Only those: the rest of every row is compared as before, so another command, question or option is still refused.
func TestRevIgnoresWhatMovesByItself(t *testing.T) {
	// A cut box whose command rows have no │ (2.1.316 drew none): its closing rule is not told from an opening one, and
	// the countdown is read as a command row. Its clock alone is left out.
	unmarked := func(text string) string { return strings.ReplaceAll(text, "\n │ ", "\n   ") }
	text := strings.TrimPrefix(unmarked("\n"+fixture(t, "claude-2.1.337-danger-cut-127.txt")), "\n")
	d, later := ParseDialog(text), ParseDialog(strings.TrimPrefix(unmarked("\n"+fixture(t, "claude-2.1.337-danger-cut-later-127.txt")), "\n"))
	if d == nil || later == nil || d.Deadline != "" || d.CommandCut || !strings.Contains(d.Detail, "will automatically block") {
		t.Fatalf("the countdown read as a command row: %+v", d)
	}
	if later.Rev != d.Rev {
		t.Errorf("the clock in a command row moved the revision: %s → %s", d.Rev, later.Rev)
	}
	for what, other := range map[string]string{
		"a command row":           strings.Replace(text, `"SNAP: "`, `"SHOT: "`, 1),
		"the countdown's words":   strings.Replace(text, "to avoid holding up", "to avoid keeping", 1),
		"what the countdown does": strings.Replace(text, "automatically block", "automatically allow", 1),
	} {
		if o := ParseDialog(other); other == text || o == nil || o.Rev == d.Rev {
			t.Errorf("%s changed, same revision", what)
		}
	}

	// Claude Code's status row above a whole prompt: another spinner glyph, another elapsed time.
	whole := fixture(t, "claude-2.1.322-danger-shell-120.txt")
	rule := strings.Index(whole, "\n────")
	base := ParseDialog(whole).Rev
	for _, status := range []string{"✻ Cogitating… (12s · esc to interrupt)", "✶ Cogitating… (1m 13s · ↓ 2.1k tokens · esc to interrupt)"} {
		if d := ParseDialog(whole[:rule] + "\n" + status + "\n" + whole[rule:]); d == nil || d.Rev != base {
			t.Errorf("status %q moved the revision: %+v", status, d)
		}
	}
}

// stoppedClocks leaves out the clock of a countdown in what a dialog asks (white space squashed out), and nothing else.
func TestStoppedClocks(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"⚠ClaudeCodewillautomaticallyblockthisrequestin1:58,toavoidholdingupanunattendedsession",
			"⚠ClaudeCodewillautomaticallyblockthisrequestin-:--,toavoidholdingupanunattendedsession"},
		{"Bashcommand\nwillautomaticallydenythisrequestin0:05.\nDoyouwanttoproceed?", "Bashcommand\nwillautomaticallydenythisrequestin-:--.\nDoyouwanttoproceed?"},
		{"WillAutomaticallyApproveThisIn10:00", "WillAutomaticallyApproveThisIn-:--"},
		{"willautomaticallyallowin1:00willautomaticallyacceptin2:00willautomaticallyrejectin3:00",
			"willautomaticallyallowin-:--willautomaticallyacceptin-:--willautomaticallyrejectin-:--"},
		// Not a countdown's clock: compared as it is.
		{"sleep12:30;echodone", "sleep12:30;echodone"},
		{"willautomaticallyremovein1:00", "willautomaticallyremovein1:00"},
		{"willautomaticallyblock;cd./example&&makeeverything;runin12:30", "willautomaticallyblock;cd./example&&makeeverything;runin12:30"},
		{"willautomaticallyblockthisrequestinabout1:58", "willautomaticallyblockthisrequestinabout1:58"},
	} {
		if got := stoppedClocks(c.in); got != c.want {
			t.Errorf("%q: %q, want %q", c.in, got, c.want)
		}
	}
}

// A question whose options have previews (AskUserQuestion's preview field, Claude Code 2.1.303): the options sit
// beside a box showing the focused one's preview, and a number only moves the cursor — enter picks ("Enter to
// select · ↑/↓ to navigate"). Pressing the number alone left the card answered and the question waiting
// (2026-11-04). The box is not part of any label or detail, and the cursor's place does not change the revision.
func TestQuestionWithPreviews(t *testing.T) {
	d := ParseDialog(fixture(t, "claude-2.1.303-questions-preview-198.txt"))
	if d == nil || d.Question != "文案可以吗？" || len(d.Options) != 3 {
		t.Fatalf("preview question: %+v", d)
	}
	for k, want := range []string{"可以", "要改", "不发"} {
		o := d.Options[k]
		if o.Label != want || o.Detail != "" || o.Kind != "" {
			t.Errorf("option %d = %+v, want label %q and no detail", k+1, o, want)
		}
		if n := strconv.Itoa(k + 1); !slices.Equal(o.Keys, []string{n, "enter"}) {
			t.Errorf("option %d keys = %v, want [%s enter]", k+1, o.Keys, n)
		}
	}
	moved := ParseDialog(fixture(t, "claude-2.1.303-questions-preview-cursor-198.txt"))
	if moved == nil || moved.Rev != d.Rev || moved.Cursor != "2" || moved.Options[1].Label != "要改" {
		t.Fatalf("cursor moved: %+v (rev %s, before %s)", moved, moved.Rev, d.Rev)
	}
	// Without previews a number still picks by itself.
	if o := ParseDialog(fixture(t, "claude-2.1.316-questions-single-100.txt")).Options[0]; !slices.Equal(o.Keys, []string{"1"}) {
		t.Errorf("no previews: keys %v", o.Keys)
	}
}

// #2872: the agent's own answer above a dialog is often a numbered list ("I'll do three things: 1. … 2. …"). Those
// numbers are the conversation's words, not the dialog's options: the options start under the rule that opens the
// dialog (dialogTop), and the dialog is the last thing on screen. Read as options they made the auto mode notice a
// choice, so NoticeOnly said no and dismiss_notice refused to close it (#2612, #2553).
func TestNumberedListItemInTheAnswerIsNotAnOption(t *testing.T) {
	const answer = "⏺ I'll do three things:\n  1. Fix the race in the watcher\n  2. Add a regression test\n  3. Push the branch"
	notice := strings.Replace(fixture(t, "claude-2.1.309-auto-mode-notice-120.txt"), "⏺ All 48 tests pass.", answer, 1)
	if !strings.Contains(notice, "Fix the race in the watcher") {
		t.Fatal("the committed notice no longer holds the answer this test swaps")
	}
	if d := ParseDialog(notice); d != nil {
		t.Fatalf("the answer's numbered list read as the notice's options: %q %+v", d.Question, d.Options)
	}
	if !NoticeOnly(notice) {
		t.Error("the notice under a numbered answer is no longer a notice")
	}
	if got := DialogHead(notice); got != "We're changing auto mode to no longer charge for classifier requests in Claude Code." {
		t.Errorf("the notice's first line: %q", got)
	}

	// A finished turn ends the conversation: the list is not a dialog either, whatever is (or is not) below it.
	if d := ParseDialog("❯ run the tests\n\n⏺ What I'll do:\n  1. Fix the flaky test\n  2. Push the branch\n\n✻ Cooked for 12s\n"); d != nil {
		t.Fatalf("a finished answer read as a dialog: %q %+v", d.Question, d.Options)
	}

	// The rules of the conversation above do not count: the dialog is read under its own rule all the same.
	const twoLists = `❯ run the tests

⏺ What I'll do:
  1. Fix the flaky test
  2. Push the branch

✻ Cooked for 12s
────────────────────────────────────
 Pick one

 ❯ 1. Yes
   2. No

 Enter to confirm · Esc to cancel
`
	if d := ParseDialog(twoLists); d == nil || d.Question != "Pick one" || len(d.Options) != 2 || d.Options[1].Label != "No" {
		t.Fatalf("the dialog under the answer's list: %+v", d)
	}
}

// #4159: a panel without options (/help, a notice) under the user's own prompt. The prompt is `❯ label` at the left
// edge, and the row it wraps onto (or a slash command's `⎿` output) lines up with it, so the unnumbered reader took
// the two rows for a dialog: the phone offered the user's words as buttons, and NoticeOnly refused the notice.
// Recorded on Claude Code 2.1.318 at 120 columns.
func TestUserPromptAboveAPanelIsNotAnOption(t *testing.T) {
	for _, name := range []string{"claude-2.1.318-help-wrapped-prompt-120.txt", "claude-2.1.318-help-after-command-120.txt"} {
		s := fixture(t, name)
		if !Choosing(s) {
			t.Fatalf("%s: the panel no longer holds the keyboard", name)
		}
		if d := ParseDialog(s); d != nil {
			t.Errorf("%s: the conversation read as a dialog: %q %+v", name, d.Question, d.Options)
		}
		if got := DialogHead(s); got != "Help  General   Commands   Custom commands" {
			t.Errorf("%s: the panel's first line: %q", name, got)
		}
	}

	const wrapped = "❯ run the tests again, and when they pass push the branch and open a pull request for the watcher\n  fix we talked about this morning"
	notice := strings.Replace(fixture(t, "claude-2.1.309-auto-mode-notice-120.txt"), "❯ run the tests again", wrapped, 1)
	if !strings.Contains(notice, "fix we talked about") {
		t.Fatal("the committed notice no longer holds the prompt this test swaps")
	}
	if d := ParseDialog(notice); d != nil {
		t.Fatalf("the wrapped prompt read as the notice's options: %+v", d.Options)
	}
	if !NoticeOnly(notice) {
		t.Error("the notice under a wrapped prompt is no longer a notice")
	}

	// The trust prompt's own unnumbered list is still read, under the conversation as well.
	trust := ParseDialog("❯ hello there, this prompt wraps\n  onto a second row\n\n⏺ ok\n\n" + fixture(t, "claude-2.1.312-trust-162.txt"))
	if trust == nil || len(trust.Options) != 2 || trust.Options[1].Label != "Yes, I trust this folder" {
		t.Fatalf("trust prompt under a conversation: %+v", trust)
	}

	// A list taller than the 30 rows the cursor is looked for in keeps its top options and its question.
	var tall strings.Builder
	tall.WriteString("────────────────────────────────────\n Pick a session to resume\n\n")
	for k := range 30 {
		tall.WriteString("   session " + strconv.Itoa(k) + "\n")
	}
	tall.WriteString(" ❯ session 30\n\n Enter to select · Esc to cancel\n")
	long := ParseDialog(tall.String())
	if long == nil || len(long.Options) != 31 || long.Options[0].Label != "session 0" || long.Question != "Pick a session to resume" {
		t.Fatalf("a tall list: %+v", long)
	}
	if o := long.Options[0]; len(o.Keys) != 31 || o.Keys[0] != "up" || o.Keys[30] != "enter" {
		t.Fatalf("a tall list's first option keys: %v", o.Keys)
	}
}

// #5538: the same AskUserQuestion redrawn at another width (the pane resized) wraps its long question and its
// options' details at other places, and a colored read has escapes around every word. It is the same dialog: same
// Rev. Before, Question was only the wrapped row with the question mark and Detail the rows around it, so the
// revision changed with the width and an answer to a card made before the resize was refused with prompt_changed.
// The fixtures are drawn from the issue's description (two questions in a tab bar, a long Chinese question over
// three rows, background tasks above).
func TestRevisionIgnoresWrapAndColor(t *testing.T) {
	wide := ParseDialog(fixture(t, "claude-2.1.318-questions-wrapped-100.txt"))
	narrow := ParseDialog(fixture(t, "claude-2.1.318-questions-wrapped-72.txt"))
	if wide == nil || narrow == nil || len(wide.Options) != 4 || len(narrow.Options) != 4 || len(wide.Steps) != 2 {
		t.Fatalf("wide %+v narrow %+v", wide, narrow)
	}
	if wide.Options[0].Detail == narrow.Options[0].Detail && wide.Question == narrow.Question {
		t.Fatal("the fixtures do not wrap differently")
	}
	if wide.LegacyRev == narrow.LegacyRev {
		t.Fatal("the old revision did not move with the width: the fixtures do not show #5538")
	}
	if wide.Rev != narrow.Rev {
		t.Fatalf("another width, another revision: %s → %s", wide.Rev, narrow.Rev)
	}
	colored := regexp.MustCompile(`\S+`).ReplaceAllString(fixture(t, "claude-2.1.318-questions-wrapped-100.txt"), "\x1b[38;5;153m$0\x1b[39m")
	if c := ParseDialog(colored); c == nil || c.Rev != wide.Rev {
		t.Fatalf("colored: %+v", c)
	}

	// What is asked or offered does change it.
	if changed := ParseDialog(fixture(t, "claude-2.1.318-questions-wrapped-changed-100.txt")); changed == nil || changed.Rev == wide.Rev {
		t.Fatal("another question, same revision")
	}
	wideText := fixture(t, "claude-2.1.318-questions-wrapped-100.txt")
	for name, edit := range map[string][2]string{
		"option label":  {"等回归跑完\n", "等回归跑完再说\n"},
		"option detail": {"大概要多等十分钟", "大概要多等五分钟"},
	} {
		other := strings.Replace(wideText, edit[0], edit[1], 1)
		if other == wideText {
			t.Fatalf("%s: no edit", name)
		}
		if d := ParseDialog(other); d == nil || d.Rev == wide.Rev {
			t.Errorf("another %s, same revision", name)
		}
	}
}

// #6318: a read of only the screen's bottom rows is taken for a dialog only when it shows the dialog from its opening
// rule; one cut by the read (a permission's command above it) is not whole.
func TestDialogWhole(t *testing.T) {
	bottom := func(s string, n int) string {
		rows := strings.Split(strings.TrimRight(s, "\n"), "\n")
		return strings.Join(rows[max(0, len(rows)-n):], "\n")
	}
	for _, name := range []string{"claude-2.1.316-danger-rm-120.txt", "claude-2.1.318-questions-wrapped-100.txt", "claude-2.1.312-trust-162.txt"} {
		s := fixture(t, name)
		if !DialogWhole(s) {
			t.Errorf("%s: the whole screen is not whole", name)
		}
	}
	if DialogWhole(bottom(fixture(t, "claude-2.1.316-danger-rm-120.txt"), 12)) {
		t.Error("the permission without its title and command is whole")
	}
	if DialogWhole(bottom(fixture(t, "claude-2.1.318-questions-wrapped-100.txt"), 9)) {
		t.Error("the question without its top is whole")
	}
	if DialogWhole(fixture(t, "claude-2.1.312-empty-162.txt")) {
		t.Error("no dialog is whole")
	}
}

// A trust prompt drawn with a `>` cursor and a `↑/↓ Navigate · enter Confirm` footer (Antigravity CLI), the path
// synthetic: its rows are options, picked by arrow moves and enter.
const angleCursorScreen = `Accessing workspace:

/work/example-project

Do you trust the contents of this project?

Antigravity CLI requires permission to read, edit, and execute files here.

> Yes, I trust this folder
  No, exit

  ↑/↓ Navigate · enter Confirm
                                                                     auto · Example model · medium`

func TestAngleCursorListUnderNavigateFooterIsADialog(t *testing.T) {
	if !Choosing(angleCursorScreen) {
		t.Fatal("the footer should say a dialog has the keyboard")
	}
	d := ParseDialog(angleCursorScreen)
	if d == nil || len(d.Options) != 2 {
		t.Fatalf("dialog %+v", d)
	}
	if d.Options[0].Label != "Yes, I trust this folder" || d.Options[1].Label != "No, exit" {
		t.Fatalf("options %+v", d.Options)
	}
	if !slices.Equal(d.Options[0].Keys, []string{"enter"}) || !slices.Equal(d.Options[1].Keys, []string{"down", "enter"}) {
		t.Fatalf("keys %v / %v", d.Options[0].Keys, d.Options[1].Keys)
	}
	// With the cursor on the second row, the first is reached by up.
	moved := strings.Replace(strings.Replace(angleCursorScreen, "> Yes", "  Yes", 1), "  No, exit", "> No, exit", 1)
	if d := ParseDialog(moved); d == nil || !slices.Equal(d.Options[0].Keys, []string{"up", "enter"}) {
		t.Fatalf("moved cursor: %+v", d)
	}
}

func TestAngleRowsWithoutNavigateFooterAreNotOptions(t *testing.T) {
	for name, screen := range map[string]string{
		// The input box: a `> text` row, its wrapped line lined up under it, and a status hint.
		"input box": "Some answer\n\n> fix the login bug and\n  then run the tests\n\n  ? for shortcuts",
		// Quoted output with `>` in it, no footer.
		"output": "$ cat notes.md\n> first quote\n  second line\n> third quote\nDone.",
		// The footer is there but the `>` row has no row lined up with it: nothing to choose between.
		"single": "Pick one\n\n> only row\n\n  ↑/↓ Navigate · enter Confirm",
		// A footer of other hints (or a `>` row far above it, under other text) is not the arrow-key list.
		"other footer": "Pick one\n\n> Yes\n  No\n\n  Esc to cancel",
	} {
		if d := ParseDialog(screen); d != nil {
			t.Errorf("%s: read as a dialog %+v", name, d)
		}
	}
}

func TestParseHeadingPromptWithoutQuestionMark(t *testing.T) {
	const wrappedHooks = "  Hooks need review\n" +
		"  1 hook is new or changed.\n" +
		"  Hooks can run outside the sandbox after you trust\n" +
		"  them.\n\n" +
		"› 1. Review hooks\n" +
		"  2. Trust all and continue\n" +
		"  3. Continue without trusting (hooks won't run)\n\n" +
		"  enter confirm · esc skip\n"
	const wideHooks = "  Hooks need review\n" +
		"  1 hook is new or changed.\n" +
		"  Hooks can run outside the sandbox after you trust them.\n\n" +
		"› 1. Review hooks\n" +
		"  2. Trust all and continue\n" +
		"  3. Continue without trusting (hooks won't run)\n\n" +
		"  enter confirm · esc skip\n"

	wrapped := ParseDialog(wrappedHooks)
	if wrapped == nil {
		t.Fatal("wrapped hooks review did not parse")
	}
	const wantWrappedDetail = "1 hook is new or changed.\nHooks can run outside the sandbox after you trust\nthem."
	if wrapped.Question != "Hooks need review" || wrapped.Detail != wantWrappedDetail {
		t.Fatalf("wrapped hooks: question %q detail %q", wrapped.Question, wrapped.Detail)
	}
	if !CodexHooksReview(wrappedHooks) {
		t.Fatal("wrapped hooks review should be recognized by CodexHooksReview")
	}

	wide := ParseDialog(wideHooks)
	if wide == nil || wide.Question != "Hooks need review" ||
		wide.Detail != "1 hook is new or changed.\nHooks can run outside the sandbox after you trust them." {
		t.Fatalf("wide hooks: %+v", wide)
	}
	if wide.Rev != wrapped.Rev {
		t.Errorf("wrapping changed rev: wrapped %s vs wide %s", wrapped.Rev, wide.Rev)
	}

	withHistory := ParseDialog("• Checked local hooks.\n\n  Worked for 2s • 9:41 PM\n\n" + wrappedHooks)
	if withHistory == nil || withHistory.Question != "Hooks need review" || withHistory.Detail != wantWrappedDetail {
		t.Fatalf("hooks under history: %+v", withHistory)
	}

	withRuleAndHistory := ParseDialog("────────────────────────────────────────────────\n• Checked local hooks.\n\n  Worked for 2s • 9:41 PM\n\n" + wrappedHooks)
	if withRuleAndHistory == nil || withRuleAndHistory.Question != "Hooks need review" || withRuleAndHistory.Detail != wantWrappedDetail {
		t.Fatalf("hooks under old rule and history: %+v", withRuleAndHistory)
	}

	withWrappedHistory := ParseDialog("• Ran git status\n  modified: hooks.json\n\n" + wrappedHooks)
	if withWrappedHistory == nil || withWrappedHistory.Question != "Hooks need review" || withWrappedHistory.Detail != wantWrappedDetail {
		t.Fatalf("hooks under wrapped history: %+v", withWrappedHistory)
	}

	immediatelyAfterBullet := "• Done\n" + wrappedHooks
	afterBullet := ParseDialog(immediatelyAfterBullet)
	if afterBullet == nil || afterBullet.Question != "Hooks need review" || afterBullet.Detail != wantWrappedDetail {
		t.Fatalf("hooks immediately after bullet without blank line: %+v", afterBullet)
	}
	if !CodexHooksReview(immediatelyAfterBullet) {
		t.Fatal("hooks immediately after bullet should be recognized by CodexHooksReview")
	}

	const blankAfterTitleHooks = "  Hooks need review\n\n" +
		"  1 hook is new or changed.\n" +
		"  Hooks can run outside the sandbox after you trust\n" +
		"  them.\n\n" +
		"› 1. Review hooks\n" +
		"  2. Trust all and continue\n" +
		"  3. Continue without trusting (hooks won't run)\n\n" +
		"  enter confirm · esc skip\n"
	blankAfterTitle := ParseDialog(blankAfterTitleHooks)
	if blankAfterTitle == nil || blankAfterTitle.Question != "Hooks need review" || blankAfterTitle.Detail != wantWrappedDetail {
		t.Fatalf("hooks with blank line after title: %+v", blankAfterTitle)
	}
	if !CodexHooksReview(blankAfterTitleHooks) {
		t.Fatal("hooks with blank line after title should be recognized by CodexHooksReview")
	}

	bulletThenBlankAfterTitle := "• Done\n" + blankAfterTitleHooks
	afterBulletBlank := ParseDialog(bulletThenBlankAfterTitle)
	if afterBulletBlank == nil || afterBulletBlank.Question != "Hooks need review" || afterBulletBlank.Detail != wantWrappedDetail {
		t.Fatalf("hooks immediately after bullet with blank line after title: %+v", afterBulletBlank)
	}
	if !CodexHooksReview(bulletThenBlankAfterTitle) {
		t.Fatal("hooks immediately after bullet with blank line after title should be recognized by CodexHooksReview")
	}

	const historicalHooksMention = "• We discussed Hooks need review\n\n" +
		"  Choose an action\n" +
		"› 1. Review hooks\n" +
		"  2. Trust all and continue\n" +
		"  3. Continue without trusting (hooks won't run)\n\n" +
		"  enter confirm · esc skip\n"
	if CodexHooksReview(historicalHooksMention) {
		t.Fatal("historical mention of Hooks need review in history must not qualify")
	}

	const historicalHooksQuestion = "• Did you see Hooks need review?\n\n" +
		"  Choose an action\n" +
		"› 1. Review hooks\n" +
		"  2. Trust all and continue\n" +
		"  3. Continue without trusting (hooks won't run)\n\n" +
		"  enter confirm · esc skip\n"
	histQ := ParseDialog(historicalHooksQuestion)
	if histQ == nil || histQ.Question != "Choose an action" {
		t.Fatalf("historical question leaked into dialog heading: %+v", histQ)
	}
	if CodexHooksReview(historicalHooksQuestion) {
		t.Fatal("historical question mentioning Hooks need review must not qualify")
	}
	// Pre-#5538 LegacyRev compatibility: older parsers picked the last `?` across all of plain.
	baselineHistQ := &Dialog{Header: histQ.Header, Options: histQ.Options}
	legacyHash(baselineHistQ, "• Did you see Hooks need review?", "Choose an action", "")
	if histQ.LegacyRev != baselineHistQ.LegacyRev {
		t.Fatalf("historicalHooksQuestion LegacyRev = %s, want baseline %s", histQ.LegacyRev, baselineHistQ.LegacyRev)
	}

	const ordinaryYesNoAfterHistoryQ = "• Did you see this?\n\n" +
		"  Choose an action\n" +
		"› 1. Yes\n" +
		"  2. No\n\n" +
		"  enter confirm · esc skip\n"
	yesNoHist := ParseDialog(ordinaryYesNoAfterHistoryQ)
	if yesNoHist == nil || yesNoHist.Question != "Choose an action" {
		t.Fatalf("ordinary yes/no after historical question: %+v", yesNoHist)
	}
	baselineYesNo := &Dialog{Header: yesNoHist.Header, Options: yesNoHist.Options}
	legacyHash(baselineYesNo, "• Did you see this?", "Choose an action", "")
	if yesNoHist.LegacyRev != baselineYesNo.LegacyRev {
		t.Fatalf("ordinary yes/no LegacyRev = %s, want baseline %s", yesNoHist.LegacyRev, baselineYesNo.LegacyRev)
	}

	const historicalHooksBodyThenChoose = "• Did you see this?\n" +
		"  Hooks need review\n\n" +
		"  Choose an action\n" +
		"› 1. Review hooks\n" +
		"  2. Trust all and continue\n" +
		"  3. Continue without trusting (hooks won't run)\n\n" +
		"  enter confirm · esc skip\n"
	if d := ParseDialog(historicalHooksBodyThenChoose); d == nil || d.Question != "Choose an action" {
		t.Fatalf("historical body line leaked into dialog heading: %+v", d)
	}
	if CodexHooksReview(historicalHooksBodyThenChoose) {
		t.Fatal("Hooks need review in prior history paragraph must not qualify")
	}

	for name, tc := range map[string]struct {
		text         string
		wantQuestion string
	}{
		"new_heading_with_prose": {
			text: "• Did you see this?\n" +
				"  Hooks need review\n\n" +
				"  Choose an action\n" +
				"  Pick one option.\n" +
				"› 1. Review hooks\n" +
				"  2. Trust all and continue\n" +
				"  3. Continue without trusting (hooks won't run)\n\n" +
				"  enter confirm · esc skip\n",
			wantQuestion: "Choose an action",
		},
		"new_heading_with_blank_prose": {
			text: "• Did you see this?\n" +
				"  Hooks need review\n\n" +
				"  Choose an action\n\n" +
				"  Pick one option.\n" +
				"› 1. Review hooks\n" +
				"  2. Trust all and continue\n" +
				"  3. Continue without trusting (hooks won't run)\n\n" +
				"  enter confirm · esc skip\n",
			wantQuestion: "Choose an action",
		},
		"period_action_with_prose": {
			text: "• Did you see this?\n" +
				"  Hooks need review\n\n" +
				"  Choose an action.\n" +
				"  Pick one option.\n" +
				"› 1. Review hooks\n" +
				"  2. Trust all and continue\n" +
				"  3. Continue without trusting (hooks won't run)\n\n" +
				"  enter confirm · esc skip\n",
			wantQuestion: "Choose an action.",
		},
		"period_action_with_blank_prose": {
			text: "• Did you see this?\n" +
				"  Hooks need review\n\n" +
				"  Choose an action.\n\n" +
				"  Pick one option.\n" +
				"› 1. Review hooks\n" +
				"  2. Trust all and continue\n" +
				"  3. Continue without trusting (hooks won't run)\n\n" +
				"  enter confirm · esc skip\n",
			wantQuestion: "Choose an action.",
		},
		"wrapped_period_action": {
			text: "• Did you see this?\n" +
				"  Hooks need review\n\n" +
				"  Choose an action\n" +
				"  to continue.\n" +
				"› 1. Review hooks\n" +
				"  2. Trust all and continue\n" +
				"  3. Continue without trusting (hooks won't run)\n\n" +
				"  enter confirm · esc skip\n",
			wantQuestion: "Choose an action to continue.",
		},
		"prose_then_new_heading": {
			text: "• Did you see this?\n" +
				"  Hooks need review\n\n" +
				"  Earlier check passed.\n\n" +
				"  Choose an action\n" +
				"› 1. Review hooks\n" +
				"  2. Trust all and continue\n" +
				"  3. Continue without trusting (hooks won't run)\n\n" +
				"  enter confirm · esc skip\n",
			wantQuestion: "Earlier check passed.",
		},
		"deeper_indented_hooks_sub_output": {
			text: "• Checked repository\n" +
				"    Hooks need review\n\n" +
				"  Hooks can run outside the sandbox after you trust them.\n" +
				"› 1. Review hooks\n" +
				"  2. Trust all and continue\n" +
				"  3. Continue without trusting (hooks won't run)\n\n" +
				"  enter confirm · esc skip\n",
			wantQuestion: "Hooks can run outside the sandbox after you trust them.",
		},
	} {
		d := ParseDialog(tc.text)
		if d == nil || d.Question != tc.wantQuestion {
			t.Fatalf("%s: question = %q, want %q", name, d.Question, tc.wantQuestion)
		}
		if CodexHooksReview(tc.text) {
			t.Fatalf("%s: expected CodexHooksReview=false", name)
		}
	}

	const historicalHooksQuestionWithRealQuestion = "• Did you see Hooks need review?\n\n" +
		"  Choose an action?\n" +
		"› 1. Review hooks\n" +
		"  2. Trust all and continue\n" +
		"  3. Continue without trusting (hooks won't run)\n\n" +
		"  enter confirm · esc skip\n"
	if d := ParseDialog(historicalHooksQuestionWithRealQuestion); d == nil || d.Question != "Choose an action?" {
		t.Fatalf("dialog question after historical question: %+v", d)
	}
	if CodexHooksReview(historicalHooksQuestionWithRealQuestion) {
		t.Fatal("historical mention above a different question must not qualify")
	}

	rateLimitLines := strings.Split(fixture(t, "codex-0.169-rate-limit-picker.txt"), "\n")
	rateLimitPrefix := strings.Join(rateLimitLines[:10], "\n") + "\n"
	asyncCollapsedLines := strings.Split(fixture(t, "codex-0.163.0-async-collapsed-120.txt"), "\n")
	asyncCollapsedPrefix := strings.Join(asyncCollapsedLines[31:36], "\n") + "\n"
	asyncCollapsedQuestionBullet := asyncCollapsedLines[23] + "\n"

	const blankAfterTitleSingleLineHooks = "  Hooks need review\n\n" +
		"  Hooks can run outside the sandbox after you trust them.\n\n" +
		"› 1. Review hooks\n" +
		"  2. Trust all and continue\n" +
		"  3. Continue without trusting (hooks won't run)\n\n" +
		"  enter confirm · esc skip\n"
	const blankAfterTitleWrappedCountHooks = "  Hooks need review\n\n" +
		"  1 hook is new or\n" +
		"  changed.\n" +
		"  Hooks can run outside the sandbox after you trust\n" +
		"  them.\n\n" +
		"› 1. Review hooks\n" +
		"  2. Trust all and continue\n" +
		"  3. Continue without trusting (hooks won't run)\n\n" +
		"  enter confirm · esc skip\n"

	for name, prefix := range map[string]string{
		"bullet_done":               "• Done\n",
		"bullet_done_colon":         "• Done:\n",
		"bullet_question_direct":    asyncCollapsedQuestionBullet,
		"50_col_bullet":             "• " + strings.Repeat("A", 48) + "\n",
		"long_english_no_punct":     "• Checked the workspace hooks configuration across all active projects\n",
		"historical_question":       "• Did you see Hooks need review?\n\n",
		"rate_limit_edit_history":   rateLimitPrefix,
		"git_status_multiline":      "• Ran git status\n  On branch main\n  Changes not staged for commit:\n    modified: hooks.json\n\n",
		"wide_history_upper_q_wrap": "• Checked the repository and updated the configuration for the\n  API client?\n\n",
		"async_collapsed_queued_q":  asyncCollapsedPrefix,
	} {
		for layout, tc := range map[string]struct {
			body   string
			detail string
		}{
			"wrapped":       {body: wrappedHooks, detail: wantWrappedDetail},
			"blank_after_h": {body: blankAfterTitleHooks, detail: wantWrappedDetail},
			"single_line":   {body: blankAfterTitleSingleLineHooks, detail: "Hooks can run outside the sandbox after you trust them."},
			"wrapped_count": {body: blankAfterTitleWrappedCountHooks, detail: "1 hook is new or\nchanged.\nHooks can run outside the sandbox after you trust\nthem."},
		} {
			screenText := prefix + tc.body
			got := ParseDialog(screenText)
			if got == nil || got.Question != "Hooks need review" || got.Detail != tc.detail {
				t.Fatalf("%s/%s: question %q detail %q", name, layout, got.Question, got.Detail)
			}
			if !CodexHooksReview(screenText) {
				t.Fatalf("%s/%s: expected CodexHooksReview=true", name, layout)
			}
		}
	}

	const wrappedTitleHooks = "  Hooks need\n" +
		"  review\n" +
		"  1 hook is new or changed.\n" +
		"  Hooks can run outside the sandbox after you trust\n" +
		"  them.\n\n" +
		"› 1. Review hooks\n" +
		"  2. Trust all and continue\n" +
		"  3. Continue without trusting (hooks won't run)\n\n" +
		"  enter confirm · esc skip\n"
	wrappedTitle := ParseDialog(wrappedTitleHooks)
	if wrappedTitle == nil || wrappedTitle.Question != "Hooks need review" || wrappedTitle.Detail != wantWrappedDetail {
		t.Fatalf("wrapped title hooks: %+v", wrappedTitle)
	}
	if wrappedTitle.Rev != wrapped.Rev {
		t.Errorf("wrapped heading changed rev: %s vs %s", wrappedTitle.Rev, wrapped.Rev)
	}
	if !CodexHooksReview(wrappedTitleHooks) {
		t.Fatal("wrapped title hooks review should be recognized by CodexHooksReview")
	}

	const wrappedUpdate = "────────────────────────────────────────────────\n" +
		" Update available\n" +
		" A new release is ready to install.\n" +
		" Release notes are available after you restart the\n" +
		" app.\n\n" +
		" ❯ 1. Install now\n" +
		"   2. Remind me later\n\n" +
		" Enter to confirm · Esc to cancel\n"
	upd := ParseDialog(wrappedUpdate)
	if upd == nil || upd.Question != "Update available" ||
		upd.Detail != "A new release is ready to install.\nRelease notes are available after you restart the\napp." {
		t.Fatalf("wrapped update prompt: %+v", upd)
	}

	const borderlessNoQuestionMark = "────────────────────────────────────────────────\n" +
		" Bash command\n" +
		" │ echo hi | tr a-z A-Z\n" +
		" Print the result\n" +
		" Confirm to proceed\n\n" +
		" ❯ 1. Yes\n" +
		"   2. No\n\n" +
		" Esc to cancel\n"
	borderless := ParseDialog(borderlessNoQuestionMark)
	if borderless == nil || borderless.Command != "echo hi | tr a-z A-Z" ||
		borderless.Description != "Print the result" || borderless.Question != "Confirm to proceed" {
		t.Fatalf("borderless non-question command prompt: %+v", borderless)
	}

	secNotes := ParseDialog(fixture(t, "claude-2.1.318-security-notes-120.txt"))
	if secNotes == nil || secNotes.Question != "Security notes:" {
		t.Fatalf("security notes question: %+v", secNotes)
	}

	bypass := ParseDialog(fixture(t, "claude-2.1.322-bypass-confirm-160.txt"))
	if bypass == nil || bypass.Question != "WARNING: Claude Code running in Bypass Permissions mode" {
		t.Fatalf("bypass confirm question: %+v", bypass)
	}
	picker := ParseDialog(fixture(t, "claude-2.1.312-model-picker-162.txt"))
	if picker == nil || picker.Question != "Select model" || !strings.HasPrefix(picker.Detail, "Switch between Claude models.") {
		t.Fatalf("model picker question/detail: %+v", picker)
	}
}

func tailLines(text string, n int) string {
	lines := strings.Split(text, "\n")
	if len(lines) <= n {
		return text
	}
	return strings.Join(lines[len(lines)-n:], "\n")
}

func TestParseDialogPreservesCommandBoxAndCutCommandRev(t *testing.T) {
	// Counterexample A: a command body inside a dashed box containing BOTH a ▔▔▔ line and ASCII `--------` must not
	// close the box early, split the dialog boundary, or make distinct commands share a Rev or LegacyRev (40-line read).
	base := fixture(t, "claude-2.1.316-danger-rm-120.txt")
	alphaScreen := tailLines(strings.Replace(base, "\n rm -f $LAB_SCRATCH/*\n", "\n printf alpha; cat <<'EOF'\n ▔▔▔▔▔▔▔▔\n --------\n EOF\n", 1), DialogLines)
	betaScreen := tailLines(strings.Replace(base, "\n rm -f $LAB_SCRATCH/*\n", "\n printf beta; cat <<'EOF'\n ▔▔▔▔▔▔▔▔\n --------\n EOF\n", 1), DialogLines)
	alpha := ParseDialog(alphaScreen)
	beta := ParseDialog(betaScreen)
	if alpha == nil || beta == nil {
		t.Fatalf("command with picker-like and hyphen lines did not parse: alpha=%v beta=%v", alpha, beta)
	}
	for _, want := range []string{"printf alpha; cat <<'EOF'", "▔▔▔▔▔▔▔▔", "--------", "EOF"} {
		if !strings.Contains(alpha.Command, want) {
			t.Fatalf("alpha command lost %q: %q", want, alpha.Command)
		}
	}
	if !strings.Contains(beta.Command, "printf beta; cat <<'EOF'") || !strings.Contains(beta.Command, "EOF") {
		t.Fatalf("beta command lost rows: %q", beta.Command)
	}
	if alpha.CommandCut || beta.CommandCut {
		t.Fatalf("full command box marked cut: alpha=%v beta=%v", alpha.CommandCut, beta.CommandCut)
	}
	if alpha.Rev == beta.Rev || alpha.LegacyRev == beta.LegacyRev || alpha.Rev == beta.LegacyRev || beta.Rev == alpha.LegacyRev {
		t.Fatalf("distinct boxed commands collided: alpha=(%s,%s) beta=(%s,%s)", alpha.Rev, alpha.LegacyRev, beta.Rev, beta.LegacyRev)
	}

	// Counterexample B: a borderless Codex exec approval whose command body contains a ▔▔▔ here-doc line must preserve
	// the command text and produce distinct Rev and LegacyRev in the 40-line read window.
	codexBase := fixture(t, "codex-0.163.0-exec-approval-120.txt")
	codexAlphaScreen := tailLines(strings.Replace(codexBase, "  $ curl -sI https://example.com | head -1\n",
		"  $ curl -sI https://example.com | head -1\n  printf alpha; cat <<'EOF'\n  ▔▔▔▔▔▔▔▔\n  EOF\n", 1), DialogLines)
	codexBetaScreen := tailLines(strings.Replace(codexBase, "  $ curl -sI https://example.com | head -1\n",
		"  $ curl -sI https://example.com | head -1\n  printf beta; cat <<'EOF'\n  ▔▔▔▔▔▔▔▔\n  EOF\n", 1), DialogLines)
	codexAlpha := ParseDialog(codexAlphaScreen)
	codexBeta := ParseDialog(codexBetaScreen)
	if codexAlpha == nil || codexBeta == nil {
		t.Fatalf("borderless Codex exec approval with ▔▔▔ did not parse: alpha=%v beta=%v", codexAlpha, codexBeta)
	}
	if codexAlpha.Question == "EOF" || !strings.Contains(codexAlpha.Question, "?") {
		t.Fatalf("Codex exec approval question degraded: %q", codexAlpha.Question)
	}
	if !strings.Contains(codexAlpha.Detail, "printf alpha") || !strings.Contains(codexBeta.Detail, "printf beta") {
		t.Fatalf("Codex exec approval lost command body: alpha=%q beta=%q", codexAlpha.Detail, codexBeta.Detail)
	}
	if codexAlpha.Rev == codexBeta.Rev || codexAlpha.LegacyRev == codexBeta.LegacyRev || codexAlpha.Rev == codexBeta.LegacyRev || codexBeta.Rev == codexAlpha.LegacyRev {
		t.Fatalf("distinct Codex exec commands collided: alpha=(%s,%s) beta=(%s,%s)", codexAlpha.Rev, codexAlpha.LegacyRev, codexBeta.Rev, codexBeta.LegacyRev)
	}

	// Counterexample C: an unboxed long Codex command whose opening question scrolled off the 40-line DialogRead window
	// and whose body contains dotted lines, block characters, or even a column-0 44-dot banner-like line must still
	// produce distinct Rev and LegacyRev.
	rowPad := strings.Repeat("  Row\n", 30)
	for name, marker := range map[string]string{
		"indented_dots": "  ........",
		"block_char":    "  █",
		"col0_banner":   strings.Repeat(".", 44),
	} {
		build := func(tag string) string {
			cmd := "  $ curl -sI https://example.com | head -1; printf " + tag + "; cat <<'EOF'\n" + marker + "\n" + rowPad + "  EOF\n"
			return strings.Replace(codexBase, "  $ curl -sI https://example.com | head -1\n", cmd, 1)
		}
		readA, _ := DialogRead(build("alpha"))
		readB, _ := DialogRead(build("beta"))
		a := ParseDialog(readA)
		b := ParseDialog(readB)
		if a == nil || b == nil {
			t.Fatalf("%s: scrolled unboxed command did not parse: a=%v b=%v", name, a, b)
		}
		if a.Rev == b.Rev || a.LegacyRev == b.LegacyRev || a.Rev == b.LegacyRev || b.Rev == a.LegacyRev {
			t.Fatalf("%s: distinct scrolled unboxed commands collided: a=(%s,%s) b=(%s,%s)", name, a.Rev, a.LegacyRev, b.Rev, b.LegacyRev)
		}
		aShown := a.Question + "\n" + a.Detail
		bShown := b.Question + "\n" + b.Detail
		if !strings.Contains(aShown, "printf alpha") || !strings.Contains(bShown, "printf beta") || aShown == bShown {
			t.Fatalf("%s: scrolled unboxed command hid leading command row: a=%q b=%q", name, aShown, bShown)
		}
	}

	// Cut command taller than DialogLines (40 rows): remains CommandCut=true and hashes its earliest visible rows.
	cutBase := fixture(t, "claude-2.1.337-danger-cut-80.txt")
	var padA, padB strings.Builder
	for i := range 25 {
		if i == 0 {
			padA.WriteString(" │ echo alpha-prefix\n")
			padB.WriteString(" │ echo beta-prefix\n")
			continue
		}
		padA.WriteString(" │ echo extra-line\n")
		padB.WriteString(" │ echo extra-line\n")
	}
	cutA := ParseDialog(padA.String() + cutBase)
	cutB := ParseDialog(padB.String() + cutBase)
	if cutA == nil || cutB == nil {
		t.Fatalf("tall cut command did not parse: a=%v b=%v", cutA, cutB)
	}
	if !cutA.CommandCut || !cutB.CommandCut {
		t.Fatalf("tall cut command lost CommandCut: a=%v b=%v", cutA.CommandCut, cutB.CommandCut)
	}
	if cutA.Command != "" || cutB.Command != "" {
		t.Fatalf("cut command should leave Command empty: a=%q b=%q", cutA.Command, cutB.Command)
	}
	if cutA.Rev == cutB.Rev || cutA.LegacyRev == cutB.LegacyRev {
		t.Fatalf("distinct tall cut commands collided: a=(%s,%s) b=(%s,%s)", cutA.Rev, cutA.LegacyRev, cutB.Rev, cutB.LegacyRev)
	}
}

func TestSameDialogRejectsCommandBodyCollisionsWithPickerAndDashedLines(t *testing.T) {
	// Matches internal/node.sameDialog(d, rev): a hub from before #5538 may send LegacyRev.
	sameDialog := func(d *Dialog, rev string) bool {
		return d != nil && rev != "" && (d.Rev == rev || d.LegacyRev == rev)
	}
	tail := func(text string, n int) string {
		lines := strings.Split(text, "\n")
		if len(lines) <= n {
			return text
		}
		return strings.Join(lines[len(lines)-n:], "\n")
	}

	// Counterexample A: boxed Claude command containing both ▔▔▔ and ASCII -------- in a 40-line window.
	claudeBase := fixture(t, "claude-2.1.316-danger-rm-120.txt")
	claudeAlpha := ParseDialog(tail(strings.Replace(claudeBase, "\n rm -f $LAB_SCRATCH/*\n",
		"\n printf alpha; cat <<'EOF'\n ▔▔▔▔▔▔▔▔\n --------\n EOF\n", 1), DialogLines))
	claudeBeta := ParseDialog(tail(strings.Replace(claudeBase, "\n rm -f $LAB_SCRATCH/*\n",
		"\n printf beta; cat <<'EOF'\n ▔▔▔▔▔▔▔▔\n --------\n EOF\n", 1), DialogLines))
	if claudeAlpha == nil || claudeBeta == nil {
		t.Fatalf("boxed commands did not parse: alpha=%v beta=%v", claudeAlpha, claudeBeta)
	}
	if sameDialog(claudeBeta, claudeAlpha.Rev) || sameDialog(claudeBeta, claudeAlpha.LegacyRev) ||
		sameDialog(claudeAlpha, claudeBeta.Rev) || sameDialog(claudeAlpha, claudeBeta.LegacyRev) {
		t.Fatalf("sameDialog matched distinct boxed commands: alpha=(%s,%s) beta=(%s,%s)",
			claudeAlpha.Rev, claudeAlpha.LegacyRev, claudeBeta.Rev, claudeBeta.LegacyRev)
	}

	// Counterexample B: borderless Codex exec approval containing ▔▔▔ in a 40-line window.
	codexBase := fixture(t, "codex-0.163.0-exec-approval-120.txt")
	codexAlpha := ParseDialog(tail(strings.Replace(codexBase, "  $ curl -sI https://example.com | head -1\n",
		"  $ curl -sI https://example.com | head -1\n  printf alpha; cat <<'EOF'\n  ▔▔▔▔▔▔▔▔\n  EOF\n", 1), DialogLines))
	codexBeta := ParseDialog(tail(strings.Replace(codexBase, "  $ curl -sI https://example.com | head -1\n",
		"  $ curl -sI https://example.com | head -1\n  printf beta; cat <<'EOF'\n  ▔▔▔▔▔▔▔▔\n  EOF\n", 1), DialogLines))
	if codexAlpha == nil || codexBeta == nil {
		t.Fatalf("Codex exec approvals did not parse: alpha=%v beta=%v", codexAlpha, codexBeta)
	}
	if sameDialog(codexBeta, codexAlpha.Rev) || sameDialog(codexBeta, codexAlpha.LegacyRev) ||
		sameDialog(codexAlpha, codexBeta.Rev) || sameDialog(codexAlpha, codexBeta.LegacyRev) {
		t.Fatalf("sameDialog matched distinct Codex exec commands: alpha=(%s,%s) beta=(%s,%s)",
			codexAlpha.Rev, codexAlpha.LegacyRev, codexBeta.Rev, codexBeta.LegacyRev)
	}

	// Counterexample C: unboxed long Codex command whose question scrolled off the 40-line DialogRead window and whose
	// body contains dotted lines, block characters, or a column-0 dotted banner line.
	rowPad := strings.Repeat("  Row\n", 30)
	for name, marker := range map[string]string{
		"indented_dots": "  ........",
		"block_char":    "  █",
		"col0_banner":   strings.Repeat(".", 44),
	} {
		build := func(tag string) *Dialog {
			cmd := "  $ curl -sI https://example.com | head -1; printf " + tag + "; cat <<'EOF'\n" + marker + "\n" + rowPad + "  EOF\n"
			read, _ := DialogRead(strings.Replace(codexBase, "  $ curl -sI https://example.com | head -1\n", cmd, 1))
			return ParseDialog(read)
		}
		a, b := build("alpha"), build("beta")
		if a == nil || b == nil {
			t.Fatalf("%s: scrolled unboxed commands did not parse: a=%v b=%v", name, a, b)
		}
		if sameDialog(b, a.Rev) || sameDialog(b, a.LegacyRev) || sameDialog(a, b.Rev) || sameDialog(a, b.LegacyRev) {
			t.Fatalf("%s: sameDialog matched distinct scrolled unboxed commands: a=(%s,%s) b=(%s,%s)",
				name, a.Rev, a.LegacyRev, b.Rev, b.LegacyRev)
		}
	}

	// Bidirectional cross-version LegacyRev compatibility when a historical question sits above a non-question heading:
	// display Question drops the historical question, while LegacyRev matches the pre-#5538 formula so old/new nodes agree.
	for name, tc := range map[string]struct {
		text           string
		baselineLegacy string
	}{
		"historical_hooks_question": {
			text: "• Did you see Hooks need review?\n\n" +
				"  Choose an action\n" +
				"› 1. Review hooks\n" +
				"  2. Trust all and continue\n" +
				"  3. Continue without trusting (hooks won't run)\n\n" +
				"  enter confirm · esc skip\n",
			baselineLegacy: "88bd077e6ccc",
		},
		"ordinary_yes_no_after_history_question": {
			text: "• Did you see this?\n\n" +
				"  Choose an action\n" +
				"› 1. Yes\n" +
				"  2. No\n\n" +
				"  enter confirm · esc skip\n",
			baselineLegacy: "44309d74763e",
		},
	} {
		parsed := ParseDialog(tc.text)
		if parsed == nil || parsed.Question != "Choose an action" {
			t.Fatalf("%s: parsed = %+v", name, parsed)
		}
		baseline := &Dialog{Rev: parsed.Rev, LegacyRev: tc.baselineLegacy}
		if !sameDialog(parsed, tc.baselineLegacy) || !sameDialog(baseline, parsed.LegacyRev) {
			t.Fatalf("%s: LegacyRev mismatch: got %s, want baseline %s", name, parsed.LegacyRev, tc.baselineLegacy)
		}
	}
}

func TestParseDialogMultiBoxOpenWidth(t *testing.T) {
	const (
		// 70 cols (" │ "+prev = 73) + 1 + 5 ("omega") = 79 > 80-2 (joins with ' ' iff box.width <= 80).
		wideSoftPrev = "echo wide-soft-wrap-0123456789abcdefghijklmnopqrstuvwxyz0123456789abcd"
		wideSoftNext = "omega --flag"
		// 69 cols (" │ "+prev = 72) + 1 + 5 ("check") = 78 <= 80-2 (keeps '\n' iff box.width >= 80).
		wideHardPrev = "echo wide-hard-line-0123456789abcdefghijklmnopqrstuvwxyz0123456789abc"
		wideHardNext = "check --strict"
	)
	sameDialog := func(d *Dialog, rev string) bool {
		return d != nil && rev != "" && (d.Rev == rev || d.LegacyRev == rev)
	}
	assertDistinctRevs := func(t *testing.T, a, b *Dialog) {
		t.Helper()
		if a == nil || b == nil {
			t.Fatalf("dialog did not parse: a=%v b=%v", a, b)
		}
		if sameDialog(b, a.Rev) || sameDialog(b, a.LegacyRev) || sameDialog(a, b.Rev) || sameDialog(a, b.LegacyRev) {
			t.Fatalf("stale card matched changed command: a=(%s,%s) b=(%s,%s)", a.Rev, a.LegacyRev, b.Rev, b.LegacyRev)
		}
	}
	S := func(n int) string { return strings.Repeat("─", n) }
	D := func(n int) string { return strings.Repeat("╌", n) }
	H := func(n int) string { return strings.Repeat("-", n) }
	meta := func(clock string) string {
		return " │ Dangerous rm operation on target: $SCRATCH_DIR\n" +
			" ⚠ Claude Code will automatically block this request in " + clock + ", to avoid holding up an unattended session\n\n"
	}
	ask := " Do you want to proceed?\n ❯ 1. Yes\n   2. No\n"
	mkSecondBox := func(open, divider, close, word, clock string) string {
		return S(80) + "\n Bash command\n Verify\n" + D(80) + "\n │ echo wide\n" + D(80) + "\n" +
			open + "\n" + divider + "\n │ echo " + word + "\n" + close + "\n" + meta(clock) + ask
	}

	t.Run("wide_then_narrow_preserves_max_width_and_post_box", func(t *testing.T) {
		build := func(narrowCmd, clock string) string {
			return S(80) + "\n Bash command\n Verify wide then narrow boxes\n" +
				D(80) + "\n │ " + wideSoftPrev + "\n │ " + wideSoftNext + "\n │ " + wideHardPrev + "\n │ " + wideHardNext +
				"\n │ --------\n │ " + D(12) + "\n" + D(80) + "\n" +
				D(40) + "\n │ " + narrowCmd + "\n │ --------\n │ " + D(12) + "\n" + D(40) + "\n" + meta(clock) + ask
		}
		d := ParseDialog(build("echo narrow-second-box", "1:46"))
		wantCmd := wideSoftPrev + " " + wideSoftNext + "\n" + wideHardPrev + "\n" + wideHardNext +
			"\n--------\n" + D(12) + "\necho narrow-second-box\n--------\n" + D(12)
		if d == nil || d.Command != wantCmd || d.Description != "Verify wide then narrow boxes" ||
			d.Risk != RiskDelete || d.DeadlineAction != DeadlineDeny || d.DeadlineIn != 106 ||
			d.Question != "Do you want to proceed?" || len(d.Options) != 2 || strings.Contains(d.Detail, D(40)) {
			t.Fatalf("unexpected parse: %+v", d)
		}
		if later := ParseDialog(build("echo narrow-second-box", "1:12")); later == nil || later.Rev != d.Rev || later.LegacyRev != d.LegacyRev {
			t.Fatalf("countdown tick mutated revision: d=(%s,%s) later=%+v", d.Rev, d.LegacyRev, later)
		}
		assertDistinctRevs(t, d, ParseDialog(build("echo narrow-changed-box", "1:46")))
		readPane, whole := DialogRead("⏺ Preparing multi-box verification\n\n" + build("echo narrow-second-box", "1:46"))
		if fromRead := ParseDialog(readPane); whole || fromRead == nil || fromRead.Command != wantCmd || fromRead.Rev != d.Rev {
			t.Fatalf("DialogRead round-trip mismatch: whole=%v fromRead=%+v", whole, fromRead)
		}
	})

	t.Run("narrow_then_wide_ultra_narrow_and_82_col_max_width", func(t *testing.T) {
		d1 := ParseDialog(S(80) + "\n Bash command\n Verify narrow then wide\n" +
			D(40) + "\n │ echo narrow\n │ --------\n │ " + D(12) + "\n" + D(40) + "\n" +
			D(80) + "\n │ " + D(40) + "\n │ " + wideSoftPrev + "\n │ " + wideSoftNext + "\n │ " + wideHardPrev + "\n │ " + wideHardNext + "\n" + D(80) + "\n" +
			meta("1:46") + ask)
		want1 := "echo narrow\n--------\n" + D(12) + "\n" + D(40) + "\n" + wideSoftPrev + " " + wideSoftNext + "\n" + wideHardPrev + "\n" + wideHardNext
		if d1 == nil || d1.Command != want1 || d1.Risk != RiskDelete || d1.DeadlineIn != 106 || d1.Question != "Do you want to proceed?" {
			t.Fatalf("narrow-then-wide: %+v", d1)
		}
		// Box 1 opens at 80 and closes at 82 (box.width=82); Box 2 opens at 40, keeps 35-col divider, closes at 36.
		const (
			soft82Prev = "echo soft82-wrap-0123456789abcdefghijklmnopqrstuvwxyz0123456789abcdefghi" // 72 cols -> 75+1+5 = 81 > 80
			hard82Prev = "echo hard82-line-0123456789abcdefghijklmnopqrstuvwxyz0123456789abcdefgh"  // 71 cols -> 74+1+5 = 80 <= 80
		)
		d2 := ParseDialog(S(80) + "\n Bash command\n Threshold\n" +
			D(80) + "\n │ " + soft82Prev + "\n │ " + wideSoftNext + "\n │ " + hard82Prev + "\n │ " + wideHardNext + "\n" + D(82) + "\n" +
			D(40) + "\n" + D(35) + "\n │ echo inside\n" + D(36) + "\n" + ask)
		if want2 := soft82Prev + " " + wideSoftNext + "\n" + hard82Prev + "\n" + wideHardNext + "\n" + D(35) + "\necho inside"; d2 == nil || d2.Command != want2 || d2.Question != "Do you want to proceed?" {
			t.Fatalf("threshold/max-width: %+v", d2)
		}
		for _, w := range []int{12, 8} {
			if d := ParseDialog(S(80) + "\n Bash command\n Tiny\n" + D(80) + "\n │ echo wide\n" + D(80) + "\n" +
				D(w) + "\n │ echo tiny\n │ --------\n" + D(w) + "\n" + ask); d == nil || d.Command != "echo wide\necho tiny\n--------" || d.Question != "Do you want to proceed?" {
				t.Fatalf("wide-then-%d: %+v", w, d)
			}
		}
	})

	t.Run("second_box_inner_dividers_keep_command_and_refuse_stale_cards", func(t *testing.T) {
		for name, tc := range map[string]struct{ open, divider, close string }{
			"leading_space_35_in_40_box":              {D(40), " " + D(35), D(36)},
			"trailing_tab_35_in_40_box":               {D(40), D(35) + "\t", D(36)},
			"trailing_ideographic_space_35_in_40_box": {D(40), D(35) + "\u3000", D(36)},
			"indented_open_40_inner_35_close_36":      {" " + D(40), " " + D(35), D(36)},
			"mixed_unicode_then_ascii_divider":        {D(40), D(1) + H(35), D(36)},
			"mixed_ascii_then_unicode_divider":        {D(40), H(35) + D(1), D(36)},
			"mixed_unicode_dash_runes_divider":        {D(40), "╌┄" + D(34), D(36)},
			"ascii_divider_inside_unicode_box":        {D(40), H(40), D(36)},
			"narrow_19_box_with_8_divider":            {D(19), D(8), D(19)},
			"narrow_20_box_with_8_divider":            {D(20), D(8), D(20)},
			"narrow_12_box_with_8_divider":            {D(12), D(8), D(12)},
			"box_40_with_36_inner_divider":            {D(40), D(36), D(40)},
			"box_8_with_8_inner_divider":              {D(8), D(8), D(8)},
		} {
			t.Run(name, func(t *testing.T) {
				a, b := ParseDialog(mkSecondBox(tc.open, tc.divider, tc.close, "alpha", "1:46")), ParseDialog(mkSecondBox(tc.open, tc.divider, tc.close, "beta", "1:46"))
				if a == nil || !strings.Contains(a.Command, "echo alpha") || a.Risk != RiskDelete || a.DeadlineIn != 106 || a.Question != "Do you want to proceed?" {
					t.Fatalf("alpha misparsed: %+v", a)
				}
				assertDistinctRevs(t, a, b)
				if tick := ParseDialog(mkSecondBox(tc.open, tc.divider, tc.close, "alpha", "1:12")); tick == nil || tick.Rev != a.Rev || tick.LegacyRev != a.LegacyRev {
					t.Fatalf("countdown tick drifted: a=(%s,%s) tick=%+v", a.Rev, a.LegacyRev, tick)
				}
			})
		}
		// Indented 79-dash rule retains right-trimmed display width 80 for soft-wrap reconstruction; pure ASCII second box closes cleanly.
		if d := ParseDialog(S(80) + "\n Bash command\n Indented wide\n " + D(79) + "\n │ " + wideSoftPrev + "\n │ " + wideSoftNext +
			"\n │ " + wideHardPrev + "\n │ " + wideHardNext + "\n " + D(79) + "\n" + ask); d == nil || d.Command != wideSoftPrev+" "+wideSoftNext+"\n"+wideHardPrev+"\n"+wideHardNext {
			t.Fatalf("indented 79-dash soft-wrap: %+v", d)
		}
		if d := ParseDialog(S(80) + "\n Bash command\n Verify\n" + D(80) + "\n │ echo wide\n" + D(80) + "\n" +
			H(40) + "\n │ echo ascii\n" + H(40) + "\n" + meta("1:46") + ask); d == nil || d.Command != "echo wide\necho ascii" || d.Risk != RiskDelete || d.DeadlineIn != 106 {
			t.Fatalf("pure ASCII second box failed: %+v", d)
		}
	})

	t.Run("between_box_row_order_fake_clock_and_unclosed_wider_rule", func(t *testing.T) {
		mkFakeClock := func(word, clock string) string {
			return S(80) + "\n Bash command\n Verify\n " + D(60) + "\n" + D(56) +
				"\n │ echo " + word + " 'will automatically block in 1:46'\n" + D(60) + "\n" +
				D(80) + "\n │ echo wide\n" + D(80) + "\n" + meta(clock) + ask
		}
		fa, fb := ParseDialog(mkFakeClock("alpha", "1:58")), ParseDialog(mkFakeClock("beta", "1:58"))
		if fa == nil || !strings.Contains(fa.Command, "echo alpha") || fa.Risk != RiskDelete || fa.DeadlineIn != 118 {
			t.Fatalf("fake-clock inner divider misparsed: %+v", fa)
		}
		assertDistinctRevs(t, fa, fb)
		if ft := ParseDialog(mkFakeClock("alpha", "1:12")); ft == nil || ft.Rev != fa.Rev || ft.LegacyRev != fa.LegacyRev {
			t.Fatalf("real countdown tick drifted: fa=(%s,%s) ft=%+v", fa.Rev, fa.LegacyRev, ft)
		}
		for name, wrap := range map[string]func(r1, r2 string) string{
			"indented_60_56_before_wide": func(r1, r2 string) string {
				return S(80) + "\n Bash command\n Verify\n " + D(60) + "\n" + D(56) + "\n" + r1 + "\n" + r2 + "\n" + D(60) + "\n" + D(80) + "\n │ echo wide\n" + D(80) + "\n" + ask
			},
			"four_equal_40_rules": func(r1, r2 string) string {
				return S(80) + "\n Bash command\n Verify\n" + D(40) + "\n │ echo first\n" + D(40) + "\n" + r1 + "\n" + r2 + "\n" + D(40) + "\n │ echo third\n" + D(40) + "\n" + ask
			},
		} {
			ab, ba := ParseDialog(wrap(" │ echo A", " echo B")), ParseDialog(wrap(" echo B", " │ echo A"))
			assertDistinctRevs(t, ab, ba)
			if !strings.Contains(ab.Command, "echo A\necho B") || !strings.Contains(ba.Command, "echo B\necho A") {
				t.Fatalf("%s row order lost: ab=%q ba=%q", name, ab.Command, ba.Command)
			}
		}
		// Unclosed narrow box followed by a much wider lone rule must not drop trailing commands into Warning.
		mkUnclosedWide := func(word string) string {
			return S(80) + "\n Bash command\n Verify\n" + D(40) + "\n │ echo start\n" + D(80) + "\n │ echo " + word + "\n" + meta("1:46") + ask
		}
		assertDistinctRevs(t, ParseDialog(mkUnclosedWide("alpha")), ParseDialog(mkUnclosedWide("beta")))
	})
}

func BenchmarkParseDialogMultiBoxShort(b *testing.B) {
	screen := strings.Repeat("─", 80) + "\n Bash command\n Verify\n" +
		strings.Repeat("╌", 80) + "\n │ echo wide\n" + strings.Repeat("╌", 80) + "\n" +
		strings.Repeat("╌", 40) + "\n │ echo narrow\n" + strings.Repeat("╌", 40) + "\n" +
		" │ Dangerous rm operation on target: $SCRATCH_DIR\n" +
		" ⚠ Claude Code will automatically block this request in 1:46, to avoid holding up an unattended session\n\n" +
		" Do you want to proceed?\n ❯ 1. Yes\n   2. No\n"
	b.ReportAllocs()
	for b.Loop() {
		if d := ParseDialog(screen); d == nil {
			b.Fatal("nil dialog")
		}
	}
}

func BenchmarkParseDialogDenseRules393(b *testing.B) {
	var sb strings.Builder
	sb.WriteString(strings.Repeat("─", 80) + "\n Bash command\n Verify\n")
	for i := 0; i < 350; i++ {
		sb.WriteString(strings.Repeat("-", 8+i%20) + "\n")
	}
	for i := 0; i < 36; i++ {
		sb.WriteString(" │ a\n")
	}
	sb.WriteString(strings.Repeat("╌", 8) + "\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n")
	screen := sb.String()
	b.ReportAllocs()
	for b.Loop() {
		if d := ParseDialog(screen); d == nil {
			b.Fatal("nil dialog")
		}
	}
}

// The revision must distinguish shell commands whose squashed text is the same
// ("rm -r f/" vs "rm -rf /"): token-separating spaces stay in the hash, and the
// pre-#5538 LegacyRev preserves spaces as well.
func TestDialogCommandRevKeepsTokenSpaces(t *testing.T) {
	base := fixture(t, "claude-2.1.316-danger-rm-120.txt")
	parseCommand := func(command string) *Dialog {
		text := strings.Replace(base, "\n rm -f $LAB_SCRATCH/*\n", "\n "+command+"\n", 1)
		d := ParseDialog(tailLines(text, DialogLines))
		if d == nil || !strings.Contains(d.Command, command) {
			t.Fatalf("command %q did not parse: %+v", command, d)
		}
		return d
	}
	separated := parseCommand("rm -r f/")
	joined := parseCommand("rm -rf /")
	if separated.Rev == joined.Rev {
		t.Fatalf("commands differing only in token boundaries shared Rev %q", separated.Rev)
	}
	if separated.LegacyRev == joined.LegacyRev {
		t.Fatalf("commands differing only in token boundaries shared LegacyRev %q", separated.LegacyRev)
	}
	// The same command wrapped with extra white space keeps one revision.
	spaced := parseCommand("rm -r  f/")
	if spaced.Rev != separated.Rev {
		t.Fatalf("extra internal spaces changed Rev: %q vs %q", spaced.Rev, separated.Rev)
	}
}
