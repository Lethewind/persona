package node

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A start that resumes a Claude session that is not running (the app's Resume Session, #4328) keeps what the session
// ran with for what it leaves out, as a message that resumes it does: the launcher, the model picked for that
// launcher, the directory, the modes and the title as the tab's name. What the start says wins, and the model stays
// behind when the start names another launcher. A running session keeps what was asked (start answers it as running).
func TestFillResumeKeepsWhatTheSessionRanWith(t *testing.T) {
	n, f, home := herdrNode(t)
	cwd := mkdir(t, filepath.Join(home, "proj"))
	writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour),
		`{"type":"user","cwd":"`+cwd+`","message":{"role":"user","content":"hi"},"uuid":"u1"}`,
		`{"type":"ai-title","aiTitle":"Relay setup","sessionId":"`+sidA+`"}`)
	n.state.put(sidA, sessionState{Launcher: "cc", Cwd: cwd, Model: "opus", ModelFingerprint: "fp1"})
	n.noteModes(sidA, "plan", "high")

	got := n.fillResume(sidA, resumed{})
	if got.launcher != "cc" || got.cwd != cwd || got.mode != "plan" || got.effort != "high" || got.tab != "Relay setup" {
		t.Errorf("filled = %+v", got)
	}
	if got.execution.Model != "opus" || got.execution.Fingerprint != "fp1" || got.execution.UseEffort {
		t.Errorf("execution = %+v", got.execution)
	}

	asked := resumed{cwd: "/elsewhere", launcher: "cc", mode: "default", effort: "low", tab: "mine",
		execution: modelExecution{Model: "sonnet"}}
	if got := n.fillResume(sidA, asked); got != asked {
		t.Errorf("what the start says = %+v, want %+v", got, asked)
	}
	if got := n.fillResume(sidA, resumed{launcher: "other"}); got.launcher != "other" || got.execution.Model != "" || got.execution.Fingerprint != "" {
		t.Errorf("another launcher = %+v", got)
	}

	f.reply("session.snapshot", snapshot(nil, nil, []any{claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", cwd, "")}, nil))
	listSessions(t, n)
	if got := n.fillResume(sidA, resumed{}); got != (resumed{}) {
		t.Errorf("running = %+v", got)
	}
}

// A stopped session Persona has no launcher on record for (it did not start it, or its record lost the launcher) and
// whose process is gone resumes on the launcher whose config directory holds its transcript, not on plain claude,
// which reads another profile that may not be signed in (#30251). Only a unique Claude launcher counts: with two on
// that directory, none, or a transcript in Claude Code's default profile (which every launcher without a directory
// shares) it is still plain claude, marked as a guess for the sign-in gate. A recorded launcher wins over the profile.
func TestResumeLauncherFromTheTranscriptsProfile(t *testing.T) {
	n, profile := claudeHome(t)
	n.cdirs.scan = func() map[int]procEnv { return nil } // nothing runs: the hub remembers the profile directory
	n.setKnownClaudeDirs([]string{"~/" + mustRel(t, n.home, profile)})
	const (
		inProfile = "bbbbbbbb-0000-0000-0000-000000000002"
		inDefault = "aaaaaaaa-0000-0000-0000-000000000001"
	)
	if p := n.claudeTranscript(inProfile, true); claudeTranscriptProfile(p) != profile {
		t.Fatalf("the profile's transcript is at %q", p)
	}
	work := proto.Launcher{Name: "claude-work", BaseURL: "https://gw.example.com", Model: "m", ConfigDir: profile}
	other := proto.Launcher{Name: "claude-other", ConfigDir: filepath.Join(n.home, "other")}
	codex := proto.Launcher{Name: "codex-work", Agent: "codex", ConfigDir: profile}

	shellLaunchersOf(t, proto.Launcher{Name: "claude"}, work, other, codex)
	launcher, ran := n.resumeLauncher(sessionState{Model: "opus", ModelFingerprint: "fp"}, inProfile, sendOpts{Launcher: "picked"})
	if launcher != "claude-work" || ran.launcherGuessed || ran.Model != "opus" || ran.Fingerprint != "fp" {
		t.Errorf("profile match = %q %+v, want claude-work with the model it ran with, not a guess", launcher, ran)
	}
	if launcher, _ := n.resumeLauncher(sessionState{Launcher: "cc"}, inProfile, sendOpts{}); launcher != "cc" {
		t.Errorf("recorded launcher = %q, want cc", launcher)
	}
	if launcher, ran := n.resumeLauncher(sessionState{}, inDefault, sendOpts{}); launcher != "claude" || !ran.launcherGuessed {
		t.Errorf("default profile = %q guessed=%t, want plain claude marked as a guess", launcher, ran.launcherGuessed)
	}

	shellLaunchersOf(t, proto.Launcher{Name: "claude"}, work, proto.Launcher{Name: "claude-work-2", ConfigDir: profile}, other)
	if launcher, ran := n.resumeLauncher(sessionState{}, inProfile, sendOpts{}); launcher != "claude" || !ran.launcherGuessed {
		t.Errorf("two launchers on the profile = %q guessed=%t, want plain claude marked as a guess", launcher, ran.launcherGuessed)
	}
	if launcher, ran := n.resumeLauncher(sessionState{}, inProfile, sendOpts{Launcher: "picked"}); launcher != "picked" || ran.launcherGuessed {
		t.Errorf("hub's pick = %q guessed=%t, want picked, not a guess", launcher, ran.launcherGuessed)
	}

	shellLaunchersOf(t, proto.Launcher{Name: "claude"}, other, codex)
	if launcher, ran := n.resumeLauncher(sessionState{}, inProfile, sendOpts{}); launcher != "claude" || !ran.launcherGuessed {
		t.Errorf("no Claude launcher on the profile = %q guessed=%t, want plain claude marked as a guess", launcher, ran.launcherGuessed)
	}
	if got := n.claudeLauncherNames(); !slices.Equal(got, []string{"claude-other"}) {
		t.Errorf("Claude launchers here = %q, want only claude-other", got)
	}
}
