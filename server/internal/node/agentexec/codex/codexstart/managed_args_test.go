package codexstart

import (
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

var testCodexValueFlags = map[string]bool{
	"-m": true, "--model": true, "-c": true, "--config": true,
	"-p": true, "--profile": true, "-s": true, "--sandbox": true,
	"-a": true, "--ask-for-approval": true, "-C": true, "--cd": true,
}

func TestMergeManagedArgsBeforeDashDash(t *testing.T) {
	reportArgs := []string{
		"-c", `mcp_servers.persona_reports.command="/usr/local/bin/personad"`,
		"-c", `mcp_servers.persona_reports.args=["mcp"]`,
	}

	t.Run("managed separator with caller flags and prompt", func(t *testing.T) {
		launchArgs := []string{"codex", "-m", "gpt-x", "--"}
		caller := append(slices.Clone(reportArgs), "--", "Inspect the repo")
		got := MergeManagedArgs(launchArgs, caller, testCodexValueFlags)
		want := []string{
			"codex", "-m", "gpt-x",
			"-c", `mcp_servers.persona_reports.command="/usr/local/bin/personad"`,
			"-c", `mcp_servers.persona_reports.args=["mcp"]`,
			"--", "Inspect the repo",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("managed separator with managed prompt suffix and caller flags", func(t *testing.T) {
		launchArgs := []string{"codex", "-m", "gpt-x", "--", "--model", "prompt-word"}
		caller := append(slices.Clone(reportArgs), "--", "user prompt")
		got := MergeManagedArgs(launchArgs, caller, testCodexValueFlags)
		want := []string{
			"codex", "-m", "gpt-x",
			"-c", `mcp_servers.persona_reports.command="/usr/local/bin/personad"`,
			"-c", `mcp_servers.persona_reports.args=["mcp"]`,
			"--", "--model", "prompt-word", "user prompt",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("managed separator with caller flags only (waiting start)", func(t *testing.T) {
		launchArgs := []string{"codex", "--"}
		got := MergeManagedArgs(launchArgs, reportArgs, testCodexValueFlags)
		want := append(append([]string{"codex"}, reportArgs...), "--")
		if !slices.Equal(got, want) {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("managed separator with caller flags plus positional without caller separator", func(t *testing.T) {
		launchArgs := []string{"codex", "--"}
		caller := []string{"-c", "sandbox_mode=\"read-only\"", "--oss", "Inspect the repo"}
		got := MergeManagedArgs(launchArgs, caller, testCodexValueFlags)
		want := []string{"codex", "-c", "sandbox_mode=\"read-only\"", "--oss", "--", "Inspect the repo"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("caller separator prevents prompt flag words from moving before separator", func(t *testing.T) {
		launchArgs := []string{"codex", "--"}
		caller := []string{"--", "-c", "not-a-flag"}
		got := MergeManagedArgs(launchArgs, caller, testCodexValueFlags)
		want := []string{"codex", "--", "-c", "not-a-flag"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("no managed separator preserves caller args verbatim", func(t *testing.T) {
		launchArgs := []string{"codex", "-m", "gpt-x"}
		caller := append(slices.Clone(reportArgs), "--", "Inspect")
		got := MergeManagedArgs(launchArgs, caller, testCodexValueFlags)
		want := append(slices.Clone(launchArgs), caller...)
		if !slices.Equal(got, want) {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("trailing value flag without value does not panic", func(t *testing.T) {
		launchArgs := []string{"codex", "--"}
		got := MergeManagedArgs(launchArgs, []string{"-c"}, testCodexValueFlags)
		want := []string{"codex", "-c", "--"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
}

func TestBuildManagedLaunchArgvDashPrefixedPromptInjection(t *testing.T) {
	prompts := []string{
		"-m",
		"--model=evil-model",
		"--yolo",
		"--dangerously-bypass-approvals-and-sandbox",
		"-c",
		"--version",
		"--help",
		"--",
	}
	reportArgs := []string{"-c", `sandbox_mode="read-only"`}
	for _, prompt := range prompts {
		t.Run("managed_separator/"+prompt, func(t *testing.T) {
			caller := append(slices.Clone(reportArgs), "--", prompt)
			got := BuildManagedLaunchArgv(
				"codex", caller, []string{"--"}, "", "default-model",
				func(argv []string) []string { return argv },
				nil,
				func([]string) []string { return nil },
				testCodexValueFlags,
				nil,
			)
			want := []string{"codex", "-m", "default-model", "-c", `sandbox_mode="read-only"`, "--", prompt}
			if !slices.Equal(got, want) {
				t.Fatalf("BuildManagedLaunchArgv = %q, want %q", got, want)
			}
			// BypassArgs must not treat a dash-prefixed prompt after "--" as an existing bypass flag.
			bypassed := BypassArgs(got, testCodexValueFlags)
			wantBypass := []string{"codex", "-m", "default-model", "-c", `sandbox_mode="read-only"`, "--dangerously-bypass-approvals-and-sandbox", "--", prompt}
			if !slices.Equal(bypassed, wantBypass) {
				t.Fatalf("BypassArgs = %q, want %q", bypassed, wantBypass)
			}
		})

		t.Run("managed_no_separator/"+prompt, func(t *testing.T) {
			caller := append(slices.Clone(reportArgs), "--", prompt)
			got := BuildManagedLaunchArgv(
				"codex", caller, []string{"-m", "launcher-model"}, "", "default-model",
				func(argv []string) []string { return argv },
				nil,
				func([]string) []string { return nil },
				testCodexValueFlags,
				nil,
			)
			want := []string{"codex", "-m", "launcher-model", "-c", `sandbox_mode="read-only"`, "--", prompt}
			if !slices.Equal(got, want) {
				t.Fatalf("BuildManagedLaunchArgv = %q, want %q", got, want)
			}
		})
	}
}

func TestRapidMergeManagedArgsSeparatorInvariant(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		managedOpts := rapid.SliceOfN(rapid.SampledFrom([]string{"--oss", "--no-daemon", "-m=gpt-x"}), 0, 3).Draw(t, "managedOpts")
		managedPrompt := rapid.SliceOfN(rapid.SampledFrom([]string{"-c", "promptA", "--model", "wordB"}), 0, 3).Draw(t, "managedPrompt")
		launchArgs := append([]string{"codex"}, managedOpts...)
		launchArgs = append(launchArgs, "--")
		launchArgs = append(launchArgs, managedPrompt...)

		nFlags := rapid.IntRange(0, 4).Draw(t, "nFlags")
		var callerOpts []string
		for range nFlags {
			if rapid.Bool().Draw(t, "pairFlag") {
				flag := rapid.SampledFrom([]string{"-c", "--config", "-m", "-s"}).Draw(t, "flag")
				val := rapid.SampledFrom([]string{"mcp_servers.persona_reports.command=\"/bin/p\"", "sandbox_mode=\"read-only\"", "gpt-5"}).Draw(t, "val")
				callerOpts = append(callerOpts, flag, val)
			} else {
				callerOpts = append(callerOpts, rapid.SampledFrom([]string{"--oss", "--no-daemon", "-c=foo=1"}).Draw(t, "singleFlag"))
			}
		}
		callerPrompt := rapid.SliceOfN(rapid.SampledFrom([]string{"hello", "-c", "--model", "world"}), 0, 3).Draw(t, "callerPrompt")
		withCallerSep := rapid.Bool().Draw(t, "withCallerSep")
		var caller []string
		if withCallerSep {
			caller = append(append(slices.Clone(callerOpts), "--"), callerPrompt...)
		} else {
			// Without caller "--", positional words must not start with "-".
			pos := rapid.SliceOfN(rapid.SampledFrom([]string{"hello", "world", "resume"}), 0, 3).Draw(t, "pos")
			callerPrompt = pos
			caller = append(slices.Clone(callerOpts), pos...)
		}

		got := MergeManagedArgs(launchArgs, caller, testCodexValueFlags)
		sep := slices.Index(got, "--")
		if sep < 0 {
			t.Fatalf("separator lost: got=%q", got)
		}
		before := got[:sep]
		after := got[sep+1:]
		wantBefore := append(append([]string{"codex"}, managedOpts...), callerOpts...)
		wantAfter := append(slices.Clone(managedPrompt), callerPrompt...)
		if !slices.Equal(before, wantBefore) {
			t.Fatalf("before separator = %q, want %q", before, wantBefore)
		}
		if !slices.Equal(after, wantAfter) {
			t.Fatalf("after separator = %q, want %q", after, wantAfter)
		}
		if withCallerSep && slices.Contains(after, "--") && !slices.Contains(wantAfter, "--") {
			t.Fatalf("duplicate separator leaked into prompt: %q", got)
		}
		for _, tok := range callerOpts {
			if strings.HasPrefix(tok, "mcp_servers.persona_reports.") && !slices.Contains(before, tok) {
				t.Fatalf("reporting option %q moved after separator: %q", tok, got)
			}
		}
	})
}
