package codexhome

import (
	"errors"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
)

// IsCodexAssistantAgent reports whether a live assistant process is Codex.
func IsCodexAssistantAgent(agent string) bool { return agent == "codex" }

// ErrAssistantDirectoryUnverified rejects a directory whose assistant ownership
// or session scope cannot be proven.
var ErrAssistantDirectoryUnverified = errors.New("the current manager cannot verify the assistant directory")

// AssistantDirScope is the node-owned path context for assistant directories.
// Scoped distinguishes a manager-scoped node from the user's main node; Dir is
// its session scope and DataDir overrides the default Persona data directory.
type AssistantDirScope struct {
	home    string
	dataDir string
	scope   string
	scoped  bool
}

// NewAssistantDirScope captures the node's user home, data directory and
// optional manager-session scope as values.
func NewAssistantDirScope(home, dataDir, scope string, scoped bool) AssistantDirScope {
	return AssistantDirScope{home: home, dataDir: dataDir, scope: scope, scoped: scoped}
}

// ResolvePath resolves symlinks as far as the path exists. The node supplies its
// list-pass-aware resolver; nil uses the repository's existing localpath rule.
func resolveAssistantPath(p string, resolve func(string) string) string {
	p = localpath.StripWinExtendedPath(p)
	if resolve != nil {
		return localpath.StripWinExtendedPath(resolve(p))
	}
	return localpath.ResolveExisting(p, filepath.EvalSymlinks)
}

func withinResolved(root, p string, resolve func(string) string) bool {
	if p == "" {
		return false
	}
	rel, err := filepath.Rel(resolveAssistantPath(root, resolve), resolveAssistantPath(p, resolve))
	return err == nil && rel != ".." && !hasParentPrefix(rel) && !filepath.IsAbs(rel)
}

func hasParentPrefix(rel string) bool {
	return rel == ".." || len(rel) >= 3 && rel[:3] == ".."+string(filepath.Separator)
}

// OwnedAssistantDir returns cwd when it is an assistant directory owned by
// manager (or lies inside this node's session scope), otherwise "". The path
// checks preserve the original symlink, tracks-dir and unscoped data-root rules.
func OwnedAssistantDir(cwd string, manager *string, scope AssistantDirScope, resolve func(string) string) string {
	cwd = localpath.StripWinExtendedPath(cwd)
	if !filepath.IsAbs(cwd) || manager != nil && *manager == "" {
		return ""
	}
	cwd = filepath.Clean(cwd)
	real := resolveAssistantPath(cwd, resolve)
	managerID := ""
	if manager != nil {
		managerID = *manager
	}
	if scope.scoped {
		if !withinResolved(scope.scope, real, resolve) {
			return ""
		}
		if identity.IsAssistantDir(real) && (managerID == "" || identity.IsAssistantDirOf(real, managerID)) {
			return real
		}
		if cwd == filepath.Clean(scope.scope) && identity.IsAssistantDir(cwd) &&
			(managerID == "" || identity.IsAssistantDirOf(cwd, managerID)) {
			return cwd
		}
		return ""
	}
	root := filepath.Dir(real)
	if filepath.Base(root) == identity.TracksDirName(managerID) {
		root = filepath.Dir(root)
	}
	if identity.IsAssistantDirOf(cwd, managerID) && identity.IsAssistantDirOf(real, managerID) {
		dataDir := scope.dataDir
		if dataDir == "" {
			dataDir = identity.DataDir(scope.home)
		}
		if root == resolveAssistantPath(dataDir, resolve) {
			return cwd
		}
	}
	return ""
}

// CheckAssistantDir verifies an existing assistant cwd for this node. A
// non-assistant directory only needs to be inside the session scope; an
// assistant directory must additionally prove manager ownership.
func CheckAssistantDir(cwd string, manager *string, scope AssistantDirScope, resolve func(string) string) error {
	cwd = localpath.StripWinExtendedPath(cwd)
	if !filepath.IsAbs(cwd) || manager != nil && *manager == "" {
		return ErrAssistantDirectoryUnverified
	}
	real := resolveAssistantPath(cwd, resolve)
	if scope.scoped && !withinResolved(scope.scope, real, resolve) ||
		(identity.IsAssistantDir(cwd) || identity.IsAssistantDir(real)) && OwnedAssistantDir(cwd, manager, scope, resolve) == "" {
		return ErrAssistantDirectoryUnverified
	}
	return nil
}
