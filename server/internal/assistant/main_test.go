package assistant

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt/integration"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/testhome"
	"github.com/nwverse/persona/server/internal/testkit"
)

// The tests that need Postgres run on a database of their own (dbtest, #583); without PERSONA_TEST_DATABASE_URL they
// skip. Run with a throw-away HOME (testhome): nothing in the package may write the default ~/.persona. Every inbox
// list checks the item bytes GET /api/v1/inbox kept against a fresh encoding (inboxMemoVerify): a change of an item
// that forgets nothing (touched, chainAdd, saveInboxPrepared) fails the run.
//
// Retries that give a real model or hub time to recover wait a millisecond here: the fakes answer a retry as they
// answered the first try, so the real pause (three seconds for the done judge, half a second per phone tool list) only
// added about a minute and a half to the package's run (#7644). The tests of the retries themselves set their own.
//
// Waits that give a real agent, node or transcript time to show something are shorter here too: a screen card's head
// start for the card its agent asks for itself, a missing launcher's rediscovery (its budget and polls), and the
// re-reads of a supervision message's transcript (all three, a microsecond apart). A fake shows at once what it will
// ever show, so the forty tests that only pass through one of these waited out about seventy seconds for nothing. A
// test about one of them gives itself the product's value (productionWait) or sets its own.
func TestMain(m *testing.M) {
	integration.RunChild()
	testkit.LimitEachTest(5 * time.Minute) // a hung test fails by name, not the run at -timeout (#24464)
	inboxMemoVerify = true
	taskDoneRetryAfter, phoneToolRetry = time.Millisecond, time.Millisecond
	screenCardCodexWait, screenCardHookWait = 100*time.Millisecond, 100*time.Millisecond
	*launcherRecoverySecond, *launcherRecoveryPoll = 250*time.Millisecond, 250*time.Millisecond
	supervisionConfirmDelays = []time.Duration{time.Microsecond, time.Microsecond, time.Microsecond}
	os.Exit(testhome.Main(func() int { return staleListedCheck(dbtest.Main(m)) }))
}

// launcherRecoveryPoll and launcherRecoverySecond are the models' rediscovery waits; testGo joins test goroutines in t.Cleanup.
var launcherRecoveryPoll, launcherRecoverySecond = models.LauncherRecoveryWaits()
var testGo = testkit.Go

// productionWaits holds the product's values of the waits TestMain shortens: package variables are set before it runs.
var productionWaits = map[*time.Duration]time.Duration{
	&screenCardCodexWait:   screenCardCodexWait,
	&screenCardHookWait:    screenCardHookWait,
	launcherRecoverySecond: *launcherRecoverySecond,
	launcherRecoveryPoll:   *launcherRecoveryPoll,
}

// productionWait gives a test about a wait TestMain shortens the product's value, and the shortened one after it.
func productionWait(t testing.TB, wait *time.Duration) {
	t.Helper()
	prod, ok := productionWaits[wait]
	if !ok {
		t.Fatal("productionWait: not a wait TestMain shortens")
	}
	old := *wait
	*wait = prod
	t.Cleanup(func() { *wait = old })
}

// shorten sets *v to short until the test ends; given the product's value, it first checks *v still is that.
func shorten[T comparable](t *testing.T, v *T, short T, product ...T) {
	t.Helper()
	old := *v
	if len(product) > 0 && old != product[0] {
		t.Fatalf("the product's value is %v now, not %v: look at the test's short one again", old, product[0])
	}
	*v = short
	t.Cleanup(func() { *v = old })
}

// staleListedCheck fails a run in which a GET listed an item from bytes that were not its encoding any more.
func staleListedCheck(code int) int {
	notes := inboxMemoStale.Taken()
	for _, n := range notes {
		fmt.Fprintln(os.Stderr, n)
	}
	if len(notes) > 0 && code == 0 {
		fmt.Fprintf(os.Stderr, "FAIL: %d inbox GETs listed stale item bytes (inbox_list_memo.go)\n", len(notes))
		return 1
	}
	return code
}

// The package's tests never see the developer's HOME or PERSONA_HOME (testhome); this keeps TestMain wired in CI.
func TestTestsRunInAThrowAwayHome(t *testing.T) {
	if !testhome.Active() || os.Getenv("PERSONA_HOME") != "" {
		t.Fatalf("not isolated: active %v, PERSONA_HOME %q", testhome.Active(), os.Getenv("PERSONA_HOME"))
	}
}
