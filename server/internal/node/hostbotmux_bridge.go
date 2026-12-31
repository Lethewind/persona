package node

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/engineport"
	"github.com/nwverse/persona/server/internal/node/subagentlife/agentusage"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/tmux"
	"github.com/nwverse/persona/server/internal/transcript"
)

// This file is the thin node-root side of the BotMux optional host (W8-2b-2, tracking #33387). The host implementation
// moved whole to server/internal/modules/engines-extra/botmuxhost behind the strongly typed engineport.Botmux seam.
// Only *Node wiring stays here: when the engines-extra module is built out or switched off, engineport.GetBotmux is
// absent, no BotMux host is registered and botmux.owner_candidates answers an empty list; the core node runs unchanged.

// botmuxPaneEnv is the variable botmux sets in the processes of a session: its id. It is the same wire literal the
// module's botmuxhost.PaneEnv reports; the node root keeps it for environment matching (claudebg.go).
const botmuxPaneEnv = "BOTMUX_SESSION_ID"

// botmuxServiceFor resolves the active engines-extra BotMux port. It is a package variable so node tests can substitute
// a fake without importing the optional module (the core never imports internal/modules).
var botmuxServiceFor = func() (engineport.Botmux, bool) {
	return engineport.GetBotmux(nodeModules())
}

// botmuxBin resolves the installed botmux CLI ("" when absent). Production backs it with the module's FindBin through
// the port; tests replace the variable to simulate an installed or absent CLI.
var botmuxBin = func() string {
	if b, ok := botmuxServiceFor(); ok {
		return b.FindBin()
	}
	return ""
}

// newBotmux builds a BotMux host through the port.
func newBotmux(bin string, logf func(format string, args ...any)) host.Host {
	b, ok := botmuxServiceFor()
	if !ok {
		return nil
	}
	return b.OpenHost(bin, logf)
}

// botmuxOwnerRefusalKind and botmuxDaemonDown classify the module's typed delivery errors through the port.
func botmuxOwnerRefusalKind(err error) (string, bool) {
	b, ok := botmuxServiceFor()
	if !ok {
		return "", false
	}
	return b.OwnerRefusalKind(err)
}

func botmuxDaemonDown(err error) (app, why string, ok bool) {
	b, ok := botmuxServiceFor()
	if !ok {
		return "", "", false
	}
	return b.DaemonDown(err)
}

// botmuxHost returns the registered BotMux host as the strong port, or nil when it is absent or a test fake that does
// not implement the port.
func (n *Node) botmuxHost() engineport.BotmuxHost {
	h, _ := n.hosts.Get(host.Botmux).(engineport.BotmuxHost)
	return h
}

// nodeHosts are the hosts a node drives: its engine's, and botmux's when botmux is installed and wanted (useBotmux).
func nodeHosts(engine string, botmux bool, logf func(format string, args ...any)) []host.Host {
	return nodeHostsFor(proto.EngineHostsOf(engine), botmux, logf)
}

// nodeHostsFor are a set's hosts, and botmux's as for nodeHosts.
func nodeHostsFor(c proto.EngineChoice, botmux bool, logf func(format string, args ...any)) []host.Host {
	hs := engineHostsFor(c, logf)
	// tmux is not an engine to choose: it lists nothing and opens nothing. It is how a pane a Claude Code waits in is
	// read and answered (#2562), so it is always there, next to whichever engine the machine chose.
	hs = append(hs, termhost.NewTmuxHost(tmux.Client{}))
	if !botmux {
		return hs
	}
	if bin := botmuxBin(); bin != "" {
		if h := newBotmux(bin, logf); h != nil {
			hs = append(hs, h)
		}
	}
	return hs
}

// useBotmux lists this machine's botmux sessions, or stops (hub.json machines[].botmux): the hub's word in
// node.configure, or on as before when the hub lists sessions without having said (fallback: a hub older than the
// setting). Until one of them, botmux is not a host, so a machine turned off never runs botmux at all, not even while
// the node starts (and no list goes to the hub meanwhile: botmuxPending). Off, botmux is no host: no new `botmux
// observe`, no `botmux dashboard current` (one observe under way finishes, its answer dropped), and its sessions are
// out of the next list pushed, within a second; on, they come with the next refresh. The hub's word beats a fallback.
func (n *Node) useBotmux(on, fallback bool) {
	n.eng.mu.Lock()
	if n.eng.botmux != nil && (fallback || *n.eng.botmux == on) {
		n.eng.mu.Unlock()
		return
	}
	n.eng.botmux = &on
	n.eng.botmuxSaid.Store(true)
	// The engine's hosts stay as they are (their watchers hold them); only botmux comes or goes.
	all := n.hosts.All()
	hs := slices.DeleteFunc(slices.Clone(all), func(h host.Host) bool { return h.Kind() == host.Botmux })
	removed := !on && len(hs) < len(all)
	switch bin := botmuxBin(); {
	case on && len(hs) < len(all): // registered already
	case on && bin != "":
		if h := newBotmux(bin, n.logf); h != nil {
			n.hosts.Set(append(hs, h)...)
		}
		n.syncBotmuxOwner()
	case removed:
		n.hosts.Set(hs...)
	}
	n.eng.mu.Unlock()
	if !removed {
		return
	}
	// Its sessions go now, not when the hosts next answer: a refresh nobody answers (herdr not running) keeps the
	// agents as they were. A refresh still asking botmux drops its answer (refreshHosts), so they do not come back.
	resolved := n.resolveCodexRows(nil)
	n.panes.RemoveBotmux(n.sweepingGrants(resolved))
	n.inventory.BumpGeneration(&n.outsideListGen)
}

// botmuxPending: botmux is installed and the hub has not said yet whether its sessions are listed. No list goes to
// the hub until it has (publish): one without botmux's sessions would take them off the hub's list for the seconds
// before the word (node.info comes first), and their coming back would read as new turns. The hub lists the sessions
// right after its word.
func (n *Node) botmuxPending() bool {
	return !n.eng.botmuxSaid.Load() && botmuxBin() != ""
}

// setBotmuxOwner keeps the id the hub handed and gives it to the botmux host. Anything that is not a union_id clears
// it: a send never speaks for an id the node cannot vouch for.
func (n *Node) setBotmuxOwner(raw string) {
	id, ok := proto.ParseBotmuxOwnerUnionID(raw)
	if !ok {
		n.logf("botmux: ignoring a BotMux Owner Union ID that is not a union_id")
	}
	n.eng.mu.Lock()
	n.eng.botmuxOwner = id
	n.syncBotmuxOwner()
	n.eng.mu.Unlock()
}

// syncBotmuxOwner gives the botmux host the id kept (after the hosts are replaced, as syncHerdrHostBlocked). n.eng.mu
// is held.
func (n *Node) syncBotmuxOwner() {
	if n.hosts == nil {
		return
	}
	if h := n.botmuxHost(); h != nil {
		h.SetOwner(n.eng.botmuxOwner)
	}
}

// Settings' suggestions for the BotMux Owner Union ID, read-only (proto.MethodBotmuxOwnerCandidates).
func init() { nodeRPC(proto.MethodBotmuxOwnerCandidates, (*Node).botmuxOwnerSuggestions) }

// botmuxOwnerSuggestions answers botmux.owner_candidates: what this computer's bots.json names, none without botmux or
// the optional module.
func (n *Node) botmuxOwnerSuggestions(context.Context, struct{}) (proto.BotmuxOwnerCandidates, error) {
	empty := proto.BotmuxOwnerCandidates{Candidates: []proto.BotmuxOwnerCandidate{}}
	if botmuxBin() == "" {
		return empty, nil
	}
	b, ok := botmuxServiceFor()
	if !ok {
		return empty, nil
	}
	return b.OwnerCandidates(), nil
}

// botmuxThreads finds the thread of each Codex and compatible variants session botmux lists (pane → the session id the
// node keys it on). botmux does not report it (it keeps the CLI's own id in its store), but it opens every prompt it
// hands these CLIs with <session_id>botmux id</session_id>, so the rollout whose head carries the session's id is its
// thread — the bridge botmux uses itself (Codex's history.jsonl, the compatible CLI's threads table: both say what the
// rollouts say). Only rollouts in the session's working directory are read, each head once; of several (a fork copies
// the head) the most recently written. A session whose rollout is not found (none yet, or a CODEX_HOME / TRAE_HOME of
// its own that this node does not know) is not listed.
func (n *Node) botmuxThreads(agents []host.Agent) map[string]string {
	out := cursor.BotmuxThreads(agents)
	for _, kind := range []string{"codex", traexAgent} {
		cwds := map[string]bool{}
		var mine []host.Agent
		for _, a := range agents {
			if a.Agent == kind && a.Cwd != "" && host.ParsePane(a.PaneID).Kind == host.Botmux {
				mine = append(mine, a)
				cwds[filepath.Clean(a.Cwd)] = true
			}
		}
		if len(mine) == 0 {
			continue
		}
		homes := []string{n.traexHome()}
		if kind == "codex" {
			homes = n.botmuxCodexHomes()
		}
		type hit struct {
			home, thread string
			at           time.Time
		}
		best := map[string]hit{} // botmux id → its newest rollout
		var pass *rolloutRound
		var deadline time.Time
		if kind == "codex" && n.codices != nil {
			pass = newListRound().rollouts
			pass.readHomesOf(n)
			deadline = time.Now().Add(n.codexHomeListBudget())
		}
		for _, home := range homes {
			var list []codexRollout
			if kind == "codex" && n.codices != nil {
				ok, absent, failure := n.codexHomeStatusWithFailure(home, deadline)
				if !ok || absent {
					if absent {
						failure = failure.WithReason(codexhome.ReasonAbsent)
					}
					pass.markHomeUnavailable(home, failure)
					continue
				}
				list, ok = rolloutsIn(home, pass)
				// The newest matching rollout determines pane identity. A refresh
				// may still discover a newer match for the same botmux session.
				if !ok || pass.refreshingRollouts(home) {
					continue
				}
			} else {
				list = rollouts(home)
			}
			for _, r := range list {
				if r.sub || r.cwd == "" || !cwds[filepath.Clean(r.cwd)] {
					continue
				}
				for _, id := range transcript.BotmuxIDsIn(r.path) {
					if h, ok := best[id]; !ok || r.mtime.After(h.at) {
						best[id] = hit{home, r.id, r.mtime}
					}
				}
			}
		}
		for _, a := range mine {
			h, ok := best[strings.ToLower(host.ParsePane(a.PaneID).ID)]
			if !ok {
				continue
			}
			id := h.thread
			if kind == "codex" {
				id = n.codexPublicID(h.home, id)
			}
			out[a.PaneID] = id
		}
	}
	return out
}

// botmuxCodexHomes are the Codex homes this node reads (codex_registry.go), ~/.codex among them.
func (n *Node) botmuxCodexHomes() []string {
	if n.codices == nil {
		return []string{n.codexHome()}
	}
	var homes []string
	for _, h := range append(n.codexInventory().Homes, n.codexHome()) {
		if h = canonicalCodexHome(h, n.home); h != "" && !slices.Contains(homes, h) {
			homes = append(homes, h)
		}
	}
	return homes
}

// botmuxSessionID identifies a BotMux transcript and reports whether its session can be refreshed.
func (n *Node) botmuxSessionID(sessionID string) (id string, live bool) {
	v := n.panes.View()
	agent, listed := v.AgentOK(sessionID)
	pane := agent.PaneID
	if !listed {
		pane = v.LastPane(sessionID)
	}
	if ref := host.ParsePane(pane); ref.Kind == host.Botmux {
		return ref.ID, listed && agent.AgentStatus != proto.StatusOffline
	}
	return "", false
}

// applyBotmuxTurns decorates BotMux wrapper items and overlays structured BotMux turn records for a BotMux session.
// Non-BotMux sessions return items untouched with no decoration and no network calls.
func (n *Node) applyBotmuxTurns(ctx context.Context, sessionID string, f *transcript.File, items []proto.Item, afterSeq bool) []proto.Item {
	ctx, cancel := context.WithTimeout(ctx, botmuxTurnsReadTimeout)
	defer cancel()
	return n.applyBotmux(ctx, sessionID, f, items, false, afterSeq)
}

// applyBotmuxTurnsCached is the non-blocking variant for live pushItems: it uses only cached structured turns
// and triggers a bounded asynchronous refresh without holding up the session push lock.
func (n *Node) applyBotmuxTurnsCached(sessionID string, f *transcript.File, items []proto.Item) []proto.Item {
	return n.applyBotmux(context.Background(), sessionID, f, items, true, true)
}

func (n *Node) applyBotmux(ctx context.Context, sessionID string, f *transcript.File, items []proto.Item, cacheOnly, replacePrefix bool) []proto.Item {
	if len(items) == 0 {
		return items
	}
	bmxSID, live := n.botmuxSessionID(sessionID)
	if bmxSID == "" {
		return items
	}
	var turns []transcript.BotmuxTurn
	if h := n.botmuxHost(); h != nil {
		if cacheOnly || !live {
			turns = h.CachedSessionTurns(bmxSID)
		} else {
			turns, _ = h.SessionTurns(ctx, bmxSID)
		}
	}
	var prefix, suffix []proto.Item
	if f != nil {
		prefix, suffix = f.TurnWindow(items[0].Seq, items[len(items)-1].Seq)
	}
	transcriptID := n.botmuxTranscriptID(sessionID)
	if cacheOnly {
		suffix = nil
	}
	if len(prefix) > 0 || len(suffix) > 0 {
		combined := make([]proto.Item, 0, len(prefix)+len(items)+len(suffix))
		combined = append(combined, prefix...)
		combined = append(combined, items...)
		combined = append(combined, suffix...)
		combined = decorateBotmuxTurns(combined, turns, transcriptID)
		if replacePrefix && len(prefix) > 0 && slices.ContainsFunc(items, func(item proto.Item) bool {
			return item.Kind == proto.KindToolResult
		}) {
			before := decorateBotmuxTurns(prefix, turns, transcriptID)
			changed := botmuxChangedItems(before, combined)
			for index, item := range changed {
				if item.Seq >= items[0].Seq {
					changed = changed[:index]
					break
				}
			}
			if cacheOnly {
				changed = f.WithImages(changed)
			}
			return append(changed, combined[len(prefix):len(prefix)+len(items)]...)
		}
		return combined[len(prefix) : len(prefix)+len(items)]
	}
	return decorateBotmuxTurns(items, turns, transcriptID)
}

func (n *Node) botmuxTranscriptID(sessionID string) string {
	if source, ok := n.codexSource(sessionID); ok {
		return source.thread
	}
	return sessionID
}

func decorateBotmuxTurns(items []proto.Item, turns []transcript.BotmuxTurn, transcriptID string) []proto.Item {
	return transcript.ApplyBotmuxTurns(transcript.DecorateBotmux(items), turns, transcriptID)
}

func (n *Node) refreshWatchedBotmux(w *watch) {
	if w == nil || w.ctx == nil || w.ctx.Err() != nil || n.peer == nil {
		return
	}
	bmxSID, live := n.botmuxSessionID(w.id)
	if !live || bmxSID == "" {
		return
	}
	h := n.botmuxHost()
	if h == nil {
		return
	}
	h.RefreshSessionTurnsAsync(w.ctx, bmxSID, func(previous []transcript.BotmuxTurn) {
		mu := n.pushLock(w.id)
		mu.Lock()
		defer mu.Unlock()
		n.mu.Lock()
		watched := n.watchBook.ActiveValue(w.id) == w
		n.mu.Unlock()
		current, live := n.botmuxSessionID(w.id)
		if !watched || w.ctx.Err() != nil || !live || current != bmxSID {
			return
		}
		items, history := w.f.LoadedItems()
		transcriptID := n.botmuxTranscriptID(w.id)
		before := decorateBotmuxTurns(items, previous, transcriptID)
		after := decorateBotmuxTurns(items, h.CachedSessionTurns(bmxSID), transcriptID)
		changed := botmuxChangedItems(before, after)
		if len(changed) > 0 {
			agentusage.AgentUsage(w.f, changed)
			changed = n.echoed(w.id, w.f, w.f.WithImages(changed))
			_ = n.peer.Notify("session.items", map[string]any{
				"session_id": w.id, "items": changed, "history": history,
			})
		}
	})
}

// When an updated reply was folded, resend the entire run so replacing the fold preserves its other items.
func botmuxChangedItems(before, after []proto.Item) []proto.Item {
	changed := make([]bool, len(after))
	hasChanges := false
	for index := range before {
		if !reflect.DeepEqual(before[index].Botmux, after[index].Botmux) {
			changed[index] = true
			hasChanges = true
		}
	}
	if !hasChanges {
		return nil
	}
	var out []proto.Item
	index := 0
	for _, item := range transcript.FoldWork(after) {
		end := index + 1
		if item.Fold != nil {
			end = index + item.Fold.Items
		}
		if slices.Contains(changed[index:end], true) {
			out = append(out, after[index:end]...)
		}
		index = end
	}
	return out
}

// botmuxTurnsReadTimeout bounds the synchronous structured-turn read on the transcript path; it lives with the node
// wiring because the timeout wraps a Node-side transcript read.
const botmuxTurnsReadTimeout = 200 * time.Millisecond
