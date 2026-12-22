package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Native Aliyun Drive web API client.
//
// All calls go to Alibaba domains only (api/auth/user.aliyundrive.com). This
// replaces the aliyunpan CLI for the file/share tools so the extension has no
// runtime dependency on tickstep or any third-party relay. The protocol is the
// same public web protocol used by www.aliyundrive.com; it is NOT the formal
// open-platform OAuth flow.

const (
	webAPIBase   = "https://api.aliyundrive.com"
	webAuthBase  = "https://auth.aliyundrive.com"
	webUserBase  = "https://user.aliyundrive.com"
	webUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"
)

// webTokenRecord is the persisted credential set (0600).
type webTokenRecord struct {
	AccessToken   string    `json:"access_token"`
	RefreshToken  string    `json:"refresh_token"`
	TokenType     string    `json:"token_type,omitempty"`
	UserID        string    `json:"user_id,omitempty"`
	Nickname      string    `json:"nickname,omitempty"`
	UserName      string    `json:"user_name,omitempty"`
	DefaultDrive  string    `json:"default_drive_id,omitempty"`
	ResourceDrive string    `json:"resource_drive_id,omitempty"`
	ExpireAt      time.Time `json:"expire_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

func (t *webTokenRecord) valid() bool {
	return t != nil && t.AccessToken != "" && time.Now().Before(t.ExpireAt.Add(-60*time.Second))
}

// webClient is a minimal JSON client with automatic refresh.
type webClient struct {
	mu       sync.Mutex
	store    *tokenStore
	http     *http.Client
	now      func() time.Time
	deviceID string

	// Base URLs are overridable in tests.
	apiBase    string
	userBase   string
	refreshURL string
}

func newWebClient(store *tokenStore) *webClient {
	return &webClient{
		store:      store,
		http:       &http.Client{Timeout: 60 * time.Second},
		now:        time.Now,
		apiBase:    webAPIBase,
		userBase:   webUserBase,
		refreshURL: webAPIBase + "/token/refresh",
	}
}

// workDrive returns the drive the extension should operate on.
//
// Aliyun Drive accounts expose two personal drives: the "backup" drive whose id
// is the token's default_drive_id, and the "resource" drive
// (resource_drive_id) that backs the web app's "All files" view. Share-link
// creation is server-gated on the backup drive (403 "upgrade your client"),
// while the resource drive accepts permanent password shares with the same web
// token and headers. Live account verification (2026-12-18) proved the gate is
// drive-scoped, not client-fingerprint-scoped. Prefer the resource drive and
// fall back to the token default for accounts that lack the field.
func (r *webTokenRecord) workDrive() string {
	return firstNonEmpty(r.ResourceDrive, r.DefaultDrive)
}

// resolveWorkDrive returns the preferred working drive, discovering
// resource_drive_id from the user host on first use and persisting it. It
// never blocks operations on discovery failure: callers fall back to the token
// default drive.
func (c *webClient) resolveWorkDrive(ctx context.Context) (string, *webTokenRecord, error) {
	rec, err := c.token(ctx)
	if err != nil {
		return "", nil, err
	}
	if id := rec.workDrive(); id != "" && rec.ResourceDrive != "" {
		return id, rec, nil
	}
	if raw, perr := c.getUserInfoRaw(ctx); perr == nil {
		var u struct {
			ResourceDriveID string `json:"resource_drive_id"`
		}
		if jsonUnmarshal(raw, &u) == nil && u.ResourceDriveID != "" {
			rec.ResourceDrive = u.ResourceDriveID
			// Best-effort persistence; a failure here only costs a rediscovery.
			_ = c.store.saveWeb(rec)
			return u.ResourceDriveID, rec, nil
		}
	}
	return rec.workDrive(), rec, nil
}

func (c *webClient) base() string {
	if c.apiBase != "" {
		return c.apiBase
	}
	return webAPIBase
}

// token returns a valid access token, refreshing when close to expiry.
func (c *webClient) token(ctx context.Context) (*webTokenRecord, error) {
	rec, err := c.store.loadWeb()
	if err != nil {
		return nil, err
	}
	if rec.valid() {
		return rec, nil
	}
	if rec.RefreshToken == "" {
		return nil, fmt.Errorf("access token expired and no refresh token; please log in again")
	}
	return c.refresh(ctx, rec)
}

// refresh exchanges the refresh token for a new token set.
func (c *webClient) refresh(ctx context.Context, old *webTokenRecord) (*webTokenRecord, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Another goroutine may have refreshed while we waited.
	if cur, err := c.store.loadWeb(); err == nil && cur.valid() {
		return cur, nil
	}
	payload := map[string]any{"refresh_token": old.RefreshToken}
	body, err := c.postJSON(ctx, c.refreshURL, "", payload, nil)
	if err != nil {
		return nil, fmt.Errorf("refresh token: %w", err)
	}
	var rr struct {
		AccessToken    string `json:"access_token"`
		RefreshToken   string `json:"refresh_token"`
		TokenType      string `json:"token_type"`
		UserID         string `json:"user_id"`
		NickName       string `json:"nick_name"`
		UserName       string `json:"user_name"`
		DefaultDriveID string `json:"default_drive_id"`
		ExpiresIn      int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &rr); err != nil {
		return nil, fmt.Errorf("decode refresh response: %w", err)
	}
	if rr.AccessToken == "" {
		return nil, fmt.Errorf("refresh response had no access token")
	}
	expires := rr.ExpiresIn
	if expires <= 0 {
		expires = 7200
	}
	rec := &webTokenRecord{
		AccessToken:   rr.AccessToken,
		RefreshToken:  firstNonEmpty(rr.RefreshToken, old.RefreshToken),
		TokenType:     firstNonEmpty(rr.TokenType, "Bearer"),
		UserID:        firstNonEmpty(rr.UserID, old.UserID),
		Nickname:      firstNonEmpty(rr.NickName, old.Nickname),
		UserName:      firstNonEmpty(rr.UserName, old.UserName),
		DefaultDrive:  firstNonEmpty(rr.DefaultDriveID, old.DefaultDrive),
		ResourceDrive: firstNonEmpty(old.ResourceDrive),
		ExpireAt:      c.now().Add(time.Duration(expires) * time.Second),
		UpdatedAt:     c.now(),
	}
	if err := c.store.saveWeb(rec); err != nil {
		return nil, err
	}
	return rec, nil
}

// apiError is the Aliyun Drive error envelope.
type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Status  int
}

func (e *apiError) Error() string {
	return fmt.Sprintf("alipan api %s: %s", e.Code, e.Message)
}

// postJSON performs an authenticated JSON POST and returns the raw body.
func (c *webClient) postJSON(ctx context.Context, url string, token string, payload any, extra map[string]string) ([]byte, error) {
	var rdr io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", webUserAgent)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Content-Type", "application/json;charset=UTF-8")
	req.Header.Set("Referer", "https://www.aliyundrive.com/")
	req.Header.Set("Origin", "https://www.aliyundrive.com")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return raw, &apiError{Status: resp.StatusCode, Code: "http_error", Message: clip(string(raw), 300)}
	}
	// Aliyun returns 200 with a code/message on business errors.
	var probe struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &probe) == nil && probe.Code != "" &&
		!strings.EqualFold(probe.Code, "OK") && probe.Code != "Success" {
		return raw, &apiError{Status: resp.StatusCode, Code: probe.Code, Message: probe.Message}
	}
	return raw, nil
}

// doAuthenticated gets a valid token and calls postJSON, refreshing once on
// token-expired business errors.
func (c *webClient) do(ctx context.Context, url string, payload any) ([]byte, *webTokenRecord, error) {
	rec, err := c.token(ctx)
	if err != nil {
		return nil, nil, err
	}
	raw, err := c.postJSON(ctx, url, rec.AccessToken, payload, nil)
	if err != nil {
		if ae, ok := err.(*apiError); ok && isTokenExpiredCode(ae.Code) {
			rec2, rerr := c.refresh(ctx, rec)
			if rerr != nil {
				return raw, rec, err
			}
			raw, err = c.postJSON(ctx, url, rec2.AccessToken, payload, nil)
			return raw, rec2, err
		}
		return raw, rec, err
	}
	return raw, rec, nil
}

func isTokenExpiredCode(code string) bool {
	switch strings.ToLower(code) {
	case "accesstokenexpired", "invalidaccesstoken", "tokenexpired", "unauthorized":
		return true
	}
	return strings.Contains(strings.ToLower(code), "token") && strings.Contains(strings.ToLower(code), "expired")
}
