package lazyre

import (
	"os"
	"regexp"
	"strings"
	"sync"
)

// Regexp is a regexp.Regexp compiled from its source on first use; safe for concurrent use.
type Regexp struct {
	src   string
	gated bool // NewGated: some methods look for gate's literals first
	once  sync.Once
	rx    *regexp.Regexp
	gate  *gate // gate.go: what every match starts with; nil: none
}

// inTest: a `go test` binary (pkg.test), where patterns compile at once.
var inTest = len(os.Args) > 0 && strings.HasSuffix(strings.TrimSuffix(os.Args[0], ".exe"), ".test")

// New is regexp.MustCompile(src), compiled when it is first used (at once in a test binary); a bad src panics then.
func New(src string) *Regexp {
	r := &Regexp{src: src}
	if inTest {
		r.Regexp()
	}
	return r
}

// Regexp is the compiled expression.
func (r *Regexp) Regexp() *regexp.Regexp {
	r.once.Do(func() {
		r.rx = regexp.MustCompile(r.src)
		if r.gated {
			r.gate = newGate(r.src)
		}
	})
	return r.rx
}

// String is the source text, as regexp.Regexp's String.
func (r *Regexp) String() string { return r.src }

func (r *Regexp) MatchString(s string) bool {
	rx := r.Regexp()
	if r.gate != nil && !r.gate.open(s) {
		return false
	}
	return rx.MatchString(s)
}

func (r *Regexp) Match(b []byte) bool { return r.Regexp().Match(b) }

func (r *Regexp) FindString(s string) string { return r.Regexp().FindString(s) }

func (r *Regexp) FindStringIndex(s string) []int { return r.Regexp().FindStringIndex(s) }

func (r *Regexp) FindStringSubmatch(s string) []string { return r.Regexp().FindStringSubmatch(s) }

func (r *Regexp) FindStringSubmatchIndex(s string) []int {
	return r.Regexp().FindStringSubmatchIndex(s)
}

func (r *Regexp) FindAllStringIndex(s string, n int) [][]int {
	return r.Regexp().FindAllStringIndex(s, n)
}

func (r *Regexp) Find(b []byte) []byte { return r.Regexp().Find(b) }

func (r *Regexp) ReplaceAllString(src, repl string) string {
	rx := r.Regexp()
	if r.gate != nil && !r.gate.open(src) {
		return src // what regexp gives back (as a copy) when nothing matches
	}
	return rx.ReplaceAllString(src, repl)
}

func (r *Regexp) ReplaceAllStringFunc(src string, repl func(string) string) string {
	rx := r.Regexp()
	if r.gate != nil && !r.gate.open(src) {
		return src // what regexp gives back when nothing matches
	}
	return rx.ReplaceAllStringFunc(src, repl)
}

func (r *Regexp) ReplaceAll(src, repl []byte) []byte { return r.Regexp().ReplaceAll(src, repl) }

func (r *Regexp) Split(s string, n int) []string { return r.Regexp().Split(s, n) }
