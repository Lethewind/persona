//go:build !node_shard || node_claude

package node

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// A Claude Persona started in an explicit permission mode resumes in it after a herdr restart (#18250): before, the
// resume command carried no --permission-mode and a bypassPermissions Agent came back in its profile's default.
func TestClaudeResumeArgvKeepsPermissionMode(t *testing.T) {
	n, home := testNode(t)
	n.dir = filepath.Join(home, ".persona")
	for _, tc := range []struct {
		name           string
		mode, planThen string
		want           string
	}{
		{"bypass", proto.ModeBypass, "", " --resume " + startID + " --permission-mode bypassPermissions"},
		{"acceptEdits", "acceptEdits", "", " --resume " + startID + " --permission-mode acceptEdits"},
		{"plan then bypass", proto.ModePlan, proto.ModeBypass, " --resume " + startID + " --permission-mode plan --allow-dangerously-skip-permissions"},
		{"plan then acceptEdits", proto.ModePlan, "acceptEdits", " --resume " + startID + " --permission-mode plan --settings"},
		{"no mode", "", "", " --resume " + startID + " --settings"},
	} {
		argv, ok := n.claudeResumeArgv(claudeLaunch{Launcher: "claude", Settings: "/s.json", Mode: tc.mode, PlanThen: tc.planThen}, startID)
		if !ok || !strings.Contains(argv[1], tc.want) {
			t.Errorf("%s: argv %q, want it to contain %q", tc.name, argv, tc.want)
		}
		if tc.mode == "" && strings.Contains(argv[1], "--permission-mode") {
			t.Errorf("%s: a mode no one picked: %q", tc.name, argv)
		}
	}
	for _, bad := range []claudeLaunch{{Launcher: "claude", Mode: "bypassPermissions; id"}, {Launcher: "claude", Mode: "plan", PlanThen: "x y"}} {
		if argv, ok := n.claudeResumeArgv(bad, startID); ok {
			t.Errorf("unknown mode %+v accepted: %q", bad, argv)
		}
	}
}

// backfillMode: a Claude's mode only from an explicit record; an empty, legacy or default-less record never escalates.
func TestClaudeBackfillMode(t *testing.T) {
	for _, tc := range []struct {
		kind string
		st   sessionState
		want string
	}{
		{"claude", sessionState{AppMode: proto.ModeBypass, AppModeExplicit: true}, proto.ModeBypass},
		{"", sessionState{AppMode: "acceptEdits", AppModeExplicit: true}, "acceptEdits"},
		{"claude", sessionState{AppMode: proto.ModeBypass}, ""}, // legacy, not explicit
		{"claude", sessionState{AppModeExplicit: true}, ""},
		{"claude", sessionState{AppMode: "bogus", AppModeExplicit: true}, ""},
		{agyAgent, sessionState{AppMode: proto.ModeBypass}, proto.ModeBypass}, // agy as before (#13910)
		{"codex", sessionState{AppMode: proto.ModeBypass, AppModeExplicit: true}, ""},
		{piAgent, sessionState{AppMode: proto.ModeBypass, AppModeExplicit: true}, ""},
	} {
		if got := backfillMode(tc.kind, tc.st); got != tc.want {
			t.Errorf("backfillMode(%q, %+v) = %q, want %q", tc.kind, tc.st, got, tc.want)
		}
	}
	if got := backfillPlanThen("codex", sessionState{PlanThen: proto.ModeBypass}); got != "" {
		t.Errorf("backfillPlanThen(codex) = %q", got)
	}
}

// After a node restart (n.launches empty), a running Persona Claude gets its resume command with the explicit mode it
// was started in; a legacy record without the explicit flag and the user's own claude get none.
func TestRunningPersonaClaudeResumesInItsMode(t *testing.T) {
	for _, tc := range []struct {
		name string
		st   sessionState
		want string
	}{
		{"explicit bypass", sessionState{AppMode: proto.ModeBypass, AppModeExplicit: true}, "--resume " + startID + " --permission-mode bypassPermissions"},
		{"explicit plan then bypass", sessionState{AppMode: proto.ModePlan, AppModeExplicit: true, PlanThen: proto.ModeBypass},
			"--resume " + startID + " --permission-mode plan --allow-dangerously-skip-permissions"},
		{"legacy bypass", sessionState{AppMode: proto.ModeBypass}, "--resume " + startID},
		{"no mode", sessionState{}, "--resume " + startID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, home := herdrNode(t)
			st := tc.st
			st.Pane, st.Launcher, st.Cwd, st.StartedAt = "w1:p2", "work_claude", home, time.Now()
			n.state.put(startID, st)
			f.reply("session.snapshot", snapshot(nil, nil, []any{
				claudeAgent(startID, proto.StatusIdle, "w1:p2", "w1:t2", "w1", home, ""),
				claudeAgent(sidB, proto.StatusIdle, "w1:p3", "w1:t3", "w1", home, ""), // the user's own
			}, nil))
			listSessions(t, n)
			waitCalls(t, f, "pane.report_agent_session", 1)
			waitReports(n, "w1:p2")
			reports := f.trace("pane.report_agent_session")
			if len(reports) != 1 || !strings.Contains(reports[0], `"pane_id":"w1:p2"`) ||
				!strings.Contains(reports[0], jsonPrefix(inAgentEnv(n.dir, "HERDR_AGENT=claude work_claude "+tc.want+" --settings", dquote))) {
				t.Fatalf("reports %v, want %q", reports, tc.want)
			}
			if !tc.st.AppModeExplicit && strings.Contains(reports[0], "--permission-mode") {
				t.Fatalf("a record without an explicit mode resumed in one: %v", reports)
			}
		})
	}
}

// The resume command follows the mode the Agent runs in: the owner's pick from Persona, and what a hook reports after
// shift+tab or an approved plan. A hook never gives a mode to a Claude started without one.
func TestClaudeResumeFollowsItsMode(t *testing.T) {
	n, f, home := herdrNode(t)
	launch := n.hosts.Get(host.Herdr).(*herdrHost)
	n.state.put(startID, sessionState{Pane: "w1:p2", Launcher: "work_claude", Cwd: home, StartedAt: time.Now(), AppMode: proto.ModeBypass, AppModeExplicit: true})
	spec := claudeLaunch{Launcher: "work_claude", Settings: filepath.Join(personaDir(home), "claude-settings.json"), Mode: proto.ModeBypass}
	n.holdResume(context.Background(), launch, "w1:p2", startID, spec)
	waitCalls(t, f, "pane.report_agent_session", 1)
	waitReports(n, "w1:p2")
	if got := f.trace("pane.report_agent_session"); len(got) != 1 || !strings.Contains(got[0], "--permission-mode bypassPermissions") {
		t.Fatalf("start report %v", got)
	}

	f.reset()
	n.followClaudeResumeMode(startID, proto.ModeBypass, false) // the same mode: nothing to say
	waitReports(n, "w1:p2")
	if got := f.trace("pane.report_agent_session"); len(got) != 0 {
		t.Fatalf("reported the same mode again: %v", got)
	}
	n.followClaudeResumeMode(startID, "acceptEdits", false) // shift+tab at the computer, seen by a hook
	waitCalls(t, f, "pane.report_agent_session", 1)
	waitReports(n, "w1:p2")
	if got := f.trace("pane.report_agent_session"); len(got) != 1 || !strings.Contains(got[0], "--permission-mode acceptEdits") ||
		strings.Contains(got[0], "bypassPermissions") {
		t.Fatalf("followed report %v", got)
	}
	if st, _ := n.state.get(startID); st.AppMode != "acceptEdits" || !st.AppModeExplicit {
		t.Fatalf("record %+v, want acceptEdits kept for a node restart", st)
	}
	n.followClaudeResumeMode(startID, "not-a-mode", true)
	n.followClaudeResumeMode(sidB, proto.ModeBypass, true) // no launch of Persona's
	waitReports(n, "w1:p2")
	if got := f.trace("pane.report_agent_session"); len(got) != 1 {
		t.Fatalf("an unknown mode or another session reported: %v", got)
	}

	// A Claude started without a mode: a hook does not give it one, the owner's pick from Persona does.
	const plain = "33333333-2222-4333-8444-555555555555"
	n.state.put(plain, sessionState{Pane: "w1:p4", Launcher: "work_claude", Cwd: home, StartedAt: time.Now()})
	n.holdResume(context.Background(), launch, "w1:p4", plain, claudeLaunch{Launcher: "work_claude", Settings: spec.Settings})
	waitCalls(t, f, "pane.report_agent_session", 2)
	waitReports(n, "w1:p4")
	f.reset()
	n.followClaudeResumeMode(plain, proto.ModeBypass, false)
	waitReports(n, "w1:p4")
	if got := f.trace("pane.report_agent_session"); len(got) != 0 {
		t.Fatalf("a hook escalated a launch without a mode: %v", got)
	}
	if st, _ := n.state.get(plain); st.AppMode != "" || st.AppModeExplicit {
		t.Fatalf("record %+v escalated", st)
	}
	n.followClaudeResumeMode(plain, "acceptEdits", true)
	waitCalls(t, f, "pane.report_agent_session", 1)
	waitReports(n, "w1:p4")
	if got := f.trace("pane.report_agent_session"); len(got) != 1 || !strings.Contains(got[0], "--permission-mode acceptEdits") {
		t.Fatalf("the owner's pick: %v", got)
	}
}

// A terminal Claude's AppMode is only its resume mode: the mode its transcript records wins in the lists; other
// records keep AppMode first as before.
func TestClaudeResumeRecordLeavesTheTranscriptMode(t *testing.T) {
	n, home := testNode(t)
	n.state.put(startID, sessionState{Pane: "w1:p2", Launcher: "work_claude", Cwd: home, AppMode: proto.ModeBypass, AppModeExplicit: true})
	if mode, _ := n.currentModes(startID, quickMeta{mode: "acceptEdits", modeAt: time.Now()}); mode != "acceptEdits" {
		t.Fatalf("mode %q, want the transcript's", mode)
	}
	if mode, _ := n.currentModes(startID, quickMeta{}); mode != proto.ModeBypass {
		t.Fatalf("mode %q with no transcript mode, want the record's", mode)
	}
	n.state.put(sidB, sessionState{Pane: "w1:p3", Launcher: "cx", AppMode: proto.ModeBypass})
	if mode, _ := n.currentModes(sidB, quickMeta{mode: "acceptEdits", modeAt: time.Now()}); mode != proto.ModeBypass {
		t.Fatalf("a non-explicit record's AppMode lost: %q", mode)
	}
}
