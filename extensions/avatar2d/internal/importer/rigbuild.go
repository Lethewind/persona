package importer

import (
	"strings"
)

// impRegionNames are the canonical rig region names (pack.REGION_NAMES).
var impRegionNames = []string{"head", "face", "body", "hair"}

// buildRig derives the rig, merges RECTS.json and --rig overrides, validates
// the small surface the importer reads itself, and converts rig masks to
// grayscale PNGs.
func buildRig(b *impBuilder, src *impSources, doc Doc, o Options, eyeParts []*impEyePart,
	mouthRect [4]int, canvasW, canvasH int) (Doc, error) {
	eyeRects := make([][4]int, len(eyeParts))
	for i, p := range eyeParts {
		eyeRects[i] = p.rect
	}
	rigDoc := deriveRig(canvasW, canvasH, eyeRects, mouthRect)

	extras := []struct {
		doc  any
		what string
	}{}
	if r, ok := doc["rig"]; ok {
		extras = append(extras, struct {
			doc  any
			what string
		}{r, "RECTS.json: rig"})
	}
	if o.Rig != "" {
		rigFile, err := impReadJSON(o.Rig, "--rig")
		if err != nil {
			return nil, err
		}
		extras = append(extras, struct {
			doc  any
			what string
		}{rigFile, "--rig"})
	}
	for _, ex := range extras {
		if ex.doc == nil {
			continue
		}
		extra, ok := ex.doc.(Doc)
		if !ok {
			return nil, impFail("%s: expected an object, got %s", ex.what, impShow(ex.doc))
		}
		rigDoc = impMergeRig(rigDoc, extra)
	}
	// The loader validates the rig; only what the importer itself reads is
	// checked here.
	for _, key := range []string{"regions", "deformers"} {
		v, ok := rigDoc[key]
		if !ok {
			continue
		}
		if _, ok := v.(Doc); !ok {
			return nil, impFail("rig.%s (RECTS.json or --rig): expected an object {name: ...}, got %s",
				key, impShow(v))
		}
	}
	regions := rigDoc["regions"].(Doc)
	for nameAny, regionAny := range regions {
		name := nameAny
		if !impStringInList(name, impRegionNames) && !impIsExtensionKey(name) {
			return nil, impFail("rig.regions (RECTS.json or --rig): expected region names %s, got %q",
				strings.Join(impRegionNames, ", "), name)
		}
		region, ok := regionAny.(Doc)
		if !ok {
			continue
		}
		if maskAny, hasMask := region["mask"]; hasMask {
			rel, err := impFile(maskAny, "rig.regions."+name+".mask")
			if err != nil {
				return nil, err
			}
			img, err := src.load(rel, "rig.regions."+name+".mask")
			if err != nil {
				return nil, err
			}
			if img.Bounds().Dx() != canvasW || img.Bounds().Dy() != canvasH {
				return nil, impFail("%s (rig.regions.%s.mask): image is %dx%d, expected %dx%d (the canvas)",
					src.full(rel), name, img.Bounds().Dx(), img.Bounds().Dy(), canvasW, canvasH)
			}
			maskOut, err := b.add("masks/"+name+".png", impMaskFromRGBA(img))
			if err != nil {
				return nil, err
			}
			region["mask"] = maskOut
		}
	}
	return rigDoc, nil
}

func impStringInList(s string, xs []string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}
