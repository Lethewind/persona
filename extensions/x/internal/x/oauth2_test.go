package x

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/x/internal/connector"
)

func TestOAuth2PKCEAndSerializedRefresh(t *testing.T) {
	for _, mode := range []string{"oauth2", "oauth2_confidential"} {
		t.Run(mode, func(t *testing.T) {
			var refreshes atomic.Int32
			var verifier string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/2/oauth2/token":
					if err := r.ParseForm(); err != nil {
						t.Error(err)
					}
					if r.Form.Get("client_id") != "synthetic-client" {
						t.Error("client ID lost")
					}
					if mode == "oauth2_confidential" {
						id, secret, ok := r.BasicAuth()
						if !ok || id != "synthetic-client" || secret != "synthetic-secret" {
							t.Error("missing confidential authentication")
						}
					} else if r.Header.Get("Authorization") != "" {
						t.Error("public client sent Basic authentication")
					}
					if r.Form.Get("grant_type") == "authorization_code" {
						verifier = r.Form.Get("code_verifier")
						if len(verifier) != 43 || r.Form.Get("redirect_uri") != "https://example.com/api/v1/auth/oauth/callback" || r.Form.Get("code") != "synthetic-code" {
							t.Error("invalid code exchange")
						}
						fmt.Fprint(w, `{"access_token":"synthetic-access","refresh_token":"synthetic-refresh","expires_in":7200,"token_type":"bearer"}`)
					} else {
						refreshes.Add(1)
						if r.Form.Get("refresh_token") != "synthetic-refresh" {
							t.Error("wrong refresh token")
						}
						fmt.Fprint(w, `{"access_token":"rotated-access","refresh_token":"rotated-refresh","expires_in":7200,"token_type":"bearer"}`)
					}
				case "/2/users/me":
					fmt.Fprint(w, `{"data":{"id":"1234","username":"example","name":"Example"}}`)
				case "/2/test":
					if r.Header.Get("Authorization") != "Bearer rotated-access" {
						t.Error("stale token used")
					}
					fmt.Fprint(w, `{}`)
				default:
					t.Errorf("unexpected endpoint %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			c := New(Settings{AuthMode: mode}, Options{Base: server.URL, Locale: "en"})
			secrets := &bearerSecrets{}
			c.UseSecrets(secrets)
			ctx := connector.WithLoginCallbackURL(context.Background(), "https://example.com/api/v1/auth/oauth/callback")
			prompt, err := c.LoginStep(ctx, "", nil)
			wantFields := 1
			if mode == "oauth2_confidential" {
				wantFields = 2
			}
			if err != nil || len(prompt.Fields) != wantFields {
				t.Fatalf("credential fields: %+v %v", prompt, err)
			}
			prompt, err = c.LoginStep(ctx, "oauth2_client", map[string]string{"client_id": "synthetic-client", "client_secret": "synthetic-secret"})
			if err != nil || prompt.Kind != "oauth2" || len(prompt.State) != 43 {
				t.Fatalf("PKCE prompt %+v %v", prompt, err)
			}
			auth, _ := url.Parse(prompt.URL)
			bad, err := c.LoginStep(ctx, "oauth2_code", map[string]string{"code": "synthetic-code", "state": "wrong-state"})
			if err != nil || bad.Done || bad.Error == "" {
				t.Fatal("wrong state accepted")
			}
			done, err := c.LoginStep(ctx, "oauth2_code", map[string]string{"code": "synthetic-code", "state": prompt.State})
			if err != nil || !done.Done || done.Account != "@example" {
				t.Fatalf("exchange %+v %v", done, err)
			}
			hash := sha256.Sum256([]byte(verifier))
			if auth.Query().Get("code_challenge") != base64.RawURLEncoding.EncodeToString(hash[:]) || auth.Query().Get("code_challenge_method") != "S256" {
				t.Fatal("PKCE mismatch")
			}
			c.mu.Lock()
			c.keys.ExpiresAt = time.Now().Add(-time.Minute)
			old := c.keys
			c.mu.Unlock()
			var wg sync.WaitGroup
			for range 8 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					var out any
					if err := c.api.get(context.Background(), old, "/2/test", nil, &out); err != nil {
						t.Error(err)
					}
				}()
			}
			wg.Wait()
			if refreshes.Load() != 1 {
				t.Fatalf("refresh count %d", refreshes.Load())
			}
			var restored signIn
			if err := json.Unmarshal(secrets.raw, &restored); err != nil || restored.RefreshToken != "rotated-refresh" {
				t.Fatal("rotated refresh token not persisted")
			}
		})
	}
}

func TestOAuthExchangeCannotSignInAfterLogout(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/2/oauth2/token" {
			close(started)
			<-release
			fmt.Fprint(w, `{"access_token":"synthetic-access","refresh_token":"synthetic-refresh","expires_in":7200,"token_type":"bearer"}`)
			return
		}
		fmt.Fprint(w, `{"data":{"id":"1234","username":"example"}}`)
	}))
	defer server.Close()
	c := New(Settings{AuthMode: "oauth2"}, Options{Base: server.URL, Locale: "en"})
	secrets := &bearerSecrets{}
	c.UseSecrets(secrets)
	ctx := connector.WithLoginCallbackURL(context.Background(), "https://example.com/api/v1/auth/oauth/callback")
	prompt, err := c.LoginStep(ctx, "oauth2_client", map[string]string{"client_id": "synthetic-client"})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan connector.Prompt, 1)
	go func() {
		result, _ := c.LoginStep(ctx, "oauth2_code", map[string]string{"code": "synthetic-code", "state": prompt.State})
		done <- result
	}()
	<-started
	if err := c.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	close(release)
	result := <-done
	if result.Done || result.Error == "" || c.keys.complete() || len(secrets.raw) != 0 {
		t.Fatal("stale callback restored sign-in")
	}
}

type retryRefreshSecrets struct {
	bearerSecrets
	attempts int
}

func (s *retryRefreshSecrets) Save(ctx context.Context, raw []byte) error {
	s.attempts++
	if s.attempts == 1 {
		return fmt.Errorf("synthetic save failure")
	}
	return s.bearerSecrets.Save(ctx, raw)
}

func TestRefreshRetriesPersistenceWithoutReusingRotatedToken(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/2/oauth2/token" {
			t.Error("unexpected endpoint")
		}
		fmt.Fprint(w, `{"access_token":"rotated-access","refresh_token":"rotated-refresh","expires_in":7200,"token_type":"bearer"}`)
	}))
	defer server.Close()
	c := New(Settings{AuthMode: "oauth2"}, Options{Base: server.URL, Locale: "en"})
	old := Keys{AuthMode: "oauth2", ClientID: "synthetic-client", AccessToken: "expired-access", RefreshToken: "old-refresh", ExpiresAt: time.Now().Add(-time.Hour)}
	c.keys = old
	c.me = Account{ID: "1234"}
	secrets := &retryRefreshSecrets{}
	c.UseSecrets(secrets)
	if _, err := c.refreshOAuth(context.Background(), old, false); err == nil {
		t.Fatal("save failure ignored")
	}
	if c.keys.AccessToken != "expired-access" {
		t.Fatal("unpersisted token published")
	}
	next, err := c.refreshOAuth(context.Background(), old, false)
	if err != nil || next.RefreshToken != "rotated-refresh" || requests != 1 || secrets.attempts != 2 {
		t.Fatalf("rotation replay: requests=%d attempts=%d err=%v", requests, secrets.attempts, err)
	}
}

func TestOAuth401RefreshesOnceAndRetries(t *testing.T) {
	refreshes, reads := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/2/oauth2/token" {
			refreshes++
			fmt.Fprint(w, `{"access_token":"rotated-access","refresh_token":"rotated-refresh","expires_in":7200,"token_type":"bearer"}`)
			return
		}
		reads++
		if r.Header.Get("Authorization") == "Bearer old-access" {
			w.WriteHeader(401)
			return
		}
		if r.Header.Get("Authorization") != "Bearer rotated-access" {
			t.Error("wrong retry credential")
		}
		fmt.Fprint(w, `{}`)
	}))
	defer server.Close()
	c := New(Settings{AuthMode: "oauth2"}, Options{Base: server.URL})
	old := Keys{AuthMode: "oauth2", ClientID: "synthetic-client", AccessToken: "old-access", RefreshToken: "old-refresh", ExpiresAt: time.Now().Add(time.Hour)}
	c.keys = old
	c.UseSecrets(&bearerSecrets{})
	var result any
	if err := c.api.get(context.Background(), old, "/2/test", nil, &result); err != nil {
		t.Fatal(err)
	}
	if reads != 2 || refreshes != 1 {
		t.Fatalf("reads=%d refreshes=%d", reads, refreshes)
	}
}
