package httpauth

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/clitext"
)

func servePeerCLITest(t *testing.T, handler http.HandlerFunc) func(ctx context.Context, method, path string, body, out any) error {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return func(ctx context.Context, method, path string, body, out any) error {
		return LoopbackAdminCall(ctx, "127.0.0.1:"+port, "t", 10*time.Second, method, path, body, out)
	}
}

func TestPeerListPrintsOtherHubsTextInert(t *testing.T) {
	const hostile = `Office\u001b]0;pwned\u0007\r\nfake line`
	var mu sync.Mutex
	var accept string
	call := servePeerCLITest(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		accept = r.Header.Get("Accept-Language")
		mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/admin/cli/peers":
			_, _ = io.WriteString(w, `{"peers":[{"hub_id":"h1\u009b2J","name":"`+hostile+`","state":"offline","error":"dial\u001b[31m\nfailed","machines":1,"role":"member"}],`+
				`"discovered":[{"hub_id":"h2","name":"`+hostile+`","addresses":["https://192.0.2.6:18662\u0007"],"fp":""}]}`)
		case "/api/v1/admin/cli/mesh":
			_, _ = io.WriteString(w, `{"role":"member","term":3,"center":{"hub_id":"h1","name":"`+hostile+`","online":true}}`)
		default:
			http.NotFound(w, r)
		}
	})
	const name = "Office<ESC>]0;pwned<U+0007><U+000D><U+000A>fake line"
	for _, tt := range []struct {
		lang string
		want []string
	}{
		{"zh-Hans", []string{"中心是「" + name + "」（h1，", "h1<U+009B>2J  " + name + "  成员  连不上：dial<ESC>[31m<U+000A>failed  1 台电脑\n", "局域网里发现：h2  " + name + "  https://192.0.2.6:18662<U+0007>\n"}},
		{"en", []string{"The primary hub is “" + name + "” (h1, online, term 3).", "h1<U+009B>2J  " + name + "  member  unreachable: dial<ESC>[31m<U+000A>failed  1 computer\n", "Found on the local network: h2  " + name + "  https://192.0.2.6:18662<U+0007>\n"}},
	} {
		t.Run(tt.lang, func(t *testing.T) {
			t.Setenv("PERSONA_LANG", tt.lang)
			var out strings.Builder
			if err := RunPeerCommand(context.Background(), []string{"list"}, strings.NewReader(""), &out, call); err != nil {
				t.Fatal(err)
			}
			got := out.String()
			if strings.ContainsFunc(got, func(r rune) bool { return r != '\n' && unicode.Is(unicode.Cc, r) }) {
				t.Errorf("raw control characters in %q", got)
			}
			if n := strings.Count(got, "\n"); n != 3 || strings.Contains(got, "\nfake line") {
				t.Errorf("%d lines, want 3 and no injected line: %q", n, got)
			}
			for _, want := range tt.want {
				if !strings.Contains(got, want) {
					t.Errorf("missing %q in %q", want, got)
				}
			}
			mu.Lock()
			gotAccept := accept
			mu.Unlock()
			if gotAccept != tt.lang {
				t.Errorf("asked the hub for %q, want %q", gotAccept, tt.lang)
			}
		})
	}
}

func TestPeerCenterAsksForConfirmByCode(t *testing.T) {
	call := servePeerCLITest(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		body := `{"error":"Can’t reach that hub","code":"unreachable"}`
		if strings.HasSuffix(r.URL.Path, "/h-confirm/center") {
			body = `{"error":"The current primary hub can’t be reached","code":"confirm_required"}`
		}
		_, _ = io.WriteString(w, body)
	})
	t.Setenv("PERSONA_LANG", "en")
	err := RunPeerCommand(context.Background(), []string{"center", "h-confirm"}, strings.NewReader(""), io.Discard, call)
	var refused *loopbackCallErr
	if err == nil || err.Error() != "The hub answered 409: The current primary hub can’t be reached (add --confirm to go ahead)" || !errors.As(err, &refused) || refused.Status() != http.StatusConflict {
		t.Fatalf("confirm_required: %v (%#v)", err, refused)
	}
	if err = RunPeerCommand(context.Background(), []string{"center", "h-other"}, strings.NewReader(""), io.Discard, call); err == nil || strings.Contains(err.Error(), "--confirm") {
		t.Fatalf("unreachable: %v", err)
	}
}

func TestCheckPeerArgs(t *testing.T) {
	for _, tc := range []struct {
		args []string
		ok   bool
	}{
		{nil, false}, {[]string{"bogus"}, false}, {[]string{"list"}, true}, {[]string{"list", "x"}, false}, {[]string{"list", "--all"}, false},
		{[]string{"add"}, false}, {[]string{"add", "persona://peer?code=x"}, true}, {[]string{"add", "-"}, true}, {[]string{"add", "a", "b"}, false}, {[]string{"add", "--code"}, false},
		{[]string{"remove"}, false}, {[]string{"remove", "hub-abc123"}, true}, {[]string{"remove", "hub-abc123", "hub-def456"}, false}, {[]string{"remove", "--force"}, false},
		{[]string{"center"}, true}, {[]string{"center", "--confirm"}, true}, {[]string{"center", "hub-abc123"}, true}, {[]string{"center", "--confirm", "hub-abc123"}, true},
		{[]string{"center", "hub-abc123", "--confirm"}, true}, {[]string{"center", "a", "b"}, false}, {[]string{"center", "--bogus"}, false}, {[]string{"center", "-confirm"}, false}, {[]string{"center", "hub-abc123", "--yes"}, false},
	} {
		err := CheckPeerArgs(tc.args)
		var ue clitext.UsageError
		switch {
		case tc.ok && err != nil:
			t.Errorf("peer %q: %v, want it accepted", tc.args, err)
		case !tc.ok && !errors.As(err, &ue):
			t.Errorf("peer %q: %v, want a usage mistake", tc.args, err)
		}
	}
}

func TestPeerHelpFlagsAndStdinCancel(t *testing.T) {
	noop := func(context.Context, string, string, any, any) error {
		t.Fatal("help must not call the hub")
		return nil
	}
	for _, args := range [][]string{{"-h"}, {"--help"}, {"help"}, {"list", "-h"}, {"add", "--help"}, {"center", "hub-abc123", "-h"}} {
		if !PeerHelpAsked(args) {
			t.Errorf("PeerHelpAsked(%q) = false, want true", args)
		}
	}
	stdin, w := io.Pipe()
	t.Cleanup(func() { _ = w.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	if err := RunPeerCommand(ctx, []string{"add", "-"}, stdin, io.Discard, noop); !errors.Is(err, context.Canceled) {
		t.Errorf("peer add -: %v, want context.Canceled", err)
	}
}

func TestPeerLoopbackTimeoutAndCancel(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			context.AfterFunc(t.Context(), func() { _ = conn.Close() })
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	call := func(limit time.Duration) func(context.Context, string, string, any, any) error {
		return func(ctx context.Context, method, path string, body, out any) error {
			return LoopbackAdminCall(ctx, "127.0.0.1:"+port, "t", limit, method, path, body, out)
		}
	}
	for name, run := range map[string]func(context.Context, time.Duration) error{
		"pair --peer": func(ctx context.Context, lim time.Duration) error {
			return RunPairPeer(ctx, io.Discard, io.Discard, call(lim))
		},
		"peer list": func(ctx context.Context, lim time.Duration) error {
			return RunPeerCommand(ctx, []string{"list"}, strings.NewReader(""), io.Discard, call(lim))
		},
		"peer center": func(ctx context.Context, lim time.Duration) error {
			return RunPeerCommand(ctx, []string{"center", "--confirm"}, strings.NewReader(""), io.Discard, call(lim))
		},
		"peer add -": func(ctx context.Context, lim time.Duration) error {
			return RunPeerCommand(ctx, []string{"add", "-"}, strings.NewReader("persona://peer?code=x\n"), io.Discard, call(lim))
		},
	} {
		t.Run(name+" stopped", func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(150*time.Millisecond, cancel)
			if err := run(ctx, time.Minute); !errors.Is(err, context.Canceled) {
				t.Errorf("%s: %v, want context.Canceled", name, err)
			}
		})
		t.Run(name+" out of time", func(t *testing.T) {
			if err := run(context.Background(), 250*time.Millisecond); err == nil || !strings.Contains(err.Error(), "did not answer within") || !strings.Contains(err.Error(), port) {
				t.Errorf("%s: %v, want hub on port %s not answering", name, err, port)
			}
		})
	}
}
