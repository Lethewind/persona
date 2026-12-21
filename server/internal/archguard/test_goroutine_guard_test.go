package archguard

import (
	"bytes"
	_ "embed"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

//go:embed testdata/test_goroutine_join_exemptions_baseline.txt
var testGoroutineJoinExemptionsBaseline string

func parseGoroutineJoinExemptions(raw string) (map[string]int, error) {
	out := map[string]int{}
	for lineNo, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if _, dup := out[trimmed]; dup {
			return nil, fmt.Errorf(
				"duplicate exemption entry %q at line %d in server/internal/archguard/testdata/test_goroutine_join_exemptions_baseline.txt",
				trimmed, lineNo+1,
			)
		}
		out[trimmed] = 1
	}
	return out, nil
}

// TestTestGoroutinesAreJoined guards against test goroutines calling t.Error/t.Fatal/t.Fail/t.Log/t.Skip
// without synchronizing with the enclosing test (via WaitGroup.Wait, channel receive, defer, t.Cleanup,
// testing/synctest.Test, a caller-owned parameter/receiver handle, a same-file helper wait method, returning
// the synchronization handle, or a registry-backed `// test-goroutine-join: <reason>` exemption listed in
// testdata/test_goroutine_join_exemptions_baseline.txt). An unjoined goroutine that reports after its test
// returns panics the whole test binary ("Fail/Log in goroutine after Test... has completed") and hides every
// later test.
func TestTestGoroutinesAreJoined(t *testing.T) {
	serverRoot := filepath.Join("..", "..")
	exemptions, err := parseGoroutineJoinExemptions(testGoroutineJoinExemptionsBaseline)
	if err != nil {
		t.Fatalf("Violated: RULE test-goroutine-join %v", err)
	}
	var violations []string
	err = filepath.WalkDir(serverRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if name == "testdata" || name == "vendor" || (name != "." && name != ".." && strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		// Fast path: skip parsing test files that launch no goroutines at all.
		if !bytes.Contains(src, []byte("go func")) && !bytes.Contains(src, []byte("\tgo ")) && !bytes.Contains(src, []byte(" go ")) {
			return nil
		}
		rel, err := filepath.Rel(serverRoot, path)
		if err != nil {
			return err
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, src, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		violations = append(violations, unjoinedTestGoroutinesWithExemptions(fset, file, filepath.ToSlash(rel), exemptions)...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for key, unused := range exemptions {
		if unused > 0 {
			violations = append(violations, fmt.Sprintf(
				"Violated: RULE test-goroutine-join stale exemption %s (%d unused) in server/internal/archguard/testdata/test_goroutine_join_exemptions_baseline.txt. Fix: Drop unused entries so the baseline only shrinks.",
				key, unused,
			))
		}
	}
	sort.Strings(violations)
	for _, v := range violations {
		t.Error(v)
	}
}

var testGoroutineReportMethods = map[string]bool{
	"Error":   true,
	"Errorf":  true,
	"Fatal":   true,
	"Fatalf":  true,
	"Fail":    true,
	"FailNow": true,
	"Log":     true,
	"Logf":    true,
	"Skip":    true,
	"Skipf":   true,
	"SkipNow": true,
}

type synctestImport struct {
	aliases map[string]bool
	dot     bool
}

func parseSynctestImport(file *ast.File) synctestImport {
	res := synctestImport{aliases: map[string]bool{}}
	for _, imp := range file.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil || path != "testing/synctest" {
			continue
		}
		if imp.Name == nil {
			res.aliases["synctest"] = true
		} else if imp.Name.Name == "." {
			res.dot = true
		} else if imp.Name.Name != "_" {
			res.aliases[imp.Name.Name] = true
		}
	}
	return res
}

type methodFieldWaits struct {
	waitGroups map[string]bool
	channels   map[string]bool
}

type fileMethodWaits struct {
	byType     map[string]map[string]methodFieldWaits
	methodDefs map[string]map[string]bool
}

type fileFuncReturnTypes struct {
	funcs   map[string][]string
	methods map[string]map[string][]string
}

func typeExprName(expr ast.Expr) string {
	for {
		switch e := expr.(type) {
		case *ast.StarExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		case *ast.ParenExpr:
			expr = e.X
		case *ast.Ident:
			return e.Name
		default:
			return ""
		}
	}
}

func calleeFuncName(expr ast.Expr) string {
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		case *ast.Ident:
			return e.Name
		default:
			return ""
		}
	}
}

func collectFileFuncReturnTypes(file *ast.File) fileFuncReturnTypes {
	fr := fileFuncReturnTypes{
		funcs:   map[string][]string{},
		methods: map[string]map[string][]string{},
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Type.Results == nil || len(fn.Type.Results.List) == 0 {
			continue
		}
		var rets []string
		for _, res := range fn.Type.Results.List {
			tName := typeExprName(res.Type)
			count := len(res.Names)
			if count == 0 {
				count = 1
			}
			for i := 0; i < count; i++ {
				rets = append(rets, tName)
			}
		}
		if fn.Recv == nil || len(fn.Recv.List) == 0 {
			fr.funcs[fn.Name.Name] = rets
			continue
		}
		recvType := typeExprName(fn.Recv.List[0].Type)
		if recvType == "" {
			continue
		}
		if fr.methods[recvType] == nil {
			fr.methods[recvType] = map[string][]string{}
		}
		fr.methods[recvType][fn.Name.Name] = rets
	}
	return fr
}

func valueExprTypes(expr ast.Expr, varTypes map[string]string, funcRets fileFuncReturnTypes) []string {
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
		case *ast.UnaryExpr:
			if e.Op == token.AND {
				expr = e.X
			} else {
				return nil
			}
		case *ast.CompositeLit:
			if tName := typeExprName(e.Type); tName != "" {
				return []string{tName}
			}
			return nil
		case *ast.Ident:
			if tName, ok := varTypes[e.Name]; ok && tName != "" {
				return []string{tName}
			}
			return nil
		case *ast.CallExpr:
			if id, ok := e.Fun.(*ast.Ident); ok && id.Name == "new" && len(e.Args) == 1 {
				if tName := typeExprName(e.Args[0]); tName != "" {
					return []string{tName}
				}
				return nil
			}
			if name := calleeFuncName(e.Fun); name != "" {
				if rets, ok := funcRets.funcs[name]; ok {
					return rets
				}
				return nil
			}
			if sel, ok := e.Fun.(*ast.SelectorExpr); ok {
				if recvKey := exprKey(sel.X); recvKey != "" {
					if recvType, ok := varTypes[recvKey]; ok {
						if rets, ok := funcRets.methods[recvType][sel.Sel.Name]; ok {
							return rets
						}
					}
				}
			}
			return nil
		default:
			return nil
		}
	}
}

func fieldTypes(fields *ast.FieldList) map[string]string {
	out := map[string]string{}
	if fields == nil {
		return out
	}
	for _, f := range fields.List {
		tName := typeExprName(f.Type)
		if tName == "" {
			continue
		}
		for _, n := range f.Names {
			if n.Name != "" && n.Name != "_" {
				out[n.Name] = tName
			}
		}
	}
	return out
}

func collectLocalVarTypes(body *ast.BlockStmt, base map[string]string, funcRets fileFuncReturnTypes) map[string]string {
	out := make(map[string]string, len(base))
	for k, v := range base {
		out[k] = v
	}
	if body == nil {
		return out
	}
	ast.Inspect(body, func(n ast.Node) bool {
		if _, isGo := n.(*ast.GoStmt); isGo {
			return false
		}
		switch node := n.(type) {
		case *ast.AssignStmt:
			if len(node.Rhs) == 1 && len(node.Lhs) > 1 {
				rets := valueExprTypes(node.Rhs[0], out, funcRets)
				for i, lhs := range node.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" && i < len(rets) && rets[i] != "" {
						out[id.Name] = rets[i]
					}
				}
			} else if len(node.Lhs) == len(node.Rhs) {
				for i, lhs := range node.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
						if rets := valueExprTypes(node.Rhs[i], out, funcRets); len(rets) == 1 && rets[0] != "" {
							out[id.Name] = rets[0]
						}
					}
				}
			}
		case *ast.ValueSpec:
			tName := typeExprName(node.Type)
			if tName == "" && len(node.Values) == 1 && len(node.Names) > 1 {
				rets := valueExprTypes(node.Values[0], out, funcRets)
				for i, id := range node.Names {
					if id.Name != "_" && i < len(rets) && rets[i] != "" {
						out[id.Name] = rets[i]
					}
				}
				break
			}
			for i, id := range node.Names {
				if id.Name == "_" {
					continue
				}
				resolved := tName
				if resolved == "" && i < len(node.Values) {
					if rets := valueExprTypes(node.Values[i], out, funcRets); len(rets) == 1 {
						resolved = rets[0]
					}
				}
				if resolved != "" {
					out[id.Name] = resolved
				}
			}
		}
		return true
	})
	return out
}

func collectFileMethodWaits(file *ast.File, funcRets fileFuncReturnTypes) fileMethodWaits {
	fm := fileMethodWaits{
		byType:     map[string]map[string]methodFieldWaits{},
		methodDefs: map[string]map[string]bool{},
	}
	// First record every receiver type that declares each method name so cross-type collisions stay unambiguous.
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || len(fn.Recv.List) == 0 {
			continue
		}
		recvType := typeExprName(fn.Recv.List[0].Type)
		if recvType == "" {
			continue
		}
		if fm.methodDefs[fn.Name.Name] == nil {
			fm.methodDefs[fn.Name.Name] = map[string]bool{}
		}
		fm.methodDefs[fn.Name.Name][recvType] = true
	}
	// Two passes resolve one hop of helper-method delegation (e.g., close() calling wait()).
	for pass := 0; pass < 2; pass++ {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Body == nil || len(fn.Recv.List) == 0 {
				continue
			}
			recvType := typeExprName(fn.Recv.List[0].Type)
			recvNames := paramNames(fn.Recv)
			if recvType == "" || len(recvNames) == 0 {
				continue
			}
			varTypes := collectLocalVarTypes(fn.Body, fieldTypes(fn.Recv), funcRets)
			w := collectWaitHandles(fn.Body, fm, varTypes, funcRets)
			if fm.byType[recvType] == nil {
				fm.byType[recvType] = map[string]methodFieldWaits{}
			}
			mw, exists := fm.byType[recvType][fn.Name.Name]
			if !exists {
				mw = methodFieldWaits{
					waitGroups: map[string]bool{},
					channels:   map[string]bool{},
				}
			}
			for _, recv := range recvNames {
				if recv == "" || recv == "_" {
					continue
				}
				prefix := recv + "."
				for k := range w.waitGroups {
					if strings.HasPrefix(k, prefix) {
						mw.waitGroups[strings.TrimPrefix(k, prefix)] = true
					}
				}
				for k := range w.channels {
					if strings.HasPrefix(k, prefix) {
						mw.channels[strings.TrimPrefix(k, prefix)] = true
					}
				}
				for k := range w.escaped {
					if strings.HasPrefix(k, prefix) {
						field := strings.TrimPrefix(k, prefix)
						mw.waitGroups[field] = true
						mw.channels[field] = true
					}
				}
			}
			if len(mw.waitGroups) > 0 || len(mw.channels) > 0 {
				fm.byType[recvType][fn.Name.Name] = mw
			}
		}
	}
	return fm
}

func unjoinedTestGoroutines(fset *token.FileSet, file *ast.File, relPath string) []string {
	exemptions, err := parseGoroutineJoinExemptions(testGoroutineJoinExemptionsBaseline)
	if err != nil {
		return []string{fmt.Sprintf("Violated: RULE test-goroutine-join %v", err)}
	}
	return unjoinedTestGoroutinesWithExemptions(fset, file, relPath, exemptions)
}

func unjoinedTestGoroutinesWithExemptions(fset *token.FileSet, file *ast.File, relPath string, exemptions map[string]int) []string {
	var out []string
	st := parseSynctestImport(file)
	funcRets := collectFileFuncReturnTypes(file)
	methodWaits := collectFileMethodWaits(file, funcRets)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		tVars := testingParamNames(fn.Type.Params)
		if len(tVars) == 0 {
			continue
		}
		callerHandles := map[string]bool{}
		for _, name := range paramNames(fn.Type.Params) {
			if name != "" && name != "_" && !tVars[name] {
				callerHandles[name] = true
			}
		}
		for _, name := range paramNames(fn.Recv) {
			if name != "" && name != "_" {
				callerHandles[name] = true
			}
		}
		baseVarTypes := fieldTypes(fn.Type.Params)
		for k, v := range fieldTypes(fn.Recv) {
			baseVarTypes[k] = v
		}
		funcKey := relPath + ":" + fn.Name.Name
		if fn.Recv != nil && len(fn.Recv.List) > 0 {
			if recvType := typeExprName(fn.Recv.List[0].Type); recvType != "" {
				funcKey = relPath + ":(" + recvType + ")." + fn.Name.Name
			}
		}
		inspectEnclosingFunc(fset, file.Comments, relPath, funcKey, fn.Body, tVars, callerHandles, baseVarTypes, funcRets, st, methodWaits, exemptions, &out)
	}
	return out
}

func testingParamNames(fields *ast.FieldList) map[string]bool {
	out := map[string]bool{}
	if fields == nil {
		return out
	}
	for _, field := range fields.List {
		if !isTestingType(field.Type) {
			continue
		}
		for _, name := range field.Names {
			if name.Name != "" && name.Name != "_" {
				out[name.Name] = true
			}
		}
	}
	return out
}

func isTestingType(expr ast.Expr) bool {
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Name != "testing" {
		return false
	}
	switch sel.Sel.Name {
	case "T", "B", "F", "TB":
		return true
	default:
		return false
	}
}

// isSynctestCall reports whether call is synctest.Test(...) or synctest.Run(...) from "testing/synctest",
// whose bubble runtime enforces that every goroutine started inside it exits before returning.
func isSynctestCall(call *ast.CallExpr, st synctestImport) bool {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		pkg, ok := fun.X.(*ast.Ident)
		return ok && st.aliases[pkg.Name] && (fun.Sel.Name == "Test" || fun.Sel.Name == "Run")
	case *ast.Ident:
		return st.dot && (fun.Name == "Test" || fun.Name == "Run")
	}
	return false
}

func isNonTrivialExemptionReason(reason string) bool {
	trimmed := strings.TrimSpace(reason)
	if len(trimmed) < 12 {
		return false
	}
	fields := strings.Fields(trimmed)
	if len(fields) < 2 {
		return false
	}
	lower := strings.ToLower(trimmed)
	for _, placeholder := range []string{"todo", "fixme", "hack", "wip", "temp", "xxx", "tbd", "none", "n/a"} {
		if lower == placeholder || strings.HasPrefix(lower, placeholder+" ") || strings.HasPrefix(lower, placeholder+":") {
			return false
		}
	}
	alphaWords := 0
	for _, w := range fields {
		letters := 0
		for _, r := range w {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				letters++
			}
		}
		if letters >= 2 {
			alphaWords++
		}
	}
	return alphaWords >= 2
}

func hasValidExemptionDirective(commentText string) bool {
	if strings.ContainsAny(commentText, "\r\n") {
		return false
	}
	text := strings.TrimSpace(commentText)
	if strings.HasPrefix(text, "//") {
		text = strings.TrimSpace(strings.TrimPrefix(text, "//"))
	} else if strings.HasPrefix(text, "/*") && strings.HasSuffix(text, "*/") {
		text = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(text, "/*"), "*/"))
	} else {
		return false
	}
	const prefix = "test-goroutine-join:"
	if !strings.HasPrefix(text, prefix) {
		return false
	}
	return isNonTrivialExemptionReason(strings.TrimPrefix(text, prefix))
}

func hasGoroutineJoinExemption(fset *token.FileSet, comments []*ast.CommentGroup, goLine int) bool {
	for _, group := range comments {
		if group == nil || len(group.List) == 0 {
			continue
		}
		for _, c := range group.List {
			startLine := fset.Position(c.Pos()).Line
			endLine := fset.Position(c.End()).Line
			if startLine == endLine && (startLine == goLine-1 || startLine == goLine) && hasValidExemptionDirective(c.Text) {
				return true
			}
		}
	}
	return false
}

// inspectEnclosingFunc checks every go statement inside body (and nested closures that do not shadow t)
// against the synchronization signals present in body and its enclosing scopes.
func inspectEnclosingFunc(
	fset *token.FileSet,
	comments []*ast.CommentGroup,
	relPath string,
	funcKey string,
	body *ast.BlockStmt,
	tVars map[string]bool,
	callerHandles map[string]bool,
	baseVarTypes map[string]string,
	funcRets fileFuncReturnTypes,
	st synctestImport,
	methodWaits fileMethodWaits,
	exemptions map[string]int,
	out *[]string,
) {
	rootVarTypes := collectLocalVarTypes(body, baseVarTypes, funcRets)
	waits := collectWaitHandles(body, methodWaits, rootVarTypes, funcRets)
	var walk func(n ast.Node, scopeTVars map[string]bool, scopeCallerHandles map[string]bool, scopeVarTypes map[string]string, enclosingWaits waitHandles)
	walk = func(n ast.Node, scopeTVars map[string]bool, scopeCallerHandles map[string]bool, scopeVarTypes map[string]string, enclosingWaits waitHandles) {
		if n == nil {
			return
		}
		switch node := n.(type) {
		case *ast.CallExpr:
			if isSynctestCall(node, st) {
				// synctest.Test / synctest.Run requires all bubble goroutines to exit before returning.
				return
			}
		case *ast.FuncLit:
			childTVars := copyStringSet(scopeTVars)
			childCallerHandles := copyStringSet(scopeCallerHandles)
			litTVars := testingParamNames(node.Type.Params)
			for _, name := range paramNames(node.Type.Params) {
				delete(childTVars, name)
				if name != "" && name != "_" && !litTVars[name] {
					childCallerHandles[name] = true
				}
			}
			for name := range litTVars {
				childTVars[name] = true
				delete(childCallerHandles, name)
			}
			childBaseTypes := make(map[string]string, len(scopeVarTypes))
			for k, v := range scopeVarTypes {
				childBaseTypes[k] = v
			}
			for k, v := range fieldTypes(node.Type.Params) {
				childBaseTypes[k] = v
			}
			childVarTypes := collectLocalVarTypes(node.Body, childBaseTypes, funcRets)
			childWaits := mergeWaitHandles(enclosingWaits, collectWaitHandles(node.Body, methodWaits, childVarTypes, funcRets))
			for _, stmt := range node.Body.List {
				walk(stmt, childTVars, childCallerHandles, childVarTypes, childWaits)
			}
			return
		case *ast.GoStmt:
			lit, ok := node.Call.Fun.(*ast.FuncLit)
			if !ok || lit.Body == nil {
				return
			}
			goroutineTVars := copyStringSet(scopeTVars)
			for _, name := range paramNames(lit.Type.Params) {
				delete(goroutineTVars, name)
			}
			for name := range testingParamNames(lit.Type.Params) {
				goroutineTVars[name] = true
			}
			methods := calledTestMethods(lit.Body, goroutineTVars)
			if len(methods) == 0 {
				return
			}
			signals := collectGoroutineSignals(lit.Body)
			if signals.joinedBy(enclosingWaits, scopeCallerHandles) {
				return
			}
			pos := fset.Position(node.Pos())
			if hasGoroutineJoinExemption(fset, comments, pos.Line) {
				if exemptions != nil && exemptions[funcKey] > 0 {
					exemptions[funcKey]--
					return
				}
				*out = append(*out, fmt.Sprintf(
					"Violated: RULE test-goroutine-join %s:%d has an unregistered // test-goroutine-join: exemption for an unjoined goroutine calling %s. "+
						"Fix: Join the goroutine via t.Cleanup (or testkit.Go / wg.Wait / done channel) before the test returns, "+
						"or register %s in server/internal/archguard/testdata/test_goroutine_join_exemptions_baseline.txt for review.",
					relPath, pos.Line, strings.Join(methods, ", "), funcKey,
				))
				return
			}
			*out = append(*out, fmt.Sprintf(
				"Violated: RULE test-goroutine-join %s:%d launches an unjoined goroutine calling %s. "+
					"Fix: Join the goroutine via t.Cleanup (or testkit.Go / wg.Wait / done channel) before the test returns, "+
					"or send errors to a channel checked on the test goroutine.",
				relPath, pos.Line, strings.Join(methods, ", "),
			))
			return
		}
		ast.Inspect(n, func(child ast.Node) bool {
			if child == nil || child == n {
				return true
			}
			switch c := child.(type) {
			case *ast.CallExpr:
				if isSynctestCall(c, st) {
					return false
				}
			case *ast.FuncLit, *ast.GoStmt:
				walk(child, scopeTVars, scopeCallerHandles, scopeVarTypes, enclosingWaits)
				return false
			}
			return true
		})
	}
	for _, stmt := range body.List {
		walk(stmt, tVars, callerHandles, rootVarTypes, waits)
	}
}

func paramNames(fields *ast.FieldList) []string {
	if fields == nil {
		return nil
	}
	var names []string
	for _, f := range fields.List {
		for _, n := range f.Names {
			names = append(names, n.Name)
		}
	}
	return names
}

func copyStringSet(in map[string]bool) map[string]bool {
	out := make(map[string]bool, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func rootIdent(key string) string {
	if idx := strings.IndexByte(key, '.'); idx >= 0 {
		return key[:idx]
	}
	return key
}

func calledTestMethods(body *ast.BlockStmt, tVars map[string]bool) []string {
	found := map[string]bool{}
	var walk func(n ast.Node, active map[string]bool)
	walk = func(n ast.Node, active map[string]bool) {
		if n == nil || len(active) == 0 {
			return
		}
		switch node := n.(type) {
		case *ast.BlockStmt:
			local := copyStringSet(active)
			for _, stmt := range node.List {
				if assign, ok := stmt.(*ast.AssignStmt); ok && assign.Tok == token.DEFINE {
					for _, lhs := range assign.Lhs {
						if id, ok := lhs.(*ast.Ident); ok {
							delete(local, id.Name)
						}
					}
				}
				walk(stmt, local)
			}
			return
		case *ast.FuncLit:
			local := copyStringSet(active)
			for _, name := range paramNames(node.Type.Params) {
				delete(local, name)
			}
			for name := range testingParamNames(node.Type.Params) {
				local[name] = true
			}
			walk(node.Body, local)
			return
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok && active[id.Name] && testGoroutineReportMethods[sel.Sel.Name] {
					found[id.Name+"."+sel.Sel.Name] = true
				}
			}
		}
		ast.Inspect(n, func(child ast.Node) bool {
			if child == nil || child == n {
				return true
			}
			switch child.(type) {
			case *ast.BlockStmt, *ast.FuncLit, *ast.CallExpr:
				walk(child, active)
				return false
			}
			return true
		})
	}
	walk(body, tVars)
	out := make([]string, 0, len(found))
	for k := range found {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

type goroutineSignals struct {
	waitGroups map[string]bool
	channels   map[string]bool
}

func (s goroutineSignals) joinedBy(w waitHandles, callerHandles map[string]bool) bool {
	for wg := range s.waitGroups {
		if w.waitGroups[wg] || w.escaped[wg] || callerHandles[wg] || callerHandles[rootIdent(wg)] {
			return true
		}
	}
	for ch := range s.channels {
		if w.channels[ch] || w.escaped[ch] || callerHandles[ch] || callerHandles[rootIdent(ch)] {
			return true
		}
	}
	return false
}

func collectGoroutineSignals(body *ast.BlockStmt) goroutineSignals {
	sig := goroutineSignals{
		waitGroups: map[string]bool{},
		channels:   map[string]bool{},
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Done" && len(node.Args) == 0 {
				if key := exprKey(sel.X); key != "" {
					sig.waitGroups[key] = true
				}
			}
			if id, ok := node.Fun.(*ast.Ident); ok && id.Name == "close" && len(node.Args) == 1 {
				if key := exprKey(node.Args[0]); key != "" {
					sig.channels[key] = true
				}
			}
		case *ast.SendStmt:
			if key := exprKey(node.Chan); key != "" {
				sig.channels[key] = true
			}
		}
		return true
	})
	return sig
}

type waitHandles struct {
	waitGroups map[string]bool
	channels   map[string]bool
	escaped    map[string]bool
}

func mergeWaitHandles(a, b waitHandles) waitHandles {
	out := waitHandles{
		waitGroups: copyStringSet(a.waitGroups),
		channels:   copyStringSet(a.channels),
		escaped:    copyStringSet(a.escaped),
	}
	for k := range b.waitGroups {
		out.waitGroups[k] = true
	}
	for k := range b.channels {
		out.channels[k] = true
	}
	for k := range b.escaped {
		out.escaped[k] = true
	}
	return out
}

func applyMethodWaits(w *waitHandles, sel *ast.SelectorExpr, methodWaits fileMethodWaits, varTypes map[string]string) {
	if len(methodWaits.byType) == 0 {
		return
	}
	recvKey := exprKey(sel.X)
	if recvKey == "" {
		return
	}
	methodName := sel.Sel.Name
	var recvType string
	if tName, ok := varTypes[recvKey]; ok {
		recvType = tName
	} else if defs := methodWaits.methodDefs[methodName]; len(defs) == 1 {
		for onlyType := range defs {
			recvType = onlyType
		}
	} else {
		return
	}
	mw, ok := methodWaits.byType[recvType][methodName]
	if !ok {
		return
	}
	for field := range mw.waitGroups {
		w.waitGroups[recvKey+"."+field] = true
	}
	for field := range mw.channels {
		w.channels[recvKey+"."+field] = true
	}
}

// collectWaitHandles finds synchronization handles awaited, received from, passed to t.Cleanup,
// joined via a same-file helper method, or returned outside any go statement in body. Also resolves
// the standard Go pattern `go func() { wg.Wait(); close(done) }()` when `done` is awaited in body.
func collectWaitHandles(body *ast.BlockStmt, methodWaits fileMethodWaits, varTypes map[string]string, funcRets fileFuncReturnTypes) waitHandles {
	w := waitHandles{
		waitGroups: map[string]bool{},
		channels:   map[string]bool{},
		escaped:    map[string]bool{},
	}
	if body == nil {
		return w
	}
	type bridgedWG struct {
		wg string
		ch string
	}
	var bridges []bridgedWG

	ast.Inspect(body, func(n ast.Node) bool {
		if goStmt, isGo := n.(*ast.GoStmt); isGo {
			if lit, ok := goStmt.Call.Fun.(*ast.FuncLit); ok && lit.Body != nil {
				// Recognize `go func() { wg.Wait(); close(done) }()` bridging a WaitGroup to a channel.
				var waitedWGs, closedChs []string
				ast.Inspect(lit.Body, func(gn ast.Node) bool {
					if call, ok := gn.(*ast.CallExpr); ok {
						if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Wait" && len(call.Args) == 0 {
							if key := exprKey(sel.X); key != "" {
								waitedWGs = append(waitedWGs, key)
							}
						}
						if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "close" && len(call.Args) == 1 {
							if key := exprKey(call.Args[0]); key != "" {
								closedChs = append(closedChs, key)
							}
						}
					}
					return true
				})
				for _, wg := range waitedWGs {
					for _, ch := range closedChs {
						bridges = append(bridges, bridgedWG{wg: wg, ch: ch})
					}
				}
			}
			return false
		}
		switch node := n.(type) {
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
				if sel.Sel.Name == "Wait" && len(node.Args) == 0 {
					if key := exprKey(sel.X); key != "" {
						w.waitGroups[key] = true
					}
				}
				applyMethodWaits(&w, sel, methodWaits, varTypes)
				if sel.Sel.Name == "Cleanup" && len(node.Args) == 1 {
					// t.Cleanup(wg.Wait) or t.Cleanup(s.wait)
					if argSel, ok := node.Args[0].(*ast.SelectorExpr); ok {
						if argSel.Sel.Name == "Wait" {
							if key := exprKey(argSel.X); key != "" {
								w.waitGroups[key] = true
							}
						}
						applyMethodWaits(&w, argSel, methodWaits, varTypes)
					}
				}
			}
			// A helper call outside the goroutine receiving a channel or waitgroup (e.g. awaitDone(t, done)).
			for _, arg := range node.Args {
				if key := exprKey(arg); key != "" {
					if _, isCall := arg.(*ast.CallExpr); !isCall {
						w.escaped[key] = true
					}
				}
			}
		case *ast.UnaryExpr:
			if node.Op == token.ARROW {
				if key := exprKey(node.X); key != "" {
					w.channels[key] = true
				}
			}
		case *ast.RangeStmt:
			if key := exprKey(node.X); key != "" {
				w.channels[key] = true
			}
		case *ast.ReturnStmt:
			for _, res := range node.Results {
				if key := exprKey(res); key != "" {
					w.escaped[key] = true
				}
				// Returning a closure that waits on wg/ch (e.g., return func() { <-done }).
				if lit, ok := res.(*ast.FuncLit); ok {
					sub := collectWaitHandles(lit.Body, methodWaits, collectLocalVarTypes(lit.Body, varTypes, funcRets), funcRets)
					w = mergeWaitHandles(w, sub)
				}
			}
		}
		return true
	})

	for _, b := range bridges {
		if w.channels[b.ch] || w.escaped[b.ch] {
			w.waitGroups[b.wg] = true
		}
	}
	return w
}

func exprKey(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		base := exprKey(e.X)
		if base == "" {
			return ""
		}
		return base + "." + e.Sel.Name
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return exprKey(e.X)
		}
	case *ast.IndexExpr:
		return exprKey(e.X)
	case *ast.ParenExpr:
		return exprKey(e.X)
	}
	return ""
}

func TestTestGoroutinesAreJoinedPlanted(t *testing.T) {
	cases := []struct {
		name       string
		src        string
		exemptions map[string]int
		wantCount  int
	}{
		{
			name: "pre_35665_answerPhoneSettingsCard_unjoined",
			src: `package assistant
import "testing"
func answerPhoneSettingsCard(t *testing.T, s int, allow bool) {
	t.Helper()
	go func() {
		if allow {
			t.Error("missing phone confirmation card")
			return
		}
		t.Errorf("answer failed: %v", s)
	}()
}
`,
			wantCount: 1,
		},
		{
			name: "post_35665_answerPhoneSettingsCard_tCleanup_channel",
			src: `package assistant
import "testing"
func answerPhoneSettingsCard(t *testing.T, s int, allow bool) {
	t.Helper()
	answered := make(chan error, 1)
	t.Cleanup(func() {
		if err := <-answered; err != nil {
			t.Errorf("answer = %v", err)
		}
	})
	go func() {
		answered <- nil
	}()
}
`,
			wantCount: 0,
		},
		{
			name: "tCleanup_joined_done_channel",
			src: `package sample
import "testing"
func TestJoinedCleanup(t *testing.T) {
	done := make(chan struct{})
	t.Cleanup(func() { <-done })
	go func() {
		defer close(done)
		t.Log("safe while t.Cleanup waits")
	}()
}
`,
			wantCount: 0,
		},
		{
			name: "tCleanup_joined_waitgroup",
			src: `package sample
import (
	"sync"
	"testing"
)
func TestJoinedWG(t *testing.T) {
	var wg sync.WaitGroup
	wg.Add(1)
	t.Cleanup(wg.Wait)
	go func() {
		defer wg.Done()
		t.Error("safe while wg.Wait runs in cleanup")
	}()
}
`,
			wantCount: 0,
		},
		{
			name: "bridged_waitgroup_to_done_channel",
			src: `package sample
import (
	"sync"
	"testing"
)
func TestBridgedWG(t *testing.T) {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		t.Errorf("ok")
	}()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	<-done
}
`,
			wantCount: 0,
		},
		{
			name: "synctest_bubble_joins_goroutines",
			src: `package sample
import (
	"testing"
	"testing/synctest"
)
func TestSynctest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		go func() {
			t.Errorf("ok inside synctest")
		}()
		synctest.Wait()
	})
}
`,
			wantCount: 0,
		},
		{
			name: "synctest_imported_under_alias",
			src: `package sample
import (
	"testing"
	st "testing/synctest"
)
func TestSynctestAlias(t *testing.T) {
	st.Test(t, func(t *testing.T) {
		go func() {
			t.Log("x")
		}()
		st.Wait()
	})
}
`,
			wantCount: 0,
		},
		{
			name: "receive_inside_helper_method",
			src: `package sample
import "testing"
type harness struct{ results chan int }
func (h *harness) await() int { return <-h.results }
func TestX(t *testing.T) {
	h := &harness{results: make(chan int)}
	go func() { t.Log("computing"); h.results <- 1 }()
	if h.await() != 1 { t.Fatal("bad") }
}
`,
			wantCount: 0,
		},
		{
			name: "waitgroup_param_waited_by_caller",
			src: `package sample
import (
	"sync"
	"testing"
)
func spawn(t *testing.T, wg *sync.WaitGroup) {
	wg.Add(1)
	go func() { defer wg.Done(); t.Log("x") }()
}
func TestX(t *testing.T) {
	var wg sync.WaitGroup
	spawn(t, &wg)
	wg.Wait()
}
`,
			wantCount: 0,
		},
		{
			name: "done_channel_param_received_by_caller",
			src: `package sample
import "testing"
func runAsync(t *testing.T, done chan<- struct{}) {
	go func() { defer close(done); t.Log("x") }()
}
func TestX(t *testing.T) {
	done := make(chan struct{})
	runAsync(t, done)
	<-done
}
`,
			wantCount: 0,
		},
		{
			name: "waitgroup_waited_through_receiver_method",
			src: `package sample
import (
	"sync"
	"testing"
)
type srv struct{ wg sync.WaitGroup }
func (s *srv) wait() { s.wg.Wait() }
func TestX(t *testing.T) {
	s := &srv{}
	s.wg.Add(1)
	go func() { defer s.wg.Done(); t.Log("x") }()
	s.wait()
}
`,
			wantCount: 0,
		},
		{
			name: "receiver_field_handle_joined_by_caller",
			src: `package sample
import (
	"sync"
	"testing"
)
type runner struct{ wg sync.WaitGroup }
func (r *runner) start(t *testing.T) {
	r.wg.Add(1)
	go func() { defer r.wg.Done(); t.Log("x") }()
}
`,
			wantCount: 0,
		},
		{
			name: "exemption_comment_above_unregistered_is_rejected",
			src: `package sample
import "testing"
func TestExemptAbove(t *testing.T) {
	// test-goroutine-join: joined via cross-file harness.Close() in t.Cleanup
	go func() {
		t.Error("joined externally")
	}()
}
`,
			wantCount: 1,
		},
		{
			name: "exemption_comment_above_registered_with_reason",
			src: `package sample
import "testing"
func TestExemptAbove(t *testing.T) {
	// test-goroutine-join: joined via cross-file harness.Close() in t.Cleanup
	go func() {
		t.Error("joined externally")
	}()
}
`,
			exemptions: map[string]int{"internal/sample/sample_test.go:TestExemptAbove": 1},
			wantCount:  0,
		},
		{
			name: "exemption_comment_same_line_registered_with_reason",
			src: `package sample
import "testing"
func TestExemptInline(t *testing.T) {
	go func() { // test-goroutine-join: joined by caller via Stop()
		t.Log("joined externally")
	}()
}
`,
			exemptions: map[string]int{"internal/sample/sample_test.go:TestExemptInline": 1},
			wantCount:  0,
		},
		{
			name: "exemption_comment_trivial_reason_is_rejected_even_when_registered",
			src: `package sample
import "testing"
func TestExemptTrivial(t *testing.T) {
	// test-goroutine-join: x
	go func() {
		t.Error("trivial single char")
	}()
	go func() { // test-goroutine-join: todo
		t.Fatal("trivial todo")
	}()
}
`,
			exemptions: map[string]int{"internal/sample/sample_test.go:TestExemptTrivial": 2},
			wantCount:  2,
		},
		{
			name: "exemption_comment_substring_and_distant_group_line_rejected_even_when_registered",
			src: `package sample
import "testing"
func TestExemptStrictMatch(t *testing.T) {
	// do not use test-goroutine-join: fix the leak instead
	go func() {
		t.Error("substring comment must not exempt")
	}()
	// test-goroutine-join: joined via cross-file harness.Close() in t.Cleanup
	// unrelated second line
	// unrelated third line
	go func() {
		t.Error("distant line in comment group must not exempt")
	}()
}
`,
			exemptions: map[string]int{"internal/sample/sample_test.go:TestExemptStrictMatch": 2},
			wantCount:  2,
		},
		{
			name: "exemption_budget_bounds_multiple_leaks",
			src: `package sample
import "testing"
func TestExemptBudget(t *testing.T) {
	// test-goroutine-join: joined via cross-file harness.Close() in t.Cleanup
	go func() { t.Error("first registered") }()
	// test-goroutine-join: joined via cross-file harness.Close() in t.Cleanup
	go func() { t.Error("second exceeds budget") }()
}
`,
			exemptions: map[string]int{"internal/sample/sample_test.go:TestExemptBudget": 1},
			wantCount:  1,
		},
		{
			name: "exemption_comment_without_reason_is_rejected",
			src: `package sample
import "testing"
func TestExemptNoReason(t *testing.T) {
	// test-goroutine-join:
	go func() {
		t.Error("missing reason")
	}()
}
`,
			exemptions: map[string]int{"internal/sample/sample_test.go:TestExemptNoReason": 1},
			wantCount:  1,
		},
		{
			name: "method_wait_name_collision_across_receiver_types_is_flagged",
			src: `package sample
import "testing"
type A struct{ done chan struct{} }
func (a *A) Close() { <-a.done }
type B struct{ done chan struct{} }
func (b *B) Close() {}
func TestCollision(t *testing.T) {
	b := &B{done: make(chan struct{})}
	go func() { defer close(b.done); t.Error("late on B") }()
	b.Close()
}
`,
			wantCount: 1,
		},
		{
			name: "constructor_returned_receiver_with_unrelated_same_method_name_is_joined",
			src: `package sample
import "testing"
type A struct{ done chan struct{} }
func newA() *A { return &A{done: make(chan struct{})} }
func newAWithErr() (*A, error) { return &A{done: make(chan struct{})}, nil }
func (a *A) Close() { <-a.done }
type B struct{}
func (b *B) Close() {}
func TestConstructorJoined(t *testing.T) {
	a := newA()
	go func() { defer close(a.done); t.Log("joined via single-return ctor") }()
	a.Close()

	a2, err := newAWithErr()
	if err != nil {
		t.Fatal(err)
	}
	go func() { defer close(a2.done); t.Log("joined via multi-return ctor") }()
	a2.Close()
}
`,
			wantCount: 0,
		},
		{
			name: "same_file_constructor_for_other_type_does_not_fallback_to_single_method_def",
			src: `package sample
import "testing"
type A struct{ done chan struct{} }
func (a *A) Close() { <-a.done }
type extB struct{ done chan struct{} }
func newExtB() *extB { return &extB{done: make(chan struct{})} }
func TestOtherTypeCtorFlagged(t *testing.T) {
	b := newExtB()
	go func() { defer close(b.done); t.Error("late on extB") }()
	b.Close()
}
`,
			wantCount: 1,
		},
		{
			name: "receiver_scoped_exemption_key_does_not_transfer_across_types",
			src: `package sample
import "testing"
type R1 struct{}
func (r *R1) Run(t *testing.T) {
	// test-goroutine-join: joined via external harness cleanup
	go func() { t.Error("r1") }()
}
type R2 struct{}
func (r *R2) Run(t *testing.T) {
	// test-goroutine-join: joined via external harness cleanup
	go func() { t.Error("r2") }()
}
`,
			exemptions: map[string]int{"internal/sample/sample_test.go:(R1).Run": 1},
			wantCount:  1,
		},
		{
			name: "signals_done_but_nobody_waits",
			src: `package sample
import "testing"
func TestForgottenWait(t *testing.T) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		t.Error("nobody receives from done")
	}()
}
`,
			wantCount: 1,
		},
		{
			name: "ticker_receive_is_not_a_join",
			src: `package sample
import (
	"testing"
	"time"
)
func TestTickerNotJoin(t *testing.T) {
	go func() {
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		<-tick.C
		t.Error("still unjoined")
	}()
}
`,
			wantCount: 1,
		},
		{
			name: "goroutine_without_t_report_is_not_flagged",
			src: `package sample
import "testing"
func TestNoTCall(t *testing.T) {
	go func() {
		_ = t.Name()
	}()
}
`,
			wantCount: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, "sample_test.go", tc.src, parser.ParseComments|parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			if tc.exemptions != nil {
				copied := make(map[string]int, len(tc.exemptions))
				for k, v := range tc.exemptions {
					copied[k] = v
				}
				got = unjoinedTestGoroutinesWithExemptions(fset, file, "internal/sample/sample_test.go", copied)
			} else {
				got = unjoinedTestGoroutines(fset, file, "internal/sample/sample_test.go")
			}
			if len(got) != tc.wantCount {
				t.Fatalf("got %d violation(s), want %d:\n%s", len(got), tc.wantCount, strings.Join(got, "\n"))
			}
		})
	}
}

func TestParseGoroutineJoinExemptionsRejectsDuplicates(t *testing.T) {
	raw := "# header\ninternal/foo/foo_test.go:TestLeak\ninternal/foo/foo_test.go:TestLeak\n"
	if _, err := parseGoroutineJoinExemptions(raw); err == nil {
		t.Fatal("expected duplicate baseline entry to fail parsing, got nil error")
	}
	okRaw := "# header\ninternal/foo/foo_test.go:TestOne\ninternal/foo/foo_test.go:(R1).Run\n"
	got, err := parseGoroutineJoinExemptions(okRaw)
	if err != nil {
		t.Fatalf("unexpected error for unique entries: %v", err)
	}
	if len(got) != 2 || got["internal/foo/foo_test.go:TestOne"] != 1 || got["internal/foo/foo_test.go:(R1).Run"] != 1 {
		t.Fatalf("unexpected parsed exemptions: %#v", got)
	}
}
