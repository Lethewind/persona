package node

import (
	"github.com/nwverse/persona/server/internal/agentexec/agy/agygeminidir"
	"github.com/nwverse/persona/server/internal/agentexec/agy/profile"
)

// Profile home/data layout and environment construction. The pure path,
// symlink and environment rules live in agentexec/agy/profile; the node root
// keeps the isolation-mode variant that depends on the node's agygeminidir.

func agyProfileHome(home, id string) string { return profile.HomeDir(home, id) }

func agyProfileData(home string) string { return profile.DataDir(home) }

func enabledAgyProfileEnv(home, id string) (map[string]string, error) {
	return profile.EnabledEnv(home, id)
}

func agyProfileEnv(home, id string) map[string]string { return profile.Env(home, id) }

func agyProfileProcessEnv(base []string, env map[string]string) []string {
	return profile.ProcessEnv(base, env)
}

func agyProfileRunEnv(base []string, home, id string) []string {
	return profile.RunEnv(base, home, id)
}

// agyProfileIsolatedEnv is an account's environment for a model.run in iso: its file sign-in in iso's data directory,
// HOME replaced only when agy does not take the folder flag.
func agyProfileIsolatedEnv(base []string, iso agygeminidir.Isolation, id string) []string {
	if !iso.ByFlag() {
		return agyProfileRunEnv(base, iso.Home(), id)
	}
	env := agyProfileEnv("", id)
	delete(env, "HOME")
	delete(env, "USERPROFILE")
	env["ANTIGRAVITY_CLI_CONFIG_DIR"], env["AGY_CLI_DISABLE_AUTO_UPDATE"] = iso.DataDir(), "true"
	return agyProfileProcessEnv(base, env)
}
