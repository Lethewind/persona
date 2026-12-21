package archguard

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const builtinDir = "internal/builtinext"

// The allowlist is reviewed with Core. New IDs may enter it, but start off.
// These six registrations shipped enabled before the admission rule.
func builtinDefaultOn(id string) bool {
	switch id {
	case "briefing", "github", "knowledge-history", "mail", "second-opinion", "web-publishing":
		return true
	}
	return false
}

func TestBuiltinStandardRegistrations(t *testing.T) {
	// Account for each existing nonstandard entry point once, including calls
	// inside the registry and the bridge from RegisterStandard to AddProgram.
	remaining := map[string]int{
		"internal/builtinext/standard.go AddProgram":                                           1,
		"internal/modules/all/voice.go builtinext.AddProgram":                                  1,
		"internal/modules/all/voice.go builtinext.ProvideVoice":                                1,
		"internal/modules/all/executionpools.go execpoolhost.Provide":                          1,
		"internal/modules/all/health.go healthhost.Provide":                                    1,
		"internal/modules/all/captures.go captureshost.Provide":                                1,
		"internal/modules/all/knowledge_history.go knowledgeuihost.Provide":                    1,
		"internal/modules/all/lark.go botport.Provide":                                         1,
		"internal/modules/all/lark.go cliport.Provide":                                         1,
		"internal/modules/all/lark.go larkhost.Provide":                                        1,
		"internal/modules/all/collab.go collabport.Provide":                                    1,
		"internal/modules/all/outbound_style.go outboundcomposeadapt.RegisterModeBridgeTarget": 1,
		"internal/modules/all/outbound_style.go outboundhook.RegisterAnnotationHints":          1,
		"internal/modules/all/proposal_brief.go outboundcomposeadapt.RegisterModeBridgeTarget": 1,
		"internal/modules/all/proposal_brief.go outboundhook.RegisterAnnotationHints":          1,
		"internal/modules/all/provide.go kernel.Provide":                                       1,
		"internal/modules/all/recording.go recordinghost.Provide":                              1,
		"internal/extmgr/standard_builtin.go addStandardBuiltin":                               1,
		"internal/extmgr/standard_builtin.go AddStandardBuiltin":                               1,
		"internal/extmgr/extensions.go AddBuiltinTranslated":                                   3,
		"internal/extmgr/imessage_extension.go AddBuiltinTranslated":                           1,
		"internal/extmgr/voice_extension.go AddBuiltinTranslated":                              2,
		"internal/extension/registry.go addBuiltin":                                            3,
	}
	for _, problem := range builtinStandardProblems(t, serverDir, serverGoFiles(t), readList(t, "builtin_standard.txt"), remaining) {
		t.Error(problem)
	}
	for key, count := range remaining {
		if count != 0 {
			t.Errorf("remove obsolete registration allowance for %s", key)
		}
	}
}

// Include references taken as function values. Checking only call expressions
// would miss an alias such as register := builtinext.AddProgram.
func builtinEntry(pkg string, f *ast.File, n, parent ast.Node) string {
	switch x := n.(type) {
	case *ast.SelectorExpr:
		name := x.Sel.Name
		switch name {
		case "AddBuiltin", "AddBuiltinTranslated", "AddStandardBuiltin", "addStandardBuiltin", "addBuiltin":
			return name
		}
		dir, _ := importedDir(f, exprName(x.X))
		if dir == builtinDir {
			if genericBuiltinext[name] != "" && name != "RegisterStandard" && name != "AddProgram" {
				return ""
			}
			switch name {
			case "Voice", "VoiceSources", "VoiceExtension":
				return ""
			}
			return "builtinext." + name
		}
		if pkg == modulesAll && (name == "AddProgram" || strings.HasPrefix(name, "Register") || strings.HasPrefix(name, "Provide")) {
			if _, literal := parent.(*ast.CompositeLit); !literal {
				return filepath.Base(dir) + "." + name
			}
		}
	case *ast.Ident:
		if pkg != builtinDir || (x.Name != "AddProgram" && x.Name != "RegisterStandard" && !strings.HasPrefix(x.Name, "Provide")) {
			return ""
		}
		switch p := parent.(type) {
		case *ast.SelectorExpr:
			return ""
		case *ast.FuncDecl:
			if p.Name == x && (genericBuiltinext[x.Name] == "func" || x.Name == "ProvideVoice") {
				return ""
			}
		}
		return x.Name
	}
	return ""
}

// Scan sources independently of the active build. Only the registration files
// are matched against tags, so a hidden second producer is always visible.
func builtinStandardProblems(t *testing.T, root string, files []goFile, allowed []string, remaining map[string]int) []string {
	problems := standardExtensionImportProblems(files)
	tree := newSourceTree(nil)
	seen := map[string]string{}
	for _, file := range files {
		if file.test || (file.pkg != builtinDir && file.pkg != modulesAll && !file.mentionsBuiltin &&
			!slices.Contains(file.imports, modulePath+builtinDir)) {
			continue
		}
		path := file.pkg + "/" + file.name
		f, err := parser.ParseFile(tree.fset, filepath.Join(root, path), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			importPath, _ := strconv.Unquote(imp.Path.Value)
			if importPath == modulePath+builtinDir && importLocalName(imp, importPath) == "." {
				problems = append(problems, path+": use a named builtinext import")
			}
		}
		ast.PreorderStack(f, nil, func(n ast.Node, stack []ast.Node) bool {
			if len(stack) < 2 {
				return true
			}
			parent := stack[len(stack)-1]
			name := builtinEntry(file.pkg, f, n, parent)
			if name == "" {
				return true
			}
			where := pos(tree.fset, n)
			fail := func(msg string) { problems = append(problems, where+": "+msg) }
			call, ok := parent.(*ast.CallExpr)
			if !ok || call.Fun != n {
				fail("use a direct registration call to " + name)
				return true
			}
			fn, _ := stack[1].(*ast.FuncDecl)
			if name != "builtinext.RegisterStandard" {
				if name == "builtinext.AddProgram" && (len(call.Args) != 4 || types.ExprString(call.Args[1]) != `"voice"`) {
					fail("only voice uses builtinext.AddProgram directly")
					return true
				}
				if name == "AddProgram" && (fn == nil || fn.Name.Name != "RegisterStandard") {
					fail("only RegisterStandard may call AddProgram inside builtinext")
					return true
				}
				key := path + " " + name
				if remaining[key] == 0 {
					fail("unregistered " + name + " entry point: use builtinext.RegisterStandard")
				} else {
					remaining[key]--
				}
				return true
			}
			// A direct call in init has file, function, block, statement and call as ancestors.
			_, statement := stack[len(stack)-2].(*ast.ExprStmt)
			if file.pkg != modulesAll || fn == nil || fn.Recv != nil || fn.Name.Name != "init" || len(stack) != 5 || !statement {
				fail("register standard extensions directly in an init in " + modulesAll)
				return true
			}
			id, err := standardRegistration(tree, f, call)
			if err != nil {
				fail(err.Error())
				return true
			}
			if !slices.Contains(allowed, id) {
				fail(id + " is absent from testdata/builtin_standard.txt: see docs/extensions/extensions.md, Extension admission")
			}
			if prev := seen[id]; prev != "" {
				fail(id + " already registered at " + prev)
			}
			seen[id] = where
			for _, tag := range []string{"", "persona_core_only", "persona_without_" + strings.ReplaceAll(id, "-", "_")} {
				ctx := build.Default
				if tag != "" {
					ctx.BuildTags = []string{tag}
				}
				if active, err := ctx.MatchFile(filepath.Join(root, file.pkg), file.name); err != nil || active != (tag == "") {
					fail(fmt.Sprintf("%s must be present by default and removable (tag %q, active %t, error %v)", id, tag, active, err))
				}
			}
			return true
		})
	}
	for i, id := range allowed {
		if seen[id] == "" || slices.Contains(allowed[:i], id) {
			problems = append(problems, "stale or duplicate testdata/builtin_standard.txt entry: "+id)
		}
	}
	return problems
}

func standardRegistration(tree *sourceTree, f *ast.File, call *ast.CallExpr) (string, error) {
	if len(call.Args) != 1 {
		return "", fmt.Errorf("expected one StandardExtension descriptor")
	}
	desc, ok := call.Args[0].(*ast.CompositeLit)
	if !ok {
		return "", fmt.Errorf("register a StandardExtension literal")
	}
	fields := map[string]ast.Expr{}
	for _, elem := range desc.Elts {
		if kv, ok := elem.(*ast.KeyValueExpr); ok {
			fields[exprName(kv.Key)] = kv.Value
		}
	}

	// The package clause can differ from the directory name (knowledge-history).
	dirs := map[string]string{}
	for _, imp := range f.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		dir, local := strings.CutPrefix(path, modulePath)
		if !local || !strings.HasPrefix(dir, "extensions/") {
			continue
		}
		pkg, err := tree.pkg(dir)
		if err != nil {
			return "", err
		}
		name := pkg.files[0].Name.Name
		if imp.Name != nil {
			name = imp.Name.Name
		}
		dirs[name] = dir
	}
	pkg, field, _ := strings.Cut(exprName(fields["Manifest"]), ".")
	dir := dirs[pkg]
	id := strings.TrimPrefix(dir, "extensions/")
	if id == "" || strings.Contains(id, "/") || field != "Manifest" {
		return "", fmt.Errorf("use Manifest from extensions/<id>")
	}
	run, field, _ := strings.Cut(exprName(fields["Run"]), ".")
	if !under(dirs[run], dir) || field != "Run" {
		return "", fmt.Errorf("%s: Run must come from %s", id, dir)
	}
	if locales := fields["Locales"]; locales != nil && exprName(locales) != pkg+".Locales" {
		return "", fmt.Errorf("%s: Locales must come from %s", id, dir)
	}
	raw, err := os.ReadFile(filepath.Join(serverDir, dir, "manifest.json"))
	if err != nil {
		return "", err
	}
	var manifest struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil || manifest.ID != id {
		return "", fmt.Errorf("%s/manifest.json must declare id %q, got %q", dir, id, manifest.ID)
	}
	ext, _ := tree.pkg(dir)
	for _, key := range []string{"Module", "Subcommand"} {
		var got string
		switch v := fields[key].(type) {
		case *ast.BasicLit:
			got, _ = strconv.Unquote(v.Value)
		case *ast.SelectorExpr:
			if exprName(v.X) == pkg {
				got = extensionConstant(tree, ext, v.Sel.Name)
			}
		}
		if got != id {
			return "", fmt.Errorf("%s must match %s/manifest.json id %q, got %q", key, dir, id, got)
		}
	}
	on := "false"
	if enabled := fields["EnabledByDefault"]; enabled != nil {
		on = exprName(enabled)
	}
	if on != strconv.FormatBool(builtinDefaultOn(id)) {
		return "", fmt.Errorf("%s: EnabledByDefault must be %t", id, builtinDefaultOn(id))
	}
	return id, nil
}

// A public ID may itself name an imported constant (imessage.ID = reader.ID).
func extensionConstant(tree *sourceTree, pkg *sourcePackage, name string) string {
	for _, f := range pkg.files {
		for _, d := range f.Decls {
			decl, ok := d.(*ast.GenDecl)
			if !ok || decl.Tok != token.CONST {
				continue
			}
			for _, spec := range decl.Specs {
				v := spec.(*ast.ValueSpec)
				for i, key := range v.Names {
					if key.Name == name && i < len(v.Values) {
						got, _ := tree.value(pkg, f, v.Values[i])
						return got
					}
				}
			}
		}
	}
	return ""
}

func TestBuiltinStandardPlanted(t *testing.T) {
	// Use a real extension and manifest with a small, independent composition root.
	const source = `//go:build !persona_core_only && !persona_without_cache_monitor

package all

import (
	ext "github.com/nwverse/persona/server/extensions/cache-monitor"
	be "github.com/nwverse/persona/server/internal/builtinext"
)

func init() {
	be.RegisterStandard(be.StandardExtension{
		Module: "cache-monitor", Subcommand: "cache-monitor", Manifest: ext.Manifest, Run: ext.Run,
	})
}
`
	const file = modulesAll + "/sample.go"
	listed := []string{"cache-monitor"}
	for _, tc := range []struct {
		name, path, body string
		allowed          []string
		want             string
	}{
		{"listed", file, source, listed, ""},
		{"unlisted", file, source, nil, "absent from testdata/builtin_standard.txt"},
		{"duplicate", file, source + source[strings.Index(source, "func init"):], listed, "already registered"},
		{"stale", file, source, []string{"cache-monitor", "missing"}, "stale or duplicate"},
		{"wrong module", file, strings.Replace(source, `Module: "cache-monitor"`, `Module: "other"`, 1), listed, "Module must match"},
		{"wrong runner", file, strings.Replace(source, "Run: ext.Run", "Run: other.Run", 1), listed, "Run must come from"},
		{"default on", file, strings.Replace(source, "Run: ext.Run,", "Run: ext.Run, EnabledByDefault: true,", 1), listed, "EnabledByDefault must be false"},
		{"core only", file, strings.Replace(source, "!persona_core_only", "persona_core_only", 1), listed, "must be present by default"},
		{"outside root", "internal/other/extra_windows.go", source, listed, "directly in an init"},
		{"tagged program", modulesAll + "/extra_windows.go", `//go:build persona_core_only

package all
import b "github.com/nwverse/persona/server/internal/builtinext"
func init() { b.AddProgram("extra", "extra", "", nil) }`, nil, "only voice"},
		{"new entry", file, strings.Replace(source, "RegisterStandard", "Install", 1), nil, "unregistered builtinext.Install"},
		{"provider", file, strings.Replace(source, "RegisterStandard", "ProvideExtra", 1), nil, "unregistered builtinext.ProvideExtra"},
		{"function value", file, strings.Replace(source, "be.RegisterStandard(", "add := be.RegisterStandard; add(", 1), nil, "direct registration call"},
		{"registry", "internal/other/extra.go", "package other\nfunc init() { reg.AddStandardBuiltin(m, true, nil) }", nil, "unregistered AddStandardBuiltin"},
		{"extra legacy provider", modulesAll + "/voice.go", `package all
import be "github.com/nwverse/persona/server/internal/builtinext"
func init() {
	be.ProvideVoice("voice", be.Voice{})
	be.ProvideVoice("extra", be.Voice{})
}`, nil, "unregistered builtinext.ProvideVoice"},
		{"test import", "extensions/sample/nested/extra_test.go", `package nested
import _ "github.com/nwverse/persona/server/internal/hub"`, nil, "extra_test.go imports " + modulePath + "internal/hub"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, tc.path)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tc.body), 0o644); err != nil {
				t.Fatal(err)
			}
			legacy := map[string]int{modulesAll + "/voice.go builtinext.ProvideVoice": 1}
			got := builtinStandardProblems(t, root, scanGoFiles(t, root), tc.allowed, legacy)
			if tc.want == "" && len(got) > 0 || !strings.Contains(strings.Join(got, "\n"), tc.want) {
				t.Fatalf("problems %q, want %q", got, tc.want)
			}
		})
	}
}
