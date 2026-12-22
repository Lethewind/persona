package cursor

import (
	"context"
	"os/exec"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

// SetACPCommandForTest overrides the factory that spawns the cursor-agent ACP
// subprocess and returns a restore function. Node white-box integration tests
// inject the deterministic in-process fake ACP server through it, since the
// bridge reads the package-global factory at spawn time.
func SetACPCommandForTest(fn func(context.Context, string) (*exec.Cmd, error)) func() {
	orig := cursorACPCommand
	cursorACPCommand = fn
	return func() { cursorACPCommand = orig }
}

// The remaining setters let node white-box tests override package globals the
// extracted code reads. A node-side `var x = cursor.EX` alias is a value copy,
// so assigning that alias cannot reach this package; tests must go through the
// setter for the global the production code actually reads. Each returns a
// restore function.

func SetHookBuildForTest(fn func(context.Context, string) (string, error)) func() {
	orig := cursorHookBuild
	cursorHookBuild = fn
	return func() { cursorHookBuild = orig }
}

func SetACPIdleTimeoutForTest(d time.Duration) func() {
	orig := cursorACPIdleTimeout
	cursorACPIdleTimeout = d
	return func() { cursorACPIdleTimeout = orig }
}

func SetApprovalWaitForTest(d time.Duration) func() {
	orig := cursorApprovalWait
	cursorApprovalWait = d
	return func() { cursorApprovalWait = orig }
}

func SetWatchEveryForTest(d time.Duration) func() {
	orig := cursorWatchEvery
	cursorWatchEvery = d
	return func() { cursorWatchEvery = orig }
}

// Test seam exposing unexported Cursor internals to the node-package white-box
// integration tests. Production code never calls these.

// Session field accessors. The getters are lock-free so a white-box test can
// hold MuLockForTest across a consistent multi-field snapshot, matching the
// pre-extraction direct field reads under s.mu.
func (s *cursorACPSession) MuLockForTest()   { s.mu.Lock() }
func (s *cursorACPSession) MuUnlockForTest() { s.mu.Unlock() }
func (s *cursorACPSession) SetStatusForTest(v string) {
	s.status = v
}
func (s *cursorACPSession) IDForTest() string                               { return s.id }
func (s *cursorACPSession) CwdForTest() string                              { return s.cwd }
func (s *cursorACPSession) ModeForTest() string                             { return s.mode }
func (s *cursorACPSession) ProcForTest() *cursorACPProc                     { return s.proc }
func (s *cursorACPSession) ToolCallsForTest() map[string]*cursorACPToolCall { return s.toolCalls }

// Proc constructor.
func NewProcForTest(closed bool, closeErr error, done chan struct{}) *cursorACPProc {
	return &cursorACPProc{closed: closed, closeErr: closeErr, done: done}
}

// Bridge seam methods.
func (b *cursorACPBridge) GetOrDiscoverSessionForTest(id string) (*cursorACPSession, error) {
	return b.getOrDiscoverSession(id)
}
func (b *cursorACPBridge) RefreshForTest(force bool)                { b.refresh(force) }
func (b *cursorACPBridge) ReclaimIfIdleForTest(s *cursorACPSession) { b.reclaimIfIdle(s) }

func (b *cursorACPBridge) BridgeMuForTest() *sync.Mutex                  { return &b.mu }
func (b *cursorACPBridge) SessionsForTest() map[string]*cursorACPSession { return b.sessions }
func (b *cursorACPBridge) PeerForTest() any                              { return b.peer }
func (b *cursorACPBridge) HomeForTest() string                           { return b.home }

// Bridge constructor with the fields the white-box tests set directly.
func NewBridgeForTest(home string) *cursorACPBridge {
	b := newCursorACPBridge(home, nil, func(string, ...any) {})
	return b
}

// Additional accessors for the node white-box tests.
func (s *cursorACPSession) LoadedForTest() bool   { return s.loaded }
func (s *cursorACPSession) StoppingForTest() bool { return s.stopping }

var ErrProcUnavailableForTest = errCursorACPProcUnavailable

func (b *cursorACPBridge) SetPeerForTest(p any) { b.peer = p.(*rpc.Peer) }

func (s *cursorACPSession) ModelForTest() string            { return s.model }
func (s *cursorACPSession) EffortForTest() string           { return s.effort }
func (s *cursorACPSession) SetProcForTest(p *cursorACPProc) { s.proc = p }

func (s *cursorACPSession) ACPModeForTest() string { return s.acpMode }
