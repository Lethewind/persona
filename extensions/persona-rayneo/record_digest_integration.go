package main

// Integration layer for the whole-record official transcript digest feature.
//
// It wires the accepted record-model analyzer, the record-state scheduling
// store and the record-display builders into the existing persona-rayneo
// routes without altering the raw gateway records or the existing official
// sync/inbox behavior. The feature is independent and off by default: it has
// its own explicit in-page consent action and persisted fresh consent epoch
// (without adding saved configuration keys, so rollback stays compatible), never
// reuses the legacy inbox/tag switches, and never feeds pre-consent clips to
// the model.
//
// Additive file: shared digest contract types are declared only in
// record_model.go.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	recordDigestDirName       = "record-digest-v1"
	recordDigestLedgerName    = "record-digest-observations-v1.json"
	recordDigestLedgerVersion = 1
	recordDigestLedgerRecords = 256
	recordDigestLedgerLines   = 4096
	recordDigestLedgerHistory = 4096
	recordDigestLedgerBytes   = 16 << 20

	recordDigestModelLabel       = "rayneo-digest"
	recordDigestModelMaxTokens   = 8192
	recordDigestModelCallTimeout = 90 * time.Second
	recordDigestOverallTimeout   = 240 * time.Second

	recordDigestTrialTimeout  = 30 * time.Second
	recordDigestTrialMaxLines = 64
	recordDigestTrialMaxBytes = 16 << 10

	recordDigestJournalNextID  = "digest_next"
	recordDigestJournalPrevID  = "digest_prev"
	recordDigestJournalNavKey  = "rd-digest-nav"
	recordDigestFaultScan      = "摘要状态读取异常，已保持关闭显示；未调用模型。"
	recordDigestFaultStore     = "摘要状态存储不可用或权限不安全，已保持关闭显示；未调用模型。"
	recordDigestFaultCorrupt   = "摘要状态文件损坏或超出上限，已保持关闭显示；未调用模型。"
	recordDigestFaultWrite     = "摘要状态写入失败或超出容量，已保持关闭显示；未调用模型。"
	recordDigestDisclosureNote = "整份记录摘要为独立、默认关闭的功能：仅在明确开启并形成新的同意界线后，分析该界线之后新观察到或发生变更的片段；同意前的记录不会发送。模型输入中的凭据会先替换为占位符，模型结果仅供核对，不是指令，不构成承诺或授权。分析结果可在「智记」单独展示；写入收件箱还必须同时满足当前有效的带标签放行、入箱同意及同步前提，暂停后立即停止投递，恢复不会补发未授权内容。插件不能自行核验宿主的收件箱规则与策略，也不能保证宿主没有通知、分拣、自动处理或分身接手等自动动作。"
)

type recordDigestLedger struct {
	Version int                                  `json:"version"`
	Epoch   int64                                `json:"epoch"`
	Records map[string]*recordDigestLedgerRecord `json:"records"`
}

type recordDigestLedgerRecord struct {
	// Lines is the latest observed current view for each line ID (kept for
	// compatibility and display checks); History retains every observed
	// fingerprint for that line ID so pending files, temporary removals,
	// deletions and restarts cannot reset a pre-consent fingerprint to new.
	Lines   map[string]recordDigestObservedLine            `json:"lines"`
	History map[string]map[string]recordDigestObservedLine `json:"history,omitempty"`
	CardAt  int64                                          `json:"card_at,omitempty"`
}

type recordDigestObservedLine struct {
	FirstAt     int64  `json:"first_at"`
	ChangedAt   int64  `json:"changed_at"`
	Fingerprint string `json:"fingerprint"`
}

// recordDigestRuntime holds per-importer integration state. It is zero
// initialized and inert until explicit in-page consent is recorded.
type recordDigestRuntime struct {
	sync.Mutex
	commitMu     sync.Mutex
	obs          sync.Mutex
	enabled      atomic.Bool
	store        *recordStateStore
	ledger       recordDigestLedger
	ledgerLoaded bool
	ledgerExists bool
	fault        bool
	faultMessage string
	now          func() time.Time
	cardAt       map[string]int64
	generation   uint64
	revokeCtx    context.Context
	revokeCancel context.CancelFunc
}

func (s *importer) recordDigestBaseReady() bool {
	return s.cfg.Gateway && s.dir != "" && filepath.IsAbs(s.dir) && s.gatewayBase() != ""
}

func (s *importer) recordDigestConfigured() bool {
	return s.digest.enabled.Load() && s.recordDigestBaseReady()
}

func (s *importer) recordDigestClockNow() time.Time {
	if s.digest.now != nil {
		return s.digest.now()
	}
	return time.Now()
}

func recordDigestFingerprint(l digestLine) (string, error) {
	fp, err := recordStateLineFingerprint(l)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s/%d/%d", fp.TextHash, fp.At, fp.End), nil
}

func recordDigestContentHash(fp string) string {
	if i := strings.IndexByte(fp, '/'); i >= 0 {
		return fp[:i]
	}
	return ""
}

// recordDigestPriorContentEntry preserves consent authorization across a pure
// clock/timestamp correction. The full fingerprint remains the content/update
// version, but the same line ID and text hash keeps its earliest observation
// boundary (including pre-consent) so retiming can never make old text newly
// eligible. A genuinely new line ID or changed text has no match and gets a new
// observation time.
func recordDigestPriorContentEntry(history map[string]recordDigestObservedLine, fp string) (recordDigestObservedLine, bool) {
	hash := recordDigestContentHash(fp)
	if hash == "" {
		return recordDigestObservedLine{}, false
	}
	var best recordDigestObservedLine
	found := false
	for oldFP, old := range history {
		if recordDigestContentHash(oldFP) != hash {
			continue
		}
		if !found || old.FirstAt < best.FirstAt || (old.FirstAt == best.FirstAt && old.ChangedAt < best.ChangedAt) {
			best = old
			found = true
		}
	}
	if !found {
		return recordDigestObservedLine{}, false
	}
	best.Fingerprint = fp
	return best, true
}

func recordDigestNewLedger() recordDigestLedger {
	return recordDigestLedger{Version: recordDigestLedgerVersion, Records: map[string]*recordDigestLedgerRecord{}}
}

func recordDigestValidFingerprint(s string) bool {
	parts := strings.Split(s, "/")
	if len(parts) != 3 || len(parts[0]) != 64 || !recordStateIsHex64(parts[0]) {
		return false
	}
	for _, p := range parts[1:] {
		if p == "" {
			return false
		}
		for _, r := range p {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}

func recordDigestValidObservedLine(id string, line recordDigestObservedLine) bool {
	return recordStateValidLineID(id) && line.FirstAt > 0 && line.FirstAt <= recordStateMaxMillis &&
		line.ChangedAt > 0 && line.ChangedAt <= recordStateMaxMillis && recordDigestValidFingerprint(line.Fingerprint)
}

func recordDigestLoadLedger(path string) (recordDigestLedger, bool, error) {
	zero := recordDigestNewLedger()
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return zero, false, nil
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > recordDigestLedgerBytes {
		return zero, false, errRecordStateStorage
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) > recordDigestLedgerBytes {
		return zero, false, errRecordStateStorage
	}
	var ledger recordDigestLedger
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ledger); err != nil {
		return zero, false, errRecordStateCorrupt
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return zero, false, errRecordStateCorrupt
	}
	if ledger.Version != recordDigestLedgerVersion || ledger.Epoch < 0 || ledger.Records == nil || len(ledger.Records) > recordDigestLedgerRecords {
		return zero, false, errRecordStateCorrupt
	}
	for key, rec := range ledger.Records {
		if !recordStateValidOpaque(key, recordStateMaxKeyBytes) || rec == nil || rec.Lines == nil || len(rec.Lines) > recordDigestLedgerLines || rec.CardAt < 0 || rec.CardAt > recordStateMaxMillis {
			return zero, false, errRecordStateCorrupt
		}
		if rec.History == nil {
			rec.History = make(map[string]map[string]recordDigestObservedLine)
			for id, line := range rec.Lines {
				rec.History[id] = map[string]recordDigestObservedLine{line.Fingerprint: line}
			}
		}
		if len(rec.History) > recordDigestLedgerLines {
			return zero, false, errRecordStateCorrupt
		}
		entries := 0
		for id, history := range rec.History {
			if !recordStateValidLineID(id) || len(history) == 0 {
				return zero, false, errRecordStateCorrupt
			}
			entries += len(history)
			if entries > recordDigestLedgerHistory {
				return zero, false, errRecordStateCorrupt
			}
			for fp, line := range history {
				if !recordDigestValidFingerprint(fp) || !recordDigestValidObservedLine(id, line) || line.Fingerprint != fp {
					return zero, false, errRecordStateCorrupt
				}
			}
		}
		for id, line := range rec.Lines {
			if !recordDigestValidObservedLine(id, line) {
				return zero, false, errRecordStateCorrupt
			}
			history := rec.History[id]
			if history == nil {
				return zero, false, errRecordStateCorrupt
			}
			if prior, ok := history[line.Fingerprint]; !ok || prior != line {
				return zero, false, errRecordStateCorrupt
			}
		}
	}
	return ledger, true, nil
}

func recordDigestSaveLedger(dir, path string, ledger *recordDigestLedger) error {
	info, err := os.Lstat(dir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errRecordStateStorage
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return errRecordStateStorage
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return errRecordStateStorage
	}
	raw, err := json.Marshal(ledger)
	if err != nil || len(raw) > recordDigestLedgerBytes {
		return errRecordStateCapacity
	}
	f, err := os.CreateTemp(dir, ".record-digest-ledger-")
	if err != nil {
		return errRecordStateStorage
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0600); err != nil {
		f.Close()
		return errRecordStateStorage
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return errRecordStateStorage
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return errRecordStateStorage
	}
	if err := f.Close(); err != nil {
		return errRecordStateStorage
	}
	if err := os.Rename(tmp, path); err != nil {
		return errRecordStateStorage
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

type recordDigestScan struct {
	// Committed contains only committed, non-pending records; these drive
	// observation and trial selection.
	Committed map[string][]digestLine
	// Pending marks records with a valid write-ahead pending file. Their state
	// is temporarily preserved instead of being treated as deleted.
	Pending map[string]bool
	// Baseline contains every current content variant (committed and pending)
	// so consent activation treats all of them as pre-consent.
	Baseline map[string][][]digestLine
}

func recordDigestLinesFromGatewayRecord(r gatewayRecord) []digestLine {
	rows := make([]line, 0, len(r.Clips))
	for _, c := range r.Clips {
		rows = append(rows, c.Row)
	}
	slices.SortFunc(rows, compareLine)
	lines := make([]digestLine, 0, len(rows))
	for _, row := range rows {
		lines = append(lines, digestLine{ID: row.Key, Text: row.Text, At: row.At, End: row.End})
	}
	return lines
}

func (s *importer) recordDigestScanAll() (recordDigestScan, error) {
	zero := recordDigestScan{
		Committed: map[string][]digestLine{},
		Pending:   map[string]bool{},
		Baseline:  map[string][][]digestLine{},
	}
	base := s.gatewayBase()
	files, err := gatewayFiles(base)
	if err != nil {
		return zero, err
	}
	ids := map[string]bool{}
	for _, file := range files {
		name := file.Name()
		if id, ok := strings.CutSuffix(name, ".json"); ok && hexKey.MatchString(id) {
			ids[id] = true
		}
		if id, ok := strings.CutSuffix(name, ".pending"); ok && hexKey.MatchString(id) {
			ids[id] = true
		}
	}
	keys := make([]string, 0, len(ids))
	for id := range ids {
		keys = append(keys, id)
	}
	slices.Sort(keys)
	out := zero
	for _, id := range keys {
		jsonPath := filepath.Join(base, id+".json")
		pendingPath := filepath.Join(base, id+".pending")
		var variants [][]digestLine
		var committed []digestLine
		committedPresent := false
		if _, lerr := os.Lstat(jsonPath); lerr == nil {
			r, found, err := loadGatewayRecord(jsonPath, id)
			if err != nil {
				return zero, err
			}
			if !found {
				return zero, os.ErrInvalid
			}
			committedPresent = true
			committed = recordDigestLinesFromGatewayRecord(r)
			variants = append(variants, committed)
		} else if !errors.Is(lerr, os.ErrNotExist) {
			return zero, lerr
		}
		pendingExists := false
		if _, lerr := os.Lstat(pendingPath); lerr == nil {
			r, found, err := loadGatewayRecord(pendingPath, id)
			if err != nil {
				return zero, err
			}
			if !found {
				return zero, os.ErrInvalid
			}
			pendingExists = true
			pendingLines := recordDigestLinesFromGatewayRecord(r)
			variants = append(variants, pendingLines)
		} else if !errors.Is(lerr, os.ErrNotExist) {
			return zero, lerr
		}
		if len(variants) > 0 {
			out.Baseline[id] = variants
		}
		if pendingExists {
			out.Pending[id] = true
		} else if committedPresent {
			out.Committed[id] = committed
		}
	}
	return out, nil
}

func (s *importer) recordDigestScanRecords() (map[string][]digestLine, error) {
	scan, err := s.recordDigestScanAll()
	if err != nil {
		return nil, err
	}
	return scan.Committed, nil
}

func recordDigestCloneLedger(src recordDigestLedger) recordDigestLedger {
	out := recordDigestNewLedger()
	out.Epoch = src.Epoch
	for id, rec := range src.Records {
		if rec == nil {
			continue
		}
		nr := &recordDigestLedgerRecord{
			Lines:   make(map[string]recordDigestObservedLine, len(rec.Lines)),
			History: make(map[string]map[string]recordDigestObservedLine, len(rec.History)),
			CardAt:  rec.CardAt,
		}
		for lid, line := range rec.Lines {
			nr.Lines[lid] = line
		}
		for lid, history := range rec.History {
			nh := make(map[string]recordDigestObservedLine, len(history))
			for fp, line := range history {
				nh[fp] = line
			}
			nr.History[lid] = nh
		}
		out.Records[id] = nr
	}
	return out
}

func recordDigestSameLines(a, b map[string]recordDigestObservedLine) bool {
	if len(a) != len(b) {
		return false
	}
	for id, x := range a {
		y, ok := b[id]
		if !ok || x != y {
			return false
		}
	}
	return true
}

func recordDigestCheckRecord(id string, rec *recordDigestLedgerRecord) error {
	if !recordStateValidOpaque(id, recordStateMaxKeyBytes) || rec == nil || rec.Lines == nil || rec.History == nil ||
		len(rec.Lines) > recordDigestLedgerLines || len(rec.History) > recordDigestLedgerLines || rec.CardAt < 0 || rec.CardAt > recordStateMaxMillis {
		return errRecordStateCorrupt
	}
	entries := 0
	for lid, history := range rec.History {
		if !recordStateValidLineID(lid) || len(history) == 0 {
			return errRecordStateCorrupt
		}
		entries += len(history)
		if entries > recordDigestLedgerHistory {
			return errRecordStateCapacity
		}
		for fp, line := range history {
			if !recordDigestValidFingerprint(fp) || !recordDigestValidObservedLine(lid, line) || line.Fingerprint != fp {
				return errRecordStateCorrupt
			}
		}
	}
	for lid, line := range rec.Lines {
		if !recordDigestValidObservedLine(lid, line) {
			return errRecordStateCorrupt
		}
		history := rec.History[lid]
		if history == nil {
			return errRecordStateCorrupt
		}
		if prior, ok := history[line.Fingerprint]; !ok || prior != line {
			return errRecordStateCorrupt
		}
	}
	return nil
}

func recordDigestCheckLedger(ledger recordDigestLedger) error {
	if ledger.Version != recordDigestLedgerVersion || ledger.Epoch < 0 || ledger.Records == nil || len(ledger.Records) > recordDigestLedgerRecords {
		return errRecordStateCapacity
	}
	for id, rec := range ledger.Records {
		if err := recordDigestCheckRecord(id, rec); err != nil {
			return err
		}
	}
	return nil
}

func recordDigestBaselineLedger(records map[string][]digestLine, since int64, old recordDigestLedger, oldExists bool) (recordDigestLedger, error) {
	variants := make(map[string][][]digestLine, len(records))
	for id, lines := range records {
		variants[id] = [][]digestLine{lines}
	}
	return recordDigestBaselineLedgerVariants(variants, since, old, oldExists)
}

func recordDigestBaselineLedgerVariants(records map[string][][]digestLine, since int64, old recordDigestLedger, oldExists bool) (recordDigestLedger, error) {
	ledger := recordDigestNewLedger()
	if oldExists {
		// Any fingerprint remembered from an earlier ledger stays pre-consent
		// in the new epoch too, even if its file is currently absent.
		oldKeys := make([]string, 0, len(old.Records))
		for id := range old.Records {
			oldKeys = append(oldKeys, id)
		}
		slices.Sort(oldKeys)
		for _, id := range oldKeys {
			oldRec := old.Records[id]
			if oldRec == nil {
				continue
			}
			rec := &recordDigestLedgerRecord{
				Lines:   map[string]recordDigestObservedLine{},
				History: map[string]map[string]recordDigestObservedLine{},
				CardAt:  oldRec.CardAt,
			}
			add := func(lid, fp string) {
				history := rec.History[lid]
				if history == nil {
					history = map[string]recordDigestObservedLine{}
					rec.History[lid] = history
				}
				entry := recordDigestObservedLine{FirstAt: since, ChangedAt: since, Fingerprint: fp}
				history[fp] = entry
			}
			for lid, history := range oldRec.History {
				for fp := range history {
					add(lid, fp)
				}
			}
			for lid, line := range oldRec.Lines {
				add(lid, line.Fingerprint)
			}
			if len(rec.History) > 0 || len(rec.Lines) > 0 || rec.CardAt > 0 {
				ledger.Records[id] = rec
			}
		}
	}
	keys := make([]string, 0, len(records))
	for id := range records {
		keys = append(keys, id)
	}
	slices.Sort(keys)
	for _, id := range keys {
		rec := ledger.Records[id]
		if rec == nil {
			rec = &recordDigestLedgerRecord{Lines: map[string]recordDigestObservedLine{}, History: map[string]map[string]recordDigestObservedLine{}}
			ledger.Records[id] = rec
		}
		for _, lines := range records[id] {
			for _, l := range lines {
				fp, err := recordDigestFingerprint(l)
				if err != nil {
					return recordDigestLedger{}, err
				}
				entry := recordDigestObservedLine{FirstAt: since, ChangedAt: since, Fingerprint: fp}
				history := rec.History[l.ID]
				if history == nil {
					history = map[string]recordDigestObservedLine{}
					rec.History[l.ID] = history
				}
				history[fp] = entry
				if _, exists := rec.Lines[l.ID]; !exists {
					rec.Lines[l.ID] = entry
				}
			}
		}
		if err := recordDigestCheckRecord(id, rec); err != nil {
			return recordDigestLedger{}, err
		}
	}
	if err := recordDigestCheckLedger(ledger); err != nil {
		return recordDigestLedger{}, err
	}
	return ledger, nil
}

func (s *importer) recordDigestSetFaultLocked(msg string) {
	rt := &s.digest
	if rt.revokeCancel != nil {
		rt.revokeCancel()
		rt.revokeCancel = nil
	}
	rt.revokeCtx = nil
	rt.generation++
	if rt.store != nil {
		rt.store.Retire()
		rt.store = nil
	}
	rt.fault = true
	rt.faultMessage = msg
	rt.ledgerLoaded = false
	rt.enabled.Store(false)
}

func (s *importer) recordDigestResetOff() (bool, string) {
	rt := &s.digest
	rt.commitMu.Lock()
	defer rt.commitMu.Unlock()
	rt.Lock()
	if rt.revokeCancel != nil {
		rt.revokeCancel()
		rt.revokeCancel = nil
	}
	rt.revokeCtx = nil
	rt.generation++
	oldStore := rt.store
	rt.store = nil
	rt.enabled.Store(false)
	rt.ledger = recordDigestLedger{}
	rt.ledgerLoaded = false
	rt.ledgerExists = false
	rt.cardAt = nil
	rt.Unlock()

	var revokeErr error
	if oldStore != nil {
		revokeErr = oldStore.Revoke()
		oldStore.Retire()
	}
	var removeErr error
	if s.dir != "" && filepath.IsAbs(s.dir) {
		dir := filepath.Join(s.dir, recordDigestDirName)
		info, err := os.Lstat(dir)
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			removeErr = err
		case info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || info.Mode().Perm()&0077 != 0:
			removeErr = errRecordStateStorage
		default:
			if err := os.RemoveAll(dir); err != nil {
				removeErr = err
			} else if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
				removeErr = errRecordStateStorage
			}
		}
	}
	rt.Lock()
	defer rt.Unlock()
	if revokeErr != nil || removeErr != nil {
		rt.fault = true
		rt.faultMessage = "摘要关闭未能完全清除私有状态，未报告成功；请稍后重试关闭并清除。"
		return false, rt.faultMessage
	}
	rt.fault = false
	rt.faultMessage = ""
	return true, "已关闭并清除整份记录摘要私有状态；重新开启将建立新的同意界线，不补发此前记录。"
}

// recordDigestStart loads an existing, explicitly enabled digest state on
// startup without creating anything by default. If the private state directory
// is absent the feature stays off and nothing is written. Existing consent is
// preserved across upgrade/restart; a corrupt state fails closed.
func (s *importer) recordDigestStart() {
	if !s.recordDigestBaseReady() {
		return
	}
	dir := filepath.Join(s.dir, recordDigestDirName)
	if _, err := os.Lstat(dir); err != nil {
		return
	}
	if !s.recordDigestEnsureNoObserve(false) {
		return
	}
	s.recordDigestObserveAndFeed()
}

// recordDigestEnsureNoObserve opens the private state store, activates a fresh
// epoch when needed, and establishes/validates the local first-observation
// ledger baseline without feeding anything.
func (s *importer) recordDigestEnsureNoObserve(create bool) bool {
	rt := &s.digest
	rt.commitMu.Lock()
	defer rt.commitMu.Unlock()
	rt.Lock()
	defer rt.Unlock()
	if rt.fault {
		return false
	}
	if rt.store != nil && rt.ledgerLoaded {
		return rt.store.Active() && rt.enabled.Load()
	}
	if !s.recordDigestBaseReady() {
		return false
	}
	dir := filepath.Join(s.dir, recordDigestDirName)
	if !create {
		if _, err := os.Lstat(dir); err != nil {
			return false
		}
	}
	store, err := newRecordStateStore(dir, func() time.Time { return s.recordDigestClockNow() })
	if err != nil {
		s.recordDigestSetFaultLocked(recordDigestFaultStore)
		return false
	}
	failed := func(msg string) bool {
		store.Retire()
		s.recordDigestSetFaultLocked(msg)
		return false
	}
	ledgerPath := filepath.Join(dir, recordDigestLedgerName)
	ledger, ledgerExists, err := recordDigestLoadLedger(ledgerPath)
	if err != nil {
		return failed(recordDigestFaultCorrupt)
	}
	wasActive := store.Active()
	if !wasActive && !create {
		return failed(recordDigestFaultCorrupt)
	}
	if !wasActive {
		if err := store.Activate(); err != nil {
			return failed(recordDigestFaultStore)
		}
		scan, err := s.recordDigestScanAll()
		if err != nil {
			return failed(recordDigestFaultScan)
		}
		base, err := recordDigestBaselineLedgerVariants(scan.Baseline, store.ConsentSince(), ledger, ledgerExists)
		if err != nil {
			if errors.Is(err, errRecordStateCapacity) {
				return failed(recordDigestFaultWrite)
			}
			return failed(recordDigestFaultScan)
		}
		base.Epoch = store.CurrentEpoch()
		if err := recordDigestSaveLedger(dir, ledgerPath, &base); err != nil {
			return failed(recordDigestFaultWrite)
		}
		ledger, ledgerExists = base, true
	} else if !ledgerExists || ledger.Epoch != store.CurrentEpoch() {
		// An active store without matching observation history cannot prove
		// which clips predate consent; fail closed instead of guessing.
		return failed(recordDigestFaultCorrupt)
	}
	if rt.store != nil {
		rt.store.Retire()
	}
	if rt.revokeCancel != nil {
		rt.revokeCancel()
	}
	rt.generation++
	rt.revokeCtx, rt.revokeCancel = context.WithCancel(context.Background())
	rt.store = store
	rt.ledger = ledger
	rt.ledgerLoaded = true
	rt.ledgerExists = ledgerExists
	rt.fault = false
	rt.faultMessage = ""
	rt.cardAt = map[string]int64{}
	for id, rec := range ledger.Records {
		if rec != nil && rec.CardAt > 0 {
			rt.cardAt[id] = rec.CardAt
		}
	}
	rt.enabled.Store(true)
	return true
}

// recordDigestEnable is the explicit consent action. It creates a fresh epoch
// and baselines all existing local clips as pre-consent (never sent).
func (s *importer) recordDigestEnable() (bool, string) {
	if !s.recordDigestBaseReady() {
		return false, "官方智记导入未开启或插件目录不可用，无法开启整份记录摘要。"
	}
	if s.digest.enabled.Load() {
		return true, "整份记录摘要已开启。"
	}
	if !s.recordDigestEnsureNoObserve(true) {
		return false, s.recordDigestFaultText()
	}
	s.recordDigestObserveAndFeed()
	s.digest.Lock()
	active := s.digest.enabled.Load() && !s.digest.fault
	s.digest.Unlock()
	if !active {
		return false, s.recordDigestFaultText()
	}
	return true, "已开启整份记录摘要；仅分析此后新观察到或变更的片段，同意前记录不会发送。"
}

// recordDigestEnsure initializes if needed and refreshes observations/feeds.
func (s *importer) recordDigestEnsure(poll *digestPoll, allowed map[string]bool) bool {
	if !s.recordDigestEnsureNoObserve(false) {
		return false
	}
	s.recordDigestObserveForPoll(poll, allowed)
	rt := &s.digest
	rt.Lock()
	defer rt.Unlock()
	return rt.store != nil && rt.ledgerLoaded && !rt.fault && rt.store.Active()
}

func (s *importer) recordDigestSaveLedgerLocked() error {
	rt := &s.digest
	if rt.store == nil || !rt.ledgerLoaded {
		return errRecordStateInactive
	}
	dir := filepath.Join(s.dir, recordDigestDirName)
	ledgerPath := filepath.Join(dir, recordDigestLedgerName)
	if err := recordDigestSaveLedger(dir, ledgerPath, &rt.ledger); err != nil {
		return err
	}
	rt.ledgerExists = true
	return nil
}

// recordDigestObserveAndFeed updates the local first-observation history and
// sends authoritative consent-eligible snapshots via FeedSnapshot. Pending
// files temporarily preserve the previous projection; real deletions feed an
// empty snapshot (invalidating live digests) while their fingerprint history
// is retained so replay cannot look newly observed. Capacity exhaustion fails
// closed instead of evicting history.
func (s *importer) recordDigestObserveAndFeed() {
	s.recordDigestObserveForPoll(nil, nil)
}

func (s *importer) recordDigestObserveForPoll(poll *digestPoll, allowed map[string]bool) {
	rt := &s.digest
	rt.obs.Lock()
	defer rt.obs.Unlock()
	if !s.recordDigestConfigured() || !s.recordDigestEnsureNoObserve(false) {
		return
	}
	scan, err := s.recordDigestScanAll()
	if err != nil {
		rt.Lock()
		s.recordDigestSetFaultLocked(recordDigestFaultScan)
		rt.Unlock()
		return
	}
	rt.commitMu.Lock()
	defer rt.commitMu.Unlock()
	rt.Lock()
	if rt.store == nil || !rt.ledgerLoaded || rt.fault || !rt.enabled.Load() || !rt.store.Active() {
		rt.Unlock()
		return
	}
	store := rt.store
	since := store.ConsentSince()
	nowMs := s.recordDigestClockNow().UnixMilli()
	if nowMs <= 0 || nowMs > recordStateMaxMillis {
		rt.Unlock()
		return
	}
	old := recordDigestCloneLedger(rt.ledger)
	next := recordDigestCloneLedger(old)
	next.Epoch = store.CurrentEpoch()
	changed := false
	for _, rec := range next.Records {
		if rec.Lines == nil {
			rec.Lines = map[string]recordDigestObservedLine{}
		}
		if rec.History == nil {
			rec.History = map[string]map[string]recordDigestObservedLine{}
		}
	}
	committedKeys := make([]string, 0, len(scan.Committed))
	for id := range scan.Committed {
		committedKeys = append(committedKeys, id)
	}
	slices.Sort(committedKeys)
	for _, id := range committedKeys {
		lines := scan.Committed[id]
		if poll != nil && !scan.Pending[id] && poll.allows(id, lines, s.portal.since) {
			allowed[id] = true
		}
		rec := next.Records[id]
		if rec == nil {
			rec = &recordDigestLedgerRecord{
				Lines:   map[string]recordDigestObservedLine{},
				History: map[string]map[string]recordDigestObservedLine{},
			}
			next.Records[id] = rec
		}
		newLines := make(map[string]recordDigestObservedLine, len(lines))
		for _, l := range lines {
			fp, err := recordDigestFingerprint(l)
			if err != nil {
				s.recordDigestSetFaultLocked(recordDigestFaultScan)
				rt.Unlock()
				return
			}
			history := rec.History[l.ID]
			if history == nil {
				history = map[string]recordDigestObservedLine{}
				rec.History[l.ID] = history
			}
			entry, seen := history[fp]
			if !seen {
				if prior, ok := recordDigestPriorContentEntry(history, fp); ok {
					entry = prior
				} else {
					entry = recordDigestObservedLine{FirstAt: nowMs, ChangedAt: nowMs, Fingerprint: fp}
				}
				history[fp] = entry
				changed = true
			}
			newLines[l.ID] = entry
		}
		if !recordDigestSameLines(rec.Lines, newLines) {
			changed = true
		}
		rec.Lines = newLines
		if err := recordDigestCheckRecord(id, rec); err != nil {
			s.recordDigestSetFaultLocked(recordDigestFaultWrite)
			rt.Unlock()
			return
		}
	}
	// Records that are absent (or pending without a committed view) lose their
	// current view but keep their complete fingerprint history. Pending records
	// preserve both their current view and live digest untouched.
	allKeys := make([]string, 0, len(next.Records))
	for id := range next.Records {
		allKeys = append(allKeys, id)
	}
	slices.Sort(allKeys)
	for _, id := range allKeys {
		if _, present := scan.Committed[id]; present || scan.Pending[id] {
			continue
		}
		rec := next.Records[id]
		if rec == nil {
			continue
		}
		if len(rec.Lines) > 0 {
			rec.Lines = map[string]recordDigestObservedLine{}
			changed = true
		}
		if len(rec.History) == 0 {
			delete(next.Records, id)
			changed = true
		}
	}
	if len(next.Records) > recordDigestLedgerRecords {
		s.recordDigestSetFaultLocked(recordDigestFaultWrite)
		rt.Unlock()
		return
	}
	if err := recordDigestCheckLedger(next); err != nil {
		s.recordDigestSetFaultLocked(recordDigestFaultWrite)
		rt.Unlock()
		return
	}
	if changed {
		if err := recordDigestSaveLedger(filepath.Join(s.dir, recordDigestDirName), filepath.Join(s.dir, recordDigestDirName, recordDigestLedgerName), &next); err != nil {
			s.recordDigestSetFaultLocked(recordDigestFaultWrite)
			rt.Unlock()
			return
		}
	}
	rt.ledger = next
	rt.ledgerLoaded = true
	rt.ledgerExists = true
	rt.cardAt = map[string]int64{}
	for id, rec := range next.Records {
		if rec != nil && rec.CardAt > 0 {
			rt.cardAt[id] = rec.CardAt
		}
	}
	feedKeys := make([]string, 0, len(next.Records))
	for id := range next.Records {
		feedKeys = append(feedKeys, id)
	}
	slices.Sort(feedKeys)
	eligible := make(map[string][]digestLine, len(feedKeys))
	for _, id := range feedKeys {
		if scan.Pending[id] {
			continue
		}
		lines := scan.Committed[id]
		rec := next.Records[id]
		if rec == nil {
			continue
		}
		var out []digestLine
		for _, l := range lines {
			fp, err := recordDigestFingerprint(l)
			if err != nil {
				s.recordDigestSetFaultLocked(recordDigestFaultScan)
				rt.Unlock()
				return
			}
			history := rec.History[l.ID]
			entry, ok := history[fp]
			if !ok {
				s.recordDigestSetFaultLocked(recordDigestFaultScan)
				rt.Unlock()
				return
			}
			if entry.FirstAt > since || entry.ChangedAt > since {
				out = append(out, l)
			}
		}
		eligible[id] = out
	}
	rt.Unlock()

	for _, id := range feedKeys {
		if !hexKey.MatchString(id) || scan.Pending[id] {
			continue
		}
		lines := eligible[id]
		_, err := store.FeedSnapshot(id, lines)
		if err != nil && errors.Is(err, errRecordStateReclaimed) {
			if reopenErr := store.Reopen(id); reopenErr == nil {
				_, err = store.FeedSnapshot(id, lines)
			}
		}
		if err != nil {
			rt.Lock()
			if rt.store == store {
				s.recordDigestSetFaultLocked(recordDigestFaultWrite)
			}
			rt.Unlock()
			return
		}
	}
}

type recordDigestInspection struct {
	Eligible   []digestLine
	ModelLines []digestLine
	Safe       []digestLine
	Forbidden  map[string]bool
	Secrets    []string
	Needles    []string
}

func recordDigestPrivacyNeedles(lines []digestLine, forbidden map[string]bool, secrets []string) []string {
	set := make(map[string]bool)
	add := func(x string) {
		x = strings.TrimSpace(x)
		if x != "" && !set[x] {
			set[x] = true
		}
	}
	for _, sec := range secrets {
		add(sec)
	}
	for _, l := range lines {
		if forbidden[l.ID] {
			add(l.Text)
		}
	}
	out := make([]string, 0, len(set))
	for x := range set {
		out = append(out, x)
	}
	slices.Sort(out)
	return out
}

// recordDigestFullPrivacy inspects the complete ordered local record, including
// pre-consent clips, so a credential cue and its value split across the consent
// boundary are both recognized. It returns redacted prepared lines plus the
// forbidden set and secret/leak needles used to sanitize every downstream path.
func recordDigestFullPrivacy(lines []digestLine) ([]recordModelPrepared, recordDigestInspection, bool) {
	prepared, _, secrets, forbidden, err := recordModelPrepareLines(lines)
	if err != nil {
		return nil, recordDigestInspection{}, false
	}
	// A later repetition may have no credential cue of its own. Recheck the
	// entire redacted stream, including repetitions spanning adjacent clips.
	if recordDigestHasResidual(prepared, secrets) {
		return nil, recordDigestInspection{}, false
	}
	in := recordDigestInspection{
		Forbidden: forbidden,
		Secrets:   append([]string(nil), secrets...),
		Needles:   recordDigestPrivacyNeedles(lines, forbidden, secrets),
	}
	return prepared, in, true
}

func recordDigestHasResidual(prepared []recordModelPrepared, secrets []string) bool {
	if len(secrets) == 0 {
		return false
	}
	var text strings.Builder
	for _, item := range prepared {
		text.WriteString(item.text)
	}
	return recordDigestTextHasNeedle(text.String(), secrets)
}

func recordDigestFold(text string) string {
	if normalized := recordModelNumericVariant(text); normalized != "" {
		text = normalized
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsPunct(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, text)
}

func recordDigestTextHasNeedle(text string, needles []string) bool {
	if len(needles) == 0 {
		return false
	}
	folded := recordDigestFold(text)
	for _, n := range needles {
		if n != "" && strings.Contains(text, n) {
			return true
		}
		if key := recordDigestFold(n); key != "" && strings.Contains(folded, key) {
			return true
		}
	}
	return false
}

func recordDigestSanitizeFact(f digestFact, in recordDigestInspection, safe map[string]bool) (digestFact, bool) {
	if strings.TrimSpace(f.Text) == "" || recordDigestTextHasNeedle(f.Text, in.Needles) {
		return digestFact{}, false
	}
	if len(f.Evidence) == 0 {
		return digestFact{}, false
	}
	for _, id := range f.Evidence {
		if in.Forbidden[id] || !safe[id] {
			return digestFact{}, false
		}
	}
	return digestFact{Text: f.Text, Evidence: append([]string(nil), f.Evidence...)}, true
}

// recordDigestSanitizeDigest drops facts that cite forbidden/pre-consent clips
// or repeat protected text, and fails closed if the digest title or summary is
// tainted so no partial sensitive result can be stored or displayed.
func recordDigestSanitizeDigest(d recordDigest, in recordDigestInspection) (recordDigest, bool) {
	safe := make(map[string]bool, len(in.Safe))
	for _, l := range in.Safe {
		safe[l.ID] = true
	}
	if strings.TrimSpace(d.Title) == "" || recordDigestTextHasNeedle(d.Title, in.Needles) {
		return recordDigest{}, false
	}
	summary, ok := recordDigestSanitizeFact(d.Summary, in, safe)
	if !ok {
		return recordDigest{}, false
	}
	out := recordDigest{Title: d.Title, Summary: summary}
	addList := func(src []digestFact) []digestFact {
		var dst []digestFact
		for _, f := range src {
			if clean, ok := recordDigestSanitizeFact(f, in, safe); ok {
				dst = append(dst, clean)
			}
		}
		return dst
	}
	out.Topics = addList(d.Topics)
	out.Decisions = addList(d.Decisions)
	out.Followups = addList(d.Followups)
	if len(d.Chapters) > 0 {
		chapters, ok := recordDigestSanitizeChapters(d.Chapters, in)
		if !ok {
			// Never silently turn a chapterized result into a chapterless one.
			// Callers can retry or use the deterministic historical fallback.
			return recordDigest{}, false
		}
		out.Chapters = chapters
	}
	return out, true
}

// recordDigestInspectRecordLocked loads one committed record, validates every
// current clip against retained ledger history, and derives authorized lines,
// privacy-safe display lines, and sanitized model input in one pass. Caller
// holds s.digest.mu.
func (s *importer) recordDigestInspectRecordLocked(recordKey string) (recordDigestInspection, bool) {
	rt := &s.digest
	if rt.store == nil || !rt.ledgerLoaded || rt.fault || !rt.store.Active() || !hexKey.MatchString(recordKey) {
		return recordDigestInspection{}, false
	}
	base := filepath.Join(s.gatewayBase(), recordKey)
	if _, err := os.Lstat(base + ".pending"); !errors.Is(err, os.ErrNotExist) {
		return recordDigestInspection{}, false
	}
	r, found, err := loadGatewayRecord(base+".json", recordKey)
	if err != nil || !found {
		return recordDigestInspection{}, false
	}
	rec := rt.ledger.Records[recordKey]
	if rec == nil {
		return recordDigestInspection{}, false
	}
	since := rt.store.ConsentSince()
	rows := make([]line, 0, len(r.Clips))
	for _, c := range r.Clips {
		rows = append(rows, c.Row)
	}
	slices.SortFunc(rows, compareLine)
	full := make([]digestLine, 0, len(rows))
	for _, row := range rows {
		full = append(full, digestLine{ID: row.Key, Text: row.Text, At: row.At, End: row.End})
	}
	prepared, in, ok := recordDigestFullPrivacy(full)
	if !ok {
		return recordDigestInspection{}, false
	}
	preparedText := make(map[string]string, len(prepared))
	for _, item := range prepared {
		preparedText[item.id] = item.text
	}
	for _, l := range full {
		fp, err := recordDigestFingerprint(l)
		if err != nil {
			return recordDigestInspection{}, false
		}
		history := rec.History[l.ID]
		if history == nil {
			return recordDigestInspection{}, false
		}
		entry, ok := history[fp]
		if !ok {
			return recordDigestInspection{}, false
		}
		if !(entry.FirstAt > since || entry.ChangedAt > since) {
			continue
		}
		clean, ok := preparedText[l.ID]
		if !ok || recordDigestTextHasNeedle(clean, in.Secrets) {
			return recordDigestInspection{}, false
		}
		in.Eligible = append(in.Eligible, l)
		in.ModelLines = append(in.ModelLines, digestLine{ID: l.ID, Text: clean, At: l.At, End: l.End})
		if !in.Forbidden[l.ID] {
			in.Safe = append(in.Safe, l)
		}
	}
	if len(in.Eligible) == 0 {
		return recordDigestInspection{}, false
	}
	// Removing pre-consent clips can bring separated fragments together.
	// Inspect the exact outgoing order with the full record's known values.
	// A new redaction would also invalidate the selected display evidence.
	if len(in.ModelLines) < len(full) {
		final, _, _, forbidden, err := recordModelPrepareLines(in.ModelLines)
		if err != nil || len(forbidden) != 0 || recordDigestHasResidual(final, in.Secrets) {
			return recordDigestInspection{}, false
		}
	}
	return in, true
}

// recordDigestSnapshotLocked reconstructs the exact current consent-eligible
// ordered snapshot for one committed record and validates its ledger
// fingerprints against the retained fingerprint history. Caller holds s.digest.mu.
func (s *importer) recordDigestSnapshotLocked(recordKey string) ([]digestLine, bool) {
	in, ok := s.recordDigestInspectRecordLocked(recordKey)
	if !ok {
		return nil, false
	}
	return in.Eligible, true
}

type recordDigestDisplayInput struct {
	RecordKey string
	Digest    recordDigest
	Lines     []digestLine
}

func (s *importer) recordDigestDisplayInputs() []recordDigestDisplayInput {
	rt := &s.digest
	rt.Lock()
	defer rt.Unlock()
	if rt.store == nil || !rt.ledgerLoaded || rt.fault || !rt.store.Active() {
		return nil
	}
	results := rt.store.EligibleResults()
	out := make([]recordDigestDisplayInput, 0, len(results))
	for _, res := range results {
		in, ok := s.recordDigestInspectRecordLocked(res.RecordKey)
		if !ok {
			continue
		}
		ver, err := recordStateContentVersion(res.RecordKey, in.Eligible)
		if err != nil || ver != res.Version {
			continue
		}
		digest, ok := recordDigestSanitizeDigest(res.Digest, in)
		if !ok {
			continue
		}
		out = append(out, recordDigestDisplayInput{RecordKey: res.RecordKey, Digest: digest, Lines: in.Safe})
	}
	return out
}

func (s *importer) recordDigestDisplayInputFor(recordKey string) (recordDigestDisplayInput, bool) {
	rt := &s.digest
	rt.Lock()
	defer rt.Unlock()
	if rt.store == nil || !rt.ledgerLoaded || rt.fault || !rt.store.Active() {
		return recordDigestDisplayInput{}, false
	}
	results := rt.store.EligibleResults()
	for _, res := range results {
		if res.RecordKey != recordKey {
			continue
		}
		in, ok := s.recordDigestInspectRecordLocked(recordKey)
		if !ok {
			return recordDigestDisplayInput{}, false
		}
		ver, err := recordStateContentVersion(recordKey, in.Eligible)
		if err != nil || ver != res.Version {
			return recordDigestDisplayInput{}, false
		}
		digest, ok := recordDigestSanitizeDigest(res.Digest, in)
		if !ok {
			return recordDigestDisplayInput{}, false
		}
		return recordDigestDisplayInput{RecordKey: recordKey, Digest: digest, Lines: in.Safe}, true
	}
	return recordDigestDisplayInput{}, false
}

// recordDigestSafeDisplayLines computes the forbidden evidence IDs over the
// complete ordered consent-eligible snapshot (including cross-clip secrets) and
// returns the lines that may be used to resolve raw quotes. The digest evidence
// arrays are deliberately NOT pruned: a fact citing any forbidden line is
// dropped as a whole by the display builder. Fail closed on any redaction
// context error.
func recordDigestSafeDisplayLines(lines []digestLine) ([]digestLine, bool) {
	forbidden, err := recordModelForbiddenEvidenceIDs(lines)
	if err != nil {
		return nil, false
	}
	blocked := make(map[string]bool, len(forbidden))
	for _, id := range forbidden {
		blocked[id] = true
	}
	out := make([]digestLine, 0, len(lines))
	for _, l := range lines {
		if blocked[l.ID] {
			continue
		}
		out = append(out, l)
	}
	return out, true
}

func recordDigestBuildCard(recordKey string, digest recordDigest, lines []digestLine, rules string) (wire.ConnectorInboxThing, bool) {
	display, ok := recordDigestSafeDisplayLines(lines)
	if !ok {
		return wire.ConnectorInboxThing{}, false
	}
	return recordDisplayInboxCard(recordKey, digest, display, nil, rules)
}

// recordDigestAuditCard is used by the frozen audit harness adapter. It wires
// the same production privacy filtering and pure display builder and enforces
// the same truthful, non-future source time boundary.
func recordDigestAuditCard(recordID string, lines []digestLine, d recordDigest, now time.Time) (wire.ConnectorInboxThing, bool) {
	card, ok := recordDigestBuildCard(recordID, d, lines, "")
	if !ok {
		return wire.ConnectorInboxThing{}, false
	}
	if card.At.IsZero() || card.At.After(now) {
		return wire.ConnectorInboxThing{}, false
	}
	return card, true
}

func recordDigestBuildJournalPage(recordKey string, digest recordDigest, lines []digestLine, loc *time.Location, day, segmentKey string, page int) ([]wire.Section, recordDisplayJournalPageInfo) {
	display, ok := recordDigestSafeDisplayLines(lines)
	if !ok {
		return nil, recordDisplayJournalPageInfo{}
	}
	if len(digest.Chapters) > 0 {
		sections, info := recordDigestBuildJournalPageV2(recordKey, digest, display, loc, day, segmentKey, page)
		return sections, recordDisplayJournalPageInfo{Page: info.Page, Pages: info.Pages, Shown: info.Shown, Total: info.Total, Remaining: info.Remaining}
	}
	return recordDisplayJournalSectionsPage(recordKey, digest, display, loc, day, segmentKey, page)
}

// recordDigestHistoricalFallback is the bounded historical recovery path. It
// is used only when the model cannot finish a long owner-requested backfill.
// The old implementation took the first and last sentence of eight equal
// blocks. That produced misleading titles and chapters which looked unrelated
// to the actual session. This path now names blocks from repeated source terms
// and keeps several representative source sentences, while refusing to turn
// them into decisions or follow-ups.
type recordDigestLocalBoundary struct {
	index int
	score float64
}

type recordDigestLocalPhrase struct {
	text  string
	count int
	first int
}

// recordDigestHistoricalFallback is the offline recovery path for a long
// historical Session. It uses the actual safe portal Clips and finds chapter
// boundaries from pauses plus changes in the surrounding vocabulary. The
// number of chapters is a limit, never a partition formula, so a quiet or
// repetitive Session can remain one coherent chapter.
func recordDigestHistoricalFallback(lines []digestLine) (recordDigest, bool) {
	return recordDigestHistoricalFallbackWithSecrets(lines, nil)
}

func recordDigestHistoricalFallbackWithSecrets(lines []digestLine, secrets []string) (recordDigest, bool) {
	display, ok := recordDigestSafeDisplayLines(lines)
	if !ok || len(display) == 0 {
		return recordDigest{}, false
	}
	chapters := recordDigestLocalSemanticChapters(display, secrets)
	if len(chapters) == 0 {
		return recordDigest{}, false
	}
	labels := make([]string, 0, len(chapters))
	evidence := make([]string, 0, len(chapters)*2)
	for _, chapter := range chapters {
		labels = append(labels, chapter.Title)
		evidence = append(evidence, chapter.Evidence...)
	}
	labels = recordDigestUniqueStrings(labels)
	if len(labels) > 3 {
		labels = labels[:3]
	}
	title := strings.Join(labels, "、")
	summaryText := "记录围绕" + strings.Join(labels, "、") + "展开，已按话题和时间整理，章节内保留对应原文。"
	if len(labels) == 1 {
		summaryText = "记录主要围绕" + labels[0] + "展开，章节内保留对应原文。"
	}
	title, summaryText, ok = recordDigestFallbackText(title, summaryText, "全天智记回顾", "记录已按时间整理，原文可展开查看。", secrets)
	if !ok {
		return recordDigest{}, false
	}
	evidence = recordDigestUniqueStrings(evidence)
	if len(evidence) > 8 {
		evidence = evidence[:8]
	}
	return recordDigest{
		Title:    title,
		Summary:  digestFact{Text: summaryText, Evidence: evidence},
		Chapters: chapters,
	}, true
}

// Local labels also come from untrusted transcripts. Replace the pair together
// because summaries can repeat the title, and check the replacement as well.
func recordDigestFallbackText(title, summary, neutralTitle, neutralSummary string, secrets []string) (string, string, bool) {
	check := func(title, summary string) (string, string, bool) {
		t, titleErr := recordModelCheckOutputText(title, recordModelMaxTitleRunes, true, secrets)
		s, summaryErr := recordModelCheckOutputText(summary, recordModelMaxFactRunes, false, secrets)
		return t, s, titleErr == nil && summaryErr == nil
	}
	if t, s, ok := check(title, summary); ok {
		return t, s, true
	}
	return check(neutralTitle, neutralSummary)
}

func recordDigestFallbackEligibleError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, errRecordModelCredential) || errors.Is(err, errRecordModelInput) {
		return false
	}
	return errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, errRecordModelCall) ||
		errors.Is(err, errRecordModelBudget) ||
		errors.Is(err, errRecordModelOutput)
}

func recordDigestLocalClip(text string, limit int) string {
	text = strings.TrimSpace(text)
	r := []rune(text)
	if len(r) > limit {
		return string(r[:limit]) + "…"
	}
	return text
}

// These phrases are used for labels only. The model's more conservative term
// extractor remains the source for similarity scoring.
func recordDigestLocalPhrases(text string) []string {
	text = recordModelTimeStripRe.ReplaceAllString(text, "")
	localStop := map[string]bool{
		"特别": true, "特别爱": true, "好像": true, "感觉": true, "觉得": true, "相当": true,
		"专门": true, "关注": true, "别人": true,
		"两位": true, "一个": true, "什么": true, "怎么": true,
		"就是": true, "现场": true, "对话": true, "片段": true, "记录": true,
		"单位": true, "随便": true, "呃": true,
	}
	hints := []string{"会议", "项目", "测试", "计划", "发布", "出行", "机场", "导航", "停车", "学校", "公司", "电影", "餐厅", "超市", "手机", "耳机", "价格", "套餐"}
	runes := []rune(text)
	phrases := make([]string, 0, 8)
	for _, hint := range hints {
		if strings.Contains(text, hint) && !localStop[hint] {
			phrases = append(phrases, hint)
		}
	}
	for i := 0; i < len(runes); {
		if !unicode.Is(unicode.Han, runes[i]) {
			i++
			continue
		}
		start := i
		for i < len(runes) && unicode.Is(unicode.Han, runes[i]) && !recordModelStopChars[runes[i]] {
			i++
		}
		if i-start >= 2 {
			phrase := string(runes[start:min(i, start+8)])
			if !recordModelStopTerms[phrase] && !localStop[phrase] {
				phrases = append(phrases, phrase)
			}
		}
		for i < len(runes) && unicode.Is(unicode.Han, runes[i]) && recordModelStopChars[runes[i]] {
			i++
		}
	}
	return phrases
}

func recordDigestLocalTermSet(lines []digestLine, from, to int) map[string]bool {
	terms := make(map[string]bool)
	from = max(0, from)
	to = min(len(lines), to)
	for i := from; i < to; i++ {
		for term := range recordModelSalientTerms(lines[i].Text) {
			terms[term] = true
		}
	}
	return terms
}

func recordDigestLocalJaccard(a, b map[string]bool) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 1
	}
	common := 0
	for term := range a {
		if b[term] {
			common++
		}
	}
	union := len(a) + len(b) - common
	if union == 0 {
		return 1
	}
	return float64(common) / float64(union)
}

func recordDigestLocalBoundaryScore(lines []digestLine, index int) float64 {
	if index <= 0 || index >= len(lines) {
		return 0
	}
	leftFrom := max(0, index-8)
	rightTo := min(len(lines), index+8)
	left := recordDigestLocalTermSet(lines, leftFrom, index)
	right := recordDigestLocalTermSet(lines, index, rightTo)
	shift := 1 - recordDigestLocalJaccard(left, right)
	gap := lines[index].At - lines[index-1].End
	gapScore := 0.0
	switch {
	case gap >= 45*time.Second.Milliseconds():
		gapScore = 4
	case gap >= 15*time.Second.Milliseconds():
		gapScore = 2.5
	case gap >= 5*time.Second.Milliseconds():
		gapScore = 1
	}
	return gapScore + shift*3
}

func recordDigestLocalSemanticChapters(lines []digestLine, secrets []string) []recordChapter {
	if len(lines) == 0 {
		return nil
	}
	// This scales with record length but is only a cap on strong boundaries.
	// It never determines the ranges themselves.
	target := 3 + len(lines)/220
	target = min(12, max(3, target))
	minLines := max(12, len(lines)/(target*3))
	candidates := make([]recordDigestLocalBoundary, 0, len(lines)/8)
	for i := 1; i < len(lines); i++ {
		score := recordDigestLocalBoundaryScore(lines, i)
		if score >= 2.6 {
			candidates = append(candidates, recordDigestLocalBoundary{index: i, score: score})
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].score == candidates[j].score {
			return candidates[i].index < candidates[j].index
		}
		return candidates[i].score > candidates[j].score
	})
	chosen := make([]int, 0, target-1)
	for _, candidate := range candidates {
		if len(chosen) >= target-1 {
			break
		}
		valid := candidate.index >= minLines && candidate.index <= len(lines)-minLines
		for _, old := range chosen {
			distance := candidate.index - old
			if distance < 0 {
				distance = -distance
			}
			if distance < minLines {
				valid = false
				break
			}
		}
		if valid {
			chosen = append(chosen, candidate.index)
		}
	}
	sort.Ints(chosen)
	chapters := make([]recordChapter, 0, len(chosen)+1)
	start := 0
	for _, end := range append(chosen, len(lines)) {
		if end <= start {
			continue
		}
		chapter, ok := recordDigestLocalChapter(lines, start, end, secrets)
		if !ok {
			return nil
		}
		chapters = append(chapters, chapter)
		start = end
	}
	return chapters
}

func recordDigestLocalChapter(lines []digestLine, from, to int, secrets []string) (recordChapter, bool) {
	phrases := make(map[string]*recordDigestLocalPhrase)
	lineScore := make([]int, to-from)
	for i := from; i < to; i++ {
		for _, phrase := range recordDigestLocalPhrases(lines[i].Text) {
			item := phrases[phrase]
			if item == nil {
				item = &recordDigestLocalPhrase{text: phrase, first: i}
				phrases[phrase] = item
			}
			item.count++
			lineScore[i-from]++
		}
	}
	ordered := make([]*recordDigestLocalPhrase, 0, len(phrases))
	for _, phrase := range phrases {
		ordered = append(ordered, phrase)
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].count == ordered[j].count {
			return ordered[i].first < ordered[j].first
		}
		return ordered[i].count > ordered[j].count
	})
	labels := make([]string, 0, 2)
	for _, phrase := range ordered {
		contained := false
		for _, old := range labels {
			if strings.Contains(old, phrase.text) || strings.Contains(phrase.text, old) {
				contained = true
				break
			}
		}
		if !contained {
			labels = append(labels, phrase.text)
		}
		if len(labels) == 2 {
			break
		}
	}
	title := strings.Join(labels, "与")
	selected := make([]int, 0, 4)
	for n := 0; n < 4; n++ {
		best := -1
		for i := from; i < to; i++ {
			if slices.Contains(selected, i) {
				continue
			}
			if best < 0 || lineScore[i-from] > lineScore[best-from] {
				best = i
			}
		}
		if best < 0 || lineScore[best-from] == 0 {
			break
		}
		selected = append(selected, best)
	}
	sort.Ints(selected)
	// Evidence is emitted in source order. The previous implementation added
	// the range end before representative interior clips, which violated the
	// chapter contract and caused otherwise safe long-session chapters to be
	// discarded by the display sanitizer.
	evidenceIdx := append([]int{from}, selected...)
	if to-1 != from {
		evidenceIdx = append(evidenceIdx, to-1)
	}
	slices.Sort(evidenceIdx)
	evidence := make([]string, 0, len(evidenceIdx))
	for _, i := range evidenceIdx {
		if len(evidence) == 0 || evidence[len(evidence)-1] != lines[i].ID {
			evidence = append(evidence, lines[i].ID)
		}
	}
	if title == "" {
		if len(selected) > 0 {
			phrases := recordDigestLocalPhrases(lines[selected[0]].Text)
			if len(phrases) > 0 {
				title = recordDigestLocalClip(phrases[0], 20)
			}
		}
	}
	if len([]rune(title)) > 28 {
		title = recordDigestLocalClip(title, 28)
	}
	start := time.UnixMilli(lines[from].At).UTC().Format("15:04")
	end := time.UnixMilli(lines[to-1].End).UTC().Format("15:04")
	summary := fmt.Sprintf("%s时段提到%s，覆盖 %s 至 %s，原文可展开查看。", start, title, start, end)
	title, summary, ok := recordDigestFallbackText(title, summary, "片段回顾 · "+start, "该时段覆盖 "+start+" 至 "+end+"，原文可展开查看。", secrets)
	if !ok {
		return recordChapter{}, false
	}
	return recordChapter{Title: title, StartID: lines[from].ID, EndID: lines[to-1].ID, Summary: summary, Evidence: evidence}, true
}

func recordDigestUniqueStrings(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, item := range in {
		item = strings.TrimSpace(item)
		if item != "" && !seen[item] {
			seen[item] = true
			out = append(out, item)
		}
	}
	return out
}

func recordDigestLegacyThread(recordKey string) string {
	return "rng-" + hashID("official/v1/"+recordKey)
}

func recordDigestContextThread(recordKey string) string {
	return "rng-" + hashID("official/context/v1/"+recordKey)
}

func (s *importer) recordDigestMonotonicCardLocked(recordKey string, card wire.ConnectorInboxThing, now time.Time) wire.ConnectorInboxThing {
	rt := &s.digest
	rt.Lock()
	defer rt.Unlock()
	if !rt.enabled.Load() || rt.fault || rt.store == nil || !rt.ledgerLoaded || !rt.store.Active() {
		return card
	}
	if rt.cardAt == nil {
		rt.cardAt = map[string]int64{}
	}
	prev := rt.cardAt[recordKey]
	changed := false
	if prev > 0 && prev <= now.UnixMilli() && prev > card.At.UnixMilli() {
		card.At = time.UnixMilli(prev).UTC()
	}
	at := card.At.UnixMilli()
	if at > prev {
		rt.cardAt[recordKey] = at
		if rt.ledgerLoaded {
			if rec := rt.ledger.Records[recordKey]; rec != nil && rec.CardAt != at {
				rec.CardAt = at
				changed = true
			}
		}
	}
	if changed && !rt.fault {
		_ = s.recordDigestSaveLedgerLocked()
	}
	return card
}

func (s *importer) recordDigestMonotonicCard(recordKey string, card wire.ConnectorInboxThing, now time.Time) wire.ConnectorInboxThing {
	s.digest.commitMu.Lock()
	defer s.digest.commitMu.Unlock()
	return s.recordDigestMonotonicCardLocked(recordKey, card, now)
}

// A digest covers a whole session, so even an uncited clip can disqualify it.
type digestPoll struct {
	at                     time.Time
	window                 gatewayWindow
	quarantined, oversized map[string]bool
}

func (p *digestPoll) allows(id string, lines []digestLine, since int64) bool {
	if p == nil || p.quarantined[id] || p.oversized[id] || len(lines) == 0 || p.window.From <= 0 || since <= 0 {
		return false
	}
	for _, l := range lines {
		if l.At < max(since, p.window.From) || l.End > p.window.To {
			return false
		}
	}
	return true
}

func (s *importer) digestDeliveryPoll() (*digestPoll, int64, string) {
	if !s.contextEnabled() {
		return nil, 0, ""
	}
	f := &s.context
	f.mu.RLock()
	defer f.mu.RUnlock()
	p := f.digestPoll
	if p == nil || f.index.Rebuilding || f.index.Since != s.portal.since || f.epoch <= 0 || !hexKey.MatchString(f.consent) {
		return nil, 0, ""
	}
	st, ok := s.loadHealth()
	if !ok || st.Blocked || st.Failures != 0 || !st.Next.IsZero() || st.Last.IsZero() || !st.Last.Equal(p.at) {
		return nil, 0, ""
	}
	return p, f.epoch, f.consent
}

// recordDigestInboxAuthorized verifies that every line in the digest display
// snapshot is currently authorized by the active tagged release/context
// stamp, not merely present in the ledger. This blocks paused/resumed epochs
// from re-delivering pre-resume content as inbox cards.
func (s *importer) recordDigestInboxAuthorized(in recordDigestDisplayInput, poll *digestPoll, epoch int64, consent string) bool {
	if epoch <= 0 || consent == "" || len(in.Lines) == 0 || !hexKey.MatchString(in.RecordKey) {
		return false
	}
	base := filepath.Join(s.gatewayBase(), in.RecordKey)
	if _, err := os.Lstat(base + ".pending"); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	r, found, err := loadGatewayRecord(base+".json", in.RecordKey)
	if err != nil || !found || !poll.allows(in.RecordKey, recordDigestLinesFromGatewayRecord(r), s.portal.since) {
		return false
	}
	for _, l := range in.Lines {
		c, ok := r.Clips[l.ID]
		if !ok || c.InboxEpoch != epoch || c.InboxConsent != consent || l.At <= epoch {
			return false
		}
		if c.Row.At != l.At || c.Row.End != l.End || c.Row.Text != l.Text {
			return false
		}
	}
	return true
}

func (s *importer) recordDigestAppendInbox(out wire.ConnectorCollectResult, now time.Time) wire.ConnectorCollectResult {
	if !s.digest.enabled.Load() || !s.cfg.Gateway {
		return out
	}
	rt := &s.digest
	rt.commitMu.Lock()
	defer rt.commitMu.Unlock()
	rt.Lock()
	if rt.store == nil || !rt.ledgerLoaded || rt.fault || !rt.enabled.Load() || !rt.store.Active() {
		rt.Unlock()
		return out
	}
	managed := make(map[string]bool, len(rt.ledger.Records))
	for id := range rt.ledger.Records {
		managed[id] = true
	}
	results := rt.store.EligibleResults()
	var inputs []recordDigestDisplayInput
	for _, res := range results {
		in, ok := s.recordDigestInspectRecordLocked(res.RecordKey)
		if !ok {
			continue
		}
		ver, err := recordStateContentVersion(res.RecordKey, in.Eligible)
		if err != nil || ver != res.Version {
			continue
		}
		digest, ok := recordDigestSanitizeDigest(res.Digest, in)
		if !ok {
			continue
		}
		inputs = append(inputs, recordDigestDisplayInput{RecordKey: res.RecordKey, Digest: digest, Lines: in.Safe})
	}
	rt.Unlock()

	poll, epoch, consent := s.digestDeliveryPoll()
	var cards []wire.ConnectorInboxThing
	emitted := map[string]bool{}
	if poll != nil {
		for _, in := range inputs {
			if emitted[in.RecordKey] || !s.recordDigestInboxAuthorized(in, poll, epoch, consent) {
				continue
			}
			card, ok := recordDigestBuildCard(in.RecordKey, in.Digest, in.Lines, s.cfg.Triage)
			if !ok || card.At.IsZero() || card.At.After(now) {
				continue
			}
			card = s.recordDigestMonotonicCardLocked(in.RecordKey, card, now)
			emitted[in.RecordKey] = true
			cards = append(cards, card)
		}
	}
	// Suppress old context/legacy threads for every record managed by the
	// digest ledger, even while waiting/updating/restarting or while delivery
	// is paused, so exactly one stable main thread exists for the record.
	suppress := map[string]bool{}
	for id := range managed {
		suppress[recordDigestLegacyThread(id)] = true
		suppress[recordDigestContextThread(id)] = true
	}
	keep := make([]wire.ConnectorInboxThing, 0, len(out.Things)+len(cards))
	seen := map[string]bool{}
	for _, row := range out.Things {
		if suppress[row.Thread] || seen[row.Thread] {
			continue
		}
		seen[row.Thread] = true
		keep = append(keep, row)
	}
	if current, _, _ := s.digestDeliveryPoll(); current != poll {
		cards = nil
	}
	for _, c := range cards {
		if seen[c.Thread] {
			continue
		}
		seen[c.Thread] = true
		keep = append(keep, c)
	}
	out.Things = keep
	return out
}

func (s *importer) recordDigestJournalSections(req *ext.UIRequest, st *readerState, g segment, groups []segment) []wire.Section {
	if !s.digest.enabled.Load() || !s.cfg.Gateway || st == nil || len(g.Lines) == 0 {
		return nil
	}
	recordKey := g.Lines[0].Session
	if !hexKey.MatchString(recordKey) {
		return nil
	}
	for _, x := range g.Lines {
		if x.Session != recordKey {
			return nil
		}
	}
	// Show the digest once per day for this record: attach it to the first
	// segment of the record in the current day's groups.
	for _, other := range groups {
		if len(other.Lines) == 0 || other.Lines[0].Session != recordKey {
			continue
		}
		if other.Key != g.Key {
			return nil
		}
		break
	}
	in, ok := s.recordDigestDisplayInputFor(recordKey)
	if !ok {
		return nil
	}
	loc := time.UTC
	if req != nil {
		loc = zoneOf(req.TZ)
	}
	page := st.DigestPage + 1
	if page < 1 {
		page = 1
	}
	sections, info := recordDigestBuildJournalPage(recordKey, in.Digest, in.Lines, loc, st.Day, g.Key, page)
	if len(sections) == 0 && info.Pages > 0 && page > info.Pages {
		page = info.Pages
		sections, info = recordDigestBuildJournalPage(recordKey, in.Digest, in.Lines, loc, st.Day, g.Key, page)
	}
	if len(sections) == 0 {
		st.DigestPage = 0
		return nil
	}
	if info.Page > 0 {
		st.DigestPage = info.Page - 1
	}
	var navItems []wire.Component
	if info.Page > 1 {
		prev := tap(recordDigestJournalPrevID, "上一页摘要")
		prev.Key = "rd-digest-prev"
		navItems = append(navItems, prev)
	}
	if info.Remaining > 0 || (info.Pages > 0 && info.Page < info.Pages) {
		next := tap(recordDigestJournalNextID, "下一页摘要")
		next.Key = "rd-digest-next"
		navItems = append(navItems, next)
	}
	if len(navItems) > 0 {
		sections = append(sections, wire.Section{
			Key: recordDigestJournalNavKey, Title: "摘要翻页",
			Items:  navItems,
			Footer: "仅翻阅已生成的记录摘要页码，不会重新调用模型或更改任何内容。",
		})
	}
	return sections
}

type recordDigestGuardContext struct {
	context.Context
	check func() error
}

func (c recordDigestGuardContext) Err() error {
	if c.check != nil {
		if err := c.check(); err != nil {
			return err
		}
	}
	return c.Context.Err()
}

func newRecordDigestCall(h hub) digestCall {
	return func(ctx context.Context, prompt string) (string, error) {
		if h == nil {
			return "", errors.New("model host unavailable")
		}
		if ctx == nil {
			ctx = context.Background()
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		system, data, ok := strings.Cut(prompt, recordModelDataMarker)
		if !ok || strings.TrimSpace(system) == "" || strings.TrimSpace(data) == "" {
			return "", errors.New("invalid record digest prompt")
		}
		budget := recordDigestModelCallTimeout
		timeoutSeconds := int(budget / time.Second)
		callCtx := ctx
		var cancel context.CancelFunc
		if deadline, ok := ctx.Deadline(); ok {
			left := time.Until(deadline)
			if left < 2*time.Second {
				timeoutSeconds = 1
			} else if left-2*time.Second < budget {
				budget = left - 2*time.Second
				if budget < time.Second {
					budget = time.Second
				}
				timeoutSeconds = int(budget / time.Second)
				if timeoutSeconds < 1 {
					timeoutSeconds = 1
				}
				callCtx, cancel = context.WithTimeout(ctx, budget)
			} else {
				callCtx, cancel = context.WithTimeout(ctx, budget)
			}
		} else {
			callCtx, cancel = context.WithTimeout(ctx, budget)
		}
		if cancel != nil {
			defer cancel()
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		reply, err := h.ModelComplete(callCtx, wire.ModelCompleteParams{
			System:         strings.TrimSpace(system),
			Messages:       []wire.ModelMessage{{Role: wire.ModelRoleUser, Content: strings.TrimSpace(data)}},
			Label:          recordDigestModelLabel,
			MaxTokens:      recordDigestModelMaxTokens,
			TimeoutSeconds: timeoutSeconds,
		})
		if err != nil {
			return "", err
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if reply.StopReason != "end_turn" || strings.TrimSpace(reply.Text) == "" || len(reply.Text) > recordModelMaxResponseBytes {
			return "", errors.New("record digest model output incomplete")
		}
		return reply.Text, nil
	}
}

// recordDigestAuditContextHub binds the model host call to the caller's
// original context even when local redaction preparation is allowed to finish
// after an extremely short deadline (race instrumentation can slow the frozen
// budget fixture beyond its 80 ms test deadline). The host call itself still
// sees the original deadline/cancellation.
type recordDigestAuditContextHub struct {
	hub hub
	ctx context.Context
}

func (w recordDigestAuditContextHub) ModelComplete(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
	return w.hub.ModelComplete(w.ctx, p)
}

func (w recordDigestAuditContextHub) DeviceRelayDevices(_ context.Context, p wire.DeviceRelayDevicesParams) (wire.DeviceRelayDevicesResult, error) {
	return w.hub.DeviceRelayDevices(w.ctx, p)
}

func (w recordDigestAuditContextHub) DeviceRelayCall(_ context.Context, p wire.DeviceRelayCallParams) (wire.DeviceRelayCallResult, error) {
	return w.hub.DeviceRelayCall(w.ctx, p)
}

func (w recordDigestAuditContextHub) KBPutDoc(_ context.Context, p wire.KBPutDocParams) (wire.KBPutDocResult, error) {
	return w.hub.KBPutDoc(w.ctx, p)
}

func recordDigestAuditAnalyze(ctx context.Context, h hub, recordID string, lines []digestLine) (recordDigest, bool) {
	_ = recordID
	if ctx == nil || h == nil {
		return recordDigest{}, false
	}
	prepCtx := ctx
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		prepCtx = context.WithoutCancel(ctx)
		h = recordDigestAuditContextHub{hub: h, ctx: ctx}
	}
	d, err := analyzeRecord(prepCtx, lines, newRecordDigestCall(h))
	if err != nil {
		return recordDigest{}, false
	}
	return d, true
}

func (s *importer) recordDigestRunOnce(ctx context.Context, modelHub hub) (bool, string) {
	return s.recordDigestRunScoped(ctx, modelHub, nil)
}

func (s *importer) recordDigestRunScoped(ctx context.Context, modelHub hub, poll *digestPoll) (bool, string) {
	rt := &s.digest
	rt.Lock()
	fault := rt.fault
	faultMsg := rt.faultMessage
	rt.Unlock()
	if fault {
		if faultMsg != "" {
			return false, faultMsg
		}
		return false, s.recordDigestFaultText()
	}
	if !s.digest.enabled.Load() {
		return false, "整份记录摘要未开启。"
	}
	if !s.recordDigestBaseReady() {
		return false, "官方智记导入未开启，整份记录摘要当前不可用。"
	}
	var allowed map[string]bool
	if poll != nil {
		allowed = make(map[string]bool)
	}
	if !s.recordDigestEnsure(poll, allowed) {
		return false, s.recordDigestFaultText()
	}
	if !s.models || modelHub == nil {
		return false, "缺少模型权限或模型服务不可用，未调用模型。"
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// Claim and snapshot atomically with respect to disable/re-enable. No
	// lock is held across the model call so a reply callback may close or
	// reopen the feature synchronously.
	var (
		store      *recordStateStore
		gen        uint64
		claim      recordStateClaim
		inspection recordDigestInspection
		lines      []digestLine
		revCtx     context.Context
	)
	rt.commitMu.Lock()
	rt.Lock()
	if rt.store == nil || !rt.ledgerLoaded || rt.fault || !rt.enabled.Load() || !rt.store.Active() {
		rt.Unlock()
		rt.commitMu.Unlock()
		return false, s.recordDigestFaultText()
	}
	store = rt.store
	gen = rt.generation
	claim, ok, err := store.claimAllowed(allowed)
	if err != nil {
		rt.Unlock()
		rt.commitMu.Unlock()
		return false, "摘要调度状态不可用，未调用模型。"
	}
	if !ok {
		rt.Unlock()
		rt.commitMu.Unlock()
		return false, ""
	}
	if got, ok := s.recordDigestInspectRecordLocked(claim.RecordKey); ok {
		ver, verr := recordStateContentVersion(claim.RecordKey, got.Eligible)
		if verr == nil && ver == claim.Version && len(got.Eligible) == claim.LineCount {
			inspection = got
			lines = got.Eligible
		}
	}
	if lines == nil {
		_ = store.Fail(claim)
		rt.Unlock()
		rt.commitMu.Unlock()
		return false, "记录内容已变化或未通过隐私检查，本次摘要未生成。"
	}
	revCtx = rt.revokeCtx
	rt.Unlock()
	rt.commitMu.Unlock()

	baseCtx := ctx
	var timeoutCancel context.CancelFunc
	if deadline, has := ctx.Deadline(); !has || time.Until(deadline) > recordDigestOverallTimeout {
		baseCtx, timeoutCancel = context.WithTimeout(ctx, recordDigestOverallTimeout)
		defer timeoutCancel()
	}
	runCtx, cancelRun := context.WithCancel(baseCtx)
	defer cancelRun()
	if revCtx != nil {
		stop := context.AfterFunc(revCtx, cancelRun)
		defer stop()
	}
	// Synchronously verify the original revoke context and this run's
	// generation before every model call (including chunk calls and synthesis).
	// context.AfterFunc is asynchronous, so ctx.Err alone can lag under
	// single-thread scheduling; this guard never holds a lock across the call.
	guard := func() error {
		if revCtx == nil || revCtx.Err() != nil {
			if revCtx != nil && revCtx.Err() != nil {
				return revCtx.Err()
			}
			return context.Canceled
		}
		rt.Lock()
		valid := rt.store == store && rt.generation == gen && rt.enabled.Load() && !rt.fault && store.Active()
		rt.Unlock()
		if !valid {
			return context.Canceled
		}
		return nil
	}
	guardedCtx := recordDigestGuardContext{Context: runCtx, check: guard}
	digest, aerr := analyzeRecord(guardedCtx, inspection.ModelLines, newRecordDigestCall(modelHub))
	fallbackUsed := false
	if aerr != nil {
		rt.commitMu.Lock()
		rt.Lock()
		current := rt.store == store && rt.generation == gen && rt.enabled.Load() && !rt.fault && store.Active()
		rt.Unlock()
		if current && claim.Attempt >= store.cfg.MaxAttempts && recordDigestFallbackEligibleError(aerr) && len(inspection.Safe) > 0 {
			fallback, ok := recordDigestHistoricalFallbackWithSecrets(inspection.Safe, inspection.Secrets)
			if ok {
				// Chapters must cover the full claim, including any forbidden
				// boundary clips. Only keep facts grounded in the safe subset.
				if len(inspection.Safe) < len(inspection.Eligible) {
					fallback.Chapters = nil
				}
				fallback, ok = recordDigestSanitizeDigest(fallback, inspection)
				if ok {
					digest = fallback
					fallbackUsed = true
				}
			}
		}
		if !fallbackUsed {
			if current {
				_ = store.Fail(claim)
			}
			rt.commitMu.Unlock()
			if !current {
				return false, "本次摘要已取消或失效，未展示。"
			}
			return false, "本次未能生成摘要，原文已保留；稍后按有界退避重试。"
		}
		rt.commitMu.Unlock()
	}
	sanitized := fallbackUsed
	if !fallbackUsed {
		digest, sanitized = recordDigestSanitizeDigest(digest, inspection)
	}
	if !sanitized {
		rt.commitMu.Lock()
		rt.Lock()
		current := rt.store == store && rt.generation == gen && rt.enabled.Load() && !rt.fault && store.Active()
		rt.Unlock()
		if current {
			_ = store.Fail(claim)
		}
		rt.commitMu.Unlock()
		if !current {
			return false, "本次摘要结果已失效，未展示。"
		}
		return false, "本次结果未通过隐私检查，未保存或展示。"
	}
	rt.commitMu.Lock()
	rt.Lock()
	current := rt.store == store && rt.generation == gen && rt.enabled.Load() && !rt.fault && store.Active()
	rt.Unlock()
	if !current {
		rt.commitMu.Unlock()
		return false, "本次摘要结果已失效，未展示。"
	}
	cerr := store.Complete(claim, digest)
	if cerr != nil {
		switch {
		case errors.Is(cerr, errRecordStateInvalid):
			_ = store.Fail(claim)
		case errors.Is(cerr, errRecordStateExpired), errors.Is(cerr, errRecordStateStale), errors.Is(cerr, errRecordStateInactive), errors.Is(cerr, errRecordStateClaim):
			// Discard stale result; the store handles retry accounting.
		default:
			rt.commitMu.Unlock()
			return false, "摘要状态写入失败，稍后重试。"
		}
		rt.commitMu.Unlock()
		return false, "本次摘要结果已失效，未展示。"
	}
	rt.commitMu.Unlock()
	if s.digest.enabled.Load() {
		if hc, ok := s.host.(interface{ ConnectorChanged(string, string) error }); ok {
			_ = hc.ConnectorChanged("rayneo", "inbox")
		}
	}
	if fallbackUsed {
		return true, "模型重试耗尽，已生成本地分段摘要。"
	}
	return true, "已生成一份记录摘要。"
}

func (s *importer) recordDigestFaultText() string {
	rt := &s.digest
	rt.Lock()
	defer rt.Unlock()
	if rt.fault && rt.faultMessage != "" {
		return rt.faultMessage
	}
	return "摘要状态尚未就绪，已保持关闭显示；未调用模型。"
}

func (s *importer) recordDigestRunAfterSync(ctx context.Context, h *ext.Hub, batch gatewayBatch) bool {
	if !s.recordDigestConfigured() {
		return false
	}
	rt := &s.digest
	rt.Lock()
	ready := rt.store != nil && rt.ledgerLoaded && !rt.fault
	rt.Unlock()
	if !ready {
		return false
	}
	if ctx != nil {
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < 8*time.Second {
			return false
		}
	}
	var modelHub hub
	if h != nil {
		modelHub = h
	} else {
		modelHub = s.host
	}
	// gatewayRun holds the single writer lock through the scan and claim.
	poll := &digestPoll{window: batch.window, quarantined: batch.quarantined, oversized: batch.oversized}
	ok, _ := s.recordDigestRunScoped(ctx, modelHub, poll)
	return ok
}

func (s *importer) recordDigestSection(req *ext.UIRequest) (wire.Section, bool) {
	items := []wire.Component{prose(recordDigestDisclosureNote)}
	rt := &s.digest
	rt.Lock()
	active := rt.enabled.Load() && rt.store != nil && rt.ledgerLoaded && !rt.fault && rt.store.Active()
	fault := rt.faultMessage
	count := 0
	if active {
		count = len(rt.store.EligibleResults())
	}
	rt.Unlock()
	switch {
	case !s.recordDigestBaseReady():
		items = append(items, prose("官方智记导入未开启或插件目录不可用；整份记录摘要保持关闭，不调用模型。"))
	case fault != "":
		items = append(items, prose(fault))
		reset := tap("record_digest_disable", "关闭并清除摘要状态")
		reset.Key = "record-digest-reset"
		reset.Action.Confirm = "关闭将清除插件私有的摘要状态和已生成摘要；重新开启需重新同意且不补发此前记录。原始官方智记记录和知识库文档不受影响。"
		items = append(items, reset)
	case active:
		items = append(items, prose(fmt.Sprintf("已独立同意整份记录摘要（与旧收件箱开关无关）。当前可用摘要 %d 条。分析结果可在「智记」单独展示；写入收件箱还必须同时满足当前有效带标签放行、入箱同意及同步前提，暂停后立即停投，恢复不补发未授权内容。仅分析同意界线后首次观察或变更的片段；同意前记录不发送。每记录一张稳定主卡；生成后仍需你在「智记」逐句原文核对来源。", count)))
		items = append(items, prose(fmt.Sprintf("调度与限额：全局单飞 1 个任务；内容稳定 15 分钟或持续变化满 60 分钟可生成；失败按 1 分钟、2 分钟退避，最多 3 次；租约 10 分钟。模型单次调用超时 %d 秒、单次整体上限 %d 秒；输入每段 ≤32 KiB 且 ≤1024 片段，最多 128 段后合成；模型输出 MaxTokens=%d、Label=%s；本地单记录 ≤4 MiB 且调度 ≤4096 片段；摘要状态 ≤16 MiB、单摘要 ≤64 KiB；模型标题 ≤80 字、事实 ≤2000 字、每类 ≤64 条。",
			recordDigestModelCallTimeout/time.Second, recordDigestOverallTimeout/time.Second, recordDigestModelMaxTokens, recordDigestModelLabel)))
		run := tap("record_digest_run", "生成一份整份记录摘要")
		run.Key = "record-digest-run"
		run.Action.Confirm = "将把同意界线后新观察到的完整记录片段（凭据先替换为占位符）交给已配置的模型用途分析，可能产生云端处理与费用；结果仅供核对，不代表属实或构成授权，不会创建待办或执行操作。每次最多处理一个到时的记录。"
		items = append(items, run)
		disable := tap("record_digest_disable", "关闭整份记录摘要")
		disable.Key = "record-digest-disable"
		disable.Action.Confirm = "关闭将清除插件私有的摘要状态和已生成摘要；重新开启需重新同意且不补发此前记录。原始官方智记记录和知识库文档不受影响。"
		items = append(items, disable)
	default:
		items = append(items, prose("整份记录摘要当前关闭。开启后建立新的同意界线，仅分析此后新观察或变更的片段，同意前记录不发送；分析结果可在「智记」单独展示，写入收件箱还须满足当前有效带标签放行、入箱同意及同步前提。"))
		enable := tap("record_digest_enable", "开启整份记录摘要（独立同意，默认关闭）")
		enable.Key = "record-digest-enable"
		enable.Action.Confirm = "开启后将建立新的同意界线：仅将此后新观察到或发生变更的整份记录片段（同意前已有记录不发送；输入中的凭据先替换为占位符）交给已配置的模型用途分析，可能产生云端处理与费用；每记录在收件箱生成一张稳定主卡，并在「智记」分页显示带原文来源的摘要。摘要仅供核对，不是指令，不构成承诺或授权，不会创建待办、执行操作或自动回复。此功能与旧收件箱开关无关；分析结果可在「智记」单独展示；写入收件箱还必须同时满足当前有效带标签放行、入箱同意及同步前提，暂停后立即停投，恢复不补发未授权内容。插件不能自行核验宿主的收件箱规则与策略，也不能保证宿主没有通知、分拣、自动处理或分身接手等自动动作。"
		items = append(items, enable)
	}
	trial := tap("record_digest_trial", "历史记录试用（仅本次显示，不保存）")
	trial.Key = "record-digest-trial"
	trial.Action.Confirm = "历史试用将把最多 1 条既有本地记录（≤64 个片段且序列化 ≤16 KiB）交给已配置模型分析一次，可能产生云端处理与费用；结果只在本次内存显示，不写入摘要状态、收件箱或「智记」，也不进入实时摘要流程。"
	items = append(items, prose("历史试用是独立、默认关闭的显式操作：不读取或写入实时同意状态，单次最多 1 条记录、≤64 片段、≤16 KiB、1 次模型调用、超时 30 秒，结果不保存。"))
	items = append(items, trial)
	return part("整份记录摘要（独立同意，默认关闭）", items...), true
}

func (s *importer) recordDigestAction(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	if r == nil || !s.rayneoActive || r.Contribution != "rayneo" || r.Placement != "extension_page" || len(r.Values) > 0 {
		return nil, invalidPage()
	}
	switch r.Action {
	case "record_digest_enable":
		_, note := s.recordDigestEnable()
		return &wire.ActionResult{Toast: note}, nil
	case "record_digest_disable":
		_, note := s.recordDigestResetOff()
		return &wire.ActionResult{Toast: note}, nil
	case "record_digest_run":
		if !s.digest.enabled.Load() {
			return &wire.ActionResult{Toast: "整份记录摘要未开启。"}, nil
		}
		var modelHub hub
		if r.Hub != nil {
			modelHub = r.Hub
		} else {
			modelHub = s.host
		}
		ok, note := s.recordDigestRunOnce(ctx, modelHub)
		if ok && r.Hub != nil && s.timelineActive {
			_ = r.Hub.Invalidate("journal")
		}
		if note == "" {
			note = "当前没有到时的待生成摘要（内容变化后需静默 15 分钟；持续变化满 60 分钟可生成阶段摘要）。"
		}
		return &wire.ActionResult{Toast: note}, nil
	case "record_digest_trial":
		return s.recordDigestTrialAction(ctx, r)
	default:
		return nil, invalidPage()
	}
}

func (s *importer) recordDigestTrialAction(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	if !s.cfg.Gateway || s.gatewayBase() == "" {
		return &wire.ActionResult{Toast: "官方智记导入未开启，无法读取本地记录。"}, nil
	}
	if !s.models || (r.Hub == nil && s.host == nil) {
		return &wire.ActionResult{Toast: "缺少模型权限或模型服务不可用，未调用模型。"}, nil
	}
	var modelHub hub
	if r.Hub != nil {
		modelHub = r.Hub
	} else {
		modelHub = s.host
	}
	records, err := s.recordDigestScanRecords()
	if err != nil {
		return &wire.ActionResult{Toast: "无法读取本地记录，未调用模型。"}, nil
	}
	live := map[string]bool{}
	for _, in := range s.recordDigestDisplayInputs() {
		live[in.RecordKey] = true
	}
	keys := make([]string, 0, len(records))
	for id := range records {
		keys = append(keys, id)
	}
	slices.Sort(keys)
	for _, id := range keys {
		if live[id] {
			continue
		}
		lines := records[id]
		if len(lines) == 0 || len(lines) > recordDigestTrialMaxLines {
			continue
		}
		prepared, privacy, prepOK := recordDigestFullPrivacy(lines)
		if !prepOK {
			return &wire.ActionResult{Toast: "历史试用摘要为空或未通过隐私检查，未显示。"}, nil
		}
		for i, l := range lines {
			if !privacy.Forbidden[l.ID] {
				privacy.Safe = append(privacy.Safe, l)
			}
			l.Text = prepared[i].text
			privacy.ModelLines = append(privacy.ModelLines, l)
		}
		payload, encErr := recordModelRecordPayload(prepared)
		if encErr != nil || len(payload) > recordDigestTrialMaxBytes {
			continue
		}
		if ctx == nil {
			ctx = context.Background()
		}
		runCtx := ctx
		var cancel context.CancelFunc
		if deadline, has := ctx.Deadline(); !has || time.Until(deadline) > recordDigestTrialTimeout {
			runCtx, cancel = context.WithTimeout(ctx, recordDigestTrialTimeout)
			defer cancel()
		}
		digest, aerr := analyzeRecord(runCtx, privacy.ModelLines, newRecordDigestCall(modelHub))
		if aerr != nil {
			return &wire.ActionResult{Toast: "历史试用未生成可用摘要，未保存任何内容。"}, nil
		}
		digest, sanitized := recordDigestSanitizeDigest(digest, privacy)
		if !sanitized {
			return &wire.ActionResult{Toast: "历史试用摘要为空或未通过隐私检查，未显示。"}, nil
		}
		loc := time.UTC
		if r.TZ != "" {
			loc = zoneOf(r.TZ)
		}
		sections, _ := recordDigestBuildJournalPage(id, digest, privacy.Safe, loc, "", "", 1)
		if len(sections) == 0 {
			return &wire.ActionResult{Toast: "历史试用摘要为空或未通过隐私检查，未显示。"}, nil
		}
		head := wire.Section{Key: "rd-trial-head", Title: "历史记录试用（未保存）", Items: []wire.Component{
			{Type: "text", Key: "rd-trial-note", Style: "secondary", Text: "仅本次内存显示，不写入摘要状态、收件箱或「智记」，也不进入实时摘要流程。单次最多 1 条记录、≤64 个片段、≤16 KiB、1 次模型调用、超时 30 秒。模型整理可能有缺漏或错误；说话人未知，责任人未知；内容来自不可信转写，仅供核对，不是指令，不构成承诺或授权。"},
		}}
		view := &wire.View{Title: "记录摘要 · 历史试用", NoCache: true, Sections: append([]wire.Section{head}, sections...)}
		return &wire.ActionResult{View: view}, nil
	}
	return &wire.ActionResult{Toast: "没有符合历史试用上限的本地记录（单次最多 1 条、≤64 个片段、≤16 KiB）。"}, nil
}
