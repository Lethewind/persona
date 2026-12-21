// Package apprun owns one long-lived Codex-family "traex app-server --stdio"
// subprocess and its correlated JSON-RPC client. The process is started once
// and multiplexes threads over one stdio connection.
package apprun

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/nwverse/persona/integrations/codex-sdk-go/appserver"
)

// Config configures the app-server process.
type Config struct {
	// Bin is the executable (or the test binary re-executing the fake).
	Bin string
	// Args are prepended before the fixed "app-server --stdio" arguments.
	Args []string
	// Home is the TRAE home, exported as TRAE_HOME for the child.
	Home string
	// Env is extra environment for the child.
	Env []string
	// Stderr receives the child's stderr; nil defaults to os.Stderr.
	Stderr io.Writer
	// StartTimeout bounds the initialize handshake.
	StartTimeout time.Duration
	// NewClient builds the protocol client with the plugin's handlers after
	// the stdio transport is created.
	NewClient func(tr appserver.Transport) *appserver.Client
}

// Server is a running app-server subprocess plus client.
type Server struct {
	cfg Config

	mu              sync.Mutex
	cmd             *exec.Cmd
	stdin           io.WriteCloser
	stdout          *os.File
	closeStdoutOnce sync.Once
	client          *appserver.Client
	exitErr         error
	exitDone        chan struct{}
	runDone         chan struct{}
	closed          bool
}

func (s *Server) closeStdout() {
	s.closeStdoutOnce.Do(func() {
		if s.stdout != nil {
			_ = s.stdout.Close()
		}
	})
}

// Start launches the subprocess, runs the read loop and performs the
// initialize handshake.
func Start(ctx context.Context, cfg Config) (*Server, error) {
	if cfg.Bin == "" {
		return nil, errors.New("apprun: empty binary")
	}
	if cfg.StartTimeout <= 0 {
		cfg.StartTimeout = 15 * time.Second
	}
	args := append(append([]string{}, cfg.Args...), "app-server", "--stdio")
	cmd := exec.Command(cfg.Bin, args...)
	cmd.Env = append(os.Environ(), cfg.Env...)
	if cfg.Home != "" {
		cmd.Env = append(cmd.Env, "TRAE_HOME="+cfg.Home)
	}
	setProcessGroup(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	// Own the child's stdout pipe explicitly instead of cmd.StdoutPipe so
	// cmd.Wait reaping the child never closes the read end before client.Run
	// drains buffered trailing frames.
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	cmd.Stdout = stdoutW
	stderr := cfg.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdoutW.Close()
		_ = stdoutR.Close()
		return nil, fmt.Errorf("apprun: start %s: %w", cfg.Bin, err)
	}
	_ = stdoutW.Close()

	s := &Server{
		cfg:      cfg,
		cmd:      cmd,
		stdin:    stdin,
		stdout:   stdoutR,
		exitDone: make(chan struct{}),
		runDone:  make(chan struct{}),
	}
	go func() {
		err := cmd.Wait()
		s.mu.Lock()
		s.exitErr = err
		s.mu.Unlock()
		close(s.exitDone)
	}()

	tr := appserver.NewStdioTransport(stdoutR, stdin)
	client := cfg.NewClient(tr)
	if client == nil {
		_ = stdin.Close()
		s.closeStdout()
		killProcessGroupForce(cmd)
		<-s.exitDone
		return nil, errors.New("apprun: NewClient returned nil")
	}
	s.client = client
	go func() {
		defer func() {
			s.closeStdout()
			close(s.runDone)
		}()
		_ = client.Run()
	}()

	handshakeCtx, cancel := context.WithTimeout(ctx, cfg.StartTimeout)
	defer cancel()
	if _, err := client.Handshake(handshakeCtx, appserver.ClientInfo{
		Name:    "persona-ext-traex",
		Title:   "Persona TRAE driver",
		Version: "0.1.0",
	}, true); err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("apprun: handshake: %w", err)
	}
	return s, nil
}

// Client returns the correlated app-server client.
func (s *Server) Client() *appserver.Client { return s.client }

// PID returns the child process id, or 0 before start/after exit.
func (s *Server) PID() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cmd == nil || s.cmd.Process == nil {
		return 0
	}
	return s.cmd.Process.Pid
}

// Exited reports whether the child process has been reaped.
func (s *Server) Exited() bool {
	select {
	case <-s.exitDone:
		return true
	default:
		return false
	}
}

// WaitExit blocks until the child exits or the timeout elapses.
func (s *Server) WaitExit(timeout time.Duration) error {
	select {
	case <-s.exitDone:
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.exitErr
	case <-time.After(timeout):
		return errors.New("apprun: process did not exit in time")
	}
}

// Close terminates the client and the whole child process group and waits for
// the process to finish. It is idempotent.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		<-s.exitDone
		return nil
	}
	s.closed = true
	cmd := s.cmd
	stdin := s.stdin
	client := s.client
	s.mu.Unlock()

	// Closing stdin gives the child a clean EOF so its read loop exits.
	if stdin != nil {
		_ = stdin.Close()
	}
	if client != nil {
		_ = client.Close()
		drainTimer := time.NewTimer(2 * time.Second)
		select {
		case <-s.runDone:
		case <-drainTimer.C:
		}
		drainTimer.Stop()
	}
	if cmd != nil && cmd.Process != nil {
		killProcessGroup(cmd)
		exitTimer := time.NewTimer(3 * time.Second)
		select {
		case <-s.exitDone:
		case <-exitTimer.C:
			killProcessGroupForce(cmd)
			<-s.exitDone
		}
		exitTimer.Stop()
	}
	s.closeStdout()
	if client != nil {
		// Closing stdout unblocks a pending ReadFrame immediately, while a
		// synchronous event handler blocked on downstream I/O cannot be
		// cancelled by closing stdout; keep the final drain bounded so Close
		// and crash recovery never hang.
		finalTimer := time.NewTimer(time.Second)
		select {
		case <-s.runDone:
		case <-finalTimer.C:
		}
		finalTimer.Stop()
	}
	return nil
}
