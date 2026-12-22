// Package store is the avatar2d pack library: imports, versions and the
// current pack selection on disk, including the optional local pack.
//
// Disk layout (unchanged from the Python implementation):
//
//	state.json            {"format":1,"active":{...}|null,
//	                       "packs":{id:{"next":n,"variant":...}}, ...other keys}
//	packs/<id>/<n>/       immutable imported version with pack.json, PNGs,
//	                      SHA256SUMS and meta.json
//	imports/<hex>/        staging for one whole-zip import (removed after use)
//
// Every write is a temp file renamed into place; the tree remover never
// follows symlinks.
package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/text/cases"
)

const (
	GiB = 1024 * MiB

	stateFormat     = 1
	localVersion    = 0 // version number of the pack_path pack (not stored in the library)
	maxProblems     = 50
	maxTextBytes    = MiB
	copyChunk       = MiB
	normalizedRects = "rects.normalized.json"
)

var (
	idRe      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	importRe  = regexp.MustCompile(`^[0-9a-f]{16}$`)
	versionRe = regexp.MustCompile(`^[1-9][0-9]{0,8}$`)
	partRe    = regexp.MustCompile(`^([0-9]{5})\.part$`)
)

var skipNames = map[string]bool{
	".DS_Store": true, "Thumbs.db": true, "desktop.ini": true,
}

const pngSignature = "\x89PNG\r\n\x1a\n"

// Limits mirrors store.Limits.
type Limits struct {
	Upload     int64
	Unpacked   int64
	Files      int
	Entries    int
	ZipIndex   int64
	Side       int
	WorkSide   int
	Memory     int64
	Total      int64
	WarnTotal  int64
	Keep       int
	PartSize   int64
	Parts      int
	Imports    int
	StagingTTL float64
}

func defaultLimits() Limits {
	return Limits{
		Upload:     200 * MiB,
		Unpacked:   300 * MiB,
		Files:      2000,
		Entries:    8000,
		ZipIndex:   8 * MiB,
		Side:       4096,
		WorkSide:   2048,
		Memory:     512 * MiB,
		Total:      1 * GiB,
		WarnTotal:  800 * MiB,
		Keep:       3,
		PartSize:   8 * MiB,
		Parts:      1000,
		Imports:    4,
		StagingTTL: 24 * 3600,
	}
}

// StoreError is a refusal the management API should answer with an HTTP
// status. Problems are plain Chinese problem dicts.
type StoreError struct {
	Problems []Problem
	Status   int
}

func (e *StoreError) Error() string {
	if len(e.Problems) > 0 {
		return e.Problems[0].Message
	}
	return "store error"
}

func newStoreError(status int, ps ...Problem) *StoreError {
	if len(ps) == 0 {
		ps = []Problem{problem("unknown", nil, map[string]any{"detail": "store error"})}
	}
	return &StoreError{Problems: ps, Status: status}
}

// Status maps a store error to its HTTP status. A nil error is 0; anything
// not carrying a store status is a 500.
func Status(err error) int {
	if err == nil {
		return 0
	}
	var se *StoreError
	if errors.As(err, &se) {
		if se.Status > 0 {
			return se.Status
		}
		return 422
	}
	return 500
}

// refusal is an internal import-check stop; its problems become the report's
// error list (never an API error).
type refusal struct {
	problems []Problem
}

func (r *refusal) Error() string {
	if len(r.problems) > 0 {
		return r.problems[0].Code
	}
	return "refused"
}

func refuse(ps ...Problem) error { return &refusal{problems: ps} }

// Store is the pack library. All public methods are safe for concurrent use.
type Store struct {
	limits     Limits
	data       string // real (symlink-resolved) data directory
	packsDir   string
	importsDir string
	statePath  string
	localPath  string

	mu sync.Mutex

	localMu    sync.Mutex
	localCache *localCacheEntry
}

type localCacheEntry struct {
	key [3]any
	res map[string]any
}

// New opens (creating if needed) the data directory and its packs/imports
// trees. local is the optional pack_path directory ("" when unset).
func New(dataDir, local string) (*Store, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, errors.New("store: data directory is required")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(dataDir)
	if err != nil {
		return nil, err
	}
	s := &Store{
		limits:     defaultLimits(),
		data:       real,
		packsDir:   filepath.Join(real, "packs"),
		importsDir: filepath.Join(real, "imports"),
		statePath:  filepath.Join(real, "state.json"),
		localPath:  local,
	}
	for _, d := range []string{s.packsDir, s.importsDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
		if !isRealDir(d) {
			return nil, fmt.Errorf("store directory must not be a symlink: %s", filepath.Base(d))
		}
	}
	// Clean only our abandoned staging directories, never pack versions.
	entries, err := os.ReadDir(s.importsDir)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !importRe.MatchString(entry.Name()) {
			continue
		}
		if st, e := entry.Info(); e == nil && time.Since(st.ModTime()).Seconds() > s.limits.StagingTTL {
			if err = s.removeTree(filepath.Join(s.importsDir, entry.Name())); err != nil {
				return nil, err
			}
		}
	}
	return s, nil
}

// ---------------------------------------------------------------------------
// JSON / atomic writes
// ---------------------------------------------------------------------------

func jsonUnmarshal(data []byte, v any) error {
	return json.Unmarshal(data, v)
}

func jsonMarshal(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

// writeJSONIndent encodes like Python json.dumps(ensure_ascii=False,
// indent=2) plus a trailing newline.
func writeJSONIndent(path string, doc any) error {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return err
	}
	return atomicWrite(path, []byte(b.String()), 0o600)
}

// readJSON returns the decoded document, or nil when missing/unreadable.
func readJSON(path string) any {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return nil
	}
	return v
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand failure is not recoverable; fall back to time-ish bytes.
		return fmt.Sprintf("%016x", timeNow().UnixNano())
	}
	return hex.EncodeToString(b)
}

// atomicWrite writes path as a whole: temp file in the same directory,
// fsync, rename over the old one, fsync the directory.
func atomicWrite(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp := filepath.Join(dir, "."+filepath.Base(path)+".tmp-"+randomHex(4))
	fd, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	cleanup := func() { _ = os.Remove(tmp) }
	if _, err := fd.Write(data); err != nil {
		_ = fd.Close()
		cleanup()
		return err
	}
	if err := fd.Sync(); err != nil {
		_ = fd.Close()
		cleanup()
		return err
	}
	if err := fd.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		cleanup()
		return err
	}
	fsyncDir(dir)
	return nil
}

func fsyncDir(path string) {
	d, err := os.Open(path)
	if err != nil {
		return
	}
	defer d.Close()
	_ = d.Sync()
}

// ---------------------------------------------------------------------------
// small type helpers
// ---------------------------------------------------------------------------

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func asList(v any) []any {
	if a, ok := v.([]any); ok {
		return a
	}
	return nil
}

// jsonNumber accepts the float64 numbers encoding/json produces as well as
// ints used in tests.
func jsonNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	}
	return 0, false
}

func jsonInt(v any) (int, bool) {
	f, ok := jsonNumber(v)
	if !ok || f != float64(int64(f)) {
		return 0, false
	}
	return int(f), true
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// ---------------------------------------------------------------------------
// filesystem safety
// ---------------------------------------------------------------------------

func isRealDir(path string) bool {
	st, err := os.Lstat(path)
	if err != nil {
		return false
	}
	return st.IsDir()
}

// dirBytes sums regular files under path without following symlinks.
func dirBytes(path string) int64 {
	var total int64
	_ = filepath.WalkDir(path, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != path {
				if li, lerr := os.Lstat(p); lerr == nil && li.Mode()&os.ModeSymlink != 0 {
					return filepath.SkipDir
				}
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total
}

// removeTree removes a directory under DATA without ever following a
// symlink component. A real directory is renamed aside first (atomic
// disappearance) and then removed.
func (s *Store) removeTree(path string) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(s.data, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return fmt.Errorf("refusing to remove a path outside the data directory")
	}
	if path == s.data {
		return fmt.Errorf("refusing to remove the data directory itself")
	}
	parent := filepath.Dir(path)
	relParent, err := filepath.Rel(s.data, parent)
	if err != nil {
		return err
	}
	expected := filepath.Join(s.data, relParent)
	realParent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		// Parent missing: nothing to remove.
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if realParent != expected {
		return fmt.Errorf("refusing to remove through a symlink inside the data directory")
	}
	if _, err := os.Lstat(path); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if !isRealDir(path) {
		return os.Remove(path)
	}
	aside := filepath.Join(parent, ".del-"+filepath.Base(path)+"-"+randomHex(4))
	if err := os.Rename(path, aside); err != nil {
		return err
	}
	return os.RemoveAll(aside)
}

// diskFree returns the free bytes of the filesystem holding path.
func diskFree(path string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
}

// ---------------------------------------------------------------------------
// state.json
// ---------------------------------------------------------------------------

func (s *Store) loadState() map[string]any {
	st, ok := readJSON(s.statePath).(map[string]any)
	if !ok {
		st = map[string]any{}
	}
	st["format"] = stateFormat
	packsRaw, _ := st["packs"].(map[string]any)
	packs := map[string]any{}
	if packsRaw != nil {
		for k, v := range packsRaw {
			if _, ok := v.(map[string]any); ok {
				packs[k] = v
			}
		}
	}
	st["packs"] = packs
	if a, ok := st["active"].(map[string]any); ok {
		pid, pidOK := a["pack"].(string)
		_, nOK := jsonInt(a["version"])
		if !pidOK || !idRe.MatchString(pid) || !nOK {
			st["active"] = nil
		}
	} else {
		st["active"] = nil
	}
	return st
}

func (s *Store) saveState(st map[string]any) error {
	return writeJSONIndent(s.statePath, st)
}

// stateEntry returns the packs[pid] entry, merging a case-only duplicate
// key (ids differing only by case share a directory on macOS).
func stateEntry(st map[string]any, pid string) map[string]any {
	packs := st["packs"].(map[string]any)
	key := strings.ToLower(pid)
	for k := range packs {
		if k != pid && strings.ToLower(k) == key {
			old := packs[k]
			delete(packs, k)
			if _, exists := packs[pid]; !exists {
				if om, ok := old.(map[string]any); ok {
					packs[pid] = om
				}
			}
		}
	}
	entry, ok := packs[pid].(map[string]any)
	if !ok {
		entry = map[string]any{}
		packs[pid] = entry
	}
	return entry
}

func nextNumber(entry map[string]any) int {
	if n, ok := jsonInt(entry["next"]); ok && n > 0 {
		return n
	}
	return 1
}

func (s *Store) forgetPack(st map[string]any, pid string, nextN int) {
	entry := stateEntry(st, pid)
	n := nextN
	if cur := nextNumber(entry); cur > n {
		n = cur
	}
	st["packs"].(map[string]any)[pid] = map[string]any{"next": n}
}

// ---------------------------------------------------------------------------
// id helpers
// ---------------------------------------------------------------------------

var idReGo = idRe

// deriveID derives a pack id from an upload file name ("My Avatar.zip" ->
// "My-Avatar"); nil without a usable name.
func deriveID(name string) *string {
	if name == "" {
		return nil
	}
	base := filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	stem := regexp.MustCompile(`(?i)\.zip$`).ReplaceAllString(base, "")
	stem = strings.TrimSpace(nfcString(stem))
	if stem == "" {
		return nil
	}
	asciiPart := regexp.MustCompile(`[^A-Za-z0-9_.:-]+`).ReplaceAllString(stem, "-")
	asciiPart = strings.Trim(asciiPart, "-_.:")
	if regexp.MustCompile(`^[A-Za-z0-9_.: -]+$`).MatchString(stem) && len(asciiPart) <= 120 && idReGo.MatchString(asciiPart) {
		v := asciiPart
		return &v
	}
	digestInput := cases.Fold().String(nfcString(stem))
	sum := sha256Hex(digestInput)
	digest := sum[:8]
	baseID := asciiPart
	if len(baseID) > 100 {
		baseID = baseID[:100]
	}
	baseID = strings.TrimRight(baseID, "-_.:")
	if baseID == "" || !idReGo.MatchString(baseID) {
		baseID = "avatar"
	}
	v := baseID + "-" + digest
	return &v
}

func labelFromName(name string) *string {
	if name == "" {
		return nil
	}
	base := filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	stem := regexp.MustCompile(`(?i)\.zip$`).ReplaceAllString(base, "")
	stem = strings.TrimSpace(stem)
	if len(stem) > 80 {
		stem = stem[:80]
	}
	if stem == "" {
		return nil
	}
	return &stem
}

func cleanName(name any) *string {
	s, ok := name.(string)
	if !ok || strings.TrimSpace(s) == "" {
		return nil
	}
	base := filepath.Base(strings.ReplaceAll(s, "\\", "/"))
	d := displayName(strings.TrimSpace(base))
	if len(d) > 200 {
		d = d[:200]
	}
	d = strings.TrimSpace(d)
	if d == "" {
		return nil
	}
	return &d
}

func displayName(name string) string {
	var b strings.Builder
	for _, r := range name {
		if r >= 0x20 && r != 0x7f {
			b.WriteRune(r)
		} else {
			b.WriteRune('?')
		}
	}
	text := b.String()
	if len([]rune(text)) <= 120 {
		return text
	}
	runes := []rune(text)
	return string(runes[:117]) + "..."
}
