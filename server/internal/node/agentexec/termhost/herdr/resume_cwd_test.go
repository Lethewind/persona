package herdr

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
)

// The cd goes OUTSIDE the agent's environment so PERSONA_HOME/HERDR_AGENT/CLAUDE_CONFIG_DIR
// stay bound to claude rather than cd, with zero apostrophes on POSIX/fish/nu shells.
func TestClaudeResumeArgvWithDriftedResumeCwd(t *testing.T) {
	const id = "0d000000-0000-4000-8000-000000000001"
	const agent = `HERDR_AGENT=claude CLAUDE_CONFIG_DIR=/home/me/.claude-qwen4 claude --resume ` + id
	for _, tc := range []struct{ name, shell, cmd, want string }{
		{"bash", "/bin/bash", `unset A && PERSONA_HOME=/home/me/.persona ` + agent, `cd "/home/me/start proj" && unset A && PERSONA_HOME=/home/me/.persona ` + agent},
		{"fish", "/usr/bin/fish", `PERSONA_HOME=/home/me/.persona ` + agent, `cd "/home/me/start proj" && PERSONA_HOME=/home/me/.persona ` + agent},
		{"nu", "/usr/bin/nu", `unset A && PERSONA_HOME=/home/me/.persona ` + agent, `cd "/home/me/start proj"; unset A && PERSONA_HOME=/home/me/.persona ` + agent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			argv, ok := EvalResumeArgv(CdResume("/home/me/start proj", tc.cmd, Dquote, tc.shell))
			if !ok || len(argv) != 2 || argv[0] != "eval" {
				t.Fatalf("argv = %q ok=%v", argv, ok)
			}
			if argv[1] != tc.want {
				t.Fatalf("argv[1] = %q\nwant %q", argv[1], tc.want)
			}
			if strings.Contains(argv[1], "'") {
				t.Fatalf("apostrophe in resume_argv: %q", argv[1])
			}
		})
	}
	if got := CdResume("", "claude", Dquote, "/bin/bash"); got != "claude" {
		t.Errorf("no directory: %q", got)
	}
	// PowerShell cd helper uses Set-Location -LiteralPath ... -ErrorAction Stop.
	if got := CdResume(`C:\start proj`, "claude --resume "+id, Dquote, hostproc.WindowsPowerShellPane); got != `Set-Location -LiteralPath 'C:\start proj' -ErrorAction Stop; claude --resume `+id {
		t.Errorf("powershell cd = %q", got)
	}
}

// fakeReporter is a herdr server that takes resume commands.
type fakeReporter struct {
	server, version string
	reports         []string // pane, agent, reported id
}

func (r *fakeReporter) ServerID(context.Context, host.PaneRef) string      { return r.server }
func (r *fakeReporter) ServerVersion(context.Context, host.PaneRef) string { return r.version }
func (r *fakeReporter) PaneReportResume(_ context.Context, p host.PaneRef, _, agent, id string, _ []string) error {
	r.reports = append(r.reports, p.ID+" "+agent+" "+id)
	return nil
}

// A backfill finds non-default CLAUDE_CONFIG_DIR and drifted ResumeCwd both during
// cold backfill and when an already-held Claude pane later cd's into another directory,
// without re-reporting on steady polls or re-checking unchanged symlinked cwds.
func TestBackfillInfersProfileAndCdOnDriftedCwd(t *testing.T) {
	const (
		idCold  = "0d000000-0000-4000-8000-000000000011"
		idLive  = "0d000000-0000-4000-8000-000000000012"
		start   = "/home/me/start-proj"
		drifted = "/home/me/drifted-proj"
		profile = "/home/me/.claude-qwen4"
	)
	var b LaunchBook
	rep := &fakeReporter{server: "srv-1", version: "0.9.9"}
	look := func(pane, id, cwd string, st BackfillState) *BackfillPlan {
		st.Launcher = "claude"
		p := b.Claim([]ResumeRow{NewResumeRow(host.Agent{Agent: "claude", PaneID: pane, Cwd: cwd}, id, "", st, true)})
		b.Recheck(p, rep)
		return p
	}

	// 1. Cold backfill: the claim says where the pane is, and a second look does not take it again.
	cold := look("w1:p9", idCold, drifted, BackfillState{Cwd: drifted})
	if len(cold.Starts()) != 1 || cold.Starts()[0].Pane() != "w1:p9" || cold.Starts()[0].Cwd() != drifted {
		t.Fatalf("cold backfill = %+v", cold)
	}
	if again := look("w1:p9", idCold, drifted, BackfillState{Cwd: drifted}); !again.Empty() {
		t.Fatalf("a claimed pane was taken again: %+v", again)
	}
	u := cold.Starts()[0]
	spec, whole := u.Launch()
	if whole || spec.ID != idCold {
		t.Fatalf("a Claude's settings are still to be resolved: %+v %v", spec, whole)
	}
	spec.ConfigDir, spec.ResumeCwd = profile, start
	if !b.Resolved(u, spec) {
		t.Fatal("the claimed pane did not move on")
	}

	// 2. Live drift: held in start (no cd), then pane cd's to drifted -> re-reports with cd prefix.
	live := look("w1:p10", idLive, start, BackfillState{ConfigDir: profile, Cwd: start})
	spec, _ = live.Starts()[0].Launch()
	spec.ConfigDir = profile
	b.Resolved(live.Starts()[0], spec)
	b.Report(context.Background(), rep, "w1:p10", spec, []string{"eval", "claude"}, "", t.Logf)
	if len(rep.reports) != 1 || rep.reports[0] != "w1:p10 claude "+idLive {
		t.Fatalf("reports = %q", rep.reports)
	}

	// Unresolved/symlink-equivalent drift is memoized via driftCheckedCwd and does not busy-loop.
	link := look("w1:p10", idLive, "/home/me/start-link", BackfillState{Cwd: start})
	if len(link.Drifted()) != 1 {
		t.Fatalf("first symlink check: %+v", link)
	}
	if _, changed := b.CheckedDrift(link.Drifted()[0], profile, ""); changed {
		t.Fatal("the same directory behind a link is reported again")
	}
	if steady := look("w1:p10", idLive, "/home/me/start-link", BackfillState{Cwd: start}); !steady.Empty() {
		t.Fatalf("steady symlink poll looks again: %+v", steady)
	}

	// Real drift triggers a re-report with the directory, then steady polls stay quiet.
	moved := look("w1:p10", idLive, drifted, BackfillState{Cwd: start})
	if len(moved.Drifted()) != 1 {
		t.Fatalf("drifted pane not found: %+v", moved)
	}
	if spec, changed := b.CheckedDrift(moved.Drifted()[0], profile, start); !changed || spec.ResumeCwd != start {
		t.Fatalf("drifted pane does not resume from its directory: %+v %v", spec, changed)
	}
	if steady := look("w1:p10", idLive, drifted, BackfillState{Cwd: start}); !steady.Empty() {
		t.Fatalf("steady drifted pane looks again: %+v", steady)
	}
}
