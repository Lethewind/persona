package assistant

import (
	"cmp"
	"context"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/machineops"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
)

// flagView is the portable visitor/router projection of a session
// state row or local process.
type flagView struct {
	visitor bool
	router  bool
}

// newFlagView builds a session flag projection.
func newFlagView(visitor, router bool) flagView {
	return flagView{visitor: visitor, router: router}
}

// flagDeps is the state/process surface the session flag lookup uses.
type flagDeps interface {
	stateFlagView(id string) (flagView, bool)
	// procFlagView returns the direct session process flags, the provisional
	// key flags, whether each exists, and whether any codex process is bound
	// to the id through its visitor id. The connection lock spans all
	// process lookups.
	procFlagView(id string) (direct, provisional flagView, directOK, provisionalOK, visitorListed bool)
}

// sessionFlag reports whether id (or its subagent) is a visitor or
// router session, matching either hub state or a local process.
func sessionFlag(d flagDeps, subagentSep, id string, visitor bool) bool {
	id, _, _ = strings.Cut(id, subagentSep)
	match := func(v flagView) bool {
		if visitor {
			return v.visitor
		}
		return v.router
	}
	if v, ok := d.stateFlagView(id); ok && match(v) {
		return true
	}
	direct, provisional, directOK, provisionalOK, visitorListed := d.procFlagView(id)
	if directOK && match(direct) {
		return true
	}
	// The prebound Codex visitor ID identifies a visitor only. A router needs its own profile.
	if visitor && visitorListed {
		return true
	}
	return provisionalOK && match(provisional)
}

// SessionFlags reads records and a single connection's process index. The
// process table cannot change between the direct and provisional lookups.
type SessionFlags struct {
	rows       *record.Store
	owner      *Owner
	connection *sync.Mutex
	sep        string
}

func NewSessionFlags(rows *record.Store, owner *Owner, connection *sync.Mutex, sep string) SessionFlags {
	return SessionFlags{rows, owner, connection, sep}
}

func (f SessionFlags) stateFlagView(id string) (flagView, bool) {
	st, ok := f.rows.Get(id)
	return newFlagView(st.Visitor(), st.SessionProfile() != ""), ok
}

func (f SessionFlags) procFlagView(id string) (direct, provisional flagView, directOK, provisionalOK, visitorListed bool) {
	f.connection.Lock()
	defer f.connection.Unlock()
	view := func(p *Process) flagView {
		return newFlagView(p.StartedWith().Visitor, p.Profile() != assistantwire.SessionProfileDefault)
	}
	if p := f.owner.Session(id); p != nil {
		direct, directOK = view(p), true
	}
	for _, p := range f.owner.Keys() {
		if p.Codex() != nil && string(p.Codex().StartedWith().VisitorID) == id {
			visitorListed = true
		}
	}
	if p := f.owner.Provisional(id); p != nil {
		provisional, provisionalOK = view(p), true
	}
	return direct, provisional, directOK, provisionalOK, visitorListed
}

func (f SessionFlags) Visitor(id string) bool {
	return f.owner != nil && id != "" && sessionFlag(f, f.sep, id, true)
}

func (f SessionFlags) Router(id string) bool {
	return f.owner != nil && id != "" && sessionFlag(f, f.sep, id, false)
}

func (f SessionFlags) RouterMCPAttestation(id string) nodekit.RouterMCPAttestation {
	base, _, _ := strings.Cut(id, f.sep)
	st, _ := f.rows.Get(base)
	return nodekit.NewSessionProfileAttestation(st.SessionProfile(), f.Router(id), st.StartOpID(), st.RouterPreassignedID())
}

// GuestLauncher allows only the initial managed launcher of a local guest.
func GuestLauncher(id string, p *Process, launcherName string, guests guest.Sessions, managed *machineops.ManagedLaunchers) (*Process, bool) {
	launcher, awaits := p.AwaitsGuestLauncher()
	if !awaits {
		return nil, false
	}
	if isGuest, _, kind, tools, _ := guests.Resolve(id, p.StartedWith().Cwd); !isGuest || sessionassistant.CheckGuestToolsForKind(kind, tools) != nil {
		return nil, false
	}
	if _, managed := managed.Launcher(launcher); managed && launcherName != launcher {
		return nil, false
	}
	return p, true
}

// CheckAgentVisitor admits a dispatch only after the relevant state has loaded.
func (f SessionFlags) CheckAgentVisitor(ctx context.Context, guests guest.Sessions, resume, given, cwd string, marked bool, loaded func(context.Context) error) (bool, error) {
	if resume != "" || given != "" || marked {
		if err := loaded(ctx); err != nil {
			return false, err
		}
	}
	if marked && (f.rows == nil || resume != "" && !f.Visitor(resume)) {
		return false, nodekit.ErrVisitorMismatch
	}
	if marked && resume == "" && given != "" {
		if st, ok := f.rows.Get(given); ok && (!st.Visitor() || nodekit.VisitorBinding(ctx) != "") {
			return false, nodekit.ErrVisitorMismatch
		}
	}
	for _, id := range []string{resume, given} {
		if isGuest, room, _, _, _ := guests.Resolve(id, cwd); isGuest {
			if room {
				return false, guest.ErrRoomRecord
			}
			return false, guest.ErrAgent
		}
		if given == "" {
			break
		}
	}
	return resume == "" && marked || f.Visitor(resume) || f.Visitor(given), nil
}

// UnisolatedStart records an already running visitor when there is no
// isolation handshake. Its warning is emitted by the node's logger.
func (f SessionFlags) UnisolatedStart(before map[string]bool, visitor bool, s *proto.Session, err error, runtime string, resolve func(string) string) (string, error) {
	if !visitor || err != nil || s == nil || s.SessionID == "" {
		return "", err
	}
	if f.rows != nil {
		if before[s.SessionID] && !f.Visitor(s.SessionID) {
			return "", nodekit.ErrVisitorMismatch
		}
		if f.rows.NoteVisitorStart(s.SessionID, s.Cwd, s.Launcher, before, resolve) {
			return "", nodekit.ErrVisitorMismatch
		}
	}
	return nodekit.VisitorUnisolatedLog(s.SessionID, cmp.Or(runtime, s.Agent, s.Launcher, "unknown")), nil
}

// VisitorCommand excludes the managed launcher's own bootstrap. Ambiguous
// descendants remain restricted until they can be attributed to one visitor.
func (f SessionFlags) VisitorCommand(id string, unsure []string) bool {
	if len(unsure) > 0 || id == "" {
		return len(unsure) > 0
	}
	f.connection.Lock()
	p := f.owner.Session(id)
	f.connection.Unlock()
	return p == nil || p.HasStarted()
}
