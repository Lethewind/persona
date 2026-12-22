package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

var reValidGCPProjectID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{2,62}$`)

func isValidGCPProjectID(id string) bool {
	return reValidGCPProjectID.MatchString(strings.TrimSpace(id))
}

func tasksAPIEnableURL(projectID, activationURL string) string {
	if isSafeGoogleConsoleURL(activationURL) {
		return strings.TrimSpace(activationURL)
	}
	pid := strings.TrimSpace(projectID)
	if isValidGCPProjectID(pid) {
		return googleTasksAPILibraryURL + "?project=" + pid
	}
	return googleTasksAPILibraryURL
}

const (
	defaultTokenURL        = "https://oauth2.googleapis.com/token"
	defaultAuthURL         = "https://accounts.google.com/o/oauth2/v2/auth"
	defaultRedirectURI     = "http://localhost"
	googlePersonalSetupURL = "https://console.cloud.google.com/auth/overview/personal?apis=tasks.googleapis.com&clientType=desktop&isAgent=true"
	tasksScope             = "https://www.googleapis.com/auth/tasks"
	oauthFlowTTL           = 15 * time.Minute
	tokenVaultAAD          = "persona-google-tasks-oauth-v1"
	clientVaultAAD         = "persona-google-tasks-client-v1"

	credModeNone         = "none"
	credModePersonalJSON = "personal_json"
)

var (
	errNotConfigured     = errors.New("Google Tasks OAuth credentials are not configured; paste Personal client_secret_*.json")
	errNotConnected      = errors.New("Google account is not connected yet; open the Google Tasks page or extension sign-in card to authorize")
	errAuth              = errors.New("Google Tasks rejected the OAuth credentials or token; reconnect your Google account")
	errServiceDisabled   = errors.New("Google Tasks API is not enabled in the Google Cloud project")
	errInsufficientScope = errors.New("Google OAuth token lacks required Google Tasks permissions")
	errForbidden         = errors.New("Google Tasks denied access to this request")
	errBadRequest        = errors.New("Google Tasks rejected the request fields")
	errInvalidState      = errors.New("OAuth state mismatch or expired; generate a new authorization link and try again")
	errAuthDenied        = errors.New("Google authorization was denied or returned an error; please try again")
	errNotFound          = errors.New("Google Tasks could not find that task or tasklist")
	errRateLimited       = errors.New("Google Tasks rate limit reached; try again shortly")
	errUnavailable       = errors.New("Google Tasks could not be reached; try again later")
)

type oauthConfig struct {
	ClientID     string
	ClientSecret string
	ProjectID    string
	RefreshToken string
	RedirectURI  string
	TokenURL     string
	AuthURL      string
	DataDir      string
}

type oauthClientCreds struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	ProjectID    string `json:"project_id,omitempty"`
	RedirectURI  string `json:"redirect_uri,omitempty"`
	AuthURI      string `json:"auth_uri,omitempty"`
	TokenURI     string `json:"token_uri,omitempty"`
	ClientType   string `json:"client_type,omitempty"`
}

type rawGoogleClientBlock struct {
	ClientID     string   `json:"client_id"`
	ClientSecret string   `json:"client_secret"`
	ProjectID    string   `json:"project_id"`
	RedirectURIs []string `json:"redirect_uris"`
	AuthURI      string   `json:"auth_uri"`
	TokenURI     string   `json:"token_uri"`
}

func validateGoogleAuthURI(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("JSON 中的 auth_uri 无效（必须为 Google 官方 https://accounts.google.com OAuth 授权端点）")
	}
	if !strings.EqualFold(u.Host, "accounts.google.com") {
		return errors.New("JSON 中的 auth_uri 主机不被允许（仅允许 accounts.google.com）")
	}
	if u.Path != "/o/oauth2/auth" && u.Path != "/o/oauth2/v2/auth" {
		return errors.New("JSON 中的 auth_uri 路径不被允许（仅允许 /o/oauth2/auth 或 /o/oauth2/v2/auth）")
	}
	return nil
}

func validateGoogleTokenURI(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("JSON 中的 token_uri 无效（必须为 Google 官方 https://oauth2.googleapis.com/token 端点）")
	}
	if !strings.EqualFold(u.Host, "oauth2.googleapis.com") || u.Path != "/token" {
		return errors.New("JSON 中的 token_uri 不被允许（仅允许 https://oauth2.googleapis.com/token）")
	}
	return nil
}

func validateGoogleClientRedirectURI(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.Fragment != "" || u.Host == "" {
		return errors.New("JSON 中的 redirect_uris 仅允许 Google 桌面端本机回环地址（http://localhost、http://127.0.0.1 或 http://[::1]）")
	}
	host := strings.ToLower(u.Hostname())
	if host != "localhost" && host != "127.0.0.1" && host != "::1" {
		return errors.New("JSON 中的 redirect_uris 仅允许本机回环主机（localhost / 127.0.0.1 / ::1），拒绝外部回调地址")
	}
	if port := u.Port(); port != "" {
		p, perr := strconv.Atoi(port)
		if perr != nil || p < 1 || p > 65535 {
			return errors.New("JSON 中的 redirect_uris 端口号无效")
		}
	}
	return nil
}

// parseGoogleClientJSON parses standard Google Auth Platform / GCP OAuth client_secret_*.json
// supporting both {"installed": {...}} and {"web": {...}} formats.
// Error messages never echo client_secret or raw secret content.
func parseGoogleClientJSON(raw string) (oauthClientCreds, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return oauthClientCreds{}, errors.New("请粘贴从 Google Personal 配置页下载的 client_secret_*.json 完整内容")
	}
	if len(trimmed) > 64<<10 {
		return oauthClientCreds{}, errors.New("粘贴内容过长（超过 64 KiB），请确认仅粘贴 client_secret_*.json 文件原文")
	}
	var doc struct {
		Installed *rawGoogleClientBlock `json:"installed"`
		Web       *rawGoogleClientBlock `json:"web"`
	}
	if err := json.Unmarshal([]byte(trimmed), &doc); err != nil {
		return oauthClientCreds{}, errors.New("JSON 格式无效：请完整复制 client_secret_*.json 文件内容（以 { 开头、} 结尾）")
	}
	var blk *rawGoogleClientBlock
	var clientType string
	switch {
	case doc.Installed != nil:
		blk = doc.Installed
		clientType = "installed"
	case doc.Web != nil:
		blk = doc.Web
		clientType = "web"
	default:
		return oauthClientCreds{}, errors.New("JSON 缺少 installed 或 web 字段：请确认粘贴的是 Google OAuth 客户端的 client_secret_*.json")
	}
	clientID := strings.TrimSpace(blk.ClientID)
	clientSecret := strings.TrimSpace(blk.ClientSecret)
	if clientID == "" {
		return oauthClientCreds{}, errors.New("JSON 缺少有效的 client_id 字段，请检查文件是否完整")
	}
	if len(clientID) > 256 {
		return oauthClientCreds{}, errors.New("client_id 长度超出限制，请检查 client_secret_*.json")
	}
	if clientSecret == "" {
		return oauthClientCreds{}, errors.New("JSON 缺少有效的 client_secret 字段，请重新从 Google Personal 配置页下载 Desktop 客户端 JSON")
	}
	if len(clientSecret) > 512 {
		return oauthClientCreds{}, errors.New("client_secret 长度超出限制，请检查 client_secret_*.json")
	}

	redirectURI := defaultRedirectURI
	hasNonEmptyRedirect := false
	matchedLoopback := false
	for _, cand := range blk.RedirectURIs {
		cand = strings.TrimSpace(cand)
		if cand == "" {
			continue
		}
		hasNonEmptyRedirect = true
		if err := validateGoogleClientRedirectURI(cand); err == nil {
			redirectURI = cand
			matchedLoopback = true
			break
		}
	}
	if hasNonEmptyRedirect && !matchedLoopback {
		return oauthClientCreds{}, errors.New("JSON 中的 redirect_uris 仅允许 Google 桌面端本机回环地址（http://localhost、http://127.0.0.1 或 http://[::1]）")
	}

	authURI := defaultAuthURL
	if rawAuth := strings.TrimSpace(blk.AuthURI); rawAuth != "" {
		if err := validateGoogleAuthURI(rawAuth); err != nil {
			return oauthClientCreds{}, err
		}
		authURI = rawAuth
	}

	tokenURI := defaultTokenURL
	if rawToken := strings.TrimSpace(blk.TokenURI); rawToken != "" {
		if err := validateGoogleTokenURI(rawToken); err != nil {
			return oauthClientCreds{}, err
		}
		tokenURI = rawToken
	}

	projectID := strings.TrimSpace(blk.ProjectID)
	if !isValidGCPProjectID(projectID) {
		projectID = ""
	}

	return oauthClientCreds{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		ProjectID:    projectID,
		RedirectURI:  redirectURI,
		AuthURI:      authURI,
		TokenURI:     tokenURI,
		ClientType:   clientType,
	}, nil
}

type pendingOAuth struct {
	State       string
	Verifier    string
	RedirectURI string
	AuthURL     string
	CreatedAt   time.Time
	Loopback    bool
}

type tokenVault struct {
	path         string
	clientID     string
	clientSecret string
}

type encryptedEnvelope struct {
	Version int    `json:"v"`
	Salt    string `json:"salt"`
	Nonce   string `json:"nonce"`
	CT      string `json:"ct"`
}

func atomicWriteFile0600(path, tmpPrefix string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), tmpPrefix)
	if err != nil {
		return err
	}
	tmpName := f.Name()
	defer os.Remove(tmpName)
	if err := f.Chmod(0600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

func sealEnvelope(key, salt, plaintext []byte, aad string) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	ct := gcm.Seal(nil, nonce, plaintext, []byte(aad))
	env := encryptedEnvelope{
		Version: 1,
		Salt:    base64.StdEncoding.EncodeToString(salt),
		Nonce:   base64.StdEncoding.EncodeToString(nonce),
		CT:      base64.StdEncoding.EncodeToString(ct),
	}
	return json.Marshal(env)
}

func openEnvelope(data []byte, deriveKey func(salt []byte) []byte, aad string) ([]byte, error) {
	if len(data) > 64<<10 {
		return nil, errors.New("stored encrypted file is invalid")
	}
	var env encryptedEnvelope
	if err := json.Unmarshal(data, &env); err != nil || env.Version != 1 {
		return nil, errors.New("stored encrypted envelope is invalid")
	}
	salt, err := base64.StdEncoding.DecodeString(env.Salt)
	if err != nil || len(salt) != 16 {
		return nil, errors.New("stored encrypted salt is invalid")
	}
	nonce, err := base64.StdEncoding.DecodeString(env.Nonce)
	if err != nil {
		return nil, errors.New("stored encrypted nonce is invalid")
	}
	ct, err := base64.StdEncoding.DecodeString(env.CT)
	if err != nil {
		return nil, errors.New("stored encrypted ciphertext is invalid")
	}
	key := deriveKey(salt)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(nonce) != gcm.NonceSize() {
		return nil, errors.New("stored encrypted nonce size mismatch")
	}
	plaintext, err := gcm.Open(nil, nonce, ct, []byte(aad))
	if err != nil {
		return nil, errors.New("failed to decrypt stored data")
	}
	return plaintext, nil
}

// clientVault encrypts Personal Mode oauthClientCreds at rest in oauth-client.enc (AES-256-GCM, 0600)
// using a per-extension random 32-byte key file (.oauth-client.key, 0600) plus per-save random salt.
type clientVault struct {
	path    string
	keyPath string
}

func newClientVault(dataDir string) *clientVault {
	if strings.TrimSpace(dataDir) == "" {
		return nil
	}
	return &clientVault{
		path:    filepath.Join(dataDir, "oauth-client.enc"),
		keyPath: filepath.Join(dataDir, ".oauth-client.key"),
	}
}

func (v *clientVault) ensureMasterKey() ([]byte, error) {
	if raw, err := os.ReadFile(v.keyPath); err == nil && len(raw) == 32 {
		return raw, nil
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := atomicWriteFile0600(v.keyPath, ".oauth-client-key-*", key); err != nil {
		return nil, err
	}
	return key, nil
}

func (v *clientVault) readMasterKey() ([]byte, error) {
	raw, err := os.ReadFile(v.keyPath)
	if err != nil {
		return nil, err
	}
	if len(raw) != 32 {
		return nil, errors.New("stored client vault key is invalid")
	}
	return raw, nil
}

func deriveClientVaultKey(masterKey, salt []byte) []byte {
	mac := hmac.New(sha256.New, masterKey)
	mac.Write([]byte(clientVaultAAD))
	mac.Write([]byte{0})
	mac.Write(salt)
	return mac.Sum(nil)
}

func (v *clientVault) save(creds oauthClientCreds) error {
	if v == nil || v.path == "" {
		return nil
	}
	masterKey, err := v.ensureMasterKey()
	if err != nil {
		return err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	plaintext, err := json.Marshal(creds)
	if err != nil {
		return err
	}
	data, err := sealEnvelope(deriveClientVaultKey(masterKey, salt), salt, plaintext, clientVaultAAD)
	if err != nil {
		return err
	}
	return atomicWriteFile0600(v.path, ".oauth-client-*", data)
}

func (v *clientVault) load() (oauthClientCreds, bool, error) {
	if v == nil || v.path == "" {
		return oauthClientCreds{}, false, nil
	}
	data, err := os.ReadFile(v.path)
	if errors.Is(err, os.ErrNotExist) {
		return oauthClientCreds{}, false, nil
	}
	if err != nil {
		return oauthClientCreds{}, false, err
	}
	masterKey, err := v.readMasterKey()
	if err != nil {
		return oauthClientCreds{}, false, err
	}
	plaintext, err := openEnvelope(data, func(salt []byte) []byte {
		return deriveClientVaultKey(masterKey, salt)
	}, clientVaultAAD)
	if err != nil {
		return oauthClientCreds{}, false, err
	}
	var creds oauthClientCreds
	if err := json.Unmarshal(plaintext, &creds); err != nil {
		return oauthClientCreds{}, false, errors.New("stored OAuth client payload is invalid")
	}
	creds.ClientID = strings.TrimSpace(creds.ClientID)
	creds.ClientSecret = strings.TrimSpace(creds.ClientSecret)
	if creds.ClientID == "" || creds.ClientSecret == "" {
		return oauthClientCreds{}, false, errors.New("stored OAuth client credentials are incomplete")
	}
	return creds, true, nil
}

func (v *clientVault) clear() error {
	if v == nil || v.path == "" {
		return nil
	}
	err := os.Remove(v.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func newTokenVault(dataDir, clientID, clientSecret string) *tokenVault {
	if strings.TrimSpace(dataDir) == "" {
		return nil
	}
	return &tokenVault{
		path:         filepath.Join(dataDir, "oauth-token.enc"),
		clientID:     clientID,
		clientSecret: clientSecret,
	}
}

func (v *tokenVault) deriveKey(salt []byte) []byte {
	mac := hmac.New(sha256.New, []byte(v.clientSecret))
	mac.Write([]byte(tokenVaultAAD))
	mac.Write([]byte{0})
	mac.Write([]byte(v.clientID))
	mac.Write([]byte{0})
	mac.Write(salt)
	return mac.Sum(nil)
}

func (v *tokenVault) save(refreshToken string) error {
	if v == nil || v.path == "" {
		return nil
	}
	if v.clientSecret == "" {
		return errNotConfigured
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	plaintext, err := json.Marshal(struct {
		RefreshToken string `json:"refresh_token"`
	}{RefreshToken: refreshToken})
	if err != nil {
		return err
	}
	data, err := sealEnvelope(v.deriveKey(salt), salt, plaintext, tokenVaultAAD)
	if err != nil {
		return err
	}
	return atomicWriteFile0600(v.path, ".oauth-token-*", data)
}

func (v *tokenVault) load() (string, error) {
	if v == nil || v.path == "" || v.clientSecret == "" {
		return "", nil
	}
	data, err := os.ReadFile(v.path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	plaintext, err := openEnvelope(data, v.deriveKey, tokenVaultAAD)
	if err != nil {
		return "", errors.New("failed to decrypt stored OAuth token")
	}
	var stored struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(plaintext, &stored); err != nil {
		return "", errors.New("stored OAuth token payload is invalid")
	}
	return strings.TrimSpace(stored.RefreshToken), nil
}

func (v *tokenVault) clear() error {
	if v == nil || v.path == "" {
		return nil
	}
	err := os.Remove(v.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

type tokenSource struct {
	mu           sync.Mutex
	cfg          oauthConfig
	tokenURLTest string // preserved when tests inject a custom non-default httptest TokenURL
	vault        *tokenVault
	clientVault  *clientVault
	credMode     string
	http         *http.Client
	now          func() time.Time
	accessToken  string
	expiresAt    time.Time
	pending      *pendingOAuth
}

func newTokenSource(cfg oauthConfig, httpClient *http.Client) *tokenSource {
	cfg.ClientID = ""
	cfg.ClientSecret = ""
	cfg.RefreshToken = ""
	cfg.RedirectURI = strings.TrimSpace(cfg.RedirectURI)
	if cfg.RedirectURI == "" {
		cfg.RedirectURI = defaultRedirectURI
	}
	tokenURLOverride := ""
	if strings.TrimSpace(cfg.TokenURL) == "" {
		cfg.TokenURL = defaultTokenURL
	} else if strings.TrimSpace(cfg.TokenURL) != defaultTokenURL {
		tokenURLOverride = strings.TrimSpace(cfg.TokenURL)
	}
	if strings.TrimSpace(cfg.AuthURL) == "" {
		cfg.AuthURL = defaultAuthURL
	}
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout:       15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}

	cVault := newClientVault(cfg.DataDir)
	mode := credModeNone
	// Pure Personal Mode: load encrypted client JSON from oauth-client.enc only.
	if cVault != nil {
		if stored, ok, err := cVault.load(); err == nil && ok {
			cfg.ClientID = stored.ClientID
			cfg.ClientSecret = stored.ClientSecret
			if isValidGCPProjectID(stored.ProjectID) {
				cfg.ProjectID = strings.TrimSpace(stored.ProjectID)
			}
			if stored.RedirectURI != "" && validateGoogleClientRedirectURI(stored.RedirectURI) == nil {
				cfg.RedirectURI = stored.RedirectURI
			}
			if stored.AuthURI != "" && validateGoogleAuthURI(stored.AuthURI) == nil {
				cfg.AuthURL = stored.AuthURI
			}
			if tokenURLOverride == "" && stored.TokenURI != "" && validateGoogleTokenURI(stored.TokenURI) == nil {
				cfg.TokenURL = stored.TokenURI
			}
			mode = credModePersonalJSON
		}
	}

	vault := newTokenVault(cfg.DataDir, cfg.ClientID, cfg.ClientSecret)
	if vault != nil && cfg.ClientID != "" && cfg.ClientSecret != "" {
		if saved, err := vault.load(); err == nil && saved != "" {
			cfg.RefreshToken = saved
		}
	}
	return &tokenSource{
		cfg:          cfg,
		tokenURLTest: tokenURLOverride,
		vault:        vault,
		clientVault:  cVault,
		credMode:     mode,
		http:         httpClient,
		now:          time.Now,
	}
}

func (ts *tokenSource) secretValues(extra ...string) []string {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	out := make([]string, 0, 3+len(extra))
	if ts.cfg.ClientSecret != "" {
		out = append(out, ts.cfg.ClientSecret)
	}
	if ts.cfg.RefreshToken != "" {
		out = append(out, ts.cfg.RefreshToken)
	}
	if ts.accessToken != "" {
		out = append(out, ts.accessToken)
	}
	for _, s := range extra {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (ts *tokenSource) credentialMode() string {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return ts.credMode
}

func (ts *tokenSource) accountLabel() string {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.credMode == credModePersonalJSON {
		return "Google Tasks (Personal)"
	}
	return "Google Tasks"
}

func (ts *tokenSource) savePersonalClientJSON(creds oauthClientCreds) error {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if !isValidGCPProjectID(creds.ProjectID) {
		creds.ProjectID = ""
	} else {
		creds.ProjectID = strings.TrimSpace(creds.ProjectID)
	}
	if ts.clientVault != nil {
		if err := ts.clientVault.save(creds); err != nil {
			return errors.New("加密保存 Personal 客户端凭据失败")
		}
	}
	sameClient := ts.cfg.ClientID == creds.ClientID && ts.cfg.ClientSecret == creds.ClientSecret
	ts.cfg.ClientID = creds.ClientID
	ts.cfg.ClientSecret = creds.ClientSecret
	ts.cfg.ProjectID = creds.ProjectID
	if creds.RedirectURI != "" {
		ts.cfg.RedirectURI = creds.RedirectURI
	} else {
		ts.cfg.RedirectURI = defaultRedirectURI
	}
	if creds.AuthURI != "" {
		ts.cfg.AuthURL = creds.AuthURI
	} else {
		ts.cfg.AuthURL = defaultAuthURL
	}
	if ts.tokenURLTest != "" {
		ts.cfg.TokenURL = ts.tokenURLTest
	} else if creds.TokenURI != "" {
		ts.cfg.TokenURL = creds.TokenURI
	} else {
		ts.cfg.TokenURL = defaultTokenURL
	}
	ts.credMode = credModePersonalJSON
	ts.vault = newTokenVault(ts.cfg.DataDir, ts.cfg.ClientID, ts.cfg.ClientSecret)
	if !sameClient {
		ts.pending = nil
		ts.accessToken = ""
		ts.expiresAt = time.Time{}
		ts.cfg.RefreshToken = ""
		// Attempt to load an existing token only if it decrypts under the new client credentials.
		if ts.vault != nil {
			if saved, err := ts.vault.load(); err == nil && saved != "" {
				ts.cfg.RefreshToken = saved
			}
		}
	}
	return nil
}

func (ts *tokenSource) hasClientCredentials() bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return ts.cfg.ClientID != "" && ts.cfg.ClientSecret != ""
}

func (ts *tokenSource) configured() bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return ts.cfg.ClientID != "" && ts.cfg.ClientSecret != "" && ts.cfg.RefreshToken != ""
}

func (ts *tokenSource) projectID() string {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return ts.cfg.ProjectID
}

func (ts *tokenSource) tasksEnableURL(err error) string {
	activationURL := ""
	var apiErr *googleAPIError
	if err != nil && errors.As(err, &apiErr) {
		activationURL = apiErr.ActivationURL
	}
	return tasksAPIEnableURL(ts.projectID(), activationURL)
}

func (ts *tokenSource) redirectURI() string {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return ts.cfg.RedirectURI
}

func (ts *tokenSource) pendingAuthURL() string {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.pending == nil || ts.now().Sub(ts.pending.CreatedAt) > oauthFlowTTL {
		return ""
	}
	return ts.pending.AuthURL
}

func randomBase64URL(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// startOAuth generates a single-use PKCE S256 + random state authorization URL.
func (ts *tokenSource) startOAuth() (string, error) {
	flow, err := ts.startOAuthWithRedirect("", false)
	if err != nil {
		return "", err
	}
	return flow.AuthURL, nil
}

// parseCallbackInput extracts the authorization code and optional state from either
// a full redirected callback URL or a bare authorization code string.
func parseCallbackInput(raw string) (code, state string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", errors.New("请粘贴浏览器跳转后的回调 URL 或授权码")
	}
	if len(raw) > 8192 {
		return "", "", errors.New("回调内容过长，请重新复制")
	}
	if strings.Contains(raw, "://") || strings.Contains(raw, "?") || strings.Contains(raw, "code=") {
		parseTarget := raw
		if !strings.Contains(raw, "://") {
			if strings.HasPrefix(raw, "?") {
				parseTarget = "http://localhost/" + raw
			} else if strings.Contains(raw, "code=") {
				parseTarget = "http://localhost/?" + strings.TrimPrefix(raw, "?")
			}
		}
		u, perr := url.Parse(parseTarget)
		if perr != nil {
			return "", "", errors.New("无法解析回调 URL，请完整复制浏览器地址栏内容")
		}
		q := u.Query()
		if errParam := strings.TrimSpace(q.Get("error")); errParam != "" {
			return "", "", errAuthDenied
		}
		code = strings.TrimSpace(q.Get("code"))
		state = strings.TrimSpace(q.Get("state"))
		if code == "" {
			return "", "", errors.New("回调 URL 中未找到 code 参数，请确认已完成 Google 授权")
		}
		return code, state, nil
	}
	if strings.ContainsAny(raw, " \t\r\n") {
		return "", "", errors.New("授权码格式无效，请粘贴完整回调 URL 或单个授权码")
	}
	return raw, "", nil
}

// exchangeCode verifies state + PKCE verifier, exchanges the authorization code for tokens,
// encrypts and persists the refresh token on disk, and caches the access token in memory.
func (ts *tokenSource) exchangeCode(ctx context.Context, callbackInput string) error {
	code, gotState, err := parseCallbackInput(callbackInput)
	if err != nil {
		return err
	}

	ts.mu.Lock()
	if ts.cfg.ClientID == "" || ts.cfg.ClientSecret == "" {
		ts.mu.Unlock()
		return errNotConfigured
	}
	pending := ts.pending
	if pending == nil || ts.now().Sub(pending.CreatedAt) > oauthFlowTTL {
		ts.pending = nil
		ts.mu.Unlock()
		return errInvalidState
	}
	if pending.Loopback && gotState == "" {
		ts.mu.Unlock()
		return errInvalidState
	}
	if gotState != "" {
		if subtle.ConstantTimeCompare([]byte(gotState), []byte(pending.State)) != 1 {
			ts.mu.Unlock()
			return errInvalidState
		}
	}
	// Consume single-use pending session immediately to prevent replay.
	ts.pending = nil
	clientID := ts.cfg.ClientID
	clientSecret := ts.cfg.ClientSecret
	tokenURL := ts.cfg.TokenURL
	verifier := pending.Verifier
	redirectURI := pending.RedirectURI
	ts.mu.Unlock()

	return ts.exchangeAuthorizationCode(ctx, code, clientID, clientSecret, tokenURL, verifier, redirectURI)
}

// disconnect clears the encrypted token file, in-memory cache, and any pending OAuth flow.
func (ts *tokenSource) disconnect() error {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if err := ts.vault.clear(); err != nil {
		return err
	}
	ts.pending = nil
	ts.accessToken = ""
	ts.expiresAt = time.Time{}
	ts.cfg.RefreshToken = ""
	return nil
}

func (ts *tokenSource) invalidate(failedToken string) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if failedToken == "" || ts.accessToken == failedToken {
		ts.accessToken = ""
		ts.expiresAt = time.Time{}
	}
}

func (ts *tokenSource) token(ctx context.Context) (string, error) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.cfg.ClientID == "" || ts.cfg.ClientSecret == "" {
		return "", errNotConfigured
	}
	if ts.cfg.RefreshToken == "" {
		return "", errNotConnected
	}
	if ts.accessToken != "" && ts.now().Add(60*time.Second).Before(ts.expiresAt) {
		return ts.accessToken, nil
	}
	form := url.Values{
		"client_id":     {ts.cfg.ClientID},
		"client_secret": {ts.cfg.ClientSecret},
		"refresh_token": {ts.cfg.RefreshToken},
		"grant_type":    {"refresh_token"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ts.cfg.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", errUnavailable
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	res, err := ts.http.Do(req)
	if err != nil {
		return "", errUnavailable
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20+1))
	if err != nil || len(body) > 1<<20 {
		return "", errUnavailable
	}
	switch res.StatusCode {
	case http.StatusOK:
		var parsed struct {
			AccessToken string `json:"access_token"`
			ExpiresIn   int    `json:"expires_in"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil || strings.TrimSpace(parsed.AccessToken) == "" {
			return "", errors.New("Google OAuth returned an invalid token response")
		}
		ttl := parsed.ExpiresIn
		if ttl <= 0 {
			ttl = 3600
		}
		ts.accessToken = strings.TrimSpace(parsed.AccessToken)
		ts.expiresAt = ts.now().Add(time.Duration(ttl) * time.Second)
		return ts.accessToken, nil
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests:
		return "", parseGoogleOAuthError(res.StatusCode, body, ts.cfg.ClientSecret, ts.cfg.RefreshToken, ts.accessToken)
	default:
		return "", parseGoogleOAuthError(res.StatusCode, body, ts.cfg.ClientSecret, ts.cfg.RefreshToken, ts.accessToken)
	}
}
