package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestVerifiedAccountChangeClearsListAndDetailCaches(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ") == newToken {
			_, _ = w.Write([]byte(`{"login":"bob","id":2}`))
			return
		}
		_, _ = w.Write([]byte(`{"login":"alice","id":1}`))
	}))
	t.Cleanup(srv.Close)
	m := &machine{tokens: []string{oldToken}}
	c := New(Config{Auth: AuthConfig{FromMachine: "mac"}}, "Mac", m.fetch)
	c.api = srv.URL
	c.dataDir = t.TempDir()
	ctx := context.Background()
	c.check(ctx)
	if c.Status(ctx).Account != "alice" {
		t.Fatalf("first account: %+v", c.Status(ctx))
	}
	c.lists.mu.Lock()
	c.lists.tabs = map[string]pageList{TabMine: {at: time.Now(), entries: []Entry{{Title: "Alice's private PR"}}}}
	c.lists.mu.Unlock()
	c.etags.mu.Lock()
	c.etags.m = map[string]*etagEntry{"/repos/example-org/example-repo/pulls/12/reviews": {body: []byte(`[{"id":1}]`)}}
	c.etags.mu.Unlock()

	before := c.AuthEpoch()
	c.token = newToken
	c.check(ctx)
	if c.Status(ctx).Account != "bob" || c.AuthEpoch() == before {
		t.Fatalf("second account: %+v epoch %d -> %d", c.Status(ctx), before, c.AuthEpoch())
	}
	c.lists.mu.Lock()
	lists := len(c.lists.tabs)
	c.lists.mu.Unlock()
	c.etags.mu.Lock()
	etags := len(c.etags.m)
	c.etags.mu.Unlock()
	if lists != 0 || etags != 0 {
		t.Fatalf("account change left %d lists and %d detail responses", lists, etags)
	}
}

func TestSelectedMachineOnlineRefetchesItsChangedLogin(t *testing.T) {
	m := &machine{tokens: []string{oldToken, newToken}}
	c := newTest(t, m, oldToken, newToken)
	ctx := context.Background()
	c.check(ctx)
	if m.fetched != 1 || c.token != oldToken {
		t.Fatalf("initial fetch %d, token cached %v", m.fetched, c.token == oldToken)
	}
	c.MachineOnline("another")
	if c.token != oldToken {
		t.Fatal("another machine cleared the selected login")
	}
	c.MachineOnline("mac")
	if c.token != "" {
		t.Fatal("the selected machine's reconnect left the old token in memory")
	}
	c.check(ctx)
	if m.fetched != 2 || c.token != newToken {
		t.Fatalf("reconnect fetch %d, new token %v", m.fetched, c.token == newToken)
	}
}
