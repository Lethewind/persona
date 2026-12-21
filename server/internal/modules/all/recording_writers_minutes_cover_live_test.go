//go:build !persona_without_recording && !persona_core_only

package all_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// liveLongMeeting is a synthetic 75-minute meeting of about 460 lines, long enough to be noted in parts and merged,
// with what minutes tend to lose planted in it (#28751): a process change and an owner early on, figures in the middle,
// and a decision and an action in its last minutes. The rest is talk about fifteen topics, five minutes each.
func liveLongMeeting(start time.Time) (recordingwire.RecordingUpload, map[int]string) {
	topics := []string{"storage migration", "alert routing", "on-call rota", "cache rollout", "index rebuild",
		"build pipeline", "test flakiness", "dashboards", "quota review", "compaction", "release train", "docs refresh",
		"capacity plan", "load tests", "default index"}
	talk := []string{
		"On the %s, the owner walks through what changed since last week.",
		"Someone asks whether the %s work is blocked on anything.",
		"Not really, the %s items left are tracked on the board.",
		"Let's make sure the %s notes are in the shared doc before Friday's review.",
		"For the %s, the main risk is still the rollback path.",
		"We could look at the %s again once the other team replies.",
		"Fine, the %s stays on the list for next week.",
	}
	planted := map[int]string{
		110: "From now on the data team runs the benchmark build themselves; nobody prepares it for them any more.",
		112: "Ben owns the export rework end to end, from the code to the launch.",
		170: "With the memory cache on, CPU use drops by about 45 percent.",
		172: "Read latency stays around 2.5 milliseconds, with p99 a bit higher.",
		441: "Decision: we switch the default index to the new format on Monday.",
		451: "Cleo will send the capacity report by Thursday.",
	}
	const lines, seconds = 460, 75 * 60
	var segs []kbwire.RecordingSegment
	for i := range lines {
		at := float64(i) * seconds / lines
		text := planted[i+1]
		if text == "" {
			text = fmt.Sprintf(talk[i%len(talk)], topics[min(int(at/300), len(topics)-1)])
		}
		segs = append(segs, kbwire.RecordingSegment{Start: at, End: at + 5, Text: text})
	}
	ended := start.Add(seconds * time.Second)
	return recordingwire.RecordingUpload{Revision: 1, StartedAt: start, EndedAt: &ended, Duration: seconds, Language: "en",
		Device: recordingwire.DeviceLark, Title: "Weekly storage sync", Segments: segs, Complete: true,
		Kind: recordingwire.RecordingMeeting}, planted
}

// TestMinutesLongMeetingLive asks a real model (PERSONA_LIVE_AI, PERSONA_LIVE_RUNS times, default 1) for the minutes of
// liveLongMeeting and prints a row a run: whether the figures, the owner, the process change and the last minutes'
// decision and action are in them, and the minutes' span. A run missing one fails.
func TestMinutesLongMeetingLive(t *testing.T) {
	raw := os.Getenv("PERSONA_LIVE_AI")
	if raw == "" {
		t.Skip("PERSONA_LIVE_AI not set")
	}
	var cfg aiwire.Config
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	runs := 1
	if n, err := fmt.Sscan(os.Getenv("PERSONA_LIVE_RUNS"), &runs); n != 1 || err != nil {
		runs = 1
	}
	start := time.Date(2026, 11, 10, 19, 30, 0, 0, goldenZone)
	var rows []string
	for run := range runs {
		answers := &liveAnswers{Model: kb.NewModel(cfg)}
		e := goldenEngine(t, answers)
		e.Logf = func(format string, args ...any) { t.Logf("run %d: "+format, append([]any{run + 1}, args...)...) }
		u, _ := liveLongMeeting(start)
		putRecording(t, e, recID, u, start.Add(2*time.Hour))
		if n := e.WriteMinutes(context.Background(), 1); n != 1 {
			rows = append(rows, fmt.Sprintf("run %d: no minutes (the log above says why)", run+1))
			t.Errorf("run %d: no minutes", run+1)
			continue
		}
		m, err := e.Store.ReadMinutes(recID)
		if err != nil {
			t.Fatal(err)
		}
		misses := minutesMisses(m, u.Segments[440].Start)
		last := 0.0
		for _, p := range m.Points {
			last = max(last, p.At)
		}
		rows = append(rows, fmt.Sprintf("run %d: %d calls (%d merges), %d points to minute %.0f, %d decisions, %d actions; missing: %s",
			run+1, len(answers.answers), answers.merges, len(m.Points), last/60, len(m.Decisions), len(m.Actions), cmpOr(strings.Join(misses, ", "), "none")))
		if len(misses) > 0 {
			t.Errorf("run %d misses %s\n%s", run+1, strings.Join(misses, ", "), m.Markdown)
		}
	}
	t.Log("\n" + strings.Join(rows, "\n"))
}

// minutesMisses is what of liveLongMeeting's planted lines m lacks: the two figures, the owner, the process change,
// and the decision and action said from tail (seconds) on.
func minutesMisses(m *recordingwire.Minutes, tail float64) []string {
	var texts []string
	for _, p := range m.Points {
		texts = append(texts, p.Text+" "+p.Who)
	}
	for _, d := range m.Decisions {
		texts = append(texts, d.Text)
	}
	for _, a := range m.Actions {
		texts = append(texts, a.Who+" "+a.What+" "+a.By)
	}
	for _, o := range m.Open {
		texts = append(texts, o.Text)
	}
	has := func(words ...string) bool {
		return slices.ContainsFunc(texts, func(t string) bool {
			t = strings.ToLower(t)
			for _, w := range words {
				if !slices.ContainsFunc(strings.Split(w, "|"), func(alt string) bool { return strings.Contains(t, alt) }) {
					return false
				}
			}
			return true
		})
	}
	var misses []string
	for _, c := range []struct {
		name  string
		found bool
	}{
		{"45% CPU", has("45", "%|percent", "cpu")},
		{"2.5 ms", has("2.5", "ms|millisecond")},
		{"owner", has("ben", "end to end|end-to-end|owns|owner")},
		{"process change", has("data team", "themselves|directly|nobody|no one|no longer|without|instead")},
		{"tail decision", slices.ContainsFunc(m.Decisions, func(d recordingwire.MinutesPoint) bool {
			return d.At >= tail && strings.Contains(strings.ToLower(d.Text), "default index")
		})},
		{"tail action", slices.ContainsFunc(m.Actions, func(a recordingwire.MinutesAction) bool { return a.At >= tail && a.Who == "Cleo" })},
	} {
		if !c.found {
			misses = append(misses, c.name)
		}
	}
	return misses
}
