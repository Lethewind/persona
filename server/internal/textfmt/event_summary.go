package textfmt

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	EventIDPrefix     = "event_"
	EventExcerptBytes = 512
)

// NewSystemEvent collects the text and metadata needed for a retained event summary.
func NewSystemEvent(key, title, source, status, link, payload, excerpt string, excerptBytes int) assistantwire.SystemEvent {
	return assistantwire.SystemEvent{Key: key, Title: title, Source: source, Status: status, Link: link, Payload: payload, Excerpt: excerpt, ExcerptBytes: excerptBytes}
}

// SummarizeSystemEvent binds a stable event ID to the recipient and exact payload.
func SummarizeSystemEvent(machine, session string, event assistantwire.SystemEvent) (string, string) {
	digest := sha256.New()
	for _, part := range []string{machine, session, event.Key} {
		_, _ = io.WriteString(digest, part)
		_, _ = io.WriteString(digest, "\x00")
	}
	_, _ = io.WriteString(digest, event.Payload)
	id := EventIDPrefix + hex.EncodeToString(digest.Sum(nil)[:16])
	excerpt := event.Excerpt
	if excerpt == "" {
		excerpt = event.Payload
	}
	limit := event.ExcerptBytes
	if limit == 0 {
		limit = EventExcerptBytes
	}
	return id, SystemEventJSON(id, event, eventSummaryField(excerpt, limit))
}

// SystemEventJSON renders the summary that stands in for a retained payload.
func SystemEventJSON(id string, event assistantwire.SystemEvent, excerpt string) string {
	summary, _ := json.Marshal(struct {
		Title       string                         `json:"title"`
		Source      string                         `json:"source"`
		Status      string                         `json:"status"`
		Excerpt     string                         `json:"excerpt"`
		URL         string                         `json:"url,omitempty"`
		EventID     string                         `json:"event_id"`
		ExpandEvent assistantwire.ExpandEventInput `json:"expand_event"`
	}{
		Title: eventSummaryField(event.Title, 192), Source: eventSummaryField(event.Source, 96),
		Status: eventSummaryField(event.Status, 96), Excerpt: excerpt,
		URL: event.Link, EventID: id, ExpandEvent: assistantwire.ExpandEventInput{ID: assistantwire.SystemEventID(id)},
	})
	return string(summary)
}

// Bound the JSON representation as well as the source bytes so escapes cannot expand the preview past its budget.
func eventSummaryField(text string, limit int) string {
	text = CutBytes(strings.TrimSpace(text), limit)
	for {
		encoded, _ := json.Marshal(text)
		size := len(encoded) - 2
		if size <= limit {
			return text
		}
		text = CutBytes(text, len(text)*limit/size)
	}
}
