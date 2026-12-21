package startfailure

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Why a task's Agent did not start, said by its code (#24265). Paths, machine and launcher names are placeholders.

// The node's words for a sign-in screen, followed by the screen it captured (block characters and all).
const signInScreenFailure = "this machine's Claude Code has not been set up yet: it is showing the sign-in screen, " +
	"run claude once in a terminal there █████████ * ██▄█████▄██ * █████████ * .......█ █ █ █......"

func TestFromWordsNamesTheNodesUncodedFailures(t *testing.T) {
	for _, c := range []struct {
		text, code, directory string
	}{
		{"directory /home/me/code does not exist", DirectoryMissing, "/home/me/code"},
		{"directory /Users/me/my code does not exist: an absolute path is required", DirectoryMissing, "/Users/me/my code"},
		{signInScreenFailure, proto.CodeClaudeNotLoggedIn, ""},
		{"claude did not start within 3m0s: the tab's shell had not run it yet (is the machine busy?)", "", ""},
		{"the working directory does not exist on box", "", ""},
	} {
		code, args := FromWords(c.text)
		if code != c.code || args["directory"] != c.directory {
			t.Errorf("%q: code %q args %v, want %q directory %q", c.text, code, args, c.code, c.directory)
		}
	}
}

// A plan task's own code wins; a to-do written before the hub named the words reads the code from its text, its
// details kept.
func TestCodedPrefersThePlanTasksCode(t *testing.T) {
	if code, args := Coded(proto.CodeLauncherMissing, map[string]string{"launcher": "work"}, "directory /x does not exist"); code != proto.CodeLauncherMissing || args["launcher"] != "work" {
		t.Fatalf("plan task's code: %q %v", code, args)
	}
	if code, args := Coded("", map[string]string{"launcher": "work"}, "directory /x does not exist"); code != DirectoryMissing || args["directory"] != "/x" || args["launcher"] != "work" {
		t.Fatalf("code from the words: %q %v", code, args)
	}
	if code, args := Coded("", nil, "the disk is full"); code != "" || args != nil {
		t.Fatalf("words that name nothing: %q %v", code, args)
	}
}

// Retry is offered for a failed start from a conversation whose code a plain retry can get past.
func TestRetryHelpsOnlyWhereItCan(t *testing.T) {
	for _, code := range []string{DirectoryMissing, proto.CodeDirectoryUnavailable, proto.CodeDirectoryUntypable, proto.CodeClaudeNotLoggedIn, proto.CodeCodexNotLoggedIn, proto.CodeLauncherMissing} {
		if RetryHelps(true, true, code) {
			t.Errorf("%s offers Retry", code)
		}
	}
	if !RetryHelps(true, true, "") || !RetryHelps(true, true, proto.CodeTerminalNotReady) {
		t.Error("a failure Retry may get past offers no Retry")
	}
	if RetryHelps(false, true, "") || RetryHelps(true, false, "") {
		t.Error("a cancelled start, or one from no conversation, offers Retry")
	}
}

// The hub's sentence names what to do and never carries the screen the node captured.
func TestWordsTextSaysWhatToDoWithoutTheScreen(t *testing.T) {
	for _, c := range []struct {
		lang i18n.Lang
		text string
		want string
	}{
		{"en", "directory /home/me/code does not exist",
			"The folder /home/me/code isn’t on box, so the agent didn’t start. Start it again in a folder that exists there, or on another computer."},
		{"zh-Hans", "directory /home/me/code does not exist",
			"box 上没有文件夹 /home/me/code，Agent 没有启动。换一个那台电脑上有的文件夹，或者换一台电脑再启动。"}, // i18n-ignore: the zh-Hans catalog's sentence
		{"en", signInScreenFailure,
			"The Claude Code profile “work” isn’t signed in on box, so the agent didn’t start. In a terminal on box, run `claude auth login` for that profile, then start the agent again."},
	} {
		got := WordsText(c.lang, "box", "work", c.text)
		if got != c.want {
			t.Errorf("%s %q:\n got %q\nwant %q", c.lang, c.text, got, c.want)
		}
		if strings.ContainsAny(got, "█▄") {
			t.Errorf("%s: the captured screen reached the sentence: %q", c.lang, got)
		}
	}
	if got := WordsText("en", "box", "work", "the disk is full"); got != "" {
		t.Fatalf("words that name no code get no sentence: %q", got)
	}
}

// A failed start's start_error in the apps' lists is the hub's sentence for its code, in the user's language and
// naming the machine; one without a code stays the node's text.
func TestTextWordsTheCode(t *testing.T) {
	sess := proto.Session{StartError: "the new tab's shell (bash) has no command work", StartErrorCode: proto.CodeLauncherMissing,
		StartErrorArgs: map[string]string{"launcher": "work", "where": "terminal", "pane_shell": "bash", "launcher_shell": "zsh", "rc_file": "~/.zshrc"}}
	if got := Text("en", "Lab box", sess); !strings.Contains(got, "new terminal tabs on Lab box (bash) has no command “work”") {
		t.Errorf("en: %q", got)
	}
	if got := Text("ja", "Lab box", sess); !strings.Contains(got, "Lab box の新しいターミナルタブ（bash）には「work」") { // i18n-ignore: the ja catalog's sentence
		t.Errorf("ja: %q", got)
	}
	sess.StartErrorCode = "something_else"
	if got := Text("en", "Lab box", sess); got != sess.StartError {
		t.Errorf("an unknown code: %q", got)
	}
}

// Words that read as passing are retried by the hub; words that say something definite are not.
func TestReadsPassing(t *testing.T) {
	if !ReadsPassing("rpc: connection reset by peer") || ReadsPassing("directory /x does not exist") || ReadsPassing("the disk is full") {
		t.Fatal("passing / definite words read wrong")
	}
	if !ReadsPermanent("open /usr/local/bin/codex: no such file or directory: connection reset by peer") ||
		ReadsPermanent("rpc: connection reset by peer") {
		t.Fatal("permanent words read wrong")
	}
}

// The queued start's give-up sentence says its wait for people, in every language (never Go's "30m0s").
func TestQueuedStartGiveUpSaysItsWaitInWords(t *testing.T) {
	waits := []struct {
		lang i18n.Lang
		d    time.Duration
		want string
	}{
		{"en", 30 * time.Minute, "30 minutes"},
		{"en", time.Minute, "1 minute"},
		{"en", 20 * time.Second, "1 minute"},
		{"en", time.Hour, "1 hour"},
		{"en", 2 * time.Hour, "2 hours"},
		{"en", 90 * time.Minute, "1 hour 30 minutes"},
		{"zh-Hans", 30 * time.Minute, "30 分钟"},      // i18n-ignore: the zh-Hans catalog's words
		{"zh-Hans", 90 * time.Minute, "1 小时 30 分钟"}, // i18n-ignore: the zh-Hans catalog's words
		{"ja", 30 * time.Minute, "30 分"},            // i18n-ignore: the ja catalog's words
		{"ja", 2 * time.Hour, "2 時間"},               // i18n-ignore: the ja catalog's words
	}
	for _, c := range waits {
		if got := WaitWords(c.lang, c.d); got != c.want {
			t.Errorf("%s %v: %q, want %q", c.lang, c.d, got, c.want)
		}
	}
	for lang, want := range map[i18n.Lang]string{
		"en":      "Still queued after 30 minutes of waiting, so the start is given up. Last reason: box is busy.",
		"zh-Hans": "排队等待超过 30 分钟 仍未启动，放弃本次启动。最后一次原因：box is busy.",    // i18n-ignore: the zh-Hans catalog's sentence
		"ja":      "30 分 待っても開始できなかったため、開始を中止します。最後の理由：box is busy.", // i18n-ignore: the ja catalog's sentence
	} {
		got := i18n.T(lang, "assistant-tasks.admission_queue_timeout", i18n.Args{"limit": WaitWords(lang, 30*time.Minute), "reason": "box is busy."})
		if got != want {
			t.Errorf("%s:\n got %q\nwant %q", lang, got, want)
		}
	}
}

// The task page's start failure: the code (the plan task's, else its words'), the computer, Retry where it helps, and
// the suggested launchers only while the start stays failed.
func TestOfGoesOutAsTheTaskPageReadsIt(t *testing.T) {
	f, with := Of("directory /code/app does not exist", "", map[string]string{"launcher": "work"}, "box", []string{"claude"}, true, true)
	raw, _ := json.Marshal(f)
	if string(raw) != `{"code":"directory_missing","args":{"directory":"/code/app","launcher":"work"},"machine":"box","retry":false}` || len(with) != 1 {
		t.Fatalf("missing directory: %s %v", raw, with)
	}
	f, with = Of("the disk is full", "", nil, "", []string{"claude"}, false, true)
	if raw, _ = json.Marshal(f); string(raw) != `{"retry":false}` || with != nil {
		t.Fatalf("a cancelled start: %s %v", raw, with)
	}
}

// checks are launcher checks in a test: when each machine/launcher was last found signed in.
type checks map[string]time.Time

func (c checks) SignedInSince(_ context.Context, machine, launcher string, since time.Time) bool {
	at, ok := c[machine+"/"+launcher]
	return ok && !at.Before(since)
}

// A start refused as signed out offers Retry once the hub's check found that launcher signed in there after the
// failure (#24471); an older check, another launcher, another code or a cancelled start do not.
func TestSignedInAgainOffersRetry(t *testing.T) {
	failedAt := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	signedOut := func(code string, failed bool) *Failure {
		f, _ := Of("x", code, map[string]string{"launcher": "claude"}, "Mac Studio", nil, failed, true)
		return f
	}
	retry := func(f *Failure) string {
		raw, _ := json.Marshal(f)
		return string(raw)
	}
	after := checks{"m1/claude": failedAt.Add(time.Minute)}
	if got := retry(signedOut(proto.CodeClaudeNotLoggedIn, true).SignedInAgain(t.Context(), after, "m1", &failedAt)); !strings.Contains(got, `"retry":true`) {
		t.Fatalf("signed in after the failure: %s", got)
	}
	if got := retry(signedOut(proto.CodeCodexNotLoggedIn, true).SignedInAgain(t.Context(), after, "m1", &failedAt)); !strings.Contains(got, `"retry":true`) {
		t.Fatalf("codex signed in after the failure: %s", got)
	}
	for name, c := range map[string]struct {
		f       *Failure
		records checks
		machine string
	}{
		"an older check":      {signedOut(proto.CodeClaudeNotLoggedIn, true), checks{"m1/claude": failedAt.Add(-time.Minute)}, "m1"},
		"another computer":    {signedOut(proto.CodeClaudeNotLoggedIn, true), after, "m2"},
		"another code":        {signedOut(DirectoryMissing, true), after, "m1"},
		"a cancelled start":   {signedOut(proto.CodeClaudeNotLoggedIn, false), after, "m1"},
		"no computer on file": {signedOut(proto.CodeClaudeNotLoggedIn, true), after, ""},
	} {
		if got := retry(c.f.SignedInAgain(t.Context(), c.records, c.machine, &failedAt)); !strings.Contains(got, `"retry":false`) {
			t.Errorf("%s: %s", name, got)
		}
	}
	if got := (*Failure)(nil).SignedInAgain(t.Context(), after, "m1", &failedAt); got != nil {
		t.Fatalf("no start failure: %+v", got)
	}
}

func TestAdmissionQueueClaimRecoverableAndExpiry(t *testing.T) {
	// Ordinary and budget-paused queue claims (special=false, noReplay=false) recover cleanly across restarts.
	if !AdmissionQueueClaimRecoverable(true, false, false) {
		t.Fatal("claimed non-special replayable queue entry must be recoverable after restart")
	}
	if AdmissionQueueClaimRecoverable(false, false, false) {
		t.Fatal("unclaimed entry must not be reported as stale claim")
	}
	if AdmissionQueueClaimRecoverable(true, true, false) {
		t.Fatal("specialized queue claim must remain untouched")
	}
	if AdmissionQueueClaimRecoverable(true, false, true) {
		t.Fatal("no-replay queue claim must remain untouched")
	}
}
