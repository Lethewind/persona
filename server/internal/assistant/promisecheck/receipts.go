package promisecheck

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type receiptStore interface {
	ApplyPromiseReceipts(context.Context, string, string, map[string]string, []string, ...db.PromiseMatch) error
	PromiseReceipts(context.Context, string) (int, []string, []string, error)
}

func digest(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

// The logical conversation survives physical segment rotation.
func Recovery(ctx context.Context, store any, machine, session, lang string) string {
	st, ok := store.(receiptStore)
	if !ok || machine == "" || session == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	total, ids, labels, err := st.PromiseReceipts(ctx, digest(machine+"/"+session))
	if err != nil || total == 0 {
		return ""
	}
	return prompts.RenderPromiseRecovery(lang, total, ids, labels)
}

type schedule struct {
	name   string
	input  json.RawMessage
	hashes []string
}

// Reminders and later writes can settle a previous promise without repeating
// its wording. Prefer exact fingerprints and keep each unit of work separate.
func recordedItems(items []proto.Item, allowCategories bool) ([]db.PromiseMatch, map[string]bool, []schedule) {
	var actions []db.PromiseMatch
	var schedules []schedule
	exact := map[string]bool{}
	for _, it := range successfulCalls(items) {
		name, input := toolCall(it)
		if carrierUnits(name, input, true) == 0 {
			continue
		}
		var a struct {
			Title, Prompt, Question, Note, Reason, Message, Remind string
			Task                                                   struct{ Title string }
			Tasks                                                  []struct{ Title string }
			Enabled                                                *bool
		}
		if json.Unmarshal(input, &a) != nil || a.Enabled != nil && !*a.Enabled {
			continue
		}
		titles := [][]string{{a.Title, a.Prompt, a.Question, a.Note, a.Reason, a.Message, a.Task.Title}}
		if name == "task_plan" && len(a.Tasks) > 0 {
			titles = nil
			for _, task := range a.Tasks {
				titles = append(titles, []string{task.Title})
			}
		}
		var categories []string
		if allowCategories {
			categories = []string{"follow-up"}
			if name == "schedule_followup" || name == "schedule_routine" {
				switch {
				case matchesCadence(name, input, "daily check", ""):
					categories = []string{"daily check", "recurring check", "follow-up"}
				case matchesCadence(name, input, "weekly check", ""):
					categories = []string{"weekly check", "recurring check", "follow-up"}
				case matchesCadence(name, input, "recurring check", ""):
					categories = []string{"recurring check", "follow-up"}
				case name == "schedule_routine":
					continue
				}
			}
		}
		for i, fields := range titles {
			var hashes []string
			for _, title := range fields {
				key := strings.ToLower(strings.Join(strings.Fields(title), " "))
				if key == "" {
					continue
				}
				if cadence(key) != "" && ((name != "schedule_followup" && name != "schedule_routine") || !matchesSchedule(name, input, key)) {
					continue
				}
				for _, h := range []string{digest(key), digest("list\x00" + key)} {
					exact[h] = true
					hashes = append(hashes, h)
				}
			}
			if name == "schedule_followup" || name == "schedule_routine" {
				schedules = append(schedules, schedule{name, input, hashes})
			}
			if len(hashes)+len(categories) == 0 {
				continue
			}
			id := digest(fmt.Sprintf("%s\x00%s\x00%d\x00%d\x00%s\x00%s", it.ToolUseID, it.ID, it.Seq, i, name, input))
			actions = append(actions, db.NewPromiseMatch(id, hashes, categories))
		}
	}
	return actions, exact, schedules
}

type coverage struct {
	total, covered int
}

type turnCheck struct {
	actions                []db.PromiseMatch
	list, single, resolved []string
	labels                 map[string]string
	recorded               int
	followups, cadences    coverage
}

func unseen(ids []string, seen map[string]bool) []string {
	var fresh []string
	for _, id := range ids {
		if !seen[id] {
			fresh = append(fresh, id)
		}
	}
	return fresh
}

func evaluateTurn(reply string, items []proto.Item) turnCheck {
	var list, sentences []string
	if !reminderTurn(items) {
		list, reply = splitListPromises(reply)
		sentences = untrackedPromises(reply)
	}
	// Do not spend the same write on both a current promise and a prior
	// category. An explicit item match can still close its earlier receipt.
	actions, exact, schedules := recordedItems(items, len(list) < 2 && len(sentences) == 0)
	c := turnCheck{labels: map[string]string{}, actions: actions}
	var followups, recurringPromises []string
	for _, p := range sentences {
		if actionLabel(p) != "follow-up" {
			recurringPromises = append(recurringPromises, p)
		} else if len(list) < 2 {
			followups = append(followups, digest(p))
		}
	}
	// Reserve matching schedules before estimating ordinary coverage.
	matched := matchSchedules(recurringPromises, schedules, exact)
	c.cadences = coverage{len(recurringPromises), len(matched)}
	available := max(0, actionCount(items, true)-c.cadences.covered)
	if len(list) >= 2 {
		c.recorded = available
		for _, item := range list {
			h := digest("list\x00" + item)
			c.list = append(c.list, h)
			if c.recorded >= len(list) {
				c.resolved = append(c.resolved, h)
			} else {
				c.labels[h] = "follow-up"
			}
		}
		// Keep exact matches outside the estimated uncovered tail.
		prioritizeExact(c.list, exact)
	}
	// An independent cadence sentence can follow a fully covered checklist.
	for _, p := range recurringPromises {
		h := digest(p)
		if matched[h] {
			c.resolved = append(c.resolved, h)
			continue
		}
		c.single = append(c.single, h)
		c.labels[h] = actionLabel(p)
	}
	if len(followups) > 0 {
		c.followups.total = len(followups)
		if len(sentences) == 1 {
			if promiseActionInTurn(items) {
				c.followups.covered = 1
			}
		} else {
			prioritizeExact(followups, exact)
			c.followups.covered = min(available, len(followups))
		}
		c.resolved = append(c.resolved, followups[:c.followups.covered]...)
		for _, h := range followups[c.followups.covered:] {
			c.single = append(c.single, h)
			c.labels[h] = "follow-up"
		}
	}
	return c
}

// Reserve exact titles first, then constrained frequencies and times before
// flexible promises.
// A matching schedule covers one recurring promise in this turn.
func matchSchedules(promises []string, schedules []schedule, exact map[string]bool) map[string]bool {
	if len(promises) == 0 || len(schedules) == 0 {
		return nil
	}
	matched := make(map[string]bool)
	priority := make(map[string]int, len(promises))
	for _, p := range promises {
		if exact[digest(p)] {
			priority[p] += 4
		}
		if cadence(p) != "recurring check" {
			priority[p] += 2
		}
		if clock.MatchString(p) {
			priority[p]++
		}
	}
	promises = slices.Clone(promises)
	slices.SortStableFunc(promises, func(a, b string) int { return cmp.Compare(priority[b], priority[a]) })
	for _, p := range promises {
		h := digest(p)
		match := -1
		for i, sch := range schedules {
			if slices.Contains(sch.hashes, h) {
				match = i
				break
			}
			if match < 0 && matchesSchedule(sch.name, sch.input, p) {
				match = i
			}
		}
		if match >= 0 {
			schedules = slices.Delete(schedules, match, match+1)
			matched[h] = true
		}
	}
	return matched
}

func prioritizeExact(values []string, exact map[string]bool) {
	slices.SortStableFunc(values, func(a, b string) int {
		if exact[a] == exact[b] {
			return 0
		}
		if exact[a] {
			return -1
		}
		return 1
	})
}
