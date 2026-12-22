package storage

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
)

type Enqueue struct {
	RequestID string `json:"request_id"`
	Key       string `json:"key"`
	Dedup     string `json:"dedup"`
	Data      string `json:"data"`
	NotBefore int64  `json:"not_before,omitempty"`
}

type Claim struct {
	RequestID    string `json:"request_id"`
	Key          string `json:"key"`
	LeaseSeconds int    `json:"lease_seconds"`
}

type Renew struct {
	RequestID    string `json:"request_id"`
	Key          string `json:"key"`
	ID           string `json:"id"`
	Lease        string `json:"lease"`
	LeaseSeconds int    `json:"lease_seconds"`
}

type QueueList struct {
	Key   string `json:"key"`
	After string `json:"after,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

type Retry struct {
	RequestID string `json:"request_id"`
	Key       string `json:"key"`
	ID        string `json:"id"`
	Lease     string `json:"lease"`
	NotBefore int64  `json:"not_before"`
}

type Settle struct {
	RequestID string `json:"request_id"`
	Key       string `json:"key"`
	ID        string `json:"id"`
	Lease     string `json:"lease,omitempty"`
}

type JobView struct {
	ID         string `json:"id"`
	Dedup      string `json:"dedup"`
	Data       string `json:"data"`
	State      string `json:"state"`
	NotBefore  int64  `json:"not_before"`
	Attempts   int    `json:"attempts"`
	Lease      string `json:"lease,omitempty"`
	LeaseUntil int64  `json:"lease_until,omitempty"`
}

func jobView(job *Job, now time.Time) JobView {
	state := job.State
	if state == "leased" && job.LeaseUntil <= now.UnixMilli() {
		state = "unknown"
	}
	return JobView{ID: job.ID, Dedup: job.Dedup, Data: job.Data, State: state, NotBefore: job.NotBefore, Attempts: job.Attempts, Lease: job.Lease, LeaseUntil: job.LeaseUntil}
}

func enqueue(state *State, in Enqueue) (string, error) {
	if in.Dedup == "" || len(in.Dedup) > 128 || in.NotBefore < 0 {
		return "", ErrInvalid
	}
	data, err := decodeData(in.Data, ValueMost)
	if err != nil {
		return "", err
	}
	in.Data = base64.StdEncoding.EncodeToString(data)
	queue := state.Queues[in.Key]
	for _, job := range queue {
		if job.Dedup == in.Dedup {
			if job.Data != in.Data || job.NotBefore != in.NotBefore {
				return "", ErrConflict
			}
			return job.ID, nil
		}
	}
	if queue == nil {
		queue = map[string]*Job{}
		state.Queues[in.Key] = queue
	}
	job := &Job{ID: rand.Text(), Dedup: in.Dedup, Data: in.Data, State: "pending", NotBefore: in.NotBefore}
	queue[job.ID] = job
	return job.ID, nil
}

func queueCall(state *State, scope Scope, method string, params json.RawMessage, now time.Time) (any, bool, error) {
	if !scope.Granted.Queues {
		return nil, false, ErrDenied
	}
	switch method {
	case "storage.queue.list":
		var in QueueList
		if err := decode(params, &in); err != nil || len(in.After) > 80 || in.Limit < 0 || in.Limit > 32 {
			return nil, false, ErrInvalid
		}
		if in.Limit == 0 {
			in.Limit = 16
		}
		if err := allowed(scope.Granted, in.Key); err != nil {
			return nil, false, err
		}
		queue := state.Queues[in.Key]
		ids := make([]string, 0, len(queue))
		for id := range queue {
			if id > in.After {
				ids = append(ids, id)
			}
		}
		slices.Sort(ids)
		items := make([]JobView, 0, min(in.Limit, len(ids)))
		// A bounded, cursor-addressable page keeps every job accessible without
		// encoding every maximum-sized payload into one source frame.
		for _, id := range ids[:min(in.Limit, len(ids))] {
			items = append(items, jobView(queue[id], now))
		}
		return map[string]any{"items": items, "more": len(ids) > in.Limit}, false, nil
	case "storage.queue.enqueue":
		var in Enqueue
		if err := decode(params, &in); err != nil || in.Dedup == "" || len(in.Dedup) > 128 || in.NotBefore < 0 {
			return nil, false, ErrInvalid
		}
		if err := allowed(scope.Granted, in.Key); err != nil {
			return nil, false, err
		}
		data, err := decodeData(in.Data, ValueMost)
		if err != nil {
			return nil, false, err
		}
		in.Data = base64.StdEncoding.EncodeToString(data)
		return mutation(state, method, in.RequestID, in, now, func(copy *State) (any, error) {
			id, err := enqueue(copy, in)
			if err != nil {
				return nil, err
			}
			return map[string]string{"id": id}, nil
		})
	case "storage.queue.claim":
		var in Claim
		if err := decode(params, &in); err != nil || in.LeaseSeconds <= 0 || time.Duration(in.LeaseSeconds) > LeaseMost/time.Second {
			return nil, false, ErrInvalid
		}
		if err := allowed(scope.Granted, in.Key); err != nil {
			return nil, false, err
		}
		value, changed, err := mutation(state, method, in.RequestID, in, now, func(copy *State) (any, error) {
			var next *Job
			for _, job := range copy.Queues[in.Key] {
				if job.State == "leased" && job.LeaseUntil <= now.UnixMilli() {
					job.State = "unknown"
				}
				if job.State == "pending" && job.NotBefore <= now.UnixMilli() && (next == nil || job.NotBefore < next.NotBefore || job.NotBefore == next.NotBefore && job.ID < next.ID) {
					next = job
				}
			}
			if next == nil {
				return map[string]any{}, nil
			}
			next.State, next.Lease, next.Run = "leased", rand.Text(), scope.Run
			next.LeaseUntil = now.Add(time.Duration(in.LeaseSeconds) * time.Second).UnixMilli()
			next.Attempts++
			return map[string]any{"job": jobView(next, now)}, nil
		})
		if err != nil || changed {
			return value, changed, err
		}
		// A replay receipt records the original claim, not a renewable lease.
		// Never hand a lost/expired/replaced worker its old "leased" result.
		var replay struct {
			Job *JobView `json:"job"`
		}
		raw, err := json.Marshal(value)
		if err != nil || json.Unmarshal(raw, &replay) != nil {
			return nil, false, ErrCorrupt
		}
		if replay.Job != nil {
			job := state.Queues[in.Key][replay.Job.ID]
			if job == nil || job.State != "leased" || job.Run != scope.Run || job.Lease != replay.Job.Lease || job.LeaseUntil <= now.UnixMilli() {
				return nil, false, ErrStale
			}
		}
		return value, false, nil
	case "storage.queue.renew":
		var in Renew
		if err := decode(params, &in); err != nil || in.ID == "" || len(in.ID) > 80 || in.LeaseSeconds <= 0 || time.Duration(in.LeaseSeconds) > LeaseMost/time.Second {
			return nil, false, ErrInvalid
		}
		if err := allowed(scope.Granted, in.Key); err != nil {
			return nil, false, err
		}
		value, changed, err := mutation(state, method, in.RequestID, in, now, func(copy *State) (any, error) {
			job := copy.Queues[in.Key][in.ID]
			if job == nil {
				return nil, ErrNotFound
			}
			if job.State != "leased" || job.Run != scope.Run || in.Lease == "" || job.Lease != in.Lease || job.LeaseUntil <= now.UnixMilli() {
				return nil, ErrStale
			}
			// A shorter renewal must not shorten the live lease it extends.
			job.LeaseUntil = max(job.LeaseUntil, now.Add(time.Duration(in.LeaseSeconds)*time.Second).UnixMilli())
			return map[string]string{"id": job.ID, "state": job.State}, nil
		})
		if err != nil || changed {
			return value, changed, err
		}
		// A renewal receipt recovers its original result only while the exact
		// lease is still live; it cannot revive an expired/deleted/replaced run.
		job := state.Queues[in.Key][in.ID]
		if job == nil || job.State != "leased" || job.Run != scope.Run || in.Lease == "" || job.Lease != in.Lease || job.LeaseUntil <= now.UnixMilli() {
			return nil, false, ErrStale
		}
		return value, false, nil
	case "storage.queue.retry":
		var in Retry
		if err := decode(params, &in); err != nil || in.ID == "" || len(in.ID) > 80 || in.NotBefore < 0 {
			return nil, false, ErrInvalid
		}
		if err := allowed(scope.Granted, in.Key); err != nil {
			return nil, false, err
		}
		return mutation(state, method, in.RequestID, in, now, func(copy *State) (any, error) {
			// Time-relative admission applies only to a new mutation. An exact
			// lost-response replay must still recover after this deadline passes.
			if in.NotBefore < now.UnixMilli() || in.NotBefore > now.Add(24*time.Hour).UnixMilli() {
				return nil, ErrInvalid
			}
			job := copy.Queues[in.Key][in.ID]
			if job == nil {
				return nil, ErrNotFound
			}
			if job.State != "leased" || job.Run != scope.Run || in.Lease == "" || job.Lease != in.Lease || job.LeaseUntil <= now.UnixMilli() {
				return nil, ErrStale
			}
			// An explicit current-worker retry preserves the original job identity.
			// It grants no external effect and is never automatic for an unknown
			// lease or a lost worker; integrations must preserve their write gate.
			job.State, job.NotBefore, job.Lease, job.Run, job.LeaseUntil = "pending", in.NotBefore, "", "", 0
			return map[string]string{"id": job.ID, "state": job.State}, nil
		})
	case "storage.queue.ack", "storage.queue.forget":
		var in Settle
		if err := decode(params, &in); err != nil || in.ID == "" || len(in.ID) > 80 {
			return nil, false, ErrInvalid
		}
		if err := allowed(scope.Granted, in.Key); err != nil {
			return nil, false, err
		}
		return mutation(state, method, in.RequestID, in, now, func(copy *State) (any, error) {
			job := copy.Queues[in.Key][in.ID]
			if job == nil {
				return nil, ErrNotFound
			}
			if method == "storage.queue.forget" {
				if job.State != "completed" || in.Lease != "" {
					return nil, ErrConflict
				}
				delete(copy.Queues[in.Key], in.ID)
				if len(copy.Queues[in.Key]) == 0 {
					delete(copy.Queues, in.Key)
				}
				return map[string]bool{"deleted": true}, nil
			}
			if job.State != "leased" || job.Run != scope.Run || in.Lease == "" || job.Lease != in.Lease || job.LeaseUntil <= now.UnixMilli() {
				return nil, ErrStale
			}
			job.State, job.Lease, job.Run, job.LeaseUntil = "completed", "", "", 0
			return map[string]string{"id": job.ID, "state": job.State}, nil
		})
	default:
		return nil, false, ErrInvalid
	}
}

// NextPendingDue returns the earliest not_before timestamp among pending jobs
// in key. Leased, unknown and completed jobs are ignored so expired or
// uncertain work never schedules an automatic wakeup.
func NextPendingDue(state *State, key string) (time.Time, bool, error) {
	if state == nil || !extension.ValidStorageKey(key) {
		return time.Time{}, false, ErrInvalid
	}
	if err := state.Validate(); err != nil {
		return time.Time{}, false, err
	}
	var (
		earliest int64
		found    bool
	)
	for _, job := range state.Queues[key] {
		if job.State != "pending" {
			continue
		}
		if !found || job.NotBefore < earliest {
			earliest = job.NotBefore
			found = true
		}
	}
	if !found {
		return time.Time{}, false, nil
	}
	return time.UnixMilli(earliest), true, nil
}

// FreezeExpiredLeases transitions every expired leased job in key to unknown
// without creating or replaying any pending work.
func FreezeExpiredLeases(state *State, key string, now time.Time) (bool, error) {
	if state == nil || !extension.ValidStorageKey(key) {
		return false, ErrInvalid
	}
	if err := state.Validate(); err != nil {
		return false, err
	}
	copy := cloneState(state)
	nowMs := now.UnixMilli()
	changed := false
	for _, job := range copy.Queues[key] {
		if job.State == "leased" && job.LeaseUntil <= nowMs {
			job.State = "unknown"
			changed = true
		}
	}
	if !changed {
		return false, nil
	}
	if err := copy.Validate(); err != nil {
		return false, err
	}
	*state = copy
	return true, nil
}

// ClaimDuePending atomically freezes expired leases in key to unknown and
// claims the earliest due pending job (state == "pending" && not_before <= now)
// for host-initiated dispatch. Unknown, completed and active leased jobs are
// never eligible.
func ClaimDuePending(state *State, key, run string, leaseSeconds int, now time.Time) (JobView, bool, bool, error) {
	if state == nil || !extension.ValidStorageKey(key) || run == "" || leaseSeconds <= 0 || time.Duration(leaseSeconds) > LeaseMost/time.Second {
		return JobView{}, false, false, ErrInvalid
	}
	if err := state.Validate(); err != nil {
		return JobView{}, false, false, err
	}
	copy := cloneState(state)
	nowMs := now.UnixMilli()
	changed := false
	var next *Job
	for _, job := range copy.Queues[key] {
		if job.State == "leased" && job.LeaseUntil <= nowMs {
			job.State = "unknown"
			changed = true
		}
		if job.State == "pending" && job.NotBefore <= nowMs && (next == nil || job.NotBefore < next.NotBefore || job.NotBefore == next.NotBefore && job.ID < next.ID) {
			next = job
		}
	}
	if next == nil {
		if !changed {
			return JobView{}, false, false, nil
		}
		if err := copy.Validate(); err != nil {
			return JobView{}, false, false, err
		}
		*state = copy
		return JobView{}, false, true, nil
	}
	next.State, next.Lease, next.Run = "leased", rand.Text(), run
	next.LeaseUntil = now.Add(time.Duration(leaseSeconds) * time.Second).UnixMilli()
	next.Attempts++
	if err := copy.Validate(); err != nil {
		return JobView{}, false, false, err
	}
	*state = copy
	return jobView(next, now), true, true, nil
}

// AckDispatched marks a currently leased dispatched job completed. If the lease
// has already expired, the job transitions durably to unknown and ErrStale is
// returned so an expired attempt never completes silently.
func AckDispatched(state *State, key, id, lease, run string, now time.Time) (bool, error) {
	if state == nil || !extension.ValidStorageKey(key) || id == "" || len(id) > 80 || lease == "" || run == "" {
		return false, ErrInvalid
	}
	if err := state.Validate(); err != nil {
		return false, err
	}
	copy := cloneState(state)
	job := copy.Queues[key][id]
	if job == nil {
		return false, ErrNotFound
	}
	if job.State == "leased" && job.LeaseUntil <= now.UnixMilli() {
		job.State = "unknown"
		if err := copy.Validate(); err != nil {
			return false, err
		}
		*state = copy
		return true, ErrStale
	}
	if job.State != "leased" || job.Run != run || job.Lease != lease {
		return false, ErrStale
	}
	job.State, job.Lease, job.Run, job.LeaseUntil = "completed", "", "", 0
	if err := copy.Validate(); err != nil {
		return false, err
	}
	*state = copy
	return true, nil
}

// RetryDispatched returns a live leased dispatched job to pending with an
// explicit bounded future not_before while preserving job ID and dedup. An
// expired lease becomes unknown instead of pending.
func RetryDispatched(state *State, key, id, lease, run string, notBefore int64, now time.Time) (bool, error) {
	if state == nil || !extension.ValidStorageKey(key) || id == "" || len(id) > 80 || lease == "" || run == "" {
		return false, ErrInvalid
	}
	if notBefore < now.UnixMilli() || notBefore > now.Add(24*time.Hour).UnixMilli() {
		return false, ErrInvalid
	}
	if err := state.Validate(); err != nil {
		return false, err
	}
	copy := cloneState(state)
	job := copy.Queues[key][id]
	if job == nil {
		return false, ErrNotFound
	}
	if job.State == "leased" && job.LeaseUntil <= now.UnixMilli() {
		job.State = "unknown"
		if err := copy.Validate(); err != nil {
			return false, err
		}
		*state = copy
		return true, ErrStale
	}
	if job.State != "leased" || job.Run != run || job.Lease != lease {
		return false, ErrStale
	}
	job.State, job.NotBefore, job.Lease, job.Run, job.LeaseUntil = "pending", notBefore, "", "", 0
	if err := copy.Validate(); err != nil {
		return false, err
	}
	*state = copy
	return true, nil
}

// MarkLeaseUnknown durably freezes an uncertain dispatched lease as unknown so
// no future tick or manager restart can automatically replay it.
func MarkLeaseUnknown(state *State, key, id, lease, run string) (bool, error) {
	if state == nil || !extension.ValidStorageKey(key) || id == "" || len(id) > 80 || lease == "" || run == "" {
		return false, ErrInvalid
	}
	if err := state.Validate(); err != nil {
		return false, err
	}
	copy := cloneState(state)
	job := copy.Queues[key][id]
	if job == nil {
		return false, ErrNotFound
	}
	if job.State == "unknown" && job.Run == run && job.Lease == lease {
		return false, nil
	}
	if job.State != "leased" || job.Run != run || job.Lease != lease {
		return false, ErrStale
	}
	job.State = "unknown"
	if err := copy.Validate(); err != nil {
		return false, err
	}
	*state = copy
	return true, nil
}

// ReleaseUnstartedLease returns a freshly claimed lease to pending only when
// dispatch was fenced before invoking the extension process and the lease is
// still live. If the lease already expired, it freezes to unknown instead.
func ReleaseUnstartedLease(state *State, key, id, lease, run string, now time.Time) (bool, error) {
	if state == nil || !extension.ValidStorageKey(key) || id == "" || len(id) > 80 || lease == "" || run == "" {
		return false, ErrInvalid
	}
	if err := state.Validate(); err != nil {
		return false, err
	}
	copy := cloneState(state)
	job := copy.Queues[key][id]
	if job == nil {
		return false, ErrNotFound
	}
	if job.State == "leased" && job.LeaseUntil <= now.UnixMilli() {
		job.State = "unknown"
		if err := copy.Validate(); err != nil {
			return false, err
		}
		*state = copy
		return true, ErrStale
	}
	if job.State != "leased" || job.Run != run || job.Lease != lease {
		return false, ErrStale
	}
	job.State, job.Lease, job.Run, job.LeaseUntil = "pending", "", "", 0
	if job.Attempts > 0 {
		job.Attempts--
	}
	if err := copy.Validate(); err != nil {
		return false, err
	}
	*state = copy
	return true, nil
}
