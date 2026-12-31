// Package claudemodels is Claude Code's models on this computer: which it lists, what a start uses by default, and one
// isolated request to one of them.
//
//persona:layer library
package claudemodels

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/catalogsupport"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	family       = string(agentexec.FamilyClaude)
	configDirEnv = "CLAUDE_CONFIG_DIR"
)

// Host reads the launcher configuration only the node has.
type Host interface {
	// StartSettings is the --settings of a headless run of launcher in cwd: ours with the launcher's own. configDirs is
	// the profile the run uses when it is not the user's.
	StartSettings(ctx context.Context, launcher, ours, cwd string, configDirs ...string) string
	// OwnSettings is the --settings launcher itself passes and that file as shown to the user. known is false where a
	// launcher cannot be looked into.
	OwnSettings(ctx context.Context, launcher string) (arg, shown string, known bool)
	// SettingsFile reads what a launcher passes as --settings, or a profile's file.
	SettingsFile(arg, cwd string) ([]byte, error)
	// UserChoice is the model and effort level of the user's own settings.json.
	UserChoice() (model, effort string)
	// GatewayModels is what m's gateway lists for the /model menu.
	GatewayModels(ctx context.Context, m proto.ManagedLauncher) []proto.AgentModel
	Home() string
}

// Catalog answers with the CLI's initialize list, its launcher's configured default and a managed gateway's models.
type Catalog struct {
	shell agentexec.LauncherShell
	facts agentexec.LauncherFacts
	host  Host
}

var (
	_ agentexec.ModelCatalog      = Catalog{}
	_ agentexec.DefaultingCatalog = Catalog{}
)

// NewCatalog is the source of one node.
func NewCatalog(shell agentexec.LauncherShell, facts agentexec.LauncherFacts, host Host) Catalog {
	return Catalog{shell: shell, facts: facts, host: host}
}

func (c Catalog) Models(ctx context.Context, ask agentexec.CatalogAsk) (agentexec.CatalogAnswer, error) {
	var gateway []proto.AgentModel
	var wg sync.WaitGroup
	if m, ok := c.facts.Managed(ask.Launcher); ok && m.AgentType() == family {
		// The CLI's answer has a gateway's models only when its discovery cache was that gateway's.
		wg.Go(func() { gateway = c.host.GatewayModels(ctx, m) })
	}
	res, err := catalogsupport.WithModelCheck(
		func() error { return c.facts.PassesModel(ctx, ask.Launcher) },
		func() (proto.LauncherModels, error) { return c.list(ctx, ask.Launcher) },
	)
	wg.Wait()
	if err != nil {
		return agentexec.CatalogAnswer{}, err
	}
	res.Models = modelswitch.WithGatewayModels(res.Models, gateway)
	return agentexec.CatalogAnswer{Models: res}, nil
}

// list asks the CLI in an empty directory and marks the default its launcher configures.
func (c Catalog) list(ctx context.Context, launcher string) (proto.LauncherModels, error) {
	dir, err := os.MkdirTemp("", "persona-models-")
	if err != nil {
		return proto.LauncherModels{}, err
	}
	defer os.RemoveAll(dir)
	command, err := c.Command(ctx, launcher, dir)
	if err != nil {
		return proto.LauncherModels{}, err
	}
	cmd, err := c.shell.Command(ctx, command)
	if err != nil {
		return proto.LauncherModels{}, err
	}
	models, err := catalogsupport.Dialog(ctx, launcher, cmd, c.shell.ErrorDetail, List)
	if err != nil {
		return proto.LauncherModels{}, claudeMissingRefusal(launcher, err)
	}
	models, local := c.settingsDefault(ctx, launcher, dir, models)
	return proto.LauncherModels{Agent: family, Models: models, LocalDefault: local}, nil
}

// claudeMissingRefusal codes a Claude catalog probe failure as claude_missing when the CLI executable is absent,
// instead of surfacing it as an opaque internal node error (HTTP 502).
func claudeMissingRefusal(launcher string, err error) error {
	var re *rpc.Error
	if errors.As(err, &re) && re.Code != "" {
		return err
	}
	var lines []string
	notFound := false
	if stderr, exitCode, ok := catalogsupport.DialogFailure(err); ok {
		notFound = exitCode == 127
		for _, l := range strings.Split(stderr, "\n") {
			if clean := strings.TrimSpace(textfmt.StripTerminalEscapes(l)); clean != "" {
				lines = append(lines, clean)
			}
		}
	} else if errors.Is(err, os.ErrNotExist) || errors.Is(err, exec.ErrNotFound) {
		notFound = true
	}
	if len(lines) == 0 && !notFound {
		return err
	}
	if !claude.MissingFromLines(launcher, lines, notFound) {
		return err
	}
	data, _ := json.Marshal(map[string]string{"delivered": "none", "launcher": launcher})
	return &rpc.Error{Code: proto.CodeClaudeMissing, Message: err.Error(), Data: data}
}

// Command asks launcher for its models in dir. A managed launcher skips the shell when the CLI and its interpreter are
// already available; a local one goes through it, whose rc files may export the credentials it uses.
func (c Catalog) Command(ctx context.Context, launcher, dir string) (agentexec.CatalogCommand, error) {
	m, managed := c.facts.Managed(launcher)
	managed = managed && !m.Local
	out := agentexec.CatalogCommand{Dir: dir}
	var configDir string
	var configDirs []string
	if managed && UsesDefaultProfile(m) {
		// The default profile can hold another gateway's model settings and discovery cache.
		configDir = filepath.Join(dir, "claude-config")
		if err := os.Mkdir(configDir, 0o700); err != nil {
			return out, fmt.Errorf("create temporary Claude config directory: %w", err)
		}
		configDirs = []string{configDir}
		out.Env = []string{configDirEnv + "=" + configDir}
	}
	// No hooks: this claude is no session of the user's (Persona's own, or a hook of theirs, would see one start).
	ours := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(ours, []byte(`{"disableAllHooks":true}`), 0o600); err != nil {
		return out, err
	}
	out.Args = []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--settings", c.host.StartSettings(ctx, launcher, ours, dir, configDirs...)}
	if managed && c.shell.Direct(family) {
		out.Managed = launcher
		return out, nil
	}
	out.Script = c.shell.Launcher(launcher)
	if runtime.GOOS != "windows" {
		out.Script += ` "$@"`
	}
	if configDir != "" {
		// The shell's startup files may export a different profile. Pin this probe's profile on the launcher command.
		out.Script = hostproc.LocalEnvironment(configDirEnv, configDir, out.Script)
	}
	return out, nil
}

// UsesDefaultProfile: a managed launcher of a custom gateway that leaves profile selection to the node or shell.
func UsesDefaultProfile(m proto.ManagedLauncher) bool {
	if m.AgentType() != family || modelswitch.AnthropicEndpoint(modelswitch.ManagedBaseURL(m)) {
		return false
	}
	return !slices.ContainsFunc(modelswitch.LauncherEnvVars(m.Env), func(kv [2]string) bool { return kv[0] == configDirEnv })
}
