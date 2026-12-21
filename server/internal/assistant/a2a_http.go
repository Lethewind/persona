package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
)

// a2aProtocolVersion is the A2A protocol version this endpoint speaks; the pure
// constant and its header check live in relaypriority (#34788, Lane C2).
const a2aProtocolVersion = relaypriority.ProtocolVersion

type a2aPart struct {
	Text      *string         `json:"text,omitempty"`
	Raw       *string         `json:"raw,omitempty"`
	URL       *string         `json:"url,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`
	MediaType string          `json:"mediaType,omitempty"`
}

type a2aMessage struct {
	ID        string       `json:"messageId"`
	ContextID string       `json:"contextId,omitempty"`
	TaskID    string       `json:"taskId,omitempty"`
	Role      string       `json:"role"`
	Parts     []a2aPart    `json:"parts"`
	Metadata  *a2aSendMeta `json:"metadata,omitempty"`
}

type a2aStatus struct {
	State     string      `json:"state"`
	Timestamp time.Time   `json:"timestamp"`
	Message   *a2aMessage `json:"message,omitempty"`
}

type a2aArtifact struct {
	ID    string    `json:"artifactId"`
	Name  string    `json:"name"`
	Parts []a2aPart `json:"parts"`
}

type a2aWireTask struct {
	ID        string         `json:"id"`
	ContextID string         `json:"contextId"`
	Status    a2aStatus      `json:"status"`
	History   []a2aMessage   `json:"history,omitempty"`
	Artifacts []a2aArtifact  `json:"artifacts,omitempty"`
	Metadata  map[string]any `json:"metadata,omitempty"`
}

func a2aWireState(state string) string { return relaypriority.A2AWireState(state) }

// a2aTaskWire projects a task to the A2A wire shape. It is a package function
// rather than a method because a2aTask is now an alias of the non-local
// a2ahop.Task type, on which root cannot declare methods.
func a2aTaskWire(t *a2aTask, history *int, artifacts bool) a2aWireTask {
	meta := map[string]any{"personaRevision": t.Revision, "personaTargetDisconnected": t.Disconnected}
	if t.State == a2aQueued {
		meta["personaQueued"] = true
	}
	if t.Priority != "" {
		meta["personaPriority"] = t.Priority
	}
	if t.OwnerAuthorized {
		meta["personaOwnerAuthorized"] = true
	}
	if t.Interrupt {
		meta["personaInterrupt"] = true
	}
	if t.QueueAlerted {
		meta["personaQueueAlerted"] = true
	}
	if view := t.View(); !view.WaitingSince.IsZero() {
		meta["personaWaitingSince"] = view.WaitingSince
		meta["personaWaitingSeconds"] = view.WaitingSeconds
		meta["personaWaitingReason"] = view.WaitingReason
	}
	out := a2aWireTask{ID: t.ID, ContextID: t.Context, Metadata: meta}
	for _, e := range t.Events {
		var m *a2aMessage
		if e.Text != "" {
			role := "ROLE_AGENT"
			if e.Kind == "message" {
				role = "ROLE_USER"
			}
			m = &a2aMessage{ID: e.ID, ContextID: t.Context, TaskID: t.ID, Role: role, Parts: []a2aPart{{Text: &e.Text}}}
			out.History = append(out.History, *m)
		}
		if e.State != "" {
			out.Status = a2aStatus{State: a2aWireState(e.State), Timestamp: e.At, Message: m}
		}
		if e.State == a2aComplete && artifacts && m != nil {
			out.Artifacts = append(out.Artifacts, a2aArtifact{ID: e.ID, Name: "Result", Parts: m.Parts})
		}
	}
	if history != nil && len(out.History) > *history {
		out.History = out.History[len(out.History)-*history:]
	}
	return out
}

func a2aBase(cfg assistantwire.A2AConfig) *url.URL { return relaypriority.A2ABaseURL(cfg.PublicURL) }

func a2aHTTPAllowed(r *http.Request) bool {
	return relaypriority.HTTPRequestAllowed(r.Header.Get(extwire.HeaderRole), r.Header.Get(extwire.HeaderScopes))
}

func (s *Service) a2aCard(w http.ResponseWriter, r *http.Request) {
	cfg := s.a2aConfig(r.Context())
	base := a2aBase(cfg)
	ref := a2aRef{r.PathValue("mid"), r.PathValue("sid")}
	if base == nil || !a2aHTTPAllowed(r) {
		http.NotFound(w, r)
		return
	}
	sess, err := s.a2aSession(r.Context(), cfg, ref)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	endpoint := strings.TrimRight(base.String(), "/") + "/api/v1/a2a/" + url.PathEscape(ref.Machine) + "/" + url.PathEscape(ref.Session) + "/rpc"
	skill := map[string]any{"id": "persona-session", "name": "Persona session", "description": "Send work and exchange results with this session.", "tags": []string{"persona", "agent"}}
	a2aJSON(w, map[string]any{
		"name": cmp.Or(strings.TrimSpace(sess.Title), ref.Session), "description": "A Persona session that accepts text tasks.", "version": a2aProtocolVersion,
		"supportedInterfaces":  []any{map[string]string{"url": endpoint, "protocolBinding": "JSONRPC", "protocolVersion": a2aProtocolVersion}},
		"capabilities":         map[string]bool{"streaming": true, "pushNotifications": false},
		"securitySchemes":      map[string]any{"persona": map[string]any{"httpAuthSecurityScheme": map[string]string{"scheme": "Bearer"}}},
		"securityRequirements": []any{map[string]any{"schemes": map[string]any{"persona": map[string]any{"values": []string{}}}}},
		"defaultInputModes":    []string{"text/plain"}, "defaultOutputModes": []string{"text/plain"}, "skills": []any{skill},
	})
}

type a2aRPCRequest struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type a2aRPCParams struct {
	ID            string     `json:"id"`
	Tenant        string     `json:"tenant"`
	Message       a2aMessage `json:"message"`
	HistoryLength *int       `json:"historyLength"`
	Configuration struct {
		HistoryLength     *int            `json:"historyLength"`
		ReturnImmediately bool            `json:"returnImmediately"`
		Push              json.RawMessage `json:"taskPushNotificationConfig"`
		AcceptedModes     []string        `json:"acceptedOutputModes"`
	} `json:"configuration"`
	ContextID   string     `json:"contextId"`
	Status      string     `json:"status"`
	PageSize    int        `json:"pageSize"`
	PageToken   string     `json:"pageToken"`
	Artifacts   *bool      `json:"includeArtifacts"`
	StatusAfter *time.Time `json:"statusTimestampAfter"`
}

type a2aRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type a2aRPCResponse struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *a2aRPCError    `json:"error,omitempty"`
}

// The HTTP-admission sentinels and the JSON-RPC error-code table live in
// relaypriority (#34788, Lane C2). The root keeps lowercase aliases and a thin
// a2aRPCFailure forwarder so the handler call sites stay unchanged.
var (
	errA2AUnsupported = relaypriority.ErrUnsupported
	errA2AContent     = relaypriority.ErrContent
	errA2APush        = relaypriority.ErrPush
)

// a2aRPCErrors binds the root session sentinels (declared beside the A2A task
// machinery in a2a.go) to the protocol error table.
func a2aRPCErrors() relaypriority.RPCErrors {
	return relaypriority.NewRPCErrors(errA2ANotFound, errA2AUnavailable, errA2ACancel, errA2AInvalid, errA2ADuplicate, errA2AConflict)
}

func a2aRPCFailure(err error) *a2aRPCError {
	code, message := relaypriority.RPCFailure(err, a2aRPCErrors())
	return &a2aRPCError{Code: code, Message: message}
}

func a2aJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func (s *Service) a2aRPC(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cfg := s.a2aConfig(ctx)
	to := a2aRef{r.PathValue("mid"), r.PathValue("sid")}
	device := r.Header.Get(extwire.HeaderDevice)
	if !a2aHTTPAllowed(r) || device == "" {
		http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
		return
	}
	if a2aBase(cfg) == nil || !s.a2aMachineAllowed(ctx, cfg, to.Machine) {
		http.NotFound(w, r)
		return
	}
	resp := a2aRPCResponse{Version: relaypriority.JSONRPCVersion}
	fail := func(code int, message string) {
		resp.Error = &a2aRPCError{Code: code, Message: message}
		a2aJSON(w, resp)
	}
	r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
	raw, err := io.ReadAll(r.Body)
	if err != nil || !json.Valid(raw) {
		fail(relaypriority.CodeParseError, "Invalid JSON payload")
		return
	}
	var req a2aRPCRequest
	if err := json.Unmarshal(raw, &req); err != nil || req.Version != relaypriority.JSONRPCVersion || req.Method == "" ||
		!relaypriority.ValidRequestID(req.ID) {
		fail(relaypriority.CodeInvalidRequest, "Invalid JSON-RPC request")
		return
	}
	resp.ID = req.ID
	if req.Method != "GetTask" && req.Method != "SubscribeToTask" && !s.a2aAllowed(ctx, cfg, to) {
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("A2A-Version") != a2aProtocolVersion {
		fail(relaypriority.CodeVersionUnsupported, "A2A-Version 1.0 is required")
		return
	}
	var p a2aRPCParams
	if len(req.Params) > 0 && (req.Params[0] != '{' || json.Unmarshal(req.Params, &p) != nil) ||
		p.Tenant != "" || !relaypriority.ValidHistoryLength(p.HistoryLength) || !relaypriority.ValidHistoryLength(p.Configuration.HistoryLength) {
		fail(relaypriority.CodeInvalidParams, "Invalid parameters")
		return
	}
	st, err := s.a2aStore()
	if err != nil {
		fail(relaypriority.CodeInternal, "Task storage is unavailable")
		return
	}
	c := a2aCaller{Owner: "device:" + device}
	switch req.Method {
	case "SendMessage", "SendStreamingMessage":
		t, err := s.a2aSendRPC(ctx, st, cfg, c, to, p)
		if err == nil {
			s.a2aSignal()
			if req.Method == "SendStreamingMessage" {
				s.a2aStream(w, r, st, cfg, c, t, resp, p.Configuration.HistoryLength)
				return
			}
			if !p.Configuration.ReturnImmediately {
				t, err = s.a2aWait(ctx, st, cfg, c, t)
			}
			if err == nil {
				resp.Result = map[string]any{"task": a2aTaskWire(t, p.Configuration.HistoryLength, true)}
			}
		}
		if err != nil {
			resp.Error = a2aRPCFailure(err)
		}
	case "GetTask", "CancelTask", "SubscribeToTask":
		t, err := s.a2aHTTPTask(ctx, st, cfg, c, to, p.ID)
		switch {
		case err != nil:
		case req.Method == "CancelTask":
			t, err = s.a2aMutate(ctx, st, cfg, c, t.ID, a2aCancel)
		case req.Method == "SubscribeToTask":
			if relaypriority.A2ATerminal(t.State) {
				err = errA2AUnsupported
				break
			}
			s.a2aStream(w, r, st, cfg, c, t, resp, p.HistoryLength)
			return
		}
		if err != nil {
			resp.Error = a2aRPCFailure(err)
		} else {
			resp.Result = a2aTaskWire(t, p.HistoryLength, true)
		}
	case "ListTasks":
		resp.Result, err = s.a2aListRPC(ctx, st, c, to, p)
		if err != nil {
			resp.Error = a2aRPCFailure(err)
		}
	case "CreateTaskPushNotificationConfig", "GetTaskPushNotificationConfig", "ListTaskPushNotificationConfigs", "DeleteTaskPushNotificationConfig":
		resp.Error = a2aRPCFailure(errA2APush)
	case "GetExtendedAgentCard":
		resp.Error = &a2aRPCError{Code: relaypriority.CodeExtendedCard, Message: "Extended Agent Card is not configured"}
	default:
		fail(relaypriority.CodeMethodNotFound, "Method not found")
		return
	}
	a2aJSON(w, resp)
}

func (s *Service) a2aHTTPTask(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, c a2aCaller, to a2aRef, id string) (*a2aTask, error) {
	if !relaypriority.ValidA2AID(id) {
		return nil, errA2AInvalid
	}
	t, err := s.a2aGet(ctx, st, cfg, c, id)
	if err == nil && t.Target() != to {
		return nil, errA2ANotFound
	}
	return t, err
}

func (s *Service) a2aSendRPC(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, c a2aCaller, to a2aRef, p a2aRPCParams) (*a2aTask, error) {
	if len(p.Configuration.Push) > 0 && string(p.Configuration.Push) != "null" {
		return nil, errA2APush
	}
	if len(p.Configuration.AcceptedModes) > 0 && !slices.Contains(p.Configuration.AcceptedModes, "text/plain") {
		return nil, errA2AContent
	}
	m := p.Message
	if m.Role != "ROLE_USER" || !relaypriority.ValidA2AID(m.ID) || len(m.Parts) == 0 || len(m.Parts) > 32 {
		return nil, errA2AInvalid
	}
	var parts []string
	for _, part := range m.Parts {
		if part.Text == nil || part.Raw != nil || part.URL != nil || len(part.Data) != 0 || part.MediaType != "" && part.MediaType != "text/plain" {
			return nil, errA2AContent
		}
		parts = append(parts, *part.Text)
	}
	text := strings.Join(parts, "\n\n")
	if m.TaskID == "" {
		var opts a2aSendOpts
		if m.Metadata != nil {
			opts = a2aSendOpts{Priority: m.Metadata.Priority, OwnerAuthorized: m.Metadata.OwnerAuthorized, Interrupt: m.Metadata.Interrupt}
		}
		return s.a2aStart(ctx, st, cfg, c, to, m.ID, m.ContextID, text, false, nil, opts)
	}
	t, err := s.a2aHTTPTask(ctx, st, cfg, c, to, m.TaskID)
	if err != nil {
		return nil, err
	}
	if m.ContextID != "" && m.ContextID != t.Context {
		return nil, errA2AInvalid
	}
	return s.a2aMutate(ctx, st, cfg, c, t.ID, func(t *a2aTask) (bool, error) { return s.a2aContinueWithPlan(ctx, t, m.ID, text) })
}

func (s *Service) a2aListRPC(ctx context.Context, st a2aStore, c a2aCaller, to a2aRef, p a2aRPCParams) (any, error) {
	limit, state, err := relaypriority.ParseA2AListParams(p.PageSize, p.PageToken, p.Status, errA2AInvalid)
	if err != nil {
		return nil, err
	}
	rows, err := st.A2AList(ctx, c.Owner, to.Machine, to.Session, p.ContextID, state, p.PageToken, false, p.StatusAfter, limit+1)
	if err != nil {
		return nil, err
	}
	out := []a2aWireTask{}
	next := ""
	for i, row := range rows {
		if i == limit {
			next = rows[i-1].ID
			break
		}
		t, err := decodeA2A(&row, nil)
		if err != nil {
			return nil, err
		}
		task := a2aTaskWire(t, p.HistoryLength, p.Artifacts != nil && *p.Artifacts)
		out = append(out, task)
	}
	n, err := st.A2ACount(ctx, c.Owner, to.Machine, to.Session, p.ContextID, state, p.StatusAfter)
	return map[string]any{"tasks": out, "nextPageToken": next, "pageSize": limit, "totalSize": n}, err
}

func a2aSettled(state string) bool {
	return relaypriority.Settled(state)
}

func (s *Service) a2aWait(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, c a2aCaller, t *a2aTask) (*a2aTask, error) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for !a2aSettled(t.State) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-tick.C:
			var err error
			t, err = s.a2aGet(ctx, st, cfg, c, t.ID)
			if err != nil {
				return nil, err
			}
		}
	}
	return t, nil
}

func (s *Service) a2aStream(w http.ResponseWriter, r *http.Request, st a2aStore, cfg assistantwire.A2AConfig, c a2aCaller, t *a2aTask, resp a2aRPCResponse, history *int) {
	ctx := r.Context()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	control := http.NewResponseController(w)
	write := func(value any) bool {
		resp.Result = value
		raw, err := json.Marshal(resp)
		if err != nil {
			return false
		}
		_, err = fmt.Fprintf(w, "data: %s\n\n", raw)
		return err == nil && control.Flush() == nil
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	if !write(map[string]any{"task": a2aTaskWire(t, history, true)}) {
		return
	}
	seq := len(t.Events)
	heartbeat := time.Now()
	for !relaypriority.A2ATerminal(t.State) {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			var err error
			t, err = s.a2aGet(ctx, st, cfg, c, t.ID)
			if err != nil {
				return
			}
		}
		for i := seq; i < len(t.Events); i++ {
			event := t.Events[i]
			statusMessage := event.Kind == "progress" || event.Kind == "connection"
			if event.State == "" && !statusMessage {
				continue
			}
			prefix := *t
			prefix.Events = t.Events[:i+1]
			wire := a2aTaskWire(&prefix, history, true)
			if event.State == a2aComplete && len(wire.Artifacts) != 0 &&
				!write(map[string]any{"artifactUpdate": map[string]any{"taskId": t.ID, "contextId": t.Context, "artifact": wire.Artifacts[0], "lastChunk": true}}) {
				return
			}
			if statusMessage {
				wire.Status.Timestamp = event.At
				wire.Status.Message = &a2aMessage{ID: event.ID, ContextID: t.Context, TaskID: t.ID, Role: "ROLE_AGENT", Parts: []a2aPart{{Text: &event.Text}}}
			}
			if !write(map[string]any{"statusUpdate": map[string]any{"taskId": t.ID, "contextId": t.Context, "status": wire.Status}}) {
				return
			}
		}
		seq = len(t.Events)
		if time.Since(heartbeat) >= 15*time.Second {
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil || control.Flush() != nil {
				return
			}
			heartbeat = time.Now()
		}
	}
}
