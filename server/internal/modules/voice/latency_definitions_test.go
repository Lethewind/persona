package voice

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// The latency and route definitions of docs/assistant/voice.md 4.21 (#38006), pinned on the offline synthetic
// timelines in testdata/latency_timelines.json before the extension reports them: a reference reading of each
// interval's start and stop, the route proxy and nearest-rank percentiles. The fixture holds only times, event kinds,
// failure codes and run states, never words, arguments or ids.

type latencyEvent struct {
	At      int    `json:"at"`
	Kind    string `json:"kind"`
	Playing bool   `json:"playing"`
	Code    string `json:"code"`
	State   string `json:"state"`
}

type latencyWant struct {
	Pause    []int `json:"pause_to_first_audio"`
	Barge    []int `json:"barge_in_to_clear"`
	Tool     []int `json:"tool_round_trip"`
	Useful   []int `json:"first_useful_result"`
	Routes   int   `json:"routes"`
	RoutesOK int   `json:"routes_ok"`
}

type latencyAggregate struct {
	Samples int `json:"samples"`
	P50     int `json:"p50_ms"`
	P95     int `json:"p95_ms"`
}

// referenceLatency reads one timeline by the definitions: pause to first audio (last voiced frame while no model
// speech played → first reply audio after it, within 30 s), barge-in to clear (first voiced frame of a stretch over
// playing speech → the clear, the stretch's last voice within bargeConfirm, a gap over bargeGap ending it), tool round
// trip (hub tool call → its result), first useful result (the pause before a route → its first tool result without a
// code or its handover's first agent answer, one per pause) and routes (ok: a tool without a code, a handover run not
// refused, failed or unknown; an undeclared tool call never).
func referenceLatency(events []latencyEvent) latencyWant {
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	var got latencyWant
	pause, onset, over, called, usefulFrom, handoverFrom := -1, -1, -1, -1, -1, -1
	awaitAudio := false
	useful := func(from, at int) {
		if from > usefulFrom && from >= 0 && ms(at-from) <= 10*time.Minute {
			usefulFrom = from
			got.Useful = append(got.Useful, at-from)
		}
	}
	for _, e := range events {
		switch e.Kind {
		case "voice":
			if !e.Playing {
				pause, awaitAudio = e.At, true
				continue
			}
			if onset < 0 {
				onset = e.At
			}
			over = e.At
		case "silence":
			if onset >= 0 && ms(e.At-over) > bargeGap {
				onset = -1
			}
		case "audio_out":
			if awaitAudio && ms(e.At-pause) <= 30*time.Second {
				got.Pause = append(got.Pause, e.At-pause)
			}
			awaitAudio = false
		case "clear":
			if onset >= 0 && ms(e.At-over) <= bargeConfirm {
				got.Barge = append(got.Barge, e.At-onset)
			}
			onset = -1
		case "tool_call":
			called = e.At
		case "tool_result":
			got.Tool = append(got.Tool, e.At-called)
			if got.Routes++; e.Code == "" {
				got.RoutesOK++
				useful(pause, e.At)
			}
		case "undeclared_call":
			got.Routes++
		case "handover":
			handoverFrom = pause
		case "agent_answer":
			useful(handoverFrom, e.At)
		case "run_end":
			if got.Routes++; !slices.Contains([]string{runRefused, runFailed, runUnknown}, e.State) {
				got.RoutesOK++
			}
		}
	}
	return got
}

// nearestRank is the nearest-rank p50 and p95 of samples (nonempty), as #34873 computes them.
func nearestRank(samples []int) (int, int) {
	s, n := slices.Sorted(slices.Values(samples)), len(samples)
	return s[(50*n-1)/100], s[(95*n-1)/100]
}

func TestLatencyDefinitionsOnSyntheticTimelines(t *testing.T) {
	b, err := os.ReadFile("testdata/latency_timelines.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, words := range []string{"text", "task", "args", "arguments", "query", "machine", "session_id", "call_id"} {
		if strings.Contains(string(b), `"`+words+`"`) {
			t.Fatalf("the fixture has a content or id field %q", words)
		}
	}
	var fx struct {
		Calls []struct {
			Name   string         `json:"name"`
			Events []latencyEvent `json:"events"`
			Want   latencyWant    `json:"want"`
		} `json:"calls"`
		Aggregate map[string]json.RawMessage `json:"aggregate"`
	}
	if err := json.Unmarshal(b, &fx); err != nil {
		t.Fatal(err)
	}
	var all latencyWant
	for _, c := range fx.Calls {
		got := referenceLatency(c.Events)
		for _, pair := range [][2][]int{{got.Pause, c.Want.Pause}, {got.Barge, c.Want.Barge}, {got.Tool, c.Want.Tool}, {got.Useful, c.Want.Useful}} {
			if !slices.Equal(pair[0], pair[1]) && len(pair[0])+len(pair[1]) > 0 {
				t.Errorf("%s: samples %v, want %v", c.Name, pair[0], pair[1])
			}
		}
		if got.Routes != c.Want.Routes || got.RoutesOK != c.Want.RoutesOK {
			t.Errorf("%s: routes %d ok %d, want %d ok %d", c.Name, got.Routes, got.RoutesOK, c.Want.Routes, c.Want.RoutesOK)
		}
		all.Pause, all.Barge = append(all.Pause, got.Pause...), append(all.Barge, got.Barge...)
		all.Tool, all.Useful = append(all.Tool, got.Tool...), append(all.Useful, got.Useful...)
		all.Routes, all.RoutesOK = all.Routes+got.Routes, all.RoutesOK+got.RoutesOK
	}
	for name, samples := range map[string][]int{"pause_to_first_audio": all.Pause, "barge_in_to_clear": all.Barge,
		"tool_round_trip": all.Tool, "first_useful_result": all.Useful} {
		var want latencyAggregate
		if err := json.Unmarshal(fx.Aggregate[name], &want); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		p50, p95 := nearestRank(samples)
		if len(samples) != want.Samples || p50 != want.P50 || p95 != want.P95 {
			t.Errorf("%s: n %d p50 %d p95 %d, want %+v", name, len(samples), p50, p95, want)
		}
	}
	var routes, ok int
	_ = json.Unmarshal(fx.Aggregate["routes"], &routes)
	_ = json.Unmarshal(fx.Aggregate["routes_ok"], &ok)
	if all.Routes != routes || all.RoutesOK != ok {
		t.Errorf("aggregate routes %d ok %d, want %d ok %d", all.Routes, all.RoutesOK, routes, ok)
	}
}

func TestLatencyNearestRank(t *testing.T) {
	var samples []int
	for i := 100; i > 0; i-- {
		samples = append(samples, i)
	}
	if p50, p95 := nearestRank(samples); p50 != 50 || p95 != 95 {
		t.Fatalf("p50 %d p95 %d", p50, p95)
	}
	if p50, p95 := nearestRank([]int{7}); p50 != 7 || p95 != 7 {
		t.Fatalf("one sample: p50 %d p95 %d", p50, p95)
	}
}
