package analogy

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stancev2"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

//go:embed frame_extract.md
var frameExtractSystemPrompt string

//go:embed frame_extract.schema.json
var frameExtractSchemaBytes []byte

const (
	defaultFrameExtractMaxTokens = 1024
	frameExtractModelStep        = "analogy_frame_extract"
)

// FrameExtractOptions configures ExtractFrameFromPosition.
type FrameExtractOptions struct {
	PrivateKeywords []string
	ForbiddenNames  []string
	PrimedBy        string
	Now             func() time.Time
}

// FrameExtractResult holds the outcome of deriving one Frame from a Position.
type FrameExtractResult struct {
	Frame        *Frame       `json:"frame,omitempty"`
	Skipped      bool         `json:"skipped,omitempty"`
	SkipReason   string       `json:"skip_reason,omitempty"`
	RejectReason RejectReason `json:"reject_reason,omitempty"`
	RejectDetail string       `json:"reject_detail,omitempty"`
	ModelCalled  bool         `json:"model_called,omitempty"`
	Model        string       `json:"model,omitempty"`
	InTokens     int          `json:"in_tokens,omitempty"`
	OutTokens    int          `json:"out_tokens,omitempty"`
}

// PositionEligibleForFrame enforces the strict derivation precondition:
// ONLY verified_self held positions (hard_decision or conditional) outside the
// forbidden health domain may derive a Frame. exploring, contested,
// archived_contested, superseded, retired, unverified_recap, and reported
// positions NEVER derive a Frame.
func PositionEligibleForFrame(pos *stancev2.Position) (bool, RejectReason) {
	if pos == nil {
		return false, RejectMissingRequiredSlot
	}
	if IsHealthDomain(pos.Domain) {
		return false, RejectHealthDomain
	}
	if !strings.EqualFold(strings.TrimSpace(pos.Status), stancev2.PosHeld) {
		return false, RejectNotHeldPosition
	}
	if !strings.EqualFold(strings.TrimSpace(pos.EpistemicAuth), stancev2.AuthVerifiedSelf) {
		return false, RejectUnverifiedAuth
	}
	c := strings.ToLower(strings.TrimSpace(pos.Commitment))
	if c != stancev2.CommitHardDecision && c != stancev2.CommitConditional {
		return false, RejectNotHeldPosition
	}
	if strings.TrimSpace(pos.Proposition) == "" {
		return false, RejectMissingRequiredSlot
	}
	return true, RejectNone
}

type frameExtractInputPayload struct {
	Position frameExtractPositionView `json:"position"`
}

type frameExtractPositionView struct {
	PositionID  string   `json:"position_id"`
	Domain      string   `json:"domain"`
	Topic       string   `json:"topic"`
	Proposition string   `json:"proposition"`
	Condition   string   `json:"condition,omitempty"`
	OriginMonth string   `json:"origin_month,omitempty"`
	Projects    []string `json:"projects,omitempty"`
	Entities    []string `json:"entities,omitempty"`
}

type frameExtractOutputPayload struct {
	Skip       bool            `json:"skip"`
	SkipReason string          `json:"skip_reason,omitempty"`
	Frame      *frameDraftView `json:"frame,omitempty"`
}

type frameDraftView struct {
	Domain            string       `json:"domain"`
	Actors            []string     `json:"actors"`
	TensionA          string       `json:"tension_a"`
	TensionB          string       `json:"tension_b"`
	BindingConstraint string       `json:"binding_constraint"`
	Move              string       `json:"move"`
	Because           string       `json:"because"`
	WouldFlipIf       string       `json:"would_flip_if"`
	Outcome           string       `json:"outcome,omitempty"`
	Soft              SoftFeatures `json:"soft"`
	CompactSummary    string       `json:"compact_summary"`
}

// ExtractFrameFromPosition derives a single de-entitized Frame from a verified
// held stancev2 Position. It fails closed on non-held positions, health domain,
// private keywords, disallowed/GPT models, boilerplate rationales, stripped hard
// constraints, and source entity leaks.
func ExtractFrameFromPosition(
	ctx context.Context,
	m model.Model,
	rt *model.Route,
	pos *stancev2.Position,
	opts FrameExtractOptions,
) (FrameExtractResult, error) {
	if ok, reason := PositionEligibleForFrame(pos); !ok {
		return FrameExtractResult{
			Skipped:      true,
			RejectReason: reason,
			RejectDetail: fmt.Sprintf("position %s ineligible for frame derivation (%s)", safePosID(pos), reason),
		}, nil
	}
	if len(opts.PrivateKeywords) > 0 && positionMatchesPrivacy(pos, opts.PrivateKeywords) {
		return FrameExtractResult{
			Skipped:      true,
			RejectReason: RejectPrivacyKeyword,
			RejectDetail: "source position matched private keywords",
		}, nil
	}
	if m == nil {
		return FrameExtractResult{}, model.ErrUnavailable
	}
	if rt == nil {
		return FrameExtractResult{}, stance.ErrNoAllowedModel
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	nowUTC := nowFn().UTC().Format(time.RFC3339)
	originMonth := extractMonth(pos.UpdatedAt, pos.CreatedAt, nowUTC)

	payload := frameExtractInputPayload{
		Position: frameExtractPositionView{
			PositionID:  pos.PositionID,
			Domain:      pos.Domain,
			Topic:       strings.TrimSpace(pos.Topic),
			Proposition: strings.TrimSpace(pos.Proposition),
			Condition:   strings.TrimSpace(pos.Condition),
			OriginMonth: originMonth,
			Projects:    cleanUniqueStrings(pos.Projects, 8),
			Entities:    cleanUniqueStrings(pos.Entities, 8),
		},
	}
	userJSON, err := json.Marshal(payload)
	if err != nil {
		return FrameExtractResult{}, fmt.Errorf("marshal frame extract input: %w", err)
	}

	timeout := rt.Timeout
	if timeout <= 0 {
		timeout = 180
	}
	req := model.Request{
		Step:         frameExtractModelStep,
		Tier:         model.Small,
		System:       frameExtractSystemPrompt,
		User:         string(userJSON),
		MaxTokens:    defaultFrameExtractMaxTokens,
		Schema:       json.RawMessage(frameExtractSchemaBytes),
		Timeout:      timeout,
		StrictModels: true,
		CacheSystem:  true,
	}

	resp, err := completeNoGPT(ctx, m, rt, req)
	if err != nil {
		return FrameExtractResult{}, err
	}

	parsed, err := parseFrameExtractOutput(resp.Text)
	if err != nil {
		return FrameExtractResult{
			ModelCalled: true,
			Model:       resp.Model,
			InTokens:    resp.InTokens,
			OutTokens:   resp.OutTokens,
		}, fmt.Errorf("%w: %v", model.ErrUnreadableOutput, err)
	}
	if parsed.Skip || parsed.Frame == nil {
		res := FrameExtractResult{
			Skipped:     true,
			SkipReason:  strings.TrimSpace(parsed.SkipReason),
			ModelCalled: true,
			Model:       resp.Model,
			InTokens:    resp.InTokens,
			OutTokens:   resp.OutTokens,
		}
		if strings.Contains(strings.ToLower(res.SkipReason), "health") {
			res.RejectReason = RejectHealthDomain
		}
		return res, nil
	}

	draft := parsed.Frame
	cand := Frame{
		PositionID:        pos.PositionID,
		Domain:            draft.Domain,
		OriginSpace:       strings.TrimSpace(pos.OriginSpace),
		OriginProjects:    cleanUniqueStrings(pos.Projects, 8),
		OriginMonth:       originMonth,
		Actors:            draft.Actors,
		TensionA:          draft.TensionA,
		TensionB:          draft.TensionB,
		BindingConstraint: draft.BindingConstraint,
		Move:              draft.Move,
		Because:           draft.Because,
		WouldFlipIf:       draft.WouldFlipIf,
		Outcome:           draft.Outcome,
		Soft:              draft.Soft,
		CompactSummary:    draft.CompactSummary,
		SourceRefs:        cleanUniqueStrings(pos.SourceRefs, 32),
		PrimedBy:          strings.TrimSpace(opts.PrimedBy),
		Status:            FrameStatusActive,
		CreatedAt:         nowUTC,
		UpdatedAt:         nowUTC,
	}
	cand.Outcome = NormalizeOutcome(cand.Outcome)
	// Preserve explicit work/life domain from source position unless source was general.
	if srcDom := NormalizeAllowedDomain(pos.Domain); srcDom != "" && NormalizeAllowedDomain(cand.Domain) != "" && NormalizeAllowedDomain(cand.Domain) != srcDom {
		cand.Domain = srcDom
	}

	srcCtx := SourceContext{
		PositionID:          pos.PositionID,
		PositionDomain:      pos.Domain,
		PositionTopic:       pos.Topic,
		PositionProposition: pos.Proposition,
		PositionCondition:   pos.Condition,
		OriginSpace:         pos.OriginSpace,
		OriginProjects:      pos.Projects,
		Entities:            pos.Entities,
		ForbiddenNames:      opts.ForbiddenNames,
		OriginMonth:         originMonth,
		SourceRefs:          pos.SourceRefs,
		PrimedBy:            opts.PrimedBy,
		PrivateKeywords:     opts.PrivateKeywords,
	}

	outcome := GuardFrame(cand, srcCtx)
	if !outcome.Accepted {
		return FrameExtractResult{
			Skipped:      true,
			RejectReason: outcome.Reason,
			RejectDetail: outcome.Details,
			ModelCalled:  true,
			Model:        resp.Model,
			InTokens:     resp.InTokens,
			OutTokens:    resp.OutTokens,
		}, nil
	}

	f := outcome.Frame
	return FrameExtractResult{
		Frame:       &f,
		ModelCalled: true,
		Model:       resp.Model,
		InTokens:    resp.InTokens,
		OutTokens:   resp.OutTokens,
	}, nil
}

// errForbiddenModelResponse marks a post-response violation where a model call
// returned a model outside the allowed non-GPT chain (distinct from pre-call
// route sanitization/missing route blocks).
var errForbiddenModelResponse = errors.New("response model outside allowed non-GPT chain")

// completeNoGPT executes a model call strictly through the filtered non-GPT
// chain with StrictModels=true and post-response allowed-chain verification.
func completeNoGPT(ctx context.Context, m model.Model, rt *model.Route, req model.Request) (model.Response, error) {
	if m == nil {
		return model.Response{}, model.ErrUnavailable
	}
	if rt == nil {
		return model.Response{}, stance.ErrNoAllowedModel
	}
	cleanRoute, err := stance.SanitizeNoGPTRoute(rt)
	if err != nil {
		return model.Response{}, err
	}
	estTokens := model.Estimate(req)
	chain, err := stance.RouteChainForEstimate(cleanRoute, estTokens)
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
		return model.Response{}, fmt.Errorf("%w: %w: response model %q is outside allowed chain %v",
			stance.ErrNoAllowedModel, errForbiddenModelResponse, resp.Model, chain)
	}
	return resp, nil
}

func positionMatchesPrivacy(pos *stancev2.Position, privateKeywords []string) bool {
	if pos == nil || len(privateKeywords) == 0 {
		return false
	}
	for _, s := range []string{pos.Topic, pos.Proposition, pos.Condition, pos.OriginSpace} {
		if s != "" && triage.PrivateLine(s, privateKeywords) {
			return true
		}
	}
	for _, list := range [][]string{pos.Projects, pos.Entities} {
		for _, item := range list {
			if item != "" && triage.PrivateLine(item, privateKeywords) {
				return true
			}
		}
	}
	return false
}

func parseFrameExtractOutput(raw string) (frameExtractOutputPayload, error) {
	s := stripJSONCodeFence(raw)
	if s == "" {
		return frameExtractOutputPayload{}, errors.New("empty model response")
	}
	var out frameExtractOutputPayload
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return frameExtractOutputPayload{}, err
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

func safePosID(pos *stancev2.Position) string {
	if pos == nil {
		return "<nil>"
	}
	return pos.PositionID
}
