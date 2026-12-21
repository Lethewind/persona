package usagequota_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/quota"
)

// TestLauncherQuotaNoGatewayIsUnsupportedMetadata pins the degradation contract: a probe with no gateway env answers
// the empty metadata shape (base_url "", has_key false) with no hard error, for both the metadata probe (req == nil)
// and a quota request — the manager maps the empty base to HTTP 200 {unsupported:true} instead of a 502.
func TestLauncherQuotaNoGatewayIsUnsupportedMetadata(t *testing.T) {
	for _, req := range []*quota.Request{nil, {Method: "GET", URL: "/usage"}} {
		out, err := usagequota.QuotaAnswer(context.Background(), map[string]string{}, "", req,
			func(context.Context, *http.Client, string, string, quota.Request) (quota.Response, error) {
				t.Fatal("quota.Do must not be called without a gateway")
				return quota.Response{}, nil
			}, nil)
		if err != nil {
			t.Fatalf("req=%v: unexpected error %v", req, err)
		}
		if out.Metadata == nil || out.Metadata.BaseURL != "" || out.Metadata.HasKey != false {
			t.Fatalf("req=%v: unsupported metadata = %#v, want base_url=\"\" has_key=false", req, out.Metadata)
		}
		if out.Response != nil {
			t.Fatalf("req=%v: metadata path must not carry a response", req)
		}
	}
}

// TestLauncherQuotaMetadataWithGatewayUnchanged keeps the req==nil metadata path exactly as before: the gateway root
// (without a trailing /v1) and whether a key is set.
func TestLauncherQuotaMetadataWithGatewayUnchanged(t *testing.T) {
	env := map[string]string{
		"ANTHROPIC_BASE_URL":   "https://gw.example.com/v1/",
		"ANTHROPIC_AUTH_TOKEN": "sk-secret",
	}
	out, err := usagequota.QuotaAnswer(context.Background(), env, "", nil,
		func(context.Context, *http.Client, string, string, quota.Request) (quota.Response, error) {
			t.Fatal("quota.Do must not be called for the metadata probe")
			return quota.Response{}, nil
		}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.Metadata == nil || out.Metadata.BaseURL != "https://gw.example.com" {
		t.Fatalf("base_url = %v, want https://gw.example.com", out.Metadata)
	}
	if out.Metadata.HasKey != true {
		t.Fatalf("has_key = %v, want true", out.Metadata.HasKey)
	}

	// A gateway without any known key still reports has_key false (the plugin decides what to do).
	noKeyEnv := map[string]string{"OPENAI_BASE_URL": "http://127.0.0.1:8321"}
	out, err = usagequota.QuotaAnswer(context.Background(), noKeyEnv, "", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.Metadata == nil || out.Metadata.BaseURL != "http://127.0.0.1:8321" || out.Metadata.HasKey != false {
		t.Fatalf("no-key metadata = %#v", out.Metadata)
	}
}

// TestLauncherQuotaRequestSendsToGatewayWithKey verifies the req != nil path still calls quota.Do with the inferred
// base/key and returns its response; the doer is injected so no HTTP is made.
func TestLauncherQuotaRequestSendsToGatewayWithKey(t *testing.T) {
	var gotBase, gotKey string
	var gotReq quota.Request
	called := 0
	do := func(_ context.Context, _ *http.Client, base, key string, req quota.Request) (quota.Response, error) {
		called++
		gotBase, gotKey, gotReq = base, key, req
		return quota.Response{Status: 200, Body: `{"ok":true}`}, nil
	}
	env := map[string]string{
		"OPENAI_BASE_URL": "https://gw.example.com",
		"OPENAI_API_KEY":  "sk-openai",
	}
	req := &quota.Request{Method: "GET", URL: "/me"}
	out, err := usagequota.QuotaAnswer(context.Background(), env, "", req, do, nil)
	if err != nil {
		t.Fatal(err)
	}
	if called != 1 {
		t.Fatalf("doer called %d times, want 1", called)
	}
	if gotBase != "https://gw.example.com" || gotKey != "sk-openai" || gotReq.URL != "/me" {
		t.Fatalf("doer args base=%q key=%q req=%+v", gotBase, gotKey, gotReq)
	}
	if out.Response == nil || out.Response.Status != 200 || out.Response.Body != `{"ok":true}` {
		t.Fatalf("result = %#v", out.Response)
	}
}

// TestLauncherQuotaRequestWithoutKeyStillErrors preserves the explicit no-key failure for a known gateway.
func TestLauncherQuotaRequestWithoutKeyStillErrors(t *testing.T) {
	env := map[string]string{"ANTHROPIC_BASE_URL": "https://gw.example.com"}
	_, err := usagequota.QuotaAnswer(context.Background(), env, "", &quota.Request{URL: "/me"},
		func(context.Context, *http.Client, string, string, quota.Request) (quota.Response, error) {
			t.Fatal("quota.Do must not be called without a key")
			return quota.Response{}, nil
		}, nil)
	if err == nil || err.Error() != "这个启动器没有 Key" {
		t.Fatalf("err = %v, want the no-key error", err)
	}
}

// TestLauncherQuotaProbeAnswerMapsUnseenWrapper verifies the probe's ErrProbeUnseen (a wrapper/script the stubs could
// not see into) degrades to the same unsupported metadata, while unrelated probe failures stay hard errors.
func TestLauncherQuotaProbeAnswerMapsUnseenWrapper(t *testing.T) {
	meta, handled, err := usagequota.ProbeAnswer(usagequota.ErrProbeUnseen)
	if err != nil || !handled {
		t.Fatalf("ErrProbeUnseen must be handled: meta=%#v handled=%v err=%v", meta, handled, err)
	}
	if meta.BaseURL != "" || meta.HasKey != false {
		t.Fatalf("unseen probe answer = %#v", meta)
	}

	// A wrapped ErrProbeUnseen (errors.Is through fmt.Errorf %w) is recognized too.
	meta, handled, err = usagequota.ProbeAnswer(fmt.Errorf("probe failed: %w", usagequota.ErrProbeUnseen))
	if err != nil || !handled {
		t.Fatalf("wrapped ErrProbeUnseen: meta=%#v handled=%v err=%v", meta, handled, err)
	}

	plain := errors.New("shell exploded")
	if meta, handled, err := usagequota.ProbeAnswer(plain); !errors.Is(err, plain) || handled || meta != (usagequota.QuotaMetadata{}) {
		t.Fatalf("unrelated probe error must propagate: meta=%#v handled=%v err=%v", meta, handled, err)
	}
}
