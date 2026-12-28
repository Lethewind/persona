package inboxcontext

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type draftPublishKey struct{}

type draftPublishOpt struct {
	publish      bool
	fallbackText string
	publishedBy  string
}

// IsExtensionRequest reports whether r carries an extension token identity.
func IsExtensionRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	return r.Header.Get(assistantwire.RoleHeader) == "extension" ||
		strings.TrimSpace(r.Header.Get(assistantwire.ExtensionHeader)) != ""
}

// ExtensionID returns the calling extension's identifier when r carries an extension token, or "".
func ExtensionID(r *http.Request) string {
	if !IsExtensionRequest(r) {
		return ""
	}
	if id := strings.TrimSpace(r.Header.Get(assistantwire.ExtensionHeader)); id != "" {
		return id
	}
	return "extension"
}

// ItemMentioned reports whether an inbox item directly mentions the owner in a provider-neutral way.
// An @all-only notice without a direct @me mention is not treated as a personal mention.
func ItemMentioned(kind string, lark *assistantwire.InboxLark, doc *assistantwire.InboxDoc, moment *assistantwire.InboxMoment) bool {
	if lark != nil {
		return lark.AtMe || (lark.MentionPosition != "" && !lark.AtAll)
	}
	if doc != nil {
		return doc.Notice == "mention"
	}
	if moment != nil {
		return moment.Notice == "atInPost" || moment.Notice == "atInComment"
	}
	return kind == "mention"
}

// WithDraftPublish marks a draft request to publish a confirmable SuggestReply card on the inbox item
// (reusing the existing phone/web confirm path) even when reply-policy mirroring is off. fallbackText,
// when non-empty, is used if no instruction was given or no draft model is configured. publishedBy records
// the publishing extension id when initiated by an extension token.
func WithDraftPublish(ctx context.Context, fallbackText, publishedBy string) context.Context {
	return context.WithValue(ctx, draftPublishKey{}, draftPublishOpt{
		publish:      true,
		fallbackText: strings.TrimSpace(fallbackText),
		publishedBy:  strings.TrimSpace(publishedBy),
	})
}

// WithDraftCaller records the calling extension id on a draft request without enabling publish_suggestion,
// so an on-demand reply suggestion created under reply-policy mirroring preserves extension attribution.
func WithDraftCaller(ctx context.Context, publishedBy string) context.Context {
	publishedBy = strings.TrimSpace(publishedBy)
	if publishedBy == "" {
		return ctx
	}
	return context.WithValue(ctx, draftPublishKey{}, draftPublishOpt{
		publishedBy: publishedBy,
	})
}

// DraftPublish reports whether ctx asks to publish a confirmable reply suggestion card, any fallback text,
// and the calling extension id (empty for owner/model drafts).
func DraftPublish(ctx context.Context) (publish bool, fallbackText, publishedBy string) {
	v, ok := ctx.Value(draftPublishKey{}).(draftPublishOpt)
	if !ok {
		return false, "", ""
	}
	return v.publish, v.fallbackText, v.publishedBy
}

// DecodeDraftRequest decodes POST /api/v1/inbox/{id}/draft's JSON body.
func DecodeDraftRequest(r io.Reader) (instruction, text string, publish bool) {
	var in struct {
		Instruction       string `json:"instruction"`
		Text              string `json:"text"`
		PublishSuggestion bool   `json:"publish_suggestion"`
	}
	_ = json.NewDecoder(r).Decode(&in)
	return in.Instruction, strings.TrimSpace(in.Text), in.PublishSuggestion
}

// DraftRequestContext decodes POST /api/v1/inbox/{id}/draft's body and attaches publish-suggestion options
// or calling extension attribution to ctx.
func DraftRequestContext(ctx context.Context, r *http.Request) (context.Context, string) {
	instruction, draftText, publish := DecodeDraftRequest(r.Body)
	if publish {
		return WithDraftPublish(ctx, draftText, ExtensionID(r)), instruction
	}
	return WithDraftCaller(ctx, ExtensionID(r)), instruction
}

// WriteDraftSuccess writes POST /api/v1/inbox/{id}/draft's JSON response with an optional suggestion_version.
func WriteDraftSuccess(w http.ResponseWriter, text string, version int) {
	apierr.WriteJSON(w, struct {
		Text              string `json:"text"`
		SuggestionVersion int    `json:"suggestion_version,omitempty"`
	}{Text: text, SuggestionVersion: version})
}

// WriteDraftQuickError writes the mapped HTTP error response for POST /api/v1/inbox/{id}/draft.
func WriteDraftQuickError(w http.ResponseWriter, err error, noItem, policyDenied, stale, unconfigured, withheld, policyBlocked bool, unconfiguredErr error) {
	status, code := DraftQuickHTTPStatus(noItem, policyDenied, stale, unconfigured, withheld, policyBlocked)
	if code == assistantwire.CodeModelUnavailable {
		apierr.WriteCode(w, status, code, unconfiguredErr)
	} else if code != "" {
		apierr.WriteCode(w, status, code, err)
	} else {
		apierr.Write(w, status, err)
	}
}

// CompleteOrFallbackDraft executes model completion for on-demand drafting, or uses the caller's fallback text
// when publish_suggestion is set and either no instruction was given or no draft model is configured.
func CompleteOrFallbackDraft(ctx context.Context, trimmedInstruction string, rewrite bool, complete func() (string, error), isUnconfigured func(error) bool) (string, error) {
	publish, fallback, _ := DraftPublish(ctx)
	if publish && trimmedInstruction == "" && fallback != "" && !rewrite {
		return fallback, nil
	}
	text, err := complete()
	if err != nil && publish && fallback != "" && isUnconfigured(err) {
		return fallback, nil
	}
	return text, err
}

// WriteReplyCodedError writes the coded error payload for POST /api/v1/inbox/{id}/reply when a known reply error matches.
func WriteReplyCodedError(w http.ResponseWriter, invalidSender, senderChanged, mailTargetChanged, draftDismissed, itemDone bool) bool {
	status, code, msg, ok := ReplyCodedError(i18n.OfWriter(w), invalidSender, senderChanged, mailTargetChanged, draftDismissed, itemDone)
	if !ok {
		return false
	}
	apierr.WriteBody(w, status, map[string]any{"code": code, "error": msg, "retryable": false, "delivered": "none"})
	return true
}

// WriteSetInboxDoneError writes the mapped error for POST /api/v1/inbox/{id}/done.
func WriteSetInboxDoneError(w http.ResponseWriter, err error, noItem bool) {
	if noItem {
		apierr.Write(w, http.StatusNotFound, err)
		return
	}
	apierr.Write(w, http.StatusInternalServerError, err)
}

// WriteDocStatusError writes the mapped error for POST /api/v1/inbox/{id}/doc/status.
func WriteDocStatusError(w http.ResponseWriter, err error, noItem, noDocRow bool) {
	switch {
	case noItem:
		apierr.Write(w, http.StatusNotFound, err)
	case noDocRow:
		apierr.Write(w, http.StatusBadRequest, err)
	default:
		apierr.Write(w, http.StatusBadGateway, err)
	}
}

// WriteInboxRefreshError writes the 502 inbox_refresh_failed payload for POST /api/v1/inbox/refresh.
func WriteInboxRefreshError(w http.ResponseWriter, err error) {
	l := i18n.OfWriter(w)
	apierr.WriteBody(w, http.StatusBadGateway, map[string]any{
		"code":      assistantwire.CodeInboxRefreshFailed,
		"error":     i18n.T(l, "assistant-inbox.refresh_failed"),
		"detail":    i18n.Localize(err, l),
		"retryable": true,
	})
}

// DecodeDoneRequest decodes POST /api/v1/inbox/{id}/done's JSON body.
func DecodeDoneRequest(r io.Reader) (done, dismiss bool, err error) {
	var in struct {
		Done    bool `json:"done"`
		Dismiss bool `json:"dismiss"`
	}
	err = json.NewDecoder(r).Decode(&in)
	return in.Done, in.Dismiss, err
}

// WriteInboxScopeError writes 404 or 503 for GET /api/v1/inbox?scope=<id> lookup errors.
func WriteInboxScopeError(w http.ResponseWriter, unknown bool, notFoundCode string) {
	if unknown {
		apierr.WriteCode(w, http.StatusNotFound, notFoundCode, i18n.Err("assistant-inbox.scope_not_found"))
		return
	}
	apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxScopeUnavailable, i18n.Err("assistant-inbox.scope_unavailable"))
}

// WriteReplyFallbackError writes non-coded error responses for POST /api/v1/inbox/{id}/reply.
func WriteReplyFallbackError(w http.ResponseWriter, err error, noItem, answerOnly bool) {
	switch {
	case noItem:
		apierr.Write(w, http.StatusNotFound, err)
	case answerOnly:
		apierr.Write(w, http.StatusForbidden, err)
	default:
		apierr.Write(w, http.StatusBadGateway, err)
	}
}

// AIVisibleFilterConfig loads the live inbox visibility config and provider allow-list when aiVisible is requested,
// writing 503 on failure.
func AIVisibleFilterConfig(w http.ResponseWriter, ctx context.Context, aiVisible bool, load func(context.Context) (*assistantwire.InboxVisibilityConfig, error), providers func(*assistantwire.InboxVisibilityConfig) map[string]bool, unavailErr error) (*assistantwire.InboxVisibilityConfig, map[string]bool, bool) {
	if !aiVisible {
		return nil, nil, true
	}
	cfg, err := load(ctx)
	if err != nil {
		apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, unavailErr)
		return nil, nil, false
	}
	var allowed map[string]bool
	if providers != nil {
		allowed = providers(cfg)
	}
	return cfg, allowed, true
}
