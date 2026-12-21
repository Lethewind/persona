package agyinput

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Command-input timing and size bounds for Antigravity (agy) panes (#14527).
const (
	// Quiet: a prompt is asked once it has been the output's last line this long.
	Quiet = 2 * time.Second
	// MaxAge: task logs not written for longer are not looked at.
	MaxAge = 24 * time.Hour
	// Tail is how much of a task log's end is read.
	Tail = 8 << 10
	// OutputLines is at most this many lines before the prompt go on the card.
	OutputLines = 20
	// MessageRead: a message file is read up to this many bytes.
	MessageRead = 4 << 10
	// TranscriptTail: the transcript's end searched for a task's description.
	TranscriptTail = 2 << 20
	// StartKeep: how long a pane's agy start time is kept before it is read again.
	StartKeep = 30 * time.Second
	// SendWait bounds finding the language server and its answer.
	SendWait = 10 * time.Second
	// MaxProcs: at most this many processes under a pane are looked at.
	MaxProcs = 256
	// ScanKeep: how long one process reading is reused by the card list.
	ScanKeep = 5 * time.Second
)

// Refusal codes for a typed answer; the manager says each in the answering app's language.
const (
	CodeLine        = "command_input_line"
	CodeUnreachable = "command_input_unreachable"
	CodeRefused     = "command_input_refused"
	CodeUnconfirmed = "command_input_unconfirmed"
	CodeGone        = "command_input_gone"
)

// Language-server environment variable names.
const (
	LSAddressEnv = "ANTIGRAVITY_LS_ADDRESS"
	LSTokenEnv   = "ANTIGRAVITY_CSRF_TOKEN"
)

// TaskRe matches agy's task-N log names.
var TaskRe = lazyre.New(`^task-[0-9]+$`)

// TaskDescRe is the description line of a task's start step.
var TaskDescRe = lazyre.New(`(?m)^Task Description: (.+)$`)

// taskEndRe matches the task-end announcement in a message's first line. It is
// the same rule the transcript background engine uses (W9-A3); kept local so
// this leaf has no dependency on the agy root package.
var taskEndRe = lazyre.New(`(?i)\bTask id "([^"\n]+)" (?:was )?(finished|failed|canceled|cancelled|killed|stopped)\b`)

// CommandID is a waiting task's card id: conversation, task and prompt position.
func CommandID(conversation, task string, size int64) string {
	sum := sha256.Sum256([]byte(conversation + "\x00" + task + "\x00" + strconv.FormatInt(size, 10)))
	return proto.CommandInputPrefix + hex.EncodeToString(sum[:])[:16]
}

// WaitingTask is a task stopped at a prompt.
type WaitingTask = waitingTask

type waitingTask struct {
	Conversation string
	Task         string
	Path         string // the task's log
	Size         int64  // the log's size at the prompt
	Prompt       string
	Output       string
	Secret       bool
}

// LogPrompt reads the end of a task log of size bytes: the prompt its output
// stops at, the lines before it and whether the prompt reads as secret.
func LogPrompt(path string, size int64) (prompt, output string, secret, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", false, false
	}
	defer f.Close()
	if size <= 0 {
		return "", "", false, false
	}
	from := max(size-Tail, 0)
	buf := make([]byte, size-from)
	n, err := f.ReadAt(buf, from)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", "", false, false
	}
	text := textfmt.StripTerminalEscapes(string(buf[:n]))
	if from > 0 { // the first line was cut: not shown
		if _, rest, cut := strings.Cut(text, "\n"); cut {
			text = rest
		}
	}
	if strings.HasSuffix(text, "\n") {
		return "", "", false, false // a newline after the last line: not at a prompt
	}
	before, last, _ := CutLast(text, "\n")
	if prompt, secret, ok = proto.CommandPrompt(last); !ok {
		return "", "", false, false
	}
	return prompt, LastLines(before, OutputLines, proto.CommandInputMaxOutput), secret, true
}

// CutLast is strings.Cut at sep's last occurrence.
func CutLast(s, sep string) (before, after string, found bool) {
	if i := strings.LastIndex(s, sep); i >= 0 {
		return s[:i], s[i+len(sep):], true
	}
	return "", s, false
}

// LastLines is the end of s without blank lines: at most lines lines and limit bytes.
func LastLines(s string, lines, limit int) string {
	rows := slices.DeleteFunc(strings.Split(s, "\n"), func(r string) bool { return strings.TrimSpace(r) == "" })
	if len(rows) > lines {
		rows = rows[len(rows)-lines:]
	}
	for len(rows) > 0 && len(strings.Join(rows, "\n")) > limit {
		rows = rows[1:]
	}
	return strings.Join(rows, "\n")
}

// Clip cuts s to at most n runes, marking the cut with an ellipsis.
func Clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// TaskCommandAt finds the "Task Description" for task in the transcript tail
// bytes of a ReaderAt of size.
func TaskCommandAt(r io.ReaderAt, size int64, conversation, task string) string {
	if size <= 0 {
		return ""
	}
	from := max(size-TranscriptTail, 0)
	buf := make([]byte, size-from)
	n, err := r.ReadAt(buf, from)
	if err != nil && !errors.Is(err, io.EOF) {
		return ""
	}
	mark := []byte("task id: " + conversation + "/" + task)
	for _, line := range bytes.Split(buf[:n], []byte("\n")) {
		if !bytes.Contains(line, mark) {
			continue
		}
		var step struct {
			Content string `json:"content"`
		}
		if json.Unmarshal(line, &step) != nil {
			continue
		}
		if !strings.Contains(step.Content, string(mark)+"\n") { // task-7, not task-70
			continue
		}
		if m := TaskDescRe.FindStringSubmatch(step.Content); m != nil {
			return Clip(strings.TrimSpace(m[1]), 300)
		}
	}
	return ""
}

// LoopbackAddress reports whether addr is host:port on a loopback host.
func LoopbackAddress(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if p, err := strconv.Atoi(port); err != nil || p <= 0 || p > 65535 {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// TaskLogDir is the task-log directory of a conversation under root.
func TaskLogDir(root, conversation string) string {
	return filepath.Join(root, "brain", conversation, ".system_generated", "tasks")
}

// MessageDir is the message directory of a conversation under root. The
// message-file reader itself lives beside the task-end patterns in
// agentexec/agy/taskmessage.go (ReadTaskMessage), added by the parallel
// companion-reclaim slice.
func MessageDir(root, conversation string) string {
	return filepath.Join(root, "brain", conversation, ".system_generated", "messages")
}
