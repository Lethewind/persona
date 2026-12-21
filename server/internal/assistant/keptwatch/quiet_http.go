package keptwatch

import (
	"cmp"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	QuietMessageTextMost  = 4000 // runes, matching extEventBodyMost
	QuietMessageTitleMost = 100  // runes, matching extEventNameMost
)

var quietIdempotencyRe = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$`)

func ValidateQuietMessageInput(rawTargetID string, in assistantwire.QuietMessageRequest, validSession func(string) bool, canonical func(string) string) (targetID, text, fromTitle, idempotencyKey, fromMachine, fromSession string, qerr *QuietMessageError) {
	text = Text(in.Text)
	if text == "" {
		return "", "", "", "", "", "", NewQuietMessageError(http.StatusBadRequest, "invalid_params", "text is required", 0)
	}
	if utf8.RuneCountInString(text) > QuietMessageTextMost {
		return "", "", "", "", "", "", NewQuietMessageError(http.StatusBadRequest, "invalid_params", "text exceeds 4000 characters", 0)
	}
	fromTitle = Title(in.FromTitle)
	if utf8.RuneCountInString(fromTitle) > QuietMessageTitleMost {
		return "", "", "", "", "", "", NewQuietMessageError(http.StatusBadRequest, "invalid_params", "from_title exceeds 100 characters", 0)
	}
	idempotencyKey = strings.TrimSpace(in.IdempotencyKey)
	if idempotencyKey != "" && !quietIdempotencyRe.MatchString(idempotencyKey) {
		return "", "", "", "", "", "", NewQuietMessageError(http.StatusBadRequest, "invalid_params", "idempotency_key must be 1..128 characters of [A-Za-z0-9_.:/-] starting with an alphanumeric character", 0)
	}
	if in.FromSession != nil {
		fm := strings.TrimSpace(in.FromSession.MachineID.String())
		fs := strings.TrimSpace(in.FromSession.SessionID.String())
		if (fm == "") != (fs == "") {
			return "", "", "", "", "", "", NewQuietMessageError(http.StatusBadRequest, "invalid_params", "from_session.machine_id and from_session.session_id must be supplied together", 0)
		}
		if fm != "" {
			if !validSession(fm) || !validSession(fs) {
				return "", "", "", "", "", "", NewQuietMessageError(http.StatusBadRequest, "invalid_params", "from_session.machine_id or from_session.session_id is invalid", 0)
			}
			fromMachine = canonical(fm)
			fromSession = fs
		}
	}
	targetID = strings.TrimSpace(rawTargetID)
	if targetID == "" {
		return "", "", "", "", "", "", NewQuietMessageError(http.StatusBadRequest, "invalid_params", "conversation id is required", 0)
	}
	return targetID, text, fromTitle, idempotencyKey, fromMachine, fromSession, nil
}

func QuietSendToMessageRequest(in assistantwire.QuietSendRequest) assistantwire.QuietMessageRequest {
	req := assistantwire.QuietMessageRequest{
		Text:           in.Text,
		FromTitle:      in.FromTitle,
		IdempotencyKey: in.IdempotencyKey,
	}
	if in.FromMachineID != "" || in.FromSessionID != "" {
		req.FromSession = &assistantwire.QuietMessageFromSession{
			MachineID: in.FromMachineID,
			SessionID: in.FromSessionID,
		}
	}
	return req
}

func QuietReceipt(targetID string, qCount int, expAt time.Time, dedup bool) assistantwire.QuietMessageReceipt {
	return assistantwire.QuietMessageReceipt{
		Kept:           true,
		Deduplicated:   dedup,
		ConversationID: wireids.ConversationID(targetID),
		QueuedCount:    qCount,
		ExpiresAt:      Expiry(expAt),
	}
}

type QuietCaller struct {
	rateKey      string
	defaultFrom  string
	defaultTitle string
	scoped       bool
	isExtension  bool
}

type QuietMessageError struct {
	status     int
	code       string
	message    string
	retryAfter int
}

func (e *QuietMessageError) Error() string { return e.message }

func AuthorizeQuietMessageHTTP(r *http.Request) (QuietCaller, *QuietMessageError) {
	role := r.Header.Get(assistantwire.RoleHeader)
	extID := strings.TrimSpace(r.Header.Get(assistantwire.ExtensionHeader))
	devID := strings.TrimSpace(r.Header.Get(assistantwire.DeviceIDHeader))
	devName := strings.TrimSpace(r.Header.Get(assistantwire.DeviceNameHeader))

	switch {
	case (role == "" || role == "full") && extID == "":
		return QuietCaller{
			rateKey:      "api:" + cmp.Or(devID, "master"),
			defaultFrom:  "external:api",
			defaultTitle: "External",
		}, nil
	case role == "extension" && extID != "":
		return QuietCaller{
			rateKey:      "ext:" + extID,
			defaultFrom:  "external:ext:" + extID,
			defaultTitle: cmp.Or(devName, extID),
			scoped:       true,
			isExtension:  true,
		}, nil
	case role == "scoped" && extID == "":
		return QuietCaller{
			rateKey:      "scoped:" + cmp.Or(devID, devName, "device"),
			defaultFrom:  "external:api",
			defaultTitle: cmp.Or(devName, "External"),
			scoped:       true,
		}, nil
	case role == "answer" || role == "readonly":
		return QuietCaller{}, &QuietMessageError{
			status:  http.StatusForbidden,
			code:    "full_access_required",
			message: "full access or conversations.quiet_write scope is required to post quiet messages",
		}
	default:
		return QuietCaller{}, &QuietMessageError{
			status:  http.StatusForbidden,
			code:    "permission_denied",
			message: "this credential cannot post quiet messages",
		}
	}
}

func WriteQuietMessageError(w http.ResponseWriter, qerr *QuietMessageError) {
	if qerr.retryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(qerr.retryAfter))
	}
	body := apierr.CodeBody(w, qerr.status, qerr.code, errors.New(qerr.message))
	if qerr.retryAfter > 0 {
		body["retry_after"] = qerr.retryAfter
	}
	apierr.WriteBody(w, qerr.status, body)
}

func QuietSendNodeReply(res assistantwire.QuietMessageReceipt, qerr *QuietMessageError) assistantwire.QuietSendReply {
	if qerr == nil {
		return assistantwire.QuietSendReply{
			Status:         assistantwire.QuietSendOK,
			Kept:           res.Kept,
			Deduplicated:   res.Deduplicated,
			ConversationID: res.ConversationID,
			QueuedCount:    res.QueuedCount,
			ExpiresAt:      res.ExpiresAt,
		}
	}
	status := assistantwire.QuietSendUnavailable
	switch qerr.status {
	case http.StatusBadRequest:
		status = assistantwire.QuietSendInvalid
	case http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusTooManyRequests:
		status = assistantwire.QuietSendFailed
	}
	return assistantwire.QuietSendReply{
		Status:     status,
		Code:       qerr.code,
		Reason:     qerr.message,
		RetryAfter: qerr.retryAfter,
	}
}

func (c QuietCaller) RateKey() string { return c.rateKey }

func (c QuietCaller) DefaultFrom() string { return c.defaultFrom }

func (c QuietCaller) DefaultTitle() string { return c.defaultTitle }

func (c QuietCaller) Scoped() bool { return c.scoped }

func (c QuietCaller) IsExtension() bool { return c.isExtension }

func NewQuietMessageError(status int, code, message string, retryAfter int) *QuietMessageError {
	return &QuietMessageError{status: status, code: code, message: message, retryAfter: retryAfter}
}

func NodeQuietCaller(rateKey, from string) QuietCaller {
	return QuietCaller{rateKey: rateKey, defaultFrom: from, defaultTitle: "External"}
}
