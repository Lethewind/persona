package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Record digest scheduling/state store.
//
// This file is additive to the persona-rayneo plugin (package main). It owns
// only scheduling, consent epoch, content versions, change generations,
// claim/complete lifecycles, bounded capacity reclamation and bounded private
// persistence for record digests. It never calls a model, the host, the network
// or a device, and it never stores raw transcript text: Feed/FeedSnapshot hash
// each digestLine.Text immediately and only keep the SHA-256 fingerprint plus
// its At/End timestamps. The digest result itself (recordDigest) is stored
// because it is the output being produced.
//
// The shared digestLine/digestFact/recordDigest declarations belong to the
// model worker's files and are intentionally not repeated here. Digest text
// limits mirror the model worker's validation: title <=80 runes, each fact text
// <=2000 runes, <=64 facts per section, and 1..256 evidence IDs per fact.

const (
	recordStateMagic            = "rayneo-record-digest-state-v1"
	recordStateFileName         = "record-digest-state-v1.json"
	recordStateVersionDomain    = "rayneo/record-digest/version/v1"
	recordStateClaimDomain      = "rayneo/record-digest/claim/v1"
	recordStateMaxMillis        = 253402300799999
	recordStateMaxKeyBytes      = 256
	recordStateMaxLineIDBytes   = 256
	recordStateMaxLineTextBytes = 64 << 10
	recordStateMaxTitleRunes    = 80
	recordStateMaxFactRunes     = 2000
	recordStateMaxFacts         = 64
	recordStateMaxEvidence      = 256
)

var (
	errRecordStateInactive  = errors.New("record digest state: consent inactive")
	errRecordStateInvalid   = errors.New("record digest state: invalid input")
	errRecordStateCapacity  = errors.New("record digest state: capacity exceeded")
	errRecordStateStorage   = errors.New("record digest state: storage failure")
	errRecordStateCorrupt   = errors.New("record digest state: corrupt state")
	errRecordStateClaim     = errors.New("record digest state: claim does not match in-flight job")
	errRecordStateStale     = errors.New("record digest state: stale result")
	errRecordStateExpired   = errors.New("record digest state: claim lease expired")
	errRecordStateReclaimed = errors.New("record digest state: record was reclaimed")
)

type recordStateConfig struct {
	Quiet             time.Duration
	Provisional       time.Duration
	RetryDelay        time.Duration
	ClaimLease        time.Duration
	MaxAttempts       int
	MaxRecords        int
	MaxLinesPerRecord int
	MaxStateBytes     int
	MaxDigestBytes    int
	MaxTombstones     int
}

func defaultRecordStateConfig() recordStateConfig {
	return recordStateConfig{
		Quiet:             15 * time.Minute,
		Provisional:       60 * time.Minute,
		RetryDelay:        time.Minute,
		ClaimLease:        10 * time.Minute,
		MaxAttempts:       3,
		MaxRecords:        128,
		MaxLinesPerRecord: 4096,
		MaxStateBytes:     16 << 20,
		MaxDigestBytes:    64 << 10,
		MaxTombstones:     512,
	}
}

func normalizeRecordStateConfig(c recordStateConfig) (recordStateConfig, error) {
	d := defaultRecordStateConfig()
	if c.Quiet == 0 {
		c.Quiet = d.Quiet
	}
	if c.Provisional == 0 {
		c.Provisional = d.Provisional
	}
	if c.RetryDelay == 0 {
		c.RetryDelay = d.RetryDelay
	}
	if c.ClaimLease == 0 {
		c.ClaimLease = d.ClaimLease
	}
	if c.MaxAttempts == 0 {
		c.MaxAttempts = d.MaxAttempts
	}
	if c.MaxRecords == 0 {
		c.MaxRecords = d.MaxRecords
	}
	if c.MaxLinesPerRecord == 0 {
		c.MaxLinesPerRecord = d.MaxLinesPerRecord
	}
	if c.MaxStateBytes == 0 {
		c.MaxStateBytes = d.MaxStateBytes
	}
	if c.MaxDigestBytes == 0 {
		c.MaxDigestBytes = d.MaxDigestBytes
	}
	if c.MaxTombstones == 0 {
		c.MaxTombstones = d.MaxTombstones
	}
	if c.Quiet < time.Millisecond || c.Provisional < time.Millisecond || c.RetryDelay < time.Millisecond || c.ClaimLease < time.Millisecond {
		return recordStateConfig{}, fmt.Errorf("%w: durations must be at least 1ms", errRecordStateInvalid)
	}
	if c.MaxAttempts < 1 || c.MaxRecords < 1 || c.MaxLinesPerRecord < 1 || c.MaxStateBytes < 256 || c.MaxDigestBytes < 256 || c.MaxTombstones < 1 {
		return recordStateConfig{}, fmt.Errorf("%w: limits out of range", errRecordStateInvalid)
	}
	return c, nil
}

// recordStateFingerprint is the only per-line content material retained. The
// raw Text never leaves Feed/FeedSnapshot and is never persisted or returned.
type recordStateFingerprint struct {
	At, End  int64
	TextHash string
}

type recordStateRecord struct {
	key        string
	lines      map[string]recordStateFingerprint
	version    string
	generation int64
	changedAt  int64
	since      int64
	attempts   int
	retryAt    int64
	exhausted  bool
	digest     *recordDigest
	digestAt   int64
}

// recordStateTombstone remembers that a completed record was reclaimed. It
// carries no transcript or digest, only the key and last digested version, so
// re-feeding the identical complete snapshot is deduplicated instead of
// replaying model work. Other content for that key requires Reopen.
type recordStateTombstone struct {
	key         string
	version     string
	reclaimedAt int64
}

type recordStateInflight struct {
	token      string
	recordKey  string
	version    string
	generation int64
	epoch      int64
	attempt    int
	claimedAt  int64
}

type recordStateStore struct {
	mu            sync.Mutex
	dir           string
	path          string
	now           func() time.Time
	cfg           recordStateConfig
	epoch         int64
	lastEpoch     int64
	activatedAt   int64
	seq           int64
	generationSeq int64
	records       map[string]*recordStateRecord
	tombstones    map[string]recordStateTombstone
	inflight      *recordStateInflight
	retired       bool
}

// recordStateFeedResult describes what happened to one fed batch. Removed is
// the number of lines dropped by a complete-snapshot replacement; Deleted is
// true when an empty snapshot removed the whole record. Reclaimed is true when
// the batch matched a reclaimed tombstone (identical complete snapshot replay)
// without creating state.
type recordStateFeedResult struct {
	RecordKey     string
	Version       string
	Generation    int64
	Changed       bool
	Duplicate     bool
	Reclaimed     bool
	Removed       int
	Deleted       bool
	LineCount     int
	QuietAt       int64
	ProvisionalAt int64
}

// recordStateClaim identifies the single in-flight digest job. The caller
// fetches the lines for RecordKey from its own authoritative transcript store,
// verifies recordStateContentVersion matches Version, and calls Complete or
// Fail with this value before Deadline (ClaimedAt + ClaimLease).
type recordStateClaim struct {
	Token      string
	RecordKey  string
	Version    string
	Generation int64
	Epoch      int64
	Attempt    int
	ClaimedAt  int64
	LineCount  int
	Deadline   int64
}

// recordStateResult is one eligible, current-version digest.
type recordStateResult struct {
	RecordKey   string
	Version     string
	Epoch       int64
	Digest      recordDigest
	CompletedAt int64
}

type recordStateReclaimResult struct {
	Reclaimed  []string
	Skipped    []string
	Tombstones int
}

func recordStateHashText(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func recordStateIsHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func recordStateValidOpaque(s string, maxBytes int) bool {
	if s == "" || len(s) > maxBytes || !utf8.ValidString(s) {
		return false
	}
	if strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
		if unicode.Is(unicode.Cf, r) || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 {
			return false
		}
	}
	return true
}

// recordStateValidOutputText mirrors the model worker's output text check:
// trimmed non-empty, valid UTF-8, no control/Cf/Zl/Zp characters (newline is
// allowed for facts but not titles), bounded by rune count.
func recordStateValidOutputText(s string, maxRunes int, title bool) bool {
	if !utf8.ValidString(s) || strings.TrimSpace(s) == "" {
		return false
	}
	count := 0
	for _, r := range s {
		if r == '\n' {
			if title {
				return false
			}
			count++
			continue
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			return false
		}
		count++
	}
	return count <= maxRunes
}

// recordStateValidLineID mirrors the model worker's line ID validation.
func recordStateValidLineID(id string) bool {
	if id == "" || len(id) > recordStateMaxLineIDBytes || !utf8.ValidString(id) || strings.TrimSpace(id) != id {
		return false
	}
	for _, r := range id {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) || r == 0 {
			return false
		}
	}
	return true
}

// recordStateValidInputText mirrors the model worker's transcript line text
// validation: byte-bounded UTF-8, non-blank, newlines/tabs allowed, other
// control/Cf/Zl/Zp characters rejected.
func recordStateValidInputText(text string) bool {
	if len(text) > recordStateMaxLineTextBytes || !utf8.ValidString(text) || strings.TrimSpace(text) == "" {
		return false
	}
	for _, r := range text {
		if r == 0 {
			return false
		}
		if r == '\n' || r == '\r' || r == '\t' {
			continue
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			return false
		}
	}
	return true
}

func recordStateLineFingerprint(l digestLine) (recordStateFingerprint, error) {
	if !recordStateValidLineID(l.ID) {
		return recordStateFingerprint{}, fmt.Errorf("%w: line id", errRecordStateInvalid)
	}
	if !recordStateValidInputText(l.Text) {
		return recordStateFingerprint{}, fmt.Errorf("%w: line text", errRecordStateInvalid)
	}
	if l.At <= 0 || l.End < l.At || l.End > recordStateMaxMillis {
		return recordStateFingerprint{}, fmt.Errorf("%w: line timestamps", errRecordStateInvalid)
	}
	return recordStateFingerprint{At: l.At, End: l.End, TextHash: recordStateHashText(l.Text)}, nil
}

func recordStateBatchFingerprints(lines []digestLine) (map[string]recordStateFingerprint, error) {
	out := make(map[string]recordStateFingerprint, len(lines))
	for _, l := range lines {
		fp, err := recordStateLineFingerprint(l)
		if err != nil {
			return nil, err
		}
		if old, ok := out[l.ID]; ok {
			if old != fp {
				return nil, fmt.Errorf("%w: conflicting duplicate line id", errRecordStateInvalid)
			}
			continue
		}
		out[l.ID] = fp
	}
	return out, nil
}

func recordStateVersionOf(recordKey string, lines map[string]recordStateFingerprint) string {
	ids := make([]string, 0, len(lines))
	for id := range lines {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	h := sha256.New()
	var n [8]byte
	writeField := func(s string) {
		binary.BigEndian.PutUint64(n[:], uint64(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	writeInt := func(v int64) {
		binary.BigEndian.PutUint64(n[:], uint64(v))
		h.Write(n[:])
	}
	writeField(recordStateVersionDomain)
	writeField(recordKey)
	for _, id := range ids {
		fp := lines[id]
		writeField(id)
		writeInt(fp.At)
		writeInt(fp.End)
		writeField(fp.TextHash)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// recordStateContentVersion computes the deterministic content version for a
// complete []digestLine snapshot of recordKey. Integrators use it to confirm
// the snapshot they are about to send to the model matches claim.Version.
// Identical duplicate IDs are allowed; conflicting duplicates are rejected.
func recordStateContentVersion(recordKey string, lines []digestLine) (string, error) {
	if !recordStateValidOpaque(recordKey, recordStateMaxKeyBytes) {
		return "", fmt.Errorf("%w: record key", errRecordStateInvalid)
	}
	if len(lines) == 0 {
		return "", fmt.Errorf("%w: empty line set", errRecordStateInvalid)
	}
	batch, err := recordStateBatchFingerprints(lines)
	if err != nil {
		return "", err
	}
	return recordStateVersionOf(recordKey, batch), nil
}

func recordStateCloneFact(f digestFact) digestFact {
	out := digestFact{Text: f.Text}
	if f.Evidence != nil {
		out.Evidence = slices.Clone(f.Evidence)
	}
	return out
}

func recordStateCloneDigest(d *recordDigest) *recordDigest {
	if d == nil {
		return nil
	}
	out := &recordDigest{Title: d.Title, Summary: recordStateCloneFact(d.Summary)}
	if d.Chapters != nil {
		out.Chapters = make([]recordChapter, len(d.Chapters))
		for i, chapter := range d.Chapters {
			out.Chapters[i] = recordChapter{Title: chapter.Title, StartID: chapter.StartID, EndID: chapter.EndID, Summary: chapter.Summary, Evidence: slices.Clone(chapter.Evidence)}
		}
	}
	if d.Topics != nil {
		out.Topics = make([]digestFact, len(d.Topics))
		for i := range d.Topics {
			out.Topics[i] = recordStateCloneFact(d.Topics[i])
		}
	}
	if d.Decisions != nil {
		out.Decisions = make([]digestFact, len(d.Decisions))
		for i := range d.Decisions {
			out.Decisions[i] = recordStateCloneFact(d.Decisions[i])
		}
	}
	if d.Followups != nil {
		out.Followups = make([]digestFact, len(d.Followups))
		for i := range d.Followups {
			out.Followups[i] = recordStateCloneFact(d.Followups[i])
		}
	}
	return out
}

func recordStateValidateDigest(d recordDigest, lines map[string]recordStateFingerprint, maxBytes int) error {
	if !recordStateValidOutputText(d.Title, recordStateMaxTitleRunes, true) {
		return fmt.Errorf("%w: digest title", errRecordStateInvalid)
	}
	checkFact := func(f digestFact, label string) error {
		if !recordStateValidOutputText(f.Text, recordStateMaxFactRunes, false) {
			return fmt.Errorf("%w: digest %s text", errRecordStateInvalid, label)
		}
		if len(f.Evidence) == 0 || len(f.Evidence) > recordStateMaxEvidence {
			return fmt.Errorf("%w: digest %s evidence count", errRecordStateInvalid, label)
		}
		for _, id := range f.Evidence {
			if !recordStateValidLineID(id) {
				return fmt.Errorf("%w: digest %s evidence id", errRecordStateInvalid, label)
			}
			if _, ok := lines[id]; !ok {
				return fmt.Errorf("%w: digest %s evidence is not a line of this version", errRecordStateInvalid, label)
			}
		}
		return nil
	}
	if err := checkFact(d.Summary, "summary"); err != nil {
		return err
	}
	checkList := func(facts []digestFact, label string) error {
		if len(facts) > recordStateMaxFacts {
			return fmt.Errorf("%w: digest %s count", errRecordStateInvalid, label)
		}
		for i := range facts {
			if err := checkFact(facts[i], label); err != nil {
				return err
			}
		}
		return nil
	}
	if err := checkList(d.Topics, "topics"); err != nil {
		return err
	}
	if err := checkList(d.Decisions, "decisions"); err != nil {
		return err
	}
	if err := checkList(d.Followups, "followups"); err != nil {
		return err
	}
	if len(d.Chapters) > recordModelV2MaxChapters {
		return fmt.Errorf("%w: digest chapters count", errRecordStateInvalid)
	}
	if len(d.Chapters) > 0 {
		ordered := make([]digestLine, 0, len(lines))
		for id, fp := range lines {
			ordered = append(ordered, digestLine{ID: id, At: fp.At, End: fp.End, Text: "占位"})
		}
		slices.SortFunc(ordered, func(a, b digestLine) int {
			if a.At < b.At {
				return -1
			}
			if a.At > b.At {
				return 1
			}
			return strings.Compare(a.ID, b.ID)
		})
		idx := make(map[string]bool, len(ordered))
		for _, line := range ordered {
			idx[line.ID] = true
		}
		next := 0
		for _, chapter := range d.Chapters {
			if !recordStateValidOutputText(chapter.Title, recordModelV2MaxChapterTitle, true) || !recordStateValidOutputText(chapter.Summary, recordModelV2MaxChapterSummary, false) || len(chapter.Evidence) == 0 || !idx[chapter.StartID] || !idx[chapter.EndID] {
				return fmt.Errorf("%w: digest chapter fields", errRecordStateInvalid)
			}
			start, end := -1, -1
			for i, line := range ordered {
				if line.ID == chapter.StartID {
					start = i
				}
				if line.ID == chapter.EndID {
					end = i
				}
			}
			if start != next || end < start {
				return fmt.Errorf("%w: digest chapter coverage", errRecordStateInvalid)
			}
			seen := map[string]bool{}
			last := -1
			for _, id := range chapter.Evidence {
				if !idx[id] || seen[id] {
					return fmt.Errorf("%w: digest chapter evidence", errRecordStateInvalid)
				}
				pos := -1
				for i, line := range ordered {
					if line.ID == id {
						pos = i
						break
					}
				}
				if pos < start || pos > end || pos <= last {
					return fmt.Errorf("%w: digest chapter evidence range", errRecordStateInvalid)
				}
				seen[id] = true
				last = pos
			}
			next = end + 1
		}
		if next != len(ordered) {
			return fmt.Errorf("%w: digest chapter incomplete", errRecordStateInvalid)
		}
	}
	raw, err := json.Marshal(d)
	if err != nil || len(raw) > maxBytes {
		return fmt.Errorf("%w: digest size", errRecordStateInvalid)
	}
	return nil
}

func recordStateCloneRecord(rec *recordStateRecord) *recordStateRecord {
	if rec == nil {
		return nil
	}
	out := *rec
	out.lines = make(map[string]recordStateFingerprint, len(rec.lines))
	for id, fp := range rec.lines {
		out.lines[id] = fp
	}
	out.digest = recordStateCloneDigest(rec.digest)
	return &out
}

func (s *recordStateStore) nowMillis() (int64, error) {
	t := s.now()
	if t.IsZero() {
		return 0, fmt.Errorf("%w: clock returned zero time", errRecordStateInvalid)
	}
	ms := t.UnixMilli()
	if ms <= 0 || ms > recordStateMaxMillis {
		return 0, fmt.Errorf("%w: clock out of range", errRecordStateInvalid)
	}
	return ms, nil
}

func (s *recordStateStore) scheduleLocked(rec *recordStateRecord) (int64, int64) {
	if rec == nil || len(rec.lines) == 0 || rec.digest != nil || rec.exhausted {
		return 0, 0
	}
	return rec.changedAt + s.cfg.Quiet.Milliseconds(), rec.since + s.cfg.Provisional.Milliseconds()
}

func (s *recordStateStore) eligibleLocked(rec *recordStateRecord, now int64) bool {
	if rec == nil || len(rec.lines) == 0 || rec.digest != nil || rec.exhausted {
		return false
	}
	if rec.retryAt > now {
		return false
	}
	quietAt := rec.changedAt + s.cfg.Quiet.Milliseconds()
	provisionalAt := rec.since + s.cfg.Provisional.Milliseconds()
	return now >= quietAt || now >= provisionalAt
}

func recordStateBackoffMillis(cfg recordStateConfig, attempt int) int64 {
	if attempt < 1 {
		attempt = 1
	}
	d := cfg.RetryDelay
	for i := 1; i < attempt; i++ {
		if d >= 30*time.Minute {
			d = time.Hour
			break
		}
		d *= 2
	}
	if d > time.Hour {
		d = time.Hour
	}
	return d.Milliseconds()
}

// nextGenerationLocked allocates a store-wide monotonic content generation.
// A record deleted and recreated under the same key (after Reopen or tombstone
// eviction) therefore always gets a generation greater than any still-in-flight
// claim from its previous incarnation, even if the content version is identical.
func (s *recordStateStore) nextGenerationLocked() (int64, error) {
	if s.generationSeq >= math.MaxInt64 {
		return 0, fmt.Errorf("%w: generation sequence exhausted", errRecordStateCapacity)
	}
	s.generationSeq++
	return s.generationSeq, nil
}

func recordStateClaimToken(epoch, seq, generation int64, recordKey, version string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%d\x00%d\x00%d\x00", recordStateClaimDomain, epoch, seq, generation)
	h.Write([]byte(recordKey))
	h.Write([]byte{0})
	h.Write([]byte(version))
	return hex.EncodeToString(h.Sum(nil))
}

func recordStateClaimMatches(inf *recordStateInflight, claim recordStateClaim, epoch int64) bool {
	return inf != nil && claim.Token != "" && claim.Token == inf.token &&
		claim.RecordKey == inf.recordKey && claim.Version == inf.version &&
		claim.Generation == inf.generation && claim.Epoch == inf.epoch && inf.epoch == epoch
}

// Retire makes this in-memory store permanently read-only. Every mutating
// method and eligibility read fails closed afterwards, so a worker holding an
// old pointer cannot overwrite a replacement state or revive a revoked epoch.
func (s *recordStateStore) Retire() {
	s.mu.Lock()
	s.retired = true
	s.mu.Unlock()
}

// Active reports whether consent has activated the store.
func (s *recordStateStore) Active() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.retired && s.epoch != 0
}

// CurrentEpoch returns the persisted consent epoch (0 while inactive).
func (s *recordStateStore) CurrentEpoch() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retired {
		return 0
	}
	return s.epoch
}

// ConsentSince returns the activation wall-clock time in Unix ms for the
// current consent epoch (0 while inactive). Integrators use it with their own
// local observation/commit watermark to filter pre-consent content: never feed
// the snapshot that already existed at activation.
func (s *recordStateStore) ConsentSince() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retired {
		return 0
	}
	return s.activatedAt
}

// Activate starts a new consent epoch. It never scans or backfills existing
// records: only lines fed after activation can enter the store. Activating an
// already-active store is a no-op. Records and tombstones from any prior epoch
// are cleared.
func (s *recordStateStore) Activate() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retired {
		return fmt.Errorf("%w: store retired", errRecordStateInactive)
	}
	if s.epoch != 0 {
		return nil
	}
	now, err := s.nowMillis()
	if err != nil {
		return err
	}
	oldEpoch, oldLast, oldAt, oldSeq := s.epoch, s.lastEpoch, s.activatedAt, s.seq
	oldRecords, oldTombstones, oldInflight := s.records, s.tombstones, s.inflight
	next := s.lastEpoch + 1
	if next <= 0 {
		next = 1
	}
	s.epoch = next
	s.lastEpoch = next
	s.activatedAt = now
	s.seq = 0
	s.records = map[string]*recordStateRecord{}
	s.tombstones = map[string]recordStateTombstone{}
	s.inflight = nil
	if err := s.persistLocked(); err != nil {
		s.epoch, s.lastEpoch, s.activatedAt, s.seq = oldEpoch, oldLast, oldAt, oldSeq
		s.records, s.tombstones, s.inflight = oldRecords, oldTombstones, oldInflight
		return err
	}
	return nil
}

// Revoke ends consent and resets the epoch. All scheduling/digest/tombstone
// state is atomically replaced on disk by an empty inactive state, so a restart
// cannot resurrect old digests, claims or replay markers. The next Activate
// gets a fresh epoch.
func (s *recordStateStore) Revoke() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retired {
		return fmt.Errorf("%w: store retired", errRecordStateInactive)
	}
	if s.epoch == 0 && len(s.records) == 0 && len(s.tombstones) == 0 && s.inflight == nil && s.seq == 0 {
		return nil
	}
	oldEpoch, oldAt, oldSeq := s.epoch, s.activatedAt, s.seq
	oldRecords, oldTombstones, oldInflight := s.records, s.tombstones, s.inflight
	s.epoch = 0
	s.activatedAt = 0
	s.seq = 0
	s.records = map[string]*recordStateRecord{}
	s.tombstones = map[string]recordStateTombstone{}
	s.inflight = nil
	if err := s.persistLocked(); err != nil {
		s.epoch, s.activatedAt, s.seq = oldEpoch, oldAt, oldSeq
		s.records, s.tombstones, s.inflight = oldRecords, oldTombstones, oldInflight
		return err
	}
	return nil
}

// Feed upserts one incremental batch of digestLine values into a local record.
// Lines are matched by opaque ID: identical re-feeds are deduplicated without
// touching timers, changed text/timestamps count as edits, and new IDs
// (including late-arriving old conversations) count as additions. Use
// FeedSnapshot instead when the batch is the complete authoritative line set so
// omitted lines are removed. Feed requires active consent. Only the SHA-256 of
// Text is retained.
func (s *recordStateStore) Feed(recordKey string, lines []digestLine) (recordStateFeedResult, error) {
	return s.feed(recordKey, lines, false)
}

// FeedSnapshot replaces the record's line set with the complete snapshot.
// Lines missing from the snapshot are removed (Removed), thus changing the
// content version and immediately making any old digest ineligible. An empty
// snapshot removes the whole record (Deleted) and leaves a replay tombstone.
// Identical snapshots are deduplicated. Requires active consent.
func (s *recordStateStore) FeedSnapshot(recordKey string, lines []digestLine) (recordStateFeedResult, error) {
	return s.feed(recordKey, lines, true)
}

func (s *recordStateStore) feed(recordKey string, lines []digestLine, snapshot bool) (recordStateFeedResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retired {
		return recordStateFeedResult{}, fmt.Errorf("%w: store retired", errRecordStateInactive)
	}
	now, err := s.nowMillis()
	if err != nil {
		return recordStateFeedResult{}, err
	}
	if !recordStateValidOpaque(recordKey, recordStateMaxKeyBytes) {
		return recordStateFeedResult{}, fmt.Errorf("%w: record key", errRecordStateInvalid)
	}
	if s.epoch == 0 {
		return recordStateFeedResult{}, fmt.Errorf("%w: feed requires active consent", errRecordStateInactive)
	}
	oldRec := s.records[recordKey]
	tomb, hasTomb := s.tombstones[recordKey]
	if len(lines) == 0 {
		if !snapshot {
			res := recordStateFeedResult{RecordKey: recordKey, Duplicate: true}
			if oldRec != nil {
				res.Version = oldRec.version
				res.Generation = oldRec.generation
				res.LineCount = len(oldRec.lines)
				res.QuietAt, res.ProvisionalAt = s.scheduleLocked(oldRec)
			} else if hasTomb {
				res.Version = tomb.version
				res.Reclaimed = true
			}
			return res, nil
		}
		if oldRec == nil {
			res := recordStateFeedResult{RecordKey: recordKey, Duplicate: true, LineCount: 0}
			if hasTomb {
				res.Version = tomb.version
				res.Reclaimed = true
			}
			return res, nil
		}
		oldRecords := maps.Clone(s.records)
		oldTombs := maps.Clone(s.tombstones)
		removed := len(oldRec.lines)
		delete(s.records, recordKey)
		s.addTombstoneLocked(recordKey, oldRec.version, now)
		if err := s.persistLocked(); err != nil {
			s.records = oldRecords
			s.tombstones = oldTombs
			return recordStateFeedResult{}, err
		}
		return recordStateFeedResult{RecordKey: recordKey, Changed: true, Removed: removed, Deleted: true, LineCount: 0}, nil
	}
	batch, err := recordStateBatchFingerprints(lines)
	if err != nil {
		return recordStateFeedResult{}, err
	}
	if oldRec == nil && hasTomb {
		if recordStateVersionOf(recordKey, batch) == tomb.version {
			return recordStateFeedResult{RecordKey: recordKey, Version: tomb.version, Duplicate: true, Reclaimed: true, LineCount: len(batch)}, nil
		}
		return recordStateFeedResult{}, fmt.Errorf("%w: call Reopen before feeding changed content", errRecordStateReclaimed)
	}
	merged := make(map[string]recordStateFingerprint, len(batch))
	changed := false
	removed := 0
	if snapshot {
		merged = batch
		if oldRec == nil {
			changed = true
		} else {
			if len(merged) != len(oldRec.lines) {
				changed = true
			} else {
				for id, fp := range merged {
					if old, ok := oldRec.lines[id]; !ok || old != fp {
						changed = true
						break
					}
				}
			}
			if changed {
				for id := range oldRec.lines {
					if _, ok := merged[id]; !ok {
						removed++
					}
				}
			}
		}
		if len(merged) > s.cfg.MaxLinesPerRecord {
			return recordStateFeedResult{}, fmt.Errorf("%w: record line limit", errRecordStateCapacity)
		}
	} else {
		if oldRec != nil {
			for id, fp := range oldRec.lines {
				merged[id] = fp
			}
		}
		for id, fp := range batch {
			if old, ok := merged[id]; ok {
				if old != fp {
					merged[id] = fp
					changed = true
				}
				continue
			}
			if len(merged) >= s.cfg.MaxLinesPerRecord {
				return recordStateFeedResult{}, fmt.Errorf("%w: record line limit", errRecordStateCapacity)
			}
			merged[id] = fp
			changed = true
		}
	}
	if !changed {
		res := recordStateFeedResult{RecordKey: recordKey, Duplicate: true}
		if oldRec != nil {
			res.Version = oldRec.version
			res.Generation = oldRec.generation
			res.LineCount = len(oldRec.lines)
			res.QuietAt, res.ProvisionalAt = s.scheduleLocked(oldRec)
		}
		return res, nil
	}
	newVersion := recordStateVersionOf(recordKey, merged)
	oldRecords := maps.Clone(s.records)
	oldTombs := maps.Clone(s.tombstones)
	oldGenSeq := s.generationSeq
	rollback := func() {
		s.records = oldRecords
		s.tombstones = oldTombs
		s.generationSeq = oldGenSeq
	}
	exclude := map[string]bool{recordKey: true}
	if s.inflight != nil {
		exclude[s.inflight.recordKey] = true
	}
	if oldRec == nil && len(s.records) >= s.cfg.MaxRecords {
		for len(s.records) >= s.cfg.MaxRecords {
			if _, ok := s.reclaimOneLocked(now, exclude); !ok {
				rollback()
				return recordStateFeedResult{}, fmt.Errorf("%w: record limit", errRecordStateCapacity)
			}
		}
	}
	gen, err := s.nextGenerationLocked()
	if err != nil {
		rollback()
		return recordStateFeedResult{}, err
	}
	var newRec *recordStateRecord
	if oldRec == nil {
		newRec = &recordStateRecord{
			key:        recordKey,
			lines:      merged,
			version:    newVersion,
			generation: gen,
			changedAt:  now,
			since:      now,
		}
	} else {
		since := now
		if oldRec.digest == nil && !oldRec.exhausted && oldRec.since > 0 && oldRec.since <= now {
			since = oldRec.since
		}
		newRec = &recordStateRecord{
			key:        recordKey,
			lines:      merged,
			version:    newVersion,
			generation: gen,
			changedAt:  now,
			since:      since,
		}
	}
	s.records[recordKey] = newRec
	for {
		raw, e := s.encodeLocked()
		if e != nil {
			if errors.Is(e, errRecordStateCapacity) {
				if _, ok := s.reclaimOneLocked(now, exclude); ok {
					continue
				}
			}
			rollback()
			return recordStateFeedResult{}, e
		}
		if e := recordStateWritePrivate(s.dir, s.path, raw); e != nil {
			rollback()
			return recordStateFeedResult{}, e
		}
		break
	}
	quietAt, provisionalAt := s.scheduleLocked(newRec)
	return recordStateFeedResult{
		RecordKey:     recordKey,
		Version:       newVersion,
		Generation:    newRec.generation,
		Changed:       true,
		Duplicate:     false,
		Removed:       removed,
		LineCount:     len(merged),
		QuietAt:       quietAt,
		ProvisionalAt: provisionalAt,
	}, nil
}

func (s *recordStateStore) addTombstoneLocked(key, version string, now int64) {
	if t, ok := s.tombstones[key]; ok {
		t.version = version
		t.reclaimedAt = now
		s.tombstones[key] = t
		return
	}
	if len(s.tombstones) >= s.cfg.MaxTombstones {
		var oldestKey string
		var oldestAt int64
		first := true
		for k, t := range s.tombstones {
			if first || t.reclaimedAt < oldestAt || t.reclaimedAt == oldestAt && k < oldestKey {
				oldestKey, oldestAt, first = k, t.reclaimedAt, false
			}
		}
		delete(s.tombstones, oldestKey)
	}
	s.tombstones[key] = recordStateTombstone{key: key, version: version, reclaimedAt: now}
}

// reclaimOneLocked evicts one completed record (oldest completion first; never
// an unfinished/pending/in-flight record or an excluded key) into a tombstone.
func (s *recordStateStore) reclaimOneLocked(now int64, exclude map[string]bool) (string, bool) {
	var bestKey string
	var best *recordStateRecord
	for key, rec := range s.records {
		if exclude[key] || rec == nil || rec.digest == nil {
			continue
		}
		if s.inflight != nil && s.inflight.recordKey == key {
			continue
		}
		if best == nil || rec.digestAt < best.digestAt || rec.digestAt == best.digestAt && key < bestKey {
			bestKey, best = key, rec
		}
	}
	if best == nil {
		return "", false
	}
	delete(s.records, bestKey)
	s.addTombstoneLocked(bestKey, best.version, now)
	return bestKey, true
}

// Reclaim explicitly reclaims the listed completed records into bounded
// tombstones. Pending, retrying, exhausted or in-flight records are skipped and
// never evicted. Reclaimed records disappear from EligibleResults and their
// identical complete snapshot re-feed is deduplicated; changed content for a
// reclaimed key is refused until Reopen. Capacity pressure in Feed also
// reclaims completed records automatically.
func (s *recordStateStore) Reclaim(recordKeys []string) (recordStateReclaimResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retired {
		return recordStateReclaimResult{}, fmt.Errorf("%w: store retired", errRecordStateInactive)
	}
	now, err := s.nowMillis()
	if err != nil {
		return recordStateReclaimResult{}, err
	}
	if s.epoch == 0 {
		return recordStateReclaimResult{}, fmt.Errorf("%w: reclaim requires active consent", errRecordStateInactive)
	}
	keys := make([]string, 0, len(recordKeys))
	seen := map[string]bool{}
	for _, key := range recordKeys {
		if !recordStateValidOpaque(key, recordStateMaxKeyBytes) {
			return recordStateReclaimResult{}, fmt.Errorf("%w: record key", errRecordStateInvalid)
		}
		if !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	var res recordStateReclaimResult
	oldRecords := maps.Clone(s.records)
	oldTombs := maps.Clone(s.tombstones)
	for _, key := range keys {
		rec := s.records[key]
		if rec == nil || rec.digest == nil || s.inflight != nil && s.inflight.recordKey == key {
			res.Skipped = append(res.Skipped, key)
			continue
		}
		delete(s.records, key)
		s.addTombstoneLocked(key, rec.version, now)
		res.Reclaimed = append(res.Reclaimed, key)
	}
	if len(res.Reclaimed) == 0 {
		res.Tombstones = len(s.tombstones)
		return res, nil
	}
	if err := s.persistLocked(); err != nil {
		s.records = oldRecords
		s.tombstones = oldTombs
		return recordStateReclaimResult{}, err
	}
	res.Tombstones = len(s.tombstones)
	return res, nil
}

// Reopen removes a reclaim tombstone for recordKey so genuinely new content can
// be fed for that key. It is idempotent and requires active consent.
func (s *recordStateStore) Reopen(recordKey string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retired {
		return fmt.Errorf("%w: store retired", errRecordStateInactive)
	}
	if !recordStateValidOpaque(recordKey, recordStateMaxKeyBytes) {
		return fmt.Errorf("%w: record key", errRecordStateInvalid)
	}
	if s.epoch == 0 {
		return fmt.Errorf("%w: reopen requires active consent", errRecordStateInactive)
	}
	if _, ok := s.tombstones[recordKey]; !ok {
		return nil
	}
	oldTombs := maps.Clone(s.tombstones)
	delete(s.tombstones, recordKey)
	if err := s.persistLocked(); err != nil {
		s.tombstones = oldTombs
		return err
	}
	return nil
}

// Claim grants at most one in-flight digest job. A record is eligible after
// Quiet (15m) since its last content change or Provisional (60m) since its
// current un-digested growth cycle began, with retry backoff and retry limits
// applied. While a claim is in flight (or its lease has not elapsed), no other
// claim is granted. An expired lease is released as a failed attempt. When
// several records are eligible, the earliest due time then lexicographic key
// wins.
func (s *recordStateStore) Claim() (recordStateClaim, bool, error) {
	return s.claimAllowed(nil)
}

// Filter before reserving a lease. An excluded session must neither consume
// a retry nor block another due session in the same poll.
func (s *recordStateStore) claimAllowed(allowed map[string]bool) (recordStateClaim, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retired {
		return recordStateClaim{}, false, fmt.Errorf("%w: store retired", errRecordStateInactive)
	}
	now, err := s.nowMillis()
	if err != nil {
		return recordStateClaim{}, false, err
	}
	if s.epoch == 0 {
		return recordStateClaim{}, false, nil
	}
	oldInflight := s.inflight
	oldSeq := s.seq
	rolled := map[string]*recordStateRecord{}
	had := map[string]bool{}
	capture := func(key string) {
		if _, done := had[key]; done {
			return
		}
		rec, ok := s.records[key]
		had[key] = ok
		if ok {
			rolled[key] = rec
		}
	}
	reapedChanged := false
	if s.inflight != nil && now-s.inflight.claimedAt >= s.cfg.ClaimLease.Milliseconds() {
		inf := s.inflight
		capture(inf.recordKey)
		s.inflight = nil
		reapedChanged = true
		rec := s.records[inf.recordKey]
		if rec != nil && rec.generation == inf.generation && rec.version == inf.version && rec.digest == nil && !rec.exhausted {
			clone := recordStateCloneRecord(rec)
			if clone.attempts >= s.cfg.MaxAttempts {
				clone.exhausted = true
				clone.retryAt = 0
			} else {
				clone.retryAt = now + recordStateBackoffMillis(s.cfg, clone.attempts)
			}
			s.records[inf.recordKey] = clone
		}
	}
	rollback := func() {
		s.inflight = oldInflight
		s.seq = oldSeq
		for key, ok := range had {
			if ok {
				s.records[key] = rolled[key]
			} else {
				delete(s.records, key)
			}
		}
	}
	if s.inflight != nil {
		return recordStateClaim{}, false, nil
	}
	var bestKey string
	var bestRec *recordStateRecord
	var bestDue int64
	for key, rec := range s.records {
		if (allowed != nil && !allowed[key]) || !s.eligibleLocked(rec, now) {
			continue
		}
		quietAt := rec.changedAt + s.cfg.Quiet.Milliseconds()
		provisionalAt := rec.since + s.cfg.Provisional.Milliseconds()
		due := min(quietAt, provisionalAt)
		if bestRec == nil || due < bestDue || due == bestDue && key < bestKey {
			bestKey, bestRec, bestDue = key, rec, due
		}
	}
	if bestRec == nil {
		if !reapedChanged {
			return recordStateClaim{}, false, nil
		}
		if err := s.persistLocked(); err != nil {
			rollback()
			return recordStateClaim{}, false, err
		}
		return recordStateClaim{}, false, nil
	}
	capture(bestKey)
	clone := recordStateCloneRecord(bestRec)
	clone.attempts++
	clone.retryAt = 0
	s.records[bestKey] = clone
	s.seq++
	token := recordStateClaimToken(s.epoch, s.seq, clone.generation, bestKey, clone.version)
	s.inflight = &recordStateInflight{
		token:      token,
		recordKey:  bestKey,
		version:    clone.version,
		generation: clone.generation,
		epoch:      s.epoch,
		attempt:    clone.attempts,
		claimedAt:  now,
	}
	if err := s.persistLocked(); err != nil {
		rollback()
		return recordStateClaim{}, false, err
	}
	return recordStateClaim{
		Token:      token,
		RecordKey:  bestKey,
		Version:    clone.version,
		Generation: clone.generation,
		Epoch:      s.epoch,
		Attempt:    clone.attempts,
		ClaimedAt:  now,
		LineCount:  len(clone.lines),
		Deadline:   now + s.cfg.ClaimLease.Milliseconds(),
	}, true, nil
}

// Complete accepts a digest only when the claim is the current in-flight job,
// the record's content generation and version still match, and the claim lease
// has not expired. A stale claim (content edited or generation changed, even if
// the content version cycled back to the same hash) is released and rejected
// with errRecordStateStale. An expired lease is rejected with
// errRecordStateExpired (joined with errRecordStateStale), releases the slot,
// counts the claim as a failed attempt and schedules a bounded retry. An
// invalid digest is rejected without consuming the claim. A successful digest
// clears attempts/backoff and becomes eligible for EligibleResults atomically.
func (s *recordStateStore) Complete(claim recordStateClaim, digest recordDigest) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retired {
		return errors.Join(errRecordStateStale, errRecordStateInactive)
	}
	now, err := s.nowMillis()
	if err != nil {
		return err
	}
	if s.epoch == 0 {
		return errors.Join(errRecordStateStale, errRecordStateInactive)
	}
	inf := s.inflight
	if !recordStateClaimMatches(inf, claim, s.epoch) {
		return errRecordStateClaim
	}
	rec := s.records[inf.recordKey]
	if rec == nil || rec.generation != inf.generation || rec.version != inf.version || rec.digest != nil {
		oldInflight := s.inflight
		s.inflight = nil
		if err := s.persistLocked(); err != nil {
			s.inflight = oldInflight
			return err
		}
		return fmt.Errorf("%w: content generation or version changed", errRecordStateStale)
	}
	if now-inf.claimedAt >= s.cfg.ClaimLease.Milliseconds() {
		oldInflight := s.inflight
		oldRec := rec
		clone := recordStateCloneRecord(rec)
		if clone.attempts >= s.cfg.MaxAttempts {
			clone.exhausted = true
			clone.retryAt = 0
		} else {
			clone.retryAt = now + recordStateBackoffMillis(s.cfg, clone.attempts)
		}
		s.records[inf.recordKey] = clone
		s.inflight = nil
		if err := s.persistLocked(); err != nil {
			s.records[inf.recordKey] = oldRec
			s.inflight = oldInflight
			return err
		}
		return errors.Join(errRecordStateExpired, errRecordStateStale)
	}
	if err := recordStateValidateDigest(digest, rec.lines, s.cfg.MaxDigestBytes); err != nil {
		return err
	}
	oldInflight := s.inflight
	oldRec := rec
	clone := recordStateCloneRecord(rec)
	clone.digest = recordStateCloneDigest(&digest)
	clone.digestAt = now
	clone.attempts = 0
	clone.retryAt = 0
	clone.exhausted = false
	s.records[inf.recordKey] = clone
	s.inflight = nil
	if err := s.persistLocked(); err != nil {
		s.records[inf.recordKey] = oldRec
		s.inflight = oldInflight
		return err
	}
	return nil
}

// Fail settles the current claim as failed. If the content generation/version
// changed while in flight, the stale claim is simply released (no penalty
// against the replacement version). Otherwise attempt counts are already
// bounded: when MaxAttempts is reached the version is marked exhausted until
// content changes or the epoch resets; below that, a retry becomes eligible
// after an exponential backoff based on RetryDelay.
func (s *recordStateStore) Fail(claim recordStateClaim) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retired {
		return errors.Join(errRecordStateStale, errRecordStateInactive)
	}
	now, err := s.nowMillis()
	if err != nil {
		return err
	}
	if s.epoch == 0 {
		return errors.Join(errRecordStateStale, errRecordStateInactive)
	}
	inf := s.inflight
	if !recordStateClaimMatches(inf, claim, s.epoch) {
		return errRecordStateClaim
	}
	oldInflight := s.inflight
	rec := s.records[inf.recordKey]
	if rec == nil || rec.generation != inf.generation || rec.version != inf.version {
		s.inflight = nil
		if err := s.persistLocked(); err != nil {
			s.inflight = oldInflight
			return err
		}
		return nil
	}
	oldRec := rec
	clone := recordStateCloneRecord(rec)
	if clone.attempts >= s.cfg.MaxAttempts {
		clone.exhausted = true
		clone.retryAt = 0
	} else {
		clone.retryAt = now + recordStateBackoffMillis(s.cfg, clone.attempts)
	}
	s.records[inf.recordKey] = clone
	s.inflight = nil
	if err := s.persistLocked(); err != nil {
		s.records[inf.recordKey] = oldRec
		s.inflight = oldInflight
		return err
	}
	return nil
}

// EligibleResults returns one current-version digest per record in
// lexicographic record-key order. It is idempotent and read-only; results for
// replaced versions, stale claims, exhausted versions, reclaimed records or a
// revoked epoch are never returned.
func (s *recordStateStore) EligibleResults() []recordStateResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retired || s.epoch == 0 {
		return nil
	}
	keys := make([]string, 0, len(s.records))
	for key, rec := range s.records {
		if rec.digest != nil && rec.version != "" && rec.digestAt > 0 {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	out := make([]recordStateResult, 0, len(keys))
	for _, key := range keys {
		rec := s.records[key]
		out = append(out, recordStateResult{
			RecordKey:   key,
			Version:     rec.version,
			Epoch:       s.epoch,
			Digest:      *recordStateCloneDigest(rec.digest),
			CompletedAt: rec.digestAt,
		})
	}
	return out
}
