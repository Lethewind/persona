// Package scriptnotify decodes and localizes node-originated script
// notifications (including structured dead-letter worker report alerts) for the
// hub without growing the internal/hub root package or child package count.
//
//persona:layer library
package scriptnotify

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Localizer renders the title and body of a notification for a target language.
type Localizer func(i18n.Lang) (title, body string)

// DecodeScript parses a node's "notify" RPC payload, strips extension-only
// fields, validates the fallback text, and returns a per-language localizer
// when a valid structured dead-letter descriptor is present.
func DecodeScript(params json.RawMessage, machineID, machineName string, fit func(extwire.NotifyRequest, string) string) (extwire.NotifyRequest, Localizer, error) {
	var req struct {
		extwire.NotifyRequest
		DeadLetter *nodeproto.DeadLetterNotify `json:"dead_letter,omitempty"`
	}
	if err := json.Unmarshal(params, &req); err != nil {
		return extwire.NotifyRequest{}, nil, err
	}
	in := req.NotifyRequest
	in.Actions, in.UI, in.State, in.Category = nil, "", "", ""
	in.Destination, in.OccurrenceKey = nil, ""
	if in.SessionID != "" {
		in.MachineID = wireids.MachineID(machineID)
	}
	if err := in.Validate(); err != nil {
		return extwire.NotifyRequest{}, nil, err
	}
	if dl := req.DeadLetter; dl.Valid() {
		return in, func(lang i18n.Lang) (string, string) {
			title, body := i18n.DeadLetterAlertText(lang, dl.Class, string(dl.TodoID), string(dl.ReportID))
			if in.Level == extwire.LevelTimeSensitive {
				title = "⚠️ " + title
			}
			return title, body
		}, nil
	}
	in.Body = fit(in, machineName)
	return in, nil, nil
}

// RenderFor returns a copy of in with title and body rendered in lang when
// localize is non-nil, bounded by the hub's title rune limit and byte budget.
func RenderFor(in extwire.NotifyRequest, machine string, lang i18n.Lang, localize Localizer, fit func(extwire.NotifyRequest, string) string) extwire.NotifyRequest {
	if localize == nil {
		return in
	}
	title, body := localize(lang)
	in.Title = CutRunes(strings.TrimSpace(title), extwire.NotifyTitleMost)
	in.Body = strings.TrimSpace(body)
	in.Body = fit(in, machine)
	return in
}

// FitBody cuts in.Body (ending in …) so that the marshaled payload fits within
// payloadMost bytes and extwire.NotifyBodyMost runes.
func FitBody(in extwire.NotifyRequest, machine string, payloadMost int, payload func(extwire.NotifyRequest, string, string) map[string]any) string {
	fits := func(body string) bool {
		if utf8.RuneCountInString(body) > extwire.NotifyBodyMost {
			return false
		}
		in.Body = body
		raw, _ := json.Marshal(payload(in, machine, ""))
		return len(raw) <= payloadMost
	}
	body := in.Body
	if fits(body) {
		return body
	}
	runes := []rune(body)
	lo, hi := 0, len(runes)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if fits(string(runes[:mid]) + "…") {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	if lo == 0 {
		return body
	}
	return strings.TrimSpace(string(runes[:lo])) + "…"
}

// CutRunes truncates s to at most n runes, appending … when truncated.
func CutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}
