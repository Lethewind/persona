package x

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type bearerSecrets struct{ raw []byte }

func (s *bearerSecrets) Load(context.Context) ([]byte, error) { return s.raw, nil }
func (s *bearerSecrets) Save(_ context.Context, b []byte) error {
	s.raw = append([]byte(nil), b...)
	return nil
}
func (s *bearerSecrets) Delete(context.Context) error { s.raw = nil; return nil }

func TestBearerLoginUsesPublicAccountAndPreservesEscapes(t *testing.T) {
	token := "synthetic%2Fbearer%3Dtoken"
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/2/users/by/username/example" || r.Header.Get("Authorization") != "Bearer "+token {
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(401)
			return
		}
		_, _ = w.Write([]byte(`{"data":{"id":"1234","username":"example"}}`))
	}))
	defer server.Close()
	c := New(Settings{Handles: []string{"@example"}, FeedSource: FeedOff}, Options{Base: server.URL, Locale: "en"})
	secrets := &bearerSecrets{}
	c.UseSecrets(secrets)
	prompt, err := c.LoginStep(context.Background(), "", nil)
	if err != nil || len(prompt.Fields) != 1 || prompt.Fields[0].Name != "bearer_token" {
		t.Fatalf("prompt: %+v %v", prompt, err)
	}
	prompt, err = c.LoginStep(context.Background(), "bearer", map[string]string{"bearer_token": "  bEaReR " + token + "  "})
	if err != nil || !prompt.Done {
		t.Fatalf("login: %+v %v", prompt, err)
	}
	if strings.Contains(prompt.Account, token) {
		t.Fatal("token leaked")
	}
	if err := c.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if requests != 1 {
		t.Fatalf("bearer called user-specific endpoints: %d requests", requests)
	}
	if !strings.Contains(string(secrets.raw), token) {
		t.Fatal("token was decoded or not persisted")
	}
	restored := New(Settings{}, Options{Base: server.URL, Locale: "en"})
	restored.UseSecrets(secrets)
	restored.Load(context.Background())
	if !restored.keys.complete() {
		t.Fatal("bearer sign-in not restored")
	}
}
