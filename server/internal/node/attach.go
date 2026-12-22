package node

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/errreport"
	"github.com/nwverse/persona/server/internal/hooks"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionexec/assistant"
)

// A resident node (`personad node --attach`, run by launchd in the user's login session on a Mac) and a relay
// (`personad node --stdio`, what the hub starts over ssh) share the work: when a resident node is listening, the relay
// only pipes the ssh connection to it, and the resident node serves it. Everything the node starts (the assistant's
// claude, its key helper) then runs in the login session, where the login keychain is unlocked: an ssh session
// can't read it, so a claude whose API key comes from the keychain fails to authenticate there (docs/server/server.md).
//
// No resident node listening: --stdio serves the connection itself, as before. The hub doesn't know the difference.

// AttachSocketPath is where a resident node listens for relays.
func AttachSocketPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(identity.SocketDir(home), "node-attach.sock")
}

// Relay pipes r / w to a resident node if one is listening. ok is false when there is none (the caller serves the
// connection itself); otherwise it returns when either side closes.
func Relay(ctx context.Context, r io.Reader, w io.Writer) (ok bool, err error) {
	path := AttachSocketPath()
	c, err := dialResident(ctx, path, residentRestartWait)
	if err != nil {
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		if residentRunLocked(path) {
			return true, fmt.Errorf("resident node holds %s.run but cannot be reached: %w", path, err)
		}
		return false, nil
	}
	defer c.Close()
	// hub -> node: when ssh's stdin ends, half-close so the node sees EOF and finishes. node -> hub decides when the
	// relay is over: everything the node wrote must reach the hub, even after the hub stopped sending.
	go func() { _, _ = io.Copy(c, r); _ = c.(*net.UnixConn).CloseWrite() }()
	back := make(chan error, 1)
	go func() {
		// A stalled resident can accept into its backlog without ever serving.
		// Bound the initial response only. Once bytes arrive the relay is a stream.
		_ = c.SetReadDeadline(time.Now().Add(residentReplyWait))
		r := bufio.NewReader(c)
		if _, err := r.Peek(1); err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				err = fmt.Errorf("resident node did not answer on %s: %w", path, err)
			}
			back <- err
			return
		}
		_ = c.SetReadDeadline(time.Time{})
		_, err := io.Copy(w, r)
		back <- err
	}()
	select {
	case <-ctx.Done():
		return true, ctx.Err()
	case err := <-back:
		return true, err
	}
}

// residentRestartWait: how long a relay waits for a resident node that is restarting (its socket is there, nobody
// answers: it is exec'ing a new binary, cmd/personad runResident) before serving the connection itself. Serving it
// here would put the assistant's conversations under this process, which ends with the hub's connection.
var residentRestartWait = 8 * time.Second

var residentReplyWait = 15 * time.Second

// residentRunLocked checks contention; fallback still takes the lock at bind
// time. Opening a missing lock would create one even for a relay-only caller.
func residentRunLocked(path string) bool {
	if _, err := os.Stat(path + ".run"); err != nil {
		return false
	}
	release, err := link.LockFile(path+".run", false)
	if err == nil {
		release()
	}
	return errors.Is(err, link.ErrLocked)
}

// dialResident retries while the socket refuses or its run lock is held. An
// installation without a resident can serve standalone immediately.
func dialResident(ctx context.Context, path string, wait time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	restarting := false
	for {
		dialer := net.Dialer{Timeout: 2 * time.Second}
		c, err := dialer.DialContext(ctx, "unix", path)
		if err == nil {
			return c, nil
		}
		restarting = restarting || connectionRefused(err)
		if ctx.Err() != nil || !(restarting || residentRunLocked(path)) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// residentProgram and residentVersion are what the resident node of this process runs as (SetResident), for standby's
// answer to ping while no Node serves (spool_standby.go).
var residentProgram, residentVersion atomic.Value

// SetResident says which program and build the resident node of this process is (nodecmd runResident, before Attach).
func SetResident(program, version string) {
	residentProgram.Store(program)
	residentVersion.Store(version)
}

// AttachWithTransport runs the resident's three protocols. A new manager
// connection replaces only the session that answers local requests.
func AttachWithTransport(ctx context.Context, newNode func() (*Node, error), extra <-chan net.Conn, runtimes *RuntimeHost, transport *ResidentTransport) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	config := transport.config
	logger := log.New(errreport.Stderr, "node: ", log.LstdFlags|log.Lmsgprefix)
	logf := logger.Printf
	sp := hooks.OpenSpool(filepath.Join(config.DataDir, hooks.SpoolFile))
	sb := newStandby(sp, logf)
	sb.reload = transport.reload
	services, stopLocal := transport.sockets.startLocal(ctx, config, runtimes, sb, logf)
	defer stopLocal()

	relayed := make(chan net.Conn)
	attachDone := make(chan struct{})
	go func() {
		defer close(attachDone)
		defer close(relayed)
		transport.sockets.serve(ctx, config.AttachPath, logf, nil, func(c net.Conn, _ *socketBinding) {
			select {
			case relayed <- c:
			case <-ctx.Done():
				_ = c.Close()
			}
		})
	}()
	defer func() {
		cancel()
		<-attachDone
	}()

	// Process-long Resident kernel (issue-33387 Wave6-1): the node-free L1 aggregate owns the execution
	// directory and the injectable generic slots. It is shared by every Node generation.
	kernel := resident.New(filepath.Join(config.DataDir, "run", "perm-occurrences.json"))
	defer kernel.HandoverHold().Close()
	// Process-long singleton: publish the empty recovery table before any process handoff, shared by keeper and all Nodes (#33387).
	recoveryReg := assistantrecovery.NewRegistry[*assistantTurnRecovery]()
	keeper := newAssistantKeeper()
	keeper.recovery = recoveryReg
	// The directory and switch share are process-long singletons injected into every new Node.
	directory := kernel.Directory()
	switches := &switchShare{sessions: assistant.NewSessions(directory)}
	carry := &connectionCarry{
		bg:         &bgCarry{},
		finished:   &finishedCarry{},
		ownerLines: newOwnerLineReport(filepath.Join(config.DataDir, ownerLinesFile), logf),
	}
	var filesOnce sync.Once  // generated local configuration belongs to the process
	var mu sync.Mutex        // cur is published for resume and unread carry
	var served chan struct{} // closed when the connection being served has ended
	var cur *attached        // the connection being served (attach_resume.go)
	var current context.CancelFunc
	var wg sync.WaitGroup
	// Finish the last periodic snapshot before the keeper transfers ownership.
	wg.Go(func() { recordRunners(ctx, keeper) })
	defer keeper.stopAll() // after the last connection handed them over: this resident node is ending
	defer carry.ownerLines.stop()
	defer wg.Wait()
	defer cancel() // cancel a served connection before waiting for it
	// A new transport is served once its first line says what it is (attach_resume.go): read beside the loop, so one
	// that says nothing holds up no other. Connections still replace each other in the order they came: one that came
	// before the connection served, and spoke after it, is let go (an attempt the manager gave up on).
	peeked := make(chan peekedConn)
	stopped := make(chan struct{}) // this loop returned: a peek still going lets its transport go
	defer close(stopped)
	var came, servedCame uint64 // transports in the order they came; the one of the connection served
	peek := func(c net.Conn, at uint64) {
		first, rest, err := readFirstLine(c)
		select {
		case peeked <- peekedConn{c: c, came: at, first: first, rest: rest, err: err}:
		case <-ctx.Done():
			c.Close()
		case <-stopped:
			c.Close()
		}
	}
	for {
		var c net.Conn
		var ok bool
		var first []byte
		var rest io.Reader
		var at uint64 // when c came (came)
		select {
		case <-ctx.Done():
			return nil
		case c, ok = <-relayed:
			if !ok {
				return nil
			}
			came++
			go peek(c, came)
			continue
		case c, ok = <-extra:
			if !ok {
				extra = nil // that way is gone; relays go on
				continue
			}
			came++
			go peek(c, came)
			continue
		case f := <-peeked:
			c, first, rest, at = f.c, f.first, f.rest, f.came
			if f.err != nil && !errors.Is(f.err, bufio.ErrTooLong) {
				// It ended, or said nothing in time, before a whole first line: not a manager's connection (one cut
				// while asking to resume included), and it must not replace the connection kept.
				_ = c.Close()
				continue
			}
		}
		if req, ok := rpc.ParseResume(first); ok { // the manager takes its connection back (attach_resume.go)
			mu.Lock()
			a := cur
			mu.Unlock()
			var err error = rpc.ErrResumeRefused
			if a != nil {
				err = a.resume(req, c, rest)
			}
			switch {
			case err == nil:
				logf("connection resumed on a new transport")
			case errors.Is(err, rpc.ErrResumeRefused):
				_ = rpc.RefuseResume(c, req)
				_ = c.Close()
				logf("refused to resume a connection this node does not have")
			default: // the new transport failed while answering: the connection waits for the next
				_ = c.Close()
				logf("resuming on a new transport: %v", err)
			}
			continue
		}
		if at < servedCame {
			_ = c.Close()
			logf("let go a connection that came before the one served")
			continue
		}
		servedCame = at
		a := &attached{conn: c}
		reader := connReader{Reader: io.MultiReader(bytes.NewReader(first), rest), a: a}
		// What the previous connection wrote that its manager may not have read, taken before it is let go: a next
		// manager asks for it in node.info (unread_carry.go).
		mu.Lock()
		was := cur
		mu.Unlock()
		var unread *unreadCarry
		if was != nil {
			unread = was.unreadOf()
		}
		if current != nil {
			current() // the previous connection's node shuts down; its hooks retry on the new one (hooks.go)
		}
		cctx, cancel := context.WithCancel(ctx)
		current = cancel
		wg.Add(1)
		mu.Lock()
		prev, done := served, make(chan struct{})
		served, cur = done, a
		mu.Unlock()
		began := time.Now()
		go func() {
			defer wg.Done()
			defer func() {
				if time.Since(began) >= time.Minute {
					sb.managerSeen(time.Now())
				}
			}()
			defer close(done)
			defer a.end(errReplaced)
			defer cancel()
			if prev != nil { // let the previous session finish its carry and spool writes
				select {
				case <-prev:
				case <-time.After(10 * time.Second):
				}
			}
			if cctx.Err() != nil {
				return
			}
			n, err := newNode()
			if err != nil {
				logf("%v", err)
				return
			}
			filesOnce.Do(n.prepareAgentFiles)
			cc := *carry // per-connection copy: unread is this replacement's one-shot DTO
			cc.unread = unread
			cc.adopt(n)
			n.share.Store(switches)
			n.resident = kernel // the shared process-long kernel (resident package)
			// W6-3b: Claude plugin permission ledger and session-level active-ask
			// book outlive this Connection generation. Every Node of the process
			// binds the same tables before serving plugin/hook requests.
			n.ccPlugins.bindPermLedger(kernel.Approvals())
			n.activeAsksShared = kernel.ActiveAsks()
			n.keeperState = keeper   // conversations go on from one connection to the next (assistant_keep.go)
			n.recovery = recoveryReg // the same cross-generation table the keeper uses
			n.spool = sp             // what standby took goes to this connection first (spool.go)
			// The connection outlives a transport that ends, for the manager to resume (attach_resume.go). It writes on c
			// until a resume gives its frame writer the new transport (rpc.Peer.AcceptResume).
			n.resumeWindow, n.onPeer = resumeWindow, a.setPeer
			go func() { <-cctx.Done(); a.end(errReplaced) }() // a replaced connection stops at once, a waiting one too
			if err := n.Serve(cctx, reader, c, services); err != nil && !errors.Is(err, io.EOF) && cctx.Err() == nil {
				n.logger.Printf("connection ended: %v", err)
			}
			carry.handOver(n)
		}()
	}
}
