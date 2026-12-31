//go:build !node_shard || node_assistant

package tui

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
)

// The bridge answers withdrawal and unsupported control requests; full end-to-end node/bridge withdrawal coverage
// (CheckWithdraw + print-mode refusal) runs in node's TestInteractiveQueueWithdrawsOneMessageByID.
func TestTUIControlWithdrawsAndRejects(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inputs.json")
	journal, err := tuisubmit.OpenInputJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	var out bytes.Buffer
	stream := tuisubmit.NewStream(&out)
	waiting := tuisubmit.NewWaiting(journal, stream.EmitWaiting)
	line := []byte(`{"type":"user","uuid":"msg-1","client_msg_id":"msg-1","sent_at":"2026-01-01T00:00:00Z","message":{"content":[{"type":"text","text":"hi"}]}}`)
	if err := tuisubmit.AcceptInput(path, line); err != nil {
		t.Fatal(err)
	}
	waiting.Add(line)
	b := &bridge{out: stream, waiting: waiting, tr: tuisubmit.NewTranslator()}

	control := `{"type":"control_request","request_id":"r1","request":{"subtype":"` + tuisubmit.WithdrawRequest + `","message_uuid":"msg-1"}}`
	if !b.control(context.Background(), []byte(control), true) {
		t.Fatal("withdraw control was not handled")
	}
	if got := out.String(); !strings.Contains(got, `"request_id":"r1"`) || !strings.Contains(got, `"withdrawn":true`) {
		t.Fatalf("answer %s", got)
	}

	out.Reset()
	unknown := `{"type":"control_request","request_id":"r2","request":{"subtype":"unknown_to_it"}}`
	if !b.control(context.Background(), []byte(unknown), true) {
		t.Fatal("unknown control was not handled")
	}
	if got := out.String(); !strings.Contains(got, `"request_id":"r2"`) || !strings.Contains(got, `"subtype":"error"`) {
		t.Fatalf("unknown answer %s", got)
	}

	out.Reset()
	noJournal := &bridge{out: stream, waiting: tuisubmit.NewWaiting(nil, stream.EmitWaiting), tr: tuisubmit.NewTranslator()}
	if !noJournal.control(context.Background(), []byte(control), true) {
		t.Fatal("no-journal withdraw control was not handled")
	}
	if got := out.String(); !strings.Contains(got, `"request_id":"r1"`) || !strings.Contains(got, `"untracked":true`) || !strings.Contains(got, `"withdrawn":false`) {
		t.Fatalf("no-journal answer %s", got)
	}
}
