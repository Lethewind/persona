package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
)

// InboxConnector is an item's thread in a connector and how it is answered.
type InboxConnector struct {
	ReleaseEntity *connectorwire.ReleaseEntity `json:"release_entity,omitempty"`
	PreviewMedia  []connectorwire.ThreadMedia  `json:"preview_media,omitempty"`
	Thread        string                       `json:"thread"`
	Label         string                       `json:"label,omitempty"` // the row's tag: "Review requested"
	URL           string                       `json:"url,omitempty"`   // the thread on the web, opened in the app
	ThreadState   string                       `json:"thread_state,omitempty"`
	// HeadOID is provider facts already fetched by the connector, retained for task-bound evidence observations.
	HeadOID  connectorwire.ConnectorCommitOID `json:"head_oid,omitempty"`
	OpenURL  string                           `json:"open_url,omitempty"` // a link the system opens (sms:…), not the app
	ReplyTo  string                           `json:"reply_to,omitempty"` // where a reply goes and who sees it
	CanReply bool                             `json:"can_reply,omitempty"`
	// Avatar is the thread's picture as its connector names it (InboxThing.Avatar: a media ref or an https address),
	// kept, not listed. AvatarURL is what the apps load it from instead, listed only: the avatars route's path
	// (extwire.AvatarURL, docs/protocol/protocol.md "Avatars"); without one they draw the initial. Both apart from the
	// item's own Avatar (Feishu's URL).
	Avatar    string `json:"avatar,omitempty"`
	AvatarURL string `json:"avatar_url,omitempty"`
	// RuleTier is the connector's tier for triage without a model.
	RuleTier string `json:"rule_tier,omitempty"`
	// OwnerAssigned preserves a source-verified responsibility card's sender-mute exception.
	OwnerAssigned bool `json:"owner_assigned,omitempty"`
	// Replay identifies an exact recovered move until ordinary activity advances the row.
	Replay bool `json:"replay,omitempty"`
	// Tags are what the thread is about (its repository, chat, sender…): what it can be muted by.
	Tags         []connectorwire.Tag         `json:"tags,omitempty"`
	OwnerPromise *connectorwire.OwnerPromise `json:"owner_promise,omitempty"`
	// Channel is the conversation of the connector the thread is in (InboxThing.Channel), listed for the apps'
	// "By channel" groups and matched by an Inbox scope (inbox_scope.go). None unless the connector names one.
	Channel *connectorwire.ThingChannel `json:"channel,omitempty"`
}

// InboxMergeRef names a member of a merged row.
type InboxMergeRef struct {
	ID          string `json:"id"`
	Source      string `json:"source"`
	AccountName string `json:"account_name,omitempty"`
	Title       string `json:"title,omitempty"`
}

// InboxFollow is what a matter waits on: who or what (Who, in the user's words), the next step (Next), when to look
// at it again (CheckAt), how many times in a row it was looked at again with nothing new (Checks), and whether that
// time came with nobody to look (Due: the AI twin was off, so it went back to the user).
type InboxFollow struct {
	Who         string                 `json:"who,omitempty"`
	Next        string                 `json:"next,omitempty"`
	CheckAt     *time.Time             `json:"check_at,omitempty"`
	Checks      int                    `json:"checks,omitempty"`
	Due         bool                   `json:"due,omitempty"`
	TargetKind  InboxFollowTargetKind  `json:"target_kind,omitempty"`
	TaskID      TaskID                 `json:"task_id,omitempty"`
	ExternalRef InboxFollowExternalRef `json:"external_ref,omitempty"`
}

// InboxHandling is the processing conversation bound to an event.
type InboxHandling struct {
	Owner     string     `json:"owner"`
	State     string     `json:"state"`
	MachineID string     `json:"machine_id,omitempty"`
	SessionID string     `json:"session_id,omitempty"`
	Since     *time.Time `json:"since,omitempty"`
	Error     string     `json:"error,omitempty"`
}

// InboxHandoff is one hand-off of the event to Persona's main conversation (POST /api/v1/inbox/{id}/handoff): that
// conversation may write back with inbox_suggest. Op is the request's client id (a repeat sends nothing): kept, not
// listed.
type InboxHandoff struct {
	MachineID string    `json:"machine_id"`
	SessionID string    `json:"session_id"`
	At        time.Time `json:"at"`
	Op        string    `json:"op,omitempty"`
	// PendingSuggestion coalesces explicit Wrap up requests until this conversation offers a result. SourceOf is
	// the incoming source snapshot before the handoff send, not a read/triage stamp; both are kept, not listed.
	PendingSuggestion bool   `json:"pending_suggestion,omitempty"`
	SourceOf          string `json:"source_of,omitempty"`
}

type InboxLark struct {
	AccountID int `json:"account_id,omitempty"` // zero in legacy rows means primary account 1
	// OLAccount is what the apps pass as ol_account to the /api/v1/lark routes about this item: AccountID when that
	// is not lark.account, else zero (larkRequestAccount).
	OLAccount       int    `json:"ol_account,omitempty"`
	FeedID          string `json:"feed_id"`
	IsGroup         bool   `json:"is_group"`
	IsTopic         bool   `json:"is_topic,omitempty"`
	StartPosition   string `json:"start_position,omitempty"`   // the first new message (open the chat there)
	ReadPosition    string `json:"read_position,omitempty"`    // the chat's read position in Feishu, as of the last collection
	MentionPosition string `json:"mention_position,omitempty"` // the unread @me
	AtAll           bool   `json:"at_all,omitempty"`
	AtMe            bool   `json:"at_me,omitempty"` // an unread @me (not only @all): kept while the item is open
	// ReplyTo is the newest message from someone else; ThreadKind says where it sits: "" in the chat, "topic" in a
	// topic group's topic, "thread" in a thread of a normal group. A reply from the inbox goes there (the plugin's).
	ReplyTo    string `json:"reply_to,omitempty"`
	ThreadKind string `json:"thread_kind,omitempty"`
	// SenderID is who sent the newest message from someone else (a group's sender, to mute them).
	SenderID string `json:"sender_id,omitempty"`
}

// InboxMoment is a company-feed item: which post, what happened, and which comment the reply answers.
type InboxMoment struct {
	PostID    string     `json:"post_id"`
	Notice    string     `json:"notice"`              // the newest one's kind: comment | reply | atInPost | atInComment
	Notices   []string   `json:"notices"`             // notification ids in the item, oldest first
	ReplyTo   string     `json:"reply_to,omitempty"`  // the comment "Send" replies to; "" comments on the post itself
	MyPost    bool       `json:"my_post,omitempty"`   // the post is mine
	PostText  string     `json:"post_text,omitempty"` // as the notification quotes it
	Anonymous bool       `json:"anonymous,omitempty"` // the newest actor posted anonymously
	ReadAt    *time.Time `json:"read_at,omitempty"`   // when the comments were last read
}

// DocChange moves one row's status (the user's tap, or the AI twin's proposal).
type DocChange struct {
	Ref   string `json:"ref"`
	Field string `json:"field"`
	Value string `json:"value"`
}

// DocReply is where the reply to a document item goes.
type DocReply struct {
	Kind   string `json:"kind"` // thread | record | cell | doc
	Label  string `json:"label"`
	Thread string `json:"thread,omitempty"`
	Table  string `json:"table,omitempty"`
	Record string `json:"record,omitempty"`
	Sheet  string `json:"sheet,omitempty"`
	Row    int    `json:"row,omitempty"`
	Column int    `json:"column,omitempty"`
}

type DocOption struct {
	Name  string `json:"name"`
	Color string `json:"color,omitempty"` // #rrggbb
}

// DocStatus is one status column of a row: its value and what it can be moved to.
type DocStatus struct {
	Field   string      `json:"field"` // Base field id / sheet column from 0
	Name    string      `json:"name"`
	Value   string      `json:"value"`
	Options []DocOption `json:"options"`
}

type DocField struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// DocRow is a sheet row / Base record that mentions me.
type DocRow struct {
	Ref    string      `json:"ref"` // Base: tbl…/rec…; sheet: <tab id>!<row from 0>
	Table  string      `json:"table,omitempty"`
	Title  string      `json:"title"`
	Fields []DocField  `json:"fields,omitempty"`
	Status []DocStatus `json:"status,omitempty"`
}

// InboxDoc is a document item: which document, what happened, the rows about me and where a reply goes.
type InboxDoc struct {
	URL      string `json:"url"`            // as the notification links it (a wiki link stays one)
	Link     string `json:"link,omitempty"` // the document behind it (/sheets/…, /base/…, /docx/…)
	Type     string `json:"type"`           // docx | doc | sheet | base | other
	Notice   string `json:"notice"`         // mention | comment | reply | share
	NoticeID string `json:"notice_id"`
	// AccountID is the extension's account key for a document outside the legacy account; zero keeps the old unqualified thread.
	AccountID int        `json:"account_id,omitempty"`
	Quote     string     `json:"quote,omitempty"` // passage the comment is attached to; empty means whole document
	Rows      []DocRow   `json:"rows,omitempty"`
	Reply     *DocReply  `json:"reply,omitempty"` // where "Send" posts the reply; nil: nowhere
	Error     string     `json:"error,omitempty"` // the document could not be read
	ReadAt    *time.Time `json:"read_at,omitempty"`
}

// InboxTranslation is one item's translation into one language.
type InboxTranslation struct {
	Subject          string `json:"subject"`
	Preview          string `json:"preview"`
	Text             string `json:"text,omitempty"` // the whole body; not in the list
	Clipped          bool   `json:"clipped,omitempty"`
	ModelFingerprint string `json:"model_fingerprint,omitempty"`
	Of               string `json:"of,omitempty"` // the item's Last it translates
}

// InboxGroup is an event's place: the connector that writes it and the conversation (thread) it is in.
type InboxGroup struct {
	Connector string `json:"connector"`
	Thread    string `json:"thread"`
}

// InboxSuggestionLink is one structured clickable artifact or reference link surfaced on an Inbox suggestion card
// (such as a Feishu sheet/doc, dashboard, or PR), preserved independently of the 600-rune note limit.
type InboxSuggestionLink struct {
	Title string `json:"title,omitempty"`
	URL   string `json:"url"`
}
