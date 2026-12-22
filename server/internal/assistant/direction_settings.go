package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func directionPromptSettingKey(id string) string { return settings.DirectionPromptKey(id) }

func directionAutoReviewPolicySettingKey(id string) string {
	return settings.DirectionAutoReviewPolicyKey(id)
}

func directionAutoReviewPolicySettingID(key string) (string, bool) {
	return settings.DirectionAutoReviewPolicyID(key)
}

// directionOwnSettings adds the current directions to the ordinary settings catalog. Reads stay available to every
// assistant conversation; toolPersonaSettings enforces the write boundary (main, or own active lead for prompt).
func (s *Service) directionOwnSettings(ctx context.Context) []ownSetting {
	cfg := s.settings(ctx)
	ids := make([]string, 0, len(cfg.Leaders))
	for _, id := range cfg.Leaders {
		if id != "" && id != cfg.Main && s.directionOf(id) != nil {
			ids = append(ids, id)
		}
	}
	names := s.leaderNames(ctx, ids)
	disambiguateApprovalNames(names)
	out := make([]ownSetting, 0, len(ids))
	for _, id := range ids {
		id, name := id, names[id]
		out = append(out, ownSetting{Setting: Setting{
			Key:     directionPromptSettingKey(id),
			Title:   "Direction notes: " + name,
			About:   "owner's prompt for this direction; readable anywhere, editable by main or this direction's own lead",
			Value:   `a string (the whole prompt), or {"old":"one exact unique fragment","new":"replacement"} to change only that fragment; get first`,
			Actions: []string{"get", "set"},
		},
			cardTitle: func(l i18n.Lang) string {
				return i18n.T(l, "assistant-settings_tool.title_direction_prompt", i18n.Args{"name": name})
			},
			get: func(ctx context.Context) (string, error) {
				d := s.directionOf(id)
				if d == nil {
					return "", errNoDirection
				}
				return orNone(d.Notes), nil
			},
			set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
				return s.setDirectionPromptSetting(ctx, id, name, raw)
			},
		}, ownSetting{Setting: Setting{
			Key:   directionAutoReviewPolicySettingKey(id),
			Title: "Direction auto-review policy: " + name,
			About: "controls automatic independent code review for tasks in this direction: inherit (global review.code), off, on_demand, or before_leader; " +
				"any assistant conversation may read it, but only the main conversation may propose a change",
			Value:   `"inherit" (or ""), "off", "on_demand", or "before_leader"`,
			Actions: []string{"get", "set"},
		},
			cardTitle: func(l i18n.Lang) string {
				return i18n.T(l, "assistant-settings_tool.title_direction_auto_review_policy", i18n.Args{"name": name})
			},
			get: func(ctx context.Context) (string, error) {
				d := s.directionOf(id)
				if d == nil {
					return "", errNoDirection
				}
				return codereview.DisplayDirectionPolicy(d.AutoReviewPolicy), nil
			},
			set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
				return s.setDirectionAutoReviewPolicySetting(ctx, id, name, raw)
			},
		})
	}
	return out
}

// directionPromptEdit validates a whole replacement or one exact fragment replacement against the notes read for the
// card. It never guesses an empty or ambiguous fragment, and the existing direction sanitation remains authoritative.
func directionPromptEdit(before string, raw json.RawMessage) (string, error) {
	return settings.ApplyDirectionPromptEdit(before, raw, cleanDirectionNotes)
}

// setDirectionPromptSetting prepares a card against the exact notes_at read. Approval applies that same computed edit,
// not a fresh edit against newer text, and setCurrentDirectionNotes serializes Leaders changes and checks the baseline
// under the direction lock.
func (s *Service) setDirectionPromptSetting(ctx context.Context, id, name string, raw json.RawMessage) (*ownChange, error) {
	d := s.directionOf(id)
	cfg := s.settings(ctx)
	if d == nil || !slices.Contains(cfg.Leaders, id) {
		return nil, errNoDirection
	}
	before, beforeAt := d.Notes, d.NotesAt
	after, err := directionPromptEdit(before, raw)
	if err != nil {
		return nil, err
	}
	key := directionPromptSettingKey(id)
	if after == before {
		return &ownChange{summary: key + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	if name == settings.ShortApprovalID(id) {
		name = s.directionApprovalNames(ctx, cfg, []string{id}, nil)[id]
	}
	shownBefore, shownAfter := settings.ChangedExcerpt(before, after)
	applyFn := func(ctx context.Context) (string, error) {
		_, _, err := s.setCurrentDirectionNotes(ctx, id, after, &notesFrom{At: beforeAt})
		var changed *notesChanged
		switch {
		case errors.As(err, &changed), errors.Is(err, errNoDirection):
			return "", fmt.Errorf("%w: %v", approvalops.ErrStale, err)
		case err != nil:
			return "", err
		}
		return key + " updated; the lead takes it on its next idle send and new direction Agents receive it.", nil
	}
	return &ownChange{
		stage: func(b *settings.BatchRows) error {
			book := *b.Snapshot(directionsKey).(*map[string]*direction)
			d := book[id]
			if d == nil || d.Notes != before || !sameNotesAt(d.NotesAt, beforeAt) {
				return approvalops.ErrStale
			}
			prompt := s.directionPrompt(ctx, id)
			applyDirectionNotes(d, cleanDirectionNotes(after), &prompt, time.Now().UTC())
			b.Put(directionsKey, book)
			b.AfterCommit(func(context.Context) { s.directionsSoon() })
			return nil
		},
		applyChecksProposal: true,
		preview:             &settingChangePreview{before: before, after: after},
		proposalDigest:      settingProposalDigest(key, "set", before, after),
		cardDiff: func(l i18n.Lang) *settings.CardDiff {
			title := i18n.T(l, "assistant-settings_tool.title_direction_prompt", i18n.Args{"name": name})
			return settings.NewCardDiff(l, []settings.CardDiffGroup{{Title: title, Fields: []settings.CardDiffField{
				settings.DiffField(settings.DiffLabel(l, "prompt"), settings.DiffDefault(l, before), settings.DiffDefault(l, after)),
			}}})
		},
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_direction_prompt", i18n.Args{
				"name": name, "before": clipped(l, shownBefore), "after": clipped(l, shownAfter),
			})
		},
		apply:      applyFn,
		reversible: &reversibleSetting{before: reversibleSettingJSON(before), after: reversibleSettingJSON(after), customSave: applyFn},
	}, nil
}

func (s *Service) setDirectionAutoReviewPolicySetting(ctx context.Context, id, name string, raw json.RawMessage) (*ownChange, error) {
	d := s.directionOf(id)
	cfg := s.settings(ctx)
	if d == nil || !slices.Contains(cfg.Leaders, id) {
		return nil, errNoDirection
	}
	before := d.AutoReviewPolicy
	after, err := codereview.ParseDirectionPolicy(raw)
	if err != nil {
		return nil, err
	}
	key := directionAutoReviewPolicySettingKey(id)
	if after == before {
		return &ownChange{summary: key + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	if name == settings.ShortApprovalID(id) {
		name = s.directionApprovalNames(ctx, cfg, []string{id}, nil)[id]
	}
	shownBefore, shownAfter := codereview.DisplayDirectionPolicy(before), codereview.DisplayDirectionPolicy(after)
	applyFn := func(ctx context.Context) (string, error) {
		if _, err := s.setDirectionAutoReviewPolicy(ctx, id, after, &before, true); err != nil {
			if errors.Is(err, errPolicyChanged) || errors.Is(err, errNoDirection) {
				return "", fmt.Errorf("%w: %v", approvalops.ErrStale, err)
			}
			return "", err
		}
		return key + " updated to " + shownAfter + ".", nil
	}
	return &ownChange{
		stage: func(b *settings.BatchRows) error {
			book := *b.Snapshot(directionsKey).(*map[string]*direction)
			d := book[id]
			if d == nil || d.AutoReviewPolicy != before {
				return approvalops.ErrStale
			}
			d.AutoReviewPolicy = after
			b.Put(directionsKey, book)
			b.AfterCommit(func(context.Context) { s.directionsSoon() })
			return nil
		},
		applyChecksProposal: true,
		preview:             &settingChangePreview{before: shownBefore, after: shownAfter},
		proposalDigest:      settingProposalDigest(key, "set", shownBefore, shownAfter),
		cardDiff: func(l i18n.Lang) *settings.CardDiff {
			title := i18n.T(l, "assistant-settings_tool.title_direction_auto_review_policy", i18n.Args{"name": name})
			return settings.CompactCardDiff(l, title, directionPolicyLabel(l, before), directionPolicyLabel(l, after), "")
		},
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_direction_auto_review_policy", i18n.Args{
				"name": name, "before": directionPolicyLabel(l, before), "after": directionPolicyLabel(l, after),
			})
		},
		apply:      applyFn,
		reversible: &reversibleSetting{before: reversibleSettingJSON(shownBefore), after: reversibleSettingJSON(shownAfter), customSave: applyFn},
	}, nil
}

func directionPolicyLabel(l i18n.Lang, p assistantwire.AutoReviewPolicy) string {
	return convpins.DirectionPolicyLabel(l, p)
}

func (s *Service) directionApprovalNames(ctx context.Context, cfg Settings, before, after []string) map[string]string {
	ids := append(slices.Clone(before), after...)
	names := s.leaderNames(ctx, ids)
	for id, name := range names {
		if name != id && slices.Contains(cfg.Leaders, id) {
			continue
		}
		session, machine, ok := s.leaderCandidateSession(ctx, cfg, id)
		if !ok {
			continue
		}
		space := runSpace(session)
		if s.justMeNow(machine, id) || session.HiddenByDirectory() || s.hiddenByDirectory(machine, session) ||
			space != "" && interactionTrackPolicyBlocked(s.trackPolicy(ctx, space)) {
			names[id] = id
		} else if name == id && session.Title != id {
			names[id] = clip(oneLine(session.Title), 40)
		}
	}
	disambiguateApprovalNames(names)
	return names
}

func (s *Service) machineApprovalNames(ctx context.Context, ids []string) map[string]string {
	names := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return names
	}
	for _, id := range ids {
		names[id] = id
	}
	for _, d := range s.devices(ctx) {
		if _, ok := names[d.ID]; ok && d.Name != "" {
			names[d.ID] = d.Name
		}
	}
	disambiguateApprovalNames(names)
	return names
}

func disambiguateApprovalNames(names map[string]string) { settings.DisambiguateApprovalNames(names) }

func directionApprovalGroup(l i18n.Lang, before, after []string, names map[string]string) settings.CardDiffGroup {
	return settings.DirectionApprovalGroup(l, before, after, names)
}
