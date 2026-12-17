package agyswarm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

var (
	agyConfigDirRe = regexp.MustCompile(`(?:^|\x00| )ANTIGRAVITY_CLI_CONFIG_DIR=([^\x00\n ]+)`)
	agyHomeRe      = regexp.MustCompile(`(?:^|\x00| )HOME=([^\x00\n ]+)`)
)

// RootFromEnvBytes extracts ANTIGRAVITY_CLI_CONFIG_DIR or HOME/.gemini/antigravity-cli from
// a raw process environment buffer (/proc/<pid>/environ or ps -E output).
func RootFromEnvBytes(env []byte) string {
	if len(env) == 0 {
		return ""
	}
	if m := agyConfigDirRe.FindSubmatch(env); m != nil {
		return string(m[1])
	}
	if m := agyHomeRe.FindSubmatch(env); m != nil {
		return filepath.Join(string(m[1]), ".gemini", "antigravity-cli")
	}
	return ""
}

// CleanDataDir returns a cleaned absolute directory path, or "" if invalid.
func CleanDataDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	dir = filepath.Clean(dir)
	if !filepath.IsAbs(dir) {
		return ""
	}
	return dir
}

// DataDirFromEnvMap resolves ANTIGRAVITY_CLI_CONFIG_DIR or HOME/.gemini/antigravity-cli from an env map.
func DataDirFromEnvMap(env map[string]string) string {
	if len(env) == 0 {
		return ""
	}
	if d := CleanDataDir(env["ANTIGRAVITY_CLI_CONFIG_DIR"]); d != "" {
		return d
	}
	if h := CleanDataDir(env["HOME"]); h != "" {
		return filepath.Join(h, ".gemini", "antigravity-cli")
	}
	return ""
}

// DataDirFromEnvSlice resolves ANTIGRAVITY_CLI_CONFIG_DIR or HOME/.gemini/antigravity-cli from KEY=VALUE entries.
func DataDirFromEnvSlice(env []string) string {
	var cfgDir, home string
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch k {
		case "ANTIGRAVITY_CLI_CONFIG_DIR":
			cfgDir = v
		case "HOME":
			home = v
		}
	}
	if d := CleanDataDir(cfgDir); d != "" {
		return d
	}
	if h := CleanDataDir(home); h != "" {
		return filepath.Join(h, ".gemini", "antigravity-cli")
	}
	return ""
}

// HasBrainDir reports whether root has a real brain subdirectory.
func HasBrainDir(root string) bool {
	if root == "" {
		return false
	}
	st, err := os.Stat(filepath.Join(root, "brain"))
	return err == nil && st.IsDir()
}

// HasConversation reports whether root/brain/conversation exists as a real directory (not a symlink).
func HasConversation(root, conversation string) bool {
	if root == "" || conversation == "" {
		return false
	}
	st, err := os.Lstat(filepath.Join(root, "brain", conversation))
	return err == nil && st.IsDir()
}

// OpenBrainDir opens root/brain/conversation safely as an os.Root, rejecting symlinks and non-directories.
func OpenBrainDir(rootDir, conversation string) (*os.Root, error) {
	if !ValidConversationID(conversation) || rootDir == "" {
		return nil, os.ErrNotExist
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	rel := filepath.Join("brain", conversation)
	entry, err := root.Lstat(rel)
	if err != nil || !entry.IsDir() || entry.Mode()&os.ModeSymlink != 0 {
		return nil, os.ErrNotExist
	}
	brain, err := root.OpenRoot(rel)
	if err != nil {
		return nil, err
	}
	opened, err := brain.Stat(".")
	if err != nil || !os.SameFile(entry, opened) {
		_ = brain.Close()
		return nil, os.ErrNotExist
	}
	return brain, nil
}

// CandidateDataRoots deduplicates and cleans candidate Antigravity data roots excluding def.
func CandidateDataRoots(def string, dirs []string) []string {
	def = filepath.Clean(def)
	var out []string
	for _, d := range dirs {
		d = CleanDataDir(d)
		if d != "" && d != def && !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return out
}

// PrefixForRoot resolves the session ID prefix (e.g. "agy2-") belonging to rootDir across active runtimes.
func PrefixForRoot(def, rootDir, defaultRuntimeID string, visitRuntimes func(yield func(runtimeID, dataDir, firstSessionID string) bool), sameDir func(a, b string) bool) string {
	rootDir = CleanDataDir(rootDir)
	if rootDir == "" || visitRuntimes == nil {
		return ""
	}
	def = filepath.Clean(def)
	var prefix string
	visitRuntimes(func(runtimeID, dataDir, firstSessionID string) bool {
		dir := CleanDataDir(dataDir)
		matched := (dir != "" && sameDir(dir, rootDir)) || (dir == "" && runtimeID == defaultRuntimeID && sameDir(def, rootDir))
		if !matched {
			return true
		}
		if _, pfx, ok := ExtractConversationID(firstSessionID, runtimeID); ok {
			prefix = pfx
			return false
		}
		if runtimeID != "" {
			prefix = runtimeID + "-"
			return false
		}
		return true
	})
	return prefix
}

// KnownConversationRoot checks extra[start:] under mu for the first root holding conversation.
func KnownConversationRoot(mu *sync.Mutex, extra *[]string, conversation string, start int) (string, int) {
	mu.Lock()
	total := len(*extra)
	var roots []string
	if total > start {
		roots = slices.Clone((*extra)[start:])
	}
	mu.Unlock()
	for _, root := range roots {
		if HasConversation(root, conversation) {
			return root, total
		}
	}
	return "", total
}

// RememberRoot records dir in extra under mu if it is a clean non-default root with a brain directory.
func RememberRoot(mu *sync.Mutex, extra *[]string, def, dir string) {
	dir = CleanDataDir(dir)
	if dir == "" || dir == filepath.Clean(def) || !HasBrainDir(dir) {
		return
	}
	mu.Lock()
	if !slices.Contains(*extra, dir) {
		*extra = append(*extra, dir)
	}
	mu.Unlock()
}

// ValidTranscriptPath reports whether path is empty or lies under def or any discovered extra root.
func ValidTranscriptPath(def, path string, mu *sync.Mutex, extra *[]string, scan func(), pathUnder func(root, p string) bool) bool {
	if path == "" || pathUnder(def, path) {
		return true
	}
	mu.Lock()
	known := slices.Clone(*extra)
	mu.Unlock()
	for _, root := range known {
		if pathUnder(root, path) {
			return true
		}
	}
	if scan != nil {
		scan()
	}
	mu.Lock()
	var added []string
	if len(*extra) > len(known) {
		added = slices.Clone((*extra)[len(known):])
	}
	mu.Unlock()
	for _, root := range added {
		if pathUnder(root, path) {
			return true
		}
	}
	return false
}

// WalkProcRoots performs a bounded BFS over a process tree collecting unique Antigravity data roots.
func WalkProcRoots(ctx context.Context, roots []int, children map[int][]int, maxProcs int, rootOfPID func(int) string) []string {
	seen := map[int]bool{}
	queue := slices.Clone(roots)
	var out []string
	for len(queue) > 0 && len(seen) < maxProcs && ctx.Err() == nil {
		pid := queue[0]
		queue = queue[1:]
		if seen[pid] || pid <= 0 {
			continue
		}
		seen[pid] = true
		queue = append(queue, children[pid]...)
		if root := rootOfPID(pid); root != "" && !slices.Contains(out, root) {
			out = append(out, root)
		}
	}
	return out
}

// ScanGate throttles and coalesces multi-account data-directory scans across panes and runtime PIDs.
// Callers pass their own lock and extra slice so existing direct field invariants remain intact.
type ScanGate struct {
	scanned  map[string]time.Time
	scanning map[string]chan struct{}
}

// RecordScanLocked updates the 64-entry throttled scan map under mu.
func (g *ScanGate) recordScanLocked(key string, at time.Time, rescan time.Duration) {
	if g.scanned == nil {
		g.scanned = map[string]time.Time{}
	} else if len(g.scanned) >= 64 {
		maps.DeleteFunc(g.scanned, func(_ string, t time.Time) bool {
			return at.Sub(t) >= rescan
		})
		if len(g.scanned) >= 64 {
			var oldestKey string
			var oldestAt time.Time
			for k, t := range g.scanned {
				if oldestKey == "" || t.Before(oldestAt) {
					oldestKey, oldestAt = k, t
				}
			}
			delete(g.scanned, oldestKey)
		}
	}
	g.scanned[key] = at
}

// ScanPID probes pid's process environment at most once per rescan interval and remembers any valid root.
func (g *ScanGate) ScanPID(mu *sync.Mutex, extra *[]string, def string, pid int, now func() time.Time, rescan time.Duration, rootOfPID func(int) string) {
	if pid <= 0 {
		return
	}
	key := fmt.Sprintf("runtime-pid:%d", pid)
	at := now()
	mu.Lock()
	if last, seen := g.scanned[key]; seen && at.Sub(last) < rescan {
		mu.Unlock()
		return
	}
	g.recordScanLocked(key, at, rescan)
	mu.Unlock()
	if root := CleanDataDir(rootOfPID(pid)); root != "" && root != filepath.Clean(def) && HasBrainDir(root) {
		mu.Lock()
		if !slices.Contains(*extra, root) {
			*extra = append(*extra, root)
		}
		mu.Unlock()
	}
}

// ScanPane coalesces concurrent scans for pane and throttles rescans to once per rescan duration.
func (g *ScanGate) ScanPane(
	ctx context.Context,
	mu *sync.Mutex,
	extra *[]string,
	def, pane string,
	now func() time.Time,
	rescan time.Duration,
	readPane func(context.Context, string) []string,
) bool {
	if pane == "" || ctx.Err() != nil {
		return false
	}
	at := now()
	mu.Lock()
	if inFlight, ok := g.scanning[pane]; ok {
		mu.Unlock()
		select {
		case <-inFlight:
			return true
		case <-ctx.Done():
			return false
		}
	}
	if last, ok := g.scanned[pane]; ok && at.Sub(last) < rescan {
		mu.Unlock()
		return false
	}
	if g.scanning == nil {
		g.scanning = map[string]chan struct{}{}
	}
	done := make(chan struct{})
	g.scanning[pane] = done
	known := slices.Clone(*extra)
	mu.Unlock()

	var found []string
	defer func() {
		end := now()
		mu.Lock()
		for _, root := range found {
			if !slices.Contains(*extra, root) {
				*extra = append(*extra, root)
			}
		}
		g.recordScanLocked(pane, end, rescan)
		delete(g.scanning, pane)
		mu.Unlock()
		close(done)
	}()

	def = filepath.Clean(def)
	for _, root := range readPane(ctx, pane) {
		root = CleanDataDir(root)
		if root == "" || root == def || slices.Contains(known, root) || slices.Contains(found, root) || !HasBrainDir(root) {
			continue
		}
		found = append(found, root)
	}
	return len(found) > 0
}

// ParseRPCQuery validates raw JSON parameters for the session.swarm node RPC.
func ParseRPCQuery(raw json.RawMessage) (proto.SwarmQuery, error) {
	var p proto.SwarmRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return proto.SwarmQuery{}, errors.New("bad session.swarm params")
		}
	}
	if p.SinceSeq < 0 || (p.Limit != nil && *p.Limit < 0) {
		return proto.SwarmQuery{}, errors.New("bad session.swarm params")
	}
	return p.SwarmQuery, nil
}

// ResolveWorkerSession maps a Swarm member conversation UUID to its routable session ID if available.
func ResolveWorkerSession(conversation, sessionID, prefix, rootDir, workerConv string, hasSession func(string) bool) string {
	if workerConv == conversation {
		return sessionID
	}
	if prefix == "" || !IsUUID(workerConv) {
		return ""
	}
	candidate := prefix + workerConv
	if (hasSession != nil && hasSession(candidate)) || HasConversation(rootDir, workerConv) {
		return candidate
	}
	return ""
}
