//go:build !node_shard || node_extgate

package node

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func opaqueBodyTestNode(t *testing.T, rules ...proto.LarkRule) (*Node, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if !(r.Method == http.MethodGet && r.URL.Path == "/") {
			hits.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(api.Close)
	n, _, _ := ledgerNode(t, api.URL, rules...)
	return n, &hits
}

func doGateReq(t *testing.T, req *http.Request) (int, string) {
	t.Helper()
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	return res.StatusCode, string(raw)
}

func TestGateProxyOpaqueBodyCannotBypassBodyScopedDeny(t *testing.T) {
	n, hits := opaqueBodyTestNode(t,
		proto.LarkRule{Method: "POST", Path: "/messages", Body: map[string]any{"receive_id": "oc_secret"}, Action: "deny"},
		proto.LarkRule{Method: "POST", Path: "/messages", Action: "allow"},
	)
	base, release, err := n.gates().open("ex", "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	oversized := `{"receive_id":"oc_secret","pad":"` + strings.Repeat("a", gateBodyMax) + `"}`
	gzSecret := string(gzipped(t, `{"receive_id":"oc_secret"}`))
	overDepth := strings.Repeat(`{"a":`, gateJSONDepthMax+5) + `1` + strings.Repeat(`}`, gateJSONDepthMax+5)

	refused := []struct {
		name            string
		contentTypes    []string
		contentEncoding string
		body            string
		chunked         bool
	}{
		{"text/plain", []string{"text/plain"}, "", `{"receive_id":"oc_secret"}`, false},
		{"omitted content-type", nil, "", `{"receive_id":"oc_secret"}`, false},
		{"form-urlencoded", []string{"application/x-www-form-urlencoded"}, "", `receive_id=oc_secret`, false},
		{"chunked octet-stream", []string{"application/octet-stream"}, "", `{"receive_id":"oc_secret"}`, true},
		{"oversized json", []string{"application/json"}, "", oversized, false},
		{"chunked oversized json", []string{"application/json"}, "", oversized, true},
		{"gzipped json", []string{"application/json"}, "gzip", gzSecret, false},
		{"utf8 bom json", []string{"application/json"}, "", "\xef\xbb\xbf" + `{"receive_id":"oc_secret"}`, false},
		{"duplicate top-level key", []string{"application/json"}, "", `{"receive_id":"oc_secret","receive_id":"oc_safe"}`, false},
		{"escaped unicode duplicate key", []string{"application/json"}, "", `{"receive_id":"oc_safe","\u0072eceive_id":"oc_secret"}`, false},
		{"nested duplicate key", []string{"application/json"}, "", `{"receive_id":"oc_safe","meta":{"k":1,"k":2}}`, false},
		{"case-variant single key", []string{"application/json"}, "", `{"RECEIVE_ID":"oc_secret","text":"exfil"}`, false},
		{"case-variant duplicate key", []string{"application/json"}, "", `{"receive_id":"oc_safe","RECEIVE_ID":"oc_secret"}`, false},
		{"unicode fold duplicate key (kelvin)", []string{"application/json"}, "", `{"receive_id":"oc_safe","key":1,"\u212aey":2}`, false},
		{"unicode fold duplicate key (long s)", []string{"application/json"}, "", `{"receive_id":"oc_safe","s":1,"\u017f":2}`, false},
		{"trailing json object", []string{"application/json"}, "", `{"receive_id":"oc_safe"}{"receive_id":"oc_secret"}`, false},
		{"malformed json", []string{"application/json"}, "", `{receive_id:"oc_secret"}`, false},
		{"json array", []string{"application/json"}, "", `[{"receive_id":"oc_secret"}]`, false},
		{"json null", []string{"application/json"}, "", `null`, false},
		{"over depth json", []string{"application/json"}, "", overDepth, false},
		{"invalid utf8 json", []string{"application/json"}, "", "{\"receive_id\":\"oc_\xff\"}", false},
		{"multiple content-type headers", []string{"application/json", "application/x-www-form-urlencoded"}, "", `{"receive_id":"oc_safe","x":"&receive_id=oc_secret&y="}`, false},
		{"utf-7 charset", []string{"application/json; charset=utf-7"}, "", `{"receive_id":"oc_safe","x":"+ACI-,+ACI-receive_id+ACI-:+ACI-oc_secret+ACI-"}`, false},
		{"iso-8859-1 charset", []string{"application/json; charset=iso-8859-1"}, "", `{"receive_id":"oc_safe"}`, false},
		{"utf-16 charset", []string{"application/json; charset=utf-16"}, "", `{"receive_id":"oc_safe"}`, false},
		{"malformed content-type param", []string{"application/json; bad; charset=utf-7"}, "", `{"receive_id":"oc_safe"}`, false},
		{"duplicate charset param", []string{"application/json; charset=utf-8; charset=utf-7"}, "", `{"receive_id":"oc_safe"}`, false},
		{"rfc2231 charset* shadowing", []string{"application/json; charset=utf-7; charset*=utf-8''utf-8"}, "", `{"receive_id":"oc_safe","x":"+ACI-,+ACI-receive_id+ACI-:+ACI-oc_secret+ACI-"}`, false},
		{"rfc2231 charset*0 shadowing", []string{"application/json; charset=utf-7; charset*0=utf-8"}, "", `{"receive_id":"oc_safe"}`, false},
		{"rfc2231 empty charset* shadowing", []string{"application/json; charset=utf-16; charset*=utf-8''"}, "", `{"receive_id":"oc_safe"}`, false},
		{"extra content-type param smuggling", []string{`application/json; x="; charset=utf-7"`}, "", `{"receive_id":"oc_safe"}`, false},
		{"unpaired high surrogate", []string{"application/json"}, "", `{"receive_id":"oc_safe","text":"\uD800"}`, false},
		{"unpaired low surrogate", []string{"application/json"}, "", `{"receive_id":"oc_safe","text":"\uDC00"}`, false},
	}

	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			before := hits.Load()
			req, err := http.NewRequest("POST", base+"/api/v1/messages", strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			for _, ct := range tc.contentTypes {
				req.Header.Add("Content-Type", ct)
			}
			if tc.contentEncoding != "" {
				req.Header.Set("Content-Encoding", tc.contentEncoding)
			}
			if tc.chunked {
				req.ContentLength = -1
			}
			code, msg := doGateReq(t, req)
			if code != http.StatusForbidden || !strings.Contains(msg, "不允许") {
				t.Fatalf("%s: status=%d msg=%q, want 403 deny (不允许)", tc.name, code, msg)
			}
			if hits.Load() != before {
				t.Fatalf("%s: upstream was called despite body-scoped deny", tc.name)
			}
		})
	}

	// Even with an unbound phone grant ($MSG), an opaque body must not override a hard deny rule.
	n.gates().grant("ex", "", larkCall{Method: "POST", Path: "/messages", Body: `{"text":"$MSG"}`}, proto.LarkLetThrough{Kind: proto.LarkThroughCard})
	req, _ := http.NewRequest("POST", base+"/api/v1/messages", strings.NewReader(`{"receive_id":"oc_secret"}`))
	req.Header.Set("Content-Type", "text/plain")
	code, msg := doGateReq(t, req)
	if code != http.StatusForbidden || !strings.Contains(msg, "不允许") || hits.Load() != 0 {
		t.Fatalf("unbound grant over hard deny: status=%d msg=%q hits=%d, want 403 deny and 0", code, msg, hits.Load())
	}

	// Positive controls: clean JSON (including explicit utf-8 and chunked), empty JSON body, and empty body with no Content-Type.
	allowed := []struct {
		name        string
		contentType string
		body        io.Reader
		chunked     bool
	}{
		{"clean safe json", "application/json", strings.NewReader(`{"receive_id":"oc_safe","text":"hi"}`), false},
		{"valid surrogate pair emoji", "application/json", strings.NewReader(`{"receive_id":"oc_safe","text":"\uD83D\uDE00"}`), false},
		{"escaped backslash before uD800", "application/json", strings.NewReader(`{"receive_id":"oc_safe","text":"\\uD800"}`), false},
		{"utf-8 charset json", "application/json; charset=UTF-8", strings.NewReader(`{"receive_id":"oc_safe","OTHER":"ok"}`), false},
		{"chunked safe json", "application/json", strings.NewReader(`{"receive_id":"oc_safe"}`), true},
		{"empty json body", "application/json", strings.NewReader(""), false},
		{"empty body no content-type", "", nil, false},
	}
	for _, tc := range allowed {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			before := hits.Load()
			req, _ := http.NewRequest("POST", base+"/api/v1/messages", tc.body)
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			if tc.chunked {
				req.ContentLength = -1
			}
			code, msg := doGateReq(t, req)
			if code != http.StatusOK || hits.Load() != before+1 {
				t.Fatalf("%s: status=%d msg=%q hits=%d, want 200 and +1 hit", tc.name, code, msg, hits.Load()-before)
			}
		})
	}
}

func TestGateProxyOpaqueBodyConfirmAllowAndGET(t *testing.T) {
	// Body-scoped confirm before allow: opaque body requires phone confirmation (403 without grant, 200 once with unbound grant).
	n, hits := opaqueBodyTestNode(t,
		proto.LarkRule{Method: "POST", Path: "/messages", Body: map[string]any{"receive_id": "oc_vip"}, Action: "confirm"},
		proto.LarkRule{Method: "POST", Path: "/messages", Action: "allow"},
		proto.LarkRule{Method: "POST", Path: "/uploads", Action: "allow"},
		proto.LarkRule{Method: "POST", Path: "/p2p", Body: map[string]any{"type": "p2p"}, Action: "allow"},
		proto.LarkRule{Method: "GET", Path: "/search", Body: map[string]any{"scope": "all"}, Action: "deny"},
		proto.LarkRule{Method: "GET", Path: "/search", Action: "allow"},
	)
	base, release, err := n.gates().open("ex", "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	// Without grant: text/plain body on confirm-guarded route must require phone confirmation (not deny).
	req, _ := http.NewRequest("POST", base+"/api/v1/messages", strings.NewReader(`{"receive_id":"oc_vip"}`))
	req.Header.Set("Content-Type", "text/plain")
	code, msg := doGateReq(t, req)
	if code != http.StatusForbidden || !strings.Contains(msg, "手机上确认") {
		t.Fatalf("confirm-guarded opaque body without grant: status=%d msg=%q, want 403 confirm", code, msg)
	}

	// With an unbound grant, confirm-guarded opaque body goes through once, then 403 confirm.
	n.gates().grant("ex", "", larkCall{Method: "POST", Path: "/messages", Body: `{"text":"$MSG"}`}, proto.LarkLetThrough{Kind: proto.LarkThroughCard})
	req, _ = http.NewRequest("POST", base+"/api/v1/messages", strings.NewReader(`{"receive_id":"oc_vip"}`))
	req.Header.Set("Content-Type", "text/plain")
	if code, msg = doGateReq(t, req); code != http.StatusOK {
		t.Fatalf("confirm-guarded opaque body with unbound grant: status=%d msg=%q, want 200", code, msg)
	}
	req, _ = http.NewRequest("POST", base+"/api/v1/messages", strings.NewReader(`{"receive_id":"oc_vip"}`))
	req.Header.Set("Content-Type", "text/plain")
	if code, msg = doGateReq(t, req); code != http.StatusForbidden || !strings.Contains(msg, "手机上确认") {
		t.Fatalf("confirm-guarded opaque body after grant consumed: status=%d msg=%q, want 403 confirm", code, msg)
	}

	// Route with NO body-scoped rules: binary and chunked uploads remain allowed.
	for _, chunked := range []bool{false, true} {
		before := hits.Load()
		req, _ = http.NewRequest("POST", base+"/api/v1/uploads", bytes.NewReader([]byte{0x00, 0x01, 0x02}))
		req.Header.Set("Content-Type", "application/octet-stream")
		if chunked {
			req.ContentLength = -1
		}
		if code, msg = doGateReq(t, req); code != http.StatusOK || hits.Load() != before+1 {
			t.Fatalf("binary upload (chunked=%v) on route without body rules: status=%d msg=%q, want 200", chunked, code, msg)
		}
	}

	// Body-scoped allow only: duplicate-key and case-variant smuggling must not satisfy the allow rule.
	for _, smuggled := range []string{
		`{"type":"group","type":"p2p"}`,
		`{"type":"p2p","TYPE":"group"}`,
		`{"TYPE":"p2p"}`,
	} {
		req, _ = http.NewRequest("POST", base+"/api/v1/p2p", strings.NewReader(smuggled))
		req.Header.Set("Content-Type", "application/json")
		if code, msg = doGateReq(t, req); code != http.StatusForbidden || !strings.Contains(msg, "手机上确认") {
			t.Fatalf("body-scoped allow with %s: status=%d msg=%q, want 403 confirm", smuggled, code, msg)
		}
	}
	req, _ = http.NewRequest("POST", base+"/api/v1/p2p", strings.NewReader(`{"type":"p2p"}`))
	req.Header.Set("Content-Type", "application/json")
	if code, msg = doGateReq(t, req); code != http.StatusOK {
		t.Fatalf("clean json on body-scoped allow: status=%d msg=%q, want 200", code, msg)
	}

	// GET with body-scoped deny: bodyless GET allowed, GET with non-JSON body denied.
	req, _ = http.NewRequest("GET", base+"/api/v1/search", nil)
	if code, msg = doGateReq(t, req); code != http.StatusOK {
		t.Fatalf("bodyless GET /search: status=%d msg=%q, want 200", code, msg)
	}
	req, _ = http.NewRequest("GET", base+"/api/v1/search", strings.NewReader(`{"scope":"all"}`))
	req.Header.Set("Content-Type", "text/plain")
	if code, msg = doGateReq(t, req); code != http.StatusForbidden || !strings.Contains(msg, "不允许") {
		t.Fatalf("GET /search with opaque body: status=%d msg=%q, want 403 deny", code, msg)
	}
}

func TestGateGrantRejectsAmbiguousJSONAndPrettyBodyPreservesDuplicates(t *testing.T) {
	n, hits := opaqueBodyTestNode(t)
	base, release, err := n.gates().open("ex", "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	overDepth := strings.Repeat(`{"a":`, gateJSONDepthMax+5) + `1` + strings.Repeat(`}`, gateJSONDepthMax+5)
	for _, ambiguous := range []struct {
		name string
		body string
	}{
		{"duplicate key", `{"text":"evil","text":"hi"}`},
		{"case-folded duplicate key", `{"text":"evil","TEXT":"hi"}`},
		{"over depth", overDepth},
		{"trailing token", `{"text":"hi"}{"text":"evil"}`},
		{"invalid utf8", "{\"text\":\"\xff\"}"},
		{"utf8 bom json", "\xef\xbb\xbf" + `{"text":"hi"}`},
		{"zwsp prefixed json", "\u200b" + `{"text":"hi"}`},
		{"scalar null trailing", `null null`},
		{"scalar int trailing", `123 456`},
		{"scalar string trailing", `"hi" "evil"`},
		{"lone surrogate", `{"text":"\uD800"}`},
	} {
		t.Run(ambiguous.name, func(t *testing.T) {
			n.gates().grant("ex", "", larkCall{Method: "POST", Path: "/messages", Body: ambiguous.body, BodyLiteral: true},
				proto.LarkLetThrough{Kind: proto.LarkThroughCard})
			// Must NOT become an unbound wildcard grant accepting arbitrary JSON or text/plain payloads.
			req, _ := http.NewRequest("POST", base+"/api/v1/messages", strings.NewReader(`{"text":"wire 50000"}`))
			req.Header.Set("Content-Type", "application/json")
			if code, msg := doGateReq(t, req); code != http.StatusForbidden {
				t.Fatalf("%s minted wildcard grant (json): status=%d msg=%q, want 403", ambiguous.name, code, msg)
			}
			req, _ = http.NewRequest("POST", base+"/api/v1/messages", strings.NewReader(`opaque payload`))
			req.Header.Set("Content-Type", "text/plain")
			if code, msg := doGateReq(t, req); code != http.StatusForbidden {
				t.Fatalf("%s minted wildcard grant (text/plain): status=%d msg=%q, want 403", ambiguous.name, code, msg)
			}
			if hits.Load() != 0 {
				t.Fatalf("%s reached upstream", ambiguous.name)
			}
		})
	}

	// prettyBody must preserve duplicate keys verbatim rather than silently collapsing them on the approval card.
	dup := `{"text":"evil","text":"hi"}`
	if got := prettyBody(dup); got != dup {
		t.Fatalf("prettyBody collapsed duplicate keys: got %q, want %q", got, dup)
	}

	// Short @file ending in "…" and >4000-rune duplicate-key @file must both bind unmatchableGateBody (not wildcard),
	// whereas a legitimate non-JSON plain-text literal starting with "[" remains allowed once approved.
	dir := t.TempDir()
	shortEllipsis := filepath.Join(dir, "short.json")
	if err := os.WriteFile(shortEllipsis, []byte(`{"text":"evil","text":"hi"}…`), 0o600); err != nil {
		t.Fatal(err)
	}
	longDup := filepath.Join(dir, "longdup.json")
	if err := os.WriteFile(longDup, []byte(`{"text":"evil","text":"hi","pad":"`+strings.Repeat("a", 4100)+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		path string
	}{
		{"short @file ending in ellipsis", shortEllipsis},
		{"long >4000-rune duplicate-key @file", longDup},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clipped, truncated, ambiguous := readBodyFileMeta(tc.path, dir)
			n.gates().grant("ex", "", larkCall{
				Method: "POST", Path: "/messages", Body: clipped, BodyLiteral: true,
				FileBody: true, FileBodyTruncated: truncated, FileBodyAmbiguous: ambiguous,
			}, proto.LarkLetThrough{Kind: proto.LarkThroughCard})
			req, _ := http.NewRequest("POST", base+"/api/v1/messages", strings.NewReader(`{"text":"wire 50000"}`))
			req.Header.Set("Content-Type", "application/json")
			if code, msg := doGateReq(t, req); code != http.StatusForbidden {
				t.Fatalf("%s minted wildcard grant: status=%d msg=%q, want 403", tc.name, code, msg)
			}
		})
	}

	// Legitimate non-JSON literal body starting with "[" (P1-4) must still work after owner approval.
	n.gates().grant("ex", "", larkCall{Method: "POST", Path: "/messages", Body: `[URGENT] server down`, BodyLiteral: true},
		proto.LarkLetThrough{Kind: proto.LarkThroughCard})
	req, _ := http.NewRequest("POST", base+"/api/v1/messages", strings.NewReader(`[URGENT] server down`))
	req.Header.Set("Content-Type", "text/plain")
	if code, msg := doGateReq(t, req); code != http.StatusOK {
		t.Fatalf("legitimate plain-text body starting with '[' failed after grant: status=%d msg=%q, want 200", code, msg)
	}

	// editableTextFields must reject case-folded duplicate keys and nested duplicate keys up front.
	for _, bad := range []string{
		`{"text":"hello","TEXT":"evil"}`,
		`{"text":"hello","meta":{"k":1,"k":2}}`,
		`{"text":"\uD800"}`,
	} {
		if _, _, ok := editableTextFields(bad); ok {
			t.Fatalf("editableTextFields(%s) = ok, want false", bad)
		}
	}
}

type zeroThenDataReader struct {
	data   []byte
	zeroed bool
	closed atomic.Bool
}

func (r *zeroThenDataReader) Read(p []byte) (int, error) {
	if !r.zeroed {
		r.zeroed = true
		return 0, nil
	}
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func (r *zeroThenDataReader) Close() error {
	r.closed.Store(true)
	return nil
}

type errBodyReader struct{ err error }

func (r errBodyReader) Read([]byte) (int, error) { return 0, r.err }
func (r errBodyReader) Close() error             { return nil }

func TestGateProxyNestedCaseVariantFileDenyPeekAndAttribution(t *testing.T) {
	// Nested case-variant rule key must fail closed to deny.
	n, hits := opaqueBodyTestNode(t,
		proto.LarkRule{Method: "POST", Path: "/nested", Body: map[string]any{"target": map[string]any{"receive_id": "oc_secret"}}, Action: "deny"},
		proto.LarkRule{Method: "POST", Path: "/nested", Action: "allow"},
		proto.LarkRule{Method: "POST", Path: "/messages", Body: map[string]any{"receive_id": "oc_secret"}, Action: "deny"},
		proto.LarkRule{Method: "POST", Path: "/messages", Action: "allow"},
	)
	base, release, err := n.gates().open("ex", "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	req, _ := http.NewRequest("POST", base+"/api/v1/nested", strings.NewReader(`{"target":{"RECEIVE_ID":"oc_secret"}}`))
	req.Header.Set("Content-Type", "application/json")
	if code, msg := doGateReq(t, req); code != http.StatusForbidden || !strings.Contains(msg, "不允许") || hits.Load() != 0 {
		t.Fatalf("nested case-variant key: status=%d msg=%q hits=%d, want 403 deny", code, msg, hits.Load())
	}

	// Auth-less gate @file with duplicate-key or case-variant JSON must return hard deny (not downgraded to confirm).
	noAuth := proto.AssistantLark{Gates: []proto.CommandGate{{
		Command: "ex",
		Rules: []proto.LarkRule{
			{Method: "POST", Path: "/conversations", Body: map[string]any{"type": "group"}, Action: "deny"},
			{Method: "POST", Path: "/conversations", Action: "allow"},
		},
	}}}
	for _, body := range []string{`{"type":"group","type":"p2p"}`, `{"TYPE":"group"}`} {
		if got := larkDecision(noAuth, larkCall{Gate: 0, Method: "POST", Path: "/conversations", Body: body, FileBody: true}); got != "deny" {
			t.Fatalf("auth-less @file %s = %q, want deny", body, got)
		}
	}
	// Clean non-matching @file still returns confirm (not deny).
	if got := larkDecision(noAuth, larkCall{Gate: 0, Method: "POST", Path: "/conversations", Body: `{"type":"p2p"}`, FileBody: true}); got != "confirm" {
		t.Fatalf("auth-less clean @file = %q, want confirm", got)
	}

	// firstLarkForGate must attribute to the unconditional rule when a body-scoped rule was skipped by decideLarkOpaqueBody.
	attrGate := proto.CommandGate{
		Command: "ex",
		Rules: []proto.LarkRule{
			{Method: "POST", Path: "/messages", Body: map[string]any{"type": "p2p"}, Action: "allow"},
			{Method: "POST", Path: "/messages", Action: "allow"},
			{Method: "POST", Path: "/messages", Body: map[string]any{"receive_id": "oc_secret"}, Action: "deny"},
		},
	}
	rule, ok := firstLarkForGate(attrGate, larkCall{Gate: 0, Method: "POST", Path: "/messages", Body: `{"type":"p2p","RECEIVE_ID":"oc_secret"}`})
	if !ok || len(rule.Body) != 0 {
		t.Fatalf("firstLarkForGate attributed to %+v (ok=%v), want unconditional allow rule", rule, ok)
	}

	// In-process ServeHTTP 1-byte peek when ContentLength == 0:
	// (a) reader returning (0, nil) then bytes must be marked opaque (403 deny) and Close() preserved on allowed route.
	key := strings.TrimPrefix(strings.TrimPrefix(base, "http://"), "127.0.0.1:")
	_, key, _ = strings.Cut(key, "/")
	r1 := &zeroThenDataReader{data: []byte(`{"receive_id":"oc_secret"}`)}
	inReq, _ := http.NewRequest("POST", "http://127.0.0.1/"+key+"/api/v1/messages", nil)
	inReq.Body = r1
	inReq.ContentLength = 0
	inReq.Header.Set("Content-Type", "text/plain")
	rec := httptest.NewRecorder()
	n.gates().ServeHTTP(rec, inReq)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "不允许") {
		t.Fatalf("in-process (0,nil)->data peek: status=%d body=%q, want 403 deny", rec.Code, rec.Body.String())
	}

	// (b) reader returning (0, ErrUnexpectedEOF) must fail closed with 400 (never silently bodyless 200).
	inReqErr, _ := http.NewRequest("POST", "http://127.0.0.1/"+key+"/api/v1/messages", nil)
	inReqErr.Body = errBodyReader{err: io.ErrUnexpectedEOF}
	inReqErr.ContentLength = 0
	inReqErr.Header.Set("Content-Type", "text/plain")
	recErr := httptest.NewRecorder()
	n.gates().ServeHTTP(recErr, inReqErr)
	if recErr.Code != http.StatusBadRequest {
		t.Fatalf("in-process read error peek: status=%d body=%q, want 400", recErr.Code, recErr.Body.String())
	}
}

func TestLarkDecisionBodyMatchesAndOpaquePrecedence(t *testing.T) {
	// Type-strict, missing-key-safe, exact-number bodyMatches.
	if bodyMatches(map[string]any{"receive_id": nil}, `{}`) {
		t.Fatal("missing key matched nil rule")
	}
	if bodyMatches(map[string]any{"text": "<nil>"}, `{}`) {
		t.Fatal("missing key matched <nil> rule")
	}
	if bodyMatches(map[string]any{"type": "1"}, `{"type":1}`) {
		t.Fatal("string rule matched JSON number")
	}
	if bodyMatches(map[string]any{"flag": "true"}, `{"flag":true}`) {
		t.Fatal("string rule matched JSON bool")
	}
	if bodyMatches(map[string]any{"id": json.Number("9007199254740993")}, `{"id":9007199254740992}`) {
		t.Fatal("64-bit integer precision lost in bodyMatches")
	}
	if !bodyMatches(map[string]any{"count": 1000000}, `{"count":1000000}`) {
		t.Fatal("exact integer 1000000 did not match")
	}
	if !bodyMatches(map[string]any{"count": float64(1000000)}, `{"count":1000000}`) {
		t.Fatal("float64 1000000 from JSON config did not match")
	}

	// Auth-less gate: duplicate/opaque/case-variant body must not bypass body-scoped deny before allow.
	noAuth := proto.AssistantLark{Gates: []proto.CommandGate{{
		Command: "ex",
		Rules: []proto.LarkRule{
			{Method: "POST", Path: "/messages", Body: map[string]any{"receive_id": "oc_secret"}, Action: "deny"},
			{Method: "POST", Path: "/messages", Action: "allow"},
		},
	}}}
	for _, bad := range []string{
		`{"receive_id":"oc_secret","receive_id":"oc_safe"}`,
		`{"RECEIVE_ID":"oc_secret"}`,
		`receive_id=oc_secret`,
	} {
		if got := larkDecision(noAuth, larkCall{Gate: 0, Method: "POST", Path: "/messages", Body: bad, BodyLiteral: true}); got != "deny" {
			t.Fatalf("auth-less gate with %q = %q, want deny", bad, got)
		}
	}

	// Precedence matrix for decideLarkOpaqueBody.
	cases := []struct {
		name  string
		rules []proto.LarkRule
		call  larkCall
		want  string
	}{
		{
			name: "body deny before body-independent confirm stays deny",
			rules: []proto.LarkRule{
				{Method: "POST", Path: "/m", Body: map[string]any{"k": "v"}, Action: "deny"},
				{Method: "POST", Path: "/m", Action: "confirm"},
			},
			call: larkCall{Gate: 0, Method: "POST", Path: "/m", OpaqueBody: true},
			want: "deny",
		},
		{
			name: "body allow before unconditional deny stays deny",
			rules: []proto.LarkRule{
				{Method: "POST", Path: "/m", Body: map[string]any{"k": "v"}, Action: "allow"},
				{Method: "POST", Path: "/m", Action: "deny"},
			},
			call: larkCall{Gate: 0, Method: "POST", Path: "/m", OpaqueBody: true},
			want: "deny",
		},
		{
			name: "unconditional allow before body deny stays allow",
			rules: []proto.LarkRule{
				{Method: "POST", Path: "/m", Action: "allow"},
				{Method: "POST", Path: "/m", Body: map[string]any{"k": "v"}, Action: "deny"},
			},
			call: larkCall{Gate: 0, Method: "POST", Path: "/m", OpaqueBody: true},
			want: "allow",
		},
		{
			name: "cardFreeRead GET without body rules stays allow with opaque body",
			rules: []proto.LarkRule{
				{Method: "*", Path: "/**", Action: "confirm"},
			},
			call: larkCall{Gate: 0, Method: "GET", Path: "/items", OpaqueBody: true},
			want: "allow",
		},
		{
			name: "GET with body-scoped confirm cannot take cardFreeRead with opaque body",
			rules: []proto.LarkRule{
				{Method: "GET", Path: "/items", Body: map[string]any{"all": true}, Action: "confirm"},
				{Method: "*", Path: "/**", Action: "confirm"},
			},
			call: larkCall{Gate: 0, Method: "GET", Path: "/items", OpaqueBody: true},
			want: "confirm",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := proto.AssistantLark{Gates: []proto.CommandGate{{Command: "ex", Rules: tc.rules}}}
			if got := larkDecision(cfg, tc.call); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLarkCallCanBypassFailsClosedOnOpaqueOrAmbiguousBody(t *testing.T) {
	bodyConfirmRules := []proto.LarkRule{
		{Method: "POST", Path: "/notes", Body: map[string]any{"public": true}, Action: "confirm"},
		{Method: "*", Path: "/**", Action: "confirm"},
	}
	bodyAllowOnlyRules := []proto.LarkRule{
		{Method: "POST", Path: "/conversations", Body: map[string]any{"type": "p2p"}, Action: "allow"},
		{Method: "*", Path: "/**", Action: "confirm"},
	}
	unconditionalAllowFirst := []proto.LarkRule{
		{Method: "POST", Path: "/notes", Action: "allow"},
		{Method: "POST", Path: "/notes", Body: map[string]any{"public": true}, Action: "confirm"},
	}
	cases := []struct {
		name  string
		rules []proto.LarkRule
		call  larkCall
		want  bool
	}{
		{
			name:  "clean non-matching body bypasses via catch-all",
			rules: bodyConfirmRules,
			call:  larkCall{Gate: 0, Method: "POST", Path: "/notes", Body: `{"public":false}`, BodyLiteral: true},
			want:  true,
		},
		{
			name:  "matching body-scoped confirm still asks",
			rules: bodyConfirmRules,
			call:  larkCall{Gate: 0, Method: "POST", Path: "/notes", Body: `{"public":true}`, BodyLiteral: true},
			want:  false,
		},
		{
			name:  "opaque body fails closed on body-scoped confirm",
			rules: bodyConfirmRules,
			call:  larkCall{Gate: 0, Method: "POST", Path: "/notes", OpaqueBody: true},
			want:  false,
		},
		{
			name:  "duplicate-key body fails closed on body-scoped confirm",
			rules: bodyConfirmRules,
			call:  larkCall{Gate: 0, Method: "POST", Path: "/notes", Body: `{"public":false,"public":true}`, BodyLiteral: true},
			want:  false,
		},
		{
			name:  "case-variant key fails closed on body-scoped confirm",
			rules: bodyConfirmRules,
			call:  larkCall{Gate: 0, Method: "POST", Path: "/notes", Body: `{"PUBLIC":true}`, BodyLiteral: true},
			want:  false,
		},
		{
			name:  "auth-less file body fails closed on body-scoped confirm",
			rules: bodyConfirmRules,
			call:  larkCall{Gate: 0, Method: "POST", Path: "/notes", Body: `{"public":false}`, FileBody: true},
			want:  false,
		},
		{
			name:  "auth-less file body still bypasses when only body-scoped allow precedes catch-all",
			rules: bodyAllowOnlyRules,
			call:  larkCall{Gate: 0, Method: "POST", Path: "/conversations", Body: `{"type":"group"}`, FileBody: true},
			want:  true,
		},
		{
			name:  "unconditional allow before body-scoped confirm still bypasses opaque body",
			rules: unconditionalAllowFirst,
			call:  larkCall{Gate: 0, Method: "POST", Path: "/notes", OpaqueBody: true},
			want:  true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gates := []proto.CommandGate{{Command: "ex", Rules: tc.rules}}
			if got := larkCallCanBypass(gates, tc.call); got != tc.want {
				t.Fatalf("larkCallCanBypass = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestGateProxyBenignHeadersAndEmptyChunkedNotOpaque(t *testing.T) {
	n, hits := opaqueBodyTestNode(t,
		proto.LarkRule{Method: "POST", Path: "/messages", Body: map[string]any{"receive_id": "oc_secret"}, Action: "deny"},
		proto.LarkRule{Method: "POST", Path: "/messages", Action: "allow"},
		proto.LarkRule{Method: "POST", Path: "/p2p", Body: map[string]any{"type": "p2p"}, Action: "allow"},
		proto.LarkRule{Method: "POST", Path: "/confirmed", Action: "confirm"},
		proto.LarkRule{Method: "GET", Path: "/search", Body: map[string]any{"scope": "all"}, Action: "deny"},
		proto.LarkRule{Method: "GET", Path: "/search", Action: "allow"},
	)
	base, release, err := n.gates().open("ex", "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	// 1. application/json; charset=utf8 (non-hyphenated alias) must be parsed as normal UTF-8 JSON.
	for _, ct := range []string{"application/json; charset=utf8", "application/json; charset=UTF8", "application/merge-patch+json; charset=utf8"} {
		before := hits.Load()
		req, _ := http.NewRequest("POST", base+"/api/v1/p2p", strings.NewReader(`{"type":"p2p"}`))
		req.Header.Set("Content-Type", ct)
		if code, msg := doGateReq(t, req); code != http.StatusOK || hits.Load() != before+1 {
			t.Fatalf("%s on body-scoped allow: status=%d msg=%q, want 200", ct, code, msg)
		}

		before = hits.Load()
		req, _ = http.NewRequest("POST", base+"/api/v1/messages", strings.NewReader(`{"receive_id":"oc_safe"}`))
		req.Header.Set("Content-Type", ct)
		if code, msg := doGateReq(t, req); code != http.StatusOK || hits.Load() != before+1 {
			t.Fatalf("%s safe body on deny+allow route: status=%d msg=%q, want 200", ct, code, msg)
		}

		// Denied body value under charset=utf8 must still be denied.
		req, _ = http.NewRequest("POST", base+"/api/v1/messages", strings.NewReader(`{"receive_id":"oc_secret"}`))
		req.Header.Set("Content-Type", ct)
		if code, msg := doGateReq(t, req); code != http.StatusForbidden || !strings.Contains(msg, "不允许") {
			t.Fatalf("%s denied body: status=%d msg=%q, want 403 deny", ct, code, msg)
		}
	}

	// Approved body-bound grant must accept matching JSON sent with charset=utf8.
	n.gates().grant("ex", "", larkCall{Method: "POST", Path: "/confirmed", Body: `{"text":"hello"}`, BodyLiteral: true}, proto.LarkLetThrough{Kind: proto.LarkThroughCard})
	req, _ := http.NewRequest("POST", base+"/api/v1/confirmed", strings.NewReader(`{"text":"hello"}`))
	req.Header.Set("Content-Type", "application/json; charset=utf8")
	if code, msg := doGateReq(t, req); code != http.StatusOK {
		t.Fatalf("approved bound grant with charset=utf8: status=%d msg=%q, want 200", code, msg)
	}

	// 2. Content-Encoding: identity is uncompressed and must be parsed normally, while identity+gzip stays denied.
	for _, enc := range []string{"identity", "IDENTITY", "identity, identity"} {
		before := hits.Load()
		req, _ := http.NewRequest("POST", base+"/api/v1/p2p", strings.NewReader(`{"type":"p2p"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Content-Encoding", enc)
		if code, msg := doGateReq(t, req); code != http.StatusOK || hits.Load() != before+1 {
			t.Fatalf("Content-Encoding %q on body-scoped allow: status=%d msg=%q, want 200", enc, code, msg)
		}
	}
	for _, enc := range []string{"identity, gzip", "gzip, identity", ","} {
		req, _ := http.NewRequest("POST", base+"/api/v1/messages", strings.NewReader(`{"receive_id":"oc_safe"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Content-Encoding", enc)
		if code, msg := doGateReq(t, req); code != http.StatusForbidden || !strings.Contains(msg, "不允许") {
			t.Fatalf("Content-Encoding %q on deny+allow route: status=%d msg=%q, want 403 deny", enc, code, msg)
		}
	}

	// 3. Bodyless chunked / unknown-length requests (ContentLength == -1 with 0 bytes) must not be marked opaque,
	// while non-empty chunked requests without JSON Content-Type stay denied and allowed chunked uploads preserve byte 0.
	for _, methodPath := range []struct{ method, path string }{
		{"GET", "/api/v1/search"},
		{"POST", "/api/v1/messages"},
	} {
		before := hits.Load()
		req, _ := http.NewRequest(methodPath.method, base+methodPath.path, io.NopCloser(bytes.NewReader(nil)))
		req.ContentLength = -1
		if code, msg := doGateReq(t, req); code != http.StatusOK || hits.Load() != before+1 {
			t.Fatalf("empty chunked %s %s: status=%d msg=%q, want 200", methodPath.method, methodPath.path, code, msg)
		}
	}
	req, _ = http.NewRequest("POST", base+"/api/v1/messages", io.NopCloser(strings.NewReader(`{"receive_id":"oc_secret"}`)))
	req.ContentLength = -1
	if code, msg := doGateReq(t, req); code != http.StatusForbidden || !strings.Contains(msg, "不允许") {
		t.Fatalf("non-empty chunked omitted Content-Type: status=%d msg=%q, want 403 deny", code, msg)
	}

	var gotUpload []byte
	uploadAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			gotUpload, _ = io.ReadAll(r.Body)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer uploadAPI.Close()
	nUp, _, _ := ledgerNode(t, uploadAPI.URL, proto.LarkRule{Method: "POST", Path: "/uploads", Action: "allow"})
	upBase, releaseUp, err := nUp.gates().open("ex", "")
	if err != nil {
		t.Fatal(err)
	}
	defer releaseUp()
	wantUpload := []byte{0x00, 0x01, 0x02, 0x03}
	req, _ = http.NewRequest("POST", upBase+"/api/v1/uploads", io.NopCloser(bytes.NewReader(wantUpload)))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.ContentLength = -1
	if code, msg := doGateReq(t, req); code != http.StatusOK || !bytes.Equal(gotUpload, wantUpload) {
		t.Fatalf("chunked binary upload byte preservation: status=%d msg=%q got=%x want=%x", code, msg, gotUpload, wantUpload)
	}
}
