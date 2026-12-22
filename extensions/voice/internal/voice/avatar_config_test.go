package voice

import (
	"encoding/json"
	"slices"
	"testing"
)

// The avatar's settings (#29340): only the form's address with the room's address, key and secret turn it on; a bad
// or partial setting warns once and leaves it off (and its secrets unused), never failing the extension; avatar_id and
// avatar_video drop only themselves.
func TestAvatarConfig(t *testing.T) {
	good := func(c *Config) {
		c.AvatarURL, c.AvatarRoomURL = "https://avatar.example.com/launch", "wss://rooms.example.com"
		c.AvatarRoomAPIKey, c.AvatarRoomAPISecret, c.AvatarKey = "lk-key", "lk-secret", "av-key"
	}
	for _, tc := range []struct {
		name  string
		edit  func(*Config)
		on    bool
		warns []string
	}{
		{"none", func(*Config) {}, false, nil},
		{"good", good, true, nil},
		{"loopback http and ws", func(c *Config) {
			good(c)
			c.AvatarURL, c.AvatarRoomURL = "http://127.0.0.1:8790/launch", "ws://127.0.0.1:7880"
		}, true, nil},
		{"bad url", func(c *Config) { good(c); c.AvatarURL = "ftp://avatar.example.com" }, false, []string{WarnAvatarURL}},
		{"url with userinfo", func(c *Config) { good(c); c.AvatarURL = "https://u:p@avatar.example.com" }, false, []string{WarnAvatarURL}},
		{"url with query", func(c *Config) { good(c); c.AvatarURL = "https://avatar.example.com/?k=v" }, false, []string{WarnAvatarURL}},
		{"unknown dialect", func(c *Config) { good(c); c.AvatarDialect = "acme" }, false, []string{WarnAvatarDialect}},
		{"no room", func(c *Config) { good(c); c.AvatarRoomURL = "" }, false, []string{WarnAvatarKeys}},
		{"no room secret", func(c *Config) { good(c); c.AvatarRoomAPISecret = "" }, false, []string{WarnAvatarKeys}},
		{"room not ws", func(c *Config) { good(c); c.AvatarRoomURL = "https://rooms.example.com" }, false, []string{WarnAvatarRoom}},
		{"bad id", func(c *Config) { good(c); c.AvatarID = "bad id!" }, true, []string{WarnAvatarID}},
		{"bad video", func(c *Config) { good(c); c.AvatarVideo = "4000@25" }, true, []string{WarnAvatarVideo}},
		{"video", func(c *Config) { good(c); c.AvatarVideo = "512@30" }, true, nil},
		{"upper-case schemes", func(c *Config) {
			good(c)
			c.AvatarURL, c.AvatarRoomURL = "HTTPS://avatar.example.com/launch", "WSS://rooms.example.com"
		}, true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Config{Providers: []Provider{{ID: "p", URL: "wss://live.example.com/v1/live", Key: "k"}}}
			tc.edit(&c)
			if err := c.validate(); err != nil {
				t.Fatal(err)
			}
			if c.HasAvatar() != tc.on {
				t.Fatalf("HasAvatar = %v, want %v (warnings %v)", c.HasAvatar(), tc.on, c.Warnings)
			}
			var warns []string
			for _, w := range c.Warnings {
				if slices.Contains([]string{WarnAvatarURL, WarnAvatarDialect, WarnAvatarID, WarnAvatarRoom, WarnAvatarKeys, WarnAvatarVideo}, w) {
					warns = append(warns, w)
				}
			}
			if !slices.Equal(warns, tc.warns) {
				t.Fatalf("warnings %v, want %v", warns, tc.warns)
			}
			if !tc.on && (c.AvatarKey != "" || c.AvatarRoomAPIKey != "" || c.AvatarRoomAPISecret != "") {
				t.Fatal("an avatar that is off keeps its secrets")
			}
			ep := c.Avatar()
			if tc.on && tc.name == "video" && (ep.maxSide != 512 || ep.fps != 30) {
				t.Fatalf("video %d@%d", ep.maxSide, ep.fps)
			}
			if tc.on && tc.name == "bad video" && (ep.maxSide != avatarDefaultMaxSide || ep.fps != avatarDefaultFPS) {
				t.Fatalf("bad video kept: %d@%d", ep.maxSide, ep.fps)
			}
			if tc.on && tc.name == "upper-case schemes" && (ep.roomURL != "wss://rooms.example.com" ||
				ep.roomAPIURL() != "https://rooms.example.com" || ep.url != "https://avatar.example.com/launch") {
				t.Fatalf("schemes: %s, %s, %s", ep.url, ep.roomURL, ep.roomAPIURL())
			}
		})
	}
}

// The form and the secrets merge into the avatar's settings (the package has no hub.json source).
func TestAvatarConfigMerge(t *testing.T) {
	form, _ := json.Marshal(map[string]any{"url": "wss://live.example.com/v1/live", "avatar_url": "https://avatar.example.com",
		"avatar_room_url": "wss://rooms.example.com", "avatar_id": "anna", "avatar_video": "512@25"})
	c, err := Merge(Sources{Form: form, Key: "k", AvatarKey: "av", AvatarRoomAPIKey: "lk", AvatarRoomAPISecret: "sec"})
	if err != nil {
		t.Fatal(err)
	}
	ep := c.Avatar()
	if !c.HasAvatar() || ep.key != "av" || ep.apiKey != "lk" || ep.apiSecret != "sec" || ep.avatarID != "anna" ||
		ep.roomAPIURL() != "https://rooms.example.com" || ep.dialect != AvatarDialectGeneric {
		t.Fatalf("merged avatar %+v", ep)
	}
	if got := (AvatarEndpoint{roomURL: "ws://127.0.0.1:7880"}).roomAPIURL(); got != "http://127.0.0.1:7880" {
		t.Fatalf("room API %q", got)
	}
}
