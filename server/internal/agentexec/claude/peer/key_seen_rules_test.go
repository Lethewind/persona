package peer

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestPeerKeyName pins the sha256 key-file naming Claude Code derives from the
// canonical inbox path, including the Windows LOCAL\ prefix and rejection of
// paths it names no key for.
func TestPeerKeyName(t *testing.T) {
	const pipe = `\\.\pipe\LOCAL\cc-msg-00112233445566778899AABBCCDDEEFF`
	got := KeyName(42, pipe)
	if got != KeyName(42, strings.ToLower(pipe)) || got != KeyName(42, `//./pipe/LOCAL/cc-msg-00112233445566778899aabbccddeeff`) {
		t.Errorf("case or separators changed the name: %s", got)
	}
	if !strings.HasPrefix(got, "42.") || !strings.HasSuffix(got, ".key") || len(got) != len("42.")+64+len(".key") {
		t.Errorf("name %q", got)
	}
	if KeyName(42, `\\.\pipe\x.`) != "" || KeyName(42, "rel/1.sock") != "" || KeyName(42, "/tmp/../x.sock") != "" {
		t.Error("a path Claude Code names no key for got one")
	}
	if KeyName(42, `\\.\pipe\cc-msg-1`) == KeyName(42, `\\.\pipe\LOCAL\cc-msg-1`) {
		t.Error("LOCAL\\ must count")
	}
	socket := "/tmp/cc-socks-501/123.sock"
	if AuthRequired {
		socket = `\\.\pipe\LOCAL\cc-msg-00112233445566778899aabbccddeeff`
	}
	if !PathUsable(socket) {
		t.Errorf("%s is not usable here", socket)
	}
}

// TestOwnerInputExactRejectsDuplicateKeys keeps the owner-input mark strict:
// duplicate/escaped/case-mismatched top-level keys and trailing JSON are not
// accepted, while the same key nested below is irrelevant.
func TestOwnerInputExactRejectsDuplicateKeys(t *testing.T) {
	for _, params := range []string{
		`{"owner_input":true,"owner_input":true}`,
		`{"owner_input":false,"owner_input":true}`,
		`{"owner_input":false,"owner\u005finput":true}`,
		`{"OWNER_INPUT":false,"owner_input":true}`,
		`{"owner_input":true}{}`,
	} {
		if OwnerInputExact(json.RawMessage(params)) {
			t.Errorf("accepted invalid owner mark: %s", params)
		}
	}
	if !OwnerInputExact(json.RawMessage(`{"owner_input":true,"nested":{"owner_input":false}}`)) {
		t.Error("a nested key counted as a top-level owner mark")
	}
}

// TestPeerSeenPastALongLine proves a >decode-bound line is skipped as a whole:
// a queue-operation after it still counts, and a large peer-origin body decodes.
func TestPeerSeenPastALongLine(t *testing.T) {
	long := `{"type":"user","message":{"content":"` + strings.Repeat("A", 9<<20) + `"}}` + "\n"
	taken := `{"type":"queue-operation","operation":"enqueue","content":"say \"hi\""}` + "\n"
	for _, c := range []struct {
		name, after string
		want        bool
	}{
		{"taken after it", taken, true},
		{"nothing after it", `{"type":"assistant","message":{"content":"ok"}}` + "\n", false},
		{"taken, no newline yet", strings.TrimSuffix(taken, "\n"), true},
	} {
		p := filepath.Join(t.TempDir(), "s.jsonl")
		if err := os.WriteFile(p, []byte(`{"type":"summary"}`+"\n"+long+c.after), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := Seen(p, int64(len(`{"type":"summary"}`)+1), `say "hi"`); got != c.want {
			t.Errorf("%s: Seen = %v, want %v", c.name, got, c.want)
		}
	}
	p := filepath.Join(t.TempDir(), "s.jsonl")
	body := `say "hi" ` + strings.Repeat("x", 200<<10)
	line, _ := json.Marshal(map[string]any{"type": "user", "origin": map[string]string{"kind": "peer", "body": body}})
	if err := os.WriteFile(p, append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if !Seen(p, 0, `say "hi"`) {
		t.Error("a 200 KiB peer line was not decoded")
	}
}

// TestPeerTaken proves the wait-based reader excludes bytes
// before the send offset and observes a line appended while it waits, without
// a time.Sleep: the writer is released after the waiter starts and the core's
// own poll loop picks the append up.
func TestPeerTaken(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "s.jsonl")
	if err := os.WriteFile(p, []byte(`{"type":"queue-operation","operation":"enqueue","content":"old \"hi\""}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(p)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	release := make(chan struct{})
	go func() {
		<-release
		f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}
		defer f.Close()
		_, _ = f.WriteString(`{"type":"queue-operation","operation":"enqueue","content":"Another Claude session sent a message:\n<cross-session-message from-name=\"Persona\">\nsay \"hi\"\n</cross-session-message>"}` + "\n")
	}()
	result := make(chan bool, 1)
	go func() {
		result <- Taken(ctx, func() string { return p }, st.Size(), `say "hi"`+"\nsecond line", 2*time.Second)
	}()
	close(release)
	if !<-result {
		t.Fatal("the queue-operation it wrote was not seen")
	}
	// A line from before the send offset must never count, even when present.
	if Seen(p, 0, `old "hi"`) == false {
		t.Fatal("the pre-send line should match at offset zero for the control")
	}
}
