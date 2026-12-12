package inboxcontext

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxage"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// TrimChain preserves the newest maxLen chain entries while keeping the latest unconsumed owner
// instruction entry from being evicted by subsequent reported progress entries.
func TrimChain[T any](chain []T, maxLen int, kindOf func(T) string, kindConfirmed, kindRejected, kindInstructed string) []T {
	n := len(chain)
	if n <= maxLen || maxLen <= 0 {
		return chain
	}
	start := n - maxLen
	instruction := -1
scan:
	for i := n - 1; i >= 0; i-- {
		switch kindOf(chain[i]) {
		case kindConfirmed, kindRejected:
			break scan
		case kindInstructed:
			instruction = i
			break scan
		}
	}
	if instruction >= 0 && instruction < start {
		kept := make([]T, 0, maxLen)
		kept = append(kept, chain[instruction])
		kept = append(kept, chain[n-maxLen+1:]...)
		return kept
	}
	return slices.Clone(chain[start:])
}

// TierWord returns the localized display label for an inbox item's tier.
func TierWord(l i18n.Lang, tier string) string {
	switch tier {
	case "fyi", "noise":
		return i18n.T(l, "assistant-inbox_chain.tier_"+tier)
	}
	return i18n.T(l, "assistant-inbox_chain.tier_action")
}

// ReceivedText returns the localized chain entry label for a received message batch.
func ReceivedText(l i18n.Lang, isMail bool, count int, sender string) string {
	key := "assistant-inbox_chain.received"
	if isMail {
		key = "assistant-inbox_chain.received_mail"
	}
	if sender != "" {
		key += "_from"
	}
	return i18n.T(l, key, i18n.Args{"count": count, "sender": sender})
}

// DoneChainKey maps an inbox filing reason to its assistant-inbox_chain i18n key suffix.
func DoneChainKey(by, doneByManager, nowAgedOut, nowSuperseded string) string {
	switch by {
	case "user":
		return "done_user"
	case "dismissed":
		return "done_dismissed"
	case inboxage.Reason:
		return nowAgedOut
	case "read":
		return "done_read"
	case doneByManager:
		return "done_manager"
	case "superseded":
		return nowSuperseded
	default:
		return ""
	}
}

// SentChainKey selects the assistant-inbox_chain key suffix for a sent reply.
func SentChainKey(isLark, isMail, isComment bool) string {
	switch {
	case isLark:
		return "sent_lark"
	case isMail:
		return "sent_mail"
	case isComment:
		return "sent_comment"
	default:
		return "sent_reply"
	}
}

// ItemStatus computes the open inbox section ("action" | "working" | "fyi" | "noise", or "" when closed).
func ItemStatus(open bool, tier string, hasSuggestion bool, suggestKind string, hasHandling bool, handlingState string, urgent bool) string {
	if !open {
		return ""
	}
	if tier == "noise" {
		return "noise"
	}
	if hasSuggestion && suggestKind != "conclusion" {
		return "action"
	}
	if hasHandling && !hasSuggestion {
		switch handlingState {
		case "looking", "agent":
			if urgent {
				return "action"
			}
			return "working"
		case "waiting":
			return "working"
		case "failed":
			return "action"
		}
	}
	if tier == "fyi" {
		return "fyi"
	}
	return "action"
}

// RuledDueBatch selects up to limit newest rule-tiered items and advances exponential retry backoff.
func RuledDueBatch[T any](ruled []T, now, retryAt time.Time, fails int, minWait, maxWait time.Duration, limit int, updatedAt func(T) time.Time) (batch []T, nextFails int, nextRetryAt time.Time) {
	if len(ruled) == 0 || now.Before(retryAt) {
		return nil, fails, retryAt
	}
	slices.SortFunc(ruled, func(x, y T) int { return updatedAt(y).Compare(updatedAt(x)) })
	wait := minWait << min(fails, 16)
	if wait <= 0 || wait > maxWait {
		wait = maxWait
	}
	return ruled[:min(len(ruled), limit)], fails + 1, now.Add(wait)
}

// TriageOutcome maps a triage model response/error into normalized state, reason, tier, summary, and urgency.
func TriageOutcome(
	l i18n.Lang,
	paused, quota, unconfigured, slow bool,
	rawTier, rawSummary, rawReason string,
	urgent bool,
	clipOneLine func(string, int) string,
) (state, why, tier, summary, reason string, isUrgent bool) {
	switch {
	case paused:
		why = i18n.T(l, "assistant-inbox_triage.busy")
		if quota {
			why = i18n.T(l, "assistant-inbox_triage.no_quota")
		}
		return "paused", why, "", "", "", false
	case rawTier == "action" || rawTier == "fyi" || rawTier == "noise":
		return "", "", rawTier, clipOneLine(rawSummary, 80), clipOneLine(rawReason, 30), urgent && rawTier == "action"
	case unconfigured:
		return "unconfigured", i18n.T(l, "assistant-inbox_triage.unconfigured"), "", "", "", false
	case slow:
		return "timeout", i18n.T(l, "assistant-inbox_triage.slow"), "", "", "", false
	default:
		return "failed", i18n.T(l, "assistant-inbox_triage.failed"), "", "", "", false
	}
}

// CleanSourceName returns the localized display name for built-in sources, falling back to configured name or source ID.
func CleanSourceName(l i18n.Lang, source, configuredName string) string {
	switch source {
	case "lark":
		return i18n.T(l, "assistant-inbox.source_lark")
	case "mail":
		return i18n.T(l, "assistant-inbox.source_mail")
	}
	if n := strings.TrimSpace(configuredName); n != "" {
		return n
	}
	return source
}

// ClampReceivedAt normalizes a received-batch timestamp to UTC, clamping missing or >1m future
// timestamps to now and preventing timestamps from moving backwards before lastChainAt.
func ClampReceivedAt(updatedAt, now, lastChainAt time.Time) time.Time {
	at := updatedAt.UTC()
	if at.IsZero() || at.After(now.Add(time.Minute)) {
		at = now.UTC()
	}
	if !lastChainAt.IsZero() && at.Before(lastChainAt) {
		at = lastChainAt
	}
	return at
}

// FirstNewMailUID returns the first UID in uids absent from prevUIDs, falling back to the last UID.
func FirstNewMailUID(uids, prevUIDs []uint32) uint32 {
	for _, uid := range uids {
		if !slices.Contains(prevUIDs, uid) {
			return uid
		}
	}
	if len(uids) > 0 {
		return uids[len(uids)-1]
	}
	return 0
}

// TailSlice returns the newest maxLen elements of items without mutating the caller's backing array.
func TailSlice[T any](items []T, maxLen int) []T {
	if len(items) > maxLen && maxLen >= 0 {
		return items[len(items)-maxLen:]
	}
	return items
}

// AppendUniqueCapped appends item to list when len(list) < maxLen and no element satisfies match.
func AppendUniqueCapped[T any](list []T, maxLen int, match func(T) bool, item T) ([]T, bool) {
	if len(list) >= maxLen || slices.ContainsFunc(list, match) {
		return list, false
	}
	return append(list, item), true
}

// ReplySendIDSeed constructs the deterministic send-id preimage for an inbox reply.
func ReplySendIDSeed(id, text, clientID string, validClientID bool, changesJSON, mentionsJSON []byte) string {
	if validClientID {
		return "send\n" + id + "\n" + strings.ToLower(clientID)
	}
	if len(mentionsJSON) > 0 {
		return "send\n" + id + "\n" + text + "\n" + string(changesJSON) + "\n" + string(mentionsJSON)
	}
	return "send\n" + id + "\n" + text + "\n" + string(changesJSON)
}

// ShouldRetriageStale reports whether an open Action item with an older triage revision is eligible
// for one re-triage pass.
func ShouldRetriageStale(open bool, tier string, triageRev, currentRev int, context, triagedAt, last string, handled, hasSuggestion, hasHandling, hasFollow, hasAgent, alreadyAsked, hasConnector, hasGroup, hasPolicyTier bool) bool {
	if !open || tier != "action" || triageRev >= currentRev || context == "" || triagedAt != last ||
		handled || hasSuggestion || hasHandling || hasFollow || hasAgent || alreadyAsked {
		return false
	}
	if hasConnector && !hasGroup {
		return false
	}
	return !hasPolicyTier
}

// DecodeRefreshRequest decodes and validates the optional JSON body of POST /api/v1/inbox/refresh.
func DecodeRefreshRequest(r io.Reader) (assistantwire.InboxCollectRequest, error) {
	var body struct {
		LarkReplay json.RawMessage `json:"lark_replay"`
	}
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		return assistantwire.InboxCollectRequest{}, err
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return assistantwire.InboxCollectRequest{}, errors.New("expected one JSON object")
	}
	in := assistantwire.InboxCollectRequest{Round: assistantwire.RoundFull}
	if len(body.LarkReplay) > 0 {
		if err := json.Unmarshal(body.LarkReplay, &in.LarkReplay); err != nil || in.LarkReplay == nil {
			return assistantwire.InboxCollectRequest{}, errors.New("lark_replay must be an object")
		}
		in.Round = ""
	}
	return in, nil
}

// DraftQuickHTTPStatus maps POST /api/v1/inbox/{id}/draft errors to HTTP status and optional wire code.
func DraftQuickHTTPStatus(isNoItem, isPolicyDenied, isStaleOrDone, isModelUnconfigured, isWithheld, isPolicyBlocked bool) (status int, code string) {
	switch {
	case isNoItem:
		return http.StatusNotFound, ""
	case isPolicyDenied:
		return http.StatusForbidden, ""
	case isStaleOrDone:
		return http.StatusConflict, ""
	case isModelUnconfigured:
		return http.StatusServiceUnavailable, assistantwire.CodeModelUnavailable
	case isWithheld:
		return http.StatusUnprocessableEntity, "draft_withheld"
	case isPolicyBlocked:
		return http.StatusUnprocessableEntity, assistantwire.CodeInboxReplyPolicyBlocked
	default:
		return http.StatusBadGateway, ""
	}
}

// ReplyCodedError maps structured reply conflicts/validation failures to HTTP status, wire code, and localized message.
func ReplyCodedError(l i18n.Lang, isInvalidSender, isSenderChanged, isMailTargetChanged, isDraftDismissed, isDone bool) (status int, code, msg string, ok bool) {
	switch {
	case isInvalidSender:
		return http.StatusBadRequest, "invalid_sender_selection", i18n.T(l, "assistant-outbound.invalid_sender_selection"), true
	case isSenderChanged:
		return http.StatusConflict, "outbound_sender_changed", i18n.T(l, "assistant-outbound.scope_changed"), true
	case isMailTargetChanged:
		return http.StatusConflict, "mail_reply_target_changed", i18n.T(l, "assistant-inbox.mail_target_changed"), true
	case isDraftDismissed:
		return http.StatusConflict, "task_draft_dismissed", i18n.T(l, "assistant-tasks.draft_dismissed"), true
	case isDone:
		return http.StatusConflict, "inbox_item_done", i18n.T(l, "assistant-inbox.item_done"), true
	default:
		return 0, "", "", false
	}
}

// TriagedEntryCopy returns localized text and detail strings for a triaged chain entry.
func TriagedEntryCopy(l i18n.Lang, key, tier, reason string) (text, detail string) {
	label := TierWord(l, tier)
	text, detail = i18n.T(l, key, i18n.Args{"tier": label}), label
	if r := strings.TrimSpace(reason); r != "" {
		detail = i18n.T(l, "assistant-inbox_chain.triaged_detail", i18n.Args{"tier": label, "reason": r})
	}
	return text, detail
}

// NeedsTriagedEntry reports whether appending a triaged entry with text adds new information
// compared to the most recent triaged entry in chain.
func NeedsTriagedEntry[T any](chain []T, triagedKind, text string, kindOf, textOf func(T) string) bool {
	for i := len(chain) - 1; i >= 0; i-- {
		if kindOf(chain[i]) == triagedKind {
			return textOf(chain[i]) != text
		}
	}
	return true
}

// CloneSanitizedChain returns a shallow copy of chain with sanitize applied to each element.
func CloneSanitizedChain[T any](chain []T, sanitize func(*T)) []T {
	out := slices.Clone(chain)
	for i := range out {
		sanitize(&out[i])
	}
	return out
}

// SourceLinkURL chooses the best non-empty source URL for a chain link.
func SourceLinkURL(connURL, docURL string) string {
	if connURL != "" {
		return connURL
	}
	return docURL
}

// HandlingChainKey returns the localized chain key for starting or reusing a handling conversation.
func HandlingChainKey(reused []bool) string {
	if len(reused) > 0 && reused[0] {
		return "assistant-inbox_chain.handling_reused"
	}
	return "assistant-inbox_chain.handling"
}

// NormalizeClientOp returns the lowercased trimmed clientID when valid, else named(fallbackSeed).
func NormalizeClientOp(clientID, fallbackSeed string, valid func(string) bool, named func(string) string) string {
	op := strings.ToLower(strings.TrimSpace(clientID))
	if valid(op) {
		return op
	}
	return named(fallbackSeed)
}

// RenderHandoffNote formats a handling note wrapped in an inbox handoff header.
func RenderHandoffNote(name, owner, id, title, language, text, ctxText, machine, session string, edited, continued bool) string {
	if title == "" {
		title = id
	}
	note := prompts.RenderInboxHandlingNote(name, prompts.InboxHandlingNote{
		Language: language, Owner: owner, Text: text, Edited: edited,
		Context: ctxText, Machine: machine, Session: session, Continued: continued, Handoff: true,
	})
	return prompts.RenderInboxHandoffNote(prompts.InboxHandoffNote{Language: language, ID: id, Title: title, Note: note})
}

// MapSlice applies fn to every element of in and returns nil for an empty slice.
func MapSlice[In, Out any](in []In, fn func(In) Out) []Out {
	if len(in) == 0 {
		return nil
	}
	out := make([]Out, len(in))
	for i, v := range in {
		out[i] = fn(v)
	}
	return out
}
