// Package hub wraps Persona Hub's scoped HTTP APIs so each Feishu bot runs
// isolated non-main conversations with its own dedicated system prompt, waits
// for turn completion, and optionally sends owner notifications.
package hub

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
	"time"
)

// Client calls Persona Hub's scoped routes using the extension's Bearer token.
type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

// New constructs a Hub HTTP client.
func New(baseURL, token string) *Client {
	return &Client{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:   strings.TrimSpace(token),
		http: &http.Client{
			Timeout: 30 * time.Second,
			// Hub API routes never legitimately redirect. Following a 3xx could
			// forward the Bearer token to another listener on the same host, so
			// return the redirect response so doJSON reports a non-2xx error.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// WithHTTP replaces the HTTP client (tests).
func (c *Client) WithHTTP(h *http.Client) *Client {
	if h != nil {
		c.http = h
	}
	return c
}

// Ready reports whether hub credentials were supplied in initialize.
func (c *Client) Ready() bool {
	return c != nil && c.baseURL != "" && c.token != ""
}

// PermissionModeReadOnly selects Persona Hub's read-only ("plan") mode for new conversations.
const PermissionModeReadOnly = "plan"

// StartRequest opens a brand-new non-main Persona assistant conversation.
type StartRequest struct {
	Prompt         string `json:"prompt"`
	Space          string `json:"space,omitempty"`
	Launcher       string `json:"launcher,omitempty"`
	MachineID      string `json:"machine_id,omitempty"`
	Model          string `json:"model,omitempty"`
	Effort         string `json:"effort,omitempty"`
	PermissionMode string `json:"permission_mode,omitempty"`
}

// SessionRef identifies a running Persona assistant conversation.
type SessionRef struct {
	MachineID string
	SessionID string
}

// StartConversation creates an isolated conversation (always main=false) via POST /api/v1/assistant/conversations.
func (c *Client) StartConversation(ctx context.Context, req StartRequest) (SessionRef, error) {
	if !c.Ready() {
		return SessionRef{}, errors.New("hub client not configured (missing assistant.ask token)")
	}
	payload := map[string]any{
		"prompt": req.Prompt,
		"main":   false,
	}
	if strings.TrimSpace(req.Space) != "" {
		payload["space"] = strings.TrimSpace(req.Space)
	}
	if strings.TrimSpace(req.Launcher) != "" {
		payload["launcher"] = strings.TrimSpace(req.Launcher)
	}
	if strings.TrimSpace(req.MachineID) != "" {
		payload["machine_id"] = strings.TrimSpace(req.MachineID)
	}
	if strings.TrimSpace(req.Model) != "" {
		payload["model"] = strings.TrimSpace(req.Model)
	}
	if strings.TrimSpace(req.Effort) != "" {
		payload["effort"] = strings.TrimSpace(req.Effort)
	}
	if strings.TrimSpace(req.PermissionMode) != "" {
		payload["permission_mode"] = strings.TrimSpace(req.PermissionMode)
	}

	var out struct {
		MachineID string          `json:"machine_id"`
		SessionID string          `json:"session_id"`
		Session   json.RawMessage `json:"session"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/assistant/conversations", payload, &out); err != nil {
		return SessionRef{}, err
	}
	ref := SessionRef{MachineID: out.MachineID, SessionID: out.SessionID}
	if len(out.Session) > 0 {
		var s struct {
			ID        string `json:"id"`
			SessionID string `json:"session_id"`
			MachineID string `json:"machine_id"`
		}
		if json.Unmarshal(out.Session, &s) == nil {
			if ref.SessionID == "" {
				if s.ID != "" {
					ref.SessionID = s.ID
				} else {
					ref.SessionID = s.SessionID
				}
			}
			if ref.MachineID == "" {
				ref.MachineID = s.MachineID
			}
		} else {
			var sid string
			if json.Unmarshal(out.Session, &sid) == nil && ref.SessionID == "" {
				ref.SessionID = sid
			}
		}
	}
	if ref.SessionID == "" {
		return SessionRef{}, errors.New("hub start conversation: response did not contain session id")
	}
	return ref, nil
}

// SendMessage appends a follow-up user message to an existing non-main conversation.
func (c *Client) SendMessage(ctx context.Context, ref SessionRef, text, clientMsgID string) error {
	if !c.Ready() {
		return errors.New("hub client not configured")
	}
	path := fmt.Sprintf("/api/v1/sessions/%s/%s/messages", url.PathEscape(ref.MachineID), url.PathEscape(ref.SessionID))
	body := map[string]any{"text": text}
	if strings.TrimSpace(clientMsgID) != "" {
		body["client_msg_id"] = strings.TrimSpace(clientMsgID)
	}
	return c.doJSON(ctx, http.MethodPost, path, body, nil)
}

// Interrupt cancels the currently running turn in ref.
func (c *Client) Interrupt(ctx context.Context, ref SessionRef) error {
	if !c.Ready() {
		return errors.New("hub client not configured")
	}
	path := fmt.Sprintf("/api/v1/sessions/%s/%s/interrupt", url.PathEscape(ref.MachineID), url.PathEscape(ref.SessionID))
	return c.doJSON(ctx, http.MethodPost, path, map[string]any{}, nil)
}

// SessionInfo describes the live status of a Persona conversation.
type SessionInfo struct {
	ID       string `json:"id"`
	Status   string `json:"status"`
	State    string `json:"state"`
	LastText string `json:"last_text"`
}

// TranscriptItem is a subset of proto.Item returned by GET /api/v1/sessions/{mid}/{sid}/items.
type TranscriptItem struct {
	ID          string `json:"id"`
	Seq         int    `json:"seq"`
	Role        string `json:"role"`
	Kind        string `json:"kind"`
	Text        string `json:"text"`
	ClientMsgID string `json:"client_msg_id"`
	IsError     bool   `json:"is_error"`
}

// GetSessionInfo reads session status via GET /api/v1/sessions/{mid}/{sid}/info.
func (c *Client) GetSessionInfo(ctx context.Context, ref SessionRef) (SessionInfo, error) {
	path := fmt.Sprintf("/api/v1/sessions/%s/%s/info", url.PathEscape(ref.MachineID), url.PathEscape(ref.SessionID))
	var out struct {
		Session *SessionInfo `json:"session"`
		ID      string       `json:"id"`
		Status  string       `json:"status"`
		State   string       `json:"state"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return SessionInfo{}, err
	}
	if out.Session != nil {
		return *out.Session, nil
	}
	return SessionInfo{ID: out.ID, Status: out.Status, State: out.State}, nil
}

// GetSessionItems reads transcript items after afterSeq.
func (c *Client) GetSessionItems(ctx context.Context, ref SessionRef, afterSeq int) ([]TranscriptItem, error) {
	path := fmt.Sprintf("/api/v1/sessions/%s/%s/items?after_seq=%d", url.PathEscape(ref.MachineID), url.PathEscape(ref.SessionID), afterSeq)
	var out struct {
		Items []TranscriptItem `json:"items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

// WaitForAnswer polls ref until the turn finishes and returns the assistant's final reply text.
// If onProgress is non-nil and the turn stays busy past 45s, it fires once (self-agent first-receipt rule).
func (c *Client) WaitForAnswer(ctx context.Context, ref SessionRef, clientMsgID string, pollInterval time.Duration, onProgress func(elapsed time.Duration)) (string, error) {
	if pollInterval <= 0 {
		pollInterval = 2 * time.Second
	}
	start := time.Now()
	progressSent := false
	seenWorking := false

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		info, infoErr := c.GetSessionInfo(ctx, ref)
		items, itemsErr := c.GetSessionItems(ctx, ref, 0)
		if infoErr == nil && itemsErr == nil {
			st := strings.ToLower(strings.TrimSpace(info.Status))
			if st == "" {
				st = strings.ToLower(strings.TrimSpace(info.State))
			}
			if st == "working" || st == "running" || st == "thinking" {
				seenWorking = true
			}
			answer, matched := extractAnswer(items, clientMsgID)
			turnDone := st == "done" || st == "idle" || st == "ready" || st == "stopped" || st == "error" || st == "failed"
			if turnDone && (matched || seenWorking || time.Since(start) > 3*pollInterval) {
				if answer != "" {
					return answer, nil
				}
				if strings.TrimSpace(info.LastText) != "" && clientMsgID == "" {
					return strings.TrimSpace(info.LastText), nil
				}
				if st == "error" || st == "failed" || st == "stopped" {
					return "", fmt.Errorf("conversation ended with status %s", st)
				}
			}
		}

		if !progressSent && onProgress != nil && time.Since(start) >= 45*time.Second {
			progressSent = true
			onProgress(time.Since(start))
		}

		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticker.C:
		}
	}
}

func extractAnswer(items []TranscriptItem, clientMsgID string) (string, bool) {
	startIdx := 0
	matched := clientMsgID == ""
	if clientMsgID != "" {
		for i := len(items) - 1; i >= 0; i-- {
			if items[i].ClientMsgID == clientMsgID {
				startIdx = i + 1
				matched = true
				break
			}
		}
	}
	if !matched {
		return "", false
	}
	var lastText string
	for i := startIdx; i < len(items); i++ {
		it := items[i]
		if it.Role == "assistant" && (it.Kind == "text" || it.Kind == "answer" || it.Kind == "") && strings.TrimSpace(it.Text) != "" {
			lastText = strings.TrimSpace(it.Text)
		}
	}
	return lastText, lastText != ""
}

// NotifyOwner sends a push notification to the owner's devices (requires notify scope).
func (c *Client) NotifyOwner(ctx context.Context, title, body string) error {
	if !c.Ready() {
		return nil
	}
	return c.doJSON(ctx, http.MethodPost, "/api/v1/notify", map[string]any{
		"title": title,
		"body":  body,
	}, nil)
}

func (c *Client) doJSON(ctx context.Context, method, path string, in, out any) error {
	var bodyReader io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("X-Persona-Client-Protocol", "3")
	req.Header.Set("X-Persona-Min-Hub-Protocol", "1")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("hub %s %s: HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}
