package assistantwire

import (
	"encoding/json"
	"errors"
	"iter"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/mailwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The inbox (docs/assistant/inbox.md) is the manager's: the items and their state (admission, triage, events, mutes, done,
// the AI twin, translations) and the /api/v1/inbox… routes, which the hub relays like Routes. The sources are the
// extension manager's (internal/extmgr, in the manager's process): it reads them when a round is due (its poll, a
// connector's changed, InboxCollect) and hands what it read over (MethodInboxCollected); what the inbox does with a
// source (its config, a mail body, a reply, a connector's group tools…) it asks the extension manager for on AppInbox.
// Neither way goes through the hub. These are the shapes, in their own file so the other moves merge apart.

// InboxRoutes are the inbox's routes (net/http patterns), the translation's with them (it is the manager's too): the hub
// relays the apps' requests on them to the manager as http.request, like Routes. The assistant registers exactly Routes
// and these (assistant.TestRoutesAreTheWireOnes).
var InboxRoutes = []string{
	"GET /api/v1/inbox",
	"GET /api/v1/inbox/done",
	"GET /api/v1/inbox/done/days",
	"GET /api/v1/inbox/scopes",
	"GET /api/v1/inbox/sources",
	"GET /api/v1/inbox/{id}",
	"GET /api/v1/inbox/{id}/senders",
	"POST /api/v1/inbox/{id}/done",
	"POST /api/v1/inbox/{id}/draft",
	"POST /api/v1/inbox/{id}/draft-agent",
	"POST /api/v1/inbox/{id}/reply",
	"POST /api/v1/inbox/{id}/retry",
	"POST /api/v1/inbox/{id}/suggestion",
	"POST /api/v1/inbox/{id}/handoff",
	RouteQueueInboxHandoff,
	"POST /api/v1/inbox/{id}/task-link/recheck",
	"POST /api/v1/inbox/{id}/doc/status",
	"PUT /api/v1/inbox/{id}/parent",
	"PUT /api/v1/inbox/{id}/folder",
	"GET /api/v1/inbox/folders",
	"PUT /api/v1/inbox/folders",
	"GET /api/v1/inbox/tree/{kind}/{id...}",
	"POST /api/v1/inbox/refresh",
	"POST /api/v1/inbox/done",
	"POST /api/v1/inbox/bulk",
	"POST /api/v1/inbox/merge",
	"POST /api/v1/inbox/merge/undo",
	"GET /api/v1/inbox/groups",
	"POST /api/v1/inbox/todo",
	"POST /api/v1/inbox/todo/undo",
	"GET /api/v1/inbox/mutes",
	"POST /api/v1/inbox/mutes",
	"DELETE /api/v1/inbox/mutes/{id}",
	"GET /api/v1/inbox/policies",
	"POST /api/v1/inbox/policies",
	"PATCH /api/v1/inbox/policies/{id}",
	"DELETE /api/v1/inbox/policies/{id}",
	"POST /api/v1/translate",
	"POST /api/v1/translate/message",
	"POST /api/v1/translate/mail",
}

// What the extension manager asks of the manager about the inbox, and what the manager tells it (EventInboxChanged).
const (
	// MethodInboxCollected: InboxRound → {}: what one collection read of the sources. The manager makes items of it
	// (and triages, relates, files…) before it answers what it does at once; the rest goes on in its background. A
	// round older than one it applied is dropped; while it could not read what it keeps it refuses the round
	// (CodeInboxUnavailable) and the extension manager hands it again.
	MethodInboxCollected = "inbox.collected"
	// MethodInboxTwinChanged: a saved AI twin switch invalidates the configuration cache and wakes the assistant.
	MethodInboxTwinChanged = "inbox.twin_changed"
	// MethodInboxItem: {id} → {item, ok}: one item as it is stored (JSON), for an extension's inbox_item slot.
	MethodInboxItem = "inbox.item"
	// MethodInboxForget: {source} → {deleted}: the user deleted a source's data; its items go too.
	MethodInboxForget = "inbox.forget"
	// MethodInboxRepoMutes: InboxRepoMutes → {repos}: a source's muted repositories (GitHub's settings page lists and
	// sets them as its muted_repos); with set, they become the source's repository mutes first (add: added to them).
	MethodInboxRepoMutes = "inbox.repo_mutes"
	// MethodInboxMutes: {source?} → {mutes: [InboxMute]}: the mutes, one source's when source is set, for the Inbox
	// Sources pages (#5278).
	MethodInboxMutes = "inbox.mutes"
	// MethodInboxUnmute: {id} → {}: the user unmuted one on those pages; what it filed stays done.
	MethodInboxUnmute = "inbox.unmute"
	// MethodInboxPost: {on?} → {on}: whether the assistant may put its conversations into the Inbox (#6430, the Inbox
	// Sources page's "Assistant" switch); with on, it is set first.
	MethodInboxPost = "inbox.post"
	// MethodInboxTriagePreview: InboxTriagePreview → {verdicts: [InboxTriageVerdict]}: the triage model tries a
	// subscription's dry-run items as the Inbox would be handed them, one verdict each, at the user's request on the
	// pages. Nothing is kept: no item, no triage state.
	MethodInboxTriagePreview = "inbox.triage_preview"

	// EventInboxChanged (the manager tells the extension manager, one way): InboxChanged.
	EventInboxChanged = "inbox.changed"
	// EventInboxNeedsYou (the manager tells the hub, one way): InboxNeedsYou, after each handshake and whenever the
	// inbox changes. The hub keeps the number for the roster (GET /api/v1/managers inbox_needs_you) and reads nothing
	// else of the inbox; a hub from before it drops the event.
	EventInboxNeedsYou = "inbox.needs_you"
)

// The manager asks the extension manager about the inbox's sources (AppInbox).
const (
	// InboxCollect: InboxCollectRequest → {}: collect now (a pull to refresh), or replay only explicit Lark messages.
	// The extension manager hands the result over (MethodInboxCollected) before it answers.
	InboxCollect = "inbox.collect"
	// InboxKick: {} → {}: a round soon (the triage got through a round with more to sort).
	InboxKick = "inbox.kick"
	// InboxConfigMethod: {} → InboxConfig.
	InboxConfigMethod = "inbox.config"
	// InboxMessagePolicy: {} → {sender_identity: true}. Preflight before using a
	// sender override, so an older extension manager cannot silently ignore it.
	InboxMessagePolicy = "inbox.message_policy"
	// InboxChatTitle: InboxChatTitleParams → InboxChatTitleResult: best-effort read-only lookup
	// of a chat's display name for outbound approval cards.
	InboxChatTitle = "inbox.chat_title"
	// InboxMessageChat: InboxMessageChatParams → InboxMessageChatResult: strict read-only lookup
	// of the owning chat for a replied-to message before allowing a standing-grant bot group reply.
	InboxMessageChat = "inbox.message_chat"
	// InboxThreadPage: InboxThreadPageParams → connectorwire.ThreadPage: the newest messages of an enabled
	// connector's thread, read-only and without media, for a follow-up that waits for a reply in a chat.
	InboxThreadPage = "inbox.thread_page"
	// InboxOutboundPrepare: InboxOutboundPrepareParams → InboxOutboundPrepareResult:
	// concurrent read-only preflight across enabled connectors declaring CapOutboundSend.
	InboxOutboundPrepare = "inbox.outbound_prepare"
	// InboxOutboundSend: InboxOutboundSendParams → InboxOutboundSendResult:
	// dispatch an approved outbound send to a single explicitly chosen connector and option.
	InboxOutboundSend = "inbox.outbound_send"
	// InboxMailBody: InboxMailRef → InboxMailMessage: a mail read in full (peeked: it stays unread).
	InboxMailBody = "inbox.mail_body"
	// InboxMailFlags: InboxMailFlagsAsk → InboxMailFlags: which of a mailbox's mails are still there, read or not (a mail
	// item's mail off the account's latest page, #5993); at most InboxMailFlagsMost UIDs, peeked (nothing is marked).
	InboxMailFlagsMethod = "inbox.mail_flags"
	// InboxReplyMail: {account_id, uid, mailbox, text, send_id} → InboxSent: the reply to that mail, sent from the
	// account that got it.
	InboxReplyMail = "inbox.reply_mail"
	// InboxReply: {source, reply: connectorwire.InboxReply, send_id} → InboxSent: a reply (or a document's status moves)
	// through a connector (the source's, or the plugin's that took Feishu over).
	InboxReply = "inbox.reply"
	// InboxSettle: {source, threads} → {over: {thread: why}}: the connector's open threads its rules now leave out.
	InboxSettle = "inbox.settle"
	// InboxGroupTool: {source, call: connectorwire.GroupToolCall} → {result}: one of the connector's tools for relating a
	// batch, its answer cut for the model; the connector's coded refusal (unknown_method…) comes back as it is.
	InboxGroupTool = "inbox.group_tool"
	// InboxGroupFallback: {source, fallback: connectorwire.GroupFallback} → connectorwire.GroupFallbackResult.
	InboxGroupFallback = "inbox.group_fallback"
	// InboxGroupAppend: {source, append: connectorwire.GroupAppend, append_id} → {thing: connectorwire.InboxThing}: the same
	// append_id again (the answer lost on the way) is answered from what the connector said, not sent again.
	InboxGroupAppend = "inbox.group_append"
)

// InboxCollectRequest keeps an explicit Lark recovery separate from a full
// refresh: a malformed or failed replay must never fall back to reading history.
type InboxCollectRequest struct {
	Round      string           `json:"round,omitempty"`
	LarkReplay *InboxLarkReplay `json:"lark_replay,omitempty"`
}

// InboxReplayChatID identifies the source chat selected for recovery.
type InboxReplayChatID string

// InboxReplayMessageIDs holds the exact source messages selected for recovery.
type InboxReplayMessageIDs []string

// InboxLarkReplay selects source records, not client-supplied message bodies.
// Search is bounded to one chat, one hour and ten exact message IDs.
type InboxLarkReplay struct {
	ChatID     InboxReplayChatID     `json:"chat_id"`
	Start      string                `json:"start"`
	End        string                `json:"end"`
	MessageIDs InboxReplayMessageIDs `json:"message_ids"`
}

// TranslateLanguages are the languages translated into (BCP 47, as the apps' language detection names them; a
// device's translation targets are among them), with their names for the model.
var TranslateLanguages = map[string]string{
	"zh-Hans": "简体中文", "zh-Hant": "繁體中文", "en": "English", "ja": "日本語", "ko": "한국어",
	"fr": "Français", "de": "Deutsch", "es": "Español", "ru": "Русский", "pt": "Português",
}

// InboxSent is a reply's answer: Already, it had gone out before under the same send_id (a retry after the answer was
// lost, the bus dropping or the manager restarting): nothing was sent again. The extension manager keeps the send ids
// (sent_messages) for good.
type InboxSent struct {
	Already    bool   `json:"already,omitempty"`
	MessageRef string `json:"message_ref,omitempty"`
}

// InboxDraftSent rides on a reply (InboxReply's and InboxReplyMail's "draft") that sends, with the default sender, a
// model's draft (#28305): a suggestion the owner confirmed, a task's message card, or a draft POST /draft handed the
// composer. The extension manager then keeps the send in the sent-as-user ledger, as the audited sends are. Absent for
// every other reply; an older extension manager ignores it and keeps no row, as before. Authored is model or
// model_edited, Surface where the draft was sent from (empty: a suggestion, as before the field), ToneCard the tone card
// the draft used and ToneCardVersion its version (0: not known), MachineID and SessionID the conversation that wrote it.
type InboxDraftSent struct {
	Authored        proto.SentAuthored    `json:"authored"`
	Surface         InboxDraftSurface     `json:"surface,omitempty"`
	ToneCard        proto.ToneCardID      `json:"tone_card,omitempty"`
	ToneCardVersion proto.ToneCardVersion `json:"tone_card_version,omitempty"`
	MachineID       wireids.MachineID     `json:"machine_id,omitempty"`
	SessionID       wireids.SessionID     `json:"session_id,omitempty"`
}

// InboxDraftSurface is where a model's draft that a reply sends with the default sender came from: the ledger row's
// let_through surface. A value from a newer manager that this build does not know stays as it came: Known is false.
type InboxDraftSurface string

const (
	InboxDraftSuggestion InboxDraftSurface = "inbox_suggestion" // the item's reply suggestion, confirmed
	InboxDraftTaskCard   InboxDraftSurface = "task_draft"       // a task's message card, sent from its conversation
	InboxDraftOnDemand   InboxDraftSurface = "inbox_draft"      // a draft POST /draft handed the composer, sent with "Send"
)

// Known says whether this build knows the value.
func (s InboxDraftSurface) Known() bool {
	return s == InboxDraftSuggestion || s == InboxDraftTaskCard || s == InboxDraftOnDemand
}

// InboxChatTitleParams requests a connector's read-only display name for Target.
type InboxChatTitleParams struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

// InboxChatTitleResult carries the resolved display name, or empty when unknown.
type InboxChatTitleResult struct {
	Title string `json:"title,omitempty"`
}

// InboxMessageChatParams requests a connector's strict read-only lookup of the
// chat that owns ReplyTo under Identity.
type InboxMessageChatParams struct {
	Source   string                         `json:"source"`
	Identity connectorwire.OutboundIdentity `json:"identity"`
	ReplyTo  string                         `json:"reply_to"`
}

// InboxMessageChatResult reports the owning chat of ReplyTo when positively
// verified (Found == true and Target != "").
type InboxMessageChatResult struct {
	Target string `json:"target,omitempty"`
	Found  bool   `json:"found,omitempty"`
}

// InboxThreadPageParams names a connector (Source) and one of its threads, as its Inbox items and its thread pages
// key them. Limit is at most connectorwire.ThreadMost; 0 asks for that many.
type InboxThreadPageParams struct {
	Source string `json:"source"`
	Thread string `json:"thread"`
	Limit  int    `json:"limit,omitempty"`
}

// InboxOutboundPrepareParams asks the extension manager to prepare outbound
// sender options across enabled CapOutboundSend connectors before showing an
// outbound approval card or sender picker.
type InboxOutboundPrepareParams struct {
	// IncludeGroupBot opts message_send into the paired bot when the CLI connector is absent.
	// Inbox replies and other callers keep their own sender sets.
	IncludeGroupBot bool                            `json:"include_group_bot,omitempty"`
	Connector       string                          `json:"connector,omitempty"`
	Channel         string                          `json:"channel"`
	Target          string                          `json:"target"`
	Text            string                          `json:"text"`
	Mentions        []connectorwire.OutboundMention `json:"mentions,omitempty"`
	DefaultIdentity connectorwire.OutboundIdentity  `json:"default_identity,omitempty"`
	ReplyTo         string                          `json:"reply_to,omitempty"`
	ReplyInThread   bool                            `json:"reply_in_thread,omitempty"`
	SourceAccount   string                          `json:"source_account,omitempty"`
}

// InboxOutboundOption is one connector-qualified, sanitized sender option
// returned by InboxOutboundPrepare. DispatchTarget is server-internal metadata
// binding the option to the exact target that prepared it (either the original
// target or a phase-2 canonical_target) and must never be trusted from clients.
type InboxOutboundOption struct {
	Key               proto.SenderKey                 `json:"key"`
	Connector         string                          `json:"connector"`
	OptionKey         string                          `json:"option_key"`
	Label             string                          `json:"label"`
	Detail            string                          `json:"detail,omitempty"`
	Identity          connectorwire.OutboundIdentity  `json:"identity"`
	ChatScope         connectorwire.OutboundChatScope `json:"chat_scope,omitempty"`
	DispatchTarget    string                          `json:"dispatch_target,omitempty"`
	ResolvedTarget    string                          `json:"resolved_target,omitempty"`
	ResolvedName      string                          `json:"resolved_name,omitempty"`
	Disabled          bool                            `json:"disabled,omitempty"`
	UnavailableReason string                          `json:"unavailable_reason,omitempty"`
	Hint              string                          `json:"hint,omitempty"`
}

// InboxOutboundPrepareResult is the deterministically ordered list of sender
// options aggregated across enabled CapOutboundSend connectors, plus an
// optional sanitized preview of the replied-to message verified in phase 1,
// all phase-1 sanitized canonical target aliases (so visibility checks remain
// fail-closed even when phase 2 is skipped or fails), and whether any enabled
// connector declared CapOutboundSend for the prepare request.
type InboxOutboundPrepareResult struct {
	Options            []InboxOutboundOption `json:"options,omitempty"`
	ReplyPreview       string                `json:"reply_preview,omitempty"`
	CanonicalTargets   []string              `json:"canonical_targets,omitempty"`
	HasCapOutboundSend bool                  `json:"has_cap_outbound_send,omitempty"`
}

// InboxSendersResponse is the strongly-typed response for
// GET /api/v1/inbox/{id}/senders: the sanitized outbound sender choices for an
// IM inbox item (empty for non-IM or non-replyable items) and the server-chosen
// default sender key, if any.
type InboxSendersResponse struct {
	Options       []proto.SenderOption `json:"options"`
	DefaultSender proto.SenderKey      `json:"default_sender,omitempty"`
}

// InboxOutboundSendParams dispatches an owner-approved outbound message to a
// single connector and sender option.
type InboxOutboundSendParams struct {
	Connector      string                          `json:"connector"`
	OptionKey      string                          `json:"option_key"`
	RequestKey     string                          `json:"request_key"`
	Channel        string                          `json:"channel"`
	Target         string                          `json:"target"`
	ResolvedTarget string                          `json:"resolved_target,omitempty"`
	Text           string                          `json:"text"`
	Mentions       []connectorwire.OutboundMention `json:"mentions,omitempty"`
	ReplyTo        string                          `json:"reply_to,omitempty"`
	ReplyInThread  bool                            `json:"reply_in_thread,omitempty"`
	AccountScope   string                          `json:"account_scope,omitempty"`
	ChatScope      connectorwire.OutboundChatScope `json:"chat_scope,omitempty"`
}

// InboxOutboundSendResult carries the single-channel delivery outcome and
// recall settlement metadata returned by the chosen connector.
type InboxOutboundSendResult struct {
	Outcome      connectorwire.OutboundOutcome `json:"outcome"`
	MessageRef   string                        `json:"message_ref,omitempty"`
	RecallAction string                        `json:"recall_action,omitempty"`
	Target       map[string]string             `json:"target,omitempty"`
	Reason       string                        `json:"reason,omitempty"`
}

// Error codes of the inbox on the bus.
const (
	// CodeInboxUnavailable: the inbox could not read what it keeps (the database did not answer): it takes nothing
	// and writes nothing until it can (its routes answer 503 with this code).
	CodeInboxUnavailable = "inbox_unavailable"
	// CodeInboxScopeUnavailable: the extension that offers an Inbox scope could not be asked what it covers (off,
	// restarting, too slow): GET /api/v1/inbox?scope answers 503 with this code and no list, and the apps keep what
	// they show.
	CodeInboxScopeUnavailable = "scope_unavailable"
	// CodeAssistantInDoubt: the hub's link to the manager dropped while a request was with it: it may have been done
	// (a reply may have gone out). The apps get it with delivered "unknown"; sending the same reply again is safe.
	CodeAssistantInDoubt = "assistant_in_doubt"
	// CodeInboxRefreshFailed: a pull to refresh could not collect the sources (the inbox.collect call failed): nothing
	// was read now and the list is as it was. POST /api/v1/inbox/refresh answers 502 with it; pulling again is safe.
	CodeInboxRefreshFailed = "inbox_refresh_failed"
)

// Why a reply to an inbox item did not go out (#9125): the extension manager's answer to inbox.reply and
// inbox.reply_mail, and the apps' code on POST /api/v1/inbox/{id}/reply and …/suggestion
// (docs/assistant/inbox.md "Send failures"). Each means nothing was sent; a send that may have gone out is
// CodeAssistantInDoubt instead. The message is a fixed sentence: never the source's own output.
const (
	// CodeInboxCannotReply: the item has no way to be answered through its source (a read-only document, a thread with
	// no chat to post to). Reply in the source's own app.
	CodeInboxCannotReply = "inbox_cannot_reply"
	// CodeInboxSourceUnavailable: the source's connector is switched off or missing, mail is not set up, or its program
	// is not installed or too old.
	CodeInboxSourceUnavailable = "inbox_source_unavailable"
	// CodeInboxSourceSignedOut: the source's account is not signed in, or its sign-in expired.
	CodeInboxSourceSignedOut = "inbox_source_signed_out"
	// CodeInboxSendDenied: the source refused the send: a missing permission, or the chat or message is gone or closed
	// to the sender.
	CodeInboxSendDenied   = "inbox_send_denied"
	CodeInboxBotNotInChat = "inbox_bot_not_in_chat"
	// CodeInboxSendRateLimited: the source is rate limited; data.retry_after is how many seconds, when it said.
	CodeInboxSendRateLimited = "inbox_send_rate_limited"
	// CodeInboxSendFailed: the source answered with another error.
	CodeInboxSendFailed = "inbox_send_failed"
	// CodeInboxSendUnrecorded: the once-only send record (sent_messages) could not be written, so nothing was tried.
	CodeInboxSendUnrecorded = "inbox_send_unrecorded"
	// CodeInboxReplyPolicyBlocked: inbox.reply_policy vetoed sending this reply suggestion; nothing was sent.
	CodeInboxReplyPolicyBlocked = "inbox_reply_policy_blocked"
)

// Reply policy routes (inbox.reply_policy, docs/assistant/inbox.md "Reply policy").
// The classifier outputs only a category; the server maps that category to one of these routes.
const (
	ReplyRouteOwnerDraft = "owner_draft"
	ReplyRouteBot        = "bot"
	ReplyRouteOwnerOnly  = "owner_only"
	ReplyRouteNoReply    = "no_reply"
)

// Rounds of InboxRound.Round.
const (
	RoundChats = "chats" // the Feishu chats only (a realtime event)
	RoundPoll  = "poll"  // every source but the slow ones
	RoundFull  = "full"  // mail too
)

// InboxRound is what one collection read: the sources it read (one that could not be read is not there and keeps
// what it had) and, on a full round, the mail. What the extension manager read while the manager could not take it
// comes with the next round that goes, merged in (a thread, an event, a mail as last read; what left a source's window
// meanwhile stays, within bounds).
type InboxRound struct {
	// Replay is an exact-message recovery, not a full source inventory or a
	// request to sweep unrelated Inbox state and background work.
	Replay bool `json:"replay,omitempty"`
	// Epoch names the extension manager's run and Seq orders its rounds in it: one older than a round applied is not
	// applied.
	Epoch   string        `json:"epoch,omitempty"`
	Seq     uint64        `json:"seq,omitempty"`
	Round   string        `json:"round"`
	Sources []InboxSource `json:"sources"`
	// Mail is the mail accounts read (nil: mail was not read this round, or the accounts could not be listed).
	Mail *InboxMailRead `json:"mail,omitempty"`
	// MailReadError is a failed account inventory, independent of any held pages.
	MailReadError connectorwire.SyncReadCode `json:"mail_read_error,omitempty"`
	// Names are the connectors the extension manager has now, by id (a source that is gone keeps no held-back count;
	// mutes are listed with these names).
	Names map[string]string `json:"names,omitempty"`
}

// InboxSource is one connector's things as a round read them. Things is empty for one that is switched off for the
// inbox, not signed in or waiting for the triage model (Off): it was read, and nothing of it waits.
type InboxSource struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Off  bool   `json:"off,omitempty"`
	// Extension: a plugin provides it (installed, or hub.json's; not a built-in one's): its new items are triaged
	// before they enter, and without a model and a fallback they wait.
	Extension bool `json:"extension,omitempty"`
	// Migrated: it took one of the hub's own connectors over (connectorwire.MigratableConnectors): its things with extra
	// keep the items' own blocks.
	Migrated bool `json:"migrated,omitempty"`
	// Group: it relates batches of new messages to events (group.tool, group.fallback); Meta: it writes the events'
	// meta itself (group.append), described by MetaDescription.
	Group           bool   `json:"group,omitempty"`
	Meta            bool   `json:"meta,omitempty"`
	MetaDescription string `json:"meta_description,omitempty"`
	// Settles: it closes open items its rules now leave out (InboxSettle).
	Settles bool `json:"settles,omitempty"`
	// Counts: its things' extra.count says how many messages a move brings (a subscription's row of several items,
	// #5671); another connector's is ignored there, and each move counts one.
	Counts bool `json:"counts,omitempty"`
	// Kinds are its kinds of things as it describes them, for the models.
	Kinds map[string]string `json:"kinds,omitempty"`
	// Via, ViaSource and Chats are a subscription's (#6222): the connector it reads and that source's name, for the AI
	// twin; and the knowledge-base chat of each thread it hands while its knowledge base is on, under its archive
	// (kb.ChatID(ID, chat)).
	Via       string                     `json:"via,omitempty"`
	ViaSource string                     `json:"via_source,omitempty"`
	Chats     map[string]string          `json:"chats,omitempty"`
	Things    []connectorwire.InboxThing `json:"things"`
	// ReadError: its Collect failed this round (Things is empty and means nothing; what it had stays): a short code,
	// never the error's text (ReadTimeout, ReadRateLimited, ReadFailed). The apps say which source is behind.
	ReadError string `json:"read_error,omitempty"`
}

// Why a source could not be read (InboxSource.ReadError, InboxMailFailed.ReadError).
const (
	ReadTimeout     = "timeout"
	ReadRateLimited = "rate_limited"
	ReadFailed      = "failed"
	// ReadLoginRefused: a mail account whose server refuses its login (mail settings show the account's error).
	ReadLoginRefused = "login_refused"
)

// InboxMailRead contains the latest pages from each account's eligible mailboxes.
type InboxMailRead struct {
	Accounts []InboxMailAccount `json:"accounts"`
	// Failed names accounts with a discovery or page read error (#1849). Accounts may also include their successful
	// pages and pages held while the manager was away (mergeRounds).
	Failed []InboxMailFailed `json:"failed,omitempty"`
}

// InboxMailFailed is a mail account a round could not read: a short code (ReadTimeout, ReadLoginRefused,
// ReadFailed), never the error's text.
type InboxMailFailed struct {
	ID        string `json:"id"`
	Email     string `json:"email"`
	ReadError string `json:"read_error"`
	// Notice is the durable grace-round result. Absent when sent by an older manager.
	Notice MailReadNotice `json:"notice,omitempty"`
}

// MailReadNotice is whether a failed account has passed the Inbox read-error grace rounds.
type MailReadNotice string

const (
	MailReadPending MailReadNotice = "pending"
	MailReadVisible MailReadNotice = "visible"
)

// InboxMailAccount is one mail account and its latest messages.
type InboxMailAccount struct {
	ID               string             `json:"id"`
	Email            string             `json:"email"`
	Messages         []InboxMailSummary `json:"messages"`
	UIDValidity      uint32             `json:"uid_validity,omitempty"`
	InboxUnavailable bool               `json:"inbox_unavailable,omitempty"`
	Folders          []InboxMailFolder  `json:"folders,omitempty"` // Other successfully read mailboxes, including their empty pages.
}

// InboxMailFolder is a single selectable IMAP folder and its most recent page.
type InboxMailFolder struct {
	Name        string             `json:"name"`
	UIDValidity uint32             `json:"uid_validity,omitempty"`
	Messages    []InboxMailSummary `json:"messages"`
}

// Mailboxes yields the successful pages, including empty ones. Older hubs send only Messages.
func (a InboxMailAccount) Mailboxes() iter.Seq[InboxMailFolder] {
	return func(yield func(InboxMailFolder) bool) {
		if !a.InboxUnavailable && !yield(InboxMailFolder{Name: "INBOX", UIDValidity: a.UIDValidity, Messages: a.Messages}) {
			return
		}
		for _, f := range a.Folders {
			if !yield(f) {
				return
			}
		}
	}
}

// MailFolderKey preserves the account-only identity of historical INBOX data. Other IMAP names are case-sensitive
// and may contain the delimiters used in an Inbox item ID or an archive cursor.
func MailFolderKey(account, mailbox string) string {
	return mailwire.FolderKey(account, mailbox)
}

// MailAddress is a mail's sender or recipient (mail.Address).
type MailAddress struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// InboxMailSummary is one message of a listing (mail.MailSummary's fields the inbox reads).
type InboxMailSummary struct {
	Mailbox   string        `json:"mailbox"`
	UID       uint32        `json:"uid"`
	MessageID string        `json:"message_id"`
	Subject   string        `json:"subject"`
	From      MailAddress   `json:"from"`
	To        []MailAddress `json:"to"`
	Date      string        `json:"date"` // RFC3339, UTC
	Snippet   string        `json:"snippet"`
	Seen      bool          `json:"seen"`
	Answered  bool          `json:"answered,omitempty"` // replied to from a mail client: IMAP \Answered
}

// InboxMailRef names one mail. Readable: a mail without a text part has its HTML as readable text (for translation:
// paragraphs and links kept), else as plain text.
type InboxMailRef struct {
	AccountID string `json:"account_id"`
	UID       uint32 `json:"uid"`
	Mailbox   string `json:"mailbox"`
	Readable  bool   `json:"readable,omitempty"`
}

// InboxMailFlagsMost is the most UIDs one InboxMailFlagsMethod call asks about.
const InboxMailFlagsMost = 200

// InboxMailFlagsAsk names mails of one account's mailbox by UID.
type InboxMailFlagsAsk struct {
	AccountID string   `json:"account_id"`
	Mailbox   string   `json:"mailbox"`
	UIDs      []uint32 `json:"uids"`
}

// InboxMailFlags is what became of the asked mails: those still in the mailbox, read or not; one in neither list is
// gone from it (moved, archived or deleted).
type InboxMailFlags struct {
	Seen   []uint32 `json:"seen"`
	Unseen []uint32 `json:"unseen"`
}

// InboxMailMessage is one mail read in full: Text is its text part, else its HTML as text.
type InboxMailMessage struct {
	From    MailAddress   `json:"from"`
	To      []MailAddress `json:"to"`
	Cc      []MailAddress `json:"cc"`
	Date    string        `json:"date"`
	Subject string        `json:"subject"`
	Text    string        `json:"text"`
}

// InboxConfig is what the inbox goes by of the extension manager's (manager.json's inbox section, its settings, the
// devices' mail languages it gets from the hub): asked for when it is needed, kept a few seconds.
type InboxConfig struct {
	// Rules are the user's own triage rules (setting inbox.rules, else manager.json's inbox.rules); AgentRules guide the
	// judge linking a Needs you item to one of the user's tasks (inbox.agent_rules); what the AI twin takes on is set
	// by inbox policies (docs/assistant/inbox.md "Policies").
	Rules       string                  `json:"rules,omitempty"`
	AgentRules  string                  `json:"agent_rules,omitempty"`
	Agent       InboxAgentConfig        `json:"agent"`
	Visibility  *InboxVisibilityConfig  `json:"visibility,omitempty"`
	ReplyPolicy *InboxReplyPolicyConfig `json:"reply_policy,omitempty"`
	// LarkAccount is the default Feishu account, the gateway account Feishu items came to unless they say another: the
	// Feishu extension's default (GET accounts of its messaging source), else hub.json's lark.account (#5098).
	LarkAccount int `json:"lark_account,omitempty"`
	// Translate are the languages some device wants mail translated into (Settings › Translation).
	Translate []string `json:"translate,omitempty"`
	// Extensions are the connectors a plugin provides (installed, or hub.json's), whether or not a round read them:
	// their items have no fallback tier (a model sorts them, or they wait), from the manager's start on.
	Extensions              []string `json:"extensions,omitempty"`
	AgentPrefixes           []string `json:"agent_prefixes,omitempty"`
	AgentPrefixesUnreadable bool     `json:"agent_prefixes_unreadable,omitempty"`
	// SourceOptions are registered connectors that can feed the Inbox.
	SourceOptions []InboxSourceChoice `json:"source_options,omitempty"`
}

// InboxVisibilityConfig quarantines matching stored items from AI handling. Explicit chat ids work for groups and
// direct chats; DirectChats also excludes every direct chat. Empty controls preserve the legacy behavior.
type InboxVisibilityConfig struct {
	Sources     []string `json:"sources,omitempty"`
	Chats       []string `json:"chats,omitempty"`
	DirectChats bool     `json:"direct_chats,omitempty"`
}

// AppliesTo scopes the boundary to its configured sources. The empty source list keeps the two Lark connectors'
// legacy shorthand; naming sources never implicitly selects any other connector.
func (c *InboxVisibilityConfig) AppliesTo(source string) bool {
	if c == nil {
		return false
	}
	if len(c.Sources) == 0 {
		return source == "lark" || source == "larkcli"
	}
	for _, candidate := range c.Sources {
		if candidate == source {
			return true
		}
	}
	return false
}

const (
	// DefaultInboxAutoStartDelayMinutes is the default wait window before auto-starting a kind="agent" suggestion.
	DefaultInboxAutoStartDelayMinutes = 5
	// MaxInboxAutoStartDelayMinutes is the upper bound for the configurable auto-start wait window.
	MaxInboxAutoStartDelayMinutes = 60
	// DefaultInboxAutoStartDelaySeconds is the default wait window in seconds (5 min = 300 s).
	DefaultInboxAutoStartDelaySeconds = DefaultInboxAutoStartDelayMinutes * 60
	// MaxInboxAutoStartDelaySeconds is the upper bound for the configurable auto-start wait window in seconds (60 min = 3600 s).
	MaxInboxAutoStartDelaySeconds = MaxInboxAutoStartDelayMinutes * 60
	// DefaultInboxAgentConcurrency is the default number of Inbox AI twin agents running concurrently.
	DefaultInboxAgentConcurrency = 1
	// MinInboxAgentConcurrency is the lower bound for configurable Inbox AI twin concurrency.
	MinInboxAgentConcurrency = 1
	// MaxInboxAgentConcurrency is the upper bound for configurable Inbox AI twin concurrency.
	MaxInboxAgentConcurrency = 5
	// DefaultInboxGroupDebounceSeconds is the default inbound debounce window for group chats (0 = disabled).
	DefaultInboxGroupDebounceSeconds = 0
	// MaxInboxGroupDebounceSeconds is the upper bound for configurable group chat inbound debounce in seconds.
	MaxInboxGroupDebounceSeconds = 120
	// DefaultInboxDMDebounceSeconds is the default inbound debounce window for direct chats (0 = disabled).
	DefaultInboxDMDebounceSeconds = 0
	// MaxInboxDMDebounceSeconds is the upper bound for configurable direct chat inbound debounce in seconds.
	MaxInboxDMDebounceSeconds = 120
	// DefaultInboxActiveChatCooldownSeconds is the default cooldown window after the owner's own reply in a chat.
	DefaultInboxActiveChatCooldownSeconds = 180
	// MaxInboxActiveChatCooldownSeconds is the upper bound for configurable active-chat cooldown in seconds (30 min).
	MaxInboxActiveChatCooldownSeconds = 1800
	// DefaultInboxSessionReuseMinutes is the default short window (in minutes) for same-chat AI twin context/session reuse.
	DefaultInboxSessionReuseMinutes = 20
	// MaxInboxSessionReuseMinutes is the upper bound for configurable same-chat AI twin reuse window in minutes.
	MaxInboxSessionReuseMinutes = 60
)

// InboxResponseTier classifies how an action Inbox item should be handled by the AI twin:
// L0 ("notify_only"): notify owner only, do not auto-start AI twin (owner may still manually draft/instruct).
// L1 ("direct_reply"): lightweight AI twin direct reply only; forbids starting a downstream Agent.
// L2 ("agent_eligible"): allows suggesting kind="agent" (and auto-start per policy) for genuine multi-step work.
// Empty preserves legacy default behavior.
type InboxResponseTier string

const (
	ResponseTierNotifyOnly    InboxResponseTier = "notify_only"
	ResponseTierDirectReply   InboxResponseTier = "direct_reply"
	ResponseTierAgentEligible InboxResponseTier = "agent_eligible"
)

// Valid reports whether t is empty or one of the closed response tier values.
func (t InboxResponseTier) Valid() bool {
	return t == "" || t == ResponseTierNotifyOnly || t == ResponseTierDirectReply || t == ResponseTierAgentEligible
}

// InboxAgentConfig is manager.json's inbox.agent: the AI twin (docs/assistant/inbox.md).
type InboxAgentConfig struct {
	Enabled bool `json:"enabled"`
	// AutoStartAgent automatically starts kind="agent" suggestions after the configured delay when Enabled is true.
	AutoStartAgent bool `json:"auto_start_agent,omitempty"`
	// AutoStartDelayMinutes is how many minutes to wait before auto-starting (0 starts immediately; nil defaults to 5; range 0..60).
	AutoStartDelayMinutes *int `json:"auto_start_delay_minutes,omitempty"`
	// AutoStartDelaySeconds is how many seconds to wait before auto-starting (0..3600; takes precedence over AutoStartDelayMinutes when set).
	AutoStartDelaySeconds *int `json:"auto_start_delay_seconds,omitempty"`
	// AutoStartOffHoursOnly restricts global auto-start to off-hours (outside Mon–Fri 09:00–19:00 in the user's timezone).
	AutoStartOffHoursOnly bool `json:"auto_start_off_hours_only,omitempty"`
	// AutoStartOffHoursDelayMinutes overrides the auto-start wait window during off-hours (nil uses AutoStartDelayMinutes; range 0..60).
	AutoStartOffHoursDelayMinutes *int `json:"auto_start_off_hours_delay_minutes,omitempty"`
	// Machine and Launcher run the agent; default: the assistant's.
	Machine  string `json:"machine,omitempty"`
	Launcher string `json:"launcher,omitempty"`
	// Concurrency is how many agents work at once (default 1; configurable 1..5).
	Concurrency int `json:"concurrency,omitempty"`
	// GroupDebounceSeconds delays starting/delivering inbound group chat turns until rapid messages settle (default 0; range 0..120).
	GroupDebounceSeconds int `json:"group_debounce_seconds,omitempty"`
	// DMDebounceSeconds delays starting/delivering inbound 1:1 direct chat turns until rapid messages settle (default 0; range 0..120).
	DMDebounceSeconds int `json:"dm_debounce_seconds,omitempty"`
	// ActiveChatCooldownSeconds extends the start buffer when a chat receives a new message shortly after the owner's own reply (nil defaults to 180; 0 disables; range 0..1800).
	ActiveChatCooldownSeconds *int `json:"active_chat_cooldown_seconds,omitempty"`
	// SessionReuseWindowMinutes bounds the short window in minutes for same-chat AI twin context and healthy session reuse (nil defaults to 20; 0 disables; range 0..60).
	SessionReuseWindowMinutes *int `json:"session_reuse_window_minutes,omitempty"`
	// TimeoutMinutes gives up on an agent that has not drafted by then (default 15).
	TimeoutMinutes int `json:"timeout_minutes,omitempty"`
	// MaxAgeHours: items whose newest message is older are not handed over (default 24), so turning this on does
	// not start an agent for every old item.
	MaxAgeHours int `json:"max_age_hours,omitempty"`
	// ReadProfile "source_only" limits model handling to the current item and explicitly allowlisted read-only
	// connector tools. The empty profile preserves the legacy read-only investigation tools and knowledge-base context.
	ReadProfile    string   `json:"read_profile,omitempty"`
	ConnectorTools []string `json:"connector_tools,omitempty"`
	// Rules is manager.json's inbox.agent.rules: the file default for the settings key `inbox.agent_rules`
	// (extmgr/self_settings.go inboxAgentRules). The database value wins once set; without either, what the twin takes on
	// is set by inbox policies. Kept so older hub.json files still parse.
	Rules string `json:"rules,omitempty"`
}

// EffectiveAutoStartDelaySeconds returns the clamped wait window in seconds, preferring AutoStartDelaySeconds when set,
// falling back to AutoStartDelayMinutes * 60, and defaulting unset pointers to DefaultInboxAutoStartDelaySeconds.
func (c InboxAgentConfig) EffectiveAutoStartDelaySeconds() int {
	if c.AutoStartDelaySeconds != nil {
		return min(max(*c.AutoStartDelaySeconds, 0), MaxInboxAutoStartDelaySeconds)
	}
	if c.AutoStartDelayMinutes != nil {
		return min(max(*c.AutoStartDelayMinutes, 0), MaxInboxAutoStartDelayMinutes) * 60
	}
	return DefaultInboxAutoStartDelaySeconds
}

// EffectiveAutoStartDelayMinutes returns the clamped wait window in whole minutes, preserving an explicit 0 while
// defaulting nil (unset) to DefaultInboxAutoStartDelayMinutes.
func (c InboxAgentConfig) EffectiveAutoStartDelayMinutes() int {
	if c.AutoStartDelaySeconds != nil {
		return c.EffectiveAutoStartDelaySeconds() / 60
	}
	if c.AutoStartDelayMinutes == nil {
		return DefaultInboxAutoStartDelayMinutes
	}
	return min(max(*c.AutoStartDelayMinutes, 0), MaxInboxAutoStartDelayMinutes)
}

// EffectiveAutoStartOffHoursDelayMinutes returns a clamped copy of the off-hours wait override, or nil when unset.
func (c InboxAgentConfig) EffectiveAutoStartOffHoursDelayMinutes() *int {
	if c.AutoStartOffHoursDelayMinutes == nil {
		return nil
	}
	v := min(max(*c.AutoStartOffHoursDelayMinutes, 0), MaxInboxAutoStartDelayMinutes)
	return &v
}

// EffectiveConcurrency returns the clamped AI twin concurrency (default 1, range 1..5).
func (c InboxAgentConfig) EffectiveConcurrency() int {
	if c.Concurrency <= 0 {
		return DefaultInboxAgentConcurrency
	}
	return min(max(c.Concurrency, MinInboxAgentConcurrency), MaxInboxAgentConcurrency)
}

// EffectiveGroupDebounceSeconds returns the clamped group inbound debounce window in seconds (default 0, range 0..120).
func (c InboxAgentConfig) EffectiveGroupDebounceSeconds() int {
	return min(max(c.GroupDebounceSeconds, 0), MaxInboxGroupDebounceSeconds)
}

// EffectiveDMDebounceSeconds returns the clamped direct chat inbound debounce window in seconds (default 0, range 0..120).
func (c InboxAgentConfig) EffectiveDMDebounceSeconds() int {
	return min(max(c.DMDebounceSeconds, 0), MaxInboxDMDebounceSeconds)
}

// EffectiveActiveChatCooldownSeconds returns the clamped active-chat cooldown window in seconds (default 180, range 0..1800; 0 disables).
func (c InboxAgentConfig) EffectiveActiveChatCooldownSeconds() int {
	if c.ActiveChatCooldownSeconds == nil {
		return DefaultInboxActiveChatCooldownSeconds
	}
	return min(max(*c.ActiveChatCooldownSeconds, 0), MaxInboxActiveChatCooldownSeconds)
}

// EffectiveSessionReuseWindowMinutes returns the clamped same-chat reuse window in minutes (default 20, range 0..60; 0 disables).
func (c InboxAgentConfig) EffectiveSessionReuseWindowMinutes() int {
	if c.SessionReuseWindowMinutes == nil {
		return DefaultInboxSessionReuseMinutes
	}
	return min(max(*c.SessionReuseWindowMinutes, 0), MaxInboxSessionReuseMinutes)
}

// InboxReplyPolicyConfig is manager.json's opt-in inbox.reply_policy configuration.
// Default is disabled (Enabled: false), preserving existing queue, suggestion, and confirmation behavior.
type InboxReplyPolicyConfig struct {
	Enabled bool `json:"enabled,omitempty"`
	// Revision identifies the policy revision. Combined with a canonical digest of the normalized policy so any
	// policy change invalidates older snapshots.
	Revision string `json:"revision,omitempty"`
	// Categories maps classifier-produced category names to server routes (owner_draft, bot, owner_only, no_reply).
	// When omitted while Enabled is true, the built-in default category table is used.
	Categories map[string]string `json:"categories,omitempty"`
	// Rules is optional extra classification guidance; it never grants or overrides server routes.
	Rules string `json:"rules,omitempty"`
	// TimeoutSeconds bounds each classification call (default 30 seconds).
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
	// Sources limits either policy schema to these sources; an empty list applies it to every source.
	Sources []string `json:"sources,omitempty"`
	// RequireIndependentReview requires a second classifier to confirm an owner-draft category.
	RequireIndependentReview bool `json:"require_independent_review,omitempty"`
	// UnknownMode and Routes retain the original Task 2 schema. Their presence selects legacy routing; Categories,
	// Rules and TimeoutSeconds belong to the compiled schema and are never interpreted through legacy forced routes.
	UnknownMode string            `json:"unknown_mode,omitempty"`
	Routes      map[string]string `json:"routes,omitempty"`
}

// InboxRepoMutes is MethodInboxRepoMutes's params.
type InboxRepoMutes struct {
	Source string `json:"source"`
	// Set: Repos become the source's repository mutes (the others are unmuted), or are added to them (Add).
	Set   bool     `json:"set,omitempty"`
	Add   bool     `json:"add,omitempty"`
	Repos []string `json:"repos,omitempty"`
}

// InboxTriagePreview is MethodInboxTriagePreview's params: the source as a round names it (a subscription's id, ""
// for one not subscribed yet), its kinds' words for the model, and at most 3 things.
type InboxTriagePreview struct {
	Source string                     `json:"source"`
	Name   string                     `json:"name"`
	Kinds  map[string]string          `json:"kinds,omitempty"`
	Things []connectorwire.InboxThing `json:"things"`
}

// InboxTriageVerdict is the model's answer for one thing (tier action, fyi or noise, its summary and reason), or why
// there is none (state: unconfigured, paused, error, timeout; why in the user's language).
type InboxTriageVerdict struct {
	Tier    string `json:"tier,omitempty"`
	Summary string `json:"summary,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Urgent  bool   `json:"urgent,omitempty"`
	State   string `json:"state,omitempty"`
	Why     string `json:"why,omitempty"`
}

// InboxMute is one mute as the Inbox keeps it (GET /api/v1/inbox/mutes lists the same): nothing of Source tagged
// Tag = Value stays in the Inbox.
type InboxMute struct {
	ID         string    `json:"id"`
	Source     string    `json:"source"`
	SourceName string    `json:"source_name,omitempty"`
	Tag        string    `json:"tag"`
	Value      string    `json:"value"`
	Name       string    `json:"name"`
	CreatedAt  time.Time `json:"created_at"`
}

// InboxSinceHead carries the manager's delta metadata alongside the Inbox rows.
// A partial response identifies the exact subset supplied for catch-up.
type InboxSinceHead struct {
	Cursor  string            `json:"cursor"`
	Delta   bool              `json:"delta"`
	Partial bool              `json:"partial"`
	Removed []json.RawMessage `json:"removed"`
}

// InboxNeedsYou is EventInboxNeedsYou's params: how many open items are in "Needs you" (status action; the ones not
// triaged yet count), the connectors' among them, read or not: this manager's inbox part of the switchers' badges. The
// apps' Inbox badge is not this number: it counts only the unread ones.
type InboxNeedsYou struct {
	Count           int   `json:"count"`
	Unread          *int  `json:"unread,omitempty"` // absent from older managers
	HasOpenHandoffs *bool `json:"has_open_handoffs,omitempty"`
}

// InboxChainMessage is one message of a received batch.
type InboxChainMessage struct {
	Sender string     `json:"sender,omitempty"`
	Text   string     `json:"text"`
	At     *time.Time `json:"at,omitempty"`
}

// InboxChanged is EventInboxChanged's params: the items that changed and were stored (the extension manager tells the
// extensions, inbox.changed, and the apps through the hub, {"type":"inbox"}); none: only what the apps see moved (the
// triage status).
type InboxChanged struct {
	Items []InboxChangedItem `json:"items"`
}

// InboxChangedItem is one changed item as the extensions' inbox.changed event names it.
type InboxChangedItem struct {
	ID     string `json:"id"`
	Source string `json:"source"`
	Kind   string `json:"kind"`
	Title  string `json:"title"`
}

// InboxReport is what the hub shows of the inbox from the snapshot: the conversations the AI twin runs in (their
// finished turn is no push: the draft in the inbox is the result).
type InboxReport struct {
	Agents []SessionRef `json:"agents"`
}

// InboxItemResult is MethodInboxItem's answer.
type InboxItemResult struct {
	Item json.RawMessage `json:"item,omitempty"`
	OK   bool            `json:"ok"`
}

const (
	// MaxInboxSourceLabel bounds user/extension custom sub-source labels on Inbox items and schedules.
	MaxInboxSourceLabel = 24
	inboxFolderMaxDepth = 6
	inboxFolderMaxSeg   = 40
	inboxFolderMaxBytes = 200
)

// CheckInboxSourceLabel validates a trimmed Inbox source label for length and control characters.
func CheckInboxSourceLabel(label string) error {
	if utf8.RuneCountInString(label) > MaxInboxSourceLabel || strings.ContainsFunc(label, unicode.IsControl) {
		return errors.New("inbox source labels must be at most 24 characters and contain no control characters")
	}
	return nil
}

// NormalizeInboxFolder normalizes a slash-delimited folder path (collapsing whitespace, stripping "." / "..",
// and capping depth, segment runes, and total byte length).
func NormalizeInboxFolder(s string) string {
	var segs []string
	size := 0
	for _, seg := range strings.Split(strings.ReplaceAll(s, "\\", "/"), "/") {
		seg = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, seg)
		seg = strings.Join(strings.Fields(seg), " ")
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		if utf8.RuneCountInString(seg) > inboxFolderMaxSeg {
			seg = strings.TrimSpace(string([]rune(seg)[:inboxFolderMaxSeg]))
		}
		if len(segs) == inboxFolderMaxDepth || size+len(seg)+len(segs) > inboxFolderMaxBytes {
			break
		}
		segs = append(segs, seg)
		size += len(seg)
	}
	return strings.Join(segs, "/")
}

type InboxSourceOptions struct {
	SourceOptions []InboxSourceChoice `json:"source_options"`
}

func CompareInboxSourceOptions(a, b InboxSourceChoice) int {
	if order := strings.Compare(a.Source, b.Source); order != 0 {
		return order
	}
	return strings.Compare(a.SourceLabel, b.SourceLabel)
}
