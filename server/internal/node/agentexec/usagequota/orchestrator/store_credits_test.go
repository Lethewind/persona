package orchestrator_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota/orchestrator"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestStorePersistsAndRestoresCodexCreditsAvailable(t *testing.T) {
	dir := t.TempDir()
	st := orchestrator.NewStore(dir)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	resets := now.Add(48 * time.Hour)

	sample := proto.UsageNodeAccount{
		UsageAccount: proto.UsageAccount{
			Provider:         "codex",
			Name:             "Codex Pro",
			Plan:             "pro",
			CreditsAvailable: true,
			SampledAt:        now,
			Windows:          []proto.UsageWindow{{Label: "7d", WindowMinutes: 10080, UsedPercent: 100, ResetsAt: &resets}},
		},
		AccountKey: "acct-key",
		SourceKey:  "home-key",
	}
	accounts := map[string]proto.UsageNodeAccount{"codex:home-key": sample}
	if err := st.Write(accounts); err != nil {
		t.Fatal(err)
	}
	res := st.Restore(now.Add(time.Minute))
	restored, ok := res.Accounts["codex:home-key"]
	if !res.Usable || !ok || !restored.CreditsAvailable || len(restored.Windows) != 1 || restored.Windows[0].UsedPercent != 100 {
		t.Fatalf("restored = %+v (usable=%v ok=%v), want CreditsAvailable=true and 100%% window", restored, res.Usable, ok)
	}

	// Clearing CreditsAvailable flips dirty and omits the field on disk.
	cleared := sample
	cleared.CreditsAvailable = false
	nextAccounts := map[string]proto.UsageNodeAccount{"codex:home-key": cleared}
	dirty, _, changed := st.SetAccounts(res.Accounts, nextAccounts, now.Add(2*time.Minute), false, false)
	if !dirty || !changed {
		t.Fatalf("clearing CreditsAvailable must mark store dirty: dirty=%v changed=%v", dirty, changed)
	}
	if err := st.Write(nextAccounts); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(st.Path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "credits_available") {
		t.Fatalf("false CreditsAvailable should be omitted from windows.json, got %s", string(raw))
	}
	res2 := st.Restore(now.Add(3 * time.Minute))
	if got := res2.Accounts["codex:home-key"]; !res2.Usable || got.CreditsAvailable {
		t.Fatalf("expected cleared CreditsAvailable=false after restore, got %+v", got)
	}
}
