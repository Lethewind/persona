package bot

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/larkauth"
	"pgregory.net/rapid"
)

func TestClassifySendErrorHTTP200BusinessCodes(t *testing.T) {
	definiteCodes := []int{230099, 230028, 230429, 230001, 230025, 99991663, 99991672}
	for _, code := range definiteCodes {
		state, _ := classifySendError(&platformError{status: http.StatusOK, code: code, msg: "rejected"})
		if state != segFailed {
			t.Fatalf("HTTP 200 code %d classified as %q, want %q", code, state, segFailed)
		}
	}

	ambiguousCases := []struct {
		name string
		err  *platformError
	}{
		{name: "http200_99991500", err: &platformError{status: http.StatusOK, code: codePlatformInternalError, msg: "internal error"}},
		{name: "http200_230049", err: &platformError{status: http.StatusOK, code: codeMessageBeingSent, msg: "being sent"}},
		{name: "http500_230001", err: &platformError{status: http.StatusInternalServerError, code: 230001, msg: "server error"}},
		{name: "transport_with_http200", err: &platformError{status: http.StatusOK, code: 230099, transport: true, msg: "eof"}},
		{name: "transport_with_http400", err: &platformError{status: http.StatusBadRequest, code: 230001, transport: true, msg: "invalid json"}},
		{name: "http200_zero_code", err: &platformError{status: http.StatusOK, code: 0, msg: "unexpected"}},
	}
	for _, tc := range ambiguousCases {
		t.Run(tc.name, func(t *testing.T) {
			state, _ := classifySendError(tc.err)
			if state != segUnknown {
				t.Fatalf("%s classified as %q, want %q", tc.name, state, segUnknown)
			}
		})
	}
}

func TestAskCardHTTP200RefusalReturnsNoButtonsAndAllowsRetry(t *testing.T) {
	var sendCount atomic.Int32
	var reject atomic.Bool
	reject.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal" {
			_, _ = io.WriteString(w, `{"code":0,"tenant_access_token":"tenant-token","expire":7200}`)
			return
		}
		if r.URL.Path == "/open-apis/im/v1/messages" {
			sendCount.Add(1)
			if reject.Load() {
				w.WriteHeader(http.StatusOK)
				// i18n-ignore: simulated Feishu Chinese API error payload
				_, _ = io.WriteString(w, `{"code":230099,"msg":"卡片渲染失败，按钮结构不支持"}`)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"code":0,"data":{"message_id":"om_card_retry_ok"}}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	recs := newFakeRecords()
	client := larkauth.NewClient(srv.Client(), time.Now, larkauth.App{
		AppID: testAppID, AppSecret: "secret", Open: srv.URL,
	}, nil)
	id := &fakeIdentity{owner: testOwnerOpenID, ownerChat: "oc_dm"}
	s := newService(config{
		appID: testAppID, domain: srv.URL, contribution: "feishu",
		platform: client, host: &fakeHost{}, identity: id.read,
		httpClient: srv.Client(), records: recs, now: time.Now,
		wait: func(context.Context, time.Duration) error { return nil },
		logf: func(string, ...any) {},
	})

	p := sendParams("ref-ask-200-230099", "Approve action?", "")
	p.Kind = "ask"
	p.Ask = &wire.ChannelAsk{
		Token:   "tok-1",
		Actions: []wire.MessagingAction{{ID: "allow", Title: "Allow"}, {ID: "deny", Title: "Deny"}},
	}

	_, err := s.send(context.Background(), p)
	var ee *ext.Error
	if !errors.As(err, &ee) || ee.Code != wire.ChannelErrorCodeNoButtons {
		t.Fatalf("HTTP 200 code 230099 ask error = %v, want ext.NoButtons", err)
	}

	var doc receiptDoc
	if err := jsonUnmarshal(recs.get(receiptCollection, receiptKeyOf(p.Ref)), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.State != segFailed || len(doc.Segments) != 1 || doc.Segments[0].State != segFailed {
		t.Fatalf("receipt locked instead of segFailed: %+v", doc)
	}
	if !utf8.ValidString(doc.Err) {
		t.Fatalf("persisted receipt err is not valid UTF-8: %q", doc.Err)
	}

	// Because receipt recorded segFailed rather than segUnknown, retrying the same ref succeeds.
	reject.Store(false)
	res, err := s.send(context.Background(), p)
	if err != nil {
		t.Fatalf("retry after HTTP 200 code 230099 failed: %v", err)
	}
	if res.MessageID != "om_card_retry_ok" {
		t.Fatalf("message_id = %q, want om_card_retry_ok", res.MessageID)
	}
	if sendCount.Load() != 2 {
		t.Fatalf("send calls = %d, want 2", sendCount.Load())
	}
}

func TestClipUTF8ChineseErrorMessages(t *testing.T) {
	// i18n-ignore: simulated Feishu Chinese error message
	msg := strings.Repeat("卡片创建失败：内容触发安全审核策略，", 20)
	for _, limit := range []int{-5, 0, 1, 2, 3, 4, 5, 10, 100, 200, 300, len(msg), len(msg) + 50} {
		out := clip(msg, limit)
		if !utf8.ValidString(out) {
			t.Fatalf("clip(msg, %d) produced invalid UTF-8: %x", limit, []byte(out))
		}
		if limit <= 0 {
			if out != "" {
				t.Fatalf("clip(msg, %d) = %q, want empty", limit, out)
			}
			continue
		}
		if len(out) > limit {
			t.Fatalf("len(clip(msg, %d)) = %d, exceeds limit", limit, len(out))
		}
		if len(msg) <= limit && out != msg {
			t.Fatalf("clip(msg, %d) altered string shorter than limit", limit)
		}
	}
}

func TestUploadErrorMessageIsClippedAsValidUTF8(t *testing.T) {
	// i18n-ignore: simulated Feishu long Chinese upload error payload
	longChinese := strings.Repeat("上传文件失败，原因说明：", 40)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal" {
			_, _ = io.WriteString(w, `{"code":0,"tenant_access_token":"tenant-token","expire":7200}`)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"code":230001,"msg":%q}`, longChinese)
	}))
	t.Cleanup(srv.Close)

	client := larkauth.NewClient(srv.Client(), time.Now, larkauth.App{
		AppID: testAppID, AppSecret: "secret", Open: srv.URL,
	}, nil)
	api := &feishuAPI{domain: srv.URL, http: srv.Client(), platform: client, now: time.Now}
	_, err := api.uploadFile(context.Background(), "doc.pdf", "application/pdf", b64([]byte("PDF")))
	if err == nil {
		t.Fatal("expected upload error")
	}
	var pe *platformError
	if !errors.As(err, &pe) {
		t.Fatalf("expected *platformError, got %T: %v", err, err)
	}
	if len(pe.msg) > 200 || !utf8.ValidString(pe.msg) {
		t.Fatalf("upload error msg invalid or unclipped: len=%d valid=%v", len(pe.msg), utf8.ValidString(pe.msg))
	}
}

func TestImageExtensionWebPAndGIF(t *testing.T) {
	cases := []struct {
		name string
		mime string
		want string
	}{
		{name: "photo", mime: "image/webp", want: ".webp"},
		{name: "photo", mime: "IMAGE/WEBP; charset=binary", want: ".webp"},
		{name: "anim", mime: "image/gif", want: ".gif"},
		{name: "photo.webp", mime: "application/octet-stream", want: ".webp"},
		{name: "anim.gif", mime: "", want: ".gif"},
		{name: "shot", mime: "image/png", want: ".png"},
		{name: "pic", mime: "image/jpeg", want: ".jpg"},
		{name: "pic.jpeg", mime: "", want: ".jpeg"},
		{name: "unknown", mime: "image/bmp", want: ".jpg"},
	}
	for _, tc := range cases {
		if got := imageExtension(tc.name, tc.mime); got != tc.want {
			t.Fatalf("imageExtension(%q, %q) = %q, want %q", tc.name, tc.mime, got, tc.want)
		}
	}
}

func TestDecodeBlobBoundedExactBoundariesAndFastReject(t *testing.T) {
	// Test exact boundaries across all three base64 padding remainders (0, 1, 2 bytes).
	for _, maxBytes := range []int{0, 1, 2, 3, 4, 5, 6, 10, 64, 65, 66} {
		exact := bytes.Repeat([]byte{'x'}, maxBytes)
		encoded := base64.StdEncoding.EncodeToString(exact)

		got, err := decodeBlobBounded(encoded, maxBytes)
		if err != nil {
			t.Fatalf("exact maxBytes=%d failed: %v", maxBytes, err)
		}
		if !bytes.Equal(got, exact) {
			t.Fatalf("exact maxBytes=%d mismatch: got len %d", maxBytes, len(got))
		}

		// With embedded CRLF line breaks, exact-limit payloads must still decode cleanly.
		if len(encoded) > 4 {
			wrapped := encoded[:4] + "\r\n" + encoded[4:] + "\n"
			gotWrapped, err := decodeBlobBounded(wrapped, maxBytes)
			if err != nil {
				t.Fatalf("wrapped exact maxBytes=%d failed: %v", maxBytes, err)
			}
			if !bytes.Equal(gotWrapped, exact) {
				t.Fatalf("wrapped exact maxBytes=%d mismatch", maxBytes)
			}
		}

		// maxBytes+1 must be rejected before decoding with errBlobTooLarge.
		over := bytes.Repeat([]byte{'y'}, maxBytes+1)
		overEncoded := base64.StdEncoding.EncodeToString(over)
		if _, err := decodeBlobBounded(overEncoded, maxBytes); !errors.Is(err, errBlobTooLarge) {
			t.Fatalf("maxBytes+1=%d err = %v, want errBlobTooLarge", maxBytes+1, err)
		}
	}

	// Huge oversized input must fail fast in pre-check with zero heap allocations.
	huge := strings.Repeat("AAAA", 1<<20) // ~4 MiB encoded (~3 MiB decoded)
	allocs := testing.AllocsPerRun(5, func() {
		_, err := decodeBlobBounded(huge, 1024)
		if !errors.Is(err, errBlobTooLarge) {
			t.Fatalf("huge blob err = %v, want errBlobTooLarge", err)
		}
	})
	if allocs != 0 {
		t.Fatalf("oversized pre-check allocated %v times, want 0", allocs)
	}

	// Corrupt base64 within the size bound still returns a base64 decode error, not errBlobTooLarge.
	if _, err := decodeBlobBounded("not!valid", 64); err == nil || errors.Is(err, errBlobTooLarge) {
		t.Fatalf("corrupt base64 err = %v, want decode error", err)
	}
}

func TestFileUploadDeterministicOrderAndSanitizedNames(t *testing.T) {
	cases := []struct {
		raw      string
		wantName string
	}{
		{raw: "", wantName: "file"},
		{raw: ".", wantName: "file"},
		{raw: "..", wantName: "file"},
		{raw: "/", wantName: "file"},
		{raw: "\\", wantName: "file"},
		{raw: "a/b/..", wantName: "file"},
		{raw: "a/b/.", wantName: "file"},
		{raw: "a/b/report.pdf", wantName: "report.pdf"},
		{raw: `C:\tmp\docs\report.pdf`, wantName: "report.pdf"},
		{raw: "a/b/bad\x00\r\nname.txt", wantName: "badname.txt"},
	}

	for _, tc := range cases {
		for iter := 0; iter < 20; iter++ {
			body, contentType, err := fileUpload(tc.raw, []byte("payload"))
			if err != nil {
				t.Fatalf("fileUpload(%q) error: %v", tc.raw, err)
			}
			_, params, err := mime.ParseMediaType(contentType)
			if err != nil {
				t.Fatalf("parse content type %q: %v", contentType, err)
			}
			mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
			var order []string
			var fieldFileName, partFileName string
			for {
				part, err := mr.NextPart()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("next part: %v", err)
				}
				order = append(order, part.FormName())
				val, _ := io.ReadAll(part)
				switch part.FormName() {
				case "file_name":
					fieldFileName = string(val)
				case "file":
					partFileName = part.FileName()
				}
			}
			wantOrder := []string{"file_type", "file_name", "file"}
			if strings.Join(order, ",") != strings.Join(wantOrder, ",") {
				t.Fatalf("fileUpload(%q) iter %d order = %v, want %v", tc.raw, iter, order, wantOrder)
			}
			if fieldFileName != tc.wantName || partFileName != tc.wantName {
				t.Fatalf("fileUpload(%q) names = (%q, %q), want %q", tc.raw, fieldFileName, partFileName, tc.wantName)
			}
		}
	}
}

func TestClassifySendErrorProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		status := rapid.OneOf(
			rapid.SampledFrom([]int{
				0, 100, 200, 201, 204, 299, 300, 302, 400, 401, 403, 404, 429, 499, 500, 502, 503, 504,
			}),
			rapid.IntRange(0, 650),
		).Draw(rt, "status")
		code := rapid.OneOf(
			rapid.SampledFrom([]int{
				0, 99991400, 230020, codeOpRateLimited, codeMessageBeingSent, codePlatformInternalError,
				230099, 230028, 230001, 230025, 99991663, 99991672,
			}),
			rapid.IntRange(-10, 100000000),
		).Draw(rt, "code")
		transport := rapid.Bool().Draw(rt, "transport")

		state, _ := classifySendError(&platformError{status: status, code: code, transport: transport, msg: "err"})
		if state != segUnknown && state != segFailed {
			rt.Fatalf("unexpected classification state %q", state)
		}

		isAmbiguous := transport || status >= 500 || code == codeMessageBeingSent || code == codePlatformInternalError
		isDefinite := !isAmbiguous && (status == http.StatusTooManyRequests ||
			code == 99991400 || code == 230020 || code == codeOpRateLimited ||
			status >= 400 ||
			(status >= 200 && status < 300 && code != 0))

		want := segUnknown
		if isDefinite {
			want = segFailed
		}
		if state != want {
			rt.Fatalf("status=%d code=%d transport=%v => %q, want %q", status, code, transport, state, want)
		}
	})
}

func TestClipUTF8Property(t *testing.T) {
	// Include ASCII, CJK, and 4-byte emoji runes.
	alphabet := []rune("abcXYZ0123 !?:卡片创建失败审核拒绝策略🚀🔥✅")
	rapid.Check(t, func(rt *rapid.T) {
		nRunes := rapid.IntRange(0, 80).Draw(rt, "nRunes")
		var b strings.Builder
		for i := 0; i < nRunes; i++ {
			b.WriteRune(alphabet[rapid.IntRange(0, len(alphabet)-1).Draw(rt, "rune")])
		}
		s := b.String()
		limit := rapid.IntRange(0, len(s)+10).Draw(rt, "limit")

		out := clip(s, limit)
		if !utf8.ValidString(out) {
			rt.Fatalf("clip(%q, %d) produced invalid UTF-8: %x", s, limit, []byte(out))
		}
		if len(out) > limit {
			rt.Fatalf("len(clip(%q, %d)) = %d > %d", s, limit, len(out), limit)
		}
		if !strings.HasPrefix(s, out) {
			rt.Fatalf("clip(%q, %d) = %q is not a prefix of input", s, limit, out)
		}
		if len(s) <= limit && out != s {
			rt.Fatalf("clip(%q, %d) = %q, want unchanged input", s, limit, out)
		}
	})
}

func TestSafeUploadFileNameProperty(t *testing.T) {
	fragments := []string{
		"", ".", "..", "/", "\\", " ", "\t", "\r", "\n", "\x00", "\x1f", "\x7f", "\u0085",
		"report", ".pdf", "a", "b", "文档", "🚀",
	}
	rapid.Check(t, func(rt *rapid.T) {
		parts := rapid.IntRange(0, 12).Draw(rt, "parts")
		var b strings.Builder
		for i := 0; i < parts; i++ {
			b.WriteString(fragments[rapid.IntRange(0, len(fragments)-1).Draw(rt, "frag")])
		}
		raw := b.String()

		out := safeUploadFileName(raw)
		if out == "" || out == "." || out == ".." {
			rt.Fatalf("safeUploadFileName(%q) = %q, want non-empty safe name", raw, out)
		}
		if strings.ContainsAny(out, `/\`) {
			rt.Fatalf("safeUploadFileName(%q) = %q contains path separator", raw, out)
		}
		for _, r := range out {
			if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
				rt.Fatalf("safeUploadFileName(%q) = %q contains control rune %U", raw, out, r)
			}
		}
	})
}
