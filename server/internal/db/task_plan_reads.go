package db

import (
	"context"
	"slices"
	"time"
)

// Stores without filtered reads (including in-memory stores) expose the
// conversation history. Keep their selection behavior at the storage boundary.
type conversationPlans interface {
	TaskPlans(context.Context, string) ([]TaskPlanRow, error)
}

func HasOpenTaskPlan(ctx context.Context, st conversationPlans, conversation string) (bool, error) {
	if reader, ok := st.(interface {
		HasOpenTaskPlan(context.Context, string) (bool, error)
	}); ok {
		return reader.HasOpenTaskPlan(ctx, conversation)
	}
	rows, err := OpenTaskPlansForConversation(ctx, st, conversation)
	return len(rows) > 0, err
}

func OpenTaskPlansForConversation(ctx context.Context, st conversationPlans, conversation string) ([]TaskPlanRow, error) {
	if reader, ok := st.(interface {
		OpenTaskPlansForConversation(context.Context, string) ([]TaskPlanRow, error)
	}); ok {
		return reader.OpenTaskPlansForConversation(ctx, conversation)
	}
	return plansInState(ctx, st, conversation, "open")
}

func StartedQueuedTaskPlans(ctx context.Context, st conversationPlans, conversation string) ([]TaskPlanRow, error) {
	if reader, ok := st.(interface {
		StartedQueuedTaskPlans(context.Context, string) ([]TaskPlanRow, error)
	}); ok {
		return reader.StartedQueuedTaskPlans(ctx, conversation)
	}
	// The caller checks each task's queue, including mixed plans.
	return plansInState(ctx, st, conversation, "started")
}

// ConversationTaskPlans lists the conversation's whole history, or with decidedSince only its RecentlyDecidedTaskPlans.
func ConversationTaskPlans(ctx context.Context, st conversationPlans, conversation string, decidedSince ...time.Time) ([]TaskPlanRow, error) {
	if len(decidedSince) > 0 {
		return RecentlyDecidedTaskPlans(ctx, st, conversation, decidedSince[0])
	}
	return st.TaskPlans(ctx, conversation)
}

// RecentlyDecidedTaskPlans lists the conversation's plans started or dismissed and last changed at since or later.
func RecentlyDecidedTaskPlans(ctx context.Context, st conversationPlans, conversation string, since time.Time) ([]TaskPlanRow, error) {
	if reader, ok := st.(interface {
		RecentlyDecidedTaskPlans(context.Context, string, time.Time) ([]TaskPlanRow, error)
	}); ok {
		return reader.RecentlyDecidedTaskPlans(ctx, conversation, since)
	}
	rows, err := st.TaskPlans(ctx, conversation)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(rows), func(row TaskPlanRow) bool {
		return row.State != "started" && row.State != "dismissed" || row.UpdatedAt.Before(since)
	}), nil
}

func plansInState(ctx context.Context, st conversationPlans, conversation, state string) ([]TaskPlanRow, error) {
	rows, err := st.TaskPlans(ctx, conversation)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(rows), func(row TaskPlanRow) bool { return row.State != state }), nil
}
