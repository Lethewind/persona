package supervisequeue

import (
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
)

// LegacyDeadline anchors the entire receiver's window on its oldest item.
func LegacyDeadline[S any](list []S, now, deadline, last time.Time, interval, cooldown time.Duration, raised func(S) time.Time) time.Time {
	if !deadline.IsZero() {
		return deadline
	}
	if interval <= 0 {
		if !last.IsZero() {
			return last.Add(cooldown)
		}
		return time.Time{}
	}
	anchor := now
	for _, g := range list {
		if at := raised(g); !at.IsZero() && at.Before(anchor) {
			anchor = at
		}
	}
	return anchor.Add(interval)
}

// PartitionBatch applies a notice's merge deadline first, then that task's
// cooldown. A sibling with no future deadline can leave immediately.
func PartitionBatch[S any](list []S, now time.Time, interval, cooldown time.Duration, times func(S) (string, time.Time, time.Time, time.Time)) ([]S, []S, map[string]time.Time) {
	var due, waiting []S
	deadlines := map[string]time.Time{}
	cutoff := now.Add(time.Second)
	for _, g := range list {
		id, at, until, last := times(g)
		if until.IsZero() {
			if at.IsZero() || at.After(now) {
				at = now
			}
			until = at.Add(interval)
		}
		if !until.After(cutoff) && cooldown > 0 && !last.IsZero() {
			until = last.Add(cooldown)
		}
		if until.After(cutoff) {
			waiting = append(waiting, g)
			deadlines[id] = until
		} else {
			due = append(due, g)
		}
	}
	return due, waiting, deadlines
}

// ReleaseBatch may bypass the optional merge window but cannot consume
// an uncommitted checkpoint, even when another notice is urgent.
func ReleaseBatch[S any](current []S, pending map[string]S, now time.Time, urgent bool, idOf func(S) string, eligible func(S) (bool, time.Time), merge func([]S, []S) []S) []S {
	known := make(map[string]bool, len(current))
	for _, g := range current {
		known[idOf(g)] = true
	}
	var held []S
	for id, g := range pending {
		ok, until := eligible(g)
		if !ok || !urgent && (!known[id] || until.After(now.Add(time.Second))) {
			continue
		}
		held = append(held, g)
		delete(pending, id)
	}
	return merge(current, held)
}

// MarkRoutine records only actual admissions and bounds inactive history.
func MarkRoutine[S any](history map[string]time.Time, list []S, now time.Time, key func(S) string) map[string]time.Time {
	if history == nil {
		history = map[string]time.Time{}
	}
	for _, g := range list {
		if k := key(g); k != "" && now.After(history[k]) {
			history[k] = now
		}
	}
	if len(history) > 512 {
		cutoff := now.Add(-24 * time.Hour)
		for k, at := range history {
			if at.Before(cutoff) {
				delete(history, k)
			}
		}
	}
	return history
}

// GateReceiver applies the selected policy, returns waiting items to the
// outbox and releases eligible siblings at the same scheduling boundary.
// adjust updates only transient scheduling metadata on the newer signal.
func GateReceiver[S any](to string, list []S, pending map[string]S, sent map[string]string, batch map[string]time.Time,
	now, last time.Time, interval, cooldown time.Duration, enabled, urgent bool,
	identity func(S) (string, string), times func(S) (time.Time, time.Time, time.Time),
	eligible func(S) (bool, time.Time), adjust func(S, S, string, time.Time) S, merge func([]S, []S) []S) []S {
	if !urgent {
		var waiting []S
		deadlines := map[string]time.Time{}
		if enabled {
			list, waiting, deadlines = PartitionBatch(list, now, interval, cooldown, func(g S) (string, time.Time, time.Time, time.Time) {
				id, _ := identity(g)
				at, until, prior := times(g)
				return id, at, until, prior
			})
		} else {
			until := LegacyDeadline(list, now, batch[to], last, interval, cooldown, func(g S) time.Time { at, _, _ := times(g); return at })
			if until.After(now.Add(time.Second)) {
				waiting, list = list, nil
				for _, g := range waiting {
					id, _ := identity(g)
					deadlines[id] = until
				}
			} else {
				urgent = true
			}
		}
		for _, g := range waiting {
			id, key := identity(g)
			if sent[id] == key {
				delete(sent, id)
			}
			cur, ok := pending[id]
			if !ok {
				cur = g
			}
			pending[id] = adjust(cur, g, to, deadlines[id])
		}
	}
	if len(list) > 0 {
		list = ReleaseBatch(list, pending, now, urgent, func(g S) string { id, _ := identity(g); return id }, eligible, merge)
		for i, g := range list {
			list[i] = adjust(g, g, "", time.Time{})
			id, key := identity(g)
			sent[id] = key
		}
	}
	delete(batch, to)
	for _, g := range pending {
		_, until, _ := times(g)
		if !until.IsZero() && (batch[to].IsZero() || until.Before(batch[to])) {
			batch[to] = until
		}
	}
	return list
}

// WaitingLog tracks an outage across dispatches while the caller owns
// its scheduling lock. Emit the chosen line after releasing that lock.
func WaitingLog(since, last *time.Time, now time.Time, interval time.Duration, waiting int, main bool) string {
	if waiting == 0 {
		start := *since
		*since, *last = time.Time{}, time.Time{}
		if start.IsZero() {
			return ""
		}
		elapsed := now.Sub(start).Round(time.Second)
		if main {
			return fmt.Sprintf("supervise: main conversation found after %s; telling what waited", elapsed)
		}
		return fmt.Sprintf("supervise: what waited %s goes to the conversations that dispatched it", elapsed)
	}
	if since.IsZero() {
		*since, *last = now, now
		return fmt.Sprintf("supervise: no main conversation; %d signal(s) wait for one", waiting)
	}
	if now.Sub(*last) < interval {
		return ""
	}
	*last = now
	return fmt.Sprintf("supervise: still no main conversation after %s; %d signal(s) waiting", now.Sub(*since).Round(time.Second), waiting)
}

// Queueable keeps a reply and the matching turn end together. If no
// sibling can queue, the caller handles the original batch as a unit.
func Queueable[S any](entries []prompts.SuperviseEntry, list []S, validate func(S) bool, identity func(S) (string, bool, bool)) ([]prompts.SuperviseEntry, []S, []S) {
	replies := map[string]bool{}
	for _, g := range list {
		if todo, reply, _ := identity(g); reply && todo != "" {
			replies[todo] = true
		}
	}
	var out []prompts.SuperviseEntry
	var ready, waiting []S
	for i, g := range list {
		todo, _, covered := identity(g)
		if validate(g) || replies[todo] && covered {
			waiting = append(waiting, g)
			continue
		}
		ready = append(ready, g)
		out = append(out, entries[i])
	}
	if len(ready) == 0 {
		return entries, list, nil
	}
	return out, ready, waiting
}

// Dispatch separate payloads before a single combined digest, even
// when an earlier send failed or already delivered.
func Dispatch[S any](signals []S, single func(S) bool, send func([]S) bool) bool {
	var routine []S
	sent := false
	for _, g := range signals {
		if single(g) {
			sent = send([]S{g}) || sent
		} else {
			routine = append(routine, g)
		}
	}
	if len(routine) > 0 {
		sent = send(routine) || sent
	}
	return sent
}

func Excluding[S any](all, delivered []S, identity func(S) (string, string)) []S {
	accepted := map[[2]string]bool{}
	for _, g := range delivered {
		id, key := identity(g)
		accepted[[2]string{id, key}] = true
	}
	return slices.DeleteFunc(slices.Clone(all), func(g S) bool {
		id, key := identity(g)
		return accepted[[2]string{id, key}]
	})
}

// Publish a complete resume batch only after all its lookups succeeded.
func ClaimResume(busy *map[[2]string]struct{}, ids [][2]string) func() {
	if *busy == nil {
		*busy = map[[2]string]struct{}{}
	}
	for _, id := range ids {
		(*busy)[id] = struct{}{}
	}
	return func() {
		for _, id := range ids {
			delete(*busy, id)
		}
	}
}

// Merge keeps the position of the first occurrence of each signal.
func Merge[S any](a, b []S, identity func(S) (string, string), combine func(S, S) S) []S {
	out := slices.Clone(a)
	index := make(map[string]int, len(a)+len(b))
	for i, g := range a {
		id, _ := identity(g)
		if _, exists := index[id]; !exists {
			index[id] = i
		}
	}
	for _, g := range b {
		id, _ := identity(g)
		if pos, exists := index[id]; exists {
			out[pos] = combine(out[pos], g)
		} else {
			index[id] = len(out)
			out = append(out, g)
		}
	}
	return out
}

// ClaimBatch runs under the scheduling lock. Capture immutable identities
// because later screening can filter and overwrite the input slice.
// Passing nil to the release function handles an early return.
func ClaimBatch[S any](taken map[string]string, list []S, identity func(S) (string, string)) func(map[string]string, []S) {
	claims := make(map[string]string, len(list))
	for _, g := range list {
		id, key := identity(g)
		taken[id], claims[id] = key, key
	}
	return func(sent map[string]string, ready []S) {
		for id, key := range claims {
			if taken[id] == key {
				delete(taken, id)
			}
		}
		for _, g := range ready {
			id, key := identity(g)
			sent[id] = key
		}
	}
}

// FinishBatch preserves another recipient's successful send when a
// deferred batch restores the previous cooldown timestamp.
func FinishBatch[S any](mu *sync.Mutex, last *time.Time, now, prev time.Time, delivered, gating bool, recipients int, wait, suppressed []S, restore func([]S, time.Time, time.Time)) {
	if gating || delivered && recipients > 1 {
		mu.Lock()
		if delivered && last.Before(now) {
			*last = now
		} else if !delivered && last.Equal(now) {
			*last = prev
		}
		mu.Unlock()
	}
	if delivered {
		now = time.Time{}
	}
	if len(wait) > 0 {
		restore(wait, now, prev)
	}
	if len(suppressed) > 0 {
		restore(suppressed, now, prev)
	}
}

// SelectEntries keeps text, acknowledgement and retry sets disjoint.
func SelectEntries[S any](list []S, check func(S) (prompts.SuperviseEntry, bool, bool), prepare func(S, prompts.SuperviseEntry) (S, bool)) (entries []prompts.SuperviseEntry, kept, moot, retry []S) {
	for _, g := range list {
		e, ok, deferRetry := check(g)
		if deferRetry {
			retry = append(retry, g)
		} else if !ok {
			moot = append(moot, g)
		} else if ready, include := prepare(g, e); include {
			entries, kept = append(entries, e), append(kept, ready)
		}
	}
	return
}

// Gather selects clean rows and starts at most one checkpoint per dirty
// identity. A later wake sees the committed value or the next save floor.
func Gather[S any](pending map[string]S, saving *map[string]bool, now time.Time, deadline func(S) time.Time, save func(S), prepare func(S) (S, bool)) []S {
	var ready []S
	for id, g := range pending {
		if at := deadline(g); !at.IsZero() {
			if !now.Before(at) && !(*saving)[id] {
				if *saving == nil {
					*saving = make(map[string]bool)
				}
				(*saving)[id] = true
				save(g)
			}
			continue
		}
		g, _ = prepare(g)
		pending[id] = g
		ready = append(ready, g)
	}
	return ready
}

// TakeDue partitions the latest rows after route discovery. A signal can
// have changed while the caller released its scheduling lock.
func TakeDue[S any](pending map[string]S, waits map[string]bool, prepare func(S) (S, bool), blocked func(S) bool, take func(S) S) ([]S, map[string]S) {
	held := make(map[string]S)
	var ready []S
	for id, row := range pending {
		g, active := prepare(row)
		if active || waits[id] || blocked(g) {
			held[id] = g
		} else {
			ready = append(ready, take(g))
		}
	}
	return ready, held
}
