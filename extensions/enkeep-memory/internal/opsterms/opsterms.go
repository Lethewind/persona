// Package opsterms holds the deployment-local list of operational terms (host names, private services, internal
// tools) that mark a memory entry as an environment/tool runbook rather than a reusable rule.
//
// The extension ships no such list: which names are "ops" depends entirely on the deployment, so the default is
// empty and matches nothing. A deployment supplies its own list, merged from (in order):
//
//   - the ENKEEP_AUDIT_OPS_TERMS environment variable (comma or newline separated);
//   - the file named by ENKEEP_AUDIT_OPS_TERMS_FILE;
//   - audit-ops-terms.local.txt in the extension's data directory;
//   - terms passed on a command line (review-bundle -audit-ops-terms).
//
// A file holds one or more terms per line, separated by commas; a '#' starts a comment. A missing file is skipped
// silently. Terms match literally (regular-expression metacharacters are escaped), case-insensitively, and an ASCII
// edge of a term only matches at a word boundary, so "node-b" does not match "node-b2".
package opsterms

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
)

const (
	// EnvTerms is an inline comma-separated term list.
	EnvTerms = "ENKEEP_AUDIT_OPS_TERMS"
	// EnvTermsFile names a term-list file.
	EnvTermsFile = "ENKEEP_AUDIT_OPS_TERMS_FILE"
	// LocalFileName is the term-list file looked up in the data directory.
	LocalFileName = "audit-ops-terms.local.txt"
)

// Parse splits a term list: commas and newlines separate terms, '#' starts a comment, blanks are dropped.
func Parse(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		for _, raw := range strings.Split(line, ",") {
			if t := strings.TrimSpace(raw); t != "" {
				out = append(out, t)
			}
		}
	}
	return out
}

// Load merges the terms from the environment, the env-named file, dataDir's local file (when dataDir is not empty)
// and extra (each a comma-separated list), dropping case-insensitive duplicates. A file that does not exist is
// skipped; any other read error is returned together with the terms read so far.
func Load(dataDir string, extra ...string) ([]string, error) {
	var lists []string
	var errs []error
	lists = append(lists, os.Getenv(EnvTerms))
	readFile := func(path string) {
		raw, err := os.ReadFile(path)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err)
			}
			return
		}
		lists = append(lists, string(raw))
	}
	if p := strings.TrimSpace(os.Getenv(EnvTermsFile)); p != "" {
		readFile(p)
	}
	if strings.TrimSpace(dataDir) != "" {
		readFile(filepath.Join(dataDir, LocalFileName))
	}
	lists = append(lists, extra...)
	return Dedup(lists...), errors.Join(errs...)
}

// Dedup parses each list and keeps the first spelling of every case-insensitively distinct term.
func Dedup(lists ...string) []string {
	var out []string
	seen := map[string]bool{}
	for _, l := range lists {
		for _, t := range Parse(l) {
			k := strings.ToLower(t)
			if seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, t)
		}
	}
	return out
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

// Compile builds a case-insensitive literal matcher for terms, or nil when there are none.
func Compile(terms []string) *regexp.Regexp {
	var pats []string
	for _, t := range terms {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		p := regexp.QuoteMeta(t)
		if isASCIIWordByte(t[0]) {
			p = `\b` + p
		}
		if isASCIIWordByte(t[len(t)-1]) {
			p += `\b`
		}
		pats = append(pats, p)
	}
	if len(pats) == 0 {
		return nil
	}
	return regexp.MustCompile(`(?i)(?:` + strings.Join(pats, `|`) + `)`)
}

var active atomic.Pointer[regexp.Regexp]

// Install makes terms the process-wide list Match consults (nil or empty clears it).
func Install(terms []string) { active.Store(Compile(terms)) }

// Active returns the installed matcher, or nil when no terms are installed.
func Active() *regexp.Regexp { return active.Load() }

// Swap replaces the process-wide active matcher with re and returns the
// previous matcher so callers and tests can restore prior state unconditionally.
func Swap(re *regexp.Regexp) *regexp.Regexp { return active.Swap(re) }

// Match reports whether s contains an installed term; with none installed it is always false.
func Match(s string) bool {
	re := active.Load()
	return re != nil && re.MatchString(s)
}
