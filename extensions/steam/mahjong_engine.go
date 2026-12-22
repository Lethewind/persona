package main

import (
	"math/rand"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/mahjong"
)

const (
	mahjongTileTypes = mahjong.TileTypes
	mahjongCopies    = mahjong.Copies
	mahjongHandSize  = mahjong.HandSize
	mahjongSuits     = mahjong.Suits
)

type (
	MahjongTile     = mahjong.Tile
	MahjongHand     = mahjong.Hand
	MahjongUkeire   = mahjong.Ukeire
	MahjongDiscard  = mahjong.Discard
	MahjongAnalysis = mahjong.Analysis
)

func ParseMahjongHand(code string) (MahjongHand, error) {
	return mahjong.ParseHand(code)
}

func parseMahjongTiles(code string) (MahjongHand, int, error) {
	return mahjong.ParseTiles(code)
}

func parseSingleMahjongTile(code string) (MahjongTile, bool) {
	return mahjong.ParseTile(code)
}

func MahjongShanten(hand MahjongHand) int {
	return mahjong.Shanten(hand)
}

func AnalyzeMahjongHand(code, visibleCode string) (MahjongAnalysis, error) {
	return mahjong.AnalyzeHand(code, visibleCode)
}

func analyzeMahjong13TileHand(hand, visible MahjongHand) (int, int, []MahjongUkeire) {
	return mahjong.AnalyzeDraws(hand, visible)
}

func analyzeMahjong14TileHand(hand, visible MahjongHand) MahjongAnalysis {
	return mahjong.AnalyzeDiscards(hand, visible)
}

func GenerateMahjongDrill(rng *rand.Rand) (MahjongAnalysis, error) {
	return mahjong.GenerateDrill(rng)
}
