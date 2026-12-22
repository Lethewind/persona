// Package httpauth enforces the Hub's HTTP credential, route and response boundaries.
//
//persona:layer application
package httpauth

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"

	"github.com/nwverse/persona/server/internal/extwire"
)

const (
	URLSignParam      = "sig"
	URLSignVersion    = "v1"
	WSAuthSubprotocol = "persona"
	WSAuthTokenPrefix = "persona-auth."
)

func Credential(request *http.Request) (token string, signed bool, cleaned *http.Request) {
	token = strings.TrimPrefix(request.Header.Get("Authorization"), "Bearer ")
	subprotocol, cleaned, offered := extractWSSubprotocolToken(request)
	if token == "" {
		token = subprotocol
	}
	if token == "" && hasQueryParam(request.URL.RawQuery, URLSignParam) {
		signed = true
	} else if token == "" && !offered {
		token = request.URL.Query().Get("token")
	}
	return token, signed, cleaned
}

func TakeManagerProof(request *http.Request) (string, *http.Request) {
	proof := request.Header.Get(extwire.HeaderManagerProof)
	if _, present := request.Header[http.CanonicalHeaderKey(extwire.HeaderManagerProof)]; present {
		request = request.Clone(request.Context())
		request.Header.Del(extwire.HeaderManagerProof)
	}
	return proof, request
}

// hasQueryParam reports whether rawQuery contains a key matching name (decoded).
func hasQueryParam(rawQuery, name string) bool {
	if rawQuery == "" {
		return false
	}
	for _, part := range strings.Split(rawQuery, "&") {
		if part == "" {
			continue
		}
		k, _, _ := strings.Cut(part, "=")
		if k == name {
			return true
		}
		if decoded, err := url.QueryUnescape(k); err == nil && decoded == name {
			return true
		}
	}
	return false
}

// extractWSSubprotocolToken reads an auth credential carried via `Sec-WebSocket-Protocol: persona, persona-auth.<b64url>`
// on WebSocket upgrade requests and returns a cloned request with the `persona-auth.*` token stripped so downstream
// handlers and Accept never see or echo the credential.
func extractWSSubprotocolToken(r *http.Request) (string, *http.Request, bool) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return "", r, false
	}
	rawVals := r.Header.Values("Sec-WebSocket-Protocol")
	if len(rawVals) == 0 {
		return "", r, false
	}
	var kept []string
	var encoded string
	found := false
	invalid := false
	for _, header := range rawVals {
		for _, item := range strings.Split(header, ",") {
			proto := strings.TrimSpace(item)
			if proto == "" {
				continue
			}
			if rest, ok := strings.CutPrefix(proto, WSAuthTokenPrefix); ok {
				if found || rest == "" {
					invalid = true
				} else {
					encoded = rest
				}
				found = true
				continue
			}
			kept = append(kept, proto)
		}
	}
	if !found {
		return "", r, false
	}
	r2 := r.Clone(r.Context())
	if len(kept) > 0 {
		r2.Header.Set("Sec-WebSocket-Protocol", strings.Join(kept, ", "))
	} else {
		r2.Header.Del("Sec-WebSocket-Protocol")
	}
	if invalid {
		return "", r2, true
	}
	decoded, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(decoded) == 0 {
		return "", r2, true
	}
	return string(decoded), r2, true
}

// Credentials are long runs of visible ASCII (hex, base64url, a prefix); a signed URL's sig carries its claims.
const (
	minCredentialLen = 32
	maxCredentialLen = 8 << 10
)

// PresentedCredential is the credential r presents, read as the center's auth layer reads one (http.go auth: the
// Authorization header, then a persona-auth. subprotocol, then ?sig=, then ?token=), or "" when there is none in a
// credential's shape: an empty or one-letter value, a bare ?sig or control bytes is nothing a hub issued, and nothing
// worth a center's lookup for a blocked source (#28863).
func PresentedCredential(r *http.Request) string {
	token, signed, _ := Credential(r)
	if signed {
		sigs := r.URL.Query()[URLSignParam]
		if len(sigs) != 1 {
			return ""
		}
		if parts := strings.Split(sigs[0], "."); len(parts) != 3 || parts[0] != URLSignVersion || parts[1] == "" || parts[2] == "" {
			return ""
		}
		return credentialShaped(sigs[0])
	}
	return credentialShaped(token)
}

// credentialShaped is s when it could be a credential a hub issued, else "".
func credentialShaped(s string) string {
	if len(s) < minCredentialLen || len(s) > maxCredentialLen {
		return ""
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= ' ' || s[i] > '~' {
			return ""
		}
	}
	return s
}

// WSAuthForCenter moves the token of a persona-auth. subprotocol on /api/v1/ws into the Authorization
// header, which every center version reads. A web app as new as this member sends its token only in the subprotocol,
// and a center older than that (#27877) refused the socket with 401 although the token was valid (#28863). Such a
// center also names no subprotocol in its 101, and a browser that offered one fails the handshake without it: the
// request returns the one to name. A request with an Authorization header of its own goes as it is, and so does a
// token no hub issued (control bytes would not go in a header): the center refuses it with 401.
func WSAuthForCenter(r *http.Request) (*http.Request, string) {
	if r.URL.Path != "/api/v1/ws" || r.Header.Get("Authorization") != "" {
		return r, ""
	}
	tok, moved, ok := extractWSSubprotocolToken(r)
	if !ok || credentialShaped(tok) == "" {
		return r, ""
	}
	moved.Header.Set("Authorization", "Bearer "+tok)
	for _, offered := range moved.Header.Values("Sec-WebSocket-Protocol") {
		for item := range strings.SplitSeq(offered, ",") {
			if strings.TrimSpace(item) == WSAuthSubprotocol {
				return moved, WSAuthSubprotocol
			}
		}
	}
	return moved, ""
}
