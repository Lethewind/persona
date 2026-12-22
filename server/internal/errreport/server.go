package errreport

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// Build is what the hub and the manager say of themselves in a report.
type Build struct {
	Source  string // wire.ErrorSourceHub or wire.ErrorSourceManager
	Release string
	Build   string
	Commit  string
}

// NewID is a fresh report id.
func NewID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (b Build) report(kind, level, message string) wire.ErrorReport {
	return wire.ErrorReport{ID: NewID(), Source: b.Source, Kind: kind, Level: level, Time: time.Now().UTC().Format(time.RFC3339Nano),
		Release: b.Release, Build: b.Build, Commit: b.Commit, OS: runtime.GOOS, OSVersion: runtime.GOARCH, Message: message}
}

// Panic is the report of a recovered panic: its value and the stack (debug.Stack()) as frames; where says what was
// running ("GET /api/v1/inbox", a route pattern, never a path with ids).
func (b Build) Panic(v any, stack []byte, where string) wire.ErrorReport {
	r := b.report(wire.ErrorKindPanic, wire.ErrorLevelFatal, fmt.Sprintf("panic: %v", v))
	typ := fmt.Sprintf("%T", v)
	if err, ok := v.(error); ok {
		typ = fmt.Sprintf("%T", err)
	}
	r.Exceptions = []wire.ErrorException{{Type: typ, Value: fmt.Sprint(v), Frames: GoFrames(stack)}}
	if where != "" {
		r.Tags = map[string]string{"where": where}
	}
	return r
}

// Line is the report of an error line of a log. What differs between two times of one problem and is no part of it
// leaves the message for the tags: the request's id a request log line starts with ("[e66e2838] POST … -> 502
// (10.004s) …", `request_id`) and how long the request took (`duration`). A backend that groups by the message rather
// than by the report's fingerprint (Luxray made a new issue of every such line) then sees one problem.
func (b Build) Line(line string) wire.ErrorReport {
	message, tags := lineVaries(logMessage(line))
	r := b.report(wire.ErrorKindLog, wire.ErrorLevelError, message)
	if len(tags) > 0 {
		r.Tags = tags
	}
	return r
}

var (
	lineRequestID = lazyre.New(`^\[([0-9a-fA-F]{6,32})\] `)
	lineDuration  = lazyre.New(` \((\d+(?:\.\d+)?(?:h|ms|m|s|µs|us|ns)(?:\d+(?:\.\d+)?(?:ms|m|s|µs|us|ns))*)\)`)
)

// lineVaries takes a request log line's leading request id and its first duration in parentheses out of message, as
// tags; any other line is left as it is.
func lineVaries(message string) (string, map[string]string) {
	tags := map[string]string{}
	if m := lineRequestID.FindStringSubmatch(message); m != nil {
		tags["request_id"] = m[1]
		message = message[len(m[0]):]
	}
	if loc := lineDuration.FindStringSubmatchIndex(message); loc != nil {
		tags["duration"] = message[loc[2]:loc[3]]
		message = message[:loc[0]] + message[loc[1]:]
	}
	return message, tags
}

// logMessage is a log line without its logger's prefix and time stamp: a component name before the time stamp
// ("assistant: 2026/12/18 19:15:10 …") says which part wrote the line and stays, a bracketed process tag (the hub
// slot's "[slot a] 2026/12/18 19:26:00 …", hub_edge.go) goes with the time stamp.
func logMessage(line string) string {
	return strings.TrimSpace(logStamp.ReplaceAllString(line, "${1}"))
}

// logStamp is a log line's time stamp at its start, after a logger's prefix if it has one.
var logStamp = lazyre.New(`^(?:\[[^\]\n]{1,40}\] |([\w.-]{1,40}: ))?\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}(?:\.\d+)? `)

var (
	goFunc  = lazyre.New(`^(\S+)\(.*\)$`)
	goFile  = lazyre.New(`^\t(.+):(\d+)(?: \+0x[0-9a-f]+)?$`)
	ownCode = "github.com/nwverse/persona/"
)

// GoFrames reads a goroutine's stack as debug.Stack() writes it into frames, innermost last; the recovering frames
// (runtime/debug, the panic itself) are left out.
func GoFrames(stack []byte) []wire.ErrorFrame {
	lines := strings.Split(string(stack), "\n")
	var out []wire.ErrorFrame
	for i := 0; i+1 < len(lines); i++ {
		m := goFunc.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		f := goFile.FindStringSubmatch(lines[i+1])
		if f == nil {
			continue
		}
		i++
		fn := m[1]
		if isPanicDispatchFrame(fn) {
			out = out[:0] // what ran before the panic is below it
			continue
		}
		module, function := splitGoFunc(fn)
		line, _ := strconv.Atoi(f[2])
		out = append(out, wire.ErrorFrame{Function: function, Module: module, File: goFilePath(f[1]), Line: line,
			InApp: strings.HasPrefix(fn, ownCode)})
	}
	// debug.Stack is outermost last; the schema wants innermost last
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	if len(out) > FramesMost {
		out = out[len(out)-FramesMost:]
	}
	return out
}

func isPanicDispatchFrame(fn string) bool {
	return strings.HasPrefix(fn, "runtime/debug.") ||
		strings.HasPrefix(fn, "runtime.gopanic") ||
		strings.HasPrefix(fn, "runtime.goPanic") ||
		strings.HasPrefix(fn, "runtime.panic") ||
		fn == "runtime.sigpanic" ||
		fn == "panic"
}

// splitGoFunc splits "github.com/x/y/pkg.(*T).M" into its package and "(*T).M".
func splitGoFunc(fn string) (string, string) {
	slash := strings.LastIndexByte(fn, '/')
	dot := strings.IndexByte(fn[slash+1:], '.')
	if dot < 0 {
		return "", fn
	}
	return fn[:slash+1+dot], fn[slash+1+dot+1:]
}

// goFilePath keeps a source file's path from its module on (".../server/internal/hub/http.go"), never the build
// machine's directories.
func goFilePath(p string) string {
	for _, mark := range []string{"/server/internal/", "/sdk/go/", "/pkg/mod/", "/src/"} {
		if i := strings.LastIndex(p, mark); i >= 0 {
			return strings.TrimPrefix(p[i:], "/")
		}
	}
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[i+1:]
	}
	return p
}

// Reported marks a log write whose error was reported already (a recovered panic): the Tee skips it.
const Reported = "[reported]"

var (
	errorLine = lazyre.New(`(?i)\bpanic\b|\berror\b|\berr\b[:=]|\bfailed\b|\bfailure\b|\bfatal\b| -> 5\d\d \(`)
	// a count of zero is no failure ("4 model call(s), 0 failed", "error=0"): only the integer 0 on its own, so "1.0
	// failed", "10 failed" and "failed=0.5" stay, and a field's 0 is never read as a count ("error=0 failure=0")
	zeroCount = lazyre.New(`(?i)(^|[^\w.=])(?:0 (?:failed|failures?|errors?)\b|(?:failed|failures?|errors?)=0($|[\s,;)\]]))`)
	// a level the line states: a leading level word as log/slog writes one, after a component name, or a logfmt line's
	// own level field (first, or after its time), never "level=" further on, in a quoted reason or another field's text
	levelWord  = lazyre.New(`^(?:[\w.-]{1,40}: )?(DEBUG|INFO|NOTICE|WARN|WARNING|ERROR|FATAL|PANIC|CRITICAL)(?::? |$)`)
	levelField = lazyre.New(`(?i)^(?:[\w.-]{1,40}: )?(?:time=\S+ )?level="?(debug|info|notice|warn|warning|error|fatal|panic|critical)"?(?:\s|$)`)
	// an extension program's own line as its host passes it on ("plugin <id>: warn …", extension/host): the level word
	// the program's logger starts it with, in either case
	pluginLevel   = lazyre.New(`(?i)^(?:[\w.-]{1,40}: )?plugin [\w.-]{1,64}: (debug|info|notice|warn|warning|error|fatal|panic|critical)\b`)
	requestLine   = lazyre.New(`^(?:\[[[:xdigit:]-]+\] )?([A-Z]+) (/\S*) -> ([1-5][0-9]{2}) \(`)
	gzipWriteLine = lazyre.New(`^\[[[:xdigit:]-]*\] [A-Z]+ /.*: aborted a gzipped response: `)
)

// RequestLog reads the method, logged path and status of a Hub access log message. Status is zero
// for other messages. The path is for lookup only and may still contain private values.
func RequestLog(message string) (method, path string, status int) {
	m := requestLine.FindStringSubmatch(message)
	if m == nil {
		return "", "", 0
	}
	status, _ = strconv.Atoi(m[3])
	return m[1], m[2], status
}

// IsErrorLine says whether a log line is an error.
func IsErrorLine(line string) bool { return isErrorMessage(logMessage(line)) }

// isErrorMessage says whether a log message is an error: a request by its status; a line that states its level
// ("INFO kb: …", level=warn) by that level alone, an error only at ERROR or worse; any other line by its words, a
// count of zero ("0 failed") not counting.
func isErrorMessage(message string) bool {
	if _, _, status := RequestLog(message); status != 0 {
		// The logger adds error detail only for 5xx. Other statuses, including a caller's 499,
		// may have words like "error" in a path or client label.
		return status >= 500
	}
	if level := lineLevel(message); level != "" {
		return level == "error" || level == "fatal" || level == "panic" || level == "critical"
	}
	return errorLine.MatchString(withoutZeroCounts(message)) && !clientDisconnect(message)
}

// withoutZeroCounts is message with its zero counts taken out. A match keeps the delimiter around it, but cannot
// share it with the next one ("failed=0 error=0"), so it runs again until nothing is left; each run shortens message.
func withoutZeroCounts(message string) string {
	for {
		next := zeroCount.ReplaceAllString(message, "${1}${2}")
		if next == message {
			return next
		}
		message = next
	}
}

// lineLevel is the level message states, in lower case ("warning" as "warn"); "" when it states none.
func lineLevel(message string) string {
	level := ""
	if m := levelWord.FindStringSubmatch(message); m != nil {
		level = m[1]
	} else if m := levelField.FindStringSubmatch(message); m != nil {
		level = m[1]
	} else if m := pluginLevel.FindStringSubmatch(message); m != nil {
		level = m[1]
	}
	if level = strings.ToLower(level); level == "warning" {
		level = "warn"
	}
	return level
}

// A transport error only describes a routine disconnect when it is from the app-facing
// connection. The same cause on a bus, relay or internal operation may be the failure.
func clientDisconnect(message string) bool {
	s := strings.ToLower(message)
	socket := strings.HasPrefix(s, "websocket ") || strings.HasPrefix(s, "websocket:")
	if socket {
		// Inspect the close status before the peer's reason, which is free text.
		const statusPrefix = "status = "
		const closePrefix = "websocket: close "
		statusAt, closeAt := strings.Index(s, statusPrefix), strings.Index(s, closePrefix)
		switch {
		case statusAt >= 0 && (closeAt < 0 || statusAt < closeAt):
			tail := s[statusAt+len(statusPrefix):]
			return strings.HasPrefix(tail, "statusnormalclosure and reason = ") ||
				strings.HasPrefix(tail, "statusgoingaway and reason = ")
		case closeAt >= 0:
			code, _, _ := strings.Cut(s[closeAt+len(closePrefix):], " ")
			return code == "1000" || code == "1001"
		}
	}
	if !socket && !strings.HasPrefix(s, "client ") && !strings.HasPrefix(s, "client:") &&
		!strings.HasPrefix(s, "caller ") && !strings.HasPrefix(s, "caller:") && !gzipWriteLine.MatchString(message) {
		return false
	}
	for _, cause := range []string{"context canceled", "broken pipe", "connection reset by peer",
		"use of closed network connection", "io: read/write on closed pipe", "eof"} {
		if strings.HasSuffix(s, ": "+cause) {
			return true
		}
	}
	return false
}

func reportedMessage(message string) bool { return strings.HasPrefix(message, Reported+" ") }

// Tee is a log's writer that also turns its error lines into reports, while On says reports are taken (nothing is
// built otherwise). Lines go to the writer as they are, first.
type Tee struct {
	W     io.Writer
	Build Build
	On    func() bool
	Sink  func(wire.ErrorReport)
	// Seen gets the first message of a Reported write or a classified error message, even when no
	// reports are taken. It must not log.
	Seen func(message string)

	mu   sync.Mutex
	part []byte
}

// Stderr is the process's standard error as a Tee: what is written passes on as it is, and ObserveLines sees each
// line. A program's loggers that write to it are observed without reporting anything themselves.
var Stderr io.Writer = &Tee{W: stderr{}}

// stderr writes to os.Stderr as it is at each write: a program or a test may replace it after this package starts.
type stderr struct{}

func (stderr) Write(p []byte) (int, error) { return os.Stderr.Write(p) }

// observer gets every message a Tee writes, nil while none is to (ObserveLines).
var observer atomic.Pointer[func(message string)]

// ObserveLines hands every message any Tee writes from now on, its time stamp cut off, to f: each line of a write,
// or only the first of a Reported one. f runs inside the logging call, under the logger's lock, so it must not log or
// block. nil stops it.
func ObserveLines(f func(message string)) {
	if f == nil {
		observer.Store(nil)
		return
	}
	observer.Store(&f)
}

// Write passes p on, then reports its error lines.
func (t *Tee) Write(p []byte) (int, error) {
	n, err := t.W.Write(p)
	report := t.On != nil && t.Sink != nil && t.On()
	observe := observer.Load()
	if !report && t.Seen == nil && observe == nil {
		t.mu.Lock()
		t.part = t.part[:0]
		t.mu.Unlock()
		return n, err
	}
	if bytes.Contains(p, []byte(Reported)) {
		first, _, _ := bytes.Cut(p, []byte("\n"))
		if message := logMessage(string(first)); reportedMessage(message) {
			if t.Seen != nil {
				t.Seen(message)
			}
			if observe != nil {
				(*observe)(message)
			}
			return n, err
		}
	}
	t.mu.Lock()
	t.part = append(t.part, p...)
	var lines []string
	for {
		i := bytes.IndexByte(t.part, '\n')
		if i < 0 {
			break
		}
		lines = append(lines, string(t.part[:i]))
		t.part = t.part[i+1:]
	}
	if len(t.part) > 64<<10 {
		t.part = t.part[:0]
	}
	t.mu.Unlock()
	for _, l := range lines {
		message := logMessage(l)
		if observe != nil {
			(*observe)(message)
		}
		if reportedMessage(message) {
			if t.Seen != nil {
				t.Seen(message)
			}
			break
		}
		if !isErrorMessage(message) {
			continue
		}
		if t.Seen != nil {
			t.Seen(message)
		}
		if report {
			t.Sink(t.Build.Line(l))
		}
	}
	return n, err
}
