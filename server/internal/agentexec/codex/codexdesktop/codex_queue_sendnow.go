package codexdesktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionexec"
)

type codexQueueListPage struct {
	Data       []QueueItem `json:"data"`
	NextCursor string      `json:"nextCursor"`
}

// Typed app-server queue request params. Keys and omission match the moved
// map payloads exactly.

type codexQueueListParams struct {
	ThreadID string `json:"threadId"`
	Cursor   string `json:"cursor,omitempty"`
}

type codexQueueAddParams struct {
	ThreadID            string      `json:"threadId"`
	ClientUserMessageID string      `json:"clientUserMessageId"`
	Input               []TurnInput `json:"input"`
}

type codexQueueSubmissionParams struct {
	ThreadID           string `json:"threadId"`
	QueuedSubmissionID string `json:"queuedSubmissionId"`
}

type codexSendNowSteerParams struct {
	ThreadID       string           `json:"threadId"`
	ExpectedTurnID string           `json:"expectedTurnId"`
	Input          []SteerTextInput `json:"input"`
}

type codexQuestionSteerParams struct {
	ThreadID            string           `json:"threadId"`
	Input               []SteerTextInput `json:"input"`
	ClientUserMessageID string           `json:"clientUserMessageId"`
	ExpectedTurnID      string           `json:"expectedTurnId,omitempty"`
}

const codexQueueMaxPages = 32

// SendCodexQueuedNow delivers one queued Codex follow-up:
//   - While a turn runs, it steers the unique entry (`turn/steer`) and deletes it from the queue (#21867).
//   - When idle after an interrupted turn, Codex pauses queue auto-drain; `thread/queue/start` atomically
//     pops and starts the matched submission (#34268). After a normal completed turn it still refuses so
//     Persona never races Codex's own auto-drain.
func (n *Driver) SendCodexQueuedNow(ctx context.Context, id string) error {
	unlock, err := n.inputTurn(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()

	c, t, err := n.codexOwnerCtx(ctx, id)
	if err != nil {
		if rpcCode(err) == codeRouteUnavailable {
			return err
		}
		return refusal("send_now_unsupported", "This Codex conversation has no shared app-server route Persona can send through.", nil)
	}
	if c == nil || !c.HasWire() || t.id == "" {
		return refusal("send_now_unsupported", "This Codex conversation has no shared app-server route Persona can send through.", nil)
	}
	want := ""
	if cached, fresh := n.codexCachedQueue(t.id); fresh {
		if len(cached) > 0 {
			want = cached[0]
		}
	} else if row, ok := n.lastCodexRow(id); ok && len(row.Queued) > 0 {
		want = row.Queued[0]
	}
	turnID, interrupted := n.codexTurnStateForSendNow(ctx, c, t)
	if turnID == "" {
		if interrupted {
			return n.startPausedCodexQueued(ctx, id, c, t, want)
		}
		return refusal("send_now_unsupported", "The Codex turn just ended, so Send now cannot steer into it without starting a new turn.", nil)
	}

	entries, err := codexQueueListAll(ctx, c, t.id)
	if err != nil {
		return refusal("codex_read_only", "Persona could not read Codex's queue: "+err.Error(), nil)
	}
	if want == "" && len(entries) > 0 {
		want = entries[0].Text()
	}
	entry, perr := PlanQueuedNow(want, entries)
	if perr != nil {
		return refusal(perr.Code, perr.Message, nil)
	}

	if err := c.WireCall(ctx, "turn/steer", codexSendNowSteerParams{
		ThreadID:       t.id,
		ExpectedTurnID: turnID,
		Input:          SteerInput(entry.Text()),
	}, nil); err != nil {
		return err
	}
	if cid := entry.ClientMsgID(); cid != "" {
		n.MarkCodexQueuedConsumed(id, cid)
	}

	if err := c.WireCall(ctx, "thread/queue/delete", codexQueueSubmissionParams{
		ThreadID:           t.id,
		QueuedSubmissionID: entry.ID(),
	}, nil); err != nil {
		return codexQueueRemovalUncertain(entry.ID(), err)
	}
	after, lerr := codexQueueListAll(ctx, c, t.id)
	if lerr != nil {
		return codexQueueRemovalUncertain(entry.ID(), lerr)
	}
	for _, e := range after {
		if e.ID() == entry.ID() {
			return codexQueueRemovalUncertain(entry.ID(), nil)
		}
	}
	afterTexts, _ := ExtractSnapshot(after)
	n.rememberCodexQueueTexts(t.id, afterTexts)
	n.notifyCodex()
	n.notifySessionsSoon()
	return nil
}

func (n *Driver) startPausedCodexQueued(ctx context.Context, id string, c codexRemote, t ThreadInfo, want string) error {
	entries, err := codexQueueListAll(ctx, c, t.id)
	if err != nil {
		return refusal("codex_read_only", "Persona could not read Codex's queue: "+err.Error(), nil)
	}
	if want == "" && len(entries) > 0 {
		want = entries[0].Text()
	}
	entry, perr := PlanQueuedStart(want, entries)
	if perr != nil {
		return refusal(perr.Code, perr.Message, nil)
	}
	var started struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if err := c.WireCall(ctx, "thread/queue/start", codexQueueSubmissionParams{
		ThreadID:           t.id,
		QueuedSubmissionID: entry.ID(),
	}, &started); err != nil {
		var rejected *codexError
		if errors.As(err, &rejected) {
			return refusal("send_now_unsupported", rejected.Error(), nil)
		}
		return err
	}
	if cid := entry.ClientMsgID(); cid != "" {
		n.MarkCodexQueuedConsumed(id, cid)
	}
	c.ApplyQueueStart(t.id, started.Turn.ID)
	after, lerr := codexQueueListAll(ctx, c, t.id)
	if lerr != nil {
		after = make([]QueueItem, 0, len(entries))
		for _, e := range entries {
			if e.ID() != entry.ID() {
				after = append(after, e)
			}
		}
	}
	afterTexts, _ := ExtractSnapshot(after)
	n.rememberCodexQueueTexts(t.id, afterTexts)
	n.notifyCodex()
	n.notifySessionsSoon()
	return nil
}

func (n *Driver) codexTurnStateForSendNow(ctx context.Context, c codexRemote, t ThreadInfo) (string, bool) {
	status, turn, ended, interrupted := t.status, t.turn, t.ended, t.interrupted
	if live, ok := c.ThreadView(t.id); ok {
		status, turn, ended, interrupted = live.status, live.turn, live.ended, live.interrupted
	}
	if turn != "" && turn != ended && (status == proto.StatusWorking || status == proto.StatusBlocked || status == "") {
		return turn, false
	}
	if id, paused, ok := c.TurnState(ctx, t.id); ok {
		if id != "" && id != ended {
			return id, false
		}
		return "", paused
	}
	return "", interrupted
}

func codexQueueList(ctx context.Context, c codexRemote, threadID, cursor string) (codexQueueListPage, error) {
	params := codexQueueListParams{ThreadID: threadID, Cursor: cursor}
	var page codexQueueListPage
	err := c.WireCall(ctx, "thread/queue/list", params, &page)
	return page, err
}

func codexQueueListAll(ctx context.Context, c codexRemote, threadID string) ([]QueueItem, error) {
	var all []QueueItem
	cursor := ""
	for range codexQueueMaxPages {
		page, err := codexQueueList(ctx, c, threadID, cursor)
		if err != nil {
			return nil, err
		}
		all = append(all, page.Data...)
		if page.NextCursor == "" {
			return all, nil
		}
		cursor = page.NextCursor
	}
	return all, refusal("send_now_unrecognized", "Codex's queue has too many pages to check for a unique message.", nil)
}

func codexQueueRemovalUncertain(id string, cause error) error {
	msg := "the Codex message was sent into the running turn but could not be removed from its queue"
	if cause != nil {
		msg += ": " + cause.Error()
	}
	_ = id
	return &rpc.Error{Code: "send_now_in_doubt", Message: msg, Data: json.RawMessage(`{"delivered":"unknown"}`)}
}

// Edit and Delete both withdraw one entry. Edit uses the returned pre-edit queue
// to restore that entry to the composer's original index.
func (n *Driver) EditCodexQueue(ctx context.Context, id string, keep []int, expected []string) ([]string, error) {
	if keep == nil || len(expected) == 0 || len(keep) != len(expected)-1 {
		return nil, refusal("queue_edit_unsupported", "Codex queue edits require a current queue and one selected message.", nil)
	}
	target := len(keep)
	for i, index := range keep {
		if index == i+1 && target == len(keep) {
			target = i
		}
		if (i < target && index != i) || (i >= target && index != i+1) {
			return nil, refusal("queue_edit_unsupported", "Codex queue edits cannot reorder messages.", nil)
		}
	}

	unlock, err := n.inputTurn(ctx, id)
	if err != nil {
		return nil, err
	}
	defer unlock()
	c, thread, err := n.codexOwnerCtx(ctx, id)
	if err != nil {
		return nil, err
	}
	if c == nil || !c.HasWire() || thread.id == "" || thread.parent != "" {
		return nil, refusal("queue_edit_unsupported", "This Codex conversation has no writable app-server queue.", nil)
	}
	entries, err := codexQueueListAll(ctx, c, thread.id)
	if err != nil {
		return nil, err
	}
	changed := func() error {
		return refusal("queue_changed", "The Codex queue changed. Refresh it and try again.", nil)
	}
	if len(entries) != len(expected) {
		return nil, changed()
	}
	entry := entries[target]
	for i, queued := range entries {
		if queued.Text() != expected[i] || (i != target && queued.Text() == entry.Text()) {
			return nil, changed()
		}
	}
	if entry.ID() == "" || entry.Text() == "" || !entry.TextOnly() {
		return nil, refusal("queue_edit_unsupported", "This Codex queue entry cannot be safely withdrawn as text.", nil)
	}

	var result struct {
		Deleted bool `json:"deleted"`
	}
	err = c.WireCall(ctx, "thread/queue/delete", codexQueueSubmissionParams{
		ThreadID:           thread.id,
		QueuedSubmissionID: entry.ID(),
	}, &result)
	if err != nil {
		n.RefreshCodexQueueFromWire(c, thread.id)
		return nil, err
	}
	if !result.Deleted {
		n.RefreshCodexQueueFromWire(c, thread.id)
		return nil, changed()
	}
	remaining := make([]string, 0, len(keep))
	for _, idx := range keep {
		remaining = append(remaining, expected[idx])
	}
	n.rememberCodexQueueTexts(thread.id, remaining)
	if cid := entry.ClientMsgID(); cid != "" {
		n.MarkCodexQueuedWithdrawn(id, cid)
	}
	n.RefreshCodexQueueFromWire(c, thread.id)
	n.notifyCodex()
	n.notifySessionsSoon()
	return expected, nil
}

// codexQueueCacheTTL bounds how long a projected app-server queue is shown without a
// thread/queue/changed refresh. Session listing reads this cache only (never an RPC on the
// hot path); a queue/add updates it immediately and queue/changed refreshes it async (#21867).
var codexQueueCacheTTL = 30 * time.Second

func (n *Driver) rememberCodexQueueTexts(threadID string, texts []string) {
	n.codexQueues.Remember(threadID, texts, time.Now())
}

func (n *Driver) codexCachedQueue(threadID string) ([]string, bool) {
	return n.codexQueues.Cached(threadID, time.Now(), codexQueueCacheTTL)
}

// AppendCodexQueueText records one optimistic queue addition for a thread.
func (n *Driver) AppendCodexQueueText(threadID, text string) {
	n.codexQueues.Append(threadID, text, time.Now(), codexQueueCacheTTL)
}

// CodexQueuedTexts returns the cached projected queue texts for a thread.
func (n *Driver) CodexQueuedTexts(threadID string) []string {
	texts, _ := n.codexCachedQueue(threadID)
	return texts
}

func (n *Driver) CodexTerminalQueueDispatch(ctx context.Context, id, kind string) (bool, error) {
	if kind != "codex" {
		return false, nil
	}
	route, routed := SessionRouteFrom(ctx)
	if !routed || route.Kind != proto.SessionRouteTerminal {
		return false, nil
	}
	if _, err := n.paneForRoute(id, route); err != nil {
		return false, err
	}
	return n.codexBusyAppServerRoute(id), nil
}

func (n *Driver) codexBusyAppServerRoute(id string) bool {
	c, t, err := n.codexOwner(id)
	if err != nil || c == nil || !c.HasWire() || t.id == "" {
		return false
	}
	return t.status == proto.StatusWorking || t.status == proto.StatusBlocked || t.turn != ""
}

// RefreshCodexQueueFromWire lists every queue page for one live remote and replaces the
// cached projection. Called from the queue/changed notification and after queue mutations; it
// coalesces per-thread refreshes and fences stale responses against newer writes/triggers
// without blocking session listing.
func (n *Driver) RefreshCodexQueueFromWire(c Remote, threadID string) {
	if c == nil || !c.HasWire() || threadID == "" {
		return
	}
	n.codexQueues.Refresh(threadID, c, listCodexQueueSnapshot, func(cur codexRemote, clientIDs []string) {
		home := ""
		if cur != nil {
			home = cur.SpecHome()
		}
		n.ObserveCodexQueueSnapshot(n.CodexSessionIDFor(home, threadID), home, threadID, clientIDs, queueSourceWire, true)
		n.notifySessionsSoon()
	})
}

func listCodexQueueSnapshot(c codexRemote, threadID string) ([]string, []string, error) {
	if c == nil || !c.HasWire() {
		return nil, nil, context.Canceled
	}
	baseCtx := c.Context()
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(baseCtx, 8*time.Second)
	defer cancel()
	entries, err := codexQueueListAll(ctx, c, threadID)
	if err != nil {
		return nil, nil, err
	}
	texts, clientIDs := ExtractSnapshot(entries)
	return texts, clientIDs, nil
}

// A message for a Codex App chat that is running a turn waits on the node and is delivered once, when the turn ends.
//
// The App's bus has only one way in for a follower: thread-follower-start-turn. The owning window passes it on as a
// turn/start, which Codex steers into the running turn (start_or_steer_turn), and the App then runs the same message
// again as a new turn when the running one ends: the agent got it twice (a reply mid-turn, then the whole question
// again). So nothing is started in a running turn here. The message waits until the turn ends and then goes in as a turn
// of its own, all that waited for the thread together, in the order sent. The send answers `queued`, as a runtime's
// steer behind a running turn does (#8097).
//
// A turn the node started counts as running from the request until the App writes it down (StartGrace),
// so a second message right after the first waits too, rather than being steered into the turn the first started.
// What waits lives in this process: a node that stops before the turn ends drops it (logged). The timing
// knobs are the exported HoldPoll/HoldMax/StartGrace vars in holdqueue.go so the node adapter's white-box
// tests can shorten them.

const codexDesktopDeliveryUnknownKey = "apierr-apierr.computer_delivery_unknown_here"

// DesktopQueue is the process-wide hold state the node adapter shares with the
// driver's send path. It is authoritative: the node package keeps no twin queue.
var DesktopQueue = NewHoldQueue()

func MarkSendQueued(ctx context.Context) { sessionexec.MarkQueued(ctx, false) }

// WithSendQueued attaches the transient queued-flag to ctx and returns its pointer.
func WithSendQueued(ctx context.Context) (context.Context, *bool) {
	return sessionexec.WithQueuedFlag(ctx)
}

// SendOrHoldCodexDesktop starts a turn with m in src's thread, enqueues it through the native thread queue when the
// legacy follower bus is absent, or holds m until the turn running on the legacy bus ends.
func (n *Driver) SendOrHoldCodexDesktop(ctx context.Context, src Source, m Message) error {
	t := DesktopQueue.ThreadFor(src)
	t.send.Lock()
	defer t.send.Unlock()
	t.src = src
	if m.clientID == "" {
		if id := n.sendTrace(ctx); id != "" {
			m.clientID = id
		} else {
			m.clientID = newUUID()
		}
	}
	if len(t.held) == 0 {
		// The probe sends no request, so any failure here is safe to route to the native queue.
		// This includes homes whose control socket path is too long for the platform.
		probeCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
		conn, dialErr := dialCodexDesktopBus(probeCtx, src.home)
		cancel()
		if dialErr == nil {
			conn.Close()
		} else {
			n.logf("codex app %s: follower bus unavailable: %v", src.thread, dialErr)
			if cli := CodexDesktopQueueCLI(src.home); cli != "" {
				enqueueCtx := n.withSendTrace(ctx, m.clientID)
				return n.EnqueueCodexDesktop(enqueueCtx, cli, src, codexDesktopInput([]Message{m}))
			}
			return CodexDesktopUnavailable(ctx)
		}
	}
	working, mark := n.codexDesktopTurnState(ctx, src)
	if len(t.held) > 0 || working || t.recentlyStarted(mark) {
		// A busy turn can outlive the node receipt cache. Only suppress a retry while its copy is held.
		m.onceID = n.onceIDFrom(ctx)
		if m.onceID != "" && slices.ContainsFunc(t.held, func(held Message) bool { return held.onceID == m.onceID }) {
			MarkSendQueued(ctx)
			return nil
		}
		m.lang = i18n.From(ctx)
		t.held = append(t.held, m)
		if !t.waiting {
			t.waiting = true
			go n.DeliverHeldCodexDesktop(t)
		}
		MarkSendQueued(ctx)
		return nil
	}
	return t.start(n.withSendTrace(ctx, m.clientID), n, []Message{m}, mark)
}

// recentlyStarted: the node started a turn here a moment ago and the App has written nothing since.
func (t *Thread) recentlyStarted(mark string) bool {
	return !t.startedAt.IsZero() && time.Since(t.startedAt) < StartGrace && mark == t.startMark
}

// start runs one turn with msgs; t.Send is held.
func (t *Thread) start(ctx context.Context, n *Driver, msgs []Message, mark string) error {
	err := n.StartCodexDesktopTurn(ctx, t.src, codexDesktopInput(msgs))
	var re *rpc.Error
	if err == nil || !errors.As(err, &re) || deliveredOf(re) != deliveredNone { // it may have started
		t.startedAt, t.startMark = time.Now(), mark
	}
	return err
}

func codexDesktopInput(msgs []Message) []TurnInput {
	var texts []string
	var paths []string
	for _, m := range msgs {
		if m.text != "" {
			texts = append(texts, m.text)
		}
		paths = append(paths, m.paths...)
	}
	input := make([]TurnInput, 0, len(texts)+len(paths))
	if len(texts) > 0 {
		input = append(input, turnTextInput{
			Type:         "text",
			Text:         strings.Join(texts, "\n\n"),
			TextElements: []any{},
		})
	}
	for _, p := range paths {
		input = append(input, turnImageInput{Type: "localImage", Path: p})
	}
	return input
}

// DeliverHeldCodexDesktop waits for the turn to end and records failures on the original sends.
func (n *Driver) DeliverHeldCodexDesktop(t *Thread) error {
	deadline := time.Now().Add(HoldMax)
	tick := time.NewTicker(HoldPoll)
	defer tick.Stop()
	for range tick.C {
		t.send.Lock()
		working, mark := n.codexDesktopTurnState(context.Background(), t.src)
		if working || t.recentlyStarted(mark) {
			if time.Now().Before(deadline) {
				t.send.Unlock()
				continue
			}
			err := refusal("codex_read_only", fmt.Sprintf("Codex queued messages were not delivered: the conversation stayed busy past %v", HoldMax), nil)
			n.recordCodexHeldFailure(t, t.held, err)
			t.held, t.waiting = nil, false
			t.send.Unlock()
			return err
		}
		msgs := t.held
		t.held, t.waiting = nil, false
		if len(msgs) > 0 {
			deliverCtx := n.withSendTrace(i18n.With(context.Background(), msgs[0].lang), msgs[0].clientID)
			if err := t.start(deliverCtx, n, msgs, mark); err != nil {
				err = uncertain(err)
				n.recordCodexHeldFailure(t, msgs, err)
				t.send.Unlock()
				return err
			}
		}
		t.send.Unlock()
		return nil
	}
	return nil
}

// t.Send is held. Replace immutable cached receipts instead of mutating a completed sendRecord's error.
func (n *Driver) recordCodexHeldFailure(t *Thread, msgs []Message, err error) {
	id := n.codexPublicID(t.src.home, t.src.thread)
	for _, m := range msgs {
		n.logf("codex app %s: held message %s delivery failed: %v", id, m.clientID, err)
		if m.clientID == "" {
			continue
		}
		ctx := i18n.With(context.Background(), m.lang)
		n.execution().Deliveries().Replace(m.clientID, codexDesktopDeliveryError(ctx, err))
		if !maybeDelivered(err) {
			if _, ok := n.echoes.record(id, m.clientID); ok {
				n.echoes.forget(id, m.clientID)
			}
		}
	}
	n.notifyCodex()
}

func codexDesktopDeliveryError(ctx context.Context, err error) error {
	if maybeDelivered(err) {
		return uncertain(errors.New(i18n.T(i18n.From(ctx), codexDesktopDeliveryUnknownKey)))
	}
	if errors.Is(err, errCodexDesktopQueuePaused) {
		return codexDesktopQueuePausedError(ctx)
	}
	return CodexDesktopUnavailable(ctx)
}

var (
	codexHistoryLastTurnsCache = NewLastTurnCache()
	// Resolve QuerySQLite at call time: the node bridge installs it from its
	// init, and a package-level copy taken here would capture the nil default
	// forever and panic on the first cache miss.
	codexHistoryLastTurnsQuery = func(ctx context.Context, db, q string, into any) error {
		if QuerySQLite == nil {
			return errSeamNotWired
		}
		return QuerySQLite(ctx, db, q, into)
	}
)

func CodexHistoryLastTurnsIn(home string, pass *CodexListPass) map[string]string {
	var names []string
	var hasNames bool
	if pass != nil {
		if dir, err := pass.DirNames(home); err == nil {
			names, hasNames = dir, true
		}
	}
	return codexHistoryLastTurnsCache.ReadHome(home, names, hasNames, codexNumberedDBGlob, CodexSQLiteStamp(), codexAppDBRefresh, codexHistoryLastTurnsQuery)
}

func codexHistoryTurnKey(src Source, pass *CodexListPass) string {
	if pass != nil {
		if app, ok := pass.AppThreads(src.home)[src.thread]; ok {
			return HistoryThreadKey(src.thread, app.rolloutPath)
		}
	} else if app, ok := CodexAppThreadOf(src); ok {
		return HistoryThreadKey(src.thread, app.rolloutPath)
	}
	return src.thread
}

// CodexDesktopQueuePausedIn reports whether src's latest turn ended as interrupted, which causes
// Codex's native queue dispatcher to pause automatic draining until a new turn starts in the App.
func (n *Driver) CodexDesktopQueuePausedIn(src Source, pass *CodexListPass) bool {
	if t, ok := pass.PaginatedThreadOf(src); ok {
		if status := pass.HistoryLastTurns(src.home)[HistoryThreadKey(src.thread, t.rolloutPath)]; status != "" {
			return status == "interrupted"
		}
	}
	if s := WithoutGoneRollout(src, pass); s.path != "" {
		_, interrupted := n.codexDesktopTurnInfo(s.path)
		return interrupted
	}
	return pass.HistoryLastTurns(src.home)[codexHistoryTurnKey(src, pass)] == "interrupted"
}

func (n *Driver) codexDesktopQueuePaused(ctx context.Context, src Source) bool {
	if t, ok := CodexPaginatedThreadOf(src); ok {
		key := HistoryThreadKey(src.thread, t.rolloutPath)
		if _, status, found := CodexHistoryLastTurn(ctx, Source{home: src.home, thread: key}); found {
			return status == "interrupted"
		}
		if status := CodexHistoryLastTurnsIn(src.home, nil)[key]; status != "" {
			return status == "interrupted"
		}
	}
	if s := WithoutGoneRollout(src, nil); s.path != "" {
		_, interrupted := n.codexDesktopTurnInfo(s.path)
		return interrupted
	}
	key := codexHistoryTurnKey(src, nil)
	if _, status, ok := CodexHistoryLastTurn(ctx, Source{home: src.home, thread: key}); ok {
		return status == "interrupted"
	}
	return CodexHistoryLastTurnsIn(src.home, nil)[key] == "interrupted"
}

// codexDesktopTurnState: whether the App runs a turn in src's thread now, and a mark that changes whenever the App
// writes to its turns (the rollout's size, or the history database's last turn). Not working when neither can be read.
func (n *Driver) codexDesktopTurnState(ctx context.Context, src Source) (bool, string) {
	if s := WithoutGoneRollout(src, nil); s.path != "" {
		status := n.CodexDesktopTurn(s.path)
		if status == proto.StatusUnknown {
			return false, ""
		}
		size := int64(-1)
		if v, ok := codexTurnMarks.Load(s.path); ok {
			size = v.(codexTurnMark).size
		}
		return status == proto.StatusWorking, fmt.Sprintf("rollout:%d", size)
	}
	id, status, ok := CodexHistoryLastTurn(ctx, src)
	if !ok {
		return false, ""
	}
	return status == "inProgress", "history:" + id + ":" + status
}

// CodexHistoryLastTurn reads the last turn of src's thread in the App's history database (chats whose rollout the App
// deleted, codex_apphistory.go): its id and status ("inProgress" while it runs).
var CodexHistoryLastTurn = func(ctx context.Context, src Source) (id, status string, ok bool) {
	db := codexHistoryDBPath(src.home)
	sqlite, err := exec.LookPath("sqlite3")
	if db == "" || err != nil || !validID(src.thread) {
		return "", "", false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	q := fmt.Sprintf("SELECT turn_id, status FROM thread_turns WHERE thread_id = '%s' ORDER BY rollout_ordinal DESC LIMIT 1", src.thread)
	out, err := exec.CommandContext(ctx, sqlite, "-readonly", "-bail", "-noheader", "-list", "-separator", "\x1f", "-cmd", ".timeout 2000", codexDBTarget(db), q).Output()
	if err != nil {
		return "", "", false
	}
	parts := strings.SplitN(strings.TrimSpace(string(out)), "\x1f", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	return parts[0], parts[1], true
}
