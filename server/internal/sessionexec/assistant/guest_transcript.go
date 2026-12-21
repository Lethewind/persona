package assistant

import (
	"path/filepath"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
)

var nonAlnum = lazyre.New(`[^A-Za-z0-9]`)

// FormerProjectPrefix is the project-name prefix of the former state
// directory: compat.StateDir with every non-alphanumeric byte as "-", after
// the "-" that joins it to the parent path.
var FormerProjectPrefix = func() string {
	return "-" + nonAlnum.ReplaceAllString(compat.StateDir, "-")
}()

// ProjectMarkers are the project-folder name prefixes that identify guest and
// meeting-room transcripts. They are computed once from the current/former
// project naming so the pure classifier stays free of node state. The carrier
// is unexported with an exported alias to keep the library's exported-record
// count at zero.
type ProjectMarkers = projectMarkers

type projectMarkers struct {
	// MeetingExact is the exact marker inside a meeting project base.
	MeetingExact string
	// MeetingNested is the marker with its trailing separator.
	MeetingNested string
	// MeetingProjects are the state-root-derived meeting project prefixes.
	MeetingProjects []string
	// GuestProjects are the state-root-derived guest project prefixes.
	GuestProjects []string
}

var (
	meetingMarkersOnce = sync.OnceValue(func() [2]string {
		current, former := "--persona-guest-meeting-", FormerProjectPrefix+"-guest-meeting-"
		return [2]string{current, former}
	})
	guestSuffixesOnce = sync.OnceValue(func() [2]struct{ exact, nested string } {
		current, former := "--persona-guest", FormerProjectPrefix+"-guest"
		return [2]struct{ exact, nested string }{
			{current, current + "-"},
			{former, former + "-"},
		}
	})
)

// IsMeetingRoomProject reports whether base is the projects folder of a
// meeting room directory (guest-meeting/<recording id> in either spelling).
func IsMeetingRoomProject(base string) bool {
	for _, mark := range meetingMarkersOnce() {
		if i := strings.LastIndex(base, mark); i >= 0 && UUIDPattern.MatchString(base[i+len(mark):]) {
			return true
		}
	}
	return false
}

// GuestTranscriptPath classifies a transcript path without node state. fold
// selects case-insensitive base matching; own supplies the state-root-derived
// project prefixes lazily (it is not called for an empty path or a generic
// meeting-marker match). A state root can itself contain a guest marker, so
// owned meetings take priority over guest suffixes.
func GuestTranscriptPath(src string, fold bool, own func() ProjectMarkers) (guest, meeting bool) {
	if src == "" {
		return false, false
	}
	base := filepath.Base(filepath.Dir(src))
	matchBase := base
	if fold {
		matchBase = strings.ToLower(base)
	}
	if IsMeetingRoomProject(base) || fold && IsMeetingRoomProject(matchBase) {
		return true, true
	}
	markers := own()
	for _, prefix := range markers.MeetingProjects {
		if rest, ok := strings.CutPrefix(matchBase, prefix); ok {
			// Nested directories encode as `<prefix><uuid>-<sub>`.
			if UUIDPattern.MatchString(rest) || (len(rest) > 36 && rest[36] == '-' && UUIDPattern.MatchString(rest[:36])) {
				return true, true
			}
		}
	}
	for _, suffix := range guestSuffixesOnce() {
		if strings.HasSuffix(matchBase, suffix.exact) || strings.Contains(matchBase, suffix.nested) {
			return true, false
		}
	}
	for _, pfx := range markers.GuestProjects {
		if strings.HasPrefix(matchBase, pfx) && (len(matchBase) == len(pfx) || matchBase[len(pfx)] == '-') {
			return true, false
		}
	}
	return false, false
}

// MeetingRoomCwdIn reports whether cwd is (or is nested inside) a meeting
// room directory under one of bases, using the supplied path resolver.
func MeetingRoomCwdIn(cwd string, bases []string, r PathResolver) bool {
	candidates := GuestPathCandidates(cwd, r)
	for _, rawRoot := range bases {
		if rawRoot == "" {
			continue
		}
		for _, mroot := range GuestPathCandidates(filepath.Join(filepath.Clean(rawRoot), "guest-meeting"), r) {
			foldRoot := FoldGuestPath(mroot)
			for _, cand := range candidates {
				rel, err := filepath.Rel(foldRoot, FoldGuestPath(cand))
				if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
					continue
				}
				first, _, _ := strings.Cut(rel, string(filepath.Separator))
				if GuestPathFold() {
					first = strings.ToLower(first)
				}
				if UUIDPattern.MatchString(first) {
					return true
				}
			}
		}
	}
	return false
}

// ExtensionGuestDir reports whether cwd is (or is nested inside) this node's
// extension guest directory (.persona/guest in any state-root spelling).
func ExtensionGuestDir(cwd string, bases []string, r PathResolver) bool {
	candidates := GuestPathCandidates(cwd, r)
	for _, rawRoot := range bases {
		if rawRoot == "" {
			continue
		}
		for _, target := range GuestPathCandidates(filepath.Join(filepath.Clean(rawRoot), "guest"), r) {
			for _, cand := range candidates {
				if PathEqualOrUnder(cand, target) {
					return true
				}
			}
		}
	}
	return false
}
