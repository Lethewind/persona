package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/agentexec/claude/desktop"
	"golang.org/x/sys/windows/registry"
)

// Both desktop builds register claude://, including the packaged app whose handler has no shell command.
var openDesktopLink = openClaudeDesktopLink

var claudeDesktopLinkRegistered = func() bool {
	k, err := registry.OpenKey(registry.CLASSES_ROOT, "claude", registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	_, _, err = k.GetStringValue("URL Protocol")
	k.Close()
	return err == nil && (assocString("claude", assocStrAppID) != "" || assocString("claude", assocStrCommand) != "")
}

// A variable so tests never activate the user's desktop app.
var shellOpenClaudeDesktop = shellOpen

// openClaudeDesktopLink keeps the Windows registry probe and shell open in the
// node adapter; the validate/register/open decision lives in the desktop core.
func openClaudeDesktopLink(ctx context.Context, link string) error {
	return desktop.OpenSessionLink(ctx, link, claudeDesktopLinkRegistered, shellOpenClaudeDesktop)
}
