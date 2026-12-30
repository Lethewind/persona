package extension

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Installing manifest.tools (docs/extensions/extensions.md "Command-line programs (tools)"). The layout, under the registry's directory:
//
//	tools/<id>/<name>-<spec hash>/pkg/…        what was downloaded and unpacked
//	tools/<id>/<name>-<spec hash>/bin/<name>   the program (a link into pkg)
//	tools/<id>/versions/<version>.json         which of those a version of the extension runs with
//	machine-tools/<id>/<name>-<path hash>/bin/<name>  a link to the machine's own copy, when that is used
//
// A spec hash is the same install, so an upgrade that keeps a tool does not download it again, and a rollback finds
// the previous version's. prune and Uninstall clean up what no kept version uses.

// ErrTools: a command-line program could not be installed.
var ErrTools = errors.New("tools failed")

// Tool limits: an unpacked tool (Node.js is about 200 MB in 6000 files), how long a check may take and how much of
// what it prints is read for the version.
const (
	toolMostBytes   = 1 << 30
	toolMostFiles   = 100000
	toolCheckWait   = 10 * time.Second
	toolCheckOutput = 64 << 10
)

// ResolvedTool is how a version of an extension runs one of its tools.
type ResolvedTool struct {
	Name    string `json:"name"`
	Title   string `json:"title,omitempty"`
	Version string `json:"version"`
	// Reused: the machine's own copy (Path), not one the hub installed.
	Reused bool `json:"reused,omitempty"`
	// Bin is the directory put on PATH (it holds <name>).
	Bin string `json:"bin"`
	// Path is the program.
	Path string `json:"path"`
}

// ToolsDir is where an extension's tools are.
func (r *Registry) ToolsDir(id string) string { return r.toolsDir(r.storageKey(id)) }

func (r *Registry) toolsDir(id string) string { return filepath.Join(r.dir, "tools", id) }

// MachineToolsDir is where an extension's links to host-installed tools live (excluded from backups, recreated on launch).
func (r *Registry) MachineToolsDir(id string) string { return r.machineToolsDir(r.storageKey(id)) }

func (r *Registry) machineToolsDir(id string) string {
	return filepath.Join(r.dir, "machine-tools", id)
}

func machineToolDirName(name, targetPath string) string {
	sum := sha256.Sum256([]byte(targetPath))
	return fmt.Sprintf("%s-%x", name, sum[:6])
}

func (r *Registry) machineToolBin(storageID, name, targetPath string) string {
	return filepath.Join(r.machineToolsDir(storageID), machineToolDirName(name, targetPath), "bin")
}

// legacyReusedToolDir is a per-(name, targetPath) directory under tools/<slot>/ readable by N-1
// binaries (which mount tools/<slot> in sandboxes and read t.Bin directly) without colliding when
// two retained extension versions reuse different host binaries for the same tool name.
func (r *Registry) legacyReusedToolDir(storageID, name, targetPath string) string {
	return filepath.Join(r.toolsDir(storageID), "machine-"+machineToolDirName(name, targetPath))
}

func (r *Registry) legacyReusedToolBin(storageID, name, targetPath string) string {
	return filepath.Join(r.legacyReusedToolDir(storageID, name, targetPath), "bin")
}

func (r *Registry) useLegacyReusedTools() bool {
	return r.LegacyReusedTools != nil && r.LegacyReusedTools()
}

func (r *Registry) toolsVersionFile(id, version string) string {
	return filepath.Join(r.toolsDir(id), "versions", version+".json")
}

// Tools are the tools a version of id runs with (nil when it has none, or they are not installed).
func (r *Registry) Tools(id, version string) []ResolvedTool {
	return r.toolsAt(r.storageKey(id), version)
}

func (r *Registry) toolsAt(storageID, version string) []ResolvedTool {
	b, err := os.ReadFile(r.toolsVersionFile(storageID, version))
	if err != nil {
		return nil
	}
	var out []ResolvedTool
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return out
}

// ToolPath is PATH with the bin directories of the tools of a version of id first, in the manifest's order of
// requirement; path unchanged when it has none.
func (r *Registry) ToolPath(id, version, path string) string {
	tools := r.Tools(id, version)
	if len(tools) == 0 {
		return path
	}
	var dirs []string
	for i := len(tools) - 1; i >= 0; i-- { // the last installed (the one that needs the others) first
		if !slices.Contains(dirs, tools[i].Bin) {
			dirs = append(dirs, tools[i].Bin)
		}
	}
	if path != "" {
		dirs = append(dirs, path)
	}
	return strings.Join(dirs, string(os.PathListSeparator))
}

// CheckReusedTools is nil when every machine program a version of id reuses is still there and, with reachable (the
// sandbox's ToolReachable, for a start in a Linux sandbox), still runs there; else the owner's words for the first that
// does not (extension-status.tool_gone, tool_outside_sandbox), naming the program and the path. Install decided to
// reuse it, and only install and upgrade decide again, so a start re-checks that the machine has not changed since:
// the link still points at the program, which is still an executable file, and the sandbox shows it and its load
// chain (#31218). It reads a few file headers and runs nothing.
func (r *Registry) CheckReusedTools(id, version string, reachable func(string) error) error {
	slot := r.storageKey(id)
	for _, t := range r.Tools(id, version) {
		if !t.Reused {
			continue
		}
		link := filepath.Join(t.Bin, t.Name)
		target, err := os.Readlink(link)
		if errors.Is(err, os.ErrNotExist) && toolNamePattern.MatchString(t.Name) && filepath.IsAbs(t.Path) &&
			filepath.Clean(t.Bin) == filepath.Clean(r.machineToolBin(slot, t.Name, t.Path)) {
			// A clean restore omits machine-tools/ (host-local links). Recreate the link only when it is absent
			// and the recorded host program is still present, executable, and visible to the sandbox; an existing
			// link pointing elsewhere still fails below.
			st, serr := os.Stat(t.Path)
			if serr != nil || !st.Mode().IsRegular() || st.Mode()&0o111 == 0 {
				return i18n.Err("extension-status.tool_gone", i18n.Args{"name": t.Name, "path": t.Path})
			}
			if reachable != nil {
				if rerr := reachable(t.Path); rerr != nil {
					path := t.Path
					if u, ok := errors.AsType[*sandbox.ToolUnreachableError](rerr); ok {
						path = u.Path()
					}
					return i18n.Err("extension-status.tool_outside_sandbox", i18n.Args{"name": t.Name, "path": path})
				}
			}
			if !r.recreateMachineToolLink(slot, version, link, t.Path) {
				return i18n.Err("extension-status.tool_gone", i18n.Args{"name": t.Name, "path": t.Path})
			}
			continue
		}
		st, serr := os.Stat(link)
		if err != nil || target != t.Path || serr != nil || !st.Mode().IsRegular() || st.Mode()&0o111 == 0 {
			return i18n.Err("extension-status.tool_gone", i18n.Args{"name": t.Name, "path": t.Path})
		}
		if reachable == nil {
			continue
		}
		if err := reachable(t.Path); err != nil {
			path := t.Path
			if u, ok := errors.AsType[*sandbox.ToolUnreachableError](err); ok {
				path = u.Path()
			}
			return i18n.Err("extension-status.tool_outside_sandbox", i18n.Args{"name": t.Name, "path": path})
		}
	}
	return nil
}

// recreateMachineToolLink recreates a missing host-tool link under r.mu so it cannot race with Uninstall removing
// tools/<slot> and machine-tools/<slot>, and never overwrites a link that appeared meanwhile pointing elsewhere.
func (r *Registry) recreateMachineToolLink(slot, version, link, targetPath string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, err := os.Stat(r.toolsVersionFile(slot, version)); err != nil {
		return false
	}
	if _, err := os.Lstat(link); err == nil {
		target, rerr := os.Readlink(link)
		return rerr == nil && target == targetPath
	} else if !errors.Is(err, os.ErrNotExist) {
		return false
	}
	return relink(link, targetPath) == nil
}

// hasPathSuffix reports whether clean absolute/relative path p ends with the given path components.
func hasPathSuffix(p string, parts ...string) bool {
	cur := filepath.Clean(p)
	for i := len(parts) - 1; i >= 0; i-- {
		if filepath.Base(cur) != parts[i] {
			return false
		}
		next := filepath.Dir(cur)
		if next == cur {
			return false
		}
		cur = next
	}
	return true
}

// legacyMachineDirMatches reports whether legacyDir looks like an untampered legacy reused-tool directory for name
// (exists on disk, has no .done marker, and its bin/<name> is absent or a symlink pointing to an allowed target path).
func legacyMachineDirMatches(legacyDir, name string, allowedTargets map[string]bool) bool {
	if _, err := os.Stat(legacyDir); err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(legacyDir, ".done")); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	link := filepath.Join(legacyDir, "bin", name)
	if _, err := os.Lstat(link); errors.Is(err, os.ErrNotExist) {
		return true
	} else if err != nil {
		return false
	}
	target, err := os.Readlink(link)
	return err == nil && allowedTargets[target]
}

// migrateReusedTools moves legacy tools/<slot>/machine-<name>/bin and tools/<slot>/machine-<name>-<hash>/bin links
// (or restored records from another runtime root) into machine-tools/<slot>/<name>-<hash>/bin so tools/ stays free of
// host-external symlinks. It is restart-safe (cleans up stale legacy directories left by an interrupted migration),
// never overwrites a tampered legacy link, and never removes a downloaded tool directory (marked with .done).
func (r *Registry) migrateReusedTools() {
	toolsRoot := filepath.Join(r.dir, "tools")
	slots, err := os.ReadDir(toolsRoot)
	if err != nil {
		return
	}
	for _, slotEntry := range slots {
		if !slotEntry.IsDir() {
			continue
		}
		slot := slotEntry.Name()
		versionsDir := filepath.Join(r.toolsDir(slot), "versions")
		verFiles, err := os.ReadDir(versionsDir)
		if err != nil {
			continue
		}
		type parsedVersion struct {
			vpath string
			tools []ResolvedTool
		}
		var parsed []parsedVersion
		// Collect all declared host paths per (legacyDir, toolName) across retained versions so an unhashed
		// legacy tools/<slot>/machine-<name> symlink shared by two versions is recognized as untampered when it
		// points to any retained version's declared target.
		knownTargets := map[string]map[string]map[string]bool{}
		addTarget := func(dir, name, target string) {
			if knownTargets[dir] == nil {
				knownTargets[dir] = map[string]map[string]bool{}
			}
			if knownTargets[dir][name] == nil {
				knownTargets[dir][name] = map[string]bool{}
			}
			knownTargets[dir][name][target] = true
		}
		for _, vf := range verFiles {
			if vf.IsDir() || !strings.HasSuffix(vf.Name(), ".json") {
				continue
			}
			vpath := filepath.Join(versionsDir, vf.Name())
			raw, err := os.ReadFile(vpath)
			if err != nil {
				continue
			}
			var tools []ResolvedTool
			if json.Unmarshal(raw, &tools) != nil || len(tools) == 0 {
				continue
			}
			parsed = append(parsed, parsedVersion{vpath: vpath, tools: tools})
			for _, t := range tools {
				if !t.Reused || !toolNamePattern.MatchString(t.Name) || !filepath.IsAbs(t.Path) {
					continue
				}
				addTarget(filepath.Join(r.toolsDir(slot), "machine-"+t.Name), t.Name, t.Path)
				addTarget(r.legacyReusedToolDir(slot, t.Name, t.Path), t.Name, t.Path)
			}
		}
		removeLegacy := map[string]bool{}
		keepLegacy := map[string]bool{}
		for _, pv := range parsed {
			changed := false
			var fileLegacy []string
			for i := range pv.tools {
				t := &pv.tools[i]
				if !t.Reused || !toolNamePattern.MatchString(t.Name) || !filepath.IsAbs(t.Path) {
					continue
				}
				unhashedLegacyDir := filepath.Join(r.toolsDir(slot), "machine-"+t.Name)
				hashedLegacyDir := r.legacyReusedToolDir(slot, t.Name, t.Path)
				hashedLegacyName := "machine-" + machineToolDirName(t.Name, t.Path)
				newBin := r.machineToolBin(slot, t.Name, t.Path)
				cleanBin := filepath.Clean(t.Bin)
				if cleanBin == filepath.Clean(newBin) {
					// Finish deleting any leftover legacy directory if a previous run crashed after rewriting vpath.
					if legacyMachineDirMatches(unhashedLegacyDir, t.Name, knownTargets[unhashedLegacyDir][t.Name]) {
						removeLegacy[unhashedLegacyDir] = true
					}
					if legacyMachineDirMatches(hashedLegacyDir, t.Name, knownTargets[hashedLegacyDir][t.Name]) {
						removeLegacy[hashedLegacyDir] = true
					}
					continue
				}
				isLocalUnhashed := cleanBin == filepath.Clean(filepath.Join(unhashedLegacyDir, "bin"))
				isLocalHashed := cleanBin == filepath.Clean(filepath.Join(hashedLegacyDir, "bin"))
				isLocalLegacy := isLocalUnhashed || isLocalHashed
				isKnownLayout := isLocalLegacy ||
					hasPathSuffix(cleanBin, "tools", slot, "machine-"+t.Name, "bin") ||
					hasPathSuffix(cleanBin, "tools", slot, hashedLegacyName, "bin") ||
					hasPathSuffix(cleanBin, "machine-tools", slot, t.Name, "bin") ||
					hasPathSuffix(cleanBin, "machine-tools", slot, machineToolDirName(t.Name, t.Path), "bin")
				if !isKnownLayout {
					continue
				}
				localLegacyDir := unhashedLegacyDir
				if isLocalHashed {
					localLegacyDir = hashedLegacyDir
				}
				if isLocalLegacy {
					oldLink := filepath.Join(t.Bin, t.Name)
					if _, lerr := os.Lstat(oldLink); lerr == nil {
						allowed := knownTargets[localLegacyDir][t.Name]
						if isLocalHashed {
							allowed = map[string]bool{t.Path: true}
						}
						if target, rerr := os.Readlink(oldLink); rerr != nil || !allowed[target] {
							keepLegacy[localLegacyDir] = true
							continue // leave tampered links or non-symlink replacements untouched for CheckReusedTools
						}
					} else if !errors.Is(lerr, os.ErrNotExist) {
						keepLegacy[localLegacyDir] = true
						continue
					}
				}
				if st, serr := os.Stat(t.Path); serr == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 {
					if err := relink(filepath.Join(newBin, t.Name), t.Path); err != nil {
						if isLocalLegacy {
							keepLegacy[localLegacyDir] = true
						}
						continue
					}
				}
				if isLocalLegacy {
					fileLegacy = append(fileLegacy, localLegacyDir)
				}
				if !isLocalUnhashed && legacyMachineDirMatches(unhashedLegacyDir, t.Name, knownTargets[unhashedLegacyDir][t.Name]) {
					fileLegacy = append(fileLegacy, unhashedLegacyDir)
				}
				if !isLocalHashed && legacyMachineDirMatches(hashedLegacyDir, t.Name, knownTargets[hashedLegacyDir][t.Name]) {
					fileLegacy = append(fileLegacy, hashedLegacyDir)
				}
				t.Bin = newBin
				changed = true
			}
			if !changed {
				continue
			}
			b, err := json.MarshalIndent(pv.tools, "", "  ")
			if err != nil || writeAtomic(pv.vpath, b) != nil {
				for _, dir := range fileLegacy {
					keepLegacy[dir] = true
				}
				continue
			}
			for _, dir := range fileLegacy {
				removeLegacy[dir] = true
			}
		}
		for dir := range removeLegacy {
			if keepLegacy[dir] {
				continue
			}
			if _, err := os.Stat(filepath.Join(dir, ".done")); errors.Is(err, os.ErrNotExist) {
				_ = os.RemoveAll(dir)
			}
		}
	}
}

// MigrateReusedToolsInDir moves legacy tools/<slot>/machine-<name>[-<hash>] reused-tool links under extDir into
// machine-tools/<slot>/<name>-<hash> so backup-included tools/ stays free of host-external symlinks.
func MigrateReusedToolsInDir(extDir string) {
	if extDir == "" {
		return
	}
	(&Registry{dir: extDir}).migrateReusedTools()
}

// MigrateRuntimeReusedTools migrates legacy reused-tool links across every non-symlink extensions/plugins
// root under a Hub or Manager runtime directory home.
func MigrateRuntimeReusedTools(home string) {
	for _, extDir := range runtimeExtensionDirs(home) {
		MigrateReusedToolsInDir(extDir)
	}
}

// RevertReusedToolsToLegacy restores machine-tools/<slot>/<name>-<hash> reused-tool records and links under
// extDir back into per-target tools/<slot>/machine-<name>-<hash> directories mounted by N-1 sandboxes and
// removes verified unreferenced machine-tools/ symlink entries. Returns a non-nil error if any retained
// machine-tools record could not be safely converted or verified.
func RevertReusedToolsToLegacy(extDir string) error {
	if extDir == "" {
		return nil
	}
	return (&Registry{dir: extDir}).revertReusedToolsToLegacy()
}

// RevertRuntimeReusedToolsToLegacy reverts machine-tools/ back to N-1-readable tools/<slot>/machine-<name>-<hash>
// across every non-symlink extensions/plugins root under a Hub or Manager runtime directory home.
func RevertRuntimeReusedToolsToLegacy(home string) error {
	var errs []error
	for _, extDir := range runtimeExtensionDirs(home) {
		if err := RevertReusedToolsToLegacy(extDir); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// MigrateHubReusedTools migrates legacy reused-tool links only in Hub-owned roots (<home>/extensions,
// <home>/plugins, and the built-in assistant under <home>/managers/assistant/{extensions,plugins}),
// leaving independent managers/<other>/ untouched (they may be pinned to an older build via keep_own_build).
func MigrateHubReusedTools(home string) {
	for _, extDir := range hubOwnedExtensionDirs(home) {
		MigrateReusedToolsInDir(extDir)
	}
}

// RevertHubReusedToolsToLegacy reverts machine-tools/ back to N-1-readable tools/<slot>/machine-<name>-<hash>
// only in Hub-owned roots (<home>/extensions, <home>/plugins, and <home>/managers/assistant/{extensions,plugins}).
func RevertHubReusedToolsToLegacy(home string) error {
	var errs []error
	for _, extDir := range hubOwnedExtensionDirs(home) {
		if err := RevertReusedToolsToLegacy(extDir); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// hubOwnedExtensionDirs lists real (non-symlink) extensions/ and plugins/ directories belonging to the
// Hub and its built-in assistant manager, deduplicated by resolved path.
func hubOwnedExtensionDirs(home string) []string {
	if home == "" {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(candidate string) {
		fi, err := os.Lstat(candidate)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return
		}
		key := filepath.Clean(candidate)
		if real, err := filepath.EvalSymlinks(candidate); err == nil {
			key = real
		}
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, candidate)
	}
	add(filepath.Join(home, "extensions"))
	add(filepath.Join(home, "plugins"))
	managersDir := filepath.Join(home, "managers")
	if fi, err := os.Lstat(managersDir); err == nil && fi.Mode()&os.ModeSymlink == 0 && fi.IsDir() {
		assistantDir := filepath.Join(managersDir, "assistant")
		if afi, err := os.Lstat(assistantDir); err == nil && afi.Mode()&os.ModeSymlink == 0 && afi.IsDir() {
			add(filepath.Join(assistantDir, "extensions"))
			add(filepath.Join(assistantDir, "plugins"))
		}
	}
	return out
}

// runtimeExtensionDirs lists real (non-symlink) extensions/ and plugins/ directories directly under home
// and under each non-symlink managers/<id>/ directory, deduplicated by resolved path.
func runtimeExtensionDirs(home string) []string {
	if home == "" {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(candidate string) {
		fi, err := os.Lstat(candidate)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return
		}
		key := filepath.Clean(candidate)
		if real, err := filepath.EvalSymlinks(candidate); err == nil {
			key = real
		}
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, candidate)
	}
	add(filepath.Join(home, "extensions"))
	add(filepath.Join(home, "plugins"))
	managersDir := filepath.Join(home, "managers")
	if fi, err := os.Lstat(managersDir); err == nil && fi.Mode()&os.ModeSymlink == 0 && fi.IsDir() {
		entries, err := os.ReadDir(managersDir)
		if err == nil {
			for _, entry := range entries {
				if !entry.IsDir() { // DirEntry.IsDir is false for symlinks
					continue
				}
				mgrDir := filepath.Join(managersDir, entry.Name())
				add(filepath.Join(mgrDir, "extensions"))
				add(filepath.Join(mgrDir, "plugins"))
			}
		}
	}
	return out
}

func machineEntryDirFor(machineSlotDir, cleanBin string) string {
	rel, err := filepath.Rel(machineSlotDir, cleanBin)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return ""
	}
	first, _, _ := strings.Cut(rel, string(filepath.Separator))
	if first == "" || first == "." || first == ".." {
		return ""
	}
	return filepath.Join(machineSlotDir, first)
}

// isMachineToolSymlinkTree reports whether dir is a real directory containing only directories and symlinks
// (no regular files, special files, or .done markers), ensuring cleanup never deletes unknown user files.
func isMachineToolSymlinkTree(dir string) bool {
	fi, err := os.Lstat(dir)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.Name() == ".done" {
			return false
		}
		typ := e.Type()
		if typ&os.ModeSymlink != 0 {
			continue
		}
		if typ.IsDir() {
			if !isMachineToolSymlinkTree(filepath.Join(dir, e.Name())) {
				return false
			}
			continue
		}
		return false
	}
	return true
}

func removeVerifiedMachineToolEntry(entryPath string, typ os.FileMode) error {
	if typ&os.ModeSymlink != 0 {
		return os.Remove(entryPath)
	}
	if isMachineToolSymlinkTree(entryPath) {
		return os.RemoveAll(entryPath)
	}
	return nil // preserve unknown non-symlink content
}

func isRealDir(dir string) bool {
	fi, err := os.Lstat(dir)
	return err == nil && fi.Mode()&os.ModeSymlink == 0 && fi.IsDir()
}

func (r *Registry) revertReusedToolsToLegacy() error {
	slots := map[string]bool{}
	toolsRoot := filepath.Join(r.dir, "tools")
	if isRealDir(toolsRoot) {
		if entries, err := os.ReadDir(toolsRoot); err == nil {
			for _, e := range entries {
				if e.IsDir() {
					slots[e.Name()] = true
				}
			}
		}
	}
	machineRoot := filepath.Join(r.dir, "machine-tools")
	if isRealDir(machineRoot) {
		if entries, err := os.ReadDir(machineRoot); err == nil {
			for _, e := range entries {
				if e.IsDir() {
					slots[e.Name()] = true
				}
			}
		}
	}
	var errs []error
	for slot := range slots {
		if err := r.revertSlotReusedTools(slot); err != nil {
			errs = append(errs, err)
		}
	}
	if isRealDir(machineRoot) {
		_ = os.Remove(machineRoot) // succeeds only when empty
	}
	return errors.Join(errs...)
}

func (r *Registry) revertSlotReusedTools(slot string) error {
	machineSlotDir := r.machineToolsDir(slot)
	versionsDir := filepath.Join(r.toolsDir(slot), "versions")
	if fi, err := os.Lstat(versionsDir); err == nil && (fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir()) {
		return fmt.Errorf("%s is not a real directory", versionsDir)
	}
	verEntries, verErr := os.ReadDir(versionsDir)
	if verErr != nil {
		if errors.Is(verErr, os.ErrNotExist) {
			// Orphaned machine-tools/<slot> left without a tools/<slot>/versions directory.
			// Never follow a symlinked machine-tools/<slot> directory outside the registry.
			if isRealDir(machineSlotDir) {
				if mdirs, err := os.ReadDir(machineSlotDir); err == nil {
					for _, d := range mdirs {
						_ = removeVerifiedMachineToolEntry(filepath.Join(machineSlotDir, d.Name()), d.Type())
					}
					_ = os.Remove(machineSlotDir)
				}
			}
			return nil
		}
		return fmt.Errorf("read %s: %w", versionsDir, verErr)
	}

	var errs []error
	keepMachine := map[string]bool{}
	keepAllMachine := false
	for _, vf := range verEntries {
		if vf.IsDir() || !strings.HasSuffix(vf.Name(), ".json") {
			continue
		}
		vpath := filepath.Join(versionsDir, vf.Name())
		raw, err := os.ReadFile(vpath)
		if err != nil {
			keepAllMachine = true
			errs = append(errs, fmt.Errorf("read %s: %w", vpath, err))
			continue
		}
		var tools []ResolvedTool
		if err := json.Unmarshal(raw, &tools); err != nil {
			keepAllMachine = true
			errs = append(errs, fmt.Errorf("parse %s: %w", vpath, err))
			continue
		}
		if len(tools) == 0 {
			continue
		}
		changed := false
		var fileMachineDirs []string
		for i := range tools {
			t := &tools[i]
			cleanBin := filepath.Clean(t.Bin)
			localEntry := machineEntryDirFor(machineSlotDir, cleanBin)
			if !t.Reused || !toolNamePattern.MatchString(t.Name) || !filepath.IsAbs(t.Path) {
				if localEntry != "" {
					keepMachine[localEntry] = true
					errs = append(errs, fmt.Errorf("%s: non-revertable machine-tools entry for %q", vpath, t.Name))
				}
				continue
			}
			isLocalMachine := localEntry != ""
			isMachineLayout := isLocalMachine ||
				hasPathSuffix(cleanBin, "machine-tools", slot, t.Name, "bin") ||
				hasPathSuffix(cleanBin, "machine-tools", slot, machineToolDirName(t.Name, t.Path), "bin")
			if !isMachineLayout {
				continue
			}
			candidateEntry := filepath.Dir(r.machineToolBin(slot, t.Name, t.Path))
			keepThis := func(reason string) {
				if localEntry != "" {
					keepMachine[localEntry] = true
				}
				keepMachine[candidateEntry] = true
				errs = append(errs, fmt.Errorf("%s (%s): %s", vpath, t.Name, reason))
			}

			// Verify any existing machine-tools link has not been tampered with before reverting.
			linkToCheck := filepath.Join(r.machineToolBin(slot, t.Name, t.Path), t.Name)
			if isLocalMachine {
				linkToCheck = filepath.Join(cleanBin, t.Name)
			}
			if _, lerr := os.Lstat(linkToCheck); lerr == nil {
				if target, rerr := os.Readlink(linkToCheck); rerr != nil || target != t.Path {
					keepThis("reused tool link does not match recorded host target")
					continue
				}
			} else if !errors.Is(lerr, os.ErrNotExist) {
				keepThis(fmt.Sprintf("inspect machine-tools link: %v", lerr))
				continue
			}

			// Use per-(name, targetPath) directory under tools/<slot>/ so N-1 mounts it in sandboxes and
			// multiple retained versions with distinct host paths never clobber each other.
			legacyDir := r.legacyReusedToolDir(slot, t.Name, t.Path)
			if _, err := os.Stat(filepath.Join(legacyDir, ".done")); !errors.Is(err, os.ErrNotExist) {
				keepThis("legacy destination collides with downloaded tool (.done)")
				continue
			}
			if fi, err := os.Lstat(legacyDir); err == nil && (fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir()) {
				keepThis("legacy destination is not a real directory")
				continue
			} else if err != nil && !errors.Is(err, os.ErrNotExist) {
				keepThis(fmt.Sprintf("inspect legacy directory: %v", err))
				continue
			}
			legacyBin := filepath.Join(legacyDir, "bin")
			if fi, err := os.Lstat(legacyBin); err == nil && (fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir()) {
				keepThis("legacy bin destination is not a real directory")
				continue
			} else if err != nil && !errors.Is(err, os.ErrNotExist) {
				keepThis(fmt.Sprintf("inspect legacy bin directory: %v", err))
				continue
			}
			legacyLink := filepath.Join(legacyBin, t.Name)
			if fi, err := os.Lstat(legacyLink); err == nil && fi.Mode()&os.ModeSymlink == 0 {
				keepThis("legacy tool path is occupied by a non-symlink")
				continue
			} else if err != nil && !errors.Is(err, os.ErrNotExist) {
				keepThis(fmt.Sprintf("inspect legacy link: %v", err))
				continue
			}

			if st, serr := os.Stat(t.Path); serr == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 {
				if err := relink(legacyLink, t.Path); err != nil {
					keepThis(fmt.Sprintf("create legacy symlink: %v", err))
					continue
				}
			}
			if localEntry != "" {
				fileMachineDirs = append(fileMachineDirs, localEntry)
			}
			fileMachineDirs = append(fileMachineDirs, candidateEntry)
			t.Bin = legacyBin
			changed = true
		}
		if !changed {
			continue
		}
		b, err := json.MarshalIndent(tools, "", "  ")
		if err != nil {
			for _, dir := range fileMachineDirs {
				keepMachine[dir] = true
			}
			errs = append(errs, fmt.Errorf("encode %s: %w", vpath, err))
			continue
		}
		if err := writeAtomic(vpath, b); err != nil {
			for _, dir := range fileMachineDirs {
				keepMachine[dir] = true
			}
			errs = append(errs, fmt.Errorf("write %s: %w", vpath, err))
			continue
		}
	}

	if !keepAllMachine && isRealDir(machineSlotDir) {
		if mdirs, err := os.ReadDir(machineSlotDir); err == nil {
			for _, d := range mdirs {
				entryPath := filepath.Join(machineSlotDir, d.Name())
				if keepMachine[entryPath] {
					continue
				}
				if err := removeVerifiedMachineToolEntry(entryPath, d.Type()); err != nil {
					errs = append(errs, fmt.Errorf("remove %s: %w", entryPath, err))
				}
			}
			_ = os.Remove(machineSlotDir)
		}
	}
	return errors.Join(errs...)
}

func (r *Registry) installToolsAt(ctx context.Context, m *Manifest, storageID string) error {
	if len(m.Tools) == 0 {
		reportState(ctx, StepTools, StepSkipped)
		return nil
	}
	reportState(ctx, StepTools, StepRunning)
	for _, t := range m.ToolOrder() {
		report(ctx, StepTools, StepEvent{State: StepRunning, Tool: t.Name, ToolState: StepPending})
	}
	platform := r.platform
	if platform == "" {
		platform = Platform()
	}
	root := r.toolsDir(storageID)
	if err := os.MkdirAll(filepath.Join(root, "versions"), 0o755); err != nil {
		return err
	}
	var done []ResolvedTool
	for _, t := range m.ToolOrder() {
		report(ctx, StepTools, StepEvent{State: StepRunning, Tool: t.Name, ToolState: StepRunning})
		got, err := r.installTool(ctx, storageID, root, platform, t, done)
		if err != nil {
			report(ctx, StepTools, StepEvent{State: StepFailed, Tool: t.Name, ToolState: StepFailed})
			return errOfKind(ErrTools, "装不上命令行 %s：%v", t.Name, err)
		}
		done = append(done, got)
		report(ctx, StepTools, StepEvent{State: StepRunning, Tool: t.Name, ToolState: StepDone, Reused: got.Reused})
	}
	b, _ := json.MarshalIndent(done, "", "  ")
	if err := writeAtomic(r.toolsVersionFile(storageID, m.Version), b); err != nil {
		return err
	}
	reportState(ctx, StepTools, StepDone)
	return nil
}

// LookTool finds the machine's own copy of a tool (tests replace it): a program on PATH, or "".
var LookTool = func(name, path string) string {
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			continue
		}
		p := filepath.Join(dir, name)
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

func (r *Registry) installTool(ctx context.Context, storageID, root, platform string, t ToolSpec, before []ResolvedTool) (ResolvedTool, error) {
	got := ResolvedTool{Name: t.Name, Title: t.Title, Version: t.Version}
	env := toolEnv(before)
	if t.Check != nil {
		// A machine copy the sandbox cannot run is still taken when there is no copy of the tool's own to install for
		// this machine: an extension outside the sandbox runs it, and a sandboxed start says it cannot (CheckReusedTools).
		if p, runs := r.machineTool(ctx, storageID, t, env, root, before); p != "" && (runs || !t.ownCopyFor(platform)) {
			bin := r.machineToolBin(storageID, t.Name, p)
			if r.useLegacyReusedTools() {
				bin = r.legacyReusedToolBin(storageID, t.Name, p)
			}
			if err := relink(filepath.Join(bin, t.Name), p); err != nil {
				return got, err
			}
			got.Reused, got.Bin, got.Path = true, bin, p
			return got, nil
		}
	}
	if !t.ownCopyFor(platform) {
		return got, fmt.Errorf("没有给这台机器（%s）的安装包，机器上也没有能用的 %s", platform, t.Name)
	}
	dir := filepath.Join(root, t.Name+"-"+t.specHash(platform))
	got.Bin, got.Path = filepath.Join(dir, "bin"), filepath.Join(dir, "bin", t.Name)
	if _, err := os.Stat(filepath.Join(dir, ".done")); err == nil {
		return got, nil // installed before, by this version or the one before
	}
	tmp, err := os.MkdirTemp(root, ".part-"+t.Name+"-")
	if err != nil {
		return got, err
	}
	defer os.RemoveAll(tmp)
	if err := fetchTool(ctx, t, platform, tmp); err != nil {
		return got, err
	}
	if t.Check != nil {
		if _, err := runCheck(ctx, filepath.Join(tmp, "bin", t.Name), t.Check, toolEnv(append(slices.Clone(before), ResolvedTool{Bin: filepath.Join(tmp, "bin")})), nil); err != nil {
			return got, fmt.Errorf("装好后跑不起来：%v", err)
		}
	}
	if err := os.WriteFile(filepath.Join(tmp, ".done"), nil, 0o644); err != nil {
		return got, err
	}
	_ = os.RemoveAll(dir) // an incomplete one, without .done
	if err := os.Rename(tmp, dir); err != nil {
		return got, err
	}
	// The links in bin point into pkg relatively, so they hold after the rename.
	return got, nil
}

// ownCopyFor: t has a copy of its own to install on platform (an npm package, or an archive for it).
func (t *ToolSpec) ownCopyFor(platform string) bool {
	if t.NPM != nil {
		return true
	}
	_, ok := t.For(platform)
	return ok
}

// toolSandbox is the bwrap a Linux hub runs sandboxed extensions with, or "" (another system, or no working
// bubblewrap): a machine's own program is reused there only when that sandbox can run it (#31218). Tests replace it.
var toolSandbox = func() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	return sandbox.Probe().Bwrap
}

// toolReachable is sandbox.ToolReachable: nil when the Linux sandbox shows a program and its whole load chain.
var toolReachable = sandbox.ToolReachable

// machineTool is the machine's own copy of t when it will do: on the hub's PATH (with the tools before it), outside
// the home directory (a sandboxed extension cannot see that), and new enough. runs: where extensions run in a Linux
// sandbox, it runs there too: the program and its load chain are under the system directories the sandbox binds, and
// its check passes under the same mounts. A sandbox shows only those, so a program in another user's home, /srv, /data
// or /tmp, or one whose loader or libraries are there (Homebrew on Linux), would fail at start (#31218). macOS
// sandboxes hide only the home directory, which the first test already rules out.
func (r *Registry) machineTool(ctx context.Context, storageID string, t ToolSpec, env []string, root string, before []ResolvedTool) (p string, runs bool) {
	p = r.hostTool(ctx, t, env, root)
	if p == "" {
		return "", false
	}
	bwrap := toolSandbox()
	if bwrap == "" {
		return p, true
	}
	if toolReachable(p) != nil {
		return p, false
	}
	hasPriorReused := slices.ContainsFunc(before, func(rt ResolvedTool) bool { return rt.Reused })
	inSandbox := func(bin string, args []string) (string, []string) {
		if hasPriorReused {
			return bwrap, sandbox.ToolCheckArgsDirs([]string{root, r.machineToolsDir(storageID)}, bin, args)
		}
		return bwrap, sandbox.ToolCheckArgs(root, bin, args)
	}
	v, err := runCheck(ctx, p, t.Check, env, inSandbox)
	if err != nil || t.Check.MinVersion != "" && compareLoose(v, t.Check.MinVersion) < 0 {
		return p, false
	}
	return p, true
}

// hostTool is the machine's own copy of t as the hub itself sees it, or "".
func (r *Registry) hostTool(ctx context.Context, t ToolSpec, env []string, root string) string {
	path := ""
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			path = v
		}
	}
	p := LookTool(t.Name, path)
	if p == "" {
		return ""
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if h, err := filepath.EvalSymlinks(home); err == nil {
			home = h
		}
		if within(p, home) {
			return ""
		}
	}
	hubDir := filepath.Dir(filepath.Dir(root))
	if h, err := filepath.EvalSymlinks(hubDir); err == nil {
		hubDir = h
	}
	if within(p, hubDir) { // one of the hub's own (another extension's tools)
		return ""
	}
	v, err := runCheck(ctx, p, t.Check, env, nil)
	if err != nil {
		return ""
	}
	if t.Check.MinVersion != "" && compareLoose(v, t.Check.MinVersion) < 0 {
		return ""
	}
	return p
}

func within(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// runCheck runs the check and answers the first x.y.z it prints; wrap, when set, is the command line that runs it
// instead (in a sandbox).
func runCheck(ctx context.Context, bin string, c *ToolCheck, env []string, wrap func(string, []string) (string, []string)) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, toolCheckWait)
	defer cancel()
	args := c.Args
	if len(args) == 0 {
		args = []string{"--version"}
	}
	out := &headBuffer{max: toolCheckOutput}
	name, argv := bin, args
	if wrap != nil {
		name, argv = wrap(bin, args)
	}
	cmd := exec.CommandContext(ctx, name, argv...)
	cmd.Env, cmd.Stdout, cmd.Stderr = env, out, out
	cmd.Dir = os.TempDir()
	inOwnGroup(cmd)
	if err := endGroup(cmd, cmd.Run()); err != nil {
		return "", fmt.Errorf("%s %s：%v", filepath.Base(bin), strings.Join(args, " "), err)
	}
	m := semverInText.FindString(string(out.buf))
	if m == "" {
		return "", fmt.Errorf("%s %s 没有写版本号", filepath.Base(bin), strings.Join(args, " "))
	}
	return m, nil
}

// compareLoose compares two x.y.z.
func compareLoose(a, b string) int {
	pa, pb := semverInText.FindStringSubmatch(a), semverInText.FindStringSubmatch(b)
	if pa == nil || pb == nil {
		return strings.Compare(a, b)
	}
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

// toolEnv is the hub's environment with the bin directories of tools first on PATH.
func toolEnv(tools []ResolvedTool) []string {
	path := os.Getenv("PATH")
	for _, t := range tools {
		path = t.Bin + string(os.PathListSeparator) + path
	}
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "PATH=") })
	return append(env, "PATH="+path)
}

// fetchTool downloads, checks and unpacks t into dir: dir/pkg is what was unpacked, dir/bin/<name> the program.
func fetchTool(ctx context.Context, t ToolSpec, platform, dir string) error {
	var urls []string
	var check func(h hash.Hash) bool
	var newHash func() hash.Hash
	if n := t.NPM; n != nil {
		algo, sum, err := ParseIntegrity(n.Integrity)
		if err != nil {
			return err
		}
		urls = []string{n.TarballURL()}
		newHash = sha512.New
		if algo == "sha256" {
			newHash = sha256.New
		}
		check = func(h hash.Hash) bool { return bytes.Equal(h.Sum(nil), sum) }
	} else {
		a, _ := t.For(platform)
		urls = append([]string{a.URL}, a.Mirrors...)
		newHash = sha256.New
		check = func(h hash.Hash) bool { return fmt.Sprintf("%x", h.Sum(nil)) == a.SHA256 }
	}
	file := filepath.Join(dir, "download")
	var errs []error
	ok := false
	for _, u := range urls {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := downloadTool(ctx, t.Name, u, file, newHash, check)
		if err == nil {
			ok = true
			break
		}
		host := u
		if pu, e := url.Parse(u); e == nil {
			host = pu.Host
		}
		errs = append(errs, fmt.Errorf("%s：%w", host, err))
	}
	if !ok {
		if len(errs) == 1 {
			return errs[0]
		}
		return errors.Join(errs...)
	}
	pkg := filepath.Join(dir, "pkg")
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		return err
	}
	b := &budget{maxBytes: toolMostBytes, maxFiles: toolMostFiles}
	var target string
	switch {
	case t.NPM != nil:
		if err := untarIn(file, pkg, b); err != nil {
			return err
		}
		root, err := npmRoot(pkg)
		if err != nil {
			return err
		}
		rel, err := npmBin(root, t.NPM.BinName(t.Name))
		if err != nil {
			return err
		}
		target = filepath.Join(root, rel)
	default:
		a, _ := t.For(platform)
		name := a.URL
		if pu, err := url.Parse(a.URL); err == nil {
			name = pu.Path
		}
		if isArchiveName(a.URL) {
			var err error
			if strings.HasSuffix(strings.ToLower(name), ".zip") {
				err = unzipIn(file, pkg, b)
			} else {
				err = untarIn(file, pkg, b)
			}
			if err != nil {
				return err
			}
			target = filepath.Join(pkg, filepath.FromSlash(a.Path))
		} else {
			if err := os.MkdirAll(pkg, 0o755); err != nil {
				return err
			}
			target = filepath.Join(pkg, t.Name)
			if err := os.Rename(file, target); err != nil {
				return err
			}
		}
	}
	_ = os.Remove(file)
	real, err := filepath.EvalSymlinks(target)
	if err != nil {
		return fmt.Errorf("包里没有 %s", strings.TrimPrefix(target, dir+string(filepath.Separator)))
	}
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		realDir = dir
	}
	if !within(real, realDir) {
		return errors.New("程序指向了包外面")
	}
	if st, err := os.Stat(real); err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("%s 不是一个文件", filepath.Base(target))
	}
	if err := os.Chmod(real, 0o755); err != nil {
		return err
	}
	rel, err := filepath.Rel(bin, target)
	if err != nil {
		return err
	}
	return os.Symlink(rel, filepath.Join(bin, t.Name))
}

// downloadTool fetches one URL into file, reporting the tools step's bytes, and checks its digest.
func downloadTool(ctx context.Context, name, u, file string, newHash func() hash.Hash, check func(hash.Hash) bool) error {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	h := newHash()
	dctx, pw, stop := watchTool(ctx, name, io.MultiWriter(f, h))
	err = Fetch(dctx, u, pw)
	stalled := stop()
	f.Close()
	if stalled {
		return errOfKind(ErrDownloadStalled, "下载卡住了：%d 秒没有收到数据", int(StallAfter/time.Second))
	}
	if err != nil {
		return err
	}
	if !check(h) {
		return errOfKind(ErrChecksum, "下载的文件和清单写的校验值对不上")
	}
	return nil
}

// toolWriter counts a tool's download into the tools step, and cancels it when nothing comes for StallAfter.
type toolWriter struct {
	ctx     context.Context
	name    string
	w       io.Writer
	n       int64
	last    time.Time
	timer   *time.Timer
	mu      sync.Mutex
	stalls  bool
	stopped bool
}

func watchTool(ctx context.Context, name string, w io.Writer) (context.Context, *toolWriter, func() bool) {
	ctx, cancel := context.WithCancel(ctx)
	tw := &toolWriter{ctx: ctx, name: name, w: w}
	tw.timer = time.AfterFunc(StallAfter, func() {
		tw.mu.Lock()
		if tw.stopped {
			tw.mu.Unlock()
			return
		}
		tw.stalls = true
		tw.mu.Unlock()
		cancel()
	})
	return ctx, tw, func() bool {
		tw.mu.Lock()
		tw.stopped = true
		tw.timer.Stop()
		stalled := tw.stalls
		tw.mu.Unlock()
		cancel()
		return stalled
	}
}

func (tw *toolWriter) Write(b []byte) (int, error) {
	n, err := tw.w.Write(b)
	tw.mu.Lock()
	if tw.stopped {
		tw.mu.Unlock()
		return n, err
	}
	if !tw.stalls && n > 0 {
		tw.timer.Reset(StallAfter)
	}
	tw.n += int64(n)
	var emit bool
	var bytes int64
	if now := time.Now(); now.Sub(tw.last) >= 200*time.Millisecond {
		tw.last = now
		emit = true
		bytes = tw.n
	}
	tw.mu.Unlock()
	if emit {
		report(tw.ctx, StepTools, StepEvent{State: StepRunning, Tool: tw.name, ToolState: StepRunning, Bytes: bytes})
	}
	return n, err
}

// npmRoot is the package directory of an unpacked npm tarball: its only top-level directory ("package").
func npmRoot(dir string) (string, error) {
	if _, err := os.Stat(filepath.Join(dir, "package.json")); err == nil {
		return dir, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, e.Name())
		}
	}
	if len(dirs) == 1 {
		if _, err := os.Stat(filepath.Join(dir, dirs[0], "package.json")); err == nil {
			return filepath.Join(dir, dirs[0]), nil
		}
	}
	return "", errors.New("npm 包里没有 package.json")
}

// npmBin is the path of package.json's bin named name, relative to the package.
func npmBin(root, name string) (string, error) {
	b, err := os.ReadFile(filepath.Join(root, "package.json"))
	if err != nil {
		return "", err
	}
	var pj struct {
		Name string          `json:"name"`
		Bin  json.RawMessage `json:"bin"`
	}
	if err := json.Unmarshal(b, &pj); err != nil {
		return "", fmt.Errorf("package.json：%v", err)
	}
	var one string
	var many map[string]string
	var rel string
	switch {
	case json.Unmarshal(pj.Bin, &one) == nil && one != "":
		base := pj.Name
		if i := strings.LastIndexByte(base, '/'); i >= 0 {
			base = base[i+1:]
		}
		if base == name {
			rel = one
		}
	case json.Unmarshal(pj.Bin, &many) == nil:
		rel = many[name]
	}
	if rel == "" {
		return "", fmt.Errorf("package.json 的 bin 里没有 %s", name)
	}
	rel = filepath.Clean(filepath.FromSlash(rel))
	if !inside(filepath.ToSlash(rel)) {
		return "", fmt.Errorf("package.json 的 bin %s 跳出了包", name)
	}
	return rel, nil
}

// relink makes link point at target, replacing what was there.
func relink(link, target string) error {
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		return err
	}
	tmp := link + ".new"
	_ = os.Remove(tmp)
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, link)
}

func writeAtomic(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".part"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func sha256Sum(b []byte) []byte {
	s := sha256.Sum256(b)
	return s[:]
}

// pruneTools keeps the tools of id's versions in keep (and what they use); everything else of id's goes.
func (r *Registry) pruneTools(id string, keep ...string) {
	root := r.toolsDir(id)
	machineRoot := r.machineToolsDir(id)
	entries, err := os.ReadDir(filepath.Join(root, "versions"))
	if err != nil {
		return
	}
	used := map[string]bool{}
	usedMachine := map[string]bool{}
	for _, e := range entries {
		v := strings.TrimSuffix(e.Name(), ".json")
		if !slices.Contains(keep, v) {
			_ = os.Remove(filepath.Join(root, "versions", e.Name()))
			continue
		}
		for _, t := range r.toolsAt(id, v) {
			if within(t.Bin, machineRoot) {
				usedMachine[filepath.Base(filepath.Dir(t.Bin))] = true
			} else {
				used[filepath.Base(filepath.Dir(t.Bin))] = true
			}
		}
	}
	dirs, _ := os.ReadDir(root)
	for _, d := range dirs {
		if d.Name() == "versions" || used[d.Name()] {
			continue
		}
		_ = os.RemoveAll(filepath.Join(root, d.Name()))
	}
	mdirs, _ := os.ReadDir(machineRoot)
	for _, d := range mdirs {
		if usedMachine[d.Name()] {
			continue
		}
		_ = os.RemoveAll(filepath.Join(machineRoot, d.Name()))
	}
	if len(usedMachine) == 0 {
		_ = os.Remove(machineRoot)
	}
}
