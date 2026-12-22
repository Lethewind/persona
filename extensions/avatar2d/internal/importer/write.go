package importer

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/rig"
)

// impSumsFile is the SHA256SUMS file name (pack.SUMS_FILE).
const impSumsFile = "SHA256SUMS"

var impTempCounter uint64

// impSHA256Hex returns the lowercase hex SHA-256 of data.
func impSHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// impSHA256Listing renders the "<hex>  <path>\n" listing sorted by path.
func impSHA256Listing(hashes map[string]string) string {
	rels := make([]string, 0, len(hashes))
	for rel := range hashes {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	var b strings.Builder
	for _, rel := range rels {
		b.WriteString(hashes[rel])
		b.WriteString("  ")
		b.WriteString(rel)
		b.WriteByte('\n')
	}
	return b.String()
}

// impRealPath is Python's os.path.realpath: absolute, with symlinks of
// existing components resolved; missing tails are normalized lexically.
func impRealPath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	// Walk up to the nearest existing ancestor and resolve it.
	cur := abs
	tail := []string{}
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(append([]string{resolved}, reverseStrings(tail)...)...), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func reverseStrings(xs []string) []string {
	out := make([]string, len(xs))
	for i, x := range xs {
		out[len(xs)-1-i] = x
	}
	return out
}

// impInside reports whether path is equal to dir or inside it.
func impInside(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

// checkPreviewPath fails early unless path can take the preview: a .png
// file name that is not a directory, under a directory that exists or can
// be created (the nearest existing ancestor is a writable directory).
func checkPreviewPath(path string) error {
	full, err := filepath.Abs(path)
	if err != nil {
		return impFail("%s: %s", path, err.Error())
	}
	if !strings.HasSuffix(strings.ToLower(full), ".png") {
		return impFail("%s: --preview needs a .png file name", path)
	}
	if st, err := os.Stat(full); err == nil && st.IsDir() {
		return impFail("%s: --preview names a directory, not a .png file", path)
	}
	ancestor := filepath.Dir(full)
	for {
		if _, err := os.Stat(ancestor); err == nil {
			break
		}
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			break
		}
		ancestor = parent
	}
	st, err := os.Stat(ancestor)
	if err != nil || !st.IsDir() {
		return impFail("%s: cannot write the preview (%s is not a directory)", path, ancestor)
	}
	// Probe writability by creating and removing a temporary file in the
	// nearest existing ancestor (portable equivalent of os.access W_OK).
	probe, err := os.CreateTemp(ancestor, ".imp-write-*")
	if err != nil {
		return impFail("%s: cannot write the preview (%s is not writable)", path, ancestor)
	}
	name := probe.Name()
	probe.Close()
	os.Remove(name)
	return nil
}

// writePack writes into a temporary sibling directory, validates it with
// rig.Load, writes the preview, then swaps the pack into place. Any failure
// before the swap leaves out exactly as it was.
func writePack(b *impBuilder, pack Doc, out string, force bool, preview string) (*rig.Pack, error) {
	outAbs, err := filepath.Abs(out)
	if err != nil {
		return nil, impFail("%s: cannot resolve output path (%s)", out, err.Error())
	}
	parent := filepath.Dir(outAbs)
	base := filepath.Base(outAbs)
	n := atomic.AddUint64(&impTempCounter, 1)
	randSuffix := impRandSuffix()
	tmp := filepath.Join(parent, fmt.Sprintf(".%s.tmp-%d-%d-%s", base, os.Getpid(), n, randSuffix))
	old := filepath.Join(parent, fmt.Sprintf(".%s.old-%d-%d-%s", base, os.Getpid(), n, randSuffix))
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			os.RemoveAll(tmp)
		}
	}()

	if err := impPrepareOut(outAbs, force); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return nil, impFail("%s: cannot write the pack (%s)", outAbs, impOSErrText(err))
	}
	os.RemoveAll(tmp)

	hashes := map[string]string{}
	rels := make([]string, 0, len(b.files))
	for rel := range b.files {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	for _, rel := range rels {
		im := b.files[rel]
		var data []byte
		if im.rgba != nil {
			data, err = impEncodePNG(im.rgba)
		} else {
			data, err = impEncodePNG(im.gray)
		}
		if err != nil {
			return nil, err
		}
		target := filepath.Join(tmp, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return nil, impFail("%s: cannot write the pack (%s)", target, impOSErrText(err))
		}
		if err := os.WriteFile(target, data, 0o644); err != nil {
			return nil, impFail("%s: cannot write the pack (%s)", target, impOSErrText(err))
		}
		hashes[rel] = impSHA256Hex(data)
	}
	packText := []byte(impDumpJSON(pack))
	packPath := filepath.Join(tmp, "pack.json")
	if err := os.WriteFile(packPath, packText, 0o644); err != nil {
		return nil, impFail("%s: cannot write the pack (%s)", packPath, impOSErrText(err))
	}
	hashes["pack.json"] = impSHA256Hex(packText)
	sumsText := impSHA256Listing(hashes)
	if err := os.WriteFile(filepath.Join(tmp, impSumsFile), []byte(sumsText), 0o644); err != nil {
		return nil, impFail("%s: cannot write the pack (%s)", filepath.Join(tmp, impSumsFile), impOSErrText(err))
	}

	built, err := rig.Load(tmp)
	if err != nil {
		return nil, impFail("the built pack is invalid: %s", impOneLine(err.Error()))
	}
	if preview != "" {
		if err := Preview(built, preview); err != nil {
			return nil, err
		}
	}

	if err := impSwap(tmp, outAbs, old); err != nil {
		return nil, err
	}
	cleanupTmp = false
	loaded, err := rig.Load(outAbs)
	if err != nil {
		return nil, impFail("the installed pack is invalid: %s", impOneLine(err.Error()))
	}
	return loaded, nil
}

// impPrepareOut applies the pre-write rules for an existing out directory.
func impPrepareOut(out string, force bool) error {
	st, err := os.Stat(out)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return impFail("%s: cannot stat output (%s)", out, impOSErrText(err))
	}
	if !st.IsDir() {
		return impFail("%s: exists and is not a directory", out)
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		return impFail("%s: cannot list output (%s)", out, impOSErrText(err))
	}
	if len(entries) > 0 {
		if !force {
			return impFail("%s: exists and is not empty (use --force to replace it)", out)
		}
		if _, err := os.Stat(filepath.Join(out, "pack.json")); err != nil {
			return impFail("%s: --force only replaces a pack directory (no pack.json there)", out)
		}
	}
	return nil
}

// impSwap moves tmp into out, moving an existing pack aside first and
// restoring it if the rename fails.
func impSwap(tmp, out, old string) error {
	if st, err := os.Stat(out); err == nil && st.IsDir() {
		entries, _ := os.ReadDir(out)
		if len(entries) == 0 {
			if err := os.Remove(out); err != nil {
				return impFail("%s: cannot write the pack (%s)", out, impOSErrText(err))
			}
		}
	}
	if _, err := os.Stat(out); err == nil {
		if err := os.Rename(out, old); err != nil {
			return impFail("%s: cannot write the pack (%s)", out, impOSErrText(err))
		}
		if err := os.Rename(tmp, out); err != nil {
			_ = os.Rename(old, out) // put the previous pack back
			return impFail("%s: cannot write the pack (%s)", out, impOSErrText(err))
		}
		_ = os.RemoveAll(old)
		return nil
	}
	if err := os.Rename(tmp, out); err != nil {
		return impFail("%s: cannot write the pack (%s)", out, impOSErrText(err))
	}
	return nil
}

func impRandSuffix() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "00000000"
	}
	return hex.EncodeToString(b[:])
}
