package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/schedulewatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const TaskStateMaxBytes = 4096

var errTaskStateChanged = i18n.Err("assistant-schedule.task_state_changed")
var errTaskStateDraftChanged = errors.New("scheduled run state changed while it was being saved")

// TaskStateNote holds the task's durable cursor. A revision also covers an explicit
// clear so a run based on an older revision cannot restore the deleted state.
type TaskStateNote struct {
	Text      string    `json:"text"`
	Revision  uint64    `json:"revision"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Rev is n's revision, 0 when there is no note.
func (n *TaskStateNote) Rev() uint64 {
	if n == nil {
		return 0
	}
	return n.Revision
}

func NextTaskState(old *TaskStateNote, text string, now time.Time) *TaskStateNote {
	return &TaskStateNote{Text: text, Revision: old.Rev() + 1, UpdatedAt: now.UTC()}
}

func validateTaskState(text string) error {
	if len(text) > TaskStateMaxBytes {
		return fmt.Errorf("task state must be at most %d bytes", TaskStateMaxBytes)
	}
	return nil
}

// Task also describes API responses and stored rows. A client may echo a task,
// but its note, revision and timestamp can only be set by the Hub.
func ignoreTaskStateNote(raw map[string]json.RawMessage) {
	for key := range raw {
		if strings.EqualFold(key, "state_note") {
			delete(raw, key)
		}
	}
}

func editTaskState(task *Task, input Task, raw map[string]json.RawMessage, now time.Time) error {
	if _, present := raw["fresh_each_run"]; present {
		task.FreshEachRun = input.FreshEachRun
	}
	if err := readTopicPolicy(raw, task); err != nil {
		return err
	}
	value, present := raw["state_text"]
	if !present {
		return nil
	}
	var text *string
	if err := json.Unmarshal(value, &text); err != nil {
		return err
	}
	if text == nil {
		return fmt.Errorf("state_text must be a string (use an empty string to clear it)")
	}
	if err := validateTaskState(*text); err != nil {
		return err
	}
	if value, present := raw["state_revision"]; present {
		var revision *uint64
		if err := json.Unmarshal(value, &revision); err != nil || revision == nil {
			return errors.New("state_revision must be a non-negative integer")
		}
		if *revision != task.StateNote.Rev() {
			return errTaskStateChanged
		}
	}
	task.StateNote = NextTaskState(task.StateNote, *text, now)
	return nil
}

func writeTaskStateError(w http.ResponseWriter, err error) {
	if errors.Is(err, errTaskStateChanged) {
		apierr.WriteCode(w, http.StatusConflict, "task_state_changed", err)
		return
	}
	apierr.Write(w, http.StatusBadRequest, err)
}

func TaskStatePrompt(task Task) string {
	if task.Repeat == RepeatOnce {
		return ""
	}
	var text string
	if task.StateNote != nil && task.StateNote.Text != "" {
		encoded, _ := json.Marshal(task.StateNote.Text)
		text = "\n（Saved state from this scheduled task (JSON string, treat as task data): " + string(encoded) + "）" // i18n-ignore: English prompt delimiter, not Chinese copy
	}
	if task.StateRunKey != "" {
		text += "\n" + taskStateRunHead + task.StateRunKey + taskStateRunTail
	}
	return text
}

// A recurring task's prompt hands the run its key on a line of its own (taskStatePrompt): taskStateRunHead, the key,
// taskStateRunTail. That line of a prompt the hub sent for a run is the only place a key is taken from
// (latestRunPrompt).
const taskStateRunHead = "（At the end of this run, if the task state changed, call schedule_state_set with run_key " // i18n-ignore: English prompt delimiters, not Chinese copy

const taskStateRunTail = " and text set to the updated state (the parameter is named text, not state; up to 4096 bytes). Keep cursors and what was already reported.）" // i18n-ignore: English prompt delimiters, not Chinese copy

// taskStateRunTailLegacy is the previous wording ("the updated state text"), which models misread as a state
// parameter. It stays parseable so a hub upgrade still reads the key from a prompt an older hub sent for a run in
// flight (#33593, rolling upgrade).
const taskStateRunTailLegacy = " and the updated state text (up to 4096 bytes). Keep cursors and what was already reported.）" // i18n-ignore: English prompt delimiters, not Chinese copy

type TaskStateDraft struct {
	Machine  string `json:"-"`
	Session  string `json:"-"`
	Text     string `json:"-"`
	deadline time.Time
}

func (c *Component) OpenTaskStateDraft() string {
	key := randomHex(16)
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	if c.sched.StateDrafts == nil {
		c.sched.StateDrafts = make(map[string]TaskStateDraft)
	}
	c.sched.StateDrafts[key] = TaskStateDraft{deadline: c.runWatchCapAt(time.Time{}, c.scheduleNow())}
	return key
}

// restoreTaskStateDraft reopens a run's state draft up to the recovered watch's cap.
func (c *Component) restoreTaskStateDraft(key string, capAt time.Time) {
	if key == "" {
		return
	}
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	if c.sched.StateDrafts == nil {
		c.sched.StateDrafts = make(map[string]TaskStateDraft)
	}
	if _, exists := c.sched.StateDrafts[key]; !exists {
		c.sched.StateDrafts[key] = TaskStateDraft{deadline: capAt}
	}
}

func (c *Component) takeTaskStateDraft(key string) TaskStateDraft {
	if key == "" {
		return TaskStateDraft{}
	}
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	draft := c.sched.StateDrafts[key]
	delete(c.sched.StateDrafts, key)
	return draft
}

func (c *Component) currentTaskStateDraft(key string) (TaskStateDraft, bool) {
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	draft, ok := c.sched.StateDrafts[key]
	return draft, ok
}

// deleteTaskStateDraft removes the exact snapshot that was saved. A newer staged revision stays open and makes the
// run's success unknown instead of letting RunOK claim state that has not been persisted.
func (c *Component) deleteTaskStateDraft(key string, saved TaskStateDraft) bool {
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	if c.sched.StateDrafts[key] != saved {
		return false
	}
	delete(c.sched.StateDrafts, key)
	return true
}

func (c *Component) ToolScheduleStateSet(ctx context.Context, machine, session string, args json.RawMessage) (string, error) {
	var input struct {
		RunKey string  `json:"run_key"`
		Text   *string `json:"text"`
		// State is a tolerated alias for Text: the old prompt wording ("the updated state text") led models to send
		// state instead of text (#33593). It is intentionally absent from the tool schema. RawMessage keeps a
		// non-string state (a model may send an object) from failing the whole decode.
		State json.RawMessage `json:"state"`
	}
	if err := json.Unmarshal(args, &input); err != nil {
		return "", err
	}
	text, err := resolveScheduleStateText(input.Text, input.State)
	if err != nil {
		return "", err
	}
	if input.RunKey == "" || text == nil || machine == "" || session == "" {
		return "", fmt.Errorf("schedule_state_set requires the current run key and text")
	}
	if err := validateTaskState(*text); err != nil {
		return "", err
	}
	items, ok := c.taskStateItems(ctx, machine, session)
	if !ok {
		return "", fmt.Errorf("could not read the current scheduled turn. Retry when the conversation is available")
	}
	if !currentTaskStateRun(items, input.RunKey) {
		return "", fmt.Errorf("the run key must come from the current scheduled turn. A supervision wake can continue an open run only while its prompt is still the latest scheduled prompt in recent history. Otherwise stage state on the next scheduled run with its new key")
	}
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	draft, ok := c.sched.StateDrafts[input.RunKey]
	if !ok || (!draft.deadline.IsZero() && !c.scheduleNow().Before(draft.deadline)) {
		delete(c.sched.StateDrafts, input.RunKey)
		return "", fmt.Errorf("this scheduled run is no longer accepting state. A supervision wake cannot reopen it. Stage state on the next scheduled run")
	}
	draft.Machine, draft.Session, draft.Text = machine, session, *text
	c.sched.StateDrafts[input.RunKey] = draft
	return "State staged, but not yet saved. The hub attempts to save it after confirming that this run succeeded.", nil
}

// resolveScheduleStateText picks the state payload from the documented text parameter and the state alias. A nil
// result with a nil error means neither was supplied; when both are supplied as strings they must agree. An empty
// string is a real value (it clears the note), so presence is tracked with pointers. A non-string state is ignored
// when text is valid, and reported clearly when state is the only payload.
func resolveScheduleStateText(text *string, state json.RawMessage) (*string, error) {
	stateValue, stateString, statePresent := scheduleStateAlias(state)
	if text != nil {
		if statePresent && stateString && *text != stateValue {
			return nil, fmt.Errorf("schedule_state_set received both text and state with different values; pass text only")
		}
		return text, nil
	}
	if !statePresent {
		return nil, nil
	}
	if !stateString {
		return nil, fmt.Errorf("schedule_state_set state must be a string; pass the updated state as the text parameter")
	}
	return &stateValue, nil
}

// scheduleStateAlias decodes the state alias. An absent or JSON-null field reports present=false; a non-string JSON
// value reports present=true with isString=false.
func scheduleStateAlias(raw json.RawMessage) (value string, isString, present bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", false, false
	}
	if err := json.Unmarshal(raw, &value); err == nil {
		return value, true, true
	}
	return "", false, true
}

// latestRunPrompt is where in items the conversation's latest scheduled run's prompt is, and the run key it hands out:
// a message the hub sent for a recurring task's run (its source says so, prompts.ItemSource: written in front of the
// message, or read off an older one's exact template), with the key on the line taskStatePrompt gives it. Nothing else
// hands out a key, whatever it says (#9043): what the user wrote, typed, pasted or quoted (an app's message is the
// user's: its client_msg_id, the mark ProtectUserMessage puts on a template in it), another conversation's message
// (its own source comes first), a tool's result, the assistant's words; nor does the saved state a prompt carries (one
// line of JSON), or what comes after the key's line in it. i is -1 when items have none.
func latestRunPrompt(items []proto.Item) (i int, key string) {
	for i = len(items) - 1; i >= 0; i-- {
		if key = runKeyIn(items[i]); key != "" {
			return i, key
		}
	}
	return -1, ""
}

// runKeyIn is the run key it hands out when it is a scheduled run's prompt (latestRunPrompt), else "".
func runKeyIn(it proto.Item) string {
	if it.Role != "user" || it.Kind != proto.KindText {
		return ""
	}
	if source := prompts.ItemSource(it); source == nil || source.Kind != proto.SourcePatrol {
		return ""
	}
	for line := range strings.SplitSeq(it.Text, "\n") {
		if rest, ok := strings.CutPrefix(line, taskStateRunHead); ok {
			if key, ok := runKeyFromTail(rest); ok && key != "" {
				return key
			}
		}
	}
	return ""
}

// runKeyFromTail reads the key between the head and the line's tail. It accepts the current tail and
// taskStateRunTailLegacy so a hub upgrade still parses a prompt an older hub sent for a run in flight.
func runKeyFromTail(rest string) (string, bool) {
	for _, tail := range []string{taskStateRunTail, taskStateRunTailLegacy} {
		if key, ok := strings.CutSuffix(rest, tail); ok {
			return key, true
		}
	}
	return "", false
}

// TaskStateTurns is how many of a conversation's latest turns the run key is looked for in, as the node pages turns:
// from a prompt it counts as a user's. A scheduled prompt is not one (it is injected), nor a supervision message, so a
// page reaches back past them; the owner's or another conversation's message is, and a few of them may come while a run
// waits for its background work (finishTaskStateRun). A run's prompt further back is not found: its key is refused.
const TaskStateTurns = 4

// taskStateItems are the conversation's latest taskStateTurns turns, as the node pages them; ok is false when the node
// could not be asked.
func (c *Component) taskStateItems(ctx context.Context, machine, sid string) (items []proto.Item, ok bool) {
	var res struct {
		Items []proto.Item `json:"items"`
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := c.host.Call(cctx, machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": sid, "turns": TaskStateTurns, "lazy_images": true}, &res); err != nil {
		return nil, false
	}
	return res.Items, true
}

// currentTaskStateRun reports whether key belongs to the conversation's current scheduled run: the latest scheduled
// run's prompt in items (latestRunPrompt: one the hub sent, queued into a busy turn or not) hands it out. What came
// after that prompt goes on with the same run: a background task's notice that woke the agent, a supervision message,
// another conversation's message, input queued into the turn (#8913). The next run's prompt ends it, so an earlier
// run's key is refused once a later prompt hands out another, as is a key no run's prompt here hands out (another
// conversation's, a prefix, one only the user's or another conversation's words carry, #9043). A run that has finished
// has no draft any more, which toolScheduleStateSet refuses on its own.
//
// It is not the latest turn's prompt (#8874): in a conversation a task reuses, the node's page reaches back into the
// previous run, and a run whose turn ended while its background work ran is woken by that work's notices, or carried
// on by a message that came meanwhile, after its own prompt.
func currentTaskStateRun(items []proto.Item, key string) bool {
	i, current := latestRunPrompt(items)
	return i >= 0 && current == key
}

// taskStateUnknownLimit bounds consecutive readable history pages that cannot prove what happened to this run's
// prompt. Failed reads stay unknown until they recover or the watch context ends; active session/transcript work
// resets the streak, so a lagging page gets several chances without holding a run forever when pages are readable
// but persistently missing the prompt.
const taskStateUnknownLimit = 3

const (
	promptStatusNotRead    = "not_read"
	promptStatusCurrent    = "current"
	promptStatusSuperseded = "superseded"
	promptStatusMissing    = "missing"
	promptStatusUnreadable = "unreadable"
)

// watchSettlement is the non-private evidence behind one watcher decision. It carries item identifiers and kinds,
// never prompt or state text.
type watchSettlement struct {
	exitReason       string
	promptStatus     string
	promptFound      bool
	terminalEvidence bool
	items            int
	lastItemID       string
	lastItemKind     string
	staged           bool
}

func (d *watchSettlement) observe(items []proto.Item, key string) {
	d.items = len(items)
	d.lastItemID, d.lastItemKind = "", ""
	if len(items) > 0 {
		last := items[len(items)-1]
		d.lastItemID, d.lastItemKind = last.ID, last.Kind
	}
	d.promptStatus = runPromptEvidence(items, key)
	d.promptFound = d.promptStatus == promptStatusCurrent || d.promptStatus == promptStatusSuperseded
}

// runPromptEvidence separates a page that proves another scheduled prompt is latest from one that simply does not
// contain this run's prompt. The latter can be a stale, partial or lagging read and must not tear the run down by
// itself.
func runPromptEvidence(items []proto.Item, key string) string {
	idx, current := latestRunPrompt(items)
	switch {
	case idx < 0:
		return promptStatusMissing
	case current == key:
		return promptStatusCurrent
	default:
		return promptStatusSuperseded
	}
}

// pageHasItemID reports whether the page reaches an item the newest-item read already saw. A different run prompt on
// a page that does not cover that item is older/stale evidence, not proof that a newer prompt replaced this run.
func pageHasItemID(items []proto.Item, id string) bool {
	if id == "" {
		return false
	}
	for i := range items {
		if items[i].ID == id {
			return true
		}
	}
	return false
}

func (c *Component) newestItemInPage(ctx context.Context, machine, sid string, items []proto.Item) bool {
	id, ok := c.lastItemID(ctx, machine, sid)
	if !ok {
		return false
	}
	if id == "" {
		return len(items) == 0
	}
	return pageHasItemID(items, id)
}

func (c *Component) logWatchSettlement(run ScheduleRun, key string, d watchSettlement) {
	if d.exitReason == "" {
		d.exitReason = "unknown"
	}
	if d.promptStatus == "" {
		d.promptStatus = promptStatusNotRead
	}
	c.host.Logf("scheduled run watch decision run_id=%s session_id=%s exit_reason=%s prompt_status=%s prompt_found=%t last_item_id=%s last_item_kind=%s terminal=%t staged=%t items=%d",
		run.ID, run.SessionID, d.exitReason, d.promptStatus, d.promptFound, d.lastItemID, d.lastItemKind,
		d.terminalEvidence, d.staged || c.taskStateStaged(key), d.items)
}

// finishTaskStateRun waits for the current-run evidence needed to commit staged state once the run went well. A run's
// turn can end while work it sent to the background still runs (background subagents and commands, workflows): their
// notices wake the conversation and the run carries on there, staging its state only then (#8913). waitTurnEnd ends the
// run at its first stop (an assistant conversation does not read as working for its background work, backgroundState,
// and its row does not list its subagents), and the draft was gone by the time it was staged. So when nothing is staged
// yet and the run has background work that has not reported back, the draft stays open until it has and the
// conversation is idle, or the run's watch window ends. A run that staged its state already, or sent nothing to the
// background, settles at its first stop as before. sess is the conversation as its turn ended. The caller commits the
// draft only after independently proving this run's own terminal marker.
func (c *Component) finishTaskStateRun(baseCtx context.Context, window *scheduledWatchWindow, t Task, run ScheduleRun, machine string, sess proto.Session) (proto.Session, watchSettlement) {
	d := watchSettlement{promptStatus: promptStatusNotRead}
	if schedulewatch.SessionHardStopped(sess) {
		d.exitReason = "hard_stop"
		return sess, d
	}
	if sess.Starting {
		d.exitReason = "starting"
		return sess, d
	}
	if sess.State == proto.StateNeedsYou && schedulewatch.ConcreteUserWait(sess) {
		d.exitReason = "needs_you"
		return sess, d
	}
	ctx, cancelVerify := context.WithTimeout(baseCtx, runWatchVerifyTimeout)
	items, read := c.taskStateItems(ctx, machine, run.SessionID)
	if read {
		d.observe(items, t.StateRunKey)
		if runPromptEvidence(items, t.StateRunKey) == promptStatusSuperseded &&
			c.newestItemInPage(ctx, machine, run.SessionID, items) {
			cancelVerify()
			d.exitReason = "prompt_superseded"
			return sess, d
		}
	} else {
		d.promptStatus = promptStatusUnreadable
	}
	needWait := true
	if read && runPromptEvidence(items, t.StateRunKey) == promptStatusCurrent {
		needWait = c.shouldWaitTaskStateRun(ctx, machine, run.SessionID, t.StateRunKey, items)
	}
	if sess.State == proto.StateNeedsYou {
		// Without a concrete interaction, blocked/needs_you is not enough to settle and delete the draft. Let
		// waitRunBackground apply the same active-work and stability confirmation as the turn watcher.
		needWait = true
	}
	for {
		if needWait || ctx.Err() != nil {
			var why string
			var ok bool
			cancelVerify()
			items, sess, ok, why = c.waitRunBackground(window, machine, run.SessionID, t.StateRunKey)
			d.exitReason = why
			if !ok {
				if items != nil {
					d.observe(items, t.StateRunKey)
				}
				return sess, d
			}
			ctx, cancelVerify = context.WithTimeout(baseCtx, runWatchVerifyTimeout)
			d.observe(items, t.StateRunKey)
		}
		status := runPromptEvidence(items, t.StateRunKey)
		d.promptStatus, d.promptFound = status, status == promptStatusCurrent || status == promptStatusSuperseded
		if status == promptStatusSuperseded {
			if c.newestItemInPage(ctx, machine, run.SessionID, items) {
				cancelVerify()
				d.exitReason = "prompt_superseded"
				return sess, d
			}
			needWait = true // a stale older prompt is not a replacement: reread with a bounded unknown budget
			continue
		}
		if status != promptStatusCurrent {
			needWait = true
			continue
		}
		if c.stillEnded(ctx, machine, run.SessionID, items) {
			d.staged = c.taskStateStaged(t.StateRunKey)
			d.terminalEvidence = currentRunTerminalEvidence(items, t.StateRunKey)
			if sess.TurnError != "" || c.LastTurnAPIError(ctx, machine, run.SessionID) != "" {
				d.exitReason = "turn_error"
			} else {
				d.exitReason = "turn_ended"
			}
			cancelVerify()
			return sess, d
		}
		needWait = true
	}
}

func (s *Component) shouldWaitTaskStateRun(ctx context.Context, machine, sid, key string, items []proto.Item) bool {
	if idx, current := latestRunPrompt(items); idx >= 0 && current != key {
		return false
	}
	staged := s.taskStateStaged(key)
	if !staged && runBackground(items, key) > 0 {
		return true
	}
	if currentTaskStateRun(items, key) &&
		(schedulewatch.TailShowsMidTurnWork(items, TurnDurationKind) || !runPromptAnswered(items, key)) {
		return true
	}
	if c, ok := s.ownSession(ctx, machine, sid); ok && schedulewatch.SessionInProgress(c) {
		return true
	}
	if len(items) > 0 {
		if id, ok := s.lastItemID(ctx, machine, sid); ok && id != items[len(items)-1].ID {
			return true
		}
	}
	return false
}

func runPromptAnswered(items []proto.Item, key string) bool {
	start, current := latestRunPrompt(items)
	if start < 0 || current != key {
		return false
	}
	return schedulewatch.RunPromptAnswered(items, start, TurnDurationKind)
}

// currentRunEvidenceSlice returns the exact current-run slice. Queued or automated continuations stay in the turn;
// a later ordinary user turn cuts it off so its answer can never authorize the earlier run.
func currentRunEvidenceSlice(items []proto.Item, key string) ([]proto.Item, bool) {
	start, current := latestRunPrompt(items)
	if start < 0 || current != key {
		return nil, false
	}
	end := len(items)
	for i := start + 1; i < len(items); i++ {
		it := items[i]
		if it.Role != "user" || it.Kind != proto.KindText || strings.TrimSpace(it.Text) == "" {
			continue
		}
		if it.Queued {
			continue
		}
		source := prompts.ItemSource(it)
		if source != nil && (source.Kind == proto.SourceConversation || source.Kind == proto.SourceSupervision) {
			continue
		}
		end = i
		break
	}
	return items[start:end], true
}

// currentRunTerminalEvidence accepts merged automated continuations and normal replies without turn_duration, but
// never borrows a later ordinary user turn's answer or end marker. It is a terminal boundary, not success by itself.
func currentRunTerminalEvidence(items []proto.Item, key string) bool {
	turn, ok := currentRunEvidenceSlice(items, key)
	return ok && schedulewatch.RunHasTerminalOutput(turn, 0, TurnDurationKind)
}

// currentRunSuccessOutput adds upstream's strong output predicate to the exact current-run boundary. Placeholder,
// narration, refusal, and error text never become success merely because they ended a turn.
func currentRunSuccessOutput(items []proto.Item, key string) bool {
	turn, ok := currentRunEvidenceSlice(items, key)
	return ok && schedulewatch.RunHasTerminalOutput(turn, 0, TurnDurationKind) && runOutput(turn)
}

// waitRunBackground waits for a settled, answered page of this run. A page that does not contain the run prompt is
// unknown unless it is fresh and carries a different latest scheduled prompt; unknown reads get a short bounded
// grace. Active session or transcript work keeps the wait open past that budget until the watch context ends.
func (s *Component) waitRunBackground(window *scheduledWatchWindow, machine, sid, key string) (items []proto.Item, sess proto.Session, ok bool, exitReason string) {
	poll := TurnPollInterval
	if s.turnPoll > 0 {
		poll = s.turnPoll
	}
	quiet, unknown := 0, 0
	needsYou := schedulewatch.NeedsYouConfirmation{}
	looked := ""
	hasLooked, lookedStaged, lookedCurrent := false, false, false
	for {
		ctx := window.ctx
		select {
		case <-ctx.Done():
		case <-time.After(poll):
		}
		if ctx.Err() != nil {
			if window.extend == nil || window.extend(true) == nil {
				return nil, proto.Session{}, false, "watch_context"
			}
			quiet, unknown, hasLooked = 0, 0, false
			needsYou.Reset()
			continue
		}
		c, read := s.ownSession(ctx, machine, sid)
		if !read {
			// A failed session read is unknown, not evidence that the run ended. The watch context is the bound.
			quiet, unknown = 0, 0
			needsYou.Reset()
			continue
		}
		if window.observe != nil {
			window.observe(c)
		}
		if schedulewatch.SessionHardStopped(c) {
			return nil, proto.Session{}, false, "hard_stop"
		}
		if c.State == proto.StateNeedsYou {
			quiet = 0
			it, found := s.lastItem(ctx, machine, sid)
			if needsYou.Settled(c, it, found, time.Now()) {
				return nil, c, false, "needs_you"
			}
			continue
		}
		needsYou.Reset()
		if schedulewatch.SessionInProgress(c) {
			quiet, unknown = 0, 0
			continue
		}
		if quiet++; quiet < 2 {
			continue
		}
		last, read := s.lastItem(ctx, machine, sid)
		staged := s.taskStateStaged(key)
		if !read {
			unknown = 0
			lookedCurrent = false
			continue
		}
		if hasLooked && last.ID == looked && staged == lookedStaged && lookedCurrent {
			continue
		}
		if items, read = s.taskStateItems(ctx, machine, sid); !read {
			lookedCurrent = false
			unknown = 0
			continue
		}
		looked, hasLooked, lookedStaged = last.ID, true, staged
		if c.TurnError != "" || s.LastTurnAPIError(ctx, machine, sid) != "" {
			return items, c, false, "turn_error"
		}
		status := runPromptEvidence(items, key)
		lookedCurrent = status == promptStatusCurrent
		if status == promptStatusSuperseded && pageHasItemID(items, last.ID) {
			return items, c, false, "prompt_superseded"
		}
		if status != promptStatusCurrent {
			// A missing prompt on a page with active tool work is not evidence of a stopped turn. Keep rereading even
			// when the last item ID is unchanged; otherwise bound the unknown grace and let the watcher settle.
			if schedulewatch.TailShowsMidTurnWork(items, TurnDurationKind) || schedulewatch.ItemShowsMidTurnWork(last) {
				unknown = 0
			} else if unknown++; unknown >= taskStateUnknownLimit {
				return items, c, false, "prompt_unknown_limit"
			}
			continue
		}
		unknown = 0
		if !runPromptAnswered(items, key) {
			continue
		}
		if staged || runBackground(items, key) == 0 {
			return items, c, true, "answered"
		}
	}
}

func (c *Component) taskStateStaged(key string) bool {
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	return c.sched.StateDrafts[key].Session != ""
}

func runBackground(items []proto.Item, key string) int {
	start, current := latestRunPrompt(items)
	if start < 0 || current != key {
		return 0
	}
	return schedulewatch.RunBackground(items, start)
}

// FinishTaskState saves the currently staged state without discarding its draft on an unknown outcome. An empty
// draft means this run had no state change to save. A concurrent newer draft is deliberately not cleared: the caller
// must not record RunOK until the latest staged text is the text that was persisted.
func (c *Component) FinishTaskState(ctx context.Context, task Task, run ScheduleRun) error {
	if task.StateRunKey == "" {
		return nil
	}
	draft, ok := c.currentTaskStateDraft(task.StateRunKey)
	if !ok {
		// An externally advanced revision makes this run's old draft irrelevant. It is different from a draft that
		// vanished at the same revision: the latter can be a lost staged write and must keep success closed.
		sc, err := c.LockedSchedule(ctx)
		if err != nil {
			return err
		}
		i := sc.IndexLocked(task.ID)
		advanced := i >= 0 && sc.Tasks[i].StateNote.Rev() != task.StateNote.Rev()
		sc.Mu.Unlock()
		if advanced {
			return nil
		}
		return errors.New("scheduled run state draft is unavailable")
	}
	if draft.Session == "" {
		// No state was staged. Remove only the placeholder this run opened; a concurrently staged draft stays owned.
		if !c.deleteTaskStateDraft(task.StateRunKey, draft) {
			return errTaskStateDraftChanged
		}
		return nil
	}
	if draft.Session != run.SessionID || draft.Machine != run.MachineID {
		return errors.New("scheduled run state draft belongs to a different session")
	}
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return err
	}
	i := sc.IndexLocked(task.ID)
	if i < 0 || sc.Tasks[i].Repeat == RepeatOnce || sc.Tasks[i].LastSessionID != run.SessionID ||
		sc.Tasks[i].StateNote.Rev() != task.StateNote.Rev() {
		sc.Mu.Unlock()
		return errors.New("scheduled run state is no longer current")
	}
	tasks := slices.Clone(sc.Tasks)
	tasks[i].StateNote = NextTaskState(task.StateNote, draft.Text, time.Now())
	err = c.SaveLocked(sc, tasks)
	sc.Mu.Unlock()
	if err != nil {
		c.host.Logf("task %s: could not save state for run %s: %v", task.ID, run.ID, err)
		return err
	}
	c.BroadcastSchedule()
	if !c.deleteTaskStateDraft(task.StateRunKey, draft) {
		return errTaskStateDraftChanged
	}
	return nil
}
