package assistant

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/compat"
	"pgregory.net/rapid"
)

// oracleNonAlnum is the reference copy of the root's primitive substitution;
// it deliberately does not reuse the core's lazy regex so the differential
// catches a divergence in that mapping too.
var oracleNonAlnum = regexp.MustCompile(`[^A-Za-z0-9]`)

// guestTranscriptOracle is the independent pre-optimization classifier carried
// from internal/node's legacyIsGuest/MeetingRoomTranscriptPathIn reference
// copies (W10-1d3). It is deliberately written against raw strings and the
// state-derived marker lists so the core's cached-marker path is checked
// against a second implementation, not against itself.

func oracleMeetingProject(base string) bool {
	former := "-" + oracleNonAlnum.ReplaceAllString(compat.StateDir, "-")
	for _, mark := range []string{"--persona-guest-meeting-", former + "-guest-meeting-"} {
		if i := strings.LastIndex(base, mark); i >= 0 && UUIDPattern.MatchString(base[i+len(mark):]) {
			return true
		}
	}
	return false
}

func oracleMeeting(src string, fold bool, meetings []string) bool {
	if src == "" {
		return false
	}
	base := filepath.Base(filepath.Dir(src))
	matchBase := base
	if fold {
		matchBase = strings.ToLower(base)
	}
	if oracleMeetingProject(base) || fold && oracleMeetingProject(matchBase) {
		return true
	}
	matchRest := func(rest string) bool {
		if fold {
			rest = strings.ToLower(rest)
		}
		if UUIDPattern.MatchString(rest) {
			return true
		}
		return len(rest) > 36 && rest[36] == '-' && UUIDPattern.MatchString(rest[:36])
	}
	for _, prefix := range meetings {
		cmpPrefix := prefix
		if fold {
			cmpPrefix = strings.ToLower(prefix)
		}
		if rest, ok := strings.CutPrefix(matchBase, cmpPrefix); ok && matchRest(rest) {
			return true
		}
	}
	return false
}

func oracleGuest(src string, fold bool, dirs, meetings []string) bool {
	if src == "" {
		return false
	}
	if oracleMeeting(src, fold, meetings) {
		return true
	}
	base := filepath.Base(filepath.Dir(src))
	if fold {
		base = strings.ToLower(base)
	}
	former := "-" + oracleNonAlnum.ReplaceAllString(compat.StateDir, "-")
	for _, suffix := range []string{"--persona-guest", former + "-guest"} {
		if fold {
			suffix = strings.ToLower(suffix)
		}
		if strings.HasSuffix(base, suffix) || strings.Contains(base, suffix+"-") {
			return true
		}
	}
	for _, dir := range dirs {
		pfx := oracleProjectName(filepath.Join(dir, "guest"))
		if fold {
			pfx = strings.ToLower(pfx)
		}
		if base == pfx || strings.HasPrefix(base, pfx+"-") {
			return true
		}
	}
	return false
}

func oracleProjectName(dir string) string { return oracleNonAlnum.ReplaceAllString(dir, "-") }

// markerSet builds the ProjectMarkers the production carrier would derive from
// the same state roots the root test's ownPersonaWithHome builds.
func markerSet(dirs []string, fold bool) ProjectMarkers {
	var m ProjectMarkers
	for _, dir := range dirs {
		guest := oracleProjectName(filepath.Join(dir, "guest"))
		meeting := oracleProjectName(filepath.Join(dir, "guest-meeting")) + "-"
		if fold {
			guest = strings.ToLower(guest)
			meeting = strings.ToLower(meeting)
		}
		m.GuestProjects = append(m.GuestProjects, guest)
		m.MeetingProjects = append(m.MeetingProjects, meeting)
	}
	return m
}

// TestGuestTranscriptPathDifferential is the root parity suite's pure core:
// every hand-built path from the node test must classify identically under the
// cached core and the independent oracle, for both fold modes.
func TestGuestTranscriptPathDifferential(t *testing.T) {
	home := t.TempDir()
	dataDirs := []string{
		filepath.Join(strings.ToLower(home), "lower"),
		filepath.Join(home, "MixedDisk"),
		filepath.Join(home, "with space.and.dot"),
		filepath.Join(home, "café-İſK"),
		filepath.Join(home, ".persona", "guest", "custom"),
	}
	const uuid = "abcdef01-2345-6789-abcd-ef0123456789"

	for _, fold := range []bool{false, true} {
		t.Run(fmt.Sprintf("fold=%t", fold), func(t *testing.T) {
			markers := markerSet(dataDirs, fold)
			dirs := dataDirs
			cases := []string{"", "session.jsonl", "Ordinary-MixedCase-Project/session.jsonl"}
			add := func(base string) {
				cases = append(cases, filepath.Join("projects", base, "session.jsonl"))
			}
			for _, dir := range dataDirs {
				guest := oracleProjectName(filepath.Join(dir, "guest"))
				meeting := oracleProjectName(filepath.Join(dir, "guest-meeting")) + "-"
				add(guest)
				add(guest + "-sub")
				add(guest[:len(guest)-1] + "x")
				add(guest + "x")
				add(strings.ToLower(guest))
				add(meeting + uuid)
				add(meeting + strings.ToUpper(uuid))
				add(meeting + uuid[:35])
				add(meeting + uuid + "-nested")
				add(meeting + uuid + "nested")
				add(strings.ToUpper(meeting+uuid) + "-nested")
			}
			for _, state := range []string{".persona", compat.StateDir} {
				guest := oracleProjectName(filepath.Join("foreign", state, "guest"))
				meeting := guest + "-meeting-"
				add(guest)
				add(guest + "-sub")
				add(strings.ToUpper(guest))
				add(strings.ToUpper(guest) + "-sub")
				add(guest + "x")
				add(meeting + uuid)
				add(meeting + strings.ToUpper(meeting+uuid))
				add(meeting + uuid + "-nested")
			}
			for _, name := range []string{"MixedDİsk", "MixedDiſk", "MixedDisK"} {
				base := oracleProjectName(home) + "-" + name
				add(base + "-guest")
				add(base + "-guest-meeting-" + uuid + "-nested")
			}
			for _, src := range cases {
				gotGuest, gotMeeting := GuestTranscriptPath(src, fold, func() ProjectMarkers { return markers })
				wantGuest := oracleGuest(src, fold, dirs, markers.MeetingProjects)
				wantMeeting := oracleMeeting(src, fold, markers.MeetingProjects)
				if gotGuest != wantGuest || gotMeeting != wantMeeting {
					t.Errorf("path %q fold=%t: core=(guest=%t,meeting=%t) oracle=(guest=%t,meeting=%t)",
						src, fold, gotGuest, gotMeeting, wantGuest, wantMeeting)
				}
			}
		})
	}
}

// TestRapidGuestTranscriptPathOracle generates arbitrary project bases and
// state-root spellings and compares the core to the independent oracle. The
// generator stays in the lexical domain: separators, marker tokens and UUIDs.
func TestRapidGuestTranscriptPathOracle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		fold := rapid.Bool().Draw(rt, "fold")
		uuid := rapid.StringMatching(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`).Draw(rt, "uuid")
		tokens := []string{
			"--persona-guest", "--persona-guest-meeting-", "guest", "guest-meeting",
			"abc", "MixedCase", "with space", "café", "-", "_", ".",
		}
		parts := rapid.SliceOfN(rapid.SampledFrom(tokens), 1, 6).Draw(rt, "parts")
		base := strings.Join(parts, "")
		if rapid.Bool().Draw(rt, "append-uuid") {
			base += uuid
		}
		if rapid.Bool().Draw(rt, "nested-dash") {
			base += "-sub"
		}
		src := filepath.Join("projects", base, "session.jsonl")
		root := rapid.StringMatching(`/[a-z]{1,8}(/[a-z]{1,8})?`).Draw(rt, "root")
		guestPfx := oracleProjectName(filepath.Join(root, "guest"))
		meetingPfx := oracleProjectName(filepath.Join(root, "guest-meeting")) + "-"
		markers := ProjectMarkers{GuestProjects: []string{guestPfx}, MeetingProjects: []string{meetingPfx}}

		gotGuest, gotMeeting := GuestTranscriptPath(src, fold, func() ProjectMarkers { return markers })
		wantGuest := oracleGuest(src, fold, []string{root}, markers.MeetingProjects)
		wantMeeting := oracleMeeting(src, fold, markers.MeetingProjects)
		if gotGuest != wantGuest || gotMeeting != wantMeeting {
			rt.Fatalf("path %q fold=%t: core=(%t,%t) oracle=(%t,%t)", src, fold, gotGuest, gotMeeting, wantGuest, wantMeeting)
		}
	})
}
