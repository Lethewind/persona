package main

import (
	"strings"
	"testing"
)

func TestSteamProfileIDNormalization(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"SteamID64", "  " + fixtureID + "\n", fixtureID},
		{"plain vanity", "  Mixed_Case-1  ", "Mixed_Case-1"},
		{"32-character vanity", strings.Repeat("a", 32), strings.Repeat("a", 32)},
		{"profiles URL", "https://steamcommunity.com/profiles/" + fixtureID, fixtureID},
		{"profiles URL with suffix", "http://www.steamcommunity.com/profiles/" + fixtureID + "/home/?tab=all#games", fixtureID},
		{"schemeless profiles URL", "steamcommunity.com/profiles/" + fixtureID + "/games?ref=https://example.com", fixtureID},
		{"vanity URL", "https://steamcommunity.com/id/" + fixtureVanity + "?tab=all", fixtureVanity},
		{"schemeless vanity URL", "www.SteamCommunity.com/id/" + fixtureVanity + "/games/#recent", fixtureVanity},
		{"numeric vanity URL", "https://steamcommunity.com/id/" + fixtureID, fixtureID},
		{"short numeric vanity URL", "https://steamcommunity.com/id/123", "123"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, issue := (config{SteamID: tc.input}).normalized("synthetic-key")
			if issue != "" || c.SteamID != tc.want {
				t.Fatalf("normalized ID = %q, issue = %q, want %q", c.SteamID, issue, tc.want)
			}
		})
	}
	for _, input := range []string{
		"00000000000000000", "1234567890", "76561197960265728", fixtureID + "0", strings.Repeat("a", 33), "vanity.name",
		"https://example.com/id/valid", "steamcommunity.com.example.com/profiles/" + fixtureID,
		"https://steamcommunity.com@example.com/id/valid", "https://other@steamcommunity.com/id/valid",
		"ftp://steamcommunity.com/id/valid", "https:/steamcommunity.com/id/valid", "https://steamcommunity.com:443/id/valid",
		"https://steamcommunity.com/app/123", "https://steamcommunity.com/ID/valid", "steamcommunity.com/id/",
		"https://steamcommunity.com/profiles/vanity", "https://steamcommunity.com/profiles/123",
		"https://steamcommunity.com/id/bad name", "https://steamcommunity.com/id/" + strings.Repeat("a", 33),
		"https://steamcommunity.com/id/name%2Fgames", "https://steamcommunity.com/id/name/%2e%2e/other",
		"https://steamcommunity.com/id/name?bad=%ZZ", "steamcommunity.com\\id\\valid",
	} {
		if _, issue := (config{SteamID: input}).normalized("synthetic-key"); issue != problemInvalidID {
			t.Errorf("invalid input %q returned %q, want %q", input, issue, problemInvalidID)
		}
	}
	if _, issue := (config{SteamID: " \t "}).normalized(""); issue != problemSetup {
		t.Errorf("blank ID returned %q, want %q", issue, problemSetup)
	}
}
