package guestworkspace

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"testing"
)

func TestWorkspacePathScope(t *testing.T) {
	for _, path := range []string{"/outside", "../outside", "src/../../outside", "src/.env", "src/project.key", "src/secret.txt", "config/settings.json", `src\other.go`, "src/./good.go"} {
		t.Run(path, func(t *testing.T) {
			raw := fmt.Sprintf(`{"request_id":"example","resource":"api","path":%q,"first_line":1,"last_line":2}`, path)
			if _, err := Parse(CodeRead, json.RawMessage(raw)); err == nil {
				t.Fatalf("accepted path %q", path)
			}
		})
	}
}

func TestWorkspaceRequestScopes(t *testing.T) {
	valid := json.RawMessage(`{"request_id":"example","resource":"api","path":"src/main.go","first_line":10,"last_line":20}`)
	if _, err := Parse(CodeRead, valid); err != nil {
		t.Fatal(err)
	}
	if _, err := Parse("workspace_write", valid); err == nil {
		t.Fatal("accepted write")
	}
	sql := json.RawMessage(`{"request_id":"example","resource":"metrics","key":"item","start":"2026-01-01T01:00:00Z","end":"2026-01-01T01:05:00Z","sql":"UPDATE slot SET amount=0"}`)
	if _, err := Parse(RDSRead, sql); err == nil {
		t.Fatal("accepted a caller-provided query")
	}
	wide := json.RawMessage(`{"request_id":"example","resource":"metrics","key":"item","start":"2026-01-01T01:00:00Z","end":"2026-01-01T02:00:00Z"}`)
	if _, err := Parse(RDSRead, wide); err == nil {
		t.Fatal("accepted an oversized database window")
	}
}

func TestWorkspaceEvidenceRefusesPrivateAddresses(t *testing.T) {
	privateV4 := netip.AddrFrom4([4]byte{10, 0, 0, 1})
	privateV6 := netip.AddrFrom16([16]byte{0xfc, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1})
	for _, text := range []string{
		"host " + netip.AddrPortFrom(privateV4, 5432).String(),
		"host " + netip.AddrPortFrom(privateV6, 443).String(),
		"host " + netip.AddrFrom4([4]byte{127, 0, 0, 1}).String(),
		"host sample.internal",
	} {
		if !Restricted(text) {
			t.Fatalf("failed to flag %q", text)
		}
	}
	if Restricted("The value is 10.21 and the revision is de12cafe.") {
		t.Fatal("ordinary evidence was rejected")
	}
}

func TestRestrictedFlagsColonAdjacentIPsAndJSONSecrets(t *testing.T) {
	privA := netip.AddrFrom4([4]byte{10, 0, 0, 1}).String()
	privB := netip.AddrFrom4([4]byte{10, 1, 2, 3}).String()
	loopV4 := netip.AddrFrom4([4]byte{127, 0, 0, 1}).String()
	privV6A := netip.AddrFrom16([16]byte{0xfc, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}).String()
	privV6B := netip.AddrFrom16([16]byte{0xfd, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}).String()
	loopV6 := netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}).String()

	restrictedCases := []struct {
		name string
		text string
	}{
		{name: "ip_prefix_v4", text: "dial failed ip:" + privA},
		{name: "hex_word_prefix_v4_port", text: "upstream db:" + privB + ":5432 unreachable"},
		{name: "word_ending_hex_v4_port", text: "node:" + loopV4 + ":8080 healthcheck failed"},
		{name: "trailing_colon_v4", text: privA + ": connection refused"},
		{name: "trailing_colon_v4_port", text: privA + ":8080: timeout"},
		{name: "trailing_word_v4", text: loopV4 + ":failed to bind"},
		{name: "host_prefix_v6", text: "host:" + privV6A + " rejected"},
		{name: "word_ending_hex_v6", text: "node:" + privV6B + " rejected"},
		{name: "trailing_colon_v6_loopback", text: loopV6 + ": connection refused"},
		{name: "trailing_word_v6_loopback", text: loopV6 + ":err reset"},
		{name: "json_password", text: `{"user":"demo","password":"hunter2"}`},
		{name: "json_access_token", text: `{"access_token": "secret123"}`},
		{name: "json_client_secret", text: `{"client_secret":"topsecret"}`},
		{name: "json_cookie", text: `{"cookie":"session=abc123"}`},
		{name: "escaped_json_password", text: `payload=\"{\"password\":\"hunter2\"}\"`},
	}
	for _, tc := range restrictedCases {
		t.Run("flag_"+tc.name, func(t *testing.T) {
			if !Restricted(tc.text) {
				t.Fatalf("Restricted(%q) = false, want true", tc.text)
			}
		})
	}

	allowedCases := []struct {
		name string
		text string
	}{
		{name: "public_v4_port", text: "endpoint 93.184.216.34:443 responded 200"},
		{name: "public_v6_with_fc00_group", text: "peer 2001:db8:fc00::1 healthy"},
		{name: "public_v6_ending_colon_colon_1", text: "dns 2606:4700::1 ok"},
		{name: "timestamp", text: "recorded at 12:34:56 UTC"},
		{name: "cpp_scope", text: "symbol foo::1 resolved"},
		{name: "oid_five_octets", text: "oid " + privA + ".2 matched"},
	}
	for _, tc := range allowedCases {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			if Restricted(tc.text) {
				t.Fatalf("Restricted(%q) = true, want false", tc.text)
			}
		})
	}
}
