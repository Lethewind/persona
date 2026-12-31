package node

import (
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// Another Persona on this computer (#22961): a second stack under the same OS user (a development hub, a test, another
// account's hub) keeps its own data directory with an assistant directory of the same shape (<home>/.persona/assistant)
// and private Claude Code profiles (<data dir>/profiles/<launcher>). Its node lists those conversations to its own hub.
// This node's process scan sees its claudes too, and the hub's managers take any <…>/.persona/assistant for an assistant
// directory (identity.IsAssistantDir: they cannot know a computer's home). So the node itself leaves them out: only its
// own data directory counts as the assistant's, under any spelling of it (a symlinked home, the former state directory
// name, #1423; PERSONA_HOME and the default one of its own home).

// ownPersona is this node's data directory under every spelling it may be written in, and the names Claude Code gives
// the projects folders of its assistant directories in them. Built once per list (ownPersonaOf): it resolves links.
type ownPersona struct {
	dirs            []string        // cleaned, absolute; resolved spellings next to the written ones
	projects        map[string]bool // projects folder names of each spelling's assistant and health directories
	managers        []string        // projects folder prefixes of other managers' assistant/health dirs ("...-assistant-m-", "...-health-m-")
	meetings        []string        // case-sensitive projects folder prefixes of each spelling's meeting rooms
	guestProjects   []string        // guest project names in transcript comparison case
	meetingProjects []string        // meeting project prefixes in transcript comparison case
}

// ownPersonaOf is n's: the data directory it runs with (n.dir, identity.DataDir: PERSONA_HOME or ~/.persona) and the
// state directories of its own home under both names, each also through its links.
func (n *Node) ownPersonaOf() ownPersona {
	return ownPersonaFor(n.home, n.dir, identity.DataDir(n.home))
}

// ownPersonaFor is ownPersonaOf for home and data directories (tests build it without a Node).
func ownPersonaFor(home string, dataDirs ...string) ownPersona {
	return ownPersonaWithHome(home, realHome(home), nil, sessionassistant.GuestPathFold(), dataDirs...)
}

func ownPersonaWithHome(home, homeReal string, pass *listFS, fold bool, dataDirs ...string) ownPersona {
	bases := localpath.DataDirs(home, homeReal, pass.evalSymlinks, dataDirs...)
	o := ownPersona{dirs: bases, projects: map[string]bool{}}
	o.guestProjects = make([]string, 0, len(bases))
	o.meetingProjects = make([]string, 0, len(bases))
	for _, dir := range bases {
		assistantProj := projectName(filepath.Join(dir, "assistant"))
		healthProj := projectName(filepath.Join(dir, identity.SpaceHealth))
		o.projects[assistantProj] = true
		o.projects[healthProj] = true
		o.managers = append(o.managers, assistantProj+"-m-", healthProj+"-m-")
		guest := projectName(filepath.Join(dir, "guest"))
		meeting := projectName(filepath.Join(dir, "guest-meeting")) + "-"
		o.meetings = append(o.meetings, meeting)
		if fold {
			guest = strings.ToLower(guest)
			meeting = strings.ToLower(meeting)
		}
		o.guestProjects = append(o.guestProjects, guest)
		o.meetingProjects = append(o.meetingProjects, meeting)
	}
	return o
}

// isManagerHex matches the lowercase hex suffix of a hub-assigned manager id ("m-<hex>", identity.IsManagerDirName).
func isManagerHex(s string) bool {
	return s != "" && strings.Trim(s, "0123456789abcdef") == ""
}

// assistantShapedProject: base has the shape of some Persona's assistant projects folder (ends in .persona or the former
// state directory's assistant or health — for the built-in manager or another manager's -m-<hex> — or is a meeting
// room's), whichever home it is in: this node's or another Persona's on the computer. For leaving such sessions out of
// what lists Agents' work; ownPersona.assistantProject says whether it is this node's.
func assistantShapedProject(base string) bool {
	if isMeetingRoomProject(base) {
		return true
	}
	former := "-" + nonAlnum.ReplaceAllString(compat.StateDir, "-")
	for _, suffix := range []string{"--persona-assistant", former + "-assistant", "--persona-health", former + "-health"} {
		if strings.HasSuffix(base, suffix) {
			return true
		}
		if i := strings.LastIndex(base, suffix+"-m-"); i >= 0 && isManagerHex(base[i+len(suffix)+len("-m-"):]) {
			return true
		}
	}
	return false
}

// projectName is the name Claude Code gives the projects folder of a session started in dir.
func projectName(dir string) string { return nonAlnum.ReplaceAllString(dir, "-") }

// assistantProject: base is the projects folder of one of this node's assistant directories (its own, its health
// space's, another manager's assistant-m-<hex>/health-m-<hex>, or a meeting room's), under any spelling of its data
// directory.
func (o ownPersona) assistantProject(base string) bool {
	if o.projects[base] {
		return true
	}
	for _, prefix := range o.managers {
		if rest, ok := strings.CutPrefix(base, prefix); ok && isManagerHex(rest) {
			return true
		}
	}
	for _, prefix := range o.meetings {
		if rest, ok := strings.CutPrefix(base, prefix); ok && sessionassistant.UUIDPattern.MatchString(rest) {
			return true
		}
	}
	return false
}

func (o ownPersona) holds(path string) bool { return localpath.InDataDirs(path, o.dirs) }

// mayBePersonaDir is the cheap test every row of a list goes through before personaShapedDir: the shape needs a state
// directory (.persona or the former name) in the path, or a meeting room's guest-meeting. It allocates nothing.
func mayBePersonaDir(dir string) bool {
	sep := string(filepath.Separator)
	return strings.Contains(dir, sep+".persona") || strings.Contains(dir, sep+compat.StateDir) ||
		strings.Contains(dir, "guest-meeting")
}

// personaShapedDir: dir is where some Persona runs its assistant's conversations: an assistant, health or track
// directory, a space or a directory inside one, or a meeting room (guest-meeting/<id>). The managers take such a row
// for an assistant conversation whichever data directory it is in (assistant/fleet_machines.go isAssistantSession).
func personaShapedDir(dir string) bool {
	if dir == "" || !mayBePersonaDir(dir) {
		return false
	}
	return identity.IsAssistantDir(dir) || identity.InSpace(dir) ||
		filepath.Base(filepath.Dir(filepath.Clean(dir))) == "guest-meeting"
}

// foreignAssistantRow: session id (its terminal pane, its directory cwd) is a conversation another Persona on this
// computer runs for its assistant (#22961): no terminal of the user's shows it, it is in a directory of an assistant's
// shape outside this node's data directory, and this node never started or kept it. A terminal session there stays
// listed: the user opened it. own is asked only for such a directory (it follows links).
func (n *Node) foreignAssistantRow(id, pane, cwd string, own func() ownPersona) bool {
	if pane != "" || !personaShapedDir(cwd) || own().holds(cwd) {
		return false
	}
	return !n.ownsSessionRecord(id)
}

// ownsSessionRecord: the node runs session id or keeps a record of it (its state, a process, a runtime's row, the kept
// conversations): it is this node's whatever directory it names.
func (n *Node) ownsSessionRecord(id string) bool {
	if id == "" {
		return false
	}
	_, running := n.Assistants().Current(id)
	if running || n.listPolicy.KeepHas(id) {
		return true
	}
	if n.state != nil {
		if _, ok := n.state.Get(id); ok {
			return true
		}
	}
	if n.runtimes != nil {
		if _, _, ok := n.runtimes.rowOf(id); ok {
			return true
		}
	}
	return false
}

func otherPersonaProfile(dir string, own func() ownPersona) bool {
	return localpath.OtherProfile(dir, func(path string) bool { return own().holds(path) })
}

// lazyOwnPersona is n.ownPersonaOf built on first use: most lists and scans never need it.
func (n *Node) lazyOwnPersona() func() ownPersona {
	var built *ownPersona
	return func() ownPersona {
		if built == nil {
			o := n.ownPersonaOf()
			built = &o
		}
		return *built
	}
}

// Session inventory and its pane-less native question cards share this ownership gate.
// A rollout can be readable from disk while the session belongs to another manager.
func (n *Node) sessionSourceVisible(s *proto.Session, own func() ownPersona) bool {
	return !n.isRoundFork(s.SessionID) && n.sessionScopeAllows(s.Cwd) && !n.foreignAssistantRow(s.SessionID, s.PaneID, s.Cwd, own)
}
