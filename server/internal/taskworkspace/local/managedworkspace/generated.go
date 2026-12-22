package managedworkspace

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// Only Git's ignored records reach this classifier. A directory name alone
// never authorizes deleting a collapsed listing, nested repository or link.
type dependencyRoots map[string]dependencyInputs

type dependencyInputs struct {
	manifest              bool
	lockfile              bool
	needsVite, viteConfig bool
}

func (roots dependencyRoots) generated(checkout, rel string) bool {
	if !fs.ValidPath(rel) || strings.Contains(rel, "\\") {
		return false
	}
	parts := strings.Split(rel, "/")
	for _, part := range parts {
		lower := strings.ToLower(part)
		if lower == ".git" || strings.HasPrefix(lower, ".env") || lower == ".npmrc" ||
			strings.HasSuffix(lower, ".key") || strings.HasSuffix(lower, ".pem") {
			return false
		}
	}
	if isSeededCacheIgnoredPath(checkout, rel) {
		return true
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
		// Nested package managers install their own relative .bin links.
		if j := len(dirs) - 2; j > i && dirs[j] == "node_modules" && dirs[j+1] == ".bin" {
			i = j
		}
		return dependencyFile(filepath.Join(checkout, filepath.Join(dirs[:i+1]...)), parts[i+1:], info.Mode())
	}
	if !info.Mode().IsRegular() {
		return false
	}
	if tail, ok := strings.CutPrefix(rel, "web/"); ok && webOutput.MatchString(tail) {
		roots["web"] = dependencyInputs{needsVite: true}
		return true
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

// Match the individual outputs of the web build. In particular, a .zip,
// .json or image anywhere else in dist is not proof of a generated file.
var webOutput = lazyre.New(`^(?:dist/(?:` +
	`\.build\.json|browser-extension\.zip|third-party-licenses\.txt|manifest\.webmanifest|` +
	`apple-touch-icon\.png|app-icon(?:-dark|-maskable)?(?:-64|-128|-192|-512)?\.png|` +
	`assets/[^/]+-[\w-]{8}\.(?:svg|webp|woff2|js\.br|css\.br)|` +
	`public-review/review-assets/graph\.json|public-share/share-assets/graph\.json)|` +
	`(?:public|dist)/pake/(?:client\.wasm|wasm_exec\.js|THIRD_PARTY_NOTICES\.txt|\.pake-build-stamp\.json))$`)

var nodeBuildCache = lazyre.New(`^(?:` +
	`\.vite/deps/(?:_metadata\.json|package\.json|[^/]+\.js(?:\.map)?)|` +
	`\.vite/vitest/[a-f0-9]{40}/results\.json|` +
	`\.cache/tsc/(?:declarations/.+\.d\.ts|[^/]+\.tsbuildinfo)|` +
	`\.cache/node-compile-cache/v[\w.-]+/[0-9a-f]{8}|` +
	`\.cache/persona-i18n-catalogs/[0-9a-f]{24}\.json)$`)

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
	if tail[0] == ".cache" || tail[0] == ".vite" {
		return nodeBuildCache.MatchString(strings.Join(tail, "/"))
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

// Require build inputs in the clean index of the owning project. Reuse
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
	case "vite.config.ts":
		entry.viteConfig = regularInput(checkout, rel)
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
		if !entry.manifest || !entry.lockfile || entry.needsVite && !entry.viteConfig {
			return false
		}
	}
	return true
}
