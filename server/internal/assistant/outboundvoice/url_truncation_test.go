package outboundvoice

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestCheckOutboundTextURLTruncation(t *testing.T) {
	sourceA := []string{
		"https://tracker.example.com/item?id=98765&view=detail",
		"https://tracker.example.com/item?id=98766&view=detail",
	}
	sourceB := []string{
		"https://tracker.example.com/item?id=98767&view=detail",
		"https://tracker.example.com/item?id=98768&view=detail",
		"https://docs.example.test/doc/abc?sheet=s1&utm_source=share",
	}

	err := CheckOutboundTextURLTruncation(
		"Please review https://tracker.example.com/item and https://docs.example.test/doc/abc today.",
		sourceA,
		sourceB,
	)
	if !errors.Is(err, ErrURLQueryTruncated) {
		t.Fatalf("expected ErrURLQueryTruncated, got %v", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, AllowTruncatedURLParam+"=true") {
		t.Fatalf("error missing escape-hatch instruction: %s", msg)
	}
	if strings.Contains(msg, `\u0026`) || !strings.Contains(msg, "https://tracker.example.com/item?id=98765&view=detail") {
		t.Fatalf("error must render unescaped '&' in authoritative URLs: %s", msg)
	}
	idx := strings.Index(msg, "{")
	if idx < 0 {
		t.Fatalf("error missing structured JSON payload: %s", msg)
	}
	var parsed struct {
		Code          string `json:"code"`
		AllowParam    string `json:"allow_param"`
		TruncatedURLs []struct {
			URL               string   `json:"url"`
			MissingQueryKeys  []string `json:"missing_query_keys"`
			AuthoritativeURLs []string `json:"authoritative_urls"`
		} `json:"truncated_urls"`
	}
	if err := json.Unmarshal([]byte(msg[idx:]), &parsed); err != nil {
		t.Fatalf("structured JSON payload failed to unmarshal: %v (%s)", err, msg)
	}
	if parsed.Code != "url_query_truncated" || parsed.AllowParam != AllowTruncatedURLParam {
		t.Fatalf("unexpected header fields: %+v", parsed)
	}
	if len(parsed.TruncatedURLs) != 2 {
		t.Fatalf("expected 2 truncated URLs, got %+v", parsed.TruncatedURLs)
	}
	first := parsed.TruncatedURLs[0]
	if first.URL != "https://tracker.example.com/item" {
		t.Fatalf("first.URL = %q", first.URL)
	}
	if !slices.Equal(first.MissingQueryKeys, []string{"id", "view"}) {
		t.Fatalf("first.MissingQueryKeys = %v", first.MissingQueryKeys)
	}
	wantFirstAuth := []string{
		"https://tracker.example.com/item?id=98765&view=detail",
		"https://tracker.example.com/item?id=98766&view=detail",
		"https://tracker.example.com/item?id=98767&view=detail",
	}
	if !slices.Equal(first.AuthoritativeURLs, wantFirstAuth) {
		t.Fatalf("first.AuthoritativeURLs = %v, want %v", first.AuthoritativeURLs, wantFirstAuth)
	}
	second := parsed.TruncatedURLs[1]
	if second.URL != "https://docs.example.test/doc/abc" || !slices.Equal(second.MissingQueryKeys, []string{"sheet"}) {
		t.Fatalf("unexpected second entry: %+v", second)
	}

	// Clean full URL (even with tracking params removed) passes cleanly.
	if err := CheckOutboundTextURLTruncation(
		"Check https://tracker.example.com/item?id=98765&view=detail and https://docs.example.test/doc/abc?sheet=s1",
		sourceA,
		sourceB,
	); err != nil {
		t.Fatalf("expected clean full URLs to pass, got %v", err)
	}
}

func TestPrePrepareTargetExcludedByVisibility(t *testing.T) {
	cfg := &assistantwire.InboxVisibilityConfig{
		Sources:     []string{"larkcli"},
		Chats:       []string{"oc_hidden_group"},
		DirectChats: true,
	}
	if !PrePrepareTargetExcludedByVisibility(cfg, "larkcli", "oc_hidden_group") {
		t.Fatal("exact excluded chat must match")
	}
	if !PrePrepareTargetExcludedByVisibility(cfg, "larkcli", "larkcli:chat:oc_hidden_group") {
		t.Fatal("canonical larkcli:chat alias must match")
	}
	if !PrePrepareTargetExcludedByVisibility(cfg, "lark", "chat:oc_hidden_group") {
		t.Fatal("lark chat: alias must match larkcli visibility rule")
	}
	if !PrePrepareTargetExcludedByVisibility(cfg, "lark", "oc_hidden_group") {
		t.Fatal("lark family bare target must match larkcli visibility rule")
	}
	if PrePrepareTargetExcludedByVisibility(cfg, "larkcli", "oc_allowed_group") {
		t.Fatal("non-excluded group must not be blocked pre-prepare even when DirectChats=true")
	}
	if PrePrepareTargetExcludedByVisibility(cfg, "mail", "oc_hidden_group") {
		t.Fatal("unrelated source must not match larkcli-only visibility rule")
	}
	if PrePrepareTargetExcludedByVisibility(&assistantwire.InboxVisibilityConfig{DirectChats: true}, "larkcli", "oc_any") {
		t.Fatal("DirectChats without explicit Chats must not block pre-prepare before chat scope is known")
	}
}
