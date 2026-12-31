package node

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/taskworkspace/local/managedworkspace"
	"github.com/nwverse/persona/server/internal/proto"
)

// The destination owns path resolution: the hub cannot resolve a remote symlink.
func (n *Node) guardAgentDirectory(ctx context.Context, cwd string) error {
	cwd = proto.ExpandHome(strings.TrimSpace(cwd), n.home)
	resolved, states, blocked := managedworkspace.CheckAgentDirectory(cwd, n.dir, identity.DataDir(n.home))
	for _, path := range []string{cwd, resolved} {
		blocked = blocked || identity.IsAssistantDir(path) || n.guestPaths(nil).Extension(path) || n.guestPaths(nil).Room(path)
	}
	cwd = resolved
	candidate, statErr := os.Stat(cwd)
	for _, state := range states {
		dirs, _ := os.ReadDir(state)
		for _, dir := range dirs {
			low := strings.ToLower(dir.Name())
			if low == "guest-meeting" {
				meetings := filepath.Join(state, dir.Name())
				if info, err := os.Stat(meetings); statErr == nil && err == nil {
					if os.SameFile(candidate, info) {
						blocked = true
					} else if sessionassistant.UUIDPattern.MatchString(strings.ToLower(filepath.Base(cwd))) {
						if parent, err := os.Stat(filepath.Dir(cwd)); err == nil && os.SameFile(parent, info) {
							blocked = true
						}
					}
				}
				continue
			}
			if low != "guest" && low != "assistant" && !strings.HasPrefix(low, "assistant-m-") && !identity.IsManagerDirName(low, identity.SpaceHealth) {
				continue
			}
			expected := filepath.Join(state, dir.Name())
			if dir.Type()&os.ModeSymlink != 0 && managedworkspace.ProtectedAlias(cwd, expected, low) || sessionassistant.FoldGuestPath(cwd) == sessionassistant.FoldGuestPath(expected) || low == "guest" && sessionassistant.PathEqualOrUnder(cwd, expected) {
				blocked = true
			}
			info, err := os.Stat(expected)
			if statErr == nil && err == nil && os.SameFile(candidate, info) {
				blocked = true
			}
		}
	}
	if blocked {
		return refusal("agent_assistant_workspace", i18n.T(i18n.From(ctx), "rpc-errors.agent_assistant_workspace"), nil)
	}
	return nil
}

// agentRulesFile holds optional standing rules for new Agents started with input (#13642, #30491).
// They travel with the caller's task instructions. Blank starts and resumes skip this file.
const agentRulesFile = "agent-rules.md"

// agentStartRules is rules followed by this computer's agent-rules.md when it has text, else rules as they are (no
// file, an empty one, or one that cannot be read).
func (n *Node) agentStartRules(rules string) string {
	if n.dir == "" {
		return rules
	}
	raw, err := os.ReadFile(filepath.Join(n.dir, agentRulesFile))
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("agent rules: %v", err)
		}
		return rules
	}
	own := strings.TrimSpace(string(raw))
	if own == "" {
		return rules
	}
	return strings.TrimSpace(rules + "\n\n" + own)
}
