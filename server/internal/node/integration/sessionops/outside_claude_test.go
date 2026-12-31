package sessionops_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// outsideID is the session of a Claude Code no terminal engine of the node shows.
const outsideID = "0d000000-0000-4000-8000-00000000000a"

// claudeInbox is the peer inbox such a Claude Code listens on. It takes each message: the transcript shows it queued.
type claudeInbox struct {
	path, transcript string
	consume          bool
	bypasses         bool // it does not ask, and holds a message from one that does, or does not say

	mu   sync.Mutex
	read []string // each message's priority and content
}

// listenClaudeInbox serves the inbox of session outsideID, whose transcript it starts.
func listenClaudeInbox(t *testing.T, home string) *claudeInbox {
	t.Helper()
	dir := filepath.Join(home, ".claude", "projects", "-w")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	in := &claudeInbox{path: filepath.Join(home, "claude.sock"), transcript: filepath.Join(dir, outsideID+".jsonl")}
	in.write(t, map[string]any{"type": "user", "uuid": "u1", "timestamp": "2026-12-01T09:00:00Z", "cwd": home, "sessionId": outsideID,
		"message": map[string]any{"role": "user", "content": "plan dinner"}})
	ln, err := net.Listen("unix", in.path)
	if err != nil {
		t.Fatal(err)
	}
	var conns sync.WaitGroup
	t.Cleanup(func() { _ = ln.Close(); conns.Wait() })
	conns.Go(func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns.Go(func() { in.serve(t, c) })
		}
	})
	return in
}

func (in *claudeInbox) serve(t *testing.T, c net.Conn) {
	defer c.Close()
	lines := bufio.NewScanner(c)
	lines.Buffer(nil, peer.LineMax+64)
	for lines.Scan() {
		var m struct {
			Type, Priority string
			Message        struct{ Content string }
		}
		if json.Unmarshal(lines.Bytes(), &m) != nil || m.Type != "user" {
			continue
		}
		in.mu.Lock()
		in.read = append(in.read, m.Priority+" "+m.Message.Content)
		in.mu.Unlock()
		if in.bypasses && !strings.Contains(m.Message.Content, `from-mode="bypass"`) {
			name := ""
			if sender := peer.EnvelopeRe.FindStringSubmatch(m.Message.Content); sender != nil {
				name = sender[4]
			}
			in.write(t, map[string]any{"type": "system", "subtype": "informational", "level": "warning", "timestamp": time.Now().UTC().Format(time.RFC3339Nano),
				"content": "Held peer message — from an unidentified session [verified pid 1] (peer claims name: " + name +
					"); preview: «…» — not delivered to Claude (1 held). Review it below."})
			continue
		}
		in.write(t, map[string]any{"type": "queue-operation", "operation": "enqueue", "timestamp": "2026-12-01T09:00:10Z", "content": m.Message.Content})
		if in.consume {
			in.write(t, map[string]any{"type": "queue-operation", "operation": "dequeue", "timestamp": "2026-12-01T09:00:11Z"})
		}
	}
}

func (in *claudeInbox) write(t *testing.T, line map[string]any) {
	b, err := json.Marshal(line)
	if err != nil {
		t.Error(err)
		return
	}
	f, err := os.OpenFile(in.transcript, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Error(err)
		return
	}
	defer f.Close()
	if _, err := f.Write(append(b, '\n')); err != nil {
		t.Error(err)
	}
}

func (in *claudeInbox) messages() []string {
	in.mu.Lock()
	defer in.mu.Unlock()
	return append([]string(nil), in.read...)
}

// runClaude leaves the session file of a running Claude Code that has outsideID open, with its inbox when it has one.
// The process is a stand-in whose environment names no terminal.
func runClaude(t *testing.T, home string, in *claudeInbox) int {
	t.Helper()
	cmd := exec.Command("/bin/sleep", "300")
	cmd.Env = []string{"HOME=" + home}
	if err := cmd.Start(); err != nil {
		t.Skipf("no process to stand in for Claude Code: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return writeClaudeProcess(t, home, in, cmd.Process.Pid)
}

// runOwnerClaude binds outsideID to the test process so its plugin HTTP
// connection has the same peer identity as the Claude process record.
func runOwnerClaude(t *testing.T, home string, in *claudeInbox) {
	t.Helper()
	writeClaudeProcess(t, home, in, os.Getpid())
}

func writeClaudeProcess(t *testing.T, home string, in *claudeInbox, pid int) int {
	t.Helper()
	file := map[string]any{"sessionId": outsideID, "cwd": home, "kind": "interactive", "entrypoint": "cli", "status": "busy"}
	dir := filepath.Join(home, ".claude", "sessions")
	files := map[string]any{strconv.Itoa(pid) + ".json": file}
	if in != nil {
		file["messagingSocketPath"], file["peerProtocol"] = in.path, 1
		files[peer.KeyName(pid, in.path)] = map[string]any{"peerToken": "0123456789abcdef0123456789abcdef", "procStartFt": "1", "pidDomain": "test:host"}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		b, err := json.Marshal(content)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return pid
}

// Two processes with one session open are one row in the list, the same at each rebuild.
func TestOutsideClaudeIsListedOnce(t *testing.T) {
	n := startNode(t, nil)
	home := filepath.Dir(n.codexHome)
	in := listenClaudeInbox(t, home)
	runClaude(t, home, in)
	runClaude(t, home, in)
	n.configure()
	for range 2 {
		var list struct{ Sessions []proto.Session }
		if got := n.call("sessions.list", map[string]any{}); json.Unmarshal([]byte(got.result), &list) != nil {
			t.Fatalf("list: %+v", got)
		}
		var rows []string
		for _, s := range list.Sessions {
			if s.SessionID == outsideID {
				rows = append(rows, fmt.Sprintf("%s %s stop=%v", s.SourceKind, s.Status, s.Capabilities != nil && s.Capabilities.Interrupt))
			}
		}
		if want := proto.SourceClaudeTerminal + " " + proto.StatusWorking + " stop=true"; len(rows) != 1 || rows[0] != want {
			t.Fatalf("rows %q, want one %q", rows, want)
		}
	}
}

// A Stop goes through the inbox ahead of the turn, once. The owner's says they pressed it; the manager's own names
// Persona as the one that asks.
func TestInterruptOutsideClaudeSaysWhoStops(t *testing.T) {
	for _, tc := range []struct {
		method, want, never string
	}{
		{"session.owner_interrupt", prompts.PeerStop(), prompts.PeerRelayStop()},
		{"session.interrupt", prompts.PeerRelayStop(), prompts.PeerStop()},
	} {
		t.Run(tc.method, func(t *testing.T) {
			n := startNode(t, nil)
			home := filepath.Dir(n.codexHome)
			in := listenClaudeInbox(t, home)
			runClaude(t, home, in)
			n.configure()
			if got := n.ask(tc.method, outsideID, nil); got.result == "" {
				t.Fatalf("stop: %+v", got)
			}
			got := in.messages()
			if len(got) != 1 || !strings.HasPrefix(got[0], peer.Now+" ") || !strings.Contains(got[0], tc.want) || strings.Contains(got[0], tc.never) {
				t.Fatalf("the inbox read %q", got)
			}
		})
	}
}

// An inbox message answers queued only while its exact enqueue still waits.
// Once Claude consumes it, the successful response leaves the field absent.
func TestSendOutsideClaudeInboxQueueReceipt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		consume bool
		queued  bool
	}{
		{name: "live enqueue", queued: true},
		{name: "consumed enqueue", consume: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := startNode(t, nil)
			home := filepath.Dir(n.codexHome)
			in := listenClaudeInbox(t, home)
			in.consume = tc.consume
			runClaude(t, home, in)
			n.configure()
			params := message("m-inbox-" + tc.name)
			params["text"] = "send this through the inbox"
			requireQueuedField(t, n.ask(send, outsideID, params), tc.queued)
		})
	}
}
