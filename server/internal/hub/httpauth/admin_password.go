package httpauth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Response framing mirrors the hub root's errors.go/http.go helpers: apierr is the shared
// writer, so status codes and JSON bodies are byte-identical to the root handlers.
func writeJSON(w http.ResponseWriter, v any) { apierr.WriteJSON(w, v) }

func writeErr(w http.ResponseWriter, status int, err error) { apierr.Write(w, status, err) }

func writeErrCode(w http.ResponseWriter, status int, code string, err error) {
	apierr.WriteCode(w, status, code, err)
}

func writeErrorBody(w http.ResponseWriter, status int, body map[string]any) {
	apierr.WriteBody(w, status, body)
}

// ReadAdminJSON decodes a small JSON body into v (an empty body is {}).
var ReadAdminJSON = apierr.ReadAdminJSON

// The administrator's password and browser sessions (docs/operations/admin.md "Admin password and sessions").

// Argon2id at the low end of OWASP's recommendation (19 MiB, 2 passes): a sign-in costs one of
// these, and at most adminHashSlots run at once, so a burst of sign-ins cannot take more memory.
const (
	argonTime    = 2
	argonMemory  = 19 * 1024
	argonThreads = 1
	argonKeyLen  = 32
	argonSaltLen = 16

	AdminPasswordMin = 8
	// AdminPasswordBytes is the maximum accepted password length in bytes.
	AdminPasswordBytes = 256
	adminPasswordBytes = AdminPasswordBytes
)

var adminHashSlots = make(chan struct{}, 2)

func argonKey(password string, salt []byte, t, m uint32, p uint8, n uint32) []byte {
	adminHashSlots <- struct{}{}
	defer func() { <-adminHashSlots }()
	return argon2.IDKey([]byte(password), salt, t, m, p, n)
}

// HashAdminPassword is a PHC string: $argon2id$v=19$m=…,t=…,p=…$<salt>$<key>.
func HashAdminPassword(password string) (string, error) {
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argonKey(password, salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	enc := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonThreads,
		enc.EncodeToString(salt), enc.EncodeToString(key)), nil
}

// CheckAdminPassword compares in constant time; the parameters come from the stored hash, so
// stronger ones later keep old hashes working.
func CheckAdminPassword(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false
	}
	var m, t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil || m == 0 || t == 0 || p == 0 || m > 1<<20 || t > 16 {
		return false
	}
	enc := base64.RawStdEncoding
	salt, err := enc.DecodeString(parts[4])
	if err != nil {
		return false
	}
	want, err := enc.DecodeString(parts[5])
	if err != nil || len(want) == 0 || len(want) > 64 {
		return false
	}
	got := argonKey(password, salt, t, m, p, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// AdminPasswordProblem is why a new password is refused, nil when it is fine.
func AdminPasswordProblem(password string) error {
	switch {
	case utf8.RuneCountInString(password) < AdminPasswordMin:
		return i18n.Err("hub-admin_auth.password_too_short", i18n.Args{"min": AdminPasswordMin})
	case len(password) > adminPasswordBytes:
		return i18n.Err("hub-admin_auth.password_too_long", i18n.Args{"max": adminPasswordBytes})
	case strings.TrimSpace(password) == "":
		return i18n.Err("hub-admin_auth.password_blank")
	}
	return nil
}

func SHA256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func RandomToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func TruncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// IsMasterToken reports whether presented equals the configured master token in constant time and
// the request came from loopback, matching the reload/setup-code gate.
func IsMasterToken(r *http.Request, token string, loopback bool) bool {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	return loopback && tok != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(token)) == 1
}

var errNoDatabase = errors.New("no database")
