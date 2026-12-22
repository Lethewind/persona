package machinecards

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func machineIDs(ms []proto.Machine) []string {
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.ID)
	}
	return out
}

func TestDedupeByUID(t *testing.T) {
	canonical := proto.Machine{ID: "mini3", Name: "MacMiniWork3", Manager: "assistant", MachineUID: "uid-same"}
	legacyAlias := proto.Machine{ID: "MacMiniWork1", Name: "MacMiniWork3", Manager: "assistant", MachineUID: "uid-same"}
	oldMini1 := proto.Machine{ID: "mini1", Name: "MacMiniWork1", Manager: "assistant", MachineUID: "uid-old-mini1"}
	win := proto.Machine{ID: "win", Name: "Windows", Manager: "m-2cdda6", MachineUID: "uid-win"}
	otherManagerSameUID := proto.Machine{ID: "dup-other-mgr", Manager: "other-manager", MachineUID: "uid-same"}
	noUID := proto.Machine{ID: "unreported", Manager: "assistant"}

	got := DedupeByUID([]proto.Machine{canonical, legacyAlias, oldMini1, win, otherManagerSameUID, noUID})
	want := []string{"mini3", "mini1", "win", "dup-other-mgr", "unreported"}
	if ids := machineIDs(got); len(ids) != len(want) {
		t.Fatalf("got %v, want %v", ids, want)
	} else {
		for i := range want {
			if ids[i] != want[i] {
				t.Fatalf("order/ids = %v, want %v", ids, want)
			}
		}
	}
}

func TestDedupeByUIDKeepsFirst(t *testing.T) {
	first := proto.Machine{ID: "first", Manager: "assistant", MachineUID: "uid"}
	second := proto.Machine{ID: "second", Manager: "assistant", MachineUID: "uid"}
	got := DedupeByUID([]proto.Machine{first, second})
	if ids := machineIDs(got); len(ids) != 1 || ids[0] != "first" {
		t.Fatalf("got %v, want only [first]", ids)
	}
}

func TestRedactProxyDropsOnlyThePassword(t *testing.T) {
	for raw, want := range map[string]string{
		"http://me:s3cret@proxy.example:8080": "http://me@proxy.example:8080",
		"socks5://proxy.example:1080":         "socks5://proxy.example:1080",
		"":                                    "",
		"%zz":                                 "%zz",
	} {
		if got := RedactProxy(raw); got != want || strings.Contains(got, "s3cret") {
			t.Fatalf("RedactProxy(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestRedactProxySpecialCharsInPasswordNeverLeak(t *testing.T) {
	cases := []struct {
		name   string
		raw    string
		want   string
		secret string
	}{
		{
			name:   "percent_in_password",
			raw:    "socks5://alice:100%s3cret@proxy.example:1080",
			want:   "socks5://alice@proxy.example:1080",
			secret: "s3cret",
		},
		{
			name:   "hash_in_password",
			raw:    "socks5://alice:p#s3cret@proxy.example:1080",
			want:   "socks5://alice@proxy.example:1080",
			secret: "s3cret",
		},
		{
			name:   "question_mark_in_password",
			raw:    "socks5://alice:p?s3cret@proxy.example:1080",
			want:   "socks5://alice@proxy.example:1080",
			secret: "s3cret",
		},
		{
			name:   "slash_in_password",
			raw:    "socks5://alice:1234/s3cret@proxy.example:1080",
			want:   "socks5://alice@proxy.example:1080",
			secret: "s3cret",
		},
		{
			name:   "at_sign_in_password",
			raw:    "socks5h://alice:p@s3cret@proxy.example:1080",
			want:   "socks5h://alice@proxy.example:1080",
			secret: "s3cret",
		},
		{
			name:   "bracket_in_password",
			raw:    "socks5://alice:bad[s3cret@proxy.example:1080",
			want:   "socks5://alice@proxy.example:1080",
			secret: "s3cret",
		},
		{
			name:   "empty_user_with_percent_password",
			raw:    "socks5://:100%s3cret@proxy.example:1080",
			want:   "socks5://proxy.example:1080",
			secret: "s3cret",
		},
		{
			name:   "schemeless_credentials_with_percent",
			raw:    "alice:100%s3cret@proxy.example:1080",
			want:   "alice@proxy.example:1080",
			secret: "s3cret",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactProxy(tc.raw)
			if strings.Contains(got, tc.secret) {
				t.Fatalf("RedactProxy(%q) = %q leaked secret %q", tc.raw, got, tc.secret)
			}
			if got != tc.want {
				t.Fatalf("RedactProxy(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}
