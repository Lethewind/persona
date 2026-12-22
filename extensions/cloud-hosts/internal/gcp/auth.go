package gcp

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/cloud-hosts/internal/core"
)

// serviceKey is one service-account key and the access token it was last exchanged for. The token is the only thing
// the adapter keeps between calls: it is a credential, not what the vendor said of an instance.
type serviceKey struct {
	email   string
	keyID   string
	project string
	pemText string
	priv    *rsa.PrivateKey

	mu     sync.Mutex
	token  string
	expiry time.Time // when the token is no longer used (shortly before Google's own expiry)
	flight *tokenFlight
}

// tokenFlight is one refresh that callers arriving meanwhile wait for instead of asking again.
type tokenFlight struct {
	done  chan struct{}
	token string
	err   error
	// cancelled: the refresh failed because the caller that ran it gave up, not because Google said no; a waiter
	// whose own context is still alive tries again instead of taking that error.
	cancelled bool
}

// keyFile is the JSON of a service-account key; its token_uri is deliberately not read.
type keyFile struct {
	Type         string `json:"type"`
	ProjectID    string `json:"project_id"`
	PrivateKeyID string `json:"private_key_id"`
	PrivateKey   string `json:"private_key"`
	ClientEmail  string `json:"client_email"`
}

// parseKeys reads one key, a JSON array of keys, or keys one after another.
func parseKeys(text string) ([]*serviceKey, error) {
	if strings.TrimSpace(text) == "" {
		return nil, core.NotSignedIn("no Google Cloud service-account key is set up")
	}
	var raws []json.RawMessage
	dec := json.NewDecoder(strings.NewReader(text))
	for {
		var raw json.RawMessage
		err := dec.Decode(&raw)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, core.NotSignedIn("the Google Cloud service-account key is not valid JSON")
		}
		raw = bytes.TrimSpace(raw)
		if len(raw) > 0 && raw[0] == '[' {
			var arr []json.RawMessage
			if err := json.Unmarshal(raw, &arr); err != nil {
				return nil, core.NotSignedIn("the Google Cloud service-account key is not valid JSON")
			}
			raws = append(raws, arr...)
		} else {
			raws = append(raws, raw)
		}
	}
	var keys []*serviceKey
	seen := map[string]bool{}
	for i, raw := range raws {
		var f keyFile
		if err := json.Unmarshal(raw, &f); err != nil {
			return nil, core.NotSignedIn("Google Cloud key %d is not a JSON object", i+1)
		}
		if f.Type != "" && f.Type != "service_account" {
			return nil, core.NotSignedIn("Google Cloud key %d is not a service-account key", i+1)
		}
		if strings.TrimSpace(f.ClientEmail) == "" {
			return nil, core.NotSignedIn("Google Cloud key %d has no client_email", i+1)
		}
		if strings.TrimSpace(f.PrivateKey) == "" {
			return nil, core.NotSignedIn("Google Cloud key %d has no private_key", i+1)
		}
		priv, err := parsePrivateKey(f.PrivateKey)
		if err != nil {
			return nil, core.NotSignedIn("Google Cloud key %d: its private_key is not a usable RSA private key", i+1)
		}
		id := f.ClientEmail + "\x00" + f.PrivateKeyID
		if seen[id] {
			continue
		}
		seen[id] = true
		keys = append(keys, &serviceKey{email: strings.TrimSpace(f.ClientEmail), keyID: strings.TrimSpace(f.PrivateKeyID),
			project: strings.TrimSpace(f.ProjectID), pemText: f.PrivateKey, priv: priv})
	}
	if len(keys) == 0 {
		return nil, core.NotSignedIn("no Google Cloud service-account key is set up")
	}
	return keys, nil
}

// parsePrivateKey reads a PEM RSA key in PKCS#8 or PKCS#1.
func parsePrivateKey(text string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(text))
	if block == nil {
		return nil, errors.New("no PEM block")
	}
	if k, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		if r, ok := k.(*rsa.PrivateKey); ok {
			return r, nil
		}
		return nil, errors.New("not an RSA key")
	}
	return x509.ParsePKCS1PrivateKey(block.Bytes)
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// assertion is the signed JWT that asks aud for an access token of scope.
func (k *serviceKey) assertion(now time.Time, aud, scope string) (string, error) {
	hdr, err := json.Marshal(struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
		Kid string `json:"kid,omitempty"`
	}{"RS256", "JWT", k.keyID})
	if err != nil {
		return "", err
	}
	iat := now.Unix()
	claims, err := json.Marshal(struct {
		Iss   string `json:"iss"`
		Scope string `json:"scope"`
		Aud   string `json:"aud"`
		Iat   int64  `json:"iat"`
		Exp   int64  `json:"exp"`
	}{k.email, scope, aud, iat, iat + 3600})
	if err != nil {
		return "", err
	}
	signing := b64(hdr) + "." + b64(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, k.priv, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signing + "." + b64(sig), nil
}

// drop forgets tok when it is still the cached one (Google said it is no good).
func (k *serviceKey) drop(tok string) {
	k.mu.Lock()
	if k.token == tok {
		k.token, k.expiry = "", time.Time{}
	}
	k.mu.Unlock()
}

// current is the cached token ("" when there is none).
func (k *serviceKey) current() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.token
}

// oauthClient holds what Compute Engine and Cloud Run share: service-account keys, projects, OAuth2 token
// exchange/caching, secret scrubbing and authenticated HTTP calls.
type oauthClient struct {
	http     *http.Client
	now      func() time.Time
	base     string
	tokenURL string
	scope    string
	vendor   string
	keys     []*serviceKey
	accounts []*account
	byID     map[string]*account
	redact   *core.Redactor
	onJoin   func() // test hook: a caller joins a token refresh another caller runs
}

func newOAuthClient(serviceAccounts string, projects []string, httpClient *http.Client, now func() time.Time,
	base, defaultBase, tokenURL, scope, vendorName string) (*oauthClient, error) {
	keys, err := parseKeys(serviceAccounts)
	if err != nil {
		return nil, err
	}
	c := &oauthClient{
		http:     httpClient,
		now:      now,
		base:     strings.TrimSpace(base),
		tokenURL: strings.TrimSpace(tokenURL),
		scope:    scope,
		vendor:   vendorName,
		keys:     keys,
		byID:     map[string]*account{},
		redact:   &core.Redactor{},
	}
	if c.http == nil {
		c.http = core.NewHTTPClient(core.HTTPOptions{})
	}
	if c.now == nil {
		c.now = time.Now
	}
	if c.base == "" {
		c.base = defaultBase
	}
	if c.tokenURL == "" {
		c.tokenURL = DefaultTokenURL
	}
	if u, err := url.Parse(c.tokenURL); err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
		return nil, core.Failed("the configured token endpoint is not a usable URL")
	}
	if _, err := core.JoinURL(c.base, "", nil); err != nil {
		return nil, err
	}
	c.redact.Add(c.SecretValues()...)
	add := func(project string, k *serviceKey) error {
		if !projectRe.MatchString(project) {
			return core.NotSignedIn("a project named in the Google Cloud settings is not a valid project id")
		}
		if c.byID[project] == nil {
			acc := &account{project: project, key: k}
			c.byID[project] = acc
			c.accounts = append(c.accounts, acc)
		}
		return nil
	}
	for _, k := range keys {
		if k.project != "" {
			if err := add(k.project, k); err != nil {
				return nil, err
			}
		}
	}
	for _, p := range core.CleanList(projects) {
		if err := add(p, keys[0]); err != nil {
			return nil, err
		}
	}
	if len(c.accounts) == 0 {
		return nil, core.NotSignedIn("the service-account key names no project_id and no project is configured")
	}
	return c, nil
}

// SecretValues are the credentials the client holds: each key's private key PEM and its key id. The client email,
// project ids and endpoints are not credentials (Google's messages name them, and the console link carries the
// project); access tokens are removed by scrub while they are cached and by shape.
func (c *oauthClient) SecretValues() []string {
	var out []string
	for _, k := range c.keys {
		out = append(out, k.pemText, k.keyID)
	}
	return out
}

// token is an access token of k: the cached one while it is fresh, otherwise one refresh that concurrent callers
// share.
func (c *oauthClient) token(ctx context.Context, k *serviceKey) (string, error) {
	for {
		k.mu.Lock()
		if k.token != "" && c.now().Before(k.expiry) {
			tok := k.token
			k.mu.Unlock()
			return tok, nil
		}
		if f := k.flight; f != nil {
			k.mu.Unlock()
			if c.onJoin != nil {
				c.onJoin()
			}
			select {
			case <-f.done:
				if f.err != nil && f.cancelled && ctx.Err() == nil {
					continue
				}
				if f.err != nil {
					return "", f.err
				}
				return f.token, nil
			case <-ctx.Done():
				return "", core.AsError(ctx.Err())
			}
		}
		f := &tokenFlight{done: make(chan struct{})}
		k.flight = f
		k.mu.Unlock()

		tok, exp, err := c.fetchToken(ctx, k)
		k.mu.Lock()
		f.token, f.err = tok, err
		f.cancelled = err != nil && ctx.Err() != nil
		if err == nil {
			k.token, k.expiry = tok, exp
		}
		k.flight = nil
		k.mu.Unlock()
		close(f.done)
		if err != nil {
			return "", err
		}
		return tok, nil
	}
}

// fetchToken exchanges a fresh assertion at the token endpoint.
func (c *oauthClient) fetchToken(ctx context.Context, k *serviceKey) (string, time.Time, error) {
	loc := core.Locale(ctx)
	now := c.now()
	asr, err := k.assertion(now, c.tokenURL, c.scope)
	if err != nil {
		return "", time.Time{}, core.NotSignedIn("%s", core.T(loc, "The Google Cloud service-account key could not sign in.",
			"Google Cloud 服务账号密钥无法登录。"))
	}
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {asr}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", time.Time{}, core.Failed("%s", core.T(loc, "The sign-in request could not be written.", "无法生成登录请求。"))
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := core.Do(ctx, c.http, req)
	if err != nil {
		return "", time.Time{}, err
	}
	var ans struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(resp.Body, &ans)
	if !resp.OK() {
		desc := c.scrub(core.OneLine(ans.Description, 0))
		switch {
		case resp.Status == http.StatusTooManyRequests:
			return "", time.Time{}, core.RateLimited("%s", core.T(loc, "Google Cloud's sign-in is throttling requests; try again shortly.",
				"Google Cloud 登录请求过于频繁，请稍后再试。"))
		case ans.Error == "invalid_grant" || ans.Error == "invalid_client" || ans.Error == "unauthorized_client" ||
			ans.Error == "access_denied" || ans.Error == "invalid_scope" ||
			resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden:
			msg := core.T(loc, "Google Cloud did not accept the service-account key", "Google Cloud 不接受这个服务账号密钥")
			if desc != "" {
				msg += core.T(loc, ": ", "：") + desc
			}
			return "", time.Time{}, core.NotSignedIn("%s", msg)
		}
		return "", time.Time{}, core.StatusError(c.vendor+" sign-in", resp.Status, desc)
	}
	if ans.AccessToken == "" {
		return "", time.Time{}, core.Failed("%s", core.T(loc, "Google Cloud's sign-in answered without an access token.",
			"Google Cloud 登录没有返回访问令牌。"))
	}
	life := time.Duration(ans.ExpiresIn) * time.Second
	if life <= 0 {
		life = time.Hour
	}
	margin := 2 * time.Minute
	if margin > life/2 {
		margin = life / 2
	}
	return ans.AccessToken, now.Add(life - margin), nil
}

// call is one authenticated Google Cloud API request of acc; out receives the JSON answer.
func (c *oauthClient) call(ctx context.Context, acc *account, method, path string, q url.Values, body any, out any) error {
	tok, err := c.token(ctx, acc.key)
	if err != nil {
		return err
	}
	u, err := core.JoinURL(c.base, path, q) // path is escaped: see seg
	if err != nil {
		return err
	}
	var rd *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return core.Failed("%s", core.T(core.Locale(ctx), "The request could not be written.", "无法生成请求。"))
		}
		rd = bytes.NewReader(raw)
	} else if method == http.MethodPost || method == http.MethodPatch {
		rd = bytes.NewReader(nil)
	}
	var req *http.Request
	if rd != nil {
		req, err = http.NewRequestWithContext(ctx, method, u.String(), rd)
	} else {
		req, err = http.NewRequestWithContext(ctx, method, u.String(), nil)
	}
	if err != nil {
		return core.Failed("%s", core.T(core.Locale(ctx), "The request could not be written.", "无法生成请求。"))
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := core.Do(ctx, c.http, req)
	if err != nil {
		return err
	}
	if !resp.OK() {
		// The error is built while the token is still cached, so an echo of it is redacted, then the token goes.
		aerr := c.apiError(core.Locale(ctx), resp)
		if resp.Status == http.StatusUnauthorized {
			acc.key.drop(tok)
		}
		return aerr
	}
	return resp.JSON(out)
}
