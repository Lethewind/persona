package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A direction's notes (#10086; docs/assistant/unified-entry.md "Direction notes"): what the owner writes for one
// direction (its rules, the readings that prove progress, its terms), kept on the direction's record.
//
// They reach two places, and nothing else:
//   - the leader conversation itself, appended to its role policy (supervision_instructions, which the node passes as
//     --append-system-prompt or a Codex thread's developer instructions). The node keeps that policy with the
//     conversation and compares it on every send: a change restarts that one conversation's process, and a resume or
//     a compaction keeps it. The shared CLAUDE.md and every other conversation's prompt cache are untouched. With the
//     notes come the filed project's name and goal, which change rarely; the project's one-line status, which a
//     summary rewrite changes, goes into the per-message context instead (context.go), so it never restarts a leader.
//     A change reaches the policy only on a send that finds the leader idle (notesInEffect, #11392): the node refuses
//     to restart a process at work, and the owner's message was lost with that refusal. A switch's preparation is
//     such a send for its new segment (advanceLogicalSwitch, #31715).
//   - a new Agent started for the direction (a task the leader supervises, an agent_start from the leader, or an
//     Agent working in the direction's project): a block beside the project background before its first prompt.

const directionNotesMost = convpins.DirectionNotesMost

func cleanDirectionNotes(notes string) string { return convpins.CleanDirectionNotes(notes, clip) }

type notesFrom struct{ At *time.Time }

type notesChanged struct {
	Notes string
	At    *time.Time
}

func (e *notesChanged) Error() string { return "the direction's notes changed since they were read" }

func sameNotesAt(a, b *time.Time) bool                     { return convpins.SameNotesAt(a, b) }
func nextNotesAt(prev *time.Time, now time.Time) time.Time { return convpins.NextNotesAt(prev, now) }

// setDirectionNotes keeps notes on direction id (a leader now or before); "" clears them, and answers them as kept with
// their time. from, when the editor said what it started from, must still be the notes' time, else nothing changes and
// *notesChanged says what is there now. Only that leader's policy changes, on the first message that finds it idle
// (notesInEffect), no other conversation's.
func (s *Service) setDirectionNotes(ctx context.Context, id, notes string, from *notesFrom) (string, *time.Time, error) {
	return s.setDirectionNotesMode(ctx, id, notes, from, false)
}

// setCurrentDirectionNotes is the assistant-approved form: unlike the app route, it also refuses a direction that is
// no longer current. Membership, notes_at and the write are checked under the same direction lock.
func (s *Service) setCurrentDirectionNotes(ctx context.Context, id, notes string, from *notesFrom) (string, *time.Time, error) {
	return s.setDirectionNotesMode(ctx, id, notes, from, true)
}

func (s *Service) setDirectionNotesMode(ctx context.Context, id, notes string, from *notesFrom, requireCurrent bool) (string, *time.Time, error) {
	if requireCurrent {
		// Every Leaders update goes through updateSettings (prefs.change). Hold it across the membership check and the
		// notes write so ending or remaking the direction cannot slip between them and produce a false success.
		s.prefs.change.Lock()
		defer s.prefs.change.Unlock()
	}
	notes = cleanDirectionNotes(notes)
	// What a current leader was told of its direction before this save: the baseline notesInEffect keeps while it
	// works when no send has recorded one yet (a leader from before #11392, or one never sent to since). Read before
	// the lock, since directionPrompt reads the record itself, and used only if the notes are still the ones it read.
	var before *prompts.DirectionNotes
	if slices.Contains(s.settings(ctx).Leaders, id) {
		p := s.directionPrompt(ctx, id)
		before = &p
	}
	b := &s.directions
	b.mu.Lock()
	if !s.directionsLocked(ctx) {
		b.mu.Unlock()
		return "", nil, errors.New("the directions could not be read")
	}
	d := b.m[id]
	if d == nil || (requireCurrent && !slices.Contains(s.settings(ctx).Leaders, id)) {
		b.mu.Unlock()
		return "", nil, errNoDirection
	}
	if from != nil && !sameNotesAt(d.NotesAt, from.At) {
		changed := &notesChanged{Notes: d.Notes, At: d.NotesAt}
		b.mu.Unlock()
		return "", nil, changed
	}
	if d.Notes == notes {
		at := d.NotesAt
		b.mu.Unlock()
		return notes, at, nil
	}
	previous := *d
	applyDirectionNotes(d, notes, before, b.clock())
	at := d.NotesAt
	if err := s.saveDirectionsCheckedLocked(ctx); err != nil {
		*d = previous
		b.mu.Unlock()
		return "", nil, err
	}
	b.mu.Unlock()
	s.directionsSoon()
	return notes, at, nil
}

func applyDirectionNotes(d *direction, notes string, before *prompts.DirectionNotes, now time.Time) {
	if d.NotesInEffect == nil && before != nil && before.Notes == d.Notes {
		block := prompts.RenderDirectionNotes(*before)
		d.NotesInEffect = &block
	}
	d.Notes = notes
	if d.NotesLastAt == nil {
		d.NotesLastAt = d.NotesAt
	}
	if notes == "" {
		d.NotesAt = nil
	} else {
		at := nextNotesAt(d.NotesLastAt, now)
		d.NotesAt, d.NotesLastAt = &at, &at
	}
}

var errPolicyChanged = errors.New("the direction's auto-review policy changed since it was read")

// setDirectionAutoReviewPolicy updates direction id's auto-review policy (nil expected skips CAS).
// Lock order mirrors setDirectionNotesMode: s.prefs.change -> s.directions.mu.
func (s *Service) setDirectionAutoReviewPolicy(ctx context.Context, id string, policy assistantwire.AutoReviewPolicy, expected *assistantwire.AutoReviewPolicy, requireCurrent bool) (assistantwire.AutoReviewPolicy, error) {
	if !policy.Valid() {
		return "", fmt.Errorf("invalid auto_review_policy %q", policy)
	}
	if requireCurrent {
		s.prefs.change.Lock()
		defer s.prefs.change.Unlock()
	}
	b := &s.directions
	b.mu.Lock()
	if !s.directionsLocked(ctx) {
		b.mu.Unlock()
		return "", errors.New("the directions could not be read")
	}
	d := b.m[id]
	if d == nil || (requireCurrent && !slices.Contains(s.settings(ctx).Leaders, id)) {
		b.mu.Unlock()
		return "", errNoDirection
	}
	if expected != nil && d.AutoReviewPolicy != *expected {
		b.mu.Unlock()
		return "", errPolicyChanged
	}
	if d.AutoReviewPolicy == policy {
		b.mu.Unlock()
		return policy, nil
	}
	prev := d.AutoReviewPolicy
	d.AutoReviewPolicy = policy
	if err := s.saveDirectionsCheckedLocked(ctx); err != nil {
		d.AutoReviewPolicy = prev
		b.mu.Unlock()
		return "", err
	}
	b.mu.Unlock()
	s.directionsSoon()
	return policy, nil
}

func notesChangedInfo(err error) (string, *time.Time, bool) {
	var ch *notesChanged
	if errors.As(err, &ch) {
		return ch.Notes, ch.At, true
	}
	return "", nil, false
}

func (s *Service) directionNotesRoutes() {
	convpins.DirectionNotesRoutes(s.handle,
		func(ctx context.Context, id string, p assistantwire.AutoReviewPolicy) (assistantwire.AutoReviewPolicy, error) {
			return s.setDirectionAutoReviewPolicy(ctx, id, p, nil, false)
		},
		func(ctx context.Context, id, notes string, hasFrom bool, fromAt *time.Time) (string, *time.Time, error) {
			if hasFrom {
				return s.setDirectionNotes(ctx, id, notes, &notesFrom{At: fromAt})
			}
			return s.setDirectionNotes(ctx, id, notes, nil)
		},
		func(err error) bool { return errors.Is(err, errNoDirection) }, notesChangedInfo)
}

func writeDirectionNotesError(w http.ResponseWriter, err error) {
	convpins.WriteDirectionNotesError(w, err, func(e error) bool { return errors.Is(e, errNoDirection) }, notesChangedInfo)
}

const codeNotesChanged = convpins.CodeNotesChanged

// directionPrompt is what direction id is told of itself: its name, notes and filed project's name and goal (the
// knowledge base unread: no project line; the notes still go).
func (s *Service) directionPrompt(ctx context.Context, id string) prompts.DirectionNotes {
	out := prompts.DirectionNotes{Lang: directionLang(s.lang(ctx))}
	d := s.directionOf(id)
	if d == nil {
		return out
	}
	out.Notes = d.Notes
	out.Name = s.leaderNames(ctx, []string{id})[id]
	if d.Project != "" {
		if e, err := s.knowledge.Get(ctx); err == nil && e != nil {
			if p, ok := kbProjectBySlug(e, d.Project); ok {
				out.ProjectName, out.ProjectGoal = oneLine(p.Name), clip(oneLine(p.Goal), 300)
			}
		}
	}
	if out.Notes == "" {
		// Without the owner's notes a project's goal alone is not added: a leader without notes keeps its policy as
		// it was before notes existed, and a project being rewritten never restarts it.
		out.ProjectGoal = ""
	}
	return out
}

func directionLang(l i18n.Lang) string { return convpins.DirectionLang(l) }

// leaderPolicy is the policy in effect for a direction's conversation. Notes and the leader/side role move together on
// a send that finds it idle. A busy send keeps both the role and notes already running, and the same in-flight outcome
// handling puts back a move the node refused. That covers ending and re-pinning a direction in either order.
func (s *Service) leaderPolicy(ctx context.Context, id, policy string, idle bool, role supervisionrole.Role, cfg Settings) (string, error) {
	if policy == "" || id == "" {
		return policy, nil
	}
	block := ""
	if s.isLeader(ctx, id) {
		block = prompts.RenderDirectionNotes(s.directionPrompt(ctx, id))
	}
	word := supervisionRoleWord(role)
	block, inEffect := s.notesInEffect(ctx, id, block, idle, word)
	if inEffect != word {
		// The direction's record keeps the word it was given; one this manager does not know fails closed.
		held, ok := validSupervisionRole(inEffect)
		if !ok {
			return "", fmt.Errorf("unknown supervision role %q", inEffect)
		}
		policy = cfg.supervisionPolicyFor(held)
	}
	if block != "" {
		policy += "\n\n" + block
	}
	return policy, nil
}

// directionRolesChanged moves a proven supplement baseline onto a direction record after leader membership commits.
// A pre-upgrade process with no recorded baseline stays unknown: assuming its old side/leader role would invent a
// compact fingerprint it never received, so its working sends correctly retain the complete legacy policy instead.
func (s *Service) directionRolesChanged(ctx context.Context, before, after []string) {
	cfg := s.settings(ctx)
	transitions := []struct {
		ids, other []string
		role       supervisionrole.Role
		ended      bool
	}{
		{ids: before, other: after, role: supervisionrole.RoleLeader(), ended: true},
		{ids: after, other: before, role: supervisionrole.RoleSide()},
	}
	machines := map[string]string{}
	for _, tr := range transitions {
		for _, id := range tr.ids {
			if !slices.Contains(tr.other, id) {
				machines[id] = s.directionMachine(ctx, cfg, id)
			}
		}
	}
	b := &s.directions
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.directionsLocked(ctx) {
		return
	}
	changed := false
	for _, transition := range transitions {
		for _, id := range transition.ids {
			if slices.Contains(transition.other, id) {
				continue
			}
			machine := machines[id]
			d := b.m[id]
			if d == nil {
				now := b.clock()
				d = &direction{MachineID: machine, By: directionByAssistant, At: now}
				if transition.ended {
					d.EndedAt = &now
				}
			} else if d.Outside == nil && d.MachineID == "" && machine != "" {
				d.MachineID, changed = machine, true
			}
			if d.RoleInEffect == "" {
				s.supRoles.mu.Lock()
				if s.supRolesLocked(ctx) {
					key := supervisionRoleKey(machine, id)
					if held, ok := validSupervisionRole(s.supRoles.m[key]); ok && held == transition.role {
						d.RoleInEffect = supervisionRoleWord(held)
						b.m[id] = d
						delete(s.supRoles.m, key)
						err := s.saveSupervisionRolesLocked(ctx)
						s.supRoles.dirty = err != nil
						if err != nil {
							s.logf("move assistant supervision role onto its direction: %v", err)
						}
						changed = true
					}
				}
				s.supRoles.mu.Unlock()
			}
		}
	}
	if changed {
		s.saveDirectionsLocked(ctx)
	}
}

// notesInEffect is the notes block and leader/side role conversation id's policy carries on this send (#11392). A send
// that finds it idle takes both as they are now and keeps them with the direction's record; any other send takes those
// in effect, so edits and owner pin changes wait for an idle process instead of changing its fingerprint at work.
//
// Only a send whose outcome its caller reports moves the block: one whose ctx holds a notesCarry (withNotesCarry),
// which this fills in. Any other send takes the last confirmed block, not one a send still in flight moved, which may
// yet be put back while this send's process runs it: the node's own request for what its message runs on
// (assistant.model), and the parameters the manager makes before it sends them through call, which takes them again
// with a carry of its own.
//
// A carry whose policy step already ran (the hub's retry of the owner's message while the first attempt still waits
// for its notice, notesOwnerCarry) moves nothing. While that attempt's move is in flight it carries the newest block in
// flight, the block in effect: that move's own, so the one notice settles the block that went, unless a later message
// moved the block again, whose block the lead runs if that message went in; else the last confirmed block, as a send
// no one reports.
func (s *Service) notesInEffect(ctx context.Context, id, block string, idle bool, role string) (string, string) {
	carry, _ := ctx.Value(notesCarryKey{}).(*notesCarry)
	b := &s.directions
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.directionsLocked(ctx) {
		return block, role
	}
	d := b.m[id]
	if d == nil {
		if carry != nil && !carry.settled && !carry.owner && s.carryHasRole(carry) {
			carry.id = id
			if carry.msg != "" {
				b.trackCallLocked(id, carry)
			}
		}
		return block, role
	}
	s.notesOwnerExpireLocked(ctx, id)
	if carry != nil && (carry.id != "" || carry.settled) {
		if !carry.settled && carry.id == id && carry.move != nil {
			if f := b.inflight[id]; f != nil && slices.Contains(f.moved, carry.move) {
				latest := f.moved[len(f.moved)-1]
				return latest.block, latest.role
			}
		}
		carry = nil
	}
	switch {
	case carry == nil:
		if given, confirmedRole := b.inflight[id].confirmed(); given != nil {
			if confirmedRole != "" {
				role = confirmedRole
			}
			return *given, role
		}
		if d.NotesInEffect != nil {
			block = *d.NotesInEffect
		}
		if d.RoleInEffect != "" {
			role = d.RoleInEffect
		}
		return block, role
	case !idle:
		if d.NotesInEffect != nil {
			block = *d.NotesInEffect
		}
		if d.RoleInEffect != "" {
			role = d.RoleInEffect
		}
	case d.NotesInEffect == nil || *d.NotesInEffect != block || d.RoleInEffect != role:
		f := b.flight(id)
		f.moved = append(f.moved, &notesMove{prev: d.NotesInEffect, block: block,
			prevRole: d.RoleInEffect, role: role})
		if len(f.moved) > notesInFlightMost {
			f.moved = f.moved[1:] // its outcome no longer counts: its block is kept
		}
		given := block
		d.NotesInEffect = &given
		d.RoleInEffect = role
		s.saveDirectionsLocked(ctx)
	}
	carry.id, carry.move = id, b.inflight[id].carrying(block, role)
	if !carry.owner && carry.msg != "" {
		b.trackCallLocked(id, carry)
	}
	return block, role
}

// notesFlight is what is in flight for one conversation's notes block: the moves of the block in effect whose sends'
// outcomes are not all known, and the owner's messages the hub has yet to report, each oldest first.
type notesFlight struct {
	moved []*notesMove
	owner []notesOwnerSend
	calls []*notesCarry
}

// notesMove is a send's move of the notes block and role in effect. carriers are the sends in flight that carry both.
// prevRole and role are the words the direction's RoleInEffect stores (supervisionRoleWord): a refused move puts
// prevRole back as it was, a word this manager does not know or none ("") included.
type notesMove struct {
	prev     *string
	block    string
	prevRole string
	role     string
	carriers int
}

// notesCarry is one send's part in its conversation's notes block (withNotesCarry): the conversation its policy step
// ran for ("" until it ran for one with a direction record), the move in flight whose block it carries (nil: none,
// or settled), and whether it is the owner's message waiting for the hub's notice (notesOwnerSent).
type notesCarry struct {
	id, msg        string
	move           *notesMove
	role           *supervisionRoleMove
	owner, settled bool
	roleDone       bool
}

func notesCarryMsg(p map[string]any) string {
	s1, _ := p["client_msg_id"].(string)
	s2, _ := p["once_id"].(string)
	return cmp.Or(s1, s2)
}

func (b *directionBook) trackCallLocked(id string, carry *notesCarry) {
	f := b.flight(id)
	if !slices.Contains(f.calls, carry) {
		f.calls = append(f.calls, carry)
	}
}

func (s *Service) notesInFlightCarry(ctx context.Context, id, msg string) *notesCarry {
	if id == "" || msg == "" {
		return nil
	}
	b := &s.directions
	b.mu.Lock()
	defer b.mu.Unlock()
	s.notesOwnerExpireLocked(ctx, id)
	f := b.inflight[id]
	if f == nil {
		return nil
	}
	for i := len(f.calls) - 1; i >= 0; i-- {
		if f.calls[i].msg == msg {
			return f.calls[i]
		}
	}
	for i := len(f.owner) - 1; i >= 0; i-- {
		if f.owner[i].msg == msg {
			return f.owner[i].carry
		}
	}
	return nil
}

// notesOwnerSend is the owner's message msg (its client_msg_id; "" none) the hub was given parameters for at at, until
// its notice comes.
type notesOwnerSend struct {
	carry *notesCarry
	msg   string
	at    time.Time
}

type notesCarryKey struct{}

// withNotesCarry is ctx for one send whose outcome its caller reports with notesSendOutcome (the manager's own sends,
// call) or has the hub report (the owner's messages, notesOwnerSent): its policy step may move the block in effect.
func withNotesCarry(ctx context.Context) (context.Context, *notesCarry) {
	c := &notesCarry{}
	return context.WithValue(ctx, notesCarryKey{}, c), c
}

// notesInFlightMost is how many moves, and how many of the owner's messages, one conversation keeps in flight; the
// oldest beyond it is dropped as if its outcome were never learned.
const notesInFlightMost = 8

// notesSeenMost is how many of the owner's latest message ids the manager keeps per conversation, to know a retry of
// one it already gave parameters for (notesOwnerCarry).
const notesSeenMost = 64

// notesOwnerWait is how long the owner's message waits for the hub's notice: longer than the hub waits for any send to
// go in (its sendWait). One whose notice has not come by then gets none (the hub did not send it after all, it stopped
// while sending it, or the notice was lost while the manager was away), and counts as an outcome never learned.
const notesOwnerWait = 10 * time.Minute

// flight is conversation id's flight, made if it has none; b.mu is held.
func (b *directionBook) flight(id string) *notesFlight {
	if b.inflight == nil {
		b.inflight = map[string]*notesFlight{}
	}
	f := b.inflight[id]
	if f == nil {
		f = &notesFlight{}
		b.inflight[id] = f
	}
	return f
}

// tidyFlight drops conversation id's flight once nothing is in it; b.mu is held.
func (b *directionBook) tidyFlight(id string) {
	if f := b.inflight[id]; f != nil && len(f.moved) == 0 && len(f.owner) == 0 && len(f.calls) == 0 {
		delete(b.inflight, id)
	}
}

// carrying is the newest move in flight to block and role, now carried by one more send; nil when none is.
func (f *notesFlight) carrying(block, role string) *notesMove {
	if f == nil {
		return nil
	}
	for i := len(f.moved) - 1; i >= 0; i-- {
		if m := f.moved[i]; m.block == block && m.role == role {
			m.carriers++
			return m
		}
	}
	return nil
}

// confirmed is the last confirmed block and role: those before the oldest move in flight (nil block: none in flight).
// With none recorded before that move, its own values are what every send before it gave the conversation.
func (f *notesFlight) confirmed() (*string, string) {
	if f == nil || len(f.moved) == 0 {
		return nil, ""
	}
	m := f.moved[0]
	block, role := m.prev, m.prevRole
	if block == nil {
		block = &m.block
	}
	if role == "" {
		role = m.role
	}
	return block, role
}

// notesSendOutcome settles carry's send once its outcome is known (#11392); a send that never left counts as not taken.
func (s *Service) notesSendOutcome(ctx context.Context, carry *notesCarry, taken bool) {
	if carry == nil {
		return
	}
	b := &s.directions
	b.mu.Lock()
	defer b.mu.Unlock()
	if carry.owner && carry.id != "" {
		if f := b.inflight[carry.id]; f != nil {
			if i := slices.IndexFunc(f.owner, func(o notesOwnerSend) bool { return o.carry == carry }); i >= 0 {
				f.owner = slices.Delete(f.owner, i, i+1)
			}
		}
	}
	s.notesSettleLocked(ctx, carry, taken)
}

// notesSettleLocked is notesSendOutcome with b.mu held.
func (s *Service) notesSettleLocked(ctx context.Context, carry *notesCarry, taken bool) {
	if carry == nil {
		return
	}
	carry.settled = true
	s.supervisionRoleSettle(ctx, carry, taken)
	b := &s.directions
	if carry.id != "" {
		if f := b.inflight[carry.id]; f != nil {
			if i := slices.Index(f.calls, carry); i >= 0 {
				f.calls = slices.Delete(f.calls, i, i+1)
			}
		}
		if carry.move == nil {
			b.tidyFlight(carry.id)
		}
	}
	if carry.move == nil {
		return
	}
	m, id := carry.move, carry.id
	carry.move = nil
	f := b.inflight[id]
	i := -1
	if f != nil {
		i = slices.Index(f.moved, m)
	}
	switch {
	case i < 0: // a later move was taken, or it was dropped
		return
	case taken:
		f.moved = f.moved[i+1:]
	case m.carriers > 1:
		m.carriers--
		return
	default:
		f.moved = slices.Delete(f.moved, i, i+1)
		if i < len(f.moved) {
			f.moved[i].prev = m.prev
			f.moved[i].prevRole = m.prevRole
		} else if d := b.m[id]; b.loaded && d != nil && d.NotesInEffect != nil && *d.NotesInEffect == m.block && d.RoleInEffect == m.role {
			d.NotesInEffect = m.prev
			d.RoleInEffect = m.prevRole
			s.saveDirectionsLocked(ctx)
		}
	}
	b.tidyFlight(id)
}

// notesOwnerCarry is ctx for the hub's request for the parameters of the owner's message msg (its client_msg_id; ""
// none) to conversation id (assistant.send_params, bus.go), and the carry its policy step fills in (nil: none). A
// message the manager already gave parameters for is the hub's retry, which moves nothing. While the first attempt
// still waits for its notice, the retry is tied to it: it carries the block that attempt carried while that move is in
// flight (notesInEffect), and the one notice settles it, for the hub sends the retry only when the first attempt
// reached nothing, and else answers it from its record without a notice. Once nothing waits for it (settled, or past
// notesOwnerWait), the retry has no carry: it takes the last confirmed block.
func (s *Service) notesOwnerCarry(ctx context.Context, id, msg string) (context.Context, *notesCarry) {
	if msg != "" {
		b := &s.directions
		b.mu.Lock()
		s.notesOwnerExpireLocked(ctx, id)
		var waiting *notesCarry
		if f := b.inflight[id]; f != nil {
			if i := slices.IndexFunc(f.owner, func(o notesOwnerSend) bool { return o.msg == msg }); i >= 0 {
				waiting = f.owner[i].carry
			}
		}
		seen := slices.Contains(b.ownerSeen[id], msg)
		b.mu.Unlock()
		switch {
		case waiting != nil:
			return context.WithValue(ctx, notesCarryKey{}, waiting), waiting
		case seen:
			return ctx, nil
		}
	}
	return withNotesCarry(ctx)
}

// notesOwnerRefused: the parameters made with carry (notesOwnerCarry) were refused, and the hub sends nothing. A new
// message's move counts as not taken; a retry's leaves its first attempt waiting for that attempt's notice.
func (s *Service) notesOwnerRefused(ctx context.Context, carry *notesCarry) {
	if carry == nil {
		return
	}
	b := &s.directions
	b.mu.Lock()
	defer b.mu.Unlock()
	if !carry.owner {
		s.notesSettleLocked(ctx, carry, false)
	}
}

// notesOwnerSent: the hub sends the owner's message msg (its client_msg_id; "" none) whose parameters were made with
// carry (notesOwnerCarry, SendParams), and tells how it went by its notice (ConversationSent, notesOwnerOutcome). A
// retry tied to its first attempt waits for that notice from now, as the newest message: the hub waits for the retry
// as long as for any send.
func (s *Service) notesOwnerSent(ctx context.Context, carry *notesCarry, msg string) {
	if carry == nil {
		return
	}
	b := &s.directions
	b.mu.Lock()
	defer b.mu.Unlock()
	if carry.id == "" || carry.settled {
		return
	}
	s.notesOwnerExpireLocked(ctx, carry.id)
	f := b.flight(carry.id)
	if carry.owner {
		if i := slices.IndexFunc(f.owner, func(o notesOwnerSend) bool { return o.carry == carry }); i >= 0 {
			o := f.owner[i]
			o.at = b.clock()
			f.owner = append(slices.Delete(f.owner, i, i+1), o) // oldest first, as notesOwnerExpireLocked reads them
		}
		b.tidyFlight(carry.id)
		return
	}
	carry.owner = true
	f.owner = append(f.owner, notesOwnerSend{carry: carry, msg: msg, at: b.clock()})
	if len(f.owner) > notesInFlightMost {
		s.notesSettleLocked(ctx, f.owner[0].carry, true) // as if its outcome were never learned: its block is kept
		f.owner = f.owner[1:]
	}
	if msg != "" {
		if b.ownerSeen == nil {
			b.ownerSeen = map[string][]string{}
		}
		seen := append(b.ownerSeen[carry.id], msg)
		if len(seen) > notesSeenMost {
			seen = seen[len(seen)-notesSeenMost:]
		}
		b.ownerSeen[carry.id] = seen
	}
}

// notesOwnerOutcome settles, by the hub's notice for conversation id, the owner's message msg (its client_msg_id) it
// names, and only that one. A notice that names none settles the oldest message without an id still waiting for its
// notice. Only while the hub has not shown, on the connection the notice came on (hubConnOf), that it names messages
// (an older hub names none) does such a notice settle the oldest message waiting when none without an id waits: a hub
// that names messages sends a notice without an id only for a message sent without one, such as one sent just before
// the manager restarted. A new connection may be to another version of the hub, so it shows that anew.
func (s *Service) notesOwnerOutcome(ctx context.Context, id, msg string, taken bool) {
	b := &s.directions
	b.mu.Lock()
	defer b.mu.Unlock()
	conn := hubConnOf(ctx)
	if msg != "" {
		b.namedOn = max(b.namedOn, conn+1) // a notice of an older connection handled late shows nothing of a newer one
	}
	s.notesOwnerExpireLocked(ctx, id)
	f := b.inflight[id]
	if f == nil {
		return
	}
	i := slices.IndexFunc(f.owner, func(o notesOwnerSend) bool { return o.msg == msg })
	if i < 0 && msg == "" && len(f.owner) > 0 && b.namedOn != conn+1 {
		i = 0
	}
	if i < 0 {
		return
	}
	carry := f.owner[i].carry
	f.owner = slices.Delete(f.owner, i, i+1)
	s.notesSettleLocked(ctx, carry, taken)
	b.tidyFlight(id)
}

// notesOwnerExpireLocked settles the owner's messages to conversation id whose notice can no longer come
// (notesOwnerWait) as outcomes never learned: the block each carried is kept. b.mu is held.
func (s *Service) notesOwnerExpireLocked(ctx context.Context, id string) {
	b := &s.directions
	f := b.inflight[id]
	if f == nil {
		return
	}
	now := b.clock()
	i := 0
	for i < len(f.owner) && now.Sub(f.owner[i].at) >= notesOwnerWait {
		s.notesSettleLocked(ctx, f.owner[i].carry, true)
		i++
	}
	f.owner = f.owner[i:]
	b.tidyFlight(id)
}

func leadIdle(c proto.Session, known bool) bool {
	return convpins.LeadIdle(c, known, backgroundRunning(c))
}

// directionContext is the block a new Agent gets for the directions its work belongs to: the direction of lead (the
// leader conversation supervising or starting it; "" none) and those filed under one of the projects slugs. Only
// directions with notes, current ones, each once, the lead's first; at most projectContextMost of them.
func (s *Service) directionContext(ctx context.Context, lead string, slugs []string) string {
	cfg := s.settings(ctx)
	var ids []string
	if lead != "" && slices.Contains(cfg.Leaders, lead) {
		ids = append(ids, lead)
	}
	if len(slugs) > 0 {
		b := &s.directions
		b.mu.Lock()
		if s.directionsLocked(ctx) {
			var more []string
			for id, d := range b.m {
				if d.EndedAt == nil && d.Notes != "" && d.Project != "" && slices.Contains(slugs, d.Project) && !slices.Contains(ids, id) {
					more = append(more, id)
				}
			}
			slices.Sort(more)
			ids = append(ids, more...)
		}
		b.mu.Unlock()
	}
	var blocks []string
	for _, id := range ids {
		if !slices.Contains(cfg.Leaders, id) {
			continue
		}
		if block := prompts.RenderTodoDirection(s.directionPrompt(ctx, id)); block != "" {
			blocks = append(blocks, block)
		}
		if len(blocks) == projectContextMost {
			break
		}
	}
	return strings.Join(blocks, "\n\n")
}

// directionStatus is the one-line status of the project leader id's direction is filed under, for its per-message
// context; "" when the direction has no notes (a leader without them sees its context as before), no project, or the
// knowledge base cannot be read.
func (s *Service) directionStatus(ctx context.Context, id string) string {
	d := s.directionOf(id)
	if d == nil || d.Notes == "" || d.Project == "" {
		return ""
	}
	e, err := s.knowledge.Get(ctx)
	if err != nil || e == nil {
		return ""
	}
	if p, ok := kbProjectBySlug(e, d.Project); ok {
		return clip(oneLine(p.OneLine), 300)
	}
	return ""
}
