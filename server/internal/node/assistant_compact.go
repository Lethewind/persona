package node

import (
	"cmp"
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/compactbeforeinput"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// The user compacting an assistant conversation (docs/assistant/assistant.md "Manual compaction"): /compact to claude, the way an idle
// one is compacted (compactIdle), or thread/compact/start to Codex. Where it is at goes in the session state
// (session.compaction): the apps show it, and one that a node restart cut off is not left running.

// takeWarmOverflowHeal atomically claims p for the warm overflow heal after the (potentially slow) whole-transcript
// scan. The entry checks read busy/compacting/taskCount once before the scan; while the JSONL is scanned the output
// reader can advance a queued message, start a turn or add a background task. Under n.mu and p.mu it re-verifies
// that p is still the conversation's registered live process and that workingLocked is false (no turn, background
// task, compaction, or delivered message Claude has not finished with), then removes it from the process map with
// the same atomic removal as takeAssistantLocked. It returns false with p left registered and running when the
// process was replaced/exited or gained work during the scan; the caller then skips the kill and keeps the ordinary
// in-place compaction path, so a message already delivered to the process is never lost to a strong kill (#24951
// review).
func (n *Node) takeWarmOverflowHeal(id string, p *nodeassistant.Process) (taken *nodeassistant.Process, claimed bool) {
	if p != nil && n.subagentUnder(p) {
		return nil, false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.processes.TakeWarmOverflowHeal(id, p) {
		return nil, false
	}
	p.KeepLaunch(&n.policy)
	n.seat().Forget(p, false) // n->k (#33387)
	return p, true
}

// assistantCompact starts compacting conversation id, resuming its process when it is not running; with onlyRunning
// (the hub compacting a meeting's room, #8253) it refuses not_running instead: a process that exited since the hub saw it
// running is never started only to be compacted.
func (n *Node) assistantCompact(ctx context.Context, id string, onlyRunning bool, origin ...string) (compactErr error) {
	if err := n.awaitStateLoaded(ctx); err != nil {
		return err
	}
	if n.runtimeAssistant(id) {
		return n.assistantCompactRuntime(ctx, id, onlyRunning, origin...)
	}
	if !validID(id) {
		return errors.New("invalid session id")
	}
	if saved, ok := n.state.Get(id); ok && proto.IsExternalLauncher(saved.Launcher()) {
		var finish func()
		ctx, finish = n.beginExternalStartup(ctx, id)
		defer finish()
	}
	defer n.assistantExec().Life().Take(id)() // not while a send or a restore has this conversation's process (model_restore.go)
	// As in admitAssistant, a start after pruning the only, refused turn counts as starting only while it can still come up.
	drop := func() {}
	defer func() {
		if compactErr != nil {
			drop()
		}
	}()
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if err := n.checkLiveAssistantDir(nodeassistant.RefTo(p)); err != nil {
		return err
	}
	if p.CacheWarmTripped() {
		if !n.recycleTrippedCacheWarm(p) {
			return cacheWarmBusy(ctx)
		}
		p = nil
	}
	// warmOverflowHealed marks that the warm process was intentionally stopped to heal a trailing context-overflow
	// transcript; the cold-start branch below must run even when the caller asked only for a running process
	// (only_running, the hub's meeting-room compaction, #8253), because the process WAS running and is gone by design.
	warmOverflowHealed := false
	if p != nil && p.Alive() {
		busy, compacting, _, taskCount := p.Activity()
		switch {
		case compacting:
			return refusal(assistantwire.CodeConversationCompacting, "\u6b63\u5728\u538b\u7f29", nil)
		case busy:
			return refusal("busy", "\u6b63\u5728\u56de\u7b54\uff0c\u7b49\u8fd9\u4e00\u8f6e\u7ed3\u675f\u518d\u538b\u7f29", nil)
		}
		// A warm idle Claude process still holds the poisoned context-overflow turn in memory, and the transcript may
		// end on the synthetic overflow entry plus a failed local /compact tail (#24951). Stop that process with the
		// same machinery as the send-path refusal heal, forget its task inventory and snapshot watermark, and fall
		// through to the cold-start branch, which prunes the transcript and starts /compact on clean history. A
		// process with background tasks is left alone (its tasks would go with it); non-Claude agents, a session open
		// in a genuinely external Claude client and clean/other-error transcripts keep the ordinary in-place
		// compaction. The open-elsewhere check excludes this node's own warm process tree, whose sessions/<pid>.json
		// lock would otherwise self-match and silently skip the heal.
		if p.KeepsRefusedTurn() && taskCount == 0 {
			ownedPIDs := []int{}
			if idn, ok := n.Assistants().Read(nodeassistant.RefTo(p)); ok && idn.PID > 0 {
				ownedPIDs = append(ownedPIDs, idn.PID)
			}
			if _, _, openElsewhere := n.claudeOpenElsewhereExcept(id, ownedPIDs...); !openElsewhere &&
				n.transcriptHasTrailingClaudeContextOverflow(id) {
				// The scan above read the whole transcript without p.mu; re-check the process state atomically
				// before the kill so a queued/delivered message or a turn that started during the scan keeps its
				// process. On a failed claim the process stays registered and the ordinary in-place /compact below
				// runs (the same rule as the task-bearing and busy guards).
				held, claimed := n.takeWarmOverflowHeal(id, p)
				if claimed {
					stopAndWait([]*nodeassistant.Process{held})
					n.clearTasks(id)
					n.mu.Lock()
					delete(n.ctxSent, id) // a fresh process takes the whole snapshot
					n.mu.Unlock()
					p = nil
					warmOverflowHealed = true
				} else {
					nowBusy, compacting, manual, _ := p.Activity()
					nowCompacting := compacting || manual
					switch {
					case nowCompacting:
						return refusal(assistantwire.CodeConversationCompacting, "\u6b63\u5728\u538b\u7f29", nil)
					case nowBusy:
						return refusal("busy", "\u6b63\u5728\u56de\u7b54\uff0c\u7b49\u8fd9\u4e00\u8f6e\u7ed3\u675f\u518d\u538b\u7f29", nil)
					}
					// A background task or a held queued message appeared during the scan: do not kill the
					// process; fall through to compactAssistantProc's in-place /compact.
				}
			}
		}
	}
	if p == nil || !p.Alive() {
		if onlyRunning && !warmOverflowHealed {
			return refusal("not_running", "\u8fd9\u4e2a\u5bf9\u8bdd\u7684\u8fdb\u7a0b\u6ca1\u6709\u5728\u8fd0\u884c\uff0c\u4e0d\u4e3a\u538b\u7f29\u542f\u52a8\u5b83", nil)
		}
		if n.transcriptPath(id) == "" {
			return refusal("gone", "\u8fd9\u4e2a\u5bf9\u8bdd\u7684\u8bb0\u5f55\u5df2\u7ecf\u4e0d\u5728\u4e86", nil)
		}
		if err := n.awaitStateLoaded(ctx); err != nil {
			return err
		}
		st, _ := n.state.Get(id)
		isGuest, isRoom, guestKind, guestTools, infoCwd := n.guests(nil).Resolve(id, st.Cwd())
		if isGuest && assistant.CheckGuestToolsForKind(guestKind, guestTools) != nil {
			if isRoom {
				return assistantguest.ErrRoomRecord
			}
			return assistantguest.ErrAgent
		}
		launcher, cwd := st.Launcher(), st.Cwd()
		if isGuest {
			cwd = cmp.Or(strings.TrimSpace(cwd), strings.TrimSpace(infoCwd))
			if err := n.guestPaths(nil).CheckCwd(isRoom, cwd); err != nil {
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
				stopAndWait([]*nodeassistant.Process{held})
			}
		}
		var err error
		// A guest (a meeting's room too) starts as on any resume: spawnClaude reads its tools and kind from its record
		// (no built-in tools, strict MCP config, project setting sources, its own settings and profile), and
		// spawnAssistant refuses one whose launcher runs another agent by now.
		execution := modelExecution{Source: st.ModelSource(), Model: st.Model(), Effort: st.ModelEffort(), UseEffort: st.ModelFingerprint() != "", Fingerprint: st.ModelFingerprint(), IsMain: st.IsMain(), MainCompactWindow: st.MainCompactWindow(), ConfigDir: st.ConfigDir(), SupervisionInstructions: st.SupervisionInstructions(), SupervisionRole: st.SupervisionRole(), StyleInstructions: st.StyleInstructions(), Origin: st.Origin(), OriginKnown: st.OriginKnown(), Visitor: st.Visitor(), FollowsSetting: st.FollowsSetting(), PersistedModel: st.Model() != "" && !isGuest && !st.Visitor()}
		resolved, current, answered := n.assistantModelDecision(ctx, id)
		if !isGuest && current.Visitor && !st.Visitor() && !n.sessionFlags().Visitor(id) {
			return nodekit.ErrVisitorMismatch
		}
		execution.Visitor = !isGuest && (st.Visitor() || n.sessionFlags().Visitor(id))
		execution.IsMain = n.startsAsMain(id, execution.IsMain, current, answered) && !execution.Visitor
		if current.OriginKnown {
			execution.Origin, execution.OriginKnown = current.Origin, true
		}
		if !isGuest && !execution.Visitor && !execution.OriginKnown {
			// Cold compaction spawns directly rather than passing through admitAssistant. Apply the same fail-closed
			// boundary: a successful empty model answer and an older hub are not ordinary-origin attestations.
			return errAssistantOriginUnknown
		}
		if !isGuest && !execution.Visitor && (!answered || (current.Categories == nil && !current.CategoriesUnknown)) {
			// Cold compaction without a fresh manager categories attestation must not fall back to the directory's
			// default general categories when this node has no recorded session categories yet.
			n.failClosedUnattestedSessionCategories(id)
		}
		if execution.Visitor && (proto.IsExternalLauncher(launcher) || !n.cli(agentKind).isolatesVisitors()) {
			n.logf("%s", nodekit.VisitorUnisolatedLog(id, cmp.Or(agentKind, launcher)))
		}
		if proto.IsExternalLauncher(launcher) {
			if resolved != launcher || current.External == nil {
				return nodeassistant.ExternalRefusal(ctx, "adapter_scope_required")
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
				stopAndWait([]*nodeassistant.Process{held})
			}
		} else {
			if execution.PersistedModel && execution.Model != "" {
				n.sanitizePersistedModel(ctx, id, launcher, st, &execution, false, st.IsMain() || st.FollowsSetting(), "")
			}
			if execution.Effort != "" && validModesFor(agentKind, "", execution.Effort) != nil {
				execution.Effort = ""
			}
			if !isGuest && current.MainCompactWindow > 0 {
				// An older or unavailable hub leaves the saved window in effect.
				execution.MainCompactWindow = n.cli(agentKind).compactWindow(launcher, execution.MainCompactWindow, current.MainCompactWindow)
			}
		}
		cli := n.cli(agentKind)
		if cwd, err = cli.compactDir(id, cwd, st, isGuest, isRoom); err != nil {
			return err
		}
		nodeassistant.ApplyColdCompactOpening(st.Opening(), isGuest || execution.Visitor, cwd, !cli.readsClaudeFile(),
			current.SupervisionResolved, current.SupervisionInstructions, current.SupervisionRoleResolved, current.SupervisionRole,
			current.StyleResolved, current.StyleInstructions,
			&execution.FixedInstructions, &execution.SupervisionInstructions, &execution.SupervisionRole,
			&execution.StyleInstructions, &execution.SystemPrompt, &execution.OpeningFrozen)
		// It starts as a send would: in interactive Claude Code while the setting is on (#10058; tui.Wanted leaves guests
		// and plan mode in print mode), so neither the compaction nor the next message runs a process of the other kind.
		execution.Interactive = current.Interactive && !execution.Visitor
		// The manager's current refresh role, read afresh (#12786): a main or lead conversation compacted cold
		// starts with its proxy again (a new, empty one: the compacted prefix is captured anew), anything else
		// without one.
		execution.CacheKeepalive = current.CacheKeepalive
		if execution.Visitor {
			execution.FixedInstructions, execution.SupervisionInstructions, execution.SupervisionRole, execution.CacheKeepalive, execution.MainCompactWindow = "", "", assistantwire.SupervisionRoleNone, nil, 0
		}
		if proto.IsExternalLauncher(launcher) {
			execution.StartupContext = ctx
		}
		if st.Origin() != execution.Origin || st.OriginKnown() != execution.OriginKnown || (!st.Visitor() && execution.Visitor) {
			// Tool selection reads session state during spawn, so record the explicit decision before the process
			// can start. The comparison uses the pre-spawn sample; the operation itself writes the resolved values once.
			n.state.AttestCompactOrigin(id, launcher, cwd, execution.Origin, execution.OriginKnown, execution.Visitor)
		}
		// A trailing refused turn is no context the compaction would summarize: it is cut, and a session left with no
		// file by that starts under the id rather than resuming nothing.
		emptied, nothingLeft := cli.mendForCompact(id)
		if emptied {
			drop = n.startsBegun.begin(id, n.startWait()) // started again right below: an empty chat meanwhile
		}
		if nothingLeft {
			// If the very first turn overflowed there is no clean history to summarize: settle the compaction as done
			// through the normal completion path and start no process that would only fail with "conversation too short"
			// (#24951). The .overflow.bak backup stays on disk.
			n.completeHealedOverflowCompact(id, origin)
			return nil
		}
		if p, err = n.spawnAssistant(id, cwd, launcher, cli.goesOn(id), false, execution); err != nil {
			return err
		}
		if st.SupervisionInstructions() != execution.SupervisionInstructions || st.SupervisionRole() != execution.SupervisionRole ||
			st.StyleInstructions() != execution.StyleInstructions {
			n.state.SaveCompactPolicy(id, launcher, cwd, execution.SupervisionInstructions, execution.SupervisionRole, execution.StyleInstructions)
		}
	}
	if proto.IsExternalLauncher(p.StartedWith().Launcher) && ctx.Err() != nil {
		return externalAdapterError(ctx, ctx.Err())
	}
	if err := n.checkLiveAssistantDir(nodeassistant.RefTo(p)); err != nil {
		return err
	}
	if err := n.compactAssistantProc(ctx, p, time.Now().UTC(), origin...); err != nil {
		return err
	}
	return finishExternalStartup(ctx)
}

// coldCompaction is what a CLI needs of a conversation without a process that is started only to be compacted.
type coldCompaction interface {
	// isolatesVisitors says a visitor's process is kept from the owner's files and settings.
	isolatesVisitors() bool
	// compactWindow is the main conversation's window: saved, or the one the manager names now.
	compactWindow(launcher string, saved, now int) int
	// compactDir is where conversation id starts, cwd by its record st.
	compactDir(id, cwd string, st record.View, isGuest, isRoom bool) (string, error)
	// mendForCompact cuts what no compaction can summarize from the end of the transcript. emptied: a refused turn was all
	// it had. nothingLeft: a turn that overflowed was, so there is nothing to compact.
	mendForCompact(id string) (emptied, nothingLeft bool)
	// goesOn says the CLI has a conversation id to resume.
	goesOn(id string) bool
}

func (plainCLI) isolatesVisitors() bool                   { return false }
func (plainCLI) compactWindow(_ string, saved, _ int) int { return saved }
func (c plainCLI) compactDir(_, cwd string, _ record.View, isGuest, isRoom bool) (string, error) {
	if isGuest {
		return cwd, c.n.guestPaths(nil).CheckCwd(isRoom, cwd)
	}
	if cwd == "" {
		cwd = c.n.assistantFallbackDir()
	}
	return cwd, nil
}
func (plainCLI) mendForCompact(string) (emptied, nothingLeft bool) { return false, false }
func (c plainCLI) goesOn(id string) bool                           { return c.n.transcriptPath(id) != "" }

func (claudeCLI) isolatesVisitors() bool { return true }
func (c claudeCLI) compactWindow(launcher string, _, now int) int {
	return c.n.mainWindowOn(launcher, now)
}

// The signatures of a refused turn and of a context overflow (the synthetic entry plus the failed local /compact tail) are
// distinct. With a clean turn left the start runs /compact on the repaired history.
func (c claudeCLI) mendForCompact(id string) (emptied, nothingLeft bool) {
	if pruned, clean := c.n.healClaudeRefusalTranscript(id); pruned && !clean {
		return true, false // no file is left to look for the other in
	}
	pruned, clean := c.n.healClaudeContextOverflowTranscript(id)
	return false, pruned && !clean
}

func (c codexCLI) compactDir(id, _ string, st record.View, _, _ bool) (string, error) {
	return c.n.codexAssistantResumeDir(id, st)
}
func (codexCLI) goesOn(string) bool { return true } // its app-server finds the thread, or refuses

// startsAsMain is the thin root seam for the extracted W122CompactStartsAsMain rule.
func (n *Node) startsAsMain(id string, stored bool, current modelExecution, answered bool) bool {
	return nodeassistant.W122CompactStartsAsMain(w122CompactDeps{n: n}, id, stored, current.IsMain, current.OriginKnown, answered)
}

// compactAssistantProc starts an in-place compaction while assistantLife is held.
// Both the user's request and idle-aware delivery use the same completion reporting.
func (n *Node) compactAssistantProc(ctx context.Context, p *nodeassistant.Process, startedAt time.Time, origin ...string) error {
	id := p.ID()
	if len(origin) > 0 && origin[0] == "auto" {
		n.beginAutomaticCompact(id)
	}
	n.forgetCacheWarm(id)
	p.CompactionAsked(i18n.From(ctx), startedAt)
	n.state.StartCompaction(id, p.StartedWith().Cwd, startedAt)
	n.notifySessions()
	if err := p.Compact(ctx, func() string { return n.assistantCompactCommand(id) }); err != nil {
		p.CompactionNotSent()
		n.compactionEnded(id, "\u6ca1\u80fd\u5f00\u59cb\u538b\u7f29\uff1a"+err.Error())
		return err
	}
	n.logger.Printf("assistant %s: compacting in place", short(id))
	return nil
}

// explicitCompactBeforeInput adapts compactbeforeinput.RunExplicit; the A2A short-deadline marker is node-private.
func (n *Node) explicitCompactBeforeInput(ctx context.Context, p *nodeassistant.Process, text string, images []proto.Image) (bool, error) {
	if _, a2a := ctx.Value(a2aIdleKey{}).(bool); a2a {
		return false, nil
	}
	return compactbeforeinput.RunExplicit(ctx, &compactGate{n: n, p: p}, compactbeforeinput.NewRequest(p.ID(), text, images))
}

// compactGate adapts *Node/*nodeassistant.Process to compactbeforeinput.Gate; reads keep the p.mu -> p.cx.mu order.
type compactGate struct {
	n *Node
	p *nodeassistant.Process
}

func (g *compactGate) View() compactbeforeinput.View {
	return g.p.CompactionView()
}

func (g *compactGate) Compacting() bool {
	_, compacting, _, _ := g.p.Activity()
	return compacting
}

func (g *compactGate) Exited() <-chan struct{}          { return g.p.Exited() }
func (g *compactGate) Logf(format string, args ...any)  { g.n.logf(format, args...) }
func (g *compactGate) ShortID(id string) string         { return short(id) }
func (g *compactGate) ContextUse(id string) (int, int)  { return g.n.contextUse(id) }
func (g *compactGate) CompactionTimeout() time.Duration { return nodeassistant.CompactTimeout }
func (g *compactGate) IdleWait() time.Duration          { return g.n.idleCompactWait }
func (g *compactGate) StartCompaction(ctx context.Context, at time.Time, origin string) error {
	return g.n.compactAssistantProc(ctx, g.p, at, origin)
}
func (g *compactGate) Refusal(code, message string, data map[string]any) error {
	return refusal(code, message, data)
}
func (g *compactGate) CompactionOf(id string) *proto.Compaction {
	st, _ := g.n.state.Get(id)
	return st.Compaction()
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
	cwd := n.state.HealOnlyOverflow(id, now)
	n.assistantState.settledCompactions.Settled(id, cwd, time.Now().UTC())
	n.notifySessions()
	n.logger.Printf("assistant %s: the only turn overflowed context; transcript healed and compaction settled as done", short(id))
}

// compactionEnded ends a running compaction: done with no failure, else failed with it.
func (n *Node) compactionEnded(id, failure string) {
	n.finishAutomaticCompact(id, failure == "")
	if !n.state.FinishCompaction(id, failure) {
		return
	}
	if failure != "" {
		n.logger.Printf("assistant %s: compaction failed: %s", short(id), failure)
	}
	n.notifySessions()
}

// sweepCompactions forwards the orphaned/lost-compaction sweep core.
func (n *Node) sweepCompactions() {
	n.processes.SweepCompactions(w122CompactDeps{n: n}, n.state.CompactingIDs())
}

// claudeCompactionCanceled is the local command source emitted in stream-json by Claude Code 2.1.326 and 2.1.329.
const claudeCompactionCanceled = assistant.CompactCanceledMarker

// compactFailure describes a /compact that ended without a boundary.
func compactFailure(lang i18n.Lang, canceled, isError bool, result string, details ...string) string {
	return assistant.CompactFailure(lang, canceled, isError, result, details...)
}

// ---- what a new main conversation is told about the old one ----

// HandoffTurn is the wire representation of a recent message. The node-free
// shape and projection live in sessionexec/assistant.
type HandoffTurn = assistant.HandoffTurn

// Handoff is what assistant.handoff reads from a conversation: its latest compaction summary ("" when it was never
// compacted) and the messages after it, the newest last.
type Handoff = assistant.Handoff

// handoffReference forwards the native-id/transcript-reference resolution core.
func (n *Node) handoffReference(id string) (string, string) {
	return nodeassistant.W122CompactReference(w122CompactDeps{n: n}, id)
}

// assistantHandoff forwards the transcript/runtime handoff cores.
func (n *Node) assistantHandoff(ctx context.Context, id string, skipBackground bool) (Handoff, error) {
	if n.runtimeAssistant(id) {
		return nodeassistant.W122CompactRuntimeHandoff(w122CompactDeps{n: n}, ctx, runtimeCallTimeout, id, skipBackground)
	}
	return nodeassistant.W122CompactFileHandoff(w122CompactDeps{n: n}, id, skipBackground)
}

// assistantCompactCommand forwards the configured-instructions command builder.
func (n *Node) assistantCompactCommand(id string) string {
	return nodeassistant.W122CompactCommand(n.assistantCompactInstructions(id))
}
func (n *Node) assistantCompactInstructions(id string) string {
	if n.peer != nil {
		if p := n.assistantContext(id).CompactInstructions; p != nil {
			return *p
		}
	}
	st, _ := n.state.Get(id)
	return st.CompactInstructions()
}

// ---- Wave 12-2 compact node adapters ----

// w122CompactDeps implements the node/assistant compact ports over Node.
type w122CompactDeps struct{ n *Node }

func (d w122CompactDeps) TranscriptPath(id string) string          { return d.n.transcriptPath(id) }
func (d w122CompactDeps) File(id string) (*transcript.File, error) { return d.n.file(id) }
func (d w122CompactDeps) Refresh(id string, f *transcript.File)    { _ = d.n.refresh(id, f) }
func (d w122CompactDeps) Refusal(code, message string) error {
	return refusal(code, message, nil)
}
func (d w122CompactDeps) ResolveSessionAlias(method, id string) string {
	return d.n.resolveSessionAlias(method, id)
}
func (d w122CompactDeps) AgyHandoffConversation(id string) string {
	return d.n.agyHandoffConversation(id)
}
func (d w122CompactDeps) OwnerLocalAgy(id string) bool {
	return localAgyCompactionRuntime(d.n.runtimes.ownerOf(id))
}
func (d w122CompactDeps) AgyTranscriptFilePath(conv string) string {
	return d.n.agyTranscriptFilePath(conv)
}
func (d w122CompactDeps) ScopedTranscriptAllows(path string) bool {
	return d.n.scopedTranscriptAllows(path)
}
func (d w122CompactDeps) CodexThread(id string) (string, bool) {
	src, ok := d.n.codexSource(id)
	return src.thread, ok
}
func (d w122CompactDeps) RuntimeTranscriptPath(id string) string {
	return d.n.runtimes.TranscriptOf(id)
}
func (d w122CompactDeps) RuntimeSessionID(id string) bool       { return runtimeSessionID(id) }
func (d w122CompactDeps) RuntimeCodexThreadOf(id string) string { return d.n.runtimeCodexThreadOf(id) }
func (d w122CompactDeps) AgyAgentPrefix() string                { return agyAgent }
func (d w122CompactDeps) AgyRootFor(conversation string) string { return d.n.agyRootFor(conversation) }
func (d w122CompactDeps) AgyBrain(dir, conversation string) (*os.Root, error) {
	return agyBrain(dir, conversation)
}
func (d w122CompactDeps) AgyRead(root *os.Root, key, conversation string) (nodeassistant.W122CompactAgyHistory, error) {
	h, _, err := d.n.agyRead(root, key, conversation, nil)
	return h, err
}
func (d w122CompactDeps) RuntimeForItems(ctx context.Context, id string) (nodeassistant.W122CompactRuntimeConn, error) {
	h, err := d.n.runtimeFor(ctx, "session.items", id)
	if err != nil {
		return nil, err
	}
	if h == nil {
		return nil, nil
	}
	return w122CompactRuntimeConn{h: h}, nil
}
func (d w122CompactDeps) RunningCompactionStart(id string) (time.Time, bool) {
	st, ok := d.n.state.Get(id)
	if !ok || st.Compaction() == nil || st.Compaction().State != proto.CompactionRunning {
		return time.Time{}, false
	}
	return st.Compaction().StartedAt, true
}
func (d w122CompactDeps) EndCompaction(id, failure string) { d.n.compactionEnded(id, failure) }
func (d w122CompactDeps) ForgetWriteLaunchKept(id string) {
	d.n.writes().Forget(id, d.n.policyRecords())
}
func (d w122CompactDeps) HasWriteLaunchKept(id string) bool { return d.n.policy.HasLaunch(id) }

type w122CompactRuntimeConn struct{ h *runtimeConn }

type w122CompactItemsParams struct {
	SessionID string `json:"session_id"`
	Limit     int    `json:"limit"`
}

func (c w122CompactRuntimeConn) CallSessionItems(ctx context.Context, id string) ([]proto.Item, error) {
	var page struct {
		Items []proto.Item `json:"items"`
	}
	params := w122CompactItemsParams{
		SessionID: id,
		Limit:     nodeassistant.W122CompactHandoffPageLimit,
	}
	if err := c.h.peer.Call(ctx, "session.items", params, &page); err != nil {
		return nil, err
	}
	return page.Items, nil
}
func (c w122CompactRuntimeConn) LocalAgy() bool { return localAgyCompactionRuntime(c.h) }
