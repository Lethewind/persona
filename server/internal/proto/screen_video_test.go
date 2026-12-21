package proto

import (
	"encoding/json"
	"strings"
	"testing"
)

// The hub announces a desktop report when its video channel changes: a helper that appears or goes, or changes what
// it can encode or whether capture is granted.
func TestScreenVideoEqual(t *testing.T) {
	video := func(version int, codecs []string, permission string, asked bool) *ScreenVideo {
		return &ScreenVideo{Version: version, Codecs: codecs, Permission: permission, Asked: asked}
	}
	base := video(1, []string{"h264"}, "granted", false)

	var none *ScreenVideo
	if !none.Equal(nil) || !base.Equal(video(1, []string{"h264"}, "granted", false)) {
		t.Fatal("the same descriptor is equal")
	}
	if base.Equal(nil) || none.Equal(base) {
		t.Fatal("a channel that appears or goes is a change")
	}
	for name, other := range map[string]*ScreenVideo{
		"version":    video(2, []string{"h264"}, "granted", false),
		"codecs":     video(1, []string{"hevc", "h264"}, "granted", false),
		"order":      video(1, []string{"hevc"}, "granted", false),
		"permission": video(1, []string{"h264"}, "missing", false),
		"asked":      video(1, []string{"h264"}, "granted", true),
		"x264":       {Version: 1, Codecs: []string{"h264"}, Permission: "granted", X264: "ffmpeg 9.0.2"},
		"helper":     {Version: 1, Codecs: []string{"h264"}, Permission: "granted", Helper: &ScreenVideoHelper{Version: "0.1.0", SHA256: "abc", Managed: "hub"}},
	} {
		if base.Equal(other) {
			t.Fatalf("a change of %s is a change", name)
		}
	}

	// The installed helper is part of the channel too: which build it is, and whether there is one at all.
	installed := func(helper *ScreenVideoHelper) *ScreenVideo {
		return &ScreenVideo{Version: 1, Codecs: []string{"h264"}, Permission: "granted", Helper: helper}
	}
	hub := &ScreenVideoHelper{Version: "0.1.0", SHA256: "abc", Managed: "hub"}
	if !installed(hub).Equal(installed(&ScreenVideoHelper{Version: "0.1.0", SHA256: "abc", Managed: "hub"})) {
		t.Fatal("the same helper identity is equal")
	}
	if installed(hub).Equal(base) || base.Equal(installed(hub)) {
		t.Fatal("a helper that appears or goes is a change")
	}
	for name, helper := range map[string]*ScreenVideoHelper{
		"helper version": {Version: "0.2.0", SHA256: "abc", Managed: "hub"},
		"helper sha256":  {Version: "0.1.0", SHA256: "def", Managed: "hub"},
		"helper managed": {Version: "0.1.0", SHA256: "abc", Managed: "external"},
	} {
		if installed(hub).Equal(installed(helper)) || installed(helper).Equal(installed(hub)) {
			t.Fatalf("a change of %s is a change", name)
		}
	}
}

// The helper identity rides desktop.status: absent when none is installed, kept through JSON when it is.
func TestScreenVideoHelperJSON(t *testing.T) {
	none := &ScreenVideo{Version: 1, Codecs: []string{"h264"}, Permission: "granted"}
	if b, err := json.Marshal(none); err != nil || strings.Contains(string(b), "helper") {
		t.Fatalf("no helper must be omitted: %s, %v", b, err)
	}
	with := &ScreenVideo{Version: 1, Helper: &ScreenVideoHelper{Version: "0.1.0", SHA256: "abc", Managed: "hub"}}
	b, err := json.Marshal(with)
	if err != nil {
		t.Fatal(err)
	}
	var back ScreenVideo
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.Helper == nil || *back.Helper != *with.Helper {
		t.Fatalf("helper round-trip: %+v", back.Helper)
	}
}
