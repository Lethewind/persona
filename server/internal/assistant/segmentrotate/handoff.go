package segmentrotate

import (
	"cmp"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Explicit UTF-8 byte ceilings for cross-segment handoff injection.
// Keeping each component and the total rendered <persona-context> block strictly bounded
// prevents snowball growth across repeated rotations while staying coordinated with live
// snapshots, Conversation Topics, and RecoveryOnly compaction recovery.
const (
	SummaryMaxBytes          = textfmt.HandoffSummaryMaxBytes
	RecentMaxTurns           = 12
	RecentTurnMaxBytes       = 1200
	RecentTotalMaxBytes      = 6000
	OpenTodosMaxBytes        = 2048
	OpenTodoIDMaxBytes       = 64
	OpenTodoStatusMaxBytes   = 32
	OpenTodoTitleMaxBytes    = 120
	OpenTodoBlockerMaxBytes  = 120
	WorkflowProtocolMaxBytes = 512
	// BlockMaxBytes covers a maximum summary, the bounded recent turns, open to-dos,
	// loaded workflow protocols, execution metadata, and the localized template wrapper.
	BlockMaxBytes = SummaryMaxBytes + RecentTotalMaxBytes + OpenTodosMaxBytes + WorkflowProtocolMaxBytes + 4096
	MetaMaxBytes  = 256
)

// OpenTodoPointer is one concise open to-do reference carried into a fresh-segment handoff.
type OpenTodoPointer struct {
	id        string
	title     string
	status    string
	blocker   string
	updatedAt time.Time
}

// NewOpenTodoPointer constructs a sanitized OpenTodoPointer from raw to-do metadata.
func NewOpenTodoPointer(id, title, status, blocker string, updatedAt time.Time) OpenTodoPointer {
	return OpenTodoPointer{
		id:        id,
		title:     title,
		status:    status,
		blocker:   blocker,
		updatedAt: updatedAt,
	}
}

func cleanOneLine(s string) string {
	return strings.Join(strings.Fields(SanitizeText(s)), " ")
}

func openTodoPriority(status, blocker string) int {
	if blocker != "" {
		return 0
	}
	switch strings.ToLower(status) {
	case "needs_user", "blocked", "waiting", "parked", "reviewing", "pending_review":
		return 1
	default:
		return 2
	}
}

// FormatOpenTodoPointers formats open to-do pointers into a concise, sanitized section strictly
// bounded to <= OpenTodosMaxBytes (2048) valid UTF-8 bytes. Returns "" when items has no usable
// open to-dos so conversations without open to-dos incur zero handoff overhead.
func FormatOpenTodoPointers(language string, items []OpenTodoPointer) string {
	return FormatRecoveryPointers(language, items, "")
}

// FormatRecoveryPointers reserves the receipt section before fitting task pointers.
func FormatRecoveryPointers(language string, items []OpenTodoPointer, receipts string) string {
	if len(receipts) > 768 {
		receipts = ""
	}
	budget := OpenTodosMaxBytes
	if receipts != "" {
		budget -= len(receipts) + 1
	}
	body := formatPointers(language, items, budget)
	if receipts == "" {
		return body
	}
	if body == "" {
		return receipts
	}
	return receipts + "\n" + body
}
func formatPointers(language string, items []OpenTodoPointer, budget int) string {
	type cleanedItem struct {
		id        string
		title     string
		status    string
		blocker   string
		updatedAt time.Time
		priority  int
	}
	cleaned := make([]cleanedItem, 0, len(items))
	for _, it := range items {
		id := ClipUTF8Bytes(cleanOneLine(it.id), OpenTodoIDMaxBytes)
		title := ClipUTF8Bytes(cleanOneLine(it.title), OpenTodoTitleMaxBytes)
		if id == "" && title == "" {
			continue
		}
		status := ClipUTF8Bytes(cleanOneLine(it.status), OpenTodoStatusMaxBytes)
		if status == "" {
			status = "open"
		}
		blocker := ClipUTF8Bytes(cleanOneLine(it.blocker), OpenTodoBlockerMaxBytes)
		cleaned = append(cleaned, cleanedItem{
			id:        id,
			title:     title,
			status:    status,
			blocker:   blocker,
			updatedAt: it.updatedAt,
			priority:  openTodoPriority(status, blocker),
		})
	}
	if len(cleaned) == 0 {
		return ""
	}
	slices.SortFunc(cleaned, func(a, b cleanedItem) int {
		if c := cmp.Compare(a.priority, b.priority); c != 0 {
			return c
		}
		if !a.updatedAt.Equal(b.updatedAt) {
			if a.updatedAt.After(b.updatedAt) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.id, b.id)
	})
	header := prompts.RenderSegmentOpenTodosHeader(language)
	formatLine := func(it cleanedItem) string {
		var b strings.Builder
		b.WriteString("- ")
		if it.id != "" {
			b.WriteString(it.id)
			b.WriteByte(' ')
		}
		b.WriteByte('[')
		b.WriteString(it.status)
		b.WriteByte(']')
		if it.title != "" {
			b.WriteByte(' ')
			b.WriteString(it.title)
		}
		if it.blocker != "" {
			b.WriteString(" (blocker: ")
			b.WriteString(it.blocker)
			b.WriteByte(')')
		}
		return b.String()
	}
	out := header
	included := 0
	for i, it := range cleaned {
		line := formatLine(it)
		remainingAfter := len(cleaned) - (i + 1)
		reserve := 0
		if remainingAfter > 0 {
			reserve = 1 + len(prompts.RenderSegmentOpenTodosOmitted(language, remainingAfter))
		}
		if len(out)+1+len(line)+reserve <= budget {
			out += "\n" + line
			included++
			continue
		}
		if included == 0 {
			avail := budget - len(out) - 1 - reserve
			if avail > 3 {
				out += "\n" + ClipUTF8Bytes(line, avail)
				included++
			}
		}
		break
	}
	if omitted := len(cleaned) - included; omitted > 0 {
		footer := prompts.RenderSegmentOpenTodosOmitted(language, omitted)
		if len(out)+1+len(footer) <= budget {
			out += "\n" + footer
		} else {
			out = ClipUTF8Bytes(out, budget)
		}
	}
	if len(out) > budget {
		return ClipUTF8Bytes(out, budget)
	}
	return out
}

// BoundOpenTodos sanitizes an open to-do pointer section and enforces the <= OpenTodosMaxBytes UTF-8 ceiling.
func BoundOpenTodos(openTodos string) string {
	clean := SanitizeText(openTodos)
	if clean == "" {
		return ""
	}
	if len(clean) > OpenTodosMaxBytes {
		return ClipUTF8Bytes(clean, OpenTodosMaxBytes)
	}
	return clean
}

// DefaultWorkGuideProtocolSummary returns a concise, bounded workflow protocol summary for built-in
// persona-work so post-compaction and cross-segment turns do not repeatedly re-read the skill index.
// The wording is the prompt template assistant/work_guide_protocol, in the owner's language.
func DefaultWorkGuideProtocolSummary(language string) string {
	return prompts.RenderWorkGuideProtocol(strings.TrimSpace(language))
}

// FormatWorkflowProtocols formats bounded, sanitized workflow protocol lines (<= WorkflowProtocolMaxBytes).
// Returns "" when entries has no usable lines so conversations without loaded protocols incur zero overhead.
func FormatWorkflowProtocols(entries []string) string {
	seen := map[string]bool{}
	var out string
	for _, raw := range entries {
		line := cleanOneLine(raw)
		if line == "" || seen[line] {
			continue
		}
		seen[line] = true
		item := "- " + line
		if out == "" {
			if len(item) > WorkflowProtocolMaxBytes {
				return ClipUTF8Bytes(item, WorkflowProtocolMaxBytes)
			}
			out = item
			continue
		}
		if len(out)+1+len(item) > WorkflowProtocolMaxBytes {
			break
		}
		out += "\n" + item
	}
	return out
}

// BoundWorkflowProtocols sanitizes a workflow protocol block and enforces <= WorkflowProtocolMaxBytes.
func BoundWorkflowProtocols(raw string) string {
	clean := SanitizeText(raw)
	if clean == "" {
		return ""
	}
	if len(clean) > WorkflowProtocolMaxBytes {
		return ClipUTF8Bytes(clean, WorkflowProtocolMaxBytes)
	}
	return clean
}

func handoffError(role, text string) bool {
	return assistantwire.InlineMediaBudgetErrorText(text) ||
		role == "assistant" && strings.HasPrefix(text, "API Error:") && strings.Contains(text, "stream idle timeout (10m0s)")
}

// HandoffTurnFromItem converts one transcript proto.Item into a bounded prompts.HandoffTurn for segment summary input.
func HandoffTurnFromItem(item proto.Item) (prompts.HandoffTurn, bool, bool) {
	switch item.Kind {
	case proto.KindText:
		if item.Role != "user" && item.Role != "assistant" {
			return prompts.HandoffTurn{}, false, false
		}
		if item.Stored != nil && !item.Stored.Complete {
			return prompts.HandoffTurn{}, false, true
		}
		text := strings.TrimSpace(transcript.StripInjected(item.Text))
		if text == "" || handoffError(item.Role, text) {
			return prompts.HandoffTurn{}, false, false
		}
		return prompts.HandoffTurn{Role: item.Role, Text: text}, true, false
	case proto.KindToolUse:
		name := strings.TrimSpace(item.ToolName)
		raw := strings.TrimSpace(string(item.ToolInput))
		if name == "" && raw == "" {
			return prompts.HandoffTurn{}, false, false
		}
		text := name
		if raw != "" {
			text = name + "(" + ClipUTF8Bytes(strings.Join(strings.Fields(raw), " "), 400) + ")"
		}
		return prompts.HandoffTurn{Role: "tool_use", Text: text}, true, item.Stored != nil && !item.Stored.Complete
	case proto.KindToolResult:
		name := strings.TrimSpace(item.ToolName)
		body := strings.TrimSpace(transcript.StripInjected(item.Text))
		if name == "" && body == "" {
			return prompts.HandoffTurn{}, false, false
		}
		var b strings.Builder
		if item.IsError {
			b.WriteString("[error] ")
		}
		if name != "" {
			b.WriteString(name)
			if body != "" {
				b.WriteString(": ")
			}
		}
		if body != "" {
			b.WriteString(ClipUTF8Bytes(body, 800))
		}
		return prompts.HandoffTurn{Role: "tool_result", Text: b.String()}, true, item.Stored != nil && !item.Stored.Complete
	default:
		return prompts.HandoffTurn{}, false, false
	}
}

// NeedsTrailingToolHandoff reports whether a segment handoff should explicitly inspect the transcript tail
// to carry completed tool outputs after an interrupted/media-budget-failed turn.
func NeedsTrailingToolHandoff(row proto.Session) bool {
	return row.TurnErrorAfterWork ||
		row.TurnErrorCode == proto.TurnErrorMediaBudgetExceeded || row.TurnErrorCode == proto.TurnErrorContextStalled ||
		assistantwire.InlineMediaBudgetErrorText(row.TurnError)
}

// TrailingCompletedToolTurns extracts bounded text-only summaries of completed tool calls/results after the
// last non-error assistant reply (strictly excluding images/media and raw mediaresolve error lines) so a
// fresh segment preserves completed work and does not repeat already-finished actions.
func TrailingCompletedToolTurns(items []proto.Item) ([]prompts.HandoffTurn, bool) {
	if len(items) == 0 {
		return nil, false
	}
	const maxTrailingToolTurns = 8
	var tail []prompts.HandoffTurn
	partial := false
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Kind == proto.KindText {
			if it.Role == "user" {
				break
			}
			if it.Role == "assistant" && !handoffError(it.Role, it.Text) && strings.TrimSpace(it.Text) != "" {
				break
			}
			continue
		}
		if it.Kind != proto.KindToolUse && it.Kind != proto.KindToolResult {
			continue
		}
		turn, ok, itemPartial := HandoffTurnFromItem(it)
		if itemPartial {
			partial = true
		}
		if !ok {
			continue
		}
		tail = append(tail, turn)
		if len(tail) >= maxTrailingToolTurns {
			partial = true
			break
		}
	}
	if len(tail) == 0 {
		return nil, partial
	}
	slices.Reverse(tail)
	return tail, partial
}

// LastAssistantModel returns the model name recorded on the latest assistant item in items, or "".
func LastAssistantModel(items []proto.Item) string {
	for i := len(items) - 1; i >= 0; i-- {
		if items[i].Role == "assistant" {
			if m := strings.TrimSpace(items[i].Model); m != "" {
				return m
			}
		}
	}
	return ""
}

// SummaryTurns converts a chronological slice of transcript items into bounded, text-only HandoffTurns for segment
// summarization, walking backward from newest to oldest up to maxBytes and returning them oldest-first.
func SummaryTurns(items []proto.Item, maxBytes int) ([]prompts.HandoffTurn, bool) {
	turns := []prompts.HandoffTurn{}
	size := 0
	partial := false
	for i := len(items) - 1; i >= 0; i-- {
		turn, ok, itemPartial := HandoffTurnFromItem(items[i])
		if itemPartial {
			partial = true
		}
		if !ok {
			continue
		}
		if size+len(turn.Text) > maxBytes {
			partial = true
			break
		}
		size += len(turn.Text)
		turns = append(turns, turn)
	}
	slices.Reverse(turns)
	return turns, partial
}

// ForwardHandoff forwards a pending handoff JSON payload to another target machine, stripping local transcript_path
// when the segment moves across machines.
func ForwardHandoff(prev json.RawMessage, from, to string) (json.RawMessage, error) {
	if from != "" && from == to {
		return prev, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(prev, &fields); err != nil {
		return nil, err
	}
	delete(fields, "transcript_path")
	return json.Marshal(fields)
}

// IsCompactionItem reports whether an item marks a compaction checkpoint in a transcript.
func IsCompactionItem(it proto.Item) bool {
	return it.Compact != nil || (it.Kind == proto.KindNotice && it.Text == transcript.CompactedNotice)
}

// ClipUTF8Bytes truncates s to at most maxBytes valid UTF-8 bytes, appending a trailing ellipsis
// when truncated so multi-byte characters are never split.
func ClipUTF8Bytes(s string, maxBytes int) string {
	s = strings.ToValidUTF8(s, "")
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 3 {
		return ""
	}
	n := maxBytes - 3
	for n > 0 && !utf8.ValidString(s[:n]) {
		n--
	}
	return strings.TrimSpace(s[:n]) + "…"
}

// escapedHTMLContextTag restores full HTML-escaped Persona context tags (&lt;persona-context ...&gt;)
// in addition to prompts.UnescapeContextBody (&lt;persona-context ...>).
var escapedHTMLContextTag = lazyre.New(`(?i)&lt;(\s*/?\s*` + compat.ContextPattern() + `\b[^<>\n]*?)&gt;`)

// SanitizeText normalizes invalid UTF-8 and strips injected Persona/system context blocks
// (including escaped <persona-context> blocks echoed from an earlier segment handoff) so
// repeated rotations never recursively nest or duplicate prior context/recovery wrappers.
func SanitizeText(s string) string {
	if s == "" {
		return ""
	}
	s = strings.ToValidUTF8(s, "")
	s = transcript.StripInjected(s)
	unescaped := escapedHTMLContextTag.ReplaceAllString(s, "<$1>")
	unescaped = prompts.UnescapeContextBody(unescaped)
	if unescaped != s {
		s = transcript.StripInjected(unescaped)
	}
	return strings.TrimSpace(s)
}

// ClipSummaryUTF8Bytes bounds a handoff summary to at most maxBytes valid UTF-8 bytes,
// prioritizing structured checkpoint summary sections over leading "# User Requests".
func ClipSummaryUTF8Bytes(s string, maxBytes int) string {
	return textfmt.ClipHandoffSummaryBytes(s, maxBytes)
}

// BoundHandoff sanitizes and enforces UTF-8 byte limits on every cross-segment handoff field.
// keepSourcePartial leaves partial describing source completeness instead of prompt budgeting when true.
func BoundHandoff(fromLauncher, fromModel, summary string, recent []prompts.HandoffTurn, partial bool, keepSourcePartial ...bool) (launcher, model, outSummary string, outRecent []prompts.HandoffTurn, outPartial bool) {
	outPartial = partial
	if fromLauncher != "" {
		launcher = ClipUTF8Bytes(SanitizeText(fromLauncher), MetaMaxBytes)
	}
	if fromModel != "" {
		model = ClipUTF8Bytes(SanitizeText(fromModel), MetaMaxBytes)
	}
	if summary != "" {
		clean := SanitizeText(summary)
		if len(clean) > SummaryMaxBytes {
			clean = ClipSummaryUTF8Bytes(clean, SummaryMaxBytes)
			outPartial = true
		}
		outSummary = clean
	}
	if len(recent) > 0 {
		cleaned := make([]prompts.HandoffTurn, 0, len(recent))
		for _, t := range recent {
			text := SanitizeText(t.Text)
			if text == "" || handoffError(t.Role, text) {
				continue
			}
			if len(text) > RecentTurnMaxBytes {
				text = ClipUTF8Bytes(text, RecentTurnMaxBytes)
				outPartial = true
			}
			cleaned = append(cleaned, prompts.HandoffTurn{Role: t.Role, Text: text})
		}
		if len(cleaned) > RecentMaxTurns {
			cleaned = cleaned[len(cleaned)-RecentMaxTurns:]
			outPartial = true
		}
		total := 0
		cut := 0
		for i := len(cleaned) - 1; i >= 0; i-- {
			turnBytes := len(cleaned[i].Role) + 2 + len(cleaned[i].Text) + 1
			if total+turnBytes > RecentTotalMaxBytes {
				cut = i + 1
				outPartial = true
				break
			}
			total += turnBytes
		}
		if cut > 0 {
			cleaned = cleaned[cut:]
		}
		outRecent = cleaned
	}
	if len(keepSourcePartial) > 0 && keepSourcePartial[0] {
		outPartial = partial
	}
	return launcher, model, outSummary, outRecent, outPartial
}

// RenderBoundedHandoff renders prompts.RenderSegmentHandoff while guaranteeing that openTodos stays
// <= OpenTodosMaxBytes, the injected <persona-context> block never exceeds BlockMaxBytes valid UTF-8
// bytes, and user text is never truncated.
func RenderBoundedHandoff(language, fromLauncher, fromModel, summary string, recent []prompts.HandoffTurn, openTodos string, partial bool, text string) string {
	return RenderBoundedHandoffWithProtocols(language, fromLauncher, fromModel, summary, recent, openTodos, "", partial, text)
}

// RenderBoundedHandoffWithProtocols renders prompts.RenderSegmentHandoff with an optional bounded
// loaded-protocol summary (<= WorkflowProtocolMaxBytes) alongside open to-dos.
func RenderBoundedHandoffWithProtocols(language, fromLauncher, fromModel, summary string, recent []prompts.HandoffTurn, openTodos, workflowProtocols string, partial bool, text string) string {
	return RenderSegment(prompts.SegmentHandoff{
		Language: language, FromLauncher: fromLauncher, FromModel: fromModel,
		Summary: summary, Recent: recent, OpenTodos: openTodos, WorkflowProtocols: workflowProtocols,
		Partial: partial, Text: text,
	})
}

// RenderSegment includes the optional previous session in the same context budget.
func RenderSegment(h prompts.SegmentHandoff) string {
	launcher, model, cleanSummary, cleanRecent, isPartial := BoundHandoff(h.FromLauncher, h.FromModel, h.Summary, h.Recent, h.Partial)
	cleanOpenTodos := BoundOpenTodos(h.OpenTodos)
	cleanProtocols := BoundWorkflowProtocols(h.WorkflowProtocols)
	renderBlock := func(curSummary string, curRecent []prompts.HandoffTurn, curTodos, curProtocols string, curPartial bool, body string) string {
		return prompts.RenderSegmentHandoff(prompts.SegmentHandoff{
			Language:          h.Language,
			Previous:          h.Previous,
			FromLauncher:      launcher,
			FromModel:         model,
			Summary:           curSummary,
			Recent:            curRecent,
			OpenTodos:         curTodos,
			WorkflowProtocols: curProtocols,
			Text:              body,
			Partial:           curPartial,
		})
	}
	if len(renderBlock(cleanSummary, cleanRecent, cleanOpenTodos, cleanProtocols, isPartial, "")) > BlockMaxBytes {
		isPartial = true
		for len(cleanRecent) > 0 && len(renderBlock(cleanSummary, cleanRecent, cleanOpenTodos, cleanProtocols, isPartial, "")) > BlockMaxBytes {
			cleanRecent = cleanRecent[1:]
		}
		if len(renderBlock(cleanSummary, cleanRecent, cleanOpenTodos, cleanProtocols, isPartial, "")) > BlockMaxBytes && cleanSummary != "" {
			orig := cleanSummary
			firstTooLong := sort.Search(len(orig)+1, func(budget int) bool {
				return len(renderBlock(ClipSummaryUTF8Bytes(orig, budget), cleanRecent, cleanOpenTodos, cleanProtocols, isPartial, "")) > BlockMaxBytes
			})
			if firstTooLong > 0 {
				cleanSummary = ClipSummaryUTF8Bytes(orig, firstTooLong-1)
			} else {
				cleanSummary = ""
			}
		}
		if len(renderBlock(cleanSummary, cleanRecent, cleanOpenTodos, cleanProtocols, isPartial, "")) > BlockMaxBytes && cleanOpenTodos != "" {
			orig := cleanOpenTodos
			firstTooLong := sort.Search(len(orig)+1, func(budget int) bool {
				return len(renderBlock(cleanSummary, cleanRecent, ClipUTF8Bytes(orig, budget), cleanProtocols, isPartial, "")) > BlockMaxBytes
			})
			if firstTooLong > 0 {
				cleanOpenTodos = ClipUTF8Bytes(orig, firstTooLong-1)
			} else {
				cleanOpenTodos = ""
			}
		}
		if len(renderBlock(cleanSummary, cleanRecent, cleanOpenTodos, cleanProtocols, isPartial, "")) > BlockMaxBytes && cleanProtocols != "" {
			orig := cleanProtocols
			firstTooLong := sort.Search(len(orig)+1, func(budget int) bool {
				return len(renderBlock(cleanSummary, cleanRecent, cleanOpenTodos, ClipUTF8Bytes(orig, budget), isPartial, "")) > BlockMaxBytes
			})
			if firstTooLong > 0 {
				cleanProtocols = ClipUTF8Bytes(orig, firstTooLong-1)
			} else {
				cleanProtocols = ""
			}
		}
	}
	return renderBlock(cleanSummary, cleanRecent, cleanOpenTodos, cleanProtocols, isPartial, h.Text)
}
