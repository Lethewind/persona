package codexstart

import (
	"os"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdiscovery"
)

// AttachArgs builds the terminal argv that resumes a prepared app-server
// thread through its remote endpoint: the launcher binary, --remote, the
// preserved --no-alt-screen switch, then "resume <thread>".
func AttachArgs(argv []string, endpoint, threadID string) []string {
	args := []string{argv[0], "--remote", endpoint}
	if slices.Contains(argv, "--no-alt-screen") {
		args = append(args, "--no-alt-screen")
	}
	return append(args, "resume", threadID)
}

// noStartupUpdate is the one extra option the native update inventory can
// recognize on a Persona terminal without weakening its exact resume match.
const noStartupUpdate = "--config=check_for_update_on_startup=false"

// A remote terminal can wait for an update even after its server has started
// the turn. Apply the default at exec, before any explicit launcher overrides.
// Plain local starts must keep their shared daemon: -c would opt them out.
func terminalArgs(argv []string) []string {
	options := argv
	if i := slices.Index(options, "--"); i >= 0 {
		options = options[:i]
	}
	if !OnRemote(options) || codexdiscovery.ProgName(argv[0]) != "codex" || slices.Contains(options, noStartupUpdate) {
		return argv
	}
	return slices.Insert(argv, 1, noStartupUpdate)
}

// InventoryResume admits only explicit, local remote resumes. The node still
// verifies the endpoint and the thread against its live inventory.
func InventoryResume(argv []string, validID func(string) bool) (endpoint, thread string) {
	if len(argv) < 2 || codexdiscovery.ProgName(argv[0]) != "codex" {
		return "", ""
	}
	endpoint, thread = AttachedThread(argv[1:])
	if !validID(thread) || !(strings.HasPrefix(endpoint, "unix://") || strings.HasPrefix(endpoint, "ws://")) {
		return "", ""
	}
	return endpoint, thread
}

// AttachedThread recognizes Persona's remote resume and the legacy resume-first
// syntax. A second endpoint, even if identical, cannot establish a unique binding.
func AttachedThread(args []string) (endpoint, thread string) {
	if len(args) > 0 && args[0] == noStartupUpdate {
		args = args[1:]
	}
	if len(args) == 4 && args[0] == "resume" && args[1] == "--remote" {
		return args[2], args[3]
	}
	if len(args) == 3 && args[0] == "resume" {
		if ep, ok := strings.CutPrefix(args[1], "--remote="); ok {
			return ep, args[2]
		}
	}
	if len(args) < 4 || args[0] != "--remote" {
		return "", ""
	}
	endpoint, rest := args[1], args[2:]
	if rest[0] == "--no-alt-screen" {
		rest = rest[1:]
	}
	if len(rest) != 2 || rest[0] != "resume" {
		return "", ""
	}
	return endpoint, rest[1]
}

// RolloutExists reports whether path is a non-empty regular rollout file.
func RolloutExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}
