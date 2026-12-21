package materialalgo

import (
	"slices"
	"strconv"

	"github.com/nwverse/persona/server/extensions/recording/minutesalgo"
)

// DropUnlistedPhotos takes out of m the items citing a photo that is not
// listed in b (deleted, or trimmed away, while the model wrote them); the
// actions are numbered again.
func DropUnlistedPhotos(m *Minutes, b PhotoBook) {
	DropPhotos(m, func(n int) bool { return indexPhoto(&b, n) < 0 })
}

// DropPhotos takes out of m the items citing a photo gone says goes (all four
// sections), and the overview's bullets and conclusions citing it (an empty
// topic and group go with them, the overview once no topic is left); the
// actions are numbered again, each keeping its to-do, and settled debates
// remap any outcome.decision index into the remaining decisions. Debates cite
// transcript lines only, so they stay. Not for a trimmed recording, whose
// minutes stay as they are. Ported verbatim from writers.dropPhotos.
func DropPhotos(m *Minutes, gone func(n int) bool) {
	cites := func(n int) bool { return n > 0 && gone(n) }
	m.Points = slices.DeleteFunc(m.Points, func(x Point) bool { return cites(x.Photo) })
	var keptDecisions []Point
	remap := make([]int, len(m.Decisions))
	for i, d := range m.Decisions {
		if cites(d.Photo) {
			remap[i] = -1
			continue
		}
		remap[i] = len(keptDecisions)
		keptDecisions = append(keptDecisions, d)
	}
	m.Decisions = keptDecisions
	minutesalgo.RemapDebateDecisions(m.Debates, remap)
	m.Actions = slices.DeleteFunc(m.Actions, func(x Action) bool { return cites(x.Photo) })
	m.Open = slices.DeleteFunc(m.Open, func(x Item) bool { return cites(x.Photo) })
	dropOverviewPhotos(m, cites)
	for i := range m.Actions {
		m.Actions[i].ID = ActionID("a" + strconv.Itoa(i+1))
	}
}

// dropOverviewPhotos takes the bullets and conclusions citing a photo gone says
// goes out of m's overview, then re-applies the topic/group rules (the items
// they mirror are DropPhotos').
func dropOverviewPhotos(m *Minutes, cites func(n int) bool) {
	o := m.Overview
	if o == nil {
		return
	}
	o.Conclusions = slices.DeleteFunc(o.Conclusions, func(c minutesalgo.CardConclusion) bool { return cites(c.Photo) })
	for gi := range o.Groups {
		for ti := range o.Groups[gi].Topics {
			t := &o.Groups[gi].Topics[ti]
			t.Bullets = slices.DeleteFunc(t.Bullets, func(b minutesalgo.CardBullet) bool { return cites(b.Photo) })
		}
	}
	m.Overview = minutesalgo.NormalizeOverview(o)
}
