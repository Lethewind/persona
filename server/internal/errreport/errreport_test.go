package errreport

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"os"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestScrubText(t *testing.T) {
	s := NewScrubber("build-box.example.net", "studio")
	cases := []struct{ in, want string }{
		{"dial https://user:pw@api.example.com:8443/v1/items?id=7&token=x#frag", "dial https://<host>/v1/items"},
		{"Authorization: Bearer abcdefghijklmnop", "Authorization: <redacted> <redacted>"},
		{"token=cafe00a1&x=1", "token=" + Redacted + "&x=1"},
		{`{"password": "hunter22"}`, `{"password": "` + Redacted + `"}`},
		{"key pext_abcdef0123456789 leaked", "key " + Redacted + " leaked"},
		{"jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.sig", "jwt " + Redacted},
		{"hash 0123456789abcdef0123456789abcdef", "hash " + Redacted},
		{"blob QWxhZGRpbjpvcGVuIHNlc2FtZQ1234567890abcd", "blob " + Redacted},
		{"mail me@example.com now", "mail <email> now"},
		{"from 198.51.100.20:5432 and [2001:db8:85a3:0:0:8a2e:370:7334]", "from <ip> and <ip>"},
		{"dial tcp [2001:db8::c3d4:e5f6:7890]:443 via fe80::21a:2bff:fe3c:4d5e%en0", "dial tcp <ip>:443 via <ip>%en0"},
		{"route 2001:db8:1:2::/64 and 2001:db8:1:2:3::5", "route <ip>/64 and <ip>"},
		{"at 12:30:45 ok", "at 12:30:45 ok"},
		{"open /Users/alice/Library/x and /home/bob/.persona and C:\\Users\\carol\\a", "open ~/Library/x and ~/.persona and ~\\a"},
		{"/home/user/code", "~/code"},
		{"on build-box.example.net and Studio and studio.local", "on <machine> and <machine> and <machine>.local"},
		{"InboxViewModelLoadMoreItemsUseCaseImpl failed", "InboxViewModelLoadMoreItemsUseCaseImpl failed"},
		{"session expired", "session expired"},
		// a secret's name with a prefix: db_password, PGPASSWORD, aws_secret_access_key, X-Auth-Token
		{"db_password=hunter2 PGPASSWORD=hunter3 private_key=abc123 x_auth_token=zzz1234",
			"db_password=" + Redacted + " PGPASSWORD=" + Redacted + " private_key=" + Redacted + " x_auth_token=" + Redacted},
		{"aws_secret_access_key=wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "aws_secret_access_key=" + Redacted},
		{"MYSQL_PWD=pw1 GITHUB_TOKEN: ghx1 X-Auth-Token: abc1", "MYSQL_PWD=" + Redacted + " GITHUB_TOKEN: " + Redacted + " X-Auth-Token: " + Redacted},
		{`{"ssh_passphrase": "s3same", "aws_credentials": "c1"}`, `{"ssh_passphrase": "` + Redacted + `", "aws_credentials": "` + Redacted + `"}`},
		// not secrets: a bare "key" inside a word or after a prefix is a name like any other, and only names that end in
		// a secret's name count (sort_key, max_tokens and PASSWORD_FILE are not secrets)
		{"keyboard: x monkey=3 sort_key=name max_tokens=4096 PASSWORD_FILE=/run/x", "keyboard: x monkey=3 sort_key=name max_tokens=4096 PASSWORD_FILE=/run/x"},
	}
	for _, c := range cases {
		if got := s.Text(c.in); got != c.want {
			t.Errorf("Text(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	// A rune whose lowercase has another byte length (U+0130, the Kelvin sign) must not stop mixed-case names from
	// being hidden, nor shift where they are cut out.
	mac := NewScrubber("Alices-MacBook-Pro")
	for in, want := range map[string]string{
		"on Alices-MacBook-Pro":                       "on <machine>",
		"\u0130stanbul on Alices-MacBook-Pro":         "\u0130stanbul on <machine>",
		"5 \u212A on ALICES-MACBOOK-PRO.local":        "5 \u212A on <machine>.local",
		"\u023A Alices-MacBook-Pro \u0130 x":          "\u023A <machine> \u0130 x", // one grows, one shrinks: same total length
		"\u212A\u0130\u0130 alices-macbook-pro x":     "\u212A\u0130\u0130 <machine> x",
		"\u212Bngstr\u00F6m Alices-MacBook-Pro\u0130": "\u212Bngstr\u00F6m <machine>\u0130",
	} {
		got := mac.Text(in)
		if got != want || !utf8.ValidString(got) {
			t.Errorf("Text(%q) = %q, want %q", in, got, want)
		}
	}
	if got := NewScrubber("kiln-box").Text("on \u212Ailn-Box"); got != "on <machine>" { // the Kelvin sign folds to k
		t.Errorf("Kelvin sign: %q", got)
	}
	if got := s.Message(`send "the user's words" and 「日本語」 'it''s' failed`); strings.Contains(got, "words") || strings.Contains(got, "日本語") {
		t.Errorf("quoted spans stay: %q", got)
	}
	// a quoted body with a newline in it is still the user's content
	multiline := []struct{ in, want string }{
		{"send \"hello there\nmy secret plan\" failed", `send "<redacted>" failed`},
		{"post “first line\nsecond line” failed", `post "<redacted>" failed`},
		{"title 「一行\n二行」 bad", `title "<redacted>" bad`},
		{"run `ls\nrm -rf x` failed", `run "<redacted>" failed`},
		// two quotes on separate lines stay two spans, and the text between them stays
		{"open \"a.txt\" failed\nthen \"b.txt\" failed", "open \"<redacted>\" failed\nthen \"<redacted>\" failed"},
		// apostrophes in prose do not pair across lines
		{"it's broken\nwe're done", "it's broken\nwe're done"},
	}
	for _, c := range multiline {
		if got := s.Message(c.in); got != c.want {
			t.Errorf("Message(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// A one-time code named before it never leaves: a setup, pairing, join or invite code.
func TestScrubOneTimeCodes(t *testing.T) {
	sc := NewScrubber()
	for in, want := range map[string]string{
		"admin: setup code AB12-CD34 (10 minutes)": "admin: setup code <redacted> (10 minutes)",
		"pairing code: 7QX4-9KMP sent":             "pairing code: <redacted> sent",
		"a new setup code was printed":             "a new setup code was printed",
	} {
		if got := sc.Text(in); got != want {
			t.Errorf("Text(%q) = %q, want %q", in, got, want)
		}
	}
}

// A host written without a scheme goes where it can only be a host: before a port, after an HTTP method and in a
// resolver's error. A source file's position, a module path and a dotted name are no host.
func TestScrubBareHosts(t *testing.T) {
	sc := NewScrubber()
	for in, want := range map[string]string{
		"plugin gw: GET gw.example.org:443/api/v1/code?user=7 failed after 30s: Bad Gateway": "plugin gw: GET <host>:443/api/v1/code failed after 30s: Bad Gateway",
		"dial tcp api.example.com:443: i/o timeout":                                          "dial tcp <host>:443: i/o timeout",
		"proxy files.example.net:8080 refused":                                               "proxy <host>:8080 refused",
		"GET files.example.net/a/b#top -> 404":                                               "GET <host>/a/b -> 404",
		"POST api.example.com failed":                                                        "POST <host> failed",
		"dial tcp: lookup api.example.com: no such host":                                     "dial tcp: lookup <host>: no such host",
		"mail me@example.com:22 bounced":                                                     "mail <email>:22 bounced",
		"https://a.example.com:8443/x?y=1":                                                   "https://<host>/x",
		// no host
		"main.go:42: boom":                                     "main.go:42: boom",
		"server/internal/hub/hub.go:123 +0x1f":                 "server/internal/hub/hub.go:123 +0x1f",
		"at app.js:10:5 and View.swift:12":                     "at app.js:10:5 and View.swift:12",
		"github.com/nwverse/persona/server/internal/x.(*T).Do": "github.com/nwverse/persona/server/internal/x.(*T).Do",
		"rpc call method=launchers.models result=deadline":     "rpc call method=launchers.models result=deadline",
		"json.Unmarshal: unexpected end at 12:30:45":           "json.Unmarshal: unexpected end at 12:30:45",
		"[a1b2c3d4] GET /api/v1/channels -> 502 (10ms)":        "[a1b2c3d4] GET /api/v1/channels -> 502 (10ms)",
		"localhost:5180 is up":                                 "localhost:5180 is up",
	} {
		if got := sc.Text(in); got != want {
			t.Errorf("Text(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestScrubMessageEscapedQuotes(t *testing.T) {
	s := NewScrubber()
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "go_percent_q_escaped_double_quotes",
			in:   `parse "say \"my secret plan\" now" failed`,
			want: `parse "<redacted>" failed`,
		},
		{
			name: "json_payload_with_escaped_quotes",
			in:   `decode {"msg":"user wrote \"private note\"","ok":true} failed`,
			want: `decode {"<redacted>":"<redacted>","<redacted>":true} failed`,
		},
		{
			name: "escaped_backslash_before_closing_double_quote",
			in:   `path "C:\\dir\\" and "other secret"`,
			want: `path "<redacted>" and "<redacted>"`,
		},
		{
			name: "escaped_backslash_and_escaped_double_quote",
			in:   `quote "prefix \\\"inner secret\\\" suffix" failed`,
			want: `quote "<redacted>" failed`,
		},
		{
			name: "multiline_double_quote_with_escaped_quote",
			in:   "send \"first \\\"secret line\\\"\nsecond line\" failed",
			want: `send "<redacted>" failed`,
		},
		{
			name: "raw_double_quote_trailing_backslash_fallback",
			in:   `open "C:\dir\" failed`,
			want: `open "<redacted>" failed`,
		},
		{
			name: "single_quoted_escaped_quote",
			in:   `parse 'can\'t share secret note' failed`,
			want: `parse "<redacted>" failed`,
		},
		{
			name: "escaped_backslash_before_closing_single_quote",
			in:   `path 'dir\\' and 'other secret'`,
			want: `path "<redacted>" and "<redacted>"`,
		},
		{
			name: "raw_single_quote_trailing_backslash_fallback",
			in:   `open 'C:\dir\' failed`,
			want: `open "<redacted>" failed`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := s.Message(tc.in); got != tc.want {
				t.Errorf("Message(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	r := wire.ErrorReport{
		Message:     `request "tell \"alice secret\"" failed`,
		Exceptions:  []wire.ErrorException{{Type: "Err", Value: `parse 'don\'t leak body' failed`}},
		Breadcrumbs: []wire.ErrorBreadcrumb{{Category: "cmd", Message: `arg "a \"hidden token\" b"`}},
		Tags:        map[string]string{"detail": `tag "inner \"private\""`},
	}
	s.Report(&r)
	for _, leaked := range []string{"alice secret", "leak body", "hidden token", "private"} {
		if strings.Contains(r.Message, leaked) ||
			strings.Contains(r.Exceptions[0].Value, leaked) ||
			strings.Contains(r.Breadcrumbs[0].Message, leaked) ||
			strings.Contains(r.Tags["detail"], leaked) {
			t.Fatalf("report leaked %q: %+v", leaked, r)
		}
	}
}

func TestScrubReportLimits(t *testing.T) {
	r := wire.ErrorReport{Message: strings.Repeat("x", 5000), Tags: map[string]string{"Bad Key": "v", "screen": "inbox"}}
	for range 8 {
		e := wire.ErrorException{Type: "E"}
		for range 100 {
			e.Frames = append(e.Frames, wire.ErrorFrame{Function: "f", Line: -3})
		}
		r.Exceptions = append(r.Exceptions, e)
	}
	for range 50 {
		r.Breadcrumbs = append(r.Breadcrumbs, wire.ErrorBreadcrumb{Category: "c", Message: strings.Repeat("y", 500)})
	}
	NewScrubber().Report(&r)
	if len(r.Message) != MessageMost || len(r.Exceptions) != ExceptionsMost || len(r.Exceptions[0].Frames) != FramesMost ||
		r.Exceptions[0].Frames[0].Line != 0 || len(r.Breadcrumbs) != CrumbsMost || len(r.Breadcrumbs[0].Message) != CrumbMost {
		t.Fatalf("limits: msg %d exc %d frames %d crumbs %d", len(r.Message), len(r.Exceptions), len(r.Exceptions[0].Frames), len(r.Breadcrumbs))
	}
	if _, ok := r.Tags["Bad Key"]; ok || r.Tags["screen"] != "inbox" {
		t.Fatalf("tags: %v", r.Tags)
	}
}

// The generic device names an iPhone or an iPad is given ("iPhone", "iPad") are no names to hide; a real one still is.
func TestScrubGenericDeviceNames(t *testing.T) {
	s := NewScrubber("iPhone", " IPAD ", "studio", "Alices-iPhone")
	for in, want := range map[string]string{
		"on iPhone and iPad":      "on iPhone and iPad",
		"on studio, studio.lan":   "on <machine>, <machine>.lan",
		"from Alices-iPhone":      "from <machine>",
		"iPhone19,7 on iPhone OS": "iPhone19,7 on iPhone OS",
	} {
		if got := s.Text(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// A short machine name is not looked for inside what scrubbing already put in: a computer called "Mac" left
// "<<machine>hine>" where another name had been, one called "red" took "<redacted>" apart.
func TestScrubNamesLeavePlaceholdersWhole(t *testing.T) {
	s := NewScrubber("Mac", "studio", "red", "host", "mail")
	for in, want := range map[string]string{
		"on Mac and studio":             "on <machine> and <machine>",
		"studio.lan, Studio, MAC":       "<machine>.lan, <machine>, <machine>",
		"token=abc123 on red":           "token=<redacted> on <machine>",
		"https://example.com/x on host": "https://<host>/x on <machine>",
		"me@example.com by mail":        "<email> by <machine>",
		"192.0.2.1 then Mac":            "<ip> then <machine>",
	} {
		if got := s.Text(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// A device model that is a hardware model identifier stays whole even when a machine's name is part of it (a computer
// called "Mac"); any other model is scrubbed as text.
func TestScrubDeviceModel(t *testing.T) {
	s := NewScrubber("Mac", "studio")
	for in, want := range map[string]string{
		"Mac15,3":                "Mac15,3",
		"iPhone19,7":             "iPhone19,7",
		"RealityDevice14,1":      "RealityDevice14,1",
		"Pixel 9":                "Pixel 9",
		"Mac mini":               "<machine> mini",
		"studio 2":               "<machine> 2",
		"Mac15,3 me@example.com": "<machine>15,3 <email>",
	} {
		r := wire.ErrorReport{DeviceModel: in}
		s.Report(&r)
		if r.DeviceModel != want {
			t.Errorf("%q: %q, want %q", in, r.DeviceModel, want)
		}
	}
}

func TestScrubCrumbLevelAndTime(t *testing.T) {
	r := wire.ErrorReport{Breadcrumbs: []wire.ErrorBreadcrumb{
		{Category: "nav", Level: "/home/alice", Time: "token=abcdefghijk me@example.com"},
		{Category: "nav", Level: "Info", Time: "2026-11-06T10:00:00.123+01:00"},
		{Category: "nav", Level: "warning", Time: "2026-11-06T09:00:00Z"},
		{Category: "nav", Level: "debug", Time: "2026-11-06 09:00:00"},
		{Category: "nav"},
	}}
	NewScrubber().Report(&r)
	want := []struct{ level, time string }{
		{"", ""},
		{"info", "2026-11-06T09:00:00.123Z"},
		{"warning", "2026-11-06T09:00:00Z"},
		{"debug", ""},
		{"", ""},
	}
	for i, w := range want {
		if c := r.Breadcrumbs[i]; c.Level != w.level || c.Time != w.time {
			t.Errorf("crumb %d: level %q time %q, want %q %q", i, c.Level, c.Time, w.level, w.time)
		}
	}
}

func TestScrubAddressesAndImages(t *testing.T) {
	const id = "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0"
	r := wire.ErrorReport{
		Exceptions: []wire.ErrorException{{Type: "EXC_BAD_ACCESS (SIGSEGV)", Frames: []wire.ErrorFrame{
			{Function: "Persona + 2000", Address: "0x1043F07D0"},
			{Function: "Persona + 10", Address: " 0x104000010 "},
			{Function: "x", Address: "4362012624"},
			{Function: "y", Address: "0x" + strings.Repeat("f", 17)},
			{Function: "z", Address: "token=abcdefghijk"},
		}}},
		Images: []wire.ErrorImage{
			{Name: "/private/var/containers/Bundle/Application/1A2B3C4D-0000-4000-8000-000000000000/Persona.app/Persona",
				Uuid: strings.ToUpper(id), Address: "0x104000000", Size: -1, Arch: "ARM64E"},
			{Name: `C:\Users\alice\app\Persona.exe`, Uuid: id, Address: "0x1", Arch: "arm64 e"},
			{Name: "studio-helper", Uuid: id, Address: "0x2"},
			{Name: "bad uuid", Uuid: "0f1e2d3c4b5a69788796a5b4c3d2e1f0", Address: "0x3"},
			{Name: "bad address", Uuid: id, Address: "104000000"},
			{Name: "no uuid", Address: "0x4"},
		},
	}
	NewScrubber("studio").Report(&r)
	var got []string
	for _, f := range r.Exceptions[0].Frames {
		got = append(got, f.Address)
	}
	if want := []string{"0x1043f07d0", "0x104000010", "", "", ""}; !slices.Equal(got, want) {
		t.Errorf("frame addresses %q, want %q", got, want)
	}
	want := []wire.ErrorImage{
		{Name: "Persona", Uuid: id, Address: "0x104000000", Size: 0, Arch: "arm64e"},
		{Name: "Persona.exe", Uuid: id, Address: "0x1"},
		{Name: "<machine>-helper", Uuid: id, Address: "0x2"},
	}
	if !slices.Equal(r.Images, want) {
		t.Errorf("images\n got %+v\nwant %+v", r.Images, want)
	}

	many := wire.ErrorReport{}
	for i := range ImagesMost + 10 {
		many.Images = append(many.Images, wire.ErrorImage{Uuid: id, Address: fmt.Sprintf("0x%x", i+1)})
	}
	NewScrubber().Report(&many)
	if len(many.Images) != ImagesMost || many.Images[0].Address != "0x1" {
		t.Errorf("images kept %d, first %q", len(many.Images), many.Images[0].Address)
	}

	none := wire.ErrorReport{Images: []wire.ErrorImage{{Name: "x", Uuid: "nope", Address: "0x1"}}}
	NewScrubber().Report(&none)
	if none.Images != nil {
		t.Errorf("no valid image: %+v, want nil", none.Images)
	}
}

func TestNormalize(t *testing.T) {
	now := time.Date(2026, 11, 6, 9, 0, 0, 0, time.UTC)
	r := wire.ErrorReport{ID: "a1", Source: "web", Kind: "exception", Time: "garbage"}
	if err := Normalize(&r, now); err != nil || r.Level != "error" || r.Time != now.Format(time.RFC3339Nano) || r.Count != 1 {
		t.Fatalf("%v %+v", err, r)
	}
	for _, bad := range []wire.ErrorReport{{ID: "", Source: "web", Kind: "log"}, {ID: "x", Source: "phone", Kind: "log"},
		{ID: "x", Source: "web", Kind: "oops"}, {ID: "x", Source: "web", Kind: "log", Level: "info"}, {ID: "a b", Source: "web", Kind: "log"}} {
		if Normalize(&bad, now) == nil {
			t.Errorf("taken: %+v", bad)
		}
	}
}

// Two times of one problem share a fingerprint though their request ids, durations or call routes differ; two
// problems do not.
func TestFingerprintFoldsIDsDurationsAndRoutes(t *testing.T) {
	fp := func(m string) string { return Fingerprint(&wire.ErrorReport{Source: "hub", Kind: "log", Message: m}) }
	for _, same := range [][2]string{
		{"[17387d82] GET /api/v1/messaging/x/conversations -> 502 (12ms)", "[c1337358] GET /api/v1/messaging/x/conversations -> 502 (1ms)"},
		{"rpc call method=launchers.models result=deadline took=3s via=local", "rpc call method=launchers.models result=deadline took=3.001s via=ssh"},
		{"kb: archive lane: 1m32s, 4 model call(s), 2 failed", "kb: archive lane: 23s, 1 model call(s), 1 failed"},
		{"upstream slow: 1h2m3.5s", "upstream slow: 450ms"},
		// the call log's unlogged count and, on a slow call, its connection's figures in whatever unit
		{"rpc call method=git.review result=error took=8ms via=ssh code=not_git", "rpc call method=git.review result=error took=9ms via=ssh code=not_git repeats_not_logged=4"},
		{"rpc call method=session.items result=offline took=0s via=ssh", "rpc call method=session.items result=offline took=0s via=ssh offline_not_logged=2"},
		{"rpc call method=launchers.models result=deadline took=3.001s via=ssh lanes=on queued=0/0/0 bytes=0B/0B/0B maxwait=0s/0s/0s sent=12/0/3 window=90KiB inflight=0B rtt=41ms queued=0s",
			"rpc call method=launchers.models result=deadline took=3.002s via=local lanes=on queued=1/0/0 bytes=8192B/0B/0B maxwait=2ms/0s/0s sent=7/1/0 window=8192B inflight=512B rtt=1ms queued=3ms resume=on kept=1KiB resent=2"},
		{"rpc call method=launchers.models result=deadline took=3.001s via=ssh lanes=off err=\"<redacted>\"", "rpc call method=launchers.models result=deadline took=3.001s via=ssh err=\"<redacted>\""},
	} {
		if fp(same[0]) != fp(same[1]) {
			t.Errorf("one problem, two fingerprints:\n%q\n%q", same[0], same[1])
		}
	}
	for _, apart := range [][2]string{
		{"[17387d82] GET /api/v1/channels -> 502 (12ms)", "[17387d82] GET /api/v1/todos -> 502 (12ms)"},
		{"rpc call method=launchers.models result=deadline took=3s via=local", "rpc call method=launchers.models result=error took=3s via=local"},
		// what stays: the method, the code, whether the call went out, and the error after the connection's figures
		{"rpc call method=git.review result=error took=8ms code=not_git repeats_not_logged=4", "rpc call method=git.review result=error took=8ms code=not_found repeats_not_logged=4"},
		{"rpc call method=session.send result=error took=5s sent=false code=agy_pool_full", "rpc call method=session.send result=error took=5s sent=true code=agy_pool_full"},
		{"rpc call method=session.send result=deadline took=5s lanes=on rtt=41ms err=\"a\"", "rpc call method=session.send result=deadline took=5s lanes=on rtt=41ms err=\"b\""},
	} {
		if fp(apart[0]) == fp(apart[1]) {
			t.Errorf("two problems, one fingerprint:\n%q\n%q", apart[0], apart[1])
		}
	}
}

// A request log line's id and duration leave the message for the tags, so two times of one problem read the same to a
// backend that groups by the message (Luxray); the rest of the line, and any other line, stays as it was.
func TestLineTagsWhatVaries(t *testing.T) {
	b := Build{Source: "hub", Release: "r1"}
	one := b.Line(`[slot b] 2026/12/21 09:06:41 [e66e2838] POST /api/v1/telemetry/envelope -> 502 (10.004s) client="web/1" trace_id=0af7`)
	two := b.Line(`[slot b] 2026/12/21 09:06:53 [574641c9] POST /api/v1/telemetry/envelope -> 502 (10.002s) client="web/1" trace_id=0af7`)
	if one.Message != `POST /api/v1/telemetry/envelope -> 502 client="web/1" trace_id=0af7` || one.Message != two.Message {
		t.Fatalf("messages:\n%q\n%q", one.Message, two.Message)
	}
	if one.Tags["request_id"] != "e66e2838" || one.Tags["duration"] != "10.004s" || two.Tags["request_id"] != "574641c9" || len(one.Tags) != 2 {
		t.Fatalf("tags: %v %v", one.Tags, two.Tags)
	}
	if Fingerprint(&one) != Fingerprint(&two) {
		t.Fatal("one problem, two fingerprints")
	}
	for _, tc := range []struct {
		line, message string
		tags          map[string]string
	}{
		// a duration in parentheses varies in any line; a component's prefix stays
		{"assistant: 2026/12/21 04:01:08 todo list cache lookup took (3s)", "assistant: todo list cache lookup took", map[string]string{"duration": "3s"}},
		{"2026/12/21 04:07:12 rpc call method=launchers.models result=deadline took=3s via=local", "rpc call method=launchers.models result=deadline took=3s via=local", nil},
		// a bracket that is no request id stays
		{"[slot a] 2026/12/21 04:07:12 [not-an-id] GET /x -> 500", "[not-an-id] GET /x -> 500", nil},
	} {
		r := b.Line(tc.line)
		if r.Message != tc.message || !maps.Equal(r.Tags, tc.tags) {
			t.Errorf("%q: %q %v, want %q %v", tc.line, r.Message, r.Tags, tc.message, tc.tags)
		}
	}
}

func TestFingerprintAndGate(t *testing.T) {
	a := wire.ErrorReport{Source: "hub", Kind: "log", Message: "2026/11/06 09:00:00 dial timeout after 31s (conn 7)"}
	b := wire.ErrorReport{Source: "hub", Kind: "log", Message: "2026/11/06 09:05:00 dial timeout after 2s (conn 12)"}
	c := wire.ErrorReport{Source: "web", Kind: "log", Message: a.Message}
	if Fingerprint(&a) != Fingerprint(&b) || Fingerprint(&a) == Fingerprint(&c) {
		t.Fatal("numbers are not the problem; the source is")
	}
	ex := func(fn string) wire.ErrorReport {
		return wire.ErrorReport{Source: "android", Kind: "crash", Exceptions: []wire.ErrorException{{Type: "NPE", Value: "v" + fn,
			Frames: []wire.ErrorFrame{{Module: "lib", Function: "x"}, {Module: "app", Function: fn, InApp: true}}}}}
	}
	e1, e2, e3 := ex("load"), ex("load"), ex("save")
	if Fingerprint(&e1) != Fingerprint(&e2) || Fingerprint(&e1) == Fingerprint(&e3) {
		t.Fatal("by type and in-app frames")
	}

	now := time.Date(2026, 11, 6, 9, 0, 0, 0, time.UTC)
	g := NewGate(func() time.Time { return now })
	mk := func(id, fp string) *wire.ErrorReport { return &wire.ErrorReport{ID: id, Fingerprint: fp, Count: 1} }
	if !g.Admit(mk("1", "f"), "d") || g.Admit(mk("1", "g"), "d") {
		t.Fatal("an id once")
	}
	if g.Admit(mk("2", "f"), "d") || g.Admit(mk("3", "f"), "d") {
		t.Fatal("the same problem folded")
	}
	now = now.Add(FoldWindow)
	r := mk("4", "f")
	if !g.Admit(r, "d") || r.Count != 3 {
		t.Fatalf("after the window, with what it folded: %d", r.Count)
	}
	now = now.Add(time.Minute)
	n := 0
	for i := range DeviceRate + 5 {
		if g.Admit(mk("r"+string(rune('a'+i)), "p"+string(rune('a'+i))), "d") {
			n++
		}
	}
	if n != DeviceRate {
		t.Fatalf("a device's rate: %d", n)
	}
	if !g.Admit(mk("other", "other"), "hub") {
		t.Fatal("another sender has its own")
	}
}

// An id seen again after IDWindow is remembered once from then on: its old entry neither holds back the ones after
// it nor, when it goes, takes the new one with it.
func TestGateReSeenID(t *testing.T) {
	now := time.Date(2026, 11, 6, 9, 0, 0, 0, time.UTC)
	g := NewGate(func() time.Time { return now })
	mk := func(id, fp string) *wire.ErrorReport { return &wire.ErrorReport{ID: id, Fingerprint: fp, Count: 1} }
	if !g.Admit(mk("x", "f1"), "d") {
		t.Fatal("x first")
	}
	now = now.Add(IDWindow + time.Minute)
	if !g.Admit(mk("x", "f2"), "d") || !g.Admit(mk("y", "f3"), "d") {
		t.Fatal("x again after its window, then y")
	}
	if !slices.Equal(g.order, []string{"x", "y"}) {
		t.Fatalf("x once: %v", g.order)
	}
	now = now.Add(time.Hour)
	for i := range idsMost - 2 { // up to the most ids: none goes yet, x and y among them
		g.Admit(mk(fmt.Sprintf("z%d", i), "z"), "d")
	}
	if g.Admit(mk("x", "f4"), "d") {
		t.Fatal("a retry of x inside its new window")
	}
}

// An occurrence the rate limits refuse after its problem's fold window is folded, so the next one let on counts it.
func TestGateRateLimitedOccurrenceIsFolded(t *testing.T) {
	now := time.Date(2026, 11, 6, 9, 0, 0, 0, time.UTC)
	g := NewGate(func() time.Time { return now })
	mk := func(id, fp string) *wire.ErrorReport { return &wire.ErrorReport{ID: id, Fingerprint: fp, Count: 1} }
	if !g.Admit(mk("f0", "F"), "d") {
		t.Fatal("F first")
	}
	now = now.Add(FoldWindow)
	for i := range DeviceRate {
		if !g.Admit(mk(fmt.Sprintf("p%d", i), fmt.Sprintf("P%d", i)), "d") {
			t.Fatalf("within the rate: %d", i)
		}
	}
	if g.Admit(mk("f1", "F"), "d") {
		t.Fatal("over the device's rate")
	}
	if got := g.folds["F"].folded; got != 1 {
		t.Fatalf("the refused one is folded: %d", got)
	}
	now = now.Add(time.Minute)
	r := mk("f2", "F")
	if !g.Admit(r, "d") || r.Count != 2 {
		t.Fatalf("the next one carries it: %d", r.Count)
	}
}

// Unsent gives an admitted report's count back to its problem: the next one is not folded into it and carries it.
func TestGateUnsent(t *testing.T) {
	now := time.Date(2026, 11, 6, 9, 0, 0, 0, time.UTC)
	g := NewGate(func() time.Time { return now })
	mk := func(id, fp string) *wire.ErrorReport { return &wire.ErrorReport{ID: id, Fingerprint: fp, Count: 1} }
	if !g.Admit(mk("1", "F"), "d") || g.Admit(mk("2", "F"), "d") {
		t.Fatal("one let on, one folded")
	}
	now = now.Add(FoldWindow)
	r := mk("3", "F")
	if !g.Admit(r, "d") || r.Count != 2 {
		t.Fatalf("with the folded one: %d", r.Count)
	}
	g.Unsent(r)
	if g.Admit(mk("3", "F"), "d") {
		t.Fatal("its id stays: a retry of an occurrence already counted would count it twice")
	}
	next := mk("4", "F")
	if !g.Admit(next, "d") || next.Count != 3 {
		t.Fatalf("the next one carries the unsent one's count: %d", next.Count)
	}
	g.Unsent(&wire.ErrorReport{ID: "5", Fingerprint: "unknown", Count: 1})
	if got := g.folds["unknown"]; got == nil || got.folded != 1 {
		t.Fatalf("a problem the gate no longer holds starts its fold again: %+v", got)
	}
}

func TestGoFrames(t *testing.T) {
	var frames []wire.ErrorFrame
	func() {
		defer func() {
			_ = recover()
			frames = GoFrames(debug.Stack())
		}()
		panicHere()
	}()
	if len(frames) == 0 {
		t.Fatal("no frames")
	}
	last := frames[len(frames)-1]
	if last.Function != "panicHere" || !strings.HasSuffix(last.Module, "/errreport") || !last.InApp ||
		last.File != "server/internal/errreport/errreport_test.go" || last.Line == 0 {
		t.Fatalf("innermost last, the panicking function: %+v", last)
	}
}

func panicHere() { panic("boom") }

func TestIsErrorLineClientDisconnects(t *testing.T) {
	for _, tc := range []struct {
		name string
		line string
		want bool
	}{
		{"caller closed", "[abcdef] GET /api/v1/sample-error -> 499 (4ms) client=\"web/1\"", false},
		{"caller canceled", "client request failed: context canceled", false},
		{"socket write", "websocket write failed: write tcp peer: write: broken pipe", false},
		{"socket reset", "websocket read error: read tcp peer: read: connection reset by peer", false},
		{"closed socket", "websocket keepalive: set tcp peer: failed: use of closed network connection", false},
		{"socket EOF", "websocket read failed: failed to read frame header: EOF", false},
		{"normal close", "websocket read failed: received close frame: status = StatusNormalClosure and reason = \"error\"", false},
		{"going away", "websocket read failed: websocket: close 1001 (going away)", false},
		{"gzipped response", "[abcdef] GET /api/v1/sample-error: aborted a gzipped response: write tcp peer: write: broken pipe", false},
		{"server 500", "[abcdef] GET /api/v1/sample -> 500 (4ms) error=\"context canceled\"", true},
		{"server 502", "[abcdef] GET /api/v1/sample -> 502 (4ms) error=\"broken pipe\"", true},
		{"server after disconnect", "[abcdef] GET /api/v1/sample -> 503 (4ms) error=\"use of closed network connection\"", true},
		{"panic", "recovered panic: context canceled", true},
		{"socket protocol error", "websocket read failed: websocket: close 1011 (internal error)", true},
		{"socket close reason", "websocket read failed: received close frame: status = StatusInternalError and reason = \"broken pipe; status = StatusGoingAway\"", true},
		{"socket error with normal text", "websocket read failed: websocket: close 1011 (internal error): status = StatusGoingAway and reason = \"closed\"", true},
		{"socket timeout", "websocket write failed: context deadline exceeded", true},
		{"hub", "hub: write failed: use of closed network connection", true},
		{"bus", "bus: read failed: connection reset by peer", true},
		{"relay", "relay dial failed: context canceled", true},
		{"relay embeds status", "relay failed: backend replied -> 499 (4ms)", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsErrorLine("2026/11/06 09:00:00 " + tc.line); got != tc.want {
				t.Errorf("IsErrorLine(%q) = %t, want %t", tc.line, got, tc.want)
			}
		})
	}
}

// A line that states its level is judged by it; one without a level by its words, where a count of zero is no
// failure but any other count is. The lines are as Persona's programs write them.
func TestIsErrorLineLevelsAndCounts(t *testing.T) {
	for _, tc := range []struct {
		name string
		line string
		want bool
	}{
		// a count of zero (the knowledge base's lane summary as it was written, with a component name first)
		{"zero failed", "assistant: 2026/12/18 19:15:10 kb: archive lane: 1m32s, 4 model call(s), 0 failed, 0 put off", false},
		{"zero failed field", "2026/12/18 19:15:10 sync: done items=4 failed=0", false},
		{"zero errors", "2026/12/18 19:15:10 import: 12 rows, 0 errors", false},
		{"a count above zero", "assistant: 2026/12/18 19:15:10 kb: archive lane: 1m32s, 4 model call(s), 2 failed, 0 put off", true},
		{"ten is no zero", "2026/12/18 19:15:10 import: 12 rows, 10 failed", true},
		{"zero and another count", "2026/12/18 19:15:10 sync: 0 failed, then 3 failed retries", true},
		{"a count field above zero", "2026/12/18 19:15:10 sync: done items=4 failed=10", true},
		// real failures that carry a count (meetingbot/card.go, reports.go)
		{"retry failed", "2026/12/18 19:15:10 meetingbot: final minutes card retry 2 failed recording=r1 version=3: context deadline exceeded", true},
		{"failed sends", "2026/12/18 19:15:10 bots: report: giving up task t1 after 4 failed sends", true},
		// a stated level
		{"info", "assistant: 2026/12/18 19:15:10 INFO kb: archive lane: 1m32s, 4 model call(s), 2 failed, 0 put off", false},
		{"info after a slot", "[slot a] 2026/12/18 19:26:00 INFO tls: 51 failed handshakes since 19:21:00 (scanners, or a client with an old pin)", false},
		{"info recovery", "assistant: 2026/12/18 19:15:10 INFO kb: search index: updating again after 3 failed run(s)", false},
		{"slog warning", "2026/12/18 19:15:10 WARN prfacts: github actions workflow lookup failed; keeping cancelled check runs as failures", false},
		{"warning word", "2026/12/18 19:15:10 WARNING: session list publish blocked for x: hub cache may lag", false},
		{"slog error", "2026/12/18 19:15:10 ERROR could not revoke closed task grants", true},
		{"error after a component", "devices: 2026/12/18 19:15:10 ERROR [<machine>] link lost", true},
		{"logfmt error", `time=2026-12-18T19:15:10Z level=error msg="sync stopped"`, true},
		{"logfmt info", `time=2026-12-18T19:15:10Z level=info msg="sync failed once, retried"`, false},
		{"no level word", "2026/12/18 19:15:10 INFORMATION failed to load", true},
		// an extension program's own level word, and the hub's totals at INFO
		{"extension warning", "assistant: 2026/12/19 01:56:04 plugin chat-bridge: warn session refresh failed account=primary kind=unauthorized", false},
		{"extension info", "assistant: 2026/12/19 01:56:04 plugin some-ext: info fetch failed once, retried", false},
		{"extension error", "assistant: 2026/12/19 01:56:04 plugin some-ext: error session refresh failed", true},
		{"host note on an extension", "assistant: 2026/12/19 01:56:04 plugin some-ext: exited with status 1, failed to start", true},
		{"traffic totals", "[slot a] 2026/12/19 03:52:33 INFO traffic minute=2026-12-19T03:52:00Z platform=ios event=websocket_close action=error status=0 count=1", false},
		{"bus totals", "[slot a] 2026/12/19 03:52:33 INFO bus traffic minute=2026-12-19T03:52:00Z manager=\"m\" direction=in method=\"x:error\" count=1", false},
		// the hub slot's requests, by their status
		{"slot 4xx", `[slot b] 2026/12/18 19:13:36 [bc110a64] GET /api/v1/sample -> 404 (4ms) client="web/1" error="not found"`, false},
		{"slot 5xx", `[slot b] 2026/12/18 19:13:36 [bc110a64] POST /api/v1/sample -> 503 (4ms) code=assistant_offline`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsErrorLine(tc.line); got != tc.want {
				t.Errorf("IsErrorLine(%q) = %t, want %t", tc.line, got, tc.want)
			}
		})
	}
}

// A stated level is only a line's own level field, and a zero count only the integer 0 on its own: text that merely
// contains "level=info" or a fraction of failures does not hide a real error line.
func TestIsErrorLineFieldsAreExact(t *testing.T) {
	for _, tc := range []struct {
		name string
		line string
		want bool
	}{
		{"level in a quoted reason", `2026/12/18 19:15:10 websocket read failed: received close frame: status = StatusInternalError and reason = "x level=info"`, true},
		{"level in another field", `2026/12/18 19:15:10 sync stopped: reason="retry level=info" failed`, true},
		{"level not the first field", `msg="sync failed" level=info`, true},
		{"level first", `level=info msg="sync failed once, retried"`, false},
		{"level after the time", `time=2026-12-18T19:15:10Z level=warn msg="sync failed once"`, false},
		{"error=0", "2026/12/18 19:15:10 sync: done items=4 error=0", false},
		{"failure=0", "2026/12/18 19:15:10 sync: done items=4 failure=0", false},
		{"errors=0 and failures=0", "2026/12/18 19:15:10 sync: done items=4 errors=0, failures=0", false},
		{"failed=0.5", "2026/12/18 19:15:10 sync: failed=0.5 of the batches", true},
		{"failed=0.05", "2026/12/18 19:15:10 sync: failed=0.05 of the batches", true},
		{"failed=0.0", "2026/12/18 19:15:10 sync: failed=0.0", true},
		{"error=0x1f", "2026/12/18 19:15:10 driver: error=0x1f", true},
		{"one point zero failed", "2026/12/18 19:15:10 import: 12 rows, 1.0 failed", true},
		{"zero fields side by side", "2026/12/18 19:15:10 sync: failed=0 error=0", false},
		{"zero fields with a comma", "2026/12/18 19:15:10 sync: done error=0,failure=0", false},
		{"three zero fields", "2026/12/18 19:15:10 sync: failed=0 error=0 failure=0", false},
		{"zero counts side by side", "2026/12/18 19:15:10 sync: 0 failed, 0 errors", false},
		{"a zero field then a real one", "2026/12/18 19:15:10 sync: failed=0 error=3", true},
		{"a zero field then a failure", "2026/12/18 19:15:10 sync: error=0 failure in step 2", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsErrorLine(tc.line); got != tc.want {
				t.Errorf("IsErrorLine(%q) = %t, want %t", tc.line, got, tc.want)
			}
		})
	}
}

// A report's message loses its logger's time stamp and a bracketed process tag before it, and keeps a component name.
func TestLineMessageWithoutPrefixAndTime(t *testing.T) {
	for line, want := range map[string]string{
		"2026/12/18 19:15:10 hub: x failed":                                 "hub: x failed",
		"2026/12/18 19:15:10.123456 hub: x failed":                          "hub: x failed",
		"[slot a] 2026/12/18 19:26:00 relay failed":                         "relay failed",
		"assistant: 2026/12/18 19:15:10 kb: lane failed":                    "assistant: kb: lane failed",
		"devices: 2026/12/18 19:18:43 [m] 2026/12/18 19:18:43 node: failed": "devices: [m] 2026/12/18 19:18:43 node: failed",
		"node: failed at 2026/12/18 19:18:43 ":                              "node: failed at 2026/12/18 19:18:43",
	} {
		if got := (Build{Source: wire.ErrorSourceHub}).Line(line).Message; got != want {
			t.Errorf("Line(%q).Message = %q, want %q", line, got, want)
		}
	}
}

func TestTee(t *testing.T) {
	var buf bytes.Buffer
	var mu sync.Mutex
	var got []wire.ErrorReport
	on := false
	tee := &Tee{W: &buf, Build: Build{Source: "hub", Release: "v1"}, On: func() bool { return on },
		Sink: func(r wire.ErrorReport) { mu.Lock(); got = append(got, r); mu.Unlock() }}
	_, _ = tee.Write([]byte("2026/11/06 09:00:00 inbox: round failed: x\n"))
	on = true
	_, _ = tee.Write([]byte("2026/11/06 09:00:00 all good\n2026/11/06 09:00:01 [17387d82] GET /api/v1/x -> 502 (3ms)\n"))
	_, _ = tee.Write([]byte("2026/11/06 09:00:02 mail: sync error: "))
	_, _ = tee.Write([]byte("refused\n"))
	_, _ = tee.Write([]byte(Reported + " handler GET /x: panic\nstack error\n"))
	if !strings.Contains(buf.String(), "all good") || !strings.Contains(buf.String(), "round failed") {
		t.Fatal("every line goes on")
	}
	if len(got) != 2 || got[0].Message != "GET /api/v1/x -> 502" || got[1].Message != "mail: sync error: refused" ||
		got[0].Tags["request_id"] != "17387d82" || got[0].Tags["duration"] != "3ms" || got[0].Kind != "log" || got[0].Release != "v1" {
		t.Fatalf("only error lines while on, without the time, the request's id and duration in tags; a reported write skipped: %+v", got)
	}
}

// Seen counts every error line, a line written in parts once, and a reported write once, whether or not reports
// are taken; it builds no report of its own.
func TestTeeSeen(t *testing.T) {
	var buf bytes.Buffer
	seen, reports := 0, 0
	on := false
	tee := &Tee{W: &buf, On: func() bool { return on }, Sink: func(wire.ErrorReport) { reports++ }, Seen: func(string) { seen++ }}
	_, _ = tee.Write([]byte("2026/11/06 09:00:00 inbox: round failed: x\n2026/11/06 09:00:00 all good\n"))
	_, _ = tee.Write([]byte("2026/11/06 09:00:02 mail: sync error: "))
	_, _ = tee.Write([]byte("refused\n"))
	_, _ = tee.Write([]byte(Reported + " handler GET /x: panic\nstack error\n"))
	if seen != 3 || reports != 0 {
		t.Fatalf("off: seen %d, reports %d", seen, reports)
	}
	on = true
	_, _ = tee.Write([]byte("2026/11/06 09:00:03 relay: dial failed\n"))
	if seen != 4 || reports != 1 {
		t.Fatalf("on: seen %d, reports %d", seen, reports)
	}
	// Neither taken nor counted: nothing is kept of a line in parts.
	quiet := &Tee{W: &buf}
	_, _ = quiet.Write([]byte("2026/11/06 09:00:04 x error"))
	if len(quiet.part) != 0 {
		t.Fatalf("kept %q", quiet.part)
	}
}

//go:noinline
func nilDerefHere(p *int) int {
	return *p
}

func TestGatePruneTeePartialAndRuntimePanicFrames(t *testing.T) {
	t.Run("gate_prune_preserves_pending_folded_counts", func(t *testing.T) {
		now := time.Date(2026, 11, 6, 9, 0, 0, 0, time.UTC)
		g := NewGate(func() time.Time { return now })
		mk := func(id, fp string) *wire.ErrorReport {
			return &wire.ErrorReport{ID: id, Fingerprint: fp, Count: 1}
		}

		// Problem 1: admitted after folding one occurrence, then returned via Unsent (folded = 2).
		if !g.Admit(mk("u0", "F-unsent"), "d1") || g.Admit(mk("u1", "F-unsent"), "d1") {
			t.Fatal("setup F-unsent")
		}
		now = now.Add(FoldWindow)
		u2 := mk("u2", "F-unsent")
		if !g.Admit(u2, "d1") || u2.Count != 2 {
			t.Fatalf("u2 count = %d, want 2", u2.Count)
		}
		g.Unsent(u2)

		// Problem 2: rate-limited after its FoldWindow elapsed (folded = 1, now.Sub(sent) >= FoldWindow).
		if !g.Admit(mk("r0", "F-ratelimited"), "d2") {
			t.Fatal("setup F-ratelimited")
		}
		now = now.Add(FoldWindow)
		for i := range DeviceRate {
			if !g.Admit(mk(fmt.Sprintf("fill-rate-%d", i), fmt.Sprintf("FR-%d", i)), "d2") {
				t.Fatalf("fill device rate %d", i)
			}
		}
		if g.Admit(mk("r1", "F-ratelimited"), "d2") {
			t.Fatal("expected r1 to be rate-limited")
		}

		// Admit more than idsMost distinct fingerprints across minutes so g.folds exceeds idsMost
		// and runs its prune pass after those filler folds expire.
		seq := 0
		for seq < idsMost+5 {
			now = now.Add(time.Minute)
			batch := min(TotalRate-10, idsMost+5-seq)
			for j := range batch {
				id := fmt.Sprintf("bulk-%d", seq)
				fp := fmt.Sprintf("FP-bulk-%d", seq)
				sender := fmt.Sprintf("dev-%d", j/10)
				if !g.Admit(mk(id, fp), sender) {
					t.Fatalf("bulk admit %d failed", seq)
				}
				seq++
			}
		}
		now = now.Add(FoldWindow + time.Minute)
		if !g.Admit(mk("trigger-prune", "FP-trigger"), "hub") {
			t.Fatal("trigger prune admit failed")
		}

		u3 := mk("u3", "F-unsent")
		if !g.Admit(u3, "d1") || u3.Count != 3 {
			t.Fatalf("Unsent folded count lost during prune: Count=%d, want 3", u3.Count)
		}
		r2 := mk("r2", "F-ratelimited")
		if !g.Admit(r2, "d2") || r2.Count != 2 {
			t.Fatalf("rate-limited folded count lost during prune: Count=%d, want 2", r2.Count)
		}
	})

	t.Run("tee_preserves_partial_line_and_skips_split_reported", func(t *testing.T) {
		var buf bytes.Buffer
		var got []wire.ErrorReport
		seen := 0
		tee := &Tee{
			W:     &buf,
			Build: Build{Source: "hub", Release: "v1"},
			On:    func() bool { return true },
			Sink:  func(r wire.ErrorReport) { got = append(got, r) },
			Seen:  func(string) { seen++ },
		}

		// Start a partial error line, interleave a self-contained Reported write, then complete the partial line.
		_, _ = tee.Write([]byte("2026/11/06 09:00:02 mail: sync error: "))
		_, _ = tee.Write([]byte(Reported + " handler GET /x: panic\nstack error\n"))
		_, _ = tee.Write([]byte("refused\n"))

		if len(got) != 1 || got[0].Message != "mail: sync error: refused" {
			t.Fatalf("partial error line lost across Reported write: got=%+v", got)
		}
		if seen != 2 {
			t.Fatalf("seen = %d, want 2 (1 Reported write + 1 completed error line)", seen)
		}

		// A single Reported line split across two writes must count in Seen once and never emit a report.
		_, _ = tee.Write([]byte("2026/11/06 09:00:03 [rep"))
		_, _ = tee.Write([]byte("orted] handler GET /y: panic\n"))
		if len(got) != 1 {
			t.Fatalf("split Reported line emitted duplicate report: got=%+v", got)
		}
		if seen != 3 {
			t.Fatalf("seen after split Reported line = %d, want 3", seen)
		}
	})

	t.Run("goframes_strips_runtime_panic_dispatch_frames", func(t *testing.T) {
		var frames []wire.ErrorFrame
		func() {
			defer func() {
				_ = recover()
				frames = GoFrames(debug.Stack())
			}()
			_ = nilDerefHere(nil)
		}()
		if len(frames) == 0 {
			t.Fatal("no frames from nil deref panic")
		}
		if last := frames[len(frames)-1]; last.Function != "nilDerefHere" || !last.InApp {
			t.Fatalf("innermost nil-deref panic frame = %+v, want nilDerefHere (all=%+v)", last, frames)
		}

		syntheticNilStack := []byte(strings.Join([]string{
			"goroutine 19 [running]:",
			"runtime/debug.Stack()",
			"\t/usr/local/go/src/runtime/debug/stack.go:26 +0x5e",
			"github.com/nwverse/persona/server/internal/hub.recoverHandler.func1()",
			"\t/work/server/internal/hub/http.go:88 +0x44",
			"panic({0x102a3b4c0?, 0x104001020?})",
			"\t/usr/local/go/src/runtime/panic.go:785 +0x132",
			"runtime.panicmem()",
			"\t/usr/local/go/src/runtime/panic.go:262 +0x30",
			"runtime.sigpanic()",
			"\t/usr/local/go/src/runtime/signal_unix.go:917 +0x359",
			"github.com/nwverse/persona/server/internal/errreport.nilCrash(0x0)",
			"\t/work/server/internal/errreport/server.go:42 +0x1c",
		}, "\n") + "\n")
		nilFrames := GoFrames(syntheticNilStack)
		if len(nilFrames) != 1 || nilFrames[0].Function != "nilCrash" || !nilFrames[0].InApp {
			t.Fatalf("synthetic nil-panic frames = %+v, want [nilCrash]", nilFrames)
		}

		syntheticBoundsStack := []byte(strings.Join([]string{
			"goroutine 19 [running]:",
			"runtime/debug.Stack()",
			"\t/usr/local/go/src/runtime/debug/stack.go:26 +0x5e",
			"github.com/nwverse/persona/server/internal/hub.recoverHandler.func1()",
			"\t/work/server/internal/hub/http.go:88 +0x44",
			"panic({0x102a3b4c0?, 0x104001020?})",
			"\t/usr/local/go/src/runtime/panic.go:785 +0x132",
			"runtime.goPanicIndex(0x3, 0x1)",
			"\t/usr/local/go/src/runtime/panic.go:115 +0x74",
			"github.com/nwverse/persona/server/internal/errreport.indexCrash()",
			"\t/work/server/internal/errreport/server.go:42 +0x1c",
		}, "\n") + "\n")
		idxFrames := GoFrames(syntheticBoundsStack)
		if len(idxFrames) != 1 || idxFrames[0].Function != "indexCrash" || !idxFrames[0].InApp {
			t.Fatalf("synthetic bounds-panic frames = %+v, want [indexCrash]", idxFrames)
		}
	})
}

// An observer gets every message any Tee writes, its time stamp cut off, whether or not reports are taken; of a
// Reported write only the first line (a stack's paths stay out). Once stopped it gets nothing.
func TestObserveLines(t *testing.T) {
	var got []string
	ObserveLines(func(message string) { got = append(got, message) })
	defer ObserveLines(nil)
	tee := &Tee{W: &bytes.Buffer{}}
	fmt.Fprint(tee, "2026/12/18 10:00:00 hub: one\n2026/12/18 10:00:00 hub: two failed\n2026/12/18 10:00:00 hub: th")
	fmt.Fprint(tee, "ree\n")
	fmt.Fprintf(tee, "2026/12/18 10:00:00 %s handler GET /x: boom\ngoroutine 1 [running]:\n", Reported)
	fmt.Fprint(tee, "[slot a] 2026/12/18 10:00:00 traffic minute=2026-12-18T10:00:00Z count=1\n")
	ObserveLines(nil)
	fmt.Fprint(tee, "2026/12/18 10:00:00 hub: four\n")
	want := []string{"hub: one", "hub: two failed", "hub: three", Reported + " handler GET /x: boom",
		"traffic minute=2026-12-18T10:00:00Z count=1"}
	if !slices.Equal(got, want) {
		t.Errorf("observed %q, want %q", got, want)
	}
}

// Stderr writes to os.Stderr as it is when written to, so replacing os.Stderr later still catches the lines.
func TestStderrFollowsOsStderr(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = w
	_, _ = fmt.Fprint(Stderr, "node: hello\n")
	os.Stderr = saved
	_ = w.Close()
	got, _ := io.ReadAll(r)
	if string(got) != "node: hello\n" {
		t.Errorf("os.Stderr got %q", got)
	}
}

func TestScrubIPv6EmbeddedIPv4AndLeadingDoubleColon(t *testing.T) {
	s := NewScrubber()
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "nat64_bracketed_with_port",
			in:   "dial tcp [64:ff9b::198.51.100.20]:443: i/o timeout",
			want: "dial tcp <ip>:443: i/o timeout",
		},
		{
			name: "nat64_unbracketed",
			in:   "dial tcp 64:ff9b::198.51.100.20: i/o timeout",
			want: "dial tcp <ip>: i/o timeout",
		},
		{
			name: "compressed_ipv4_embedded_bracketed",
			in:   "connect [2001:db8::192.0.2.5]:8443 failed",
			want: "connect <ip>:8443 failed",
		},
		{
			name: "full_six_group_ipv4_embedded",
			in:   "peer 2001:db8:0:0:0:ffff:198.51.100.20 refused",
			want: "peer <ip> refused",
		},
		{
			name: "ipv4_translated_leading_double_colon",
			in:   "dial [::ffff:0:198.51.100.20]:443 failed",
			want: "dial <ip>:443 failed",
		},
		{
			name: "ipv4_compatible_leading_double_colon",
			in:   "peer ::198.51.100.20 refused",
			want: "peer <ip> refused",
		},
		{
			name: "ipv4_embedded_leading_double_colon_after_word_chars",
			in:   "host::ffff:1.2.3.4 x::ffff:0:1.2.3.4 x::198.51.100.20",
			want: "host<ip> x<ip> x<ip>",
		},
		{
			name: "leading_double_colon_bracketed_with_port",
			in:   "dial tcp [::2001:db8:1]:443: connection refused",
			want: "dial tcp <ip>:443: connection refused",
		},
		{
			name: "leading_double_colon_unbracketed",
			in:   "peer ::2001:db8:1 refused",
			want: "peer <ip> refused",
		},
		{
			name: "unspecified_bracketed_with_port",
			in:   "listen tcp [::]:5180: address already in use",
			want: "listen tcp <ip>:5180: address already in use",
		},
		{
			name: "loopback_unbracketed",
			in:   "dial tcp ::1: connection refused and peer=::1 failed",
			want: "dial tcp <ip>: connection refused and peer=<ip> failed",
		},
		{
			name: "cpp_and_rust_scopes_untouched",
			in:   "std::bad_alloc in foo::dead:beef and foo::1 via ::std::io ::cafe at 12:30:45",
			want: "std::bad_alloc in foo::dead:beef and foo::1 via ::std::io ::cafe at 12:30:45",
		},
		{
			name: "surrounding_brackets_preserved",
			in:   "[note 2001:db8::1]",
			want: "[note <ip>]",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := s.Text(tc.in); got != tc.want {
				t.Errorf("Text(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestScrubHostnameFirstLabelGenericAndRuneMinimum(t *testing.T) {
	s := NewScrubber("iPhone.local", "iPad.lan", "\u2603.local", "åä.local", "åäö.local")
	cases := []struct {
		in   string
		want string
	}{
		{"crash on iPhone and iPad", "crash on iPhone and iPad"},
		{"peer iPhone.local and iPad.lan", "peer <machine> and <machine>"},
		{"\u2603 and åä stayed", "\u2603 and åä stayed"},
		{"host \u2603.local and åä.local", "host <machine> and <machine>"},
		{"host åäö.local and åäö", "host <machine> and <machine>"},
	}
	for _, tc := range cases {
		if got := s.Text(tc.in); got != tc.want {
			t.Errorf("Text(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
