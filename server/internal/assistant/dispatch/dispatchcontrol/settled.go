package dispatchcontrol

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// SettledAgent is the dispatch-relevant projection of one linked Agent. Its
// fields are private: the root adapter builds it through NewSettledAgent and
// this package reads the facts while deciding ownership.
type SettledAgent struct {
	machine  string
	session  string
	active   bool
	linkedAt time.Time
}

// NewSettledAgent builds one linked-Agent projection from scalar facts.
func NewSettledAgent(machine, session string, active bool, linkedAt time.Time) SettledAgent {
	return SettledAgent{machine: machine, session: session, active: active, linkedAt: linkedAt}
}

// SettledTodo is the dispatch-relevant projection of an open to-do and its
// supervision ledger. The root maps its private types into this DTO;
// dispatchcontrol never imports the root package.
type SettledTodo struct {
	id               string
	project          string
	done             bool
	hasSupervision   bool
	superState       string
	waiting          bool // Supervision.Waits != nil
	waitStatePresent bool // Todo.WaitState != nil
	phase            string
	round            int
	lastReviewAt     time.Time
	doneWhen         []string
	agents           []SettledAgent
}

// NewSettledTodo builds the identity/phase part of the projection. The root
// adapter layers supervision and agent facts on with the With builders.
func NewSettledTodo(id, project string, done bool, phase string) SettledTodo {
	return SettledTodo{id: id, project: project, done: done, phase: phase}
}

// WithWaitState records whether the root to-do carries a WaitState.
func (t SettledTodo) WithWaitState(present bool) SettledTodo {
	t.waitStatePresent = present
	return t
}

// WithSupervision layers the supervision ledger facts. A non-nil ledger is
// implied by this call.
func (t SettledTodo) WithSupervision(state string, waiting bool, round int, lastReviewAt time.Time, doneWhen []string) SettledTodo {
	t.hasSupervision = true
	t.superState = state
	t.waiting = waiting
	t.round = round
	t.lastReviewAt = lastReviewAt
	t.doneWhen = doneWhen
	return t
}

// WithAgents attaches the linked-agent projections.
func (t SettledTodo) WithAgents(agents []SettledAgent) SettledTodo {
	t.agents = agents
	return t
}

// Agents exposes the linked-agent projections for host ownership checks.
func (t SettledTodo) Agents() []SettledAgent { return t.agents }

// OwnsAgents is the single-Agent handoff ownership predicate over an indexed
// agent list. A finished to-do owns nothing; exactly one active Agent must
// match the machine/session. The host supplies each agent's scalar fields.
func OwnsAgents(done bool, n int, agent func(i int) (machine, session string, active bool), machine, session string) bool {
	if done {
		return false
	}
	found := false
	for i := 0; i < n; i++ {
		m, s, active := agent(i)
		if !active {
			continue
		}
		if found || m != machine || s != session {
			return false
		}
		found = true
	}
	return found
}

// OwnsAgent mirrors the root single-Agent handoff ownership predicate.
func OwnsAgent(done bool, agents []SettledAgent, machine, session string) bool {
	return OwnsAgents(done, len(agents), func(i int) (string, string, bool) {
		a := agents[i]
		return a.machine, a.session, a.active
	}, machine, session)
}

// OwnsAgent mirrors the root single-Agent handoff ownership predicate.
func (t SettledTodo) OwnsAgent(machine, session string) bool {
	return OwnsAgent(t.done, t.agents, machine, session)
}

// Eligible reports whether the to-do is a dispatch shadow candidate.
func (t SettledTodo) Eligible(machine, session string) bool {
	return t.hasSupervision && t.superState == "" && !t.waiting && !t.waitStatePresent &&
		t.phase != string(assistantwire.TaskPhaseWaiting) && t.OwnsAgent(machine, session)
}

// Criteria returns the Executor criteria for the owning Agent.
func (t SettledTodo) Criteria(machine, session string) ([]string, bool) {
	if !t.OwnsAgent(machine, session) {
		return nil, false
	}
	if !t.hasSupervision {
		return nil, true
	}
	return t.doneWhen, true
}

// ActiveSince returns the later of the matching active Agent's link time and
// the last review time.
func (t SettledTodo) ActiveSince(machine, session string) (time.Time, bool) {
	for _, a := range t.agents {
		if a.machine == machine && a.session == session && a.active {
			since := a.linkedAt
			if t.lastReviewAt.After(since) {
				since = t.lastReviewAt
			}
			return since, true
		}
	}
	return time.Time{}, false
}

// SettledPage is the node session-items page the host fetched.
type SettledPage = assistantwire.SessionItems

// SettledRead is the root-owned to-do lookup; the DTO maps the private ledger.
type SettledRead func(machine, session string) (SettledTodo, bool)

// SettledFetch reads one settled page from the node.
type SettledFetch func(context.Context, string, string) (SettledPage, error)

// SettledItems feeds the generic session-item telemetry/folding observer.
type SettledItems func(string, SettledPage)

// SettledLog logs a component observation failure.
type SettledLog func(string, ...any)

// ObserveSettled runs the settled-tool-items dispatch observation: eligibility,
// the shadow-project gate, the page fetch, the re-read identity/round check and
// the turn anchor. All root-owned reads and side effects are injected.
func ObserveSettled(parent context.Context, store SettingStore, machine, session string, followed bool,
	read SettledRead, fetch SettledFetch, items SettledItems, logf SettledLog) {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	t, ok := read(machine, session)
	observe := ok && t.Eligible(machine, session) && ShadowProject(ctx, store, t.project)
	if followed && !observe {
		return
	}
	page, err := fetch(ctx, machine, session)
	if err != nil {
		return
	}
	if !followed {
		items(machine, page)
	}
	if !observe || page.HasNewer || page.SessionID != session {
		return
	}
	latest, ok := read(machine, session)
	if !ok || latest.id != t.id || !latest.Eligible(machine, session) || latest.round != t.round {
		return
	}
	since, found := latest.ActiveSince(machine, session)
	if !found {
		return
	}
	if _, err := Turn(ctx, store, latest.id, latest.project, machine, session, since, page.Items); err != nil {
		logf("dispatch turn observation unavailable: %T", err)
	}
}
