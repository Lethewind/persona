package desktop

import (
	"github.com/nwverse/persona/server/internal/proto"
)

// Exported entry points for the node kernel's catalog and session-list
// algorithms. The model types/fields are exported so the node package can
// alias them; the logic lives here.

// DataDirs reports the Claude Desktop data directories for goos/home.
func DataDirs(goos, home string) []string { return desktopDataDirs(goos, home) }

// FoldEarlier folds earlier transcripts into their current rows.
func FoldEarlier(list []proto.Session, earlier map[string][]ClaudeDesktopNow, before map[string][]string, keep map[string]bool) []proto.Session {
	return foldDesktopEarlier(list, earlier, before, keep)
}

// LinkSideSessions links side sessions under their parents.
func LinkSideSessions(list []proto.Session, parents map[string]string) {
	linkSideSessions(list, parents)
}

// LoopsBack reports whether id's parent chain loops.
func LoopsBack(id string, parents map[string]string) bool { return loopsBack(id, parents) }

// ReadEnvironments reads the saved-environment mirror.
func ReadEnvironments(dataDir string) ([]ClaudeDesktopEnvironment, error) {
	return readClaudeDesktopEnvironments(dataDir)
}
