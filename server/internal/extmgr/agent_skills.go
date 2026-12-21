package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

// Skills for Agents on every computer (skills[].agents, docs/extensions/extensions.md "Skills for Agents on every
// computer", #16265): an extension's skill marked agents goes to every computer whose node knows agent.skills.apply
// (nodeproto.AgentSkills), and the node puts it in the plugin the Agents Persona starts load, beside the built-in
// skills. Each computer gets the whole set: first every skill's digest, then the files of each skill it said it lacks,
// one skill per call, so megabytes cross once per version and platform and no call carries more than one skill's files.
// The set is sent when a computer connects, when the extensions are loaded, and after any change to them (an install,
// an upgrade, a switch, a rollback, `extension dev`) or to the markets; a computer whose set did not change since the
// last one it took is not called.
//
// Only extensions admitted by agentSkillsAllowed may give the Agents a skill. Other extensions' skills marked agents
// go to the assistant's computer as before. Every skill's digest is its ProgramSkillDigest over the files as that
// computer's platform gets them (with only its own builds of the skill's programs), and the node keeps nothing that
// does not hash to it.

// agentSkillsWait is how long one computer's round may take: a skill of 8 MB over a slow link.
const agentSkillsWait = 10 * time.Minute

// agentSkill is one skill for the Agents as a computer of one platform gets it: what agent.skills.apply lists, and how to
// read its files (they are read only when the computer needs them, and refused when they changed since).
type agentSkill struct {
	wire  nodeproto.AgentSkill
	files func() map[string][]byte
}

// agentSkillsState is what the manager keeps of each computer's set: the set it took last (agentSkillsKey), and a lock
// so one computer's rounds never cross. In memory only: after a restart every computer is sent its set when it
// connects.
type agentSkillsState struct {
	mu      sync.Mutex
	locks   map[string]*sync.Mutex
	applied map[string]string
	// held: the extensions could not all be read at start (attachExtensions). Their skills would be missing from the
	// set, and every computer would drop them; nothing is sent until the manager starts again.
	held bool
	// retries are the rounds waiting to be tried again (retry), one per computer; none once stopped.
	retries map[string]*time.Timer
	stopped bool
	// unfinished counts each computer's rounds in a row that did not finish: each waits twice as long as the one
	// before, up to agentSkillsRetryMost.
	unfinished map[string]int
	// refused counts, per computer and skill at one digest, the rounds in a row whose call with its files failed;
	// at agentSkillsRefusals the skill is left out of that computer's set like one it would not take.
	refused map[string]int
	// retryFirst is the first wait before a retry (agentSkillsRetry when zero), and retried is told after each retry
	// ran: both for tests.
	retryFirst time.Duration
	retried    func(machine string)
}

// agentSkillsRetryMost is the longest a round waits to be tried again.
const agentSkillsRetryMost = 30 * time.Minute

// agentSkillsRefusals is how many rounds in a row a computer may refuse a skill's files before it is left out.
const agentSkillsRefusals = 3

// backoff is how long machine's next retry waits: agentSkillsRetry, doubled for each round in a row that did not
// finish, up to agentSkillsRetryMost. It counts this round as one more.
func (st *agentSkillsState) backoff(machine string) time.Duration {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.unfinished == nil {
		st.unfinished = map[string]int{}
	}
	d := agentSkillsRetry
	if st.retryFirst > 0 {
		d = st.retryFirst
	}
	for i := 0; i < st.unfinished[machine] && d < agentSkillsRetryMost; i++ {
		d *= 2
	}
	st.unfinished[machine]++
	return min(d, agentSkillsRetryMost)
}

// refusedAgain counts one more round in which machine refused the files of skill at digest, and says whether it has
// refused them agentSkillsRefusals rounds in a row.
func (st *agentSkillsState) refusedAgain(machine, skill, digest string) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.refused == nil {
		st.refused = map[string]int{}
	}
	key := machine + "\x00" + skill + "\x00" + digest
	st.refused[key]++
	return st.refused[key] >= agentSkillsRefusals
}

// finished forgets machine's unfinished rounds and refusals: its round finished.
func (st *agentSkillsState) finished(machine string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	delete(st.unfinished, machine)
	for key := range st.refused {
		if strings.HasPrefix(key, machine+"\x00") {
			delete(st.refused, key)
		}
	}
}

// stop cancels the rounds waiting to be tried again, and any later retry.
func (st *agentSkillsState) stop() {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.stopped = true
	for _, t := range st.retries {
		t.Stop()
	}
	st.retries = nil
}

// retry runs f once after d for machine, unless a retry of it is waiting already.
func (st *agentSkillsState) retry(machine string, d time.Duration, f func()) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.stopped || st.retries[machine] != nil {
		return
	}
	if st.retries == nil {
		st.retries = map[string]*time.Timer{}
	}
	st.retries[machine] = time.AfterFunc(d, func() {
		st.mu.Lock()
		delete(st.retries, machine)
		st.mu.Unlock()
		f()
		st.mu.Lock()
		told := st.retried
		st.mu.Unlock()
		if told != nil {
			told(machine)
		}
	})
}

func (st *agentSkillsState) lock(machine string) *sync.Mutex {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.locks == nil {
		st.locks = map[string]*sync.Mutex{}
	}
	if st.locks[machine] == nil {
		st.locks[machine] = &sync.Mutex{}
	}
	return st.locks[machine]
}

func (st *agentSkillsState) took(machine string) string {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.applied[machine]
}

// remember records key as the set machine took; "" forgets it (the next round calls the computer whatever the set).
func (st *agentSkillsState) remember(machine, key string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if key == "" {
		delete(st.applied, machine)
		return
	}
	if st.applied == nil {
		st.applied = map[string]string{}
	}
	st.applied[machine] = key
}

func (st *agentSkillsState) isHeld() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.held
}

func (st *agentSkillsState) hold() {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.held = true
}

// agentSkillsCapable: the computer's node said it answers agent.skills.apply. A node from before says nothing and is
// never called; its Agents keep the built-in skills.
func (m *Machine) agentSkillsCapable() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.info.Protocol > 0 && slices.Contains(m.info.Capabilities, nodeproto.AgentSkills)
}

// agentSkillsAllowed: p may give the Agents its skills if it is a package from the official market, a standard
// built-in, or a package under `personad extension dev`. Standard built-ins ship in the binary and are trusted like
// official-market packages (extension_sandbox.go). specOf is the markets' spec by id (marketSpec).
func agentSkillsAllowed(p *extension.Extension, specOf func(id string) (string, bool)) bool {
	rec := p.Record
	return rec.Source == extension.SourceDev ||
		rec.Source == extension.SourceBuiltin && rec.UsesPublicRuntime() ||
		officialPackage(rec, specOf)
}

// agentSkills are the skills the Agents on a computer of platform get ("" when the computer has not said: then no
// skill with programs), in the registry's order: those marked agents of every plugin switched on and allowed
// (agentSkillsAllowed), not switched off, from its package. A name another extension's skill took is left out, as an
// extension's skills over 8 MB in all are (extensionSkillMost, counted with this platform's builds only); each such
// case is logged once while it lasts.
func (ps *extensions) agentSkills(platform string, specOf func(id string) (string, bool)) []agentSkill {
	var out []agentSkill
	if ps == nil || ps.reg == nil {
		return out
	}
	spec := map[string]struct {
		v  string
		ok bool
	}{}
	cachedSpec := func(id string) (string, bool) { // the markets are read once per round
		if s, ok := spec[id]; ok {
			return s.v, s.ok
		}
		v, ok := specOf(id)
		spec[id] = struct {
			v  string
			ok bool
		}{v, ok}
		return v, ok
	}
	taken := map[string]string{}
	for _, p := range ps.reg.List() {
		if !p.Record.Enabled || p.Problem != "" || p.Dir == "" || len(p.Manifest.AgentSkills()) == 0 {
			continue
		}
		if !agentSkillsAllowed(p, cachedSpec) {
			ps.dataLog("agents/"+p.Record.ID, fmt.Sprintf("plugin %s: skills for Agents not sent: only a package from the official market, a standard built-in, or a package under extension dev gives Agents skills", p.Record.ID))
			continue
		}
		ps.dataLogged.Delete("agents/" + p.Record.ID)
		total := 0
		for _, s := range p.Manifest.AgentSkills() {
			name := filepath.Base(filepath.Join(p.Dir, filepath.FromSlash(s.Dir)))
			key := "agents/" + p.Record.ID + "/" + s.Dir + "/" + platform
			if !assistantskills.ValidPluginSkillName(name) {
				ps.dataLog(key, fmt.Sprintf("plugin %s: skill %s: not sent to Agents, %q cannot name a skill on a computer", p.Record.ID, s.Dir, name))
				continue
			}
			if by, ok := taken[assistantskills.PluginSkillKey(name)]; ok {
				ps.dataLog(key, fmt.Sprintf("plugin %s: skill %s: not sent to Agents, %s has one with that name", p.Record.ID, name, by))
				continue
			}
			reserved, granted := skillGranted(p, s, name, cachedSpec)
			if reserved && !granted {
				ps.reservedSkillLog(p.Record.ID, name, "Agents")
				continue
			} else if granted {
				ps.reservedSkillSent(p.Record.ID, name, "Agents")
			}
			b, ok, err := ps.programSkill(p, s, platform)
			switch {
			case !ok:
				ps.dataLog(key, fmt.Sprintf("plugin %s: skill %s: not sent to Agents, no build of its programs for %q", p.Record.ID, s.Dir, platform))
				continue
			case err != nil || total+b.size > extensionSkillMost:
				ps.dataLog(key, fmt.Sprintf("plugin %s: skill %s: not sent to Agents (%v, %d bytes for %s)", p.Record.ID, s.Dir, err, total+b.size, platform))
				continue
			}
			ps.dataLogged.Delete(key)
			total += b.size
			taken[assistantskills.PluginSkillKey(name)] = p.Record.ID
			out = append(out, agentSkill{
				wire: nodeproto.AgentSkill{Name: name, Extension: p.Record.ID, Digest: b.digest, Programs: slices.Sorted(maps.Keys(s.Programs)),
					Granted: granted},
				files: ps.programFilesLoader(p, s, platform, b.digest),
			})
		}
	}
	return out
}

// agentSkillsKey is what a computer's set is told apart by: each skill's name, extension, digest and programs.
func agentSkillsKey(skills []agentSkill) string {
	list := make([]nodeproto.AgentSkill, 0, len(skills))
	for _, s := range skills {
		list = append(list, s.wire)
	}
	b, _ := json.Marshal(list)
	return string(b)
}

// agentSkillsList is the set as agent.skills.apply lists it, with the files of the skill named with (none for "").
func agentSkillsList(skills []agentSkill, with string, files map[string][]byte) []nodeproto.AgentSkill {
	list := make([]nodeproto.AgentSkill, 0, len(skills))
	for _, s := range skills {
		w := s.wire
		if w.Name == with {
			w.Files = files
		}
		list = append(list, w)
	}
	return list
}

// goneAgentSkillsError: err says the computer is not there to take a round, and needs no retry: it went away (it is
// sent its set when it connects again), it is a node from before the method, or it is restarting (it connects again).
func goneAgentSkillsError(err error) bool {
	return errors.Is(err, errOffline) || strings.Contains(err.Error(), "unknown method "+nodeproto.MethodAgentSkillsApply) ||
		strings.Contains(err.Error(), nodeproto.CodeRestarting)
}

// agentSkillsRetry is how long after a round that could not tell what to send it is tried again.
const agentSkillsRetry = time.Minute

// pendingMachines are the computers waiting for the owner to confirm them; false while the hub has not said
// (devices.PendingMachineIDs). Devices that cannot say (tests) have none.
func (h *Manager) pendingMachines(ctx context.Context) ([]string, bool) {
	d, ok := h.opts.Devices.(interface {
		PendingMachineIDs(context.Context) ([]string, error)
	})
	if !ok {
		return nil, true
	}
	pending, err := d.PendingMachineIDs(ctx)
	return pending, err == nil
}

// syncAgentSkills hands computer m the skills its Agents get, when its node knows how (agentSkillsCapable): every
// skill's digest first, then the files of each it lacks, one skill per call. connected: m just connected, so it is
// called whatever it took before. It records the set once m has every skill of it, so a later round with the same set
// does not call it.
//
// Nothing goes to a computer waiting for the owner to confirm it (docs/assistant/onboarding.md 4.2): it gets its set
// when it is confirmed (Hello, and the retry below, whichever hears of it first). Nor while the markets cannot be
// read: an official package would count as any other and every computer would drop its skills.
//
// The computer changes what its Agents load only when a call leaves it lacking nothing (assistantskills.ApplyAgentSkills
// keeps the files of a round waiting until then). So a round that cannot finish (a call that failed, files that could
// not be read, no answer in time) leaves the computer on the set it had, with what it took waiting, and is tried again
// after agentSkillsRetry, twice as long after each round in a row that did not finish (up to agentSkillsRetryMost);
// so is one that could not tell what to send. A skill whose files the computer refused agentSkillsRefusals rounds in
// a row is left out, so it does not hold back the rest of the set. A skill whose files the computer would not take
// (CheckPluginSkillFiles), or did not keep, is left out of the set and logged: the last call lists the set without it,
// and the computer writes the version.
func (h *Manager) syncAgentSkills(ctx context.Context, m *Machine, connected bool) {
	ps := h.extensions
	if ps == nil || ps.reg == nil || ps.agentSkillsState.isHeld() || !m.isOnline() || !m.agentSkillsCapable() {
		return
	}
	id := m.cfg.ID
	l := ps.agentSkillsState.lock(id)
	l.Lock()
	defer l.Unlock()
	if connected {
		ps.agentSkillsState.remember(id, "") // whichever round runs next, a retry folded with this one too, calls it
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentSkillsWait)
	defer cancel()
	later := func() {
		ps.agentSkillsState.retry(id, ps.agentSkillsState.backoff(id), func() {
			if m := h.machineByID(id); m != nil { // the computer as it is then: gone, it is not called
				h.syncAgentSkills(context.WithoutCancel(ctx), m, false)
			}
		})
	}
	if pending, known := h.pendingMachines(ctx); !known {
		later()
		return
	} else if slices.Contains(pending, id) {
		later() // the Hello that lists it once confirmed may come before the devices hear of it
		return
	}
	if h.marketsState() != nil && h.marketStore() != nil {
		if err := h.marketsLoad(ctx); err != nil {
			ps.dataLog("agents/markets", fmt.Sprintf("skills for Agents not sent: the markets cannot be read (%v)", err))
			later()
			return
		}
		ps.dataLogged.Delete("agents/markets")
	}
	skills := ps.agentSkills(h.skillPlatform(id), h.marketSpec)
	key := agentSkillsKey(skills)
	if ps.agentSkillsState.took(id) == key {
		return
	}
	ps.agentSkillsState.remember(id, "")
	logKey := "agents/" + id + "/call"
	apply := func(list []nodeproto.AgentSkill) ([]string, error) {
		var out nodeproto.AgentSkillsApplied
		err := m.call(ctx, nodeproto.MethodAgentSkillsApply, nodeproto.AgentSkillsApply{Skills: list}, &out)
		if err != nil && !goneAgentSkillsError(err) && !errors.Is(err, context.DeadlineExceeded) {
			ps.dataLog(logKey, fmt.Sprintf("[%s] skills for Agents: %v", id, err)) // once until a round finishes: retried
		}
		return out.Need, err
	}
	// stop ends the round on err: tried again unless the computer is not there to take it.
	stop := func(err error) {
		if err == nil || !goneAgentSkillsError(err) {
			later()
		}
	}
	left := map[string]bool{} // left out of the set: files the computer would not take, or did not keep
	kept := func() []agentSkill {
		return slices.DeleteFunc(slices.Clone(skills), func(s agentSkill) bool { return left[s.wire.Name] })
	}
	need, err := apply(agentSkillsList(skills, "", nil))
	if err != nil {
		stop(err)
		return
	}
	listed := skills // what the last call the computer took listed
	complete := true
	for _, name := range need {
		i := slices.IndexFunc(skills, func(s agentSkill) bool { return s.wire.Name == name })
		if i < 0 {
			continue // not one of the set: the node answered for another
		}
		s := skills[i]
		files := s.files()
		if files == nil { // could not be read, or changed since it was listed (logged): read again next round
			complete = false
			continue
		}
		if err := assistantskills.CheckPluginSkillFiles(name, files); err != nil {
			ps.dataLog("agents/"+s.wire.Extension+"/"+name+"/files", fmt.Sprintf("plugin %s: skill %s: not sent to Agents, a computer would not take its files (%v)", s.wire.Extension, name, err))
			left[name] = true
			continue
		}
		still, err := apply(agentSkillsList(kept(), name, files))
		if err != nil {
			if goneAgentSkillsError(err) {
				return
			}
			if ps.agentSkillsState.refusedAgain(id, name, s.wire.Digest) {
				// Refused round after round: left out like files the computer would not take, so it does not hold
				// back the rest of the set; the next change of the skill, or of the set, tries it again.
				h.logf("[%s] skills for Agents: %s left out after %d rounds refused", id, name, agentSkillsRefusals)
				left[name] = true
				continue
			}
			complete = false // what the computer took waits there; the others go all the same
			continue
		}
		need, listed = still, kept()
		if slices.Contains(still, name) {
			h.logf("[%s] skills for Agents: %s was not kept", id, name)
			left[name] = true
		}
	}
	if !complete {
		stop(nil) // the computer keeps the set it had, its Agents' plugin unchanged, until the retry finishes
		return
	}
	if len(need) > 0 || slices.ContainsFunc(listed, func(s agentSkill) bool { return left[s.wire.Name] }) {
		// The set without what was left out, digests only: the computer lacks none of it now, and writes the version.
		final, err := apply(agentSkillsList(kept(), "", nil))
		if err != nil || len(final) > 0 {
			stop(err)
			return
		}
	}
	ps.agentSkillsState.remember(id, key)
	ps.agentSkillsState.finished(id)
	ps.dataLogged.Delete(logKey)
	h.invalidateCapabilityManifest(id)
}

func (h *Manager) invalidateCapabilityManifest(machineID string) {
	if h == nil || machineID == "" {
		return
	}
	if inv, ok := h.opts.Devices.(interface{ InvalidateCapabilityManifest(string) }); ok && inv != nil {
		inv.InvalidateCapabilityManifest(machineID)
	}
}

// ResyncAgentSkills clears remembered per-node skill digests, invalidates cached fleet capability
// manifests, and pushes the current agent skill set to every online computer.
func (h *Manager) ResyncAgentSkills(ctx context.Context) {
	if h == nil {
		return
	}
	ps := h.extensions
	for _, m := range h.machinesNow() {
		if ps != nil {
			ps.agentSkillsState.remember(m.cfg.ID, "")
		}
		h.invalidateCapabilityManifest(m.cfg.ID)
	}
	h.syncAgentSkillsEverywhere(ctx)
}

// syncAgentSkillsEverywhere hands every computer online its set (syncAgentSkills); those away get it when they connect.
func (h *Manager) syncAgentSkillsEverywhere(ctx context.Context) {
	h.notifyAssistantTools(ctx) // the extensions' assistant tools change with the same events (assistant_tools.go)
	for _, m := range h.machinesNow() {
		if m.isOnline() {
			go h.syncAgentSkills(ctx, m, false)
		}
	}
}
