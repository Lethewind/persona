package importer

import (
	"image"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// buildVariants assembles the variants list: the default --base first,
// then the RECTS.json entries. The first RECTS entry may omit "base" and
// only name the default variant.
func buildVariants(b *impBuilder, src *impSources, doc Doc, o Options, baseImg *image.NRGBA,
	canvasW, canvasH int, eyeParts []*impEyePart, parts Doc) ([]any, error) {
	vdocAny, hasVariants := doc["variants"]
	if !hasVariants {
		vdocAny = []any{}
	}
	vdoc, ok := vdocAny.([]any)
	if !ok {
		return nil, impFail("RECTS.json: variants: expected a list, got %s", impShow(vdocAny))
	}
	defaultEntry := Doc{"id": "base", "label": "Default"}
	first := 0
	if len(vdoc) > 0 {
		if firstEntry, ok := vdoc[0].(Doc); ok {
			if _, hasBase := firstEntry["base"]; !hasBase {
				d, err := impObj(vdoc[0], "variants[0] (the default variant: --base)", "id", "label", "background")
				if err != nil {
					return nil, err
				}
				for k, v := range d {
					if !impIsExtensionKey(k) {
						defaultEntry[k] = v
					}
				}
				first = 1
			}
		}
	}
	baseRel, err := b.add("base.png", baseImg)
	if err != nil {
		return nil, err
	}
	defaultEntry["base"] = baseRel
	variants := []any{defaultEntry}
	rectsDir, _ := filepath.Abs(filepath.Dir(o.Rects))
	for i := first; i < len(vdoc); i++ {
		f := "variants[" + itoaStr(i) + "]"
		v, err := impObj(vdoc[i], f, "id", "label", "base", "background", "parts")
		if err != nil {
			return nil, err
		}
		vidAny, hasID := v["id"]
		baseAny, hasBase := v["base"]
		if !hasBase || !hasID {
			return nil, impFail("RECTS.json: %s: needs an id and a base (only the first entry may omit base)", f)
		}
		vid, ok := vidAny.(string)
		if !ok || !impVariantRE.MatchString(vid) {
			return nil, impFail("RECTS.json: %s.id: expected a variant id (%s), got %s",
				f, impVariantRE.String(), impShow(vidAny))
		}
		baseName, err := impFile(baseAny, f+".base")
		if err != nil {
			return nil, err
		}
		// Python os.path.join resets to an absolute second argument.
		var vbase string
		if filepath.IsAbs(filepath.FromSlash(baseName)) {
			vbase = filepath.FromSlash(baseName)
		} else {
			vbase = filepath.Join(rectsDir, filepath.FromSlash(baseName))
		}
		if st, err := os.Stat(vbase); err != nil || st.IsDir() {
			vbase = src.full(baseName)
		}
		img, err := src.load(vbase, f+".base")
		if err != nil {
			return nil, err
		}
		if img.Bounds().Dx() != canvasW || img.Bounds().Dy() != canvasH {
			return nil, impFail("%s (%s.base): image is %dx%d, expected %dx%d (the canvas)",
				vbase, f, img.Bounds().Dx(), img.Bounds().Dy(), canvasW, canvasH)
		}
		entry := Doc{}
		for _, k := range []string{"id", "label", "background"} {
			if val, ok := v[k]; ok {
				entry[k] = val
			}
		}
		baseOut, err := b.add("variants/"+vid+"/base.png", img)
		if err != nil {
			return nil, err
		}
		entry["base"] = baseOut
		partsRaw, hasParts := v["parts"]
		if !hasParts {
			partsRaw = Doc{}
		}
		entryParts, err := variantOverrides(b, src, partsRaw, vid, eyeParts, parts, f)
		if err != nil {
			return nil, err
		}
		if len(entryParts) > 0 {
			entry["parts"] = entryParts
		}
		variants = append(variants, entry)
	}
	return variants, nil
}

// variantOverrides collects a variant's sprite overrides: explicit parts in
// the RECTS.json entry plus files found under SPRITE_DIR/variants/<id>/.
func variantOverrides(b *impBuilder, src *impSources, givenAny any, vid string,
	eyeParts []*impEyePart, parts Doc, field string) (Doc, error) {
	given, err := impObj(givenAny, field+".parts", "eyes", "mouth", "brows", "overlays")
	if err != nil {
		return nil, err
	}
	sub := "variants/" + vid + "/"
	out := Doc{}
	for _, key := range []string{"brows", "overlays"} {
		if _, inGiven := given[key]; inGiven {
			if _, inParts := parts[key]; !inParts {
				return nil, impFail("RECTS.json: %s.parts.%s: the default variant has no %s to override", field, key, key)
			}
		}
	}

	take := func(rel string, rect [4]int, f, outRel string, asMask bool) (string, error) {
		img, err := src.load(rel, f)
		if err != nil {
			return "", err
		}
		cut, err := b.fit(img, rect, f, rel)
		if err != nil {
			return "", err
		}
		var outImg any = cut
		if asMask {
			outImg = impMaskFromRGBA(cut)
		}
		return b.add(sub+outRel, outImg)
	}

	eyesGiven := []any{}
	if eg, ok := given["eyes"]; ok {
		if l, ok := eg.([]any); ok {
			eyesGiven = l
		} else {
			eyesGiven = []any{eg}
		}
	}
	names := make([]string, len(eyeParts))
	for i, p := range eyeParts {
		names[i] = p.name
	}
	for i, e0 := range eyesGiven {
		if _, err := impObj(e0, field+".parts.eyes["+itoaStr(i)+"]", "name", "states", "iris"); err != nil {
			return nil, err
		}
		e := e0.(Doc)
		if nv, ok := e["name"]; ok {
			if ns, ok := nv.(string); !ok || !stringInSlice(ns, names) {
				return nil, impFail("RECTS.json: %s.parts.eyes[%d].name: expected an eye part name (%s), got %s",
					field, i, strings.Join(names, ", "), impShow(nv))
			}
		} else if i >= len(names) {
			return nil, impFail("RECTS.json: %s.parts.eyes: more entries than eye parts (%d)", field, len(names))
		}
	}
	eyeOut := []any{}
	for i, part := range eyeParts {
		name := part.name
		var g Doc
		for _, e0 := range eyesGiven {
			e := e0.(Doc)
			if en, ok := e["name"].(string); ok && en == name {
				g = e
				break
			}
		}
		if g == nil && i < len(eyesGiven) {
			if eg, ok := eyesGiven[i].(Doc); ok {
				if _, hasName := eg["name"]; !hasName {
					g = eg
				}
			}
		}
		if g == nil {
			g = Doc{}
		}
		discAll, err := src.discover(name, sub, impReservedRE, "")
		if err != nil {
			return nil, err
		}
		disc := map[string]string{}
		for k, v := range discAll {
			if _, ok := part.states[k]; ok {
				disc[k] = v
			}
		}
		files, err := impFiles(g["states"], field+".parts.eyes["+itoaStr(i)+"].states", disc)
		if err != nil {
			return nil, err
		}
		entry := Doc{}
		stateDoc := Doc{}
		for _, state := range impSortedKeys(files) {
			rel := files[state]
			if _, ok := part.states[state]; !ok {
				return nil, impFail("%s (%s): eye state %q is not in the default variant", src.full(rel), field, state)
			}
			outRel, err := take(rel, part.rect, field+".eyes."+state, part.states[state], false)
			if err != nil {
				return nil, err
			}
			stateDoc[state] = outRel
		}
		if len(stateDoc) > 0 {
			entry["states"] = stateDoc
		}
		if _, irisGiven := g["iris"]; irisGiven && part.iris == nil {
			return nil, impFail("RECTS.json: %s.parts.eyes[%d].iris: eye part %q has no iris to override",
				field, i, name)
		}
		if part.iris != nil {
			irisDisc, err := src.discover(name, sub, nil, "")
			if err != nil {
				return nil, err
			}
			irisGivenRaw, hasIrisGiven := g["iris"]
			if !hasIrisGiven {
				irisGivenRaw = Doc{}
			}
			ig, err := impObj(irisGivenRaw, field+".parts.eyes["+itoaStr(i)+"].iris", "image", "clip", "over")
			if err != nil {
				return nil, err
			}
			var rel string
			if iv, ok := ig["image"]; ok {
				rel, err = impFile(iv, field+".parts.eyes["+itoaStr(i)+"].iris.image")
				if err != nil {
					return nil, err
				}
			} else if r, ok := irisDisc["iris"]; ok {
				rel = r
			}
			irisEntry := Doc{}
			if rel != "" {
				img, err := src.load(rel, field+".iris.image")
				if err != nil {
					return nil, err
				}
				imgOut, _, err := impIrisImage(img, part.rect, b.w, b.h, src.full(rel)+" ("+field+".iris.image)")
				if err != nil {
					return nil, err
				}
				irisImageRel := part.iris["image"].(string)
				outRel, err := b.add(sub+irisImageRel, imgOut)
				if err != nil {
					return nil, err
				}
				irisEntry["image"] = outRel
			}
			for _, key := range []string{"clip", "over"} {
				discK := map[string]string{}
				prefix := key + "_"
				for k, v := range irisDisc {
					if strings.HasPrefix(k, prefix) {
						discK[k[len(prefix):]] = v
					}
				}
				if v, ok := irisDisc[key]; ok {
					if _, exists := discK["open"]; !exists {
						discK["open"] = v
					}
				}
				var gk any
				if v, ok := ig[key]; ok {
					gk = v
				}
				var specAny any
				if gs, ok := gk.(string); ok {
					specAny = Doc{"open": gs}
				} else {
					specAny = gk
				}
				maps, err := impFiles(specAny, field+".iris."+key, discK)
				if err != nil {
					return nil, err
				}
				partKeyDoc, _ := part.iris[key].(Doc)
				keyOut := Doc{}
				for _, state := range impSortedKeys(maps) {
					r := maps[state]
					if _, ok := partKeyDoc[state]; !ok {
						return nil, impFail("%s (%s): the default variant has no iris %s for %q",
							src.full(r), field, key, state)
					}
					baseRel := partKeyDoc[state].(string)
					outRel, err := take(r, part.rect, field+".iris."+key+"."+state, baseRel, key == "clip")
					if err != nil {
						return nil, err
					}
					keyOut[state] = outRel
				}
				if len(keyOut) > 0 {
					irisEntry[key] = keyOut
				}
			}
			if len(irisEntry) > 0 {
				entry["iris"] = irisEntry
			}
		}
		if len(entry) > 0 {
			entry["name"] = name
			eyeOut = append(eyeOut, entry)
		}
	}
	if len(eyeOut) > 0 {
		out["eyes"] = eyeOut
	}
	for _, key := range []string{"mouth", "brows"} {
		if _, inParts := parts[key]; !inParts {
			continue
		}
		inner := "shapes"
		prefix := "mouth"
		if key == "brows" {
			inner = "states"
			prefix = "brows"
		}
		givenKeyRaw, hasGivenKey := given[key]
		if !hasGivenKey {
			givenKeyRaw = Doc{}
		}
		g, err := impObj(givenKeyRaw, field+".parts."+key, inner)
		if err != nil {
			return nil, err
		}
		discAll, err := src.discover(prefix, sub, nil, "")
		if err != nil {
			return nil, err
		}
		partInner := parts[key].(Doc)[inner].(Doc)
		disc := map[string]string{}
		for k, v := range discAll {
			if _, ok := partInner[k]; ok {
				disc[k] = v
			}
		}
		files, err := impFiles(g[inner], field+".parts."+key+"."+inner, disc)
		if err != nil {
			return nil, err
		}
		if len(files) > 0 {
			outKey := Doc{inner: Doc{}}
			innerDoc := outKey[inner].(Doc)
			rect := impRectFromDoc(parts[key].(Doc)["rect"])
			for _, name := range impSortedKeys(files) {
				rel := files[name]
				if _, ok := partInner[name]; !ok {
					return nil, impFail("%s (%s): %s %q is not in the default variant", src.full(rel), field, key, name)
				}
				baseRel := partInner[name].(string)
				taken, err := take(rel, rect, field+"."+key+"."+name, baseRel, false)
				if err != nil {
					return nil, err
				}
				innerDoc[name] = taken
			}
			out[key] = outKey
		}
	}
	ogRaw, hasOG := given["overlays"]
	if !hasOG {
		ogRaw = Doc{}
	}
	og, ok := ogRaw.(Doc)
	if !ok {
		return nil, impFail("RECTS.json: %s.parts.overlays: expected an object {name: {image}}, got %s", field, impShow(ogRaw))
	}
	ogFiltered := Doc{}
	for k, v := range og {
		if !impIsExtensionKey(k) {
			ogFiltered[k] = v
		}
	}
	discAll, err := src.discover("overlay", sub, nil, "overlays")
	if err != nil {
		return nil, err
	}
	partOverlays, _ := parts["overlays"].(Doc)
	disc := map[string]string{}
	for k, v := range discAll {
		if _, ok := partOverlays[k]; ok {
			disc[k] = v
		}
	}
	overlayNames := map[string]bool{}
	for k := range disc {
		overlayNames[k] = true
	}
	for k := range ogFiltered {
		overlayNames[k] = true
	}
	overOut := Doc{}
	for _, name := range impSortedSet(overlayNames) {
		if _, ok := partOverlays[name]; !ok {
			return nil, impFail("RECTS.json: %s.parts.overlays.%s: not an overlay of the default variant", field, name)
		}
		oRaw, oPresent := ogFiltered[name]
		if !oPresent {
			oRaw = Doc{}
		}
		o, err := impObj(oRaw, field+".parts.overlays."+name, "image")
		if err != nil {
			return nil, err
		}
		var rel string
		if iv, ok := o["image"]; ok {
			rel, err = impFile(iv, field+".parts.overlays."+name+".image")
			if err != nil {
				return nil, err
			}
		} else {
			if dr, ok := disc[name]; ok {
				rel = dr
			} else {
				return nil, impFail("RECTS.json: %s.parts.overlays.%s: no image (give \"image\" or put overlay_%s.png in %s)",
					field, name, name, src.full(sub))
			}
		}
		ov := partOverlays[name].(Doc)
		rect := impRectFromDoc(ov["rect"])
		baseRel := ov["image"].(string)
		taken, err := take(rel, rect, field+".overlays."+name, baseRel, false)
		if err != nil {
			return nil, err
		}
		overOut[name] = Doc{"image": taken}
	}
	if len(overOut) > 0 {
		out["overlays"] = overOut
	}
	return out, nil
}

func impRectFromDoc(v any) [4]int {
	arr := v.([]any)
	return [4]int{int(impToFloat(arr[0])), int(impToFloat(arr[1])), int(impToFloat(arr[2])), int(impToFloat(arr[3]))}
}

func impToFloat(v any) float64 {
	if f, ok := impFloat(v); ok {
		return f
	}
	return 0
}

func stringInSlice(s string, xs []string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func itoaStr(i int) string {
	return strconv.Itoa(i)
}
