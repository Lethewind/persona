package httpauth

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Deps is the host (hub root) surface the admin component needs. Every field is a small explicit seam; the root
// adapter binds *Hub methods and config values. Nil optional seams fall back to the real OS / default behavior.
// The exported name aliases the unexported record so the application package adds no app-exported-record while the
// root constructs it with named fields.
type Deps = deps

type deps struct {
	// Identity and configuration.
	Dir       string
	Listen    string
	Token     string
	Version   func() string
	HubName   func() string
	HubID     func() string
	PublicURL string
	// Public and Security are read live (tests mutate h.cfg.Security after construction).
	Public   func() PublicView
	Security func() SecurityView
	// File returns hub.json's live "admin" section (read under the root state lock); Env is the deployment override
	// (nil when unset).
	File func() AdminConfig
	Env  func() *AdminConfig
	// FirstSetup reports admin.first_setup ("code" requires the code from every source).
	FirstSetup func() string
	// ApplyFileAccess updates the root's live admin.file after a UI narrowing write.
	ApplyFileAccess func(access string, cidrs []string)
	// Disk reads hub.json on disk with env overrides (what the page edits).
	Disk func() (*DiskConfigView, error)
	// TLSPin / TLSPins / Endpoints feed the network overview.
	TLSPin    func() (int, string)
	TLSPins   func() (int, string, string)
	Endpoints func() []EndpointView
	// Now is the clock (test seam); nil uses time.Now.
	Now func() time.Time
	// Logf is the hub logger.
	Logf func(format string, args ...any)

	// Request localization / restart projection.
	RequestLang    func(*http.Request) i18n.Lang
	PendingRestart func(i18n.Lang) RestartView

	// Scope seams (test-overridable). The root binds these to the live adminState seam fields.
	Prefixes   func() []InterfacePrefix
	Container  func() bool
	Gateways   func() []netip.Addr
	RemoteIP   func(*http.Request) netip.Addr
	FromPublic func(*http.Request) bool
	LogGateway func(netip.Addr)

	// Effective scope (with security.trusted_cidrs parsed and env/file precedence + bad-scope fallback).
	Scope func() AdminScope

	// Persistence seams.
	AdminStore    func() (AdminStore, bool)
	DeviceStore   func() (DeviceTokenStore, bool)
	OwnerBindings func() (OwnerBindingStore, bool)
	OwnerAuto     func() (OwnerAutoStore, bool)

	// hub.json reload after the CLI changed access.
	Reload func() error

	// Machine/page and member operations (see machine_deps.go).
	Machines MachineDeps
}

// AdminStore is the administrator password/session store.
type AdminStore interface {
	AdminPasswordHash(ctx context.Context) (string, error)
	SetAdminPassword(ctx context.Context, hash string, ifUnset bool) (bool, error)
	SetAdminPasswordSignOut(ctx context.Context, hash, keep string) error
	CreateAdminSession(ctx context.Context, s db.AdminSession) error
	AdminSessionByHash(ctx context.Context, hash string) (*db.AdminSession, error)
	DeleteAdminSession(ctx context.Context, hash string) error
}

// DeviceTokenStore is the device-token surface.
type DeviceTokenStore interface {
	DeviceTokens(ctx context.Context) ([]db.DeviceToken, error)
	RevokeDeviceToken(ctx context.Context, id string) (bool, error)
}

// OwnerBindingStore reads owner bindings.
type OwnerBindingStore interface {
	OwnerBindings(context.Context, string) ([]db.OwnerBinding, error)
}

// OwnerAutoStore reads auto-enrollment rows.
type OwnerAutoStore interface {
	OwnerAutoEnrollments(context.Context, string) ([]db.OwnerAutoEnrollment, error)
}

// Admin is the converged administrator auth/setup/scope/books component. It owns the setup code book and the two
// failure limiters; scope address decisions live in the embedded ScopeDecider.
type Admin struct {
	d Deps

	scope  *ScopeDecider
	setup  *SetupBook
	fail   *LoginLimiter
	public *LoginLimiter
}

// New builds the component.
func New(d Deps) *Admin {
	now := d.Now
	if now == nil {
		now = time.Now
	}
	a := &Admin{d: d, setup: NewSetupBook(now), fail: &LoginLimiter{}, public: &LoginLimiter{}}
	a.scope = NewScopeDecider(ScopeDeps{
		Now:        now,
		Prefixes:   d.Prefixes,
		Container:  d.Container,
		Gateways:   d.Gateways,
		RemoteIP:   d.RemoteIP,
		FromPublic: d.FromPublic,
		LogGateway: d.LogGateway,
	})
	return a
}

// SetupBook exposes the first-run code book for root method wrappers/tests.
func (a *Admin) SetupBook() *SetupBook { return a.setup }

// ScopeDecider exposes the address decider for root wrappers.
func (a *Admin) ScopeDecider() *ScopeDecider { return a.scope }

func (a *Admin) now() time.Time {
	if a.d.Now != nil {
		return a.d.Now()
	}
	return time.Now()
}

func (a *Admin) logf(format string, args ...any) {
	if a.d.Logf != nil {
		a.d.Logf(format, args...)
	}
}

func (a *Admin) adminDB() (AdminStore, bool) {
	if a.d.AdminStore == nil {
		return nil, false
	}
	return a.d.AdminStore()
}

func (a *Admin) scopeNow() AdminScope {
	if a.d.Scope != nil {
		return a.d.Scope()
	}
	return AdminScope{}
}

func (a *Admin) sessionHours() int { return a.d.File().SessionLifetime() }

// --- cookies / sessions ------------------------------------------------------------------------------------------

const (
	adminCookiePath       = "/api/v1/admin/"
	adminSecureCookiePath = "/"
)

func adminCookiePathFor(secure bool, name string) string {
	if secure && strings.HasPrefix(name, "__Host-") {
		return adminSecureCookiePath
	}
	return adminCookiePath
}

// CompatibleAdminCookie returns the highest-precedence admin session cookie (same semantics as the root helper).
func CompatibleAdminCookie(r *http.Request) (*http.Cookie, error) {
	for _, name := range compat.AdminCookieNames(r.TLS != nil) {
		cookies := r.CookiesNamed(name)
		switch len(cookies) {
		case 0:
			continue
		case 1:
			return cookies[0], nil
		default:
			return nil, errDuplicateCookie
		}
	}
	return nil, http.ErrNoCookie
}

var errDuplicateCookie = errors.New("duplicate cookie")

// CurrentSession resolves the request's admin session, or nil when absent/invalid.
func (a *Admin) CurrentSession(r *http.Request) (*db.AdminSession, error) {
	c, err := CompatibleAdminCookie(r)
	if err != nil || c.Value == "" || len(c.Value) > 128 {
		return nil, nil
	}
	store, ok := a.adminDB()
	if !ok {
		return nil, errors.New("no database")
	}
	return store.AdminSessionByHash(r.Context(), SHA256Hex(c.Value))
}

// Session writes 401 login_required when there is no session.
func (a *Admin) Session(w http.ResponseWriter, r *http.Request) (*db.AdminSession, bool) {
	s, err := a.CurrentSession(r)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return nil, false
	}
	if s == nil {
		writeErrCode(w, http.StatusUnauthorized, "login_required", errors.New("sign in to the admin UI"))
		return nil, false
	}
	return s, true
}

func (a *Admin) startSession(w http.ResponseWriter, r *http.Request, store AdminStore) (*db.AdminSession, error) {
	value := RandomToken()
	hours := a.sessionHours()
	s := db.AdminSession{
		IDHash: SHA256Hex(value), CSRF: RandomToken(), ExpiresAt: a.now().Add(time.Duration(hours) * time.Hour),
		Source: MaskedSourceAddr(a.remoteIP(r)), UserAgent: TruncateRunes(r.UserAgent(), 200),
	}
	if err := store.CreateAdminSession(r.Context(), s); err != nil {
		return nil, err
	}
	secure := r.TLS != nil
	name := compat.AdminCookieNames(secure)[0]
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: adminCookiePathFor(secure, name), MaxAge: hours * 3600,
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode,
	})
	return &s, nil
}

func clearCookie(w http.ResponseWriter, r *http.Request) {
	secure := r.TLS != nil
	for _, name := range compat.AdminCookieNames(secure) {
		http.SetCookie(w, &http.Cookie{
			Name: name, Value: "", Path: adminCookiePathFor(secure, name), MaxAge: -1,
			HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode,
		})
	}
}

func (a *Admin) remoteIP(r *http.Request) netip.Addr {
	if a.d.RemoteIP != nil {
		return a.d.RemoteIP(r)
	}
	return RemoteAddrIP(r.RemoteAddr)
}

// --- sign-in limits -----------------------------------------------------------------------------------------------

func (a *Admin) retry(r *http.Request) time.Duration {
	now := a.now()
	if d := a.fail.Retry(SourceKey(r, a.remoteIP(r)), now, a.security()); d > 0 {
		return d
	}
	if !a.LANSource(r) {
		return a.public.Retry("public", now, a.publicLimits())
	}
	return 0
}

func (a *Admin) failed(r *http.Request) {
	now := a.now()
	a.fail.Fail(SourceKey(r, a.remoteIP(r)), now, a.security())
	if !a.LANSource(r) {
		a.public.Fail("public", now, a.publicLimits())
	}
}

// PublicLimits returns the security policy with the failure threshold multiplied by ten for the shared public budget.
func PublicLimits(s SecurityView) SecurityView {
	s.AuthFailures = s.Failures() * 10
	return s
}

func (a *Admin) security() SecurityView { return a.d.Security() }

func (a *Admin) publicLimits() SecurityView { return PublicLimits(a.security()) }

// LANSource reports whether the immediate source is LAN under a synthetic lan scope carrying the effective
// trusted CIDRs. The original adminLANSource deliberately evaluates the "lan" decision even when the configured
// access is loopback/cidrs/any, because the shared public rate-limit budget keys off whether the peer is LAN.
func (a *Admin) LANSource(r *http.Request) bool {
	cur := a.scopeNow()
	lan := AdminScope{Access: AccessLAN, Trusted: cur.Trusted}
	return a.scope.LANSource(lan, r)
}

func (a *Admin) rateLimited(w http.ResponseWriter, r *http.Request) bool {
	retry := a.retry(r)
	if retry <= 0 {
		return false
	}
	retryAfter(w, retry)
	seconds := max(1, int((retry+time.Second-1)/time.Second))
	writeErrorBody(w, http.StatusTooManyRequests, map[string]any{
		"error": "too many wrong passwords", "code": "rate_limited", "retry_after": seconds,
	})
	return true
}

func retryAfter(w http.ResponseWriter, retry time.Duration) {
	seconds := max(1, int((retry+time.Second-1)/time.Second))
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
}

func (a *Admin) AddrInScope(scope AdminScope, ip netip.Addr) bool {
	return a.scope.AddrInScope(scope, ip)
}

func (a *Admin) InScope(r *http.Request) bool  { return a.scope.InScope(a.scopeNow(), r) }
func (a *Admin) CanSetup(r *http.Request) bool { return a.scope.CanSetup(a.scopeNow(), r) }
func (a *Admin) WouldAllow(r *http.Request, scope AdminScope) bool {
	return a.scope.WouldAllow(scope, r)
}

// SetupCodeRequired mirrors the root rule: loopback connection address, or first_setup "code" from any source.
func (a *Admin) SetupCodeRequired(r *http.Request) bool {
	return a.remoteIP(r).IsLoopback() || a.d.FirstSetup() == FirstSetupCode
}

// StateView builds the /state response.
func (a *Admin) StateView(r *http.Request, store AdminStore, s *db.AdminSession) (StateView, error) {
	hash, err := store.AdminPasswordHash(r.Context())
	if err != nil {
		return StateView{}, err
	}
	v := StateView{PasswordSet: hash != "", CanSetup: hash == "" && a.CanSetup(r), HubName: a.d.HubName(), Version: a.d.Version()}
	v.SetupCodeRequired = v.CanSetup && a.SetupCodeRequired(r)
	if s != nil && hash != "" {
		v.LoggedIn, v.CSRF = true, s.CSRF
		at := s.ExpiresAt
		v.SessionExpiresAt = &at
	}
	return v, nil
}

func (a *Admin) signedIn(w http.ResponseWriter, r *http.Request, store AdminStore) {
	s, err := a.startSession(w, r, store)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	v, err := a.StateView(r, store, s)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, v)
}

// StartSession / SessionHours / SignedIn / RetryForTest / FailedForTest / RateLimited are root-adapter wrappers.
func (a *Admin) StartSession(w http.ResponseWriter, r *http.Request, store AdminStore) (*db.AdminSession, error) {
	return a.startSession(w, r, store)
}

func (a *Admin) SessionHours() int { return a.sessionHours() }

func (a *Admin) SignedIn(w http.ResponseWriter, r *http.Request, store AdminStore) {
	a.signedIn(w, r, store)
}
func (a *Admin) RetryForTest(r *http.Request) time.Duration              { return a.retry(r) }
func (a *Admin) FailedForTest(r *http.Request)                           { a.failed(r) }
func (a *Admin) RateLimited(w http.ResponseWriter, r *http.Request) bool { return a.rateLimited(w, r) }
