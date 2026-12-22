package meeting

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

func TestMatchesTitleAndArbitration(t *testing.T) {
	cfg := store.MeetingConfig{
		AutoJoin:        true,
		TitleKeywords:   []string{"评审", "Review"},
		ExcludeKeywords: []string{"1:1", "私密"},
	}
	if !MatchesTitle(cfg, "架构评审会") || !MatchesTitle(cfg, "Weekly Design Review") {
		t.Fatal("expected matching titles to pass")
	}
	if MatchesTitle(cfg, "架构评审 1:1") || MatchesTitle(cfg, "普通午饭") {
		t.Fatal("expected excluded or unmatched titles to be rejected")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "mt_live_1"}})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{}}})
		case "/open-apis/vc/v1/bots/leave":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer srv.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(st, nil, nil)
	c1 := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(srv.URL)
	c2 := feishu.NewClient("cli_2", "sec_2", "feishu").WithBaseURL(srv.URL)

	b1 := store.BotConfig{ID: "bot1", Name: "Bot 1"}
	b2 := store.BotConfig{ID: "bot2", Name: "Bot 2"}

	rec, err := mgr.JoinByNumber(context.Background(), b1, c1, "123456789", "", "Design Review")
	if err != nil || rec.MeetingID != "mt_live_1" {
		t.Fatalf("bot1 join failed: %+v, %v", rec, err)
	}
	// Second bot attempting to join the same meeting number must be arbitrated out.
	if _, err := mgr.JoinByNumber(context.Background(), b2, c2, "123456789", "", "Design Review"); err == nil {
		t.Fatal("expected single-bot arbitration error for second bot on same meeting")
	}

	_ = mgr.Leave(context.Background(), "bot1", "mt_live_1")
	time.Sleep(50 * time.Millisecond)
}
