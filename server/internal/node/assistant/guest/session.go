package guest

import (
	"cmp"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	execassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

var ErrAgent = errors.New("a guest conversation runs on Claude Code only (its built-in tools can be taken away there)")
var ErrRoomRecord = errors.New("this meeting's room lost its record on this computer: it does not run without it")

// VisitorAgentRoom distinguishes a visitor Agent from an assistant in a start token.
const VisitorAgentRoom = "visitor_agent"

// RuntimeFiles supplies the companion's current row and transcript alias.
type RuntimeFiles interface {
	GuestLocation(id string, checkOwner bool) (cwd string, listed, belongs bool)
	TranscriptOf(id string) string
}

type Sessions struct {
	paths   Paths
	rows    *record.Store
	runtime RuntimeFiles
	claude  func(string, bool) string
	sep     string
}

func NewSessions(paths Paths, rows *record.Store, runtime RuntimeFiles, claude func(string, bool) string, sep string) Sessions {
	return Sessions{paths: paths, rows: rows, runtime: runtime, claude: claude, sep: sep}
}

func (d Sessions) row(id string) (cwd, kind string, tools []string, room, found bool) {
	st, ok := d.rows.Get(id)
	return st.Cwd(), st.GuestKind(), st.Guest(), d.paths.RoomFor(st.GuestKind(), st.Cwd()), ok
}

// Kind returns the guest kind of id ("" for none or an extension guest).
func (d Sessions) Kind(id string) string {
	if id == "" {
		return ""
	}
	_, kind, _, room, ok := d.row(id)
	if !ok {
		return ""
	}
	if room {
		return execassistant.GuestMeeting
	}
	return kind
}

// Resolve includes on-disk transcripts. Lookup can use only the cached
// transcript path for a listing or a latency-sensitive hook.
func (d Sessions) Resolve(id, cwd string) (bool, bool, string, []string, string) {
	return d.Lookup(id, cwd, true)
}

func (d Sessions) Lookup(id, fallbackCwd string, lookDisk bool) (isGuest, isRoom bool, kind string, tools []string, cwd string) {
	base, _, _ := strings.Cut(id, d.sep)
	return execassistant.ResolveGuestSessionInfo(base, id, fallbackCwd, d.rows.RevokedGuestKind, d.row,
		func(id string) string { cwd, _, _ := d.runtime.GuestLocation(id, false); return cwd },
		func(id string) (string, string, bool) {
			st, ok := d.rows.HasGuestRoomID(id)
			return st.GuestKind(), st.Cwd(), ok
		},
		d.runtime.TranscriptOf, d.paths.Room, d.paths.Extension, func(tid string) (bool, bool) {
			if !nodeclient.ValidSessionID(tid) {
				return false, false
			}
			return d.paths.Transcript(d.claude(tid, lookDisk))
		})
}

// ValidateRuntimePolicy validates the guest runtime policy and maps a room
// failure to the room sentinel.
func (d Paths) ValidateRuntimePolicy(isRoom bool, kind string, tools []string, cwd string) error {
	if !execassistant.ValidateGuestRuntimePolicy(isRoom, kind, tools, cwd, d.OwnerPath) {
		if isRoom {
			return ErrRoomRecord
		}
		return ErrAgent
	}
	return nil
}

// CheckCwd refuses an empty, relative or owner-assistant working dir.
func (d Paths) CheckCwd(isRoom bool, cwd string) error {
	clean := strings.TrimSpace(cwd)
	if clean == "" || !filepath.IsAbs(clean) || d.OwnerPath(clean) {
		if isRoom {
			return ErrRoomRecord
		}
		return ErrAgent
	}
	return nil
}

// Tools returns id's guest tools (nil when not a guest).
func (d Sessions) Tools(id string) []string {
	if id == "" {
		return nil
	}
	id, _, _ = strings.Cut(id, d.sep)
	st, _ := d.rows.Get(id)
	return st.Guest()
}

// MCPSessionID returns the manager-known room ID for a runtime guest.
func (d Sessions) MCPSessionID(id string) string {
	if id == "" {
		return id
	}
	lookupID, _, _ := strings.Cut(id, d.sep)
	if st, ok := d.rows.Get(lookupID); ok && len(st.Guest()) > 0 {
		return cmp.Or(st.GuestRoomID(), d.rows.ProvisionalGuestRoom(lookupID), id)
	}
	return id
}

// ToolAllowed checks a canonical MCP name against the guest's validated grants.
func ToolAllowed(kind string, tools []string, name string) bool {
	return execassistant.CheckGuestToolsForKind(kind, tools) == nil && slices.Contains(tools, name)
}
