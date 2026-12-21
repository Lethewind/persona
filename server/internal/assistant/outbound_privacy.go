package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	outboundPrivacyKey = "assistant.outbound_privacy"
	privacyOff         = outboundtext.PrivacyModeOff
	privacyCombined    = outboundtext.PrivacyModeCombined
	privacyRules       = outboundtext.PrivacyModeRules
	privacyModel       = outboundtext.PrivacyModeModel
)

// outboundPrivacyTimeout bounds the synchronous send gate independently of asynchronous turn tagging.
// A timeout logs and fails open so slow screening never deadlocks sends; a var so tests can shorten it.
var outboundPrivacyTimeout = 30 * time.Second

func validOutboundPrivacyMode(mode string) bool {
	return outboundtext.ValidOutboundPrivacyMode(mode)
}

func (s *Service) outboundPrivacyMode(ctx context.Context) (string, error) {
	mode := privacyCombined
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, outboundPrivacyKey, &mode); err != nil {
			return "", err
		}
	}
	if !outboundtext.ValidOutboundPrivacyMode(mode) {
		return "", errors.New("invalid stored outbound privacy mode")
	}
	return mode, nil
}

func (s *Service) setOutboundPrivacy(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var mode string
	if json.Unmarshal(raw, &mode) != nil || !outboundtext.ValidOutboundPrivacyMode(mode) {
		return nil, errors.New("outbound privacy mode must be off, rules_only, model_only or rules_and_model")
	}
	before, err := s.outboundPrivacyMode(ctx)
	if err != nil {
		return nil, err
	}
	if before == mode {
		return &ownChange{summary: "Outbound privacy screening is unchanged."}, nil
	}
	return &ownChange{
		decisionClass: proto.DecisionOwnerKnows,
		cardText:      func(l i18n.Lang) string { return outboundPrivacyChange(l, before, mode) },
		apply: func(ctx context.Context) (string, error) {
			if st := s.store(); st != nil {
				return mode, st.PutSetting(ctx, outboundPrivacyKey, mode)
			}
			return "", errors.New("outbound privacy screening needs persistent settings")
		},
	}, nil
}

func outboundPrivacyChange(l i18n.Lang, before, after string) string {
	return i18n.T(l, "assistant-outbound.privacy_change", i18n.Args{
		"before": i18n.T(l, "assistant-outbound."+before), "after": i18n.T(l, "assistant-outbound."+after),
	})
}

// outboundPrivacyNeedsOwner is a content screen for sends that already have an
// authorization. It can require current owner consent, never grant permission to send.
func (s *Service) outboundPrivacyNeedsOwner(ctx context.Context, text string) (confirm bool) {
	mode, err := s.outboundPrivacyMode(ctx)
	result := "settings_unavailable"
	defer func() {
		s.logf("outbound privacy: mode=%s result=%s owner_confirmation=%t", mode, result, confirm)
	}()
	if err != nil {
		return true
	}
	if mode == privacyOff {
		result = "off"
		return false
	}
	if strings.TrimSpace(text) == "" {
		result = "empty"
		return false
	}
	if mode != privacyModel {
		if !outboundtext.PrivacySignal(text) {
			result = "rules_clear"
			return false
		}
		if mode == privacyRules {
			result = "rules_match"
			return true
		}
	}
	if len(text) > outboundtext.MaxMessageBytes || s.noInfoTag {
		result = "model_skipped"
		return false
	}
	modelCtx, cancel := context.WithTimeout(ctx, outboundPrivacyTimeout)
	defer cancel()
	var out struct {
		Categories []string `json:"categories"`
	}
	err = s.models().PurposeModel(models.PurposeInfoTag).JSON(modelCtx,
		prompts.RenderInfoTag(prompts.InfoTag{Outbound: true}), text, &out)
	unavailable := err != nil || modelCtx.Err() != nil || out.Categories == nil
	var categories []string
	var known bool
	if !unavailable {
		categories, known = normalCategories(out.Categories)
	}
	result, confirm = outboundtext.ResolveOutboundModelVerdict(text, unavailable, categories, known)
	return confirm
}

// sanitizeOwnerDenyNote cleans an owner's deny note for the agent and bounds it to the clarify question bound, as it
// did before the checks moved: both deny paths and their test go through it, so the bound they use is tested.
func sanitizeOwnerDenyNote(raw string) string {
	return outboundtext.SanitizeOwnerDenyNote(raw, clarifyQuestionRunes)
}

// The names the files #19908's lane owns read the outbound text checks by, each forwarding to outboundtext so that
// those files compile unchanged: they go once those files can name the package themselves.
type parsedOutboundMessage = outboundtext.Message // self_check.go
