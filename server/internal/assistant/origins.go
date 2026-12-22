package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// Where an assistant conversation comes from (docs/protocol/protocol.md "Origin of assistant chats", #3264): the user's own (the app,
// a channel's /new) or one the hub opened by itself (the inbox's AI twin, a scheduled task, conversation_new, a
// plugin's /agent). The apps keep the user's in "Recent" and fold the others away. An origin is noted when the hub starts
// the conversation and never changes; conversations from before are backfilled from what the hub can still tell
// (backfillOrigins), and what it can't is the user's.
//
// The origins live in the assistant's store (settings assistant.origins) and go to the hub in the snapshot, like
// the titles.

const originsKey = "assistant.origins"

// The origins (proto.Session.Origin).
const (
	OriginUser      = conversationhistory.OriginUser
	OriginChannel   = "channel"
	OriginInbox     = conversationhistory.OriginInbox
	OriginTask      = conversationhistory.OriginTask
	OriginSpawned   = conversationhistory.OriginSpawned
	OriginLarkAgent = conversationhistory.OriginLarkAgent
	OriginExtension = "extension"
	// OriginWeeklyReview is a weekly review meeting's call conversation (#19127); origin_ref is the review's id.
	OriginWeeklyReview = "weekly_review"
	// OriginAside is a side chat opened beside another assistant conversation (internal/assistant/aside,
	// docs/assistant/assistant.md "Side chats"); origin_ref is that conversation's public id.
	OriginAside = conversationhistory.OriginAside
	// OriginSubagent marks an internal runtime trajectory that is hidden from conversation lists.
	OriginSubagent = "subagent"
)

// Who noted an origin: the start itself, or the backfill (which a redo may judge again).
const (
	originByStart    = "start"
	originByBackfill = "backfill"
)

type convOrigin struct {
	MachineID string    `json:"machine_id"`
	Origin    string    `json:"origin"`
	Ref       string    `json:"ref,omitempty"`
	By        string    `json:"by"`
	At        time.Time `json:"at"`
	// Ext is the extension whose token opened it (SessionView.OpenedBy): noted by the start only, never backfilled, so
	// one opened before it was noted has none.
	Ext string `json:"ext,omitempty"`
	// Visitor: someone else holds it; DM: whose private-DM visitor's tree it is (StartParams). Noted by the start, for good.
	Visitor bool   `json:"visitor,omitempty"`
	DM      string `json:"dm,omitempty"`
}

type originBook struct {
	mu     sync.Mutex
	loaded bool
	m      map[string]*convOrigin // by session id
	// checked: the sessions the backfill has seen since the hub started (an origin it could not save is tried again
	// after a restart, not on every list).
	checked    map[string]bool
	running    bool
	pending    map[string][]proto.Session // latest list needing a backfill, by machine
	extAgents  webpublishadapt.ExternalAgentOriginStore
	publishing *webpublishadapt.Port
}

// originsLocked reads the book once; b.mu is held. A failed read leaves it unloaded (nothing is saved over it).
func (s *Service) originsLocked(ctx context.Context) bool {
	b := &s.origins
	if b.loaded {
		return true
	}
	m := map[string]*convOrigin{}
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, originsKey, &m); err != nil {
			s.logf("conversation origins operation=load outcome=unavailable reason=store_read")
			return false
		}
	}
	if m == nil {
		m = map[string]*convOrigin{}
	}
	b.m, b.loaded = m, true
	if b.checked == nil {
		b.checked = map[string]bool{}
	}
	return true
}

func (s *Service) saveOriginsLocked(ctx context.Context) error {
	st := s.store()
	if st == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return st.PutSetting(ctx, originsKey, s.origins.m)
}

// originSet records a new conversation's origin and opener (ext, "" for none), replacing any backfill guess.
// It schedules the snapshot so the start can answer without waiting for the hub.
func (s *Service) originSet(ctx context.Context, machine, id, origin, ref, ext string) {
	s.noteOrigin(ctx, id, convOrigin{MachineID: machine, Origin: origin, Ref: ref, Ext: ext})
}

// noteOrigin is originSet of n, which keeps a visitor noted before; an error: not noted (the book unread or unsaved, or
// n a visitor's (DM) while a start noted id someone else's: never theirs).
func (s *Service) noteOrigin(ctx context.Context, id string, n convOrigin) error {
	if id == "" {
		return nil
	}
	n.Origin = firstNonEmpty(n.Origin, OriginUser)
	b := &s.origins
	b.mu.Lock()
	if !s.originsLocked(ctx) || n.DM != "" && b.m[id] != nil && b.m[id].By != originByBackfill && b.m[id].DM != n.DM {
		b.mu.Unlock()
		return errors.New("the conversations' origins could not be read, or name it someone else's")
	}
	o := b.m[id]
	n.Visitor, n.DM = n.Visitor || o != nil && o.Visitor, cmp.Or(cmp.Or(o, &convOrigin{}).DM, n.DM)
	if o != nil && o.By == originByStart && o.Origin == n.Origin && o.Ref == n.Ref && o.Ext == n.Ext && o.Visitor == n.Visitor && o.DM == n.DM {
		b.mu.Unlock()
		return nil
	}
	n.By, n.At = originByStart, time.Now().UTC()
	b.m[id] = &n
	err := s.saveOriginsLocked(ctx)
	b.loaded = err == nil // read again after a failed save: what is saved is what holds
	b.mu.Unlock()
	if err != nil {
		s.logf("conversation origins operation=save outcome=unavailable reason=store_write machine_id=%s session_id=%s", n.MachineID, id)
	}
	s.publishSoon()
	if n.Origin == OriginTask {
		if t, ok := s.pageRoutineTask(ctx, n.Ref); ok && t.PageID != "" {
			if _, pending := s.pendingPageRoutineStartBound(n.MachineID, id); pending {
				s.pageRoutineDiscoveryChanged()
			} else {
				s.pageRoutineAccessChanged(ctx)
			}
		}
	}
	return err
}

// originMadeMain drops the extension that opened conversation id, which becomes the main one: it is the user's from
// then on, also once another one is main. An error (the book could not be read or saved) leaves it as it was.
func (s *Service) originMadeMain(ctx context.Context, id string) error {
	b := &s.origins
	b.mu.Lock()
	if !s.originsLocked(ctx) {
		b.mu.Unlock()
		return errors.New("the conversations' origins could not be read")
	}
	o := b.m[id]
	if o == nil || o.Ext == "" {
		b.mu.Unlock()
		return nil
	}
	mine := *o
	mine.Ext = ""
	b.m[id] = &mine
	err := s.saveOriginsLocked(ctx)
	if err != nil {
		b.m[id] = o
	}
	b.mu.Unlock()
	if err == nil {
		s.publish(ctx)
	}
	return err
}

// originNoted: the book has where conversation id on machine comes from, so this manager's assistant started it (the
// start, or the backfill of one of its assistant rows). false while the book cannot be read.
func (s *Service) originNoted(ctx context.Context, machine, id string) bool {
	o, _ := s.originOf(ctx, id)
	return id != "" && o != nil && (o.MachineID == "" || o.MachineID == machine)
}

// originOf is the book's entry for conversation id (nil for none, an entry never changed in place); known is false
// while the book cannot be read, when there is none either.
func (s *Service) originOf(ctx context.Context, id string) (o *convOrigin, known bool) {
	b := &s.origins
	b.mu.Lock()
	defer b.mu.Unlock()
	if known = s.originsLocked(ctx); known {
		o = b.m[id]
	}
	return o, known
}

// Recheck only a missing entry on the first refusal. Never infer ordinary
// access from titles, transcripts, or a backfill guess.
func (s *Service) reconcileRelayOrigin(machine, id string) {
	st, b := s.store(), &s.origins
	b.mu.Lock()
	defer b.mu.Unlock()
	if st == nil || !b.loaded || machine == "" || id == "" || b.m[id] != nil || b.checked[id] {
		return
	}
	ctx, cancel := context.WithTimeout(s.runCtx(), 5*time.Second)
	defer cancel()
	var saved map[string]*convOrigin
	if ok, err := st.Setting(ctx, originsKey, &saved); !ok || err != nil {
		return
	}
	if o := saved[id]; o.inboxOn(machine, s.sameMachine) && o.By == originByStart {
		b.m[id] = o
	}
}

// inboxOrigin reads the supervisor-eligibility fact from the origin book. known is false only when the book cannot be
// read: a successful read without a record is non-Inbox and keeps ordinary-side behavior while asynchronous backfill
// catches up.
func (s *Service) inboxOrigin(ctx context.Context, machine, id string) (inbox, known bool) {
	o, known := s.originOf(ctx, id)
	return o.inboxOn(machine, s.sameMachine), known
}

func (o *convOrigin) inboxOn(machine string, sameMachine func(string, string) bool) bool {
	return o != nil && o.Origin == OriginInbox && (o.MachineID == "" || sameMachine(machine, o.MachineID))
}

// originMachine returns the computer recorded when conversation id was opened, or "" if unknown.
func (s *Service) originMachine(ctx context.Context, id string) string {
	if o, _ := s.originOf(ctx, id); id != "" && o != nil {
		return o.MachineID
	}
	return ""
}

// taskOwnOrigin verifies that the saved destination belongs to an ordinary task conversation.
func (s *Service) taskOwnOrigin(ctx context.Context, t schedule.Task) bool {
	o, _ := s.originOf(ctx, t.RunSessionID)
	return o != nil && o.Origin == OriginTask && (o.Ref == "" || o.Ref == t.ID) &&
		(o.MachineID == "" || o.MachineID == t.RunMachineID)
}

type shownOrigin struct{ origin, ref, machine, ext string }

// conversationOrigins are the origins to show, by session id; false while they could not be read.
func (s *Service) conversationOrigins() (map[string]shownOrigin, bool) {
	b := &s.origins
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.originsLocked(context.Background()) {
		return nil, false
	}
	out := make(map[string]shownOrigin, len(b.m))
	for id, o := range b.m {
		out[id] = shownOrigin{o.Origin, o.Ref, o.MachineID, o.Ext}
	}
	return out, true
}

func (s *Service) conversationOriginOf(ctx context.Context, machine, id string) (origin, ref, ext, originMachine string, found bool, err error) {
	if id == "" {
		return "", "", "", "", false, nil
	}
	o, known := s.originOf(ctx, id)
	if !known {
		return "", "", "", "", false, errors.New("conversation origins unavailable")
	}
	if o != nil && (machine == "" || o.MachineID == "" || s.sameMachine(machine, o.MachineID)) {
		return o.Origin, o.Ref, o.Ext, o.MachineID, true, nil
	}
	return "", "", "", "", false, nil
}

func (s *Service) recordExternalAgentOrigin(ctx context.Context, p assistantwire.AgentExternalOriginParams) (assistantwire.AgentExternalOriginResult, error) {
	res, err := s.origins.extAgents.RecordWithResult(ctx, s.store(), s.logf, s.canonical(strings.TrimSpace(string(p.MachineID))), p)
	if err == nil {
		s.publishSoon()
	}
	return res, err
}

func (s *Service) externalAgentOriginOf(ctx context.Context, canonMachine, session string) (role, ext string, external bool, err error) {
	return s.origins.extAgents.Lookup(ctx, s.store(), s.logf, canonMachine, session, s.sameMachine)
}

// ---- the backfill ----

// originEvidence is what the hub still knows about the conversations it started before origins were noted.
type originEvidence struct {
	inbox map[string]*InboxItem // the AI twin's conversations, by session id
	tasks map[string]string     // a task's own conversations → the task's id
}

// gatherOriginEvidence reads the inbox's agents and the tasks' conversations (their own, and those in the history).
func (s *Service) gatherOriginEvidence(ctx context.Context) originEvidence {
	ev := originEvidence{inbox: map[string]*InboxItem{}, tasks: map[string]string{}}
	b := &s.inbox
	if b.loaded.Load() {
		b.mu.Lock()
		ev.inbox = b.originAgentCopiesLocked()
		b.mu.Unlock()
	}
	if sc, err := s.schedule().LockedSchedule(ctx); err == nil {
		into := map[string]bool{} // conversations tasks send into: the user's, not the task's
		for _, t := range sc.Tasks {
			if t.SessionID != "" {
				into[t.SessionID] = true
			}
		}
		for _, t := range sc.Tasks {
			if t.RunSessionID != "" {
				ev.tasks[t.RunSessionID] = t.ID
			}
		}
		for _, r := range sc.Runs {
			if r.SessionID != "" && !into[r.SessionID] && ev.tasks[r.SessionID] == "" {
				ev.tasks[r.SessionID] = r.RefID
			}
		}
		sc.Mu.Unlock()
	}
	return ev
}

func guessOrigin(id, title, by string, ev originEvidence) (origin, ref string) {
	it := ev.inbox[id]
	if it != nil {
		return conversationhistory.GuessOrigin(title, by, it.ID, ev.tasks[id], true)
	}
	return conversationhistory.GuessOrigin(title, by, "", ev.tasks[id], false)
}

// firstMessage returns the first user text or a leading subagent notice, and whether the transcript could be read.
func (s *Service) firstMessage(ctx context.Context, machine, id string) (text string, subagent, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var res struct {
		Items []proto.Item `json:"items"`
	}
	if err := s.call(ctx, machine, DeviceSessionItems, map[string]any{"session_id": id, "after_seq": 0, "lazy_images": true}, &res); err != nil {
		s.logf("conversation origins: first message of %s: %v", short(id), err)
		return "", false, false
	}
	text, subagent = conversationhistory.InspectOriginTranscript(res.Items)
	return text, subagent, true
}

// isAssistantRow: c runs in one of this manager's assistant directories (the hub's Assistant flag on a
// decorated list; the node's own lists only have the directory), or a meeting room (#6048).
func (s *Service) isAssistantRow(c proto.Session) bool {
	return !c.IsAgentIntroduced() && (c.Assistant || c.PaneID == "" && c.Cwd != "" && (identity.IsAssistantDirOf(c.Cwd, s.id) || isMeetingRoomCwd(c.Cwd) || c.Origin == OriginMeeting))
}

type originUndo = conversationhistory.OriginUndo[*convOrigin]

func (s *Service) prunableOrigin(o *convOrigin, machine string, c proto.Session) bool {
	return o != nil && o.By == originByBackfill && o.Origin != OriginSubagent && c.IsAgentIntroduced() &&
		conversationhistory.OriginOnMachine(o.MachineID, firstNonEmpty(c.MachineID, machine), s.sameMachine)
}

// BackfillResult is what one backfill did.
type BackfillResult struct {
	Checked int            `json:"checked"`
	Filled  map[string]int `json:"filled"`
}

// backfillOrigins notes an origin for every assistant conversation of the list that has none (redo: and judges the
// backfill's own again). It never replaces one the start noted, and leaves a new one to a side start in flight (#35008).
func (s *Service) backfillOrigins(ctx context.Context, machine string, list []proto.Session, redo bool) (BackfillResult, error) {
	res := BackfillResult{Filled: map[string]int{}}
	b := &s.origins
	b.mu.Lock()
	if !s.originsLocked(ctx) {
		b.mu.Unlock()
		return res, errors.New("conversation origins could not be read")
	}
	var todo, prune []proto.Session
	var offlineTodo map[string]string
	seen := make(map[string]bool, len(list))
	for _, c := range list {
		if c.SessionID == "" {
			continue
		}
		o := b.m[c.SessionID]
		if o != nil && !conversationhistory.OriginOnMachine(o.MachineID, firstNonEmpty(c.MachineID, machine), s.sameMachine) {
			continue
		}
		seen[c.SessionID] = true
		if !s.isAssistantRow(c) {
			if s.prunableOrigin(o, machine, c) {
				prune = append(prune, c)
			}
			continue
		}
		if o != nil && (o.By != originByBackfill || !redo) || o == nil && (!redo && b.checked[c.SessionID] || s.startingAssistants.AsideStarting(s.canonical(firstNonEmpty(c.MachineID, machine)))) {
			continue
		}
		todo = append(todo, c)
	}
	if redo {
		offlineTodo = map[string]string{}
		for id, o := range b.m {
			if !seen[id] && o != nil && o.By == originByBackfill && o.Origin == OriginUser {
				offlineTodo[id] = firstNonEmpty(o.MachineID, machine)
			}
		}
	}
	b.mu.Unlock()
	if len(todo) == 0 && len(prune) == 0 && len(offlineTodo) == 0 {
		return res, nil
	}

	var ev originEvidence
	if len(todo) > 0 {
		ev = s.gatherOriginEvidence(ctx)
	}
	main := s.settings(ctx).Main
	guesses := make([]originGuess, 0, len(todo))
	for _, c := range todo {
		by, _ := s.titleOf(c.SessionID)
		origin, ref := guessOrigin(c.SessionID, c.Title, by, ev)
		if c.SessionID == main {
			origin, ref = OriginUser, ""
		} else if origin == OriginUser && (conversationhistory.HubStarted(by) || (by == "" && strings.TrimSpace(c.Title) == "")) {
			// A title can omit the opening context or notice. An unreadable transcript can be tried on the next list.
			first, subagent, ok := s.firstMessage(ctx, firstNonEmpty(c.MachineID, machine), c.SessionID)
			if !ok {
				continue
			}
			if subagent {
				origin, ref = OriginSubagent, ""
			} else if first != "" {
				origin, ref = guessOrigin(c.SessionID, first, by, ev)
			}
		}
		guesses = append(guesses, originGuess{c, origin, ref})
	}
	offlineSubagents := conversationhistory.FindOfflineSubagents(ctx, main, offlineTodo,
		func(id string) bool { by, _ := s.titleOf(id); return by != "" },
		func(ctx context.Context, machine, id string) bool {
			_, subagent, ok := s.firstMessage(ctx, machine, id)
			return ok && subagent
		})

	b.mu.Lock()
	var undos []originUndo
	changed := false
	remember := func(id string) {
		undos = append(undos, conversationhistory.RememberOrigin(b.m, b.checked, id))
		b.checked[id] = true
	}
	// Change the book only under the save lock, after rechecking anything the transcript reads may have raced with.
	for _, c := range prune {
		if !s.prunableOrigin(b.m[c.SessionID], machine, c) {
			continue
		}
		remember(c.SessionID)
		delete(b.m, c.SessionID)
		changed = true
	}
	now := time.Now().UTC()
	for _, g := range guesses {
		id := g.c.SessionID
		mid := firstNonEmpty(g.c.MachineID, machine)
		o := b.m[id]
		if o != nil && !conversationhistory.OriginOnMachine(o.MachineID, mid, s.sameMachine) {
			continue
		}
		remember(id)
		res.Checked++
		if o != nil && (o.By != originByBackfill || !redo) { // the start noted it meanwhile
			continue
		}
		// A redo never takes a backfilled origin back to the user's: the lists the hub decorates have the
		// assistant's titles over the first messages the first backfill read.
		if o != nil && (o.Origin == g.origin && o.Ref == g.ref || g.origin == OriginUser) {
			continue
		}
		b.m[id] = &convOrigin{MachineID: mid, Origin: g.origin, Ref: g.ref, By: originByBackfill, At: now}
		if g.origin != OriginSubagent {
			res.Filled[g.origin]++
		}
		changed = true
	}
	for _, id := range offlineSubagents {
		o := b.m[id]
		if o == nil || o.By != originByBackfill || o.Origin != OriginUser || !conversationhistory.OriginOnMachine(o.MachineID, offlineTodo[id], s.sameMachine) {
			continue
		}
		remember(id)
		b.m[id] = &convOrigin{MachineID: offlineTodo[id], Origin: OriginSubagent, By: originByBackfill, At: now}
		changed = true
	}
	var err error
	if changed {
		if err = s.saveOriginsLocked(ctx); err != nil {
			conversationhistory.RestoreOrigins(b.m, b.checked, undos)
		}
	}
	b.mu.Unlock()
	if err != nil {
		return res, err
	}
	if changed {
		s.backfillInboxTitles(inboxTitles(guesses, ev))
		s.logf("conversation origins: backfilled %d on %s %v", res.Checked, machine, res.Filled)
		s.publish(ctx)
	}
	return res, nil
}

type originGuess struct {
	c           proto.Session
	origin, ref string
}

type inboxTitle struct {
	machine, id, topic string
	started            time.Time
}

// inboxTitles are the titles the AI twin's backfilled conversations get from their items.
func inboxTitles(gs []originGuess, ev originEvidence) []inboxTitle {
	var out []inboxTitle
	for _, g := range gs {
		it := ev.inbox[g.c.SessionID]
		if g.origin != OriginInbox || it == nil {
			continue
		}
		started := g.c.UpdatedAt
		if it.Agent.StartedAt != nil {
			started = *it.Agent.StartedAt
		}
		out = append(out, inboxTitle{machine: g.c.MachineID, id: g.c.SessionID, topic: it.Title, started: started})
	}
	return out
}

// backfillInboxTitles names the AI twin's older conversations after their item, like the new ones (titleFixed): only
// those nobody named.
func (s *Service) backfillInboxTitles(list []inboxTitle) {
	for _, t := range list {
		if by, _ := s.titleOf(t.id); by != "" {
			continue
		}
		s.titleFixed(t.machine, t.id, t.started, titleInbox, t.topic)
	}
}

// originsChanged runs the backfill in the background for a machine's new list (SessionsChanged).
func (s *Service) originsChanged(machine string, list []proto.Session) {
	b := &s.origins
	b.mu.Lock()
	if !s.originsLocked(context.Background()) {
		b.mu.Unlock()
		return
	}
	need := false
	for _, c := range list {
		if c.SessionID == "" {
			continue
		}
		o := b.m[c.SessionID]
		if o == nil && !b.checked[c.SessionID] && s.isAssistantRow(c) || s.prunableOrigin(o, machine, c) {
			need = true
			break
		}
	}
	if !need {
		delete(b.pending, machine)
		b.mu.Unlock()
		return
	}
	if b.running {
		if b.pending == nil {
			b.pending = map[string][]proto.Session{}
		}
		b.pending[machine] = slices.Clone(list)
		b.mu.Unlock()
		return
	}
	b.running = true
	list = slices.Clone(list)
	b.mu.Unlock()
	go func() {
		finished := false
		defer func() {
			if !finished {
				b.mu.Lock()
				b.running = false
				b.mu.Unlock()
			}
		}()
		for {
			// The first run after an upgrade may read the first message of many conversations, one at a time.
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			_, err := s.backfillOrigins(ctx, machine, list, false)
			cancel()
			if err != nil {
				s.logf("conversation origins: backfill on %s: %v", machine, err)
			}
			b.mu.Lock()
			if len(b.pending) == 0 {
				b.running, finished = false, true
				b.mu.Unlock()
				return
			}
			for nextMachine, nextList := range b.pending {
				machine, list = nextMachine, nextList
				delete(b.pending, nextMachine)
				break
			}
			b.mu.Unlock()
		}
	}()
}

// originRoutes: POST /api/v1/assistant/origins/backfill runs the backfill over the assistant's machines' lists now.
func (s *Service) originRoutes() {
	s.handle("POST /api/v1/assistant/origins/backfill", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("only a full device can run the backfill"))
			return
		}
		var in struct {
			Redo bool `json:"redo"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		machine := s.settings(ctx).MachineID
		list, err := s.sessions(ctx, machine)
		if err != nil {
			apierr.Call(w, err)
			return
		}
		if in.Redo && s.fleetOn() {
			if fm, ok := s.fleetMachine(machine); ok {
				list = conversationhistory.MergeMissingSessions(list, s.assistantSessions(ctx, fm))
			}
		}
		res, err := s.backfillOrigins(ctx, machine, list, in.Redo)
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		apierr.WriteJSON(w, res)
	})
}

// originRecord is one conversation's origin as originsOf lists it.
type originRecord struct{ session, machine, ref string }

// originsOf are the conversations of origin, by session id (ordered); none while the book cannot be read.
func (s *Service) originsOf(ctx context.Context, origin string) []originRecord {
	b := &s.origins
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.originsLocked(ctx) {
		return nil
	}
	var out []originRecord
	for id, o := range b.m {
		if o.Origin == origin {
			out = append(out, originRecord{session: id, machine: o.MachineID, ref: o.Ref})
		}
	}
	slices.SortFunc(out, func(a, b originRecord) int { return strings.Compare(a.session, b.session) })
	return out
}

// originDrop forgets conversation id's origin (a meeting's room deleted with its transcript).
func (s *Service) originDrop(ctx context.Context, id string) {
	b := &s.origins
	b.mu.Lock()
	if !s.originsLocked(ctx) || b.m[id] == nil {
		b.mu.Unlock()
		return
	}
	delete(b.m, id)
	err := s.saveOriginsLocked(ctx)
	b.mu.Unlock()
	if err != nil {
		s.logf("save conversation origins: %v", err)
	}
	s.publish(ctx)
}
