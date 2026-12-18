package protectedapps

import (
	"encoding/json"
	"slices"
	"testing"
)

// Observe the candidates passed to the matcher using only ordinary words.
func TestInputReviewResetCandidates(t *testing.T) {
	for _, tc := range []struct {
		name, reset string
		want        []string
	}{
		{"unknown", `{"pid":99,"key":"ctrl+u"}`, []string{"alphabet", "bet"}},
		{"snapshot", `{"element_token":"sabc:2","keys":["ctrl","c"]}`, []string{"alphabet", "bet"}},
		{"terminal", `{"app":"Terminal","key":"ctrl+u"}`, []string{"bet"}},
		{"document", `{"app":"Notes","key":"ctrl+u"}`, []string{"alphabet"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewInputGuard()
			call := func(tool, data string) {
				t.Helper()
				if v := g.CheckCall("test", "one", tool, json.RawMessage(data), nil); v.Why != "" {
					t.Fatal(v.Why)
				}
			}
			call("type_text", `{"app":"Terminal","text":"alpha"}`)
			call("hotkey", tc.reset)
			call("press_key", `{"app":"Terminal","key":"b"}`)
			call("type_text", `{"app":"Terminal","text":"e"}`)
			call("press_key", `{"app":"Notes","key":"z"}`)
			got := updateShellBufferKey(g.sessions["one"].clone(), "t")
			if !slices.Equal(got, tc.want) {
				t.Fatalf("candidates = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestInputReviewResetBatch(t *testing.T) {
	g := NewInputGuard()
	batch := json.RawMessage(`{"steps":[
		{"type_text":{"app":"Terminal","text":"a"}},
		{"hotkey":{"pid":99,"key":"ctrl+u"}},
		{"type_text":{"app":"Terminal","text":"b"}},
		{"hotkey":{"pid":99,"key":"ctrl+u"}},
		{"press_key":{"app":"Terminal","key":"c"}}]}`)
	if v := g.CheckCall("test", "one", "run_steps", batch, nil); v.Why != "" {
		t.Fatal(v.Why)
	}
	if v := g.CheckCallDryRun("test", "one", "hotkey", json.RawMessage(`{"app":"Terminal","key":"ctrl+u"}`), nil); v.Why != "" {
		t.Fatal(v.Why)
	}
	if v := g.CheckCall("test", "two", "type_text", json.RawMessage(`{"app":"Terminal","text":"o"}`), nil); v.Why != "" {
		t.Fatal(v.Why)
	}
	for session, want := range map[string][]string{"one": {"abcd", "bcd", "cd"}, "two": {"od"}} {
		if got := updateShellBufferText(g.sessions[session].clone(), "d"); !slices.Equal(got, want) {
			t.Errorf("%s candidates = %q, want %q", session, got, want)
		}
	}
}

func TestInputReviewResetLimit(t *testing.T) {
	g := NewInputGuard()
	reset := json.RawMessage(`{"pid":99,"key":"ctrl+u"}`)
	text := json.RawMessage(`{"app":"Terminal","text":"a"}`)
	for i := 1; i < maxShellBuffers; i++ {
		if v := g.CheckCall("test", "one", "type_text", text, nil); v.Why != "" {
			t.Fatal(v.Why)
		}
		for range 2 {
			if v := g.CheckCall("test", "one", "hotkey", reset, nil); v.Why != "" {
				t.Fatal(v.Why)
			}
		}
		if n := len(g.sessions["one"].buffers); n != i+1 {
			t.Fatalf("repeated reset left %d histories, want %d", n, i+1)
		}
	}
	before := g.sessions["one"].clone()
	batch := json.RawMessage(`{"steps":[{"type_text":{"app":"Terminal","text":"b"}},{"hotkey":{"pid":99,"key":"ctrl+u"}}]}`)
	if v := g.CheckCall("test", "one", "run_steps", batch, nil); v.Rule != "input_guard_ambiguous_reset" {
		t.Fatalf("unexpected verdict: %+v", v)
	}
	if !slices.EqualFunc(g.sessions["one"].buffers, before.buffers, shellBuffer.equal) {
		t.Fatal("refused batch changed committed history")
	}
	if v := g.CheckCall("test", "one", "hotkey", json.RawMessage(`{"app":"Terminal","key":"ctrl+u"}`), nil); v.Why != "" {
		t.Fatal(v.Why)
	}
	if got := updateShellBufferText(g.sessions["one"].clone(), "word"); !slices.Equal(got, []string{"word"}) {
		t.Fatalf("confirmed reset left %q", got)
	}
}

func TestInputReviewResetBoundaries(t *testing.T) {
	s := &safetySessionState{buffers: []shellBuffer{{
		continuationPrefix: "blue ", currentLine: "bird",
		shellVars:     map[string]string{"color": "blue"},
		stagedScripts: map[string]string{"note": "green"},
	}}}
	if !s.resetLine(true) || len(s.buffers) != 2 {
		t.Fatal("expected both histories")
	}
	if got := updateShellBufferKey(s, "enter"); !slices.Equal(got, []string{"blue bird"}) {
		t.Fatalf("completed lines = %q", got)
	}
	if !s.resetLine(false) || len(s.buffers) != 2 {
		t.Fatal("a known reset erased distinct completed histories")
	}
	s.buffers[1].shellVars["color"] = "red"
	s.buffers[1].stagedScripts["note"] = "yellow"
	c := s.clone()
	c.buffers[0].recentLines[0] = "orange"
	c.buffers[0].shellVars["color"] = "orange"
	c.buffers[0].stagedScripts["note"] = "orange"
	b := s.buffers[0]
	if b.recentLines[0] != "blue bird" || b.shellVars["color"] != "blue" || b.stagedScripts["note"] != "green" {
		t.Fatal("a branch or tentative call modified another history")
	}
}
