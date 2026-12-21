package node

import (
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	agytext "github.com/nwverse/persona/server/internal/agentexec/agy/agyfulltext"
	"github.com/nwverse/persona/server/internal/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/agentexec/agy/filelinks"
	"github.com/nwverse/persona/server/internal/agentexec/agy/promptnotice"
	agytranscript "github.com/nwverse/persona/server/internal/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/proto"
)

// Antigravity transcript reading. The incremental export/append engine,
// checkpoint codec and file-identity rules live in agentexec/agy/transcript
// (export.go); this file keeps the Node-owned striped read lock, snapshot LRU,
// revision cache and the screen-error/language projection orchestration, plus
// the same names the root call sites and white-box tests use.

const (
	agySnapshotsKept        = agytranscript.SnapshotsKept
	agySnapshotBudget       = agytranscript.SnapshotBudget
	agyAppendVerifyInterval = agytranscript.AppendVerifyInterval
)

var errAgyExportChanged = agytranscript.ErrExportChanged

// The AGY transcript read model lives in the execution-domain package. These
// aliases keep the node kernel and its tests on the same names while the
// substantive parse/project/summarize logic is owned by agentexec/agy/transcript.
type (
	agyStep            = agytranscript.AgyStep
	agyToolCall        = agytranscript.AgyToolCall
	agyStepMemo        = agytranscript.AgyStepMemo
	agyTranscriptUsage = agytranscript.AgyTranscriptUsage
	agyHistory         = agytranscript.AgyHistory
	agyRevision        = agytranscript.AgyRevision
	agyTurnEvidence    = agytranscript.AgyTurnEvidence
	agyMedia           = agytranscript.AgyMedia
	agyPreview         = agytranscript.AgyPreview

	agyParsed       = agytranscript.Parsed
	agyPaneFiles    = agytranscript.PaneFiles
	agyPaneSnapshot = agyPaneSnapshotState
)

// agyPaneSnapshotState is the node-owned LRU record: it keeps the parsed export
// evidence and the projected history together.
type agyPaneSnapshotState struct {
	files   *agyPaneFiles
	primary *agyParsed
	full    *agyParsed
	history agyHistory
	weight  int64
}

func sameAgyExport(a, b os.FileInfo) bool { return agytranscript.SameExport(a, b) }

// agyNewPaneFiles builds a primary-only stat set for root white-box tests.
func agyNewPaneFiles(source string, info os.FileInfo, screen int) *agyPaneFiles {
	return agytranscript.NewPaneFiles(source, info, nil, nil, nil, nil, nil, screen)
}

func agyExportReusable(info os.FileInfo, now time.Time) bool {
	return agytranscript.ExportReusable(info, now)
}

func agyStepsHistory(conversation string) agyHistory {
	return *newAgyHistory().SetToken("agy-pane:" + conversation + ":steps:context-resources-v3:lazy-media:checkpoints:wakes:file-links:full-text:tool-headers:projection-v2")
}

// agyReadLock returns the striped per-conversation lock for transcript reads.
func (n *Node) agyReadLock(conversation string) *sync.Mutex {
	h := fnv.New32a()
	_, _ = h.Write([]byte(conversation))
	return &n.agyReadLocks[h.Sum32()%uint32(len(n.agyReadLocks))]
}

// agyOwnSteps copies a fold's steps for the caller to keep and change.
func agyOwnSteps(steps []agyStep) []agyStep { return agytranscript.OwnSteps(steps) }

// Share the unadorned projection across the pane, watch and local RPC fallback.
// Echo tags, tool views and external tool output are applied per call.
func (n *Node) agyRead(root *os.Root, key, conversation string, previous *agyPaneFiles) (agyHistory, *agyPaneFiles, error) {
	mu := n.agyReadLock(conversation)
	mu.Lock()
	defer mu.Unlock()
	h, files, err := n.agyReadSnapshot(root, key, conversation, previous, true)
	if errors.Is(err, errAgyExportChanged) {
		return n.agyReadSnapshot(root, key, conversation, previous, false)
	}
	return h, files, err
}

func (n *Node) agyReadSnapshot(root *os.Root, key, conversation string, previous *agyPaneFiles, allowAppend bool) (agyHistory, *agyPaneFiles, error) {
	empty := agyStepsHistory(conversation)
	source := agyTranscriptPath
	info, err := root.Stat(source)
	fullFile, fullErr := root.Lstat(agyFullTranscriptPath)
	if errors.Is(err, os.ErrNotExist) {
		source = agyFullTranscriptPath
		info, err = fullFile, fullErr
		fullFile = nil
		empty.SetToken(empty.Token() + ":full-export")
	}
	if err != nil {
		n.agyForgetSnapshot(key)
		return empty, nil, err
	}
	if !info.Mode().IsRegular() {
		n.agyForgetSnapshot(key)
		return empty, nil, fmt.Errorf("%s is not a regular file", filepath.Base(source))
	}
	receiptsFile, _ := root.Lstat(agyWakeReceipts)
	if receiptsFile != nil && !receiptsFile.Mode().IsRegular() {
		receiptsFile = nil
	}
	noticesFile, steeredFile, retriesFile := promptnotice.Stat(root), agyinput.StatSteered(root), agyinput.StatRetries(root)
	if fullFile != nil && !fullFile.Mode().IsRegular() {
		fullFile = nil
	}
	screenErrs, screenVersion := n.agyScreenErrorSteps(conversation)
	files := agytranscript.NewPaneFiles(source, info, fullFile, receiptsFile, noticesFile, steeredFile, retriesFile, screenVersion)
	now := time.Now()
	if previous.Reusable(files, now) {
		return *newAgyHistory(), previous, nil
	}

	revisionKey := key
	if source == agyFullTranscriptPath {
		revisionKey = filepath.Join(key, source)
	}
	n.mu.Lock()
	var cached *agyPaneSnapshot
	if n.agySnapshots != nil {
		cached, _ = n.agySnapshots.get(key)
	}
	if n.agyRevisions == nil {
		n.agyRevisions = newLRU[string, agyRevision](256)
	}
	old, hasOld := n.agyRevisions.get(revisionKey)
	n.mu.Unlock()

	var lastPrimary, lastFull *agyParsed
	if cached != nil && cached.files.Source() == source {
		if cached.files.Reusable(files, now) {
			return cached.history, cached.files, nil
		}
		lastPrimary, lastFull = cached.primary, cached.full
	} else if cached != nil {
		n.agyForgetSnapshot(key)
	}
	if lastPrimary == nil && lastFull == nil {
		if p, f, cpRev := agyLoadCheckpoint(root, key, source, conversation, info, fullFile, now); p != nil {
			lastPrimary, lastFull = p, f
			if cpRev != nil {
				old, hasOld = *cpRev, true
			}
		}
	}
	primary, prefixChanged, primaryUnchanged, err := agytranscript.ReadExport(root, source, info, conversation, lastPrimary, old, now, allowAppend)
	if err != nil {
		return empty, nil, err
	}
	var full *agyParsed
	var fullChecked, fullUnchanged bool
	if cached != nil && cached.files.Source() == source && primaryUnchanged && cached.files.ScreenVersion() == screenVersion &&
		sameAgyExport(cached.files.Primary(), files.Primary()) && sameAgyExport(cached.files.Full(), files.Full()) &&
		cached.files.SameSettledSidecars(files, now) {
		switch {
		case fullFile == nil && cached.full == nil:
			fullChecked, fullUnchanged = true, true
		case fullFile != nil && cached.full == nil && !slices.ContainsFunc(primary.Fold().Steps(), agyNeedsFullText):
			fullChecked, fullUnchanged = true, true
		case fullFile != nil && cached.full != nil:
			var fullErr error
			full, _, fullUnchanged, fullErr = agytranscript.ReadExport(root, agyFullTranscriptPath, fullFile, conversation, lastFull, *newAgyRevision(), now, allowAppend)
			if fullErr == nil {
				fullChecked = true
			} else {
				full = nil
			}
		}
		if fullChecked && fullUnchanged {
			files.SetUnverifiedAppend(primary.UnverifiedAppend() || (full != nil && full.UnverifiedAppend()))
			n.mu.Lock()
			n.agyRememberSnapshot(key, files, primary, full, cached.history)
			n.mu.Unlock()
			return cached.history, files, nil
		}
	}
	steps := agyOwnSteps(primary.Fold().Steps())
	if !slices.ContainsFunc(steps, func(step agyStep) bool { return step.Type() != "" }) && primary.HasData() {
		n.agyForgetSnapshot(key)
		return empty, nil, errors.New("unrecognized Antigravity transcript format")
	}
	rev := primary.Fold().Revision(primary.Length(), primary.DigestSum())
	if fullFile != nil && slices.ContainsFunc(steps, agyNeedsFullText) {
		if !fullChecked {
			full, _, _, err = agytranscript.ReadExport(root, agyFullTranscriptPath, fullFile, conversation, lastFull, *newAgyRevision(), now, allowAppend)
		}
		if err != nil {
			files.SetFull(nil) // Retry the optional source on the next poll.
		} else if full != nil && restoreAgyFullText(steps, full.Fold().Steps(), rev.Steps()) {
			rev.SetFull(fullFile)
		}
	}
	files.SetUnverifiedAppend(primary.UnverifiedAppend() || (full != nil && full.UnverifiedAppend()))
	// errors Antigravity showed only on its screen, at the indexes its export skipped (agyscreenerror.go)
	steps = agytranscript.WithPromptNotices(root, agytranscript.WithScreenErrors(agytranscript.PrepareInputs(steps, agyinput.ReadSteered(root), agyinput.ReadRetries(root)), screenErrs))

	if hasOld && old.Branch() == rev.Branch() {
		rev.SetRewrite(old.Rewrite())
		fullChanged := !sameAgyExport(old.Full(), rev.Full()) || (rev.Full() != nil && full != lastFull)
		if (prefixChanged || fullChanged) && agyStepsRewritten(old.Steps(), rev.Steps()) {
			rev.SetRewrite(agyDigest(fmt.Sprintf("%s:%x", old.Rewrite(), rev.Hash())))
		}
	}
	receipts, stableReceipts := transcriptindex.ReadWakeReceipts(root, agyWakeReceipts, receiptsFile, sameAgyExport)
	if !stableReceipts {
		files.SetReceipts(nil)
	}
	h := mapAgySteps(steps, info.ModTime(), receipts)
	markTextLang(h.Items())
	h.SetToken(transcriptindex.BuildAgyHistoryToken(empty.Token(), rev.Branch(), rev.Native(), rev.Rewrite(), h.ObservedWakeRevision()))

	n.mu.Lock()
	n.agyRevisions.put(revisionKey, rev)
	n.agyRememberSnapshot(key, files, primary, full, h)
	n.mu.Unlock()
	agySaveCheckpoint(root, key, source, conversation, info, primary, files.Full(), full, rev)
	return h, files, nil
}

// The LRU belongs to the node. A watch retains only file evidence, never a
// projection. Charge export bytes and a per-row allowance for decoded objects.
func (n *Node) agyRememberSnapshot(key string, files *agyPaneFiles, primary, full *agyParsed, h agyHistory) {
	if n.agySnapshots == nil {
		n.agySnapshots = newLRU[string, *agyPaneSnapshot](agySnapshotsKept)
	}
	if old, ok := n.agySnapshots.get(key); ok {
		n.agySnapshotBytes -= old.weight
		n.agySnapshots.delete(key)
	}
	var fullSize int64
	var fullStepsCap int
	if full != nil {
		fullSize, fullStepsCap = full.File().Size(), cap(full.Fold().Steps())
	}
	weight := transcriptindex.AgySnapshotWeight(primary.File().Size(), cap(primary.Fold().Steps()), cap(h.Items()), fullSize, fullStepsCap, full != nil)
	if weight > agySnapshotBudget {
		return
	}
	for n.agySnapshots.len() == agySnapshotsKept || n.agySnapshotBytes+weight > agySnapshotBudget {
		old := n.agySnapshots.removeOldest()
		n.agySnapshotBytes -= old.weight
	}
	n.agySnapshotBytes += weight
	n.agySnapshots.put(key, &agyPaneSnapshot{files: files, primary: primary, full: full, history: h, weight: weight})
}

func (n *Node) agyForgetSnapshot(key string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.agySnapshots != nil {
		if old, ok := n.agySnapshots.get(key); ok {
			n.agySnapshotBytes -= old.weight
			n.agySnapshots.delete(key)
		}
	}
}

// The checkpoint store is the node's process-wide transcript-index cache. The
// leaf owns the codec and validation; the node owns the directory and Store.
func agyCkptStore() agytranscript.CheckpointStore {
	dir, err := localpath.PrivateCacheDir("transcript-index")
	if err != nil {
		return nil
	}
	store, err := transcriptindex.Default(filepath.Join(dir, "antigravity"))
	if err != nil {
		return nil
	}
	return store
}

func agyLoadCheckpoint(root *os.Root, key, source, conversation string, info, fullFile os.FileInfo, now time.Time) (*agyParsed, *agyParsed, *agyRevision) {
	return agytranscript.LoadCheckpoint(agyCkptStore(), root, key, source, conversation, info, fullFile, now)
}

func agySaveCheckpoint(root *os.Root, key, source, conversation string, info os.FileInfo, primary *agyParsed, fullFile os.FileInfo, full *agyParsed, rev agyRevision) {
	agytranscript.SaveCheckpoint(agyCkptStore(), root, key, source, conversation, info, primary, fullFile, full, rev)
}

func withAgyPromptNotices(root *os.Root, steps []agyStep) []agyStep {
	return agytranscript.WithPromptNotices(root, steps)
}

// Wire-path constants shared by the node's AGY readers.
const (
	agyTranscriptPath     = agytranscript.TranscriptPath
	agyFullTranscriptPath = agytranscript.FullTranscriptPath
	agyWakeReceipts       = agytranscript.WakeReceipts
)

func parseAgySteps(raw []byte, conversation string) ([]agyStep, agyRevision) {
	return agytranscript.ParseSteps(raw, conversation)
}

func parseAgyStepsMeta(raw []byte, conversation string) []agyStep {
	return agytranscript.ParseStepsMeta(raw, conversation)
}

func agyDigest(s string) string { return agytranscript.Digest(s) }

func agyStepsRewritten(oldSteps, newSteps []agyStepMemo) bool {
	return agytranscript.StepsRewritten(oldSteps, newSteps)
}

func agyBrain(dir, id string) (*os.Root, error) { return agytranscript.Brain(dir, id) }

func agyReadFile(brain *os.Root, path string) ([]byte, error) {
	return agytranscript.ReadFile(brain, path)
}

func mapAgySteps(steps []agyStep, fallback time.Time, receipts map[string]bool) agyHistory {
	return agytranscript.MapHistory(steps, fallback, receipts)
}

func agyPrepareInputs(steps []agyStep, steered *agyinput.Steered, retrySets ...*agyinput.Retries) []agyStep {
	return agytranscript.PrepareInputs(steps, steered, retrySets...)
}

func isAgyCompactCommand(text string) bool { return agytext.IsCompactCommand(text) }
func agyUserText(text string) string       { return compat.CleanAgyUserText(text) }
func agyToolOutput(text string) string     { return agytext.ToolOutput(text) }
func agyAttachedImagePaths(text string) map[string]bool {
	return agytext.AttachedImagePaths(text)
}
func agyImagePath(ref string) string { return agytext.ImagePath(ref) }
func trimAgySpace(s string) string   { return agytext.TrimJSSpace(s) }

func containsFileScheme(s string) bool { return filelinks.ContainsFileScheme(s) }

func nextAgyPreviews(previous map[string]agyPreview, rows []proto.Session) map[string]agyPreview {
	return agytranscript.NextPreviews(previous, rows)
}
