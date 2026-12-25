package lcuconfirm

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/mcpwait"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLCUApprovalBoundToQuestion(t *testing.T) {
	params := nativeParams(t, []string{"session", "always"}, "", "")
	ix := Card(params)
	ix.ID = "ix_native"
	if _, ok := ApprovalCard(nil, ix); ok {
		t.Fatal("nil context must not authorize")
	}
	ctx := WithApproval(t.Context(), ix, params)
	if view, ok := ApprovalCard(ctx, ix); !ok || view.Kind != proto.IxPermission || ix.Kind != proto.IxQuestion {
		t.Fatal("expected a permission copy and unchanged owner question")
	}
	other := ix
	other.ID = "ix_other"
	if _, ok := ApprovalCard(ctx, other); ok {
		t.Fatal("nested question inherited approval")
	}
	if _, ok := ApprovalCard(mcpwait.WithInteractionKind(ctx, ix.ID, proto.MCPWaitAnswer), ix); ok {
		t.Fatal("wrong wait kind")
	}
	if _, ok := ApprovalCard(mcpwait.WithInteractionKind(t.Context(), ix.ID, proto.MCPWaitApproval), ix); ok {
		t.Fatal("wait metadata alone authorized a question")
	}
	ix.Questions[0].Options[0].Label = "changed"
	if _, ok := ApprovalCard(ctx, ix); ok {
		t.Fatal("mutated options retained approval")
	}
}

func TestLCUApprovalEnumBindingAndWaitKind(t *testing.T) {
	validDefault := json.RawMessage(`{"mode":"form","message":"Pick one","requestedSchema":{"type":"object","properties":{"choice":{"type":"string","default":"beta","enum":["alpha","beta"]}}}}`)
	ix := Card(validDefault)
	ix.ID = "ix_enum_bad"
	ix.Questions[0].Options = ix.Questions[0].Options[:1]
	ctx := WithApproval(t.Context(), ix, validDefault)
	if _, ok := ApprovalCard(ctx, ix); ok {
		t.Fatal("malformed enum options must not bind")
	}
	if _, tagged := mcpwait.InteractionKindFrom(ctx, ix.ID); tagged {
		t.Fatal("malformed enum must not set wait-kind override")
	}

	yes := true
	autoAllow := proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous"}
	for _, raw := range []json.RawMessage{
		json.RawMessage(`{"mode":"form","message":"Pick one","requestedSchema":{"type":"object","properties":{"choice":{"type":"string","default":null,"enum":["alpha","beta"]}}}}`),
		json.RawMessage(`{"mode":"form","message":"Pick one","requestedSchema":{"type":"object","properties":{"choice":{"type":"string","default":1,"enum":["alpha","beta"]}}}}`),
		json.RawMessage(`{"mode":"form","message":"Pick one","requestedSchema":{"type":"object","properties":{"choice":{"type":"string","default":" beta ","enum":["alpha","beta"]}}}}`),
	} {
		c := Card(raw)
		c.ID = "ix_enum_invalid"
		bctx := WithApproval(t.Context(), c, raw)
		if _, ok := ApprovalCard(bctx, c); ok {
			t.Fatalf("invalid default bound: %s", raw)
		}
		if _, tagged := mcpwait.InteractionKindFrom(bctx, c.ID); tagged {
			t.Fatalf("invalid default tagged wait kind: %s", raw)
		}
		if got := Answer(raw, autoAllow); action(t, got) != "cancel" {
			t.Fatalf("invalid default accepted: %+v", got)
		}
	}
}

func TestLCUAutonomousCannotChoosePersistence(t *testing.T) {
	params := nativeParams(t, []string{"session", "always"}, "", "")
	q := Card(params).Questions[0]
	for _, o := range q.Options[1:3] {
		r := allow(true)
		r.Answers = map[string]string{q.Question: o.Label}
		if got := Answer(params, r); persist(t, got) == "" {
			t.Fatal("owner persistence lost")
		}
		r.AnsweredBy, r.Reason = proto.AnsweredByAssistant, "autonomous"
		if got := Answer(params, r); action(t, got) != "cancel" || persist(t, got) != "" {
			t.Fatalf("assistant persisted: %v", got)
		}
	}
}
