package mahjong

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
)

const (
	TileTypes = 34
	Copies    = 4
	HandSize  = 14
	Suits     = "mpsz"
)

// Tile indexes 1m–9m, 1p–9p, 1s–9s and 1z–7z in that order.
type Tile uint8

func (t Tile) String() string {
	return string([]byte{'1' + byte(t%9), Suits[t/9]})
}

func (t Tile) MarshalText() ([]byte, error) { return []byte(t.String()), nil }

type Hand [TileTypes]uint8

func ParseHand(code string) (Hand, error) {
	hand, count, err := ParseTiles(code)
	if err != nil {
		return Hand{}, err
	}
	if count != HandSize-1 && count != HandSize {
		return Hand{}, fmt.Errorf("expected 13 or 14 tiles, got %d", count)
	}
	return hand, nil
}

func ParseTiles(code string) (Hand, int, error) {
	var hand Hand
	var digits [TileTypes * Copies]byte
	count, pending := 0, 0
	for _, r := range code {
		if unicode.IsSpace(r) {
			continue
		}
		if r >= '0' && r <= '9' {
			if count+pending == len(digits) {
				return Hand{}, 0, errors.New("too many Mahjong tiles")
			}
			digits[pending] = byte(r - '0')
			pending++
			continue
		}
		suit := strings.IndexRune(Suits, r)
		if suit < 0 || pending == 0 {
			return Hand{}, 0, fmt.Errorf("unexpected %q in MPSZ tile code", r)
		}
		for _, digit := range digits[:pending] {
			if suit == 3 && (digit == 0 || digit > 7) {
				return Hand{}, 0, errors.New("honors must be numbered 1z–7z")
			}
			if digit == 0 {
				digit = 5
			}
			tile := suit*9 + int(digit) - 1
			hand[tile]++
			if hand[tile] > Copies {
				return Hand{}, 0, fmt.Errorf("more than four copies of %s", Tile(tile))
			}
		}
		count += pending
		pending = 0
	}
	if pending != 0 {
		return Hand{}, 0, errors.New("missing suit after MPSZ digits")
	}
	return hand, count, nil
}

func (hand Hand) ValidateVisible(visible Hand) error {
	for tile, count := range hand {
		if count+visible[tile] > Copies {
			return fmt.Errorf("hand and visible tiles exceed four copies of %s", Tile(tile))
		}
	}
	return nil
}

func (h Hand) MPSZ() string {
	var code strings.Builder
	for suit := range Suits {
		start := code.Len()
		offset := suit * 9
		for rank, count := range h[offset:min(offset+9, len(h))] {
			for range count {
				code.WriteByte('1' + byte(rank))
			}
		}
		if code.Len() > start {
			code.WriteByte(Suits[suit])
		}
	}
	return code.String()
}

func ParseTile(code string) (Tile, bool) {
	hand, count, err := ParseTiles(strings.TrimSpace(code))
	if err != nil || count != 1 {
		return 0, false
	}
	for tile, n := range hand {
		if n == 1 {
			return Tile(tile), true
		}
	}
	return 0, false
}
