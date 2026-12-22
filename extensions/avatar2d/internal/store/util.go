package store

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

func timeNow() time.Time { return time.Now() }

func sha256Hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func sha256Bytes(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// nfcString returns Unicode NFC normalisation.
func nfcString(s string) string { return norm.NFC.String(s) }

// nameKey is the duplicate-comparison key: NFC then full case folding.
func nameKey(path string) string {
	return cases.Fold().String(norm.NFC.String(path))
}

// nowISO formats like Python time.strftime("%Y-%m-%dT%H:%M:%SZ", gmtime).
func nowISO(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05Z")
}

// sortedKeys returns map keys sorted lexicographically.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func intsContains(xs []int, n int) bool {
	for _, x := range xs {
		if x == n {
			return true
		}
	}
	return false
}

// joinPath joins slash-separated upload segments safely.
func joinSegs(segs []string) string {
	return filepath.Join(segs...)
}

// relSlash converts a filesystem relative path to slash form.
func relSlash(p string) string { return strings.ReplaceAll(p, string(filepath.Separator), "/") }

// ensureDir creates all parent directories with 0700.
func ensureDir(dir string) error {
	return os.MkdirAll(dir, 0o700)
}

func mustReadFile(path string) []byte {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return b
}
