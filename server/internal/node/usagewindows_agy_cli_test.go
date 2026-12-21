package node

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/agentexec/agy/usagedir"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// agyUsageCLISample is what agy 1.5.24 printed for `agy usage --json` on 2026-12-04.
const agyUsageCLISample = `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[` +
	`{"name":"Gemini Models","buckets":[` +
	`{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.19386,"reset_time":"2026-12-08T06:04:48Z"},` +
	`{"id":"gemini-5h","window":"5h","remaining_fraction":0.77356,"reset_time":"2026-12-04T09:04:48Z"}]},` +
	`{"name":"Claude and GPT models","buckets":[` +
	`{"id":"3p-weekly","window":"weekly","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"},` +
	`{"id":"3p-5h","window":"5h","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"}]}]}}}`

func agyWindowSummary(windows []proto.UsageWindow) []string {
	var out []string
	for _, w := range windows {
		reset := "open"
		if w.ResetsAt != nil {
			reset = w.ResetsAt.Format(time.RFC3339)
		}
		out = append(out, w.Label+"|"+w.Model+"|"+strconv.FormatFloat(w.UsedPercent, 'f', 3, 64)+"|"+reset)
	}
	return out
}

func TestProbeAgyWrapperUsageCLIProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	oldNow := agyUsageNow
	t.Cleanup(func() { agyUsageNow = oldNow })
	agyUsageNow = func() time.Time { return time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC) }
	dir := t.TempDir()
	sample := filepath.Join(dir, "sample.json")
	writeFile(t, sample, agyUsageCLISample+"\n")
	t.Setenv("PERSONA_TEST_AGY_SAMPLE", sample)

	t.Run("agy 1.5.22 and later", func(t *testing.T) {
		launcher := writeExecutable(t, filepath.Join(dir, "agy-new"), `#!/bin/sh
[ "$#" -eq 2 ] && [ "$1" = usage ] && [ "$2" = --json ] || exit 9
case "$(pwd)" in */persona-usage-agy-*) ;; *) exit 8 ;; esac
cat "$PERSONA_TEST_AGY_SAMPLE"
`)
		account, result := probeAgyWrapperUsageCLI(t.Context(), agyUsageLauncher{name: "agy-new", path: launcher})
		if result != agyUsageCLIRead || account.Provider != agyAgent || account.Name != "Antigravity" ||
			account.AccountKey != "" || len(account.Windows) != 4 || !account.SampledAt.Equal(agyUsageNow()) {
			t.Fatalf("result %v, account %+v", result, account)
		}
	})

	t.Run("agy 1.5.20", func(t *testing.T) {
		launcher := writeExecutable(t, filepath.Join(dir, "agy-old"), `#!/bin/sh
echo 'error: unexpected argument "usage" found' >&2
exit 2
`)
		if _, result := probeAgyWrapperUsageCLI(t.Context(), agyUsageLauncher{name: "agy-old", path: launcher}); result != agyUsageCLIUnsupported {
			t.Fatalf("result = %v", result)
		}
	})

	t.Run("a hung read is killed with its whole process group", func(t *testing.T) {
		pids := filepath.Join(dir, "pids")
		t.Setenv("PERSONA_TEST_AGY_PIDS", pids)
		launcher := writeExecutable(t, filepath.Join(dir, "agy-hung"), `#!/bin/sh
sleep 60 &
echo "$$ $!" > "$PERSONA_TEST_AGY_PIDS"
wait
`)
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		started := time.Now()
		_, result := probeAgyWrapperUsageCLI(ctx, agyUsageLauncher{name: "agy-hung", path: launcher})
		if result != agyUsageCLIFailed {
			t.Fatalf("result = %v", result)
		}
		if elapsed := time.Since(started); elapsed > 5*time.Second {
			t.Errorf("probe took %v", elapsed)
		}
		data, err := os.ReadFile(pids)
		if err != nil {
			t.Fatal(err)
		}
		for _, field := range strings.Fields(string(data)) {
			pid, err := strconv.Atoi(field)
			if err != nil {
				t.Fatal(err)
			}
			waitFor(t, "process "+field+" to exit", func() bool { return !osproc.Alive(pid) })
		}
	})
}

func TestProbeAgyWrapperUsagePrefersCLIWithCachedIdentity(t *testing.T) {
	oldCLI, oldACP, oldNow := agyUsageCLIProbe, agyUsageACPProbe, agyUsageNow
	t.Cleanup(func() {
		agyUsageCLIProbe, agyUsageACPProbe, agyUsageNow = oldCLI, oldACP, oldNow
		agyWrapperState.reset()
	})
	agyWrapperState.reset()
	now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	agyUsageNow = func() time.Time { return now }
	window := []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 25}}
	identity := agyUserIdentity{name: "a@example.com", plan: "Google AI Ultra", accountKey: agyAccountKey("a@example.com")}

	var calls []string
	cliResult, acpWorks, statusWorks := agyUsageCLIRead, true, true
	agyUsageCLIProbe = func(context.Context, agyUsageLauncher) (proto.UsageNodeAccount, agyUsageCLIResult) {
		calls = append(calls, "cli")
		if cliResult != agyUsageCLIRead {
			return proto.UsageNodeAccount{}, cliResult
		}
		return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{Provider: agyAgent, Name: "Antigravity", SampledAt: now, Windows: window}}, cliResult
	}
	agyUsageACPProbe = func(context.Context, agyUsageLauncher) (proto.UsageNodeAccount, agyUserIdentity, bool) {
		calls = append(calls, "acp")
		if !acpWorks {
			return proto.UsageNodeAccount{}, agyUserIdentity{}, false
		}
		account := proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{Provider: agyAgent, Name: "Antigravity", SampledAt: now, Windows: window}}
		if !statusWorks {
			return account, agyUserIdentity{}, false
		}
		account.Name, account.Plan, account.AccountKey = identity.plan, identity.plan, identity.accountKey
		account.AccountLabel = identity.name
		return account, identity, true
	}
	round := func(name string, wantCalls string, wantName string) {
		t.Helper()
		calls = nil
		account := probeAgyWrapperUsage(t.Context(), agyUsageLauncher{name: "agy-a", path: "/bin/agy-a"})
		if got := strings.Join(calls, ","); got != wantCalls {
			t.Errorf("%s: calls %q, want %q", name, got, wantCalls)
		}
		if wantName == "" {
			if len(account.Windows) != 0 {
				t.Errorf("%s: got windows %+v", name, account)
			}
			return
		}
		wantLabel, wantTitle := wantName, account.Plan
		if wantName == "Antigravity" {
			wantLabel, wantTitle = "", "Antigravity"
		}
		if len(account.Windows) != 1 || account.AccountLabel != wantLabel || account.Name != wantTitle {
			t.Errorf("%s: account %+v, want name %q", name, account, wantName)
		}
		if wantName == identity.name && (account.AccountKey != identity.accountKey || account.Plan != identity.plan) {
			t.Errorf("%s: identity not kept: %+v", name, account)
		}
		if wantName == "Antigravity" && (account.AccountKey != "" || account.Plan != "") {
			t.Errorf("%s: anonymous reading carries an identity: %+v", name, account)
		}
	}

	round("first read learns the account through ACP", "acp", identity.name)
	round("next read uses the subcommand with the cached account", "cli", identity.name)
	now = now.Add(agyWrapperIdentityTTL - time.Minute)
	round("still fresh", "cli", identity.name)
	now = now.Add(2 * time.Minute)
	round("a due account is re-read through ACP", "acp", identity.name)

	cliResult = agyUsageCLIFailed
	round("a failed subcommand falls back to ACP the same round", "cli,acp", identity.name)
	round("a failed subcommand is not remembered as unsupported", "cli,acp", identity.name)

	cliResult = agyUsageCLIUnsupported
	round("an old agy falls back to ACP", "cli,acp", identity.name)
	round("an old agy is not asked again", "acp", identity.name)
	now = now.Add(agyUsageCLIRetry)
	cliResult = agyUsageCLIRead
	round("after a day the account is due first", "acp", identity.name)
	round("and the subcommand is tried again", "cli", identity.name)

	// ACP without an account: the identity is retried after agyWrapperIdentityRetry, the subcommand reads meanwhile.
	agyWrapperState.reset()
	statusWorks = false
	round("ACP quota without an account", "acp", "Antigravity")
	round("anonymous subcommand reads until the retry", "cli", "Antigravity")
	now = now.Add(agyWrapperIdentityRetry)
	statusWorks = true
	round("the account is read again", "acp", identity.name)

	// A broken ACP worker on a new agy: the subcommand still reports the quota, without an account.
	agyWrapperState.reset()
	acpWorks = false
	round("ACP failure falls back to the subcommand", "acp,cli", "Antigravity")
	round("subcommand only until the retry", "cli", "Antigravity")

	// Both broken on an old agy: one ACP start per round after the first.
	agyWrapperState.reset()
	cliResult = agyUsageCLIUnsupported
	round("old agy with a failing ACP", "acp,cli", "")
	now = now.Add(agyWrapperIdentityRetry)
	round("old agy is not asked for the subcommand again", "acp", "")
}

func TestProbeAgyWrapperUsageInvalidatesIdentityOnEmptyOrFailure(t *testing.T) {
	oldCLI, oldACP, oldNow := agyUsageCLIProbe, agyUsageACPProbe, agyUsageNow
	t.Cleanup(func() {
		agyUsageCLIProbe, agyUsageACPProbe, agyUsageNow = oldCLI, oldACP, oldNow
		agyWrapperState.reset()
	})

	launcher := agyUsageLauncher{name: "agy-a", path: "/bin/agy-a"}
	idA := agyUserIdentity{name: "a@example.com", plan: "Pro", accountKey: agyAccountKey("a@example.com")}
	idB := agyUserIdentity{name: "b@example.com", plan: "Ultra", accountKey: agyAccountKey("b@example.com")}
	window := []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 25}}

	t.Run("CLI empty windows invalidates cached identity for next recovery", func(t *testing.T) {
		agyWrapperState.reset()
		now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
		agyUsageNow = func() time.Time { return now }

		var calls []string
		cliWindows := window
		acpID := idA
		agyUsageCLIProbe = func(context.Context, agyUsageLauncher) (proto.UsageNodeAccount, agyUsageCLIResult) {
			calls = append(calls, "cli")
			return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{
				Provider: agyAgent, Name: "Antigravity", SampledAt: now, Windows: cliWindows,
			}}, agyUsageCLIRead
		}
		agyUsageACPProbe = func(context.Context, agyUsageLauncher) (proto.UsageNodeAccount, agyUserIdentity, bool) {
			calls = append(calls, "acp")
			return proto.UsageNodeAccount{
				UsageAccount: proto.UsageAccount{Provider: agyAgent, Name: acpID.name, Plan: acpID.plan, SampledAt: now, Windows: window},
				AccountKey:   acpID.accountKey,
			}, acpID, true
		}

		// Prime cached identity a@example.com via ACP.
		account := probeAgyWrapperUsage(t.Context(), launcher)
		if strings.Join(calls, ",") != "acp" || account.Name != idA.name {
			t.Fatalf("prime: calls=%v account=%+v", calls, account)
		}

		// CLI returns empty windows (e.g., signed out) -> must invalidate cached identity.
		calls = nil
		cliWindows = nil
		account = probeAgyWrapperUsage(t.Context(), launcher)
		if strings.Join(calls, ",") != "cli" || len(account.Windows) != 0 {
			t.Fatalf("empty CLI: calls=%v account=%+v", calls, account)
		}

		// User signs back in as b@example.com well within the 6h TTL -> must re-verify via ACP instead of stamping a@example.com.
		calls = nil
		now = now.Add(time.Minute)
		cliWindows = window
		acpID = idB
		account = probeAgyWrapperUsage(t.Context(), launcher)
		if strings.Join(calls, ",") != "acp" || account.Name != idB.name || account.AccountKey != idB.accountKey {
			t.Fatalf("recovery after empty CLI: calls=%v account=%+v", calls, account)
		}
	})

	t.Run("CLI failure followed by ACP failure invalidates cached identity", func(t *testing.T) {
		agyWrapperState.reset()
		now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
		agyUsageNow = func() time.Time { return now }

		var calls []string
		cliResult := agyUsageCLIRead
		acpWorks := true
		acpID := idA
		agyUsageCLIProbe = func(context.Context, agyUsageLauncher) (proto.UsageNodeAccount, agyUsageCLIResult) {
			calls = append(calls, "cli")
			if cliResult != agyUsageCLIRead {
				return proto.UsageNodeAccount{}, cliResult
			}
			return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{
				Provider: agyAgent, Name: "Antigravity", SampledAt: now, Windows: window,
			}}, cliResult
		}
		agyUsageACPProbe = func(context.Context, agyUsageLauncher) (proto.UsageNodeAccount, agyUserIdentity, bool) {
			calls = append(calls, "acp")
			if !acpWorks {
				return proto.UsageNodeAccount{}, agyUserIdentity{}, false
			}
			return proto.UsageNodeAccount{
				UsageAccount: proto.UsageAccount{Provider: agyAgent, Name: acpID.name, Plan: acpID.plan, SampledAt: now, Windows: window},
				AccountKey:   acpID.accountKey,
			}, acpID, true
		}

		_ = probeAgyWrapperUsage(t.Context(), launcher)
		calls = nil
		cliResult = agyUsageCLIFailed
		acpWorks = false
		account := probeAgyWrapperUsage(t.Context(), launcher)
		if strings.Join(calls, ",") != "cli,acp" || len(account.Windows) != 0 {
			t.Fatalf("failed probe: calls=%v account=%+v", calls, account)
		}

		// Recovery within agyWrapperIdentityRetry must go through ACP to confirm the new account.
		calls = nil
		now = now.Add(time.Minute)
		cliResult = agyUsageCLIRead
		acpWorks = true
		acpID = idB
		account = probeAgyWrapperUsage(t.Context(), launcher)
		if strings.Join(calls, ",") != "acp" || account.Name != idB.name || account.AccountKey != idB.accountKey {
			t.Fatalf("recovery after failure: calls=%v account=%+v", calls, account)
		}
	})

	t.Run("ACP failure followed by empty CLI invalidates identity rather than caching retry", func(t *testing.T) {
		agyWrapperState.reset()
		now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
		agyUsageNow = func() time.Time { return now }

		var calls []string
		acpWorks := false
		cliWindows := []proto.UsageWindow(nil)
		agyUsageCLIProbe = func(context.Context, agyUsageLauncher) (proto.UsageNodeAccount, agyUsageCLIResult) {
			calls = append(calls, "cli")
			return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{
				Provider: agyAgent, Name: "Antigravity", SampledAt: now, Windows: cliWindows,
			}}, agyUsageCLIRead
		}
		agyUsageACPProbe = func(context.Context, agyUsageLauncher) (proto.UsageNodeAccount, agyUserIdentity, bool) {
			calls = append(calls, "acp")
			if !acpWorks {
				return proto.UsageNodeAccount{}, agyUserIdentity{}, false
			}
			return proto.UsageNodeAccount{
				UsageAccount: proto.UsageAccount{Provider: agyAgent, Name: idB.name, Plan: idB.plan, SampledAt: now, Windows: window},
				AccountKey:   idB.accountKey,
			}, idB, true
		}

		account := probeAgyWrapperUsage(t.Context(), launcher)
		if strings.Join(calls, ",") != "acp,cli" || len(account.Windows) != 0 {
			t.Fatalf("empty fallback: calls=%v account=%+v", calls, account)
		}

		calls = nil
		now = now.Add(time.Minute)
		acpWorks = true
		cliWindows = window
		account = probeAgyWrapperUsage(t.Context(), launcher)
		if strings.Join(calls, ",") != "acp" || account.Name != idB.name || account.AccountKey != idB.accountKey {
			t.Fatalf("recovery: calls=%v account=%+v", calls, account)
		}
	})
}

func TestProbeAgyWrapperUsageCLITruncatedOutputNotMarkedUnsupported(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	oldNow := agyUsageNow
	t.Cleanup(func() { agyUsageNow = oldNow })
	agyUsageNow = func() time.Time { return time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC) }

	dir := t.TempDir()
	// Emit slightly more than agyUsageCLIOutputLimit (1 MiB) and exit 0 so stdout.dropped > 0.
	launcher := writeExecutable(t, filepath.Join(dir, "agy-huge"), `#!/bin/sh
dd if=/dev/zero bs=1024 count=1050 2>/dev/null | tr '\0' 'x'
`)
	_, result := probeAgyWrapperUsageCLI(t.Context(), agyUsageLauncher{name: "agy-huge", path: launcher})
	if result != agyUsageCLIFailed {
		t.Fatalf("truncated exit-0 stdout returned %v, want %v (must not trigger 24h unsupported lockout)", result, agyUsageCLIFailed)
	}
}

// The monotonic-clock TTL cache state machine that backs
// TestCachedAgyUserStatusRefreshesOnBackwardClockStep moved to
// agentexec/usagequota/orchestrator (IdentityCache) with a fake loader in
// identity_cache_rules_test.go (W10-1b4, #33387); the root global cache stays
// for the Node-coupled agy suites below and delegates its freshness edge to
// usagequota.Fresh.

// A usage-only read relinks the token agy replaced; an agy refusing --gemini_dir is read on its source, then only there.
func TestProbeAgyWrapperUsageCLIReadsOnTheUsageOnlyDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture and links")
	}
	oldNow := agyUsageNow
	t.Cleanup(func() { agyUsageNow = oldNow; agyWrapperState.reset() })
	agyWrapperState.reset()
	agyUsageNow = func() time.Time { return time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC) }
	dir, source := t.TempDir(), filepath.Join(t.TempDir(), ".gemini")
	token, calls := filepath.Join(source, "antigravity-cli", agy.LegacyTokenFile), filepath.Join(dir, "calls")
	writeFile(t, token, `{"token":{"expiry":"2026-12-04T09:00:00Z"}}`)
	t.Setenv("AGY_TEST_CALLS", calls)
	launcher := agyUsageLauncher{name: "agy-work", usageRoot: filepath.Join(dir, "agy-usage"), gemini: source,
		path: writeExecutable(t, filepath.Join(dir, "agy-work"), `#!/bin/sh
echo "$1" >> "$AGY_TEST_CALLS"
if [ "$1" = --gemini_dir ]; then
  [ -n "$AGY_TEST_REFUSE" ] && exit 2
  rm "$2/antigravity-cli/antigravity-oauth-token" && echo renewed > "$2/antigravity-cli/antigravity-oauth-token"
fi
echo '`+agyUsageCLISample+`'
`)}
	for _, want := range []string{"--gemini_dir", "--gemini_dir usage", "usage"} {
		if want == "--gemini_dir usage" {
			t.Setenv("AGY_TEST_REFUSE", "1")
		}
		account, result := probeAgyWrapperUsageCLI(t.Context(), launcher)
		got, _ := os.ReadFile(calls)
		link, err := os.Readlink(filepath.Join(usagedir.Path(launcher.usageRoot, source), "antigravity-cli", agy.LegacyTokenFile))
		if result != agyUsageCLIRead || len(account.Windows) == 0 || strings.Join(strings.Fields(string(got)), " ") != want ||
			err != nil || link != token {
			t.Fatalf("%s: result %v, calls %q, token link %q (%v)", want, result, got, link, err)
		}
		_ = os.Remove(calls)
	}
}
