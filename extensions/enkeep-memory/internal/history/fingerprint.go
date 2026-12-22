package history

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
)

// DayFingerprint is one row of history/dayfp/YYYY-MM.jsonl: the content fingerprint of one
// chat day at scan time. The log is append-only; the latest record for a (chat, day) is the
// previous known fingerprint. A new fingerprint is appended only when the day is first seen
// or its fingerprint changes, so the log doubles as a change history.
type DayFingerprint struct {
	Chat  string `json:"chat"`
	Day   string `json:"day"`
	Lines int    `json:"lines"`
	// Msgs is the raw kb.day message count (including empty-text messages such as images
	// or stickers), matching KBMeta.Messages for incremental early-stop delta accounting.
	Msgs        int    `json:"msgs,omitempty"`
	Fingerprint string `json:"fingerprint"`
	// Bytes is the total UTF-8 byte length of the canonical lines, used for the nightly
	// read-byte budget accounting.
	Bytes      int    `json:"bytes"`
	ComputedAt string `json:"computed_at,omitempty"`
}

// CanonicalDayLines normalizes kb.day messages into the stable ordered line list used for
// fingerprinting: CRLF/CR become LF, trailing spaces/tabs on every physical line are trimmed,
// and each message's outer whitespace is removed. Empty messages are dropped. The order is
// the KB's message order, so both tail appends and middle insertions change the hash.
func CanonicalDayLines(messages []KBMessage) []string {
	lines := make([]string, 0, len(messages))
	for _, m := range messages {
		text := strings.ReplaceAll(m.Text, "\r\n", "\n")
		text = strings.ReplaceAll(text, "\r", "\n")
		parts := strings.Split(text, "\n")
		for i := range parts {
			parts[i] = strings.TrimRight(parts[i], " \t")
		}
		text = strings.TrimSpace(strings.Join(parts, "\n"))
		if text != "" {
			lines = append(lines, text)
		}
	}
	return lines
}

// FingerprintDay builds the fingerprint record for a day from its canonical lines. The hash
// covers every canonical line followed by a newline (a length-free framing that still makes
// line-boundary edits visible).
func FingerprintDay(chat, day string, lines []string, now time.Time) DayFingerprint {
	h := sha256.New()
	nbytes := 0
	for _, line := range lines {
		_, _ = h.Write([]byte(line))
		_, _ = h.Write([]byte{'\n'})
		nbytes += len(line)
	}
	return DayFingerprint{
		Chat:        chat,
		Day:         day,
		Lines:       len(lines),
		Fingerprint: hex.EncodeToString(h.Sum(nil)),
		Bytes:       nbytes,
		ComputedAt:  now.UTC().Format(time.RFC3339Nano),
	}
}

// DayFPKey is the (chat, day) identity inside a monthly fingerprint log.
func DayFPKey(chat, day string) string { return chat + "\x00" + day }

// MonthDayFP is the in-memory latest-fingerprint index for one month log.
type MonthDayFP struct {
	log    *AppendOnlyLog
	latest map[string]DayFingerprint // DayFPKey(chat, day) -> latest record
}

// DayFPCache is a per-RunDiscover-run cache of monthly day-fingerprint logs: each month is
// read from disk at most once (streamed into a (chat,day) -> latest map), torn tails are
// repaired on first load, and appends update the index synchronously so later days
// in the same run see the just-written fingerprint. A new run builds a fresh cache and
// reloads the durable log, so cross-run state stays correct.
type DayFPCache struct {
	store   *Store
	months  map[string]*MonthDayFP
	repairs int
}

// NewDayFPCache creates an empty run-scoped cache.
func NewDayFPCache(store *Store) *DayFPCache {
	return &DayFPCache{store: store, months: map[string]*MonthDayFP{}}
}

// RepairCount returns how many monthly logs had a torn tail repaired during this run.
func (c *DayFPCache) RepairCount() int { return c.repairs }

// month loads (or returns cached) the month index.
func (c *DayFPCache) month(month string) (*MonthDayFP, error) {
	if m, ok := c.months[month]; ok {
		return m, nil
	}
	log, err := c.store.DayFPLog(month)
	if err != nil {
		return nil, err
	}
	repaired, err := log.RepairTornTail()
	if err != nil {
		return nil, err
	}
	if repaired {
		c.repairs++
	}
	m := &MonthDayFP{log: log, latest: map[string]DayFingerprint{}}
	if err := log.Stream(func(line []byte) error {
		var rec DayFingerprint
		if err := json.Unmarshal(line, &rec); err != nil {
			return err
		}
		m.latest[DayFPKey(rec.Chat, rec.Day)] = rec
		return nil
	}); err != nil {
		return nil, err
	}
	c.months[month] = m
	return m, nil
}

// Latest returns the latest fingerprint record for (chat, day) in its month log.
func (c *DayFPCache) Latest(chat, day string) (*DayFingerprint, bool, error) {
	m, err := c.month(day[:7])
	if err != nil {
		return nil, false, err
	}
	rec, ok := m.latest[DayFPKey(chat, day)]
	if !ok {
		return nil, false, nil
	}
	return &rec, true, nil
}

// Append persists a fingerprint record and updates the month index.
func (c *DayFPCache) Append(rec DayFingerprint) error {
	m, err := c.month(rec.Day[:7])
	if err != nil {
		return err
	}
	if err := m.log.AppendJSON(rec); err != nil {
		return err
	}
	m.latest[DayFPKey(rec.Chat, rec.Day)] = rec
	return nil
}
