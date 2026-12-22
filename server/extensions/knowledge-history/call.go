package kbhistory

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

// ---- around every call ----

// gate is what is checked before every call and during every wait: the run ends when the process does, when STOP is
// there, when kb.history no longer enables the source, when the knowledge base is not writable, or when the plan is
// no longer approved, the selection reading more than was approved among the reasons (the approval is taken back).
func (d *historyDriver) gate(ctx context.Context) (retErr error) {
	defer func() {
		var h *Halt
		if errors.As(retErr, &h) {
			h.fromGate = true
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	e, err := d.assets(ctx)
	if err != nil || e.ReadOnly() {
		return halt(false, "kb_unavailable")
	}
	if _, stopped := readStop(e); stopped {
		return halt(false, "stop_file")
	}
	cfg := d.cfg(ctx)
	if !cfg.On() {
		return halt(false, "disabled")
	}
	src, ok := cfg.Source(d.source)
	if !ok {
		return halt(false, "not_listed")
	}
	d.pageOverride = src.PageLimit
	d.runLast = normalizeRunLast(src.RunLast)
	d.deferChats = normalizeChatList(src.DeferChats)
	// Refresh thresholds and page sizes. Keep the active profile, rest, watch window and samples.
	if pc := d.remotePacer; pc != nil {
		defaults := historyProfile(pc.pace.Profile)
		pc.pace.PageLimit = historyLimit(src.PageLimit, defaults.PageLimit)
		pc.pace.SlowFloor = historyThreshold(src.SlowFloorMS, defaults.SlowFloor)
		pc.pace.VerySlow = historyThreshold(src.VerySlowMS, defaults.VerySlow)
	}
	if pc := d.localPacer; pc != nil {
		local := localPaceFor(src)
		pc.pace.PageLimit = local.PageLimit
		pc.pace.SlowFloor, pc.pace.VerySlow = local.SlowFloor, local.VerySlow
	}
	p, ok, err := e.LoadPlan(d.source)
	if err != nil || !ok {
		return halt(false, "not_approved")
	}
	n, err := p.RevokeIfWidened()
	switch {
	case errors.Is(err, history.ErrHistoryNotApproved):
		return halt(false, "not_approved")
	case errors.Is(err, history.ErrHistorySelectionUnavailable):
		return halt(false, "selection_unavailable")
	case err != nil:
		return failed(ctx, "plan_save_failed", err)
	case n > 0:
		return halt(false, "plan_changed", "count", strconv.Itoa(n))
	}
	return d.beat(false)
}

// beat renews the lease's heartbeat, at most once a minute unless forced.
func (d *historyDriver) beat(force bool) error {
	if d.lock == nil {
		return nil
	}
	now := d.now()
	if !force && now.Sub(d.beatAt) < time.Minute {
		return nil
	}
	d.beatAt = now
	return d.lock.beat(now, d.source)
}

// useLocalHistoryPace reports whether archive.history calls may use the accelerated local pacer right now.
// Only an explicitly confirmed "local" fill mode qualifies; empty or non-local modes always use remotePacer.
func (d *historyDriver) useLocalHistoryPace() bool {
	return d.localPacer != nil && d.info.HistoryFill == "local"
}

// pagePacer returns the pacer governing the next archive.history call.
func (d *historyDriver) pagePacer() *historyPacer {
	if d.useLocalHistoryPace() {
		d.localPaceUsed = true
		return d.localPacer
	}
	return d.remotePacer
}

// activateSlowStart applies kb_history_resume(slow=true)'s two-hour slow window to both tracks from the first call.
func (d *historyDriver) activateSlowStart(until time.Time) {
	for _, pc := range []*historyPacer{d.remotePacer, d.localPacer} {
		if pc == nil {
			continue
		}
		pc.slowPending, pc.slowUntil = false, until
		pc.mult = max(pc.mult, pc.maxMult())
	}
}

// preparePacer inspects pc's readiness at now without sleeping (used when local history reads and remote anchor
// searches run side by side). If pc has an active notBefore, enters a quiet period, or owes a rest, it commits
// pc.notBefore/pc.waiting, logs and persists once, and returns (end, state). Otherwise it schedules pc.nextCall for
// the next normal interval and returns (pc.nextCall, "").
func (d *historyDriver) preparePacer(pc *historyPacer, now time.Time) (time.Time, string) {
	if pc == nil {
		return now, ""
	}
	if pc.notBefore.After(now) {
		state := pc.waiting
		if state == "" {
			state = "resting"
		}
		return pc.notBefore, state
	}
	if !pc.notBefore.IsZero() {
		pc.notBefore, pc.waiting, pc.notBeforeLogged = time.Time{}, "", false
	}
	if end := pc.quietUntil(now); !end.IsZero() {
		pc.notBefore, pc.waiting, pc.notBeforeLogged = end, "quiet", true
		d.log(logLine{Event: "rest", historyReason: NewReason("quiet")})
		d.persistPaceStates()
		return end, "quiet"
	}
	if rest, why := pc.rest(now); rest > 0 {
		end := now.Add(rest)
		pc.notBefore, pc.waiting, pc.notBeforeLogged = end, "resting", true
		unit, val := historyRestArg(rest)
		d.log(logLine{Event: "rest", historyReason: NewReason(why, unit, val)})
		d.persistPaceStates()
		return end, "resting"
	}
	if pc.ready {
		return now, ""
	}
	if pc.nextCall.IsZero() {
		pc.armNextCall(now)
	}
	return pc.nextCall, ""
}

// An anchor wait can yield to newly available local work without clearing the remote deadline.
var errLocalWorkReady = errors.New("local history work ready")

// wait waits dur in steps, going through the gate at each: a stop, or the import turned off, ends it early. A wait
// with a state (a rest, a pause, a quiet period) is kept in status.json, so a restart waits out what is left of it.
// Source-level pauses ("paused") apply to both pacers while preserving any longer per-pacer quiet/rest deadline;
// pacer-local waits ("resting", "quiet") update only pc.
func (d *historyDriver) wait(ctx context.Context, pc *historyPacer, dur time.Duration, state string, why historyReason) error {
	if dur <= 0 {
		return d.gate(ctx)
	}
	end := d.now().Add(dur)
	type savedWait struct {
		pc     *historyPacer
		until  time.Time
		state  string
		logged bool
	}
	var saved []savedWait
	if state != "" {
		d.lastOK = false
		switch {
		case state == "paused":
			for _, p := range []*historyPacer{d.remotePacer, d.localPacer} {
				if p == nil {
					continue
				}
				saved = append(saved, savedWait{pc: p, until: p.notBefore, state: p.waiting, logged: p.notBeforeLogged})
				p.notBefore, p.waiting, p.notBeforeLogged = end, "paused", true
			}
		case state != "retry_wait" && pc != nil:
			// Retry deadlines belong to individual chats. Restoring one as a source-wide
			// pace restriction would block newly available work after a restart.
			pc.notBefore, pc.waiting, pc.notBeforeLogged = end, state, true
		}
		d.setStatus(d.source, func(st *sourceStatus) {
			st.State = state
			st.Until = end.UTC()
			if state == "paused" && why.Code != "" {
				st.LastPause = &statusEvent{At: d.now().UTC(), historyReason: why}
			}
			d.savePaceStates(st)
		})
	}
	for {
		if err := d.gate(ctx); err != nil {
			return err
		}
		if d.pollDeferred != nil && (state != "" || dur >= historyWaitStep) {
			ready, err := d.pollDeferred(ctx)
			if err != nil {
				return err
			}
			if ready {
				if state == "retry_wait" {
					break
				}
				if d.inAnchorStep && pc == d.remotePacer && (state == "quiet" || state == "resting") && d.useLocalHistoryPace() {
					d.setStatus(d.source, func(st *sourceStatus) { st.State, st.Until = "running", time.Time{} })
					return errLocalWorkReady
				}
			}
		}
		left := end.Sub(d.now())
		if left <= 0 {
			break
		}
		if err := d.sleep(ctx, min(left, historyWaitStep)); err != nil {
			return err
		}
	}
	if state != "" {
		now := d.now()
		switch {
		case state == "paused":
			for _, s := range saved {
				if s.until.After(now) && s.state != "paused" {
					s.pc.notBefore, s.pc.waiting, s.pc.notBeforeLogged = s.until, s.state, s.logged
				} else {
					s.pc.notBefore, s.pc.waiting, s.pc.notBeforeLogged = time.Time{}, "", false
				}
			}
		case state != "retry_wait" && pc != nil:
			pc.notBefore, pc.waiting, pc.notBeforeLogged = time.Time{}, "", false
		}
		d.setStatus(d.source, func(st *sourceStatus) {
			st.State = "running"
			st.Until = time.Time{}
			d.savePaceStates(st)
		})
	}
	return nil
}

// paced waits what pc says before the next call: any carried-over rest/pause on pc, a quiet period, a rest that is
// due, then the interval.
func (d *historyDriver) paced(ctx context.Context, pc *historyPacer, image bool) error {
	if now := d.now(); pc.notBefore.After(now) {
		state := pc.waiting
		if state == "" {
			state = "resting"
		}
		if !pc.notBeforeLogged {
			d.log(logLine{Event: "rest", historyReason: NewReason("carried_over", "state", state)})
		}
		if err := d.wait(ctx, pc, pc.notBefore.Sub(now), state, historyReason{}); err != nil {
			return err
		}
	} else if !pc.notBefore.IsZero() {
		pc.notBefore, pc.waiting, pc.notBeforeLogged = time.Time{}, "", false
	}
	if end := pc.quietUntil(d.now()); !end.IsZero() {
		d.log(logLine{Event: "rest", historyReason: NewReason("quiet")})
		if err := d.wait(ctx, pc, end.Sub(d.now()), "quiet", historyReason{}); err != nil {
			return err
		}
	}
	if rest, why := pc.rest(d.now()); rest > 0 {
		unit, val := historyRestArg(rest)
		d.log(logLine{Event: "rest", historyReason: NewReason(why, unit, val)})
		if err := d.wait(ctx, pc, rest, "resting", historyReason{}); err != nil {
			return err
		}
	}
	if !pc.ready && pc.nextCall.IsZero() {
		pc.armNextCall(d.now())
	}
	until := pc.nextCall
	if image {
		// Images have their own interval and cannot bypass a pending cooldown.
		if at := d.now().Add(pc.interval(true, d.now())); at.After(until) {
			until = at
		}
	}
	if err := d.wait(ctx, nil, until.Sub(d.now()), "", historyReason{}); err != nil {
		return err
	}
	pc.nextCall, pc.ready = time.Time{}, true
	return nil
}

// Call is what a call came to: the call's own error (nil: an answer), and what its duration asks for after
// the answer is handled (a rest before the next call, or a stop).
type Call struct {
	err      error
	rest     time.Duration
	stop     *Halt
	pacer    *historyPacer
	method   string
	chat     string // its hash
	prevOK   bool   // the call before it went through, with only the interval between (lastOK)
	chatSlow bool   // isolated slow empty deferred call for this chat
}

// Classify is what the call's error means. A source that answers not ready right after a call of ours went through
// is taken as made unready by it (docs/assistant/knowledge.md "Errors and stops"): that stops, where not ready otherwise
// pauses.
func (c Call) Classify() (historyOutcome, string) {
	o, code := Classify(c.err)
	if code == "not_ready" && c.prevOK {
		return historyStopIt, code
	}
	return o, code
}

// stopWhy is the reason a call's stop-class error stops the import for.
func (c Call) stopWhy(code string) historyReason {
	r := NewReason("call_unknown_code", "code", code, "method", c.method, "chat", c.chat)
	switch {
	case code == "not_ready":
		r.Code = "not_ready_after_call"
	case historyTimeoutCode(code):
		r.Code = "call_timeout"
	case code == "connection_closed":
		r.Code = "call_connection_closed"
	case code == "error":
		r.Code = "call_no_code"
	}
	return r
}

// query holds the final limit after the last gate. record runs after timing the
// request so that merging a search page does not inflate the source latency.
type callDetails struct {
	query   *history.HistoryQuery
	page    *history.HistoryPage
	anchors *history.HistoryAnchors
	record  func(*logLine)
}

type historyRequest func(context.Context) (n int, result, pace string, err error)

// call makes one call of method for chat (its id, hashed in the log) after pc's wait: one in flight, never
// cancelled by a stop (its context only ends on its own timeout), logged, timed and judged. f returns how many items
// the answer had, its result and its pace for the log. An error from call itself means no call was made: the gate or
// the pace's wait ended the run.
func (d *historyDriver) call(ctx context.Context, pc *historyPacer, method, filing, chat string, image bool, f historyRequest) (Call, error) {
	return d.callWithDetails(ctx, pc, method, filing, chat, image, callDetails{}, f)
}

func (d *historyDriver) callWithDetails(ctx context.Context, pc *historyPacer, method, filing, chat string, image bool, details callDetails, f historyRequest) (Call, error) {
	if pc == nil {
		pc = d.remotePacer
	}
	if pc == d.localPacer {
		d.localPaceUsed = true
	}
	// A hit leaves the remote interval paid. Respect local batch and I/O
	// limits before another potential hit, then check remote safety last.
	if method == "history" && pc == d.remotePacer && pc.ready && d.localPacer != nil {
		if err := d.paced(ctx, d.localPacer, false); err != nil {
			return Call{}, err
		}
	}
	if err := d.paced(ctx, pc, image); err != nil {
		return Call{}, err
	}
	// A tool can hold the call lock for a full request timeout. If we had
	// to queue behind it, the gate at the end of pacing may now be stale.
	for {
		if !d.calls.TryLock() {
			d.calls.Lock()
			if err := d.gate(ctx); err != nil {
				d.calls.Unlock()
				return Call{}, err
			}
		}
		// The interval or lock wait can cross a quiet boundary or a long-rest deadline.
		now := d.now()
		if pc.quietUntil(now).IsZero() && !pc.longRestDue(now) {
			break
		}
		d.calls.Unlock()
		if err := d.paced(ctx, pc, false); err != nil {
			return Call{}, err
		}
	}
	if !d.connected() {
		d.calls.Unlock()
		return Call{}, halt(false, "not_connected")
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), d.timeout)
	start := d.now()
	if pc.slowPending { // kb_history_resume with slow: the two slow hours start with the first call
		until := start.Add(historySlowStart)
		d.activateSlowStart(until)
		d.setStatus(d.source, func(st *sourceStatus) { st.SlowPending, st.SlowUntil = false, until.UTC() })
	}
	n, result, pace, err := f(cctx)
	took := d.now().Sub(start)
	if err != nil && errors.Is(cctx.Err(), context.DeadlineExceeded) {
		err = context.DeadlineExceeded
	}
	cancel()
	d.calls.Unlock()
	if err != nil {
		result = ErrCode(err)
	}
	hash := historyHash(d.key, filing, chat)
	line := logLine{Method: method, Chat: hash, MS: took.Milliseconds(), Result: result, N: n, Pace: pace}
	if err == nil && result == "ok" && details.record != nil {
		details.record(&line)
	}
	// A page hint never overrides a failed call or a source pacing signal.
	if method == "history" && details.page != nil && details.page.LocalOnly && err == nil && details.page.Pace == nil && d.localPacer != nil {
		pc = d.localPacer
		d.localPaceUsed = true
	} else if pc == d.localPacer && d.remotePacer != nil &&
		((method == "history" && !d.useLocalHistoryPace()) ||
			(method == "history_anchors" && d.localAnchorSeedDisabled)) {
		pc = d.remotePacer
	}
	if pc == d.localPacer {
		line.Track = "local"
	} else {
		line.Track = "remote"
	}
	if method == "history" {
		d.lastStepLocal = pc == d.localPacer
	}
	d.log(line)
	line.At, line.Source = d.now().UTC(), d.source
	out := Call{err: err, pacer: pc, method: method, chat: hash, prevOK: d.lastOK}
	d.lastOK = err == nil && pace == ""
	if d.lastOK {
		d.pausedSince = time.Time{}
	}
	singlePoint := details.query != nil && details.query.Limit == 1
	isolateChat := ""
	if canIsolateDeferredSlow(method, err, details) {
		isolateChat = hash
	}
	v := pc.observeCallForChat(isolateChat, method, result, n, singlePoint, took, d.now())
	if v.stop.Code == "very_slow_twice" && err == nil && (chatReadTimeout(details.page) || anchorSearchTimeout(details.anchors)) {
		// A connector's coded read timeout (a single chat's page deferred with retry, or an anchor search
		// paced with read_timeout) is not the source slowing down for good: the chat backs off on its own
		// retry schedule and the search goes again from the same cursor. Rest the source once more for the
		// longest very-slow rest instead of stopping every chat; any other very slow pair still stops.
		v = pc.restInsteadOfStop(method, took, d.now())
	}
	pc.armNextCall(d.now())
	out.rest = v.rest
	out.chatSlow = v.isolatedDeferredSlow
	if v.stop.Code != "" {
		out.stop = HaltWhy(true, v.stop)
	}
	d.setStatus(d.source, func(st *sourceStatus) {
		st.LastCall = &line
		st.Calls++
		slow := v.note
		if v.stop.Code != "" {
			slow = v.stop // The second very slow request stops the import without another backoff.
		}
		if slow.Code != "" {
			st.LastSlow = &statusEvent{At: d.now().UTC(), historyReason: slow}
			// Use the pacer charged by observe, including a local read redirected to remote.
			if pc == d.localPacer {
				st.LocalLastSlow = st.LastSlow
			} else {
				st.RemoteLastSlow = st.LastSlow
			}
		}
		d.savePaceStates(st)
	})
	if v.note.Code != "" {
		d.log(logLine{Event: "slow", historyReason: v.note})
	}
	return out, nil
}

// canIsolateDeferredSlow reports whether a history response will actually enter the per-chat
// retry cooldown path in answered() rather than continuing immediately, hard-deferring, or
// handling a call error. Call errors (even with wire code "deferred"), non-retryable or
// visibility_excluded hard-deferrals, advancing history_cursor_unknown pages (which page()
// clears back to non-deferred), and certified around-proof pages (which stepPositionalMode
// covers without calling answered()) keep full global pacing protection.
func canIsolateDeferredSlow(method string, err error, details callDetails) bool {
	if err != nil || method != "history" || details.page == nil {
		return false
	}
	p := details.page
	if !isRetryableDeferredPage(*p) || p.Pace != nil || p.Unreadable || len(p.Messages) != 0 {
		return false
	}
	if details.query != nil {
		if p.Advances(*details.query) || isAroundProofPage(*details.query, *p) {
			return false
		}
	}
	return true
}

// chatReadTimeout says a history page is a connector's coded single-chat read timeout: deferred with retry and
// the stable reason read_timeout, nothing written.
func chatReadTimeout(p *history.HistoryPage) bool {
	return p != nil && p.Deferred && p.Retry && p.DeferredReason == historyReadTimeoutReason && p.Pace == nil &&
		!p.Unreadable && len(p.Messages) == 0
}

// anchorSearchTimeout says an anchor search's answer is a connector's coded read timeout: no anchors, paced (not
// stopped) with the stable reason read_timeout, so the same cursor is searched again.
func anchorSearchTimeout(a *history.HistoryAnchors) bool {
	return a != nil && a.Pace != nil && !a.Pace.Stop && a.Pace.Reason == historyReadTimeoutReason && len(a.Anchors) == 0
}

// anchorPaced handles an anchor search the source paced (not stopped); the cursor stays, so the same page is searched
// again. A coded read timeout that was very slow rests as the very-slow rule asks (the rest is longer than the pace's
// own wait, and it does not count as a pause); any other pace pauses as before.
func (d *historyDriver) anchorPaced(ctx context.Context, c Call, a *history.HistoryAnchors) error {
	if c.stop != nil {
		return c.stop
	}
	code := paceText(a.Pace)
	wait := d.pauseWait(code)
	if anchorSearchTimeout(a) && c.rest >= wait {
		return d.after(ctx, c)
	}
	return d.pause(ctx, wait, pauseFor(code))
}

// after does what a call's duration asked for, once its answer is handled: stop, or rest.
func (d *historyDriver) after(ctx context.Context, c Call) error {
	if c.stop != nil {
		return c.stop
	}
	if c.rest > 0 {
		pc := c.pacer
		if pc == nil {
			pc = d.remotePacer
		}
		unit, val := historyRestArg(c.rest)
		d.log(logLine{Event: "rest", historyReason: NewReason("slow_rest", unit, val)})
		if d.dualTrack && pc != nil {
			// Record the rest on this pacer so workLoop can continue serving the other track while it rests.
			d.lastOK = false
			pc.notBefore, pc.waiting, pc.notBeforeLogged = d.now().Add(c.rest), "resting", true
			d.persistPaceStates()
			return nil
		}
		return d.wait(ctx, pc, c.rest, "resting", historyReason{})
	}
	return nil
}

// pause waits after a pace hint or a transient error, then the same read goes again; paused longer than two hours
// in a row (nothing went through since), it stops instead.
func (d *historyDriver) pause(ctx context.Context, dur time.Duration, why historyReason) error {
	now := d.now()
	if d.pausedSince.IsZero() {
		d.pausedSince = now
	}
	if now.Add(dur).Sub(d.pausedSince) > historyPauseMost {
		return halt(true, "pause_too_long", "hours", strconv.Itoa(int(historyPauseMost.Hours())), "code", why.Args["code"])
	}
	d.log(logLine{Event: "pause", historyReason: why})
	return d.wait(ctx, nil, dur, "paused", why)
}

// pauseFor is the reason of a pause for code: a source's retry_after (with how long it asked) or a transient code.
func pauseFor(code string) historyReason {
	if ms, ok := strings.CutPrefix(code, "retry_after="); ok {
		n, _ := strconv.ParseInt(ms, 10, 64)
		return NewReason("source_pace", "code", "retry_after", "seconds", strconv.FormatInt(n/1000, 10))
	}
	return NewReason("transient", "code", code)
}

// ---- errors ----

// What an answer or an error means for the import.
type historyOutcome struct{ action string }

var (
	historyPauseIt    = historyOutcome{"pause"}      // wait, then read the same again
	historyStopIt     = historyOutcome{"stop"}       // stop the whole import for a person
	historyChatError  = historyOutcome{"error"}      // this chat cannot be read as asked
	historyUnreadable = historyOutcome{"unreadable"} // skipped, not a failure
	historyDeferred   = historyOutcome{"deferred"}   // wait for a mode that can serve the next range
)

// ErrConnectionClosed signals loss of the connection after a possible read.
var ErrConnectionClosed = errors.New("connection closed")

var historyTransient = map[string]bool{"busy": true, "not_ready": true, "rate_limited": true, "too_many_requests": true}

// Codes that say this one chat cannot be read: gone (unreadable, as a page with unreadable says) or refused.
var historyGone = map[string]bool{"not_found": true, "gone": true, "conversation_not_found": true}
var historyRefused = map[string]bool{"forbidden": true, "permission_denied": true, "no_permission": true, "not_member": true,
	"conversation_not_member": true}

// ErrCode is an error's code for the log and the status: never its message, which may name a chat.
func ErrCode(err error) string {
	var re interface {
		WireError() (string, json.RawMessage)
	}
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case isHistoryQueryErr(err):
		return "query"
	case errors.As(err, &re):
		if code, _ := re.WireError(); code != "" {
			return normCode(code)
		}
	}
	if errors.Is(err, ErrConnectionClosed) {
		return "connection_closed"
	}
	return "error"
}

func normCode(c string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(c)), "-", "_")
}

// errClass is a short word for an error of the import's own (a file), for the log.
func errClass(err error) string {
	switch {
	case errors.Is(err, os.ErrPermission):
		return "permission"
	case errors.Is(err, os.ErrNotExist):
		return "not_found"
	}
	return "error"
}

func isHistoryQueryErr(err error) bool {
	return errors.Is(err, history.ErrQuery) || strings.HasPrefix(err.Error(), history.ErrQuery.Error()+":")
}

// Classify says what err means, with its code. A timeout, a closed connection (the result is unknown, as for a
// timeout) and any code it does not know stop the import: a person looks, nothing is retried by itself.
func Classify(err error) (historyOutcome, string) {
	code := ErrCode(err)
	switch {
	case code == "query":
		return historyChatError, code
	case historyTimeoutCode(code) || code == "connection_closed":
		return historyStopIt, code
	case historyTransient[code]:
		return historyPauseIt, code
	case historyGone[code]:
		return historyUnreadable, code
	case historyRefused[code]:
		return historyChatError, code
	}
	return historyStopIt, code
}

func historyTimeoutCode(code string) bool {
	return strings.Contains(code, "timeout") || strings.Contains(code, "timed_out")
}
