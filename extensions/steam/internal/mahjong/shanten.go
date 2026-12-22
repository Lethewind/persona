package mahjong

// Shanten returns the minimum shanten of a parsed 13- or 14-tile closed hand.
func Shanten(hand Hand) int {
	engine := make(solver)
	return engine.shanten(hand)
}

// A standard hand needs missing tiles from four melds and a pair. Solve each
// suit for all allocations of those groups, then combine the cheapest ones.
// Counting missing tiles in legal target shapes rules out fifth-copy waits.
type shape [5][2]distance // melds, pair

type distance struct {
	missing   uint8
	improving uint64
}

func (d *distance) consider(candidate distance) {
	if candidate.missing < d.missing {
		*d = candidate
	} else if candidate.missing == d.missing {
		d.improving |= candidate.improving
	}
}

// The suffix mask starts one rank after the tile being placed.
func (d distance) withRank(missing uint8) distance {
	d.missing += missing
	d.improving <<= 1
	if missing > 0 {
		d.improving |= 1
	}
	return d
}

func emptyShape() shape {
	none := distance{missing: HandSize + 1}
	return shape{
		{none, none}, {none, none}, {none, none}, {none, none}, {none, none},
	}
}

type suitKey struct {
	counts   uint32
	ranks    uint8
	incoming uint8
	next     uint8
	numbered bool
}

type solver map[suitKey]shape

// Backtrack rank by rank. Sequences started at earlier ranks reserve copies
// at the current and next ranks. Memoize the remaining suffix across discards.
func (s solver) suit(key suitKey) shape {
	if cost, ok := s[key]; ok {
		return cost
	}
	cost := emptyShape()
	if key.ranks == 0 {
		cost[0][0] = distance{}
		return cost
	}
	maxStarts := 0
	if key.numbered && key.ranks >= 3 {
		maxStarts = Copies - int(key.incoming)
	}
	available := int(key.counts & 7)
	for starts := 0; starts <= maxStarts; starts++ {
		suffix := s.suit(suitKey{
			counts: key.counts >> 3, ranks: key.ranks - 1, numbered: key.numbered,
			incoming: key.next + uint8(starts), next: uint8(starts),
		})
		used := int(key.incoming) + starts
		missing := uint8(max(0, used-available))
		pairCost := uint8(max(0, used+2-available))
		tripletCost := uint8(max(0, used+3-available))
		for m := 0; m+starts <= 4; m++ {
			best := &cost[m+starts]
			best[0].consider(suffix[m][0].withRank(missing))
			best[1].consider(suffix[m][1].withRank(missing))
			if used+2 <= Copies {
				best[1].consider(suffix[m][0].withRank(pairCost))
			}
			if used+3 <= Copies && m+starts < 4 {
				withTriplet := &cost[m+starts+1]
				withTriplet[0].consider(suffix[m][0].withRank(tripletCost))
				withTriplet[1].consider(suffix[m][1].withRank(tripletCost))
			}
		}
	}
	s[key] = cost
	return cost
}

func (s solver) standard(hand Hand) distance {
	total := emptyShape()
	total[0][0] = distance{}
	for suit := range Suits {
		start := suit * 9
		ranks := hand[start:min(start+9, len(hand))]
		var counts uint32
		for i, n := range ranks {
			counts |= uint32(n) << (3 * i)
		}
		local := s.suit(suitKey{counts: counts, ranks: uint8(len(ranks)), numbered: suit < 3})
		next := emptyShape()
		for m := range total {
			for add := 0; add <= 4-m; add++ {
				for p := range total[m] {
					for q := 0; q <= 1-p; q++ {
						prior, group := total[m][p], local[add][q]
						next[m+add][p+q].consider(distance{
							missing:   prior.missing + group.missing,
							improving: prior.improving | group.improving<<start,
						})
					}
				}
			}
		}
		total = next
	}
	return total[4][1]
}

func (s solver) shanten(hand Hand) int {
	return min(int(s.standard(hand).missing)-1, specialShanten(hand))
}

func specialShanten(hand Hand) int {
	pairs, kinds, orphans, orphanPair := 0, 0, 0, 0
	for tile, count := range hand {
		if count == 0 {
			continue
		}
		kinds++
		if count >= 2 {
			pairs++
		}
		if tile >= 27 || tile%9 == 0 || tile%9 == 8 {
			orphans++
			if count >= 2 {
				orphanPair = 1
			}
		}
	}
	sevenPairs := 6 - pairs + max(0, 7-kinds)
	thirteenOrphans := 13 - orphans - orphanPair
	return min(sevenPairs, thirteenOrphans)
}
