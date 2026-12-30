package personaltodos

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// personalTodoListRevision is an optional cheap revision probe implemented by the shared to-do ledger.
// It stays a module-local capability assertion (matching personalTodoSource) so modapi.PersonalTodoPort
// retains its pinned public surface.
type personalTodoListRevision interface {
	ListRevision(ctx context.Context) (string, bool)
}

type listETagEntry struct {
	baseKey      string
	nextBoundary time.Time
	tag          string
}

type listETagState struct {
	writes  atomic.Uint64
	mu      sync.Mutex
	entries map[string]listETagEntry
}

func newListETagState() *listETagState {
	return &listETagState{entries: make(map[string]listETagEntry, 2)}
}

func (e *listETagState) bumpWrite() {
	if e == nil {
		return
	}
	e.writes.Add(1)
	e.mu.Lock()
	clear(e.entries)
	e.mu.Unlock()
}

func (e *listETagState) writeRev() uint64 {
	if e == nil {
		return 0
	}
	return e.writes.Load()
}

func (e *listETagState) match(scope, baseKey string, now time.Time) (string, bool) {
	if e == nil {
		return "", false
	}
	e.mu.Lock()
	entry, ok := e.entries[scope]
	e.mu.Unlock()
	if !ok || entry.baseKey != baseKey {
		return "", false
	}
	if !entry.nextBoundary.IsZero() && !now.Before(entry.nextBoundary) {
		return "", false
	}
	return entry.tag, true
}

func (e *listETagState) store(scope, baseKey string, nextBoundary time.Time, tag string) {
	if e == nil || tag == "" {
		return
	}
	e.mu.Lock()
	if e.entries == nil {
		e.entries = make(map[string]listETagEntry, 2)
	}
	e.entries[scope] = listETagEntry{
		baseKey:      baseKey,
		nextBoundary: nextBoundary,
		tag:          tag,
	}
	e.mu.Unlock()
}

// listDayBucket fingerprints the owner's local calendar date, zone name, and UTC offset at now,
// so day rollovers, timezone switches, and DST transitions all invalidate cached due-group ETags.
func listDayBucket(now time.Time, loc *time.Location) string {
	if loc == nil {
		loc = time.UTC
	}
	localNow := now.In(loc)
	y, m, d := localNow.Date()
	_, offset := localNow.Zone()
	return fmt.Sprintf("%04d-%02d-%02d|%s|%d", y, int(m), d, loc.String(), offset)
}

func listBaseKey(scope, portRev string, writeRev uint64, dayBucket string) string {
	return scope + "|" + portRev + "|" + strconv.FormatUint(writeRev, 10) + "|" + dayBucket
}

func listRevisionETag(baseKey string, nextBoundary time.Time) string {
	h := sha256.New()
	_, _ = h.Write([]byte("pt1-rev\x00"))
	_, _ = h.Write([]byte(baseKey))
	_, _ = h.Write([]byte{0})
	if !nextBoundary.IsZero() {
		_, _ = h.Write([]byte(nextBoundary.UTC().Format(time.RFC3339Nano)))
	}
	return `W/"pt1-` + hex.EncodeToString(h.Sum(nil)[:16]) + `"`
}

func listBodyETag(scope, dayBucket string, raw []byte) string {
	h := sha256.New()
	_, _ = h.Write([]byte("pt1-body\x00"))
	_, _ = h.Write([]byte(scope))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(dayBucket))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(raw)
	return `W/"pt1-` + hex.EncodeToString(h.Sum(nil)[:16]) + `"`
}

func marshalJSON(out any) ([]byte, error) {
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

func writeNotModified(w http.ResponseWriter, tag string) {
	h := w.Header()
	h.Set("Cache-Control", "private, no-cache")
	h.Set("ETag", tag)
	w.WriteHeader(http.StatusNotModified)
}

func writeTaggedJSON(w http.ResponseWriter, r *http.Request, tag string, raw []byte) {
	h := w.Header()
	h.Set("Cache-Control", "private, no-cache")
	h.Set("Content-Type", "application/json; charset=utf-8")
	if tag != "" {
		h.Set("ETag", tag)
		if assistantwire.WeakETagMatches(r.Header.Values("If-None-Match"), tag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}
