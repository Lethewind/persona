// Package deployhealthcheck is a reference deployment_verifiers extension that verifies live
// deployments by reading a configured HTTPS health/version JSON endpoint.
//
//persona:layer application
package deployhealthcheck

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	extensionID      = "deploy-health-check"
	extensionVersion = "0.1.0"
	contributionID   = "http-health"
	maxResponseBytes = 64 << 10
)

// Manifest is the embedded extension manifest.
//
//go:embed manifest.json
var Manifest []byte

// target maps a repository+environment to an HTTPS health endpoint returning JSON {"commit": "...", "version": "..."}.
type target struct {
	EndpointURL string `json:"endpoint_url"`
	TargetURL   string `json:"target_url,omitempty"`
}

// config configures the reference verifier's single endpoint target (matching manifest.json configuration).
type config struct {
	Environment string `json:"environment"`
	Repository  string `json:"repository"`
	EndpointURL string `json:"endpoint_url"`
	TargetURL   string `json:"target_url"`
}

type healthPayload struct {
	Commit  string `json:"commit"`
	Version string `json:"version"`
}

// Verifier performs read-only HTTP health checks against configured targets.
type Verifier struct {
	mu      sync.RWMutex
	targets map[string]target
	client  *http.Client
	now     func() time.Time
}

func normalizeEnv(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

func normalizeRepo(raw string) string {
	raw = strings.TrimSpace(raw)
	host, rest, ok := strings.Cut(raw, "/")
	if !ok {
		return raw
	}
	return strings.ToLower(host) + "/" + rest
}

func targetKey(env, repo string) string {
	return normalizeEnv(env) + ":" + normalizeRepo(repo)
}

func normalizeTargetKey(raw string) string {
	env, repo, ok := strings.Cut(raw, ":")
	if !ok {
		return strings.TrimSpace(raw)
	}
	return targetKey(env, repo)
}

func normalizeTarget(t target) target {
	return target{
		EndpointURL: strings.TrimSpace(t.EndpointURL),
		TargetURL:   strings.TrimSpace(t.TargetURL),
	}
}

func isFullCommitSHA(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// NewVerifier creates a Verifier with optional initial targets and HTTP client.
func NewVerifier(targets map[string]target, client *http.Client) *Verifier {
	if client == nil {
		client = &http.Client{Timeout: 8 * time.Second}
	}
	copied := make(map[string]target, len(targets))
	for k, v := range targets {
		copied[normalizeTargetKey(k)] = normalizeTarget(v)
	}
	return &Verifier{targets: copied, client: client, now: time.Now}
}

// Check answers deploy.check by fetching the configured health JSON endpoint for (environment, repository).
func (v *Verifier) Check(ctx context.Context, p wire.DeployCheckParams) (wire.DeployCheckResult, error) {
	v.mu.RLock()
	target, ok := v.targets[targetKey(p.Environment, p.Repository)]
	v.mu.RUnlock()
	if !ok || target.EndpointURL == "" {
		return wire.DeployCheckResult{
			State:     wire.DeployStateUnverified,
			CheckedAt: v.now().UTC(),
			Detail:    "no health endpoint configured for repository",
		}, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.EndpointURL, nil)
	if err != nil {
		return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "invalid endpoint url"}
	}
	resp, err := v.client.Do(req)
	if err != nil {
		return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "health endpoint unreachable"}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeNotSignedIn, Message: fmt.Sprintf("endpoint returned %d", resp.StatusCode)}
	}
	if resp.StatusCode != http.StatusOK {
		return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: fmt.Sprintf("endpoint returned %d", resp.StatusCode)}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "read health body failed"}
	}
	var payload healthPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "invalid health json"}
	}
	rawCommit := strings.ToLower(strings.TrimSpace(payload.Commit))
	runningCommit := ""
	if isFullCommitSHA(rawCommit) {
		runningCommit = rawCommit
	}
	runningVersion := strings.TrimSpace(payload.Version)
	if rawCommit == "" && runningVersion == "" {
		return wire.DeployCheckResult{
			State:     wire.DeployStateUnknown,
			CheckedAt: v.now().UTC(),
			Detail:    "health payload reported neither commit nor version",
			TargetURL: target.TargetURL,
		}, nil
	}
	state := wire.DeployStateUnknown
	detail := "running commit does not match target commit; exclusion not proven"
	targetCommit := strings.ToLower(strings.TrimSpace(p.Commit))
	if runningCommit != "" && runningCommit == targetCommit {
		state = wire.DeployStateIn
		detail = "running commit matches target commit"
	} else if runningCommit == "" && rawCommit != "" {
		detail = "health payload commit is not a full 40-character sha; exclusion not proven"
	}
	return wire.DeployCheckResult{
		State:          state,
		RunningCommit:  runningCommit,
		RunningVersion: runningVersion,
		CheckedAt:      v.now().UTC(),
		Detail:         detail,
		TargetURL:      target.TargetURL,
	}, nil
}

// Program wires the deploy.check handler under ext.DeployNamespace.
func Program(v *Verifier) ext.Program {
	if v == nil {
		v = NewVerifier(nil, nil)
	}
	return ext.Program{
		ID:       extensionID,
		Version:  extensionVersion,
		Manifest: Manifest,
		Init: func(_ context.Context, init *ext.Init, _ *ext.Hub) (map[string]any, error) {
			if init != nil {
				var cfg config
				if err := init.Config(&cfg); err == nil {
					env := normalizeEnv(cfg.Environment)
					repo := normalizeRepo(cfg.Repository)
					endpoint := strings.TrimSpace(cfg.EndpointURL)
					if env != "" && repo != "" && endpoint != "" {
						v.mu.Lock()
						v.targets[env+":"+repo] = target{
							EndpointURL: endpoint,
							TargetURL:   strings.TrimSpace(cfg.TargetURL),
						}
						v.mu.Unlock()
					}
				}
			}
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{
			ext.DeployNamespace: ext.Methods{
				"check": ext.Method(v.Check),
			}.For(contributionID),
		},
	}
}

// Serve runs the stdio extension loop until EOF.
func Serve(ctx context.Context, in io.Reader, out io.Writer, v *Verifier) error {
	if err := ext.Serve(ctx, in, out, Program(v)); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}
