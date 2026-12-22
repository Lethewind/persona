package larkcli

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/formats"
	"github.com/nwverse/persona/server/internal/connectorwire"

	"github.com/nwverse/persona/server/internal/cliwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
	"github.com/nwverse/persona/server/internal/prompts"
)

const (
	inboxPollDefault     = 2 * time.Minute
	inboxPollMinimum     = time.Minute
	inboxPageLimit       = 5
	inboxPageLimitMax    = 40
	inboxSeenLimit       = 4096
	inboxTopicLimit      = 2048
	inboxSeedPages       = 2
	inboxInitialLookback = 2 * time.Minute
	// Message search indexes most messages at once but some only minutes later (a direct message was seen
	// arriving in search about ten minutes after it was sent). The cursor keeps this much behind the newest
	// message it saw so a late-indexed one is still inside the next rounds' window; the seen ledger drops
	// what was already collected.
	inboxCursorOverlap = 10 * time.Minute
	// Direct chats are also read from their own history (sweepDirectChats), which has no indexing delay:
	// up to inboxDirectChats per round, rotating through the most recent candidates.
	inboxDirectChats      = 10
	inboxDirectCandidates = 50
	inboxDirectLookback   = 2 * time.Hour
	// The context the models read (contextFor): the current batch and recent background. Keep the background from
	// contextHistory before the first new message, at most contextEarlier messages, but always the last
	// contextEarlierKeep however old (a short answer keeps its question). The chat's page of 40 brought weeks-old
	// messages and cards of thousands of characters into every triage of a quiet chat.
	contextHistory      = 24 * time.Hour
	contextEarlier      = 10
	contextEarlierKeep  = 3
	contextEarlierRunes = 300
	contextNewRunes     = 2000
)

// StateStore is the settings store the Inbox state is kept in (cliwire.StateStore).
type StateStore = cliwire.StateStore

const (
	// Keep the threads at the original key, in the original envelope, so older managers can still load them.
	inboxThingsKey = "connector.larkcli.inbox"
	inboxStateKey  = "connector.larkcli.inbox.progress"
)

type persistedInboxState struct {
	Cursor       string               `json:"cursor,omitempty"`
	PageToken    string               `json:"page_token,omitempty"`
	Topics       []string             `json:"topics,omitempty"`
	Seen         []string             `json:"seen,omitempty"`
	TopicsSeeded bool                 `json:"topics_seeded,omitempty"`
	PromiseOwner string               `json:"promise_owner,omitempty"`
	PromiseSince map[string]time.Time `json:"promise_since,omitempty"`
}

type persistedInboxThings struct {
	Things map[string]connectorwire.InboxThing `json:"things,omitempty"`
}

type legacyInboxState struct {
	persistedInboxState
	persistedInboxThings
}

type inboxGroup struct {
	key       string
	chatID    string
	threadID  string
	chatName  string
	mentioned bool
	addressed bool
	handoff   bool
	pinned    bool
	messages  []adapter.Message
	latest    adapter.Message
	replied   bool
}

// SetStateStore attaches the manager's Postgres-backed settings store. Tests
// may omit it; the bounded state then remains in memory for that connector
// lifetime.
func (c *Connector) SetStateStore(store StateStore) {
	c.inboxMu.Lock()
	c.inboxStore = store
	c.inboxStateLoaded = false
	c.inboxMu.Unlock()
}

// SetInboxSource configures coexistence with the Lark gateway. The callback is
// evaluated at collection time because an extension can appear, disappear, or
// lose its login after the connector is constructed.
func (c *Connector) SetInboxSource(prefer string, gatewayAvailable func(context.Context) bool) {
	c.inboxMu.Lock()
	c.inboxPrefer = prefer
	c.gatewayAvailable = gatewayAvailable
	c.inboxMu.Unlock()
}

// SetPollInterval changes the Inbox poll period. Values below one minute are
// clamped to the protocol's minimum; zero restores the two-minute default.
func (c *Connector) SetPollInterval(interval time.Duration) {
	c.inboxMu.Lock()
	defer c.inboxMu.Unlock()
	if interval <= 0 {
		interval = inboxPollDefault
	}
	if interval < inboxPollMinimum {
		interval = inboxPollMinimum
	}
	c.inboxPoll = interval
}

// Poll performs one bounded Inbox round for both chat messages and watched
// document comments. It is exported for focused connector tests and for
// embedders that already own a scheduler.
func (c *Connector) Poll(ctx context.Context) (bool, error) {
	if c == nil || c.runner == nil {
		return false, &adapter.Error{Kind: adapter.KindNotInstalled}
	}
	if !c.inboxShouldCollect(ctx) {
		c.inboxMu.Lock()
		c.inboxCollecting = false
		c.inboxMu.Unlock()
		c.clearDocumentThings()
		return false, nil
	}
	chatMoved, chatErr := c.pollChat(ctx)
	docMoved := c.pollDocumentsRound(ctx)
	if chatErr != nil {
		return chatMoved || docMoved, chatErr
	}
	return chatMoved || docMoved, nil
}

// pollChat performs the bounded chat Inbox round. Source selection is handled
// by Poll so the document poller and chat poller share one primary-source rule.
func (c *Connector) pollChat(ctx context.Context) (bool, error) {
	auth, err := c.inboxAuth(ctx)
	if err != nil {
		return false, err
	}
	if !auth.LoggedIn || auth.OpenID == "" {
		// A signed-out CLI is represented by connector status; the background
		// watcher waits and lets the user sign in instead of restarting noisily.
		c.inboxMu.Lock()
		c.inboxCollecting = false
		c.inboxMu.Unlock()
		return false, nil
	}

	c.inboxMu.Lock()
	if err := c.loadInboxStateLocked(ctx); err != nil {
		c.inboxMu.Unlock()
		return false, err
	}
	// Older saved things have the source image placeholder but predate typed media.
	// Rebuild only that exact projection locally: no history replay or CLI read.
	previewMoved := false
	for thread, thing := range c.inboxThings {
		if len(thing.PreviewMedia) != 0 {
			continue
		}
		raw, _ := json.Marshal(thing.Preview)
		media := messageImage(adapter.Message{MessageID: thing.Last, MsgType: "image", Content: raw})
		if len(media) == 0 {
			continue
		}
		thing.PreviewMedia = media
		c.inboxThingsForWriteLocked()[thread] = thing
		previewMoved = true
	}
	state := c.inboxState
	pageLimit := c.inboxPageLimit
	if pageLimit <= 0 {
		pageLimit = inboxPageLimit
	}
	if pageLimit > inboxPageLimitMax {
		pageLimit = inboxPageLimitMax
	}
	start := state.Cursor
	if start == "" {
		start = c.currentTime().Add(-inboxInitialLookback).UTC().Format(time.RFC3339)
	}
	seeded := state.TopicsSeeded
	topicsBefore := make(map[string]struct{}, len(c.inboxTopics))
	for topic := range c.inboxTopics {
		topicsBefore[topic] = struct{}{}
	}
	c.inboxMu.Unlock()

	promisesMoved, promiseErr := c.pollOwnerPromises(ctx, auth, c.currentTime())
	promisesMoved = promisesMoved || previewMoved
	c.inboxMu.Lock()
	if c.inboxStore != nil {
		c.inboxPendingMove = c.inboxPendingMove || promisesMoved
		promisesMoved = false
	}
	c.inboxMu.Unlock()

	visibilityEnabled := c.replyVisibilityEnabled()
	if !seeded && !visibilityEnabled {
		// Seed the topic set from the user's own history. Search is bounded just
		// like the live round; later rounds extend it whenever a user message or
		// mention is observed.
		if err := c.seedTopics(ctx, auth.OpenID, start, pageLimit); err != nil {
			return promisesMoved, errors.Join(err, promiseErr)
		}
		c.inboxMu.Lock()
		c.inboxState.TopicsSeeded = true
		state = c.inboxState
		topicsBefore = make(map[string]struct{}, len(c.inboxTopics))
		for topic := range c.inboxTopics {
			topicsBefore[topic] = struct{}{}
		}
		c.inboxMu.Unlock()
	}

	// The apps whose messages are Persona's own bot talking: the app bound to lark-cli and the bot of Persona's
	// channel config, which are different apps when the user picked another lark-cli profile.
	ownApps := c.ownAppIDs(ctx, auth.AppID)

	var found []adapter.Message
	pageToken := state.PageToken
	nextPageToken := ""
	restarted := false
	var newest time.Time
	for pageNo := 0; !visibilityEnabled && pageNo < pageLimit; pageNo++ {
		// A global message search returns bodies before metadata filtering could run. With visibility controls enabled,
		// collection uses only named-chat history reads whose target was vetted before the body request.
		options := adapter.SearchOptions{Start: start, PageToken: pageToken, Limit: 50}
		page, err := c.runner.SearchMessages(ctx, "", options)
		if err != nil && pageToken != "" && !restarted && adapter.KindOf(err) == adapter.KindStalePageToken {
			// Persist the reset before retrying so the next round can also start at page one.
			c.inboxMu.Lock()
			c.inboxState.PageToken = ""
			saveErr := c.saveInboxStateLocked(ctx)
			c.inboxMu.Unlock()
			if saveErr != nil {
				return promisesMoved, errors.Join(saveErr, promiseErr)
			}
			restarted = true
			options.PageToken = ""
			page, err = c.runner.SearchMessages(ctx, "", options)
		}
		if err != nil {
			return promisesMoved, errors.Join(err, promiseErr)
		}
		for _, message := range page.Messages {
			if t := messageTime(message); !t.IsZero() && t.After(newest) {
				newest = t
			}
			if message.MessageID != "" {
				if c.replyMessageExcluded(message) {
					c.markSeen(message.MessageID)
					continue
				}
				if !conversationMessage(message) || isOwnAppMessage(message, ownApps) {
					// Persona's own bot (the app bound to lark-cli in the
					// recommended setup, and the channel config's bot). Consume its
					// messages and non-conversation events without waking Inbox,
					// but keep cursor/seen progress.
					c.markSeen(message.MessageID)
					continue
				}
				found = append(found, message)
			}
			c.noteTopic(message, auth.OpenID)
		}
		if !page.HasMore || page.PageToken == "" {
			nextPageToken = ""
			break
		}
		nextPageToken = page.PageToken
		pageToken = page.PageToken
	}

	// Search results are normally newest first, but ordering is not part of
	// the shortcut contract. Sort before grouping each conversation's incoming batch.
	// Direct chats read from their own history: what search has not indexed yet still comes in. A failed sweep
	// doesn't lose what search found; the round keeps it and reports the error at the end.
	direct, directErr := c.sweepDirectChats(ctx)
	for _, message := range direct {
		if c.replyMessageExcluded(message) {
			c.markSeen(message.MessageID)
			continue
		}
		if !conversationMessage(message) || isOwnAppMessage(message, ownApps) {
			c.markSeen(message.MessageID)
			continue
		}
		found = append(found, message)
	}

	sort.SliceStable(found, func(i, j int) bool {
		return messageLess(found[i], found[j])
	})

	newMessages := c.dedupMessages(found)
	groups := c.groupMessages(newMessages, auth, topicsBefore)
	changed := promisesMoved
	for _, group := range groups {
		thing := c.thingForGroup(ctx, group, auth)
		if thing.Thread == "" {
			continue
		}
		c.inboxMu.Lock()
		previous, existed := c.inboxThings[thing.Thread]
		if !existed || previous.Last != thing.Last || previous.Done != thing.Done || previous.Context != thing.Context {
			changed = true
		}
		c.inboxThingsForWriteLocked()[thing.Thread] = thing
		c.inboxMu.Unlock()
	}

	c.inboxMu.Lock()
	if !newest.IsZero() {
		candidate := newest.Add(-inboxCursorOverlap).UTC()
		if previous, err := time.Parse(time.RFC3339Nano, state.Cursor); err == nil && previous.After(candidate) {
			candidate = previous
		}
		state.Cursor = candidate.Format(time.RFC3339)
	}
	if !visibilityEnabled {
		// A visibility round performs no global search: leave its page and historical-seed progress untouched so
		// restoring the legacy configuration resumes the same search instead of claiming a seed that never ran.
		state.PageToken = nextPageToken
		state.TopicsSeeded = true
	}
	c.inboxState.Cursor = state.Cursor
	c.inboxState.PageToken = state.PageToken
	c.inboxState.TopicsSeeded = state.TopicsSeeded
	c.inboxPendingMove = c.inboxPendingMove || changed
	if err := c.saveInboxStateLocked(ctx); err != nil {
		c.inboxMu.Unlock()
		return false, err
	}
	c.inboxCollecting = true
	c.inboxVisibleThings = nil
	changed = c.inboxPendingMove
	c.inboxPendingMove = false
	c.inboxMu.Unlock()
	return changed, errors.Join(directErr, promiseErr)
}

// sweepDirectChats rotates through recent direct chats' history, back to inboxDirectLookback.
// Message search is the round's main source, but it indexes some messages minutes late: one indexed after the cursor
// had passed its time was never collected. Every direct message belongs in the Inbox, and chat history has no
// indexing delay, so these chats are read here as well; the seen ledger drops what search already delivered. Search
// results carry the chat's type and partner; history does not, so they are filled in from the chat list.
func (c *Connector) sweepDirectChats(ctx context.Context) ([]adapter.Message, error) {
	c.inboxMu.Lock()
	allDirectExcluded := c.inboxExcludeDirectChats || c.managedInboxExcludeDirectChats || c.managedInboxVisibilityInvalid
	c.inboxMu.Unlock()
	if allDirectExcluded {
		return nil, nil
	}
	list, err := c.runner.ListDirectChats(ctx, inboxDirectCandidates)
	if err != nil {
		return nil, err
	}
	floor := c.currentTime().Add(-inboxDirectLookback).UTC()
	start := floor.Format(time.RFC3339)
	var out []adapter.Message
	var chats []adapter.Chat
	for _, chat := range list.Chats {
		if chat.ChatID == "" || (chat.ChatMode != "p2p" && chat.ChatType != "p2p") ||
			c.replyChatExcluded(chat.ChatID, chat.ChatType, chat.ChatMode) {
			continue
		}
		chats = append(chats, chat)
	}
	if len(chats) == 0 {
		return nil, nil
	}
	// Keep ten reads per round without permanently skipping the eleventh active chat.
	c.inboxMu.Lock()
	offset := c.inboxDirectOffset % len(chats)
	read := minInt(inboxDirectChats, len(chats))
	c.inboxDirectOffset = (offset + read) % len(chats)
	c.inboxMu.Unlock()
	for i := 0; i < read; i++ {
		chat := chats[(offset+i)%len(chats)]
		page, err := c.runner.ListMessagesSince(ctx, chat.ChatID, start, 50)
		if err != nil {
			return out, err
		}
		partner := directPartner(chat)
		for _, message := range page.Messages {
			if message.MessageID == "" || message.Deleted || (message.ChatID != "" && message.ChatID != chat.ChatID) {
				continue
			}
			// The CLI prints minutes; a message in floor's own minute reads as just before it.
			if t := messageTime(message); !t.IsZero() && t.Before(floor.Add(-time.Minute)) {
				continue
			}
			message.ChatID = firstNonEmpty(message.ChatID, chat.ChatID)
			message.ChatType = "p2p"
			message.ChatName = firstNonEmpty(message.ChatName, chat.Name)
			if len(message.ChatPartner) == 0 {
				message.ChatPartner = partner
			}
			out = append(out, message)
		}
	}
	return out, nil
}

// directPartner is the chat partner a search result would carry, from a direct chat's list entry.
func directPartner(chat adapter.Chat) json.RawMessage {
	if chat.P2PTargetID == "" && chat.Name == "" {
		return nil
	}
	senderType := "user"
	if strings.EqualFold(chat.P2PTargetType, "bot") {
		senderType = "app"
	}
	b, err := json.Marshal(map[string]string{"id": chat.P2PTargetID, "sender_type": senderType, "name": chat.Name})
	if err != nil {
		return nil
	}
	return b
}

// Watch owns the background poll and emits the protocol's inbox change event
// only when either poller produced a new or updated item.
func (c *Connector) Watch(ctx context.Context, changed func(connectorwire.Scope)) error {
	for {
		moved, err := c.Poll(ctx)
		if moved && changed != nil {
			changed(connectorwire.ScopeInbox)
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		c.inboxMu.Lock()
		wait := c.inboxPoll
		if wait <= 0 {
			wait = inboxPollDefault
		}
		c.inboxMu.Unlock()
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return nil
		case <-timer.C:
		}
	}
}

// Collect is memory-only. Polling and persistence happen in Watch/Poll; this
// method never invokes lark-cli, matching inbox.collect's protocol semantics.
func (c *Connector) Collect(context.Context) ([]connectorwire.InboxThing, error) {
	c.inboxMu.Lock()
	things := c.inboxThings
	if c.inboxVisibleThings != nil {
		things = c.inboxVisibleThings
	}
	out := make([]connectorwire.InboxThing, 0, len(things))
	if c.inboxCollecting {
		for _, thing := range things {
			if thing.OwnerPromise != nil {
				thing = c.ownerPromiseThingLocked(thing, c.currentTime())
				if thing.Thread == "" {
					continue
				}
			}
			if !c.replyThingExcludedLocked(thing) {
				out = append(out, thing)
			}
		}
	}
	c.inboxMu.Unlock()

	c.ensureDocuments()
	c.docs.mu.Lock()
	for _, thing := range c.docs.things {
		out = append(out, thing)
	}
	c.docs.mu.Unlock()

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].At.Equal(out[j].At) {
			return out[i].Thread < out[j].Thread
		}
		return out[i].At.Before(out[j].At)
	})
	return out, nil
}

var _ connectorwire.RefInbox = (*Connector)(nil)

// Reply is the existing Inbox Send path: the user's tap is the confirmation,
// and the CLI write itself is explicitly made as the bot identity decided in
// the L4 plan. A message id lets us preserve a topic reply; a chat-only thing
// falls back to messages-send.
func (c *Connector) Reply(ctx context.Context, r connectorwire.InboxReply) error {
	_, err := c.ReplyRef(ctx, r)
	return err
}

// ReplyRef sends the Inbox reply and returns the created Lark message_id when
// lark-cli reports one.
func (c *Connector) ReplyRef(ctx context.Context, r connectorwire.InboxReply) (string, error) {
	if strings.HasPrefix(r.Thread, "doc:") {
		return "", fmt.Errorf("%w: lark-cli document comments are read-only", connectorwire.ErrCannotReply)
	}
	if c == nil || c.runner == nil {
		return "", &adapter.Error{Kind: adapter.KindNotInstalled}
	}
	r.Last = releaseMessageID(r.Last)
	chatID, ok := chatIDFromThread(r.Thread)
	if !ok {
		return "", fmt.Errorf("%w: the thread names no chat", connectorwire.ErrCannotReply) // never the thread: it is a private id
	}
	var (
		raw       json.RawMessage
		err       error
		repliedTo string
	)
	identity := connectorwire.SendIdentity(ctx)
	if identity == "" {
		identity = "bot"
	}
	if identity != "bot" && identity != "user" {
		return "", errors.New("unsupported message sender identity")
	}
	if c.outboundChatExcluded(ctx, identity, chatID) {
		return "", fmt.Errorf("%w: %s", connectorwire.ErrCannotReply, i18n.T(c.lang(ctx), "assistant-outbound.larkcli_chat_excluded"))
	}
	sendText := r.Text
	if len(r.Mentions) > 0 || strings.ContainsRune(r.Text, '@') || hasAtTagPrefix(r.Text) {
		mentions := make([]connectorwire.OutboundMention, 0, len(r.Mentions))
		for _, m := range r.Mentions {
			mentions = append(mentions, connectorwire.OutboundMention{
				Ref:  string(m.ID),
				Name: m.Name,
			})
		}
		sendText = c.resolveOutboundTextMentions(ctx, identity, chatID, r.Text, mentions)
	}
	if strings.TrimSpace(r.Last) != "" && (strings.Contains(r.Thread, ":thread:") || strings.Contains(r.Thread, ":handoff:")) {
		repliedTo = strings.TrimSpace(r.Last)
		raw, err = c.runner.ReplyTextAs(ctx, identity, r.Last, sendText, r.ClientID, true)
	} else {
		raw, err = c.runner.SendTextAs(ctx, identity, chatID, sendText, r.ClientID)
	}
	if err != nil {
		if identity == "bot" && adapter.KindOf(err) == adapter.KindBotNotInChat && strings.TrimSpace(chatID) != "" {
			c.runner.InvalidateChatCache(chatID)
		}
		return "", err
	}
	ref := adapter.SentMessageID(raw)
	if repliedTo != "" && ref == repliedTo {
		// Never record the parent message id as the newly created reply's ref.
		ref = ""
	}
	c.inboxMu.Lock()
	if c.inboxThings != nil {
		if thing, exists := c.inboxThings[r.Thread]; exists {
			thing.Done = connectorwire.DoneReplied
			c.inboxThingsForWriteLocked()[r.Thread] = thing
		}
	}
	c.inboxMu.Unlock()
	return ref, nil
}

func (c *Connector) inboxShouldCollect(ctx context.Context) bool {
	if c == nil || c.runner == nil {
		return false
	}
	c.inboxMu.Lock()
	prefer, available := c.inboxPrefer, c.gatewayAvailable
	c.inboxMu.Unlock()
	if prefer == "cli" {
		// An explicitly preferred CLI still gives the gateway a turn when its
		// login has disappeared. This check is intentionally read-only; the
		// actual poll reads the same status again before searching.
		auth, err := c.runner.AuthStatus(ctx)
		if err == nil && auth.LoggedIn {
			return true
		}
		return available == nil || !available(ctx)
	}
	if available != nil && available(ctx) {
		return false
	}
	return true
}

func (c *Connector) loadInboxStateLocked(ctx context.Context) error {
	if c.inboxStateLoaded {
		return nil
	}
	if c.inboxThings == nil {
		c.inboxThings = map[string]connectorwire.InboxThing{}
	}
	if c.inboxTopics == nil {
		c.inboxTopics = map[string]struct{}{}
	}
	c.inboxSavedThings = [sha256.Size]byte{}
	c.inboxSavedState = [sha256.Size]byte{}
	c.inboxLegacyState = nil
	if c.inboxStore == nil {
		c.inboxStateLoaded = true
		return nil
	}
	var legacy legacyInboxState
	thingsOK, err := c.inboxStore.Setting(ctx, inboxThingsKey, &legacy)
	if err != nil {
		return fmt.Errorf("lark-cli Inbox things: %w", err)
	}
	var state persistedInboxState
	stateOK, err := c.inboxStore.Setting(ctx, inboxStateKey, &state)
	if err != nil {
		return fmt.Errorf("lark-cli Inbox state: %w", err)
	}
	// An absent things key represents an empty set. Only write an empty
	// snapshot if it replaces previously persisted threads.
	thingsJSON, err := json.Marshal(legacy.persistedInboxThings)
	if err != nil {
		return fmt.Errorf("lark-cli Inbox things: %w", err)
	}
	c.inboxSavedThings = sha256.Sum256(thingsJSON)
	if stateOK {
		raw, err := json.Marshal(state)
		if err != nil {
			return fmt.Errorf("lark-cli Inbox state: %w", err)
		}
		c.inboxSavedState = sha256.Sum256(raw)
	} else if thingsOK {
		// The old seen list is already lexically sorted. Use that as its
		// insertion order since the original ages are unavailable.
		fallback := legacy.persistedInboxState
		state = fallback
		c.inboxLegacyState = &fallback
	}
	c.inboxStateLoaded = true
	if !thingsOK && !stateOK {
		return nil
	}
	c.inboxState = state
	// Promise options can change the live map while the legacy snapshot is still needed.
	c.inboxState.PromiseSince = maps.Clone(state.PromiseSince)
	for thread, thing := range legacy.Things {
		if thread != "" {
			c.inboxThingsForWriteLocked()[thread] = thing
		}
	}
	seenBefore := c.inboxSeenOrder
	c.inboxSeen, c.inboxSeenOrder = nil, nil
	for _, id := range state.Seen {
		c.rememberInboxSeenLocked(id)
	}
	for _, id := range seenBefore {
		c.rememberInboxSeenLocked(id)
	}
	c.trimInboxSeenLocked()
	for _, topic := range state.Topics {
		if topic != "" {
			c.inboxTopics[topic] = struct{}{}
		}
	}
	return nil
}

func (c *Connector) saveInboxStateLocked(ctx context.Context) error {
	if c.inboxStore == nil {
		return nil
	}
	state := c.inboxState
	state.Topics = nil
	for topic := range c.inboxTopics {
		state.Topics = append(state.Topics, topic)
	}
	sort.Strings(state.Topics)
	if len(state.Topics) > inboxTopicLimit {
		for _, topic := range state.Topics[:len(state.Topics)-inboxTopicLimit] {
			delete(c.inboxTopics, topic)
		}
		state.Topics = state.Topics[len(state.Topics)-inboxTopicLimit:]
	}
	state.Seen = c.inboxSeenOrder

	// Write the things first. A cursor or seen id must never get ahead of the
	// threads it covers. Each digest advances only after its own key succeeds.
	things := persistedInboxThings{Things: c.inboxThings}
	thingsJSON, err := json.Marshal(things)
	if err != nil {
		return fmt.Errorf("lark-cli Inbox things: %w", err)
	}
	thingsDigest := sha256.Sum256(thingsJSON)
	if thingsDigest != c.inboxSavedThings {
		var value any = json.RawMessage(thingsJSON)
		if c.inboxLegacyState != nil {
			// Keep the last durable progress until the separate key succeeds.
			// A restart between the two writes can still read it here.
			value = legacyInboxState{persistedInboxState: *c.inboxLegacyState, persistedInboxThings: things}
		}
		if err := c.inboxStore.PutSetting(ctx, inboxThingsKey, value); err != nil {
			return fmt.Errorf("lark-cli Inbox things: %w", err)
		}
		c.inboxSavedThings = thingsDigest
	}

	stateJSON, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("lark-cli Inbox state: %w", err)
	}
	stateDigest := sha256.Sum256(stateJSON)
	if stateDigest == c.inboxSavedState {
		return nil
	}
	if err := c.inboxStore.PutSetting(ctx, inboxStateKey, json.RawMessage(stateJSON)); err != nil {
		return fmt.Errorf("lark-cli Inbox state: %w", err)
	}
	c.inboxSavedState = stateDigest
	c.inboxLegacyState = nil
	state.Seen = slices.Clone(state.Seen)
	c.inboxState = state
	return nil
}

// Keep the last published view while mutating the working map. The shallow
// copy shares message content and is only needed on the first mutation.
func (c *Connector) inboxThingsForWriteLocked() map[string]connectorwire.InboxThing {
	if c.inboxStore != nil && c.inboxCollecting && c.inboxVisibleThings == nil {
		c.inboxVisibleThings = maps.Clone(c.inboxThings)
	}
	return c.inboxThings
}

func (c *Connector) seedTopics(ctx context.Context, me, start string, pageLimit int) error {
	token := ""
	for pageNo := 0; pageNo < minInt(pageLimit, inboxSeedPages); pageNo++ {
		page, err := c.runner.SearchMessages(ctx, "", adapter.SearchOptions{Sender: me, Start: start, PageToken: token, Limit: 50})
		if err != nil {
			return err
		}
		for _, message := range page.Messages {
			c.noteTopic(message, me)
		}
		if !page.HasMore || page.PageToken == "" {
			break
		}
		token = page.PageToken
	}
	return nil
}

func (c *Connector) noteTopic(message adapter.Message, me string) {
	topic := topicID(message)
	if topic == "" {
		return
	}
	if message.Sender.ID == me || messageMentions(message, me) {
		c.inboxMu.Lock()
		if c.inboxTopics == nil {
			c.inboxTopics = map[string]struct{}{}
		}
		c.inboxTopics[topic] = struct{}{}
		c.inboxMu.Unlock()
	}
}

func (c *Connector) dedupMessages(messages []adapter.Message) []adapter.Message {
	c.inboxMu.Lock()
	defer c.inboxMu.Unlock()
	out := make([]adapter.Message, 0, len(messages))
	for _, message := range messages {
		if message.MessageID == "" {
			continue
		}
		if c.rememberInboxSeenLocked(releaseSeenKey(message, c.releaseCardRules)) {
			out = append(out, message)
		}
	}
	// Trim after the batch so a duplicate later in the same batch stays seen.
	c.trimInboxSeenLocked()
	return out
}

func (c *Connector) markSeen(messageID string) {
	c.inboxMu.Lock()
	defer c.inboxMu.Unlock()
	c.rememberInboxSeenLocked(messageID)
	c.trimInboxSeenLocked()
}

func (c *Connector) rememberInboxSeenLocked(id string) bool {
	if _, seen := c.inboxSeen[id]; seen || id == "" {
		return false
	}
	if c.inboxSeen == nil {
		c.inboxSeen = map[string]struct{}{}
	}
	c.inboxSeen[id] = struct{}{}
	c.inboxSeenOrder = append(c.inboxSeenOrder, id)
	return true
}

func (c *Connector) trimInboxSeenLocked() {
	drop := len(c.inboxSeenOrder) - inboxSeenLimit
	if drop <= 0 {
		return
	}
	for _, id := range c.inboxSeenOrder[:drop] {
		delete(c.inboxSeen, id)
	}
	clear(c.inboxSeenOrder[:drop])
	c.inboxSeenOrder = c.inboxSeenOrder[drop:]
}

func (c *Connector) groupMessages(messages []adapter.Message, auth adapter.AuthStatus, knownTopics map[string]struct{}) []*inboxGroup {
	me := auth.OpenID
	if len(messages) == 0 {
		return nil
	}
	topics := make(map[string]struct{}, len(knownTopics))
	for topic := range knownTopics {
		topics[topic] = struct{}{}
	}
	c.inboxMu.Lock()
	allChats := make(map[string]struct{}, len(c.inboxAllChats))
	for chat := range c.inboxAllChats {
		allChats[chat] = struct{}{}
	}
	c.inboxMu.Unlock()
	var out []*inboxGroup
	byKey := map[string]*inboxGroup{}
	for _, message := range messages {
		// A selected card can explicitly assign the owner even if its sender is unavailable.
		if message.Deleted || (!conversationMessage(message) && !cardAssignsOwner(message, auth)) {
			continue
		}
		key := c.releaseMessageKey(message)
		if key == "" {
			continue
		}
		if message.Sender.ID == me {
			if mentionsBot(message, auth) {
				out = append(out, &inboxGroup{key: key, chatID: message.ChatID, threadID: topicID(message),
					chatName: message.ChatName, messages: []adapter.Message{message}, latest: message, handoff: true})
				continue
			}
			if prior := byKey[key]; prior != nil {
				prior.replied = after(message, prior.latest)
			}
			if topic := topicID(message); topic != "" {
				topics[topic] = struct{}{}
			}
			continue
		}
		keep := false
		addressed := mentionsBot(message, auth) || cardAddressesOwner(message, auth)
		mentioned := messageMentions(message, me) || addressed
		if mentioned {
			if topic := topicID(message); topic != "" {
				topics[topic] = struct{}{}
			}
		}
		_, topicKnown := topics[topicID(message)]
		_, allChat := allChats[message.ChatID]
		switch {
		case allChat:
			keep = true
		case mentioned:
			keep = true
		case message.ChatType == "p2p":
			keep = true
		case topicKnown:
			keep = true
		}
		if !keep {
			continue
		}
		current := byKey[key]
		if current == nil {
			current = &inboxGroup{key: key, chatID: message.ChatID, threadID: topicID(message), chatName: message.ChatName}
			out = append(out, current)
			byKey[key] = current
		}
		current.messages = append(current.messages, message)
		current.latest = message
		current.replied = false
		current.mentioned = current.mentioned || mentioned
		current.addressed = current.addressed || addressed
	}
	return out
}

func (c *Connector) thingForGroup(ctx context.Context, group *inboxGroup, auth adapter.AuthStatus) connectorwire.InboxThing {
	if group == nil || len(group.messages) == 0 || c.replyChatExcluded(group.chatID, group.latest.ChatType, group.latest.ChatMode) {
		return connectorwire.InboxThing{}
	}
	me := auth.OpenID
	latest := group.latest
	contextMessages := append([]adapter.Message(nil), group.messages...)
	var rootID string
	if group.handoff && group.threadID != "" {
		if root, err := c.runner.ThreadRoot(ctx, latest); err == nil && root.MessageID != "" {
			rootID = root.MessageID
			contextMessages = mergeMessages([]adapter.Message{root}, contextMessages)
		}
	}
	if page, err := c.runner.ListMessages(ctx, group.chatID, group.threadID, "", 40); err == nil && len(page.Messages) > 0 {
		contextMessages = mergeMessages(page.Messages, contextMessages)
	}
	visible := contextMessages[:0]
	for _, message := range contextMessages {
		// A verified topic root can lack a thread ID in the CLI response.
		isRoot := rootID != "" && message.MessageID == rootID && message.ChatID == group.chatID
		if conversationMessage(message) && (c.releaseMessageKey(message) == group.key || isRoot) {
			visible = append(visible, message)
		}
	}
	contextMessages = visible
	currentMessages := append([]adapter.Message(nil), group.messages...)
	currentIDs := make(map[string]int, len(currentMessages))
	for i, message := range currentMessages {
		currentIDs[message.MessageID] = i
	}
	// History can already contain a follow-up which search has not indexed. Only
	// unseen eligible activity in this chat/topic can supersede the search hit.
	c.inboxMu.Lock()
	_, allChat := c.inboxAllChats[group.chatID]
	c.inboxMu.Unlock()
	for _, message := range contextMessages {
		if group.handoff || group.pinned {
			break // explicit handoffs and recoveries keep the selected source activity
		}
		if _, incoming := currentIDs[message.MessageID]; incoming {
			continue // History metadata cannot change an incoming message's identity or freshness.
		}
		if message.Deleted || c.releaseMessageKey(message) != group.key || message.Sender.ID == me || !after(message, latest) {
			continue
		}
		if latest.ChatType != "p2p" && group.threadID == "" && !allChat && !messageMentions(message, me) {
			continue
		}
		c.inboxMu.Lock()
		_, seen := c.inboxSeen[releaseSeenKey(message, c.releaseCardRules)]
		c.inboxMu.Unlock()
		if seen {
			continue
		}
		message.ChatType = firstNonEmpty(message.ChatType, latest.ChatType)
		if len(message.ChatPartner) == 0 {
			message.ChatPartner = latest.ChatPartner
		}
		latest = message
		currentIDs[message.MessageID] = len(currentMessages)
		currentMessages = append(currentMessages, message)
		group.replied = false
		group.mentioned = group.mentioned || messageMentions(message, me)
	}
	for _, message := range contextMessages {
		if group.handoff {
			break
		}
		// Asking the connected bot for help is a handoff, not an answer to the source request.
		if !message.Deleted && c.releaseMessageKey(message) == group.key && message.Sender.ID == me &&
			!mentionsBot(message, auth) && after(message, latest) {
			if auth.AppID != "" && auth.BotOpenID == "" && len(message.Mentions) > 0 {
				continue // unresolved bot identity must not silently file a possible handoff
			}
			group.replied = true
		}
	}
	thread := formats.ConversationKey(group.chatID, group.threadID)
	if group.handoff {
		thread += ":handoff:" + latest.MessageID
	}
	kind := "group"
	lang := i18n.From(ctx).Or(i18n.Default)
	label := i18n.T(lang, "hub-connectors.larkcli_message")
	// No tier: the Inbox's triage model decides Needs you / FYI / Collapsed, with the user's triage rules and policies
	// (docs/assistant/inbox.md "AI triage", "Policies"). A fixed tier here would skip triage and put every bot's
	// direct message in Needs you.
	switch {
	case latest.ChatType == "p2p" && p2pIsBot(group, contextMessages, me):
		kind = "bot"
		label = i18n.T(lang, "hub-connectors.larkcli_direct_message")
	case latest.ChatType == "p2p":
		kind = "dm"
		label = i18n.T(lang, "hub-connectors.larkcli_direct_message")
	case group.mentioned:
		kind = "mention"
		label = i18n.T(lang, "hub-connectors.larkcli_mention")
	}
	title := firstNonEmpty(group.chatName, group.chatID)
	name := group.chatName // the chat's name, never an opaque id: what ReplyTo may show
	if latest.ChatType == "p2p" {
		// Direct chats have no stable display name in some search results. The
		// other sender is the conversation's name; use any sender name only as
		// a fallback, and keep the opaque chat id as the final fallback.
		title = p2pTitle(group, contextMessages, me)
		name = p2pName(group, contextMessages, me)
	}
	tags := []connectorwire.Tag{{Key: connectorwire.TagChat, Value: latest.ChatID, Name: title}}
	tagMessages, excludedSender := contextMessages, me
	if group.handoff || group.pinned {
		// Context senders do not own an explicit handoff or a selected recovery.
		tagMessages = []adapter.Message{latest}
	}
	if group.handoff {
		excludedSender = "" // The owner is the sender of this explicit request.
	}
	if senderTag, ok := latestSenderTag(tagMessages, excludedSender); ok {
		tags = append(tags, senderTag)
	}
	var history []adapter.Message
	for _, message := range contextMessages {
		i, current := currentIDs[message.MessageID]
		if !current {
			history = append(history, message)
		} else if currentMessages[i].MessagePosition == "" {
			// Search may omit positions. Use the chat's position for display order
			// without replacing the incoming message or its reply metadata.
			currentMessages[i].MessagePosition = message.MessagePosition
		}
	}
	sort.SliceStable(currentMessages, func(i, j int) bool {
		return messageLess(currentMessages[i], currentMessages[j])
	})
	release := c.messageRelease(latest)
	if release != nil {
		thread += ":release:" + releaseSuffix(release)
	}
	ownerAssigned := cardAssignsOwner(latest, auth)
	oncallSig, oncallCand := c.cardOncallExtract(ctx, latest, auth, title, ownerAssigned)
	coverage, coverageReason := batchContentCoverage(currentMessages)
	thing := connectorwire.InboxThing{
		ReleaseEntity:         release,
		Thread:                thread,
		Kind:                  kind,
		Label:                 label,
		Title:                 title,
		Sender:                latest.Sender.Name,
		Preview:               firstLine(inboxMessageText(latest, lang)),
		PreviewMedia:          messageImage(latest),
		Context:               contextFor(currentMessages, history, me),
		ContentCoverage:       coverage,
		ContentCoverageReason: coverageReason,
		At:                    messageTime(latest),
		Last:                  latest.MessageID,
		ReplyTo:               replyTo(lang, name, group.threadID != "" || group.handoff),
		CanReply:              latest.MessageID != "",
		Rules:                 c.rules(),
		Tags:                  tags,
		OwnerAssigned:         ownerAssigned,
		Oncall:                oncallSig,
		OncallCandidate:       oncallCand,
	}
	if release != nil {
		c.inboxMu.Lock()
		thing.Last = releaseSeenKey(latest, c.releaseCardRules)
		c.inboxMu.Unlock()
	}
	switch {
	case thing.OwnerAssigned:
		// A card's role label (负责人/值班人/on-call/assignee…) naming the user is a rule-certain assignment.
		thing.Tier = connectorwire.TierAction
		thing.Why = i18n.T(lang, "hub-connectors.larkcli_addressed_rule")
	case group.addressed:
		// A plain card @ of the user, or a message @ing the bot, is not yet rule-certain: the model sorts it first
		// (a real ask vs. an FYI mention), and only its own failure falls back to action.
		thing.Extra = &connectorwire.ThingExtra{RuleTier: string(connectorwire.TierAction)}
	}
	if group.handoff {
		thing.Kind = "bot_handoff"
		thing.Tier = connectorwire.TierFYI
		thing.Why = i18n.T(lang, "hub-connectors.larkcli_handoff_rule")
		// The handoff rule is itself rule-certain (FYI): it overrides any plain-@-mention Extra.RuleTier set above
		// rather than leaving a stale "action" alongside the forced FYI tier.
		thing.Extra = nil
	}
	// Keep the CLI's link opaque: it includes the message position and, for a
	// topic, the source thread. Do not guess a link from a sender or a thread id.
	for _, message := range contextMessages {
		if message.MessageID != latest.MessageID || message.ChatID != group.chatID || group.threadID != "" && topicID(message) != group.threadID {
			continue
		}
		thing.OpenURL = sourceAppLink(message)
		break
	}
	if thing.At.IsZero() {
		thing.At = time.Now().UTC()
	}
	if group.replied {
		thing.Done = connectorwire.DoneReplied
	}
	return thing
}

// replyTo says where a reply to the item goes and who sees it (connectorwire.InboxThing.ReplyTo): Reply sends as the
// app's bot, not as the user (Runner.SendText / ReplyText, docs/plans/plan-lark-cli.md), to the chat or into the topic
// the message is in, and the sentence says so (#12399). name is the chat's name; without one (only an opaque id is
// known), the sentence names no chat.
func replyTo(lang i18n.Lang, name string, topic bool) string {
	switch {
	case topic && name != "":
		return i18n.T(lang, "hub-connectors.larkcli_reply_to_topic", i18n.Args{"chat": name})
	case topic:
		return i18n.T(lang, "hub-connectors.larkcli_reply_to_topic_unnamed")
	case name != "":
		return i18n.T(lang, "hub-connectors.larkcli_reply_to", i18n.Args{"chat": name})
	}
	return i18n.T(lang, "hub-connectors.larkcli_reply_to_unnamed")
}

// p2pName is a direct chat's name: the other sender, else the chat partner, else the chat's own name; "" when only
// opaque ids are known.
func p2pName(group *inboxGroup, contextMessages []adapter.Message, me string) string {
	if group == nil {
		return ""
	}
	messages := append(append([]adapter.Message(nil), group.messages...), contextMessages...)
	for _, message := range messages {
		if message.Sender.ID == me {
			continue
		}
		if name := strings.TrimSpace(message.Sender.Name); name != "" {
			return name
		}
	}
	for i := len(messages) - 1; i >= 0; i-- {
		partner := chatPartner(messages[i].ChatPartner)
		if partner.Name != "" {
			return partner.Name
		}
	}
	return group.chatName
}

func p2pTitle(group *inboxGroup, contextMessages []adapter.Message, me string) string {
	if group == nil {
		return ""
	}
	if name := p2pName(group, contextMessages, me); name != "" {
		return name
	}
	messages := append(append([]adapter.Message(nil), group.messages...), contextMessages...)
	for i := len(messages) - 1; i >= 0; i-- {
		partner := chatPartner(messages[i].ChatPartner)
		if value := firstNonEmpty(partner.OpenID, partner.AppID, partner.ID); value != "" {
			return value
		}
	}
	for _, message := range messages {
		if name := strings.TrimSpace(message.Sender.Name); name != "" {
			return name
		}
	}
	return group.chatID
}

type partnerInfo struct {
	ID         string
	IDType     string
	OpenID     string
	AppID      string
	SenderType string
	Name       string
}

// chatPartner normalizes the small partner object emitted by different
// lark-cli releases. Keeping Message.ChatPartner raw lets older contracts pass
// through unchanged while still making direct-chat titles useful when the
// search batch contains only messages from the user.
func chatPartner(raw json.RawMessage) partnerInfo {
	if len(raw) == 0 || string(raw) == "null" {
		return partnerInfo{}
	}
	var value map[string]any
	if json.Unmarshal(raw, &value) != nil {
		return partnerInfo{}
	}
	get := func(keys ...string) string {
		for _, key := range keys {
			if s, ok := value[key].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		return ""
	}
	return partnerInfo{
		ID:         get("id"),
		IDType:     get("id_type", "idType"),
		OpenID:     get("open_id", "openId"),
		AppID:      get("app_id", "appId"),
		SenderType: get("sender_type", "senderType"),
		Name:       get("name", "display_name", "displayName", "user_name", "userName", "app_name", "appName"),
	}
}

func senderIsBot(sender adapter.Sender) bool {
	return strings.EqualFold(strings.TrimSpace(sender.SenderType), "app") ||
		strings.EqualFold(strings.TrimSpace(sender.IDType), "app_id")
}

func partnerIsBot(partner partnerInfo) bool {
	return strings.EqualFold(strings.TrimSpace(partner.SenderType), "app") ||
		strings.EqualFold(strings.TrimSpace(partner.IDType), "app_id") || partner.AppID != ""
}

func p2pIsBot(group *inboxGroup, contextMessages []adapter.Message, me string) bool {
	if group == nil {
		return false
	}
	messages := append(append([]adapter.Message(nil), group.messages...), contextMessages...)
	for _, message := range messages {
		if message.Sender.ID != me && senderIsBot(message.Sender) {
			return true
		}
		if partnerIsBot(chatPartner(message.ChatPartner)) {
			return true
		}
	}
	return false
}

func latestSenderTag(messages []adapter.Message, me string) (connectorwire.Tag, bool) {
	messages = mergeMessages(nil, messages)
	for i := len(messages) - 1; i >= 0; i-- {
		message := messages[i]
		if message.Sender.ID == me || (message.Sender.ID == "" && message.Sender.AppID == "" && message.Sender.OpenBotID == "") {
			continue
		}
		value := firstNonEmpty(message.Sender.ID, message.Sender.AppID)
		if senderIsBot(message.Sender) {
			value = firstNonEmpty(message.Sender.AppID, value, message.Sender.OpenBotID)
		}
		if value == "" {
			continue
		}
		return connectorwire.Tag{Key: connectorwire.TagSender, Value: value, Name: firstNonEmpty(message.Sender.Name, value)}, true
	}
	return connectorwire.Tag{}, false
}

// ownAppIDs are the apps whose messages are Persona's own bot speaking: the app bound to lark-cli and, when the
// host knows it, the bot of Persona's channel config. They are the same app in the recommended setup; a user who
// picks another lark-cli profile makes them differ, and the bot's replies in the owner's chat then arrive through
// the user's own search as a message from a foreign app.
func (c *Connector) ownAppIDs(ctx context.Context, boundAppID string) []string {
	var ids []string
	if id := strings.TrimSpace(boundAppID); id != "" {
		ids = append(ids, id)
	}
	if c.ownBotAppID != nil {
		if id := strings.TrimSpace(c.ownBotAppID(ctx)); id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// isOwnAppMessage reports a message sent by one of Persona's own apps (ownAppIDs). Other apps' bots stay: their
// messages are real notifications.
func isOwnAppMessage(message adapter.Message, appIDs []string) bool {
	if !senderIsBot(message.Sender) {
		return false
	}
	id := strings.TrimSpace(message.Sender.ID)
	appID := strings.TrimSpace(message.Sender.AppID)
	for _, own := range appIDs {
		if own != "" && (id == own || appID == own) {
			return true
		}
	}
	return false
}

// System events are not new conversation requests. Keep real attachments and bot
// notifications even when their body has no extractable text.
func conversationMessage(message adapter.Message) bool {
	return !message.Deleted && !strings.EqualFold(strings.TrimSpace(message.MsgType), "system") &&
		firstNonEmpty(message.Sender.ID, message.Sender.AppID, message.Sender.OpenBotID) != ""
}

func (c *Connector) inboxStateForTests() persistedInboxState {
	c.inboxMu.Lock()
	defer c.inboxMu.Unlock()
	return c.inboxState
}

func topicID(message adapter.Message) string {
	if message.ThreadID != "" {
		return message.ThreadID
	}
	if message.RootID != "" {
		return message.RootID
	}
	if message.ParentID != "" {
		return message.ParentID
	}
	return ""
}

func chatIDFromThread(thread string) (string, bool) {
	return formats.ChatIDFromThread(thread)
}

func messageKey(message adapter.Message) string {
	if message.ChatID == "" {
		return ""
	}
	if topic := topicID(message); topic != "" {
		return message.ChatID + "\x00" + topic
	}
	return message.ChatID
}

// atAll is an @all written in the content: lark-cli lists only people in mentions, so an @all reaches the Inbox as
// "@_all" in a text message and as <at user_id="all"> in a post.
var atAll = lazyre.New(`(?:^|\s)@_all(?:\s|$)|<at\s+user_id="all"`)

func messageMentions(message adapter.Message, me string) bool {
	return mentionsOwner(message, me) || mentionsAll(message)
}

// mentionsOwner: the message @'s the owner, by the mention's id only: another person can have the owner's display name.
func mentionsOwner(message adapter.Message, me string) bool {
	if me == "" {
		return false
	}
	for _, mention := range message.Mentions {
		if mention.ID == me {
			return true
		}
	}
	return false
}

// cardMentionsOwner: an interactive card's structured @ or responsibility element names the owner. A card's content
// elements never populate the text Mentions field mentionsOwner reads (they are a separate structured shape,
// cardOwnerMatch); a plain card @ is now sorted by the model (thingForGroup, Extra.RuleTier) instead of a forced
// tier, so it needs the same （@了我） signal in Context a text @ gets, or tiers.md's marker-only rule reads the
// card as never having mentioned the owner at all. Reuses cardAddressesOwner's structured-identity match; the
// (rarer) compact-card text-name fallback there needs the owner's display name, which this caller does not have.
func cardMentionsOwner(message adapter.Message, me string) bool {
	return cardAddressesOwner(message, adapter.AuthStatus{OpenID: me})
}

// mentionsAll: the message @'s everyone.
func mentionsAll(message adapter.Message) bool {
	if atAll.MatchString(rawText(message.Content)) {
		return true
	}
	for _, mention := range message.Mentions {
		id, key, name := strings.ToLower(strings.TrimSpace(mention.ID)), strings.ToLower(strings.TrimSpace(mention.Key)), strings.ToLower(strings.TrimSpace(mention.Name))
		if id == "all" || id == "@all" || strings.Contains(id, "@_all") || strings.Contains(key, "@all") || strings.Contains(name, "@all") || strings.Contains(name, "everyone") || strings.Contains(name, "所有人") { // i18n-ignore: match Feishu's localized @all mention name
			return true
		}
	}
	return false
}

func messageTime(message adapter.Message) time.Time {
	at, _ := parseMessageTime(message)
	return at
}

func after(message, previous adapter.Message) bool {
	if message.ChatID != "" && message.ChatID == previous.ChatID {
		position, err := strconv.ParseUint(message.MessagePosition, 10, 64)
		prior, priorErr := strconv.ParseUint(previous.MessagePosition, 10, 64)
		if err == nil && priorErr == nil && position > 0 && prior > 0 {
			return position > prior
		}
	}
	tm, tp := messageTime(message), messageTime(previous)
	if tm.IsZero() || tp.IsZero() {
		return false // An opaque ID cannot establish whether the owner replied later.
	}
	return tm.After(tp)
}

// messageLess keeps messages with the same wall-clock minute in source order.
// Position is scoped to a chat; group chats first so the comparator remains transitive.
func messageLess(a, b adapter.Message) bool {
	ta, tb := messageTime(a), messageTime(b)
	if !ta.Equal(tb) {
		return ta.Before(tb)
	}
	if a.ChatID != b.ChatID {
		return a.ChatID < b.ChatID
	}
	pa, _ := strconv.ParseUint(a.MessagePosition, 10, 64)
	pb, _ := strconv.ParseUint(b.MessagePosition, 10, 64)
	if (pa > 0) != (pb > 0) {
		return pa > 0
	}
	if pa != pb {
		return pa < pb
	}
	return a.MessageID < b.MessageID
}

func messageText(message adapter.Message) string {
	return formats.ExtractMessageText(message.Content)
}

func batchContentCoverage(messages []adapter.Message) (connectorwire.ContentCoverage, string) {
	var cov, reason string
	for _, message := range messages {
		if message.Deleted {
			continue
		}
		c, r := formats.ExtractMessageCoverage(message.MsgType, message.Content)
		cov, reason = formats.MergeContentCoverage(cov, reason, c, r)
	}
	return connectorwire.ContentCoverage(cov), reason
}

func inboxMessageText(message adapter.Message, lang i18n.Lang) string {
	if message.Deleted {
		return "[" + i18n.T(lang, "hub-connectors.larkcli_recalled") + "]"
	}
	if text := strings.TrimSpace(messageText(message)); text != "" {
		return text
	}
	key := "hub-connectors.larkcli_placeholder_message"
	switch strings.ToLower(strings.TrimSpace(message.MsgType)) {
	case "":
		return ""
	case "image":
		key = "hub-connectors.larkcli_placeholder_image"
	case "file":
		key = "hub-connectors.larkcli_placeholder_file"
	case "audio":
		key = "hub-connectors.larkcli_placeholder_audio"
	case "media", "video":
		key = "hub-connectors.larkcli_placeholder_video"
	case "sticker":
		key = "hub-connectors.larkcli_placeholder_sticker"
	case "interactive":
		key = "hub-connectors.larkcli_placeholder_card"
	}
	return "[" + i18n.T(lang, key) + "]"
}

func cardText(s string) string           { return formats.CardText(s) }
func rawText(raw json.RawMessage) string { return formats.ExtractMessageText(raw) }

// The marks after a sender that say whom a message @'s, as the tier criteria read them (prompts/inbox/tiers.md): there a
// Lark group message without them did not @ the owner.
const (
	markOwner = "（@了我）"  // i18n-ignore: the tier criteria's mark, read by the model
	markAll   = "（@所有人）" // i18n-ignore: the tier criteria's mark, read by the model
)

// contextFor renders the incoming batch and bounded background, each in time order.
func contextFor(current, history []adapter.Message, me string) string {
	from := max(len(history)-contextEarlier, 0)
	if first := messageTime(current[0]); !first.IsZero() {
		for from < len(history)-contextEarlierKeep {
			if at := messageTime(history[from]); !at.IsZero() && first.Sub(at) <= contextHistory {
				break
			}
			from++
		}
	}
	return prompts.RenderLarkCLIInboxContext(prompts.LarkCLIInboxContext{
		Current: contextLines(current, me, contextNewRunes),
		History: contextLines(history[from:], me, contextEarlierRunes),
	})
}

// contextLines writes one line per message with its timestamp and structured mention marks.
// The text is limited to runes (0: whole). me is the owner's id.
func contextLines(messages []adapter.Message, me string, runes int) string {
	var b strings.Builder
	for _, message := range messages {
		text := inboxMessageText(message, i18n.En)
		if text == "" {
			continue
		}
		if r := []rune(text); runes > 0 && len(r) > runes {
			text = string(r[:runes]) + "…"
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		if at := messageTime(message); !at.IsZero() {
			b.WriteString("[")
			b.WriteString(at.Format(time.RFC3339))
			b.WriteString("] ")
		}
		start := b.Len()
		name := message.Sender.Name
		if name == "" {
			name = message.Sender.ID
		}
		b.WriteString(name)
		if mentionsOwner(message, me) || cardMentionsOwner(message, me) {
			b.WriteString(markOwner)
		}
		if mentionsAll(message) {
			b.WriteString(markAll)
		}
		if b.Len() > start {
			b.WriteString(": ")
		}
		b.WriteString(text)
	}
	return b.String()
}

func mergeMessages(primary, extra []adapter.Message) []adapter.Message {
	seen := make(map[string]struct{}, len(primary)+len(extra))
	out := make([]adapter.Message, 0, len(primary)+len(extra))
	for _, list := range [][]adapter.Message{primary, extra} {
		for _, message := range list {
			if message.MessageID != "" {
				if _, ok := seen[message.MessageID]; ok {
					continue
				}
				seen[message.MessageID] = struct{}{}
			}
			out = append(out, message)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return messageLess(out[i], out[j])
	})
	return out
}

func firstLine(value string) string {
	value = strings.TrimSpace(value)
	if i := strings.IndexByte(value, '\n'); i >= 0 {
		value = strings.TrimSpace(value[:i])
	}
	runes := []rune(value)
	if len(runes) > 180 {
		return string(runes[:180]) + "…"
	}
	return value
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

var _ connectorwire.Inbox = (*Connector)(nil)
var _ connectorwire.Events = (*Connector)(nil)
