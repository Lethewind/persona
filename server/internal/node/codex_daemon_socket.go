package node

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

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
	return codexdaemon.RestartDaemon(ctx, cli, dir, home)
}

// Keep the original refusal on any uncertainty. Reserve even failed attempts so discovery cannot loop.
func (n *Node) healCodexDaemonSocket(ctx context.Context, home string) error {
	r := n.codices
	if r == nil {
		return codexdaemon.SocketGone(canonicalCodexHome(home, n.home), nil)
	}
	restart := n.codexDaemonRestart
	if restart == nil {
		restart = n.restartCodexDaemon
	}
	return codexdaemon.HealSocket(ctx, home, codexdaemon.HealPorts{
		CanonicalHome: func(h string) string { return canonicalCodexHome(h, n.home) },
		HasActiveTurn: n.codexHomeHasActiveTurn,
		ReserveRestart: func(canon string, interval time.Duration) bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			if time.Since(r.daemonRestarts[canon]) < interval {
				return false
			}
			if r.daemonRestarts == nil {
				r.daemonRestarts = map[string]time.Time{}
			}
			r.daemonRestarts[canon] = time.Now()
			return true
		},
		Restart:        restart,
		RestartTimeout: 10 * time.Second,
		Logf:           n.logf,
		OnHealed: func(canon string) {
			// Drop only this home's stale connections; the daemon has disconnected them already.
			var remotes []*codexRemote
			r.mu.Lock()
			for id, c := range r.remotes {
				if canonicalCodexHome(c.spec.Home, n.home) == canon {
					remotes = append(remotes, c)
					c.queues.Retire()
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
		},
	})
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
	if len(argv) > 0 && filepath.Base(argv[0]) != "codex" && !shellcmd.AssignRe.MatchString(argv[0]) {
		return false
	}
	return codexdaemon.OnSharedDaemon(argv, n.bin, codexstart.OwnProcess(argv), codexOnRemote(argv))
}
