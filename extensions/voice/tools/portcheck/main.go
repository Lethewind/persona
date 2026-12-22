// Command portcheck keeps the voice package an auditable port of the Persona hub's built-in voice program
// (server/internal/modules/voice and the minimal copies of the private packages it uses). It reads port.json next to
// the module's go.mod and a checkout of github.com/nwverse/persona, and:
//
//	portcheck check   <persona checkout>  every ported file is the source with its imports rewritten (gofmt'ed on
//	                                      both sides), every declaration of a minimal copy is the source's, every
//	                                      other Go file is listed as changed or new with its reason, and the
//	                                      package's version is the one the source records for it; prints the table
//	portcheck table <persona checkout>    only the table of intentional changes (Markdown), with each changed
//	                                      file's lines added and removed against its source
//	portcheck rewrite <file>...           gives the files' imports their port.json paths, in place
//	portcheck extract <persona checkout> <source package> <destination> <identifier>...
//	                                      writes the declarations <identifier>... need from <source package>, and
//	                                      what they need in turn, under <destination> (per source file, in order)
//
// It uses the standard library only (go/ast, go/format), so it runs wherever the module builds.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Port is port.json.
type Port struct {
	// Source is the commit of github.com/nwverse/persona the port was taken from.
	Source string `json:"source"`
	// Imports rewrites a source import path to the package's: `path` or `name path` (the name the source's code uses
	// for it, when the package's own name differs).
	Imports map[string]string `json:"imports"`
	// Files are ported as they are: the source file with its imports rewritten.
	Files []Mapping `json:"files"`
	// Decls are minimal copies of a source package: every declaration in the destination is the source's own,
	// byte for byte (doc comment included), but for Changed.
	Decls []Mapping `json:"decls"`
	// ChangedDecls are declarations of a minimal copy that differ from the source on purpose.
	ChangedDecls []Change `json:"changed_decls"`
	// Changed are files that differ from their source on purpose; New have no source.
	Changed []Change `json:"changed"`
	New     []Change `json:"new"`
	// Dropped are source files of the ported packages left out, and why.
	Dropped []Change `json:"dropped"`
	// Data are templates and catalogs copied as they are (a file, or every file under a directory): byte for byte.
	Data []Mapping `json:"data"`
}

type Mapping struct {
	Src string `json:"src"`
	Dst string `json:"dst"`
}

type Change struct {
	Src  string `json:"src,omitempty"`
	Dst  string `json:"dst,omitempty"`
	Decl string `json:"decl,omitempty"`
	// Trim: the declaration is the source's with fields of its struct types left out, nothing else (check holds it to
	// that).
	Trim bool   `json:"trim,omitempty"`
	Why  string `json:"why"`
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "check":
		if len(os.Args) != 3 {
			usage()
		}
		err = check(os.Args[2])
	case "table":
		if len(os.Args) != 3 {
			usage()
		}
		var p *Port
		if p, err = readPort(); err == nil {
			printTable(p, os.Args[2])
		}
	case "rewrite":
		var p *Port
		if p, err = readPort(); err == nil {
			err = rewriteFiles(p, os.Args[2:])
		}
	case "extract":
		if len(os.Args) < 6 {
			usage()
		}
		err = extract(filepath.Join(os.Args[2], os.Args[3]), os.Args[4], os.Args[5:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "portcheck:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: portcheck check <persona checkout> | table <persona checkout> | rewrite <file>... | extract <persona checkout> <source package> <destination> <identifier>...")
	os.Exit(2)
}

func readPort() (*Port, error) {
	b, err := os.ReadFile("port.json")
	if err != nil {
		return nil, err
	}
	var p Port
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("port.json: %w", err)
	}
	return &p, nil
}

// rewrite gives src's imports their port.json paths and formats it (gofmt, imports sorted), so that a ported file is
// compared with the source as gofmt would have it.
func (p *Port) rewrite(name string, src []byte) ([]byte, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	for _, imp := range f.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		to, ok := p.Imports[path]
		if !ok {
			continue
		}
		alias, newPath, found := strings.Cut(to, " ")
		if !found {
			alias, newPath = "", to
		}
		imp.Path.Value = strconv.Quote(newPath)
		if alias != "" && imp.Name == nil {
			imp.Name = &ast.Ident{Name: alias, NamePos: imp.Path.Pos()}
		}
	}
	var buf bytes.Buffer
	if err := format.Node(&buf, fset, f); err != nil {
		return nil, err
	}
	return format.Source(buf.Bytes())
}

func gofmt(b []byte) ([]byte, error) { return format.Source(b) }

// rewriteFiles gives the files' imports their port.json paths, in place.
func rewriteFiles(p *Port, files []string) error {
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		out, err := p.rewrite(f, b)
		if err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
		if err := os.WriteFile(f, out, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// check verifies port.json against the persona checkout at root.
func check(root string) error {
	p, err := readPort()
	if err != nil {
		return err
	}
	var problems []string
	listed := map[string]bool{}
	nFiles, nLines := 0, 0
	for _, m := range p.Files {
		listed[m.Dst] = true
		src, err := os.ReadFile(filepath.Join(root, m.Src))
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		want, err := p.rewrite(m.Src, src)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", m.Src, err))
			continue
		}
		got, err := os.ReadFile(m.Dst)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		if got, err = gofmt(got); err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", m.Dst, err))
			continue
		}
		if !bytes.Equal(got, want) {
			problems = append(problems, fmt.Sprintf("%s: not %s with its imports rewritten:\n%s", m.Dst, m.Src, firstDiff(want, got)))
			continue
		}
		nFiles++
		nLines += bytes.Count(got, []byte("\n"))
	}
	changed := map[string]Change{}
	for _, c := range p.ChangedDecls {
		changed[c.Dst+"\x00"+c.Decl] = c
	}
	nTrimmed := 0
	usedChange := map[string]bool{}
	nDecls, nDeclFiles, nDeclLines := 0, 0, 0
	for _, m := range p.Decls {
		srcDecls, err := packageDecls(filepath.Join(root, m.Src), p)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		files, err := goFiles(m.Dst, false)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		for _, f := range files {
			listed[f] = true
			if _, ok := changedFile(p, f); ok {
				continue // a file of its own in the copy, listed with its reason
			}
			nDeclFiles++
			b, _ := os.ReadFile(f)
			nDeclLines += bytes.Count(b, []byte("\n"))
			ds, err := fileDecls(f, nil, p)
			if err != nil {
				problems = append(problems, err.Error())
				continue
			}
			for _, d := range ds {
				key := f + "\x00" + d.key
				if c, ok := changed[key]; ok {
					usedChange[key] = true
					if c.Trim {
						if err := trimmedFrom(srcDecls[d.key], d); err != nil {
							problems = append(problems, fmt.Sprintf("%s: %s: %v", f, d.key, err))
						} else {
							nTrimmed++
						}
					}
					continue
				}
				cands := srcDecls[d.key]
				var s decl
				for _, c := range cands {
					if c.file == filepath.Base(f) {
						s = c
						if normalize(c.text) == normalize(d.text) {
							break
						}
					}
				}
				switch {
				case len(cands) == 0:
					problems = append(problems, fmt.Sprintf("%s: %s is not in %s (list it in changed_decls with why)", f, d.key, m.Src))
				case s.file == "":
					problems = append(problems, fmt.Sprintf("%s: %s is %s's, not %s's", f, d.key, cands[0].file, filepath.Base(f)))
				case normalize(s.text) != normalize(d.text):
					problems = append(problems, fmt.Sprintf("%s: %s differs from %s/%s:\n%s", f, d.key, m.Src, s.file, firstDiff([]byte(normalize(s.text)), []byte(normalize(d.text)))))
				default:
					nDecls++
				}
			}
		}
	}
	for _, c := range p.ChangedDecls {
		if !usedChange[c.Dst+"\x00"+c.Decl] {
			problems = append(problems, fmt.Sprintf("changed_decls: %s %s: no such declaration", c.Dst, c.Decl))
		}
	}
	for _, c := range append(slices.Clone(p.Changed), p.New...) {
		if _, err := os.Stat(c.Dst); err != nil {
			problems = append(problems, fmt.Sprintf("%s: listed, but %v", c.Dst, err))
		}
		if c.Src != "" {
			if _, err := os.Stat(filepath.Join(root, c.Src)); err != nil {
				problems = append(problems, fmt.Sprintf("%s: its source %s: %v", c.Dst, c.Src, err))
			}
		}
		listed[c.Dst] = true
	}
	for _, c := range p.Dropped {
		if _, err := os.Stat(filepath.Join(root, c.Src)); err != nil {
			problems = append(problems, fmt.Sprintf("dropped %s: %v", c.Src, err))
		}
	}
	nData := 0
	for _, m := range p.Data {
		n, err := sameData(filepath.Join(root, m.Src), m.Dst)
		if err != nil {
			problems = append(problems, err.Error())
		}
		nData += n
		listed[m.Dst] = true
	}
	version, err := sameVersion(root)
	if err != nil {
		problems = append(problems, err.Error())
	}
	all, err := goFiles(".", true)
	if err != nil {
		return err
	}
	for _, f := range all {
		if !listed[f] {
			problems = append(problems, fmt.Sprintf("%s: not in port.json (files, decls, changed or new)", f))
		}
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "\n"))
	}
	fmt.Printf("portcheck: ok against persona %s\n", p.Source)
	fmt.Printf("  version %s: the one %s records at the source\n", version, recordPath)
	fmt.Printf("  %d files ported as they are (%d lines): imports rewritten, otherwise identical\n", nFiles, nLines)
	fmt.Printf("  %d declarations in %d files of minimal copies (%d lines): each identical to the source's\n", nDecls, nDeclFiles, nDeclLines)
	fmt.Printf("  %d declarations changed on purpose (%d of them the source's with struct fields left out, checked so)\n", len(p.ChangedDecls), nTrimmed)
	fmt.Printf("  %d files changed on purpose; %d new files; %d source files dropped\n", len(p.Changed), len(p.New), len(p.Dropped))
	fmt.Printf("  %d templates and catalogs copied as they are\n", nData)
	return nil
}

// recordPath is the source's record of the official package version that carries its voice code (docs/assistant/voice.md
// "The official package and this module", nwverse/persona#28665).
const recordPath = "server/internal/modules/voice/official_package.json"

// sameVersion checks that persona-extension.json's version is exactly the one the source revision records for the
// package: a port is published under that version and no other (a higher one would pass for later persona changes
// recorded under a lower version; a packaging-only republish re-ports from a newer revision).
func sameVersion(root string) (string, error) {
	var record, manifest struct {
		Version string `json:"version"`
	}
	b, err := os.ReadFile(filepath.Join(root, recordPath))
	if err != nil {
		return "", fmt.Errorf("the source's package record: %w", err)
	}
	if err := json.Unmarshal(b, &record); err != nil || record.Version == "" {
		return "", fmt.Errorf("%s: no version (%v)", recordPath, err)
	}
	b, err = os.ReadFile("persona-extension.json")
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(b, &manifest); err != nil {
		return "", fmt.Errorf("persona-extension.json: %w", err)
	}
	if manifest.Version != record.Version {
		return "", fmt.Errorf("persona-extension.json: version %q, but %s at the source says %q: publish the port under exactly that version", manifest.Version, recordPath, record.Version)
	}
	return manifest.Version, nil
}

func changedFile(p *Port, f string) (Change, bool) {
	for _, c := range append(slices.Clone(p.Changed), p.New...) {
		if c.Dst == f {
			return c, true
		}
	}
	return Change{}, false
}

func printTable(p *Port, root string) {
	fmt.Println("| Source | Package | Lines | What changed |")
	fmt.Println("| --- | --- | --- | --- |")
	row := func(src, dst, lines, why string) {
		if src == "" {
			src = "(new)"
		}
		fmt.Printf("| %s | %s | %s | %s |\n", code(src), code(dst), lines, strings.ReplaceAll(why, "|", "\\|"))
	}
	for _, c := range p.Changed {
		row(c.Src, c.Dst, changedLines(p, root, c), c.Why)
	}
	for _, c := range p.ChangedDecls {
		row(c.Src, c.Dst+" "+c.Decl, "", c.Why)
	}
	for _, c := range p.New {
		lines := ""
		if b, err := os.ReadFile(c.Dst); err == nil {
			lines = fmt.Sprintf("+%d", bytes.Count(b, []byte("\n")))
		}
		row(c.Src, c.Dst, lines, c.Why)
	}
	for _, c := range p.Dropped {
		lines := ""
		if b, err := os.ReadFile(filepath.Join(root, c.Src)); err == nil {
			lines = fmt.Sprintf("−%d", bytes.Count(b, []byte("\n")))
		}
		fmt.Printf("| %s | (dropped) | %s | %s |\n", code(c.Src), lines, strings.ReplaceAll(c.Why, "|", "\\|"))
	}
}

// changedLines is "+added/−removed" of c's file against its source with the imports rewritten.
func changedLines(p *Port, root string, c Change) string {
	src, err := os.ReadFile(filepath.Join(root, c.Src))
	if err != nil {
		return ""
	}
	want, err := p.rewrite(c.Src, src)
	if err != nil {
		return ""
	}
	got, err := os.ReadFile(c.Dst)
	if err != nil {
		return ""
	}
	added, removed := lineDiff(strings.Split(string(want), "\n"), strings.Split(string(got), "\n"))
	return fmt.Sprintf("+%d/−%d", added, removed)
}

// lineDiff counts the lines b adds to a and removes from it (a longest common subsequence of lines).
func lineDiff(a, b []string) (added, removed int) {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			switch {
			case a[i-1] == b[j-1]:
				cur[j] = prev[j-1] + 1
			case prev[j] >= cur[j-1]:
				cur[j] = prev[j]
			default:
				cur[j] = cur[j-1]
			}
		}
		prev, cur = cur, prev
	}
	common := prev[len(b)]
	return len(b) - common, len(a) - common
}

func code(s string) string {
	if s == "(new)" {
		return s
	}
	return "`" + s + "`"
}

// firstDiff is the first differing line of two texts, with a little context.
func firstDiff(want, got []byte) string {
	w := strings.Split(string(want), "\n")
	g := strings.Split(string(got), "\n")
	for i := 0; i < max(len(w), len(g)); i++ {
		var a, b string
		if i < len(w) {
			a = w[i]
		}
		if i < len(g) {
			b = g[i]
		}
		if a != b {
			return fmt.Sprintf("  line %d\n  - %s\n  + %s", i+1, a, b)
		}
	}
	return "  (same lines, different bytes)"
}

// goFiles are the .go files under dir (recursively when deep; tests included).
func goFiles(dir string, deep bool) ([]string, error) {
	var out []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != dir && (!deep || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, ".go") {
			out = append(out, filepath.Clean(path))
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}

// decl is a top-level declaration: its key (a function's name, a method's Type.Name, a declaration group's names
// joined by ","), its text as written (doc comment and directives included, imports rewritten in selectors never: only
// import lines are rewritten, and they are not declarations here), the file it is in, and the names it refers to.
type decl struct {
	key, text, file string
	names           []string // package-level names it declares
	recv            string   // a method's receiver type
	refs            map[string]bool
	imports         map[string]bool // import names it uses (selector X)
	sels            map[string]bool // the field and method names it selects
}

// packageDecls are the declarations of the package in dir (no tests), by key: one each, but init functions and the
// declarations of files for other systems (build tags).
func packageDecls(dir string, p *Port) (map[string][]decl, error) {
	files, err := goFiles(dir, false)
	if err != nil {
		return nil, err
	}
	out := map[string][]decl{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		ds, err := fileDecls(f, nil, p)
		if err != nil {
			return nil, err
		}
		for _, d := range ds {
			out[d.key] = append(out[d.key], d)
		}
	}
	return out, nil
}

// normalize is a declaration's text as gofmt writes it on its own: the alignment of a run of one-line functions or
// of a comment depends on its neighbours, which a copy may not have.
func normalize(text string) string {
	b, err := format.Source([]byte("package p\n\n" + text + "\n"))
	if err != nil {
		return text
	}
	return strings.TrimSpace(strings.TrimPrefix(string(b), "package p\n"))
}

// fileDecls reads path's top-level declarations (but imports).
func fileDecls(path string, src []byte, _ *Port) ([]decl, error) {
	if src == nil {
		var err error
		if src, err = os.ReadFile(path); err != nil {
			return nil, err
		}
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	importNames := map[string]bool{}
	for _, imp := range f.Imports {
		importNames[importName(imp)] = true
	}
	var out []decl
	for _, d := range f.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.IMPORT {
			continue
		}
		start := d.Pos()
		var doc *ast.CommentGroup
		switch d := d.(type) {
		case *ast.FuncDecl:
			doc = d.Doc
		case *ast.GenDecl:
			doc = d.Doc
		}
		if doc != nil {
			start = doc.Pos()
		}
		x := decl{text: string(src[fset.Position(start).Offset:fset.Position(d.End()).Offset]), file: filepath.Base(path),
			refs: map[string]bool{}, imports: map[string]bool{}, sels: map[string]bool{}}
		switch d := d.(type) {
		case *ast.FuncDecl:
			x.key = d.Name.Name
			if d.Recv != nil && len(d.Recv.List) > 0 {
				x.recv = recvType(d.Recv.List[0].Type)
				x.key = x.recv + "." + d.Name.Name
			} else {
				x.names = []string{d.Name.Name}
			}
		case *ast.GenDecl:
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.TypeSpec:
					x.names = append(x.names, s.Name.Name)
				case *ast.ValueSpec:
					for _, n := range s.Names {
						x.names = append(x.names, n.Name)
					}
				}
			}
			x.key = strings.Join(x.names, ",")
		}
		refs(d, importNames, x.refs, x.imports, x.sels)
		out = append(out, x)
	}
	return out, nil
}

func importName(imp *ast.ImportSpec) string {
	if imp.Name != nil {
		return imp.Name.Name
	}
	path, _ := strconv.Unquote(imp.Path.Value)
	name := path[strings.LastIndex(path, "/")+1:]
	if v := strings.TrimPrefix(name, "v"); v != name && v != "" && strings.Trim(v, "0123456789") == "" {
		// a major-version suffix: the package is the element before it
		rest := path[:strings.LastIndex(path, "/")]
		name = rest[strings.LastIndex(rest, "/")+1:]
	}
	return name
}

func recvType(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.StarExpr:
		return recvType(t.X)
	case *ast.IndexExpr:
		return recvType(t.X)
	case *ast.IndexListExpr:
		return recvType(t.X)
	case *ast.Ident:
		return t.Name
	}
	return ""
}

// refs collects the identifiers n refers to that may be package-level names (a selector's field or method name
// never is), and the imports it uses.
func refs(n ast.Node, importNames, out, imports, sels map[string]bool) {
	var walk func(n ast.Node) bool
	walk = func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if id, ok := n.X.(*ast.Ident); ok && importNames[id.Name] {
				imports[id.Name] = true
				sels[id.Name+"."+n.Sel.Name] = true
				return false
			}
			sels[n.Sel.Name] = true
			ast.Inspect(n.X, walk)
			return false
		case *ast.Ident:
			out[n.Name] = true
		}
		return true
	}
	ast.Inspect(n, walk)
}

// extract writes under dst the declarations of the package in srcDir that roots need, transitively, with every
// method of a type it keeps, in their source files and order.
//
// A method is kept only when its name is selected somewhere: by the code in $PORT_CONSUMERS (directories, separated
// by ":"), or by a declaration kept, or when it is one the standard library calls (MarshalJSON, String, Error…). With
// $PORT_TRIM set, a struct type keeps only the fields whose names are used so too (a selector, or a key of a
// composite literal, which reads as a name); a declaration so cut is listed in port.json's changed_decls with
// "trim": true, which check holds to being the source's with fields left out. $PORT_EXCLUDE names declarations (by
// key, separated by ",") left out whatever selects them, $PORT_DROP fields (Type.Field) a trimmed struct leaves out
// whatever names them.
func extract(srcDir, dst string, roots []string) error {
	selected := map[string]bool{"MarshalJSON": true, "UnmarshalJSON": true, "MarshalText": true, "UnmarshalText": true,
		"String": true, "Error": true, "Unwrap": true, "Is": true, "As": true, "Format": true, "GoString": true}
	used := map[string]bool{} // every name the consumers write (for the fields a struct keeps)
	for _, dir := range filepath.SplitList(os.Getenv("PORT_CONSUMERS")) {
		files, err := goFiles(dir, false)
		if err != nil {
			return err
		}
		for _, f := range files {
			ds, err := fileDecls(f, nil, nil)
			if err != nil {
				return err
			}
			for _, d := range ds {
				for s := range d.sels {
					if _, n, ok := strings.Cut(s, "."); ok {
						s = n
					}
					selected[s], used[s] = true, true
				}
				for r := range d.refs {
					used[r] = true
				}
			}
		}
	}
	trim := os.Getenv("PORT_TRIM") != ""
	dropped := map[string]bool{} // $PORT_DROP: fields (Type.Field, ",") a trimmed struct leaves out whatever names them
	for _, k := range strings.Split(os.Getenv("PORT_DROP"), ",") {
		dropped[strings.TrimSpace(k)] = true
	}
	for {
		kept, infos, err := closure(srcDir, roots, selected, used, dropped, trim)
		if err != nil {
			return err
		}
		grew := false
		for d := range kept {
			for s := range d.sels {
				if _, n, ok := strings.Cut(s, "."); ok {
					s = n
				}
				if !used[s] {
					used[s], grew = true, true
				}
			}
		}
		if !trim || !grew {
			return write(dst, kept, infos)
		}
	}
}

type fileInfo struct {
	path  string
	decls []decl
	file  *ast.File
}

// closure is the declarations of srcDir roots need, transitively (see extract).
func closure(srcDir string, roots []string, selected0, used, dropped map[string]bool, trim bool) (map[*decl]bool, []*fileInfo, error) {
	selected := map[string]bool{}
	for k := range selected0 {
		selected[k] = true
	}
	files, err := goFiles(srcDir, false)
	if err != nil {
		return nil, nil, err
	}
	var infos []*fileInfo
	byName := map[string]*decl{}
	methods := map[string][]*decl{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			return nil, nil, err
		}
		ds, err := fileDecls(f, src, nil)
		if err != nil {
			return nil, nil, err
		}
		af, err := parser.ParseFile(token.NewFileSet(), f, src, parser.ImportsOnly|parser.ParseComments)
		if err != nil {
			return nil, nil, err
		}
		if trim {
			importNames := map[string]bool{}
			for _, imp := range af.Imports {
				importNames[importName(imp)] = true
			}
			for i := range ds {
				if t, ok := trimFields(ds[i].text, func(typ, n string) bool { return used[n] && !dropped[typ+"."+n] }); ok {
					d, err := reread(t, ds[i].file, importNames)
					if err != nil {
						return nil, nil, err
					}
					ds[i] = d
				}
			}
		}
		fi := &fileInfo{path: f, decls: ds, file: af}
		infos = append(infos, fi)
		for i := range fi.decls {
			d := &fi.decls[i]
			for _, n := range d.names {
				byName[n] = d
			}
			if d.recv != "" {
				methods[d.recv] = append(methods[d.recv], d)
			}
		}
	}
	keep := map[*decl]bool{}
	excluded := map[string]bool{} // $PORT_EXCLUDE: declarations left out whatever selects them (by key, ",")
	for _, k := range strings.Split(os.Getenv("PORT_EXCLUDE"), ",") {
		excluded[strings.TrimSpace(k)] = true
	}
	var visit func(name string)
	var add func(d *decl)
	var types []string
	add = func(d *decl) {
		if keep[d] || excluded[d.key] {
			return
		}
		keep[d] = true
		for s := range d.sels {
			if _, n, ok := strings.Cut(s, "."); ok {
				s = n
			}
			if !selected[s] {
				selected[s] = true
				for _, t := range types { // a method of a type kept before is selected now
					for _, m := range methods[t] {
						if m.key == t+"."+s {
							add(m)
						}
					}
				}
			}
		}
		for r := range d.refs {
			visit(r)
		}
		for _, n := range d.names {
			types = append(types, n)
			for _, m := range methods[n] {
				if _, name, _ := strings.Cut(m.key, "."); selected[name] {
					add(m)
				}
			}
		}
		if d.recv != "" {
			visit(d.recv)
		}
	}
	visit = func(name string) {
		if d, ok := byName[name]; ok {
			add(d)
		}
	}
	for _, r := range roots {
		d, ok := byName[r]
		if !ok {
			if ms := strings.SplitN(r, ".", 2); len(ms) == 2 {
				for _, m := range methods[ms[0]] {
					if m.key == r {
						d, ok = m, true
					}
				}
			}
		}
		if !ok {
			return nil, nil, fmt.Errorf("%s: no declaration %s", srcDir, r)
		}
		add(d)
	}
	return keep, infos, nil
}

// reread is a declaration's text read again (after trimFields): its names, references, selectors and imports, as in
// its file (importNames).
func reread(text, file string, importNames map[string]bool) (decl, error) {
	var src strings.Builder
	src.WriteString("package p\n\nimport (\n")
	for n := range importNames {
		fmt.Fprintf(&src, "\t%s %q\n", n, "x/"+n)
	}
	src.WriteString(")\n\n" + text + "\n")
	ds, err := fileDecls(file, []byte(src.String()), nil)
	if err != nil || len(ds) != 1 {
		return decl{}, fmt.Errorf("%s: a cut declaration does not read back: %v", file, err)
	}
	ds[0].file = filepath.Base(file)
	return ds[0], nil
}

// trimFields is text (a declaration) with every named field of its struct types that keep refuses left out, with its
// doc and line comments, formatted; ok false when nothing is left out.
func trimFields(text string, keep func(typ, field string) bool) (string, bool) {
	src := "package p\n\n" + text + "\n"
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, parser.ParseComments)
	if err != nil || len(f.Decls) != 1 {
		return text, false
	}
	g, isGen := f.Decls[0].(*ast.GenDecl)
	if !isGen || g.Tok != token.TYPE {
		return text, false
	}
	type span struct{ from, to int }
	var cuts []span
	for _, spec := range g.Specs {
		ts := spec.(*ast.TypeSpec)
		st, ok := ts.Type.(*ast.StructType)
		if !ok || st.Fields == nil {
			continue
		}
		for _, fl := range st.Fields.List {
			if len(fl.Names) == 0 {
				continue // embedded: kept
			}
			wanted := false
			for _, n := range fl.Names {
				wanted = wanted || keep(ts.Name.Name, n.Name)
			}
			if wanted {
				continue
			}
			from, to := fl.Pos(), fl.End()
			if fl.Doc != nil {
				from = fl.Doc.Pos()
			}
			if fl.Comment != nil {
				to = fl.Comment.End()
			}
			a, b := fset.Position(from).Offset, fset.Position(to).Offset
			for a > 0 && (src[a-1] == '\t' || src[a-1] == ' ') {
				a--
			}
			if b < len(src) && src[b] == '\n' {
				b++
			}
			cuts = append(cuts, span{a, b})
		}
	}
	if len(cuts) == 0 {
		return text, false
	}
	var out strings.Builder
	at := 0
	for _, c := range cuts {
		out.WriteString(src[at:c.from])
		at = c.to
	}
	out.WriteString(src[at:])
	b, err := format.Source([]byte(out.String()))
	if err != nil {
		return text, false
	}
	return strings.TrimSpace(strings.TrimPrefix(string(b), "package p\n")), true
}

// write writes the kept declarations under dst, by source file.
func write(dst string, keep map[*decl]bool, infos []*fileInfo) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	total := 0
	external := map[string]bool{}
	for _, fi := range infos {
		var body []string
		used := map[string]bool{}
		for i := range fi.decls {
			d := &fi.decls[i]
			if !keep[d] {
				continue
			}
			body = append(body, d.text)
			for im := range d.imports {
				used[im] = true
			}
		}
		if len(body) == 0 {
			continue
		}
		var out bytes.Buffer
		pkg := fi.file.Name.Name
		if name := os.Getenv("PORT_PACKAGE"); name != "" {
			pkg = name // the copy's own name (proto's copy is hubapi)
		}
		fmt.Fprintf(&out, "package %s\n\n", pkg)
		var imps []string
		for _, imp := range fi.file.Imports {
			if used[importName(imp)] {
				s := imp.Path.Value
				if imp.Name != nil {
					s = imp.Name.Name + " " + s
				}
				imps = append(imps, "\t"+s)
				path, _ := strconv.Unquote(imp.Path.Value)
				if strings.Contains(path, ".") {
					external[path] = true
				}
			}
		}
		if len(imps) > 0 {
			fmt.Fprintf(&out, "import (\n%s\n)\n\n", strings.Join(imps, "\n"))
		}
		out.WriteString(strings.Join(body, "\n\n"))
		out.WriteString("\n")
		b, err := format.Source(out.Bytes())
		if err != nil {
			return fmt.Errorf("%s: %v", fi.path, err)
		}
		if err := os.WriteFile(filepath.Join(dst, filepath.Base(fi.path)), b, 0o644); err != nil {
			return err
		}
		total += bytes.Count(b, []byte("\n"))
		fmt.Fprintf(os.Stderr, "%s: %d declarations\n", filepath.Base(fi.path), len(body))
	}
	var ext []string
	for e := range external {
		ext = append(ext, e)
	}
	sort.Strings(ext)
	fmt.Fprintf(os.Stderr, "%d lines; imports outside the standard library: %s\n", total, strings.Join(ext, " "))
	return nil
}

// trimmedFrom checks that d is one of cands (the source's declarations of its key, in its file) with fields of its
// struct types left out and nothing else.
func trimmedFrom(cands []decl, d decl) error {
	keep := structFields(d.text)
	for _, c := range cands {
		if c.file != d.file {
			continue
		}
		t, _ := trimFields(c.text, func(typ, field string) bool { return keep[typ+"."+field] })
		if normalize(t) == normalize(d.text) {
			return nil
		}
		return fmt.Errorf("not the source's with fields left out:\n%s", firstDiff([]byte(normalize(t)), []byte(normalize(d.text))))
	}
	return fmt.Errorf("not in the source's %s", d.file)
}

// structFields are the fields of text's struct types, as Type.Field.
func structFields(text string) map[string]bool {
	out := map[string]bool{}
	f, err := parser.ParseFile(token.NewFileSet(), "", "package p\n\n"+text+"\n", 0)
	if err != nil {
		return out
	}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range g.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok {
				continue
			}
			if st, ok := ts.Type.(*ast.StructType); ok {
				for _, fl := range st.Fields.List {
					for _, n := range fl.Names {
						out[ts.Name.Name+"."+n.Name] = true
					}
				}
			}
		}
	}
	return out
}

// sameData says how many files dst has, each byte for byte the one under src (both a file, or both a directory).
func sameData(src, dst string) (int, error) {
	st, err := os.Stat(dst)
	if err != nil {
		return 0, err
	}
	if !st.IsDir() {
		a, err1 := os.ReadFile(src)
		b, err2 := os.ReadFile(dst)
		if err1 != nil || err2 != nil || !bytes.Equal(a, b) {
			return 0, fmt.Errorf("%s: not %s byte for byte (%v %v)", dst, src, err1, err2)
		}
		return 1, nil
	}
	n := 0
	var problems []string
	err = filepath.WalkDir(dst, func(path string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dst, path)
		if _, err := sameData(filepath.Join(src, rel), path); err != nil {
			problems = append(problems, err.Error())
		} else {
			n++
		}
		return nil
	})
	if err == nil && len(problems) > 0 {
		err = errors.New(strings.Join(problems, "\n"))
	}
	return n, err
}
