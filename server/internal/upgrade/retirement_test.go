package upgrade

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const retirementFile = "server/internal/upgrade/testdata/retirements.json"

type retirementLedger struct {
	Schema int          `json:"schema"`
	Keep   []provider   `json:"keep"`
	Items  []retirement `json:"items"`
}

type retirement struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Requires struct {
		MinClient      int      `json:"min_client_protocol"`
		VerifiedBridge bool     `json:"verified_bridge"`
		After          []string `json:"after"`
		Evidence       []string `json:"evidence"`
	} `json:"requires"`
	Providers []provider `json:"providers"`
	Consumers []selector `json:"consumers"`
	// FallbackConsumers are client call points that intentionally still speak a
	// legacy route to an older Hub. They are not residual consumers of the
	// server Provider being removed while their declared Hub-protocol window is
	// still legal for this build; they stay visible in the report.
	FallbackConsumers []fallbackConsumer `json:"fallback_consumers"`
	Evidence          []struct {
		Check string `json:"check"`
		URL   string `json:"url"`
	} `json:"evidence"`
	State     string `json:"state"`
	RemovedIn string `json:"removed_in"`
}

// fallbackConsumer pairs a consumer selector with the lowest Hub protocol
// generation for which that legacy-Hub fallback is still retained, and the
// explicit reviewed files where the fallback call point lives. A zero window or
// an empty file scope is rejected: neither the generation nor the call-site
// scope may default to a blanket exemption.
type fallbackConsumer struct {
	selector
	MinSupportedHubProtocol int      `json:"min_supported_hub_protocol"`
	Files                   []string `json:"files"`
}

type selector struct {
	Match string `json:"match"`
	Value string `json:"value"`
}

type provider struct {
	selector
	File   string `json:"file"`
	Type   string `json:"type"`
	Symbol string `json:"symbol"`
	Count  int    `json:"count"` // Defaults to exactly one.
}

func (s selector) valid() bool {
	if strings.TrimSpace(s.Value) == "" || strings.ContainsAny(s.Value, "\r\n") {
		return false
	}
	switch s.Match {
	case "symbol":
		return token.IsIdentifier(s.Value)
	case "route":
		method, route, _ := strings.Cut(s.Value, " ")
		return slices.Contains([]string{"GET", "PUT", "PATCH", "POST", "DELETE", "HEAD", "OPTIONS"}, method) &&
			strings.HasPrefix(route, "/") && path.Clean(route) == route && !strings.ContainsAny(route, " ?#")
	case "config-key":
		return !slices.Contains(strings.Split(s.Value, "."), "")
	case "json-key", "literal":
		return true
	}
	return false
}

func decodeRetirements(data []byte) (retirementLedger, error) {
	return decodeRetirementsWithScope(data, true)
}

// decodeRetirementsBase reads the merge-base ledger for the monotonicity check.
// It keeps unknown-field and structural validation but does not apply a scope
// requirement introduced after that base was recorded: the previous release may
// carry the earlier unscoped fallback shape, and the base is compared, not
// audited, so its historical exemption cannot weaken the current gate.
func decodeRetirementsBase(data []byte) (retirementLedger, error) {
	return decodeRetirementsWithScope(data, false)
}

func decodeRetirementsWithScope(data []byte, requireFallbackFiles bool) (retirementLedger, error) {
	var l retirementLedger
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&l); err != nil {
		return l, err
	}
	if dec.Decode(new(any)) != io.EOF || l.Schema != 1 || len(l.Items) == 0 {
		return l, fmt.Errorf("expected one schema 1 retirement ledger with items")
	}
	ids := map[string]bool{}
	targets := slices.Clone(l.Keep)
	for _, r := range l.Items {
		if r.ID == "" || ids[r.ID] || r.Kind == "" || len(r.Providers) == 0 || len(r.Consumers) == 0 || r.Requires.MinClient < 0 ||
			!retains(r.Requires.Evidence, []string{"historical-versions", "external-consumers"}) || r.Evidence == nil {
			return l, fmt.Errorf("duplicate or incomplete retirement %q", r.ID)
		}
		ids[r.ID] = true
		if !(r.State == "deprecated" && r.RemovedIn == "" || r.State == "removed" && stableNumber.MatchString(strings.TrimPrefix(r.RemovedIn, "v"))) {
			return l, fmt.Errorf("%s: invalid state or removed_in", r.ID)
		}
		for _, e := range r.Evidence {
			u, err := url.Parse(e.URL)
			if err != nil || u.Scheme != "https" || u.Host == "" || !slices.Contains(r.Requires.Evidence, e.Check) {
				return l, fmt.Errorf("%s: expected an HTTPS evidence link for a required check", r.ID)
			}
		}
		for _, s := range r.Consumers {
			if !s.valid() {
				return l, fmt.Errorf("%s: invalid consumer %+v", r.ID, s)
			}
		}
		for _, f := range r.FallbackConsumers {
			if !f.valid() || f.MinSupportedHubProtocol < 1 || (requireFallbackFiles && len(f.Files) == 0) {
				return l, fmt.Errorf("%s: invalid fallback consumer %+v", r.ID, f)
			}
			for _, file := range f.Files {
				if !fs.ValidPath(file) {
					return l, fmt.Errorf("%s: invalid fallback scope file %q", r.ID, file)
				}
			}
		}
		targets = append(targets, r.Providers...)
	}
	for _, r := range l.Items {
		for _, id := range r.Requires.After {
			if id == r.ID || !ids[id] {
				return l, fmt.Errorf("%s: invalid prerequisite %q", r.ID, id)
			}
		}
	}
	for _, p := range targets {
		scoped := p.Type != "" || p.Symbol != ""
		if !p.valid() || !fs.ValidPath(p.File) || p.Count < 0 || (scoped && (p.Match != "json-key" || !strings.HasSuffix(p.File, ".go"))) {
			return l, fmt.Errorf("invalid provider %+v", p)
		}
	}
	return l, nil
}

// Parse just Go provider files. A saved Settings field and an assistantView
// field can share both their Go name and JSON tag. Anonymous write inputs
// can be constrained by field name alone.
type sourceSpan struct{ start, end int }
type goField struct {
	owner, name, key string
	sourceSpan
}
type retirementSource struct {
	text   string
	fields []goField
}

func goProvider(file, source string) (retirementSource, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, source, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return retirementSource{}, err
	}
	span := func(n ast.Node) sourceSpan {
		return sourceSpan{fset.PositionFor(n.Pos(), false).Offset, fset.PositionFor(n.End(), false).Offset}
	}
	// A comment about a removed provider cannot stand in for the provider.
	buf := []byte(source)
	for _, c := range f.Comments {
		mask(buf, span(c))
	}
	src := retirementSource{text: string(buf)}
	owners := map[ast.Expr]string{}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.TypeSpec:
			owners[x.Type] = x.Name.Name
		case *ast.StructType:
			for _, field := range x.Fields.List {
				if field.Tag == nil {
					continue
				}
				tag, _ := strconv.Unquote(field.Tag.Value)
				key, _, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ",")
				for _, id := range field.Names {
					src.fields = append(src.fields, goField{owners[x], id.Name, key, span(field)})
				}
			}
		}
		return true
	})
	return src, nil
}

func mask(data []byte, span sourceSpan) {
	for i := span.start; i < span.end; i++ {
		if data[i] != '\n' {
			data[i] = ' '
		}
	}
}

// A config key walks the actual JSON object. A sibling with the same leaf
// and a flat key containing dots are separate keys.
func configKey(text, key string) []sourceSpan {
	if !json.Valid([]byte(text)) {
		return nil
	}
	start := 0
	for {
		part, rest, nested := strings.Cut(key, ".")
		dec := json.NewDecoder(strings.NewReader(text[start:]))
		if tok, _ := dec.Token(); tok != json.Delim('{') {
			return nil
		}
		var value json.RawMessage
		for {
			if !dec.More() {
				return nil
			}
			pos := start + int(dec.InputOffset())
			name, _ := dec.Token()
			if err := dec.Decode(&value); err != nil {
				return nil
			}
			if name != part {
				continue
			}
			end := start + int(dec.InputOffset())
			if !nested {
				return []sourceSpan{{pos, end}}
			}
			start = end - len(value)
			key = rest
			break
		}
	}
}

func (p provider) find(src retirementSource) []sourceSpan {
	var hits []sourceSpan
	if p.Type != "" || p.Symbol != "" {
		for _, f := range src.fields {
			if f.key == p.Value && (p.Type == "" || f.owner == p.Type) && (p.Symbol == "" || f.name == p.Symbol) {
				hits = append(hits, f.sourceSpan)
			}
		}
		return hits
	}
	if p.Match == "config-key" {
		return configKey(src.text, p.Value)
	}
	for _, loc := range p.pattern(false).FindAllStringIndex(src.text, -1) {
		hits = append(hits, sourceSpan{loc[0], loc[1]})
	}
	return hits
}

func (s selector) pattern(consumer bool) *regexp.Regexp {
	value := regexp.QuoteMeta(s.Value)
	switch s.Match {
	case "route":
		if consumer {
			_, route, _ := strings.Cut(s.Value, " ")
			short := strings.TrimPrefix(route, "/api/v1")
			return regexp.MustCompile(`(?:^|["'\x60[:space:]])(?:\$\w+|\$\{[^}]+\}|https?://[^/\s]+)?(?:/api/v1)?` + regexp.QuoteMeta(short) + `(?:[?"'\x60#[:space:]]|$)`)
		}
		return regexp.MustCompile(`["'\x60]` + value + `["'\x60]`)
	case "json-key":
		// Tags, quoted and unquoted object keys, member/index access and
		// common serialization forms such as SerialName and CodingKeys.
		return regexp.MustCompile(`\bjson:"` + value + `(?:,|")|["']` + value + `["']\s*:|\b` + value + `\??\s*:|\.` + value + `\b|(?:\[|[^=]=|\(|,)\s*["']` + value + `["']`)
	case "literal":
		// Allow gofmt alignment between a field and its value.
		value = strings.ReplaceAll(value, " ", `[ \t]+`)
		return regexp.MustCompile(`(?:^|[^\w.-])` + value + `(?:$|[^\w-])`)
	default: // symbol
		return regexp.MustCompile(`\b` + value + `\b`)
	}
}

var productionRoots = []string{"apple", "android", "harmony", "web", "desktop", "browser-extension", "server/internal", "server/cmd", "server/extensions", "sdk", "scripts"}

func productionFile(file string) bool {
	// Generated codecs and templates ship. Exclude only known non-production paths.
	for _, dir := range strings.Split(path.Dir(file), "/") {
		switch dir {
		case "test", "tests", "__tests__", "testdata", "fixtures", "androidTest", "ohosTest", "docs", "e2e":
			return false
		}
		if strings.HasSuffix(dir, "Tests") {
			return false
		}
	}
	name := path.Base(file)
	return !strings.HasPrefix(file, "scripts/mock/") && !strings.HasPrefix(name, "e2e-") && name != "README.md" && !strings.HasSuffix(name, "_test.go") &&
		!strings.HasPrefix(name, "test_") && !strings.Contains(name, ".test.") && !strings.Contains(name, ".spec.") &&
		!strings.HasSuffix(name, "Test.kt") && !strings.HasSuffix(name, "Tests.swift")
}

func retirementGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", root}, args...)...).Output()
	if err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			if args[0] == "grep" && e.ExitCode() == 1 && len(e.Stderr) == 0 {
				return ""
			}
			t.Fatalf("git %s: %v: %s", args[0], err, e.Stderr)
		}
		t.Fatal(err)
	}
	return string(out)
}

func retirementBase(t *testing.T, root string) retirementLedger {
	t.Helper()
	ref := os.Getenv("CI_BASE_SHA")
	if ref == "" {
		ref = "origin/main"
	}
	base := strings.TrimSpace(retirementGit(t, root, "merge-base", "HEAD", ref))
	// Only the introducing change has no ledger in the merge base.
	if retirementGit(t, root, "ls-tree", base, "--", retirementFile) == "" {
		return retirementLedger{}
	}
	// Carry exact selectors only across actual Git renames. A new file
	// with a similar key cannot replace a deleted target by editing the ledger.
	l, err := decodeRetirementsBase([]byte(retirementGit(t, root, "show", base+":"+retirementFile)))
	if err != nil {
		t.Fatalf("merge base %s: %v", base, err)
	}
	// Carry exact selectors only across actual Git renames. A new file
	// with a similar key cannot replace a deleted target by editing the ledger.
	pairs := strings.Split(retirementGit(t, root, "diff", "--name-status", "--diff-filter=R", "--find-renames", "-z", base, "--"), "\x00")
	for len(pairs) >= 3 {
		move := func(targets []provider) {
			for i, p := range targets {
				if p.File == pairs[1] {
					targets[i].File = pairs[2]
				}
			}
		}
		move(l.Keep)
		for _, item := range l.Items {
			move(item.Providers)
		}
		pairs = pairs[3:]
	}
	return l
}

func (s selector) needle() string {
	switch s.Match {
	case "route":
		_, p, _ := strings.Cut(s.Value, " ")
		return strings.TrimPrefix(p, "/api/v1")
	case "config-key":
		return s.Value[strings.LastIndex(s.Value, ".")+1:]
	case "literal":
		return strings.Fields(s.Value)[0]
	}
	return s.Value
}

type retirementTree map[string]retirementSource

func retirementSources(t *testing.T, root string, l retirementLedger) retirementTree {
	t.Helper()
	files := map[string]bool{}
	args := []string{"grep", "-I", "-l", "-z", "-F", "--untracked", "--exclude-standard"}
	for _, p := range l.Keep {
		files[p.File] = true
	}
	for _, r := range l.Items {
		for _, p := range r.Providers {
			files[p.File] = true
		}
		for _, s := range r.Consumers {
			args = append(args, "-e", s.needle())
		}
		for _, f := range r.FallbackConsumers {
			args = append(args, "-e", f.needle())
		}
	}
	// Git narrows the search to text candidates, including new unstaged files.
	names := retirementGit(t, root, append(append(args, "--"), productionRoots...)...)
	for file := range strings.SplitSeq(names, "\x00") {
		if file != "" && productionFile(file) {
			if _, ok := files[file]; !ok {
				files[file] = false
			}
		}
	}
	tree := retirementTree{}
	for file, isProvider := range files {
		data, err := os.ReadFile(filepath.Join(root, file))
		if os.IsNotExist(err) && isProvider {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		src := retirementSource{text: string(data)}
		if isProvider && strings.HasSuffix(file, ".go") {
			src, err = goProvider(file, src.text)
			if err != nil {
				t.Fatal(err)
			}
		}
		tree[file] = src
	}
	return tree
}

var (
	quotedText = regexp.MustCompile(`"[^"\n]*"|'[^'\n]*'|\x60[^\x60\n]*\x60`)
	verbBefore = regexp.MustCompile(`(?i)\b(?:http\.method)?(get|post|put|patch|delete|head|options)(?:["']?\s*,\s*|\s*\(\s*)?$`)
	verbAfter  = regexp.MustCompile(`(?i)^\s*,\s*(?:\{\s*(?:\.\.\.\w+,\s*)?method\s*:\s*)?["'](get|post|put|patch|delete|head|options)["']`)
	apiCall    = regexp.MustCompile(`\bapi(?:<.*>)?\(\s*$`)
	getCall    = regexp.MustCompile(`\b(getDecodedOffMain|conditionalGet|list)\(\s*$`)
)

// Recognize explicit HTTP verbs in registrations and call arguments, plus
// the Web API helper's default GET. Unqualified full paths (e.g. shared
// constants) need review for either verb. A Web navigation URL is not an API.
func routeUse(method, line, rest string, loc []int) bool {
	before := line[:loc[0]]
	if m := verbBefore.FindStringSubmatch(before); m != nil {
		return strings.ToUpper(m[1]) == method
	}
	if m := verbAfter.FindStringSubmatch(rest[loc[1]:]); m != nil {
		return strings.ToUpper(m[1]) == method
	}
	if apiCall.MatchString(before) || getCall.MatchString(before) {
		return method == "GET"
	}
	return strings.Contains(line[loc[0]:loc[1]], "/api/v1/") || strings.Contains(before, "request(") || strings.Contains(before, "fetch(")
}

// selectorHit is one selector match with the identity of the selector that
// produced it. Locations alone are not enough to subtract an exemption: two
// selectors can match the same line or, for config keys, the same file.
type selectorHit struct {
	location string // file:line, or the bare file for config-key hits
	selector selector
}

// exemptionKey pairs the reported location with the exact selector identity.
// A fallback declaration protects only the consumer hit it actually matched.
func (h selectorHit) exemptionKey() string {
	return h.location + "\x00" + h.selector.Match + "\x00" + h.selector.Value
}

func hitLocations(hits []selectorHit) []string {
	if len(hits) == 0 {
		return nil
	}
	out := make([]string, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.location)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (r retirement) consumers(tree retirementTree, excluded map[string][]sourceSpan) []string {
	return hitLocations(r.consumerHits(tree, excluded))
}

func (r retirement) consumerHits(tree retirementTree, excluded map[string][]sourceSpan) []selectorHit {
	return r.scanSelectorHits(tree, excluded, r.Consumers)
}

// fallbackHits returns the provenance-tagged locations matched by fallback
// selectors whose declared Hub-protocol window is still legal for this build.
// Each declaration is scanned only inside its explicitly reviewed Files scope,
// so a new occurrence in an undeclared file is never exempted. A declaration
// above the current protocol, or below the baseline, protects nothing.
func (r retirement) fallbackHits(tree retirementTree, excluded map[string][]sourceSpan, policy releasePolicy) []selectorHit {
	var hits []selectorHit
	for _, f := range r.FallbackConsumers {
		if !fallbackWindowActive(f.MinSupportedHubProtocol, policy) {
			continue
		}
		scoped := make(retirementTree, len(f.Files))
		for _, file := range f.Files {
			if src, ok := tree[file]; ok {
				scoped[file] = src
			}
		}
		hits = append(hits, r.scanSelectorHits(scoped, excluded, []selector{f.selector})...)
	}
	return dedupSelectorHits(hits)
}

// validateFallbackScopes fails closed when a declared reviewed file is absent
// from the scanned tree: a typo or a deleted call-site file must not silently
// shrink the exemption to nothing while the declaration still claims coverage.
func (r retirement) validateFallbackScopes(tree retirementTree) error {
	for _, f := range r.FallbackConsumers {
		for _, file := range f.Files {
			if _, ok := tree[file]; !ok {
				return fmt.Errorf("%s: fallback scope file %q contains no scanned %s call site", r.ID, file, f.Match)
			}
		}
	}
	return nil
}

// fallbackWindowActive reports whether minHubProtocol is a Hub generation this
// build still speaks: the baseline is protocol 1 and policy.Protocol is the
// current generation. A window that starts above the current generation is a
// future declaration and must not exempt residual code today.
func fallbackWindowActive(minHubProtocol int, policy releasePolicy) bool {
	return minHubProtocol >= 1 && policy.Protocol >= minHubProtocol
}

// subtractFallback returns the unique blocking locations of consumer hits that
// no active fallback declaration protects at the same location with the same
// selector identity. A different selector on the same line or file, or the same
// route in an out-of-scope file, stays blocking.
func subtractFallback(consumers, protected []selectorHit) []string {
	if len(protected) == 0 {
		return hitLocations(consumers)
	}
	guard := make(map[string]bool, len(protected))
	for _, p := range protected {
		guard[p.exemptionKey()] = true
	}
	seen := make(map[string]bool, len(consumers))
	var out []string
	for _, h := range consumers {
		if guard[h.exemptionKey()] || seen[h.location] {
			continue
		}
		seen[h.location] = true
		out = append(out, h.location)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func dedupSelectorHits(hits []selectorHit) []selectorHit {
	slices.SortFunc(hits, func(a, b selectorHit) int {
		if c := strings.Compare(a.location, b.location); c != 0 {
			return c
		}
		if c := strings.Compare(a.selector.Match, b.selector.Match); c != 0 {
			return c
		}
		return strings.Compare(a.selector.Value, b.selector.Value)
	})
	return slices.CompactFunc(hits, func(a, b selectorHit) bool { return a.exemptionKey() == b.exemptionKey() })
}

func (r retirement) scanSelectors(tree retirementTree, excluded map[string][]sourceSpan, selectors []selector) []string {
	return hitLocations(r.scanSelectorHits(tree, excluded, selectors))
}

func (r retirement) scanSelectorHits(tree retirementTree, excluded map[string][]sourceSpan, selectors []selector) []selectorHit {
	var hits []selectorHit
	patterns := make([]*regexp.Regexp, len(selectors))
	for i, s := range selectors {
		patterns[i] = s.pattern(true)
	}
	for file, src := range tree {
		text := src.text
		if spans := excluded[file]; len(spans) > 0 {
			b := []byte(text)
			for _, span := range spans {
				mask(b, span)
			}
			text = string(b)
		}
		for i, s := range selectors {
			needle := s.needle()
			if !strings.Contains(text, needle) {
				continue
			}
			if s.Match == "config-key" {
				if len(configKey(text, s.Value)) != 0 {
					hits = append(hits, selectorHit{location: file, selector: s})
				}
				continue
			}
			number := 0
			for rest := text; rest != ""; {
				number++
				line, next, _ := strings.Cut(rest, "\n")
				tail := rest
				rest = next
				if !strings.Contains(line, needle) {
					continue
				}
				trim := strings.TrimSpace(line)
				if strings.HasPrefix(trim, "//") || strings.HasPrefix(trim, "/*") || strings.HasPrefix(trim, "* ") || strings.HasPrefix(trim, "# ") {
					continue
				}
				// A module path or a string describing a symbol is not an identifier.
				if s.Match == "symbol" {
					line = quotedText.ReplaceAllString(line, " ")
				}
				for _, loc := range patterns[i].FindAllStringIndex(line, -1) {
					// A dotted configuration string is not a member access.
					if s.Match == "json-key" && line[loc[0]] == '.' && !strings.Contains(quotedText.ReplaceAllString(line, " "), "."+s.Value) {
						continue
					}
					if s.Match == "route" && !routeUse(strings.Fields(s.Value)[0], line, tail, loc) {
						continue
					}
					hits = append(hits, selectorHit{location: fmt.Sprintf("%s:%d", file, number), selector: s})
					break
				}
			}
		}
	}
	return dedupSelectorHits(hits)
}

func retains[T comparable](now, old []T) bool {
	for _, x := range old {
		if !slices.Contains(now, x) {
			return false
		}
	}
	return true
}

func (l retirementLedger) byID(id string) retirement {
	for _, r := range l.Items {
		if r.ID == id {
			return r
		}
	}
	return retirement{}
}

func (l retirementLedger) checkBase(base retirementLedger) error {
	if !retains(l.Keep, base.Keep) {
		return fmt.Errorf("lost permanent compatibility target")
	}
	for _, old := range base.Items {
		r := l.byID(old.ID)
		switch {
		case r.ID == "":
			return fmt.Errorf("%s: missing retirement record", old.ID)
		case r.Kind != old.Kind || r.Requires.MinClient < old.Requires.MinClient ||
			old.Requires.VerifiedBridge && !r.Requires.VerifiedBridge ||
			!retains(r.Requires.After, old.Requires.After) || !retains(r.Requires.Evidence, old.Requires.Evidence):
			return fmt.Errorf("%s: weakened retirement requirements", old.ID)
		case !retains(r.Providers, old.Providers) || !retains(r.Consumers, old.Consumers):
			return fmt.Errorf("%s: lost retirement target", old.ID)
		case old.State == "removed" && (r.State != "removed" || r.RemovedIn != old.RemovedIn || !retains(r.Evidence, old.Evidence)):
			return fmt.Errorf("%s: changed removal record", old.ID)
		}
	}
	return nil
}

type retirementReport struct {
	protected, manual, consumers, fallback []string
}

func (r retirement) report(l retirementLedger, p releasePolicy, consumers []string) retirementReport {
	var out retirementReport
	out.consumers = consumers
	req := r.Requires
	if p.MinClientProtocol < req.MinClient {
		out.protected = append(out.protected, fmt.Sprintf("minimum client protocol %d < %d", p.MinClientProtocol, req.MinClient))
	}
	if req.VerifiedBridge && (!validBridgeVersion(p.RecommendedBridge) || !stableNumber.MatchString(strings.TrimPrefix(p.RecommendedBridge, "v"))) {
		out.protected = append(out.protected, "verified bridge missing")
	}
	for _, id := range req.After {
		if l.byID(id).State != "removed" {
			out.protected = append(out.protected, "waiting for "+id)
		}
	}
	evidence := map[string]bool{}
	for _, e := range r.Evidence {
		evidence[e.Check] = true
	}
	for _, check := range req.Evidence {
		if !evidence[check] {
			out.manual = append(out.manual, check)
		}
	}
	return out
}

func (a retirementReport) ready() bool {
	return len(a.protected) == 0 && len(a.manual) == 0 && len(a.consumers) == 0
}

// Exclude only the exact provider spans. The same source file may also
// contain a caller, or a value explicitly retained for rollback.
func checkProviders(tree retirementTree, targets []provider, removed bool, exclude map[string][]sourceSpan) error {
	for _, p := range targets {
		hits := p.find(tree[p.File])
		want := max(p.Count, 1)
		if removed {
			want = 0
		}
		if len(hits) != want {
			return fmt.Errorf("%s found %d, want %d", p, len(hits), want)
		}
		exclude[p.File] = append(exclude[p.File], hits...)
	}
	return nil
}

func (p provider) String() string {
	name := strings.Trim(p.Type+"."+p.Symbol, ".")
	return strings.TrimSpace(fmt.Sprintf("%s %s %q %s", p.File, p.Match, p.Value, name))
}

func (l retirementLedger) audit(tree retirementTree, policy releasePolicy, show func(retirement, []string)) error {
	keep := map[string][]sourceSpan{}
	if err := checkProviders(tree, l.Keep, false, keep); err != nil {
		return fmt.Errorf("keep: %w", err)
	}
	for _, r := range l.Items {
		excluded := map[string][]sourceSpan{}
		for file, spans := range keep {
			excluded[file] = slices.Clone(spans)
		}
		removed := r.State == "removed"
		if err := checkProviders(tree, r.Providers, removed, excluded); err != nil {
			return fmt.Errorf("%s: %w", r.ID, err)
		}
		if err := r.validateFallbackScopes(tree); err != nil {
			return err
		}
		consumerHits := r.consumerHits(tree, excluded)
		fallback := r.fallbackHits(tree, excluded, policy)
		blocking := subtractFallback(consumerHits, fallback)
		hits := hitLocations(consumerHits)
		if show != nil {
			show(r, hits)
		}
		a := r.report(l, policy, blocking)
		a.fallback = hitLocations(fallback)
		if removed && !a.ready() {
			return fmt.Errorf("%s: removal blocked: %+v", r.ID, a)
		}
		if len(a.protected) == 0 && len(a.manual) == 0 && len(a.consumers) > 0 {
			return fmt.Errorf("%s: residual consumers: %v", r.ID, a.consumers)
		}
	}
	return nil
}

func loadRetirements(t *testing.T) (retirementLedger, retirementTree) {
	t.Helper()
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, retirementFile))
	if err != nil {
		t.Fatal(err)
	}
	l, err := decodeRetirements(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.checkBase(retirementBase(t, root)); err != nil {
		t.Fatal(err)
	}
	return l, retirementSources(t, root, l)
}

func TestRetirementGuards(t *testing.T) {
	l, tree := loadRetirements(t)
	if err := l.audit(tree, compiledReleasePolicy(t), nil); err != nil {
		t.Fatal(err)
	}
}

func inventoryPolicy(t *testing.T, p releasePolicy) releasePolicy {
	t.Helper()
	if raw, ok := os.LookupEnv("UPGRADE_AUDIT_MIN_CLIENT"); ok {
		minClient, err := strconv.Atoi(raw)
		if err != nil || minClient < 0 {
			t.Fatalf("invalid UPGRADE_AUDIT_MIN_CLIENT=%q", raw)
		}
		t.Logf("Read-only forecast: minimum client protocol %d -> %d", p.MinClientProtocol, minClient)
		p.MinClientProtocol = minClient
	}
	return p
}

func TestRetirementInventory(t *testing.T) {
	l, tree := loadRetirements(t)
	real := compiledReleasePolicy(t)
	p := inventoryPolicy(t, real)
	t.Logf("Minimum client protocol %d, verified bridge %q, %d retirements, %d permanent targets", p.MinClientProtocol, p.RecommendedBridge, len(l.Items), len(l.Keep))
	show := func(r retirement, hits []string) {
		consumerHits := r.consumerHits(tree, nil)
		fallback := r.fallbackHits(tree, nil, p)
		blocking := subtractFallback(consumerHits, fallback)
		a := r.report(l, p, blocking)
		a.fallback = hitLocations(fallback)
		t.Logf("%s (%s)", r.ID, r.Kind)
		for _, target := range r.Providers {
			t.Logf("  Provider: %s", target)
		}
		if r.State == "removed" {
			t.Logf("  Removed in %s", r.RemovedIn)
		} else if a.ready() {
			t.Log("  Eligible for removal review")
		}
		if len(a.protected) > 0 {
			t.Logf("  Protected: %s", strings.Join(a.protected, ", "))
		}
		if len(a.manual) > 0 {
			t.Logf("  Manual verification required: %s", strings.Join(a.manual, ", "))
		}
		if len(a.fallback) > 0 {
			t.Logf("  Legacy-Hub fallback consumers inside the supported window (%d):\n    %s", len(a.fallback), strings.Join(a.fallback, "\n    "))
		}
		if len(blocking) > 0 {
			t.Logf("  Blocked by residual consumer candidates (%d):\n    %s", len(blocking), strings.Join(blocking, "\n    "))
		}
	}
	if err := l.audit(tree, real, show); err != nil {
		t.Fatal(err)
	}
}

// Exercise the whole gate with a future policy, without tying a regression
// to today's floor or requiring a real bridge release.
const retirementFixture = `{
  "schema": 1,
  "items": [{
    "id": "example.list", "kind": "api",
    "requires": {"min_client_protocol": 2, "verified_bridge": true, "evidence": ["historical-versions","external-consumers"]},
    "providers": [{"file":"server/internal/list.go","match":"route","value":"GET /api/v1/todos"}],
    "consumers": [{"match":"route","value":"GET /api/v1/todos"}],
    "evidence": [{"check":"historical-versions","url":"https://example.com/history"},{"check":"external-consumers","url":"https://example.com/clients"}],
    "state":"deprecated", "removed_in":""
  }]
}`

func exampleLedger(t *testing.T) retirementLedger {
	t.Helper()
	l, err := decodeRetirements([]byte(retirementFixture))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func wantRejection(t *testing.T, err error, reason string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), reason) {
		t.Fatalf("want rejection containing %q, got %v", reason, err)
	}
}

func TestRetirementFieldIdentity(t *testing.T) {
	const stored = "type Settings struct { TodosV2 *bool `json:\"todos_v2,omitempty\"` }\n"
	const wire = "type View struct { TodosV2 bool `json:\"todos_v2\"` }\n"
	const file = "server/internal/profile.go"
	src := func(body string) retirementTree {
		t.Helper()
		s, err := goProvider(file, "package example\n"+body)
		if err != nil {
			t.Fatal(err)
		}
		return retirementTree{file: s}
	}
	key := selector{"json-key", "todos_v2"}
	field := provider{File: file, selector: key, Type: "View", Symbol: "TodosV2"}
	keep := field
	keep.Type = "Settings"
	l := exampleLedger(t)
	l.Keep = []provider{keep}
	l.Items[0].Providers = []provider{field}
	l.Items[0].Consumers = []selector{key, {"symbol", "TodosV2"}}
	p := releasePolicy{MinClientProtocol: 1, RecommendedBridge: "v1.0.0"}
	t.Run("premature field deletion", func(t *testing.T) {
		wantRejection(t, l.audit(src(stored+"// "+wire), p, nil), "View.TodosV2")
	})
	t.Run("exact key excludes all six preferences", func(t *testing.T) {
		pattern := key.pattern(false)
		for _, suffix := range []string{"auto_seen", "pending_review_sla_hours", "can_wait_sla_hours", "fold_children", "quiet_hours", "digest_window_minutes"} {
			if pattern.MatchString(strings.ReplaceAll(wire, "todos_v2", "todos_v2_"+suffix)) {
				t.Errorf("matched preference %s", suffix)
			}
		}
		for _, text := range []string{stored, wire, `{"todos_v2":false}`, `{todos_v2: true}`, `@SerialName("todos_v2")`, `case value = "todos_v2"`, `object.todos_v2`} {
			if !pattern.MatchString(text) {
				t.Errorf("missed %s", text)
			}
		}
		if pattern.MatchString(`{"expected_todos_v2": true}`) {
			t.Error("matched write precondition")
		}
	})
	t.Run("storage survives wire removal", func(t *testing.T) {
		p.MinClientProtocol = 2
		wantRejection(t, l.audit(src(stored+wire+"var extra = map[string]bool{\"todos_v2\": true}"), p, nil), "residual consumers")
		if err := l.audit(src(stored+wire), p, nil); err != nil {
			t.Fatal(err)
		}
		wantRejection(t, l.audit(src(wire), p, nil), "Settings.TodosV2")
		wantRejection(t, l.audit(src(stored+strings.Replace(wire, "TodosV2", "Other", 1)), p, nil), "View.TodosV2")
		wantRejection(t, l.audit(src(stored+wire+wire), p, nil), "found 2")
		l.Items[0].State, l.Items[0].RemovedIn = "removed", "v1.1.0"
		if err := l.audit(src(stored), p, nil); err != nil {
			t.Fatal(err)
		}
		wantRejection(t, l.audit(src(stored+wire), p, nil), "want 0")
		wantRejection(t, l.audit(src(stored+strings.Replace(wire, "TodosV2", "Other", 1)), p, nil), "removal blocked")
	})
}

func TestRetirementMergeBase(t *testing.T) {
	dir := t.TempDir()
	retirementGit(t, dir, "init", "-q")
	writeRetirementFile(t, dir, retirementFile, retirementFixture)
	const original = "server/internal/list.go"
	writeRetirementFile(t, dir, original, `package example
const list = "GET /api/v1/todos"`)
	retirementGit(t, dir, "add", retirementFile, original)
	retirementGit(t, dir, "-c", "user.name=Example", "-c", "user.email=me@example.com", "-c", "commit.gpgSign=false", "commit", "-qm", "Record compatibility")
	t.Setenv("CI_BASE_SHA", "HEAD")
	const moved = "server/internal/moved.go"
	retirementGit(t, dir, "mv", original, moved)
	current := exampleLedger(t)
	current.Items[0].Providers[0].File = moved
	if err := current.checkBase(retirementBase(t, dir)); err != nil {
		t.Fatalf("legitimate move: %v", err)
	}
	// Remove the provider and the record together in the working tree.
	retirementGit(t, dir, "rm", "-qf", moved)
	writeRetirementFile(t, dir, retirementFile, strings.Replace(retirementFixture, "example.list", "example.other", 1))
	base := retirementBase(t, dir)
	raw, err := os.ReadFile(filepath.Join(dir, retirementFile))
	if err != nil {
		t.Fatal(err)
	}
	current, err = decodeRetirements(raw)
	if err != nil {
		t.Fatal(err)
	}
	wantRejection(t, current.checkBase(base), "missing retirement record")
	originalLedger := exampleLedger(t)
	originalLedger.Keep = []provider{{File: original, selector: selector{"symbol", "ChannelExpectedRevision"}}}
	wantRejection(t, base.checkBase(originalLedger), "lost permanent")
	originalLedger = exampleLedger(t)
	originalLedger.Items[0].State, originalLedger.Items[0].RemovedIn = "removed", "v1.1.0"
	wantRejection(t, base.checkBase(originalLedger), "changed removal record")
	for _, tc := range []struct {
		name, reason string
		edit         func(*retirement)
	}{
		{"lower floor", "weakened", func(r *retirement) { r.Requires.MinClient-- }},
		{"drop bridge", "weakened", func(r *retirement) { r.Requires.VerifiedBridge = false }},
		{"drop evidence requirement", "weakened", func(r *retirement) { r.Requires.Evidence = r.Requires.Evidence[:1] }},
		{"drop target", "lost retirement target", func(r *retirement) { r.Providers = nil }},
		{"substitute target", "lost retirement target", func(r *retirement) { r.Providers[0].Value = "POST /api/v1/todos" }},
		{"narrow consumers", "lost retirement target", func(r *retirement) { r.Consumers = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := exampleLedger(t)
			tc.edit(&current.Items[0])
			wantRejection(t, current.checkBase(base), tc.reason)
		})
	}
}

func writeRetirementFile(t *testing.T, dir, name, data string) {
	t.Helper()
	file := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestRetirementSchema(t *testing.T) {
	for _, bad := range []string{
		strings.Replace(retirementFixture, "schema", "unknown", 1),
		strings.Replace(retirementFixture, "deprecated", "removed", 1),
		strings.Replace(retirementFixture, "https://example.com/clients", "pending", 1),
		strings.Replace(retirementFixture, `"route"`, `"substring"`, 1),
		retirementFixture + "{}",
	} {
		if _, err := decodeRetirements([]byte(bad)); err == nil {
			t.Errorf("accepted invalid ledger %s", bad)
		}
	}
}

func TestRetirementProductionScan(t *testing.T) {
	dir := t.TempDir()
	retirementGit(t, dir, "init", "-q")
	l := exampleLedger(t)
	p := releasePolicy{MinClientProtocol: 2, RecommendedBridge: "v1.0.0"}
	writeRetirementFile(t, dir, "server/internal/list.go", "package example\nconst list = \"GET /api/v1/todos\"\n")
	for _, name := range []string{"web/src/list.test.ts", "sdk/fixtures/history.json", "server/internal/testdata/list.go", "scripts/test/example.py"} {
		writeRetirementFile(t, dir, name, `"GET /api/v1/todos"`)
	}
	retirementGit(t, dir, "add", ".")
	if err := l.audit(retirementSources(t, dir, l), p, nil); err != nil {
		t.Fatalf("fixture classified as production: %v", err)
	}
	writeRetirementFile(t, dir, "scripts/list.sh", `curl -X GET "$HUB/api/v1/todos"`)
	retirementGit(t, dir, "add", "scripts/list.sh")
	wantRejection(t, l.audit(retirementSources(t, dir, l), p, nil), "scripts/list.sh:1")
	writeRetirementFile(t, dir, "scripts/list.sh", `curl -X POST "$HUB/api/v1/todos"`)
	for _, name := range []string{"apple/Generated/List.swift", "android/generated/List.kt", "harmony/list.ets", "web/src/list.ts", "desktop/main.js", "browser-extension/run.js", "server/internal/app/list.go", "server/cmd/cli.go", "server/extensions/list.js", "sdk/templates/list.tmpl", "scripts/check.sh"} {
		t.Run(name, func(t *testing.T) {
			writeRetirementFile(t, dir, name, `call("GET", "/api/v1/todos?limit=1")`)
			wantRejection(t, l.audit(retirementSources(t, dir, l), p, nil), name+":1")
			if err := os.Remove(filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRetirementMethods(t *testing.T) {
	l := exampleLedger(t)
	p := releasePolicy{MinClientProtocol: 2, RecommendedBridge: "v1.0.0"}
	list := &l.Items[0]
	list.State, list.RemovedIn = "removed", "v1.1.0"
	tree := retirementTree{"server/internal/list.go": {text: `route("POST /api/v1/todos")
        route("GET /api/v1/todos/places")
        route("GET /api/v1/todos-old")
        api("/todos", {
          method: "POST"
        })
        c.JSON(ctx, http.MethodPost, "/api/v1/todos")
        request('/api/v1/todos', 'POST')
        navigate("/todos")`}}
	if err := l.audit(tree, p, nil); err != nil {
		t.Fatal(err)
	}
	tree["server/internal/list.go"] = retirementSource{text: `route("GET /api/v1/todos")`}
	wantRejection(t, l.audit(tree, p, nil), "want 0")
	delete(tree, "server/internal/list.go")
	tree["server/internal/new.go"] = retirementSource{text: `route("GET /api/v1/todos")`}
	wantRejection(t, l.audit(tree, p, nil), "new.go:1")
	list.Consumers[0].Value = "POST /api/v1/todos"
	list.Providers[0].Value = "POST /api/v1/todos"
	if err := l.audit(tree, p, nil); err != nil {
		t.Fatal(err)
	}
}

func TestRetirementForecastAndEvidence(t *testing.T) {
	l := exampleLedger(t)
	r := &l.Items[0]
	r.State, r.RemovedIn = "removed", "v1.1.0"
	real := releasePolicy{RecommendedBridge: "v1.0.0"}
	t.Setenv("UPGRADE_AUDIT_MIN_CLIENT", "2")
	proposed := inventoryPolicy(t, real)
	if !r.report(l, proposed, nil).ready() {
		t.Fatal("expected a forecast with complete evidence")
	}
	wantRejection(t, l.audit(nil, real, nil), "minimum client protocol")
	wantRejection(t, l.audit(nil, real, func(r retirement, hits []string) { r.report(l, proposed, hits) }), "minimum client protocol")
	wantRejection(t, l.audit(nil, releasePolicy{MinClientProtocol: 2}, nil), "verified bridge missing")
	for i, check := range r.Requires.Evidence {
		candidate := exampleLedger(t)
		item := &candidate.Items[0]
		item.Evidence = slices.Delete(item.Evidence, i, i+1)
		a := item.report(candidate, proposed, nil)
		if a.ready() || !slices.Equal(a.manual, []string{check}) {
			t.Fatalf("missing %s must require manual verification: %+v", check, a)
		}
		item.State, item.RemovedIn = "removed", "v1.1.0"
		wantRejection(t, candidate.audit(nil, proposed, nil), check)
	}
}

func TestRetirementSelectors(t *testing.T) {
	for _, tc := range []struct {
		match, value, text string
		count              int
	}{
		{"config-key", "assistant.legacy.enabled", `{"assistant":{"legacy":{"enabled":false}}}`, 1},
		{"config-key", "assistant.legacy.enabled", `{"assistant":{"other":{"enabled":true}},"assistant.legacy.enabled":1}`, 0},
		{"symbol", "TodosV2", "OldTodosV2 TodosV2 TodosV2QuietHours", 1},
		{"literal", "--old-mode", "--old-mode-extra --old-mode=off", 1},
		{"route", "GET /api/v1/todos", `"POST /api/v1/todos" "GET /api/v1/todos" "GET /api/v1/todos/places"`, 1},
	} {
		p := provider{selector: selector{tc.match, tc.value}}
		if n := len(p.find(retirementSource{text: tc.text})); n != tc.count {
			t.Errorf("%+v: got %d", tc, n)
		}
	}
}
