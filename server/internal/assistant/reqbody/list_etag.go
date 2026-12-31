package reqbody

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ListETagCache holds per-scope weak revision ETags bounded by a local write counter and due-bucket expiry.
type ListETagCache struct {
	writes  atomic.Uint64
	mu      sync.Mutex
	entries map[string]listETagEntry
}

type listETagEntry struct {
	baseKey      string
	nextBoundary time.Time
	tag          string
}

// NewListETagCache returns an initialized ListETagCache.
func NewListETagCache() *ListETagCache {
	return &ListETagCache{entries: make(map[string]listETagEntry, 2)}
}

// BumpWrite advances the local write counter and drops cached ETags.
func (e *ListETagCache) BumpWrite() {
	if e == nil {
		return
	}
	e.writes.Add(1)
	e.mu.Lock()
	clear(e.entries)
	e.mu.Unlock()
}

// WriteRev returns the current write counter, or 0 for a nil cache.
func (e *ListETagCache) WriteRev() uint64 {
	if e == nil {
		return 0
	}
	return e.writes.Load()
}

// Match returns the cached weak ETag for scope when baseKey matches and now precedes nextBoundary.
func (e *ListETagCache) Match(scope, baseKey string, now time.Time) (string, bool) {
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

// Store records a weak ETag for scope keyed by baseKey and bounded by nextBoundary.
func (e *ListETagCache) Store(scope, baseKey string, nextBoundary time.Time, tag string) {
	if e == nil || tag == "" {
		return
	}
	e.mu.Lock()
	if e.entries == nil {
		e.entries = make(map[string]listETagEntry, 2)
	}
	e.entries[scope] = listETagEntry{baseKey: baseKey, nextBoundary: nextBoundary, tag: tag}
	e.mu.Unlock()
}

// DayBucket fingerprints the civil date, zone name, and UTC offset at now in loc (defaulting nil loc to UTC).
func DayBucket(now time.Time, loc *time.Location) string {
	if loc == nil {
		loc = time.UTC
	}
	localNow := now.In(loc)
	y, m, d := localNow.Date()
	_, offset := localNow.Zone()
	return fmt.Sprintf("%04d-%02d-%02d|%s|%d", y, int(m), d, loc.String(), offset)
}

// ListETagBaseKey joins scope, port revision, local write revision, and day bucket into one cache key.
func ListETagBaseKey(scope, portRev string, writeRev uint64, dayBucket string) string {
	return scope + "|" + portRev + "|" + strconv.FormatUint(writeRev, 10) + "|" + dayBucket
}

// RevisionWeakETag hashes a revision base key and optional boundary timestamp into a weak ETag.
func RevisionWeakETag(prefix, baseKey string, nextBoundary time.Time) string {
	h := sha256.New()
	_, _ = h.Write([]byte(prefix + "-rev\x00"))
	_, _ = h.Write([]byte(baseKey))
	_, _ = h.Write([]byte{0})
	if !nextBoundary.IsZero() {
		_, _ = h.Write([]byte(nextBoundary.UTC().Format(time.RFC3339Nano)))
	}
	return `W/"` + prefix + `-` + hex.EncodeToString(h.Sum(nil)[:16]) + `"`
}

// BodyWeakETag hashes scope, day bucket, and serialized body bytes into a weak ETag.
func BodyWeakETag(prefix, scope, dayBucket string, raw []byte) string {
	h := sha256.New()
	_, _ = h.Write([]byte(prefix + "-body\x00"))
	_, _ = h.Write([]byte(scope))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(dayBucket))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(raw)
	return `W/"` + prefix + `-` + hex.EncodeToString(h.Sum(nil)[:16]) + `"`
}

// MarshalJSONLine marshals out as a newline-terminated JSON payload.
func MarshalJSONLine(out any) ([]byte, error) {
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

// WriteNotModified writes a 304 response with private cache validation headers and tag.
func WriteNotModified(w http.ResponseWriter, tag string) {
	h := w.Header()
	h.Set("Cache-Control", "private, no-cache")
	h.Set("ETag", tag)
	w.WriteHeader(http.StatusNotModified)
}

// WriteTaggedJSON writes raw with private cache validation headers and short-circuits matching If-None-Match to 304.
func WriteTaggedJSON(w http.ResponseWriter, r *http.Request, tag string, raw []byte) {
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

// SingleExtensionHeader reports the trimmed value of the single X-Persona-Extension header across canonical and
// non-canonical keys, failing closed on duplicate, empty, comma-joined, whitespace, or control-character values.
func SingleExtensionHeader(r *http.Request) (value string, present, valid bool) {
	total := 0
	var raw string
	for k, vals := range r.Header {
		if !strings.EqualFold(k, assistantwire.ExtensionHeader) {
			continue
		}
		total += len(vals)
		if total > 1 {
			return "", true, false
		}
		if len(vals) == 1 {
			raw = vals[0]
		}
	}
	if total == 0 {
		return "", false, true
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", true, false
	}
	for _, ch := range trimmed {
		if ch <= 0x20 || ch == 0x7f || ch == ',' {
			return "", true, false
		}
	}
	return trimmed, true, true
}

// SourceScope derives an idempotency scope from the authenticated role and extension identity headers.
func SourceScope(r *http.Request) (string, bool) {
	role, present, valid := assistantwire.SingleRoleHeader(r)
	if !valid {
		return "", false
	}
	extension, extPresent, extValid := SingleExtensionHeader(r)
	if !extValid {
		return "", false
	}
	if !present || role == "full" {
		if extPresent {
			return "", false
		}
		return "owner", true
	}
	if role != "extension" || !extPresent || extension == "" {
		return "", false
	}
	return "extension:" + extension, true
}

// DecodeStrict decodes a single JSON value from r.Body bounded to limit bytes, rejecting unknown fields and trailing data.
func DecodeStrict(w http.ResponseWriter, r *http.Request, out any, limit int64, trailingErr error) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if err := dec.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		if err != nil {
			return err
		}
		return trailingErr
	}
	return nil
}

// ExpectedVersion parses an optional non-negative JSON integer, rejecting duplicate keys, null, negative zero, and non-integers.
type ExpectedVersion struct {
	value *int64
	seen  bool
}

// Value returns the parsed version pointer, or nil if absent.
func (v ExpectedVersion) Value() *int64 { return v.value }

// UnmarshalJSON rejects duplicate keys, explicit null, negative zero, and non-integer values.
func (v *ExpectedVersion) UnmarshalJSON(raw []byte) error {
	if v.seen {
		return ErrInvalidExpectedVersion
	}
	v.seen = true
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] < '0' || trimmed[0] > '9' {
		return ErrInvalidExpectedVersion
	}
	version, err := strconv.ParseInt(string(trimmed), 10, 64)
	if err != nil {
		return ErrInvalidExpectedVersion
	}
	v.value = &version
	return nil
}

// ErrInvalidExpectedVersion is returned by ExpectedVersion.UnmarshalJSON on malformed inputs.
var ErrInvalidExpectedVersion = errors.New("invalid expected_version")

// WriteDecodeStatus writes 413 for *http.MaxBytesError or 400 for other body decode errors.
func WriteDecodeStatus(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		status = http.StatusRequestEntityTooLarge
	}
	http.Error(w, http.StatusText(status), status)
}

// WriteJSONStatus writes out as JSON with status.
func WriteJSONStatus(w http.ResponseWriter, status int, out any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(out)
}
