package analogy

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// AnalogyTraceRecord is one content-free audit trace entry written to
// <dataDir>/analogy/analogy-trace.jsonl for every tension_brief invocation.
// INVARIANT: Never stores raw fork text, user quotes, personal names, or bodies.
type AnalogyTraceRecord struct {
	TraceID                  string         `json:"trace_id"`
	RecordedAt               string         `json:"recorded_at"`
	Day                      string         `json:"day"`
	SessionHash              string         `json:"session_hash,omitempty"`
	Trigger                  string         `json:"trigger,omitempty"`
	Mode                     string         `json:"mode"`
	Domain                   string         `json:"domain"`
	Status                   string         `json:"status"`
	NoAnalogyReason          string         `json:"no_analogy_reason,omitempty"`
	Stage                    string         `json:"stage,omitempty"` // none | full_scan | coarse_rerank
	ActiveFramesTotal        int            `json:"active_frames_total"`
	CandidatesScanned        int            `json:"candidates_scanned"`
	CandidatesAfterCoarse    int            `json:"candidates_after_coarse"`
	CandidatesAfterNegFilter int            `json:"candidates_after_neg_filter"`
	GateEvaluated            int            `json:"gate_evaluated"`
	GatePassed               int            `json:"gate_passed"`
	GateRejected             int            `json:"gate_rejected"`
	MissingMismatchDropped   int            `json:"missing_mismatch_dropped"`
	NegTransferFiltered      int            `json:"neg_transfer_filtered"`
	DeliveredCount           int            `json:"delivered_count"`
	DeliveredFrameIDs        []string       `json:"delivered_frame_ids,omitempty"`
	PairedRulerIDs           []string       `json:"paired_ruler_ids,omitempty"`
	BareRulerCount           int            `json:"bare_ruler_count"`
	ConflictPairsCount       int            `json:"conflict_pairs_count"`
	EvidenceGapsCount        int            `json:"evidence_gaps_count"`
	Bytes                    int            `json:"bytes"`
	SummaryFieldLeak         bool           `json:"summary_field_leak"`
	LatencyMS                int64          `json:"latency_ms"`
	ModelCallsByID           map[string]int `json:"model_calls_by_id,omitempty"`
	ForbiddenGPTCalls        int            `json:"forbidden_gpt_calls,omitempty"`
	ForbiddenGPTBlocked      int            `json:"forbidden_gpt_blocked,omitempty"`
	InTokens                 int            `json:"in_tokens,omitempty"`
	OutTokens                int            `json:"out_tokens,omitempty"`
	Warnings                 []string       `json:"warnings,omitempty"`
}

// AnalogyDailyMetric is one content-free per-day Frame/Ruler derivation metric
// record persisted in <dataDir>/analogy/metrics-daily.jsonl.
type AnalogyDailyMetric struct {
	Day                   string         `json:"day"`
	RecordedAt            string         `json:"recorded_at"`
	Mode                  string         `json:"mode"`
	FramesAttempted       int            `json:"frames_attempted"`
	FramesAccepted        int            `json:"frames_accepted"`
	BoilerplateRejected   int            `json:"boilerplate_rejected"`
	EntityLeakBlocked     int            `json:"entity_leak_blocked"`
	HealthDomainBlocked   int            `json:"health_domain_blocked"`
	HardConstraintBlocked int            `json:"hard_constraint_blocked"`
	PrivacyBlocked        int            `json:"privacy_blocked"`
	RulersInduced         int            `json:"rulers_induced"`
	RulersPrimedExcluded  int            `json:"rulers_primed_excluded"`
	ModelCallsByID        map[string]int `json:"model_calls_by_id,omitempty"`
	ForbiddenGPTCalls     int            `json:"forbidden_gpt_calls,omitempty"`
	ForbiddenGPTBlocked   int            `json:"forbidden_gpt_blocked,omitempty"`
	TokensIn              int            `json:"tokens_in,omitempty"`
	TokensOut             int            `json:"tokens_out,omitempty"`
}

// DeterministicTraceID constructs a short content-free trace identifier
// ("at-YYYYMMDD-<12hex>") without embedding raw user text.
func DeterministicTraceID(now time.Time, sessionID, domain, fork string) string {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	dayCompact := now.UTC().Format("20060102")
	h := sha256.New()
	_, _ = h.Write([]byte(now.UTC().Format(time.RFC3339Nano)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strings.TrimSpace(sessionID)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strings.TrimSpace(domain)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strings.TrimSpace(fork)))
	return "at-" + dayCompact + "-" + hex.EncodeToString(h.Sum(nil)[:6])
}

// HashSessionID returns a short content-free SHA-256 prefix of sessionID for trace correlation.
func HashSessionID(sessionID string) string {
	return hashSessionID(sessionID)
}

func hashSessionID(sessionID string) string {
	s := strings.TrimSpace(sessionID)
	if s == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

// AppendTrace acquires analogy.lock and appends one content-free trace record
// to <dataDir>/analogy/analogy-trace.jsonl (directory 0700, file 0600).
func AppendTrace(dataDir string, rec AnalogyTraceRecord) error {
	if strings.TrimSpace(dataDir) == "" {
		return nil
	}
	rel, err := AcquireFileLock(dataDir)
	if err != nil {
		return err
	}
	defer rel()
	return AppendTraceLocked(dataDir, rec)
}

// AppendTraceNonBlocking attempts to append one content-free trace record using
// a non-blocking try-lock on analogy.lock so online tension_brief calls never
// block on concurrent writers (CLI, feedback, ForgetSources). When the lock is
// busy it returns (false, nil) and skips persisting this trace record.
func AppendTraceNonBlocking(dataDir string, rec AnalogyTraceRecord) (bool, error) {
	if strings.TrimSpace(dataDir) == "" {
		return false, nil
	}
	rel, ok, err := TryAcquireFileLock(dataDir)
	if err != nil || !ok {
		return false, err
	}
	defer rel()
	if err := AppendTraceLocked(dataDir, rec); err != nil {
		return false, err
	}
	return true, nil
}

// AppendTraceLocked appends one content-free trace line to analogy-trace.jsonl.
// Caller MUST hold analogy.lock.
func AppendTraceLocked(dataDir string, rec AnalogyTraceRecord) error {
	sub := StoreDir(dataDir)
	if sub == "" {
		return errors.New("analogy store dir is empty")
	}
	if err := os.MkdirAll(sub, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(sub, 0o700)
	return appendJSONLineLocked(sub, AnalogyTraceFile, rec)
}

// LoadTracesReadOnly reads analogy-trace.jsonl without locking or mutating disk.
// Returns (records, hasCorruptLines, err).
func LoadTracesReadOnly(dataDir string) ([]AnalogyTraceRecord, bool, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, false, nil
	}
	return loadTracesFileReadOnly(AnalogyTracePath(dataDir))
}

func loadTracesFileReadOnly(path string) ([]AnalogyTraceRecord, bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()

	br := bufio.NewReaderSize(f, 32*1024)
	var out []AnalogyTraceRecord
	hasCorrupt := false
	for {
		line, rerr := readRawLineBounded(br, maxFrameLineBytes)
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var rec AnalogyTraceRecord
			if uerr := json.Unmarshal(trimmed, &rec); uerr != nil {
				hasCorrupt = true
			} else {
				out = append(out, rec)
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return out, true, rerr
		}
	}
	return out, hasCorrupt, nil
}

// AppendDailyMetricLocked appends one content-free daily derivation metric line
// to <dataDir>/analogy/metrics-daily.jsonl. Caller MUST hold analogy.lock.
func AppendDailyMetricLocked(dataDir string, rec AnalogyDailyMetric) error {
	sub := StoreDir(dataDir)
	if sub == "" {
		return errors.New("analogy store dir is empty")
	}
	if err := os.MkdirAll(sub, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(sub, 0o700)
	return appendJSONLineLocked(sub, MetricsDailyFile, rec)
}

// LoadDailyMetricsReadOnly reads analogy/metrics-daily.jsonl without locking or writing.
func LoadDailyMetricsReadOnly(dataDir string) ([]AnalogyDailyMetric, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, nil
	}
	f, err := os.Open(MetricsDailyPath(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var out []AnalogyDailyMetric
	br := bufio.NewReaderSize(f, 32*1024)
	for {
		line, rerr := readRawLineBounded(br, maxFrameLineBytes)
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var m AnalogyDailyMetric
			if uerr := json.Unmarshal(trimmed, &m); uerr == nil {
				out = append(out, m)
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return out, rerr
		}
	}
	return out, nil
}

// purgeTracesForFramesLocked removes trace references to forgotten frame IDs
// from analogy-trace.jsonl while preserving zero-hit zero-write semantics.
// Caller MUST hold analogy.lock.
func purgeTracesForFramesLocked(dataDir string, removedFrameIDs map[string]bool) (int, error) {
	if len(removedFrameIDs) == 0 {
		return 0, nil
	}
	recs, hasCorrupt, err := loadTracesFileReadOnly(AnalogyTracePath(dataDir))
	if err != nil {
		return 0, err
	}
	if len(recs) == 0 && !hasCorrupt {
		return 0, nil
	}
	hits := 0
	kept := make([]AnalogyTraceRecord, 0, len(recs))
	for _, r := range recs {
		var cleanIDs []string
		matched := false
		for _, fid := range r.DeliveredFrameIDs {
			if removedFrameIDs[fid] {
				matched = true
				continue
			}
			cleanIDs = append(cleanIDs, fid)
		}
		if matched {
			hits++
			r.DeliveredFrameIDs = cleanIDs
			r.DeliveredCount = len(cleanIDs)
		}
		kept = append(kept, r)
	}
	if hits == 0 {
		return 0, nil
	}
	var buf bytes.Buffer
	for _, r := range kept {
		b, merr := json.Marshal(r)
		if merr != nil {
			return 0, merr
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	if err := writeBytesAtomic(StoreDir(dataDir), AnalogyTraceFile, buf.Bytes()); err != nil {
		return 0, err
	}
	return hits, nil
}

func appendJSONLineLocked(subDir, filename string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal %s line: %w", filename, err)
	}
	b = append(b, '\n')
	fp := filepath.Join(subDir, filename)
	file, err := os.OpenFile(fp, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open %s: %w", filename, err)
	}
	_ = file.Chmod(0o600)
	if _, err := file.Write(b); err != nil {
		_ = file.Close()
		return fmt.Errorf("write %s: %w", filename, err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("sync %s: %w", filename, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close %s: %w", filename, err)
	}
	syncDir(subDir)
	return nil
}
