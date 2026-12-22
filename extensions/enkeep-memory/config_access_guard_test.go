package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

type configGuardWhitelist struct {
	cfg             map[string]bool
	cfgMu           map[string]bool
	appUpdateConfig map[string]bool
}

func defaultConfigGuardWhitelist() configGuardWhitelist {
	return configGuardWhitelist{
		cfg: map[string]bool{
			"internal/curate/curator.go:(*Curator).Config":       true,
			"internal/curate/curator.go:(*Curator).UpdateConfig": true,
		},
		cfgMu: map[string]bool{
			"internal/curate/curator.go:(*Curator).Config":       true,
			"internal/curate/curator.go:(*Curator).UpdateConfig": true,
		},
		appUpdateConfig: map[string]bool{
			"app.go:(*app).event": true,
		},
	}
}

// TestCuratorConfigAccessGuard walks every non-test Go source file in the enkeep-memory module
// and enforces the single Curator.cfgMu configuration synchronization mechanism:
//  1. Selector accesses to .Cfg (field reads/writes, &x.Cfg, whole-struct copies/passes,
//     method values x.Cfg.M) are forbidden outside the explicit file+function whitelist.
//     Construction-time struct literals (&curate.Curator{Cfg: ...}) are KeyValueExpr nodes
//     rather than SelectorExpr nodes and remain allowed.
//  2. References to .cfgMu are forbidden outside Curator.Config and Curator.UpdateConfig so
//     cfgMu stays a strict leaf lock with no nested RLock helpers.
//  3. Calls to Curator.UpdateConfig must pass a function literal directly (no named functions,
//     method values, or variables), and the callback body may contain only pure field
//     assignments to its *Config parameter with zero call expressions.
//  4. Runtime whole-struct replacement of *Curator via dereference assignment (*c = ...) is
//     forbidden so cfgMu cannot be bypassed by overwriting a live Curator in place.
func TestCuratorConfigAccessGuard(t *testing.T) {
	wl := defaultConfigGuardWhitelist()
	seenCfg := map[string]bool{}
	seenCfgMu := map[string]bool{}
	seenAppUpdate := map[string]bool{}

	fset := token.NewFileSet()
	var violations []string
	var scanned int

	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		name := d.Name()
		if d.IsDir() {
			if path != "." && (strings.HasPrefix(name, ".") || name == "testdata" || name == "vendor") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		scanned++
		rel := filepath.ToSlash(path)
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return fmt.Errorf("parse %s: %w", rel, err)
		}
		violations = append(violations, checkConfigAccessFile(fset, rel, file, wl, seenCfg, seenCfgMu, seenAppUpdate)...)
		return nil
	})
	if err != nil {
		t.Fatalf("walk module: %v", err)
	}
	if scanned == 0 {
		t.Fatal("guard scanned 0 non-test Go files")
	}
	for k := range wl.cfg {
		if !seenCfg[k] {
			t.Errorf("stale Cfg whitelist entry %q (no matching selector found)", k)
		}
	}
	for k := range wl.cfgMu {
		if !seenCfgMu[k] {
			t.Errorf("stale cfgMu whitelist entry %q (no matching selector found)", k)
		}
	}
	for k := range wl.appUpdateConfig {
		if !seenAppUpdate[k] {
			t.Errorf("stale app UpdateConfig whitelist entry %q (no matching call found)", k)
		}
	}
	if len(violations) > 0 {
		t.Fatalf("config access guard found %d violation(s):\n%s", len(violations), strings.Join(violations, "\n"))
	}
}

// TestCuratorConfigAccessGuardCounterexamples verifies with embedded synthetic snippets that
// every forbidden bypass pattern is rejected by the guard while valid usage passes cleanly.
func TestCuratorConfigAccessGuardCounterexamples(t *testing.T) {
	wl := defaultConfigGuardWhitelist()

	badCases := []struct {
		name    string
		rel     string
		src     string
		wantSub string
	}{
		{
			name:    "direct_cfg_field_read",
			rel:     "internal/curate/synth.go",
			src:     "package curate\nfunc (c *Curator) bad() string { return c.Cfg.DailyAt }\n",
			wantSub: "direct .Cfg selector access",
		},
		{
			name:    "address_of_cfg",
			rel:     "internal/curate/synth.go",
			src:     "package curate\nfunc (c *Curator) bad() *Config { return &c.Cfg }\n",
			wantSub: "direct .Cfg selector access",
		},
		{
			name:    "whole_cfg_pass",
			rel:     "internal/curate/synth.go",
			src:     "package curate\nfunc use(Config) {}\nfunc (c *Curator) bad() { use(c.Cfg) }\n",
			wantSub: "direct .Cfg selector access",
		},
		{
			name:    "cfg_method_value",
			rel:     "internal/curate/synth.go",
			src:     "package curate\nfunc (c *Curator) bad() func() int { return c.Cfg.FocusLimit }\n",
			wantSub: "direct .Cfg selector access",
		},
		{
			name:    "direct_cfgmu_access",
			rel:     "internal/curate/synth.go",
			src:     "package curate\nfunc (c *Curator) bad() { c.cfgMu.RLock(); c.cfgMu.RUnlock() }\n",
			wantSub: "direct .cfgMu access",
		},
		{
			name:    "update_config_named_func",
			rel:     "synth.go",
			src:     "package main\nfunc mutate(cf *curate.Config) { cf.DailyAt = \"04:00\" }\nfunc (a *app) bad() { a.c.UpdateConfig(mutate) }\n",
			wantSub: "must pass a function literal",
		},
		{
			name:    "update_config_method_value",
			rel:     "synth.go",
			src:     "package main\ntype mut struct{}\nfunc (mut) apply(cf *curate.Config) { cf.DailyAt = \"04:00\" }\nfunc (a *app) bad(m mut) { a.c.UpdateConfig(m.apply) }\n",
			wantSub: "must pass a function literal",
		},
		{
			name:    "update_config_func_var",
			rel:     "synth.go",
			src:     "package main\nfunc (a *app) bad(fn func(*curate.Config)) { a.c.UpdateConfig(fn) }\n",
			wantSub: "must pass a function literal",
		},
		{
			name:    "update_config_event_curator_non_literal",
			rel:     "app.go",
			src:     "package main\nfunc (a *app) event(fn func(*curate.Config)) { a.c.UpdateConfig(fn) }\n",
			wantSub: "must pass a function literal",
		},
		{
			name:    "update_config_app_outside_event",
			rel:     "app.go",
			src:     "package main\nfunc (a *app) other(raw []byte) { a.UpdateConfig(raw) }\n",
			wantSub: "must pass a function literal",
		},
		{
			name:    "update_config_callback_indirect_call",
			rel:     "synth.go",
			src:     "package main\nfunc helper(cf *curate.Config) { cf.DailyAt = \"04:00\" }\nfunc (a *app) bad() { a.c.UpdateConfig(func(cf *curate.Config) { helper(cf) }) }\n",
			wantSub: "only pure assignments to parameter fields",
		},
		{
			name:    "update_config_callback_rhs_call",
			rel:     "synth.go",
			src:     "package main\nfunc compute() string { return \"04:00\" }\nfunc (a *app) bad() { a.c.UpdateConfig(func(cf *curate.Config) { cf.DailyAt = compute() }) }\n",
			wantSub: "call expression forbidden inside UpdateConfig callback",
		},
		{
			name:    "update_config_callback_non_assign_stmt",
			rel:     "synth.go",
			src:     "package main\nfunc (a *app) bad(ok bool) { a.c.UpdateConfig(func(cf *curate.Config) { if ok { cf.DailyAt = \"04:00\" } }) }\n",
			wantSub: "only pure assignments to parameter fields",
		},
		{
			name:    "update_config_callback_outer_var_assign",
			rel:     "synth.go",
			src:     "package main\nfunc (a *app) bad() { var changed bool; a.c.UpdateConfig(func(cf *curate.Config) { changed = true; cf.DailyAt = \"04:00\" }); _ = changed }\n",
			wantSub: "LHS must assign a field of parameter",
		},
		{
			name:    "update_config_callback_slice_element_mutate",
			rel:     "synth.go",
			src:     "package main\nfunc (a *app) bad() { a.c.UpdateConfig(func(cf *curate.Config) { cf.ModelPrimary[0] = \"x\" }) }\n",
			wantSub: "LHS must assign a field of parameter",
		},
		{
			name:    "deref_curator_literal_overwrite",
			rel:     "internal/curate/synth.go",
			src:     "package curate\nfunc (c *Curator) bad(cfg Config) { *c = Curator{Cfg: cfg} }\n",
			wantSub: "whole-struct *Curator dereference assignment is forbidden",
		},
		{
			name:    "deref_app_curator_overwrite",
			rel:     "synth.go",
			src:     "package main\nfunc (a *app) bad(cfg curate.Config) { *a.c = curate.Curator{Cfg: cfg} }\n",
			wantSub: "whole-struct *Curator dereference assignment is forbidden",
		},
		{
			name:    "deref_curator_copy_overwrite",
			rel:     "synth.go",
			src:     "package main\nfunc bad(dst, src *curate.Curator) { *dst = *src }\n",
			wantSub: "whole-struct *Curator dereference assignment is forbidden",
		},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, tc.rel, tc.src, 0)
			if err != nil {
				t.Fatalf("parse counterexample: %v", err)
			}
			got := checkConfigAccessFile(fset, tc.rel, file, wl, nil, nil, nil)
			if len(got) == 0 {
				t.Fatalf("counterexample %s unexpectedly passed guard", tc.name)
			}
			joined := strings.Join(got, "\n")
			if !strings.Contains(joined, tc.wantSub) {
				t.Fatalf("counterexample %s violations = %q, want substring %q", tc.name, joined, tc.wantSub)
			}
		})
	}

	t.Run("valid_positive_control", func(t *testing.T) {
		src := `package main
func (a *app) good(nextDaily, nextWeekly, mode string, primary []string) *curate.Curator {
	c := &curate.Curator{Cfg: curate.Defaults()}
	c.UpdateConfig(func(cf *curate.Config) {
		cf.DailyAt, cf.WeeklyAt = nextDaily, nextWeekly
		cf.HistoryLane.Mode = mode
		cf.ModelPrimary = primary
	})
	_ = c.Config().DailyAt
	return c
}
`
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "synth_ok.go", src, 0)
		if err != nil {
			t.Fatalf("parse positive control: %v", err)
		}
		if got := checkConfigAccessFile(fset, "synth_ok.go", file, wl, nil, nil, nil); len(got) != 0 {
			t.Fatalf("positive control failed guard: %v", got)
		}
	})
}

func checkConfigAccessFile(
	fset *token.FileSet,
	rel string,
	file *ast.File,
	wl configGuardWhitelist,
	seenCfg map[string]bool,
	seenCfgMu map[string]bool,
	seenAppUpdate map[string]bool,
) []string {
	var violations []string
	for _, decl := range file.Decls {
		scope := "<package-init>"
		var fnDecl *ast.FuncDecl
		if fn, ok := decl.(*ast.FuncDecl); ok {
			fnDecl = fn
			scope = formatFuncDeclName(fn)
		}
		key := rel + ":" + scope
		curatorVars, appVars := collectTrackedVars(fnDecl)

		ast.Inspect(decl, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.SelectorExpr:
				switch node.Sel.Name {
				case "Cfg":
					if wl.cfg[key] {
						if seenCfg != nil {
							seenCfg[key] = true
						}
					} else {
						pos := fset.Position(node.Pos())
						violations = append(violations, fmt.Sprintf("%s:%d (%s): direct .Cfg selector access outside whitelist; use c.Config()/a.cfg() or c.UpdateConfig(fn)", rel, pos.Line, scope))
					}
				case "cfgMu":
					if wl.cfgMu[key] {
						if seenCfgMu != nil {
							seenCfgMu[key] = true
						}
					} else {
						pos := fset.Position(node.Pos())
						violations = append(violations, fmt.Sprintf("%s:%d (%s): direct .cfgMu access outside Curator.Config/UpdateConfig", rel, pos.Line, scope))
					}
				}
			case *ast.CallExpr:
				sel, ok := node.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "UpdateConfig" {
					return true
				}
				if wl.appUpdateConfig[key] {
					if id, ok := sel.X.(*ast.Ident); ok && appVars[id.Name] {
						if seenAppUpdate != nil {
							seenAppUpdate[key] = true
						}
						return true
					}
				}
				violations = append(violations, checkUpdateConfigCall(fset, rel, scope, node)...)
			case *ast.AssignStmt:
				violations = append(violations, checkCuratorDerefAssign(fset, rel, scope, node, curatorVars, appVars)...)
			}
			return true
		})
	}
	return violations
}

func checkUpdateConfigCall(fset *token.FileSet, rel, scope string, call *ast.CallExpr) []string {
	pos := fset.Position(call.Pos())
	if len(call.Args) != 1 {
		return []string{fmt.Sprintf("%s:%d (%s): UpdateConfig must pass a function literal (got %d args)", rel, pos.Line, scope, len(call.Args))}
	}
	lit, ok := call.Args[0].(*ast.FuncLit)
	if !ok {
		return []string{fmt.Sprintf("%s:%d (%s): UpdateConfig must pass a function literal directly (no named function, method value, or variable)", rel, pos.Line, scope)}
	}
	paramName := singleFuncLitParamName(lit)
	if paramName == "" {
		return []string{fmt.Sprintf("%s:%d (%s): UpdateConfig callback must take one named *Config parameter", rel, pos.Line, scope)}
	}
	var violations []string
	for _, stmt := range lit.Body.List {
		as, ok := stmt.(*ast.AssignStmt)
		if !ok || as.Tok != token.ASSIGN {
			spos := fset.Position(stmt.Pos())
			violations = append(violations, fmt.Sprintf("%s:%d (%s): UpdateConfig callback body allows only pure assignments to parameter fields", rel, spos.Line, scope))
			continue
		}
		for _, lhs := range as.Lhs {
			if !isParamFieldSelector(lhs, paramName) {
				lpos := fset.Position(lhs.Pos())
				violations = append(violations, fmt.Sprintf("%s:%d (%s): UpdateConfig callback LHS must assign a field of parameter %s", rel, lpos.Line, scope, paramName))
			}
		}
		for _, rhs := range as.Rhs {
			ast.Inspect(rhs, func(inner ast.Node) bool {
				if c, ok := inner.(*ast.CallExpr); ok {
					cpos := fset.Position(c.Pos())
					violations = append(violations, fmt.Sprintf("%s:%d (%s): call expression forbidden inside UpdateConfig callback (compute values before calling UpdateConfig)", rel, cpos.Line, scope))
				}
				return true
			})
		}
	}
	return violations
}

func singleFuncLitParamName(lit *ast.FuncLit) string {
	if lit == nil || lit.Type == nil || lit.Type.Params == nil || len(lit.Type.Params.List) != 1 {
		return ""
	}
	f := lit.Type.Params.List[0]
	if len(f.Names) != 1 {
		return ""
	}
	name := f.Names[0].Name
	if name == "" || name == "_" {
		return ""
	}
	return name
}

func isParamFieldSelector(expr ast.Expr, paramName string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	cur := sel.X
	for {
		switch x := cur.(type) {
		case *ast.Ident:
			return x.Name == paramName
		case *ast.SelectorExpr:
			cur = x.X
		default:
			return false
		}
	}
}

func collectTrackedVars(fn *ast.FuncDecl) (curatorVars, appVars map[string]bool) {
	curatorVars = map[string]bool{}
	appVars = map[string]bool{}
	if fn == nil {
		return curatorVars, appVars
	}
	recordFieldList := func(fl *ast.FieldList) {
		if fl == nil {
			return
		}
		for _, f := range fl.List {
			kind := trackedPtrTypeKind(f.Type)
			if kind == "" {
				continue
			}
			for _, n := range f.Names {
				if kind == "curator" {
					curatorVars[n.Name] = true
				} else if kind == "app" {
					appVars[n.Name] = true
				}
			}
		}
	}
	recordFieldList(fn.Recv)
	if fn.Type != nil {
		recordFieldList(fn.Type.Params)
	}
	if fn.Body == nil {
		return curatorVars, appVars
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.ValueSpec:
			if kind := trackedPtrTypeKind(node.Type); kind != "" {
				for _, name := range node.Names {
					if kind == "curator" {
						curatorVars[name.Name] = true
					} else if kind == "app" {
						appVars[name.Name] = true
					}
				}
			}
		case *ast.AssignStmt:
			if node.Tok != token.DEFINE || len(node.Lhs) != len(node.Rhs) {
				return true
			}
			for i, lhs := range node.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok {
					continue
				}
				if exprProducesCuratorPtr(node.Rhs[i], curatorVars, appVars) {
					curatorVars[id.Name] = true
				}
			}
		}
		return true
	})
	return curatorVars, appVars
}

func trackedPtrTypeKind(expr ast.Expr) string {
	star, ok := expr.(*ast.StarExpr)
	if !ok {
		return ""
	}
	switch t := star.X.(type) {
	case *ast.Ident:
		if t.Name == "Curator" {
			return "curator"
		}
		if t.Name == "app" {
			return "app"
		}
	case *ast.SelectorExpr:
		if t.Sel.Name == "Curator" {
			return "curator"
		}
	}
	return ""
}

func isCuratorTypeExpr(expr ast.Expr) bool {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name == "Curator"
	case *ast.SelectorExpr:
		return t.Sel.Name == "Curator"
	}
	return false
}

func exprProducesCuratorPtr(expr ast.Expr, curatorVars, appVars map[string]bool) bool {
	switch e := expr.(type) {
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			if cl, ok := e.X.(*ast.CompositeLit); ok {
				return isCuratorTypeExpr(cl.Type)
			}
		}
	case *ast.Ident:
		return curatorVars[e.Name]
	case *ast.SelectorExpr:
		if e.Sel.Name == "c" {
			if id, ok := e.X.(*ast.Ident); ok && appVars[id.Name] {
				return true
			}
		}
	case *ast.CallExpr:
		if sel, ok := e.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "CloneForIsolatedRun" {
			return true
		}
	}
	return false
}

func checkCuratorDerefAssign(fset *token.FileSet, rel, scope string, as *ast.AssignStmt, curatorVars, appVars map[string]bool) []string {
	var violations []string
	for i, lhs := range as.Lhs {
		star, ok := lhs.(*ast.StarExpr)
		if !ok {
			continue
		}
		isCuratorTarget := exprProducesCuratorPtr(star.X, curatorVars, appVars)
		if !isCuratorTarget && i < len(as.Rhs) {
			switch rhs := as.Rhs[i].(type) {
			case *ast.CompositeLit:
				isCuratorTarget = isCuratorTypeExpr(rhs.Type)
			case *ast.StarExpr:
				isCuratorTarget = exprProducesCuratorPtr(rhs.X, curatorVars, appVars)
			}
		}
		if isCuratorTarget {
			pos := fset.Position(as.Pos())
			violations = append(violations, fmt.Sprintf("%s:%d (%s): whole-struct *Curator dereference assignment is forbidden; use UpdateConfig", rel, pos.Line, scope))
		}
	}
	return violations
}

func formatFuncDeclName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	return "(" + formatReceiverExpr(fn.Recv.List[0].Type) + ")." + fn.Name.Name
}

func formatReceiverExpr(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return "*" + formatReceiverExpr(t.X)
	case *ast.Ident:
		return t.Name
	case *ast.IndexExpr:
		return formatReceiverExpr(t.X)
	case *ast.IndexListExpr:
		return formatReceiverExpr(t.X)
	default:
		return fmt.Sprintf("%T", expr)
	}
}
