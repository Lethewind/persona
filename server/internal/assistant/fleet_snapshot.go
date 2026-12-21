package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/proto"
)

// seedFleetSessionViews seeds the cache from durable metadata before the first complete snapshot.
func (s *Service) seedFleetSessionViews(ctx context.Context) {
	if !s.fleetOn() {
		return
	}
	r := &s.fleet.rep
	r.mu.RLock()
	ready := r.got || r.seedComplete
	r.mu.RUnlock()
	if ready {
		return
	}
	cfg := s.settings(ctx)
	views, view, _, partial := s.seedBookSessionViews(ctx, cfg)
	if cfg.Main != "" {
		view(cfg.Main, cfg.mainRouteMachine()).Title = mainTitle
	}
	seeded := make(map[string]SessionView, len(views))
	for id, v := range views {
		seeded[id] = *v
	}
	r.mu.Lock()
	if !r.got && !r.seedComplete {
		r.sessions, r.seedComplete = fleetinventory.WithProvisional(seeded, r.sessions), !partial // #29441
	}
	r.mu.Unlock()
}

// fleetKeepSnapshot updates Fleet's cache during publication and returns its follow-up work.
func (s *Service) fleetKeepSnapshot(snap Snapshot) func() {
	if !s.fleetOn() {
		return nil
	}
	r := &s.fleet.rep
	r.mu.Lock()
	defer r.mu.Unlock()
	if snap.Seq > 0 {
		if snap.Seq <= r.seq {
			return nil
		}
		r.seq = snap.Seq
	}
	oldWork, oldOn, oldLinks, oldQuiet, oldMarks, oldCompleted, oldOrigins := r.work, r.workOn, r.links, r.quiet, r.marks, r.completed, r.originWork
	oldProfile, oldInbox, oldReady := r.profile, r.inbox, r.got && !r.stalePartial
	r.stalePartial = snap.Partial
	var changed []string
	// An empty cache can use provisional views until the first complete report.
	if !snap.Partial || !r.got && len(r.sessions) == 0 {
		views := make(map[string]SessionView, len(snap.Sessions))
		for _, v := range snap.Sessions {
			views[v.SessionID] = v
		}
		changed = fleetinventory.ChangedMachines(r.sessions, views)
		r.sessions, r.got = views, !snap.Partial
	}
	if w := snap.Work; w != nil {
		r.work = make(map[[2]string]proto.WorkState, len(w.Sessions))
		for _, sw := range w.Sessions {
			r.work[[2]string{sw.MachineID, sw.SessionID}] = sw.Work
		}
		r.workOn = w.On
	}
	if t := snap.Todos; t != nil {
		r.links = map[[2]string]TodoLink{}
		for _, l := range t.Links {
			r.links[[2]string{l.MachineID, l.SessionID}] = l
		}
		r.completed = map[[2]string]TodoLink{}
		for _, l := range t.Completed {
			r.completed[[2]string{l.MachineID, l.SessionID}] = l
		}
		r.quiet = map[[2]string]bool{}
		for _, q := range t.Quiet {
			r.quiet[[2]string{q.MachineID, q.SessionID}] = true
		}
		r.originWork = t.Origins
	}
	if c := snap.Channels; c != nil {
		r.marks = make(map[[2]string][]string, len(c.Marks))
		for _, m := range c.Marks {
			r.marks[[2]string{m.MachineID, m.SessionID}] = m.Channels
		}
		r.turns = make(map[[2]string]time.Time, len(c.Turns))
		for _, t := range c.Turns {
			r.turns[[2]string{t.MachineID, t.SessionID}] = t.Answered
		}
	}
	if snap.Tasks != nil {
		r.tasks = snap.Tasks
	}
	if snap.Profile != nil {
		r.profile = snap.Profile
	}
	if in := snap.Inbox; in != nil {
		r.inbox = map[string]bool{}
		for _, a := range in.Agents {
			r.inbox[a.SessionID] = true
		}
	}
	add := func(mid string) {
		if !slices.Contains(changed, mid) {
			changed = append(changed, mid)
		}
	}
	if oldOn != r.workOn || fleetinventory.UnreadInputsChanged(s.agentPrefs().UnreadQuietPolicy().Any(), oldReady, r.got && !r.stalePartial, oldProfile, r.profile, oldInbox, r.inbox) {
		for _, m := range s.fleetMachines() {
			add(m.ID)
		}
	}
	for k, w := range r.work {
		if o, ok := oldWork[k]; !ok || !sameJSON(o, w) {
			add(k[0])
		}
	}
	for k := range oldWork {
		if _, ok := r.work[k]; !ok {
			add(k[0])
		}
	}
	// A todo changed under an origin conversation: refresh the machine hosting that conversation even when the todo has no linked agent or its agent runs on another computer.
	main, mainMachine, profileMachine := "", "", ""
	if p := r.profile; p != nil {
		main, mainMachine, profileMachine = p.Main, p.MainMachineID, p.MachineID
	}
	for _, mid := range fleetinventory.ChangedOriginMachines(oldOrigins, r.originWork, r.sessions, main, mainMachine, profileMachine) {
		add(mid)
	}
	for k, l := range r.links {
		if o, ok := oldLinks[k]; !ok || o != l {
			add(k[0])
		}
	}
	var left []SessionRef // the agents that left the open task they had (silent_turns.go quietTasksLeft)
	for k, o := range oldLinks {
		if l, ok := r.links[k]; !ok || l.TodoID != o.TodoID {
			add(k[0])
			left = append(left, SessionRef{MachineID: k[0], SessionID: k[1]})
		}
	}
	for k, l := range r.completed {
		if o, ok := oldCompleted[k]; !ok || o != l {
			add(k[0])
		}
	}
	for k := range oldCompleted {
		if _, ok := r.completed[k]; !ok {
			add(k[0])
		}
	}
	for k := range r.quiet {
		if !oldQuiet[k] {
			add(k[0])
		}
	}
	for k := range oldQuiet {
		if !r.quiet[k] {
			add(k[0])
		}
	}
	for k, v := range r.marks {
		if !slices.Equal(oldMarks[k], v) {
			add(k[0])
		}
	}
	for k := range oldMarks {
		if _, ok := r.marks[k]; !ok {
			add(k[0])
		}
	}
	return func() {
		s.quietTasksLeft(left) // before publishing the affected lists
		s.pubMu.Lock()
		// A newer publication may have superseded these phone cards.
		if snap.Seq == 0 || snap.Seq == s.seq {
			s.askOnPhone(snap.Interactions)
		}
		s.pubMu.Unlock()
		for _, mid := range changed {
			s.sessionsChanged(mid)
		}
		go s.deliverAnswers() // answers its Action could not take yet
	}
}

func sameJSON(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// quietSession: mid/sid works (or worked) for a quiet task: the main conversation hears about it, nothing else does.
func (s *Service) quietSession(mid, sid string) bool {
	r := &s.fleet.rep
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.quiet[[2]string{mid, sid}]
}

// withTask names, on an interaction sent to clients, the task its agent works for (the watch and the cards show it), and the session its agent is folded under, whose chat shows the card, and why (a tab's worker, a side session), and the side session it belongs to when it folds through one, whose chat the card is in (fleet_fold.go).
func (s *Service) withTask(ix proto.Interaction) proto.Interaction {
	r := &s.fleet.rep
	r.mu.RLock()
	l, ok := r.links[[2]string{ix.MachineID, ix.SessionID}]
	r.mu.RUnlock()
	if ok && l.Task {
		ix.TaskTitle = l.Title
	}
	ix = s.resolveInteractionSessionTitleCached(ix)
	ix.FoldedUnderMachineID, ix.FoldedUnder, ix.FoldedAs, ix.FoldedSide = s.foldedUnderWithMachine(ix.MachineID, ix.SessionID)
	return s.withPreparedStaleness(ix)
}

// isInboxAgent: the conversation is an inbox agent's (no "finished" push for it: the draft in the inbox is the result).
func (s *Service) isInboxAgent(sessionID string) bool {
	r := &s.fleet.rep
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.inbox[sessionID]
}

// channelAnsweredPush: the conversation's turn is (or just was) answered in a channel, so the phone's "finished" push leaves it alone. "Just": within the finished push's delay, which is when it looks — not much longer, or the push of the next turn, asked in the app, would be dropped too.
func (s *Service) channelAnsweredPush(session string) bool {
	window := 30*time.Second + s.notifyTimings().doneDelay()
	r := &s.fleet.rep
	r.mu.RLock()
	defer r.mu.RUnlock()
	for k, at := range r.turns {
		if k[1] == session && (at.IsZero() || time.Since(at) < window) {
			return true
		}
	}
	return false
}
