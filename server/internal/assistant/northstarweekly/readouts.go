package northstarweekly

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/northstar"
	"github.com/nwverse/persona/server/internal/db"
)

func interruptions(ctx context.Context, manager weeklyStore, weeks []Week, days [][]northstar.Readout, finished [][]string, ready bool, now time.Time) Row {
	row := rowCells("interruptions_per_finished_todo", len(days))
	for i, week := range days {
		if !ready || windowUnknown(week, now) {
			row.cells[i] = "unknown"
			continue
		}
		total, fromTasks, reopened := 0, 0, 0
		for _, day := range week {
			total += day.Interruptions.Total
			for _, category := range day.Interruptions.Categories {
				fromTasks += category.BySource[northstar.FromTask]
			}
		}
		events, err := manager.WorkEventsBetween(ctx, weeks[i].since, weeks[i].until.Add(-time.Nanosecond), []string{todoReopenedEvent})
		if err != nil {
			row.cells[i] = "unknown"
			continue
		}
		seen := map[string]bool{}
		for _, event := range events {
			wasFinished, recorded := event.Detail["was_finished"].(bool)
			if (recorded && !wasFinished) || event.Detail["done_by"] == db.DoneByCancelled {
				continue
			}
			seconds, ok := event.Detail["after"].(float64)
			todo, _ := event.Detail["todo"].(string)
			if !ok || todo == "" || seen[todo] || seconds < 0 || seconds > reopenWithin.Seconds() {
				continue
			}
			seen[todo] = true
			reopened++
		}
		n := len(finished[i])
		var ratio any = "too few"
		if n >= 10 {
			ratio = float64(total) / float64(n)
		}
		var share any = "too few"
		if total > 0 {
			share = float64(fromTasks) / float64(total)
		}
		row.cells[i] = map[string]any{
			"interruptions":       total,
			"ratio":               ratio,
			"from_tasks":          fromTasks,
			"share_from_tasks":    share,
			"reopened_within_24h": reopened,
			"n":                   n,
		}
	}
	return row
}

func windowUnknown(week []northstar.Readout, now time.Time) bool {
	if len(week) == 0 {
		return true
	}
	first := week[0]
	if first.RecordingSince == nil || first.RecordingSince.After(first.Since) {
		return true
	}
	return first.Since.Before(now.Add(-recordingHistory))
}

func conversationNotFound(days [][]northstar.Readout, now time.Time) Row {
	row := rowCells("conversation_not_found", len(days))
	for i, week := range days {
		if windowUnknown(week, now) {
			row.cells[i] = "unknown"
			continue
		}
		counts := map[string]int{northstar.RoleMain: 0, northstar.RoleDot: 0}
		for _, day := range week {
			for role, failures := range day.Availability.FailuresByRole {
				if role == northstar.RoleMain || role == northstar.RoleDot {
					counts[role] += failures[conversationMissing]
				}
			}
		}
		row.cells[i] = map[string]any{
			"main":        counts[northstar.RoleMain],
			"leaders":     counts[northstar.RoleDot],
			"lower_bound": true,
		}
	}
	return row
}
