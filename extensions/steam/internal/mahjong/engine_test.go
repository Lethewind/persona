package mahjong

import (
	"math/rand"
	"reflect"
	"testing"
)

func TestMahjongHandMPSZ(t *testing.T) {
	hand, err := ParseHand(" 721z 760s 540p 312m 21z\t")
	if err != nil {
		t.Fatal(err)
	}
	if got := hand.MPSZ(); got != "123m455p567s11227z" {
		t.Fatalf("canonical hand = %q", got)
	}
	redFives, err := ParseHand("1230m456p789s1122z")
	if err != nil || redFives[4] != 1 {
		t.Fatalf("red man five = %v, %v", redFives, err)
	}
	for _, code := range []string{
		"", "123m456p789s112z", "123m456p789s112233z", "123m456p789x1122z",
		"123m456p789s11228z", "123m456p789s11220z", "123m456p789s1122",
		"123mm456p789s1122z", "00055m456p789s11z", "123m456p789s11111z",
	} {
		if _, err := ParseHand(code); err == nil {
			t.Errorf("accepted invalid hand %q", code)
		}
	}
}

func TestMahjongShanten(t *testing.T) {
	for _, tt := range []struct {
		name string
		hand string
		want int
	}{
		{"standard win", "123m456p789s11122z", -1},
		{"ryanmen tenpai", "12345m456p789s11z", 0},
		{"kanchan tenpai", "12346m456p789s11z", 0},
		{"one shanten", "456m24p45s1122233z", 1},
		{"seven pairs win", "1122m3344p5566s77z", -1},
		{"seven pairs tenpai", "1122m3344p5566s7z", 0},
		{"a quad is one pair", "111122m3344p55s6z", 2},
		{"orphans win", "119m19p19s1234567z", -1},
		{"orphans thirteen-sided tenpai", "19m19p19s1234567z", 0},
		{"orphans single wait", "119m19p19s123456z", 0},
		{"a fifth copy cannot complete a pair", "1111m222p333s111z", 1},
		{"four copies can be used across sequences", "111123m456p789s1z", 0},
		{"multiple overlapping sequences", "111122223333m11z", -1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			hand, err := ParseHand(tt.hand)
			if err != nil {
				t.Fatal(err)
			}
			if got := Shanten(hand); got != tt.want {
				t.Errorf("shanten(%q) = %d, want %d", tt.hand, got, tt.want)
			}
		})
	}
}

func TestMahjongWWYDRanksDiscards(t *testing.T) {
	result, err := AnalyzeHand("456m24p45s1122233z", "")
	if err != nil {
		t.Fatal(err)
	}
	if result.Shanten != 1 || len(result.Discards) != 10 {
		t.Fatalf("bad analysis: %+v", result)
	}
	want := []Discard{
		{Discard: 10, Shanten: 1, UkeireCount: 12, UkeireTiles: []Ukeire{{20, 4}, {23, 4}, {27, 2}, {29, 2}}, Best: true},
		{Discard: 12, Shanten: 1, UkeireCount: 12, UkeireTiles: []Ukeire{{20, 4}, {23, 4}, {27, 2}, {29, 2}}, Best: true},
		{Discard: 27, Shanten: 1, UkeireCount: 12, UkeireTiles: []Ukeire{{11, 4}, {20, 4}, {23, 4}}},
		{Discard: 29, Shanten: 1, UkeireCount: 12, UkeireTiles: []Ukeire{{11, 4}, {20, 4}, {23, 4}}},
	}
	if !reflect.DeepEqual(result.Discards[:len(want)], want) {
		t.Fatalf("top discards = %+v, want %+v", result.Discards[:len(want)], want)
	}
	kanchan := discardFor(t, result, 21)
	if kanchan.Shanten != 1 || kanchan.UkeireCount != 8 || kanchan.Best {
		t.Fatalf("retaining kanchan = %+v", kanchan)
	}
}

func TestMahjongWWYDVisibleCopies(t *testing.T) {
	const hand = "12345m456p789s112z"
	for _, tt := range []struct {
		visible string
		count   int
		tiles   []Ukeire
	}{
		{"", 7, []Ukeire{{2, 3}, {5, 4}}},
		{"33m666m", 2, []Ukeire{{2, 1}, {5, 1}}},
		{"3336666m", 0, []Ukeire{}},
	} {
		result, err := AnalyzeHand(hand, tt.visible)
		if err != nil {
			t.Fatal(err)
		}
		discard := discardFor(t, result, 28)
		if discard.Shanten != 0 || discard.UkeireCount != tt.count || !reflect.DeepEqual(discard.UkeireTiles, tt.tiles) {
			t.Errorf("visible %q: %+v", tt.visible, discard)
		}
	}
	winning, err := AnalyzeHand("123m456p789s11122z", "22z")
	if err != nil {
		t.Fatal(err)
	}
	discard := discardFor(t, winning, 28)
	if winning.Shanten != -1 || discard.Shanten != 0 || discard.UkeireCount != 0 {
		t.Fatalf("discarded fourth copy: %+v", discard)
	}
	for _, visible := range []string{"3333m", "0000m", "55555p", "9z"} {
		if _, err := AnalyzeHand(hand, visible); err == nil {
			t.Errorf("accepted invalid visible tiles %q", visible)
		}
	}
	if _, err := AnalyzeHand("12345m456p789s11z", ""); err == nil {
		t.Error("accepted a 13-tile hand for a discard analysis")
	}
}

func TestMahjongWWYDSpecialHands(t *testing.T) {
	for _, tt := range []struct {
		hand    string
		discard Tile
		want    []Ukeire
	}{
		{"1122m3344p5566s17z", 27, []Ukeire{{33, 3}}},
		{"129m19p19s1234567z", 1, []Ukeire{
			{0, 3}, {8, 3}, {9, 3}, {17, 3}, {18, 3}, {26, 3}, {27, 3}, {28, 3},
			{29, 3}, {30, 3}, {31, 3}, {32, 3}, {33, 3},
		}},
	} {
		result, err := AnalyzeHand(tt.hand, "")
		if err != nil {
			t.Fatal(err)
		}
		discard := discardFor(t, result, tt.discard)
		if discard.Shanten != 0 || !discard.Best || !reflect.DeepEqual(discard.UkeireTiles, tt.want) {
			t.Errorf("%s: %+v", tt.hand, discard)
		}
	}
}

func TestMahjongWWYDUkeireMatchesTrialDraws(t *testing.T) {
	for _, code := range []string{
		"11235789m346p189s", "455667m2246p3344s", "1122m3344p5566s17z",
		"129m19p19s1234567z", "1111m222p333s1112z",
	} {
		t.Run(code, func(t *testing.T) {
			result, err := AnalyzeHand(code, "")
			if err != nil {
				t.Fatal(err)
			}
			hand, err := ParseHand(code)
			if err != nil {
				t.Fatal(err)
			}
			engine := make(solver)
			for _, option := range result.Discards {
				after := hand
				after[option.Discard]--
				wantShanten := engine.shanten(after)
				wantTiles := []Ukeire{}
				wantCount := 0
				for tile, count := range hand {
					if count == Copies {
						continue
					}
					after[tile]++
					if engine.shanten(after) < wantShanten {
						copies := Copies - int(count)
						wantTiles = append(wantTiles, Ukeire{Tile(tile), copies})
						wantCount += copies
					}
					after[tile]--
				}
				if option.Shanten != wantShanten || option.UkeireCount != wantCount || !reflect.DeepEqual(option.UkeireTiles, wantTiles) {
					t.Errorf("discard %s: got %+v, want shanten %d and draws %v", option.Discard, option, wantShanten, wantTiles)
				}
			}
		})
	}
}

func discardFor(t *testing.T, result Analysis, tile Tile) Discard {
	t.Helper()
	for _, option := range result.Discards {
		if option.Discard == tile {
			return option
		}
	}
	t.Fatalf("no discard %v in %v", tile, result)
	return Discard{}
}

func TestGenerateMahjongDrill(t *testing.T) {
	for _, seed := range []int64{4, 42, 1609} {
		drill, err := GenerateDrill(rand.New(rand.NewSource(seed)))
		if err != nil {
			t.Fatal(err)
		}
		if drill.Shanten < 1 || drill.Shanten > 3 || !drill.Discards[0].Best || drill.Discards[len(drill.Discards)-1].Best {
			t.Fatalf("unusable drill: %+v", drill)
		}
		again, err := GenerateDrill(rand.New(rand.NewSource(seed)))
		if err != nil || !reflect.DeepEqual(again, drill) {
			t.Fatalf("seed %d generated a different drill: %+v, %v", seed, again, err)
		}
		review, err := AnalyzeHand(drill.Hand, "")
		if err != nil || !reflect.DeepEqual(review, drill) {
			t.Fatalf("generated analysis differs from manual analysis: %+v, %v", review, err)
		}
	}
}

func BenchmarkMahjongWWYD(b *testing.B) {
	for _, hand := range []string{"456m24p45s1122233z", "123456789m12344p", "11235789m346p189s", "129m19p19s1234567z"} {
		b.Run(hand, func(b *testing.B) {
			for b.Loop() {
				if _, err := AnalyzeHand(hand, ""); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
