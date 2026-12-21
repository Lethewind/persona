package node

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdaemon"
)

const codexDaemonRestartInterval = codexdaemon.RestartInterval

// The shared daemon can outlive every task worktree. Codex creates its own home if needed.
func (n *Node) codexDaemonDir() string {
	return codexdaemon.StableDir([]string{n.home, n.dir}, dirExists)
}

func (n *Node) restartCodexDaemon(ctx context.Context, home string) error {
	dir := n.codexDaemonDir()
	if dir == "" {
		return errors.New("no stable working directory for the Codex daemon")
	}
	cli := codexAppCLIOnDisk()
	if cli == "" {
		return exec.ErrNotFound
	}
	cmd := exec.CommandContext(ctx, cli, "app-server", "daemon", "restart")
	cmd.Dir = dir
	cmd.Env = codexdaemon.RestartEnv(os.Environ(), home)
	cmd.WaitDelay = time.Second
	return cmd.Run()
}

// Keep the original refusal on any uncertainty. Reserve even failed attempts so discovery cannot loop.
func (n *Node) healCodexDaemonSocket(ctx context.Context, home string) error {
	home = canonicalCodexHome(home, n.home)
	gone := codexDaemonSocketGone(home)
	if gone == nil {
		return nil
	}
	r := n.codices
	if r == nil || ctx.Err() != nil || n.codexHomeHasActiveTurn(home) {
		return gone
	}
	r.mu.Lock()
	if time.Since(r.daemonRestarts[home]) < codexDaemonRestartInterval {
		r.mu.Unlock()
		return gone
	}
	if r.daemonRestarts == nil {
		r.daemonRestarts = map[string]time.Time{}
	}
	r.daemonRestarts[home] = time.Now()
	r.mu.Unlock()
	// Recheck after reserving: a hook or daemon notification may have arrived during the first scan.
	if n.codexHomeHasActiveTurn(home) || ctx.Err() != nil {
		return gone
	}
	restart := n.codexDaemonRestart
	if restart == nil {
		restart = n.restartCodexDaemon
	}
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := restart(rctx, home); err != nil {
		n.logf("codex daemon restart: %v", err)
		return gone
	}
	if codexDaemonSocketGone(home) != nil {
		return gone
	}
	// Drop only this home's stale connections; the daemon has disconnected them already.
	var remotes []*codexRemote
	r.mu.Lock()
	for id, c := range r.remotes {
		if canonicalCodexHome(c.spec.Home, n.home) == home {
			remotes = append(remotes, c)
			delete(r.remotes, id)
			r.retryBook.Forget(id)
		}
	}
	r.mu.Unlock()
	for _, c := range remotes {
		c.close()
	}
	select {
	case r.reconnect <- struct{}{}:
	default:
	}
	n.notifyCodex()
	return nil
}

// A shared app-server daemon (0.163 and later) that is still running but whose control socket is gone takes no new
// client: every plain `codex` then exits with "failed to connect to …/app-server-control.sock: No such file or
// directory", printing the tail of the daemon's own log first (old lines, other ports), and a start from the phone
// waits its full minute for a thread that never comes. The socket lives in /tmp (codex-daemon-<uid>), where a cleanup
// can remove it under a daemon that runs for weeks (2026-11-14). The daemon keeps its existing clients, so a
// `codex exec` check and the node's own connection still work; only new TUIs fail.

// codexOnSharedDaemon: a start with argv runs its thread on the shared daemon (plain codex or an alias without the
// flags that keep it in its own process, and not on an app-server of its own). A managed launcher (personad launch)
// passes its provider with -c and runs in its own process.
func (n *Node) codexOnSharedDaemon(argv []string) bool {
	return codexdaemon.OnSharedDaemon(argv, n.bin, codexOwnProcess(argv), codexOnRemote(argv))
}

// codexDaemonSocketGone reports a missing control socket target while a daemon PID file names a live process
// of this user. The error names the fix. Without a daemon or a dangling Codex alias, it returns nil.
func codexDaemonSocketGone(home string) error {
	return codexdaemon.SocketGone(home, codexSocketPath)
}

func codexHasLiveDaemonPID(home string) bool { return codexdaemon.HasLiveDaemonPID(home) }
