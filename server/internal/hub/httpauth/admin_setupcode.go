package httpauth

import (
	"crypto/rand"
	"crypto/subtle"
	"strings"
	"sync"
	"time"
)

// The first-run setup code (docs/operations/admin.md "Admin password and sessions"). A request
// from this machine's loopback may be a browser here, or the internet through a reverse proxy on
// this machine that adds no forwarding header: both look the same. Setting the first password from
// loopback therefore takes a one-time code only someone who can work on the hub's machine sees.

const (
	SetupCodeLifetime = 10 * time.Minute
	setupCodeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // no 0 / O, 1 / I
)

type setupCode struct {
	hash    string
	expires time.Time
}

// SetupBook is the single writer for the live first-run code.
type SetupBook struct {
	mu   sync.Mutex
	now  func() time.Time
	code *setupCode
}

// NewSetupBook builds the code book.
func NewSetupBook(now func() time.Time) *SetupBook {
	if now == nil {
		now = time.Now
	}
	return &SetupBook{now: now}
}

// NewCode replaces any earlier code: XXXX-XXXX, 40 random bits, ten minutes, one use. It
// returns the plaintext code (shown once) and its expiry.
func (b *SetupBook) NewCode() (string, time.Time) {
	buf := make([]byte, 8)
	_, _ = rand.Read(buf)
	var code strings.Builder
	for i, c := range buf {
		if i == 4 {
			code.WriteByte('-')
		}
		code.WriteByte(setupCodeAlphabet[int(c)%len(setupCodeAlphabet)])
	}
	expires := b.now().Add(SetupCodeLifetime)
	plain := code.String()
	b.mu.Lock()
	b.code = &setupCode{hash: SHA256Hex(NormalizeSetupCode(plain)), expires: expires}
	b.mu.Unlock()
	return plain, expires
}

func NormalizeSetupCode(s string) string {
	return strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(s)))
}

// Use checks a code and spends it when it is right.
func (b *SetupBook) Use(code string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.code
	if c == nil || !b.now().Before(c.expires) || code == "" {
		return false
	}
	if subtle.ConstantTimeCompare([]byte(SHA256Hex(NormalizeSetupCode(code))), []byte(c.hash)) != 1 {
		return false
	}
	b.code = nil
	return true
}

// Live reports whether an unspent, unexpired code exists.
func (b *SetupBook) Live() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.code != nil && b.now().Before(b.code.expires)
}

// ExpiresAt returns the live code's expiry (zero when none).
func (b *SetupBook) ExpiresAt() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.code == nil {
		return time.Time{}
	}
	return b.code.expires
}
