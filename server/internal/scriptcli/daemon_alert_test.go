package scriptcli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

func TestDaemonAlertSuccessAndStdin(t *testing.T) {
	t.Setenv("PERSONA_LANG", "en")
	var got assistantwire.DaemonAlertRequest
	calls := 0
	r := Runner{Dial: func(_ context.Context, raw any) ([]byte, error) {
		calls++
		req := raw.(nodeclient.Request)
		if req.Kind != assistantwire.MethodConversationDaemonAlert {
			t.Fatalf("kind = %q", req.Kind)
		}
		if err := json.Unmarshal(req.Input, &got); err != nil {
			t.Fatal(err)
		}
		return []byte(`{"status":"queued","conversation_id":"conv-direction-1","queued_count":2}`), nil
	}}
	var stdout, stderr bytes.Buffer
	code := r.DaemonAlert(context.Background(), []string{
		"conv-direction-1", "--key", "backup/42", "--title", "Backup stopped",
		"--severity", "critical", "--source", "example-backup", "--body", "-", "--state", "failed",
	}, strings.NewReader("log line\n{\"disk\":95}\n"), &stdout, &stderr)
	if code != ExitOK || calls != 1 || stderr.Len() != 0 {
		t.Fatalf("code=%d calls=%d stderr=%q", code, calls, stderr.String())
	}
	if got.ConversationID != "conv-direction-1" || got.Key != "backup/42" || got.Title != "Backup stopped" ||
		got.Severity != "critical" || got.Source != "example-backup" || got.State != "failed" ||
		got.Body != "log line\n{\"disk\":95}\n" {
		t.Fatalf("unexpected request: %+v", got)
	}
	var receipt map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &receipt); err != nil {
		t.Fatalf("stdout not JSON: %q", stdout.String())
	}
	if receipt["status"] != "queued" || receipt["queued_count"] != float64(2) {
		t.Fatalf("unexpected receipt: %+v", receipt)
	}
}

func TestDaemonAlertKeptStatusesExitZero(t *testing.T) {
	t.Setenv("PERSONA_LANG", "en")
	for _, status := range []string{"delivered", "queued", "replaced", "deduplicated"} {
		t.Run(status, func(t *testing.T) {
			r := Runner{Dial: func(context.Context, any) ([]byte, error) {
				return []byte(`{"status":"` + status + `","conversation_id":"conv-direction-1","deduplicated":` + boolJSON(status == "deduplicated") + `}`), nil
			}}
			var out, errBuf bytes.Buffer
			code := r.DaemonAlert(context.Background(), []string{"conv-direction-1", "--key", "k", "--title", "t"}, nil, &out, &errBuf)
			if code != ExitOK || out.Len() == 0 || errBuf.Len() != 0 {
				t.Fatalf("code=%d out=%q err=%q", code, out.String(), errBuf.String())
			}
		})
	}
}

func boolJSON(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func TestDaemonAlertUsageErrorsNeverDial(t *testing.T) {
	t.Setenv("PERSONA_LANG", "en")
	dialed := false
	r := Runner{Dial: func(context.Context, any) ([]byte, error) { dialed = true; return nil, nil }}
	cases := []struct {
		name  string
		args  []string
		stdin string
	}{
		{"missing id", []string{"--key", "k", "--title", "t"}, ""},
		{"two ids", []string{"a", "b", "--key", "k", "--title", "t"}, ""},
		{"missing key", []string{"conv-1", "--title", "t"}, ""},
		{"blank key", []string{"conv-1", "--key", " ", "--title", "t"}, ""},
		{"missing title", []string{"conv-1", "--key", "k"}, ""},
		{"bad severity", []string{"conv-1", "--key", "k", "--title", "t", "--severity", "info"}, ""},
		{"direct body too long", []string{"conv-1", "--key", "k", "--title", "t", "--body", strings.Repeat("b", 4001)}, ""},
		{"stdin body too long", []string{"conv-1", "--key", "k", "--title", "t", "--body", "-"}, strings.Repeat("b", 4001)},
		{"stdin too many bytes", []string{"conv-1", "--key", "k", "--title", "t", "--body", "-"}, strings.Repeat("b", (64<<10)+10)},
		{"invalid utf8", []string{"conv-1", "--key", "k", "--title", "t", "--body", "-"}, string([]byte{0xff, 0xfe})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			code := r.DaemonAlert(context.Background(), tc.args, strings.NewReader(tc.stdin), &out, &errBuf)
			if code != ExitUsage || out.Len() != 0 || errBuf.Len() == 0 {
				t.Fatalf("code=%d out=%q err=%q", code, out.String(), errBuf.String())
			}
		})
	}
	if dialed {
		t.Fatal("usage errors must not dial the node")
	}
}

func TestDaemonAlertExitCodesAndOldNode(t *testing.T) {
	t.Setenv("PERSONA_LANG", "en")
	var helpOut, helpErr bytes.Buffer
	if code := (Runner{}).DaemonAlert(context.Background(), []string{"--help"}, nil, &helpOut, &helpErr); code != ExitOK ||
		!strings.Contains(helpOut.String(), "usage: personad daemon-alert") {
		t.Fatalf("help code=%d out=%q err=%q", code, helpOut.String(), helpErr.String())
	}

	cases := []struct {
		name     string
		reply    string
		dialErr  error
		wantCode int
		wantText string
	}{
		{name: "invalid", reply: `{"status":"invalid","code":"invalid_params","error":"bad key"}`, wantCode: ExitUsage},
		{name: "rejected", reply: `{"status":"failed","code":"not_whitelisted","error":"not allowed"}`, wantCode: ExitDenied},
		{name: "rate limited", reply: `{"status":"rate_limited","code":"rate_limited","error":"slow down","retry_after":42}`, wantCode: ExitDenied, wantText: "retry_after=42s"},
		{name: "unavailable", reply: `{"status":"unavailable","error":"unsupported"}`, wantCode: ExitUnreachable},
		{name: "old node unknown kind", reply: `{"error":"unknown kind"}`, wantCode: ExitUnreachable},
		{name: "no node", dialErr: nodeclient.ErrNoNode, wantCode: ExitUnreachable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := Runner{Dial: func(context.Context, any) ([]byte, error) {
				if tc.dialErr != nil {
					return nil, tc.dialErr
				}
				return []byte(tc.reply), nil
			}}
			var out, errBuf bytes.Buffer
			code := r.DaemonAlert(context.Background(), []string{"conv-1", "--key", "k", "--title", "t"}, nil, &out, &errBuf)
			if code != tc.wantCode || out.Len() != 0 || errBuf.Len() == 0 {
				t.Fatalf("code=%d out=%q err=%q want=%d", code, out.String(), errBuf.String(), tc.wantCode)
			}
			if tc.wantText != "" && !strings.Contains(errBuf.String(), tc.wantText) {
				t.Fatalf("stderr %q does not contain %q", errBuf.String(), tc.wantText)
			}
		})
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := Runner{Dial: func(ctx context.Context, _ any) ([]byte, error) { return nil, ctx.Err() }}
	var out, errBuf bytes.Buffer
	if code := r.DaemonAlert(ctx, []string{"conv-1", "--key", "k", "--title", "t"}, nil, &out, &errBuf); code != ExitInterrupted {
		t.Fatalf("interrupted code = %d, want 130", code)
	}
}
