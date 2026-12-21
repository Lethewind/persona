// Bypass hook ownership markers and command matching for seeded assistant
// profiles. The settings-map filtering stays at the node edge because it reads
// decoded JSON maps; this leaf owns the string rule.
//
//persona:layer application
package assistant

import "strings"

// BypassHookTags are the stable ownership markers written by
// agent-bypass-allow (and its former public ID). Do not import a permission
// hook merely because it happens to be in the user's default directory.
var BypassHookTags = []string{
	"--persona-extension=agent-bypass-allow",
	"--persona-extension=claude-bypass-allow",
}

// IsBypassHookCommand reports whether a hook command carries an extension
// ownership marker as its final suffix. A suffix match (rather than a token
// boundary) is intentional: the marker is the last argument of the command.
func IsBypassHookCommand(command string) bool {
	command = strings.TrimSpace(command)
	for _, tag := range BypassHookTags {
		if strings.HasSuffix(command, tag) {
			return true
		}
	}
	return false
}
