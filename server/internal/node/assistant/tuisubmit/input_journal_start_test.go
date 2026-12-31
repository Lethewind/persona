//go:build unix

package tuisubmit

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
)

func TestTUIInputRecoveryAcceptsAReusedPID(t *testing.T) {
	current := CaptureInputPane(os.Getpid())
	if current.start == "" {
		t.Skip("process start identity is unavailable")
	}
	path := filepath.Join(t.TempDir(), "inputs.json")
	transcript := filepath.Join(filepath.Dir(path), "session.jsonl")
	writeInputFixture(t, transcript, nil)
	offset, anchor := tuiTranscriptAnchor(transcript)
	marker := tuiDeliveryMarker("queued-marker")
	row, err := json.Marshal(map[string]any{
		"id": "queued", "token": "queued-marker", "line": json.RawMessage(`{}`),
		"sent": time.Now(), "path": transcript, "offset": offset, "anchor": anchor,
		"pane_pid": os.Getpid(), "pane_start": "previous-process-start", "pane_boot": current.boot,
	})
	if err != nil {
		t.Fatal(err)
	}
	writeInputFixture(t, path, append(append([]byte{'['}, row...), ']'))
	addInputQueueRow(t, transcript, marker)
	j, err := OpenInputJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	retry, outcomes, err := j.Recover(t.Context())
	if !slices.EqualFunc(retry, [][]byte{[]byte("{}")}, bytes.Equal) || len(outcomes) != 0 || err != nil {
		t.Fatalf("reused PID blocked recovery: retry %q, outcomes %v, error %v", retry, outcomes, err)
	}
}

func TestTUIInputRecoveryPreservesDamagedJournalOnce(t *testing.T) {
	for _, tc := range []struct {
		name string
		seed func(t *testing.T, path string)
	}{
		{"invalid JSON", func(t *testing.T, path string) { writeInputFixture(t, path, []byte("[{")) }},
		{"unreadable as a file", func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "inputs.json")
			tc.seed(t, path)
			for i := range 2 {
				j, err := OpenInputJournal(path)
				if err != nil {
					t.Fatal(err)
				}
				if j.Quarantined() != (i == 0) {
					t.Fatalf("open %d: quarantine reported = %v", i, j.Quarantined())
				}
				if err := j.Close(); err != nil {
					t.Fatal(err)
				}
			}
			entries, err := filepath.Glob(path + ".damaged-*")
			if err != nil || len(entries) != 1 {
				t.Fatalf("preserved journal = %v, error %v", entries, err)
			}
		})
	}
}

func TestTUIInputJournalWaitsForRecoveryLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inputs.json")
	first, err := OpenInputJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	released := make(chan error, 1)
	timer := time.AfterFunc(60*time.Millisecond, func() { released <- first.Close() })
	defer timer.Stop()
	next, err := OpenInputJournal(path)
	if err != nil {
		t.Fatalf("replacement did not wait for the short lock: %v", err)
	}
	defer next.Close()
	if err := <-released; err != nil {
		t.Fatal(err)
	}
}

func TestTUIInputRecoveryWaitsForPaneAndGivesUpSafely(t *testing.T) {
	for _, tc := range []struct {
		name string
		exit bool
	}{
		{"exits while waiting", true},
		{"still alive at deadline", false},
	} {
		t.Run(tc.name, inBubble(func(t *testing.T) {
			dir := t.TempDir()
			transcript := filepath.Join(dir, "session.jsonl")
			writeInputFixture(t, transcript, nil)
			j, err := OpenInputJournal(filepath.Join(dir, "inputs.json"))
			if err != nil {
				t.Fatal(err)
			}
			defer j.Close()
			in := tuiPendingInput{ID: "waiting", Token: "queued-marker", Line: json.RawMessage(`{}`), Sent: time.Now()}
			if ok, err := j.stage(in, transcript, CaptureInputPane(os.Getpid())); !ok || err != nil {
				t.Fatalf("stage input: %v, %v", ok, err)
			}
			addInputQueueRow(t, transcript, tuiDeliveryMarker(in.Token))
			polls := 0
			retry, outcomes, err := j.recover(t.Context(), func(InputPane) bool {
				polls++
				return tc.exit && polls > 1
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.exit {
				if len(retry) != 1 || len(outcomes) != 0 {
					t.Fatalf("pane exited: retry %v, outcomes %v", retry, outcomes)
				}
				return
			}
			if len(retry) != 0 || len(outcomes) != 1 || outcomes[0].Status != tuiInputUnconfirmed {
				t.Fatalf("pane still alive: retry %v, outcomes %v", retry, outcomes)
			}
			if retry, _, err := j.recover(t.Context(), func(InputPane) bool { return true }); len(retry) != 0 || err != nil {
				t.Fatalf("replayed after giving up: retry %v, error %v", retry, err)
			}
		}))
	}
}

func TestTUIInputJournalPrunesAcknowledgedInputsAndRejectsStaleReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inputs.json")
	in := tuiPendingInput{ID: "read", Token: "marker", Status: tuiInputRead, ModelLine: "native-user-line", Sent: time.Now()}
	raw, err := json.Marshal([]tuiPendingInput{in})
	if err != nil {
		t.Fatal(err)
	}
	writeInputFixture(t, path, raw)
	ack, err := json.Marshal([]devicewire.ModelInputReport{{ClientMsgID: "read", State: tuiInputRead, ModelLine: in.ModelLine}})
	if err != nil {
		t.Fatal(err)
	}
	writeInputFixture(t, path+".acks", ack)
	j, err := OpenInputJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	if retry, outcomes, err := j.Recover(t.Context()); len(retry) != 0 || len(outcomes) != 0 || err != nil {
		t.Fatalf("acknowledged input offered again: retry %v, outcomes %v, error %v", retry, outcomes, err)
	}
	if len(j.inputs) != 0 {
		t.Fatal("the settled input remains in the active journal")
	}
	in.Retried, in.Status, in.ModelLine = true, "", ""
	if send, err := j.stage(in, "", CaptureInputPane(os.Getpid())); send || err != nil {
		t.Fatalf("stale replay without its original row: send %v, error %v", send, err)
	}
}

func TestTUIInputJournalRejectsReplayWithoutOriginalRow(t *testing.T) {
	j, err := OpenInputJournal(filepath.Join(t.TempDir(), "inputs.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	in := tuiPendingInput{ID: "settled", Token: "marker", Sent: time.Now(), Retried: true}
	if send, err := j.stage(in, "", CaptureInputPane(os.Getpid())); send || err != nil {
		t.Fatalf("accepted replay without its journal entry: send %v, error %v", send, err)
	}
}

func writeInputFixture(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.WriteFile(path, content, 0600); err != nil {
		t.Fatal(err)
	}
}

func addInputQueueRow(t *testing.T, path, marker string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	err = json.NewEncoder(f).Encode(map[string]string{"type": "queue-operation", "operation": "enqueue", "content": marker})
	if closeErr := f.Close(); err != nil || closeErr != nil {
		t.Fatalf("append queue row: %v, %v", err, closeErr)
	}
}
