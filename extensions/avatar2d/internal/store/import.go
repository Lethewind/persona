package store

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/importer"
	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/rig"
)

// ImportZip stages, checks and commits a whole-zip upload in one call. It
// never returns an error: every refusal is encoded in the result's errors
// list, exactly like the Python import_zip JSON.
func (s *Store) ImportZip(data []byte, name, as, pack string, activate bool) map[string]any {
	return s.importZip(data, name, as, pack, activate, "upload")
}

// InstallPlaceholder is separate so uploaded files cannot claim the built-in source.
func (s *Store) InstallPlaceholder(data []byte) map[string]any {
	return s.importZip(data, "placeholder.zip", "new_version", "", true, "placeholder")
}
func (s *Store) importZip(data []byte, name, as, pack string, activate bool, source string) map[string]any {
	result := map[string]any{
		"ok":        false,
		"pack":      nil,
		"version":   nil,
		"activated": false,
		"removed":   []int{},
		"errors":    []Problem{},
		"warnings":  []Problem{},
		"summary":   nil,
	}
	if int64(len(data)) > s.limits.Upload {
		result["errors"] = []Problem{problem("too_big", nil, map[string]any{
			"got": sizeText(int64(len(data))), "limit": sizeText(s.limits.Upload),
		})}
		return result
	}
	if as == "" {
		as = "new_version"
	}
	if as != "new_version" && as != "new_pack" {
		result["errors"] = []Problem{problem("bad_request", nil, map[string]any{"detail": "as 只能是 new_version 或 new_pack。"})}
		return result
	}
	if pack != "" && !idRe.MatchString(pack) {
		result["errors"] = []Problem{problem("invalid_id", nil, map[string]any{"got": jsonMarshal(pack)})}
		return result
	}

	imp := randomHex(8)
	d := filepath.Join(s.importsDir, imp)
	if err := os.MkdirAll(d, 0o700); err != nil {
		result["errors"] = []Problem{Explain(err, "pack", []string{s.data}, "")}
		return result
	}
	defer func() { _ = s.removeTree(d) }()

	clean := cleanName(name)
	var nameVal any
	if clean != nil {
		nameVal = *clean
	}
	meta := map[string]any{
		"import":  imp,
		"name":    nameVal,
		"size":    len(data),
		"sha256":  nil,
		"source":  source,
		"created": float64(timeNow().Unix()),
		"state":   "open",
	}
	if err := writeJSONIndent(filepath.Join(d, "meta.json"), meta); err != nil {
		result["errors"] = []Problem{Explain(err, "pack", []string{s.data}, "")}
		return result
	}
	if err := atomicWrite(filepath.Join(d, "upload.zip"), data, 0o600); err != nil {
		result["errors"] = []Problem{Explain(err, "pack", []string{s.data}, "")}
		return result
	}

	report := s.finish(d, meta)
	result["errors"] = report["errors"]
	result["warnings"] = report["warnings"]
	result["summary"] = report["summary"]
	if ok, _ := report["ok"].(bool); !ok {
		return result
	}

	s.mu.Lock()
	c, err := s.commit(filepath.Join(d, "pack"), report, meta, as, pack, activate)
	s.mu.Unlock()
	if err != nil {
		if se, ok := err.(*StoreError); ok {
			result["errors"] = se.Problems
		} else if rf, ok := err.(*refusal); ok {
			result["errors"] = rf.problems
		} else {
			result["errors"] = []Problem{Explain(err, "pack", []string{d, s.data}, "")}
		}
		result["ok"] = false
		return result
	}
	result["ok"] = true
	result["pack"] = c["pack"]
	result["version"] = c["version"]
	result["activated"] = c["activated"]
	result["removed"] = c["removed"]
	checkWarns, _ := report["warnings"].([]Problem)
	commitWarns, _ := c["warnings"].([]Problem)
	result["warnings"] = append(append([]Problem{}, checkWarns...), commitWarns...)
	sum := asMap(report["summary"])
	if sum != nil {
		copySum := map[string]any{}
		for k, v := range sum {
			copySum[k] = v
		}
		copySum["id"] = c["pack"]
		result["summary"] = copySum
	}
	return result
}

// finish runs assemble/extract/detect/stage and builds the report dict.
func (s *Store) finish(d string, meta map[string]any) map[string]any {
	errors := []Problem{}
	warnings := []Problem{}
	var summary map[string]any
	report := map[string]any{"ok": false, "errors": errors, "warnings": warnings, "summary": nil}
	var pack *rig.Pack
	var kind, prefix, idFrom string
	var files []string
	defer func() {
		for _, name := range []string{"tree", "tree.tmp", "parts", "upload.zip", "upload.zip.tmp", "pack.tmp"} {
			path := filepath.Join(d, name)
			if isRealDir(path) {
				_ = s.removeTree(path)
			} else if _, err := os.Lstat(path); err == nil {
				_ = os.RemoveAll(path)
			}
		}
	}()

	func() {
		defer func() {
			if r := recover(); r != nil {
				err := errorFromRecover(r)
				errors = append(errors, Explain(err, "pack", []string{d, s.data}, ""))
			}
		}()
		zpath, err := s.assemble(d, meta)
		if err != nil {
			if rf, ok := err.(*refusal); ok {
				errors = append(errors, rf.problems...)
			} else {
				errors = append(errors, Explain(err, "pack", []string{d, s.data}, ""))
			}
			return
		}
		files, err = s.extract(mustReadFile(zpath), d)
		_ = os.Remove(zpath)
		if err != nil {
			if rf, ok := err.(*refusal); ok {
				errors = append(errors, rf.problems...)
			} else {
				errors = append(errors, Explain(err, "pack", []string{d, s.data}, ""))
			}
			return
		}
		kind, prefix, err = s.detect(files)
		if err != nil {
			if rf, ok := err.(*refusal); ok {
				errors = append(errors, rf.problems...)
			}
			return
		}
		images, err := s.checkImages(filepath.Join(d, "tree"), files)
		if err != nil {
			if rf, ok := err.(*refusal); ok {
				errors = append(errors, rf.problems...)
			}
			return
		}
		var extra []Problem
		if kind == "pack" {
			pack, extra, err = s.stagePack(filepath.Join(d, "tree"), prefix, d, files)
			idFrom = "pack"
		} else {
			pack, extra, idFrom, err = s.stageParts(filepath.Join(d, "tree"), prefix, d, meta, files, images)
		}
		if err != nil {
			if rf, ok := err.(*refusal); ok {
				errors = append(errors, rf.problems...)
			} else {
				errors = append(errors, Explain(err, kind, []string{d, s.data}, prefix))
			}
			return
		}
		candidate := filepath.Join(d, "pack")
		name := metaName(meta)
		summary = s.summary(pack, kind, candidate, name)
		summary["id_from"] = idFrom
		warnings = append(warnings, extra...)
		warnings = append(warnings, s.packWarnings(pack, kind, prefix)...)
		used := dirBytes(s.packsDir)
		if used+int64(summary["bytes"].(int64)) > s.limits.Total {
			warnings = append(warnings, problem("library_tight", nil, map[string]any{
				"used": sizeText(used), "add": sizeText(summary["bytes"].(int64)),
				"limit": sizeText(s.limits.Total),
			}))
		} else if used+int64(summary["bytes"].(int64)) >= s.limits.WarnTotal {
			warnings = append(warnings, problem("library_near_full", nil, map[string]any{
				"used":  sizeText(used + int64(summary["bytes"].(int64))),
				"limit": sizeText(s.limits.Total),
			}))
		}
	}()

	if len(errors) > maxProblems {
		errors = errors[:maxProblems]
	}
	if len(warnings) > maxProblems {
		warnings = warnings[:maxProblems]
	}
	if len(errors) > 0 {
		if isRealDir(filepath.Join(d, "pack")) {
			_ = s.removeTree(filepath.Join(d, "pack"))
		}
		summary = nil
	}
	report["ok"] = len(errors) == 0
	report["errors"] = errors
	report["warnings"] = warnings
	report["summary"] = summary
	return report
}

func errorFromRecover(r any) error {
	if e, ok := r.(error); ok {
		return e
	}
	return &simpleError{msg: "unexpected import failure"}
}

type simpleError struct{ msg string }

func (e *simpleError) Error() string { return e.msg }

func metaName(meta map[string]any) *string {
	if n, ok := meta["name"].(string); ok {
		v := n
		return &v
	}
	return nil
}

// assemble returns the upload file path (the one-shot Go path always has
// upload.zip written directly; parts are not supported by this API).
func (s *Store) assemble(d string, meta map[string]any) (string, error) {
	up := filepath.Join(d, "upload.zip")
	st, err := os.Stat(up)
	if err != nil || st.IsDir() {
		return "", refuse(problem("empty_upload", nil, nil))
	}
	size := st.Size()
	if size == 0 {
		return "", refuse(problem("empty_upload", nil, nil))
	}
	if size > s.limits.Upload {
		return "", refuse(problem("too_big", nil, map[string]any{
			"got": sizeText(size), "limit": sizeText(s.limits.Upload),
		}))
	}
	return up, nil
}

// detect identifies the upload kind and the single top-level folder prefix.
func (s *Store) detect(files []string) (string, string, error) {
	fileSet := map[string]bool{}
	for _, f := range files {
		fileSet[f] = true
	}
	for _, marker := range []string{"pack.json", "rects.json"} {
		if fileSet[marker] {
			if marker == "pack.json" {
				return "pack", "", nil
			}
			return "parts", "", nil
		}
	}
	topSet := map[string]bool{}
	var tops []string
	for _, f := range files {
		if strings.Contains(f, "/") {
			t := strings.SplitN(f, "/", 2)[0]
			if !topSet[t] {
				topSet[t] = true
				tops = append(tops, t)
			}
		}
	}
	sort.Strings(tops)
	for _, marker := range []string{"pack.json", "rects.json"} {
		var found []string
		for _, t := range tops {
			if fileSet[t+"/"+marker] {
				found = append(found, t)
			}
		}
		if len(found) == 1 {
			if marker == "pack.json" {
				return "pack", found[0] + "/", nil
			}
			return "parts", found[0] + "/", nil
		}
		if len(found) > 1 {
			return "", "", refuse(problem("several_packs", nil, map[string]any{
				"names": joinNames(found[:5]),
			}))
		}
	}
	var deep []string
	for _, f := range files {
		if strings.HasSuffix(f, "/pack.json") || strings.HasSuffix(f, "/rects.json") {
			deep = append(deep, f)
		}
	}
	if len(deep) > 0 {
		sort.Slice(deep, func(i, j int) bool { return len(deep[i]) < len(deep[j]) })
		return "", "", refuse(problem("too_deep", displayName(deep[0]), nil))
	}
	looksParts := false
	re := regexp.MustCompile(`(?i)^(?:[^/]+/){0,2}(?:base|eyes\d*_[^/]+|mouth_[^/]+)\.png$`)
	for _, f := range files {
		if re.MatchString(f) {
			looksParts = true
			break
		}
	}
	if looksParts {
		return "", "", refuse(problem("missing_rects", nil, nil))
	}
	return "", "", refuse(problem("not_a_pack", nil, nil))
}

// stagePack validates a ready pack and copies its referenced files into
// d/pack with a fresh SHA256SUMS.
func (s *Store) stagePack(tree, prefix, d string, files []string) (*rig.Pack, []Problem, error) {
	root := tree
	if p := strings.TrimSuffix(prefix, "/"); p != "" {
		root = filepath.Join(tree, filepath.FromSlash(p))
	}
	if err := checkTextSizes(root, prefix, "pack.json", "SHA256SUMS"); err != nil {
		return nil, nil, err
	}
	pjBytes, _ := os.ReadFile(filepath.Join(root, "pack.json"))
	var pjDoc any
	_ = json.Unmarshal(pjBytes, &pjDoc)
	var refs []jsonRef
	jsonStrings(pjDoc, "", func(field, value string) {
		if strings.HasSuffix(strings.ToLower(value), ".png") {
			refs = append(refs, jsonRef{field: field, value: value})
		}
	})
	spelled := s.spellingProblems(refs, []string{root}, tree, files, "pack.json", prefix+"pack.json")
	if len(spelled) > 0 {
		return nil, nil, refuse(spelled...)
	}
	used := referencedImages(root, toRefPairs(refs), prefix)
	if err := s.checkSides(used); err != nil {
		return nil, nil, err
	}
	if err := s.checkMemory(used, "pack", 0); err != nil {
		return nil, nil, err
	}
	pack, err := rig.Load(root)
	if err != nil {
		return nil, nil, refuse(Explain(err, "pack", []string{tree, d, s.data}, prefix))
	}
	// Guard: the same referenced file under two spellings.
	keySeen := map[string]string{}
	var rels []string
	rels = append(rels, "pack.json")
	refSet := map[string]bool{"pack.json": true}
	for _, r := range refs {
		if !refSet[r.value] {
			refSet[r.value] = true
			rels = append(rels, r.value)
		}
	}
	for _, rel := range rels {
		k := nameKey(rel)
		if other, ok := keySeen[k]; ok && other != rel {
			return nil, nil, refuse(problem("name_case", prefix+"pack.json", map[string]any{
				"where": "pack.json", "got": displayName(rel), "actual": displayName(prefix + other),
			}))
		}
		keySeen[k] = rel
	}

	tmp := filepath.Join(d, "pack.tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return nil, nil, err
	}
	hashes := map[string]string{}
	for _, rel := range rels {
		src := filepath.Join(root, filepath.FromSlash(rel))
		dst := filepath.Join(tmp, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return nil, nil, err
		}
		data, err := os.ReadFile(src)
		if err != nil {
			return nil, nil, refuse(Explain(err, "pack", []string{tree, d, s.data}, prefix))
		}
		if err := os.WriteFile(dst, data, 0o600); err != nil {
			return nil, nil, err
		}
		hashes[rel] = sha256Bytes(data)
	}
	listing := sumsText(hashes)
	if sha256Hex(listing) != pack.SHA256 {
		return nil, nil, refuse(problem("unknown", nil, map[string]any{"detail": "copied pack differs from the checked one"}))
	}
	if err := os.WriteFile(filepath.Join(tmp, "SHA256SUMS"), []byte(listing), 0o600); err != nil {
		return nil, nil, err
	}
	if err := os.Rename(tmp, filepath.Join(d, "pack")); err != nil {
		return nil, nil, err
	}
	usedPNG := map[string]bool{}
	for _, r := range refs {
		usedPNG[prefix+r.value] = true
	}
	var unused []string
	for _, f := range files {
		if strings.HasPrefix(f, prefix) && strings.HasSuffix(strings.ToLower(f), ".png") && !usedPNG[f] {
			unused = append(unused, f)
		}
	}
	var extra []Problem
	if len(unused) > 0 {
		extra = append(extra, problem("unused_files", unused[0], map[string]any{"count": len(unused)}))
	}
	return pack, extra, nil
}

func toRefPairs(refs []jsonRef) [][2]string {
	out := make([][2]string, 0, len(refs))
	for _, r := range refs {
		out = append(out, [2]string{r.field, r.value})
	}
	return out
}

// stageParts builds a pack from rects.json plus base/sprites via importer.Build.
func (s *Store) stageParts(tree, prefix, d string, meta map[string]any, files []string, images []imgInfo) (*rig.Pack, []Problem, string, error) {
	root := tree
	if p := strings.TrimSuffix(prefix, "/"); p != "" {
		root = filepath.Join(tree, filepath.FromSlash(p))
	}
	rectsFile := prefix + "rects.json"
	rectsPath := filepath.Join(root, "rects.json")
	if err := checkTextSizes(root, prefix, "rects.json"); err != nil {
		return nil, nil, "", err
	}
	raw, err := os.ReadFile(rectsPath)
	if err != nil {
		return nil, nil, "", refuse(problem("bad_json", rectsFile, map[string]any{"detail": "要用 UTF-8 编码保存"}))
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	var doc any
	if jerr := json.Unmarshal(raw, &doc); jerr != nil {
		return nil, nil, "", refuse(problem("bad_json", rectsFile, map[string]any{"detail": jsonErrorDetail(raw, jerr)}))
	}
	docMap, ok := doc.(map[string]any)
	if !ok {
		return nil, nil, "", refuse(problem("bad_json", rectsFile, map[string]any{"detail": "最外层要是 {...} 对象"}))
	}
	for _, kv := range [][2]string{{"eyes", "眼睛"}, {"mouth", "嘴"}, {"brows", "眉毛"}} {
		key, part := kv[0], kv[1]
		v := docMap[key]
		if arr, ok := v.([]any); ok && len(arr) > 0 {
			allNumbers := true
			for _, c := range arr {
				if _, ok := jsonNumber(c); !ok {
					allNumbers = false
					break
				}
			}
			if allNumbers && len(arr) != 4 {
				return nil, nil, "", refuse(problem("rect_invalid", rectsFile, map[string]any{
					"part": part, "got": jsonMarshal(v),
				}))
			}
		}
	}
	docMap = normalizeRects(docMap)
	fileSet := map[string]bool{}
	for _, f := range files {
		fileSet[f] = true
	}
	spritesDir := filepath.Join(root, "sprites")
	hasSprites := false
	for _, f := range files {
		if strings.HasPrefix(f, prefix+"sprites/") {
			hasSprites = true
			break
		}
	}
	spriteDir := root
	spriteRel := prefix
	if hasSprites && isRealDir(spritesDir) {
		spriteDir = spritesDir
		spriteRel = prefix + "sprites/"
	}
	baseRel := prefix + "base.png"
	if !fileSet[baseRel] {
		baseRel = spriteRel + "base.png"
	}
	base := filepath.Join(tree, filepath.FromSlash(baseRel))
	var refused []Problem
	if !fileSet[prefix+"base.png"] && !fileSet[spriteRel+"base.png"] {
		refused = append(refused, problem("missing_base", prefix+"base.png", nil))
	}
	refused = append(refused, s.missingSprites(docMap, spriteDir, spriteRel)...)

	var allRefs [][2]string
	rectsRefs(docMap, "", func(field, value string) {
		allRefs = append(allRefs, [2]string{field, value})
	})
	top, _ := filepath.EvalSymlinks(root)
	if top == "" {
		top = root
	}
	for _, ref := range allRefs {
		if unsafeRef(ref[1], []string{root, spriteDir}, top) {
			refused = append(refused, problem("unsafe_path", rectsFile, nil))
			break
		}
	}
	if len(refused) > 0 {
		return nil, nil, "", refuse(refused...)
	}
	var refStructs []jsonRef
	for _, r := range allRefs {
		refStructs = append(refStructs, jsonRef{field: r[0], value: r[1]})
	}
	spelled := s.spellingProblems(refStructs, []string{root, spriteDir}, tree, files, "rects.json", rectsFile)
	if len(spelled) > 0 {
		return nil, nil, "", refuse(spelled...)
	}
	var mine []imgInfo
	for _, im := range images {
		if strings.HasPrefix(im.rel, prefix) {
			mine = append(mine, im)
		}
	}
	outputs := partsOutputs(docMap, mine, baseRel, []string{root, spriteDir}, tree)
	if err := s.checkMemory(mine, "parts", outputs); err != nil {
		return nil, nil, "", err
	}
	normalizedPath := filepath.Join(root, normalizedRects)
	normBytes, _ := json.Marshal(docMap)
	if err := os.WriteFile(normalizedPath, normBytes, 0o600); err != nil {
		return nil, nil, "", err
	}

	packID := ""
	idFrom := "rects"
	if _, isStr := docMap["id"].(string); !isStr {
		if id := deriveID(metaNameString(meta)); id != nil {
			packID = *id
			idFrom = "name"
		} else {
			packID = "avatar-" + randomHex(4)
			idFrom = "generated"
		}
	} else {
		packID = docMap["id"].(string)
	}
	label := ""
	if l, ok := docMap["label"].(string); ok && l != "" {
		label = l
	} else if l := labelFromName(metaNameString(meta)); l != nil {
		label = *l
	} else if packID != "" {
		label = packID
	} else if idv, _ := docMap["id"].(string); idv != "" {
		label = idv
	}
	outDir := filepath.Join(d, "pack")
	pack, err := importer.Build(importer.Options{
		Base:    base,
		Sprites: spriteDir,
		Rects:   normalizedPath,
		Out:     outDir,
		ID:      packID,
		Label:   label,
	})
	if err != nil {
		return nil, nil, "", refuse(Explain(err, "parts", []string{tree, d, s.data}, prefix))
	}
	return pack, nil, idFrom, nil
}

func metaNameString(meta map[string]any) string {
	if n, ok := meta["name"].(string); ok {
		return n
	}
	return ""
}

func jsonErrorDetail(data []byte, err error) string {
	if se, ok := err.(*json.SyntaxError); ok {
		offset := int(se.Offset)
		if offset > len(data) {
			offset = len(data)
		}
		line, col := 1, 1
		for i := 0; i < offset; i++ {
			if data[i] == '\n' {
				line++
				col = 1
			} else {
				col++
			}
		}
		return "第 " + strconv.Itoa(line) + " 行第 " + strconv.Itoa(col) + " 列附近"
	}
	return "格式不对"
}

// missingSprites reports the simple-layout required eye/mouth sprites.
func (s *Store) missingSprites(doc map[string]any, spriteDir, spriteRel string) []Problem {
	var out []Problem
	flat, err := os.ReadDir(spriteDir)
	if err != nil {
		return out
	}
	flatNames := map[string]bool{}
	for _, e := range flat {
		flatNames[e.Name()] = true
	}
	has := func(prefix, name string) bool {
		if flatNames[prefix+"_"+name+".png"] {
			return true
		}
		sub := filepath.Join(spriteDir, prefix)
		if flatNames[prefix] && isRealDir(sub) {
			if _, err := os.Stat(filepath.Join(sub, name+".png")); err == nil {
				return true
			}
		}
		return false
	}
	eyes := doc["eyes"]
	if em, ok := eyes.(map[string]any); ok {
		if _, hasStates := em["states"]; !hasStates {
			name, _ := em["name"].(string)
			if name == "" {
				name = "eyes"
			}
			if name == "eyes" {
				var missing []string
				for _, st := range []string{"open", "half", "closed"} {
					if !has("eyes", st) {
						missing = append(missing, st)
					}
				}
				if len(missing) > 0 {
					first := missing[0]
					names := make([]string, 0, len(missing))
					for _, st := range missing {
						names = append(names, eyeStateName(st)+"（eyes_"+st+".png）")
					}
					out = append(out, problem("missing_eyes", spriteRel+"eyes_"+first+".png", map[string]any{
						"missing": joinNames(names),
					}))
				}
			}
		}
	}
	if mouth, ok := doc["mouth"].(map[string]any); ok {
		if _, hasShapes := mouth["shapes"]; !hasShapes {
			var missing []string
			for _, shape := range []string{"X", "A", "I", "U", "E", "O"} {
				if !has("mouth", shape) {
					missing = append(missing, shape)
				}
			}
			if len(missing) > 0 {
				first := missing[0]
				names := make([]string, 0, len(missing))
				for _, sh := range missing {
					names = append(names, "嘴型『"+sh+"』（mouth_"+sh+".png）")
				}
				out = append(out, problem("missing_mouth", spriteRel+"mouth_"+first+".png", map[string]any{
					"missing": joinNames(names),
				}))
			}
		}
	}
	return out
}

// summary builds the import summary dict.
func (s *Store) summary(pack *rig.Pack, kind, directory string, name *string) map[string]any {
	variants := []any{}
	for _, v := range pack.Variants() {
		variants = append(variants, map[string]any{"id": v["id"], "label": v["label"]})
	}
	var nameV any
	if name != nil {
		nameV = *name
	}
	exprs := rig.Expressions(pack)
	if exprs == nil {
		exprs = []string{}
	}
	return map[string]any{
		"id":          pack.ID,
		"label":       pack.Label,
		"size":        []int{pack.W, pack.H},
		"variants":    variants,
		"expressions": exprs,
		"kind":        kind,
		"exists":      s.findID(pack.ID) != "",
		"bytes":       dirBytes(directory),
		"name":        nameV,
		"sha256":      pack.SHA256,
	}
}

// commit moves a checked candidate into the library. Caller holds mu.
func (s *Store) commit(candidate string, report map[string]any, meta map[string]any, as, pack string, activate bool) (map[string]any, error) {
	summary := asMap(report["summary"])
	if summary == nil {
		return nil, newStoreError(409, problem("import_not_ready", nil, nil))
	}
	srcID := asString(summary["id"])
	var target string
	if as == "new_version" {
		prefer := pack
		if prefer == "" {
			prefer = srcID
		}
		if real := s.findID(prefer); real != "" {
			target = real
		} else {
			target = prefer
		}
	} else {
		if pack != "" {
			if s.findID(pack) != "" {
				return nil, newStoreError(409, problem("id_taken", nil, map[string]any{"pack": pack}))
			}
			target = pack
		} else {
			target = s.uniqueID(srcID)
		}
	}
	sha := asString(summary["sha256"])
	if target != srcID {
		rewritten, err := s.rewriteID(candidate, target)
		if err != nil {
			return nil, err
		}
		sha = rewritten
	}
	add := dirBytes(candidate)
	used := dirBytes(s.packsDir)
	st := s.loadState()
	existing := s.versions(target)
	a := s.activeRaw(st)
	keepOld := map[int]bool{}
	if s.limits.Keep > 1 {
		start := len(existing) - (s.limits.Keep - 1)
		if start < 0 {
			start = 0
		}
		for _, n := range existing[start:] {
			keepOld[n] = true
		}
	}
	var prunable int64
	for _, n := range existing {
		if keepOld[n] {
			continue
		}
		if a != nil && a.Pack == target && a.Version == n {
			continue
		}
		prunable += dirBytes(s.vdir(target, n))
	}
	if used+add-prunable > s.limits.Total {
		return nil, newStoreError(422, problem("library_full", nil, map[string]any{
			"used": sizeText(used), "add": sizeText(add), "limit": sizeText(s.limits.Total),
		}))
	}
	nothingToShow := len(s.allVersions()) == 0 && a == nil
	info := stateEntry(st, target)
	n := nextNumber(info)
	for _, v := range existing {
		if v+1 > n {
			n = v + 1
		}
	}
	pdir := filepath.Join(s.packsDir, target)
	if _, err := os.Lstat(pdir); err == nil && !isRealDir(pdir) {
		return nil, newStoreError(409, problem("unknown", nil, map[string]any{
			"detail": "packs/" + target + " in the data directory is not a folder (a link or a file); move it away first",
		}))
	}
	if err := os.MkdirAll(pdir, 0o700); err != nil {
		return nil, err
	}
	tmp := filepath.Join(pdir, "."+strconv.Itoa(n)+".tmp-"+randomHex(4))
	if err := os.Rename(candidate, tmp); err != nil {
		return nil, err
	}
	now := timeNow()
	source := "upload"
	if msrc, ok := meta["source"].(string); ok && msrc != "" {
		source = msrc
	}
	versionMeta := map[string]any{
		"id":          target,
		"version":     n,
		"label":       summary["label"],
		"size":        summary["size"],
		"variants":    summary["variants"],
		"expressions": summary["expressions"],
		"bytes":       add,
		"kind":        summary["kind"],
		"source":      source,
		"name":        meta["name"],
		"imported_at": nowISO(now),
		"imported":    float64(now.UnixNano()) / 1e9,
		"sha256":      sha,
		"warnings":    report["warnings"],
	}
	if err := writeJSONIndent(filepath.Join(tmp, "meta.json"), versionMeta); err != nil {
		return nil, err
	}
	finalDir := filepath.Join(pdir, strconv.Itoa(n))
	if err := os.Rename(tmp, finalDir); err != nil {
		return nil, err
	}
	fsyncDir(pdir)
	info["next"] = n + 1
	activated := activate || nothingToShow
	if activated {
		var remembered any
		if rv, ok := info["variant"]; ok {
			remembered = rv
		}
		ids := []string{}
		for _, v := range asList(summary["variants"]) {
			if vm, ok := v.(map[string]any); ok {
				ids = append(ids, asString(vm["id"]))
			}
		}
		var variant any
		if rs, ok := remembered.(string); ok && intsContainsString(ids, rs) {
			variant = rs
		} else {
			variant = nil
		}
		st["active"] = map[string]any{"pack": target, "version": n, "variant": variant}
		info["variant"] = variant
	}
	if err := s.saveState(st); err != nil {
		return nil, err
	}
	removed := s.prune(target, st)
	var commitWarnings []Problem
	if len(removed) > 0 {
		versionsText := []string{}
		for _, v := range removed {
			versionsText = append(versionsText, "第 "+strconv.Itoa(v)+" 版")
		}
		commitWarnings = append(commitWarnings, problem("pruned", nil, map[string]any{
			"keep": s.limits.Keep, "versions": strings.Join(versionsText, "、"),
		}))
	}
	usedAfter := dirBytes(s.packsDir)
	if usedAfter >= s.limits.WarnTotal {
		commitWarnings = append(commitWarnings, problem("library_near_full", nil, map[string]any{
			"used": sizeText(usedAfter), "limit": sizeText(s.limits.Total),
		}))
	}
	return map[string]any{
		"pack":      target,
		"version":   n,
		"activated": activated,
		"removed":   removed,
		"warnings":  commitWarnings,
	}, nil
}

func (s *Store) uniqueID(base string) string {
	if s.findID(base) == "" {
		return base
	}
	stem := regexp.MustCompile(`-\d+$`).ReplaceAllString(base, "")
	if len(stem) > 120 {
		stem = stem[:120]
	}
	if stem == "" {
		stem = "avatar"
	}
	for i := 2; i < 10000; i++ {
		candidate := stem + "-" + strconv.Itoa(i)
		if s.findID(candidate) == "" {
			return candidate
		}
	}
	return stem + "-" + randomHex(4)
}

// rewriteID sets pack.json's id in a candidate pack and refreshes
// SHA256SUMS; returns the new listing sha256.
func (s *Store) rewriteID(candidate, newID string) (string, error) {
	pj := filepath.Join(candidate, "pack.json")
	data, err := os.ReadFile(pj)
	if err != nil {
		return "", err
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return "", err
	}
	doc["id"] = newID
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", err
	}
	out = append(out, '\n')
	if err := atomicWrite(pj, out, 0o600); err != nil {
		return "", err
	}
	sumsPath := filepath.Join(candidate, "SHA256SUMS")
	hashes := map[string]string{}
	if raw, err := os.ReadFile(sumsPath); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			m := regexp.MustCompile(`^([0-9a-f]{64}) [ *](.+)$`).FindStringSubmatch(line)
			if m != nil {
				hashes[m[2]] = m[1]
			}
		}
	}
	hashes["pack.json"] = sha256Bytes(out)
	listing := sumsText(hashes)
	if err := atomicWrite(sumsPath, []byte(listing), 0o600); err != nil {
		return "", err
	}
	return sha256Hex(listing), nil
}
