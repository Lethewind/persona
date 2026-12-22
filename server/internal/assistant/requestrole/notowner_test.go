package requestrole

import (
	"context"
	"testing"
)

// The mark is set only for a conversation that is not the owner's, and only the tools that read it are marked.
func TestNotOwnerMark(t *testing.T) {
	ctx := context.Background()
	if NotOwner(ctx) || NotOwner(WithNotOwner(ctx, false)) || !NotOwner(WithNotOwner(ctx, true)) {
		t.Fatal("WithNotOwner does not set the mark as asked")
	}
	for _, tool := range []string{"kb_update", "conversation_new", "schedule_routine", "schedule_followup"} {
		if !MarksNotOwner(tool) {
			t.Errorf("%s is not marked", tool)
		}
	}
	if MarksNotOwner("kb_get") || MarksNotOwner("") {
		t.Error("a tool that does not read the mark is marked")
	}
}

// The outward and visitor marks are set only as asked, and neither implies the other.
func TestOutwardAndVisitorMarks(t *testing.T) {
	ctx := context.Background()
	if Outward(ctx) || !Outward(WithOutward(ctx)) || Visitor(WithOutward(ctx)) != "" {
		t.Error("WithOutward does not set the outward mark alone")
	}
	if Visitor(ctx) != "" || Visitor(WithVisitor(ctx, "")) != "" || Visitor(WithVisitor(ctx, "full")) != "full" || Outward(WithVisitor(ctx, "full")) {
		t.Error("WithVisitor does not set the visitor mark as asked")
	}
}
