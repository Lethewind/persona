package store

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeriveID(t *testing.T) {
	cases := map[string]string{
		"My Avatar.zip": "My-Avatar",
		"my-avatar.ZIP": "my-avatar",
		"":              "",
	}
	for name, want := range cases {
		got := deriveID(name)
		if want == "" {
			if got != nil {
				t.Fatalf("deriveID(%q) = %q, want nil", name, *got)
			}
			continue
		}
		if got == nil || *got != want {
			t.Fatalf("deriveID(%q) = %v, want %q", name, got, want)
		}
	}
	// A pure-Chinese name keeps no ASCII part: avatar-<8 hex>.
	got := deriveID("我的头像.zip")
	if got == nil || !strings.HasPrefix(*got, "avatar-") || len(*got) != len("avatar-")+8 {
		t.Fatalf("deriveID(中文) = %v, want avatar-<8hex>", got)
	}
	if again := deriveID("我的头像.zip"); *again != *got {
		t.Fatalf("deriveID not deterministic: %s vs %s", *got, *again)
	}
	// Different Chinese names must not collide.
	a := *deriveID("张三.zip")
	b := *deriveID("李四.zip")
	if a == b {
		t.Fatalf("different names derived same id %q", a)
	}
}

func TestProblemChineseAndMissingFacts(t *testing.T) {
	p := problem("too_big", nil, map[string]any{"got": "10 MB", "limit": "1 MB"})
	if !strings.Contains(p.Message, "10 MB") || !strings.Contains(p.Message, "1 MB") {
		t.Fatalf("message not rendered: %s", p.Message)
	}
	if p.File != nil {
		t.Fatalf("file should be null, got %v", p.File)
	}
	p2 := problem("unknown_code_xyz", nil, nil)
	if !strings.Contains(p2.Message, "unknown_code_xyz") {
		t.Fatalf("unknown code should embed code as detail: %s", p2.Message)
	}
	p3 := problem("bad_request", nil, map[string]any{"detail": "版本号要是非负整数。"})
	if p3.Message != "版本号要是非负整数。" {
		t.Fatalf("bad_request message = %q", p3.Message)
	}
}

func TestSizeText(t *testing.T) {
	if got := sizeText(0); got != "1 KB" {
		t.Fatalf("sizeText(0) = %q", got)
	}
	if got := sizeText(312 * MiB); got != "312 MB" {
		t.Fatalf("sizeText(312MiB) = %q", got)
	}
	if got := sizeText(int64(1.5 * float64(MiB))); got != "1.5 MB" {
		t.Fatalf("sizeText(1.5MiB) = %q", got)
	}
	if got := sizeText(GiB); got != "1 GB" {
		t.Fatalf("sizeText(1GiB) = %q", got)
	}
}

// ---------------------------------------------------------------------------
// zip refusal paths (these stop before any pack validation/import)
// ---------------------------------------------------------------------------

func zipBytes(t *testing.T, mutate func(*zip.Writer)) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	if mutate != nil {
		mutate(w)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func addZipFile(t *testing.T, w *zip.Writer, name, content string) {
	t.Helper()
	f, err := w.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
}

func firstErrorCode(res map[string]any) string {
	errs, _ := res["errors"].([]Problem)
	if len(errs) == 0 {
		return ""
	}
	return errs[0].Code
}

func TestImportZipRejectsNonZip(t *testing.T) {
	s, err := New(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	res := s.ImportZip([]byte("this is not a zip"), "x.zip", "new_version", "", false)
	if res["ok"] == true {
		t.Fatal("expected failure")
	}
	if code := firstErrorCode(res); code != "not_zip" {
		t.Fatalf("code = %q, want not_zip", code)
	}
}

func TestImportZipRejectsSymlinkEntry(t *testing.T) {
	s, err := New(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	data := zipBytes(t, func(w *zip.Writer) {
		h := &zip.FileHeader{Name: "link"}
		h.SetMode(os.ModeSymlink | 0o777)
		f, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write([]byte("/etc/passwd"))
	})
	res := s.ImportZip(data, "link.zip", "new_version", "", false)
	if code := firstErrorCode(res); code != "symlink" {
		t.Fatalf("code = %q, want symlink; errors=%v", code, res["errors"])
	}
}

func TestImportZipRejectsPathTraversal(t *testing.T) {
	s, err := New(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	data := zipBytes(t, func(w *zip.Writer) {
		addZipFile(t, w, "../evil.txt", "x")
	})
	res := s.ImportZip(data, "evil.zip", "new_version", "", false)
	if code := firstErrorCode(res); code != "unsafe_path" {
		t.Fatalf("code = %q, want unsafe_path; errors=%v", code, res["errors"])
	}
}

func TestImportZipRejectsDuplicateNames(t *testing.T) {
	s, err := New(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	data := zipBytes(t, func(w *zip.Writer) {
		addZipFile(t, w, "A.txt", "one")
		addZipFile(t, w, "a.txt", "two")
	})
	res := s.ImportZip(data, "dup.zip", "new_version", "", false)
	if code := firstErrorCode(res); code != "duplicate" {
		t.Fatalf("code = %q, want duplicate; errors=%v", code, res["errors"])
	}
}

func TestImportZipEmptyAndUnrecognized(t *testing.T) {
	s, err := New(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	empty := zipBytes(t, nil)
	res := s.ImportZip(empty, "empty.zip", "new_version", "", false)
	if code := firstErrorCode(res); code != "not_a_pack" {
		t.Fatalf("empty zip code = %q, want not_a_pack", code)
	}

	plain := zipBytes(t, func(w *zip.Writer) {
		addZipFile(t, w, "readme.txt", "hello")
	})
	res2 := s.ImportZip(plain, "plain.zip", "new_version", "", false)
	if code := firstErrorCode(res2); code != "not_a_pack" {
		t.Fatalf("plain zip code = %q, want not_a_pack", code)
	}
}

func TestImportZipBadArguments(t *testing.T) {
	s, err := New(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	res := s.ImportZip([]byte("x"), "n.zip", "bogus", "", false)
	if code := firstErrorCode(res); code != "bad_request" {
		t.Fatalf("as code = %q", code)
	}
	res = s.ImportZip([]byte("x"), "n.zip", "new_pack", "bad id!", false)
	if code := firstErrorCode(res); code != "invalid_id" {
		t.Fatalf("pack id code = %q", code)
	}
}

// ---------------------------------------------------------------------------
// library lifecycle with hand-made on-disk versions
// ---------------------------------------------------------------------------

func writeFixtureVersion(t *testing.T, s *Store, pid string, n int, meta map[string]any) {
	t.Helper()
	dir := s.vdir(pid, n)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pack.json"), []byte(`{"id":"`+pid+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if meta == nil {
		meta = map[string]any{}
	}
	meta["id"] = pid
	meta["version"] = n
	if err := writeJSONIndent(filepath.Join(dir, "meta.json"), meta); err != nil {
		t.Fatal(err)
	}
}

func TestActiveSetAndDeleteLifecycle(t *testing.T) {
	s, err := New(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	writeFixtureVersion(t, s, "foo", 1, map[string]any{"label": "Foo"})
	writeFixtureVersion(t, s, "foo", 2, map[string]any{"label": "Foo v2"})

	packs := s.Packs(true)
	if len(packs) != 1 {
		t.Fatalf("packs = %d, want 1", len(packs))
	}
	if packs[0]["id"] != "foo" || packs[0]["latest"] != 2 {
		t.Fatalf("entry wrong: %v", packs[0])
	}
	versions, ok := packs[0]["versions"].([]any)
	if !ok || len(versions) != 2 {
		t.Fatalf("versions = %v", packs[0]["versions"])
	}

	sel, err := s.SetActive("foo", 2, "")
	if err != nil {
		t.Fatal(err)
	}
	if sel["version"] != 2 {
		t.Fatalf("set active = %v", sel)
	}
	dir, meta, err := s.Active()
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(dir) != "2" || meta["pack"] != "foo" || meta["source"] != "upload" {
		t.Fatalf("Active = %q %v", dir, meta)
	}

	// Deleting the active version while another remains is refused.
	if _, err := s.Delete("foo", 2); Status(err) != 409 {
		t.Fatalf("active delete err = %v status %d, want 409", err, Status(err))
	}
	// Deleting a non-active older version works.
	res, err := s.Delete("foo", 1)
	if err != nil {
		t.Fatal(err)
	}
	if deleted, _ := res["deleted"].([]int); len(deleted) != 1 || deleted[0] != 1 {
		t.Fatalf("delete result = %v", res)
	}
	// The last remaining active version may be deleted (whole pack).
	res, err = s.Delete("foo", 0)
	if err != nil {
		t.Fatal(err)
	}
	if res["active"] != nil {
		t.Fatalf("active should clear: %v", res["active"])
	}
	if dir, _, _ := s.Active(); dir != "" {
		t.Fatalf("Active dir = %q, want empty", dir)
	}
	if len(s.Packs(false)) != 0 {
		t.Fatal("library should be empty")
	}
	// Version numbers are never reused: next import would start at 3.
	st := s.loadState()
	entry := stateEntry(st, "foo")
	if nextNumber(entry) != 3 {
		t.Fatalf("next number = %d, want 3", nextNumber(entry))
	}
}

func TestDeleteUnknownAndBadVersion(t *testing.T) {
	s, err := New(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Delete("nope", 0); Status(err) != 404 {
		t.Fatalf("unknown delete status = %d", Status(err))
	}
	if _, err := s.Pack("nope", 1); Status(err) != 404 {
		t.Fatalf("unknown pack status = %d", Status(err))
	}
	if _, err := s.SetActive("nope", -1, ""); Status(err) != 400 {
		t.Fatalf("negative version status = %d", Status(err))
	}
}

func TestUsageEmpty(t *testing.T) {
	s, err := New(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	u := s.Usage()
	if u["packs"] != 0 || u["versions"] != 0 || u["near_full"] != false {
		t.Fatalf("usage = %v", u)
	}
	if u["limit"] != int64(GiB) {
		t.Fatalf("limit = %v", u["limit"])
	}
}

func TestLocalPathErrorBranches(t *testing.T) {
	s, err := New(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	if r := s.checkLocal("relative/path"); r["ok"] == true {
		t.Fatal("relative local path should fail")
	} else if errs := r["errors"].([]Problem); errs[0].Code != "local_relative" {
		t.Fatalf("code = %s", errs[0].Code)
	}
	if r := s.checkLocal(filepath.Join(t.TempDir(), "missing")); r["ok"] == true {
		t.Fatal("missing should fail")
	} else if errs := r["errors"].([]Problem); errs[0].Code != "local_missing" {
		t.Fatalf("code = %s", errs[0].Code)
	}
	partsDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(partsDir, "rects.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := s.checkLocal(partsDir); r["ok"] == true {
		t.Fatal("rects-only dir should fail")
	} else if errs := r["errors"].([]Problem); errs[0].Code != "local_parts" {
		t.Fatalf("code = %s", errs[0].Code)
	}
	emptyDir := t.TempDir()
	if r := s.checkLocal(emptyDir); r["ok"] == true {
		t.Fatal("empty dir should fail")
	} else if errs := r["errors"].([]Problem); errs[0].Code != "local_not_pack" {
		t.Fatalf("code = %s", errs[0].Code)
	}
}
