package transcript

import (
	"bytes"
	"encoding/json"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
)

// Bounded constants for deterministic transcript-based context category estimation.
const (
	// breakdownSampleLimit bounds per-string UTF-8 inspection so estimation stays O(1) per block.
	breakdownSampleLimit = 4096
	// imageTokenBytesEstimate approximates a single inline image (~1,600 tokens at 4 bytes/token)
	// rather than counting raw base64 payload bytes as text tokens.
	imageTokenBytesEstimate int64 = 6400
	// skippedLineEnvelopeBytes approximates JSON envelope overhead on large skipped lines.
	skippedLineEnvelopeBytes int64 = 256
	// maxSkippedLineTokens bounds JSON token stepping when scanning large skipped lines for base64 images.
	maxSkippedLineTokens = 8192
	// maxSkippedLineDepth bounds the fixed stack depth for skipped-line scanning.
	maxSkippedLineDepth = 64
)

// ContextStats accumulates bounded category byte weights from parsed transcript records since the
// latest compaction in the scanned window. Zero values represent no observed evidence.
type ContextStats struct {
	SystemBytes       int64
	ToolsBytes        int64
	ConversationBytes int64
	ToolOutputBytes   int64
	// FailedTurns counts model-error records seen in the window; WorkTurns counts replies or tool calls that show
	// real model progress. Together they identify a window made only of failed replays, whose missing bytes cannot
	// be assumed to be system prompt.
	FailedTurns       int
	WorkTurns         int
	CompactedInWindow bool
	Native            *proto.ContextBreakdown
	inventory         *contextInventory
}

type contextInventory struct {
	rules    []proto.ContextRuleSource
	deferred map[string]bool
}

// Empty reports whether no transcript category bytes, turn evidence or native breakdown have been observed.
func (s ContextStats) Empty() bool {
	return s.SystemBytes == 0 && s.ToolsBytes == 0 && s.ConversationBytes == 0 && s.ToolOutputBytes == 0 &&
		s.FailedTurns == 0 && s.WorkTurns == 0 && s.Native == nil
}

// NoWorkErrorTail reports that every model turn observed since compaction was an error and none produced a reply or
// tool call. In that state contextTokens usually describes the request that failed (or an older usage report), while
// the scanned error lines carry almost none of the real prefix; filling that whole gap as system context is misleading.
func (s ContextStats) NoWorkErrorTail() bool {
	return s.FailedTurns > 0 && s.WorkTurns == 0
}

// ObserveFailedModelTurn records an API-error or synthetic failure line in the current window.
func (m *Meta) ObserveFailedModelTurn() { m.ContextStats.FailedTurns++ }

// ObserveModelWork records a real assistant reply or tool call in the current window.
func (m *Meta) ObserveModelWork() { m.ContextStats.WorkTurns++ }

// ResetCompacted clears pre-compaction category accumulators and marks that compaction occurred
// within the current scan window.
func (s *ContextStats) ResetCompacted() {
	s.SystemBytes = 0
	s.ToolsBytes = 0
	s.ConversationBytes = 0
	s.ToolOutputBytes = 0
	s.FailedTurns = 0
	s.WorkTurns = 0
	s.CompactedInWindow = true
	s.Native = nil
	s.inventory = nil
}

// SetNative stores a sanitized engine-reported exact breakdown when valid.
func (s *ContextStats) SetNative(b *proto.ContextBreakdown) {
	if b == nil {
		return
	}
	cp := *b
	if cp.Source == "" {
		cp.Source = proto.ContextBreakdownExact
	}
	if san := cp.Sanitized(); san != nil {
		s.Native = san
	}
}

// ObserveSkippedUserLine accounts for a large user transcript line skipped by quickLine without
// full JSON decoding. When base64 image blocks are present, a bounded zero-allocation JSON scan
// strips only the base64 image source objects, counting each image block individually with
// imageTokenBytesEstimate while preserving the remaining non-image text payload.
func (m *Meta) ObserveSkippedUserLine(line []byte) {
	if len(line) == 0 || bytes.Contains(line, []byte(`"isSidechain":true`)) {
		return
	}
	isMeta := bytes.Contains(line, []byte(`"isMeta":true`)) || bytes.Contains(line, []byte(`"isCompactSummary":true`))
	isToolResult := bytes.Contains(line, []byte(`"tool_result"`))

	if !bytes.Contains(line, []byte(`"base64"`)) {
		payload := int64(len(line)) - skippedLineEnvelopeBytes
		if payload <= 0 {
			return
		}
		switch {
		case isToolResult:
			m.ContextStats.ToolOutputBytes += payload
		case isMeta:
			m.ContextStats.SystemBytes += payload
		default:
			m.ContextStats.ConversationBytes += payload
		}
		return
	}

	removedBytes, convImages, toolImages := scanSkippedBase64Images(line)
	totalImages := convImages + toolImages
	nonImageBytes := int64(len(line)) - removedBytes - skippedLineEnvelopeBytes - totalImages*26
	if nonImageBytes < 0 {
		nonImageBytes = 0
	}
	if isMeta {
		m.ContextStats.SystemBytes += nonImageBytes + totalImages*imageTokenBytesEstimate
		return
	}
	m.ContextStats.ToolOutputBytes += toolImages * imageTokenBytesEstimate
	m.ContextStats.ConversationBytes += convImages * imageTokenBytesEstimate
	if nonImageBytes > 0 {
		if isToolResult {
			m.ContextStats.ToolOutputBytes += nonImageBytes
		} else {
			m.ContextStats.ConversationBytes += nonImageBytes
		}
	}
}

type skippedFrame struct {
	isObj         bool
	expectKey     bool
	start         int
	pendingKey    []byte
	hasBase64     bool
	hasData       bool
	isToolResult  bool
	pendingImages int64
}

// TopLevelPermissionMode extracts the top-level permissionMode and timestamp of a non-sidechain
// Claude transcript user or permission-mode record without full JSON decoding. Nested strings
// (such as message text or tool_result output) are skipped so payload text cannot spoof a mode.
func TopLevelPermissionMode(line []byte) (string, time.Time, bool) {
	if !bytes.Contains(line, []byte(`"permissionMode"`)) {
		return "", time.Time{}, false
	}
	i := skipJSONSpace(line, 0)
	if i >= len(line) || line[i] != '{' {
		return "", time.Time{}, false
	}
	i++
	var typ, mode string
	var tsRaw []byte
	sidechain := false
	for {
		i = skipJSONSpace(line, i)
		if i >= len(line) {
			return "", time.Time{}, false
		}
		if line[i] == '}' {
			break
		}
		if line[i] == ',' {
			i++
			continue
		}
		if line[i] != '"' {
			return "", time.Time{}, false
		}
		keyEnd := fastJSONStringEnd(line, i)
		if keyEnd < 0 {
			return "", time.Time{}, false
		}
		key := line[i+1 : keyEnd]
		i = skipJSONSpace(line, keyEnd+1)
		if i >= len(line) || line[i] != ':' {
			return "", time.Time{}, false
		}
		i = skipJSONSpace(line, i+1)
		if i >= len(line) {
			return "", time.Time{}, false
		}
		switch line[i] {
		case '"':
			valEnd := fastJSONStringEnd(line, i)
			if valEnd < 0 {
				return "", time.Time{}, false
			}
			val := line[i+1 : valEnd]
			switch {
			case bytes.Equal(key, []byte("type")):
				typ = decodeJSONSimpleString(line[i:valEnd+1], val)
			case bytes.Equal(key, []byte("permissionMode")):
				mode = decodeJSONSimpleString(line[i:valEnd+1], val)
			case bytes.Equal(key, []byte("timestamp")):
				tsRaw = val
			}
			i = valEnd + 1
		case '{', '[':
			next := skipJSONComposite(line, i)
			if next < 0 {
				return "", time.Time{}, false
			}
			i = next
		default:
			start := i
			for i < len(line) && line[i] != ',' && line[i] != '}' && line[i] != ' ' && line[i] != '\t' && line[i] != '\n' && line[i] != '\r' {
				i++
			}
			if bytes.Equal(key, []byte("isSidechain")) && bytes.Equal(line[start:i], []byte("true")) {
				sidechain = true
			}
		}
	}
	if sidechain || mode == "" || (typ != "user" && typ != "permission-mode") {
		return "", time.Time{}, false
	}
	var ts time.Time
	if len(tsRaw) > 0 {
		ts, _ = time.Parse(time.RFC3339Nano, string(tsRaw))
	}
	return mode, ts, true
}

func decodeJSONSimpleString(raw, inner []byte) string {
	if bytes.IndexByte(inner, '\\') < 0 {
		return string(inner)
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return ""
}

func skipJSONComposite(line []byte, start int) int {
	depth := 0
	for i := start; i < len(line); i++ {
		switch line[i] {
		case '"':
			end := fastJSONStringEnd(line, i)
			if end < 0 {
				return -1
			}
			i = end
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

// fastJSONStringEnd finds the closing quote of the JSON string starting at line[start] == '"',
// using bytes.IndexByte for fast skipping over large base64 payloads, or -1 if unterminated.
func fastJSONStringEnd(line []byte, start int) int {
	i := start + 1
	for i < len(line) {
		rel := bytes.IndexByte(line[i:], '"')
		if rel < 0 {
			return -1
		}
		q := i + rel
		bs := 0
		for j := q - 1; j > start && line[j] == '\\'; j-- {
			bs++
		}
		if bs%2 == 0 {
			return q
		}
		i = q + 1
	}
	return -1
}

// scanSkippedBase64Images performs a bounded, zero-allocation JSON scan over a skipped user line
// to locate base64 image source objects ({"type":"base64",...,"data":"..."}), returning their
// combined raw JSON byte length and separate counts for conversation vs tool_result images.
func scanSkippedBase64Images(line []byte) (removedBytes, convImages, toolImages int64) {
	var stack [maxSkippedLineDepth]skippedFrame
	depth := 0
	extraDepth := 0
	tokens := 0
	hasToolAncestor := func(d int) bool {
		for j := d - 1; j >= 0; j-- {
			if stack[j].isToolResult {
				return true
			}
		}
		return false
	}

	for i := 0; i < len(line); i++ {
		switch line[i] {
		case ' ', '\t', '\n', '\r':
			continue
		case '"':
			tokens++
			if tokens > maxSkippedLineTokens {
				i = len(line)
				break
			}
			end := fastJSONStringEnd(line, i)
			if end < 0 {
				i = len(line)
				break
			}
			if extraDepth == 0 && depth > 0 && stack[depth-1].isObj {
				top := &stack[depth-1]
				if top.expectKey {
					top.pendingKey = line[i+1 : end]
					top.expectKey = false
				} else if len(top.pendingKey) > 0 {
					val := line[i+1 : end]
					switch string(top.pendingKey) {
					case "type":
						if bytes.Equal(val, []byte("base64")) {
							top.hasBase64 = true
						} else if bytes.Equal(val, []byte("tool_result")) {
							top.isToolResult = true
						}
					case "data":
						if len(val) > 0 {
							top.hasData = true
						}
					}
					top.pendingKey = nil
				}
			}
			i = end
		case '{':
			tokens++
			if tokens > maxSkippedLineTokens {
				i = len(line)
				break
			}
			if depth < maxSkippedLineDepth && extraDepth == 0 {
				if depth > 0 && stack[depth-1].isObj {
					stack[depth-1].pendingKey = nil
					stack[depth-1].expectKey = false
				}
				stack[depth] = skippedFrame{isObj: true, expectKey: true, start: i}
				depth++
			} else {
				extraDepth++
			}
		case '[':
			tokens++
			if tokens > maxSkippedLineTokens {
				i = len(line)
				break
			}
			if depth < maxSkippedLineDepth && extraDepth == 0 {
				if depth > 0 && stack[depth-1].isObj {
					stack[depth-1].pendingKey = nil
					stack[depth-1].expectKey = false
				}
				stack[depth] = skippedFrame{isObj: false}
				depth++
			} else {
				extraDepth++
			}
		case '}':
			if extraDepth > 0 {
				extraDepth--
				continue
			}
			if depth == 0 {
				continue
			}
			depth--
			fr := stack[depth]
			imgs := fr.pendingImages
			if fr.isObj && fr.hasBase64 && fr.hasData {
				removedBytes += int64(i - fr.start + 1)
				imgs++
			}
			if imgs > 0 {
				if fr.isToolResult || hasToolAncestor(depth) {
					toolImages += imgs
				} else if depth > 0 {
					stack[depth-1].pendingImages += imgs
				} else {
					convImages += imgs
				}
			}
		case ']':
			if extraDepth > 0 {
				extraDepth--
				continue
			}
			if depth == 0 {
				continue
			}
			depth--
			fr := stack[depth]
			if fr.pendingImages > 0 {
				if hasToolAncestor(depth) {
					toolImages += fr.pendingImages
				} else if depth > 0 {
					stack[depth-1].pendingImages += fr.pendingImages
				} else {
					convImages += fr.pendingImages
				}
			}
		case ',':
			if extraDepth == 0 && depth > 0 && stack[depth-1].isObj {
				stack[depth-1].expectKey = true
				stack[depth-1].pendingKey = nil
			}
		case ':':
			if extraDepth == 0 && depth > 0 && stack[depth-1].isObj {
				stack[depth-1].expectKey = false
			}
		}
	}

	// Flush any pending images if the scan terminated early (e.g., truncated JSON or token cap).
	inTool := false
	for j := 0; j < depth; j++ {
		if stack[j].isToolResult {
			inTool = true
		}
		if stack[j].pendingImages > 0 {
			if inTool {
				toolImages += stack[j].pendingImages
			} else {
				convImages += stack[j].pendingImages
			}
		}
	}
	return removedBytes, convImages, toolImages
}

// observeUserText classifies a user text block, separating injected system/context tags from user turns.
func (m *Meta) observeUserText(text string, isMeta bool) {
	if text == "" {
		return
	}
	w := estimateWeightedBytes(text)
	if isMeta || strings.Contains(text, "<system-reminder>") || strings.Contains(text, "<persona-context") {
		m.ContextStats.SystemBytes += w
		return
	}
	m.ContextStats.ConversationBytes += w
}

// observeSystemAttachment counts engine-injected attachment text that is part of the model's system context.
// Queued user commands and task notifications are deliberately excluded: those are conversation input, not rules.
func (m *Meta) observeSystemAttachment(a *attachment) {
	if m == nil || a == nil {
		return
	}
	var raw json.RawMessage
	switch a.Type {
	case "instructions": // instruction files (CLAUDE.md, rules, AGENTS.md)
		raw = a.Files
		if len(raw) <= 256<<10 {
			var files []struct{ Path, Content, Type string }
			if json.Unmarshal(raw, &files) == nil {
				for _, file := range files[:min(len(files), proto.ContextInventoryLimit)] {
					label := file.Path[strings.LastIndexAny(file.Path, `/\`)+1:]
					if strings.HasSuffix(label, ".md") {
						if file.Type == "User" {
							label = "global " + label
						}
						m.ContextStats.addRule(label, estimateWeightedBytes(file.Content))
					}
				}
			}
		}
	case "skill_listing", "nested_memory", "hook_additional_context":
		raw = a.Content
	case "session_context":
		raw = a.Context
	case "mcp_instructions_delta":
		raw = a.AddedBlocks
	case "agent_listing_delta":
		raw = a.AddedLines
	case "prompt_snapshot":
		raw = a.SystemPrompt
	case "deferred_tools_delta":
		m.ContextStats.ToolsBytes += weightedJSONStringBytes(a.AddedLines)
		names := a.AddedNames
		if len(names) == 0 {
			names = a.AddedLines
		}
		m.ContextStats.updateDeferred(names, a.RemovedNames)
		return
	default:
		return
	}
	weight := weightedJSONStringBytes(raw)
	if a.Type == "skill_listing" {
		m.ContextStats.addRule("skills", weight)
	}
	m.ContextStats.SystemBytes += weight
}

// weightedJSONStringBytes weighs every string inside a JSON attachment payload without retaining a decoded copy.
// Object keys, numbers and booleans carry no model text and are ignored.
func weightedJSONStringBytes(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return estimateWeightedBytes(text)
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return 0
	}
	var total int64
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			total += estimateWeightedBytes(x)
		case []any:
			for _, item := range x {
				walk(item)
			}
		case map[string]any:
			for _, item := range x {
				walk(item)
			}
		}
	}
	walk(value)
	return total
}

// observeToolContext accounts for unclipped tool name, raw JSON input, and raw tool output.
func (m *Meta) observeToolContext(name string, input json.RawMessage, output string) {
	if m == nil {
		return
	}
	m.ContextStats.ToolOutputBytes += int64(len(name)) + estimateWeightedBytes(string(input)) + estimateWeightedBytes(output)
}

// SampleContextBytes weighs a bounded UTF-8 sample without extrapolating to the full field size.
// Use it for exports that can contain opaque blobs or clipped previews. Long base64-like runs
// contribute no text weight, including when embedded in otherwise useful text or JSON.
func SampleContextBytes[T ~string | ~[]byte](text T) int64 {
	sample := strings.TrimSpace(breakdownSample(text))
	weight := weightContextSample(sample)
	const minOpaqueRun = 64 // also handle wrapped base64 output
	run := 0
	for i := range len(sample) {
		c := sample[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '+' || c == '/' || c == '=' || c == '-' || c == '_' {
			run++
			continue
		}
		if run >= minOpaqueRun {
			weight -= int64(run)
		}
		run = 0
	}
	if run >= minOpaqueRun {
		weight -= int64(run)
	}
	return weight
}

// estimateWeightedBytes converts text into ASCII-equivalent bytes (~4 weighted bytes per token),
// scanning at most breakdownSampleLimit bytes so cost is strictly O(1) bounded.
func estimateWeightedBytes(s string) int64 {
	sample := breakdownSample(s)
	weight := weightContextSample(sample)
	if len(sample) == len(s) {
		return weight
	}
	if sample == "" {
		return int64(len(s))
	}
	return (weight * int64(len(s))) / int64(len(sample))
}

func breakdownSample[T ~string | ~[]byte](s T) string {
	sample := string(s[:min(len(s), breakdownSampleLimit)])
	if len(s) > len(sample) && sample[len(sample)-1] >= utf8.RuneSelf {
		// Trim a trailing incomplete UTF-8 rune split across the sample boundary in O(1):
		// walk back over at most 3 continuation bytes to the candidate rune start.
		start := len(sample) - 1
		for steps := 0; steps < 3 && (sample[start]&0xc0) == 0x80; steps++ {
			start--
		}
		if !utf8.FullRuneInString(sample[start:]) {
			sample = sample[:start]
		}
	}
	return sample
}

func weightContextSample(sample string) int64 {
	var asciiBytes, nonASCIIRunes int64
	for i := 0; i < len(sample); {
		if sample[i] < utf8.RuneSelf {
			asciiBytes++
			i++
			continue
		}
		_, size := utf8.DecodeRuneInString(sample[i:])
		nonASCIIRunes++
		i += size
	}
	// ASCII averages ~4 bytes/token (weight 1/byte); non-ASCII runes average ~1 token/rune (weight 4/rune).
	return asciiBytes + nonASCIIRunes*4
}

// EstimateTokens converts weighted bytes to a bounded, deterministic token count (~4 bytes/token).
func EstimateTokens(weightedBytes int64) int {
	if weightedBytes <= 0 {
		return 0
	}
	tokens := (weightedBytes + 3) / 4
	if tokens > math.MaxInt32 {
		return math.MaxInt32
	}
	return int(tokens)
}

// BuildContextBreakdown constructs an honest proto.ContextBreakdown from observed transcript stats
// and real session context counts. It prefers native exact breakdowns, falls back to deterministic
// transcript-based estimation marked "estimated", and returns nil when no reliable data exists.
func BuildContextBreakdown(stats ContextStats, contextTokens, contextWindow, autoCompactThreshold int, fullWindow bool) *proto.ContextBreakdown {
	if contextWindow > 0 && autoCompactThreshold > contextWindow {
		autoCompactThreshold = contextWindow
	}
	if stats.Native != nil {
		if b := stats.Native.Sanitized(); b != nil {
			if b.Free == nil && contextWindow > 0 && contextTokens > 0 {
				b.Free = proto.Int(max(contextWindow-contextTokens, 0))
			}
			if b.AutoCompactThreshold == nil && autoCompactThreshold > 0 {
				b.AutoCompactThreshold = proto.Int(autoCompactThreshold)
			}
			return stats.withInventory(b)
		}
	}
	if contextTokens <= 0 {
		return nil
	}
	estSys := EstimateTokens(stats.SystemBytes)
	estTools := EstimateTokens(stats.ToolsBytes)
	estConv := EstimateTokens(stats.ConversationBytes)
	estToolOut := EstimateTokens(stats.ToolOutputBytes)
	observed := estSys + estTools + estConv + estToolOut
	if observed <= 0 {
		return nil
	}

	out := &proto.ContextBreakdown{Source: proto.ContextBreakdownEstimated}
	if stats.NoWorkErrorTail() && observed <= contextTokens {
		// Failed replay lines are sparse evidence about a much larger request. Report only the categories actually
		// measured and leave the remainder unattributed: scaling observed bytes up to contextTokens would amplify a
		// heuristic by a large factor, and assigning the gap to system prompt fabricates the biggest category. The
		// report is deliberately partial: nil category pointers mean unobserved, and contextTokens minus the reported
		// categories is the unattributed gap. Clients infer partiality from the missing categories, so no new field is
		// needed.
		if estSys > 0 {
			out.SystemAndRules = proto.Int(estSys)
		}
		if estTools > 0 {
			out.ToolsAndMCP = proto.Int(estTools)
		}
		if estConv > 0 {
			out.Conversation = proto.Int(estConv)
		}
		if estToolOut > 0 {
			out.ToolOutputs = proto.Int(estToolOut)
		}
	} else if fullWindow && observed <= contextTokens {
		// The whole window since session start or last compaction was observed and the first branch already handled a
		// failed-only tail. The unrecorded prefix (system prompt, rules, and engine-injected context) makes up the gap.
		// Observed categories keep their measured size; proportional apportionment belongs only to the else branch,
		// when the heuristic exceeds contextTokens or the scan covered a bounded tail instead of the full window.
		sysTotal := estSys + (contextTokens - observed)
		if sysTotal > 0 || estSys > 0 {
			out.SystemAndRules = proto.Int(sysTotal)
		}
		if estTools > 0 {
			out.ToolsAndMCP = proto.Int(estTools)
		}
		out.Conversation = proto.Int(estConv)
		out.ToolOutputs = proto.Int(estToolOut)
	} else {
		// Either the byte heuristic exceeded actual contextTokens or we only scanned a bounded tail:
		// proportionally apportion actual contextTokens across the observed categories without
		// fabricating unobserved categories.
		type bucket struct {
			weight  int
			present bool
			alloc   int
			rem     int64
		}
		buckets := [4]bucket{
			{weight: estSys, present: estSys > 0},
			{weight: estTools, present: estTools > 0},
			{weight: estConv, present: estConv > 0 || fullWindow},
			{weight: estToolOut, present: estToolOut > 0 || fullWindow},
		}
		totalWeight := int64(observed)
		allocated := 0
		for i := range buckets {
			if buckets[i].weight <= 0 {
				continue
			}
			num := int64(buckets[i].weight) * int64(contextTokens)
			buckets[i].alloc = int(num / totalWeight)
			buckets[i].rem = num % totalWeight
			allocated += buckets[i].alloc
		}
		// Distribute rounding remainder deterministically by largest remainder (tie-break by index).
		left := contextTokens - allocated
		for left > 0 {
			best := -1
			for i := range buckets {
				if buckets[i].weight <= 0 {
					continue
				}
				if best < 0 || buckets[i].rem > buckets[best].rem {
					best = i
				}
			}
			if best < 0 {
				break
			}
			buckets[best].alloc++
			buckets[best].rem = -1
			left--
		}
		if buckets[0].present {
			out.SystemAndRules = proto.Int(buckets[0].alloc)
		}
		if buckets[1].present {
			out.ToolsAndMCP = proto.Int(buckets[1].alloc)
		}
		if buckets[2].present {
			out.Conversation = proto.Int(buckets[2].alloc)
		}
		if buckets[3].present {
			out.ToolOutputs = proto.Int(buckets[3].alloc)
		}
	}

	if contextWindow > 0 {
		out.Free = proto.Int(max(contextWindow-contextTokens, 0))
	}
	if autoCompactThreshold > 0 {
		out.AutoCompactThreshold = proto.Int(autoCompactThreshold)
	}
	if !out.Valid() {
		return nil
	}
	return stats.withInventory(out)
}

func (s *ContextStats) addRule(label string, weight int64) {
	if weight <= 0 || len(label) > 80 {
		return
	}
	if s.inventory == nil {
		s.inventory = &contextInventory{}
	}
	for i, source := range s.inventory.rules {
		if source.Label == label {
			s.inventory.rules[i].EstimatedTokens += EstimateTokens(weight)
			return
		}
	}
	if len(s.inventory.rules) < proto.ContextInventoryLimit {
		s.inventory.rules = append(s.inventory.rules, proto.ContextRuleSource{Label: strings.Clone(label), EstimatedTokens: EstimateTokens(weight)})
	}
}

// Claude repeats names across deltas. Keep only bounded MCP identifiers,
// never call arguments, descriptions or the whole tool payload.
func (s *ContextStats) updateDeferred(added, removed json.RawMessage) {
	for i, raw := range []json.RawMessage{added, removed} {
		if len(raw) == 0 || len(raw) > 128<<10 || !bytes.Contains(raw, []byte("mcp__")) {
			continue
		}
		var names []string
		if json.Unmarshal(raw, &names) != nil {
			continue
		}
		if s.inventory == nil {
			s.inventory = &contextInventory{}
		}
		for _, name := range names {
			if i == 1 {
				delete(s.inventory.deferred, name)
				continue
			}
			if len(s.inventory.deferred) >= 1024 || len(name) > 200 || !strings.HasPrefix(name, "mcp__") {
				continue
			}
			if s.inventory.deferred == nil {
				s.inventory.deferred = make(map[string]bool)
			}
			s.inventory.deferred[name] = true
		}
	}
}

// ContextMCPServers groups names from a sorted or deduplicated tool catalog. Only names
// contribute to the estimate because full schema sizes aren't available.
func ContextMCPServers(tools []string, lazy bool) []proto.ContextMCPServer {
	byName := make(map[string]proto.ContextMCPServer)
	for i, name := range tools[:min(len(tools), 1024)] {
		if i > 0 && tools[i-1] == name {
			continue
		}
		rest, ok := strings.CutPrefix(name, "mcp__")
		server, tool, found := strings.Cut(rest, "__")
		if !ok || !found || server == "" || tool == "" || len(name) > 200 {
			continue
		}
		entry := byName[server]
		entry.Name = server
		if lazy {
			entry.LazyTools++
		} else {
			entry.EagerTools++
		}
		entry.EstimatedTokens += EstimateTokens(int64(len(name)))
		byName[server] = entry
	}
	out := make([]proto.ContextMCPServer, 0, min(len(byName), proto.ContextInventoryLimit))
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		if len(out) == proto.ContextInventoryLimit {
			break
		}
		out = append(out, byName[name])
	}
	return out
}

// DeferredMCPTools returns a copy of the cached names for on-demand inspection.
func (s ContextStats) DeferredMCPTools() []string {
	if s.inventory == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(s.inventory.deferred))
}

func (s ContextStats) withInventory(b *proto.ContextBreakdown) *proto.ContextBreakdown {
	if s.inventory == nil {
		return b
	}
	if len(b.RuleSources) == 0 {
		b.RuleSources = s.inventory.rules
	}
	if len(b.MCPServers) == 0 {
		b.MCPServers = ContextMCPServers(slices.Collect(maps.Keys(s.inventory.deferred)), true)
	}
	return b.Sanitized()
}
