package guest

import (
	"cmp"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	execassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
)

// Prepare creates a guest directory, writes only the room instructions and
// advertises the meeting capabilities the hub may use for this room.
func (d Paths) Prepare(params json.RawMessage) (any, error) {
	relDir, claudeMD, kind, err := nodekit.ParseGuestPrepare(params, execassistant.GuestMeeting, execassistant.MeetingRoomDir)
	if err != nil || filepath.IsAbs(relDir) {
		return nil, cmp.Or(err, errors.New("bad guest dir"))
	}
	dir, err := PreparedDir(d.dir, d.home, relDir)
	if err != nil {
		return nil, err
	}
	if d.OwnerPath(dir) {
		return nil, errors.New("bad guest dir")
	}
	if err := nodekit.WriteGuestInstructions(dir, claudeMD); err != nil {
		return nil, err
	}
	return nodekit.GuestPrepareReply(dir, kind, execassistant.GuestMeeting, execassistant.GuestMaxMeetingTools), nil
}

// StartProfile chooses the profile a start asks profile selection
// for: the asked one, or the legacy meeting-room profile for a new room start
// on a node without session scope. A private profile is a new config directory with no login in it (no credentials, no
// settings.json with a gateway's token), and the room answered every question "Not logged in".
func StartProfile(asked, guestKind string, resume, hasSessionScope bool) string {
	if !resume && asked == "" && !hasSessionScope && guestKind == execassistant.GuestMeeting {
		return "legacy"
	}
	return asked
}

// InstructionExcludes keeps the owner's profile and ancestor instructions out
// of guest sessions. Project settings can still load CLAUDE.md, AGENTS.md
// and rules above the working directory (#5786).
func InstructionExcludes(cwd, home, configDir string, visitor bool) []string {
	exclude := execassistant.ClaudeMdExcludeFiles
	if visitor {
		exclude = execassistant.VisitorClaudeMdExcludeFiles
	}
	return exclude(cwd, home, configDir, execassistant.DefaultPathResolver().RealPath, os.Getenv("CLAUDE_CONFIG_DIR"))
}

// Settings filters both the launcher and profile before adding Persona's
// hooks. A visitor Agent and a visitor assistant use different hook files.
func (d Sessions) Settings(id, cwd, configDir, settings string, personaHooks, visitor, isAssistant bool, read func(string, string, string) (map[string]any, error)) (dir, name string, data []byte, err error) {
	hookPath := ""
	if personaHooks {
		hookPath = filepath.Join(d.paths.dir, map[bool]string{true: "claude-settings.json", false: "assistant-settings.json"}[visitor && !isAssistant])
	}
	excludes := InstructionExcludes(cwd, d.paths.home, configDir, visitor)
	b, err := nodekit.BuildIsolatedSettings(configDir, settings, hookPath, cwd, d.paths.home, execassistant.GuestSettingsKeys, excludes, visitor, read)
	if err != nil {
		return "", "", nil, err
	}
	return cmp.Or(d.paths.dir, filepath.Join(d.paths.home, ".persona")), nodekit.IsolatedSettingsName(id, visitor, d.Kind(id) == execassistant.GuestMeeting), b, nil
}
