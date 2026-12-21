package federation

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Pure text/encoding helpers copied verbatim from the root hub package so the
// moved cluster is self-contained. The root keeps aliases to these.

func hashToken(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func shortID(hubID string) string {
	return hubID[:min(len(hubID), 6)]
}

func itoa(n int) string { return strconv.Itoa(n) }

func isPlainEndpoint(e string) bool { return strings.HasPrefix(e, "http://") }

func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// writeErr/writeJSON are the thin apierr wrappers the root uses.
func writeErr(w http.ResponseWriter, status int, err error) { apierr.Write(w, status, err) }
func writeJSON(w http.ResponseWriter, v any)                { apierr.WriteJSON(w, v) }

func clip(s string, n int) string { return textfmt.Clip(s, n) }
func oneLine(s string) string     { return textfmt.OneLine(s) }

func remoteIP(r *http.Request) netip.Addr {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	return ip.Unmap()
}

func maskedSource(r *http.Request) string {
	ip := remoteIP(r)
	if !ip.IsValid() {
		return "unknown"
	}
	bits := 64
	if ip.Is4() {
		bits = 24
	}
	return netip.PrefixFrom(ip, bits).Masked().String()
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, v any, limit int64) error {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(v)
}

// writeBodyErr preserves the root body-limit contract: a MaxBytesError becomes
// 413 too_large; every other decode error is 400 with the caller's bad error.
func writeBodyErr(w http.ResponseWriter, err, bad error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		apierr.WriteCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge,
			fmt.Errorf("request body is larger than %d bytes", tooLarge.Limit))
		return
	}
	writeErr(w, http.StatusBadRequest, bad)
}
