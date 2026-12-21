package transcriptindex

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// CanonicalIDSetKey builds a deterministic cache key for a set of item/tool IDs.
func CanonicalIDSetKey(ids []string) string {
	if len(ids) == 0 {
		return ""
	}
	norm := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != "" {
			norm = append(norm, id)
		}
	}
	if len(norm) == 0 {
		return ""
	}
	sort.Strings(norm)
	norm = slices.Compact(norm)
	raw, err := json.Marshal(norm)
	if err != nil {
		return strings.Join(norm, "\x00")
	}
	return string(raw)
}

// CloneUserInputIndex deep-clones a UserInputIndex so coalesced waiters cannot alias slices.
func CloneUserInputIndex(in proto.UserInputIndex) proto.UserInputIndex {
	out := in
	if in.ClearFloorSeq != nil {
		v := *in.ClearFloorSeq
		out.ClearFloorSeq = &v
	}
	if in.Inputs != nil {
		out.Inputs = make([]proto.UserInputPosition, len(in.Inputs))
		for i, pos := range in.Inputs {
			if pos.Marks != nil {
				pos.Marks = slices.Clone(pos.Marks)
			}
			out.Inputs[i] = pos
		}
	}
	return out
}

// CollectRuntimeUserInputs pages runtime session.items responses into a coherent UserInputIndex.
func CollectRuntimeUserInputs(
	ctx context.Context,
	sid string,
	before int,
	metaOnly, highlights bool,
	pendingToolUseIDs, starredItemIDs []string,
	read func(context.Context, any) (json.RawMessage, error),
	tagReadOnly func([]proto.Item) []proto.Item,
	tagEchoed func([]proto.Item) []proto.Item,
) (proto.UserInputIndex, error) {
	var compact transcript.CompactInputIndex
	var hlCompact *transcript.CompactHighlightIndex
	var all []proto.Item
	history := ""
	useCompact := metaOnly && !highlights
	useCompactHighlights := metaOnly && highlights
	if useCompactHighlights {
		hlCompact = transcript.NewCompactHighlightIndex(pendingToolUseIDs, starredItemIDs)
	}
	firstPage := true
	for {
		if err := ctx.Err(); err != nil {
			return proto.UserInputIndex{}, err
		}
		params := map[string]any{"session_id": sid, "limit": 500, "lazy_images": true}
		if before > 0 {
			params["before_seq"] = before
		}
		if firstPage {
			params["user_inputs"] = true
			params["compact_events"] = true
			params["meta_only"] = metaOnly
			params["highlights"] = highlights
			if highlights {
				if len(pendingToolUseIDs) > 0 {
					params["pending_tool_use_ids"] = pendingToolUseIDs
				}
				if len(starredItemIDs) > 0 {
					params["starred_item_ids"] = starredItemIDs
				}
			}
		}
		raw, err := read(ctx, params)
		if err != nil {
			return proto.UserInputIndex{}, err
		}
		var page struct {
			Items             []proto.Item `json:"items"`
			HasMore           bool         `json:"has_more"`
			History           string       `json:"history"`
			UserInputsCompact bool         `json:"user_inputs_compact"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return proto.UserInputIndex{}, err
		}
		if history != "" && page.History != "" && history != page.History {
			return proto.UserInputIndex{}, errors.New("user input history changed")
		}
		if page.History != "" {
			history = page.History
		}
		visible := page.Items[:0]
		for _, it := range page.Items {
			if before <= 0 || it.Seq < before {
				visible = append(visible, it)
			}
		}
		sort.SliceStable(visible, func(i, j int) bool { return visible[i].Seq < visible[j].Seq })

		if page.UserInputsCompact {
			if !firstPage || page.HasMore {
				return proto.UserInputIndex{}, errors.New("compact user input response must be complete on the first page")
			}
			if tagReadOnly != nil {
				visible = tagReadOnly(visible)
			}
			return BuildRuntimeUserInputIndex(visible, history, metaOnly, highlights, pendingToolUseIDs, starredItemIDs), nil
		}
		firstPage = false
		if tagEchoed != nil {
			visible = tagEchoed(visible)
		}

		switch {
		case useCompact:
			compact.Add(visible)
		case useCompactHighlights:
			hlCompact.Add(visible)
		default:
			all = append(all, visible...)
		}
		if !page.HasMore {
			break
		}
		next := before
		for _, it := range visible {
			if next == 0 || it.Seq < next {
				next = it.Seq
			}
		}
		if next <= 0 || (before > 0 && next >= before) {
			return proto.UserInputIndex{}, errors.New("user input history made no progress")
		}
		before = next
	}
	if useCompact {
		return compact.Index(history), nil
	}
	if useCompactHighlights {
		return hlCompact.Index(history), nil
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].Seq < all[j].Seq })
	return BuildRuntimeUserInputIndex(all, history, metaOnly, highlights, pendingToolUseIDs, starredItemIDs), nil
}

// BuildRuntimeUserInputIndex reduces a complete ordered slice of runtime items into a UserInputIndex.
func BuildRuntimeUserInputIndex(items []proto.Item, history string, metaOnly, highlights bool, pendingToolUseIDs, starredItemIDs []string) proto.UserInputIndex {
	if metaOnly && !highlights {
		var compact transcript.CompactInputIndex
		compact.Add(items)
		return compact.Index(history)
	}
	var positions []proto.UserInputPosition
	if highlights {
		positions = transcript.UserInputPositionsWithHighlights(items, metaOnly, pendingToolUseIDs, starredItemIDs)
	} else {
		positions = transcript.UserInputPositions(items)
	}
	if positions == nil {
		positions = []proto.UserInputPosition{}
	}
	return proto.UserInputIndex{Total: len(positions), Inputs: positions, History: history}
}
