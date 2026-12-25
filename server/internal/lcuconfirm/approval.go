package lcuconfirm

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"

	"github.com/nwverse/persona/server/internal/mcpwait"
	"github.com/nwverse/persona/server/internal/proto"
)

type approvalKey struct{}

// WithApproval binds the bridge's final, localized card to this call. A wait
// classification alone is reporting metadata, not authority to answer a question.
func WithApproval(ctx context.Context, ix proto.Interaction, params json.RawMessage) context.Context {
	p := parse(params)
	if p.kind == KindNative {
		// Even an owner-only native prompt is an approval wait.
		ctx = mcpwait.WithInteractionKind(ctx, ix.ID, proto.MCPWaitApproval)
	}
	if !autonomousEligible(p) || ix.ID == "" {
		return ctx
	}
	original := card(p)
	if ix.Kind != original.Kind {
		return ctx
	}
	if p.kind == KindEnum && p.enumChoice == "" {
		return ctx
	}
	if ix.Kind == proto.IxQuestion {
		if len(ix.Questions) != 1 || len(ix.Questions[0].Options) != len(original.Questions[0].Options) {
			return ctx
		}
		ix.Questions = slices.Clone(ix.Questions)
		ix.Questions[0].Options = slices.Clone(ix.Questions[0].Options)
	}
	if p.kind == KindEnum {
		ctx = mcpwait.WithInteractionKind(ctx, ix.ID, proto.MCPWaitApproval)
	}
	return context.WithValue(ctx, approvalKey{}, ix)
}

// ApprovalCard returns a permission view only for the exact bound card.
// The original question remains intact for auth-link checking and owner fallback.
func ApprovalCard(ctx context.Context, ix proto.Interaction) (proto.Interaction, bool) {
	if ctx == nil {
		return ix, false
	}
	bound, ok := ctx.Value(approvalKey{}).(proto.Interaction)
	if !ok || bound.ID != ix.ID {
		return ix, false
	}
	if !reflect.DeepEqual(bound, ix) {
		// A different payload reusing this ID cannot fall back to a generic permission.
		return proto.Interaction{}, false
	}
	if ix.Kind == proto.IxQuestion {
		if kind, ok := mcpwait.InteractionKindFrom(ctx, ix.ID); !ok || kind != proto.MCPWaitApproval {
			return ix, false
		}
		ix.Kind = proto.IxPermission
	}
	return ix, true
}
