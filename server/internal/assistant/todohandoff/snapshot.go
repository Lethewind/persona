// Package todohandoff extracts predecessor transcript evidence and renders bounded,
// deterministic context handoff snapshots for to-do continuations (#12980).
//
//persona:layer library
package todohandoff

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	// InitialPromptCap is the high rune cap used to preserve the original initial task prompt
	// verbatim before explicit truncation kicks in.
	InitialPromptCap      = 24000
	DefaultBudgetTokens   = 16000
	handoffContextReserve = 1000
	maxSourceRanges       = 20
	commandTailRunes      = 2000
	legacySummaryRunes    = 16000

	handoffStartMarker = "[To-do context handoff · internal context]"
	handoffEndMarker   = "== End of to-do context handoff; the task prompt follows =="
)

var (
	reminderRe = lazyre.New(`(?s)<system-reminder\b[^>]*>.*?</system-reminder>`)
	dataURIRe  = lazyre.New(`data:[\w.+/-]+;base64,[A-Za-z0-9+/_=-]+`)
	base64Re   = lazyre.New(`[A-Za-z0-9+/_-]{512,}={0,2}`)
	thinkingRe = lazyre.New(`(?is)<(?:think|thinking|reasoning|analysis)\b[^>]*>.*?</(?:think|thinking|reasoning|analysis)>`)
	patchRe    = lazyre.New(`(?m)^\*\*\* (?:Add File|Update File|Delete File|Move to): (.+)$`)
	exitRe     = lazyre.New(`(?i)\bexit(?:ed)?(?:\s+code)?[:\s]+(-?\d+)`)
	failRe     = lazyre.New(`\bFAIL\s+(\S+)`)
)

type renderLevel struct {
	initialPromptCap int
	openingTurnCap   int
	requestCap       int
	decisionCap      int
	turnCount        int
	turnCap          int
	fileCap          int
	cmdCap           int
	diffFileCap      int
}

var renderLevels = []renderLevel{
	{initialPromptCap: InitialPromptCap, openingTurnCap: 4000, requestCap: 2000, decisionCap: 20, turnCount: 8, turnCap: 2600, fileCap: 25, cmdCap: 12, diffFileCap: 40},
	{initialPromptCap: InitialPromptCap, openingTurnCap: 4000, requestCap: 1200, decisionCap: 15, turnCount: 6, turnCap: 1600, fileCap: 18, cmdCap: 8, diffFileCap: 25},
	{initialPromptCap: 16000, openingTurnCap: 2400, requestCap: 800, decisionCap: 10, turnCount: 4, turnCap: 900, fileCap: 12, cmdCap: 6, diffFileCap: 15},
	{initialPromptCap: 10000, openingTurnCap: 1200, requestCap: 400, decisionCap: 6, turnCount: 2, turnCap: 600, fileCap: 8, cmdCap: 4, diffFileCap: 10},
	{initialPromptCap: 6000, openingTurnCap: 600, requestCap: 240, decisionCap: 4, turnCount: 1, turnCap: 240, fileCap: 5, cmdCap: 2, diffFileCap: 5},
}

var legacyRenderLevels = []renderLevel{
	{initialPromptCap: 8000, openingTurnCap: 4000, requestCap: 2000, decisionCap: 20, turnCount: 8, turnCap: 600, fileCap: 25, cmdCap: 12, diffFileCap: 40},
	{initialPromptCap: 8000, openingTurnCap: 4000, requestCap: 1200, decisionCap: 15, turnCount: 6, turnCap: 400, fileCap: 18, cmdCap: 8, diffFileCap: 25},
	{initialPromptCap: 6000, openingTurnCap: 2400, requestCap: 800, decisionCap: 10, turnCount: 4, turnCap: 240, fileCap: 12, cmdCap: 6, diffFileCap: 15},
	{initialPromptCap: 4000, openingTurnCap: 1200, requestCap: 400, decisionCap: 6, turnCount: 2, turnCap: 160, fileCap: 8, cmdCap: 4, diffFileCap: 10},
	{initialPromptCap: 2400, openingTurnCap: 600, requestCap: 240, decisionCap: 4, turnCount: 1, turnCap: 120, fileCap: 5, cmdCap: 3, diffFileCap: 5},
}

// ResolveInitialPrompt selects the canonical initial task prompt for a to-do handoff from
// the persisted to-do notes and (when complete) the predecessor's opening user turn.
//
// When to-do notes are present, they remain available even if the predecessor transcript was
// truncated or had many turns. If the opening transcript turn duplicates the to-do notes
// (including optional Persona runtime trailers), it is deduplicated from RecentTurns; when
// it carries distinct instructions, PreserveOpeningTurn keeps it protected from short turn
// clipping and tail eviction.
func ResolveInitialPrompt(todoNotes, todoID, sourceMachine, sourceSession string, turns []prompts.TodoContextTurn, transcriptTruncated bool) (initialPrompt, sourceHint string, remainingTurns []prompts.TodoContextTurn, preserveOpeningTurn bool) {
	notes := CleanText(stripPriorTodoHandoff(transcript.StripInjected(todoNotes)))
	notesHint := todoNotesSourceHint(todoID)
	transcriptHint := TranscriptSourceHint(sourceMachine, sourceSession)
	hasOpening := !transcriptTruncated && len(turns) > 0 && turns[0].Speaker != "assistant"

	switch {
	case notes == "" && hasOpening:
		return turns[0].Text, transcriptHint, turns[1:], false
	case notes == "":
		return "", notesHint, turns, false
	case !hasOpening:
		return notes, notesHint, turns, false
	case turnDuplicatesInitial(turns[0].Text, notes):
		return notes, notesHint, turns[1:], false
	default:
		return notes, notesHint, turns, true
	}
}

// TranscriptSourceHint formats a human-readable source reference for a predecessor transcript.
func TranscriptSourceHint(machine, session string) string {
	machine = strings.TrimSpace(machine)
	session = strings.TrimSpace(session)
	switch {
	case machine != "" && session != "":
		return "predecessor transcript " + machine + "/" + session
	case session != "":
		return "predecessor transcript " + session
	default:
		return "the predecessor session transcript"
	}
}

func todoNotesSourceHint(todoID string) string {
	if id := strings.TrimSpace(todoID); id != "" {
		return "to-do " + id + " notes"
	}
	return "the to-do notes"
}

// SnapshotOptions describes the target budget and immutable predecessor transcript positions.
type SnapshotOptions struct {
	legacy         bool
	targetTokenCap int
	newPrompt      string
	targetContext  string
	transcriptSeqs []int
	initialSeq     int
}

// LegacySnapshotOptions keeps the existing character budget and transcript range for the stable path.
func LegacySnapshotOptions() SnapshotOptions { return SnapshotOptions{legacy: true} }

// NewSnapshotOptions accounts for the next prompt and its context, and identifies the predecessor items read.
func NewSnapshotOptions(targetTokenCap int, newPrompt, targetContext string, transcriptSeqs []int, initialSeq int) SnapshotOptions {
	return SnapshotOptions{
		targetTokenCap: targetTokenCap, newPrompt: newPrompt, targetContext: targetContext,
		transcriptSeqs: transcriptSeqs, initialSeq: initialSeq,
	}
}

// Snapshot carries the compact text and the exact predecessor spans available for lookup.
type Snapshot struct {
	text         string
	gaps         []prompts.TodoContextGap
	sourceRanges []prompts.TodoContextSourceRange
	budget       assistantwire.TodoHandoffBudget
}

func (s Snapshot) Text() string { return s.text }

func (s Snapshot) Gaps() []prompts.TodoContextGap { return s.gaps }

func (s Snapshot) SourceRanges() []prompts.TodoContextSourceRange { return s.sourceRanges }

func (s Snapshot) Budget() assistantwire.TodoHandoffBudget { return s.budget }

// RenderSnapshot fits the handoff within the destination budget, keeping the original request
// ahead of recent transcript evidence and indexing omitted or shortened source items.
func RenderSnapshot(data prompts.TodoContextHandoff, initialPromptSource, transcriptSource string, preserveOpeningTurn bool, options SnapshotOptions) Snapshot {
	initialHint := strings.TrimSpace(initialPromptSource)
	if initialHint == "" {
		initialHint = todoNotesSourceHint(data.TodoID)
	}
	transcriptHint := strings.TrimSpace(transcriptSource)
	if transcriptHint == "" {
		transcriptHint = TranscriptSourceHint(data.SourceMachine, data.SourceSession)
	}

	levels := renderLevels
	if options.legacy {
		levels = legacyRenderLevels
		data.CommandResults = nil
	} else {
		data.BudgetTokens = DefaultBudgetTokens
		if options.targetTokenCap > 0 {
			data.BudgetTokens = min(data.BudgetTokens, options.targetTokenCap)
		}
		data.ReservedTokens = min(data.BudgetTokens, handoffContextReserve+estimatedTokens(options.newPrompt)+estimatedTokens(options.targetContext))
	}
	budget := data.BudgetTokens - data.ReservedTokens
	var last Snapshot
	for _, level := range levels {
		part := data
		var levelGaps []prompts.TodoContextGap

		part.Request, _ = ClipTurn(data.Request, level.requestCap)
		keptInitial := true
		if data.InitialPrompt != "" {
			if data.Request != "" && part.Request == data.Request && promptCovers(data.Request, data.InitialPrompt) {
				part.InitialPrompt = ""
			} else {
				clipped, kept, total, cut := ClipWithNotice(data.InitialPrompt, level.initialPromptCap, initialHint)
				part.InitialPrompt = clipped
				if cut {
					keptInitial = false
					levelGaps = append(levelGaps, prompts.TodoContextGap{
						Source: "initial_prompt",
						Reason: fmt.Sprintf("initial task prompt truncated to %d of %d runes; read full text from %s or ask the supervisor via report_to_supervisor", kept, total, initialHint),
					})
				}
			}
		}

		part.Decisions = tailSlice(data.Decisions, level.decisionCap)
		part.Files = tailSlice(data.Files, level.fileCap)
		part.Commands = tailSlice(data.Commands, level.cmdCap)
		part.CommandResults = selectCommandResults(data.CommandResults, level.cmdCap)
		part.Failed = tailSlice(data.Failed, level.cmdCap)
		part.RecentTurns, levelGaps = selectAndClipTurns(data.RecentTurns, preserveOpeningTurn, level, transcriptHint, levelGaps)
		part.DiffFiles = tailSlice(data.DiffFiles, level.diffFileCap)
		part.DiffTruncated = data.DiffTruncated || len(part.DiffFiles) < len(data.DiffFiles)
		if len(levelGaps) > 0 {
			gaps := make([]prompts.TodoContextGap, 0, len(data.MissingSources)+len(levelGaps))
			gaps = append(gaps, data.MissingSources...)
			gaps = append(gaps, levelGaps...)
			part.MissingSources = gaps
		}

		if options.legacy {
			last = Snapshot{text: prompts.RenderTodoContextHandoff(part), gaps: levelGaps, sourceRanges: data.SourceRanges}
			if utf8.RuneCountInString(last.text) <= legacySummaryRunes {
				return last
			}
			continue
		}
		part.SourceRanges, part.OmittedItems = sourceRanges(data.SourceRanges, part, options, keptInitial)
		rendered := prompts.RenderTodoContextHandoff(part)
		last = Snapshot{
			text: rendered, gaps: levelGaps, sourceRanges: part.SourceRanges,
			budget: assistantwire.TodoHandoffBudget{
				LimitTokens: part.BudgetTokens, ReservedTokens: part.ReservedTokens,
				KeptTokens: estimatedTokens(rendered), OmittedItems: part.OmittedItems,
			},
		}
		if last.budget.KeptTokens <= budget {
			return last
		}
	}

	if options.legacy {
		return trimLegacySnapshot(last, initialHint)
	}
	total := last.budget.KeptTokens
	// The last resort can remove transcript evidence that rendered within the individual sections.
	// Keep lookup ranges for all observed items in that case.
	last.sourceRanges, last.budget.OmittedItems = sourceRanges(data.SourceRanges, prompts.TodoContextHandoff{}, options, false)
	marker := fmt.Sprintf(
		"\n[truncated: handoff summary exceeded %d-token budget (%d estimated tokens); read full details from %s or ask the supervisor via report_to_supervisor]\n%s",
		budget, total, transcriptHint, handoffEndMarker,
	)
	marker = tokenPrefix(marker, budget)
	body, _, _ := strings.Cut(last.text, handoffEndMarker)
	last.text = tokenPrefix(body, budget-estimatedTokens(marker)) + marker
	last.budget.KeptTokens = estimatedTokens(last.text)
	last.gaps = append(last.gaps, prompts.TodoContextGap{
		Source: "summary",
		Reason: fmt.Sprintf("handoff summary truncated to %d of %d estimated tokens; read full details from %s or ask the supervisor via report_to_supervisor", last.budget.KeptTokens, total, transcriptHint),
	})
	return last
}

func trimLegacySnapshot(last Snapshot, source string) Snapshot {
	total := utf8.RuneCountInString(last.text)
	marker := fmt.Sprintf("\n[truncated: handoff summary exceeded %d-rune cap (%d runes); read full details from %s or ask the supervisor via report_to_supervisor]\n%s",
		legacySummaryRunes, total, source, handoffEndMarker)
	keep := max(legacySummaryRunes-utf8.RuneCountInString(marker), 0)
	last.text = textfmt.Cut(textfmt.Cut(last.text, keep)+marker, legacySummaryRunes)
	last.gaps = append(last.gaps, prompts.TodoContextGap{
		Source: "summary",
		Reason: fmt.Sprintf("handoff summary truncated to %d of %d runes; read full details from %s or ask the supervisor via report_to_supervisor", legacySummaryRunes, total, source),
	})
	return last
}

func selectAndClipTurns(turns []prompts.TodoContextTurn, preserveOpening bool, level renderLevel, transcriptHint string, gaps []prompts.TodoContextGap) ([]prompts.TodoContextTurn, []prompts.TodoContextGap) {
	if len(turns) == 0 || level.turnCount <= 0 {
		return nil, gaps
	}
	var selected []prompts.TodoContextTurn
	keptOpening := false
	switch {
	case len(turns) <= level.turnCount:
		selected = turns
		keptOpening = preserveOpening
	case preserveOpening && level.turnCount >= 2 && len(turns) > 1:
		selected = make([]prompts.TodoContextTurn, 0, level.turnCount)
		selected = append(selected, turns[0])
		selected = append(selected, tailSlice(turns[1:], level.turnCount-1)...)
		keptOpening = true
	default:
		selected = tailSlice(turns, level.turnCount)
	}

	out := make([]prompts.TodoContextTurn, 0, len(selected))
	for i, t := range selected {
		if i == 0 && keptOpening {
			clipped, kept, total, cut := ClipWithNotice(t.Text, level.openingTurnCap, transcriptHint)
			if cut {
				gaps = append(gaps, prompts.TodoContextGap{
					Source: "initial_turn",
					Reason: fmt.Sprintf("predecessor opening prompt truncated to %d of %d runes; read full text from %s or ask the supervisor via report_to_supervisor", kept, total, transcriptHint),
				})
			}
			t.Text, t.Clipped = clipped, t.Clipped || cut
			out = append(out, t)
			continue
		}
		clipped, cut := ClipTurn(t.Text, level.turnCap)
		t.Text, t.Clipped = clipped, t.Clipped || cut
		out = append(out, t)
	}
	return out, gaps
}

func estimatedTokens(text string) int {
	var weight int64
	for _, r := range text {
		weight++
		if r >= utf8.RuneSelf {
			weight += 3
		}
	}
	return transcript.EstimateTokens(weight)
}

func tokenPrefix(text string, tokens int) string {
	left := max(tokens, 0) * 4
	for i, r := range text {
		left--
		if r >= utf8.RuneSelf {
			left -= 3
		}
		if left < 0 {
			return text[:i]
		}
	}
	return text
}

func selectCommandResults(results []prompts.TodoContextCommandResult, count int) []prompts.TodoContextCommandResult {
	recent := tailSlice(results, count)
	if len(recent) == len(results) || slices.ContainsFunc(recent, func(r prompts.TodoContextCommandResult) bool { return r.Failed }) {
		return recent
	}
	// Keep the latest failure even if enough successful commands followed to displace it.
	for i := len(results) - len(recent) - 1; i >= 0; i-- {
		if results[i].Failed {
			return append([]prompts.TodoContextCommandResult{results[i]}, recent[1:]...)
		}
	}
	return recent
}

func sourceRanges(read []prompts.TodoContextSourceRange, kept prompts.TodoContextHandoff, opts SnapshotOptions, keptInitial bool) ([]prompts.TodoContextSourceRange, int) {
	if len(read) == 0 {
		return nil, 0
	}
	included := make(map[int]bool)
	if keptInitial && opts.initialSeq > 0 {
		included[opts.initialSeq] = true
	}
	for _, turn := range kept.RecentTurns {
		included[turn.Seq] = !turn.Clipped
	}
	for _, result := range kept.CommandResults {
		included[result.Seq] = !result.Clipped
	}
	source := read[0]
	newRange := func(from, to, count int, truncated bool) prompts.TodoContextSourceRange {
		return prompts.TodoContextSourceRange{
			MachineID: source.MachineID, SessionID: source.SessionID, Agent: source.Agent, History: source.History,
			FromSeq: from, ToSeq: to, ItemCount: count, Omitted: true, Truncated: truncated,
		}
	}
	var omitted []prompts.TodoContextSourceRange
	if source.Truncated && source.FromSeq > 1 {
		// The earlier page's sequence bounds are known, but the number of items within them is not.
		before := source.FromSeq - 1
		if included[opts.initialSeq] && opts.initialSeq <= before {
			if opts.initialSeq > 1 {
				omitted = append(omitted, newRange(1, opts.initialSeq-1, 0, true))
			}
			if opts.initialSeq < before {
				omitted = append(omitted, newRange(opts.initialSeq+1, before, 0, true))
			}
		} else {
			omitted = append(omitted, newRange(1, before, 0, true))
		}
	}
	earlier := len(omitted)
	omittedItems := 0
	var active *prompts.TodoContextSourceRange
	for _, seq := range opts.transcriptSeqs {
		if included[seq] {
			active = nil
			continue
		}
		omittedItems++
		if seq < 1 {
			active = nil
			continue
		}
		if active != nil && seq <= active.ToSeq+1 {
			active.ToSeq = max(active.ToSeq, seq)
			active.ItemCount++
		} else {
			omitted = append(omitted, newRange(seq, seq, 1, false))
			active = &omitted[len(omitted)-1]
		}
	}
	read = read[:min(len(read), maxSourceRanges)]
	remaining := maxSourceRanges - len(read)
	if len(omitted) > remaining {
		earlier = min(earlier, remaining)
		omitted = append(omitted[:earlier], tailSlice(omitted, remaining-earlier)...)
	}
	return append(slices.Clone(read), omitted...), omittedItems
}

// ClipWithNotice returns s unchanged (after valid UTF-8 normalization) when its rune count is
// at most maxRunes. Otherwise it cuts s on a UTF-8 rune boundary and appends an explicit
// truncation notice including sourceHint, keeping total runes strictly <= maxRunes.
func ClipWithNotice(s string, maxRunes int, sourceHint string) (text string, kept int, total int, truncated bool) {
	s = strings.ToValidUTF8(s, "")
	total = utf8.RuneCountInString(s)
	if maxRunes <= 0 {
		return "", 0, total, total > 0
	}
	if total <= maxRunes {
		return s, total, total, false
	}
	hint := strings.TrimSpace(sourceHint)
	if hint == "" {
		hint = "the original to-do notes"
	}
	noticeFor := func(n int) string {
		return fmt.Sprintf("\n[truncated: showing first %d of %d runes; read full text from %s or ask the supervisor via report_to_supervisor]", n, total, hint)
	}
	avail := maxRunes - utf8.RuneCountInString(noticeFor(maxRunes))
	if avail <= 0 {
		shortNotice := fmt.Sprintf("[truncated: %d runes omitted]", total)
		return textfmt.Cut(shortNotice, maxRunes), 0, total, true
	}
	notice := noticeFor(avail)
	avail = maxRunes - utf8.RuneCountInString(notice)
	if avail <= 0 {
		shortNotice := fmt.Sprintf("[truncated: %d runes omitted]", total)
		return textfmt.Cut(shortNotice, maxRunes), 0, total, true
	}
	head := textfmt.Cut(s, avail)
	kept = utf8.RuneCountInString(head)
	notice = noticeFor(kept)
	return head + notice, kept, total, true
}

// ClipTurn returns s unchanged when its rune count is at most maxRunes; otherwise it cuts s on
// a UTF-8 rune boundary and appends a compact explicit truncation marker fitting within maxRunes.
func ClipTurn(s string, maxRunes int) (string, bool) {
	s = strings.ToValidUTF8(s, "")
	total := utf8.RuneCountInString(s)
	if maxRunes <= 0 {
		return "", total > 0
	}
	if total <= maxRunes {
		return s, false
	}
	markerFor := func(n int) string {
		return fmt.Sprintf("… [truncated: %d of %d runes]", n, total)
	}
	avail := maxRunes - utf8.RuneCountInString(markerFor(maxRunes))
	if avail <= 0 {
		return textfmt.Clip(s, maxRunes), true
	}
	marker := markerFor(avail)
	avail = maxRunes - utf8.RuneCountInString(marker)
	if avail <= 0 {
		return textfmt.Clip(s, maxRunes), true
	}
	head := textfmt.Cut(s, avail)
	kept := utf8.RuneCountInString(head)
	return head + markerFor(kept), true
}

// ExtractTranscript extracts touched files, commands, failed checks, and cleaned turns from
// predecessor transcript items, stripping system reminders, inline image data URIs, injected
// Persona context wrappers, and nested prior to-do handoff blocks.
func ExtractTranscript(items []proto.Item) (files, commands, failed []string, turns []prompts.TodoContextTurn) {
	files, commands, failed, turns, _ = ExtractTranscriptWithResults(items)
	return files, commands, failed, turns
}

// ExtractTranscriptWithResults also returns bounded stdout and stderr tails from tracked commands.
func ExtractTranscriptWithResults(items []proto.Item) (files, commands, failed []string, turns []prompts.TodoContextTurn, results []prompts.TodoContextCommandResult) {
	fileSeen := map[string]bool{}
	cmdIdx := map[string]int{}
	fileTools := map[string]bool{
		"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true,
		"apply_patch": true, "str_replace_editor": true,
	}
	cmdTools := map[string]bool{
		"Bash": true, "shell": true, "exec_command": true, "local_shell": true,
	}
	for _, it := range items {
		switch {
		case it.Role == "user" && it.Kind == proto.KindText:
			txt := strings.TrimSpace(CleanText(stripPriorTodoHandoff(transcript.StripInjected(it.Text))))
			if txt == "" {
				continue
			}
			speaker := "user"
			if it.From != "" {
				speaker = "agent:" + textfmt.Clip(textfmt.OneLine(it.From), 40)
			} else if prompts.ItemSource(it) != nil || prompts.ParseInjected(it.Text) != nil {
				speaker = "persona"
			}
			turns = append(turns, prompts.TodoContextTurn{Speaker: speaker, Text: txt, Seq: it.Seq, Clipped: it.FullSize != 0})
		case it.Role == "assistant" && it.Kind == proto.KindText && !it.CodexHeartbeatQuiet:
			txt := cleanEvidence(it.Text)
			if txt == "" {
				continue
			}
			turns = append(turns, prompts.TodoContextTurn{Speaker: "assistant", Text: txt, Seq: it.Seq, Clipped: it.FullSize != 0})
		case it.Role == "assistant" && it.Kind == proto.KindToolUse && (fileTools[it.ToolName] || cmdTools[it.ToolName]):
			var input map[string]any
			if json.Unmarshal(it.ToolInput, &input) != nil {
				continue
			}
			if fileTools[it.ToolName] {
				for _, key := range []string{"file_path", "path", "notebook_path"} {
					if p, _ := input[key].(string); p != "" && !fileSeen[p] {
						fileSeen[p] = true
						files = append(files, textfmt.Clip(textfmt.OneLine(p), 200))
					}
				}
				if it.ToolName == "apply_patch" {
					for _, key := range slices.Sorted(maps.Keys(input)) {
						if s, ok := input[key].(string); ok {
							for _, m := range patchRe.FindAllStringSubmatch(s, -1) {
								p := strings.TrimSpace(m[1])
								if p != "" && !fileSeen[p] {
									fileSeen[p] = true
									files = append(files, textfmt.Clip(textfmt.OneLine(p), 200))
								}
							}
						}
					}
				}
			} else if cmdTools[it.ToolName] {
				cmd := extractCommandInput(input)
				if cmd == "" {
					continue
				}
				if it.ToolUseID != "" {
					cmdIdx[it.ToolUseID] = len(commands)
				}
				commands = append(commands, textfmt.Clip(textfmt.OneLine(CleanText(cmd)), 140))
			}
		case it.Kind == proto.KindToolResult && it.ToolUseID != "":
			idx, ok := cmdIdx[it.ToolUseID]
			if !ok {
				if it.Outcome == nil || it.Outcome.ExitCode == nil {
					continue
				}
				idx = len(commands)
				commands = append(commands, "Command result")
			}
			isErr := it.IsError || (it.Outcome != nil && (it.Outcome.Status == proto.OutcomeFailed ||
				it.Outcome.Status == proto.OutcomeInterrupted || it.Outcome.Status == proto.OutcomeTimedOut))
			exitCode := 0
			hasExit := false
			if it.Outcome != nil && it.Outcome.ExitCode != nil {
				exitCode, hasExit = *it.Outcome.ExitCode, true
				if exitCode != 0 {
					isErr = true
				}
			} else if m := exitRe.FindStringSubmatch(it.Text); m != nil {
				if n, err := strconv.Atoi(m[1]); err == nil {
					exitCode, hasExit = n, true
					if n != 0 {
						isErr = true
					}
				}
			}
			if hasExit {
				commands[idx] = fmt.Sprintf("%s (exit %d)", commands[idx], exitCode)
			} else if isErr {
				commands[idx] += " (failed)"
			}
			if isErr {
				if m := failRe.FindStringSubmatch(it.Text); m != nil {
					failed = append(failed, textfmt.Clip(textfmt.OneLine(commands[idx]+" -> FAIL "+m[1]), 180))
				} else {
					failed = append(failed, commands[idx])
				}
			}
			output, clipped := it.Text, it.FullSize != 0
			if it.Outcome != nil && it.Outcome.Tail != "" {
				output, clipped = it.Outcome.Tail, true
			}
			if output = cleanEvidence(output); output != "" {
				runes := []rune(output)
				cut := clipped || len(runes) > commandTailRunes
				tail := string(tailSlice(runes, commandTailRunes))
				if cut {
					tail = "[… earlier command output omitted]\n" + tail
				}
				results = append(results, prompts.TodoContextCommandResult{Seq: it.Seq, Command: commands[idx], Tail: tail, Clipped: cut, Failed: isErr})
			}
		}
	}
	return files, commands, failed, turns, results
}

// CleanText strips system reminders, inline image data URIs, trailing line whitespace, NUL and
// invalid UTF-8 bytes while preserving multi-line formatting. NUL is valid UTF-8, but the saved
// snapshot's PostgreSQL TEXT column refuses it (SQLSTATE 22021, #34869).
func CleanText(s string) string {
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "")
	if strings.Contains(s, "<system-reminder") {
		s = reminderRe.ReplaceAllString(s, "")
	}
	if strings.Contains(s, ";base64,") {
		s = dataURIRe.ReplaceAllString(s, "[image]")
	}
	if len(s) >= 512 {
		s = base64Re.ReplaceAllString(s, "[encoded data]")
	}
	var b bytes.Buffer
	for _, line := range strings.Split(s, "\n") {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(strings.TrimRight(line, " \t\r"))
	}
	return strings.TrimSpace(b.String())
}

func cleanEvidence(text string) string {
	if strings.Contains(text, "<") {
		text = thinkingRe.ReplaceAllString(text, "")
	}
	return CleanText(text)
}

func stripPriorTodoHandoff(s string) string {
	for {
		start := strings.Index(s, handoffStartMarker)
		if start < 0 {
			return s
		}
		endRel := strings.Index(s[start:], handoffEndMarker)
		if endRel < 0 {
			return s
		}
		end := start + endRel + len(handoffEndMarker)
		s = strings.TrimSpace(s[:start] + "\n" + s[end:])
	}
}

var runtimeTrailerPrefixes = func() []string {
	raw := []string{
		"<workspace_repositories>",
		"Continue the existing to-do ",
		"Persona task handoffs:",
		"Keep hub credentials private.",
		firstNonEmptyLine(prompts.RenderWorkspaceRepositories("[]", "")),
		firstNonEmptyLine(prompts.RenderWorkspaceRepositories("[]", "English")),
		firstNonEmptyLine(prompts.RenderReadonlyTaskConstraint("")),
		firstNonEmptyLine(prompts.RenderReadonlyTaskConstraint("English")),
		firstNonEmptyLine(prompts.RenderPlanFirstTaskConstraint()),
		firstNonEmptyLine(prompts.RenderTaskDoneWhen([]string{"x"})),
		firstNonEmptyLine(prompts.RenderTaskOutOfBounds([]string{"x"})),
	}
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}()

// Ignore leading context only on the side that survives in full. Extra context
// on the other side may itself contain instructions.
func promptCovers(kept, other string) bool {
	if kept == other {
		return true
	}
	_, end := compat.FindLeadingContextBlocks(kept)
	body := promptForComparison(kept[end:])
	return body != "" && body == promptForComparison(other)
}

func promptForComparison(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	// Keep whitespace inside literals, fenced code and indented blocks significant.
	if strings.ContainsAny(s, "\"'`") || strings.Contains(s, ":\n") || strings.Contains(s, "\n    ") {
		return s
	}
	const ideographicFullStop = '\u3002'
	if last, size := utf8.DecodeLastRuneInString(s); last == ideographicFullStop {
		stem := s[:len(s)-size]
		if r, _ := utf8.DecodeLastRuneInString(stem); unicode.Is(unicode.Han, r) {
			s = stem
		}
	}
	return textfmt.OneLine(s)
}

func turnDuplicatesInitial(turnText, initial string) bool {
	turn := strings.TrimSpace(turnText)
	init := strings.TrimSpace(initial)
	if init == "" || turn == "" {
		return false
	}
	for _, mode := range agentprompt.AgyModes {
		if after, ok := strings.CutPrefix(turn, "/"+mode+" "); ok {
			turn = strings.TrimSpace(after)
			break
		}
	}
	if promptCovers(init, turn) {
		return true
	}
	if !strings.HasPrefix(turn, init) {
		return false
	}
	rest := strings.TrimSpace(turn[len(init):])
	if rest == "" {
		return true
	}
	if strings.Contains(firstTwoLines(rest), "<workspace_repositories>") {
		return true
	}
	for _, prefix := range runtimeTrailerPrefixes {
		if strings.HasPrefix(rest, prefix) {
			return true
		}
	}
	return false
}

func firstNonEmptyLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func firstTwoLines(s string) string {
	lines := strings.SplitN(s, "\n", 3)
	if len(lines) > 2 {
		lines = lines[:2]
	}
	return strings.Join(lines, "\n")
}

func tailSlice[T any](s []T, maxLen int) []T {
	if len(s) <= maxLen {
		return s
	}
	return s[len(s)-maxLen:]
}

func extractCommandInput(input map[string]any) string {
	for _, key := range []string{"command", "cmd"} {
		switch v := input[key].(type) {
		case string:
			return v
		case []any:
			var argv []string
			for _, a := range v {
				if s, ok := a.(string); ok {
					argv = append(argv, s)
				}
			}
			if len(argv) == 3 && (argv[1] == "-lc" || argv[1] == "-c") {
				return argv[2]
			}
			return strings.Join(argv, " ")
		}
	}
	return ""
}
