package importer

import (
	"image"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/rig"
)

// Options are the Build inputs. The CLI owns flag parsing; every importer
// flag maps to one field here.
type Options struct {
	Base    string // default variant's base image (canvas size)
	Sprites string // directory with the sprite PNGs
	Rects   string // RECTS.json layout
	Out     string // output pack directory
	ID      string // override RECTS.json id
	Label   string // override RECTS.json label
	Rig     string // optional rig overrides JSON merged over the derived rig
	Preview string // optional contact sheet PNG written before the swap
	Force   bool   // replace an existing pack directory
}

// impEyePart tracks one eye part while building.
type impEyePart struct {
	name   string
	rect   [4]int
	states map[string]string // state -> canonical output rel
	cuts   map[string]*image.NRGBA
	iris   Doc // canonical iris document (without absent keys)
}

// Build builds the pack described by o into o.Out and returns the loaded
// Pack. The output is assembled in a temporary sibling directory,
// validated with rig.Load, optionally previewed, and only then swapped into
// place; any failure leaves o.Out exactly as it was.
func Build(o Options) (*rig.Pack, error) {
	if o.Preview != "" {
		if err := checkPreviewPath(o.Preview); err != nil {
			return nil, err
		}
		realOut, err1 := impRealPath(o.Out)
		realPreview, err2 := impRealPath(o.Preview)
		if err1 == nil && err2 == nil && impInside(realOut, realPreview) {
			return nil, impFail("%s: --preview must not be inside the output directory %s (it is replaced by the new pack)",
				o.Preview, o.Out)
		}
	}

	doc, err := impReadJSON(o.Rects, "RECTS.json")
	if err != nil {
		return nil, err
	}
	doc, err = impObj(doc, "(top level)",
		"size", "id", "label", "background", "eyes", "iris", "mouth", "brows",
		"overlays", "rig", "expressions", "idle", "listen", "variants", "poster")
	if err != nil {
		return nil, err
	}
	if st, err := os.Stat(o.Sprites); err != nil || !st.IsDir() {
		return nil, impFail("%s: sprite directory not found", o.Sprites)
	}
	src := newSources(o.Sprites)
	absBase, _ := filepath.Abs(o.Base)
	baseImg, err := src.load(absBase, "--base")
	if err != nil {
		return nil, err
	}
	sizeW, sizeH := baseImg.Bounds().Dx(), baseImg.Bounds().Dy()
	sizeOK := false
	if sv, ok := doc["size"]; ok {
		if sizeArr, isArr := sv.([]any); isArr && len(sizeArr) == 2 {
			if w, okW := impInt(sizeArr[0]); okW {
				if h, okH := impInt(sizeArr[1]); okH && w == sizeW && h == sizeH {
					sizeOK = true
				}
			}
		}
		if !sizeOK {
			return nil, impFail("RECTS.json: size: %s but %s is %dx%d", impShow(sv), o.Base, sizeW, sizeH)
		}
	}
	b := newBuilder(src, sizeW, sizeH)

	pack := Doc{
		"format":  "rig2d-pack",
		"version": 1,
		"id":      impFirstNonEmpty(o.ID, impDocString(doc, "id"), "pack"),
		"label":   impFirstNonEmpty(o.Label, impDocString(doc, "label"), ""),
		"size":    []any{sizeW, sizeH},
	}
	if pack["label"] == "" {
		pack["label"] = pack["id"]
	}
	if bg, ok := doc["background"]; ok {
		pack["background"] = bg
	}

	eyeParts, err := buildEyes(b, src, doc, sizeW, sizeH)
	if err != nil {
		return nil, err
	}
	if len(eyeParts) == 0 {
		return nil, impFail("RECTS.json: eyes: missing")
	}

	mouthRect, mouthDoc, err := buildMouth(b, src, doc, o.Sprites)
	if err != nil {
		return nil, err
	}
	parts := Doc{
		"eyes":  impEyePartsDoc(eyeParts),
		"mouth": mouthDoc,
	}

	browsDoc, err := buildBrows(b, src, doc, o.Sprites, parts)
	if err != nil {
		return nil, err
	}
	if browsDoc != nil {
		parts["brows"] = browsDoc
	}

	overlaysDoc, overlayNames, err := buildOverlays(b, src, doc, o.Sprites)
	if err != nil {
		return nil, err
	}
	if len(overlaysDoc) > 0 {
		parts["overlays"] = overlaysDoc
	}

	variants, err := buildVariants(b, src, doc, o, baseImg, sizeW, sizeH, eyeParts, parts)
	if err != nil {
		return nil, err
	}
	pack["variants"] = variants
	pack["parts"] = parts

	rigDoc, err := buildRig(b, src, doc, o, eyeParts, mouthRect, sizeW, sizeH)
	if err != nil {
		return nil, err
	}
	pack["rig"] = rigDoc

	if expr, ok := doc["expressions"]; ok {
		pack["expressions"] = expr
	} else {
		eyeStates := map[string]bool{}
		for s := range eyeParts[0].states {
			eyeStates[s] = true
		}
		mouthShapes := map[string]bool{}
		for s := range mouthDoc["shapes"].(Doc) {
			mouthShapes[s] = true
		}
		browStates := map[string]bool{}
		if browsDoc != nil {
			for s := range browsDoc["states"].(Doc) {
				browStates[s] = true
			}
		}
		deformers := map[string]bool{}
		if dd, ok := rigDoc["deformers"].(Doc); ok {
			for n := range dd {
				deformers[n] = true
			}
		}
		hasIris := false
		for _, p := range eyeParts {
			if p.iris != nil {
				hasIris = true
			}
		}
		pack["expressions"] = deriveExpressions(eyeStates, mouthShapes, browStates, overlayNames, deformers, hasIris)
	}
	if idle, ok := doc["idle"]; ok {
		pack["idle"] = idle
	}
	if listen, ok := doc["listen"]; ok {
		pack["listen"] = listen
	}
	if poster, ok := doc["poster"]; ok {
		if arr, isList := poster.([]any); isList {
			pack["poster"] = Doc{"crop": arr}
		} else {
			pack["poster"] = poster
		}
	}

	return writePack(b, pack, o.Out, o.Force, o.Preview)
}

func impFirstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func impDocString(d Doc, key string) string {
	if s, ok := d[key].(string); ok {
		return s
	}
	return ""
}

// impEyePartsDoc renders the parts.eyes value: a single object for one
// part (as the Python importer writes), a list for several.
func impEyePartsDoc(parts []*impEyePart) any {
	docs := make([]Doc, len(parts))
	for i, p := range parts {
		docs[i] = p.doc()
	}
	if len(docs) == 1 {
		return docs[0]
	}
	out := make([]any, len(docs))
	for i, d := range docs {
		out[i] = d
	}
	return out
}

func (p *impEyePart) doc() Doc {
	d := Doc{
		"name":   p.name,
		"rect":   []any{p.rect[0], p.rect[1], p.rect[2], p.rect[3]},
		"states": p.statesMap(),
	}
	if p.iris != nil {
		d["iris"] = p.iris
	}
	return d
}

func (p *impEyePart) statesMap() Doc {
	m := Doc{}
	for _, k := range impSortedKeys(p.states) {
		m[k] = p.states[k]
	}
	return m
}

func buildEyes(b *impBuilder, src *impSources, doc Doc, canvasW, canvasH int) ([]*impEyePart, error) {
	eyesDoc, hasEyes := doc["eyes"]
	if !hasEyes {
		eyesDoc = Doc{}
	}
	eyesList := []any{eyesDoc}
	if l, ok := eyesDoc.([]any); ok {
		eyesList = l
	}
	multi := len(eyesList) > 1
	parts := []*impEyePart{}
	for i, e0 := range eyesList {
		field := "eyes"
		if multi {
			field = "eyes[" + strconv.Itoa(i) + "]"
		}
		e, err := impObj(e0, field, "name", "rect", "states", "iris")
		if err != nil {
			return nil, err
		}
		name := "eyes"
		if i > 0 {
			name = "eyes" + strconv.Itoa(i+1)
		}
		if nv, ok := e["name"]; ok {
			if ns, ok := nv.(string); ok && impNameRE.MatchString(ns) {
				name = ns
			} else {
				return nil, impFail("RECTS.json: %s.name: expected a name, got %s", field, impShow(nv))
			}
		}
		discovered, err := src.discover(name, "", impReservedRE, "")
		if err != nil {
			return nil, err
		}
		states, err := impFiles(e["states"], field+".states", discovered)
		if err != nil {
			return nil, err
		}
		missing := []string{}
		for _, s := range []string{"open", "half", "closed"} {
			if _, ok := states[s]; !ok {
				missing = append(missing, name+"_"+s+".png")
			}
		}
		if len(missing) > 0 {
			return nil, impFail("%s: missing eye sprites for %s: %s (or %s/<state>.png)",
				src.root, name, strings.Join(missing, ", "), name)
		}
		rect, err := b.partRect(e["rect"], field+".rect", states)
		if err != nil {
			return nil, err
		}
		outDir := "eyes/"
		if multi {
			outDir = "eyes/" + name + "/"
		}
		part := &impEyePart{name: name, rect: rect, states: map[string]string{}, cuts: map[string]*image.NRGBA{}}
		for _, state := range impSortedKeys(states) {
			rel := states[state]
			img, err := src.load(rel, field+".states."+state)
			if err != nil {
				return nil, err
			}
			cut, err := b.fit(img, rect, field+".states."+state, rel)
			if err != nil {
				return nil, err
			}
			part.cuts[state] = cut
			outRel, err := b.add(outDir+state+".png", cut)
			if err != nil {
				return nil, err
			}
			part.states[state] = outRel
		}
		if _, topIris := doc["iris"]; topIris && (multi || hasKey(e, "iris")) {
			return nil, impFail("RECTS.json: iris: the top-level iris is a shorthand for a single eye part without its own iris; give each eye part its own \"iris\"")
		}
		var irisDocAny any
		if iv, ok := e["iris"]; ok {
			irisDocAny = iv
		} else if iv, ok := doc["iris"]; ok {
			irisDocAny = iv
		}
		f := field + ".iris"
		var irisDoc Doc
		if irisDocAny != nil {
			irisDoc, err = impObj(irisDocAny, f, "image", "centers", "range", "clip", "over")
			if err != nil {
				return nil, err
			}
		}
		irisFiles, err := src.discover(name, "", nil, "")
		if err != nil {
			return nil, err
		}
		var irisRel string
		if iv, ok := irisDoc["image"]; ok {
			irisRel, err = impFile(iv, f+".image")
			if err != nil {
				return nil, err
			}
		} else if rel, ok := irisFiles["iris"]; ok {
			irisRel = rel
		}
		if irisDocAny != nil || irisRel != "" {
			if irisDoc == nil {
				irisDoc = Doc{}
			}
			if irisRel == "" {
				return nil, impFail("RECTS.json: %s: no iris image (%s_iris.png or %s.image)", f, name, f)
			}
			irisImgSrc, err := src.load(irisRel, f+".image")
			if err != nil {
				return nil, err
			}
			where := src.full(irisRel) + " (" + f + ".image)"
			irisImg, layerCentres, err := impIrisImage(irisImgSrc, rect, canvasW, canvasH, where)
			if err != nil {
				return nil, err
			}
			iris := Doc{}
			irisOut, err := b.add(outDir+"iris.png", irisImg)
			if err != nil {
				return nil, err
			}
			iris["image"] = irisOut
			for _, key := range []string{"clip", "over"} {
				disc := map[string]string{}
				prefix := key + "_"
				for k, v := range irisFiles {
					if strings.HasPrefix(k, prefix) {
						disc[k[len(prefix):]] = v
					}
				}
				if v, ok := irisFiles[key]; ok {
					if _, exists := disc["open"]; !exists {
						disc["open"] = v
					}
				}
				var given any
				if gv, ok := irisDoc[key]; ok {
					given = gv
				}
				var specAny any
				if gs, ok := given.(string); ok {
					specAny = Doc{"open": gs}
				} else {
					specAny = given
				}
				maps, err := impFiles(specAny, f+"."+key, disc)
				if err != nil {
					return nil, err
				}
				if len(maps) > 0 {
					keyDoc := Doc{}
					for _, state := range impSortedKeys(maps) {
						rel := maps[state]
						if _, ok := states[state]; !ok {
							return nil, impFail("%s (%s.%s): %q is not an eye state of %s",
								src.full(rel), f, key, state, name)
						}
						img, err := src.load(rel, f+"."+key+"."+state)
						if err != nil {
							return nil, err
						}
						cut, err := b.fit(img, rect, f+"."+key+"."+state, rel)
						if err != nil {
							return nil, err
						}
						var outImg any = cut
						if key == "clip" {
							outImg = impMaskFromRGBA(cut)
						}
						outRel, err := b.add(outDir+key+"_"+state+".png", outImg)
						if err != nil {
							return nil, err
						}
						keyDoc[state] = outRel
					}
					iris[key] = keyDoc
				}
			}
			if _, hasC := irisDoc["centers"]; hasC {
				if _, hasR := irisDoc["range"]; hasR {
					iris["centers"] = irisDoc["centers"]
					iris["range"] = irisDoc["range"]
				}
			}
			if _, ok := iris["centers"]; !ok {
				var plane []byte
				var planeW, planeH int
				if clipDoc, ok := iris["clip"].(Doc); ok {
					if openRel, ok := clipDoc["open"].(string); ok {
						if out, ok := b.files[openRel]; ok && out.gray != nil {
							g := out.gray
							planeW, planeH = g.Bounds().Dx(), g.Bounds().Dy()
							plane = make([]byte, planeW*planeH)
							copy(plane, g.Pix)
						}
					}
				}
				if plane == nil {
					cut := part.cuts["open"]
					planeW, planeH = cut.Bounds().Dx(), cut.Bounds().Dy()
					plane = make([]byte, planeW*planeH)
					for y := 0; y < planeH; y++ {
						for x := 0; x < planeW; x++ {
							plane[y*planeW+x] = cut.Pix[cut.PixOffset(x, y)+3]
						}
					}
				}
				centers, rng, err := deriveIris(plane, planeW, planeH, rect, irisImg.Bounds().Dx(), irisImg.Bounds().Dy())
				if err != nil {
					return nil, err
				}
				centerVal := make([]any, len(centers))
				for i, c := range centers {
					centerVal[i] = []any{c[0], c[1]}
				}
				if len(layerCentres) == len(centers) {
					lc := make([]any, len(layerCentres))
					for i, c := range layerCentres {
						lc[i] = []any{c[0], c[1]}
					}
					centerVal = lc
				}
				if cv, ok := irisDoc["centers"]; ok {
					iris["centers"] = cv
				} else {
					iris["centers"] = centerVal
				}
				if rv, ok := irisDoc["range"]; ok {
					iris["range"] = rv
				} else {
					iris["range"] = []any{rng[0], rng[1]}
				}
			}
			part.iris = Doc{}
			for _, k := range []string{"image", "centers", "range", "clip", "over"} {
				if v, ok := iris[k]; ok {
					part.iris[k] = v
				}
			}
		}
		parts = append(parts, part)
	}
	return parts, nil
}

func hasKey(d Doc, k string) bool {
	_, ok := d[k]
	return ok
}

func buildMouth(b *impBuilder, src *impSources, doc Doc, spriteRoot string) ([4]int, Doc, error) {
	mouthRaw, ok := doc["mouth"]
	if !ok {
		mouthRaw = Doc{}
	}
	m, err := impObj(mouthRaw, "mouth", "rect", "shapes")
	if err != nil {
		return [4]int{}, nil, err
	}
	discovered, err := src.discover("mouth", "", nil, "")
	if err != nil {
		return [4]int{}, nil, err
	}
	shapes, err := impFiles(m["shapes"], "mouth.shapes", discovered)
	if err != nil {
		return [4]int{}, nil, err
	}
	missingMouth := []string{}
	for _, s := range []string{"X", "A", "I", "U", "E", "O"} {
		if _, ok := shapes[s]; !ok {
			missingMouth = append(missingMouth, "mouth_"+s+".png")
		}
	}
	if len(missingMouth) > 0 {
		return [4]int{}, nil, impFail("%s: missing mouth sprites: %s (or mouth/<shape>.png)",
			spriteRoot, strings.Join(missingMouth, ", "))
	}
	rect, err := b.partRect(m["rect"], "mouth.rect", shapes)
	if err != nil {
		return [4]int{}, nil, err
	}
	mouth := Doc{"rect": []any{rect[0], rect[1], rect[2], rect[3]}, "shapes": Doc{}}
	shapeDoc := mouth["shapes"].(Doc)
	for _, shape := range impSortedKeys(shapes) {
		rel := shapes[shape]
		img, err := src.load(rel, "mouth.shapes."+shape)
		if err != nil {
			return [4]int{}, nil, err
		}
		cut, err := b.fit(img, rect, "mouth.shapes."+shape, rel)
		if err != nil {
			return [4]int{}, nil, err
		}
		outRel, err := b.add("mouth/"+shape+".png", cut)
		if err != nil {
			return [4]int{}, nil, err
		}
		shapeDoc[shape] = outRel
	}
	return rect, mouth, nil
}

func buildBrows(b *impBuilder, src *impSources, doc Doc, spriteRoot string, parts Doc) (Doc, error) {
	browsRaw, ok := doc["brows"]
	if !ok {
		browsRaw = Doc{}
	}
	bd, err := impObj(browsRaw, "brows", "rect", "states")
	if err != nil {
		return nil, err
	}
	discovered, err := src.discover("brows", "", nil, "")
	if err != nil {
		return nil, err
	}
	files, err := impFiles(bd["states"], "brows.states", discovered)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		if _, present := doc["brows"]; present {
			return nil, impFail("%s: RECTS.json has brows but no brows_<state>.png sprites were found", spriteRoot)
		}
		return nil, nil
	}
	rect, err := b.partRect(bd["rect"], "brows.rect", files)
	if err != nil {
		return nil, err
	}
	brows := Doc{"rect": []any{rect[0], rect[1], rect[2], rect[3]}, "states": Doc{}}
	stateDoc := brows["states"].(Doc)
	for _, state := range impSortedKeys(files) {
		rel := files[state]
		img, err := src.load(rel, "brows.states."+state)
		if err != nil {
			return nil, err
		}
		cut, err := b.fit(img, rect, "brows.states."+state, rel)
		if err != nil {
			return nil, err
		}
		outRel, err := b.add("brows/"+state+".png", cut)
		if err != nil {
			return nil, err
		}
		stateDoc[state] = outRel
	}
	return brows, nil
}

func buildOverlays(b *impBuilder, src *impSources, doc Doc, spriteRoot string) (Doc, map[string]bool, error) {
	odRaw, ok := doc["overlays"]
	if !ok {
		odRaw = Doc{}
	}
	od, ok := odRaw.(Doc)
	if !ok {
		return nil, nil, impFail("RECTS.json: overlays: expected an object {name: {rect, image}}, got %s", impShow(odRaw))
	}
	filtered := Doc{}
	for k, v := range od {
		if !impIsExtensionKey(k) {
			filtered[k] = v
		}
	}
	for name := range filtered {
		if !impNameRE.MatchString(name) {
			return nil, nil, impFail("RECTS.json: overlays: expected names matching %s, got %q", impNameRE.String(), name)
		}
	}
	found, err := src.discover("overlay", "", nil, "overlays")
	if err != nil {
		return nil, nil, err
	}
	names := map[string]bool{}
	for k := range found {
		names[k] = true
	}
	for k := range filtered {
		names[k] = true
	}
	overlays := Doc{}
	overlayNames := map[string]bool{}
	for _, name := range impSortedSet(names) {
		oRaw, present := filtered[name]
		if !present {
			oRaw = Doc{}
		}
		o, err := impObj(oRaw, "overlays."+name, "rect", "image")
		if err != nil {
			return nil, nil, err
		}
		var rel string
		if iv, ok := o["image"]; ok {
			rel, err = impFile(iv, "overlays."+name+".image")
			if err != nil {
				return nil, nil, err
			}
		} else if fr, ok := found[name]; ok {
			rel = fr
		}
		if rel == "" {
			return nil, nil, impFail("%s: overlay %q has no image (overlay_%s.png or overlays.%s.image)",
				spriteRoot, name, name, name)
		}
		rect, err := b.partRect(o["rect"], "overlays."+name+".rect", map[string]string{name: rel})
		if err != nil {
			return nil, nil, err
		}
		img, err := src.load(rel, "overlays."+name)
		if err != nil {
			return nil, nil, err
		}
		cut, err := b.fit(img, rect, "overlays."+name, rel)
		if err != nil {
			return nil, nil, err
		}
		outRel, err := b.add("overlays/"+name+".png", cut)
		if err != nil {
			return nil, nil, err
		}
		overlays[name] = Doc{
			"rect":  []any{rect[0], rect[1], rect[2], rect[3]},
			"image": outRel,
		}
		overlayNames[name] = true
	}
	return overlays, overlayNames, nil
}

func impSortedSet(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
