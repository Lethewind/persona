package doctor

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// A PermissionRequest hook in the user's settings.json can be an extension's: an extension's program on this
// computer may put its own hook there, and the user chose that by installing the extension (#11973). The
// global-permission-hooks check names such a hook's extension instead of warning about it as another tool's. The
// node root owns the install records (pluginHost); the owner predicate is injected, while the pure path/manifest
// classification lives here.

// nodePluginsDir is the directory under the node data dir where installed extensions live.
const nodePluginsDir = "node-plugins"

// pluginOwnMark is the mark the node writes into an extension's own id directory.
const pluginOwnMark = ".persona-node"

// digestPattern is the sha256 digest shape the node records after a package checksum matches.
var digestPattern = lazyre.New(`^[0-9a-f]{64}$`)

// extensionHookOwner is the default extension-ownership resolver for direct package use; the node root injects its
// pluginHost-backed resolver through Options.ExtensionOwner.
func extensionHookOwner(dataDir, program string) string {
	if dataDir == "" || program == "" || !filepath.IsAbs(program) {
		return "" // a bare name runs from PATH, not from a package
	}
	root, err := filepath.EvalSymlinks(filepath.Join(dataDir, nodePluginsDir))
	if err != nil {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(program)
	if err != nil {
		return ""
	}
	if st, err := os.Stat(resolved); err != nil || !st.Mode().IsRegular() {
		return ""
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil {
		return ""
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) < 3 || parts[0] == ".." {
		return ""
	}
	id, version := parts[0], parts[1]
	if !extension.ValidID(id) || !pluginDirOwned(root, id) {
		return ""
	}
	if _, err := extension.ParseVersion(version); err != nil {
		return ""
	}
	dir := filepath.Join(root, id, version)
	if !hasPackageDigest(dir) {
		return ""
	}
	return packageName(dir)
}

// pluginDirOwned reports whether id carries the node's own mark (the root pluginHost.owns predicate's file shape).
func pluginDirOwned(root, id string) bool {
	base, err := os.Lstat(filepath.Join(root, id))
	if err != nil || !base.IsDir() {
		return false
	}
	st, err := os.Lstat(filepath.Join(root, id, pluginOwnMark))
	return err == nil && st.Mode().IsRegular()
}

// hasPackageDigest: dir has the .persona-digest file the node writes, holding a sha256.
func hasPackageDigest(dir string) bool {
	at := filepath.Join(dir, ".persona-digest")
	if st, err := os.Lstat(at); err != nil || !st.Mode().IsRegular() {
		return false
	}
	b, err := os.ReadFile(at)
	return err == nil && digestPattern.MatchString(strings.TrimSpace(string(b)))
}

// packageName is the name in the manifest of the package unpacked at dir (its id when it has no name), "" when there
// is no manifest to read.
func packageName(dir string) string {
	f, err := os.Open(extension.ManifestPath(dir))
	if err != nil {
		return ""
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, extension.ManifestMost+1))
	if err != nil || len(b) > extension.ManifestMost {
		return ""
	}
	var m struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if json.Unmarshal(b, &m) != nil || !extension.ValidID(m.ID) {
		return ""
	}
	if name := strings.TrimSpace(m.Name); name != "" {
		return shorten(name, 40)
	}
	return m.ID
}

// hookProgram is the program a settings.json hook runs: its command when the hook lists args, else the first word of
// the command line (shellFirstWord). A leading ~/, $HOME/ or ${HOME}/ is the home directory, which is how hooks
// written for any machine name it.
func hookProgram(command string, args []string) string {
	p := command
	if args == nil {
		p = shellFirstWord(command)
	}
	for _, prefix := range []string{"~/", "$HOME/", "${HOME}/"} {
		if rest, ok := strings.CutPrefix(p, prefix); ok {
			home, err := os.UserHomeDir()
			if err != nil || home == "" {
				return ""
			}
			return filepath.Join(home, rest)
		}
	}
	return p
}
