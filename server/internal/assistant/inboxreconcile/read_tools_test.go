package inboxreconcile

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestParseListRequest(t *testing.T) {
	req, err := ParseListRequest(nil)
	if err != nil {
		t.Fatalf("empty args: %v", err)
	}
	if req.status != "open" || req.limit != defaultReadListLimit {
		t.Fatalf("defaults = %+v", req)
	}

	req, err = ParseListRequest(json.RawMessage(`{"status":"all","source":"Lark","folder":" work / alerts ","query":"Deploy","limit":999}`))
	if err != nil {
		t.Fatalf("valid args: %v", err)
	}
	if req.status != "all" || req.source != "lark" || req.folder != "work/alerts" || req.query != "deploy" || req.limit != maxReadListLimit {
		t.Fatalf("parsed = %+v", req)
	}

	req, err = ParseListRequest(json.RawMessage(`{"folder":"Unfiled"}`))
	if err != nil || req.folder != "unfiled" {
		t.Fatalf("unfiled = %+v, err=%v", req, err)
	}

	for _, raw := range []string{`{"status":"invalid"}`, `{"limit":0}`, `{"folder":"///"}`, `{bad`} {
		if _, err := ParseListRequest(json.RawMessage(raw)); err == nil {
			t.Errorf("expected error for %s", raw)
		}
	}
}

func TestParseGetRequest(t *testing.T) {
	id, err := ParseGetRequest(json.RawMessage(`{"id":" item-1 "}`))
	if err != nil || id != "item-1" {
		t.Fatalf("got id=%q err=%v", id, err)
	}
	for _, raw := range []string{``, `{}`, `{"id":"   "}`, `{bad`} {
		if _, err := ParseGetRequest(json.RawMessage(raw)); err == nil {
			t.Errorf("expected error for %s", raw)
		}
	}
}

func TestFormatListOrderingFilteringAndDetail(t *testing.T) {
	now := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)
	doneAt := now.Add(-10 * time.Minute)
	items := []ReadItem{
		NewReadItem("old-open", "mail", "Mail", "", "Weekly invoice", "billing@example.com", "", "finance/bills", "fyi", "", "", "").
			WithFlags(true, false, false, false, 0).
			WithLifecycle("", nil, time.Time{}, now.Add(-2*time.Hour)).
			WithText("Invoice summary", "", "", "", ""),
		NewReadItem("urgent-open", "lark", "Feishu", "", "Production alert", "Alice", "", "work/alerts", "action", "", "", "").
			WithFlags(true, true, false, false, 0).
			WithLifecycle("", nil, time.Time{}, now.Add(-1*time.Hour)).
			WithText("", "Database latency spike", "", "", "").
			WithHandling("waiting", "").
			WithSuggestion("reply", "Acknowledge alert", "Investigating now.").
			WithLinks("Confirm mitigation", "todo", "td-1"),
		NewReadItem("done-item", "github", "GitHub", "", "Merged PR #42", "Bob", "", "", "action", "", "", "").
			WithFlags(false, false, false, false, 0).
			WithLifecycle("user", &doneAt, time.Time{}, now.Add(-5*time.Minute)).
			WithText("", "", "Looks good", "Full PR thread body", ""),
	}

	out := FormatList(items, ListRequest{status: "open", limit: 20})
	if !strings.Contains(out, "Inbox items (open): showing 2 of 2") {
		t.Fatalf("unexpected header: %s", out)
	}
	if strings.Index(out, "id=urgent-open") > strings.Index(out, "id=old-open") {
		t.Fatalf("urgent item should sort before older non-urgent open item:\n%s", out)
	}
	if strings.Contains(out, "id=done-item") {
		t.Fatalf("open filter leaked done item:\n%s", out)
	}

	unfiled := FormatList(items, ListRequest{status: "all", folder: "unfiled", limit: 20})
	if !strings.Contains(unfiled, "id=done-item") || strings.Contains(unfiled, "id=old-open") {
		t.Fatalf("unfiled filter mismatch:\n%s", unfiled)
	}

	byQuery := FormatList(items, ListRequest{status: "all", source: "mail", query: "invoice", limit: 20})
	if !strings.Contains(byQuery, "id=old-open") || strings.Contains(byQuery, "id=urgent-open") {
		t.Fatalf("source+query filter mismatch:\n%s", byQuery)
	}

	detail := FormatDetail(items[1])
	for _, want := range []string{
		"id: urgent-open", "status: open", "source: Feishu (lark)", "title: Production alert",
		"sender: Alice", "folder: work/alerts", "tier: action", "flags: urgent",
		"handling: waiting", "follow_next: Confirm mitigation", "parent: todo td-1",
		"recap:\nDatabase latency spike", "suggestion: kind=reply · Acknowledge alert", "Investigating now.",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail missing %q:\n%s", want, detail)
		}
	}
}
