package importer

import (
	"math"
	"math/big"
	"sort"
)

// impRoundNDigits rounds the exact binary value of v to n decimal places
// with ties to even, matching Python's round(v, n) (which rounds the
// float's exact value rather than v*10^n as a rounded float).
func impRoundNDigits(v float64, n int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return v
	}
	neg := v < 0
	if neg {
		v = -v
	}
	r := new(big.Rat).SetFloat64(v)
	scaleInt := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n)), nil)
	scaled := new(big.Rat).Mul(r, new(big.Rat).SetInt(scaleInt))
	num := new(big.Int).Set(scaled.Num())
	den := scaled.Denom()
	q := new(big.Int).Quo(num, den)
	rem := new(big.Int).Mod(num, den)
	twiceRem := new(big.Int).Mul(rem, big.NewInt(2))
	cmp := twiceRem.Cmp(den)
	if cmp > 0 || (cmp == 0 && q.Bit(0) == 1) {
		q.Add(q, big.NewInt(1))
	}
	out := float64(new(big.Int).Set(q).Int64()) / float64(scaleInt.Int64())
	if neg {
		return -out
	}
	return out
}

// impRound2 rounds to two decimals with Python's round() tie-to-even rule.
func impRound2(v float64) float64 { return impRoundNDigits(v, 2) }

// impRound1 rounds to one decimal with tie-to-even.
func impRound1(v float64) float64 { return impRoundNDigits(v, 1) }

// impRoundHalf rounds to the nearest half pixel with tie-to-even
// (Python round(v*2)/2).
func impRoundHalf(v float64) float64 {
	return math.RoundToEven(v*2) / 2
}

// deriveRig computes rig defaults from the eye and mouth rects using the
// heuristics documented in PACK_FORMAT.md 10.5.
func deriveRig(canvasW, canvasH int, eyeRects [][4]int, mouthRect [4]int) Doc {
	ex0 := eyeRects[0][0]
	ex1 := eyeRects[0][0] + eyeRects[0][2]
	ey0 := eyeRects[0][1]
	ey1 := eyeRects[0][1] + eyeRects[0][3]
	for _, r := range eyeRects[1:] {
		if r[0] < ex0 {
			ex0 = r[0]
		}
		if r[0]+r[2] > ex1 {
			ex1 = r[0] + r[2]
		}
		if r[1] < ey0 {
			ey0 = r[1]
		}
		if r[1]+r[3] > ey1 {
			ey1 = r[1] + r[3]
		}
	}
	mx, my, mw, mh := mouthRect[0], mouthRect[1], mouthRect[2], mouthRect[3]
	my1 := my + mh
	fh := math.Max(float64(my1-ey0), 8)
	cx := ((float64(ex0)+float64(ex1))/2 + (float64(mx) + float64(mw)/2)) / 2
	mid := (float64(ey0) + float64(my1)) / 2
	ew := float64(ex1 - ex0)
	bodyTop := math.Min(float64(my1)+0.26*fh, float64(canvasH)-1.0)
	pinMargin := int(math.Max(1, impRoundNDigits(16*float64(minInt(canvasW, canvasH))/512, 0)))

	return Doc{
		"regions": Doc{
			"head": Doc{
				"ellipse": []any{
					impRound2(cx),
					impRound2(mid - 0.085*fh),
					impRound2(math.Max(0.55*ew, 0.75*fh)),
					impRound2(0.93 * fh),
				},
				"feather": impRound2(0.25 * fh),
			},
			"face": Doc{
				"ellipse": []any{
					impRound2(cx),
					impRound2(mid - 0.03*fh),
					impRound2(math.Max(0.375*ew, 0.5*fh)),
					impRound2(0.56 * fh),
				},
				"feather": impRound2(0.2 * fh),
			},
			"body": Doc{
				"rect":    []any{0, impRound2(bodyTop), canvasW, impRound2(float64(canvasH) - bodyTop)},
				"feather": impRound2(0.34 * fh),
			},
		},
		"neck": []any{
			impRound2(math.Min(math.Max(cx, 0), float64(canvasW-1))),
			impRound2(math.Min(float64(my1)+0.34*fh, float64(canvasH-1))),
		},
		"pin_margin": pinMargin,
		"head": Doc{
			"turn_px":      impRound2(0.017 * fh),
			"face_turn_px": impRound2(0.04 * fh),
		},
		"breath": Doc{
			"amp_px": impRound2(0.009 * fh),
		},
		"deformers": Doc{
			"smile_corners": []any{
				Doc{
					"at":     []any{impRound2(float64(mx) + 0.05*float64(mw)), impRound2(float64(my) + 0.42*float64(mh))},
					"radius": impRound2(float64(mw) / 4),
					"move":   []any{impRound2(-0.006 * fh), impRound2(-0.017 * fh)},
				},
				Doc{
					"at":     []any{impRound2(float64(mx) + 0.95*float64(mw)), impRound2(float64(my) + 0.42*float64(mh))},
					"radius": impRound2(float64(mw) / 4),
					"move":   []any{impRound2(0.006 * fh), impRound2(-0.017 * fh)},
				},
			},
		},
	}
}

// deriveIris derives iris centres and range from the eye openings. clip is
// the thresholdable opening plane (a mask or the open sprite's alpha); rect
// is the eye rect in canvas coordinates; irisW/irisH are the stored iris
// image dimensions.
func deriveIris(plane []byte, planeW, planeH int, rect [4]int, irisW, irisH int) ([][2]float64, [2]float64, error) {
	comps := impConnectedComponents(plane, planeW, planeH, 128)
	if len(comps) == 0 {
		return nil, [2]float64{}, impFail("iris: cannot derive iris centres: the open eye has no opaque area (give iris.centers)")
	}
	largest := 0
	for _, c := range comps {
		if c.Area > largest {
			largest = c.Area
		}
	}
	kept := make([]impComponent, 0, len(comps))
	for _, c := range comps {
		if float64(c.Area) >= 0.1*float64(largest) {
			kept = append(kept, c)
		}
	}
	sort.Slice(kept, func(i, j int) bool {
		ci := float64(kept[i].SumX) / float64(kept[i].Area)
		cj := float64(kept[j].SumX) / float64(kept[j].Area)
		return ci < cj
	})
	rxSum, rySum := 0.0, 0.0
	centers := make([][2]float64, len(kept))
	for i, c := range kept {
		cx := float64(c.SumX) / float64(c.Area)
		cy := float64(c.SumY) / float64(c.Area)
		centers[i] = [2]float64{
			impRoundHalf(float64(rect[0]) + cx),
			impRoundHalf(float64(rect[1]) + cy),
		}
		rxSum += float64(c.MaxX - c.MinX + 1 - irisW)
		rySum += float64(c.MaxY - c.MinY + 1 - irisH)
	}
	rx := rxSum / float64(len(kept)) / 4
	ry := rySum / float64(len(kept)) / 4
	rng := [2]float64{
		impRound1(math.Max(1.0, rx)),
		impRound1(math.Max(1.0, ry)),
	}
	return centers, rng, nil
}

// deriveExpressions builds the default contract looks from what the pack has
// (PACK_FORMAT.md 10.6).
func deriveExpressions(eyeStates, mouthShapes, browStates, overlays, deformers map[string]bool, hasIris bool) Doc {
	looks := []struct {
		name string
		look Doc
	}{
		{"smile", Doc{
			"eyes":       impOptString("smile", eyeStates),
			"mouth_rest": impOptString("smile", mouthShapes),
			"overlays":   impOptOverlay("blush", overlays),
			"deform":     impOptDeform("smile_corners", deformers),
		}},
		{"surprised", Doc{
			"eyes":  impOptString("wide", eyeStates),
			"brows": impOptString("up", browStates),
		}},
		{"thinking", Doc{
			"brows": impOptString("knit", browStates),
			"gaze":  impOptGaze(hasIris),
		}},
		{"eyes_wide", Doc{
			"eyes":  impOptString("wide", eyeStates),
			"brows": impOptString("up", browStates),
		}},
	}
	out := Doc{}
	for _, l := range looks {
		look := Doc{}
		for k, v := range l.look {
			if v != nil {
				look[k] = v
			}
		}
		if len(look) > 0 {
			out[l.name] = look
		}
	}
	return out
}

func impOptString(name string, set map[string]bool) any {
	if set[name] {
		return name
	}
	return nil
}

func impOptOverlay(name string, set map[string]bool) any {
	if set[name] {
		return Doc{name: 0.8}
	}
	return nil
}

func impOptDeform(name string, set map[string]bool) any {
	if set[name] {
		return Doc{name: 1}
	}
	return nil
}

func impOptGaze(hasIris bool) any {
	if hasIris {
		return []any{0.7, -0.8}
	}
	return nil
}

// impMergeRig merges a rig override over the derived rig: regions, head,
// breath and deformers merge key by key (region/deformer entries replace
// whole), every other key replaces.
func impMergeRig(base, over Doc) Doc {
	out := Doc{}
	for k, v := range base {
		out[k] = v
	}
	mergeKeys := map[string]bool{"regions": true, "head": true, "breath": true, "deformers": true}
	for k, v := range over {
		if mergeKeys[k] {
			if vm, ok := v.(Doc); ok {
				if bm, ok := out[k].(Doc); ok {
					merged := Doc{}
					for bk, bv := range bm {
						merged[bk] = bv
					}
					for vk, vv := range vm {
						merged[vk] = vv
					}
					out[k] = merged
					continue
				}
			}
		}
		out[k] = v
	}
	return out
}
