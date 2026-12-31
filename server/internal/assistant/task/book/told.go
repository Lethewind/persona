package book

import "context"

// Told is a copy of t with what links makes of the links of its runs, for a reply that carries the task by itself: what a chat was called is
// kept back with the chat (fleetinventory.VisibleTitles). It is nil when t is.
func (t *Todo) Told(ctx context.Context, links func(context.Context, []TodoAgent) []TodoAgent) *Todo {
	if t == nil {
		return nil
	}
	told := *t
	told.Agents = links(ctx, t.Agents)
	return &told
}
