package main

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	routineFactsID = "captures"
	// The host sends a routine's date but not when its last run was, so a report covers the day before it.
	briefWindow = 24 * time.Hour
)

// RoutineFacts gives a scheduled briefing the counts as facts and the captures that may be named as one section.
func (s *Service) RoutineFacts(ctx context.Context, request wire.RoutineFactsParams) (wire.RoutineFactsResult, error) {
	if !s.Available() {
		return wire.RoutineFactsResult{}, nil
	}
	brief, err := s.Brief(ctx, s.now().Add(-briefWindow))
	if err != nil {
		return wire.RoutineFactsResult{}, err
	}
	words := wordsFor(request.Language)
	var out wire.RoutineFactsResult
	if brief.Waiting > 0 {
		out.Facts = append(out.Facts, words.count("brief_waiting", brief.Waiting))
	}
	if brief.Sensitive > 0 {
		out.Facts = append(out.Facts, words.count("brief_count", brief.Sensitive))
	}
	if lines := filedLines(words, brief); len(lines) > 0 {
		// The window is explicit in the report: filed items cover the last 24 hours, at most five named rows.
		body := append([]string{words.text("brief_window")}, lines...)
		out.Sections = []wire.RoutineReportSection{{Title: words.text("title"), Body: strings.Join(body, "\n")}}
	}
	return out, nil
}
