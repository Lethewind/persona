package assistantwire

import "context"

// PlacementTaskKey carries the originating task id through a launch context so
// the assistant placement bind records it. The root placement path and the
// assistant subpackages that launch sessions (a2ahop) must share this one key
// type: two same-named but distinct context-key types never compare equal, and
// the task id would be silently lost.
type PlacementTaskKey struct{}

// WithPlacementTask stores taskID under PlacementTaskKey.
func WithPlacementTask(ctx context.Context, taskID string) context.Context {
	return context.WithValue(ctx, PlacementTaskKey{}, taskID)
}

// PlacementTaskFromContext returns the placement task id stored by
// WithPlacementTask, or "" when absent.
func PlacementTaskFromContext(ctx context.Context) string {
	taskID, _ := ctx.Value(PlacementTaskKey{}).(string)
	return taskID
}
