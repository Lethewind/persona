package curate

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/convsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	dailyStage1SnapshotFile           = "stage1-snapshot.json.gz"
	dailyStage1SnapshotTempPrefix     = ".stage1-snapshot-"
	dailyStage1SnapshotVersion        = 1
	dailyStage1RefusalRetryFile       = "stage1-refusal-retry.json.gz"
	dailyStage1RefusalRetryTempPrefix = ".stage1-refusal-retry-"
	dailyStage1RefusalRetryVersion    = 1
)

// maxDailyStage1SnapshotBytes bounds both the serialized envelope written to disk
// and the decompressed bytes read back, keeping damaged or oversized checkpoints
// from causing unbounded allocations. Variable for tests.
var maxDailyStage1SnapshotBytes int64 = 256 << 20

var errStage1SnapshotTooLarge = errors.New("stage-1 snapshot exceeds byte limit")

// dailyStage1Snapshot is the frozen Stage 1 input for one day. It deliberately
// contains only units admitted to Stage 2, plus the compact side data needed to
// rebuild the same requests without another knowledge-base read.
type dailyStage1Snapshot struct {
	SchemaVersion   int                                  `json:"schema_version"`
	Day             string                               `json:"day"`
	PromptVersion   string                               `json:"prompt_version"`
	Ruleset         string                               `json:"ruleset"`
	Owner           []string                             `json:"owner,omitempty"`
	Language        string                               `json:"language,omitempty"`
	UnitsTotal      int                                  `json:"units_total"`
	AdmittedTotal   int                                  `json:"admitted_total"`
	RefusedSkipped  int                                  `json:"refused_skipped,omitempty"`
	Units           []dailyFrozenUnit                    `json:"units"`
	Decisions       []triage.Decision                    `json:"decisions"`
	Known           *dailyKnownSnapshot                  `json:"known,omitempty"`
	RecordingByKind map[string]*store.RecordingKindStats `json:"recording_by_kind,omitempty"`
	DroppedRefs     []string                             `json:"dropped_refs,omitempty"`
	RecordingRes    []dailyRecordingResolutionSnapshot   `json:"recording_resolutions,omitempty"`
	DirtyBaseline   store.DirtyRecordingsBaseline        `json:"dirty_baseline,omitempty"`
	Funnel          store.Funnel                         `json:"funnel,omitempty"`
	TriageCounts    map[string]int                       `json:"triage_counts,omitempty"`
	BodyStateSkips  map[string]int                       `json:"body_state_skipped,omitempty"`
	Collector       json.RawMessage                      `json:"collector,omitempty"`
}

// collectorCheckpoint is implemented by source collectors whose pending cursors
// and session metadata must survive a skipped Stage 1 scan.
type collectorCheckpoint interface {
	ExportDailyReadState() ([]byte, error)
	ImportDailyReadState([]byte) error
}

func (c *Curator) exportCollectorCheckpoint() json.RawMessage {
	if c == nil || c.Collect == nil {
		return nil
	}
	cp, ok := c.Collect.(collectorCheckpoint)
	if !ok {
		return nil
	}
	raw, err := cp.ExportDailyReadState()
	if err != nil {
		return nil
	}
	return json.RawMessage(raw)
}

func (c *Curator) importCollectorCheckpoint(raw json.RawMessage) {
	if c == nil || c.Collect == nil || len(raw) == 0 {
		return
	}
	cp, ok := c.Collect.(collectorCheckpoint)
	if !ok {
		return
	}
	if err := cp.ImportDailyReadState(raw); err != nil {
		// The digest can still resume; a source cursor that cannot be restored is
		// safer to reread later than to advance incorrectly. Never log the payload.
		c.logf("daily source-read checkpoint could not be restored")
	}
}

var memguardSample = memguard.Sample

type dailyFrozenUnit struct {
	Unit
	Kind     string `json:"kind"`
	Revision string `json:"revision,omitempty"`
}

func freezeDailyUnit(u Unit) dailyFrozenUnit {
	kind := u.Meta.Kind
	if kind == "" {
		kind = u.Entity
	}
	return dailyFrozenUnit{Unit: u, Kind: kind, Revision: u.CurrRev}
}

func (u dailyFrozenUnit) unfreeze() Unit {
	out := u.Unit
	if out.Meta.Kind == "" {
		out.Meta.Kind = u.Kind
	}
	if out.CurrRev == "" {
		out.CurrRev = u.Revision
	}
	return out
}

type dailyRecordingResolutionSnapshot struct {
	ID         string `json:"id"`
	Reason     string `json:"reason"`
	Cursor     string `json:"cursor,omitempty"`
	ClearDirty bool   `json:"clear_dirty,omitempty"`
}

type dailyKnownSnapshot struct {
	People   map[string]string   `json:"people,omitempty"`
	Projects map[string]string   `json:"projects,omitempty"`
	ByName   map[string][]string `json:"by_name,omitempty"`
	Topics   []string            `json:"topics,omitempty"`
	Weak     bool                `json:"weak,omitempty"`
	K7       bool                `json:"k7,omitempty"`
	K7Group  bool                `json:"k7_group,omitempty"`
	Contacts []string            `json:"contacts,omitempty"`
}

type dailyStage1SnapshotEnvelope struct {
	Version int             `json:"version"`
	SHA256  string          `json:"sha256"`
	Payload json.RawMessage `json:"payload"`
}

func snapshotPath(dir string) string {
	return filepath.Join(dir, dailyStage1SnapshotFile)
}

func (cp *dailyCheckpoint) writeStage1Snapshot(s dailyStage1Snapshot) error {
	if cp == nil || cp.closed {
		return nil
	}
	s.SchemaVersion = dailyStage1SnapshotVersion
	s.Day = cp.day
	body, err := json.Marshal(&s)
	if err != nil {
		return err
	}
	return writeStage1EnvelopeFile(cp.dir, snapshotPath(cp.dir), dailyStage1SnapshotTempPrefix, dailyStage1SnapshotVersion, body)
}

func (cp *dailyCheckpoint) readStage1Snapshot(promptVersion, ruleset string) (*dailyStage1Snapshot, error) {
	if cp == nil {
		return nil, os.ErrNotExist
	}
	payload, err := readStage1EnvelopeFile(cp.dir, snapshotPath(cp.dir), dailyStage1SnapshotVersion)
	if err != nil {
		return nil, err
	}
	var s dailyStage1Snapshot
	if err := json.Unmarshal(payload, &s); err != nil {
		return nil, err
	}
	if s.SchemaVersion != dailyStage1SnapshotVersion || s.Day != cp.day ||
		s.PromptVersion != promptVersion || s.Ruleset != ruleset ||
		len(s.Units) != len(s.Decisions) || s.AdmittedTotal != len(s.Units) {
		return nil, fmt.Errorf("snapshot metadata mismatch")
	}
	for i := range s.Units {
		if s.Units[i].Ref == "" || s.Decisions[i].Chat != s.Units[i].Ref {
			return nil, fmt.Errorf("snapshot unit alignment mismatch")
		}
	}
	return &s, nil
}

func (s *dailyStage1Snapshot) admittedUnits() []Unit {
	if s == nil {
		return nil
	}
	out := make([]Unit, len(s.Units))
	for i := range s.Units {
		out[i] = s.Units[i].unfreeze()
	}
	return out
}

func (cp *dailyCheckpoint) removeStage1Snapshot() {
	if cp == nil {
		return
	}
	if err := verifyCheckpointDirSafe(cp.dir); err != nil {
		cp.logf("daily %s frozen stage-1 snapshot removal skipped: unsafe directory", cp.day)
		return
	}
	if err := os.Remove(snapshotPath(cp.dir)); err != nil && !os.IsNotExist(err) {
		// Do not include the path or the underlying error: both can reveal the
		// installation, and the snapshot's contents must never reach logs.
		cp.logf("daily %s frozen stage-1 snapshot removal failed", cp.day)
	}
}

// dailyRefusedEntry records one unit whose Stage-1 read returned ErrReadRefused so a
// subsequent ErrDailyReadRefusedRetry attempt re-reads only refused units instead of
// re-reading the entire day, while preserving doc-pickup folding and convsrc metadata.
type dailyRefusedEntry struct {
	Entry        wire.KBEntry                  `json:"entry"`
	IsExtraRec   bool                          `json:"is_extra_rec,omitempty"`
	Pickup       bool                          `json:"pickup,omitempty"`
	FP           string                        `json:"fp,omitempty"`
	HadDocObsRec bool                          `json:"had_doc_obs_rec,omitempty"`
	ConvMeta     *convsrc.ConversationSnapshot `json:"conv_meta,omitempty"`
}

// dailyStage1RefusalRetrySnapshot preserves already-read Stage-1 units and metadata
// across scheduled daily read-refusal retries. It is removed as soon as the retry
// succeeds, skips are accepted, Stage 1 completes, or a non-retry failure occurs.
type dailyStage1RefusalRetrySnapshot struct {
	SchemaVersion      int                                `json:"schema_version"`
	Day                string                             `json:"day"`
	PromptVersion      string                             `json:"prompt_version"`
	Ruleset            string                             `json:"ruleset"`
	Forced             bool                               `json:"forced,omitempty"`
	Since              string                             `json:"since"`
	Until              string                             `json:"until"`
	SourceConfigHash   string                             `json:"source_config_hash"`
	Owner              []string                           `json:"owner"`
	Units              []dailyFrozenUnit                  `json:"units"`
	RefusedEntries     []dailyRefusedEntry                `json:"refused_entries"`
	Pickups            int                                `json:"pickups,omitempty"`
	RecordingRes       []dailyRecordingResolutionSnapshot `json:"recording_resolutions,omitempty"`
	DirtyBaseline      store.DirtyRecordingsBaseline      `json:"dirty_baseline,omitempty"`
	Collector          json.RawMessage                    `json:"collector,omitempty"`
	BodyStateSkips     map[string]int                     `json:"body_state_skipped,omitempty"`
	BodyStateSkipByRef map[string]string                  `json:"body_state_skip_by_ref,omitempty"`
}

// stage1RefusalRetryExpectation binds a refusal-retry snapshot to the exact run
// parameters, local day boundaries, and source switches under which it was created.
type stage1RefusalRetryExpectation struct {
	PromptVersion    string
	Ruleset          string
	Forced           bool
	Since            string
	Until            string
	SourceConfigHash string
}

// stage1SourceConfigHash hashes the active source switches (including K11Recordings)
// and agent filter using canonical JSON encoding so delimiter characters cannot collide.
func stage1SourceConfigHash(st *store.State, cfg Config, recordingsOn bool) string {
	type switchKV struct {
		Key   string `json:"k"`
		Value string `json:"v"`
	}
	var switches []switchKV
	if st != nil && len(st.Switches) > 0 {
		keys := make([]string, 0, len(st.Switches))
		for k := range st.Switches {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		switches = make([]switchKV, 0, len(keys))
		for _, k := range keys {
			switches = append(switches, switchKV{Key: k, Value: strings.TrimSpace(st.Switches[k].Value)})
		}
	}
	af := cfg.AgentFilter()
	inc := append([]string(nil), af.Include...)
	sort.Strings(inc)
	exc := append([]string(nil), af.Exclude...)
	sort.Strings(exc)
	raw, _ := json.Marshal(struct {
		RecordingsOn bool       `json:"recordings_on"`
		Switches     []switchKV `json:"switches,omitempty"`
		AgentOff     bool       `json:"agent_off"`
		AgentInclude []string   `json:"agent_include,omitempty"`
		AgentExclude []string   `json:"agent_exclude,omitempty"`
	}{
		RecordingsOn: recordingsOn,
		Switches:     switches,
		AgentOff:     af.Off,
		AgentInclude: inc,
		AgentExclude: exc,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

func refusalRetrySnapshotPath(dir string) string {
	return filepath.Join(dir, dailyStage1RefusalRetryFile)
}

// verifyCheckpointDirSafe checks via Lstat that neither dir nor its checkpoint root
// parent is a symlink or non-directory when present, before any chmod/read/remove.
func verifyCheckpointDirSafe(dir string) error {
	if dir == "" {
		return fmt.Errorf("checkpoint directory is empty")
	}
	parent := filepath.Dir(dir)
	if parent != "" && parent != "." && parent != dir {
		if pi, err := os.Lstat(parent); err == nil {
			if !pi.IsDir() {
				return fmt.Errorf("checkpoint root is not a real directory")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if di, err := os.Lstat(dir); err == nil {
		if !di.IsDir() {
			return fmt.Errorf("checkpoint directory is not a real directory")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func ensureRealPrivateDir(dir string) error {
	if err := verifyCheckpointDirSafe(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := verifyCheckpointDirSafe(dir); err != nil {
		return err
	}
	di, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !di.IsDir() {
		return fmt.Errorf("checkpoint directory is not a real directory")
	}
	if di.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("checkpoint directory permissions cannot be tightened")
		}
	}
	return nil
}

func checkSingleLinkRegular(fi os.FileInfo) error {
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("not a regular snapshot file")
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Nlink != 1 {
		return fmt.Errorf("snapshot file must have a single link")
	}
	return nil
}

func writeStage1EnvelopeFile(dir, path, tempPrefix string, version int, payload []byte) error {
	sum := sha256.Sum256(payload)
	env, err := json.Marshal(dailyStage1SnapshotEnvelope{
		Version: version,
		SHA256:  hex.EncodeToString(sum[:]),
		Payload: payload,
	})
	if err != nil {
		return err
	}
	if int64(len(env)) > maxDailyStage1SnapshotBytes {
		return errStage1SnapshotTooLarge
	}
	if err := ensureRealPrivateDir(dir); err != nil {
		return err
	}
	if existing, err := os.Lstat(path); err == nil {
		if err := checkSingleLinkRegular(existing); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tmp, err := os.CreateTemp(dir, tempPrefix+"*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	gz := gzip.NewWriter(tmp)
	if _, err := gz.Write(env); err != nil {
		_ = gz.Close()
		_ = tmp.Close()
		return err
	}
	if err := gz.Close(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	tmpInfo, err := os.Lstat(tmpName)
	if err != nil {
		return err
	}
	if err := checkSingleLinkRegular(tmpInfo); err != nil {
		return err
	}
	if tmpInfo.Mode().Perm() != 0o600 {
		if err := os.Chmod(tmpName, 0o600); err != nil {
			return err
		}
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	finalInfo, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if err := checkSingleLinkRegular(finalInfo); err != nil {
		return err
	}
	if finalInfo.Mode().Perm() != 0o600 {
		if err := os.Chmod(path, 0o600); err != nil {
			return err
		}
	}
	return syncDir(dir)
}

func readStage1EnvelopeFile(dir, path string, version int) ([]byte, error) {
	if err := verifyCheckpointDirSafe(dir); err != nil {
		return nil, err
	}
	di, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !di.IsDir() {
		return nil, fmt.Errorf("checkpoint directory is not a real directory")
	}
	if di.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return nil, fmt.Errorf("checkpoint directory permissions cannot be tightened")
		}
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if err := checkSingleLinkRegular(fi); err != nil {
		return nil, err
	}
	if fi.Mode().Perm() != 0o600 {
		if err := os.Chmod(path, 0o600); err != nil {
			return nil, fmt.Errorf("snapshot permissions cannot be tightened")
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	openedInfo, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if err := checkSingleLinkRegular(openedInfo); err != nil {
		return nil, err
	}
	if openedInfo.Mode().Perm() != 0o600 || !os.SameFile(fi, openedInfo) {
		return nil, fmt.Errorf("snapshot changed while it was being opened")
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	raw, err := io.ReadAll(io.LimitReader(gz, maxDailyStage1SnapshotBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxDailyStage1SnapshotBytes {
		return nil, errStage1SnapshotTooLarge
	}
	var env dailyStage1SnapshotEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	if env.Version != version {
		return nil, fmt.Errorf("snapshot version mismatch")
	}
	sum := sha256.Sum256(env.Payload)
	if !strings.EqualFold(env.SHA256, hex.EncodeToString(sum[:])) {
		return nil, fmt.Errorf("snapshot checksum mismatch")
	}
	return env.Payload, nil
}

func (cp *dailyCheckpoint) writeStage1RefusalRetrySnapshot(s dailyStage1RefusalRetrySnapshot) error {
	if cp == nil || cp.closed {
		return nil
	}
	s.SchemaVersion = dailyStage1RefusalRetryVersion
	s.Day = cp.day
	body, err := json.Marshal(&s)
	if err != nil {
		return err
	}
	return writeStage1EnvelopeFile(cp.dir, refusalRetrySnapshotPath(cp.dir), dailyStage1RefusalRetryTempPrefix, dailyStage1RefusalRetryVersion, body)
}

func (cp *dailyCheckpoint) readStage1RefusalRetrySnapshot(exp stage1RefusalRetryExpectation) (*dailyStage1RefusalRetrySnapshot, error) {
	if cp == nil {
		return nil, os.ErrNotExist
	}
	payload, err := readStage1EnvelopeFile(cp.dir, refusalRetrySnapshotPath(cp.dir), dailyStage1RefusalRetryVersion)
	if err != nil {
		return nil, err
	}
	var s dailyStage1RefusalRetrySnapshot
	if err := json.Unmarshal(payload, &s); err != nil {
		return nil, err
	}
	if s.SchemaVersion != dailyStage1RefusalRetryVersion || s.Day != cp.day ||
		s.PromptVersion != exp.PromptVersion || s.Ruleset != exp.Ruleset ||
		s.Forced != exp.Forced || s.Since != exp.Since || s.Until != exp.Until ||
		s.SourceConfigHash == "" || s.SourceConfigHash != exp.SourceConfigHash ||
		len(s.RefusedEntries) == 0 {
		return nil, fmt.Errorf("refusal retry snapshot metadata mismatch")
	}
	for i := range s.Units {
		if s.Units[i].Ref == "" {
			return nil, fmt.Errorf("refusal retry snapshot unit missing ref")
		}
	}
	for i := range s.RefusedEntries {
		e := s.RefusedEntries[i].Entry
		if strings.TrimSpace(e.Kind) == "" || strings.TrimSpace(e.ID) == "" {
			return nil, fmt.Errorf("refusal retry snapshot refused entry missing kind or id")
		}
		if cm := s.RefusedEntries[i].ConvMeta; cm != nil && e.Kind == "chats" && strings.HasPrefix(e.ID, convsrc.Prefix) {
			if convsrc.Prefix+strings.TrimSpace(cm.ID) != e.ID {
				return nil, fmt.Errorf("refusal retry snapshot conv meta id mismatch")
			}
		}
	}
	return &s, nil
}

// mergeDailyUnitsByRef merges preserved and newly recovered units keyed by Ref
// (newer recovered units overwrite stale ones for the same Ref) and returns them
// sorted stably by Ref.
func mergeDailyUnitsByRef(preserved, recovered []Unit) []Unit {
	byRef := make(map[string]Unit, len(preserved)+len(recovered))
	for _, u := range preserved {
		if u.Ref == "" {
			continue
		}
		byRef[u.Ref] = u
	}
	for _, u := range recovered {
		if u.Ref == "" {
			continue
		}
		byRef[u.Ref] = u
	}
	out := make([]Unit, 0, len(byRef))
	for _, u := range byRef {
		out = append(out, u)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Ref < out[j].Ref })
	return out
}

// dedupeRefusedEntries deduplicates refused entries by kind/id and drops any entry
// whose Ref is already present in succeeded (success-wins).
func dedupeRefusedEntries(entries []dailyRefusedEntry, succeeded []Unit) []dailyRefusedEntry {
	if len(entries) == 0 {
		return nil
	}
	okRefs := make(map[string]bool, len(succeeded))
	for _, u := range succeeded {
		if u.Ref != "" {
			okRefs[u.Ref] = true
		}
	}
	seen := make(map[string]bool, len(entries))
	out := make([]dailyRefusedEntry, 0, len(entries))
	for _, item := range entries {
		ref := item.Entry.Kind + "/" + item.Entry.ID
		if ref == "/" || okRefs[ref] || seen[ref] {
			continue
		}
		seen[ref] = true
		out = append(out, item)
	}
	return out
}

// dedupeRecordingResolutions deduplicates recording resolutions by id (latest wins).
func dedupeRecordingResolutions(in []recordingDirtyResolution) []recordingDirtyResolution {
	if len(in) <= 1 {
		return in
	}
	lastIdx := make(map[string]int, len(in))
	for i, r := range in {
		if id := strings.TrimSpace(r.id); id != "" {
			lastIdx[id] = i
		}
	}
	out := make([]recordingDirtyResolution, 0, len(lastIdx))
	for i, r := range in {
		if id := strings.TrimSpace(r.id); id != "" && lastIdx[id] == i {
			out = append(out, r)
		}
	}
	return out
}

func filterRecordingResolutionsForgotten(in []recordingDirtyResolution, forgotten map[string]uint64) []recordingDirtyResolution {
	if len(in) == 0 || len(forgotten) == 0 {
		return in
	}
	out := make([]recordingDirtyResolution, 0, len(in))
	for _, r := range in {
		if frozenUnitForgotten("recordings/"+strings.TrimSpace(r.id), entry.SrcRecording, forgotten) {
			continue
		}
		out = append(out, r)
	}
	return out
}

func cloneIntMap(in map[string]int) map[string]int {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]int, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (s *dailyStage1RefusalRetrySnapshot) units() []Unit {
	if s == nil {
		return nil
	}
	out := make([]Unit, len(s.Units))
	for i := range s.Units {
		out[i] = s.Units[i].unfreeze()
	}
	return out
}

func (cp *dailyCheckpoint) removeStage1RefusalRetrySnapshot() {
	if cp == nil {
		return
	}
	if err := verifyCheckpointDirSafe(cp.dir); err != nil {
		cp.logf("daily %s stage-1 refusal-retry snapshot removal skipped: unsafe directory", cp.day)
		return
	}
	if err := os.Remove(refusalRetrySnapshotPath(cp.dir)); err != nil && !os.IsNotExist(err) {
		cp.logf("daily %s stage-1 refusal-retry snapshot removal failed", cp.day)
	}
}

// filterUnitsForCurrentPrivacy applies current BlockChats, BlockSenders, and Private
// filters to preserved Stage-1 units before retry, snapshot re-save, or verifyRelays
// (matching recheckFrozenDailyAdmission without requiring triage decisions).
func filterUnitsForCurrentPrivacy(units []Unit, cfg triage.Config) []Unit {
	if len(units) == 0 {
		return units
	}
	kept := make([]Unit, 0, len(units))
	for _, u := range units {
		if triage.BlockedChat(cfg.BlockChats, u.Meta.ID, u.Meta.Name) {
			continue
		}
		lines := make([]norm.Line, 0, len(u.Lines))
		for _, l := range u.Lines {
			if triage.BlockedSender(l.Speaker, cfg.BlockSenders) {
				continue
			}
			if triage.PrivateLine(l.Body, cfg.Private) {
				continue
			}
			lines = append(lines, l)
		}
		if len(lines) == 0 {
			continue
		}
		u.Lines = lines
		pruneUnitLineMaps(&u)
		kept = append(kept, u)
	}
	return kept
}

func entryBlockedByChat(e wire.KBEntry, convMeta *convsrc.ConversationSnapshot, cfg triage.Config) bool {
	if triage.BlockedChat(cfg.BlockChats, e.ID, e.Name) {
		return true
	}
	if convMeta != nil {
		if triage.BlockedChat(cfg.BlockChats, convMeta.ID, convMeta.Title) {
			return true
		}
	}
	return false
}

func bodySkipCountsFromRefs(byRef map[string]string) map[string]int {
	if len(byRef) == 0 {
		return nil
	}
	counts := make(map[string]int, len(byRef))
	for _, st := range byRef {
		if st = strings.TrimSpace(st); st != "" {
			counts[st]++
		}
	}
	if len(counts) == 0 {
		return nil
	}
	return counts
}

func snapshotKnownFrom(k *known) *dailyKnownSnapshot {
	if k == nil {
		return nil
	}
	out := &dailyKnownSnapshot{
		People:   cloneStringMap(k.people),
		Projects: cloneStringMap(k.projects),
		ByName:   make(map[string][]string, len(k.byName)),
		Topics:   append([]string(nil), k.topics...),
		Weak:     k.weak,
		K7:       k.k7,
		K7Group:  k.k7group,
		Contacts: append([]string(nil), k.contacts...),
	}
	for name, refs := range k.byName {
		out.ByName[name] = append([]string(nil), refs...)
	}
	return out
}

func (s *dailyKnownSnapshot) restore() *known {
	k := &known{
		people:   map[string]string{},
		projects: map[string]string{},
		byName:   map[string][]string{},
	}
	if s == nil {
		return k
	}
	k.people = cloneStringMap(s.People)
	k.projects = cloneStringMap(s.Projects)
	for name, refs := range s.ByName {
		k.byName[name] = append([]string(nil), refs...)
	}
	k.topics = append([]string(nil), s.Topics...)
	k.weak = s.Weak
	k.k7 = s.K7
	k.k7group = s.K7Group
	k.contacts = append([]string(nil), s.Contacts...)
	return k
}

func droppedTriageRefs(decisions []triage.Decision) []string {
	var refs []string
	for _, d := range decisions {
		if d.Action == triage.Drop && d.Chat != "" {
			refs = append(refs, d.Chat)
		}
	}
	sort.Strings(refs)
	return refs
}

func droppedDecisionRefs(refs []string) []triage.Decision {
	out := make([]triage.Decision, 0, len(refs))
	for _, ref := range refs {
		out = append(out, triage.Decision{Chat: ref, Action: triage.Drop})
	}
	return out
}

func snapshotTriageCounts(counts map[string]int) map[string]int {
	out := map[string]int{}
	for k, v := range counts {
		if strings.HasPrefix(k, "triage_") || strings.HasPrefix(k, "recording_scanned:") ||
			strings.HasPrefix(k, "recording_admitted:") || k == "focus_first" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func snapshotRecordingResolutions(in []recordingDirtyResolution) []dailyRecordingResolutionSnapshot {
	if len(in) == 0 {
		return nil
	}
	out := make([]dailyRecordingResolutionSnapshot, len(in))
	for i, r := range in {
		out[i] = dailyRecordingResolutionSnapshot{ID: r.id, Reason: r.reason, Cursor: r.cursor, ClearDirty: r.clearDirty}
	}
	return out
}

func restoreRecordingResolutions(in []dailyRecordingResolutionSnapshot) []recordingDirtyResolution {
	if len(in) == 0 {
		return nil
	}
	out := make([]recordingDirtyResolution, len(in))
	for i, r := range in {
		out[i] = recordingDirtyResolution{id: r.ID, reason: r.Reason, cursor: r.Cursor, clearDirty: r.ClearDirty}
	}
	return out
}

// dailyResumeRecheck counts what the current deletion and privacy settings
// removed from a frozen admitted set. Counts never include refs, names or text.
type dailyResumeRecheck struct {
	ForgottenUnits int
	BlockedChats   int
	BlockedSenders int
	PrivateLines   int
	EmptyUnits     int
}

// recheckFrozenDailyAdmission applies the user's current deletion, block and
// privacy settings to every frozen unit before any of them can reach Stage 2.
// The caller holds the store lock. The returned decisions stay aligned with the
// returned units and preserve the original ordering.
func (c *Curator) recheckFrozenDailyAdmission(day string, units []Unit, decisions []triage.Decision, cfg triage.Config) ([]Unit, []triage.Decision, dailyResumeRecheck) {
	var rep dailyResumeRecheck
	// effectiveForgottenSourcesLocked takes forgetMu itself; reading the
	// in-memory epoch map directly here would race a concurrent forget batch.
	forgotten := c.effectiveForgottenSourcesLocked()
	keptUnits := make([]Unit, 0, len(units))
	keptDecisions := make([]triage.Decision, 0, len(decisions))
	var droppedRefs []string
	for i := range units {
		u := units[i]
		d := decisions[i]
		if frozenUnitForgotten(u.Ref, u.Meta.Source, forgotten) {
			rep.ForgottenUnits++
			droppedRefs = append(droppedRefs, u.Ref)
			continue
		}
		if triage.BlockedChat(cfg.BlockChats, u.Meta.ID, u.Meta.Name) {
			rep.BlockedChats++
			droppedRefs = append(droppedRefs, u.Ref)
			continue
		}
		lines := make([]norm.Line, 0, len(u.Lines))
		for _, l := range u.Lines {
			if triage.BlockedSender(l.Speaker, cfg.BlockSenders) {
				rep.BlockedSenders++
				continue
			}
			if triage.PrivateLine(l.Body, cfg.Private) {
				rep.PrivateLines++
				continue
			}
			lines = append(lines, l)
		}
		u.Lines = lines
		if len(lines) == 0 {
			rep.EmptyUnits++
			droppedRefs = append(droppedRefs, u.Ref)
			continue
		}
		if len(d.Shown) > 0 {
			shown := make(map[int]bool, len(d.Shown))
			for _, l := range lines {
				if d.Shown[l.N] {
					shown[l.N] = true
				}
			}
			if len(shown) == 0 {
				rep.EmptyUnits++
				droppedRefs = append(droppedRefs, u.Ref)
				continue
			}
			d.Shown = shown
		}
		pruneUnitLineMaps(&u)
		d.Tokens = frozenDecisionTokens(u.Lines, d.Shown)
		keptUnits = append(keptUnits, u)
		keptDecisions = append(keptDecisions, d)
	}
	if len(droppedRefs) > 0 && c != nil && c.St != nil && c.St.S != nil {
		// A unit removed by a current block or deletion must not remain on the
		// day's coverage list when this transaction commits.
		if c.St.S.Admitted == nil {
			c.St.S.Admitted = map[string][]string{}
		}
		c.St.S.Admitted[day] = slicesDeleteStrings(c.St.S.Admitted[day], droppedRefs)
	}
	return keptUnits, keptDecisions, rep
}

func frozenUnitForgotten(ref, source string, forgotten map[string]uint64) bool {
	if len(forgotten) == 0 || ref == "" {
		return false
	}
	_, id, _ := strings.Cut(ref, "/")
	for src := range forgotten {
		src = strings.TrimSpace(src)
		if src == "" {
			continue
		}
		if src == ref || src == id || strings.EqualFold(source, src) || strings.HasPrefix(id, src+"-") {
			return true
		}
	}
	return false
}

func pruneUnitLineMaps(u *Unit) {
	if u == nil {
		return
	}
	keep := make(map[int]bool, len(u.Lines))
	for _, l := range u.Lines {
		keep[l.N] = true
	}
	for n := range u.Who {
		if !keep[n] {
			delete(u.Who, n)
		}
	}
	for n := range u.WhoWhy {
		if !keep[n] {
			delete(u.WhoWhy, n)
		}
	}
	for n := range u.WhoAuthority {
		if !keep[n] {
			delete(u.WhoAuthority, n)
		}
	}
	for n := range u.WhoReportedBy {
		if !keep[n] {
			delete(u.WhoReportedBy, n)
		}
	}
}

func frozenDecisionTokens(lines []norm.Line, shown map[int]bool) int {
	if len(shown) == 0 {
		return 0
	}
	total := 0
	for _, l := range lines {
		if shown[l.N] {
			total += norm.Tokens(l.Speaker + ": " + l.Body)
			total += 4
		}
	}
	return total
}

func slicesDeleteStrings(in, dropped []string) []string {
	if len(in) == 0 || len(dropped) == 0 {
		return in
	}
	out := in[:0:0]
	for _, s := range in {
		if !containsString(dropped, s) {
			out = append(out, s)
		}
	}
	return out
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func (c *Curator) logPostStageMemory(day, stage string) {
	if c == nil {
		return
	}
	s := memguardSample()
	c.logf("daily %s post-%s mem: vm_rss_mib=%d vm_hwm_mib=%d live_heap_mib=%d heap_inuse_mib=%d gomemlimit_mib=%d gogc=%d",
		day, stage, s.VmRSSBytes/miB, s.VmHWMBytes/miB, s.HeapAllocBytes/miB, s.HeapInuseBytes/miB, s.LimitBytes/miB, s.GOGC)
}

const miB = 1 << 20

// readerContainsAny reports whether any needle occurs in r. It keeps only the
// small overlap needed to match across read boundaries.
func readerContainsAny(r io.Reader, needles [][]byte, maxBytes int64) (bool, error) {
	maxNeedle := 0
	for _, n := range needles {
		if len(n) > maxNeedle {
			maxNeedle = len(n)
		}
	}
	if maxNeedle == 0 {
		return false, nil
	}
	carry := make([]byte, 0, maxNeedle-1)
	buf := make([]byte, 32*1024)
	var total int64
	for {
		n, err := r.Read(buf)
		if n > 0 {
			total += int64(n)
			if maxBytes > 0 && total > maxBytes {
				return false, fmt.Errorf("snapshot scan exceeds the byte limit")
			}
			chunk := make([]byte, 0, len(carry)+n)
			chunk = append(chunk, carry...)
			chunk = append(chunk, buf[:n]...)
			for _, needle := range needles {
				if len(needle) > 0 && bytes.Contains(chunk, needle) {
					return true, nil
				}
			}
			if keep := maxNeedle - 1; len(chunk) > keep {
				carry = append(carry[:0], chunk[len(chunk)-keep:]...)
			} else {
				carry = append(carry[:0], chunk...)
			}
		}
		if err == io.EOF {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
}
