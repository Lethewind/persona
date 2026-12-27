package transcript

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
)

// Codex publication reads complete rollout records, not the clipped Item cache
// or response_item's duplicate model context. History mutation formats without
// authoritative append/branch evidence cannot establish safe continuity.
func projectCodexShare(ctx context.Context, data []byte, source, incarnation string, previous *devicewire.ShareFrontier) (devicewire.ShareProjection, error) {
	const adapter = "codex-events.v1"
	out := devicewire.ShareProjection{Messages: []devicewire.ShareProjectionMessage{}, Omissions: []string{}}
	deny := func(reason string) (devicewire.ShareProjection, error) {
		out.Reason = reason
		out.Messages = []devicewire.ShareProjectionMessage{}
		return out, nil
	}
	if len(data) > ShareSourceLimit {
		return deny("source_limit")
	}
	boundary := bytes.LastIndexByte(data, '\n') + 1
	f := devicewire.ShareFrontier{Incarnation: incarnation, Adapter: adapter, Source: source, Boundary: int64(boundary), EOF: int64(len(data)), PrefixHash: shareDigest(data[:boundary]), PartialHash: shareDigest(data[boundary:]), FirstSeen: map[string]int64{}, Branch: shareDigest([]byte("codex-append-events"))}
	if previous != nil {
		p := previous
		if p.Incarnation != incarnation || p.Adapter != adapter || p.Source != source || p.Branch != f.Branch || p.Boundary < 0 || p.EOF < p.Boundary || p.EOF > int64(len(data)) || p.Boundary > int64(boundary) {
			return deny("source_changed")
		}
		if shareDigest(data[:p.Boundary]) != p.PrefixHash || shareDigest(data[p.Boundary:p.EOF]) != p.PartialHash {
			return deny("source_changed")
		}
		for id, offset := range p.FirstSeen {
			f.FirstSeen[id] = offset
		}
	}
	omit := func(reason string) {
		out.Omitted++
		if out.OmissionCounts == nil {
			out.OmissionCounts = map[string]int{}
		}
		out.OmissionCounts[reason]++
		for _, r := range out.Omissions {
			if r == reason {
				return
			}
		}
		out.Omissions = append(out.Omissions, reason)
	}
	seen := map[string]string{}
	type turn struct {
		id        string
		first     int64
		startTS   time.Time
		timestamp time.Time
		texts     []string
		work      []devicewire.ShareExecution
	}
	var current *turn
	finish := func(interrupted bool) bool {
		if current == nil {
			return true
		}
		defer func() { current = nil }()
		if len(current.texts) == 0 {
			if interrupted {
				omit("unfinished_turn")
			} else {
				omit("component_incomplete")
			}
			return true
		}
		segments, err := sanitizeShareSegments(current.texts)
		if err != nil {
			omit("component_limit")
			return true
		}
		final := segments[len(segments)-1]
		for _, clean := range segments[:len(segments)-1] {
			current.work = append(current.work, devicewire.ShareExecution{Kind: devicewire.ShareExecutionKindText, Text: ShareDisplayText(clean)})
		}
		identity := shareDigest([]byte("turn:" + current.id))
		first := current.first
		if old, ok := f.FirstSeen[identity]; ok {
			first = old
		} else {
			f.FirstSeen[identity] = first
		}
		ts := current.timestamp
		if ts.IsZero() {
			ts = current.startTS
		}
		out.Messages = append(out.Messages, devicewire.ShareProjectionMessage{
			Identity:  identity,
			FirstSeen: first,
			Timestamp: ts,
			Message: devicewire.PublicShareMessage{
				Role:      devicewire.PublicShareRoleAssistant,
				Text:      ShareDisplayText(final),
				Execution: current.work,
			},
		})
		return len(out.Messages) <= ShareLogicalLimit
	}
	for start := 0; start < boundary; {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		end := start + bytes.IndexByte(data[start:boundary], '\n') + 1
		raw := bytes.TrimSpace(data[start:end])
		offset := int64(start)
		start = end
		if len(raw) == 0 {
			continue
		}
		var l codexLine
		if json.Unmarshal(raw, &l) != nil {
			return deny("source_incomplete")
		}
		if l.Type == "history_mutation" {
			return deny("source_unsupported")
		}
		if l.Type != "event_msg" {
			switch l.Type {
			case "session_meta", "turn_context", "response_item", "world_state", "token_usage_record", "compacted":
				continue
			default:
				return deny("source_unsupported")
			}
		}
		var p codexPayload
		if json.Unmarshal(l.Payload, &p) != nil {
			return deny("source_incomplete")
		}
		switch p.Type {
		case "task_started":
			if current != nil {
				if !finish(true) {
					return deny("source_limit")
				}
			}
			id := p.TurnID
			if id == "" {
				id = fmt.Sprintf("offset:%d", offset)
			}
			current = &turn{id: id, first: offset, startTS: l.Timestamp}
			identity := shareDigest([]byte("turn:" + id))
			if _, ok := f.FirstSeen[identity]; !ok {
				f.FirstSeen[identity] = offset
			}
		case "task_complete":
			if current != nil && p.TurnID != "" && current.id != p.TurnID {
				return deny("source_changed")
			}
			if !finish(false) {
				return deny("source_limit")
			}
		case "turn_aborted":
			if current != nil {
				if !finish(true) {
					return deny("source_limit")
				}
			}
		case "item_started":
			if p.Item != nil && p.Item.ID != "" {
				identity := shareDigest([]byte("item:" + p.Item.ID))
				if _, ok := f.FirstSeen[identity]; !ok {
					f.FirstSeen[identity] = offset
				}
			}
		case "item_completed":
			item := p.Item
			if item == nil {
				return deny("source_incomplete")
			}
			if item.ID != "" {
				key := "item:" + item.ID
				digest := shareDigest(l.Payload)
				if old, ok := seen[key]; ok {
					if old != digest {
						return deny("source_changed")
					}
					continue
				}
				seen[key] = digest
			}
			if item.Type == "Reasoning" || item.Type == "reasoning" || item.Type == "ContextCompaction" || item.Type == "context_compaction" {
				// Never publish thinking or model context.
				continue
			}
			if item.Type == "UserMessage" || item.Type == "user_message" {
				var texts []string
				for _, part := range item.Content {
					if strings.EqualFold(part.Type, "text") || strings.EqualFold(part.Type, "input_text") {
						texts = append(texts, part.Text)
					}
				}
				res := classifyAndCleanShareUserInput(strings.Join(texts, "\n"), false)
				switch res.outcome {
				case shareUserInputOmit:
					omit(res.reason)
				case shareUserInputInclude:
					for _, reason := range res.omissions {
						omit(reason)
					}
					userKey := item.ID
					if userKey == "" {
						userKey = fmt.Sprintf("offset:%d", offset)
					}
					identity := shareDigest([]byte("user:" + userKey))
					first := offset
					if item.ID != "" {
						if started, ok := f.FirstSeen[shareDigest([]byte("item:"+item.ID))]; ok {
							first = started
						}
					}
					if old, ok := f.FirstSeen[identity]; ok {
						first = old
					} else {
						f.FirstSeen[identity] = first
					}
					out.Messages = append(out.Messages, devicewire.ShareProjectionMessage{
						Identity:  identity,
						FirstSeen: first,
						Timestamp: l.Timestamp,
						Message: devicewire.PublicShareMessage{
							Role: devicewire.PublicShareRoleUser,
							Text: res.text,
						},
					})
					if len(out.Messages) > ShareLogicalLimit {
						return deny("source_limit")
					}
				}
				continue
			}
			if current == nil {
				omit("unassociated_execution")
				continue
			}
			switch item.Type {
			case "AgentMessage", "agent_message":
				var texts []string
				for _, part := range item.Content {
					if strings.EqualFold(part.Type, "text") || strings.EqualFold(part.Type, "output_text") {
						texts = append(texts, part.Text)
					}
				}
				joined := stripCodexCitations(joinCodexShareParts(texts), false)
				if strings.TrimSpace(joined) != "" {
					current.texts = append(current.texts, joined)
					if !l.Timestamp.IsZero() {
						current.timestamp = l.Timestamp
					}
				}
			case "CommandExecution", "command_execution":
				args, _ := json.Marshal(item.Command)
				arguments, err := SanitizeShareArguments(args)
				if err != nil {
					omit(shareArgSanitizeOmission(err))
					continue
				}
				text := item.AggregatedOutput
				if text == "" {
					text = item.Stdout + item.Stderr
				}
				clean, err := SanitizeShareText(text)
				if err != nil {
					omit("component_limit")
					continue
				}
				current.work = append(current.work, devicewire.ShareExecution{Kind: devicewire.ShareExecutionKindTool, ToolID: devicewire.ShareToolID(shareDigest([]byte(item.ID))), Name: "command", Arguments: ShareDisplayText(arguments), Results: []devicewire.ShareResult{{Text: ShareDisplayText(clean)}}})
			case "FileChange", "file_change":
				paths := make([]string, 0, len(item.Changes))
				for path := range item.Changes {
					paths = append(paths, path)
				}
				sort.Strings(paths)
				for idx, path := range paths {
					ch := item.Changes[path]
					diff := ch.UnifiedDiff
					if diff == "" {
						diff = ch.Content
					}
					rawArgs, _ := json.Marshal(map[string]string{"file_path": path, "diff": diff, "change": ch.Type})
					arguments, err := SanitizeShareArguments(rawArgs)
					if err != nil {
						omit(shareArgSanitizeOmission(err))
						continue
					}
					resText, err := SanitizeShareText(strings.TrimSpace(ch.Type + " " + path))
					if err != nil {
						omit("component_limit")
						continue
					}
					toolKey := fmt.Sprintf("%s:%d:%s", item.ID, idx, path)
					current.work = append(current.work, devicewire.ShareExecution{
						Kind:      devicewire.ShareExecutionKindTool,
						ToolID:    devicewire.ShareToolID(shareDigest([]byte(toolKey))),
						Name:      "Edit",
						Arguments: ShareDisplayText(arguments),
						Results:   []devicewire.ShareResult{{Text: ShareDisplayText(resText)}},
					})
				}
			case "McpToolCall", "mcp_tool_call":
				name, err := SanitizeShareText(item.Tool)
				if err != nil {
					omit("component_limit")
					continue
				}
				arguments, err := SanitizeShareArguments(item.Arguments)
				if err != nil {
					omit(shareArgSanitizeOmission(err))
					continue
				}
				var results []devicewire.ShareResult
				badResult := false
				hasResultRecord := item.Result != nil
				if item.Result != nil {
					for _, part := range item.Result.Content {
						if part.Type != "text" {
							continue
						}
						clean, err := SanitizeShareText(part.Text)
						if err != nil {
							omit("component_limit")
							badResult = true
							break
						}
						results = append(results, devicewire.ShareResult{Text: ShareDisplayText(clean)})
					}
				}
				if badResult {
					continue
				}
				// A result record, or a terminal failure (status "failed" or a
				// present non-null error, matching the in-app Codex parser), means
				// the call has ended. An ended call with no publishable text gets
				// the same completed-empty marker as an image-only result; only a
				// call with neither result nor terminal outcome stays zero-results
				// and reads as "Not finished".
				endedWithoutText := hasResultRecord || codexMcpCallEnded(item)
				if endedWithoutText && len(results) == 0 {
					// Keep one empty result entry so readers distinguish a
					// completed call with no text output from a call with no
					// result record yet (zero entries -> "Not finished").
					results = append(results, devicewire.ShareResult{})
				}
				current.work = append(current.work, devicewire.ShareExecution{Kind: devicewire.ShareExecutionKindTool, ToolID: devicewire.ShareToolID(shareDigest([]byte(item.ID))), Name: ShareDisplayText(name), Arguments: ShareDisplayText(arguments), Results: results})
			default:
				omit("unsupported_content")
			}
		case "token_count", "thread_goal_updated", "agent_message_delta", "agent_reasoning_delta", "exec_command_output_delta",
			"thread_settings_applied", "plan_update", "context_compacted", "compacted":
			// Token/model metadata and incomplete deltas are not publication records.
		default:
			omit("unsupported_content")
		}
		if len(f.FirstSeen) > ShareLogicalLimit {
			return deny("source_limit")
		}
	}
	if current != nil {
		omit("unfinished_turn")
	}
	out.Complete = true
	out.Frontier = f
	return out, nil
}

// Shares put newlines between content parts. Avoid inserting one inside a
// citation, where it would turn a single marker into two literal fragments.
func joinCodexShareParts(parts []string) string {
	if len(parts) < 2 {
		return strings.Join(parts, "")
	}
	citations := codexCitationRanges(strings.Join(parts, ""), false)
	if len(citations) == 0 {
		return strings.Join(parts, "\n")
	}
	var joined strings.Builder
	offset := 0
	for i, part := range parts {
		for len(citations) > 0 && citations[0][1] <= offset {
			citations = citations[1:]
		}
		if i > 0 && (len(citations) == 0 || offset <= citations[0][0]) {
			joined.WriteByte('\n')
		}
		joined.WriteString(part)
		offset += len(part)
	}
	return joined.String()
}

// codexMcpCallEnded reports whether an MCP tool-call record reached a terminal
// failure without a result payload. The share projection only reads completed
// records; a failed Codex call carries status "failed" and/or an error object
// instead of result, matching the terminal rule in codex.go's McpToolCall map.
func codexMcpCallEnded(item *codexItem) bool {
	if item == nil {
		return false
	}
	if item.Status == "failed" {
		return true
	}
	return len(item.Error) > 0 && string(item.Error) != "null"
}
