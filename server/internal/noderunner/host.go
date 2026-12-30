package noderunner

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/procinfo"
)

// Options is the host's private launch configuration. Construct it with NewOptions.
type Options struct {
	dataDir, conv, binaryVersion string
	command                      []string
	orphanTimeout                time.Duration
	detachLimit                  time.Duration
	environment                  []string
	cwd                          string
	commandLine                  string
	runtime                      string
	ready                        func(runnerproto.Metadata) error
	cache                        cacheCapability // nil: the hosted runtime keeps no cache
	cachePolicy                  *assistantwire.CacheKeepalive
	inputGrace                   time.Duration // 0: inputLostGrace
}

// cacheCapability is a conversation's prompt-cache proxy, an optional capability of a hosted runtime: the host keeps
// it alive between the CLI's turns and after the CLI is released. A runtime launched without one (anything but a
// cached Claude conversation) leaves it nil, and the host is then a plain stdio host. cachewarm.Proxy implements it.
type cacheCapability interface {
	SetTripHandler(func())
	Input()
	Confirm(string)
	Forget()
	CloseListener()
	Discarded() bool
	Tripped() bool
	Tick(context.Context, time.Time, *assistantwire.CacheKeepalive, bool)
}

func NewOptions(dataDir, conv, version string, command []string) Options {
	return Options{dataDir: dataDir, conv: conv, binaryVersion: version, command: append([]string(nil), command...)}
}

// WithOrphanTimeout customizes the idle-only orphan hook for the host owner.
func (o Options) WithOrphanTimeout(d time.Duration) Options { o.orphanTimeout = d; return o }

type host struct {
	meta         runnerproto.Metadata
	journal      *journal
	child        *exec.Cmd
	stdin        io.WriteCloser
	inputMu      sync.Mutex
	inSeq        atomic.Uint64 // the last numbered input written to the child (runnerproto.Request.Seq)
	mu           sync.Mutex
	control      net.Conn
	holder       string // the Controller that attached last, connected or not
	idle         bool
	detached     time.Time
	detachLimit  time.Duration
	stop         chan struct{}
	stopOnce     sync.Once
	cache        cacheCapability
	cachePolicy  *assistantwire.CacheKeepalive
	cacheTripped chan struct{}
	tripOnce     sync.Once
	firstControl chan struct{}
	attachOnce   sync.Once
	childExited  bool
	launchAcked  bool
	childWaited  bool
	holdReplay   bool
	inputGrace   time.Duration
}

// inputLostGrace is how long an input the child could not take waits for the child's end before it is reported.
const inputLostGrace = 5 * time.Second

// controlWriteWait is how long the host waits for a controller to read before it drops it.
const controlWriteWait = 5 * time.Second

func (h *host) requestStop() { h.stopOnce.Do(func() { close(h.stop) }) }

// childStartError is Run's failure to start the child itself, as opposed to its own set-up (the launch handshake
// tells the two apart, runnerproto.LaunchFailureCode). Its text is the start's own.
type childStartError struct{ err error }

func (e *childStartError) Error() string { return e.err.Error() }
func (e *childStartError) Unwrap() error { return e.err }

// stopChild stops the child. The CLI a shell runs is not necessarily in the shell's group: with job control, an
// interactive zsh or bash starts it in a group of its own. A stop that signalled the shell's group alone and left stdin
// open let that CLI run on, holding the output pipes the runner reads to EOF before it waits for the child: the runner
// never reaped the shell, never reported the end and never exited, and the node kept the conversation running.
//
// So term closes stdin first, and a CLI waiting for input ends on EOF, as it does when a node stops a direct child;
// then it signals the shell's group (SIGTERM), as a node's stop does. Term does not reach the other groups: a CLI
// killed by SIGTERM under an interactive shell left the shell running until the kill, seconds later. Kill, the
// fallback a stop sends when term was not enough, signals every process group of the child's session first (SIGKILL,
// osproc.StopSession), so a CLI that neither read EOF nor ended is reached, and closes stdin after: closed first, a
// child that ends on EOF could exit cleanly before the signal and be reported as ended rather than killed. Call it only
// before the child is reaped.
func (h *host) stopChild(force bool) error {
	if force {
		err := osproc.StopSession(h.child.Process.Pid, true)
		_ = h.stdin.Close()
		return err
	}
	_ = h.stdin.Close()
	return osproc.StopGroup(h.child.Process.Pid, false)
}

// Run owns the CLI pipes and its private rendezvous until graceful shutdown.
// It never reads or writes conversation business state.
func Run(ctx context.Context, o Options) error {
	socket, metaPath, err := paths(o.dataDir, o.conv)
	if err != nil {
		return err
	}
	if len(o.command) == 0 {
		return errors.New("runner requires a child command")
	}
	root := filepath.Dir(socket)
	if err = os.MkdirAll(root, 0700); err != nil {
		return err
	}
	if err = privatePath(root, true); err != nil {
		return err
	}
	id := osproc.Identify(os.Getpid())
	if id.Start == "" {
		return errors.New("runner process identity unavailable")
	}
	// Never unlink an existing endpoint: another runner may own this conversation.
	ln, err := osproc.Listen("unix", socket)
	if err != nil {
		return err
	}
	// Keep the rendezvous name reserved until metadata and spill cleanup finish.
	// Automatic unlink on Close would let a replacement bind during client drain,
	// then an old cleanup could accidentally remove that replacement's socket.
	if unix, ok := ln.(*osproc.UnixListener); ok {
		unix.SetUnlinkOnClose(false)
	}
	// Record verified pre-metadata socket ownership so forced termination before
	// conv.json is published can safely reclaim this runner's stale socket.
	// Defer order is LIFO: remove ownerPath before unlinking socket so a replacement
	// runner cannot bind socket and lose its own stamp to this defer.
	ownerPath := socket + ".owner"
	_ = writeSocketOwner(ownerPath, os.Getpid(), id.Start)
	defer ln.Close()
	defer os.Remove(socket)
	defer os.Remove(ownerPath)
	if err = os.Chmod(socket, 0600); err != nil {
		return err
	}
	// The socket name is this runner's now: exit evidence an earlier runner of the conversation left is stale.
	endedPath := filepath.Join(root, o.conv+".ended")
	_ = os.Remove(endedPath)
	j, err := newJournal(filepath.Join(root, o.conv+".events"), MaxLogBytes)
	if err != nil {
		return err
	}
	defer os.RemoveAll(j.dir)
	h := &host{meta: runnerproto.Metadata{Conv: o.conv, PID: os.Getpid(), StartTime: id.Start, RunnerProtocol: runnerproto.Protocol, BinaryVersion: o.binaryVersion, Socket: socket, Runtime: o.runtime}, journal: j, cache: o.cache, cachePolicy: o.cachePolicy, cacheTripped: make(chan struct{}), stop: make(chan struct{}), firstControl: make(chan struct{}), detached: time.Now(), detachLimit: o.detachLimit, inputGrace: cmp.Or(o.inputGrace, inputLostGrace)}
	if h.cache != nil {
		h.cache.SetTripHandler(func() {
			h.tripOnce.Do(func() { close(h.cacheTripped) })
		})
	}
	h.child = exec.Command(o.command[0], o.command[1:]...)
	// The child starts as a node starts its own: on Unix a session and process group of its own (no controlling
	// terminal to stop it; stopChild signals every group of the session, so it reaches all the child starts). A runner
	// has no console (osproc.RunnerCommand), so on Windows the child gets a console without a window of its own: a plain
	// new console would open a Windows Terminal window for every hosted child (#24417).
	h.child.SysProcAttr = osproc.HostedChildAttr()
	h.child.Env, h.child.Dir = o.environment, o.cwd
	applyCommandLine(h.child, o.commandLine)
	h.stdin, err = h.child.StdinPipe()
	if err != nil {
		return err
	}
	defer h.stdin.Close()
	stdout, err := h.child.StdoutPipe()
	if err != nil {
		return err
	}
	defer stdout.Close()
	stderr, err := h.child.StderrPipe()
	if err != nil {
		return err
	}
	defer stderr.Close()
	if err = h.child.Start(); err != nil {
		return &childStartError{err: err}
	}
	h.meta.ChildPID = h.child.Process.Pid
	h.meta.ChildStartTime = osproc.Identify(h.child.Process.Pid).Start
	// Keep Wait after both pipe readers finish: exec.Wait otherwise closes pipes
	// before their last output has been consumed.
	pipeErrors := make(chan error, 2)
	var readers sync.WaitGroup
	readPipe := func(stream string, r io.Reader) {
		defer readers.Done()
		sc := bufio.NewScanner(r)
		lineMax := 1 << 20
		if stream == "stdout" {
			lineMax = 16 << 20
		}
		sc.Buffer(make([]byte, 4096), lineMax)
		for sc.Scan() {
			if stream == "stderr" && o.ready != nil {
				_, _ = os.Stderr.Write(append(append([]byte(nil), sc.Bytes()...), '\n'))
			}
			if err := j.append(stream, sc.Bytes()); err != nil {
				pipeErrors <- fmt.Errorf("runner %s journal: %w", stream, err)
				h.requestStop()
				return
			}
		}
		if sc.Err() != nil {
			pipeErrors <- fmt.Errorf("runner %s reader: %w", stream, sc.Err())
			h.requestStop()
		}
	}
	readers.Add(2)
	go readPipe("stdout", stdout)
	go readPipe("stderr", stderr)
	exited := make(chan error, 1)
	// The exit evidence is written before anything learns of the exit, and outlives this runner (recordEnded).
	// Only record exit evidence once the launch has been acknowledged so an aborted Launch never leaves orphaned <conv>.ended.
	go func() {
		readers.Wait()
		err := h.child.Wait()
		j.finish(err)
		h.mu.Lock()
		h.childWaited = true
		acked := h.launchAcked
		h.mu.Unlock()
		if acked {
			h.recordEnded(endedPath)
		}
		exited <- err
	}()
	defer func() {
		// A retained cache can outlive its CLI by an hour. Never signal a reused pid.
		if (osproc.ProcIdentity{Start: h.meta.ChildStartTime}).StillIs(h.child.Process.Pid) {
			_ = osproc.StopSession(h.child.Process.Pid, true)
		}
	}()
	data, err := json.Marshal(h.meta)
	if err != nil {
		return err
	}
	mf, err := os.OpenFile(metaPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		h.requestStop()
	} else {
		_, err = mf.Write(data)
		if ce := mf.Close(); err == nil {
			err = ce
		}
		defer os.Remove(metaPath)
	}
	if err != nil {
		_ = osproc.StopSession(h.child.Process.Pid, true)
		<-exited
		return err
	}
	// conv.json now owns the verified runner identity; drop the temporary pre-metadata stamp.
	_ = os.Remove(ownerPath)
	if o.ready != nil {
		if err := o.ready(h.meta); err != nil {
			_ = osproc.StopSession(h.child.Process.Pid, true)
			<-exited
			return err
		}
	}
	h.mu.Lock()
	h.launchAcked = true
	waited := h.childWaited
	h.mu.Unlock()
	if waited {
		h.recordEnded(endedPath)
	}
	var clients sync.WaitGroup
	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		for {
			c, e := ln.Accept()
			if e != nil {
				return
			}
			clients.Add(1)
			go func() { defer clients.Done(); h.serve(c) }()
		}
	}()
	if o.orphanTimeout <= 0 {
		o.orphanTimeout = 24 * time.Hour
	}
	interval := min(o.orphanTimeout, time.Minute)
	if o.detachLimit > 0 {
		interval = min(interval, time.Second)
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	var result error
	running := true
	childWait := exited
	ctxDone := ctx.Done()
	for running {
		select {
		case result = <-childWait:
			childWait = nil
			h.mu.Lock()
			h.childExited = true
			h.idle = true
			h.mu.Unlock()
			// A child can fail before bootstrap's caller dials. Keep the listener open
			// for its first controller so the existing startup diagnostics are delivered.
			if o.ready != nil {
				timer := time.NewTimer(5 * time.Second)
				select {
				case <-h.firstControl:
				case <-ctx.Done():
				case <-timer.C:
				}
				timer.Stop()
			}
			h.mu.Lock()
			hold := h.holdReplay
			h.mu.Unlock()
			if hold {
				// Exit evidence is not delivery. Keep accepting a successor until
				// its adapter owns the stream, bounded even if no node returns.
				time.AfterFunc(min(o.orphanTimeout, 15*time.Minute), h.retireReplay)
			}
			if h.cache == nil {
				running = hold
			} else {
				// The proxy belongs to the conversation. An idle CLI release must not
				// discard its confirmed request before the 55-minute cache refresh.
				h.cache.CloseListener()
				if !hold && h.cache.Discarded() {
					h.requestStop()
				}
			}
		case <-ctxDone:
			ctxDone = nil
			h.requestStop()
		case <-tick.C:
			h.expireDetached(time.Now())
			if h.cache != nil {
				h.mu.Lock()
				policy, idle := h.cachePolicy, h.idle
				h.mu.Unlock()
				go func() { h.cache.Tick(ctx, time.Now(), policy, idle); h.retireEmptyCache() }()
			}
			h.mu.Lock()
			orphan := h.control == nil && h.idle && time.Since(h.detached) >= o.orphanTimeout
			h.mu.Unlock()
			if orphan {
				h.requestStop()
			}
		case <-h.stop:
			h.mu.Lock()
			childExited := h.childExited
			h.mu.Unlock()
			if childExited {
				running = false
				continue
			}
			if h.childComplete() {
				// j.finish already ran before exited <- err was consumed by childWait;
				// drain exited without signaling a potentially reused child PID.
				result = <-exited
				if h.cache != nil {
					h.cache.CloseListener()
				}
				running = false
				continue
			}
			_ = h.stopChild(false)
			select {
			case result = <-exited:
			case <-time.After(5 * time.Second):
				_ = h.stopChild(true)
				result = <-exited
			}
			running = false
		}
	}
	ln.Close()
	<-acceptDone
	// Writers have deadlines, so a stalled or unauthenticated client cannot hold
	// cleanup forever. An attached reader receives all final output before exit.
	clients.Wait()
	for {
		select {
		case err := <-pipeErrors:
			result = errors.Join(result, err)
		default:
			return result
		}
	}
}

// A detached local companion gets three edge release budgets (20s each),
// including activation and rollback. A busy child has the same deadline.
func (h *host) expiredLocked(now time.Time) bool {
	return h.detachLimit > 0 && h.control == nil && now.Sub(h.detached) >= h.detachLimit
}

func (h *host) expireDetached(now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.expiredLocked(now) {
		h.requestStop()
	}
}

// Commit expiry and controller replacement under the same lock, before
// sending Ready. A late connection cannot revive a retiring child.
func (h *host) claimController(c net.Conn, controller string, reattach bool, now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.detachLimit > 0 {
		if h.expiredLocked(now) {
			h.requestStop()
		}
		select {
		case <-h.stop:
			return false
		default:
		}
	}
	if reattach && controller != h.holder {
		return false
	}
	if h.control != nil {
		h.control.Close()
	}
	h.control, h.holder = c, controller
	return true
}

func (h *host) serve(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	dec := json.NewDecoder(io.LimitReader(c, maxFrame))
	var hello runnerproto.Handshake
	if err := dec.Decode(&hello); err != nil {
		return
	}
	var writeMu sync.Mutex
	send := func(e runnerproto.Event) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = c.SetWriteDeadline(time.Now().Add(controlWriteWait))
		return json.NewEncoder(c).Encode(e)
	}
	identity := osproc.ProcIdentity{Start: hello.StartTime}
	if hello.Conv != h.meta.Conv || hello.PID != h.meta.PID || hello.StartTime != h.meta.StartTime || hello.Protocol != runnerproto.Protocol || !identity.StillIs(hello.PID) {
		_ = send(runnerproto.Event{Type: runnerproto.EventError, Message: "runner identity or protocol mismatch"})
		return
	}
	if !hello.NoReplay {
		if _, _, _, err := h.journal.read(hello.LastSeq); err != nil {
			_ = send(runnerproto.Event{Type: runnerproto.EventError, Message: err.Error()})
			return
		}
	}
	if !h.claimController(c, hello.Controller, hello.Reattach, time.Now()) {
		_ = send(runnerproto.Event{Type: runnerproto.EventError, Message: "another controller took this one's place"})
		return
	}
	if hello.NoReplay {
		// The shutdown controller deliberately abandons the replay cursor.
		h.mu.Lock()
		h.holdReplay = false
		exited := h.childExited
		h.mu.Unlock()
		if exited {
			h.retireReplay()
		}
	}
	defer func() {
		h.mu.Lock()
		if h.control == c {
			h.control = nil
			h.detached = time.Now()
		}
		h.mu.Unlock()
	}()
	_ = c.SetReadDeadline(time.Now().Add(90 * time.Second))
	if send(runnerproto.Event{Type: runnerproto.EventReady, Seq: h.journal.last(), InSeq: h.inSeq.Load(), Reattach: true}) != nil {
		return
	}
	h.attachOnce.Do(func() { close(h.firstControl) })
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer c.Close()
		// Bound each control frame, rather than the lifetime of a persistent stream.
		sc := bufio.NewScanner(io.MultiReader(dec.Buffered(), c))
		sc.Buffer(make([]byte, 4096), maxFrame)
		for sc.Scan() {
			if len(sc.Bytes()) == 0 {
				continue
			}
			var r runnerproto.Request
			if json.Unmarshal(sc.Bytes(), &r) != nil {
				_ = send(runnerproto.Event{Type: runnerproto.EventError, Message: "invalid control frame"})
				return
			}
			_ = c.SetReadDeadline(time.Now().Add(90 * time.Second))
			var err error
			switch r.Type {
			case runnerproto.RequestCache:
				if h.cache != nil {
					var control runnerproto.CacheControl
					if json.Unmarshal(r.Data, &control) == nil && control.Action == "tick" {
						h.mu.Lock()
						h.cachePolicy = control.Policy
						h.idle = control.Idle
						h.mu.Unlock()
					}
					if control.Action == "tick" {
						// A provider refresh must not block input, heartbeats or cancellation.
						go func(r runnerproto.Request) {
							e := applyCache(h.cache, r.Data)
							discarded := h.cache.Discarded()
							tripped := h.cache.Tripped()
							msg := ""
							if e != nil {
								msg = "cache control failed"
							}
							_ = send(runnerproto.Event{Type: runnerproto.EventCache, Token: r.Token, Message: msg, Discarded: discarded, Tripped: tripped})
							h.retireEmptyCache()
						}(r)
					} else {
						if control.Action == "close" {
							h.requestStop()
						} else {
							err = applyCache(h.cache, r.Data)
							h.retireEmptyCache()
						}
					}
				}
			case runnerproto.RequestInput:
				// A numbered input at or below the last one written already reached the child: a controller replaying
				// its queue after a handover or a rollback (sessionhost.Input). An unnumbered one is always written.
				h.inputMu.Lock()
				if r.Seq == 0 || r.Seq > h.inSeq.Load() {
					h.mu.Lock()
					h.idle = false
					h.mu.Unlock()
					_, err = h.stdin.Write(r.Data)
					if err == nil && r.Seq > 0 {
						h.inSeq.Store(r.Seq)
					}
				}
				h.inputMu.Unlock()
				if err != nil {
					go h.reportLostInput(err, send)
					err = nil
				}
			case runnerproto.RequestHeartbeat:
				if r.HoldReplay != nil {
					h.mu.Lock()
					if h.control == c {
						h.holdReplay = *r.HoldReplay
					}
					// The journal can announce exit before Run consumes childWait.
					retire := h.control == c && !h.holdReplay
					h.mu.Unlock()
					if retire && h.childComplete() {
						h.retireReplay()
					}
				}
				err = send(runnerproto.Event{Type: runnerproto.EventHeartbeat})
			case runnerproto.RequestIdle:
				h.mu.Lock()
				h.idle = r.Idle
				h.mu.Unlock()
			case runnerproto.RequestExitIdle:
				h.mu.Lock()
				idle := h.idle
				h.mu.Unlock()
				if idle {
					h.requestStop()
				} else {
					err = errors.New("runner child is busy")
				}
			case runnerproto.RequestSignal:
				if h.childComplete() {
					break
				}
				switch r.Signal {
				case "term":
					err = h.stopChild(false)
				case "kill":
					err = h.stopChild(true)
				default:
					err = errors.New("unsupported runner signal")
				}
			default:
				err = errors.New("unsupported runner request")
			}
			if err != nil {
				if send(runnerproto.Event{Type: runnerproto.EventError, Message: err.Error()}) != nil {
					return
				}
			}
		}
	}()
	if hello.NoReplay {
		for {
			ended, wake := h.journal.status()
			if ended {
				_ = send(runnerproto.Event{Type: runnerproto.EventExit, Message: h.journal.exitStatus(), ExitCode: h.child.ProcessState.ExitCode()})
				if h.cache != nil {
					select {
					case <-done:
					case <-h.stop:
					}
				}
				return
			}
			select {
			case <-done:
				return
			case <-wake:
			}
		}
	}
	cursor := hello.LastSeq
	var trippedCh <-chan struct{}
	if h.cache != nil {
		trippedCh = h.cacheTripped
	}
	notifyTripped := func() bool {
		if trippedCh == nil {
			return true
		}
		select {
		case <-trippedCh:
			trippedCh = nil
			return send(runnerproto.Event{Type: runnerproto.EventCache, Discarded: h.cache.Discarded(), Tripped: true}) == nil
		default:
			return true
		}
	}
	for {
		events, wake, ended, err := h.journal.read(cursor)
		if err != nil {
			_ = send(runnerproto.Event{Type: runnerproto.EventError, Message: err.Error()})
			return
		}
		// A trip goes out before output read after it: the proxy trips before it answers the CLI's failed request, so
		// whatever the CLI wrote about that failure (its turn's error result) reaches the node after the trip, and the
		// node's result reader recycles the conversation instead of keeping a CLI whose proxy no longer forwards.
		if !notifyTripped() {
			return
		}
		for _, e := range events {
			if send(e) != nil {
				return
			}
			cursor = e.Seq
		}
		if len(events) > 0 {
			continue
		}
		if ended {
			if !notifyTripped() {
				return
			}
			_ = send(runnerproto.Event{Type: runnerproto.EventExit, Message: h.journal.exitStatus(), ExitCode: h.child.ProcessState.ExitCode()})
			h.mu.Lock()
			hold := h.holdReplay
			h.mu.Unlock()
			if h.cache == nil && hold {
				select {
				case <-done:
				case <-h.stop:
				}
			}
			if h.cache != nil {
				for {
					select {
					case <-done:
						return
					case <-h.stop:
						return
					case <-trippedCh:
						trippedCh = nil
						if send(runnerproto.Event{Type: runnerproto.EventCache, Discarded: h.cache.Discarded(), Tripped: true}) != nil {
							return
						}
					}
				}
			}
			return
		}
		select {
		case <-done:
			return
		case <-trippedCh:
			trippedCh = nil
			if send(runnerproto.Event{Type: runnerproto.EventCache, Discarded: h.cache.Discarded(), Tripped: true}) != nil {
				return
			}
		case <-wake:
		}
	}
}

func ReadMetadata(path string) (runnerproto.Metadata, error) {
	var m runnerproto.Metadata
	b, e := os.ReadFile(path)
	if e == nil {
		e = json.Unmarshal(b, &m)
	}
	if e == nil && (m.RunnerProtocol != runnerproto.Protocol || m.StartTime == "" || m.PID < 2) {
		e = fmt.Errorf("invalid runner metadata")
	}
	if e == nil && m.ChildStartTime != "" {
		// Normalize legacy pre-upgrade osproc start formats ("ticks:", "usec:", "ft:")
		// at the read boundary into procinfo's canonical StartMark format. Malformed
		// non-empty values stay non-empty so callers still reject them instead of
		// degrading to an unmarked PID check. StartTime retains its stored wire form so
		// Handshake still matches a live pre-upgrade runner across an upgrade.
		if canonical, ok := procinfo.CanonicalStartMark(m.ChildStartTime); ok {
			m.ChildStartTime = canonical
		}
	}
	return m, e
}

// recordEnded writes the child's exit evidence (runnerproto.Ended) to path, readable by this account only. Run never
// removes it: a node process that did not watch the child end counts the session finished by it, and the names'
// owner removes it with the others (Settle, Prepared.Wait, Reclaim). A failure only loses the evidence: a session
// without it is not counted finished, and a handover that needed it rolls back instead of losing track of it.
func (h *host) recordEnded(path string) {
	code := -1
	if h.child.ProcessState != nil {
		code = h.child.ProcessState.ExitCode()
	}
	data, err := json.Marshal(runnerproto.Ended{
		Conv: h.meta.Conv, PID: h.meta.PID, StartTime: h.meta.StartTime,
		ChildPID: h.meta.ChildPID, ChildStartTime: h.meta.ChildStartTime, Runtime: h.meta.Runtime,
		ExitCode: code, OutSeq: h.journal.last(), InSeq: h.inSeq.Load(),
	})
	if err != nil {
		return
	}
	_ = writePrivate(path, data)
}

func (h *host) retireReplay() {
	h.mu.Lock()
	h.holdReplay = false
	h.mu.Unlock()
	if h.cache == nil || h.cache.Discarded() {
		h.requestStop()
	}
}

func (h *host) retireEmptyCache() {
	h.mu.Lock()
	exited := h.childExited && !h.holdReplay
	h.mu.Unlock()
	if exited && h.cache != nil && h.cache.Discarded() {
		h.requestStop()
	}
}

// reportLostInput reports an input the child could not take (err), unless the child ends within the grace. A child
// that exits closes its stdin first, so the input written right after fails; its exit event, sent after everything it
// wrote, says more than this error. Sent at once, the error could overtake that output, and the node stops reading at
// the first error: a CLI that exited at start lost the lines saying why (#25596). A child that closed its stdin and
// lives on is still reported.
func (h *host) reportLostInput(err error, send func(runnerproto.Event) error) {
	if h.journal.waitEnded(h.inputGrace) {
		return
	}
	_ = send(runnerproto.Event{Type: runnerproto.EventError, Message: err.Error()})
}

func (h *host) childComplete() bool {
	h.journal.mu.Lock()
	defer h.journal.mu.Unlock()
	return h.journal.ended
}
