package x

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPublicAccountsToolsAndBudget(t *testing.T) {
	userReads, postReads, searchReads, bookmarkReads := 0, 0, 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/2/users/by/username/example":
			userReads++
			fmt.Fprint(w, `{"data":{"id":"1234","username":"example","name":"Example"}}`)
			return
		case "/2/users/1234/tweets":
			postReads++
			if postReads == 2 && r.URL.Query().Get("since_id") != "123456" {
				t.Error("author cursor not used")
			}
		case "/2/tweets/search/recent":
			searchReads++
			if r.URL.Query().Get("query") != "(hello) (from:example)" {
				t.Error("author filter missing")
			}
		case "/2/users/1234/bookmarks":
			bookmarkReads++
		default:
			t.Errorf("user-specific or unexpected endpoint %s", r.URL.Path)
			w.WriteHeader(401)
			return
		}
		if postReads == 2 && r.URL.Path == "/2/users/1234/tweets" {
			fmt.Fprint(w, `{"data":[],"meta":{"result_count":0}}`)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"123456","author_id":"1234","text":"short","note_tweet":{"text":"whole long post"},"created_at":"2026-12-18T00:00:00Z"}],"includes":{"users":[{"id":"1234","username":"example","name":"Example"}]},"meta":{"newest_id":"123456","oldest_id":"123456","result_count":1}}`)
	}))
	defer server.Close()
	c := New(Settings{Handles: []string{"@Example", "example"}}, Options{Base: server.URL, DataDir: t.TempDir(), Now: func() time.Time { return time.Date(2026, 12, 18, 1, 0, 0, 0, time.UTC) }})
	c.keys = Keys{AuthMode: "bearer", BearerToken: "synthetic-bearer"}
	if err := c.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := c.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if userReads != 1 || postReads != 2 {
		t.Fatalf("cache or dedup failed: users=%d posts=%d", userReads, postReads)
	}
	var persisted syncState
	if err := c.store.read(fileState, &persisted); err != nil || persisted.Users["example"].ID != "1234" || persisted.Authors["example"].Since != "123456" {
		t.Fatalf("cache or cursor not persisted: %+v %v", persisted, err)
	}
	text, err := c.Call(context.Background(), "x_user_posts", json.RawMessage(`{"username":"@example"}`))
	if err != nil || !strings.Contains(text, "whole long post") || userReads != 1 {
		t.Fatalf("user posts: %q %v", text, err)
	}
	text, err = c.Call(context.Background(), "x_search", json.RawMessage(`{"query":"hello","handles":["@example"]}`))
	if err != nil || searchReads != 1 || !strings.Contains(text, "whole long post") {
		t.Fatalf("search: %q %v", text, err)
	}
	if _, err := c.Call(context.Background(), "x_bookmarks", nil); err == nil || bookmarkReads != 0 {
		t.Fatal("app bearer read bookmarks")
	}
	c.keys = Keys{AuthMode: "oauth2", ClientID: "synthetic-client", AccessToken: "synthetic-access"}
	c.me = Account{ID: "1234"}
	text, err = c.Call(context.Background(), "x_bookmarks", nil)
	if err != nil || bookmarkReads != 1 || !strings.Contains(text, "whole long post") {
		t.Fatalf("bookmarks: %q %v", text, err)
	}
	budget := 0
	c.cfg.DailyPostBudget = &budget
	if _, err := c.Call(context.Background(), "x_search", json.RawMessage(`{"query":"hello"}`)); err == nil || searchReads != 1 {
		t.Fatal("search exceeded budget")
	}
}
