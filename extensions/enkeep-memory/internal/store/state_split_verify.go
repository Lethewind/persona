package store

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

type splitVerifyOptions struct {
	ctx                context.Context
	expectedReportSums map[string]string
	allowDirtyAdvance  bool
	manifestPath       string
	stagedFiles        map[string]string
}

var errSplitDirtyManifestMismatch = errors.New("state split: dirty recordings manifest mismatch")

// verifySplitStateStreaming verifies a split core file at pendingPath together with dir's split-manifest.json,
// evidence sidecar + sparse index, ledger sidecars, and archive/run-reports without materializing a second full
// *State or entries map in memory. The returned *SplitFingerprint is field-for-field identical to
// loadSplitStateFile + ComputeSplitFingerprint.
func verifySplitStateStreaming(dir, pendingPath string, now time.Time) (*SplitFingerprint, error) {
	return verifySplitStateStreamingWith(dir, pendingPath, now, splitVerifyOptions{})
}

func verifySplitStateStreamingWith(dir, pendingPath string, now time.Time, opts splitVerifyOptions) (*SplitFingerprint, error) {
	if err := ctxErr(opts.ctx); err != nil {
		return nil, err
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
	if man.SchemaVersion != SplitSchemaVersion {
		return nil, fmt.Errorf("state split: manifest schema %d is not supported (want %d)", man.SchemaVersion, SplitSchemaVersion)
	}
	if !isSupportedSplitReaderVersion(man.MinReaderVersion) {
		return nil, fmt.Errorf("state split: manifest min_reader_version %d (want %d, %d or %d)",
			man.MinReaderVersion, SplitV3ReaderVersion, SplitV4ReaderVersion, SplitReaderVersion)
	}

	evCur, err := openEvidenceStreamCursor(dir, man.Evidence)
	if err != nil {
		return nil, err
	}
	defer evCur.close()

	f, err := os.Open(pendingPath)
	if err != nil {
		return nil, err
	}
	br := bufio.NewReaderSize(f, stateStreamBufSize)
	dec := json.NewDecoder(br)
	tok, err := dec.Token()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		_ = f.Close()
		return nil, fmt.Errorf("state split: expected JSON object in %s, found %v", filepath.Base(pendingPath), tok)
	}

	coreState := &State{}
	idx := stateFields()
	v := reflect.ValueOf(coreState).Elem()
	fp := &SplitFingerprint{Ledger: make(map[string]string, len(ledgerDomains)+1)}
	allHash, liveHash := sha256.New(), sha256.New()
	unsortedEntries := false
	sawInlineEntries := false

	for dec.More() {
		if err := ctxErr(opts.ctx); err != nil {
			_ = f.Close()
			return nil, err
		}
		kt, err := dec.Token()
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		key, _ := kt.(string)
		switch key {
		case "entries":
			sawInlineEntries = true
			unsorted, err := streamVerifyEntries(dec, opts.ctx, evCur, fp, allHash, liveHash)
			if err != nil {
				_ = f.Close()
				return nil, err
			}
			if unsorted {
				unsortedEntries = true
			}
		case "done", "items":
			// ComputeSplitFingerprint clears Done and Items before hashing CoreSHA256; validate structure without retaining.
			if err := skipJSONMapStream(dec, opts.ctx); err != nil {
				_ = f.Close()
				return nil, fmt.Errorf("state split: %s: %w", key, err)
			}
		case splitCoreMarkKey:
			var m splitCoreMark
			if err := dec.Decode(&m); err != nil {
				_ = f.Close()
				return nil, fmt.Errorf("state split: %s: %w", splitCoreMarkKey, err)
			}
			coreState.splitMark = &m
		default:
			i, ok := idx.exact[key]
			if !ok {
				i, ok = idx.fold(key)
			}
			if !ok {
				var skip json.RawMessage
				if err := dec.Decode(&skip); err != nil {
					_ = f.Close()
					return nil, err
				}
				continue
			}
			if err := dec.Decode(v.Field(i).Addr().Interface()); err != nil {
				_ = f.Close()
				return nil, fmt.Errorf("state split: %s: %w", key, err)
			}
		}
		if unsortedEntries {
			break
		}
	}

	if unsortedEntries {
		_ = f.Close()
		evCur.close()
		return verifySplitStateUnsortedFallback(dir, pendingPath, now, man, opts)
	}

	if _, err := dec.Token(); err != nil { // closing brace
		_ = f.Close()
		return nil, err
	}
	if extra, err := dec.Token(); !errors.Is(err, io.EOF) {
		_ = f.Close()
		if err != nil {
			return nil, fmt.Errorf("state split: trailing content in %s: %w", filepath.Base(pendingPath), err)
		}
		return nil, fmt.Errorf("state split: unexpected trailing token %v in %s", extra, filepath.Base(pendingPath))
	}
	if err := f.Close(); err != nil {
		return nil, err
	}

	if !isSplitState(coreState) {
		return nil, errors.New("state split: the core has no split mark")
	}
	mark := coreState.splitMark
	coreReaderVersion := coreState.MinReaderVersion
	if err := validateSplitVersionMatch(coreReaderVersion, man.MinReaderVersion); err != nil {
		return nil, err
	}
	if err := validateCoreMarkAgainstManifest(mark, man); err != nil {
		return nil, err
	}
	if coreReaderVersion == SplitReaderVersion {
		if sawInlineEntries && fp.Entries > 0 {
			return nil, fmt.Errorf("state split: v5 core must not carry inline entries (%d found)", fp.Entries)
		}
		if err := verifySplitEntriesV5Streaming(dir, man, mark, opts.ctx, evCur, fp, allHash, liveHash); err != nil {
			return nil, err
		}
	}
	if err := evCur.finish(mark.EvidenceEntries); err != nil {
		return nil, err
	}
	fp.EntriesSHA256 = hex.EncodeToString(allHash.Sum(nil))
	fp.LiveEntriesSHA256 = hex.EncodeToString(liveHash.Sum(nil))

	// Compute CoreSHA256 identically to ComputeSplitFingerprint, then release coreState before reading ledgers.
	coreDirty := coreState.DirtyRecordings
	coreInline := &State{
		Rejections:    coreState.Rejections,
		Proposals:     coreState.Proposals,
		Digests:       coreState.Digests,
		Usage:         coreState.Usage,
		Funnel:        coreState.Funnel,
		Samples:       coreState.Samples,
		Readings:      coreState.Readings,
		SpeakerChecks: coreState.SpeakerChecks,
	}
	coreState.MinReaderVersion = mark.BaseMinReaderVersion
	coreState.splitMark = nil
	coreState.init(now)
	cp := *coreState
	cp.Entries = nil
	cp.Done = nil
	cp.Items = nil
	clearLedgerFields(&cp)
	cb, err := json.Marshal(&cp)
	if err != nil {
		return nil, err
	}
	fp.CoreSHA256 = splitSHA256Hex(cb)
	coreState = nil

	if err := verifySplitLedgersStreaming(dir, man, now, coreReaderVersion, coreDirty, coreInline, fp, opts); err != nil {
		return nil, err
	}
	return fp, nil
}

// validateCoreMarkAgainstManifest cross-checks state.json's split_core mark against split-manifest.json
// so neither the sorted streaming path nor the unsorted fallback can accept mismatched sequence numbers
// or evidence generations/lengths/entry counts.
func validateCoreMarkAgainstManifest(mark *splitCoreMark, man *SplitManifest) error {
	if mark == nil {
		return errors.New("state split: no split_core mark")
	}
	if man == nil {
		return fmt.Errorf("state split: %s is missing", SplitManifestName)
	}
	if mark.Schema != SplitSchemaVersion {
		return fmt.Errorf("state split: core mark schema %d (want %d)", mark.Schema, SplitSchemaVersion)
	}
	if man.SchemaVersion != SplitSchemaVersion {
		return fmt.Errorf("state split: manifest schema %d is not supported (want %d)", man.SchemaVersion, SplitSchemaVersion)
	}
	if mark.Seq != man.Seq {
		return fmt.Errorf("state split: core mark seq %d != manifest seq %d", mark.Seq, man.Seq)
	}
	if mark.EvidenceGen != man.Evidence.Gen || mark.EvidenceBytes != man.Evidence.Bytes || mark.EvidenceEntries != man.Evidence.Entries {
		return fmt.Errorf("state split: core mark evidence (gen=%d bytes=%d entries=%d) != manifest (gen=%d bytes=%d entries=%d)",
			mark.EvidenceGen, mark.EvidenceBytes, mark.EvidenceEntries,
			man.Evidence.Gen, man.Evidence.Bytes, man.Evidence.Entries)
	}
	if man.MinReaderVersion == SplitReaderVersion {
		if mark.EntriesGen <= 0 || mark.MemberSummaryGen <= 0 {
			return fmt.Errorf("state split: v5 core mark missing entries/member_summary generations (%d/%d)",
				mark.EntriesGen, mark.MemberSummaryGen)
		}
		if mark.EntriesGen != man.HotEntries.Gen || mark.EntriesBytes != man.HotEntries.Bytes || mark.EntriesCount != man.HotEntries.Entries {
			return fmt.Errorf("state split: core mark hot_entries (gen=%d bytes=%d count=%d) != manifest (gen=%d bytes=%d count=%d)",
				mark.EntriesGen, mark.EntriesBytes, mark.EntriesCount,
				man.HotEntries.Gen, man.HotEntries.Bytes, man.HotEntries.Entries)
		}
		if mark.MemberSummaryGen != man.MemberSummaries.Gen || mark.MemberSummaryBytes != man.MemberSummaries.Bytes || mark.MemberSummaryCount != man.MemberSummaries.Entries {
			return fmt.Errorf("state split: core mark member_summaries (gen=%d bytes=%d count=%d) != manifest (gen=%d bytes=%d count=%d)",
				mark.MemberSummaryGen, mark.MemberSummaryBytes, mark.MemberSummaryCount,
				man.MemberSummaries.Gen, man.MemberSummaries.Bytes, man.MemberSummaries.Entries)
		}
	} else {
		if mark.EntriesGen != 0 || mark.MemberSummaryGen != 0 || man.HotEntries.Gen != 0 || man.MemberSummaries.Gen != 0 {
			return fmt.Errorf("state split: v%d split unexpectedly carries entries sidecar references", man.MinReaderVersion)
		}
	}
	return nil
}

// verifySplitStateUnsortedFallback handles split cores whose entries map was not written in sorted key order
// (e.g. legacy or externally generated files) while still enforcing manifest, evidence, core-mark, and run-report checks.
func verifySplitStateUnsortedFallback(dir, pendingPath string, now time.Time, man *SplitManifest, opts splitVerifyOptions) (*SplitFingerprint, error) {
	if err := ctxErr(opts.ctx); err != nil {
		return nil, err
	}
	st, err := loadSplitStateFileWithManifest(dir, pendingPath, now, man, opts.manifestPath)
	if err != nil {
		return nil, err
	}
	dummyFP := &SplitFingerprint{Ledger: map[string]string{}}
	if err := verifySplitLedgersStreaming(dir, man, now, man.MinReaderVersion, nil, st, dummyFP, opts); err != nil {
		return nil, err
	}
	if err := verifyEvidenceFileIntegrity(dir, man.Evidence); err != nil {
		return nil, err
	}
	return ComputeSplitFingerprint(st, now, nil)
}

func streamVerifyEntries(dec *json.Decoder, ctx context.Context, evCur *evidenceStreamCursor, fp *SplitFingerprint, allHash, liveHash hash.Hash) (unsorted bool, err error) {
	tok, err := dec.Token()
	if err != nil {
		return false, fmt.Errorf("state split: entries: %w", err)
	}
	if tok == nil {
		return false, nil
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return false, fmt.Errorf("state split: entries: expected object, found %v", tok)
	}

	var prevID string
	hasPrev := false
	seen := 0
	var zeroSep = []byte{0}
	var nlSep = []byte{'\n'}
	var nullBytes = []byte("null")

	for dec.More() {
		seen++
		if seen&0xff == 0 {
			if err := ctxErr(ctx); err != nil {
				return false, err
			}
		}
		kt, err := dec.Token()
		if err != nil {
			return false, fmt.Errorf("state split: entries key: %w", err)
		}
		id, _ := kt.(string)
		if hasPrev && id <= prevID {
			return true, nil
		}
		prevID = id
		hasPrev = true

		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return false, fmt.Errorf("state split: entry %s: %w", id, err)
		}
		if bytes.Equal(bytes.TrimSpace(raw), nullBytes) {
			if _, hasEv, err := evCur.lookup(id); err != nil {
				if errors.Is(err, errEvidenceCursorOutOfOrder) {
					return true, nil
				}
				return false, err
			} else if hasEv {
				return false, fmt.Errorf("state split: evidence sidecar names nil entry %s", id)
			}
			allHash.Write([]byte(id))
			allHash.Write(zeroSep)
			allHash.Write(nullBytes)
			allHash.Write(nlSep)
			fp.Entries++
			continue
		}

		var wrap struct {
			entry.Entry
			EvExt bool `json:"ev_ext"`
			EvCnt int  `json:"ev_cnt"`
		}
		if err := json.Unmarshal(raw, &wrap); err != nil {
			return false, fmt.Errorf("state split: decode entry %s: %w", id, err)
		}
		ev, hasEv, err := evCur.lookup(id)
		if err != nil {
			if errors.Is(err, errEvidenceCursorOutOfOrder) {
				return true, nil
			}
			return false, err
		}
		if wrap.EvExt {
			if !hasEv {
				return false, fmt.Errorf("state split: entry %s marked ev_ext but missing from evidence sidecar", id)
			}
			if wrap.EvCnt > 0 && len(ev) != wrap.EvCnt {
				return false, fmt.Errorf("state split: entry %s ev_cnt=%d != sidecar rows=%d", id, wrap.EvCnt, len(ev))
			}
		}
		if hasEv {
			wrap.Entry.Evidence = ev
		}
		b, err := json.Marshal(&wrap.Entry)
		if err != nil {
			return false, fmt.Errorf("state split: fingerprint %s: %w", id, err)
		}
		allHash.Write([]byte(id))
		allHash.Write(zeroSep)
		allHash.Write(b)
		allHash.Write(nlSep)
		fp.Entries++
		fp.EvidenceRows += len(wrap.Entry.Evidence)
		if wrap.Entry.Live() {
			fp.LiveEntries++
			liveHash.Write([]byte(id))
			liveHash.Write(zeroSep)
			liveHash.Write(b)
			liveHash.Write(nlSep)
		}
		if !historyOnlyEntry(&wrap.Entry) {
			fp.NonHistoryEntries++
		}
	}
	if _, err := dec.Token(); err != nil { // closing brace
		return false, fmt.Errorf("state split: entries close: %w", err)
	}
	return false, nil
}

func skipJSONMapStream(dec *json.Decoder, ctx context.Context) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok == nil {
		return nil
	}
	d, ok := tok.(json.Delim)
	if !ok || d != '{' {
		return fmt.Errorf("expected object or null, found %v", tok)
	}
	n := 0
	for dec.More() {
		n++
		if n&0xff == 0 {
			if err := ctxErr(ctx); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil {
			return err
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}

func verifySplitLedgersStreaming(dir string, man *SplitManifest, now time.Time, coreReaderVersion int, coreDirty map[string]string, coreInline *State, fp *SplitFingerprint, opts splitVerifyOptions) error {
	readChecked := func(rel string) ([]byte, error) {
		p := splitPath(dir, rel)
		if staged, ok := opts.stagedFiles[rel]; ok && staged != "" {
			p = staged
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("state split: %s: %w", rel, err)
		}
		row, ok := man.Files[rel]
		if !ok {
			return nil, fmt.Errorf("state split: manifest missing row for %s", rel)
		}
		if int64(len(raw)) != row.Bytes {
			return nil, fmt.Errorf("state split: %s bytes=%d != manifest %d", rel, len(raw), row.Bytes)
		}
		if got := splitSHA256Hex(raw); got != row.SHA256 {
			return nil, fmt.Errorf("state split: %s sha256 mismatch", rel)
		}
		return raw, nil
	}

	// SeenSessions spans hot + archive sidecars; decode both into one temporary State, then discard.
	if err := ctxErr(opts.ctx); err != nil {
		return err
	}
	seenSt := &State{}
	for _, rel := range []string{LedgerSeenSessionsFile, LedgerSeenArchiveFile} {
		raw, err := readChecked(rel)
		if err != nil {
			return err
		}
		if err := decodeSeenSessions(raw, seenSt); err != nil {
			return fmt.Errorf("state split: %s: %w", rel, err)
		}
	}
	for _, rel := range []string{LedgerSeenSessionsFile, LedgerSeenArchiveFile} {
		d, ok := ledgerDomainByFile(rel)
		if !ok {
			return fmt.Errorf("state split: unknown ledger domain %s", rel)
		}
		b, _, err := d.encode(seenSt, now)
		if err != nil {
			return err
		}
		fp.Ledger[rel] = splitSHA256Hex(b)
	}
	fp.SeenSessions = len(seenSt.SeenSessions)
	seenSt = nil

	// Remaining ledger domains are independent; verify one at a time and release immediately.
	for _, d := range ledgerDomains {
		if d.file == LedgerSeenSessionsFile || d.file == LedgerSeenArchiveFile {
			continue
		}
		if err := ctxErr(opts.ctx); err != nil {
			return err
		}
		var tmp *State
		if _, inMan := man.Files[d.file]; !inMan && d.optionalInV3 &&
			coreReaderVersion == SplitLegacyReaderVersion && man.MinReaderVersion == SplitLegacyReaderVersion {
			// Earlier v3 split state where this domain remained inline in state.json.
			tmp = &State{}
			if coreInline != nil {
				switch d.file {
				case LedgerRejectionsFile:
					tmp.Rejections = coreInline.Rejections
				case LedgerProposalsFile:
					tmp.Proposals = coreInline.Proposals
				case LedgerDigestsFile:
					tmp.Digests = coreInline.Digests
				case LedgerTelemetryFile:
					tmp.Usage = coreInline.Usage
					tmp.Funnel = coreInline.Funnel
					tmp.Samples = coreInline.Samples
					tmp.Readings = coreInline.Readings
					tmp.SpeakerChecks = coreInline.SpeakerChecks
				}
			}
		} else {
			raw, err := readChecked(d.file)
			if err != nil {
				return err
			}
			tmp = &State{}
			if err := d.decode(raw, tmp, dir); err != nil {
				return fmt.Errorf("state split: %s: %w", d.file, err)
			}
		}
		switch d.file {
		case LedgerGraphFile:
			if tmp.Graph == nil {
				tmp.Graph = &Graph{}
			}
			tmp.Graph.init()
			fp.GraphNodes = len(tmp.Graph.Nodes)
		case LedgerTriageFile:
			if tmp.Triage == nil {
				tmp.Triage = map[string]*TriageTag{}
			}
			fp.Triage = len(tmp.Triage)
		case LedgerKBProjectsFile:
			if tmp.Exits != nil {
				fp.KBProjects = len(tmp.Exits.Projects)
			}
		case LedgerDigsFile:
			fp.Digs = len(tmp.Digs)
		case LedgerCorrectionsFile:
			fp.Corrections = len(tmp.Corrections)
		case LedgerAppliedFile:
			fp.Applied = len(tmp.Applied)
		case LedgerAdmittedFile:
			if tmp.Admitted == nil {
				tmp.Admitted = map[string][]string{}
			}
			fp.AdmittedDays = len(tmp.Admitted)
		case LedgerRunsIndexFile:
			fp.Runs = len(tmp.Runs)
			if opts.expectedReportSums != nil {
				if err := verifyInlineRunReportSums(tmp.Runs, opts.expectedReportSums); err != nil {
					return err
				}
			}
		case LedgerRejectionsFile:
			fp.Rejections = len(tmp.Rejections)
		case LedgerProposalsFile:
			fp.Proposals = len(tmp.Proposals)
		case LedgerDigestsFile:
			if tmp.Digests == nil {
				tmp.Digests = map[string]*Digest{}
			}
			fp.Digests = len(tmp.Digests)
		case LedgerTelemetryFile:
			if tmp.Funnel == nil {
				tmp.Funnel = map[string]Funnel{}
			}
			if tmp.Samples == nil {
				tmp.Samples = map[string][]string{}
			}
			fp.Usage = len(tmp.Usage)
			fp.FunnelDays = len(tmp.Funnel)
			fp.SampleWeeks = len(tmp.Samples)
			fp.Readings = len(tmp.Readings)
			fp.SpeakerChecks = len(tmp.SpeakerChecks)
		}
		b, _, err := d.encode(tmp, now)
		if err != nil {
			return err
		}
		fp.Ledger[d.file] = splitSHA256Hex(b)
	}

	// Dirty recordings sidecar (checked against manifest unless a concurrent MarkRecordingsDirtyDurable updated it).
	if err := ctxErr(opts.ctx); err != nil {
		return err
	}
	dirtySt := &State{DirtyRecordings: coreDirty}
	dirtyPath := splitPath(dir, LedgerDirtyRecordingsFile)
	if staged, ok := opts.stagedFiles[LedgerDirtyRecordingsFile]; ok && staged != "" {
		dirtyPath = staged
	}
	rawDirty, err := mergeDirtyRecordingsFilePath(dirtyPath, dirtySt)
	if err != nil {
		return err
	}
	row, ok := man.Files[LedgerDirtyRecordingsFile]
	if !ok {
		return fmt.Errorf("state split: manifest missing row for %s", LedgerDirtyRecordingsFile)
	}
	if rawDirty == nil {
		return fmt.Errorf("state split: %s is missing", LedgerDirtyRecordingsFile)
	}
	if !opts.allowDirtyAdvance {
		if int64(len(rawDirty)) != row.Bytes || splitSHA256Hex(rawDirty) != row.SHA256 {
			return fmt.Errorf("%w: %s bytes=%d manifest_bytes=%d", errSplitDirtyManifestMismatch, LedgerDirtyRecordingsFile, len(rawDirty), row.Bytes)
		}
	}
	db, err := encodeJSONValue(dirtyOrEmpty(dirtySt.DirtyRecordings))
	if err != nil {
		return err
	}
	fp.Ledger[LedgerDirtyRecordingsFile] = splitSHA256Hex(db)
	fp.DirtyRecordings = len(dirtySt.DirtyRecordings)
	return nil
}

func ledgerDomainByFile(rel string) (ledgerDomain, bool) {
	for _, d := range ledgerDomains {
		if d.file == rel {
			return d, true
		}
	}
	return ledgerDomain{}, false
}

func verifyInlineRunReportSums(runs []*Run, expected map[string]string) error {
	seen := make(map[string]bool, len(expected))
	for _, r := range runs {
		if r == nil || r.Report == "" || !safeRunReportID(r.ID) || seen[r.ID] {
			continue
		}
		want, ok := expected[r.ID]
		if !ok {
			return fmt.Errorf("state split: unexpected inline run report %s", r.ID)
		}
		if got := splitSHA256Hex([]byte(r.Report)); got != want {
			return fmt.Errorf("state split: run report %s content mismatch", r.ID)
		}
		seen[r.ID] = true
	}
	if len(seen) != len(expected) {
		return fmt.Errorf("state split: verified %d inline run reports, expected %d", len(seen), len(expected))
	}
	return nil
}

// evidenceStreamCursor streams evidence/hot-evidence-gen-<N>.jsonl in ascending entry-ID order for
// O(1)-memory lockstep verification against a sorted split core.
type evidenceStreamCursor struct {
	dataDir       string
	gen           int
	limit         int64
	sortedBytes   int64
	wantSortedSHA string
	wantRecords   int
	wantEntries   int

	f             *os.File
	idx           *evidenceIndexFile
	br            *bufio.Reader
	sortedHash    hash.Hash
	sortedOff     int64
	sortedRecords int
	sparsePos     int
	prevSortedID  string
	hasPrevSorted bool

	curValid bool
	curID    string
	curEv    []entry.Evidence

	tail        map[string]int64 // id -> offset in [sortedBytes, limit), or -1 if deleted
	tailLive    int
	tailMatched map[string]bool
	tailRecords int

	sortedMatched int
}

func openEvidenceStreamCursor(dataDir string, ref SplitEvidenceRef) (*evidenceStreamCursor, error) {
	if ref.Gen < 0 || ref.Bytes < 0 || ref.Records < 0 || ref.Entries < 0 {
		return nil, fmt.Errorf("state split: invalid manifest evidence ref: %+v", ref)
	}
	c := &evidenceStreamCursor{
		dataDir:       dataDir,
		gen:           ref.Gen,
		limit:         ref.Bytes,
		wantSortedSHA: ref.SortedSHA256,
		wantRecords:   ref.Records,
		wantEntries:   ref.Entries,
	}
	if ref.Gen == 0 {
		if ref.Bytes != 0 || ref.Records != 0 || ref.Entries != 0 {
			return nil, fmt.Errorf("state split: evidence gen 0 with non-zero ref %+v", ref)
		}
		return c, nil
	}
	idx, err := readEvidenceIndex(dataDir, ref.Gen)
	if err != nil {
		return nil, err
	}
	if idx == nil && ref.SortedSHA256 != "" {
		return nil, fmt.Errorf("state split: evidence index for gen %d is missing", ref.Gen)
	}
	if idx != nil {
		if idx.SortedBytes < 0 || idx.SortedBytes > ref.Bytes {
			return nil, fmt.Errorf("state split: evidence index sorted_bytes %d > committed bytes %d", idx.SortedBytes, ref.Bytes)
		}
		if ref.SortedSHA256 != "" && idx.SortedSHA256 != ref.SortedSHA256 {
			return nil, errors.New("state split: evidence index sorted_sha256 != manifest sorted_sha256")
		}
		if len(idx.Sparse) > 0 && idx.Every <= 0 {
			return nil, fmt.Errorf("state split: evidence index has invalid stride %d", idx.Every)
		}
		c.idx = idx
		c.sortedBytes = idx.SortedBytes
	}

	f, err := os.Open(evidenceGenPath(dataDir, ref.Gen))
	if err != nil {
		return nil, fmt.Errorf("state split: evidence sidecar: %w", err)
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if fi.Size() < ref.Bytes {
		_ = f.Close()
		return nil, fmt.Errorf("state split: evidence sidecar size %d < expected %d", fi.Size(), ref.Bytes)
	}
	c.f = f
	if c.sortedBytes > 0 {
		c.br = bufio.NewReaderSize(io.NewSectionReader(f, 0, c.sortedBytes), evidenceReadBufSize)
	}
	c.sortedHash = sha256.New()

	if ref.Bytes > c.sortedBytes {
		if err := c.scanTail(); err != nil {
			_ = f.Close()
			c.f = nil
			return nil, err
		}
	}
	return c, nil
}

func (c *evidenceStreamCursor) close() {
	if c != nil && c.f != nil {
		_ = c.f.Close()
		c.f = nil
	}
}

func (c *evidenceStreamCursor) scanTail() error {
	c.tail = map[string]int64{}
	c.tailMatched = map[string]bool{}
	br := bufio.NewReaderSize(io.NewSectionReader(c.f, c.sortedBytes, c.limit-c.sortedBytes), evidenceReadBufSize)
	off := c.sortedBytes
	for off < c.limit {
		line, rerr := br.ReadBytes('\n')
		if len(line) == 0 && rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return fmt.Errorf("state split: evidence tail: %w", rerr)
		}
		if len(line) == 0 || line[len(line)-1] != '\n' || off+int64(len(line)) > c.limit {
			return fmt.Errorf("state split: truncated evidence tail at byte %d", off)
		}
		var rec evidenceRecord
		if err := json.Unmarshal(line, &rec); err != nil || rec.ID == "" {
			if err == nil {
				err = errors.New("record without id")
			}
			return fmt.Errorf("state split: evidence tail at byte %d: %w", off, err)
		}
		c.tailRecords++
		if rec.Del {
			c.tail[rec.ID] = -1
		} else {
			c.tail[rec.ID] = off
		}
		off += int64(len(line))
	}
	if off != c.limit {
		return fmt.Errorf("state split: evidence tail ended at %d, expected %d", off, c.limit)
	}
	for _, o := range c.tail {
		if o >= 0 {
			c.tailLive++
		}
	}
	return nil
}

func (c *evidenceStreamCursor) readTailRecord(off int64) ([]entry.Evidence, error) {
	br := bufio.NewReaderSize(io.NewSectionReader(c.f, off, c.limit-off), 64*1024)
	line, rerr := br.ReadBytes('\n')
	if len(line) == 0 && rerr != nil {
		return nil, rerr
	}
	var rec evidenceRecord
	if err := json.Unmarshal(line, &rec); err != nil {
		return nil, fmt.Errorf("state split: evidence tail decode: %w", err)
	}
	return rec.Ev, nil
}

// advanceSorted loads the next live sorted-prefix record not overridden by the unsorted tail.
func (c *evidenceStreamCursor) advanceSorted() error {
	if c.curValid || c.br == nil {
		return nil
	}
	for c.sortedOff < c.sortedBytes {
		line, rerr := c.br.ReadBytes('\n')
		if len(line) == 0 && rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return nil
			}
			return fmt.Errorf("state split: evidence read: %w", rerr)
		}
		if len(line) == 0 || line[len(line)-1] != '\n' || c.sortedOff+int64(len(line)) > c.sortedBytes {
			return fmt.Errorf("state split: truncated evidence record at byte %d", c.sortedOff)
		}
		var rec evidenceRecord
		if err := json.Unmarshal(line, &rec); err != nil || rec.ID == "" {
			if err == nil {
				err = errors.New("record without id")
			}
			return fmt.Errorf("state split: evidence record at byte %d: %w", c.sortedOff, err)
		}
		if rec.Del {
			return fmt.Errorf("state split: unexpected deletion record %s in sorted evidence region", rec.ID)
		}
		if c.hasPrevSorted && rec.ID <= c.prevSortedID {
			return fmt.Errorf("state split: unsorted evidence record %s after %s", rec.ID, c.prevSortedID)
		}
		if c.idx != nil && c.idx.Every > 0 && c.sortedRecords%c.idx.Every == 0 {
			if c.sparsePos >= len(c.idx.Sparse) {
				return fmt.Errorf("state split: evidence sparse index missing ref for %s at %d", rec.ID, c.sortedOff)
			}
			ref := c.idx.Sparse[c.sparsePos]
			if ref.ID != rec.ID || ref.Off != c.sortedOff {
				return fmt.Errorf("state split: evidence sparse index ref %d = (%s,%d), want (%s,%d)",
					c.sparsePos, ref.ID, ref.Off, rec.ID, c.sortedOff)
			}
			c.sparsePos++
		}
		c.sortedHash.Write(line)
		c.sortedOff += int64(len(line))
		c.sortedRecords++
		c.prevSortedID = rec.ID
		c.hasPrevSorted = true

		if _, overridden := c.tail[rec.ID]; overridden {
			continue
		}
		c.curValid = true
		c.curID = rec.ID
		c.curEv = rec.Ev
		return nil
	}
	return nil
}

var errEvidenceCursorOutOfOrder = errors.New("state split: evidence cursor saw earlier id than state.json")

func (c *evidenceStreamCursor) lookup(id string) ([]entry.Evidence, bool, error) {
	if c.gen == 0 {
		return nil, false, nil
	}
	for {
		if err := c.advanceSorted(); err != nil {
			return nil, false, err
		}
		if !c.curValid || c.curID >= id {
			break
		}
		// Either state.json is missing c.curID or its entries object is not sorted by key.
		// Signal the caller to fall back to the full unsorted verifier, which validates the
		// split_core mark and rejects any genuinely missing entry.
		return nil, false, errEvidenceCursorOutOfOrder
	}
	if off, inTail := c.tail[id]; inTail {
		if c.curValid && c.curID == id {
			c.curValid = false
			c.curEv = nil
		}
		if off < 0 {
			return nil, false, nil
		}
		ev, err := c.readTailRecord(off)
		if err != nil {
			return nil, false, err
		}
		c.tailMatched[id] = true
		return ev, true, nil
	}
	if c.curValid && c.curID == id {
		ev := c.curEv
		c.curValid = false
		c.curEv = nil
		c.sortedMatched++
		return ev, true, nil
	}
	return nil, false, nil
}

func (c *evidenceStreamCursor) finish(wantEntries int) error {
	if c.gen == 0 {
		if wantEntries != 0 {
			return fmt.Errorf("state split: evidence sidecar holds 0 entries, state.json expects %d", wantEntries)
		}
		return nil
	}
	if err := c.advanceSorted(); err != nil {
		return err
	}
	if c.curValid {
		return fmt.Errorf("state split: evidence sidecar names entry %s that state.json does not have", c.curID)
	}
	if c.sortedOff != c.sortedBytes {
		return fmt.Errorf("state split: evidence sorted region read %d bytes, expected %d", c.sortedOff, c.sortedBytes)
	}
	if c.idx != nil {
		if c.sortedRecords != c.idx.SortedRecords {
			return fmt.Errorf("state split: evidence sorted records=%d != index %d", c.sortedRecords, c.idx.SortedRecords)
		}
		if c.sparsePos != len(c.idx.Sparse) {
			return fmt.Errorf("state split: evidence sparse index has %d refs, verified %d", len(c.idx.Sparse), c.sparsePos)
		}
		gotSHA := hex.EncodeToString(c.sortedHash.Sum(nil))
		if c.idx.SortedSHA256 != "" && gotSHA != c.idx.SortedSHA256 {
			return errors.New("state split: evidence sorted region sha256 != index sorted_sha256")
		}
		if c.wantSortedSHA != "" && gotSHA != c.wantSortedSHA {
			return errors.New("state split: evidence sorted region sha256 != manifest sorted_sha256")
		}
	}
	if len(c.tailMatched) != c.tailLive {
		return fmt.Errorf("state split: evidence tail names %d entries state.json does not have", c.tailLive-len(c.tailMatched))
	}
	totalLive := c.sortedMatched + len(c.tailMatched)
	if totalLive != wantEntries {
		return fmt.Errorf("state split: evidence sidecar holds %d entries, state.json expects %d", totalLive, wantEntries)
	}
	if totalLive != c.wantEntries {
		return fmt.Errorf("state split: evidence sidecar holds %d entries, manifest expects %d", totalLive, c.wantEntries)
	}
	totalRecords := c.sortedRecords + c.tailRecords
	if totalRecords != c.wantRecords {
		return fmt.Errorf("state split: evidence sidecar has %d records, manifest expects %d", totalRecords, c.wantRecords)
	}
	return nil
}

// verifyEvidenceFileIntegrity streams and validates the evidence sidecar and its index independent of entry order.
func verifyEvidenceFileIntegrity(dataDir string, ref SplitEvidenceRef) error {
	c, err := openEvidenceStreamCursor(dataDir, ref)
	if err != nil {
		return err
	}
	defer c.close()
	if c.gen == 0 {
		return nil
	}
	for {
		if err := c.advanceSorted(); err != nil {
			return err
		}
		if !c.curValid {
			break
		}
		c.curValid = false
		c.curEv = nil
		c.sortedMatched++
	}
	if c.sortedOff != c.sortedBytes {
		return fmt.Errorf("state split: evidence sorted region read %d bytes, expected %d", c.sortedOff, c.sortedBytes)
	}
	if c.idx != nil {
		if c.sortedRecords != c.idx.SortedRecords || c.sparsePos != len(c.idx.Sparse) {
			return errors.New("state split: evidence index count mismatch")
		}
		gotSHA := hex.EncodeToString(c.sortedHash.Sum(nil))
		if c.idx.SortedSHA256 != "" && gotSHA != c.idx.SortedSHA256 {
			return errors.New("state split: evidence sorted region sha256 mismatch")
		}
		if c.wantSortedSHA != "" && gotSHA != c.wantSortedSHA {
			return errors.New("state split: evidence manifest sha256 mismatch")
		}
	}
	totalLive := c.sortedMatched + c.tailLive
	if totalLive != c.wantEntries || c.sortedRecords+c.tailRecords != c.wantRecords {
		return errors.New("state split: evidence record/entry count mismatch")
	}
	return nil
}

func ctxErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

// v5SidecarStreamCursor streams all live JSONL records from a v5 entries sidecar (sorted prefix
// merged with any unsorted append tail) in strictly ascending ID order while validating the EKIX
// binary index, sorted-prefix sha256, and record/entry counts in O(1) memory over the sorted region.
type v5SidecarStreamCursor struct {
	label          string
	path           string
	f              *os.File
	br             *bufio.Reader
	sortedBytes    int64
	sortedOff      int64
	sortedRecords  int
	sortedHash     hash.Hash
	wantSortedRecs int
	wantSortedSHA  string
	wantRecords    int
	wantEntries    int

	curSortedValid bool
	curSortedID    string
	curSortedLine  []byte
	prevSortedID   string
	hasPrevSorted  bool

	tail        map[string]entryTailLoc
	tailIDs     []string
	tailIdx     int
	tailRecords int

	emitted int
}

func openV5SidecarStreamCursor(label, dataPath, idxPath string, ref SplitEntriesRef) (*v5SidecarStreamCursor, error) {
	if ref.Gen <= 0 {
		return nil, fmt.Errorf("state split: %s missing generation", label)
	}
	expectedIdx := int64(-1)
	if ref.IndexBytes > 0 {
		expectedIdx = ref.IndexBytes
	}
	if recCnt, err := validateSparseEntriesIndexPath(idxPath, expectedIdx, ref.IndexSHA256); err != nil {
		return nil, fmt.Errorf("state split: %s index: %w", label, err)
	} else if int(recCnt) != ref.SortedRecords {
		return nil, fmt.Errorf("state split: %s index record_count=%d != manifest sorted_records=%d",
			label, recCnt, ref.SortedRecords)
	}

	f, err := os.Open(dataPath)
	if err != nil {
		return nil, fmt.Errorf("state split: %s: %w", label, err)
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("state split: %s: %w", label, err)
	}
	if fi.Size() < ref.Bytes {
		_ = f.Close()
		return nil, fmt.Errorf("state split: %s size=%d < committed bytes=%d", label, fi.Size(), ref.Bytes)
	}
	if ref.SortedBytes < 0 || ref.SortedBytes > ref.Bytes {
		_ = f.Close()
		return nil, fmt.Errorf("state split: %s sorted_bytes=%d out of bounds (bytes=%d)", label, ref.SortedBytes, ref.Bytes)
	}

	c := &v5SidecarStreamCursor{
		label:          label,
		path:           dataPath,
		f:              f,
		sortedBytes:    ref.SortedBytes,
		sortedHash:     sha256.New(),
		wantSortedRecs: ref.SortedRecords,
		wantSortedSHA:  ref.SortedSHA256,
		wantRecords:    ref.Records,
		wantEntries:    ref.Entries,
		tail:           map[string]entryTailLoc{},
	}

	if ref.Bytes > ref.SortedBytes {
		tbr := bufio.NewReaderSize(io.NewSectionReader(f, ref.SortedBytes, ref.Bytes-ref.SortedBytes), entryReadBufSize)
		off := ref.SortedBytes
		for off < ref.Bytes {
			line, rerr := tbr.ReadBytes('\n')
			if len(line) == 0 && rerr != nil {
				if errors.Is(rerr, io.EOF) {
					break
				}
				_ = f.Close()
				return nil, fmt.Errorf("state split: %s tail: %w", label, rerr)
			}
			if len(line) == 0 || line[len(line)-1] != '\n' {
				_ = f.Close()
				return nil, fmt.Errorf("state split: %s truncated tail record at byte %d", label, off)
			}
			var head struct {
				ID  string `json:"id"`
				Del bool   `json:"del"`
			}
			if err := json.Unmarshal(line, &head); err != nil || head.ID == "" {
				_ = f.Close()
				return nil, fmt.Errorf("state split: %s invalid tail record at byte %d: %w", label, off, err)
			}
			c.tail[head.ID] = entryTailLoc{off: off, length: len(line), del: head.Del}
			c.tailRecords++
			off += int64(len(line))
			if rerr != nil && !errors.Is(rerr, io.EOF) {
				_ = f.Close()
				return nil, fmt.Errorf("state split: %s tail: %w", label, rerr)
			}
		}
		if len(c.tail) > 0 {
			c.tailIDs = make([]string, 0, len(c.tail))
			for id := range c.tail {
				c.tailIDs = append(c.tailIDs, id)
			}
			sort.Strings(c.tailIDs)
		}
	}

	if ref.SortedBytes > 0 {
		c.br = bufio.NewReaderSize(io.NewSectionReader(f, 0, ref.SortedBytes), entryReadBufSize)
		if err := c.advanceSorted(); err != nil {
			_ = f.Close()
			return nil, err
		}
	}
	return c, nil
}

func (c *v5SidecarStreamCursor) close() {
	if c != nil && c.f != nil {
		_ = c.f.Close()
		c.f = nil
	}
}

func (c *v5SidecarStreamCursor) advanceSorted() error {
	c.curSortedValid = false
	c.curSortedID = ""
	c.curSortedLine = nil
	if c.br == nil || c.sortedOff >= c.sortedBytes {
		return nil
	}
	line, rerr := c.br.ReadBytes('\n')
	if len(line) == 0 && rerr != nil {
		if errors.Is(rerr, io.EOF) {
			return nil
		}
		return fmt.Errorf("state split: %s sorted: %w", c.label, rerr)
	}
	if len(line) == 0 || line[len(line)-1] != '\n' {
		return fmt.Errorf("state split: %s truncated sorted record at byte %d", c.label, c.sortedOff)
	}
	var head struct {
		ID  string `json:"id"`
		Del bool   `json:"del"`
	}
	if err := json.Unmarshal(line, &head); err != nil || head.ID == "" {
		return fmt.Errorf("state split: %s invalid sorted record at byte %d: %w", c.label, c.sortedOff, err)
	}
	if head.Del {
		return fmt.Errorf("state split: %s sorted region contains tombstone for %s", c.label, head.ID)
	}
	if c.hasPrevSorted && head.ID <= c.prevSortedID {
		return fmt.Errorf("state split: %s sorted region out of order (%s <= %s)", c.label, head.ID, c.prevSortedID)
	}
	c.prevSortedID = head.ID
	c.hasPrevSorted = true
	_, _ = c.sortedHash.Write(line)
	c.sortedOff += int64(len(line))
	c.sortedRecords++
	c.curSortedValid = true
	c.curSortedID = head.ID
	c.curSortedLine = line
	return nil
}

func (c *v5SidecarStreamCursor) readTailAt(loc entryTailLoc) ([]byte, error) {
	buf := make([]byte, loc.length)
	n, err := c.f.ReadAt(buf, loc.off)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("state split: %s tail read: %w", c.label, err)
	}
	if n != loc.length {
		return nil, fmt.Errorf("state split: %s short tail read (%d != %d)", c.label, n, loc.length)
	}
	return buf, nil
}

// next yields the next live record (id, rawLine) in strictly ascending ID order.
func (c *v5SidecarStreamCursor) next() (string, []byte, bool, error) {
	for {
		hasS := c.curSortedValid
		hasT := c.tailIdx < len(c.tailIDs)
		if !hasS && !hasT {
			return "", nil, false, nil
		}
		if hasT && (!hasS || c.tailIDs[c.tailIdx] <= c.curSortedID) {
			id := c.tailIDs[c.tailIdx]
			c.tailIdx++
			if hasS && c.curSortedID == id {
				if err := c.advanceSorted(); err != nil {
					return "", nil, false, err
				}
			}
			loc := c.tail[id]
			if loc.del {
				continue
			}
			line, err := c.readTailAt(loc)
			if err != nil {
				return "", nil, false, err
			}
			c.emitted++
			return id, line, true, nil
		}
		id := c.curSortedID
		line := make([]byte, len(c.curSortedLine))
		copy(line, c.curSortedLine)
		if err := c.advanceSorted(); err != nil {
			return "", nil, false, err
		}
		c.emitted++
		return id, line, true, nil
	}
}

func (c *v5SidecarStreamCursor) finish(wantEntries int) error {
	if c.curSortedValid || c.tailIdx < len(c.tailIDs) {
		return fmt.Errorf("state split: %s has unconsumed live records", c.label)
	}
	if c.sortedOff != c.sortedBytes {
		return fmt.Errorf("state split: %s sorted region read %d bytes, expected %d", c.label, c.sortedOff, c.sortedBytes)
	}
	if c.sortedRecords != c.wantSortedRecs {
		return fmt.Errorf("state split: %s sorted_records=%d != manifest %d", c.label, c.sortedRecords, c.wantSortedRecs)
	}
	if c.wantSortedSHA != "" {
		gotSHA := hex.EncodeToString(c.sortedHash.Sum(nil))
		if gotSHA != c.wantSortedSHA {
			return fmt.Errorf("state split: %s sorted sha256 mismatch (%s != %s)", c.label, gotSHA, c.wantSortedSHA)
		}
	}
	if c.sortedRecords+c.tailRecords != c.wantRecords {
		return fmt.Errorf("state split: %s records=%d != manifest %d", c.label, c.sortedRecords+c.tailRecords, c.wantRecords)
	}
	if c.emitted != wantEntries || c.emitted != c.wantEntries {
		return fmt.Errorf("state split: %s live entries=%d != expected %d/%d", c.label, c.emitted, wantEntries, c.wantEntries)
	}
	return nil
}

func verifySplitEntriesV5Streaming(
	dir string,
	man *SplitManifest,
	mark *splitCoreMark,
	ctx context.Context,
	evCur *evidenceStreamCursor,
	fp *SplitFingerprint,
	allHash, liveHash hash.Hash,
) error {
	hotCur, err := openV5SidecarStreamCursor(
		"hot_entries",
		hotEntriesGenPath(dir, man.HotEntries.Gen),
		hotEntriesIdxPath(dir, man.HotEntries.Gen),
		man.HotEntries,
	)
	if err != nil {
		return err
	}
	defer hotCur.close()

	msCur, err := openV5SidecarStreamCursor(
		"member_summaries",
		memberSummaryGenPath(dir, man.MemberSummaries.Gen),
		memberSummaryIdxPath(dir, man.MemberSummaries.Gen),
		man.MemberSummaries,
	)
	if err != nil {
		return err
	}
	defer msCur.close()

	msID, msLine, msHas, err := msCur.next()
	if err != nil {
		return err
	}

	var zeroSep = []byte{0}
	var nlSep = []byte{'\n'}
	seen := 0
	for {
		if seen&0xff == 0 {
			if err := ctxErr(ctx); err != nil {
				return err
			}
		}
		id, hotLine, ok, err := hotCur.next()
		if err != nil {
			return err
		}
		if !ok {
			break
		}
		seen++

		var rec struct {
			ID    string `json:"id"`
			Entry *struct {
				entry.Entry
				EvExt bool `json:"ev_ext"`
				EvCnt int  `json:"ev_cnt"`
			} `json:"e"`
			Del bool `json:"del"`
		}
		if err := json.Unmarshal(hotLine, &rec); err != nil {
			return fmt.Errorf("state split: decode hot entry %s: %w", id, err)
		}
		if rec.Del || rec.Entry == nil || rec.ID != id {
			return fmt.Errorf("state split: invalid hot entry record for %s", id)
		}
		if rec.Entry.Entry.MemberSummary != nil {
			return fmt.Errorf("state split: v5 hot entry %s unexpectedly embeds member_summary", id)
		}

		if msHas && msID < id {
			return fmt.Errorf("state split: member summary sidecar names entry %s absent from hot entries", msID)
		}
		if msHas && msID == id {
			var msRec memberSummaryRecord
			if err := json.Unmarshal(msLine, &msRec); err != nil || msRec.Del || msRec.MS == nil || msRec.ID != id {
				return fmt.Errorf("state split: decode member summary %s: %w", id, err)
			}
			rec.Entry.Entry.MemberSummary = msRec.MS
			msID, msLine, msHas, err = msCur.next()
			if err != nil {
				return err
			}
		}

		ev, hasEv, err := evCur.lookup(id)
		if err != nil {
			return err
		}
		if rec.Entry.EvExt {
			if !hasEv {
				return fmt.Errorf("state split: entry %s marked ev_ext but missing from evidence sidecar", id)
			}
			if rec.Entry.EvCnt > 0 && len(ev) != rec.Entry.EvCnt {
				return fmt.Errorf("state split: entry %s ev_cnt=%d != sidecar rows=%d", id, rec.Entry.EvCnt, len(ev))
			}
		}
		if hasEv {
			rec.Entry.Entry.Evidence = ev
		}
		b, err := json.Marshal(&rec.Entry.Entry)
		if err != nil {
			return fmt.Errorf("state split: fingerprint %s: %w", id, err)
		}
		allHash.Write([]byte(id))
		allHash.Write(zeroSep)
		allHash.Write(b)
		allHash.Write(nlSep)
		fp.Entries++
		fp.EvidenceRows += len(rec.Entry.Entry.Evidence)
		if rec.Entry.Entry.Live() {
			fp.LiveEntries++
			liveHash.Write([]byte(id))
			liveHash.Write(zeroSep)
			liveHash.Write(b)
			liveHash.Write(nlSep)
		}
		if !historyOnlyEntry(&rec.Entry.Entry) {
			fp.NonHistoryEntries++
		}
	}

	if msHas {
		return fmt.Errorf("state split: member summary sidecar names trailing entry %s absent from hot entries", msID)
	}
	if err := hotCur.finish(mark.EntriesCount); err != nil {
		return err
	}
	if err := msCur.finish(mark.MemberSummaryCount); err != nil {
		return err
	}
	return nil
}
