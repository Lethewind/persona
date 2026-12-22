package weeklyreview

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	settingsBodyMax = 8 << 10
	pickBodyMax     = 1 << 10
)

var errInvalidSettings = errors.New("bad_request")
var errSettingsMoved = errors.New("settings moved")
var weekPattern = regexp.MustCompile(`^[0-9]{4}-W[0-9]{2}$`)

func allowedCaller(req *http.Request) bool {
	roles := req.Header.Values(wire.HeaderRole)
	if len(roles) != 1 || len(req.Header.Values("X-Persona-Extension")) != 0 || len(req.Header.Values("X-Persona-Device")) > 1 {
		return false
	}
	device := strings.TrimSpace(req.Header.Get("X-Persona-Device"))
	if strings.HasPrefix(device, "extension:") || strings.Contains(device, ",") {
		return false
	}
	role := strings.TrimSpace(roles[0])
	return role == "full" || role == "answer" && (req.Method == http.MethodGet || req.Method == http.MethodHead)
}

func validWeek(id string) bool {
	if !weekPattern.MatchString(id) {
		return false
	}
	year, _ := strconv.Atoi(id[:4])
	week, _ := strconv.Atoi(id[6:])
	_, last := time.Date(year, time.December, 28, 0, 0, 0, 0, time.UTC).ISOWeek()
	return year > 0 && week >= 1 && week <= last
}

type httpFailure struct {
	Error     string `json:"error"`
	Code      string `json:"code"`
	Retryable *bool  `json:"retryable,omitempty"`
	Delivered string `json:"delivered,omitempty"`
}

func writeJSON(out http.ResponseWriter, status int, value any) {
	out.Header().Set("Content-Type", "application/json; charset=utf-8")
	out.WriteHeader(status)
	_ = json.NewEncoder(out).Encode(value)
}

func failure(out http.ResponseWriter, req *http.Request, status int, key string) {
	code := map[int]string{400: "bad_request", 403: "forbidden", 404: "not_found", 409: "conflict", 413: "too_large", 503: "internal"}[status]
	body := httpFailure{Error: textFor(language(req.Header.Get("Accept-Language")), key), Code: code}
	if status == 400 || status == 403 || status == 404 {
		body.Retryable = new(bool)
	}
	if status == 403 {
		body.Delivered = "none"
	}
	writeJSON(out, status, body)
}

func problem(err error) (int, string) {
	switch {
	case errors.Is(err, errReviewNotFound):
		return 404, "not_found"
	case errors.Is(err, errInvalidSettings), errors.Is(err, errPickInvalid), rpcCode(err) == "invalid_params":
		return 400, "bad_request"
	case rpcCode(err) == "permission_denied":
		return 403, "forbidden"
	case rpcCode(err) == "appointment_conflict", rpcCode(err) == "quiet_hours":
		return 409, "meeting_slot_gone"
	case errors.Is(err, errSettingsMoved), rpcCode(err) == "storage_conflict":
		return 409, "conflict"
	case errors.Is(err, errCallUnavailable):
		return 503, "call_unavailable"
	}
	for _, conflict := range []error{errPending, errMeetingNotReady, errSlotGone, errNotBooked, errCallOn, errCallQuiet} {
		if errors.Is(err, conflict) {
			return 409, conflict.Error()
		}
	}
	return 503, "unavailable"
}

func respond(out http.ResponseWriter, req *http.Request, status int, value any, err error) {
	if err != nil {
		status, key := problem(err)
		failure(out, req, status, key)
		return
	}
	writeJSON(out, status, value)
}

func bodyBytes(out http.ResponseWriter, req *http.Request, limit int64) ([]byte, bool) {
	raw, err := io.ReadAll(http.MaxBytesReader(out, req.Body, limit))
	if err == nil {
		return raw, true
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		failure(out, req, 413, "too_large")
	} else {
		failure(out, req, 400, "bad_request")
	}
	return nil, false
}

func (svc *service) listRoute(out http.ResponseWriter, req *http.Request) {
	index, _, err := svc.list(req.Context())
	respond(out, req, 200, index, err)
}

func (svc *service) getRoute(out http.ResponseWriter, req *http.Request) {
	id := req.PathValue("id")
	if !validWeek(id) {
		failure(out, req, 404, "not_found")
		return
	}
	review, err := svc.current(req.Context()).detail(req.Context(), weekID(id))
	respond(out, req, 200, review, err)
}

func (svc *service) startRoute(out http.ResponseWriter, req *http.Request) {
	review, err := svc.current(req.Context()).begin(req.Context(), svc.now(), false)
	respond(out, req, 202, review, err)
}

func (svc *service) meetingRoute(out http.ResponseWriter, req *http.Request) {
	id := req.PathValue("id")
	if !validWeek(id) {
		failure(out, req, 404, "not_found")
		return
	}
	raw, ok := bodyBytes(out, req, pickBodyMax)
	if !ok {
		return
	}
	var pick reviewMeetingPick
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&pick) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		failure(out, req, 400, "bad_request")
		return
	}
	review, err := svc.current(req.Context()).pick(req.Context(), weekID(id), pick)
	respond(out, req, 200, review, err)
}

func (svc *service) settingsRoute(out http.ResponseWriter, req *http.Request) {
	settings, _, err := svc.settings(req.Context())
	respond(out, req, 200, settings, err)
}

func (svc *service) putSettingsRoute(out http.ResponseWriter, req *http.Request) {
	raw, ok := bodyBytes(out, req, settingsBodyMax)
	if !ok {
		return
	}
	settings, err := svc.writeSettings(req.Context(), raw, req.Header.Get("If-Match"))
	respond(out, req, 200, settings, err)
}

func (svc *service) previewSettingsRoute(out http.ResponseWriter, req *http.Request) {
	raw, ok := bodyBytes(out, req, settingsBodyMax)
	if !ok {
		return
	}
	before, revision, err := svc.settings(req.Context())
	if err != nil {
		respond(out, req, 200, nil, err)
		return
	}
	after := defaultSettings()
	if !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		after, err = parseSettings(raw, before)
		if err != nil {
			failure(out, req, 400, "bad_request")
			return
		}
	}
	out.Header().Set("ETag", strconv.Quote(revision))
	writeJSON(out, 200, struct {
		Before reviewSettings `json:"before"`
		After  reviewSettings `json:"after"`
	}{before, after})
}
