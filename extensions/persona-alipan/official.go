package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// Official direct Aliyun Drive web-login protocol.
//
// These are the same public passport endpoints the Aliyun Drive web app uses
// (passport.aliyundrive.com/newlogin/qrcode/{generate,query}.do). They talk
// only to Alibaba domains; no third-party token relay is involved. The
// CONFIRMED payload (bizExt, base64 JSON) carries the official web access and
// refresh tokens. Protocol reference: Apache-2.0 projects
// ImYrS/aliyundrive-qr-login and chyroc/go-aliyundrive.
const (
	officialGenURL   = "https://passport.aliyundrive.com/newlogin/qrcode/generate.do?appName=aliyun_drive&fromSite=52&appEntrance=web"
	officialQueryURL = "https://passport.aliyundrive.com/newlogin/qrcode/query.do?appName=aliyun_drive&fromSite=52&_bx-v=2.0.31"
	officialUA       = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"
)

// officialQR is one generated login challenge.
type officialQR struct {
	T           string
	CK          string
	CodeContent string
}

// officialToken is the identity returned after the owner confirms.
type officialToken struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	UserID       string `json:"userId"`
	Nickname     string `json:"nickName"`
	UserName     string `json:"userName"`
	DefaultDrive string `json:"defaultDriveId"`
	ExpiresIn    int    `json:"expiresIn"`
	TokenType    string `json:"tokenType"`
}

type officialClient interface {
	Generate(ctx context.Context) (*officialQR, error)
	Query(ctx context.Context, t, ck string) (status string, tok *officialToken, err error)
}

type officialHTTP struct {
	baseGen   string
	baseQuery string
	hc        *http.Client
}

func newOfficialHTTP() *officialHTTP {
	return &officialHTTP{baseGen: officialGenURL, baseQuery: officialQueryURL, hc: &http.Client{Timeout: 20 * time.Second}}
}

type genEnvelope struct {
	Content struct {
		Data struct {
			T           json.Number `json:"t"`
			CK          string      `json:"ck"`
			CodeContent string      `json:"codeContent"`
			TitleMsg    string      `json:"title_msg"`
		} `json:"data"`
	} `json:"content"`
}

func (c *officialHTTP) Generate(ctx context.Context) (*officialQR, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseGen, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", officialUA)
	body, err := c.do(req)
	if err != nil {
		return nil, err
	}
	var g genEnvelope
	if err := json.Unmarshal(body, &g); err != nil {
		return nil, fmt.Errorf("decode qr generate: %w", err)
	}
	if g.Content.Data.TitleMsg != "" {
		return nil, fmt.Errorf("%s", g.Content.Data.TitleMsg)
	}
	t := g.Content.Data.T.String()
	if t == "" || g.Content.Data.CK == "" || g.Content.Data.CodeContent == "" {
		return nil, fmt.Errorf("qr generate returned incomplete challenge")
	}
	return &officialQR{T: t, CK: g.Content.Data.CK, CodeContent: g.Content.Data.CodeContent}, nil
}

type queryEnvelope struct {
	Content struct {
		Data struct {
			QRCodeStatus string `json:"qrCodeStatus"`
			BizExt       string `json:"bizExt"`
		} `json:"data"`
	} `json:"content"`
}

func (c *officialHTTP) Query(ctx context.Context, t, ck string) (string, *officialToken, error) {
	form := url.Values{}
	form.Set("t", t)
	form.Set("ck", ck)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseQuery, strings.NewReader(form.Encode()))
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("User-Agent", officialUA)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json, text/plain")
	body, err := c.do(req)
	if err != nil {
		return "", nil, err
	}
	var q queryEnvelope
	if err := json.Unmarshal(body, &q); err != nil {
		return "", nil, fmt.Errorf("decode qr query: %w", err)
	}
	status := strings.ToUpper(q.Content.Data.QRCodeStatus)
	if status != "CONFIRMED" || q.Content.Data.BizExt == "" {
		return status, nil, nil
	}
	tok, err := parseOfficialBizExt(q.Content.Data.BizExt)
	if err != nil {
		return status, nil, err
	}
	return status, tok, nil
}

func (c *officialHTTP) do(req *http.Request) ([]byte, error) {
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("passport HTTP %d", resp.StatusCode)
	}
	return body, nil
}

// parseOfficialBizExt decodes the base64 bizExt. The payload is normally
// UTF-8 JSON; some older flows encode it as GB18030, so fall back to GBK.
func parseOfficialBizExt(b64 string) (*officialToken, error) {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, fmt.Errorf("bizExt base64: %w", err)
	}
	var outer struct {
		PDS officialToken `json:"pds_login_result"`
	}
	// Current passport payloads are UTF-8; older ones are GB18030. Go's
	// json decoder replaces invalid UTF-8 with U+FFFD instead of failing, so
	// decide the encoding up front with utf8.Valid.
	if !utf8.Valid(raw) {
		if gbk, gerr := decodeGBK(raw); gerr == nil {
			raw = gbk
		}
	}
	if err := json.Unmarshal(raw, &outer); err != nil {
		return nil, fmt.Errorf("decode bizExt json: %w", err)
	}
	if outer.PDS.AccessToken == "" {
		return nil, fmt.Errorf("bizExt did not contain pds_login_result")
	}
	return &outer.PDS, nil
}

// tokenStore persists official web tokens with owner-only permissions.
type tokenStore struct {
	path string
}

type storedToken struct {
	officialToken
	ObtainedAt string `json:"obtained_at"`
}

func (s *tokenStore) save(t *officialToken, now time.Time) error {
	if err := ensurePrivateDir(dirOf(s.path)); err != nil {
		return err
	}
	b, err := json.MarshalIndent(storedToken{officialToken: *t, ObtainedAt: now.UTC().Format(time.RFC3339)}, "", "  ")
	if err != nil {
		return err
	}
	if err := osWriteFile(s.path, b, 0o600); err != nil {
		return err
	}
	return nil
}

func (s *tokenStore) load() (*storedToken, error) {
	b, err := osReadFile(s.path)
	if err != nil {
		return nil, err
	}
	var st storedToken
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

// saveWeb persists the normalized web token record used by the native client.
func (s *tokenStore) saveWeb(t *webTokenRecord) error {
	if err := ensurePrivateDir(dirOf(s.path)); err != nil {
		return err
	}
	b, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	return osWriteFile(s.path, b, 0o600)
}

// loadWeb reads either the native web record or the earlier
// officialToken/pds_login_result shape produced by login.
func (s *tokenStore) loadWeb() (*webTokenRecord, error) {
	b, err := osReadFile(s.path)
	if err != nil {
		return nil, err
	}
	var rec webTokenRecord
	if err := json.Unmarshal(b, &rec); err == nil && rec.AccessToken != "" {
		return &rec, nil
	}
	var old storedToken
	if err := json.Unmarshal(b, &old); err != nil {
		return nil, err
	}
	exp := old.ExpiresIn
	if exp <= 0 {
		exp = 7200
	}
	return &webTokenRecord{
		AccessToken:  old.AccessToken,
		RefreshToken: old.RefreshToken,
		TokenType:    firstNonEmpty(old.TokenType, "Bearer"),
		UserID:       old.UserID,
		Nickname:     old.Nickname,
		UserName:     old.UserName,
		DefaultDrive: old.DefaultDrive,
		ExpireAt:     time.Now().Add(time.Duration(exp) * time.Second),
		UpdatedAt:    time.Now(),
	}, nil
}

// saveOpen persists the formal Open Platform OAuth token (0600).
func (s *tokenStore) saveOpen(t *openTokenRecord) error {
	if err := ensurePrivateDir(dirOf(s.path)); err != nil {
		return err
	}
	b, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	// Separate file so web-protocol and Open Platform tokens never overwrite.
	return osWriteFile(openTokenPath(s.path), b, 0o600)
}

// loadOpen reads the Open Platform OAuth token.
func (s *tokenStore) loadOpen() (*openTokenRecord, error) {
	b, err := osReadFile(openTokenPath(s.path))
	if err != nil {
		return nil, err
	}
	var t openTokenRecord
	if err := json.Unmarshal(b, &t); err != nil {
		return nil, err
	}
	if t.AccessToken == "" {
		return nil, fmt.Errorf("open platform token missing access_token")
	}
	return &t, nil
}

// openTokenPath maps official-token.json -> open-token.json in the same dir.
func openTokenPath(webTokenPath string) string {
	dir := dirOf(webTokenPath)
	return filepath.Join(dir, "open-token.json")
}

// maskToken is used by logs/errors; never return full tokens.
func maskToken(s string) string {
	if len(s) <= 8 {
		return "***"
	}
	return s[:4] + "…" + s[len(s)-4:]
}
