package transcriptindex

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/agentexec/agy/promptnotice"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const agyMinCatalogWindow = 1024

// AgyMetaDirs records the data root and every directory below it down to the export's parent.
type AgyMetaDirs [5]os.FileInfo

// Matches reports whether d and previous share identical directory inodes, modes, and ctimes.
func (d AgyMetaDirs) Matches(previous AgyMetaDirs, fileChangeTime func(os.FileInfo) time.Time) bool {
	for i, info := range d {
		old := previous[i]
		if info == nil || old == nil || !os.SameFile(info, old) || info.Mode() != old.Mode() ||
			!fileChangeTime(info).Equal(fileChangeTime(old)) {
			return false
		}
	}
	return true
}

// AgyMetaFiles captures the stat probe results for a conversation's transcript and sidecar files.
type AgyMetaFiles struct {
	dirs                AgyMetaDirs
	file                os.FileInfo
	notices             os.FileInfo
	steered             os.FileInfo
	retries             os.FileInfo
	path                string
	conversationMissing bool
}

func (f AgyMetaFiles) Dirs() AgyMetaDirs         { return f.dirs }
func (f AgyMetaFiles) File() os.FileInfo         { return f.file }
func (f AgyMetaFiles) Notices() os.FileInfo      { return f.notices }
func (f AgyMetaFiles) Steered() os.FileInfo      { return f.steered }
func (f AgyMetaFiles) Retries() os.FileInfo      { return f.retries }
func (f AgyMetaFiles) Path() string              { return f.path }
func (f AgyMetaFiles) ConversationMissing() bool { return f.conversationMissing }

// Matches reports whether f's probed file matches path and info.
func (f AgyMetaFiles) Matches(path string, info os.FileInfo, sameFile func(os.FileInfo, os.FileInfo) bool) bool {
	return f.file != nil && f.path == path && sameFile(f.file, info)
}

// AgyOtherTranscriptPath toggles between compact and full Antigravity transcript paths.
func AgyOtherTranscriptPath(path, compactPath, fullPath string) string {
	if path == fullPath {
		return compactPath
	}
	return fullPath
}

// ProbeAgyMetaFiles performs a symlink-safe directory-chain stat probe for fast metadata revalidation.
func ProbeAgyMetaFiles(dir, conversation, preferred, compactPath, fullPath string, fileChangeTime func(os.FileInfo) time.Time) AgyMetaFiles {
	if (runtime.GOOS != "darwin" && runtime.GOOS != "linux") || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir ||
		(preferred != compactPath && preferred != fullPath) {
		return AgyMetaFiles{}
	}
	var files AgyMetaFiles
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() || fileChangeTime(info).IsZero() {
		return AgyMetaFiles{}
	}
	files.dirs[0] = info
	parent := dir
	for i, component := range [...]string{"brain", conversation, ".system_generated", "logs"} {
		parent = filepath.Join(parent, component)
		info, err := os.Lstat(parent)
		if i < 2 && errors.Is(err, os.ErrNotExist) {
			return AgyMetaFiles{conversationMissing: true}
		}
		if err != nil || !info.IsDir() || fileChangeTime(info).IsZero() {
			return AgyMetaFiles{}
		}
		files.dirs[i+1] = info
	}
	files.path = preferred
	info, err = os.Lstat(filepath.Join(parent, filepath.Base(files.path)))
	if errors.Is(err, os.ErrNotExist) {
		files.path = AgyOtherTranscriptPath(preferred, compactPath, fullPath)
		info, err = os.Lstat(filepath.Join(parent, filepath.Base(files.path)))
	}
	if err != nil || !info.Mode().IsRegular() {
		return AgyMetaFiles{}
	}
	files.file = info
	if notices, err := os.Lstat(filepath.Join(dir, "brain", conversation, promptnotice.FileName)); err == nil && notices.Mode().IsRegular() {
		files.notices = notices
	}
	if steered, err := os.Lstat(filepath.Join(dir, "brain", conversation, agyinput.SteeredFileName)); err == nil && steered.Mode().IsRegular() {
		files.steered = steered
	}
	if retries, err := os.Lstat(filepath.Join(dir, "brain", conversation, agyinput.RetryFileName)); err == nil && retries.Mode().IsRegular() {
		files.retries = retries
	}
	return files
}

// FirstPositiveInt returns the first positive value in vals, or 0.
func FirstPositiveInt(vals ...int) int {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

// ParseAgyModelWindow parses an optional context window token count from `agy models` output.
func ParseAgyModelWindow(raw string) int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	lower := strings.ToLower(s)
	for _, prefix := range []string{"context_window=", "context_window:", "context=", "context:", "window=", "window:", "ctx=", "ctx:"} {
		if after, ok := strings.CutPrefix(lower, prefix); ok {
			lower = strings.TrimSpace(after)
			break
		}
	}
	lower = strings.TrimSuffix(lower, "tokens")
	lower = strings.TrimSpace(lower)
	lower = strings.ReplaceAll(lower, ",", "")
	lower = strings.ReplaceAll(lower, "_", "")
	if lower == "" {
		return 0
	}
	mult := 1
	switch lower[len(lower)-1] {
	case 'k':
		mult = 1_000
		lower = lower[:len(lower)-1]
	case 'm':
		mult = 1_000_000
		lower = lower[:len(lower)-1]
	}
	if lower == "" {
		return 0
	}
	for _, r := range lower {
		if r < '0' || r > '9' {
			return 0
		}
	}
	n, err := strconv.Atoi(lower)
	if err != nil || n <= 0 || n > math.MaxInt/mult {
		return 0
	}
	w := n * mult
	if w < agyMinCatalogWindow {
		return 0
	}
	return w
}

// AgyModelCandidates expands models with effort-stripped variants in deterministic order.
func AgyModelCandidates(models ...string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(m string) {
		m = strings.TrimSpace(m)
		if m == "" || seen[m] {
			return
		}
		seen[m] = true
		out = append(out, m)
	}
	for _, m := range models {
		add(m)
		if stripped, _, ok := proto.SplitModelEffortSuffix(proto.TrimModelWindow(m)); ok {
			add(stripped)
		}
	}
	return out
}

// LookupAgyWindowMap matches model candidates against a normalized model->window map.
func LookupAgyWindowMap(windows map[string]int, model string, isBracketed func(string) bool) int {
	if len(windows) == 0 {
		return 0
	}
	for _, c := range AgyModelCandidates(model) {
		key := strings.ToLower(proto.TrimModelWindow(strings.TrimSpace(c)))
		if key == "" || (isBracketed != nil && isBracketed(key)) {
			continue
		}
		if w := windows[key]; w > 0 {
			return w
		}
		for i := 0; i < len(key); i++ {
			if key[i] == '/' && i+1 < len(key) {
				if w := windows[key[i+1:]]; w > 0 {
					return w
				}
			}
		}
	}
	return 0
}

// AgyContextWindow resolves an Antigravity session's context window from recorded, launcher, catalog, and fallback sources.
func AgyContextWindow(l *proto.ManagedLauncher, model string, recorded, used int,
	launcherWindow func(proto.ManagedLauncher, int, ...string) int,
	catalogLookup func(string) int,
	builtinWindow func(string, int, int) int,
	fallbackModels ...string) int {
	if recorded > 0 {
		return recorded
	}
	allModels := make([]string, 0, 1+len(fallbackModels))
	if strings.TrimSpace(model) != "" {
		allModels = append(allModels, model)
	}
	allModels = append(allModels, fallbackModels...)
	candidates := AgyModelCandidates(allModels...)
	if l != nil && launcherWindow != nil {
		if w := launcherWindow(*l, used, candidates...); w > 0 {
			return w
		}
	}
	if catalogLookup != nil {
		for _, c := range candidates {
			if w := catalogLookup(c); w > 0 {
				return w
			}
		}
	}
	if builtinWindow != nil {
		for _, m := range allModels {
			if w := builtinWindow(m, 0, used); w > 0 {
				return w
			}
		}
	}
	return 0
}

// SetAgyContextBreakdown attaches a scaled context breakdown to s unless an exact breakdown is already present.
func SetAgyContextBreakdown(s *proto.Session, stats transcript.ContextStats, fillDerived func(*proto.Session, *proto.ContextBreakdown)) {
	if bd := s.ContextBreakdown(); bd != nil && bd.Source == proto.ContextBreakdownExact {
		fillDerived(s, bd)
		return
	}
	if s.ContextTokens <= 0 || stats.Empty() {
		s.SetContextBreakdown(nil)
		return
	}
	s.SetContextBreakdown(transcript.BuildContextBreakdown(stats, int(s.ContextTokens), int(s.ContextWindow), 0, false))
}

// AgyMetaKey builds the cache key for a conversation's transcript metadata entry.
func AgyMetaKey(dir, conversation, rel, fullPath string) string {
	base := filepath.Join(dir, conversation)
	if rel == fullPath {
		return filepath.Join(base, rel)
	}
	return base
}

// ReadWakeReceipts reads the line-delimited wake receipt sidecar file, reporting whether the file identity remained stable.
func ReadWakeReceipts(root *os.Root, path string, receiptsFile os.FileInfo, sameExport func(a, b os.FileInfo) bool) (receipts map[string]bool, stable bool) {
	if receiptsFile == nil {
		return nil, true
	}
	data, readErr := root.ReadFile(path)
	latest, statErr := root.Lstat(path)
	stable = readErr == nil && statErr == nil && sameExport(receiptsFile, latest)
	if readErr == nil {
		receipts = make(map[string]bool)
		for row := range strings.SplitSeq(string(data), "\n") {
			if row = strings.TrimRight(row, "\r"); row != "" {
				receipts[row] = true
			}
		}
	}
	return receipts, stable
}

// BuildAgyHistoryToken appends revision and observed-wake suffixes onto the base history token.
func BuildAgyHistoryToken(base, branch, native, rewrite, wakeRev string) string {
	tok := base
	if branch != "" || native != "" || rewrite != "" {
		tok += ":" + branch + ":" + native + ":" + rewrite
	}
	if wakeRev != "" {
		tok += ":wake:" + wakeRev
	}
	return tok
}

// MergeAgyModelWindows normalizes and merges positive model context windows into dst, reporting whether any value changed.
func MergeAgyModelWindows(dst, src map[string]int) bool {
	changed := false
	for id, w := range src {
		key := strings.ToLower(strings.TrimSpace(id))
		if key != "" && w > 0 && dst[key] != w {
			dst[key] = w
			changed = true
		}
	}
	return changed
}

// AgyFallbackModels collects distinct fallback model names from session row and state.
func AgyFallbackModels(rowModel, transcriptModel, requestedModel string) []string {
	var fallbacks []string
	if rowModel != "" && rowModel != transcriptModel {
		fallbacks = append(fallbacks, rowModel)
	}
	if requestedModel != "" && requestedModel != transcriptModel && requestedModel != rowModel {
		fallbacks = append(fallbacks, requestedModel)
	}
	return fallbacks
}

// AgySnapshotWeight estimates LRU memory weight for a primary and optional full Antigravity export snapshot.
func AgySnapshotWeight(primaryBytes int64, primaryStepsCap, itemsCap int, fullBytes int64, fullStepsCap int, hasFull bool) int64 {
	weight := 2*primaryBytes + 1024*int64(primaryStepsCap+itemsCap)
	if hasFull {
		weight += 2*fullBytes + 1024*int64(fullStepsCap)
	}
	return weight
}
