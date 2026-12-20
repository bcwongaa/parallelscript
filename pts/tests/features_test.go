package tests

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/core"
	"github.com/microsoft/typescript-go/internal/parser"
	"github.com/microsoft/typescript-go/internal/scanner"
	"github.com/microsoft/typescript-go/internal/vfs/vfstest"
	"github.com/microsoft/typescript-go/pts/frontend"
	"github.com/microsoft/typescript-go/pts/lib"
	"github.com/microsoft/typescript-go/pts/numeric"
	"gotest.tools/v3/assert"
)

// nodeModules are the pts: modules that are Node's modules (D-116, D-171), each with the
// name of Node's: a program that imports only these is compared with Node, which imports
// `node:path` for `pts:path` and `node:assert/strict` for `pts:assert`.
var nodeModules = map[string]string{"path": "path", "process": "process", "fs": "fs", "fs/promises": "fs/promises", "assert": "assert/strict"}

// isPlainTypeScript reports whether source, a program of one module that must parse, uses
// only TypeScript, so Node must print the same (docs/SPEC.md §1.1).
func isPlainTypeScript(t *testing.T, source string) bool {
	t.Helper()
	features, err := programFeatures("main.pts", map[string]string{"main.pts": source})
	assert.NilError(t, err)
	return len(features) == 0
}

// programRoot is the directory of the file system programFeatures loads a program from.
const programRoot = "/program/"

// programFeatures lists the ParallelScript features (docs/SPEC.md §1.1) of the program of
// the given modules (testModules) whose entry module is entry, each as `module:line:
// feature`, by module and line (H18, D-242). Syntax settles two kinds:
//   - the keyword `parallel` (`parallel e`, `parallel for`), which the parser marks;
//   - a `pts:` module other than Node's in an import, an export, an import type, a dynamic
//     import or a module declaration.
//
// The others are names a program may also declare for itself: `parallel`, `par` (also a
// `["par"]` key) and the prelude's number types (`int`, `u8`, …). Where one occurs, the
// program is loaded as the compiler loads it (frontend.Load: tsc's checker over the
// prelude), and the name is a feature where its symbol is the library's: the prelude's
// `parallel`, an array's `.par` view, a number type. Scopes, imports and receivers' types
// are the checker's, so a name the program declares, a member it defines or a read
// through `any` is plain TypeScript. A module that doesn't parse is an error.
//
// Syntax's features count in every module of the program's (testModules lists the entry's
// helper directory), but names are resolved only in the modules the entry imports, the
// ones the checker loads: a helper nobody imports runs in neither pts nor Node.
func programFeatures(entry string, modules map[string]string) ([]string, error) {
	paths := slices.Sorted(maps.Keys(modules))
	var found []feature
	named := false
	for _, path := range paths {
		file := parseModule(modules[path])
		if diagnostics := file.Diagnostics(); len(diagnostics) > 0 {
			return nil, fmt.Errorf("%s:%d: doesn't parse: %s", path, lineOf(file, diagnostics[0].Pos()), diagnostics[0].String())
		}
		walkFeatures(file, func(node *ast.Node, what string) {
			found = append(found, feature{path, lineOf(file, scanner.GetTokenPosOfNode(node, file, false)), what})
		}, func(*ast.Node, string) { named = true })
	}
	if named {
		found = append(found, libraryNames(entry, modules)...)
	}
	slices.SortStableFunc(found, func(a, b feature) int {
		return cmp.Or(strings.Compare(a.module, b.module), a.line-b.line)
	})
	features := make([]string, len(found))
	for i, f := range found {
		features[i] = fmt.Sprintf("%s:%d: %s", f.module, f.line, f.what)
	}
	return features, nil
}

// A feature is one programFeatures found: what it is, and where.
type feature struct {
	module string
	line   int
	what   string
}

// parseModule parses source as a .pts ES module, which marks `parallel e` and `parallel
// for` with NodeFlagsPtsParallel.
func parseModule(source string) *ast.SourceFile {
	options := ast.SourceFileParseOptions{FileName: "/main.pts", Path: "/main.pts", ExternalModuleIndicatorOptions: ast.ExternalModuleIndicatorOptions{Force: true}}
	return parser.ParseSourceFile(options, source, core.ScriptKindTS)
}

// lineOf is the 1-based line of the position pos in file.
func lineOf(file *ast.SourceFile, pos int) int {
	return scanner.GetECMALineOfPosition(file, pos) + 1
}

// walkFeatures calls settled for each feature of file that syntax settles, and named for
// each name that is a feature if it is the library's (programFeatures), with what each
// would be.
func walkFeatures(file *ast.SourceFile, settled, named func(node *ast.Node, what string)) {
	var visit func(node *ast.Node) bool
	visit = func(node *ast.Node) bool {
		if node.Flags&ast.NodeFlagsPtsParallel != 0 {
			settled(node, "the keyword `parallel`")
		}
		switch node.Kind {
		case ast.KindIdentifier:
			_, number := numeric.Names[node.Text()]
			switch {
			case node.Text() == "parallel" && node.Parent.Flags&ast.NodeFlagsPtsParallel == 0:
				named(node, "the prelude's `parallel`")
			case node.Text() == "par":
				named(node, "a `.par` view")
			case number:
				named(node, "the number type `"+node.Text()+"`")
			}
		case ast.KindElementAccessExpression:
			if key := node.AsElementAccessExpression().ArgumentExpression; ast.IsStringLiteralLike(key) && key.Text() == "par" {
				named(key, "a `.par` view")
			}
		case ast.KindImportDeclaration, ast.KindExportDeclaration, ast.KindImportEqualsDeclaration, ast.KindImportType, ast.KindModuleDeclaration:
			if module := ptsModule(node); module != "" {
				settled(node, "the module "+module)
			}
		case ast.KindCallExpression:
			if !ast.IsImportCall(node) {
				break
			}
			if module := ptsModule(node); module != "" {
				settled(node, "the module "+module)
			}
		}
		return node.ForEachChild(visit)
	}
	file.AsNode().ForEachChild(visit)
}

// libraryNames loads the program of modules from entry (programFeatures) and lists the
// names walkFeatures finds in its modules whose symbols the library declares. A module
// the entry doesn't import isn't loaded, so its names aren't resolved.
func libraryNames(entry string, modules map[string]string) []feature {
	ctx := context.Background()
	files := map[string]string{}
	for path, source := range modules {
		files[programRoot+path] = source
	}
	program, _ := frontend.Load(ctx, vfstest.FromMap(files, true), programRoot+entry)
	var found []feature
	for _, path := range slices.Sorted(maps.Keys(modules)) {
		file := program.TS.GetSourceFile(programRoot + path)
		if file == nil {
			continue
		}
		c, release := program.TS.GetTypeCheckerForFile(ctx, file)
		walkFeatures(file, func(*ast.Node, string) {}, func(node *ast.Node, what string) {
			if declaredInLibrary(c, node) {
				found = append(found, feature{path, lineOf(file, scanner.GetTokenPosOfNode(node, file, false)), what})
			}
		})
		release()
	}
	return found
}

// declaredInLibrary reports whether the symbol name stands for is declared in the
// library's declaration files (the prelude), not by the program: for a shorthand property
// `{ parallel }`, the value it reads.
func declaredInLibrary(c *checker.Checker, name *ast.Node) bool {
	symbol := c.GetSymbolAtLocation(name)
	if ast.IsShorthandPropertyAssignment(name.Parent) && name.Parent.Name() == name {
		symbol = c.GetShorthandAssignmentValueSymbol(name.Parent)
	}
	return symbol != nil && slices.ContainsFunc(symbol.Declarations, func(declaration *ast.Node) bool {
		return lib.IsLibPath(ast.GetSourceFileOfNode(declaration).FileName())
	})
}

// ptsModule is the `pts:` module other than Node's that an import, export, import type,
// dynamic import or module declaration names, quoted; else "".
func ptsModule(node *ast.Node) string {
	specifier := ast.GetExternalModuleName(node)
	if specifier == nil || !ast.IsStringLiteralLike(specifier) {
		return ""
	}
	if name, ok := strings.CutPrefix(specifier.Text(), "pts:"); ok && nodeModules[name] == "" {
		return fmt.Sprintf("%q", specifier.Text())
	}
	return ""
}
