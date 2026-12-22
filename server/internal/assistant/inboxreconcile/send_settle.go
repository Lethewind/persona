package inboxreconcile

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ExtractInboxMessageIDs extracts deduplicated, trimmed message identifiers belonging to an
// Inbox item from its Last position, alias, structured Lark reply anchor, and connector Meta.messages array.
// Natural-language display strings (such as InboxConnector.ReplyTo) are intentionally excluded.
func ExtractInboxMessageIDs(last, lastAlias, larkReplyTo string, meta json.RawMessage) []string {
	var out []string
	add := func(raw string) {
		if s := strings.TrimSpace(raw); s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	add(last)
	add(lastAlias)
	add(larkReplyTo)
	if len(meta) == 0 {
		return out
	}
	var parsed struct {
		Messages []json.RawMessage `json:"messages"`
	}
	if json.Unmarshal(meta, &parsed) != nil {
		return out
	}
	for _, raw := range parsed.Messages {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			add(s)
			continue
		}
		var obj struct {
			ID  string `json:"id"`
			Pos string `json:"pos"`
		}
		if json.Unmarshal(raw, &obj) == nil {
			add(obj.ID)
			add(obj.Pos)
		}
	}
	return out
}

// FormatInboxSendFactNote formats a concise, non-blocking, zero-body annotation line describing
// a delivered outbound send to the same chat so an Inbox reply draft can display it in place.
func FormatInboxSendFactNote(at time.Time, identity connectorwire.OutboundIdentity, originKind connectorwire.SentOriginKind, loc *time.Location) string {
	if loc == nil {
		loc = time.UTC
	}
	stamp := ""
	if !at.IsZero() {
		stamp = at.In(loc).Format("15:04")
	}
	who := string(identity)
	if who == "" {
		who = string(connectorwire.OutboundIdentityUser)
	}
	if originKind.Valid() {
		who += "/" + string(originKind)
	}
	if stamp != "" {
		return "[" + stamp + " " + who + " sent a message to this chat]"
	}
	return "[" + who + " sent a message to this chat]"
}

// PrependSendFactNote idempotently prepends notice to existing (bounding the result to maxRunes).
// It reports whether existing actually changed.
func PrependSendFactNote(existing, notice string, maxRunes int) (string, bool) {
	notice = strings.TrimSpace(textfmt.OneLine(notice))
	if notice == "" {
		return existing, false
	}
	if maxRunes <= 0 {
		maxRunes = 600
	}
	trimmed := strings.TrimSpace(existing)
	if trimmed == notice || strings.Contains(trimmed, notice) {
		return existing, false
	}
	if trimmed == "" {
		return textfmt.Clip(notice, maxRunes), true
	}
	return textfmt.Clip(notice+"\n"+trimmed, maxRunes), true
}

// ExtractInboxOutboundSpec extracts the server-trusted IM outbound routing fields from an
// Inbox item's source/block attributes. Non-IM or non-replyable items return ok=false.
func ExtractInboxOutboundSpec(
	hasNonIM bool,
	source string,
	hasLark bool,
	larkFeedID string,
	larkAccountID int,
	larkReplyTo string,
	larkIsTopic bool,
	larkThreadKind string,
	migratedThread string,
	hasConnector bool,
	connCanReply bool,
	connThread string,
	itemLast string,
	messageTarget func(string) string,
) (channel, target, replyTo string, replyInThread bool, sourceAccount, thread string, ok bool) {
	if hasNonIM {
		return "", "", "", false, "", "", false
	}
	switch {
	case source == "lark" && hasLark && !hasConnector:
		t := strings.TrimSpace(larkFeedID)
		if t == "" {
			return "", "", "", false, "", "", false
		}
		acct := ""
		if larkAccountID > 0 {
			acct = strconv.Itoa(larkAccountID)
		}
		inThread := larkIsTopic || larkThreadKind == "topic" || larkThreadKind == "thread"
		return "lark", t, strings.TrimSpace(larkReplyTo), inThread, acct, migratedThread, true
	case source == "larkcli" && hasConnector && connCanReply:
		t := ""
		if messageTarget != nil {
			t = strings.TrimSpace(messageTarget(connThread))
		}
		if t == "" {
			return "", "", "", false, "", "", false
		}
		inThread := strings.Contains(connThread, ":thread:") || strings.Contains(connThread, ":handoff:")
		return "larkcli", t, strings.TrimSpace(itemLast), inThread, "", connThread, true
	default:
		return "", "", "", false, "", "", false
	}
}

// ExtractInboxTargetScope derives the scoped IM chat destination tuple
// (accountScope, targetKind, connector, target, thread) for an Inbox item, failing closed
// (ok=false) for non-IM items or items without a verifiable chat target or kind.
func ExtractInboxTargetScope(
	hasNonIM bool,
	source, itemKind string,
	hasLark bool,
	larkFeedID string,
	larkAccountID int,
	larkIsGroup, larkIsTopic bool,
	larkThreadKind, larkReplyTo string,
	hasConnector bool,
	connThread string,
	connTags []connector.Tag,
	migratedConnectorID string,
	messageTarget func(string) string,
	larkChatFeed func(string) (string, bool),
) (accountScope string, kind connectorwire.TargetKind, conn, target, thread string, ok bool) {
	if hasNonIM {
		return "", "", "", "", "", false
	}
	switch {
	case itemKind == "bot":
		kind = connectorwire.TargetKindBotP2P
	case hasLark:
		if larkIsGroup {
			kind = connectorwire.TargetKindGroup
		} else {
			kind = connectorwire.TargetKindUserP2P
		}
	case itemKind == "group" || itemKind == "mention":
		kind = connectorwire.TargetKindGroup
	case itemKind == "dm":
		kind = connectorwire.TargetKindUserP2P
	default:
		return "", "", "", "", "", false
	}
	accountScope = "default"
	if hasLark {
		if larkAccountID > 0 {
			accountScope = strconv.Itoa(larkAccountID)
		} else {
			// Legacy Lark rows with zero AccountID belong to primary account 1.
			accountScope = "1"
		}
	}
	src := strings.TrimSpace(source)
	switch {
	case hasLark && !hasConnector && strings.TrimSpace(larkFeedID) != "":
		conn = cmp.Or(src, "lark")
		target = strings.TrimSpace(larkFeedID)
		if larkIsTopic || larkThreadKind == "topic" || larkThreadKind == "thread" {
			thread = strings.TrimSpace(larkReplyTo)
		}
		return accountScope, kind, conn, target, thread, true
	case hasConnector && src != "":
		conn = src
		if src == "larkcli" && messageTarget != nil {
			target = strings.TrimSpace(messageTarget(connThread))
		} else if src == migratedConnectorID && larkChatFeed != nil {
			if feed, matched := larkChatFeed(connThread); matched {
				target = strings.TrimSpace(feed)
			}
		}
		if target == "" {
			for _, tag := range connTags {
				if tag.Key == connector.TagChat && strings.TrimSpace(tag.Value) != "" {
					target = strings.TrimSpace(tag.Value)
					break
				}
			}
		}
		if target == "" && IsConnectorChatKind(itemKind) {
			target = strings.TrimSpace(connThread)
		}
		if target == "" {
			return "", "", "", "", "", false
		}
		if _, after, found := strings.Cut(connThread, ":thread:"); found {
			topic, _, _ := strings.Cut(after, ":")
			thread = strings.TrimSpace(topic)
		}
		return accountScope, kind, conn, target, thread, true
	default:
		return "", "", "", "", "", false
	}
}

// ExtractSettleConversation resolves the connector and thread used by settleInbox for a Lark item.
func ExtractSettleConversation(
	hasLark bool,
	hasGroup bool,
	groupConnector, groupThread string,
	source, migratedConnectorID string,
	hasConnector bool,
	larkIsGroup bool,
	itemKind, larkFeedID, migratedThread string,
) (connectorID, thread string, ok bool) {
	if !hasLark {
		return "", "", false
	}
	if hasGroup {
		if groupConnector == "" || groupThread == "" {
			return "", "", false
		}
		return groupConnector, groupThread, true
	}
	if source != migratedConnectorID || hasConnector || larkIsGroup ||
		itemKind == "group" || itemKind == "mention" || itemKind == "bot" || larkFeedID == "" {
		return "", "", false
	}
	return migratedConnectorID, migratedThread, migratedThread != ""
}

// ComputeMailTargetVersion hashes a mail target payload and returns its latest UID and version digest.
func ComputeMailTargetVersion(mail any, uids []uint32) (uint32, string, bool) {
	if len(uids) == 0 {
		return 0, "", false
	}
	raw, _ := json.Marshal(mail)
	sum := sha256.Sum256(raw)
	return uids[len(uids)-1], hex.EncodeToString(sum[:]), true
}

// ComputeReplyTargetHash computes the deterministic SHA-256 fingerprint of a reply suggestion's
// recipient and source position (used by suggestionReplyTarget).
func ComputeReplyTargetHash(
	source, account, kind, last, thread, replyTo, threadKind string,
	canReply bool,
	mail any,
	doc any,
	docURL, docLink, docType string,
) string {
	raw, _ := json.Marshal(struct {
		Source, Account, Kind, Last, Thread, ReplyTo, ThreadKind string
		CanReply                                                 bool
		Mail                                                     any
		Doc                                                      any
		DocURL, DocLink, DocType                                 string
	}{
		Source: source, Account: account, Kind: kind, Last: last, Thread: thread,
		ReplyTo: replyTo, ThreadKind: threadKind, CanReply: canReply,
		Mail: mail, Doc: doc, DocURL: docURL, DocLink: docLink, DocType: docType,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// EvaluateSendFactSettlement evaluates one delivered verified send fact against an Inbox item
// using the shared D1 pure predicate supervisepure.SendSettlesItem.
func EvaluateSendFactSettlement(
	fact supervisepure.SendFactView,
	itemID string,
	open bool,
	itemKind connectorwire.TargetKind,
	hasSuggestion bool,
	suggestionKind string,
	suggestionVersion int,
	replaceableReplyDraft bool,
	userEditedDraft bool,
	draftSeq int64,
	draftSeqKnown bool,
	draftAt time.Time,
	handlingAgent bool,
	waitingOnOwner bool,
	itemUpdatedAt, itemArrivedAt time.Time,
	itemLast string,
	uniqueActiveDMItem bool,
	itemMessageIDs []string,
) supervisepure.SendSettlementDecision {
	newerInbound := !fact.At().IsZero() &&
		(itemUpdatedAt.After(fact.At()) || (!itemArrivedAt.IsZero() && itemArrivedAt.After(fact.At())))
	attributable := strings.TrimSpace(itemLast) != "" &&
		(fact.ReplyTo() == "" || slices.Contains(itemMessageIDs, fact.ReplyTo()))
	itemView := supervisepure.NewInboxSettlementView(
		itemID, open, itemKind, hasSuggestion, suggestionKind, suggestionVersion,
		replaceableReplyDraft, userEditedDraft, false, false,
		draftSeq, draftSeqKnown, handlingAgent, waitingOnOwner, newerInbound,
		uniqueActiveDMItem, attributable, itemMessageIDs,
	).WithDraftAt(draftAt)
	return supervisepure.SendSettlesItem(fact, itemView)
}

// SelectInboxOutboundOption validates that selected matches an enabled prepared option and,
// when expectedIdentity is non-empty, that its identity has not drifted.
func SelectInboxOutboundOption(opts []assistantwire.InboxOutboundOption, selected proto.SenderKey, expectedIdentity string, errInvalid, errChanged error) (assistantwire.InboxOutboundOption, error) {
	for i := range opts {
		if opts[i].Key != selected {
			continue
		}
		if opts[i].Disabled {
			return assistantwire.InboxOutboundOption{}, errInvalid
		}
		if expectedIdentity != "" && string(opts[i].Identity) != expectedIdentity {
			return assistantwire.InboxOutboundOption{}, errChanged
		}
		return opts[i], nil
	}
	return assistantwire.InboxOutboundOption{}, errInvalid
}
