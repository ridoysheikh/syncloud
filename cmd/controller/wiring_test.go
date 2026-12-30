package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// The reconciler and the image watch run beside the startup code: whatever
// they are given (NodePool among it) must be set before they start.
func TestWorkloadsStartAfterTheyAreWired(t *testing.T) {
	fs := token.NewFileSet()
	file, err := parser.ParseFile(fs, "lead.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	isWorkloads := func(e ast.Expr) (string, bool) {
		sel, ok := e.(*ast.SelectorExpr)
		if !ok {
			return "", false
		}
		id, ok := sel.X.(*ast.Ident)
		return sel.Sel.Name, ok && id.Name == "workloads"
	}
	var started token.Pos
	ast.Inspect(file, func(n ast.Node) bool {
		if g, ok := n.(*ast.GoStmt); ok {
			if name, ok := isWorkloads(g.Call.Fun); ok && (name == "Run" || name == "RunImageWatch") && !started.IsValid() {
				started = g.Pos()
			}
		}
		return true
	})
	if !started.IsValid() {
		t.Fatal("lead.go does not start the workloads any more: update this test")
	}
	ast.Inspect(file, func(n ast.Node) bool {
		a, ok := n.(*ast.AssignStmt)
		if !ok || a.Pos() < started {
			return true
		}
		for _, lhs := range a.Lhs {
			if name, ok := isWorkloads(lhs); ok {
				t.Errorf("line %d sets workloads.%s after the start on line %d", fs.Position(a.Pos()).Line, name, fs.Position(started).Line)
			}
		}
		return true
	})
}
