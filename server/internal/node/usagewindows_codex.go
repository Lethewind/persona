package node

import (
	"context"
	"encoding/json"
	"os"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota/orchestrator"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	codexUsagePollParallel = 4
	codexUsagePollTimeout  = 5 * time.Second // each home, including app-server startup
)

// SystemCodexUsageCLI prefers the machine's Codex CLI and falls back to the Desktop bundle.
func SystemCodexUsageCLI() (string, error) {
	if cli, err := agentExecutable("codex"); err == nil {
		return cli, nil
	}
	return codexAppCLI()
}

// WithCodexUsageCLI sets the lookup before Codex app-server reads. Nil disables probes; nodecmd enables the system lookup.
func WithCodexUsageCLI(lookup func() (string, error)) NodeOption {
	return func(n *Node) { n.usageWin.codexCLI = lookup }
}

// collectCodexAppUsage prefers an official snapshot over the corresponding rollout. Each home has its own deadline,
// so an unavailable app-server cannot consume the other homes' time. Keep the number of short-lived processes bounded.
func collectCodexAppUsage(ctx context.Context, lookup func() (string, error), homes []string, found map[string]proto.UsageNodeAccount) {
	if lookup == nil {
		return
	}
	cli, err := lookup()
	if err != nil {
		return
	}
	proxyEnv := codexUsageProxyEnv(ctx)
	var reads errgroup.Group
	reads.SetLimit(codexUsagePollParallel)
	accounts := make([]proto.UsageNodeAccount, len(homes))
	for i, home := range homes {
		if ctx.Err() != nil {
			break
		}
		if info, err := os.Stat(home); err != nil || !info.IsDir() {
			continue // starting Codex here would create an unused home
		}
		reads.Go(func() error {
			readCtx, cancel := context.WithTimeout(ctx, codexUsagePollTimeout)
			defer cancel()
			accounts[i] = readCodexAppUsageWithEnv(readCtx, cli, home, proxyEnv)
			return nil
		})
	}
	_ = reads.Wait()
	for _, account := range accounts {
		if len(account.Windows) > 0 {
			found["codex:"+account.SourceKey] = account
		}
	}
}

func codexUsageProxyEnv(ctx context.Context) []string {
	if hasExplicitProxyEnv(os.Environ()) {
		return nil
	}
	return withShellProxyEnv(ctx, withSystemProxyEnv(ctx, nil))
}

// readCodexAppUsageWithEnv asks only for usage metadata. The CLI manages its own login. In particular, the account
// ID comes from the very same response as the windows, so changing the signed-in account never relabels a rollout.
func readCodexAppUsageWithEnv(ctx context.Context, cli, home string, proxyEnv []string) proto.UsageNodeAccount {
	app, err := startCodexStdioWithEnv(ctx, cli, home, os.TempDir(), proxyEnv)
	if err != nil {
		return proto.UsageNodeAccount{}
	}
	defer app.close()
	var raw json.RawMessage
	params := map[string]bool{"excludeResetCreditDetails": true}
	if err := app.call(ctx, "account/rateLimits/read", params, &raw); err != nil {
		return proto.UsageNodeAccount{}
	}
	account, _ := usagequota.ParseCodexAppRateLimits(
		raw,
		codexUsageKey(realPath(home)),
		func(accountID string) string { return codexUsageAccountLabel(home, accountID) },
		time.Now(),
	)
	return account
}

// Only label a current snapshot whose account matches the local login; never relabel historical rollouts.
func codexUsageAccountLabel(home, accountID string) string {
	return orchestrator.CodexUsageAccountLabel(home, accountID)
}
