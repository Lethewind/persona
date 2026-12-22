package x

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/x/internal/connector"
)

type oauthAttempt struct {
	version                   uint64
	keys                      Keys
	state, verifier, callback string
	expires                   time.Time
	manual                    bool
}

func randomOAuth() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func (c *Connector) oauthCredentials(message string) connector.Prompt {
	fields := []connector.Field{{Name: "client_id", Label: "Client ID"}}
	if c.cfg.AuthMode == "oauth2_confidential" {
		fields = append(fields, connector.Field{Name: "client_secret", Label: "Client Secret", Secret: true})
	}
	return connector.Prompt{Step: "oauth2_client", Fields: fields, Error: message}
}

func (c *Connector) oauthPrompt(a *oauthAttempt) connector.Prompt {
	hash := sha256.Sum256([]byte(a.verifier))
	query := url.Values{"response_type": {"code"}, "client_id": {a.keys.ClientID}, "redirect_uri": {a.callback}, "scope": {"tweet.read users.read follows.read bookmark.read offline.access"}, "state": {a.state}, "code_challenge": {base64.RawURLEncoding.EncodeToString(hash[:])}, "code_challenge_method": {"S256"}}
	p := connector.Prompt{Step: "oauth2_code", Kind: "oauth2", State: a.state, ExpiresAt: a.expires, URL: "https://x.com/i/oauth2/authorize?" + query.Encode(), Link: a.callback, Interval: 2}
	if a.manual {
		p.Kind = ""
		p.Fields = []connector.Field{{Name: "response", Label: c.tx.callbackResponse}}
		p.Link = p.URL
		p.LinkText = c.tx.openAuthorization
	}
	return p
}

func (c *Connector) loginOAuth2(ctx context.Context, step string, values map[string]string) (connector.Prompt, error) {
	if step == "" {
		c.tokenMu.Lock()
		c.mu.Lock()
		c.oauthPending = nil
		c.oauthVersion++
		c.mu.Unlock()
		c.tokenMu.Unlock()
		return c.oauthCredentials(""), nil
	}
	if step == "oauth2_client" {
		k := Keys{AuthMode: c.cfg.AuthMode, ClientID: strings.TrimSpace(values["client_id"]), ClientSecret: strings.TrimSpace(values["client_secret"])}
		if k.ClientID == "" || (k.AuthMode == "oauth2_confidential" && k.ClientSecret == "") {
			return c.oauthCredentials(c.tx.missing), nil
		}
		callback := connector.LoginCallbackURL(ctx)
		manual := callback == ""
		a := &oauthAttempt{keys: k, callback: callback, manual: manual, expires: c.now().Add(3 * time.Minute)}
		var err error
		a.state, err = randomOAuth()
		if err != nil {
			return connector.Prompt{}, err
		}
		a.verifier, err = randomOAuth()
		if err != nil {
			return connector.Prompt{}, err
		}
		c.tokenMu.Lock()
		c.mu.Lock()
		c.oauthVersion++
		a.version = c.oauthVersion
		c.oauthPending = a
		c.mu.Unlock()
		c.tokenMu.Unlock()
		if manual {
			return connector.Prompt{Step: "oauth2_redirect", Fields: []connector.Field{{Name: "redirect_uri", Label: "Redirect URI"}}}, nil
		}
		return c.oauthPrompt(a), nil
	}
	c.mu.Lock()
	a := c.oauthPending
	c.mu.Unlock()
	if a == nil || !c.now().Before(a.expires) {
		return c.oauthCredentials(c.tx.authorizationExpired), nil
	}
	if step == "oauth2_redirect" {
		callback := strings.TrimSpace(values["redirect_uri"])
		u, err := url.Parse(callback)
		if err != nil || strings.ContainsAny(callback, "\r\n\t \\") || u.User != nil || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1"))) {
			return connector.Prompt{Step: step, Fields: []connector.Field{{Name: "redirect_uri", Label: "Redirect URI"}}, Error: c.tx.unreachable}, nil
		}
		c.mu.Lock()
		if c.oauthPending != a {
			c.mu.Unlock()
			return c.oauthCredentials(c.tx.authorizationExpired), nil
		}
		copyAttempt := *a
		copyAttempt.callback = callback
		c.oauthPending = &copyAttempt
		c.mu.Unlock()
		return c.oauthPrompt(&copyAttempt), nil
	}
	if step != "oauth2_code" {
		return c.oauthCredentials(c.tx.authorizationExpired), nil
	}
	if len(values) == 0 {
		return c.oauthPrompt(a), nil
	}
	code, state := values["code"], values["state"]
	if a.manual {
		raw := strings.TrimSpace(values["response"])
		if u, err := url.Parse(raw); err == nil && u.Scheme != "" {
			code = u.Query().Get("code")
			state = u.Query().Get("state")
		} else {
			code = raw
			state = a.state
		}
	}
	if code == "" || subtle.ConstantTimeCompare([]byte(state), []byte(a.state)) != 1 {
		p := c.oauthPrompt(a)
		p.Error = c.tx.wrongKeys
		return p, nil
	}
	c.mu.Lock()
	if c.oauthPending != a {
		c.mu.Unlock()
		return c.oauthCredentials(c.tx.authorizationExpired), nil
	}
	c.oauthPending = nil
	c.mu.Unlock()
	k, err := c.exchangeOAuth(ctx, a.keys, url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {a.callback}, "code_verifier": {a.verifier}})
	if err != nil {
		return c.oauthCredentials(c.connectionError(err)), nil
	}
	var me oneUser
	if err := c.api.getOnce(ctx, k, "/2/users/me", url.Values{"user.fields": {"id,name,username"}}, &me); err != nil {
		return c.oauthCredentials(c.connectionError(err)), nil
	}
	if me.Data == nil || !validID(me.Data.ID) || me.Data.Username == "" {
		return c.oauthCredentials(c.tx.wrongKeys), nil
	}
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	c.mu.Lock()
	current := c.oauthVersion == a.version
	c.mu.Unlock()
	if !current {
		return c.oauthCredentials(c.tx.authorizationExpired), nil
	}
	return c.keepSignInLocked(ctx, signIn{Keys: k, UserID: me.Data.ID, Username: me.Data.Username, Name: me.Data.Name})
}

// exchangeOAuth never exposes token endpoint bodies or transport errors to the caller.
func (c *Connector) exchangeOAuth(ctx context.Context, k Keys, form url.Values) (Keys, error) {
	form.Set("client_id", k.ClientID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.api.base+"/2/oauth2/token", strings.NewReader(form.Encode()))
	if err != nil {
		return Keys{}, errUnauthorized
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if k.AuthMode == "oauth2_confidential" {
		req.SetBasicAuth(k.ClientID, k.ClientSecret)
	}
	resp, err := c.api.http.Do(req)
	if err != nil {
		return Keys{}, errors.New("X token exchange unavailable")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case 401, 400:
		return Keys{}, errUnauthorized
	case 402:
		return Keys{}, errCredits
	case 403:
		return Keys{}, errForbidden
	case 429:
		return Keys{}, &rateLimited{Until: c.api.resetOf(resp.Header)}
	}
	if resp.StatusCode/100 != 2 {
		return Keys{}, errors.New("X token exchange unavailable")
	}
	var token struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		TokenType    string `json:"token_type"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(&token); err != nil || token.AccessToken == "" || !strings.EqualFold(token.TokenType, "bearer") || token.ExpiresIn <= 0 || token.ExpiresIn > 86400*365 {
		return Keys{}, errUnauthorized
	}
	k.AccessToken = token.AccessToken
	if token.RefreshToken != "" {
		k.RefreshToken = token.RefreshToken
	}
	k.ExpiresAt = c.now().Add(time.Duration(token.ExpiresIn) * time.Second)
	return k, nil
}

// refreshOAuth serializes refresh token rotation with sign-in and sign-out, persisting before publishing new keys.
func (c *Connector) refreshOAuth(ctx context.Context, requested Keys, force bool) (Keys, error) {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	c.mu.Lock()
	k, me, s := c.keys, c.me, c.secrets
	c.mu.Unlock()
	if !k.oauth2() || k.ClientID != requested.ClientID {
		return Keys{}, errUnauthorized
	}
	if k.AccessToken != requested.AccessToken {
		return k, nil
	}
	if !force && c.pendingRefresh == nil && (k.ExpiresAt.IsZero() || c.now().Add(time.Minute).Before(k.ExpiresAt)) {
		return k, nil
	}
	if k.RefreshToken == "" || s == nil {
		return Keys{}, errUnauthorized
	}
	var next Keys
	if c.pendingRefresh != nil {
		next = *c.pendingRefresh
	} else {
		var err error
		next, err = c.exchangeOAuth(ctx, k, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {k.RefreshToken}})
		if err != nil {
			return Keys{}, err
		}
		c.pendingRefresh = &next
	}
	raw, _ := json.Marshal(signIn{Keys: next, UserID: me.ID, Username: me.Username, Name: me.Name})
	if err := s.Save(ctx, raw); err != nil {
		return Keys{}, errors.New("could not keep refreshed X credentials")
	}
	c.mu.Lock()
	c.keys = next
	c.pendingRefresh = nil
	c.mu.Unlock()
	return next, nil
}
