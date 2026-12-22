package voice

import (
	"errors"
	"net"
	"net/http"
	"os"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	// The insertion gate's waits are measured for a person and a model (gate.go); a test's model is a script that
	// answers at once. The tests of the gate set them back.
	delegationQuiet, speechQuiet, replyAudioIn = 50*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond
	// A test's model says nothing it is not scripted to, so it would owe answers (nudge.go); a nudge, which the tests
	// of other things do not expect, is the tests of nudges' to bring on (nudge_test.go sets it back).
	nudgeAfter = time.Hour
	// A call with the avatar set up asks its service for the poster (avatar_poster.go): a test's fake service listens
	// on this machine, and the example addresses other tests set up are never asked.
	avatarPosterHTTP = &http.Client{Transport: loopbackOnly{}, CheckRedirect: avatarHTTP.CheckRedirect}
	os.Exit(m.Run())
}

// loopbackOnly sends requests to this machine only; any other host is a connection that failed.
type loopbackOnly struct{}

func (loopbackOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	if ip := net.ParseIP(r.URL.Hostname()); ip == nil || !ip.IsLoopback() {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("a test reaches no other machine")}
	}
	return http.DefaultTransport.RoundTrip(r)
}

// slow skips t unless PERSONA_SLOW_TESTS=1: the module's own copy of testkit.Slow (server/internal/testkit), which a
// module may not import (archguard's TestModulesUseOnlyTheSPI). reason says in one line what makes the test slow
// (docs/operations/testing.md "Slow server tests").
func slow(t *testing.T, reason string) {
	t.Helper()
	if os.Getenv("PERSONA_SLOW_TESTS") != "1" {
		t.Skipf("slow, %s: runs per release and on the test machine (PERSONA_SLOW_TESTS=1 runs it here)", reason)
	}
}
