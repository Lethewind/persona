//go:build !node_shard || node_claude

package node

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	"github.com/nwverse/persona/server/internal/proto"
)

// The stable start refusal code for a terminal Claude launcher whose authoritative `claude auth status --json`
// answer is loggedIn:false. It is intentionally distinct from a turn's generic not_logged_in: the start never opened
// a pane or delivered the first message, and the client can offer sign-in or another signed-in launcher.
const claudeStartNotLoggedInCode = "claude_not_logged_in"

// Tests start Claude with its sign-in not known, which the gate lets through, unless one answers the gate itself
// (fakeClaudeStartAuth). The probe would otherwise ask whatever Claude Code the machine's login shell finds (a login
// profile can put it ahead of a test's fake CLI), and under herdrNode's empty CLAUDE_CONFIG_DIR that one reads a
// profile of its own that is never signed in: every start was refused on a machine with Claude Code installed and let
// through on one without (#23212). What the probe answers for each CLI state is claudeauth_test.go's. The universal
// unknown-answer default for claudeStartAuthOf is installed by the untagged testkit_node_shard_test.go init so every
// shard binary gets it; fakeClaudeStartAuth overrides it per test.

// claudeStartAuthAsk is one question the start gate asked: the launcher, and the profile the start pinned.
type claudeStartAuthAsk struct {
	launcher  string
	configDir string
}

// claudeSignedOut is the probe's authoritative signed-out answer.
var claudeSignedOut = proto.ClaudeAuthStatus{State: proto.ClaudeNotLoggedIn, AuthMethod: "none", APIProvider: "firstParty"}

// fakeClaudeStartAuth answers the start gate's sign-in questions with st and err for this test; asked returns what
// the gate asked so far.
func fakeClaudeStartAuth(t *testing.T, st proto.ClaudeAuthStatus, err error) (asked func() []claudeStartAuthAsk) {
	t.Helper()
	var mu sync.Mutex
	var seen []claudeStartAuthAsk
	old := claudeStartAuthOf
	claudeStartAuthOf = func(_ *Node, _ context.Context, launcher string, o claudeAuthOpts) (proto.ClaudeAuthStatus, error) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, claudeStartAuthAsk{launcher: launcher, configDir: o.configDir})
		return st, err
	}
	t.Cleanup(func() { claudeStartAuthOf = old })
	return func() []claudeStartAuthAsk {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

// wantClaudeStartAsked fails t unless the gate asked about launcher, with no pinned profile.
func wantClaudeStartAsked(t *testing.T, asked func() []claudeStartAuthAsk, launcher string) {
	t.Helper()
	if got := asked(); len(got) == 0 || got[0] != (claudeStartAuthAsk{launcher: launcher}) {
		t.Fatalf("the gate asked %+v, want launcher %q with no pinned profile first", got, launcher)
	}
}

// A plain default Claude profile that is signed out must be refused before the start opens a tab, types the launch
// command, or sends the first prompt. The probe is the same zero-model status command the launcher health check uses.
func TestClaudeStartSignedOutGateBeforeTabAndFirstPrompt(t *testing.T) {
	asked := fakeClaudeStartAuth(t, claudeSignedOut, nil)
	fakeClaudeHomeBash(t, `case " $* " in
  *" auth status "*) echo '{"loggedIn":false,"authMethod":"none","apiProvider":"firstParty"}'; exit 1 ;;
  *" --version"*) echo '2.1.308' ;;
esac
`)
	n, f, cwd := herdrNode(t)
	n.claudeV.set("2.1.308")
	// The gate returns before readiness; these keep the pre-fix path from waiting minutes in the RED run.
	n.claudeStart = 100 * time.Millisecond
	n.claudeReady = 100 * time.Millisecond
	startHerdr(f, "w1:p2", proto.StatusIdle)

	_, err := request(t, n, "session.start", map[string]any{
		"session_id":   "11111111-2222-4333-8444-555555555555",
		"cwd":          cwd,
		"workspace_id": "w1",
		"launcher":     "claude",
		"agent_type":   "claude",
		"prompt":       "do the task",
	})
	if err == nil {
		t.Fatal("session.start accepted a signed-out Claude launcher")
	}
	wantClaudeStartAsked(t, asked, "claude")
	code, data := refusalOf(t, err)
	if code != claudeStartNotLoggedInCode {
		t.Fatalf("refusal code = %q, want %q (error: %v)", code, claudeStartNotLoggedInCode, err)
	}
	if msg := err.Error(); !strings.Contains(msg, "claude auth login") || !strings.Contains(msg, "claude") {
		t.Fatalf("refusal does not name the launcher and sign-in command: %q", msg)
	}
	if data["delivered"] != "none" || data["retryable"] != false || data["launcher"] != "claude" {
		t.Fatalf("refusal data = %#v, want delivered=none retryable=false launcher=claude", data)
	}
	if drove := f.trace("pane.send_input", "pane.send_keys", "agent.prompt"); len(drove) != 0 {
		t.Fatalf("the signed-out start drove the terminal:\n  %s", strings.Join(drove, "\n  "))
	}
	if tabs := f.trace("tab.create", "workspace.create", "pane.create"); len(tabs) != 0 {
		t.Fatalf("the signed-out start opened a terminal tab:\n  %s", strings.Join(tabs, "\n  "))
	}
}

// The Allow All restart path quits the running Claude before resuming it with --resume and
// --permission-mode bypassPermissions. A signed-out profile must be refused before that quit, so the
// existing session is not destroyed and the resumed process never receives the queued first message.
func TestClaudeStartSignedOutGateBlocksAllowAllRestartBeforeQuit(t *testing.T) {
	asked := fakeClaudeStartAuth(t, claudeSignedOut, nil)
	fakeClaudeHomeBash(t, `case " $* " in
  *" auth status "*) echo '{"loggedIn":false,"authMethod":"none","apiProvider":"firstParty"}'; exit 1 ;;
  *" --version"*) echo '2.1.308' ;;
esac
`)
	n, f, _, cwd, _ := switchNode(t, proto.StatusIdle, nil)
	knownProcess(t, n, 4101)
	quitsToShell(f, cwd)

	// Signed in when it was picked, signed out by the time its turn comes.
	events := modeRestartEvents(t, n)
	n.books().Switches().Restarts().Set(sidA, proto.ModeBypass, time.Now(), switchflow.NewProcess(4101, "linux:4101", "", 0))
	n.switching().TryRestart(sidA)
	if e := outcome(t, events, proto.ModeRestartFailed); e.Reason != proto.ModeRestartReasonClaudeNotLoggedIn {
		t.Fatalf("restart ended as %+v", e)
	}
	err := claudeCLI{plainCLI{n}}.SignedIn(context.Background(), sidA, "claude")
	if err == nil {
		t.Fatal("Allow All restart accepted a signed-out Claude profile")
	}
	wantClaudeStartAsked(t, asked, "claude")
	code, data := refusalOf(t, err)
	if code != claudeStartNotLoggedInCode {
		t.Fatalf("restart refusal code = %q, want %q (error: %v)", code, claudeStartNotLoggedInCode, err)
	}
	if msg := err.Error(); !strings.Contains(msg, "claude auth login") || !strings.Contains(msg, "claude") {
		t.Fatalf("restart refusal does not name the launcher and sign-in command: %q", msg)
	}
	if data["delivered"] != "none" || data["retryable"] != false || data["launcher"] != "claude" {
		t.Fatalf("restart refusal data = %#v, want delivered=none retryable=false launcher=claude", data)
	}
	if keys := f.trace("pane.send_keys"); len(keys) != 0 {
		t.Fatalf("the signed-out restart quit the running agent before the gate:\n  %s", strings.Join(keys, "\n  "))
	}
	if typed := restartTyped(f); typed != "" {
		t.Fatalf("the signed-out restart typed a resume command: %q", typed)
	}
	if drove := f.trace("pane.send_input", "pane.send_text", "agent.prompt"); len(drove) != 0 {
		t.Fatalf("the signed-out restart drove the terminal:\n  %s", strings.Join(drove, "\n  "))
	}
	if tabs := f.trace("tab.create", "workspace.create", "pane.create", "tab.close", "pane.close"); len(tabs) != 0 {
		t.Fatalf("the signed-out restart changed terminal tabs:\n  %s", strings.Join(tabs, "\n  "))
	}
}

// Picking Allow All for a running Claude whose profile the probe authoritatively reports signed out must answer
// session.modes with the structured sign-in refusal synchronously, before the restart is queued: no waiting restart
// row, no BypassPending row, no Ctrl+C and no resumed command. The later async restart gate stays as a race defense.
func TestClaudeStartSignedOutGateBlocksAllowAllPickBeforeQueue(t *testing.T) {
	asked := fakeClaudeStartAuth(t, claudeSignedOut, nil)
	fakeClaudeHomeBash(t, `case " $* " in
  *" auth status "*) echo '{"loggedIn":false,"authMethod":"none","apiProvider":"firstParty"}'; exit 1 ;;
  *" --version"*) echo '2.1.308' ;;
esac
`)
	n, f, _, cwd, _ := switchNode(t, proto.StatusIdle, nil)
	knownProcess(t, n, 4101)
	quitsToShell(f, cwd)
	n.claudeV.set("2.1.308")
	n.claudeStart = 100 * time.Millisecond
	n.claudeReady = 100 * time.Millisecond

	err := pick(t, n, map[string]any{"permission_mode": proto.ModeBypass})
	if err == nil {
		t.Fatal("Allow All pick accepted a signed-out Claude profile")
	}
	wantClaudeStartAsked(t, asked, "claude")
	code, data := refusalOf(t, err)
	if code != claudeStartNotLoggedInCode {
		t.Fatalf("refusal code = %q, want %q (error: %v)", code, claudeStartNotLoggedInCode, err)
	}
	if msg := err.Error(); !strings.Contains(msg, "claude auth login") {
		t.Fatalf("refusal does not name the sign-in command: %q", msg)
	}
	if data["delivered"] != "none" || data["retryable"] != false {
		t.Fatalf("refusal data = %#v, want delivered=none retryable=false", data)
	}
	if n.books().Switches().Restarts().Ticket(sidA).Mode() != "" {
		t.Fatal("a restart was queued despite the synchronous signed-out gate")
	}
	if rowOf(t, n, sidA).BypassPending {
		t.Fatal("the session row says an Allow All restart waits")
	}
	if drove := f.trace("pane.send_keys", "pane.send_input", "pane.send_text", "agent.prompt"); len(drove) != 0 {
		t.Fatalf("the pick drove the terminal before the gate:\n  %s", strings.Join(drove, "\n  "))
	}
	if restartTyped(f) != "" {
		t.Fatalf("a resume command was typed: %q", restartTyped(f))
	}
	if tabs := f.trace("tab.create", "workspace.create", "pane.create", "tab.close", "pane.close"); len(tabs) != 0 {
		t.Fatalf("tabs changed before the gate:\n  %q", strings.Join(tabs, "\n  "))
	}
}

// Only an authoritative loggedIn:false answer closes the gate. A healthy login, unreadable JSON or no loggedIn field,
// an old CLI without auth status, a timeout, a launcher that is not Claude Code and a probe that fails must fail open
// so an auth-probe problem cannot block a start that the terminal readiness path can still handle. Which answer the
// probe gives for each of these CLI states is pinned by claudeauth_test.go; this is what the gate does with it.
func TestClaudeStartSignInGateFailsOpenOnUncertainProbe(t *testing.T) {
	unknown := func(reason string) proto.ClaudeAuthStatus {
		return proto.ClaudeAuthStatus{State: proto.ClaudeAuthUnknown, Reason: reason, Version: "2.1.308"}
	}
	tests := []struct {
		name string
		st   proto.ClaudeAuthStatus
		err  error
	}{
		{name: "signed in", st: proto.ClaudeAuthStatus{State: proto.ClaudeLoggedIn, AuthMethod: "api_key_helper", Version: "2.1.308"}},
		{name: "unreadable output or no loggedIn field", st: unknown(proto.ClaudeAuthUnreadable)},
		{name: "old cli without auth status", st: proto.ClaudeAuthStatus{State: proto.ClaudeAuthUnknown, Reason: proto.ClaudeAuthOld, Version: "2.1.30"}},
		{name: "probe timeout", st: unknown(proto.ClaudeAuthTimeout)},
		{name: "not a claude launcher", st: unknown(proto.ClaudeAuthNotClaude)},
		{name: "unknown state", st: proto.ClaudeAuthStatus{State: proto.ClaudeAuthUnknown}},
		{name: "probe error", err: errors.New("unknown launcher")},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			asked := fakeClaudeStartAuth(t, tc.st, tc.err)
			n, _, _ := herdrNode(t)
			if err := n.claudeStartSignInRefusal(context.Background(), "claude", modelExecution{}); err != nil {
				t.Fatalf("the gate refused an uncertain or healthy probe: %v", err)
			}
			wantClaudeStartAsked(t, asked, "claude")
		})
	}
}

// The gate asks about the start's own launcher and the profile the start pinned, and names that profile when it refuses.
func TestClaudeStartSignInGateAsksTheStartsLauncherAndProfile(t *testing.T) {
	asked := fakeClaudeStartAuth(t, claudeSignedOut, nil)
	n, _, home := herdrNode(t)
	profile := filepath.Join(home, "profiles", "work")
	err := n.claudeStartSignInRefusal(context.Background(), "claude-work", modelExecution{ConfigDir: profile})
	if err == nil {
		t.Fatal("the gate let a signed-out pinned profile through")
	}
	if got := asked(); len(got) != 1 || got[0] != (claudeStartAuthAsk{launcher: "claude-work", configDir: profile}) {
		t.Fatalf("the gate asked %+v, want launcher claude-work in %s", got, profile)
	}
	code, data := refusalOf(t, err)
	if code != claudeStartNotLoggedInCode || data["launcher"] != "claude-work" || data["config_dir"] != profile {
		t.Fatalf("refusal = %q %#v, want %q naming launcher claude-work and config_dir %s", code, data, claudeStartNotLoggedInCode, profile)
	}
}

// Resuming a stopped session nothing on this computer names the launcher of (Persona did not start it, no launcher
// matches its process or its transcript's profile) falls back to plain claude. When plain claude is signed out, the
// refusal says the launcher was a guess and names the computer's Claude Code launchers instead of only telling the
// caller to sign plain claude in, which was the wrong remedy for a session that ran on another profile (#30251). A
// start that names plain claude itself keeps the plain sign-in refusal.
func TestClaudeResumeSignedOutOnAGuessedLauncherSaysSo(t *testing.T) {
	asked := fakeClaudeStartAuth(t, claudeSignedOut, nil)
	n, f, home := herdrNode(t)
	n.claudeV.set("2.1.308")
	n.claudeStart = 100 * time.Millisecond
	n.claudeReady = 100 * time.Millisecond
	cwd := mkdir(t, filepath.Join(home, "proj"))
	writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour),
		`{"type":"user","cwd":"`+cwd+`","message":{"role":"user","content":"hi"},"uuid":"u1"}`)
	shellLaunchersOf(t, proto.Launcher{Name: "claude"}, proto.Launcher{Name: "claude-work", ConfigDir: filepath.Join(home, ".claude-work")},
		proto.Launcher{Name: "claude-gw", BaseURL: "https://gw.example.com"}, proto.Launcher{Name: "codex", Agent: "codex"})

	_, err := request(t, n, "session.start", map[string]any{"resume_session_id": sidA, "prompt": "go on", "resume_automatic": true})
	if err == nil {
		t.Fatal("the resume started on a signed-out plain claude")
	}
	wantClaudeStartAsked(t, asked, "claude")
	code, data := refusalOf(t, err)
	if code != claudeStartNotLoggedInCode {
		t.Fatalf("refusal code = %q, want %q (error: %v)", code, claudeStartNotLoggedInCode, err)
	}
	msg := err.Error()
	for _, want := range []string{"no record of the launcher", "tried plain `claude`", "Nothing was started", "launchers here: claude-gw, claude-work", "claude auth login"} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal %q does not say %q", msg, want)
		}
	}
	if launchers, _ := data["launchers"].([]any); data["launcher_guessed"] != true || len(launchers) != 2 || launchers[0] != "claude-gw" || launchers[1] != "claude-work" {
		t.Errorf("refusal data = %#v, want launcher_guessed and the two Claude Code launchers", data)
	}
	if drove := f.trace("pane.send_input", "pane.send_keys", "agent.prompt", "tab.create", "pane.create"); len(drove) != 0 {
		t.Fatalf("the refused resume drove the terminal:\n  %s", strings.Join(drove, "\n  "))
	}

	_, err = request(t, n, "session.start", map[string]any{"resume_session_id": sidA, "launcher": "claude", "prompt": "go on", "resume_automatic": true})
	if _, data := refusalOf(t, err); data["launcher_guessed"] != nil || strings.Contains(err.Error(), "no record of the launcher") {
		t.Errorf("a resume that named plain claude = %v %#v, want the plain sign-in refusal", err, data)
	}
}
