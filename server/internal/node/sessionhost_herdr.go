package node

import (
	"context"
	"errors"
	"sync/atomic"

	termherdr "github.com/nwverse/persona/server/internal/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

// The pty session host, cursor bookkeeping and pane stream live in termhost/herdr; aliases keep handover wiring and white-box tests on historical names, and herdrPanes is the narrow PaneSource adapter.
type herdrSessionHost = termherdr.SessionHost

type herdrPaneSource = termherdr.PaneSource

type herdrPaneBlob = termherdr.PaneBlob

func newHerdrSessionHost(src herdrPaneSource) *herdrSessionHost {
	return termherdr.NewSessionHost(src)
}

// herdrPanes is herdrPaneSource over the node's herdr host and its named sessions.
type herdrPanes struct{ h *herdrHost }

func (p herdrPanes) AgentPanes(ctx context.Context) ([]host.Agent, error) { return p.h.Agents(ctx) }

func (p herdrPanes) OwnSession() string { return p.h.OwnSession() }

// PaneShell takes a pane of a named session that stopped for a pane herdr no longer has.
func (p herdrPanes) PaneShell(ctx context.Context, pane string) (int, string, bool, error) {
	t, err := p.h.Target(ctx, pane)
	if errors.Is(err, errNoSuchSession) {
		return 0, "", false, nil
	}
	if err != nil {
		return 0, "", false, err
	}
	pid, _, err := t.Client().PaneShellProcesses(ctx, t.PaneID())
	if herdr.IsErrorCode(err, "pane_not_found") {
		return 0, "", false, nil
	}
	if err != nil {
		return 0, "", false, err
	}
	return pid, t.Client().ServerID(), true, nil
}

func (p herdrPanes) Observe(ctx context.Context, pane string, fn func(host.Frame)) error {
	ref := host.PaneRef{Kind: host.Herdr, ID: pane}
	cols, rows, err := p.h.PaneSize(ctx, ref)
	if err != nil {
		return err
	}
	return p.h.Observe(ctx, ref, cols, rows, fn)
}

func (p herdrPanes) SendText(ctx context.Context, pane, text string) error {
	return p.h.SendText(ctx, host.PaneRef{Kind: host.Herdr, ID: pane}, text)
}

func (p herdrPanes) ClosePane(ctx context.Context, pane string) error {
	t, err := p.h.Target(ctx, pane)
	if err != nil {
		return err
	}
	return t.Client().PaneClose(ctx, t.PaneID())
}

// PTYHandoverSupported: this image lists herdr panes in handover snapshots and takes them over (pty_handover).
const PTYHandoverSupported = true

// handoverTargetPTY records whether the image the next hot exit hands over to takes herdr panes over.
var handoverTargetPTY atomic.Bool

func SetHandoverTargetPTY(ok bool) { handoverTargetPTY.Store(ok) }

// handoverHerdr is n's herdr host for the resident hot exit, nil when it drives none.
var handoverHerdr atomic.Pointer[herdrHost]

func (n *Node) handoverHerdr() *herdrHost {
	if n == nil || n.hosts == nil {
		return nil
	}
	h, _ := n.hosts.Get(host.Herdr).(*herdrHost)
	return h
}

func exitHerdr(procs []*assistantProc) *herdrHost {
	for _, p := range procs {
		if owner := p.owner.Load(); owner != nil {
			return owner.handoverHerdr()
		}
	}
	return handoverHerdr.Load()
}

// handoverSessionHosts is the one registration point of the session hosts a handover coordinator lists.
func handoverSessionHosts(stdio sessionhost.Host, pty *herdrSessionHost) []sessionhost.Host {
	return termherdr.HandoverHosts(stdio, pty)
}

// ptyHostOver is the pty host over herdrs, nil when there is no herdr host; optional marks the writing side's host (a herdr that does not answer holds no panes).
func ptyHostOver(herdrs *herdrHost, optional bool) *herdrSessionHost {
	if herdrs == nil {
		return nil
	}
	pty := newHerdrSessionHost(herdrPanes{h: herdrs})
	pty.SetOptional(optional)
	return pty
}

// handoverWriteHosts lists the pty host only when the image the snapshot is for takes herdr panes over.
func handoverWriteHosts(stdio sessionhost.Host, herdr *herdrHost) []sessionhost.Host {
	target := handoverTargetPTY.Load()
	if !target {
		return writeSessionHosts(stdio, nil, false)
	}
	return writeSessionHosts(stdio, ptyHostOver(herdr, true), target)
}

// handoverReadHosts takes a written snapshot over (Resume, TakeBack) via n's herdr.
func handoverReadHosts(stdio sessionhost.Host, snap sessionhost.Snapshot, herdr *herdrHost) []sessionhost.Host {
	if !snapshotListsHerdr(snap) {
		return handoverSessionHosts(stdio, nil)
	}
	return readSessionHosts(stdio, ptyHostOver(herdr, false), snap)
}

func readSessionHosts(stdio sessionhost.Host, pty *herdrSessionHost, snap sessionhost.Snapshot) []sessionhost.Host {
	return termherdr.ReadHosts(stdio, pty, snap)
}

func writeSessionHosts(stdio sessionhost.Host, pty *herdrSessionHost, targetPTY bool) []sessionhost.Host {
	return termherdr.WriteHosts(stdio, pty, targetPTY)
}

func snapshotListsHerdr(snap sessionhost.Snapshot) bool { return termherdr.SnapshotListsPTY(snap) }

func isPTYEntry(e sessionhost.Hosted) bool { return termherdr.IsPTYEntry(e) }
