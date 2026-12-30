// Command structpack reports structs that would become smaller if their
// fields were reordered. It is built on the fieldalignment analyzer.
//
// It only prints suggestions to stderr and never modifies source files.
//
// Usage:
//
//	structpack [-test=false] [packages]
//
// Packages are standard Go package patterns such as "." or "./...".
// The default is ".".
//
// Exit status: 0 if nothing was found, 1 if some struct can be smaller,
// 2 on usage, load, type-check or analysis errors.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/checker"
	"golang.org/x/tools/go/analysis/passes/fieldalignment"
	"golang.org/x/tools/go/packages"
)

// sizeMessage marks the fieldalignment diagnostics about struct size, as
// opposed to those about pointer bytes. The analyzer offers no structured
// category, so we have to match the message text. TestReport fails if the
// wording changes in a future version of x/tools.
const sizeMessage = "but the optimal size is"

func main() {
	tests := flag.Bool("test", true, "also check test files")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: structpack [-test=false] [packages]")
		flag.PrintDefaults()
	}
	flag.Parse()

	patterns := flag.Args()
	if len(patterns) == 0 {
		patterns = []string{"."}
	}
	os.Exit(run("", *tests, os.Stderr, patterns...))
}

// run checks the packages matching patterns, relative to dir, writes the
// report to w and returns the exit status.
func run(dir string, tests bool, w io.Writer, patterns ...string) int {
	cfg := &packages.Config{Mode: packages.LoadSyntax, Dir: dir, Tests: tests}
	pkgs, err := packages.Load(cfg, patterns...)
	if err != nil {
		fmt.Fprintln(w, "structpack:", err)
		return 2
	}
	if len(pkgs) == 0 {
		fmt.Fprintln(w, "structpack: no packages match", strings.Join(patterns, " "))
		return 2
	}

	failed := false
	errSeen := make(map[string]bool)
	report := func(msg string) {
		failed = true
		if !errSeen[msg] {
			errSeen[msg] = true
			fmt.Fprintln(w, "structpack:", msg)
		}
	}
	for _, pkg := range pkgs {
		for _, e := range pkg.Errors {
			report(e.Error())
		}
	}

	graph, err := checker.Analyze([]*analysis.Analyzer{fieldalignment.Analyzer}, pkgs, nil)
	if err != nil {
		fmt.Fprintln(w, "structpack:", err)
		return 2
	}

	wd, _ := filepath.Abs(dir)
	found := false
	// With Tests set, the same file is analyzed more than once.
	seen := make(map[string]bool)
	for _, act := range graph.Roots {
		if act.Err != nil {
			// Packages with load errors have already been reported.
			if len(act.Package.Errors) == 0 {
				report(act.Err.Error())
			}
			failed = true
			continue
		}
		pkg := act.Package
		for _, d := range act.Diagnostics {
			if !strings.Contains(d.Message, sizeMessage) || len(d.SuggestedFixes) == 0 {
				continue
			}
			pos := pkg.Fset.Position(d.Pos)
			key := pos.String()
			if seen[key] {
				continue
			}
			seen[key] = true

			file, node := findStruct(pkg.Syntax, d.Pos)
			if node == nil || skip(pkg, file, node) {
				continue
			}
			found = true

			if rel, err := filepath.Rel(wd, pos.Filename); err == nil && filepath.IsLocal(rel) {
				pos.Filename = "." + string(filepath.Separator) + rel
			}
			head, err := declHead(pkg.Fset, file, node)
			if err != nil {
				report(err.Error())
				continue
			}
			var current bytes.Buffer
			if err := format.Node(&current, pkg.Fset, node); err != nil {
				report(err.Error())
				continue
			}
			suggested := d.SuggestedFixes[0].TextEdits[0].NewText
			fmt.Fprintf(w, "%s: %s\n  current:\n%s  suggested:\n%s\n",
				pos, d.Message, indent(head+current.String()), indent(head+string(suggested)))
		}
	}

	switch {
	case failed:
		return 2
	case found:
		return 1
	}
	return 0
}

// findStruct returns the struct type starting at pos and the file holding it.
func findStruct(files []*ast.File, pos token.Pos) (file *ast.File, node *ast.StructType) {
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			if st, ok := n.(*ast.StructType); ok && st.Pos() == pos {
				file, node = f, st
			}
			return node == nil
		})
		if node != nil {
			break
		}
	}
	return
}

// declHead returns what precedes node in its type declaration, such as
// "type Foo " or "type List[T any] ". It returns "" if the struct type is not
// declared directly by a type declaration.
func declHead(fset *token.FileSet, file *ast.File, node *ast.StructType) (head string, err error) {
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.TypeSpec)
		if !ok || spec.Type != node {
			return err == nil
		}
		head = "type " + spec.Name.Name
		if spec.TypeParams != nil {
			var params []string
			for _, p := range spec.TypeParams.List {
				names := make([]string, len(p.Names))
				for i, name := range p.Names {
					names[i] = name.Name
				}
				var constraint bytes.Buffer
				if err = format.Node(&constraint, fset, p.Type); err != nil {
					return false
				}
				params = append(params, strings.Join(names, ", ")+" "+constraint.String())
			}
			head += "[" + strings.Join(params, ", ") + "]"
		}
		if spec.Assign.IsValid() { // alias declaration
			head += " ="
		}
		head += " "
		return false
	})
	return
}

// skip reports whether a diagnostic for node should be dropped. These are
// cases the analyzer reports but where the advice is wrong or useless.
func skip(pkg *packages.Package, file *ast.File, node *ast.StructType) bool {
	if isGenerated(pkg.Fset, file) {
		return true
	}
	st, ok := pkg.TypesInfo.TypeOf(node).(*types.Struct)
	return !ok || dependsOnTypeParam(st) || hasHostLayout(st)
}

// isGenerated reports whether the original source of file is generated.
// The file is read again because every file preprocessed by cgo carries a
// "generated" comment, even if its original source was written by hand.
func isGenerated(fset *token.FileSet, file *ast.File) bool {
	name := fset.Position(file.Package).Filename
	orig, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.PackageClauseOnly|parser.ParseComments)
	if err != nil {
		return ast.IsGenerated(file)
	}
	return ast.IsGenerated(orig)
}

// dependsOnTypeParam reports whether the size of t depends on a type
// parameter, and so is unknown until the type is instantiated.
func dependsOnTypeParam(t types.Type) bool {
	switch t := types.Unalias(t).(type) {
	case *types.TypeParam:
		return true
	case *types.Named:
		return dependsOnTypeParam(t.Underlying())
	case *types.Array:
		return dependsOnTypeParam(t.Elem())
	case *types.Struct:
		for i := range t.NumFields() {
			if dependsOnTypeParam(t.Field(i).Type()) {
				return true
			}
		}
	}
	// The size of pointers, slices, maps and so on does not depend on
	// their element types.
	return false
}

// hasHostLayout reports whether st is marked with structs.HostLayout, meaning
// its layout must match the host platform (C, for example).
func hasHostLayout(st *types.Struct) bool {
	for i := range st.NumFields() {
		if named, ok := types.Unalias(st.Field(i).Type()).(*types.Named); ok {
			obj := named.Obj()
			if obj.Name() == "HostLayout" && obj.Pkg() != nil && obj.Pkg().Path() == "structs" {
				return true
			}
		}
	}
	return false
}

// indent indents every line of code by four spaces.
func indent(code string) string {
	return "    " + strings.ReplaceAll(strings.TrimRight(code, "\n"), "\n", "\n    ") + "\n"
}
