package syncalgo

import (
	"regexp"
	"testing"
	"time"
)

const (
	validDocxToken   = "abcdefghijklmnopqrstuvwxyz1"
	validWikiToken   = "bcdefghijklmnopqrstuvwxyz12"
	validBaseToken   = "cdefghijklmnopqrstuvwxyz123"
	legacySheetToken = "abcdefghijklmnopqrstuv"
)

func TestDocumentTokenValidation(t *testing.T) {
	if len(validDocxToken) != 27 || len(validWikiToken) != 27 || len(validBaseToken) != 27 || len(legacySheetToken) != 22 {
		t.Fatal("test token constants must match the documented lengths")
	}
	cases := []struct {
		name    string
		url     string
		kind    string
		objType ObjectType
		token   string
		ok      bool
	}{
		{"uppercase path", "HTTPS://TENANT.FEISHU.CN/drive/DOCX/" + validDocxToken, "doc", ObjDocx, validDocxToken, true},
		{"adjacent text", "https://feishu.cn/docx/" + validDocxToken + "\u4e2d", "doc", ObjDocx, validDocxToken, true},
		{"docx", "https://tenant.feishu.cn/docx/" + validDocxToken, "doc", ObjDocx, validDocxToken, true},
		{"wiki", "https://tenant.feishu.cn/wiki/" + validWikiToken, "wiki", ObjWiki, validWikiToken, true},
		{"base", "https://tenant.larksuite.com/base/" + validBaseToken, "doc", ObjBitable, validBaseToken, true},
		{"bitable alias", "https://tenant.larkoffice.com/bitable/" + validBaseToken, "doc", ObjBitable, validBaseToken, true},
		{"current sheets", "https://tenant.feishu.cn/sheets/" + validDocxToken, "doc", ObjSheet, validDocxToken, true},
		{"legacy sheets", "https://tenant.feishu.cn/sheets/" + legacySheetToken, "doc", ObjSheet, legacySheetToken, true},
		{"short docx", "https://tenant.feishu.cn/docx/a1b2c3", "", "", "", false},
		{"short wiki", "https://tenant.feishu.cn/wiki/wikcnShort", "", "", "", false},
		{"short base", "https://tenant.feishu.cn/base/bascnShort", "", "", "", false},
		{"truncated docx length", "https://tenant.feishu.cn/docx/" + validDocxToken[:26], "", "", "", false},
		{"unicode ellipsis", "https://tenant.feishu.cn/docx/" + validDocxToken + "…", "", "", "", false},
		{"ascii ellipsis", "https://tenant.feishu.cn/wiki/" + validWikiToken + "...", "", "", "", false},
		{"ellipsis before more text", "https://tenant.feishu.cn/base/" + validBaseToken + "… quoted preview", "", "", "", false},
		{"encoded unicode ellipsis", "https://tenant.feishu.cn/docx/" + validDocxToken + "%E2%80%A6", "", "", "", false},
		{"encoded ascii ellipsis", "https://tenant.feishu.cn/docx/" + validDocxToken + "%2E%2E%2E", "", "", "", false},
		{"non-ASCII adjacent text", "https://tenant.feishu.cn/docx/" + validDocxToken + "é", "doc", ObjDocx, validDocxToken, true},
		{"sentence punctuation", "https://tenant.feishu.cn/docx/" + validDocxToken + ").", "doc", ObjDocx, validDocxToken, true},
		{"query and anchor", "https://tenant.feishu.cn/wiki/" + validWikiToken + "?from=message#heading", "wiki", ObjWiki, validWikiToken, true},
		{"trailing slash and newline", "https://tenant.feishu.cn/base/" + validBaseToken + "/\n", "doc", ObjBitable, validBaseToken, true},
		{"foreign host", "https://example.com/docx/" + validDocxToken, "", "", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			kind, token := TokenFromURL(c.url)
			if kind != c.kind || token != c.token {
				t.Errorf("TokenFromURL() = %q, %q; want %q, %q", kind, token, c.kind, c.token)
			}
			objType, token, ok := DocLinkFromURL(c.url)
			if ok != c.ok || objType != c.objType || token != c.token {
				t.Errorf("DocLinkFromURL() = %q, %q, %v; want %q, %q, %v", objType, token, ok, c.objType, c.token, c.ok)
			}
		})
	}
}

func TestLegacyTokenLengths(t *testing.T) {
	for _, path := range []string{"docs", "doc", "slides", "mindnotes", "file", "minutes"} {
		for _, n := range []int{1, 5, 15, 16, 22, 27} {
			u := "https://tenant.feishu.cn/" + path + "/" + validDocxToken[:n]
			_, token := TokenFromURL(u)
			_, docToken, ok := DocLinkFromURL(u)
			want := ""
			if n >= 16 {
				want = validDocxToken[:n]
			}
			if token != want || docToken != want || ok != (want != "") {
				t.Errorf("%s: got %q and %q (ok %v), want %q", u, token, docToken, ok, want)
			}
		}
	}
}

func TestTrimLinkURLKeepsTruncationEvidence(t *testing.T) {
	link := "https://tenant.feishu.cn/docx/" + validDocxToken
	for _, tc := range []struct {
		suffix, want string
		valid        bool
	}{
		{"...", "...", false}, {"…", "…", false}, {"...).", "...", false}, {"…!", "…", false},
		{"...more).", "...more", false}, {").", "", true},
		{"?q=a...b).", "?q=a...b", true}, {"#section…more!", "#section…more", true},
		{"?q=a…b#part...two.']", "?q=a…b#part...two", true},
	} {
		raw := link + tc.suffix
		got := TrimLinkURL(raw)
		if got != link+tc.want {
			t.Errorf("TrimLinkURL(%q) = %q, want %q", raw, got, link+tc.want)
		}
		if _, _, ok := DocLinkFromURL(got); ok != tc.valid {
			t.Errorf("DocLinkFromURL(%q) valid = %v, want %v", got, ok, tc.valid)
		}
	}
}

func TestMessageLinkPatternIncludesUnicodeEllipsis(t *testing.T) {
	link := "https://tenant.feishu.cn/docx/" + validDocxToken
	pattern := regexp.MustCompile(LinkPattern)
	for _, text := range []string{link + "…", link + "...", link + "… more"} {
		raw := pattern.FindString(text)
		if _, _, ok := DocLinkFromURL(TrimLinkURL(raw)); ok {
			t.Fatalf("truncated link from %q was accepted (raw %q)", text, raw)
		}
	}
}

func TestRejectsNonHTTPSchemes(t *testing.T) {
	rejected := []struct {
		name string
		url  string
	}{
		{"javascript", "javascript://tenant.feishu.cn/docx/" + validDocxToken},
		{"uppercase javascript", "JAVASCRIPT://tenant.feishu.cn/docx/" + validDocxToken},
		{"ftp", "ftp://tenant.feishu.cn/docx/" + validDocxToken},
		{"file", "file://tenant.feishu.cn/docx/" + validDocxToken},
		{"data", "data://tenant.feishu.cn/wiki/" + validWikiToken},
		{"custom scheme", "lark://tenant.feishu.cn/base/" + validBaseToken},
	}
	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range rejected {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			if kind, tok := TokenFromURL(tc.url); kind != "" || tok != "" {
				t.Errorf("TokenFromURL(%q) = (%q, %q), want empty", tc.url, kind, tok)
			}
			if typ, tok, ok := DocLinkFromURL(tc.url); ok || typ != "" || tok != "" {
				t.Errorf("DocLinkFromURL(%q) = (%q, %q, %v), want false", tc.url, typ, tok, ok)
			}
			if got := ExternalLinks([]LinkReference{{URL: tc.url, At: now}}); len(got) != 0 {
				t.Errorf("ExternalLinks(%q) = %+v, want empty", tc.url, got)
			}
		})
	}

	accepted := []struct {
		name string
		url  string
	}{
		{"http", "http://tenant.feishu.cn/docx/" + validDocxToken},
		{"uppercase http", "HTTP://tenant.feishu.cn/docx/" + validDocxToken},
		{"https", "https://tenant.feishu.cn/docx/" + validDocxToken},
		{"schemeless", "tenant.feishu.cn/docx/" + validDocxToken},
	}
	for _, tc := range accepted {
		t.Run("accept_"+tc.name, func(t *testing.T) {
			if kind, tok := TokenFromURL(tc.url); kind != "doc" || tok != validDocxToken {
				t.Errorf("TokenFromURL(%q) = (%q, %q), want (doc, %q)", tc.url, kind, tok, validDocxToken)
			}
			if typ, tok, ok := DocLinkFromURL(tc.url); !ok || typ != ObjDocx || tok != validDocxToken {
				t.Errorf("DocLinkFromURL(%q) = (%q, %q, %v), want (%q, %q, true)", tc.url, typ, tok, ok, ObjDocx, validDocxToken)
			}
		})
	}
}
