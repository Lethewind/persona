package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	qrcode "github.com/skip2/go-qrcode"
)

// Aliyun Drive Open Platform (openapi.alipan.com) client.
//
// This is the formal OAuth route used to create private permanent shares,
// which the web-protocol share endpoint gates for non-official clients. The
// contract below follows the current public authorization-code/PKCE QR flow
// used by maintained Apache-2.0 clients (MoviePilot aliyunpan storage):
//
//	POST /oauth/authorize/qrcode            {client_id, scopes, code_challenge, ...}
//	GET  /oauth/qrcode/{sid}/status
//	POST /oauth/access_token                {client_id, grant_type, code, code_verifier}
//	POST /adrive/v1.0/openFile/createShare  {driveId, fileIdList, expiration, sharePwd}
//
// App credentials are hub secrets; tokens are stored 0600 in the data dir.

const openAPIBase = "https://openapi.alipan.com"

// openPlatformScopes are the minimum scopes for read/write files and shares.
var openPlatformScopes = []string{
	"user:base",
	"file:all:read",
	"file:all:write",
	"file:share:write",
}

type openTokenRecord struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	TokenType    string    `json:"token_type,omitempty"`
	ExpireAt     time.Time `json:"expire_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	UserID       string    `json:"user_id,omitempty"`
	DriveID      string    `json:"drive_id,omitempty"`
	Nickname     string    `json:"nickname,omitempty"`
}

func (t *openTokenRecord) valid() bool {
	return t != nil && t.AccessToken != "" && time.Now().Before(t.ExpireAt.Add(-60*time.Second))
}

type openCredentials struct {
	AppID     string
	AppSecret string
}

type openClient struct {
	base  string
	http  *http.Client
	creds openCredentials
	store *tokenStore
	now   func() time.Time
}

func newOpenClient(creds openCredentials, store *tokenStore) *openClient {
	return &openClient{
		base:  openAPIBase,
		http:  &http.Client{Timeout: 60 * time.Second},
		creds: creds,
		store: store,
		now:   time.Now,
	}
}

func (c *openClient) configured() bool { return strings.TrimSpace(c.creds.AppID) != "" }

// ---- QR authorization session (state lives in process memory) ----

type openQRChallenge struct {
	SID          string `json:"sid"`
	QRCodeURL    string `json:"qrCodeUrl"`
	CodeVerifier string `json:"code_verifier"`
}

type openAuthSession struct {
	mu      sync.Mutex
	client  *openClient
	status  string
	message string
	qrPath  string
	qr      *openQRChallenge
}

func newOpenAuthSession(c *openClient, dataDir string, now func() time.Time) *openAuthSession {
	return &openAuthSession{client: c, status: loginIdle}
}

func newCodeVerifier() (string, error) {
	b := make([]byte, 96)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	// MoviePilot uses token_urlsafe(96) truncated to 128; base64 raw url is fine.
	s := base64.RawURLEncoding.EncodeToString(b)
	if len(s) > 128 {
		s = s[:128]
	}
	return s, nil
}

func (s *openAuthSession) start(ctx context.Context, dataDir string) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.client.configured() {
		return map[string]any{
			"ok": false, "status": "missing_app_credentials",
			"message": "尚未配置阿里云盘开放平台 AppId（secret alipan_app_id）。请先在 open.alipan.com 创建应用并把 AppId/AppSecret 填入 Persona secret。",
		}, nil
	}
	verifier, err := newCodeVerifier()
	if err != nil {
		return nil, err
	}
	body := map[string]any{
		"client_id":             s.client.creds.AppID,
		"scopes":                openPlatformScopes,
		"code_challenge":        verifier, // method plain: challenge == verifier
		"code_challenge_method": "plain",
	}
	raw, err := s.client.postJSON(ctx, "/oauth/authorize/qrcode", "", body)
	if err != nil {
		s.status = loginFailed
		s.message = "开放平台二维码创建失败: " + err.Error()
		return s.snapshotLocked(), nil
	}
	var resp struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		SID       string `json:"sid"`
		QRCodeURL string `json:"qrCodeUrl"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}
	if resp.Code != "" && !strings.EqualFold(resp.Code, "OK") && resp.SID == "" {
		s.status = loginFailed
		s.message = "开放平台二维码创建被拒: " + firstNonEmpty(resp.Message, resp.Code)
		return s.snapshotLocked(), nil
	}
	if resp.SID == "" || resp.QRCodeURL == "" {
		s.status = loginFailed
		s.message = "开放平台未返回二维码会话"
		return s.snapshotLocked(), nil
	}
	png, err := qrcode.Encode(resp.QRCodeURL, qrcode.Medium, 320)
	if err != nil {
		return nil, err
	}
	qrDir := dataDir + "/qrcode"
	if err := ensurePrivateDir(qrDir); err != nil {
		return nil, err
	}
	path := qrDir + "/open-" + s.client.now().Format("20060102-150405") + ".png"
	if err := osWriteFile(path, png, 0o600); err != nil {
		return nil, err
	}
	s.qr = &openQRChallenge{SID: resp.SID, QRCodeURL: resp.QRCodeURL, CodeVerifier: verifier}
	s.qrPath = path
	s.status = loginWaiting
	s.message = "请用阿里云盘 App 扫码并授权开放平台应用（含文件分享权限）。"
	return s.snapshotLocked(), nil
}

func (s *openAuthSession) poll(ctx context.Context) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.qr == nil || s.status == loginSuccess || s.status == loginFailed {
		return s.snapshotLocked(), nil
	}
	raw, err := s.client.getJSON(ctx, "/oauth/qrcode/"+s.qr.SID+"/status")
	if err != nil {
		s.message = "开放平台状态查询暂时失败: " + err.Error()
		return s.snapshotLocked(), nil
	}
	var st struct {
		Status   string `json:"status"`
		AuthCode string `json:"authCode"`
		Code     string `json:"code"`
		Message  string `json:"message"`
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	switch st.Status {
	case "WaitLogin":
		s.status = loginWaiting
	case "ScanSuccess":
		s.status = loginScanned
		s.message = "已扫码，请在手机上确认授权。"
	case "LoginSuccess":
		if st.AuthCode == "" {
			s.status = loginFailed
			s.message = "授权成功但未返回 authCode"
			return s.snapshotLocked(), nil
		}
		rec, err := s.client.exchangeCode(ctx, st.AuthCode, s.qr.CodeVerifier)
		if err != nil {
			s.status = loginFailed
			s.message = "换取开放平台令牌失败: " + err.Error()
			return s.snapshotLocked(), nil
		}
		if err := s.client.saveToken(rec); err != nil {
			s.status = loginFailed
			s.message = "保存开放平台令牌失败: " + err.Error()
			return s.snapshotLocked(), nil
		}
		s.status = loginSuccess
		s.message = "阿里云盘开放平台授权成功，可创建正式私密永久分享。"
	case "QRCodeExpired":
		s.status = loginExpired
		s.message = "开放平台二维码已过期，请重新开始。"
	default:
		s.status = loginWaiting
		if st.Message != "" {
			s.message = st.Message
		}
	}
	return s.snapshotLocked(), nil
}

func (s *openAuthSession) snapshotLocked() map[string]any {
	out := map[string]any{"status": s.status, "message": s.message, "backend": "open_platform"}
	if s.qrPath != "" && (s.status == loginWaiting || s.status == loginScanned) {
		out["qr_image_path"] = s.qrPath
	}
	return out
}

// ---- token exchange / refresh ----

func (c *openClient) exchangeCode(ctx context.Context, code, verifier string) (*openTokenRecord, error) {
	body := map[string]any{
		"client_id":     c.creds.AppID,
		"grant_type":    "authorization_code",
		"code":          code,
		"code_verifier": verifier,
	}
	if c.creds.AppSecret != "" {
		body["client_secret"] = c.creds.AppSecret
	}
	raw, err := c.postJSON(ctx, "/oauth/access_token", "", body)
	if err != nil {
		return nil, err
	}
	return parseOpenToken(raw, c.now())
}

func (c *openClient) refresh(ctx context.Context, refreshToken string) (*openTokenRecord, error) {
	body := map[string]any{
		"client_id":     c.creds.AppID,
		"grant_type":    "refresh_token",
		"refresh_token": refreshToken,
	}
	if c.creds.AppSecret != "" {
		body["client_secret"] = c.creds.AppSecret
	}
	raw, err := c.postJSON(ctx, "/oauth/access_token", "", body)
	if err != nil {
		return nil, err
	}
	return parseOpenToken(raw, c.now())
}

func parseOpenToken(raw []byte, now time.Time) (*openTokenRecord, error) {
	var t struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    int64  `json:"expires_in"`
		UserID       string `json:"user_id"`
		DriveID      string `json:"default_drive_id"`
		Nickname     string `json:"nick_name"`
		Code         string `json:"code"`
		Message      string `json:"message"`
	}
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, err
	}
	if t.AccessToken == "" {
		return nil, fmt.Errorf("open platform token error: %s %s", t.Code, t.Message)
	}
	exp := t.ExpiresIn
	if exp <= 0 {
		exp = 7200
	}
	return &openTokenRecord{
		AccessToken: t.AccessToken, RefreshToken: firstNonEmpty(t.RefreshToken, ""),
		TokenType: firstNonEmpty(t.TokenType, "Bearer"), ExpireAt: now.Add(time.Duration(exp) * time.Second),
		UpdatedAt: now, UserID: t.UserID, DriveID: t.DriveID, Nickname: t.Nickname,
	}, nil
}

func (c *openClient) saveToken(rec *openTokenRecord) error {
	if c.store == nil {
		return fmt.Errorf("token store unavailable")
	}
	return c.store.saveOpen(rec)
}

func (c *openClient) loadToken() (*openTokenRecord, error) {
	if c.store == nil {
		return nil, fmt.Errorf("token store unavailable")
	}
	return c.store.loadOpen()
}

func (c *openClient) token(ctx context.Context) (*openTokenRecord, error) {
	rec, err := c.loadToken()
	if err != nil {
		return nil, fmt.Errorf("open platform not authorized: %w", err)
	}
	if rec.valid() {
		return rec, nil
	}
	if rec.RefreshToken == "" {
		return nil, fmt.Errorf("open platform token expired and no refresh token; re-authorize")
	}
	nr, err := c.refresh(ctx, rec.RefreshToken)
	if err != nil {
		return nil, err
	}
	if nr.RefreshToken == "" {
		nr.RefreshToken = rec.RefreshToken
	}
	nr.UserID = firstNonEmpty(nr.UserID, rec.UserID)
	nr.DriveID = firstNonEmpty(nr.DriveID, rec.DriveID)
	nr.Nickname = firstNonEmpty(nr.Nickname, rec.Nickname)
	if err := c.saveToken(nr); err != nil {
		return nil, err
	}
	return nr, nil
}

// ---- HTTP helpers ----

func (c *openClient) postJSON(ctx context.Context, path, bearer string, body any) ([]byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json;charset=UTF-8")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("User-Agent", webUserAgent)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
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
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return raw, &apiError{Status: resp.StatusCode, Code: "http_error", Message: clip(string(raw), 400)}
	}
	return raw, nil
}

func (c *openClient) getJSON(ctx context.Context, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("User-Agent", webUserAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return raw, &apiError{Status: resp.StatusCode, Code: "http_error", Message: clip(string(raw), 400)}
	}
	return raw, nil
}

// createShare calls the formal Open Platform share endpoint. An empty
// expiration requests a permanent share; sharePwd is the 4-char code.
func (c *openClient) createShare(ctx context.Context, driveID string, fileIDs []string, pwd string) (*shareCreateResp, error) {
	rec, err := c.token(ctx)
	if err != nil {
		return nil, err
	}
	if driveID == "" {
		driveID = rec.DriveID
	}
	payload := map[string]any{
		"driveId":    driveID,
		"fileIdList": fileIDs,
		"expiration": "",
		"sharePwd":   pwd,
	}
	raw, err := c.postJSON(ctx, "/adrive/v1.0/openFile/createShare", rec.AccessToken, payload)
	if err != nil {
		return nil, err
	}
	var r struct {
		ShareID    string `json:"share_id"`
		ShareURL   string `json:"share_url"`
		SharePwd   string `json:"share_pwd"`
		Expiration string `json:"expiration"`
		Status     string `json:"status"`
		Code       string `json:"code"`
		Message    string `json:"message"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	if r.ShareID == "" {
		return nil, fmt.Errorf("open createShare failed: %s %s", r.Code, r.Message)
	}
	return &shareCreateResp{
		ShareID: r.ShareID, ShareURL: normalizeShareURL(r.ShareURL), SharePwd: r.SharePwd,
		Expiration: r.Expiration, Status: r.Status,
	}, nil
}
