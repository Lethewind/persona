package lark

import (
	"context"
	"encoding/json"

	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Group guests (docs/extensions/bots.md "Group access for teammates"): one isolated conversation per chat and thread.

const (
	guestConvsKey = "bots.feishu.guest_convs"

	guestStateAccepted = "accepted"
	guestStatePosted   = "posted"
	guestStateClosed   = "closed"

	guestConvKeepFor    = 7 * 24 * time.Hour
	guestConvsKeep      = 200
	guestTurnRunningFor = 10 * time.Minute
	guestReplyMax       = 1800
	guestCotStepsMax    = 20
)

// guestConvRecord is one guest conversation, keyed by the chat and the thread (or root, or message) it answers.
type guestConvRecord struct {
	Key       string           `json:"key"`
	ChatID    string           `json:"chat_id"`
	Machine   string           `json:"machine,omitempty"`
	Session   string           `json:"session,omitempty"`
	Tools     []string         `json:"tools,omitempty"` // owner-listed tools the session started with, sorted
	ScopeHash string           `json:"scope_hash,omitempty"`
	StartedAt time.Time        `json:"started_at"`
	LastAt    time.Time        `json:"last_at"`
	Turn      *guestTurnRecord `json:"turn,omitempty"`
}

// guestTurnRecord is the question the conversation answers now.
type guestTurnRecord struct {
	ID     string    `json:"id"`
	State  string    `json:"state"` // accepted | posted | closed
	At     time.Time `json:"at"`
	CotID  string    `json:"cot_id,omitempty"`
	CotMsg string    `json:"cot_msg,omitempty"`
	CotOff bool      `json:"cot_off,omitempty"`
	Steps  int       `json:"steps,omitempty"`
}

// guestBook is the module's record of the guest conversations it runs, kept in the settings row guestConvsKey.
type guestBook struct {
	mu      sync.Mutex
	loaded  bool
	records map[string]*guestConvRecord
	now     func() time.Time // nil is time.Now; tests set it so they need no sleep
	// cot serializes one conversation's agent-message calls, so mu is never held across a call to Lark.
	cot map[string]*sync.Mutex
	// retired holds detached or superseded session IDs so a late reply from an old session cannot post
	// under a newer turn while its replacement session is starting.
	retired map[string]time.Time
	// posting holds the turn ID whose bot_group_reply call is currently in flight per conversation key,
	// so concurrent replies cannot double-post and GuestTick/guestBegin cannot race with an active post.
	posting map[string]string
}

func (b *guestBook) retireLocked(session string, now time.Time) {
	if session == "" {
		return
	}
	if b.retired == nil {
		b.retired = map[string]time.Time{}
	}
	b.retired[session] = now
}

// cotLock takes key's agent-message lock and returns its unlock. b.mu must not be held.
func (b *guestBook) cotLock(key string) func() {
	b.mu.Lock()
	if b.cot == nil {
		b.cot = map[string]*sync.Mutex{}
	}
	m := b.cot[key]
	if m == nil {
		m = &sync.Mutex{}
		b.cot[key] = m
	}
	b.mu.Unlock()
	m.Lock()
	return m.Unlock
}

func (b *guestBook) clock() time.Time {
	if b.now != nil {
		return b.now()
	}
	return time.Now()
}

func (t *turns) guests() *guestBook {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.guest == nil {
		t.guest = &guestBook{records: map[string]*guestConvRecord{}}
	}
	return t.guest
}

func (s core) guestClock() time.Time {
	b := s.t.guests()
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.clock()
}

// guestGone is the text of larkhost.ErrGuestGone. The module matches it by text: importing internal/larkhost
// would reach the core from inside a module, which the architecture guard forbids.
const guestGone = "the guest conversation is gone"

// guestKey is one conversation per chat and thread (or root, or message).
func guestKey(chat, conv string) string { return chat + "/" + conv }

// Guest is feishu.guest: the manager accepted a non-owner's @bot. The call returns once the turn is kept; the guest
// run starts afterwards. A conversation still answering its last question refuses with assistantwire.CodeGuestBusy.
func (l *Layer) Guest(ctx context.Context, p assistantwire.FeishuGuestTurn) error {
	s := l.chat()
	key := guestKey(string(p.ChatID), p.Conversation)
	if busy, err := s.guestBegin(ctx, key, string(p.ChatID), string(p.ID)); err != nil {
		return err
	} else if busy {
		return &rpc.Error{Code: assistantwire.CodeGuestBusy, Message: "the conversation still answers its last question"}
	}
	s.t.workers.Add(1)
	go func() {
		defer s.t.workers.Done()
		s.runGuest(p)
	}()
	return nil
}

// guestBegin stores the new turn, or says the conversation is still busy with its last one.
func (s core) guestBegin(ctx context.Context, key, chat, id string) (bool, error) {
	b := s.t.guests()
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.guestLoad(ctx); err != nil {
		return false, err
	}
	now := b.clock()
	r := b.records[key]
	if r != nil && r.Turn != nil && r.Turn.State == guestStateAccepted {
		if now.Sub(r.Turn.At) < guestTurnRunningFor || b.posting[key] == r.Turn.ID {
			return true, nil
		}
		// The prior turn timed out before GuestTick swept it: detach and retire its session so a late reply
		// cannot post under the new turn and runGuest starts a fresh session.
		b.retireLocked(r.Session, now)
		r.Machine, r.Session, r.Tools, r.ScopeHash = "", "", nil, ""
	}
	if r == nil {
		r = &guestConvRecord{Key: key, ChatID: chat, StartedAt: now}
		b.records[key] = r
	}
	r.LastAt = now
	r.Turn = &guestTurnRecord{ID: id, State: guestStateAccepted, At: now}
	s.guestTrim(now)
	return false, s.guestSave(ctx)
}

// runGuest renders the turn and starts, or reuses, the guest conversation.
func (s core) runGuest(p assistantwire.FeishuGuestTurn) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	hello := s.hello(ctx)
	key := guestKey(string(p.ChatID), p.Conversation)
	r := s.guestGet(key)
	id := string(p.ID)
	if r == nil || r.Turn == nil || r.Turn.ID != id || r.Turn.State != guestStateAccepted {
		return
	}
	tools := sortedTools(p.Tools)
	render := func(first bool) string {
		return prompts.RenderBotGuestTurn(prompts.BotGuestTurn{
			Owner: strings.TrimSpace(hello.Owner), Language: s.h.AnswerLanguage(hello.Locale),
			Chat: string(p.ChatID), Sender: p.SenderName, Question: p.Question,
			Max: guestReplyMax, First: first, Tools: len(p.Tools) > 0,
		})
	}
	if r.Session != "" && s.guestClock().Sub(r.StartedAt) < guestConvKeepFor && slices.Equal(r.Tools, tools) && r.ScopeHash == p.KBScopeHash {
		if err := s.h.SendGroupGuest(ctx, r.Machine, r.Session, id, render(false)); err == nil {
			return
		} else if err.Error() != guestGone {
			s.logf("lark: guest %s: send: %v", id, err)
			s.guestFailTurn(key, id, "failed", false)
			return
		}
	}
	if r.Session != "" {
		s.guestDetachTurn(key, id)
	}
	machine, session, err := s.h.StartGroupGuest(ctx, key, render(true), p.Launcher, p.Tools)
	if err != nil {
		s.logf("lark: guest %s: start: %v", id, err)
		s.guestFailTurn(key, id, "failed", false)
		return
	}
	s.guestBindTurn(key, id, machine, session, tools, p.KBScopeHash)
}

func sortedTools(tools []string) []string {
	out := append([]string(nil), tools...)
	slices.Sort(out)
	return out
}

// GuestToolCall runs the guest's reply tool. A call of any other tool is not the module's (own is false), so the
// caller runs it. A bad reply comes back as an error result and counts nothing, so the model can shorten it and call
// once more.
func (l *Layer) GuestToolCall(ctx context.Context, key, session, name string, args json.RawMessage) (proto.ToolResult, bool) {
	if name != botGroupReplyTool {
		return proto.ToolResult{}, false
	}
	var in struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return proto.TextResult("bot_group_reply needs {\"text\": \"...\"}", true), true
	}
	text := strings.TrimSpace(in.Text)
	s := l.chat()
	turnID, errMsg := s.guestClaimPost(key, session, text)
	if errMsg != "" {
		return proto.TextResult(errMsg, true), true
	}
	defer s.guestReleasePost(key, turnID)
	posted := botcard.GuestSafeText(text, s.guestHosts(ctx)) + "\n" + i18n.T(s.botLang(ctx), "assistant-feishu.handoff_reply_footer", i18n.Args{"owner": strings.TrimSpace(s.hello(ctx).Owner)})
	if err := s.appCall(ctx, assistantwire.FeishuText, map[string]any{"guest": turnID, "text": posted}, nil); err != nil {
		s.logf("lark: guest %s: post: %v", turnID, err)
		s.guestFailTurn(key, turnID, "failed", true)
		return proto.TextResult("the reply could not be posted; end your turn", true), true
	}
	s.observeBotGroupReply("guest", text)
	cot := s.guestFinishPost(key, turnID)
	s.guestCotFinish(ctx, key, cot, true)
	return proto.TextResult("posted", false), true
}

// guestHosts is the host of the hub's public URL, which a guest's reply must not link to.
func (s core) guestHosts(ctx context.Context) []string {
	st, err := s.feishuStatus(ctx)
	if err != nil || st.PublicURL == "" {
		return nil
	}
	return []string{st.PublicURL}
}

type guestDueTurn struct {
	key, id string
}

// GuestTick ends turns nobody answered (the core's minute sweep runs it).
func (l *Layer) GuestTick(ctx context.Context) {
	s := l.chat()
	now := s.guestClock()
	for _, due := range s.guestDue(now) {
		s.guestFailTurn(due.key, due.id, "no_reply", false)
	}
}

// guestFailTurn ends turnID (if it is still the active accepted turn) and tells the manager, which frees the source.
// A COT that was opened is closed with an error.
func (s core) guestFailTurn(key, turnID, outcome string, fromPost bool) {
	cot, closed := s.guestCloseTurn(key, turnID, outcome, fromPost)
	if !closed {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	s.guestCotFinish(ctx, key, cot, false)
	if err := s.appCall(ctx, assistantwire.FeishuGuestEnd, map[string]any{"guest": cot.id, "outcome": outcome}, nil); err != nil {
		s.logf("lark: guest %s: end %s: %v", cot.id, outcome, err)
	}
}

// ---- the book ----

func (s core) guestLoad(ctx context.Context) error {
	b := s.t.guests()
	if b.loaded {
		return nil
	}
	m := map[string]*guestConvRecord{}
	if _, err := s.h.Setting(ctx, guestConvsKey, &m); err != nil {
		return err
	}
	if m == nil {
		m = map[string]*guestConvRecord{}
	}
	b.records, b.loaded = m, true
	return nil
}

func (s core) guestSave(ctx context.Context) error {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return s.h.PutSetting(sctx, guestConvsKey, s.t.guests().records)
}

// guestTrim drops the oldest conversations past the cap and the ones idle past guestConvKeepFor. b.mu is held.
func (s core) guestTrim(now time.Time) {
	b := s.t.guests()
	for key, r := range b.records {
		if now.Sub(r.LastAt) > guestConvKeepFor {
			delete(b.records, key)
		}
	}
	for len(b.records) > guestConvsKeep {
		var oldest string
		var at time.Time
		for key, r := range b.records {
			if oldest == "" || r.LastAt.Before(at) {
				oldest, at = key, r.LastAt
			}
		}
		delete(b.records, oldest)
	}
	for session, at := range b.retired {
		if now.Sub(at) > guestConvKeepFor {
			delete(b.retired, session)
		}
	}
}

func (s core) guestGet(key string) *guestConvRecord {
	b := s.t.guests()
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.guestLoad(context.Background()); err != nil {
		return nil
	}
	r := b.records[key]
	if r == nil {
		return nil
	}
	return guestCopy(r)
}

// guestClaimPost atomically validates session/turn/text and marks the turn as actively posting under b.mu.
func (s core) guestClaimPost(key, session, text string) (string, string) {
	b := s.t.guests()
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.guestLoad(context.Background()); err != nil {
		return "", "this request is closed; end your turn"
	}
	r := b.records[key]
	retired := false
	if session != "" {
		_, retired = b.retired[session]
	}
	now := b.clock()
	switch {
	case r == nil || r.Turn == nil || r.Turn.State != guestStateAccepted || now.Sub(r.Turn.At) > guestTurnRunningFor,
		b.posting[key] != "",
		// Only the session the conversation is bound to answers its turn: a session left behind by an unanswered turn
		// or a changed tool list must not post under a newer question.
		r.Session != "" && session != r.Session,
		r.Session == "" && retired:
		return "", "this request is closed; end your turn"
	case text == "":
		return "", "bot_group_reply needs a text"
	case utf8.RuneCountInString(text) > guestReplyMax:
		return "", "the reply is over " + strconv.Itoa(guestReplyMax) + " characters; shorten it and call bot_group_reply once more"
	}
	if b.posting == nil {
		b.posting = map[string]string{}
	}
	b.posting[key] = r.Turn.ID
	return r.Turn.ID, ""
}

func (s core) guestReleasePost(key, turnID string) {
	b := s.t.guests()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.posting[key] == turnID {
		delete(b.posting, key)
	}
}

func (s core) guestFinishPost(key, turnID string) guestCotTurn {
	b := s.t.guests()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.posting[key] == turnID {
		delete(b.posting, key)
	}
	r := b.records[key]
	if r == nil || r.Turn == nil || r.Turn.ID != turnID {
		return guestCotTurn{id: turnID}
	}
	r.Turn.State = guestStatePosted
	cot := guestCotTurn{id: r.Turn.ID, state: r.Turn.State, cot: r.Turn.CotID, msg: r.Turn.CotMsg, off: r.Turn.CotOff}
	_ = s.guestSave(context.Background())
	return cot
}

func (s core) guestCloseTurn(key, turnID, outcome string, fromPost bool) (guestCotTurn, bool) {
	b := s.t.guests()
	b.mu.Lock()
	defer b.mu.Unlock()
	if fromPost && b.posting[key] == turnID {
		delete(b.posting, key)
	}
	r := b.records[key]
	if r == nil || r.Turn == nil || r.Turn.State != guestStateAccepted {
		return guestCotTurn{}, false
	}
	if turnID != "" && r.Turn.ID != turnID {
		return guestCotTurn{}, false
	}
	if !fromPost && b.posting[key] == r.Turn.ID {
		return guestCotTurn{}, false
	}
	r.Turn.State = guestStateClosed
	cot := guestCotTurn{id: r.Turn.ID, state: r.Turn.State, cot: r.Turn.CotID, msg: r.Turn.CotMsg, off: r.Turn.CotOff}
	if outcome == "no_reply" {
		// The session may still be busy with this question: detach and retire it atomically with closing
		// the turn so the next question gets a fresh session and a late answer cannot land under it.
		b.retireLocked(r.Session, b.clock())
		r.Machine, r.Session, r.Tools, r.ScopeHash = "", "", nil, ""
	}
	_ = s.guestSave(context.Background())
	return cot, true
}

func guestCopy(r *guestConvRecord) *guestConvRecord {
	cp := *r
	cp.Tools = slices.Clone(r.Tools)
	if r.Turn != nil {
		t := *r.Turn
		cp.Turn = &t
	}
	return &cp
}

func (s core) guestBind(key, machine, session string, tools []string) {
	s.guestBindTurn(key, "", machine, session, tools, "")
}

func (s core) guestDetachTurn(key, turnID string) {
	s.guestBindTurn(key, turnID, "", "", nil, "")
}

func (s core) guestBindTurn(key, turnID, machine, session string, tools []string, scopeHash string) {
	b := s.t.guests()
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.records[key]
	if r == nil || (turnID != "" && (r.Turn == nil || r.Turn.ID != turnID || r.Turn.State == guestStateClosed)) {
		if turnID != "" && session != "" {
			b.retireLocked(session, b.clock())
		}
		return
	}
	now := b.clock()
	if r.Session != "" && r.Session != session {
		b.retireLocked(r.Session, now)
	}
	r.Machine, r.Session, r.Tools, r.ScopeHash = machine, session, tools, scopeHash
	if session != "" {
		delete(b.retired, session)
		r.StartedAt = now
	}
	_ = s.guestSave(context.Background())
}

func (s core) guestSetState(key, state string) {
	b := s.t.guests()
	b.mu.Lock()
	defer b.mu.Unlock()
	if r := b.records[key]; r != nil && r.Turn != nil {
		r.Turn.State = state
		_ = s.guestSave(context.Background())
	}
}

// guestDue are the conversations whose turn has been accepted for longer than guestTurnRunningFor
// and is not currently posting a reply.
func (s core) guestDue(now time.Time) []guestDueTurn {
	b := s.t.guests()
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.guestLoad(context.Background()); err != nil {
		return nil
	}
	var out []guestDueTurn
	for key, r := range b.records {
		if r.Turn != nil && r.Turn.State == guestStateAccepted && now.Sub(r.Turn.At) > guestTurnRunningFor && b.posting[key] != r.Turn.ID {
			out = append(out, guestDueTurn{key: key, id: r.Turn.ID})
		}
	}
	return out
}
