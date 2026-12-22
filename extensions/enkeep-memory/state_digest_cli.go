package main

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/signals"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
)

const (
	stateDigestSchemaVersion   = "state-digest/1"
	stateDigestHashSpec        = "corr-core-v1"
	stateDigestMaxElementBytes = 8 << 20 // 8 MiB hard per-element / per-token bound
	stateDigestReadBufBytes    = 64 << 10
)

var (
	errStateDigestElementTooLarge = errors.New("JSON token or element exceeds 8 MiB limit")

	reStructuredID = regexp.MustCompile(`^[a-z]{1,12}-[0-9a-f]{6,24}$`)
	reHexHashKey   = regexp.MustCompile(`^[0-9a-f]{12,64}$`)
	reRunID        = regexp.MustCompile(`^[a-z][a-z_]{0,15}(?:-[a-z]{1,12})?-(?:[0-9]{4}(?:-[0-9]{2}-[0-9]{2}|-W(?:0[1-9]|[1-4][0-9]|5[0-3])|-[0-9]{2})(?:-[0-9]{1,16})?|[0-9]{6,16})$`)
	rePeriodWeek   = regexp.MustCompile(`^[0-9]{4}-W(?:0[1-9]|[1-4][0-9]|5[0-3])$`)
)

type stateDigestFileMeta struct {
	Name        string `json:"name"`
	Present     bool   `json:"present"`
	Size        int64  `json:"size,omitempty"`
	MtimeUnixNs int64  `json:"mtime_unix_ns,omitempty"`
}

type stateDigestCorrection struct {
	ID         string `json:"id"`
	HCore      string `json:"h_core"`
	EntryEmpty bool   `json:"entry_empty"`
	HEntry     string `json:"h_entry,omitempty"`
	HIssue     string `json:"h_issue,omitempty"`
}

type stateDigestRejection struct {
	Key   string `json:"key"`
	Class string `json:"class"`
	Code  string `json:"code"`
}

type stateDigestSignalRefused struct {
	Key   string `json:"key"`
	Cause string `json:"cause,omitempty"`
}

type stateDigestSignals struct {
	Present  bool                       `json:"present"`
	Refused  []stateDigestSignalRefused `json:"refused,omitempty"`
	DayStats *signals.DayStats          `json:"day_stats,omitempty"`
}

type stateDigestModelRoutes struct {
	Present          bool           `json:"present"`
	Rerun            *model.Cost    `json:"rerun,omitempty"`
	Refusals         map[string]int `json:"refusals,omitempty"`
	Unreadable       map[string]int `json:"unreadable,omitempty"`
	RefusedFallbacks map[string]int `json:"refused_fallbacks,omitempty"`
	MissingRaw       int            `json:"missing_raw,omitempty"`
}

type stateDigestRefusal struct {
	Step    string `json:"step"`
	Day     string `json:"day"`
	From    int    `json:"from"`
	To      int    `json:"to"`
	Lines   int    `json:"lines"`
	Outcome string `json:"outcome"`
	Cause   string `json:"cause,omitempty"`
}

type stateDigestRun struct {
	ID       string               `json:"id"`
	Kind     string               `json:"kind"`
	Period   string               `json:"period"`
	Started  string               `json:"started"`
	Finished string               `json:"finished,omitempty"`
	DryRun   bool                 `json:"dry_run,omitempty"`
	Counts   map[string]int       `json:"counts,omitempty"`
	Refusals []stateDigestRefusal `json:"refusals,omitempty"`
}

type stateDigest struct {
	SchemaVersion           string                  `json:"schema_version"`
	HashSpec                string                  `json:"hash_spec"`
	ToolVersion             string                  `json:"tool_version"`
	PromptVersion           string                  `json:"prompt_version"`
	GeneratedAt             string                  `json:"generated_at"`
	TargetDay               string                  `json:"target_day"`
	ExecDay                 string                  `json:"exec_day"`
	RunsSince               string                  `json:"runs_since"`
	RejectionsHotWindowFrom string                  `json:"rejections_hot_window_from"`
	RejectionsComparable    bool                    `json:"rejections_comparable"`
	Hashed                  int                     `json:"hashed"`
	Files                   []stateDigestFileMeta   `json:"files"`
	EntriesCount            int                     `json:"entries_count"`
	Entries                 map[string]string       `json:"entries,omitempty"`
	Reruns                  []string                `json:"reruns,omitempty"`
	ForceReruns             []string                `json:"force_reruns,omitempty"`
	CorrectionsCount        int                     `json:"corrections_count"`
	Corrections             []stateDigestCorrection `json:"corrections,omitempty"`
	Rejections              []stateDigestRejection  `json:"rejections,omitempty"`
	Signals                 stateDigestSignals      `json:"signals"`
	ModelRoutes             stateDigestModelRoutes  `json:"model_routes"`
	Runs                    []stateDigestRun        `json:"runs,omitempty"`
}

type stateDigestViolation struct {
	ID   string `json:"id"`
	Rule string `json:"rule"`
}

type stateDigestNewRunSummary struct {
	ID                        string  `json:"id"`
	Period                    string  `json:"period"`
	Finished                  string  `json:"finished,omitempty"`
	Digested                  int     `json:"digested"`
	DigestReplayed            int     `json:"digest_replayed"`
	DigestReplayedPriorPrompt int     `json:"digest_replayed_prior_prompt"`
	DigestUnchanged           int     `json:"digest_unchanged"`
	DigestUnparsedRequeued    int     `json:"digest_unparsed_requeued"`
	DailySplitCalls           int     `json:"daily_split_calls"`
	AnswerUnparsed            int     `json:"answer_unparsed"`
	SegmentDenom              int     `json:"segment_denom"`
	NewDigestRatio            float64 `json:"new_digest_ratio"`
}

type stateDigestCorrectionsDiff struct {
	Before                      int      `json:"before"`
	After                       int      `json:"after"`
	NetDelta                    int      `json:"net_delta"`
	NewRunsSignalCorrectionsSum int      `json:"new_runs_signal_corrections_sum"`
	DeltaVsRunsDiff             int      `json:"delta_vs_runs_diff"`
	NewFinishedRunIDs           []string `json:"new_finished_run_ids,omitempty"`
}

type stateDigestEntriesDiff struct {
	Before  int    `json:"before"`
	After   int    `json:"after"`
	Added   int    `json:"added"`
	Missing int    `json:"missing"`
	Note    string `json:"note"`
}

type stateDigestRejectionsDiff struct {
	Comparable          bool   `json:"comparable"`
	HotWindowFrom       string `json:"hot_window_from"`
	AnswerSchemaCleared int    `json:"answer_schema_cleared,omitempty"`
	OtherCleared        int    `json:"other_cleared,omitempty"`
	Added               int    `json:"added,omitempty"`
	Note                string `json:"note,omitempty"`
}

type stateDigestSignalsRefusedDiff struct {
	BeforeCount    int      `json:"before_count"`
	AfterCount     int      `json:"after_count"`
	RemovedCount   int      `json:"removed_count"`
	RemainingCount int      `json:"remaining_count"`
	RemovedKeys    []string `json:"removed_keys,omitempty"`
	RemainingKeys  []string `json:"remaining_keys,omitempty"`
}

type stateDigestModelRoutesDiff struct {
	Comparable            bool           `json:"comparable"`
	RerunCallsDelta       int            `json:"rerun_calls_delta,omitempty"`
	RerunFellBackDelta    int            `json:"rerun_fell_back_delta,omitempty"`
	RerunFailedDelta      int            `json:"rerun_failed_delta,omitempty"`
	RerunInDelta          int            `json:"rerun_in_delta,omitempty"`
	RerunOutDelta         int            `json:"rerun_out_delta,omitempty"`
	RefusalsDelta         map[string]int `json:"refusals_delta,omitempty"`
	UnreadableDelta       map[string]int `json:"unreadable_delta,omitempty"`
	RefusedFallbacksDelta map[string]int `json:"refused_fallbacks_delta,omitempty"`
	MissingRawDelta       int            `json:"missing_raw_delta,omitempty"`
	Note                  string         `json:"note,omitempty"`
}

type stateDigestFileDiff struct {
	Name          string `json:"name"`
	BeforePresent bool   `json:"before_present"`
	AfterPresent  bool   `json:"after_present"`
	SizeDelta     int64  `json:"size_delta"`
	MtimeChanged  bool   `json:"mtime_changed"`
}

type stateDigestDiffReport struct {
	OK                 bool                          `json:"ok"`
	Violations         []stateDigestViolation        `json:"violations,omitempty"`
	TargetDay          string                        `json:"target_day"`
	ExecDayBefore      string                        `json:"exec_day_before"`
	ExecDayAfter       string                        `json:"exec_day_after"`
	NewTargetDailyRuns []stateDigestNewRunSummary    `json:"new_target_daily_runs,omitempty"`
	Corrections        stateDigestCorrectionsDiff    `json:"corrections"`
	Entries            stateDigestEntriesDiff        `json:"entries"`
	RerunsAdded        []string                      `json:"reruns_added,omitempty"`
	ForceRerunsBefore  []string                      `json:"force_reruns_before,omitempty"`
	ForceRerunsAfter   []string                      `json:"force_reruns_after,omitempty"`
	Rejections         stateDigestRejectionsDiff     `json:"rejections"`
	SignalsRefused     stateDigestSignalsRefusedDiff `json:"signals_refused"`
	ModelRoutesDelta   stateDigestModelRoutesDiff    `json:"model_routes_delta"`
	FilesDiff          []stateDigestFileDiff         `json:"files_diff,omitempty"`
}

// verdictCorePayload mirrors entry.Verdict with fields ordered lexicographically by JSON key.
type verdictCorePayload struct {
	At   string `json:"at"`
	By   string `json:"by"`
	Mark string `json:"mark"`
	Note string `json:"note,omitempty"`
}

// corrCorePayload mirrors entry.Correction minus Entry and Issue, ordered lexicographically by JSON key.
type corrCorePayload struct {
	At           string                 `json:"at"`
	Authority    entry.SpeakerAuthority `json:"authority,omitempty"`
	Day          string                 `json:"day"`
	DemoteReason string                 `json:"demote_reason,omitempty"`
	Demoted      bool                   `json:"demoted,omitempty"`
	ID           string                 `json:"id"`
	N            int                    `json:"n,omitempty"`
	Prior        string                 `json:"prior,omitempty"`
	Quote        string                 `json:"quote"`
	Recurrence   bool                   `json:"recurrence,omitempty"`
	Ref          string                 `json:"ref"`
	Relayed      bool                   `json:"relayed,omitempty"`
	Seq          int                    `json:"seq,omitempty"`
	SessionClass entry.SessionClass     `json:"session_class,omitempty"`
	Source       string                 `json:"source"`
	Verdicts     []verdictCorePayload   `json:"verdicts,omitempty"`
}

// Whitelist decode stubs for large structs (entry.Entry, store.Run, store.Refusal);
// verified against the actual definitions by TestStateDigestReflectionGuards.
type stateDigestEntryStub struct {
	OriginVersion string `json:"origin_version,omitempty"`
}

type stateDigestRefusalStub struct {
	Step    string `json:"step"`
	Day     string `json:"day"`
	From    int    `json:"from"`
	To      int    `json:"to"`
	Lines   int    `json:"lines"`
	Outcome string `json:"outcome"`
	Cause   string `json:"cause,omitempty"`
}

type stateDigestRunStub struct {
	ID       string                   `json:"id"`
	Kind     string                   `json:"kind"`
	Period   string                   `json:"period"`
	Started  string                   `json:"started"`
	Finished string                   `json:"finished,omitempty"`
	DryRun   bool                     `json:"dry_run,omitempty"`
	Counts   map[string]int           `json:"counts,omitempty"`
	Refusals []stateDigestRefusalStub `json:"refusals,omitempty"`
}

type stateDigestCheckedFile struct {
	path    string
	present bool
	fi      os.FileInfo
}

type boundedCountReader struct {
	r                io.Reader
	n                int64
	ceiling          int64
	armStart         int64
	peakElementBytes int64
}

func (b *boundedCountReader) Read(p []byte) (int, error) {
	if len(p) > stateDigestReadBufBytes {
		p = p[:stateDigestReadBufBytes]
	}
	if b.ceiling > 0 && b.n >= b.ceiling {
		return 0, errStateDigestElementTooLarge
	}
	if b.ceiling > 0 && b.n+int64(len(p)) > b.ceiling {
		p = p[:b.ceiling-b.n]
	}
	n, err := b.r.Read(p)
	b.n += int64(n)
	if span := b.n - b.armStart; span > b.peakElementBytes {
		b.peakElementBytes = span
	}
	return n, err
}

type boundedJSONStream struct {
	cr      *boundedCountReader
	dec     *json.Decoder
	maxElem int64
}

func newBoundedJSONStream(r io.Reader, maxElem int64) *boundedJSONStream {
	cr := &boundedCountReader{r: r}
	br := bufio.NewReaderSize(cr, stateDigestReadBufBytes)
	return &boundedJSONStream{
		cr:      cr,
		dec:     json.NewDecoder(br),
		maxElem: maxElem,
	}
}

func (s *boundedJSONStream) arm(start int64) {
	s.cr.armStart = start
	s.cr.ceiling = start + s.maxElem + 4*stateDigestReadBufBytes
}

func (s *boundedJSONStream) peakElementBytes() int64 {
	return s.cr.peakElementBytes
}

func (s *boundedJSONStream) checkSpan(start int64) error {
	span := s.dec.InputOffset() - start
	if span > s.cr.peakElementBytes {
		s.cr.peakElementBytes = span
	}
	if span > s.maxElem {
		return fmt.Errorf("%w (%d > %d bytes)", errStateDigestElementTooLarge, span, s.maxElem)
	}
	return nil
}

func (s *boundedJSONStream) more() bool {
	s.arm(s.dec.InputOffset())
	return s.dec.More()
}

func (s *boundedJSONStream) nextToken() (json.Token, error) {
	start := s.dec.InputOffset()
	s.arm(start)
	tok, err := s.dec.Token()
	if err != nil {
		return nil, err
	}
	if err := s.checkSpan(start); err != nil {
		return nil, err
	}
	return tok, nil
}

func (s *boundedJSONStream) decodeElement(dst any) error {
	start := s.dec.InputOffset()
	s.arm(start)
	if err := s.dec.Decode(dst); err != nil {
		return err
	}
	return s.checkSpan(start)
}

func (s *boundedJSONStream) skipValue() error {
	return skipJSONValueWithObserver(s.dec, s.arm, s.checkSpan)
}

func (s *boundedJSONStream) expectEOF() error {
	start := s.dec.InputOffset()
	s.arm(start)
	tok, err := s.dec.Token()
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("unexpected trailing JSON token (%T) at byte offset %d", tok, start)
}

func expectDelim(s *boundedJSONStream, want json.Delim, ctx string) error {
	tok, err := s.nextToken()
	if err != nil {
		return fmt.Errorf("%s: %w", ctx, err)
	}
	if d, ok := tok.(json.Delim); !ok || d != want {
		return fmt.Errorf("%s: expected '%c'", ctx, want)
	}
	return nil
}

func forEachObjectKey(s *boundedJSONStream, ctx string, allowNull bool, fn func(key string, keyOffset int64) error) error {
	tok, err := s.nextToken()
	if err != nil {
		return fmt.Errorf("%s: %w", ctx, err)
	}
	if tok == nil && allowNull {
		return nil
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return fmt.Errorf("%s is not a JSON object", ctx)
	}
	for s.more() {
		keyOffset := s.dec.InputOffset()
		keyTok, err := s.nextToken()
		if err != nil {
			return fmt.Errorf("%s key at byte offset %d: %w", ctx, keyOffset, err)
		}
		key, ok := keyTok.(string)
		if !ok {
			return fmt.Errorf("%s key at byte offset %d is not a string", ctx, keyOffset)
		}
		if err := fn(key, keyOffset); err != nil {
			return err
		}
	}
	return expectDelim(s, '}', ctx+" close")
}

func forEachArrayElem(s *boundedJSONStream, ctx string, allowNull bool, fn func(elemOffset int64) error) error {
	tok, err := s.nextToken()
	if err != nil {
		return fmt.Errorf("%s: %w", ctx, err)
	}
	if tok == nil && allowNull {
		return nil
	}
	if d, ok := tok.(json.Delim); !ok || d != '[' {
		return fmt.Errorf("%s is not a JSON array", ctx)
	}
	for s.more() {
		elemOffset := s.dec.InputOffset()
		if err := fn(elemOffset); err != nil {
			return err
		}
	}
	return expectDelim(s, ']', ctx+" close")
}

func stateDigestToolVersion() string {
	var m struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(manifest, &m); err == nil && strings.TrimSpace(m.Version) != "" {
		return strings.TrimSpace(m.Version)
	}
	return "unknown"
}

func parseStateDigestDay(flagName, raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if len(s) != 10 {
		return time.Time{}, fmt.Errorf("%s must be YYYY-MM-DD, got %q", flagName, raw)
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s must be YYYY-MM-DD: %w", flagName, err)
	}
	if t.Format("2006-01-02") != s {
		return time.Time{}, fmt.Errorf("%s must be YYYY-MM-DD, got %q", flagName, raw)
	}
	return t, nil
}

func isValidDay(s string) bool {
	if len(s) != 10 {
		return false
	}
	t, err := time.Parse("2006-01-02", s)
	return err == nil && t.Format("2006-01-02") == s
}

func isValidPeriod(s string) bool {
	if isValidDay(s) || rePeriodWeek.MatchString(s) {
		return true
	}
	if len(s) == 7 {
		t, err := time.Parse("2006-01", s)
		return err == nil && t.Format("2006-01") == s
	}
	return false
}

func isValidRFC3339(s string) bool {
	if len(s) == 0 || len(s) > 40 {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, s)
	return err == nil
}

func isSafeDigestToken(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		ok := (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') ||
			b == '_' || b == ':' || b == '.' || b == '/' || b == '@' || b == '-'
		if !ok {
			return false
		}
	}
	return true
}

func hashRawToken(s string, hashed *int) string {
	if hashed != nil {
		*hashed++
	}
	sum := sha256.Sum256([]byte(s))
	return "h:" + hex.EncodeToString(sum[:6])
}

func hashDigestToken(s string, hashed *int) string {
	if s == "" {
		return ""
	}
	if isSafeDigestToken(s) {
		return s
	}
	return hashRawToken(s, hashed)
}

func hashStringIntMapKeys(in map[string]int, hashed *int) map[string]int {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]int, len(in))
	for k, v := range in {
		out[hashDigestToken(k, hashed)] += v
	}
	return out
}

func hashRejectionCode(code string, hashed *int) string {
	if code == "" {
		return ""
	}
	if slices.Contains(verify.RejectCodes, code) {
		return code
	}
	return hashRawToken(code, hashed)
}

func hashRejectionKey(key string, hashed *int) string {
	if key == "" {
		return ""
	}
	if reHexHashKey.MatchString(key) || reStructuredID.MatchString(key) {
		return key
	}
	return hashRawToken(key, hashed)
}

func hashStructuredID(id string, hashed *int) string {
	if id == "" {
		return ""
	}
	if reStructuredID.MatchString(id) {
		return id
	}
	return hashRawToken(id, hashed)
}

func hashRunID(id string, hashed *int) string {
	if id == "" {
		return ""
	}
	if reRunID.MatchString(id) {
		return id
	}
	return hashRawToken(id, hashed)
}

func hashPeriod(p string, hashed *int) string {
	if p == "" {
		return ""
	}
	if isValidPeriod(p) {
		return p
	}
	return hashRawToken(p, hashed)
}

func hashRFC3339(ts string, hashed *int) string {
	if ts == "" {
		return ""
	}
	if isValidRFC3339(ts) {
		return ts
	}
	return hashRawToken(ts, hashed)
}

func stateDigestSHA256Hex(s string) string {
	if s == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func marshalCorrectionCore(c *entry.Correction) ([]byte, error) {
	if c == nil {
		return nil, errors.New("nil correction")
	}
	p := corrCorePayload{
		At:           c.At,
		Authority:    c.Authority,
		Day:          c.Day,
		DemoteReason: c.DemoteReason,
		Demoted:      c.Demoted,
		ID:           c.ID,
		N:            c.N,
		Prior:        c.Prior,
		Quote:        c.Quote,
		Recurrence:   c.Recurrence,
		Ref:          c.Ref,
		Relayed:      c.Relayed,
		Seq:          c.Seq,
		SessionClass: c.SessionClass,
		Source:       c.Source,
	}
	if len(c.Verdicts) > 0 {
		p.Verdicts = make([]verdictCorePayload, len(c.Verdicts))
		for i, v := range c.Verdicts {
			p.Verdicts[i] = verdictCorePayload{
				At:   v.At,
				By:   v.By,
				Mark: v.Mark,
				Note: v.Note,
			}
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(p); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func hashCorrection(c *entry.Correction) (hCore, hEntry, hIssue string, err error) {
	raw, err := marshalCorrectionCore(c)
	if err != nil {
		return "", "", "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), stateDigestSHA256Hex(c.Entry), stateDigestSHA256Hex(c.Issue), nil
}

func sameFileUnchanged(before, after os.FileInfo) bool {
	if before == nil || after == nil {
		return false
	}
	return os.SameFile(before, after) &&
		before.Size() == after.Size() &&
		before.ModTime().Equal(after.ModTime())
}

func verifyCheckedFiles(files []stateDigestCheckedFile) error {
	for _, cf := range files {
		nowInfo, err := os.Lstat(cf.path)
		if !cf.present {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return fmt.Errorf("re-stat absent file %s: %w", filepath.Base(cf.path), err)
			}
			return fmt.Errorf("file %s appeared during scan", filepath.Base(cf.path))
		}
		if err != nil {
			return fmt.Errorf("re-stat %s after scan: %w", filepath.Base(cf.path), err)
		}
		if !nowInfo.Mode().IsRegular() || !sameFileUnchanged(cf.fi, nowInfo) {
			return fmt.Errorf("file %s changed during scan", filepath.Base(cf.path))
		}
	}
	return nil
}

func openRegularStateFile(path string, required bool) (*os.File, stateDigestCheckedFile, error) {
	base := filepath.Base(path)
	linfo, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		if !required {
			return nil, stateDigestCheckedFile{path: path, present: false}, nil
		}
		return nil, stateDigestCheckedFile{}, fmt.Errorf("stat %s: %w", base, err)
	}
	if err != nil {
		return nil, stateDigestCheckedFile{}, fmt.Errorf("lstat %s: %w", base, err)
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return nil, stateDigestCheckedFile{}, fmt.Errorf("%s must not be a symlink", base)
	}
	if !linfo.Mode().IsRegular() {
		return nil, stateDigestCheckedFile{}, fmt.Errorf("%s must be a regular file", base)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, stateDigestCheckedFile{}, fmt.Errorf("open %s: %w", base, err)
	}
	finfo, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, stateDigestCheckedFile{}, fmt.Errorf("stat %s: %w", base, err)
	}
	if !finfo.Mode().IsRegular() || !os.SameFile(linfo, finfo) {
		f.Close()
		return nil, stateDigestCheckedFile{}, fmt.Errorf("%s changed during open", base)
	}
	return f, stateDigestCheckedFile{path: path, present: true, fi: finfo}, nil
}

func scanJSONObjectFile(path string, required bool, label string, onKey func(s *boundedJSONStream, key string, keyOffset int64) error) (stateDigestCheckedFile, int64, error) {
	f, cf, err := openRegularStateFile(path, required)
	if err != nil || !cf.present {
		return cf, 0, err
	}
	defer f.Close()

	s := newBoundedJSONStream(f, stateDigestMaxElementBytes)
	if err := forEachObjectKey(s, label, false, func(key string, keyOffset int64) error {
		return onKey(s, key, keyOffset)
	}); err != nil {
		return cf, s.peakElementBytes(), err
	}
	if err := s.expectEOF(); err != nil {
		return cf, s.peakElementBytes(), fmt.Errorf("%s trailing: %w", label, err)
	}
	return cf, s.peakElementBytes(), nil
}

func resolveStateDir(stateDir string) (string, os.FileInfo, error) {
	if strings.TrimSpace(stateDir) == "" {
		return "", nil, errors.New("-state is required")
	}
	stateAbs, err := filepath.Abs(stateDir)
	if err != nil {
		return "", nil, fmt.Errorf("resolve -state: %w", err)
	}
	stateResolved, err := filepath.EvalSymlinks(stateAbs)
	if err != nil {
		return "", nil, fmt.Errorf("resolve -state symlinks: %w", err)
	}
	stateInfo, err := os.Stat(stateResolved)
	if err != nil {
		return "", nil, fmt.Errorf("stat -state: %w", err)
	}
	if !stateInfo.IsDir() {
		return "", nil, errors.New("-state must be a directory")
	}
	return stateResolved, stateInfo, nil
}

func validateStateDigestOutPath(stateDir, outPath string) (string, string, error) {
	stateResolved, stateInfo, err := resolveStateDir(stateDir)
	if err != nil {
		return "", "", err
	}
	if strings.TrimSpace(outPath) == "" {
		return "", "", errors.New("-out is required")
	}
	var extRootInfo os.FileInfo
	if extRoot := filepath.Dir(stateResolved); extRoot != stateResolved {
		if fi, serr := os.Stat(extRoot); serr == nil {
			extRootInfo = fi
		}
	}

	outAbs, err := filepath.Abs(outPath)
	if err != nil {
		return "", "", fmt.Errorf("resolve -out: %w", err)
	}
	if _, err := os.Lstat(outAbs); err == nil {
		return "", "", errors.New("-out already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", "", fmt.Errorf("lstat -out: %w", err)
	}
	outParentResolved, err := filepath.EvalSymlinks(filepath.Dir(outAbs))
	if err != nil {
		return "", "", fmt.Errorf("resolve -out parent directory: %w", err)
	}
	outParentInfo, err := os.Stat(outParentResolved)
	if err != nil {
		return "", "", fmt.Errorf("stat -out parent directory: %w", err)
	}
	if !outParentInfo.IsDir() {
		return "", "", errors.New("-out parent is not a directory")
	}
	if runtime.GOOS != "windows" && outParentInfo.Mode().Perm()&0o077 != 0 {
		return "", "", fmt.Errorf("-out parent directory must not grant group or other permissions (mode %04o)", outParentInfo.Mode().Perm())
	}
	cur := outParentResolved
	for {
		fi, err := os.Stat(cur)
		if err != nil {
			return "", "", fmt.Errorf("stat -out ancestor: %w", err)
		}
		if os.SameFile(fi, stateInfo) {
			return "", "", errors.New("-out must be outside -state directory")
		}
		if extRootInfo != nil && os.SameFile(fi, extRootInfo) {
			return "", "", errors.New("-out must be outside extension data root directory")
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return stateResolved, filepath.Join(outParentResolved, filepath.Base(outAbs)), nil
}

func decodeStringSliceBounded(s *boundedJSONStream, field string, hashed *int) ([]string, error) {
	var out []string
	err := forEachArrayElem(s, field, true, func(elemOffset int64) error {
		var item string
		if err := s.decodeElement(&item); err != nil {
			return fmt.Errorf("%s element at byte offset %d: %w", field, elemOffset, err)
		}
		out = append(out, hashDigestToken(item, hashed))
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func scanStateFile(path, targetDay, runsSince string, dg *stateDigest) (stateDigestCheckedFile, int64, error) {
	return scanJSONObjectFile(path, true, "state.json", func(s *boundedJSONStream, key string, keyOffset int64) error {
		switch key {
		case "entries":
			return forEachObjectKey(s, "state.json entries", true, func(id string, elemOffset int64) error {
				if dg.Entries == nil {
					dg.Entries = map[string]string{}
				}
				var stub stateDigestEntryStub
				if err := s.decodeElement(&stub); err != nil {
					return fmt.Errorf("state.json entries element at byte offset %d: %w", elemOffset, err)
				}
				dg.Entries[hashStructuredID(id, &dg.Hashed)] = hashDigestToken(stub.OriginVersion, &dg.Hashed)
				dg.EntriesCount++
				return nil
			})

		case "reruns":
			vals, err := decodeStringSliceBounded(s, "state.json reruns", &dg.Hashed)
			if err != nil {
				return err
			}
			dg.Reruns = vals
			return nil

		case "force_reruns":
			vals, err := decodeStringSliceBounded(s, "state.json force_reruns", &dg.Hashed)
			if err != nil {
				return err
			}
			dg.ForceReruns = vals
			return nil

		case "corrections":
			return forEachArrayElem(s, "state.json corrections", true, func(elemOffset int64) error {
				var c entry.Correction
				if err := s.decodeElement(&c); err != nil {
					return fmt.Errorf("state.json corrections element at byte offset %d: %w", elemOffset, err)
				}
				if err := digestAddCorrection(dg, &c); err != nil {
					return fmt.Errorf("state.json corrections hash at byte offset %d: %w", elemOffset, err)
				}
				return nil
			})

		case "rejections":
			return forEachArrayElem(s, "state.json rejections", true, func(elemOffset int64) error {
				var r store.Rejection
				if err := s.decodeElement(&r); err != nil {
					return fmt.Errorf("state.json rejections element at byte offset %d: %w", elemOffset, err)
				}
				if r.Day != targetDay {
					return nil
				}
				dg.Rejections = append(dg.Rejections, stateDigestRejection{
					Key:   hashRejectionKey(r.Key, &dg.Hashed),
					Class: hashDigestToken(r.Class, &dg.Hashed),
					Code:  hashRejectionCode(r.Code, &dg.Hashed),
				})
				return nil
			})

		case "runs":
			return forEachArrayElem(s, "state.json runs", true, func(elemOffset int64) error {
				var stub stateDigestRunStub
				if err := s.decodeElement(&stub); err != nil {
					return fmt.Errorf("state.json runs element at byte offset %d: %w", elemOffset, err)
				}
				digestAddRun(dg, &stub, targetDay, runsSince)
				return nil
			})

		default:
			if err := s.skipValue(); err != nil {
				return fmt.Errorf("state.json root field at byte offset %d: %w", keyOffset, err)
			}
			return nil
		}
	})
}

// digestAddCorrection adds one correction to the digest.
func digestAddCorrection(dg *stateDigest, c *entry.Correction) error {
	hCore, hEntry, hIssue, err := hashCorrection(c)
	if err != nil {
		return err
	}
	dg.Corrections = append(dg.Corrections, stateDigestCorrection{
		ID:         hashStructuredID(c.ID, &dg.Hashed),
		HCore:      hCore,
		EntryEmpty: c.Entry == "",
		HEntry:     hEntry,
		HIssue:     hIssue,
	})
	dg.CorrectionsCount++
	return nil
}

// digestAddRun adds one run to the digest when it is of the target day or started since runsSince.
func digestAddRun(dg *stateDigest, stub *stateDigestRunStub, targetDay, runsSince string) {
	startedDay := ""
	if isValidRFC3339(stub.Started) && len(stub.Started) >= 10 {
		startedDay = stub.Started[:10]
	}
	if stub.Period != targetDay && (startedDay == "" || startedDay < runsSince) {
		return
	}
	sr := stateDigestRun{
		ID:       hashRunID(stub.ID, &dg.Hashed),
		Kind:     hashDigestToken(stub.Kind, &dg.Hashed),
		Period:   hashPeriod(stub.Period, &dg.Hashed),
		Started:  hashRFC3339(stub.Started, &dg.Hashed),
		Finished: hashRFC3339(stub.Finished, &dg.Hashed),
		DryRun:   stub.DryRun,
		Counts:   hashStringIntMapKeys(stub.Counts, &dg.Hashed),
	}
	if len(stub.Refusals) > 0 {
		sr.Refusals = make([]stateDigestRefusal, len(stub.Refusals))
		for i, rf := range stub.Refusals {
			sr.Refusals[i] = stateDigestRefusal{
				Step:    hashDigestToken(rf.Step, &dg.Hashed),
				Day:     hashPeriod(rf.Day, &dg.Hashed),
				From:    rf.From,
				To:      rf.To,
				Lines:   rf.Lines,
				Outcome: hashDigestToken(rf.Outcome, &dg.Hashed),
				Cause:   hashDigestToken(rf.Cause, &dg.Hashed),
			}
		}
	}
	dg.Runs = append(dg.Runs, sr)
}

// scanSplitLedger adds the sidecars a split state keeps beside state.json (ledger/ and v5 entries/) to the digest.
func scanSplitLedger(dir, targetDay, runsSince string, dg *stateDigest) error {
	if !store.SplitManifestExists(dir) {
		return nil
	}
	split, err := store.StateFileIsSplit(filepath.Join(dir, "state.json"))
	if err != nil || !split {
		return err // a manifest left by an interrupted migration: state.json still holds everything
	}
	man, merr := store.ReadSplitManifest(dir)
	if merr != nil {
		return merr
	}
	if man != nil && man.HotEntries.Gen > 0 && dg.EntriesCount == 0 {
		hotPath := store.HotEntriesGenPath(dir, man.HotEntries.Gen)
		if err := scanSplitHotEntries(hotPath, man.HotEntries.Bytes, dg); err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(hotPath), err)
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(store.LedgerCorrectionsFile)))
	if err != nil {
		return err
	}
	for _, line := range bytes.Split(b, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var c entry.Correction
		if err := json.Unmarshal(line, &c); err != nil {
			break // a torn last line, as the store reads it
		}
		if err := digestAddCorrection(dg, &c); err != nil {
			return fmt.Errorf("%s: %w", store.LedgerCorrectionsFile, err)
		}
	}
	if man != nil {
		if _, hasRej := man.Files[store.LedgerRejectionsFile]; hasRej && len(dg.Rejections) == 0 {
			rejPath := filepath.Join(dir, filepath.FromSlash(store.LedgerRejectionsFile))
			rb, rerr := os.ReadFile(rejPath)
			if rerr != nil {
				return rerr
			}
			for _, line := range bytes.Split(rb, []byte{'\n'}) {
				if len(bytes.TrimSpace(line)) == 0 {
					continue
				}
				var r store.Rejection
				if err := json.Unmarshal(line, &r); err != nil {
					break // a torn last line, as the store reads it
				}
				if r.Day != targetDay {
					continue
				}
				dg.Rejections = append(dg.Rejections, stateDigestRejection{
					Key:   hashRejectionKey(r.Key, &dg.Hashed),
					Class: hashDigestToken(r.Class, &dg.Hashed),
					Code:  hashRejectionCode(r.Code, &dg.Hashed),
				})
			}
		}
	}
	rb, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(store.LedgerRunsIndexFile)))
	if err != nil {
		return err
	}
	var idx struct {
		Runs []*stateDigestRunStub `json:"runs"`
	}
	if err := json.Unmarshal(rb, &idx); err != nil {
		return fmt.Errorf("%s: %w", store.LedgerRunsIndexFile, err)
	}
	for _, r := range idx.Runs {
		if r != nil {
			digestAddRun(dg, r, targetDay, runsSince)
		}
	}
	return nil
}

// scanSplitHotEntries replays a v5 hot-entries JSONL sidecar up to committedBytes and records surviving
// entries in deterministic sorted ID order so state-digest matches v2/v3/v4 single-file/inline digests.
func scanSplitHotEntries(path string, committedBytes int64, dg *stateDigest) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var r io.Reader = f
	if committedBytes >= 0 {
		r = io.LimitReader(f, committedBytes)
	}
	br := bufio.NewReaderSize(r, stateDigestReadBufBytes)
	live := map[string]string{}
	for {
		line, rerr := br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var rec struct {
				ID    string                `json:"id"`
				Del   bool                  `json:"del,omitempty"`
				Entry *stateDigestEntryStub `json:"e,omitempty"`
			}
			if jerr := json.Unmarshal(line, &rec); jerr != nil {
				if errors.Is(rerr, io.EOF) {
					break // torn trailing line beyond last newline
				}
				return jerr
			}
			if rec.ID != "" {
				if rec.Del || rec.Entry == nil {
					delete(live, rec.ID)
				} else {
					live[rec.ID] = rec.Entry.OriginVersion
				}
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	if len(live) == 0 {
		return nil
	}
	ids := make([]string, 0, len(live))
	for id := range live {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	if dg.Entries == nil {
		dg.Entries = make(map[string]string, len(ids))
	}
	for _, id := range ids {
		dg.Entries[hashStructuredID(id, &dg.Hashed)] = hashDigestToken(live[id], &dg.Hashed)
		dg.EntriesCount++
	}
	return nil
}

func scanSignalsFile(path, targetDay string, dg *stateDigest) (stateDigestCheckedFile, int64, error) {
	cf, peak, err := scanJSONObjectFile(path, false, "signals.json", func(s *boundedJSONStream, key string, keyOffset int64) error {
		switch key {
		case "refused":
			return forEachObjectKey(s, "signals.json refused", true, func(rk string, elemOffset int64) error {
				var rc signals.RefusedCandidate
				if err := s.decodeElement(&rc); err != nil {
					return fmt.Errorf("signals.json refused element at byte offset %d: %w", elemOffset, err)
				}
				if rc.Day != targetDay {
					return nil
				}
				dg.Signals.Refused = append(dg.Signals.Refused, stateDigestSignalRefused{
					Key:   hashStructuredID(rk, &dg.Hashed),
					Cause: hashDigestToken(rc.Cause, &dg.Hashed),
				})
				return nil
			})

		case "days":
			return forEachObjectKey(s, "signals.json days", true, func(dk string, elemOffset int64) error {
				if dk != targetDay {
					if err := s.skipValue(); err != nil {
						return fmt.Errorf("signals.json days entry at byte offset %d: %w", elemOffset, err)
					}
					return nil
				}
				var ds signals.DayStats
				if err := s.decodeElement(&ds); err != nil {
					return fmt.Errorf("signals.json days target entry at byte offset %d: %w", elemOffset, err)
				}
				dg.Signals.DayStats = &ds
				return nil
			})

		default:
			if err := s.skipValue(); err != nil {
				return fmt.Errorf("signals.json root field at byte offset %d: %w", keyOffset, err)
			}
			return nil
		}
	})
	if err == nil && cf.present {
		dg.Signals.Present = true
	}
	return cf, peak, err
}

func scanModelRoutesFile(path, execDay string, dg *stateDigest) (stateDigestCheckedFile, int64, error) {
	cf, peak, err := scanJSONObjectFile(path, false, "model-routes.json", func(s *boundedJSONStream, key string, keyOffset int64) error {
		if key != "days" {
			if err := s.skipValue(); err != nil {
				return fmt.Errorf("model-routes.json root field at byte offset %d: %w", keyOffset, err)
			}
			return nil
		}
		return forEachObjectKey(s, "model-routes.json days", true, func(dk string, elemOffset int64) error {
			if dk != execDay {
				if err := s.skipValue(); err != nil {
					return fmt.Errorf("model-routes.json days entry at byte offset %d: %w", elemOffset, err)
				}
				return nil
			}
			var dc model.DayCost
			if err := s.decodeElement(&dc); err != nil {
				return fmt.Errorf("model-routes.json days target entry at byte offset %d: %w", elemOffset, err)
			}
			rerunCopy := model.Cost{
				Calls:    dc.Rerun.Calls,
				FellBack: dc.Rerun.FellBack,
				Failed:   dc.Rerun.Failed,
				In:       dc.Rerun.In,
				Out:      dc.Rerun.Out,
			}
			if len(dc.Rerun.Models) > 0 {
				rerunCopy.Models = make(map[string]*model.ModelCost, len(dc.Rerun.Models))
				for mName, mc := range dc.Rerun.Models {
					if mc == nil {
						continue
					}
					hm := hashDigestToken(mName, &dg.Hashed)
					dst := rerunCopy.Models[hm]
					if dst == nil {
						dst = &model.ModelCost{}
						rerunCopy.Models[hm] = dst
					}
					dst.Calls += mc.Calls
					dst.In += mc.In
					dst.Out += mc.Out
				}
			}
			dg.ModelRoutes.Rerun = &rerunCopy
			dg.ModelRoutes.Refusals = hashStringIntMapKeys(dc.Refusals, &dg.Hashed)
			dg.ModelRoutes.Unreadable = hashStringIntMapKeys(dc.Unreadable, &dg.Hashed)
			dg.ModelRoutes.RefusedFallbacks = hashStringIntMapKeys(dc.RefusedFallbacks, &dg.Hashed)
			dg.ModelRoutes.MissingRaw = dc.MissingRaw
			return nil
		})
	})
	if err == nil && cf.present {
		dg.ModelRoutes.Present = true
	}
	return cf, peak, err
}

func fileMetaOf(name string, cf stateDigestCheckedFile) stateDigestFileMeta {
	if !cf.present || cf.fi == nil {
		return stateDigestFileMeta{Name: name, Present: false}
	}
	return stateDigestFileMeta{
		Name:        name,
		Present:     true,
		Size:        cf.fi.Size(),
		MtimeUnixNs: cf.fi.ModTime().UTC().UnixNano(),
	}
}

func scanStateDigestFromDir(stateDir, targetDay, execDay, runsSince string) (*stateDigest, int64, error) {
	stateResolved, _, err := resolveStateDir(stateDir)
	if err != nil {
		return nil, 0, err
	}
	if _, err := parseStateDigestDay("-day", targetDay); err != nil {
		return nil, 0, err
	}
	execTime, err := parseStateDigestDay("-exec-day", execDay)
	if err != nil {
		return nil, 0, err
	}
	if strings.TrimSpace(runsSince) == "" {
		prevExec := execTime.AddDate(0, 0, -1).Format("2006-01-02")
		if targetDay < prevExec {
			runsSince = targetDay
		} else {
			runsSince = prevExec
		}
	} else if _, err := parseStateDigestDay("-runs-since", runsSince); err != nil {
		return nil, 0, err
	}

	// Leave a 1-day margin so post-run digests computed after the next day's scheduled
	// tiering (asOf = execDay + 1) do not treat boundary rejections as comparable.
	hotFrom := execTime.AddDate(0, 0, -(store.HotRejectionsDays - 1)).Format("2006-01-02")
	dg := &stateDigest{
		SchemaVersion:           stateDigestSchemaVersion,
		HashSpec:                stateDigestHashSpec,
		ToolVersion:             stateDigestToolVersion(),
		PromptVersion:           schema.DailyPrompt,
		GeneratedAt:             time.Now().UTC().Format(time.RFC3339),
		TargetDay:               targetDay,
		ExecDay:                 execDay,
		RunsSince:               runsSince,
		RejectionsHotWindowFrom: hotFrom,
		RejectionsComparable:    targetDay >= hotFrom,
	}

	statePath := filepath.Join(stateResolved, "state.json")
	sigPath := filepath.Join(stateResolved, "signals.json")
	routesPath := filepath.Join(stateResolved, model.StatsFile)

	cfState, peakState, err := scanStateFile(statePath, targetDay, runsSince, dg)
	if err != nil {
		return nil, peakState, err
	}
	if err := scanSplitLedger(stateResolved, targetDay, runsSince, dg); err != nil {
		return nil, peakState, err
	}
	cfSig, peakSig, err := scanSignalsFile(sigPath, targetDay, dg)
	if err != nil {
		return nil, max(peakState, peakSig), err
	}
	cfRoutes, peakRoutes, err := scanModelRoutesFile(routesPath, execDay, dg)
	if err != nil {
		return nil, max(peakState, max(peakSig, peakRoutes)), err
	}

	checked := []stateDigestCheckedFile{cfState, cfSig, cfRoutes}
	if err := verifyCheckedFiles(checked); err != nil {
		return nil, max(peakState, max(peakSig, peakRoutes)), err
	}

	dg.Files = []stateDigestFileMeta{
		fileMetaOf("state.json", cfState),
		fileMetaOf("signals.json", cfSig),
		fileMetaOf(model.StatsFile, cfRoutes),
	}

	slices.SortFunc(dg.Corrections, func(a, b stateDigestCorrection) int {
		if c := cmp.Compare(a.ID, b.ID); c != 0 {
			return c
		}
		if c := cmp.Compare(a.HCore, b.HCore); c != 0 {
			return c
		}
		if c := cmp.Compare(a.HEntry, b.HEntry); c != 0 {
			return c
		}
		return cmp.Compare(a.HIssue, b.HIssue)
	})
	slices.SortFunc(dg.Rejections, func(a, b stateDigestRejection) int {
		if c := cmp.Compare(a.Key, b.Key); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Class, b.Class); c != 0 {
			return c
		}
		return cmp.Compare(a.Code, b.Code)
	})
	slices.SortFunc(dg.Signals.Refused, func(a, b stateDigestSignalRefused) int {
		return cmp.Compare(a.Key, b.Key)
	})
	slices.SortFunc(dg.Runs, func(a, b stateDigestRun) int {
		if c := cmp.Compare(a.Started, b.Started); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})

	return dg, max(peakState, max(peakSig, peakRoutes)), nil
}

func writeStateDigestExclusive(outPath string, dg *stateDigest) error {
	f, err := os.OpenFile(outPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create -out: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(outPath)
		}
	}()
	_ = f.Chmod(0o600)
	bw := bufio.NewWriterSize(f, stateDigestReadBufBytes)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(dg); err != nil {
		f.Close()
		return fmt.Errorf("write -out: %w", err)
	}
	if err := bw.Flush(); err != nil {
		f.Close()
		return fmt.Errorf("flush -out: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close -out: %w", err)
	}
	cleanup = false
	return nil
}

// stateDigestCmd streams state.json, signals.json, and model-routes.json read-only and
// writes a content-free verification digest to -out (0600, O_EXCL, private parent dir).
// Streaming element memory is bounded to ~3x the largest single JSON element/token (8 MiB
// hard cap), while total process memory scales linearly with hot-tier entries and corrections.
// Both subcommands default to the 128 MiB / GOGC=50 soft memory limit unless overridden by
// ENKEEP_MEMORY_LIMIT_MIB in the environment.
func stateDigestCmd(args []string) error {
	fs := flag.NewFlagSet("state-digest", flag.ContinueOnError)
	var stateDir, targetDay, execDay, runsSince, outPath string
	fs.StringVar(&stateDir, "state", "", "path to enkeep-memory data directory (read-only)")
	fs.StringVar(&targetDay, "day", "", "target backfill day YYYY-MM-DD (required)")
	fs.StringVar(&execDay, "exec-day", "", "execution day YYYY-MM-DD in hub timezone (required)")
	fs.StringVar(&runsSince, "runs-since", "", "optional YYYY-MM-DD lower bound for runs[] (default min(day, exec-day-1d))")
	fs.StringVar(&outPath, "out", "", "output JSON path outside extension data root in a 0700 parent dir (required, O_EXCL 0600)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	stateResolved, outSafe, err := validateStateDigestOutPath(stateDir, outPath)
	if err != nil {
		return err
	}
	dg, _, err := scanStateDigestFromDir(stateResolved, targetDay, execDay, runsSince)
	if err != nil {
		return err
	}
	return writeStateDigestExclusive(outSafe, dg)
}

func diffStringIntMaps(before, after map[string]int) map[string]int {
	keys := map[string]bool{}
	for k := range before {
		keys[k] = true
	}
	for k := range after {
		keys[k] = true
	}
	if len(keys) == 0 {
		return nil
	}
	out := map[string]int{}
	for k := range keys {
		if d := after[k] - before[k]; d != 0 {
			out[k] = d
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func runFinishedLater(a, b stateDigestRun) bool {
	ta, erra := time.Parse(time.RFC3339Nano, a.Finished)
	tb, errb := time.Parse(time.RFC3339Nano, b.Finished)
	if erra == nil && errb == nil && !ta.Equal(tb) {
		return ta.After(tb)
	}
	if a.Finished != b.Finished {
		return a.Finished > b.Finished
	}
	if a.Started != b.Started {
		return a.Started > b.Started
	}
	return a.ID > b.ID
}

func diffStateDigests(before, after *stateDigest) stateDigestDiffReport {
	rep := stateDigestDiffReport{
		TargetDay:         after.TargetDay,
		ExecDayBefore:     before.ExecDay,
		ExecDayAfter:      after.ExecDay,
		ForceRerunsBefore: slices.Clone(before.ForceReruns),
		ForceRerunsAfter:  slices.Clone(after.ForceReruns),
	}

	seenViol := map[stateDigestViolation]bool{}
	addViol := func(id, rule string) {
		v := stateDigestViolation{ID: id, Rule: rule}
		if !seenViol[v] {
			seenViol[v] = true
			rep.Violations = append(rep.Violations, v)
		}
	}

	// 1. Metadata compatibility check.
	if before.SchemaVersion != stateDigestSchemaVersion ||
		after.SchemaVersion != stateDigestSchemaVersion ||
		before.HashSpec != stateDigestHashSpec ||
		after.HashSpec != stateDigestHashSpec ||
		before.ToolVersion != after.ToolVersion ||
		before.ToolVersion == "" ||
		before.TargetDay != after.TargetDay ||
		before.TargetDay == "" ||
		before.RunsSince != after.RunsSince ||
		before.RunsSince == "" ||
		before.PromptVersion != after.PromptVersion ||
		before.PromptVersion == "" {
		addViol("header", "metadata_mismatch")
		rep.OK = false
		return rep
	}

	// 2. Corrections invariants (duplicates, disappearance, HCore, entry, issue).
	beforeCorr := make(map[string]stateDigestCorrection, len(before.Corrections))
	for _, c := range before.Corrections {
		if _, dup := beforeCorr[c.ID]; dup {
			addViol(c.ID, "correction_id_duplicated")
			continue
		}
		beforeCorr[c.ID] = c
	}
	afterCorr := make(map[string]stateDigestCorrection, len(after.Corrections))
	for _, c := range after.Corrections {
		if _, dup := afterCorr[c.ID]; dup {
			addViol(c.ID, "correction_id_duplicated")
			continue
		}
		afterCorr[c.ID] = c
	}
	for id, bc := range beforeCorr {
		ac, ok := afterCorr[id]
		if !ok {
			addViol(id, "correction_disappeared")
			continue
		}
		if bc.HCore != ac.HCore {
			addViol(id, "correction_core_changed")
		}
		entryOK := false
		if bc.EntryEmpty {
			entryOK = (ac.EntryEmpty && ac.HEntry == "") || (!ac.EntryEmpty && ac.HEntry != "")
		} else {
			entryOK = !ac.EntryEmpty && bc.HEntry != "" && ac.HEntry == bc.HEntry
		}
		if !entryOK {
			addViol(id, "correction_entry_changed")
		}
		issueOK := (bc.HIssue == "" && ac.HIssue == "") || (bc.HIssue != "" && ac.HIssue != "")
		if !issueOK {
			addViol(id, "correction_issue_changed")
		}
	}

	// 3. Hot-tier entries: compare origin_version for IDs present in both before and after.
	entriesAdded, entriesMissing := 0, 0
	for id, bv := range before.Entries {
		av, ok := after.Entries[id]
		if !ok {
			entriesMissing++
			continue
		}
		if bv != av {
			addViol(id, "entry_origin_version_changed")
		}
	}
	for id := range after.Entries {
		if _, ok := before.Entries[id]; !ok {
			entriesAdded++
		}
	}
	rep.Entries = stateDigestEntriesDiff{
		Before:  before.EntriesCount,
		After:   after.EntriesCount,
		Added:   entriesAdded,
		Missing: entriesMissing,
		Note:    "hot-tier only; cold tiering, merges, or forgetting may move entries between hot and cold",
	}

	// 4. Reruns and new runs analysis (segment ratio, prior-prompt stamp guard on latest finished run, signal_corrections sum across all kinds).
	beforeReruns := make(map[string]bool, len(before.Reruns))
	for _, r := range before.Reruns {
		beforeReruns[r] = true
	}
	afterRerunsAddedSet := map[string]bool{}
	for _, r := range after.Reruns {
		if !beforeReruns[r] && !afterRerunsAddedSet[r] {
			afterRerunsAddedSet[r] = true
			rep.RerunsAdded = append(rep.RerunsAdded, r)
		}
	}
	slices.Sort(rep.RerunsAdded)

	beforeRunIDs := make(map[string]bool, len(before.Runs))
	for _, r := range before.Runs {
		beforeRunIDs[r.ID] = true
	}
	newRunsSigSum := 0
	var newFinishedRunIDs []string
	var latestFinishedTargetRun *stateDigestRun
	for i := range after.Runs {
		r := after.Runs[i]
		if beforeRunIDs[r.ID] {
			continue
		}
		if r.Finished != "" && !r.DryRun {
			newRunsSigSum += r.Counts["signal_corrections"]
			newFinishedRunIDs = append(newFinishedRunIDs, r.ID)
		}
		if r.Kind == "daily" && r.Period == after.TargetDay && !r.DryRun {
			dig := r.Counts["digested"]
			repCnt := r.Counts["digest_replayed"]
			unch := r.Counts["digest_unchanged"]
			denom := dig + repCnt + unch
			ratio := 0.0
			if denom > 0 {
				ratio = float64(dig) / float64(denom)
			}
			if r.Finished != "" {
				if latestFinishedTargetRun == nil || runFinishedLater(r, *latestFinishedTargetRun) {
					rCopy := r
					latestFinishedTargetRun = &rCopy
				}
			}
			rep.NewTargetDailyRuns = append(rep.NewTargetDailyRuns, stateDigestNewRunSummary{
				ID:                        r.ID,
				Period:                    r.Period,
				Finished:                  r.Finished,
				Digested:                  dig,
				DigestReplayed:            repCnt,
				DigestReplayedPriorPrompt: r.Counts["digest_replayed_prior_prompt"],
				DigestUnchanged:           unch,
				DigestUnparsedRequeued:    r.Counts["digest_unparsed_requeued"],
				DailySplitCalls:           r.Counts["daily_split_calls"],
				AnswerUnparsed:            r.Counts["answer_unparsed"],
				SegmentDenom:              denom,
				NewDigestRatio:            ratio,
			})
		}
	}
	if latestFinishedTargetRun != nil &&
		latestFinishedTargetRun.Counts["digest_replayed_prior_prompt"] > 0 &&
		after.TargetDay != "" &&
		after.PromptVersion != "" {
		stamp := after.TargetDay + "@" + after.PromptVersion
		if afterRerunsAddedSet[stamp] {
			addViol(stamp, "stamp_on_prior_prompt_day")
		}
	}

	netDelta := after.CorrectionsCount - before.CorrectionsCount
	rep.Corrections = stateDigestCorrectionsDiff{
		Before:                      before.CorrectionsCount,
		After:                       after.CorrectionsCount,
		NetDelta:                    netDelta,
		NewRunsSignalCorrectionsSum: newRunsSigSum,
		DeltaVsRunsDiff:             netDelta - newRunsSigSum,
		NewFinishedRunIDs:           newFinishedRunIDs,
	}

	// 5. Rejections diff (cold-tier hot-window guarded, report only).
	hotFrom := after.RejectionsHotWindowFrom
	if before.RejectionsHotWindowFrom > hotFrom {
		hotFrom = before.RejectionsHotWindowFrom
	}
	rejComp := before.RejectionsComparable && after.RejectionsComparable && after.TargetDay >= hotFrom
	rep.Rejections = stateDigestRejectionsDiff{
		Comparable:    rejComp,
		HotWindowFrom: hotFrom,
	}
	if !rejComp {
		rep.Rejections.Note = "target day precedes hot rejection window; not comparable"
	} else {
		bRej := map[stateDigestRejection]int{}
		aRej := map[stateDigestRejection]int{}
		for _, r := range before.Rejections {
			bRej[r]++
		}
		for _, r := range after.Rejections {
			aRej[r]++
		}
		for r, bc := range bRej {
			if ac := aRej[r]; bc > ac {
				diff := bc - ac
				if r.Class == "answer" && r.Code == "SCHEMA" {
					rep.Rejections.AnswerSchemaCleared += diff
				} else {
					rep.Rejections.OtherCleared += diff
				}
			}
		}
		for r, ac := range aRej {
			if bc := bRej[r]; ac > bc {
				rep.Rejections.Added += ac - bc
			}
		}
	}

	// 6. Signals refused diff (report only).
	bSigKeys := map[string]bool{}
	aSigKeys := map[string]bool{}
	for _, r := range before.Signals.Refused {
		bSigKeys[r.Key] = true
	}
	for _, r := range after.Signals.Refused {
		aSigKeys[r.Key] = true
	}
	var removedKeys, remainingKeys []string
	for k := range bSigKeys {
		if !aSigKeys[k] {
			removedKeys = append(removedKeys, k)
		}
	}
	for k := range aSigKeys {
		remainingKeys = append(remainingKeys, k)
	}
	slices.Sort(removedKeys)
	slices.Sort(remainingKeys)
	rep.SignalsRefused = stateDigestSignalsRefusedDiff{
		BeforeCount:    len(bSigKeys),
		AfterCount:     len(aSigKeys),
		RemovedCount:   len(removedKeys),
		RemainingCount: len(remainingKeys),
		RemovedKeys:    removedKeys,
		RemainingKeys:  remainingKeys,
	}

	// 7. Model routes 5-group delta (report only).
	if before.ExecDay != after.ExecDay {
		rep.ModelRoutesDelta = stateDigestModelRoutesDiff{
			Comparable: false,
			Note:       "exec_day differs between before and after digests",
		}
	} else if !before.ModelRoutes.Present && !after.ModelRoutes.Present {
		rep.ModelRoutesDelta = stateDigestModelRoutesDiff{
			Comparable: false,
			Note:       "model-routes.json absent in both digests",
		}
	} else {
		var bRerun, aRerun model.Cost
		if before.ModelRoutes.Rerun != nil {
			bRerun = *before.ModelRoutes.Rerun
		}
		if after.ModelRoutes.Rerun != nil {
			aRerun = *after.ModelRoutes.Rerun
		}
		rep.ModelRoutesDelta = stateDigestModelRoutesDiff{
			Comparable:            true,
			RerunCallsDelta:       aRerun.Calls - bRerun.Calls,
			RerunFellBackDelta:    aRerun.FellBack - bRerun.FellBack,
			RerunFailedDelta:      aRerun.Failed - bRerun.Failed,
			RerunInDelta:          aRerun.In - bRerun.In,
			RerunOutDelta:         aRerun.Out - bRerun.Out,
			RefusalsDelta:         diffStringIntMaps(before.ModelRoutes.Refusals, after.ModelRoutes.Refusals),
			UnreadableDelta:       diffStringIntMaps(before.ModelRoutes.Unreadable, after.ModelRoutes.Unreadable),
			RefusedFallbacksDelta: diffStringIntMaps(before.ModelRoutes.RefusedFallbacks, after.ModelRoutes.RefusedFallbacks),
			MissingRawDelta:       after.ModelRoutes.MissingRaw - before.ModelRoutes.MissingRaw,
		}
	}

	// 8. File metadata diff (report only).
	bFiles := map[string]stateDigestFileMeta{}
	aFiles := map[string]stateDigestFileMeta{}
	for _, f := range before.Files {
		bFiles[f.Name] = f
	}
	for _, f := range after.Files {
		aFiles[f.Name] = f
	}
	for _, name := range []string{"state.json", "signals.json", model.StatsFile} {
		bf, af := bFiles[name], aFiles[name]
		rep.FilesDiff = append(rep.FilesDiff, stateDigestFileDiff{
			Name:          name,
			BeforePresent: bf.Present,
			AfterPresent:  af.Present,
			SizeDelta:     af.Size - bf.Size,
			MtimeChanged:  bf.Present != af.Present || bf.MtimeUnixNs != af.MtimeUnixNs,
		})
	}

	slices.SortFunc(rep.Violations, func(a, b stateDigestViolation) int {
		if c := cmp.Compare(a.Rule, b.Rule); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	rep.OK = len(rep.Violations) == 0
	return rep
}

func loadStateDigestFile(path string) (*stateDigest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var dg stateDigest
	if err := json.Unmarshal(raw, &dg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", filepath.Base(path), err)
	}
	return &dg, nil
}

// stateDigestDiffCmdWithWriter loads both digest JSON files into memory, compares zero-regression
// invariants, writes the JSON diff report to stdout, and prints any violations (ID + rule only)
// to stderr before returning a non-zero error.
func stateDigestDiffCmdWithWriter(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("state-digest-diff", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var beforePath, afterPath string
	fs.StringVar(&beforePath, "before", "", "path to pre-run state-digest JSON file (required)")
	fs.StringVar(&afterPath, "after", "", "path to post-run state-digest JSON file (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if strings.TrimSpace(beforePath) == "" || strings.TrimSpace(afterPath) == "" {
		return errors.New("-before and -after are required")
	}
	before, err := loadStateDigestFile(beforePath)
	if err != nil {
		return fmt.Errorf("read -before: %w", err)
	}
	after, err := loadStateDigestFile(afterPath)
	if err != nil {
		return fmt.Errorf("read -after: %w", err)
	}
	rep := diffStateDigests(before, after)
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(rep); err != nil {
		return fmt.Errorf("encode diff report: %w", err)
	}
	if !rep.OK {
		for _, v := range rep.Violations {
			fmt.Fprintf(stderr, "violation: %s %s\n", v.ID, v.Rule)
		}
		return fmt.Errorf("state-digest-diff: %d violation(s)", len(rep.Violations))
	}
	return nil
}

func stateDigestDiffCmd(args []string) error {
	return stateDigestDiffCmdWithWriter(args, os.Stdout, os.Stderr)
}
