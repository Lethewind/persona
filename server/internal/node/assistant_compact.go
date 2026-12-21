package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/compactbeforeinput"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// The user compacting an assistant conversation (docs/assistant/assistant.md "Manual compaction"): /compact to claude, the way an idle
// one is compacted (compactIdle), or thread/compact/start to Codex. Where it is at goes in the session state
// (session.compaction): the apps show it, and one that a node restart cut off is not left running.

const assistantCompactTimeout = 10 * time.Minute

// takeWarmOverflowHeal atomically claims p for the warm overflow heal after the (potentially slow) whole-transcript
// scan. The entry checks read busy/compacting/taskCount once before the scan; while the JSONL is scanned the output
// reader can advance a queued message, start a turn or add a background task. Under n.mu and p.mu it re-verifies
// that p is still the conversation's registered live process and that workingLocked is false (no turn, background
// task, compaction, or delivered message Claude has not finished with), then removes it from the process map with
// the same atomic removal as takeAssistantLocked. It returns false with p left registered and running when the
// process was replaced/exited or gained work during the scan; the caller then skips the kill and keeps the ordinary
// in-place compaction path, so a message already delivered to the process is never lost to a strong kill (#24951
// review).
func (n *Node) takeWarmOverflowHeal(id string, p *assistantProc) (taken *assistantProc, claimed bool) {
	if p != nil && p.agent == "claude" && n.hasRunningSubagent(id) {
		return nil, false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	defer func() { n.retireAuthority(claimed, taken, false) }() // after p's unlock defer: n->k (#33387)
	p.mu.Lock()
	defer p.mu.Unlock()
	if n.processes.Session(id) != p || !p.alive() || p.workingLocked() {
		return nil, false
	}
	return n.takeAssistantLocked(id), true // named taken/claimed reach the retire defer after p unlock
}

// assistantCompact starts compacting conversation id, resuming its process when it is not running; with onlyRunning
// (the hub compacting a meeting's room, #8253) it refuses not_running instead: a process that exited since the hub saw it
// running is never started only to be compacted.
func (n *Node) assistantCompact(ctx context.Context, id string, onlyRunning bool, origin ...string) (compactErr error) {
	if n.runtimeAssistant(id) {
		return n.assistantCompactRuntime(ctx, id, onlyRunning, origin...)
	}
	if !validID(id) {
		return errors.New("invalid session id")
	}
	if saved, ok := n.state.get(id); ok && proto.IsExternalLauncher(saved.Launcher) {
		var finish func()
		ctx, finish = n.beginExternalStartup(ctx, id)
		defer finish()
	}
	defer n.assistantExec().Life().Take(id)() // not while a send or a restore has this conversation's process (model_restore.go)
	// As in assistantSend, a start after pruning the only, refused turn counts as starting only while it can still come up.
	drop := func() {}
	defer func() {
		if compactErr != nil {
			drop()
		}
	}()
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if err := n.checkLiveAssistantDir(p); err != nil {
		return err
	}
	if p.cacheWarmTripped() {
		if !n.recycleTrippedCacheWarm(p) {
			return cacheWarmBusy(ctx)
		}
		p = nil
	}
	// warmOverflowHealed marks that the warm process was intentionally stopped to heal a trailing context-overflow
	// transcript; the cold-start branch below must run even when the caller asked only for a running process
	// (only_running, the hub's meeting-room compaction, #8253), because the process WAS running and is gone by design.
	warmOverflowHealed := false
	if p != nil && p.alive() {
		p.mu.Lock()
		busy, compacting := p.busy, p.compacting
		taskCount := len(p.tasks)
		agentKind := p.agent
		p.mu.Unlock()
		switch {
		case compacting:
			return refusal(assistantwire.CodeConversationCompacting, "正在压缩", nil)
		case busy:
			return refusal("busy", "正在回答，等这一轮结束再压缩", nil)
		}
		// A warm idle Claude process still holds the poisoned context-overflow turn in memory, and the transcript may
		// end on the synthetic overflow entry plus a failed local /compact tail (#24951). Stop that process with the
		// same machinery as the send-path refusal heal, forget its task inventory and snapshot watermark, and fall
		// through to the cold-start branch, which prunes the transcript and starts /compact on clean history. A
		// process with background tasks is left alone (its tasks would go with it); non-Claude agents, a session open
		// in a genuinely external Claude client and clean/other-error transcripts keep the ordinary in-place
		// compaction. The open-elsewhere check excludes this node's own warm process tree, whose sessions/<pid>.json
		// lock would otherwise self-match and silently skip the heal.
		if agentKind == "claude" && taskCount == 0 {
			if _, _, openElsewhere := n.claudeOpenElsewhereExcept(id, warmAssistantOwnedPids(p)...); !openElsewhere &&
				n.transcriptHasTrailingClaudeContextOverflow(id) {
				// The scan above read the whole transcript without p.mu; re-check the process state atomically
				// before the kill so a queued/delivered message or a turn that started during the scan keeps its
				// process. On a failed claim the process stays registered and the ordinary in-place /compact below
				// runs (the same rule as the task-bearing and busy guards).
				held, claimed := n.takeWarmOverflowHeal(id, p)
				if claimed {
					stopAndWait([]*assistantProc{held})
					n.rememberTasks(id, nil)
					n.mu.Lock()
					delete(n.ctxSent, id) // a fresh process takes the whole snapshot
					n.mu.Unlock()
					p = nil
					warmOverflowHealed = true
				} else {
					p.mu.Lock()
					nowCompacting := p.compacting || p.manual
					nowBusy := p.busy
					p.mu.Unlock()
					switch {
					case nowCompacting:
						return refusal(assistantwire.CodeConversationCompacting, "正在压缩", nil)
					case nowBusy:
						return refusal("busy", "正在回答，等这一轮结束再压缩", nil)
					}
					// A background task or a held queued message appeared during the scan: do not kill the
					// process; fall through to compactAssistantProc's in-place /compact.
				}
			}
		}
	}
	if p == nil || !p.alive() {
		if onlyRunning && !warmOverflowHealed {
			return refusal("not_running", "这个对话的进程没有在运行，不为压缩启动它", nil)
		}
		if n.transcriptPath(id) == "" {
			return refusal("gone", "这个对话的记录已经不在了", nil)
		}
		if err := n.awaitStateLoaded(ctx); err != nil {
			return err
		}
		st, _ := n.state.get(id)
		isGuest, isRoom, guestKind, guestTools, infoCwd := n.guestSessionInfo(id, st.Cwd)
		if isGuest && checkGuestToolsForKind(guestKind, guestTools) != nil {
			if isRoom {
				return errRoomRecord
			}
			return errGuestAgent
		}
		launcher, cwd := st.Launcher, st.Cwd
		if isGuest {
			cwd = cmp.Or(strings.TrimSpace(cwd), strings.TrimSpace(infoCwd))
			if err := n.checkGuestCwd(isRoom, cwd); err != nil {
				return err
			}
		}
		if launcher == "" {
			launcher = cmp.Or(n.conversationAgent(id), "claude")
		}
		var agentKind string
		if !proto.IsExternalLauncher(launcher) {
			if err := n.ensureManaged(ctx, launcher); err != nil {
				return err
			}
			var err error
			agentKind, err = n.assistantAgent(ctx, launcher)
			if err != nil {
				return err
			}
			n.cancelAssistantRecovery(id)
			if held := n.takeAssistant(id); held != nil {
				stopAndWait([]*assistantProc{held})
			}
		}
		var err error
		// A guest (a meeting's room too) starts as on any resume: spawnClaude reads its tools and kind from its record
		// (no built-in tools, strict MCP config, project setting sources, its own settings and profile), and
		// spawnAssistant refuses one whose launcher runs another agent by now.
		execution := modelExecution{Source: st.ModelSource, Model: st.Model, Effort: st.ModelEffort, UseEffort: st.ModelFingerprint != "", Fingerprint: st.ModelFingerprint, IsMain: st.IsMain, MainCompactWindow: st.MainCompactWindow, ConfigDir: st.ConfigDir, SupervisionInstructions: st.SupervisionInstructions, SupervisionRole: st.SupervisionRole, StyleInstructions: st.StyleInstructions, Origin: st.Origin, OriginKnown: st.OriginKnown, FollowsSetting: st.FollowsSetting, PersistedModel: st.Model != "" && !isGuest}
		resolved, current, answered := n.assistantModelDecision(ctx, id)
		execution.IsMain = n.startsAsMain(id, execution.IsMain, current, answered)
		if current.OriginKnown {
			execution.Origin, execution.OriginKnown = current.Origin, true
		}
		if !isGuest && !execution.OriginKnown {
			// Cold compaction spawns directly rather than passing through assistantSend. Apply the same fail-closed
			// boundary: a successful empty model answer and an older hub are not ordinary-origin attestations.
			return errAssistantOriginUnknown
		}
		if proto.IsExternalLauncher(launcher) {
			if resolved != launcher || current.External == nil {
				return externalRefusal(ctx, "adapter_scope_required")
			}
			// Refresh execution authority, not the conversation's saved profile or unresolved policy.
			execution.Model, execution.Effort = current.Model, current.Effort
			execution.UseEffort, execution.Fingerprint = current.UseEffort, current.Fingerprint
			execution.Runtime, execution.IsMain, execution.External = current.Runtime, current.IsMain, current.External
			execution.MainCompactWindow = n.mainWindowOn(launcher, current.MainCompactWindow)
			if err := n.checkExternalAssistant(ctx, id, launcher, execution, false); err != nil {
				return err
			}
			agentKind, err = n.assistantAgent(ctx, launcher)
			if err != nil {
				return err
			}
			n.cancelAssistantRecovery(id)
			if held := n.takeAssistant(id); held != nil {
				stopAndWait([]*assistantProc{held})
			}
		} else {
			if execution.PersistedModel && execution.Model != "" {
				n.sanitizePersistedModel(ctx, id, launcher, st, &execution, false, st.IsMain || st.FollowsSetting, "")
			}
			if execution.Effort != "" && validModesFor(agentKind, "", execution.Effort) != nil {
				execution.Effort = ""
			}
			if agentKind == "claude" && !isGuest && current.MainCompactWindow > 0 {
				// An older or unavailable hub leaves the saved window in effect.
				execution.MainCompactWindow = n.mainWindowOn(launcher, current.MainCompactWindow)
			}
		}
		if agentKind == "codex" {
			if cwd, err = n.codexAssistantResumeDir(id, st); err != nil {
				return err
			}
		} else if isGuest {
			if err := n.checkGuestCwd(isRoom, cwd); err != nil {
				return err
			}
		} else if cwd == "" {
			cwd = n.assistantFallbackDir()
		}
		if current.SupervisionResolved {
			execution.SupervisionInstructions = current.SupervisionInstructions
		}
		if current.SupervisionRoleResolved {
			execution.SupervisionRole = current.SupervisionRole
		}
		// The manager's current tone card, when it says one (absent: the card the conversation ran with); never a
		// guest's. The compacted conversation starts on it, so a card survives a compaction and a new one lands there.
		if current.StyleResolved {
			execution.StyleInstructions = current.StyleInstructions
		}
		if isGuest {
			execution.StyleInstructions = ""
		}
		// It starts as a send would: in interactive Claude Code while the setting is on (#10058; tuiWanted leaves guests
		// and plan mode in print mode), so neither the compaction nor the next message runs a process of the other kind.
		execution.Interactive = current.Interactive
		// The manager's current refresh role, read afresh (#12786): a main or lead conversation compacted cold
		// starts with its proxy again (a new, empty one: the compacted prefix is captured anew), anything else
		// without one.
		execution.CacheKeepalive = current.CacheKeepalive
		if proto.IsExternalLauncher(launcher) {
			execution.StartupContext = ctx
		}
		if st.Origin != execution.Origin || st.OriginKnown != execution.OriginKnown {
			// Tool selection reads session state during spawn. Record the explicit decision before the process can start.
			n.state.updateOrCreate(id, sessionState{Launcher: launcher, Cwd: cwd}, func(v *sessionState) bool {
				v.Origin, v.OriginKnown = execution.Origin, execution.OriginKnown
				v.Cwd = cmp.Or(v.Cwd, cwd)
				return true
			})
		}
		// A trailing refused turn is no context the compaction would summarize: it is cut, and a session left with no
		// file by that starts under the id rather than resuming nothing.
		if agentKind == "claude" {
			if pruned, clean := n.healClaudeRefusalTranscript(id); pruned && !clean {
				drop = n.startsBegun.begin(id, n.startWait()) // started again right below: an empty chat meanwhile
			}
			// A trailing context-overflow turn (the synthetic overflow entry plus the failed local /compact tail) is
			// cut next; the two signatures are distinct. With a clean turn left the cold start below runs /compact on
			// the repaired history. If the very first turn overflowed there is no clean history to summarize: settle
			// the compaction as done through the normal completion path and start no Claude process that would only
			// fail with "conversation too short" (#24951). The .overflow.bak backup stays on disk.
			if overflowPruned, overflowClean := n.healClaudeContextOverflowTranscript(id); overflowPruned && !overflowClean {
				n.completeHealedOverflowCompact(id, origin)
				return nil
			}
		}
		if p, err = n.spawnAssistant(id, cwd, launcher, agentKind == "codex" || n.transcriptPath(id) != "", false, execution); err != nil {
			return err
		}
		if st.SupervisionInstructions != execution.SupervisionInstructions || st.SupervisionRole != execution.SupervisionRole ||
			st.StyleInstructions != execution.StyleInstructions {
			n.state.updateOrCreate(id, sessionState{Launcher: launcher, Cwd: cwd}, func(v *sessionState) bool {
				v.SupervisionInstructions = execution.SupervisionInstructions
				v.SupervisionRole = execution.SupervisionRole
				v.StyleInstructions = execution.StyleInstructions
				v.Cwd = cmp.Or(v.Cwd, cwd)
				return true
			})
		}
	}
	if proto.IsExternalLauncher(p.launcher) && ctx.Err() != nil {
		return externalAdapterError(ctx, ctx.Err())
	}
	if err := n.checkLiveAssistantDir(p); err != nil {
		return err
	}
	if err := n.compactAssistantProc(ctx, p, time.Now().UTC(), origin...); err != nil {
		return err
	}
	return finishExternalStartup(ctx)
}

// startsAsMain reports whether a start the manager may not decide for (a cold compaction, lost-task recovery) starts
// conversation id as the main conversation. The manager's own answer (one with origin_known) decides, and its word
// that the conversation is not the main one forgets what is kept for it. Without one (no answer, or an empty one such
// as a refusal's), the stored state's mark, or a write boundary kept for its replacement (launchWritePolicy), which
// only the main conversation's process leaves, in memory or in the record of protected starts
// (write_boundary_starts.go), says it is: otherwise the start would leave the main conversation's write boundary out.
func (n *Node) startsAsMain(id string, stored bool, current modelExecution, answered bool) bool {
	if answered && current.OriginKnown { // the manager's own answer goes first, over a stored mark
		if !current.IsMain {
			n.forgetWriteLaunchKept(id)
		}
		return current.IsMain
	}
	return stored || current.IsMain || n.hasWriteLaunchKept(id)
}

// compactAssistantProc starts an in-place compaction while assistantLife is held.
// Both the user's request and idle-aware delivery use the same completion reporting.
func (n *Node) compactAssistantProc(ctx context.Context, p *assistantProc, startedAt time.Time, origin ...string) error {
	id := p.id
	if len(origin) > 0 && origin[0] == "auto" {
		n.beginAutomaticCompact(id)
	}
	n.forgetCacheWarm(id)
	p.mu.Lock()
	p.compacting, p.compacted, p.manual = true, true, true
	p.compactLang, p.compactCanceled = i18n.From(ctx), false
	p.compactionStartedAt = startedAt
	p.lastActive = startedAt
	p.mu.Unlock()
	n.setCompaction(id, p.cwd, &proto.Compaction{State: proto.CompactionRunning, StartedAt: startedAt})
	var err error
	if p.cx != nil {
		err = p.cx.compact(ctx)
	} else {
		line, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": n.assistantCompactCommand(id)}})
		err = p.write(line)
	}
	if err != nil {
		p.mu.Lock()
		p.compacting, p.manual = false, false
		p.compactionStartedAt = time.Time{}
		p.mu.Unlock()
		n.compactionEnded(id, "没能开始压缩："+err.Error())
		return err
	}
	n.logger.Printf("assistant %s: compacting in place", short(id))
	return nil
}

// explicitCompactBeforeInput adapts compactbeforeinput.RunExplicit; the A2A short-deadline marker is node-private.
func (n *Node) explicitCompactBeforeInput(ctx context.Context, p *assistantProc, text string, images []proto.Image) (bool, error) {
	if _, a2a := ctx.Value(a2aIdleKey{}).(bool); a2a {
		return false, nil
	}
	return compactbeforeinput.RunExplicit(ctx, &compactGate{n: n, p: p}, compactbeforeinput.NewRequest(p.id, text, images))
}

// compactGate adapts *Node/*assistantProc to compactbeforeinput.Gate; reads keep the p.mu -> p.cx.mu order.
type compactGate struct {
	n *Node
	p *assistantProc
}

func (g *compactGate) View() compactbeforeinput.View {
	p := g.p
	p.mu.Lock()
	v := compactbeforeinput.NewView(p.agent).WithContext(p.context, p.declaredWindow).
		WithProcess(p.busy, p.compacting, p.manual, p.releaseCompaction, slices.ContainsFunc(p.written, p.holdsLocked))
	if p.cx != nil {
		p.cx.mu.Lock()
		v = v.WithTurn(p.cx.turnID, len(p.cx.asks))
		p.cx.mu.Unlock()
	}
	p.mu.Unlock()
	return v
}

func (g *compactGate) Compacting() bool {
	g.p.mu.Lock()
	defer g.p.mu.Unlock()
	return g.p.compacting
}

func (g *compactGate) Exited() <-chan struct{}          { return g.p.exited }
func (g *compactGate) Logf(format string, args ...any)  { g.n.logf(format, args...) }
func (g *compactGate) ShortID(id string) string         { return short(id) }
func (g *compactGate) ContextUse(id string) (int, int)  { return g.n.contextUse(id) }
func (g *compactGate) CompactionTimeout() time.Duration { return assistantCompactTimeout }
func (g *compactGate) IdleWait() time.Duration          { return g.n.idleCompactWait }
func (g *compactGate) StartCompaction(ctx context.Context, at time.Time, origin string) error {
	return g.n.compactAssistantProc(ctx, g.p, at, origin)
}
func (g *compactGate) Refusal(code, message string, data map[string]any) error {
	return refusal(code, message, data)
}
func (g *compactGate) CompactionOf(id string) *proto.Compaction {
	st, _ := g.n.state.get(id)
	return st.Compaction
}
func (g *compactGate) RecordIdleContext(id string, tokens int) {
	g.n.recordIdleCompactionContext(id, tokens)
}
func (g *compactGate) ClaimIdleAttempt(id string, policy *assistantwire.IdleCompaction, now time.Time) bool {
	return g.n.claimIdleCompactionAttempt(id, policy, now)
}

// setCompaction records where the user's compaction is at and pushes the session list.
func (n *Node) setCompaction(id, cwd string, c *proto.Compaction) {
	n.state.updateOrCreate(id, sessionState{Cwd: cwd}, func(st *sessionState) bool {
		st.Compaction = c
		st.Cwd = cmp.Or(st.Cwd, cwd)
		return true
	})
	n.notifySessions()
}

// compactDoneSnapshotTTL is how long a fileless settled compaction keeps being published as a session row. The
// Web compact-and-resend waiter times out after five minutes; the window also covers a hub/client reconnect and
// the next list polls. A real process or transcript row for the id supersedes the snapshot immediately.
const compactDoneSnapshotTTL = 30 * time.Minute

// compactDoneSnapshot is a recently settled compaction for an assistant conversation that currently has neither
// a live process nor a transcript file (the first-turn context-overflow heal removed the only JSONL). It carries
// the row identity the list needs; the Compaction=Done record itself is attached from n.state by decorateIn.
type compactDoneSnapshot struct {
	at  time.Time
	cwd string
}

// rememberCompactDoneSnapshot records the fileless done state for id so the next session list publishes a row
// carrying Compaction=Done even though no process or JSONL exists for the conversation.
func (n *Node) rememberCompactDoneSnapshot(id, cwd string) {
	if id == "" {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.compactDoneSnapshots == nil {
		n.compactDoneSnapshots = map[string]compactDoneSnapshot{}
	}
	n.compactDoneSnapshots[id] = compactDoneSnapshot{at: time.Now().UTC(), cwd: cwd}
}

// compactDoneSnapshotRows returns the retained, unexpired snapshot rows (not yet decorated). Expired entries are
// dropped. The caller skips ids already covered by a real list row.
func (n *Node) compactDoneSnapshotRows(now time.Time) []proto.Session {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []proto.Session
	for id, snap := range n.compactDoneSnapshots {
		if now.Sub(snap.at) > compactDoneSnapshotTTL {
			delete(n.compactDoneSnapshots, id)
			continue
		}
		out = append(out, proto.Session{
			SessionID: id,
			Agent:     "claude",
			Status:    proto.StatusIdle,
			Cwd:       snap.cwd,
			UpdatedAt: snap.at,
		})
	}
	return out
}

// completeHealedOverflowCompact settles a compaction whose trailing context-overflow turn was the conversation's
// only turn: the overflow prune backed up and removed the poisoned transcript, leaving no clean history for
// /compact to summarize, so spawning Claude would only fail with "Not enough messages to compact". It performs the
// same completion side effects as a successful compact_boundary: forget the context snapshot watermark and
// recovery/fallback caches (contextCompacted), close any automatic-compact bookkeeping when the request was auto,
// and record CompactionDone with a finish timestamp and push the session list. The .overflow.bak backup remains on
// disk as the recoverable copy. Because the conversation now has no process and no JSONL, a short-lived snapshot
// row keeps the Compaction=Done state in the published list so clients waiting for the compaction deterministically
// observe done and can resend the original message (#24951).
func (n *Node) completeHealedOverflowCompact(id string, origin []string) {
	n.contextCompacted(id)
	if len(origin) > 0 && origin[0] == "auto" {
		n.finishAutomaticCompact(id, true)
	}
	now := time.Now().UTC()
	var cwd string
	n.state.update(id, func(st *sessionState) bool {
		started := now
		if st.Compaction != nil && st.Compaction.State == proto.CompactionRunning && !st.Compaction.StartedAt.IsZero() {
			started = st.Compaction.StartedAt // keep the generation's start when a running record existed
		}
		st.Compaction = &proto.Compaction{State: proto.CompactionDone, StartedAt: started, FinishedAt: &now}
		cwd = st.Cwd
		return true
	})
	n.rememberCompactDoneSnapshot(id, cwd)
	n.notifySessions()
	n.logger.Printf("assistant %s: the only turn overflowed context; transcript healed and compaction settled as done", short(id))
}

// compactionEnded ends a running compaction: done with no failure, else failed with it.
func (n *Node) compactionEnded(id, failure string) {
	n.finishAutomaticCompact(id, failure == "")
	ended := false
	n.state.update(id, func(st *sessionState) bool {
		if st.Compaction == nil || st.Compaction.State != proto.CompactionRunning {
			return false
		}
		c := *st.Compaction
		now := time.Now().UTC()
		c.FinishedAt = &now
		c.State, c.Error = proto.CompactionDone, ""
		if failure != "" {
			c.State, c.Error = proto.CompactionFailed, failure
		}
		st.Compaction = &c
		ended = true
		return true
	})
	if !ended {
		return
	}
	if failure != "" {
		n.logger.Printf("assistant %s: compaction failed: %s", short(id), failure)
	}
	n.notifySessions()
}

// sweepCompactions fails the compactions whose process is gone: it exited, or the node restarted under them. It also
// ends a running record whose registered process is alive but no longer compacting: an owner send that needed a
// process restart mid-compaction (#21579) stops the compacting process and registers a replacement that carries none
// of the compaction flags or generation, so without this the record stays running forever and the manager keeps the
// conversation's auto-compaction in flight.
//
// A flag-cleared live process is not always an orphan: the stream completion readers clear the compaction flags
// under p.mu and only afterwards call compactionEnded to move the record out of Running, so a sweep tick can land in
// that completion window (#21590 review P2). The process stamps compactionStartedAt with the record's StartedAt
// generation when a compaction starts; the sweep therefore only fails a flag-free live process when its generation
// does not match the running record (a replacement process has the zero generation). A live process that still
// carries compaction flags owns the compaction outright and is left alone.
func (n *Node) sweepCompactions() {
	var lost []string
	n.state.mu.Lock()
	for id, st := range n.state.Sessions {
		if st.Compaction != nil && st.Compaction.State == proto.CompactionRunning {
			lost = append(lost, id)
		}
	}
	n.state.mu.Unlock()
	for _, id := range lost {
		st, ok := n.state.get(id)
		if !ok || st.Compaction == nil || st.Compaction.State != proto.CompactionRunning {
			continue // the completion reader finalized it while this sweep was running
		}
		recordStart := st.Compaction.StartedAt
		n.mu.Lock()
		p := n.processes.Session(id)
		n.mu.Unlock()
		switch {
		case p == nil || !p.alive():
			n.compactionEnded(id, "压缩时进程退出了，没有压完")
		case p.compactionInProgress():
			// The process still runs the compaction.
		case p.compactionGenerationMatches(recordStart):
			// Same generation as the record: the completion reader cleared the flags and is about to end the record.
		default:
			n.compactionEnded(id, "压缩进行中进程被重启，压缩没有完成")
		}
	}
}

// compactionInProgress reports whether the process is itself running a compaction: an idle compaction
// (p.compacting), an explicit /compact (p.manual, whose end is reported on the turn result/boundary), or the
// compaction before an idle release (p.releaseCompaction). Callers need not hold p.mu; the flags are
// read under the lock.
func (p *assistantProc) compactionInProgress() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.compacting || p.manual || p.releaseCompaction
}

// compactionGenerationMatches reports whether the process is the same generation that started the compaction record
// at startedAt. A zero process generation (a replacement process that never ran a compaction) never matches a real
// record start.
func (p *assistantProc) compactionGenerationMatches(startedAt time.Time) bool {
	if startedAt.IsZero() {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.compactionStartedAt.IsZero() && p.compactionStartedAt.Equal(startedAt)
}

// claudeCompactionCanceled is the local command source emitted in stream-json by Claude Code 2.1.326 and 2.1.329.
const claudeCompactionCanceled = assistant.CompactCanceledMarker

// compactFailure describes a /compact that ended without a boundary.
func compactFailure(lang i18n.Lang, canceled, isError bool, result string, details ...string) string {
	return assistant.CompactFailure(lang, canceled, isError, result, details...)
}

// ---- what a new main conversation is told about the old one ----

const handoffPageLimit = 400

// HandoffTurn is the wire representation of a recent message. The node-free
// shape and projection live in sessionexec/assistant.
type HandoffTurn = assistant.HandoffTurn

func recentTurns(items []proto.Item, after int, skipBackground bool) []HandoffTurn {
	return assistant.RecentTurns(items, after, skipBackground)
}

// Handoff is what assistant.handoff reads from a conversation: its latest compaction summary ("" when it was never
// compacted) and the messages after it, the newest last.
type Handoff = assistant.Handoff

// handoffReference resolves a local file without reading its contents, even when the manager already has a summary.
func (n *Node) handoffReference(id string) (string, string) {
	id = n.resolveSessionAlias("assistant.handoff", id)
	native := id
	var path string
	if conv := n.agyHandoffConversation(id); conv != "" {
		native = conv
		if localAgyCompactionRuntime(n.runtimes.ownerOf(id)) {
			path = n.agyTranscriptFilePath(conv)
			if !n.scopedTranscriptAllows(path) {
				path = ""
			}
		}
	} else {
		if src, ok := n.codexSource(id); ok && src.thread != "" {
			native = src.thread
		} else if alias := n.runtimes.transcriptOf(id); alias != "" {
			native = alias
		} else if runtimeSessionID(id) {
			if thread := n.runtimeCodexThreadOf(id); thread != "" {
				native, id = thread, thread
			}
		}
		if validID(native) || runtimeSessionID(id) {
			path = n.transcriptPath(id)
		}
	}
	if path == "" {
		return native, ""
	}
	f, err := os.Open(path)
	if err != nil {
		return native, ""
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return native, ""
	}
	return native, path
}

// assistantHandoff reads what a new main conversation should know of conversation id (docs/assistant/assistant.md
// "New main chat"); without the recent messages of its background rounds when skipBackground
// (assistant.main_handoff_skips_background).
func (n *Node) assistantHandoff(ctx context.Context, id string, skipBackground bool) (Handoff, error) {
	if n.runtimeAssistant(id) {
		return n.assistantHandoffRuntime(ctx, id, skipBackground)
	}
	if !validID(id) {
		return Handoff{}, errors.New("invalid session id")
	}
	path := n.transcriptPath(id)
	if path == "" {
		return Handoff{}, refusal("gone", "这个对话的记录已经不在了", nil)
	}
	r, err := os.Open(path)
	if err != nil {
		return Handoff{}, err
	}
	summary, at := compaction.LastSummary(r)
	r.Close()
	f, err := n.file(id)
	if err != nil {
		return Handoff{}, err
	}
	n.refresh(id, f)
	page, _, _ := f.Page(0, handoffPageLimit)
	return Handoff{Summary: textfmt.ClipHandoffSummaryBytes(summary, textfmt.HandoffSummaryMaxBytes), Recent: recentTurns(page, at, skipBackground)}, nil
}

// assistantCompactCommand supplies configured instructions for explicit and idle Claude compactions. Automatic
// compaction reads the same instructions from the manager-generated CLAUDE.md.
func (n *Node) assistantCompactCommand(id string) string {
	instructions := n.assistantCompactInstructions(id)
	if instructions == "" {
		return "/compact"
	}
	return "/compact " + instructions
}
func (n *Node) assistantCompactInstructions(id string) string {
	if n.peer != nil {
		if p := n.assistantContext(id).CompactInstructions; p != nil && *p != "" {
			return *p
		}
	}
	st, _ := n.state.get(id)
	return st.CompactInstructions
}
