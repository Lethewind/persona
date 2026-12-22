// Package sessionauth owns the assistant-side authorization and classification predicates for headless
// assistant conversations, including in-flight start tracking and hub-started custom working directories.
//
//persona:layer library
package sessionauth

import (
	"path/filepath"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// OriginMeeting matches assistant.OriginMeeting ("meeting").
const OriginMeeting = "meeting"

// Starts tracks in-flight manager-initiated assistant starts on each machine. A new runtime can request
// tools or context before it has a session ID or appears in the node's list; only manager-initiated starts
// grant that bootstrap on an explicitly selected machine, and each in-flight start also records its target
// space so an older node's first assistant.context call never leaks the main chat's snapshot into a space
// conversation (#17557). The zero Starts is ready to use.
type Starts struct {
	mu        sync.Mutex
	machines  map[string]int
	spaces    map[string]map[string]int
	bySession map[[2]string]map[string]int
	// aside counts the manager's in-flight side-chat starts by source conversation, per machine. The side's runtime
	// id is not known until its start answers, so the node's first tool discovery under it arrives before the origin
	// book has that id (aside_policy.go).
	aside map[string]map[string]int
	// pageRoutines correlates fresh page-routine starts with their first node discovery.
	pageRoutines PageRoutineStartBook
}

// Begin records an in-flight assistant start on canonical machine (optional space and pre-assigned sessionID)
// and returns an idempotent release function.
func (b *Starts) Begin(machine, space, sessionID string) func() {
	b.mu.Lock()
	if b.machines == nil {
		b.machines = map[string]int{}
	}
	b.machines[machine]++
	if b.spaces == nil {
		b.spaces = map[string]map[string]int{}
	}
	if b.spaces[machine] == nil {
		b.spaces[machine] = map[string]int{}
	}
	b.spaces[machine][space]++
	var sk [2]string
	if sessionID != "" {
		sk = [2]string{machine, sessionID}
		if b.bySession == nil {
			b.bySession = map[[2]string]map[string]int{}
		}
		if b.bySession[sk] == nil {
			b.bySession[sk] = map[string]int{}
		}
		b.bySession[sk][space]++
	}
	b.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			b.machines[machine]--
			if b.machines[machine] == 0 {
				delete(b.machines, machine)
			}
			if m := b.spaces[machine]; m != nil {
				m[space]--
				if m[space] == 0 {
					delete(m, space)
				}
				if len(m) == 0 {
					delete(b.spaces, machine)
				}
			}
			if sessionID != "" {
				if m := b.bySession[sk]; m != nil {
					m[space]--
					if m[space] == 0 {
						delete(m, space)
					}
					if len(m) == 0 {
						delete(b.bySession, sk)
					}
				}
			}
			b.mu.Unlock()
		})
	}
}

// Active reports whether canonical machine currently has an in-flight manager-initiated assistant start.
func (b *Starts) Active(machine string) bool {
	return b.Count(machine) > 0
}

// Count returns how many manager-initiated assistant starts are in flight on canonical machine.
// A compatibility identity fallback may use it only when exactly one start can own a runtime-chosen session id.
func (b *Starts) Count(machine string) int {
	if machine == "" {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.machines[machine]
}

// BeginAside records an in-flight manager-started side chat of parent on canonical machine and returns an idempotent
// release function. A runtime picks its side's session id, so the manager cannot note it before assistant.send answers;
// this record is what lets the first discovery under that id name its source instead of failing closed.
func (b *Starts) BeginAside(machine, parent string) func() {
	if machine == "" || parent == "" {
		return func() {}
	}
	b.mu.Lock()
	if b.aside == nil {
		b.aside = map[string]map[string]int{}
	}
	if b.aside[machine] == nil {
		b.aside[machine] = map[string]int{}
	}
	b.aside[machine][parent]++
	b.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			if m := b.aside[machine]; m != nil {
				m[parent]--
				if m[parent] <= 0 {
					delete(m, parent)
				}
				if len(m) == 0 {
					delete(b.aside, machine)
				}
			}
			b.mu.Unlock()
		})
	}
}

// Aside is the source of a side chat whose id the origin book has not recorded yet (recorded is false), while the
// manager's own in-flight side-chat starts on canonical machine name one source. known is false when none is in
// flight, when the book already recorded the id, or when concurrent starts disagree: an unrecorded id must never
// borrow another side's source.
func (b *Starts) Aside(machine string, recorded bool) (parent string, known bool) {
	if recorded || machine == "" {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	m := b.aside[machine]
	if len(m) != 1 {
		return "", false
	}
	for p := range m {
		return p, true
	}
	return "", false
}

// AsideStarting reports whether the manager has a side-chat start in flight on canonical machine, whatever its source.
// A conversation that appears there without an origin meanwhile may be that side under the id its runtime chose. The
// origin backfill leaves it unjudged, so the start's own record is the first the book holds: a guess noted before it
// would make the id a recorded non-side, and Aside would refuse the side's first discovery (#35008).
func (b *Starts) AsideStarting(machine string) bool {
	if machine == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.aside[machine]) > 0
}

// Space reports the target space of an in-flight start on canonical machine (and sessionID when pre-assigned).
// known is true when all matching in-flight starts agree on one space ("" for main space); ambiguous is true when
// concurrent starts on machine span different spaces so an older node without cwd must not receive the main snapshot.
func (b *Starts) Space(machine, sessionID string) (space string, known, ambiguous bool) {
	if machine == "" {
		return "", false, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if sessionID != "" {
		if m := b.bySession[[2]string{machine, sessionID}]; len(m) == 1 {
			for sp := range m {
				return sp, true, false
			}
		} else if len(m) > 1 {
			return "", false, true
		}
	}
	m := b.spaces[machine]
	if len(m) == 0 {
		return "", false, false
	}
	if len(m) == 1 {
		for sp := range m {
			return sp, true, false
		}
	}
	return "", false, true
}

// IsMeetingRoomCwd reports whether cwd is a meeting room conversation's working directory (<state dir>/guest-meeting/<id>).
func IsMeetingRoomCwd(cwd string) bool {
	if cwd == "" {
		return false
	}
	clean := filepath.Clean(filepath.ToSlash(identity.NodePath(cwd))) // a Windows node's too, on any hub (#6419)
	parent := filepath.Base(filepath.Dir(clean))
	if parent != "guest-meeting" {
		return false
	}
	name := filepath.Base(clean)
	return name != "" && name != "." && name != "/"
}

// IsGuestCwd reports whether cwd is the plain guest working directory (<state dir>/guest or inside it).
// Plain guest records expire from assistant.guests after 30 days while assistant.origins persists; rejecting
// guest working directories here prevents an expired guest from regaining owner assistant privileges via originByStart.
func IsGuestCwd(cwd, machineHome, machineDataDir string) bool {
	if cwd == "" {
		return false
	}
	clean := filepath.Clean(filepath.ToSlash(identity.NodePath(cwd)))
	if clean == "." || clean == "/" {
		return false
	}
	var stateDir string
	switch {
	case machineDataDir != "":
		stateDir = filepath.Clean(filepath.ToSlash(identity.NodePath(machineDataDir)))
	case machineHome != "":
		stateDir = filepath.ToSlash(filepath.Join(filepath.Clean(filepath.ToSlash(identity.NodePath(machineHome))), compat.StateDir))
	}
	if stateDir != "" {
		guest := stateDir + "/guest"
		if clean == guest || strings.HasPrefix(clean, guest+"/") {
			return true
		}
	}
	// One pass over the path components: walking parents with filepath.Dir re-cleans the whole path at each level.
	parts := strings.Split(clean, "/")
	for i := 1; i < len(parts); i++ {
		if parts[i] == "guest" && compat.IsStateDir(parts[i-1]) {
			return true
		}
	}
	return false
}

// AllowsStartedCustomCwd reports whether a headless conversation explicitly started by manager on a machine
// (originByStart) may operate from cwd: custom working directories outside any assistant directory are allowed
// (aligned with node-side RuntimeAssistant recognition, #20844), while plain guest directories and another
// manager's assistant directories remain strictly denied.
func AllowsStartedCustomCwd(cwd, manager, machineHome, machineDataDir string) bool {
	if cwd == "" {
		return true
	}
	if IsGuestCwd(cwd, machineHome, machineDataDir) {
		return false
	}
	if identity.IsAssistantDir(cwd) {
		return identity.IsAssistantDirOf(cwd, manager)
	}
	return true
}

// IsAssistantSession identifies manager's headless conversations in its directory dir, its health space's,
// or a meeting room guest conversation (guest-meeting/<id>, #6048). A host pane is stronger evidence than
// a shared working directory. Another manager's directory, left on a machine moved away from it, is not
// this one's (docs/assistant/managers.md "Directories on a computer").
func IsAssistantSession(sess *proto.Session, dir, manager string) bool {
	if sess == nil || sess.PaneID != "" || sess.Cwd == "" || sess.IsAgentIntroduced() {
		return false
	}
	if IsMeetingRoomCwd(sess.Cwd) || sess.Origin == OriginMeeting {
		return true
	}
	if dir == "" {
		return false
	}
	// The working directory may go through a symlinked home; runtimes and offline assistants have no host pane.
	return sess.Cwd == dir || identity.IsAssistantDirOf(sess.Cwd, manager)
}

// IsStartedAssistantSession reports whether sess is a headless, non-guest conversation explicitly started
// by manager (originByStart on the same machine) in an allowed working directory (including custom cwds).
func IsStartedAssistantSession(sess *proto.Session, manager, machineHome, machineDataDir string, startedHere, isGuest bool) bool {
	if sess == nil || sess.PaneID != "" || sess.Cwd == "" || sess.IsAgentIntroduced() || !startedHere || isGuest {
		return false
	}
	return AllowsStartedCustomCwd(sess.Cwd, manager, machineHome, machineDataDir)
}

// StartedMatcher matches headless non-guest sessions explicitly started by a manager on one machine
// without taking locks inside per-session loops. The zero StartedMatcher matches nothing.
type StartedMatcher struct {
	ids     map[string]struct{}
	manager string
	home    string
	dataDir string
}

// NewStartedMatcher constructs a lock-free matcher for session IDs recorded with originByStart on one machine.
func NewStartedMatcher(ids map[string]struct{}, manager, home, dataDir string) StartedMatcher {
	if len(ids) == 0 {
		return StartedMatcher{}
	}
	return StartedMatcher{ids: ids, manager: manager, home: home, dataDir: dataDir}
}

// Matches reports whether sess is one of the recorded manager-started headless custom-cwd assistant sessions.
func (m StartedMatcher) Matches(sess *proto.Session) bool {
	if sess == nil || len(m.ids) == 0 || sess.SessionID == "" {
		return false
	}
	if _, ok := m.ids[sess.SessionID]; !ok {
		return false
	}
	return IsStartedAssistantSession(sess, m.manager, m.home, m.dataDir, true, false)
}
