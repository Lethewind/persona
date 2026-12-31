package node

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/compactbeforeinput"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

type runtimeCompaction struct {
	generation       string // for idle-only sends, only the matching companion result can settle the prompt
	runtime          *runtimeConn
	state            *proto.Compaction
	prevStatus       string
	prevLastText     string
	prevUpdatedAt    time.Time
	settledUpdatedAt time.Time
	settledRev       int64
	awaitingFinalRow bool
	postCompactWork  bool
	silent           bool
	proof            *compactbeforeinput.RuntimeSettlement
	checkpoint       chan struct{}
	done             chan struct{}
	doneOnce         sync.Once
	mu               sync.Mutex
	failure          error
}

func (c *runtimeCompaction) result() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.failure
}

func (n *Node) assistantCompactRuntime(ctx context.Context, id string, onlyRunning bool, origin ...string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	defer n.execution().Writes().Take(id)()
	if err := ctx.Err(); err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, runtimeCallTimeout)
	defer cancel()
	host, label, _ := n.runtimes.belongs(id)
	if host == nil && !onlyRunning {
		var err error
		host, err = n.runtimeFor(callCtx, "session.send", id)
		if err != nil {
			return err
		}
		if err := callCtx.Err(); err != nil {
			return err
		}
		if host == nil {
			if label == "" {
				label, _, _ = strings.Cut(id, "-")
			}
			return n.runtimeAway(ctx, label)
		}
	}
	if !onlyRunning && len(origin) != 0 && origin[0] == "auto" {
		if cli, ok := n.cli(host.agent()).(runtimeCompacter); ok {
			return cli.autoCompact(ctx, host, id)
		}
	}
	_, err := n.startRuntimeCompactionLocked(ctx, host, id, true, false, onlyRunning)
	return err
}

// runtimeCompacter is a CLI whose companion compacts on an account it shares with others and tells more of it.
type runtimeCompacter interface {
	autoCompact(ctx context.Context, h *runtimeConn, id string) error
	// compactChannel is the account conversation id runs on through launcher.
	compactChannel(ctx context.Context, h *runtimeConn, id, launcher string) (*agyChannelSpec, error)
	// compactBegun and compactSent are said around the request; stopped: the list showed the conversation as stopped.
	compactBegun(id string, assistant bool)
	compactSent(id string, at time.Time) (stopped bool)
}

func (c agyCLI) compactChannel(ctx context.Context, h *runtimeConn, id, launcher string) (*agyChannelSpec, error) {
	return c.n.agyChannelForRuntime(c.n.withSessionAgySource(ctx, id), h, launcher)
}
func (c agyCLI) compactBegun(id string, assistant bool) {
	c.n.prewarmMCPDiscovery(id, assistant, localext.AgyPrewarmQuery(id, assistant))
}
func (c agyCLI) compactSent(id string, at time.Time) bool { return c.n.clearAgyStopped(id, at) }

// The manager decides when the main conversation and direction leads are due.
// Share the account gate with silent compacts. A busy refusal lets queued
// messages through immediately.
func (c agyCLI) autoCompact(ctx context.Context, host *runtimeConn, id string) error {
	n := c.n
	if err := n.awaitStateLoaded(ctx); err != nil {
		return err
	}
	if n.runtimes.compacting(id) {
		return runtimeCompactingRefusal(ctx)
	}
	busy := func() error {
		return refusal("busy", i18n.T(i18n.From(ctx), "assistant-conversation_segments.busy"), nil)
	}
	row, ok := host.row(id)
	if !ok || row.Starting || (row.Status != proto.StatusIdle && row.Status != proto.StatusDone) || !n.runtimes.ownsLive(host, id) {
		return busy()
	}
	permit, ok := n.agyQuota.Reserve(agyIdleQuotaScope(host, row), n.agyNow())
	if !ok {
		return busy()
	}
	finish := func(err error) {
		live := n.runtimes.ownsLive(host, id)
		n.agyQuota.Finish(permit, id, n.agyNow(), live && err == nil, live && agy.QuotaFailure(err))
	}
	if !n.runtimes.ownsLive(host, id) {
		n.agyQuota.Finish(permit, id, n.agyNow(), false, false)
		return busy()
	}
	// Visible compactions settle at the first checkpoint. A probe uses the
	// silent protocol so a checkpoint admits input without releasing the account.
	started, err := n.startRuntimeCompactionLocked(ctx, host, id, true, permit.IsProbe(), false)
	if err != nil {
		finish(err)
		return err
	}
	go func() {
		<-started.done
		finish(started.result())
	}()
	return nil
}

func (n *Node) startRuntimeCompactionLocked(ctx context.Context, host *runtimeConn, id string, isAssistant, silent, onlyRunning bool) (*runtimeCompaction, error) {
	n.forgetCacheWarm(id)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := n.awaitStateLoaded(ctx); err != nil {
		return nil, err
	}
	var st record.View
	if n.state != nil {
		st, _ = n.state.Get(id)
	}
	var roGen, roCapGen uint64
	roEnforce := false
	var err error
	if host != nil {
		roGen, roCapGen = host.currentProfileGen(), host.currentCapGen()
		roEnforce, err = n.readonlyActionGate(ctx, host, id, roGen, roCapGen, false, false, nil, st.Launcher(), false)
		if err != nil {
			return nil, err
		}
	}
	isGuest, isRoom, guestKind, guestTools, resolvedCwd := n.guests(nil).Resolve(id, "")
	if isGuest {
		if host != nil && !n.runtimeSupportsGuest(host) {
			return nil, assistantguest.ErrAgent
		}
		if err := n.guestPaths(nil).ValidateRuntimePolicy(isRoom, guestKind, guestTools, resolvedCwd); err != nil {
			return nil, err
		}
		guestKind = sessionassistant.GuestRuntimeKind(guestKind)
	}
	var cwd string
	if isGuest {
		cwd = resolvedCwd
	} else {
		cwd = n.runtimeAssistantCwd(id, "", st)
	}
	visitor := !isGuest && n.sessionFlags().Visitor(id)
	visitorIsolated := visitor && host != nil && n.runtimeSupportsGuest(host)
	useGuestPolicy := isGuest || visitorIsolated
	noOwnerData := isGuest || visitor
	if visitorIsolated {
		guestKind = sessionassistant.GuestVisitor
		guestTools = assistantguest.VisitorRuntimeTools(n.discoverMCP, ctx, id, true)
	} else if visitor {
		n.logf("%s", nodekit.VisitorUnisolatedLog(id, cmp.Or(host.agent(), st.Launcher(), "runtime")))
	}
	isInbox := n.assistantOrigin(id) == originInbox && !noOwnerData
	if isInbox && host != nil && !n.runtimeSupportsInbox(host) {
		return nil, refusal(proto.CodeLauncherIncompatible, i18n.T(i18n.From(ctx), "rpc-errors.inbox_launcher_unsupported"), map[string]any{"retryable": false, "reason": "inbox_launcher_unsupported"})
	}
	var agyChannel *agyChannelSpec
	var own runtimeCompacter
	if host != nil {
		own, _ = n.cli(host.agent()).(runtimeCompacter)
	}
	if own != nil && st.Launcher() != "" {
		if agyChannel, err = own.compactChannel(ctx, host, id, st.Launcher()); err != nil {
			return nil, err
		}
	}
	main := isAssistant && st.IsMain() && !noOwnerData && !isInbox
	writeProfile, err := n.writes().Runtime(ctx, host.writeSupport(), cwd, main, n.knownAgyDirs)
	if err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, runtimeSendCallTimeout(host))
	defer cancel()
	compaction, err := n.runtimes.beginCompaction(ctx, host, id, silent, onlyRunning)
	if err != nil {
		return nil, err
	}
	if own != nil && id != "" && !noOwnerData {
		own.compactBegun(id, isAssistant || isInbox)
	}
	var agyCompaction *agyCompactionCursor
	localAgy := localAgyCompactionRuntime(host)
	if (isAssistant || isInbox) && !noOwnerData && localAgy {
		agyCompaction = n.observeAgyCompactionsLocked(host, id, false)
		defer n.observeAgyCompactionsLocked(host, id, false)
	}
	n.publishSessionsSoon()
	compactText := "/compact"
	if (isAssistant || isInbox) && !noOwnerData {
		compactText = n.assistantCompactCommand(id)
	}
	req := agentexec.SendRequest{SilentCompaction: silent, Compaction: compaction.generation, Reading: agentexec.ReadCompaction}
	req.Text, req.CompactOnly = nodekit.CompactText(compactText, cwd, localAgy)
	if main && host != nil && host.writeSupport().Confines() {
		req.Writes = agentexec.NewWriteBoundary(writeProfile.ForRuntime(host.writeSupport().Profiles()))
	}
	if noOwnerData {
		req.Assistant, req.Mode, req.Env = true, proto.ModeDefault, n.guestEnvForRuntime(host)
	} else if isAssistant || isInbox {
		req.Assistant, req.Env = true, n.assistantEnvForRuntime(host, cwd, id)
	}
	req.Channel = agyChannel
	if roEnforce && host != nil {
		req.Mode = proto.ModeDefault
		if _, gateErr := n.readonlySendGate(ctx, host, id, roGen, roCapGen, true, false, &req, st.Launcher(), false); gateErr != nil {
			n.finishRuntimeCompaction(id, compaction, gateErr)
			return nil, gateErr
		}
	}
	var compactPendingOrigin *runtimereg.PendingToken[*runtimeConn]
	if isInbox {
		compactToken := randHex(16)
		compactPendingOrigin = n.runtimes.beginOriginStart(host, compactToken, originInbox, st.Launcher(), cwd, id)
		defer func() {
			if compactPendingOrigin != nil {
				n.runtimes.abortOriginStart(compactPendingOrigin)
			}
		}()
		req.Origin, req.OriginToken, req.InboxPolicy = new(originInbox), compactToken, n.inboxRuntimePolicy(cwd).ForRuntime()
	}
	var compactPendingGuest *runtimereg.PendingToken[*runtimeConn]
	if useGuestPolicy {
		compactRoomID := ""
		if isGuest {
			compactRoomID = st.GuestRoomID()
		}
		compactPendingGuest, req.Guest = n.beginGuestIsolation(host, guestKind, guestTools, st.Launcher(), cwd, compactRoomID, id)
		defer func() {
			if compactPendingGuest != nil {
				n.runtimes.abortGuestStart(compactPendingGuest)
			}
		}()
	}
	sentAt := time.Now()
	if host != nil {
		if _, lateErr := n.readonlyActionGate(ctx, host, id, roGen, roCapGen, roEnforce, true, nil, st.Launcher(), false); lateErr != nil {
			n.finishRuntimeCompaction(id, compaction, lateErr)
			return nil, lateErr
		}
	}
	finishAgy := n.runtimes.agyWorkBegin(host, "session.send", id)
	reply, err := host.sender().Send(callCtx, agentexec.SessionBinding(id), req)
	guestEscalated := err == nil && useGuestPolicy && reply.PermissionMode != "" && reply.PermissionMode != proto.ModeDefault
	if guestEscalated {
		err = errors.New("guest runtime compaction escalated permission mode")
	}
	finishAgy(err, false)
	if compactPendingOrigin != nil {
		n.runtimes.releaseOriginStartRecForCall(compactPendingOrigin, reply.Queued(), err)
		compactPendingOrigin = nil
	}
	if compactPendingGuest != nil && (err == nil || (errors.Is(err, context.DeadlineExceeded) && !guestEscalated)) {
		n.runtimes.releaseGuestStartRecForCall(compactPendingGuest, reply.Queued(), err)
		compactPendingGuest = nil
	}
	if err != nil {
		if isGuest {
			if attestedID, ok := n.runtimes.AbortGuestStartIfUnattested(compactPendingGuest); ok && attestedID != "" {
				if guestEscalated {
					n.state.RevokeGuest(attestedID, guestKind, "")
				}
				n.closeUnattestedRuntimeSession(ctx, host, attestedID)
			} else if guestEscalated {
				n.state.RevokeGuest(id, guestKind, "")
				n.closeUnattestedRuntimeSession(ctx, host, id)
			}
		}
		n.logRuntimeSendErr(host, "session.send", id, err)
		n.finishRuntimeCompaction(id, compaction, err)
		return nil, err
	}
	if own != nil && own.compactSent(id, sentAt) {
		n.publishSessionsSoon()
	}
	if (isAssistant || isInbox) && !isGuest {
		n.explicitRuntimeContextCompacted(id, agyCompaction)
	}
	if reply.Queued() {
		const message = "Compaction was queued, so its completion could not be tracked."
		n.finishRuntimeCompaction(id, compaction, errors.New(message))
		return nil, &rpc.Error{Code: "compaction_queued", Message: message}
	}
	go n.awaitRuntimeCompaction(id, compaction, i18n.From(ctx))
	return compaction, nil
}

func (b *runtimeRegistry) compacting(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.compactingLocked(id)
}

func (b *runtimeRegistry) activeCompaction(id string) *runtimeCompaction {
	if b == nil || id == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	current := b.compactions[id]
	if current == nil || current.state.State != proto.CompactionRunning {
		return nil
	}
	return current
}

func (b *runtimeRegistry) compactingLocked(id string) bool {
	current := b.compactions[id]
	return current != nil && current.state.State == proto.CompactionRunning
}

func runtimeCompactingRefusal(ctx context.Context) error {
	return refusal(assistantwire.CodeConversationCompacting, i18n.T(i18n.From(ctx), "assistant-start.compacting"), nil)
}

func (b *runtimeRegistry) beginCompaction(ctx context.Context, host *runtimeConn, id string, silent, onlyRunning bool) (*runtimeCompaction, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.compactingLocked(id) {
		return nil, runtimeCompactingRefusal(ctx)
	}
	var row proto.Session
	if host != nil {
		row, _ = host.row(id)
	}
	if row.Starting || row.Status == proto.StatusWorking || row.Status == proto.StatusBlocked {
		return nil, refusal("busy", "Wait for the current turn to finish before compacting.", nil)
	}
	// A silent, running-only request requires the loaded worker's explicit proof.
	if onlyRunning && (!silent || row.Capabilities == nil || !row.Capabilities.IdleCompactIfFull || b.owner[id] != host) {
		return nil, refusal("not_running", "The runtime cannot confirm this conversation is already running.", nil)
	}
	prevStatus := row.Status
	if prevStatus != proto.StatusIdle && prevStatus != proto.StatusDone {
		prevStatus = ""
	}
	compaction := &runtimeCompaction{
		runtime: host, prevStatus: prevStatus, prevUpdatedAt: row.UpdatedAt, silent: silent,
		done:  make(chan struct{}),
		state: &proto.Compaction{State: proto.CompactionRunning, StartedAt: time.Now().UTC()},
	}
	if onlyRunning {
		compaction.generation = randHex(16)
	}
	compaction.proof = compactbeforeinput.NewRuntimeSettlement(row, silent, compaction.generation)
	if silent {
		compaction.prevLastText = row.LastText
		compaction.checkpoint = make(chan struct{})
	}
	if b.compactions == nil {
		b.compactions = make(map[string]*runtimeCompaction)
	}
	b.compactions[id] = compaction
	return compaction, nil
}

func (c *runtimeCompaction) settle(failure string) {
	if c.state.Running() {
		c.proof.Settle(failure, "")
	}
}

// A checkpoint lets waiting input reach the runtime queue even if the compact prompt stays open.
func (b *runtimeRegistry) compactionCheckpoint(h *runtimeConn, id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.compactions[id]
	if c == nil || c.runtime != h || !c.state.Running() || c.checkpoint == nil {
		return
	}
	select {
	case <-c.checkpoint:
	default:
		close(c.checkpoint)
	}
}

func (b *runtimeRegistry) settleCompaction(h *runtimeConn, id, failure string) bool {
	return b.settleGeneration(h, id, failure, "", false)
}

func (b *runtimeRegistry) settleGeneration(h *runtimeConn, id, failure, generation string, checkpoint bool) bool {
	if b == nil || h == nil || id == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	compact := b.compactions[id]
	if compact == nil || compact.runtime != h || compact.state == nil || compact.state.State != proto.CompactionRunning {
		return false
	}
	return compact.proof.Notify(generation, failure, checkpoint)
}

func (c *runtimeCompaction) observe(row proto.Session) {
	if c.state.Running() && c.proof != nil {
		c.proof.Observe(row)
	}
}

func (n *Node) awaitRuntimeCompaction(id string, c *runtimeCompaction, lang i18n.Lang) {
	n.finishRuntimeCompaction(id, c, c.proof.Await(c.runtime.peer.Done(), nodeassistant.CompactTimeout, lang))
}

func (n *Node) finishRuntimeCompaction(id string, compaction *runtimeCompaction, failure error) {
	compaction.mu.Lock()
	compaction.failure = failure
	compaction.mu.Unlock()
	b := n.runtimes
	b.mu.Lock()
	if compaction.silent && compaction.runtime != nil {
		if row, ok := compaction.runtime.row(id); ok {
			compaction.settledUpdatedAt = row.UpdatedAt
			compaction.settledRev = row.Rev
			compaction.awaitingFinalRow = row.Compaction.Running()
		}
	}
	finished := *compaction.state
	now := time.Now().UTC()
	finished.FinishedAt = &now
	finished.State = proto.CompactionDone
	if failure != nil {
		finished.State, finished.Error = proto.CompactionFailed, failure.Error()
	}
	compaction.state = &finished
	compaction.runtime = nil
	if _, known := b.known[id]; !known {
		delete(b.compactions, id)
	}
	b.mu.Unlock()
	compaction.doneOnce.Do(func() {
		if compaction.done != nil {
			close(compaction.done)
		}
	})
	n.publishSessionsSoon()
}

const handoffSummaryMaxBytes = textfmt.HandoffSummaryMaxBytes
