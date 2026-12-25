// Command keylog reports renamed Gin imports and log calls that pass a service
// key outside a redact*/scrub*Key helper. It exits nonzero only when
// it cannot read or parse the code.
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var (
	keyName        = regexp.MustCompile(`[sS]erviceKey|authKey|DATAGOKR_SERVICEKEY|AUTH_API_KEY`)
	standardMethod = regexp.MustCompile(`^((Print|Fatal|Panic)(f|ln)?|(Info|Warn|Error|Debug)(Context)?|With|Log|LogAttrs)$`)
	logMethod      = regexp.MustCompile(`^(Print|Fatal|Panic|Info|Warn|Error|Debug|With|Log)`)
	fieldName      = regexp.MustCompile("^[\"`][A-Za-z0-9_.-]+[\"`]$")
	helper         = regexp.MustCompile(`^(scrub[A-Za-z]*Key|redact[A-Za-z]+)$`)
)

func main() {
	log.SetFlags(0)
	for _, root := range os.Args[1:] {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Ext(path) != ".go" {
				return err
			}
			return check(path)
		})
		if err != nil {
			log.Fatal(err)
		}
	}
}

func check(path string) error {
	src, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	// The default logger checks in sweep.sh rely on the package name gin.
	for _, imp := range file.Imports {
		if imp.Name == nil || imp.Name.Name == "gin" || imp.Name.Name == "_" {
			continue
		}
		if pkg, _ := strconv.Unquote(imp.Path.Value); pkg == "github.com/gin-gonic/gin" {
			fmt.Printf("%s:%d: import Gin as gin so the sweep can check default loggers\n", path, fset.PositionFor(imp.Pos(), false).Line)
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || !isLogCall(call, strings.HasSuffix(path, "_test.go")) || !passesKey(call) {
			return true
		}
		start, end := fset.PositionFor(call.Pos(), false), fset.PositionFor(call.End(), false)
		fmt.Printf("%s:%d: %s\n", path, start.Line, src[start.Offset:end.Offset])
		return false
	})
	return nil
}

func isLogCall(call *ast.CallExpr, testFile bool) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	// Preserve the broader prefix check for known logger names.
	receiver := strings.ToLower(name(chainRoot(sel.X)))
	method := sel.Sel.Name
	if strings.HasSuffix(receiver, "log") || strings.HasSuffix(receiver, "logger") {
		return logMethod.MatchString(method)
	}
	// Standard logger methods can appear on any variable or field.
	if len(call.Args) == 0 || !standardMethod.MatchString(method) {
		return false
	}
	if id, ok := sel.X.(*ast.Ident); ok {
		if id.Name == "http" && method == "Error" {
			return false
		}
		// Conventional testing.T, B and F diagnostics are not application logs.
		if testFile && (id.Name == "t" || id.Name == "b" || id.Name == "f") {
			switch method {
			case "Error", "Log", "Fatal", "Fatalf":
				return false
			}
		}
	}
	return true
}

// chainRoot returns what a chain of method calls starts from: slog in
// slog.With(...).WithGroup(...).
func chainRoot(expr ast.Expr) ast.Expr {
	for {
		call, ok := expr.(*ast.CallExpr)
		if !ok {
			return expr
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return expr
		}
		expr = sel.X
	}
}

func passesKey(call *ast.CallExpr) bool {
	found := false
	labels := map[ast.Node]bool{} // arguments directly followed by a redacted value
	ast.Inspect(call, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if isHelperCall(n) {
				return false
			}
			for i, arg := range n.Args {
				if i > 0 && isHelperCall(arg) {
					labels[n.Args[i-1]] = true
				}
			}
		case *ast.Ident:
			found = found || keyName.MatchString(n.Name)
		case *ast.BasicLit:
			isLabel := labels[n] && fieldName.MatchString(n.Value)
			found = found || !isLabel && keyName.MatchString(n.Value)
		}
		return !found
	})
	return found
}

func isHelperCall(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	return ok && helper.MatchString(name(call.Fun))
}

// name returns the last identifier of a plain or qualified name, else "".
func name(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return e.Sel.Name
	}
	return ""
}
