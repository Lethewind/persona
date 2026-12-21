package node

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/machineops/doctor"
)

// Node-owned extension-hook ownership: the doctor core classifies paths and
// manifests; this root resolver uses the node's pluginHost install record.

// extensionHookOwner is the name of the installed extension whose package the
// hook program is in, "" when it is not one this node installed under dataDir.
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
	if !extension.ValidID(id) || !(&pluginHost{dir: root}).owns(id) {
		return ""
	}
	if _, err := extension.ParseVersion(version); err != nil {
		return ""
	}
	dir := filepath.Join(root, id, version)
	if !doctor.HasPackageDigest(dir) {
		return ""
	}
	return doctor.PackageName(dir)
}
