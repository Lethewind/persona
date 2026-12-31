package orcahost

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

// Orca's bots in the bridge (docs/integrations/orca.md "Bots found on a computer", #16891). Every orcaBotsPoll
// the bridge reads the computer's bots (bots.roster), each one's chats (bots.chats) and its items waiting on the owner
// (bots.items.list), all on Orca's local socket. Two things come of it:
//   - an item's open question becomes one question card on the session of the chat it was raised in, also while that
//     one is listed closed (it folds under the bot's open Home Chat, whose chat shows the card too), or on the open Home
//     Chat when no list has it (cardSession), deduplicated by the item and the question, taken down
//     when the item no longer waits on that question, and answered back to the bot (bots_answer.go). An answer the bot
//     did not get has the question offered again, saying why, as the prompts' are (ask);
//   - the sessions a bot runs on its own in its home folder (Look around, Tidy-up, and its earlier Home Chats) fold under
//     its open Home Chat as side sessions (parent_agent_id, LinkBotRuns). The bot's other open chats stay rows of
//     their own.

// BotHomes is what the bridge last learned of the computer's bots for the session list: each bot's home folder and
// the Persona session of its open Home Chat, and the Persona sessions of every bot's open chats, which never fold.
type BotHomes struct {
	homes []orcaBotHome
	keep  map[string]bool
}

// orcaBotHome is one bot's home folder (cleaned), its Home Chat's Persona session ("" when none is listed), and its
// bot identity so transcripts listed from disk in that folder still carry the bot mark.
type orcaBotHome struct {
	folder  string
	session string
	botID   proto.BotID
	botName string
}

func (h *BotHomes) All(yield func(session, folder string) bool) {
	for _, home := range h.homes {
		if !yield(home.session, home.folder) {
			return
		}
	}
}

// Same: h and o fold the same sessions.
func (h *BotHomes) Same(o *BotHomes) bool {
	if h == nil || o == nil {
		return h == o
	}
	if !slices.Equal(h.homes, o.homes) || len(h.keep) != len(o.keep) {
		return false
	}
	for id := range h.keep {
		if !o.keep[id] {
			return false
		}
	}
	return true
}

// LinkBotRuns folds the sessions a bot ran in its home folder (or below it) under that bot's open Home Chat as side
// sessions (parent_agent_id) and marks any unannotated transcript under that folder as belonging to the bot so Claude
// chats listed from disk carry the bot mark too — even before the bots' list is read or while Orca is away, using the
// book's listed Home Chat rows as fallback folder owners. The Home Chat must be a row of list for folding; a session
// that already names a parent, a subagent, an assistant conversation and one of a bot's open chats are left unfolded.
func LinkBotRuns(list []proto.Session, homes *BotHomes) {
	if len(list) == 0 {
		return
	}
	var allHomes []orcaBotHome
	var keep map[string]bool
	knownFolders := map[string]bool{}
	if homes != nil {
		allHomes = append(allHomes, homes.homes...)
		keep = homes.keep
		for _, h := range homes.homes {
			if h.folder != "" {
				knownFolders[h.folder] = true
			}
		}
	}
	for i := range list {
		s := &list[i]
		if b := s.Bot(); b != nil && b.Home && s.Host == proto.EngineOrca {
			folder := firstOf(s.Cwd, s.WorkspaceCwd)
			if folder != "" {
				folder = filepath.Clean(folder)
				if !knownFolders[folder] {
					knownFolders[folder] = true
					allHomes = append(allHomes, orcaBotHome{folder: folder, botID: b.ID, botName: b.Name})
				}
			}
		}
	}
	if len(allHomes) == 0 {
		return // no bot home known (from the bridge or a listed Orca Home Chat): nothing to fold, so no index of the list
	}
	// The rows know a new Home Chat before the bots' list does, read every orcaBotsPoll: it takes over at once. Else it
	// would fold under the one it replaced, which folds under it now if it is closed.
	replaced := map[string]bool{}
	for i := range list {
		if s := &list[i]; !openHomeRow(s) {
			continue
		} else if at := slices.IndexFunc(allHomes, func(h orcaBotHome) bool { return h.session != "" && h.of(s) }); at >= 0 {
			replaced[allHomes[at].session] = true
			allHomes[at].session = s.SessionID
		}
	}
	open := make(map[string]bool, len(list)) // the listed ones, closed ones as false
	for i := range list {
		open[list[i].SessionID] = list[i].Status != proto.StatusOffline
	}
	for i := range list {
		s := &list[i]
		if s.IsSubagent || s.Assistant {
			continue
		}
		if at := slices.IndexFunc(allHomes, func(h orcaBotHome) bool { return h.session != "" && h.session == s.SessionID }); at >= 0 {
			if home := allHomes[at]; s.Bot() == nil && (home.botID != "" || home.botName != "") {
				s.SetBot(&proto.BotRef{ID: home.botID, Name: home.botName, Home: true})
				s.Asks, s.AsksRead = "", true
			}
			continue // other chats fold under it, and it under none, so no two fold under each other
		}
		if openHomeRow(s) {
			continue
		}
		for _, home := range allHomes {
			if underFolder(s.Cwd, home.folder) || underFolder(s.WorkspaceCwd, home.folder) {
				if cur := s.Bot(); cur == nil && (home.botID != "" || home.botName != "") {
					s.SetBot(&proto.BotRef{ID: home.botID, Name: home.botName, Home: false})
					s.Asks, s.AsksRead = "", true
				} else if cur != nil && cur.ID == "" && home.botID != "" {
					cp := *cur
					cp.ID = home.botID
					s.SetBot(&cp)
				}
				// Under a Home Chat that is closed no open chat folds: it may be the one that replaces it, not marked so yet.
				homeOpen, listed := open[home.session]
				apart := keep[s.SessionID] && (open[s.SessionID] || !replaced[s.SessionID])
				if s.ParentAgentID() == "" && !apart && home.session != "" && listed && (homeOpen || !open[s.SessionID]) {
					s.SetParentAgentID(home.session)
				}
				break
			}
		}
	}
}

// openHomeRow: s is a bot's open Home Chat, as its row says.
func openHomeRow(s *proto.Session) bool {
	return s.IsBotHome() && s.Host == proto.EngineOrca && s.Status != proto.StatusOffline
}

// of: s is a chat of h's bot, by the bot's id, or by its folder where one of them does not know the id yet.
func (h orcaBotHome) of(s *proto.Session) bool {
	if b := s.Bot(); b != nil && b.ID != "" && h.botID != "" {
		return b.ID == h.botID
	}
	return h.folder != "" && filepath.Clean(firstOf(s.Cwd, s.WorkspaceCwd)) == h.folder
}

// underFolder: dir is folder or under it.
func underFolder(dir, folder string) bool {
	if dir == "" || folder == "" {
		return false
	}
	dir = filepath.Clean(dir)
	return dir == folder || strings.HasPrefix(dir, folder+string(filepath.Separator))
}

// orcaItemAsk is one item question put on the phone.
type orcaItemAsk struct {
	bot     string             // the bot's Orca id: its cards are only taken down after its items were read
	card    string             // the id of its card, up now or when the node stopped; "" when the next is a new one
	session string             // the Persona session that card is on: the hub takes it for the same card nowhere else
	cancel  context.CancelFunc // takes its card off the phone; nil while it has none there
	retryAt time.Time          // the node could not take it, or the bot did not get its answer: go on with it then
	attempt int                // how many times it was put on the phone before; each time under its own card id
	done    bool               // answered, handed back or expired: not offered again while the item waits on this question
	reached bool               // done, as the bot has the owner's answer (itemAnswered)
	failed  string             // why the bot did not get the last answer ("" when none failed): the next card says so
	// answer is the owner's last answer until it is known what became of it: sent again before asking again.
	answer *orcawire.BotAnswer
}

// botChatMeta is what the bots' list last said of their chats, by Orca session and by cleaned home folder: the bot's
// name and id, the chat's own title, and which one is the bot's open Home Chat.
type botChatMeta struct {
	names       map[string]string
	titles      map[string]string
	botIDs      map[string]proto.OrcaRef
	homes       map[string]bool
	folderIDs   map[string]proto.OrcaRef
	folderNames map[string]string
	untitled    map[string]proto.OrcaRef // the chats, closed ones too, that Orca has no name for, by their bot's id
	nobodys     map[string]bool          // the open chats that are no bot's (nobodysOf)
}

// nobodysOf are those of chats, open in Orca now, that are no bot's: Orca has just listed all chats of all its bots, ofBots, without
// them, and has them in no workspace of a bot's. It takes a complete list, read after chats: that a chat is not in one that is not, or
// that Orca does not have a chat open any more, says nothing.
func nobodysOf(chats []orcaChat, ofBots map[string]proto.BotRef, homes []orcaBotHome) map[string]bool {
	nobodys := map[string]bool{}
	for _, c := range chats {
		// A recorded false withdraws an earlier finding. An absent chat was not checked.
		_, ofBot := ofBots[c.orca]
		nobodys[c.orca] = c.tree.Path != "" && c.tree.Bot == "" && !c.tree.BotHome && !ofBot &&
			!slices.ContainsFunc(homes, func(h orcaBotHome) bool { return UnderBot(c.tree.Path, h.folder) })
	}
	return nobodys
}

func (m *botChatMeta) isNobodys(orca string) bool {
	return m != nil && m.nobodys[orca] && m.botIDs[orca] == ""
}

func (m *botChatMeta) botNameFor(orca string) (string, bool) {
	if m == nil {
		return "", false
	}
	name, ok := m.names[orca]
	return name, ok
}

func (m *botChatMeta) botIDFor(orca string) proto.OrcaRef {
	if m == nil {
		return ""
	}
	return m.botIDs[orca]
}

func (m *botChatMeta) folderBot(path string) (proto.OrcaRef, string, bool) {
	if m == nil || path == "" {
		return "", "", false
	}
	dir := filepath.Clean(path)
	id, name := m.folderIDs[dir], m.folderNames[dir]
	return id, name, id != "" || name != ""
}

func (m *botChatMeta) titleFor(orca string) string {
	if m == nil {
		return ""
	}
	return m.titles[orca]
}

func (m *botChatMeta) isHome(orca string) bool { return m != nil && m.homes[orca] }

// unnamed: nobody has named the chat orca of agent's, by the bots' list, and title is what Orca shows for such a chat:
// nothing, the word it has for a Home Chat, or "<Agent> Chat". Any other title is the chat's own.
func (m *botChatMeta) unnamed(orca, agent, title string) bool {
	if m == nil || m.untitled[orca] == "" {
		return false
	}
	name, tab := strings.CutSuffix(title, " Chat")
	plain := strings.NewReplacer(" ", "", "-", "")
	return title == "" || title == homeTitle || tab && strings.Contains(strings.ToLower(plain.Replace(name)), plain.Replace(agent))
}

func newBotChatMeta() *botChatMeta {
	return &botChatMeta{names: map[string]string{}, titles: map[string]string{}, botIDs: map[string]proto.OrcaRef{},
		homes: map[string]bool{}, folderIDs: map[string]proto.OrcaRef{}, folderNames: map[string]string{}, untitled: map[string]proto.OrcaRef{}}
}

// take puts in m what Orca just said of bot's chats (BotChatTitles); folder is the bot's home folder, "" when not known.
func (m *botChatMeta) take(bot *proto.OrcaBot, folder string, open []proto.OrcaRef, titles map[proto.OrcaRef]string, untitled []proto.OrcaRef) {
	name := strings.TrimSpace(bot.Name)
	chat := func(id, title string) {
		m.botIDs[id] = bot.BotID
		if name != "" {
			m.names[id] = name
		}
		if title = strings.TrimSpace(title); title != "" {
			m.titles[id] = title
		}
	}
	for _, o := range untitled {
		m.untitled[string(o)] = bot.BotID
	}
	for _, o := range open {
		chat(string(o), titles[o])
	}
	if home := string(bot.HomeSessionID); home != "" {
		chat(home, bot.HomeTitle)
		m.homes[home] = true
	}
	if folder != "" {
		m.folderIDs[folder] = bot.BotID
		if name != "" {
			m.folderNames[folder] = name
		}
	}
}

// copyOf puts in m what o has of the bots of answers for.
func (m *botChatMeta) copyOf(o *botChatMeta, of func(bot proto.OrcaRef) bool) {
	for id, owner := range o.botIDs {
		if !of(owner) {
			continue
		}
		m.botIDs[id], m.homes[id] = owner, o.homes[id]
		if name, ok := o.names[id]; ok {
			m.names[id] = name
		}
		if title, ok := o.titles[id]; ok {
			m.titles[id] = title
		}
	}
	for id, owner := range o.untitled {
		if of(owner) {
			m.untitled[id] = owner
		}
	}
	m.nobodys = o.nobodys
	for folder, owner := range o.folderIDs {
		if !of(owner) {
			continue
		}
		m.folderIDs[folder] = owner
		if name, ok := o.folderNames[folder]; ok {
			m.folderNames[folder] = name
		}
	}
}

func (m *botChatMeta) same(o *botChatMeta) bool {
	if m == nil || o == nil {
		return m == o
	}
	return maps.Equal(m.names, o.names) && maps.Equal(m.titles, o.titles) && maps.Equal(m.botIDs, o.botIDs) &&
		maps.Equal(m.homes, o.homes) && maps.Equal(m.folderIDs, o.folderIDs) && maps.Equal(m.folderNames, o.folderNames) &&
		maps.Equal(m.untitled, o.untitled) && maps.Equal(m.nobodys, o.nobodys)
}

// orcaBotsState is the bridge's part for the bots.
type orcaBotsState struct {
	mu        sync.Mutex
	wg        sync.WaitGroup // the goroutines that read the bots, put their questions up and send answers: Run waits
	at        time.Time      // when the bots were last read
	running   bool           // a read is under way
	asks      map[string]*orcaItemAsk
	known     sync.Once  // asks has what the bridge before this one kept (knownItems)
	keeping   sync.Mutex // one keepItems at a time; taken before mu
	homes     *BotHomes
	own       map[string]time.Time // the chats opened or started from here for a bot (keepOwn), by Orca session, and when
	seen      map[string]bool      // a bot's own chats that recheckBots found opened, until a read of all bots has them (keepOwn)
	telling   sync.Mutex           // one publishBotHomes at a time; taken before mu
	meta      *botChatMeta
	edits     int    // how often what meta says was changed: who read it before then may know less (setMeta, amend)
	logged    bool   // a failed read was logged (one line until a read works again)
	noComment string // the Orca runtime (its id) that takes no owner's comment from this socket (takesNoComment)
}

// readSoon has the bots read again when this refresh ends.
func (st *orcaBotsState) readSoon() {
	st.mu.Lock()
	st.at = time.Time{}
	st.mu.Unlock()
}

func (st *orcaBotsState) botMeta() *botChatMeta {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.meta
}

// setMeta takes meta, which was read since botMetaSince answered edits. What was learned meanwhile stays: stale then.
func (st *orcaBotsState) setMeta(meta *botChatMeta, edits int) (changed, stale bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.edits != edits {
		return false, true
	}
	if changed = !st.meta.same(meta); changed {
		st.edits++
	}
	st.meta, st.seen = meta, nil
	return changed, false
}

// botMetaSince is botMeta, with how often it was edited (setMeta).
func (st *orcaBotsState) botMetaSince() (*botChatMeta, int) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.meta, st.edits
}

// recheckBots reads now the chats of each bot of whose chats one was opened or closed since the last refresh, for the names
// and the fold of this one (#50482): only Orca's list says whether somebody named a chat, which is the Home Chat, and which
// the bot started by itself. The list of all bots is read after the refresh, so what it says comes with the next. It makes
// up for a read that fails here.
func (b *Bridge) recheckBots(ctx context.Context, chats []orcaChat) {
	ctx, cancel := context.WithTimeout(ctx, botsRecheckWait)
	defer cancel()
	for range botsRecheckTries {
		if b.recheckedBots(ctx, chats) {
			return
		}
	}
}

// recheckedBots is one try of recheckBots; false when something else was learned of the bots while it read.
func (b *Bridge) recheckedBots(ctx context.Context, chats []orcaChat) bool {
	known, edits := b.bots.botMetaSince()
	if known == nil {
		return true
	}
	moved, open := map[proto.OrcaRef]bool{}, map[string]bool{}
	var opened []string
	b.told.mu.Lock()
	for _, c := range chats {
		if !known.botHome(c.tree) {
			continue
		}
		if open[c.orca] = true; !b.told.open[c.orca] {
			opened = append(opened, c.orca)
			moved[known.folderIDs[filepath.Clean(c.tree.Path)]] = true
		}
	}
	for orca := range b.told.open {
		if !open[orca] {
			moved[known.botIDs[orca]] = true
		}
	}
	b.told.mu.Unlock()
	delete(moved, "") // of a bot the list did not have yet, or a run
	meta := newBotChatMeta()
	for id := range moved {
		bot, folder := known.bot(id)
		if open, titles, untitled, _, err := b.c.BotChatTitles(ctx, &bot); err == nil {
			meta.take(&bot, folder, open, titles, untitled)
		} else {
			delete(moved, id)
		}
	}
	if len(moved) == 0 {
		return true
	}
	meta.copyOf(known, func(owner proto.OrcaRef) bool { return !moved[owner] })
	return b.bots.amend(meta, edits, opened)
}

// botsRecheckWait is how long a refresh waits for Orca's list of a bot's chats, which it answers in a few milliseconds.
const botsRecheckWait = time.Second

// botsRecheckTries is how often a refresh reads the bots' chats when something else was learned of the bots meanwhile: by a
// read of all of them that ended, of which there is one at a time, or by a chat named or started from here.
const botsRecheckTries = 3

// amend is setMeta for some of the bots, the others as they were when botMetaSince answered edits; false, and nothing is
// changed, when anything else was learned of any since (#50569). A read of all bots that is under way is from before it, and
// comes to nothing. The chats opened that are the bot's own are kept apart from its runs at once, before a read of all bots
// says so (keepOwn).
func (st *orcaBotsState) amend(meta *botChatMeta, edits int, opened []string) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.edits != edits {
		return false
	}
	st.meta = meta
	st.edits++
	seen := map[string]bool{}
	for _, orca := range append(slices.Collect(maps.Keys(st.seen)), opened...) {
		if meta.botIDs[orca] != "" {
			seen[orca] = true
		}
	}
	st.seen = seen
	return true
}

// bot is what m knows of the bot id: its name, and its home folder ("" while it does not know that).
func (m *botChatMeta) bot(id proto.OrcaRef) (bot proto.OrcaBot, folder string) {
	bot.BotID = id
	for dir, owner := range m.folderIDs {
		if owner == id {
			return proto.OrcaBot{BotID: id, Name: m.folderNames[dir]}, dir
		}
	}
	for chat, owner := range m.botIDs {
		if owner == id {
			bot.Name = firstOf(bot.Name, m.names[chat])
		}
	}
	return bot, ""
}

func (st *orcaBotsState) noteRename(orca, title string) {
	trimmed := strings.TrimSpace(title)
	st.mu.Lock()
	defer st.mu.Unlock()
	st.at = time.Time{}
	st.edits++
	if st.meta == nil {
		return
	}
	if _, ok := st.meta.names[orca]; !ok && st.meta.untitled[orca] == "" {
		return
	}
	titles := maps.Clone(st.meta.titles)
	if titles == nil {
		titles = map[string]string{}
	}
	if trimmed == "" {
		delete(titles, orca)
	} else {
		titles[orca] = trimmed
	}
	next := *st.meta
	next.titles = titles
	if trimmed != "" {
		next.untitled = maps.Clone(next.untitled)
		delete(next.untitled, orca)
	}
	st.meta = &next
}

// noteStarted has the chat orca, just started for bot, known as one of its chats without a name before the bots' list is
// read again, which is due now: the first list that has it is right about both.
func (st *orcaBotsState) noteStarted(bot proto.OrcaRef, orca string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.at = time.Time{}
	st.edits++
	if st.meta == nil || st.meta.botIDs[orca] == bot { // one that Orca reused is known
		return
	}
	next := *st.meta
	next.botIDs, next.untitled = maps.Clone(next.botIDs), maps.Clone(next.untitled)
	if next.untitled == nil {
		next.untitled = map[string]proto.OrcaRef{}
	}
	next.botIDs[orca], next.untitled[orca] = bot, bot
	st.meta = &next
}

// botsTick starts a read of the bots when orcaBotsPoll has passed since the last one and none runs: off the refresh
// goroutine, so a slow Orca never holds the 1.5 s session list. chats are the chats open in Orca (orcaOpenChats),
// orcaOf and closed the refresh's (never written once it has handed them over).
func (b *Bridge) botsTick(ctx context.Context, chats []orcaChat, orcaOf map[string]string, closed map[string]bool) {
	st := &b.bots
	st.mu.Lock()
	if st.running || time.Since(st.at) < b.botsPoll {
		st.mu.Unlock()
		return
	}
	st.running, st.at = true, time.Now()
	st.wg.Add(1)
	st.mu.Unlock()
	go func() {
		defer st.wg.Done()
		defer func() {
			st.mu.Lock()
			st.running = false
			st.mu.Unlock()
		}()
		b.readBots(ctx, chats, orcaOf, closed)
	}()
}

// readBots reads the bots once and brings the cards and the fold in step with them.
func (b *Bridge) readBots(ctx context.Context, chats []orcaChat, orcaOf map[string]string, closed map[string]bool) {
	b.knownItems()
	prev, edits := b.bots.botMetaSince()
	bots, err := b.c.Bots(ctx)
	switch {
	case errors.Is(err, orcart.ErrNotRunning), orcart.IsCode(err, "method_not_found"), orcart.IsCode(err, "method_not_supported"):
		if _, stale := b.bots.setMeta(nil, edits); stale {
			b.bots.readSoon()
		}
		b.publishBotHomes(nil)
		b.settleItemCards(nil, nil)
		return
	case err != nil:
		b.noteBotsFailure(err)
		return // the cards and the fold stay as they are
	}
	b.bots.mu.Lock()
	b.bots.logged = false
	b.bots.mu.Unlock()
	personaOf := make(map[string]string, len(orcaOf)) // Orca session → its Persona session, chats the bridge lists
	for persona, orca := range orcaOf {
		personaOf[orca] = persona
	}
	folderOf := map[string]string{} // Orca session → the local worktree it runs in (a chat with no turn yet too)
	for _, c := range chats {
		if c.tree.Path != "" {
			folderOf[c.orca] = filepath.Clean(c.tree.Path)
		}
	}
	homes, meta := &BotHomes{keep: map[string]bool{}}, newBotChatMeta()
	live := map[string]bool{}    // the questions waiting now, and whether a chat Persona lists can hold their card
	waiting := map[string]bool{} // the items waiting on the owner, by the question they ask
	read := map[string]bool{}    // the bots whose items were read
	ofBots, complete := map[string]proto.BotRef{}, true
	for i := range bots {
		bot := &bots[i]
		botName := strings.TrimSpace(bot.Name)
		if open, titles, untitled, all, err := b.c.BotChatTitles(ctx, bot); err == nil {
			for _, o := range all {
				ofBots[string(o)] = proto.BotRef{ID: proto.BotID(bot.BotID), Name: botName}
			}
			for _, o := range open {
				if p := personaOf[string(o)]; p != "" {
					homes.keep[p] = true
				}
			}
			home := string(bot.HomeSessionID)
			folder := folderOf[home]
			if folder == "" && bot.Folder != "" {
				folder = filepath.Clean(bot.Folder)
			}
			meta.take(bot, folder, open, titles, untitled)
			if p := personaOf[home]; folder != "" && (p != "" || bot.BotID != "" || botName != "") {
				homes.homes = append(homes.homes, orcaBotHome{folder: folder, session: p, botID: proto.BotID(bot.BotID), botName: botName})
			}
		} else if complete = false; prev != nil {
			meta.copyOf(prev, func(owner proto.OrcaRef) bool { return owner == bot.BotID })
		}
		items, err := b.c.BotItems(ctx, bot.BotID, proto.OrcaItemNeedsYou)
		if err != nil {
			continue
		}
		read[string(bot.BotID)] = true
		for _, it := range items.Items {
			if it.Status == proto.OrcaItemNeedsYou && it.Question == nil {
				waiting[string(it.ItemID)] = true
			}
			if it.Status != proto.OrcaItemNeedsYou || it.Question == nil || it.Question.EventID == "" {
				continue
			}
			waiting[orcaItemKey(it)] = true
			home := string(bot.HomeSessionID)
			persona := cardSession(personaOf, string(it.ChatSessionID), home)
			key := orcaItemKey(it)
			live[key] = persona != ""
			if persona == "" {
				continue // no home in Persona's list: Orca's own panel holds it
			}
			b.offerItem(ctx, key, itemPlace{session: persona, closed: closed[persona], listed: personaOf,
				bot: proto.BotRef{ID: proto.BotID(bot.BotID), Name: botName, Home: persona == personaOf[home]}}, it)
		}
	}
	b.bots.mu.Lock()
	for _, a := range b.bots.asks {
		if !slices.ContainsFunc(bots, func(bot proto.OrcaBot) bool { return string(bot.BotID) == a.bot }) {
			read[a.bot] = true // a bot that is gone waits on nothing
		}
	}
	b.bots.mu.Unlock()
	if complete {
		meta.nobodys = nobodysOf(chats, ofBots, homes.homes)
	}
	slices.SortFunc(homes.homes, func(a, b orcaBotHome) int { return strings.Compare(a.folder, b.folder) })
	if ctx.Err() != nil {
		return
	}
	changed, stale := b.bots.setMeta(meta, edits)
	if stale {
		b.bots.readSoon()
		return // what it read is from before a refresh or a call that knows better
	}
	if changed && b.wake != nil {
		select {
		case b.wake <- struct{}{}:
		default:
		}
	}
	b.publishBotHomes(homes)
	b.local.BotsChanged(ofBots) // the manager may have been told that one is nobody's
	b.settleItemCards(live, read)
	b.tellItems(bots, waiting)
}

// noteBotsFailure logs a failed read once until one works again.
func (b *Bridge) noteBotsFailure(err error) {
	b.bots.mu.Lock()
	defer b.bots.mu.Unlock()
	if !b.bots.logged {
		b.bots.logged = true
		b.logf("orca bridge: bots: %v", err)
	}
}

// publishBotHomes keeps homes for the session list and has the list pushed again when the fold changed. The chats opened
// or started from here are kept apart whether or not the bots' list, read a moment before, has them.
func (b *Bridge) publishBotHomes(homes *BotHomes) {
	b.bots.telling.Lock()
	defer b.bots.telling.Unlock()
	b.tellBotHomes(homes)
}

// botOwnKeep is how long a chat opened or started from here is kept apart on this side's word: the bots' list has it by
// then.
const botOwnKeep = time.Minute

// keepOwn has the chats just opened, here (own) or in Orca (seen), kept apart from the bot's runs in the first list they are
// in, which is about to be pushed: a list that folds one shows it in its place only after the next.
func (b *Bridge) keepOwn() {
	b.bots.telling.Lock()
	defer b.bots.telling.Unlock()
	b.bots.mu.Lock()
	homes, none := b.bots.homes, len(b.bots.own) == 0 && len(b.bots.seen) == 0
	b.bots.mu.Unlock()
	if !none && homes != nil {
		b.tellBotHomes(homes)
	}
}

// tellBotHomes is publishBotHomes for a caller that holds telling.
func (b *Bridge) tellBotHomes(homes *BotHomes) {
	if homes != nil && len(homes.homes) == 0 {
		homes = nil
	}
	if homes != nil {
		homes = &BotHomes{homes: homes.homes, keep: maps.Clone(homes.keep)}
		sessions := b.sessions()
		b.bots.mu.Lock()
		maps.DeleteFunc(b.bots.own, func(_ string, at time.Time) bool { return b.now().Sub(at) > botOwnKeep })
		for _, orca := range slices.AppendSeq(slices.Collect(maps.Keys(b.bots.own)), maps.Keys(b.bots.seen)) {
			if session := sessions[orca]; session != "" {
				homes.keep[session] = true
			}
		}
		b.bots.mu.Unlock()
	}
	b.bots.mu.Lock()
	changed := !b.bots.homes.Same(homes)
	b.bots.mu.Unlock()
	if changed {
		b.local.PublishBotHomes(homes)
	}
	b.bots.mu.Lock()
	b.bots.homes = homes // once the node has them: whoever waits for a new chat to be the bot's own looks here
	b.bots.mu.Unlock()
}

// orcaItemKey names one question of one item: a new question on the same item is another card.
func orcaItemKey(it proto.OrcaBotItem) string {
	return string(it.ItemID) + "/" + string(it.Question.EventID)
}

// settleItemCards takes down the cards of questions no longer waiting: of a bot whose items were read (read) and not
// among live. nil read is Orca being gone: every card is taken down, and what is known of its question kept, as it may
// still wait when Orca is back; so it is for a question no chat can hold now. A question asked again then is a new
// card: the hub refuses an id it has ended.
func (b *Bridge) settleItemCards(live, read map[string]bool) {
	b.bots.mu.Lock()
	for key, a := range b.bots.asks {
		held, waits := live[key]
		if held || read != nil && !read[a.bot] {
			continue
		}
		if a.cancel != nil {
			a.cancel() // its goroutine takes the card off the phone and hears how it ended (itemCardEnded)
			a.cancel = nil
			a.over()
		}
		if read != nil && !waits {
			delete(b.bots.asks, key)
		}
	}
	b.bots.mu.Unlock()
	b.keepItems()
}

// over ends a's card: the next one is another.
func (a *orcaItemAsk) over() { a.attempt, a.card, a.session = a.attempt+1, "", "" }

// itemPlace is where an item's card goes: the Persona session, whether that is of a chat Orca has closed, and whose it
// is.
type itemPlace struct {
	session string
	closed  bool
	bot     proto.BotRef
	listed  map[string]string // the sessions listed now: Orca session → Persona session
}

func (p itemPlace) lists(session string) bool {
	for _, listed := range p.listed {
		if listed == session {
			return true
		}
	}
	return false
}

// offerItem puts one item question on the phone unless it is there already, or was answered, handed back or expired.
// An answer the bot did not get is never dropped: while the item still waits on the question, the next read puts it on
// the phone again as a new card that says why (settleItem), or first sends an answer Orca may have taken once more. One
// whose place is another session by now is taken down and put up there by the read after its end is known: opening a chat
// no list had brings its question along. One that was up when the node stopped is asked for as it was, wherever its place
// is by now: the owner may have answered it meanwhile.
func (b *Bridge) offerItem(ctx context.Context, key string, place itemPlace, it proto.OrcaBotItem) {
	b.bots.mu.Lock()
	mine := &orcaItemAsk{bot: string(place.bot.ID)}
	if a := b.bots.asks[key]; a != nil {
		if a.cancel != nil && a.session != place.session {
			a.cancel()
			a.cancel = nil
			a.over()
			b.bots.mu.Unlock()
			return
		}
		if a.card != "" && !place.lists(a.session) {
			// No list has the session its card was on when the node stopped, so nobody can be asked how that ended. The owner
			// may have answered it: the next card says that this is not clear.
			a.over()
			a.failed = firstOf(a.failed, i18n.T(orcaItemLang(it, ""), "node-orca-items.unknown"))
		}
		mine.card, mine.session = a.card, a.session
		if a.done || a.retryAt.IsZero() || b.now().Before(a.retryAt) {
			b.bots.mu.Unlock()
			return
		}
		mine.attempt, mine.failed, mine.answer = a.attempt, a.failed, a.answer
	}
	b.bots.asks[key] = mine
	if m := mine.answer; m != nil {
		b.bots.mu.Unlock()
		b.bots.wg.Go(func() {
			switch refused, known := b.refusesBot(proto.OrcaRef(mine.bot)); {
			case refused: // whether it arrived stays open, and the question is left to Orca
				b.settleItem(key, mine, "")
			case !known:
				b.holdAnswer(key, mine, *m, b.now())
			default:
				b.sendItemMessage(ctx, key, mine, *m)
			}
		})
		return
	}
	earlier := ""
	if mine.card == "" {
		mine.card, mine.session = orcaItemCardID(key, mine.attempt), place.session
		if place.closed {
			// An earlier Persona Link may have left the question's card with this id, on the open Home Chat or here, and
			// kept no word of it. That one goes, answered by nobody, and this one has an id of its own.
			earlier, mine.card = mine.card, orcaItemCardID(key+"/closed", mine.attempt)
		}
	}
	ix := orcaItemInteraction(mine.session, it)
	ix.ID, ix.Bot = mine.card, &place.bot
	ix.Questions[0].Question = joinParagraphs(mine.failed, ix.Questions[0].Question)
	up, cancel := context.WithCancel(ctx)
	mine.cancel = cancel
	b.bots.mu.Unlock()
	if earlier != "" {
		_ = b.peer.Notify("interaction.cancel", interactionCancelParams{ID: earlier})
	}
	b.bots.wg.Go(func() {
		defer cancel()
		// Taken down, the card is withdrawn, and the ask goes on until the hub says how it ended: the owner may have
		// answered it a moment before.
		defer context.AfterFunc(up, func() {
			if ctx.Err() == nil {
				_ = b.peer.Notify("interaction.cancel", interactionCancelParams{ID: ix.ID})
			}
		})()
		var res proto.Resolution
		err := b.peer.Call(ctx, "interaction.create", interactionParams{Interaction: ix}, &res)
		text := ""
		if err == nil && !res.Dismiss { // else handed back, or nobody answered in time: Orca's own panel answers it
			text = orcaItemAnswer(ix, it, res)
		}
		if refused, _ := b.refusesBot(proto.OrcaRef(place.bot.ID)); refused { // a folder blocked meanwhile: the same
			text = ""
		}
		switch {
		case ctx.Err() != nil || !b.itemCardEnded(key, mine, text != ""):
		case err != nil:
			b.retryItem(key, mine, b.now().Add(orcaAskRetry))
		case text == "":
			b.settleItem(key, mine, "")
		default:
			b.answerItem(ctx, key, mine, it, ix.ID, text)
		}
	})
}

// itemCardEnded notes that the hub said how a's card ended, with an answer or without. false: there is nothing more to
// do for it, as its item stopped waiting on the question, or as the bridge took the card down and nobody had answered
// it before that; its question may then be asked again.
func (b *Bridge) itemCardEnded(key string, a *orcaItemAsk, answered bool) bool {
	b.bots.mu.Lock()
	defer b.bots.mu.Unlock()
	if b.bots.asks[key] != a {
		return false
	}
	if a.cancel == nil && !answered {
		a.retryAt = b.now()
		b.bots.at = time.Time{} // it may only have moved to another session: put it up there at the next refresh
		return false
	}
	a.cancel = nil
	return true
}

// orcaOwnerOnlyItemMessage is the invalid_argument Orca returns when a local CLI calls bots.items.owner.*.
// The owner changes the item in Orca. The sentence is matched, not every invalid_argument.
const orcaOwnerOnlyItemMessage = "Only your owner changes items this way, in Orca."

// orcaOwnerItemWriteRefused reports that Orca turned the owner comment down because this caller may not
// change items. Retrying cannot succeed on this runtime.
func orcaOwnerItemWriteRefused(err error) bool {
	var e *orcart.Error
	return errors.As(err, &e) && e.Code == "invalid_argument" && strings.Contains(e.Message, orcaOwnerOnlyItemMessage)
}

// retryItem has the item question a, which the node could not take, offered again at at under the same card id.
func (b *Bridge) retryItem(key string, a *orcaItemAsk, at time.Time) {
	b.bots.mu.Lock()
	defer b.bots.mu.Unlock()
	if b.bots.asks[key] == a { // else taken down meanwhile (another card may stand for the question now)
		a.retryAt = at
	}
}

// orcaItemCardID is the card id of an item question's attempt-th time on the phone, by orcaCardID's rule (the first
// one's is the question's alone, the same after a node restart; a later one's its own) under its own prefix.
func orcaItemCardID(key string, attempt int) string {
	return "orcaitem_" + strings.TrimPrefix(orcaCardID(key, attempt), "orca_")
}

// orcaItemInteraction is the question card of an item: one question per decision of the bot's ask, with its quick
// replies as options, the item's title and the ask's context (Markdown, the bot's own words) above the first; an ask
// without decisions is one question to answer in words.
func orcaItemInteraction(persona string, it proto.OrcaBotItem) *proto.Interaction {
	q := it.Question
	ix := &proto.Interaction{SessionID: persona, Kind: proto.IxQuestion, Format: "markdown", Summary: it.Title}
	lead := orcaItemLead(it)
	if len(q.Decisions) == 0 {
		ix.Questions = []proto.Question{{Question: joinParagraphs(lead, strings.TrimSpace(q.Text)),
			Options: []proto.QuestionOption{}}}
		if strings.TrimSpace(q.Text) == "" {
			ix.Questions[0].Question = joinParagraphs(lead, q.Gist)
		}
		return ix
	}
	for i, d := range q.Decisions {
		pq := proto.Question{Question: d.Question, MultiSelect: d.Multi, Options: []proto.QuestionOption{}}
		if i == 0 {
			pq.Question = joinParagraphs(lead, d.Question)
		}
		for _, r := range d.Replies {
			pq.Options = append(pq.Options, proto.QuestionOption{Label: orcaOptionLabel(r), Description: r.Detail})
		}
		ix.Questions = append(ix.Questions, pq)
	}
	return ix
}

// orcaRecommended marks the options a bot recommends as the agents mark theirs: every client shows it as "Recommended",
// and an answer names the option with it. proto.Question.Recommend would say that the assistant recommends it.
const orcaRecommended = "(Recommended)"

// orcaOptionLabel is a reply of a bot's as its card offers it.
func orcaOptionLabel(r proto.OrcaItemReply) string {
	if r.Recommended && !strings.HasSuffix(r.Label, orcaRecommended) {
		return r.Label + " " + orcaRecommended
	}
	return r.Label
}

// orcaOwnLabels is answer with the options of d as Orca calls them.
func orcaOwnLabels(d proto.OrcaItemDecision, answer string) string {
	for _, r := range d.Replies {
		if shown := orcaOptionLabel(r); shown != r.Label {
			answer = strings.ReplaceAll(answer, shown, r.Label)
		}
	}
	return answer
}

// orcaItemLead is what goes above an item's first question: its title in bold, then the ask's context (the question's
// text before its first decision; its gist when the decisions cannot be found in it).
func orcaItemLead(it proto.OrcaBotItem) string {
	q := it.Question
	title := ""
	if t := strings.TrimSpace(it.Title); t != "" {
		title = "**" + t + "**"
	}
	if len(q.Decisions) == 0 {
		return title
	}
	context := strings.TrimSpace(q.Gist)
	text := q.Text
	if i := strings.LastIndex(text, q.Decisions[0].Question); i > 0 {
		before := strings.TrimSpace(text[:i])
		before = strings.TrimSpace(strings.TrimSuffix(before, "1.")) // several decisions are numbered
		if before != "" {
			context = before
		}
	}
	return joinParagraphs(title, context)
}

// joinParagraphs joins the parts with words in them, a blank line between.
func joinParagraphs(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "\n\n")
}

// orcaItemAnswer is what answering the card posts to the item, in Orca's own format: a single decision's answer as it
// came (a reply's label, several labels joined by ", ", or words of the owner's own); with several decisions, one line
// each, "<the question's first line> → <answer>", for the decisions answered. Typed words with no decision answered
// go as they are.
func orcaItemAnswer(ix *proto.Interaction, it proto.OrcaBotItem, res proto.Resolution) string {
	q := it.Question
	if len(q.Decisions) <= 1 {
		if len(ix.Questions) > 0 {
			if a := strings.TrimSpace(res.Answers[ix.Questions[0].Question]); a != "" {
				for _, d := range q.Decisions {
					a = orcaOwnLabels(d, a)
				}
				return a
			}
		}
		return strings.TrimSpace(res.Text)
	}
	var lines []string
	for i, d := range q.Decisions {
		if i >= len(ix.Questions) {
			break
		}
		if a := strings.TrimSpace(res.Answers[ix.Questions[i].Question]); a != "" {
			lines = append(lines, orcaQuestionLine(d.Question)+" → "+orcaOwnLabels(d, a))
		}
	}
	if len(lines) == 0 {
		return strings.TrimSpace(res.Text)
	}
	return strings.Join(lines, "\n")
}

var (
	orcaLineMarkRe   = lazyre.New(`^(#{1,6}|>|[-*+]|\d+[.)])\s+`)
	orcaLineLinkRe   = lazyre.New(`!?\[([^\]]*)\]\([^)]*\)`)
	orcaLineStrongRe = lazyre.New(`(\*\*|__)(.+?)(\*\*|__)`)
	orcaLineCodeRe   = lazyre.New("`([^`]*)`")
)

// orcaQuestionLine is a question's first line with words, as plain words: how Orca names a decision in an answer that
// answers several ("<line> → <answer>").
func orcaQuestionLine(question string) string {
	for _, line := range strings.Split(question, "\n") {
		line = strings.TrimSpace(line)
		line = orcaLineMarkRe.ReplaceAllString(line, "")
		line = orcaLineLinkRe.ReplaceAllString(line, "$1")
		line = orcaLineStrongRe.ReplaceAllString(line, "$2")
		line = orcaLineCodeRe.ReplaceAllString(line, "$1")
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}
