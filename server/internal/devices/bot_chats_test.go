package devices

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func blockedNow(d *Devices, machine string) string {
	return fmt.Sprint(slices.Sorted(slices.Values(d.BlockedBotChats(machine))))
}

func (s *memStore) has(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.kv[key])
}

// Whose chats a computer has listed is known to the next manager, which gets no list with them while their bot is blocked. It goes by the
// rules of now: one that only hides blocks none, and a lift brings them back.
func TestABotsChatsAreKnownAfterARestart(t *testing.T) {
	st := newMemStore()
	d := newTestDevices(t)
	d.opts.Store = st
	m := offlineMachine(d, "mac", "Studio Mac")
	m.takeRows(botNode().sessions())
	eventually(t, 5*time.Second, "the chats are kept", func() bool { return st.has(botChatsKey("mac")) != "" })
	kept := st.has(botChatsKey("mac"))
	m.takeRows(botNode().sessions()) // the same again is not written again
	block(t, m, "/bots/helper")

	next := newTestDevices(t)
	next.opts.Store = st
	m2, other := offlineMachine(next, "mac", "Studio Mac"), offlineMachine(next, "win", "Office PC")
	if got := blockedNow(next, "mac"); got != "[home side]" {
		t.Errorf("after a restart: %s", got)
	}
	if bot, blocked := next.BlockedBotChat("mac", "side", ""); !blocked || bot.ID != "b1" || !botBlocked(m2.refuseBlockedBot(t.Context(), "session.items", map[string]string{"session_id": "home"})) {
		t.Errorf("a call about one is not refused: %+v, %t", bot, blocked)
	}
	block(t, other, "/bots/helper")
	if got := blockedNow(next, "win"); got != "[]" {
		t.Errorf("another computer with the same rule: %s", got)
	}
	block(t, m2, "/work/site")
	if got := blockedNow(next, "mac"); got != "[side]" {
		t.Errorf("the folder of its side chat alone: %s", got)
	}
	block(t, m2, "") // the rule that hides stays
	if got := blockedNow(next, "mac"); got != "[]" {
		t.Errorf("lifted: %s", got)
	}
	if now := st.has(botChatsKey("mac")); now != kept {
		t.Errorf("written without anything new: %s", now)
	}
}

// later is d later on a test's virtual clock.
func later(d time.Duration) {
	time.Sleep(d) // sleep-ok: the clock of synctest
}

// unknownThere are the sessions, of those that an archive has of machine's Orca in folder, that nobody is given.
func unknownThere(d *Devices, machine, folder string, sessions ...string) (unknown []string) {
	owners := d.UnknownOwners(machine)
	for _, session := range sessions {
		if owners != nil && owners(session, folder) {
			unknown = append(unknown, session)
		}
	}
	return unknown
}

// Of the sessions something is kept of from before that, the computer is asked while a folder is blocked, until it answers and again when it
// may know more. Only its word about one that it was asked of counts, for the next manager too. One that it says nothing of stays unknown.
func TestTheComputerSaysWhoseChatsOldSessionsAre(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newHeldMem()
		putHeld(t, st, "maybe", "a", db.HeldFailed, db.HeldUnclear, time.Now())
		d, _ := heldDevices(t, st, time.Hour)
		var mu sync.Mutex
		var told []string
		d.opts.HiddenAgentDirsChanged = func(machine string) { mu.Lock(); defer mu.Unlock(); told = append(told, machine) }
		n, up := botNode(), make(chan struct{})
		n.listed = []string{"second"}
		var asked [][]wireids.SessionID
		var answer proto.SessionsBots
		failing := errors.New("busy")
		n.whose = func(sessions []wireids.SessionID) (proto.SessionsBots, error) {
			mu.Lock()
			defer mu.Unlock()
			slices.Sort(sessions)
			asked = append(asked, sessions)
			return answer, failing
		}
		t.Cleanup(func() { later(time.Minute) }) // a question that is under way when the machine is let go ends
		m := laterMachine(t, d, "mac", "Studio Mac", n, up)
		all := []string{"archived", "plain", "second", "gone", "archived"}
		var archive any = "first"
		learn := func() { d.LearnBotChats("mac", archive, func() []string { return all }) }
		want := func(what string, times, tellings int, last ...wireids.SessionID) {
			t.Helper()
			synctest.Wait()
			mu.Lock()
			defer mu.Unlock()
			if len(asked) != times || len(told) != tellings || times > 0 && last != nil && !slices.Equal(asked[times-1], last) {
				t.Errorf("%s: asked %v, want %d times and last %v; told %d times, want %d", what, asked, times, last, len(told), tellings)
			}
		}
		unknown := func(what string, want ...string) {
			t.Helper()
			if got := unknownThere(d, "mac", "/bots/helper", "archived", "plain", "maybe", "gone"); !slices.Equal(got, want) {
				t.Errorf("%s: %q are given to nobody, want %q", what, got, want)
			}
		}
		learn()
		d.LearnBotChats("nope", archive, nil)
		unknown("no rule")
		block(t, m, "/bots/helper")
		learn()
		want("away", 0, 1)
		unknown("away", "archived", "plain", "maybe", "gone")
		close(up)
		later(time.Second)
		learn()
		want("a computer that does not answer", 1, 1, "archived", "gone", "maybe", "plain")
		learn()
		later(botChatsAgain - time.Second)
		want("not at once again", 1, 1)
		unknown("not answered", "archived", "plain", "maybe", "gone")
		mu.Lock()
		chat := func(id wireids.SessionID, bot proto.BotID) proto.SessionOfBot {
			return proto.SessionOfBot{SessionID: id, Bot: proto.BotRef{ID: bot, Name: "Helper"}, Folder: "/work/site", Home: "/bots/helper"}
		}
		failing, answer = nil, proto.SessionsBots{Chats: []proto.SessionOfBot{chat("archived", "b1"), chat("maybe", "b1"), chat("not-asked", "b1"), chat("gone", "")},
			Nobodys: []wireids.SessionID{"plain", "archived", "not-asked-either"}}
		mu.Unlock()
		later(2 * time.Second)
		want("by itself a while later", 2, 2, "archived", "gone", "maybe", "plain")
		unknown("answered", "gone")
		if got := blockedNow(d, "mac"); got != "[archived maybe]" {
			t.Errorf("the bot's chats: %s", got)
		}
		if got := unknownThere(d, "mac", "/bots/helper", "not-asked", "not-asked-either"); len(got) != 2 {
			t.Errorf("its word of one that it was not asked of counts: only %q are unknown", got)
		}
		learn()
		later(time.Hour)
		want("answered", 2, 2)

		say := func() { _ = n.peer.Notify(proto.EventOrcaBotsChanged, map[string]any{}) }
		say()
		want("its bots changed", 3, 2, "gone", "plain")
		mu.Lock()
		answer = proto.SessionsBots{Nobodys: []wireids.SessionID{"gone"}}
		mu.Unlock()
		say()
		want("and again at once", 3, 2)
		later(botChatsPause)
		want("a moment later", 4, 3, "gone", "plain")
		unknown("all known")
		say()
		later(time.Hour)
		want("recheck both ownerless chats", 5, 3, "gone", "plain")

		archive, all = "second", append(all, "new")
		learn()
		want("another archive", 6, 3, "new")
		learn()
		later(time.Hour)
		want("the same archive", 6, 3)
		block(t, m, "")
		putHeld(t, st, "held-later", "b", db.HeldFailed, db.HeldUnclear, time.Now())
		d.held.mu.Lock()
		d.held.loaded = false
		d.held.mu.Unlock()
		learn()
		want("a message held later, while nothing is blocked", 6, 4)
		block(t, m, "/bots/helper")
		learn()
		want("a message held later", 7, 5, "held-later")
		n.drop()
		later(time.Minute)
		learn()
		want("another connection", 8, 5, "gone", "held-later", "new", "plain")

		unknown("omitted ownerless chats stay known")
		mu.Lock()
		answer = proto.SessionsBots{Chats: []proto.SessionOfBot{chat("plain", "b1")}, Unknown: []wireids.SessionID{"gone"}}
		mu.Unlock()
		say()
		later(botChatsPause)
		want("late assignment and explicit withdrawal", 9, 6, "gone", "held-later", "new", "plain")
		unknown("withdrawn", "gone")
		block(t, m, "/work")
		if got := blockedNow(d, "mac"); got != "[archived maybe plain]" {
			t.Errorf("by the folder they work in: %s", got)
		}
		if got := unknownThere(d, "mac", "/bots/helper", "new"); len(got) != 0 {
			t.Errorf("in a folder that is not blocked: %q", got)
		}
		block(t, m, "")
		unknown("lifted")
		if d.UnknownOwners("mac") != nil || d.UnknownOwners("nope") != nil {
			t.Error("unknown owners while nothing is blocked")
		}
		later(time.Minute)
		next := newTestDevices(t)
		next.opts.Store = st
		block(t, offlineMachine(next, "mac", "Studio Mac"), "/bots/helper")
		block(t, offlineMachine(next, "win", "Office PC"), "/bots/helper")
		if got := blockedNow(next, "mac"); got != "[archived maybe plain]" {
			t.Errorf("after a restart, away: %s", got)
		}
		if got := unknownThere(next, "mac", "/bots/helper", "archived", "plain", "maybe", "gone", "new"); !slices.Equal(got, []string{"gone", "new"}) {
			t.Errorf("after a restart, away: %q are unknown", got)
		}
		if got := unknownThere(next, "win", "/bots/helper", "plain"); len(got) != 1 {
			t.Errorf("the same id on another computer: %q", got)
		}
	})
}

// What the computer says while the answer to a question is on its way may be news that the answer does not have: it is asked again.
func TestNewsWhileTheComputerAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newTestDevices(t)
		d.opts.Store = newMemStore()
		up, asked := make(chan struct{}), atomic.Int32{}
		close(up)
		n := botNode()
		n.whose = func([]wireids.SessionID) (proto.SessionsBots, error) {
			if asked.Add(1) == 1 {
				_ = n.peer.Notify(proto.EventOrcaBotsChanged, map[string]any{})
				later(time.Second)
				return proto.SessionsBots{Chats: []proto.SessionOfBot{{SessionID: "old", Bot: proto.BotRef{ID: "stale"}, Folder: "/bots/helper"}}}, nil
			}
			return proto.SessionsBots{Nobodys: []wireids.SessionID{"old"}}, nil
		}
		t.Cleanup(func() { later(time.Minute) })
		m := laterMachine(t, d, "mac", "Studio Mac", n, up)
		later(time.Second)
		block(t, m, "/bots/helper")
		d.LearnBotChats("mac", "archive", func() []string { return []string{"old"} })
		later(time.Minute)
		if got := unknownThere(d, "mac", "/bots/helper", "old"); len(got) != 0 || asked.Load() != 2 {
			t.Errorf("unknown %q, asked %d times", got, asked.Load())
		}
		if got := blockedNow(d, "mac"); got != "[home side]" {
			t.Errorf("stale reply persisted: %s", got)
		}
	})
}

// An older computer does not know the question, or has no word for a chat of nobody's. It is asked again only as seldom as one that fails,
// or not at all, and nothing is known meanwhile.
func TestAnOlderComputerIsNoWordOfWhoseChatItIs(t *testing.T) {
	t.Run("without the method", func(t *testing.T) {
		olderComputer(t, 11, &rpc.Error{Code: "method_not_found", Message: "unknown method"})
	})
	t.Run("without a word for nobody's", func(t *testing.T) { olderComputer(t, 1, nil) })
}

func olderComputer(t *testing.T, most int32, answer error) {
	synctest.Test(t, func(t *testing.T) {
		d := newTestDevices(t)
		d.opts.Store = newMemStore()
		up, asked := make(chan struct{}), atomic.Int32{}
		close(up)
		n := botNode()
		n.whose = func([]wireids.SessionID) (proto.SessionsBots, error) {
			asked.Add(1)
			return proto.SessionsBots{}, answer
		}
		t.Cleanup(func() { later(time.Minute) })
		m := laterMachine(t, d, "mac", "Studio Mac", n, up)
		later(time.Second)
		block(t, m, "/bots/helper")
		for range 10 {
			d.LearnBotChats("mac", "archive", func() []string { return []string{"gone"} })
			later(botChatsAgain)
		}
		if got := unknownThere(d, "mac", "/bots/helper", "gone"); len(got) != 1 || asked.Load() == 0 || asked.Load() > most {
			t.Errorf("unknown %q, asked %d times", got, asked.Load())
		}
	})
}

// What nobody is given: a session of an unknown owner in a blocked folder, or one whose folder is not known. The computer's own words, the
// sessions it is to list whatever the rules say, a rule that is off or only hides, and other folders keep one from it. While the rules
// cannot be read, any may be.
func TestWhatNobodyIsGiven(t *testing.T) {
	st := &unreadStore{memStore: newMemStore()}
	d := newTestDevices(t)
	d.opts.Store = st
	m := offlineMachine(d, "mac", "Studio Mac")
	m.info.Home = "/home/user"
	st.unread.Store(true)
	if got := unknownThere(d, "mac", "/work/site", "old"); len(got) != 1 {
		t.Errorf("rules that are not read: %q", got)
	}
	st.unread.Store(false)
	m.hiddenDirs.failedAt = time.Time{}
	block(t, m, "~/bots")
	d.SetKeep(map[string][]string{"mac": {"kept"}})
	m.takeRows([]proto.Session{{SessionID: "chat", Cwd: "/work/site", Hierarchy: &proto.SessionHierarchy{Bot: &proto.BotRef{ID: "b1"}}}, {SessionID: "row", Cwd: "/home/user/bots/helper"}})
	for _, c := range []struct {
		what, session, folder string
		want                  bool
	}{
		{"nobody knows", "old", "/home/user/bots/helper", true},
		{"no folder", "old", "", true},
		{"another folder", "old", "/work/site", false},
		{"a bot's", "chat", "/home/user/bots/helper", false}, // blocked by what is known of it (BlockedBotChats)
		{"kept is not ownership", "kept", "/home/user/bots/helper", true},
		{"listed without a word of a bot", "row", "/home/user/bots/helper", true},
	} {
		if got := len(unknownThere(d, "mac", c.folder, c.session)) == 1; got != c.want {
			t.Errorf("%s: %t", c.what, got)
		}
	}
}

// A call about an archived session of Orca's whose owner is unknown is answered as for one that is not there, and gets nowhere: it is not
// sent, not held for later, and not said to be a bot's. What lets go of something goes, and any other session is as before.
func TestCallsAboutASessionOfAnUnknownOwner(t *testing.T) {
	d := newTestDevices(t)
	d.opts.Store = newMemStore()
	m := offlineMachine(d, "mac", "Studio Mac")
	block(t, m, "/bots/helper")
	m.sessions = []proto.Session{{SessionID: "listed", Cwd: "/work/site"}}
	m.sessionOffsets = m.takeRows(m.sessions)
	row := func(folder, source string) proto.Session {
		return proto.Session{Cwd: folder, SourceKind: proto.SourceRuntime, SourceInstanceID: source}
	}
	archive := map[string]proto.Session{"old": row("/bots/helper", proto.EngineOrca), "elsewhere": row("/work/site", proto.EngineOrca), "other": row("/bots/helper", "another")}
	refused := func(method, session string) bool {
		t.Helper()
		err := m.refuseBlockedBot(t.Context(), method, map[string]string{"session_id": session})
		var said *rpc.Error
		if err != nil && (!errors.As(err, &said) || said.Code != proto.CodeNotFound) {
			t.Errorf("%s %s: %v", method, session, err)
		}
		return err != nil
	}
	if refused("session.items", "old") {
		t.Error("refused where there is no archive")
	}
	d.SetKeep(map[string][]string{"mac": {"old"}})
	read := false
	d.opts.ArchivedRow = func(machine, session string) (proto.Session, bool, bool) {
		row, ok := archive[session]
		return row, ok && read && machine == "mac", read
	}
	for session, want := range map[string]bool{"old": true, "elsewhere": true, "listed": false} {
		if got := refused("session.items", session); got != want {
			t.Errorf("before the archive is read: %s: %t", session, got)
		}
	}
	read = true
	for _, method := range []string{"session.items", "session.send", "session.watch"} {
		for session, want := range map[string]bool{"old": true, "elsewhere": false, "other": false, "not archived": false, "listed": false} {
			if got := refused(method, session); got != want {
				t.Errorf("%s: %s: %t", method, session, got)
			}
		}
	}
	if refused("session.unwatch", "old") {
		t.Error("the end of a watch is refused")
	}
	d.opts.HeldChanged = func(string) { t.Error("something is held") }
	if _, err := d.Call(t.Context(), heldSend("mac", "old", "a", "hello")); err == nil || len(d.heldSessions("mac")) != 0 {
		t.Errorf("a message to it: %v, held %v", err, d.heldSessions("mac"))
	}
	block(t, m, "")
	if refused("session.items", "old") {
		t.Error("refused after the lift")
	}
}

// A computer that has been away since this manager started has not said where its home is. A rule with "~", or with another name of the
// home, holds then too: for the chats known as a bot's, for those nobody knows, and for its cards.
func TestARuleHoldsBeforeTheComputerSaysItsHome(t *testing.T) {
	for _, rule := range []string{"~/.orca/bots/helper", "/home/user/.orca/bots/helper", "/data/home/user/.orca/bots/*"} {
		d := newTestDevices(t)
		d.opts.Store = newMemStore()
		m := offlineMachine(d, "mac", "Studio Mac")
		m.takeRows([]proto.Session{{SessionID: "chat", Cwd: "/data/home/user/.orca/bots/helper", Hierarchy: &proto.SessionHierarchy{Bot: &proto.BotRef{ID: "b1", Home: true}}}})
		block(t, m, rule)
		check := func(home string) {
			t.Helper()
			const folder, other = "/data/home/user/.orca/bots/helper", "/data/home/user/work/helper"
			if got := blockedNow(d, "mac"); got != "[chat]" || len(unknownThere(d, "mac", folder, "old")) != 1 || !d.BlocksAgentSession("mac", "s", folder) || !d.BlocksAgentFolder("mac", folder) {
				t.Errorf("%s, home %q: the bot's chats %s, unknown %q", rule, home, got, unknownThere(d, "mac", folder, "old"))
			}
			if len(unknownThere(d, "mac", other, "old")) != 0 || d.BlocksAgentSession("mac", "s", other) || d.BlocksAgentFolder("mac", other) {
				t.Errorf("%s, home %q: another folder is blocked too", rule, home)
			}
		}
		check("")
		m.mu.Lock()
		m.info.Home, m.info.HomeReal = "/home/user", "/data/home/user"
		m.mu.Unlock()
		check("/home/user")
	}
}

// unreadStore is a store that can be written while it cannot be read.
type unreadStore struct {
	*memStore
	unread atomic.Bool
}

func (s *unreadStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if s.unread.Load() {
		return false, errors.New("not read")
	}
	return s.memStore.Setting(ctx, key, out)
}

// What cannot be read is not written over, and is read again later. What the lists say meanwhile holds, and is added to it.
func TestABookThatCannotBeRead(t *testing.T) {
	st := &unreadStore{memStore: newMemStore()}
	book, _ := json.Marshal(botChatBook{Chats: map[string]botChat{"old": {Bot: proto.BotRef{ID: "b1"}, Folder: "/bots/helper"}, "side": {Bot: proto.BotRef{ID: "b1"}, Folder: "/before"}}})
	rules, _ := json.Marshal([]proto.HiddenAgentDir{{Pattern: "/bots/helper", Enabled: true, Action: proto.AgentDirBlock}})
	st.kv = map[string]json.RawMessage{botChatsKey("mac"): book, hiddenAgentDirsKey("mac"): rules}
	d := newTestDevices(t)
	d.opts.Store = st
	m := offlineMachine(d, "mac", "Studio Mac")
	if !d.BlocksAgentFolder("mac", "/bots/helper") {
		t.Fatal("the rule is read")
	}
	st.unread.Store(true)
	m.takeRows(botNode().sessions())
	if got := blockedNow(d, "mac"); got != "[home side]" {
		t.Errorf("by the lists alone: %s", got)
	}
	eventually(t, 5*time.Second, "the write to end", func() bool { m.botChats.mu.Lock(); defer m.botChats.mu.Unlock(); return !m.botChats.writing })
	st.unread.Store(false)
	if st.has(botChatsKey("mac")) != string(book) {
		t.Fatal("written over")
	}
	m.botChats.mu.Lock()
	m.botChats.readAgain = time.Time{}
	m.botChats.mu.Unlock()
	m.takeRows(botNode().sessions())
	eventually(t, 5*time.Second, "both kept", func() bool {
		var now botChatBook
		_, err := st.Setting(t.Context(), botChatsKey("mac"), &now)
		return err == nil && len(now.Chats) == 4 && now.Chats["side"].Folder == "/work/site"
	})
	if got := blockedNow(d, "mac"); got != "[home old side]" {
		t.Errorf("with what was kept: %s", got)
	}
}

// The book is bounded: the chat unseen for the longest goes first.
func TestTheBookOfABotsChatsIsBounded(t *testing.T) {
	var c botChats
	now := time.Now()
	for i := range botChatsKept + 2 {
		c.put(fmt.Sprint(i), botChat{Bot: proto.BotRef{ID: "b1"}, Folder: "/bots/helper", Seen: now.Add(time.Duration(i) * time.Second)}, "")
	}
	if len(c.book.Chats) != botChatsKept || c.folders("0") != nil || c.folders("1") != nil || c.folders("2") == nil {
		t.Errorf("%d kept, the oldest %v %v %v", len(c.book.Chats), c.folders("0"), c.folders("1"), c.folders("2"))
	}
}

// Those seen to be nobody's are bounded too, and none is one that is known as a bot's.
func TestTheBookOfNobodysChatsIsBounded(t *testing.T) {
	var c botChats
	now := time.Now()
	c.put("chat", botChat{Bot: proto.BotRef{ID: "b1"}, Seen: now}, "")
	c.putNobodys("chat", now)
	for i := range botChatsKept + 1 {
		c.putNobodys(fmt.Sprint(i), now.Add(time.Duration(i)*time.Second))
	}
	if len(c.book.Nobodys) != botChatsKept || !c.unknown("0") || c.unknown("1") || c.unknown("chat") || c.bot("chat").ID != "b1" {
		t.Errorf("%d kept, unknown: %t %t %t", len(c.book.Nobodys), c.unknown("0"), c.unknown("1"), c.unknown("chat"))
	}
	c.changed = false
	if c.putNobodys("1", now.Add(time.Hour)); c.changed {
		t.Error("the same again is written")
	}
	if c.put("1", botChat{Bot: proto.BotRef{ID: "b1"}, Seen: now}, ""); c.bot("1").ID != "b1" || len(c.book.Nobodys) != botChatsKept-1 {
		t.Error("one that is given to a bot is still nobody's")
	}
}

// The same chat listed again is nothing to write down, but that it was seen after a long while is.
func TestWhatIsNewInTheBookOfABotsChats(t *testing.T) {
	var c botChats
	now := time.Now()
	put := func(what string, chat botChat, home string, changed bool) {
		t.Helper()
		c.changed = false
		if c.put("chat", chat, home); c.changed != changed {
			t.Errorf("%s: changed %t", what, c.changed)
		}
	}
	chat := botChat{Bot: proto.BotRef{ID: "b1", Name: "Helper"}, Folder: "/bots/helper", Seen: now}
	put("a new chat", chat, "", true)
	put("the same", chat, "", false)
	put("where its bot lives", chat, "/bots/helper", true)
	chat.Seen = now.Add(botChatSeenEvery - time.Second)
	put("seen again", chat, "/bots/helper", false)
	chat.Seen = now.Add(botChatSeenEvery)
	put("seen after a week", chat, "/bots/helper", true)
	chat.Folder = "/work/site"
	put("moved", chat, "", true)
	chat.Folder = ""
	put("its folder not known now", chat, "", false)
	if got := c.folders("chat"); !slices.Equal(got, []string{"/work/site", "/bots/helper"}) {
		t.Errorf("its folders are %v", got)
	}
}
