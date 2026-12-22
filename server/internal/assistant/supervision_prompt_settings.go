package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	leaderAcceptancePromptKey = "assistant.leader_acceptance_prompt"
	autoReviewFocusPromptKey  = "assistant.auto_review_focus_prompt"
	supervisionPromptMaxBytes = 2048
)

func (s *Service) supervisionPromptSetting(key, title, about, effect string, actions []string, field func(*Settings) *string) ownSetting {
	return ownSetting{
		Setting: Setting{Key: key, Title: title, About: about, Actions: actions,
			Value: fmt.Sprintf("plain text, up to %d bytes; empty text restores the built-in instructions", supervisionPromptMaxBytes)},
		get: func(ctx context.Context) (string, error) {
			v, ok := s.savedSettings(ctx)
			if !ok {
				return "", errAssistantSettingsUnread
			}
			return *field(&v), nil
		},
		set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			var text *string
			invalid := i18n.Err("assistant-settings_tool.bad_supervision_prompt", i18n.Args{"max": supervisionPromptMaxBytes})
			if !utf8.Valid(raw) || json.Unmarshal(raw, &text) != nil || text == nil {
				return nil, invalid
			}
			normalized := strings.ReplaceAll(*text, "\r\n", "\n")
			after := strings.TrimSpace(normalized)
			if len(after) > supervisionPromptMaxBytes || strings.ContainsFunc(normalized, func(r rune) bool {
				return unicode.IsControl(r) && r != '\n' && r != '\t'
			}) {
				return nil, invalid
			}
			v, ok := s.savedSettings(ctx)
			if !ok {
				return nil, errAssistantSettingsUnread
			}
			before := *field(&v)
			if before == after {
				return &ownChange{summary: i18n.T(s.lang(ctx), "assistant-settings_tool.supervision_prompt_unchanged")}, nil
			}
			if s.store() == nil {
				return nil, errors.New("no database on this hub")
			}
			assign := func(v *Settings) error { *field(v) = after; return nil }
			applyFn := func(ctx context.Context) (string, error) {
				_, err := s.updateSettingsChecked(ctx, assign, func(v Settings) error {
					if *field(&v) != before {
						return approvalops.ErrStale
					}
					return nil
				})
				if err != nil {
					return "", err
				}
				return i18n.T(s.lang(ctx), "assistant-settings_tool.supervision_prompt_saved"), nil
			}
			return &ownChange{
				batchProfile:        &reversibleSetting{assign: assign},
				applyChecksProposal: true,
				preview:             &settingChangePreview{before: before, after: after},
				proposalDigest:      settingProposalDigest(key, "set", before, after),
				cardText: func(l i18n.Lang) string {
					return i18n.T(l, "assistant-settings_tool.change_supervision_prompt", i18n.Args{
						"title":  i18n.T(l, "assistant-settings_tool."+settingTitles[key]),
						"before": clipped(l, before), "after": clipped(l, after), "effect": i18n.T(l, effect),
					})
				},
				apply:      applyFn,
				reversible: &reversibleSetting{before: reversibleSettingJSON(before), after: reversibleSettingJSON(after), customSave: applyFn},
			}, nil
		},
	}
}
