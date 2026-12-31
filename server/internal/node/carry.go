package node

import (
	"crypto/sha256"
	"maps"
	"os"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/resident/ownerlines"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/transcript"
)

// A resident node (attach.go) makes a new Node for every hub connection. Carrying background-task scans and quick
// metas across reconnects avoids re-reading gigabytes of unchanged transcripts on every hub slot switch. Each carried
// scan is revalidated on first use (os.SameFile + hashed head); carried quick metas clear readAt so changed files are
// never skipped by metaMinInterval and only size+mtime matches reuse cached head+tail metadata.

// finishedCarry preserves a resident node's in-memory finished-terminal grace clocks and ownership fallbacks across
// hub reconnects (attach.go) so a transient reconnect never resets a 30-minute idle reclaim timer to zero. A full
// node process restart still starts fresh in memory. blockedAt is the same kind of continuous clock (agent_status.go).
type finishedCarry struct {
	mu            sync.Mutex
	finishedSince map[string]finishedClock
	agentTerms    map[string]string
	agentRoots    map[string]bool
	herdrTabMarks map[string]herdrTabMark
	blockedAt     map[string]time.Time
	state         record.PendingCarry // the newest connection's, for the limits pending in it
}

// connectionCarry bundles the resident cross-connection carriers; unread is the per-replacement one-shot DTO.
type connectionCarry struct {
	bg         *transcriptindex.Carry[quickMeta, *bgScan]
	finished   *finishedCarry
	unread     *unreadCarry
	ownerLines *ownerlines.Report
	readonly   *readonlyreport.Registry
}

func (c *connectionCarry) adopt(n *Node) {
	n.adoptBgScans(c.bg)
	n.adoptFinishedTerminals(c.finished)
	n.unread = c.unread
	n.ownerLines.Adopt(c.ownerLines)
	n.state.AdoptPending(&c.finished.state)
	if c.readonly != nil {
		n.readonlyReports.Set(c.readonly)
	}
}

func (c *connectionCarry) handOver(n *Node) {
	n.handOverBgScans(c.bg)
	n.handOverFinishedTerminals(c.finished)
}

// mergeCarryMap copies src into dst for keys dst does not already hold, returning dst (initialized when needed).
func mergeCarryMap[K comparable, V any](dst map[K]V, src map[K]V) map[K]V {
	for k, v := range src {
		if _, ok := dst[k]; !ok {
			if dst == nil {
				dst = map[K]V{}
			}
			dst[k] = v
		}
	}
	return dst
}

// adoptFinishedTerminals restores the finished-terminal grace clocks and ownership records handed over by the previous
// connection's Node. Called before Serve while nothing else runs on n.
func (n *Node) adoptFinishedTerminals(c *finishedCarry) {
	if c == nil {
		return
	}
	c.mu.Lock()
	since, terms, roots, marks, blocked := c.finishedSince, c.agentTerms, c.agentRoots, c.herdrTabMarks, c.blockedAt
	c.finishedSince, c.agentTerms, c.agentRoots, c.herdrTabMarks, c.blockedAt = nil, nil, nil, nil, nil
	c.mu.Unlock()
	n.mu.Lock()
	defer n.mu.Unlock()
	n.finishedSince = mergeCarryMap(n.finishedSince, since)
	n.blockedAt = mergeCarryMap(n.blockedAt, blocked)
	n.agentTerms = mergeCarryMap(n.agentTerms, terms)
	n.herdrTabMarks = mergeCarryMap(n.herdrTabMarks, marks)
	n.agentRoots = mergeCarryMap(n.agentRoots, roots) // agentRoots is a true-only set (personatab.go)
}

// handOverFinishedTerminals saves n's finished-terminal grace clocks and ownership records for the next connection's
// Node once Serve returns.
func (n *Node) handOverFinishedTerminals(c *finishedCarry) {
	if c == nil {
		return
	}
	n.mu.Lock()
	since := maps.Clone(n.finishedSince)
	terms := maps.Clone(n.agentTerms)
	roots := maps.Clone(n.agentRoots)
	marks := maps.Clone(n.herdrTabMarks)
	blocked := maps.Clone(n.blockedAt)
	n.mu.Unlock()
	c.mu.Lock()
	c.finishedSince, c.agentTerms, c.agentRoots, c.herdrTabMarks, c.blockedAt = since, terms, roots, marks, blocked
	c.mu.Unlock()
}

// adoptBgScans gives n the quick metas and scans the last connection's Node handed over. Called before Serve.
func (n *Node) adoptBgScans(c *transcriptindex.Carry[quickMeta, *bgScan]) {
	c.Adopt(func(sc *bgScan) { // each scan's lock without n.mu: n.mu is never held while taking a bgScan's lock
		sc.mu.Lock()
		sc.seen.carried = true
		sc.mu.Unlock()
	}, func(metas map[string]quickMeta, scans map[string]*bgScan) {
		n.mu.Lock()
		defer n.mu.Unlock()
		// Zero readAt so a file modified across reconnect is re-read immediately instead of hitting metaMinInterval.
		n.transcriptMetaCache.Metas().MergeMissing(metas, func(m quickMeta) quickMeta { m.readAt = time.Time{}; return m })
		n.transcriptMetaCache.Scans().MergeMissing(scans) // the new Node's own entries win
	})
}

// handOverBgScans leaves n's quick metas and scans for the next connection's Node once Serve has returned.
func (n *Node) handOverBgScans(c *transcriptindex.Carry[quickMeta, *bgScan]) {
	n.mu.Lock()
	defer n.mu.Unlock()
	c.HandOver(&n.transcriptMetaCache)
}

// bgHeadLen: how many of a transcript's first bytes a scan hashes to know the file again on the next connection.
const bgHeadLen = 4 << 10

// bgSeen is the file a scan read, to tell on a later connection whether the path still holds it.
type bgSeen struct {
	carried bool        // handed over from the last connection's Node and not checked since
	file    os.FileInfo // the file read, from its open handle (os.SameFile)
	headLen int64       // min(offset, bgHeadLen): how many of its first bytes head is of
	head    [sha256.Size]byte
}

// note records f (st its Stat) as the file a scan has read up to off. It reads the file's head only when that is not
// the same file, or the scan's offset is still within the head; a scan that goes on adds nothing to read.
func (s *bgSeen) note(f *os.File, st os.FileInfo, off int64) {
	n := min(off, bgHeadLen)
	if s.file != nil && os.SameFile(s.file, st) && s.headLen == n {
		return
	}
	head, ok := headSum(f, n)
	if !ok {
		s.file, s.headLen = nil, 0 // not known again: the next connection starts the scan over
		return
	}
	s.file, s.headLen, s.head = st, n, head
}

func (s *bgSeen) matches(f *os.File, st os.FileInfo, off int64) bool {
	if f == nil || st == nil || s.file == nil || !os.SameFile(s.file, st) || st.Size() < off {
		return false
	}
	head, ok := headSum(f, s.headLen)
	return ok && head == s.head
}

// checkCarried is a carried scan's first use on the new connection (caller holds sc.mu): it keeps its offset and meta
// only when f, the path opened now (st its Stat), is the file it read, not shorter than what it read, and starts with
// the same bytes. f nil: the path could not be read. A scan whose big first read still runs is checked once it is done.
func (sc *bgScan) checkCarried(f *os.File, st os.FileInfo) {
	if !sc.seen.carried || sc.pending {
		return
	}
	sc.seen.carried = false
	if sc.seen.matches(f, st, sc.off) {
		return
	}
	sc.off, sc.meta, sc.seen = 0, transcript.Meta{}, bgSeen{}
}

// headSum hashes the first n bytes of f (at most bgHeadLen); false when f has fewer.
func headSum(f *os.File, n int64) ([sha256.Size]byte, bool) {
	var buf [bgHeadLen]byte
	if n > bgHeadLen {
		n = bgHeadLen
	}
	if got, _ := f.ReadAt(buf[:n], 0); int64(got) != n {
		return [sha256.Size]byte{}, false
	}
	return sha256.Sum256(buf[:n]), true
}
