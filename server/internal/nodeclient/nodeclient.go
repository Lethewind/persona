// Package nodeclient is the client side of the node's local socket (node.sock): what the short-lived commands a
// computer runs for its Agents (`personad hook`, `personad mcp`, `personad ask`, `personad notify`) use to reach the
// node. It holds the socket path, dialing, the request and reply types, and resuming across a node restart, and it
// imports only contracts (proto, host, identity) and procinfo, never the node itself: a command links this package,
// not all of internal/node (the guard test in this package keeps it so). The node serves the same types
// (internal/node/hooks.go).
package nodeclient

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// DataDir is the node's top-level runtime directory (for launch.key, node-restarting, settings,
// and op-guard state), distinct from filepath.Dir(SocketPath()) on Windows where node.sock lives
// inside the DACL-isolated run\sock subdirectory.
func DataDir() string {
	home, _ := os.UserHomeDir()
	return identity.SocketDir(home)
}

// LaunchKeyPath is the machine's launch key in the node data directory: `personad launch` reads it and sends it with
// launcher.env, so the node gives a managed launcher's settings only to a caller that can read the data directory.
func LaunchKeyPath() string {
	return filepath.Join(DataDir(), "launch.key")
}

// hasNodeSocket reports whether either the primary socket or (on Windows) the legacy rolling-upgrade
// socket path exists on disk.
func hasNodeSocket() bool {
	if _, err := os.Stat(SocketPath()); err == nil {
		return true
	}
	if legacy := LegacySocketPath(); legacy != "" {
		if _, err := os.Stat(legacy); err == nil {
			return true
		}
	}
	return false
}

// HookTimeout is how long a hook waits for the phone before handing the dialog back to the terminal.
var HookTimeout = 30 * time.Minute

// ResumeWait is how long a hook whose node went away mid-wait (a hub or node restart) keeps reconnecting to the next
// node; the hub holds its interaction at least that long (hub.resumeGrace).
var ResumeWait = 2 * time.Minute

// ResumeRetry is how often a resuming hook tries the node socket.
var ResumeRetry = time.Second

// ErrNoNode: nothing listens on the node socket (no hub connected to this machine).
var ErrNoNode = errors.New("no persona node")

// MCPScopeDesktop marks the scoped MCP server entry registered in Antigravity's mcp_config.json.
// Non-Desktop processes spawning it receive an empty tool list; authorization always relies on kernel lineage.
const MCPScopeDesktop = "desktop"

// MCPScopeAgyAgent marks the scoped MCP server entry installed in Persona's native Antigravity plugin
// (~/.gemini/config/plugins/persona-agy/mcp_config.json). Only verified Persona-started interactive Antigravity CLI
// panes receive Agent tools; Antigravity Desktop, ACP assistant/guest/inbox workers, and user-opened external agy
// sessions receive an empty tool list.
const MCPScopeAgyAgent = "agy-agent"

// Request is one line a client sends on the node socket; the node answers with one line.
const (
	ReadonlyReportTokenEnv = "PERSONA_READONLY_REPORT_TOKEN"
	DispatchReadonlyEnv    = "PERSONA_DISPATCH_READONLY"
)

type Request struct {
	ClientSchemaHash     string                          `json:"client_schema_hash,omitempty"`
	ClientSchemaSOTA     bool                            `json:"client_schema_sota,omitempty"`
	ClientSchemaCompact  bool                            `json:"client_schema_compact,omitempty"`
	CompactScheduleOnce  bool                            `json:"compact_schedule_once,omitempty"`
	WithSOTASurface      bool                            `json:"with_sota_surface,omitempty"`
	WithSOTASurfaceScene bool                            `json:"with_sota_surface_scene,omitempty"`
	SOTAClient           *assistantwire.SOTAClientBudget `json:"sota_client,omitempty"`
	Kind                 string                          `json:"kind"`
	// Locale is an optional display language for reports such as kind=preflight. Older nodes ignore it; absent keeps
	// their legacy zh-Hans wording. Machine protocol fields never use it.
	Locale    string          `json:"locale,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	Pane      string          `json:"pane,omitempty"`
	Name      string          `json:"name,omitempty"`
	Args      json.RawMessage `json:"args,omitempty"`
	SessionID string          `json:"session_id,omitempty"`
	// CodexThreadID is the tool process's CODEX_THREAD_ID; the node resolves it in its own Codex registry.
	CodexThreadID string `json:"codex_thread_id,omitempty"`
	// MCPConversationID is an optional per-call conversation/cascade ID from MCP tools/call _meta;
	// the node accepts it only when the peer is a direct child of a verified local desktop runtime host PID.
	MCPConversationID   string `json:"mcp_conversation_id,omitempty"`
	A2AToken            string `json:"a2a_token,omitempty"`
	ReadonlyReportToken string `json:"readonly_report_token,omitempty"`
	Assistant           bool   `json:"assistant,omitempty"` // the caller is the assistant's MCP server
	Guest               bool   `json:"guest,omitempty"`     // a guest conversation's MCP server (assistant_guest.go)
	// ToolSet: mcp.tools of a process started with a narrower tool set (PERSONA_TOOL_SET: "supervise", a background
	// supervisor's round, node/assistant_round.go); "" the whole list.
	ToolSet string `json:"tool_set,omitempty"`
	// MCPScope marks a scoped MCP server registration (PERSONA_MCP_SCOPE: "desktop" for Antigravity Desktop's
	// persona-desktop entry). Non-Desktop callers running a "desktop"-scoped server receive no tools.
	MCPScope string `json:"mcp_scope,omitempty"`
	// WaitUpdates explicitly opts this MCP call into interim {"wait_kind":...} lines before its final response.
	// Older clients omit it and keep the single-response protocol.
	WaitUpdates bool `json:"wait_updates,omitempty"`
	// OpID names one MCP tool call (mcp.call) wherever it goes: the Persona MCP server makes one per tools/call and
	// keeps it while it waits out a hub switch (mcpserver callNode), and the node hands it on to the hub. Older
	// clients omit it; the node then makes one.
	OpID string `json:"op_id,omitempty"`
	// Via is optional attribution for the Manager's mcp.call counters. It is independent of call authorization.
	Via proto.MCPCallVia `json:"via,omitempty"`
	// Attempt is the hook process's own id, the same on each reconnect; Resume marks those reconnects.
	Attempt string `json:"attempt,omitempty"`
	Resume  bool   `json:"resume,omitempty"`
	// WriteBoundary: a PreToolUse hook of a conversation started with the main conversation's write boundary
	// (PERSONA_MAIN_WRITE_BOUNDARY): a node that cannot check one of its writes refuses it. Older nodes ignore it.
	WriteBoundary bool `json:"write_boundary,omitempty"`
	// DispatchReadonly: a PreToolUse hook of a Claude session started with read-only dispatch enforcement
	// (PERSONA_DISPATCH_READONLY=1 or --dispatch-readonly): routes PowerShell to the node and fails closed if away.
	DispatchReadonly bool `json:"dispatch_readonly,omitempty"`
	// ReadonlyOnly: invoked from the dedicated read-only PreToolUse hook entry (--dispatch-readonly) so
	// the node runs only the read-only guard and skips ordinary hook side effects already handled by claude-hooks.
	ReadonlyOnly bool `json:"readonly_only,omitempty"`
	// CreatedAt identifies the resumable hook occurrence across node reconnects.
	// Older nodes ignore it and retain their legacy reconstruction behavior.
	CreatedAt *time.Time `json:"created_at,omitempty"`
	// AgentPID / AgentStart: the claude the hook runs under and when it started (AgentOf); 0 / "" when not found.
	AgentPID   int    `json:"agent_pid,omitempty"`
	AgentStart string `json:"agent_start,omitempty"`
	// ReportOnly: the hook is one of the global report-only entries (node/globalhooks.go), which never ask the phone.
	ReportOnly    bool `json:"report_only,omitempty"`
	ResultContext bool `json:"result_context,omitempty"`
	// AwayOK: the client takes {"away":true} (a resident node in standby) for no node. An older `personad mcp` does
	// not, so standby gives one without it the answer of a node that cannot reach its manager.
	AwayOK bool `json:"away_ok,omitempty"`
	// LaunchKey: launcher.env's and secret.env's proof that the caller can read LaunchKeyPath.
	LaunchKey string `json:"launch_key,omitempty"`
	// Ticket: secret.env's one-time ticket (a hand-off's values for one Agent start).
	Ticket string `json:"ticket,omitempty"`
}

// Dialer sends one request line to the node's socket and returns its answer line (Dial).
type Dialer func(ctx context.Context, req any) ([]byte, error)

type mcpWaitContextKey struct{}

// WithMCPWait installs the receiver for an explicitly opted-in call's interim wait_kind lines. A nil receiver simply
// consumes those lines; an older client never opts in and keeps reading exactly one final line.
func WithMCPWait(ctx context.Context, receive func(proto.MCPWaitKind)) context.Context {
	return context.WithValue(ctx, mcpWaitContextKey{}, receive)
}

func mcpWaitReceiver(ctx context.Context) (func(proto.MCPWaitKind), bool) {
	receive, ok := ctx.Value(mcpWaitContextKey{}).(func(proto.MCPWaitKind))
	return receive, ok
}

const (
	mcpWaitInterimPrefix  = `{"wait_kind":`
	mcpWaitInterimMaxSize = 256
)

// mcpWaitInterim recognizes only the node's exact one-field interim envelope. The size and prefix checks keep a large
// final response from a second JSON decode; additional top-level fields make it a final response, not an interim line.
func mcpWaitInterim(line []byte) (proto.MCPWaitKind, bool) {
	if len(line) > mcpWaitInterimMaxSize || !bytes.HasPrefix(line, []byte(mcpWaitInterimPrefix)) {
		return "", false
	}
	var envelope map[string]json.RawMessage
	if json.Unmarshal(line, &envelope) != nil || len(envelope) != 1 {
		return "", false
	}
	var kind proto.MCPWaitKind
	if json.Unmarshal(envelope["wait_kind"], &kind) != nil {
		kind = proto.MCPWaitUnknown
	}
	return proto.NormalizeMCPWaitKind(kind), true
}

// errNodeAway marks a standby resident node that explicitly answered {"away":true}, distinguishing
// an active node on the primary socket from a missing or unreachable primary socket during fallback.
var errNodeAway = errors.New("the node's manager is away")

// Dial sends one request to the local node and returns the raw response line. It fails with ErrNoNode when no node
// listens. On Windows it prefers the DACL-isolated SocketPath and falls back to LegacySocketPath during N/N-1
// rolling upgrades if the primary socket is unreachable.
func Dial(ctx context.Context, req any) ([]byte, error) {
	return dialWithFallback(ctx, SocketPath(), LegacySocketPath(), req, false)
}

// DialInterruptible is Dial that also hangs up when ctx is cancelled (Ctrl-C in personad ask): the wait ends at once
// and, with the connection, the node withdraws the card.
func DialInterruptible(ctx context.Context, req any) ([]byte, error) {
	return dialWithFallback(ctx, SocketPath(), LegacySocketPath(), req, true)
}

// DialAt is Dial for the node socket at path.
func DialAt(ctx context.Context, path string, req any) ([]byte, error) {
	return dial(ctx, path, req, false)
}

func dialWithFallback(ctx context.Context, primary, legacy string, req any, hangUpOnCancel bool) ([]byte, error) {
	line, err := dial(ctx, primary, req, hangUpOnCancel)
	if err == nil || legacy == "" || legacy == primary || !errors.Is(err, ErrNoNode) || errors.Is(err, errNodeAway) {
		return line, err
	}
	fallbackLine, fallbackErr := dial(ctx, legacy, req, hangUpOnCancel)
	if fallbackErr == nil || !errors.Is(fallbackErr, ErrNoNode) {
		return fallbackLine, fallbackErr
	}
	return nil, err
}

func dial(ctx context.Context, path string, req any, hangUpOnCancel bool) ([]byte, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		c, err = retryReadonlyToolDial(ctx, path, req, err)
	}
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("%w: %v", ErrNoNode, err)
	}
	defer c.Close()
	if hangUpOnCancel {
		defer context.AfterFunc(ctx, func() { c.Close() })()
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl)
	}
	b, _ := json.Marshal(req)
	if _, err := c.Write(append(b, '\n')); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, err
	}
	reader := bufio.NewReader(c)
	readLine := func() ([]byte, error) {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			// Cancelling the request closes the connection on purpose. Report the context cause, not the close it
			// caused, so callers can distinguish a slow discovery from a node that went away.
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				return nil, fmt.Errorf("%w: waiting for the node response: %v", context.DeadlineExceeded, err)
			}
			return nil, fmt.Errorf("node closed connection: %w", err)
		}
		return line, nil
	}
	receive, optedIn := mcpWaitReceiver(ctx)
	var line []byte
	if !optedIn {
		// The legacy protocol is exactly one response line, even if a final response has a wait_kind field of its own.
		line, err = readLine()
	} else {
		for {
			line, err = readLine()
			if err != nil {
				break
			}
			kind, interim := mcpWaitInterim(line)
			if !interim {
				break
			}
			if receive != nil {
				receive(kind)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	var away struct {
		Away bool `json:"away"`
	}
	if json.Unmarshal(line, &away) == nil && away.Away {
		// A resident node in standby (its manager is away) that does not serve this request: as if no node listened,
		// so the caller does what it always did then (nothing was run).
		return nil, fmt.Errorf("%w: %w", ErrNoNode, errNodeAway)
	}
	return line, nil
}

// DialResumable sends req to the node and returns its answer line. When the node goes away while the phone is deciding
// (it answers {"retry":true}, or the connection breaks) it reconnects to the next one with the same request, marked
// Resume, for up to ResumeWait. The error is ErrNoNode when nothing listens at the first try (tried again for up to
// RestartRetryWait while a node's restart mark is fresh).
func DialResumable(ctx context.Context, dial Dialer, req Request) ([]byte, error) {
	if req.CreatedAt == nil || req.CreatedAt.IsZero() {
		now := time.Now().UTC()
		req.CreatedAt = &now
	}
	line, err := dialThroughRestart(ctx, dial, req) // a node restarting as a new process gets a few seconds (restartmark.go)
	if errors.Is(err, ErrNoNode) {
		return nil, err
	}
	var until time.Time
	for {
		var rep struct {
			Retry bool `json:"retry"`
		}
		if err == nil && json.Unmarshal(line, &rep) == nil && !rep.Retry {
			return line, nil
		}
		if until.IsZero() {
			until = time.Now().Add(ResumeWait)
		}
		if time.Now().After(until) {
			if err == nil {
				err = errors.New("the node went away")
			}
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(ResumeRetry):
		}
		req.Resume = true
		line, err = dial(ctx, req)
	}
}

// NewAttempt is a fresh attempt id (a UUIDv4) for Request.Attempt.
func NewAttempt() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// MCPCallParams builds the hub envelope using the node's verified caller.
// Business arguments never supply discovery metadata.
func (req Request) MCPCallParams(mcpSID string, assistant, guest bool, opID string) map[string]any {
	params := map[string]any{"name": req.Name, "args": req.Args, "session_id": mcpSID,
		"assistant": assistant, "guest": guest, "op_id": opID}
	if req.ClientSchemaHash != "" {
		params["client_schema_hash"] = req.ClientSchemaHash
		if req.ClientSchemaSOTA {
			params["client_schema_sota"] = true
		}
		if req.ClientSchemaCompact {
			params["client_schema_compact"] = true
		}
	}
	if req.CompactScheduleOnce && req.Name == "schedule_followup" && assistant && !guest {
		params["compact_schedule_once"] = true
	}
	if req.Via.Valid() {
		params["via"] = req.Via
	}
	return params
}
