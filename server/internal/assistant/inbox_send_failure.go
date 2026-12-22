package assistant

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/cliwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// inboxSendFailure is the root rendering view of one coded send failure. The table
// and classification live in inboxsend; this type keeps the HTTP layer's field names.
type inboxSendFailure = inboxsend.Failure

// inboxSendFailures is the shared typed table (see inboxsend.Failures).
var inboxSendFailures = inboxsend.Failures

// inboxSendSentinels maps the root refusal errors to the shared classifier.
var inboxSendSentinels = inboxsend.NewSentinels(errCannotReply, errReplyTargetChanged, outboundvoice.ErrApprovedTextMismatch)

// writeInboxSendError writes err, the failure of a reply's send for item id (what: "reply", "suggestion"), when it
// is one this code words: in doubt (delivered unknown, never retryable), or a coded reason nothing went out. The
// log gets the item, the code and the request's id, never the error's words. False: err is none of them.
func (s *Service) writeInboxSendError(w http.ResponseWriter, r *http.Request, what, id string, err error, items ...InboxItem) bool {
	l := i18n.OfWriter(w)
	withItem := func(body map[string]any) map[string]any {
		if len(items) > 0 && items[0].ID != "" {
			body["item"] = items[0]
		}
		return body
	}
	if inboxsend.Doubt(err) {
		// It may have gone out: the apps say so (delivered unknown); the same reply again is not sent twice. The
		// sentence is ours: an older manager's in-doubt message carried the source's own error.
		s.logf("inbox: %s of %s may have gone out: %s (request %s)", what, id, assistantwire.CodeAssistantInDoubt, inboxRequestID(w, r))
		apierr.WriteBody(w, http.StatusBadGateway, withItem(map[string]any{"code": assistantwire.CodeAssistantInDoubt,
			"error": i18n.T(l, "rpc-errors.in_doubt"), "delivered": "unknown", "retryable": false}))
		return true
	}
	code := inboxsend.CodeOf(err, inboxSendSentinels)
	f, ok := inboxSendFailures[code]
	if !ok {
		if err != nil {
			s.logf("inbox: %s of %s failed: %T (request %s)", what, id, err, inboxRequestID(w, r))
		}
		return false
	}
	s.logf("inbox: %s of %s not sent: %s (request %s)", what, id, code, inboxRequestID(w, r))
	body := map[string]any{"code": code, "error": i18n.T(l, f.Key()), "retryable": f.Retryable(), "delivered": "none"}
	var re *rpc.Error
	if errors.As(err, &re) && len(re.Data) > 0 {
		var data struct {
			RetryAfter  int             `json:"retry_after"`
			SourceError json.RawMessage `json:"source_error"`
		}
		if json.Unmarshal(re.Data, &data) == nil {
			if data.RetryAfter > 0 {
				body["retry_after"] = data.RetryAfter
				w.Header().Set("Retry-After", strconv.Itoa(data.RetryAfter))
			}
			// Never trust a connector's reason or free-form message, even inside Data.
			envelope, _ := json.Marshal(map[string]json.RawMessage{"error": data.SourceError})
			if diagnostic := cliwire.ParseDiagnostic(envelope); diagnostic != nil {
				reason := i18n.T(l, f.Key())
				if code == assistantwire.CodeInboxSendFailed {
					reason = i18n.T(l, diagnostic.ReasonKey())
				}
				diagnostic.Reason = reason
				body["source_error"] = diagnostic
				body["error"] = reason
				if diagnostic.Code != "" {
					body["error"] = i18n.T(l, "inbox-errors.source_error_code", i18n.Args{"reason": reason, "code": diagnostic.Code})
				}
			}
		}
	}
	apierr.WriteBody(w, f.Status(), withItem(body))
	return true
}

// inboxRequestID is the request's id as the hub logs it (X-Request-Id, from the app's X-Client-Request-Id), for the
// log line that says why it failed; "-" when there is none. Only an id's characters are taken.
func inboxRequestID(w http.ResponseWriter, r *http.Request) string {
	id := w.Header().Get("X-Request-Id")
	if id == "" {
		id = r.Header.Get("X-Client-Request-Id")
	}
	if n := len(id); n < 4 || n > 64 || strings.Trim(id, "0123456789abcdefABCDEF-") != "" {
		return "-"
	}
	return id
}
