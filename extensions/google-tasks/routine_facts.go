package main

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	routineFactsID       = "tasks"
	maxTaskListsToScan   = 10
	maxRoutineBodyChars  = 1600
	maxRoutineFactChars  = 280
	maxRoutineTitleChars = 80
)

type datedTask struct {
	task        task
	listName    string
	due         string
	overdueDays int
}

// sanitizeSingleLine strips control characters and collapses whitespace so text satisfies
// Hub routine_facts validation (routineTextOK) and stays readable on one line.
func sanitizeSingleLine(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := true
	for _, r := range s {
		if r == '\r' || r == '\n' || r == '\t' || unicode.IsSpace(r) {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}
	return strings.TrimSpace(b.String())
}

// sanitizeMultiline strips disallowed control characters (including \r) while keeping \n.
func sanitizeMultiline(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\r' {
			continue
		}
		if r == '\n' {
			b.WriteRune(r)
			continue
		}
		if r == '\t' {
			b.WriteByte(' ')
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func untitledLabel(lang string) string {
	switch lang {
	case "zh-Hans":
		return "（无标题）"
	case "ja":
		return "（無題）"
	default:
		return "(untitled)"
	}
}

func safeTaskTitle(raw, lang string) string {
	s := sanitizeSingleLine(raw)
	if s == "" {
		return untitledLabel(lang)
	}
	return clipText(s, 80)
}

func calendarDaysBetween(fromYYYYMMDD, toYYYYMMDD string) (int, bool) {
	a, err1 := time.Parse(time.DateOnly, fromYYYYMMDD)
	b, err2 := time.Parse(time.DateOnly, toYYYYMMDD)
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return int(b.Sub(a) / (24 * time.Hour)), true
}

// fetchOpenTasksAcrossLists performs a bounded read-only fetch of open tasks across up to
// maxTaskListsToScan lists using bounded concurrency so Hub routine deadlines are respected.
func (a *app) fetchOpenTasksAcrossLists(ctx context.Context, useCache bool) ([]taskList, []task, bool, error) {
	var (
		lists []taskList
		err   error
	)
	if useCache {
		lists, err = a.cachedLists(ctx)
	} else {
		lists, err = a.client.listTaskLists(ctx)
		a.record(err)
	}
	if err != nil {
		return nil, nil, false, err
	}
	if len(lists) == 0 {
		return nil, nil, false, nil
	}
	truncated := false
	if len(lists) > maxTaskListsToScan {
		lists = lists[:maxTaskListsToScan]
		truncated = true
	}

	type listRes struct {
		items     []task
		truncated bool
		err       error
	}
	results := make([]listRes, len(lists))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, l := range lists {
		wg.Add(1)
		go func(idx int, listID string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results[idx].err = ctx.Err()
				return
			}
			items, more, lerr := a.client.listTasksWithMore(ctx, listID, false, 2)
			results[idx] = listRes{items: items, truncated: more, err: lerr}
		}(i, l.ID)
	}
	wg.Wait()

	var all []task
	for _, r := range results {
		if r.err != nil {
			a.record(r.err)
			return nil, nil, false, r.err
		}
		if r.truncated {
			truncated = true
		}
		all = append(all, r.items...)
	}
	a.record(nil)
	return lists, all, truncated, nil
}

// collectRoutineFacts implements routine_facts.collect for contribution "tasks".
// It returns a read-only summary of today's due and overdue open Google Tasks in en, zh-Hans, or ja.
// When signed out, unauthorized, failing upstream, or with 0 relevant tasks, it gracefully returns empty.
func (a *app) collectRoutineFacts(ctx context.Context, req wire.RoutineFactsParams) (wire.RoutineFactsResult, error) {
	if req.Contribution != "" && req.Contribution.String() != routineFactsID {
		return wire.RoutineFactsResult{}, ext.NoContribution(req.Contribution.String())
	}
	date := strings.TrimSpace(req.Date)
	if _, err := time.Parse(time.DateOnly, date); err != nil {
		return wire.RoutineFactsResult{}, &ext.Error{
			Code:    "invalid",
			Message: "date must be YYYY-MM-DD",
		}
	}

	a.mu.RLock()
	cli := a.client
	a.mu.RUnlock()
	if cli == nil || !cli.configured() {
		return wire.RoutineFactsResult{}, nil
	}

	callCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
	}

	lists, items, _, err := a.fetchOpenTasksAcrossLists(callCtx, true)
	if err != nil {
		// Gracefully return empty on auth expiry, Tasks API disabled, or transient API issues
		// so a routine briefing is never broken.
		return wire.RoutineFactsResult{}, nil
	}

	listNames := make(map[string]string, len(lists))
	for _, l := range lists {
		listNames[l.ID] = sanitizeSingleLine(l.Title)
	}
	multiList := len(lists) > 1

	var overdue []datedTask
	var dueToday []datedTask
	for _, item := range items {
		if item.Status == "completed" {
			continue
		}
		d := dueDate(item.Due)
		if d == "" {
			continue
		}
		diff, ok := calendarDaysBetween(date, d)
		if !ok {
			continue
		}
		dt := datedTask{
			task:     item,
			listName: listNames[item.TaskListID],
			due:      d,
		}
		switch {
		case diff < 0:
			dt.overdueDays = -diff
			overdue = append(overdue, dt)
		case diff == 0:
			dueToday = append(dueToday, dt)
		}
	}

	if len(overdue) == 0 && len(dueToday) == 0 {
		return wire.RoutineFactsResult{}, nil
	}

	slices.SortFunc(overdue, func(x, y datedTask) int {
		if c := cmp.Compare(x.due, y.due); c != 0 {
			return c
		}
		if c := cmp.Compare(strings.ToLower(x.task.Title), strings.ToLower(y.task.Title)); c != 0 {
			return c
		}
		return cmp.Compare(x.task.ID, y.task.ID)
	})
	slices.SortFunc(dueToday, func(x, y datedTask) int {
		if c := cmp.Compare(strings.ToLower(x.task.Title), strings.ToLower(y.task.Title)); c != 0 {
			return c
		}
		return cmp.Compare(x.task.ID, y.task.ID)
	})

	lang := normalizeRoutineLang(req.Language)
	return formatRoutineSummary(lang, date, overdue, dueToday, multiList), nil
}

func normalizeRoutineLang(lang string) string {
	switch strings.TrimSpace(lang) {
	case "zh-Hans":
		return "zh-Hans"
	case "ja":
		return "ja"
	default:
		return "en"
	}
}

func formatRoutineSummary(lang, date string, overdue, dueToday []datedTask, multiList bool) wire.RoutineFactsResult {
	var facts []string
	var sectionTitle string
	var body strings.Builder

	joinTop := func(items []datedTask, showDue bool, limit int, sep string) string {
		n := min(len(items), limit)
		parts := make([]string, 0, n)
		for i := 0; i < n; i++ {
			title := safeTaskTitle(items[i].task.Title, lang)
			if showDue {
				if lang == "zh-Hans" || lang == "ja" {
					parts = append(parts, fmt.Sprintf("%s（%s）", title, items[i].due))
				} else {
					parts = append(parts, fmt.Sprintf("%s (%s)", title, items[i].due))
				}
			} else {
				parts = append(parts, title)
			}
		}
		res := strings.Join(parts, sep)
		if rem := len(items) - n; rem > 0 {
			switch lang {
			case "zh-Hans":
				res += fmt.Sprintf(" 等共 %d 项", len(items))
			case "ja":
				res += fmt.Sprintf(" ほか全 %d 件", len(items))
			default:
				res += fmt.Sprintf(" (+%d more)", rem)
			}
		}
		return res
	}

	switch lang {
	case "zh-Hans":
		sectionTitle = "Google Tasks 任务摘要"
		facts = append(facts, clipText(sanitizeSingleLine(fmt.Sprintf("Google Tasks（%s）：今日到期 %d 项，逾期 %d 项。", date, len(dueToday), len(overdue))), maxRoutineFactChars))
		if len(overdue) > 0 {
			facts = append(facts, clipText(sanitizeSingleLine("逾期任务："+joinTop(overdue, true, 4, "、")), maxRoutineFactChars))
		}
		if len(dueToday) > 0 {
			facts = append(facts, clipText(sanitizeSingleLine("今日到期："+joinTop(dueToday, false, 4, "、")), maxRoutineFactChars))
		}
		if len(overdue) > 0 {
			fmt.Fprintf(&body, "逾期任务（%d）：\n", len(overdue))
			appendRoutineLines(&body, overdue, lang, true, multiList)
		}
		if len(dueToday) > 0 {
			if body.Len() > 0 {
				body.WriteString("\n")
			}
			fmt.Fprintf(&body, "今日到期（%d）：\n", len(dueToday))
			appendRoutineLines(&body, dueToday, lang, false, multiList)
		}
	case "ja":
		sectionTitle = "Google Tasks タスク要約"
		facts = append(facts, clipText(sanitizeSingleLine(fmt.Sprintf("Google Tasks（%s）：本日期限 %d 件、期限超過 %d 件。", date, len(dueToday), len(overdue))), maxRoutineFactChars))
		if len(overdue) > 0 {
			facts = append(facts, clipText(sanitizeSingleLine("期限超過："+joinTop(overdue, true, 4, "、")), maxRoutineFactChars))
		}
		if len(dueToday) > 0 {
			facts = append(facts, clipText(sanitizeSingleLine("本日期限："+joinTop(dueToday, false, 4, "、")), maxRoutineFactChars))
		}
		if len(overdue) > 0 {
			fmt.Fprintf(&body, "期限超過（%d件）：\n", len(overdue))
			appendRoutineLines(&body, overdue, lang, true, multiList)
		}
		if len(dueToday) > 0 {
			if body.Len() > 0 {
				body.WriteString("\n")
			}
			fmt.Fprintf(&body, "本日期限（%d件）：\n", len(dueToday))
			appendRoutineLines(&body, dueToday, lang, false, multiList)
		}
	default:
		sectionTitle = "Google Tasks Summary"
		facts = append(facts, clipText(sanitizeSingleLine(fmt.Sprintf("Google Tasks (%s): %d due today, %d overdue.", date, len(dueToday), len(overdue))), maxRoutineFactChars))
		if len(overdue) > 0 {
			facts = append(facts, clipText(sanitizeSingleLine("Overdue: "+joinTop(overdue, true, 4, ", ")), maxRoutineFactChars))
		}
		if len(dueToday) > 0 {
			facts = append(facts, clipText(sanitizeSingleLine("Due today: "+joinTop(dueToday, false, 4, ", ")), maxRoutineFactChars))
		}
		if len(overdue) > 0 {
			fmt.Fprintf(&body, "Overdue (%d):\n", len(overdue))
			appendRoutineLines(&body, overdue, lang, true, multiList)
		}
		if len(dueToday) > 0 {
			if body.Len() > 0 {
				body.WriteString("\n")
			}
			fmt.Fprintf(&body, "Due today (%d):\n", len(dueToday))
			appendRoutineLines(&body, dueToday, lang, false, multiList)
		}
	}

	sectionBody := clipText(sanitizeMultiline(body.String()), maxRoutineBodyChars)
	return wire.RoutineFactsResult{
		Facts: facts,
		Sections: []wire.RoutineReportSection{
			{
				Title: clipText(sanitizeSingleLine(sectionTitle), maxRoutineTitleChars),
				Body:  sectionBody,
			},
		},
	}
}

func appendRoutineLines(b *strings.Builder, items []datedTask, lang string, isOverdue, multiList bool) {
	const maxItemsPerGroup = 10
	shown := min(len(items), maxItemsPerGroup)
	for i := 0; i < shown; i++ {
		it := items[i]
		title := safeTaskTitle(it.task.Title, lang)
		var meta []string
		if multiList && it.listName != "" {
			meta = append(meta, clipText(it.listName, 32))
		}
		if isOverdue {
			switch lang {
			case "zh-Hans":
				meta = append(meta, fmt.Sprintf("到期 %s，已逾期 %d 天", it.due, it.overdueDays))
			case "ja":
				meta = append(meta, fmt.Sprintf("期限 %s・%d日超過", it.due, it.overdueDays))
			default:
				meta = append(meta, fmt.Sprintf("due %s, %dd overdue", it.due, it.overdueDays))
			}
		} else {
			switch lang {
			case "zh-Hans":
				meta = append(meta, "今日到期")
			case "ja":
				meta = append(meta, "本日期限")
			default:
				meta = append(meta, "due today")
			}
		}
		if len(meta) > 0 {
			fmt.Fprintf(b, "- %s (%s)\n", title, strings.Join(meta, "; "))
		} else {
			fmt.Fprintf(b, "- %s\n", title)
		}
	}
	if rem := len(items) - shown; rem > 0 {
		switch lang {
		case "zh-Hans":
			fmt.Fprintf(b, "- 另有 %d 项未展开\n", rem)
		case "ja":
			fmt.Fprintf(b, "- ほか %d 件\n", rem)
		default:
			fmt.Fprintf(b, "- ...and %d more\n", rem)
		}
	}
}
