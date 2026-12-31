package devices

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Which sessions of a computer are chats of a bot's, and where they and the bots work: what the folder rules are held against for a
// chat that no list has now (bot_blocked.go). The computer's lists say it, and it is kept, since a manager that starts while a bot is
// blocked gets no list with its chats. Of a session from before this was kept the computer is asked (LearnBotChats). It may say that one is
// no bot's, which is kept too. What it does not know, or has not answered, is not known: that is no word that a session is nobody's, and
// while a folder is blocked nobody is given what an archive has of such a chat of Orca's there (UnknownOwners). Nothing here goes by a
// title, a name or a folder alone.

// botChatsKept bounds the chats kept of a computer's bots: those seen last stay.
const botChatsKept = 4096

// botChatSeenEvery is how exactly it is kept when a chat was seen: no list is written down for that alone more often.
const botChatSeenEvery = 7 * 24 * time.Hour

// botChatsAgain is how long the store, or the computer, is not asked again after it did not answer.
const botChatsAgain = 30 * time.Second

func botChatsKey(machine string) string { return "bot_chats/" + machine }

// botChat is a chat of a bot's, the folder it works in and when a list had it.
type botChat struct {
	Bot    proto.BotRef `json:"bot"`
	Folder string       `json:"folder,omitempty"`
	Seen   time.Time    `json:"seen"`
}

// botChatBook is what is kept: the chats by Persona session, where each bot's Home Chat works, and the sessions that the computer has seen
// to be no bot's, with when it said so.
type botChatBook struct {
	Chats   map[string]botChat     `json:"chats"`
	Homes   map[proto.BotID]string `json:"homes,omitempty"`
	Nobodys map[string]time.Time   `json:"nobodys,omitempty"`
}

func (b botChatBook) clone() botChatBook {
	return botChatBook{maps.Clone(b.Chats), maps.Clone(b.Homes), maps.Clone(b.Nobodys)}
}

// botChats is a computer's book, as read and as its lists have changed it since.
type botChats struct {
	mu   sync.Mutex
	book botChatBook
	// read: what was kept is in book. readAgain is when a store that did not answer is asked again.
	read      bool
	readAgain time.Time
	// changed: book has what the store does not. writing: a goroutine writes it.
	changed, writing bool
	// kept are the sessions that the computer is asked about, as LearnBotChats was given them last, and keptOf what it was told them of.
	kept   []string
	keptOf any
	// answered are the sessions that the computer has answered about on the connection peer, whether or not it knew of them. A goroutine asks
	// about the others while asking is set (askBotChats), and looks once more when again is.
	peer          *rpc.Peer
	answered      map[string]bool
	asking, again bool
}

// put notes chat for session, and home as its bot's folder; one with neither anything new nor long unseen changes nothing. c.mu is held.
func (c *botChats) put(session string, chat botChat, home string) {
	if c.book.Chats == nil {
		c.book.Chats = map[string]botChat{}
	}
	if c.book.Homes == nil {
		c.book.Homes = map[proto.BotID]string{}
	}
	was, known := c.book.Chats[session]
	if chat.Folder == "" {
		chat.Folder = was.Folder
	}
	if !known || was.Bot != chat.Bot || was.Folder != chat.Folder || chat.Seen.Sub(was.Seen) >= botChatSeenEvery {
		c.book.Chats[session], c.changed = chat, true
	}
	if _, was := c.book.Nobodys[session]; was { // a chat can be given to a bot
		delete(c.book.Nobodys, session)
		c.changed = true
	}
	if home != "" && c.book.Homes[chat.Bot.ID] != home {
		c.book.Homes[chat.Bot.ID], c.changed = home, true
	}
	if len(c.book.Chats) > botChatsKept {
		old := slices.MinFunc(slices.Collect(maps.Keys(c.book.Chats)), func(a, b string) int { return c.book.Chats[a].Seen.Compare(c.book.Chats[b].Seen) })
		delete(c.book.Chats, old)
	}
}

// putNobodys notes that the computer has seen session to be no bot's. What it said of a bot's chat before stands. c.mu is held.
func (c *botChats) putNobodys(session string, now time.Time) {
	if _, known := c.book.Nobodys[session]; known || c.book.Chats[session].Bot != (proto.BotRef{}) {
		return
	}
	if c.book.Nobodys == nil {
		c.book.Nobodys = map[string]time.Time{}
	}
	if c.book.Nobodys[session], c.changed = now, true; len(c.book.Nobodys) > botChatsKept {
		delete(c.book.Nobodys, slices.MinFunc(slices.Collect(maps.Keys(c.book.Nobodys)), func(a, b string) int { return c.book.Nobodys[a].Compare(c.book.Nobodys[b]) }))
	}
}

// unknown: nobody has said whether session is a bot's chat. c.mu is held.
func (c *botChats) unknown(session string) bool {
	_, nobodys := c.book.Nobodys[session]
	return !nobodys && c.book.Chats[session].Bot == (proto.BotRef{})
}

// folders are where session's chat and its bot live; none when it is not known as a bot's.
func (c *botChats) folders(session string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	chat, ok := c.book.Chats[session]
	if !ok {
		return nil
	}
	return []string{chat.Folder, c.book.Homes[chat.Bot.ID]}
}

// each tells f every chat with its folders.
func (c *botChats) each(f func(session string, folders ...string)) {
	c.mu.Lock()
	chats, homes := maps.Clone(c.book.Chats), maps.Clone(c.book.Homes)
	c.mu.Unlock()
	for session, chat := range chats {
		f(session, chat.Folder, homes[chat.Bot.ID])
	}
}

// bot is whose chat session is; the zero one when it is not known as a bot's.
func (c *botChats) bot(session string) proto.BotRef {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.book.Chats[session].Bot
}

// noteBotChats takes the bots' chats out of a list of the computer's sessions.
func (m *Machine) noteBotChats(list []proto.Session) {
	c, now := &m.botChats, time.Now().UTC().Truncate(time.Second)
	c.mu.Lock()
	for i := range list {
		if bot := list[i].Bot(); bot != nil && bot.ID != "" {
			home := ""
			if bot.Home {
				home = list[i].Cwd
			}
			c.put(list[i].SessionID, botChat{Bot: *bot, Folder: list[i].Cwd, Seen: now}, home)
		}
	}
	changed := c.changed
	c.mu.Unlock()
	if changed {
		m.keepBotChats()
	}
}

// knownBotChats is the computer's book with what was kept of it. What a list has said since stands. A store that does not answer leaves
// what the lists have said.
func (m *Machine) knownBotChats(ctx context.Context) *botChats {
	c := &m.botChats
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.read || time.Now().Before(c.readAgain) {
		return c
	}
	var kept botChatBook
	if st := m.d.opts.Store; st != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), blockedAgentDirsWait)
		defer cancel()
		if _, err := st.Setting(ctx, botChatsKey(m.cfg.ID), &kept); err != nil {
			c.readAgain = time.Now().Add(botChatsAgain)
			m.d.logf("[%s] the bots' chats: %v", m.cfg.ID, err)
			return c
		}
	}
	since := c.book
	c.book, c.read = kept, true
	for session, chat := range since.Chats {
		c.put(session, chat, since.Homes[chat.Bot.ID])
	}
	for session, at := range since.Nobodys {
		c.putNobodys(session, at)
	}
	return c
}

// keepBotChats writes the book down, off the caller's goroutine, one write at a time. What cannot be written is with the next change.
func (m *Machine) keepBotChats() {
	st, c := m.d.opts.Store, &m.botChats
	c.mu.Lock()
	busy := c.writing || st == nil
	c.writing = c.writing || !busy
	c.mu.Unlock()
	if busy {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), heldStoreWait)
		defer cancel()
		for {
			m.knownBotChats(ctx)
			c.mu.Lock()
			if !c.read || !c.changed || ctx.Err() != nil {
				c.writing = false
				c.mu.Unlock()
				return
			}
			book := c.book.clone()
			c.changed = false
			c.mu.Unlock()
			if err := st.PutSetting(ctx, botChatsKey(m.cfg.ID), book); err != nil {
				c.mu.Lock()
				c.changed, c.writing = true, false
				c.mu.Unlock()
				m.d.logf("[%s] the bots' chats are not kept: %v", m.cfg.ID, err)
				return
			}
		}
	}()
}

// LearnBotChats has the computer id asked whose chats those of the kept sessions are, some that something is kept of here, of which nobody
// has said it, while a folder is blocked there. kept is called when of, a pointer to what they are from, is another than at the last call.
func (d *Devices) LearnBotChats(id string, of any, kept func() []string) {
	m, ctx := d.machineByID(id), context.Background()
	if m == nil {
		return
	}
	if !m.blocksFolder(ctx, "") {
		c := &m.botChats
		c.mu.Lock()
		c.kept, c.keptOf = nil, nil // it is not held on to
		c.mu.Unlock()
		return
	}
	c := m.knownBotChats(ctx)
	c.mu.Lock()
	news := of == nil || c.keptOf != of
	c.mu.Unlock()
	if news {
		sessions := kept() // which has locks of its own
		c.mu.Lock()
		c.kept, c.keptOf = sessions, of
		c.mu.Unlock()
	}
	m.askBotChats(false)
}

// UnknownOwners says of a session that an archive record has from the Orca of the computer id, and of the folder it works in, that nobody is
// given it: a rule there blocks the folder, and nobody has said whether it is a bot's chat. It is nil while no folder is blocked. Keeping a session listed
// for a task or direction says nothing about ownership. While the rules cannot be read every such session is one.
func (d *Devices) UnknownOwners(id string) func(session, folder string) bool {
	m := d.machineByID(id)
	if m == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), blockedAgentDirsWait)
	defer cancel()
	rules, err := m.hiddenAgentDirs(ctx)
	patterns := proto.BlockedAgentDirPatterns(rules)
	if err == nil && len(patterns) == 0 {
		return nil
	}
	c, blocks := m.knownBotChats(ctx), map[string]bool{}
	return func(session, folder string) bool {
		c.mu.Lock()
		unknown := c.unknown(session)
		c.mu.Unlock()
		if !unknown {
			return false
		}
		if _, looked := blocks[folder]; !looked {
			blocks[folder] = err != nil || folder == "" || m.folderMatches(folder, patterns)
		}
		return blocks[folder]
	}
}

// withholds: session is one that the archive has from the computer's Orca, and that nobody is given (UnknownOwners). While the archive has
// not been read, any that nobody has said it of may be, but for those that the computer lists.
func (m *Machine) withholds(ctx context.Context, session string) bool {
	archived, c := m.d.opts.ArchivedRow, m.knownBotChats(ctx)
	c.mu.Lock()
	unknown := c.unknown(session)
	c.mu.Unlock()
	if archived == nil || !unknown {
		return false
	}
	row, ok, read := archived(m.cfg.ID, session)
	if !read {
		_, listed := m.session(session)
		return !listed
	}
	owners := m.d.UnknownOwners(m.cfg.ID)
	return ok && row.FromOrca() && owners != nil && owners(session, row.Cwd)
}

// askBotChats has the computer asked about what is kept here, until it has answered about each session that nobody has said it of
// (unansweredBotChats). anew: it may know more by now (proto.EventOrcaBotsChanged), so even a previous ownerless answer is checked again.
func (m *Machine) askBotChats(anew bool) {
	c := &m.botChats
	c.mu.Lock()
	if anew {
		c.peer = nil // an answer that is on its way does not count for it either
	}
	start := !c.asking && c.read
	c.asking, c.again = c.asking || start, true
	c.mu.Unlock()
	if !start {
		return
	}
	ctx := m.ctx // until the machine is let go
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		for {
			peer, sessions := m.unansweredBotChats(ctx)
			if len(sessions) > 0 {
				wait := botChatsPause
				if !m.askedBotChats(ctx, peer, sessions) {
					wait = botChatsAgain
				}
				select {
				case <-time.After(wait):
				case <-peer.Done():
				case <-ctx.Done():
				}
				continue
			}
			c.mu.Lock()
			c.asking = c.again
			over := !c.asking
			c.mu.Unlock()
			if over {
				return
			}
		}
	}()
}

// botChatsPause is how long after an answer the computer is asked again at the earliest.
const botChatsPause = 2 * time.Second

// unansweredBotChats are the sessions to ask the computer about, those that something is kept of here, and the connection to ask on: none
// when it is away, or when no folder is blocked there.
func (m *Machine) unansweredBotChats(ctx context.Context) (peer *rpc.Peer, sessions []wireids.SessionID) {
	c := &m.botChats
	c.mu.Lock()
	c.again = false // from here on something may be missed
	c.mu.Unlock()
	m.mu.Lock()
	peer = m.peer
	m.mu.Unlock()
	if peer == nil || ctx.Err() != nil || !m.blocksFolder(ctx, "") {
		return nil, nil
	}
	select {
	case <-peer.Done():
		return nil, nil
	default:
	}
	m.d.heldLoad(ctx) // a manager that has just started
	held, asked := m.d.heldSessions(m.cfg.ID), map[string]bool{}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.peer != peer {
		c.peer, c.answered = peer, nil
	}
	for _, session := range slices.Concat(c.kept, held) {
		if !asked[session] && !c.answered[session] && c.book.Chats[session].Bot == (proto.BotRef{}) {
			asked[session], sessions = true, append(sessions, wireids.SessionID(session))
		}
	}
	return peer, sessions
}

// askedBotChats is askBotChats' question; false when the computer has not answered it, as an older one does not. The rows are told anew
// when it knows whose chat one is, or that it is nobody's.
func (m *Machine) askedBotChats(ctx context.Context, peer *rpc.Peer, sessions []wireids.SessionID) bool {
	ctx, cancel := context.WithTimeout(ctx, botChatsAgain)
	defer cancel()
	var got proto.SessionsBots
	if m.call(ctx, proto.MethodSessionsBots, proto.SessionsBotsRequest{Sessions: sessions}, &got) != nil {
		return false
	}
	c, now, learned := &m.botChats, time.Now().UTC().Truncate(time.Second), false
	m.mu.Lock()
	current := m.peer == peer
	m.mu.Unlock()
	c.mu.Lock()
	if !current || c.peer != peer {
		// A reconnect or bot change invalidates the entire reply, including positive answers.
		c.mu.Unlock()
		return true
	}
	for _, chat := range got.Chats {
		if chat.Bot.ID != "" && slices.Contains(sessions, chat.SessionID) {
			c.put(chat.SessionID.String(), botChat{Bot: chat.Bot, Folder: chat.Folder, Seen: now}, chat.Home)
			learned = true
		}
	}
	for _, id := range got.Nobodys {
		if session := id.String(); c.unknown(session) && slices.Contains(sessions, id) {
			c.putNobodys(session, now)
			learned = true
		}
	}
	for _, id := range got.Unknown {
		if _, known := c.book.Nobodys[id.String()]; known && slices.Contains(sessions, id) {
			delete(c.book.Nobodys, id.String())
			c.changed, learned = true, true
		}
	}
	if c.answered == nil {
		c.answered = map[string]bool{}
	}
	for _, id := range sessions {
		c.answered[id.String()] = true
	}
	c.mu.Unlock()
	if learned {
		m.keepBotChats()
		if f := m.d.opts.HiddenAgentDirsChanged; f != nil {
			f(m.cfg.ID)
		}
	}
	return true
}

// heldSessions are the sessions of machine with a message that is held here.
func (d *Devices) heldSessions(machine string) (sessions []string) {
	h := &d.held
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.rows[machine] {
		sessions = append(sessions, r.SessionID)
	}
	return sessions
}
