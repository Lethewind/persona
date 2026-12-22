package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
)

type toolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
}

func schema(properties map[string]any, required ...string) map[string]any {
	out := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

// readTools are exposed via connector.tools.list / connector.tools.call (strictly read-only).
var readTools = []toolDef{
	{
		Name:        "gtasks_list",
		Description: "List Google Tasks tasklists and/or tasks filtered by list, view, status, or keyword. Due is date-only (YYYY-MM-DD).",
		InputSchema: schema(map[string]any{
			"mode":        map[string]any{"type": "string", "enum": []string{"tasks", "lists", "both"}, "default": "tasks", "description": "Return tasks, tasklists, or both."},
			"tasklist_id": map[string]any{"type": "string", "maxLength": 128, "description": "Tasklist ID, @default, or * for all lists."},
			"view":        map[string]any{"type": "string", "enum": []string{"all", "today", "overdue", "upcoming"}, "default": "all", "description": "Date filter: all, today, overdue, or upcoming (7d)."},
			"status":      map[string]any{"type": "string", "enum": []string{"open", "completed", "all"}, "default": "open", "description": "Task status filter."},
			"query":       map[string]any{"type": "string", "maxLength": 200, "description": "Keyword filter on title and notes."},
			"limit":       map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "default": 30, "description": "Max tasks to return."},
		}),
	},
}

// actionTools are exposed via connector.actions.list / actions.describe / actions.do (gated through Hub write confirmation
// with persistent request_id receipts). Permanent deletion additionally stays in manifest confirm_always.
var actionTools = []toolDef{
	{
		Name:        "gtasks_create",
		Description: "Create a Google Task. Due is date-only (YYYY-MM-DD).",
		InputSchema: schema(map[string]any{
			"title":       map[string]any{"type": "string", "minLength": 1, "maxLength": 1024, "description": "Task title."},
			"notes":       map[string]any{"type": "string", "maxLength": 8192, "description": "Task notes."},
			"due":         map[string]any{"type": "string", "description": "Due date YYYY-MM-DD (date only)."},
			"tasklist_id": map[string]any{"type": "string", "maxLength": 128, "description": "Target tasklist ID (default @default)."},
			"parent":      map[string]any{"type": "string", "maxLength": 128, "description": "Parent task ID for subtask."},
		}, "title"),
	},
	{
		Name:        "gtasks_update",
		Description: "Update or move a Google Task (title, notes, due YYYY-MM-DD, status, or order/list).",
		InputSchema: schema(map[string]any{
			"task_id":              map[string]any{"type": "string", "minLength": 1, "maxLength": 128, "description": "Task ID."},
			"tasklist_id":          map[string]any{"type": "string", "maxLength": 128, "description": "Current tasklist ID (default @default)."},
			"title":                map[string]any{"type": "string", "minLength": 1, "maxLength": 1024, "description": "New title."},
			"notes":                map[string]any{"type": "string", "maxLength": 8192, "description": "New notes."},
			"due":                  map[string]any{"type": "string", "description": "Due date YYYY-MM-DD, or empty string to clear."},
			"status":               map[string]any{"type": "string", "enum": []string{"needsAction", "completed"}, "description": "Task status."},
			"parent":               map[string]any{"type": "string", "maxLength": 128, "description": "Move under parent task ID."},
			"previous":             map[string]any{"type": "string", "maxLength": 128, "description": "Move after sibling task ID."},
			"destination_tasklist": map[string]any{"type": "string", "maxLength": 128, "description": "Move to another tasklist ID."},
		}, "task_id"),
	},
	{
		Name:        "gtasks_complete",
		Description: "Mark a Google Task completed (or reopen with completed=false).",
		InputSchema: schema(map[string]any{
			"task_id":     map[string]any{"type": "string", "minLength": 1, "maxLength": 128, "description": "Task ID."},
			"tasklist_id": map[string]any{"type": "string", "maxLength": 128, "description": "Tasklist ID (default @default)."},
			"completed":   map[string]any{"type": "boolean", "default": true, "description": "true to complete, false to reopen."},
		}, "task_id"),
	},
	{
		Name:        "gtasks_delete",
		Description: "Delete a Google Task permanently.",
		InputSchema: schema(map[string]any{
			"task_id":     map[string]any{"type": "string", "minLength": 1, "maxLength": 128, "description": "Task ID."},
			"tasklist_id": map[string]any{"type": "string", "maxLength": 128, "description": "Tasklist ID (default @default)."},
		}, "task_id"),
	},
}

func isWriteAction(name string) bool {
	switch name {
	case "gtasks_create", "gtasks_update", "gtasks_complete", "gtasks_delete":
		return true
	default:
		return false
	}
}

func decode(raw json.RawMessage, out any) error {
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage(`{}`)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	if dec.More() {
		return errors.New("invalid arguments: trailing JSON value")
	}
	return nil
}

func (a *app) callTool(ctx context.Context, r *ext.UIRequest, name string, raw json.RawMessage) (string, error) {
	if name != "gtasks_list" {
		return "", fmt.Errorf("no tool %s", name)
	}
	var in struct {
		Mode       string `json:"mode"`
		TaskListID string `json:"tasklist_id"`
		View       string `json:"view"`
		Status     string `json:"status"`
		Query      string `json:"query"`
		Limit      int    `json:"limit"`
	}
	if err := decode(raw, &in); err != nil {
		return "", err
	}
	if in.Mode == "" {
		in.Mode = "tasks"
	}
	if in.Mode != "tasks" && in.Mode != "lists" && in.Mode != "both" {
		return "", errors.New("mode must be tasks, lists, or both")
	}
	if in.View == "" {
		in.View = "all"
	}
	if in.View != "all" && in.View != "today" && in.View != "overdue" && in.View != "upcoming" {
		return "", errors.New("view must be all, today, overdue, or upcoming")
	}
	if in.Status == "" {
		in.Status = "open"
	}
	if in.Status != "open" && in.Status != "completed" && in.Status != "all" {
		return "", errors.New("status must be open, completed, or all")
	}
	if in.Limit < 0 || in.Limit > 100 || len([]rune(in.Query)) > 200 {
		return "", errors.New("invalid limit or query")
	}
	if in.Limit == 0 {
		in.Limit = 30
	}
	if in.TaskListID != "" && in.TaskListID != "*" {
		if err := validID(in.TaskListID); err != nil {
			return "", err
		}
	}

	var b strings.Builder
	var lists []taskList
	needLists := in.Mode == "lists" || in.Mode == "both" || in.TaskListID == "*"
	if needLists {
		var err error
		lists, err = a.cachedLists(ctx)
		if err != nil {
			return "", err
		}
	}
	if in.Mode == "lists" || in.Mode == "both" {
		fmt.Fprintf(&b, "Google Tasks lists (%d):\n", len(lists))
		for _, l := range lists {
			fmt.Fprintf(&b, "- %s (id: %s)\n", l.Title, l.ID)
		}
		if in.Mode == "lists" {
			return b.String(), nil
		}
		b.WriteString("\n")
	}

	now, err := timeInZone(r.TZ)
	if err != nil {
		return "", err
	}
	showCompleted := in.Status == "completed" || in.Status == "all"
	listNames := map[string]string{}
	for _, l := range lists {
		listNames[l.ID] = l.Title
	}

	var allItems []task
	if in.TaskListID == "*" {
		for _, l := range lists {
			items, err := a.client.listTasks(ctx, l.ID, showCompleted, 2)
			a.record(err)
			if err != nil {
				return "", err
			}
			allItems = append(allItems, items...)
		}
	} else {
		listID := in.TaskListID
		if listID == "" {
			listID = a.defaultListID()
		}
		items, err := a.client.listTasks(ctx, listID, showCompleted, 2)
		a.record(err)
		if err != nil {
			return "", err
		}
		allItems = items
	}

	filtered := filterTasks(allItems, in.View, in.Status, in.Query, now)
	if len(filtered) > in.Limit {
		filtered = filtered[:in.Limit]
	}
	fmt.Fprintf(&b, "Google Tasks (%s/%s): %d shown (due is date-only YYYY-MM-DD).\n", in.View, in.Status, len(filtered))
	for _, item := range filtered {
		b.WriteString(formatTask(item, listNames))
	}
	return b.String(), nil
}

func formatTask(item task, listNames map[string]string) string {
	var b strings.Builder
	mark := "[ ]"
	if item.Status == "completed" {
		mark = "[x]"
	}
	fmt.Fprintf(&b, "- %s %s\n  id: %s | list: %s", mark, item.Title, item.ID, item.TaskListID)
	if name, ok := listNames[item.TaskListID]; ok && name != "" {
		fmt.Fprintf(&b, " (%s)", name)
	}
	if d := dueDate(item.Due); d != "" {
		fmt.Fprintf(&b, " | due: %s", d)
	}
	if item.Parent != "" {
		fmt.Fprintf(&b, " | parent: %s", item.Parent)
	}
	b.WriteString("\n")
	if strings.TrimSpace(item.Notes) != "" {
		fmt.Fprintf(&b, "  notes: %s\n", clipText(strings.ReplaceAll(item.Notes, "\n", " "), 200))
	}
	return b.String()
}
