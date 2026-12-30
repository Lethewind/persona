package record

import (
	"encoding/json"
	"strconv"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxoffer/inboxofferadapt"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	KindMail   = "mail"
	TierAction = "action" // "Needs you"
	TierFYI    = "fyi"    // "FYI"
)

type InboxItem struct {
	ID           string                          `json:"id"`
	Source       string                          `json:"source"` // lark | mail
	SourceLabel  string                          `json:"source_label,omitempty"`
	Kind         string                          `json:"kind"`
	Account      string                          `json:"account"`      // "feishu" or a mail account id
	AccountName  string                          `json:"account_name"` // Lark (Feishu) / the mail address
	Title        string                          `json:"title"`        // chat name / mail subject
	Sender       string                          `json:"sender,omitempty"`
	Avatar       string                          `json:"avatar,omitempty"`
	AvatarURL    string                          `json:"avatar_url,omitempty"` // listed only, for Feishu; the stored avatar stays readable by older clients
	Preview      string                          `json:"preview"`
	Count        int                             `json:"count"`
	StartedAt    time.Time                       `json:"started_at"`
	UpdatedAt    time.Time                       `json:"updated_at"`
	Tier         string                          `json:"tier,omitempty"` // empty until triaged
	ResponseTier assistantwire.InboxResponseTier `json:"response_tier,omitempty"`
	Summary      string                          `json:"summary,omitempty"`
	Body         string                          `json:"body,omitempty"` // an assistant row's text as Markdown (inbox_post.go, #9041)
	Reason       string                          `json:"reason,omitempty"`
	Read         bool                            `json:"read,omitempty"` // read somewhere else (Feishu, another mail client)
	DoneAt       *time.Time                      `json:"done_at,omitempty"`
	DoneBy       string                          `json:"done_by,omitempty"` // user | dismissed | read | replied | superseded | aged_out
	Lark         *assistantwire.InboxLark        `json:"lark,omitempty"`
	// Conversation is where the item opens in a messaging source (docs/extensions/extension-messaging.md "9", #2138): listed
	// only, from Lark; an app with the source opens it there, an older one uses Lark.
	Conversation *wire.MessagingConversationRef `json:"conversation,omitempty"`
	Mail         *InboxMail                     `json:"mail,omitempty"`
	Doc          *assistantwire.InboxDoc        `json:"doc,omitempty"` // a Feishu document's @me / comment (inbox_blocks.go)
	// Translations by target language: new foreign mail, translated before it is opened (inbox_collect.go).
	Translations map[string]*assistantwire.InboxTranslation `json:"translations,omitempty"`
	Moment       *assistantwire.InboxMoment                 `json:"moment,omitempty"` // a Moments (company feed) post's comments / @me (inbox_blocks.go)
	// Connector: a thread of a connector's (GitHub…), Source being its id (inbox_connectors.go).
	Connector *assistantwire.InboxConnector `json:"connector,omitempty"`
	// ExternalPath names the source object and its parents in lookup order.
	ExternalPath []assistantwire.ExternalRef `json:"external_path,omitempty"`
	// ExternalRouteOf is the Inbox version which belongs to scoped routing.
	ExternalAsked     string                             `json:"external_asked,omitempty"`
	ExternalRouteOf   string                             `json:"external_route_of,omitempty"`
	ExternalReview    *assistantwire.InboxExternalReview `json:"external_review,omitempty"`
	ExternalReviewGen uint64                             `json:"external_review_gen,omitempty"`
	externalMoves     []assistantwire.ExternalInboxEvent
	externalChecking  bool
	// lastText is the newest message's full text (InboxThing.LastText, cleaned) for that message's external Inbox event,
	// lastTextOf the Last it belongs to; noteReceived drops both, so they are never stored or listed.
	lastText, lastTextOf string
	lastMentioned        bool
	// Agent is the AI twin's work on the item: judged by model 2, handled and drafted by the agent (inbox_agent.go).
	Agent *InboxAgent `json:"agent,omitempty"`
	// TodoForward records deterministic PR/Issue auto-forwarding of this item to a bound open to-do (#12492, inbox_forward.go).
	TodoForward *InboxTodoForward `json:"todo_forward,omitempty"`
	// Mutes are what it can be muted by (listed only; inbox_mutes.go).
	Mutes []MuteOption `json:"mutes,omitempty"`
	// Version names what the item holds now (listed only): a bulk "Done" sends it back, so an item that took new
	// messages since the list was drawn is not filed with them (inbox_bulk.go).
	Version string `json:"version,omitempty"`
	// TriagedBy says who sorted an event (inbox_group.go): "model" (its title, summary and tier are the model's) or
	// "rules" (the connector grouped it and its rule tier stands, "By rule").
	TriagedBy string `json:"triaged_by,omitempty"`
	// Where names the chat or repository. TitleBy records who wrote the title and stays internal.
	// Follow tracks the next step and check time. Now is the state key clients see (docs/assistant/inbox.md "Following up").
	Where   string                     `json:"where,omitempty"`
	TitleBy string                     `json:"title_by,omitempty"`
	Follow  *assistantwire.InboxFollow `json:"follow,omitempty"`
	Now     string                     `json:"now,omitempty"`
	// MergedFrom lists the rows merged into this one by hand (listed); MergedInto, on such a row, names this one and hides
	// it (kept, not listed). PreMergeTier is the tier this row had before (inbox_merge.go, #6480).
	MergedFrom   []assistantwire.InboxMergeRef `json:"merged_from,omitempty"`
	MergedInto   string                        `json:"merged_into,omitempty"`
	PreMergeTier string                        `json:"pre_merge_tier,omitempty"`
	// PreMergeTitle and PreMergeTitleBy are the title this row had before the model wrote one for the merged row
	// (MergeTitle), so Undo puts it back (inbox_merge_title.go, #7229). Kept, not listed.
	PreMergeTitle   string `json:"pre_merge_title,omitempty"`
	PreMergeTitleBy string `json:"pre_merge_title_by,omitempty"`
	MergeTitle      string `json:"merge_title,omitempty"`
	// Parent is what the item grew out of: another item, a todo, an Agent session or a personal Agent session
	// (inbox_parent.go, #2128).
	Parent *InboxParent `json:"parent,omitempty"`
	// Folder is the "/"-separated folder path the item is filed under ("" none); FolderBy says who filed it, "model"
	// or "user" (inbox_folders.go, #2463).
	Folder   string `json:"folder,omitempty"`
	FolderBy string `json:"folder_by,omitempty"`

	// The event's part (inbox_events.go, inbox_handling.go): its section (listed only), urgent (someone waits, a
	// deadline is near, harm to the owner's own is under way or close), the manager's recap, the processing conversation, the one current suggestion, the handling chain
	// and the items related to it across atoms.
	Status             string                       `json:"status,omitempty"`
	Urgent             bool                         `json:"urgent,omitempty"`
	Mentioned          bool                         `json:"mentioned,omitempty"`
	Recap              string                       `json:"recap,omitempty"`
	Handling           *assistantwire.InboxHandling `json:"handling,omitempty"`
	Suggestion         *InboxSuggestion             `json:"suggestion,omitempty"`
	SuggestionAttempts []*InboxSuggestionAttempt    `json:"suggestion_attempts,omitempty"`
	Chain              []InboxChainEntry            `json:"chain,omitempty"`
	// ChainCount is set only in a list asked with chain=last (inbox_list_memo.go, #4742): a done item's chain is then
	// its newest entry alone, and this is how many it has. GET /api/v1/inbox/{id} has them all.
	ChainCount int            `json:"chain_count,omitempty"`
	Related    []InboxRelated `json:"related,omitempty"`
	// Handoffs are the latest conversations the event was handed to (inbox_handoff.go), oldest first.
	Handoffs []assistantwire.InboxHandoff `json:"handoffs,omitempty"`
	// InboxItemOffers are can_reply and can_draft, what the item offers now (inbox_offers.go, #19151): listed only,
	// written by Listed from the item alone, so its kept list bytes stay right.
	assistantwire.InboxItemOffers
	// Filled only on response copies. The stored item owns the inputs, not today's links.
	assistantwire.InboxItemProjection

	// Bookkeeping: persisted, not listed (GET /api/v1/inbox/{id} returns Context).
	MailReceipts []string `json:"mail_receipts,omitempty"` // folder-local replay checks after UIDVALIDITY changes
	Last         string   `json:"last,omitempty"`          // newest message position / mail uid in the item
	Context      string   `json:"context,omitempty"`       // the conversation as text, for triage and "Hand to AI"
	TriagedAt    string   `json:"triaged_at,omitempty"`    // Last when it was triaged
	BodyOf       string   `json:"body_of,omitempty"`       // mail: Last when the full text was read into Preview / Context
	JudgedAt     string   `json:"judged_at,omitempty"`     // Last when model 2 looked at it
	FolderOf     string   `json:"folder_of,omitempty"`     // Last when the model was asked for its folder
	// LastAlias is the connector's current cursor for the same newest move after a connector update renamed it.
	LastAlias string `json:"last_alias,omitempty"`
	// Rules are the item's own triage rules, from its connector (InboxThing.Rules): they replace inbox.rules for it.
	Rules string `json:"rules,omitempty"`
	// TriageRev is the tier criteria's revision (inboxTriageRev) the model last sorted the item under: an open "Needs
	// you" item sorted under older criteria is sorted again once (inbox_triage.go retriageStale).
	TriageRev int `json:"triage_rev,omitempty"`
	// VisibilityExcluded is a persistent quarantine marker set by the configured source visibility boundary. The
	// message and sent-attempt history remain intact, but AI queue, suggestions and confirmation stay closed.
	VisibilityExcluded bool `json:"visibility_excluded,omitempty"`
	// VisibilityContentRefs follows retained contributor text through merge and Undo, when MergedFrom no longer names it.
	// It is persisted authorization state and is never listed.
	VisibilityContentRefs []assistantwire.InboxMergeRef `json:"visibility_content_refs,omitempty"`
	// Reply policy classification is server-owned. Models supply a category candidate; only the configured route
	// decides whether an owner draft may exist. The content and revision stamps make older drafts fail closed.
	ReplyCategory     string `json:"reply_category,omitempty"`
	ReplyMode         string `json:"reply_mode,omitempty"`
	ReplyClassifiedOf string `json:"reply_classified_of,omitempty"`
	ReplyPolicyRev    string `json:"reply_policy_rev,omitempty"`
	ReplyReviewed     bool   `json:"reply_reviewed,omitempty"`
	// ReplyContentSources follows member text through merge and Undo; ReplyContextTruncated records that the complete
	// merged conversation no longer fits the classifier. Both are persisted authorization state, never listed.
	ReplyContentSources   []string `json:"reply_content_sources,omitempty"`
	ReplyContextTruncated bool     `json:"reply_context_truncated,omitempty"`
	// ReplyInstruction preserves an outstanding owner rewrite instruction even when merge resequences and trims the
	// display chain. RejectedReplyDraft is the legacy last-rejected value; RejectedReplyDrafts retains every exact
	// rejected on-demand text so rejecting a replacement cannot make an older card sendable. HandedDrafts are the last
	// drafts POST /draft handed the composer outside reply-policy scope since the item's last send (HandDraft, noteSent):
	// the next "Send" of one, as it was or edited, is kept in the sent-as-user ledger as the model's (#28305), with the
	// tone card it was written with (HandedCards, #28985). Not listed.
	ReplyInstruction     *InboxChainEntry          `json:"reply_instruction,omitempty"`
	RejectedReplyDraft   string                    `json:"rejected_reply_draft,omitempty"`
	RejectedReplyDrafts  []string                  `json:"rejected_reply_drafts,omitempty"`
	HandedDrafts         []string                  `json:"handed_drafts,omitempty"`
	HandedCards          outboundvoice.HandedCards `json:"handed_cards,omitempty"`
	replyClassifySerial  uint64
	receivedInCollection bool
	// RuleOf is Last when a rule tier stands while later passes retry the model (inbox_triage.go, #8298).
	RuleOf              string `json:"rule_of,omitempty"`
	GroupSummaryPending bool   `json:"group_summary_pending,omitempty"` // RuleOf is from a fallback append that kept the old summary
	// SettledOf is the evidence the manager filed the item on as handled elsewhere (inbox_settle.go): the newest source
	// position it read for a conversation, "mail:<uid>" for an answered mail, "todo:<id>" for a finished to-do. Reopened
	// by hand, the same evidence never files it again.
	SettledOf string `json:"settled_of,omitempty"`
	// TaskEventMarks deduplicates terminal task event wakes/due-surfaces per task_id (bounded FIFO). Not listed.
	TaskEventMarks []InboxTaskEventMark `json:"task_event_marks,omitempty"`
	// RepliedOf is Last when a connector's state report recorded the owner's reply in the source (inbox_group_state.go).
	// The report repeats until new messages come, and the self_replied entry that says so can fall out of the newest
	// chainMax kept: this is what keeps the same report from counting as another reply (#8424).
	RepliedOf string `json:"replied_of,omitempty"`
	// OwnerResponse is the user's reply or reaction in the source a connector reported as evidence and the settle pass
	// has yet to judge (inbox_owner_response.go), kept, not listed. A newer move replaces or clears it.
	OwnerResponse *connectorwire.OwnerResponse `json:"owner_response,omitempty"`
	timing        inboxreconcile.Stages
	// ArrivedAt is the clock here when the item first held Last (ArrivedOf), as listed or saved: a bulk "Done" over a
	// filter leaves what arrived after the list it acted on (inbox_bulk.go). Rows stored before have UpdatedAt.
	ArrivedOf string    `json:"arrived_of,omitempty"`
	ArrivedAt time.Time `json:"arrived_at,omitzero"`
	// Meta is an event's meta as its connector wrote it (which messages are in it…): kept and handed back as it is,
	// never read here. Group is the event's conversation (inbox_group.go).
	Meta  json.RawMessage           `json:"meta,omitempty"`
	Group *assistantwire.InboxGroup `json:"group,omitempty"`
	// ChainSeq numbers the chain's entries; SuggestSeq is the last suggestion's version (a new one is the next).
	ChainSeq   int `json:"chain_seq,omitempty"`
	SuggestSeq int `json:"suggest_seq,omitempty"`
	// ReplyApproval is the overdue reminder's receipt, not another owner request.
	ReplyApproval *InboxReplyApproval `json:"reply_approval,omitempty"`
	// ReplyPolicy is the latest server-side reply-policy classification for this item (inbox_reply_policy.go).
	// Persisted, never listed.
	ReplyPolicy *InboxReplyPolicySnapshot `json:"reply_policy,omitempty"`
	// MailBodyTruncated says whether readMailBody clipped the newest mail's text when it wrote Context: true clipped,
	// false whole, nil not known (a row stored before the flag, or a mail whose text was not read). It distinguishes
	// a clipped body from formatted headers for the reply policy. Persisted; the list leaves it out, and the item's
	// own page carries what ShownMailBodyTruncated makes of it, beside the context it describes.
	MailBodyTruncated *bool `json:"mail_body_truncated,omitempty"`
	// SourceTrusted is the host-derived trust marker for the source that reported the item. nil means a row stored
	// before the marker existed; the host backfills legacy rows once. It is internal and never reaches a client or
	// extension-slot projection.
	SourceTrusted *bool `json:"source_trusted,omitempty"`
}

// FromTrustedSource reports whether the host stamped the source trusted. A nil marker (pre-marker row) reads as false
// until Book.Stored backfills qualifying legacy rows.
func (it *InboxItem) FromTrustedSource() bool {
	return it.SourceTrusted != nil && *it.SourceTrusted
}

// JoinTrust downgrades a trusted survivor's marker when a member whose body is merged came from the same source name
// and is itself untrusted. Legacy rows reach the merge only after Stored backfills the built-in Lark connector; a nil
// marker that survived that backfill means the row is genuinely unrecognized (for example a plugin-only grouping), so
// FromTrustedSource reads it as untrusted. Other source names never downgrade, and the marker is never upgraded.
func (it *InboxItem) JoinTrust(member *InboxItem) {
	if it.Source != member.Source || !it.FromTrustedSource() || member.FromTrustedSource() {
		return
	}
	v := false
	it.SourceTrusted = &v
}

type InboxTaskEventMark struct {
	TaskID assistantwire.TaskID `json:"task_id"`
	Key    string               `json:"key"`
	WakeAt *time.Time           `json:"wake_at,omitempty"`
}

type InboxMail struct {
	AccountID  string                    `json:"account_id"`
	Mailbox    string                    `json:"mailbox"`
	Generation uint32                    `json:"generation,omitempty"` // follows known UIDVALIDITY changes in this mailbox
	UIDs       []uint32                  `json:"uids"`                 // oldest first
	MessageID  string                    `json:"message_id"`
	From       assistantwire.MailAddress `json:"from"`
	Direct     bool                      `json:"direct,omitempty"` // to me, not cc / a list
	Thread     string                    `json:"thread"`           // normalized subject: replies join the same item
}

// Open: not filed, and not a member of a merged row (inbox_merge.go): a member is hidden and its survivor stands for it.
func (it *InboxItem) Open() bool { return it.DoneAt == nil && it.MergedInto == "" }

// Tiered: the item has a tier for what it holds now, the model's (TriagedAt) or, while the model fails on it, the
// rules' (RuleOf).
func (it *InboxItem) Tiered() bool { return it.TriagedAt == it.Last || it.RuleOf == it.Last }

// ConversationOf is where a chat item opens in its messaging source: the source is the connector's id ("lark", the
// Lark extension's source of the same id), the account the one the apps would pass as ol_account.
func ConversationOf(it *InboxItem) *wire.MessagingConversationRef {
	if it.Lark == nil || it.Lark.FeedID == "" || it.Source == "" {
		return nil
	}
	ref := &wire.MessagingConversationRef{Source: it.Source, ID: it.Lark.FeedID, StartPosition: it.Lark.StartPosition,
		ReadPosition: it.Lark.ReadPosition, MentionPosition: it.Lark.MentionPosition}
	if it.Lark.OLAccount > 0 {
		ref.Account = strconv.Itoa(it.Lark.OLAccount)
	}
	return ref
}

// LarkAccount is the gateway account a Feishu item came from, 0 for any other. Zero in rows from before accounts were
// recorded is account 1.
func (it *InboxItem) LarkAccount() int {
	if it.Lark == nil {
		return 0
	}
	return max(it.Lark.AccountID, 1)
}

// AskedWith tells the item which account the hub asks with unless told otherwise: its own is named only when it is another.
func (it *InboxItem) AskedWith(account int) {
	if it.Lark == nil {
		return
	}
	it.Lark.OLAccount = 0
	if a := it.LarkAccount(); a != account {
		it.Lark.OLAccount = a
	}
}

// ShownMailBodyTruncated is mail_body_truncated as GET /api/v1/inbox/{id} carries it beside the context: whether the
// stored text is a clipped copy of the newest mail (true), all of it (false), or not known (nil). The stored flag
// answers only for the text readMailBody wrote: while a newer mail's body is still unread the context is the
// mailbox's snippet, and a merged row's context also holds its members' text, so "whole" is not claimed for those.
func (it *InboxItem) ShownMailBodyTruncated() *bool {
	if it.Mail == nil || it.MailBodyTruncated == nil || it.BodyOf != it.Last {
		return nil
	}
	if !*it.MailBodyTruncated && len(it.MergedFrom) > 0 {
		return nil
	}
	clipped := *it.MailBodyTruncated
	return &clipped
}

// Shown is the item as its own page shows it: the listed item with its context and, for a mail, whether that text
// was clipped. Nothing else Listed leaves out comes back.
func (it *InboxItem) Shown() InboxItem {
	c := it.Listed()
	c.Context, c.MailBodyTruncated = it.Context, it.ShownMailBodyTruncated()
	return c
}

// SourceCopy is a read-only deep copy of it for a reply or sender check to read while collection mutates the live item.
// Under b.mu. The process-local fields the reflection copy cannot rewrite are detached too: captured moves, the
// attempts' frozen transport mentions and the live timing stages.
func (it *InboxItem) SourceCopy() InboxItem {
	c := inboxread.Clone(*it)
	c.externalMoves = inboxread.Clone(it.externalMoves)
	for i, a := range c.SuggestionAttempts {
		if a != nil {
			c.SuggestionAttempts[i] = a.Detached()
		}
	}
	return c
}

// ExtensionSlotCopy keeps the full inbox.item record except for the draft
// caller stored on a suggestion and its frozen proposals. Under b.mu.
func (it *InboxItem) ExtensionSlotCopy() InboxItem {
	c := it.SourceCopy()
	c.SourceTrusted = nil // the extension slot never receives the host marker
	if g := c.Suggestion; g != nil {
		g.onDemandExtension, g.onDemandExtensionName = "", ""
	}
	for _, attempt := range c.SuggestionAttempts {
		if attempt != nil && attempt.Proposal != nil {
			attempt.Proposal.onDemandExtension, attempt.Proposal.onDemandExtensionName = "", ""
		}
	}
	return c
}

// Listed is the item as the list shows it (no context), returned as an independent read-only clone via inboxread.Clone.
func (it *InboxItem) Listed() InboxItem {
	c := *it
	c.SourceTrusted = nil // internal marker never in client data
	c.SuggestionAttempts = ListedSuggestionAttempts(it.SuggestionAttempts)
	c.Context, c.Last, c.TriagedAt, c.BodyOf, c.JudgedAt, c.Rules, c.ArrivedOf, c.FolderOf = "", "", "", "", "", "", "", ""
	c.LastAlias = ""
	c.TriageRev, c.SettledOf, c.TaskEventMarks, c.RuleOf, c.RepliedOf = 0, "", nil, "", ""
	c.GroupSummaryPending = false
	c.OwnerResponse = nil
	c.VisibilityContentRefs = nil
	c.ArrivedAt, c.timing = time.Time{}, inboxreconcile.Stages{}
	c.Meta, c.Group, c.MailReceipts = nil, nil, nil
	c.ExternalReview, c.ExternalReviewGen = nil, 0
	c.ExternalAsked, c.ExternalRouteOf, c.externalMoves, c.externalChecking = "", "", nil, false
	c.ChainSeq, c.SuggestSeq = 0, 0
	c.ReplyApproval, c.ReplyPolicy = nil, nil
	c.ReplyContentSources, c.ReplyContextTruncated, c.MailBodyTruncated = nil, false, nil
	c.ReplyInstruction, c.RejectedReplyDraft, c.RejectedReplyDrafts, c.HandedDrafts, c.HandedCards = nil, "", nil, nil, nil
	c.Status = it.Section()
	c.Mentioned = inboxcontext.ItemMentioned(it.Kind, it.Lark, it.Doc, it.Moment)
	c.Now, c.TitleBy = it.NowKey(), ""
	if it.DoneBy == "replied" && it.DoneAt != nil && it.HasChainEventAt(ChainSelfReplied, *it.DoneAt) {
		// Older clients treat "replied" as a sent receipt for every draft on the item.
		c.Done(*it.DoneAt, "source_replied")
	}
	c.PreMergeTitle, c.PreMergeTitleBy, c.MergeTitle = "", "", ""
	c.Chain, c.Preview = ListedChain(it), it.SourcePreview()
	c.Handoffs = inboxreconcile.ListedHandoffs(it.Handoffs)
	if g := CurrentSuggestion(it); g != nil {
		g := *g
		g.TargetStale = !g.Handback && it.Mail == nil && g.MailTarget == nil && ReplySuggestionTargetChanged(it, &g)
		g.Cwd = ""
		g.MailTarget = nil // the reply's internal conflict check, not a client's target to choose
		g.Owner, g.SourceOf, g.ReplyInstruction, g.ToneCard, g.DraftSeq, g.DraftSeqKnown = nil, "", "", proto.ToneCardRef{}, 0, false
		g.OnDemand, g.ReplyPublicationPending, g.ReplyPublicationFailed, g.ComposeAnnotated = false, false, false, false
		if g.PublishedByExtension == "" && g.onDemandExtension != "" {
			g.PublishedByExtension, g.PublishedByExtensionName = g.onDemandExtension, g.onDemandExtensionName
		}
		g.onDemandExtension, g.onDemandExtensionName = "", ""
		g.ReplyPolicy, g.TelemetryLintReport = nil, nil
		g.InboxSuggestionOffers = SuggestionOffers(&g)
		c.Suggestion = &g
		if c.Handling == nil && g.Conversation == nil && it.Agent != nil { // an old draft: its conversation is done with this round
			c.Handling = &assistantwire.InboxHandling{Owner: HandlingOwner, State: HandlingDone, MachineID: it.Agent.MachineID, SessionID: it.Agent.SessionID}
		}
	}
	c.Mutes = MutesOf(it)
	c.InboxItemOffers = ItemOffers(it)
	c.Version = VersionOf(it)
	c.Conversation = ConversationOf(it)
	if it.Source == "lark" && it.Lark != nil {
		c.AvatarURL = extwire.LarkAvatarURL(it.Avatar, it.Lark.AccountID)
	}
	if it.Agent != nil {
		a := *it.Agent
		a.TaskMatchOf, a.TaskMatchHigh = "", false
		if g := CurrentSuggestion(it); g != nil && SuggestionAttempt(it, g.Version) != nil {
			// Old clients send the unversioned draft through /reply. Once a version has a confirmed attempt,
			// only its versioned retry can preserve the frozen payload and original send identity.
			a.Draft, a.Note, a.Changes = "", "", nil
			if a.State == AgentDrafted {
				a.State = AgentSkipped
			}
		}
		a.Pending, a.Wake, a.SentOf, a.Lost, a.RecoveryAttempts, a.TurnRetries = nil, false, "", nil, 0, 0
		a.SpawnedTodoIDs = nil
		a.ProcessingTurn, a.ToneCard = "", proto.ToneCardRef{}
		a.InterruptedByDisable = false
		a.DeferredAt, a.WakeSlot = nil, false
		a.AutoAgentNotify, a.AutoStartOf, a.DebounceUntil = nil, "", time.Time{}
		c.Agent = &a
	}
	if it.TodoForward != nil {
		tf := *it.TodoForward
		tf.Last = ""
		c.TodoForward = &tf
	}
	if len(it.Translations) > 0 { // the list shows subject and preview; the body is fetched when the mail opens
		c.Translations = map[string]*assistantwire.InboxTranslation{}
		for k, t := range it.Translations {
			if t != nil && t.Of == it.Last {
				c.Translations[k] = &assistantwire.InboxTranslation{Subject: t.Subject, Preview: t.Preview, Clipped: t.Clipped}
			}
		}
	}
	if it.Connector != nil {
		k := *it.Connector
		k.OwnerPromise = nil // scoped source receipt for server actions, not a client target
		// The apps get the picture's hub path, never the source's value (docs/protocol/protocol.md "Avatars").
		k.AvatarURL, k.Avatar = extwire.AvatarURL(it.Source, k.Avatar), ""
		c.Connector = &k
	}
	return inboxread.Clone(c)
}

// Arrived stamps when the item came to hold what it holds (ArrivedAt), the first time it is listed or saved so. Under
// b.mu.
func (it *InboxItem) Arrived(now time.Time) {
	if it.ArrivedOf != it.Last || it.ArrivedAt.IsZero() {
		it.ArrivedOf, it.ArrivedAt = it.Last, now
	}
}

// ArrivedAfter: the item took what it holds after asOf (or has not been stamped yet: it is coming in now). Under b.mu.
func (it *InboxItem) ArrivedAfter(asOf time.Time) bool {
	return it.ArrivedOf != it.Last || it.ArrivedAt.After(asOf)
}

func (it *InboxItem) Done(at time.Time, by string) {
	if it.DoneAt == nil {
		it.InvalidateExternalReview()
	}
	t := at
	it.DoneAt, it.DoneBy = &t, by
}

func (it *InboxItem) Reopen() {
	if it.DoneAt != nil {
		it.InvalidateExternalReview()
		it.RetireTurn(true)
	}
	it.ClearDoneMarker()
}

// ClearDoneMarker drops only the done stamp, with no review or turn side effects. The bulk move-back path has always
// done exactly this, so its behavior stays byte-identical.
func (it *InboxItem) ClearDoneMarker() {
	it.DoneAt, it.DoneBy = nil, ""
}

// What an Inbox item offers the user now, decided here once for every client (#19151, docs/assistant/inbox.md "Item
// actions"; the rules are internal/assistant/inboxoffer's): can_reply and can_draft on every listed item, actions on its
// suggestion, and on the item's own page the hand-off presets and targets. The list's kept bytes depend on the item
// alone (inbox_list_memo.go), so the item's offers read only the item: the live reply policy, the visibility settings
// and the hub's module flags are still applied when the user acts (POST …/draft re-checks the policy; a client hides a
// mail's reply while the hub's mail module is off, as for every mail surface).

// ItemOffers are what Listed writes as the item's can_reply and can_draft.
func ItemOffers(it *InboxItem) assistantwire.InboxItemOffers {
	var r inboxofferadapt.Reply
	// The order the reply route tries (replyInboxDoFull): a connector's thread, the extension that took Lark over, mail.
	switch {
	case it.Connector != nil:
		r.Connector(it.Connector.CanReply)
	case MigratedThread(it) != "":
		r.Thread()
	case it.Mail != nil:
		r.Mail()
	}
	if it.DoneAt != nil {
		r.Done()
	}
	if g := CurrentSuggestion(it); g != nil {
		r.Suggestion(g.Kind, g.Handback)
	}
	if it.VisibilityExcluded {
		r.Quarantined()
	}
	if route := ListedReplyRoute(it); route != "" {
		r.Policy(route)
	}
	return r.Offers()
}

// ListedReplyRoute is the reply policy's route for exactly what the item holds now: the compiled snapshot's, else the
// legacy classification's, and "" when neither was made for its current content (new messages since, or never
// classified: the draft route classifies it then).
func ListedReplyRoute(it *InboxItem) string {
	if snap := it.ReplyPolicy; snap != nil && snap.Route != "" {
		if snap.ContentVersion == ReplyPolicyContentVersion(it) {
			return snap.Route
		}
		return ""
	}
	if it.ReplyMode != "" && it.ReplyClassifiedOf == ReplyPolicyContentVersion(it) {
		return it.ReplyMode
	}
	return ""
}

// SuggestionOffers are what Listed writes as the suggestion's actions.
func SuggestionOffers(g *InboxSuggestion) assistantwire.InboxSuggestionOffers {
	if g.TargetStale {
		return assistantwire.InboxSuggestionOffers{Actions: []assistantwire.InboxSuggestionAction{assistantwire.InboxSuggestionActionReject}}
	}
	return inboxofferadapt.Suggestion(g.Kind, g.Handback)
}

// RuleTierProvisional says that the item's rule tier only stands in for the model's: it is asked again until processing or
// a follow-up owns that activity.
func (it *InboxItem) RuleTierProvisional() bool {
	return it.Open() && it.RuleOf == it.Last && it.TriagedAt != it.Last && it.Context != "" && !it.HandlesNewMessages() &&
		it.Follow == nil && (it.Agent == nil || it.Agent.SessionID == "" || it.Agent.Of != it.Last)
}

// KeepsWords protects the user's wording, merged wording and a processing conversation's current summary.
func (it *InboxItem) KeepsWords() bool {
	a := it.Agent
	return it.TitleBy == TitleByUser || it.TitleBy == TitleByMerged || it.TitleBy == TitleByAssistant &&
		(it.HandlesNewMessages() || a != nil && a.SessionID != "" && a.Of == it.Last)
}
