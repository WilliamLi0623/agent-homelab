package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"testing"
)

// Exception allowlist: none, including test fixtures and platform-specific files.
// Require Env initialization immediately after construction in the same block.
// This conservative source rule proves it precedes Run/Start/Output/CombinedOutput
// (or escape to a helper), without mistaking a conditional/deferred write for an
// unconditional one. Behavioral tests verify the environment contents/non-nil
// helper results; this audit does not infer the values returned by functions.
func commandEnvironmentIssues(file *ast.File) []token.Pos {
	execNames := map[string]bool{}
	for _, imp := range file.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		if path == "os/exec" {
			name := "exec"
			if imp.Name != nil {
				name = imp.Name.Name
			}
			execNames[name] = true
		}
	}
	constructor := func(call *ast.CallExpr) bool {
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
			id, ok := sel.X.(*ast.Ident)
			return ok && execNames[id.Name] && (sel.Sel.Name == "Command" || sel.Sel.Name == "CommandContext")
		}
		id, ok := call.Fun.(*ast.Ident)
		return ok && execNames["."] && (id.Name == "Command" || id.Name == "CommandContext")
	}
	guarded := map[*ast.CallExpr]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		block, ok := node.(*ast.BlockStmt)
		if !ok {
			return true
		}
		for i, stmt := range block.List {
			assign, ok := stmt.(*ast.AssignStmt)
			if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 || i+1 == len(block.List) {
				continue
			}
			cmd, named := assign.Lhs[0].(*ast.Ident)
			call, called := assign.Rhs[0].(*ast.CallExpr)
			env, assigned := block.List[i+1].(*ast.AssignStmt)
			if !named || !called || !constructor(call) || !assigned || len(env.Lhs) != 1 || len(env.Rhs) != 1 {
				continue
			}
			sel, ok := env.Lhs[0].(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Env" {
				continue
			}
			receiver, ok := sel.X.(*ast.Ident)
			nilValue, literal := env.Rhs[0].(*ast.Ident)
			if ok && receiver.Obj == cmd.Obj && !(literal && nilValue.Name == "nil") {
				guarded[call] = true
			}
		}
		return true
	})
	var issues []token.Pos
	ast.Inspect(file, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok && constructor(call) && !guarded[call] {
			issues = append(issues, call.Pos())
		}
		return true
	})
	return issues
}

func TestEveryCommandHasExplicitEnvironment(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatal("package source unavailable", err)
	}
	fset := token.NewFileSet()
	for _, path := range files {
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, pos := range commandEnvironmentIssues(file) {
			t.Errorf("%s: command needs an explicit Env immediately after construction", fset.Position(pos))
		}
	}
}

func TestCommandEnvironmentAuditControls(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		want       int
	}{
		{"explicit", `cmd := exec.Command("fake"); cmd.Env = []string{}; cmd.Run()`, 0},
		{"context", `cmd := exec.CommandContext(ctx, "fake"); cmd.Env = filtered(); cmd.Start()`, 0},
		{"missing", `cmd := exec.Command("fake"); cmd.Output()`, 1},
		{"late", `cmd := exec.Command("fake"); cmd.CombinedOutput(); cmd.Env = []string{}`, 1},
		{"conditional", `cmd := exec.Command("fake"); if ok { cmd.Env = []string{} }; cmd.Run()`, 1},
		{"other-command", `cmd := exec.Command("fake"); other.Env = []string{}; cmd.Run()`, 1},
		{"nil", `cmd := exec.Command("fake"); cmd.Env = nil; cmd.Run()`, 1},
		{"inline", `exec.Command("fake").Run()`, 1},
		{"returned", `return exec.Command("fake")`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file, err := parser.ParseFile(token.NewFileSet(), "control.go", "package main; import \"os/exec\"; func f() {"+tc.body+"}", 0)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(commandEnvironmentIssues(file)); got != tc.want {
				t.Fatalf("audit findings = %d, want %d", got, tc.want)
			}
		})
	}
}
