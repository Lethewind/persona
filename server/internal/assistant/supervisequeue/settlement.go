package supervisequeue

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A negative entry in the relay's supervision ledger never grants closeout.
// Only the tagged records below are settlement work. Keep their keys disjoint
// from legacy conversation|todo and conversation-NUL-todo grants.
const stopPrefix = "stop/v1:"

const (
	DeliveredStop  = "delivered"
	ReleaseStop    = "release"
	DoubtedStop    = "doubted"
	MoveStop       = "move"
	DeferredStop   = "deferred"
	LeaderStop     = "leader"
	assignmentStop = "assign"
)

// StopReceipt is the minimum evidence needed after losing the relay head.
// Only a prepared, once-guarded leader send carries its original payload.
// Older probes have no replay authority, even if they carry a client ID.
type StopReceipt struct {
	action, todo, key, to, assignment, delivery, target string
	generation, tried                                   time.Time
	step                                                uint64
	chain, replay, members                              string
}

// A pending job's route and reservation survive serialization, while the
// admission snapshot is local to the send that took it.
type Owner struct {
	generation       time.Time
	route, recipient string
}

func Ownership(at time.Time, to, recipient string) Owner { return Owner{at.UTC(), to, recipient} }

func StopEvent(todo, key, to, assignment string, generation time.Time) StopReceipt {
	return StopReceipt{todo: todo, key: key, to: to, assignment: assignment, generation: generation}
}

// RecordBatch keeps the original admission time for pre-generation heads.
func RecordBatch[S any](book map[string]bool, action string, list []S, event func(S) StopReceipt, to, delivery, target string, queued, tried, doubt time.Time) {
	for _, signal := range list {
		r := event(signal)
		if r.key == "" {
			continue
		}
		at := TranscriptCutoffSince(tried, doubt)
		if r.generation.IsZero() && at.IsZero() {
			at = queued
		}
		RecordStop(book, action, r.todo, r.key, to, r.assignment, delivery, target, r.generation, at)
	}
}

func RecordStop(book map[string]bool, action, todo, key, to, assignment, delivery, target string, generation, tried time.Time, replay ...string) {
	if key == "" {
		return
	}
	var members string
	if action == LeaderStop {
		// A positive response or a live transcript match supersedes the
		// preflight token for this send, never another worker or a later send.
		for token, r := range OpenStops(book) {
			if r.action == DoubtedStop && r.target != "" && r.delivery == delivery && r.todo == todo && r.key == key && r.to == to && r.generation.Equal(generation) {
				if r.members != "" {
					members, tried = r.members, r.tried
				}
				delete(book, token)
			}
		}
	}
	fields := []string{action, todo, key, to, assignment, delivery, target, generation.UTC().Format(time.RFC3339Nano), tried.UTC().Format(time.RFC3339Nano)}
	// The queue rewrite and its journal share a lock. Number outstanding
	// hops of this reservation there, including repeated edges in a cycle.
	if action == MoveStop {
		var step uint64
		// A drained journal can start again at step one while the same
		// reservation is still queued. Give each run its own sequence.
		chain := rand.Text()
		for _, r := range OpenStops(book) {
			if r.action == MoveStop && r.todo == todo && r.key == key && r.generation.Equal(generation) {
				if r.step >= step {
					step, chain = r.step, r.chain
				}
			}
		}
		fields = append(fields, strconv.FormatUint(step+1, 10), chain)
	}
	var payload string
	if action == DoubtedStop && len(replay) > 0 {
		payload = replay[0]
		if len(replay) > 1 {
			members = replay[1]
		}
	}
	if payload != "" || members != "" {
		fields = append(fields, "", "", payload)
		if members != "" {
			fields = append(fields, members)
		}
	}
	data, _ := json.Marshal(fields)
	book[stopPrefix+string(data)] = false
}

func OpenStops(book map[string]bool) OpenReceipts {
	var open map[string]StopReceipt
	for token, grant := range book {
		raw, ok := strings.CutPrefix(token, stopPrefix)
		if !ok || grant {
			continue
		}
		var f [13]string
		if json.Unmarshal([]byte(raw), &f) != nil {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, f[7])
		tried, terr := time.Parse(time.RFC3339Nano, f[8])
		if err != nil || terr != nil {
			continue
		}
		if open == nil {
			open = make(map[string]StopReceipt)
		}
		step, _ := strconv.ParseUint(f[9], 10, 64)
		open[token] = StopReceipt{f[0], f[1], f[2], f[3], f[4], f[5], f[6], at, tried, step, f[10], f[11], f[12]}
	}
	return open
}

// StopFingerprint keeps the historical destination slot and key-only digest.
func StopFingerprint(todo, to, key string) (string, string) {
	parts := []string{todo, "all_stopped"}
	if to != "" {
		parts = append(parts, to)
	}
	return EntryFingerprint(parts, prompts.SuperviseEntry{}, "", key, "", false, false, true)
}

// AssignmentSlot tracks the last explicit transfer separately from a
// configuration change. A repeated transfer to the same owner is idempotent.
func AssignmentSlot(todo string) string {
	slot, _ := SourceFingerprint("", todo, "all_stopped", "assignment")
	return slot
}

// ReceiptSlot is shared by implicit routes. Its value records the destination
// that actually received the event and the generation of that delivery.
func ReceiptSlot(todo, assignment string) string {
	slot, _ := SourceFingerprint("", todo, "all_stopped", "receipt", assignment)
	return slot
}

type OpenReceipts map[string]StopReceipt

// StopSnapshot is captured with the journal under the outbox lock. The
// physical queue address can differ from the route in an old payload.
type StopSnapshot struct {
	floor       map[string]time.Time
	destination map[string]string
	intents     map[string]string
}

func (s *StopSnapshot) Observe(todo string, times ...time.Time) {
	if s.floor == nil {
		s.floor = make(map[string]time.Time)
	}
	for _, at := range times {
		if at.After(s.floor[todo]) {
			s.floor[todo] = at
		}
	}
}

// Early reservations predate the fingerprint's explicit task binding.
func (s *StopSnapshot) ObserveHistory(slot, todo string, at time.Time) {
	if todo == "" {
		var parts []string
		if !strings.Contains(slot, "all_stopped") || json.Unmarshal([]byte(slot), &parts) != nil || len(parts) < 2 || parts[1] != "all_stopped" {
			return
		}
		todo = parts[0]
	}
	s.Observe(todo, at)
}

func (s *StopSnapshot) Queued(r StopReceipt, to string, withdrawn bool, times ...time.Time) {
	if r.key == "" {
		return
	}
	s.Observe(r.todo, r.generation)
	s.Observe(r.todo, times...)
	if !withdrawn {
		s.locate(r, to)
	}
}

func (s *StopSnapshot) locate(r StopReceipt, to string) {
	if s.destination == nil {
		s.destination = make(map[string]string)
	}
	slot := r.moveSlot()
	if old, ok := s.destination[slot]; ok && old != to {
		to = "" // conflicting evidence cannot select an endpoint
	}
	s.destination[slot] = to
}

// BindTransfer keeps a bulk handover's independent task identities.
func (s *StopSnapshot) BindTransfer(todo, id string) {
	if s.intents == nil {
		s.intents = make(map[string]string)
	}
	s.intents[todo] = id
}

// Assignments stages the boundary with the routing change. A repeated
// request can finish the fingerprint write even after a process restart.
type Assignments map[string]StopReceipt

func PlanAssignments[F any](history map[string]F, open OpenReceipts, snapshot StopSnapshot, todos map[string]bool, target string,
	now, last time.Time, read func(F) (string, string, time.Time), intent ...string) Assignments {
	plan := Assignments{}
	for _, r := range open {
		snapshot.Observe(r.todo, r.generation, r.tried)
		for _, m := range r.companions() {
			snapshot.Observe(m[memberTask], r.tried)
		}
	}
	for todo := range todos {
		id := snapshot.intents[todo]
		if len(intent) > 0 {
			id = intent[0]
		}
		owner, applied, at := read(history[AssignmentSlot(todo)])
		for _, r := range open {
			if r.action == assignmentStop && r.todo == todo && r.generation.After(at) {
				owner, applied, at = r.to, r.delivery, r.generation
				plan[todo] = r
			}
		}
		// A queue checkpoint may lag *both* legs of a round trip. The
		// task row's identity distinguishes that case from a true retry.
		if owner == target && (id == "" || applied == id) {
			continue
		}
		// Only an existing explicit assignment can bootstrap without an
		// epoch. An older slot naming another owner is an unfinished handoff.
		if id != "" || owner != "" || len(intent) == 0 {
			// After a failed outbound queue write the old owner's receipt
			// can be newer than the slot, even with a cold manager clock.
			_, _, receipt := read(history[ReceiptSlot(todo, "explicit:"+target)])
			if receipt.After(at) {
				at = receipt
			}
			at = NextReservation(now, at, laterReportTime(last, snapshot.floor[todo]))
		}
		plan[todo] = StopReceipt{action: assignmentStop, todo: todo, key: target, to: target, delivery: id, generation: at}
	}
	return plan
}

func (a Assignments) Stage(book map[string]bool) {
	for _, r := range a {
		if !r.generation.IsZero() {
			RecordStop(book, assignmentStop, r.todo, r.key, r.to, "", r.delivery, "", r.generation, time.Time{})
		}
	}
}

func (a Assignments) Moved(todo string, previous time.Time) (time.Time, bool) {
	r, ok := a[todo]
	return r.generation, ok && !r.generation.IsZero() && r.generation.After(previous)
}

func AdvanceAssignments[F any](next map[string]F, plan Assignments, read func(F) (string, string, time.Time), stamp func(string, string, string, time.Time) F) {
	// The assignment journal is saved with the queue. Applying it also
	// releases earlier reservations in the same history revision. Confirmed
	// destinations have an empty key and retain their receipt.
	if len(plan) == 0 {
		return
	}
	for slot, mark := range next {
		if !strings.Contains(slot, "all_stopped") {
			continue
		}
		var parts []string
		if json.Unmarshal([]byte(slot), &parts) != nil || (len(parts) != 2 && len(parts) != 3) || parts[1] != "all_stopped" {
			continue
		}
		key, digest, at := read(mark)
		if key == "" || !at.Before(plan[parts[0]].generation) {
			continue
		}
		if _, hash := StopFingerprint(parts[0], "", key); hash == digest {
			delete(next, slot)
		}
	}
	for todo, r := range plan {
		slot := AssignmentSlot(todo)
		owner, _, at := read(next[slot])
		if owner == "" || r.generation.After(at) {
			next[slot] = stamp(todo, r.to, r.delivery, r.generation)
		}
	}
}

// A queued message must still belong to the assignment being dispatched.
// Legacy entries use the original attempt or admission time.
func (open OpenReceipts) Current(todo string, generation, tried, doubted, queued, since time.Time) bool {
	for _, r := range open {
		if r.todo == todo && r.action == assignmentStop && r.generation.After(since) {
			since = r.generation
		}
	}
	return !cmp.Or(generation, TranscriptCutoffSince(tried, doubted), queued).Before(since)
}

// A handover, even back to an earlier owner, opens a new delivery epoch.
func (open OpenReceipts) Blocks(todo, key, assignment string, since time.Time) bool {
	for _, r := range open {
		if r.action == assignmentStop && r.todo == todo && r.generation.After(since) {
			return true
		}
		if r.todo == todo && r.key == key && (r.assignment == assignment || r.generation.IsZero()) && !r.epoch().Before(since) {
			return true
		}
	}
	return false
}

func (r StopReceipt) epoch() time.Time {
	if r.generation.IsZero() {
		return r.tried
	}
	return r.generation
}

func StopOutcome(delivered bool, tried, doubt time.Time) string {
	switch {
	case delivered:
		return DeliveredStop
	case tried.IsZero() && doubt.IsZero():
		return ReleaseStop
	default:
		return DoubtedStop
	}
}

// StopScans stores only the contiguous sequence interval already examined.
// Search the tail again on every pass, even for a resumed scan.
type StopScans struct {
	probing sync.Mutex
	mu      sync.Mutex
	pages   map[string][2]int
}

type StopProbe func(context.Context, StopReceipt, *[2]int) bool

// LeaderItems adapts a mixed batch's existing outbox ID to the relay
// matcher. Empty IDs are eligible only for the live legacy text probe.
func LeaderItems(items []proto.Item, id string) []proto.Item {
	if id == "" {
		return items
	}
	selected := slices.Clone(items)
	for i, it := range selected {
		if it.ClientMsgID == id {
			selected[i].ClientMsgID = proto.SegmentOnceIDPrefix + strings.TrimPrefix(id, proto.SegmentOnceIDPrefix)
		} else if it.ClientMsgID != "" {
			selected[i].Role = ""
		}
	}
	return selected
}

func (s *StopScans) probe(ctx context.Context, open OpenReceipts, scan StopProbe) map[string]bool {
	if !s.probing.TryLock() {
		return nil
	}
	defer s.probing.Unlock()
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(5 * time.Second)
	}
	// Leave the last fifth for reloading the journal and both writes.
	until := deadline.Add(-time.Until(deadline) / 5)
	var tokens []string
	for token, r := range open {
		if r.action == DoubtedStop {
			tokens = append(tokens, token)
		}
	}
	// A transition can replace a prepared token with a read-only token
	// or remove a refused attempt between scans.
	s.mu.Lock()
	for token := range s.pages {
		if _, exists := open[token]; !exists {
			delete(s.pages, token)
		}
	}
	s.mu.Unlock()
	found := map[string]bool{}
	// A prepared digest can cover several tasks. Probe and replay the
	// original message once, sharing its result across the batch.
	batches := make(map[[3]string]bool)
	for i, token := range tokens {
		limit := time.Second
		if open[token].replay != "" {
			limit *= 2
		}
		budget := min(limit, time.Until(until)/time.Duration(len(tokens)-i))
		if budget <= 0 || ctx.Err() != nil {
			break
		}
		r := open[token]
		batch := [3]string{r.target, r.delivery, r.replay}
		if result, done := batches[batch]; done {
			found[token] = result
			continue
		}
		s.mu.Lock()
		cursor := s.pages[token]
		s.mu.Unlock()
		child, cancel := context.WithTimeout(ctx, budget)
		found[token] = scan(child, r, &cursor)
		cancel()
		if r.replay != "" {
			batches[batch] = found[token]
		}
		s.mu.Lock()
		if s.pages == nil {
			s.pages = map[string][2]int{}
		}
		s.pages[token] = cursor
		s.mu.Unlock()
	}
	return found
}

// Resolve moves by possession, not by address order. Keep a successor
// intact until its predecessor has transferred the same reservation.
type stops[F any] struct {
	history map[string]F
	read    func(F) (string, string, time.Time)
	stamp   func(todo, key, hash string, at time.Time) F
}

func (h stops[F]) owns(r StopReceipt) (string, bool) {
	slot, hash := StopFingerprint(r.todo, r.to, r.key)
	key, digest, at := h.read(h.history[slot])
	if !r.generation.IsZero() {
		return slot, OwnsReservation(r.key, hash, r.generation, key, digest, at)
	}
	// The pre-generation queue could have an implicit source slot.
	if digest != hash {
		slot, _ = StopFingerprint(r.todo, "", r.key)
		key, digest, at = h.read(h.history[slot])
	}
	_, _, since := h.read(h.history[AssignmentSlot(r.todo)])
	return slot, digest == hash && (key == "" || key == r.key) && !at.Before(since) && !at.After(r.tried)
}

func (open OpenReceipts) movingTo(r StopReceipt) bool {
	for _, move := range open {
		if move.action == MoveStop && move.todo == r.todo && move.key == r.key && move.target == r.to && move.generation.Equal(r.generation) {
			return true
		}
	}
	return false
}

// Confirm uses the same assignment, destination and receipt fences on a
// synchronous ACK, a leader callback and a replay after a failed save.
func Confirm[F any](history map[string]F, r StopReceipt, leader bool, read func(F) (string, string, time.Time), stamp func(string, string, string, time.Time) F) {
	h := stops[F]{history, read, stamp}
	slot, owns := h.owns(r)
	h.confirm(r, slot, owns, leader)
}
func (h stops[F]) confirm(r StopReceipt, slot string, owns, leader bool) {
	dest, hash := StopFingerprint(r.todo, r.to, r.key)
	receipt := ReceiptSlot(r.todo, r.assignment)
	_, _, since := h.read(h.history[AssignmentSlot(r.todo)])
	_, lastHash, last := h.read(h.history[receipt])
	_, digest, at := h.read(h.history[dest])
	epoch := r.epoch()
	if epoch.IsZero() || epoch.Before(since) || epoch.Before(last) || epoch.Before(at) {
		return
	}
	if epoch.Equal(last) && lastHash != hash || epoch.Equal(at) && digest != hash {
		return
	}
	if !owns && !leader && !r.generation.IsZero() {
		return
	}
	h.history[dest] = h.stamp(r.todo, "", hash, epoch)
	h.history[receipt] = h.stamp(r.todo, r.to, hash, epoch)
	delete(h.history, r.moveSlot())
	if owns && slot != dest {
		delete(h.history, slot)
	}
}

// The progress slot and the reservation change in the same history
// revision. Unnumbered legacy moves share the pre-sequence prefix.
func (r StopReceipt) moveSlot() string {
	slot, _ := SourceFingerprint("", r.todo, "all_stopped", "move", r.key, r.generation.UTC().Format(time.RFC3339Nano))
	return slot
}

func (h stops[F]) committed(r StopReceipt) bool {
	mark, ok := h.history[r.moveSlot()]
	if !ok {
		return false
	}
	sequence, chain, _ := h.read(mark)
	if chain != r.chain {
		return false
	}
	if sequence == releasedPrefix {
		return true
	}
	step, err := strconv.ParseUint(sequence, 10, 64)
	return err == nil && r.step <= step
}

// A release removes the last physical owner. Its chain must still be
// recognizable if the separate outbox deletion fails or loses its lease.
const releasedPrefix = "released"

// PruneReleased also handles a restart between the journal commit and
// garbage collection. Other fingerprint keys may contain arbitrary text.
func PruneReleased[F any](history map[string]F, open OpenReceipts, read func(F) (string, string, time.Time)) bool {
	var removed bool
	for slot, mark := range history {
		step, chain, _ := read(mark)
		if step != releasedPrefix {
			continue
		}
		var parts []string
		if json.Unmarshal([]byte(slot), &parts) != nil || len(parts) != 5 || parts[1] != "all_stopped" || parts[2] != "move" {
			continue
		}
		live := false
		for _, r := range open {
			if r.action == MoveStop && r.chain == chain && r.moveSlot() == slot {
				live = true
				break
			}
		}
		if !live {
			delete(history, slot)
			removed = true
		}
	}
	return removed
}

func (h stops[F]) resolve(open OpenReceipts, landed map[string]bool, snapshot StopSnapshot) (resolved []string, released []StopReceipt) {
	plan := Assignments{}
	for token, r := range open {
		if r.action == assignmentStop {
			if prior, ok := plan[r.todo]; !ok || r.generation.After(prior.generation) {
				plan[r.todo] = r
			}
			resolved = append(resolved, token)
			delete(open, token)
		}
	}
	AdvanceAssignments(h.history, plan, h.read, h.stamp)
	for token, r := range open {
		_, _, since := h.read(h.history[AssignmentSlot(r.todo)])
		// An old stop can be the only journal anchor of another task's
		// report. Its own receipt is fenced separately by confirm.
		if r.epoch().Before(since) && !slices.ContainsFunc(r.companions(), func(m leaderMember) bool {
			return m[memberTask] != r.todo
		}) {
			resolved = append(resolved, token)
			delete(open, token)
		} else if r.action != MoveStop {
			// An ACK or withdrawal replaces the head in the same revision.
			snapshot.locate(r, r.to)
		}
	}
	// Possession must advance before inferring that a missing source is
	// already applied. In a cycle the final address is also the first owner.
	var moves []string
	chains := make(map[string]string)
	// An edge we consumed is proof of possession at its source, even
	// after a later hop emptied that slot. Scope proof to the exact event.
	applied := make(map[[2]string]bool)
	for token, r := range open {
		if r.action == MoveStop {
			chains[r.moveSlot()] = r.chain
			// Check the saved prefix once, before following any edges.
			// A return to an earlier owner must never reopen that prefix.
			if h.committed(r) {
				applied[[2]string{r.moveSlot(), r.to}] = true
				resolved = append(resolved, token)
				delete(open, token)
				continue
			}
			moves = append(moves, token)
		}
	}
	slices.SortFunc(moves, func(a, b string) int { return cmp.Compare(open[a].step, open[b].step) })
	for len(moves) > 0 {
		progressed := false
		for _, token := range moves {
			r := open[token]
			slot, owns := h.owns(r)
			if !owns {
				continue
			}
			delete(open, token)
			resolved = append(resolved, token)
			progressed = true
			applied[[2]string{r.moveSlot(), r.to}] = true
			// For old unmarked cycles, possession at the endpoint in the
			// same snapshot proves the outgoing hop is already behind us.
			if r.chain == "" && r.to != "" && snapshot.destination[r.moveSlot()] == r.to {
				continue
			}
			dest, _ := StopFingerprint(r.todo, r.target, r.key)
			_, _, prior := h.read(h.history[dest])
			_, _, at := h.read(h.history[slot])
			if prior.Before(at) {
				h.history[dest] = h.history[slot]
				if !h.committed(r) {
					h.history[r.moveSlot()] = h.stamp(r.todo, strconv.FormatUint(r.step, 10), r.chain, at)
				}
			}
			if slot != dest {
				delete(h.history, slot)
			}
		}
		moves = slices.DeleteFunc(moves, func(k string) bool { _, ok := open[k]; return !ok })
		if !progressed {
			break
		}
	}
	// A committed chain can outlive journal deletion. Propagate evidence
	// backwards only after exhausting forward moves, also for old tuples.
	for len(moves) > 0 {
		before := len(moves)
		moves = slices.DeleteFunc(moves, func(token string) bool {
			r := open[token]
			slot, _ := h.owns(r)
			dest, _ := StopFingerprint(r.todo, r.target, r.key)
			_, digest, prior := h.read(h.history[dest])
			_, _, at := h.read(h.history[slot])
			_, hash := StopFingerprint(r.todo, r.target, r.key)
			reached := prior.After(r.epoch()) || prior.Equal(r.epoch()) && digest == hash
			if !at.After(r.epoch()) && !reached && !applied[[2]string{r.moveSlot(), r.target}] {
				return false
			}
			applied[[2]string{r.moveSlot(), r.to}] = true
			delete(open, token)
			resolved = append(resolved, token)
			return true
		})
		if before == len(moves) {
			break
		}
	}
	for token, r := range open {
		if r.action == MoveStop || r.action == DoubtedStop && !landed[token] {
			continue
		}
		slot, owns := h.owns(r)
		_, _, prior := h.read(h.history[slot])
		releasing := r.action == DeferredStop || r.action == ReleaseStop
		leader := r.action == LeaderStop || r.action == DoubtedStop && r.target != ""
		if !owns && !leader && !r.generation.IsZero() && prior.Before(r.generation) {
			if !releasing || !prior.IsZero() || open.movingTo(r) {
				continue
			}
		}
		switch r.action {
		case DeliveredStop, DoubtedStop, LeaderStop:
			// Keep the watermark and terminal evidence together until a
			// missing predecessor can be proved.
			if slices.ContainsFunc(moves, func(k string) bool { return open[k].moveSlot() == r.moveSlot() }) {
				continue
			}
			h.confirm(r, slot, owns, leader)
			h.confirmMembers(r)
		case ReleaseStop, DeferredStop:
			if owns || prior.IsZero() {
				delete(h.history, slot)
				// Even an old snapshot can have an applied move and no
				// watermark. Preserve the journal's chain in that case too.
				progress := r.moveSlot()
				if chain, ok := chains[progress]; ok {
					h.history[progress] = h.stamp(r.todo, releasedPrefix, chain, r.epoch())
				} else {
					delete(h.history, progress)
				}
				released = append(released, r)
			}
		default:
			continue
		}
		resolved = append(resolved, token)
	}
	return resolved, released
}

// MergePending reapplies a retirement or replacement to the winner of
// a conflicting write. Only new predecessors are additions, and an ACK
// removes only its own ancestors, even on a different current episode.
func MergePending[S any](base, target, fresh, out map[string]S, evidence func(S) (string, []string, bool),
	remove func(S, []string) S, sameOwner func(S, S) bool, merge func(old, local, current S) S) map[string]S {
	for id, row := range fresh {
		current, lineage, stop := evidence(row)
		if !stop || reflect.DeepEqual(base[id], target[id]) {
			continue
		}
		before, history, _ := evidence(base[id])
		after, kept, _ := evidence(target[id])
		if after == "" {
			if current == before && !sameOwner(base[id], row) {
				out[id] = row
			} else if before != "" && before != current {
				out[id] = remove(row, []string{before})
			}
			continue
		}
		if current != before && (after == before || !MayReplaceStop(after, current, lineage, false)) {
			out[id] = row
		} else {
			// A concurrently retired ancestor must not be reintroduced by a
			// stale snapshot of the same pending row.
			out[id] = merge(base[id], target[id], row)
		}
		var retired []string
		for _, k := range history {
			if !slices.Contains(kept, k) {
				retired = append(retired, k)
			}
		}
		if len(retired) > 0 {
			out[id] = remove(out[id], retired)
		}
	}
	return out
}

// SettlementBook changes only receipt tokens under the relay lock.
type SettlementBook[M any] interface {
	ReadWithin(context.Context, func(map[string][]M, map[string]bool)) bool
	RegisterWithin(context.Context, func(map[string]bool) bool) error
}

// Reconcile probes a snapshot without the reservation lock. Revalidate the
// tokens and their owners after acquiring it. A lost lease leaves the journal
// available to the next writer, including after a successful fingerprint save.
func Reconcile[M, F any](ctx context.Context, mu, scheduler *sync.Mutex, scans *StopScans, book SettlementBook[M], queued func(map[string][]M) StopSnapshot, scan StopProbe, decode func(map[string]bool) OpenReceipts,
	update func(func(map[string]F)) error, read func(F) (string, string, time.Time), stamp func(string, string, string, time.Time) F,
	release func(todo, key string, generation time.Time, deferred bool) bool) (bool, error) {
	var open OpenReceipts
	snapshot := func(_ map[string][]M, entries map[string]bool) { open = decode(entries) }
	if !book.ReadWithin(ctx, snapshot) {
		return false, errors.New("read stop settlements")
	}
	if len(open) == 0 {
		return true, nil
	}
	settle := func(landed map[string]bool) (bool, error) {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if !mu.TryLock() {
			return false, nil
		}
		defer mu.Unlock()
		var routes StopSnapshot
		if !book.ReadWithin(ctx, func(queues map[string][]M, entries map[string]bool) {
			open = decode(entries)
			for _, r := range open {
				if r.action == MoveStop && r.chain == "" {
					routes = queued(queues)
					break
				}
			}
		}) {
			return false, errors.New("reload stop settlements")
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		count := len(open)
		if count == 0 {
			return true, nil
		}
		var resolved []string
		var released []StopReceipt
		err := update(func(next map[string]F) {
			resolved, released = (stops[F]{next, read, stamp}).resolve(open, landed, routes)
		})
		if err != nil || len(resolved) == 0 {
			return false, err
		}
		for _, r := range released {
			if !scheduler.TryLock() {
				return false, nil
			}
			ok := ctx.Err() == nil && release(r.todo, r.key, r.generation, r.action == DeferredStop)
			scheduler.Unlock()
			if !ok {
				return false, ctx.Err()
			}
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		err = book.RegisterWithin(ctx, func(records map[string]bool) bool {
			for _, token := range resolved {
				delete(records, token)
			}
			return true
		})
		if err == nil {
			scans.mu.Lock()
			for _, token := range resolved {
				delete(scans.pages, token)
			}
			scans.mu.Unlock()
			if len(released) > 0 {
				err = update(func(next map[string]F) {
					PruneReleased(next, open, read)
				})
			}
		}
		return err == nil && len(resolved) == count, err
	}
	// Commit releases, moves and known deliveries before doing any I/O
	// against a node. Always re-read after probing outside the lock.
	for _, r := range open {
		if r.action != DoubtedStop {
			done, err := settle(nil)
			if err != nil || done {
				return done, err
			}
			if !book.ReadWithin(ctx, snapshot) {
				return false, errors.New("reload stop probes")
			}
			break
		}
	}
	for _, r := range open {
		if r.action == DoubtedStop {
			return settle(scans.probe(ctx, open, scan))
		}
	}
	return len(open) == 0, nil
}

// StopKnown accepts only receipts inside the active assignment. A legacy
// reservation still backed by pending work is not an acknowledgement.
// An unaddressed confirmed slot can be copied to the cross-route receipt
// without inventing a destination.
func StopKnown[F any](history map[string]F, todo, key, slot, hash, recipient string, pending, untold bool, read func(F) (string, string, time.Time)) (known, current, migrated bool) {
	_, _, since := read(history[AssignmentSlot(todo)])
	_, _, at := read(history[slot])
	current = !at.Before(since)
	if untold {
		return false, current, false
	}
	receipt := ReceiptSlot(todo, recipient)
	_, last, confirmed := read(history[receipt])
	if last == hash && !confirmed.Before(since) {
		return true, current, false
	}
	legacy, _ := StopFingerprint(todo, "", key)
	reserved, digest, seen := read(history[legacy])
	if legacy == slot || digest != hash || seen.Before(since) {
		return false, current, false
	}
	if reserved != "" {
		return reserved == key && !pending, current, false
	}
	if confirmed.Before(seen) && history != nil {
		history[receipt] = history[legacy]
		migrated = true
	}
	return true, current, migrated
}
