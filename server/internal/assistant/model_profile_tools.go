package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Profile tools expose the same operations as settings, without copying credentials into model context.
func (s *Service) toolModelProfile(ctx context.Context, machine, self, name string, args json.RawMessage) (string, error) {
	if name == "model_profile_capture" {
		return s.captureModelProfile(ctx, ToolCall{MachineID: machine, SessionID: self}, args)
	}
	if name == "model_profile_deactivate" || name == "model_profile_clear" {
		return s.toolModelProfileRemoval(ctx, ToolCall{MachineID: machine, SessionID: self}, name, args)
	}
	var a struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", err
	}
	by := models.ProfileActor{Kind: "assistant"}
	var execution *ownerActionExecution
	var err error
	if name == "model_profile_switch" || name == "model_profile_rollback" {
		execution, err = s.consumeOwnerBuiltin(ctx, machine, self, name, args)
		if err != nil {
			return "", err
		}
	}
	switch name {
	case "model_profile_switch":
		if a.ID == "" {
			if execution != nil {
				return s.finishOwnerBuiltin(ctx, *execution, "", fmt.Errorf("id is required; use model_profiles_list"))
			}
			return "", fmt.Errorf("id is required; use model_profiles_list")
		}
		if execution != nil {
			_, err = s.models().ApplyApprovedModelProfileSwitch(ctx, a.ID, by, execution.Item.Revision, execution.Item.Display, execution.Item.DisplayDigest)
		} else {
			_, err = s.models().ApplyModelProfile(ctx, a.ID, by)
		}
	case "model_profile_rollback":
		if execution != nil {
			_, err = s.models().ApplyApprovedModelProfileRollback(ctx, by, execution.Item.Revision, execution.Item.Display, execution.Item.DisplayDigest)
		} else {
			_, err = s.models().RollbackModelProfile(ctx, by)
		}
	}
	if err != nil {
		if execution != nil {
			return s.finishOwnerBuiltin(ctx, *execution, "", err)
		}
		return "", err
	}
	v, err := s.models().ModelProfilesView(ctx)
	if err != nil {
		if execution != nil {
			return s.finishOwnerBuiltin(ctx, *execution, "", ownerActionCompletedError{err: err})
		}
		return "", err
	}
	var result any = v
	switch name {
	case "model_profiles_list":
		if profiles := s.modelProfileToolViews(ctx, machine, v.Profiles); profiles != nil {
			result = struct {
				models.ModelProfilesView
				Profiles []modelProfileToolView `json:"profiles"`
			}{v, profiles}
		}
	case "model_profile_get":
		i := slices.IndexFunc(v.Profiles, func(p models.ModelProfileView) bool { return p.ID == a.ID })
		if i < 0 {
			return "", models.ErrModelProfileNotFound
		}
		result = v.Profiles[i]
		if profiles := s.modelProfileToolViews(ctx, machine, v.Profiles[i:i+1]); profiles != nil {
			result = profiles[0]
		}
	}
	raw, err := json.Marshal(result)
	if execution != nil {
		if err != nil {
			err = ownerActionCompletedError{err: err}
		}
		return s.finishOwnerBuiltin(ctx, *execution, string(raw), err)
	}
	return string(raw), err
}

// Only the planning tools add warnings to the shared profile view.
type modelProfileToolView struct {
	models.ModelProfileView
	QuotaWarnings models.ProfileQuotaWarnings `json:"quota_warnings,omitempty"`
}

func (s *Service) modelProfileToolViews(ctx context.Context, machine string, profiles []models.ModelProfileView) []modelProfileToolView {
	if !slices.ContainsFunc(profiles, func(p models.ModelProfileView) bool { return len(p.Tiers) > 0 }) {
		return nil
	}
	ctx = devices.WithCachedUsage(ctx)
	m := s.models()
	// An empty usage snapshot still leaves the in-memory gateway inventory and capacity available.
	accounts := m.UsageAccounts(ctx)
	ctx = withRequestDeviceMemo(ctx)
	if machine == "" {
		machine = s.settings(ctx).MachineID // also used by ModelProfileCandidates
	}
	now := time.Now().UTC()
	// Keep the original JSON field order when there are no warnings.
	warnings := m.ProfileWarnings(ctx, machine, accounts, now, profiles)
	if warnings == nil {
		return nil
	}
	views := make([]modelProfileToolView, len(profiles))
	for i, p := range profiles {
		views[i] = modelProfileToolView{ModelProfileView: p, QuotaWarnings: warnings[i]}
	}
	return views
}

// An exact batch grant and a standalone phone card both approve the same proposal.
func (s *Service) toolModelProfileRemoval(ctx context.Context, call ToolCall, tool string, args json.RawMessage) (string, error) {
	if err := models.DecodeManagedProfileJSON(args, &struct{}{}); err != nil {
		return "", err
	}
	execution, err := s.consumeOwnerBuiltin(ctx, call.MachineID, call.SessionID, tool, args)
	if err != nil {
		return "", err
	}
	title := "assistant-model_profiles.title_deactivate"
	if tool == "model_profile_clear" {
		title = "assistant-model_profiles.title_clear"
	}
	setting := ownSetting{
		Setting:   Setting{Key: tool},
		toolName:  tool,
		cardTitle: func(l i18n.Lang) string { return i18n.T(l, title) },
		set: func(ctx context.Context, _ json.RawMessage) (*ownChange, error) {
			proposal, err := s.models().PrepareModelProfileRemoval(ctx, tool)
			if err != nil {
				return nil, err
			}
			applyFn := func(ctx context.Context) (string, error) {
				return s.applyApprovedModelProfileRemoval(ctx, tool, proposal)
			}
			ch := &ownChange{
				applyChecksProposal: true,
				revision:            &proposal.Revision,
				proposalDigest:      proposal.Digest(),
				decisionClass:       proto.DecisionDirection,
				cardText:            func(i18n.Lang) string { return proposal.Display },
				apply:               applyFn,
			}
			if tool == "model_profile_clear" {
				ch.decisionClass = proto.DecisionIrreversible
			} else {
				active := proposal.Active()
				restoreTool, restoreArgs := "model_profile_deactivate", json.RawMessage(`{}`)
				if active != "" {
					restoreTool = "model_profile_switch"
					restoreArgs = reversibleSettingJSON(map[string]string{"id": active})
				}
				ch.reversible = &reversibleSetting{
					before:      reversibleSettingJSON(map[string]any{"revision": proposal.Revision, "active": active}),
					after:       reversibleSettingJSON(map[string]any{"revision": proposal.Revision, "active": ""}),
					customSave:  applyFn,
					toolName:    tool,
					operation:   tool,
					restoreTool: restoreTool,
					restoreArgs: restoreArgs,
				}
			}
			return ch, nil
		},
	}
	return s.ownSettingActionExact(ctx, call, setting, "set", args, execution)
}

func (s *Service) applyApprovedModelProfileRemoval(ctx context.Context, tool string, approved models.ModelProfileApproval) (string, error) {
	if err := s.models().ApplyApprovedModelProfileRemoval(ctx, tool, approved); err != nil {
		return "", err
	}
	v, err := s.models().ModelProfilesView(ctx)
	if err != nil {
		return "", ownerActionCompletedError{err: err}
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return "", ownerActionCompletedError{err: err}
	}
	return string(raw), nil
}

// modelProfileContext is the snapshot's model profile line: read outside the ordinary source cache so every turn
// observes a switch, including a rollback to no profile, and a tier edited in the profile in use.
func (s *Service) modelProfileContext(ctx context.Context) *prompts.SnapshotProfile {
	p, active, err := s.models().ActiveModelProfileResolved(ctx)
	return prompts.ModelProfileSnapshot(p, active, err)
}
