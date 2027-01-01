// Package traexstore discovers TRAE CLI sessions on disk and projects their
// rollout/history files into runtime.sock session rows and transcript items.
//
// It is strictly read-only: it never creates, locks or mutates the CLI home.
// The rollout Reader's byte-offset cursors make tailing a file the CLI is
// still appending to safe: a half-written trailing line stays parked and is
// delivered only once its newline arrives.
package traexstore

import (
	"bytes"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	codexhistory "github.com/nwverse/persona/integrations/codex-sdk-go/history"
	codexpaths "github.com/nwverse/persona/integrations/codex-sdk-go/paths"
	"github.com/nwverse/persona/integrations/codex-sdk-go/rollout"
	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"

	"github.com/nwverse/persona/integrations/traex/internal/traexhome"
)

// MaxItems bounds a single full read so a huge transcript cannot flood one
// frame; callers page with the PageParams cursors.
const MaxItems = 2000

// Session is one discovered TRAE conversation.
type Session struct {
	ID        string
	Title     string
	CWD       string
	Model     string
	Path      string
	UpdatedAt time.Time
	StartedAt time.Time
	LastText  string
	Size      int64
	// ActiveWriter is true when a live thread-writer lock names this thread.
	ActiveWriter bool
}

// ReadOptions controls a transcript read. The richer PageParams drives
// session.items; ReadOptions is the legacy AfterSeq/Limit subset.
type ReadOptions struct {
	// AfterSeq returns only items with seq > AfterSeq.
	AfterSeq int64
	// Limit caps the returned items (0 defaults to 500, capped at MaxItems).
	Limit int
}

// Ownership reports whether a canonical rollout/thread id was started or
// taken over by this Persona driver. The driver backs it with its persisted
// identity registry; a nil hook means every disk session is native.
type Ownership func(canonicalID string) bool

// Store reads one TRAE home. It is safe for concurrent use; every scan opens
// and closes files independently.
type Store struct {
	home string

	ownershipMu sync.RWMutex
	ownership   Ownership

	cacheMu sync.Mutex
	cache   map[string]metaCacheEntry
}

type metaCacheEntry struct {
	size  int64
	modNS int64
	sum   rolloutSummary
}

// New opens a store rooted at home.
func New(home string) *Store {
	return &Store{home: home, cache: map[string]metaCacheEntry{}}
}

// Home returns the configured home.
func (s *Store) Home() string { return s.home }

// SetOwnership installs the driver's persisted ownership lookup. It may be
// called before the first scan and is safe to call once at construction.
func (s *Store) SetOwnership(fn Ownership) {
	s.ownershipMu.Lock()
	s.ownership = fn
	s.ownershipMu.Unlock()
}

func (s *Store) isOwned(id string) bool {
	s.ownershipMu.RLock()
	fn := s.ownership
	s.ownershipMu.RUnlock()
	return fn != nil && fn(id)
}

// Scan discovers every rollout-backed conversation and enriches it from the
// history index and writer locks. Rows are sorted newest active time first,
// ties broken by session id ascending. Compressed .jsonl.zst rollouts are not
// exposed because this module keeps a zero-third-party dependency budget and
// cannot decompress zstd.
func (s *Store) Scan() ([]Session, error) {
	files, err := codexpaths.FindRollouts(s.home)
	if err != nil {
		return nil, err
	}

	// history.jsonl: first prompt and latest prompt per session.
	prompts := s.promptIndex()
	// session_index.jsonl: canonical thread names and updated times.
	names := s.threadIndex()
	owners := traexhome.WriterOwners(s.home)

	byID := map[string]*Session{}
	fileMod := map[string]time.Time{}
	liveFiles := make(map[string]struct{}, len(files))
	for _, f := range files {
		if isCompressedRollout(f) {
			continue
		}
		liveFiles[f] = struct{}{}
		id := codexpaths.RolloutID(f)
		if id == "" {
			continue
		}
		st, err := os.Stat(f)
		if err != nil {
			continue
		}
		// Fork files share the root thread id; keep the newest rollout as the
		// canonical transcript for this conversation.
		if cur, ok := byID[id]; ok && !isPreferredRollout(f, st.ModTime(), st.Size(), cur.Path, fileMod[id], cur.Size) {
			continue
		}
		fileMod[id] = st.ModTime()
		sess := &Session{
			ID:        id,
			Path:      f,
			Size:      st.Size(),
			UpdatedAt: st.ModTime().UTC(),
		}
		sum := s.summary(f, st)
		if sum.CWD != "" {
			sess.CWD = sum.CWD
		}
		if !sum.StartedAt.IsZero() {
			sess.StartedAt = sum.StartedAt
		}
		if strings.TrimSpace(sum.LastText) != "" {
			sess.LastText = clip(sum.LastText, 400)
		}
		if name, ok := names[id]; ok && name.ThreadName != "" {
			sess.Title = name.ThreadName
			if !name.UpdatedAt.IsZero() && name.UpdatedAt.After(sess.UpdatedAt) {
				sess.UpdatedAt = name.UpdatedAt.UTC()
			}
		}
		if p, ok := prompts[id]; ok {
			if sess.Title == "" && p.First != "" {
				sess.Title = clip(p.First, 120)
			}
			if sess.LastText == "" && p.Last != "" {
				sess.LastText = clip(p.Last, 400)
			}
			if p.LastTS.After(sess.UpdatedAt) {
				sess.UpdatedAt = p.LastTS
			}
		}
		if owner, ok := owners[id]; ok && owner.Alive() {
			sess.ActiveWriter = true
		}
		byID[id] = sess
	}
	s.pruneCache(liveFiles)

	out := make([]Session, 0, len(byID))
	for _, sess := range byID {
		if sess.Title == "" {
			sess.Title = "TRAE session " + shortID(sess.ID)
		}
		out = append(out, *sess)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out, nil
}

// summary returns the cached rollout metadata/preview for a file, re-extracting
// only when (path, size, mtime) changed. The cache avoids the watcher's two
// full reads of every unchanged rollout on each tick.
func (s *Store) summary(path string, fi os.FileInfo) rolloutSummary {
	size := fi.Size()
	modNS := fi.ModTime().UnixNano()

	s.cacheMu.Lock()
	if e, ok := s.cache[path]; ok && e.size == size && e.modNS == modNS {
		sum := e.sum
		s.cacheMu.Unlock()
		return sum
	}
	s.cacheMu.Unlock()

	sum, err := extractSummary(path)
	if err != nil {
		// A transient read error leaves the cache untouched; the next scan
		// retries. The prefix is still usable when extractSummary returned one.
		if sum.CWD == "" && sum.LastText == "" {
			return rolloutSummary{}
		}
	}

	s.cacheMu.Lock()
	s.cache[path] = metaCacheEntry{size: size, modNS: modNS, sum: sum}
	s.cacheMu.Unlock()
	return sum
}

func (s *Store) pruneCache(liveFiles map[string]struct{}) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	for path := range s.cache {
		if _, ok := liveFiles[path]; !ok {
			delete(s.cache, path)
		}
	}
}

// isCompressedRollout reports whether a rollout is zstd-compressed. The module
// keeps no zstd dependency, so such files are never advertised as readable
// plain JSONL sessions.
func isCompressedRollout(path string) bool {
	return strings.HasSuffix(strings.ToLower(path), ".zst")
}

// Rows projects discovered sessions onto runtime.sock SessionRows.
func (s *Store) Rows() ([]runtimesdk.SessionRow, error) {
	sessions, err := s.Scan()
	if err != nil {
		return nil, err
	}
	return s.RowsFrom(sessions), nil
}

// RowsFrom projects an already-scanned session list onto rows using the
// ownership hook. It is the single field mapping shared by Store.Rows and the
// driver's periodic snapshot so the two projections cannot drift.
func (s *Store) RowsFrom(sessions []Session) []runtimesdk.SessionRow {
	rows := make([]runtimesdk.SessionRow, 0, len(sessions))
	for _, sess := range sessions {
		status := "offline"
		if sess.ActiveWriter {
			status = "working"
		}
		rows = append(rows, runtimesdk.SessionRow{
			SessionID:        sess.ID,
			Title:            sess.Title,
			CWD:              sess.CWD,
			Status:           status,
			Agent:            "traex",
			AgentLabel:       "TRAE CLI",
			Model:            sess.Model,
			UpdatedAt:        formatTime(sess.UpdatedAt),
			StartedAt:        formatTime(sess.StartedAt),
			LastText:         sess.LastText,
			Rev:              sess.Size,
			Launcher:         "traex",
			Starting:         false,
			StartedByPersona: s.isOwned(sess.ID),
		})
	}
	return rows
}

// ReadItems reads the transcript items for one session id. It resolves the
// rollout path through the scan so callers only need the canonical thread id.
// The read is prefix-tolerant: a half-written tail line or a single bad line
// does not discard the valid items already decoded.
func (s *Store) ReadItems(sessionID string, opts ReadOptions) ([]runtimesdk.SessionItem, int64, error) {
	path, err := s.PathFor(sessionID)
	if err != nil {
		return nil, 0, err
	}
	events, err := readEventsTolerant(path)
	if err != nil && len(events) == 0 {
		return nil, 0, err
	}
	items := eventsToItems(events)
	toSeq := int64(len(items))
	filtered := make([]runtimesdk.SessionItem, 0, len(items))
	for _, it := range items {
		if it.Seq <= opts.AfterSeq {
			continue
		}
		filtered = append(filtered, it)
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 500
	}
	if limit > MaxItems {
		limit = MaxItems
	}
	if len(filtered) > limit {
		filtered = filtered[:limit]
	}
	return filtered, toSeq, nil
}

// ReadPage reads one sliced session.items window plus a stable history token.
// It is the full paging implementation backing session.items/session.read.
func (s *Store) ReadPage(sessionID string, p PageParams) (Page, string, error) {
	path, err := s.PathFor(sessionID)
	if err != nil {
		return Page{}, "", err
	}
	events, err := readEventsTolerant(path)
	if err != nil && len(events) == 0 {
		return Page{}, "", err
	}
	items := eventsToItems(events)
	page := pageItems(items, p)
	history, err := ReadHistoryToken(path)
	if err != nil {
		return Page{}, "", err
	}
	return page, history, nil
}

// HistoryToken returns a stable source-generation identity for a canonical
// rollout file.
//
// A pure append keeps the same token: the hub's incremental sync must not
// restart from seq 0 on every new line. A real source-generation rewrite — an
// in-place edit, a truncation/shortening or an atomic replacement (new inode)
// — bumps the generation suffix even when the item count is unchanged, so the
// hub and node drop cached rows and renumber from the source tip (see
// docs/protocol/protocol.md "source-generation rewrite" and
// docs/lessons/transcript.md). The generation memory is per process and keyed
// by absolute path, mirroring the long-lived transcript file identity in
// server/internal/transcript.
func HistoryToken(path string) string {
	token, _ := ReadHistoryToken(path)
	return token
}

// ReadHistoryToken returns a read error alongside the fallback path identity.
// Only a complete read can advance the observed rollout generation.
func ReadHistoryToken(path string) (string, error) {
	return historyTokens.token(path)
}

// historyTokenRegistry remembers the last observed identity of each rollout
// path so a pure append is distinguishable from a rewrite. It is safe for
// concurrent use.
type historyTokenRegistry struct {
	// Hold one stripe across observation, file I/O and publication. Unrelated
	// paths can proceed in parallel without retaining a lock per rollout.
	stripes [64]sync.Mutex
	mu      sync.Mutex
	seens   map[string]*historyGeneration
}

type historyGeneration struct {
	ino       uint64
	size      int64  // bytes actually hashed; paired with prefixCRC from the same read
	prefixCRC uint32 // CRC32-IEEE of the whole hashed snapshot at the last observation
	gen       int64
}

var historyTokens = &historyTokenRegistry{seens: map[string]*historyGeneration{}}

// ProjectionVersion identifies the rollout-to-SessionItem projection schema.
// Bump this whenever projection changes add, remove, or re-render items for an
// unchanged rollout file so HistoryToken invalidates stale client since_seq /
// after_seq cursors and cached transcript pages across plugin upgrades.
const ProjectionVersion = 3

func (r *historyTokenRegistry) token(path string) (string, error) {
	base := fnv.New64a()
	_, _ = base.Write([]byte(path))
	pathPart := base.Sum64()
	pathToken := fmt.Sprintf("traex-hist-p%d-%016x", ProjectionVersion, pathPart)

	stripe := &r.stripes[pathPart%uint64(len(r.stripes))]
	stripe.Lock()
	defer stripe.Unlock()

	r.mu.Lock()
	prev := r.seens[path]
	var prevCopy historyGeneration
	hasPrev := prev != nil
	if hasPrev {
		prevCopy = *prev
	}
	r.mu.Unlock()

	f, err := os.Open(path)
	if err != nil {
		// A missing/unreadable file still gets a deterministic path identity;
		// callers surface the read error separately.
		return pathToken, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return pathToken, err
	}
	ino := fileInode(st)

	// The streamed byte count is the exact number of bytes wholeCRC covers, so
	// the stored size and CRC describe one snapshot even when an active file
	// grows between Stat and the streaming read (docs/lessons/transcript.md:
	// active session files grow while being read).
	wholeCRC, knownPrefixCRC, firstCRC, hashed, err := hashHistoryFile(f, prevCopy.size, hasPrev)
	if err != nil {
		return pathToken, err
	}

	rewritten := false
	if hasPrev {
		switch {
		case hashed < prevCopy.size:
			// Truncation/shortening below the previously observed tip.
			rewritten = true
		case prevCopy.ino != 0 && ino != 0 && ino != prevCopy.ino:
			// Atomic replace (write temp + rename).
			rewritten = true
		case prevCopy.size > 0 &&
			knownPrefixCRC != prevCopy.prefixCRC:
			// Any byte inside the previously observed prefix changed: an
			// in-place edit or a growing rewrite that keeps the same inode
			// and head record. A genuine append leaves that prefix untouched.
			rewritten = true
		}
	}

	r.mu.Lock()
	cur := r.seens[path]
	if cur == nil {
		cur = &historyGeneration{}
		r.seens[path] = cur
	}
	if rewritten {
		cur.gen++
	}
	cur.ino = ino
	cur.size = hashed
	cur.prefixCRC = wholeCRC
	gen := cur.gen
	r.mu.Unlock()

	// The body hash is the first record's CRC (the canonical firstHash), so a
	// pure append leaves every token component stable; gen carries rewrites.
	return fmt.Sprintf("traex-hist-p%d-%016x.%x.%08x.r%d", ProjectionVersion, pathPart, ino, firstCRC, gen), nil
}

// hashHistoryFile streams the rollout once. It returns the CRC of the whole
// current file, the CRC of the first prevSize bytes as read now (when a
// previous generation exists, used to detect a mutated prefix after a grow),
// the CRC of the first newline-terminated record for the stable token body,
// and the exact number of bytes streamed (the byte count wholeCRC covers). The
// caller pairs that count with wholeCRC rather than an earlier Stat size so an
// active file that grows during the read cannot leave size and CRC from
// different snapshots.
func hashHistoryFile(f io.Reader, prevSize int64, hasPrev bool) (wholeCRC, knownPrefixCRC, firstCRC uint32, hashed int64, err error) {
	wholeHash := crc32.NewIEEE()
	firstHash := crc32.NewIEEE()
	var prefixHash hash.Hash32
	if hasPrev && prevSize > 0 {
		prefixHash = crc32.NewIEEE()
	}
	buf := make([]byte, 64*1024)
	var total int64
	firstDone := false
	firstBytes := 0
	for {
		n, err := f.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			wholeHash.Write(chunk)
			if prefixHash != nil && total < prevSize {
				limit := int64(n)
				if remain := prevSize - total; remain < limit {
					limit = remain
				}
				prefixHash.Write(chunk[:limit])
			}
			if !firstDone {
				if i := bytes.IndexByte(chunk, '\n'); i >= 0 {
					firstHash.Write(chunk[:i])
					firstDone = true
				} else {
					firstHash.Write(chunk)
					firstBytes += len(chunk)
					if firstBytes > 1<<20 {
						firstDone = true
					}
				}
			}
			total += int64(n)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, 0, 0, 0, err
		}
	}
	wholeCRC = wholeHash.Sum32()
	if prefixHash != nil {
		knownPrefixCRC = prefixHash.Sum32()
	}
	firstCRC = firstHash.Sum32()
	return wholeCRC, knownPrefixCRC, firstCRC, total, nil
}

// Tail reads events appended after byte offset and returns their items plus
// the new cursor. A half-written trailing line leaves offset unchanged and is
// reported via Partial=true (the parked fragment is exposed by the reader),
// so the caller can retry after the writer flushes. seqStart is the sequence
// number assigned to the first returned item.
func (s *Store) Tail(sessionID string, offset, seqStart int64) (items []runtimesdk.SessionItem, nextOffset int64, partial bool, err error) {
	path, err := s.PathFor(sessionID)
	if err != nil {
		return nil, offset, false, err
	}
	return TailFile(path, offset, seqStart)
}

// TailFile is Tail for a rollout path the caller has already resolved.
func TailFile(path string, offset, seqStart int64) (items []runtimesdk.SessionItem, nextOffset int64, partial bool, err error) {
	r, err := rollout.NewReaderAt(path, offset)
	if err != nil {
		return nil, offset, false, err
	}
	defer r.Close()

	seq := seqStart
	for {
		ev, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if r.PartialLine() != nil {
				return items, r.Offset(), true, nil
			}
			if errors.Is(err, rollout.ErrMalformedLine) {
				// The complete malformed line was consumed; keep scanning.
				continue
			}
			return items, r.Offset(), false, err
		}
		mapped := eventToItems(ev, seq)
		items = append(items, mapped...)
		seq += int64(len(mapped))
	}
	return items, r.Offset(), false, nil
}

// CurrentCursor returns the committed byte offset (after the last complete
// newline-terminated line) and the number of projected items for a session.
// It is the safe starting point for tailing a file that may already be large:
// a trailing half-written line is excluded.
func (s *Store) CurrentCursor(sessionID string) (offset int64, seq int64, err error) {
	path, err := s.PathFor(sessionID)
	if err != nil {
		return 0, 0, err
	}
	r, err := rollout.NewReader(path)
	if err != nil {
		return 0, 0, err
	}
	defer r.Close()
	count := int64(0)
	for {
		ev, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if r.PartialLine() != nil {
				break
			}
			if errors.Is(err, rollout.ErrMalformedLine) {
				continue
			}
			return 0, 0, err
		}
		count += int64(len(eventToItems(ev, count+1)))
	}
	return r.Offset(), count, nil
}

// isPreferredRollout reports whether a candidate rollout file should replace
// the currently selected rollout for the same session id. Selection is total
// and walk-order-independent: newer ModTime wins, ties break by larger Size,
// then lexicographically later path.
func isPreferredRollout(candPath string, candMod time.Time, candSize int64, curPath string, curMod time.Time, curSize int64) bool {
	if curPath == "" {
		return true
	}
	if !candMod.Equal(curMod) {
		return candMod.After(curMod)
	}
	if candSize != curSize {
		return candSize > curSize
	}
	return candPath > curPath
}

// PathFor resolves a session id to its canonical rollout path.
func (s *Store) PathFor(sessionID string) (string, error) {
	if !codexpaths.IsUUID(sessionID) {
		return "", ErrSessionNotFound
	}
	files, err := codexpaths.FindRollouts(s.home)
	if err != nil {
		return "", err
	}
	var match string
	var matchMod time.Time
	var matchSize int64
	for _, f := range files {
		if isCompressedRollout(f) {
			continue
		}
		if codexpaths.RolloutID(f) != sessionID {
			continue
		}
		st, err := os.Stat(f)
		if err != nil {
			continue
		}
		if isPreferredRollout(f, st.ModTime(), st.Size(), match, matchMod, matchSize) {
			match, matchMod, matchSize = f, st.ModTime(), st.Size()
		}
	}
	if match == "" {
		return "", ErrSessionNotFound
	}
	return match, nil
}

// ErrSessionNotFound is returned when no readable rollout backs the requested id.
var ErrSessionNotFound = errors.New("traexstore: session not found")

type promptIndex struct {
	First  string
	Last   string
	LastTS time.Time
}

func (s *Store) promptIndex() map[string]promptIndex {
	path := codexpaths.HistoryFile(s.home)
	entries, err := codexhistory.ReadEntries(path)
	if err != nil {
		return map[string]promptIndex{}
	}
	out := map[string]promptIndex{}
	for _, e := range entries {
		if e.SessionID == "" {
			continue
		}
		p := out[e.SessionID]
		if p.First == "" {
			p.First = e.Text
		}
		p.Last = e.Text
		if !e.Time.IsZero() {
			p.LastTS = e.Time
		} else if e.TS > 0 {
			p.LastTS = time.Unix(e.TS, 0).UTC()
		}
		out[e.SessionID] = p
	}
	return out
}

func (s *Store) threadIndex() map[string]codexhistory.ThreadIndex {
	rows, err := codexhistory.ReadThreadIndex(codexpaths.SessionIndexFile(s.home))
	if err != nil {
		return map[string]codexhistory.ThreadIndex{}
	}
	out := make(map[string]codexhistory.ThreadIndex, len(rows))
	for _, r := range rows {
		if r.ID != "" {
			out[r.ID] = r
		}
	}
	return out
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func shortID(id string) string {
	if len(id) >= 8 {
		return id[:8]
	}
	return id
}

// RelPath returns the home-relative slash path for a rollout, for wire use.
func RelPath(home, path string) string {
	rel, err := filepath.Rel(home, path)
	if err != nil {
		return codexpaths.ToSlash(path)
	}
	return codexpaths.ToSlash(rel)
}
