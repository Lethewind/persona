package rollout

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/integrations/codex-sdk-go/internal/jsonline"
)

const sampleRollout = `{"timestamp":"2026-01-01T00:00:00.725Z","ordinal":0,"type":"session_meta","payload":{"id":"11111111-1111-4111-8111-111111111111","cwd":"/work/demo","cli_version":"0.163.0","originator":"codex"}}
{"timestamp":"2026-01-01T00:00:01Z","type":"turn_context","payload":{"model":"gpt-5-codex","approval_policy":"on-request","effort":"high","sandbox_policy":{"type":"workspace-write"}}}
{"timestamp":"2026-01-01T00:00:02Z","type":"response_item","payload":{"type":"message","id":"msg_user","role":"user","content":[{"type":"input_text","text":"run the tests"}]}}
{"timestamp":"2026-01-01T00:00:03Z","type":"response_item","payload":{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"I will run them"}]}}
{"timestamp":"2026-01-01T00:00:04Z","type":"response_item","payload":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"shell","arguments":"{\"command\":\"go test ./...\"}"}}
{"timestamp":"2026-01-01T00:00:05Z","type":"response_item","payload":{"type":"function_call_output","id":"fco_1","call_id":"call_1","output":[{"type":"input_text","text":"ok"}]}}
{"timestamp":"2026-01-01T00:00:06Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"cached_input_tokens":20,"cache_write_input_tokens":0,"output_tokens":10,"reasoning_output_tokens":4,"total_tokens":110},"last_token_usage":{"input_tokens":100,"cached_input_tokens":20,"output_tokens":10,"reasoning_output_tokens":4,"total_tokens":110},"model_context_window":200000}}}
{"timestamp":"2026-01-01T00:00:07Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-1","last_agent_message":"All green"}}
`

func writeRollout(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "rollout-test.jsonl")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReadAllDecodesTypedEvents(t *testing.T) {
	path := writeRollout(t, sampleRollout)
	events, err := ReadAll(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 8 {
		t.Fatalf("events = %d, want 8", len(events))
	}

	meta := events[0]
	if meta.Type != TypeSessionMeta || meta.Session == nil {
		t.Fatalf("meta not decoded: %+v", meta)
	}
	if meta.Session.ID != "11111111-1111-4111-8111-111111111111" || meta.Session.Cwd != "/work/demo" {
		t.Fatalf("session = %+v", meta.Session)
	}
	if meta.Session.CLIVersion != "0.163.0" {
		t.Fatalf("cli version = %q", meta.Session.CLIVersion)
	}
	if !meta.Timestamp.Equal(meta.Session.Timestamp) && meta.Timestamp.IsZero() {
		t.Fatal("envelope timestamp missing")
	}

	ctx := events[1]
	if ctx.Context == nil || ctx.Context.Model != "gpt-5-codex" || ctx.Context.Effort != "high" {
		t.Fatalf("context = %+v", ctx.Context)
	}
	if ctx.Context.SandboxPolicy == nil || ctx.Context.SandboxPolicy.Type != "workspace-write" {
		t.Fatalf("sandbox = %+v", ctx.Context.SandboxPolicy)
	}

	user := events[2]
	if user.Item == nil || user.Item.Role != "user" || user.Item.TextContent() != "run the tests" {
		t.Fatalf("user item = %+v", user.Item)
	}
	reasoning := events[3]
	if reasoning.Item == nil || len(reasoning.Item.SummaryText) != 1 || reasoning.Item.SummaryText[0] != "I will run them" {
		t.Fatalf("reasoning = %+v", reasoning.Item)
	}
	call := events[4]
	if call.Item.Name != "shell" || call.Item.CallID != "call_1" || string(call.Item.Arguments) == "" {
		t.Fatalf("call = %+v", call.Item)
	}
	out := events[5]
	if out.Item.CallID != "call_1" {
		t.Fatalf("output call id = %q", out.Item.CallID)
	}

	tc := events[6]
	if tc.Message == nil || tc.Message.Info == nil {
		t.Fatalf("token count = %+v", tc.Message)
	}
	if tc.Message.Info.Total.Total != 110 || tc.Message.Info.Total.Fresh() != 80 {
		t.Fatalf("counts = %+v fresh=%d", tc.Message.Info.Total, tc.Message.Info.Total.Fresh())
	}

	done := events[7]
	if done.Message == nil || done.Message.LastAgentMessage != "All green" || done.Message.Type != PayloadTaskComplete {
		t.Fatalf("task complete = %+v", done.Message)
	}
}

func TestOffsetsAreLineStartsAndResumable(t *testing.T) {
	path := writeRollout(t, sampleRollout)
	r, err := NewReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	var offsets []int64
	for {
		ev, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		offsets = append(offsets, ev.Offset)
	}
	if len(offsets) != 8 {
		t.Fatalf("got %d events", len(offsets))
	}

	// Resume from the offset of event 3 and read the rest.
	r2, err := NewReaderAt(path, offsets[3])
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Close()
	ev, err := r2.Next()
	if err != nil {
		t.Fatal(err)
	}
	if ev.Offset != offsets[3] || ev.Item == nil || ev.Item.Type != PayloadReasoning {
		t.Fatalf("resume event offset=%d type=%q", ev.Offset, ev.PayloadType)
	}
}

func TestIncrementalTailHandlesHalfLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "live.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	r, err := NewReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	if _, err := f.WriteString(`{"type":"session_meta","payload":{"id":"a"}}` + "\n"); err != nil {
		t.Fatal(err)
	}
	ev, err := r.Next()
	if err != nil || ev.PayloadType != "" && ev.Type != TypeSessionMeta {
		t.Fatalf("first ev=%+v err=%v", ev, err)
	}

	// Partial second line.
	if _, err := f.WriteString(`{"type":"event_msg","payload":{"type":"agent_message","message":"hel`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Next(); !errors.Is(err, jsonline.ErrPartialLine) {
		t.Fatalf("want partial error, got %v", err)
	}
	if r.PartialLine() == nil {
		t.Fatal("expected buffered partial line")
	}
	cursor := r.Cursor()
	if cursor.Offset != int64(len(`{"type":"session_meta","payload":{"id":"a"}}`)+1) {
		t.Fatalf("cursor = %d", cursor.Offset)
	}

	// Complete the line.
	if _, err := f.WriteString(`lo"}}` + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	ev, err = r.Next()
	if err != nil {
		t.Fatalf("after flush: %v", err)
	}
	if ev.Message == nil || ev.Message.Message != "hello" {
		t.Fatalf("completed event = %+v", ev.Message)
	}
}

func TestMalformedLineReportedButScanContinues(t *testing.T) {
	content := "not json\n" + sampleRollout
	path := writeRollout(t, content)
	r, err := NewReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err := r.Next(); !errors.Is(err, ErrMalformedLine) {
		t.Fatalf("malformed err = %v", err)
	}
	ev, err := r.Next()
	if err != nil {
		t.Fatalf("line after malformed: %v", err)
	}
	if ev.Type != TypeSessionMeta {
		t.Fatalf("next type = %q", ev.Type)
	}
}

func TestDecodeUnknownPayloadKeepsRaw(t *testing.T) {
	line := []byte(`{"timestamp":"2026-01-01T00:00:00Z","type":"future_type","payload":{"newThing":[1,2,3]}}`)
	ev, err := Decode(line, 0)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Type != "future_type" || string(ev.Payload) == "" {
		t.Fatalf("event = %+v", ev)
	}
	var raw map[string]any
	if err := json.Unmarshal(ev.Payload, &raw); err != nil || raw["newThing"] == nil {
		t.Fatalf("raw payload not retained: %v %v", raw, err)
	}
}

func TestSessionIDAcrossShapes(t *testing.T) {
	ev, err := Decode([]byte(`{"type":"token_usage_record","payload":{"thread_id":"t1","session_id":"s1"}}`), 0)
	if err != nil {
		t.Fatal(err)
	}
	if ev.SessionID() != "t1" {
		t.Fatalf("SessionID = %q", ev.SessionID())
	}
}

func TestIncrementalTailResumesAfterCleanEOF(t *testing.T) {
	path := filepath.Join(t.TempDir(), "live-eof.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	r, err := NewReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	firstLine := `{"type":"session_meta","payload":{"id":"a"}}` + "\n"
	if _, err := f.WriteString(firstLine); err != nil {
		t.Fatal(err)
	}
	ev, err := r.Next()
	if err != nil || ev.Type != TypeSessionMeta {
		t.Fatalf("first ev=%+v err=%v", ev, err)
	}
	if _, err := r.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("caught-up Next err = %v, want io.EOF", err)
	}

	secondLine := `{"type":"event_msg","payload":{"type":"agent_message","message":"after eof"}}` + "\n"
	if _, err := f.WriteString(secondLine); err != nil {
		t.Fatal(err)
	}
	ev, err = r.Next()
	if err != nil {
		t.Fatalf("Next after append past clean EOF: %v", err)
	}
	if ev.Message == nil || ev.Message.Message != "after eof" {
		t.Fatalf("second ev = %+v", ev)
	}
	if ev.Offset != int64(len(firstLine)) {
		t.Fatalf("second ev offset = %d, want %d", ev.Offset, len(firstLine))
	}
}
