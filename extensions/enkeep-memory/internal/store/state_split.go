package store

// Split state layout (schema 3).
//
// A large state.json is split into a slim hot core plus per-domain sidecars in the data directory, so that a small
// change rewrites only what changed and nothing has to rewrite every table at once:
//
//	state.json                       hot core: entries (evidence cut to one representative row) and small metadata
//	split-manifest.json              schema_version, per-file bytes/records/sha256, the migration baseline
//	evidence/hot-evidence-gen-N.*    complete evidence of entries with several rows (evidence_sidecar.go)
//	ledger/graph.json                State.Graph
//	ledger/seen-sessions.json        State.SeenSessions active in the last SeenSessionsHotDays, State.SessionHistory
//	ledger/seen-sessions-archive.json  older State.SeenSessions
//	ledger/triage-cache.json         State.Triage (tags older than TriageKeepDays are not kept)
//	ledger/kb-projects.json          State.Exits.Projects
//	ledger/dirty-recordings.json     State.DirtyRecordings (also written alone by kb.changed, without state.json)
//	ledger/digs.jsonl                State.Digs
//	ledger/entry-corrections.jsonl   State.Corrections (not the settle corrections.jsonl beside state.json)
//	ledger/applied.jsonl             State.Applied
//	ledger/admitted.jsonl            State.Admitted
//	ledger/runs-index.json           State.Runs; inline report bodies in archive/run-reports/<run id>.md
//	ledger/epochs.json               State.ForgetEpoch, ForgottenSources, AuthoritativeReadEpochs
//
// Everything is loaded back into the same in-memory State on open, so readers see exactly what a single-file state
// gave them. A split state.json carries min_reader_version 3 (a binary that predates the layout refuses it rather
// than lose the tables it cannot see) and a split_core mark naming the evidence generation and length it was written
// against. state-rehydrate merges everything back into one state.json readable by such a binary.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

const (
	// SplitManifestName is the split layout's manifest beside state.json.
	SplitManifestName = "split-manifest.json"
	// SplitSchemaVersion is the layout's schema version.
	SplitSchemaVersion = 3
	// SplitV3ReaderVersion is the min_reader_version of v3 split directories whose rejections,
	// proposals, digests, and telemetry lived inline in state.json alongside inline entries.
	SplitV3ReaderVersion = 3
	// SplitLegacyReaderVersion aliases SplitV3ReaderVersion for earlier callers and tests.
	SplitLegacyReaderVersion = SplitV3ReaderVersion
	// SplitV4ReaderVersion is the min_reader_version of v4 split directories whose four
	// historical ledger sidecars are externalized while entries stay inline in state.json.
	SplitV4ReaderVersion = 4
	// SplitReaderVersion is the current split reader version (v5): hot entries and
	// MemberSummary projections are sharded into entries/ with EKIX sparse binary indexes,
	// leaving state.json as a slim control core.
	SplitReaderVersion = 5
	// LedgerDirName is the directory of the per-domain ledger sidecars.
	LedgerDirName = "ledger"
	// SeenSessionsHotDays: sessions last active within these days stay in ledger/seen-sessions.json.
	SeenSessionsHotDays = 30
	// TriageKeepDays: triage tags older than these days are not written (they are reused for a week at most).
	TriageKeepDays = 14

	splitCoreMarkKey             = "split_core"
	splitPendingStateName        = ".split-pending-state.json"
	splitPendingManifestName     = ".split-pending-manifest.json"
	splitPrevManifestName        = ".split-prev-manifest.json"
	splitPrevFilesDirName        = ".split-prev-files"
	rehydratePendingStateName    = ".rehydrate-pending-state.json"
	rehydratePendingManifestName = ".rehydrate-pending-manifest.json"
	splitBackupPrefix            = "state.json.bak-pre-split-"
	splitRunReportExt            = ".md"
	historyStagedRelPath         = "history/staged-entries.jsonl"
)

// Ledger sidecar files, relative to the data directory.
const (
	LedgerGraphFile           = "ledger/graph.json"
	LedgerSeenSessionsFile    = "ledger/seen-sessions.json"
	LedgerSeenArchiveFile     = "ledger/seen-sessions-archive.json"
	LedgerTriageFile          = "ledger/triage-cache.json"
	LedgerKBProjectsFile      = "ledger/kb-projects.json"
	LedgerDirtyRecordingsFile = "ledger/dirty-recordings.json"
	LedgerDigsFile            = "ledger/digs.jsonl"
	LedgerCorrectionsFile     = "ledger/entry-corrections.jsonl"
	LedgerAppliedFile         = "ledger/applied.jsonl"
	LedgerAdmittedFile        = "ledger/admitted.jsonl"
	LedgerRunsIndexFile       = "ledger/runs-index.json"
	LedgerEpochsFile          = "ledger/epochs.json"
	LedgerRejectionsFile      = "ledger/rejections.jsonl"
	LedgerProposalsFile       = "ledger/proposals.json"
	LedgerDigestsFile         = "ledger/digests.json"
	LedgerTelemetryFile       = "ledger/telemetry.json"
)

// SplitManifest is split-manifest.json.
type SplitManifest struct {
	SchemaVersion    int                  `json:"schema_version"`
	MinReaderVersion int                  `json:"min_reader_version"`
	CreatedAt        string               `json:"created_at"`
	UpdatedAt        string               `json:"updated_at"`
	Seq              uint64               `json:"seq"`
	Evidence         SplitEvidenceRef     `json:"evidence"`
	HotEntries       SplitEntriesRef      `json:"hot_entries,omitempty"`
	MemberSummaries  SplitEntriesRef      `json:"member_summaries,omitempty"`
	Files            map[string]SplitFile `json:"files"`
	Baseline         *SplitFingerprint    `json:"baseline,omitempty"`
}

// SplitEntriesRef describes one sharded entries sidecar (hot entries or member summaries) and its
// EKIX sparse binary index as of the last save.
type SplitEntriesRef struct {
	Gen           int    `json:"gen"`
	Bytes         int64  `json:"bytes"`
	SortedBytes   int64  `json:"sorted_bytes,omitempty"`
	SortedRecords int    `json:"sorted_records,omitempty"`
	SortedSHA256  string `json:"sorted_sha256,omitempty"`
	IndexBytes    int64  `json:"index_bytes,omitempty"`
	IndexSHA256   string `json:"index_sha256,omitempty"`
	Records       int    `json:"records"`
	Entries       int    `json:"entries"`
}

// SplitFile describes one ledger sidecar as of the last save that wrote it. (kb.changed rewrites
// ledger/dirty-recordings.json alone between saves; its row catches up at the next save that writes the manifest.)
type SplitFile struct {
	Bytes   int64  `json:"bytes"`
	Records int    `json:"records"`
	SHA256  string `json:"sha256"`
}

// SplitEvidenceRef describes the evidence sidecar as of the last save.
type SplitEvidenceRef struct {
	Gen          int    `json:"gen"`
	Bytes        int64  `json:"bytes"`
	Records      int    `json:"records"`
	Entries      int    `json:"entries"`
	SortedSHA256 string `json:"sorted_sha256,omitempty"`
}

// splitCoreMark is written into a split state.json (key splitCoreMarkKey) and read back by decodeStateStream.
type splitCoreMark struct {
	Schema               int    `json:"schema"`
	Seq                  uint64 `json:"seq"`
	BaseMinReaderVersion int    `json:"base_min_reader_version,omitempty"`
	EvidenceGen          int    `json:"evidence_gen"`
	EvidenceBytes        int64  `json:"evidence_bytes"`
	EvidenceEntries      int    `json:"evidence_entries"`
	EntriesGen           int    `json:"entries_gen,omitempty"`
	EntriesBytes         int64  `json:"entries_bytes,omitempty"`
	EntriesCount         int    `json:"entries_count,omitempty"`
	MemberSummaryGen     int    `json:"member_summary_gen,omitempty"`
	MemberSummaryBytes   int64  `json:"member_summary_bytes,omitempty"`
	MemberSummaryCount   int    `json:"member_summary_count,omitempty"`
}

// SplitFingerprint is what migration and rehydration compare: every entry (with its complete evidence), every
// ledger domain and the rest of the state, as hashes and counts only.
type SplitFingerprint struct {
	Entries           int               `json:"entries"`
	LiveEntries       int               `json:"live_entries"`
	NonHistoryEntries int               `json:"non_history_entries"`
	EvidenceRows      int               `json:"evidence_rows"`
	EntriesSHA256     string            `json:"entries_sha256"`
	LiveEntriesSHA256 string            `json:"live_entries_sha256"`
	CoreSHA256        string            `json:"core_sha256"`
	Ledger            map[string]string `json:"ledger"`
	GraphNodes        int               `json:"graph_nodes"`
	SeenSessions      int               `json:"seen_sessions"`
	Triage            int               `json:"triage"`
	KBProjects        int               `json:"kb_projects"`
	DirtyRecordings   int               `json:"dirty_recordings"`
	Digs              int               `json:"digs"`
	Corrections       int               `json:"corrections"`
	Applied           int               `json:"applied"`
	AdmittedDays      int               `json:"admitted_days"`
	Runs              int               `json:"runs"`
	Rejections        int               `json:"rejections,omitempty"`
	Proposals         int               `json:"proposals,omitempty"`
	Digests           int               `json:"digests,omitempty"`
	Usage             int               `json:"usage,omitempty"`
	FunnelDays        int               `json:"funnel_days,omitempty"`
	SampleWeeks       int               `json:"sample_weeks,omitempty"`
	Readings          int               `json:"readings,omitempty"`
	SpeakerChecks     int               `json:"speaker_checks,omitempty"`
}

// Diff lists the fingerprint fields that differ between f and g ("" when they are equal).
func (f *SplitFingerprint) Diff(g *SplitFingerprint) string {
	if f == nil || g == nil {
		if f == g {
			return ""
		}
		return "missing fingerprint"
	}
	var out []string
	cmp := func(name string, a, b any) {
		if a != b {
			out = append(out, fmt.Sprintf("%s %v != %v", name, a, b))
		}
	}
	cmp("entries", f.Entries, g.Entries)
	cmp("live_entries", f.LiveEntries, g.LiveEntries)
	cmp("non_history_entries", f.NonHistoryEntries, g.NonHistoryEntries)
	cmp("evidence_rows", f.EvidenceRows, g.EvidenceRows)
	cmp("entries_sha256", f.EntriesSHA256, g.EntriesSHA256)
	cmp("live_entries_sha256", f.LiveEntriesSHA256, g.LiveEntriesSHA256)
	cmp("core_sha256", f.CoreSHA256, g.CoreSHA256)
	keys := make([]string, 0, len(f.Ledger)+len(g.Ledger))
	for k := range f.Ledger {
		keys = append(keys, k)
	}
	for k := range g.Ledger {
		if _, ok := f.Ledger[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		cmp(k, f.Ledger[k], g.Ledger[k])
	}
	return strings.Join(out, "; ")
}

// ledgerDomain is one ledger sidecar: how it is encoded from a state and decoded back into one.
type ledgerDomain struct {
	file         string
	jsonl        bool
	optionalInV3 bool // absent in earlier schema-3 manifests (data lived inline in state.json)
	encode       func(src *State, now time.Time) ([]byte, int, error)
	decode       func(b []byte, dst *State, dir string) error
}

type telemetryFile struct {
	Usage         []*Usage             `json:"usage,omitempty"`
	Funnel        map[string]Funnel    `json:"funnel,omitempty"`
	Samples       map[string][]string  `json:"samples,omitempty"`
	Readings      []entry.Reading      `json:"readings,omitempty"`
	SpeakerChecks []entry.SpeakerCheck `json:"speaker_checks,omitempty"`
}

type seenSessionsFile struct {
	SeenSessions   map[string]*SeenSession `json:"seen_sessions,omitempty"`
	SessionHistory map[string]*HistoryRead `json:"session_history,omitempty"`
}

type kbProjectsFile = KBProjectsFile

type admittedLine struct {
	Day   string   `json:"day"`
	Units []string `json:"units"`
}

type runsIndexFile struct {
	Runs []*Run `json:"runs"`
	// Inline names the runs whose report body was moved to archive/run-reports/<id>.md by the split (they are read
	// back into Run.Report on load); runs archived earlier by compaction keep an empty Report as before.
	Inline []string `json:"inline,omitempty"`
}

type epochsFile struct {
	ForgetEpoch             uint64            `json:"forget_epoch,omitempty"`
	ForgottenSources        map[string]uint64 `json:"forgotten_sources,omitempty"`
	AuthoritativeReadEpochs map[string]uint64 `json:"authoritative_read_epochs,omitempty"`
}

func seenSessionHot(v *SeenSession, cutoff string) bool {
	return v == nil || v.Last == "" || v.Last >= cutoff
}

func splitDayCutoff(now time.Time, days int) string {
	return now.UTC().AddDate(0, 0, -days).Format("2006-01-02")
}

func encodeSeenSessions(src *State, now time.Time, hot bool) ([]byte, int, error) {
	cutoff := splitDayCutoff(now, SeenSessionsHotDays)
	f := seenSessionsFile{SeenSessions: map[string]*SeenSession{}}
	for k, v := range src.SeenSessions {
		if seenSessionHot(v, cutoff) == hot {
			f.SeenSessions[k] = v
		}
	}
	if hot {
		f.SessionHistory = src.SessionHistory
	}
	b, err := encodeJSONValue(&f)
	return b, len(f.SeenSessions) + len(f.SessionHistory), err
}

func decodeSeenSessions(b []byte, dst *State) error {
	var f seenSessionsFile
	if err := json.Unmarshal(b, &f); err != nil {
		return err
	}
	if len(f.SeenSessions) > 0 {
		if dst.SeenSessions == nil {
			dst.SeenSessions = make(map[string]*SeenSession, len(f.SeenSessions))
		}
		maps.Copy(dst.SeenSessions, f.SeenSessions)
	}
	if len(f.SessionHistory) > 0 {
		dst.SessionHistory = f.SessionHistory
	}
	return nil
}

func triageKept(v *TriageTag, cutoff string) bool {
	return v == nil || len(v.At) < 10 || v.At[:10] >= cutoff
}

// ledgerDomains are the ledger sidecars written by every split save (dirty recordings are handled apart, since
// kb.changed also writes them without a save).
var ledgerDomains = []ledgerDomain{
	{
		file: LedgerGraphFile,
		encode: func(src *State, _ time.Time) ([]byte, int, error) {
			n := 0
			if src.Graph != nil {
				n = len(src.Graph.Nodes) + len(src.Graph.Assertions)
			}
			b, err := encodeJSONValue(src.Graph)
			return b, n, err
		},
		decode: func(b []byte, dst *State, _ string) error {
			var g *Graph
			if err := json.Unmarshal(b, &g); err != nil {
				return err
			}
			dst.Graph = g
			return nil
		},
	},
	{
		file: LedgerSeenSessionsFile,
		encode: func(src *State, now time.Time) ([]byte, int, error) {
			return encodeSeenSessions(src, now, true)
		},
		decode: func(b []byte, dst *State, _ string) error { return decodeSeenSessions(b, dst) },
	},
	{
		file: LedgerSeenArchiveFile,
		encode: func(src *State, now time.Time) ([]byte, int, error) {
			return encodeSeenSessions(src, now, false)
		},
		decode: func(b []byte, dst *State, _ string) error { return decodeSeenSessions(b, dst) },
	},
	{
		file: LedgerTriageFile,
		encode: func(src *State, now time.Time) ([]byte, int, error) {
			cutoff := splitDayCutoff(now, TriageKeepDays)
			kept := make(map[string]*TriageTag, len(src.Triage))
			for k, v := range src.Triage {
				if triageKept(v, cutoff) {
					kept[k] = v
				}
			}
			b, err := encodeJSONValue(kept)
			return b, len(kept), err
		},
		decode: func(b []byte, dst *State, _ string) error {
			var m map[string]*TriageTag
			if err := json.Unmarshal(b, &m); err != nil {
				return err
			}
			dst.Triage = m
			return nil
		},
	},
	{
		file: LedgerKBProjectsFile,
		encode: func(src *State, _ time.Time) ([]byte, int, error) {
			var f kbProjectsFile
			if src.Exits != nil {
				f.Projects = src.Exits.Projects
			}
			b, err := encodeJSONValue(&f)
			return b, len(f.Projects), err
		},
		decode: func(b []byte, dst *State, _ string) error {
			var f kbProjectsFile
			if err := json.Unmarshal(b, &f); err != nil {
				return err
			}
			if f.Projects == nil && dst.Exits == nil {
				return nil
			}
			if dst.Exits == nil {
				dst.Exits = &entry.Exits{}
			}
			dst.Exits.Projects = entry.SealKBProjects(f.Projects)
			return nil
		},
	},
	{
		file:  LedgerDigsFile,
		jsonl: true,
		encode: func(src *State, _ time.Time) ([]byte, int, error) {
			return encodeJSONLines(src.Digs)
		},
		decode: func(b []byte, dst *State, _ string) error {
			v, err := decodeJSONLines[entry.Dig](b)
			dst.Digs = v
			return err
		},
	},
	{
		file:  LedgerCorrectionsFile,
		jsonl: true,
		encode: func(src *State, _ time.Time) ([]byte, int, error) {
			return encodeJSONLines(src.Corrections)
		},
		decode: func(b []byte, dst *State, _ string) error {
			v, err := decodeJSONLines[entry.Correction](b)
			dst.Corrections = v
			return err
		},
	},
	{
		file:  LedgerAppliedFile,
		jsonl: true,
		encode: func(src *State, _ time.Time) ([]byte, int, error) {
			return encodeJSONLines(src.Applied)
		},
		decode: func(b []byte, dst *State, _ string) error {
			v, err := decodeJSONLines[*Applied](b)
			dst.Applied = v
			return err
		},
	},
	{
		file:  LedgerAdmittedFile,
		jsonl: true,
		encode: func(src *State, _ time.Time) ([]byte, int, error) {
			days := make([]string, 0, len(src.Admitted))
			for d := range src.Admitted {
				days = append(days, d)
			}
			sort.Strings(days)
			lines := make([]admittedLine, 0, len(days))
			for _, d := range days {
				lines = append(lines, admittedLine{Day: d, Units: src.Admitted[d]})
			}
			return encodeJSONLines(lines)
		},
		decode: func(b []byte, dst *State, _ string) error {
			lines, err := decodeJSONLines[admittedLine](b)
			if err != nil {
				return err
			}
			if len(lines) == 0 {
				return nil
			}
			if dst.Admitted == nil {
				dst.Admitted = make(map[string][]string, len(lines))
			}
			for _, l := range lines {
				dst.Admitted[l.Day] = l.Units
			}
			return nil
		},
	},
	{
		file: LedgerRunsIndexFile,
		encode: func(src *State, _ time.Time) ([]byte, int, error) {
			f := runsIndexFile{}
			if src.Runs != nil {
				f.Runs = make([]*Run, len(src.Runs))
				seen := map[string]bool{}
				for i, r := range src.Runs {
					if r != nil && r.Report != "" && safeRunReportID(r.ID) && !seen[r.ID] {
						seen[r.ID] = true
						rc := *r
						rc.Report = ""
						f.Runs[i] = &rc
						f.Inline = append(f.Inline, r.ID)
						continue
					}
					f.Runs[i] = r
				}
			}
			b, err := encodeJSONValue(&f)
			return b, len(f.Runs), err
		},
		decode: func(b []byte, dst *State, dir string) error {
			var f runsIndexFile
			if err := json.Unmarshal(b, &f); err != nil {
				return err
			}
			inline := make(map[string]bool, len(f.Inline))
			for _, id := range f.Inline {
				inline[id] = true
			}
			for _, r := range f.Runs {
				if r == nil || !inline[r.ID] || !safeRunReportID(r.ID) {
					continue
				}
				body, err := os.ReadFile(filepath.Join(dir, "archive", "run-reports", r.ID+splitRunReportExt))
				if err != nil {
					return fmt.Errorf("run report %s: %w", r.ID, err)
				}
				r.Report = string(body)
				inline[r.ID] = false // only the first run of an id was moved
			}
			dst.Runs = f.Runs
			return nil
		},
	},
	{
		file: LedgerEpochsFile,
		encode: func(src *State, _ time.Time) ([]byte, int, error) {
			return encodeEpochs(src)
		},
		decode: func(b []byte, dst *State, _ string) error {
			var f epochsFile
			if err := json.Unmarshal(b, &f); err != nil {
				return err
			}
			dst.ForgetEpoch = f.ForgetEpoch
			dst.ForgottenSources = f.ForgottenSources
			dst.AuthoritativeReadEpochs = f.AuthoritativeReadEpochs
			return nil
		},
	},
	{
		file:         LedgerRejectionsFile,
		jsonl:        true,
		optionalInV3: true,
		encode: func(src *State, _ time.Time) ([]byte, int, error) {
			return encodeJSONLines(src.Rejections)
		},
		decode: func(b []byte, dst *State, _ string) error {
			v, err := decodeJSONLines[Rejection](b)
			dst.Rejections = v
			return err
		},
	},
	{
		file:         LedgerProposalsFile,
		optionalInV3: true,
		encode: func(src *State, _ time.Time) ([]byte, int, error) {
			props := src.Proposals
			if len(props) == 0 {
				props = nil
			}
			b, err := encodeJSONValue(props)
			return b, len(props), err
		},
		decode: func(b []byte, dst *State, _ string) error {
			var v []*Proposal
			if err := json.Unmarshal(b, &v); err != nil {
				return err
			}
			if len(v) == 0 {
				v = nil
			}
			dst.Proposals = v
			return nil
		},
	},
	{
		file:         LedgerDigestsFile,
		optionalInV3: true,
		encode: func(src *State, _ time.Time) ([]byte, int, error) {
			m := src.Digests
			if m == nil {
				m = map[string]*Digest{}
			}
			b, err := encodeJSONValue(m)
			return b, len(m), err
		},
		decode: func(b []byte, dst *State, _ string) error {
			var m map[string]*Digest
			if err := json.Unmarshal(b, &m); err != nil {
				return err
			}
			if m == nil {
				m = map[string]*Digest{}
			}
			dst.Digests = m
			return nil
		},
	},
	{
		file:         LedgerTelemetryFile,
		optionalInV3: true,
		encode: func(src *State, _ time.Time) ([]byte, int, error) {
			f := telemetryFile{
				Usage:         src.Usage,
				Funnel:        src.Funnel,
				Samples:       src.Samples,
				Readings:      src.Readings,
				SpeakerChecks: src.SpeakerChecks,
			}
			n := len(f.Usage) + len(f.Funnel) + len(f.Samples) + len(f.Readings) + len(f.SpeakerChecks)
			b, err := encodeJSONValue(&f)
			return b, n, err
		},
		decode: func(b []byte, dst *State, _ string) error {
			var f telemetryFile
			if err := json.Unmarshal(b, &f); err != nil {
				return err
			}
			dst.Usage = f.Usage
			dst.Funnel = f.Funnel
			if dst.Funnel == nil {
				dst.Funnel = map[string]Funnel{}
			}
			dst.Samples = f.Samples
			if dst.Samples == nil {
				dst.Samples = map[string][]string{}
			}
			dst.Readings = f.Readings
			dst.SpeakerChecks = f.SpeakerChecks
			dst.captureLatestFunnel()
			return nil
		},
	},
}

func encodeEpochs(src *State) ([]byte, int, error) {
	f := epochsFile{ForgetEpoch: src.ForgetEpoch, ForgottenSources: src.ForgottenSources, AuthoritativeReadEpochs: src.AuthoritativeReadEpochs}
	b, err := encodeJSONValue(&f)
	return b, len(f.ForgottenSources) + len(f.AuthoritativeReadEpochs), err
}

func epochsDomain() ledgerDomain {
	for _, d := range ledgerDomains {
		if d.file == LedgerEpochsFile {
			return d
		}
	}
	panic("state split: no epochs domain")
}

func safeRunReportID(id string) bool {
	return id != "" && id != "." && id != ".." && filepath.Base(id) == id && !strings.ContainsAny(id, `/\`)
}

// encodeJSONValue encodes v as encoding/json does (map keys sorted), without HTML escaping, newline-terminated.
func encodeJSONValue(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// encodeJSONLines encodes items one JSON value per line.
func encodeJSONLines[T any](items []T) ([]byte, int, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for i := range items {
		if err := enc.Encode(&items[i]); err != nil {
			return nil, 0, err
		}
	}
	return buf.Bytes(), len(items), nil
}

// decodeJSONLines decodes one value per newline-terminated line. A last line without its newline (a crashed
// append) is ignored; an undecodable complete line is an error. No lines decode to nil.
func decodeJSONLines[T any](b []byte) ([]T, error) {
	var out []T
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			break // torn tail
		}
		line := bytes.TrimSpace(b[:i])
		b = b[i+1:]
		if len(line) == 0 {
			continue
		}
		var v T
		if err := json.Unmarshal(line, &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func splitSHA256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func splitPath(dir, rel string) string {
	return filepath.Join(dir, filepath.FromSlash(rel))
}

// clearV3LedgerFields removes only the v3 ledger domains from a persisted core view, keeping
// the four v4 domains (rejections, proposals, digests, telemetry) inline for v3 downgrade.
func clearV3LedgerFields(cp *State) {
	cp.Graph = nil
	cp.SeenSessions = nil
	cp.SessionHistory = nil
	cp.Triage = nil
	if cp.Exits != nil {
		ex := *cp.Exits
		ex.Projects = nil
		if ex.Files == nil {
			ex.Files = map[string]*entry.ExitFile{}
		}
		cp.Exits = &ex
	}
	cp.DirtyRecordings = nil
	cp.Digs = nil
	cp.Corrections = nil
	cp.Applied = nil
	cp.Admitted = nil
	cp.Runs = nil
	cp.ForgetEpoch = 0
	cp.ForgottenSources = nil
	cp.AuthoritativeReadEpochs = nil
}

// clearLedgerFields removes the ledger domains from a persisted core view (cp must be a copy of the state).
func clearLedgerFields(cp *State) {
	clearV3LedgerFields(cp)
	cp.Rejections = nil
	cp.Proposals = nil
	cp.Digests = nil
	cp.Usage = nil
	cp.Funnel = nil
	cp.Samples = nil
	cp.Readings = nil
	cp.SpeakerChecks = nil
}

// shareLedgerState references src's ledger domains (for a save made entirely under the store's lock).
func shareLedgerState(src *State) *State {
	return shareLedgerStateFiltered(src, nil)
}

func shareLedgerStateFiltered(src *State, loaded map[string]bool) *State {
	want := func(file string) bool { return loaded == nil || loaded[file] }
	out := &State{}
	if want(LedgerGraphFile) {
		out.Graph = src.Graph
	}
	if want(LedgerSeenSessionsFile) || want(LedgerSeenArchiveFile) {
		out.SeenSessions = src.SeenSessions
		out.SessionHistory = src.SessionHistory
	}
	if want(LedgerTriageFile) {
		out.Triage = src.Triage
	}
	if want(LedgerKBProjectsFile) && src.Exits != nil {
		out.Exits = &entry.Exits{Projects: src.Exits.Projects}
	}
	if want(LedgerDigsFile) {
		out.Digs = src.Digs
	}
	if want(LedgerCorrectionsFile) {
		out.Corrections = src.Corrections
	}
	if want(LedgerAppliedFile) {
		out.Applied = src.Applied
	}
	if want(LedgerAdmittedFile) {
		out.Admitted = src.Admitted
	}
	if want(LedgerRunsIndexFile) {
		out.Runs = src.Runs
	}
	if want(LedgerEpochsFile) {
		out.ForgetEpoch = src.ForgetEpoch
		out.ForgottenSources = src.ForgottenSources
		out.AuthoritativeReadEpochs = src.AuthoritativeReadEpochs
	}
	if want(LedgerRejectionsFile) {
		out.Rejections = src.Rejections
	}
	if want(LedgerProposalsFile) {
		out.Proposals = src.Proposals
	}
	if want(LedgerDigestsFile) {
		out.Digests = src.Digests
	}
	if want(LedgerTelemetryFile) {
		out.Usage = src.Usage
		out.Funnel = src.Funnel
		out.Samples = src.Samples
		out.Readings = src.Readings
		out.SpeakerChecks = src.SpeakerChecks
	}
	return out
}

// cloneLedgerState copies src's ledger domains so they can be encoded after the store's lock is released. The
// graph is shared: the caller seals it and advances the copy-on-write generation, so MutateGraph clones it first.
func cloneLedgerState(src *State) *State {
	return cloneLedgerStateFiltered(src, nil)
}

func cloneLedgerStateFiltered(src *State, loaded map[string]bool) *State {
	want := func(file string) bool { return loaded == nil || loaded[file] }
	out := &State{}
	if want(LedgerGraphFile) {
		out.Graph = src.Graph
	}
	if want(LedgerEpochsFile) {
		out.ForgetEpoch = src.ForgetEpoch
		out.ForgottenSources = maps.Clone(src.ForgottenSources)
		out.AuthoritativeReadEpochs = maps.Clone(src.AuthoritativeReadEpochs)
	}
	if want(LedgerSeenSessionsFile) || want(LedgerSeenArchiveFile) {
		if src.SeenSessions != nil {
			out.SeenSessions = make(map[string]*SeenSession, len(src.SeenSessions))
			for k, v := range src.SeenSessions {
				if v != nil {
					c := *v
					v = &c
				}
				out.SeenSessions[k] = v
			}
		}
		if src.SessionHistory != nil {
			out.SessionHistory = make(map[string]*HistoryRead, len(src.SessionHistory))
			for k, v := range src.SessionHistory {
				if v != nil {
					c := *v
					c.Gaps = slices.Clone(v.Gaps)
					v = &c
				}
				out.SessionHistory[k] = v
			}
		}
	}
	if want(LedgerTriageFile) && src.Triage != nil {
		out.Triage = make(map[string]*TriageTag, len(src.Triage))
		for k, v := range src.Triage {
			if v != nil {
				c := *v
				v = &c
			}
			out.Triage[k] = v
		}
	}
	if want(LedgerKBProjectsFile) && src.Exits != nil {
		out.Exits = &entry.Exits{}
		if len(src.Exits.Projects) > 0 {
			// Projects is capacity-clipped immutable via entry.SealKBProjects; share zero-copy.
			out.Exits.Projects = slices.Clip(src.Exits.Projects)
		}
	}
	if want(LedgerDigsFile) && src.Digs != nil {
		out.Digs = make([]entry.Dig, len(src.Digs))
		for i, d := range src.Digs {
			d.Entries = slices.Clone(d.Entries)
			out.Digs[i] = d
		}
	}
	if want(LedgerCorrectionsFile) && src.Corrections != nil {
		out.Corrections = make([]entry.Correction, len(src.Corrections))
		for i, c := range src.Corrections {
			c.Verdicts = slices.Clone(c.Verdicts)
			out.Corrections[i] = c
		}
	}
	if want(LedgerAppliedFile) && src.Applied != nil {
		out.Applied = make([]*Applied, len(src.Applied))
		for i, ap := range src.Applied {
			if ap != nil {
				ac := *ap
				ac.Before = slices.Clone(ap.Before)
				ac.After = slices.Clone(ap.After)
				ac.Update = slices.Clone(ap.Update)
				ac.Free = slices.Clone(ap.Free)
				ap = &ac
			}
			out.Applied[i] = ap
		}
	}
	if want(LedgerAdmittedFile) && src.Admitted != nil {
		out.Admitted = make(map[string][]string, len(src.Admitted))
		for k, v := range src.Admitted {
			out.Admitted[k] = slices.Clone(v)
		}
	}
	if want(LedgerRunsIndexFile) && src.Runs != nil {
		out.Runs = make([]*Run, len(src.Runs))
		for i, r := range src.Runs {
			if r != nil {
				rc := *r
				rc.Counts = maps.Clone(r.Counts)
				rc.RecordingByKind = CloneRecordingByKind(r.RecordingByKind)
				rc.Notes = slices.Clone(r.Notes)
				rc.Refusals = slices.Clone(r.Refusals)
				r = &rc
			}
			out.Runs[i] = r
		}
	}
	if want(LedgerRejectionsFile) && src.Rejections != nil {
		out.Rejections = slices.Clone(src.Rejections)
	}
	if want(LedgerProposalsFile) && src.Proposals != nil {
		out.Proposals = cloneProposals(src.Proposals)
	}
	if want(LedgerDigestsFile) && src.Digests != nil {
		out.Digests = make(map[string]*Digest, len(src.Digests))
		for k, d := range src.Digests {
			if d != nil {
				dc := *d
				if len(d.Points) > 0 {
					dc.Points = make([]Point, len(d.Points))
					for i, pt := range d.Points {
						pt.Evidence = slices.Clone(pt.Evidence)
						dc.Points[i] = pt
					}
				}
				d = &dc
			}
			out.Digests[k] = d
		}
	}
	if want(LedgerTelemetryFile) {
		if src.Usage != nil {
			out.Usage = make([]*Usage, len(src.Usage))
			for i, u := range src.Usage {
				if u != nil {
					uc := *u
					u = &uc
				}
				out.Usage[i] = u
			}
		}
		if src.Funnel != nil {
			out.Funnel = make(map[string]Funnel, len(src.Funnel))
			for day, f := range src.Funnel {
				out.Funnel[day] = Funnel{
					Chats:          maps.Clone(f.Chats),
					Tokens:         maps.Clone(f.Tokens),
					Admitted:       f.Admitted,
					Sources:        maps.Clone(f.Sources),
					RecordingKinds: maps.Clone(f.RecordingKinds),
					Tiers:          maps.Clone(f.Tiers),
					TierTokens:     maps.Clone(f.TierTokens),
				}
			}
		}
		if src.Samples != nil {
			out.Samples = make(map[string][]string, len(src.Samples))
			for k, v := range src.Samples {
				out.Samples[k] = slices.Clone(v)
			}
		}
		if src.Readings != nil {
			out.Readings = slices.Clone(src.Readings)
		}
		if src.SpeakerChecks != nil {
			out.SpeakerChecks = make([]entry.SpeakerCheck, len(src.SpeakerChecks))
			for i, chk := range src.SpeakerChecks {
				if chk.Verdict != nil {
					vc := *chk.Verdict
					chk.Verdict = &vc
				}
				out.SpeakerChecks[i] = chk
			}
		}
	}
	return out
}

// splitRuntime is a split store's sidecar writer state; guarded by Store.saveMu.
type splitRuntime struct {
	dir              string
	man              *SplitManifest
	ev               *evidenceSidecar
	hot              *hotEntriesSidecar
	ms               *memberSummarySidecar
	sums             map[string]string    // ledger file -> sha256 of its committed content
	sizes            map[string]int64     // ledger file -> committed bytes
	files            map[string]SplitFile // ledger file -> manifest row
	domainSeq        map[string]uint64    // ledger file -> save sequence of its last write
	reportSums       map[string]string    // run id -> sha256 of the report body in archive/run-reports
	inlineRunReports map[string]bool      // run ids known to have externalized reports on disk (lazy Runs header mode)
	baseline         *SplitFingerprint
	// evScrubDone is the Store.evidenceScrubSeq the sidecars were last compacted for.
	evScrubDone uint64
	// graphPtr and graphRev are the sealed graph (and its revision) the graph file was last written from.
	graphPtr *Graph
	graphRev uint64
}

func newSplitRuntime(dir string) *splitRuntime {
	return &splitRuntime{
		dir:              dir,
		ev:               newEvidenceSidecar(dir),
		hot:              newHotEntriesSidecar(dir),
		ms:               newMemberSummarySidecar(dir),
		sums:             map[string]string{},
		sizes:            map[string]int64{},
		files:            map[string]SplitFile{},
		domainSeq:        map[string]uint64{},
		reportSums:       map[string]string{},
		inlineRunReports: map[string]bool{},
	}
}

type splitLoadOptions struct {
	lazyEvidence      bool
	lazyLedgers       bool
	lazyMemberSummary bool
	slimServeEntries  bool
	manifestPath      string
}

func decodeRunsIndexHeadersOnly(b []byte, dst *State) ([]string, error) {
	var f runsIndexFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	dst.Runs = f.Runs
	return f.Inline, nil
}

func encodeRunsIndexWithPreserved(runs []*Run, preservedInline map[string]bool) ([]byte, int, error) {
	f := runsIndexFile{}
	if runs != nil {
		f.Runs = make([]*Run, len(runs))
		seen := map[string]bool{}
		for i, r := range runs {
			if r != nil && safeRunReportID(r.ID) && !seen[r.ID] {
				if r.Report != "" {
					seen[r.ID] = true
					rc := *r
					rc.Report = ""
					f.Runs[i] = &rc
					f.Inline = append(f.Inline, r.ID)
					continue
				}
				if preservedInline[r.ID] {
					seen[r.ID] = true
					f.Runs[i] = r
					f.Inline = append(f.Inline, r.ID)
					continue
				}
			}
			f.Runs[i] = r
		}
	}
	b, err := encodeJSONValue(&f)
	return b, len(f.Runs), err
}

// SplitManifestExists reports whether dir has a split-manifest.json.
func SplitManifestExists(dir string) bool {
	if dir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, SplitManifestName))
	return err == nil
}

// ReadSplitManifest reads dir's split-manifest.json (nil, nil when there is none).
func ReadSplitManifest(dir string) (*SplitManifest, error) {
	return readSplitManifestPath(filepath.Join(dir, SplitManifestName))
}

func readSplitManifestPath(path string) (*SplitManifest, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m SplitManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return &m, nil
}

// StateFileIsSplit reports whether the state.json at path is a split core: its last key is the split mark (a quote
// inside a JSON string is escaped, so the byte sequence below only occurs as a key). Only the file's tail is read.
func StateFileIsSplit(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return false, err
	}
	const tailBytes = 4096
	off := max(fi.Size()-tailBytes, 0)
	buf := make([]byte, fi.Size()-off)
	if _, err := f.ReadAt(buf, off); err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	return bytes.Contains(buf, []byte(`"`+splitCoreMarkKey+`":`)), nil
}

// StartupStateBytes is how much state Open reads from dir: state.json, plus, in the split layout, the ledger and
// evidence sidecars it hydrates (the memory guard sizes its startup allowance from it). 0 when there is no state.json.
func StartupStateBytes(dir string) int64 {
	fi, err := os.Stat(filepath.Join(dir, "state.json"))
	if err != nil {
		return 0
	}
	total := fi.Size()
	if split, err := StateFileIsSplit(filepath.Join(dir, "state.json")); err != nil || !split {
		return total
	}
	for _, sub := range []string{LedgerDirName, EvidenceDirName, EntriesDirName} {
		ents, err := os.ReadDir(filepath.Join(dir, sub))
		if err != nil {
			continue
		}
		for _, de := range ents {
			if de.IsDir() || !strings.HasSuffix(de.Name(), ".json") && !strings.HasSuffix(de.Name(), ".jsonl") {
				continue
			}
			if info, err := de.Info(); err == nil {
				total += info.Size()
			}
		}
	}
	return total
}

func isSupportedSplitReaderVersion(v int) bool {
	return v == SplitV3ReaderVersion || v == SplitV4ReaderVersion || v == SplitReaderVersion
}

func validateSplitVersionMatch(coreVersion, manVersion int) error {
	if !isSupportedSplitReaderVersion(coreVersion) {
		return fmt.Errorf("state split: core min_reader_version %d is not supported (want %d, %d or %d)",
			coreVersion, SplitV3ReaderVersion, SplitV4ReaderVersion, SplitReaderVersion)
	}
	if !isSupportedSplitReaderVersion(manVersion) {
		return fmt.Errorf("state split: manifest min_reader_version %d is not supported (want %d, %d or %d)",
			manVersion, SplitV3ReaderVersion, SplitV4ReaderVersion, SplitReaderVersion)
	}
	if coreVersion != manVersion {
		return fmt.Errorf("state split: core min_reader_version %d requires manifest min_reader_version %d (got %d)",
			coreVersion, coreVersion, manVersion)
	}
	return nil
}

// checkStateReaderVersion accepts a state.json this binary can read: any single-file state up to
// CurrentReaderVersion, and a split state (min_reader_version SplitLegacyReaderVersion or
// SplitReaderVersion) that carries its mark and has its manifest beside it.
func checkStateReaderVersion(dir string, st *State) error {
	v := st.MinReaderVersion
	if v <= CurrentReaderVersion {
		return nil
	}
	if isSupportedSplitReaderVersion(v) {
		if st.splitMark == nil {
			return fmt.Errorf("state.json: min_reader_version %d without its %s mark", v, splitCoreMarkKey)
		}
		if !SplitManifestExists(dir) {
			return fmt.Errorf("state.json: min_reader_version %d requires %s beside it", v, SplitManifestName)
		}
		return nil
	}
	return fmt.Errorf("state.json: min_reader_version %d exceeds reader version %d (upgrade binary or run state-rehydrate with the newer binary)", v, SplitReaderVersion)
}

// isSplitState reports whether a decoded state.json is a split core.
func isSplitState(st *State) bool {
	return st != nil && isSupportedSplitReaderVersion(st.MinReaderVersion) && st.splitMark != nil
}

// loadSplitInto completes a decoded split core with its sidecars: every ledger domain, and the evidence (hydrated
// into the entries, or, with lazy, left on disk behind State.EntryEvidence). It restores the in-memory
// MinReaderVersion the core was written from.
func loadSplitInto(dir string, st *State, lazy bool) (*splitRuntime, error) {
	return loadSplitIntoWith(dir, st, splitLoadOptions{lazyEvidence: lazy})
}

func loadSplitIntoWith(dir string, st *State, opts splitLoadOptions) (*splitRuntime, error) {
	mark := st.splitMark
	if mark == nil {
		return nil, errors.New("state split: no split_core mark")
	}
	manPath := opts.manifestPath
	if manPath == "" {
		manPath = filepath.Join(dir, SplitManifestName)
	}
	man, err := readSplitManifestPath(manPath)
	if err != nil {
		return nil, err
	}
	if man == nil {
		return nil, fmt.Errorf("state split: %s is missing", SplitManifestName)
	}
	if man.SchemaVersion != SplitSchemaVersion || mark.Schema != SplitSchemaVersion {
		return nil, fmt.Errorf("state split: schema %d/%d is not supported (want %d)", man.SchemaVersion, mark.Schema, SplitSchemaVersion)
	}
	coreVersion := st.MinReaderVersion
	if err := validateSplitVersionMatch(coreVersion, man.MinReaderVersion); err != nil {
		return nil, err
	}
	rt := newSplitRuntime(dir)
	rt.man = man
	rt.baseline = man.Baseline
	for _, d := range ledgerDomains {
		row, inMan := man.Files[d.file]
		if !inMan && d.optionalInV3 && coreVersion == SplitV3ReaderVersion {
			// Seamless upgrade from an earlier v3 split state where this domain lived inline in state.json.
			// Keep the inline values decoded from state.json in memory; the next save/upgrade externalizes them.
			if d.file == LedgerTelemetryFile {
				st.captureLatestFunnel()
			}
			continue
		}
		if opts.lazyLedgers {
			if _, lazyDom := canonicalLedgerDomain(d.file); lazyDom && inMan {
				if _, err := os.Stat(splitPath(dir, d.file)); err != nil {
					return nil, fmt.Errorf("state split: %s: %w", d.file, err)
				}
				rt.sums[d.file] = row.SHA256
				rt.sizes[d.file] = row.Bytes
				rt.files[d.file] = row
				continue
			}
		}
		b, err := os.ReadFile(splitPath(dir, d.file))
		if err != nil {
			return nil, fmt.Errorf("state split: %s: %w", d.file, err)
		}
		if d.file == LedgerRunsIndexFile && opts.lazyLedgers {
			inlineIDs, derr := decodeRunsIndexHeadersOnly(b, st)
			if derr != nil {
				return nil, fmt.Errorf("state split: %s: %w", d.file, derr)
			}
			for _, id := range inlineIDs {
				if safeRunReportID(id) {
					rt.inlineRunReports[id] = true
				}
			}
		} else {
			if err := d.decode(b, st, dir); err != nil {
				return nil, fmt.Errorf("state split: %s: %w", d.file, err)
			}
		}
		sum := splitSHA256Hex(b)
		rt.sums[d.file] = sum
		rt.sizes[d.file] = int64(len(b))
		rt.files[d.file] = SplitFile{Bytes: int64(len(b)), Records: row.Records, SHA256: sum}
	}
	if _, err := mergeDirtyRecordingsFile(dir, st); err != nil {
		return nil, err
	}
	if row, ok := man.Files[LedgerDirtyRecordingsFile]; ok {
		rt.files[LedgerDirtyRecordingsFile] = row
	}
	seen := map[string]bool{}
	for _, r := range st.Runs {
		if r != nil && r.Report != "" && safeRunReportID(r.ID) && !seen[r.ID] {
			seen[r.ID] = true
			rt.reportSums[r.ID] = splitSHA256Hex([]byte(r.Report))
			rt.inlineRunReports[r.ID] = true
		}
	}

	// Reader version 5 loads hot entries and MemberSummary projections from entries/ sidecars;
	// v3 and v4 carry entries inline in state.json and must not reference entries/ generations.
	if coreVersion == SplitReaderVersion {
		if mark.EntriesGen <= 0 || mark.MemberSummaryGen <= 0 {
			return nil, fmt.Errorf("state split: v5 core missing entries/member_summary generations (%d/%d)",
				mark.EntriesGen, mark.MemberSummaryGen)
		}
		if len(st.Entries) > 0 {
			return nil, fmt.Errorf("state split: v5 state.json unexpectedly contains %d inline entries", len(st.Entries))
		}
		if mark.EntriesGen != man.HotEntries.Gen || mark.EntriesBytes != man.HotEntries.Bytes || mark.EntriesCount != man.HotEntries.Entries {
			return nil, fmt.Errorf("state split: core mark hot_entries (gen=%d bytes=%d count=%d) != manifest (gen=%d bytes=%d count=%d)",
				mark.EntriesGen, mark.EntriesBytes, mark.EntriesCount,
				man.HotEntries.Gen, man.HotEntries.Bytes, man.HotEntries.Entries)
		}
		if mark.MemberSummaryGen != man.MemberSummaries.Gen || mark.MemberSummaryBytes != man.MemberSummaries.Bytes || mark.MemberSummaryCount != man.MemberSummaries.Entries {
			return nil, fmt.Errorf("state split: core mark member_summaries (gen=%d bytes=%d count=%d) != manifest (gen=%d bytes=%d count=%d)",
				mark.MemberSummaryGen, mark.MemberSummaryBytes, mark.MemberSummaryCount,
				man.MemberSummaries.Gen, man.MemberSummaries.Bytes, man.MemberSummaries.Entries)
		}
		st.Entries = make(map[string]*entry.Entry, mark.EntriesCount)
		var coldLazyMap map[string]coldLazyMeta
		if opts.slimServeEntries {
			coldLazyMap = make(map[string]coldLazyMeta, mark.EntriesCount/2+16)
		}
		hs, err := loadHotEntriesSidecar(dir, man.HotEntries, mark.EntriesBytes, func(id string, e *entry.Entry) {
			if e == nil {
				return
			}
			st.Entries[id] = e
			if opts.slimServeEntries {
				e.SealFullTextPrivacyHints()
				if meta, stripped := stripEntryColdFieldsInPlace(e); stripped {
					coldLazyMap[id] = meta
				}
			}
		})
		if err != nil {
			return nil, err
		}
		if hs.liveEntries() != mark.EntriesCount {
			return nil, fmt.Errorf("state split: hot entries sidecar holds %d entries, state.json expects %d",
				hs.liveEntries(), mark.EntriesCount)
		}
		msMissing := 0
		var msLazyMap map[string]msLazyMeta
		if opts.lazyMemberSummary {
			msLazyMap = make(map[string]msLazyMeta, mark.MemberSummaryCount)
		}
		ms, err := loadMemberSummarySidecar(dir, man.MemberSummaries, mark.MemberSummaryBytes, func(id string, m *entry.MemberSummary) {
			e := st.Entries[id]
			if e == nil {
				msMissing++
				return
			}
			if opts.lazyMemberSummary {
				msLazyMap[id] = makeMSLazyMeta(e, m)
				return
			}
			e.MemberSummary = m
		})
		if err != nil {
			return nil, err
		}
		if msMissing > 0 {
			return nil, fmt.Errorf("state split: member summary sidecar names %d entries hot entries does not have", msMissing)
		}
		if ms.liveEntries() != mark.MemberSummaryCount {
			return nil, fmt.Errorf("state split: member summary sidecar holds %d entries, state.json expects %d",
				ms.liveEntries(), mark.MemberSummaryCount)
		}
		rt.hot = hs
		rt.ms = ms
		st.hotSidecar = hs
		st.msSidecar = ms
		if len(msLazyMap) > 0 {
			st.msLazy = msLazyMap
		}
		if len(coldLazyMap) > 0 {
			st.coldLazy = coldLazyMap
		}
	} else {
		if mark.EntriesGen != 0 || mark.MemberSummaryGen != 0 || man.HotEntries.Gen != 0 || man.MemberSummaries.Gen != 0 {
			return nil, fmt.Errorf("state split: v%d state unexpectedly references entries sidecars", coreVersion)
		}
		rt.hot = nil
		rt.ms = nil
		st.hotSidecar = nil
		st.msSidecar = nil
	}

	var lazyMeta map[string]lazyEvidenceMeta
	var quoteLookup entry.SessionHintLookup
	if opts.lazyEvidence {
		if len(st.SeenSessions) == 0 && !st.quoteHintsWarmed {
			tmp := &State{}
			for _, f := range []string{LedgerSeenSessionsFile, LedgerSeenArchiveFile} {
				if _, ok := man.Files[f]; ok {
					if b, rerr := os.ReadFile(splitPath(dir, f)); rerr == nil {
						_ = decodeSeenSessions(b, tmp)
					}
				}
			}
			if len(tmp.SeenSessions) > 0 {
				tmp.captureSeenSessionHotSummaries()
				st.ShareQuoteHintsFrom(tmp)
			}
		}
		lazyMeta, quoteLookup = map[string]lazyEvidenceMeta{}, st.QuoteHintLookup()
	}
	missing := 0
	visit := func(id string, ev []entry.Evidence) {
		e := st.Entries[id]
		if e == nil {
			missing++
			return
		}
		if opts.lazyEvidence {
			lazyMeta[id] = makeLazyEvidenceMeta(e, ev, quoteLookup)
			return
		}
		e.Evidence = ev
	}
	es, err := loadEvidenceSidecar(dir, mark.EvidenceGen, mark.EvidenceBytes, visit)
	if err != nil {
		return nil, err
	}
	if missing > 0 {
		return nil, fmt.Errorf("state split: evidence sidecar names %d entries state.json does not have", missing)
	}
	if es.liveEntries() != mark.EvidenceEntries {
		return nil, fmt.Errorf("state split: evidence sidecar holds %d entries, state.json expects %d", es.liveEntries(), mark.EvidenceEntries)
	}
	rt.ev = es
	st.evSidecar = es
	if opts.lazyEvidence {
		st.evLazy = lazyMeta
	}
	if st.transient == nil {
		st.transient = &serveTransientCache{}
	}
	st.ensureReadCacheLocked()
	st.wireReadCacheToSidecars()
	st.MinReaderVersion = mark.BaseMinReaderVersion
	st.splitMark = nil
	return rt, nil
}

// mergeDirtyRecordingsFile unions ledger/dirty-recordings.json (if any) into st.DirtyRecordings. It returns the
// file's bytes (nil when absent).
func mergeDirtyRecordingsFile(dir string, st *State) ([]byte, error) {
	if dir == "" {
		return nil, nil
	}
	return mergeDirtyRecordingsFilePath(splitPath(dir, LedgerDirtyRecordingsFile), st)
}

func mergeDirtyRecordingsFilePath(path string, st *State) ([]byte, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", LedgerDirtyRecordingsFile, err)
	}
	if len(m) > 0 {
		if st.DirtyRecordings == nil {
			st.DirtyRecordings = make(map[string]string, len(m))
		}
		for k, v := range m {
			if _, ok := st.DirtyRecordings[k]; !ok {
				st.DirtyRecordings[k] = v
			}
		}
	}
	return b, nil
}

// backupSplitPrevManifest atomically saves dir/split-manifest.json into .split-prev-manifest.json
// and syncs dir before any cross-version manifest swap, so a crash between replacing the manifest
// and replacing state.json can roll back deterministically on the next writable Open().
func backupSplitPrevManifest(dir string) error {
	raw, err := os.ReadFile(filepath.Join(dir, SplitManifestName))
	if err != nil {
		return err
	}
	if err := writeAtomic(filepath.Join(dir, splitPrevManifestName), raw); err != nil {
		return err
	}
	return SyncDir(dir)
}

// restoreSplitPrevManifest atomically moves .split-prev-manifest.json back onto split-manifest.json.
func restoreSplitPrevManifest(dir string) error {
	prevPath := filepath.Join(dir, splitPrevManifestName)
	manPath := filepath.Join(dir, SplitManifestName)
	if err := os.Rename(prevPath, manPath); err != nil {
		return err
	}
	_ = SyncDir(dir)
	return nil
}

// backupSplitPrevFiles copies the pre-upgrade on-disk files for every staged relative path into
// dir/.split-prev-files/<rel> before staged files are renamed into place.
func backupSplitPrevFiles(dir string, staged map[string]string) error {
	if len(staged) == 0 {
		return nil
	}
	prevRoot := filepath.Join(dir, splitPrevFilesDirName)
	_ = os.RemoveAll(prevRoot)
	for rel := range staged {
		src := splitPath(dir, rel)
		raw, err := os.ReadFile(src)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		dst := filepath.Join(prevRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		if err := writeAtomic(dst, raw); err != nil {
			return err
		}
	}
	return SyncDir(dir)
}

// restoreSplitPrevFiles atomically restores every backed-up file under dir/.split-prev-files/ back
// to its original path under dir and removes the backup directory.
func restoreSplitPrevFiles(dir string) error {
	prevRoot := filepath.Join(dir, splitPrevFilesDirName)
	if _, err := os.Stat(prevRoot); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	var firstErr error
	err := filepath.WalkDir(prevRoot, func(path string, d os.DirEntry, werr error) error {
		if werr != nil || d.IsDir() {
			return werr
		}
		rel, rerr := filepath.Rel(prevRoot, path)
		if rerr != nil {
			return rerr
		}
		dst := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			return nil
		}
		if err := os.Rename(path, dst); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			return nil
		}
		_ = SyncDir(filepath.Dir(dst))
		return nil
	})
	if err != nil && firstErr == nil {
		firstErr = err
	}
	if firstErr == nil {
		_ = os.RemoveAll(prevRoot)
		_ = SyncDir(dir)
	}
	return firstErr
}

func splitStateMatchesManifest(st *State, man *SplitManifest) bool {
	if !isSplitState(st) || man == nil || st.splitMark == nil {
		return false
	}
	mark := st.splitMark
	if st.MinReaderVersion != man.MinReaderVersion {
		return false
	}
	if mark.Schema != man.SchemaVersion || mark.Seq > man.Seq {
		return false
	}
	if mark.EvidenceGen != man.Evidence.Gen || mark.EvidenceBytes != man.Evidence.Bytes {
		return false
	}
	if man.MinReaderVersion == SplitReaderVersion {
		if mark.EntriesGen != man.HotEntries.Gen || mark.EntriesBytes != man.HotEntries.Bytes || mark.EntriesCount != man.HotEntries.Entries {
			return false
		}
		if mark.MemberSummaryGen != man.MemberSummaries.Gen || mark.MemberSummaryBytes != man.MemberSummaries.Bytes || mark.MemberSummaryCount != man.MemberSummaries.Entries {
			return false
		}
	}
	return true
}

// removeStagedUpgradeFiles deletes leftover ledger/*.split-upgrade-pending staging files.
func removeStagedUpgradeFiles(dir string) {
	matches, err := filepath.Glob(filepath.Join(dir, LedgerDirName, "*.split-upgrade-pending"))
	if err != nil {
		return
	}
	for _, m := range matches {
		if fi, serr := os.Stat(m); serr == nil && !fi.IsDir() {
			_ = os.Remove(m)
		}
	}
}

// recoverPrevSplitManifest runs during writable loadStateLocked() before version validation.
// If a previous swap or steady-state save crashed after writing .split-prev-manifest.json (and any
// staged ledger files) but before replacing state.json, the authentic .split-prev-manifest.json
// credential rolls the manifest (and any .split-prev-files backups) back to match state.json.
// Without a matching .split-prev-manifest.json credential, any core/manifest mismatch is left
// untouched and strictly rejected by loadSplitIntoWith / validateSplitVersionMatch.
func recoverPrevSplitManifest(dir string, st *State) error {
	if dir == "" {
		return nil
	}
	prevManPath := filepath.Join(dir, splitPrevManifestName)
	prevMan, err := readSplitManifestPath(prevManPath)
	if err != nil || prevMan == nil {
		return nil
	}
	curMan, _ := ReadSplitManifest(dir)
	// Check prevMan BEFORE curMan: if a cross-version swap crashed after overwriting ledger/*
	// from staged files but before replacing split-manifest.json, curMan still equals prevMan,
	// so checking curMan first would falsely treat the swap as committed and discard .split-prev-files.
	// Every committed save/upgrade advances Seq (and/or MinReaderVersion) in state.json, so a
	// committed state.json never matches prevMan.
	if splitStateMatchesManifest(st, prevMan) {
		if err := restoreSplitPrevFiles(dir); err != nil {
			return fmt.Errorf("state split: recover previous sidecars: %w", err)
		}
		if err := restoreSplitPrevManifest(dir); err != nil {
			return fmt.Errorf("state split: recover previous manifest: %w", err)
		}
		removeStagedUpgradeFiles(dir)
		if prevMan.MinReaderVersion < SplitReaderVersion {
			_ = os.Remove(filepath.Join(dir, splitPendingStateName))
			_ = os.Remove(filepath.Join(dir, splitPendingManifestName))
			_ = os.RemoveAll(filepath.Join(dir, EntriesDirName))
		}
		_ = SyncDir(dir)
		return nil
	}
	if splitStateMatchesManifest(st, curMan) {
		_ = os.Remove(prevManPath)
		_ = os.RemoveAll(filepath.Join(dir, splitPrevFilesDirName))
		removeStagedUpgradeFiles(dir)
		_ = SyncDir(dir)
	}
	return nil
}

// attachSidecarsForRead completes a state decoded by an offline reader: a split core gets its sidecars (evidence
// hydrated unless lazy), a single-file state gets the dirty recordings kb.changed recorded beside it.
func attachSidecarsForRead(dir string, st *State, lazy bool) error {
	return attachSidecarsForReadOptions(dir, st, lazy, false)
}

func attachSidecarsForReadOptions(dir string, st *State, lazy, lazyLedgers bool) error {
	if isSplitState(st) {
		_, err := loadSplitIntoWith(dir, st, splitLoadOptions{lazyEvidence: lazy, lazyLedgers: lazyLedgers})
		return err
	}
	_, err := mergeDirtyRecordingsFile(dir, st)
	return err
}

// writeDomainFile writes one ledger sidecar when its content changed: an append when only lines were added to a
// JSONL file, otherwise an atomic rewrite. It reports whether anything was written.
func (rt *splitRuntime) writeDomainFile(d ledgerDomain, b []byte, records int) (bool, error) {
	sum := splitSHA256Hex(b)
	if prev, ok := rt.sums[d.file]; ok && prev == sum {
		return false, nil
	}
	path := splitPath(rt.dir, d.file)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false, err
	}
	prevSize := rt.sizes[d.file]
	appended := false
	if d.jsonl && prevSize > 0 && int64(len(b)) > prevSize && splitSHA256Hex(b[:prevSize]) == rt.sums[d.file] {
		if err := appendFileSync(path, prevSize, b[prevSize:]); err == nil {
			appended = true
		}
	}
	if !appended {
		if err := writeAtomic(path, b); err != nil {
			return false, err
		}
	}
	rt.sums[d.file] = sum
	rt.sizes[d.file] = int64(len(b))
	rt.files[d.file] = SplitFile{Bytes: int64(len(b)), Records: records, SHA256: sum}
	return true, nil
}

// appendFileSync appends suffix to path after cutting it back to want bytes (a crashed append's torn tail), then
// fsyncs.
func appendFileSync(path string, want int64, suffix []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	if fi.Size() < want {
		f.Close()
		return fmt.Errorf("%s is shorter than its committed length", filepath.Base(path))
	}
	if fi.Size() != want {
		if err := f.Truncate(want); err != nil {
			f.Close()
			return err
		}
	}
	if _, err := f.Seek(want, io.SeekStart); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(suffix); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// writeRunReports writes the inline report bodies the runs index moves out, before the index names them.
func (rt *splitRuntime) writeRunReports(runs []*Run) error {
	seen := map[string]bool{}
	dir := filepath.Join(rt.dir, "archive", "run-reports")
	for _, r := range runs {
		if r == nil || r.Report == "" || !safeRunReportID(r.ID) || seen[r.ID] {
			continue
		}
		seen[r.ID] = true
		sum := splitSHA256Hex([]byte(r.Report))
		if rt.reportSums[r.ID] == sum {
			continue
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if err := writeAtomic(filepath.Join(dir, r.ID+splitRunReportExt), []byte(r.Report)); err != nil {
			return err
		}
		rt.reportSums[r.ID] = sum
	}
	return nil
}

// writeManifest atomically rewrites split-manifest.json from the runtime's current rows.
func (rt *splitRuntime) writeManifest(now time.Time, seq uint64) error {
	return rt.writeManifestPath(now, seq, filepath.Join(rt.dir, SplitManifestName))
}

func (rt *splitRuntime) writeManifestPath(now time.Time, seq uint64, path string) error {
	ts := now.UTC().Format(time.RFC3339)
	man := &SplitManifest{SchemaVersion: SplitSchemaVersion, MinReaderVersion: SplitReaderVersion, CreatedAt: ts}
	if rt.man != nil {
		if rt.man.CreatedAt != "" {
			man.CreatedAt = rt.man.CreatedAt
		}
		if seq <= rt.man.Seq {
			seq = rt.man.Seq + 1
		}
	}
	man.UpdatedAt = ts
	man.Seq = seq
	man.Files = maps.Clone(rt.files)
	man.Baseline = rt.baseline
	if rt.ev != nil {
		man.Evidence = SplitEvidenceRef{Gen: rt.ev.gen, Bytes: rt.ev.size, Records: rt.ev.records,
			Entries: rt.ev.liveEntries(), SortedSHA256: rt.ev.sortedSHA}
	}
	if rt.hot != nil && rt.hot.gen > 0 {
		man.HotEntries = rt.hot.ref()
	}
	if rt.ms != nil && rt.ms.gen > 0 {
		man.MemberSummaries = rt.ms.ref()
	}
	b, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		return err
	}
	if err := writeAtomic(path, append(b, '\n')); err != nil {
		return err
	}
	rt.man = man
	return nil
}

// writeManifestLedgerRowUpdate atomically updates a single ledger file row in split-manifest.json
// by cloning the last committed rt.man. It preserves MinReaderVersion, CreatedAt, Baseline,
// Evidence, HotEntries, MemberSummaries, and all other committed Files rows so out-of-band ledger
// updates never bump a v3/v4 manifest to v5 or leak uncommitted sidecars after a rolled-back save.
func (rt *splitRuntime) writeManifestLedgerRowUpdate(now time.Time, seq uint64, rel string, row SplitFile) error {
	return rt.writeManifestLedgerRowUpdatePath(now, seq, rel, row, filepath.Join(rt.dir, SplitManifestName))
}

func (rt *splitRuntime) writeManifestLedgerRowUpdatePath(now time.Time, seq uint64, rel string, row SplitFile, path string) error {
	if rt == nil || rt.man == nil {
		return nil
	}
	man := *rt.man
	man.UpdatedAt = now.UTC().Format(time.RFC3339)
	if seq > man.Seq {
		man.Seq = seq
	}
	man.Files = maps.Clone(rt.man.Files)
	if man.Files == nil {
		man.Files = map[string]SplitFile{}
	}
	man.Files[rel] = row
	b, err := json.MarshalIndent(&man, "", "  ")
	if err != nil {
		return err
	}
	if err := writeAtomic(path, append(b, '\n')); err != nil {
		return err
	}
	rt.man = &man
	return nil
}

// writeSidecars brings every sidecar to the snapshot: evidence, hot entries, member summaries,
// run reports, ledger domains, dirty recordings, and the manifest when anything changed.
// With force every file is written (migration).
func (rt *splitRuntime) writeSidecars(p *SaveSnapshot, force bool) (bool, error) {
	return rt.writeSidecarsToManifestCtx(nil, p, force, "", nil)
}

func (rt *splitRuntime) writeSidecarsCtx(ctx context.Context, p *SaveSnapshot, force bool) (bool, error) {
	return rt.writeSidecarsToManifestCtx(ctx, p, force, "", nil)
}

func (rt *splitRuntime) writeSidecarsToManifestCtx(ctx context.Context, p *SaveSnapshot, force bool, manifestPath string, upgradeStaged map[string]string) (bool, error) {
	if err := ctxErr(ctx); err != nil {
		return false, err
	}
	changed := force
	// After a forget or a secret redaction the superseded records must not stay in the sidecars:
	// compact evidence, hot entries, and member summaries (and encode every record in case a scrub
	// changed one in place).
	scrub := p.st.evidenceScrubSeq.Load()
	compactNow := force || scrub > rt.evScrubDone
	d, err := rt.ev.diffCtx(ctx, p.entries, p.frozen, p.evLazy, compactNow)
	if err != nil {
		return false, err
	}
	gen0, size0 := rt.ev.gen, rt.ev.size
	if upgradeStaged != nil {
		// Never mutate or append to an existing pre-upgrade evidence generation before swap commits.
		// If anything changed (or no gen exists), compact into a brand-new generation so abort leaves
		// the pre-upgrade evidence file byte-for-byte untouched.
		if len(d.lines) > 0 || compactNow || rt.ev.gen == 0 {
			if err := rt.ev.applyCtx(ctx, d, p.entries, p.evLazy, true); err != nil {
				return false, err
			}
		}
	} else {
		if err := rt.ev.applyCtx(ctx, d, p.entries, p.evLazy, compactNow); err != nil {
			return false, err
		}
	}
	if rt.ev.gen != gen0 || rt.ev.size != size0 {
		changed = true
	}

	if rt.hot == nil {
		rt.hot = newHotEntriesSidecar(rt.dir)
	}
	hGen0, hSize0 := rt.hot.gen, rt.hot.size
	if compactNow || rt.hot.gen == 0 {
		if err := rt.hot.compactDirectCtx(ctx, p.entries, p.frozen, p.evLazy, p.coldLazy); err != nil {
			return false, err
		}
	} else {
		hd, err := rt.hot.diffCtx(ctx, p.entries, p.frozen, p.evLazy, p.coldLazy, false)
		if err != nil {
			return false, err
		}
		if err := rt.hot.applyCtx(ctx, hd, p.entries, p.evLazy, p.coldLazy, false); err != nil {
			return false, err
		}
	}
	if rt.hot.gen != hGen0 || rt.hot.size != hSize0 {
		changed = true
	}

	if rt.ms == nil {
		rt.ms = newMemberSummarySidecar(rt.dir)
	}
	mGen0, mSize0 := rt.ms.gen, rt.ms.size
	if compactNow || rt.ms.gen == 0 {
		if err := rt.ms.compactDirectCtx(ctx, p.entries, p.frozen, p.msLazy); err != nil {
			return false, err
		}
	} else {
		md, err := rt.ms.diffCtx(ctx, p.entries, p.frozen, p.msLazy, false)
		if err != nil {
			return false, err
		}
		if err := rt.ms.applyCtx(ctx, md, p.entries, p.msLazy, false); err != nil {
			return false, err
		}
	}
	if rt.ms.gen != mGen0 || rt.ms.size != mSize0 {
		changed = true
	}

	if compactNow && scrub > rt.evScrubDone {
		rt.evScrubDone = scrub
	}
	if p.ledger != nil {
		if err := ctxErr(ctx); err != nil {
			return false, err
		}
		if err := rt.writeRunReports(p.ledger.Runs); err != nil {
			return false, err
		}
		for _, r := range p.ledger.Runs {
			if r != nil && r.Report != "" && safeRunReportID(r.ID) {
				rt.inlineRunReports[r.ID] = true
			}
		}
		for _, dom := range ledgerDomains {
			if err := ctxErr(ctx); err != nil {
				return false, err
			}
			// Safety invariant: never overwrite an unloaded ledger domain's sidecar with empty
			// in-memory state; preserve its existing manifest metadata and checksum untouched.
			if !force && p.loadedLedgers != nil && !p.loadedLedgers[dom.file] {
				continue
			}
			if p.seq < rt.domainSeq[dom.file] {
				continue // written later by a newer, out-of-band save (SaveEpochsOnly)
			}
			if force {
				delete(rt.sums, dom.file)
				delete(rt.sizes, dom.file)
			}
			var graphRev uint64
			var graphSealed bool
			if dom.file == LedgerGraphFile {
				graphRev, graphSealed = p.ledger.Graph.SnapshotToken()
				// A sealed graph is never changed in place (MutateGraph clones it), so the same sealed graph at the
				// same revision is what the file already holds.
				if !force && graphSealed && p.ledger.Graph == rt.graphPtr && graphRev == rt.graphRev {
					continue
				}
				rt.graphPtr = nil
			}
			var (
				b []byte
				n int
			)
			if dom.file == LedgerRunsIndexFile && len(rt.inlineRunReports) > 0 {
				b, n, err = encodeRunsIndexWithPreserved(p.ledger.Runs, rt.inlineRunReports)
			} else {
				b, n, err = dom.encode(p.ledger, p.now)
			}
			if err != nil {
				return false, fmt.Errorf("state split: encode %s: %w", dom.file, err)
			}
			if dom.file == LedgerKBProjectsFile {
				if p.st.stagedKBCache != nil {
					b = mergeKBProjectsCachePreservingUnchanged(rt.dir, b, p.st.stagedKBCache)
				} else {
					b = preserveKBProjectsCacheOnSave(rt.dir, b)
				}
			}
			var c bool
			if upgradeStaged != nil {
				target := splitPath(rt.dir, dom.file)
				sum := splitSHA256Hex(b)
				if _, statErr := os.Stat(target); statErr == nil {
					// Pre-upgrade file exists on disk: never overwrite it before swap verification passes.
					if rt.sums[dom.file] == sum && rt.sizes[dom.file] == int64(len(b)) {
						rt.files[dom.file] = SplitFile{Bytes: int64(len(b)), SHA256: sum, Records: n}
						c = false
					} else {
						staged := target + ".split-upgrade-pending"
						if err := writeAtomic(staged, b); err != nil {
							return false, fmt.Errorf("state split: stage %s: %w", dom.file, err)
						}
						upgradeStaged[dom.file] = staged
						rt.sums[dom.file] = sum
						rt.sizes[dom.file] = int64(len(b))
						rt.files[dom.file] = SplitFile{Bytes: int64(len(b)), SHA256: sum, Records: n}
						c = true
					}
				} else {
					c, err = rt.writeDomainFile(dom, b, n)
					if err != nil {
						return false, fmt.Errorf("state split: write %s: %w", dom.file, err)
					}
				}
			} else {
				c, err = rt.writeDomainFile(dom, b, n)
				if err != nil {
					return false, fmt.Errorf("state split: write %s: %w", dom.file, err)
				}
			}
			if dom.file == LedgerKBProjectsFile && p.st.stagedKBCache != nil && upgradeStaged == nil {
				p.st.stagedKBCache = nil // written (or already identical): Stage 5 consumed it
			}
			if c {
				changed = true
				rt.domainSeq[dom.file] = p.seq
			}
			if dom.file == LedgerGraphFile && graphSealed && p.ledger.Graph != nil {
				rt.graphPtr, rt.graphRev = p.ledger.Graph, graphRev
			}
		}
	}
	if err := ctxErr(ctx); err != nil {
		return false, err
	}
	var (
		row SplitFile
		c   bool
	)
	if upgradeStaged != nil {
		dirtyTarget := splitPath(rt.dir, LedgerDirtyRecordingsFile)
		if _, statErr := os.Stat(dirtyTarget); statErr == nil {
			union, _ := p.st.dirtyRecordingsUnionWithSeq()
			db, derr := encodeJSONValue(dirtyOrEmpty(union))
			if derr != nil {
				return false, fmt.Errorf("state split: encode %s: %w", LedgerDirtyRecordingsFile, derr)
			}
			sum := splitSHA256Hex(db)
			row = SplitFile{Bytes: int64(len(db)), SHA256: sum, Records: len(union)}
			if existing, ok := rt.files[LedgerDirtyRecordingsFile]; !ok || existing.SHA256 != sum || existing.Bytes != row.Bytes {
				staged := dirtyTarget + ".split-upgrade-pending"
				if err := writeAtomic(staged, db); err != nil {
					return false, fmt.Errorf("state split: stage %s: %w", LedgerDirtyRecordingsFile, err)
				}
				upgradeStaged[LedgerDirtyRecordingsFile] = staged
				c = true
			}
		} else {
			row, c, err = p.st.writeDirtyRecordingsFromSnapshot(p, true)
			if err != nil {
				return false, err
			}
		}
	} else {
		row, c, err = p.st.writeDirtyRecordingsFromSnapshot(p, true)
		if err != nil {
			return false, err
		}
	}
	if c || rt.files[LedgerDirtyRecordingsFile] != row {
		rt.files[LedgerDirtyRecordingsFile] = row
		changed = true
	}
	manifestStale := rt.man == nil ||
		rt.man.MinReaderVersion != SplitReaderVersion ||
		rt.man.Evidence.Gen != rt.ev.gen ||
		rt.man.Evidence.Bytes != rt.ev.size ||
		rt.man.Evidence.Records != rt.ev.records ||
		rt.man.Evidence.Entries != rt.ev.liveEntries() ||
		rt.man.Evidence.SortedSHA256 != rt.ev.sortedSHA ||
		rt.man.HotEntries != rt.hot.ref() ||
		rt.man.MemberSummaries != rt.ms.ref()
	if !manifestStale {
		if len(rt.man.Files) != len(rt.files) {
			manifestStale = true
		} else {
			for k, frow := range rt.files {
				if rt.man.Files[k] != frow {
					manifestStale = true
					break
				}
			}
		}
	}
	if changed || manifestStale || manifestPath != "" {
		if p.st != nil && p.st.BeforeManifestWriteHook != nil {
			if err := p.st.BeforeManifestWriteHook(); err != nil {
				return false, err
			}
		}
		if manifestPath == "" {
			backedUp := false
			if rt.man != nil && SplitManifestExists(rt.dir) {
				if err := backupSplitPrevManifest(rt.dir); err != nil {
					return false, fmt.Errorf("state split: backup previous manifest: %w", err)
				}
				backedUp = true
			}
			if err := rt.writeManifest(p.now, p.seq); err != nil {
				return backedUp, err
			}
			return backedUp, nil
		}
		if err := rt.writeManifestPath(p.now, p.seq, manifestPath); err != nil {
			return false, err
		}
		return false, nil
	}
	return false, nil
}

// historyOnlyEntry reports whether every evidence row of e is from the history backfill.
func historyOnlyEntry(e *entry.Entry) bool {
	if e == nil || len(e.Evidence) == 0 {
		return false
	}
	for _, ev := range e.Evidence {
		if ev.Era != entry.EraHistory {
			return false
		}
	}
	return true
}

// ComputeSplitFingerprint hashes st's entries (with their complete evidence, as State.EntryEvidence returns it), its
// ledger domains (as of now, which selects the hot sessions and the kept triage tags) and the rest of its fields.
// dirty is the dirty-recording set to count (st.DirtyRecordings when nil).
func ComputeSplitFingerprint(st *State, now time.Time, dirty map[string]string) (*SplitFingerprint, error) {
	if st == nil {
		return nil, errors.New("state split: no state")
	}
	if dirty == nil {
		dirty = st.DirtyRecordings
	}
	fp := &SplitFingerprint{Ledger: map[string]string{}}
	ids := make([]string, 0, len(st.Entries))
	for id := range st.Entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	all, live := sha256.New(), sha256.New()
	for _, id := range ids {
		e := st.Entries[id]
		view := e
		if e != nil && (st.evLazy != nil || st.msLazy != nil || st.coldLazy != nil) {
			view = st.HydrateEntryView(e)
		}
		b, err := json.Marshal(view)
		if err != nil {
			return nil, fmt.Errorf("state split: fingerprint %s: %w", id, err)
		}
		for _, h := range []io.Writer{all} {
			h.Write([]byte(id))
			h.Write([]byte{0})
			h.Write(b)
			h.Write([]byte{'\n'})
		}
		fp.Entries++
		if view == nil {
			continue
		}
		fp.EvidenceRows += len(view.Evidence)
		if view.Live() {
			fp.LiveEntries++
			live.Write([]byte(id))
			live.Write([]byte{0})
			live.Write(b)
			live.Write([]byte{'\n'})
		}
		if !historyOnlyEntry(view) {
			fp.NonHistoryEntries++
		}
	}
	fp.EntriesSHA256 = hex.EncodeToString(all.Sum(nil))
	fp.LiveEntriesSHA256 = hex.EncodeToString(live.Sum(nil))
	led := shareLedgerState(st)
	for _, d := range ledgerDomains {
		b, _, err := d.encode(led, now)
		if err != nil {
			return nil, err
		}
		fp.Ledger[d.file] = splitSHA256Hex(b)
	}
	db, err := encodeJSONValue(dirtyOrEmpty(dirty))
	if err != nil {
		return nil, err
	}
	fp.Ledger[LedgerDirtyRecordingsFile] = splitSHA256Hex(db)
	cp := *st
	cp.Entries = nil
	cp.Done = nil
	cp.Items = nil
	clearLedgerFields(&cp)
	cb, err := json.Marshal(&cp)
	if err != nil {
		return nil, err
	}
	fp.CoreSHA256 = splitSHA256Hex(cb)
	if st.Graph != nil {
		fp.GraphNodes = len(st.Graph.Nodes)
	}
	fp.SeenSessions = len(st.SeenSessions)
	fp.Triage = len(st.Triage)
	if st.Exits != nil {
		fp.KBProjects = len(st.Exits.Projects)
	}
	fp.DirtyRecordings = len(dirty)
	fp.Digs = len(st.Digs)
	fp.Corrections = len(st.Corrections)
	fp.Applied = len(st.Applied)
	fp.AdmittedDays = len(st.Admitted)
	fp.Runs = len(st.Runs)
	fp.Rejections = len(st.Rejections)
	fp.Proposals = len(st.Proposals)
	fp.Digests = len(st.Digests)
	fp.Usage = len(st.Usage)
	fp.FunnelDays = len(st.Funnel)
	fp.SampleWeeks = len(st.Samples)
	fp.Readings = len(st.Readings)
	fp.SpeakerChecks = len(st.SpeakerChecks)
	return fp, nil
}

func dirtyOrEmpty(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

// SplitMigrateOptions tunes MigrateToSplit.
type SplitMigrateOptions struct {
	// Context, when non-nil, cancels an in-flight migration cleanly before state.json is replaced.
	Context context.Context
	// AfterSidecarsHook, BeforeSwapHook, and InsideSwapHook (tests only) run after the sidecars
	// and manifest are written, right before the atomic swap section, and inside the uninterruptible
	// swap section right before replacing state.json; an error aborts the migration there.
	AfterSidecarsHook func() error
	BeforeSwapHook    func() error
	InsideSwapHook    func() error
}

// SplitMigrateReport is what a migration did, in counts, hashes and sizes only.
type SplitMigrateReport struct {
	Migrated         bool              `json:"migrated"`
	AlreadySplit     bool              `json:"already_split,omitempty"`
	StateBytesBefore int64             `json:"state_bytes_before"`
	StateBytesAfter  int64             `json:"state_bytes_after"`
	Backup           string            `json:"backup,omitempty"`
	Fingerprint      *SplitFingerprint `json:"fingerprint,omitempty"`
	EvidenceEntries  int               `json:"evidence_entries"`
	StancesSHA256    string            `json:"stances_sha256,omitempty"`
	StancesUnchanged bool              `json:"stances_unchanged"`
	DurationMS       int64             `json:"duration_ms"`
}

// SplitActive reports whether the store is in the split layout.
func (s *Store) SplitActive() bool {
	return s != nil && s.splitOn.Load()
}

// SplitReaderVersionOnDisk reports the active split manifest's min_reader_version (0 when single-file).
func (s *Store) SplitReaderVersionOnDisk() int {
	if s == nil {
		return 0
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	if s.split == nil || s.split.man == nil {
		return 0
	}
	return s.split.man.MinReaderVersion
}

// SplitNeedsUpgrade reports whether s is on an older split layout (v3 or v4) that can be upgraded
// asynchronously to SplitReaderVersion (v5).
func (s *Store) SplitNeedsUpgrade() bool {
	v := s.SplitReaderVersionOnDisk()
	return v > 0 && v < SplitReaderVersion
}

// MigrateToSplit moves a single-file state (v2) or an older split state (v3/v4) into the current
// v5 split layout, in an order that never loses data:
//  1. a copy of state.json in backups/ (v2) and the baseline fingerprint of the complete state;
//  2. every sidecar written atomically (evidence, hot entries + EKIX .idx, member summaries + EKIX .idx,
//     every ledger file, run report bodies);
//  3. split-manifest.json (v2) or .split-pending-manifest.json (v3/v4 upgrade) written atomically;
//  4. the slim v5 control core (no inline entries) written to .split-pending-state.json and read back
//     streaming with all sidecars: its fingerprint must equal the baseline, or the migration aborts
//     without touching the previous live state.json / split-manifest.json;
//  5. the verified manifest (for upgrades) and core renamed atomically over split-manifest.json / state.json;
//  6. stale generations removed and serve-mode lazy dehydration applied when configured.
//
// Call it with the store's lock held.
func (s *Store) MigrateToSplit(o SplitMigrateOptions) (*SplitMigrateReport, error) {
	start := time.Now()
	if s == nil || s.S == nil || s.Dir == "" {
		return nil, errors.New("state split: the store has no data directory")
	}
	rep := &SplitMigrateReport{}
	if s.cold != nil && s.coldLoaded {
		return nil, errors.New("state split: the cold tier is loaded; migrate when no pass holds it")
	}
	if err := ctxErr(o.Context); err != nil {
		return nil, err
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	if err := ctxErr(o.Context); err != nil {
		return nil, err
	}

	upgrading := false
	prevVersion := 0
	var prevRT *splitRuntime
	if s.split != nil {
		if s.split.man != nil && s.split.man.MinReaderVersion >= SplitReaderVersion {
			rep.AlreadySplit = true
			return rep, nil
		}
		upgrading = true
		prevRT = s.split
		if prevRT.man != nil {
			prevVersion = prevRT.man.MinReaderVersion
		}
	}

	statePath := filepath.Join(s.Dir, "state.json")
	pending := filepath.Join(s.Dir, splitPendingStateName)
	pendingMan := filepath.Join(s.Dir, splitPendingManifestName)
	_ = os.Remove(pending)
	_ = os.Remove(pendingMan)
	if fi, err := os.Stat(statePath); err == nil {
		rep.StateBytesBefore = fi.Size()
	}
	stancesPath := filepath.Join(s.Dir, "stances-state.json")
	stancesBefore := fileSHA256IfExists(stancesPath)

	// When upgrading an already-split v3/v4 store opened with LazyLedgers/LazyEvidence, load any
	// unloaded domains and evidence temporarily so the baseline fingerprint and v5 sidecars are complete.
	var tempLoaded []LedgerDomain
	migratedOK := false
	unloadTempOnFail := func() {
		if !upgrading {
			return
		}
		for _, dom := range tempLoaded {
			if s.LedgerRefs(dom) == 0 {
				s.ledgerMu.Lock()
				if slot := s.ledgerSlots[dom]; slot != nil && !slot.dirty {
					slot.loaded = false
					s.ledgerMu.Unlock()
					clearLedgerDomainState(s.S, dom)
					continue
				}
				s.ledgerMu.Unlock()
			}
		}
		if s.anyServeLazyActive() && s.totalLedgerRefs() == 0 {
			s.DehydrateServeEntriesLocked()
		} else if s.openOpts.LazyEvidence && s.totalLedgerRefs() == 0 {
			s.DehydrateEvidenceLocked()
		}
	}
	defer func() {
		if !migratedOK {
			unloadTempOnFail()
		}
	}()
	if upgrading {
		if s.openOpts.LazyLedgers {
			for _, dom := range allLazyLedgerDomains {
				if !s.LedgerLoaded(dom) {
					if err := s.ensureLedgerLoadedLocked(dom); err != nil {
						return nil, fmt.Errorf("state split upgrade: load %s: %w", dom, err)
					}
					tempLoaded = append(tempLoaded, dom)
				}
			}
		}
		if err := s.HydrateAllEntriesLocked(); err != nil {
			return nil, fmt.Errorf("state split upgrade: hydrate entries: %w", err)
		}
	}

	if rep.StateBytesBefore > 0 && !upgrading {
		backup, err := backupStateForSplitCtx(o.Context, s.Dir, s.nowTime())
		if err != nil {
			return nil, fmt.Errorf("state split: backup: %w", err)
		}
		rep.Backup = backup
	}
	if err := ctxErr(o.Context); err != nil {
		return nil, err
	}

	// Prepare snapshot cleanly without mutating live split pointer until verified.
	origSplit := s.split
	s.split = nil
	snap, err := s.prepareSaveLocked(false)
	s.split = origSplit
	if err != nil {
		return nil, err
	}
	dirtyUnion, recSeqBefore := s.dirtyRecordingsUnionWithSeq()
	baselineState := s.S
	var upgradeReportSums map[string]string
	if upgrading && prevRT != nil && len(prevRT.inlineRunReports) > 0 {
		// In LazyLedgers mode, s.S.Runs holds headers only (Report == "") while report bodies live
		// in archive/run-reports/<id>.md. Build a temporary read-only copy with report bodies hydrated
		// so baseline.Ledger[LedgerRunsIndexFile] and expectedReportSums match what streaming verify reads.
		runsWithReports := make([]*Run, len(s.S.Runs))
		upgradeReportSums = make(map[string]string, len(prevRT.inlineRunReports))
		for k, v := range prevRT.reportSums {
			upgradeReportSums[k] = v
		}
		for i, r := range s.S.Runs {
			if r == nil {
				continue
			}
			if r.Report != "" && safeRunReportID(r.ID) {
				upgradeReportSums[r.ID] = splitSHA256Hex([]byte(r.Report))
				runsWithReports[i] = r
				continue
			}
			if prevRT.inlineRunReports[r.ID] && safeRunReportID(r.ID) {
				raw, rerr := os.ReadFile(filepath.Join(s.Dir, "archive", "run-reports", r.ID+".md"))
				if rerr != nil {
					return nil, fmt.Errorf("state split upgrade: read run report %s: %w", r.ID, rerr)
				}
				rc := *r
				rc.Report = string(raw)
				runsWithReports[i] = &rc
				upgradeReportSums[r.ID] = splitSHA256Hex(raw)
				continue
			}
			runsWithReports[i] = r
		}
		stCopy := *s.S
		stCopy.Runs = runsWithReports
		baselineState = &stCopy
	}
	baseline, err := ComputeSplitFingerprint(baselineState, snap.now, dirtyUnion)
	if err != nil {
		return nil, err
	}
	if err := ctxErr(o.Context); err != nil {
		return nil, err
	}

	var rt *splitRuntime
	var createdV4Files []string
	var upgradeStaged map[string]string
	var prevEvGen int
	var manifestTarget string
	if upgrading {
		rt = newSplitRuntime(s.Dir)
		rt.baseline = baseline
		if prevRT.man != nil {
			manCopy := *prevRT.man
			rt.man = &manCopy
		}
		rt.sums = maps.Clone(prevRT.sums)
		rt.sizes = maps.Clone(prevRT.sizes)
		rt.files = maps.Clone(prevRT.files)
		rt.domainSeq = maps.Clone(prevRT.domainSeq)
		rt.reportSums = maps.Clone(prevRT.reportSums)
		if len(upgradeReportSums) > 0 {
			if rt.reportSums == nil {
				rt.reportSums = make(map[string]string, len(upgradeReportSums))
			}
			for k, v := range upgradeReportSums {
				rt.reportSums[k] = v
			}
		}
		rt.inlineRunReports = maps.Clone(prevRT.inlineRunReports)
		// Clone evidence writer metadata without sharing prevRT.ev so pre-upgrade evidence files
		// are never modified or appended in place before verification and swap commit.
		if prevRT.ev != nil && prevRT.ev.gen > 0 {
			rt.ev = prevRT.ev.cloneForUpgrade()
			prevEvGen = prevRT.ev.gen
		}
		if prevVersion == SplitV3ReaderVersion {
			for _, rel := range []string{LedgerRejectionsFile, LedgerProposalsFile, LedgerDigestsFile, LedgerTelemetryFile} {
				if _, err := os.Stat(splitPath(s.Dir, rel)); errors.Is(err, os.ErrNotExist) {
					createdV4Files = append(createdV4Files, rel)
				}
			}
		}
		upgradeStaged = map[string]string{}
		manifestTarget = pendingMan
	} else {
		rt = newSplitRuntime(s.Dir)
		rt.baseline = baseline
		manifestTarget = filepath.Join(s.Dir, SplitManifestName)
	}

	cp := *snap.core
	clearLedgerFields(&cp)
	cp.Entries = nil // v5 stores hot entries and member summaries under entries/
	cp.MinReaderVersion = SplitReaderVersion
	p := &SaveSnapshot{
		st:             s,
		seq:            snap.seq,
		now:            snap.now,
		split:          rt,
		core:           &cp,
		entries:        s.S.Entries,
		ledger:         shareLedgerState(s.S),
		base:           s.S.MinReaderVersion,
		dirtyBase:      maps.Clone(s.S.DirtyRecordings),
		recSnapMarkSeq: snap.recSnapMarkSeq,
		recClearedSeq:  snap.recClearedSeq,
		hasDone:        snap.hasDone,
		stagedOff:      snap.stagedOff,
		frozen:         s.publishedGen,
		fastSeenGen:    snap.fastSeenGen,
	}

	abort := func(cause error) (*SplitMigrateReport, error) {
		if upgrading {
			_ = os.Remove(pending)
			_ = os.Remove(pendingMan)
			if rt.ev != nil && rt.ev != prevRT.ev {
				_ = rt.ev.Close()
			}
			if rt.hot != nil {
				_ = rt.hot.Close()
			}
			if rt.ms != nil {
				_ = rt.ms.Close()
			}
			_ = os.RemoveAll(filepath.Join(s.Dir, EntriesDirName))
			for _, staged := range upgradeStaged {
				_ = os.Remove(staged)
			}
			for _, rel := range createdV4Files {
				_ = os.Remove(splitPath(s.Dir, rel))
			}
			if rt.ev != nil && rt.ev.gen > prevEvGen {
				_ = os.Remove(evidenceGenPath(s.Dir, rt.ev.gen))
				_ = os.Remove(evidenceIdxPath(s.Dir, rt.ev.gen))
			}
		} else {
			cleanupUncommittedSplitArtifacts(s.Dir, s.S.Runs)
		}
		return nil, cause
	}

	if !upgrading {
		cleanupUncommittedSplitArtifacts(s.Dir, s.S.Runs)
	} else {
		_ = os.RemoveAll(filepath.Join(s.Dir, EntriesDirName))
	}

	// On v3/v4 -> v5 upgrade, only write new sidecars directly; any changed pre-upgrade ledger or
	// evidence files are staged/new-gen so existing v3/v4 files stay byte-for-byte intact until swap.
	forceWrite := !upgrading
	if _, err := rt.writeSidecarsToManifestCtx(o.Context, p, forceWrite, manifestTarget, upgradeStaged); err != nil {
		return abort(fmt.Errorf("state split: write sidecars: %w", err))
	}
	if err := ctxErr(o.Context); err != nil {
		return abort(err)
	}
	if o.AfterSidecarsHook != nil {
		if err := o.AfterSidecarsHook(); err != nil {
			return abort(err)
		}
		if err := ctxErr(o.Context); err != nil {
			return abort(err)
		}
	}
	markSeq := p.seq
	if rt.man != nil {
		markSeq = rt.man.Seq
	}
	mark := &splitCoreMark{
		Schema:               SplitSchemaVersion,
		Seq:                  markSeq,
		BaseMinReaderVersion: p.base,
		EvidenceGen:          rt.ev.gen,
		EvidenceBytes:        rt.ev.size,
		EvidenceEntries:      rt.ev.liveEntries(),
		EntriesGen:           rt.hot.gen,
		EntriesBytes:         rt.hot.size,
		EntriesCount:         rt.hot.liveEntries(),
		MemberSummaryGen:     rt.ms.gen,
		MemberSummaryBytes:   rt.ms.size,
		MemberSummaryCount:   rt.ms.liveEntries(),
	}
	if err := writeFileAtomicWith(pending, func(bw *bufio.Writer) error {
		return encodeStateStreamingCtx(o.Context, bw, p.core, nil, mark)
	}); err != nil {
		return abort(fmt.Errorf("state split: write core: %w", err))
	}
	if err := ctxErr(o.Context); err != nil {
		return abort(err)
	}
	_, recSeqNow := s.dirtyRecordingsUnionWithSeq()
	dirtyAdvanced := recSeqNow != recSeqBefore
	verifyOpts := splitVerifyOptions{
		ctx:                o.Context,
		expectedReportSums: rt.reportSums,
		allowDirtyAdvance:  dirtyAdvanced,
		manifestPath:       manifestTarget,
		stagedFiles:        upgradeStaged,
	}
	after, err := verifySplitStateStreamingWith(s.Dir, pending, snap.now, verifyOpts)
	if err != nil && !dirtyAdvanced && errors.Is(err, errSplitDirtyManifestMismatch) {
		if _, seqCheck := s.dirtyRecordingsUnionWithSeq(); seqCheck != recSeqBefore {
			dirtyAdvanced = true
			verifyOpts.allowDirtyAdvance = true
			after, err = verifySplitStateStreamingWith(s.Dir, pending, snap.now, verifyOpts)
		}
	}
	if err != nil {
		return abort(fmt.Errorf("state split: read back: %w", err))
	}
	expected := baseline
	if dirtyAdvanced {
		liveDirtySHA, err := s.verifyLiveDirtyRecordingsSidecar()
		if err != nil {
			return abort(fmt.Errorf("state split: read back: %w", err))
		}
		adj := *baseline
		adj.Ledger = maps.Clone(baseline.Ledger)
		adj.Ledger[LedgerDirtyRecordingsFile] = liveDirtySHA
		afterAdj := *after
		afterAdj.Ledger = maps.Clone(after.Ledger)
		afterAdj.Ledger[LedgerDirtyRecordingsFile] = liveDirtySHA
		expected = &adj
		after = &afterAdj
	}
	if d := expected.Diff(after); d != "" {
		return abort(fmt.Errorf("state split: read-back differs from the baseline: %s", d))
	}
	if err := ctxErr(o.Context); err != nil {
		return abort(err)
	}
	if o.BeforeSwapHook != nil {
		if err := o.BeforeSwapHook(); err != nil {
			return abort(err)
		}
	}
	// Uninterruptible atomic swap section: keep committing=true and splitSwapping=true
	// until the manifest/state renames and directory syncs settle or roll back.
	s.splitSwapping.Store(true)
	s.inFlightSaves.Add(1)
	defer func() {
		s.inFlightSaves.Add(-1)
		s.splitSwapping.Store(false)
	}()
	if o.InsideSwapHook != nil {
		if err := o.InsideSwapHook(); err != nil {
			return abort(err)
		}
	}
	if upgrading {
		if err := backupSplitPrevManifest(s.Dir); err != nil {
			return abort(fmt.Errorf("state split: backup previous manifest: %w", err))
		}
		if err := backupSplitPrevFiles(s.Dir, upgradeStaged); err != nil {
			_ = os.Remove(filepath.Join(s.Dir, splitPrevManifestName))
			return abort(fmt.Errorf("state split: backup previous sidecars: %w", err))
		}
		dirtyRowUpdated, err := s.swapUpgradeStagedFiles(rt, p, upgradeStaged, recSeqBefore)
		if err != nil {
			_ = s.restoreSplitPrevFilesRecSafe(recSeqBefore)
			_ = os.Remove(filepath.Join(s.Dir, splitPrevManifestName))
			return abort(err)
		}
		if dirtyRowUpdated {
			if err := rt.writeManifestLedgerRowUpdatePath(p.now, rt.man.Seq, LedgerDirtyRecordingsFile, rt.files[LedgerDirtyRecordingsFile], pendingMan); err != nil {
				_ = s.restoreSplitPrevFilesRecSafe(recSeqBefore)
				_ = os.Remove(filepath.Join(s.Dir, splitPrevManifestName))
				return abort(fmt.Errorf("state split: refresh pending manifest: %w", err))
			}
		}
		if err := os.Rename(pendingMan, filepath.Join(s.Dir, SplitManifestName)); err != nil {
			_ = s.restoreSplitPrevFilesRecSafe(recSeqBefore)
			_ = os.Remove(filepath.Join(s.Dir, splitPrevManifestName))
			return abort(fmt.Errorf("state split: swap manifest: %w", err))
		}
	}
	if err := os.Rename(pending, statePath); err != nil {
		if upgrading {
			_ = s.restoreSplitPrevFilesRecSafe(recSeqBefore)
			if rerr := restoreSplitPrevManifest(s.Dir); rerr == nil {
				return abort(fmt.Errorf("state split: swap state.json: %w", err))
			}
			// Manifest could not be restored: never delete entries/ so the v5 sidecars stay intact.
			return nil, fmt.Errorf("state split: swap state.json: %w", err)
		}
		return abort(fmt.Errorf("state split: swap state.json: %w", err))
	}
	_ = SyncDir(s.Dir)
	if upgrading {
		_ = os.Remove(filepath.Join(s.Dir, splitPrevManifestName))
		_ = os.RemoveAll(filepath.Join(s.Dir, splitPrevFilesDirName))
		_ = SyncDir(s.Dir)
		s.stagedKBCache = nil
	}
	migratedOK = true
	rt.ev.finishCommit()
	rt.hot.finishCommit()
	rt.ms.finishCommit()
	s.split = rt
	s.splitOn.Store(true)
	if s.S != nil && s.S.Exits != nil {
		s.kbProjects = entry.SealKBProjects(s.S.Exits.Projects)
	} else {
		s.kbProjects = nil
	}
	s.kbProjectsLoaded = true
	s.S.evSidecar = rt.ev
	s.S.hotSidecar = rt.hot
	s.S.msSidecar = rt.ms
	if s.S.transient == nil {
		s.S.transient = &serveTransientCache{}
	}
	s.S.ensureReadCacheLocked()
	s.S.wireReadCacheToSidecars()
	if !upgrading {
		s.initLedgerSlotsLocked(rt, false)
	} else {
		// Mark previously inline v3 domains as externalized now.
		s.ledgerMu.Lock()
		for _, slot := range s.ledgerSlots {
			if slot != nil {
				slot.inline = false
				slot.dirty = false
			}
		}
		s.ledgerMu.Unlock()
	}
	if s.anyServeLazyActive() && s.totalLedgerRefs() == 0 {
		s.DehydrateServeEntriesLocked()
	}
	if s.openOpts.LazyLedgers {
		var graphDigest string
		if ref, ok := rt.files[LedgerGraphFile]; ok {
			graphDigest = ref.SHA256
		}
		s.refreshGraphHotIndexWithDigestLocked(graphDigest)
		s.S.captureLatestFunnel()
		s.S.captureSeenSessionHotSummaries()
		for _, dom := range allLazyLedgerDomains {
			if s.LedgerRefs(dom) == 0 {
				s.ledgerMu.Lock()
				if slot := s.ledgerSlots[dom]; slot != nil {
					slot.loaded = false
					slot.dirty = false
					slot.inline = false
				}
				s.ledgerMu.Unlock()
				clearLedgerDomainState(s.S, dom)
			}
		}
		s.stripCommittedRunReportsSaveMuLocked()
	}
	s.lastSavedSeq = p.seq
	s.stateSaveCount.Add(1)
	s.truncateHistoryStageIfCovered(p.stagedOff)
	s.markFastSeenSyncedAfterSaveLocked(p.fastSeenGen, p.seq)
	s.ensureClaimsWrittenMarkerLocked()
	if snap.hasDone {
		if err := s.saveDoneIndexIfLoaded(); err != nil {
			return nil, err
		}
	} else {
		s.clearDirtyDoneLocked()
	}
	if fi, err := os.Stat(statePath); err == nil {
		rep.StateBytesAfter = fi.Size()
		s.stateFileBytes.Store(fi.Size())
	}
	rep.Migrated = true
	rep.Fingerprint = baseline
	rep.EvidenceEntries = rt.ev.liveEntries()
	rep.StancesSHA256 = stancesBefore
	rep.StancesUnchanged = fileSHA256IfExists(stancesPath) == stancesBefore
	rep.DurationMS = time.Since(start).Milliseconds()
	return rep, nil
}

// loadSplitStateFile decodes a split core at path and completes it with dir's sidecars (offline, read-only).
func loadSplitStateFile(dir, path string, now time.Time) (*State, error) {
	return loadSplitStateFileChecked(dir, path, now, nil)
}

// loadSplitStateFileChecked decodes a split core at path, optionally cross-checking its split_core mark
// against expectedMan before loadSplitInto clears st.splitMark, and completes it with dir's sidecars.
func loadSplitStateFileChecked(dir, path string, now time.Time, expectedMan *SplitManifest) (*State, error) {
	return loadSplitStateFileWithManifest(dir, path, now, expectedMan, "")
}

func loadSplitStateFileWithManifest(dir, path string, now time.Time, expectedMan *SplitManifest, manifestPath string) (*State, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	st := &State{}
	decErr := decodeStateStream(bufio.NewReaderSize(f, stateStreamBufSize), st)
	closeErr := f.Close()
	if decErr != nil {
		return nil, decErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if !isSplitState(st) {
		return nil, errors.New("state split: the core has no split mark")
	}
	if expectedMan != nil {
		if err := validateCoreMarkAgainstManifest(st.splitMark, expectedMan); err != nil {
			return nil, err
		}
	}
	if _, err := loadSplitIntoWith(dir, st, splitLoadOptions{manifestPath: manifestPath}); err != nil {
		return nil, err
	}
	st.init(now)
	return st, nil
}

func fileSHA256IfExists(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

func fileSHA256WithCtx(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if err := copyWithCtx(ctx, h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func copyWithCtx(ctx context.Context, dst io.Writer, src io.Reader) error {
	if ctx == nil {
		_, err := io.Copy(dst, src)
		return err
	}
	buf := make([]byte, 256*1024)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		nr, rerr := src.Read(buf)
		if nr > 0 {
			if _, werr := dst.Write(buf[:nr]); werr != nil {
				return werr
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return nil
			}
			return rerr
		}
	}
}

// cleanupUncommittedSplitArtifacts removes stale files left behind by an earlier split migration that was
// interrupted before replacing state.json. It never touches state.json itself, preserves ledger/dirty-recordings.json
// (used out-of-band by kb.changed) and ledger/kb-projects.json (whose optional cache is preserved across saves),
// and preserves pre-existing archived run reports for runs present in runs.
func cleanupUncommittedSplitArtifacts(dir string, runs []*Run) {
	_ = os.Remove(filepath.Join(dir, splitPendingStateName))
	_ = os.Remove(filepath.Join(dir, splitPendingManifestName))
	_ = os.Remove(filepath.Join(dir, SplitManifestName))

	// Before deleting an uncommitted ledger/runs-index.json, identify any inline report IDs it wrote that
	// do not belong to any run in the current state so orphan reports can be removed without ever deleting
	// pre-existing compacted run reports.
	runIDs := make(map[string]bool, len(runs))
	for _, r := range runs {
		if r != nil && r.ID != "" {
			runIDs[r.ID] = true
		}
	}
	if raw, err := os.ReadFile(splitPath(dir, LedgerRunsIndexFile)); err == nil {
		var prev runsIndexFile
		if json.Unmarshal(raw, &prev) == nil {
			for _, id := range prev.Inline {
				if safeRunReportID(id) && !runIDs[id] {
					_ = os.Remove(filepath.Join(dir, "archive", "run-reports", id+splitRunReportExt))
				}
			}
		}
	}
	if ents, err := os.ReadDir(filepath.Join(dir, "archive", "run-reports")); err == nil {
		for _, de := range ents {
			if !de.IsDir() && strings.HasPrefix(de.Name(), ".tmp-") {
				_ = os.Remove(filepath.Join(dir, "archive", "run-reports", de.Name()))
			}
		}
	}

	// Single-file mode never reads evidence/ or entries/; wipe any stale generations or temp files before writing gen 1.
	_ = os.RemoveAll(filepath.Join(dir, EvidenceDirName))
	_ = os.RemoveAll(filepath.Join(dir, EntriesDirName))

	// Remove all uncommitted ledger files and temp/orphan files except dirty-recordings.json and kb-projects.json.
	ledgerDir := filepath.Join(dir, LedgerDirName)
	if ents, err := os.ReadDir(ledgerDir); err == nil {
		keepDirty := filepath.Base(LedgerDirtyRecordingsFile)
		keepProjects := filepath.Base(LedgerKBProjectsFile)
		for _, de := range ents {
			name := de.Name()
			if name == keepDirty || name == keepProjects {
				continue
			}
			_ = os.RemoveAll(filepath.Join(ledgerDir, name))
		}
	}
}

// backupStateForSplit copies state.json to state.json.bak-pre-split-<time> beside it: the name the store's backup
// edits (EditBackups, used when sources are forgotten) cover, like every other state backup. If an existing pre-split
// backup already matches state.json's exact byte size and sha256, it is reused directly without copying; in all cases
// older redundant pre-split backups are removed so at most one pre-split backup remains on disk.
func backupStateForSplit(dir string, now time.Time) (string, error) {
	return backupStateForSplitCtx(nil, dir, now)
}

func backupStateForSplitCtx(ctx context.Context, dir string, now time.Time) (string, error) {
	statePath := filepath.Join(dir, "state.json")
	srcInfo, err := os.Stat(statePath)
	if err != nil {
		return "", err
	}
	srcSize := srcInfo.Size()

	existing, _ := filepath.Glob(filepath.Join(dir, splitBackupPrefix+"*"))
	sort.Sort(sort.Reverse(sort.StringSlice(existing)))
	var sizeMatches []string
	for _, cand := range existing {
		if fi, serr := os.Stat(cand); serr == nil && !fi.IsDir() && fi.Size() == srcSize {
			sizeMatches = append(sizeMatches, cand)
		}
	}
	if len(sizeMatches) > 0 {
		srcSum, err := fileSHA256WithCtx(ctx, statePath)
		if err != nil {
			return "", err
		}
		for _, cand := range sizeMatches {
			candSum, cerr := fileSHA256WithCtx(ctx, cand)
			if cerr != nil {
				if ctx != nil && ctx.Err() != nil {
					return "", ctx.Err()
				}
				continue
			}
			if candSum == srcSum {
				for _, o := range existing {
					if o != cand {
						_ = os.Remove(o)
					}
				}
				return cand, nil
			}
		}
	}

	src, err := os.Open(statePath)
	if err != nil {
		return "", err
	}
	defer src.Close()
	name := filepath.Join(dir, splitBackupPrefix+now.UTC().Format("20060102T150405Z"))
	err = writeFileAtomicWith(name, func(bw *bufio.Writer) error {
		return copyWithCtx(ctx, bw, src)
	})
	if err != nil {
		return "", err
	}
	if old, gerr := filepath.Glob(filepath.Join(dir, splitBackupPrefix+"*")); gerr == nil {
		for _, o := range old {
			if o != name {
				_ = os.Remove(o)
			}
		}
	}
	return name, nil
}

// SplitRehydrateOptions controls state-rehydrate target layout and dry-run behavior.
type SplitRehydrateOptions struct {
	DryRun bool
	// TargetVersion selects the output layout:
	//   0 or 2 (CurrentReaderVersion): single-file state.json (compatible with v2 readers)
	//   3 (SplitV3ReaderVersion):      v3 split layout (entries + 4 historical domains inline)
	//   4 (SplitV4ReaderVersion):      v4 split layout (all 16 ledgers external, entries inline)
	TargetVersion int
}

// SplitRehydrateReport is what state-rehydrate did or would do.
type SplitRehydrateReport struct {
	Split            bool              `json:"split"`
	DryRun           bool              `json:"dry_run"`
	Rehydrated       bool              `json:"rehydrated"`
	TargetVersion    int               `json:"target_version,omitempty"`
	StateBytesBefore int64             `json:"state_bytes_before"`
	StateBytesAfter  int64             `json:"state_bytes_after,omitempty"`
	MinReaderVersion int               `json:"min_reader_version"`
	Before           *SplitFingerprint `json:"before,omitempty"`
	After            *SplitFingerprint `json:"after,omitempty"`
	Equal            bool              `json:"equal"`
	RemovedSplit     bool              `json:"removed_split_files,omitempty"`
}

// RehydrateSplit merges a split state back into one state.json (target version 2) that a binary
// predating the split layout reads. Equivalent to RehydrateSplitWithOptions with TargetVersion 2.
func RehydrateSplit(dir string, dryRun bool) (*SplitRehydrateReport, error) {
	return RehydrateSplitWithOptions(dir, SplitRehydrateOptions{DryRun: dryRun, TargetVersion: CurrentReaderVersion})
}

// RehydrateSplitWithOptions converts a split state directory losslessly into a target reader version:
//   - TargetVersion 0 or 2: single-file state.json (removes split-manifest.json, ledger/, evidence/, entries/)
//   - TargetVersion 3: v3 split layout (inlines entries and the 4 v4 historical ledger domains, removes entries/ and those 4 files)
//   - TargetVersion 4: v4 split layout (inlines entries while preserving all 16 ledger sidecars, removes entries/)
//
// In every mode, the output is written to pending files and verified for 100% fingerprint equality
// before atomically swapping live state.json (and split-manifest.json for v3/v4).
func RehydrateSplitWithOptions(dir string, opts SplitRehydrateOptions) (*SplitRehydrateReport, error) {
	target := opts.TargetVersion
	if target == 0 {
		target = CurrentReaderVersion
	}
	if target != CurrentReaderVersion && target != SplitV3ReaderVersion && target != SplitV4ReaderVersion {
		return nil, fmt.Errorf("state rehydrate: unsupported target_version %d (want %d, %d or %d)",
			target, CurrentReaderVersion, SplitV3ReaderVersion, SplitV4ReaderVersion)
	}
	statePath := filepath.Join(dir, "state.json")
	rep := &SplitRehydrateReport{DryRun: opts.DryRun, TargetVersion: target}
	if fi, err := os.Stat(statePath); err == nil {
		rep.StateBytesBefore = fi.Size()
	}
	if opts.DryRun {
		split, err := StateFileIsSplit(statePath)
		if err != nil {
			return nil, err
		}
		ro, err := LoadHotReadOnly(statePath)
		if err != nil {
			return nil, err
		}
		rep.Split = split
		rep.MinReaderVersion = ro.MinReaderVersion
		if split {
			if man, merr := ReadSplitManifest(dir); merr == nil && man != nil {
				rep.MinReaderVersion = man.MinReaderVersion
			}
		}
		if !split {
			if target != CurrentReaderVersion {
				return rep, fmt.Errorf("state rehydrate: state is already a single state.json (cannot rehydrate to split version %d)", target)
			}
			rep.Equal = true
			return rep, nil
		}
		now := time.Now()
		ro.init(now)
		if rep.Before, err = ComputeSplitFingerprint(ro, now, nil); err != nil {
			return nil, err
		}
		if target == CurrentReaderVersion {
			rep.MinReaderVersion = ro.MinReaderVersion
		}
		return rep, nil
	}

	st, err := Open(dir)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	st.Lock()
	defer st.Unlock()
	rep.Split = st.split != nil
	rep.MinReaderVersion = st.S.MinReaderVersion
	if !rep.Split {
		if target != CurrentReaderVersion {
			return rep, fmt.Errorf("state rehydrate: state is already a single state.json (cannot rehydrate to split version %d)", target)
		}
		rep.Equal = true
		return rep, nil
	}
	saveLocked := true
	unlockSave := func() {
		if saveLocked {
			saveLocked = false
			st.saveMu.Unlock()
		}
	}
	st.saveMu.Lock()
	defer unlockSave()
	rt := st.split
	curSplitVer := 0
	if rt != nil && rt.man != nil {
		curSplitVer = rt.man.MinReaderVersion
	}

	// Prepare a complete snapshot without mutating live split pointer (its flushes land in the state compared below).
	st.split = nil
	p, err := st.prepareSaveLocked(false)
	st.split = rt
	if err != nil {
		return nil, fmt.Errorf("state rehydrate: prepare: %w", err)
	}
	before, err := ComputeSplitFingerprint(st.S, p.now, p.dirtyBase)
	if err != nil {
		return nil, err
	}
	rep.Before = before

	if target == SplitV3ReaderVersion || target == SplitV4ReaderVersion {
		if curSplitVer == target {
			rep.After = before
			rep.Equal = true
			rep.MinReaderVersion = target
			rep.StateBytesAfter = rep.StateBytesBefore
			return rep, nil
		}
		return rehydrateToSplitVersionLocked(dir, statePath, st, rt, p, before, rep, target, unlockSave)
	}

	// TargetVersion == 2: merge back into a single state.json.
	pending := filepath.Join(dir, rehydratePendingStateName)
	if err := writeFileAtomicWith(pending, func(bw *bufio.Writer) error {
		return encodeStateStreaming(bw, p.core)
	}); err != nil {
		_ = os.Remove(pending)
		return nil, fmt.Errorf("state rehydrate: write the merged state: %w", err)
	}
	single, err := loadHotReadOnly(pending, false, false)
	if err != nil {
		_ = os.Remove(pending)
		return nil, fmt.Errorf("state rehydrate: read back: %w", err)
	}
	single.init(p.now)
	after, err := ComputeSplitFingerprint(single, p.now, nil)
	if err != nil {
		_ = os.Remove(pending)
		return nil, err
	}
	rep.After = after
	if d := before.Diff(after); d != "" {
		_ = os.Remove(pending)
		return rep, fmt.Errorf("state rehydrate: read-back differs: %s", d)
	}
	if err := os.Rename(pending, statePath); err != nil {
		_ = os.Remove(pending)
		return rep, fmt.Errorf("state rehydrate: replace state.json: %w", err)
	}
	_ = SyncDir(dir)
	if rt != nil {
		if rt.ev != nil {
			_ = rt.ev.Close()
		}
		if rt.hot != nil {
			_ = rt.hot.Close()
		}
		if rt.ms != nil {
			_ = rt.ms.Close()
		}
	}
	st.split = nil
	st.splitOn.Store(false)
	st.S.evSidecar = nil
	st.S.hotSidecar = nil
	st.S.msSidecar = nil
	st.lastSavedSeq = p.seq
	st.stateSaveCount.Add(1)
	st.truncateHistoryStageIfCovered(p.stagedOff)
	unlockSave()
	if err := st.finishSaveLocked(p); err != nil {
		return rep, err
	}
	rep.Equal = true
	rep.Rehydrated = true
	rep.MinReaderVersion = single.MinReaderVersion
	if fi, err := os.Stat(statePath); err == nil {
		rep.StateBytesAfter = fi.Size()
		st.stateFileBytes.Store(fi.Size())
	}
	if err := removeSplitFiles(dir); err != nil {
		return rep, fmt.Errorf("state rehydrate: remove the split files: %w", err)
	}
	st.recMu.Lock()
	st.recInUse, st.recSHA = false, ""
	st.recMu.Unlock()
	rep.RemovedSplit = true
	return rep, nil
}

func rehydrateToSplitVersionLocked(
	dir, statePath string,
	st *Store,
	rt *splitRuntime,
	p *SaveSnapshot,
	before *SplitFingerprint,
	rep *SplitRehydrateReport,
	target int,
	unlockSave func(),
) (*SplitRehydrateReport, error) {
	// Ensure evidence and all required ledger sidecars for the target split version are current on disk.
	d, err := rt.ev.diffCtx(nil, st.S.Entries, 0, nil, false)
	if err != nil {
		return rep, fmt.Errorf("state rehydrate: diff evidence: %w", err)
	}
	if err := rt.ev.applyCtx(nil, d, st.S.Entries, nil, false); err != nil {
		return rep, fmt.Errorf("state rehydrate: write evidence: %w", err)
	}
	if err := rt.writeRunReports(st.S.Runs); err != nil {
		return rep, fmt.Errorf("state rehydrate: write run reports: %w", err)
	}
	led := shareLedgerState(st.S)
	targetFiles := make(map[string]SplitFile, len(ledgerDomains)+1)
	for _, dom := range ledgerDomains {
		if target == SplitV3ReaderVersion && dom.optionalInV3 {
			continue
		}
		b, n, err := dom.encode(led, p.now)
		if err != nil {
			return rep, fmt.Errorf("state rehydrate: encode %s: %w", dom.file, err)
		}
		if dom.file == LedgerKBProjectsFile {
			b = preserveKBProjectsCacheOnSave(dir, b)
		}
		if _, err := rt.writeDomainFile(dom, b, n); err != nil {
			return rep, fmt.Errorf("state rehydrate: write %s: %w", dom.file, err)
		}
		targetFiles[dom.file] = rt.files[dom.file]
	}
	dirtyRow, _, err := st.writeDirtyRecordingsFromSnapshot(p, true)
	if err != nil {
		return rep, fmt.Errorf("state rehydrate: write dirty recordings: %w", err)
	}
	targetFiles[LedgerDirtyRecordingsFile] = dirtyRow

	ts := p.now.UTC().Format(time.RFC3339)
	targetMan := &SplitManifest{
		SchemaVersion:    SplitSchemaVersion,
		MinReaderVersion: target,
		CreatedAt:        ts,
		UpdatedAt:        ts,
		Seq:              p.seq,
		Files:            targetFiles,
		Baseline:         before,
		Evidence: SplitEvidenceRef{
			Gen:          rt.ev.gen,
			Bytes:        rt.ev.size,
			Records:      rt.ev.records,
			Entries:      rt.ev.liveEntries(),
			SortedSHA256: rt.ev.sortedSHA,
		},
	}
	if rt.man != nil && rt.man.CreatedAt != "" {
		targetMan.CreatedAt = rt.man.CreatedAt
	}
	manBytes, err := json.MarshalIndent(targetMan, "", "  ")
	if err != nil {
		return rep, err
	}
	pendingMan := filepath.Join(dir, rehydratePendingManifestName)
	pendingState := filepath.Join(dir, rehydratePendingStateName)
	cleanupPending := func() {
		_ = os.Remove(pendingState)
		_ = os.Remove(pendingMan)
	}
	if err := writeAtomic(pendingMan, append(manBytes, '\n')); err != nil {
		cleanupPending()
		return rep, fmt.Errorf("state rehydrate: write pending manifest: %w", err)
	}

	cp := *p.core
	if target == SplitV3ReaderVersion {
		clearV3LedgerFields(&cp)
	} else {
		clearLedgerFields(&cp)
	}
	cp.Entries = st.S.Entries
	cp.MinReaderVersion = target
	mark := &splitCoreMark{
		Schema:               SplitSchemaVersion,
		Seq:                  targetMan.Seq,
		BaseMinReaderVersion: p.base,
		EvidenceGen:          rt.ev.gen,
		EvidenceBytes:        rt.ev.size,
		EvidenceEntries:      rt.ev.liveEntries(),
	}
	if err := writeFileAtomicWith(pendingState, func(bw *bufio.Writer) error {
		return encodeStateStreamingWith(bw, &cp, persistEntryView, mark)
	}); err != nil {
		cleanupPending()
		return rep, fmt.Errorf("state rehydrate: write pending core: %w", err)
	}

	after, err := verifySplitStateStreamingWith(dir, pendingState, p.now, splitVerifyOptions{
		manifestPath:       pendingMan,
		expectedReportSums: rt.reportSums,
	})
	if err != nil {
		cleanupPending()
		return rep, fmt.Errorf("state rehydrate: verify target v%d: %w", target, err)
	}
	rep.After = after
	if d := before.Diff(after); d != "" {
		cleanupPending()
		return rep, fmt.Errorf("state rehydrate: read-back differs: %s", d)
	}
	if err := backupSplitPrevManifest(dir); err != nil {
		cleanupPending()
		return rep, fmt.Errorf("state rehydrate: backup previous manifest: %w", err)
	}
	if err := os.Rename(pendingMan, filepath.Join(dir, SplitManifestName)); err != nil {
		_ = os.Remove(filepath.Join(dir, splitPrevManifestName))
		cleanupPending()
		return rep, fmt.Errorf("state rehydrate: swap manifest: %w", err)
	}
	if err := os.Rename(pendingState, statePath); err != nil {
		_ = restoreSplitPrevManifest(dir)
		_ = os.Remove(pendingState)
		return rep, fmt.Errorf("state rehydrate: swap state.json: %w", err)
	}
	_ = SyncDir(dir)
	_ = os.Remove(filepath.Join(dir, splitPrevManifestName))
	_ = SyncDir(dir)
	rt.ev.finishCommit()
	if rt.hot != nil {
		_ = rt.hot.Close()
		rt.hot = nil
	}
	if rt.ms != nil {
		_ = rt.ms.Close()
		rt.ms = nil
	}
	_ = os.RemoveAll(filepath.Join(dir, EntriesDirName))
	if target == SplitV3ReaderVersion {
		for _, dom := range ledgerDomains {
			if dom.optionalInV3 {
				_ = os.Remove(splitPath(dir, dom.file))
				delete(rt.files, dom.file)
				delete(rt.sums, dom.file)
				delete(rt.sizes, dom.file)
			}
		}
	}
	_ = SyncDir(dir)
	rt.man = targetMan
	rt.files = targetFiles
	st.S.hotSidecar = nil
	st.S.msSidecar = nil
	st.lastSavedSeq = p.seq
	st.stateSaveCount.Add(1)
	st.truncateHistoryStageIfCovered(p.stagedOff)
	unlockSave()
	if err := st.finishSaveLocked(p); err != nil {
		return rep, err
	}
	rep.Equal = true
	rep.Rehydrated = true
	rep.MinReaderVersion = target
	if fi, err := os.Stat(statePath); err == nil {
		rep.StateBytesAfter = fi.Size()
		st.stateFileBytes.Store(fi.Size())
	}
	return rep, nil
}

// removeSplitFiles removes the split layout's files once the single state.json holding everything was read back:
// the manifest first (from then on the directory is a single-file state even if a later removal fails), then ledger/,
// evidence/, and entries/. Nothing is kept aside, so no copy escapes a later forget.
func removeSplitFiles(dir string) error {
	if err := os.Remove(filepath.Join(dir, SplitManifestName)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_ = SyncDir(dir)
	for _, name := range []string{LedgerDirName, EvidenceDirName, EntriesDirName} {
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	_ = SyncDir(dir)
	return nil
}

// ---- dirty recordings sidecar ----

// dirtyRecordingsUnion is the dirty-recording set as the sidecar records it: the state's and the ones kb.changed
// recorded while the store was busy.
func (s *Store) dirtyRecordingsUnion() map[string]string {
	out, _ := s.dirtyRecordingsUnionWithSeq()
	return out
}

func (s *Store) dirtyRecordingsUnionWithSeq() (map[string]string, uint64) {
	s.recMu.Lock()
	defer s.recMu.Unlock()
	out := make(map[string]string, len(s.S.DirtyRecordings)+len(s.recExtra))
	maps.Copy(out, s.S.DirtyRecordings)
	maps.Copy(out, s.recExtra) // a mark made while the store was busy is the newest reason, as in the sidecar
	return out, s.recSeq
}

// verifyLiveDirtyRecordingsSidecar checks under recMu that ledger/dirty-recordings.json on disk matches the
// live dirty recordings union (State.DirtyRecordings ∪ recExtra). Call with Store.mu held.
func (s *Store) verifyLiveDirtyRecordingsSidecar() (string, error) {
	s.recMu.Lock()
	defer s.recMu.Unlock()
	union := make(map[string]string, len(s.S.DirtyRecordings)+len(s.recExtra))
	maps.Copy(union, s.S.DirtyRecordings)
	maps.Copy(union, s.recExtra)
	wantBytes, err := encodeJSONValue(dirtyOrEmpty(union))
	if err != nil {
		return "", err
	}
	diskBytes, err := os.ReadFile(splitPath(s.Dir, LedgerDirtyRecordingsFile))
	if err != nil {
		return "", fmt.Errorf("%s: %w", LedgerDirtyRecordingsFile, err)
	}
	wantSHA := splitSHA256Hex(wantBytes)
	if int64(len(diskBytes)) != int64(len(wantBytes)) || splitSHA256Hex(diskBytes) != wantSHA {
		return "", fmt.Errorf("%s content mismatch against live dirty recordings", LedgerDirtyRecordingsFile)
	}
	return wantSHA, nil
}

// writeDirtyRecordingsRecLocked writes recBase ∪ recExtra to ledger/dirty-recordings.json when it changed.
// Call with recMu held.
func (s *Store) writeDirtyRecordingsRecLocked() (SplitFile, bool, error) {
	union := make(map[string]string, len(s.recBase)+len(s.recExtra))
	maps.Copy(union, s.recBase)
	maps.Copy(union, s.recExtra) // a mark made while the store was busy is the newest reason
	b, err := encodeJSONValue(union)
	if err != nil {
		return SplitFile{}, false, err
	}
	row := SplitFile{Bytes: int64(len(b)), Records: len(union), SHA256: splitSHA256Hex(b)}
	if row.SHA256 == s.recSHA {
		return row, false, nil
	}
	path := splitPath(s.Dir, LedgerDirtyRecordingsFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return row, false, err
	}
	if err := writeAtomic(path, b); err != nil {
		return row, false, err
	}
	s.recSHA = row.SHA256
	s.recInUse = true
	return row, true, nil
}

// swapStagedDirtyRecordings atomically commits a staged ledger/dirty-recordings.json file under recMu
// when no concurrent MarkRecordingsDirtyDurable advanced recSeq. If recSeq advanced after staging,
// it discards the stale staged file and merges p.dirtyBase with the live recExtra under recMu so
// concurrent dirty-recording marks are never overwritten.
func (s *Store) swapStagedDirtyRecordings(rt *splitRuntime, p *SaveSnapshot, stagedPath string, recSeqBefore uint64) (bool, error) {
	dst := splitPath(s.Dir, LedgerDirtyRecordingsFile)
	s.recMu.Lock()
	if s.recSeq == recSeqBefore {
		if err := os.Rename(stagedPath, dst); err != nil {
			s.recMu.Unlock()
			return false, err
		}
		_ = SyncDir(filepath.Dir(dst))
		if p.seq >= s.recBaseSeq {
			s.recBase = p.dirtyBase
			s.recBaseSeq = p.seq
			for k := range s.recExtra {
				markSeq := s.recMarkSeq[k]
				if snapSeq, ok := p.recSnapMarkSeq[k]; ok && markSeq <= snapSeq {
					if _, inBase := p.dirtyBase[k]; inBase {
						delete(s.recExtra, k)
					} else if clearedSeq, cleared := p.recClearedSeq[k]; cleared && markSeq <= clearedSeq {
						delete(s.recExtra, k)
					}
				}
			}
			for k, clearedSeq := range p.recClearedSeq {
				if s.recClearedSeq[k] <= clearedSeq {
					delete(s.recClearedSeq, k)
				}
			}
		}
		if row, ok := rt.files[LedgerDirtyRecordingsFile]; ok {
			s.recSHA = row.SHA256
		}
		s.recInUse = true
		s.recMu.Unlock()
		return false, nil
	}
	s.recMu.Unlock()
	_ = os.Remove(stagedPath)
	_ = os.Remove(filepath.Join(s.Dir, splitPrevFilesDirName, filepath.FromSlash(LedgerDirtyRecordingsFile)))
	row, _, err := s.writeDirtyRecordingsFromSnapshot(p, true)
	if err != nil {
		return false, err
	}
	if rt.files[LedgerDirtyRecordingsFile] != row {
		rt.files[LedgerDirtyRecordingsFile] = row
		return true, nil
	}
	return false, nil
}

// swapUpgradeStagedFiles renames staged pre-upgrade sidecar files into place during a v3/v4 -> v5
// upgrade. LedgerDirtyRecordingsFile is synchronized under recMu so concurrent dirty-recording
// marks are preserved. Returns dirtyRowUpdated=true when rt.files[LedgerDirtyRecordingsFile] changed.
func (s *Store) swapUpgradeStagedFiles(rt *splitRuntime, p *SaveSnapshot, upgradeStaged map[string]string, recSeqBefore uint64) (bool, error) {
	stagedKeys := make([]string, 0, len(upgradeStaged))
	for rel := range upgradeStaged {
		stagedKeys = append(stagedKeys, rel)
	}
	sort.Strings(stagedKeys)
	dirtyHandled := false
	dirtyRowUpdated := false
	for _, rel := range stagedKeys {
		if rel == LedgerDirtyRecordingsFile {
			dirtyHandled = true
			updated, err := s.swapStagedDirtyRecordings(rt, p, upgradeStaged[rel], recSeqBefore)
			if err != nil {
				return false, fmt.Errorf("state split: swap %s: %w", rel, err)
			}
			if updated {
				dirtyRowUpdated = true
			}
			continue
		}
		dst := splitPath(s.Dir, rel)
		if err := os.Rename(upgradeStaged[rel], dst); err != nil {
			return false, fmt.Errorf("state split: swap %s: %w", rel, err)
		}
		_ = SyncDir(filepath.Dir(dst))
	}
	if !dirtyHandled {
		s.recMu.Lock()
		advanced := s.recSeq != recSeqBefore
		s.recMu.Unlock()
		if advanced {
			_ = os.Remove(filepath.Join(s.Dir, splitPrevFilesDirName, filepath.FromSlash(LedgerDirtyRecordingsFile)))
			row, _, err := s.writeDirtyRecordingsFromSnapshot(p, true)
			if err != nil {
				return false, fmt.Errorf("state split: merge %s: %w", LedgerDirtyRecordingsFile, err)
			}
			if rt.files[LedgerDirtyRecordingsFile] != row {
				rt.files[LedgerDirtyRecordingsFile] = row
				dirtyRowUpdated = true
			}
		}
	}
	return dirtyRowUpdated, nil
}

// restoreSplitPrevFilesRecSafe restores backed-up pre-upgrade sidecar files while synchronizing
// LedgerDirtyRecordingsFile under s.recMu. If a concurrent MarkRecordingsDirtyDurable advanced
// s.recSeq after recSeqBefore, the stale dirty-recordings backup is discarded instead of
// overwriting newer marks on disk. Call with s.saveMu held.
func (s *Store) restoreSplitPrevFilesRecSafe(recSeqBefore uint64) error {
	prevDirty := filepath.Join(s.Dir, splitPrevFilesDirName, filepath.FromSlash(LedgerDirtyRecordingsFile))
	s.recMu.Lock()
	if s.recSeq != recSeqBefore {
		_ = os.Remove(prevDirty)
	} else if raw, err := os.ReadFile(prevDirty); err == nil {
		dst := splitPath(s.Dir, LedgerDirtyRecordingsFile)
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			s.recMu.Unlock()
			return err
		}
		if err := os.Rename(prevDirty, dst); err != nil {
			s.recMu.Unlock()
			return err
		}
		_ = SyncDir(filepath.Dir(dst))
		s.recSHA = splitSHA256Hex(raw)
		s.recInUse = true
		var restored map[string]string
		if json.Unmarshal(raw, &restored) == nil {
			if restored == nil {
				restored = map[string]string{}
			}
			s.recBase = restored
			s.recBaseSeq = s.lastSavedSeq
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		s.recMu.Unlock()
		return err
	}
	s.recMu.Unlock()
	return restoreSplitPrevFiles(s.Dir)
}

// writeDirtyRecordingsFromSnapshot adopts the snapshot's dirty set as the sidecar's base (unless a newer one was
// adopted already) and writes the sidecar. A single-file store writes it only once the sidecar is in use.
func (s *Store) writeDirtyRecordingsFromSnapshot(p *SaveSnapshot, force bool) (SplitFile, bool, error) {
	if s.Dir == "" {
		return SplitFile{}, false, nil
	}
	s.recMu.Lock()
	defer s.recMu.Unlock()
	if p.seq >= s.recBaseSeq {
		s.recBase = p.dirtyBase
		s.recBaseSeq = p.seq
		// Evict busy-time recExtra entries whose sequence is covered by this snapshot and
		// whose state is already reflected in p.dirtyBase or was explicitly cleared before
		// this save; any MarkRecordingsDirtyDurable arriving after prepareSaveLocked has a
		// strictly higher recMarkSeq and remains untouched in recExtra.
		for k := range s.recExtra {
			markSeq := s.recMarkSeq[k]
			if snapSeq, ok := p.recSnapMarkSeq[k]; ok && markSeq <= snapSeq {
				if _, inBase := p.dirtyBase[k]; inBase {
					delete(s.recExtra, k)
				} else if clearedSeq, cleared := p.recClearedSeq[k]; cleared && markSeq <= clearedSeq {
					delete(s.recExtra, k)
				}
			}
		}
		for k, clearedSeq := range p.recClearedSeq {
			if s.recClearedSeq[k] <= clearedSeq {
				delete(s.recClearedSeq, k)
			}
		}
	}
	if !force && !s.recInUse && len(s.recExtra) == 0 {
		return SplitFile{}, false, nil
	}
	return s.writeDirtyRecordingsRecLocked()
}

// DirtyRecordingsSnapshot captures State.DirtyRecordings and the per-ID out-of-band
// dirty-mark sequences at the start of a pass so commit-time clearing never drops a
// concurrent kb.changed mark that arrived while the pass was running.
type DirtyRecordingsSnapshot struct {
	valid   bool
	reasons map[string]string
	markSeq map[string]uint64
}

// DirtyRecordingsBaseline is the serializable form of DirtyRecordingsSnapshot kept across
// Stage-1 refusal retries so a retry pass can tell whether a recording received a newer
// dirty mark during backoff (or across a process restart where in-memory markSeq reset).
type DirtyRecordingsBaseline struct {
	StoreInstance string            `json:"store_instance,omitempty"`
	Reasons       map[string]string `json:"reasons,omitempty"`
	MarkSeq       map[string]uint64 `json:"mark_seq,omitempty"`
}

// ExportDirtyBaselineLocked converts snap into a serializable baseline tagged with this
// Store instance's identity. Call with Store.mu held.
func (s *Store) ExportDirtyBaselineLocked(snap DirtyRecordingsSnapshot) DirtyRecordingsBaseline {
	b := DirtyRecordingsBaseline{
		Reasons: maps.Clone(snap.reasons),
		MarkSeq: maps.Clone(snap.markSeq),
	}
	if s != nil {
		b.StoreInstance = s.instanceID
	}
	return b
}

// RecordingDirtyChangedSinceBaselineLocked reports whether id received a newer dirty mark
// after base, or cannot be proven unchanged (for example, id is currently dirty after a
// process restart where in-memory recMarkSeq was reset). Call with Store.mu held.
func (s *Store) RecordingDirtyChangedSinceBaselineLocked(id string, base DirtyRecordingsBaseline) bool {
	if s == nil || s.S == nil {
		return false
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	s.recMu.Lock()
	defer s.recMu.Unlock()
	extraReason, hasExtra := s.recExtra[id]
	curStateReason, inState := "", false
	if s.S.DirtyRecordings != nil {
		curStateReason, inState = s.S.DirtyRecordings[id]
	}
	currentlyDirty := (inState && strings.TrimSpace(curStateReason) != "") ||
		(hasExtra && strings.TrimSpace(extraReason) != "")
	sameInstance := base.StoreInstance != "" && base.StoreInstance == s.instanceID
	if !sameInstance {
		// Across a restart, recMarkSeq restarted from 0: if the recording is currently
		// dirty we cannot prove it was not re-dirtied during backoff.
		return currentlyDirty
	}
	baseReason, wasInBase := base.Reasons[id]
	if s.recMarkSeq[id] > base.MarkSeq[id] {
		return true
	}
	if !wasInBase && currentlyDirty {
		return true
	}
	if inState && strings.TrimSpace(curStateReason) != "" && curStateReason != baseReason {
		return true
	}
	if hasExtra && strings.TrimSpace(extraReason) != "" && extraReason != baseReason {
		return true
	}
	return false
}

// SnapshotDirtyRecordingsLocked takes a point-in-time snapshot of dirty recordings
// and their out-of-band mark sequences. Call with Store.mu held.
func (s *Store) SnapshotDirtyRecordingsLocked() DirtyRecordingsSnapshot {
	snap := DirtyRecordingsSnapshot{valid: true}
	if s == nil || s.S == nil {
		return snap
	}
	snap.reasons = maps.Clone(s.S.DirtyRecordings)
	s.recMu.Lock()
	defer s.recMu.Unlock()
	if len(s.recMarkSeq) > 0 {
		snap.markSeq = maps.Clone(s.recMarkSeq)
	}
	return snap
}

// recordingDirtyChangedSinceRecLocked reports whether id received a newer dirty mark
// after snap (either via out-of-band MarkRecordingsDirtyDurable/SaveDirtyRecordingsLocked
// or by mutating State.DirtyRecordings). Call with Store.mu and recMu held.
func (s *Store) recordingDirtyChangedSinceRecLocked(id string, snap DirtyRecordingsSnapshot) (changed bool, extraReason string, hasExtra bool) {
	if !snap.valid {
		return false, "", false
	}
	extraReason, hasExtra = s.recExtra[id]
	snapReason, wasInSnap := snap.reasons[id]
	if s.recMarkSeq[id] > snap.markSeq[id] {
		return true, extraReason, hasExtra
	}
	if !wasInSnap && hasExtra && strings.TrimSpace(extraReason) != "" {
		return true, extraReason, true
	}
	if s.S != nil && s.S.DirtyRecordings != nil {
		if curReason, inState := s.S.DirtyRecordings[id]; inState && (!wasInSnap || curReason != snapReason) {
			return true, extraReason, hasExtra
		}
	}
	return false, extraReason, hasExtra
}

// RecordingDirtyChangedSinceLocked reports whether id received a concurrent dirty mark
// after snap. Call with Store.mu held.
func (s *Store) RecordingDirtyChangedSinceLocked(id string, snap DirtyRecordingsSnapshot) bool {
	if s == nil || s.S == nil {
		return false
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	s.recMu.Lock()
	defer s.recMu.Unlock()
	changed, _, _ := s.recordingDirtyChangedSinceRecLocked(id, snap)
	return changed
}

// ClearDirtyRecordingsLocked removes each id from State.DirtyRecordings unless a
// concurrent dirty mark arrived for that id after snap. Concurrent marks recorded in
// the durable busy-time sidecar are preserved (and mirrored into State.DirtyRecordings)
// so neither memory nor ledger/dirty-recordings.json loses a mid-pass kb.changed event.
// Call with Store.mu held.
func (s *Store) ClearDirtyRecordingsLocked(ids []string, snap DirtyRecordingsSnapshot) (cleared []string, preserved []string) {
	if s == nil || s.S == nil || len(ids) == 0 {
		return nil, nil
	}
	s.recMu.Lock()
	defer s.recMu.Unlock()
	seen := make(map[string]struct{}, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		changed, extraReason, hasExtra := s.recordingDirtyChangedSinceRecLocked(id, snap)
		if changed {
			if hasExtra && strings.TrimSpace(extraReason) != "" {
				if s.S.DirtyRecordings == nil {
					s.S.DirtyRecordings = map[string]string{}
				}
				s.S.DirtyRecordings[id] = extraReason
			}
			preserved = append(preserved, id)
			continue
		}
		if s.S.DirtyRecordings != nil {
			if _, ok := s.S.DirtyRecordings[id]; ok {
				delete(s.S.DirtyRecordings, id)
				cleared = append(cleared, id)
				if _, inExtra := s.recExtra[id]; inExtra {
					if s.recClearedSeq == nil {
						s.recClearedSeq = map[string]uint64{}
					}
					if markSeq := s.recMarkSeq[id]; markSeq >= s.recClearedSeq[id] {
						s.recClearedSeq[id] = markSeq
					}
				}
			}
		}
	}
	return cleared, preserved
}

// PreserveConcurrentDirtyRecordingsLocked mirrors any out-of-band MarkRecordingsDirtyDurable
// marks that arrived after snap back into State.DirtyRecordings before Stage 5 commit,
// protecting marks that arrived during later stages (e.g. consolidation/exits) after an
// earlier stage had already cleared the pre-pass mark. Call with Store.mu held.
func (s *Store) PreserveConcurrentDirtyRecordingsLocked(snap DirtyRecordingsSnapshot) {
	if s == nil || s.S == nil || !snap.valid {
		return
	}
	s.recMu.Lock()
	defer s.recMu.Unlock()
	for id, extraReason := range s.recExtra {
		id = strings.TrimSpace(id)
		extraReason = strings.TrimSpace(extraReason)
		if id == "" || extraReason == "" {
			continue
		}
		if s.recMarkSeq[id] > snap.markSeq[id] {
			if s.S.DirtyRecordings == nil {
				s.S.DirtyRecordings = map[string]string{}
			}
			s.S.DirtyRecordings[id] = extraReason
		}
	}
}

// MarkRecordingsDirtyDurable records changed recordings in ledger/dirty-recordings.json at once, without the store's
// lock, state.json or a snapshot publication: the next daily pass that runs after a restart still re-reads them.
// They join State.DirtyRecordings when the caller next holds the lock (or at the next open).
func (s *Store) MarkRecordingsDirtyDurable(dirty map[string]string) error {
	if s == nil || s.Dir == "" || len(dirty) == 0 {
		return nil
	}
	s.inFlightSaves.Add(1)
	defer s.inFlightSaves.Add(-1)
	s.recMu.Lock()
	defer s.recMu.Unlock()
	if s.recExtra == nil {
		s.recExtra = map[string]string{}
	}
	if s.recMarkSeq == nil {
		s.recMarkSeq = map[string]uint64{}
	}
	s.recSeq++
	for k, v := range dirty {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		v = strings.TrimSpace(v)
		if v == "" {
			v = "changed"
		}
		s.recExtra[k] = v
		s.recMarkSeq[k] = s.recSeq
	}
	_, _, err := s.writeDirtyRecordingsRecLocked()
	return err
}

// SaveDirtyRecordingsLocked persists State.DirtyRecordings to ledger/dirty-recordings.json alone: no state.json
// rewrite and no snapshot publication (a dirty mark changes nothing memory.entries serves). merged names the marks
// the caller just put into State.DirtyRecordings: they leave the busy-time set (MarkRecordingsDirtyDurable). Call
// it with the store's lock held.
func (s *Store) SaveDirtyRecordingsLocked(merged map[string]string) error {
	if s == nil || s.S == nil || s.Dir == "" || s.fenced() {
		return nil // fenced: the marks stay in the busy-time set, which the file already holds
	}
	if _, err := os.Stat(filepath.Join(s.Dir, "state.json")); errors.Is(err, os.ErrNotExist) {
		// Nothing saved yet: the first save creates state.json (with the dirty set in it).
		s.recMu.Lock()
		if len(merged) > 0 {
			if s.recMarkSeq == nil {
				s.recMarkSeq = map[string]uint64{}
			}
			s.recSeq++
		}
		for k := range merged {
			k = strings.TrimSpace(k)
			if k == "" {
				continue
			}
			s.recMarkSeq[k] = s.recSeq
			delete(s.recExtra, k)
		}
		s.recMu.Unlock()
		return s.Save()
	}
	s.saveSeq++
	seq := s.saveSeq
	base := maps.Clone(s.S.DirtyRecordings)
	if base == nil {
		base = map[string]string{}
	}
	s.inFlightSaves.Add(1)
	defer s.inFlightSaves.Add(-1)
	s.recMu.Lock()
	defer s.recMu.Unlock()
	s.recBase = base
	s.recBaseSeq = seq
	if len(merged) > 0 {
		if s.recMarkSeq == nil {
			s.recMarkSeq = map[string]uint64{}
		}
		s.recSeq++
	}
	for k := range merged {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		s.recMarkSeq[k] = s.recSeq
		if _, ok := base[k]; ok {
			delete(s.recExtra, k)
		}
	}
	_, _, err := s.writeDirtyRecordingsRecLocked()
	return err
}

// DirtyRecordingsSidecar returns the dirty-recording set the sidecar currently records (tests).
func (s *Store) DirtyRecordingsSidecar() map[string]string {
	if s == nil || s.Dir == "" {
		return nil
	}
	b, err := os.ReadFile(splitPath(s.Dir, LedgerDirtyRecordingsFile))
	if err != nil {
		return nil
	}
	var m map[string]string
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	return m
}

// ---- epochs ----

// SaveEpochsOnly persists ForgetEpoch, ForgottenSources and AuthoritativeReadEpochs. A split store writes
// ledger/epochs.json alone (state.json is not rewritten); a single-file store saves the hot state (SaveHotStateOnly).
// It returns false without writing when the cold tier is loaded, as SaveHotStateOnly does. Call it with the store's
// lock held.
func (s *Store) SaveEpochsOnly() (bool, error) {
	if s == nil || s.S == nil {
		return false, nil
	}
	if s.split == nil {
		return s.SaveHotStateOnly()
	}
	if s.cold != nil && s.coldLoaded {
		return false, nil
	}
	if s.Dir == "" {
		return true, nil
	}
	if s.fenced() {
		return false, nil
	}
	b, n, err := encodeEpochs(s.S)
	if err != nil {
		return false, err
	}
	s.saveSeq++
	seq := s.saveSeq
	now := s.nowTime()
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	rt := s.split
	c, err := rt.writeDomainFile(epochsDomain(), b, n)
	if err != nil {
		return false, err
	}
	rt.domainSeq[LedgerEpochsFile] = seq
	if c && rt.man != nil {
		if err := rt.writeManifestLedgerRowUpdate(now, seq, LedgerEpochsFile, rt.files[LedgerEpochsFile]); err != nil {
			return false, err
		}
	}
	return true, nil
}

// ---- history staging log ----

func (s *Store) historyStagePath() string {
	return splitPath(s.Dir, historyStagedRelPath)
}

// StageHistoryEntries durably appends history-lane entries to history/staged-entries.jsonl (fsynced) so they
// survive a crash before the next state save; that save (when nothing was staged after its snapshot) empties the
// log. On open, a staged entry the state has neither hot nor cold is added back. Call it with the store's lock held
// (so a save's snapshot either holds the staged entries or sees the log grow after it).
func (s *Store) StageHistoryEntries(es []*entry.Entry) error {
	if s == nil || s.Dir == "" || len(es) == 0 {
		return nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for _, e := range es {
		if e == nil || e.ID == "" {
			continue
		}
		if err := enc.Encode(e); err != nil {
			return err
		}
	}
	if buf.Len() == 0 {
		return nil
	}
	s.inFlightSaves.Add(1)
	defer s.inFlightSaves.Add(-1)
	s.histStageMu.Lock()
	defer s.histStageMu.Unlock()
	path := s.historyStagePath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	s.histStageSize += int64(buf.Len())
	return nil
}

// HistoryStagedBytes returns the bytes in history/staged-entries.jsonl not yet covered by a state save.
func (s *Store) HistoryStagedBytes() int64 {
	if s == nil {
		return 0
	}
	s.histStageMu.Lock()
	defer s.histStageMu.Unlock()
	return s.histStageSize
}

// historyStageOffset is the staging log's absolute length: everything staged so far.
func (s *Store) historyStageOffset() int64 {
	s.histStageMu.Lock()
	defer s.histStageMu.Unlock()
	return s.histStageBase + s.histStageSize
}

// truncateHistoryStageIfCovered drops what a committed save's snapshot covered from the staging log: off is the
// log's absolute length (histStageBase + histStageSize) when the snapshot was taken, so a save landing after a newer
// one has nothing left to drop.
func (s *Store) truncateHistoryStageIfCovered(off int64) {
	if s == nil || s.Dir == "" || off <= 0 {
		return
	}
	s.histStageMu.Lock()
	defer s.histStageMu.Unlock()
	rel := off - s.histStageBase
	if rel <= 0 || s.histStageSize == 0 {
		return
	}
	path := s.historyStagePath()
	if rel >= s.histStageSize {
		if err := os.Truncate(path, 0); err == nil {
			s.histStageBase += s.histStageSize
			s.histStageSize = 0
		}
		return
	}
	b, err := os.ReadFile(path)
	if err != nil || int64(len(b)) < s.histStageSize {
		return
	}
	if err := writeAtomic(path, b[rel:s.histStageSize]); err == nil {
		s.histStageBase += rel
		s.histStageSize -= rel
	}
}

// replayHistoryStageLocked adds back staged history entries that the state has neither hot nor cold (a crash after
// a unit was staged and before a save covered it). A torn last line is cut off. Call it from Open.
func (s *Store) replayHistoryStageLocked() int {
	return s.replayHistoryStageInternalLocked(false)
}

// replayHistoryStageReadOnlyLocked mirrors replayHistoryStageLocked in memory
// without truncating or modifying history/staged-entries.jsonl on disk.
func (s *Store) replayHistoryStageReadOnlyLocked() int {
	return s.replayHistoryStageInternalLocked(true)
}

func (s *Store) replayHistoryStageInternalLocked(readOnly bool) int {
	if s == nil || s.Dir == "" || s.S == nil {
		return 0
	}
	path := s.historyStagePath()
	b, err := os.ReadFile(path)
	if err != nil || len(b) == 0 {
		return 0
	}
	added := 0
	var valid int64
	rest := b
	for len(rest) > 0 {
		i := bytes.IndexByte(rest, '\n')
		if i < 0 {
			break
		}
		line := rest[:i]
		rest = rest[i+1:]
		var e entry.Entry
		if err := json.Unmarshal(line, &e); err != nil {
			break
		}
		valid += int64(i + 1)
		if e.ID == "" || s.S.Entries[e.ID] != nil || s.S.ColdEntryByID(e.ID) != nil {
			continue
		}
		if e.Evidence = dropForgottenEvidence(e.Evidence, s.S.ForgottenSources); len(e.Evidence) == 0 {
			continue // everything it rested on was forgotten after it was staged
		}
		if e.Claims != nil && e.Claims.V >= 1 && e.Claims.V <= entry.ClaimsVersion && len(s.S.ForgottenSources) > 0 {
			for _, u := range e.Claims.Units() {
				if refFromForgottenSource(u, s.S.ForgottenSources) {
					_, _ = e.Claims.ForgetUnit(u)
				}
			}
		}
		ep := &e
		InternEntry(ep)
		s.PutNewEntry(ep)
		added++
	}
	if !readOnly && valid < int64(len(b)) {
		_ = os.Truncate(path, valid)
	}
	s.histStageMu.Lock()
	s.histStageSize = valid
	s.histStageMu.Unlock()
	return added
}

// dropForgottenEvidence removes the rows from a forgotten source, matched as a forget matches them: the unit id of
// the ref ("<kind>/<id>") starts with "<source>-".
func dropForgottenEvidence(ev []entry.Evidence, forgotten map[string]uint64) []entry.Evidence {
	if len(forgotten) == 0 {
		return ev
	}
	out := ev[:0]
	for _, row := range ev {
		if !refFromForgottenSource(row.Ref, forgotten) {
			out = append(out, row)
		}
	}
	return out
}

// RefFromForgottenSource reports whether ref ("<kind>/<id>", or a claims unit of that form) is from a forgotten
// source.
func RefFromForgottenSource(ref string, forgotten map[string]uint64) bool {
	return refFromForgottenSource(ref, forgotten)
}

// refFromForgottenSource reports whether ref ("<kind>/<id>", or a claims unit of that form) is from a forgotten
// source.
func refFromForgottenSource(ref string, forgotten map[string]uint64) bool {
	_, id, _ := strings.Cut(ref, "/")
	for src := range forgotten {
		if src != "" && strings.HasPrefix(id, src+"-") {
			return true
		}
	}
	return false
}
