package knowledge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

func TestKBListAndRecentRPCRespectCanceledContext(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	kbEng(t, s) // open the store before canceling so the list path is reachable.

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.kbListRPC(ctx, assistantwire.KBListParams{Kind: assistantwire.KBEntityKind(kb.KindDoc)}); err == nil {
		t.Fatal("kb.list succeeded with a canceled context")
	}
	if _, err := s.kbRecentRPC(ctx, assistantwire.KBRecentParams{Since: "2026-01-01T00:00:00Z"}); err == nil {
		t.Fatal("kb.recent succeeded with a canceled context")
	}
}

func TestKBHTTPListRespectsCanceledContext(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	kbEng(t, s)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/kb/docs", nil).WithContext(ctx)
	req.Header.Set(assistantwire.RoleHeader, "full")
	rec := httptest.NewRecorder()
	serveHTTP(s, rec, req)
	if strings.Contains(rec.Body.String(), `"items"`) {
		t.Fatalf("canceled HTTP list wrote a result: %d %s", rec.Code, rec.Body.String())
	}
}
