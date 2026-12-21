package schedule

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/toolfold"
)

type sotaOnceKey struct{}

// WithSOTAOnce carries the compact declaration's one-shot contract through the legacy scheduling pipeline.
func WithSOTAOnce(ctx context.Context) context.Context {
	return context.WithValue(ctx, sotaOnceKey{}, true)
}

func isSOTAOnce(ctx context.Context) bool {
	once, _ := ctx.Value(sotaOnceKey{}).(bool)
	return once
}

// ToolSOTARoutine keeps the clock-time routine and advanced follow-up workflows behind the same discovery entry.
func (s *Component) ToolSOTARoutine(ctx context.Context, machine, self string, args json.RawMessage, followupAllowed bool) (string, error) {
	followup, err := toolfold.RoutineUsesFollowup(args)
	if err != nil {
		return "", err
	}
	if followup {
		if !followupAllowed {
			return "", i18n.Err("assistant-tool_visibility.refused")
		}
		return s.ToolScheduleFollowup(ctx, machine, self, args)
	}
	return s.ToolScheduleRoutine(ctx, machine, self, args)
}
