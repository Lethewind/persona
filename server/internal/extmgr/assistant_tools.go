package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Extensions' tools declared in contributes.mcp_tools are served through the manager's existing MCP tool list
// (Manager.AgentTools / CallTool / ToolAccess), so every runtime on `personad mcp` — Claude Code, Codex and the rest —
// sees them alike (docs/extensions/extensions.md "Assistant tools (`mcp_tools`, #13401)"). The manager owns the
// listing, the name shadowing and the call to the program's mcp_tools.call; the assistant only applies the
// main-space boundary (assistant/fleet_tools.go). Read tools run directly; write tools go through
// assistant_tools_write.go's describe → owner card → one-shot mcp_tools.do path.

// mcpToolCallTimeout bounds one extension mcp_tools.call: a read tool may take up to two minutes. A call is never
// retried, so a slow or failing tool is reported once. It is a variable (like the host's timing vars) so tests can
// shorten the wait and exercise the timeout mapping without waiting two minutes.
var mcpToolCallTimeout = 2 * time.Minute

// offeredTool is one extension-declared tool the manager currently offers: its installed package, the manifest item
// and whether coding Agents get it. A read tool's agents flag is honoured for official-market packages, standard
// built-ins shipped in the binary, and extension-dev packages (agentSkillsAllowed). A write tool's flag is always false.
type offeredTool struct {
	ext    *extension.Extension
	item   extension.MCPToolItem
	agents bool
}

// offeredTools walks the registry in its order and returns every switched-on mcp_tools item of an enabled,
// problem-free package whose effective manifest carries the point and that does not declare memory_sources (those
// packages' text outlets stay behind the memory filter). Read tools carry the effective Agents flag under
// agentSkillsAllowed, which trusts standard built-ins shipped in the binary like official-market packages.
// A write tool is offered to the assistant only and its effective Agents flag is forced off even
// when the manifest declares agents:true (the declaration stays in the consent digest). A name an earlier extension
// tool, a connector or the assistant's own tool already takes wins: the extension's tool is dropped and the case
// logged once while it lasts.
func (h *Manager) offeredTools(ctx context.Context) []offeredTool {
	if !h.startedNow() {
		return nil
	}
	defer h.containPanic()
	var out []offeredTool
	ps := h.extensions
	if ps == nil || ps.reg == nil {
		return out
	}
	spec := map[string]struct {
		v  string
		ok bool
	}{}
	cachedSpec := func(id string) (string, bool) { // the markets are read once per listing, as agentSkills does
		if s, ok := spec[id]; ok {
			return s.v, s.ok
		}
		v, ok := h.marketSpec(id)
		spec[id] = struct {
			v  string
			ok bool
		}{v, ok}
		return v, ok
	}
	// Resolve conflicts against one snapshot per listing. Building it can read settings.
	var assistantNames map[string]bool
	assistantOffers := func(name string) bool {
		if assistantNames == nil {
			tools := h.assistantToolsNow()
			assistantNames = make(map[string]bool, len(tools))
			for _, tool := range tools {
				assistantNames[tool.Name] = true
			}
		}
		return assistantNames[name]
	}
	taken := map[string]bool{}
	// Snapshots (not List) copies each mutable Record under the registry lock and shares the immutable effective
	// Manifest, so a concurrent contribution switch (SetContribution writes the record and replaces Manifest under
	// that lock) cannot race this walk's reads of p.Record/p.Manifest. The returned per-p copy is private to the
	// walk; the manifest it points at is published immutable.
	for _, p := range ps.reg.Snapshots() {
		if !p.Record.Enabled || p.Problem != "" || p.Manifest == nil || extension.DeclaresMemorySources(p) {
			continue
		}
		for _, item := range p.Manifest.MCPTools() {
			name := string(item.ID)
			switch {
			case taken[name]:
				ps.dataLog("mcp_tools/"+name, fmt.Sprintf("plugin %s: tool %s not offered: another extension already offers a tool with that name", p.Record.ID, name))
				continue
			case h.connectors != nil && h.connectors.Offers(name):
				ps.dataLog("mcp_tools/"+name, fmt.Sprintf("plugin %s: tool %s not offered: a connector tool with that name wins", p.Record.ID, name))
				continue
			case assistantOffers(name):
				ps.dataLog("mcp_tools/"+name, fmt.Sprintf("plugin %s: tool %s not offered: an assistant tool with that name wins", p.Record.ID, name))
				continue
			}
			taken[name] = true
			agents := item.Agents && agentSkillsAllowed(p, cachedSpec)
			if item.Access != wire.MCPToolAccessRead {
				// Write tools never reach coding Agents in v1: every write is gated by the owner's per-use card
				// (assistant_tools_write.go) on the assistant main-space path. The raw agents flag still binds the
				// install consent digest; the effective flag here is always false and the contradiction is logged once.
				agents = false
				if item.Agents {
					ps.dataLog("mcp_tools/write_agents/"+name, fmt.Sprintf("plugin %s: write tool %s not given to Agents", p.Record.ID, name))
				}
			} else if item.Agents && !agents {
				ps.dataLog("mcp_tools/agents/"+name, fmt.Sprintf("plugin %s: tool %s not given to Agents: only a package from the official market, a standard built-in, or a package under extension dev gives Agents tools", p.Record.ID, name))
			} else if item.Agents {
				ps.dataLogged.Delete("mcp_tools/agents/" + name)
			}
			out = append(out, offeredTool{ext: p, item: item, agents: agents})
		}
	}
	return out
}

func (slot Installation) readTool(name string) (offeredTool, *hubExtension) {
	if slot.provider == nil || slot.provider.Manifest == nil || extension.DeclaresMemorySources(slot.provider) || !slot.provider.Record.UsesPublicRuntime() || slot.provider.Record.Remote != nil {
		return offeredTool{}, nil
	}
	runtime := slot.activeRuntime()
	if runtime == nil {
		return offeredTool{}, nil
	}
	for _, item := range slot.provider.Manifest.MCPTools() {
		if string(item.ID) == name && item.Access == wire.MCPToolAccessRead {
			return offeredTool{ext: slot.provider, item: item, agents: item.Agents}, runtime
		}
	}
	return offeredTool{}, nil
}

func (slot Installation) ReadTool(ctx context.Context, name string) (proto.Tool, bool) {
	tool, runtime := slot.readTool(name)
	if runtime == nil || ctx.Err() != nil {
		return proto.Tool{}, false
	}
	return slot.host.toolDef(ctx, tool), true
}

func (slot Installation) CallReadTool(ctx context.Context, machine, session, name string, args json.RawMessage, assistant bool) proto.ToolResult {
	tool, runtime := slot.readTool(name)
	if runtime != nil && (assistant || tool.agents) && slot.host.extensionCallAllowed(ctx, assistant) {
		res := runtime.invokeMCPTool(ctx, asker{machine, session}, tool, args, assistant)
		if slot.runtime != nil && !slot.Current(ctx) {
			return proto.TextResult("extension tool unavailable", true)
		}
		if !res.IsError {
			observeMCPToolWrite(string(tool.ext.Record.ID), string(tool.item.ID), tool.item, tool.item.Access != wire.MCPToolAccessRead, args, slot.host.logf)
		}
		return res
	}
	return proto.TextResult("extension tool unavailable", true)
}

// toolDef is the proto.Tool the manager lists for an offered extension tool: the manifest name and schema and the
// description in the caller's language through the package's own l10n chain. The later LocalizeTool pass leaves an
// unknown tool name's description untouched; the package l10n is the only translation these tools get.
func (h *Manager) toolDef(ctx context.Context, t offeredTool) proto.Tool {
	name := string(t.item.ID)
	return proto.Tool{
		Name:        name,
		Description: t.ext.L10n.MCPToolDescription(i18n.From(ctx), name, t.item.Description),
		InputSchema: json.RawMessage(t.item.InputSchema),
	}
}

// offered resolves name to an offered tool. Assistant callers may use every offered tool (reads directly, writes
// through the per-use card in callMCPWrite); coding Agents only the read tools marked agents from a package allowed
// to give Agents tools — write tools carry an effective agents flag of false.
func (h *Manager) offered(ctx context.Context, name string, assistant bool) (offeredTool, bool) {
	for _, t := range h.offeredTools(ctx) {
		if string(t.item.ID) != name {
			continue
		}
		if assistant || t.agents {
			return t, true
		}
	}
	return offeredTool{}, false
}

// ExtensionAssistantTool reports whether name is an extension tool currently offered to assistant conversations. The
// assistant uses it for the main-space boundary in its list and call routes. It reads the live registry with a
// background context because the assistant's discovery and call paths already carry their own request context.
func (h *Manager) ExtensionAssistantTool(name string) bool {
	_, ok := h.offered(context.Background(), name, true)
	return ok
}

// ExternalDataTool reports whether name is an extension tool currently offered to assistant conversations whose
// manifest declares external_data: what it returns is third-party content, so the assistant taints the calling turn
// once it returns (internal/assistant/exttools.TaintsTurn).
func (h *Manager) ExternalDataTool(name string) bool {
	t, ok := h.offered(context.Background(), name, true)
	return ok && t.item.ExternalData
}

// callMCPTool runs one offered read tool in its extension's program through mcp_tools.call. An on_call program is
// held and woken (Hold + Wait) before the call; the call itself is bounded by mcpToolCallTimeout. Errors are mapped
// to model-facing text with the tool name, as connector errors are; nothing here retries.
func (h *Manager) callMCPTool(ctx context.Context, by asker, t offeredTool, args json.RawMessage, assistant bool) proto.ToolResult {
	res := h.extensions.get(t.ext.Record.ID).invokeMCPTool(ctx, by, t, args, assistant)
	if !res.IsError {
		observeMCPToolWrite(string(t.ext.Record.ID), string(t.item.ID), t.item, t.item.Access != wire.MCPToolAccessRead, args, h.logf)
	}
	return res
}

func (hp *hubExtension) invokeMCPTool(ctx context.Context, by asker, t offeredTool, args json.RawMessage, assistant bool) proto.ToolResult {
	name := string(t.item.ID)
	if hp == nil || hp.proc == nil {
		return proto.TextResult(name+": the extension's program is not running; it may be starting or switched off — check it in Settings › Extensions", true)
	}
	if hp.proc.Spec().OnCall {
		release := hp.proc.Hold()
		defer release()
		if err := hp.proc.Wait(ctx); err != nil {
			return proto.TextResult(name+": the extension's program did not start: "+err.Error(), true)
		}
	}
	cctx, cancel := context.WithTimeout(ctx, mcpToolCallTimeout)
	defer cancel()
	params := wire.MCPToolCallParams{Contribution: t.item.ID, Args: wire.MCPToolArguments(args)}
	if assistant {
		// The calling conversation's context is attached by the assistant's fleet_tools route for extension tools as
		// for connectors; copy it onto the wire params so the program can apply the same scene rules.
		if cc, ok := connector.CallContextOf(ctx); ok {
			params.Categories = cc.Categories
			params.ConversationID = wire.ConnectorConversationID(cc.ConversationID)
			params.OriginDeviceID = wire.ConnectorOriginDeviceID(cc.OriginDeviceID)
		}
	}
	if ticket := hp.issueReviewTicket(cctx, t.ext, by, assistant, params); ticket != "" {
		params.ReviewTicket = ticket
		defer hp.reviewTickets.Delete(ticket)
	}
	var raw json.RawMessage
	// The host otherwise caps every Proc.Call at Spec.CallTimeout or host.DefaultCall (30s for an mcp_tools-only
	// package, which declares no connectors and so gets no 2-minute Spec.CallTimeout). Pass the two-minute bound as a
	// per-call override so this method's contract (and the message below) holds; other calls to the same program keep
	// their own timeout.
	err := hp.proc.Call(host.WithCallTimeout(cctx, mcpToolCallTimeout), extwire.MCPToolsCallMethod, params, &raw)
	if err != nil {
		var re *rpc.Error
		switch {
		case isMCPToolTimeout(err, cctx):
			return proto.TextResult(name+": the extension did not answer within 2 minutes", true)
		case errors.As(err, &re):
			return proto.TextResult(name+": "+re.Message, true)
		default:
			return proto.TextResult(name+": "+err.Error(), true)
		}
	}
	var result wire.MCPToolCallResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return proto.TextResult(name+": invalid answer: "+err.Error(), true)
	}
	images := make([]connector.ToolImage, 0, len(result.Images))
	for _, img := range result.Images { // field by field: the wire and connector image types share the shape
		images = append(images, connector.ToolImage{Mime: img.Mime, Data: img.Data, Caption: img.Caption})
	}
	return connector.ToolResult(connector.ToolAnswer{Text: result.Text, Images: images, Views: result.Views})
}

// isMCPToolTimeout reports whether a call failed because the host's two-minute bound elapsed: a bare context deadline
// (the call's own bound) or the host's distinguished ErrCallTimeout marker (Proc.call wraps a bounded timeout in
// newCallTimeout, whose error chain carries host.ErrCallTimeout). A plugin program's own coded error — including a
// JSON-RPC error with the standard code "timeout" and its own message — is NOT a host deadline and keeps its message.
func isMCPToolTimeout(err error, cctx context.Context) bool {
	if errors.Is(err, context.DeadlineExceeded) || cctx.Err() == context.DeadlineExceeded {
		return true
	}
	return host.IsCallTimeout(err)
}

// extensionCallAllowed is the manager's atomic caller-space authorization for a resolved extension offer. The
// assistant attaches the caller's main-space/guest policy to the dispatch context via connector.WithToolCallScope
// from its conversation/guest classification; enforcing it here, at the same single resolution that executes the
// offer, closes the TOCTOU between the assistant's discovery-time BeforeCall lookup and this dispatch (a
// contribution flipping unoffered→offered between the two must not let a health/domain-space or guest call through).
// A context without a scope marker (direct manager use, e.g. the package tests) keeps the offer-level
// assistant/agents eligibility from offered.
func (h *Manager) extensionCallAllowed(ctx context.Context, assistant bool) bool {
	mainSpace, guest, marked := connector.ToolCallScopeOf(ctx)
	if !marked {
		return true
	}
	if guest {
		return false // guests get connector tools they were granted, never extension mcp_tools
	}
	if assistant && !mainSpace {
		return false // extension read tools are offered in the owner main space only
	}
	return true
}

// assistantToolsKey is the identity of the offered set the assistant lists: each tool's extension id and version,
// name, access and effective Agents flag, sorted. A change of any entry changes the key.
func (h *Manager) assistantToolsKey(ctx context.Context) string {
	entries := make([]string, 0)
	for _, t := range h.offeredTools(ctx) {
		entry := t.ext.Record.ID + "@" + t.ext.Record.Version + "/" + string(t.item.ID) + ":" + t.item.Access
		if t.agents {
			entry += ":agents"
		}
		entries = append(entries, entry)
	}
	slices.Sort(entries)
	key := strings.Join(entries, "\n")
	if h.mcpToolsKeyHook != nil {
		h.mcpToolsKeyHook(key)
	}
	return key
}

// notifyAssistantTools invokes Options.MCPToolsChanged only when the offered set's key differs from the last one
// kept on the Manager: an install, upgrade, switch or market change that alters the tools wakes running personad mcp
// watches, while an unrelated config save or a repeated registry event leaves them alone.
//
// During Run's startup this is reached from startConnectors -> attachExtensions -> syncAgentSkillsEverywhere BEFORE
// Run closes h.started (serve.go). The first notification is deferred until the offered set is available;
// every later registry event (once Run is past startup)
// notifies inline. The key dedup makes a deferred and an inline notification race harmless.
func (h *Manager) notifyAssistantTools(ctx context.Context) {
	if h.opts.MCPToolsChanged == nil {
		return
	}
	select {
	case <-h.started:
	default:
		go h.runLoop(ctx, h.notifyAssistantToolsAfterStarted)
		return
	}
	h.notifyAssistantToolsNow()
}

// notifyAssistantToolsAfterStarted waits for Run to finish startup and then sends the deferred initial notification.
// The startup context ends when the manager stops; a stop before h.started closes drops the notification (the next
// startup computes the key fresh).
func (h *Manager) notifyAssistantToolsAfterStarted(ctx context.Context) {
	if !h.ready(ctx) {
		return
	}
	h.notifyAssistantToolsNow()
}

// notifyAssistantToolsNow computes the current key and fires the callback once per distinct key. It must run only
// after h.started is closed (or from a path whose ready gate is already satisfied). The mutex is taken BEFORE the
// key is computed, so key computation, comparison and commit are one serialized transition: a slow computation for
// an older offered set cannot finish after a newer-state computation and overwrite mcpToolsLastKey with a stale key
// (which would make a later real change back to that stale key compare equal and skip the wake). Concurrent
// deferred-startup and inline notifications therefore commit in computation order and cannot both invoke the
// callback for the same key. The callback runs outside the lock so a re-entrant notification or a slow watcher cannot
// hold the key state.
func (h *Manager) notifyAssistantToolsNow() {
	if h.opts.MCPToolsChanged == nil {
		return
	}
	h.mcpToolsNotifyMu.Lock()
	key := h.assistantToolsKey(context.Background())
	if h.mcpToolsKeyKnown && h.mcpToolsLastKey == key {
		h.mcpToolsNotifyMu.Unlock()
		return
	}
	h.mcpToolsKeyKnown = true
	h.mcpToolsLastKey = key
	cb := h.opts.MCPToolsChanged
	h.mcpToolsNotifyMu.Unlock()
	cb()
}
