package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/claude"
)

const claudePowerShellToolEnv = claude.PowerShellToolEnv

// claudePowerShellPolicy changes only the session overlay; the user's profile files stay untouched. The map is the
// typed JSON boundary: node validates and extracts PATH, the sink owns the path decision.
func claudePowerShellPolicy(settings map[string]any, pwsh string) error {
	env, ok := settings["env"].(map[string]any)
	if settings["env"] != nil && !ok {
		return errors.New("Claude settings.env must be an object")
	}
	if env == nil {
		env = map[string]any{}
	}
	settingsPath, hasSettingsPath := "", false
	for key, value := range env {
		if strings.EqualFold(key, "PATH") {
			path, valid := value.(string)
			if !valid {
				return errors.New("Claude settings PATH must be a string")
			}
			settingsPath, hasSettingsPath = path, true
			delete(env, key)
		}
	}
	env[claudePowerShellToolEnv] = "1"
	env["PATH"] = claude.ResolvePowerShellPath(settingsPath, os.Getenv("PATH"), pwsh, hasSettingsPath)
	settings["env"], settings["defaultShell"] = env, "powershell"
	return nil
}

func claudePowerShellSettings(ctx context.Context, dir, settings, cwd, home string) (string, error) {
	if runtime.GOOS != "windows" {
		return settings, nil
	}
	if dir == "" {
		return "", errors.New("Claude PowerShell policy requires the node data directory")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	pwsh, err := windowsLoginShell()
	if err != nil {
		return "", err
	}
	merged := map[string]any{}
	if settings != "" {
		merged, err = readLauncherSettings(settings, cwd, home)
		if err != nil {
			return "", errors.New("cannot read Claude session settings for the PowerShell policy")
		}
		if merged == nil {
			merged = map[string]any{}
		}
	}
	if err := claudePowerShellPolicy(merged, pwsh); err != nil {
		return "", err
	}
	raw, err := json.Marshal(merged)
	if err != nil {
		return "", err
	}
	return writeModelSettings(dir, "powershell-tools", raw)
}

func (n *Node) claudePowerShellStartSettings(ctx context.Context, launcher, cwd, settings string) (string, error) {
	if runtime.GOOS != "windows" {
		return settings, nil
	}
	if _, managed := n.managedLauncher(launcher); !managed && launcher != "" && launcher != "claude" {
		// An opaque launcher owns its settings/auth: prefer PowerShell via process env, not replaced config.
		return settings, nil
	}

	return claudePowerShellSettings(ctx, n.dir, settings, cwd, n.home)
}

func claudePowerShellArgs(ctx context.Context, dir string, argv []string) ([]string, error) {
	if runtime.GOOS != "windows" {
		return argv, nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	home, _ := os.UserHomeDir()
	path, err := claudePowerShellSettings(ctx, dir, settingsArg(argv), cwd, home)
	if err != nil {
		return nil, err
	}
	return claude.RewriteSettingsArgs(argv, path)
}
