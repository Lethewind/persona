package driver

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/nwverse/persona/integrations/codex-sdk-go/appserver"
)

// interactionCreateMethod is the runtime->node request the protocol defines
// for a runtime to ask the owner for a permission/question decision and block
// until it is answered (docs/protocol/protocol.md "interaction.create"). The
// server module owns the authoritative Interaction/Resolution shapes; this
// standalone plugin mirrors only the fields it needs to present a command
// permission card and interpret the answer.
const (
	interactionCreateMethod  = "interaction.create"
	requestElicitationMethod = "mcpServer/elicitation/request"
)

// wireQuestion mirrors server/internal/proto.Question for question cards.
type wireQuestion struct {
	Question    string               `json:"question"`
	Header      string               `json:"header,omitempty"`
	MultiSelect bool                 `json:"multi_select"`
	Options     []wireQuestionOption `json:"options"`
}

type wireQuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// wireInteraction is the minimal Interaction the plugin presents for
// permission and question cards. Field tags mirror
// server/internal/proto.Interaction; unknown node fields are ignored on decode.
type wireInteraction struct {
	ID        string          `json:"id"`
	Kind      string          `json:"kind"`
	SessionID string          `json:"session_id"`
	Cwd       string          `json:"cwd,omitempty"`
	ToolName  string          `json:"tool_name,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Summary   string          `json:"summary,omitempty"`
	ToolInput json.RawMessage `json:"tool_input,omitempty"`
	CanCancel bool            `json:"can_cancel,omitempty"`
	Questions []wireQuestion  `json:"questions,omitempty"`
}

type interactionCreateParams struct {
	Interaction    wireInteraction `json:"interaction"`
	TimeoutSeconds int             `json:"timeout_seconds,omitempty"`
}

// wireResolution mirrors the decision fields of server/internal/proto.Resolution.
type wireResolution struct {
	Allow          *bool             `json:"allow,omitempty"`
	Approve        *bool             `json:"approve,omitempty"`
	Always         bool              `json:"always,omitempty"`
	AlwaysAllow    json.RawMessage   `json:"always_allow,omitempty"`
	Cancel         bool              `json:"cancel,omitempty"`
	Dismiss        bool              `json:"dismiss,omitempty"`
	Action         string            `json:"action,omitempty"`
	Message        string            `json:"message,omitempty"`
	Feedback       string            `json:"feedback,omitempty"`
	ReceiptMessage string            `json:"receipt_message,omitempty"`
	Reason         string            `json:"reason,omitempty"`
	Answers        map[string]string `json:"answers,omitempty"`
	Values         map[string]string `json:"values,omitempty"`
	Options        []string          `json:"options,omitempty"`
}

// UseNodeApproval installs the socket-mediated approver that forwards every
// app-server approval request to the node via interaction.create. It is the
// production wiring for the standalone binary; in-process tests inject their
// own Approver. It is safe to call before Start.
func (d *Driver) UseNodeApproval() {
	d.approverMu.Lock()
	d.approver = d.nodeApprover
	d.useNodeApproval = true
	d.approverMu.Unlock()
}

// nodeApprover asks the connected node/owner for a decision. A transport or
// protocol failure returns an error so handleApproval fails closed (explicit
// decline) rather than ever auto-allowing.
func (d *Driver) nodeApprover(ctx context.Context, threadID string, req *appserver.ApprovalRequest) (ApprovalDecision, string, error) {
	return d.nodeApproverForMethod(ctx, threadID, "", req)
}

func (d *Driver) nodeApproverForMethod(ctx context.Context, threadID, method string, req *appserver.ApprovalRequest) (ApprovalDecision, string, error) {
	if req == nil {
		return DecisionDecline, "", fmt.Errorf("empty approval request")
	}
	nodeSID := d.identity.ResolveNodeID(threadID)
	// Publish the current session snapshot before interaction.create so the
	// node's runtime inventory owns nodeSID even during a fresh session's
	// first turn before handleStart's trailing push or the periodic poll tick.
	_ = d.PushSnapshot(ctx)
	paths := fileChangePaths(req, d.pendingFileChanges(threadID, req.ItemID))
	isFileApproval := isFileApprovalMethod(method) || len(paths) > 0 || req.GrantRoot != ""
	toolInput := approvalToolInput(req, paths)
	ix := wireInteraction{
		ID:        approvalInteractionID(req),
		Kind:      "permission",
		SessionID: nodeSID,
		Cwd:       req.Cwd,
		ToolName:  approvalToolName(req, isFileApproval),
		ToolUseID: req.ItemID,
		Summary:   approvalSummary(req, paths, isFileApproval),
		ToolInput: toolInput,
	}
	var res wireResolution
	if err := d.rt.Call(ctx, interactionCreateMethod, interactionCreateParams{
		Interaction:    ix,
		TimeoutSeconds: 300,
	}, &res); err != nil {
		return DecisionDecline, "", err
	}
	return mapResolution(res)
}

// mapResolution translates the owner's Resolution into the driver's closed
// decision set. Cancel is distinct from a denial: it answers the app-server
// with its cancel decision. A dismiss/empty outcome is a decline (the owner
// handed it back / expired); nothing here defaults to allow.
func mapResolution(res wireResolution) (ApprovalDecision, string, error) {
	reason := resolutionReason(res)
	switch {
	case res.Cancel:
		return DecisionCancel, reason, nil
	case res.Dismiss:
		return DecisionDecline, reason, nil
	case res.Allow != nil:
		if *res.Allow {
			if res.Always || hasAlwaysAllow(res.AlwaysAllow) {
				return DecisionAcceptSession, reason, nil
			}
			return DecisionAccept, reason, nil
		}
		return DecisionDecline, reason, nil
	case res.Approve != nil:
		if *res.Approve {
			if res.Always || hasAlwaysAllow(res.AlwaysAllow) {
				return DecisionAcceptSession, reason, nil
			}
			return DecisionAccept, reason, nil
		}
		return DecisionDecline, reason, nil
	case strings.EqualFold(strings.TrimSpace(res.Action), "cancel"):
		return DecisionCancel, reason, nil
	default:
		// No decision field: fail closed rather than guessing.
		return DecisionDecline, reason, fmt.Errorf("interaction returned no decision")
	}
}

func resolutionReason(res wireResolution) string {
	for _, s := range []string{res.Message, res.Feedback, res.ReceiptMessage, res.Reason} {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func hasAlwaysAllow(raw json.RawMessage) bool {
	switch strings.TrimSpace(string(raw)) {
	case "", "null", "false", `""`, "{}":
		return false
	default:
		return true
	}
}

func approvalInteractionID(req *appserver.ApprovalRequest) string {
	if id := strings.TrimSpace(req.ApprovalID); id != "" {
		return id
	}
	parts := []string{"traex"}
	if req.TurnID != "" {
		parts = append(parts, req.TurnID)
	}
	if req.ItemID != "" {
		parts = append(parts, req.ItemID)
	}
	return strings.Join(parts, "-")
}

func isFileApprovalMethod(method string) bool {
	return method == appserver.RequestFileApproval || method == appserver.RequestApplyPatchApproval
}

func approvalToolName(req *appserver.ApprovalRequest, isFileApproval bool) string {
	if req.Kind != "" {
		return req.Kind
	}
	if req.ServerName != "" {
		return req.ServerName
	}
	if isFileApproval {
		return "Edit"
	}
	if rawPerm := strings.TrimSpace(string(req.Permissions)); rawPerm != "" && rawPerm != "null" {
		return "permissions"
	}
	return "command"
}

func approvalSummary(req *appserver.ApprovalRequest, paths []string, isFileApproval bool) string {
	base := ""
	if cmd, ok := req.CommandString(); ok && cmd != "" {
		base = cmd
	} else if argv, ok := req.CommandArgv(); ok && len(argv) > 0 {
		base = strings.Join(argv, " ")
	} else if len(paths) > 0 || req.GrantRoot != "" {
		if len(paths) > 0 {
			base = strings.Join(paths, "\n")
		} else {
			base = req.GrantRoot
		}
	} else if rawPerm := strings.TrimSpace(string(req.Permissions)); rawPerm != "" && rawPerm != "null" {
		base = rawPerm
	} else if req.Message != "" {
		base = req.Message
	}
	reason := strings.TrimSpace(req.Reason)
	switch {
	case base != "" && reason != "":
		return base + "\n\n" + reason
	case base != "":
		return base
	case reason != "":
		return reason
	case isFileApproval:
		return "File change approval"
	default:
		return "TRAE command approval"
	}
}

// approvalToolInput preserves the action payload so the node card can render
// command, file-change, and permission approval requests accurately.
func approvalToolInput(req *appserver.ApprovalRequest, paths []string) json.RawMessage {
	if rawCmd := strings.TrimSpace(string(req.Command)); rawCmd != "" && rawCmd != "null" {
		raw, err := json.Marshal(struct {
			Command json.RawMessage `json:"command"`
		}{Command: req.Command})
		if err != nil {
			return nil
		}
		return raw
	}
	if len(paths) > 0 || req.GrantRoot != "" {
		payload := map[string]any{}
		if len(paths) > 0 {
			payload["paths"] = paths
			payload["file_path"] = paths[0]
		} else if req.GrantRoot != "" {
			payload["file_path"] = req.GrantRoot
		}
		if req.GrantRoot != "" {
			payload["grant_root"] = req.GrantRoot
		}
		if len(req.FileChanges) > 0 {
			payload["file_changes"] = req.FileChanges
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil
		}
		return raw
	}
	if rawPerm := strings.TrimSpace(string(req.Permissions)); rawPerm != "" && rawPerm != "null" {
		return json.RawMessage(rawPerm)
	}
	if rawTool := strings.TrimSpace(string(req.Meta.ToolParams)); rawTool != "" && rawTool != "null" {
		return json.RawMessage(rawTool)
	}
	return nil
}

// permissionsReply matches the item/permissions/requestApproval wire contract.
type permissionsReply struct {
	Permissions map[string]json.RawMessage `json:"permissions"`
	Scope       string                     `json:"scope"`
}

func denyPermissionsReply() permissionsReply {
	return permissionsReply{
		Permissions: map[string]json.RawMessage{},
		Scope:       "turn",
	}
}

func grantedPermissions(raw json.RawMessage) map[string]json.RawMessage {
	granted := map[string]json.RawMessage{}
	if len(raw) == 0 {
		return granted
	}
	if err := json.Unmarshal(raw, &granted); err != nil || granted == nil {
		return map[string]json.RawMessage{}
	}
	for k, v := range granted {
		if strings.TrimSpace(string(v)) == "null" {
			delete(granted, k)
		}
	}
	return granted
}

// elicitationReply matches the mcpServer/elicitation/request wire contract.
type elicitationReply struct {
	Meta    any             `json:"_meta"`
	Action  string          `json:"action"`
	Content json.RawMessage `json:"content"`
}

type legacyDenyBody struct {
	Rejection string `json:"rejection"`
}

type legacyDenyDecision struct {
	Denied legacyDenyBody `json:"denied"`
}

func legacyDecline(reason string) appserver.ApprovalDecision {
	return appserver.ApprovalDecision{Decision: map[string]any{
		"decision": legacyDenyDecision{Denied: legacyDenyBody{Rejection: reason}},
	}}
}

type parsedUserQuestion struct {
	ID          string
	Header      string
	Question    string
	MultiSelect bool
	IsSecret    bool
	Options     []appserver.ApprovalOption
}

func parseUserInputQuestions(req *appserver.ApprovalRequest) []parsedUserQuestion {
	if req == nil {
		return nil
	}
	if len(req.Raw) > 0 {
		var raw struct {
			Questions []struct {
				ID          string                     `json:"id"`
				Header      string                     `json:"header"`
				Question    string                     `json:"question"`
				MultiSelect bool                       `json:"multiSelect"`
				MultiSnake  bool                       `json:"multi_select"`
				IsSecret    bool                       `json:"isSecret"`
				Options     []appserver.ApprovalOption `json:"options"`
			} `json:"questions"`
		}
		if json.Unmarshal(req.Raw, &raw) == nil && len(raw.Questions) > 0 {
			out := make([]parsedUserQuestion, 0, len(raw.Questions))
			for _, q := range raw.Questions {
				out = append(out, parsedUserQuestion{
					ID:          q.ID,
					Header:      q.Header,
					Question:    q.Question,
					MultiSelect: q.MultiSelect || q.MultiSnake,
					IsSecret:    q.IsSecret,
					Options:     q.Options,
				})
			}
			return out
		}
	}
	out := make([]parsedUserQuestion, 0, len(req.Questions))
	for _, q := range req.Questions {
		out = append(out, parsedUserQuestion{
			ID:       q.ID,
			Header:   q.Header,
			Question: q.Question,
			Options:  q.Options,
		})
	}
	return out
}

func (d *Driver) nodeUserInput(ctx context.Context, threadID string, req *appserver.ApprovalRequest) appserver.UserInputAnswer {
	questions := parseUserInputQuestions(req)
	if len(questions) == 0 {
		return appserver.NewUserInputAnswer(nil)
	}

	wireQs := make([]wireQuestion, 0, len(questions))
	seenIDs := make(map[string]struct{}, len(questions))
	seenQuestions := make(map[string]struct{}, len(questions))
	for _, q := range questions {
		id := strings.TrimSpace(q.ID)
		text := strings.TrimSpace(q.Question)
		if q.IsSecret || id == "" || text == "" {
			// Secret or malformed prompts must never be downgraded to plaintext question cards.
			return appserver.NewUserInputAnswer(nil)
		}
		if _, dup := seenIDs[id]; dup {
			return appserver.NewUserInputAnswer(nil)
		}
		if _, dup := seenQuestions[text]; dup {
			// Hub question cards key answers by trimmed question text and reject duplicate wording.
			return appserver.NewUserInputAnswer(nil)
		}
		seenIDs[id] = struct{}{}
		seenQuestions[text] = struct{}{}
		opts := make([]wireQuestionOption, 0, len(q.Options))
		for _, o := range q.Options {
			opts = append(opts, wireQuestionOption{
				Label:       o.Label,
				Description: o.Description,
			})
		}
		wireQs = append(wireQs, wireQuestion{
			Question:    q.Question,
			Header:      q.Header,
			MultiSelect: q.MultiSelect,
			Options:     opts,
		})
	}

	nodeSID := d.identity.ResolveNodeID(threadID)
	_ = d.PushSnapshot(ctx)

	ix := wireInteraction{
		ID:        approvalInteractionID(req),
		Kind:      "question",
		SessionID: nodeSID,
		Cwd:       req.Cwd,
		ToolName:  "request_user_input",
		ToolUseID: req.ItemID,
		CanCancel: true,
		Questions: wireQs,
	}
	var res wireResolution
	if err := d.rt.Call(ctx, interactionCreateMethod, interactionCreateParams{
		Interaction:    ix,
		TimeoutSeconds: 300,
	}, &res); err != nil {
		return appserver.NewUserInputAnswer(nil)
	}
	return mapUserInputResolution(questions, res)
}

func mapUserInputResolution(questions []parsedUserQuestion, res wireResolution) appserver.UserInputAnswer {
	action := strings.ToLower(strings.TrimSpace(res.Action))
	if res.Cancel || res.Dismiss || action == "cancel" || action == "decline" || (res.Allow != nil && !*res.Allow) {
		return appserver.NewUserInputAnswer(nil)
	}
	answers := make(map[string][]string, len(questions))
	for _, q := range questions {
		if strings.TrimSpace(q.ID) == "" {
			continue
		}
		if len(questions) == 1 && len(q.Options) > 0 && len(res.Options) > 0 {
			answers[q.ID] = append([]string(nil), res.Options...)
			continue
		}
		a := firstNonEmpty(res.Values[q.ID], res.Answers[q.ID], res.Answers[q.Question])
		if a == "" {
			continue
		}
		if q.MultiSelect && !hasExactOptionLabel(q.Options, a) {
			parts := strings.FieldsFunc(a, func(r rune) bool { return r == ',' || r == '\n' })
			var vals []string
			for _, part := range parts {
				if trimmed := strings.TrimSpace(part); trimmed != "" {
					vals = append(vals, trimmed)
				}
			}
			if len(vals) > 0 {
				answers[q.ID] = vals
				continue
			}
		}
		answers[q.ID] = []string{a}
	}
	return appserver.NewUserInputAnswer(answers)
}

func hasExactOptionLabel(opts []appserver.ApprovalOption, label string) bool {
	for _, o := range opts {
		if o.Label == label {
			return true
		}
	}
	return false
}

func fileChangePaths(req *appserver.ApprovalRequest, cached []string) []string {
	inline := sortedFileChangePaths(req)
	if len(cached) == 0 {
		return inline
	}
	if len(inline) == 0 {
		out := make([]string, 0, len(cached))
		seen := make(map[string]struct{}, len(cached))
		for _, p := range cached {
			if p == "" {
				continue
			}
			if _, ok := seen[p]; ok {
				continue
			}
			seen[p] = struct{}{}
			out = append(out, p)
		}
		return out
	}
	out := make([]string, 0, len(inline)+len(cached))
	seen := make(map[string]struct{}, len(inline)+len(cached))
	for _, p := range inline {
		seen[p] = struct{}{}
		out = append(out, p)
	}
	for _, p := range cached {
		if p == "" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out
}

func sortedFileChangePaths(req *appserver.ApprovalRequest) []string {
	if len(req.FileChanges) == 0 {
		return nil
	}
	paths := make([]string, 0, len(req.FileChanges))
	for p := range req.FileChanges {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	return paths
}
