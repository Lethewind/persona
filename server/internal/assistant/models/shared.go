package models

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// What the models used of the root package's small helpers, here so they do not reach back for them. Each is a copy
// of the root's (named after it), which keeps its own.

// writeBodyErr answers a body decodeBody could not use: 413 (proto.CodeTooLarge) when err is over the limit, else 400
// with bad (the caller's own message, or err itself). The root's body.go.
func writeBodyErr(w http.ResponseWriter, err, bad error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		apierr.WriteCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge, fmt.Errorf("request body is larger than %d bytes", tooLarge.Limit))
		return
	}
	apierr.Write(w, http.StatusBadRequest, bad)
}

// decodeBody decodes the request's JSON body into v, reading at most limit bytes: a larger body stops the read with an
// *http.MaxBytesError (as the hub's decodeJSONBody). The root's body.go.
func decodeBody(w http.ResponseWriter, r *http.Request, v any, limit int64) error {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(v)
}

// roleExtension is an extension's token. The root's handler.go.
const roleExtension = "extension"

// until is t from now in words, for a log line (the root's schedule.go).
func until(t time.Time) string {
	d := time.Until(t).Round(time.Minute)
	switch {
	case d < time.Hour:
		return fmt.Sprintf("in %d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("in %.1f h", d.Hours())
	}
	return fmt.Sprintf("in %d days", int(d.Hours()/24))
}

var sessionIDRe = lazyre.New(`^[A-Za-z0-9._-]{1,128}$`)

// validSessionID: id is a session id a request may name (the root's conversations.go).
func validSessionID(id string) bool { return sessionIDRe.MatchString(id) }

// PreservePermissionMode runs fn against an existing conversation's send params without letting a purpose's
// configured permission_mode be injected into or overwrite the session's active permission mode. The root's start.go.
func PreservePermissionMode(p map[string]any, fn func() error) error {
	prevMode, hadMode := p["permission_mode"]
	if err := fn(); err != nil {
		return err
	}
	if hadMode {
		p["permission_mode"] = prevMode
	} else {
		delete(p, "permission_mode")
	}
	return nil
}

// rateLimited: a turn error that says the requests came too fast or used up a limit (the root's fleet.go).
var rateLimited = lazyre.New(`(?i)\b429\b|rate[ _-]?limit|too many requests|usage limit`)

// ModelPaused: the model's connection is held; quota: its quota is used up (rather than busy). The root's inbox_hub.go.
func ModelPaused(err error) (paused, quota bool) {
	var p *ai.PausedError
	if !errors.As(err, &p) {
		return false, false
	}
	return true, p.Reason == ai.ReasonQuota
}
