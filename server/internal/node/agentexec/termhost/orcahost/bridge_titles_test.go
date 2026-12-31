package orcahost_test

import (
	"context"
	"encoding/json"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type bookBridgeLocal struct {
	book *orca.Book
	told atomic.Int32 // how often the manager was to read the bots again
}

func (l *bookBridgeLocal) NoteChat(e orcawire.BookEntry, now time.Time) orcawire.BookEntry {
	return l.book.Note(e, now)
}

func (l *bookBridgeLocal) NameChat(orcaID, name string) { l.book.Name(orcaID, name) }

func (l *bookBridgeLocal) AppendClosed(rows []*orcawire.SessionRow, open map[string]bool, orcaOf map[string]string, closed map[string]bool, now time.Time) []*orcawire.SessionRow {
	for _, e := range l.book.Closed(open, orcaOf, now) {
		rows = append(rows, orca.ClosedRow(e))
		orcaOf[e.Persona] = e.Orca
		closed[e.Persona] = true
	}
	l.book.Flush(now, false)
	return rows
}

func (l *bookBridgeLocal) ChatAgent(orcaID string) string {
	e, _ := l.book.Entry(orcaID)
	return e.Agent
}

func (l *bookBridgeLocal) BotQuestions() []orcawire.BotQuestion { return l.book.BotQuestions() }
func (l *bookBridgeLocal) KeepBotQuestions(kept []orcawire.BotQuestion) {
	l.book.KeepBotQuestions(kept)
}

func (l *bookBridgeLocal) Flush()                             { l.book.Flush(time.Now(), true) }
func (l *bookBridgeLocal) ForgetChat(orcaID string)           { l.book.Forget(orcaID) }
func (l *bookBridgeLocal) PublishChats(map[string]string)     {}
func (l *bookBridgeLocal) PublishBotHomes(*orcahost.BotHomes) {}
func (l *bookBridgeLocal) BotsChanged(ofBots map[string]proto.BotRef) {
	l.book.OfBots(ofBots, func() { l.told.Add(1) })
}
func (l *bookBridgeLocal) Preview(s string) string                { return s }
func (l *bookBridgeLocal) Images([]proto.Image) ([]string, error) { return nil, nil }
func (l *bookBridgeLocal) Pictures(paths []string) (out []proto.Image) {
	for _, p := range paths {
		out = append(out, proto.Image{Mime: "image/png", Data: p})
	}
	return out
}
func (l *bookBridgeLocal) ToolSummary(string, json.RawMessage) string {
	return ""
}
func (l *bookBridgeLocal) ReadonlyStartUnsupported() error { return nil }
func (l *bookBridgeLocal) PicturePreview(img *proto.Image, _ int) (*proto.Image, error) {
	return img, nil
}
func (l *bookBridgeLocal) RealPath(p string) string { return p }
func (l *bookBridgeLocal) LauncherModelLimit() int  { return 200 }
func (l *bookBridgeLocal) Watched(string) bool      { return false }
func (l *bookBridgeLocal) StartPrefix() string      { return orca.StartPrefix }
func (l *bookBridgeLocal) StartID(id string) string { return id }

func waitUntil(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if cond() {
			return
		}
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", desc)
		case <-ticker.C:
		}
	}
}

func TestOrcaBotChatTitlesDoNotCollide(t *testing.T) {
	const (
		sideID   = "orca_side_s1"
		sideUUID = "11111111-2222-4333-8444-555555555555"
		tabID    = "orca_tab_t1"
		tabUUID  = "22222222-3333-4444-8555-666666666666"
		botName  = "mybot"
		folder   = "/home/example/.orca/bots/mybot"
	)
	o := orcaisotest.NewBots(t)
	o.Fake.SetStatus(map[string]any{"capabilities": orcaisotest.ControlsCaps})

	var (
		mu              sync.Mutex
		sideCustomTitle string
		homeID          = orcaisotest.BotHome
		homeClosed      bool
		rows            = map[string]*orcawire.SessionRow{}
		botChatCalls    atomic.Int64
	)
	providers := map[string]string{
		orcaisotest.BotHome:    orcaisotest.BotHomeUUID,
		orcaisotest.BotRun:     orcaisotest.BotRunUUID,
		orcaisotest.BotNewHome: orcaisotest.BotNewHomeUUID,
		sideID:                 sideUUID,
		tabID:                  tabUUID,
	}
	updateTrees := func() {
		mu.Lock()
		closed := homeClosed
		mu.Unlock()
		agents := []any{}
		if !closed {
			agents = append(agents, orcarttest.Params{
				"paneKey":          "structured-agent-session-" + orcaisotest.BotHome + ":aa",
				"agentType":        "claude",
				"state":            "done",
				"conversationName": botName,
				"updatedAt":        1795756239063,
			})
		}
		agents = append(agents,
			orcarttest.Params{
				"paneKey":          "structured-agent-session-" + sideID + ":ss",
				"agentType":        "claude",
				"state":            "done",
				"conversationName": botName,
				"updatedAt":        1795756239000,
			},
			orcarttest.Params{
				"paneKey":          "structured-agent-session-" + orcaisotest.BotRun + ":bb",
				"agentType":        "claude",
				"state":            "done",
				"conversationName": "Look around",
				"updatedAt":        1795751550629,
			},
			orcarttest.Params{
				"paneKey":          "structured-agent-session-" + orcaisotest.BotNewHome + ":cc",
				"agentType":        "claude",
				"state":            "done",
				"conversationName": botName,
				"updatedAt":        1795751550000,
			},
		)
		o.Fake.SetWorktrees(orcarttest.Params{
			"worktreeId": orcaisotest.BotWorktree,
			"path":       folder,
			"branch":     "",
			"hostId":     "local",
			"agents":     agents,
		})
	}
	updateTrees()

	o.Fake.Handle("agentSession.history", func(p orcarttest.Params) any {
		session, _ := p["sessionId"].(string)
		provider, ok := providers[session]
		if !ok {
			return orcarttest.Fail{Code: "agent_session_identity_required"}
		}
		return map[string]any{
			"ok": true,
			"page": map[string]any{
				"sessionId": session,
				"epoch":     "epoch-1",
				"fence":     7,
				"working":   false,
				"items":     []any{},
				"hasOlder":  false,
				"hasNewer":  false,
				"window":    map[string]any{},
			},
			"providerSession": map[string]any{"key": "session_id", "id": provider},
		}
	})
	o.Fake.Handle("bots.roster", func(orcarttest.Params) any {
		return map[string]any{"bots": []any{
			map[string]any{"id": orcaisotest.BotID, "name": botName, "agent": "claude", "paused": false, "linked": []any{}},
		}}
	})
	o.Fake.Handle("bots.chats", func(orcarttest.Params) any {
		botChatCalls.Add(1)
		mu.Lock()
		curHome := homeID
		mu.Unlock()
		chats := []any{
			map[string]any{"id": curHome, "title": "Home", "lastActivityAt": 1795756238978, "home": true, "closed": false},
			map[string]any{"id": sideID, "title": "Fix login bug", "lastActivityAt": 1795756238000, "home": false, "closed": false},
		}
		if curHome != orcaisotest.BotHome {
			chats = append(chats, map[string]any{"id": orcaisotest.BotHome, "title": "Home", "lastActivityAt": 1795756000000, "home": true, "closed": true})
		}
		return map[string]any{"bot": botName, "chats": chats}
	})
	o.Fake.Handle("session.tabs.listAll", func(orcarttest.Params) any {
		mu.Lock()
		curHome := homeID
		curCustom := sideCustomTitle
		mu.Unlock()
		sideTab := map[string]any{"type": "agent-session", "sessionId": sideID, "agent": "claude", "title": "Fix login bug"}
		if curCustom != "" {
			sideTab["customTitle"] = curCustom
		}
		return map[string]any{"snapshots": []any{
			map[string]any{"worktree": orcaisotest.BotWorktree, "tabs": []any{
				map[string]any{"type": "agent-session", "sessionId": curHome, "agent": "claude", "title": "Home"},
				sideTab,
				map[string]any{"type": "agent-session", "sessionId": tabID, "agent": "claude", "title": "Refactor parser"},
			}},
		}}
	})
	o.Fake.Handle("agentSession.rename", func(p orcarttest.Params) any {
		if p["sessionId"] == sideID {
			if name, ok := p["name"].(string); ok {
				mu.Lock()
				sideCustomTitle = name
				mu.Unlock()
			}
		}
		return map[string]any{"name": p["name"], "applied": true}
	})

	bridgeConn, hostConn := net.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	hostPeer := rpc.New("n", hostConn)
	hostPeer.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	}
	hostPeer.OnEvent = func(event string, params json.RawMessage) {
		if event != "runtime.sessions" {
			return
		}
		var push struct {
			Sessions []*orcawire.SessionRow `json:"sessions"`
		}
		if json.Unmarshal(params, &push) != nil {
			return
		}
		next := make(map[string]*orcawire.SessionRow, len(push.Sessions))
		for _, r := range push.Sessions {
			next[string(r.SessionID)] = r
		}
		mu.Lock()
		rows = next
		mu.Unlock()
	}

	hostDone := make(chan error, 1)
	go func() { hostDone <- hostPeer.Serve(ctx, hostConn) }()

	bridge := orcahost.NewBridge(&orcart.Client{MetaPath: o.Fake.MetaPath}, bridgeConn, &bookBridgeLocal{book: orca.OpenBook("")}, t.Logf)
	bridgeDone := make(chan error, 1)
	go func() {
		bridgeDone <- bridge.Run(ctx, "test", "inst", 30*time.Millisecond, 30*time.Millisecond, 50*time.Millisecond)
	}()

	t.Cleanup(func() {
		cancel()
		_ = bridgeConn.Close()
		_ = hostConn.Close()
		<-bridgeDone
		<-hostDone
	})

	snapshot := func() map[string]*orcawire.SessionRow {
		mu.Lock()
		defer mu.Unlock()
		return rows
	}

	waitUntil(t, "distinct bot chat titles", func() bool {
		r := snapshot()
		home, ok1 := r[orcaisotest.BotHomeUUID]
		side, ok2 := r[sideUUID]
		run, ok3 := r[orcaisotest.BotRunUUID]
		tab, ok4 := r[tabUUID]
		return ok1 && ok2 && ok3 && ok4 &&
			home.Title == botName &&
			side.Title == "Fix login bug" &&
			run.Title == "Look around" &&
			tab.Title == "Refactor parser"
	})

	var okReply map[string]any
	if err := hostPeer.Call(ctx, "session.rename", map[string]any{"session_id": sideUUID, "title": "Renamed task"}, &okReply); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "renamed side chat", func() bool {
		r, ok := snapshot()[sideUUID]
		return ok && r.Title == "Renamed task"
	})

	postRenameTrees := o.Fake.Count("worktree.ps")
	postRenameBotChats := botChatCalls.Load()
	waitUntil(t, "post-rename worktree.ps and bots.chats refreshes", func() bool {
		return o.Fake.Count("worktree.ps") >= postRenameTrees+3 &&
			botChatCalls.Load() >= postRenameBotChats+2
	})
	if r := snapshot()[sideUUID]; r == nil || r.Title != "Renamed task" {
		got := ""
		if r != nil {
			got = r.Title
		}
		t.Fatalf("side chat title reverted to %q after refresh", got)
	}

	mu.Lock()
	homeID = orcaisotest.BotNewHome
	homeClosed = true
	mu.Unlock()
	updateTrees()
	waitUntil(t, "reset home chat keeps titles", func() bool {
		r := snapshot()
		oldHome, ok1 := r[orcaisotest.BotHomeUUID]
		newHome, ok2 := r[orcaisotest.BotNewHomeUUID]
		return ok1 && ok2 && oldHome.Status == proto.StatusOffline && oldHome.Title == "Home" && newHome.Title == botName &&
			oldHome.Bot != nil && *oldHome.Bot == (orcawire.BotRef{ID: orcaisotest.BotID, Name: botName, Home: false}) &&
			newHome.Bot != nil && *newHome.Bot == (orcawire.BotRef{ID: orcaisotest.BotID, Name: botName, Home: true})
	})
}

// Bot session rows carry bot {id, name, home} across Home Chat resets, bot renames, and Orca stopping, while
// non-bot sessions carry no bot field (#42034).
func TestOrcaBotChatMarksFollowResetRenameAndStop(t *testing.T) {
	const (
		plainID   = "orca_plain_1"
		plainUUID = "33333333-4444-4555-8666-777777777777"
		sideID    = "orca_side_m1"
		sideUUID  = "44444444-5555-4666-8777-888888888888"
		folder    = "/home/example/.orca/bots/helper"
	)
	o := orcaisotest.NewBots(t)
	o.Fake.SetStatus(map[string]any{"capabilities": orcaisotest.ControlsCaps})

	var (
		mu      sync.Mutex
		botName = "Helper"
		homeID  = orcaisotest.BotHome
		oldGone = false
		rows    = map[string]*orcawire.SessionRow{}
	)
	providers := map[string]string{
		orcaisotest.BotHome:    orcaisotest.BotHomeUUID,
		orcaisotest.BotNewHome: orcaisotest.BotNewHomeUUID,
		sideID:                 sideUUID,
		plainID:                plainUUID,
	}
	updateTrees := func() {
		mu.Lock()
		name, curHome, closed := botName, homeID, oldGone
		mu.Unlock()
		botAgents := []any{
			orcarttest.Params{
				"paneKey":          "structured-agent-session-" + sideID + ":ss",
				"agentType":        "claude",
				"state":            "done",
				"conversationName": "Triage notes",
				"updatedAt":        1795756239000,
			},
		}
		if !closed {
			botAgents = append(botAgents, orcarttest.Params{
				"paneKey":          "structured-agent-session-" + orcaisotest.BotHome + ":aa",
				"agentType":        "claude",
				"state":            "done",
				"conversationName": "Home",
				"updatedAt":        1795756239063,
			})
		}
		if curHome == orcaisotest.BotNewHome {
			botAgents = append(botAgents, orcarttest.Params{
				"paneKey":          "structured-agent-session-" + orcaisotest.BotNewHome + ":cc",
				"agentType":        "claude",
				"state":            "done",
				"conversationName": "Home",
				"updatedAt":        1795756240000,
			})
		}
		o.Fake.SetWorktrees(
			orcarttest.Params{
				"worktreeId":    orcaisotest.BotWorktree,
				"path":          folder,
				"branch":        "",
				"displayName":   name,
				"workspaceKind": "folder-workspace",
				"bot":           name,
				"botHome":       true,
				"hostId":        "local",
				"agents":        botAgents,
			},
			orcarttest.Params{
				"worktreeId": "repo::/w/app",
				"path":       "/w/app",
				"branch":     "refs/heads/main",
				"hostId":     "local",
				"agents": []any{
					orcarttest.Params{
						"paneKey":          "structured-agent-session-" + plainID + ":pp",
						"agentType":        "claude",
						"state":            "done",
						"conversationName": "Refactor parser",
						"updatedAt":        1795756238000,
					},
				},
			},
		)
	}
	updateTrees()

	o.Fake.Handle("agentSession.history", func(p orcarttest.Params) any {
		session, _ := p["sessionId"].(string)
		provider, ok := providers[session]
		if !ok {
			return orcarttest.Fail{Code: "agent_session_identity_required"}
		}
		return map[string]any{
			"ok": true,
			"page": map[string]any{
				"sessionId": session, "epoch": "epoch-1", "fence": 1, "working": false,
				"items": []any{}, "hasOlder": false, "hasNewer": false, "window": map[string]any{},
			},
			"providerSession": map[string]any{"key": "session_id", "id": provider},
		}
	})
	o.Fake.Handle("bots.roster", func(orcarttest.Params) any {
		mu.Lock()
		name := botName
		mu.Unlock()
		return map[string]any{"bots": []any{
			map[string]any{"id": orcaisotest.BotID, "name": name, "agent": "claude", "paused": false, "linked": []any{}},
		}}
	})
	o.Fake.Handle("bots.chats", func(orcarttest.Params) any {
		mu.Lock()
		name, curHome := botName, homeID
		mu.Unlock()
		chats := []any{
			map[string]any{"id": curHome, "title": "Home", "lastActivityAt": 1795756240000, "home": true, "closed": false},
			map[string]any{"id": sideID, "title": "Triage notes", "lastActivityAt": 1795756239000, "home": false, "closed": false},
		}
		return map[string]any{"bot": name, "chats": chats}
	})

	bridgeConn, hostConn := net.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	hostPeer := rpc.New("n", hostConn)
	hostPeer.OnRequest = func(context.Context, string, json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil }
	hostPeer.OnEvent = func(event string, params json.RawMessage) {
		if event != "runtime.sessions" {
			return
		}
		var push struct {
			Sessions []*orcawire.SessionRow `json:"sessions"`
		}
		if json.Unmarshal(params, &push) != nil {
			return
		}
		next := make(map[string]*orcawire.SessionRow, len(push.Sessions))
		for _, r := range push.Sessions {
			next[string(r.SessionID)] = r
		}
		mu.Lock()
		rows = next
		mu.Unlock()
	}
	hostDone, bridgeDone := make(chan error, 1), make(chan error, 1)
	go func() { hostDone <- hostPeer.Serve(ctx, hostConn) }()
	bridge := orcahost.NewBridge(&orcart.Client{MetaPath: o.Fake.MetaPath}, bridgeConn, &bookBridgeLocal{book: orca.OpenBook("")}, t.Logf)
	go func() {
		bridgeDone <- bridge.Run(ctx, "test", "inst", 30*time.Millisecond, 30*time.Millisecond, 50*time.Millisecond)
	}()
	t.Cleanup(func() {
		cancel()
		_ = bridgeConn.Close()
		_ = hostConn.Close()
		<-bridgeDone
		<-hostDone
	})

	snapshot := func() map[string]*orcawire.SessionRow {
		mu.Lock()
		defer mu.Unlock()
		return rows
	}

	// 1. Initial marks: Home Chat home=true, side chat home=false, plain chat nil.
	waitUntil(t, "initial bot marks", func() bool {
		r := snapshot()
		h, s, p := r[orcaisotest.BotHomeUUID], r[sideUUID], r[plainUUID]
		return h != nil && s != nil && p != nil &&
			h.Bot != nil && *h.Bot == (orcawire.BotRef{ID: orcaisotest.BotID, Name: "Helper", Home: true}) &&
			s.Bot != nil && *s.Bot == (orcawire.BotRef{ID: orcaisotest.BotID, Name: "Helper", Home: false}) &&
			p.Bot == nil
	})

	// 2. Bot is renamed: bot.name updates while bot.id stays the same.
	mu.Lock()
	botName = "Reviewer"
	mu.Unlock()
	updateTrees()
	waitUntil(t, "renamed bot marks", func() bool {
		r := snapshot()
		h, s := r[orcaisotest.BotHomeUUID], r[sideUUID]
		return h != nil && s != nil &&
			h.Bot != nil && *h.Bot == (orcawire.BotRef{ID: orcaisotest.BotID, Name: "Reviewer", Home: true}) &&
			s.Bot != nil && *s.Bot == (orcawire.BotRef{ID: orcaisotest.BotID, Name: "Reviewer", Home: false})
	})

	// 3. Bot gets a new Home Chat: home follows the new Home Chat and clears on the old one.
	mu.Lock()
	homeID = orcaisotest.BotNewHome
	oldGone = true
	mu.Unlock()
	updateTrees()
	waitUntil(t, "home mark follows new Home Chat", func() bool {
		r := snapshot()
		oldH, newH := r[orcaisotest.BotHomeUUID], r[orcaisotest.BotNewHomeUUID]
		return oldH != nil && newH != nil &&
			oldH.Status == proto.StatusOffline &&
			oldH.Bot != nil && *oldH.Bot == (orcawire.BotRef{ID: orcaisotest.BotID, Name: "Reviewer", Home: false}) &&
			newH.Bot != nil && *newH.Bot == (orcawire.BotRef{ID: orcaisotest.BotID, Name: "Reviewer", Home: true})
	})

	// 4. Orca stops: the last marks stand on the book's closed rows and non-bot stays unmarked.
	o.Fake.Stop()
	waitUntil(t, "last marks stand while Orca is away", func() bool {
		r := snapshot()
		oldH, newH, s, p := r[orcaisotest.BotHomeUUID], r[orcaisotest.BotNewHomeUUID], r[sideUUID], r[plainUUID]
		return oldH != nil && newH != nil && s != nil && p != nil &&
			newH.Status == proto.StatusOffline && s.Status == proto.StatusOffline &&
			newH.Bot != nil && *newH.Bot == (orcawire.BotRef{ID: orcaisotest.BotID, Name: "Reviewer", Home: true}) &&
			oldH.Bot != nil && *oldH.Bot == (orcawire.BotRef{ID: orcaisotest.BotID, Name: "Reviewer", Home: false}) &&
			s.Bot != nil && *s.Bot == (orcawire.BotRef{ID: orcaisotest.BotID, Name: "Reviewer", Home: false}) &&
			p.Bot == nil
	})
}
