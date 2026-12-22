package stancev2

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
)

//go:embed extract.md
var extractSystemPrompt string

//go:embed extract.schema.json
var extractSchemaBytes []byte

const (
	defaultExtractMaxTokens = 2048
	extractModelStep        = "stance_v2"
)

// RejectedCandidate pairs a dropped candidate with its gate rejection reason.
type RejectedCandidate struct {
	Candidate Candidate    `json:"candidate"`
	Reason    RejectReason `json:"reason"`
}

// ExtractResult holds the gated output of extracting a single Unit (zero history injected).
type ExtractResult struct {
	Events                []StanceEvent       `json:"events,omitempty"`
	Rejected              []RejectedCandidate `json:"rejected,omitempty"`
	ShortRebuttalAccepted int                 `json:"short_rebuttal_accepted,omitempty"`
	DualTrackOtherBlocked int                 `json:"dual_track_other_blocked,omitempty"`
	AIRuleBlocked         int                 `json:"ai_rule_blocked,omitempty"`
	PrivacyBlocked        int                 `json:"privacy_blocked,omitempty"`
	Windowed              bool                `json:"windowed,omitempty"`
	SkippedMetadataOnly   bool                `json:"skipped_metadata_only,omitempty"`
	Model                 string              `json:"model,omitempty"`
	InTokens              int                 `json:"in_tokens,omitempty"`
	OutTokens             int                 `json:"out_tokens,omitempty"`
}

type extractInputPayload struct {
	Unit extractUnitView `json:"unit"`
}

type extractUnitView struct {
	Source          string   `json:"source"`
	Ref             string   `json:"ref"`
	Day             string   `json:"day"`
	Title           string   `json:"title,omitempty"`
	UnitKind        string   `json:"unit_kind,omitempty"`
	SpeakerStatus   string   `json:"speaker_status"`
	SpeakerVerified bool     `json:"speaker_verified"`
	StaleFetchedAt  string   `json:"stale_fetched_at,omitempty"`
	OriginSpace     string   `json:"origin_space,omitempty"`
	Projects        []string `json:"projects,omitempty"`
	Body            string   `json:"body"`
}

type extractOutputPayload struct {
	Candidates []Candidate `json:"candidates"`
}

// ExtractUnit extracts and dual-track-gates exchange-pair StanceEvents from a
// single Unit with ZERO historical records injected. It strictly enforces the
// non-GPT model allowlist, StrictModels=true, post-response chain checking, and
// optional post-extraction privacy filtering.
func ExtractUnit(ctx context.Context, m model.Model, rt *model.Route, u Unit, privateKeywords ...string) (ExtractResult, error) {
	if u.IsMetadataOnly() {
		return ExtractResult{SkippedMetadataOnly: true}, nil
	}
	if strings.TrimSpace(u.Body) == "" && len(u.BodyLines) == 0 {
		return ExtractResult{SkippedMetadataOnly: true}, nil
	}
	if m == nil {
		return ExtractResult{}, model.ErrUnavailable
	}
	if rt == nil {
		return ExtractResult{}, stance.ErrNoAllowedModel
	}

	body, windowed := BuildAnchorWindowedBody(u, DefaultMaxBodyRunes)
	if strings.TrimSpace(body) == "" {
		return ExtractResult{SkippedMetadataOnly: true}, nil
	}

	spkCtx := speakerContextForUnit(u, body, privateKeywords)
	payload := extractInputPayload{
		Unit: extractUnitView{
			Source:          spkCtx.Source,
			Ref:             spkCtx.Ref,
			Day:             spkCtx.Day,
			Title:           strings.TrimSpace(u.Title),
			UnitKind:        effectiveUnitKind(u),
			SpeakerStatus:   spkCtx.SpeakerStatus,
			SpeakerVerified: spkCtx.SpeakerVerified,
			StaleFetchedAt:  spkCtx.StaleFetchedAt,
			OriginSpace:     spkCtx.OriginSpace,
			Projects:        spkCtx.Projects,
			Body:            body,
		},
	}
	userJSON, err := json.Marshal(payload)
	if err != nil {
		return ExtractResult{}, fmt.Errorf("marshal stancev2 extract input: %w", err)
	}

	timeout := rt.Timeout
	if timeout <= 0 {
		timeout = 180
	}
	req := model.Request{
		Step:         extractModelStep,
		Tier:         model.Small,
		System:       extractSystemPrompt,
		User:         string(userJSON),
		MaxTokens:    defaultExtractMaxTokens,
		Schema:       json.RawMessage(extractSchemaBytes),
		Timeout:      timeout,
		StrictModels: true,
		CacheSystem:  true,
	}

	resp, err := completeNoGPT(ctx, m, rt, req)
	if err != nil {
		return ExtractResult{}, err
	}

	out, err := parseExtractOutput(resp.Text)
	if err != nil {
		return ExtractResult{
			Windowed:  windowed,
			Model:     resp.Model,
			InTokens:  resp.InTokens,
			OutTokens: resp.OutTokens,
		}, fmt.Errorf("%w: %v", model.ErrUnreadableOutput, err)
	}

	res := ExtractResult{
		Windowed:  windowed,
		Model:     resp.Model,
		InTokens:  resp.InTokens,
		OutTokens: resp.OutTokens,
	}
	seenID := make(map[string]bool, len(out.Candidates))
	for _, cand := range out.Candidates {
		outcome := ValidateCandidate(cand, spkCtx)
		if outcome.Reject != RejectNone {
			res.Rejected = append(res.Rejected, RejectedCandidate{
				Candidate: cand,
				Reason:    outcome.Reject,
			})
			switch outcome.Reject {
			case RejectOtherSpeakerAttributed, RejectStimulusAttributedToSelf,
				RejectShortRebuttalAmbiguous, RejectShortRebuttalUnadjacent:
				res.DualTrackOtherBlocked++
			case RejectAIOperationRule:
				res.AIRuleBlocked++
			case RejectPrivacyKeyword:
				res.PrivacyBlocked++
			}
			continue
		}
		if seenID[outcome.Event.EventID] {
			continue
		}
		seenID[outcome.Event.EventID] = true
		if outcome.ShortRebuttal {
			res.ShortRebuttalAccepted++
		}
		res.Events = append(res.Events, outcome.Event)
	}
	return res, nil
}

// completeNoGPT executes a model call strictly through the filtered non-GPT
// chain with post-response model identity verification.
func completeNoGPT(ctx context.Context, m model.Model, rt *model.Route, req model.Request) (model.Response, error) {
	if m == nil {
		return model.Response{}, model.ErrUnavailable
	}
	if rt == nil {
		return model.Response{}, stance.ErrNoAllowedModel
	}
	estTokens := model.Estimate(req)
	chain, err := stance.RouteChainForEstimate(rt, estTokens)
	if err != nil {
		return model.Response{}, err
	}
	chain, _, err = stance.SanitizeNoGPTModels(chain)
	if err != nil {
		return model.Response{}, err
	}
	req.Models = chain
	req.StrictModels = true

	resp, err := m.Complete(ctx, req)
	if err != nil {
		return model.Response{}, err
	}
	isFileReplay := false
	switch m.(type) {
	case model.File, *model.File:
		isFileReplay = strings.EqualFold(strings.TrimSpace(resp.Model), "file")
	}
	if !isFileReplay && !stance.ModelMatchesAllowedChain(resp.Model, chain) {
		return model.Response{}, fmt.Errorf("%w: response model %q is outside allowed chain %v",
			stance.ErrNoAllowedModel, resp.Model, chain)
	}
	return resp, nil
}

func speakerContextForUnit(u Unit, body string, privateKeywords []string) SpeakerContext {
	status := normalizeEpistemicAuth(u.SpeakerStatus)
	if status == "" {
		if u.SpeakerVerified {
			status = AuthVerifiedSelf
		} else {
			status = AuthUnverifiedRecap
		}
	}
	verified := status == AuthVerifiedSelf && u.SpeakerVerified
	if status == AuthVerifiedSelf && !u.SpeakerVerified {
		status = AuthUnverifiedRecap
		verified = false
	}
	return SpeakerContext{
		Source:          strings.TrimSpace(u.Source),
		Ref:             strings.TrimSpace(u.Ref),
		Day:             strings.TrimSpace(u.Day),
		Locator:         strings.TrimSpace(u.Locator),
		SpeakerStatus:   status,
		SpeakerVerified: verified,
		StaleFetchedAt:  u.EffectiveStaleFetchedAt(),
		OriginSpace:     strings.TrimSpace(u.OriginSpace),
		Projects:        mergeUniqueSortedLowerStrings(nil, u.Projects),
		RecordedAt:      strings.TrimSpace(u.UpdatedAt),
		OwnerLines:      u.OwnerLines,
		OtherLines:      u.OtherLines,
		BodyLines:       u.BodyLines,
		UnitBody:        body,
		PrivateKeywords: privateKeywords,
	}
}

func parseExtractOutput(raw string) (extractOutputPayload, error) {
	s := stripJSONCodeFence(raw)
	if s == "" {
		return extractOutputPayload{}, errors.New("empty model response")
	}
	var out extractOutputPayload
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return extractOutputPayload{}, err
	}
	return out, nil
}

func stripJSONCodeFence(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		if nl := strings.IndexByte(s, '\n'); nl >= 0 {
			s = s[nl+1:]
		}
		if idx := strings.LastIndex(s, "```"); idx >= 0 {
			s = s[:idx]
		}
		s = strings.TrimSpace(s)
	}
	return s
}
