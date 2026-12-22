package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
	"github.com/nwverse/persona/server/internal/toolschema"
)

// Protocol-layer MCP tool folding (#23568). When the manager's folding decision replies with folding:true,
// listToolsOnce advertises only the scene's non-deferred core tools (sorted by name, with the existing
// alwaysLoad hint) plus the two fixed meta-tools below. Every other permitted tool stays in an in-process search
// snapshot with its exact Portable schema; persona_tools_search reads that snapshot locally and persona_tool_call
// unpacks a validated inner call back into the original mcp.call chain, so every gate, approval, op_id and rewrite
// keeps working under the original tool name.

const (
	// foldSearchTool is the discovery meta-tool (prompt: prompts/mcp/fold/persona_tools_search.md).
	foldSearchTool = "persona_tools_search"
	// foldCallTool is the dispatch meta-tool (prompt: prompts/mcp/fold/persona_tool_call.md).
	foldCallTool = "persona_tool_call"
	// legacyAgyCallName is the Antigravity proxy's historical dispatch name, accepted as an input alias.
	legacyAgyCallName = "persona_call"
)

// foldAliasMode reports whether this process is the legacy alias MCP registration
// (the node injects compat.FoldAliasEnv=1 only on the alias entry, #23568).
// In alias mode tools/list advertises exactly the two meta-tools and every
// permitted tool is kept in the local fold snapshot, so the old namespace never
// duplicates the full catalog while search/call by original name still work.
func foldAliasMode() bool { return os.Getenv(compat.FoldAliasEnv) == "1" }

// foldMetaNames are the discovery/dispatch names that must never be reached through persona_tool_call (recursion
// guard) and are never part of the folded search set.
var foldMetaNames = map[string]bool{
	foldSearchTool:    true,
	foldCallTool:      true,
	workSearchName:    true,
	legacyAgyCallName: true,
}

// foldGroupVocabulary is the stable group vocabulary advertised in
// prompts/mcp/fold/persona_tools_search.md. foldGroup maps every folded tool name into one of these keys; the
// empty-query index renders exactly them, so the meta-tool description never names a concrete (and possibly
// extension-provided) tool.
var foldGroupVocabulary = []string{
	"agents", "tasks", "todo", "knowledge", "conversations", "schedule", "inbox", "mail", "lark", "github",
	"imessage", "files", "repositories", "resources", "a2a", "spaces", "phone", "health", "browser", "computer",
	"machines", "meeting", "subscriptions", "voice", "places", "decisions", "settings", "workspace", "dispatch",
	"orca", "assistant", "other",
}

// foldGroup assigns a deterministic navigation group to a folded tool name. It is a pure name classification for
// browsing only (never a sensitivity or permission decision); unknown and extension tools land in "other" or a
// stable prefix group.
func foldGroup(name string) string {
	switch {
	case strings.HasPrefix(name, "phone_") || strings.HasPrefix(name, "iphone_"):
		return "phone"
	case strings.HasPrefix(name, "mail_"):
		return "mail"
	case strings.HasPrefix(name, "larkcli_") || strings.HasPrefix(name, "lark"):
		return "lark"
	case strings.HasPrefix(name, "github_"):
		return "github"
	case strings.HasPrefix(name, "imessage_"):
		return "imessage"
	case strings.HasPrefix(name, "kb_"):
		return "knowledge"
	case strings.HasPrefix(name, "personal_todo_") || strings.HasPrefix(name, "todo_") || name == "concern_report":
		return "todo"
	case strings.HasPrefix(name, "task_"):
		return "tasks"
	case strings.HasPrefix(name, "workspace_"):
		return "workspace"
	case strings.HasPrefix(name, "conversation"):
		return "conversations"
	case strings.HasPrefix(name, "schedule_") || strings.HasSuffix(name, "_followup") ||
		name == "list_followups" || name == "cancel_followup":
		return "schedule"
	case strings.HasPrefix(name, "a2a_"):
		return "a2a"
	case strings.HasPrefix(name, "resource_"):
		return "resources"
	case strings.HasPrefix(name, "repository") || strings.HasPrefix(name, "todo_repository"):
		return "repositories"
	case strings.HasPrefix(name, "agent"):
		return "agents"
	case strings.HasPrefix(name, "dispatch_"):
		return "dispatch"
	case strings.HasPrefix(name, "meeting_"):
		return "meeting"
	case strings.HasPrefix(name, "subscription_") || name == "connector_inbox_things":
		return "subscriptions"
	case strings.HasPrefix(name, "inbox_") || name == "message_send":
		return "inbox"
	case strings.HasPrefix(name, "health_"):
		return "health"
	case strings.HasPrefix(name, "cloud_") || strings.HasPrefix(name, "machine"):
		return "machines"
	case strings.HasPrefix(name, "browser_"):
		return "browser"
	case strings.HasPrefix(name, "computer_") || name == "home_terminal_read":
		return "computer"
	case strings.HasPrefix(name, "space_"):
		return "spaces"
	case strings.HasPrefix(name, "orca_"):
		return "orca"
	case name == "list_places" || name == "save_place":
		return "places"
	case name == "decision_record" || name == "decisions_query" || name == "rulebook_read":
		return "decisions"
	case strings.HasPrefix(name, "secret_") || strings.HasPrefix(name, "model_") ||
		name == "persona_settings" || name == "extension_discover" || name == "launcher_import" || name == "skill_import" || name == "page" ||
		name == "owner_action_prepare" || name == "owner_messages" || name == "view_show" || name == "view_update" ||
		name == "view_get" || name == "urgent_call":
		return "settings"
	case name == "file_transfer" || name == "web_publish":
		return "files"
	case name == "report_to_supervisor" || name == "supervision_finish" || name == "interaction_answer" ||
		name == "propose_external_actions" || name == "ask_user" || name == "ask_user_withdraw" || name == "notify_user" || name == "ask_escalate" ||
		name == "bot_group_reply" || name == "expand_event":
		return "assistant"
	case name == "search_knowledge" || name == "list_agents" || name == "send_to_agent" ||
		name == "ask_persona" || name == "delegate_task":
		return "voice"
	default:
		return "other"
	}
}

// foldState is the per-list in-process search snapshot. It is rebuilt on every successful tools/list and never sent
// to a client; the advertised tool slice in toolSnapshot stays the small core+meta list.
type foldState struct {
	readHints []string
	entries   []toolfold.Entry
	byName    map[string]toolfold.Entry
	// core names are the non-deferred tools advertised directly in this snapshot; a meta call naming one is refused
	// so clients keep calling core tools by their own names (the client-side per-name rule is not bypassed).
	core map[string]bool
}

func newFoldState(entries []toolfold.Entry, core map[string]bool, hints ...string) *foldState {
	byName := make(map[string]toolfold.Entry, len(entries))
	for _, e := range entries {
		if _, exists := byName[e.Name()]; !exists {
			byName[e.Name()] = e // first occurrence wins; the reply is already visibility-filtered
		}
	}
	return &foldState{readHints: hints, entries: entries, byName: byName, core: core}
}

func hasFoldedGroup(st *foldState, group string) bool {
	if st == nil {
		return false
	}
	for _, e := range st.entries {
		if e.Group() == group {
			return true
		}
	}
	return false
}

func assistantFoldedGroupHint(st *foldState) string {
	if !isAssistant() || !hasFoldedGroup(st, "browser") {
		return ""
	}
	return " " + prompts.MCPBrowserGroupGuidance()
}

// foldMetaTool builds one advertised meta-tool definition from its prompt file (the single source of the
// description and JSON schema), applying the same Portable cleaning and alwaysLoad hint as the relayed tools.
func foldMetaTool(name string) map[string]any {
	t := prompts.Tool(name)
	tool := map[string]any{
		"name":        t.Name,
		"description": t.Description,
		"inputSchema": toolschema.Portable(t.InputSchema),
	}
	if isAssistant() {
		tool["_meta"] = map[string]any{"anthropic/alwaysLoad": true}
	}
	return tool
}

const foldCallInstructionExample = ` Example: {"name":"task_get","arguments":{"id":"todo_..."}}.`

// foldUsageInstruction is appended to initialize.instructions only when the live list reply engages folding.
const foldUsageInstruction = " This server advertises a small fixed core set plus two meta-tools: persona_tools_search and persona_tool_call. " +
	"To use any other Persona tool, call persona_tools_search with a query or exact names to obtain its full input schema, " +
	"then call persona_tool_call with the original tool name and arguments. Call the advertised core tools directly by name." + foldCallInstructionExample

// foldInitProbeTimeout bounds the one discovery round trip initialize uses to learn whether folding is active. A
// slow or unreachable node must never delay initialize beyond it; the server then answers with the base instructions.
const foldInitProbeTimeout = 3 * time.Second

// initializeInstructions returns the base initialize instructions, appending the folding usage sentence when a fresh
// list reply carries folding:true. The probe is a single listToolsOnce (no retry loop, no watcher).
func initializeInstructions(ctx context.Context, base, client string) string {
	probeCtx, cancel := context.WithTimeout(ctx, foldInitProbeTimeout)
	defer cancel()
	snap, err := listToolsOnce(probeCtx, toolSnapshot{})
	if err != nil {
		return base
	}
	base += assistantInstructions(snap.Tools)
	if codexReadonlyRoutine() {
		return base + " Use only the listed tools directly. For kb_update, append a project timeline entry with kind, id and log."
	}
	if snap.SOTA != nil {
		base += " Use persona_tools_search to open deferred tools. Call their original names after the tool list refreshes, or use persona_tool_call with the tool name and arguments." + foldCallInstructionExample + prompts.MCPLanguageGuidance(snap.ToolLanguage)
	} else if snap.Fold != nil {
		base += foldUsageInstruction
	}
	base += assistantFoldedGroupHint(snap.Fold)
	// The isolated Claude Code pilot verified English guidance in initialize.instructions.
	// Other locales and clients keep the rule beside each tool description.
	if state, ok := ctx.Value(mcpLanguageKey{}).(*atomic.Pointer[string]); ok && client == "claude-code" && snap.ToolLanguage == "en" {
		if snap.SOTA == nil {
			base += prompts.MCPLanguageGuidance(snap.ToolLanguage)
		}
		state.Store(&snap.ToolLanguage)
	}
	return base
}

// foldSnapshot fetches a current list snapshot for a meta-tool call. Meta calls validate against the live permitted
// set, exactly as the legacy work-search path does; the 15 s bound matches the tools/list handler.
func foldSnapshot(ctx context.Context) (toolSnapshot, error) {
	callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return listTools(callCtx)
}

// foldRoute is the outcome of trying the protocol-layer meta-tool dispatch in tools/call.
type foldRoute struct {
	matched        bool           // the request name is a fold meta-tool or accepted alias
	answer         map[string]any // a complete tool result (search output or a refusal)
	deferredAnswer bool           // the connection renders the search result after fencing the promotion
	rpcErr         *rpcError      // a JSON-RPC invalid-params error (-32602)
	inner          string         // validated original tool name to continue the ordinary mcp.call chain
	args           json.RawMessage
	schema         []byte
	via            assistantwire.MCPCallVia
	compactSurface bool // the live folded tool's schema governs a call through the fallback envelope
}

// routeFoldCall handles persona_tools_search / persona_tool_call and the work_tools_search / persona_call input
// aliases. A non-matching name returns matched:false so the ordinary chain (including the legacy work search) runs.
func routeFoldCall(ctx context.Context, name string, rawArgs json.RawMessage) foldRoute {
	switch name {
	case foldSearchTool:
		return foldSearchRoute(ctx, rawArgs, false)
	case workSearchName:
		// The legacy work_tools_search keeps its name-only behavior when the upstream did not fold; only in fold
		// mode is it routed to the schema-returning search.
		return foldSearchRoute(ctx, rawArgs, true)
	case foldCallTool, legacyAgyCallName:
		return foldCallRoute(ctx, name, rawArgs)
	default:
		return foldRoute{}
	}
}

func foldSearchRoute(ctx context.Context, rawArgs json.RawMessage, alias bool) foldRoute {
	snap, err := foldSnapshot(ctx)
	st := (*foldState)(nil)
	if err == nil {
		st = snap.Fold
	}
	if st == nil {
		if alias {
			return foldRoute{} // folding inactive: let searchWorkTools handle work_tools_search as before
		}
		return foldRoute{matched: true, answer: toolResult(proto.TextResult(
			foldSearchTool+" is unavailable because tool folding is not active for this session.", true))}
	}
	var in struct {
		Query   string   `json:"query"`
		Names   []string `json:"names"`
		Limit   int      `json:"limit"`
		Full    *bool    `json:"full"`
		Compact *bool    `json:"compact"`
	}
	if err := json.Unmarshal(rawArgs, &in); err != nil {
		return foldRoute{matched: true, rpcErr: &rpcError{Code: -32602, Message: "persona_tools_search: invalid arguments: " + err.Error()}}
	}
	compact := len(in.Names) == 0
	if in.Full != nil {
		compact = !*in.Full
	} else if in.Compact != nil {
		compact = *in.Compact
	}
	render := func(promoted []string) map[string]any {
		result := renderFoldSearchWithPromotion(st, in.Query, in.Names, in.Limit, compact, promoted)
		stageSearch(ctx, result, snap.SOTA != nil)
		return result
	}
	if stageFoldPromotion(ctx, snap, in.Query, in.Names, in.Limit, render) {
		return foldRoute{matched: true, deferredAnswer: true}
	}
	return foldRoute{matched: true, answer: render(nil)}
}

const foldCallEnvelopeExample = `{"name": "<tool_name>", "arguments": {...}}`

func unexpectedFoldEnvelopeKeys(rawArgs json.RawMessage, allowQuery bool) []string {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(rawArgs, &top); err != nil || len(top) == 0 {
		return nil
	}
	var extra []string
	for k := range top {
		if k == "name" || k == "arguments" || (allowQuery && k == "query") {
			continue
		}
		extra = append(extra, k)
	}
	slices.Sort(extra)
	return extra
}

func formatFoldEnvelopeKeys(keys []string) string {
	const maxShown = 8
	shown := keys
	truncated := false
	if len(shown) > maxShown {
		shown = shown[:maxShown]
		truncated = true
	}
	raw, err := json.Marshal(shown)
	if err != nil {
		return "[]"
	}
	if truncated {
		return string(raw[:len(raw)-1]) + ", ...]"
	}
	return string(raw)
}

// foldEnvelopeNameAliases and foldEnvelopeArgsAliases are the keys models send for the envelope's name and arguments:
// Antigravity's own call_mcp_tool spelling (#35463) and the snake-case and short forms seen after it (#36517).
var (
	foldEnvelopeNameAliases = []string{"Name", "ToolName", "tool_name", "tool"}
	foldEnvelopeArgsAliases = []string{"Arguments", "args"}
)

func normalizeFoldCallEnvelope(rawArgs json.RawMessage) (json.RawMessage, string) {
	trimmed := bytes.TrimSpace(rawArgs)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return rawArgs, ""
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &top); err != nil {
		return rawArgs, ""
	}
	if !slices.ContainsFunc(append(slices.Clone(foldEnvelopeNameAliases), foldEnvelopeArgsAliases...), func(k string) bool {
		_, ok := top[k]
		return ok
	}) {
		return rawArgs, ""
	}
	canonRaw, hasCanonName := top["name"]
	for _, alias := range foldEnvelopeNameAliases {
		aliasRaw, ok := top[alias]
		if !ok {
			continue
		}
		if hasCanonName && !foldEnvelopeNamesEqual(canonRaw, aliasRaw) {
			return nil, `conflicting top-level tool name keys (` + alias + ` vs name)`
		}
		if !hasCanonName {
			canonRaw, hasCanonName = aliasRaw, true
			top["name"] = aliasRaw
		}
		delete(top, alias)
	}
	for _, alias := range foldEnvelopeArgsAliases {
		capArgsRaw, ok := top[alias]
		if v := bytes.TrimSpace(capArgsRaw); !ok || alias == "args" && (len(v) == 0 || v[0] != '{' && v[0] != '"') {
			continue // a non-object args is a flattened tool parameter, refused as an extra key below
		}
		unwrapped, errMsg := unwrapFoldEnvelopeArguments(capArgsRaw)
		if errMsg != "" {
			return nil, alias + strings.TrimPrefix(errMsg, "Arguments")
		}
		if lowerArgsRaw, hasLower := top["arguments"]; hasLower {
			if !foldEnvelopeJSONEqual(lowerArgsRaw, unwrapped) {
				return nil, `conflicting top-level arguments keys (` + alias + ` vs arguments)`
			}
		} else {
			top["arguments"] = unwrapped
		}
		delete(top, alias)
	}
	norm, err := json.Marshal(top)
	if err != nil {
		return rawArgs, ""
	}
	return norm, ""
}

func foldEnvelopeNamesEqual(a, b json.RawMessage) bool {
	var sa, sb string
	if json.Unmarshal(a, &sa) == nil && json.Unmarshal(b, &sb) == nil {
		return strings.TrimSpace(sa) == strings.TrimSpace(sb)
	}
	return bytes.Equal(bytes.TrimSpace(a), bytes.TrimSpace(b))
}

func unwrapFoldEnvelopeArguments(raw json.RawMessage) (json.RawMessage, string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return raw, ""
	}
	var encoded string
	if err := json.Unmarshal(trimmed, &encoded); err != nil {
		return nil, "Arguments must be a JSON object or JSON-encoded object string"
	}
	inner := bytes.TrimSpace([]byte(encoded))
	if len(inner) == 0 || inner[0] != '{' || !json.Valid(inner) {
		return nil, "Arguments string must decode to a JSON object"
	}
	return json.RawMessage(inner), ""
}

func foldEnvelopeJSONEqual(a, b json.RawMessage) bool {
	var va, vb any
	if json.Unmarshal(a, &va) != nil || json.Unmarshal(b, &vb) != nil {
		return bytes.Equal(bytes.TrimSpace(a), bytes.TrimSpace(b))
	}
	ca, errA := json.Marshal(va)
	cb, errB := json.Marshal(vb)
	return errA == nil && errB == nil && bytes.Equal(ca, cb)
}

// advertisedSchema is the input schema the snapshot advertises for the direct tool name, nil when it lists none.
func advertisedSchema(tools []map[string]any, name string) []byte {
	for _, tool := range tools {
		if tool["name"] != name {
			continue
		}
		if raw, err := json.Marshal(tool["inputSchema"]); err == nil && string(raw) != "null" {
			return raw
		}
		return nil
	}
	return nil
}

// foldGuessTool is the one folded tool whose parameters a nameless envelope's top-level keys are: every key is one of
// its properties and every required property is there (#36517). "" when the session has no folding snapshot, or when
// no tool or more than one fits.
func foldGuessTool(ctx context.Context, keys []string) string {
	snap, err := foldSnapshot(ctx)
	if err != nil || snap.Fold == nil || len(keys) == 0 {
		return ""
	}
	guess := ""
	for _, e := range snap.Fold.entries {
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
			Required   []string                   `json:"required"`
		}
		if json.Unmarshal(e.Schema(), &schema) != nil || len(schema.Properties) == 0 {
			continue
		}
		fits := !slices.ContainsFunc(keys, func(k string) bool { _, ok := schema.Properties[k]; return !ok }) &&
			!slices.ContainsFunc(schema.Required, func(k string) bool { return !slices.Contains(keys, k) })
		if !fits || e.Name() == guess {
			continue
		}
		if guess != "" {
			return ""
		}
		guess = e.Name()
	}
	return guess
}

func foldCallRoute(ctx context.Context, metaName string, rawArgs json.RawMessage) foldRoute {
	// Syntactic validation first, before any node round trip: the meta envelope is {name, arguments}.
	var normErr string
	rawArgs, normErr = normalizeFoldCallEnvelope(rawArgs)
	if normErr != "" {
		return foldRoute{matched: true, rpcErr: &rpcError{Code: -32602,
			Message: metaName + ": " + normErr + "; expected " + foldCallEnvelopeExample}}
	}
	allowQuery := metaName == legacyAgyCallName
	extraKeys := unexpectedFoldEnvelopeKeys(rawArgs, allowQuery)
	var env struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Query     string          `json:"query"`
	}
	if err := json.Unmarshal(rawArgs, &env); err != nil {
		return foldRoute{matched: true, rpcErr: &rpcError{Code: -32602,
			Message: metaName + ": invalid arguments: " + err.Error() + "; expected " + foldCallEnvelopeExample}}
	}
	inner := strings.TrimSpace(env.Name)
	if inner == "" && (!allowQuery || len(extraKeys) > 0) {
		msg := metaName + ": name is required"
		if len(extraKeys) > 0 {
			msg += " (received unexpected top-level keys " + formatFoldEnvelopeKeys(extraKeys) + ` instead of "name")`
		}
		if guess := foldGuessTool(ctx, extraKeys); guess != "" {
			quotedName, _ := json.Marshal(guess)
			msg += "; these keys are " + guess + `'s parameters: send {"name": ` + string(quotedName) + `, "arguments": {...}} with them inside "arguments"`
		}
		msg += "; expected " + foldCallEnvelopeExample + ". Call persona_tools_search first if unsure of the exact tool name."
		return foldRoute{matched: true, rpcErr: &rpcError{Code: -32602, Message: msg}}
	}
	if inner != "" && len(extraKeys) > 0 {
		quotedName, _ := json.Marshal(inner)
		msg := metaName + ": unexpected top-level keys " + formatFoldEnvelopeKeys(extraKeys) +
			`; nest tool parameters inside "arguments", expected {"name": ` + string(quotedName) + `, "arguments": {...}}.`
		return foldRoute{matched: true, rpcErr: &rpcError{Code: -32602, Message: msg}}
	}
	innerArgs := bytes.TrimSpace(env.Arguments)
	if len(innerArgs) == 0 || bytes.Equal(innerArgs, []byte("null")) {
		innerArgs = json.RawMessage(`{}`) // absent/null arguments mean an empty object, as checkCallParams does
	} else if innerArgs[0] != '{' {
		example := foldCallEnvelopeExample
		if inner != "" {
			quotedName, _ := json.Marshal(inner)
			example = `{"name": ` + string(quotedName) + `, "arguments": {...}}`
		}
		return foldRoute{matched: true, rpcErr: &rpcError{Code: -32602,
			Message: metaName + ": arguments must be a JSON object; expected " + example}}
	}
	snap, err := foldSnapshot(ctx)
	st := (*foldState)(nil)
	if err == nil {
		st = snap.Fold
	}
	if st == nil {
		return foldRoute{matched: true, answer: toolResult(proto.TextResult(
			"Tool folding is not active for this session, so "+metaName+" cannot dispatch a folded tool; call the original tool by name.", true))}
	}
	if inner == "" {
		result := renderFoldSearch(st, env.Query, nil, 0, true)
		stageSearch(ctx, result, snap.SOTA != nil)
		return foldRoute{matched: true, answer: result}
	}
	// ④ No meta-tool recursion.
	if foldMetaNames[inner] {
		return foldRoute{matched: true, answer: toolResult(proto.TextResult(
			inner+" is a discovery or dispatch meta-tool and cannot be invoked through persona_tool_call; call it directly.", true))}
	}
	// ⑤ Direct core tools must be called by their own names (preserves the client's per-name rules and cards), except
	// the supervising supplement's, which come and go with the conversation's open tasks (toolfold.FoldCallableCore).
	if st.core[inner] && !toolfold.FoldCallableCore(inner) {
		return foldRoute{matched: true, answer: toolResult(proto.TextResult(
			inner+" is a core tool advertised directly in tools/list; call "+inner+" directly instead of through persona_tool_call.", true))}
	} else if st.core[inner] {
		return foldRoute{matched: true, inner: inner, args: innerArgs, schema: advertisedSchema(snap.Tools, inner), via: assistantwire.MCPCallViaFold,
			compactSurface: snap.SOTA != nil}
	}
	// ③ The inner name must be in this session's permitted folded set.
	entry, ok := st.byName[inner]
	if !ok && slices.Contains(st.readHints, assistantwire.ReadHint(inner)) {
		return foldRoute{matched: true, answer: toolResult(proto.TextResult("Read-only tool "+inner+" is not granted to this worker. Ask your supervisor for read_scopes on a new task. Do not search local credentials or scripts.", true))}
	}
	if !ok {
		return foldRoute{matched: true, answer: toolResult(proto.TextResult(
			"Unknown folded tool "+inner+": it is not in this session's permitted folding set. Use persona_tools_search to discover available tools.", true))}
	}
	return foldRoute{matched: true, inner: inner, args: innerArgs, schema: entry.Schema(), via: assistantwire.MCPCallViaFold,
		compactSurface: snap.SOTA != nil}
}

// appendFoldParams adds a bounded signature to unclassified tool errors. Many
// handlers return argument validation as plain text with no structured code.
func appendFoldParams(res *proto.ToolResult, rawSchema []byte) {
	if !res.IsError || res.ErrorKind != "" || len(rawSchema) == 0 {
		return
	}
	var schema struct {
		Properties map[string]json.RawMessage
		Required   []string
	}
	if json.Unmarshal(rawSchema, &schema) != nil {
		return
	}
	required := make(map[string]bool, len(schema.Required))
	var params []string
	for _, name := range schema.Required {
		if !required[name] {
			required[name] = true
			params = append(params, name+"*")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(schema.Properties)) {
		if !required[name] {
			params = append(params, name)
		}
	}
	if len(params) == 0 {
		return
	}
	hint := "params: "
	for i, param := range params {
		if len(hint)+len(param) > 240 {
			hint += "..."
			break
		}
		hint += param
		if i+1 < len(params) {
			hint += ", "
		}
	}
	for i := len(res.Content) - 1; i >= 0; i-- {
		if res.Content[i].Type == "text" {
			res.Content[i].Text += "\n" + hint
			return
		}
	}
}

// renderFoldSearch produces the persona_tools_search tool result. An empty query with no names returns the bounded
// group index; otherwise it returns ranked tools with either compact top-level schema summaries (<= 8 KiB, default for
// query discovery so runtime ~10 KB output caps do not spill to disk) or exact Portable schemas (<= 24 KiB, default
// for exact names lookup or when full=true).
func renderFoldSearch(st *foldState, query string, names []string, limit int, compact bool) map[string]any {
	return renderFoldSearchWithPromotion(st, query, names, limit, compact, nil)
}

func renderFoldSearchWithPromotion(st *foldState, query string, names []string, limit int, compact bool, promoted []string) map[string]any {
	q := strings.TrimSpace(query)
	if len(names) == 0 && q == "" {
		// Deterministic group -> names index, bounded to GroupIndexMaxBytes by the library (whole groups drop last).
		return toolResult(proto.TextResult(string(toolfold.EncodeGroupIndex(st.entries, toolfold.GroupIndexMaxBytes)), false))
	}
	var hits []toolfold.Entry
	maxBytes := toolfold.SearchResultMaxBytes
	if compact {
		hits = toolfold.SearchCompact(st.entries, query, names, limit)
		maxBytes = toolfold.CompactSearchMaxBytes
	} else {
		hits = toolfold.Search(st.entries, query, names, limit)
	}
	tools := make([]map[string]any, 0, len(hits))
	for _, e := range hits {
		// Entry.Schema is plain []byte; wrap it as json.RawMessage so the schema is emitted as a JSON object,
		// not a base64 string (the same Portable bytes the direct list advertises when full).
		tools = append(tools, map[string]any{
			"name":        e.Name(),
			"description": e.Description(),
			"inputSchema": json.RawMessage(e.Schema()),
		})
	}
	more := 0
	if len(names) == 0 {
		more = max(0, toolfold.MatchCount(st.entries, query)-len(hits))
	}
	return toolResult(proto.TextResult(encodeFoldSearchReply(tools, more, compact, maxBytes, promoted...), false))
}

// encodeFoldSearchReply marshals the {"tools":[…],"more":n} text (with "compact":true in compact mode) and trims
// trailing entries if the framing ever exceeds maxBytes.
func encodeFoldSearchReply(tools []map[string]any, more int, compact bool, maxBytes int, promoted ...string) string {
	build := func(items []map[string]any, remaining int) map[string]any {
		m := map[string]any{"tools": items, "more": remaining}
		if compact {
			m["compact"] = true
		}
		if len(promoted) > 0 {
			m["promoted"] = promoted
		}
		return m
	}
	dropped := 0
	for len(tools) > 0 {
		raw, err := json.Marshal(build(tools, more+dropped))
		if err == nil && len(raw) <= maxBytes {
			return string(raw)
		}
		tools = tools[:len(tools)-1]
		dropped++
	}
	raw, _ := json.Marshal(build([]map[string]any{}, more+dropped))
	return string(raw)
}
