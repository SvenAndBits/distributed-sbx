package store

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// transactionUse is one place outside transaction.go that begins a
// transaction, uses the writer, or writes through a *sql.DB parameter.
type transactionUse struct {
	file, function, what string
}

// transactionGuardExceptions are the uses the guard allows, each with its reason.
var transactionGuardExceptions = map[transactionUse]string{
	{"store.go", "Close", "s.writer"}: "closing the store closes the writer connection",
}

// migrationFile reports the files that keep their own transactions: the
// migrations and their steps.
func migrationFile(name string) bool {
	return name == "migrations.go" || strings.HasPrefix(name, "migration_") || strings.HasSuffix(name, "_migration.go")
}

// transactionUses lists the uses in one file that bypass the transaction helpers.
func transactionUses(t *testing.T, name string, source []byte) []transactionUse {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), name, source, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	var uses []transactionUse
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		pools := map[string]bool{}
		for _, field := range fn.Type.Params.List {
			if star, ok := field.Type.(*ast.StarExpr); ok && isSelector(star.X, "sql", "DB") {
				for _, n := range field.Names {
					pools[n.Name] = true
				}
			}
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.SelectorExpr:
				if n.Sel.Name == "writer" {
					uses = append(uses, transactionUse{name, fn.Name.Name, exprName(n.X) + ".writer"})
				}
			case *ast.CallExpr:
				call, ok := n.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch {
				case call.Sel.Name == "BeginTx" || call.Sel.Name == "Begin":
					uses = append(uses, transactionUse{name, fn.Name.Name, call.Sel.Name})
				case call.Sel.Name == "ExecContext" && pools[exprName(call.X)]:
					uses = append(uses, transactionUse{name, fn.Name.Name, "ExecContext on *sql.DB"})
				}
			}
			return true
		})
	}
	return uses
}

func isSelector(expr ast.Expr, pkg, name string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == name && exprName(sel.X) == pkg
}

func exprName(expr ast.Expr) string {
	if ident, ok := expr.(*ast.Ident); ok {
		return ident.Name
	}
	return "expression"
}

// Every store transaction and write outside the migrations runs through the
// helpers in transaction.go (IDL 0088).
func TestStoreTransactionsRunThroughTheHelpers(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	checked := map[string]bool{}
	unused := map[transactionUse]bool{}
	for use := range transactionGuardExceptions {
		unused[use] = true
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || migrationFile(name) || name == "transaction.go" {
			continue
		}
		source, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		checked[name] = true
		for _, use := range transactionUses(t, name, source) {
			if _, ok := transactionGuardExceptions[use]; ok {
				delete(unused, use)
				continue
			}
			t.Errorf("%s: %s uses %s outside the transaction helpers (transaction.go)", use.file, use.function, use.what)
		}
	}
	// Precondition: the glob found the package's sources.
	if !checked["store.go"] || !checked["lifecycle.go"] {
		t.Fatalf("checked %d files without store.go and lifecycle.go; want the package's sources", len(checked))
	}
	for use := range unused {
		t.Errorf("exception %+v matches no use; remove it", use)
	}
}

// The guard finds each kind of use it forbids.
func TestTransactionGuardFindsBypasses(t *testing.T) {
	t.Parallel()
	source := `package store

func (s *Store) Direct(ctx context.Context) error {
	tx, _ := s.writer.BeginTx(ctx, nil)
	return tx.Commit()
}

func Doctor(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, "DELETE FROM x")
	return err
}

func Reader(ctx context.Context, db *sql.DB) error {
	return db.QueryRowContext(ctx, "SELECT 1").Err()
}
`
	got := transactionUses(t, "probe.go", []byte(source))
	want := []transactionUse{
		{"probe.go", "Direct", "s.writer"},
		{"probe.go", "Direct", "BeginTx"},
		{"probe.go", "Doctor", "ExecContext on *sql.DB"},
	}
	slices.SortFunc(got, func(a, b transactionUse) int { return strings.Compare(a.function+a.what, b.function+b.what) })
	slices.SortFunc(want, func(a, b transactionUse) int { return strings.Compare(a.function+a.what, b.function+b.what) })
	if !slices.Equal(got, want) {
		t.Fatalf("uses = %+v, want %+v", got, want)
	}
}

// Store tests open stores with the run-twice switch on, so every write body
// in the suite runs twice; Open and OpenWithClock leave it off.
func TestStoreTestsOpenWithTheRunTwiceSwitch(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("found no test files")
	}
	for _, name := range files {
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				if ident, ok := call.Fun.(*ast.Ident); ok && (ident.Name == "Open" || ident.Name == "OpenWithClock") {
					t.Errorf("%s calls %s; store tests call openTest or openTestWithClock", name, ident.Name)
				}
			}
			return true
		})
	}
}
