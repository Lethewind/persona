package artifactrules

import (
	"strings"
	"testing"
)

func TestIsPublicStateRoute(t *testing.T) {
	if !IsPublicStateRoute(PublicSitePrefix+strings.Repeat("a", 43)+"/__state/_session") ||
		!IsPublicStateRoute(PublicPreviewPrefix+strings.Repeat("a", 43)+"/__state/mine/list") ||
		IsPublicStateRoute(PublicSitePrefix+strings.Repeat("a", 43)+"/index.html") ||
		IsPublicStateRoute("/api/v1/artifacts/x/state") {
		t.Fatal("IsPublicStateRoute")
	}
}

func TestIsHTMLRequestPath(t *testing.T) {
	for rel, want := range map[string]bool{
		"":            true,
		"dir/":        true,
		"index.html":  true,
		"page.HTM":    true,
		"notes/guide": true,
		"app.js":      false,
		"data.json":   false,
	} {
		if got := IsHTMLRequestPath(rel); got != want {
			t.Errorf("IsHTMLRequestPath(%q) = %v, want %v", rel, got, want)
		}
	}
}
