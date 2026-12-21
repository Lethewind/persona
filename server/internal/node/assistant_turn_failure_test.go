//go:build !node_shard || node_assistant

package node

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// #4669: a Claude assistant turn that failed is the session's turn error, so the apps show it failed and the push
// says so: a result flagged is_error, or one whose whole answer is an auth error line. A reply, an interrupt and a
// new turn are not.
func TestAssistantTurnFailureFromResult(t *testing.T) {
	cases := []struct {
		name, line, text, kind string
	}{
		{"auth error flagged is_error", `{"type":"result","subtype":"success","is_error":true,"result":"Invalid API key · Fix external API key"}`,
			"Invalid API key · Fix external API key", proto.TurnErrorUser},
		{"auth error only, not flagged", `{"type":"result","subtype":"success","is_error":false,"result":"Invalid API key · Fix external API key"}`,
			"Invalid API key · Fix external API key", proto.TurnErrorUser},
		{"upstream error flagged is_error", `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 401 bad credentials sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAAAAAA"}`,
			"API Error: 401", ""},
		{"request too large flagged is_error", `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"Request too large (max 32MB). Accumulated images and attachments in the conversation pushed the request over the limit."}`,
			"Request too large (max 32MB).", proto.TurnErrorUser},
		{"request too large unflagged", `{"type":"result","subtype":"success","is_error":false,"result":"Request too large (max 32MB). Accumulated images and attachments in the conversation pushed the request over the limit."}`,
			"Request too large (max 32MB).", proto.TurnErrorUser},
		{"image removed error", `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: an image in the conversation could not be processed and was removed. Please try again."}`,
			"API Error: an image in the conversation could not be processed and was removed.", proto.TurnErrorUser},
		{"many-image dimension error", `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 400 At least one of the image dimensions exceed max allowed size for many-image requests: 2000 pixels"}`,
			"API Error: 400 At least one of the image dimensions exceed max allowed size for many-image requests: 2000 pixels", proto.TurnErrorUser},
		{"an ordinary reply", `{"type":"result","subtype":"success","is_error":false,"result":"Done: the build passes."}`, "", ""},
		{"a reply mentioning request too large", `{"type":"result","subtype":"success","is_error":false,"result":"I investigated the Request too large error and reduced the image sizes."}`, "", ""},
		{"a reply that talks about a key", `{"type":"result","subtype":"success","is_error":false,"result":"I rotated the invalid API key.\nThe deploy works again."}`, "", ""},
		{"an interrupt", `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"[Request interrupted by user]"}`, "", ""},
		{"is_error with no words", `{"type":"result","subtype":"error_during_execution","is_error":true,"result":""}`, "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			n := assistantNode(t)
			p := &assistantProc{id: "11111111-2222-3333-4444-555555555555", busy: true}
			n.readAssistant(p, strings.NewReader(`{"type":"stream_event","event":{"type":"message_start"}}`+"\n"+c.line+"\n"))
			p.mu.Lock()
			text, kind := p.turnError, p.turnErrorKind
			p.mu.Unlock()
			if c.text == "" {
				if text != "" {
					t.Fatalf("turn error = %q, want none", text)
				}
				return
			}
			if !strings.HasPrefix(text, c.text) || kind != c.kind {
				t.Fatalf("turn error = %q (%q), want %q… (%q)", text, kind, c.text, c.kind)
			}
			if strings.Contains(text, "sk-ant-") {
				t.Fatalf("turn error keeps a key: %q", text)
			}
			// The next turn starts clean.
			n.readAssistant(p, strings.NewReader(`{"type":"stream_event","event":{"type":"message_start"}}`+"\n"))
			p.mu.Lock()
			defer p.mu.Unlock()
			if p.turnError != "" {
				t.Fatalf("a new turn kept the last one's error %q", p.turnError)
			}
		})
	}
}

func TestAssistantUnexpectedExitErrorLifecycle(t *testing.T) {
	t.Run("unexpected busy exit with stderr surfaces and clears on new turn or reply", func(t *testing.T) {
		n := assistantNode(t)
		done := make(chan struct{})
		close(done)
		p := &assistantProc{
			id:         "11111111-2222-3333-4444-555555555555",
			busy:       true,
			stderrDone: done,
			stderrTail: []string{"fatal error: out of memory"},
		}
		n.recordAssistantExitError(p.id, p, errors.New("exit status 137"))

		s := proto.Session{SessionID: p.id, Status: proto.StatusIdle}
		n.decorate(&s)
		if !strings.Contains(s.TurnError, "fatal error: out of memory") || s.TurnErrorKind != "" {
			t.Fatalf("unexpected exit decorate = %q (%q)", s.TurnError, s.TurnErrorKind)
		}

		working := proto.Session{SessionID: p.id, Status: proto.StatusWorking}
		n.decorate(&working)
		if working.TurnError != "" {
			t.Fatalf("working session kept exit error: %q", working.TurnError)
		}
		after := proto.Session{SessionID: p.id, Status: proto.StatusIdle}
		n.decorate(&after)
		if after.TurnError != "" {
			t.Fatalf("exit error survived working state: %q", after.TurnError)
		}
	})

	t.Run("auth error stderr tail sets user turn error kind", func(t *testing.T) {
		n := assistantNode(t)
		p := &assistantProc{
			id:         "77777777-2222-3333-4444-555555555555",
			busy:       true,
			stderrTail: []string{"Invalid API key · Fix external API key"},
		}
		n.recordAssistantExitError(p.id, p, errors.New("exit status 1"))
		s := proto.Session{SessionID: p.id, Status: proto.StatusIdle}
		n.decorate(&s)
		if !strings.Contains(s.TurnError, "Invalid API key") || s.TurnErrorKind != proto.TurnErrorUser {
			t.Fatalf("auth stderr exit = %q (%q)", s.TurnError, s.TurnErrorKind)
		}
	})

	t.Run("unreadable stdout sets user turn error", func(t *testing.T) {
		n := assistantNode(t)
		p := &assistantProc{id: "22222222-2222-3333-4444-555555555555", busy: true}
		p.stopped.Store(true)
		p.unreadErr = errors.New("bufio.Scanner: token too long https://gateway.example.com/secret?token=abc")
		n.recordAssistantExitError(p.id, p, nil)

		s := proto.Session{SessionID: p.id, Status: proto.StatusIdle}
		n.decorate(&s)
		if !strings.Contains(s.TurnError, "unreadable output") || s.TurnErrorKind != proto.TurnErrorUser {
			t.Fatalf("unread exit = %q (%q)", s.TurnError, s.TurnErrorKind)
		}
		if strings.Contains(s.TurnError, "gateway.example.com") {
			t.Fatalf("unread exit leaked URL: %q", s.TurnError)
		}
	})

	t.Run("newer transcript reply clears retained exit error", func(t *testing.T) {
		n := assistantNode(t)
		for _, initialRev := range []int64{0, 100} {
			id := fmt.Sprintf("33333333-2222-3333-4444-%012d", initialRev)
			n.mu.Lock()
			if n.exitErrors == nil {
				n.exitErrors = map[string]assistantExitError{}
			}
			n.exitErrors[id] = assistantExitError{text: "Assistant process exited unexpectedly", kind: proto.TurnErrorTransient, rev: initialRev, lastText: "old"}
			n.mu.Unlock()
			s := proto.Session{SessionID: id, Status: proto.StatusIdle, Rev: initialRev + 40, LastText: "new reply"}
			n.decorate(&s)
			if s.TurnError != "" {
				t.Fatalf("initialRev=%d: newer reply did not clear exit error: %q", initialRev, s.TurnError)
			}
		}
	})

	t.Run("normal idle exit or intentional stop leaves no error", func(t *testing.T) {
		n := assistantNode(t)
		idle := &assistantProc{id: "44444444-2222-3333-4444-555555555555", busy: false}
		n.recordAssistantExitError(idle.id, idle, errors.New("exit status 1"))

		stopped := &assistantProc{id: "55555555-2222-3333-4444-555555555555", busy: true}
		stopped.stopped.Store(true)
		n.recordAssistantExitError(stopped.id, stopped, errors.New("signal: killed"))

		reasoned := &assistantProc{id: "66666666-2222-3333-4444-555555555555", busy: true, stopReason: "start_timeout"}
		n.recordAssistantExitError(reasoned.id, reasoned, errors.New("signal: killed"))

		interrupted := &assistantProc{id: "88888888-2222-3333-4444-555555555555", busy: true, turnInterrupted: true}
		n.recordAssistantExitError(interrupted.id, interrupted, errors.New("exit status 1"))

		replaced := &assistantProc{id: "99999999-2222-3333-4444-555555555555", busy: true}
		n.mu.Lock()
		n.processes.Register(replaced.id, "", &assistantProc{id: replaced.id})
		n.mu.Unlock()
		n.recordAssistantExitError(replaced.id, replaced, errors.New("exit status 1"))

		for _, id := range []string{idle.id, stopped.id, reasoned.id, interrupted.id, replaced.id} {
			s := proto.Session{SessionID: id, Status: proto.StatusIdle}
			n.decorate(&s)
			if s.TurnError != "" {
				t.Fatalf("session %s unexpectedly got exit error: %q", id, s.TurnError)
			}
		}
	})

	t.Run("task execution offline exit classifies transient failure as user", func(t *testing.T) {
		n := assistantNode(t)
		id := "aaaaaaaa-2222-3333-4444-555555555555"
		n.state.put(id, sessionState{Cwd: "/tmp/task", Launcher: "claude", TaskExecution: true})
		p := &assistantProc{
			id:         id,
			busy:       true,
			stderrTail: []string{"503 Service Unavailable"},
		}
		n.recordAssistantExitError(id, p, errors.New("exit status 1"))
		s := proto.Session{SessionID: id, Status: proto.StatusOffline}
		n.decorate(&s)
		if !strings.Contains(s.TurnError, "503 Service Unavailable") || s.TurnErrorKind != proto.TurnErrorUser {
			t.Fatalf("task execution offline decorate = %q (%q)", s.TurnError, s.TurnErrorKind)
		}
	})

	t.Run("context overflow stderr tail sets user turn error kind", func(t *testing.T) {
		n := assistantNode(t)
		id := "77777777-2222-3333-4444-555555555556"
		p := &assistantProc{
			id:         id,
			busy:       true,
			stderrTail: []string{overflowFixtureText},
		}
		n.recordAssistantExitError(id, p, errors.New("exit status 1"))
		s := proto.Session{SessionID: id, Status: proto.StatusIdle}
		n.decorate(&s)
		if !strings.Contains(s.TurnError, "1202961") || s.TurnErrorKind != proto.TurnErrorUser {
			t.Fatalf("context stderr exit decorate = %q (%q)", s.TurnError, s.TurnErrorKind)
		}
	})
}

// #24951: claudeTurnFailure classifies context-overflow wording as TurnErrorUser exactly like the image-limit
// class (same non-retry semantics), while 500/429/command-too-long/output-token text keeps no wording-derived kind
// and an auth line is still the user's to fix via the auth words.
func TestAssistantTurnFailureContextOverflow(t *testing.T) {
	for _, tc := range []struct {
		name     string
		result   string
		wantKind string
	}{
		{"classic line", "Prompt is too long", proto.TurnErrorUser},
		{"classic line capitalized with suffix", "Prompt is too long · automatic compaction failed", proto.TurnErrorUser},
		{"numeric gateway fixture", "API Error: 400 " + overflowFixtureText, proto.TurnErrorUser},
		{"numeric gateway raw", overflowFixtureText, proto.TurnErrorUser},
		{"context code", "context_length_exceeded", proto.TurnErrorUser},
		{"maximum context length", "maximum context length is 200000 tokens", proto.TurnErrorUser},
		{"context window exceeded", "context window exceeded by the request", proto.TurnErrorUser},
		{"auth still user", "Invalid API key · Fix external API key", proto.TurnErrorUser},
		{"500 no wording kind", "API Error: 500 internal server error", ""},
		{"429 no wording kind", "API Error: 429 Too Many Requests", ""},
		{"command too long no kind", "command too long", ""},
		{"line too long no kind", "line too long", ""},
		{"output token limit no kind", "API Error: 400 max_tokens 1000000 exceeds the maximum output token limit of 64000", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, kind := claudeTurnFailure(true, tc.result, nil)
			if text == "" {
				t.Fatal("expected the failed turn's text to be retained")
			}
			if kind != tc.wantKind {
				t.Fatalf("claudeTurnFailure(%q) kind = %q, want %q", tc.result, kind, tc.wantKind)
			}
		})
	}
}

// A normal one-line reply that merely starts with the canonical marker's words ("Prompt is too long means …")
// is an answer, not a failed turn: with no is_error flag the result gate must reject it via the strict anchored
// CutOff/ErrorOnlyText matcher, so the server never writes turn_error for it and the web adds no error card (#24951).
func TestAssistantTurnFailurePromptTooLongProseIsAnAnswer(t *testing.T) {
	prose := "Prompt is too long means your request exceeds the model window."
	if text, kind := claudeTurnFailure(false, prose, nil); text != "" || kind != "" {
		t.Fatalf("the explanatory sentence was classified as a turn failure: text=%q kind=%q", text, kind)
	}
	// The canonical bare marker and the full compaction-failed suffix still fail the turn even without is_error.
	for _, result := range []string{
		"Prompt is too long",
		"Prompt is too long · automatic compaction failed: no assistant message in summarization response",
	} {
		text, kind := claudeTurnFailure(false, result, nil)
		if text == "" || kind != proto.TurnErrorUser {
			t.Fatalf("canonical marker %q: text=%q kind=%q, want a user turn error", result, text, kind)
		}
	}
}

// The Antigravity pane classifier mirrors the Claude node classification: context overflow is a user error, while
// a 503 stays transient.
func TestClassifyAgyTurnErrorKindContextTooLong(t *testing.T) {
	if got := classifyAgyTurnErrorKind(overflowFixtureText); got != proto.TurnErrorUser {
		t.Fatalf("agy context overflow kind = %q, want %q", got, proto.TurnErrorUser)
	}
	if got := classifyAgyTurnErrorKind("Prompt is too long"); got != proto.TurnErrorUser {
		t.Fatalf("agy classic too-long kind = %q, want %q", got, proto.TurnErrorUser)
	}
	if got := classifyAgyTurnErrorKind("API Error: 503 Service Unavailable"); got != proto.TurnErrorTransient {
		t.Fatalf("agy 503 kind = %q, want %q", got, proto.TurnErrorTransient)
	}
	if got := classifyAgyTurnErrorKind("command too long"); got != "" {
		t.Fatalf("agy command too long kind = %q, want empty", got)
	}
}
