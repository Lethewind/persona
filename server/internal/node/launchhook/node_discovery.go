// Node.js interpreter discovery for env-node launchers: nvm/fnm version
// directories, the newest installed fnm binary, and the paired node prefix an
// npm-linked launcher resolves to. The rules used to live in the node root
// package (launcher_nodejs.go); the Node orchestration call sites keep thin
// wrappers here.

package launchhook

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	machineprobe "github.com/nwverse/persona/server/internal/machineops/probe"
)

// NvmVersionsDirs returns the nvm node version directories to scan.
func NvmVersionsDirs(home string) []string {
	standard := filepath.Join(home, ".nvm", "versions", "node")
	if root := os.Getenv("NVM_DIR"); filepath.IsAbs(root) {
		if configured := filepath.Join(root, "versions", "node"); configured != standard {
			return []string{configured, standard}
		}
	}
	return []string{standard}
}

// FnmVersionsDirs returns the fnm node version directories, de-duplicated in
// discovery order.
func FnmVersionsDirs(home string) []string {
	var raw []string
	if root := os.Getenv("FNM_DIR"); filepath.IsAbs(root) {
		raw = append(raw, filepath.Join(root, "node-versions"))
	}
	if xdg := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(xdg) {
		raw = append(raw, filepath.Join(xdg, "fnm", "node-versions"))
	}
	if runtime.GOOS == "windows" {
		for _, k := range []string{"APPDATA", "LOCALAPPDATA"} {
			if base := os.Getenv(k); filepath.IsAbs(base) {
				raw = append(raw, filepath.Join(base, "fnm", "node-versions"))
			}
		}
	}
	raw = append(raw,
		filepath.Join(home, ".local", "share", "fnm", "node-versions"),
		filepath.Join(home, "Library", "Application Support", "fnm", "node-versions"),
		filepath.Join(home, ".fnm", "node-versions"),
	)
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, dir := range raw {
		clean := filepath.Clean(dir)
		if seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	return out
}

// FnmNodePaths returns Node.js binaries installed by fnm, newest version first within each fnm directory.
func FnmNodePaths(home string) []string {
	relGlob := filepath.Join("*", "installation", "bin", "node")
	if runtime.GOOS == "windows" {
		relGlob = filepath.Join("*", "installation", "node.exe")
	}
	var out []string
	seen := map[string]bool{}
	for _, dir := range FnmVersionsDirs(home) {
		paths, _ := filepath.Glob(filepath.Join(dir, relGlob))
		prefix := dir + string(filepath.Separator)
		slices.SortFunc(paths, func(a, b string) int {
			va, _, _ := strings.Cut(strings.TrimPrefix(a, prefix), string(filepath.Separator))
			vb, _, _ := strings.Cut(strings.TrimPrefix(b, prefix), string(filepath.Separator))
			return machineprobe.CompareVersionNames(vb, va)
		})
		for _, p := range paths {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

// LauncherNodeDir finds the interpreter paired with an env-node launcher. npm links bin/<command> to
// lib/node_modules/<package>/… under the same installation prefix, including when another bin links to the command.
func LauncherNodeDir(exe string) (dir string, needsNode bool) {
	if runtime.GOOS == "windows" {
		return "", false
	}
	script, err := filepath.EvalSymlinks(exe)
	if err != nil || !EnvNodeScript(script) {
		return "", false
	}
	scriptDir := filepath.Dir(script)
	for dir := scriptDir; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		parent := filepath.Dir(dir)
		if filepath.Base(dir) == "node_modules" && filepath.Base(parent) == "lib" {
			bin := filepath.Join(filepath.Dir(parent), "bin")
			if HasLauncherNode(bin) {
				return bin, true
			}
		}
	}
	if filepath.Base(scriptDir) == "bin" && HasLauncherNode(scriptDir) {
		return scriptDir, true
	}
	if bin := filepath.Dir(exe); HasLauncherNode(bin) {
		return bin, true
	}
	return "", true
}

// HasLauncherNode reports whether dir contains an executable regular node binary.
func HasLauncherNode(dir string) bool {
	if !filepath.IsAbs(dir) {
		return false
	}
	st, err := os.Stat(filepath.Join(dir, "node"))
	return err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0
}

// EnvNodeScript reports whether path is a regular file whose shebang is exactly "/usr/bin/env node".
func EnvNodeScript(path string) bool {
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var head [64]byte
	n, _ := f.Read(head[:])
	line, _, _ := strings.Cut(string(head[:n]), "\n")
	line, ok := strings.CutPrefix(line, "#!")
	return ok && slices.Equal(strings.Fields(line), []string{"/usr/bin/env", "node"})
}
