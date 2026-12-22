package traexstore

import (
	"errors"
	"io"
	"strings"
	"time"

	"github.com/nwverse/persona/integrations/codex-sdk-go/rollout"
)

// readEventsTolerant decodes every complete rollout line it can. Unlike
// rollout.ReadAll it never discards the successfully decoded prefix when the
// file ends in a half-written (unterminated) line or contains a single corrupt
// complete line: the valid prefix is returned and only a genuine open/read
// failure is reported. This is the read path used by session.items so a rollout
// the CLI is actively appending to stays readable.
func readEventsTolerant(path string) ([]*rollout.Event, error) {
	r, err := rollout.NewReader(path)
	if err != nil {
		return nil, err
	}
	defer r.Close()

	events := make([]*rollout.Event, 0)
	for {
		ev, err := r.Next()
		if err == nil {
			events = append(events, ev)
			continue
		}
		if errors.Is(err, io.EOF) {
			break
		}
		// A complete-but-malformed line is consumed by the reader; skip it and
		// keep the valid prefix.
		if errors.Is(err, rollout.ErrMalformedLine) {
			continue
		}
		// An unterminated trailing fragment is parked (not consumed): the
		// prefix before it is complete and safe to return.
		if r.PartialLine() != nil {
			break
		}
		// Any other failure: return what was decoded plus the error so the
		// caller can decide whether the prefix is usable.
		return events, err
	}
	return events, nil
}

// rolloutSummary is the cached per-file metadata and tail preview Scan needs.
type rolloutSummary struct {
	CWD       string
	StartedAt time.Time
	LastText  string
}

// extractSummary performs one tolerant pass over a rollout and returns the
// first session metadata plus the final assistant preview. It replaces the pair
// of full ReadAll passes (firstMeta + lastAssistantText) and tolerates a
// trailing half line or a single bad record.
func extractSummary(path string) (rolloutSummary, error) {
	events, err := readEventsTolerant(path)
	if err != nil && len(events) == 0 {
		return rolloutSummary{}, err
	}
	var sum rolloutSummary
	for _, ev := range events {
		if ev == nil {
			continue
		}
		if ev.Session != nil {
			if sum.CWD == "" && ev.Session.Cwd != "" {
				sum.CWD = ev.Session.Cwd
			}
			if sum.StartedAt.IsZero() {
				switch {
				case !ev.Session.Timestamp.IsZero():
					sum.StartedAt = ev.Session.Timestamp.UTC()
				case !ev.Timestamp.IsZero():
					sum.StartedAt = ev.Timestamp.UTC()
				}
			}
		}
		if text := assistantPreview(ev); strings.TrimSpace(text) != "" {
			sum.LastText = text
		}
	}
	return sum, nil
}

// assistantPreview returns the last assistant text carried by one event.
func assistantPreview(ev *rollout.Event) string {
	if ev.PayloadType == rollout.PayloadItemStarted {
		return ""
	}
	if ev.Item != nil {
		if t := itemAssistantPreview(ev.Item, ev.PayloadType); t != "" {
			return t
		}
	}
	if ev.HistoryMutation != nil {
		last := ""
		for _, dc := range ev.HistoryMutation.DisplayCompletions {
			if t := itemAssistantPreview(dc.Item, ""); t != "" {
				last = t
			}
		}
		if last != "" {
			return last
		}
	}
	if ev.Message != nil {
		switch ev.Message.Type {
		case rollout.PayloadAgentMessage, rollout.PayloadTaskComplete:
			if strings.TrimSpace(ev.Message.Message) != "" {
				return ev.Message.Message
			}
			if strings.TrimSpace(ev.Message.LastAgentMessage) != "" {
				return ev.Message.LastAgentMessage
			}
		}
	}
	return ""
}

func itemAssistantPreview(it *rollout.Item, payloadType string) string {
	if it == nil || it.Status == "in_progress" || it.Status == "inProgress" {
		return ""
	}
	switch it.Type {
	case "AgentMessage", "agentMessage", rollout.PayloadAgentMessage:
		if t := previewItemText(it); strings.TrimSpace(t) != "" {
			return t
		}
	case rollout.PayloadMessage, "":
		if it.Role == "assistant" || payloadType == rollout.PayloadAgentMessage {
			if t := previewItemText(it); strings.TrimSpace(t) != "" {
				return t
			}
		}
	}
	return ""
}

func previewItemText(it *rollout.Item) string {
	if it == nil {
		return ""
	}
	if it.Text != "" {
		return it.Text
	}
	var parts []string
	for _, c := range it.Content {
		switch strings.ToLower(c.Type) {
		case "text", "input_text", "output_text":
			if c.Text != "" {
				parts = append(parts, c.Text)
			}
		}
	}
	return strings.Join(parts, "\n")
}
