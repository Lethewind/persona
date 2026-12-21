package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

var defaultApprovalMirrorTools = settings.DefaultApprovalMirrorTools()

// The read-only tool catalogues and the classification/copy rules moved to
// approvaldurable/mirror.go (#34788, Stage 2 APPR-1); the root keeps the Inbox
// policy catalogues and the *Service settings/extension gathering as the seam.

func approvalMirrorToolName(name string) string { return settings.ApprovalMirrorToolName(name) }

func cleanApprovalMirrorTools(names []string) []string {
	return settings.CleanApprovalMirrorTools(names)
}

func approvalMirrorToolNames(v Settings) []string {
	if v.ApprovalMirrorTools != nil {
		return cleanApprovalMirrorTools(*v.ApprovalMirrorTools)
	}
	return slices.Clone(defaultApprovalMirrorTools)
}

func (s *Service) approvalMirrorToolAllowed(ctx context.Context, ix proto.Interaction) bool {
	v := s.settings(ctx)
	name := approvalMirrorToolName(ix.ToolName)
	custom := []string(nil)
	hasCustom := v.ApprovalMirrorTools != nil
	if hasCustom {
		custom = cleanApprovalMirrorTools(*v.ApprovalMirrorTools)
	}
	extensionKnown, extensionReadOnly := false, false
	if name != "" && s.ext != nil {
		extensionKnown, extensionReadOnly = s.ext.ToolAccess(name)
	}
	return approvaldurable.MirrorToolAllowed(name, ix, inboxReadOnlyTools, inboxReadOnlyPhoneTools,
		custom, hasCustom, extensionKnown, extensionReadOnly)
}

// approvalMirrorMain controls display copies for new cards. Existing copies keep
// following their authoritative card until that card resolves.
func (s *Service) approvalMirrorMain(ctx context.Context) bool {
	return quietOn(s.settings(ctx).ApprovalMirrorMain)
}

// approvalMirrorID is stable across updates and reconnects of one occurrence,
// and distinct when a runtime later reuses the original ID for another card.
func approvalMirrorID(ix proto.Interaction) string {
	return proto.ApprovalMirrorID(ix.ID, ix.CreatedAt)
}

// assistantApprovalMirrorEligible is the boundary that persisted display intent
// may never bypass: even an existing copy belongs only to an eligible Assistant
// permission, never to an Agent, a space the main conversation may not read,
// private, nested or server-owned exact proposal card. Exact replies must target
// the authoritative owner-action book.
func (s *Service) assistantApprovalMirrorEligible(ctx context.Context, ix proto.Interaction) bool {
	// Keep the structural short-circuit ahead of the policy lookups exactly as before.
	if ix.Kind != proto.IxPermission || ix.Private || ix.OwnerProposal || ix.SessionID == "" || ix.MirrorOf != "" {
		return false
	}
	return approvaldurable.MirrorEligible(ix, s.ixPolicy(ctx, ix).DenyMainRead, s.ixInAssistant(ctx, ix))
}

// nonMainAssistantPermission is the narrow routing boundary shared by the main
// conversation copy and the bot's direct chat. Only owner-decision write tools
// opt in. Agent sessions, private cards, spaces the main conversation may not
// read, questions and display copies themselves never opt in. Existing main
// copies bypass this new-card filter until their authoritative operation ends.
func (s *Service) nonMainAssistantPermission(ctx context.Context, ix proto.Interaction) bool {
	if !s.assistantApprovalMirrorEligible(ctx, ix) || !s.approvalMirrorToolAllowed(ctx, ix) {
		return false
	}
	v := s.settings(ctx)
	if v.Main == "" || ix.SessionID != v.Main {
		return true
	}
	mainMachine := s.confirmedMainMachine(ctx, v)
	return mainMachine != "" && ix.MachineID != mainMachine
}

// approvalMirrorHub reports whether this hub understands display-copy identity,
// validation, normalization and synchronized withdrawal. An older hub receives
// only the authoritative card and keeps its existing behavior.
func (s *Service) approvalMirrorHub(ctx context.Context) bool {
	hello, err := s.hub.Hello(ctx)
	return err == nil && hello.ApprovalMirrors
}

// mainApprovalMirror returns the display-only copy for ix. Only the hub keeps
// this copy; the manager's pending map, decision boundary and aggregate counts
// continue to contain just the authoritative interaction. MirrorMain preserves
// an already-created copy after the preference changes or either side restarts.
func (s *Service) mainApprovalMirror(ctx context.Context, ix proto.Interaction) (proto.Interaction, bool) {
	if !s.assistantApprovalMirrorEligible(ctx, ix) || !s.approvalMirrorHub(ctx) {
		return proto.Interaction{}, false
	}
	if !ix.MirrorMain && (!s.approvalMirrorMain(ctx) || !s.nonMainAssistantPermission(ctx, ix)) {
		return proto.Interaction{}, false
	}
	v := s.settings(ctx)
	mainMachine := s.confirmedMainMachine(ctx, v)
	if v.Main == "" || mainMachine == "" {
		return proto.Interaction{}, false
	}
	return approvaldurable.BuildMirrorInteraction(ix, mainMachine, v.Main), true
}

// sameApprovalOccurrence distinguishes a resumed card from a later operation whose runtime reused its ID.
func sameApprovalOccurrence(a, b proto.Interaction) bool { return askround.SameOccurrence(a, b) }

// sameDurableApprovalOccurrence is the strict-finalization counterpart.
func sameDurableApprovalOccurrence(a, b proto.Interaction) bool {
	return askround.SameDurableOccurrence(a, b)
}

// recordedApprovalMirrorIntent restores both true and false for the same
// pending occurrence, together with its canonical creation time for the display
// ID. A non-resumable node-listed dialog may be relisted after startup cleanup
// cancelled its row; only the identical timestamp with no owner answer restores
// that intent. Only a genuinely new card falls back to the current setting.
func (s *Service) recordedApprovalMirrorIntent(ctx context.Context, ix proto.Interaction) (intent bool, at time.Time, found bool) {
	if ix.CreatedAt.IsZero() {
		return false, time.Time{}, false
	}
	s.fleet.mu.Lock()
	p := s.fleet.interactions[ix.ID]
	if p != nil {
		same := sameApprovalOccurrence(ix, p.ix)
		intent, at := p.ix.MirrorMain, p.ix.CreatedAt
		s.fleet.mu.Unlock()
		if same {
			return intent, at, true
		}
		return false, time.Time{}, false
	}
	s.fleet.mu.Unlock()
	st, ok := s.store().(interactionRecorder)
	if !ok {
		return false, time.Time{}, false
	}
	readCtx, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	rec, err := st.InteractionRecord(readCtx, ix.ID)
	if err != nil || rec == nil || !sameApprovalOccurrence(ix, rec.Interaction) {
		return false, time.Time{}, false
	}
	startupCancelled := !ix.Resumable && rec.Status == "cancelled" && rec.Resolution == nil
	if rec.Status != "pending" && !startupCancelled {
		return false, time.Time{}, false
	}
	return rec.Interaction.MirrorMain, rec.Interaction.CreatedAt, true
}

// pendingDisplayInteractions is the reconnect snapshot: authoritative pending
// operations plus their display copies, adjacent and in the same order.
func (s *Service) pendingDisplayInteractions(ctx context.Context) []proto.Interaction {
	pending := s.pendingInteractions()
	out := make([]proto.Interaction, 0, len(pending)*2)
	for _, ix := range pending {
		out = append(out, ix)
		if !ix.MirrorMain {
			continue // an existing unmirrored occurrence must not gain a copy here
		}
		if mirror, ok := s.mainApprovalMirror(ctx, ix); ok {
			out = append(out, mirror)
		}
	}
	return out
}

// approvalExplanationInput returns arguments from a currently pending owner card.
func (s *Service) approvalExplanationInput(ctx context.Context, id string, created time.Time) (string, json.RawMessage) {
	if !s.approvalPlainExplainOn(ctx) {
		return "", nil
	}
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	p := s.fleet.interactions[id]
	if p == nil || p.claimed || !p.told || !p.ix.CreatedAt.Equal(created) {
		return "", nil
	}
	ix := p.ix
	if ix.Kind != proto.IxPermission || ix.Private || ix.Secret || len(ix.Fields) != 0 || ix.EditableText != "" {
		return "", nil
	}
	return ix.ToolName, ix.ToolInput
}

func (s *Service) approvalExplanationRoute() {
	s.handle(assistantwire.RouteApprovalExplanation, cardpolicy.Handler(fullRole, s.approvalExplanationInput,
		func(ctx context.Context, req ai.Request, out any) error {
			client, _, err := s.models().ResolveDirectPurposeClientFailFast(ctx, "inbox.triage", "approval_explanation")
			if err != nil {
				return err
			}
			if client == nil {
				return errors.New("approval explanation model unavailable")
			}
			return client.JSONRequest(ctx, req, out)
		}))
}
