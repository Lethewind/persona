package codexstart_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

const testHookVar = "PERSONA_LAUNCH_EXEC_HOOK"

// fakeBoundary has a launch-exec hook that must not run, or none, and no sandbox.
type fakeBoundary struct{ hooked, called bool }

func (b *fakeBoundary) HookVar([]string) string {
	if b.hooked {
		return testHookVar
	}
	return ""
}

func (b *fakeBoundary) Hook(context.Context, string, []string, []string) (string, []string, []string, bool, error) {
	b.called = true
	return "", nil, nil, false, errors.New("hook must not run with a reporting token")
}

func (*fakeBoundary) Sandbox(_, run, env []string) ([]string, []string, sandbox.AgentStatus) {
	return run, env, sandbox.AgentStatus{State: sandbox.AgentOff}
}

// launchFile takes f through every step before its command. nativeProgram is the program in Herdr App.
func launchFile(f codexstart.StartFile, nativeProgram string) (*codexstart.Launch, error) {
	l, err := codexstart.Enter(f, true, "HERDR_AGENT")
	if err != nil {
		return nil, err
	}
	if err := l.TakeAssignments(); err != nil {
		return nil, err
	}
	if err := l.Resolve(codexstart.LoginShell{}, func(string) string { return nativeProgram }); err != nil {
		return nil, err
	}
	l.KeepOwnProcess(func([]string) bool { return false })
	return l, l.AddMessage(func(context.Context, []string, []string, string, string) error { return nil })
}

// probedCodex is a codex that notes when it runs.
func probedCodex(t *testing.T) (dir string, ran func() bool) {
	t.Helper()
	dir = t.TempDir()
	mark := filepath.Join(dir, "ran")
	fakeexe.Write(t, filepath.Join(dir, "codex"), "#!/bin/sh\n: > '"+filepath.ToSlash(mark)+"'\necho --no-daemon\n")
	return dir, func() bool { _, err := os.Stat(mark); return err == nil }
}

func refusedForHook(err error) bool {
	var startErr *codexstart.ReadonlyReportStartError
	return errors.As(err, &startErr) && startErr.Reason() == "launch_hook_active"
}

func TestExecWithHookRefusesReadonlyReportToken(t *testing.T) {
	entry := nodeclient.ReadonlyReportTokenEnv + "=" + strings.Repeat("a", 64)
	base := []string{"PATH=/usr/bin", testHookVar + "=/opt/hooks/launch-hook"}
	for _, tc := range []struct {
		name          string
		env, explicit []string
	}{
		{"inherited environment", append(base[:len(base):len(base)], entry), nil},
		{"start file explicit environment", base, []string{entry}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, ran := probedCodex(t)
			b := &fakeBoundary{hooked: true}
			_, _, _, _, err := codexstart.ExecWithHook(t.Context(), filepath.Join(dir, "codex"), []string{"codex"}, tc.env, tc.explicit, codexstart.LoginShell{}, b)
			if !refusedForHook(err) {
				t.Fatalf("ExecWithHook error = %v, want ReadonlyReportStartError(launch_hook_active)", err)
			}
			if b.called {
				t.Fatal("external launch hook received the launch environment")
			}
			if ran() {
				t.Fatal("Codex probe ran before refusing the token-bearing launch")
			}
		})
	}
}

func TestLaunchRefusesReadonlyReportTokenBeforeLaunchHook(t *testing.T) {
	dir, ran := probedCodex(t)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	l, err := launchFile(codexstart.StartFile{Argv: []string{"codex", "--version"}, ReadonlyReportToken: strings.Repeat("b", 64)}, "")
	if err != nil {
		t.Fatal(err)
	}
	b := &fakeBoundary{hooked: true}
	if _, _, _, err := l.Command(codexstart.LoginShell{}, b, codexstart.CheckCommandLine, nil); !refusedForHook(err) {
		t.Fatalf("Command error = %v, want ReadonlyReportStartError(launch_hook_active)", err)
	}
	if b.called {
		t.Fatal("external launch hook ran for a token-bearing start file")
	}
	if ran() {
		t.Fatal("Codex probe ran for a token-bearing start file")
	}
}
