package convsrc

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Conversation is one of the user's conversations with the assistant, as a reader lists it.
type Conversation struct {
	ID      string // the reader's own id; the chat is Prefix + ID
	Title   string
	Updated time.Time // its last activity
	Origin  string    // hub conversation origin: user, channel, extension, spawned, task…
	Space   string    // assistant space slug ("": main space, "health", "finance"…)
}

// Reader is where the conversations come from: the hub (assistant.read, nwverse/persona#1292) or, offline, a copy of
// the assistant's transcripts. Both give only words: the user's messages and the assistant's replies, in time order.
type Reader interface {
	// Conversations are those active in [since, until) (until zero: up to now).
	Conversations(ctx context.Context, since, until time.Time) ([]Conversation, error)
	// Messages are one conversation's turns in [since, until).
	Messages(ctx context.Context, id string, since, until time.Time) ([]Turn, error)
}

// ErrNoAccess: the hub does not give this extension the assistant's conversations (an older hub without
// assistant.read, or the user did not grant it). The curator then goes on without them.
var ErrNoAccess = errors.New("no access to the assistant's conversations")

// ErrAway: the assistant (its manager or its computer) is not connected now; try again on the next run.
var ErrAway = errors.New("the assistant is away")

// ErrReadRefused: the hub explicitly refused reading a single conversation's messages (for example,
// bad_request for a non-root physical segment of a logical conversation, forbidden/permission_denied,
// refused, conversation_deleted, or not_found). Aliases kbsrc.ErrReadRefused so callers can match either.
var ErrReadRefused = kbsrc.ErrReadRefused

// Origins of a conversation opened directly by the user: in the app, with a channel's /new, or from a space
// extension (space-conversations). Spawned supervisor conversations and space-tagged interactive task conversations
// (such as health workout debriefs) are additionally admitted when they contain genuine human RoleUser turns,
// filtering out pure automated relays and task templates.
var userOrigins = []string{"user", "channel", "extension"}

// UserOrigin says whether a conversation of this origin was opened directly by the user.
func UserOrigin(origin string) bool { return slices.Contains(userOrigins, origin) }

var (
	spaceTagRe      = regexp.MustCompile(`(?i)(?:^|[\s\[\(（【/])space\s*[:：/]\s*([a-z0-9][a-z0-9_-]{0,31})`)
	automatedTurnRe = regexp.MustCompile(`(?i)\bconversation_send\b|\[(?:scheduled|cron|heartbeat)\]|` +
		`\b(?:scheduled\s+(?:patrol|check|run|task|export)|automated\s+relay|system\s+heartbeat)\b|` +
		`定时(?:巡检|任务触发|汇总任务|导出任务)|自动(?:化中继|巡检开始|触发任务)|` +
		`开始本次训练复盘任务|请按模板(?:询问|记录|输出|生成)`)
)

// InferSpace extracts a normalized space slug from a conversation's id or title (e.g. "SPACE:health",
// "[space:finance]", or "workout-*" health debrief tasks). Returns "" for the main space.
func InferSpace(id, title string) string {
	for _, s := range []string{title, id} {
		if m := spaceTagRe.FindStringSubmatch(s); m != nil {
			return strings.ToLower(strings.TrimSpace(m[1]))
		}
	}
	lowID := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(id, Prefix)))
	if strings.HasPrefix(lowID, "workout-") {
		return "health"
	}
	return ""
}

func firstSpace(candidates ...string) string {
	for _, s := range candidates {
		if s = strings.ToLower(strings.TrimSpace(s)); s != "" {
			return s
		}
	}
	return ""
}

func isAutomatedTurn(text string) bool {
	return automatedTurnRe.MatchString(strings.TrimSpace(text))
}

func hasRealUserTurn(turns []Turn) bool {
	for _, tu := range turns {
		if tu.User && strings.TrimSpace(tu.Text) != "" && !isAutomatedTurn(tu.Text) {
			return true
		}
	}
	return false
}

// ConversationMeta returns the cached Conversation metadata (Origin, Space, Title, Updated) for chatID (with or
// without Prefix) from the last Recent call.
func (s *Source) ConversationMeta(chatID string) (Conversation, bool) {
	if s == nil {
		return Conversation{}, false
	}
	key := chatID
	if !strings.HasPrefix(key, Prefix) {
		key = Prefix + key
	}
	s.mu.Lock()
	c, ok := s.known[key]
	s.mu.Unlock()
	return c, ok
}

// SpaceOf returns the normalized space slug for a persona conversation chatID ("": main space).
func (s *Source) SpaceOf(chatID string) string {
	if c, ok := s.ConversationMeta(chatID); ok {
		return c.Space
	}
	return ""
}

// hubConversation embeds wire.AssistantConversation (which carries Space and
// Project directly from the SDK) and retains optional legacy OriginSpace for
// baseline Hub.Conversations space inference on older hubs.
type hubConversation struct {
	wire.AssistantConversation
	OriginSpace string `json:"origin_space,omitempty"`
}

type hubConversationsResult struct {
	Items      []hubConversation `json:"items"`
	Total      int               `json:"total"`
	NextOffset *int              `json:"next_offset,omitempty"`
}

// ConversationPlace holds the hub's authoritative space and bound project slug
// for one assistant conversation returned by assistant.conversations.
type ConversationPlace struct {
	ID      string
	Space   string
	Project string
}

// ConversationPlacesDefaultSince is the fixed early RFC 3339 lower bound
// passed to assistant.conversations (with include_archived=true and limit=200
// pagination) because the hub requires a non-empty RFC 3339 since parameter
// even when scanning archived historical conversations for wire alignment.
const ConversationPlacesDefaultSince = "2020-01-01T00:00:00Z"

// maxConversationPlacePages bounds assistant.conversations pagination during
// coordinate-cache refreshes so an unexpected next_offset cannot loop forever.
const maxConversationPlacePages = 200

// ErrConversationPlacesTruncated is returned by Hub.ConversationPlaces when
// pagination reaches maxConversationPlacePages while the hub still reports a
// next_offset, so callers never silently treat a partial conversation table as
// complete.
var ErrConversationPlacesTruncated = errors.New("assistant.conversations exceeded page limit")

// SessionPlace holds one resolved coordinate record returned by
// assistant.session_places verbatim without trimming, lowercasing, or
// whitespace rewriting.
type SessionPlace struct {
	ID        string
	LogicalID string
	Found     bool
	Main      bool
	Space     string
	Project   string
}

// maxSessionPlacesBatch bounds each assistant.session_places RPC request to
// the schema limit (assistant.schema.json maxItems: 200).
const maxSessionPlacesBatch = 200

// Hub reads the conversations with assistant.conversations, assistant.messages,
// and assistant.session_places (scope assistant.read).
type Hub struct{ H *ext.Hub }

func (h Hub) Conversations(ctx context.Context, since, until time.Time) ([]Conversation, error) {
	// Include archived conversations: without the flag the hub lists only live conversations, so every
	// archived Persona assistant conversation (all runtimes) is missed by daily, backfill and rerun reads.
	p := wire.AssistantConversationsParams{Since: since.UTC().Format(time.RFC3339), Limit: 200, IncludeArchived: true}
	if !until.IsZero() {
		p.Until = until.UTC().Format(time.RFC3339)
	}
	var out []Conversation
	for {
		var r hubConversationsResult
		if err := h.H.Call(ctx, "assistant.conversations", p, &r); err != nil {
			return out, mapErr(err)
		}
		for _, c := range r.Items {
			if c.Updated.Before(since) {
				continue
			}
			space := firstSpace(c.Space, c.OriginSpace, InferSpace(c.ID, c.Title))
			switch {
			case UserOrigin(c.Origin):
				// User-opened main, channel, or space-extension conversation.
			case c.Origin == "spawned":
				// Business supervisor conversation: admit only when genuine human RoleUser input exists.
				turns, err := h.Messages(ctx, c.ID, since, until)
				if errors.Is(err, ErrAway) {
					return out, err
				}
				if err != nil || !hasRealUserTurn(turns) {
					continue
				}
			case c.Origin == "task":
				// Space-scoped interactive task conversation (e.g. SPACE:health workout debriefs): require both
				// an explicit space marker and genuine human interactive turns.
				if space == "" {
					continue
				}
				turns, err := h.Messages(ctx, c.ID, since, until)
				if errors.Is(err, ErrAway) {
					return out, err
				}
				if err != nil || !hasRealUserTurn(turns) {
					continue
				}
			default:
				continue
			}
			out = append(out, Conversation{ID: c.ID, Title: c.Title, Updated: c.Updated, Origin: c.Origin, Space: space})
		}
		if r.NextOffset == nil || *r.NextOffset <= p.Offset {
			return out, nil
		}
		p.Offset = *r.NextOffset
	}
}

// ConversationPlaces pages assistant.conversations (with include_archived=true
// and limit=200) from since without fetching message bodies, returning the
// hub's authoritative space and project coordinates verbatim for wire node-ID
// alignment (no trimming, lowercasing, or whitespace rewriting).
func (h Hub) ConversationPlaces(ctx context.Context, since time.Time) ([]ConversationPlace, error) {
	if h.H == nil {
		return nil, ErrNoAccess
	}
	sinceStr := ConversationPlacesDefaultSince
	if !since.IsZero() {
		sinceStr = since.UTC().Format(time.RFC3339)
	}
	p := wire.AssistantConversationsParams{
		Since:           sinceStr,
		Limit:           200,
		IncludeArchived: true,
	}
	seen := make(map[string]bool)
	var out []ConversationPlace
	for page := 0; page < maxConversationPlacePages; page++ {
		r, err := h.H.AssistantConversations(ctx, p)
		if err != nil {
			return out, mapErr(err)
		}
		for _, c := range r.Items {
			id := c.ID
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			project := c.Project
			space := c.Space
			if c.Main {
				space, project = "", ""
			} else if project != "" {
				// Direction-leader conversations always keep space empty.
				space = ""
			}
			out = append(out, ConversationPlace{
				ID:      id,
				Space:   space,
				Project: project,
			})
		}
		if r.NextOffset == nil || *r.NextOffset <= p.Offset {
			return out, nil
		}
		p.Offset = *r.NextOffset
	}
	return out, fmt.Errorf("assistant.conversations exceeded %d pages: %w", maxConversationPlacePages, ErrConversationPlacesTruncated)
}

// SessionPlaces resolves bare conversation or task-session IDs through
// assistant.session_places in bounded batches of at most maxSessionPlacesBatch
// (200), ignoring blank IDs and collapsing exact duplicates in first-seen order.
// Any RPC error aborts and returns a mapped error without partial success so
// callers never overwrite cached coordinates after a transient failure.
func (h Hub) SessionPlaces(ctx context.Context, ids []string) ([]SessionPlace, error) {
	if h.H == nil {
		return nil, ErrNoAccess
	}
	clean := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, raw := range ids {
		if strings.TrimSpace(raw) == "" || seen[raw] {
			continue
		}
		seen[raw] = true
		clean = append(clean, raw)
	}
	if len(clean) == 0 {
		return nil, nil
	}
	out := make([]SessionPlace, 0, len(clean))
	for start := 0; start < len(clean); start += maxSessionPlacesBatch {
		end := min(start+maxSessionPlacesBatch, len(clean))
		r, err := h.H.AssistantSessionPlaces(ctx, wire.AssistantSessionPlacesParams{
			Ids: clean[start:end],
		})
		if err != nil {
			return nil, mapErr(err)
		}
		for _, item := range r.Items {
			id := item.ID.String()
			if id == "" {
				continue
			}
			sp := SessionPlace{
				ID:        id,
				LogicalID: item.LogicalID.String(),
				Found:     item.Found,
			}
			if item.Found {
				sp.Main = item.Main
				sp.Space = item.Space
				sp.Project = item.Project
			}
			out = append(out, sp)
		}
	}
	return out, nil
}

// maxPages bounds one conversation-day's reading: a page can be empty after a long stretch of tool work, so the
// loop follows next_seq, but never forever.
const maxPages = 200

func (h Hub) Messages(ctx context.Context, id string, since, until time.Time) ([]Turn, error) {
	p := wire.AssistantMessagesParams{ID: id, Since: since.UTC().Format(time.RFC3339), Limit: 500}
	if !until.IsZero() {
		p.Until = until.UTC().Format(time.RFC3339)
	}
	var msgs []wire.AssistantMessage
	for i := 0; i < maxPages; i++ {
		r, err := h.H.AssistantMessages(ctx, p)
		if err != nil {
			return nil, mapMessageErr(err)
		}
		msgs = append(msgs, r.Messages...)
		if r.NextSeq == nil || (p.AfterSeq != nil && *r.NextSeq <= *p.AfterSeq) {
			break
		}
		next := *r.NextSeq
		p.AfterSeq = &next
	}
	return fromMessages(msgs), nil
}

// mapMessageErr maps per-conversation assistant.messages RPC errors while preserving the underlying
// *ext.Error in the error chain so callers can still inspect its error code via errors.As.
// Platform logical refusals (including private_segment as well as transient missing_generation or
// unavailable) share Code "bad_request" and wrap ErrReadRefused; daily proportional and retry guards
// protect against dropping a day when bad_request refusals are transient or widespread.
func mapMessageErr(err error) error {
	var e *ext.Error
	if errors.As(err, &e) {
		switch e.Code {
		case wire.AssistantErrorCodeAssistantOffline, wire.AssistantErrorCodeMachineOffline:
			return fmt.Errorf("%w: %w", ErrAway, err)
		case "bad_request", "forbidden", "refused", "conversation_deleted", wire.AssistantErrorCodeNotFound:
			return fmt.Errorf("%w (%s): %w", ErrReadRefused, e.Code, err)
		case wire.ErrorCodePermissionDenied:
			return fmt.Errorf("%w: %w: %w", ErrReadRefused, ErrNoAccess, err)
		case wire.ErrorCodeUnknownMethod, wire.ErrorCodeUnsupported:
			return fmt.Errorf("%w: %w", ErrNoAccess, err)
		}
	}
	return err
}

func mapErr(err error) error {
	var e *ext.Error
	if errors.As(err, &e) {
		switch e.Code {
		case wire.ErrorCodePermissionDenied, wire.ErrorCodeUnknownMethod, wire.ErrorCodeUnsupported:
			return fmt.Errorf("%w: %s", ErrNoAccess, e.Message)
		case wire.AssistantErrorCodeAssistantOffline, wire.AssistantErrorCodeMachineOffline:
			return fmt.Errorf("%w: %s", ErrAway, e.Message)
		}
	}
	return err
}

// fromMessages makes turns of the hub's messages, with the same shaping as a transcript's: the user's messages
// cleaned (the hub has already removed context blocks and Persona's own notices; what it may have missed is removed
// here too) and pasted material cut, the assistant's consecutive replies joined into one and kept head and tail.
func fromMessages(msgs []wire.AssistantMessage) []Turn {
	sort.SliceStable(msgs, func(i, j int) bool { return msgs[i].Seq < msgs[j].Seq })
	var out []Turn
	var reply []string
	var replyAt time.Time
	flush := func() {
		if len(reply) > 0 {
			out = append(out, Turn{At: replyAt, Text: headTail(strings.Join(reply, "\n"))})
			reply = nil
		}
	}
	for _, m := range msgs {
		switch m.Role {
		case wire.AssistantRoleUser:
			flush()
			if text, ok := cleanUser(m.Text); ok && !isAutomatedTurn(text) {
				out = append(out, Turn{At: m.At, User: true, Text: text})
			}
		case wire.AssistantRoleAssistant:
			if t := strings.TrimSpace(m.Text); t != "" {
				if len(reply) == 0 {
					replyAt = m.At
				}
				reply = append(reply, t)
			}
		}
	}
	flush()
	return out
}

// Transcripts reads a copy of the assistant's transcripts (Claude Code JSONL files) in a directory, for offline
// reruns: the same words as assistant.messages gives, cleaned the same way. The directory is only ever read. A
// transcript does not say who opened its conversation, so only sessions Origins names with an admissible origin
// (user/channel/extension, spawned with genuine user turns, or space-tagged task with genuine user turns) are read;
// with no Origins, none is: what cannot be confirmed as the user's is not taken.
type Transcripts struct {
	Dir string
	// Origins: session id (the file's name, or its first characters as in the chat id) → origin, as the hub lists
	// them (assistant.conversations' origin).
	Origins map[string]string
	// Spaces: optional session id (full or short prefix) → space slug ("health", "finance"…).
	Spaces   map[string]string
	sessions map[string]*Session
	meta     map[string]struct{ origin, space string }
	err      error
	loaded   bool
}

func (t *Transcripts) load() (map[string]*Session, error) {
	if !t.loaded {
		t.sessions, t.err = Load(t.Dir)
		t.meta = map[string]struct{ origin, space string }{}
		t.loaded = true
		for id, se := range t.sessions {
			short := strings.TrimPrefix(id, Prefix)
			origin := t.origin(short)
			space := firstSpace(t.space(short), InferSpace(short, se.Name))
			admit := false
			switch {
			case UserOrigin(origin):
				admit = true
			case origin == "spawned":
				admit = hasRealUserTurn(se.Turns)
			case origin == "task":
				admit = space != "" && hasRealUserTurn(se.Turns)
			}
			if !admit {
				delete(t.sessions, id)
				continue
			}
			// Filter automated relay/task-template turns from spawned/task transcripts.
			if origin == "spawned" || origin == "task" {
				filtered := se.Turns[:0:0]
				for _, tu := range se.Turns {
					if tu.User && isAutomatedTurn(tu.Text) {
						continue
					}
					filtered = append(filtered, tu)
				}
				se.Turns = filtered
			}
			t.meta[id] = struct{ origin, space string }{origin: origin, space: space}
		}
	}
	return t.sessions, t.err
}

// origin is a session's origin from Origins, by its full id or the short one ("" when not listed).
func (t *Transcripts) origin(short string) string {
	for id, o := range t.Origins {
		if id == short || strings.HasPrefix(id, short) {
			return o
		}
	}
	return ""
}

// space is a session's space slug from Spaces, by its full id or the short one ("" when not listed).
func (t *Transcripts) space(short string) string {
	for id, sp := range t.Spaces {
		if id == short || strings.HasPrefix(id, short) {
			return sp
		}
	}
	return ""
}

func (t *Transcripts) Conversations(_ context.Context, since, until time.Time) ([]Conversation, error) {
	ss, err := t.load()
	if err != nil {
		return nil, err
	}
	var out []Conversation
	for _, id := range sortedIDs(ss) {
		se := ss[id]
		var last time.Time
		for _, tu := range se.Turns {
			if !tu.At.Before(since) && (until.IsZero() || tu.At.Before(until)) {
				last = tu.At
			}
		}
		if !last.IsZero() {
			m := t.meta[id]
			out = append(out, Conversation{
				ID:      strings.TrimPrefix(id, Prefix),
				Title:   se.Name,
				Updated: last,
				Origin:  m.origin,
				Space:   m.space,
			})
		}
	}
	return out, nil
}

func (t *Transcripts) Messages(_ context.Context, id string, since, until time.Time) ([]Turn, error) {
	ss, err := t.load()
	if err != nil {
		return nil, err
	}
	se := ss[Prefix+id]
	if se == nil {
		return nil, nil
	}
	var out []Turn
	for _, tu := range se.Turns {
		if !tu.At.Before(since) && (until.IsZero() || tu.At.Before(until)) {
			out = append(out, tu)
		}
	}
	return out, nil
}
