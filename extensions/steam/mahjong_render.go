package main

import (
	"bytes"
	"embed"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

//go:embed mahjong_assets/*.png
var mahjongAssetsFS embed.FS

const (
	refMahjongBoard = "mahjong-board"
	refMahjongTile  = "mahjong-tile"

	mahjongRefMaxLen = 220 // safely below wire ImageSource.Ref maxLength (256)

	mahjongBoardWidth        = 1440
	mahjongBoardPreHeight    = 560
	mahjongBoardPostHeight   = 640
	mahjongTileCardWidth     = 320
	mahjongTileCardHeight    = 180
	mahjongMaxUkeireShown    = 12
	mahjongMaxVisibleShown   = 13
	mahjongRenderCacheMax    = 64
	mahjongRenderCacheMaxMem = 8 << 20 // 8 MiB
)

var mahjongAssetNames = []string{
	"1m", "2m", "3m", "4m", "5m", "6m", "7m", "8m", "9m", "0m",
	"1p", "2p", "3p", "4p", "5p", "6p", "7p", "8p", "9p", "0p",
	"1s", "2s", "3s", "4s", "5s", "6s", "7s", "8s", "9s", "0s",
	"1z", "2z", "3z", "4z", "5z", "6z", "7z",
	"back",
}

var (
	mahjongSpritesOnce sync.Once
	mahjongSprites     map[string]*image.NRGBA
	mahjongSpritesErr  error
)

func loadMahjongSprites() (map[string]*image.NRGBA, error) {
	mahjongSpritesOnce.Do(func() {
		sprites := make(map[string]*image.NRGBA, len(mahjongAssetNames))
		for _, name := range mahjongAssetNames {
			raw, err := mahjongAssetsFS.ReadFile("mahjong_assets/" + name + ".png")
			if err != nil {
				mahjongSpritesErr = fmt.Errorf("read sprite %s: %w", name, err)
				return
			}
			decoded, err := png.Decode(bytes.NewReader(raw))
			if err != nil {
				mahjongSpritesErr = fmt.Errorf("decode sprite %s: %w", name, err)
				return
			}
			sprites[name] = toNRGBA(decoded)
		}
		mahjongSprites = sprites
	})
	return mahjongSprites, mahjongSpritesErr
}

func toNRGBA(src image.Image) *image.NRGBA {
	if n, ok := src.(*image.NRGBA); ok {
		return n
	}
	b := src.Bounds()
	dst := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			dst.Set(x, y, src.At(b.Min.X+x, b.Min.Y+y))
		}
	}
	return dst
}

// mahjongRenderCache is a bounded thread-safe LRU cache for composited PNG images.
type mahjongRenderCache struct {
	mu    sync.Mutex
	items map[string][]byte
	order []string
	bytes int
}

var globalMahjongCache = &mahjongRenderCache{
	items: make(map[string][]byte),
}

func (c *mahjongRenderCache) get(key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	data, ok := c.items[key]
	if !ok {
		return nil, false
	}
	c.touchLocked(key)
	return data, true
}

func (c *mahjongRenderCache) put(key string, data []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if prev, ok := c.items[key]; ok {
		c.bytes -= len(prev)
	}
	c.items[key] = data
	c.bytes += len(data)
	c.touchLocked(key)
	for (len(c.items) > mahjongRenderCacheMax || c.bytes > mahjongRenderCacheMaxMem) && len(c.order) > 1 {
		oldest := c.order[0]
		c.order = c.order[1:]
		if b, ok := c.items[oldest]; ok {
			c.bytes -= len(b)
			delete(c.items, oldest)
		}
	}
}

func (c *mahjongRenderCache) touchLocked(key string) {
	if idx := slices.Index(c.order, key); idx >= 0 {
		c.order = append(c.order[:idx], c.order[idx+1:]...)
	}
	c.order = append(c.order, key)
}

// mahjongVisualTile pairs a logical MahjongTile with whether it should render as a red five (aka dora).
type mahjongVisualTile struct {
	tile MahjongTile
	red  bool
}

func (v mahjongVisualTile) spriteKey() string {
	if v.red && v.tile < 27 && v.tile%9 == 4 {
		return string([]byte{'0', mahjongSuits[v.tile/9]})
	}
	return v.tile.String()
}

// parseMahjongVisualTiles parses an MPSZ string preserving red-five markers (0m/0p/0s),
// returning canonical MahjongHand counts and sorted visual tiles.
func parseMahjongVisualTiles(code string) (MahjongHand, []mahjongVisualTile, error) {
	var hand MahjongHand
	var tiles []mahjongVisualTile
	var digits [mahjongTileTypes * mahjongCopies]byte
	pending := 0
	for _, r := range code {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			continue
		}
		if r >= '0' && r <= '9' {
			if len(tiles)+pending == len(digits) {
				return MahjongHand{}, nil, fmt.Errorf("too many Mahjong tiles")
			}
			digits[pending] = byte(r - '0')
			pending++
			continue
		}
		suit := strings.IndexRune(mahjongSuits, r)
		if suit < 0 || pending == 0 {
			return MahjongHand{}, nil, fmt.Errorf("unexpected %q in MPSZ tile code", r)
		}
		for _, digit := range digits[:pending] {
			if suit == 3 && (digit == 0 || digit > 7) {
				return MahjongHand{}, nil, fmt.Errorf("honors must be numbered 1z–7z")
			}
			red := digit == 0
			if red {
				digit = 5
			}
			tile := MahjongTile(suit*9 + int(digit) - 1)
			hand[tile]++
			if hand[tile] > mahjongCopies {
				return MahjongHand{}, nil, fmt.Errorf("more than four copies of %s", tile)
			}
			tiles = append(tiles, mahjongVisualTile{tile: tile, red: red})
		}
		pending = 0
	}
	if pending != 0 {
		return MahjongHand{}, nil, fmt.Errorf("missing suit after MPSZ digits")
	}
	slices.SortStableFunc(tiles, func(a, b mahjongVisualTile) int {
		if a.tile != b.tile {
			if a.tile < b.tile {
				return -1
			}
			return 1
		}
		// Place red five before regular five for canonical display consistency.
		if a.red != b.red {
			if a.red {
				return -1
			}
			return 1
		}
		return 0
	})
	return hand, tiles, nil
}

// canonicalMahjongVisualMPSZ formats sorted visual tiles back to compact MPSZ preserving 0m/0p/0s.
func canonicalMahjongVisualMPSZ(tiles []mahjongVisualTile) string {
	var b strings.Builder
	for suit := range mahjongSuits {
		start := b.Len()
		for _, vt := range tiles {
			if int(vt.tile)/9 != suit {
				continue
			}
			if vt.red {
				b.WriteByte('0')
			} else {
				b.WriteByte('1' + byte(vt.tile%9))
			}
		}
		if b.Len() > start {
			b.WriteByte(mahjongSuits[suit])
		}
	}
	return b.String()
}

// mahjongTileRef builds a validated ui.image ref for a 16:9 clickable tile card thumbnail.
func mahjongTileRef(tile MahjongTile, variant string) string {
	return mahjongTileCodeRef(tile.String(), variant)
}

func mahjongTileCodeRef(tileCode, variant string) string {
	if !validMahjongSpriteKey(tileCode) {
		return ""
	}
	switch variant {
	case "":
		return refMahjongTile + ":" + tileCode
	case "best", "picked":
		return refMahjongTile + ":" + tileCode + ":" + variant
	default:
		return ""
	}
}

func validMahjongSpriteKey(k string) bool {
	if k == "back" {
		return true
	}
	if len(k) != 2 {
		return false
	}
	d, s := k[0], k[1]
	switch s {
	case 'm', 'p', 's':
		return d >= '0' && d <= '9'
	case 'z':
		return d >= '1' && d <= '7'
	default:
		return false
	}
}

// mahjongBoardRef builds a validated ui.image ref for the Mahjong Soul table canvas.
// mode: "p" (trainer pre-discard), "r" (trainer post-discard), "w" (WWYD analyzer).
func mahjongBoardRef(mode, rawHand, pickCode, rawVisible string) (ref string, width, height int) {
	_, handTiles, err := parseMahjongVisualTiles(rawHand)
	if err != nil {
		return "", 0, 0
	}
	handCode := canonicalMahjongVisualMPSZ(handTiles)
	if handCode == "" {
		return "", 0, 0
	}
	pick := "-"
	if pickCode != "" {
		if t, ok := parseSingleMahjongTile(pickCode); ok {
			pick = t.String()
		}
	}
	vis := "-"
	if strings.TrimSpace(rawVisible) != "" {
		if _, visTiles, vErr := parseMahjongVisualTiles(rawVisible); vErr == nil && len(visTiles) > 0 {
			vis = canonicalMahjongVisualMPSZ(visTiles)
		}
	}
	switch mode {
	case "p":
		width, height = mahjongBoardWidth, mahjongBoardPreHeight
		pick, vis = "-", "-"
	case "r":
		width, height = mahjongBoardWidth, mahjongBoardPostHeight
		vis = "-"
	case "w":
		width, height = mahjongBoardWidth, mahjongBoardPostHeight
		pick = "-"
	default:
		return "", 0, 0
	}
	ref = fmt.Sprintf("%s:%s:%s:%s:%s", refMahjongBoard, mode, handCode, pick, vis)
	if len(ref) > mahjongRefMaxLen {
		// Trim visible tiles display gracefully if an unusually large visible list was entered.
		ref = fmt.Sprintf("%s:%s:%s:%s:-", refMahjongBoard, mode, handCode, pick)
	}
	return ref, width, height
}

func isMahjongImageRef(ref string) bool {
	return strings.HasPrefix(ref, refMahjongBoard+":") || strings.HasPrefix(ref, refMahjongTile+":")
}

func (a *app) serveMahjongImage(ref string) (*wire.UIImage, error) {
	if len(ref) == 0 || len(ref) > mahjongRefMaxLen {
		return nil, invalid("Invalid Mahjong image reference.")
	}
	if cached, ok := globalMahjongCache.get(ref); ok {
		return ext.Image("image/png", cached, wire.ImageMaxAgeMost), nil
	}

	var img *image.NRGBA
	var err error
	switch {
	case strings.HasPrefix(ref, refMahjongTile+":"):
		img, err = renderMahjongTileCardFromRef(ref)
	case strings.HasPrefix(ref, refMahjongBoard+":"):
		img, err = renderMahjongBoardFromRef(ref)
	default:
		return nil, invalid("Invalid Mahjong image reference.")
	}
	if err != nil {
		return nil, invalid(err.Error())
	}

	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, &ext.Error{Code: "internal", Message: "Failed to encode Mahjong image."}
	}
	data := buf.Bytes()
	globalMahjongCache.put(ref, data)
	return ext.Image("image/png", data, wire.ImageMaxAgeMost), nil
}

func renderMahjongTileCardFromRef(ref string) (*image.NRGBA, error) {
	rest := strings.TrimPrefix(ref, refMahjongTile+":")
	parts := strings.Split(rest, ":")
	if len(parts) < 1 || len(parts) > 2 {
		return nil, fmt.Errorf("malformed mahjong-tile ref")
	}
	tileCode := parts[0]
	variant := ""
	if len(parts) == 2 {
		variant = parts[1]
		if variant != "best" && variant != "picked" {
			return nil, fmt.Errorf("invalid mahjong-tile variant")
		}
	}
	if !validMahjongSpriteKey(tileCode) {
		return nil, fmt.Errorf("unknown mahjong tile %q", tileCode)
	}
	sprites, err := loadMahjongSprites()
	if err != nil {
		return nil, err
	}
	sprite := sprites[tileCode]
	return composeMahjongTileCard(sprite, variant), nil
}

func renderMahjongBoardFromRef(ref string) (*image.NRGBA, error) {
	rest := strings.TrimPrefix(ref, refMahjongBoard+":")
	parts := strings.Split(rest, ":")
	if len(parts) != 4 {
		return nil, fmt.Errorf("malformed mahjong-board ref")
	}
	mode, handCode, pickCode, visCode := parts[0], parts[1], parts[2], parts[3]
	if mode != "p" && mode != "r" && mode != "w" {
		return nil, fmt.Errorf("invalid mahjong-board mode")
	}
	hand, handTiles, err := parseMahjongVisualTiles(handCode)
	if err != nil {
		return nil, fmt.Errorf("invalid hand in mahjong-board ref")
	}
	if mode == "p" || mode == "r" {
		if len(handTiles) != mahjongHandSize {
			return nil, fmt.Errorf("trainer board requires 14 tiles")
		}
	} else {
		if len(handTiles) != mahjongHandSize && len(handTiles) != mahjongHandSize-1 {
			return nil, fmt.Errorf("analyzer board requires 13 or 14 tiles")
		}
	}

	var visHand MahjongHand
	var visTiles []mahjongVisualTile
	if visCode != "-" {
		visHand, visTiles, err = parseMahjongVisualTiles(visCode)
		if err != nil {
			return nil, fmt.Errorf("invalid visible tiles in mahjong-board ref")
		}
		if err := hand.ValidateVisible(visHand); err != nil {
			return nil, fmt.Errorf("hand and visible exceed four copies")
		}
	}

	var picked *MahjongTile
	if mode == "r" {
		t, ok := parseSingleMahjongTile(pickCode)
		if !ok || hand[t] == 0 {
			return nil, fmt.Errorf("invalid picked tile in mahjong-board ref")
		}
		picked = &t
	} else if pickCode != "-" {
		return nil, fmt.Errorf("unexpected pick tile for mode %q", mode)
	}

	sprites, err := loadMahjongSprites()
	if err != nil {
		return nil, err
	}

	return composeMahjongBoard(sprites, mode, hand, handTiles, picked, visHand, visTiles), nil
}

// ============================================================================
// Pure-Go Mahjong Soul Compositor (Emerald Felt, Gold Ornaments, 3D Tiles, SDF Font)
// ============================================================================

func composeMahjongTileCard(sprite *image.NRGBA, variant string) *image.NRGBA {
	w, h := mahjongTileCardWidth, mahjongTileCardHeight
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))

	// Rich emerald-felt radial gradient + subtle weave grain.
	fillEmeraldFelt(dst, 0.5, 0.48, 0.92)

	// Warm gold inner frame.
	borderCol := color.NRGBA{212, 175, 92, 120}
	if variant == "best" {
		borderCol = color.NRGBA{246, 206, 86, 230}
	} else if variant == "picked" {
		borderCol = color.NRGBA{96, 224, 168, 220}
	}
	strokeRoundedRect(dst, 8, 8, w-16, h-16, 12, 1.5, borderCol)
	strokeRoundedRect(dst, 12, 12, w-24, h-24, 9, 0.8, color.NRGBA{212, 175, 92, 48})

	// Subtle corner L-accents.
	drawGoldCornerOrnaments(dst, 14, 14, w-28, h-28, 10, color.NRGBA{232, 198, 114, 145})

	// Centered tile sprite (104 x 145 inside 320 x 180 = 16:9 card with zero crop).
	tw, th := 104, 145
	tx := (w - tw) / 2
	ty := (h - th) / 2

	if variant == "best" {
		drawSoftGlow(dst, float64(w)/2, float64(h)/2, 74, 86, color.NRGBA{248, 204, 72, 115})
	} else if variant == "picked" {
		drawSoftGlow(dst, float64(w)/2, float64(h)/2, 70, 82, color.NRGBA{72, 220, 156, 85})
	}

	// Grounded soft shadow under tile.
	drawRoundedShadow(dst, tx+4, ty+7, tw-6, th-6, 14, 10, color.NRGBA{3, 16, 11, 140})

	// Draw scaled tile sprite.
	blitScaled(dst, sprite, tx, ty, tw, th)

	if variant == "best" {
		drawGoldStar(dst, float64(tx+tw+22), float64(ty+22), 14, color.NRGBA{252, 212, 78, 255}, color.NRGBA{148, 96, 12, 255})
	}
	return dst
}

func composeMahjongBoard(
	sprites map[string]*image.NRGBA,
	mode string,
	hand MahjongHand,
	handTiles []mahjongVisualTile,
	picked *MahjongTile,
	visHand MahjongHand,
	visTiles []mahjongVisualTile,
) *image.NRGBA {
	w := mahjongBoardWidth
	h := mahjongBoardPostHeight
	if mode == "p" {
		h = mahjongBoardPreHeight
	}
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))

	// 1. Emerald felt table background with warm mahogany outer frame & antique-gold double border.
	fillEmeraldFelt(dst, 0.5, 0.45, 0.72)
	drawTableFrame(dst)

	// 2. Compute exact Riichi Mahjong analysis.
	is14 := len(handTiles) == mahjongHandSize
	var analysis MahjongAnalysis
	var bestSet [mahjongTileTypes]bool
	var shanten13, ukeire13Count int
	var ukeire13Tiles []MahjongUkeire

	if is14 {
		analysis = analyzeMahjong14TileHand(hand, visHand)
		for _, opt := range analysis.Discards {
			if opt.Best {
				bestSet[opt.Discard] = true
			}
		}
	} else {
		shanten13, ukeire13Count, ukeire13Tiles = analyzeMahjong13TileHand(hand, visHand)
	}

	// 3. Draw mode-specific upper & middle zones.
	switch mode {
	case "p":
		drawPreDiscardPlaque(dst, analysis.Shanten)
	case "r":
		drawPostDiscardArena(dst, sprites, analysis, picked)
	case "w":
		if is14 {
			drawWWYD14Arena(dst, sprites, analysis, visTiles)
		} else {
			drawWWYD13Arena(dst, sprites, shanten13, ukeire13Count, ukeire13Tiles, visTiles)
		}
	}

	// 4. Bottom horizontal hand rack (14 tiles with tsumo gap, or 13 tiles centered).
	elevateBest := mode == "r" || (mode == "w" && is14)
	drawHandRack(dst, sprites, handTiles, bestSet, elevateBest, picked, h)

	return dst
}

func drawPreDiscardPlaque(dst *image.NRGBA, shanten int) {
	w := dst.Bounds().Dx()
	pw, ph := 600, 162
	px := (w - pw) / 2
	py := 104

	// Subtle center diamond etched behind plaque.
	drawFeltDiamondWatermark(dst, float64(w)/2, float64(py+ph/2), 148)

	// Plaque shadow & dark-jade lacquer body.
	drawRoundedShadow(dst, px+4, py+8, pw, ph, 18, 12, color.NRGBA{3, 14, 10, 150})
	fillRoundedRect(dst, px, py, pw, ph, 16, color.NRGBA{9, 34, 25, 232})
	strokeRoundedRect(dst, px, py, pw, ph, 16, 2.0, color.NRGBA{214, 178, 96, 210})
	strokeRoundedRect(dst, px+6, py+6, pw-12, ph-12, 11, 1.0, color.NRGBA{214, 178, 96, 85})

	// Decorative gold corner studs.
	for _, pt := range [][2]float64{
		{float64(px + 18), float64(py + 18)},
		{float64(px + pw - 18), float64(py + 18)},
		{float64(px + 18), float64(py + ph - 18)},
		{float64(px + pw - 18), float64(py + ph - 18)},
	} {
		fillCircleAA(dst, pt[0], pt[1], 3.2, color.NRGBA{232, 198, 112, 200})
	}

	// Eyebrow label.
	drawTextCentered(dst, "RIICHI MAHJONG · 14 TILES", float64(w)/2, float64(py+36), 14, 1.6, color.NRGBA{216, 186, 114, 225})

	// Main shanten headline.
	shText, shCol := shantenCanvasLabel(shanten)
	drawTextCentered(dst, shText, float64(w)/2, float64(py+86), 36, 3.4, shCol)

	// Subtle call-to-action footer.
	drawTextCentered(dst, "SELECT A TILE BELOW TO DISCARD", float64(w)/2, float64(py+134), 13, 1.4, color.NRGBA{158, 208, 184, 215})
}

func drawPostDiscardArena(dst *image.NRGBA, sprites map[string]*image.NRGBA, analysis MahjongAnalysis, picked *MahjongTile) {
	if len(analysis.Discards) == 0 || picked == nil {
		return
	}
	bestOpt := analysis.Discards[0]
	var pickedOpt MahjongDiscard
	for _, opt := range analysis.Discards {
		if opt.Discard == *picked {
			pickedOpt = opt
			break
		}
	}

	// Left tray: Chosen Discard River Box (x=72..340, y=54..332).
	rx, ry, rw, rh := 72, 54, 268, 278
	drawRoundedShadow(dst, rx+3, ry+6, rw, rh, 16, 10, color.NRGBA{3, 14, 10, 140})
	fillRoundedRect(dst, rx, ry, rw, rh, 14, color.NRGBA{9, 34, 25, 226})

	var ringCol, accentCol color.NRGBA
	if pickedOpt.Best {
		ringCol = color.NRGBA{64, 216, 148, 240}
		accentCol = color.NRGBA{246, 206, 86, 240}
	} else {
		ringCol = color.NRGBA{242, 110, 96, 240}
		accentCol = color.NRGBA{248, 174, 82, 235}
	}
	strokeRoundedRect(dst, rx, ry, rw, rh, 14, 2.0, accentCol)
	strokeRoundedRect(dst, rx+6, ry+6, rw-12, rh-12, 10, 0.9, color.NRGBA{214, 178, 96, 70})
	drawTextCentered(dst, "YOUR DISCARD", float64(rx+rw/2), float64(ry+28), 14, 1.6, color.NRGBA{218, 190, 120, 235})

	// Prominent river discard tile with glow ring.
	tw, th := 92, 128
	tx := rx + (rw-tw)/2
	ty := ry + 56
	drawSoftGlow(dst, float64(tx+tw/2), float64(ty+th/2), 78, 92, color.NRGBA{ringCol.R, ringCol.G, ringCol.B, 110})
	strokeRoundedRect(dst, tx-7, ty-7, tw+14, th+14, 16, 3.0, ringCol)
	drawRoundedShadow(dst, tx+3, ty+6, tw-4, th-4, 12, 8, color.NRGBA{2, 12, 8, 160})
	if sp := sprites[picked.String()]; sp != nil {
		blitScaled(dst, sp, tx, ty, tw, th)
	}

	// Picked tile summary pill at bottom of river box.
	pickBadge := fmt.Sprintf("%s · %d UKEIRE", strings.ToUpper(picked.String()), pickedOpt.UkeireCount)
	fillRoundedRect(dst, rx+22, ry+rh-46, rw-44, 30, 15, color.NRGBA{14, 48, 36, 240})
	strokeRoundedRect(dst, rx+22, ry+rh-46, rw-44, 30, 15, 1.2, ringCol)
	drawTextCentered(dst, pickBadge, float64(rx+rw/2), float64(ry+rh-31), 13, 1.5, color.NRGBA{252, 248, 236, 245})

	// Upper-right: Verdict Banner Plaque (x=368..1368, y=54..156).
	vx, vy, vw, vh := 368, 54, 1000, 102
	drawRoundedShadow(dst, vx+3, vy+6, vw, vh, 16, 10, color.NRGBA{3, 14, 10, 140})
	fillRoundedRect(dst, vx, vy, vw, vh, 14, color.NRGBA{9, 34, 25, 232})
	strokeRoundedRect(dst, vx, vy, vw, vh, 14, 2.0, accentCol)
	// Left vertical accent bar inside plaque.
	fillRoundedRect(dst, vx+10, vy+14, 8, vh-28, 4, ringCol)

	if pickedOpt.Best {
		drawGoldStar(dst, float64(vx+48), float64(vy+vh/2), 16, color.NRGBA{252, 212, 78, 255}, color.NRGBA{148, 96, 12, 255})
		drawTextLeft(dst, "OPTIMAL DISCARD", float64(vx+78), float64(vy+42), 28, 2.8, color.NRGBA{112, 242, 178, 255})
		shLabel, _ := shantenCanvasLabel(pickedOpt.Shanten)
		sub := fmt.Sprintf("%s  ·  %d EFFECTIVE DRAWS (%d KINDS)", shLabel, pickedOpt.UkeireCount, len(pickedOpt.UkeireTiles))
		drawTextLeft(dst, sub, float64(vx+78), float64(vy+78), 15, 1.6, color.NRGBA{235, 224, 194, 235})
	} else {
		// Warning diamond icon.
		drawWarningDiamond(dst, float64(vx+48), float64(vy+vh/2), 15, color.NRGBA{246, 122, 98, 255})
		drawTextLeft(dst, "SUBOPTIMAL DISCARD", float64(vx+78), float64(vy+42), 28, 2.8, color.NRGBA{255, 166, 132, 255})
		bestCodes := bestDiscardCodesUpper(analysis.Discards)
		var delta string
		if pickedOpt.Shanten > bestOpt.Shanten {
			delta = fmt.Sprintf("BEST: %s (%s, %d UKEIRE)  ·  YOURS +%d SHANTEN",
				bestCodes, shantenShortUpper(bestOpt.Shanten), bestOpt.UkeireCount, pickedOpt.Shanten-bestOpt.Shanten)
		} else {
			delta = fmt.Sprintf("BEST: %s (%d UKEIRE)  ·  DELTA -%d TILES",
				bestCodes, bestOpt.UkeireCount, bestOpt.UkeireCount-pickedOpt.UkeireCount)
		}
		drawTextLeft(dst, delta, float64(vx+78), float64(vy+78), 15, 1.6, color.NRGBA{242, 224, 198, 238})
	}

	// Lower-right: Visual Ukeire Strip for Optimal Discard (x=368..1368, y=176..332).
	title := fmt.Sprintf("BEST UKEIRE · CUT %s", bestDiscardCodesUpper(analysis.Discards))
	if pickedOpt.Best {
		title = fmt.Sprintf("EFFECTIVE DRAWS (UKEIRE) · %d TILES", bestOpt.UkeireCount)
	}
	drawUkeireTray(dst, sprites, 368, 176, 1000, 156, title, bestOpt.UkeireTiles, bestOpt.UkeireCount)
}

func drawWWYD14Arena(dst *image.NRGBA, sprites map[string]*image.NRGBA, analysis MahjongAnalysis, visTiles []mahjongVisualTile) {
	if len(analysis.Discards) == 0 {
		return
	}
	bestOpt := analysis.Discards[0]
	shText, shCol := shantenCanvasLabel(analysis.Shanten)
	bestCodes := bestDiscardCodesUpper(analysis.Discards)

	if len(visTiles) > 0 {
		// Split top row: Status plaque on left (x=72..644), Visible river strip on right (x=668..1368).
		drawWWYDStatusPlaque(dst, 72, 52, 572, 108, "WWYD ANALYSIS · 14 TILES", shText, shCol,
			fmt.Sprintf("BEST: %s  ·  %d UKEIRE", bestCodes, bestOpt.UkeireCount), "")
		drawVisibleStrip(dst, sprites, 668, 52, 700, 108, visTiles)
	} else {
		// Full-width balanced status plaque with right-side metric badge.
		drawWWYDStatusPlaque(dst, 72, 52, 1296, 108, "WWYD ANALYSIS · 14 TILES", shText, shCol,
			fmt.Sprintf("BEST DISCARD: %s  ·  %d EFFECTIVE DRAWS (%d KINDS)", bestCodes, bestOpt.UkeireCount, len(bestOpt.UkeireTiles)),
			fmt.Sprintf("%d UKEIRE", bestOpt.UkeireCount))
	}

	// Full-width visual ukeire strip (x=72..1368, y=178..336).
	title := fmt.Sprintf("BEST UKEIRE (CUT %s) · %d TILES", bestCodes, bestOpt.UkeireCount)
	drawUkeireTray(dst, sprites, 72, 178, 1296, 158, title, bestOpt.UkeireTiles, bestOpt.UkeireCount)
}

func drawWWYD13Arena(
	dst *image.NRGBA,
	sprites map[string]*image.NRGBA,
	shanten, ukeireCount int,
	ukeireTiles []MahjongUkeire,
	visTiles []mahjongVisualTile,
) {
	shText, shCol := shantenCanvasLabel(shanten)
	sub := fmt.Sprintf("%d IMPROVING TILES (%d KINDS)", ukeireCount, len(ukeireTiles))
	if shanten == 0 {
		sub = fmt.Sprintf("TENPAI WAITS · %d TILES (%d KINDS)", ukeireCount, len(ukeireTiles))
	}

	if len(visTiles) > 0 {
		drawWWYDStatusPlaque(dst, 72, 52, 572, 108, "13-TILE ANALYSIS", shText, shCol, sub, "")
		drawVisibleStrip(dst, sprites, 668, 52, 700, 108, visTiles)
	} else {
		drawWWYDStatusPlaque(dst, 72, 52, 1296, 108, "13-TILE ANALYSIS", shText, shCol, sub,
			fmt.Sprintf("%d TILES", ukeireCount))
	}

	trayTitle := fmt.Sprintf("IMPROVING DRAWS · %d TILES", ukeireCount)
	if shanten == 0 {
		trayTitle = fmt.Sprintf("WINNING WAITS · %d TILES", ukeireCount)
	}
	drawUkeireTray(dst, sprites, 72, 178, 1296, 158, trayTitle, ukeireTiles, ukeireCount)
}

func drawWWYDStatusPlaque(dst *image.NRGBA, x, y, w, h int, eyebrow, headline string, headCol color.NRGBA, detail, rightBadge string) {
	drawRoundedShadow(dst, x+3, y+6, w, h, 16, 10, color.NRGBA{3, 14, 10, 140})
	fillRoundedRect(dst, x, y, w, h, 14, color.NRGBA{9, 34, 25, 232})
	strokeRoundedRect(dst, x, y, w, h, 14, 2.0, color.NRGBA{214, 178, 96, 210})
	strokeRoundedRect(dst, x+6, y+6, w-12, h-12, 10, 0.9, color.NRGBA{214, 178, 96, 70})

	drawTextLeft(dst, eyebrow, float64(x+24), float64(y+25), 12, 1.4, color.NRGBA{216, 186, 114, 225})
	drawTextLeft(dst, headline, float64(x+24), float64(y+58), 26, 2.6, headCol)
	drawTextLeft(dst, detail, float64(x+24), float64(y+88), 14, 1.5, color.NRGBA{232, 224, 198, 232})

	if rightBadge != "" && w > 800 {
		bw, bh := 220, 48
		bx := x + w - bw - 26
		by := y + (h-bh)/2
		fillRoundedRect(dst, bx, by, bw, bh, 24, color.NRGBA{18, 58, 42, 245})
		strokeRoundedRect(dst, bx, by, bw, bh, 24, 1.6, color.NRGBA{236, 198, 104, 230})
		drawTextCentered(dst, rightBadge, float64(bx+bw/2), float64(by+bh/2), 19, 2.0, color.NRGBA{255, 234, 152, 255})
	}
}

func drawVisibleStrip(dst *image.NRGBA, sprites map[string]*image.NRGBA, x, y, w, h int, visTiles []mahjongVisualTile) {
	drawRoundedShadow(dst, x+3, y+6, w, h, 16, 10, color.NRGBA{3, 14, 10, 135})
	fillRoundedRect(dst, x, y, w, h, 14, color.NRGBA{9, 34, 25, 220})
	strokeRoundedRect(dst, x, y, w, h, 14, 1.6, color.NRGBA{214, 178, 96, 165})

	header := fmt.Sprintf("VISIBLE TILES (%d)", len(visTiles))
	drawTextLeft(dst, header, float64(x+20), float64(y+24), 12, 1.4, color.NRGBA{216, 186, 114, 225})

	shown := min(len(visTiles), mahjongMaxVisibleShown)
	overflow := len(visTiles) - shown
	tw, th, gap := 42, 58, 5
	startX := x + 20
	tileY := y + 39

	for i := 0; i < shown; i++ {
		tx := startX + i*(tw+gap)
		drawRoundedShadow(dst, tx+2, tileY+3, tw-2, th-2, 6, 4, color.NRGBA{2, 12, 8, 130})
		if sp := sprites[visTiles[i].spriteKey()]; sp != nil {
			blitScaled(dst, sp, tx, tileY, tw, th)
		}
	}
	if overflow > 0 {
		bx := startX + shown*(tw+gap) + 4
		by := tileY + 14
		fillRoundedRect(dst, bx, by, 54, 30, 15, color.NRGBA{18, 62, 46, 240})
		strokeRoundedRect(dst, bx, by, 54, 30, 15, 1.3, color.NRGBA{226, 192, 106, 210})
		drawTextCentered(dst, fmt.Sprintf("+%d", overflow), float64(bx+27), float64(by+15), 14, 1.6, color.NRGBA{252, 236, 184, 255})
	}
}

func drawUkeireTray(dst *image.NRGBA, sprites map[string]*image.NRGBA, x, y, w, h int, title string, tiles []MahjongUkeire, total int) {
	drawRoundedShadow(dst, x+3, y+6, w, h, 16, 10, color.NRGBA{3, 14, 10, 140})
	fillRoundedRect(dst, x, y, w, h, 14, color.NRGBA{8, 30, 22, 224})
	strokeRoundedRect(dst, x, y, w, h, 14, 1.6, color.NRGBA{214, 178, 96, 175})
	strokeRoundedRect(dst, x+5, y+5, w-10, h-10, 10, 0.8, color.NRGBA{214, 178, 96, 55})

	drawTextLeft(dst, title, float64(x+22), float64(y+25), 13, 1.5, color.NRGBA{224, 194, 120, 235})

	if len(tiles) == 0 {
		msg := "NO IMPROVING DRAWS"
		if total == 0 {
			msg = "NO REMAINING UKEIRE"
		}
		drawTextCentered(dst, msg, float64(x+w/2), float64(y+h/2+12), 18, 1.8, color.NRGBA{160, 196, 178, 200})
		return
	}

	shown := min(len(tiles), mahjongMaxUkeireShown)
	overflow := len(tiles) - shown

	// Size ukeire sprites cleanly to fit tray width with breathing room.
	tw, th, gap := 58, 81, 14
	if w < 1100 {
		tw, th, gap = 56, 78, 12
	}
	slotsWidth := shown*tw + max(0, shown-1)*gap
	if overflow > 0 {
		slotsWidth += gap + 58
	}
	startX := x + 22
	if slotsWidth < w-44 {
		// Left-align with comfortable padding, or gently center if few tiles.
		if shown <= 6 {
			startX = x + (w-slotsWidth)/2
		}
	}
	tileY := y + 40

	for i := 0; i < shown; i++ {
		u := tiles[i]
		tx := startX + i*(tw+gap)
		drawRoundedShadow(dst, tx+2, tileY+4, tw-3, th-3, 8, 5, color.NRGBA{2, 12, 8, 145})
		if sp := sprites[u.Tile.String()]; sp != nil {
			blitScaled(dst, sp, tx, tileY, tw, th)
		}

		// Crisp remaining-copy pill badge (×4, ×3, ×2, ×1) tucked directly under each tile.
		pw, ph := 44, 22
		px := tx + (tw-pw)/2
		py := tileY + th + 6
		pillFill := color.NRGBA{14, 52, 38, 245}
		pillStroke := color.NRGBA{196, 164, 92, 190}
		pillText := color.NRGBA{250, 244, 224, 255}
		switch u.Remaining {
		case 4:
			pillFill = color.NRGBA{32, 74, 48, 250}
			pillStroke = color.NRGBA{246, 206, 86, 240}
			pillText = color.NRGBA{255, 232, 134, 255}
		case 1:
			pillFill = color.NRGBA{24, 42, 38, 235}
			pillStroke = color.NRGBA{134, 158, 148, 165}
			pillText = color.NRGBA{210, 222, 214, 235}
		}
		fillRoundedRect(dst, px, py, pw, ph, 11, pillFill)
		strokeRoundedRect(dst, px, py, pw, ph, 11, 1.2, pillStroke)
		drawTextCentered(dst, fmt.Sprintf("×%d", u.Remaining), float64(px+pw/2), float64(py+ph/2), 13, 1.5, pillText)
	}

	if overflow > 0 {
		bx := startX + shown*(tw+gap)
		by := tileY + 24
		fillRoundedRect(dst, bx, by, 58, 36, 18, color.NRGBA{18, 60, 44, 242})
		strokeRoundedRect(dst, bx, by, 58, 36, 18, 1.5, color.NRGBA{236, 198, 104, 230})
		drawTextCentered(dst, fmt.Sprintf("+%d", overflow), float64(bx+29), float64(by+18), 16, 1.8, color.NRGBA{255, 238, 180, 255})
	}
}

func drawHandRack(
	dst *image.NRGBA,
	sprites map[string]*image.NRGBA,
	handTiles []mahjongVisualTile,
	bestSet [mahjongTileTypes]bool,
	elevateBest bool,
	picked *MahjongTile,
	canvasH int,
) {
	n := len(handTiles)
	if n == 0 {
		return
	}
	w := dst.Bounds().Dx()
	tw, th := 88, 123
	gap := 5
	tsumoGap := 0
	if n == mahjongHandSize {
		tsumoGap = 34
	}
	totalW := n*tw + (n-1)*gap
	if tsumoGap > 0 {
		totalW += tsumoGap - gap
	}
	startX := (w - totalW) / 2
	baseY := canvasH - th - 58

	// Soft horizontal rack shelf shadow under the entire hand.
	drawRoundedShadow(dst, startX-14, baseY+th-14, totalW+28, 26, 13, 12, color.NRGBA{2, 12, 8, 135})

	// Subtle TSUMO indicator above the 14th drawn tile when not obscured by an elevated crown.
	pickedMarked := false
	for i, vt := range handTiles {
		x := startX + i*(tw+gap)
		if tsumoGap > 0 && i == n-1 {
			x += tsumoGap - gap
		}
		isBest := elevateBest && bestSet[vt.tile]
		y := baseY
		if isBest {
			y -= 18
		}

		if i == n-1 && tsumoGap > 0 && !isBest {
			drawTextCentered(dst, "TSUMO", float64(x+tw/2), float64(y-14), 11, 1.3, color.NRGBA{216, 186, 114, 185})
		}

		if isBest {
			// Warm gold highlight aura behind elevated optimal discard tile.
			drawSoftGlow(dst, float64(x+tw/2), float64(y+th/2), 62, 80, color.NRGBA{248, 206, 74, 135})
			strokeRoundedRect(dst, x-4, y-4, tw+8, th+8, 14, 2.5, color.NRGBA{252, 214, 88, 240})
			// Gold star/crown marker above elevated optimal tile.
			drawGoldCrown(dst, float64(x+tw/2), float64(y-19), 15, color.NRGBA{252, 214, 82, 255}, color.NRGBA{142, 90, 10, 255})
		}

		// Grounded drop shadow for each tile (deeper offset for elevated tiles!).
		shadowDY := 7
		if isBest {
			shadowDY = 18
		}
		drawRoundedShadow(dst, x+4, y+shadowDY, tw-6, th-6, 12, 9, color.NRGBA{2, 12, 8, 155})

		// Blit crisp 3D tile sprite.
		if sp := sprites[vt.spriteKey()]; sp != nil {
			blitScaled(dst, sp, x, y, tw, th)
		}

		// If user picked a suboptimal tile, draw a subtle coral accent indicator beneath one copy in hand.
		if picked != nil && !bestSet[*picked] && !pickedMarked && vt.tile == *picked {
			pickedMarked = true
			fillRoundedRect(dst, x+16, baseY+th+10, tw-32, 6, 3, color.NRGBA{244, 118, 98, 235})
		}
	}
}

func shantenCanvasLabel(shanten int) (string, color.NRGBA) {
	switch shanten {
	case -1:
		return "AGARI", color.NRGBA{112, 242, 178, 255}
	case 0:
		return "TENPAI", color.NRGBA{112, 242, 178, 255}
	case 1:
		return "1-SHANTEN", color.NRGBA{255, 224, 118, 255}
	case 2:
		return "2-SHANTEN", color.NRGBA{252, 246, 230, 255}
	case 3:
		return "3-SHANTEN", color.NRGBA{238, 232, 214, 255}
	default:
		return fmt.Sprintf("%d-SHANTEN", shanten), color.NRGBA{230, 224, 206, 255}
	}
}

func shantenShortUpper(shanten int) string {
	switch shanten {
	case -1:
		return "AGARI"
	case 0:
		return "TENPAI"
	default:
		return fmt.Sprintf("%d-SHANTEN", shanten)
	}
}

func bestDiscardCodesUpper(discards []MahjongDiscard) string {
	var parts []string
	for _, d := range discards {
		if d.Best {
			parts = append(parts, strings.ToUpper(d.Discard.String()))
		}
	}
	if len(parts) > 3 {
		return strings.Join(parts[:3], "/") + "+"
	}
	return strings.Join(parts, "/")
}

// ============================================================================
// Low-Level Pure-Go Drawing Primitives (Emerald Felt, Borders, Glow, Bilinear Blit)
// ============================================================================

func fillEmeraldFelt(dst *image.NRGBA, cxFrac, cyFrac, radScale float64) {
	b := dst.Bounds()
	w, h := b.Dx(), b.Dy()
	cx := float64(w) * cxFrac
	cy := float64(h) * cyFrac
	rx := float64(w) * radScale
	ry := float64(h) * (radScale * 1.15)
	invRx2 := 1.0 / (rx * rx)
	invRy2 := 1.0 / (ry * ry)

	// Center emerald (#1B6448) -> Mid (#134B36) -> Outer deep jade (#09261C)
	for y := 0; y < h; y++ {
		dy := float64(y) - cy
		dy2 := dy * dy * invRy2
		rowOff := y * dst.Stride
		for x := 0; x < w; x++ {
			dx := float64(x) - cx
			d := math.Sqrt(dx*dx*invRx2 + dy2)
			if d > 1.0 {
				d = 1.0
			}
			// Smooth ease curve for rich vignette.
			t := d * d * (3.0 - 2.0*d)

			// Subtle woven felt micro-texture (deterministic, zero allocation).
			weave := float64(((x*3+y*5)&7)-3) * 0.65
			if (x^y)&1 == 0 {
				weave += 0.9
			} else {
				weave -= 0.9
			}

			r := lerp(28, 9, t) + weave*0.6
			g := lerp(102, 40, t) + weave
			bl := lerp(74, 29, t) + weave*0.75

			off := rowOff + x*4
			dst.Pix[off+0] = clampByte(r)
			dst.Pix[off+1] = clampByte(g)
			dst.Pix[off+2] = clampByte(bl)
			dst.Pix[off+3] = 255
		}
	}
}

func drawTableFrame(dst *image.NRGBA) {
	b := dst.Bounds()
	w, h := b.Dx(), b.Dy()

	// Deep mahogany lacquer outer rail (12px).
	rail := 12
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if x >= rail && x < w-rail && y >= rail && y < h-rail {
				continue
			}
			// Edge distance for beveled mahogany rail sheen.
			edge := min(min(x, w-1-x), min(y, h-1-y))
			t := float64(edge) / float64(rail)
			r := lerp(24, 46, t)
			g := lerp(17, 32, t)
			bl := lerp(13, 22, t)
			off := y*dst.Stride + x*4
			dst.Pix[off+0] = clampByte(r)
			dst.Pix[off+1] = clampByte(g)
			dst.Pix[off+2] = clampByte(bl)
			dst.Pix[off+3] = 255
		}
	}

	// Inner rail drop shadow onto the felt.
	for i := 0; i < 10; i++ {
		alpha := uint8(float64(95) * math.Pow(1.0-float64(i)/10.0, 1.8))
		strokeRectSimple(dst, rail+i, rail+i, w-2*(rail+i), h-2*(rail+i), color.NRGBA{3, 12, 8, alpha})
	}

	// Warm antique-gold double border + corner ornaments.
	strokeRoundedRect(dst, 22, 22, w-44, h-44, 16, 2.0, color.NRGBA{216, 180, 98, 175})
	strokeRoundedRect(dst, 29, 29, w-58, h-58, 12, 1.0, color.NRGBA{216, 180, 98, 72})
	drawGoldCornerOrnaments(dst, 32, 32, w-64, h-64, 24, color.NRGBA{236, 202, 118, 210})
}

func drawGoldCornerOrnaments(dst *image.NRGBA, x, y, w, h, arm int, col color.NRGBA) {
	// Ornate L-shaped traditional Mahjong corner brackets with tiny diamond dots.
	corners := [][4]int{
		{x, y, 1, 1},
		{x + w, y, -1, 1},
		{x, y + h, 1, -1},
		{x + w, y + h, -1, -1},
	}
	for _, c := range corners {
		cx, cy, dx, dy := float64(c[0]), float64(c[1]), float64(c[2]), float64(c[3])
		drawLineAA(dst, cx, cy, cx+dx*float64(arm), cy, 2.2, col)
		drawLineAA(dst, cx, cy, cx, cy+dy*float64(arm), 2.2, col)
		fillCircleAA(dst, cx+dx*7, cy+dy*7, 2.2, col)
	}
}

func drawFeltDiamondWatermark(dst *image.NRGBA, cx, cy, r float64) {
	col := color.NRGBA{235, 210, 145, 22}
	drawLineAA(dst, cx, cy-r, cx+r*1.4, cy, 1.5, col)
	drawLineAA(dst, cx+r*1.4, cy, cx, cy+r, 1.5, col)
	drawLineAA(dst, cx, cy+r, cx-r*1.4, cy, 1.5, col)
	drawLineAA(dst, cx-r*1.4, cy, cx, cy-r, 1.5, col)
}

func strokeRectSimple(dst *image.NRGBA, x, y, w, h int, col color.NRGBA) {
	if w <= 0 || h <= 0 {
		return
	}
	for i := x; i < x+w; i++ {
		blendPixel(dst, i, y, col)
		blendPixel(dst, i, y+h-1, col)
	}
	for j := y + 1; j < y+h-1; j++ {
		blendPixel(dst, x, j, col)
		blendPixel(dst, x+w-1, j, col)
	}
}

func roundedRectSDF(px, py, cx, cy, halfW, halfH, radius float64) float64 {
	qx := math.Abs(px-cx) - (halfW - radius)
	qy := math.Abs(py-cy) - (halfH - radius)
	out := math.Hypot(max(qx, 0), max(qy, 0))
	in := min(max(qx, qy), 0)
	return out + in - radius
}

func fillRoundedRect(dst *image.NRGBA, x, y, w, h int, r float64, col color.NRGBA) {
	b := dst.Bounds()
	x0, y0 := max(b.Min.X, x-1), max(b.Min.Y, y-1)
	x1, y1 := min(b.Max.X, x+w+1), min(b.Max.Y, y+h+1)
	cx, cy := float64(x)+float64(w)/2, float64(y)+float64(h)/2
	hw, hh := float64(w)/2, float64(h)/2
	for py := y0; py < y1; py++ {
		for px := x0; px < x1; px++ {
			d := roundedRectSDF(float64(px)+0.5, float64(py)+0.5, cx, cy, hw, hh, r)
			if d < 0.7 {
				cov := clamp01(0.5 - d)
				if cov > 0 {
					c := col
					c.A = uint8(float64(col.A) * cov)
					blendPixel(dst, px, py, c)
				}
			}
		}
	}
}

func strokeRoundedRect(dst *image.NRGBA, x, y, w, h int, r, thickness float64, col color.NRGBA) {
	b := dst.Bounds()
	pad := int(math.Ceil(thickness)) + 2
	x0, y0 := max(b.Min.X, x-pad), max(b.Min.Y, y-pad)
	x1, y1 := min(b.Max.X, x+w+pad), min(b.Max.Y, y+h+pad)
	cx, cy := float64(x)+float64(w)/2, float64(y)+float64(h)/2
	hw, hh := float64(w)/2, float64(h)/2
	halfT := thickness / 2
	for py := y0; py < y1; py++ {
		for px := x0; px < x1; px++ {
			d := math.Abs(roundedRectSDF(float64(px)+0.5, float64(py)+0.5, cx, cy, hw, hh, r)) - halfT
			if d < 0.8 {
				cov := clamp01(0.5 - d)
				if cov > 0 {
					c := col
					c.A = uint8(float64(col.A) * cov)
					blendPixel(dst, px, py, c)
				}
			}
		}
	}
}

func drawRoundedShadow(dst *image.NRGBA, x, y, w, h int, r, feather float64, col color.NRGBA) {
	b := dst.Bounds()
	pad := int(math.Ceil(feather)) + 2
	x0, y0 := max(b.Min.X, x-pad), max(b.Min.Y, y-pad)
	x1, y1 := min(b.Max.X, x+w+pad), min(b.Max.Y, y+h+pad)
	cx, cy := float64(x)+float64(w)/2, float64(y)+float64(h)/2
	hw, hh := float64(w)/2, float64(h)/2
	for py := y0; py < y1; py++ {
		for px := x0; px < x1; px++ {
			d := roundedRectSDF(float64(px)+0.5, float64(py)+0.5, cx, cy, hw, hh, r)
			if d < feather {
				var cov float64
				if d <= 0 {
					cov = 1.0
				} else {
					t := 1.0 - d/feather
					cov = t * t
				}
				if cov > 0.005 {
					c := col
					c.A = uint8(float64(col.A) * cov)
					blendPixel(dst, px, py, c)
				}
			}
		}
	}
}

func drawSoftGlow(dst *image.NRGBA, cx, cy, rx, ry float64, col color.NRGBA) {
	b := dst.Bounds()
	x0, y0 := max(b.Min.X, int(cx-rx)-1), max(b.Min.Y, int(cy-ry)-1)
	x1, y1 := min(b.Max.X, int(cx+rx)+2), min(b.Max.Y, int(cy+ry)+2)
	invRx2, invRy2 := 1.0/(rx*rx), 1.0/(ry*ry)
	for py := y0; py < y1; py++ {
		dy := float64(py) + 0.5 - cy
		dy2 := dy * dy * invRy2
		for px := x0; px < x1; px++ {
			dx := float64(px) + 0.5 - cx
			d2 := dx*dx*invRx2 + dy2
			if d2 < 1.0 {
				t := 1.0 - math.Sqrt(d2)
				cov := t * t
				c := col
				c.A = uint8(float64(col.A) * cov)
				blendPixel(dst, px, py, c)
			}
		}
	}
}

func fillCircleAA(dst *image.NRGBA, cx, cy, r float64, col color.NRGBA) {
	b := dst.Bounds()
	x0, y0 := max(b.Min.X, int(cx-r)-2), max(b.Min.Y, int(cy-r)-2)
	x1, y1 := min(b.Max.X, int(cx+r)+3), min(b.Max.Y, int(cy+r)+3)
	for py := y0; py < y1; py++ {
		for px := x0; px < x1; px++ {
			d := math.Hypot(float64(px)+0.5-cx, float64(py)+0.5-cy) - r
			if d < 0.8 {
				cov := clamp01(0.5 - d)
				if cov > 0 {
					c := col
					c.A = uint8(float64(col.A) * cov)
					blendPixel(dst, px, py, c)
				}
			}
		}
	}
}

func drawLineAA(dst *image.NRGBA, x1, y1, x2, y2, width float64, col color.NRGBA) {
	b := dst.Bounds()
	halfW := width / 2
	pad := int(math.Ceil(halfW)) + 2
	minX := max(b.Min.X, int(math.Floor(min(x1, x2)))-pad)
	maxX := min(b.Max.X, int(math.Ceil(max(x1, x2)))+pad)
	minY := max(b.Min.Y, int(math.Floor(min(y1, y2)))-pad)
	maxY := min(b.Max.Y, int(math.Ceil(max(y1, y2)))+pad)
	for py := minY; py < maxY; py++ {
		for px := minX; px < maxX; px++ {
			d := distPointToSegment(float64(px)+0.5, float64(py)+0.5, x1, y1, x2, y2) - halfW
			if d < 0.8 {
				cov := clamp01(0.5 - d)
				if cov > 0 {
					c := col
					c.A = uint8(float64(col.A) * cov)
					blendPixel(dst, px, py, c)
				}
			}
		}
	}
}

func distPointToSegment(px, py, x1, y1, x2, y2 float64) float64 {
	dx, dy := x2-x1, y2-y1
	len2 := dx*dx + dy*dy
	if len2 < 1e-9 {
		return math.Hypot(px-x1, py-y1)
	}
	t := ((px-x1)*dx + (py-y1)*dy) / len2
	t = max(0, min(1, t))
	return math.Hypot(px-(x1+t*dx), py-(y1+t*dy))
}

func drawGoldStar(dst *image.NRGBA, cx, cy, r float64, fill, outline color.NRGBA) {
	var pts [10][2]float64
	for i := 0; i < 10; i++ {
		ang := -math.Pi/2 + float64(i)*math.Pi/5
		rad := r
		if i%2 == 1 {
			rad = r * 0.44
		}
		pts[i] = [2]float64{cx + math.Cos(ang)*rad, cy + math.Sin(ang)*rad}
	}
	fillPolygonAA(dst, pts[:], fill)
	for i := 0; i < 10; i++ {
		a, b := pts[i], pts[(i+1)%10]
		drawLineAA(dst, a[0], a[1], b[0], b[1], 1.4, outline)
	}
}

func drawGoldCrown(dst *image.NRGBA, cx, cy, size float64, fill, outline color.NRGBA) {
	// Sleek 3-peak crown with jewel tips above elevated optimal discard tiles.
	s := size
	pts := [][2]float64{
		{cx - s*0.92, cy + s*0.52},
		{cx - s*1.05, cy - s*0.42},
		{cx - s*0.42, cy + s*0.02},
		{cx, cy - s*0.72},
		{cx + s*0.42, cy + s*0.02},
		{cx + s*1.05, cy - s*0.42},
		{cx + s*0.92, cy + s*0.52},
	}
	fillPolygonAA(dst, pts, fill)
	for i := range pts {
		a, b := pts[i], pts[(i+1)%len(pts)]
		drawLineAA(dst, a[0], a[1], b[0], b[1], 1.5, outline)
	}
	fillCircleAA(dst, cx, cy-s*0.76, 2.3, color.NRGBA{255, 246, 200, 255})
	fillCircleAA(dst, cx-s*1.05, cy-s*0.46, 2.0, color.NRGBA{255, 246, 200, 255})
	fillCircleAA(dst, cx+s*1.05, cy-s*0.46, 2.0, color.NRGBA{255, 246, 200, 255})
}

func drawWarningDiamond(dst *image.NRGBA, cx, cy, r float64, col color.NRGBA) {
	pts := [][2]float64{
		{cx, cy - r},
		{cx + r, cy},
		{cx, cy + r},
		{cx - r, cy},
	}
	fillPolygonAA(dst, pts, col)
	// Crisp exclamation mark inside diamond.
	drawLineAA(dst, cx, cy-r*0.48, cx, cy+r*0.14, 2.8, color.NRGBA{18, 22, 20, 255})
	fillCircleAA(dst, cx, cy+r*0.48, 1.8, color.NRGBA{18, 22, 20, 255})
}

func fillPolygonAA(dst *image.NRGBA, pts [][2]float64, col color.NRGBA) {
	if len(pts) < 3 {
		return
	}
	minX, maxX := pts[0][0], pts[0][0]
	minY, maxY := pts[0][1], pts[0][1]
	for _, p := range pts[1:] {
		minX, maxX = min(minX, p[0]), max(maxX, p[0])
		minY, maxY = min(minY, p[1]), max(maxY, p[1])
	}
	b := dst.Bounds()
	x0, y0 := max(b.Min.X, int(math.Floor(minX))-1), max(b.Min.Y, int(math.Floor(minY))-1)
	x1, y1 := min(b.Max.X, int(math.Ceil(maxX))+2), min(b.Max.Y, int(math.Ceil(maxY))+2)

	// 2x2 supersampling inside bounding box for smooth polygon edges.
	const sub = 2
	offsets := [2]float64{0.25, 0.75}
	for py := y0; py < y1; py++ {
		for px := x0; px < x1; px++ {
			hits := 0
			for _, oy := range offsets {
				for _, ox := range offsets {
					if pointInPolygon(float64(px)+ox, float64(py)+oy, pts) {
						hits++
					}
				}
			}
			if hits > 0 {
				c := col
				c.A = uint8(int(col.A) * hits / (sub * sub))
				blendPixel(dst, px, py, c)
			}
		}
	}
}

func pointInPolygon(x, y float64, pts [][2]float64) bool {
	inside := false
	j := len(pts) - 1
	for i := range pts {
		xi, yi := pts[i][0], pts[i][1]
		xj, yj := pts[j][0], pts[j][1]
		if (yi > y) != (yj > y) && x < (xj-xi)*(y-yi)/(yj-yi)+xi {
			inside = !inside
		}
		j = i
	}
	return inside
}

// blitScaled draws src onto dst at (dx, dy, dw, dh) using premultiplied bilinear interpolation.
func blitScaled(dst, src *image.NRGBA, dx, dy, dw, dh int) {
	if src == nil || dw <= 0 || dh <= 0 {
		return
	}
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	db := dst.Bounds()

	for y := 0; y < dh; y++ {
		py := dy + y
		if py < db.Min.Y || py >= db.Max.Y {
			continue
		}
		sy := (float64(y)+0.5)*float64(sh)/float64(dh) - 0.5
		y0 := int(math.Floor(sy))
		fy := sy - float64(y0)
		y1 := y0 + 1
		y0 = max(0, min(sh-1, y0))
		y1 = max(0, min(sh-1, y1))

		for x := 0; x < dw; x++ {
			px := dx + x
			if px < db.Min.X || px >= db.Max.X {
				continue
			}
			sx := (float64(x)+0.5)*float64(sw)/float64(dw) - 0.5
			x0 := int(math.Floor(sx))
			fx := sx - float64(x0)
			x1 := x0 + 1
			x0 = max(0, min(sw-1, x0))
			x1 = max(0, min(sw-1, x1))

			c00 := sampleNRGBA(src, x0, y0)
			c10 := sampleNRGBA(src, x1, y0)
			c01 := sampleNRGBA(src, x0, y1)
			c11 := sampleNRGBA(src, x1, y1)

			w00 := (1 - fx) * (1 - fy)
			w10 := fx * (1 - fy)
			w01 := (1 - fx) * fy
			w11 := fx * fy

			a00, a10, a01, a11 := float64(c00.A), float64(c10.A), float64(c01.A), float64(c11.A)
			alpha := w00*a00 + w10*a10 + w01*a01 + w11*a11
			if alpha < 0.5 {
				continue
			}
			r := (w00*float64(c00.R)*a00 + w10*float64(c10.R)*a10 + w01*float64(c01.R)*a01 + w11*float64(c11.R)*a11) / alpha
			g := (w00*float64(c00.G)*a00 + w10*float64(c10.G)*a10 + w01*float64(c01.G)*a01 + w11*float64(c11.G)*a11) / alpha
			bl := (w00*float64(c00.B)*a00 + w10*float64(c10.B)*a10 + w01*float64(c01.B)*a01 + w11*float64(c11.B)*a11) / alpha

			blendPixel(dst, px, py, color.NRGBA{clampByte(r), clampByte(g), clampByte(bl), clampByte(alpha)})
		}
	}
}

func sampleNRGBA(src *image.NRGBA, x, y int) color.NRGBA {
	off := y*src.Stride + x*4
	return color.NRGBA{src.Pix[off], src.Pix[off+1], src.Pix[off+2], src.Pix[off+3]}
}

func blendPixel(dst *image.NRGBA, x, y int, src color.NRGBA) {
	if src.A == 0 {
		return
	}
	b := dst.Bounds()
	if x < b.Min.X || x >= b.Max.X || y < b.Min.Y || y >= b.Max.Y {
		return
	}
	off := y*dst.Stride + x*4
	if src.A == 255 {
		dst.Pix[off+0] = src.R
		dst.Pix[off+1] = src.G
		dst.Pix[off+2] = src.B
		dst.Pix[off+3] = 255
		return
	}
	sa := float64(src.A) / 255.0
	da := float64(dst.Pix[off+3]) / 255.0
	outA := sa + da*(1-sa)
	if outA <= 0 {
		return
	}
	dst.Pix[off+0] = clampByte((float64(src.R)*sa + float64(dst.Pix[off+0])*da*(1-sa)) / outA)
	dst.Pix[off+1] = clampByte((float64(src.G)*sa + float64(dst.Pix[off+1])*da*(1-sa)) / outA)
	dst.Pix[off+2] = clampByte((float64(src.B)*sa + float64(dst.Pix[off+2])*da*(1-sa)) / outA)
	dst.Pix[off+3] = clampByte(outA * 255.0)
}

func lerp(a, b, t float64) float64 { return a + (b-a)*t }

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func clampByte(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v + 0.5)
}

// ============================================================================
// Anti-Aliased Geometric Vector Font (Crisp at Every Size, Zero External Fonts)
// ============================================================================

type glyphStroke [][2]float64 // polyline in normalized [0..0.62] x [0..1.0] box

var vectorGlyphs = map[rune][]glyphStroke{
	'A': {{{0.04, 1.0}, {0.31, 0.0}, {0.58, 1.0}}, {{0.14, 0.66}, {0.48, 0.66}}},
	'B': {{{0.08, 1.0}, {0.08, 0.0}, {0.40, 0.0}, {0.52, 0.10}, {0.52, 0.36}, {0.40, 0.47}, {0.08, 0.47}}, {{0.40, 0.47}, {0.55, 0.58}, {0.55, 0.88}, {0.42, 1.0}, {0.08, 1.0}}},
	'C': {{{0.54, 0.18}, {0.42, 0.02}, {0.22, 0.02}, {0.08, 0.18}, {0.08, 0.82}, {0.22, 0.98}, {0.42, 0.98}, {0.54, 0.82}}},
	'D': {{{0.08, 1.0}, {0.08, 0.0}, {0.34, 0.0}, {0.54, 0.18}, {0.54, 0.82}, {0.34, 1.0}, {0.08, 1.0}}},
	'E': {{{0.52, 0.0}, {0.08, 0.0}, {0.08, 1.0}, {0.54, 1.0}}, {{0.08, 0.48}, {0.44, 0.48}}},
	'F': {{{0.52, 0.0}, {0.08, 0.0}, {0.08, 1.0}}, {{0.08, 0.48}, {0.44, 0.48}}},
	'G': {{{0.54, 0.18}, {0.42, 0.02}, {0.22, 0.02}, {0.08, 0.18}, {0.08, 0.82}, {0.22, 0.98}, {0.44, 0.98}, {0.54, 0.84}, {0.54, 0.54}, {0.34, 0.54}}},
	'H': {{{0.08, 0.0}, {0.08, 1.0}}, {{0.54, 0.0}, {0.54, 1.0}}, {{0.08, 0.48}, {0.54, 0.48}}},
	'I': {{{0.16, 0.0}, {0.42, 0.0}}, {{0.29, 0.0}, {0.29, 1.0}}, {{0.16, 1.0}, {0.42, 1.0}}},
	'J': {{{0.48, 0.0}, {0.48, 0.78}, {0.34, 0.98}, {0.16, 0.98}, {0.06, 0.82}}},
	'K': {{{0.08, 0.0}, {0.08, 1.0}}, {{0.54, 0.0}, {0.08, 0.52}, {0.56, 1.0}}},
	'L': {{{0.08, 0.0}, {0.08, 1.0}, {0.54, 1.0}}},
	'M': {{{0.04, 1.0}, {0.04, 0.0}, {0.31, 0.54}, {0.58, 0.0}, {0.58, 1.0}}},
	'N': {{{0.08, 1.0}, {0.08, 0.0}, {0.54, 1.0}, {0.54, 0.0}}},
	'O': {{{0.22, 0.02}, {0.40, 0.02}, {0.54, 0.18}, {0.54, 0.82}, {0.40, 0.98}, {0.22, 0.98}, {0.08, 0.82}, {0.08, 0.18}, {0.22, 0.02}}},
	'P': {{{0.08, 1.0}, {0.08, 0.0}, {0.40, 0.0}, {0.54, 0.12}, {0.54, 0.40}, {0.40, 0.52}, {0.08, 0.52}}},
	'Q': {{{0.22, 0.02}, {0.40, 0.02}, {0.54, 0.18}, {0.54, 0.82}, {0.40, 0.98}, {0.22, 0.98}, {0.08, 0.82}, {0.08, 0.18}, {0.22, 0.02}}, {{0.38, 0.74}, {0.58, 1.02}}},
	'R': {{{0.08, 1.0}, {0.08, 0.0}, {0.40, 0.0}, {0.54, 0.12}, {0.54, 0.38}, {0.40, 0.50}, {0.08, 0.50}}, {{0.34, 0.50}, {0.56, 1.0}}},
	'S': {{{0.52, 0.16}, {0.40, 0.02}, {0.20, 0.02}, {0.08, 0.16}, {0.08, 0.34}, {0.20, 0.46}, {0.42, 0.54}, {0.54, 0.66}, {0.54, 0.84}, {0.40, 0.98}, {0.20, 0.98}, {0.08, 0.84}}},
	'T': {{{0.04, 0.0}, {0.58, 0.0}}, {{0.31, 0.0}, {0.31, 1.0}}},
	'U': {{{0.08, 0.0}, {0.08, 0.80}, {0.22, 0.98}, {0.40, 0.98}, {0.54, 0.80}, {0.54, 0.0}}},
	'V': {{{0.04, 0.0}, {0.31, 1.0}, {0.58, 0.0}}},
	'W': {{{0.02, 0.0}, {0.14, 1.0}, {0.31, 0.44}, {0.48, 1.0}, {0.60, 0.0}}},
	'X': {{{0.06, 0.0}, {0.56, 1.0}}, {{0.56, 0.0}, {0.06, 1.0}}},
	'Y': {{{0.04, 0.0}, {0.31, 0.48}, {0.58, 0.0}}, {{0.31, 0.48}, {0.31, 1.0}}},
	'Z': {{{0.06, 0.0}, {0.56, 0.0}, {0.06, 1.0}, {0.56, 1.0}}},
	'0': {{{0.22, 0.02}, {0.40, 0.02}, {0.54, 0.18}, {0.54, 0.82}, {0.40, 0.98}, {0.22, 0.98}, {0.08, 0.82}, {0.08, 0.18}, {0.22, 0.02}}, {{0.16, 0.78}, {0.46, 0.22}}},
	'1': {{{0.16, 0.18}, {0.34, 0.0}, {0.34, 1.0}}, {{0.16, 1.0}, {0.50, 1.0}}},
	'2': {{{0.08, 0.20}, {0.20, 0.02}, {0.42, 0.02}, {0.54, 0.18}, {0.54, 0.36}, {0.08, 1.0}, {0.56, 1.0}}},
	'3': {{{0.08, 0.16}, {0.20, 0.02}, {0.42, 0.02}, {0.54, 0.16}, {0.54, 0.34}, {0.40, 0.47}, {0.24, 0.47}}, {{0.40, 0.47}, {0.54, 0.60}, {0.54, 0.84}, {0.40, 0.98}, {0.20, 0.98}, {0.08, 0.84}}},
	'4': {{{0.44, 1.0}, {0.44, 0.0}, {0.06, 0.68}, {0.58, 0.68}}},
	'5': {{{0.52, 0.0}, {0.10, 0.0}, {0.08, 0.44}, {0.38, 0.44}, {0.54, 0.58}, {0.54, 0.84}, {0.40, 0.98}, {0.20, 0.98}, {0.08, 0.86}}},
	'6': {{{0.48, 0.12}, {0.36, 0.02}, {0.20, 0.02}, {0.08, 0.20}, {0.08, 0.82}, {0.20, 0.98}, {0.42, 0.98}, {0.54, 0.84}, {0.54, 0.58}, {0.42, 0.46}, {0.20, 0.46}, {0.08, 0.58}}},
	'7': {{{0.06, 0.0}, {0.56, 0.0}, {0.22, 1.0}}},
	'8': {{{0.22, 0.47}, {0.10, 0.35}, {0.10, 0.14}, {0.22, 0.02}, {0.40, 0.02}, {0.52, 0.14}, {0.52, 0.35}, {0.40, 0.47}, {0.22, 0.47}, {0.08, 0.60}, {0.08, 0.84}, {0.22, 0.98}, {0.40, 0.98}, {0.54, 0.84}, {0.54, 0.60}, {0.40, 0.47}}},
	'9': {{{0.12, 0.88}, {0.24, 0.98}, {0.40, 0.98}, {0.54, 0.80}, {0.54, 0.18}, {0.42, 0.02}, {0.20, 0.02}, {0.08, 0.16}, {0.08, 0.40}, {0.20, 0.52}, {0.42, 0.52}, {0.54, 0.40}}},
	'-': {{{0.10, 0.52}, {0.52, 0.52}}},
	'+': {{{0.10, 0.52}, {0.52, 0.52}}, {{0.31, 0.28}, {0.31, 0.76}}},
	'×': {{{0.12, 0.28}, {0.50, 0.74}}, {{0.50, 0.28}, {0.12, 0.74}}},
	'/': {{{0.48, 0.02}, {0.14, 0.98}}},
	'(': {{{0.42, 0.0}, {0.24, 0.22}, {0.20, 0.50}, {0.24, 0.78}, {0.42, 1.0}}},
	')': {{{0.20, 0.0}, {0.38, 0.22}, {0.42, 0.50}, {0.38, 0.78}, {0.20, 1.0}}},
	':': {{{0.31, 0.30}, {0.31, 0.34}}, {{0.31, 0.72}, {0.31, 0.76}}},
	'·': {{{0.31, 0.48}, {0.31, 0.52}}},
	'.': {{{0.31, 0.90}, {0.31, 0.94}}},
	',': {{{0.32, 0.86}, {0.24, 1.04}}},
}

func glyphAdvance(r rune) float64 {
	switch r {
	case ' ':
		return 0.44
	case '·', '.', ':', ',', '(', ')':
		return 0.50
	case 'I':
		return 0.58
	case 'M', 'W':
		return 0.80
	default:
		return 0.76
	}
}

func measureVectorText(s string, height float64) float64 {
	if s == "" {
		return 0
	}
	w := 0.0
	for _, r := range s {
		w += glyphAdvance(r) * height
	}
	return w - 0.12*height
}

func drawTextCentered(dst *image.NRGBA, s string, cx, cy, height, strokeW float64, col color.NRGBA) {
	tw := measureVectorText(s, height)
	drawTextLeft(dst, s, cx-tw/2, cy, height, strokeW, col)
}

func drawTextLeft(dst *image.NRGBA, s string, x, cy, height, strokeW float64, col color.NRGBA) {
	topY := cy - height/2
	curX := x
	for _, r := range strings.ToUpper(s) {
		if r == ' ' {
			curX += glyphAdvance(r) * height
			continue
		}
		if r == '·' || r == '.' {
			fillCircleAA(dst, curX+0.24*height, topY+0.52*height, strokeW*0.95, col)
			curX += glyphAdvance(r) * height
			continue
		}
		if r == ':' {
			fillCircleAA(dst, curX+0.24*height, topY+0.32*height, strokeW*0.85, col)
			fillCircleAA(dst, curX+0.24*height, topY+0.72*height, strokeW*0.85, col)
			curX += glyphAdvance(r) * height
			continue
		}
		strokes, ok := vectorGlyphs[r]
		if !ok {
			curX += glyphAdvance(r) * height
			continue
		}
		for _, poly := range strokes {
			for i := 0; i < len(poly)-1; i++ {
				x1 := curX + poly[i][0]*height
				y1 := topY + poly[i][1]*height
				x2 := curX + poly[i+1][0]*height
				y2 := topY + poly[i+1][1]*height
				drawLineAA(dst, x1, y1, x2, y2, strokeW, col)
			}
		}
		curX += glyphAdvance(r) * height
	}
}
