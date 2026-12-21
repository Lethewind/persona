package db

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var fencedCoreTables = []string{
	"manager_outbox",
	"prepared_approvals",
	"sent_messages",
	"interactions",
	"inbox_items",
	"logical_conversations",
	"conversation_inputs",
	"node_spool_dedupe",
	"execution_pool_reservations",
}

var coreTableDMLRE = regexp.MustCompile(
	`(?is)\b(?:INSERT\s+INTO|UPDATE|DELETE\s+FROM|TRUNCATE(?:\s+TABLE)?)\s+(?:ONLY\s+)?(?:public\.)?(` +
		strings.Join(fencedCoreTables, "|") + `)\b`,
)

// operatorDRFenceAllowlist exempts offline operator DR promotion functions that
// intentionally bump/release manager_writer_leases while quarantining state.
var operatorDRFenceAllowlist = map[string]bool{
	"dr.go:PromoteHubDBTx":     true,
	"dr.go:PromoteManagerDBTx": true,
}

type fenceAuditViolation struct {
	file, fn, table, reason string
	line                    int
}

func auditWriterFenceFiles(fset *token.FileSet, files map[string]*ast.File) []fenceAuditViolation {
	consts := collectStringConsts(files)
	var violations []fenceAuditViolation

	for name, f := range files {
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			key := name + ":" + fd.Name.Name
			if operatorDRFenceAllowlist[key] {
				continue
			}
			// Check whether the function directly invokes checkFencedWriterTx or is a helper
			// taking an execer / pgx.Tx (whose callers must fence).
			hasFuncGuard := bodyCallsAny(fd.Body, "checkFencedWriterTx", "fenceWriterTx")
			takesExecParam := funcTakesTxOrExecer(fd)
			scopedConsts := collectLocalStringVars(fd.Body, consts)

			var stack []ast.Node
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if n == nil {
					stack = stack[:len(stack)-1]
					return false
				}
				stack = append(stack, n)

				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				method := sel.Sel.Name
				if method != "Exec" && method != "Query" && method != "QueryRow" && method != "Queue" {
					return true
				}
				sqlText := extractSQLFromArgs(call.Args, scopedConsts)
				if sqlText == "" {
					return true
				}
				m := coreTableDMLRE.FindStringSubmatch(sqlText)
				if m == nil {
					return true
				}
				table := strings.ToLower(m[1])
				recv := exprText(sel.X)

				// Any direct DML on d.pool / store.pool is an immediate bypass.
				if strings.HasSuffix(recv, ".pool") || recv == "pool" {
					violations = append(violations, fenceAuditViolation{
						file: name, fn: fd.Name.Name, table: table,
						line:   fset.Position(call.Pos()).Line,
						reason: "raw pool DML bypasses writer_epoch fence (" + recv + "." + method + ")",
					})
					return true
				}

				// Otherwise DML must execute inside a fencedWrite / fencedWriteTx /
				// conversationTransaction closure, or in a tx helper guarded by checkFencedWriterTx.
				if insideFencedClosure(stack) || hasFuncGuard {
					return true
				}
				if takesExecParam && isHelperCalledOnlyFromFenced(files, fd.Name.Name) {
					return true
				}
				violations = append(violations, fenceAuditViolation{
					file: name, fn: fd.Name.Name, table: table,
					line:   fset.Position(call.Pos()).Line,
					reason: "unprotected DML on " + table + " via " + recv + "." + method + " (not inside fencedWrite/fencedWriteTx/conversationTransaction/checkFencedWriterTx)",
				})
				return true
			})
		}
	}
	return violations
}

func collectStringConsts(files map[string]*ast.File) map[string]string {
	rawExprs := map[string]ast.Expr{}
	for _, f := range files {
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || (gd.Tok != token.CONST && gd.Tok != token.VAR) {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, ident := range vs.Names {
					if i < len(vs.Values) {
						rawExprs[ident.Name] = vs.Values[i]
					}
				}
			}
		}
	}
	resolved := map[string]string{}
	for range 4 {
		for name, expr := range rawExprs {
			if _, done := resolved[name]; done {
				continue
			}
			if s, ok := evalStringExpr(expr, resolved); ok {
				resolved[name] = s
			}
		}
	}
	return resolved
}

// collectLocalStringVars resolves function-local string constants and variable assignments
// (including :=, =, +=, and var/const declarations) on top of package-level consts.
func collectLocalStringVars(body *ast.BlockStmt, base map[string]string) map[string]string {
	merged := make(map[string]string, len(base)+8)
	for k, v := range base {
		merged[k] = v
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			for i := 0; i < len(x.Lhs) && i < len(x.Rhs); i++ {
				id, ok := x.Lhs[i].(*ast.Ident)
				if !ok {
					continue
				}
				val, ok := evalStringExpr(x.Rhs[i], merged)
				if !ok {
					continue
				}
				if x.Tok == token.ADD_ASSIGN {
					merged[id.Name] = merged[id.Name] + val
				} else if x.Tok == token.DEFINE || x.Tok == token.ASSIGN {
					merged[id.Name] = val
				}
			}
		case *ast.ValueSpec:
			for i, id := range x.Names {
				if i < len(x.Values) {
					if val, ok := evalStringExpr(x.Values[i], merged); ok {
						merged[id.Name] = val
					}
				}
			}
		}
		return true
	})
	return merged
}

func evalStringExpr(e ast.Expr, consts map[string]string) (string, bool) {
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(x.Value)
		return s, err == nil
	case *ast.Ident:
		s, ok := consts[x.Name]
		return s, ok
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return "", false
		}
		l, lok := evalStringExpr(x.X, consts)
		r, rok := evalStringExpr(x.Y, consts)
		if !lok && !rok {
			return "", false
		}
		return l + r, true
	case *ast.ParenExpr:
		return evalStringExpr(x.X, consts)
	}
	return "", false
}

func extractSQLFromArgs(args []ast.Expr, consts map[string]string) string {
	var b strings.Builder
	for _, arg := range args {
		if s, ok := evalStringExpr(arg, consts); ok {
			b.WriteString(s)
			b.WriteByte(' ')
		}
	}
	return b.String()
}

func exprText(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return exprText(x.X) + "." + x.Sel.Name
	}
	return ""
}

func bodyCallsAny(body *ast.BlockStmt, names ...string) bool {
	want := map[string]bool{}
	for _, n := range names {
		want[n] = true
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fn := call.Fun.(type) {
		case *ast.Ident:
			if want[fn.Name] {
				found = true
			}
		case *ast.SelectorExpr:
			if want[fn.Sel.Name] {
				found = true
			}
		}
		return !found
	})
	return found
}

func insideFencedClosure(stack []ast.Node) bool {
	for i := len(stack) - 1; i >= 1; i-- {
		if _, ok := stack[i].(*ast.FuncLit); !ok {
			continue
		}
		call, ok := stack[i-1].(*ast.CallExpr)
		if !ok {
			continue
		}
		var name string
		switch fn := call.Fun.(type) {
		case *ast.Ident:
			name = fn.Name
		case *ast.SelectorExpr:
			name = fn.Sel.Name
		}
		switch name {
		case "fencedWrite", "fencedWriteTx", "conversationTransaction":
			return true
		}
	}
	return false
}

func funcTakesTxOrExecer(fd *ast.FuncDecl) bool {
	if fd.Type.Params == nil {
		return false
	}
	for _, fl := range fd.Type.Params.List {
		switch t := fl.Type.(type) {
		case *ast.Ident:
			if t.Name == "execer" || t.Name == "writerFenceQuerier" {
				return true
			}
		case *ast.SelectorExpr:
			if id, ok := t.X.(*ast.Ident); ok && id.Name == "pgx" && t.Sel.Name == "Tx" {
				return true
			}
		}
	}
	return false
}

func isHelperCalledOnlyFromFenced(files map[string]*ast.File, helperName string) bool {
	callSites := 0
	allFenced := true
	for _, f := range files {
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil || fd.Name.Name == helperName {
				continue
			}
			callerGuarded := bodyCallsAny(fd.Body, "checkFencedWriterTx", "fenceWriterTx")
			var stack []ast.Node
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if n == nil {
					stack = stack[:len(stack)-1]
					return false
				}
				stack = append(stack, n)
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				id, ok := call.Fun.(*ast.Ident)
				if !ok || id.Name != helperName {
					return true
				}
				callSites++
				if !insideFencedClosure(stack) && !callerGuarded {
					allFenced = false
				}
				return true
			})
		}
	}
	return callSites > 0 && allFenced
}

func TestWriterFenceNoRawCoreTableDMLBypass(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read db package dir: %v", err)
	}
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(".", name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		files[name] = f
	}
	violations := auditWriterFenceFiles(fset, files)
	for _, v := range violations {
		t.Errorf("%s:%d (%s) table=%s: %s", v.file, v.line, v.fn, v.table, v.reason)
	}
}

func TestWriterFenceAuditCatchesPlantedBypass(t *testing.T) {
	fset := token.NewFileSet()
	src := `package db
import (
	"context"
	"github.com/jackc/pgx/v5"
)
const badSQL = "UPDATE interactions SET status = 'done' WHERE id = $1"
func (d *DB) badPoolWrite(ctx context.Context) error {
	_, err := d.pool.Exec(ctx, badSQL, "1")
	return err
}
func (d *DB) badBareTxWrite(ctx context.Context) error {
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "DELETE FROM manager_outbox WHERE id = $1", "1")
		return err
	})
}
func (d *DB) badLocalVarCompanionWrite(ctx context.Context) error {
	q := "UPDATE conversation_inputs SET state = 'queued' WHERE client_msg_id = $1"
	_, err := d.pool.Exec(ctx, q, "1")
	return err
}
func (d *DB) badSpoolDedupeWrite(ctx context.Context) error {
	_, err := d.pool.Exec(ctx, "DELETE FROM node_spool_dedupe WHERE machine_id = $1", "m1")
	return err
}
func (d *DB) badPoolReservationWrite(ctx context.Context) error {
	_, err := d.pool.Exec(ctx, "DELETE FROM execution_pool_reservations WHERE reservation_id = $1", "r1")
	return err
}
`
	f, err := parser.ParseFile(fset, "planted.go", src, 0)
	if err != nil {
		t.Fatalf("parse planted source: %v", err)
	}
	violations := auditWriterFenceFiles(fset, map[string]*ast.File{"planted.go": f})
	if len(violations) != 5 {
		t.Fatalf("planted audit violations = %d, want 5: %+v", len(violations), violations)
	}
}
