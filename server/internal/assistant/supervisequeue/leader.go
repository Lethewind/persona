package supervisequeue

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// DispatchLeader preserves order inside each independently transferable task.
// Ordinary digests without a stop can still share a single transport request.
func DispatchLeader[S any](signals []S, single func(S) bool, task func(S) string, stop func(S) bool, send func([]S) bool) bool {
	if !slices.ContainsFunc(signals, stop) {
		return Dispatch(signals, single, send)
	}
	groups := map[string][]S{}
	var order []string
	for _, g := range signals {
		id := task(g)
		if _, seen := groups[id]; !seen {
			order = append(order, id)
		}
		groups[id] = append(groups[id], g)
	}
	delivered := false
	for _, id := range order {
		delivered = Dispatch(groups[id], single, send) || delivered
	}
	return delivered
}

// An ordinary member has its own pending ID, key and assignment boundary.
// Keep this small manifest even when a lost response removes the payload.
type leaderMember [4]string

const (
	memberTask = iota
	memberID
	memberKey
	memberEpoch
)

func LeaderMember(todo, id, key string, since time.Time) StopReceipt {
	return StopReceipt{todo: todo, to: id, assignment: key, generation: since}
}

func leaderMembers[S any](signals []S, event func(S) StopReceipt, legacy bool) string {
	var members []leaderMember
	for _, g := range signals {
		item := event(g)
		if item.key != "" || item.to == "" {
			continue
		}
		epoch := ""
		if !legacy {
			epoch = item.generation.UTC().Format(time.RFC3339Nano)
		}
		members = append(members, leaderMember{item.todo, item.to, item.assignment, epoch})
	}
	if len(members) == 0 {
		return ""
	}
	data, _ := json.Marshal(members)
	return string(data)
}

// Older prepared requests have the original signals but no manifest. Their
// attempt time is the upper bound for any assignment they can acknowledge.
func OpenLeaders[S any](entries map[string]bool, event func(S) StopReceipt) OpenReceipts {
	open := OpenStops(entries)
	for token, r := range open {
		if r.members != "" || r.replay == "" || r.target == "" {
			continue
		}
		var raw [2]json.RawMessage
		var signals []S
		if json.Unmarshal([]byte(r.replay), &raw) == nil && json.Unmarshal(raw[1], &signals) == nil {
			r.members = leaderMembers(signals, event, true)
			open[token] = r
		}
	}
	return open
}

func (r StopReceipt) companions() []leaderMember {
	var members []leaderMember
	if r.members != "" {
		_ = json.Unmarshal([]byte(r.members), &members)
	}
	return members
}

func (m leaderMember) current(since, tried time.Time) bool {
	if m[memberEpoch] == "" {
		return !tried.Before(since)
	}
	return m[memberEpoch] == since.UTC().Format(time.RFC3339Nano)
}

func (open OpenReceipts) HoldsMember(todo, id, key string, since time.Time) bool {
	for _, r := range open {
		for _, m := range r.companions() {
			if m[memberTask] == todo && m[memberID] == id && m[memberKey] == key && m.current(since, r.tried) {
				return true
			}
		}
	}
	return false
}

func memberSlot(todo, id, key string) (string, string) {
	return SourceFingerprint(key, todo, "leader_member", id)
}

func MemberDelivered[F any](history map[string]F, todo, id, key string, observed, since time.Time, read func(F) (string, string, time.Time)) bool {
	slot, hash := memberSlot(todo, id, key)
	_, digest, tried := read(history[slot])
	return digest == hash && !tried.Before(observed) && !tried.Before(since)
}

func (h stops[F]) confirmMembers(r StopReceipt) {
	for _, m := range r.companions() {
		todo := m[memberTask]
		_, _, since := h.read(h.history[AssignmentSlot(todo)])
		if !m.current(since, r.tried) {
			continue
		}
		slot, hash := memberSlot(todo, m[memberID], m[memberKey])
		_, _, prior := h.read(h.history[slot])
		at := laterReportTime(since, r.tried)
		if at.After(prior) {
			h.history[slot] = h.stamp(todo, "", hash, at)
		}
	}
}

// RetireLeader uses the lease-bound device transport and conversation guards
// directly. A ledger lookup does not start a turn or assign work.
func RetireLeader(ctx context.Context, machine string, params map[string]any, out any,
	available func(context.Context, string, any) error, call func(context.Context, assistantwire.DeviceCall) (json.RawMessage, error)) error {
	session, _ := params["session_id"].(string)
	id, _ := params["retire_client_msg_id"].(string)
	if machine == "" || id == "" || session == "" || len(params) != 2 {
		return errors.New("invalid retirement target")
	}
	if err := available(ctx, machine, params); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	result, err := call(ctx, assistantwire.DeviceCall{Device: machine, Method: assistantwire.DeviceSessionSendOnce, Params: raw})
	if err != nil {
		return err
	}
	if err := available(ctx, machine, params); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return json.Unmarshal(result, out)
}

type leaderBook interface {
	Register(context.Context, func(map[string]bool) bool) error
	Settle(context.Context, func(map[string]bool) bool)
}

// An attempt is the exact set of journal keys, including the generation,
// original payload and timestamp. No late callback can recreate a retired key.
type leaderAttempt map[string]bool

func (a leaderAttempt) transition(probe bool, members string) func(map[string]bool) bool {
	return func(entries map[string]bool) bool {
		for token := range a {
			if _, ok := entries[token]; !ok {
				return false
			}
		}
		for token, r := range OpenStops(a) {
			delete(entries, token)
			if probe {
				RecordStop(entries, DoubtedStop, r.todo, r.key, r.to, r.assignment, r.delivery, r.target, r.generation, r.tried, "", cmp.Or(r.members, members))
			}
		}
		return len(a) > 0
	}
}

// WithdrawLeaders runs under the relay lock, in the same save as the pending
// withdrawal. A late receipt remains admissible, but the request is gone.
func WithdrawLeaders[S any](entries map[string]bool, event func(S) StopReceipt) bool {
	changed := false
	for token, r := range OpenLeaders(entries, event) {
		if r.action == DoubtedStop && r.target != "" && r.replay != "" {
			changed = leaderAttempt{token: false}.transition(true, r.members)(entries) || changed
		}
	}
	return changed
}

func LeaderMayHaveTaken(err error) bool { return apierr.ChannelSendUncertain(err) }

// Both dispatch paths consume the same outcome. A failure to checkpoint an
// ambiguous result keeps the probe in memory and schedules a relay resave.
// A positive result stays registered until the receipt checkpoint commits.
func (a leaderAttempt) finish(ctx context.Context, book leaderBook, err error, logf func(string, ...any), members string) {
	if err == nil {
		return
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if LeaderMayHaveTaken(err) {
		book.Settle(cleanup, a.transition(true, members))
		return
	}
	remove := a.transition(false, members)
	if drop := book.Register(cleanup, remove); drop != nil {
		logf("supervise: retry release of refused leader attempt: %v", drop)
		book.Settle(cleanup, remove)
	}
}

// JournalLeader persists the exact request before the first possible write.
func JournalLeader[S any](ctx context.Context, book leaderBook, signals []S, event func(S) StopReceipt, address, id string, at time.Time, send func() error, beforeSend func(error) error, logf func(string, ...any), params map[string]any) error {
	if !slices.ContainsFunc(signals, func(g S) bool { return event(g).key != "" }) {
		return send()
	}
	raw, err := json.Marshal([2]any{params, signals})
	if err != nil {
		return beforeSend(err)
	}
	members := leaderMembers(signals, event, false)
	tokens := leaderAttempt{}
	for _, g := range signals {
		r := event(g)
		RecordStop(tokens, DoubtedStop, r.todo, r.key, r.to, r.assignment, id, address, r.generation, at, string(raw), members)
	}
	if err := book.Register(ctx, func(entries map[string]bool) bool { maps.Copy(entries, tokens); return true }); err != nil {
		return beforeSend(err)
	}
	err = send()
	tokens.finish(ctx, book, err, logf, members)
	return err
}

// Probe at the original address before replay. Only a prepared leader
// request needs an independent send budget within the parent lease.
func (r StopReceipt) Probe(ctx context.Context, parse func(string) (string, string, bool), direction func(string) string,
	scan func(context.Context, string, string, string, string, time.Time) bool) (machine, session string, leader, found bool) {
	machine, session, leader = parse(r.target)
	once, match := r.delivery, ""
	if leader {
		once, match = strings.TrimPrefix(once, proto.SegmentOnceIDPrefix), r.delivery
	} else {
		machine, session = direction(r.to), r.to
	}
	if deadline, ok := ctx.Deadline(); ok && r.replay != "" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Until(deadline)/2)
		defer cancel()
	}
	return machine, session, leader, scan(ctx, machine, session, once, match, r.tried)
}

// ReplayLeader may send only a complete, valid, still registered request.
// Mixed legacy requests are first fenced at the hub. Empty history by itself
// cannot authorize a replacement, even when one member changed owners.
func ReplayLeader[M, S any](ctx context.Context, book interface {
	SettlementBook[M]
	leaderBook
}, routing *sync.RWMutex, r StopReceipt, session string, event func(S) StopReceipt, task func(S) string,
	validate func([]S) (bool, bool), call func(map[string]any, []S, any) error, logf func(string, ...any)) bool {
	if r.replay == "" || r.delivery == "" || session == "" || ctx.Err() != nil {
		return false
	}
	var raw [2]json.RawMessage
	var params map[string]any
	var signals []S
	if json.Unmarshal([]byte(r.replay), &raw) != nil || json.Unmarshal(raw[0], &params) != nil ||
		json.Unmarshal(raw[1], &signals) != nil || len(signals) == 0 || params["session_id"] != session || params["client_msg_id"] != r.delivery {
		return false
	}
	if !routing.TryRLock() {
		return false
	}
	defer routing.RUnlock()
	mixed := slices.ContainsFunc(signals, func(g S) bool { return task(g) != r.todo })
	valid, known := false, true
	if !mixed {
		valid, known = validate(signals)
	}
	if !known || ctx.Err() != nil {
		return false
	}
	var open OpenReceipts
	if !book.ReadWithin(ctx, func(_ map[string][]M, entries map[string]bool) { open = OpenLeaders(entries, event) }) {
		return false
	}
	tokens := leaderAttempt{}
	expected := map[StopReceipt]bool{}
	for _, g := range signals {
		item := event(g)
		if item.key == "" {
			continue
		}
		item.action, item.delivery, item.target = DoubtedStop, r.delivery, r.target
		item.generation, item.tried, item.replay, item.members = item.generation.UTC(), r.tried, r.replay, r.members
		expected[item] = true
		if !open.Current(item.todo, item.generation, item.tried, time.Time{}, time.Time{}, time.Time{}) {
			valid = false
		}
	}
	if !expected[r] {
		return false
	}
	found := false
	for token, item := range open {
		if expected[item] {
			found = found || item == r
			tokens[token] = false
			delete(expected, item)
		}
	}
	if !found || ctx.Err() != nil {
		return false
	}
	if mixed || !valid && r.members != "" {
		var result map[string]bool
		// No client_msg_id: older hubs reject the operation before dispatch.
		req := map[string]any{"session_id": session, "retire_client_msg_id": r.delivery}
		if call(req, nil, &result) != nil {
			return false
		}
		if result["sent_before"] {
			return true
		}
		if result["retired"] {
			// The original identity is permanently unavailable to dispatch.
			// Pending members can now compete separately through normal routing.
			book.Settle(ctx, tokens.transition(false, r.members))
		}
		return false
	}
	if !valid || len(expected) != 0 {
		book.Settle(ctx, tokens.transition(true, r.members))
		return false
	}
	err := call(params, signals, nil)
	tokens.finish(ctx, book, err, logf, r.members)
	return err == nil
}

// RetryLeader keeps a single scan across bounded passes. Every new attempt
// gets its own cutoff and cursor. Once the node may have taken the text,
// the only success path for a stop batch is a transcript match.
func RetryLeader(ctx context.Context, wait time.Duration, started []time.Time, check, uncertain bool,
	online func() bool, scan func(time.Time, *[2]int) bool, send func(time.Time) (again, doubt bool, err error), delivered func()) {
	deadline, attempted := time.Now().Add(24*time.Hour), time.Now()
	if len(started) > 0 {
		attempted = started[0]
	}
	var cursor [2]int
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if !online() {
			return
		}
		if check && uncertain {
			if scan(attempted, &cursor) {
				delivered()
				return
			}
		} else {
			attempted = time.Now()
			again, doubt, err := send(attempted)
			if !again {
				return
			}
			if err == nil {
				delivered()
				return
			}
			uncertain, cursor = doubt, [2]int{}
		}
		if wait < 10*time.Minute {
			wait *= 2
		} else {
			wait = 30 * time.Minute
		}
	}
}

// CurrentBatch fences late callbacks from a previous assignment, including
// a handoff back to the same leader. Keep entries paired with their signals.
func CurrentBatch[S any](entries []prompts.SuperviseEntry, sent, all, receipts []S, current func(S) bool) ([]prompts.SuperviseEntry, []S, []S, []S) {
	out := make([]prompts.SuperviseEntry, 0, len(entries))
	kept := make([]S, 0, len(sent))
	for i, g := range sent {
		if current(g) {
			out = append(out, entries[i])
			kept = append(kept, g)
		}
	}
	stale := func(g S) bool { return !current(g) }
	return out, kept, slices.DeleteFunc(slices.Clone(all), stale), slices.DeleteFunc(slices.Clone(receipts), stale)
}
