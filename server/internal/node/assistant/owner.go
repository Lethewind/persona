package assistant

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
)

// SpareMaxAge is how long a process kept warm may be adopted, and is kept: what it loaded at its start (CLAUDE.md,
// memory, tools) may have changed since. A new one is warmed once it is half as old.
const SpareMaxAge = 10 * time.Minute

// Owner has the assistant processes of one connection: the conversations' index, the provisional keys a process has
// before its thread is named, the warm spare, and what it knows of their models (Holds). The zero Owner has none.
//
// Whoever changes the tables holds the Node's mutex too, so a caller that has it sees them stand still between a check
// and what it does next. Reading does without that mutex. mu covers one look or one change, with what a process says of
// itself (Process.mu) when the answer puts it beside a name from the tables. Atomic removals hold it across
// Process.mu, CodexConn.mu and the idle-commit callback; that callback does no I/O or wait. No other call or wait
// is made under it.
type Owner struct {
	mu        sync.Mutex
	bySession map[string]*Process
	byKey     map[string]*Process
	spare     *Process
	holds     Holds
}

// Register has p found by conversation id and by its provisional key; "" leaves that name out.
func (o *Owner) Register(id, key string, p *Process) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.registerLocked(id, key, p)
}

func (o *Owner) registerLocked(id, key string, p *Process) {
	if id != "" {
		if o.bySession == nil {
			o.bySession = map[string]*Process{}
		}
		if old := o.bySession[id]; old != nil && old != p {
			old.retireQueue()
		}
		o.bySession[id] = p
	}
	if key != "" {
		if o.byKey == nil {
			o.byKey = map[string]*Process{}
		}
		o.byKey[key] = p
	}
}

// Install has p found by its conversation and its app-server's provisional key. It does not when p was asked to end or its
// Wait returned, since its exit may have looked for it here already; a name p has here goes then too. p is looked at and
// registered under both locks, so its conversation is not named in between, and an exit that comes later finds it.
func (o *Owner) Install(p *Process) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.Stopped() || !p.Attributable() {
		o.leaveAllLocked(p.ID(), p)
		return false
	}
	key := ""
	if p.cx != nil {
		key = p.cx.key
	}
	o.registerLocked(p.ID(), key, p)
	return true
}

// Forget removes only the exiting generation, and says whether it had the conversation. The two names can be reassigned
// independently when a new process resumes the same session.
func (o *Owner) Forget(id, key string, p *Process) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if key != "" && o.byKey[key] == p {
		delete(o.byKey, key)
	}
	return o.leaveLocked(id, p)
}

// ForgetProc removes p by identity from the session index and from every provisional key bound to exactly p, so a discard
// that holds the process but not its key cannot leave a stale entry. A same-id replacement survives. It reports whether
// the session index held p.
func (o *Owner) ForgetProc(id string, p *Process) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.leaveAllLocked(id, p)
}

func (o *Owner) leaveAllLocked(id string, p *Process) bool {
	maps.DeleteFunc(o.byKey, func(_ string, current *Process) bool { return current == p })
	return o.leaveLocked(id, p)
}

func (o *Owner) leaveLocked(id string, p *Process) bool {
	if current, ok := o.bySession[id]; !ok || current != p {
		return false
	}
	p.retireQueue()
	delete(o.bySession, id)
	return true
}

// Drain hands every conversation's process over and drops all provisional keys. The spare stays.
func (o *Owner) Drain() map[string]*Process {
	o.mu.Lock()
	defer o.mu.Unlock()
	active := o.bySession
	for _, p := range active {
		p.retireQueue()
	}
	o.bySession, o.byKey = nil, nil
	return active
}

// Take removes id's current process from the session index and from the provisional key it was registered under,
// retires its runner and returns it. The caller holds the Node's mutex, so a check-then-remove sees the same tables.
func (o *Owner) Take(id string) *Process {
	p := o.Session(id)
	if p == nil {
		return nil
	}
	p.RetireRunner()
	key := ""
	if cx := p.Codex(); cx != nil {
		key = cx.StartedWith().Key
	}
	o.Forget(id, key, p)
	return p
}

// ReleaseIdle re-checks that p still has conversation id and asks p whether it may be let go now. A different process
// under the id answers the zero release, whose LetGo is false. The Node's mutex is held by the caller.
func (o *Owner) ReleaseIdle(id string, p *Process, now time.Time, subagent, held, skipped bool) IdleRelease {
	if o.Session(id) != p {
		return IdleRelease{}
	}
	return p.ReleaseIdle(now, subagent, held, skipped)
}

// TakeStaleSpare takes the warm spare when it has outlived SpareMaxAge; nil when there is none or it is still fresh.
func (o *Owner) TakeStaleSpare(now time.Time) *Process {
	o.mu.Lock()
	s := o.spare
	o.mu.Unlock()
	if s == nil || now.Sub(s.StartedWith().Born) <= SpareMaxAge {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.spare != s {
		return nil
	}
	o.spare = nil
	return s
}

// Session is conversation id's own process, nil for none.
func (o *Owner) Session(id string) *Process {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.bySession[id]
}

// Provisional is the process under a provisional key, nil for none.
func (o *Owner) Provisional(key string) *Process {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.byKey[key]
}

// Has: conversation id has a process here, running or not.
func (o *Owner) Has(id string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, ok := o.bySession[id]
	return ok
}

func (o *Owner) Count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.bySession)
}

// Active is the conversations' processes at this moment, by conversation: the caller's own map.
func (o *Owner) Active() map[string]*Process {
	o.mu.Lock()
	defer o.mu.Unlock()
	return maps.Clone(o.bySession)
}

// Keys is the processes under a provisional key at this moment, by key: the caller's own map.
func (o *Owner) Keys() map[string]*Process {
	o.mu.Lock()
	defer o.mu.Unlock()
	return maps.Clone(o.byKey)
}

// Spare is the process kept warm for the next conversation, nil for none.
func (o *Owner) Spare() *Process {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.spare
}

// KeepSpare keeps p warm for the next conversation. It does not when another one is kept already, or when p exited
// meanwhile: its exit has looked for it here before it came.
func (o *Owner) KeepSpare(p *Process) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.spare != nil || !p.Attributable() {
		return false
	}
	o.spare = p
	return true
}

// TakeSpare takes the warm process out.
func (o *Owner) TakeSpare() *Process {
	o.mu.Lock()
	defer o.mu.Unlock()
	p := o.spare
	o.spare = nil
	return p
}

// AdoptSpare gives the warm process its conversation. Whoever looks finds it before and after, and never in between.
func (o *Owner) AdoptSpare() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.spare == nil {
		return
	}
	id, _ := ExitSnapshot(o.spare)
	o.registerLocked(id, "", o.spare)
	o.spare = nil
}

func identityOf(p *Process, key string) (agentexec.ProcessIdentity, bool) {
	if p == nil {
		return agentexec.ProcessIdentity{}, false
	}
	idn := p.Identity()
	idn.Key = key
	return idn, true
}

// Current is conversation id's own process: provisional keys and the warm spare do not count.
func (o *Owner) Current(id string) (Ref, bool) {
	p := o.Session(id)
	return Ref{p}, p != nil
}

// Local finds the process for a conversation, a provisional key, or the id of the warm spare, in that order.
func (o *Owner) Local(key string) (agentexec.ProcessIdentity, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if p := o.bySession[key]; p != nil {
		return identityOf(p, "")
	}
	if p := o.byKey[key]; p != nil {
		return identityOf(p, key)
	}
	if idn, ok := identityOf(o.spare, ""); ok && string(idn.ID) == key {
		return idn, true
	}
	return agentexec.ProcessIdentity{}, false
}

// Status is how conversation id's process stands.
func (o *Owner) Status(id string) agentexec.ProcessStatus {
	p := o.Session(id)
	if p == nil {
		return agentexec.ProcessStatus{}
	}
	st := agentexec.ProcessStatus{Registered: true, Alive: p.Alive(), Ready: p.HasStarted(), Agent: p.start.Agent}
	if st.Alive {
		st.Busy = p.Turning()
		st.Mode, st.ModeNote = p.ExecutionMode()
	}
	return st
}

// Read is the identity of the process ref names, even after it left the index.
func (o *Owner) Read(ref Ref) (agentexec.ProcessIdentity, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	key := ""
	for k, p := range o.byKey {
		if p == ref.p {
			key = k
			break
		}
	}
	return identityOf(ref.p, key)
}

// ProvisionalIdentity is one keyed process read in the same table snapshot as its identity.
type ProvisionalIdentity struct {
	identity agentexec.ProcessIdentity
	ref      Ref
}

// Identity is the process identity read in that snapshot.
func (p ProvisionalIdentity) Identity() agentexec.ProcessIdentity { return p.identity }

// Ref names the process generation from that snapshot.
func (p ProvisionalIdentity) Ref() Ref { return p.ref }

// ProvisionalIdentities are the processes under a provisional key, each with its generation ref from the same lock.
func (o *Owner) ProvisionalIdentities() []ProvisionalIdentity {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := []ProvisionalIdentity{}
	for key, p := range o.byKey {
		if idn, ok := identityOf(p, key); ok {
			out = append(out, ProvisionalIdentity{identity: idn, ref: Ref{p}})
		}
	}
	return out
}

// PIDRoots are the process ids that name one of the tables' processes now, by conversation, provisional key and as the
// warm spare.
func (o *Owner) PIDRoots() []agentexec.PIDRoot {
	o.mu.Lock()
	defer o.mu.Unlock()
	roots := []agentexec.PIDRoot{}
	add := func(session, key string, p *Process) {
		if p == nil || p.PID() == 0 || !p.Attributable() {
			return
		}
		idn := p.Identity() // the id of a new Codex conversation is still to be named
		root := agentexec.PIDRoot{PID: idn.PID, Session: session, ID: idn.ID, Key: key, Start: idn.PIDStart, Cwd: idn.Cwd}
		if p.cx != nil {
			root.CXKey, root.Visitor = p.cx.key, p.cx.visitorID
		}
		roots = append(roots, root)
	}
	for id, p := range o.bySession {
		add(id, "", p)
	}
	for key, p := range o.byKey {
		add("", key, p)
	}
	add("", "", o.spare)
	return roots
}

// all is the three tables at one moment.
func (o *Owner) all() (active, keys map[string]*Process, spare *Process) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return maps.Clone(o.bySession), maps.Clone(o.byKey), o.spare
}

// UpdateSet are the processes an update would end: the tables', and every live one of another connection. One that is
// only being cleaned up after its exit does not count. The digest tells one membership from another across a read.
func (o *Owner) UpdateSet() ([]Ref, string) {
	active, provisional, spare := o.all()
	set := map[*Process]bool{spare: true}
	for _, p := range active {
		set[p] = true
	}
	for _, p := range provisional {
		set[p] = true
	}
	EachLive(func(p *Process) bool {
		set[p] = set[p] || p.Alive()
		return true
	})
	out, keys := []Ref{}, []string{}
	for p, counts := range set {
		if p == nil || !counts {
			continue
		}
		out = append(out, Ref{p})
		keys = append(keys, fmt.Sprintf("%p:%d:%t:%p", p, p.PID(), p.Alive(), p.Connection()))
	}
	slices.Sort(keys)
	slices.SortFunc(out, func(a, b Ref) int { return strings.Compare(fmt.Sprintf("%p", a.p), fmt.Sprintf("%p", b.p)) })
	return out, doctor.UpdateDigest(keys)
}
