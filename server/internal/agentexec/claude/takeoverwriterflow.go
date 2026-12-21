package claude

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Takeover writer lifecycle flow. A takeover handoff must tell a live Claude
// writer from a stale registry entry and stop exactly the approved process, so
// the scan/identity/re-check/signal/wait loop lives here behind
// TakeoverWriterPort; the node adapter supplies process and registry primitives
// and keeps every refusal code and test knob node-owned.

// ErrTakeoverForkOnly marks a writer condition that must be refused with the
// node's "fork_only" code (a second/duplicate writer, a process that cannot be
// signalled or did not exit in time).
var ErrTakeoverForkOnly = errors.New("claude takeover writer fork-only")

// ErrTakeoverChanged marks a writer whose identity changed between plan and
// stop, refused with the node's "changed" code.
var ErrTakeoverChanged = errors.New("claude takeover writer changed")

// TakeoverProcess is the subset of a Claude sessions registry record the
// writer scan needs. It is a value DTO: all fields are unexported and it is
// built through NewTakeoverProcess by the node adapter.
type TakeoverProcess struct {
	sessionID   string
	entrypoint  string
	spare       bool
	parkedJobID string
	kind        string
	procStart   string
	startedAt   int64
}

// NewTakeoverProcess builds a TakeoverProcess from the decoded registry record.
func NewTakeoverProcess(sessionID, entrypoint string, spare bool, parkedJobID, kind, procStart string, startedAt int64) TakeoverProcess {
	return TakeoverProcess{
		sessionID:   sessionID,
		entrypoint:  entrypoint,
		spare:       spare,
		parkedJobID: parkedJobID,
		kind:        kind,
		procStart:   procStart,
		startedAt:   startedAt,
	}
}

// SessionID is the registry record's session id.
func (p TakeoverProcess) SessionID() string { return p.sessionID }

// Entrypoint is how the writer was launched (e.g. "cli").
func (p TakeoverProcess) Entrypoint() string { return p.entrypoint }

// Spare reports a warm background process with no claimed session.
func (p TakeoverProcess) Spare() bool { return p.spare }

// ParkedJobID is the background job id for a parked interactive writer.
func (p TakeoverProcess) ParkedJobID() string { return p.parkedJobID }

// Kind is the registry's process kind ("interactive", "bg", ...).
func (p TakeoverProcess) Kind() string { return p.kind }

// ProcStart is Claude Code's own process-start mark.
func (p TakeoverProcess) ProcStart() string { return p.procStart }

// StartedAt is the registry's wall-clock start timestamp (Unix millis).
func (p TakeoverProcess) StartedAt() int64 { return p.startedAt }

// TakeoverWriter is one identified live Claude writer. Its fields are private;
// the node alias keeps the historical name while the sink owns the behaviour.
type TakeoverWriter struct {
	pid         int
	start       string
	entrypoint  string
	interactive bool
	matches     bool
}

// NewTakeoverWriter builds a writer from a scan.
func NewTakeoverWriter(pid int, start, entrypoint string, interactive, matches bool) TakeoverWriter {
	return TakeoverWriter{
		pid:         pid,
		start:       start,
		entrypoint:  entrypoint,
		interactive: interactive,
		matches:     matches,
	}
}

// PID is the writer process id.
func (w TakeoverWriter) PID() int { return w.pid }

// Start is the kernel process-start mark.
func (w TakeoverWriter) Start() string { return w.start }

// Entrypoint is the launch entrypoint.
func (w TakeoverWriter) Entrypoint() string { return w.entrypoint }

// Interactive reports an interactive (non-bg, non-spare) writer.
func (w TakeoverWriter) Interactive() bool { return w.interactive }

// Matches reports the registry record and kernel mark identify one process.
func (w TakeoverWriter) Matches() bool { return w.matches }

// TakeoverWriterPort names the node/OS capabilities the writer flow needs.
type TakeoverWriterPort interface {
	// StopSupported reports whether this platform can stop a writer (POSIX).
	StopSupported() bool
	// Alive reports a PID exists (any owner).
	Alive(pid int) bool
	// AliveMine reports a PID exists and is owned by this node user.
	AliveMine(pid int) bool
	// ReadProcess decodes one sessions registry record.
	ReadProcess(path string) (TakeoverProcess, error)
	// StartMark returns the kernel process-start mark for pid ("" if unknown).
	StartMark(pid int) string
	// ProcGone reports whether pid with start mark has exited.
	ProcGone(pid int, start string) bool
	// FileStart parses Claude Code's procStart for this platform.
	FileStart(procStart string) string
	// ProcessArgv reads a process's argv.
	ProcessArgv(pid int) ([]string, error)
	// IsClaudeCmd reports whether argv is a Claude invocation.
	IsClaudeCmd(argv []string) bool
	// SameProcess reports pid still carries the start mark.
	SameProcess(pid int, start string) bool
	// Sleep waits d or until ctx ends; false when ctx ended first.
	Sleep(ctx context.Context, d time.Duration) bool
}

// ScanTakeoverWriters reads the selected profile's registry afresh and returns
// the single live writer for id. The usual discovery scan ignores PIDs the node
// cannot signal; takeover must distinguish those from a stopped session. A
// missing start mark or an unreadable registry does not by itself prove it is
// safe to start a second writer. Two matching writers are ErrTakeoverForkOnly.
func ScanTakeoverWriters(id, profile string, port TakeoverWriterPort) (TakeoverWriter, error) {
	var writer TakeoverWriter
	dir := filepath.Join(profile, "sessions")
	files, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return writer, err
	}
	for _, file := range files {
		name, ok := strings.CutSuffix(file.Name(), ".json")
		if !ok || !file.Type().IsRegular() {
			continue
		}
		pid, err := strconv.Atoi(name)
		if err != nil || pid <= 1 || !port.Alive(pid) {
			continue
		}
		c, err := port.ReadProcess(filepath.Join(dir, file.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return writer, err
		}
		if c.SessionID() != id {
			continue
		}
		start := port.StartMark(pid)
		if fileStart := port.FileStart(c.ProcStart()); fileStart != "" && start != "" && fileStart != start {
			continue
		}
		if start == "" && (runtime.GOOS == "linux" && port.ProcGone(pid, "") || !port.Alive(pid)) {
			continue
		}
		if writer.pid != 0 {
			return writer, ErrTakeoverForkOnly
		}
		writer = NewTakeoverWriter(pid, start, c.Entrypoint(),
			!c.Spare() && c.ParkedJobID() == "" && (c.Kind() == "" || c.Kind() == "interactive"),
			WriterStartMatches(start, port.FileStart(c.ProcStart()), c.StartedAt()))
	}
	return writer, nil
}

// CanStop reports whether this exact writer may be signalled by the node: the
// platform supports it, it is an interactive matching `cli` process owned by the
// node user and still the same Claude process.
func (w TakeoverWriter) CanStop(port TakeoverWriterPort) bool {
	if !port.StopSupported() || !w.interactive || !w.matches || w.entrypoint != "cli" ||
		w.pid == os.Getpid() || !port.AliveMine(w.pid) {
		return false
	}
	argv, err := port.ProcessArgv(w.pid)
	return err == nil && port.IsClaudeCmd(argv) && port.SameProcess(w.pid, w.start)
}

// Gone reports whether the writer has exited, using the kernel start mark and
// platform liveness.
func (w TakeoverWriter) Gone(port TakeoverWriterPort) bool {
	if port.ProcGone(w.pid, w.start) && (runtime.GOOS == "linux" || !port.Alive(w.pid)) {
		return true
	}
	mark := port.StartMark(w.pid)
	return w.start != "" && mark != "" && w.start != mark
}

// ResumeOverrides reads the model and permission mode the writer was launched
// with when it is still the same process. ok is false when there is no usable
// argv identity; empty model/mode mean the argv set none.
func (w TakeoverWriter) ResumeOverrides(port TakeoverWriterPort) (model, mode string, ok bool) {
	if w.pid == 0 {
		return "", "", false
	}
	argv, err := port.ProcessArgv(w.pid)
	if err != nil || !port.SameProcess(w.pid, w.start) {
		return "", "", false
	}
	model, mode = ResumeArgvOverrides(argv)
	return model, mode, true
}

// Stop terminates the approved writer only. It takes the process handle before
// re-checking the registry and identity so a reused PID cannot redirect the
// signal, re-scans to confirm the plan still names the current writer, sends
// SIGTERM to that process alone and waits for it to be gone within exitWait.
// The shell, other sessions and the desktop app keep running.
func (w TakeoverWriter) Stop(ctx context.Context, id, profile string, port TakeoverWriterPort, exitWait time.Duration) error {
	// Go uses a pidfd where supported. Take the handle before rechecking the
	// registry and process identity, so a reused PID cannot redirect the signal.
	p, err := os.FindProcess(w.pid)
	if err != nil {
		if w.Gone(port) {
			return nil
		}
		return ErrTakeoverForkOnly
	}
	defer p.Release()

	current, err := ScanTakeoverWriters(id, profile, port)
	if err != nil {
		return ErrTakeoverForkOnly
	}
	if current.pid == 0 && w.Gone(port) {
		return nil
	}
	if current != w || !w.CanStop(port) {
		return ErrTakeoverChanged
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Signal this process only. The shell, other sessions and the desktop app keep running.
	if err := p.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return ErrTakeoverForkOnly
	}
	wait, cancel := context.WithTimeout(ctx, exitWait)
	defer cancel()
	for !w.Gone(port) {
		if !port.Sleep(wait, 100*time.Millisecond) {
			return ErrTakeoverForkOnly
		}
	}
	return nil
}
