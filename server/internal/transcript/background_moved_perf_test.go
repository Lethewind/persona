package transcript

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// movedTexts are tool results around the notice of a command moved to the background: the notice itself, texts that
// hold only part of it, and texts that quote it where Claude Code never writes it.
func movedTexts() []string {
	const notice = "Command did not complete within its 120s timeout and was moved to the background (ID: b1). Output is being written to: /tmp/tasks/b1.output"
	return []string{
		"", "\n", notice, "out\n" + notice, "out\r\n" + notice, notice + "\n" + strings.ReplaceAll(notice, "b1", "b2"),
		"  " + notice, "12\t" + notice, "grep: " + notice, "command did not complete, moved to the background (ID: b1)",
		"Commands moved to the background (ID: b1)", "Command moved to the background (ID: )", "Command moved to the background (ID: b1",
		"Command\nmoved to the background (ID: b1)", "Command moved to the background (ID:b1)", "Command moved to the background  (ID: b1)",
		"moved to the background (ID: b1)", "Command moved to the background (ID: b_1-x)", "Command moved to the background (ID: \xff)",
		"Command \xff\xfe moved to the background (ID: b1)", "\xffCommand moved to the background (ID: b1)", "Command 你好 moved to the background (ID: b1)",
		"Command moved to the background (ID: moved to the background (ID: b3)", "Command was manually backgrounded by user with ID: b2.",
		"Command moved to the background (ID: zq7)", "Command moved to the background (ID: 7f)", "Command moved to the background (ID: _t)",
		"Command moved to the background (ID: -t)", "Command moved to the background (ID: Bash_1)",
	}
}

func TestMovedBackgroundIsThePattern(t *testing.T) {
	check := func(text string) {
		t.Helper()
		want, got := bgMovedRe.FindStringSubmatch(text), movedBackground(text)
		if !slices.Equal(got, want) || (got == nil) != (want == nil) {
			t.Fatalf("movedBackground(%q) = %q, the pattern gives %q", text, got, want)
		}
	}
	for _, text := range movedTexts() {
		check(text)
	}
	pieces := []string{"Command", "Command ", "command", "\n", "\r\n", " ", "\t", "moved to the background", " (ID: ", "(ID:", "b1", "b_2-c", "z", "7f", "_", "-", ")", "\xff", "é", "x",
		"moved to the background (ID: b1)", "was ", "out"}
	rng := rand.New(rand.NewPCG(1, 2))
	matched := 0
	for range 200_000 {
		var b strings.Builder
		for range rng.IntN(9) {
			b.WriteString(pieces[rng.IntN(len(pieces))])
		}
		check(b.String())
		if movedBackground(b.String()) != nil {
			matched++
		}
	}
	if matched < 1000 {
		t.Fatalf("only %d of the random texts matched", matched)
	}
}

// TestMovedBackgroundKeepsTheTask: the task a moved command leaves behind is read as before, and an error's or a
// quoted notice leaves none.
func TestMovedBackgroundKeepsTheTask(t *testing.T) {
	at := time.Unix(100, 0)
	for _, text := range movedTexts() {
		for _, isError := range []bool{false, true} {
			var m Meta
			m.backgroundStarted("tu", text, isError, at, nil)
			mm := bgMovedRe.FindStringSubmatch(text)
			moved := slices.ContainsFunc(m.Background, func(task proto.BackgroundTask) bool { return task.MovedFromForeground })
			if want := mm != nil && !isError; moved != want {
				t.Fatalf("%q (error %v): moved %v, want %v", text, isError, moved, want)
			}
			if moved && (string(m.Background[0].ID) != mm[1] || !m.Background[0].StartedAt.Equal(at)) {
				t.Fatalf("%q: %+v", text, m.Background[0])
			}
		}
	}
}
