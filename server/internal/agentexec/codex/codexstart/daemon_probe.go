package codexstart

import (
	"context"
	"errors"
	"net"
	"os"
	"time"
)

// SocketProbePorts are the OS socket boundaries the daemon-start decision uses.
type SocketProbePorts = socketProbePorts

type socketProbePorts struct {
	// ResolveSocket maps a recognized Codex alias to its real socket path.
	ResolveSocket func(socket string) (string, error)
	// Lstat stats the socket path.
	Lstat func(name string) (os.FileInfo, error)
	// Private checks the socket is private (not group/world accessible).
	Private func(path string) error
	// Refused reports whether a dial error means the connection was refused.
	Refused func(err error) bool
}

// DaemonNeedsStart reports whether the app-server control socket is missing or
// stale enough to warrant Codex's serialized daemon start. It never removes the
// socket or restarts the daemon itself: a refused connection lets Codex handle
// a stale socket or wait for an already-starting daemon.
func DaemonNeedsStart(ctx context.Context, socket string, p SocketProbePorts) bool {
	path, err := p.ResolveSocket(socket)
	if err != nil {
		return errors.Is(err, os.ErrNotExist) // the recognized Codex alias has lost its target
	}
	if _, err := p.Lstat(path); err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	if err := p.Private(path); err != nil {
		return false
	}
	conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "unix", path)
	if err != nil {
		return p.Refused(err)
	}
	conn.Close()
	return false
}
