// Package guest owns the node's isolation rules for guest conversations,
// meeting rooms and visitors. It reads session records and runtime evidence
// without retaining the node or sharing mutable state between list passes.
//
//persona:layer library
package guest

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	execassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// customDataDir reports whether dir is a data root of its own
// (PERSONA_HOME), rather than one of the default state-directory spellings.
func customDataDir(dir, home string) bool {
	if dir == "" {
		return false
	}
	d := filepath.Clean(dir)
	return d != filepath.Join(home, ".persona") && d != filepath.Join(home, compat.StateDir)
}

// StateRoot returns the state directory the node runs in: a custom data
// dir as given, otherwise the default spelling that is a directory and the
// same file as dir. A missing or non-matching dir is returned cleaned.
func StateRoot(dir, home string) string {
	d := filepath.Clean(dir)
	if customDataDir(dir, home) {
		return d
	}
	want, err := os.Stat(d)
	if err != nil {
		return d
	}
	for _, name := range []string{".persona", compat.StateDir} {
		p := filepath.Join(home, name)
		if st, err := os.Lstat(p); err == nil && st.IsDir() && os.SameFile(st, want) {
			return p
		}
	}
	return d
}

// AssistantDirOf maps a hub-relative assistant path to the node's state
// directory spelling, falling back to HOME for an unknown subpath.
func AssistantDirOf(dir, home, rel string) string {
	sub, ok := compat.StateSubpath(filepath.ToSlash(rel))
	if !ok || dir == "" {
		return filepath.Join(home, rel)
	}
	return filepath.Join(StateRoot(dir, home), filepath.FromSlash(sub))
}

// PreparedDir resolves a prepared guest directory and refuses to create
// it when the state root itself is absent.
func PreparedDir(dir, home, rel string) (string, error) {
	dirOut := AssistantDirOf(dir, home, rel)
	if _, ok := compat.StateSubpath(filepath.ToSlash(rel)); ok && dir != "" {
		root := StateRoot(dir, home)
		if st, err := os.Stat(root); err != nil || !st.IsDir() {
			return "", fmt.Errorf("the state directory %s is not there: not making the assistant's directory in a new one", root)
		}
	}
	return dirOut, nil
}

// Paths keeps a list pass's filesystem observations separate from live checks.
// The node's directory aliases are expensive to resolve, so consult them only
// when a path actually needs classification.
type Paths struct {
	home, dir string
	own       func() ([]string, execassistant.ProjectMarkers)
	resolver  execassistant.PathResolver
	memo      *execassistant.GuestDirMemo
}

func NewPaths(home, dir string, own func() ([]string, execassistant.ProjectMarkers), r execassistant.PathResolver, memo *execassistant.GuestDirMemo) Paths {
	return Paths{home: home, dir: dir, own: own, resolver: r, memo: memo}
}

func (p Paths) match(name, cwd string, check func(string, []string, execassistant.PathResolver) bool) bool {
	cwd = proto.ExpandHome(strings.TrimSpace(cwd), p.home)
	if cwd == "" {
		return false
	}
	bases, _ := p.own()
	return p.memo.Match(name, cwd, bases, p.resolver, identity.NodePath, func(c string, b []string) bool { return check(c, b, p.resolver) })
}

func (p Paths) Room(cwd string) bool {
	return p.match("guest-meeting", cwd, execassistant.MeetingRoomCwdIn)
}

func (p Paths) Extension(cwd string) bool {
	return p.match("guest", cwd, execassistant.ExtensionGuestDir)
}

func (p Paths) RoomFor(kind, cwd string) bool {
	return kind == execassistant.GuestMeeting || (kind == "" || kind == "revoked") && p.Room(cwd)
}

// Transcript classifies the project containing a Claude transcript.
func (p Paths) Transcript(src string) (guest, meeting bool) {
	return execassistant.GuestTranscriptPath(src, execassistant.GuestPathFold(), func() execassistant.ProjectMarkers {
		_, markers := p.own()
		return markers
	})
}

func (p Paths) GuestTranscript(src string) bool {
	guest, _ := p.Transcript(src)
	return guest
}

func (p Paths) OwnerPath(cwd string) bool {
	personaDirs, _ := p.own()
	trackMap := identity.TrackDirs()
	tracks := make([]string, 0, len(trackMap))
	for td := range trackMap {
		tracks = append(tracks, td)
	}
	return execassistant.IsOwnerAssistantOrSpacePath(cwd, tracks, personaDirs, identity.SpaceHealth,
		func(dir string) bool { return identity.IsAssistantDir(dir) || identity.InSpace(dir) }, p.resolver.RealPath, p.resolver)
}
