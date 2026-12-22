package transport

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

// Synthetic transport failures only: no socket, DNS, TLS, proxy or token I/O.
func TestReuseTransportErrorClassification(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"dns", &net.DNSError{Err: fakeToken + privateBody, Name: fakeSession}, "dns_error"},
		{"dns-timeout", &net.DNSError{Err: fakeToken, Name: fakeSession, IsTimeout: true}, "timeout"},
		{"tls-certificate", &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}, "tls_error"},
		{"tls-record", tls.RecordHeaderError{Msg: fakeToken + privateBody}, "tls_error"},
		{"tls-eof", fmt.Errorf("%s: %w", fakeToken, io.EOF), "tls_eof"},
		{"tls-unexpected-eof", fmt.Errorf("%s: %w", fakeSession, io.ErrUnexpectedEOF), "tls_eof"},
		{"transport", errors.New(fakeToken + " " + privateBody), "transport_error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// The failure occurs on the tool call after handshake; exactly one
			// exchange is attempted and no secret-bearing raw error is exposed.
			checkCallError(t, nil, tc.err, tc.want)
			got := safeIOError(t.Context(), tc.err)
			if Code(got) != tc.want || strings.Contains(fmt.Sprintf("%v %+v %#v", got, got, got), fakeToken) ||
				strings.Contains(fmt.Sprintf("%v %+v %#v", got, got, got), fakeSession) ||
				strings.Contains(fmt.Sprintf("%v %+v %#v", got, got, got), privateBody) {
				t.Fatalf("unsafe classification: %q", got)
			}
		})
	}
	// Revocation and expiry are already stable local codes. Each produces one
	// exchange only; no challenge or replay loop follows.
	checkCallError(t, response(401, fakeToken+privateBody), nil, "http_401")
	checkCallError(t, response(403, fakeToken+privateBody), nil, "http_403")
	checkCallError(t, success(2, `{"isError":true,"content":[{"type":"text","text":"TOKEN_EXPIRED `+fakeToken+`"}]}`), nil, "tool_token_expired")
	// A revoked session on a tool call is not retried automatically; it is
	// dropped so an explicit later caller starts a fresh handshake.
	n := 0
	c := newFake(t, func(*http.Request) (*http.Response, error) {
		n++
		switch n {
		case 1:
			return initialized(1, fakeSession), nil
		case 2:
			return response(202, ""), nil
		case 3:
			return response(401, fakeToken), nil
		default:
			t.Fatal("unexpected replay")
			return nil, nil
		}
	})
	_, err := c.List(t.Context(), 1, nil)
	if Code(err) != "http_401" || n != 3 {
		t.Fatalf("revocation retried or misclassified: %s calls=%d", Code(err), n)
	}
}

// The plugin must rely on the host's authenticated loopback proxy shape. This
// subprocess test performs no dialing; HostProxyReady only inspects the request
// and environment via the same requiredProxy function used by the transport.
func TestReuseProxyShape(t *testing.T) {
	if os.Getenv("GATEWAY_REUSE_PROXY_HELPER") == "1" {
		c, err := New("synthetic-placeholder")
		if err != nil || c == nil {
			t.Fatal("synthetic client construction failed")
		}
		fmt.Printf("READY=%t\n", HostProxyReady())
		return
	}
	if runtime.GOOS != "darwin" {
		t.Skip("darwin host proxy shape")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	hex48 := strings.Repeat("a", 48)
	valid := "http://ext:" + hex48 + "@127.0.0.1:43123"
	cases := []struct {
		name, proxy, noProxy string
		want                 bool
	}{
		{"valid-host-shape", valid, "", true},
		{"missing", "", "", false},
		{"no-proxy-all", valid, "*", false},
		{"no-proxy-host", valid, gatewayHostForTest, false},
		{"other-host", "http://proxy.invalid:9000", "", false},
		{"unauthenticated", "http://127.0.0.1:43123", "", false},
		{"wrong-loopback", "http://ext:" + hex48 + "@127.0.0.2:43123", "", false},
		{"bad-port", "http://ext:" + hex48 + "@127.0.0.1:99999", "", false},
		{"https-proxy", "https://ext:" + hex48 + "@127.0.0.1:43123", "", false},
		{"short-secret", "http://ext:abc@127.0.0.1:43123", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(exe, "-test.run=^TestReuseProxyShape$")
			env := []string{}
			for _, kv := range os.Environ() {
				k, _, _ := strings.Cut(kv, "=")
				switch strings.ToUpper(k) {
				case "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "HOME", "TMPDIR":
					continue
				}
				env = append(env, kv)
			}
			env = append(env, "GATEWAY_REUSE_PROXY_HELPER=1", "HOME="+t.TempDir(), "TMPDIR="+t.TempDir())
			if tc.proxy != "" {
				env = append(env, "HTTPS_PROXY="+tc.proxy)
			}
			if tc.noProxy != "" {
				env = append(env, "NO_PROXY="+tc.noProxy)
			}
			cmd.Env = env
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("helper failed: %v %s", err, out)
			}
			got := strings.Contains(string(out), "READY=true")
			if got != tc.want {
				t.Fatalf("HostProxyReady=%t want %t: %s", got, tc.want, out)
			}
		})
	}
}

const gatewayHostForTest = "memory-mcp.rayneo.cn"
