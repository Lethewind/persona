package store

import (
	"image"

	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/rig"
)

var contractExpressions = []string{"smile", "surprised", "thinking", "blink", "nod", "tilt", "eyes_wide"}

// packImage fetches a referenced image; the rig stores images keyed by the
// pack.json relative path.
func packImage(p *rig.Pack, path string) *image.NRGBA {
	if p == nil || p.Images == nil {
		return nil
	}
	if img, ok := p.Images[path]; ok {
		return img
	}
	// Tolerate implementations that key by a cleaned or base path.
	if img, ok := p.Images[cleanKey(path)]; ok {
		return img
	}
	return nil
}

func cleanKey(path string) string {
	return path
}

// packWarnings computes the import warnings for a loaded pack.
func (s *Store) packWarnings(p *rig.Pack, kind, prefix string) []Problem {
	var warnings []Problem
	w, h := p.W, p.H
	if w > s.limits.WorkSide || h > s.limits.WorkSide {
		warnings = append(warnings, problem("scaled_copy", nil, map[string]any{
			"got": dims(w, h), "limit": s.limits.WorkSide,
		}))
	}
	warnings = append(warnings, s.alphaWarnings(p, kind, prefix)...)
	warnings = append(warnings, s.eyeWarnings(p)...)
	supported := rig.Expressions(p)
	supportedSet := map[string]bool{}
	for _, e := range supported {
		supportedSet[e] = true
	}
	var missing []string
	for _, e := range contractExpressions {
		if !supportedSet[e] {
			missing = append(missing, e)
		}
	}
	if len(missing) > 0 {
		needKind := "pack"
		if kind == "parts" {
			needKind = "parts"
		}
		needs := expressionNeeds[needKind]
		var order []string
		groups := map[string][]string{}
		for _, e := range missing {
			need := needs[e]
			if _, ok := groups[need]; !ok {
				order = append(order, need)
			}
			groups[need] = append(groups[need], e)
		}
		var parts []string
		for _, need := range order {
			text := expressionList(groups[need])
			if need != "" {
				text += "（要有" + need + "）"
			}
			parts = append(parts, text)
		}
		yes := expressionList(supported)
		if yes == "" {
			yes = "无"
		}
		warnings = append(warnings, problem("expressions", nil, map[string]any{
			"yes": yes, "no": joinNames(parts),
		}))
	}
	return warnings
}

// fullyOpaque reports whether every alpha byte is 255.
func fullyOpaque(img *image.NRGBA) bool {
	if img == nil {
		return false
	}
	for i := 3; i < len(img.Pix); i += 4 {
		if img.Pix[i] != 255 {
			return false
		}
	}
	return true
}

func (s *Store) alphaWarnings(p *rig.Pack, kind, prefix string) []Problem {
	type item struct {
		group string
		name  string
		path  string
	}
	var items []item
	groupItems := map[string][]item{}
	groupOrder := []string{}
	add := func(group, name, path string) {
		img := packImage(p, path)
		if fullyOpaque(img) {
			if _, ok := groupItems[group]; !ok {
				groupOrder = append(groupOrder, group)
			}
			it := item{group: group, name: name, path: path}
			groupItems[group] = append(groupItems[group], it)
			items = append(items, it)
		}
	}
	_ = items
	for vi := 0; vi < len(p.Variants()); vi++ {
		parts := p.VariantParts(vi)
		if eyes, ok := parts["eyes"].([]any); ok {
			for _, e := range eyes {
				eye := asMap(e)
				if eye == nil {
					continue
				}
				states := asMap(eye["states"])
				for state, pathV := range states {
					add("眼睛图", eyeStateName(state), asString(pathV))
				}
			}
		}
		if mouth := asMap(parts["mouth"]); mouth != nil {
			for shape, pathV := range asMap(mouth["shapes"]) {
				add("嘴型图", shape, asString(pathV))
			}
		}
		if brows := asMap(parts["brows"]); brows != nil {
			for state, pathV := range asMap(brows["states"]) {
				add("眉毛图", state, asString(pathV))
			}
		}
		if overlays := asMap(parts["overlays"]); overlays != nil {
			for name, oV := range overlays {
				o := asMap(oV)
				if o != nil {
					add("叠加图", name, asString(o["image"]))
				}
			}
		}
	}
	var out []Problem
	for _, group := range groupOrder {
		gi := groupItems[group]
		names := []string{}
		seen := map[string]bool{}
		for _, it := range gi {
			if !seen[it.name] {
				seen[it.name] = true
				names = append(names, it.name)
			}
		}
		var file any
		if kind != "parts" {
			file = prefix + gi[0].path
		}
		out = append(out, problem("no_alpha", file, map[string]any{
			"what": group + "（" + joinNames(names) + "）",
		}))
	}
	return out
}

// columnEdges returns the first and last column containing an alpha >= 32
// pixel.
func columnEdges(img *image.NRGBA) (int, int, bool) {
	if img == nil {
		return 0, 0, false
	}
	bounds := img.Bounds()
	first, last := -1, -1
	for x := bounds.Min.X; x < bounds.Max.X; x++ {
		hit := false
		for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
			i := y*img.Stride + x*4 + 3
			if i >= 0 && i < len(img.Pix) && img.Pix[i] >= 32 {
				hit = true
				break
			}
		}
		if hit {
			if first < 0 {
				first = x
			}
			last = x
		}
	}
	if first < 0 {
		return 0, 0, false
	}
	return first, last, true
}

func (s *Store) eyeWarnings(p *rig.Pack) []Problem {
	parts := asMap(p.Spec["parts"])
	var eyes []any
	if parts != nil {
		eyes = asList(parts["eyes"])
	}
	var out []Problem
	for _, e := range eyes {
		eye := asMap(e)
		if eye == nil {
			continue
		}
		rect := asList(eye["rect"])
		var rectW float64
		if len(rect) == 4 {
			rectW, _ = jsonNumber(rect[2])
		}
		states := asMap(eye["states"])
		edges := func(state string) (int, int, bool) {
			path, ok := states[state].(string)
			if !ok {
				return 0, 0, false
			}
			return columnEdges(packImage(p, path))
		}
		ref0, ref1, ok := edges("open")
		if !ok {
			continue
		}
		limit := 6.0
		if f := 0.04 * rectW; f > limit {
			limit = f
		}
		for _, state := range []string{"half", "closed"} {
			e0, e1, ok := edges(state)
			if !ok {
				continue
			}
			d0 := e0 - ref0
			if d0 < 0 {
				d0 = -d0
			}
			d1 := e1 - ref1
			if d1 < 0 {
				d1 = -d1
			}
			diff := d0
			if d1 > diff {
				diff = d1
			}
			if float64(diff) > limit {
				out = append(out, problem("eye_bounds", nil, map[string]any{
					"state": eyeStateName(state), "px": diff,
				}))
			}
		}
	}
	return out
}
