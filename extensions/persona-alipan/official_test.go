package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
)

func TestParseOfficialBizExtUTF8(t *testing.T) {
	payload := map[string]any{
		"pds_login_result": map[string]any{
			"accessToken":    "access-1234567890",
			"refreshToken":   "refresh-abcdefghij",
			"userId":         "uid-1",
			"nickName":       "测试用户",
			"defaultDriveId": "drive-1",
			"expiresIn":      7200,
			"tokenType":      "Bearer",
		},
	}
	raw, _ := json.Marshal(payload)
	b64 := base64.StdEncoding.EncodeToString(raw)
	tok, err := parseOfficialBizExt(b64)
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken != "access-1234567890" || tok.Nickname != "测试用户" || tok.UserID != "uid-1" {
		t.Fatalf("token = %+v", tok)
	}
}

func TestParseOfficialBizExtGBKFallback(t *testing.T) {
	// Build a GBK-encoded payload (older passport flows): encode the UTF-8
	// JSON into GBK bytes, then base64 it as passport does.
	payload := `{"pds_login_result":{"accessToken":"a1","refreshToken":"r1","nickName":"张三","userId":"u9"}}`
	gbk, err := simplifiedchinese.GBK.NewEncoder().Bytes([]byte(payload))
	if err != nil {
		t.Skip("gbk encode unavailable")
	}
	b64 := base64.StdEncoding.EncodeToString(gbk)
	tok, err := parseOfficialBizExt(b64)
	if err != nil {
		t.Fatal(err)
	}
	if tok.Nickname != "张三" || tok.UserID != "u9" {
		t.Fatalf("gbk token = %+v", tok)
	}
}

func TestOfficialHTTPGenerateAndQuery(t *testing.T) {
	var gotQueryForm string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/generate":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"content": map[string]any{"status": 0, "data": map[string]any{
					"t": "1797510000000", "ck": "ck-value",
					"codeContent": "https://passport.aliyundrive.com/qrcodeCheck.htm?lgToken=xyz",
				}},
			})
		case "/query":
			_ = r.ParseForm()
			gotQueryForm = r.Form.Encode()
			biz := map[string]any{"pds_login_result": map[string]any{
				"accessToken": "at", "refreshToken": "rt", "userId": "u",
			}}
			raw, _ := json.Marshal(biz)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"content": map[string]any{"data": map[string]any{
					"qrCodeStatus": "CONFIRMED",
					"bizExt":       base64.StdEncoding.EncodeToString(raw),
				}},
			})
		}
	}))
	defer srv.Close()

	c := &officialHTTP{baseGen: srv.URL + "/generate", baseQuery: srv.URL + "/query", hc: srv.Client()}
	qr, err := c.Generate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if qr.T != "1797510000000" || qr.CK != "ck-value" || !strings.Contains(qr.CodeContent, "lgToken=xyz") {
		t.Fatalf("qr = %+v", qr)
	}
	st, tok, err := c.Query(t.Context(), qr.T, qr.CK)
	if err != nil {
		t.Fatal(err)
	}
	if st != "CONFIRMED" || tok == nil || tok.AccessToken != "at" {
		t.Fatalf("query st=%s tok=%+v", st, tok)
	}
	if !strings.Contains(gotQueryForm, "t=1797510000000") || !strings.Contains(gotQueryForm, "ck=ck-value") {
		t.Fatalf("query form = %s", gotQueryForm)
	}
}

func TestOfficialQueryPendingStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"content": map[string]any{"data": map[string]any{"qrCodeStatus": "SCANED"}},
		})
	}))
	defer srv.Close()
	c := &officialHTTP{baseQuery: srv.URL, hc: srv.Client()}
	st, tok, err := c.Query(t.Context(), "t", "ck")
	if err != nil {
		t.Fatal(err)
	}
	if st != "SCANED" || tok != nil {
		t.Fatalf("st=%s tok=%v", st, tok)
	}
}

func TestMaskToken(t *testing.T) {
	if got := maskToken("abcdefghijklmnop"); strings.Contains(got, "ijklmnop") {
		t.Fatalf("token not masked: %s", got)
	}
	if maskToken("short") != "***" {
		t.Fatal("short token should be fully masked")
	}
}
