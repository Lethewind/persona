//go:build !node_shard || node_agy

package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	agyScreenQuota      = "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 90h39m31s."
	agyScreenThirdParty = "Third-party quota reached. Please switch to Gemini models or upgrade your subscription to increase your limits. Resets in 5h38m11s."
)

// agyErrorScreen is a sanitized agy screen after a turn the model service refused: the earlier exchange, the warning
// and its Error ID, then the input box and status row the CLI draws under them.
func agyErrorScreen(conversation string, index int, warning ...string) string {
	if len(warning) == 0 {
		warning = []string{"⚠ " + agyScreenQuota}
	}
	rows := []string{"● The report is in place.", "", "> what is next?", ""}
	rows = append(rows, warning...)
	rows = append(rows, "Error ID: "+conversation+"-"+strconv.Itoa(index), "",
		"╭──────────────────────────╮", "│ >                        │", "╰──────────────────────────╯", "  gemini · ~/work")
	return strings.Join(rows, "\n")
}

// agySilentTurn is the evidence of conversation agyTestID's turn whose input, at step index 2, is its transcript's last
// step: the model service refused it before any step.
func agySilentTurn(inputAt time.Time) agyTurnEvidence {
	created := inputAt.UTC().Format(time.RFC3339Nano)
	zero, one, two := 0, 1, 2
	return summarizeAgyTurn([]agyStep{*newAgyStep().SetIndex(&zero).SetSeq(1).SetType("USER_INPUT").SetSource("USER_EXPLICIT").SetContent("hello").SetCreatedAt(created), *newAgyStep().SetIndex(&one).SetSeq(2).SetType("PLANNER_RESPONSE").SetStatus("DONE").SetContent("Hi.").SetCreatedAt(created), *newAgyStep().SetIndex(&two).SetSeq(3).SetType("USER_INPUT").SetSource("USER_EXPLICIT").SetContent("what is next?").SetCreatedAt(created)})
}

// The error read off the screen ends the turn as an exported error step would: a usage limit, with no work before it.
func TestAgyTurnWithScreenError(t *testing.T) {
	at := time.Date(2026, 12, 9, 5, 49, 22, 0, time.UTC)
	turn := agySilentTurn(at)
	if turn.InputSeq() != 3 || turn.LastSeq() != 3 || turn.TurnError() != "" {
		t.Fatalf("silent turn = %+v", turn)
	}
	step := agyScreenErrorStep(agyTestID, 3, agyScreenQuota, at)
	got := turn.WithScreenError(step)
	if got.TurnError() != agyScreenQuota || got.TurnErrorKind() != proto.TurnErrorUsageLimit || got.TurnErrorAfterWork() ||
		got.LastSeq() != 4 || got.LastText() != "" {
		t.Fatalf("with screen error = %+v", got)
	}
	third := turn.WithScreenError(agyScreenErrorStep(agyTestID, 3, agyScreenThirdParty, at))
	if third.TurnErrorKind() != proto.TurnErrorUsageLimit {
		t.Fatalf("third-party quota kind = %q", third.TurnErrorKind())
	}
	// a turn that went on past its input, or an error from before the input, is left as it is
	answered := turn
	answered.SetLastSeq(4)
	if again := answered.WithScreenError(agyScreenErrorStep(agyTestID, 4, agyScreenQuota, at)); again.TurnError() != "" {
		t.Fatalf("a turn with steps after its input took a screen error: %+v", again)
	}
	if early := turn.WithScreenError(agyScreenErrorStep(agyTestID, 1, agyScreenQuota, at)); early.TurnError() != "" {
		t.Fatalf("an earlier turn's screen error was taken: %+v", early)
	}
}

// The screen is read once per input, only once the turn has ended with nothing after its input; a failed read is tried
// again a few times, a pane that moved on to another conversation in between is read again later.
func TestAgyScreenErrorReadOnce(t *testing.T) {
	old := agyScreenErrorReadFn
	t.Cleanup(func() { agyScreenErrorReadFn = old })
	now := time.Now()
	turn := agySilentTurn(now.Add(-10 * time.Second))
	var reads []int
	screenText, readErr := agyErrorScreen(agyTestID, 3), error(nil)
	agyScreenErrorReadFn = func(_ *Node, _ context.Context, pane string, rows int) (string, error) {
		if pane != "wJ:p1" {
			t.Fatalf("read pane %q", pane)
		}
		reads = append(reads, rows)
		return screenText, readErr
	}
	bound := func() bool { return true }
	n := &Node{}
	read := func(status string, turn agyTurnEvidence, complete bool, bound func() bool) bool {
		return n.agyScreenErrorOf("wJ:p1", agyTestID, status, turn, complete, now, bound)
	}

	recent := agySilentTurn(now.Add(-time.Second))
	answered := turn
	answered.SetLastSeq(4)
	for name, skip := range map[string]func() bool{
		"working":          func() bool { return read(proto.StatusWorking, turn, true, bound) },
		"blocked":          func() bool { return read(proto.StatusBlocked, turn, true, bound) },
		"input just sent":  func() bool { return read(proto.StatusIdle, recent, true, bound) },
		"partial read":     func() bool { return read(proto.StatusIdle, turn, false, bound) },
		"steps after it":   func() bool { return read(proto.StatusIdle, answered, true, bound) },
		"another terminal": func() bool { return read(proto.StatusIdle, turn, true, func() bool { return false }) },
	} {
		if skip() || len(reads) != 0 {
			t.Fatalf("%s: the screen was read (%d reads)", name, len(reads))
		}
	}

	if !read(proto.StatusIdle, turn, true, bound) || len(reads) != 1 || reads[0] != agyScreenErrorRows {
		t.Fatalf("idle turn: reads %v", reads)
	}
	if read(proto.StatusDone, turn, true, bound) || len(reads) != 1 {
		t.Fatalf("the screen was read again for a turn whose error is kept: reads %v", reads)
	}
	got, count := n.agyTurnScreenError(agyTestID, turn)
	if count != 1 || got.TurnErrorKind() != proto.TurnErrorUsageLimit || got.TurnError() != agyScreenQuota {
		t.Fatalf("turn with the kept error = %+v (%d kept)", got, count)
	}
	if _, others := n.agyTurnScreenError(agyOtherTestID, turn); others != 0 {
		t.Fatalf("another conversation has %d errors", others)
	}

	// the next input: a screen without its error is read once, and the turn stays as it was
	next := turn
	next.SetInputSeq(5)
	next.SetLastSeq(5)
	screenText = agyErrorScreen(agyTestID, 3) + "\n> again"
	if read(proto.StatusIdle, next, true, bound) || read(proto.StatusIdle, next, true, bound) || len(reads) != 2 {
		t.Fatalf("a screen without the turn's error: reads %v", reads)
	}
	if got, _ := n.agyTurnScreenError(agyTestID, next); got.TurnError() != "" {
		t.Fatalf("a turn without a screen error took one: %+v", got)
	}

	// a failed read is tried agyScreenErrorTries times; herdr's cut answer is read again with fewer rows
	failing := turn
	failing.SetInputSeq(7)
	failing.SetLastSeq(7)
	readErr = errors.New("unreadable screen")
	for range agyScreenErrorTries + 2 {
		read(proto.StatusIdle, failing, true, bound)
	}
	if len(reads) != 2+agyScreenErrorTries {
		t.Fatalf("failed reads: %v", reads)
	}
	cut := turn
	cut.SetInputSeq(9)
	cut.SetLastSeq(9)
	readErr = herdr.ErrTruncated
	read(proto.StatusIdle, cut, true, bound)
	if tail := reads[len(reads)-2:]; tail[0] != agyScreenErrorRows || tail[1] != agyScreenErrorFew {
		t.Fatalf("a cut answer was read with %v rows", tail)
	}

	// the pane moved on to another conversation while its screen was read: read again on a later pass
	moved := turn
	moved.SetInputSeq(11)
	moved.SetLastSeq(11)
	readErr, screenText = nil, agyErrorScreen(agyTestID, 11)
	calls := 0
	movesOn := func() bool { calls++; return calls == 1 }
	before := len(reads)
	if read(proto.StatusIdle, moved, true, movesOn) || !read(proto.StatusIdle, moved, true, bound) || len(reads) != before+2 {
		t.Fatalf("a pane that moved on: reads %v", reads[before:])
	}
}

// The history shows the error at the index the export skipped, with one item ID on every read; a step the transcript
// writes there later wins, and a later turn keeps the error between its inputs.
func TestAgyReadShowsScreenError(t *testing.T) {
	old := agyScreenErrorReadFn
	t.Cleanup(func() { agyScreenErrorReadFn = old })
	dir := t.TempDir()
	const at = "2026-12-09T05:49:22Z"
	body := agyParseLine(0, "USER_INPUT", "DONE", at, "hello") + agyParseLine(1, "PLANNER_RESPONSE", "DONE", at, "Hi.") +
		agyParseLine(2, "USER_INPUT", "DONE", at, "what is next?")
	file := writeAgyTranscript(t, dir, agyTestID, agyTranscriptPath, body)
	n := &Node{}
	before := agyReadNow(t, n, dir)
	if before.Seq() != 3 || agyAPIErrorItems(before.Items()) != 0 {
		t.Fatalf("before: seq %d, %d error items", before.Seq(), agyAPIErrorItems(before.Items()))
	}

	inputAt, _ := time.Parse(time.RFC3339, at)
	agyScreenErrorReadFn = func(*Node, context.Context, string, int) (string, error) { return agyErrorScreen(agyTestID, 3), nil }
	if !n.agyScreenErrorOf("wJ:p1", agyTestID, proto.StatusIdle, agySilentTurn(inputAt), true, inputAt.Add(time.Minute),
		func() bool { return true }) {
		t.Fatal("the screen error was not kept")
	}
	first, second := agyReadNow(t, n, dir), agyReadNow(t, n, dir)
	item := first.Items()[len(first.Items())-1]
	if first.Seq() != 4 || item.Seq != 4 || item.Role != "assistant" || item.Kind != proto.KindText ||
		item.Text != "API Error: "+agyScreenQuota || !item.TS.Equal(inputAt) {
		t.Fatalf("after: seq %d, last item %+v", first.Seq(), item)
	}
	if again := second.Items()[len(second.Items())-1]; again.ID != item.ID || first.Token() != second.Token() {
		t.Fatalf("the error item changed between reads: %q %q, tokens %q %q", item.ID, again.ID, first.Token(), second.Token())
	}
	if first.Token() != before.Token() {
		t.Fatalf("the error rewrote the history: %q -> %q", before.Token(), first.Token())
	}

	// agy goes on at the index after the one it skipped: the error stays in its turn
	agyTestAppend(t, file, agyParseLine(4, "USER_INPUT", "DONE", at, "try again"))
	later := agyReadNow(t, n, dir)
	var seqs []int
	for _, it := range later.Items() {
		seqs = append(seqs, it.Seq)
	}
	if later.Seq() != 5 || agyAPIErrorItems(later.Items()) != 1 || later.Items()[len(later.Items())-2].ID != item.ID {
		t.Fatalf("later: seq %d, item seqs %v", later.Seq(), seqs)
	}

	// a step the transcript holds at the error's index wins over it
	if err := os.WriteFile(file, []byte(body+agyParseLine(3, "PLANNER_RESPONSE", "DONE", at, "Done.")), 0o600); err != nil {
		t.Fatal(err)
	}
	n.agyForgetSnapshot(filepath.Join(dir, agyTestID))
	if real := agyReadNow(t, n, dir); agyAPIErrorItems(real.Items()) != 0 || real.Seq() != 4 {
		t.Fatalf("a real step at the error's index: seq %d, %d error items", real.Seq(), agyAPIErrorItems(real.Items()))
	}
}

// A history read before an error was kept is not reused after it (agyPaneFiles.screen).
func TestAgyPaneFilesScreenVersion(t *testing.T) {
	info, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	old := agyNewPaneFiles(agyTranscriptPath, info, 0)
	current := agyNewPaneFiles(agyTranscriptPath, info, 1)
	later := time.Now().Add(time.Hour)
	if !old.Reusable(agyNewPaneFiles(agyTranscriptPath, info, 0), later) {
		t.Fatal("unchanged files are not reusable")
	}
	if old.Reusable(current, later) {
		t.Fatal("files read before a screen error are reusable after it")
	}
}

func agyAPIErrorItems(items []proto.Item) int {
	count := 0
	for _, it := range items {
		if it.Role == "assistant" && strings.HasPrefix(it.Text, "API Error: ") {
			count++
		}
	}
	return count
}

func TestAgyTurnScreenErrorVersionAdvancesPastRetentionCap(t *testing.T) {
	old := agyScreenErrorReadFn
	t.Cleanup(func() { agyScreenErrorReadFn = old })
	now := time.Date(2026, 12, 9, 5, 49, 22, 0, time.UTC)
	n := &Node{}
	bound := func() bool { return true }
	var prevRev int64
	for i := range agyScreenErrorsKept + 2 {
		inputSeq := (i + 1) * 4
		errIndex := inputSeq // step.seq = errIndex + 1 = inputSeq + 1
		agyScreenErrorReadFn = func(*Node, context.Context, string, int) (string, error) {
			return agyErrorScreen(agyTestID, errIndex), nil
		}
		turn := *newAgyTurnEvidence().SetInputSeq(inputSeq).SetLastSeq(inputSeq).SetInputAt(now)
		if !n.agyScreenErrorOf("wJ:p1", agyTestID, proto.StatusIdle, turn, true, now.Add(time.Minute), bound) {
			t.Fatalf("error %d was not kept", i+1)
		}
		got, rev := n.agyTurnScreenError(agyTestID, turn)
		if got.TurnErrorKind() != proto.TurnErrorUsageLimit {
			t.Fatalf("error %d: turnErrorKind = %q", i+1, got.TurnErrorKind())
		}
		if rev <= prevRev || rev != int64(i+1) {
			t.Fatalf("error %d: screen-error rev = %d (prev %d), want %d", i+1, rev, prevRev, i+1)
		}
		prevRev = rev
	}
	steps, version := n.agyScreenErrorSteps(agyTestID)
	if len(steps) != agyScreenErrorsKept || version != agyScreenErrorsKept+2 {
		t.Fatalf("kept %d steps at version %d, want %d steps at version %d", len(steps), version, agyScreenErrorsKept, agyScreenErrorsKept+2)
	}
}

func TestAgyTurnWithScreenErrorGapAndSystemWakeActivity(t *testing.T) {
	at := time.Date(2026, 12, 9, 5, 49, 22, 0, time.UTC)
	t.Run("gap_bound", func(t *testing.T) {
		turn := agySilentTurn(at) // inputSeq = 3, lastSeq = 3
		// Exactly at the gap limit (seq = 3 + agyScreenErrorGap) still attaches.
		atLimit := turn.WithScreenError(agyScreenErrorStep(agyTestID, turn.InputSeq()+agyScreenErrorGap-1, agyScreenQuota, at))
		if atLimit.TurnErrorKind() != proto.TurnErrorUsageLimit {
			t.Fatalf("error at gap limit was ignored: %+v", atLimit)
		}
		// Beyond the gap limit (e.g. retained error from before a rewind) must not attach.
		tooFar := turn.WithScreenError(agyScreenErrorStep(agyTestID, turn.InputSeq()+agyScreenErrorGap, agyScreenQuota, at))
		if tooFar.TurnError() != "" {
			t.Fatalf("error beyond agyScreenErrorGap attached to earlier turn: %+v", tooFar)
		}
	})

	t.Run("system_wake_clears_activity", func(t *testing.T) {
		// Non-explicit USER_INPUT (e.g. SYSTEM_WAKE) starts a new turn and must clear previous turn's activity.
		created := at.UTC().Format(time.RFC3339Nano)
		zero, one, two := 0, 1, 2
		ev := summarizeAgyTurn([]agyStep{*newAgyStep().SetIndex(&zero).SetSeq(1).SetType("USER_INPUT").SetSource("USER_EXPLICIT").SetContent("check repo").SetCreatedAt(created), *newAgyStep().SetIndex(&one).SetSeq(2).SetType("PLANNER_RESPONSE").SetStatus("DONE").SetCreatedAt(created).SetToolCalls([]*agyToolCall{newAgyToolCall().SetName("run_command").SetArgs([]byte(`{"CommandLine":"git status"}`))}), *newAgyStep().SetIndex(&two).SetSeq(3).SetType("USER_INPUT").SetSource("SYSTEM_WAKE").SetContent("timer fired").SetCreatedAt(created)})
		if ev.Activity() != "" || ev.ActivityWords() != "" {
			t.Fatalf("SYSTEM_WAKE leaked previous turn activity: activity=%q words=%q", ev.Activity(), ev.ActivityWords())
		}
	})
}

func TestAgyScreenErrorDueAfterRewindIgnoresDistantError(t *testing.T) {
	old := agyScreenErrorReadFn
	t.Cleanup(func() { agyScreenErrorReadFn = old })
	now := time.Date(2026, 12, 9, 5, 49, 22, 0, time.UTC)
	n := &Node{}
	bound := func() bool { return true }

	// First record a screen error at a much later step index (before a rewind).
	laterInput := 3 + agyScreenErrorGap + 5
	agyScreenErrorReadFn = func(*Node, context.Context, string, int) (string, error) {
		return agyErrorScreen(agyTestID, laterInput), nil
	}
	laterTurn := *newAgyTurnEvidence().SetInputSeq(laterInput).SetLastSeq(laterInput).SetInputAt(now)
	if !n.agyScreenErrorOf("wJ:p1", agyTestID, proto.StatusIdle, laterTurn, true, now.Add(time.Minute), bound) {
		t.Fatal("initial later screen error was not kept")
	}

	// After a rewind to an earlier silent turn (inputSeq = 3), the retained error is beyond agyScreenErrorGap,
	// so agyScreenErrorDue must still allow reading the screen for the new silent turn.
	rewoundTurn := agySilentTurn(now) // inputSeq = 3, lastSeq = 3
	if !n.agyScreenErrorDue("wJ:p1", agyTestID, proto.StatusIdle, rewoundTurn, true, now.Add(time.Minute)) {
		t.Fatal("agyScreenErrorDue blocked reading after rewind due to distant retained error")
	}
	reads := 0
	agyScreenErrorReadFn = func(*Node, context.Context, string, int) (string, error) {
		reads++
		return agyErrorScreen(agyTestID, 3, "⚠️ "+agyScreenThirdParty), nil
	}
	if !n.agyScreenErrorOf("wJ:p1", agyTestID, proto.StatusIdle, rewoundTurn, true, now.Add(time.Minute), bound) || reads != 1 {
		t.Fatalf("agyScreenErrorOf did not read screen after rewind (reads=%d)", reads)
	}
	got, _ := n.agyTurnScreenError(agyTestID, rewoundTurn)
	if got.TurnError() != agyScreenThirdParty || got.TurnErrorKind() != proto.TurnErrorUsageLimit {
		t.Fatalf("rewound turn did not attach newly read error: %+v", got)
	}
	if n.agyScreenErrorDue("wJ:p1", agyTestID, proto.StatusIdle, rewoundTurn, true, now.Add(time.Minute)) {
		t.Fatal("agyScreenErrorDue stayed true after the rewound turn's own error was recorded")
	}
}
