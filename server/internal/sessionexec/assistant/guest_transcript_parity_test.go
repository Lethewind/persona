package assistant

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/compat"
)

// TestGuestTranscriptPathParity is the node root's guest_transcript_test.go
// table suite moved into the rule leaf (W10-1d3). The Node-method wiring
// assertions stay in internal/node/guest_transcript_wiring_test.go; the
// classification table and lookup-count contract run here against the leaf
// core and the independent oracle.
func TestGuestTranscriptPathParity(t *testing.T) {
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
			check := func(t *testing.T, name, src string) {
				t.Run(name, func(t *testing.T) {
					wantGuest := oracleGuest(src, fold, dataDirs, markers.MeetingProjects)
					wantMeeting := oracleMeeting(src, fold, markers.MeetingProjects)
					lookups := 0
					guest, meeting := GuestTranscriptPath(src, fold, func() ProjectMarkers {
						lookups++
						return markers
					})
					if guest != wantGuest || meeting != wantMeeting {
						t.Errorf("path %q: got (guest=%t, meeting=%t), want (guest=%t, meeting=%t)",
							src, guest, meeting, wantGuest, wantMeeting)
					}
					base := filepath.Base(filepath.Dir(src))
					wantLookups := 1
					if src == "" || oracleMeetingProject(base) || (fold && oracleMeetingProject(strings.ToLower(base))) {
						wantLookups = 0
					}
					if lookups != wantLookups {
						t.Errorf("path %q: got %d ownPersona lookups, want %d", src, lookups, wantLookups)
					}
				})
			}
			checkBase := func(t *testing.T, name, base string) {
				check(t, name, filepath.Join("projects", base, "session.jsonl"))
			}
			for _, dir := range dataDirs {
				t.Run(filepath.Base(dir), func(t *testing.T) {
					guest := oracleProjectName(filepath.Join(dir, "guest"))
					meeting := oracleProjectName(filepath.Join(dir, "guest-meeting")) + "-"
					checkBase(t, "guest", guest)
					checkBase(t, "guest_nested", guest+"-sub")
					checkBase(t, "guest_one_char_off", guest[:len(guest)-1]+"x")
					checkBase(t, "guest_without_delimiter", guest+"x")
					checkBase(t, "guest_lowercase", strings.ToLower(guest))
					checkBase(t, "meeting", meeting+uuid)
					checkBase(t, "meeting_uppercase_uuid", meeting+strings.ToUpper(uuid))
					checkBase(t, "meeting_truncated_uuid", meeting+uuid[:35])
					checkBase(t, "meeting_nested", meeting+uuid+"-nested")
					checkBase(t, "meeting_without_delimiter", meeting+uuid+"nested")
					checkBase(t, "meeting_uppercase_nested", strings.ToUpper(meeting+uuid)+"-nested")
				})
			}
			for _, state := range []string{".persona", compat.StateDir} {
				t.Run(state, func(t *testing.T) {
					guest := oracleProjectName(filepath.Join("foreign", state, "guest"))
					meeting := guest + "-meeting-"
					checkBase(t, "guest_suffix", guest)
					checkBase(t, "guest_in_middle", guest+"-sub")
					checkBase(t, "guest_suffix_uppercase", strings.ToUpper(guest))
					checkBase(t, "guest_in_middle_uppercase", strings.ToUpper(guest)+"-sub")
					checkBase(t, "guest_without_delimiter", guest+"x")
					checkBase(t, "meeting_raw", meeting+uuid)
					checkBase(t, "meeting_folded", strings.ToUpper(meeting+uuid))
					checkBase(t, "meeting_nested_outside_own_roots", meeting+uuid+"-nested")
				})
			}
			for _, name := range []string{"MixedDİsk", "MixedDiſk", "MixedDisK"} {
				base := oracleProjectName(home) + "-" + name
				checkBase(t, name+"_guest", base+"-guest")
				checkBase(t, name+"_meeting_nested", base+"-guest-meeting-"+uuid+"-nested")
			}
			check(t, "empty_path", "")
			checkBase(t, "missing_project_component", "")
			check(t, "bare_filename", "session.jsonl")
			checkBase(t, "unrelated", "Ordinary-MixedCase-Project")
		})
	}
}

// TestGuestTranscriptPathAllocations pins the optimized classifier's allocation
// bound on the ordinary (non-guest) path with a populated marker carrier.
func TestGuestTranscriptPathAllocations(t *testing.T) {
	home := t.TempDir()
	markers := markerSet([]string{home}, true)
	src := filepath.Join("projects", "Ordinary-MixedCase-Project", "session.jsonl")
	allocs := testing.AllocsPerRun(100, func() {
		guest, meeting := GuestTranscriptPath(src, true, func() ProjectMarkers { return markers })
		if guest || meeting {
			t.Fatalf("ordinary path classified as guest=%t, meeting=%t", guest, meeting)
		}
	})
	if allocs > 1 {
		t.Errorf("guest transcript classification allocates %.1f times per call, want at most 1", allocs)
	}
}
