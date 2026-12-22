package meetingroom

import (
	"crypto/rand"
	"encoding/hex"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// Message and meeting limits, copied verbatim from the Core recording module.
const (
	maxMeetingTextRunes     = 8000
	maxMeetingImages        = 4
	maxMeetingImageBytes    = 3 << 20
	maxAskQuestionRunes     = 1000
	maxAsks                 = 100
	maxAsksAnswering        = 2
	maxHandoffTitleRunes    = 120
	maxHandoffTextRunes     = 8000
	maxHandoffsKept         = 20
	handoffTranscriptRunes  = 40000
	followupTranscriptRunes = 100000
	followupPhotoRunes      = 20000
)

// UUID validation mirrors recordingwire.RecordingID: lowercase trimmed 36-char
// hyphenated hex.
var uuidRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// validID reports whether id is a canonical recording/client UUID.
func validID(id string) bool {
	id = strings.ToLower(strings.TrimSpace(id))
	return uuidRE.MatchString(id)
}

// randomHex returns n random bytes encoded as lowercase hex, matching the
// module's randomHex helper.
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// oneLine collapses every run of white space to one space and trims.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// runeCount is the UTF-8 rune count.
func runeCount(s string) int { return utf8.RuneCountInString(s) }

// cutRunes trims and prefix-cuts to n runes.
func cutRunes(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// meetingClock formats seconds from a meeting start as m:ss, or h:mm:ss from
// the first hour; a negative count clamps to zero.
func meetingClock(sec float64) string {
	n := int(max(sec, 0))
	if n >= 3600 {
		return formatHMS(n)
	}
	return formatMS(n)
}

func formatMS(n int) string {
	return itoa(n/60) + ":" + twoDigits(n%60)
}

func formatHMS(n int) string {
	return itoa(n/3600) + ":" + twoDigits(n/60%60) + ":" + twoDigits(n%60)
}

func twoDigits(n int) string {
	if n < 10 {
		return "0" + itoa(n)
	}
	return itoa(n)
}

// itoa is a tiny int-to-string kept local so the package needs no strconv in
// the hot format paths; strconv is fine too but this keeps call sites readable.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// timeInMeeting is the meeting-clock label for a wall-clock instant.
func timeInMeeting(started, at time.Time) string {
	if started.IsZero() {
		return meetingClock(0)
	}
	return meetingClock(at.Sub(started).Seconds())
}

// sameMachine is the alias-aware machine identity predicate. The host supplies
// its canonical comparator; the default compares exact non-empty strings.
type machineComparer func(a, b string) bool

// MachineComparer is the exported alias for WithSameMachine.
type MachineComparer = machineComparer

func defaultSameMachine(a, b string) bool { return a != "" && a == b }
