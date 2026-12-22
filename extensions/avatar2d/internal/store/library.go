package store

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type activeSel struct {
	Pack    string
	Version int
	Variant any
}

// ---------------------------------------------------------------------------
// scanning (caller holds s.mu for the public methods; these never lock)
// ---------------------------------------------------------------------------

func (s *Store) packIDs() []string {
	names, err := os.ReadDir(s.packsDir)
	if err != nil {
		return []string{}
	}
	var out []string
	for _, e := range names {
		n := e.Name()
		if idRe.MatchString(n) && isRealDir(filepath.Join(s.packsDir, n)) {
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		ki, kj := strings.ToLower(out[i]), strings.ToLower(out[j])
		if ki != kj {
			return ki < kj
		}
		return out[i] < out[j]
	})
	return out
}

func (s *Store) versions(pid string) []int {
	if !idRe.MatchString(pid) {
		return []int{}
	}
	d := filepath.Join(s.packsDir, pid)
	if !isRealDir(d) {
		return []int{}
	}
	names, err := os.ReadDir(d)
	if err != nil {
		return []int{}
	}
	var out []int
	for _, e := range names {
		n := e.Name()
		if !versionRe.MatchString(n) || !isRealDir(filepath.Join(d, n)) {
			continue
		}
		if _, err := os.Stat(filepath.Join(d, n, "pack.json")); err != nil {
			continue
		}
		v, _ := strconv.Atoi(n)
		out = append(out, v)
	}
	sort.Ints(out)
	return out
}

func (s *Store) vdir(pid string, n int) string {
	return filepath.Join(s.packsDir, pid, strconv.Itoa(n))
}

// findID returns the library id equal to pid ignoring case, but only when
// it has at least one version.
func (s *Store) findID(pid string) string {
	if !idRe.MatchString(pid) {
		return ""
	}
	key := strings.ToLower(pid)
	for _, existing := range s.packIDs() {
		if strings.ToLower(existing) == key && len(s.versions(existing)) > 0 {
			return existing
		}
	}
	return ""
}

func (s *Store) allVersions() [][2]any {
	var out [][2]any
	for _, pid := range s.packIDs() {
		for _, n := range s.versions(pid) {
			out = append(out, [2]any{pid, n})
		}
	}
	return out
}

// meta reads a version's meta.json, synthesising minimal facts from
// pack.json when it is missing.
func (s *Store) meta(pid string, n int) map[string]any {
	dir := s.vdir(pid, n)
	if m, ok := readJSON(filepath.Join(dir, "meta.json")).(map[string]any); ok && m["id"] == pid {
		return m
	}
	pj, _ := readJSON(filepath.Join(dir, "pack.json")).(map[string]any)
	if pj == nil {
		pj = map[string]any{}
	}
	variants := []any{}
	if pv, ok := pj["variants"].([]any); ok {
		for _, v := range pv {
			vm, ok := v.(map[string]any)
			if !ok {
				continue
			}
			label, _ := vm["label"].(string)
			if label == "" {
				label = asString(vm["id"])
			}
			variants = append(variants, map[string]any{"id": vm["id"], "label": label})
		}
	}
	label := asString(pj["label"])
	if label == "" {
		label = pid
	}
	return map[string]any{
		"id":          pid,
		"version":     n,
		"label":       label,
		"size":        pj["size"],
		"variants":    variants,
		"expressions": []any{},
		"bytes":       dirBytes(dir),
		"source":      "upload",
		"warnings":    []any{},
	}
}

// activeRaw returns the stored selection if it still exists.
func (s *Store) activeRaw(st map[string]any) *activeSel {
	a, ok := st["active"].(map[string]any)
	if !ok {
		return nil
	}
	pid, _ := a["pack"].(string)
	n, ok := jsonInt(a["version"])
	if !ok {
		return nil
	}
	variant := a["variant"]
	if n == localVersion {
		info := s.localInfo()
		if info == nil {
			return nil
		}
		sum := asMap(info["summary"])
		if asString(sum["id"]) != pid {
			return nil
		}
		return &activeSel{Pack: pid, Version: n, Variant: variant}
	}
	if intsContains(s.versions(pid), n) {
		return &activeSel{Pack: pid, Version: n, Variant: variant}
	}
	return nil
}

func versionEntry(pid string, n int, meta map[string]any, active *activeSel) map[string]any {
	label, _ := meta["label"].(string)
	if label == "" {
		label = pid
	}
	entry := map[string]any{
		"version":     n,
		"label":       label,
		"size":        meta["size"],
		"bytes":       meta["bytes"],
		"imported_at": meta["imported_at"],
		"name":        meta["name"],
		"active":      active != nil && active.Pack == pid && active.Version == n,
	}
	if _, ok := entry["bytes"]; !ok {
		entry["bytes"] = int64(0)
	}
	return entry
}

func (s *Store) packEntry(pid string, st map[string]any, active *activeSel, withVersions bool) map[string]any {
	vs := s.versions(pid)
	if len(vs) == 0 {
		return nil
	}
	isActive := active != nil && active.Pack == pid && intsContains(vs, active.Version)
	chosen := vs[len(vs)-1]
	if isActive {
		chosen = active.Version
	}
	meta := s.meta(pid, chosen)
	metas := map[int]map[string]any{}
	for _, n := range vs {
		if n == chosen {
			metas[n] = meta
		} else {
			metas[n] = s.meta(pid, n)
		}
	}
	var totalBytes int64
	for _, m := range metas {
		if b, ok := jsonNumber(m["bytes"]); ok {
			totalBytes += int64(b)
		}
	}
	label, _ := meta["label"].(string)
	if label == "" {
		label = pid
	}
	source, _ := meta["source"].(string)
	if source == "" {
		source = "upload"
	}
	warnings := asList(meta["warnings"])
	var variant any
	if pe, ok := st["packs"].(map[string]any)[pid].(map[string]any); ok {
		variant = pe["variant"]
	}
	entry := map[string]any{
		"id":          pid,
		"label":       label,
		"version":     chosen,
		"latest":      vs[len(vs)-1],
		"size":        meta["size"],
		"variants":    meta["variants"],
		"expressions": meta["expressions"],
		"bytes":       totalBytes,
		"source":      source,
		"active":      isActive,
		"variant":     variant,
		"warnings":    len(warnings),
	}
	if withVersions {
		ve := make([]any, 0, len(vs))
		for i := len(vs) - 1; i >= 0; i-- {
			ve = append(ve, versionEntry(pid, vs[i], metas[vs[i]], active))
		}
		entry["versions"] = ve
	}
	return entry
}

func (s *Store) localEntry(active *activeSel) map[string]any {
	info := s.localInfo()
	if info == nil {
		return nil
	}
	sum := asMap(info["summary"])
	warnings := asList(info["warnings"])
	return map[string]any{
		"id":          sum["id"],
		"label":       sum["label"],
		"version":     localVersion,
		"latest":      localVersion,
		"size":        sum["size"],
		"variants":    sum["variants"],
		"expressions": sum["expressions"],
		"bytes":       sum["bytes"],
		"source":      "local",
		"active":      true,
		"variant":     nil,
		"warnings":    len(warnings),
	}
}

// Packs returns the library entries; when versions is true each entry also
// carries its version list, newest first.
func (s *Store) Packs(versions bool) []map[string]any {
	s.mu.Lock()
	st := s.loadState()
	active := s.activeRaw(st)
	var out []map[string]any
	for _, pid := range s.packIDs() {
		if e := s.packEntry(pid, st, active, versions); e != nil {
			out = append(out, e)
		}
	}
	s.mu.Unlock()

	local := s.localEntry(active)
	if local != nil {
		for _, e := range out {
			e["active"] = false
		}
		if versions {
			local["versions"] = []any{}
		}
		out = append(out, local)
	}
	if out == nil {
		out = []map[string]any{}
	}
	return out
}

// checkVersion validates a requested version. 0 means unspecified/latest.
func checkVersion(version int) error {
	if version < 0 {
		return newStoreError(400, problem("bad_request", nil, map[string]any{"detail": "版本号要是非负整数。"}))
	}
	return nil
}

func (s *Store) resolve(pid string, version int) (string, int, error) {
	if err := checkVersion(version); err != nil {
		return "", 0, err
	}
	real := s.findID(pid)
	if real == "" {
		return "", 0, newStoreError(404, problem("unknown_pack", nil, map[string]any{"pack": pid, "version": ""}))
	}
	vs := s.versions(real)
	if version == 0 {
		st := s.loadState()
		a := s.activeRaw(st)
		if a != nil && a.Pack == real && intsContains(vs, a.Version) {
			return real, a.Version, nil
		}
		return real, vs[len(vs)-1], nil
	}
	if !intsContains(vs, version) {
		return "", 0, newStoreError(404, problem("unknown_pack", nil, map[string]any{
			"pack": pid, "version": "的第 " + strconv.Itoa(version) + " 版",
		}))
	}
	return real, version, nil
}

// Pack returns one pack entry with its versions and import report.
func (s *Store) Pack(id string, version int) (map[string]any, error) {
	if err := checkVersion(version); err != nil {
		return nil, err
	}
	if version == 0 && s.findID(id) == "" {
		info := s.localInfo()
		if info != nil && asString(asMap(info["summary"])["id"]) == id {
			entry := s.localEntry(nil)
			warnings := asList(info["warnings"])
			entry["versions"] = []any{}
			entry["report"] = map[string]any{"warnings": warnings}
			return entry, nil
		}
		return nil, newStoreError(404, problem("unknown_pack", nil, map[string]any{"pack": id, "version": ""}))
	}
	s.mu.Lock()
	real, n, err := s.resolve(id, version)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	st := s.loadState()
	active := s.activeRaw(st)
	entry := s.packEntry(real, st, active, true)
	meta := s.meta(real, n)
	s.mu.Unlock()

	warnings := asList(meta["warnings"])
	entry["version"] = n
	entry["label"] = meta["label"]
	entry["size"] = meta["size"]
	entry["variants"] = meta["variants"]
	entry["expressions"] = meta["expressions"]
	entry["source"] = meta["source"]
	entry["kind"] = meta["kind"]
	entry["name"] = meta["name"]
	entry["imported_at"] = meta["imported_at"]
	entry["sha256"] = meta["sha256"]
	entry["active"] = active != nil && active.Pack == real && active.Version == n
	entry["report"] = map[string]any{"warnings": warnings}
	return entry, nil
}

// Active returns the current pack directory and its selection metadata.
// An empty dir means nothing is active.
func (s *Store) Active() (string, map[string]any, error) {
	s.mu.Lock()
	st := s.loadState()
	a := s.activeRaw(st)
	if a != nil && a.Version != localVersion {
		dir := s.vdir(a.Pack, a.Version)
		source := "upload"
		if m := s.meta(a.Pack, a.Version); m != nil {
			if src, ok := m["source"].(string); ok && src != "" {
				source = src
			}
		}
		s.mu.Unlock()
		return dir, map[string]any{
			"pack": a.Pack, "version": a.Version, "variant": a.Variant, "source": source,
		}, nil
	}
	if a == nil {
		var pid string
		if stored, ok := st["active"].(map[string]any); ok {
			if p, _ := stored["pack"].(string); p != "" {
				pid = s.findID(p)
			}
		}
		var candidates []string
		if pid != "" {
			candidates = append(candidates, pid)
		}
		candidates = append(candidates, s.packIDs()...)
		for _, cand := range candidates {
			vs := s.versions(cand)
			if len(vs) == 0 {
				continue
			}
			n := vs[len(vs)-1]
			var variant any
			if pe, ok := st["packs"].(map[string]any)[cand].(map[string]any); ok {
				variant = pe["variant"]
			}
			source := "upload"
			if m := s.meta(cand, n); m != nil {
				if src, ok := m["source"].(string); ok && src != "" {
					source = src
				}
			}
			dir := s.vdir(cand, n)
			s.mu.Unlock()
			return dir, map[string]any{
				"pack": cand, "version": n, "variant": variant, "source": source,
			}, nil
		}
	}
	s.mu.Unlock()

	info := s.localInfo()
	if info != nil && (a == nil || a.Pack == asString(asMap(info["summary"])["id"])) {
		sum := asMap(info["summary"])
		var variant any
		if a != nil {
			variant = a.Variant
		}
		return asString(info["dir"]), map[string]any{
			"pack": sum["id"], "version": localVersion, "variant": variant, "source": "local",
		}, nil
	}
	return "", nil, nil
}

// SetActive makes (id, version, variant) the current selection. version 0
// means the pack's newest version. variant "" means the remembered/default.
func (s *Store) SetActive(id string, version int, variant string) (map[string]any, error) {
	if err := checkVersion(version); err != nil {
		return nil, err
	}
	var localInfo map[string]any
	if version == 0 && s.findID(id) == "" {
		info := s.localInfo()
		if info != nil && asString(asMap(info["summary"])["id"]) == id {
			localInfo = info
		} else {
			return nil, newStoreError(404, problem("unknown_pack", nil, map[string]any{"pack": id, "version": ""}))
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.loadState()
	var real string
	var n int
	var variants []any
	if localInfo != nil {
		real = id
		n = localVersion
		variants = asMap(localInfo["summary"])["variants"].([]any)
	} else {
		r, nn, err := s.resolve(id, version)
		if err != nil {
			return nil, err
		}
		real, n = r, nn
		if version == 0 {
			n = s.versions(real)[len(s.versions(real))-1]
		}
		variants = asList(s.meta(real, n)["variants"])
	}
	ids := []string{}
	for _, v := range variants {
		if vm, ok := v.(map[string]any); ok {
			ids = append(ids, asString(vm["id"]))
		}
	}
	var variantValue any
	if variant != "" {
		if !intsContainsString(ids, variant) {
			return nil, newStoreError(422, problem("unknown_variant", nil, map[string]any{
				"pack": real, "variant": variant, "variants": joinNames(ids),
			}))
		}
		variantValue = variant
	} else {
		remembered, _ := stateEntry(st, real)["variant"].(string)
		if intsContainsString(ids, remembered) {
			variantValue = remembered
		} else {
			variantValue = nil
		}
	}
	st["active"] = map[string]any{"pack": real, "version": n, "variant": variantValue}
	if localInfo == nil {
		stateEntry(st, real)["variant"] = variantValue
	}
	if err := s.saveState(st); err != nil {
		return nil, err
	}
	return map[string]any{"pack": real, "version": n, "variant": variantValue}, nil
}

func intsContainsString(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// Delete removes one version (version > 0) or the whole pack (version 0).
// The active version is refused unless it is all that remains in the library.
func (s *Store) Delete(id string, version int) (map[string]any, error) {
	if err := checkVersion(version); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	real := s.findID(id)
	if real == "" {
		info := s.localInfo()
		if info != nil && asString(asMap(info["summary"])["id"]) == id {
			return nil, newStoreError(409, problem("local_not_stored", nil, nil))
		}
		return nil, newStoreError(404, problem("unknown_pack", nil, map[string]any{"pack": id, "version": ""}))
	}
	vs := s.versions(real)
	if version != 0 && !intsContains(vs, version) {
		return nil, newStoreError(404, problem("unknown_pack", nil, map[string]any{
			"pack": id, "version": "的第 " + strconv.Itoa(version) + " 版",
		}))
	}
	targets := vs
	if version != 0 {
		targets = []int{version}
	}
	st := s.loadState()
	a := s.activeRaw(st)
	clearsActive := a != nil && a.Pack == real && intsContains(targets, a.Version)
	if clearsActive && len(s.allVersions()) > len(targets) {
		label := asString(s.meta(real, a.Version)["label"])
		if label == "" {
			label = real
		}
		return nil, newStoreError(409, problem("active_delete", nil, map[string]any{"label": label}))
	}
	for _, n := range targets {
		if err := s.removeTree(s.vdir(real, n)); err != nil {
			return nil, err
		}
	}
	if len(s.versions(real)) == 0 {
		if err := s.removeTree(filepath.Join(s.packsDir, real)); err != nil {
			return nil, err
		}
		maxV := vs[len(vs)-1]
		s.forgetPack(st, real, maxV+1)
	}
	if clearsActive {
		st["active"] = nil
	}
	if err := s.saveState(st); err != nil {
		return nil, err
	}
	return map[string]any{"pack": real, "deleted": targets, "active": st["active"]}, nil
}

// Usage reports library and staging sizes.
func (s *Store) Usage() map[string]any {
	s.mu.Lock()
	used := dirBytes(s.packsDir)
	all := s.allVersions()
	staging := dirBytes(s.importsDir)
	s.mu.Unlock()
	packSet := map[string]bool{}
	for _, v := range all {
		packSet[v[0].(string)] = true
	}
	return map[string]any{
		"bytes":     used,
		"limit":     s.limits.Total,
		"warn_at":   s.limits.WarnTotal,
		"near_full": used >= s.limits.WarnTotal,
		"staging":   staging,
		"packs":     len(packSet),
		"versions":  len(all),
	}
}

// prune deletes versions beyond the newest Keep, never the active one.
// Caller holds s.mu.
func (s *Store) prune(pid string, st map[string]any) []int {
	vs := s.versions(pid)
	a := s.activeRaw(st)
	keep := map[int]bool{}
	if s.limits.Keep > 0 {
		start := len(vs) - s.limits.Keep
		if start < 0 {
			start = 0
		}
		for _, n := range vs[start:] {
			keep[n] = true
		}
	}
	if a != nil && a.Pack == pid {
		keep[a.Version] = true
	}
	removed := []int{}
	for _, n := range vs {
		if !keep[n] {
			_ = s.removeTree(s.vdir(pid, n))
			removed = append(removed, n)
		}
	}
	return removed
}
