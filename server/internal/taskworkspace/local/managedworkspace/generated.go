package managedworkspace

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// Only Git's ignored records reach this classifier. A directory name alone
// never authorizes deleting a collapsed listing, nested repository or link.
type dependencyRoots map[string]dependencyInputs

type dependencyInputs struct {
	manifest bool
	lockfile bool
}

func (roots dependencyRoots) generated(checkout, rel string) bool {
	if !fs.ValidPath(rel) || strings.Contains(rel, "\\") {
		return false
	}
	parts := strings.Split(rel, "/")
	for _, part := range parts {
		lower := strings.ToLower(part)
		if lower == ".git" || strings.HasPrefix(lower, ".env") || lower == ".npmrc" {
			return false
		}
	}
	file := filepath.Join(checkout, filepath.FromSlash(rel))
	if NoLinks(filepath.Dir(file)) != nil {
		return false
	}
	dirs := parts[:len(parts)-1]
	// Git may enumerate individual ignored files inside an unborn repository.
	parent := checkout
	for _, name := range dirs {
		parent = filepath.Join(parent, name)
		if _, err := os.Lstat(filepath.Join(parent, ".git")); !os.IsNotExist(err) {
			return false
		}
	}
	info, err := os.Lstat(file)
	if err != nil {
		return false
	}
	if i := slices.Index(dirs, "node_modules"); i >= 0 {
		root := path.Dir(strings.Join(parts[:i+1], "/"))
		if _, seen := roots[root]; !seen {
			roots[root] = dependencyInputs{}
		}
		return dependencyFile(filepath.Join(checkout, root, "node_modules"), parts[i+1:], info.Mode())
	}
	if !info.Mode().IsRegular() {
		return false
	}
	for i, dir := range dirs {
		tail := parts[i+1:]
		switch dir {
		case "__pycache__":
			return len(tail) == 1 && strings.HasSuffix(tail[0], ".pyc")
		case ".pytest_cache":
			switch strings.Join(tail, "/") {
			case ".gitignore", "CACHEDIR.TAG", "README.md", "v/cache/nodeids", "v/cache/lastfailed", "v/cache/stepwise":
				return true
			}
			return false
		case "dist":
			switch path.Ext(rel) {
			case ".js", ".mjs", ".cjs", ".css", ".html", ".wasm", ".map":
				return true
			}
			return false
		}
	}
	return false
}

func dependencyFile(dir string, tail []string, mode fs.FileMode) bool {
	if len(tail) == 1 {
		return mode.IsRegular() && (tail[0] == ".package-lock.json" || tail[0] == ".modules.yaml" || tail[0] == ".yarn-integrity")
	}
	if tail[0] == ".bin" && len(tail) == 2 && mode&fs.ModeSymlink != 0 {
		link, err := os.Readlink(filepath.Join(dir, ".bin", tail[1]))
		if err != nil || filepath.IsAbs(link) {
			return false
		}
		target := filepath.Join(dir, ".bin", link)
		if !strings.HasPrefix(target, dir+string(filepath.Separator)) || NoLinks(target) != nil {
			return false
		}
		info, err := os.Lstat(target)
		return err == nil && info.Mode().IsRegular()
	}
	if !mode.IsRegular() {
		return false
	}
	n := 1
	if strings.HasPrefix(tail[0], "@") {
		n++
	}
	if len(tail) <= n {
		return false
	}
	manifest := filepath.Join(dir, filepath.Join(tail[:n]...), "package.json")
	info, err := os.Lstat(manifest)
	return err == nil && info.Mode().IsRegular()
}

// Require both inputs in the clean index of the owning project. Reuse
// the streamed index inspection instead of spawning Git per dependency.
func (roots dependencyRoots) observeTracked(checkout, rel string) {
	if len(roots) == 0 {
		return
	}
	dir := path.Dir(rel)
	entry, ok := roots[dir]
	if !ok {
		return
	}
	switch path.Base(rel) {
	case "package.json":
		entry.manifest = regularInput(checkout, rel)
	case "package-lock.json", "npm-shrinkwrap.json", "pnpm-lock.yaml", "yarn.lock":
		entry.lockfile = entry.lockfile || regularInput(checkout, rel)
	}
	roots[dir] = entry
}

func regularInput(checkout, rel string) bool {
	info, err := os.Lstat(filepath.Join(checkout, filepath.FromSlash(rel)))
	return err == nil && info.Mode().IsRegular()
}

func (roots dependencyRoots) reproducible() bool {
	for _, entry := range roots {
		if !entry.manifest || !entry.lockfile {
			return false
		}
	}
	return true
}
