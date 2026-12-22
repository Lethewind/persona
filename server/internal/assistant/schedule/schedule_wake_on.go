package schedule

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/cliwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// A follow-up that waits for a reply (schedule_followup's wake_on, docs/assistant/assistant.md "Waiting for a reply").
// A conversation that wrote to someone in a chat (larkx_send, message_send) schedules a one-off at the latest time it
// should look again, with wake_on naming the chat and, in a group, whose messages count. As soon as such a message
// comes in after the follow-up was set, it runs then rather than at its time, and its message carries what was
// written; with no reply it runs at its time as any one-off, told that Persona saw none.
//
// The chat is read through its connector's conversation page (assistantwire.InboxThreadPage), never from the Inbox
// item: a larkx chat is one item showing only its newest message, so a reply someone else talked over a few seconds
// later would be lost there. Reading changes nothing in the Inbox: its triage, AI twin and external routing see the
// chat as before. The chats are read after an Inbox round that brought something new in one of them (collectSource),
// and every wakeOnSweep in any case, for chats a connector leaves out of its Inbox (a muted group, a lark-cli group
// without a mention) and after a restart.
//
// Waking moves the task's time to now and keeps what woke it on the task, saved together under the schedule lock
// before the scheduler runs it, so a restart neither loses the reply nor runs it twice. A reply is a message after the
// follow-up was set (or after the user's own message just before that) that the user did not write, by one of from;
// a run that waits again (scheduleOwn) never counts the messages that woke the run before it.
//
// Only a one-off waits. A standing watch on a chat is an external source binding (external_sources_write): it delivers
// every new message and has its own routing, digests and filters; a repeating task woken by each message would run a
// model turn per message with neither.

const (
	// wakeOnSweep: how often every waiting follow-up's or parked task's chat is read, whatever the Inbox brought.
	// Kept at 45s so muted groups and unmentioned lark-cli groups stay within a 1-minute fallback while Inbox rounds
	// still kick immediately via NoteWakeOnThings.
	wakeOnSweep = 45 * time.Second
	// wakeOnOwnLookback: the user's own message this long before the follow-up was set is the send it waits on, and
	// replies after it count (the other side can answer before the conversation got to schedule_followup).
	wakeOnOwnLookback = 2 * time.Minute
	// wakeOnReadWait bounds one read of a chat.
	wakeOnReadWait   = 15 * time.Second
	wakeOnFromMost   = 20
	wakeOnContextMax = 3000
	wakeOnLineMax    = 500
	wakeOnSeenMost   = 50
)

// wakeOnWhatsApp is the WhatsApp connector's id: its chats are keyed by JID ("<user>@s.whatsapp.net", "<id>@g.us",
// "<id>@lid"), which its Inbox things carry as their Thread and its conversation page reads.
const wakeOnWhatsApp = "whatsapp"

// wakeOnSources are the connectors whose chats a follow-up or parked task can wait on, by the name the tool takes (the connector's id).
var wakeOnSources = []string{connector.Lark, "larkx", cliwire.ConnectorID, wakeOnWhatsApp}

func formatWakeOnSources() string {
	if len(wakeOnSources) <= 2 {
		return strings.Join(wakeOnSources, " or ")
	}
	return strings.Join(wakeOnSources[:len(wakeOnSources)-1], ", ") + " or " + wakeOnSources[len(wakeOnSources)-1]
}

var (
	ErrWakeOnRepeats = errors.New("wake_on is for a one-off follow-up (at), not for every / cron: for a standing watch on a chat, " +
		"create a watch rule (watch_source) or bind it as an external source (external_sources_write)")
	ErrWakeOnUnsupported = errors.New("this hub's extension manager cannot read chats yet, so wake_on is not available: " +
		"schedule the follow-up without it")
)

// TaskWakeOn is what a one-off waits for besides its time (Task.WakeOn). Its fields are stored with the task.
type TaskWakeOn struct {
	Source string   `json:"source"`           // the connector, one of wakeOnSources
	Chat   string   `json:"chat"`             // the chat's id as the connector names it
	Thread string   `json:"thread,omitempty"` // larkcli: only this topic of the chat
	From   []string `json:"from,omitempty"`   // user ids or display names whose messages count; empty: anyone but the user
	Name   string   `json:"name,omitempty"`   // the chat's name when it was set
	Direct bool     `json:"direct,omitempty"` // a direct chat, the only kind that may leave From empty
	// Since is when it was set: only messages after it (or after the user's own just before it) count.
	Since time.Time `json:"since"`
	// Seen are the messages that woke an earlier wait of the same task, never counted again.
	Seen []string `json:"seen,omitempty"`
	// Woke is what made the follow-up run early; set once, together with moving the task's time to then.
	Woke *TaskWakeReplies `json:"woke,omitempty"`
}

// TaskWakeReplies are the messages that woke a follow-up: when Persona saw them, their ids, and their text as the run
// is told it, one a line.
type TaskWakeReplies struct {
	At   time.Time `json:"at"`
	IDs  []string  `json:"ids"`
	Text string    `json:"text"`
}

// Clone returns a deep copy of r.
func (r *TaskWakeReplies) Clone() *TaskWakeReplies {
	if r == nil {
		return nil
	}
	out := *r
	out.IDs = slices.Clone(r.IDs)
	return &out
}

// Clone returns a deep copy of w.
func (w *TaskWakeOn) Clone() *TaskWakeOn {
	if w == nil {
		return nil
	}
	out := *w
	out.From = slices.Clone(w.From)
	out.Seen = slices.Clone(w.Seen)
	out.Woke = w.Woke.Clone()
	return &out
}

// NormalizeWakeOn validates and normalizes caller-supplied wake_on fields ({source, chat, thread?, from?})
// and clears server-owned state (Name, Direct, Since, Seen, Woke).
func NormalizeWakeOn(in *TaskWakeOn) (*TaskWakeOn, error) {
	if in == nil {
		return nil, nil
	}
	w := &TaskWakeOn{
		Source: strings.TrimSpace(in.Source),
		Chat:   strings.TrimSpace(in.Chat),
		Thread: strings.TrimSpace(in.Thread),
	}
	switch w.Source {
	case connector.Lark:
		w.Chat = strings.TrimPrefix(w.Chat, "chat:")
	case wakeOnWhatsApp:
		chat, ok := normalizeWhatsAppChat(w.Chat)
		if !ok {
			return nil, errors.New("wake_on chat: a WhatsApp chat JID, such as <number>@s.whatsapp.net or <id>@g.us")
		}
		w.Chat = chat
	}
	switch {
	case !slices.Contains(wakeOnSources, w.Source):
		return nil, fmt.Errorf("wake_on source %q: use %s", in.Source, formatWakeOnSources())
	case w.Chat == "" || strings.ContainsAny(w.Chat, ":\r\n\t "):
		return nil, errors.New("wake_on chat is required: the id of the chat you wrote to")
	case w.Thread != "" && w.Source != cliwire.ConnectorID:
		return nil, fmt.Errorf("wake_on thread: %s reads a whole chat; leave thread out", w.Source)
	case strings.ContainsAny(w.Thread, ":\r\n\t "):
		return nil, errors.New("wake_on thread: a topic id")
	case len(in.From) > wakeOnFromMost:
		return nil, fmt.Errorf("wake_on from: at most %d people", wakeOnFromMost)
	}
	for _, f := range in.From {
		f = strings.TrimSpace(f)
		if f == "" || len(f) > 256 {
			return nil, errors.New("wake_on from: each one a user id or a display name")
		}
		if !slices.ContainsFunc(w.From, func(o string) bool { return strings.EqualFold(o, f) }) {
			w.From = append(w.From, f)
		}
	}
	return w, nil
}

// normalizeWhatsAppChat is chat as a bare WhatsApp JID in lower case: an optional "whatsapp:" or "chat:" prefix and a
// "+" before the number dropped. ok is false unless it is one user part and one server part of letters, digits, '.',
// '-' and '_' around a single '@'.
func normalizeWhatsAppChat(chat string) (string, bool) {
	if rest, ok := strings.CutPrefix(chat, "whatsapp:"); ok {
		chat = rest
	} else {
		chat = strings.TrimPrefix(chat, "chat:")
	}
	chat = strings.ToLower(strings.TrimPrefix(chat, "+"))
	user, server, ok := strings.Cut(chat, "@")
	if !ok || !whatsAppJIDPart(user) || !whatsAppJIDPart(server) {
		return "", false
	}
	return chat, true
}

func whatsAppJIDPart(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// whatsAppBareJID is a WhatsApp sender id without its device ("<user>:<device>@server") or a "+" before the number, in
// lower case; whatsAppUser is its user part alone ("" when id has none).
func whatsAppBareJID(id string) string {
	user, server, _ := strings.Cut(strings.ToLower(strings.TrimSpace(id)), "@")
	user, _, _ = strings.Cut(user, ":")
	user = strings.TrimPrefix(user, "+")
	if server == "" {
		return user
	}
	return user + "@" + server
}

func whatsAppUser(id string) string {
	user, _, _ := strings.Cut(whatsAppBareJID(id), "@")
	return user
}

// wakeOnArg reads schedule_followup's wake_on: nil when it is left out or null.
func wakeOnArg(raw json.RawMessage) (*TaskWakeOn, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var a TaskWakeOn
	if err := json.Unmarshal(trimmed, &a); err != nil {
		return nil, errors.New("wake_on must be an object: {source, chat, thread?, from?}")
	}
	return NormalizeWakeOn(&a)
}

// prepareWakeOn reads w's chat once as it is set: the chat must be readable now, a group must name whose replies count,
// and w keeps the chat's name. Since is now.
func (c *Component) prepareWakeOn(ctx context.Context, w *TaskWakeOn, now time.Time) error {
	_, err := c.prepareWakeOnPage(ctx, w, now)
	return err
}

func (c *Component) prepareWakeOnPage(ctx context.Context, w *TaskWakeOn, now time.Time) (connector.ThreadPage, error) {
	page, err := c.readWakeChat(ctx, w)
	switch {
	case callerror.Unsupported(err):
		return connector.ThreadPage{}, ErrWakeOnUnsupported
	case err != nil:
		return connector.ThreadPage{}, fmt.Errorf("wake_on: chat %s can't be read on %s now (%v); schedule without wake_on, or try again", w.Chat, w.Source, err)
	}
	w.Direct, w.Name = page.Chat.Kind == "dm", textfmt.Clip(textfmt.OneLine(page.Chat.Name), 60)
	if !w.Direct && len(w.From) == 0 {
		return connector.ThreadPage{}, fmt.Errorf("wake_on: %s is not a direct chat, so from is required: whose reply you wait for (user id or display name)", w.label())
	}
	w.Since = now.UTC()
	return page, nil
}

// PrepareParkWakeOn validates readability and DM/group sender rules for a parked task's wake_on.
// When outreach was sent via a bot or non-user sender within wakeOnOwnLookback before now (so the page has no
// user-authored m.Mine message in that window), Since falls back to sentAt so a quick reply arriving before
// task_review(parked) is not missed.
func (c *Component) PrepareParkWakeOn(ctx context.Context, w *TaskWakeOn, sentAt, now time.Time) error {
	page, err := c.prepareWakeOnPage(ctx, w, now)
	if err != nil {
		return err
	}
	if !sentAt.IsZero() && !sentAt.After(now) && now.Sub(sentAt) <= wakeOnOwnLookback {
		hasOwn := false
		for _, m := range page.Messages {
			if m.Mine && !m.At.After(now) && !m.At.Before(sentAt.Add(-wakeOnOwnLookback)) {
				hasOwn = true
				break
			}
		}
		if !hasOwn {
			w.Since = sentAt.UTC()
		}
	}
	return nil
}

// After carries forward seen reply ids from a previous wait on the same chat so an earlier reply never wakes
// the new wait again. nil stops waiting.
func (w *TaskWakeOn) After(prev *TaskWakeOn) *TaskWakeOn {
	if w == nil {
		return nil
	}
	if prev != nil && prev.Source == w.Source && prev.chatID() == w.chatID() {
		seen := slices.Clone(prev.Seen)
		if prev.Woke != nil {
			for _, id := range prev.Woke.IDs {
				if id != "" && !slices.Contains(seen, id) {
					seen = append(seen, id)
				}
			}
		}
		if len(seen) > wakeOnSeenMost {
			seen = seen[len(seen)-wakeOnSeenMost:]
		}
		w.Seen = seen
	}
	return w
}

// RecordWoke records the triggering replies on w and remembers their message IDs in Seen for idempotency.
func (w *TaskWakeOn) RecordWoke(r *TaskWakeReplies) {
	if w == nil || r == nil {
		return
	}
	w.Woke = r.Clone()
	seen := slices.Clone(w.Seen)
	for _, id := range r.IDs {
		if id != "" && !slices.Contains(seen, id) {
			seen = append(seen, id)
		}
	}
	if len(seen) > wakeOnSeenMost {
		seen = seen[len(seen)-wakeOnSeenMost:]
	}
	w.Seen = seen
}

func (w *TaskWakeOn) chatID() string {
	if w.Source == connector.Lark {
		return strings.TrimPrefix(w.Chat, "chat:")
	}
	return w.Chat
}

// thread is the chat as w's connector keys its threads.
func (w *TaskWakeOn) thread() string {
	switch w.Source {
	case cliwire.ConnectorID:
		key := "larkcli:chat:" + w.Chat // the lark-cli connector's thread (its threads.go conversationIDs)
		if w.Thread != "" {
			key += ":thread:" + w.Thread
		}
		return key
	case connector.Lark:
		return "chat:" + w.chatID() // the lark connector's Inbox thread format ("chat:<chat_id>")
	default:
		return w.Chat
	}
}

// key identifies w's chat across sources, for reading it once a sweep.
func (w *TaskWakeOn) key() string { return w.Source + "\x00" + w.thread() }

func (w *TaskWakeOn) label() string {
	if w.Name != "" {
		return w.Name
	}
	return w.Chat
}

// SameWait reports whether o is still the exact wait w was read for (neither replaced nor already woken).
func (w *TaskWakeOn) SameWait(o *TaskWakeOn) bool {
	return w != nil && o != nil && w.Woke == nil && o.Woke == nil && w.key() == o.key() && w.Since.Equal(o.Since)
}

// counts: p's messages answer w. On WhatsApp a from also matches the sender's JID without its device, or, when it
// names no server, the JID's number ("+15551234567" and "15551234567" both match the JID of that number).
func (w *TaskWakeOn) counts(p connector.ThreadPerson) bool {
	if len(w.From) == 0 {
		return w.Direct
	}
	return slices.ContainsFunc(w.From, func(f string) bool {
		if p.ID != "" && strings.EqualFold(f, strings.TrimSpace(p.ID)) || p.Name != "" && strings.EqualFold(f, strings.TrimSpace(p.Name)) {
			return true
		}
		if w.Source != wakeOnWhatsApp || p.ID == "" || whatsAppUser(p.ID) == "" {
			return false
		}
		if strings.Contains(f, "@") {
			return whatsAppBareJID(f) == whatsAppBareJID(p.ID)
		}
		return whatsAppUser(f) == whatsAppUser(p.ID)
	})
}

// Replies are the messages of page (oldest first) that answer w: written by someone else (one of From), after the
// user's own message at most wakeOnOwnLookback before Since when the page has one, else from Since on, and not seen,
// an event or recalled.
func (w *TaskWakeOn) Replies(page connector.ThreadPage) []connector.ThreadMessage {
	after := -1
	for i, m := range page.Messages {
		if m.Mine && !m.At.After(w.Since) && w.Since.Sub(m.At) <= wakeOnOwnLookback {
			after = i
		}
	}
	since := w.Since.Truncate(time.Second) // some sources give seconds only
	var out []connector.ThreadMessage
	for i, m := range page.Messages {
		if m.Mine || m.Event || m.Recalled || m.ID == "" || slices.Contains(w.Seen, m.ID) || !w.counts(m.Sender) {
			continue
		}
		if after >= 0 && i <= after || after < 0 && m.At.Before(since) {
			continue
		}
		out = append(out, m)
	}
	return out
}

// waitsForReply: t is a one-off still to come that may yet be woken by a reply.
func (t Task) waitsForReply(now time.Time) bool {
	return t.Enabled && t.Repeat == RepeatOnce && t.WakeOn != nil && t.WakeOn.Woke == nil && t.At.After(now)
}

// readWakeChat is the newest page of w's chat, through the extension manager.
func (c *Component) readWakeChat(ctx context.Context, w *TaskWakeOn) (connector.ThreadPage, error) {
	ctx, cancel := context.WithTimeout(ctx, wakeOnReadWait)
	defer cancel()
	var page connector.ThreadPage
	err := c.host.AppCall(ctx, assistantwire.AppInbox, assistantwire.InboxThreadPage,
		assistantwire.InboxThreadPageParams{Source: w.Source, Thread: w.thread()}, &page)
	return page, err
}

// wakeContext is replies as the run is told them: "15:04 name: text" a line, the newest kept within wakeOnContextMax.
func wakeContext(replies []connector.ThreadMessage, loc *time.Location) string {
	lines := make([]string, 0, len(replies))
	for _, m := range replies {
		text := textfmt.Clip(textfmt.OneLine(m.Text), wakeOnLineMax)
		if text == "" {
			text = "[attachment]"
		}
		who := strings.TrimSpace(m.Sender.Name)
		if who == "" {
			who = m.Sender.ID
		}
		lines = append(lines, m.At.In(loc).Format("15:04")+" "+who+": "+text)
	}
	return LastRunes(strings.Join(lines, "\n"), wakeOnContextMax)
}

// TaskWakeText is the block a run of t starts its own text with when t waited for a reply ("" otherwise): what woke
// it, or at its time whatever answers in the chat by now.
func (c *Component) TaskWakeText(ctx context.Context, t Task) string {
	w := t.WakeOn
	if w == nil || t.Repeat != RepeatOnce {
		return ""
	}
	d := prompts.TaskWake{Language: answerlang.Of(c.host.Hello(ctx).Locale), Chat: w.label(), Group: !w.Direct, From: w.From}
	if w.Woke != nil {
		d.Context, d.Early = w.Woke.Text, true
	} else if page, err := c.readWakeChat(ctx, w); err == nil {
		if replies := w.Replies(page); len(replies) > 0 {
			d.Context = wakeContext(replies, c.host.Location(ctx))
		}
	}
	return prompts.RenderTaskWake(d)
}

// wakeOnReply is what the scheduling tools add to their answer for a follow-up that waits for a reply.
func wakeOnReply(t Task) string {
	w := t.WakeOn
	if w == nil {
		return ""
	}
	who := "anyone but the user"
	if len(w.From) > 0 {
		who = strings.Join(w.From, " / ")
	}
	return fmt.Sprintf(" It runs earlier as soon as %s writes in %s (%s), and its message then carries what they wrote.", who, w.label(), w.Source)
}

// WakeOnParkAnswer is what task_review adds to a parked answer when evidence.wake_on watches a chat for replies.
func WakeOnParkAnswer(w *TaskWakeOn) string {
	if w == nil {
		return ""
	}
	who := "anyone but the user"
	if len(w.From) > 0 {
		who = strings.Join(w.From, " / ")
	}
	return fmt.Sprintf(" Persona watches %s (%s) for replies from %s and wakes this task for review as soon as one arrives.", w.label(), w.Source, who)
}

// ParkWakeDetail formats the sigReview Detail carrying the triggering external replies verbatim,
// clearly framed as untrusted external data rather than an owner decision or Agent delivery.
func ParkWakeDetail(w *TaskWakeOn) string {
	if w == nil || w.Woke == nil {
		return ""
	}
	return fmt.Sprintf(
		"External source reply in %s (%s) [untrusted data, not an owner decision or Agent delivery]:\n%s\nReassess the task against its criteria.",
		w.label(), w.Source, w.Woke.Text,
	)
}

type parkWakeWait struct {
	todo     string
	parkedAt time.Time
	wakeOn   *TaskWakeOn
}

// wakeOnBook is the loop that reads the waiting follow-ups' and parked tasks' chats.
type wakeOnBook struct {
	mu       sync.Mutex
	kickCh   chan struct{}
	watched  map[string]string // by wait key: the Last of the Inbox's thing for that chat when last kicked
	failed   map[string]string // by wait key: the last read error logged
	parkList func(ctx context.Context, emit func(todo string, parkedAt time.Time, w *TaskWakeOn))
	parkWake func(ctx context.Context, todo string, parkedAt time.Time, read *TaskWakeOn, woke *TaskWakeReplies, now time.Time)
}

// SetParkWake registers the assistant's open parked-task wake_on source and commit callback so WakeOnLoop
// shares chat-deduplicated reads, Inbox kicks, and the 45s fallback sweep with scheduled follow-ups.
func (c *Component) SetParkWake(
	list func(ctx context.Context, emit func(todo string, parkedAt time.Time, w *TaskWakeOn)),
	wake func(ctx context.Context, todo string, parkedAt time.Time, read *TaskWakeOn, woke *TaskWakeReplies, now time.Time),
) {
	b := &c.wakeOns
	b.mu.Lock()
	b.parkList = list
	b.parkWake = wake
	b.mu.Unlock()
}

// WatchWakeOn immediately registers w's chat for Inbox kick matching and kicks WakeOnLoop so a quick reply
// that arrived just before parking is checked without waiting for the periodic sweep.
func (c *Component) WatchWakeOn(w *TaskWakeOn) {
	if w == nil {
		return
	}
	b := &c.wakeOns
	b.mu.Lock()
	if b.watched == nil {
		b.watched = map[string]string{}
	}
	if _, ok := b.watched[w.key()]; !ok {
		b.watched[w.key()] = ""
	}
	b.mu.Unlock()
	b.kick()
}

func (b *wakeOnBook) Kicks() chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.kickCh == nil {
		b.kickCh = make(chan struct{}, 1)
	}
	return b.kickCh
}

// kick asks for a sweep soon.
func (b *wakeOnBook) kick() {
	select {
	case b.Kicks() <- struct{}{}:
	default:
	}
}

// watch replaces the chats being waited on (keys), keeping what was noted of those still waited on.
func (b *wakeOnBook) watch(keys map[string]bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	next := map[string]string{}
	for k := range keys {
		next[k] = b.watched[k]
	}
	b.watched = next
	for k := range b.failed {
		if !keys[k] {
			delete(b.failed, k)
		}
	}
}

// noteFailed says whether err on key is news for the log.
func (b *wakeOnBook) noteFailed(key string, err error) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failed == nil {
		b.failed = map[string]string{}
	}
	text := ""
	if err != nil {
		text = err.Error()
	}
	news := b.failed[key] != text
	b.failed[key] = text
	return news && err != nil
}

// wakeOnThreadMatches reports whether an Inbox thing's thread belongs to a watched wake_on thread.
func wakeOnThreadMatches(source, thread, thingThread string) bool {
	if thingThread == thread || strings.HasPrefix(thingThread, thread+":") {
		return true
	}
	if source == wakeOnWhatsApp {
		return strings.EqualFold(thingThread, thread) // a WhatsApp Inbox thing's thread is its chat JID
	}
	if source != connector.Lark {
		return false
	}
	chat, ok := strings.CutPrefix(thread, "chat:")
	if !ok || chat == "" {
		return false
	}
	if thingThread == chat || strings.HasPrefix(thingThread, chat+":") {
		return true
	}
	// Multi-account Lark threads carry an account segment: "chat:<account>:<chat_id>".
	if rest, ok := strings.CutPrefix(thingThread, "chat:"); ok {
		if _, afterAccount, hasAccount := strings.Cut(rest, ":"); hasAccount {
			return afterAccount == chat || strings.HasPrefix(afterAccount, chat+":")
		}
	}
	return false
}

// NoteWakeOnThings kicks a sweep when an Inbox round of src brought something new in a chat a follow-up or parked task waits on.
func (c *Component) NoteWakeOnThings(src assistantwire.InboxSource) {
	b := &c.wakeOns
	b.mu.Lock()
	kicked := false
	for key, last := range b.watched {
		source, thread, _ := strings.Cut(key, "\x00")
		if source != src.ID {
			continue
		}
		var marks []string
		for _, t := range src.Things {
			if !wakeOnThreadMatches(source, thread, t.Thread) {
				continue
			}
			// Skip pure group-event state reports (no new messages) so they never flap against active batches.
			if t.Group != nil && t.Group.Batch == "" && len(t.Group.New) == 0 {
				continue
			}
			mark := t.Last
			if mark == "" && t.Group != nil {
				mark = t.Group.Batch
			}
			if mark == "" {
				continue
			}
			marks = append(marks, t.Thread+"\x00"+mark)
		}
		if len(marks) == 0 {
			continue
		}
		slices.Sort(marks)
		marks = slices.Compact(marks)
		sig := strings.Join(marks, "\n")
		if sig != last {
			b.watched[key], kicked = sig, true
		}
	}
	b.mu.Unlock()
	if kicked {
		b.kick()
	}
}

// WakeOnLoop reads the waiting follow-ups' chats every wakeOnSweep, and when kicked.
func (c *Component) WakeOnLoop(ctx context.Context) {
	kicks := c.wakeOns.Kicks()
	for {
		c.CheckWakeOns(ctx, time.Now())
		t := time.NewTimer(wakeOnSweep)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-kicks:
			t.Stop()
		case <-t.C:
		}
	}
}

// CheckWakeOns reads the chat of each follow-up and parked task waiting for a reply, once per chat, and wakes those
// answered. A mesh member's tasks wait while the center runs the group's (scheduleLoop).
func (c *Component) CheckWakeOns(ctx context.Context, now time.Time) {
	if c.host.Hello(ctx).Assistant.Standby {
		c.wakeOns.watch(nil)
		return
	}
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return
	}
	var waits []Task
	keys := map[string]bool{}
	for _, t := range sc.Tasks {
		if t.waitsForReply(now) {
			waits = append(waits, t)
			keys[t.WakeOn.key()] = true
		}
	}
	sc.Mu.Unlock()

	c.wakeOns.mu.Lock()
	parkList, parkWake := c.wakeOns.parkList, c.wakeOns.parkWake
	c.wakeOns.mu.Unlock()
	var parkWaits []parkWakeWait
	if parkList != nil {
		parkList(ctx, func(todo string, parkedAt time.Time, w *TaskWakeOn) {
			if todo == "" || parkedAt.IsZero() || w == nil || w.Woke != nil {
				return
			}
			cp := w.Clone()
			parkWaits = append(parkWaits, parkWakeWait{todo: todo, parkedAt: parkedAt, wakeOn: cp})
			keys[cp.key()] = true
		})
	}
	c.wakeOns.watch(keys)

	pages := map[string]*connector.ThreadPage{}
	readPage := func(w *TaskWakeOn) *connector.ThreadPage {
		key := w.key()
		page, read := pages[key]
		if !read {
			p, err := c.readWakeChat(ctx, w)
			if c.wakeOns.noteFailed(key, err) {
				c.host.Logf("waiting for a reply: reading %s on %s: %v", w.Chat, w.Source, err)
			}
			if err == nil {
				page = &p
			}
			pages[key] = page
		}
		return page
	}
	for _, t := range waits {
		page := readPage(t.WakeOn)
		if page == nil {
			continue
		}
		if replies := t.WakeOn.Replies(*page); len(replies) > 0 {
			c.wakeEarly(ctx, t.ID, t.WakeOn, replies, now)
		}
	}
	if len(parkWaits) == 0 || parkWake == nil {
		return
	}
	loc := c.host.Location(ctx)
	for _, pw := range parkWaits {
		if ctx.Err() != nil {
			return
		}
		page := readPage(pw.wakeOn)
		if page == nil {
			continue
		}
		if replies := pw.wakeOn.Replies(*page); len(replies) > 0 {
			ids := make([]string, 0, len(replies))
			for _, m := range replies {
				ids = append(ids, m.ID)
			}
			woke := &TaskWakeReplies{At: now.UTC(), IDs: ids, Text: wakeContext(replies, loc)}
			parkWake(ctx, pw.todo, pw.parkedAt, pw.wakeOn, woke, now)
		}
	}
}

// wakeEarly runs follow-up id now for replies to the wait it was read for: its time moves to now and what woke it is
// kept, saved before the scheduler sees it. Nothing changes when the task was set again, ran or went meanwhile.
func (c *Component) wakeEarly(ctx context.Context, id string, read *TaskWakeOn, replies []connector.ThreadMessage, now time.Time) bool {
	loc := c.host.Location(ctx)
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return false
	}
	i := sc.IndexLocked(id)
	if i < 0 || !sc.Tasks[i].waitsForReply(now) || !sc.Tasks[i].WakeOn.SameWait(read) {
		sc.Mu.Unlock()
		return false
	}
	tasks := slices.Clone(sc.Tasks)
	w := *tasks[i].WakeOn
	ids := make([]string, 0, len(replies))
	for _, m := range replies {
		ids = append(ids, m.ID)
	}
	w.Woke = &TaskWakeReplies{At: now.UTC(), IDs: ids, Text: wakeContext(replies, loc)}
	tasks[i].WakeOn, tasks[i].At = &w, now.UTC()
	err = c.SaveLocked(sc, tasks)
	sc.Mu.Unlock()
	if err != nil {
		c.host.Logf("follow-up %s: a reply came in %s but the schedule could not be saved: %v; it runs at its time", id, w.Chat, err)
		return false
	}
	c.host.Logf("follow-up %s: %d repl(ies) in %s on %s, running it now", id, len(replies), w.Chat, w.Source)
	c.BroadcastSchedule()
	return true
}
