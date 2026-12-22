package app

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// Bounds of the history reads.
const (
	maxConversations     = 200
	maxMessagesPerConv   = 2000
	maxChatDays          = 60
	pageConversations    = 50
	pageMessages         = 200
	pageKB               = 200 // kb.list accepts up to 200 (KBListParams.limit)
	maxPeopleForScrubber = 400
	// maxOtherChatNamesForScrubber bounds how many non-dm/group chat names scrubberFor registers as group names.
	// The pre-paging scrubber registered at most maxPeopleForScrubber chat entries total; the longer walk can
	// inspect far more rejected entries, so only the top-ranked ones are retained.
	maxOtherChatNamesForScrubber = maxPeopleForScrubber
	// maxChatEntriesScanned bounds the "chats" entries a scan walks past when the ranked head is crowded with
	// entries that are neither dm nor group (for example issue/PR tracker chats). kb.list has no chat-kind/source
	// filter or recency order (wire.KBListParams: kind, tag, limit, offset, since only), so stopping at MaxChats
	// entries would read only those crowding entries. Twenty-five full pages of 200 is generous for a
	// tracker-heavy list while still capping one scan at a bounded number of hub calls.
	maxChatEntriesScanned = 5000
)

func rfc3339(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// conversations are the assistant conversations active since since, newest first.
func conversations(ctx context.Context, h caller, since time.Time) ([]wire.AssistantConversation, error) {
	var out []wire.AssistantConversation
	offset := 0
	for len(out) < maxConversations {
		var res wire.AssistantConversationsResult
		if err := h.Call(ctx, "assistant.conversations", wire.AssistantConversationsParams{Since: rfc3339(since), Limit: pageConversations, Offset: offset}, &res); err != nil {
			return out, err
		}
		out = append(out, res.Items...)
		if res.NextOffset == nil || len(res.Items) == 0 {
			break
		}
		offset = *res.NextOffset
	}
	return out, nil
}

// messages are one conversation's words since since, in time order.
func messages(ctx context.Context, h caller, id string, since time.Time) ([]wire.AssistantMessage, error) {
	var out []wire.AssistantMessage
	var after *int
	for len(out) < maxMessagesPerConv {
		var res wire.AssistantMessagesResult
		params := wire.AssistantMessagesParams{ID: id, Since: rfc3339(since), Limit: pageMessages, AfterSeq: after}
		if err := h.Call(ctx, "assistant.messages", params, &res); err != nil {
			return out, err
		}
		out = append(out, res.Messages...)
		if res.NextSeq == nil || len(res.Messages) == 0 || (after != nil && *res.NextSeq == *after) {
			break
		}
		next := *res.NextSeq
		after = &next
	}
	return out, nil
}

// memoryNotes is the assistant's dreaming.md note (stable preferences and explicit corrections it already wrote
// down), "" when there is none or the memory cannot be read.
func memoryNotes(ctx context.Context, h caller) string {
	var res wire.AssistantMemoryResult
	if err := h.Call(ctx, "assistant.memory", wire.AssistantMemoryParams{IncludeContent: true}, &res); err != nil {
		return ""
	}
	for _, e := range res.Entries {
		if e.Name == "dreaming.md" && e.Track == "" {
			return e.Content
		}
	}
	return ""
}

func kbList(ctx context.Context, h caller, kind string, since time.Time, most int) ([]wire.KBEntry, error) {
	var out []wire.KBEntry
	offset := 0
	for len(out) < most {
		p := wire.KBListParams{Kind: kind, Limit: min(pageKB, most-len(out)), Offset: offset}
		if !since.IsZero() {
			p.Since = rfc3339(since)
		}
		var res wire.KBListResult
		if err := h.Call(ctx, "kb.list", p, &res); err != nil {
			return out, err
		}
		out = append(out, res.Items...)
		if res.NextOffset == nil || len(res.Items) == 0 {
			break
		}
		offset = *res.NextOffset
	}
	return out, nil
}

func kbDay(ctx context.Context, h caller, id, day string) (wire.KBDayResult, error) {
	var res wire.KBDayResult
	err := h.Call(ctx, "kb.day", wire.KBDayParams{ID: id, Day: day}, &res)
	return res, err
}

func kbOwner(ctx context.Context, h caller) (wire.KBOwner, error) {
	var res wire.KBOwner
	err := h.Call(ctx, "kb.owner", struct{}{}, &res)
	return res, err
}

func complete(ctx context.Context, h caller, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
	var res wire.ModelCompleteResult
	err := h.Call(ctx, "model.complete", p, &res)
	return res, err
}

// completeJSON is a model call whose answer must match schema, decoded into out.
func completeJSON(ctx context.Context, h caller, p wire.ModelCompleteParams, schema string, out any) (wire.ModelUsage, error) {
	p.JSONSchema = json.RawMessage(schema)
	res, err := complete(ctx, h, p)
	if err != nil {
		return res.Usage, err
	}
	raw := res.JSON
	if len(raw) == 0 {
		raw = json.RawMessage(res.Text)
	}
	return res.Usage, json.Unmarshal(raw, out)
}

func styleCurrent(ctx context.Context, h caller, revision int64) (wire.StyleSet, error) {
	var res wire.StyleSet
	err := h.Call(ctx, "style.current", wire.StyleCurrentQuery{Revision: revision}, &res)
	return res, err
}

func styleResolve(ctx context.Context, h caller, place wire.StylePlace) (wire.StyleResolution, error) {
	var res wire.StyleResolution
	err := h.Call(ctx, "style.resolve", place, &res)
	return res, err
}

func stylePropose(ctx context.Context, h caller, p wire.StyleProposal) (wire.StyleProposalStatus, error) {
	var res wire.StyleProposalStatus
	err := h.Call(ctx, "style.propose", p, &res)
	return res, err
}

func styleProposal(ctx context.Context, h caller, id wire.StyleApprovalID) (wire.StyleProposalStatus, error) {
	var res wire.StyleProposalStatus
	err := h.Call(ctx, "style.proposal", wire.StyleProposalQuery{ApprovalID: id}, &res)
	return res, err
}
