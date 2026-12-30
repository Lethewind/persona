package db

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func extractFuncSQLStrings(t *testing.T, path, funcName string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	var fn *ast.FuncDecl
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == funcName {
			fn = fd
			break
		}
	}
	if fn == nil || fn.Body == nil {
		t.Fatalf("function %s not found in %s", funcName, path)
	}
	var out []string
	var collect func(ast.Expr) (string, bool)
	collect = func(e ast.Expr) (string, bool) {
		switch x := e.(type) {
		case *ast.BasicLit:
			if x.Kind != token.STRING {
				return "", false
			}
			s, err := strconv.Unquote(x.Value)
			return s, err == nil
		case *ast.Ident:
			if x.Name == "todosTable" {
				return "todos", true
			}
			if x.Name == "todoColumns" {
				return "<todoColumns>", true
			}
			return "<" + x.Name + ">", true
		case *ast.BinaryExpr:
			if x.Op != token.ADD {
				return "", false
			}
			l, okL := collect(x.X)
			r, okR := collect(x.Y)
			if !okL || !okR {
				return "", false
			}
			return l + r, true
		default:
			return "", false
		}
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		e, ok := n.(ast.Expr)
		if !ok {
			return true
		}
		if s, ok := collect(e); ok && strings.Contains(s, "UPDATE ") {
			out = append(out, s)
			return false
		}
		return true
	})
	return out
}

func TestTodoMutationRevisionSQL(t *testing.T) {
	t.Parallel()
	cases := []struct {
		file      string
		fn        string
		wantSub   []string
		forbidSub []string
	}{
		{
			file:      "todos.go",
			fn:        "RestoreTodo",
			wantSub:   []string{"SET restored_at = $2, state_revision = state_revision + 1"},
			forbidSub: []string{"updated_at ="},
		},
		{
			file:    "todos.go",
			fn:      "RetitleTodo",
			wantSub: []string{"SET title = $3, updated_at = $4, state_revision = state_revision + 1"},
		},
		{
			file:    "todos.go",
			fn:      "SetTodoCoveredByGuarded",
			wantSub: []string{"SET covered_by = $2, updated_at = $3, state_revision = state_revision + 1"},
		},
		{
			file:    "todo_external_run.go",
			fn:      "SetTodoExternalRun",
			wantSub: []string{"SET external_run = $2, updated_at = $3, state_revision = state_revision + 1"},
		},
		{
			file:    "todo_external_run.go",
			fn:      "putTodoExternalRunReviewWithRevisionTx",
			wantSub: []string{"SET external_run = $2, updated_at = $3 WHERE id = $1", "SET external_run = $2, updated_at = $3, state_revision = state_revision + 1 WHERE id = $1"},
		},
		{
			file:    "todo_external_run.go",
			fn:      "ClearTodoExternalRun",
			wantSub: []string{"SET external_run = NULL", "state_revision = state_revision + 1"},
		},
	}
	for _, tc := range cases {
		sqls := extractFuncSQLStrings(t, tc.file, tc.fn)
		joined := strings.Join(sqls, "\n")
		for _, want := range tc.wantSub {
			if !strings.Contains(joined, want) {
				t.Errorf("%s.%s missing %q in UPDATE SQL:\n%s", tc.file, tc.fn, want, joined)
			}
		}
		for _, forbid := range tc.forbidSub {
			if strings.Contains(joined, forbid) {
				t.Errorf("%s.%s unexpectedly contains %q in UPDATE SQL:\n%s", tc.file, tc.fn, forbid, joined)
			}
		}
	}

	// Verify PutTodoSupervision's path (putTodoExternalRunReviewTx) calls bumpRevision=false,
	// while CompareAndSetTodoExternalRun calls bumpRevision=true.
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "todo_external_run.go", nil, 0)
	if err != nil {
		t.Fatalf("parse todo_external_run.go: %v", err)
	}
	checkBumpArg := func(fnName string, wantBool string) {
		t.Helper()
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Name.Name != fnName {
				continue
			}
			found := false
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				id, ok := call.Fun.(*ast.Ident)
				if !ok || id.Name != "putTodoExternalRunReviewWithRevisionTx" {
					return true
				}
				if len(call.Args) != 6 {
					t.Fatalf("%s: expected 6 args, got %d", fnName, len(call.Args))
				}
				arg, ok := call.Args[5].(*ast.Ident)
				if !ok || arg.Name != wantBool {
					t.Fatalf("%s: bumpRevision arg = %v, want %s", fnName, call.Args[5], wantBool)
				}
				found = true
				return false
			})
			if !found {
				t.Fatalf("%s did not call putTodoExternalRunReviewWithRevisionTx", fnName)
			}
		}
	}
	checkBumpArg("putTodoExternalRunReviewTx", "false")
	checkBumpArg("CompareAndSetTodoExternalRun", "true")
}

func TestTodoMutationRevisionHelpersUnit(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	row := TodoRow{ID: "t1", Title: "Initial", CreatedAt: now, UpdatedAt: now, StateRevision: 3}
	row.ProjectCancelled("no longer needed", now.Add(time.Minute))
	if row.StateRevision != 4 {
		t.Fatalf("ProjectCancelled StateRevision = %d, want 4", row.StateRevision)
	}
	stale := int64(3)
	var vc *TodoVersionConflictError
	if err := CheckExpectedVersion(&stale, row.StateRevision); !errors.As(err, &vc) || vc.CurrentVersion() != 4 {
		t.Fatalf("CheckExpectedVersion(3, 4) = %v", err)
	}
	cur := int64(4)
	if err := CheckExpectedVersion(&cur, row.StateRevision); err != nil {
		t.Fatalf("CheckExpectedVersion(4, 4) = %v", err)
	}
}

func TestTodoMutationRevisionPostgres(t *testing.T) {
	d, ctx := open(t), context.Background()
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	if err := d.CreateTodo(ctx, TodoRow{ID: "mut-1", Title: "Alpha", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateTodo(ctx, TodoRow{ID: "mut-target", Title: "Target", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}

	assertCASRejectsStale := func(t *testing.T, id string, staleRev int64) {
		t.Helper()
		title := "Stale write"
		_, err := d.EditTodo(ctx, id, TodoEdit{Title: &title, ExpectedVersion: &staleRev}, now.Add(time.Hour))
		var vc *TodoVersionConflictError
		if !errors.As(err, &vc) || vc.ExpectedVersion() != staleRev {
			t.Fatalf("expected TodoVersionConflictError(expected=%d), got %v", staleRev, err)
		}
	}

	// 1. RestoreTodo: rev 0 -> 1, updated_at stays unchanged.
	r, err := d.RestoreTodo(ctx, "mut-1", now.Add(time.Minute))
	if err != nil {
		t.Fatalf("RestoreTodo: %v", err)
	}
	if r.StateRevision != 1 || !r.UpdatedAt.Equal(now) {
		t.Fatalf("RestoreTodo: rev=%d updatedAt=%v, want rev=1 updatedAt=%v", r.StateRevision, r.UpdatedAt, now)
	}
	assertCASRejectsStale(t, "mut-1", 0)

	// 2. RetitleTodo: rev 1 -> 2 on match, unchanged on mismatch.
	r, ok, err := d.RetitleTodo(ctx, "mut-1", "Alpha", "Beta", now.Add(2*time.Minute))
	if err != nil || !ok || r.StateRevision != 2 {
		t.Fatalf("RetitleTodo: ok=%v rev=%v err=%v", ok, r, err)
	}
	assertCASRejectsStale(t, "mut-1", 1)

	_, ok, err = d.RetitleTodo(ctx, "mut-1", "Alpha", "Gamma", now.Add(3*time.Minute))
	if err != nil || ok {
		t.Fatalf("RetitleTodo mismatch: ok=%v err=%v", ok, err)
	}
	got, err := d.GetTodo(ctx, "mut-1")
	if err != nil || got.StateRevision != 2 {
		t.Fatalf("RetitleTodo mismatch changed rev: %+v, %v", got, err)
	}

	// 3. SetTodoCoveredByGuarded: rev 2 -> 3.
	r, err = d.SetTodoCoveredByGuarded(ctx, "mut-1", "mut-target", now.Add(4*time.Minute), "", false)
	if err != nil || r.StateRevision != 3 {
		t.Fatalf("SetTodoCoveredByGuarded: rev=%v err=%v", r, err)
	}
	assertCASRejectsStale(t, "mut-1", 2)

	// 4. SetTodoExternalRun: rev 3 -> 4.
	run1 := assistantwire.TodoExternalRun{
		Source: "workflow", RunID: "run-mut-1", Status: assistantwire.TodoExternalRunStatusRunning,
		Summary: "Running", UpdatedAt: now.Add(5 * time.Minute),
	}
	r, err = d.SetTodoExternalRun(ctx, "mut-1", run1, now.Add(5*time.Minute))
	if err != nil || r.StateRevision != 4 {
		t.Fatalf("SetTodoExternalRun: rev=%v err=%v", r, err)
	}
	assertCASRejectsStale(t, "mut-1", 3)

	// 5. CompareAndSetTodoExternalRun: rev 4 -> 5.
	runDone := run1
	runDone.Status, runDone.UpdatedAt = assistantwire.TodoExternalRunStatusFailed, now.Add(6*time.Minute)
	r, err = d.CompareAndSetTodoExternalRun(ctx, "mut-1", TodoExternalRunReview{Prior: &run1, Next: runDone}, now.Add(6*time.Minute), nil)
	if err != nil || r.StateRevision != 5 {
		t.Fatalf("CompareAndSetTodoExternalRun: rev=%v err=%v", r, err)
	}
	assertCASRejectsStale(t, "mut-1", 4)

	// 6. ClearTodoExternalRun: rev 5 -> 6.
	r, err = d.ClearTodoExternalRun(ctx, "mut-1", now.Add(7*time.Minute))
	if err != nil || r.StateRevision != 6 {
		t.Fatalf("ClearTodoExternalRun: rev=%v err=%v", r, err)
	}
	assertCASRejectsStale(t, "mut-1", 5)

	// 7. PutTodoSupervision with ExternalRun advances state_revision by exactly +1 (no double-bump).
	run2 := assistantwire.TodoExternalRun{
		Source: "workflow", RunID: "run-mut-2", Status: assistantwire.TodoExternalRunStatusRunning,
		UpdatedAt: now.Add(8 * time.Minute),
	}
	r, err = d.SetTodoExternalRun(ctx, "mut-1", run2, now.Add(8*time.Minute))
	if err != nil || r.StateRevision != 7 {
		t.Fatalf("SetTodoExternalRun #2: rev=%v err=%v", r, err)
	}
	run2Done := run2
	run2Done.Status, run2Done.UpdatedAt = assistantwire.TodoExternalRunStatusDone, now.Add(9*time.Minute)
	sup := TodoSupervisionRow{
		TodoID: "mut-1", Supervisor: "conv1", State: "pending_review", UpdatedAt: now.Add(9 * time.Minute),
		StateGuard: TodoSupervisionGuard{
			ExternalRun: &TodoExternalRunReview{Prior: &run2, Next: run2Done},
		},
	}
	if err := d.PutTodoSupervision(ctx, sup); err != nil {
		t.Fatalf("PutTodoSupervision: %v", err)
	}
	got, err = d.GetTodo(ctx, "mut-1")
	if err != nil || got.StateRevision != 8 {
		t.Fatalf("PutTodoSupervision + ExternalRun rev = %d, want 8 (single +1, err=%v)", got.StateRevision, err)
	}
}
