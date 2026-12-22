package codexdaemon_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdaemon"
)

func TestBackoffCapsAndJitters(t *testing.T) {
	t.Parallel()
	jitter := func(base time.Duration) time.Duration { return base / 5 }
	if got := codexdaemon.Backoff(1, 10*time.Second, 40*time.Second, jitter); got != 12*time.Second {
		t.Fatalf("fails=1 = %v", got)
	}
	if got := codexdaemon.Backoff(2, 10*time.Second, 40*time.Second, jitter); got != 24*time.Second {
		t.Fatalf("fails=2 = %v", got)
	}
	if got := codexdaemon.Backoff(3, 10*time.Second, 40*time.Second, jitter); got != 48*time.Second {
		t.Fatalf("fails=3 = %v", got)
	}
	if got := codexdaemon.Backoff(6, 10*time.Second, 40*time.Second, jitter); got != 48*time.Second {
		t.Fatalf("fails=6 = %v", got)
	}
	if got := codexdaemon.Backoff(0, 0, 0, nil); got != 0 {
		t.Fatalf("zero base = %v", got)
	}
}

func TestOnSharedDaemon(t *testing.T) {
	if !codexdaemon.OnSharedDaemon([]string{"codex"}, "/opt/persona/personad", "", false) {
		t.Fatal("plain codex is on the shared daemon")
	}
	if codexdaemon.OnSharedDaemon([]string{"codex", "-c", "model=x"}, "bin", "-c", false) {
		t.Fatal("a private-process flag is not shared")
	}
	if codexdaemon.OnSharedDaemon([]string{"codex", "--remote", "ws://x"}, "bin", "", true) {
		t.Fatal("--remote is not shared")
	}
	if codexdaemon.OnSharedDaemon([]string{"/opt/persona/personad", "launch"}, "/opt/persona/personad", "", false) {
		t.Fatal("managed launcher is its own process")
	}
}

// An app-server spec may leave its ID empty (the node's legacy and test remotes do): such a ready server that knows
// the thread still owns it, and two of them are still ambiguous. Only the candidates' facts decide, never the ID.
func TestSelectThreadOwnerDoesNotNeedAnID(t *testing.T) {
	owner := codexdaemon.NewRemoteOwnerFact("", "h", true, true, false, false, false)
	if sel, _ := codexdaemon.SelectThreadOwner("h", "th", []codexdaemon.RemoteOwnerFact{owner}); sel != codexdaemon.OwnerOne {
		t.Fatalf("one ready owner without an ID: selection %d, want OwnerOne", sel)
	}
	if sel, _ := codexdaemon.SelectThreadOwner("h", "th", []codexdaemon.RemoteOwnerFact{owner, owner}); sel != codexdaemon.OwnerAmbiguous {
		t.Fatalf("two ready owners without an ID: selection %d, want OwnerAmbiguous", sel)
	}
}

func TestRestartEnvReplacesCodexHome(t *testing.T) {
	got := codexdaemon.RestartEnv([]string{"PATH=/bin", "CODEX_HOME=/old", "HOME=/u"}, "/new")
	want := []string{"PATH=/bin", "HOME=/u", "CODEX_HOME=/new"}
	if len(got) != len(want) {
		t.Fatalf("env %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("env[%d]=%q want %q (full %v)", i, got[i], want[i], got)
		}
	}
}
