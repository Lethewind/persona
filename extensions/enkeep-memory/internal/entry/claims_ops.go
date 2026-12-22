package entry

import (
	"errors"
	"sort"
	"strings"
)

// HasUnit reports whether any group in c holds sightings from unit.
func (c *Claims) HasUnit(unit string) bool {
	if c == nil {
		return false
	}
	unit = strings.TrimSpace(unit)
	if unit == "" {
		return false
	}
	for _, g := range c.G {
		ui := sort.Search(len(g.U), func(i int) bool { return g.U[i].R >= unit })
		if ui < len(g.U) && g.U[ui].R == unit {
			return true
		}
	}
	return false
}

// HasUnitDay reports whether any group in c holds a sighting of (unit, day).
func (c *Claims) HasUnitDay(unit, day string) bool {
	if c == nil {
		return false
	}
	unit = strings.TrimSpace(unit)
	day = claimDay(day)
	if unit == "" {
		return false
	}
	dn, ok := claimDayNum(day)
	if !ok {
		return false
	}
	single := day + ":0"
	for _, g := range c.G {
		ui := sort.Search(len(g.U), func(i int) bool { return g.U[i].R >= unit })
		if ui == len(g.U) || g.U[ui].R != unit {
			continue
		}
		if claimUnitHasDay(g.U[ui], day, single, dn) {
			return true
		}
	}
	return false
}

func claimUnitHasDay(u ClaimUnit, day, single string, dn int) bool {
	for _, x := range u.X {
		if x.D == single {
			return true
		}
		if len(x.D) >= 10 && x.D[:10] > day {
			continue
		}
		if mustClaimDays(x.D).has(dn) {
			return true
		}
	}
	if u.C != "" {
		if u.C == single {
			return true
		}
		if len(u.C) < 10 || u.C[:10] <= day {
			if mustClaimDays(u.C).has(dn) {
				return true
			}
		}
	}
	return false
}

// Units returns the sorted distinct unit references present across all groups in c.
func (c *Claims) Units() []string {
	if c == nil || len(c.G) == 0 {
		return nil
	}
	if len(c.G) == 1 {
		u := c.G[0].U
		if len(u) == 0 {
			return nil
		}
		out := make([]string, len(u))
		for i := range u {
			out[i] = u[i].R
		}
		return out
	}
	seen := make(map[string]struct{})
	for _, g := range c.G {
		for _, u := range g.U {
			seen[u.R] = struct{}{}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for r := range seen {
		out = append(out, r)
	}
	sort.Strings(out)
	return out
}

// UnitsOnDay returns the sorted distinct unit references that have a sighting
// on day in any group of c.
func (c *Claims) UnitsOnDay(day string) []string {
	if c == nil || len(c.G) == 0 {
		return nil
	}
	day = claimDay(day)
	dn, ok := claimDayNum(day)
	if !ok {
		return nil
	}
	single := day + ":0"
	var seen map[string]struct{}
	var out []string
	for _, g := range c.G {
		for _, u := range g.U {
			if !claimUnitHasDay(u, day, single, dn) {
				continue
			}
			if len(c.G) == 1 {
				out = append(out, u.R)
				continue
			}
			if seen == nil {
				seen = make(map[string]struct{})
			}
			seen[u.R] = struct{}{}
		}
	}
	if len(c.G) == 1 {
		return out
	}
	if len(seen) == 0 {
		return nil
	}
	out = make([]string, 0, len(seen))
	for r := range seen {
		out = append(out, r)
	}
	sort.Strings(out)
	return out
}

// ClaimUnitDays returns all sorted calendar days ("YYYY-MM-DD") present in u's
// coordinate day sets.
func ClaimUnitDays(u ClaimUnit) []string {
	runs := unitDays(u)
	if len(runs) == 0 {
		return nil
	}
	var out []string
	for _, r := range runs {
		for dn := r[0]; dn <= r[1]; dn++ {
			out = append(out, claimDayOf(dn))
		}
	}
	return out
}

// RestrictClaimsToUnitDays returns a well-formed clone of src retaining only
// (unit, day) sightings present in keepDays (keyed by "<unit>\x00<YYYY-MM-DD>").
// Original per-group Dg flags are preserved so extracting a slice does not
// spuriously degrade untouched legacy groups. Returns nil if no group holds a
// kept sighting (and src is not rejected).
func RestrictClaimsToUnitDays(src *Claims, keepDays map[string]bool) *Claims {
	if src == nil || len(keepDays) == 0 || src.V < 1 || src.V > ClaimsVersion {
		return nil
	}
	origDg := make(map[string]bool, len(src.G))
	for _, g := range src.G {
		origDg[g.ID] = g.Dg
	}
	cp := src.Clone()
	type unitDay struct {
		unit string
		day  string
	}
	var drop []unitDay
	seen := map[unitDay]bool{}
	for _, g := range cp.G {
		for _, u := range g.U {
			for _, day := range ClaimUnitDays(u) {
				if !keepDays[u.R+"\x00"+day] {
					ud := unitDay{unit: u.R, day: day}
					if !seen[ud] {
						seen[ud] = true
						drop = append(drop, ud)
					}
				}
			}
		}
	}
	for _, ud := range drop {
		_, _ = cp.ForgetDay(ud.unit, ud.day)
	}
	kept := cp.G[:0]
	for _, g := range cp.G {
		if len(g.U) == 0 {
			continue
		}
		g.Dg = origDg[g.ID]
		g.Tr = 0
		kept = append(kept, g)
	}
	cp.G = kept
	cp.Seen = ""
	if len(cp.G) == 0 && !cp.Rejected() {
		return nil
	}
	return cp
}

// RestrictClaimsToUnitDay returns a well-formed clone of src retaining only
// sightings of (unit, day), or nil if src holds none.
func RestrictClaimsToUnitDay(src *Claims, unit, day string) *Claims {
	unit = strings.TrimSpace(unit)
	day = claimDay(day)
	if src == nil || unit == "" || day == "" {
		return nil
	}
	return RestrictClaimsToUnitDays(src, map[string]bool{unit + "\x00" + day: true})
}

// intersect returns the sorted disjoint runs present in both d and e.
func (d claimDays) intersect(e claimDays) claimDays {
	if len(d) == 0 || len(e) == 0 {
		return nil
	}
	var out claimDays
	i, j := 0, 0
	for i < len(d) && j < len(e) {
		lo := d[i][0]
		if e[j][0] > lo {
			lo = e[j][0]
		}
		hi := d[i][1]
		if e[j][1] < hi {
			hi = e[j][1]
		}
		if lo <= hi {
			out = append(out, [2]int{lo, hi})
		}
		if d[i][1] < e[j][1] {
			i++
		} else {
			j++
		}
	}
	return out
}

// ForgetEra removes every coordinate whose Era matches era, strips references
// to those coordinates from every unit, intersects each unit's change days
// with its remaining days, compacts remaining coordinates, and drops empty
// units or empty non-truncated groups. A legacy group that loses sightings is
// marked degraded. The caller updates Seen after pruning Entry.Evidence.
func (c *Claims) ForgetEra(era string) (bool, error) {
	if c == nil {
		return false, nil
	}
	if c.V < 1 || c.V > ClaimsVersion {
		return false, ErrClaimsVersion
	}
	era = strings.TrimSpace(era)
	if era == "" {
		return false, errors.New("claims: forget era is empty")
	}
	changed := false
	kept := c.G[:0]
	for _, g := range c.G {
		drop := make([]bool, len(g.P))
		anyDrop := false
		for i, p := range g.P {
			if p.Era == era {
				drop[i] = true
				anyDrop = true
			}
		}
		if !anyDrop {
			kept = append(kept, g)
			continue
		}
		touched := false
		nu := make([]ClaimUnit, 0, len(g.U))
		for _, u := range g.U {
			nx := make([]ClaimUnitCoord, 0, len(u.X))
			unitDropped := false
			for _, x := range u.X {
				if x.I >= 0 && x.I < len(drop) && drop[x.I] {
					unitDropped = true
					continue
				}
				nx = append(nx, x)
			}
			if unitDropped {
				touched = true
			}
			if len(nx) == 0 {
				continue
			}
			u.X = nx
			if unitDropped && u.C != "" {
				all := unitDays(u)
				u.C = mustClaimDays(u.C).intersect(all).encode()
			}
			nu = append(nu, u)
		}
		changed = true
		g.U = nu
		g = compactGroup(g)
		if touched && g.K.Ss == ClaimLegacy {
			g.Dg = true
		}
		if len(g.U) == 0 && g.Tr == 0 {
			continue
		}
		kept = append(kept, g)
	}
	c.G = kept
	return changed, nil
}
