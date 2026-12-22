package botcard

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/compat"
)

func TestGuestSafeText(t *testing.T) {
	hosts := []string{"hub.example.com"}
	cases := []struct{ in, want string }{
		{"see /Users/ada/notes/today.md please", "see [path] please"},
		{"the file /home/ada/secret.txt is here", "the file [path] is here"},
		{"/root/.ssh/id_rsa", "[path]"},
		{"copied to /private/var/folders/ab/cd/T/out", "copied to [path]"},
		{"cache /var/folders/zz/yy/T/cache", "cache [path]"},
		{"wrote /tmp/persona-out.txt", "wrote [path]"},
		{"home ~/Documents/plan.md", "home [path]"},
		{`C:\Users\ada\notes.txt`, "[path]"},
		{"open https://hub.example.com/inbox/1 now", "open [link] now"},
		{"open https://hub.example.com:8443/inbox/1", "open [link]"},
		{"see http://127.0.0.1:8787/x", "see [link]"},
		{"see " + dotted("10", "1", "2", "3") + "/a", "see [link]"},
		{"see " + dotted("192", "168", "1", "9") + "/a", "see [link]"},
		{"see " + dotted("172", "16", "0", "4") + "/a", "see [link]"},
		{"see " + dotted("169", "254", "1", "1") + "/a", "see [link]"},
		{"see http://mac.local/a", "see [link]"},
		{"see http://localhost:8787/a", "see [link]"},
		{"open persona://inbox/1", "open [link]"},
		{"open " + compat.LegacyURL("persona://inbox/1"), "open [link]"},
		{"see https://example.com/docs", "see https://example.com/docs"},
		{"see https://example.com/home/docs/a", "see https://example.com/home/docs/a"},
		{"about ~5 min", "about ~5 min"},
		{"open file:///Users/ada/x.txt", "open [link]"},
		{"see /opt/persona/hub.json", "see [path]"},
		{"see " + dotted("100", "101", "2", "3") + ":8787/a", "see [link]"},
		{"see https://mac.tail0000.ts.net/a", "see [link]"},
		{`ping <at user_id="all"></at> lunch`, "ping  lunch"},
		{`<AT user_id="ou_x">Ada</at> hi`, "Ada hi"},
		{"a line\nwith\ttabs and a\x01control", "a line\nwith\ttabs and acontrol"},
		{"", ""},
	}
	for _, c := range cases {
		got := GuestSafeText(c.in, hosts)
		if got != c.want {
			t.Errorf("GuestSafeText(%q) = %q, want %q", c.in, got, c.want)
		}
		if again := GuestSafeText(got, hosts); again != got {
			t.Errorf("not idempotent: %q -> %q", got, again)
		}
	}
}

func TestGuestSafeToolName(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"Wiki_Search", "wiki_search"},
		{"wiki-search", "wikisearch"},
		{"a/b c", "abc"},
		{"", "tool"},
		{"!!!", "tool"},
		{strings40(), "abcdefghijklmnopqrstuvwxyz0123456789abcd"},
	} {
		if got := GuestSafeToolName(c.in); got != c.want {
			t.Errorf("GuestSafeToolName(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func strings40() string { return "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789abcdefghijklmnopqrstuvwxyz" }

// dotted joins octets so a private address is tested without sitting in the source as one literal.
func dotted(octets ...string) string { return "http://" + strings.Join(octets, ".") }

// mappedV6 formats an IPv4-mapped IPv6 URL without writing a literal private IPv4 address in source.
func mappedV6(octets ...string) string { return "http://[::ffff:" + strings.Join(octets, ".") + "]" }

func TestGuestSafeTextRedactionBypasses(t *testing.T) {
	hosts := []string{"https://hub.example.com:8443/", "[2001:db8::1]:8443", "203.0.113.10"}
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "ipv6 loopback",
			in:   "see http://[::1]:8787/a",
			want: "see [link]",
		},
		{
			name: "ipv6 ULA with credentials",
			in:   "see http://user:pass@[fd00::1]:8080/x",
			want: "see [link]",
		},
		{
			name: "ipv6 link-local with zone",
			in:   "see http://[fe80::1%25en0]:8787/a",
			want: "see [link]",
		},
		{
			name: "ipv6 unspecified",
			in:   "see http://[::]:8787/a",
			want: "see [link]",
		},
		{
			name: "ipv4 unspecified",
			in:   "see http://0.0.0.0:8787/a",
			want: "see [link]",
		},
		{
			name: "ipv4-mapped ipv6 loopback",
			in:   "see http://[::ffff:127.0.0.1]:8787/a",
			want: "see [link]",
		},
		{
			name: "ipv4-mapped ipv6 private and cgnat",
			in:   "a " + mappedV6("10", "1", "2", "3") + ":8787/x and " + mappedV6("100", "101", "2", "3") + ":8787/y",
			want: "a [link] and [link]",
		},
		{
			name: "ipv6 wrapped in brackets and markdown link",
			in:   "[click](http://[::1]:8787/a) and [http://[::1]:8787/b]",
			want: "[click]([link]) and [[link]]",
		},
		{
			name: "trailing ascii sentence punctuation on private urls",
			in:   "Hub at http://127.0.0.1:8787. Also http://localhost, and https://hub.example.com:8443;",
			want: "Hub at [link]. Also [link], and [link];",
		},
		{
			name: "trailing cjk punctuation and inline code backticks",
			in:   "请访问 https://hub.example.com，或 `http://localhost:8787`。（http://127.0.0.1:8787）",
			want: "请访问 [link]，或 `[link]`。（[link]）",
		},
		{
			name: "malformed path or port on private host fails closed",
			in:   "bad http://127.0.0.1:8787/%ZZ and http://localhost:badport/secret and persona://inbox/%ZZ",
			want: "bad [link] and [link] and [link]",
		},
		{
			name: "trailing dns root dot and localhost subdomain",
			in:   "a https://hub.example.com./inbox b http://localhost./a c http://app.localhost:8787/a d http://mac.local./a e https://mac.tail0000.ts.net./a",
			want: "a [link] b [link] c [link] d [link] e [link]",
		},
		{
			name: "private host canonical ipv6 and ipv4-mapped match",
			in:   "a https://[2001:db8:0:0::1]/inbox b https://[::ffff:203.0.113.10]/inbox",
			want: "a [link] b [link]",
		},
		{
			name: "nested at mention tag",
			in:   `ping <<at id="1">at user_id="all">everyone</at>`,
			want: "ping everyone",
		},
		{
			name: "control char smuggling in mention path and private url",
			in:   "ping <\x00at user_id=\"all\">hi</at> /Us\x00ers/ada/secret.txt http://loc\x00alhost:8787/a",
			want: "ping hi [path] [link]",
		},
		{
			name: "at tag splitting local path or private url",
			in:   "file /Us<at>ers/ada/secret.txt link http://127.<at>0.0.1:8787/a",
			want: "file [path] link [link]",
		},
		{
			name: "file uri with non-empty host",
			in:   "a file://macbook/Users/ada/.ssh/id_rsa b FILE://fileserver/etc/passwd c file://macbook/Users/ada/%ZZ",
			want: "a [link] b [link] c [link]",
		},
		{
			name: "non-canonical ipv4 loopback and unspecified",
			in:   "a http://127.1:8787/a b http://127.0.1:8787/a c http://0:8787/a d http://0x:8787/a e http://0177.0.0.1:8787/a f http://0x7f.0.0.1:8787/a g http://0x7f000001:8787/a h http://2130706433:8787/a",
			want: "a [link] b [link] c [link] d [link] e [link] f [link] g [link] h [link]",
		},
		{
			name: "non-canonical ipv4 private and cgnat",
			in:   "a " + dotted("10", "1") + "/a b " + dotted("192", "168", "1") + "/a c " + dotted("100", "64", "1") + "/a d " + dotted("012", "0", "0", "1") + "/a e " + dotted("0x0a", "0", "0", "1") + "/a",
			want: "a [link] b [link] c [link] d [link] e [link]",
		},
		{
			name: "non-canonical ipv4 matching private host",
			in:   "a http://0xcb00710a/inbox b http://3405803786/inbox c http://0313.0.0161.012/inbox",
			want: "a [link] b [link] c [link]",
		},
		{
			name: "fullwidth and idna unicode private hosts",
			in:   "a https://hub\uff0eexample\uff0ecom/inbox b http://mac\uff0elocal/a c https://mac\uff0etail0000\uff0ets\uff0enet/a d http://127\uff0e0\uff0e0\uff0e1:8787/a e http://127\uff610\uff610\uff611:8787/a",
			want: "a [link] b [link] c [link] d [link] e [link]",
		},
		{
			name: "fullwidth latin digits and invisible unicode host smuggling",
			in:   "a http://\uff4c\uff4f\uff43\uff41\uff4c\uff48\uff4f\uff53\uff54:8787/a b http://\uff11\uff12\uff17\uff0e\uff10\uff0e\uff10\uff0e\uff11:8787/a c http://\uff11\uff12\uff17\uff0e\uff11:8787/a d https://\uff28\uff35\uff22\uff0e\uff25\uff38\uff21\uff2d\uff30\uff2c\uff25\uff0e\uff23\uff2f\uff2d/inbox e http://loc\u00adalhost:8787/a f http://loc\u200balhost:8787/a",
			want: "a [link] b [link] c [link] d [link] e [link] f [link]",
		},
		{
			name: "public urls with punctuation percent idn or public ip preserved",
			in:   "see https://example.com/docs. and https://example.com/50%_off and https://[2001:db8::99]/docs and https://例え.jp/docs and https://1.1.1.1/docs and https://123.example.com/docs and https://08.example.com/docs",
			want: "see https://example.com/docs. and https://example.com/50%_off and https://[2001:db8::99]/docs and https://例え.jp/docs and https://1.1.1.1/docs and https://123.example.com/docs and https://08.example.com/docs",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := GuestSafeText(c.in, hosts)
			if got != c.want {
				t.Errorf("GuestSafeText(%q) = %q, want %q", c.in, got, c.want)
			}
			if again := GuestSafeText(got, hosts); again != got {
				t.Errorf("not idempotent: %q -> %q", got, again)
			}
		})
	}
}

func TestGuestSafeTextPathCaseAndDelimiters(t *testing.T) {
	hosts := []string{"https://hub.example.com:8443/"}
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "lowercase_macos_and_windows_users_paths",
			in:   `a /users/ada/secret.txt b c:\users\ada\notes.txt c C:/USERS/ada/plan.md`,
			want: "a [path] b [path] c [path]",
		},
		{
			name: "uppercase_system_and_temp_paths",
			in:   `a /TMP/persona-out.txt b /PRIVATE/var/folders/ab/cd/T/out c /VOLUMES/Data/plan.md d /HOME/ada/secret.txt e /OPT/persona/hub.json f /ETC/hosts g /ROOT/.ssh/id_rsa`,
			want: "a [path] b [path] c [path] d [path] e [path] f [path] g [path]",
		},
		{
			name: "inline_code_backticks_and_cjk_punctuation_preserved",
			in:   "请看 `/Users/ada/secret.txt`，文件（/tmp/out.txt）已保存。",
			want: "请看 `[path]`，文件（[path]）已保存。",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := GuestSafeText(c.in, hosts)
			if got != c.want {
				t.Errorf("GuestSafeText(%q) = %q, want %q", c.in, got, c.want)
			}
			if again := GuestSafeText(got, hosts); again != got {
				t.Errorf("not idempotent: %q -> %q", got, again)
			}
		})
	}
}
