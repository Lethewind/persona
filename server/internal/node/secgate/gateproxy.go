// Gate proxy HTTP parsing and bounded-body rules (tracking issue #33387,
// W10-1c3). These are the fail-closed path, encoding and read-limit rules the
// node root's gate proxy applies to every gated request. They are pure over
// their arguments and live here so the white-box suites exercise them without
// a *Node, a live listener or an upstream process.
package secgate

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"mime"
	"net/url"
	"slices"
	"strings"
)

// ValidateProxyPath validates and unescapes the escaped path after /<key>/. It
// rejects empty segments, dot segments and characters that could smuggle a
// traversal, a query/fragment or a backslash through the proxy. The returned
// path is the canonical slash-prefixed form.
func ValidateProxyPath(rawRest string) (string, error) {
	if rawRest == "" {
		return "/", nil
	}
	segs := strings.Split(rawRest, "/")
	var b strings.Builder
	b.Grow(len(rawRest) + 1)
	for i, rawSeg := range segs {
		if rawSeg == "" {
			if i == len(segs)-1 && len(segs) > 1 {
				b.WriteByte('/')
				continue
			}
			return "", errors.New("empty path segment")
		}
		seg, err := url.PathUnescape(rawSeg)
		if err != nil {
			return "", err
		}
		if seg == "." || seg == ".." {
			return "", errors.New("dot path segment")
		}
		for j := 0; j < len(seg); j++ {
			ch := seg[j]
			if ch < 0x20 || ch == 0x7f || ch == '/' || ch == '\\' || ch == '?' || ch == '#' {
				return "", errors.New("disallowed character in path")
			}
		}
		b.WriteByte('/')
		b.WriteString(seg)
	}
	return b.String(), nil
}

// HasNonIdentityContentEncoding reports whether Content-Encoding headers
// specify any coding other than RFC 9110 "identity" (uncompressed). Non-empty
// comma-only headers fail closed as opaque.
func HasNonIdentityContentEncoding(vals []string) bool {
	for _, v := range vals {
		if strings.TrimSpace(v) == "" {
			continue
		}
		sawToken := false
		for _, tok := range strings.Split(v, ",") {
			tok = strings.TrimSpace(tok)
			if tok == "" {
				continue
			}
			sawToken = true
			if !strings.EqualFold(tok, "identity") {
				return true
			}
		}
		if !sawToken {
			return true
		}
	}
	return false
}

// GateJSONContentType says whether a Content-Type is JSON's (the gate reads a
// request body by the same words): application/json or a +json suffix.
func GateJSONContentType(contentType string) bool {
	mt, _, _ := mime.ParseMediaType(contentType)
	return mt == "application/json" || strings.HasSuffix(mt, "+json")
}

// PassHeader reports whether a request header is safe to pass through to the
// upstream gate API: standard hop/request headers plus any explicitly allowed
// names. Authorization is never passed unless the gate itself allows it.
func PassHeader(name string, allowed []string) bool {
	switch name = strings.ToLower(name); name {
	case "accept", "accept-encoding", "accept-language", "content-type", "user-agent", "origin", "range", "if-none-match",
		"if-modified-since":
		return true
	}
	return name != "authorization" && slices.Contains(allowed, name)
}

// GunzipCapped decompresses b, which may expand to at most most bytes. It
// returns false when b is not gzip or expands beyond the cap. It reads at most
// most+1 bytes, so a small stream that inflates to gigabytes costs no more
// than an answer of most bytes.
func GunzipCapped(b []byte, most int) ([]byte, bool) {
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, false
	}
	return ReadCapped(zr, most)
}

// ReadCapped reads all of r, which may be at most most bytes; false when it
// has more or fails. It reads most+1 bytes at the most.
func ReadCapped(r io.Reader, most int) ([]byte, bool) {
	body, err := io.ReadAll(io.LimitReader(r, int64(most)+1))
	if err != nil || len(body) > most {
		return nil, false
	}
	return body, true
}
