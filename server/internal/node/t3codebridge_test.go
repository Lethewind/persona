//go:build !node_shard || node_t3codebridge

package node

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/t3code"
	"github.com/nwverse/persona/server/internal/agentexec/t3code/visit/t3codevisittest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// fakeT3Code is a T3 Code server's MCP endpoint and its t3 command line, as the bridge uses them (synthetic data).
type fakeT3Code struct {
	t     *testing.T
	token string
	srv   *httptest.Server

	mu          sync.Mutex
	initialized bool
	pinged      bool
	interrupts  []string
	archived    []string
	sends       []string // "<thread> <message>"
	starts      []string // "<project> <message>"
	revoked     []string
	seen        t3codevisittest.StandIn // its RPC socket and the sessions issued for it (node/t3codevisit)

	threads   []map[string]any            // what t3_thread_list answers (t3codeFakeThreads when nil)
	questions map[string][]string         // thread -> the user-input requests it waits on
	countless map[string]bool             // threads whose read leaves pendingRequestCount out (an older server)
	asked     map[string][]t3codeQuestion // request -> its questions
	responds  []string                    // "<thread> <request> <answers as JSON>"
	listCalls int                         // t3_thread_list calls: one a refresh
	startID   string                      // the thread `t3 thread start` makes ("thr-new" when "")

	// Models (t3codebridge_models.go): what orchestrator_capabilities lists, and the provider and model each start ran
	// with. As T3 Code does, a start that passes none in a project with no default model is refused.
	providers   []map[string]any // t3codeFakeProviders when nil
	defaults    map[string]any   // project id -> its defaultModelSelection (proj-2's codex/gpt-5-mini when nil)
	allDefault  map[string]any   // the default model for all projects, its settings' defaultModelSelection (setAllProjectsDefault)
	startModels []string         // "<project> <instance>/<model>" of each `t3 thread start` and t3_thread_launch
	noCaps      bool             // orchestrator_capabilities is an unknown tool (an older server)
	// Efforts and modes (t3codebridge_modes.go): how each start came and what it ran with, "<how> <instance>/<model>
	// <options> <runtime mode>/<interaction mode>", how being cli (`t3 thread start`), mcp (t3_thread_launch with the
	// bridge's session) or full (with a full-access session); options "id=value,…" or "-".
	launches []string

	// Pictures (t3codebridge_pictures.go): the sign-in for MCP clients, the uploads and the tools that send them.
	clients    map[string]string    // client id -> its name (POST /oauth/mcp/register)
	pairings   []string             // labels of the pairing codes `t3 auth pairing create` made
	approved   map[string][2]string // authorization code -> client id, PKCE challenge
	full       map[string]string    // full-access token -> its session's label, while the session lasts
	fullIDs    map[string]string    // full-access session id -> its token
	pending    map[string]*t3codeFakeUpload
	discarded  []string // attachment ids
	pictured   []string // "<thread> <message> <picture>..." (t3_thread_send_attachments)
	launched   []string // "<project> <title> <message> <picture>..." (t3_thread_launch)
	refuseSend bool     // t3_thread_send_attachments fails (an archived thread)

	// Answers and stops above the bridge's ceiling (t3codebridge_questions.go).
	fullCalls     []string // "<tool> [<action>] <thread>" of each call a full-access session made
	refuseRespond int      // how many more answers T3 Code does not take (a provider that refused the answer)
	noPairing     bool     // `t3 auth pairing create` is not there (a T3 Code without the sign-in for MCP clients)

	// Steer sends through MCP t3_thread_send (t3codebridge_calls.go).
	mcpSends          []string // "<mcp|full> <thread> <mode> <message>"
	threadSendHandler func(w http.ResponseWriter, id json.RawMessage, args map[string]any, fullAccess bool) bool
	pictureStatus     string // status answered by t3_thread_send_attachments ("starting" when "")

	// Titles (t3codebridge_titles.go).
	namesNot bool              // t3_thread_launch takes no generateTitle and `t3 thread start` no --generate-title (T3 Code 0.1.11)
	titles   []string          // "<cli|mcp|full> <title> [generate]" of each start, the title it was launched with
	updates  []string          // "<mcp|full> <thread> <action> [<title>]" of each t3_thread_update
	started  map[string]string // thread -> the runtime mode it was launched in, for threads not listed yet

	// Queued messages (t3codebridge_queue.go): each thread's queue in T3 Code's send order, and the cancels, sends and
	// interrupts in the order T3 Code got them ("cancel <how> <thread> <run>", "send <thread> <text>",
	// "interrupt <thread> stop|turn").
	queue          map[string][]t3codeFakeQueued
	queueOps       []string
	failCancelRun  string // if set, t3_queue cancel for this run fails with a non-"not queued" tool error
	failSendSubstr string // if set, `t3 thread send` whose stdin contains this fails
}

// t3codeFakeLaunched is the thread t3_thread_launch makes: T3 Code names one launched for an MCP caller "mcp:" and a
// UUID.
const t3codeFakeLaunched = "mcp:1b4e28ba-2fa1-41d2-883f-0016d3cca427"

// t3codeFakeUpload is an upload t3_attachment_prepare_upload announced and the bytes POSTed for it.
type t3codeFakeUpload struct {
	name, mime string
	size       int
	data       []byte
	posted     bool
}

// t3codeFakeProviders are the provider instances a fake T3 Code lists unless a test gives its own: Codex, Claude (one
// of its models left out of the short list), a second Claude instance of its own name, and a disabled Antigravity.
func t3codeFakeProviders() []map[string]any {
	models := func(ids ...string) []map[string]any {
		out := []map[string]any{}
		for _, id := range ids {
			out = append(out, t3codeFakeModel(id))
		}
		return out
	}
	return []map[string]any{
		{"providerInstanceId": "codex", "driverKind": "codex", "displayName": "Codex", "models": models("gpt-5", "gpt-5-mini"), "constraints": []string{}},
		{"providerInstanceId": "claudeAgent", "driverKind": "claudeAgent", "displayName": "Claude",
			"models": models("claude-sonnet", "claude-opus"), "omittedModels": 1, "constraints": []string{}},
		{"providerInstanceId": "claude-relay", "driverKind": "claudeAgent", "displayName": "Claude · Relay", "models": models("claude-opus"),
			"constraints": []string{}, "runtimeModes": []string{"approval-required", "full-access"}},
		{"providerInstanceId": "antigravity", "driverKind": "antigravity", "displayName": "Antigravity", "models": models("gemini-pro"),
			"constraints": []string{"Provider instance is disabled."}},
	}
}

// t3codeFakeOmitted are the models orchestrator_capabilities leaves out of its short list, found by search.
var t3codeFakeOmitted = map[string][]string{"claudeAgent": {"claude-haiku"}}

// t3codeFakeModel is model id as orchestrator_capabilities lists it, with the thinking option T3 Code gives it (as T3
// Code 0.1.11 lists its models: Claude's effort, Codex's reasoningEffort; a model with no thinking option has none).
func t3codeFakeModel(id string) map[string]any {
	opts := map[string][]any{
		"claude-sonnet": {map[string]any{"id": "effort", "values": []any{"low", "medium", "high", "xhigh", "max", "ultrathink"}, "default": "medium"},
			map[string]any{"id": "fastMode", "values": []any{false, true}}},
		"claude-opus":  {map[string]any{"id": "effort", "values": []any{"default", "low", "medium", "high"}, "default": "default"}},
		"claude-haiku": {map[string]any{"id": "effort", "values": []any{"low", "medium", "high"}, "default": "medium"}},
		"gpt-5": {map[string]any{"id": "reasoningEffort", "values": []any{"low", "medium", "high", "xhigh", "max", "ultra"}, "default": "low"},
			map[string]any{"id": "serviceTier", "values": []any{"default", "priority"}, "default": "default"}},
	}[id]
	if opts == nil {
		return map[string]any{"id": id}
	}
	return map[string]any{"id": id, "options": opts}
}

// t3codeModeRank is how much a T3 Code runtime mode allows, narrowest first; -1 for none.
func t3codeModeRank(mode string) int { return slices.Index(t3codeRuntimeModes, mode) }

// capabilities answers orchestrator_capabilities: the short list, or with search the models matching it.
func (f *fakeT3Code) capabilities(w http.ResponseWriter, id json.RawMessage, args map[string]any) {
	f.mu.Lock()
	providers, noCaps := f.providers, f.noCaps
	f.mu.Unlock()
	if noCaps {
		writeT3Failure(w, id, "invalid_request", "unknown tool")
		return
	}
	if providers == nil {
		providers = t3codeFakeProviders()
	}
	if search, _ := args["search"].(string); search != "" {
		var out []map[string]any
		for _, p := range providers {
			q := maps.Clone(p)
			var found []map[string]any
			ids := append([]string{}, t3codeFakeOmitted[fmt.Sprint(p["providerInstanceId"])]...)
			for _, m := range p["models"].([]map[string]any) {
				ids = append(ids, fmt.Sprint(m["id"]))
			}
			for _, mid := range ids {
				if strings.Contains(mid, search) {
					found = append(found, t3codeFakeModel(mid))
				}
			}
			q["models"], q["omittedModels"] = found, 0
			out = append(out, q)
		}
		providers = out
	}
	writeT3Tool(w, id, map[string]any{"parentThreadId": nil, "runtimeMode": "approval-required", "interactionMode": "default",
		"providers": providers})
}

// defaultOf is project's defaultModelSelection (nil: none). f.mu held.
func (f *fakeT3Code) defaultOf(project string) any {
	if f.defaults == nil {
		if project == "proj-2" {
			return map[string]any{"instanceId": "codex", "model": "gpt-5-mini"}
		}
		return nil
	}
	return f.defaults[project]
}

// startModel is the provider and model a start in project runs with, as T3 Code's t3_thread_launch resolves them: the
// ones passed, else its default model for the project (the project's own, else the one for all projects) with that
// default's options ("id=value"); an error with T3 Code's words when neither is there or the provider does not offer
// the model. f.mu held.
func (f *fakeT3Code) startModel(project, instance, model string) (string, []string, error) {
	var opts []string
	if instance == "" {
		def, _ := f.defaultOf(project).(map[string]any)
		if def == nil {
			def = f.allDefault
		}
		if def == nil {
			return "", nil, errors.New("Pass modelSelection: the project has no default model. orchestrator_capabilities lists providers and models.")
		}
		instance, model = fmt.Sprint(def["instanceId"]), fmt.Sprint(def["model"])
		list, _ := def["options"].([]map[string]any)
		for _, o := range list {
			opts = append(opts, fmt.Sprintf("%v=%v", o["id"], o["value"]))
		}
	}
	providers := f.providers
	if providers == nil {
		providers = t3codeFakeProviders()
	}
	for _, p := range providers {
		if p["providerInstanceId"] != instance {
			continue
		}
		ids := append([]string{}, t3codeFakeOmitted[instance]...)
		for _, m := range p["models"].([]map[string]any) {
			ids = append(ids, fmt.Sprint(m["id"]))
		}
		if !slices.Contains(ids, model) {
			return "", nil, fmt.Errorf("Model %s is not advertised by provider %s.", model, instance)
		}
	}
	f.startModels = append(f.startModels, project+" "+instance+"/"+model)
	return instance + "/" + model, opts, nil
}

// setAllProjectsDefault sets T3 Code's default model for all projects to sel, as Settings › Threads › New threads ›
// Model does: in f, and in the settings file beside the server's state in the T3 home useFakeT3Code made.
func (f *fakeT3Code) setAllProjectsDefault(t *testing.T, sel map[string]any) {
	t.Helper()
	f.mu.Lock()
	f.allDefault = sel
	f.mu.Unlock()
	raw, _ := json.Marshal(map[string]any{"defaultModelSelection": sel, "projectSettingsFolded": true})
	if err := os.WriteFile(filepath.Join(t3codeHome(), "userdata", "settings.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// runtimeModesOf are the runtime modes provider instance runs (none listed: all). f.mu held.
func (f *fakeT3Code) runtimeModesOf(instance string) []string {
	providers := f.providers
	if providers == nil {
		providers = t3codeFakeProviders()
	}
	for _, p := range providers {
		if p["providerInstanceId"] == instance {
			modes, _ := p["runtimeModes"].([]string)
			return modes
		}
	}
	return nil
}

// t3codeFakeThreads are the threads a fake T3 Code lists unless a test gives its own.
func t3codeFakeThreads() []map[string]any {
	return []map[string]any{
		{"threadId": "thr-1", "projectId": "proj-1", "title": "Tidy the build", "status": "running",
			"providerInstanceId": "claudeAgent", "model": "claude-sonnet", "runtimeMode": "full-access",
			"interactionMode": "default", "itemCount": 5, "updatedAt": "2026-11-20T10:00:00.000Z"},
		{"threadId": "thr-2", "projectId": "proj-2", "title": "", "status": "waiting",
			"providerInstanceId": "codex", "model": "gpt-5", "runtimeMode": "approval-required",
			"interactionMode": "plan", "itemCount": 0, "updatedAt": "2026-11-20T09:00:00.000Z"},
	}
}

func newFakeT3Code(t *testing.T) *fakeT3Code {
	f := &fakeT3Code{t: t, token: "synthetic-t3-token", questions: map[string][]string{},
		countless: map[string]bool{"thr-2": true}, asked: map[string][]t3codeQuestion{},
		clients: map[string]string{}, approved: map[string][2]string{}, full: map[string]string{}, fullIDs: map[string]string{},
		pending: map[string]*t3codeFakeUpload{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeT3Code) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/ws" {
		f.seen.ServeHTTP(w, r)
		return
	}
	if r.URL.Path != "/mcp" {
		f.serveSignInAndUploads(w, r)
		return
	}
	auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.mu.Lock()
	_, fullAccess := f.full[auth]
	f.mu.Unlock()
	if auth != f.token && !fullAccess {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Header.Get("Origin") != "" {
		w.WriteHeader(http.StatusForbidden) // T3 Code refuses browser origins
		return
	}
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusOK)
		return
	}
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		} `json:"params"`
		Result json.RawMessage `json:"result"`
	}
	_ = json.NewDecoder(r.Body).Decode(&msg)
	switch {
	case msg.Method == "" && len(msg.Result) > 0: // the client's answer to the ping
		f.mu.Lock()
		f.pinged = true
		f.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		return
	case msg.Method == "initialize":
		w.Header().Set("Mcp-Session-Id", "mcp-session-1")
		writeT3Result(w, msg.ID, map[string]any{"protocolVersion": t3codeMCPProtocol, "capabilities": map[string]any{}})
		return
	case msg.Method == "notifications/initialized":
		f.mu.Lock()
		f.initialized = true
		f.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		return
	case r.Header.Get("Mcp-Session-Id") != "mcp-session-1":
		w.WriteHeader(http.StatusBadRequest)
		return
	case msg.Method == "tools/list":
		f.toolList(w, msg.ID)
		return
	}
	args := msg.Params.Arguments
	if fullAccess && msg.Params.Name != "" {
		f.mu.Lock()
		f.fullCalls = append(f.fullCalls, strings.Join(slices.DeleteFunc([]string{msg.Params.Name, fmt.Sprint(args["action"]),
			fmt.Sprint(args["threadId"])}, func(s string) bool { return s == "<nil>" }), " "))
		f.mu.Unlock()
	}
	switch msg.Params.Name {
	case "t3_project_list":
		f.mu.Lock()
		projects := []map[string]any{
			{"id": "proj-1", "title": "Demo App", "workspaceRoot": "/code/demo", "defaultModelSelection": f.defaultOf("proj-1")},
			{"id": "proj-2", "title": "Demo App Docs", "workspaceRoot": "/code/demo/docs", "defaultModelSelection": f.defaultOf("proj-2")},
		}
		f.mu.Unlock()
		writeT3Tool(w, msg.ID, map[string]any{"projects": projects, "nextCursor": nil})
	case "orchestrator_capabilities":
		f.capabilities(w, msg.ID, args)
	case "t3_thread_list":
		f.mu.Lock()
		src := f.threads
		f.listCalls++
		var threads []map[string]any
		if src != nil {
			threads = make([]map[string]any, len(src))
			for i, th := range src {
				threads[i] = maps.Clone(th)
			}
		}
		f.mu.Unlock()
		if threads == nil {
			threads = t3codeFakeThreads()
		}
		writeT3Tool(w, msg.ID, map[string]any{"threads": threads, "nextCursor": nil, "total": len(threads)})
	case "t3_thread_read":
		f.read(w, msg.ID, args)
	case "t3_pending_request":
		f.pendingRequest(w, msg.ID, args, fullAccess)
	case "t3_thread_send":
		f.threadSend(w, msg.ID, args, fullAccess)
	case "t3_thread_interrupt":
		tid, _ := args["threadId"].(string)
		if tid == "thr-1" && !fullAccess { // full access, above a CLI-issued session's ceiling
			writeT3Failure(w, msg.ID, "runtime_mode_escalation_denied", "This session's access is approval-required.")
			return
		}
		stop, _ := args["stop"].(bool)
		f.mu.Lock()
		f.interrupts = append(f.interrupts, tid)
		f.queueOps = append(f.queueOps, "interrupt "+tid+" "+map[bool]string{true: "stop", false: "turn"}[stop])
		active := t3codeFakeActive(f.statusLocked(tid))
		f.mu.Unlock()
		if !stop && !active { // T3 Code interrupts the newest running turn, and none runs
			writeT3Tool(w, msg.ID, map[string]any{"threadId": tid, "runId": nil, "status": "no_active_run"})
			return
		}
		writeT3Tool(w, msg.ID, map[string]any{"threadId": tid, "runId": "run-2", "status": "interrupt_requested"})
	case "t3_queue":
		f.queueTool(w, msg.ID, args, fullAccess)
	case "t3_thread_organize":
		tid, _ := args["threadId"].(string)
		f.mu.Lock()
		threads := f.threads
		if threads == nil {
			threads = t3codeFakeThreads()
		}
		mode := f.started[tid]
		if i := slices.IndexFunc(threads, func(th map[string]any) bool { return th["threadId"] == tid }); i >= 0 {
			mode = fmt.Sprint(threads[i]["runtimeMode"])
		}
		if mode != "" && !fullAccess && !t3codeWithinCeiling(mode) { // as T3 Code 0.1.11: not above the caller's ceiling
			f.mu.Unlock()
			writeT3Failure(w, msg.ID, "runtime_mode_escalation_denied", "Thread "+tid+" runs in "+mode+"/default, above this caller's approval-required/default limit.")
			return
		}
		f.archived = append(f.archived, fmt.Sprint(tid, " ", args["action"]))
		f.mu.Unlock()
		writeT3Tool(w, msg.ID, map[string]any{"sequence": 1})
	case "t3_attachment_prepare_upload", "t3_attachment_discard", "t3_thread_send_attachments", "t3_thread_launch":
		f.pictureTool(w, msg.ID, msg.Params.Name, args, fullAccess)
	case "t3_thread_update":
		f.threadUpdate(w, msg.ID, args, fullAccess)
	default:
		writeT3Failure(w, msg.ID, "invalid_request", "unknown tool")
	}
}

// serveSignInAndUploads answers T3 Code's sign-in for MCP clients (register, approval with a pairing code, the token
// for its code, PKCE checked) and the uploads of pictures to the addresses t3_attachment_prepare_upload gave.
func (f *fakeT3Code) serveSignInAndUploads(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	resource := f.srv.URL + "/mcp"
	f.mu.Lock()
	defer f.mu.Unlock()
	switch path := r.URL.Path; {
	case path == "/oauth/mcp/register":
		var in struct {
			Name      string   `json:"client_name"`
			Redirects []string `json:"redirect_uris"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		id := fmt.Sprintf("client-%d", len(f.clients)+1)
		f.clients[id] = in.Name
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"client_id": id, "client_name": in.Name, "redirect_uris": in.Redirects,
			"grant_types": []string{"authorization_code"}, "response_types": []string{"code"}, "token_endpoint_auth_method": "none"})
	case path == "/oauth/mcp/decision":
		var in struct {
			Authorization map[string]string `json:"authorization"`
			Decision      map[string]string `json:"decision"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		a, d := in.Authorization, in.Decision
		if f.clients[a["client_id"]] == "" || a["response_type"] != "code" || a["code_challenge_method"] != "S256" ||
			a["code_challenge"] == "" || a["resource"] != resource || d["_tag"] != "pairing-code" || d["access"] != "full-access" ||
			d["code"] != "PAIRCODE2345" || len(f.pairings) == 0 {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"_tag": "AuthMcpApprovalError", "message": "Not approved."})
			return
		}
		code := fmt.Sprintf("code-%d", len(f.approved)+1)
		f.approved[code] = [2]string{a["client_id"], a["code_challenge"]}
		writeJSON(w, map[string]any{"redirectTo": a["redirect_uri"] + "?code=" + code + "&state=" + a["state"] + "&iss=x"})
	case path == "/oauth/mcp/token":
		_ = r.ParseForm()
		got, ok := f.approved[r.PostForm.Get("code")]
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if !ok || got[0] != r.PostForm.Get("client_id") || got[1] != base64.RawURLEncoding.EncodeToString(sum[:]) ||
			r.PostForm.Get("grant_type") != "authorization_code" || r.PostForm.Get("resource") != resource {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_grant", "error_description": "The code is invalid."})
			return
		}
		delete(f.approved, r.PostForm.Get("code"))
		token := fmt.Sprintf("synthetic-full-token-%d", len(f.fullIDs)+1)
		f.full[token] = f.clients[got[0]]
		f.fullIDs[fmt.Sprintf("sess-full-%d", len(f.fullIDs)+1)] = token
		writeJSON(w, map[string]any{"access_token": token, "token_type": "Bearer", "expires_in": 2592000,
			"scope": "orchestration:read orchestration:operate"})
	case strings.HasPrefix(path, "/api/attachments/upload/"):
		up := f.pending[strings.TrimPrefix(path, "/api/attachments/upload/")]
		data, _ := io.ReadAll(r.Body)
		if up == nil || up.posted || len(data) != up.size || r.Header.Get("Content-Type") != up.mime {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		up.data, up.posted = data, true
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// pictureTool answers T3 Code's attachment tools and t3_thread_launch. Sending to a full-access thread, and launching
// one (T3 Code's default mode), needs a full-access session, as T3 Code holds the caller's mode ceiling.
func (f *fakeT3Code) pictureTool(w http.ResponseWriter, id json.RawMessage, tool string, args map[string]any, fullAccess bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	attached := func() ([]string, bool) {
		list, _ := args["attachments"].([]any)
		var out []string
		for _, raw := range list {
			a, _ := raw.(map[string]any)
			up := f.pending[fmt.Sprint(a["id"])]
			if up == nil || !up.posted || a["type"] != "image" || a["name"] != up.name || a["mimeType"] != up.mime ||
				a["sizeBytes"] != float64(up.size) {
				return nil, false
			}
			out = append(out, up.name+":"+string(up.data))
		}
		return out, len(out) > 0
	}
	switch tool {
	case "t3_attachment_prepare_upload":
		up, _ := args["upload"].(map[string]any)
		size, _ := up["sizeBytes"].(float64)
		aid := fmt.Sprintf("pending-%d", len(f.pending)+1)
		f.pending[aid] = &t3codeFakeUpload{name: fmt.Sprint(up["name"]), mime: fmt.Sprint(up["mimeType"]), size: int(size)}
		writeT3Tool(w, id, map[string]any{"attachmentId": aid, "relativeUrl": "/api/attachments/upload/" + aid,
			"expiresAt": 1, "uploadUrl": "http://elsewhere.example/api/attachments/upload/" + aid})
	case "t3_attachment_discard":
		f.discarded = append(f.discarded, fmt.Sprint(args["attachmentId"]))
		writeT3Tool(w, id, map[string]any{})
	case "t3_thread_send_attachments":
		tid, _ := args["threadId"].(string)
		pics, ok := attached()
		switch {
		case tid == "thr-1" && !fullAccess:
			writeT3Failure(w, id, "runtime_mode_escalation_denied", "Thread thr-1 runs in full-access/default, above this caller's approval-required/default limit.")
		case !ok:
			writeT3Failure(w, id, "invalid_request", "Attachments must be pending uploads or already belong to the target thread.")
		case f.refuseSend:
			writeT3Failure(w, id, "invalid_request", "Unarchive the target thread before sending attachments.")
		default:
			msg, _ := args["message"].(string)
			f.pictured = append(f.pictured, strings.Join(append([]string{tid, msg}, pics...), " "))
			writeT3Tool(w, id, map[string]any{"threadId": tid, "messageId": "msg-1", "runId": "run-3", "status": cmp.Or(f.pictureStatus, "starting")})
		}
	case "t3_thread_launch":
		// As T3 Code: a thread starts in the mode asked, else the project's default (full access) held to the caller's
		// ceiling; a mode above that ceiling is refused, as is one the provider does not run.
		var pics []string
		if _, any := args["attachments"]; any {
			var ok bool
			if pics, ok = attached(); !ok {
				writeT3Failure(w, id, "invalid_request", "Attachments must be pending uploads.")
				return
			}
		}
		ceiling, how := "approval-required", "mcp"
		if fullAccess {
			ceiling, how = "full-access", "full"
		}
		mode, _ := args["runtimeMode"].(string)
		if mode != "" && t3codeModeRank(mode) > t3codeModeRank(ceiling) {
			writeT3Failure(w, id, "runtime_mode_escalation_denied", "Child runtime mode "+mode+" is broader than parent mode "+ceiling+".")
			return
		}
		sel, _ := args["modelSelection"].(map[string]any)
		instance, model := "", ""
		if sel != nil {
			instance, model = fmt.Sprint(sel["instanceId"]), fmt.Sprint(sel["model"])
		}
		ran, defOpts, err := f.startModel(fmt.Sprint(args["projectId"]), instance, model)
		if err != nil {
			writeT3Failure(w, id, "invalid_request", err.Error())
			return
		}
		if mode == "" {
			mode = ceiling
		} else if runs := f.runtimeModesOf(strings.Split(ran, "/")[0]); len(runs) > 0 && !slices.Contains(runs, mode) {
			writeT3Failure(w, id, "invalid_request", "Provider does not offer runtime mode "+mode+".")
			return
		}
		interaction, _ := args["interactionMode"].(string)
		interaction = cmp.Or(interaction, "default")
		opts := defOpts
		if sel != nil {
			list, _ := sel["options"].([]any)
			for _, raw := range list {
				o, _ := raw.(map[string]any)
				opts = append(opts, fmt.Sprintf("%v=%v", o["id"], o["value"]))
			}
		}
		f.launches = append(f.launches, how+" "+ran+" "+cmp.Or(strings.Join(opts, ","), "-")+" "+mode+"/"+interaction)
		if _, takes := args["generateTitle"]; takes && f.namesNot {
			writeT3Failure(w, id, "invalid_request", "Unknown argument generateTitle.")
			return
		}
		f.titles = append(f.titles, strings.Join(slices.DeleteFunc([]string{how, fmt.Sprint(args["title"]),
			map[bool]string{true: "generate"}[args["generateTitle"] == true]}, func(s string) bool { return s == "" }), " "))
		f.launchedIn(t3codeFakeLaunched, mode)
		msg, _ := args["message"].(string)
		f.launched = append(f.launched, strings.Join(append([]string{fmt.Sprint(args["projectId"]), fmt.Sprint(args["title"]), msg}, pics...), " "))
		writeT3Tool(w, id, map[string]any{"threadId": t3codeFakeLaunched, "projectId": args["projectId"], "runId": "run-10", "status": "starting",
			"modelSelection": map[string]any{"instanceId": "codex", "model": "gpt-5"}})
	}
}

// read answers t3_thread_read as an event stream, with a ping before the answer.
func (f *fakeT3Code) read(w http.ResponseWriter, id json.RawMessage, args map[string]any) {
	text := func(s string) *string { return &s }
	all := []map[string]any{
		{"position": 0, "itemId": "i0", "type": "user_message", "status": "completed", "text": text("Tidy the build please"), "updatedAt": "2026-11-20T09:59:00.000Z"},
		{"position": 1, "itemId": "i1", "type": "reasoning", "status": "completed", "text": text("Looking at the Makefile"), "updatedAt": "2026-11-20T09:59:01.000Z"},
		{"position": 2, "itemId": "i2", "type": "command_execution", "status": "completed", "title": text("make lint"), "text": text("ok"), "updatedAt": "2026-11-20T09:59:02.000Z"},
		{"position": 3, "itemId": "i3", "type": "checkpoint", "status": "completed", "updatedAt": "2026-11-20T09:59:03.000Z"},
		{"position": 4, "itemId": "i4", "type": "assistant_message", "status": "completed", "text": text("The build "), "textTruncated": true, "nextTextOffset": 10, "updatedAt": "2026-11-20T09:59:04.000Z"},
	}
	// Large items can fill a page before the requested limit. T3 defaults to the newest page.
	limit := min(2, int(args["limit"].(float64)))
	end := len(all)
	if v, ok := args["beforePosition"].(float64); ok {
		end = int(v)
	}
	start := max(0, end-limit)
	if v, ok := args["afterPosition"].(float64); ok {
		start = int(v) + 1
		end = min(len(all), start+limit)
	}
	page := all[start:end]
	if args["itemId"] == "i4" && args["textOffset"] == float64(10) {
		page = []map[string]any{{"position": 4, "itemId": "i4", "type": "assistant_message", "text": "is tidy."}}
	}
	var next any
	if len(page) > 0 {
		next = page[len(page)-1]["position"]
	}
	tid, _ := args["threadId"].(string)
	thread := map[string]any{"threadId": tid, "itemCount": len(all), "activeRunId": nil}
	f.mu.Lock()
	if status := f.statusLocked(tid); t3codeFakeActive(status) {
		thread["activeRunId"], thread["status"] = "run-active", status
	}
	if !f.countless[tid] {
		thread["pendingRequestCount"] = len(f.questions[tid])
	}
	f.mu.Unlock()
	res := map[string]any{"thread": thread,
		"recentRuns": []any{}, "items": page, "nextPosition": next,
		"hasMore": len(page) > 0 && page[len(page)-1]["position"].(int) < len(all)-1}
	raw, _ := json.Marshal(res)
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":\"srv-1\",\"method\":\"ping\"}\n\n")
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{
		"content": []map[string]any{{"type": "text", "text": string(raw)}}, "structuredContent": json.RawMessage(raw)}})
	_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", body)
}

// pendingRequest answers t3_pending_request as T3 Code does: it lists and reads a thread's questions for any session,
// and takes an answer in the full-access thread thr-1 only from a full-access session, not from one held to
// approval-required.
func (f *fakeT3Code) pendingRequest(w http.ResponseWriter, id json.RawMessage, args map[string]any, fullAccess bool) {
	tid, _ := args["threadId"].(string)
	req, _ := args["requestId"].(string)
	f.mu.Lock()
	defer f.mu.Unlock()
	waiting := slices.Contains(f.questions[tid], req)
	switch args["action"] {
	case "list":
		writeT3Tool(w, id, map[string]any{"requestIds": append([]string{}, f.questions[tid]...)})
	case "read":
		if !waiting {
			writeT3Failure(w, id, "invalid_request", "The pending user-input request was not found.")
			return
		}
		writeT3Tool(w, id, map[string]any{"requestId": req, "questions": f.asked[req]})
	case "respond":
		if tid == "thr-1" && !fullAccess { // full access, above the session's ceiling
			writeT3Failure(w, id, "runtime_mode_escalation_denied", "This session's access is approval-required.")
			return
		}
		if !waiting {
			writeT3Failure(w, id, "invalid_request", "The user-input request was already answered.")
			return
		}
		if f.refuseRespond > 0 {
			f.refuseRespond--
			writeT3Failure(w, id, "invalid_request", "The provider did not take the answer.")
			return
		}
		raw, _ := json.Marshal(args["answers"])
		f.responds = append(f.responds, tid+" "+req+" "+string(raw))
		f.questions[tid] = slices.DeleteFunc(f.questions[tid], func(s string) bool { return s == req })
		writeT3Tool(w, id, map[string]any{"sequence": 7})
	default:
		writeT3Failure(w, id, "invalid_request", "unknown action")
	}
}

// threadSend answers MCP t3_thread_send as T3 Code 0.1.14 does: checks the caller's mode ceiling against the thread's
// runtimeMode, steers a live thread when mode is "steer", and refuses with thread_not_sendable when no turn is running.
func (f *fakeT3Code) threadSend(w http.ResponseWriter, id json.RawMessage, args map[string]any, fullAccess bool) {
	f.mu.Lock()
	override := f.threadSendHandler
	f.mu.Unlock()
	if override != nil && override(w, id, args, fullAccess) {
		return
	}
	tid, _ := args["threadId"].(string)
	msg, _ := args["message"].(string)
	mode, _ := args["mode"].(string)
	f.mu.Lock()
	threads := f.threads
	if threads == nil {
		threads = t3codeFakeThreads()
	}
	var target map[string]any
	for _, th := range threads {
		if th["threadId"] == tid {
			target = th
			break
		}
	}
	if target == nil {
		f.mu.Unlock()
		writeT3Failure(w, id, "thread_not_found", "The thread was not found.")
		return
	}
	runtimeMode, _ := target["runtimeMode"].(string)
	status, _ := target["status"].(string)
	if runtimeMode != "approval-required" && !fullAccess {
		f.mu.Unlock()
		writeT3Failure(w, id, "runtime_mode_escalation_denied",
			fmt.Sprintf("Thread %q runs in %s/default, above this caller's approval-required/default limit.", tid, runtimeMode))
		return
	}
	how := "mcp"
	if fullAccess {
		how = "full"
	}
	f.mcpSends = append(f.mcpSends, how+" "+tid+" "+mode+" "+msg)
	f.mu.Unlock()
	if mode == "steer" && !t3codeLive(status) {
		writeT3Failure(w, id, "thread_not_sendable",
			fmt.Sprintf("Thread %s has no running turn that can be steered. Send with mode: \"auto\" or \"queue\" to start a new turn there.", tid))
		return
	}
	delivery := "started"
	runStatus := "starting"
	if t3codeLive(status) {
		if mode == "steer" {
			delivery, runStatus = "steered", "running"
		} else {
			delivery, runStatus = "queued", "queued"
		}
	}
	writeT3Tool(w, id, map[string]any{"threadId": tid, "messageId": "msg-steer-1", "runId": "run-1", "status": runStatus, "delivery": delivery})
}

func writeT3Result(w http.ResponseWriter, id json.RawMessage, result any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func writeT3Tool(w http.ResponseWriter, id json.RawMessage, structured any) {
	raw, _ := json.Marshal(structured)
	writeT3Result(w, id, map[string]any{"content": []map[string]any{{"type": "text", "text": string(raw)}}, "structuredContent": structured})
}

func writeT3Failure(w http.ResponseWriter, id json.RawMessage, code, message string) {
	raw, _ := json.Marshal(map[string]any{"_tag": "OrchestratorMcpFailure", "code": code, "message": message})
	writeT3Result(w, id, map[string]any{"isError": true, "content": []map[string]any{{"type": "text", "text": string(raw)}}})
}

// toolList answers tools/list: the tools the bridge reads the arguments of, t3_thread_launch's with generateTitle unless
// the server is older (namesNot).
func (f *fakeT3Code) toolList(w http.ResponseWriter, id json.RawMessage) {
	f.mu.Lock()
	names := !f.namesNot
	f.mu.Unlock()
	launch := map[string]any{"projectId": map[string]any{"type": "string"}, "title": map[string]any{"type": "string"},
		"message": map[string]any{"type": "string"}}
	if names {
		launch["generateTitle"] = map[string]any{"type": "boolean"}
	}
	writeT3Result(w, id, map[string]any{"tools": []map[string]any{
		{"name": "t3_thread_list", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}},
		{"name": "t3_thread_launch", "inputSchema": map[string]any{"type": "object", "properties": launch, "required": []string{"title"}}},
	}})
}

// threadUpdate answers t3_thread_update as T3 Code: held to the caller's mode ceiling, a rename takes the title given
// and regenerate_title names the thread from its first message.
func (f *fakeT3Code) threadUpdate(w http.ResponseWriter, id json.RawMessage, args map[string]any, fullAccess bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tid, _ := args["threadId"].(string)
	action, _ := args["action"].(string)
	title, _ := args["title"].(string)
	if f.threads == nil {
		f.threads = t3codeFakeThreads()
	}
	i := slices.IndexFunc(f.threads, func(th map[string]any) bool { return th["threadId"] == tid })
	if i < 0 {
		mode, ok := f.started[tid]
		if !ok {
			writeT3Failure(w, id, "thread_not_found", "No thread "+tid+".")
			return
		}
		f.threads = append(f.threads, map[string]any{"threadId": tid, "projectId": "proj-1", "status": "running",
			"runtimeMode": mode, "interactionMode": "default", "itemCount": 1, "updatedAt": "2026-11-20T11:00:00.000Z"})
		i = len(f.threads) - 1
	}
	if mode := fmt.Sprint(f.threads[i]["runtimeMode"]); !fullAccess && !t3codeWithinCeiling(mode) {
		writeT3Failure(w, id, "runtime_mode_escalation_denied", "Thread runs in "+mode+"/default, above this caller's approval-required/default limit.")
		return
	}
	how := map[bool]string{true: "full", false: "mcp"}[fullAccess]
	switch action {
	case "rename":
		f.updates = append(f.updates, strings.Join([]string{how, tid, action, title}, " "))
		f.threads[i]["title"] = title
	case "regenerate_title":
		f.updates = append(f.updates, strings.Join([]string{how, tid, action}, " "))
		f.threads[i]["title"] = "Generated title"
	default:
		writeT3Failure(w, id, "invalid_request", "Unknown action.")
		return
	}
	f.threads[i]["updatedAt"] = "2026-11-20T12:00:00.000Z"
	writeT3Tool(w, id, map[string]any{"threadId": tid, "action": action, "title": f.threads[i]["title"], "sequence": 1})
}

// launchedIn notes the runtime mode the thread threadID was launched in. f.mu held.
func (f *fakeT3Code) launchedIn(threadID, mode string) {
	if f.started == nil {
		f.started = map[string]string{}
	}
	f.started[threadID] = mode
}

// cli stands in for the t3 command line.
func (f *fakeT3Code) cli(_ context.Context, stdin string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	joined := strings.Join(args, " ")
	switch {
	case strings.Contains(joined, "--label Persona read marks") || strings.HasPrefix(joined, "auth session revoke seen-"):
		return f.seen.Run(context.Background(), stdin, args...)
	case strings.HasPrefix(joined, "auth session issue "):
		if !strings.Contains(joined, "--subject mcp-client") || !strings.Contains(joined, "--json") {
			return nil, errors.New("t3 auth: unexpected flags " + joined)
		}
		return json.Marshal(map[string]any{"sessionId": "sess-1", "token": f.token, "expiresAt": "2026-11-28T00:00:00.000Z"})
	case strings.HasPrefix(joined, "auth session revoke "):
		sid := args[len(args)-1]
		f.revoked = append(f.revoked, sid)
		delete(f.full, f.fullIDs[sid])
		return []byte("{}"), nil
	case joined == "auth session list --json":
		list := []map[string]any{{"sessionId": "sess-1", "client": map[string]any{"label": "Persona"}}}
		for _, sid := range slices.Sorted(maps.Keys(f.fullIDs)) {
			if label, ok := f.full[f.fullIDs[sid]]; ok {
				list = append(list, map[string]any{"sessionId": sid, "client": map[string]any{"label": label}})
			}
		}
		return json.Marshal(list)
	case strings.HasPrefix(joined, "auth pairing create ") && f.noPairing:
		return nil, errors.New("t3 auth: unknown command pairing")
	case strings.HasPrefix(joined, "auth pairing create "):
		label, ok := strings.CutPrefix(joined[strings.Index(joined, "--label "):], "--label ")
		label = strings.TrimSuffix(label, " --json")
		// A code approves a session only at an access its scopes cover: full access needs these four.
		fullAccess := "--scope orchestration:read --scope orchestration:operate --scope settings:write --scope source-control:write "
		if !ok || !strings.HasSuffix(joined, " --json") || !strings.Contains(joined, "--ttl 2m") || !strings.Contains(joined, fullAccess) {
			return nil, errors.New("t3 auth: unexpected flags " + joined)
		}
		f.pairings = append(f.pairings, label)
		return json.Marshal(map[string]any{"id": "pair-1", "credential": "PAIRCODE2345", "label": label})
	case strings.HasPrefix(joined, "thread send --json "):
		if f.failSendSubstr != "" && strings.Contains(stdin, f.failSendSubstr) {
			return nil, errors.New("t3 thread send: transient connection error")
		}
		f.sends = append(f.sends, args[3]+" "+stdin)
		f.queueOps = append(f.queueOps, "send "+args[3]+" "+stdin)
		// A busy thread (a running turn, one waiting on a question among them) gets the message as its next turn.
		threads, delivery := f.threads, "started"
		if threads == nil {
			threads = t3codeFakeThreads()
		}
		if i := slices.IndexFunc(threads, func(th map[string]any) bool { return th["threadId"] == args[3] }); i >= 0 &&
			t3codeLive(fmt.Sprint(threads[i]["status"])) {
			delivery = "queued"
		}
		return json.Marshal(map[string]any{"threadId": args[3], "status": delivery, "delivery": delivery})
	case strings.HasPrefix(joined, "thread start --json "):
		// t3 thread start --json --title=<title> [--generate-title] [--provider <instance> --model <model>
		// [--option <id>=<value>]...] <project> -
		rest, flags, opts, generate := args[3:], map[string]string{}, []string{}, false
		for len(rest) > 2 && strings.HasPrefix(rest[0], "--") {
			if v, ok := strings.CutPrefix(rest[0], "--title="); ok {
				flags["--title"], rest = v, rest[1:]
				continue
			}
			switch rest[0] {
			case "--generate-title":
				if f.namesNot {
					return nil, errors.New("t3 thread: unknown flag --generate-title")
				}
				generate, rest = true, rest[1:]
				continue
			case "--option":
				opts = append(opts, rest[1])
			default:
				flags[rest[0]] = rest[1]
			}
			rest = rest[2:]
		}
		title, titled := flags["--title"]
		delete(flags, "--title")
		if len(rest) != 2 || rest[1] != "-" || (flags["--provider"] == "") != (flags["--model"] == "") || len(flags) > 2 ||
			(len(opts) > 0 && flags["--provider"] == "") || !titled || strings.TrimSpace(title) == "" {
			return nil, errors.New("t3 thread: unexpected arguments " + joined)
		}
		f.titles = append(f.titles, strings.Join(slices.DeleteFunc([]string{"cli", title, map[bool]string{true: "generate"}[generate]},
			func(s string) bool { return s == "" }), " "))
		f.launchedIn(cmp.Or(f.startID, "thr-new"), "full-access")
		project := rest[0]
		ran, defOpts, err := f.startModel(project, flags["--provider"], flags["--model"])
		if err != nil {
			return nil, errors.New("t3 thread: " + err.Error())
		}
		opts = append(opts, defOpts...)
		// The command line signs in at full access and passes no mode: the project's default, full access.
		f.launches = append(f.launches, "cli "+ran+" "+cmp.Or(strings.Join(opts, ","), "-")+" full-access/default")
		f.starts = append(f.starts, project+" "+stdin)
		return json.Marshal(map[string]any{"threadId": cmp.Or(f.startID, "thr-new"), "projectId": project, "runId": "run-9"})
	}
	return nil, errors.New("t3: unexpected command " + joined)
}

// useFakeT3Code points the bridge's discovery and command line at f: a T3 home whose state names f's server.
func useFakeT3Code(t *testing.T, f *fakeT3Code) {
	home := t.TempDir()
	t.Setenv("T3CODE_HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "userdata"), 0o755); err != nil {
		t.Fatal(err)
	}
	st, _ := json.Marshal(map[string]any{"version": 1, "pid": os.Getpid(), "port": 1, "origin": f.srv.URL, "serverVersion": "0.1.11"})
	if err := os.WriteFile(filepath.Join(home, "userdata", "server-runtime.json"), st, 0o600); err != nil {
		t.Fatal(err)
	}
	oldBin, oldRun, oldAlive := t3codeBin, t3codeRun, t3codeAlive
	oldPoll, oldRestart := t3codeBridgePoll, t3codeBridgeRestart
	t3codeBin = func() string { return "/fake/bin/t3" }
	t3codeRun = f.cli
	t3codeAlive = func(int) bool { return true }
	t3codeBridgePoll, t3codeBridgeRestart = 30*time.Millisecond, 30*time.Millisecond
	syncT3Knobs()
	t.Cleanup(func() {
		t3codeBin, t3codeRun, t3codeAlive = oldBin, oldRun, oldAlive
		t3codeBridgePoll, t3codeBridgeRestart = oldPoll, oldRestart
		syncT3Knobs()
	})
}

func TestT3CodeEngineDetected(t *testing.T) {
	n, _ := runtimeNode(t)
	t.Setenv("T3CODE_HOME", t.TempDir())
	oldBin := t3codeBin
	t.Cleanup(func() { t3codeBin = oldBin; syncT3Knobs() })
	t3codeBin = func() string { return "" }
	if e := n.t3codeEngine(context.Background()); e.ID != proto.EngineT3Code || e.Name != "T3 Code" || e.Available {
		t.Fatalf("without T3 Code: %+v", e)
	}
	t3codeBin = func() string { return "/fake/bin/t3" }
	if e := n.t3codeEngine(context.Background()); !e.Available || e.Version != "" {
		t.Fatalf("t3 installed, server not running: %+v", e)
	}

	f := newFakeT3Code(t)
	useFakeT3Code(t, f)
	t3codeBin = func() string { return "" }
	if e := n.t3codeEngine(context.Background()); !e.Available || e.Version != "0.1.11" || !strings.Contains(e.Note, "t3") {
		t.Fatalf("server running without the t3 command line: %+v", e)
	}

	var found bool
	for _, x := range n.engines(context.Background(), "") {
		found = found || x.ID == proto.EngineT3Code
	}
	if !found {
		t.Fatal("node.info's engines leave T3 Code out")
	}
}
func TestT3CodeServerStateNeedsLoopbackAndALiveProcess(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "userdata"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(origin string) {
		st, _ := json.Marshal(map[string]any{"version": 1, "pid": os.Getpid(), "port": 3773, "origin": origin, "serverVersion": "0.1.11"})
		if err := os.WriteFile(filepath.Join(home, "userdata", "server-runtime.json"), st, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	oldAlive := t3code.Alive
	t.Cleanup(func() { t3code.Alive = oldAlive })
	t3code.Alive = func(int) bool { return true }
	for origin, want := range map[string]bool{
		"http://127.0.0.1:3773": true,
		"http://localhost:3773": true,
		"http://[::1]:3773":     true,
		"http://192.0.2.7:3773": false, // the bridge sends its session only to this computer
		"https://127.0.0.1:1":   false,
		"":                      false,
		// User info that names this computer while the request goes elsewhere (the session token would leave it).
		"http://localhost:80@evil.example":      false,
		"http://127.0.0.1:1@evil.example":       false,
		"http://localhost:3773@evil.example:80": false,
		"http://[::1]:3773@evil.example":        false,
	} {
		write(origin)
		if _, ok := t3codeServerOf(home); ok != want {
			t.Errorf("origin %q: found %v, want %v", origin, ok, want)
		}
	}
	write("http://127.0.0.1:3773")
	t3code.Alive = func(int) bool { return false }
	if _, ok := t3codeServerOf(home); ok {
		t.Error("a server whose process is gone is still found")
	}
}

// The MCP endpoint is built from the parsed origin, and only for a plain http origin on this computer: nothing in the
// origin may send the request, and with it the bridge's session token, anywhere else.
func TestT3CodeMCPEndpointOnlyForAPlainLoopbackOrigin(t *testing.T) {
	for origin, want := range map[string]string{
		"http://127.0.0.1:3773":  "http://127.0.0.1:3773/mcp",
		"http://127.0.0.1:3773/": "http://127.0.0.1:3773/mcp",
		"http://localhost:3773":  "http://localhost:3773/mcp",
		"http://[::1]:3773":      "http://[::1]:3773/mcp",
		"http://127.0.0.1":       "http://127.0.0.1/mcp",
		"http://127.8.9.10:3773": "http://127.8.9.10:3773/mcp",
		// User info: the host the request goes to is the one after the @.
		"http://localhost:80@evil.example":      "",
		"http://127.0.0.1:1@evil.example":       "",
		"http://localhost:3773@evil.example:80": "",
		"http://[::1]:3773@evil.example":        "",
		"http://user@127.0.0.1:3773":            "", // loopback, but no user info is ever expected
		"http://user:pass@localhost:3773":       "",
		// Not this computer, or not plain http.
		"http://evil.example:3773":           "",
		"http://192.0.2.7:3773":              "",
		"http://localhost.evil.example:3773": "",
		"http://127.0.0.1.evil.example":      "",
		"https://127.0.0.1:3773":             "",
		"HTTP://127.0.0.1:3773":              "http://127.0.0.1:3773/mcp", // the scheme is case-insensitive and parsed lower
		"ws://127.0.0.1:3773":                "",
		"http:127.0.0.1:3773":                "",
		"//127.0.0.1:3773":                   "",
		"127.0.0.1:3773":                     "",
		"":                                   "",
		// Anything after the host that the endpoint would have been joined onto.
		"http://127.0.0.1:3773/evil":           "",
		"http://127.0.0.1:3773?x=1":            "",
		"http://127.0.0.1:3773?":               "",
		"http://127.0.0.1:3773#frag":           "",
		"http://127.0.0.1:3773/%2e%2e":         "",
		"http://localhost:x@evil.example":      "",
		"http://127.0.0.1:3773\\@evil.example": "",
		"http://[::1%25eth0]:3773":             "",
	} {
		got, ok := t3codeMCPEndpoint(origin)
		if ok != (want != "") || got != want {
			t.Errorf("origin %q: endpoint %q (ok %v), want %q", origin, got, ok, want)
		}
	}
}

// A thread T3 Code launched for an MCP caller, every `t3 thread start` among them, has the id "mcp:<uuid>", and ":" is
// not a session id's: its session id has "_" for it and a hash of the id after, so it is started, listed and sent to
// like any other, and two thread ids never share a session id.
func TestT3CodeThreadsLaunchedForMCPCallers(t *testing.T) {
	for id, want := range map[string]string{
		"thr-1":                                "t3code-thr-1",
		"5c62a1e0-1f2b-4c3d-8e9f-0a1b2c3d4e5f": "t3code-5c62a1e0-1f2b-4c3d-8e9f-0a1b2c3d4e5f", // unchanged where valid
		"":                                     "",
	} {
		if got := t3codeSessionID(id); got != want {
			t.Errorf("%q: %q, want %q", id, got, want)
		}
	}
	const launched = "mcp:9a8b7c6d-1e2f-4a3b-8c4d-5e6f7a8b9c0d"
	sid := t3codeSessionID(launched)
	if !strings.HasPrefix(sid, "t3code-mcp_9a8b7c6d-") || !runtimeIDRe.MatchString(sid) || sid == t3codeSessionID("mcp_9a8b7c6d-1e2f-4a3b-8c4d-5e6f7a8b9c0d") {
		t.Fatalf("session id of %q = %q", launched, sid)
	}

	f := newFakeT3Code(t)
	f.startID = launched
	n := startT3CodeTitles(t, f)
	raw, err := nodeCall(t, n, "session.start", map[string]any{"cwd": "/code/demo", "prompt": "Hello T3"})
	if err != nil {
		t.Fatalf("a start T3 Code launches as %q: %v", launched, err)
	}
	var started struct {
		Session proto.Session `json:"session"`
	}
	_ = json.Unmarshal(raw, &started)
	if started.Session.SessionID != sid {
		t.Fatalf("started = %q, want %q", started.Session.SessionID, sid)
	}
	f.mu.Lock()
	f.threads = append(t3codeFakeThreads(), map[string]any{"threadId": launched, "projectId": "proj-1", "title": "Hello T3",
		"status": "running", "providerInstanceId": "codex", "model": "gpt-5", "runtimeMode": "full-access",
		"interactionMode": "default", "itemCount": 1, "updatedAt": "2026-11-20T11:00:00.000Z"})
	calls := f.listCalls
	f.mu.Unlock()
	waitFor(t, "two refreshes", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.listCalls >= calls+2 })
	if s := listed(t, n)[sid]; s.Title != "Hello T3" || s.Agent != "codex" {
		t.Fatalf("the launched thread listed as %+v", s)
	}
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": sid, "text": "and the tests"}); err != nil {
		t.Fatalf("a message to it: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sends) != 1 || f.sends[0] != launched+" and the tests" {
		t.Errorf("sends = %q", f.sends)
	}
}

func TestT3CodeMappings(t *testing.T) {
	for in, want := range map[[2]string]string{
		{"approval-required", "default"}: "default",
		{"auto-accept-edits", "default"}: "acceptEdits",
		{"auto", "default"}:              "auto",
		{"full-access", "default"}:       proto.ModeBypass,
		{"full-access", "plan"}:          "plan",
		{"", ""}:                         "",
	} {
		if got := t3codeMode(in[0], in[1]); got != want {
			t.Errorf("t3codeMode(%q, %q) = %q, want %q", in[0], in[1], got, want)
		}
	}
	for in, want := range map[string]string{"claudeAgent": "claude", "codex": "codex", "opencode": "opencode", "pi": "pi", "": "codex"} {
		if got := t3codeAgent(in); got != want {
			t.Errorf("t3codeAgent(%q) = %q, want %q", in, got, want)
		}
	}
	if t3codeSessionID("") != "" || t3codeSessionID("thr_1") != "t3code-thr_1" || t3codeSessionID(strings.Repeat("x", 130)) != "" {
		t.Error("t3codeSessionID")
	}
	if sid := t3codeSessionID("odd id"); !strings.HasPrefix(sid, "t3code-odd_id-") || !runtimeIDRe.MatchString(sid) {
		t.Errorf("t3codeSessionID(%q) = %q", "odd id", sid)
	}
}

func TestT3CodeBridgeSessionsAndOperations(t *testing.T) {
	f := newFakeT3Code(t)
	useFakeT3Code(t, f)
	n, _ := runtimeNode(t)
	if _, err := nodeCall(t, n, "engine.use", map[string]any{"engine": proto.EngineT3Code}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.runtimeHost.setT3CodeBridge(false) })

	waitFor(t, "T3 Code threads listed", func() bool {
		m := listed(t, n)
		return m["t3code-thr-1"].SessionID != "" && m["t3code-thr-2"].SessionID != ""
	})
	got := listed(t, n)
	s1, s2 := got["t3code-thr-1"], got["t3code-thr-2"]
	if s1.Host != proto.EngineT3Code || s1.Title != "Tidy the build" || s1.Cwd != "/code/demo" || s1.SpaceName != "Demo App" ||
		s1.Agent != "claude" || s1.Status != proto.StatusWorking || s1.PermissionMode != proto.ModeBypass || s1.Model != "claude-sonnet" {
		t.Fatalf("thr-1 = %+v", s1)
	}
	if s2.Title != "Demo App Docs" || s2.Status != proto.StatusBlocked || s2.PermissionMode != "plan" || s2.Agent != "codex" {
		t.Fatalf("thr-2 = %+v", s2)
	}

	raw, err := nodeCall(t, n, "session.items", map[string]any{"session_id": "t3code-thr-1", "limit": 50})
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Items   []proto.Item `json:"items"`
		ToSeq   int          `json:"to_seq"`
		HasMore bool         `json:"has_more"`
	}
	_ = json.Unmarshal(raw, &page)
	if page.ToSeq != 5 || page.HasMore || len(page.Items) != 4 {
		t.Fatalf("page = %+v", page)
	}
	if it := page.Items[0]; it.Role != "user" || it.Kind != proto.KindText || it.Text != "Tidy the build please" || it.Seq != 1 {
		t.Fatalf("first item = %+v", it)
	}
	if it := page.Items[1]; it.Kind != proto.KindThinking {
		t.Fatalf("reasoning = %+v", it)
	}
	if it := page.Items[2]; it.Kind != proto.KindToolUse || it.ToolName != "make lint" {
		t.Fatalf("command = %+v", it)
	}
	if it := page.Items[3]; it.Role != "assistant" || it.Text != "The build is tidy." || it.Seq != 5 {
		t.Fatalf("last item = %+v", it)
	}

	raw, err = nodeCall(t, n, "session.items", map[string]any{"session_id": "t3code-thr-1", "limit": 2})
	if err != nil {
		t.Fatal(err)
	}
	page.Items = nil
	_ = json.Unmarshal(raw, &page)
	if !page.HasMore || len(page.Items) != 1 || page.Items[0].Seq != 5 {
		t.Fatalf("last two positions = %+v", page)
	}

	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": "t3code-thr-1", "text": "also the tests", "client_msg_id": "msg-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeCall(t, n, "session.interrupt", map[string]any{"session_id": "t3code-thr-1"}); err != nil {
		t.Fatalf("interrupting a full-access thread: %v", err) // with a full-access session of its own
	}
	if _, err := nodeCall(t, n, "session.interrupt", map[string]any{"session_id": "t3code-thr-2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeCall(t, n, "session.close", map[string]any{"session_id": "t3code-thr-2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeCall(t, n, "session.start", map[string]any{"cwd": "/code/demo/docs/guide", "prompt": "Write the guide"}); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeCall(t, n, "session.start", map[string]any{"cwd": "/elsewhere", "prompt": "Nothing"}); err == nil {
		t.Fatal("a start outside every T3 project was taken")
	}

	f.mu.Lock()
	if !f.initialized || !f.pinged {
		t.Errorf("initialized=%v pinged=%v", f.initialized, f.pinged)
	}
	if len(f.sends) != 1 || f.sends[0] != "thr-1 also the tests" {
		t.Errorf("sends = %q", f.sends)
	}
	if !slices.Equal(f.interrupts, []string{"thr-1", "thr-2"}) || len(f.archived) != 1 || f.archived[0] != "thr-2 archive" {
		t.Errorf("interrupts = %q archived = %q", f.interrupts, f.archived)
	}
	if len(f.starts) != 1 || f.starts[0] != "proj-2 Write the guide" { // the deepest project holding the folder
		t.Errorf("starts = %q", f.starts)
	}
	if len(f.pairings) != 1 || !strings.HasPrefix(f.pairings[0], "Persona stop ") || !slices.Equal(f.fullCalls, []string{"t3_thread_interrupt thr-1"}) {
		t.Errorf("pairings = %q, full-access calls = %q: want one sign-in, for stopping thr-1", f.pairings, f.fullCalls)
	}
	f.mu.Unlock()

	n.runtimeHost.setT3CodeBridge(false)
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.revoked, []string{"sess-full-1", "sess-1"}) { // the stop's session, then the bridge's
		t.Errorf("the bridge's session was not revoked when it stopped: %q", f.revoked)
	}
}

// A start with no first message (the apps' New Agent sends it as an ordinary message once the session is there) opens a
// session that waits for it, and that message starts the T3 thread, which goes on under the same session id.
func TestT3CodeStartWithoutFirstMessageWaitsForIt(t *testing.T) {
	f := newFakeT3Code(t)
	n := startT3CodeTitles(t, f)

	raw, err := nodeCall(t, n, "session.start", map[string]any{"cwd": "/code/demo/src", "launcher": "claude"})
	if err != nil {
		t.Fatalf("a start with no first message: %v", err)
	}
	var started struct {
		Session proto.Session `json:"session"`
	}
	_ = json.Unmarshal(raw, &started)
	sid := started.Session.SessionID
	if !strings.HasPrefix(sid, "t3code-") || started.Session.Status != proto.StatusIdle || started.Session.Cwd != "/code/demo" ||
		started.Session.Title != "Demo App" {
		t.Fatalf("waiting session = %+v", started.Session)
	}
	f.mu.Lock()
	calls := f.listCalls
	starts := len(f.starts)
	f.mu.Unlock()
	if starts != 0 {
		t.Fatalf("a thread was started with no message: %q", f.starts)
	}
	waitFor(t, "two refreshes", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.listCalls >= calls+2 })
	if s := listed(t, n)[sid]; s.SessionID != sid || s.Status != proto.StatusIdle {
		t.Fatalf("the waiting session after a refresh = %+v, want it still listed", s)
	}
	raw, err = nodeCall(t, n, "session.items", map[string]any{"session_id": sid, "limit": 50})
	if err != nil {
		t.Fatalf("reading the waiting session: %v", err)
	}
	var page struct {
		Items []proto.Item `json:"items"`
	}
	_ = json.Unmarshal(raw, &page)
	if len(page.Items) != 0 {
		t.Fatalf("waiting items = %+v", page.Items)
	}

	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": sid, "text": "Hello T3", "client_msg_id": "first-1"}); err != nil {
		t.Fatalf("the first message: %v", err)
	}
	f.mu.Lock()
	f.threads = append(t3codeFakeThreads(), map[string]any{"threadId": "thr-new", "projectId": "proj-1", "title": "Hello T3",
		"status": "running", "providerInstanceId": "claudeAgent", "model": "claude-sonnet", "runtimeMode": "full-access",
		"interactionMode": "default", "itemCount": 1, "updatedAt": "2026-11-20T11:00:00.000Z"})
	f.mu.Unlock()
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": sid, "text": "and the tests", "client_msg_id": "next-1"}); err != nil {
		t.Fatalf("the next message: %v", err)
	}
	waitFor(t, "the thread under the waiting session's id", func() bool {
		m := listed(t, n)
		return m[sid].Title == "Hello T3" && m[sid].Agent == "claude" && m["t3code-thr-new"].SessionID == ""
	})
	if _, err := nodeCall(t, n, "session.items", map[string]any{"session_id": sid, "limit": 50}); err != nil {
		t.Fatalf("reading the started thread: %v", err)
	}
	f.mu.Lock()
	if len(f.starts) != 1 || f.starts[0] != "proj-1 Hello T3" {
		t.Errorf("starts = %q", f.starts)
	}
	if len(f.sends) != 1 || f.sends[0] != "thr-new and the tests" {
		t.Errorf("sends = %q", f.sends)
	}
	f.mu.Unlock()

	if _, err := nodeCall(t, n, "session.start", map[string]any{"cwd": "/elsewhere"}); err == nil {
		t.Fatal("a start outside every T3 project was taken")
	}
	raw, err = nodeCall(t, n, "session.start", map[string]any{"cwd": "/code/demo"})
	if err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(raw, &started)
	if _, err := nodeCall(t, n, "session.close", map[string]any{"session_id": started.Session.SessionID}); err != nil {
		t.Fatalf("closing a waiting session: %v", err)
	}
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": started.Session.SessionID, "text": "too late"}); err == nil {
		t.Fatal("a message to a closed waiting session was taken")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.starts) != 1 {
		t.Errorf("a closed waiting session started a thread: %q", f.starts)
	}
}

// A message's pictures go to T3 Code through its MCP tools (t3codebridge_pictures.go): uploaded, then sent to the thread
// with the message's text, or starting a thread with it. They are sent with a session signed in for that message at
// full access (the session the bridge reads with is held to approval-required, below T3 Code's default full access),
// revoked once the message is sent.
func TestT3CodeSendsPictures(t *testing.T) {
	f := newFakeT3Code(t)
	n := startT3CodeTitles(t, f)

	pic := func(mime, data string) map[string]any {
		return map[string]any{"mime": mime, "data": base64.StdEncoding.EncodeToString([]byte(data))}
	}
	png, jpeg := "\x89PNG\r\n\x1a\nred", "\xff\xd8\xffblue"
	signedIn := func() (pairings, revoked []string, live int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return append([]string{}, f.pairings...), append([]string{}, f.revoked...), len(f.full)
	}

	// To a full-access thread: text and two pictures.
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": "t3code-thr-1", "text": "what is on these",
		"images": []any{pic("image/png", png), pic("image/jpeg", jpeg)}}); err != nil {
		t.Fatalf("a message with pictures: %v", err)
	}
	pairings, revoked, live := signedIn()
	if len(pairings) != 1 || !strings.HasPrefix(pairings[0], "Persona pictures ") || !slices.Contains(revoked, "sess-full-1") || live != 0 {
		t.Fatalf("pairings = %q, revoked = %q, full-access sessions left = %d: want one sign-in, revoked after", pairings, revoked, live)
	}
	// Pictures only, to the same thread: no message.
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": "t3code-thr-1",
		"images": []any{pic("image/jpg", jpeg)}}); err != nil {
		t.Fatalf("pictures with no text: %v", err)
	}
	// A start with no first message (the apps' New Agent), then a first message of a picture only.
	raw, err := nodeCall(t, n, "session.start", map[string]any{"cwd": "/code/demo"})
	if err != nil {
		t.Fatal(err)
	}
	var started struct {
		Session proto.Session `json:"session"`
	}
	_ = json.Unmarshal(raw, &started)
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": started.Session.SessionID,
		"images": []any{pic("", jpeg)}}); err != nil {
		t.Fatalf("a first message of a picture: %v", err)
	}

	f.mu.Lock()
	wantPictured := []string{"thr-1 what is on these picture-1.png:" + png + " picture-2.jpg:" + jpeg, "thr-1  picture-1.jpg:" + jpeg}
	if !slices.Equal(f.pictured, wantPictured) {
		t.Errorf("sent with pictures = %q, want %q", f.pictured, wantPictured)
	}
	wantLaunched := []string{"proj-1 Pictures  picture-1.jpg:" + jpeg}
	if !slices.Equal(f.launched, wantLaunched) {
		t.Errorf("launched = %q, want %q", f.launched, wantLaunched)
	}
	if len(f.sends) != 0 || len(f.starts) != 0 {
		t.Errorf("pictures went to the text-only command line: sends = %q, starts = %q", f.sends, f.starts)
	}
	if len(f.pairings) != 3 || len(f.full) != 0 || len(f.discarded) != 0 {
		t.Errorf("pairings = %q, full-access sessions left = %d, discarded = %q", f.pairings, len(f.full), f.discarded)
	}
	f.refuseSend = true
	f.mu.Unlock()

	// A send T3 Code refuses: the uploads are discarded and the session still revoked.
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": "t3code-thr-1", "text": "again",
		"images": []any{pic("image/png", png)}}); err == nil || !strings.Contains(err.Error(), "Unarchive") {
		t.Fatalf("a refused send: %v, want T3 Code's refusal", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.discarded) != 1 || f.discarded[0] != "pending-5" || len(f.full) != 0 || len(f.pictured) != 2 {
		t.Errorf("after a refused send: discarded = %q, full-access sessions left = %d, sent = %q", f.discarded, len(f.full), f.pictured)
	}
}

// A start handed its first message with pictures (the bridge's session.start; the node hands a start's pictures only to
// Antigravity and names saved files in the prompt for the others) starts the thread with them, as t3 thread start
// would: the deepest project holding the folder, the message's first line as its title.
func TestT3CodeStartsWithPictures(t *testing.T) {
	f := newFakeT3Code(t)
	useFakeT3Code(t, f)
	m := newT3CodeMCP(f.srv.URL+"/mcp", f.token)
	if err := m.InitializeForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	b := newT3CodeBridge(m, nil, t.Logf)
	b.SetNamesAtLaunchForTest(m.ToolTakesForTest(context.Background(), "t3_thread_launch", "generateTitle")) // as run
	b.SetProjectsForTest(map[string]t3codeProject{"proj-1": {ID: "proj-1", Title: "Demo App", WorkspaceRoot: "/code/demo"},
		"proj-2": {ID: "proj-2", Title: "Demo App Docs", WorkspaceRoot: "/code/demo/docs"}})
	png := "\x89PNG\r\n\x1a\nred"
	params, _ := json.Marshal(map[string]any{"cwd": "/code/demo/docs/guide", "prompt": "Read the chart\nthen fix the guide",
		"images": []map[string]any{{"mime": "image/png", "data": base64.StdEncoding.EncodeToString([]byte(png))}}})
	res, err := b.RequestForTest(context.Background(), "session.start", params)
	if err != nil {
		t.Fatalf("a start with a picture: %v", err)
	}
	row, _ := res.(map[string]any)["session"].(map[string]any)
	if row["session_id"] != t3codeSessionID(t3codeFakeLaunched) || row["title"] != "Read the chart" || row["started_by_persona"] != true {
		t.Fatalf("started = %v", row)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	want := []string{"proj-2 Read the chart Read the chart\nthen fix the guide picture-1.png:" + png}
	if !slices.Equal(f.launched, want) || len(f.starts) != 0 || len(f.full) != 0 {
		t.Errorf("launched = %q (want %q), command-line starts = %q, full-access sessions left = %d", f.launched, want, f.starts, len(f.full))
	}
}

// Pictures T3 Code does not take refuse the message before anything is sent, never answered ok after dropping them
// (#11084).
func TestT3CodeRefusesPicturesItCannotTake(t *testing.T) {
	b := newT3CodeBridge(nil, nil, t.Logf)
	png := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nred"))
	nine := make([]map[string]any, 9)
	for i := range nine {
		nine[i] = map[string]any{"mime": "image/png", "data": png}
	}
	big := base64.StdEncoding.EncodeToString(append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 10<<20)...))
	for name, images := range map[string][]map[string]any{
		"nine pictures": nine,
		"HEIC":          {{"mime": "image/heic", "data": base64.StdEncoding.EncodeToString([]byte("....ftypheic"))}},
		"not base64":    {{"mime": "image/png", "data": "%%%"}},
		"no data":       {{"mime": "image/png", "data": ""}},
		"over 10 MB":    {{"mime": "image/png", "data": big}},
	} {
		for _, method := range []string{"session.send", "session.start"} {
			params, _ := json.Marshal(map[string]any{"session_id": "t3code-thr-1", "text": "read this", "prompt": "read this",
				"cwd": "/code/demo", "images": images})
			_, err := b.RequestForTest(context.Background(), method, params)
			var rpcErr *rpc.Error
			if !errors.As(err, &rpcErr) || rpcErr.Code != "image_input_unsupported" {
				t.Errorf("%s, %s: %v, want image_input_unsupported", name, method, err)
			}
		}
	}
}

func TestT3CodeItemsShowToolsAndQuestionsReadably(t *testing.T) {
	item := func(typ, text string) proto.Item {
		t.Helper()
		it, ok := t3codeItem(t3codeTimelineItem{Position: 3, ItemID: "i3", Type: typ, Status: "running", Text: &text,
			UpdatedAt: "2026-11-20T09:59:03.000Z"})
		if !ok {
			t.Fatalf("%s item dropped", typ)
		}
		return it
	}

	ask := item("dynamic_tool", `{"toolName": "AskUserQuestion", "input": {"questions": [{"question": "Which folder should it scan?",
		"header": "Folder", "options": [{"label": "A new one", "description": "Only what you save there"}], "multiSelect": false}]}}`)
	if ask.Kind != proto.KindToolUse || ask.ToolName != "AskUserQuestion" || ask.Text != "" ||
		!strings.Contains(string(ask.ToolInput), `"Which folder should it scan?"`) {
		t.Fatalf("AskUserQuestion call = %+v", ask)
	}
	if it := item("dynamic_tool", `{"toolName": "ToolSearch", "input": {"query": "select:x"}, "output": "found x"}`); it.ToolName != "ToolSearch" ||
		it.Text != "found x" || string(it.ToolInput) != `{"query": "select:x"}` {
		t.Fatalf("call with a text output = %+v", it)
	}
	if it := item("dynamic_tool", `{"toolName": "mcp__docs__search", "input": {}, "output": {"hits": 2}}`); it.ToolName != "mcp__docs__search" ||
		it.Text != "{\n  \"hits\": 2\n}" {
		t.Fatalf("call with a structured output = %+v", it)
	}
	cut := `{"toolName": "Bash", "input": {"command": "ls`
	if it := item("dynamic_tool", cut); it.ToolName != "Tool" || it.Text != cut || it.ToolInput != nil {
		t.Fatalf("a page cut short = %+v", it)
	}

	questions := `[{"id": "q1", "header": "Folder", "question": "Which folder should it scan?", "options": [
		{"label": "A new one (Recommended)", "description": "Only what you save there"}, {"label": "Default", "description": ""}],
		"multiSelect": false}, {"id": "q2", "header": "Kinds", "question": "Kinds", "options": [{"label": "Video", "description": "Clips"}],
		"multiSelect": true}]`
	pending := item("user_input_request", questions)
	want := "Folder\nWhich folder should it scan?\n· A new one (Recommended) — Only what you save there\n· Default\n\nKinds\n· Video — Clips"
	if pending.Kind != proto.KindNotice || pending.Text != want {
		t.Fatalf("waiting question = %q, want %q", pending.Text, want)
	}
	answered := item("user_input_request", `{"answers": {"q1": "A new one (Recommended)", "q2": ["Video", "Audio"]}, "questions": `+questions+`}`)
	want = "Folder\nWhich folder should it scan?\n→ A new one (Recommended)\n\nKinds\n→ Video, Audio"
	if answered.Text != want {
		t.Fatalf("answered question = %q, want %q", answered.Text, want)
	}
	if it := item("user_input_request", `[{"id": "q1", "quest`); it.Text != `[{"id": "q1", "quest` {
		t.Fatalf("a page cut short = %q", it.Text)
	}
}

// A card's answers go back to T3 Code keyed by question id, as option values where an option has one, a multi-select
// as a list, and typed text only where the question takes it.
func TestT3CodeAnswersFromACard(t *testing.T) {
	var questions []t3codeQuestion
	if err := json.Unmarshal([]byte(`[
		{"id": "q1", "question": "Which folder?", "options": [{"label": "A new one", "description": "", "value": "new"}, {"label": "Default", "description": ""}]},
		{"id": "q2", "question": "Which kinds?", "multiSelect": true, "options": [{"label": "Video", "description": ""}, {"label": "Audio", "description": ""}]},
		{"id": "q3", "question": "Keep the originals?", "allowCustomAnswer": false, "options": [{"label": "Yes", "description": ""}]},
		{"id": "q4", "question": "Anything else?", "options": []},
		{"id": "q5", "header": "Size", "question": "", "multiSelect": true, "options": [{"label": "Small", "description": ""}]},
		{"id": "q6", "question": "Unanswered", "options": []}
	]`), &questions); err != nil {
		t.Fatal(err)
	}
	got := t3codeAnswers(questions, map[string]string{
		"Which folder?":       "A new one",
		"Which kinds?":        "Video, Audio",
		"Keep the originals?": "Only the best ones",
		"Anything else?":      "  Name it Saved  ",
		"Size":                "Whatever fits",
	})
	raw, _ := json.Marshal(got)
	if want := `{"q1":"new","q2":["Video","Audio"],"q4":"Name it Saved","q5":"Whatever fits"}`; string(raw) != want {
		t.Fatalf("answers = %s, want %s", raw, want)
	}
	ix := t3codeInteraction("t3code-thr-3", questions)
	if ix == nil || ix.Kind != proto.IxQuestion || len(ix.Questions) != 6 || ix.Questions[4].Question != "Size" ||
		ix.Questions[4].Header != "" || !ix.Questions[1].MultiSelect || ix.Questions[0].Options[0].Label != "A new one" {
		t.Fatalf("card = %+v", ix)
	}
	if t3codeInteraction("t3code-thr-3", nil) != nil {
		t.Fatal("a card without questions")
	}
}

// An option's preview (Claude Code's AskUserQuestion preview, which T3 Code passes on) reaches the card as drawn.
func TestT3CodeCardKeepsOptionPreviews(t *testing.T) {
	var questions []t3codeQuestion
	if err := json.Unmarshal([]byte(`[{"id": "q1", "header": "Rule", "question": "Which rule?", "options": [
		{"label": "Show it", "description": "Parent shows done", "preview": "● Parent 0/4\n  ● Child  done\n  ○ Other  not started"},
		{"label": "Keep it", "description": "No change"}]}]`), &questions); err != nil {
		t.Fatal(err)
	}
	ix := t3codeInteraction("t3code-thr-1", questions)
	if ix == nil || len(ix.Questions) != 1 || len(ix.Questions[0].Options) != 2 {
		t.Fatalf("card = %+v", ix)
	}
	opts := ix.Questions[0].Options
	if opts[0].Preview != "● Parent 0/4\n  ● Child  done\n  ○ Other  not started" || opts[1].Preview != "" {
		t.Fatalf("previews = %q, %q", opts[0].Preview, opts[1].Preview)
	}
}

// t3codeQuestionThreads: a full-access thread and an approval-required one, both running.
func t3codeQuestionThreads() []map[string]any {
	return []map[string]any{
		{"threadId": "thr-1", "projectId": "proj-1", "title": "Tidy the build", "status": "running",
			"providerInstanceId": "claudeAgent", "model": "claude-sonnet", "runtimeMode": "full-access",
			"interactionMode": "default", "itemCount": 5, "updatedAt": "2026-11-20T10:00:00.000Z"},
		{"threadId": "thr-3", "projectId": "proj-1", "title": "Save the clips", "status": "running",
			"providerInstanceId": "claudeAgent", "model": "claude-sonnet", "runtimeMode": "approval-required",
			"interactionMode": "default", "itemCount": 5, "updatedAt": "2026-11-20T10:00:00.000Z"},
	}
}

func t3codeFakeQuestions() []t3codeQuestion {
	var qs []t3codeQuestion
	_ = json.Unmarshal([]byte(`[
		{"id": "q1", "header": "Folder", "question": "Which folder should it scan?", "options": [
			{"label": "A new one", "description": "Only what you save there", "value": "new"},
			{"label": "Default", "description": "Everything you save"}]},
		{"id": "q2", "header": "Kinds", "question": "Which kinds?", "multiSelect": true, "options": [
			{"label": "Video", "description": ""}, {"label": "Audio", "description": ""}]}]`), &qs)
	return qs
}

func startT3CodeQuestions(t *testing.T, f *fakeT3Code, resolve func(proto.Interaction) proto.Resolution) (*Node, *runtimeHub) {
	t.Helper()
	useFakeT3Code(t, f)
	n, hub := runtimeNode(t)
	hub.mu.Lock()
	hub.resolve = resolve
	hub.mu.Unlock()
	if _, err := nodeCall(t, n, "engine.use", map[string]any{"engine": proto.EngineT3Code}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.runtimeHost.setT3CodeBridge(false) })
	return n, hub
}

func (h *runtimeHub) askedCards() []proto.Interaction {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]proto.Interaction{}, h.asked...)
}

// A thread that asks shows as Needs you while it waits, though its run keeps running in T3 Code, and its question
// becomes a card whose answer goes back to T3 Code: in a thread at approval-required with the bridge's own session, in
// a full-access one with a full-access session signed in for that answer, as T3 Code refuses the bridge's there.
func TestT3CodeQuestionsAreNeedsYouAndAnsweredFromACard(t *testing.T) {
	f := newFakeT3Code(t)
	f.threads = t3codeQuestionThreads()
	f.questions["thr-1"], f.questions["thr-3"] = []string{"req-full"}, []string{"req-1"}
	f.asked["req-full"], f.asked["req-1"] = t3codeFakeQuestions(), t3codeFakeQuestions()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	n, hub := startT3CodeQuestions(t, f, func(ix proto.Interaction) proto.Resolution {
		<-release
		return proto.Resolution{Answers: map[string]string{"Which folder should it scan?": "A new one", "Which kinds?": "Video, Audio"}}
	})

	waitFor(t, "both threads as Needs you", func() bool {
		m := listed(t, n)
		return m["t3code-thr-1"].Status == proto.StatusBlocked && m["t3code-thr-3"].Status == proto.StatusBlocked
	})
	waitFor(t, "both threads' cards", func() bool { return len(hub.askedCards()) == 2 })
	// A message typed instead waits in T3 Code behind the turn that asks: the send says it only queued.
	sent := func(sid string) map[string]any {
		t.Helper()
		raw, err := nodeCall(t, n, "session.send", map[string]any{"session_id": sid, "text": "use the new folder", "client_msg_id": "m-" + sid})
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		return m
	}
	if m := sent("t3code-thr-1"); m["ok"] != true || m["queued"] != true {
		t.Fatalf("a message to a thread waiting on its question: %v, want it queued", m)
	}
	release <- struct{}{}
	release <- struct{}{}
	waitFor(t, "the answers in T3 Code", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.responds) == 2
	})
	waitFor(t, "the answered threads back at work", func() bool {
		m := listed(t, n)
		return m["t3code-thr-1"].Status == proto.StatusWorking && m["t3code-thr-3"].Status == proto.StatusWorking
	})

	f.mu.Lock()
	slices.Sort(f.responds)
	want := []string{`thr-1 req-full {"q1":"new","q2":["Video","Audio"]}`, `thr-3 req-1 {"q1":"new","q2":["Video","Audio"]}`}
	if !slices.Equal(f.responds, want) {
		t.Errorf("responds = %q, want %q", f.responds, want)
	}
	if !slices.Equal(f.fullCalls, []string{"t3_pending_request respond thr-1"}) || len(f.pairings) != 1 || len(f.full) != 0 {
		t.Errorf("full-access calls = %q, pairings = %q, sessions left = %d: want only thr-1's answer, signed in once and revoked",
			f.fullCalls, f.pairings, len(f.full))
	}
	f.threads[1]["status"] = "completed"
	f.mu.Unlock()
	if m := sent("t3code-thr-3"); m["ok"] != true || m["queued"] != nil {
		t.Fatalf("a message to a thread at rest: %v, want it delivered", m)
	}
	cards := hub.askedCards()
	slices.SortFunc(cards, func(a, b proto.Interaction) int { return strings.Compare(a.SessionID, b.SessionID) })
	if c := cards[1]; c.ID != t3codeAskID("thr-3", "req-1") || c.SessionID != "t3code-thr-3" || c.Kind != proto.IxQuestion ||
		len(c.Questions) != 2 || c.Questions[0].Header != "Folder" || c.Questions[0].Options[1].Description != "Everything you save" {
		t.Fatalf("card = %+v", c)
	}
	if c := cards[0]; c.ID != t3codeAskID("thr-1", "req-full") || c.SessionID != "t3code-thr-1" || len(c.Questions) != 2 {
		t.Fatalf("full-access thread's card = %+v", c)
	}
}

// T3 Code takes an answer and a stop in a full-access thread only from a caller whose ceiling covers full access, and
// refuses the bridge's own session (held to approval-required) both. So the card's answer and Stop each go with a
// full-access session signed in for them and revoked after, while the threads are listed and read with the bridge's
// own session: no sign-in for a refresh (#17893).
func TestT3CodeFullAccessThreadAnsweredAndStoppedFromThePhone(t *testing.T) {
	f := newFakeT3Code(t)
	f.threads = t3codeQuestionThreads()[:1] // thr-1, full access
	f.questions["thr-1"] = []string{"req-full"}
	f.asked["req-full"] = t3codeFakeQuestions()

	// The bridge's own session: T3 Code lists and reads the question for it, but refuses its answer and its stop.
	own := newT3CodeMCP(f.srv.URL+"/mcp", f.token)
	ctx := context.Background()
	if err := own.InitializeForTest(ctx); err != nil {
		t.Fatal(err)
	}
	var listedReqs struct {
		RequestIDs []string `json:"requestIds"`
	}
	if err := own.CallForTest(ctx, "t3_pending_request", map[string]any{"action": "list", "threadId": "thr-1"}, &listedReqs); err != nil ||
		!slices.Equal(listedReqs.RequestIDs, []string{"req-full"}) {
		t.Fatalf("listing with the bridge's session: %v %q", err, listedReqs.RequestIDs)
	}
	err := own.CallForTest(ctx, "t3_pending_request", map[string]any{"action": "respond", "threadId": "thr-1", "requestId": "req-full",
		"answers": map[string]any{"q1": "new"}}, nil)
	if !t3codeEscalationDeniedForTest(err) {
		t.Fatalf("answering with the bridge's session: %v, want runtime_mode_escalation_denied", err)
	}
	if err := own.CallForTest(ctx, "t3_thread_interrupt", map[string]any{"threadId": "thr-1", "stop": true}, nil); !t3codeEscalationDeniedForTest(err) {
		t.Fatalf("stopping with the bridge's session: %v, want runtime_mode_escalation_denied", err)
	}
	own.CloseForTest()

	n, hub := startT3CodeQuestions(t, f, func(ix proto.Interaction) proto.Resolution {
		return proto.Resolution{Answers: map[string]string{"Which folder should it scan?": "Default", "Which kinds?": "Audio"}}
	})
	waitFor(t, "the full-access thread's card", func() bool { return len(hub.askedCards()) == 1 })
	if c := hub.askedCards()[0]; c.SessionID != "t3code-thr-1" || c.ID != t3codeAskID("thr-1", "req-full") {
		t.Fatalf("card = %+v", c)
	}
	waitFor(t, "the answer in T3 Code", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.responds) == 1
	})
	waitFor(t, "the answered thread back at work", func() bool { return listed(t, n)["t3code-thr-1"].Status == proto.StatusWorking })
	if _, err := nodeCall(t, n, "session.interrupt", map[string]any{"session_id": "t3code-thr-1"}); err != nil {
		t.Fatalf("Stop on the full-access thread: %v", err)
	}
	f.mu.Lock()
	seen := f.listCalls
	f.mu.Unlock()
	waitFor(t, "a few more refreshes", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.listCalls >= seen+5
	})

	f.mu.Lock()
	defer f.mu.Unlock()
	if want := `thr-1 req-full {"q1":"Default","q2":["Audio"]}`; len(f.responds) != 1 || f.responds[0] != want {
		t.Errorf("responds = %q, want %q", f.responds, want)
	}
	if !slices.Equal(f.interrupts, []string{"thr-1"}) {
		t.Errorf("interrupts = %q", f.interrupts)
	}
	if want := []string{"t3_pending_request respond thr-1", "t3_thread_interrupt thr-1"}; !slices.Equal(f.fullCalls, want) {
		t.Errorf("full-access calls = %q, want %q: lists and reads go with the bridge's own session", f.fullCalls, want)
	}
	if len(f.pairings) != 2 || !strings.HasPrefix(f.pairings[0], "Persona answer ") || !strings.HasPrefix(f.pairings[1], "Persona stop ") {
		t.Errorf("pairings = %q, want one sign-in for the answer and one for the stop", f.pairings)
	}
	if !slices.Contains(f.revoked, "sess-full-1") || !slices.Contains(f.revoked, "sess-full-2") || len(f.full) != 0 {
		t.Errorf("revoked = %q, full-access sessions left = %d: want both revoked", f.revoked, len(f.full))
	}
}

// t3codeEscalationDeniedForTest is T3 Code's refusal of a caller below the thread's mode (runtime_mode_escalation_denied).
func t3codeEscalationDeniedForTest(err error) bool {
	var te *t3codeToolError
	return errors.As(err, &te) && te.Code == "runtime_mode_escalation_denied"
}

// An answer T3 Code does not take leaves the phone something: the question asks again on a new card, once; when that
// answer fails too, the question is left to T3 Code, its thread Needs you, and no card comes back.
func TestT3CodeFailedAnswerAsksAgainThenLeavesItToT3Code(t *testing.T) {
	f := newFakeT3Code(t)
	f.threads = t3codeQuestionThreads()[:1]
	f.questions["thr-1"] = []string{"req-full"}
	f.asked["req-full"] = t3codeFakeQuestions()
	f.refuseRespond = 2
	n, hub := startT3CodeQuestions(t, f, func(ix proto.Interaction) proto.Resolution {
		return proto.Resolution{Answers: map[string]string{"Which folder should it scan?": "A new one"}}
	})
	waitFor(t, "the card asked again after the failed answer", func() bool { return len(hub.askedCards()) == 2 })
	cards := hub.askedCards()
	if cards[0].ID != t3codeAskID("thr-1", "req-full") || cards[1].ID == cards[0].ID || cards[1].SessionID != "t3code-thr-1" ||
		len(cards[1].Questions) != 2 {
		t.Fatalf("cards = %+v, want the question again on a card of a new id", cards)
	}
	waitFor(t, "the second answer tried", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.refuseRespond == 0
	})
	f.mu.Lock()
	seen := f.listCalls
	f.mu.Unlock()
	waitFor(t, "a few more refreshes", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.listCalls >= seen+5
	})
	if got := len(hub.askedCards()); got != 2 {
		t.Fatalf("%d cards, want none after the second failed answer", got)
	}
	if s := listed(t, n)["t3code-thr-1"]; s.Status != proto.StatusBlocked {
		t.Fatalf("thr-1 = %+v, want Needs you: its question is left to T3 Code", s)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.responds) != 0 || len(f.pairings) != 2 || len(f.full) != 0 {
		t.Fatalf("responds = %q, pairings = %q, sessions left = %d", f.responds, f.pairings, len(f.full))
	}
}

// A T3 Code that cannot sign in at full access (one without the sign-in for MCP clients) cannot take an answer in a
// thread above the bridge's ceiling: the question is left to T3 Code, and for a while so are the next ones there, which
// get no card nobody could answer. A thread at approval-required still gets its cards.
func TestT3CodeFullAccessSignInFailingLeavesQuestionsToT3Code(t *testing.T) {
	f := newFakeT3Code(t)
	f.threads = t3codeQuestionThreads()[:1]
	f.questions["thr-1"] = []string{"req-full"}
	f.asked["req-full"], f.asked["req-full-2"], f.asked["req-1"] = t3codeFakeQuestions(), t3codeFakeQuestions(), t3codeFakeQuestions()
	f.noPairing = true
	n, hub := startT3CodeQuestions(t, f, func(ix proto.Interaction) proto.Resolution {
		return proto.Resolution{Answers: map[string]string{"Which folder should it scan?": "A new one"}}
	})
	waitFor(t, "the card", func() bool { return len(hub.askedCards()) == 1 })
	waitFor(t, "the sign-in tried", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.clients) == 1
	})
	f.mu.Lock()
	seen := f.listCalls
	f.mu.Unlock()
	waitFor(t, "a few more refreshes", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.listCalls >= seen+3
	})
	f.mu.Lock()
	f.threads = t3codeQuestionThreads()
	f.questions["thr-1"] = []string{"req-full", "req-full-2"} // a new question in the full-access thread
	f.questions["thr-3"] = []string{"req-1"}                  // and one at approval-required
	f.mu.Unlock()
	waitFor(t, "the approval-required thread's answer", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.responds) == 1
	})
	f.mu.Lock()
	seen = f.listCalls
	f.mu.Unlock()
	waitFor(t, "a few more refreshes", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.listCalls >= seen+5
	})
	cards := hub.askedCards()
	if len(cards) != 2 || cards[0].SessionID != "t3code-thr-1" || cards[1].SessionID != "t3code-thr-3" {
		t.Fatalf("cards = %+v, want thr-1's first question and thr-3's, no more", cards)
	}
	if s := listed(t, n)["t3code-thr-1"]; s.Status != proto.StatusBlocked {
		t.Fatalf("thr-1 = %+v, want Needs you", s)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.responds, []string{`thr-3 req-1 {"q1":"new"}`}) || len(f.fullCalls) != 0 || len(f.clients) != 1 {
		t.Fatalf("responds = %q, full-access calls = %q, sign-ins = %d: want one sign-in tried, thr-3 answered",
			f.responds, f.fullCalls, len(f.clients))
	}
}

// A question answered in T3 Code takes its card back from the phone; one handed back to the computer is left to T3
// Code and not asked again.
func TestT3CodeQuestionCardWithdrawnOrHandedBack(t *testing.T) {
	f := newFakeT3Code(t)
	f.threads = t3codeQuestionThreads()[1:]
	f.questions["thr-3"] = []string{"req-1"}
	f.asked["req-1"] = t3codeFakeQuestions()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	n, hub := startT3CodeQuestions(t, f, func(ix proto.Interaction) proto.Resolution {
		if ix.ID == t3codeAskID("thr-3", "req-1") {
			<-release // the card stays up
		}
		return proto.Resolution{Dismiss: true}
	})
	waitFor(t, "the card", func() bool { return len(hub.askedCards()) == 1 })

	f.mu.Lock()
	f.questions["thr-3"] = []string{"req-2"} // req-1 answered in T3 Code; the run asks again
	f.asked["req-2"] = t3codeFakeQuestions()
	f.mu.Unlock()
	id := t3codeAskID("thr-3", "req-1")
	waitFor(t, "the answered card taken back", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return slices.Contains(hub.cancels, id)
	})
	waitFor(t, "the next question's card", func() bool { return len(hub.askedCards()) == 2 })
	f.mu.Lock()
	seen := f.listCalls
	f.mu.Unlock()
	waitFor(t, "a few more refreshes", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.listCalls >= seen+5
	})
	if cards := hub.askedCards(); len(cards) != 2 || cards[1].ID != t3codeAskID("thr-3", "req-2") {
		t.Fatalf("a card handed back was asked again: %+v", cards)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.responds) != 0 {
		t.Fatalf("answered in T3 Code for a card nobody answered: %q", f.responds)
	}
	if s := listed(t, n)["t3code-thr-3"]; s.Status != proto.StatusBlocked {
		t.Fatalf("thr-3 = %+v, want Needs you while req-2 waits", s)
	}
}

// Busy T3 Code threads steer mid-turn when session.send carries steer: true (via MCP t3_thread_send with mode "steer"):
// a thread above approval-required signs in a temporary full-access session and revokes it after, an approval-required
// thread uses the bridge's own session, and a thread whose mode rose since the last list retries at full access.
// Sends without steer, and sends to idle threads, keep using `t3 thread send`.
func TestT3CodeSteerBusyThreadsAndModeCeiling(t *testing.T) {
	f := newFakeT3Code(t)
	f.threads = []map[string]any{
		{"threadId": "thr-agy", "projectId": "proj-1", "title": "Busy agy", "status": "running",
			"providerInstanceId": "antigravity", "model": "gemini-pro", "runtimeMode": "full-access",
			"interactionMode": "default", "itemCount": 3, "updatedAt": "2026-11-20T10:00:00.000Z"},
		{"threadId": "thr-appr", "projectId": "proj-1", "title": "Busy approval-required", "status": "running",
			"providerInstanceId": "codex", "model": "gpt-5", "runtimeMode": "approval-required",
			"interactionMode": "default", "itemCount": 2, "updatedAt": "2026-11-20T09:50:00.000Z"},
		{"threadId": "thr-idle", "projectId": "proj-1", "title": "Done thread", "status": "completed",
			"providerInstanceId": "antigravity", "model": "gemini-pro", "runtimeMode": "full-access",
			"interactionMode": "default", "itemCount": 4, "updatedAt": "2026-11-20T09:00:00.000Z"},
	}
	useFakeT3Code(t, f)
	n, _ := runtimeNode(t)
	if _, err := nodeCall(t, n, "engine.use", map[string]any{"engine": proto.EngineT3Code}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.runtimeHost.setT3CodeBridge(false) })
	waitFor(t, "all three threads listed", func() bool {
		m := listed(t, n)
		return m["t3code-thr-agy"].Agent == agyAgent && m["t3code-thr-appr"].SessionID != "" && m["t3code-thr-idle"].Status == proto.StatusDone
	})

	send := func(sid, text, id string, steer bool) map[string]any {
		t.Helper()
		params := map[string]any{"session_id": sid, "text": text, "client_msg_id": id}
		if steer {
			params["steer"] = true
		}
		raw, err := nodeCall(t, n, "session.send", params)
		if err != nil {
			t.Fatalf("session.send(%s, steer=%v): %v", sid, steer, err)
		}
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return out
	}

	// 1. Busy full-access Antigravity thread + steer: signs in full-access, steers via MCP, no queued, revokes session.
	if out := send("t3code-thr-agy", "change direction", "steer-1", true); out["ok"] != true || out["queued"] != nil {
		t.Fatalf("busy full-access steer = %v, want {ok:true} without queued", out)
	}
	f.mu.Lock()
	if !slices.Equal(f.mcpSends, []string{"full thr-agy steer change direction"}) || len(f.sends) != 0 {
		t.Errorf("after full-access steer: mcpSends=%q cli sends=%q", f.mcpSends, f.sends)
	}
	if len(f.pairings) != 1 || !strings.HasPrefix(f.pairings[0], "Persona steer ") || !slices.Contains(f.revoked, "sess-full-1") || len(f.full) != 0 {
		t.Errorf("after full-access steer: pairings=%q revoked=%q live=%d", f.pairings, f.revoked, len(f.full))
	}
	f.mu.Unlock()

	// 2. Busy approval-required thread + steer: uses bridge's own session without signing in full-access.
	if out := send("t3code-thr-appr", "check edge case", "steer-2", true); out["ok"] != true || out["queued"] != nil {
		t.Fatalf("busy approval-required steer = %v, want {ok:true} without queued", out)
	}
	f.mu.Lock()
	if len(f.mcpSends) != 2 || f.mcpSends[1] != "mcp thr-appr steer check edge case" || len(f.pairings) != 1 || len(f.sends) != 0 {
		t.Errorf("after approval-required steer: mcpSends=%q pairings=%q cli sends=%q", f.mcpSends, f.pairings, f.sends)
	}
	f.mu.Unlock()

	// 3. Mode upgraded in T3 Code since last list: bridge tries own session, gets runtime_mode_escalation_denied,
	// signs in temporary full-access session, succeeds, and revokes it.
	upgradedOnce := false
	f.mu.Lock()
	f.threadSendHandler = func(w http.ResponseWriter, id json.RawMessage, args map[string]any, fullAccess bool) bool {
		if args["threadId"] == "thr-appr" && !fullAccess {
			upgradedOnce = true
			writeT3Failure(w, id, "runtime_mode_escalation_denied", "Thread thr-appr now runs in full-access.")
			return true
		}
		return false
	}
	f.mu.Unlock()
	if out := send("t3code-thr-appr", "escalated steer", "steer-3", true); out["ok"] != true || out["queued"] != nil {
		t.Fatalf("upgraded-mode steer = %v, want {ok:true} without queued", out)
	}
	f.mu.Lock()
	f.threadSendHandler = nil
	if !upgradedOnce || len(f.mcpSends) != 3 || f.mcpSends[2] != "full thr-appr steer escalated steer" ||
		len(f.pairings) != 2 || !slices.Contains(f.revoked, "sess-full-2") || len(f.full) != 0 {
		t.Errorf("after upgraded-mode steer: upgradedOnce=%v mcpSends=%q pairings=%q revoked=%q live=%d",
			upgradedOnce, f.mcpSends, f.pairings, f.revoked, len(f.full))
	}
	f.mu.Unlock()

	// 4. Busy thread WITHOUT steer: unchanged CLI queue path, returns queued: true, no MCP send or sign-in.
	if out := send("t3code-thr-agy", "normal follow-up", "plain-1", false); out["ok"] != true || out["queued"] != true {
		t.Fatalf("busy non-steer send = %v, want {ok:true, queued:true}", out)
	}
	f.mu.Lock()
	if !slices.Equal(f.sends, []string{"thr-agy normal follow-up"}) || len(f.mcpSends) != 3 || len(f.pairings) != 2 {
		t.Errorf("after non-steer send: cli sends=%q mcpSends=%q pairings=%q", f.sends, f.mcpSends, f.pairings)
	}
	f.mu.Unlock()

	// 5. Idle thread WITH steer: skips MCP steer and full-access sign-in, uses CLI to start a new turn.
	if out := send("t3code-thr-idle", "start fresh turn", "idle-steer-1", true); out["ok"] != true || out["queued"] != nil {
		t.Fatalf("idle steer send = %v, want {ok:true} without queued", out)
	}
	f.mu.Lock()
	if len(f.sends) != 2 || f.sends[1] != "thr-idle start fresh turn" || len(f.mcpSends) != 3 || len(f.pairings) != 2 {
		t.Errorf("after idle steer send: cli sends=%q mcpSends=%q pairings=%q", f.sends, f.mcpSends, f.pairings)
	}
	f.mu.Unlock()

	// 6. T3 Code accepts t3_thread_send(mode: "steer") but itself queues it (e.g. slash command or non-steering
	// provider): returns queued: true and MUST NOT fall back to CLI.
	f.mu.Lock()
	f.threadSendHandler = func(w http.ResponseWriter, id json.RawMessage, args map[string]any, fullAccess bool) bool {
		writeT3Tool(w, id, map[string]any{"threadId": args["threadId"], "messageId": "msg-q", "runId": "run-q",
			"status": "queued", "delivery": "queued"})
		return true
	}
	f.mu.Unlock()
	if out := send("t3code-thr-agy", "/compact", "steer-queued-1", true); out["ok"] != true || out["queued"] != true {
		t.Fatalf("server-queued steer = %v, want {ok:true, queued:true}", out)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sends) != 2 || len(f.full) != 0 {
		t.Errorf("server-queued steer fell back to CLI or leaked session: cli sends=%q live=%d", f.sends, len(f.full))
	}
}

// Pre-dispatch refusals on t3_thread_send(mode: "steer") (older T3 Code rejecting mode, turn ended with no steerable
// run, or failed full-access sign-in) fall back cleanly to `t3 thread send` and report queued truthfully. Ambiguous
// failures (orchestration_error, HTTP 500, missing receipt) never fall back and report delivered: "unknown" so a
// message is never delivered twice; definite non-fallback refusals (thread_not_found, archived) fail cleanly without
// falling back or marking unknown.
func TestT3CodeSteerFallbacksAndDuplicateSafety(t *testing.T) {
	setup := func(t *testing.T) (*fakeT3Code, *Node) {
		t.Helper()
		f := newFakeT3Code(t)
		f.threads = []map[string]any{
			{"threadId": "thr-1", "projectId": "proj-1", "title": "Busy full-access", "status": "running",
				"providerInstanceId": "antigravity", "model": "gemini-pro", "runtimeMode": "full-access",
				"interactionMode": "default", "itemCount": 2, "updatedAt": "2026-11-20T10:00:00.000Z"},
		}
		useFakeT3Code(t, f)
		n, _ := runtimeNode(t)
		if _, err := nodeCall(t, n, "engine.use", map[string]any{"engine": proto.EngineT3Code}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { n.runtimeHost.setT3CodeBridge(false) })
		waitFor(t, "thr-1 listed", func() bool { return listed(t, n)["t3code-thr-1"].Status == proto.StatusWorking })
		return f, n
	}

	fallbackCases := []struct {
		name       string
		noPairing  bool
		makeIdle   bool
		wantQueued bool
		handler    func(w http.ResponseWriter, id json.RawMessage, args map[string]any, fullAccess bool) bool
	}{
		{
			name:       "older server JSON-RPC -32602 invalid params",
			wantQueued: true,
			handler: func(w http.ResponseWriter, id json.RawMessage, _ map[string]any, _ bool) bool {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": id,
					"error": map[string]any{"code": -32602, "message": `Invalid params: unknown argument "mode"`},
				})
				return true
			},
		},
		{
			name:       "older server plain-text Unknown argument mode",
			wantQueued: true,
			handler: func(w http.ResponseWriter, id json.RawMessage, _ map[string]any, _ bool) bool {
				writeT3Result(w, id, map[string]any{
					"isError": true,
					"content": []map[string]any{{"type": "text", "text": `Unknown argument "mode". Accepted arguments: threadId, message.`}},
				})
				return true
			},
		},
		{
			name:       "older server invalid_request",
			wantQueued: true,
			handler: func(w http.ResponseWriter, id json.RawMessage, _ map[string]any, _ bool) bool {
				writeT3Failure(w, id, "invalid_request", "Unsupported mode steer.")
				return true
			},
		},
		{
			name:       "turn not yet steerable falls back and reports queued",
			wantQueued: true,
			handler: func(w http.ResponseWriter, id json.RawMessage, args map[string]any, _ bool) bool {
				writeT3Failure(w, id, "thread_not_sendable",
					fmt.Sprintf("Thread %s has no running turn that can be steered. Send with mode: \"auto\" or \"queue\" to start a new turn there.", args["threadId"]))
				return true
			},
		},
		{
			name:       "turn just ended falls back and starts without queued",
			makeIdle:   true,
			wantQueued: false,
			handler: func(w http.ResponseWriter, id json.RawMessage, args map[string]any, _ bool) bool {
				writeT3Failure(w, id, "thread_not_sendable",
					fmt.Sprintf("Thread %s has no running turn that can be steered. Send with mode: \"auto\" or \"queue\" to start a new turn there.", args["threadId"]))
				return true
			},
		},
		{
			name:       "full-access sign-in unavailable falls back to CLI queue",
			noPairing:  true,
			wantQueued: true,
		},
	}

	for i, tc := range fallbackCases {
		t.Run(tc.name, func(t *testing.T) {
			f, n := setup(t)
			f.mu.Lock()
			f.noPairing = tc.noPairing
			if tc.handler != nil {
				h := tc.handler
				makeIdle := tc.makeIdle
				f.threadSendHandler = func(w http.ResponseWriter, id json.RawMessage, args map[string]any, fullAccess bool) bool {
					if makeIdle {
						f.mu.Lock()
						f.threads[0]["status"] = "completed"
						f.mu.Unlock()
					}
					return h(w, id, args, fullAccess)
				}
			}
			f.mu.Unlock()

			raw, err := nodeCall(t, n, "session.send", map[string]any{
				"session_id": "t3code-thr-1", "text": "fallback msg", "steer": true,
				"client_msg_id": fmt.Sprintf("fb-%d", i),
			})
			if err != nil {
				t.Fatalf("session.send: %v", err)
			}
			var out map[string]any
			_ = json.Unmarshal(raw, &out)
			gotQueued := out["queued"] == true
			if out["ok"] != true || gotQueued != tc.wantQueued {
				t.Fatalf("reply = %v, want ok=true queued=%v", out, tc.wantQueued)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if !slices.Equal(f.sends, []string{"thr-1 fallback msg"}) {
				t.Errorf("cli sends = %q, want one fallback send", f.sends)
			}
			if len(f.full) != 0 {
				t.Errorf("full-access sessions left = %d, want 0", len(f.full))
			}
		})
	}

	uncertainCases := []struct {
		name    string
		handler func(w http.ResponseWriter, id json.RawMessage, args map[string]any, fullAccess bool) bool
	}{
		{
			name: "orchestration_error is uncertain and never falls back",
			handler: func(w http.ResponseWriter, id json.RawMessage, _ map[string]any, _ bool) bool {
				writeT3Failure(w, id, "orchestration_error", "Unable to send to thread thr-1: durable projection timed out")
				return true
			},
		},
		{
			name: "HTTP 500 is uncertain and never falls back",
			handler: func(w http.ResponseWriter, _ json.RawMessage, _ map[string]any, _ bool) bool {
				w.WriteHeader(http.StatusInternalServerError)
				return true
			},
		},
		{
			name: "empty delivery receipt is uncertain and never falls back",
			handler: func(w http.ResponseWriter, id json.RawMessage, _ map[string]any, _ bool) bool {
				writeT3Tool(w, id, map[string]any{"threadId": "thr-1"})
				return true
			},
		},
	}

	for i, tc := range uncertainCases {
		t.Run(tc.name, func(t *testing.T) {
			f, n := setup(t)
			f.mu.Lock()
			f.threadSendHandler = tc.handler
			f.mu.Unlock()

			_, err := nodeCall(t, n, "session.send", map[string]any{
				"session_id": "t3code-thr-1", "text": "do not duplicate", "steer": true,
				"client_msg_id": fmt.Sprintf("unc-%d", i),
			})
			if err == nil || !maybeDelivered(err) {
				t.Fatalf("err = %v, want delivered: unknown (maybeDelivered)", err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.sends) != 0 {
				t.Errorf("uncertain steer fell back to CLI and risked duplicate delivery: sends=%q", f.sends)
			}
			if len(f.full) != 0 {
				t.Errorf("full-access sessions left = %d, want 0", len(f.full))
			}
		})
	}

	definiteCases := []struct{ name, code, message string }{
		{name: "archived thread does not fall back or mark unknown", code: "thread_not_sendable", message: "Thread thr-1 is archived and cannot receive messages."},
		{name: "missing thread does not fall back or mark unknown", code: "thread_not_found", message: "The thread was not found."},
	}
	for i, tc := range definiteCases {
		t.Run(tc.name, func(t *testing.T) {
			f, n := setup(t)
			f.mu.Lock()
			code, msg := tc.code, tc.message
			f.threadSendHandler = func(w http.ResponseWriter, id json.RawMessage, _ map[string]any, _ bool) bool {
				writeT3Failure(w, id, code, msg)
				return true
			}
			f.mu.Unlock()

			_, err := nodeCall(t, n, "session.send", map[string]any{
				"session_id": "t3code-thr-1", "text": "refused msg", "steer": true,
				"client_msg_id": fmt.Sprintf("def-%d", i),
			})
			var re *rpc.Error // a definite refusal says nothing was delivered, in T3 Code's code and words (#35240)
			if !errors.As(err, &re) || re.Code != code || deliveredOf(re) != "none" || !strings.Contains(re.Message, msg) {
				t.Fatalf("err = %v, want a definite refusal: code %q, delivered none, message containing %q", err, code, msg)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.sends) != 0 || len(f.full) != 0 {
				t.Errorf("definite refusal: cli sends=%q live=%d", f.sends, len(f.full))
			}
		})
	}
}

// A steer message with pictures stays on T3 Code's attachment path (t3_thread_send_attachments, which takes no mode
// and hardcodes mode "auto" server-side), reporting queued from its returned status.
func TestT3CodeSteerWithPicturesUsesAttachmentPath(t *testing.T) {
	f := newFakeT3Code(t)
	useFakeT3Code(t, f)
	n, _ := runtimeNode(t)
	if _, err := nodeCall(t, n, "engine.use", map[string]any{"engine": proto.EngineT3Code}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.runtimeHost.setT3CodeBridge(false) })
	waitFor(t, "thr-1 listed", func() bool { return listed(t, n)["t3code-thr-1"].Status == proto.StatusWorking })

	png := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nred"))
	sendPic := func(id, status string) map[string]any {
		t.Helper()
		f.mu.Lock()
		f.pictureStatus = status
		f.mu.Unlock()
		raw, err := nodeCall(t, n, "session.send", map[string]any{
			"session_id": "t3code-thr-1", "text": "look at this", "steer": true, "client_msg_id": id,
			"images": []any{map[string]any{"mime": "image/png", "data": png}},
		})
		if err != nil {
			t.Fatalf("picture steer (%s): %v", status, err)
		}
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return out
	}

	if out := sendPic("pic-steer-1", "running"); out["ok"] != true || out["queued"] != nil {
		t.Fatalf("steered picture reply = %v, want {ok:true} without queued", out)
	}
	if out := sendPic("pic-steer-2", "queued"); out["ok"] != true || out["queued"] != true {
		t.Fatalf("queued picture reply = %v, want {ok:true, queued:true}", out)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.pictured) != 2 || len(f.mcpSends) != 0 || len(f.sends) != 0 || len(f.full) != 0 {
		t.Errorf("pictured=%q mcpSends=%q cli sends=%q live=%d", f.pictured, f.mcpSends, f.sends, len(f.full))
	}
}

// A Codex runtime's capabilities decide whether it receives a native steer
// or an interrupt followed by an ordinary message.
func TestRuntimeSteerCapForwarding(t *testing.T) {
	n, _ := runtimeNode(t)
	for _, id := range []string{"withsteer", "nosteer"} {
		native := id == "withsteer"
		caps := map[string]any{"send": true, "interrupt": true, "steer": native}
		rt := dialRuntime(t, n, map[string]any{"runtime": id, "agent": "codex", "caps": caps})
		rt.mu.Lock()
		rt.answer = func(method string, _ json.RawMessage) (any, error) {
			return map[string]bool{"ok": true, "settled": method == "session.interrupt"}, nil
		}
		rt.mu.Unlock()
		if err := rt.peer.Notify("runtime.sessions", map[string]any{
			"sessions": []map[string]any{{"session_id": id + "-s1", "title": id, "status": proto.StatusWorking}},
		}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, id+" listed", func() bool { return listed(t, n)[id+"-s1"].SessionID != "" })
		if _, err := nodeCall(t, n, "session.send", map[string]any{
			"session_id": id + "-s1", "text": "hello", "steer": true, "client_msg_id": "m-" + id,
		}); err != nil {
			t.Fatalf("session.send %s: %v", id, err)
		}
		sent, stops := rt.got("session.send"), rt.got("session.interrupt")
		if len(sent) != 1 || runtimeAnswerFlag(sent[0], "steer") != native || len(stops) > 1 || (len(stops) == 0) != native {
			t.Fatalf("%s got sends %s, interrupts %s", id, sent, stops)
		}
	}
}
