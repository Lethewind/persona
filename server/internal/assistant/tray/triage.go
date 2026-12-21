package tray

import (
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The To-dos page's time lines (lib/todo-triage.ts): a task with no move for 48 hours shelves, and a finished one is
// Just finished for 24.
const (
	shelveAfter = 48 * time.Hour
	justDone    = 24 * time.Hour
	prFreshFor  = 15 * time.Minute
)

// The To-dos page's sections (lib/todo-triage.ts TriageSection).
const (
	sectionWaiting   = "waiting"
	sectionWorking   = "working"
	sectionParked    = "parked"
	sectionOther     = "other"
	sectionJustDone  = "just_done"
	sectionCheck     = "check"
	sectionShelved   = "shelved"
	sectionDone      = "done"
	sectionCancelled = "cancelled"
)

// The rules that place a to-do (lib/todo-triage.ts TriageRule).
const (
	ruleFailedStart    = "failed_start"
	ruleCancelled      = "cancelled"
	ruleSuperseded     = "superseded"
	ruleAgentAsks      = "agent_asks"
	ruleOwnerDecides   = "owner_decides"
	ruleDeliveryOK     = "delivery_ok"
	ruleAgentRunning   = "agent_running"
	ruleParked         = "parked"
	ruleClosed         = "closed"
	ruleAccepted       = "accepted"
	ruleFinishedUnseen = "finished_unseen"
	ruleSeen           = "seen"
	rulePROpen         = "pr_open"
	ruleStale          = "stale"
	ruleRest           = "rest"
)

// placed is where a to-do shows on the To-dos page: its section, the rule that put it there, and the last moment
// anything of it moved, in ms (0 when nothing says).
type placed struct {
	section, rule string
	last          int64
}

// A to-do's bucket for every count of open work (lib/todo-triage.ts TodoBucket): open counts, shelved folds, closed
// is finished. A plan task with no to-do yet is start while its plan waits for Start.
const (
	bucketOpen    = "open"
	bucketShelved = "shelved"
	bucketClosed  = "closed"
	bucketStart   = "start"
)

// lastActivity is the last moment the to-do or one of its Agents moved; restored is the owner's restore from shelved
// (lib/todo-triage.ts lastActivity).
func (b *book) lastActivity(t *todo) int64 {
	last := max(ms(t.UpdatedAt), ms(t.CreatedAt), ms(t.ReopenedAt), ms(t.DoneAt), ms(t.RestoredAt))
	if sup := t.Supervision; sup != nil {
		last = max(last, ms(sup.UpdatedAt))
		if sup.Progress != nil {
			last = max(last, ms(sup.Progress.At))
		}
		if r := latestReview(sup); r != nil {
			last = max(last, ms(r.At))
		}
	}
	if t.Delivery != nil {
		last = max(last, ms(t.Delivery.At))
	}
	if t.Ask != nil {
		last = max(last, ms(t.Ask.AskedAt))
	}
	for _, a := range t.Agents {
		if !a.ReleasedAt.IsZero() {
			continue
		}
		if s := b.session(string(a.MachineID), string(a.SessionID)); s != nil {
			last = max(last, ms(s.UpdatedAt), ms(s.StateSince))
		}
	}
	return last
}

// dueBy is the moment a to-do is due by, in ms: its due_at, or the end of its due day in the owner's zone; false
// without either (lib/todos.ts todoDueBy).
func dueBy(t *todo, loc *time.Location) (int64, bool) {
	if !t.DueAt.IsZero() {
		return ms(t.DueAt), true
	}
	day, err := time.ParseInLocation(time.DateOnly, t.DueDate, loc)
	if err != nil {
		return 0, false
	}
	return ms(day.AddDate(0, 0, 1).Add(-time.Second)), true
}

// shelvable says a to-do may shelve at all: a task (an Agent was linked, or a conversation handed it out) with no due
// date ahead, never an open concern.
func shelvable(t *todo, now int64, loc *time.Location) bool {
	if t.Kind == "concern" {
		return false
	}
	if due, ok := dueBy(t, loc); ok && due >= now {
		return false
	}
	return len(t.Agents) > 0 || t.Origin != ""
}

// normalizedPR is a pull request's link without its fragment, query and trailing slashes, in lower case.
func normalizedPR(url string) string {
	u := strings.TrimSpace(url)
	if i := strings.IndexAny(u, "#?"); i >= 0 {
		u = u[:i]
	}
	return strings.ToLower(strings.TrimRight(u, "/"))
}

// openMergePRs are the to-do's pull requests whose fresh facts say open and not a draft (lib/todos.ts openMergePRs).
func openMergePRs(t *todo, now int64) []assistantwire.TrayPR {
	fresh := func(f *assistantwire.TrayPR) bool {
		checked := ms(f.CheckedAt)
		return checked != 0 && now-checked >= 0 && now-checked <= prFreshFor.Milliseconds() && f.State == "open" && !f.Draft
	}
	var out []assistantwire.TrayPR
	if cur := t.PRStatus; cur != nil && t.PRURL != "" && normalizedPR(t.PRURL) == normalizedPR(cur.URL) && fresh(cur) {
		out = append(out, *cur)
	}
	for i := range t.OtherPRs {
		f := &t.OtherPRs[i]
		if normalizedPR(f.URL) != normalizedPR(t.PRURL) && fresh(f) {
			out = append(out, *f)
		}
	}
	return out
}

// hasActiveAgentWork says one of the to-do's Agents works, waits between rounds or runs background work.
func (b *book) hasActiveAgentWork(t *todo) bool {
	for _, a := range t.Agents {
		if !a.ReleasedAt.IsZero() || a.StartError != "" {
			continue
		}
		if s := b.session(string(a.MachineID), string(a.SessionID)); s != nil && s.BackgroundWorking {
			return true
		}
		if st := b.status(withAgents(t, []assistantwire.TrayAgent{a})); st == statusWorking || st == statusWaiting {
			return true
		}
	}
	return false
}

// waitingForMerge says a fresh open non-draft pull request of the to-do waits with no active Agent or owner decision.
func (b *book) waitingForMerge(t *todo, now int64) bool {
	if !t.DoneAt.IsZero() || len(openMergePRs(t, now)) == 0 {
		return false
	}
	switch b.status(t) {
	case statusFailed, statusNeedsYou, statusInterrupted, statusWorking, statusWaiting:
		return false
	}
	if b.hasActiveAgentWork(t) || reviewState(t) == reviewUserCheck {
		return false
	}
	return decisionDismissed(t) || !waitsForOwner(t)
}

// triage is a to-do's place by the To-dos SOP's decision table, the first rule that holds
// (docs/assistant/todo-status-sop.md, lib/todo-triage.ts triage). superseded: a failed start whose work finished in a
// related to-do.
func (b *book) triage(t *todo, now int64, loc *time.Location, superseded bool) placed {
	p, _ := b.triageDetail(t, now, loc, superseded)
	return p
}

// triageDetail runs triage and also reports whether the result or finishedAt(t, p) depends on lastActivity(t)
// (the only place Session.UpdatedAt is read).
func (b *book) triageDetail(t *todo, now int64, loc *time.Location, superseded bool) (placed, bool) {
	var last int64
	var lastComputed bool
	getLast := func() int64 {
		if !lastComputed {
			last = b.lastActivity(t)
			lastComputed = true
		}
		return last
	}
	status := b.status(t)
	review := reviewState(t)
	seenAt := ms(t.SeenAt)
	seen := func(at int64) bool { return seenAt > 0 && seenAt >= at }
	fresh := func(at int64) bool { return now-at < justDone.Milliseconds() && !seen(at) }
	ask := openAsk(t)
	at := func(section, rule string) (placed, bool) {
		return placed{section: section, rule: rule, last: last}, lastComputed
	}
	done := !t.DoneAt.IsZero()
	concern := t.Kind == "concern" && !done

	if cancelled(t) {
		return at(sectionCancelled, ruleCancelled)
	}
	if status == statusFailed {
		switch {
		case superseded:
			if t.DoneAt.IsZero() {
				getLast()
			}
			return at(sectionDone, ruleSuperseded)
		case now-getLast() < shelveAfter.Milliseconds():
			return at(sectionWaiting, ruleFailedStart)
		case concern:
			return at(sectionOther, ruleRest)
		}
		return at(sectionDone, ruleFailedStart)
	}
	if status == statusNeedsYou || status == statusInterrupted {
		return at(sectionWaiting, ruleAgentAsks)
	}
	if !done && review == reviewUserCheck {
		return at(sectionWaiting, ruleOwnerDecides)
	}
	if !decisionHidden(t) && waitsForOwner(t) {
		return at(sectionWaiting, ruleOwnerDecides)
	}
	if d := heldDelivery(t); d != nil && d.Unblock == "user" {
		return at(sectionWaiting, ruleDeliveryOK)
	}
	if t.Wait != nil && !done {
		if t.Wait.Kind == assistantwire.TodoWaitKindPrMerge {
			return at(sectionParked, rulePROpen)
		}
		return at(sectionParked, ruleParked)
	}
	finished := status == statusUnread || review == reviewPending || (ask != nil && (ask.Outcome == "" || ask.Outcome == "done"))
	acceptanceRequired := review == reviewPending || (t.Supervision != nil && t.Supervision.Supervisor != "")
	live := t.Delivery != nil && t.Delivery.State == "live"
	settled := !concern && (acceptanceStands(t) || live)
	if !settled && b.waitingForMerge(t, now) {
		unseenFinished := finished && review != reviewParked && (acceptanceRequired || seenAt == 0 || !seen(getLast()))
		if !unseenFinished {
			return at(sectionParked, rulePROpen)
		}
	}
	if status == statusWorking || status == statusWaiting {
		return at(sectionWorking, ruleAgentRunning)
	}
	if done {
		if t.Kind == "concern" && fresh(ms(t.DoneAt)) {
			return at(sectionJustDone, ruleClosed)
		}
		return at(sectionDone, ruleClosed)
	}
	if !settled && b.hasActiveAgentWork(t) {
		return at(sectionWorking, ruleAgentRunning)
	}
	if review == reviewParked {
		return at(sectionParked, ruleParked)
	}
	if !concern && acceptanceStands(t) {
		return at(sectionDone, ruleAccepted)
	}
	if !concern && live {
		if ms(t.Delivery.At) == 0 {
			getLast()
		}
		return at(sectionJustDone, ruleFinishedUnseen)
	}
	if finished && (acceptanceRequired || !seen(getLast())) {
		getLast()
		return at(sectionJustDone, ruleFinishedUnseen)
	}
	if shelvable(t, now, loc) && now-getLast() >= shelveAfter.Milliseconds() {
		return at(sectionShelved, ruleStale)
	}
	if finished && !concern {
		getLast()
		return at(sectionCheck, ruleSeen)
	}
	getLast()
	return at(sectionOther, ruleRest)
}

// countsAsOpen says the to-do counts as open: not closed, accepted or shelved; a failed start while it waits on the
// owner (lib/todo-triage.ts countsAsOpen).
func countsAsOpen(t *todo, p placed) bool {
	if p.rule == ruleFailedStart {
		return p.section == sectionWaiting
	}
	if !t.DoneAt.IsZero() || p.section == sectionCancelled || p.section == sectionShelved || p.section == sectionDone {
		return false
	}
	return p.rule != ruleAccepted
}

// bucket is where the to-do stands for every count of open work (lib/todo-triage.ts todoBucket).
func bucket(t *todo, p placed) string {
	switch {
	case countsAsOpen(t, p):
		return bucketOpen
	case p.section == sectionShelved:
		return bucketShelved
	}
	return bucketClosed
}

// finishedAt is when a to-do the triage filed with the finished ones finished, in ms: its close, its accepting review,
// its deploy, else its last move (lib/todo-triage.ts finishedAt).
func finishedAt(t *todo, p placed) int64 {
	switch p.rule {
	case ruleClosed:
		return ms(t.DoneAt)
	case ruleAccepted:
		if r := latestReview(t.Supervision); r != nil {
			return ms(r.At)
		}
		return 0
	case ruleFinishedUnseen:
		if t.Delivery != nil && t.Delivery.State == "live" {
			if at := ms(t.Delivery.At); at != 0 {
				return at
			}
		}
		return p.last
	case ruleSuperseded:
		if at := ms(t.DoneAt); at != 0 {
			return at
		}
		return p.last
	}
	return p.last
}

// viewKnown says the to-do has a view whose section and reason this build knows.
func viewKnown(t *todo) bool {
	v := t.View
	return v != nil && slices.Contains(assistantwire.TodoListSections, v.Section) && slices.Contains(assistantwire.TodoReasons, v.Reason)
}

// hubNeedsYou is whether the hub counts the to-do in its needs_you: its view's section is Needs you, it is not quiet,
// and it is not a step an open parent carries; ok is false without a view this build reads (lib/todo-triage.ts).
func hubNeedsYou(t *todo, open func(wireids.TodoID) bool) (needs, ok bool) {
	if !viewKnown(t) {
		return false, false
	}
	if t.View.Section != assistantwire.TodoListSectionNeedsYou || t.Quiet || closedForHistory(t) {
		return false, true
	}
	return !(t.PartOf != "" && t.PartOf != t.ID && !strings.HasPrefix(string(t.ID), "todo_od_") && open(t.PartOf)), true
}

// openByView says a to-do of the list is still open by its view (one with no view: not done).
func openByView(byID map[wireids.TodoID]*todo) func(wireids.TodoID) bool {
	return func(id wireids.TodoID) bool {
		t := byID[id]
		if t == nil || closedForHistory(t) {
			return false
		}
		if t.View != nil {
			return t.View.Phase != assistantwire.TodoPhaseDone
		}
		return t.DoneAt.IsZero()
	}
}

// issueRef finds an issue number in a title.
var issueRef = lazyre.New(`#(\d{2,7})\b`)

// workIdentityKeys are the keys that make two to-dos the same piece of work: the same pull request, the same issue
// number in the title, or the same title of six characters or more once case, spaces and punctuation are dropped.
func workIdentityKeys(t *todo) []string {
	var keys []string
	if pr := normalizedPR(t.PRURL); pr != "" {
		keys = append(keys, "pr:"+pr)
	}
	if m := issueRef.FindStringSubmatch(t.Title); m != nil {
		keys = append(keys, "issue:"+m[1])
	}
	title := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || r == 0xFEFF || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			return -1
		}
		return r
	}, strings.ToLower(t.Title))
	if utf8.RuneCountInString(title) >= 6 {
		keys = append(keys, "title:"+title)
	}
	return keys
}

// relatedKeys are workIdentityKeys and the plan the to-do came from.
func relatedKeys(t *todo) []string {
	keys := workIdentityKeys(t)
	if t.PlanID != "" {
		keys = append(keys, "plan:"+string(t.PlanID))
	}
	return keys
}

func cancelledForSupersede(t *todo) bool {
	return cancelled(t) || (t.View != nil && t.View.Reason == assistantwire.TodoReasonCanceled)
}

func failedStartForSupersede(t *todo) bool {
	return t.StartError != "" || (t.View != nil && t.View.Reason == assistantwire.TodoReasonFailedStart) || supersededByView(t)
}

func finishedReplacement(t *todo) bool {
	return !cancelledForSupersede(t) && !failedStartForSupersede(t) &&
		(!t.DoneAt.IsZero() || (t.View != nil && t.View.Phase == assistantwire.TodoPhaseDone))
}

func somedayForSupersede(t *todo, now int64) bool {
	if t.View != nil && t.View.Section == assistantwire.TodoListSectionSomeday {
		return true
	}
	until := ms(t.SomedayUntil)
	return until > 0 && (now == 0 || now < until)
}

func openReplacement(t *todo, now int64) bool {
	if cancelledForSupersede(t) || failedStartForSupersede(t) || t.Kind == "concern" || somedayForSupersede(t, now) {
		return false
	}
	return t.DoneAt.IsZero() && (t.View == nil || t.View.Phase != assistantwire.TodoPhaseDone)
}

func betterSuperseding(a, b *todo) bool {
	if ua, ub := ms(a.UpdatedAt), ms(b.UpdatedAt); ua != ub {
		return ua > ub
	}
	if ad, bd := finishedReplacement(a), finishedReplacement(b); ad != bd {
		return ad
	}
	return a.ID < b.ID
}

// unionFind joins the to-dos include admits that share a key.
type unionFind map[wireids.TodoID]wireids.TodoID

func (u unionFind) find(id wireids.TodoID) wireids.TodoID {
	r := id
	for u[r] != r {
		r = u[r]
	}
	u[id] = r
	return r
}

func buildUnion(todos []*todo, keysOf func(*todo) []string, include func(*todo) bool) unionFind {
	u := make(unionFind, len(todos))
	for _, t := range todos {
		u[t.ID] = t.ID
	}
	owner := map[string]wireids.TodoID{}
	for _, t := range todos {
		if !include(t) {
			continue
		}
		for _, k := range keysOf(t) {
			if other, ok := owner[k]; ok {
				u[u.find(t.ID)] = u.find(other)
			} else {
				owner[k] = t.ID
			}
		}
	}
	return u
}

func bestByRoot(todos []*todo, u unionFind, qualifies func(*todo) bool) map[wireids.TodoID]*todo {
	best := map[wireids.TodoID]*todo{}
	for _, t := range todos {
		if !qualifies(t) {
			continue
		}
		root := u.find(t.ID)
		if prev := best[root]; prev == nil || betterSuperseding(t, prev) {
			best[root] = t
		}
	}
	return best
}

// Analysis is the conversation-independent triage and structural index of one to-do list. It is immutable once built.
type Analysis struct {
	superseded     map[wireids.TodoID]bool
	at, expires    int64 // Unix milliseconds; 0 expires means no deadline
	base           *assistantwire.TrayTodo
	count          int
	ptrs           []*todo
	byID           map[wireids.TodoID]*todo
	candidates     []*todo                    // non-inert to-dos at/after at (open, failed start, undelivered report, or within 24h Finished window)
	byConv         map[string][]*todo         // candidates indexed by Origin and Supervision.Supervisor in list order
	activeSubtasks map[wireids.TodoID][]*todo // direct open non-cancelled non-od subtasks by PartOf
	openChildren   map[wireids.TodoID][]*todo // direct non-closed children by trimmed PartOf
	waitingSteps   []*todo                    // to-dos matching the list-wide part of visibleWaitingParent
	manualIDs      map[string]bool            // to-do ids with Origin == ""
	taskAgents     map[agentKey]bool          // unreleased Agents on open to-dos with Origin != ""
}

// matches reports whether this analysis's prebuilt indexes belong to todos.
func (a *Analysis) matches(todos []assistantwire.TrayTodo) bool {
	if a == nil || len(todos) != a.count {
		return false
	}
	if len(todos) == 0 {
		return true
	}
	return &todos[0] == a.base
}

// canPruneAt reports whether the candidate subset pruned at a.at is provably complete at now.
func (a *Analysis) canPruneAt(now int64) bool {
	return a.at == now || (a.at > 0 && now > a.at)
}

// inertClosedTodo reports whether a closed to-do with no duplicate ID is provably dropped by every tray entry
// at now and all later timestamps.
func inertClosedTodo(t *todo, now int64) bool {
	if t.DoneAt.IsZero() || t.StartError != "" {
		return false
	}
	if t.ResultReport != nil && t.ResultReport.State != "delivered" {
		return false
	}
	if cancelled(t) || t.Origin == "" {
		return true
	}
	done := ms(t.DoneAt)
	return done <= 0 || (now > 0 && now-done >= justDone.Milliseconds())
}

// ValidAt reports whether the analysis still applies to the same unchanged list at now.
func (a *Analysis) ValidAt(now time.Time) bool {
	if a == nil {
		return false
	}
	at := ms(now)
	// Zero has special semantics in somedayForSupersede. Do not reuse across it or a clock rollback.
	return at == a.at || a.at > 0 && at > a.at && (a.expires == 0 || at < a.expires)
}

// Analyze works out the list-wide facts and indexes every conversation's tray shares.
func Analyze(todos []assistantwire.TrayTodo, now time.Time) *Analysis {
	a := &Analysis{
		at:             ms(now),
		count:          len(todos),
		ptrs:           make([]*todo, len(todos)),
		byID:           make(map[wireids.TodoID]*todo, len(todos)),
		byConv:         map[string][]*todo{},
		activeSubtasks: map[wireids.TodoID][]*todo{},
		openChildren:   map[wireids.TodoID][]*todo{},
		manualIDs:      map[string]bool{},
		taskAgents:     map[agentKey]bool{},
	}
	if len(todos) > 0 {
		a.base = &todos[0]
	}
	var dup map[wireids.TodoID]bool
	hasFailedStart := false
	for i := range todos {
		t := &todos[i]
		a.ptrs[i] = t
		if _, exists := a.byID[t.ID]; exists {
			if dup == nil {
				dup = map[wireids.TodoID]bool{}
			}
			dup[t.ID] = true
		}
		a.byID[t.ID] = t // the last of an id, as the web's Map keeps it
		// SomedayUntil is the only time-dependent input to supersession. A deadline may affect the result
		// at its exact millisecond, even if no to-do update arrives.
		if until := ms(t.SomedayUntil); until > 0 && until > a.at && (a.expires == 0 || until < a.expires) {
			a.expires = until
		}
		if !hasFailedStart && failedStartForSupersede(t) && !cancelledForSupersede(t) {
			hasFailedStart = true
		}
		if t.Origin == "" {
			a.manualIDs[string(t.ID)] = true
		} else if t.DoneAt.IsZero() {
			for _, ag := range t.Agents {
				if ag.ReleasedAt.IsZero() {
					a.taskAgents[agentKey{string(ag.MachineID), string(ag.SessionID)}] = true
				}
			}
		}
		if t.PartOf != "" {
			if t.PartOf != t.ID && t.DoneAt.IsZero() && !cancelled(t) && !strings.HasPrefix(string(t.ID), "todo_od_") {
				a.activeSubtasks[t.PartOf] = append(a.activeSubtasks[t.PartOf], t)
			}
			if parent := wireids.TodoID(strings.TrimSpace(string(t.PartOf))); parent != "" && !closed(t) {
				a.openChildren[parent] = append(a.openChildren[parent], t)
			}
		}
	}
	openOf := openByView(a.byID)
	for _, t := range a.ptrs {
		if id := t.PartOf; id != "" && id != t.ID && t.View != nil && t.View.Section == assistantwire.TodoListSectionNeedsYou &&
			!strings.HasPrefix(string(t.ID), "todo_od_") {
			if parent := a.byID[id]; parent != nil && parent.View != nil && parent.View.Steps != nil {
				if needs, _ := hubNeedsYou(parent, openOf); needs {
					a.waitingSteps = append(a.waitingSteps, t)
				}
			}
		}
		if (dup != nil && dup[t.ID]) || !inertClosedTodo(t, a.at) {
			a.candidates = append(a.candidates, t)
			if t.Origin != "" {
				a.byConv[t.Origin] = append(a.byConv[t.Origin], t)
			}
			if t.Supervision != nil && t.Supervision.Supervisor != "" && t.Supervision.Supervisor != t.Origin {
				a.byConv[t.Supervision.Supervisor] = append(a.byConv[t.Supervision.Supervisor], t)
			}
		}
	}
	if hasFailedStart {
		a.superseded = supersededFailedStarts(a.ptrs, a.at)
	}
	return a
}

// supersededFailedStarts are the failed starts whose work a related active or finished to-do covers
// (lib/todo-triage.ts supersededFailedStartTargets, the server's projection.SupersededTargetsAt): history, nothing
// left to retry.
func supersededFailedStarts(todos []*todo, now int64) map[wireids.TodoID]bool {
	findWork := buildUnion(todos, workIdentityKeys, func(t *todo) bool {
		return !cancelledForSupersede(t) && !(t.DoneAt.IsZero() && t.Kind == "concern") &&
			(failedStartForSupersede(t) || !somedayForSupersede(t, now))
	})
	workCover := bestByRoot(todos, findWork, func(t *todo) bool { return openReplacement(t, now) || finishedReplacement(t) })
	findClosed := buildUnion(todos, relatedKeys, func(t *todo) bool {
		return !cancelledForSupersede(t) && (!t.DoneAt.IsZero() || finishedReplacement(t))
	})
	closedCover := bestByRoot(todos, findClosed, finishedReplacement)
	out := map[wireids.TodoID]bool{}
	for _, t := range todos {
		if !failedStartForSupersede(t) || cancelledForSupersede(t) {
			continue
		}
		if workCover[findWork.find(t.ID)] != nil {
			out[t.ID] = true
			continue
		}
		if !t.DoneAt.IsZero() && closedCover[findClosed.find(t.ID)] != nil {
			out[t.ID] = true
		}
	}
	return out
}
