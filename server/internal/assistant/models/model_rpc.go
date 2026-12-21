package models

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/spendcap"
)

// Model calls by extensions (#6102, docs/extensions/extensions.md "Model calls"). The manager checks the models scope and hands
// the call here with the extension's id; it runs on the extension's purpose extension.<id>, which inherits
// "Knowledge base"'s model until the user picks another in Settings › Models. Keys stay here. No budget and no cap
// (the user's decision): each call's usage goes back to the extension and into one log line. The manager's own calls
// (models.purpose_complete, managerPurposes) go the same way on a built-in purpose.

const (
	modelCallMaxTokens           = 4096
	ModelCallTokensLimit         = 64000
	modelCallTimeout             = 120 * time.Second
	modelCallTimeoutMost         = 600 * time.Second
	modelCallSchemaMost          = 64 << 10
	modelCallLabelMost           = 64
	modelCallPartsMost           = 16
	modelCallImagesMost          = 8
	modelCallImageBytesMost      = 4 << 20
	modelCallTotalImageBytesMost = 8 << 20
)

// ModelExtensions are the extensions with a model purpose of their own, as the manager has them (plugins.models).
func (c *Component) ModelExtensions(ctx context.Context) []assistantwire.ModelExtension {
	var res struct {
		Extensions []assistantwire.ModelExtension `json:"extensions"`
	}
	if err := c.host.AppCall(ctx, assistantwire.AppPlugins, assistantwire.PluginsModels, map[string]any{}, &res); err != nil {
		c.host.Logf("assistant: model extensions: %v", err)
	}
	return res.Extensions
}

// ExtensionPurposeDef is extension.<id>'s purpose: an API use of its own under "Knowledge base", inheriting it.
func (c *Component) ExtensionPurposeDef(ctx context.Context, id string) (ModelPurpose, bool) {
	ext, ok := strings.CutPrefix(id, assistantwire.ExtensionPurposePrefix)
	if !ok {
		return ModelPurpose{}, false
	}
	for _, x := range c.ModelExtensions(ctx) {
		if x.StorageKey() == ext {
			p := extensionModelPurpose(id)
			p.Name, p.Group = x.Name, Mc(c.RequestCtxLang(ctx), "group_extensions")
			return p, true
		}
	}
	return ModelPurpose{}, false
}

func isExtensionPurpose(id string) bool {
	return strings.HasPrefix(id, assistantwire.ExtensionPurposePrefix)
}

func invalidModelParams(format string, args ...any) error {
	return &rpc.Error{Code: bus.CodeInvalidParams, Message: "model.complete: " + fmt.Sprintf(format, args...)}
}

func strictModelParams(raw json.RawMessage, out any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return invalidModelParams("%v", err)
	}
	return nil
}

// extensionComplete answers models.extension_complete.
func (s *Component) extensionComplete(ctx context.Context, call assistantwire.ExtensionComplete) (assistantwire.ModelCompleteResult, error) {
	if call.Extension == "" {
		return assistantwire.ModelCompleteResult{}, invalidModelParams("no extension")
	}
	if len(call.Params) == 0 {
		return assistantwire.ModelCompleteResult{}, invalidModelParams("params are required")
	}
	var p assistantwire.ModelCompleteParams
	if err := strictModelParams(call.Params, &p); err != nil {
		return assistantwire.ModelCompleteResult{}, err
	}
	c, err := CheckModelCall(p)
	if err != nil {
		return assistantwire.ModelCompleteResult{}, err
	}
	purpose := assistantwire.ExtensionPurposePrefix + call.StorageKey()
	if _, ok := s.ExtensionPurposeDef(ctx, purpose); !ok {
		return assistantwire.ModelCompleteResult{}, &rpc.Error{Code: assistantwire.CodeModelUnavailable, Message: "model.complete: the extension has no model purpose (is it on and granted models?)"}
	}
	return s.RunModelCall(ctx, purpose, "extension "+call.Extension, "this extension", c)
}

// managerPurposes are the built-in purposes the manager may make calls of its own on (models.purpose_complete).
var managerPurposes = map[string]bool{assistantwire.PurposeSubscriptionRecipe: true}

// purposeComplete answers models.purpose_complete: a call the manager makes itself, such as drafting a subscription's
// recipe (#2040), on one of managerPurposes.
func (s *Component) purposeComplete(ctx context.Context, call assistantwire.PurposeComplete) (assistantwire.ModelCompleteResult, error) {
	if !managerPurposes[call.Purpose] {
		return assistantwire.ModelCompleteResult{}, invalidModelParams("purpose %q is not one the manager calls", call.Purpose)
	}
	c, err := CheckModelCall(call.Params)
	if err != nil {
		return assistantwire.ModelCompleteResult{}, err
	}
	return s.RunModelCall(ctx, call.Purpose, call.Purpose, "purpose "+call.Purpose, c)
}

// CheckedCall is a model.complete whose params passed checkModelCall: what is sent, the schema the reply must match
// and how long the whole call may take.
type CheckedCall struct {
	P                 assistantwire.ModelCompleteParams `json:"-"`
	candidates        []assistantwire.ModelCandidate
	system            string
	Turns             []ai.Message `json:"-"`
	messageParts      [][]ai.ContentPart
	hasImages         bool
	schema            map[string]any
	Timeout           time.Duration `json:"-"`
	continueOnRefusal bool
}

// WithContinueOnRefusal returns a copy of c that allows candidate failover after a content-policy refusal.
// By default candidate chains stop immediately on content-policy refusal instead of replaying declined input.
func (c CheckedCall) WithContinueOnRefusal() CheckedCall {
	c.continueOnRefusal = true
	return c
}

// CheckModelCall holds model.complete's params to their rules, before anything is resolved or sent.
func CheckModelCall(p assistantwire.ModelCompleteParams) (CheckedCall, error) {
	if len(p.Messages) == 0 {
		return CheckedCall{}, invalidModelParams("messages are required")
	}
	turns := make([]ai.Message, 0, len(p.Messages)+2)
	var messageParts [][]ai.ContentPart
	totalImages := 0
	totalImageBytes := 0
	hasImages := false
	for i, m := range p.Messages {
		if m.Role != ai.RoleUser && m.Role != ai.RoleAssistant {
			return CheckedCall{}, invalidModelParams("messages[%d].role must be user or assistant", i)
		}
		if i > 0 && m.Role == p.Messages[i-1].Role {
			return CheckedCall{}, invalidModelParams("messages[%d]: user and assistant turns alternate", i)
		}
		if len(m.Parts) == 0 {
			if strings.TrimSpace(m.Content) == "" {
				return CheckedCall{}, invalidModelParams("messages[%d].content is empty", i)
			}
			turns = append(turns, ai.Message{Role: m.Role, Content: m.Content})
			continue
		}
		if len(m.Parts) > modelCallPartsMost {
			return CheckedCall{}, invalidModelParams("messages[%d].parts has at most %d entries", i, modelCallPartsMost)
		}
		var textBuf strings.Builder
		parts := make([]ai.ContentPart, 0, len(m.Parts)+1)
		if strings.TrimSpace(m.Content) != "" {
			parts = append(parts, ai.TextPart(m.Content))
			textBuf.WriteString(m.Content)
		}
		turnHasImage := false
		for j, part := range m.Parts {
			switch part.Type {
			case assistantwire.ModelContentPartText:
				if strings.TrimSpace(part.Text) == "" {
					return CheckedCall{}, invalidModelParams("messages[%d].parts[%d].text is empty", i, j)
				}
				if part.MimeType != "" || part.ImageBase64 != "" {
					return CheckedCall{}, invalidModelParams("messages[%d].parts[%d]: text part cannot carry image fields", i, j)
				}
				parts = append(parts, ai.TextPart(part.Text))
				if textBuf.Len() > 0 {
					textBuf.WriteByte('\n')
				}
				textBuf.WriteString(part.Text)
			case assistantwire.ModelContentPartImage:
				if m.Role != ai.RoleUser {
					return CheckedCall{}, invalidModelParams("messages[%d].parts[%d]: image parts are allowed only on user turns", i, j)
				}
				if part.Text != "" {
					return CheckedCall{}, invalidModelParams("messages[%d].parts[%d]: image part cannot carry text", i, j)
				}
				if !validModelImageMIME(part.MimeType) {
					return CheckedCall{}, invalidModelParams("messages[%d].parts[%d].mime_type must be image/jpeg, image/png, image/webp, or image/gif", i, j)
				}
				b64 := strings.TrimSpace(part.ImageBase64)
				if b64 == "" {
					return CheckedCall{}, invalidModelParams("messages[%d].parts[%d].image_base64 is empty", i, j)
				}
				maxB64Len := base64.StdEncoding.EncodedLen(modelCallImageBytesMost) + 4
				if len(b64) > maxB64Len {
					return CheckedCall{}, invalidModelParams("messages[%d].parts[%d].image_base64 exceeds %d byte decoded limit", i, j, modelCallImageBytesMost)
				}
				rawImg, err := base64.StdEncoding.DecodeString(b64)
				if err != nil || len(rawImg) == 0 {
					return CheckedCall{}, invalidModelParams("messages[%d].parts[%d].image_base64 is not valid base64", i, j)
				}
				if len(rawImg) > modelCallImageBytesMost {
					return CheckedCall{}, invalidModelParams("messages[%d].parts[%d] image exceeds %d bytes", i, j, modelCallImageBytesMost)
				}
				if !matchModelImageMagic(part.MimeType, rawImg) {
					return CheckedCall{}, invalidModelParams("messages[%d].parts[%d] image bytes do not match mime_type %s", i, j, part.MimeType)
				}
				totalImages++
				if totalImages > modelCallImagesMost {
					return CheckedCall{}, invalidModelParams("at most %d images per request", modelCallImagesMost)
				}
				totalImageBytes += len(rawImg)
				if totalImageBytes > modelCallTotalImageBytesMost {
					return CheckedCall{}, invalidModelParams("total decoded image bytes exceed %d", modelCallTotalImageBytesMost)
				}
				parts = append(parts, ai.ImagePart(string(part.MimeType), base64.StdEncoding.EncodeToString(rawImg)))
				turnHasImage = true
				hasImages = true
			default:
				return CheckedCall{}, invalidModelParams("messages[%d].parts[%d].type must be text or image", i, j)
			}
		}
		if len(parts) == 0 {
			return CheckedCall{}, invalidModelParams("messages[%d] has no content", i)
		}
		turns = append(turns, ai.Message{Role: m.Role, Content: textBuf.String()})
		if turnHasImage {
			if messageParts == nil {
				messageParts = make([][]ai.ContentPart, len(p.Messages))
			}
			messageParts[i] = parts
		}
	}
	if p.Messages[0].Role != ai.RoleUser || p.Messages[len(p.Messages)-1].Role != ai.RoleUser {
		return CheckedCall{}, invalidModelParams("messages start and end with the user's")
	}
	switch {
	case p.MaxTokens == 0:
		p.MaxTokens = modelCallMaxTokens
	case p.MaxTokens < 1 || p.MaxTokens > ModelCallTokensLimit:
		return CheckedCall{}, invalidModelParams("max_tokens is 1 to %d", ModelCallTokensLimit)
	}
	timeout := modelCallTimeout
	switch {
	case p.TimeoutSeconds == 0:
	case p.TimeoutSeconds < 1 || time.Duration(p.TimeoutSeconds)*time.Second > modelCallTimeoutMost:
		return CheckedCall{}, invalidModelParams("timeout_seconds is 1 to %d", int(modelCallTimeoutMost/time.Second))
	default:
		timeout = time.Duration(p.TimeoutSeconds) * time.Second
	}
	// The schema contracts temperature to [0, 2]. Reject the values that cannot
	// be represented as a bounded sampling parameter (including NaN/Inf, which
	// JSON cannot carry but in-process callers may pass); the ai layer still owns
	// per-protocol ranges and thinking compatibility for values inside [0, 2].
	if p.Temperature != nil {
		temperature := *p.Temperature
		if math.IsNaN(temperature) || math.IsInf(temperature, 0) || temperature < 0 || temperature > 2 {
			return CheckedCall{}, invalidModelParams("temperature must be a finite number from 0 to 2")
		}
	}
	if len(p.Label) > modelCallLabelMost {
		return CheckedCall{}, invalidModelParams("label is at most %d bytes", modelCallLabelMost)
	}
	candidates, err := checkModelCandidates(p)
	if err != nil {
		return CheckedCall{}, err
	}
	c := CheckedCall{P: p, candidates: candidates, system: p.System, Turns: turns, messageParts: messageParts, hasImages: hasImages, Timeout: timeout}
	if len(p.JSONSchema) > 0 && string(p.JSONSchema) != "null" {
		if len(p.JSONSchema) > modelCallSchemaMost {
			return CheckedCall{}, invalidModelParams("json_schema is at most %d bytes", modelCallSchemaMost)
		}
		if c.schema, err = compileSchema(p.JSONSchema); err != nil {
			return CheckedCall{}, invalidModelParams("%v", err)
		}
		var indented bytes.Buffer
		_ = json.Indent(&indented, p.JSONSchema, "", "  ")
		c.system = prompts.RenderJSONSchema(prompts.JSONSchema{System: p.System, Schema: indented.String()})
	}
	return c, nil
}

// RunModelCall makes c on purpose's model: with a schema, a reply that does not match it is asked for once more
// with what did not match. who names the caller in the log line, what in the error when nothing can be called.
// With a request list or the user's own candidates it tries them in order
// instead (model_candidates.go).
func (s *Component) RunModelCall(ctx context.Context, purpose, who, what string, c CheckedCall) (assistantwire.ModelCompleteResult, error) {
	ctx = spendcap.WithCaller(ctx, assistantwire.SpendingCapCallerExtension, "extension:"+cmp.Or(who, purpose))
	if chain := s.modelCandidates(ctx, purpose, c.candidates); chain != nil {
		return s.runCandidates(ctx, purpose, who, c, chain)
	}
	var (
		client *ai.Client
		config ai.Config
		err    error
	)
	if c.hasImages {
		client, config, err = s.resolvePurposeClientForImages(ctx, purpose, "")
		if err != nil {
			var re *rpc.Error
			if errors.As(err, &re) && re.Code == assistantwire.CodeImageInputUnsupported {
				s.host.Logf("assistant: %s model call%s on %s: image input unsupported", who, labelPart(c.P.Label), cmp.Or(config.Model, config.RunLauncher))
				return assistantwire.ModelCompleteResult{}, re
			}
			return assistantwire.ModelCompleteResult{}, &rpc.Error{Code: assistantwire.CodeModelUnavailable, Message: i18n.Localize(err, s.host.Lang(ctx))}
		}
	} else {
		client, config, err = s.ResolvePurposeClient(ctx, purpose, "")
		if err != nil {
			return assistantwire.ModelCompleteResult{}, &rpc.Error{Code: assistantwire.CodeModelUnavailable, Message: i18n.Localize(err, s.host.Lang(ctx))}
		}
	}
	if !config.Configured() {
		return assistantwire.ModelCompleteResult{}, &rpc.Error{Code: assistantwire.CodeModelUnavailable, Message: "model.complete: nothing to call for " + what + "; pick a model for it in Settings › Model configuration"}
	}
	var usage assistantwire.ModelUsage
	started := time.Now()
	out, outcome, err := s.attemptModel(ctx, client, c, ai.Request{}, c.Timeout, &usage)
	s.host.Logf("assistant: %s model call%s on %s: %s in %s, %d request(s), %d input + %d output tokens (cache read %d, written %d)",
		who, labelPart(c.P.Label), config.Model, outcome, time.Since(started).Round(time.Millisecond), usage.Requests,
		usage.InputTokens, usage.OutputTokens, usage.CacheReadInputTokens, usage.CacheCreationInputTokens)
	return out, err
}

// attemptModel makes c once on client within timeout, adding what it spends to usage: the answer, or the coded
// error (*rpc.Error) model.complete returns; outcome is what the log line says (done, failed, refused, invalid output).
func (s *Component) attemptModel(ctx context.Context, client *ai.Client, c CheckedCall, req ai.Request, timeout time.Duration, usage *assistantwire.ModelUsage) (assistantwire.ModelCompleteResult, string, error) {
	p := c.P
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req.CacheSystem = p.CacheSystem
	req.System, req.Messages, req.MessageParts, req.MaxTokens = c.system, c.Turns, c.messageParts, p.MaxTokens
	// Forward the optional sampling temperature as-is. The ai layer owns the
	// per-protocol range and thinking-compatibility filtering, so an out-of-range
	// or incompatible value is omitted there rather than rejected or forced.
	req.Temperature = p.Temperature
	add := func(u ai.Usage) {
		usage.InputTokens += u.InputTokens
		usage.OutputTokens += u.OutputTokens
		usage.CacheReadInputTokens += u.CacheReadInputTokens
		usage.CacheCreationInputTokens += u.CacheCreationInputTokens
		usage.Requests++
	}
	var reply ai.Reply
	var value any
	var err error
	for attempt := 0; ; attempt++ {
		reply, err = client.Chat(cctx, req)
		if err != nil {
			var refusal *ai.RefusalError
			if errors.As(err, &refusal) || errors.Is(err, ai.ErrRefused) { // the declined call still spent tokens: its usage goes back with the code
				stopReason := "refusal"
				if refusal != nil && refusal.StopReason != "" {
					stopReason = refusal.StopReason
				}
				add(reply.Usage)
				data, _ := json.Marshal(assistantwire.ModelRefusal{StopReason: stopReason, Usage: *usage})
				return assistantwire.ModelCompleteResult{}, "refused (" + stopReason + ")",
					&rpc.Error{Code: assistantwire.CodeModelRefused, Message: "model.complete: " + err.Error(), Data: data}
			}
			if ai.IsImageInputUnsupported(err) {
				return assistantwire.ModelCompleteResult{}, "image input unsupported",
					imageInputUnsupportedError(cmp.Or(client.Config().Model, ""), "upstream_rejected_image_input")
			}
			return assistantwire.ModelCompleteResult{}, "failed", ModelCallError(cctx, s.RequestCtxLang(cctx), err)
		}
		add(reply.Usage)
		if c.schema == nil {
			break
		}
		problem := ""
		if value, err = decodeReply(reply.Text); err != nil {
			problem = err.Error()
		} else {
			problem = validateSchema(c.schema, c.schema, value, "$", 0)
		}
		if problem == "" {
			break
		}
		if reply.Truncated {
			problem += " (the reply was cut off at max_tokens)"
		}
		if attempt > 0 {
			data, _ := json.Marshal(assistantwire.ModelInvalidOutput{Problem: problem, Text: reply.Text, Usage: *usage})
			return assistantwire.ModelCompleteResult{}, "invalid output",
				&rpc.Error{Code: assistantwire.CodeInvalidOutput, Message: "model.complete: the reply does not match json_schema: " + problem, Data: data}
		}
		if reply.Truncated {
			req.MaxTokens = truncatedRetryMaxTokens(req.MaxTokens)
		}
		req.Messages = append(req.Messages, ai.Message{Role: ai.RoleAssistant, Content: cmpOr(reply.Text, "(empty)")},
			ai.Message{Role: ai.RoleUser, Content: prompts.RenderJSONSchemaRetry(problem)})
	}
	out := assistantwire.ModelCompleteResult{Text: reply.Text, Model: reply.Model, StopReason: "end_turn", Usage: *usage}
	if reply.Truncated {
		out.StopReason = "max_tokens"
	}
	if c.schema != nil {
		out.JSON, _ = json.Marshal(value)
	}
	return out, "done", nil
}

// truncatedRetryMaxTokens widens the output budget for a json_schema retry after a max_tokens truncation:
// at least modelCallMaxTokens and double the previous limit, capped at modelCallTokensLimit.
func truncatedRetryMaxTokens(current int) int {
	return min(ModelCallTokensLimit, max(current*2, modelCallMaxTokens))
}

func labelPart(label string) string {
	if label == "" {
		return ""
	}
	return " (" + label + ")"
}

func cmpOr(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

// directCallFailureExplanation is the plain-language cause shared by manager model calls and saved direct-API checks.
// The caller appends the upstream's original detail; an unclassified error keeps its established message.
func directCallFailureExplanation(l i18n.Lang, err error) string {
	switch {
	case ai.IsModelUnavailable(err):
		return pt(l, "status_model_not_found")
	case ai.IsContextTooLong(err):
		return pt(l, "context_too_long")
	default:
		return ""
	}
}

// ModelCallError codes a failed request for the extension: held connection, nothing set up, out of time, or the
// upstream's failure. l is the manager request's language, or the user's language for a background call. A declined
// request (ai.RefusalError) is model_refused, coded by the caller with its usage.
func ModelCallError(ctx context.Context, l i18n.Lang, err error) error {
	var paused *ai.PausedError
	switch {
	case spendcap.IsExceeded(err):
		return &rpc.Error{Code: assistantwire.CodeSpendingCapExceeded, Message: "model.complete: " + err.Error()}
	case errors.As(err, &paused):
		data, _ := json.Marshal(assistantwire.ModelPause{Reason: paused.Reason, Until: paused.Until.UTC().Format(time.RFC3339)})
		return &rpc.Error{Code: assistantwire.CodeModelPaused, Message: "model.complete: " + paused.Text(), Data: data}
	case ai.IsNotConfigured(err):
		return &rpc.Error{Code: assistantwire.CodeModelUnavailable, Message: "model.complete: " + err.Error()}
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return &rpc.Error{Code: assistantwire.CodeModelTimeout, Message: "model.complete: timed out"}
	}
	if explanation := directCallFailureExplanation(l, err); explanation != "" {
		return &rpc.Error{Code: assistantwire.CodeModelFailed, Message: "model.complete: " + explanation + ": " + err.Error()}
	}
	return &rpc.Error{Code: assistantwire.CodeModelFailed, Message: "model.complete: " + err.Error()}
}

func validModelImageMIME(mime assistantwire.ModelImageMimeType) bool {
	switch mime {
	case assistantwire.ModelImageMIMEJPEG, assistantwire.ModelImageMIMEPNG,
		assistantwire.ModelImageMIMEWebP, assistantwire.ModelImageMIMEGIF:
		return true
	default:
		return false
	}
}

func matchModelImageMagic(mime assistantwire.ModelImageMimeType, data []byte) bool {
	switch mime {
	case assistantwire.ModelImageMIMEJPEG:
		return len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF
	case assistantwire.ModelImageMIMEPNG:
		return len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A})
	case assistantwire.ModelImageMIMEGIF:
		return len(data) >= 6 && (bytes.Equal(data[:6], []byte("GIF87a")) || bytes.Equal(data[:6], []byte("GIF89a")))
	case assistantwire.ModelImageMIMEWebP:
		return len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP"))
	default:
		return false
	}
}

// modelImageInputSupport looks up the provider model metadata's explicit image_input capability flag.
// Returns nil when unknown (provider has no metadata or model leaves image_input unset).
func (s *Component) modelImageInputSupport(ctx context.Context, providerID, modelID string) *bool {
	name, ok := strings.CutPrefix(providerID, "launcher.")
	if !ok || strings.TrimSpace(modelID) == "" {
		return nil
	}
	for _, l := range s.StoredLaunchers(ctx) {
		if l.Name != name {
			continue
		}
		for _, m := range l.Models {
			if m.ID == modelID {
				return m.ImageInput
			}
		}
		if resolved, err := resolveAPITierAlias(l, modelID); err == nil && resolved != "" && resolved != modelID {
			for _, m := range l.Models {
				if m.ID == resolved {
					return m.ImageInput
				}
			}
		}
		break
	}
	return nil
}

func imageInputUnsupportedError(model, reason string) error {
	label := cmp.Or(strings.TrimSpace(model), "selected model")
	data, _ := json.Marshal(assistantwire.ModelImageInputUnsupported{Model: model, Reason: reason})
	return &rpc.Error{
		Code:    assistantwire.CodeImageInputUnsupported,
		Message: fmt.Sprintf("model.complete: model %s does not support image input", label),
		Data:    data,
	}
}

// checkModelImageSupport rejects multimodal image requests before contacting an upstream when the target is known not
// to accept images (either provider metadata explicitly sets image_input=false or execution uses headless CLI model.run).
func (s *Component) checkModelImageSupport(ctx context.Context, providerID string, config ai.Config, hasImages bool) error {
	if !hasImages {
		return nil
	}
	if config.RunLauncher != "" {
		return imageInputUnsupportedError(cmp.Or(config.Model, config.RunLauncher), "launcher_cli_no_image_input")
	}
	if config.ModelNoImageInput {
		return imageInputUnsupportedError(config.Model, "model_metadata_image_input_false")
	}
	if support := s.modelImageInputSupport(ctx, providerID, config.Model); support != nil && !*support {
		return imageInputUnsupportedError(config.Model, "model_metadata_image_input_false")
	}
	return nil
}
