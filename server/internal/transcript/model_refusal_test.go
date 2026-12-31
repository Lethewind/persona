package transcript

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

const refusalFallbackLine = `{"type":"system","subtype":"model_refusal_fallback","trigger":"refusal","direction":"retry","scope":"session","originalModel":"primary-model","fallbackModel":"fallback-model","requestId":"synthetic-request","apiRefusalCategory":"synthetic-policy","apiRefusalExplanation":"Upstream refused the request","refusedUserMessageUuid":"synthetic-user","retractedMessageUuids":[]}`
const refusalErrorLine = `{"type":"assistant","isApiErrorMessage":true,"error":"model_not_found","apiErrorStatus":404,"message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"API Error: 404 fallback-model is not available"}]}}`

func TestClaudeStructuredRefusalOutcome(t *testing.T) {
	const (
		call    = `{"type":"assistant","uuid":"w","message":{"role":"assistant","model":"sample","content":[{"type":"tool_use","id":"c","name":"Write","input":{}}]}}`
		result  = `{"type":"user","uuid":"t","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":"ok"}]}}`
		notice  = `{"type":"system","uuid":"n","subtype":"model_refusal_no_fallback"}`
		stop    = `{"type":"assistant","uuid":"s","message":{"role":"assistant","model":"<synthetic>","stop_reason":"refusal","content":[]}}`
		details = `{"type":"assistant","uuid":"e","message":{"role":"assistant","model":"<synthetic>","stop_reason":"end_turn","stop_details":{"type":"refusal"},"content":[]}}`
		answer  = `{"type":"assistant","uuid":"a","message":{"role":"assistant","model":"fallback-model","stop_reason":"end_turn","content":[{"type":"text","text":"Done"}]}}`
	)
	for _, tc := range []struct {
		name               string
		lines              []string
		success, afterWork bool
	}{
		{"no fallback", []string{call, result, notice}, false, true},
		{"stop reason", []string{call, result, stop}, false, true},
		{"stop details", []string{call, result, details}, false, true},
		{"refusal text alone is not work", []string{strings.Replace(answer, "end_turn", "refusal", 1)}, false, false},
		{"unanswered fallback", []string{call, result, stop, refusalFallbackLine}, false, true},
		{"answered fallback", []string{call, result, stop, refusalFallbackLine, answer}, true, false},
		{"sidechain notice", []string{call, result, strings.Replace(notice, "{", `{"isSidechain":true,`, 1)}, true, false},
		{"sidechain stop", []string{call, result, strings.Replace(stop, "{", `{"isSidechain":true,`, 1)}, true, false},
		{"ordinary text", []string{strings.Replace(answer, "Done", "model_refusal_no_fallback", 1)}, true, false},
		{"unknown details", []string{strings.Replace(answer, `"content"`, `"stop_details":"refusal","content"`, 1)}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var m Meta
			seq := 0
			feed := func(line string) {
				seq++
				ParseLine(seq, []byte(line), &m)
			}
			feed(prompt("u", "Adjust a button"))
			for _, line := range tc.lines {
				feed(line)
			}
			if !m.TurnOpen || m.TurnClosed || m.TurnSucceeded() {
				t.Fatal("turn ended before the duration record")
			}
			feed(turnEndLine)
			if !m.TurnClosed || m.TurnSucceeded() != tc.success || m.TurnErrorAfterWork != tc.afterWork || m.TurnError != "" {
				t.Errorf("closed=%t success=%t afterWork=%t error=%q", m.TurnClosed, m.TurnSucceeded(), m.TurnErrorAfterWork, m.TurnError)
			}
			feed(prompt("u2", "Next task"))
			if m.TurnErrorAfterWork || m.TurnClosed {
				t.Error("previous outcome persisted after a new prompt")
			}
			feed(replyLine)
			feed(turnEndLine)
			if !m.TurnSucceeded() || m.TurnErrorAfterWork {
				t.Error("previous refusal affected the next completed turn")
			}
		})
	}
}

func TestTailSettleRestoresPendingRefusal(t *testing.T) {
	var m Meta
	var tail Tail
	tail.Rewound([]string{"r"})
	for i, line := range []string{
		prompt("u", "Adjust a button"), thinkingLine,
		`{"type":"system","uuid":"n","subtype":"model_refusal_no_fallback"}`,
		replyLine,
	} {
		tail.Line(&m, ParseLine(i+1, []byte(line), &m))
	}
	if !tail.Settle(&m) {
		t.Fatal("expected the answer to be rewound")
	}
	ParseLine(5, []byte(turnEndLine), &m)
	if !m.TurnClosed || m.TurnSucceeded() || !m.TurnErrorAfterWork {
		t.Error("a rewound answer cleared the visible refusal")
	}
}

func TestModelRefusalNoticeKeepsOriginalSignal(t *testing.T) {
	for _, subtype := range []string{"model_refusal_fallback", "model_refusal_no_fallback", "model_refusal_future"} {
		t.Run(subtype, func(t *testing.T) {
			line := strings.ReplaceAll(refusalFallbackLine, "model_refusal_fallback", subtype)
			var m Meta
			it := only(t, ParseLine(1, []byte(line), &m))
			want := proto.ModelRefusal{Subtype: subtype, OriginalModel: "primary-model", FallbackModel: "fallback-model",
				Category: "synthetic-policy", Scope: "session", Explanation: "Upstream refused the request", Raw: line}
			if it.Kind != proto.KindNotice || it.Role != "system" || it.Text != "Upstream refused the request" || it.ModelRefusal == nil || *it.ModelRefusal != want {
				t.Fatalf("notice lost refusal fields: %+v", it)
			}
			if (m.ModelFallback != nil) != (subtype == "model_refusal_fallback") {
				t.Fatalf("invented or lost fallback: %+v", m.ModelFallback)
			}
			if m.LastText != "" || !m.LastActivity.IsZero() || m.TurnOpen || m.TurnError != "" {
				t.Fatalf("a refusal notice became an answer or a failed turn: %+v", m)
			}
		})
	}
	for _, line := range []string{
		`{"type":"system","subtype":"model_refusal_fallback"}`,
		`{"type":"system","subtype":"model_refusal_future","apiRefusalCategory":{"unknown":true},"content":"Original refusal"}`,
	} {
		var m Meta
		it := only(t, ParseLine(1, []byte(line), &m))
		if it.Text == "" || it.Text == line || it.ModelRefusal.Raw != line || m.ModelFallback != nil {
			t.Fatalf("unknown or incomplete record was lost or became a fallback: %+v", it)
		}
	}
}

// The record's own fields and words reach clients; nothing else of the line does (#2528), however deep it is
// nested, from a notice or from the session's active fallback. The line stays for the node's own use (Raw).
func TestModelRefusalPublicProjection(t *testing.T) {
	const marker = "HIDDEN-MARKER-2528-transcript"
	line := `{"type":"system","subtype":"model_refusal_fallback","scope":"session","originalModel":"primary-model","fallbackModel":"fallback-model","apiRefusalCategory":"synthetic-policy","apiRefusalExplanation":"Upstream refused the request","content":"Synthetic refusal words, kept as written: <b>&</b>","requestId":"req-` + marker + `","syntheticHidden":{"nested":{"deeper":["` + marker + `"]}}}`
	var m Meta
	it := only(t, ParseLine(1, []byte(line), &m))
	want := proto.ModelRefusal{Subtype: "model_refusal_fallback", OriginalModel: "primary-model", FallbackModel: "fallback-model",
		Category: "synthetic-policy", Scope: "session", Explanation: "Upstream refused the request",
		Text: "Synthetic refusal words, kept as written: <b>&</b>", Raw: line}
	if it.ModelRefusal == nil || *it.ModelRefusal != want || it.Text != want.Text || m.ModelFallback == nil || *m.ModelFallback != want {
		t.Fatalf("projection %+v text %q fallback %+v", it.ModelRefusal, it.Text, m.ModelFallback)
	}
	for name, v := range map[string]any{"item": it, "fallback": m.ModelFallback} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte(marker)) || bytes.Contains(b, []byte("syntheticHidden")) || bytes.Contains(b, []byte(`"raw"`)) {
			t.Fatalf("%s carries the record's other fields: %s", name, b)
		}
		var back proto.ModelRefusal
		if name == "fallback" && (json.Unmarshal(b, &back) != nil || back.Text != want.Text || back.Category != want.Category) {
			t.Fatalf("%s lost the refusal's words: %s", name, b)
		}
	}
	// A structured content is not taken for the refusal's words.
	it = only(t, ParseLine(1, []byte(`{"type":"system","subtype":"model_refusal_future","content":{"x":"`+marker+`"}}`), &Meta{}))
	if b, _ := json.Marshal(it); bytes.Contains(b, []byte(marker)) || it.ModelRefusal.Text != "" {
		t.Fatalf("structured content leaked: %s", b)
	}
}

func TestModelRefusalFallbackLifetime(t *testing.T) {
	for _, tc := range []struct {
		name   string
		line   string
		active bool
	}{
		{"next prompt", `{"type":"user","message":{"role":"user","content":"Another sample"}}`, true},
		{"same model answer", `{"type":"assistant","message":{"role":"assistant","model":"fallback-model","content":[{"type":"text","text":"An answer"}]}}`, true},
		{"different model answer", `{"type":"assistant","message":{"role":"assistant","model":"primary-model","content":[{"type":"text","text":"An answer"}]}}`, false},
		{"model command rejected", `{"type":"system","subtype":"local_command","content":"<local-command-stderr>Model not found</local-command-stderr>"}`, true},
		{"model command unchanged", `{"type":"system","subtype":"local_command","content":"<local-command-stdout>Kept model as fallback-model</local-command-stdout>"}`, true},
		{"model command confirmed", `{"type":"system","subtype":"local_command","content":"<local-command-stdout>Set model to primary-model</local-command-stdout>"}`, false},
		{"older model command confirmed", `{"type":"user","message":{"role":"user","content":"<local-command-stdout>Set model to primary-model</local-command-stdout>"}}`, false},
		{"unrelated notice", `{"type":"system","subtype":"informational","content":"Sample notice"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var m Meta
			ParseLine(1, []byte(refusalFallbackLine), &m)
			ParseLine(2, []byte(refusalErrorLine), &m)
			ParseLine(3, []byte(tc.line), &m)
			if (m.ModelFallback != nil) != tc.active || !m.ModelFallbackObserved {
				t.Fatalf("fallback state %+v, observed %t", m.ModelFallback, m.ModelFallbackObserved)
			}
			ParseLine(4, []byte(refusalErrorLine), &m)
			if (m.TurnErrorCode == proto.TurnErrorModelFallbackUnavailable) != tc.active {
				t.Fatalf("wrong failure cause: %q", m.TurnErrorCode)
			}
		})
	}
	for _, scope := range []string{"turn", "request", "", "future"} {
		var m Meta
		ParseLine(1, []byte(strings.ReplaceAll(refusalFallbackLine, `"scope":"session"`, `"scope":"`+scope+`"`)), &m)
		ParseLine(2, []byte(refusalErrorLine), &m)
		if m.TurnErrorCode != proto.TurnErrorModelFallbackUnavailable {
			t.Fatalf("scope %q lost immediate fallback failure", scope)
		}
		m.ClaudeTurnStarted(false)
		if m.ModelFallback != nil || m.TurnErrorCode != "" {
			t.Fatalf("scope %q leaked to the next turn", scope)
		}
	}
}

func TestModelRefusalErrorRequiresSameSessionEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, line     string
		fallback, want bool
	}{
		{"no fallback", refusalErrorLine, false, false},
		{"model_not_found", strings.ReplaceAll(refusalErrorLine, `"apiErrorStatus":404,`, ""), true, true},
		{"structured 404", strings.ReplaceAll(refusalErrorLine, `"error":"model_not_found",`, ""), true, true},
		{"unrelated 404", strings.ReplaceAll(strings.ReplaceAll(refusalErrorLine, `"error":"model_not_found",`, ""), "fallback-model is not available", "The messages endpoint is not available"), true, false},
		{"other error", strings.ReplaceAll(strings.ReplaceAll(refusalErrorLine, "model_not_found", "server_error"), "404", "503"), true, false},
		{"quoted error", strings.ReplaceAll(refusalErrorLine, `"isApiErrorMessage":true`, `"isApiErrorMessage":false`), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var m Meta
			if tc.fallback {
				ParseLine(1, []byte(refusalFallbackLine), &m)
			}
			ParseLine(2, []byte(tc.line), &m)
			if (m.TurnErrorCode == proto.TurnErrorModelFallbackUnavailable) != tc.want {
				t.Fatalf("error code %q", m.TurnErrorCode)
			}
			if tc.want && (m.TurnErrorKind != proto.TurnErrorUser || m.TurnErrorResumes) {
				t.Fatalf("unavailable fallback is retryable: kind %q, resumes %t", m.TurnErrorKind, m.TurnErrorResumes)
			}
		})
	}
	var m Meta
	sidechain := strings.ReplaceAll(refusalFallbackLine, `"type":"system"`, `"type":"system","isSidechain":true`)
	if items := ParseLine(1, []byte(sidechain), &m); len(items) != 0 || m.ModelFallback != nil {
		t.Fatal("a subagent's fallback leaked into its parent")
	}
}

func TestModelRefusalFixtureLaterTurn(t *testing.T) {
	data, err := os.ReadFile("testdata/claude-refusal-fallback.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var m Meta
	for i, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		ParseLine(i+1, line, &m)
		if i == 5 && (m.TurnErrorCode != "" || m.ModelFallback == nil) {
			t.Fatal("a new prompt must clear the error but retain the session fallback")
		}
	}
	if m.TurnErrorCode != proto.TurnErrorModelFallbackUnavailable || m.ModelFallback == nil || m.Model != "primary-model" {
		t.Fatalf("later turn lost the fallback cause or changed the observed model: %+v", m)
	}
	encoded, err := json.Marshal(proto.Session{ModelFallback: m.ModelFallback, TurnErrorCode: m.TurnErrorCode})
	if err != nil || !bytes.Contains(encoded, []byte(`"model_fallback":`)) {
		t.Fatalf("session wire lost the fallback: %s, %v", encoded, err)
	}
}

func TestObserveModelFallbackMatchesFullParse(t *testing.T) {
	data, err := os.ReadFile("testdata/claude-refusal-fallback.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
	lines = append(lines,
		[]byte(`{"type":"api-request-blob","data":{"messages":[]}}`),
		[]byte(`{"type":"system","subtype":"turn_duration","durationMs":1000}`),
		[]byte(`{"type":"system","subtype":"local_command","content":"<local-command-stdout>Set model to primary-model</local-command-stdout>"}`),
		[]byte(refusalErrorLine))
	var full, observed Meta
	for n, line := range lines {
		ParseLine(n+1, line, &full)
		observed.ObserveModelFallback(line)
		if string(marshal(t, observed.ModelFallback)) != string(marshal(t, full.ModelFallback)) || observed.TurnErrorCode != full.TurnErrorCode {
			t.Fatalf("line %d: observed fallback %+v, error %q; full fallback %+v, error %q", n+1,
				observed.ModelFallback, observed.TurnErrorCode, full.ModelFallback, full.TurnErrorCode)
		}
		if observed.TurnErrorCode != "" && observed.TurnError != full.TurnError {
			t.Fatalf("line %d: error code no longer belongs to the full parser's error", n+1)
		}
		if observed.LastText != "" || observed.Turns != 0 {
			t.Fatal("fallback-only scan changed unrelated metadata")
		}
	}
}

// A refusal fallback is answered only by a real reply from its fallback model after the record (#24015); a newer
// refusal record starts unanswered again, and the marker-only scan agrees with the full parser.
func TestModelRefusalFallbackAnswered(t *testing.T) {
	const prompt = `{"type":"user","message":{"role":"user","content":"Another sample"}}`
	const synthetic = `{"type":"assistant","message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"Interrupted"}]}}`
	const fallbackReply = `{"type":"assistant","message":{"role":"assistant","model":"fallback-model","content":[{"type":"text","text":"An answer"}]}}`
	const turnEnd = `{"type":"system","subtype":"turn_duration","durationMs":1000}`
	answered := func(m *Meta) bool { return m.ModelFallback != nil && m.ModelFallback.FallbackAnswered }

	var full, observed Meta
	step := func(n int, line string, want bool) {
		t.Helper()
		ParseLine(n, []byte(line), &full)
		observed.ObserveModelFallback([]byte(line))
		if answered(&full) != want {
			t.Fatalf("line %d: answered = %v, want %v (%+v)", n, answered(&full), want, full.ModelFallback)
		}
		if string(marshal(t, observed.ModelFallback)) != string(marshal(t, full.ModelFallback)) {
			t.Fatalf("line %d: observed %+v, full %+v", n, observed.ModelFallback, full.ModelFallback)
		}
	}
	step(1, refusalFallbackLine, false)
	step(2, synthetic, false) // Claude Code's own line is no reply from the fallback model
	step(3, fallbackReply, true)
	step(4, turnEnd, true)
	step(5, prompt, true) // a session-scoped fallback outlasts the turn, and so does the evidence
	step(6, fallbackReply, true)
	step(7, refusalFallbackLine, false) // a newer refusal is pending again
	step(8, fallbackReply, true)

	// The answered value is a copy: a reader holding the unanswered one never sees it change.
	var m Meta
	ParseLine(1, []byte(refusalFallbackLine), &m)
	before := m.ModelFallback
	ParseLine(2, []byte(fallbackReply), &m)
	if before.FallbackAnswered || !m.ModelFallback.FallbackAnswered {
		t.Fatalf("answered changed the held value in place: before %+v, now %+v", before, m.ModelFallback)
	}
}
