package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"image/png"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestMahjongEmbeddedSpritesDecodeCleanly(t *testing.T) {
	if len(mahjongAssetNames) != 38 {
		t.Fatalf("expected 38 embedded sprite names, got %d", len(mahjongAssetNames))
	}
	var totalBytes int
	for _, name := range mahjongAssetNames {
		raw, err := mahjongAssetsFS.ReadFile("mahjong_assets/" + name + ".png")
		if err != nil {
			t.Fatalf("missing embedded sprite %s.png: %v", name, err)
		}
		if len(raw) == 0 {
			t.Fatalf("empty embedded sprite %s.png", name)
		}
		totalBytes += len(raw)
		cfg, err := png.DecodeConfig(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("decode config %s.png: %v", name, err)
		}
		if cfg.Width != 96 || cfg.Height != 134 {
			t.Errorf("sprite %s.png dimensions = %dx%d, want 96x134", name, cfg.Width, cfg.Height)
		}
	}
	sprites, err := loadMahjongSprites()
	if err != nil {
		t.Fatalf("loadMahjongSprites: %v", err)
	}
	if len(sprites) != 38 {
		t.Fatalf("loaded %d sprites, want 38", len(sprites))
	}
	if totalBytes > 400*1024 {
		t.Errorf("embedded sprites total %d bytes, expected <= 400 KiB", totalBytes)
	}
}

func TestMahjongImageServiceValidBoardsAndTiles(t *testing.T) {
	// Deliberately keep a.images == nil to prove Mahjong rendering runs locally BEFORE Steam CDN proxy.
	a := &app{}
	ctx := context.Background()

	cases := []struct {
		name  string
		ref   string
		wantW int
		wantH int
	}{
		{"pre_discard_red5", "mahjong-board:p:12340m456p789s112z:-:-", mahjongBoardWidth, mahjongBoardPreHeight},
		{"post_discard_optimal", "mahjong-board:r:456m24p45s1122233z:2p:-", mahjongBoardWidth, mahjongBoardPostHeight},
		{"post_discard_suboptimal", "mahjong-board:r:456m24p45s1122233z:4m:-", mahjongBoardWidth, mahjongBoardPostHeight},
		{"wwyd_14_with_visible_and_red5", "mahjong-board:w:12340m456p789s112z:-:33666m", mahjongBoardWidth, mahjongBoardPostHeight},
		{"wwyd_14_visible_overflow", "mahjong-board:w:12340m456p789s112z:-:111222333777888999p", mahjongBoardWidth, mahjongBoardPostHeight},
		{"wwyd_14_kokushi_overflow", "mahjong-board:w:129m19p19s1234567z:-:-", mahjongBoardWidth, mahjongBoardPostHeight},
		{"wwyd_13_with_visible", "mahjong-board:w:12345m456p789s11z:-:33m", mahjongBoardWidth, mahjongBoardPostHeight},
		{"tile_normal_1m", "mahjong-tile:1m", mahjongTileCardWidth, mahjongTileCardHeight},
		{"tile_red5_0p", "mahjong-tile:0p", mahjongTileCardWidth, mahjongTileCardHeight},
		{"tile_best_7z", "mahjong-tile:7z:best", mahjongTileCardWidth, mahjongTileCardHeight},
		{"tile_picked_1s", "mahjong-tile:1s:picked", mahjongTileCardWidth, mahjongTileCardHeight},
		{"tile_back", "mahjong-tile:back", mahjongTileCardWidth, mahjongTileCardHeight},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if len(tc.ref) > mahjongRefMaxLen {
				t.Fatalf("ref %q length %d exceeds max %d", tc.ref, len(tc.ref), mahjongRefMaxLen)
			}
			img, err := a.image(ctx, &ext.ImageRequest{Ref: tc.ref})
			if err != nil {
				t.Fatalf("a.image(%q): %v", tc.ref, err)
			}
			checked, err := wire.CheckImage(img)
			if err != nil {
				t.Fatalf("wire.CheckImage(%q): %v", tc.ref, err)
			}
			if checked.Mime != "image/png" {
				t.Errorf("mime = %q, want image/png", checked.Mime)
			}
			if checked.Width != tc.wantW || checked.Height != tc.wantH {
				t.Errorf("dimensions = %dx%d, want %dx%d", checked.Width, checked.Height, tc.wantW, tc.wantH)
			}
			if checked.MaxAge != wire.ImageMaxAgeMost {
				t.Errorf("max_age = %d, want %d", checked.MaxAge, wire.ImageMaxAgeMost)
			}
			// Second request must hit in-memory LRU cache and return identical bytes.
			img2, err := a.image(ctx, &ext.ImageRequest{Ref: tc.ref})
			if err != nil {
				t.Fatalf("cached a.image(%q): %v", tc.ref, err)
			}
			if img2.Data != img.Data {
				t.Errorf("cached response differed for %q", tc.ref)
			}
			// Decode full PNG to ensure non-corrupt pixel stream.
			raw, _ := base64.StdEncoding.DecodeString(img.Data)
			if _, err := png.Decode(bytes.NewReader(raw)); err != nil {
				t.Fatalf("png.Decode(%q): %v", tc.ref, err)
			}
		})
	}
}

func TestMahjongImageServiceRejectsInvalidRefs(t *testing.T) {
	a := &app{}
	ctx := context.Background()

	badRefs := []string{
		"mahjong-tile:",
		"mahjong-tile:9z",
		"mahjong-tile:0z",
		"mahjong-tile:1x",
		"mahjong-tile:1m:unknown",
		"mahjong-tile:1m:best:extra",
		"mahjong-board:",
		"mahjong-board:x:456m24p45s1122233z:-:-",
		"mahjong-board:p:123m:-:-",                              // wrong tile count (3)
		"mahjong-board:p:12345m456p789s11z:-:-",                 // 13 tiles not allowed in trainer pre-discard
		"mahjong-board:p:456m24p45s1122233z:2p:-",               // unexpected pick in pre-discard
		"mahjong-board:r:456m24p45s1122233z:-:-",                // missing pick in post-discard
		"mahjong-board:r:456m24p45s1122233z:9m:-",               // picked tile not in hand
		"mahjong-board:w:12345m456p789s112z:-:3333m",            // >4 copies with visible
		"mahjong-board:w:12345m456p789s112z:2z:-",               // unexpected pick in WWYD
		"mahjong-board:w:12345m456p789s112z:-:badsuitx",         // malformed visible
		"mahjong-board:w:" + strings.Repeat("1", 250) + "m:-:-", // oversized ref
	}

	for _, ref := range badRefs {
		img, err := a.image(ctx, &ext.ImageRequest{Ref: ref})
		if err == nil || img != nil {
			t.Errorf("expected rejection for bad ref %q, got img=%v err=%v", ref, img != nil, err)
		}
	}
}

func TestMahjongBoardRefPreservesRedFivesAndBoundsLength(t *testing.T) {
	ref, w, h := mahjongBoardRef("w", "12340m456p789s112z", "", "33m666m")
	if w != mahjongBoardWidth || h != mahjongBoardPostHeight {
		t.Fatalf("unexpected WWYD dimensions %dx%d", w, h)
	}
	if ref != "mahjong-board:w:12340m456p789s112z:-:33666m" {
		t.Fatalf("unexpected red-5 board ref: %q", ref)
	}

	// Verify Mahjong UI works end-to-end through the real ui.image harness with zero Steam network traffic.
	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	now, _ := syntheticClock()
	a := &app{}
	hHost := startCacheHost(t, a, f.http, f.key, dir, `{"steam_id":"76561198000000001","country_code":"US"}`, now)
	var img wire.UIImage
	if err := hHost.Call("ui.image", wire.UIImageParams{Contribution: extensionID, Ref: ref, Width: 1280}, &img); err != nil {
		t.Fatalf("ui.image(%q) via harness failed: %v", ref, err)
	}
	if _, err := wire.CheckImage(&img); err != nil {
		t.Fatalf("harness ui.image(%q) CheckImage failed: %v", ref, err)
	}
}
