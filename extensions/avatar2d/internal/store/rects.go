package store

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// isRect reports whether v is [x, y, w, h]: four numbers (not bools).
func isRect(v any) bool {
	arr, ok := v.([]any)
	if !ok || len(arr) != 4 {
		return false
	}
	for _, c := range arr {
		if _, ok := jsonNumber(c); !ok {
			return false
		}
	}
	return true
}

// normalizeRects converts the short rects form to the importer's form.
func normalizeRects(doc map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range doc {
		out[k] = v
	}
	if eyes := out["eyes"]; isRect(eyes) {
		out["eyes"] = map[string]any{"rect": eyes}
	} else if arr, ok := eyes.([]any); ok && len(arr) > 0 {
		allRects := true
		for _, e := range arr {
			if !isRect(e) {
				allRects = false
				break
			}
		}
		if allRects {
			if len(arr) == 1 {
				out["eyes"] = map[string]any{"rect": arr[0]}
			} else {
				converted := make([]any, 0, len(arr))
				for _, e := range arr {
					converted = append(converted, map[string]any{"rect": e})
				}
				out["eyes"] = converted
			}
		}
	}
	for _, key := range []string{"mouth", "brows"} {
		if isRect(out[key]) {
			out[key] = map[string]any{"rect": out[key]}
		}
	}
	if ov, ok := out["overlays"].(map[string]any); ok {
		norm := map[string]any{}
		for k, v := range ov {
			if isRect(v) {
				norm[k] = map[string]any{"rect": v}
			} else {
				norm[k] = v
			}
		}
		out["overlays"] = norm
	}
	if isRect(out["poster"]) {
		out["poster"] = map[string]any{"crop": out["poster"]}
	}
	return out
}

var rectsNameKeys = map[string]bool{"id": true, "label": true, "name": true}
var rectsSkipSections = map[string]bool{"expressions": true, "idle": true, "listen": true}

// rectsRefs yields (field path, string) for every string that can name a
// file in a rects document (labels, ids and names excluded).
func rectsRefs(doc any, path string, yield func(field, value string)) {
	switch d := doc.(type) {
	case map[string]any:
		for k, v := range d {
			if !strings.HasPrefix(k, "?") && (rectsNameKeys[k] || (path == "" && rectsSkipSections[k])) {
				continue
			}
			child := k
			if path != "" {
				child = path + "." + k
			}
			rectsRefs(v, child, yield)
		}
	case []any:
		for i, v := range d {
			rectsRefs(v, path+"["+strconv.Itoa(i)+"]", yield)
		}
	case string:
		yield(path, d)
	}
}

// jsonStrings yields (field path, string) for every string in a JSON doc.
func jsonStrings(doc any, path string, yield func(field, value string)) {
	switch d := doc.(type) {
	case map[string]any:
		for k, v := range d {
			child := k
			if path != "" {
				child = path + "." + k
			}
			jsonStrings(v, child, yield)
		}
	case []any:
		for i, v := range d {
			jsonStrings(v, path+"["+strconv.Itoa(i)+"]", yield)
		}
	case string:
		yield(path, d)
	}
}

// maxRectArea returns the largest part rect area, or -1 when some part has
// no rect.
func maxRectArea(doc map[string]any) int64 {
	var parts []any
	if eyes := doc["eyes"]; eyes != nil {
		if arr, ok := eyes.([]any); ok {
			parts = append(parts, arr...)
		} else {
			parts = append(parts, eyes)
		}
	}
	for _, k := range []string{"mouth", "brows"} {
		if v := doc[k]; v != nil {
			parts = append(parts, v)
		}
	}
	if ov, ok := doc["overlays"].(map[string]any); ok {
		for _, v := range ov {
			parts = append(parts, v)
		}
	}
	var areas []int64
	for _, part := range parts {
		pm, ok := part.(map[string]any)
		if !ok {
			return -1
		}
		rect, ok := pm["rect"].([]any)
		if !ok || !isRect(rect) {
			return -1
		}
		w, _ := jsonNumber(rect[2])
		h, _ := jsonNumber(rect[3])
		if w < 0 {
			w = 0
		}
		if h < 0 {
			h = 0
		}
		areas = append(areas, int64(w)*int64(h))
	}
	if len(areas) == 0 {
		return -1
	}
	mx := areas[0]
	for _, a := range areas[1:] {
		if a > mx {
			mx = a
		}
	}
	return mx
}

// unsafeRef reports whether a rects.json file name could reach outside top.
func unsafeRef(value string, dirs []string, top string) bool {
	if value == "" {
		return false
	}
	if strings.ContainsRune(value, 0) || strings.Contains(value, "\\") || strings.HasPrefix(value, "/") ||
		strings.HasPrefix(value, "~") || driveRe.MatchString(value) {
		return true
	}
	for _, seg := range strings.Split(value, "/") {
		if seg == ".." || seg == "." {
			return true
		}
	}
	for _, d := range dirs {
		full := filepath.Clean(filepath.Join(d, filepath.FromSlash(value)))
		rel, err := filepath.Rel(top, full)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}

// referencedImages resolves the pack.json ".png" strings the loader decodes
// and returns their IHDR facts. Symlinks are followed but only inside root.
func referencedImages(root string, refs [][2]string, prefix string) []imgInfo {
	top, err := filepath.EvalSymlinks(root)
	if err != nil {
		top = root
	}
	seen := map[string]bool{}
	var out []imgInfo
	for _, ref := range refs {
		value := ref[1]
		if value == "" || strings.ContainsRune(value, 0) || seen[value] {
			continue
		}
		seen[value] = true
		full := filepath.Join(top, filepath.FromSlash(value))
		real, err := filepath.EvalSymlinks(full)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(top, real)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			continue
		}
		w, h, depth, ok := pngInfo(real)
		if !ok {
			continue
		}
		out = append(out, imgInfo{rel: prefix + value, w: w, h: h, depth: depth})
	}
	return out
}

// jsonRef is one (field path, string value) pair found in a JSON document.
type jsonRef struct {
	field string
	value string
}

// spellingProblems finds file names that match an uploaded file only up to
// case or Unicode normalisation.
func (s *Store) spellingProblems(refs []jsonRef, dirs []string, tree string, files []string, where, whereFile string) []Problem {
	exact := map[string]bool{}
	for _, f := range files {
		exact[f] = true
	}
	byKey := map[string]string{}
	for _, f := range files {
		k := nameKey(f)
		if _, ok := byKey[k]; !ok {
			byKey[k] = f
		}
	}
	var out []Problem
	seen := map[string]bool{}
	for _, ref := range refs {
		value := ref.value
		if value == "" || strings.ContainsRune(value, 0) || seen[value] {
			continue
		}
		var cands []string
		for _, base := range dirs {
			rel, err := filepath.Rel(tree, filepath.Clean(filepath.Join(base, filepath.FromSlash(value))))
			if err != nil {
				continue
			}
			rel = relSlash(rel)
			if rel != ".." && !strings.HasPrefix(rel, "../") {
				cands = append(cands, rel)
			}
		}
		if len(cands) == 0 {
			continue
		}
		matchedExact := false
		for _, c := range cands {
			if exact[c] {
				matchedExact = true
				break
			}
		}
		if matchedExact {
			continue
		}
		var actual string
		for _, c := range cands {
			if a, ok := byKey[nameKey(c)]; ok {
				actual = a
				break
			}
		}
		if actual != "" {
			seen[value] = true
			out = append(out, problem("name_case", whereFile, map[string]any{
				"where": where, "got": displayName(value), "actual": displayName(actual),
			}))
		}
	}
	if len(out) > maxProblems {
		out = out[:maxProblems]
	}
	return out
}

// refsFromStrings converts (field,value) callback results into a slice.
func refsFromStrings(doc any) [][2]string {
	var refs [][2]string
	jsonStrings(doc, "", func(field, value string) {
		refs = append(refs, [2]string{field, value})
	})
	return refs
}

// checkMemory estimates peak decoding memory and refuses over the limit.
func (s *Store) checkMemory(images []imgInfo, kind string, outputs int64) error {
	const decodedBPP = 4
	const extra8 = 4
	const extra16 = 52
	const outputBPP = 8
	const overhead = 32 * MiB

	var pixelSum int64
	var peak int64
	for _, im := range images {
		px := int64(im.w) * int64(im.h)
		pixelSum += px
		extra := int64(extra8)
		if im.depth > 8 {
			extra = extra16
		}
		if e := extra * px; e > peak {
			peak = e
		}
	}
	decoded := int64(overhead) + int64(decodedBPP)*pixelSum + int64(outputBPP)*outputs
	estimate := decoded + peak
	if estimate <= s.limits.Memory {
		return nil
	}
	deep := make([]imgInfo, 0)
	for _, im := range images {
		if im.depth > 8 {
			deep = append(deep, im)
		}
	}
	sort.Slice(deep, func(i, j int) bool {
		return int64(deep[i].w)*int64(deep[i].h) > int64(deep[j].w)*int64(deep[j].h)
	})
	as8 := decoded
	var peak8 int64
	for _, im := range images {
		if e := int64(extra8) * int64(im.w) * int64(im.h); e > peak8 {
			peak8 = e
		}
	}
	as8 += peak8
	var fix string
	file := ""
	if len(deep) > 0 && as8 <= s.limits.Memory {
		file = deep[0].rel
		fix = memoryFix("16bit", map[string]any{"file": file, "n": len(deep)})
	} else {
		k := "pack"
		if kind == "parts" {
			k = "parts"
		}
		fix = memoryFix(k, nil)
	}
	return refuse(problem("too_many_pixels", file, map[string]any{
		"got": sizeText(estimate), "limit": sizeText(s.limits.Memory), "fix": fix,
	}))
}

var baseSuffixRe = regexp.MustCompile(`(?:^|\.)base$`)

// partsOutputs bounds the output pixels the importer will write.
func partsOutputs(doc map[string]any, images []imgInfo, baseRel string, dirs []string, tree string) int64 {
	px := map[string]int64{}
	var canvas int64
	for _, im := range images {
		n := int64(im.w) * int64(im.h)
		px[im.rel] = n
		if im.rel == baseRel {
			canvas = n
		}
	}
	if canvas == 0 {
		for _, n := range px {
			if n > canvas {
				canvas = n
			}
		}
	}
	capArea := maxRectArea(doc)
	if capArea < 0 {
		capArea = canvas
	} else if capArea > canvas {
		capArea = canvas
	}
	full := map[string]bool{baseRel: true}
	var refs [][2]string
	rectsRefs(doc, "", func(field, value string) {
		refs = append(refs, [2]string{field, value})
	})
	for _, ref := range refs {
		field, value := ref[0], ref[1]
		if baseSuffixRe.MatchString(field) || strings.Contains(field, "mask") {
			for _, d := range dirs {
				rel, err := filepath.Rel(tree, filepath.Clean(filepath.Join(d, filepath.FromSlash(value))))
				if err == nil {
					full[relSlash(rel)] = true
				}
			}
		}
	}
	var total int64
	for rel, n := range px {
		if full[rel] {
			total += n
		} else if n < capArea {
			total += n
		} else {
			total += capArea
		}
	}
	return total
}

// sumsText renders SHA256SUMS: "<hex>  <path>" sorted by path.
func sumsText(hashes map[string]string) string {
	paths := sortedKeys(hashes)
	var b strings.Builder
	for _, p := range paths {
		b.WriteString(hashes[p])
		b.WriteString("  ")
		b.WriteString(p)
		b.WriteByte('\n')
	}
	return b.String()
}
