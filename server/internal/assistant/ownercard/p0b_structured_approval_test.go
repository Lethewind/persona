package ownercard

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestP0BApprovalSkipsProseInStructuredToolsAndBashComments(t *testing.T) {
	// 1. Structured MCP and internal tools whose verb is non-risk must not be hijacked
	// by prose keywords ("delete", "send", "comment", "购买") inside their JSON arguments or summary.
	mcpDocUpdate := proto.Interaction{
		Kind:      proto.IxPermission,
		ToolName:  "mcp__docs__update_draft",
		Summary:   "Update draft with comment about send flow and delete flag",
		ToolInput: json.RawMessage(`{"doc_id":"d1","body":"Please comment before we send or delete the legacy key"}`),
	}
	if why := Approval(mcpDocUpdate); why != "" {
		t.Fatalf("Approval(mcp__docs__update_draft) = %q, want empty", why)
	}
	if cls := PermissionClass(mcpDocUpdate); cls.Valid() {
		t.Fatalf("PermissionClass(mcp__docs__update_draft) = %q, want empty", cls)
	}

	todoComplete := proto.Interaction{
		Kind:      proto.IxPermission,
		ToolName:  "todo_complete",
		Summary:   "Completed after sending review comment",
		ToolInput: json.RawMessage(`{"id":"t1","summary":"Deleted stale cache and sent status"}`),
	}
	if why := Approval(todoComplete); why != "" {
		t.Fatalf("Approval(todo_complete) = %q, want empty", why)
	}
	if cls := PermissionClass(todoComplete); cls.Valid() {
		t.Fatalf("PermissionClass(todo_complete) = %q, want empty", cls)
	}

	// 2. Bash cards with structured ToolInput evaluate the executable command (without unquoted # comments)
	// rather than being falsely escalated by metadata prose in "description" or comments.
	bashWithCommentAndDesc := proto.Interaction{
		Kind:      proto.IxPermission,
		ToolName:  "Bash",
		Summary:   "Run tests verifying delete and send behavior",
		ToolInput: json.RawMessage(`{"command":"go test ./internal/cache/... # verify delete and send handling","description":"Run unit tests for delete/send/comment logic"}`),
	}
	if why := Approval(bashWithCommentAndDesc); why != "" {
		t.Fatalf("Approval(bash with comment/description) = %q, want empty", why)
	}
	if cls := PermissionClass(bashWithCommentAndDesc); cls.Valid() {
		t.Fatalf("PermissionClass(bash with comment/description) = %q, want empty", cls)
	}

	// 3. Redlines: structured secret, fields, elicitation, destructive/outward MCP verbs, and actual
	// destructive/outward Bash commands remain strictly owner-only with matching DecisionClass.
	secretCard := proto.Interaction{Kind: proto.IxPermission, ToolName: "mcp__docs__update_draft", Secret: true}
	if Approval(secretCard) == "" {
		t.Fatal("redline: Secret card must stay owner-only")
	}
	mailSend := proto.Interaction{Kind: proto.IxPermission, ToolName: "mcp__mail__send"}
	if Approval(mailSend) == "" || PermissionClass(mailSend) != proto.DecisionOutward {
		t.Fatalf("redline: mcp__mail__send must stay owner-only DecisionOutward, got why=%q class=%q", Approval(mailSend), PermissionClass(mailSend))
	}
	todoDelete := proto.Interaction{Kind: proto.IxPermission, ToolName: "todo_delete"}
	if Approval(todoDelete) == "" || PermissionClass(todoDelete) != proto.DecisionIrreversible {
		t.Fatalf("redline: todo_delete must stay owner-only DecisionIrreversible, got why=%q class=%q", Approval(todoDelete), PermissionClass(todoDelete))
	}
	realBashDelete := proto.Interaction{
		Kind:      proto.IxPermission,
		ToolName:  "Bash",
		ToolInput: json.RawMessage(`{"command":"python3 delete.py --prod","description":"cleanup"}`),
	}
	if Approval(realBashDelete) == "" || PermissionClass(realBashDelete) != proto.DecisionIrreversible {
		t.Fatalf("redline: real destructive bash command must stay owner-only DecisionIrreversible, got why=%q class=%q", Approval(realBashDelete), PermissionClass(realBashDelete))
	}
}
