package node

import (
	"cmp"
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
)

// Orca's structured sessions (docs/integrations/orca.md "Structured sessions"): Orca's own chats around Claude
// Code, Codex and its other providers, with no terminal, so not the Orca host's (orcahost lists terminals). While
// the machine's engine is Orca the node runs a bridge for them in its own process: a runtime (runtimes.go) on one end
// of a pipe into the runtime host, Orca's agentSession.* on the other. The bridge lists every local chat (worktree.ps,
// and the chat tabs for a chat with no turn yet), a Claude chat's content being its Claude transcript here
// (runtimetranscript.go), a Codex chat a Codex thread (runtimecodex.go) and every other chat's content Orca's journal
// (orcahost/bridge_items.go); it sends, interrupts, closes, sets modes, puts Orca's pending approvals and questions on the
// phone as cards, and keeps listing the chats closed in Orca from its book (agentexec/termhost/orca/book.go).

// orcaRuntimeID is the bridge's runtime id: its sessions' space kind, the Orca host's too, so a worktree's chats and
// terminals share one space.
const (
	orcaRuntimeID = proto.EngineOrca
	// orcaBridgeRestart is the wait before the bridge runs again after its connection ended.
	orcaBridgeRestart = 2 * time.Second
	// defaultOrcaTabsPoll is how often the bridge reads the chat tabs, for chats with no turn yet (worktree.ps lists the rest).
	defaultOrcaTabsPoll = 5 * time.Second
)

var (
	// orcaBridgePoll is how often the bridge reads worktree.ps (unchanged answers are a few bytes) and, for sessions
	// waiting for an answer, their pending requests. Kept swappable for hostorca_update_test.go.
	orcaBridgePoll = 1500 * time.Millisecond
	// orcaBotsPoll is how often the bridge reads the bots: an item is answered by a person, so seconds do not matter.
	// Kept swappable for hostorca_live_test.go.
	orcaBotsPoll = 20 * time.Second
	// orcaBookPath is the book's file; "" keeps it in memory only. Kept swappable for hostorca_test.go TestMain.
	orcaBookPath = orca.BookPath
)

// orcaBridgeState is the bridge the runtime host runs (setOrcaBridge).
type orcaBridgeState struct {
	// lifecycleMu serializes start/stop transitions across unlocked waits (<-done); always acquired before mu.
	lifecycleMu sync.Mutex
	mu          sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
	// instance is the runtime.hello instance of the bridge's current connection ("" between connections): the update
	// inventory tells the built-in bridge from any other runtime by it (orcaBridgeInstance).
	instance string
	// tabsPoll overrides defaultOrcaTabsPoll for tests when positive.
	tabsPoll time.Duration
	// bots answers the agentbot calls, with or without a bridge; it has its own locks.
	bots orcahost.NodeBots
}

func (b *orcaBridgeState) setTabsPoll(d time.Duration) {
	b.mu.Lock()
	b.tabsPoll = d
	b.mu.Unlock()
}

func (b *orcaBridgeState) tabsPollInterval() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	return cmp.Or(max(b.tabsPoll, 0), defaultOrcaTabsPoll)
}

// orcaBridgeInstance is the hello instance of the built-in Orca bridge's current connection, "" when none runs.
func (rh *RuntimeHost) orcaBridgeInstance() string {
	if rh == nil {
		return ""
	}
	rh.orca().mu.Lock()
	defer rh.orca().mu.Unlock()
	return rh.orca().instance
}

// setOrcaBridge runs the bridge (on) or stops it (off). Called whenever a hub connection says which engine the
// machine uses.
func (rh *RuntimeHost) setOrcaBridge(on bool) {
	if !on {
		rh.stopOrcaBridge("the engine is not Orca any more")
		return
	}
	b := rh.orca()
	b.lifecycleMu.Lock()
	defer b.lifecycleMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cancel != nil {
		return
	}
	ctx, cancel := rh.bridgeContext()
	done := make(chan struct{})
	b.cancel, b.done = cancel, done
	go rh.orcaBridgeLoop(ctx, done)
}

func (rh *RuntimeHost) stopOrcaBridge(reason string) {
	b := rh.orca()
	rh.stopEngineBridge("orca", &b.lifecycleMu, &b.mu, &b.cancel, &b.done, reason)
}

// orcaBridgeLoop runs the bridge until ctx ends, again after its connection ends.
func (rh *RuntimeHost) orcaBridgeLoop(ctx context.Context, done chan struct{}) {
	defer close(done)
	c := orcaClient()
	for ctx.Err() == nil {
		err := rh.runOrcaBridge(ctx, c)
		if ctx.Err() != nil {
			return
		}
		rh.logger.Printf("orca bridge: %v (again in %s)", err, orcaBridgeRestart)
		select {
		case <-ctx.Done():
		case <-time.After(orcaBridgeRestart):
		}
	}
}

// runOrcaBridge connects one bridge to the runtime host through a pipe and runs it until either end goes.
func (rh *RuntimeHost) runOrcaBridge(ctx context.Context, c *orcahost.Runtime) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	hostEnd, bridgeEnd := net.Pipe()
	go func() {
		rh.serveConn(ctx, hostEnd, "")
		cancel()
	}()
	instance := newUUID()
	local := orcaBridgeLocal{orca.OpenBook(orcaBookPath()), rh}
	defer rh.setOrcaBotHomes(nil) // the bridge's connection ended: nothing folds until it reads the bots again
	defer rh.setOrcaChats(nil)    // and no worker folds under a chat until it lists them again
	rh.orca().mu.Lock()
	rh.orca().instance = instance
	rh.orca().mu.Unlock()
	defer func() {
		rh.orca().mu.Lock()
		if rh.orca().instance == instance {
			rh.orca().instance = ""
		}
		rh.orca().mu.Unlock()
	}()
	bridge := orcahost.NewBridge(c, bridgeEnd, local, rh.logger.Printf)
	defer rh.orca().bots.Runs(bridge)()
	return bridge.Run(ctx, rh.version, instance, orcaBridgePoll, rh.orca().tabsPollInterval(), orcaBotsPoll)
}

type orcaBridgeLocal struct {
	*orca.Book
	runtime *RuntimeHost
}

func (local orcaBridgeLocal) NoteChat(entry orcawire.BookEntry, now time.Time) orcawire.BookEntry {
	return local.Book.Note(entry, now)
}

func (local orcaBridgeLocal) NameChat(orcaID, name string) { local.Book.Name(orcaID, name) }

func (local orcaBridgeLocal) Flush()                               { local.Book.Flush(time.Now(), true) }
func (local orcaBridgeLocal) ForgetChat(orcaID string)             { local.Book.Forget(orcaID) }
func (local orcaBridgeLocal) PublishChats(chats map[string]string) { local.runtime.setOrcaChats(chats) }
func (local orcaBridgeLocal) PublishBotHomes(h *orcahost.BotHomes) { local.runtime.setOrcaBotHomes(h) }
func (l orcaBridgeLocal) BotsChanged(c map[string]proto.BotRef)    { l.OfBots(c, l.runtime.tellOrcaBots) }
func (local orcaBridgeLocal) Watched(id string) bool {
	_, ok := local.runtime.reg.watches.Load().Watched(id)
	return ok
}
func (orcaBridgeLocal) Preview(text string) string                    { return runtimeextras.BridgePreview(text) }
func (orcaBridgeLocal) Images(images []proto.Image) ([]string, error) { return orca.Images(images) }
func (orcaBridgeLocal) Pictures(paths []string) []proto.Image         { return orca.Pictures(paths) }
func (orcaBridgeLocal) ToolSummary(name string, input json.RawMessage) string {
	return toolSummary(name, input)
}
func (orcaBridgeLocal) ReadonlyStartUnsupported() error { return readonlyStartUnsupported() }
func (orcaBridgeLocal) PicturePreview(img *proto.Image, size int) (*proto.Image, error) {
	return filelocal.PreviewSessionImage(img, size)
}
func (orcaBridgeLocal) RealPath(path string) string { return realPath(path) }
func (orcaBridgeLocal) LauncherModelLimit() int     { return maxLauncherModels }
func (orcaBridgeLocal) StartPrefix() string         { return orca.StartPrefix }
func (orcaBridgeLocal) StartID(requested string) string {
	return orca.StartID(requested, func() string { return strings.ReplaceAll(newUUID(), "-", "") })
}

// orcaBotCall answers a call about the computer's bots or whose chats are theirs, and refuses one about a chat of a bot in a blocked folder, whoever has it.
func (n *Node) orcaBotCall(ctx context.Context, method string, raw json.RawMessage) (_ any, _ error, done bool) {
	dirs := n.claudeDirsOwner()
	if !strings.HasPrefix(method, "agentbot.") {
		return orca.AboutChats(ctx, method, raw, orcaBookPath, n.orcaBotHomes(), n.sessionFolder, dirs)
	}
	bots := new(orcahost.NodeBots)
	if n.runtimeHost != nil {
		bots = &n.runtimeHost.orca().bots
	}
	answer, err := bots.Handle(ctx, method, raw, orcaClient, n.orcaChatSessions(), orca.KeptBotQuestions(orcaBookPath()), n.inventory.Probe, n.notifySessionsSoon,
		orcahost.BlocksChats(n.sessionBlocked, n.sessionCwd, dirs.BlocksAgents))
	return answer, err, true
}

// tellOrcaBots has the manager read this computer's bots again (agentbot.roster): what it answers changed.
func (rh *RuntimeHost) tellOrcaBots() {
	if n := rh.current(); n != nil && n.runtimePeer() != nil {
		_ = n.runtimePeer().Notify(proto.EventOrcaBotsChanged, map[string]any{})
	}
}

// setOrcaBotHomes keeps what folds under the bots' Home Chats and has the session list pushed again.
func (rh *RuntimeHost) setOrcaBotHomes(homes *orcahost.BotHomes) {
	if old := rh.orcaBots.Swap(homes); old.Same(homes) {
		return
	}
	if n := rh.current(); n != nil {
		n.notifySessionsSoon()
	}
}

// orcaBotHomes is what folds under the bots' Home Chats on this computer now; nil without an Orca bridge.
func (n *Node) orcaBotHomes() *orcahost.BotHomes {
	if n.runtimeHost == nil {
		return nil
	}
	return n.runtimeHost.orcaBots.Load()
}
