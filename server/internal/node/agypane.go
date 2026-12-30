package node

import (
	"github.com/nwverse/persona/server/internal/node/transcriptindex"

	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agyplan"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/node/agysubagent"
	"github.com/nwverse/persona/server/internal/node/agyswarm"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

type agyParentSubagentInfo struct {
	file      os.FileInfo
	path      string
	hasInvoke bool
	children  map[string]bool
}

func (n *Node) agyBindEnv(rootFor func(string) string) panebind.Env {
	return panebind.NewEnv(
		rootFor,
		func(dir, parent string) (bool, map[string]bool) {
			info := n.agyParentSubagents(dir, parent)
			return info.hasInvoke, info.children
		},
		agyBrain,
	)
}

// agyIsSubagentOfCleared reports whether candidate is a subagent of any cleared parent conversation.
// Callers must NOT hold n.mu (may probe transcripts on disk).
func (n *Node) agyIsSubagentOfCleared(candidate string, cleared map[string]bool) bool {
	return n.agyBindEnv(n.agyRootFor).IsSubagentOfCleared(candidate, cleared)
}

// agyReported is the conversation the pane's agy row has been reported in, by herdr's integration or by Persona's own hook
// (agyhooks.go), "" when the two differ.
func (n *Node) agyReported(a host.Agent) string {
	if a.Agent != agyAgent {
		return ""
	}
	return n.panes.View().AgyReported(panebind.PaneRow(a)).Agreed()
}

func extractAgyParentSubagents(root *os.Root, raw []byte, parent string) (bool, map[string]bool) {
	if !bytes.Contains(raw, []byte("invoke_subagent")) && !bytes.Contains(raw, []byte("send_message")) && !bytes.Contains(raw, []byte("manage_subagents")) {
		return false, nil
	}
	res := agysubagent.Extract(parent, agysubagent.StepsFromTranscript(parseAgyStepsMeta(raw, parent)), agysubagent.ExternalReader(root), time.Time{})
	return res.HasInvoke(), res.Children()
}

func (n *Node) agyParentSubagents(dir, parent string) agyParentSubagentInfo {
	info := agy.PaneParentSubagents(n.paneFSMDeps(), dir, parent)
	return agyParentSubagentInfo{
		file:      info.File,
		path:      info.Path,
		hasInvoke: info.HasInvoke,
		children:  info.Children,
	}
}

// paneFSMDeps binds node state, locks and helpers; closures preserve historical lock boundaries.
func (n *Node) paneFSMDeps() agy.PaneFSMDeps {
	return agy.PaneFSMDeps{
		Conversation: n.agyConversation,
		Look: func(id, pane string) (panes.AgyLook, string, bool) {
			if id != otherSession(host.Agent{Agent: agyAgent, PaneID: pane}) {
				id = "" // another row than the pane's own does not speak for it
			}
			return n.panes.LookAgy(id, pane)
		},
		Settle: func(id, pane string, look panes.AgyLook, next panes.AgyBinding) panes.AgySettled {
			n.mu.Lock() // a clear ends the binding and the alias under it too: neither comes back alone
			defer n.mu.Unlock()
			settled := n.panes.SettleAgy(id, pane, look, next)
			if settled == panes.AgyTaken && next.Conversation() != "" {
				if n.agyShown == nil {
					n.agyShown = make(map[string]agyShown)
				}
				n.agyShown[id] = panebind.NewShownPane(next.Conversation(), time.Now())
			}
			return settled
		},
		ReconcileReports: func(rep panebind.RawReports, bound panebind.Binding, cleared map[string]bool) (panebind.Binding, string, bool) {
			return n.agyBindEnv(n.agyRootFor).ReconcileReports(rep, bound, cleared)
		},
		RootFor:      n.agyRootFor,
		Brain:        agyBrain,
		Read:         n.agyRead,
		StepsHistory: agyStepsHistory,

		EchoItems: n.agyEchoItems,

		BaselineFor: func(id string) (string, map[int][32]byte, bool, bool) {
			b, ok := n.agyWatchBaselineFor(id)
			return b.history, b.stepHashes, b.fromWatch, ok
		},
		BaselineRecord: n.agyRecordWatchBaseline,

		Peer: func() agy.PaneNotifier {
			if n.peer == nil {
				return nil
			}
			return n.peer
		},
		NotifySessionItems: func(ctx context.Context, id string, items []proto.Item, span transcript.Span) error {
			if n.peer == nil {
				return nil
			}
			return n.peer.NotifyContext(ctx, "session.items", withSpan(map[string]any{"session_id": id, "items": nonNil(items)}, span, true))
		},
		AttachUses:     n.toolViews.attachWithUses,
		AttachUsesLazy: n.toolViews.attachWithUsesLazy,
		ItemSize:       itemSize,

		WatchAgy: func(ctx context.Context, id, pane, fixedConv string, since int, clientHistory string) {
			n.watchAgy(rpc.ConnContext(ctx), id, pane, fixedConv, since, clientHistory)
		},
		OKResult: okResult,

		MediaImage: func(media agyMedia, brain *os.Root) (*proto.Image, error) {
			return agytranscript.MediaImage(media, brain, localpath.OpenNoBlock, localpath.OpenNoBlockInRoot)
		},
		ReadVisualization: secgate.ReadAgyBrain,
		ReadFile:          agyReadFile,
		ToolOutput:        agyToolOutput,
		ServeNavigation: func(ctx context.Context, h agyHistory, method string, raw json.RawMessage) (any, error) {
			return serveSessionNavigation(ctx, agyNavHistory{h: h}, method, raw)
		},
		WrapPage: agyWrapPanePage,

		ParentSubsGet: func(key string) (agy.PaneParentSubagentInfo, bool) {
			n.mu.Lock()
			defer n.mu.Unlock()
			if n.agyParentSubs == nil {
				return agy.PaneParentSubagentInfo{}, false
			}
			cached, ok := n.agyParentSubs.get(key)
			return agy.PaneParentSubagentInfo{
				File:      cached.file,
				Path:      cached.path,
				HasInvoke: cached.hasInvoke,
				Children:  cached.children,
			}, ok
		},
		ParentSubsPut: func(key string, info agy.PaneParentSubagentInfo) {
			n.mu.Lock()
			defer n.mu.Unlock()
			if n.agyParentSubs == nil {
				n.agyParentSubs = newLRU[string, agyParentSubagentInfo](256)
			}
			n.agyParentSubs.put(key, agyParentSubagentInfo{
				file:      info.File,
				path:      info.Path,
				hasInvoke: info.HasInvoke,
				children:  info.Children,
			})
		},
		ExtractParentSubagents: extractAgyParentSubagents,
		ValidUUID:              uuidRe.MatchString,
		SameFile:               sameAgyFile,
	}
}

// agyConversation resolves the pane's active parent agy conversation while ignoring
// built-in subagent conversation IDs reported via inherited HERDR_PANE_ID hooks (#13336, #32816).
func (n *Node) agyConversation(id, pane string) string {
	return agy.PaneConversation(n.paneFSMDeps(), id, pane)
}

type agyWatch struct {
	pane, fixedConv, history, clientHistory, conversation string
	since                                                 int
	file                                                  *agyPaneFiles
	stepHashes                                            map[int][32]byte
}

type agyWatchBaseline struct {
	history    string
	stepHashes map[int][32]byte
	fromWatch  bool
}

func (n *Node) agyWatchBaselineFor(id string) (agyWatchBaseline, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.agyWatchHashes == nil {
		return agyWatchBaseline{}, false
	}
	return n.agyWatchHashes.get(id)
}

func (n *Node) agyRecordWatchBaseline(id, history string, hashes map[int][32]byte, fromWatch bool) {
	if history == "" {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.agyWatchHashes == nil {
		n.agyWatchHashes = newLRU[string, agyWatchBaseline](256)
	}
	if !fromWatch {
		if cur, ok := n.agyWatchHashes.get(id); ok && cur.fromWatch && cur.history == history {
			return
		}
	}
	n.agyWatchHashes.put(id, agyWatchBaseline{
		history:    history,
		stepHashes: hashes,
		fromWatch:  fromWatch,
	})
}

func sameAgyFile(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime() == b.ModTime()
}

// agyPageParams names the extracted pager parameters; wire tags stay on the agy record.
type agyPageParams = agy.PanePageParams

func agyLightItems(items []proto.Item) []proto.Item {
	return agy.PaneLightItems(items)
}

func agyIndex(items []proto.Item, seq int) int {
	return panebind.Index(items, seq)
}

func agyAfter(items []proto.Item, seq int) int {
	return panebind.After(items, seq)
}

// agyWrapPanePage assembles the node-owned span payload; user-index replies pass through.
func agyWrapPanePage(page agy.PanePage) any {
	if page.Result != nil {
		return page.Result
	}
	m := map[string]any{"items": page.Items}
	if page.TurnOrigin != nil {
		m["turn_origin"] = page.TurnOrigin
	}
	if page.More != nil {
		m["more"] = *page.More
	}
	if page.HasMore != nil {
		m["has_more"] = *page.HasMore
	}
	if page.MoreAfter != nil {
		m["more_after"] = *page.MoreAfter
	}
	return withSpan(m, page.Span, page.Continues)
}

func agyHistoryPageWith(h agyHistory, p agyPageParams, id string, tv *toolViewTracker) any {
	return agyHistoryPageWithRoot(h, nil, p, id, tv)
}

func agyHistoryPageWithRoot(h agyHistory, root *os.Root, p agyPageParams, id string, tv *toolViewTracker) any {
	page := agy.PaneHistoryPage(agy.PaneFSMDeps{
		AttachUses:     tv.attachWithUses,
		AttachUsesLazy: tv.attachWithUsesLazy,
	}, h, root, p, id)
	return agyWrapPanePage(page)
}

// agyEchoBase returns the current agy pane transcript sequence before a send is typed so echo matching only claims
// USER_INPUT records written after this send.
func (n *Node) agyEchoBase(id, pane string) echoAfter {
	base := agy.PaneResolveEchoBase(n.paneFSMDeps(), id, pane)
	return echoAfter{seq: base.Seq, in: transcriptindex.EchoInTranscript, history: base.History}
}

// agyEchoItems matches expected sends against a real agy pane transcript (never placeholder agyNotice items) and
// tags matched lines with their client_msg_id and message source.
func (n *Node) agyEchoItems(id string, items []proto.Item) []proto.Item {
	if !n.echoes.Known(id) || len(items) == 0 {
		return items
	}
	if from, ok := n.echoes.WaitingFrom(id, transcriptindex.EchoInTranscript); ok {
		start := agyAfter(items, from)
		if start < len(items) {
			for _, r := range n.echoes.Match(id, transcriptindex.EchoInTranscript, items[start:]) {
				n.notifyEcho(r)
			}
		}
	}
	return n.echoes.Tag(id, transcriptindex.EchoInTranscript, items)
}

func (n *Node) agySubagentCall(ctx context.Context, method, id string, raw json.RawMessage) (any, error, bool) {
	parent, sub, ok := agysubagent.SplitID(id)
	if !ok {
		return nil, nil, false
	}
	var parentConv string
	if a, live := n.agent(parent); live && a.Agent == agyAgent {
		parentConv = n.agyConversation(parent, a.PaneID)
	} else if conv, isAgy := n.agyAnyConversationID(parent); isAgy {
		parentConv = conv
	} else {
		if method == "session.unwatch" {
			n.mu.Lock()
			w := n.watchBook.ActiveValue(id)
			isAgyWatch := w != nil && w.agy != nil
			n.mu.Unlock()
			if isAgyWatch {
				n.unwatch(id)
				return okResult(nil), nil, true
			}
		}
		return nil, nil, false
	}
	if method == "session.unwatch" {
		n.unwatch(id)
		return okResult(nil), nil, true
	}
	switch method {
	case "session.info", proto.MethodSessionSwarm, "session.items", "session.item", "session.image", "session.visualization", "session.watch", proto.MethodSessionInputPreviews, proto.MethodSessionItemsWindow:
	default:
		return nil, nil, false
	}
	if parentConv == "" || !n.agyParentSubagents(n.agyRootFor(parentConv), parentConv).children[sub] {
		return nil, &rpc.Error{Code: codeNotFound, Message: "subagent not found"}, true
	}
	if method == proto.MethodSessionSwarm {
		q, err := agyswarm.ParseRPCQuery(raw)
		if err != nil {
			return nil, err, true
		}
		return n.agySwarmBoardFor(nil, id, sub, "", n.agyRootFor(sub), q), nil, true
	}
	if method == "session.info" {
		info := map[string]any{"session_id": id, "agent": agyAgent, "is_subagent": true, "parent_session_id": parent}
		if u, ok := n.agyTranscriptMeta(sub); ok {
			if u.Model() != "" {
				info["model"] = u.Model()
			}
			info["turns"], info["context_tokens"], info["output_tokens"] = u.Turns(), u.ContextTokens(), u.OutputTokens()
		}
		return info, nil, true
	}
	return n.agyServeConversation(ctx, method, id, "", sub, raw)
}

func (n *Node) agyPaneCall(ctx context.Context, method, id, pane string, raw json.RawMessage) (any, error, bool) {
	switch method {
	case "session.unwatch":
		n.unwatch(id)
		return okResult(nil), nil, true
	case "session.info":
		return n.agyPaneSessionInfo(id, pane), nil, true
	case proto.MethodSessionSwarm:
		res, err := n.sessionSwarm(ctx, id, raw)
		return res, err, true
	case "session.items", "session.item", "session.image", "session.visualization", "session.watch", proto.MethodSessionInputPreviews, proto.MethodSessionItemsWindow:
	default:
		return nil, nil, false
	}
	return n.agyServeConversation(ctx, method, id, pane, "", raw)
}

func (n *Node) agyServeConversation(ctx context.Context, method, id, pane, fixedConv string, raw json.RawMessage) (any, error, bool) {
	return agy.PaneServeConversation(n.paneFSMDeps(), ctx, method, id, pane, fixedConv, raw)
}

func (n *Node) agyPaneSessionInfo(id, pane string) map[string]any {
	info := map[string]any{
		"session_id": id, "agent": agyAgent,
		"context_tokens": 0, "output_tokens": 0, "compactions": 0, "turns": 0,
		"usage_unknown": true,
	}
	if a, ok := n.agent(id); ok {
		info["cwd"] = a.Cwd
		if a.Title != "" {
			info["title"] = a.Title
		}
	}
	if st, ok := n.state.get(id); ok {
		if st.Launcher != "" {
			info["launcher"] = st.Launcher
		}
		if st.Model != "" {
			info["model"] = st.Model
		}
		if st.AppMode != "" {
			info["permission_mode"] = st.AppMode
		}
	}
	if conversation := n.agyConversation(id, pane); conversation != "" {
		if workers, summary := n.agySwarmInfoFor(n.agyRootFor(conversation), conversation); len(workers) > 0 || summary != nil {
			if len(workers) > 0 {
				info["swarm_workers"] = workers
			}
			if summary != nil {
				info["swarm"] = summary
			}
		}
		var breakdown *proto.ContextBreakdown
		if runtimeRow, _, ok := n.runtimes.rowOf(agyAgent + "-" + conversation); ok {
			if runtimeRow.Model != "" {
				info["model"] = runtimeRow.Model
			}
			if _, hasTitle := info["title"]; !hasTitle && runtimeRow.Title != "" {
				info["title"] = runtimeRow.Title
			}
			if runtimeRow.Status != "" {
				info["status"] = runtimeRow.Status
			}
			if runtimeRow.State != "" {
				info["state"] = runtimeRow.State
			}
			if _, hasMode := info["permission_mode"]; !hasMode && runtimeRow.PermissionMode != "" {
				info["permission_mode"] = runtimeRow.PermissionMode
			}
			if runtimeRow.Effort != "" {
				info["effort"] = runtimeRow.Effort
			}
			if runtimeRow.ContextTokens > 0 || runtimeRow.OutputTokensValue() > 0 {
				info["context_tokens"] = int(runtimeRow.ContextTokens)
				info["output_tokens"] = int(runtimeRow.OutputTokensValue())
				delete(info, "usage_unknown")
			}
			n.resolveAgyContextIn(&runtimeRow, conversation, nil)
			breakdown = runtimeRow.ContextBreakdown()
		} else if u, ok := n.agyTranscriptMeta(conversation); ok {
			if u.Model() != "" {
				info["model"] = u.Model()
			}
			info["compactions"] = u.Compactions()
			info["turns"] = u.Turns()
			if u.HasUsage() {
				info["context_tokens"] = u.ContextTokens()
				info["output_tokens"] = u.OutputTokens()
				delete(info, "usage_unknown")
			}
			row := proto.Session{SessionID: id, Model: u.Model()}
			n.setAgyTranscriptContext(&row, u.agyTranscriptUsage)
			breakdown = row.ContextBreakdown()
		}
		if breakdown != nil {
			info["context_breakdown"] = breakdown
		}
	}
	fromTranscript, _ := info["model"].(string)
	if fromTranscript != "" {
		if shown := n.shownModel(id, fromTranscript); shown != "" {
			info["model"] = shown
		}
	} else if shown := n.shownModel(id, ""); shown != "" {
		info["model"] = shown
	}
	shown, _ := info["model"].(string)
	if shown != "" && !agySameModel(shown, fromTranscript) {
		delete(info, "effort")
	}
	n.mu.Lock()
	m, ok := n.modes[id]
	n.mu.Unlock()
	if ok {
		if m.Mode != "" {
			info["permission_mode"] = m.Mode
		}
		if e := agyShownEffort(m, shown, fromTranscript); e != "" {
			info["effort"] = e
		}
	}
	if info["effort"] == nil && shown != "" {
		if e := agyModelEffort(shown); e != "" {
			info["effort"] = e
		}
	}
	return info
}

func (n *Node) watchAgy(parent context.Context, id, pane, fixedConv string, since int, clientHistory string) {
	n.mu.Lock()
	if cur := n.watchBook.ActiveValue(id); cur != nil {
		n.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	w := &watch{cancel: cancel, ctx: ctx, parent: parent, id: id, agy: &agyWatch{pane: pane, fixedConv: fixedConv, clientHistory: clientHistory, since: since}}
	w.poll = func() { n.pollAgyPane(w) }
	n.watchBook.SetActive(id, w)
	if n.watchBook.StartPump() {
		go n.watchPump()
	}
	n.mu.Unlock()
	context.AfterFunc(ctx, func() { n.watchEnded(w) })
	n.pollAgyPane(w)
	w.armed.Store(true)
}

// pollAgyPane runs one extracted agy watch tick and copies the mutable watch
// state back into the node-owned record. The per-id push lock is held across
// the whole tick (including both state copies), exactly as before extraction,
// so concurrent pump/test ticks never interleave on the watch record.
func (n *Node) pollAgyPane(w *watch) {
	mu := n.pushLock(w.id)
	mu.Lock()
	defer mu.Unlock()
	if w.ctx.Err() != nil {
		return
	}
	a := w.agy
	state := agy.PaneWatchState{
		Pane:          a.pane,
		FixedConv:     a.fixedConv,
		ClientHistory: a.clientHistory,
		Since:         a.since,
		History:       a.history,
		Conversation:  a.conversation,
		File:          a.file,
		StepHashes:    a.stepHashes,
	}
	agy.PanePollWatch(n.paneFSMDeps(), w.id, w.ctx, &state)
	a.pane = state.Pane
	a.fixedConv = state.FixedConv
	a.clientHistory = state.ClientHistory
	a.since = state.Since
	a.history = state.History
	a.conversation = state.Conversation
	a.file = state.File
	a.stepHashes = state.StepHashes
}

// agyCLI is the Antigravity CLI: a pane Herdr drives, or a row its companion lists.
type agyCLI struct{ plainCLI }

// live looks up the conversation the pane shows before the list builds its first row: a row the companion lists for it,
// and every row after the panes', goes by it.
func (c agyCLI) live(r *listedPane) liveRow {
	row := &agyPaneRow{listedPane: r, conversation: c.n.agyConversation(r.id, r.a.PaneID)}
	if row.conversation != "" {
		if !agyStopped(r.a.AgentStatus) {
			row.runtimeID = cmp.Or(c.n.agyPrefixForRoot(c.n.agyRootKnownFor(row.conversation)), agyAgent+"-") + row.conversation
		}
	}
	return row
}

func (agyCLI) restored(s *proto.Session, st sessionState) {
	if strings.HasPrefix(st.Launcher, agyProfilePrefix) {
		s.SetQuotaScope(proto.AgyAccountScope(st.Launcher, ""))
	}
}

func (c agyCLI) runtimeMode(s *proto.Session) {
	saved := c.n.agyRuntimeMode(s.SessionID)
	if runtimeextras.AgyLiveAutoFallback(s.PermissionMode, saved) {
		s.AutoDegraded = true
	}
	s.PermissionMode = runtimeextras.AgyShownMode(s.PermissionMode, saved)
}

// fillWindow reads this Antigravity conversation's own usage metadata; it never falls back to a managed launcher.
func (c agyCLI) fillWindow(s *proto.Session, pass *agyRound) {
	c.n.resolveAgyContextWindowIn(s, pass)
}

func (c agyCLI) runtimeRow(s *proto.Session, rows []proto.Session, remote, assistant bool, now time.Time, pass *listRound) {
	n, facts := c.n, pass.agyFacts()
	h := n.runtimes.ownerOf(s.SessionID)
	localAgy := localAgyCompactionRuntime(h)
	if localAgy {
		n.rememberAgyRoot(h.agyDataDir())
	}
	if !s.IsSubagent {
		n.refreshAgyCompactions(s.SessionID, assistant, facts)
	}
	n.resolveAgyContextWindowIn(s, facts)
	if !remote && (s.SourceInstanceID == agyRuntimeID || localAgy) {
		agy.NewBackgroundTasks(s.Background, s.BackgroundEnded()).Apply(s)
		conversation, ok := "", false
		if localAgy {
			conversation, _, ok = n.agyRuntimeConversation(h, s.SessionID)
		} else {
			conversation, ok = agy.CompactionConversationID(s.SessionID, validID)
		}
		if ok {
			n.agyRuntimeTaskLogs(s, conversation, facts)
			if u, readable := n.agyTranscriptMetaForList(conversation, facts); readable {
				if u.Turn().Activity() != "" && !n.live.agyOff.Load() {
					n.applyAgyActivity(s, u.Turn())
				}
				if len(s.Subagents) == 0 && len(u.subagents.Subagents()) > 0 {
					s.Subagents = agysubagent.ApplyRuntime(s.SessionID, s.SourceInstanceID, n.agyRuntimeSubagentStopped(s, conversation), u.subagents, rows, func(subID string) (agysubagent.ChildMeta, bool) {
						child, ok := n.agyTranscriptMetaForList(subID, facts)
						if !ok {
							return agysubagent.ChildMeta{}, false
						}
						return agysubagent.ChildMetaFromUsage(child.agyTranscriptUsage), true
					}, now)
				}
			}
		}
	}
}

func (c agyCLI) contextSources(s *proto.Session, detail bool) (profile, transcriptPath string, tools, deferred []string) {
	if !detail && len(s.ContextBreakdown().MCPServers) > 0 {
		return
	}
	conv, _, _ := agyswarm.ExtractConversationID(s.SessionID, s.SourceInstanceID)
	if detail {
		conv = cmp.Or(conv, c.n.agyHandoffConversation(s.SessionID))
		transcriptPath = c.n.agyTranscriptFilePath(conv)
	}
	return c.n.agyRootKnownFor(conv), transcriptPath, nil, nil
}

// runtimeCLI is cli for s, a row a runtime lists. A row of the Antigravity app is known by its ids: its companion can be
// started under any name.
func (n *Node) runtimeCLI(s *proto.Session) cliSource {
	if isAgyDesktopRow(*s) {
		return agyDesktopCLI{n.cli(s.Agent), n}
	}
	return n.cli(s.Agent)
}

// agyDesktopCLI completes a row of the Antigravity app; the rest is its CLI's.
type agyDesktopCLI struct {
	cliSource
	n *Node
}

func (c agyDesktopCLI) runtimeRow(s *proto.Session, rows []proto.Session, _, _ bool, _ time.Time, _ *listRound) {
	c.n.enrichAgyDesktopSession(s, rows)
}

// agyPanes is what the agy panes among rows tell the rest of the list: by row id, the conversation each shows and its
// companion's row id while it has not stopped; and the panes there are, with the busy ones.
func agyPanes(rows []*listedPane) (conversations, runtimeIDs map[string]string, live, busy map[string]bool) {
	conversations, runtimeIDs, live, busy = map[string]string{}, map[string]string{}, map[string]bool{}, map[string]bool{}
	for _, r := range rows {
		p, ok := r.steps.(*agyPaneRow)
		if !ok {
			continue
		}
		if live[p.a.PaneID] = true; p.busy {
			busy[p.a.PaneID] = true
		}
		if p.conversation != "" {
			conversations[p.id] = p.conversation
		}
		if p.runtimeID != "" {
			runtimeIDs[p.id] = p.runtimeID
		}
	}
	return conversations, runtimeIDs, live, busy
}

// finishAgyRows completes the agy rows of the merged list.
func (n *Node) finishAgyRows(list []proto.Session, conversations, runtimeIDs map[string]string, now time.Time, pass *listRound) {
	n.nameAgyAliases(list, conversations)     // the ids an agy conversation went by, on the row listing it (agyaliases.go)
	n.markAgyStopped(list, runtimeIDs)        // and one the user closed, stopped by them (agystopped.go)
	n.markAgyExitedIn(list, pass)             // and one whose agy CLI exited outside Persona, offline (agyexited.go)
	n.listAgySwarms(list, conversations, now) // a Swarm's working workers, its coordinator's background work (agyswarm.go)
}

// agyPaneRow is the row of a live agy pane: the conversation it shows, "" while not known, and the row the companion
// lists for it, "" when the pane has stopped.
type agyPaneRow struct {
	*listedPane
	conversation, runtimeID string
	busy                    bool
}

func (r *agyPaneRow) merge() {
	n, s, now, facts := r.n, &r.s, r.now, r.pass.agyFacts()
	if caps := r.drivenByHost(); caps != nil {
		caps.QueueEdit, caps.QueueSendNow = proto.Bool(false), proto.Bool(true)
	}
	preview, listed := r.mergeCompanion(facts)
	if s.Capabilities != nil && s.Capabilities.Send && n.runtimes.agyPaneRenameConn(r.conversation, n.agyRootKnownFor(r.conversation), n.agyDataRoot()) != nil {
		s.Capabilities.Rename = proto.Bool(true)
	}
	u, readable := n.agyTranscriptMetaForList(r.conversation, facts)
	if readable {
		// A turn that ended with nothing after its input: the error agy showed only on its screen
		// (agyscreenerror.go), read once for that input.
		turn := u.Turn()
		n.agyReadScreenError(r.id, r.a.PaneID, r.conversation, s.Status, turn, u.completeRead, now)
		var screenErrs int64
		turn, screenErrs = n.agyTurnScreenError(r.conversation, turn)
		u.SetTurn(turn)
		// Rev changes whenever the transcript does (its size): the apps pull new items from the light revs event, which
		// carries only changed rows (proto.Session.Rev, revsChanged). A pane whose transcript is not on this computer
		// yet keeps Rev 0 until the file appears; an error read off the screen adds one.
		if s.Rev == 0 && u.Size() > 0 {
			s.Rev = u.Size() + screenErrs
		}
		transcriptAt := turn.LastTextAt()
		if transcriptAt.IsZero() {
			transcriptAt = u.ModTime()
		}
		if turn.LastText() != "" && preview.Text() != "" && preview.At().After(transcriptAt) {
			turn.SetLastText(preview.Text())
			u.SetTurn(turn)
		}
		n.applyAgyTurnEvidence(s, r.conversation, turn)
		if subs := u.subagents.Subagents(); len(subs) > 0 {
			s.Subagents = agysubagent.Apply(s.SessionID, agyStopped(s.Status), subs, now)
		}
		s.Plan = agyplan.Fresher(s.Plan, u.Plan())
	} else if s.LastText == "" && preview.Text() != "" && n.agyConversation(r.id, r.a.PaneID) == r.conversation {
		s.LastText = preview.Text()
	}
	if listed {
		n.resolveAgyContextIn(s, r.conversation, facts)
	} else {
		n.mergeAgyTranscriptIn(s, r.conversation, facts)
	}
	n.agyPaneControls(s, r.id)
	s.AutoDegraded = s.PermissionMode == proto.ModeBypass && n.autoDegradedOf(s.SessionID)
	n.agyPaneTitleIn(s, r.conversation, facts) // its conversation's title, not the terminal's (agytitle.go)
	if s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked {
		r.busy = true
		s.Queued = n.agyQueuedFor(r.id, r.a.PaneID)
	} else {
		n.clearAgyQueue(r.id, r.a.PaneID)
	}
	r.introducedAs(cmp.Or(r.conversation, r.id))
}

// mergeCompanion fills the row with what the companion lists for the same conversation, whose own row goes.
func (r *agyPaneRow) mergeCompanion(facts *agyRound) (preview agyPreview, listed bool) {
	if r.runtimeID == "" {
		return preview, false
	}
	r.covers = r.runtimeID
	row, preview, listed := r.n.runtimes.agyPaneRuntimeRow(r.runtimeID)
	if !listed {
		return agyPreview{}, false
	}
	agy.FillFromCompanion(&r.s, &row)
	r.n.agyRuntimeTaskLogs(&r.s, r.conversation, facts)
	return preview, true
}

func (r *agyPaneRow) decorated() {
	if r.conversation != "" || r.s.TitleManual {
		r.n.syncAgyHerdrTitle(r.id, r.a.PaneID, r.conversation, r.s)
	}
}
