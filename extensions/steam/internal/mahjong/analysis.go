package mahjong

import (
	"cmp"
	"errors"
	"fmt"
	"math/rand"
	"slices"
)

type Ukeire struct {
	Tile      Tile `json:"tile"`
	Remaining int  `json:"remaining"`
}

type Discard struct {
	Discard     Tile     `json:"discard"`
	Shanten     int      `json:"shanten"`
	UkeireCount int      `json:"ukeire_count"`
	UkeireTiles []Ukeire `json:"ukeire_tiles"`
	Best        bool     `json:"best"`
}

type Analysis struct {
	Hand     string    `json:"hand"`
	Shanten  int       `json:"shanten"`
	Discards []Discard `json:"discards"`
}

func AnalyzeDraws(hand, visible Hand) (shanten int, ukeireCount int, ukeireTiles []Ukeire) {
	engine := make(solver)
	shanten = engine.shanten(hand)
	ukeireTiles = []Ukeire{}
	for tile, count := range hand {
		copies := Copies - int(count) - int(visible[tile])
		if copies <= 0 {
			continue
		}
		hand[tile]++
		if engine.shanten(hand) < shanten {
			ukeireCount += copies
			ukeireTiles = append(ukeireTiles, Ukeire{
				Tile:      Tile(tile),
				Remaining: copies,
			})
		}
		hand[tile]--
	}
	return shanten, ukeireCount, ukeireTiles
}

func AnalyzeHand(code, visibleCode string) (Analysis, error) {
	hand, count, err := ParseTiles(code)
	if err != nil {
		return Analysis{}, err
	}
	if count != HandSize {
		return Analysis{}, fmt.Errorf("discard analysis needs 14 tiles, got %d", count)
	}
	visible, _, err := ParseTiles(visibleCode)
	if err != nil {
		return Analysis{}, fmt.Errorf("visible tiles: %w", err)
	}
	if err := hand.ValidateVisible(visible); err != nil {
		return Analysis{}, err
	}
	return AnalyzeDiscards(hand, visible), nil
}

func AnalyzeDiscards(hand, visible Hand) Analysis {
	engine := make(solver)
	return engine.analyze(hand, visible, engine.shanten(hand))
}

func (s solver) analyze(hand, visible Hand, shanten int) Analysis {
	result := Analysis{
		Hand: hand.MPSZ(), Shanten: shanten, Discards: make([]Discard, 0, HandSize),
	}
	var remaining Hand
	for tile, count := range hand {
		// The discarded tile stays visible, so the original hand determines availability.
		remaining[tile] = Copies - count - visible[tile]
	}
	for discard, count := range hand {
		if count == 0 {
			continue
		}
		hand[discard]--
		standard := s.standard(hand)
		standardShanten := int(standard.missing) - 1
		option := Discard{
			Discard: Tile(discard), Shanten: min(standardShanten, specialShanten(hand)), UkeireTiles: []Ukeire{},
		}
		for tile, copies := range remaining {
			if copies == 0 {
				continue
			}
			hand[tile]++
			// A draw lowers standard shanten exactly when it fills a missing
			// tile in at least one closest legal completion.
			standardAfterDraw := standardShanten
			if standard.improving&(uint64(1)<<tile) != 0 {
				standardAfterDraw--
			}
			if min(standardAfterDraw, specialShanten(hand)) < option.Shanten {
				option.UkeireCount += int(copies)
				option.UkeireTiles = append(option.UkeireTiles, Ukeire{Tile(tile), int(copies)})
			}
			hand[tile]--
		}
		hand[discard]++
		result.Discards = append(result.Discards, option)
	}
	// The options start in tile order. Stable sorting leaves equally good
	// discards in that order and lets all such discards count as optimal.
	slices.SortStableFunc(result.Discards, compareDiscards)
	for i := range result.Discards {
		result.Discards[i].Best = compareDiscards(result.Discards[i], result.Discards[0]) == 0
	}
	return result
}

func compareDiscards(a, b Discard) int {
	if order := cmp.Compare(a.Shanten, b.Shanten); order != 0 {
		return order
	}
	if order := cmp.Compare(b.UkeireCount, a.UkeireCount); order != 0 {
		return order
	}
	return cmp.Compare(len(b.UkeireTiles), len(a.UkeireTiles))
}

// GenerateDrill draws uniformly without replacement until it finds a
// 1–3 shanten hand with a meaningful difference between discard options.
func GenerateDrill(rng *rand.Rand) (Analysis, error) {
	engine := make(solver)
	for range 32 {
		var wall [TileTypes * Copies]Tile
		for i := range wall {
			wall[i] = Tile(i / Copies)
		}
		var hand Hand
		for i := range HandSize {
			j := i + rng.Intn(len(wall)-i)
			wall[i], wall[j] = wall[j], wall[i]
			hand[wall[i]]++
		}
		clear(engine)
		shanten := engine.shanten(hand)
		if shanten < 1 || shanten > 3 {
			continue
		}
		result := engine.analyze(hand, Hand{}, shanten)
		if !result.Discards[len(result.Discards)-1].Best {
			return result, nil
		}
	}
	return Analysis{}, errors.New("could not draw a Mahjong drill in 32 attempts")
}
