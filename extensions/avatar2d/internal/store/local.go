package store

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/rig"
)

// expandPath expands a leading ~ like Python os.path.expanduser.
func expandPath(p string) string {
	if p == "" {
		return ""
	}
	if p == "~" {
		if h, err := os.UserHomeDir(); err == nil {
			return h
		}
		return p
	}
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[2:])
		}
	}
	return p
}

// checkLocal validates a local pack directory (the pack_path setting).
func (s *Store) checkLocal(path string) map[string]any {
	result := map[string]any{
		"ok":       false,
		"errors":   []Problem{},
		"warnings": []Problem{},
		"summary":  nil,
	}
	raw := path
	p := expandPath(raw)
	if p == "" || !filepath.IsAbs(p) {
		result["errors"] = []Problem{problem("local_relative", nil, nil)}
		return result
	}
	st, err := os.Stat(p)
	if err != nil {
		result["errors"] = []Problem{problem("local_missing", nil, nil)}
		return result
	}
	if !st.IsDir() {
		result["errors"] = []Problem{problem("local_not_dir", nil, nil)}
		return result
	}
	if _, err := os.Stat(filepath.Join(p, "pack.json")); err != nil {
		code := "local_not_pack"
		if _, err := os.Stat(filepath.Join(p, "rects.json")); err == nil {
			code = "local_parts"
		}
		result["errors"] = []Problem{problem(code, nil, nil)}
		return result
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		real = p
	}
	runCheck := func() (summary map[string]any, warnings []Problem, problems []Problem) {
		var files []string
		_ = filepath.WalkDir(real, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				return nil
			}
			rel, rerr := filepath.Rel(real, path)
			if rerr != nil {
				return nil
			}
			files = append(files, relSlash(rel))
			if len(files) > s.limits.Entries {
				return refuse(problem("local_too_many_files", nil, map[string]any{"limit": s.limits.Entries}))
			}
			return nil
		})
		if len(files) > s.limits.Entries {
			return nil, nil, []Problem{problem("local_too_many_files", nil, map[string]any{"limit": s.limits.Entries})}
		}
		images, rerr := s.checkImages(real, files)
		if rerr != nil {
			if rf, ok := rerr.(*refusal); ok {
				return nil, nil, rf.problems
			}
			return nil, nil, []Problem{Explain(rerr, "local", []string{real, p}, "")}
		}
		if rerr := checkTextSizes(real, "", "pack.json", "SHA256SUMS"); rerr != nil {
			if rf, ok := rerr.(*refusal); ok {
				return nil, nil, rf.problems
			}
			return nil, nil, []Problem{Explain(rerr, "local", []string{real, p}, "")}
		}
		pjBytes, _ := os.ReadFile(filepath.Join(real, "pack.json"))
		var pjDoc any
		_ = jsonUnmarshal(pjBytes, &pjDoc)
		var refs []jsonRef
		jsonStrings(pjDoc, "", func(field, value string) {
			if strings.HasSuffix(strings.ToLower(value), ".png") {
				refs = append(refs, jsonRef{field: field, value: value})
			}
		})
		if spelled := s.spellingProblems(refs, []string{real}, real, files, "pack.json", "pack.json"); len(spelled) > 0 {
			return nil, nil, spelled
		}
		used := referencedImages(real, toRefPairs(refs), "")
		if rerr := s.checkSides(used); rerr != nil {
			if rf, ok := rerr.(*refusal); ok {
				return nil, nil, rf.problems
			}
		}
		if rerr := s.checkMemory(used, "local", 0); rerr != nil {
			if rf, ok := rerr.(*refusal); ok {
				return nil, nil, rf.problems
			}
			return nil, nil, []Problem{Explain(rerr, "local", []string{real, p}, "")}
		}
		pack, lerr := rig.Load(real)
		if lerr != nil {
			return nil, nil, []Problem{Explain(lerr, "local", []string{real, p}, "")}
		}
		var bytesTotal int64
		for _, r := range refs {
			if fi, err := os.Stat(filepath.Join(real, filepath.FromSlash(r.value))); err == nil {
				bytesTotal += fi.Size()
			}
		}
		summary = s.summary(pack, "local", real, nil)
		summary["id_from"] = "pack"
		summary["bytes"] = bytesTotal
		warnings = s.packWarnings(pack, "local", "")
		_ = images
		return summary, warnings, nil
	}

	summary, warnings, problems := runCheck()
	if len(problems) > 0 {
		if len(problems) > maxProblems {
			problems = problems[:maxProblems]
		}
		result["errors"] = problems
		return result
	}
	result["ok"] = true
	result["summary"] = summary
	result["warnings"] = warnings
	return result
}

// localInfo is checkLocal of the pack_path setting, cached until pack.json
// changes. Returns nil when unset or invalid.
func (s *Store) localInfo() map[string]any {
	if s.localPath == "" {
		return nil
	}
	p := expandPath(s.localPath)
	st, err := os.Stat(filepath.Join(p, "pack.json"))
	if err != nil {
		return nil
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		real = p
	}
	key := [3]any{real, st.ModTime().UnixNano(), st.Size()}

	s.localMu.Lock()
	cached := s.localCache
	if cached != nil && cached.key == key {
		res := cached.res
		s.localMu.Unlock()
		if ok, _ := res["ok"].(bool); ok {
			return res
		}
		return nil
	}
	s.localMu.Unlock()

	res := s.checkLocal(p)
	res["dir"] = real

	s.localMu.Lock()
	s.localCache = &localCacheEntry{key: key, res: res}
	s.localMu.Unlock()

	if ok, _ := res["ok"].(bool); ok {
		return res
	}
	return nil
}

// ValidateLocal checks the on-disk footprint as well as the decoded pack.
func ValidateLocal(path string) error {
	var size int64
	count := 0
	lim := defaultLimits()
	err := filepath.WalkDir(path, func(name string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() {
			return fmt.Errorf("本机角色包目录只能包含普通文件。")
		}
		count++
		size += st.Size()
		if count > lim.Files || size > lim.Unpacked {
			return fmt.Errorf("本机角色包目录超过 300 MB 或 2000 个文件。")
		}
		if filepath.Base(name) == "pack.json" && st.Size() > maxTextBytes {
			return fmt.Errorf("pack.json 超过 1 MB。")
		}
		return nil
	})
	if err != nil {
		return err
	}
	_, err = rig.Load(path)
	return err
}
