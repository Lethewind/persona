package panebind

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

const agyMinCatalogWindow = 1024

// AgyTitleBook caches conversation titles parsed from agy's metadata file.
type AgyTitleBook struct {
	path   string
	file   os.FileInfo
	titles map[string]string
}

func (b *AgyTitleBook) Path() string {
	if b == nil {
		return ""
	}
	return b.path
}

func (b *AgyTitleBook) File() os.FileInfo {
	if b == nil {
		return nil
	}
	return b.file
}

func (b *AgyTitleBook) Title(id string) string {
	if b == nil {
		return ""
	}
	return b.titles[strings.ToLower(id)]
}

// ReadAgyTitles reads the titles in agy's metadata file at path, returning nil when it cannot be opened.
func ReadAgyTitles(path string, maxBytes int64) *AgyTitleBook {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	book := &AgyTitleBook{path: path, file: info}
	if info.Size() > maxBytes {
		return book
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil
	}
	var meta struct {
		Conversations map[string]struct {
			Summary *struct {
				Title string `json:"Title"`
			} `json:"summary"`
		} `json:"conversations"`
	}
	if int64(len(raw)) > maxBytes || json.Unmarshal(raw, &meta) != nil {
		return book
	}
	book.titles = make(map[string]string, len(meta.Conversations))
	for id, c := range meta.Conversations {
		if c.Summary == nil {
			continue
		}
		if title := strings.Join(strings.Fields(c.Summary.Title), " "); title != "" {
			book.titles[strings.ToLower(id)] = title
		}
	}
	return book
}

// AgyPlanArgvConflict reports whether argv carries permission flags incompatible with --mode plan.
func AgyPlanArgvConflict(argv []string) bool {
	for i := 0; i < len(argv); i++ {
		flag, val, hasVal := strings.Cut(argv[i], "=")
		switch flag {
		case "--dangerously-skip-permissions", "--yolo", "--":
			return true
		case "--mode":
			if !hasVal && i+1 < len(argv) {
				i++
				val = argv[i]
			}
			if strings.TrimSpace(val) != proto.ModePlan {
				return true
			}
		}
	}
	return false
}

var agyScreenErrorIDRowRe = lazyre.New(`^Error ID: ([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})-([0-9]+)$`)

// ParseAgyScreenErrorPlain finds agy's screen-only quota/API error block from plain text lines.
func ParseAgyScreenErrorPlain(plain, conversation string, inputSeq, maxGap, maxWrap int) (index int, message string, ok bool) {
	rows := strings.Split(strings.ReplaceAll(plain, "\r\n", "\n"), "\n")
	at, conv, idx := -1, "", 0
	for i := len(rows) - 1; i >= 0 && at < 0; i-- {
		if m := agyScreenErrorIDRowRe.FindStringSubmatch(strings.TrimSpace(rows[i])); m != nil {
			if n, err := strconv.Atoi(m[2]); err == nil {
				at, conv, idx = i, m[1], n
			}
		}
	}
	if at < 1 || conv != conversation || idx+1 <= inputSeq || idx+1-inputSeq > maxGap {
		return 0, "", false
	}
	var parts []string
	for i := at - 1; i >= 0 && i >= at-1-maxWrap; i-- {
		row := strings.TrimSpace(rows[i])
		if row == "" {
			return 0, "", false
		}
		if rest, warned := strings.CutPrefix(row, "⚠"); warned {
			parts = append(parts, strings.TrimSpace(strings.TrimPrefix(rest, "️")))
			slices.Reverse(parts)
			if parts[0] == "" {
				return 0, "", false
			}
			return idx, strings.Join(parts, " "), true
		}
		parts = append(parts, row)
	}
	return 0, "", false
}

// ParseAgyModelWindow parses an optional context window token count from `agy models`.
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
	lower = strings.TrimSpace(strings.TrimSuffix(lower, "tokens"))
	lower = strings.ReplaceAll(strings.ReplaceAll(lower, ",", ""), "_", "")
	if lower == "" {
		return 0
	}
	mult := 1
	switch lower[len(lower)-1] {
	case 'k':
		mult, lower = 1_000, lower[:len(lower)-1]
	case 'm':
		mult, lower = 1_000_000, lower[:len(lower)-1]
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
	if w := n * mult; w >= agyMinCatalogWindow {
		return w
	}
	return 0
}

// AgyRecordModelWindows merges positive normalized model window entries into dst.
func AgyRecordModelWindows(dst, windows map[string]int) {
	for id, w := range windows {
		key := strings.ToLower(strings.TrimSpace(id))
		if key != "" && w > 0 {
			dst[key] = w
		}
	}
}

// AgyModelCandidates expands models with effort-stripped fallback candidates.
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

// LookupAgyWindowMap resolves model's context window from a discovered window map.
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

// AgyContextWindow resolves the context window for an Antigravity session without fabricating unknown models.
func AgyContextWindow(model string, recorded, used int, launcherLookup func([]string) int, catalogLookup, builtinLookup func(string) int, fallbackModels ...string) int {
	if recorded > 0 {
		return recorded
	}
	allModels := make([]string, 0, 1+len(fallbackModels))
	if strings.TrimSpace(model) != "" {
		allModels = append(allModels, model)
	}
	allModels = append(allModels, fallbackModels...)
	candidates := AgyModelCandidates(allModels...)
	if launcherLookup != nil {
		if w := launcherLookup(candidates); w > 0 {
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
	if builtinLookup != nil {
		for _, m := range allModels {
			if w := builtinLookup(m); w > 0 {
				return w
			}
		}
	}
	return 0
}

// ProbeAgyMetaFiles stats the data-root chain and transcript sidecars for cache revalidation.
func ProbeAgyMetaFiles(dir, conversation, preferred, primaryRel, fullRel, noticeFile, steeredFile, retryFile string, ctime func(os.FileInfo) time.Time) (dirs [5]os.FileInfo, path string, file, notices, steered, retries os.FileInfo, missing bool) {
	if (runtime.GOOS != "darwin" && runtime.GOOS != "linux") || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir ||
		(preferred != primaryRel && preferred != fullRel) {
		return
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() || ctime(info).IsZero() {
		return
	}
	dirs[0] = info
	parent := dir
	for i, component := range [...]string{"brain", conversation, ".system_generated", "logs"} {
		parent = filepath.Join(parent, component)
		info, err := os.Lstat(parent)
		if i < 2 && errors.Is(err, os.ErrNotExist) {
			return [5]os.FileInfo{}, "", nil, nil, nil, nil, true
		}
		if err != nil || !info.IsDir() || ctime(info).IsZero() {
			return [5]os.FileInfo{}, "", nil, nil, nil, nil, false
		}
		dirs[i+1] = info
	}
	path = preferred
	info, err = os.Lstat(filepath.Join(parent, filepath.Base(path)))
	if errors.Is(err, os.ErrNotExist) {
		if path == fullRel {
			path = primaryRel
		} else {
			path = fullRel
		}
		info, err = os.Lstat(filepath.Join(parent, filepath.Base(path)))
	}
	if err != nil || !info.Mode().IsRegular() {
		return [5]os.FileInfo{}, "", nil, nil, nil, nil, false
	}
	file = info
	if s, err := os.Lstat(filepath.Join(dir, "brain", conversation, noticeFile)); err == nil && s.Mode().IsRegular() {
		notices = s
	}
	if s, err := os.Lstat(filepath.Join(dir, "brain", conversation, steeredFile)); err == nil && s.Mode().IsRegular() {
		steered = s
	}
	if s, err := os.Lstat(filepath.Join(dir, "brain", conversation, retryFile)); err == nil && s.Mode().IsRegular() {
		retries = s
	}
	return dirs, path, file, notices, steered, retries, false
}

// AgyResolveNativeTitle loads or reuses a cached AgyTitleBook for path and returns conversation's title.
func AgyResolveNativeTitle(
	path, conversation string,
	maxBytes int64,
	passBooks *map[string]*AgyTitleBook,
	loadCached func(path string) *AgyTitleBook,
	storeCached func(path string, book *AgyTitleBook),
	sameFile func(a, b os.FileInfo) bool,
) string {
	if passBooks != nil {
		if book, ok := (*passBooks)[path]; ok {
			return book.Title(conversation)
		}
	}
	remember := func(book *AgyTitleBook) {
		if passBooks == nil {
			return
		}
		if *passBooks == nil {
			*passBooks = map[string]*AgyTitleBook{}
		}
		(*passBooks)[path] = book
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		remember(nil)
		return ""
	}
	book := loadCached(path)
	if book == nil || book.Path() != path || !sameFile(info, book.File()) || time.Since(info.ModTime()) <= time.Second {
		if book = ReadAgyTitles(path, maxBytes); book == nil {
			remember(nil)
			return ""
		}
		storeCached(path, book)
	}
	remember(book)
	return book.Title(conversation)
}

// AgyFallbackModels collects distinct fallback model IDs for context-window lookup.
func AgyFallbackModels(s *proto.Session, transcriptModel, stateModel string) []string {
	if s == nil {
		return nil
	}
	var out []string
	if s.Model != "" && s.Model != transcriptModel {
		out = append(out, s.Model)
	}
	requested := stateModel
	if s.RequestedModel != nil && *s.RequestedModel != "" {
		requested = *s.RequestedModel
	}
	if requested != "" && requested != transcriptModel && requested != s.Model {
		out = append(out, requested)
	}
	return out
}

// IsNativeExecutablePath reports whether path begins with a recognized native executable binary header
// (ELF, Mach-O 32/64/fat, or valid PE with DOS header + PE\x00\x00 signature), distinguishing real compiled
// binaries from shebang-free shell scripts (including text starting with "MZ").
func IsNativeExecutablePath(path string) bool {
	if path == "" {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	var head [64]byte
	n, err := f.Read(head[:])
	if err != nil || n < 4 {
		return false
	}
	if head[0] == 'M' && head[1] == 'Z' {
		if n < 64 {
			return false
		}
		peOff := int64(binary.LittleEndian.Uint32(head[60:64]))
		if peOff < 64 || peOff+4 > info.Size() {
			return false
		}
		var sig [4]byte
		if sn, rerr := f.ReadAt(sig[:], peOff); rerr != nil || sn < 4 {
			return false
		}
		return sig[0] == 'P' && sig[1] == 'E' && sig[2] == 0 && sig[3] == 0
	}
	if head[0] == 0x7f && head[1] == 'E' && head[2] == 'L' && head[3] == 'F' {
		return true
	}
	u := uint32(head[0])<<24 | uint32(head[1])<<16 | uint32(head[2])<<8 | uint32(head[3])
	switch u {
	case 0xfeedface, 0xcefaedfe, 0xfeedfacf, 0xcffaedfe, 0xcafebabe, 0xbebafeca, 0xcafebabf, 0xbfbafeca:
		return true
	}
	return false
}
