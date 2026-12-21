package node

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

type runtimeCompaction struct {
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
	revision         int64
	turnError        string
	sawWork          bool
	checkpoint       chan struct{}
	settled          chan error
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
	if !onlyRunning && len(origin) != 0 && origin[0] == "auto" && host.agent() == agyAgent {
		return n.autoCompactAgyRuntime(ctx, host, id)
	}
	_, err := n.startRuntimeCompactionLocked(ctx, host, id, true, false, onlyRunning)
	return err
}

// The manager decides when the main conversation and direction leads are due.
// Share the account gate with silent compacts. A busy refusal lets queued
// messages through immediately.
func (n *Node) autoCompactAgyRuntime(ctx context.Context, host *runtimeConn, id string) error {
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
	c, err := n.startRuntimeCompactionLocked(ctx, host, id, true, permit.IsProbe(), false)
	if err != nil {
		finish(err)
		return err
	}
	go func() {
		<-c.done
		finish(c.result())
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
	var st sessionState
	if n.state != nil {
		st, _ = n.state.get(id)
	}
	isGuest, isRoom, guestKind, guestTools, resolvedCwd := n.guestSessionInfo(id, "")
	if isGuest {
		if host != nil && !n.runtimeSupportsGuest(host) {
			return nil, errGuestAgent
		}
		if err := n.validateGuestRuntimePolicy(isRoom, guestKind, guestTools, resolvedCwd); err != nil {
			return nil, err
		}
		guestKind = guestRuntimeKind(guestKind)
	}
	var cwd string
	if isGuest {
		cwd = resolvedCwd
	} else {
		cwd = n.runtimeAssistantCwd(id, "", st)
	}
	isInbox := n.assistantOrigin(id) == originInbox && !isGuest
	if isInbox && host != nil && !n.runtimeSupportsInbox(host) {
		return nil, refusal(
			proto.CodeLauncherIncompatible,
			i18n.T(i18n.From(ctx), "rpc-errors.inbox_launcher_unsupported"),
			map[string]any{"retryable": false, "reason": "inbox_launcher_unsupported"},
		)
	}
	var agyChannel *agyChannelSpec
	if host != nil && host.agent() == agyAgent && st.Launcher != "" {
		var err error
		agyChannel, err = n.agyChannelForRuntime(ctx, host, st.Launcher)
		if err != nil {
			return nil, err
		}
	}
	main := isAssistant && st.IsMain && !isGuest && !isInbox
	writeProfile, err := n.runtimeWriteBoundary(ctx, host, cwd, main)
	if err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, runtimeSendCallTimeout(host))
	defer cancel()
	compaction, err := n.runtimes.beginCompaction(ctx, host, id, silent, onlyRunning)
	if err != nil {
		return nil, err
	}
	var agyCompaction *agyCompactionCursor
	localAgy := localAgyCompactionRuntime(host)
	if (isAssistant || isInbox) && !isGuest && localAgy {
		agyCompaction = n.observeAgyCompactionsLocked(id, false)
		defer n.observeAgyCompactionsLocked(id, false)
	}
	n.publishSessionsSoon()
	compactText := "/compact"
	if (isAssistant || isInbox) && !isGuest {
		compactText = n.assistantCompactCommand(id)
	}
	params := nodekit.CompactParams(id, compactText, cwd, localAgy, silent)
	if main && host != nil && host.agent() == agyAgent {
		writeboundary.ApplyRuntimeProfile(params, writeProfile, host.supportsWriteProfiles())
	}
	if isGuest {
		params["assistant"] = true
		params["mode"] = proto.ModeDefault
		if env := n.guestEnvForRuntime(host); env != nil {
			params["env"] = env
		}
	} else if isAssistant || isInbox {
		params["assistant"] = true
		if env := n.assistantEnvForRuntime(host, cwd, id); env != nil {
			params["env"] = env
		}
	}
	if agyChannel != nil {
		params["channel"] = agyChannel
	}
	var compactPendingOrigin *pendingOriginStart
	if isInbox {
		compactToken := randHex(16)
		compactPendingOrigin = n.runtimes.beginOriginStart(host, compactToken, originInbox, st.Launcher, cwd, id)
		defer func() {
			if compactPendingOrigin != nil {
				n.runtimes.abortOriginStart(compactPendingOrigin)
			}
		}()
		params["origin"] = originInbox
		params["origin_token"] = compactToken
		params["inbox_policy"] = n.inboxRuntimePolicy(cwd)
	}
	var compactPendingGuest *pendingGuestStart
	if isGuest {
		compactGuestToken := randHex(16)
		compactPendingGuest = n.runtimes.beginGuestStart(host, compactGuestToken, guestKind, guestTools, st.Launcher, cwd, st.GuestRoomID, id)
		defer func() {
			if compactPendingGuest != nil {
				n.runtimes.abortGuestStart(compactPendingGuest)
			}
		}()
		params["guest_policy"] = guestRuntimePolicy{
			Kind:              guestKind,
			Tools:             slices.Clone(guestTools),
			Cwd:               cwd,
			StripBuiltinTools: true,
			IsolateOwnerSetup: true,
		}
		params["guest_token"] = compactGuestToken
	}
	var reply struct {
		Queued         bool   `json:"queued"`
		PermissionMode string `json:"permission_mode"`
	}
	sentAt := time.Now()
	finishAgy := n.runtimes.agyWorkBegin(host, "session.send", id)
	err = host.peer.Call(callCtx, "session.send", params, &reply)
	guestEscalated := err == nil && isGuest && reply.PermissionMode != "" && reply.PermissionMode != proto.ModeDefault
	if guestEscalated {
		err = errors.New("guest runtime compaction escalated permission mode")
	}
	finishAgy(err, false)
	if compactPendingOrigin != nil {
		n.runtimes.releaseOriginStartRecForCall(compactPendingOrigin, reply.Queued, err)
		compactPendingOrigin = nil
	}
	if compactPendingGuest != nil && (err == nil || (errors.Is(err, context.DeadlineExceeded) && !guestEscalated)) {
		n.runtimes.releaseGuestStartRecForCall(compactPendingGuest, reply.Queued, err)
		compactPendingGuest = nil
	}
	if err != nil {
		if isGuest {
			if attestedID, ok := n.runtimes.abortGuestStartIfUnattested(compactPendingGuest); ok && attestedID != "" {
				if guestEscalated {
					n.state.revokeGuest(attestedID, guestKind)
				}
				n.closeUnattestedRuntimeSession(ctx, host, attestedID)
			} else if guestEscalated {
				n.state.revokeGuest(id, guestKind)
				n.closeUnattestedRuntimeSession(ctx, host, id)
			}
		}
		n.logRuntimeSendErr(host, "session.send", id, err)
		n.finishRuntimeCompaction(id, compaction, err)
		return nil, err
	}
	if host.agent() == agyAgent && n.clearAgyStopped(id, sentAt) {
		n.publishSessionsSoon()
	}
	if (isAssistant || isInbox) && !isGuest {
		n.explicitRuntimeContextCompacted(id, agyCompaction)
	}
	if reply.Queued {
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
	if onlyRunning {
		return nil, refusal("not_running", "The runtime cannot confirm this conversation is already running.", nil)
	}
	prevStatus := row.Status
	if prevStatus != proto.StatusIdle && prevStatus != proto.StatusDone {
		prevStatus = ""
	}
	compaction := &runtimeCompaction{
		runtime: host, prevStatus: prevStatus, prevUpdatedAt: row.UpdatedAt, silent: silent, revision: row.Rev, turnError: row.TurnError,
		settled: make(chan error, 1), done: make(chan struct{}),
		state: &proto.Compaction{State: proto.CompactionRunning, StartedAt: time.Now().UTC()},
	}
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
	c.settleTurn(failure, "")
}

// The first terminal result owns both the message and its classification. A
// later session refresh must not rewrite the cause of a silent compaction.
func (c *runtimeCompaction) settleTurn(message, kind string) {
	if c.state == nil || c.state.State != proto.CompactionRunning {
		return
	}
	var failure error
	if message != "" {
		failure = &rpc.Error{Code: kind, Message: message}
	}
	select {
	case c.settled <- failure:
	default:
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
	if b == nil || h == nil || id == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	compact := b.compactions[id]
	if compact == nil || compact.runtime != h || compact.state == nil || compact.state.State != proto.CompactionRunning {
		return false
	}
	compact.settle(failure)
	return true
}

func (c *runtimeCompaction) observe(row proto.Session) {
	if c.state == nil || c.state.State != proto.CompactionRunning {
		return
	}
	switch row.Status {
	case proto.StatusWorking, proto.StatusBlocked:
		c.sawWork = true
	case proto.StatusIdle, proto.StatusDone:
		if c.silent && row.Compaction.Running() {
			return
		}
		if c.sawWork || row.Rev != c.revision || row.TurnError != c.turnError {
			c.settleTurn(row.TurnError, row.TurnErrorKind)
		}
	}
}

func (n *Node) awaitRuntimeCompaction(id string, compaction *runtimeCompaction, lang i18n.Lang) {
	timer := time.NewTimer(assistantCompactTimeout)
	defer timer.Stop()
	var failure error
	select {
	case failure = <-compaction.settled:
	case <-compaction.runtime.peer.Done():
		failure = errors.New(i18n.T(lang, "rpc-errors.unreachable"))
	case <-timer.C:
		failure = errors.New(i18n.T(lang, "rpc-errors.timeout"))
	}
	n.finishRuntimeCompaction(id, compaction, failure)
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

func (n *Node) agyRuntimeHandoffSummary(host *runtimeConn, id string, items []proto.Item) (string, int) {
	if !localAgyCompactionRuntime(host) {
		return "", 0
	}
	conversation, ok := strings.CutPrefix(id, agyAgent+"-")
	if !ok || !validID(conversation) {
		return "", 0
	}
	dir := n.agyRootFor(conversation)
	root, err := agyBrain(dir, conversation)
	if err != nil {
		return "", 0
	}
	defer root.Close()
	h, _, err := n.agyRead(root, filepath.Join(dir, conversation), conversation, nil)
	if err != nil || h.CheckpointSummary() == "" {
		return "", 0
	}
	after := h.CheckpointSeq()
	if h.CheckpointSeqLatest() {
		for _, it := range items {
			if it.Compact != nil || (it.Kind == proto.KindNotice && it.Text == transcript.CompactedNotice) {
				after = max(after, it.Seq)
			}
		}
	}
	return textfmt.ClipHandoffSummaryBytes(h.CheckpointSummary(), handoffSummaryMaxBytes), after
}

func (n *Node) assistantHandoffRuntime(ctx context.Context, id string, skipBackground bool) (Handoff, error) {
	ctx, cancel := context.WithTimeout(ctx, runtimeCallTimeout)
	defer cancel()
	host, err := n.runtimeFor(ctx, "session.items", id)
	if err != nil {
		return Handoff{}, err
	}
	if host == nil {
		return Handoff{}, refusal("gone", "The runtime conversation history is unavailable.", nil)
	}
	var page struct {
		Items []proto.Item `json:"items"`
	}
	params := map[string]any{"session_id": id, "limit": handoffPageLimit}
	if err := host.peer.Call(ctx, "session.items", params, &page); err != nil {
		return Handoff{}, err
	}
	summary, after := n.agyRuntimeHandoffSummary(host, id, page.Items)
	return Handoff{Summary: summary, Recent: recentTurns(page.Items, after, skipBackground)}, nil
}
