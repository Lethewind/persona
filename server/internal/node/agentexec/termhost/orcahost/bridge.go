package orcahost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

// sessionsPush is the runtime.sessions notification envelope.
type sessionsPush struct {
	Sessions            []*orcawire.SessionRow `json:"sessions"`
	UnlistedTranscripts []string               `json:"unlisted_transcripts"`
}

// chatErrorData is the structured data of a bridge refusal (rpc.Error.Data): the delivery state, the hub reason and
// optional detail/program words. It is internal to the bridge; the cross-seam RefusalData lives in orcawire.
type chatErrorData struct {
	Delivered string `json:"delivered,omitempty"`
	Detail    string `json:"detail,omitempty"`
	Program   string `json:"program,omitempty"`
	Reason    string `json:"reason"`
}

// runtimeHelloCaps is the caps object of runtime.hello.
type runtimeHelloCaps struct {
	CheckIdle    bool `json:"check_idle"`
	Send         bool `json:"send"`
	Steer        bool `json:"steer"`
	Interrupt    bool `json:"interrupt"`
	QueueEdit    bool `json:"queue_edit"`
	QueueSendNow bool `json:"queue_send_now"`
	Close        bool `json:"close"`
	Modes        bool `json:"modes"`
	Model        bool `json:"model"`
	Rename       bool `json:"rename"`
	Rewind       bool `json:"rewind"`
	Seen         bool `json:"seen"`
	Start        bool `json:"start"`
}

// runtimeHello is the runtime.hello call's params.
type runtimeHello struct {
	Runtime  string           `json:"runtime"`
	Name     string           `json:"name"`
	Agent    string           `json:"agent"`
	Version  string           `json:"version"`
	Instance string           `json:"instance"`
	Caps     runtimeHelloCaps `json:"caps"`
}

// interactionParams is the interaction.create call's params.
type interactionParams struct {
	Interaction *proto.Interaction `json:"interaction"`
}

// interactionCancelParams is the interaction.cancel notification's params.
type interactionCancelParams struct {
	ID string `json:"id"`
}

// okResult is the common {"ok":true} reply; queued says that a message sent only waits behind the running turn.
type okResult struct {
	OK     bool `json:"ok"`
	Queued bool `json:"queued,omitempty"`
}

// rewindReply is session.rewind's success answer.
type rewindReply struct {
	Prompt       string `json:"prompt"`
	Restore      string `json:"restore"`
	CodeRestored bool   `json:"code_restored"`
	InputCleared bool   `json:"input_cleared"`
}

type BridgeLocal interface {
	// NoteChat records an open chat in the book and answers its entry: the Persona session it has, or gets now.
	NoteChat(entry orcawire.BookEntry, now time.Time) orcawire.BookEntry
	// NameChat records the name somebody gave a chat in Persona.
	NameChat(orca, name string)
	AppendClosed([]*orcawire.SessionRow, map[string]bool, map[string]string, map[string]bool, time.Time) []*orcawire.SessionRow
	ChatAgent(string) string
	Flush()
	ForgetChat(string)
	BotQuestions() []orcawire.BotQuestion // as KeepBotQuestions had them last, before a restart too
	KeepBotQuestions([]orcawire.BotQuestion)
	PublishChats(map[string]string)
	PublishBotHomes(*BotHomes)
	// BotsChanged tells the manager that what BotRoster answers changed, or whose a chat is. With ofBots, the chats that Orca lists of its
	// bots, by its session ids, it does so only when the book had one of them, open or closed, as nobody's. It has it as the bot's then.
	BotsChanged(ofBots map[string]proto.BotRef)
	Watched(session string) bool // whether the hub watches the session
	Preview(string) string
	Images([]proto.Image) ([]string, error)
	Pictures(paths []string) []proto.Image
	ToolSummary(string, json.RawMessage) string
	ReadonlyStartUnsupported() error
	// PicturePreview is a picture drawn again with its long side at most size (session.image's previews).
	PicturePreview(img *proto.Image, size int) (*proto.Image, error)
	RealPath(string) string
	LauncherModelLimit() int
	StartPrefix() string
	StartID(string) string
}

var (
	// orcaHeadRetry: how long a session whose history could not be read waits before the next try.
	orcaHeadRetry = 10 * time.Second
	// orcaOptionsMaxAge: a session's options are read again at most this often, and only after it changed.
	orcaOptionsMaxAge = 10 * time.Second
	// orcaAskRetry: a card the node could not take (no hub) is offered again after this.
	orcaAskRetry = 5 * time.Second
)

// Bridge is one connection of the bridge.
type Bridge struct {
	c                  *orcart.Client
	conn               io.ReadWriteCloser
	peer               *rpc.Peer
	logf               func(format string, args ...any)
	local              BridgeLocal
	tabsPoll, botsPoll time.Duration
	now                func() time.Time // the clock of the bots' questions (bots.go), the queues (bridge_queue.go) and the open chats (bridge_follow.go); time.Now by default

	mu              sync.Mutex
	treesID         string
	trees           []orcart.Worktree
	orcaOf          map[string]string     // Persona session id → Orca's session id, of every chat listed (closed ones too)
	closed          map[string]bool       // Persona session ids of the chats listed closed (from the book)
	readTargets     map[string]readTarget // completed turns by Orca chat id, published alongside orcaOf
	readSnapshot    string                // worktree snapshot the published read targets came from
	activity        orcart.ActivityMarks  // owned by the poller
	activityHost    string
	readChanged     chan struct{}
	heads           map[string]*orcaHead  // by Orca session id
	rests           map[string]restEnd    // how the chats at rest ended (journal_end.go), by Orca session id; owned by the poller
	asks            map[string]*orcaAsk   // by chatPrompt.key
	async           map[string]asyncScan  // latest waiting Codex chats, owned by the poller
	sends           map[string]orcaSend   // client_msg_id → how it was first sent (a retry replays that operation)
	queues          map[string]*orcaQueue // by Orca session id (bridge_queue.go)
	queueGone       map[string]time.Time  // when a chat with a shown queue left open (guards stale edits across restart)
	wake            chan struct{}         // asks for a refresh now
	pushed          string                // the rows last pushed
	tabs            []orcart.Worktree     // the chats among the tabs last read (orcaTabsPoll), by worktree
	tabTitles       map[string]string
	tabCustomTitles map[string]string
	tabsAt          time.Time // when they were read; zero: read them next refresh
	tabsGen         uint64
	noTabs          bool           // the host has no session.tabs.listAll (an older Orca)
	st              *orcart.Status // the runtime's status.get last read (bridge_controls.go status), and when
	stAt            time.Time
	// Starting chats (bridge_start.go): the agents Orca found installed and runs as chats and when, the launchers
	// last pushed, the chats Persona started that Orca does not list yet (by Orca session id), and whether the rows go
	// to the node again on the next refresh even if unchanged (a start's answer stood in for one); the providers whose
	// chat Orca refused for a missing chat runtime (noChat), and the chats open now by provider (Orca session id → its
	// row's updatedAt), which tell when to offer them again.
	agents   []string
	agentsAt time.Time
	launches string
	starts   map[string]orcaStarted
	repush   bool
	noChat   map[string]map[string]int64
	openRevs map[string]map[string]int64
	answers  orcaAnswers // who may answer the running Orca's requests (answers.go)

	open map[string]*openChat // the chats somebody has open, by Persona session id (bridge_follow.go)
	left map[string]bool      // the ones everybody has left since

	bots orcaBotsState
	// of is the node's part of the bots' calls and began when the bridge was made (bots_only_orca.go).
	of    atomic.Pointer[NodeBots]
	began time.Time
	told  botsTold // what the manager was told of the bots (roster.go)
}

// orcaHead is what the bridge knows of one Orca session beyond its worktree.ps row.
type orcaHead struct {
	provider string // the agent's own session: Claude's session id (its transcript), Codex's thread; "" until it has one
	fence    int64
	readAt   time.Time // when the history head was read
	readRev  int64     // the row's updatedAt then
	failedAt time.Time
	opts     *orcart.Options
	optsAt   time.Time
	optsRev  int64 // the row's updatedAt when opts was read
}

// orcaSend is how a message was first sent: when (its operation id's time), and whether for the running turn.
type orcaSend struct {
	at    time.Time
	steer bool
}

// orcaAsk is one of Orca's prompts put on the phone.
type orcaAsk struct {
	orca    string
	cancel  context.CancelFunc
	retryAt time.Time // the node could not take it, or Orca did not take its answer: offer it again then
	// failed is why Orca did not take the last answer to it ("" when none failed): the card offered again says so.
	failed  string
	attempt int  // how many times it was put on the phone; each time under its own card id
	byReply bool // an asynchronous question answered with an owner message
	toRead  bool // its card is one to read: this Orca takes the answer only in its own apps (answers.go)
	atOnce  int  // how many times in a row its card to read ended at once
	back    bool // its card was handed back or ran out: Orca's own window has it, and it is not put up again
}

func NewBridge(c *orcart.Client, conn io.ReadWriteCloser, local BridgeLocal, logf func(string, ...any)) *Bridge {
	return &Bridge{c: c, conn: conn, logf: logf, local: local, now: time.Now, began: time.Now(), orcaOf: map[string]string{}, closed: map[string]bool{},
		heads: map[string]*orcaHead{}, rests: map[string]restEnd{}, asks: map[string]*orcaAsk{}, sends: map[string]orcaSend{}, queues: map[string]*orcaQueue{},
		queueGone: map[string]time.Time{}, wake: make(chan struct{}, 1), readChanged: make(chan struct{}, 1)}
}

// clock returns the bridge's current time, falling back to time.Now when no test clock is set.
func (b *Bridge) clock() time.Time {
	if b.now != nil {
		return b.now()
	}
	return time.Now()
}

// Run says hello and keeps the list current until the connection or ctx ends.
func (b *Bridge) Run(ctx context.Context, version, instance string, poll, tabsPoll, botsPoll time.Duration) error {
	ctx, cancel := context.WithCancel(ctx)
	defer b.bots.wg.Wait()
	defer b.conn.Close()
	defer cancel()
	b.tabsPoll, b.botsPoll = tabsPoll, botsPoll
	defer b.local.Flush()
	b.peer = rpc.New("o", b.conn)
	b.peer.OnRequest = b.request
	served := make(chan error, 1)
	go func() { served <- b.peer.Serve(ctx, b.conn) }()
	hello := runtimeHello{Runtime: proto.EngineOrca, Name: proto.EngineNames[proto.EngineOrca], Agent: "claude",
		Version: version, Instance: instance,
		Caps: runtimeHelloCaps{CheckIdle: true, Send: true, Steer: true, Interrupt: true, QueueEdit: true, QueueSendNow: true,
			Close: true, Modes: true, Model: true, Rename: true, Rewind: true, Seen: true, Start: true}}
	if err := b.peer.Call(ctx, "runtime.hello", hello, nil); err != nil {
		return fmt.Errorf("hello: %w", err)
	}
	t, queues := time.NewTicker(poll), time.NewTicker(orcaQueuePoll)
	defer t.Stop()
	defer queues.Stop()
	for {
		b.refresh(ctx)
		for due := false; !due; {
			select {
			case err := <-served:
				if err == nil {
					err = errors.New("the runtime host closed the connection")
				}
				return err
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
				due = true
			case <-b.wake:
				due = true
			case <-b.readChanged:
				due = true
			case <-queues.C:
				due = b.queuesMoved(ctx)
			}
		}
	}
}

// refresh reads worktree.ps (and now and then the chat tabs), pushes the rows when they changed, and keeps the cards
// in step with Orca's prompts.
func (b *Bridge) refresh(ctx context.Context) {
	b.mu.Lock()
	after := b.treesID
	b.mu.Unlock()
	trees, id, unchanged, err := displayWorktrees(ctx, b.c, after)
	running := !errors.Is(err, orcart.ErrNotRunning)
	b.mu.Lock()
	switch {
	case !running:
		b.trees, b.treesID, b.tabs, b.tabTitles, b.tabCustomTitles = nil, "", nil, nil, nil // Orca quit: its chats are listed closed
		b.tabsGen++
	case err != nil:
		b.treesID = "" // keep the last rows; ask for everything next time
	case unchanged:
	default:
		b.trees, b.treesID = trees, id
	}
	trees = b.trees
	snapshot := b.treesID
	b.mu.Unlock()
	if b.botChatsMoved(trees) {
		b.mu.Lock()
		b.tabsAt = time.Time{}
		b.mu.Unlock()
	}
	tabs, tabTitles, tabCustomTitles := b.chatTabs(ctx, running)
	chats := orcaOpenChats(trees, tabs)
	if running {
		b.recheckBots(ctx, chats)
	}
	meta := b.bots.botMeta()
	names := chatNames(chats, tabTitles, tabCustomTitles, meta)
	var st *orcart.Status
	var agents []string // the agents Orca found installed and runs as chats (bridge_start.go)
	if running {
		st = b.status(ctx)
		agents = b.installed(ctx)
	}
	// Reading in Orca can change marks without changing the worktree snapshot or the transcript.
	host := b.c.RuntimeID()
	if !running || host != b.activityHost {
		b.activityHost, b.activity = host, orcart.ActivityMarks{}
	}
	if err == nil && len(chats) > 0 && st.Has(orcart.CapActivityMarks) {
		_ = b.activity.Refresh(ctx, b.c) // best effort, as for the chat tabs
	}
	targets := make(map[string]readTarget)
	agents = b.chatsOffered(running, agents, chats) // the providers it starts chats of: not one whose chat runtime it lacks
	launches := st.Has(orcart.CapChatLaunch)
	takes := !running || len(chats) == 0 || b.takesAnswers(ctx)

	now := time.Now()
	rows := []*orcawire.SessionRow{}
	orcaOf := map[string]string{}
	waiting := map[string]waitingChat{}    // by Orca session id, sessions with a prompt pending
	open := map[string]bool{}              // Orca session ids of the chats open in Orca
	nobodys := map[string]bool{}           // by Persona session, whether an open chat was seen to be no bot's
	opts := map[string][]*orcart.Options{} // the open chats' options, by provider: their launchers' models
	for _, c := range chats {
		open[c.orca] = true
		async := c.awaitingReply()
		h, hd := b.head(ctx, c.orca, c.rev, b.queueDue(c, st) || async)
		if h == nil {
			continue
		}
		entry, name := bookEntry(c.orca, c.agent, h.provider, c.tree, c.rev), names[c.orca]
		entry.Title, entry.Named, entry.BotID, entry.Bot, entry.Home, entry.Untitled = name.title, name.named, name.botID, name.bot, name.home, name.untitled
		entry.Nobodys = name.nobodys
		if meta != nil {
			_, entry.OwnershipChecked = meta.nobodys[c.orca]
		}
		entry = b.local.NoteChat(entry, now)
		persona := entry.Persona
		nobodys[persona] = entry.Nobodys
		if orcaOf[persona] != "" {
			continue // two chats on one conversation (Orca opened it again): the first listed
		}
		row := b.orcaRow(c, h, entry)
		orcaControls(row, c.agent, h.opts, st, takes)
		b.queueRow(row, c.orca, st) // before the read mark: a chat between two queued turns has not finished
		if st.Has(orcart.CapActivityMarks) {
			if target, ok := b.projectRead(c, row); ok {
				targets[c.orca] = target
			}
		}
		b.putEnd(ctx, c, row)
		if launches && slices.Contains(agents, c.agent) && slices.Contains(orcaChatProviders, c.agent) {
			row.Launcher = orcaLauncherPrefix + c.agent // its model picker lists Orca's models (orcaLaunchers)
		}
		if strings.HasPrefix(c.orca, b.local.StartPrefix()) {
			row.StartedByPersona = true
		}
		rows = append(rows, row)
		orcaOf[persona] = c.orca
		opts[c.agent] = append(opts[c.agent], h.opts)
		if row.Status == proto.StatusBlocked {
			waiting[c.orca] = waitingChat{persona: persona, async: async, head: hd}
		}
	}
	maps.DeleteFunc(b.rests, func(orca string, _ restEnd) bool { return !open[orca] })
	started, startedOrca := b.startedRows(orcaOf, now)
	for i, row := range started {
		rows = append(rows, row)
		orcaOf[string(row.SessionID)] = startedOrca[i]
	}
	b.pushLaunchers(orcaLaunchers(agents, st, opts, b.local.LauncherModelLimit()))
	closed, stillOpen := map[string]bool{}, len(rows)
	rows = b.local.AppendClosed(rows, open, orcaOf, closed, now)
	nameSpaces(rows[stillOpen:], trees, b.bots.botMeta(), orcaOf)
	b.mu.Lock()
	changed := !maps.Equal(b.orcaOf, orcaOf)
	b.mu.Unlock()
	if changed {
		chats := make(map[string]string, len(orcaOf))
		for persona, orca := range orcaOf {
			chats[orca] = persona
		}
		b.local.PublishChats(chats)
	}
	nowQueue := b.clock()
	b.mu.Lock()
	b.orcaOf, b.closed, b.readTargets = orcaOf, closed, targets
	b.readSnapshot = snapshot
	for orca, q := range b.queues {
		if !open[orca] {
			at := q.shiftedAt
			if len(q.shown) > 0 {
				at = nowQueue
			} else if q.grewAt.After(at) {
				at = q.grewAt
			}
			if !at.IsZero() && nowQueue.Sub(at) < orcaQueueSettle {
				b.queueGone[orca] = at
			}
			delete(b.queues, orca)
		}
	}
	for orca, at := range b.queueGone {
		if b.queues[orca] != nil || nowQueue.Sub(at) >= orcaQueueSettle {
			delete(b.queueGone, orca)
		}
	}
	if b.repush {
		b.pushed, b.repush = "", false
	}
	b.mu.Unlock()
	b.noteRows(rows)
	b.keepOwn()
	if raw, err := json.Marshal(rows); err == nil && string(raw) != b.pushed {
		// unlisted_transcripts: none. The bridge lists the chats Orca closed itself (orcaClosedRow), so none of their
		// Claude transcripts is left to the node as an ordinary session, which a Resume would open in a terminal.
		if b.peer.Notify("runtime.sessions", sessionsPush{Sessions: rows, UnlistedTranscripts: []string{}}) == nil {
			b.pushed = string(raw)
		}
	}
	b.prompts(ctx, waiting, takes)
	b.tellBots(chats, orcaOf)
	b.tellNobodys(nobodys)
	b.botsTick(ctx, chats, orcaOf, closed)
}

// chatTabs are the chat tabs, read again every orcaTabsPoll (the last ones meanwhile); none from a host without them.
func (b *Bridge) chatTabs(ctx context.Context, running bool) ([]orcart.Worktree, map[string]string, map[string]string) {
	b.mu.Lock()
	tabs, tabTitles, tabCustomTitles := b.tabs, b.tabTitles, b.tabCustomTitles
	gen := b.tabsGen
	due := running && !b.noTabs && time.Since(b.tabsAt) >= b.tabsPoll
	b.mu.Unlock()
	if !due {
		return tabs, tabTitles, tabCustomTitles
	}
	got, titles, customTitles, err := b.c.ChatTabsWithTitles(ctx)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.tabsGen != gen {
		return b.tabs, b.tabTitles, b.tabCustomTitles
	}
	b.tabsAt = time.Now()
	switch {
	case orcart.IsCode(err, "method_not_found") || orcart.IsCode(err, "method_not_supported"):
		b.noTabs, b.tabs, b.tabTitles, b.tabCustomTitles = true, nil, nil, nil
	case err == nil:
		b.tabs, b.tabTitles, b.tabCustomTitles = got, titles, customTitles
	}
	return b.tabs, b.tabTitles, b.tabCustomTitles
}

// orcaChat is one chat open in Orca: its worktree, and its worktree.ps row, else the row of its tab (orcart.ChatTabs).
type orcaChat struct {
	orca  string
	agent string // Orca's provider ("claude", "codex", "antigravity"…)
	tree  orcart.Worktree
	row   *orcart.AgentRow
	rev   int64 // its last change (epoch ms)
}

// orcaOpenChats are the chats open in Orca on this machine, in worktree.ps's order, then the chat tabs worktree.ps
// does not list (no turn yet). A worktree on an SSH target is that machine's node's.
func orcaOpenChats(trees, tabs []orcart.Worktree) []orcaChat {
	var out []orcaChat
	seen := map[string]bool{}
	byID := map[string]orcart.Worktree{}
	for _, w := range trees {
		if w.HostID != "" && w.HostID != "local" {
			continue
		}
		byID[w.WorktreeID] = w
		for i := range w.Agents {
			a := &w.Agents[i]
			orca, ok := orcart.SessionOf(a.PaneKey)
			if !ok || seen[orca] {
				continue
			}
			seen[orca] = true
			out = append(out, orcaChat{orca: orca, agent: firstOf(a.AgentType, "claude"), tree: w, row: a, rev: a.UpdatedAt})
		}
	}
	for _, t := range tabs {
		w, ok := byID[t.WorktreeID]
		if !ok {
			continue
		}
		for i := range t.Agents {
			a := &t.Agents[i]
			orca, ok := orcart.SessionOf(a.PaneKey)
			if !ok || seen[orca] {
				continue
			}
			seen[orca] = true
			out = append(out, orcaChat{orca: orca, agent: firstOf(a.AgentType, "claude"), tree: w, row: a, rev: a.UpdatedAt})
		}
	}
	return out
}

func (chat orcaChat) title() string {
	if row := chat.row; row != nil {
		return firstOf(row.ConversationName, row.DisplayName, row.TaskTitle, firstLine(row.Prompt))
	}
	return ""
}

func sameChatTitle(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	return a != "" && b != "" && strings.EqualFold(a, b)
}

func resolveChatTitle(c orcaChat, tabTitle, tabCustomTitle string, meta *botChatMeta) string {
	wtTitle := strings.TrimSpace(c.title())
	custom := strings.TrimSpace(tabCustomTitle)
	tTitle := strings.TrimSpace(tabTitle)
	botName, isBotChat := c.bot(meta)
	if !isBotChat {
		if custom != "" {
			return custom
		}
		return wtTitle
	}
	if custom != "" {
		return custom
	}
	base := ""
	if c.tree.Path != "" {
		base = filepath.Base(c.tree.Path)
	}
	isPlaceholder := func(s string) bool {
		return sameChatTitle(s, botName) || (base != "" && sameChatTitle(s, base))
	}
	if wtTitle != "" && !isPlaceholder(wtTitle) {
		return wtTitle
	}
	if metaTitle := strings.TrimSpace(meta.titleFor(c.orca)); metaTitle != "" && !isPlaceholder(metaTitle) {
		return metaTitle
	}
	if tTitle != "" && !isPlaceholder(tTitle) {
		return tTitle
	}
	return ""
}

// head is a session's provider session and fence (read from its history; again while it has no provider session and
// the row changed or orcaHeadRetry passed, and at most every orcaHeadRetry while the row changes, as a rewind or a
// cleared context moves a Claude chat to another Claude session; at once for its queue or a pending reply) and options
// (read again after the row changed). The second result is only the head read this refresh.
func (b *Bridge) head(ctx context.Context, orca string, rev int64, fresh bool) (*orcaHead, *orcart.Head) {
	var hd *orcart.Head
	var h orcaHead // a copy: the stored one is replaced, never changed
	known := false
	b.mu.Lock()
	if old := b.heads[orca]; old != nil {
		h, known = *old, !old.readAt.IsZero()
	}
	b.mu.Unlock()
	changed, due := h.readRev != rev, time.Since(h.readAt) >= orcaHeadRetry
	read := fresh || !known || h.provider == "" && (changed || due) || changed && due
	if read && !known && !h.failedAt.IsZero() && time.Since(h.failedAt) < orcaHeadRetry {
		return nil, nil
	}
	if read {
		asked := b.clock()
		var err error
		hd, err = b.c.Head(ctx, orca)
		b.noteQueue(orca, hd, asked)
		switch {
		case err != nil && !known:
			if ctx.Err() == nil {
				b.logf("orca bridge: history of %s: %v", orca, err)
			}
			b.mu.Lock()
			b.heads[orca] = &orcaHead{failedAt: time.Now()}
			b.mu.Unlock()
			return nil, nil
		case err == nil:
			h.provider, h.fence = firstOf(hd.Provider, h.provider), hd.Fence
		}
		h.readAt, h.readRev = time.Now(), rev
	}
	if h.opts == nil || h.optsRev != rev && time.Since(h.optsAt) > orcaOptionsMaxAge {
		if o, err := b.c.Options(ctx, orca); err == nil {
			h.opts = o
		}
		h.optsAt, h.optsRev = time.Now(), rev
	}
	b.mu.Lock()
	b.heads[orca] = &h
	b.mu.Unlock()
	return &h, hd
}

// orcaModes are Persona's permission modes in Orca's words (Claude Code's). Plan is not a permission mode in Orca but
// its interaction mode (orcaRowMode, setModes in bridge_controls.go).
var orcaModes = map[string]string{"default": "ask", "acceptEdits": "accept-edits", "auto": "auto",
	proto.ModeBypass: "full-access"}

// orcaAgentNames are what the apps call Orca's providers they do not know by their id. Claude Code and Codex they know.
var orcaAgentNames = map[string]string{"antigravity": "Antigravity", "gemini": "Gemini", "opencode": "OpenCode",
	"opencode2": "OpenCode", "omp": "Oh My Pi", "pi": "pi", "copilot": "Copilot", "cursor": "Cursor", "kimi": "Kimi",
	"kiro": "Kiro", "grok": "Grok", "hermes": "Hermes", "goose": "Goose", "kilo": "Kilo", "droid": "Droid",
	"qwen-code": "Qwen Code", "cline": "Cline", "devin": "Devin", "codebuddy": "CodeBuddy", "mimo-code": "MiMo Code",
	"aug": "Auggie"}

// AgentFields are a row's agent (Persona's id where Persona knows the provider, else Orca's) and conversation:
// a Claude chat's Claude transcript, a Codex chat's Codex thread (runtimes.md "Runtimes that run Codex"), and the
// provider's name for one the apps do not know.
func AgentFields(row *orcawire.SessionRow, agent, provider string) {
	row.Agent = agent
	switch agent {
	case "claude":
		if nodeclient.ValidSessionID(provider) {
			row.Transcript = provider
		}
	case "codex":
		if provider != "" {
			row.CodexThread = provider
		}
	}
	row.AgentLabel = agentLabel(agent)
}

// agentLabel is a provider's name for one the apps do not know by its id; "" for Claude Code and Codex.
func agentLabel(agent string) string {
	if agent == "claude" || agent == "codex" {
		return ""
	}
	return firstOf(orcaAgentNames[agent], agent)
}

// orcaRow is the runtime.sessions row of a chat open in Orca (docs/integrations/runtimes.md), e its entry in the book.
func (b *Bridge) orcaRow(c orcaChat, h *orcaHead, e orcawire.BookEntry) *orcawire.SessionRow {
	rev := c.rev
	if rev <= 0 {
		rev = e.Updated // a chat with no turn yet: when the bridge first saw it
	}
	updated := time.UnixMilli(rev).UTC()
	status := proto.StatusIdle
	if c.row != nil {
		status = orcaChatStatus(*c.row)
	}
	row := &orcawire.SessionRow{SessionID: orcawire.SessionID(e.Persona), Title: ChatTitle(e), Cwd: c.tree.Path,
		Status: status, UpdatedAt: updated, Rev: rev, SpaceID: orcawire.SpaceID(c.tree.WorktreeID),
		SpaceName: spaceName(c.tree)}
	if e.BotID != "" || e.Bot != "" {
		row.Bot = &orcawire.BotRef{ID: e.BotID, Name: e.Bot, Home: e.Home, Untitled: e.Untitled}
	}
	AgentFields(row, c.agent, h.provider)
	if p := parent(c.tree.WorktreeID, c.tree.ParentWorktreeID); p != "" {
		row.ParentSpaceID = orcawire.SpaceID(p) // folds under its parent worktree like the terminals' sessions (#2073)
	}
	if c.row != nil {
		words, pages := transcript.OrcaVisuals(c.row.LastAssistantMessage)
		if words, _ = transcript.ReadOrcaReply(words); words == "" && len(pages) > 0 {
			words = visualNames(pages)
		}
		if words != "" {
			row.LastText = b.local.Preview(words)
		}
	}
	if o := h.opts; o != nil {
		if mode := orcaRowMode(o); mode != "" {
			row.PermissionMode = mode
		}
		if o.Effort != "" {
			row.Effort = o.Effort
		}
		if o.Model != "" {
			row.Model = o.Model
		}
		if row.Transcript == "" { // a Claude chat's come from its transcript, which has them first
			row.ContextTokens, row.ContextWindow = proto.Tokens32(o.ContextTokens), proto.Tokens32(o.ContextWindow)
		}
	}
	return row
}

// orcaChatStatus is a chat's status from its row (AgentRow.PaneState): its main agent's own state (the row's folds in
// its subagents), blocked while one of its subagents waits on the user.
func orcaChatStatus(a orcart.AgentRow) string {
	switch a.PaneState() {
	case "working":
		return proto.StatusWorking
	case "blocked", "waiting":
		return proto.StatusBlocked
	case "":
		return proto.StatusIdle
	}
	return proto.StatusDone
}

// orcaPromptKey names one revision of one prompt.
func orcaPromptKey(orca string, p orcart.Prompt) string {
	return fmt.Sprintf("%s/%s/%d", orca, p.ItemID, p.Revision)
}

// prompts puts the pending prompts of the waiting sessions on the phone, to read when Orca does not take an answer from
// here (takes), and takes the cards of those gone (answered in Orca, withdrawn) off it.
func (b *Bridge) prompts(ctx context.Context, waiting map[string]waitingChat, takes bool) {
	maps.DeleteFunc(b.async, func(id string, _ asyncScan) bool { return !waiting[id].async })
	live := map[string]bool{}
	read := map[string]bool{}
	for orca, chat := range waiting {
		ps, err := b.chatPrompts(ctx, orca, chat)
		if err != nil {
			if ctx.Err() == nil {
				b.logf("orca bridge: requests of %s: %v", orca, err)
			}
			continue // its cards stay as they are
		}
		read[orca] = true
		for _, p := range ps {
			key := p.key
			live[key] = true
			var next *orcaAsk
			var withdraw string
			b.mu.Lock()
			// An in-flight ask goroutine may have just learned answersInOrca while read() was polling; never re-offer a
			// blocking request as answerable after that. A quoted message is independent of that API.
			if b.answers.inOrca {
				takes = false
			}
			toRead := !takes && p.questions == nil
			a := b.asks[key]
			due := a == nil || !a.retryAt.IsZero() && !b.now().Before(a.retryAt)
			if a != nil && a.toRead != toRead { // who takes its answer was learned meanwhile: another card
				if a.cancel != nil {
					a.cancel()
				} else if !a.retryAt.IsZero() {
					withdraw = a.cardID(key)
				}
				a, due = &orcaAsk{attempt: a.attempt + 1}, true
			}
			if due {
				next = &orcaAsk{orca: orca, toRead: toRead, byReply: p.questions != nil}
				if a != nil { // offered again: a new card, saying why when Orca did not take the last answer
					next.failed, next.attempt, next.atOnce = a.failed, a.attempt, a.atOnce
				}
				b.asks[key] = next
			}
			b.mu.Unlock()
			if withdraw != "" {
				_ = b.peer.Notify("interaction.cancel", interactionCancelParams{ID: withdraw})
			}
			if due {
				b.ask(ctx, next, chat.persona, p)
			}
		}
	}
	var gone []string
	b.mu.Lock()
	for key, a := range b.asks {
		_, stillWaiting := waiting[a.orca]
		if live[key] || stillWaiting && !read[a.orca] {
			continue
		}
		if a.cancel != nil {
			a.cancel() // the goroutine takes the card off the phone
		} else if !a.retryAt.IsZero() {
			gone = append(gone, a.cardID(key))
		}
		delete(b.asks, key)
	}
	b.mu.Unlock()
	for _, id := range gone {
		_ = b.peer.Notify("interaction.cancel", interactionCancelParams{ID: id})
	}
}

func (a *orcaAsk) cardID(key string) string {
	if a.byReply {
		// Older managers also reserve orcaitem_ cards for the owner. An answer
		// sent as the owner's message must never be delegated.
		return orcaItemCardID(key, a.attempt)
	}
	return orcaPromptCardID(key, a.attempt, a.toRead)
}

// ask puts mine, one prompt, on the phone and answers Orca with what comes back. An answer Orca did not take (it refused
// it, or it is not known whether it took it) is never dropped: the prompt, while Orca still waits on it, goes on the
// phone again as a new card, a permission card saying in Orca's words why the last answer was not taken.
func (b *Bridge) ask(ctx context.Context, mine *orcaAsk, persona string, prompt chatPrompt) {
	key, p := prompt.key, prompt.request
	var ix *proto.Interaction
	if mine.byReply {
		ix = prompt.replyCard(persona, mine.failed)
	} else {
		ix = b.orcaInteraction(persona, p)
	}
	if ix == nil {
		b.logf("orca bridge: a %s request Persona cannot show (left to Orca)", p.Body.Kind)
		return
	}
	askCtx, cancel := context.WithCancel(ctx)
	b.mu.Lock()
	mine.cancel, mine.retryAt = cancel, time.Time{}
	orca, toRead := mine.orca, mine.toRead
	if mine.failed != "" && ix.Kind == proto.IxPermission {
		ix.Reason = mine.failed
	}
	b.mu.Unlock()
	if toRead {
		orcaToRead(ix)
	}
	ix.ID = mine.cardID(key)
	// again has the prompt offered again as set by change, unless it is gone meanwhile (another card may stand for it now).
	again := func(change func(a *orcaAsk)) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.asks[key] == mine {
			change(mine)
		}
	}
	up := b.now()
	go func() {
		defer func() {
			cancel()
			b.mu.Lock()
			mine.cancel = nil
			b.mu.Unlock()
		}()
		var res proto.Resolution
		err := b.peer.Call(askCtx, "interaction.create", interactionParams{Interaction: ix}, &res)
		if askCtx.Err() != nil {
			if ctx.Err() == nil {
				_ = b.peer.Notify("interaction.cancel", interactionCancelParams{ID: ix.ID})
			}
			return
		}
		if err != nil {
			again(func(a *orcaAsk) { a.retryAt = b.now().Add(orcaAskRetry) })
			return
		}
		if res.Dismiss || toRead || b.refusesChat(orca) { // a folder blocked meanwhile: the answer is left to Orca
			if toRead { // nobody can answer or hand it back: it ran out, or the hub did not put it up
				_ = b.peer.Notify("interaction.cancel", interactionCancelParams{ID: ix.ID})
				again(func(a *orcaAsk) { a.readAgain(b.now().Sub(up), b.now()) })
			} else {
				again(func(a *orcaAsk) { a.back = true })
			}
			return // else handed back to the computer: Orca's own window answers it
		}
		if mine.byReply {
			failed := b.replyToQuestion(askCtx, mine, prompt, ix, res)
			if failed != "" {
				again(func(a *orcaAsk) { a.failed, a.attempt, a.retryAt = failed, a.attempt+1, b.now() })
			}
			b.refreshNow()
			return
		}
		from := ""
		b.mu.Lock()
		// Another card may have taught us who takes answers since this one went up.
		// Let prompts replace it with a card to read if Orca is still waiting.
		if b.answers.inOrca && b.answers.runtime == b.c.RuntimeID() {
			b.mu.Unlock()
			again(func(a *orcaAsk) { a.failed, a.attempt, a.retryAt = "", a.attempt+1, b.now() })
			return
		}
		if head := b.heads[orca]; head != nil {
			from = orcaRowMode(head.opts)
		}
		b.mu.Unlock()
		defer b.wroteTo(orca)
		if err := b.answer(ctx, orca, p, res); err != nil {
			b.logf("orca bridge: answering %s in %s: %v (offered again while Orca waits on it)", p.Body.Kind, orca, err)
			var oe *orcart.Error
			why := ""
			switch {
			case orcart.PersonOnly(err):
				b.answersInOrca() // the next card is one to read, which says so
			case errors.As(err, &oe):
				why = strings.TrimSpace(oe.Message)
			}
			again(func(a *orcaAsk) { a.failed, a.attempt, a.retryAt = why, a.attempt+1, b.now() })
		} else if ix.Kind == proto.IxPlan && res.Approve != nil && *res.Approve && orcaModes[res.Mode] != "" && res.ModeActor != nil {
			_ = b.peer.Notify(proto.EventModeSet, proto.ModeSetEvent{SessionID: persona, From: from, To: res.Mode, Actor: res.ModeActor})
		}
	}()
}

// orcaPromptCardID is a chat prompt's card id: a card to read gets its own id namespace so an Orca update during a node
// restart never reattaches a card to read onto an earlier answerable card still in hub resumeGrace.
func orcaPromptCardID(key string, attempt int, toRead bool) string {
	if toRead {
		key = "read/" + key
	}
	return orcaCardID(key, attempt)
}

// orcaCardID is the card id of a prompt's attempt-th time on the phone: the first one's is the prompt's alone (the
// same id after a node restart, so the hub's card stays one card), a later one's its own.
func orcaCardID(key string, attempt int) string {
	if attempt > 0 {
		key = fmt.Sprintf("%s#%d", key, attempt)
	}
	sum := sha256.Sum256([]byte(key))
	return "orca_" + hex.EncodeToString(sum[:8])
}

// orcaTitleTool reads the tool out of an approval's title ("Allow Bash?").
func orcaTitleTool(title string) string {
	t, ok := strings.CutPrefix(title, "Allow ")
	if !ok {
		return ""
	}
	return strings.TrimSuffix(strings.TrimSpace(t), "?")
}

// orcaInteraction is the card of one of Orca's prompts; nil for one Persona has no card for.
func (b *Bridge) orcaInteraction(persona string, p orcart.Prompt) *proto.Interaction {
	body := p.Body
	ix := &proto.Interaction{SessionID: persona, AgentID: p.AgentID}
	switch body.Kind {
	case "approval":
		if body.Subject != nil && body.Subject.Kind == "plan" {
			ix.Kind, ix.Plan = proto.IxPlan, body.Subject.Text
			return ix
		}
		ix.Kind = proto.IxPermission
		ix.ToolName = orcaTitleTool(body.Title)
		if body.MatchedAskRule != nil && body.MatchedAskRule.ToolName != "" {
			ix.ToolName = body.MatchedAskRule.ToolName
		}
		if body.Detail != nil {
			ix.Summary = *body.Detail
			// Claude's tool calls come as their input in JSON: the card shows it as a hook's card does.
			var input map[string]json.RawMessage
			if d := strings.TrimSpace(*body.Detail); strings.HasPrefix(d, "{") && json.Unmarshal([]byte(d), &input) == nil {
				ix.ToolInput = json.RawMessage(d)
				ix.Summary = b.local.ToolSummary(ix.ToolName, ix.ToolInput)
			}
		}
		if ix.Summary == "" {
			ix.Summary = firstOf(body.Description, body.Title)
		}
		ix.Reason = body.DecisionReason
		return ix
	case "question":
		for _, q := range orcaQuestions(p) {
			pq := proto.Question{Question: q.Question, Header: q.Header, MultiSelect: q.MultiSelect}
			for _, o := range q.Options {
				pq.Options = append(pq.Options, proto.QuestionOption{Label: o.Label, Description: o.Description})
			}
			ix.Questions = append(ix.Questions, pq)
		}
		if len(ix.Questions) == 0 {
			return nil
		}
		ix.Kind = proto.IxQuestion
		return ix
	}
	return nil
}

// orcaQuestions are a question prompt's questions; an older one with a single question and no ids is one of them.
func orcaQuestions(p orcart.Prompt) []orcart.PromptQuestion {
	if len(p.Body.Questions) > 0 {
		return p.Body.Questions
	}
	if p.Body.Question == "" {
		return nil
	}
	return []orcart.PromptQuestion{{Question: p.Body.Question, Options: p.Body.Options}}
}

// orcaOption is the id of the first of the prompt's options named in ids ("" when it has none of them).
func orcaOption(p orcart.Prompt, ids ...string) string {
	for _, id := range ids {
		for _, o := range p.Body.Options {
			if o.ID == id {
				return id
			}
		}
	}
	return ""
}

var (
	orcaAllow  = []string{"allow", "accept", "yes"}
	orcaAlways = []string{"allowForSession", "acceptForSession"}
	orcaDeny   = []string{"deny", "decline", "no", "cancel"}
)

// answer gives Orca the phone's answer to a prompt: the option picked, the answers written; a refusal's words go into
// the conversation after it (Orca's approvals take no message).
func (b *Bridge) answer(ctx context.Context, orca string, p orcart.Prompt, res proto.Resolution) error {
	w := b.write(orca, "")
	switch p.Body.Kind {
	case "approval":
		plan := p.Body.Subject != nil && p.Body.Subject.Kind == "plan"
		allow := res.Allow
		if plan || allow == nil {
			allow = res.Approve
		}
		if allow == nil {
			return nil
		}
		var option string
		switch {
		case !*allow:
			option = orcaOption(p, orcaDeny...)
		case res.Always:
			option = orcaOption(p, append(append([]string{}, orcaAlways...), orcaAllow...)...)
		default:
			option = orcaOption(p, orcaAllow...)
		}
		if option == "" {
			return fmt.Errorf("no option to answer with among %d", len(p.Body.Options))
		}
		if err := b.c.Approve(ctx, w, p, option); err != nil {
			return err
		}
		if *allow && plan && orcaModes[res.Mode] != "" {
			return b.c.SetOption(ctx, b.write(orca, ""), "permissionMode", orcaModes[res.Mode])
		}
		if words := strings.TrimSpace(firstOf(res.Message, res.Feedback)); !*allow && words != "" {
			return b.c.SendSession(ctx, b.write(orca, ""), words, nil)
		}
		return nil
	case "question":
		qs := orcaQuestions(p)
		var answers []orcart.Answer
		legacy := ""
		for _, q := range qs {
			text := strings.TrimSpace(res.Answers[q.Question])
			if text == "" {
				continue
			}
			ids, other := orcaPicked(q, text)
			if q.ID == "" { // an older prompt: one option id, no written answer
				if len(ids) > 0 {
					legacy = ids[0]
				}
				continue
			}
			answers = append(answers, orcart.Answer{QuestionID: q.ID, OptionIDs: ids, Other: other})
		}
		// Every answer goes: Orca 1.4.277 takes at most four in one reply, and refuses more (nothing is answered then,
		// and the card comes back) rather than Persona answering some questions and dropping the rest.
		if len(answers) == 0 && legacy == "" {
			return errors.New("no answer Orca can take")
		}
		if answers == nil {
			return b.c.AnswerQuestion(ctx, w, p, nil, legacy)
		}
		for i := range answers {
			if answers[i].OptionIDs == nil {
				answers[i].OptionIDs = []string{}
			}
		}
		return b.c.AnswerQuestion(ctx, w, p, answers, "")
	}
	return nil
}

// orcaPicked is an answer from the phone as a question's options (the labels picked, a multi-select's joined with
// ", ") and the words that are none of them.
func orcaPicked(q orcart.PromptQuestion, text string) (ids []string, other string) {
	byLabel := map[string]string{}
	for _, o := range q.Options {
		byLabel[o.Label] = o.ID
	}
	if id, ok := byLabel[text]; ok {
		return []string{id}, ""
	}
	if !q.MultiSelect {
		return nil, text
	}
	var rest []string
	for _, part := range strings.Split(text, ", ") {
		if id, ok := byLabel[strings.TrimSpace(part)]; ok {
			ids = append(ids, id)
		} else if part = strings.TrimSpace(part); part != "" {
			rest = append(rest, part)
		}
	}
	return ids, strings.Join(rest, ", ")
}

// write is the envelope of a write to an Orca session: its fence and an operation id (the same one for the same
// key, so a retried send replays; key "" is a fresh one).
func (b *Bridge) write(orca, key string) orcart.Write {
	b.mu.Lock()
	defer b.mu.Unlock()
	w := orcart.Write{SessionID: orca}
	if h := b.heads[orca]; h != nil {
		w.Fence = h.fence
	}
	at := time.Now()
	if key != "" {
		if first, ok := b.sends[key]; ok && time.Since(first.at) < 12*time.Hour {
			at = first.at
		} else {
			b.sends[key] = orcaSend{at: at}
			if len(b.sends) > 500 {
				for k, s := range b.sends {
					if time.Since(s.at) > time.Hour {
						delete(b.sends, k)
					}
				}
			}
		}
	}
	w.OperationID = orcart.OperationID(at, key)
	return w
}

// request answers the node's calls about the bridge's sessions.
func (b *Bridge) request(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if method == "runtime.check_idle" {
		return map[string]bool{"idle": b.checkIdle(ctx) && ctx.Err() == nil}, nil
	}
	var p struct {
		SessionID       string        `json:"session_id"`
		RuntimeReadTurn string        `json:"runtime_read_turn"`
		Text            string        `json:"text"`
		Images          []proto.Image `json:"images"`
		ClientMsgID     string        `json:"client_msg_id"`
		Steer           bool          `json:"steer"`
		Keep            []int         `json:"keep"`
		ExpectedQueue   []string      `json:"expected_queue"`
		PermissionMode  string        `json:"permission_mode"`
		Effort          string        `json:"effort"`
		orcaItemsParams
		orcaControlParams
		orcaWatchParams
	}
	_ = json.Unmarshal(params, &p)
	ok := okResult{OK: true}
	switch method {
	case "session.watch": // bridge_follow.go
		if p.Transcript {
			b.unwatch(p.SessionID)
			return ok, nil
		}
		b.watch(ctx, p.SessionID, p.orcaWatchParams)
		return ok, nil
	case "session.unwatch":
		b.unwatch(p.SessionID)
		return ok, nil
	case "session.start": // a new chat: no Orca session yet (bridge_start.go)
		return b.start(ctx, params)
	}
	orca, closed := b.chatOf(p.SessionID)
	// Not one of Orca's chats: say so, also to session.items, which is how the node asks who owns a session it does
	// not know yet (runtimeFor). An empty page here claimed every such session for good, a new assistant conversation
	// whose transcript was not on disk yet included, and its next message was refused with the line below.
	if orca == "" {
		return nil, orcaChatErr("session_gone", "orca_session_gone", nil, "")
	}
	switch method {
	case "session.items", "session.item", "session.image", "session.seen", "session.visualization":
	default:
		defer b.wroteTo(orca) // it shows at once where the chat is open
	}
	var err error
	switch method {
	case "session.items": // a chat whose content is not a transcript here, or a Claude chat's before its file is written
		if p.newest() {
			b.upToDate(ctx, p.SessionID)
		}
		return b.items(ctx, orca, p.orcaItemsParams)
	case "session.item": // an item of one, whose text its page cut
		return b.item(ctx, orca, p.ItemID)
	case "session.image": // a picture on a user row of the journal
		return b.image(ctx, orca, p.ItemID)
	case "session.visualization": // the page an item of one names; a transcript's is the node's to find (ReadVisual)
		return b.visualization(ctx, orca, p.ItemID)
	case "session.send":
		if closed { // closed in Orca: opened there again first, so the message goes to the chat and not to a terminal
			if err = b.reopen(ctx, orca); err != nil {
				break
			}
		}
		var paths []string
		if paths, err = b.local.Images(p.Images); err == nil {
			key := p.ClientMsgID
			if key != "" {
				key = orca + "/" + key
			}
			ok.Queued, err = b.send(ctx, orca, key, p.Text, paths, p.Steer)
		}
	case "session.queue.edit", "session.queue.send_now":
		if closed {
			return nil, orcaChatErr("unsupported", "orca_closed", nil, "")
		}
		if method == "session.queue.edit" {
			return b.editQueue(ctx, orca, p.Keep, p.ExpectedQueue)
		}
		return b.sendQueuedNow(ctx, orca)
	case "session.interrupt":
		if closed {
			return ok, nil // nothing runs in a closed chat
		}
		err = b.c.CancelSession(ctx, b.write(orca, ""))
	case "session.close":
		if closed { // already closed in Orca: closing it in Persona takes it off the list
			b.local.ForgetChat(orca)
			return ok, nil
		}
		err = b.c.CloseSession(ctx, orca)
	case "session.modes":
		if closed {
			return nil, orcaChatErr("unsupported", "orca_closed", nil, "")
		}
		agent := b.local.ChatAgent(orca)
		err = b.setModes(ctx, orca, agent, p.PermissionMode, p.Effort, p.Model)
	case "session.rename":
		if strings.TrimSpace(p.Title) == "" {
			return ok, nil
		}
		err = b.rename(ctx, orca, strings.TrimSpace(p.Title))
	case "session.rewind":
		if closed {
			return nil, rewindError(rewindBusy, "Send this chat a message to open it in Orca again before rewinding it.")
		}
		return b.rewind(ctx, orca, p.orcaControlParams)
	case "session.seen":
		if closed {
			return ok, nil
		}
		err = b.seen(ctx, orca, p.RuntimeReadTurn)
	default:
		return nil, orcaUnsupported(method)
	}
	if err != nil {
		return nil, orcaWriteErr(err)
	}
	return ok, nil
}

// reopen opens a chat closed in Orca again (agentSession.reveal), and reads its head, so a write names its fence. One
// Orca no longer has leaves the book.
func (b *Bridge) reopen(ctx context.Context, orca string) error {
	if err := b.c.Reveal(ctx, orca); err != nil {
		var e *orcart.Error
		if errors.As(err, &e) && strings.HasPrefix(e.Code, "agent_session_") && e.Code != "agent_session_operation_unknown" {
			b.local.ForgetChat(orca)
			return orcaChatErr("session_gone", "orca_session_gone", &chatErrorData{Delivered: "none"}, "")
		}
		return err
	}
	if hd, err := b.c.Head(ctx, orca); err == nil {
		b.mu.Lock()
		h := orcaHead{}
		if old := b.heads[orca]; old != nil {
			h = *old
		}
		h.fence, h.provider = hd.Fence, firstOf(hd.Provider, h.provider)
		b.heads[orca] = &h
		b.mu.Unlock()
	}
	b.mu.Lock()
	b.tabsAt = time.Time{} // the next refresh reads the tabs again and lists the chat open
	b.mu.Unlock()
	return nil
}

// orcaChatErr is one of the bridge's refusals: the code the node and the apps act on, a reason the hub words in the
// user's language (apierr, rpc-errors.<reason>), and the node's own words for an older hub. detail is Orca's own words,
// shown beside.
func orcaChatErr(code, reason string, data *chatErrorData, detail string) *rpc.Error {
	if data == nil {
		data = &chatErrorData{}
	}
	data.Reason = reason
	if detail != "" {
		data.Detail = detail
	}
	raw, _ := json.Marshal(data)
	args := i18n.Args{"detail": detail}
	if data.Program != "" {
		args["program"] = data.Program // the provider its words name (orca_chat_runtime_missing), as the hub's do
	}
	return &rpc.Error{Code: code, Message: i18n.T(i18n.Default, "rpc-errors."+reason, args), Data: raw}
}

// orcaUnsupported refuses what Orca, or this Orca, has no method for. The words stay what they were; the hub words it by
// its reason (apierr's bridgeReasonKeys, #17057).
func orcaUnsupported(method string) error {
	return &rpc.Error{Code: "unsupported", Message: "unsupported: " + method, Data: json.RawMessage(`{"reason":"orca_unsupported"}`)}
}

// orcaWriteErr is a failed write in the user's words: Orca is not running, turned it down (nothing happened), or it is
// not known whether it happened.
func orcaWriteErr(err error) error {
	var e *orcart.Error
	var re *rpc.Error
	switch {
	case errors.As(err, &re):
		return err // the bridge's own
	case errors.Is(err, orcart.ErrNotRunning):
		return orcaChatErr("runtime_away", "orca_away", &chatErrorData{Delivered: "none"}, "")
	case errors.As(err, &e) && orcart.Refused(err):
		return orcaChatErr("refused", "orca_refused", &chatErrorData{Delivered: "none"}, firstOf(e.Message, e.Code))
	case errors.As(err, &e) && e.Code == "agent_session_operation_unknown":
		return orcaChatErr("unknown", "orca_unknown", &chatErrorData{Delivered: "unknown"}, "")
	}
	return err
}

func firstOf(s ...string) string {
	for _, v := range s {
		if v != "" && v != "." && v != "/" {
			return v
		}
	}
	return ""
}

// firstLine is the first line of s, cut to 200 bytes on a whole character. It is the local copy of
// textfmt.DiagnosticFirstLine: this package must not import internal/node under the execution-domain guard.
func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return textfmt.Cut(s, 200)
}

// Ask Orca for a complete snapshot without a cached snapshot ID. Its folded
// status includes active children even if the main agent has finished.
func (b *Bridge) checkIdle(ctx context.Context) bool {
	if b.c == nil {
		return false
	}
	trees, err := b.c.AllWorktrees(ctx)
	if err != nil && !errors.Is(err, orcart.ErrNotRunning) || err == nil && trees == nil {
		return false
	}
	for _, tree := range trees {
		if tree.HostID != "" && tree.HostID != "local" {
			continue
		}
		for _, a := range tree.Agents {
			if _, chat := orcart.SessionOf(a.PaneKey); !chat {
				continue
			}
			if a.State != "done" || a.OwnState() != "done" {
				return false
			}
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.asks) == 0 && len(b.starts) == 0
}
