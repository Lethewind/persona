package orcahost

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
)

// rosterFake is a current Orca (bots.list) with three bots: "asks" has an item waiting on its owner, "runs" a scheduled
// run at work beside its Home Chat, and nobody has opened "new" yet.
type rosterFake struct {
	*orcarttest.Fake
	chats map[string][]any          // workspace → its chats' rows in worktree.ps
	items map[string]map[string]any // nil: they cannot be read
	needs map[string]any
	kept  []orcawire.BotQuestion // what the bridge keeps of the bots' questions
}

func newRosterFake(t *testing.T) *rosterFake {
	t.Helper()
	f := &rosterFake{Fake: orcarttest.New(t), needs: map[string]any{"asks": 1}}
	f.chats = map[string][]any{
		"folder:ws-asks": {rosterRow("asks-home", "claude", "done", 100, 90, "It is **ready**.")},
		"folder:ws-runs": {rosterRow("runs-home", "antigravity", "done", 200, 180, "Nothing new."),
			rosterRow("runs-nightly", "antigravity", "working", 300, 290, "")},
	}
	f.items = map[string]map[string]any{
		"asks": {"counts": map[string]any{"needs_you": 1, "planned": 2, "done": 5}, "items": []any{
			map[string]any{"uid": "later", "status": "needs_you", "snoozedUntil": time.Now().Add(time.Hour).UnixMilli(),
				"question": map[string]any{"eventId": "e9", "text": "Not now", "gist": "Not now"}},
			map[string]any{"uid": "fix", "status": "needs_you", "question": map[string]any{"eventId": "e4", "gist": "The fix is ready.",
				"text": "The fix is ready.\n\nMerge it today?", "decisions": []any{map[string]any{"question": "Merge it today?", "replies": []any{}}}}}}},
		"runs": {"counts": map[string]any{"working": 1, "done": 1}, "items": []any{map[string]any{"uid": "watch", "status": "working"}}},
		"new":  {"counts": map[string]any{}, "items": []any{}},
	}
	bot := func(id, home, agent string, created int) map[string]any {
		b := map[string]any{"id": id, "name": id, "agent": agent, "paused": id == "new", "hostId": "local", "folder": id,
			"folderWorkspaceId": "ws-" + id, "chatSessionId": nil, "createdAt": created}
		if home != "" {
			b["chatSessionId"] = home
		}
		return b
	}
	f.Handle("bots.list", func(orcarttest.Params) any {
		return orcarttest.Params{"bots": []any{bot("asks", "asks-home", "claude", 10), bot("runs", "runs-home", "claude", 20), bot("new", "", "codex", 30)},
			"needsYou": f.needs}
	})
	f.Handle("bots.roster", func(orcarttest.Params) any {
		row := func(id, agent string) any {
			return orcarttest.Params{"id": id, "name": id, "agent": agent, "paused": id == "new", "linked": []any{}, "specialty": "Does " + id}
		}
		return orcarttest.Params{"bots": []any{row("runs", "claude"), row("asks", "claude"), row("new", "codex")}}
	})
	f.Handle("bots.items.list", func(p orcarttest.Params) any {
		if f.items == nil {
			return orcarttest.Fail{Code: "runtime_busy"}
		}
		id, _ := p["botId"].(string)
		answer := orcarttest.Params{"botId": id, "botName": id}
		for k, v := range f.items[id] {
			answer[k] = v
		}
		return answer
	})
	f.tree()
	return f
}

func rosterRow(session, agent, state string, updated, since int, said string) orcarttest.Params {
	return orcarttest.Params{"paneKey": "structured-agent-session-" + session + ":aa", "agentType": agent, "state": state,
		"updatedAt": updated, "stateStartedAt": since, "lastAssistantMessage": said}
}

func (f *rosterFake) tree() {
	trees := []map[string]any{orcarttest.Worktree("repo::/w/app", "/w/app", "refs/heads/main",
		orcarttest.Agent("tab1:leaf1", "claude", "working"))}
	for _, id := range []string{"asks", "runs", "new"} {
		w := orcarttest.Worktree("folder:ws-"+id, "/home/example/.orca/bots/"+id, "")
		w["workspaceKind"], w["agents"] = "folder-workspace", append([]any{}, f.chats["folder:ws-"+id]...)
		trees = append(trees, w)
	}
	f.SetWorktrees(trees...)
}

// read is one agentbot.roster, and the calls Orca got for it.
func (f *rosterFake) read(t *testing.T, r *BotRoster, sessions map[string]string) (map[string]proto.OrcaBot, []string) {
	t.Helper()
	f.Reset()
	roster, err := r.Read(t.Context(), &orcart.Client{MetaPath: f.MetaPath}, sessions, f.kept)
	if err != nil || !roster.Running {
		t.Fatalf("roster %+v %v", roster, err)
	}
	bots := map[string]proto.OrcaBot{}
	for _, b := range roster.Bots {
		bots[string(b.BotID)] = b
	}
	var items []string
	for _, p := range f.Params("bots.items.list") {
		items = append(items, p["botId"].(string))
	}
	for method, n := range map[string]int{"bots.list": 1, "bots.roster": 1, "worktree.ps": 1, "bots.chats": 0} {
		if got := f.Count(method); got != n {
			t.Errorf("%s asked %d times, want %d", method, got, n)
		}
	}
	return bots, items
}

// A current Orca is asked once for the bots, once for their workspaces and only for the items that say something new:
// those of a bot that waits on its owner, or whose chats did something since. What comes out: whose turn it is, what each
// one's chats are doing (its own runs are its work too), its last words, its newest open question and its last turn, the
// Agent its Home Chat runs, and the Persona session this computer lists that chat under.
func TestBotRosterOfACurrentOrca(t *testing.T) {
	f := newRosterFake(t)
	var r BotRoster
	bots, items := f.read(t, &r, map[string]string{"asks-home": "persona-asks"})
	want := map[string]proto.OrcaBot{
		"asks": {BotID: "asks", Name: "asks", Agent: "claude", Specialty: "Does asks", HomeSessionID: "asks-home", SessionID: "persona-asks",
			LastActiveMs: 90, Folder: "/home/example/.orca/bots/asks", NeedsYou: 1, Open: 3, State: proto.OrcaBotStateIdle,
			LastSaid: "It is **ready**.", Ask: "Merge it today?", Waiting: []proto.OrcaBotWaiting{{ID: "fix/e4", SessionID: "persona-asks", Ask: "Merge it today?"}}},
		"runs": {BotID: "runs", Name: "runs", Agent: "antigravity", AgentLabel: "Antigravity", Specialty: "Does runs", HomeSessionID: "runs-home",
			LastActiveMs: 180, Folder: "/home/example/.orca/bots/runs", Open: 1, State: proto.OrcaBotStateWorking, LastSaid: "Nothing new."},
		"new": {BotID: "new", Name: "new", Agent: "codex", Paused: true, Specialty: "Does new", LastActiveMs: 30},
	}
	for id, w := range want {
		if !reflect.DeepEqual(bots[id], w) {
			t.Errorf("%s:\n%+v\nwant\n%+v", id, bots[id], w)
		}
	}
	if slices.Sort(items); !slices.Equal(items, []string{"asks", "new", "runs"}) {
		t.Errorf("the first read counts every bot's items: %v", items)
	}

	if bots, items = f.read(t, &r, nil); !slices.Equal(items, []string{"asks"}) || bots["runs"].Open != 1 || bots["asks"].SessionID != "" {
		t.Errorf("a read with nothing new asked for the items of %v: %+v", items, bots)
	}

	// The run stops on a permission prompt, having closed the bot's item: its items are counted again.
	f.chats["folder:ws-runs"][1] = rosterRow("runs-nightly", "antigravity", "blocked", 310, 300, "")
	f.items["runs"] = map[string]any{"counts": map[string]any{"done": 2}, "items": []any{}}
	f.tree()
	if bots, items = f.read(t, &r, nil); !slices.Contains(items, "runs") || bots["runs"].Open != 0 || bots["runs"].State != proto.OrcaBotStateBlocked {
		t.Errorf("after the run stopped: items of %v, %+v", items, bots["runs"])
	}

	// The question is answered: nothing waits, and what was asked is gone.
	f.needs = map[string]any{}
	f.items["asks"] = map[string]any{"counts": map[string]any{"planned": 2, "done": 6}, "items": []any{}}
	if bots, items = f.read(t, &r, nil); !slices.Equal(items, []string{"asks"}) || bots["asks"].NeedsYou != 0 || bots["asks"].Ask != "" || bots["asks"].Open != 2 {
		t.Errorf("after the answer: items of %v, %+v", items, bots["asks"])
	}
	if _, items = f.read(t, &r, nil); len(items) != 0 {
		t.Errorf("nothing waits and nothing moved, yet the items of %v were read", items)
	}

	// Orca answers but not for its workspaces: a failure, so what the manager knows of the bots stands.
	f.Handle("worktree.ps", func(orcarttest.Params) any { return orcarttest.Fail{Code: "runtime_busy"} })
	if roster, err := r.Read(t.Context(), &orcart.Client{MetaPath: f.MetaPath}, nil, nil); err == nil {
		t.Errorf("a roster without the workspaces: %+v", roster)
	}
	if bad := f.Invalid(); len(bad) > 0 {
		t.Errorf("Orca's schema refused %v", bad)
	}
}

// A reply that only says there is nothing to say leaves a chat's row without words in Orca (older ones show the marker),
// and so does a turn that has only begun. The bot's last words are then the ones before it in the chat, read once for
// each change of the chat and kept while it cannot be read.
func TestBotRosterWordsBehindASilentReply(t *testing.T) {
	f := newRosterFake(t)
	message := func(sequence int, role, text string) any {
		return orcarttest.Params{"itemId": role + strconv.Itoa(sequence), "sequence": sequence, "revision": 1, "observedAt": sequence,
			"body": orcarttest.Params{"kind": "message", "role": role, "blocks": []any{orcarttest.Params{"type": "text", "text": text}}}}
	}
	green := []any{message(1, "assistant", "Looking."), message(2, "assistant", "The build is\n**green**."), message(3, "user", "Anything new?"),
		message(4, "reasoning", "Nothing since."), message(5, "assistant", " NO_REPLY\n")}
	busy := false
	journal := green
	f.Handle("agentSession.history", func(p orcarttest.Params) any {
		if busy || p["sessionId"] != "asks-home" {
			return orcarttest.Fail{Code: "runtime_busy"}
		}
		return orcarttest.Params{"ok": true, "page": orcarttest.Params{"sessionId": "asks-home", "epoch": "e", "items": journal, "window": orcarttest.Params{}}}
	})
	var r BotRoster
	step := func(name string, updated int, words, want string, reads int) {
		t.Helper()
		f.chats["folder:ws-asks"][0] = rosterRow("asks-home", "claude", "done", updated, updated, words)
		f.tree()
		bots, _ := f.read(t, &r, nil)
		if got := f.Count("agentSession.history"); bots["asks"].LastSaid != want || got != reads {
			t.Errorf("%s: %q after %d reads of the chat, want %q after %d", name, bots["asks"].LastSaid, got, want, reads)
		}
	}
	const words = "The build is\n**green**."
	step("a row with words", 100, "Hello.", "Hello.", 0)
	step("a silent reply", 101, "", words, 1)
	step("nothing since", 101, "", words, 0)
	step("another silent reply, as an older Orca has it", 102, "NO_REPLY", words, 1)
	busy = true
	step("the chat cannot be read", 103, "", words, 1)
	busy, journal = false, []any{message(9, "assistant", "NO_REPLY")}
	step("so many silent replies that the newest page has no words", 103, "", words, 1)
	step("words again", 104, "Done.", "Done.", 0)

	slices.Reverse(green)
	journal = green
	r = BotRoster{}
	step("a page that runs from the newest item", 105, "", words, 1)
	if bad := f.Invalid(); len(bad) > 0 {
		t.Errorf("Orca's schema refused %v", bad)
	}
}

// Without counts of what waits (Orca could not read them just then) the items themselves are counted.
func TestBotRosterCountsWhatWaitsItself(t *testing.T) {
	f := newRosterFake(t)
	f.needs = nil
	var r BotRoster
	bots, items := f.read(t, &r, nil)
	if len(items) != 3 || bots["asks"].NeedsYou != 1 || bots["asks"].Ask != "Merge it today?" || bots["runs"].NeedsYou != 0 {
		t.Fatalf("items of %v, %+v", items, bots)
	}
}

// A question whose answer the bot has waits on the owner no more, although Orca goes on listing and counting it. The bot's
// other questions do, and so does one that was handed back; one put off waits neither way.
func TestBotRosterLeavesOutAnsweredQuestions(t *testing.T) {
	f := newRosterFake(t)
	notes := map[string]any{"uid": "notes", "status": "needs_you", "question": map[string]any{"eventId": "e7", "gist": "Publish the notes?", "text": "Publish the notes?"}}
	f.items["asks"]["items"] = append([]any{notes}, f.items["asks"]["items"].([]any)...) // then "later", put off, and "fix"
	items, needs := f.items, map[string]any{"asks": 2}
	var r BotRoster
	for _, step := range []struct {
		name, answered    string // answered: the keys of the questions whose answer the bot has
		uncounted, unread bool   // Orca does not say how many wait; the items cannot be read
		needs             int
		ask               string
	}{
		{"all handed back", "", false, false, 2, "Publish the notes?"},
		{"the newest is answered", "notes/e7", false, false, 1, "Merge it today?"},
		{"the newest is answered, and Orca counts nothing", "notes/e7", true, false, 1, "Merge it today?"},
		{"the newest is answered, and the items cannot be read", "notes/e7", false, true, 1, ""},
		{"the one put off is answered", "later/e9", false, false, 2, "Publish the notes?"},
		{"all are answered", "notes/e7 fix/e4", false, false, 0, ""},
		{"all are answered, and the items cannot be read", "notes/e7 fix/e4", false, true, 0, ""},
	} {
		f.items, f.needs, f.kept = items, needs, []orcawire.BotQuestion{{Key: "watch/e1", Bot: "runs", Done: true, Reached: true}}
		for _, key := range []string{"notes/e7", "later/e9", "fix/e4"} {
			f.kept = append(f.kept, orcawire.BotQuestion{Key: key, Bot: "asks", Done: true, Reached: strings.Contains(step.answered, key)})
		}
		if step.uncounted {
			f.needs = nil
		}
		if step.unread {
			f.items = nil
		}
		if bots, _ := f.read(t, &r, nil); bots["asks"].NeedsYou != step.needs || bots["asks"].Ask != step.ask || bots["asks"].Open != 3 {
			t.Errorf("%s: %+v", step.name, bots["asks"])
		}
	}
}

// changedLocal counts how often the bridge has the manager read the bots again.
type changedLocal struct {
	startLocal
	told *int
}

func (l changedLocal) BotsChanged(ofBots map[string]proto.BotRef) {
	if ofBots == nil {
		*l.told++
	}
}

// The manager is told when a row would say something else: another state, another Home Chat session, other words once the
// bot rests, another chat of its opened or closed. Not for a refresh with nothing new, nor for every line a bot at work writes. A bot that comes to rest has
// its items read at once, since it may have left its owner a question.
func TestBridgeTellsOfChangedBots(t *testing.T) {
	told := 0
	b := NewBridge(nil, nil, changedLocal{told: &told}, t.Logf)
	chat := func(state, said string, since int64) []orcaChat {
		return []orcaChat{{orca: "home", agent: "claude", tree: orcart.Worktree{WorktreeID: "folder:w", Path: "/home/example/.orca/bots/mybot"},
			row: &orcart.AgentRow{AgentType: "claude", State: state, LastAssistantMessage: said, StateStartedAt: since}}}
	}
	sessions := map[string]string{"persona-1": "home"}
	step := func(name string, chats []orcaChat, sessions map[string]string, want int) {
		t.Helper()
		before := told
		b.tellBots(chats, sessions)
		if told-before != want {
			t.Errorf("%s: told %d times, want %d", name, told-before, want)
		}
	}
	step("before the bots were read", chat("done", "Hello.", 1), sessions, 0)
	b.bots.setMeta(&botChatMeta{names: map[string]string{"home": "mybot"}, homes: map[string]bool{"home": true}}, 0)
	step("first look", chat("done", "Hello.", 1), sessions, 1)
	step("nothing new", chat("done", "Hello.", 1), sessions, 0)
	step("it starts to work", chat("working", "Hello.", 2), sessions, 1)
	step("it writes", chat("working", "Looking", 2), sessions, 0)
	step("it writes on", chat("working", "Looking into it.", 2), sessions, 0)
	b.bots.at = time.Now()
	step("it is done", chat("done", "All good.", 3), sessions, 1)
	if !b.bots.at.IsZero() {
		t.Error("its items wait for the next poll")
	}
	step("a turn between two looks", chat("done", "Still good.", 4), sessions, 1)
	step("it is listed under another session", chat("done", "Still good.", 4), map[string]string{"persona-2": "home"}, 1)
	b.bots.at = time.Now()
	aside := append(chat("done", "Still good.", 4), chat("done", "", 1)...)
	aside[1].orca, aside[1].tree.BotHome = "side", true
	step("another chat of its is opened", aside, map[string]string{"persona-2": "home", "persona-3": "side"}, 1)
	if !b.bots.at.IsZero() {
		t.Error("whether it stands apart waits for the next poll")
	}
	step("still open", aside, map[string]string{"persona-2": "home", "persona-3": "side"}, 0)
	step("and closed", chat("done", "Still good.", 4), map[string]string{"persona-2": "home", "persona-3": "side"}, 1)
	step("Orca is gone", nil, nil, 1)

	bots := []proto.OrcaBot{{BotID: "bot-1", Name: "mybot"}}
	items := func(name string, waiting map[string]bool, want int) {
		t.Helper()
		before := told
		b.tellItems(bots, waiting)
		if told-before != want {
			t.Errorf("%s: told %d times, want %d", name, told-before, want)
		}
	}
	items("the bots' first read", nil, 1)
	items("the same again", nil, 0)
	items("a question", map[string]bool{"item-1/e4": true}, 1)
	items("still waiting", map[string]bool{"item-1/e4": true}, 0)
	items("another question of the item", map[string]bool{"item-1/e7": true}, 1)
	bots[0].Paused = true
	items("paused", map[string]bool{"item-1/e7": true}, 1)
}

// Reading the bots tells of an item that waits, with a question or without one.
func TestReadBotsTellsOfWaitingItems(t *testing.T) {
	o := orcaisotest.NewBots(t)
	told := 0
	b := NewBridge(&orcart.Client{MetaPath: o.Fake.MetaPath}, nil, changedLocal{told: &told}, t.Logf)
	step := func(name string, want int) {
		t.Helper()
		before := told
		b.readBots(t.Context(), nil, nil, nil) // no chat is listed: nothing goes on the phone
		if told-before != want {
			t.Errorf("%s: told %d times, want %d", name, told-before, want)
		}
	}
	step("the first read", 1)
	step("the same item", 0)
	o.Set(func(o *orcaisotest.Bots) { o.Question = "" })
	step("it waits without a question", 1)
	o.Set(func(o *orcaisotest.Bots) { o.Status = "working" })
	step("it no longer waits", 1)
	step("nothing new", 0)
}

// Every session status maps cleanly to OrcaBotState in one place; unknown statuses map to nothing known.
func TestBotStateOfStatus(t *testing.T) {
	for _, tc := range []struct {
		status string
		want   proto.OrcaBotState
	}{
		{proto.StatusIdle, proto.OrcaBotStateIdle},
		{proto.StatusWorking, proto.OrcaBotStateWorking},
		{proto.StatusBlocked, proto.OrcaBotStateBlocked},
		{proto.StatusDone, proto.OrcaBotStateIdle},
		{proto.StatusOffline, proto.OrcaBotStateIdle},
		{proto.StatusInterrupted, proto.OrcaBotStateIdle},
		{proto.StatusUnknown, proto.OrcaBotStateUnknown},
		{"", proto.OrcaBotStateUnknown},
		{"future", proto.OrcaBotStateUnknown},
	} {
		got := botStateOfStatus(tc.status)
		if got != tc.want || !got.Valid() {
			t.Errorf("botStateOfStatus(%q) = %q (valid=%v), want %q", tc.status, got, got.Valid(), tc.want)
		}
	}
}

// Of what waits the roster says which chat it was raised in, as far as this computer knows it: its session when a list has it,
// and its folder while it is open (#50712). Its card may be in the bot's Home Chat instead, whose title that is not.
func TestBotRosterSaysWhereAQuestionIsFrom(t *testing.T) {
	f := newRosterFake(t)
	f.needs = map[string]any{"asks": 3}
	item := func(id, chat string) map[string]any {
		return map[string]any{"uid": id, "status": "needs_you", "chat": map[string]any{"id": chat, "title": "About " + id},
			"question": map[string]any{"eventId": "e1", "gist": "Now?", "text": "Now?", "decisions": []any{}}}
	}
	f.items["asks"] = map[string]any{"counts": map[string]any{"needs_you": 3}, "items": []any{item("home", "asks-home"), item("elsewhere", "runs-home"), item("closed", "gone")}}
	var r BotRoster
	bots, _ := f.read(t, &r, map[string]string{"asks-home": "persona-asks"})
	got := map[proto.OrcaRef]proto.OrcaBotWaiting{}
	for _, w := range bots["asks"].Waiting {
		got[w.ID] = proto.OrcaBotWaiting{ChatTitle: w.ChatTitle, SessionID: w.SessionID, RaisedIn: w.RaisedIn, RaisedFolder: w.RaisedFolder}
	}
	want := map[proto.OrcaRef]proto.OrcaBotWaiting{
		"home/e1":      {ChatTitle: "About home", SessionID: "persona-asks", RaisedIn: "persona-asks", RaisedFolder: "/home/example/.orca/bots/asks"},
		"elsewhere/e1": {ChatTitle: "About elsewhere", SessionID: "persona-asks", RaisedFolder: "/home/example/.orca/bots/runs"},
		"closed/e1":    {ChatTitle: "About closed", SessionID: "persona-asks"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("what waits is from\n%+v\nwant\n%+v", got, want)
	}
}
