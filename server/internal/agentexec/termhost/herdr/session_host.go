// PTY session host (sessionhost.KindPTY) over herdr panes, extracted from
// internal/node/sessionhost_herdr.go. The node binds PaneSource to its herdr
// host; the cursor bookkeeping, stream framing and handover semantics live here.

package herdr

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"slices"
	"sync"

	herdrapi "github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

// SessionHost is the pty session host (sessionhost.KindPTY): the terminal Agents running in herdr panes, as one
// inventory with the stdio host's headless sessions, so a hot handover lists, digests and verifies them too. herdr's
// server holds every pane in a process of its own, so a node that exits leaves them running; this host only reports
// them and checks that each is still the same pane after the handover.
//
// The facts: a session is one pane with a detected agent; its Conv is the pane id as the host hands it out (bare for
// the own server, "@<session>:<id>" for a named one), its Runtime "terminal:<agent>", its child the pane's shell (pid
// and start mark: a herdr server that restarted gave the pane a new shell, and Verify sees a
// different process), and its AdapterBlob the pane id and the herdr session name. Detach has nothing to let go of,
// Attach is a new herdr client of the pane, Probe asks herdr for the pane and Release closes it.
//
// OutSeq is the screen sequence: a pane has no output journal, and an attached client starts from a full redraw, so
// the sequence carries on across attachments (the cursor it was attached at plus herdr's frame sequence) instead of
// resuming bytes. InSeq is the last input this node typed into the pane, so a queue replayed after a handover or a
// rollback types nothing twice.
type SessionHost struct {
	src PaneSource
	// startMark reads a process's start mark (procinfo.StartMark); tests replace it.
	startMark func(pid int) string
	// optional: a herdr that does not answer the listing holds no panes (the writing side: a machine without herdr
	// still hands its headless sessions over). Unset, it fails the listing (the reading side, whose snapshot lists
	// panes it must find).
	optional bool

	mu      sync.Mutex
	cursors map[sessionhost.ConvID]sessionhost.Cursor
}

// PaneSource is what the pty session host needs of herdr; the node's herdrPanes is the adapter over its herdr host.
type PaneSource interface {
	// AgentPanes are the panes with a detected, usable agent, across the own server and the named sessions.
	AgentPanes(ctx context.Context) ([]host.Agent, error)
	// OwnSession is the name of the herdr session the node's own server runs as (its panes' ids are bare).
	OwnSession() string
	// PaneShell is the pane's shell pid (0 when herdr reports none) and the server instance it runs under; found is
	// false when herdr no longer has the pane.
	PaneShell(ctx context.Context, pane string) (pid int, server string, found bool, err error)
	// Observe streams the pane's screen to fn until ctx ends or herdr stops.
	Observe(ctx context.Context, pane string, fn func(host.Frame)) error
	// SendText types text into the pane.
	SendText(ctx context.Context, pane, text string) error
	// ClosePane closes the pane, ending what runs in it.
	ClosePane(ctx context.Context, pane string) error
}

// paneBlob is a pty session's AdapterBlob: the pane id in its herdr server and that server's session name.
type paneBlob struct {
	Pane    string `json:"pane"`
	Session string `json:"session"`
}

// PaneBlob is the exported alias of paneBlob for the node adapter and tests.
type PaneBlob = paneBlob

// runtimePrefix starts a terminal Agent's Runtime.
const runtimePrefix = "terminal:"

var _ sessionhost.Host = (*SessionHost)(nil)

// NewSessionHost is the pty session host over src.
func NewSessionHost(src PaneSource) *SessionHost {
	return &SessionHost{src: src, startMark: procinfo.StartMark, cursors: map[sessionhost.ConvID]sessionhost.Cursor{}}
}

// SetStartMark replaces the process start-mark reader (tests).
func (h *SessionHost) SetStartMark(mark func(pid int) string) { h.startMark = mark }

// SetOptional records whether an unanswerable herdr listing yields no panes instead of failing.
func (h *SessionHost) SetOptional(optional bool) { h.optional = optional }

// Optional reports whether the host treats an unanswerable listing as no panes.
func (h *SessionHost) Optional() bool { return h.optional }

// SetSource replaces the pane source (tests swap in a down source).
func (h *SessionHost) SetSource(src PaneSource) { h.src = src }

func (h *SessionHost) Kind() sessionhost.Kind { return sessionhost.KindPTY }

// Launch is not this host's: a terminal Agent starts through the node's start path (host.Launcher), which picks the
// pane, types the command and waits for the agent.
func (h *SessionHost) Launch(context.Context, sessionhost.LaunchSpec) (sessionhost.Ref, error) {
	return sessionhost.Ref{}, errors.New("herdr session host: terminal Agents start through the node's start path")
}

// List is every pane herdr holds with a detected agent, from herdr's own answers. A pane that closed between the
// listing and its shell lookup is left out: it is no longer held.
func (h *SessionHost) List(ctx context.Context) ([]sessionhost.Hosted, error) {
	agents, err := h.src.AgentPanes(ctx)
	if err != nil {
		if h.optional {
			log.Printf("node: herdr session host: no panes listed for the handover: %v", err)
			return nil, nil
		}
		return nil, err
	}
	out := make([]sessionhost.Hosted, 0, len(agents))
	for _, a := range agents {
		if a.Agent == "" || a.RestoreFailed || a.PaneID == "" {
			continue
		}
		pid, server, found, err := h.src.PaneShell(ctx, a.PaneID)
		if err != nil {
			return nil, fmt.Errorf("herdr pane %s: %w", a.PaneID, err)
		}
		if !found {
			continue
		}
		session, bare := herdrapi.SplitID(a.PaneID)
		if session == "" {
			session = h.src.OwnSession()
		}
		blob, err := json.Marshal(PaneBlob{Pane: bare, Session: session})
		if err != nil {
			return nil, err
		}
		conv := sessionhost.ConvID(a.PaneID)
		cur := h.cursor(conv)
		out = append(out, sessionhost.Hosted{
			Conv: conv, Runtime: runtimePrefix + a.Agent, HostImpl: sessionhost.ImplHerdr,
			HostStart: server, ChildPID: pid, ChildStart: h.mark(pid),
			OutSeq: cur.OutSeq, InSeq: cur.InSeq, Phase: sessionhost.PhaseRunning, AdapterBlob: blob,
		})
	}
	return out, nil
}

// Attach becomes a client of the pane again from cursor: the pane must still be there, its screen comes as frames
// numbered after cursor.OutSeq, and inputs at or below cursor.InSeq are dropped.
func (h *SessionHost) Attach(ctx context.Context, ref sessionhost.Ref, cursor sessionhost.Cursor) (sessionhost.Stream, error) {
	_, _, found, err := h.src.PaneShell(ctx, string(ref.Conv))
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("herdr pane %s is gone", ref.Conv)
	}
	h.advance(ref.Conv, cursor.OutSeq, cursor.InSeq)
	return &paneStream{h: h, conv: ref.Conv, base: h.cursor(ref.Conv).OutSeq}, nil
}

// Detach lets go of nothing (herdr keeps the pane whoever is attached) and returns where this node's clients stood.
func (h *SessionHost) Detach(ref sessionhost.Ref) (sessionhost.Cursor, error) {
	return h.cursor(ref.Conv), nil
}

// Probe asks herdr for the pane: alive with its shell while herdr has it; a pane herdr no longer has is neither alive
// nor exited with evidence, so a handover that lost it fails its verification.
func (h *SessionHost) Probe(ctx context.Context, ref sessionhost.Ref) (sessionhost.Health, error) {
	pid, _, found, err := h.src.PaneShell(ctx, string(ref.Conv))
	if err != nil || !found {
		return sessionhost.Health{}, err
	}
	cur := h.cursor(ref.Conv)
	return sessionhost.Health{Alive: true, ChildPID: pid, ChildStart: h.mark(pid), OutSeq: cur.OutSeq, InSeq: cur.InSeq}, nil
}

// Release closes the pane. A pane already gone is released.
func (h *SessionHost) Release(ctx context.Context, ref sessionhost.Ref, _ string) error {
	if _, _, found, err := h.src.PaneShell(ctx, string(ref.Conv)); err == nil && !found {
		h.forget(ref.Conv)
		return nil
	}
	if err := h.src.ClosePane(ctx, string(ref.Conv)); err != nil {
		return err
	}
	h.forget(ref.Conv)
	return nil
}

func (h *SessionHost) mark(pid int) string {
	if pid <= 0 {
		return ""
	}
	return h.startMark(pid)
}

func (h *SessionHost) cursor(conv sessionhost.ConvID) sessionhost.Cursor {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cursors[conv]
}

// advance moves the pane's cursor forward, never back.
func (h *SessionHost) advance(conv sessionhost.ConvID, out, in uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cur := h.cursors[conv]
	h.cursors[conv] = sessionhost.Cursor{OutSeq: max(cur.OutSeq, out), InSeq: max(cur.InSeq, in)}
}

func (h *SessionHost) forget(conv sessionhost.ConvID) {
	h.mu.Lock()
	delete(h.cursors, conv)
	h.mu.Unlock()
}

// paneStream is one herdr client of a pane. Its screen starts on the first Next (a full redraw, then changes);
// Close ends the client and leaves the pane running.
type paneStream struct {
	h    *SessionHost
	conv sessionhost.ConvID
	base uint64 // the screen sequence the stream was attached at: herdr's frame sequences are added to it

	once   sync.Once
	cancel context.CancelFunc
	frames chan sessionhost.Frame
	done   chan struct{}
	err    error // why the observer stopped, once done is closed
}

var _ sessionhost.Stream = (*paneStream)(nil)

func (s *paneStream) start() {
	s.once.Do(func() {
		ctx, cancel := context.WithCancel(context.Background())
		s.cancel = cancel
		s.frames = make(chan sessionhost.Frame, 16)
		s.done = make(chan struct{})
		go func() {
			defer close(s.done)
			err := s.h.src.Observe(ctx, string(s.conv), func(f host.Frame) {
				if f.Seq <= 0 {
					return
				}
				data, err := base64.StdEncoding.DecodeString(f.Data) // herdr sends a frame's bytes in base64
				if err != nil {
					data = []byte(f.Data)
				}
				frame := sessionhost.Frame{Seq: s.base + uint64(f.Seq), Data: data}
				select {
				case s.frames <- frame:
				case <-ctx.Done():
				}
			})
			if err == nil {
				err = io.EOF
			}
			s.err = err
		}()
	})
}

// Next is the next screen frame, numbered after the cursor the stream was attached at.
func (s *paneStream) Next(ctx context.Context) (sessionhost.Frame, error) {
	s.start()
	select {
	case f := <-s.frames:
		s.h.advance(s.conv, f.Seq, 0)
		return f, nil
	case <-s.done:
		select {
		case f := <-s.frames:
			s.h.advance(s.conv, f.Seq, 0)
			return f, nil
		default:
		}
		return sessionhost.Frame{}, s.err
	case <-ctx.Done():
		return sessionhost.Frame{}, ctx.Err()
	}
}

// Write types one input into the pane once: an input at or below the last one typed is dropped.
func (s *paneStream) Write(ctx context.Context, in sessionhost.Input) error {
	if in.Seq != 0 && in.Seq <= s.h.cursor(s.conv).InSeq {
		return nil
	}
	if err := s.h.src.SendText(ctx, string(s.conv), string(in.Data)); err != nil {
		return err
	}
	s.h.advance(s.conv, 0, in.Seq)
	return nil
}

// Close ends this client; the pane keeps running.
func (s *paneStream) Close() error {
	s.once.Do(func() {}) // a stream never read starts no observer
	if s.cancel != nil {
		s.cancel()
		<-s.done
	}
	return nil
}

// HandoverHosts is the one registration point of the session hosts a handover
// coordinator lists: the stdio host first, then the pty host when present (nil:
// the node drives no herdr).
func HandoverHosts(stdio sessionhost.Host, pty *SessionHost) []sessionhost.Host {
	if pty == nil {
		return []sessionhost.Host{stdio}
	}
	return []sessionhost.Host{stdio, pty}
}

// WriteHosts lists pty only when targetPTY: the image the snapshot is for takes
// herdr panes over, so it never writes an entry that image has no host for.
func WriteHosts(stdio sessionhost.Host, pty *SessionHost, targetPTY bool) []sessionhost.Host {
	if !targetPTY {
		pty = nil
	}
	return HandoverHosts(stdio, pty)
}

// ReadHosts lists pty only when snap lists a pty entry. A snapshot an image
// without the pty host wrote lists none, and the panes herdr holds are then not
// this handover's: verifying them would find them unexpected.
func ReadHosts(stdio sessionhost.Host, pty *SessionHost, snap sessionhost.Snapshot) []sessionhost.Host {
	if !SnapshotListsPTY(snap) {
		pty = nil
	}
	return HandoverHosts(stdio, pty)
}

// SnapshotListsPTY reports whether snap has an entry the pty host holds.
func SnapshotListsPTY(snap sessionhost.Snapshot) bool {
	return slices.ContainsFunc(append(slices.Clone(snap.Entries), snap.Companions...), IsPTYEntry)
}

// IsPTYEntry reports whether e is held by the pty host (a herdr pane): taking
// it over only checks the pane and closes the stream; it is never rebuilt as a
// headless runtime nor released by the stdio host.
func IsPTYEntry(e sessionhost.Hosted) bool { return e.HostImpl.Kind() == sessionhost.KindPTY }
