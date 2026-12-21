package desktop

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// This file sinks the Claude Desktop model-list fetch/probe engines that used
// to live in internal/node/claudedesktop_models.go. The shared launcher model
// cache stays in the node kernel (it also serves agy/workagent/recovery); the
// node cache calls these engines through its adapter. The process/HTTP
// transport helpers remain node-owned and arrive via DesktopModelsPort.

// DesktopExecDeps are the executable-discovery primitives the sink needs. The
// node adapter supplies the GOOS-split program/CLI helpers and the test
// redirectable directory/CLI variables.
type DesktopExecDeps interface {
	DesktopCLI() (string, error)
	CLIsIn(goos string, dirs []string) []string
	Program(path string) (string, []string, error)
	Dirs(home string) []string
}

// DesktopModelsPort is the node capability surface for the model engines.
type DesktopModelsPort interface {
	DesktopExecDeps

	Home() string
	Logf(format string, args ...any)
	Redact(s string) string

	// Gateway transport and timeouts (read live node knobs).
	GatewayClient(env map[string]string) *http.Client
	GatewayTimeout() time.Duration

	// Headless CLI probe.
	CLITimeout() time.Duration
	SeedEnv(env []string) []string
	PrepareChild(cmd *exec.Cmd)
	KillGroup(cmd *exec.Cmd)
	ModelList(stdin io.Writer, stdout io.Reader) ([]proto.AgentModel, error)
}

// DesktopModelsFlow runs the gateway/CLI model fetch engines.
type DesktopModelsFlow struct {
	port DesktopModelsPort
}

// NewDesktopModelsFlow builds the flow for a node adapter.
func NewDesktopModelsFlow(port DesktopModelsPort) *DesktopModelsFlow {
	return &DesktopModelsFlow{port: port}
}

// DesktopModelsExecutable locates the CLI that writes/seeds a desktop session:
// the configured CLI first, then a bundled one under the platform data dirs.
func DesktopModelsExecutable(home string, deps DesktopExecDeps) (string, error) {
	if exe, err := deps.DesktopCLI(); err == nil {
		return exe, nil
	}
	for _, cli := range deps.CLIsIn(runtime.GOOS, deps.Dirs(home)) {
		if _, _, err := deps.Program(cli); err == nil {
			return cli, nil
		}
	}
	return "", fmt.Errorf("claude executable not found")
}

// ProfileModels queries the active gateway profile and falls back to its static
// inference models when the gateway is unreachable.
func (f *DesktopModelsFlow) ProfileModels(ctx context.Context, cfg AppConfig) []proto.AgentModel {
	if models := f.QueryGatewayModels(ctx, cfg); len(models) > 0 {
		return models
	}
	return StaticProfileModels(cfg)
}

// QueryGatewayModels asks the profile's inference gateway for /v1/models and
// maps the payload through the desktop catalog rules. It never logs the key.
func (f *DesktopModelsFlow) QueryGatewayModels(ctx context.Context, cfg AppConfig) []proto.AgentModel {
	base := strings.TrimRight(cfg.BaseURL(), "/")
	if base == "" || cfg.APIKey() == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), f.port.GatewayTimeout())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/models", nil)
	if err != nil {
		return nil
	}
	apiKey := cfg.APIKey()
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("x-api-key", apiKey)
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("User-Agent", "claude-desktop")
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	resp, err := f.port.GatewayClient(env).Do(req)
	if err != nil {
		f.port.Logf("launcher %s: desktop gateway model list: %v", DesktopLauncherName, f.port.Redact(err.Error()))
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		f.port.Logf("launcher %s: desktop gateway model list answered %d", DesktopLauncherName, resp.StatusCode)
		return nil
	}
	return MapGatewayModels(io.LimitReader(resp.Body, 16<<20), cfg)
}

// ListCLIModels asks the desktop CLI (or PATH claude) for its model list via a
// headless stream-json probe with a hooks-disabled settings file.
func (f *DesktopModelsFlow) ListCLIModels(ctx context.Context) ([]proto.AgentModel, error) {
	exe, err := DesktopModelsExecutable(f.port.Home(), f.port)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "persona-desktop-models-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	ours := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(ours, []byte(`{"disableAllHooks":true}`), 0o600); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), f.port.CLITimeout())
	defer cancel()
	program, prefix, err := f.port.Program(exe)
	if err != nil {
		return nil, err
	}
	argv := append(prefix, "-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--settings", ours)
	cmd := exec.CommandContext(ctx, program, argv...)
	cmd.Dir = dir
	cmd.Env = f.port.SeedEnv(os.Environ())
	f.port.KillGroup(cmd)
	f.port.PrepareChild(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	defer func() {
		_ = cmd.Cancel()
		_ = cmd.Wait()
	}()
	type result struct {
		models []proto.AgentModel
		err    error
	}
	done := make(chan result, 1)
	go func() {
		models, err := f.port.ModelList(stdin, stdout)
		done <- result{models, err}
	}()
	select {
	case r := <-done:
		return r.models, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
