package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

// The parts of the hub the dispatcher drives: its computers and their agent sessions over the hub's REST API (with
// the token of the scopes the extension was granted), and the extension's own program on a computer over
// nodes.call.

type hubMachine struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Online bool   `json:"online"`
	// OS is darwin, linux or windows ("" not known yet); Trust is "pending" until the owner confirms the computer.
	OS    string `json:"os,omitempty"`
	Trust string `json:"trust,omitempty"`
}

// hubSession is what the dispatcher reads of a session in the hub's list.
type hubSession struct {
	SessionID           string `json:"session_id"`
	Model               string `json:"model,omitempty"`
	Launcher            string `json:"launcher,omitempty"`
	Cwd                 string `json:"cwd,omitempty"`
	State               string `json:"state"` // needs_you | working | unread | idle | offline | unknown
	Status              string `json:"status,omitempty"`
	Starting            bool   `json:"starting"`
	StartError          string `json:"start_error"`
	TurnError           string `json:"turn_error"`
	TurnErrorKind       string `json:"turn_error_kind"`
	PendingInteractions int    `json:"pending_interactions"`
	BackgroundWorking   bool   `json:"background_working"`
	UpdatedAt           string `json:"updated_at"`
}

// hubInteraction is a card a session waits for the user with: an approval, a question.
type hubInteraction struct {
	ID        string `json:"id"`
	MachineID string `json:"machine_id"`
	SessionID string `json:"session_id"`
	Kind      string `json:"kind"` // permission | question | …
	ToolName  string `json:"tool_name"`
	Summary   string `json:"summary"`
	Questions []struct {
		Question string `json:"question"`
	} `json:"questions"`
}

type sessionRequest struct {
	MachineID      string `json:"machine_id"`
	Cwd            string `json:"cwd"`
	AgentType      string `json:"agent_type"`
	Launcher       string `json:"launcher,omitempty"`
	Prompt         string `json:"prompt"`
	PermissionMode string `json:"permission_mode"`
	Model          string `json:"model,omitempty"`
	TabName        string `json:"tab_name,omitempty"`
	Async          bool   `json:"async"`
}

type interactionResolution struct {
	Approve  *bool  `json:"approve,omitempty"`
	Feedback string `json:"feedback,omitempty"`
}

type hubTurn struct {
	Reply            string
	TrailingCloseout string
	HookError        string
}

type hubAPI interface {
	Machines(ctx context.Context) ([]hubMachine, error)
	CreateSession(ctx context.Context, req sessionRequest) (string, error)
	// Session returns nil when the hub no longer lists the session.
	Session(ctx context.Context, machineID, sessionID string) (*hubSession, error)
	LastTurn(ctx context.Context, machineID, sessionID string, readReply bool) (hubTurn, error)
	SendMessage(ctx context.Context, machineID, sessionID, text string) error
	Interrupt(ctx context.Context, machineID, sessionID string) error
	AttachTodo(ctx context.Context, todoID, machineID, sessionID string) error
	DetachTodo(ctx context.Context, todoID, machineID, sessionID string) error
	// Interactions lists the cards sessions wait for the user with.
	Interactions(ctx context.Context) ([]hubInteraction, error)
	ResolveInteraction(ctx context.Context, id string, res interactionResolution) error
}

// nodeCaller calls the extension's program on a computer.
type nodeCaller interface {
	Call(ctx context.Context, machine, method string, params, out any) error
}

type hubClient struct {
	mu              sync.Mutex
	url             string
	token           string
	client          *http.Client
	syncStartClient *http.Client
}

type hubAPIError struct {
	Method  string
	Path    string
	Status  int
	Code    string
	Message string
}

func (e *hubAPIError) Error() string {
	return fmt.Sprintf("%s %s: HTTP %d (%s) %s", e.Method, e.Path, e.Status, e.Code, e.Message)
}

func sessionStartTimeout(agentType string) time.Duration {
	if agentType != "" && agentType != AgentClaude {
		// The hub waits up to 100 seconds for synchronous engines such as Codex.
		return 110 * time.Second
	}
	return 30 * time.Second
}

func newHubClient(hubURL, token string) *hubClient {
	return &hubClient{url: strings.TrimRight(hubURL, "/"), token: token,
		client: &http.Client{Timeout: 20 * time.Second}, syncStartClient: &http.Client{Timeout: sessionStartTimeout(AgentCodex)}}
}

func (c *hubClient) sessionClientFor(agentType string) *http.Client {
	if agentType != "" && agentType != AgentClaude {
		return c.syncStartClient
	}
	return c.client
}

func (c *hubClient) do(ctx context.Context, method, path string, body, out any) error {
	return c.doWithClient(ctx, c.client, method, path, body, out)
}

func (c *hubClient) doWithClient(ctx context.Context, client *http.Client, method, path string, body, out any) error {
	c.mu.Lock()
	base, token := c.url, c.token
	c.mu.Unlock()
	if base == "" || token == "" {
		return fmt.Errorf("the hub gave no API address or token (permissions.hub not granted)")
	}
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		if e.Code == "" {
			e.Code = fmt.Sprintf("http_%d", resp.StatusCode)
		}
		return &hubAPIError{
			Method:  method,
			Path:    strings.SplitN(path, "?", 2)[0],
			Status:  resp.StatusCode,
			Code:    e.Code,
			Message: firstLinePreview(e.Error, 200),
		}
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func (c *hubClient) Machines(ctx context.Context) ([]hubMachine, error) {
	var out struct {
		Machines []hubMachine `json:"machines"`
	}
	err := c.do(ctx, http.MethodGet, "/api/v1/machines", nil, &out)
	return out.Machines, err
}

func (c *hubClient) CreateSession(ctx context.Context, req sessionRequest) (string, error) {
	var out struct {
		Session hubSession `json:"session"`
	}
	if err := c.doWithClient(ctx, c.sessionClientFor(req.AgentType), http.MethodPost, "/api/v1/sessions", req, &out); err != nil {
		return "", err
	}
	if out.Session.SessionID == "" {
		return "", fmt.Errorf("the hub started a session without an id")
	}
	return out.Session.SessionID, nil
}

func (c *hubClient) Session(ctx context.Context, machineID, sessionID string) (*hubSession, error) {
	var out struct {
		Sessions []hubSession `json:"sessions"`
	}
	q := url.Values{"machine_id": {machineID}, "session_id": {sessionID}}
	if err := c.do(ctx, http.MethodGet, "/api/v1/sessions?"+q.Encode(), nil, &out); err != nil {
		return nil, err
	}
	for i := range out.Sessions {
		if out.Sessions[i].SessionID == sessionID {
			return &out.Sessions[i], nil
		}
	}
	return nil, nil
}

func sessionPath(machineID, sessionID string) string {
	return "/api/v1/sessions/" + url.PathEscape(machineID) + "/" + url.PathEscape(sessionID)
}

type hubTurnItem struct {
	ID        string          `json:"id"`
	Role      string          `json:"role"`
	Kind      string          `json:"kind"`
	Text      string          `json:"text"`
	FullSize  int             `json:"full_size"`
	IsError   bool            `json:"is_error"`
	ToolName  string          `json:"tool_name"`
	Name      string          `json:"name"`
	ToolUseID string          `json:"tool_use_id"`
	Hook      json.RawMessage `json:"hook"`
	HookEvent string          `json:"hook_event"`
	ErrorKind string          `json:"error_kind"`
	Outcome   struct {
		Status    string          `json:"status"`
		Tail      string          `json:"tail"`
		Error     string          `json:"error"`
		ExitCode  *int            `json:"exit_code"`
		Hook      json.RawMessage `json:"hook"`
		HookEvent string          `json:"hook_event"`
		Stage     string          `json:"stage"`
		ErrorKind string          `json:"error_kind"`
	} `json:"outcome"`
}

func (it hubTurnItem) resultToolName(earlier []hubTurnItem) string {
	if name := cmpOr(it.ToolName, it.Name); name != "" || it.ToolUseID == "" {
		return name
	}
	for index := len(earlier) - 1; index >= 0; index-- {
		use := earlier[index]
		if use.Kind == "tool_use" && (use.ID == it.ToolUseID || use.ToolUseID == it.ToolUseID) {
			return cmpOr(use.ToolName, use.Name)
		}
	}
	return ""
}

func isAgyPreToolUseTool(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "run_command", "read_file", "view_file", "find_by_name", "grep_search", "list_dir", "invoke_subagent",
		"write_file", "write_to_file", "edit_file", "replace_file_content":
		return true
	default:
		return false
	}
}

func (it hubTurnItem) hasPreToolUseHookFailure() bool {
	if event := cmpOr(it.HookEvent, it.Outcome.HookEvent); event != "" {
		return strings.EqualFold(event, "PreToolUse")
	}
	return strings.EqualFold(it.Outcome.Stage, "PreToolUse") ||
		strings.EqualFold(it.ErrorKind, "hook_failure") || strings.EqualFold(it.Outcome.ErrorKind, "hook_failure") ||
		isPreToolUseHook(it.Hook) || isPreToolUseHook(it.Outcome.Hook)
}

func isPreToolUseHook(hook json.RawMessage) bool {
	if string(hook) == "true" {
		return true
	}
	var name string
	if len(hook) == 0 || json.Unmarshal(hook, &name) != nil {
		return false
	}
	name = strings.ToLower(strings.TrimSpace(name))
	return name == "pretooluse" || name == "agent-bypass-allow" || name == "claude-bypass-allow" || strings.Contains(name, "_pretooluse_")
}

// LastTurn 检查最近的工具结果。会话完成时同时读取完整回复及单独的收尾声明。
func (c *hubClient) LastTurn(ctx context.Context, machineID, sessionID string, readReply bool) (hubTurn, error) {
	path := sessionPath(machineID, sessionID)
	var out struct {
		Items []hubTurnItem `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, path+"/items?turns=1&lazy_images=1", nil, &out); err != nil {
		return hubTurn{}, err
	}
	resolveText := func(id, text string, fullSize int) (string, string) {
		if fullSize <= 0 || id == "" {
			return text, ""
		}
		var full struct {
			hubTurnItem
			Item hubTurnItem `json:"item"`
		}
		if err := c.do(ctx, http.MethodGet, path+"/items/"+url.PathEscape(id)+"/full", nil, &full); err != nil {
			return text, ""
		}
		return cmpOr(full.Text, cmpOr(full.Item.Text, text)),
			full.Outcome.Tail + "\n" + full.Outcome.Error + "\n" + full.Item.Outcome.Tail + "\n" + full.Item.Outcome.Error
	}

	var turn hubTurn
	for index := len(out.Items) - 1; index >= 0; index-- {
		it := out.Items[index]
		if it.Kind != "tool_result" {
			continue
		}
		if !it.IsError && it.Outcome.Status != "failed" {
			break
		}
		if code := it.Outcome.ExitCode; code != nil && *code != 137 && *code != -9 {
			break
		}
		if tool := it.resultToolName(out.Items[:index]); tool != "" && !isAgyPreToolUseTool(tool) {
			break
		}
		hookMetadata := it.hasPreToolUseHookFailure()
		turn.HookError = hostHookFailureLine(it.Text+"\n"+it.Outcome.Tail+"\n"+it.Outcome.Error, hookMetadata)
		if turn.HookError == "" && it.FullSize > 0 && it.ID != "" {
			text, diagnostics := resolveText(it.ID, it.Text, it.FullSize)
			turn.HookError = hostHookFailureLine(text+"\n"+diagnostics, hookMetadata)
		}
		break
	}
	if !readReply {
		return turn, nil
	}
	for i := len(out.Items) - 1; i >= 0; i-- {
		it := out.Items[i]
		if it.Role != "assistant" || it.Kind != "text" {
			continue
		}
		txt, _ := resolveText(it.ID, it.Text, it.FullSize)
		trimmed := strings.TrimSpace(txt)
		if strings.HasPrefix(trimmed, "<closeout") && strings.HasSuffix(trimmed, "</closeout>") {
			if turn.TrailingCloseout == "" {
				turn.TrailingCloseout = txt
			}
			continue
		}
		turn.Reply = txt
		return turn, nil
	}
	turn.Reply, turn.TrailingCloseout = turn.TrailingCloseout, ""
	return turn, nil
}

func (c *hubClient) SendMessage(ctx context.Context, machineID, sessionID, text string) error {
	return c.do(ctx, http.MethodPost, sessionPath(machineID, sessionID)+"/messages", map[string]string{"text": text}, nil)
}

func (c *hubClient) Interrupt(ctx context.Context, machineID, sessionID string) error {
	return c.do(ctx, http.MethodPost, sessionPath(machineID, sessionID)+"/interrupt", nil, nil)
}

func todoAgentPath(todoID, machineID, sessionID string) string {
	return "/api/v1/todos/" + url.PathEscape(todoID) + "/agents/" + url.PathEscape(machineID) + "/" + url.PathEscape(sessionID)
}

func (c *hubClient) AttachTodo(ctx context.Context, todoID, machineID, sessionID string) error {
	return c.do(ctx, http.MethodPut, todoAgentPath(todoID, machineID, sessionID), nil, nil)
}

func (c *hubClient) DetachTodo(ctx context.Context, todoID, machineID, sessionID string) error {
	err := c.do(ctx, http.MethodDelete, todoAgentPath(todoID, machineID, sessionID), nil, nil)
	var apiErr *hubAPIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return nil
	}
	return err
}

func (c *hubClient) Interactions(ctx context.Context) ([]hubInteraction, error) {
	var out struct {
		Interactions []hubInteraction `json:"interactions"`
	}
	err := c.do(ctx, http.MethodGet, "/api/v1/interactions", nil, &out)
	return out.Interactions, err
}

func (c *hubClient) ResolveInteraction(ctx context.Context, id string, res interactionResolution) error {
	return c.do(ctx, http.MethodPost, "/api/v1/interactions/"+url.PathEscape(id)+"/resolve", res, nil)
}

// rpcNodes calls the node program through the hub's nodes.call.
type rpcNodes struct{ hub *ext.Hub }

func (n rpcNodes) Call(ctx context.Context, machine, method string, params, out any) error {
	return n.hub.Call(ctx, "nodes.call", map[string]any{"machine": machine, "method": method, "params": params}, out)
}
