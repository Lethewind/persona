package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	pserve "github.com/nwverse/persona/server/internal/extension/serve"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	testDeployCommitA = "0123456789abcdef0123456789abcdef01234567"
	testDeployCommitB = "fedcba9876543210fedcba9876543210fedcba98"
)

func serveDeploymentVerifierExtensionForTest() {
	out := os.Getenv("DEPLOY_VERIFY_OUT")
	var mu sync.Mutex
	note := func(method string, params json.RawMessage) {
		mu.Lock()
		defer mu.Unlock()
		if f, err := os.OpenFile(out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			b, _ := json.Marshal(map[string]any{"method": method, "params": params})
			_, _ = f.Write(append(b, '\n'))
			_ = f.Close()
		}
	}
	last := func(s string) string { return s[strings.LastIndex(s, "/")+1:] }
	_ = pserve.Serve(context.Background(), os.Stdin, os.Stdout, pserve.Program{
		ID:      "acme-deploy",
		Version: "1.0.0",
		Namespaces: map[string]pserve.Handler{
			"deploy": func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				note(method, params)
				if method != "check" {
					return nil, pserve.UnknownMethod(method)
				}
				var p wire.DeployCheckParams
				_ = json.Unmarshal(params, &p)
				switch last(p.Repository) {
				case "in-commit":
					return wire.DeployCheckResult{
						State:         wire.DeployStateIn,
						RunningCommit: testDeployCommitA,
						CheckedAt:     time.Date(2026, 12, 20, 15, 30, 0, 0, time.UTC),
						Detail:        "cluster default running target commit",
						TargetURL:     "https://deploy.acme.test/services/api",
					}, nil
				case "in-version-only":
					return wire.DeployCheckResult{
						State:          wire.DeployStateIn,
						RunningVersion: "1.0.0.9173",
						Detail:         "running release 1.0.0.9173",
					}, nil
				case "in-missing-proof":
					return wire.DeployCheckResult{
						State:  wire.DeployStateIn,
						Detail: "claims in without commit or version",
					}, nil
				case "in-bad-commit":
					return map[string]any{
						"state":          "in",
						"running_commit": "not-a-sha",
					}, nil
				case "out-noisy":
					return wire.DeployCheckResult{
						State:          wire.DeployStateOut,
						RunningCommit:  testDeployCommitB,
						RunningVersion: "1.0.0.9100",
						Detail:         "behind\nby\x1b[31m two commits " + strings.Repeat("word ", 50),
						TargetURL:      "http://insecure.acme.test/should-be-dropped",
					}, nil
				case "unverified":
					return wire.DeployCheckResult{
						State:  wire.DeployStateUnverified,
						Detail: "no target configured",
					}, nil
				case "unknown-state":
					return wire.DeployCheckResult{
						State:  wire.DeployStateUnknown,
						Detail: "rolling deploy in progress",
					}, nil
				case "bad-state":
					return map[string]any{"state": "deployed"}, nil
				case "extra-field":
					return map[string]any{"state": "out", "unexpected": true}, nil
				case "not-signed-in":
					return nil, &rpc.Error{Code: wire.DeployErrorCodeNotSignedIn, Message: "SSO expired\nplease re-login"}
				case "not-found":
					return nil, &rpc.Error{Code: wire.DeployErrorCodeNotFound, Message: "cluster not found"}
				case "refused":
					return nil, &rpc.Error{Code: wire.DeployErrorCodeRefused, Message: "permission denied"}
				case "slow":
					<-ctx.Done()
					return nil, ctx.Err()
				case "crash":
					os.Exit(3)
				}
				return nil, &rpc.Error{Code: wire.DeployErrorCodeFailed, Message: "unexpected repo"}
			},
		},
	})
}

func deploymentVerifierPackage(t *testing.T, id, out string) string {
	t.Helper()
	dir := t.TempDir()
	self, _ := os.Executable()
	_ = os.MkdirAll(filepath.Join(dir, "bin"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "bin", "verify"), []byte("#!/bin/sh\nPERSONA_TEST_PLUGIN=deployverify exec "+self+" \"$@\"\n"), 0o755)
	manifest := fmt.Sprintf(`{
		"manifest_version": 1,
		"id": %q,
		"name": "Acme Deploy",
		"version": "1.0.0",
		"activation_events": ["on_startup"],
		"engines": {"extension_protocol": 1},
		"runtime": {"command": {%q: "bin/verify"}, "env": {"DEPLOY_VERIFY_OUT": %q}},
		"contributes": {
			"deployment_verifiers": [{
				"id": "acme-prod",
				"name": "Acme Production",
				"environments": ["tce_prod"],
				"hosts": ["code.acme.test"]
			}]
		}
	}`, id, runtime.GOOS+"-"+runtime.GOARCH, out)
	_ = os.WriteFile(filepath.Join(dir, extension.ManifestFile), []byte(manifest), 0o644)
	return dir
}

func installDeploymentVerifier(t *testing.T, h *Manager, mux http.Handler) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "deploy-calls.jsonl")
	c, pv := call(t, mux, "POST", "/api/v1/plugins/-/preview", h.cfg.Token, `{"source": "dir:`+deploymentVerifierPackage(t, "acme-deploy", out)+`"}`)
	if c != 200 || !strings.Contains(fmt.Sprint(pv["permissions"]), "tce_prod@code.acme.test") {
		t.Fatalf("preview missing deployment verifier permission: %d %v", c, pv)
	}
	if c, body := call(t, mux, "POST", "/api/v1/plugins/-/install", h.cfg.Token, fmt.Sprintf(`{"preview_id": %q, "permissions_digest": %q}`, pv["preview_id"], pv["permissions_digest"])); c != 200 {
		t.Fatalf("install: %d %v", c, body)
	}
	waitLong(t, "deployment verifier answering", func() bool {
		res := h.CheckDeployment(context.Background(), DeployCheckRequest{
			Environment: "tce_prod",
			Repository:  "code.acme.test/team/in-commit",
			Commit:      testDeployCommitA,
		})
		return res.State == wire.DeployStateIn
	})
	return out
}

func TestDeploymentVerifiersRPCAndFailClosed(t *testing.T) {
	h, _ := extensionTestHub(t)
	mux := h.routes()
	callsFile := installDeploymentVerifier(t, h, mux)

	list := h.DeploymentVerifiers()
	if len(list) != 1 || string(list[0].ID) != "ext:acme-deploy/acme-prod" || !list[0].On || !list[0].Available {
		t.Fatalf("DeploymentVerifiers = %+v", list)
	}
	if _, ok := h.DeploymentVerifierFor("tce_prod", "code.acme.test/team/in-commit"); !ok {
		t.Fatal("expected DeploymentVerifierFor match")
	}

	ctx := context.Background()

	// 1. Valid "in" with running_commit
	got := h.CheckDeployment(ctx, DeployCheckRequest{
		Environment: "tce_prod",
		Repository:  "code.acme.test/team/in-commit",
		Commit:      testDeployCommitA,
		PRURL:       "https://code.acme.test/team/in-commit/merge_requests/42",
	})
	if got.State != wire.DeployStateIn || got.RunningCommit != testDeployCommitA || got.TargetURL != "https://deploy.acme.test/services/api" || got.Verifier != "ext:acme-deploy/acme-prod" {
		t.Fatalf("in-commit = %+v", got)
	}

	// 2. Valid "in" with running_version only
	got = h.CheckDeployment(ctx, DeployCheckRequest{
		Environment: "tce_prod",
		Repository:  "code.acme.test/team/in-version-only",
		Commit:      testDeployCommitA,
	})
	if got.State != wire.DeployStateIn || got.RunningVersion != "1.0.0.9173" {
		t.Fatalf("in-version-only = %+v", got)
	}

	// 3. Invalid "in" without running_commit or running_version -> fail-closed unknown
	got = h.CheckDeployment(ctx, DeployCheckRequest{
		Environment: "tce_prod",
		Repository:  "code.acme.test/team/in-missing-proof",
		Commit:      testDeployCommitA,
	})
	if got.State != wire.DeployStateUnknown || !strings.Contains(got.Detail, "running_commit or running_version") {
		t.Fatalf("in-missing-proof must fail closed to unknown: %+v", got)
	}

	// 4. Invalid "in" with malformed running_commit -> fail-closed unknown
	got = h.CheckDeployment(ctx, DeployCheckRequest{
		Environment: "tce_prod",
		Repository:  "code.acme.test/team/in-bad-commit",
		Commit:      testDeployCommitA,
	})
	if got.State != wire.DeployStateUnknown {
		t.Fatalf("in-bad-commit must fail closed to unknown: %+v", got)
	}

	// 5. Valid "out" sanitizes detail and drops non-https target_url
	got = h.CheckDeployment(ctx, DeployCheckRequest{
		Environment: "tce_prod",
		Repository:  "code.acme.test/team/out-noisy",
		Commit:      testDeployCommitA,
	})
	if got.State != wire.DeployStateOut || got.TargetURL != "" {
		t.Fatalf("out-noisy = %+v", got)
	}
	if utf8.RuneCountInString(got.Detail) > deployDetailMost || strings.ContainsFunc(got.Detail, unicode.IsControl) {
		t.Fatalf("detail not sanitized/clipped: %q", got.Detail)
	}

	// 6. Unverified / unknown states pass through
	if got = h.CheckDeployment(ctx, DeployCheckRequest{Environment: "tce_prod", Repository: "code.acme.test/team/unverified", Commit: testDeployCommitA}); got.State != wire.DeployStateUnverified {
		t.Fatalf("unverified = %+v", got)
	}
	if got = h.CheckDeployment(ctx, DeployCheckRequest{Environment: "tce_prod", Repository: "code.acme.test/team/unknown-state", Commit: testDeployCommitA}); got.State != wire.DeployStateUnknown {
		t.Fatalf("unknown-state = %+v", got)
	}

	// 7. Out-of-enum state and unknown JSON field -> fail-closed unknown
	if got = h.CheckDeployment(ctx, DeployCheckRequest{Environment: "tce_prod", Repository: "code.acme.test/team/bad-state", Commit: testDeployCommitA}); got.State != wire.DeployStateUnknown {
		t.Fatalf("bad-state = %+v", got)
	}
	if got = h.CheckDeployment(ctx, DeployCheckRequest{Environment: "tce_prod", Repository: "code.acme.test/team/extra-field", Commit: testDeployCommitA}); got.State != wire.DeployStateUnknown {
		t.Fatalf("extra-field = %+v", got)
	}

	// 8. RPC errors fold to unknown with preserved error code and sanitized detail
	for _, tc := range []struct {
		repo string
		code string
	}{
		{"not-signed-in", wire.DeployErrorCodeNotSignedIn},
		{"not-found", wire.DeployErrorCodeNotFound},
		{"refused", wire.DeployErrorCodeRefused},
	} {
		got = h.CheckDeployment(ctx, DeployCheckRequest{Environment: "tce_prod", Repository: "code.acme.test/team/" + tc.repo, Commit: testDeployCommitA})
		if got.State != wire.DeployStateUnknown || got.ErrorCode != tc.code || strings.ContainsFunc(got.Detail, unicode.IsControl) {
			t.Fatalf("%s = %+v", tc.repo, got)
		}
	}

	// 9. Timeout fails closed to unknown
	oldTimeout := deployCheckTimeout
	deployCheckTimeout = 150 * time.Millisecond
	got = h.CheckDeployment(ctx, DeployCheckRequest{Environment: "tce_prod", Repository: "code.acme.test/team/slow", Commit: testDeployCommitA})
	deployCheckTimeout = oldTimeout
	if got.State != wire.DeployStateUnknown || !strings.Contains(got.Detail, "no answer") {
		t.Fatalf("timeout = %+v", got)
	}

	// 10. Unclaimed repo returns unverified without calling plugin; invalid inputs fail closed without calling plugin
	beforeCalls := repoCalls(callsFile)
	if got = h.CheckDeployment(ctx, DeployCheckRequest{Environment: "other_env", Repository: "code.acme.test/team/in-commit", Commit: testDeployCommitA}); got.State != wire.DeployStateUnverified {
		t.Fatalf("unclaimed env = %+v", got)
	}
	if got = h.CheckDeployment(ctx, DeployCheckRequest{Environment: "local_hub", Repository: "code.acme.test/team/in-commit", Commit: testDeployCommitA}); got.State != wire.DeployStateUnknown {
		t.Fatalf("local_hub = %+v", got)
	}
	if got = h.CheckDeployment(ctx, DeployCheckRequest{Environment: "tce_prod", Repository: "code.acme.test/team/in-commit", Commit: "shortsha"}); got.State != wire.DeployStateUnknown {
		t.Fatalf("short commit = %+v", got)
	}
	if got = h.CheckDeployment(ctx, DeployCheckRequest{Environment: "tce_prod", Repository: "code.acme.test/team/in-commit", Commit: testDeployCommitA, PRURL: "https://user:pass@code.acme.test/mr/1"}); got.State != wire.DeployStateUnknown {
		t.Fatalf("credential pr_url = %+v", got)
	}
	if got = h.CheckDeployment(ctx, DeployCheckRequest{Environment: "tce_prod", Repository: "code.acme.test/team/in-commit", Commit: testDeployCommitA, PRURL: "https://code.acme.test/mr/1?access_token=secret"}); got.State != wire.DeployStateUnknown {
		t.Fatalf("query-token pr_url = %+v", got)
	}
	if got = h.CheckDeployment(ctx, DeployCheckRequest{Environment: "tce_prod", Repository: "code.acme.test/team/in-commit", Commit: testDeployCommitA, PRURL: "https://code.acme.test/mr/1#token=secret"}); got.State != wire.DeployStateUnknown {
		t.Fatalf("fragment-token pr_url = %+v", got)
	}
	if repoCalls(callsFile) != beforeCalls {
		t.Fatalf("plugin should not have been called for unclaimed/invalid requests")
	}

	// 11. Disabled verifier claiming the target fails closed to unknown (never unverified!)
	if c, body := call(t, mux, "PUT", "/api/v1/extensions/acme-deploy/-/enabled", h.cfg.Token, `{"enabled": false}`); c != 200 {
		t.Fatalf("disable: %d %v", c, body)
	}
	got = h.CheckDeployment(ctx, DeployCheckRequest{Environment: "tce_prod", Repository: "code.acme.test/team/in-commit", Commit: testDeployCommitA})
	if got.State != wire.DeployStateUnknown || got.Verifier != "ext:acme-deploy/acme-prod" {
		t.Fatalf("disabled verifier must fail closed to unknown: %+v", got)
	}
}
