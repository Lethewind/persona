package node

import (
	"context"
	"encoding/json"
	"os"

	"github.com/nwverse/persona/server/internal/localpath"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	assistantmemory "github.com/nwverse/persona/server/internal/node/assistant/memory"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	toolMemoryRead  = nodeassistant.MemoryReadTool
	toolMemoryWrite = nodeassistant.MemoryWriteTool
)

func isMemoryTool(name string) bool {
	return nodeassistant.IsMemoryTool(name)
}

// recordedRuntimeSessionCwd keeps the session/runtime lookup on the node side:
// the projected state and runtime rows are owned by the root stores.
func (n *Node) recordedRuntimeSessionCwd(session string) string {
	if n == nil || session == "" {
		return ""
	}
	if n.state != nil {
		if st, ok := n.state.Get(session); ok && st.Cwd() != "" {
			return st.Cwd()
		}
	}
	if n.runtimes != nil {
		if row, _, ok := n.runtimes.rowOf(session); ok && row.Cwd != "" {
			return row.Cwd
		}
	}
	return ""
}

func (n *Node) sessionAllowsMemoryTools(session string) (string, bool) {
	if n == nil || session == "" {
		return "", false
	}
	return nodeassistant.SessionAllowsMemoryTools(w123MemoryDeps{n}, session)
}

// localMemoryOff applies the owner's assistant.auto_memory switch.
func (n *Node) localMemoryOff(ctx context.Context, cwd string) bool {
	return nodeassistant.OneMemory(cwd) && n.sharedMemoryOff(ctx)
}

func (n *Node) sharedMemoryOff(ctx context.Context) bool {
	return n.assistantLark(ctx).AutoMemoryOff
}

func (n *Node) primaryMemoryWriter(ctx context.Context) bool {
	return n.assistantLark(ctx).PrimaryMemoryWriter
}

func (n *Node) memoryTools() []proto.Tool {
	return nodeassistant.MemoryTools()
}

func (n *Node) assistantMemoryTool(_ context.Context, tool, session string, raw json.RawMessage) proto.ToolResult {
	if n == nil || session == "" {
		return proto.TextResult("Memory tools require an assistant session", true)
	}
	return nodeassistant.AssistantMemoryTool(w123MemoryDeps{n}, tool, session, raw)
}

// w123MemoryDeps adapts the node stores and memory mutex to the
// node/assistant MemoryDeps port.
type w123MemoryDeps struct{ n *Node }

func (d w123MemoryDeps) OriginInbox(session string) bool {
	return d.n.assistantOrigin(session) == originInbox
}

func (d w123MemoryDeps) IsVisitor(session string) bool {
	return d.n.sessionFlags().Visitor(session)
}

func (d w123MemoryDeps) IsGuest(session string) bool {
	isGuest, _, _, _, _ := d.n.guests(nil).Resolve(session, "")
	return isGuest
}

func (d w123MemoryDeps) RecordedCwd(session string) string {
	return d.n.recordedRuntimeSessionCwd(session)
}

func (d w123MemoryDeps) AutoMemoryOff() bool {
	return d.n.sharedMemoryOff(context.Background())
}

func (d w123MemoryDeps) Mode(session string) string {
	mode, _ := d.n.modesOf(session)
	return mode
}

func (d w123MemoryDeps) LockMemory()   { d.n.memoryOwner().Lock() }
func (d w123MemoryDeps) UnlockMemory() { d.n.memoryOwner().Unlock() }

func (d w123MemoryDeps) MergedMemoryDir(cwd string) string {
	return d.n.memoryOwner().MergedDir(cwd)
}

func (d w123MemoryDeps) OpenFile(root *os.Root, name string) (*os.File, error) {
	return localpath.OpenNoBlockInRoot(root, name)
}

func (d w123MemoryDeps) ValidName(name string) bool {
	return assistantmemory.ValidName(name)
}

func (d w123MemoryDeps) InboxWriteRefusal() string {
	return inboxMemoryWriteRefusal
}

// memoryHost is the narrow adapter between the memory owner and node-root facts. The owner never imports the root
// package; the root supplies directory discovery, logging and the session predicates.
type memoryHost struct{ n *Node }

func (h memoryHost) DefaultClaudeDir() string { return h.n.claudeDirsOwner().DefaultDir() }
func (h memoryHost) ProjectDirs() []string    { return h.n.projectDirs() }
func (h memoryHost) DataDir() string          { return h.n.dir }
func (h memoryHost) HomeDir() string          { return h.n.home }

func (h memoryHost) Logf(format string, args ...any) {
	if h.n.logger != nil {
		h.n.logger.Printf(format, args...)
	}
}

func (h memoryHost) OneMemory(cwd string) bool { return nodeassistant.OneMemory(cwd) }

func (h memoryHost) ConversationBlocked(id, cwd string) bool {
	isGuest, _, _, _, _ := h.n.guests(nil).Resolve(id, cwd)
	return isGuest || h.n.assistantOrigin(id) == originInbox || h.n.sessionFlags().Visitor(id) ||
		h.n.localMemoryOff(context.Background(), cwd)
}

// memoryOwner assembles the single memory owner on first use. Hand-built Node values that never ran New get the same
// nil-safe directory discovery as claudeDirsOwner; Once publishes the handle without a separate lock.
func (n *Node) memoryOwner() *assistantmemory.Owner {
	n.memoryOnce.Do(func() {
		n.memory = assistantmemory.New(memoryHost{n: n})
	})
	return n.memory
}
