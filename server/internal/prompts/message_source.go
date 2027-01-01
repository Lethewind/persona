package prompts

import (
	"encoding/json"
	"html"
	"strings"

	"github.com/google/uuid"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

var sourceKindRe = lazyre.New(`\bkind="message-source"`)
var sideConversationContextRe = lazyre.New(`<persona-context\b[^>]*\bkind\s*=\s*["']side-conversation["'][^>]*>`)
var sideConversationMarkerRe = lazyre.New(`<persona-side-conversation\s*/>`)
var relayTitleRe = lazyre.New(`\btitle="来自对话「(.*?)」"`)

// relayBodyRe is the relay template's own sentence, exactly (assistant/relay.md). Two slots of it are open, because
// the template fills both from its caller and the rest of the sentence already says what the text is:
//
//   - the product word: a relay written before the cutover names the product as it was called then (#22100);
//   - the tool that sent it: every card and notice Persona delivers through the same envelope names its own tool
//     there (agent_question, confirm_outbound, ask_answer…), and only conversation_send and conversation_new were
//     read (#22266). An unread envelope has no provenance at all and read as the owner's own words.
//
// Everything else stays exact — both lines verbatim, and ParseRelaySource holds the two conversation ids to being
// the same one — so words a model wrote into its text cannot pass for a relay.
var relayBodyRe = lazyre.New(`^这条消息不是用户本人发的，是 (?:Persona|` + compat.ProductName + `) 的另一段对话（([^\s（）]+)）用 ([a-z][a-z0-9_]*) 发来的，第 ([0-9]+) 跳（最多 ([0-9]+) 跳）。\n按里面说的做。要把结果告诉那段对话就用 conversation_send 发回 ([^\s；]+)；只是确认收到就不要回，免得两段对话来回发。$`) // i18n-ignore: the exact template the conversations hold

type messageSourceMetadata struct {
	proto.MessageSource
	Author  string `json:"author,omitempty"`
	RelayID string `json:"relay_id,omitempty"`
}

// ShareInputText carries an opaque delivery tag in the existing owner envelope.
// It grants no authority. Only the manager can match it to a receipt.
func ShareInputText(text string, tag devicewire.ShareInputTag) string {
	return messageSourceText(text, struct {
		Author string                   `json:"author"`
		Tag    devicewire.ShareInputTag `json:"share_input"`
	}{"user", tag})
}

// CutShareInputTag accepts only a leading, canonical owner envelope. A quoted
// block or an unrelated source must never be treated as a delivery tag.
func CutShareInputTag(text string) (string, devicewire.ShareInputTag) {
	if !strings.Contains(text, `"share_input"`) {
		return text, ""
	}
	blocks, _ := compat.FindLeadingContextBlocks(text)
	for _, b := range blocks {
		if !sourceKindRe.MatchString(b.Attrs()) {
			continue
		}
		var meta struct {
			Tag devicewire.ShareInputTag `json:"share_input"`
		}
		if json.Unmarshal([]byte(text[b.OpenEnd():b.CloseAt()]), &meta) == nil && meta.Tag.Valid() &&
			text[b.Start():b.End()] == strings.TrimSpace(ShareInputText("", meta.Tag)) {
			return text[:b.Start()] + strings.TrimPrefix(text[b.End():], "\n"), meta.Tag
		}
		break
	}
	return text, ""
}

// MessageSourceText persists provenance in the native transcript, not a short-lived
// echo cache. JSON's HTML escaping prevents a title from closing the context block.
func MessageSourceText(text string, source *proto.MessageSource) string {
	if source == nil || source.Kind == "" {
		return text
	}
	if existing, found := sourceMetadata(text); found && existing != nil && *existing == *source {
		return text
	}
	return messageSourceText(text, source)
}

// RelayMessageText keeps a context-only relay identifiable when the transcript reader drops its context.
func RelayMessageText(text string, source *proto.MessageSource, id string) string {
	meta := messageSourceMetadata{RelayID: id}
	if source != nil {
		meta.MessageSource = *source
	}
	return messageSourceText(text, meta)
}

// RelayMessageID reads the id saved by RelayMessageText. The owner's provenance block takes precedence.
func RelayMessageID(text string) string {
	meta, _ := readSourceMetadata(text)
	if meta.Author == "user" {
		return ""
	}
	return meta.RelayID
}

func messageSourceText(text string, metadata any) string {
	b, err := json.Marshal(metadata)
	if err != nil {
		panic(err) // only fixed metadata structs are rendered
	}
	return render("shared/message_source", struct{ Metadata, Text string }{string(b), text})
}

// sourceMetadata returns the first leading provenance block, even if it says the
// author is the user. That sentinel prevents nested, user-pasted blocks impersonating
// an automated sender before client_msg_id arrives or on a user-started conversation.
func sourceMetadata(text string) (source *proto.MessageSource, found bool) {
	meta, found := readSourceMetadata(text)
	if meta.Author == "user" || meta.Kind == "" {
		return nil, found
	}
	return new(meta.MessageSource), true // not &meta.MessageSource: that allocates meta for texts without a source too
}

func readSourceMetadata(text string) (messageSourceMetadata, bool) {
	blocks, _ := compat.FindLeadingContextBlocks(text)
	for _, b := range blocks {
		if sourceKindRe.MatchString(b.Attrs()) {
			var meta messageSourceMetadata
			if json.Unmarshal([]byte(strings.TrimSpace(text[b.OpenEnd():b.CloseAt()])), &meta) != nil {
				return messageSourceMetadata{}, true // malformed explicit metadata must not become a guessed source
			}
			return meta, true
		}
	}
	return messageSourceMetadata{}, false
}

// ProtectUserMessage retains the user's words verbatim but marks suspicious pasted
// templates as theirs. Ordinary input needs no wrapper; client_msg_id protects it too.
func ProtectUserMessage(text string) string {
	if UserAuthoredContext(text) {
		return text
	}
	_, metadata := sourceMetadata(text)
	if metadata || ParseRelaySource(text) != nil || ParseInjected(text) != nil ||
		AutomatedDeliverySource(text) != nil {
		return messageSourceText(text, struct {
			Author string `json:"author"`
		}{"user"})
	}
	return text
}

// IsSideConversation reports whether text carries the wrapping of RenderSideConversation
// (prompts/assistant/side_conversation.md): a separate agent_send request to a tasked
// Agent, which must never be treated as the owner answering that task's pending decision.
// Both the typed persona-context block and the standalone marker are accepted, matching
// the template and the legacy envelope kept in done tests.
func IsSideConversation(text string) bool {
	return sideConversationContextRe.MatchString(text) || sideConversationMarkerRe.MatchString(text)
}

// SentSource is the source of words one of Persona's conversations sends an Agent itself: agent_send, an interrupt's
// next instruction, the owner's words a task card routes, a task's first prompt. A side conversation's when text
// carries RenderSideConversation's wrapping, else another conversation's (conversation may be empty when the sender
// is not one conversation). The block MessageSourceText makes of it tells the Agent's computer the line is not the
// owner typing there (docs/assistant/owner-utterances.md), as an A2A delivery's does. nil for a slash command (/exit,
// /compact…): a block in front would stop the runtime reading it as one, and a command is no one's words anyway.
func SentSource(conversation, text string) *proto.MessageSource {
	if strings.HasPrefix(strings.TrimSpace(text), "/") {
		return nil
	}
	if IsSideConversation(text) {
		return &proto.MessageSource{Kind: proto.SourceSideConversation, ConversationID: conversation}
	}
	return &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: conversation}
}

// TaskInputSource is the source of words the manager sends a task's Agent on the task's own route (a rework, an
// auto-review's rework, an event or a topic follow-up delivered to it): SentSource, as for agent_send. A text that
// already says who it is from (its own source block, an extension's event, a Persona injection) is left as it is, so
// nil then, as for a command: putting another source in front would hide its own.
func TaskInputSource(conversation, text string) *proto.MessageSource {
	if ItemSource(proto.Item{Role: "user", Kind: proto.KindText, Text: text}) != nil || ParseInjected(text) != nil {
		return nil
	}
	return SentSource(conversation, text)
}

// ParseRelaySource recognizes only the complete canonical relay context, whichever of Persona's tools sent it
// (relayBodyRe). A title, an emoji, or ordinary words alone never establish conversation provenance.
func ParseRelaySource(text string) *proto.MessageSource {
	blocks, _ := compat.FindLeadingContextBlocks(text)
	for _, b := range blocks {
		title := relayTitleRe.FindStringSubmatch(b.Attrs())
		body := relayBodyRe.FindStringSubmatch(strings.TrimSpace(text[b.OpenEnd():b.CloseAt()]))
		if title != nil && strings.Contains(b.Attrs(), `kind="context"`) && body != nil && body[1] == body[5] {
			return &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: body[1], Title: html.UnescapeString(title[1])}
		}
	}
	return nil
}

var relayQuoteRe = lazyre.New(`^\s*kind="owner-request"\s+message_id="([^"]*)"\s*$`)

// ParseRelayQuoteID is the id of the owner's message a relay carries (assistant/relay.md, RelayQuote): only a quote
// block that directly follows the canonical relay context counts, so words the sending model wrote into its text
// can't pass for one. "" when there is none.
func ParseRelayQuoteID(text string) string {
	blocks, _ := compat.FindLeadingContextBlocks(text)
	relay := false
	for _, b := range blocks {
		if relay {
			if q := relayQuoteRe.FindStringSubmatch(b.Attrs()); q != nil {
				return html.UnescapeString(q[1])
			}
			return ""
		}
		relay = ParseRelaySource(text[b.Start():b.End()]) != nil
	}
	return ""
}

// ItemSource prefers explicit fields, then persisted provenance, then existing
// injected metadata and exact legacy templates. App messages with IDs accept
// only provenance from a manager-assigned delivery, never from what the text
// quotes. Item.From is a name.
func ItemSource(it proto.Item) *proto.MessageSource {
	if it.Source != nil && it.Source.Kind != "" {
		return it.Source
	}
	inferText := it.Role == "user" && it.Kind == proto.KindText && it.ClientMsgID == "" && it.From == ""
	if it.Role == "user" && it.Kind == proto.KindText && it.From == "" && strings.HasPrefix(it.ClientMsgID, proto.A2ADeliveryPrefix) && RelayMessageID(it.Text) == it.ClientMsgID {
		// A2A's envelope binds the persisted source to the delivery ID. The
		// owner-authored sentinel blocks a pasted envelope from qualifying.
		if source, found := sourceMetadata(it.Text); found && source != nil && source.Kind == proto.SourceConversation {
			return source
		}
	}
	if it.Role == "user" && it.Kind == proto.KindText && it.From == "" && strings.HasPrefix(it.ClientMsgID, proto.SegmentOnceIDPrefix+"relay-") {
		// A logical segment can keep the delivery ID and the on-disk provenance even when the runtime does not echo Source.
		// When the text carries an embedded relay_id, bind it to ClientMsgID so mismatched deliveries cannot spoof SourceSupervision.
		relayID := RelayMessageID(it.Text)
		if relayID == "" || it.ClientMsgID == proto.SegmentOnceIDPrefix+relayID {
			if source, _ := sourceMetadata(it.Text); source != nil && (source.Kind == proto.SourceSupervision ||
				relayID != "" && (source.Kind == proto.SourceNotice && source.OwnerSubscribed || source.Kind == proto.SourceReaction && string(source.ReactionID) == relayID)) {
				return source
			}
		}
	}
	if inferText {
		if source, found := sourceMetadata(it.Text); found {
			if source != nil && source.Kind == proto.SourceReaction {
				if id := RelayMessageID(it.Text); id != "" && id != string(source.ReactionID) {
					return nil
				}
			}
			return source
		}
	}
	if source := proto.SourceFromInjected(it.Injected); source != nil {
		return source
	}
	if !inferText {
		return legacyNoticeSource(it)
	}
	if source := AutomatedDeliverySource(it.Text); source != nil {
		return source
	}
	if source := ParseRelaySource(it.Text); source != nil {
		return source
	}
	if extName, _, ok := parseExtensionEventFromItem(it.Text); ok {
		return &proto.MessageSource{Kind: proto.SourceExtension, Title: extName}
	}
	return proto.SourceFromInjected(ParseInjected(it.Text))
}

// StructuredItemSource returns only structured provenance carried on it.Source or in a verified leading
// <persona-context kind="message-source"> JSON envelope, honoring the owner-authored sentinel and delivery-ID bindings.
// Unlike ItemSource, it never falls back to matching prose templates or body text heuristics.
func StructuredItemSource(it proto.Item) *proto.MessageSource {
	if it.Source != nil && it.Source.Kind != "" {
		return it.Source
	}
	if it.Role != "user" || it.Kind != proto.KindText || it.From != "" {
		return nil
	}
	if strings.HasPrefix(it.ClientMsgID, proto.A2ADeliveryPrefix) && RelayMessageID(it.Text) == it.ClientMsgID {
		if source, found := sourceMetadata(it.Text); found && source != nil && source.Kind == proto.SourceConversation {
			return source
		}
		return nil
	}
	if strings.HasPrefix(it.ClientMsgID, proto.SegmentOnceIDPrefix+"relay-") {
		relayID := RelayMessageID(it.Text)
		if source, _ := sourceMetadata(it.Text); source != nil {
			if relayID == "" {
				if source.Kind == proto.SourceSupervision {
					return source
				}
				return nil
			}
			if it.ClientMsgID == proto.SegmentOnceIDPrefix+relayID {
				switch source.Kind {
				case proto.SourceSupervision, proto.SourceConversation, proto.SourceExtension, proto.SourceNotice:
					return source
				case proto.SourceReaction:
					if string(source.ReactionID) == relayID {
						return source
					}
				}
			}
		}
		return nil
	}
	if strings.HasPrefix(it.ClientMsgID, proto.SegmentOnceIDPrefix+"sched-") {
		relayID := RelayMessageID(it.Text)
		if relayID == "" || it.ClientMsgID == proto.SegmentOnceIDPrefix+relayID {
			if source, _ := sourceMetadata(it.Text); source != nil {
				switch source.Kind {
				case proto.SourcePatrol, proto.SourceFollowup, proto.SourceScheduledTask:
					return source
				}
			}
		}
		return nil
	}
	if it.ClientMsgID == "" {
		if source, found := sourceMetadata(it.Text); found {
			if source != nil && source.Kind == proto.SourceReaction {
				if id := RelayMessageID(it.Text); id != "" && id != string(source.ReactionID) {
					return nil
				}
			}
			return source
		}
	}
	return nil
}

// DeliveredSource is the provenance a message's text carries in front of it when Persona delivered it for someone
// else (#22046): a message-source block that is not the owner's mark, or the canonical relay envelope. Unlike ItemSource
// it reads no ids and none of Persona's templates (a message the owner wrote that merely looks like one stays theirs),
// and it trusts the text: use it only where the owner's messages are protected (ProtectUserMessage), as in the
// assistant's own conversations. nil for the owner's words.
func DeliveredSource(text string) *proto.MessageSource {
	if source, found := sourceMetadata(text); found {
		return source // the owner's mark, or malformed metadata: no guessed source either way
	}
	return ParseRelaySource(text)
}

// UserAuthoredContext marks a protected user message for other legacy classifiers.
func UserAuthoredContext(text string) bool {
	source, found := sourceMetadata(text)
	return found && source == nil
}

// WaitWakeClientIDPrefix is the client_msg_id prefix every wait-until wake keeps
// (taskapp.AgentWaitMessageID): it survives localization of the wake text.
const WaitWakeClientIDPrefix = "wait-until:"

// legacyNoticeSource is the source of a notice the manager sent before it recorded one, told by the client_msg_id the
// manager gave it. An app's message to a task's Agent has an id too and no author=user mark, so the text alone proves
// nothing: the owner may be quoting a notice.
func legacyNoticeSource(it proto.Item) *proto.MessageSource {
	if it.Role != "user" || it.Kind != proto.KindText || it.From != "" || UserAuthoredContext(it.Text) {
		return nil
	}
	if strings.HasPrefix(it.ClientMsgID, WaitWakeClientIDPrefix) {
		return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Wait until"} // whatever language the wake is in
	}
	if !managerDerivedID(it.ClientMsgID) {
		return nil
	}
	// Some transcripts retain the source block but drop the structured field.
	// Only manager-derived IDs qualify. An app send can quote the entire update.
	if src, found := sourceMetadata(it.Text); found {
		if src != nil && src.Kind == proto.SourceNotice && src.Title == "Inbox" {
			return src
		}
		return nil
	}
	// Older scoped deliveries bound the event to the same ID in the transcript.
	if strings.HasPrefix(it.Text, "<persona_inbox_event>"+it.ClientMsgID+"</persona_inbox_event>") {
		return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Inbox"}
	}
	return AutomatedDeliverySource(it.Text)
}

// managerDerivedID reports whether id is a name-derived UUID (version 5), which the manager gives a forwarded Inbox
// event and a PR event so that a retry keeps its id (assistant's namedClientID). The apps' ids are random (version 4).
func managerDerivedID(id string) bool {
	u, err := uuid.Parse(id)
	return err == nil && len(id) == 36 && u.Version() == 5
}

// AutomatedDeliverySource recognizes the hub's own notices delivered into a task Agent's
// conversation when the send predates a MessageSource block (older manager builds, queued
// retries, wait-until and PR-event wakes, forwarded Inbox events). It reads the text only, so
// for a message with a client_msg_id or a sender's name use ItemSource. It is a compatibility
// fallback for the manager send path; a message the owner's own app pasted carries the
// author=user sentinel and stays owner-authored. The title distinguishes the notice while the
// kind stays SourceNotice, matching the Inbox processing source.
func AutomatedDeliverySource(text string) *proto.MessageSource {
	if UserAuthoredContext(text) {
		return nil
	}
	head := strings.TrimSpace(text)
	switch {
	case strings.HasPrefix(head, "<persona-untrusted-inbox-event>"):
		return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Inbox"}
	case strings.HasPrefix(head, "[Persona wait_until — automated hub notification, not a user instruction]"):
		return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Wait until"}
	case strings.HasPrefix(head, "[Persona PR Event — automated hub notification, not a user instruction]"):
		return &proto.MessageSource{Kind: proto.SourceNotice, Title: "PR event"}
	case strings.HasPrefix(head, "[Node recovery]"):
		// The manager's node-recovery sweep wakes a task's Agent after a long outage; it is a system delivery,
		// not the owner answering a pending decision (taskapp.FormatRecoveryWakeMessage).
		return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Node recovery"}
	// Older deploy_skipped wakes were localized without the English header; match the three
	// shipped locales by their fixed first sentence. i18n-ignore: these are hub-rendered data.
	case strings.HasPrefix(head, "Local deployment skipped the commit you were waiting for."):
		return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Wait until"}
	case strings.HasPrefix(head, "本机部署跳过了你在等的提交。"):
		return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Wait until"}
	case strings.HasPrefix(head, "待機していたコミットがローカルデプロイでスキップされました。"):
		return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Wait until"}
	default:
		return nil
	}
}
