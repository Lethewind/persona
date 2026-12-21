package autopull

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// MachineSessions lists every reachable machine and records read success
// separately. A failed listing leaves the machine unknown; callers deny
// headroom for it instead of treating the error as an idle fleet.
func MachineSessions(ctx context.Context, devices []assistantwire.Device, canonical func(string) string,
	list func(context.Context, string) ([]proto.Session, error)) (map[string]map[string]proto.Session, map[string]bool) {
	byMachine := map[string]map[string]proto.Session{}
	readOK := map[string]bool{}
	for _, d := range devices {
		if !d.Reachable || d.ID == "" {
			continue
		}
		canon := canonical(d.ID)
		sessions, err := list(ctx, d.ID)
		if err != nil {
			continue
		}
		readOK[canon] = true
		machine := make(map[string]proto.Session, len(sessions))
		for _, session := range sessions {
			if session.SessionID != "" {
				machine[session.SessionID] = session
			}
		}
		byMachine[canon] = machine
	}
	return byMachine, readOK
}

// HeadroomMap keeps canonical machine IDs for task binding checks.
func HeadroomMap(devices []assistantwire.Device, canonical func(string) string, allowed func(assistantwire.Device) bool) map[string]bool {
	out := map[string]bool{}
	for _, d := range devices {
		if !d.Reachable || d.ID == "" {
			continue
		}
		if allowed(d) {
			out[canonical(d.ID)] = true
		}
	}
	return out
}

func Working(sessions map[string]proto.Session) int {
	working := 0
	for _, sess := range sessions {
		if SessionInFlight(sess) {
			working++
		}
	}
	return working
}

type LinkedAgent struct{ machine, session string }

func Link(machine, session string) LinkedAgent { return LinkedAgent{machine, session} }

// GroupActive counts a task only once even if multiple agents match.
func GroupActive(tasks [][]LinkedAgent, m admissionline.GroupMatcher, sessionsByMachine map[string]map[string]proto.Session, sessionReadOK map[string]bool, canonical func(string) string, previous func(string, string) (string, bool)) int {
	n := 0
	for _, agents := range tasks {
		for _, a := range agents {
			canon := canonical(a.machine)
			if !m.AllowsMachine(canon) {
				continue
			}
			if sessionReadOK[canon] {
				if sess, ok := sessionsByMachine[canon][a.session]; ok && SessionInFlight(sess) && m.AllowsLauncher(sess.Launcher) {
					n++
					break
				}
				continue
			}
			if launcher, working := previous(canon, a.session); working && m.AllowsLauncher(launcher) {
				n++
				break
			}
		}
	}
	return n
}

type directionEntry struct {
	id          string
	planPending bool
	agents      []LinkedAgent
}

type DirectionEntries []directionEntry

func (entries *DirectionEntries) Add(id string, pending bool, agents []LinkedAgent) {
	*entries = append(*entries, directionEntry{id: id, planPending: pending, agents: agents})
}

func (entries DirectionEntries) Active(sessionsByMachine map[string]map[string]proto.Session, sessionReadOK map[string]bool, canonical func(string) string, seenWorking func(string, string) bool) (int, map[string]bool) {
	countedTodos := map[string]bool{}
	live := 0
	for _, item := range entries {
		if item.planPending {
			if item.id != "" {
				countedTodos[item.id] = true
			}
			live++
			continue
		}
		for _, a := range item.agents {
			canon := canonical(a.machine)
			inFlight := false
			if sessionReadOK[canon] {
				if sess, ok := sessionsByMachine[canon][a.session]; ok && SessionInFlight(sess) {
					inFlight = true
				}
			} else if seenWorking(a.machine, a.session) {
				inFlight = true
			}
			if inFlight {
				if item.id != "" {
					countedTodos[item.id] = true
				}
				live++
				break
			}
		}
	}

	return live, countedTodos
}
