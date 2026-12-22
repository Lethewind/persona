package peer

import (
	"context"
	"sort"
	"strings"
	"time"
)

// UUIDHex is a random RFC 4122 v4 id with dashes removed.
func UUIDHex() string { return strings.ReplaceAll(MsgID(), "-", "") }

// BeginCompaction records the start for id, replacing an older report of that
// session and expiring abandoned ones.
func (r *PluginRegistry) BeginCompaction(id string, c PluginCompaction, now time.Time) {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	if r.Compactions == nil {
		r.Compactions = map[string]PluginCompaction{}
	}
	for other, old := range r.Compactions {
		if now.Sub(old.Started) >= PluginCompactionTTL {
			delete(r.Compactions, other)
		}
	}
	r.Compactions[id] = c
}

// EndCompaction ends id's report when it belongs to pid; an older process
// cannot end a newer session's report.
func (r *PluginRegistry) EndCompaction(id string, pid int) {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	if c, ok := r.Compactions[id]; ok && c.Pid == pid {
		delete(r.Compactions, id)
	}
}

// Compaction returns id's report, if any. The caller checks whether its process
// still lives.
func (r *PluginRegistry) Compaction(id string) (PluginCompaction, bool) {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	c, ok := r.Compactions[id]
	return c, ok
}

// NotePersonaHook records that sessionID runs Persona's managed hooks and
// revokes its plugin permission authorization, waking a waiting poll. The
// caller cancels the ledger entries after unlocking.
func (r *PluginRegistry) NotePersonaHook(sessionID string, pid int, now time.Time) {
	if sessionID == "" {
		return
	}
	r.Mu.Lock()
	if r.PersonaHooks == nil {
		r.PersonaHooks = map[string]PluginPersonaHook{}
	}
	for sid, rec := range r.PersonaHooks {
		if now.Sub(rec.At) > PluginPersonaHookTTL {
			delete(r.PersonaHooks, sid)
		}
	}
	prev := r.PersonaHooks[sessionID]
	if pid <= 0 {
		pid = prev.Pid
	}
	r.PersonaHooks[sessionID] = PluginPersonaHook{Pid: pid, At: now}
	if s := r.Sessions[sessionID]; s != nil && s.PermAuthorized && (pid <= 0 || s.Pid == pid) {
		s.PermAuthorized = false
		if s.Poll != nil {
			select {
			case s.Poll <- PluginDelivery{Messages: []PluginMessage{}}:
			default:
			}
			s.Poll, s.Done = nil, nil
		}
	}
	r.Mu.Unlock()
}

// HasPersonaHook reports whether a fresh persona-hook record matches pid.
func (r *PluginRegistry) HasPersonaHook(sessionID string, pid int, now time.Time) bool {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	rec, ok := r.PersonaHooks[sessionID]
	if !ok || now.Sub(rec.At) > PluginPersonaHookTTL {
		return false
	}
	return rec.Pid == 0 || pid == 0 || rec.Pid == pid
}

// Polled records a poll from session id's claude pid and makes it the session's
// waiting poll. See the node's former polled for the full contract.
func (r *PluginRegistry) Polled(id string, pid int, version, engine string, caps PluginCaps, allowPerms, classicPassedOver bool, effort PluginEffort, now time.Time) (poll chan PluginDelivery, done chan struct{}, immediate *PluginSettings, permAuthChanged, metadataChanged bool) {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	if r.Sessions == nil {
		r.Sessions = map[string]*PluginSession{}
	}
	for other, o := range r.Sessions {
		if o.Poll == nil && len(o.Acks) == 0 && now.Sub(o.Seen) > PluginStale {
			delete(r.Sessions, other)
		}
	}
	for qid, q := range r.Queued {
		if now.Sub(q.At) > PluginQueuedTTL {
			delete(r.Queued, qid)
		}
	}
	s := r.Sessions[id]
	if s != nil && s.Done != nil {
		close(s.Done)
		s.Poll, s.Done = nil, nil
	}
	isNew := false
	if s == nil || s.Pid != pid {
		s = &PluginSession{Pid: pid, Acks: map[string]chan PluginAck{}}
		r.Sessions[id] = s
		isNew = true
	}
	auth := caps.Permissions && allowPerms
	permAuthChanged = s.PermAuthorized != auth
	changed := isNew || s.Caps != caps || permAuthChanged || s.ClassicPassedOver != classicPassedOver
	if effort.AtMS > 0 && effort.AtMS >= s.Effort.AtMS {
		changed = changed || s.Effort.Level != effort.Level || s.Effort.Reset != effort.Reset || now.Sub(s.EffortSeen) >= PluginStale
		s.Effort, s.EffortSeen = effort, now
	}
	s.Version, s.Engine, s.Caps, s.PermAuthorized, s.ClassicPassedOver, s.Seen = version, engine, caps, auth, classicPassedOver, now
	if caps.Settings {
		if q, ok := r.Queued[id]; ok {
			delete(r.Queued, id)
			cp := q.Settings
			return nil, nil, &cp, permAuthChanged, changed
		}
	}
	if permAuthChanged {
		return nil, nil, nil, true, changed
	}
	s.Poll, s.Done = make(chan PluginDelivery, 1), make(chan struct{})
	return s.Poll, s.Done, nil, false, changed
}

// PollEnded takes poll off session id when it is still the waiting one.
func (r *PluginRegistry) PollEnded(id string, poll chan PluginDelivery, now time.Time) bool {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	s := r.Sessions[id]
	if s == nil || s.Poll != poll {
		return false
	}
	s.Poll, s.Done = nil, nil
	s.Seen = now
	return true
}

// Session returns session id's plugin while it polls from claude pid.
func (r *PluginRegistry) Session(id string, pid int, now time.Time) *PluginSession {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	if s := r.Sessions[id]; s != nil && s.Pid == pid && (s.Poll != nil || now.Sub(s.Seen) < PluginStale) {
		return s
	}
	return nil
}

// ObservedEffort returns a snapshot and the process that supplied it.
func (r *PluginRegistry) ObservedEffort(id string, now time.Time) (PluginEffort, int) {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	s := r.Sessions[id]
	if s != nil && !s.Effort.Reset && s.Effort.AtMS > 0 && now.Sub(s.EffortSeen) < PluginStale {
		return s.Effort, s.Pid
	}
	return PluginEffort{}, 0
}

// BusyInputCapable reports whether the polling plugin supports queuing owner
// messages while a turn runs.
func (r *PluginRegistry) BusyInputCapable(id string, pid int, now time.Time) bool {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	s := r.Sessions[id]
	return s != nil && s.Pid == pid && s.Caps.BusyInput && (s.Poll != nil || now.Sub(s.Seen) < PluginStale)
}

// InterruptCapable reports whether the polling plugin supports aborting.
func (r *PluginRegistry) InterruptCapable(id string, pid int, now time.Time) bool {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	s := r.Sessions[id]
	return s != nil && s.Pid == pid && s.Caps.Interrupt && (s.Poll != nil || now.Sub(s.Seen) < PluginStale)
}

// SettingsCapable reports whether the polling plugin supports model/effort.
func (r *PluginRegistry) SettingsCapable(id string, pid int, now time.Time) bool {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	s := r.Sessions[id]
	return s != nil && s.Pid == pid && s.Caps.Settings && (s.Poll != nil || now.Sub(s.Seen) < PluginStale)
}

// PermissionsCapable reports whether the polling plugin is authorized and
// supports permission bridging.
func (r *PluginRegistry) PermissionsCapable(id string, pid int, now time.Time) bool {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	s := r.Sessions[id]
	return s != nil && s.Pid == pid && s.Caps.Permissions && s.PermAuthorized && (s.Poll != nil || now.Sub(s.Seen) < PluginStale)
}

// PermissionsAuthorized reports whether the current poll authorization permits
// bridging permissions.
func (r *PluginRegistry) PermissionsAuthorized(id string, pid int) bool {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	s := r.Sessions[id]
	return s != nil && s.Pid == pid && s.PermAuthorized
}

// ClassicPassedOver reports whether the plugin saw a tool call bypass classic
// hooks.
func (r *PluginRegistry) ClassicPassedOver(id string, pid int, now time.Time) bool {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	s := r.Sessions[id]
	return s != nil && s.Pid == pid && s.ClassicPassedOver && (s.Poll != nil || now.Sub(s.Seen) < PluginStale)
}

// QueueSettings stores desired model/effort settings for id.
func (r *PluginRegistry) QueueSettings(id, model, effort string) {
	if id == "" || (model == "" && effort == "") {
		return
	}
	r.Mu.Lock()
	defer r.Mu.Unlock()
	if r.Queued == nil {
		r.Queued = map[string]pluginQueuedSettings{}
	}
	now := time.Now()
	var prev PluginSettings
	if q, ok := r.Queued[id]; ok {
		if now.Sub(q.At) > PluginQueuedTTL {
			delete(r.Queued, id)
		} else {
			prev = q.Settings
		}
	}
	if model == "" {
		model = prev.Model
	}
	if effort == "" {
		effort = prev.Effort
	}
	upd := PluginSettings{ID: UUIDHex(), Model: model, Effort: effort}
	if s := r.Sessions[id]; s != nil && s.Caps.Settings && s.Poll != nil {
		s.Poll <- PluginDelivery{Messages: []PluginMessage{}, Settings: &upd}
		s.Poll, s.Done = nil, nil
		delete(r.Queued, id)
		return
	}
	r.Queued[id] = pluginQueuedSettings{Settings: upd, At: now}
}

// MoveQueuedSettings moves pre-queued settings oldID -> newID.
func (r *PluginRegistry) MoveQueuedSettings(oldID, newID string) {
	if oldID == "" || newID == "" || oldID == newID {
		return
	}
	r.Mu.Lock()
	defer r.Mu.Unlock()
	q, ok := r.Queued[oldID]
	if !ok {
		return
	}
	delete(r.Queued, oldID)
	now := time.Now()
	if now.Sub(q.At) > PluginQueuedTTL {
		return
	}
	if dst, hasDst := r.Queued[newID]; hasDst {
		if now.Sub(dst.At) > PluginQueuedTTL {
			delete(r.Queued, newID)
		} else {
			merged := q.Settings
			at := q.At
			if dst.At.After(q.At) {
				at = dst.At
				if dst.Settings.Model != "" {
					merged.Model = dst.Settings.Model
				}
				if dst.Settings.Effort != "" {
					merged.Effort = dst.Settings.Effort
				}
			} else {
				if merged.Model == "" {
					merged.Model = dst.Settings.Model
				}
				if merged.Effort == "" {
					merged.Effort = dst.Settings.Effort
				}
			}
			merged.ID = UUIDHex()
			q = pluginQueuedSettings{Settings: merged, At: at}
		}
	}
	if s := r.Sessions[newID]; s != nil && s.Caps.Settings && s.Poll != nil {
		upd := q.Settings
		if upd.ID == "" {
			upd.ID = UUIDHex()
		}
		s.Poll <- PluginDelivery{Messages: []PluginMessage{}, Settings: &upd}
		s.Poll, s.Done = nil, nil
		delete(r.Queued, newID)
		return
	}
	r.Queued[newID] = q
}

// Expect makes room for the plugin's word on item mid.
func (r *PluginRegistry) Expect(id, mid string) chan PluginAck {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	ch := make(chan PluginAck, 1)
	if s := r.Sessions[id]; s != nil {
		s.Acks[mid] = ch
	}
	return ch
}

// Settle forgets item mid.
func (r *PluginRegistry) Settle(id, mid string) {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	if s := r.Sessions[id]; s != nil {
		delete(s.Acks, mid)
	}
}

// Acked passes the plugin's word on item mid on.
func (r *PluginRegistry) Acked(id string, pid int, mid string, a PluginAck) bool {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	s := r.Sessions[id]
	if s == nil || s.Pid != pid {
		return false
	}
	ch, ok := s.Acks[mid]
	if !ok {
		return false
	}
	select {
	case ch <- a:
	default:
	}
	return true
}

// HandOver gives d to id's waiting poll from pid, waiting up to wait.
func (r *PluginRegistry) HandOver(ctx context.Context, id string, pid int, d PluginDelivery, wait time.Duration) bool {
	if d.Messages == nil {
		d.Messages = []PluginMessage{}
	}
	deadline := time.Now().Add(wait)
	for {
		r.Mu.Lock()
		s := r.Sessions[id]
		if s != nil && s.Pid == pid && s.Poll != nil {
			s.Poll <- d
			s.Poll, s.Done = nil, nil
			r.Mu.Unlock()
			return true
		}
		r.Mu.Unlock()
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// Status lists the sessions whose plugin polled, those whose claude still runs
// (live maps session id -> pid).
func (r *PluginRegistry) Status(live map[string]int) []PluginStatus {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	out := []PluginStatus{}
	for id, s := range r.Sessions {
		if live[id] != s.Pid {
			if s.Done != nil {
				close(s.Done)
				s.Poll, s.Done = nil, nil
			}
			delete(r.Sessions, id)
			continue
		}
		out = append(out, PluginStatus{SessionID: id, PID: s.Pid, PluginVersion: s.Version, EngineVersion: s.Engine,
			Polling: s.Poll != nil, SeenAt: s.Seen.UTC()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SessionID < out[j].SessionID })
	return out
}

// SetEffortSeenForTest rewrites a session's effort timestamp under the lock;
// the node white-box tests age an observation past the stale window.
func (r *PluginRegistry) SetEffortSeenForTest(id string, at time.Time) {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	if s := r.Sessions[id]; s != nil {
		s.EffortSeen = at
	}
}

// SetSeenForTest rewrites a session's last-seen time under the lock.
func (r *PluginRegistry) SetSeenForTest(id string, at time.Time) {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	if s := r.Sessions[id]; s != nil {
		s.Seen = at
	}
}

// ClearPollForTest clears a session's waiting poll under the lock.
func (r *PluginRegistry) ClearPollForTest(id string) {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	if s := r.Sessions[id]; s != nil {
		s.Poll = nil
	}
}

// SeedSessionForTest installs a session row for white-box tests.
func (r *PluginRegistry) SeedSessionForTest(id string, pid int) *PluginSession {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	if r.Sessions == nil {
		r.Sessions = map[string]*PluginSession{}
	}
	s := &PluginSession{Pid: pid, Acks: map[string]chan PluginAck{}}
	r.Sessions[id] = s
	return s
}

// QueuedSettingsForTest returns the queued settings under the lock.
func (r *PluginRegistry) QueuedSettingsForTest(id string) (PluginSettings, bool) {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	q, ok := r.Queued[id]
	return q.Settings, ok
}

// HasQueuedForTest reports whether id has queued settings.
func (r *PluginRegistry) HasQueuedForTest(id string) bool {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	_, ok := r.Queued[id]
	return ok
}

// LockForTest locks the registry mutex for direct white-box field access.
func (r *PluginRegistry) LockForTest() { r.Mu.Lock() }

// UnlockForTest unlocks the registry mutex.
func (r *PluginRegistry) UnlockForTest() { r.Mu.Unlock() }

// SessionsForTest exposes the session map for white-box tests.
func (r *PluginRegistry) SessionsForTest() map[string]*PluginSession { return r.Sessions }
