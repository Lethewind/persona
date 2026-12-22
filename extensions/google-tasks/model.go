package main

import (
	"errors"
	"net/url"
	"strings"
	"time"
	"unicode"
)

type taskList struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Updated string `json:"updated,omitempty"`
}

type task struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Notes      string `json:"notes,omitempty"`
	Status     string `json:"status,omitempty"`
	Due        string `json:"due,omitempty"`
	Completed  string `json:"completed,omitempty"`
	Parent     string `json:"parent,omitempty"`
	Position   string `json:"position,omitempty"`
	Updated    string `json:"updated,omitempty"`
	SelfLink   string `json:"selfLink,omitempty"`
	TaskListID string `json:"-"`
}

func resolveTaskListID(requestedListID, selfLink string) string {
	if requestedListID == "" {
		requestedListID = "@default"
	}
	if requestedListID != "@default" || strings.TrimSpace(selfLink) == "" {
		return requestedListID
	}
	u, err := url.Parse(strings.TrimSpace(selfLink))
	if err != nil {
		return requestedListID
	}
	parts := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
	for i := 0; i+2 < len(parts); i++ {
		if parts[i] == "lists" && parts[i+2] == "tasks" {
			if lid, uerr := url.PathUnescape(parts[i+1]); uerr == nil && lid != "@default" && validID(lid) == nil {
				return lid
			}
		}
	}
	return requestedListID
}

// dueDate normalizes Google Tasks API v1 RFC 3339 due timestamps to YYYY-MM-DD.
// Google Tasks API v1 only stores a date (time of day is discarded by Google).
func dueDate(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if len(raw) >= 10 {
		if _, err := time.Parse(time.DateOnly, raw[:10]); err == nil {
			return raw[:10]
		}
	}
	if ts, err := time.Parse(time.RFC3339, raw); err == nil {
		return ts.UTC().Format(time.DateOnly)
	}
	return ""
}

func toRFC3339Due(dateStr string) (string, error) {
	dateStr = strings.TrimSpace(dateStr)
	if dateStr == "" {
		return "", nil
	}
	t, err := time.Parse(time.DateOnly, dateStr)
	if err != nil {
		return "", errors.New("due must be YYYY-MM-DD (Google Tasks API v1 supports date only)")
	}
	return t.UTC().Format("2006-01-02T00:00:00.000Z"), nil
}

func timeInZone(tz string) (time.Time, error) {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return time.Now().UTC(), nil
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.Time{}, errors.New("invalid timezone")
	}
	return time.Now().In(loc), nil
}

func validID(id string) error {
	if id == "" || len(id) > 128 {
		return errors.New("invalid identifier")
	}
	for _, r := range id {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '@' || r == '.') {
			return errors.New("invalid identifier")
		}
	}
	return nil
}

func validText(text string, limit int, multiline bool) error {
	if len([]rune(text)) > limit {
		return errors.New("text exceeds maximum length")
	}
	for _, r := range text {
		if multiline && (r == '\n' || r == '\r' || r == '\t') {
			continue
		}
		if unicode.IsControl(r) {
			return errors.New("text contains control characters")
		}
	}
	return nil
}

func filterTasks(items []task, view, status, query string, now time.Time) []task {
	today := now.Format(time.DateOnly)
	week := now.AddDate(0, 0, 7).Format(time.DateOnly)
	q := strings.ToLower(strings.TrimSpace(query))
	var out []task
	for _, item := range items {
		isCompleted := item.Status == "completed"
		switch status {
		case "open", "":
			if isCompleted {
				continue
			}
		case "completed":
			if !isCompleted {
				continue
			}
		case "all":
		}
		d := dueDate(item.Due)
		switch view {
		case "today":
			if d != today {
				continue
			}
		case "overdue":
			if isCompleted || d == "" || d >= today {
				continue
			}
		case "upcoming":
			if d == "" || d < today || d > week {
				continue
			}
		case "all", "":
		}
		if q != "" {
			if !strings.Contains(strings.ToLower(item.Title), q) && !strings.Contains(strings.ToLower(item.Notes), q) {
				continue
			}
		}
		out = append(out, item)
	}
	return out
}
