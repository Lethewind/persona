package nodekit

import (
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// IsInspectableJSONContentType reports whether request Content-Encoding and Content-Type headers permit
// unambiguous UTF-8 JSON body inspection, rejecting RFC 2231 '*' parameters and non-UTF-8 charsets.
func IsInspectableJSONContentType(encodings, contentTypes []string, hasNonIdentity func([]string) bool) bool {
	if (hasNonIdentity != nil && hasNonIdentity(encodings)) || len(contentTypes) != 1 || strings.Contains(contentTypes[0], "*") {
		return false
	}
	mt, params, err := mime.ParseMediaType(contentTypes[0])
	if err != nil || (mt != "application/json" && !strings.HasSuffix(mt, "+json")) {
		return false
	}
	cs, hasCS := params["charset"]
	return (!hasCS || strings.EqualFold(cs, "utf-8") || strings.EqualFold(cs, "utf8")) && (len(params) == 0 || (len(params) == 1 && hasCS))
}

type gateBody struct {
	r io.Reader
	c io.Closer
}

func (b gateBody) Read(p []byte) (int, error) { return b.r.Read(p) }
func (b gateBody) Close() error               { return b.c.Close() }

// NewGateBody pairs a request body reader with its original closer.
func NewGateBody(r io.Reader, c io.Closer) io.ReadCloser {
	return gateBody{r: r, c: c}
}

// GateRest returns the unread remainder of r.Body capped at Content-Length when known.
func GateRest(r *http.Request, got int) io.Reader {
	if r.ContentLength < 0 {
		return r.Body
	}
	return io.LimitReader(r.Body, max(r.ContentLength-int64(got), 0))
}

// GateReplyCopy captures up to limit bytes of a 2xx JSON response body.
type GateReplyCopy struct {
	limit    int
	gunzip   func([]byte, int) ([]byte, bool)
	on       bool
	encoding string
	buf      []byte
	over     bool
}

// NewGateReplyCopy builds a bounded response body capture buffer using gunzip for gzip-encoded replies.
func NewGateReplyCopy(limit int, gunzip func([]byte, int) ([]byte, bool)) *GateReplyCopy {
	return &GateReplyCopy{limit: limit, gunzip: gunzip}
}

func (r *GateReplyCopy) add(b []byte) {
	if r == nil || !r.on || len(b) == 0 {
		return
	}
	room := r.limit - len(r.buf)
	if len(b) > room {
		b, r.over = b[:max(room, 0)], true
	}
	r.buf = append(r.buf, b...)
}

// TakeBytes returns the captured (and gunzipped when gzip-encoded) response bytes, releasing the buffer.
func (r *GateReplyCopy) TakeBytes() []byte {
	if r == nil {
		return nil
	}
	body := r.buf
	r.buf = nil
	if !r.on || r.over || len(body) == 0 {
		return nil
	}
	switch r.encoding {
	case "", "identity":
		return body
	case "gzip", "x-gzip":
		if r.gunzip != nil {
			if body, ok := r.gunzip(body, r.limit); ok {
				return body
			}
		}
	}
	return nil
}

// GateStatusWriter records the HTTP status code and optionally copies a bounded 2xx JSON response body.
type GateStatusWriter struct {
	w      http.ResponseWriter
	status int
	reply  *GateReplyCopy
	isJSON func(string) bool
}

// NewGateStatusWriter wraps w to observe response status and optional reply capture.
func NewGateStatusWriter(w http.ResponseWriter, reply *GateReplyCopy, isJSON func(string) bool) *GateStatusWriter {
	return &GateStatusWriter{w: w, reply: reply, isJSON: isJSON}
}

// Header forwards to the wrapped ResponseWriter.
func (s *GateStatusWriter) Header() http.Header { return s.w.Header() }

// Code returns the recorded HTTP status code.
func (s *GateStatusWriter) Code() int { return s.status }

// Reply returns the attached reply capture buffer, if any.
func (s *GateStatusWriter) Reply() *GateReplyCopy { return s.reply }

func (s *GateStatusWriter) WriteHeader(code int) {
	if code >= 200 && s.status == 0 {
		s.answered(code)
	}
	s.w.WriteHeader(code)
}

func (s *GateStatusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.answered(http.StatusOK)
	}
	n, err := s.w.Write(b)
	s.reply.add(b[:n])
	return n, err
}

func (s *GateStatusWriter) Unwrap() http.ResponseWriter { return s.w }

func (s *GateStatusWriter) answered(code int) {
	s.status = code
	if s.reply != nil && code/100 == 2 && s.isJSON != nil && s.isJSON(s.Header().Get("Content-Type")) {
		s.reply.on = true
		s.reply.encoding = strings.ToLower(strings.TrimSpace(s.Header().Get("Content-Encoding")))
	}
}

// GateAuthRef matches ${ENV_VAR} references inside a gate's Auth.Value template.
var GateAuthRef = lazyre.New(`\$\{([A-Z_][A-Z0-9_]*)\}`)

// GateAuthValue expands ${ENV_VAR} references inside a gate's Auth.Value template.
func GateAuthValue(tmpl string, env map[string]string) string {
	return GateAuthRef.ReplaceAllStringFunc(tmpl, func(m string) string { return env[m[2:len(m)-1]] })
}

// GateAgentToken extracts the Bearer token for an /agent/v1 gate using normalized pathPrefix.
func GateAgentToken(g proto.CommandGate, pathPrefix string) (string, bool) {
	if pathPrefix != "/agent/v1" || g.Auth == nil || !strings.EqualFold(g.Auth.Header, "Authorization") {
		return "", false
	}
	token, ok := strings.CutPrefix(GateAuthValue(g.Auth.Value, g.Env), "Bearer ")
	token = strings.TrimSpace(token)
	return token, ok && token != ""
}

// NormalizeAgentAccount normalizes the default agent account identifier "1" to "".
func NormalizeAgentAccount(account string) string {
	if account == "1" {
		return ""
	}
	return account
}

// GateAgentQueryAccount extracts the ol_account parameter from raw query string.
func GateAgentQueryAccount(raw string) string {
	query, _ := url.ParseQuery(raw)
	return query.Get("ol_account")
}

// GateAgentAccountHeader returns the last configured *-account header name for g.
func GateAgentAccountHeader(g proto.CommandGate) string {
	for i := len(g.Headers) - 1; i >= 0; i-- {
		if strings.HasSuffix(g.Headers[i], "-account") {
			return g.Headers[i]
		}
	}
	return ""
}

// GateAgentAccountEnv returns the last configured *_account allowed env var for g.
func GateAgentAccountEnv(g proto.CommandGate) string {
	for i := len(g.AllowedEnv) - 1; i >= 0; i-- {
		if strings.HasSuffix(strings.ToLower(g.AllowedEnv[i]), "_account") {
			return g.AllowedEnv[i]
		}
	}
	return ""
}

// GateAgentRequestAccount resolves the normalized agent account from request header or query string.
func GateAgentRequestAccount(g proto.CommandGate, pathPrefix string, r *http.Request) string {
	if _, ok := GateAgentToken(g, pathPrefix); !ok {
		return ""
	}
	account := ""
	if header := GateAgentAccountHeader(g); header != "" {
		account = r.Header.Get(header)
	}
	if account == "" {
		account = GateAgentQueryAccount(r.URL.RawQuery)
	}
	return NormalizeAgentAccount(account)
}
