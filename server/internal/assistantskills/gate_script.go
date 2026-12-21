package assistantskills

import (
	"os"
	"path/filepath"
	"strings"
)

// GateScript finds a command gate's skill script in the runtime views for cwd,
// the owner's user skills, or the main assistant's prepared views. Spaces and
// other managed working directories do not necessarily have their own full
// skill copy, but their terminals still need the same gate command wrapper.
// The returned path stays inside one of the skill roots.
func GateScript(cwd, mainCwd, userDir, script string) string {
	if script == "" || filepath.IsAbs(filepath.FromSlash(script)) {
		return ""
	}
	var roots, trustedRealRoots []string
	addViews := func(dir string) {
		if dir == "" {
			return
		}
		base, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return
		}
		for _, view := range []string{".agents", ".claude"} {
			root := filepath.Join(base, view, "skills")
			real, err := filepath.EvalSymlinks(root)
			if err != nil {
				continue
			}
			roots = append(roots, root)
			// A linked view may point into another trusted skill tree, but
			// replacing the view itself must not create a new trusted root.
			if real == root {
				trustedRealRoots = append(trustedRealRoots, real)
			}
		}
	}
	addViews(cwd)
	if userDir != "" {
		if real, err := filepath.EvalSymlinks(userDir); err == nil {
			roots = append(roots, real)
			trustedRealRoots = append(trustedRealRoots, real)
		}
	}
	addViews(mainCwd)
	for _, root := range roots {
		if path := skillScriptIn(root, script, trustedRealRoots); path != "" {
			return path
		}
	}
	return ""
}

func belowSkillRoot(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func skillScriptIn(root, script string, trustedRealRoots []string) string {
	path := filepath.Join(root, filepath.FromSlash(script))
	if !belowSkillRoot(root, path) {
		return ""
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	for _, trusted := range trustedRealRoots {
		if belowSkillRoot(trusted, real) {
			return real
		}
	}
	return ""
}
