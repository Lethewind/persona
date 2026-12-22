package transcript

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/agyfulltext"
	"github.com/nwverse/persona/server/internal/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/agentexec/agy/agyplan"
	"github.com/nwverse/persona/server/internal/agentexec/agy/filelinks"
	"github.com/nwverse/persona/server/internal/agentexec/agy/promptnotice"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

type AgyStepUsage struct {
	inputTokens              int64
	outputTokens             int64
	cacheReadTokens          int64
	cacheReadInputTokens     int64
	cacheWriteTokens         int64
	cacheCreationInputTokens int64
	cacheWrite1hTokens       int64
	contextWindow            int
	modelContextWindow       int
}

type AgyToolCall struct {
	name string
	args json.RawMessage
}

type AgyStepTurnError struct {
	turnError          string
	turnErrorKind      string
	turnErrorCode      string
	turnErrorResetsAt  string
	turnErrorAfterWork bool
	turnErrorResumes   bool
}

type AgyStep struct {
	index                    *int
	typ                      string
	source                   string
	steered                  bool
	status                   string
	createdAt                string
	updatedAt                string
	content                  string
	clientMsgID              string
	thinking                 string
	error                    string
	turnError                *AgyStepTurnError
	promptNotice             *promptnotice.Notice
	model                    string
	inputTokens              int64
	outputTokens             int64
	cacheReadTokens          int64
	cacheReadInputTokens     int64
	cacheWriteTokens         int64
	cacheCreationInputTokens int64
	cacheWrite1hTokens       int64
	contextWindow            int
	modelContextWindow       int
	usage                    *AgyStepUsage
	truncatedFields          []string
	media                    json.RawMessage
	toolCalls                []*AgyToolCall
	seq                      int
	key                      string
	branch                   string
	rendered                 [32]byte
	backgroundStart          string
}

type AgyStepMemo struct {
	seq      int
	key      string
	rendered [32]byte
	running  bool
}

type AgyTranscriptUsage struct {
	model         string
	contextTokens int
	contextWindow int
	outputTokens  int
	compactions   int
	checkpoints   []AgyCheckpoint // folded transcript identities, populated by ExtractUsage
	lastInput     string          // last ordinary user input's step key, populated by ExtractUsage
	turns         int
	compacted     bool
	hasUsage      bool
	contextStats  transcript.ContextStats
	first         string // the first message the user typed, as shown (agyUserText): an untitled pane's title (agytitle.go)
	cwd           string // workspace directory from leading persona-context:///workspace.txt (agydesktop.go)
	parentID      string // parent conversation UUID from a subagent's opening SYSTEM_MESSAGE envelope (agydesktop.go)
	systemPrompt  string // task prompt from a subagent's opening SYSTEM_MESSAGE envelope (agydesktop.go)
	turn          AgyTurnEvidence
	modTime       time.Time       // transcript file mtime in UTC, used as fallback UpdatedAt for herdr agy panes
	size          int64           // transcript file Size in bytes: a herdr agy pane row's Rev (proto.Session.Rev)
	plan          *proto.PlanInfo // latest confirmed update_steps checklist (agyplan)
}

type AgyHistory struct {
	token                string
	observedWakeRevision string
	seq                  int
	items                []proto.Item
	usage                AgyTranscriptUsage
	// A compact export can leave full tool output in its step directory.
	outputs             map[string]int
	media               map[string]AgyMedia
	stepHashes          map[int][32]byte
	checkpointSummary   string
	checkpointSeq       int
	checkpointSeqLatest bool
}

type AgyRevision struct {
	length  int
	hash    [32]byte
	branch  string
	native  string
	rewrite string
	steps   []AgyStepMemo
	full    os.FileInfo // snapshot that supplied restored text
}

// renderedHash hashes only the fields projected into transcript items so
// status-only transitions (such as RUNNING -> DONE) or unrendered metadata
// changes do not masquerade as history rewrites.
func (s AgyStep) RenderedHash() [32]byte {
	h := sha256.New()
	var lenBuf [8]byte
	writeLen := func(n int) {
		binary.LittleEndian.PutUint64(lenBuf[:], uint64(n))
		_, _ = h.Write(lenBuf[:])
	}
	write := func(v string) {
		writeLen(len(v))
		_, _ = io.WriteString(h, v)
	}
	writeBytes := func(v []byte) {
		writeLen(len(v))
		_, _ = h.Write(v)
	}
	write(s.typ)
	write(s.source)
	if s.steered {
		write("1")
	} else {
		write("")
	}
	write(s.content)
	write(s.clientMsgID)
	write(s.thinking)
	write(s.error)
	write(promptnotice.RenderedStatus(s.status))
	if len(s.truncatedFields) == 0 {
		writeLen(0)
	} else {
		n := len(s.truncatedFields) - 1
		for _, f := range s.truncatedFields {
			n += len(f)
		}
		writeLen(n)
		for i, f := range s.truncatedFields {
			if i > 0 {
				_, _ = h.Write([]byte{0})
			}
			_, _ = io.WriteString(h, f)
		}
	}
	writeBytes(bytes.TrimSpace(s.media))
	for _, tc := range s.toolCalls {
		if tc == nil {
			write("")
			continue
		}
		write(tc.name)
		writeBytes(bytes.TrimSpace(tc.args))
	}
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

// agyStepsRewritten reports whether a prefix change or file truncation altered
// settled history, rather than normal RUNNING -> DONE progress or non-rendered
// metadata updates.
func StepsRewritten(oldSteps, newSteps []AgyStepMemo) bool {
	if len(newSteps) < len(oldSteps) {
		return true
	}
	bySeq := make(map[int]AgyStepMemo, len(newSteps))
	for _, s := range newSteps {
		bySeq[s.seq] = s
	}
	for _, prev := range oldSteps {
		cur, ok := bySeq[prev.seq]
		if !ok {
			return true
		}
		if cur.key != prev.key {
			return true
		}
		if cur.rendered != prev.rendered && !prev.running {
			return true
		}
	}
	return false
}

func Digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return fmt.Sprintf("%x", sum[:10])
}

// agyBrain opens exactly the conversation directory. The directory entry must be
// a real directory, and subsequent reads stay inside it even through symlinks.
func Brain(dir, id string) (*os.Root, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	path := filepath.Join("brain", id)
	entry, err := root.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !entry.IsDir() {
		return nil, os.ErrNotExist
	}
	brain, err := root.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	info, err := brain.Stat(".")
	if err != nil || !os.SameFile(entry, info) {
		brain.Close()
		return nil, os.ErrNotExist
	}
	return brain, nil
}

func ReadFile(brain *os.Root, path string) ([]byte, error) {
	info, err := brain.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, os.ErrNotExist
	}
	return brain.ReadFile(path)
}

// parseAgySteps follows the native export rules in integrations/antigravity/lib/map.js.
// A same-step completion replaces its earlier record. A rewind invalidates the
// abandoned tail and gives replacement steps a new identity.
func ParseSteps(raw []byte, conversation string) ([]AgyStep, AgyRevision) {
	f := AgyFold{conversation: conversation}
	f.Add(raw)
	return f.steps, f.Revision(len(raw), sha256.Sum256(raw))
}

// parseAgyStepsMeta parses steps for metadata/usage/subagent inspection without full hashes or revision digests.
func ParseStepsMeta(raw []byte, conversation string) []AgyStep {
	f := AgyFold{conversation: conversation}
	f.AddWithMode(raw, true)
	return f.steps
}

// Fold is parseAgySteps' state after the complete lines it has read: the Steps kept and the Branch and Native
// revisions so far. Each line folds in on its own, so lines appended later go on from it (agyParse, agypane.go).
type AgyFold struct {
	conversation   string
	steps          []AgyStep
	branch, native string
}

// add folds raw's lines in, raw starting at a line.
func (f *AgyFold) Add(raw []byte) {
	f.AddWithMode(raw, false)
}

func (f *AgyFold) AddWithMode(raw []byte, metaOnly bool) {
	Steps, rev := f.steps, AgyRevision{branch: f.branch, native: f.native}
	conversation := f.conversation
	defer func() { f.steps, f.branch, f.native = Steps, rev.branch, rev.native }()
	for line := range bytes.SplitSeq(raw, []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var step AgyStep
		if json.Unmarshal(line, &step) != nil {
			continue
		}
		if !metaOnly {
			step.rendered = step.RenderedHash()
		}
		if step.index != nil && *step.index >= 0 {
			step.seq = *step.index + 1
		} else if len(Steps) > 0 {
			step.seq = Steps[len(Steps)-1].seq + 1
		} else {
			step.seq = 1
		}
		at := len(Steps)
		if len(Steps) > 0 && step.seq <= Steps[len(Steps)-1].seq {
			last := Steps[len(Steps)-1]
			// A step whose sequence nothing retained has is a late arrival, not a rewind: parallel tool calls are
			// exported as they finish, so a call that fails at once lands before its sibling's result. It takes its
			// place in order, keeps the Branch (every item ID) and marks the content as changed.
			floor := len(Steps) - 1
			for floor >= 0 && Steps[floor].seq > step.seq {
				floor--
			}
			updatesRunning := false
			if floor >= 0 {
				prev := Steps[floor]
				if prev.seq == step.seq && step.typ == prev.typ && prev.createdAt == step.createdAt {
					updatesRunning = liveStatus(prev.status)
					if prev.typ == "GENERIC" {
						step.backgroundStart = prev.backgroundStart
						if step.backgroundStart == "" && updatesRunning && BackgroundNotice(prev.content) != "" {
							step.backgroundStart = prev.content
						}
					}
				}
			}
			if step.seq < last.seq && (floor < 0 || Steps[floor].seq != step.seq) {
				at = floor + 1
				if !metaOnly {
					sum := sha256.Sum256(line)
					rev.native = fmt.Sprintf("%x", sum[:10])
				}
			} else if step.seq < last.seq && (updatesRunning || step.backgroundStart != "") {
				// An earlier RUNNING step (such as a background tool call) finished after later Steps were logged.
				// Update it in place without treating it as a Branch rewind or discarding later Steps.
				step.branch = Steps[floor].branch
				step.key = Steps[floor].key
				Steps[floor] = step
				continue
			} else {
				if step.seq < last.seq || step.typ != last.typ || step.createdAt != last.createdAt {
					rev.branch = Digest(rev.branch + "\n" + string(line))
					rev.native = ""
				} else if !metaOnly && !liveStatus(last.status) && step.rendered != last.rendered {
					sum := sha256.Sum256(line)
					rev.native = fmt.Sprintf("%x", sum[:10])
				}
				for len(Steps) > 0 && Steps[len(Steps)-1].seq >= step.seq {
					Steps = Steps[:len(Steps)-1]
				}
				at = len(Steps)
			}
		}
		// Pane item IDs mix in the conversation to isolate pane switches; suffixes survive completions.
		step.branch = rev.branch
		if !metaOnly || step.typ == "USER_INPUT" || step.typ == "CHECKPOINT" || (step.typ == "PLANNER_RESPONSE" && slices.ContainsFunc(step.toolCalls, func(tc *AgyToolCall) bool {
			return tc != nil && strings.TrimPrefix(strings.TrimSpace(tc.name), "default_api:") == "invoke_subagent"
		})) {
			step.key = strconv.Itoa(step.seq) + "@" + Digest(conversation+"\n"+step.createdAt+"\n"+rev.branch)
		}
		Steps = slices.Insert(Steps, at, step)
	}
}

// revision is the fold's Revision for the length bytes it read, whose SHA-256 is hash.
func (f *AgyFold) Revision(Length int, Hash [32]byte) AgyRevision {
	rev := AgyRevision{length: Length, hash: Hash, branch: f.branch, native: f.native, steps: make([]AgyStepMemo, len(f.steps))}
	for i, s := range f.steps {
		rev.steps[i] = AgyStepMemo{
			seq:      s.seq,
			key:      s.key,
			rendered: s.rendered,
			running:  liveStatus(s.status),
		}
	}
	return rev
}

func trimAgySpace(s string) string { return agytext.TrimJSSpace(s) }

func containsFileScheme(s string) bool         { return filelinks.ContainsFileScheme(s) }
func agyImagePath(ref string) string           { return agytext.ImagePath(ref) }
func agyLocalFileURLToPath(dest string) string { return filelinks.LocalFileURLToPath(dest) }

func isAgyInterruptedStep(step AgyStep) bool {
	return promptnotice.InterruptedErrorStep(step.typ, step.status, step.error, step.content)
}

func isAgyCancelledErrorStep(step AgyStep) bool {
	return promptnotice.CancelledErrorStep(step.typ, step.status)
}

func isAgyCompactCommand(text string) bool { return agytext.IsCompactCommand(text) }

func agyWorkspaceCwd(raw string) string { return agytext.WorkspaceCwd(raw) }

func agySystemMessageMeta(raw string) (ParentID, prompt string) {
	return agytext.SystemMessageMeta(raw)
}

func agyUserText(text string) string {
	return compat.CleanAgyUserText(text)
}

func agyToolOutput(text string) string { return agytext.ToolOutput(text) }

func agyAssistantText(raw string) string { return agytext.AssistantText(raw) }

// Match the opaque, branch-specific native step identities written by the AGY companion.
func (s AgyStep) WakeKey() string {
	index, identity, fallback := "", "", ""
	if s.index != nil {
		index = strconv.Itoa(*s.index)
	}
	if s.createdAt != "" || s.branch != "" {
		identity = Digest(s.createdAt + "\n" + s.branch)
	}
	if s.createdAt == "" {
		fallback = s.content
	}
	return Digest(strings.Join([]string{index, s.typ, identity, fallback}, "\n"))
}

func ExportedWork(step AgyStep) bool {
	if step.typ == "GENERIC" || step.typ == "CHECKPOINT" || len(step.toolCalls) > 0 {
		return true
	}
	return step.typ == "PLANNER_RESPONSE" && strings.TrimSpace(step.content) != ""
}

func ExplicitInput(step AgyStep) bool {
	return step.typ == "USER_INPUT" && (step.source == "" || step.source == "USER_EXPLICIT")
}

func StepIndex(step AgyStep) int {
	if step.index != nil {
		return *step.index
	}
	return step.seq - 1
}

// agyFilterRetriedInputs mirrors the companion's withoutRetriedInputs using persisted automatic-retry markers.
// Without a marker, a repeated prompt is never hidden: deliberate user resends stay visible.
func FilterRetriedInputs(Steps []AgyStep, retries *agyinput.Retries) []AgyStep {
	if retries == nil || len(retries.Markers()) == 0 {
		return Steps
	}
	hidden := map[int]bool{}
	for _, marker := range retries.Markers() {
		inputs, First := 0, false
		for i, step := range Steps {
			if hidden[i] {
				continue
			}
			input := ExplicitInput(step)
			if input {
				inputs++
			}
			if StepIndex(step) <= marker.Base() || inputs < marker.InputCount() {
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, step.createdAt)
			hasAt := err == nil && !at.IsZero()
			atMs := 0.0
			if hasAt {
				atMs = float64(at.UnixMilli())
				if !agyinput.AtOrAfter(atMs, marker.StartedAt()) || atMs > marker.EndedAt() {
					break
				}
			}
			if input {
				if step.steered || promptnotice.ComparableText(agyUserText(step.content)) != marker.Text() {
					break
				}
				if First {
					if hasAt && agyinput.AtOrAfter(atMs, marker.RetriedAt()) {
						hidden[i] = true
					}
					break
				}
				First = true
				continue
			}
			if ExportedWork(step) {
				break
			}
			// As in the companion's withoutRetriedInputs: a non-401 error between the owner and the retried
			// input stays visible; only exported work, an out-of-window step or another explicit input stops the scan.
			if step.typ == "ERROR_MESSAGE" && hasAt && atMs <= marker.RetriedAt() && agyinput.Transient401(step.error, step.content) {
				hidden[i] = true
			}
		}
	}
	if len(hidden) == 0 {
		return Steps
	}
	out := make([]AgyStep, 0, len(Steps)-len(hidden))
	for i, step := range Steps {
		if !hidden[i] {
			out = append(out, step)
		}
	}
	return out
}

// agyPrepareInputs applies persisted automatic-retry filtering, then marks steered explicit inputs from the
// companion's .persona-steered-inputs markers, keeping notice ordinals and Turn boundaries aligned.
func PrepareInputs(Steps []AgyStep, steered *agyinput.Steered, retrySets ...*agyinput.Retries) []AgyStep {
	var retries *agyinput.Retries
	if len(retrySets) > 0 {
		retries = retrySets[0]
	}
	Steps = FilterRetriedInputs(Steps, retries)
	out := make([]AgyStep, 0, len(Steps))
	ordinal, changed := 0, false
	for _, step := range Steps {
		if ExplicitInput(step) {
			raw := agyUserText(step.content)
			ordinal++
			if step.steered || !isAgyCompactCommand(raw) && steered.Matches(ordinal, promptnotice.ComparableText(raw), step.clientMsgID) {
				if !step.steered {
					step.steered = true
					step.rendered = step.RenderedHash()
					changed = true
				}
			}
		}
		out = append(out, step)
	}
	if !changed && len(out) == len(Steps) {
		return Steps
	}
	return out
}

func MapHistory(Steps []AgyStep, fallback time.Time, receipts map[string]bool) AgyHistory {
	var history AgyHistory
	if len(Steps) > 0 {
		history.stepHashes = make(map[int][32]byte, len(Steps))
	}
	var pairing agyplan.StepPairing
	if fallback.IsZero() {
		fallback = time.Now()
	}
	fallback = fallback.UTC()
	var delivered, priorWakeKey string
	var matchedWakes []string
	var notified bool
	var pendingNoticeKey string
	var pendingNotice *promptnotice.Notice
	var lastSeq int
	var silentFinish silentFinishTracker
	flushPendingNotice := func(Seq int) {
		if pendingNotice == nil {
			return
		}
		if silentFinish.suppressFailure(promptnotice.FailureError, pendingNotice.Text()) {
			pendingNotice = nil
			return
		}
		if base, ok := history.stepHashes[Seq]; ok {
			history.stepHashes[Seq] = pendingNotice.MixStepHash(base)
		}
		ts := fallback
		if parsed, err := time.Parse(time.RFC3339Nano, pendingNotice.TS()); err == nil && !parsed.IsZero() {
			ts = parsed
		}
		history.items = append(history.items, proto.Item{ID: pendingNoticeKey + "#1", Seq: Seq, TS: ts,
			Role: "system", Kind: proto.KindNotice, Text: pendingNotice.Text()})
		pendingNotice = nil
	}
	for _, step := range Steps {
		history.seq = step.seq
		history.stepHashes[step.seq] = step.rendered
		at, err := time.Parse(time.RFC3339Nano, step.createdAt)
		if err != nil || at.IsZero() {
			at = fallback
		}
		add := func(suffix, role, kind, text string) *proto.Item {
			history.items = append(history.items, proto.Item{ID: step.key + "#" + suffix, Seq: step.seq,
				Role: role, Kind: kind, TS: at, Text: text})
			return &history.items[len(history.items)-1]
		}
		addMedia := func(role, toolUseID, clientMsgID string, attached map[string]bool) {
			var entries []json.RawMessage
			if len(step.media) == 0 || json.Unmarshal(step.media, &entries) != nil {
				return
			}
			for index, entry := range entries {
				var mediaItem AgyMedia
				if json.Unmarshal(entry, &mediaItem) != nil || !mediaItem.IsImage() || attached[agytext.ImagePath(mediaItem.uri)] {
					continue
				}
				image := add("media"+strconv.Itoa(index), role, proto.KindImage, "")
				image.ToolUseID, image.ClientMsgID = toolUseID, clientMsgID
				image.Image = &proto.Image{Mime: mediaItem.mime, Lazy: true}
				if history.media == nil {
					history.media = make(map[string]AgyMedia)
				}
				history.media[image.ID] = mediaItem
			}
		}
		// Per the companion projection, a system message starts a new exchange only once work resumes.
		// Block -1 precedes that work at its sequence, even if a watch already passed the notification.
		plannerWork := step.typ == "PLANNER_RESPONSE" && (strings.TrimSpace(step.content) != "" ||
			strings.TrimSpace(step.thinking) != "" || len(step.toolCalls) != 0)
		if plannerWork || step.typ == "GENERIC" || (step.typ == "ERROR_MESSAGE" && !isAgyInterruptedStep(step)) {
			observed := false
			if delivered != "" && len(receipts) > 0 {
				link := priorWakeKey + " " + step.WakeKey()
				if receipts[link] {
					observed = true
					matchedWakes = append(matchedWakes, link)
				}
			}
			if delivered != "" && (notified || observed) {
				history.items = append(history.items, proto.Item{ID: delivered + "#-1", Seq: step.seq, TS: at,
					Role: "system", Kind: proto.KindNotice, Wake: true, Text: transcript.BackgroundTaskUpdate})
			}
			delivered, notified = "", false
			if step.typ == "PLANNER_RESPONSE" && stepIsDone(step.status) && step.error == "" && strings.TrimSpace(step.content) != "" && len(step.toolCalls) == 0 {
				delivered = step.key
				if len(receipts) > 0 {
					priorWakeKey = step.WakeKey()
				}
			}
		}
		// A call's result follows its planner step. One that never came (interrupted, dropped) must not stay queued
		// to take the next result, which would shift every later result onto the wrong call.
		pairing.ObserveType(step.typ)
		switch step.typ {
		case "SYSTEM_MESSAGE", "CORTEX_STEP_TYPE_SYSTEM_MESSAGE":
			notified = delivered != ""
		case "USER_INPUT":
			if step.source == "" || step.source == "USER_EXPLICIT" {
				rawText := agyUserText(step.content)
				compact := isAgyCompactCommand(rawText)
				steered := step.steered && !compact
				if !steered {
					flushPendingNotice(lastSeq)
					silentFinish.reset()
				}
				delivered, notified = "", false
				if compact {
					add("0", "system", proto.KindNotice, transcript.CompactNotice).ClientMsgID = step.clientMsgID
					break
				}
				if !steered {
					history.usage.turns++
				}
				text := rawText
				if visible := transcript.StripAutomaticPromptContext(text); visible != text {
					text = trimAgySpace(visible)
				}
				if text != "" {
					it := add("0", "user", proto.KindText, text)
					it.ClientMsgID, it.Queued = step.clientMsgID, steered
				}
				beforeMedia := len(history.items)
				addMedia("user", "", step.clientMsgID, agyAttachedImagePaths(text))
				if steered {
					for i := beforeMedia; i < len(history.items); i++ {
						history.items[i].Queued = true
					}
				}
				if step.promptNotice != nil {
					pendingNoticeKey, pendingNotice = step.key, step.promptNotice
				}
			}
		case "CHECKPOINT":
			pre := history.usage.contextTokens
			if _, stepCtx, _, ok := step.TokenUsage(); ok && stepCtx > 0 {
				pre = stepCtx
			}
			history.usage.ObserveCheckpoint()
			if summary := strings.TrimSpace(step.content); summary != "" {
				history.checkpointSummary = summary
				history.checkpointSeq = step.seq
				history.checkpointSeqLatest = true
			} else {
				history.checkpointSeqLatest = false
			}
			it := add("0", "system", proto.KindNotice, transcript.CompactedNotice)
			if pre > 0 {
				it.Compact = &proto.Compact{PreTokens: pre}
			}
		case "PLANNER_RESPONSE":
			if failure := promptnotice.PlannerFailure(step.status, step.error, step.content); failure.Kind() != "" {
				silentFinish.clearPending()
				if silentFinish.suppressFailure(failure.Kind(), failure.Text()) {
					break
				}
				if failure.Kind() == promptnotice.FailureError {
					text := failure.Text()
					if !strings.HasPrefix(text, "API Error:") {
						text = "API Error: " + text
					}
					add("0", "assistant", proto.KindText, text)
				}
				break
			}
			silentFinish.observePlanner(step)
			stepModel := step.NormalizedModel()
			stepUsage, HasUsage := history.usage.ObservePlanner(step)
			firstIdx := len(history.items)
			for _, part := range []struct{ kind, text string }{{proto.KindThinking, step.thinking}, {proto.KindText, step.content}} {
				if text := strings.TrimSpace(part.text); text != "" {
					if part.kind == proto.KindText {
						clean, vizRefs := transcript.SplitVisualizations(agyAssistantText(text))
						if clean != "" || len(vizRefs) == 0 {
							it := add(part.kind, "assistant", part.kind, clean)
							it.Model = stepModel
						}
						for k, ref := range vizRefs {
							v := add("viz"+strconv.Itoa(k), "assistant", proto.KindVisualization, "")
							v.Model = stepModel
							v.Visualization = &proto.Visualization{Path: ref.Path, Mode: ref.Mode, Title: ref.Title}
						}
						continue
					}
					it := add(part.kind, "assistant", part.kind, text)
					it.Model = stepModel
				}
			}
			truncatedCalls := slices.Contains(step.truncatedFields, "tool_calls")
			pairing.StartPlanner(step.seq, step.index, len(step.toolCalls))
			for k, call := range step.toolCalls {
				if call == nil {
					continue
				}
				name, input := agyToolInput(call.name, call.args, truncatedCalls)
				callID := fmt.Sprintf("call_%s_%d", step.key, k)
				it := add("tool"+strconv.Itoa(k), "assistant", proto.KindToolUse, "")
				it.Model = stepModel
				it.ToolName, it.ToolInput, it.ToolUseID = name, input, callID
				pairing.Record(k, callID, call.name, call.args, at)
			}
			if HasUsage && len(history.items) > firstIdx {
				history.items[firstIdx].Usage = []proto.TokenUsage{stepUsage}
			}
		case "GENERIC":
			silentFinish.observeGeneric(step)
			text := agyToolOutput(step.content)
			if step.error != "" {
				text = step.error
			}
			callID, planSnap := pairing.Resolve(step.seq, step.index, "call_"+step.key+"_0", step.error, step.status, text, at)
			it := add("0", "user", proto.KindToolResult, text)
			it.ToolUseID, it.IsError, it.PlanSnapshot = callID, step.error != "" || stepStatus(step.status) == "ERROR", planSnap
			if step.error == "" && (slices.Contains(step.truncatedFields, "content") || transcript.IsAntigravityExternalOutputNotice(text)) {
				if history.outputs == nil {
					history.outputs = make(map[string]int)
				}
				history.outputs[it.ID] = step.seq - 1
			}
			addMedia("assistant", callID, "", nil)
		case "ERROR_MESSAGE":
			silentFinish.clearPending()
			if isAgyInterruptedStep(step) {
				break
			}
			text := step.error
			if text == "" {
				text = step.content
			}
			if text == "" {
				text = "Error"
			}
			if silentFinish.suppressFailure(promptnotice.FailureError, text) {
				break
			}
			if !strings.HasPrefix(text, "API Error:") {
				text = "API Error: " + text
			}
			add("0", "assistant", proto.KindText, text)
		}
		lastSeq = step.seq
	}
	flushPendingNotice(lastSeq)
	history.usage.plan = pairing.Plan()
	if len(matchedWakes) > 0 {
		history.observedWakeRevision = Digest(strings.Join(matchedWakes, "\n"))
	}
	return history
}

func agyAttachedImagePaths(text string) map[string]bool { return agytext.AttachedImagePaths(text) }

func agyTool(name string, raw json.RawMessage) (string, json.RawMessage) {
	return agyinput.ToolInput(name, raw, false)
}

func agyToolInput(name string, raw json.RawMessage, truncated bool) (string, json.RawMessage) {
	return agyinput.ToolInput(name, raw, truncated)
}
