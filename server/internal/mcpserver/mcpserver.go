// Package mcpserver is the stdio MCP server Claude Code starts (`personad mcp`); it proxies tools to the local node.
package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/codemode"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/prompts"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
	"github.com/nwverse/persona/server/internal/toolschema"
)

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`

	seen           schemaViews
	compactSurface bool // shape of the last tools/list reply sent to this caller
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpLanguageKey struct{}

// notification is a JSON-RPC message the server sends unasked (no id): notifications/progress.
type notification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

// Serve answers MCP requests from in until it closes. Each request runs on its own: Claude Code calls tools in
// parallel, and one waiting for the phone (ask_user, an approval) must not hold the others back. A tool call Claude
// Code gives up on (notifications/cancelled: the user stopped the turn) is cancelled: the node hears the hang-up and
// the hub takes its card off the phone, instead of leaving a card nobody waits for until it expires. A tool call that
// asks for progress gets notifications/progress while it waits (keepAlive), so the client's idle limit doesn't end it.
func Serve(ctx context.Context, version string, in io.Reader, out io.Writer) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	ctx = context.WithValue(ctx, mcpLanguageKey{}, new(atomic.Pointer[string]))
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64*1024), 32*1024*1024)
	enc := json.NewEncoder(out)
	type inflightCall struct {
		cancel context.CancelFunc
	}
	var (
		mu         sync.Mutex // wire, in-flight requests, and advertised tools
		inflight   = map[string][]*inflightCall{}
		wg         sync.WaitGroup
		werr       error
		watching   bool
		advertised toolSnapshot
		seen       = schemaViews{}
		updates    listAdvertisement
		opIDDedup  atomic.Bool
		onCleanup  = afterInflightCleanup
	)
	directory := &sotaConnection{}
	ctx = context.WithValue(ctx, sotaConnectionKey{}, directory)
	write := func(msg any) bool {
		if err := enc.Encode(msg); err != nil {
			if werr == nil {
				werr = err
			}
			return false
		}
		return true
	}
	updateTools := func() {
		current := directory.current()
		opIDDedup.Store(current.OpIDDedup)
		if werr == nil && ctx.Err() == nil && updates.changed(current) {
			write(notification{JSONRPC: "2.0", Method: "notifications/tools/list_changed", Params: map[string]any{}})
		}
	}
	writeNotificationFor := func(nctx context.Context) func(notification) {
		return func(n notification) {
			mu.Lock()
			defer mu.Unlock()
			if nctx.Err() != nil {
				return
			}
			write(n)
		}
	}
	for sc.Scan() {
		var req request
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil || req.JSONRPC != "2.0" || req.Method == "" ||
			(len(req.ID) > 0 && !validRequestID(req.ID)) {
			if id, rerr := rejectLine(sc.Bytes()); rerr != nil {
				mu.Lock()
				write(response{JSONRPC: "2.0", ID: id, Error: rerr})
				mu.Unlock()
			}
			continue
		}
		if len(req.ID) == 0 { // notification
			if req.Method == "notifications/cancelled" {
				var p struct {
					RequestID json.RawMessage `json:"requestId"`
				}
				if json.Unmarshal(req.Params, &p) == nil && validRequestID(p.RequestID) {
					key := idKey(p.RequestID)
					mu.Lock()
					calls := inflight[key]
					delete(inflight, key)
					for _, c := range calls {
						c.cancel()
					}
					mu.Unlock()
				}
			}
			continue
		}
		rctx, cancel := context.WithCancel(ctx)
		key := idKey(req.ID)
		call := &inflightCall{cancel: cancel}
		mu.Lock()
		req.seen = seen
		req.compactSurface = advertised.compactSurface()
		inflight[key] = append(inflight[key], call)
		mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			token := progressToken(req)
			if token != nil {
				rctx = withMCPWait(rctx)
			}
			stopProgress := keepAlive(rctx, token, writeNotificationFor(rctx))
			var listed *toolSnapshot
			rctx = withOpIDDedup(rctx, &opIDDedup)
			rctx = context.WithValue(rctx, toolsListedKey{}, func(snapshot toolSnapshot) {
				listed = &snapshot
			})
			staged := schemaViews{}
			rctx = context.WithValue(rctx, stagedSchemasKey{}, staged)
			res, rerr := handle(rctx, version, req)
			stopProgress() // no progress line after the answer
			if onCleanup != nil {
				defer onCleanup(key)
			}
			mu.Lock()
			defer mu.Unlock()
			cancelled := rctx.Err() != nil
			if list := inflight[key]; len(list) > 0 {
				kept := list[:0]
				for _, c := range list {
					if c != call {
						kept = append(kept, c)
					}
				}
				if len(kept) == 0 {
					delete(inflight, key)
				} else {
					clear(list[len(kept):])
					inflight[key] = kept
				}
			}
			cancel()
			if cancelled { // the client gave up on it: no answer (MCP: a cancelled request is not responded to)
				return
			}
			reply := func(result any) bool {
				ok := write(response{JSONRPC: "2.0", ID: req.ID, Result: result, Error: rerr})
				if ok && rerr == nil {
					seen = seen.publish(staged)
				}
				return ok
			}
			switch {
			case listed != nil:
				latest := directory.current()
				listed = &latest
				opIDDedup.Store(latest.OpIDDedup)
				staged.list(latest)
				if reply(latest.listResult()) {
					advertised = latest
					updates.sent(latest)
					directory.rememberAdvertisement(latest)
				}
			default:
				reply(res)
			}
			// A revisioned list starts the long poll. A failed first list starts bootstrap recovery too, so a slow
			// hub cannot leave this session without tools for its whole lifetime. An older node that answered without
			// a revision keeps its original one-shot behavior.
			if req.Method == "tools/list" && !watching && werr == nil && (listed == nil || listed.Revision != "") {
				watching = true
				if watchStarted != nil {
					watchStarted()
				}
				initial := toolSnapshot{}
				if listed != nil {
					initial = *listed
				}
				wg.Add(1)
				go func(snapshot toolSnapshot) {
					defer wg.Done()
					watchTools(ctx, snapshot, func(_ toolSnapshot) {
						mu.Lock()
						defer mu.Unlock()
						updateTools()
					})
				}(initial)
			}
		}()
	}
	// stdin closed: the client is gone, nobody reads the answers of what still runs.
	stop()
	wg.Wait()
	if werr != nil {
		return werr
	}
	return sc.Err()
}

// rejectLine is the JSON-RPC error for a line that is not a request, and the id to send it under: -32700 for a line
// that is not JSON, -32600 for JSON that is not a request object (an array, a scalar, an object without a method).
// A blank line, or an object without an id (a notification nobody waits on), gets no answer: nil.
func rejectLine(line []byte) (json.RawMessage, *rpcError) {
	null := json.RawMessage("null")
	if len(bytes.TrimSpace(line)) == 0 {
		return nil, nil
	}
	if !json.Valid(line) {
		return null, &rpcError{Code: -32700, Message: "Parse error"}
	}
	invalid := &rpcError{Code: -32600, Message: "Invalid Request"}
	var m map[string]json.RawMessage
	if json.Unmarshal(line, &m) != nil || m == nil {
		return null, invalid
	}
	id, ok := m["id"]
	if !ok {
		return nil, nil
	}
	// Echo the id only when it is one JSON-RPC allows (a string or a number); otherwise it cannot be trusted.
	if validRequestID(id) {
		return id, invalid
	}
	return null, invalid
}

func validRequestID(id json.RawMessage) bool {
	trimmed := bytes.TrimSpace(id)
	if len(trimmed) == 0 {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return false
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		return false
	}
	switch v.(type) {
	case string, json.Number:
		return true
	default:
		return false
	}
}

// CallTimeout ends a tool call whose answer never came. The deadlines that answer are the hub's and the manager's:
// the longest is ask_user's 2 hours (assistant askUserWait, which a test there keeps below this), and keepAlive keeps
// the client waiting that long. It was 40 minutes, which ended ask_user long before its own deadline (#1498).
const CallTimeout = 2*time.Hour + 10*time.Minute

// progressEvery is how often a tool call still waiting sends progress (keepAlive). Claude Code gives up on a stdio
// MCP call that sends "no response or progress" for 30 minutes (CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT); progress
// restarts that clock, and a minute leaves room for a shorter setting.
var progressEvery = time.Minute

type progressTicker interface {
	ticks() <-chan time.Time
	Stop()
}

type wallProgressTicker struct{ *time.Ticker }

func (t wallProgressTicker) ticks() <-chan time.Time { return t.C }

// newProgressTicker is swapped for a manual ticker by tests.
var newProgressTicker = func(every time.Duration) progressTicker {
	return wallProgressTicker{time.NewTicker(every)}
}

// progressToken is the token a tools/call asks for progress under (MCP: params._meta.progressToken, a string or a
// number), or nil when it asks for none: progress may only be sent for a token the client gave.
func progressToken(req request) json.RawMessage {
	if req.Method != "tools/call" {
		return nil
	}
	var p struct {
		Meta struct {
			ProgressToken json.RawMessage `json:"progressToken"`
		} `json:"_meta"`
	}
	if json.Unmarshal(req.Params, &p) != nil {
		return nil
	}
	var v any
	if json.Unmarshal(p.Meta.ProgressToken, &v) != nil {
		return nil
	}
	switch v.(type) {
	case string, float64:
		return p.Meta.ProgressToken
	}
	return nil
}

// keepAlive sends notifications/progress for token every progressEvery until the returned stop is called or ctx
// ends (#1498). A tool call can wait on the user far longer than the client's idle limit: a write approved on the
// phone up to 30 minutes (hub phoneConfirmWait), ask_user up to 2 hours (assistant askUserWait). Without progress the
// client aborted the call at its limit, so the model got a generic abort instead of the hub's own timeout reply
// (which says to check before calling again), and ask_user never lived to its Lark nudge. The deadlines are the
// hub's and the manager's; this only says the call is alive. progress counts the beats, so it only grows, as MCP
// requires. stop waits until nothing more is sent, so no progress line follows the answer. No token: a no-op.
func keepAlive(ctx context.Context, token json.RawMessage, send func(notification)) (stop func()) {
	if token == nil {
		return func() {}
	}
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := newProgressTicker(progressEvery)
		defer tick.Stop()
		for beat := 1; ; beat++ {
			select {
			case <-ctx.Done():
				return
			case <-quit:
				return
			case <-tick.ticks():
				// Whichever ended while the tick was due wins over it.
				select {
				case <-ctx.Done():
					return
				case <-quit:
					return
				default:
				}
				send(notification{JSONRPC: "2.0", Method: "notifications/progress", Params: map[string]any{
					"progressToken": token, "progress": beat, "message": mcpWaitMessage(ctx),
				}})
			}
		}
	}()
	return func() {
		close(quit)
		<-done
	}
}

// idKey names a JSON-RPC id the same however it was spaced (a number or a string) without losing 64-bit integer precision.
func idKey(id json.RawMessage) string {
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimSpace(id)))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return string(id)
	}
	if n, ok := v.(json.Number); ok {
		return string(n)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func handle(ctx context.Context, version string, req request) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
			Capabilities    struct {
				Experimental map[string]json.RawMessage `json:"experimental"`
			} `json:"capabilities"`
			ClientInfo struct {
				Name string `json:"name"`
			} `json:"clientInfo"`
		}
		_ = json.Unmarshal(req.Params, &p)
		if state := sotaState(ctx); state != nil {
			var budget int
			_ = json.Unmarshal(p.Capabilities.Experimental[sotaBudgetKey], &budget)
			state.initializeBudget(p.ClientInfo.Name, budget)
		}
		if p.ProtocolVersion == "" {
			p.ProtocolVersion = "2025-06-18"
		}
		var instructions string
		switch {
		case plain(): // the program tells its conversation what it needs to know
		case mcpScope() == nodeclient.MCPScopeDesktop:
			instructions = "Persona Desktop tools let this Antigravity Desktop conversation publish web pages (web_publish) " +
				"through the user's Persona hub. First publishes create a draft that waits for the owner's confirmation before going live."
		default:
			instructions = "Persona tools reach the user's iPhone (phone_* tools: contacts, calendar, reminders, location, health, photos, " +
				"clipboard, notifications) and email accounts (mail_* tools). phone_* tools need the Persona app to be open on the iPhone. " +
				"mail_send asks the user to approve on the phone before sending. " +
				`Always target the canonical MCP server name "persona" rather than older hashed aliases such as persona_<hash>.`
			instructions = initializeInstructions(ctx, instructions, p.ClientInfo.Name)
		}
		return map[string]any{
			"protocolVersion": p.ProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": true}},
			"serverInfo":      map[string]any{"name": "persona", "version": version},
			"instructions":    sotaState(ctx).openingInstructions(instructions),
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		ctx, cancel := context.WithTimeout(ctx, toolsListTimeout)
		defer cancel()
		snapshot, err := listTools(ctx)
		if err != nil {
			return nil, &rpcError{Code: -32603, Message: "Persona tools are unavailable: " + describeDiscoveryError(err).Error()}
		}
		if flag, ok := ctx.Value(opIDDedupKey{}).(*atomic.Bool); ok && flag != nil {
			flag.Store(snapshot.OpIDDedup)
		}
		snapshot = offerOpeningList(ctx, snapshot)
		sayListed()
		if listed, ok := ctx.Value(toolsListedKey{}).(func(toolSnapshot)); ok {
			listed(snapshot)
		}
		return snapshot.listResult(), nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
			Meta      struct {
				ConversationID  string `json:"conversationId"`
				ConversationID2 string `json:"conversation_id"`
				CascadeID       string `json:"cascadeId"`
				CascadeID2      string `json:"cascade_id"`
				SessionID       string `json:"sessionId"`
				SessionID2      string `json:"session_id"`
			} `json:"_meta"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, &rpcError{Code: -32602, Message: err.Error()}
		}
		if rerr := checkCallParams(&p.Name, &p.Arguments); rerr != nil {
			return nil, rerr
		}
		p.Name = compat.MCPToolIdentity(p.Name)
		if codexReadonlyRoutine() {
			p.Arguments = readonlyRoutineCall(p.Name, p.Arguments)
			if p.Arguments == nil {
				return nil, &rpcError{Code: -32602, Message: "Read-only routines only support knowledge queries and routine results"}
			}
		}
		if toolSet() == assistantwire.ReadonlyReportsToolSet && !assistantwire.IsReadonlyReportTool(p.Name) {
			return nil, &rpcError{Code: -32602, Message: "This MCP server exposes only task reporting tools"}
		}
		var via assistantwire.MCPCallVia
		var foldSchema []byte
		compactSurface := req.compactSurface
		if route := routeFoldCall(ctx, p.Name, p.Arguments); route.matched {
			if route.rpcErr != nil {
				return nil, route.rpcErr
			}
			if route.answer != nil {
				return route.answer, nil
			}
			// Validated persona_tool_call / persona_call dispatch: unpack to the original tool name and continue
			// through the exact same mcp.call chain below (param checks already ran on the outer request; the inner
			// object was validated by routeFoldCall).
			p.Name = compat.MCPToolIdentity(route.inner)
			p.Arguments = route.args
			via = route.via
			foldSchema = route.schema
			compactSurface = route.compactSurface
		} else if p.Name == workSearchName && isAssistant() && !isGuest() && toolSet() == "" {
			if result := searchWorkTools(ctx, p.Arguments); result != nil {
				return result, nil
			}
		}
		if compactSurface {
			if err := toolfold.ValidateCompactCall(p.Name, p.Arguments); err != nil {
				return toolResult(proto.TextResult(err.Error(), true)), nil
			}
		}
		convID := resolveMetaConversationID(
			p.Meta.ConversationID, p.Meta.ConversationID2,
			p.Meta.CascadeID, p.Meta.CascadeID2,
			p.Meta.SessionID, p.Meta.SessionID2,
		)
		if p.Name == codeExecTool {
			return handleCodeExecCall(ctx, p.Arguments, convID)
		}
		res, quickRead, err := invokeTool(ctx, toolInvokeParams{
			Name:           p.Name,
			Arguments:      p.Arguments,
			ConversationID: convID,
			Via:            via,
			CompactSurface: compactSurface,
			Seen:           req.seen,
		})
		if err != nil {
			if quickRead && !errors.Is(err, nodeclient.ErrNoNode) && errors.Is(err, context.DeadlineExceeded) {
				return toolResult(proto.TextResult(quickKBTimeoutText(p.Name), true)), nil
			}
			var badResp badNodeResponseError
			if errors.As(err, &badResp) {
				return toolResult(proto.TextResult(fmt.Sprintf("bad response from Persona node (%v)", badResp.err), true)), nil
			}
			return toolResult(proto.TextResult(callFailure(ctx, err), true)), nil
		}
		if state := sotaState(ctx); state != nil && res.IsError && state.current().gone(p.Name) {
			res.Content = append(res.Content, proto.Content{Type: "text", Text: prompts.MCPToolGone(p.Name)})
		}
		appendFoldParams(&res, p.Name, p.Arguments, foldSchema)
		appendCurrentSchema(ctx, p.Name, &res)
		// Apply the resolved tool's page policy after upstream error recovery.
		guardToolResult(p.Name, &res, p.Arguments)
		return toolResult(res), nil
	}
	return nil, &rpcError{Code: -32601, Message: "method not found: " + req.Method}
}

type toolInvokeParams struct {
	Name           string
	Arguments      json.RawMessage
	ConversationID string
	Via            assistantwire.MCPCallVia
	CodeWriteHash  string
	CompactSurface bool
	Seen           schemaViews
}

type badNodeResponseError struct{ err error }

func (e badNodeResponseError) Error() string { return e.err.Error() }
func (e badNodeResponseError) Unwrap() error { return e.err }

func resolveMetaConversationID(candidates ...string) string {
	for _, cid := range candidates {
		if cid = strings.TrimSpace(cid); cid != "" {
			return cid
		}
	}
	return ""
}

// invokeTool sends one real mcp.call through callNode with a fresh UUIDv4 op_id and
// the current session's full identity fields, returning the raw proto.ToolResult
// before guardToolResult. Both ordinary tools/call and local code_exec sub-calls use
// this exact path so every manager gate, visibility check, approval card and op_id
// idempotency receipt applies identically with zero gate duplication.
func invokeTool(ctx context.Context, in toolInvokeParams) (proto.ToolResult, bool, error) {
	if in.CodeWriteHash != "" && (in.Name == clipboardSetTool || in.Name == fileTransferTool) {
		return proto.ErrorResult("write_not_allowed", "This local tool is unavailable inside Code Mode.", 0), false, nil
	}
	args := in.Arguments
	if in.Name == fileTransferTool { // a path on this computer relative to the agent's directory (file_transfer.go)
		args = fileTransferArgs(args, workingDir())
	}
	if in.Name == reportToSupervisorTool {
		a, err := reportArtifactArgs(args, workingDir())
		if err != nil {
			return proto.TextResult(err.Error(), true), false, nil
		}
		args = a
	}
	var copied *clipboardCopy // phone_clipboard_set with file: read here, on the agent's machine (clipboard_file.go)
	if in.Name == clipboardSetTool {
		a, c, err := clipboardFileArgs(args)
		if err != nil {
			return proto.TextResult(err.Error(), true), false, nil
		}
		args, copied = a, c
	}
	// Phone round trips, approvals and ask_user can take a while (the user may need to unlock the phone).
	// Only the explicit read-only KB query set gets the shorter ceiling in quick_read_timeout.go.
	callCtx, cancel, quickRead := withToolCallTimeout(ctx, in.Name)
	defer cancel()
	// pane: an agent's MCP server has no session id of its own; the node knows the session in its pane
	// (report_to_supervisor and the todo tools need to know whose call it is: node callerTools).
	// op_id names this one call: the same on every try while callNode waits out a hub switch, and handed on to
	// the hub by the node, so the call is one operation wherever it is answered.
	call := map[string]any{"kind": "mcp.call", "away_ok": true, "name": in.Name, "args": args,
		"session_id": sessionID(), "assistant": isAssistant(), "guest": isGuest(), "pane": nodeclient.HookPane(os.Getenv),
		"op_id": newOpID()}
	in.Seen.attach(call, in.Name)
	if in.CompactSurface && in.Name == "schedule_followup" {
		call["compact_schedule_once"] = true
	}
	if in.Via != "" {
		call["via"] = string(in.Via)
	}
	if in.CodeWriteHash != "" {
		call["code_write_hash"] = in.CodeWriteHash
	}
	if thread := os.Getenv("CODEX_THREAD_ID"); thread != "" {
		call["codex_thread_id"] = thread
	}
	if in.ConversationID != "" {
		call["mcp_conversation_id"] = in.ConversationID
	}
	if token := os.Getenv("PERSONA_A2A_TOKEN"); token != "" {
		call["a2a_token"] = token
	}
	if token := os.Getenv(nodeclient.ReadonlyReportTokenEnv); token != "" {
		call["readonly_report_token"] = token
	}
	if set := toolSet(); set != "" {
		call["tool_set"] = set // the node runs no tool outside the narrower set here (node/hooks.go)
	}
	if scope := mcpScope(); scope != "" {
		call["mcp_scope"] = scope
	}
	if mcpWaitFrom(callCtx) != nil {
		call["wait_updates"] = true // an older node ignores this and returns only its final line
	}
	line, err := nodeclient.DurableReportCall(callCtx, call, callNode)
	if err != nil {
		if callCtx.Err() != nil && ctx.Err() == nil && !errors.Is(err, nodeclient.ErrNoNode) {
			return proto.ToolResult{}, quickRead, callCtx.Err()
		}
		return proto.ToolResult{}, quickRead, err
	}
	var res proto.ToolResult
	if err := json.Unmarshal(line, &res); err != nil {
		return proto.ToolResult{}, quickRead, badNodeResponseError{err: err}
	}
	if copied != nil {
		res = copied.answer(res)
	}
	return res, quickRead, nil
}

// checkCallParams rejects a tools/call the node must not run (MCP: invalid params are -32602): the tool handlers
// decode their arguments leniently and would act on zero values. Absent or null arguments become {}, so the node
// and hub always get an object.
func checkCallParams(name *string, args *json.RawMessage) *rpcError {
	if strings.TrimSpace(*name) == "" {
		return &rpcError{Code: -32602, Message: "tools/call: name is required"}
	}
	a := bytes.TrimSpace(*args)
	if len(a) == 0 || bytes.Equal(a, []byte("null")) {
		*args = json.RawMessage(`{}`)
		return nil
	}
	if a[0] != '{' {
		return &rpcError{Code: -32602, Message: "tools/call: arguments must be a JSON object"}
	}
	return nil
}

// dialNode, retryEvery, afterInflightCleanup and watchStarted are swapped out by tests. dialNode hangs up when its
// ctx is cancelled, so a cancelled tool call ends on the node too (and with it the hub's call and its card, rpc.Peer.Cancels).
var (
	dialNode             = nodeclient.DialInterruptible
	retryEvery           = 500 * time.Millisecond
	toolsListTimeout     = 45 * time.Second
	afterInflightCleanup func(key string)
	watchStarted         func()
)

type opIDDedupKey struct{}

func withOpIDDedup(ctx context.Context, flag *atomic.Bool) context.Context {
	return context.WithValue(ctx, opIDDedupKey{}, flag)
}

func opIDDedupEnabled(ctx context.Context) bool {
	flag, ok := ctx.Value(opIDDedupKey{}).(*atomic.Bool)
	return ok && flag != nil && flag.Load()
}

func hasCallOpID(req any) bool {
	m, ok := req.(map[string]any)
	if !ok {
		return false
	}
	id, _ := m["op_id"].(string)
	return strings.TrimSpace(id) != ""
}

// callNode sends a tool call to the local node, waiting up to callRedialFor across a hub switch or node restart.
// While no node listens (ErrNoNode), nothing was sent so every peer can retry. When the manager announced receiver-side
// op_id deduplication (opIDDedupEnabled) and the request carries an op_id, a transport drop after sending is also
// retried with the same op_id; older managers without that announcement keep the send-once guard.
// When PERSONA_MANAGER_HOT_HANDOVER is enabled and the call carries an op_id, transient handover/offline errors are
// also retried inside handoverCallRetryWindow (15s) preserving the same op_id.
func callNode(ctx context.Context, req any) ([]byte, error) {
	var redialUntil time.Time
	hasOpID := hasCallOpID(req)
	hotHandover := assistantwire.HotHandoverEnabled() && hasOpID
	call, _ := req.(map[string]any)
	_, codeWrite := call["code_write_hash"]
	canResend := opIDDedupEnabled(ctx) && hasOpID && !codeWrite
	for attempt := 0; ; attempt++ {
		line, err := dialNode(ctx, req)
		retryTransientReply := false
		if err == nil {
			if !hotHandover || !isRetryableHandoverReply(line, canResend) {
				return line, nil
			}
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			retryTransientReply = true
		} else if ctx.Err() != nil || (!errors.Is(err, nodeclient.ErrNoNode) && !canResend) {
			return line, err
		}
		now := time.Now()
		if redialUntil.IsZero() {
			budget := callRedialFor
			if retryTransientReply {
				budget = handoverCallRetryWindow
			}
			redialUntil = now.Add(budget)
		} else if retryTransientReply {
			if capUntil := now.Add(handoverCallRetryWindow); capUntil.Before(redialUntil) {
				redialUntil = capUntil
			}
		}
		if !now.Before(redialUntil) {
			return line, err
		}
		wait := retryEvery
		if hotHandover {
			wait = handoverRetryBackoff(attempt)
		}
		if rem := time.Until(redialUntil); rem < wait {
			wait = rem
		}
		if wait <= 0 {
			return line, err
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			if err == nil {
				err = ctx.Err()
			}
			return nil, err
		case <-timer.C:
		}
	}
}

// handoverCallRetryWindow bounds bounded callNode retries during a manager hot handover (aligned with 15s hold).
var handoverCallRetryWindow = 15 * time.Second

func handoverRetryBackoff(attempt int) time.Duration {
	step := retryEvery / 4
	if step <= 0 {
		step = 50 * time.Millisecond
	}
	for i := 0; i < attempt && step < retryEvery; i++ {
		step *= 2
	}
	if step > retryEvery {
		return retryEvery
	}
	return step
}

func isRetryableHandoverReply(line []byte, canResend bool) bool {
	var res proto.ToolResult
	if json.Unmarshal(line, &res) != nil || !res.IsError {
		return false
	}
	for _, c := range res.Content {
		low := strings.ToLower(c.Text)
		if strings.Contains(low, "persona hub is not connected") {
			return true
		}
		if canResend && (strings.Contains(low, "assistant_offline") ||
			strings.Contains(low, "manager handover")) {
			return true
		}
	}
	return false
}

// callFailure is the tool result text for a call callNode could not complete. Only ErrNoNode means nothing was sent;
// any other error came after the request reached the node, so the tool (mail_send, agent_send, ...) may have run and
// the model must check its effect rather than retry blindly.
func callFailure(ctx context.Context, err error) string {
	switch {
	case errors.Is(err, nodeclient.ErrNoNode):
		return fmt.Sprintf("Persona node is not reachable (%v), so the call was not run. Is the hub connected to this machine?", err)
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "The Persona node timed out before returning the result; the call may still have run, so check its effect before retrying."
	}
	return fmt.Sprintf("Lost the connection to the Persona node after sending the call; it may have run, so check its effect before retrying (%v).", err)
}

// callRedialFor: how long callNode waits for the node's socket to come back: the whole of a hub switch, as the node
// waits for the hub itself (node/runtimehost_hubwait.go hubSwitchWindow) and the apps do after a restart (30 s).
var callRedialFor = 30 * time.Second

// newOpID is a random UUID (version 4) naming one tool call.
func newOpID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// listTools asks the local node for the tools until ctx ends: the node may still be starting or reconnecting to the hub.
func listTools(ctx context.Context) (toolSnapshot, error) {
	var lastErr error
	for {
		tools, err := listToolsOnce(ctx, toolSnapshot{})
		if err == nil {
			return tools, nil
		}
		if errors.Is(err, errSupersededCatalog) && ctx.Err() == nil {
			continue
		}
		if !isDiscoveryContextError(err) {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return toolSnapshot{}, finishListToolsError(ctx, err, lastErr)
		case <-time.After(retryEvery):
		}
	}
}

func isDiscoveryContextError(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		errors.Is(err, errDiscoveryTimeout) || errors.Is(err, errDiscoveryCanceled)
}

func finishListToolsError(ctx context.Context, err, lastErr error) error {
	if lastErr == nil {
		return err
	}
	base := err
	if !isDiscoveryContextError(base) && ctx.Err() != nil {
		base = describeDiscoveryError(ctx.Err())
	} else {
		base = describeDiscoveryError(base)
	}
	return fmt.Errorf("%w (last upstream error: %w)", base, lastErr)
}

func listToolsOnce(ctx context.Context, previous toolSnapshot) (toolSnapshot, error) {
	directory := sotaState(ctx)
	if directory == nil {
		return fetchToolDirectory(ctx, previous)
	}
	generation, previous := directory.beginDiscovery(previous)
	next, err := fetchToolDirectory(ctx, previous)
	if err != nil {
		return toolSnapshot{}, err
	}
	return directory.accept(generation, next)
}

// errDiscoveryTimeout and errDiscoveryCanceled mark an error already translated for the MCP caller, so the list
// retry loop and the RPC handler can both describe it without stacking the same explanation.
var (
	errDiscoveryTimeout  = errors.New("Persona tool discovery timed out while waiting for the node or hub; the MCP server keeps retrying in the background")
	errDiscoveryCanceled = errors.New("Persona tool discovery was cancelled")
)

func describeDiscoveryError(err error) error {
	switch {
	case errors.Is(err, errDiscoveryTimeout), errors.Is(err, errDiscoveryCanceled):
		return err
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%w: %w", errDiscoveryTimeout, err)
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("%w: %w", errDiscoveryCanceled, err)
	default:
		return err
	}
}

func fetchToolDirectory(ctx context.Context, previous toolSnapshot) (snap toolSnapshot, err error) {
	space, openingList := previous.Space, ""
	defer func() {
		if err == nil {
			snap.Space, snap.openingList = space, openingList
		}
	}()
	req := map[string]any{"kind": "mcp.tools", "away_ok": true, "assistant": isAssistant(), "session_id": sessionID(), "guest": isGuest(),
		"pane": nodeclient.HookPane(os.Getenv), "input": map[string]string{"revision": previous.Revision, "session": previous.Session}}
	if !foldAliasMode() && isAssistant() && !plain() {
		req["with_sota_surface"] = true
		req["with_sota_surface_scene"] = true
		if budget := sotaState(ctx).clientBudget(); budget != nil {
			req["sota_client"] = budget
		}
	}
	if thread := os.Getenv("CODEX_THREAD_ID"); thread != "" {
		req["codex_thread_id"] = thread
	}
	if token := os.Getenv("PERSONA_A2A_TOKEN"); token != "" {
		req["a2a_token"] = token
	}
	if token := os.Getenv(nodeclient.ReadonlyReportTokenEnv); token != "" {
		req["readonly_report_token"] = token
	}
	if set := toolSet(); set != "" {
		req["tool_set"] = set // a supervision round's narrower set (node/assistant_round.go)
	}
	if scope := mcpScope(); scope != "" {
		req["mcp_scope"] = scope
	}
	line, err := dialNode(ctx, req)
	if err != nil {
		switch {
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
			return toolSnapshot{}, describeDiscoveryError(err)
		case errors.Is(err, nodeclient.ErrNoNode):
			return toolSnapshot{}, fmt.Errorf("Persona node is not reachable: %w", err)
		default:
			return toolSnapshot{}, fmt.Errorf("Persona node tool discovery failed: %w", err)
		}
	}
	var res assistantwire.MCPLocalToolsReply
	if err := json.Unmarshal(line, &res); err != nil {
		return toolSnapshot{}, fmt.Errorf("bad response from Persona node: %w", err)
	}
	space, openingList = res.Space, res.OpeningList
	if res.Error != "" { // the node could not reach the hub (node/hooks.go)
		return toolSnapshot{}, fmt.Errorf("Persona node could not list tools: %s", res.Error)
	}
	if res.Unchanged {
		previous.Revision, previous.Session, previous.OpIDDedup = res.Revision, res.Session.String(), res.OpIDDedup
		return previous, nil
	}
	readonlyReports := toolSet() == assistantwire.ReadonlyReportsToolSet
	if readonlyReports {
		// The reporting helper always advertises the allowlisted catalog whole,
		// even when talking to an older Manager that marks it folded.
		res.Tools = assistantwire.ReadonlyReportTools(res.Tools, compat.MCPToolIdentity)
		res.Folding = false
		res.SOTASurface = false
		res.SOTAScene = ""
		res.SOTALoading = nil
		res.ReadHints = nil
	}
	if plain() {
		res.Folding, res.HideWorkSearch, res.CodeMode, res.CodeModeLevel = false, true, false, ""
	}
	routine := codexReadonlyRoutine()
	if routine {
		narrowRoutineCatalog(&res)
	}
	tools := []map[string]any{}
	var work map[string]bool
	var foldEntries []toolfold.Entry
	foldCore := map[string]bool{}
	// Legacy alias registration (#23568): runs with PERSONA_MCP_ALIAS=1.
	// Its advertisement is exactly the two meta-tools; every permitted tool is kept
	// in the local fold snapshot (regardless of the manager's folding flag) so
	// search and persona_tool_call dispatch by the original name still work.
	// Read-only routine grants and reporting helpers use only direct names, including on the
	// compatibility registration. An alias-only dispatcher cannot run them.
	aliasMode := foldAliasMode() && !routine && !readonlyReports
	codeLevel := codemode.Resolve(string(res.CodeModeLevel), &res.CodeMode)
	worker := !isAssistant()
	if !codeModeAllowed(res.CodeMode && codeLevel.AllowsRead(), routine, readonlyReports) || worker && !workerCodeModeAllowed(res) {
		codeLevel = codemode.LevelOff
	} else if worker {
		codeLevel = codemode.LevelRead
	}
	codeMode := codeLevel.AllowsRead()
	primary := codeLevel == codemode.LevelPrimary
	var codeWriteTargets, codePlanTargets []string
	if res.CodeModeWriteTools != nil {
		codeWriteTargets = *res.CodeModeWriteTools
	}
	if res.CodeModePlanTools != nil {
		codePlanTargets = *res.CodeModePlanTools
	}
	folding := res.Folding || primary
	compact := res.Folding && res.SOTASurface && !aliasMode && !primary
	scene := toolfold.SceneMain // Compact replies from older managers were main-only.
	if res.SOTAScene != "" {
		scene, _ = toolfold.ParseScene(res.SOTAScene)
		compact = compact && scene.SupportsSOTASurface()
	}
	var languageSuffix string
	if state, ok := ctx.Value(mcpLanguageKey{}).(*atomic.Pointer[string]); ok {
		if lang := state.Load(); lang != nil && *lang == res.ToolLanguage {
			languageSuffix = prompts.MCPLanguageGuidance(*lang)
		}
	}
	var codeCatalog []codemode.ToolSpec
	for _, t := range res.Tools {
		if os.Getenv("PERSONA_MCP_EXCLUDE_A2A") == "1" && assistantwire.IsA2ATool(t.Name) {
			continue
		}
		if !primary && !aliasMode && t.WorkGuideTool && !res.HideWorkSearch && isAssistant() && !isGuest() && toolSet() == "" {
			if work == nil {
				work = make(map[string]bool)
			}
			work[t.Name] = true
		}
		schema, description := t.InputSchema, t.Description
		if compact {
			definition := toolschema.SOTADefinition(t, res.ToolLanguage)
			schema, description = definition.InputSchema, definition.Description
		} else {
			description = strings.TrimSuffix(description, languageSuffix)
			if len(schema) == 0 {
				schema = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			// Gemini rejects nonstring or empty enum values.
			schema = toolschema.Portable(schema)
			if t.Name == clipboardSetTool && !isGuest() && !plain() {
				schema, description = withClipboardFile(schema, description)
			}
		}
		if codeMode && !foldMetaNames[t.Name] && !codemode.IsMetaTool(t.Name) && (!worker || t.Access == proto.ToolAccessRead) {
			codeCatalog = append(codeCatalog, codemode.NewToolSpec(t.Name, string(t.Access), description).
				WithGroup(foldGroup(t.Name)).
				WithInputSchema(schema))
		}
		if codeMode && t.Name == codeExecTool {
			continue
		}
		switch {
		case aliasMode:
			// The alias namespace advertises only the synthesized meta-tools below;
			// a reply that somehow carries a meta/alias name never duplicates it.
			if foldMetaNames[t.Name] {
				continue
			}
			foldEntries = append(foldEntries, toolfold.NewEntry(t.Name, foldGroup(t.Name), description, schema))
			continue
		case folding:
			// Protocol-layer folding (#23568): the manager plan marks the fixed scene
			// core eager and every other permitted tool deferred. The advertisement is
			// the eager core (sorted below) plus the two synthesized meta-tools;
			// deferred definitions are kept only in the local search snapshot with
			// these exact Portable schemas. A reply that somehow carries a meta/alias
			// name never duplicates the synthesized advertisement.
			if foldMetaNames[t.Name] {
				continue
			}
			deferLoading := t.DeferLoading || routine
			if primary {
				deferLoading = !toolfold.CodePrimaryDirect(t.Name)
			}
			if deferLoading && !compact && !directGuestReply(t.Name) {
				foldEntries = append(foldEntries, toolfold.NewEntry(t.Name, foldGroup(t.Name), description, schema))
				if !routine {
					continue
				}
			}
			foldCore[t.Name] = true
		}
		tool := map[string]any{"name": t.Name, "description": description, "inputSchema": schema}
		if !compact && (isAssistant() && (primary || !t.DeferLoading) || !t.DeferLoading && t.Name == "report_to_supervisor") {
			// Claude Code keeps these loaded up front (#5838); the tools the manager deferred and other MCP servers'
			// stay behind ToolSearch (#7317). Agent sessions also keep report_to_supervisor loaded up front so
			// read-only/plan Claude Code workers never lose the reporting channel behind ToolSearch (#39513).
			meta := map[string]any{"anthropic/alwaysLoad": true}
			if isAssistant() && t.PinnedLoading && !primary {
				meta[pinnedLoadingMeta] = true
			}
			tool["_meta"] = meta
		}
		tools = append(tools, tool)
	}
	if aliasMode {
		// Exactly the two fixed meta-tools in the canonical order; no core prefix and
		// no work-search ad, so the old alias namespace costs ~1 KB instead of a
		// second full catalog. The fold snapshot covers every permitted tool.
		aliasTools := []map[string]any{foldMetaTool(foldSearchTool), foldMetaTool(foldCallTool)}
		if codeMode {
			aliasTools = append(aliasTools, codeExecToolDef())
			foldEntries = append(foldEntries, codeExecEntry())
		}
		return toolSnapshot{Tools: aliasTools,
			Revision: res.Revision, Session: res.Session.String(), OpIDDedup: res.OpIDDedup, CodeMode: codeMode, CodeModeLevel: codeLevel, CodeCatalog: codeCatalog, CodeWriteTargets: codeWriteTargets, CodePlanTargets: codePlanTargets,
			Fold: newFoldState(foldEntries, map[string]bool{}, res.ReadHints...)}, nil
	}
	// The advertised prefix has the same order after a reconnect. Folding adds its meta-tools after the sorted core.
	sortTools := func() {
		slices.SortStableFunc(tools, func(a, b map[string]any) int {
			return strings.Compare(a["name"].(string), b["name"].(string))
		})
	}
	if folding && (primary || len(tools) > 0 || len(foldEntries) > 0) {
		if compact {
			if state := sotaState(ctx); state != nil {
				state.setBudgets(res.SOTABudgets)
			}
			return sotaCatalog(ctx, toolSnapshot{Revision: res.Revision, Session: res.Session.String(),
				OpIDDedup: res.OpIDDedup, ToolLanguage: res.ToolLanguage, CodeMode: codeMode, CodeModeLevel: codeLevel, CodeCatalog: codeCatalog, CodeWriteTargets: codeWriteTargets, CodePlanTargets: codePlanTargets}, scene, tools, res.SOTALoading), nil
		}
		sortTools()
		if routine {
			search := foldMetaTool(foldSearchTool)
			search["description"] = "Find available knowledge and routine result tools. Call each tool directly by its listed name."
			tools = append(tools, search)
		} else {
			tools = append(tools, foldMetaTool(foldSearchTool), foldMetaTool(foldCallTool))
		}
		if codeMode {
			tools = append(tools, codeExecToolDef())
			foldEntries = append(foldEntries, codeExecEntry())
		}
		return toolSnapshot{Tools: tools, WorkGuide: work, Revision: res.Revision, Session: res.Session.String(),
			OpIDDedup: res.OpIDDedup, ToolLanguage: res.ToolLanguage, CodeMode: codeMode, CodeModeLevel: codeLevel, CodeCatalog: codeCatalog, CodeWriteTargets: codeWriteTargets, CodePlanTargets: codePlanTargets, Fold: newFoldState(foldEntries, foldCore, res.ReadHints...)}, nil
	}
	if len(work) > 0 {
		cwd, err := os.Getwd()
		if err != nil || !assistantskills.WorkGuideReady(cwd) || slices.ContainsFunc(res.Tools, func(t proto.Tool) bool { return t.Name == workSearchName }) {
			// Keep the original list if prepare fell back to full instructions, or an extension owns the search name.
			work = nil
		} else {
			tools = append(tools, workSearchTool)
		}
	}
	if codeMode {
		tools = append(tools, codeExecToolDef())
	}
	sortTools()
	return toolSnapshot{Tools: tools, WorkGuide: work, Revision: res.Revision, Session: res.Session.String(),
		OpIDDedup: res.OpIDDedup, ToolLanguage: res.ToolLanguage, CodeMode: codeMode, CodeModeLevel: codeLevel, CodeCatalog: codeCatalog, CodeWriteTargets: codeWriteTargets, CodePlanTargets: codePlanTargets}, nil
}

// The assistant's processes start this server with PERSONA_ASSISTANT / PERSONA_SESSION_ID (node/assistant.go): it
// asks for the assistant-only tools, which the node gives only when this process is one it runs for the assistant
// (node/clicall.go mcpAssistantOf), and the hub knows which conversation a call (e.g. ask_user) belongs to.
func isAssistant() bool { return identity.Getenv("PERSONA_ASSISTANT") == "1" }

// Preserve direct access only to the reply tool already selected by the
// manager. Never add a tool to the session or approve the folded dispatcher.
func directGuestReply(name string) bool {
	return name == assistantwire.LarkxDMReplyTool && isAssistant()
}

// isGuest: a guest conversation's process (node/assistant_guest.go). The hub knows its guests itself; this is its word
// for one the hub cannot tell about, which then gets nothing.
func isGuest() bool { return identity.Getenv("PERSONA_GUEST") == "1" }

// toolSet is the narrower tool set the process was started with (PERSONA_TOOL_SET: "supervise", a background
// supervisor's round, node/assistant_round.go); "" for the whole list.
func toolSet() string { return identity.Getenv("PERSONA_TOOL_SET") }

// plain: the program that started this server takes the tools as the node lists them, each under its own name, and results
// whole (PERSONA_MCP_PLAIN, OpenCode's conversations): nothing is folded, added or cut here.
func plain() bool { return identity.Getenv("PERSONA_MCP_PLAIN") != "" }

// sayListed leaves this process's id and a newline in the file PERSONA_MCP_PLAIN names, while that file is there: whoever
// made it reads that the tools are listed, plain, and by which process. It makes no file: nobody would read it.
func sayListed() {
	if f, err := os.OpenFile(identity.Getenv("PERSONA_MCP_PLAIN"), os.O_WRONLY|os.O_TRUNC, 0); err == nil {
		_, _ = fmt.Fprintln(f, os.Getpid())
		_ = f.Close()
	}
}

// mcpScope names a scoped MCP server registration (PERSONA_MCP_SCOPE: "desktop" for Antigravity Desktop).
func mcpScope() string { return strings.TrimSpace(identity.Getenv("PERSONA_MCP_SCOPE")) }

func sessionID() string {
	if id := identity.Getenv("PERSONA_SESSION_ID"); id != "" {
		return id
	}
	return os.Getenv("CLAUDE_SESSION_ID")
}

func assistantInstructions(tools []map[string]any) string {
	if !isAssistant() {
		return ""
	}
	var names []string
	for _, tool := range tools {
		name := tool["name"].(string)
		switch name {
		case "ask_user", "notify_user", "schedule_followup", "list_followups", "cancel_followup":
			names = append(names, name)
		default:
			if strings.HasPrefix(name, "agents_") || strings.HasPrefix(name, "lark_") {
				names = append(names, name)
			}
		}
	}
	if len(names) == 0 {
		return ""
	}
	return " As the Persona assistant you also have: " + strings.Join(names, ", ") + "."
}

func toolResult(r proto.ToolResult) map[string]any {
	content := []map[string]any{}
	for _, c := range r.Content {
		switch c.Type {
		case "image":
			content = append(content, map[string]any{"type": "image", "data": c.Data, "mimeType": c.MimeType})
		default:
			content = append(content, map[string]any{"type": "text", "text": c.Text})
		}
	}
	return map[string]any{"content": content, "isError": r.IsError}
}
