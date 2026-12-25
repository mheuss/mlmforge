package networkengine

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// parseSources parses the non-test Go files in dir whose names match pattern,
// and fails when there are none.
func parseSources(fset *token.FileSet, dir, pattern string) (map[string]*ast.File, error) {
	paths, err := filepath.Glob(filepath.Join(dir, pattern))
	if err != nil {
		return nil, err
	}
	files := map[string]*ast.File{}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		if files[path], err = parser.ParseFile(fset, path, nil, parser.SkipObjectResolution); err != nil {
			return nil, err
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no source file in %s matches %s", dir, pattern)
	}
	return files, nil
}

// nounFields returns the name of the structureNoun field of each struct type
// declared in files that has one.
func nounFields(files map[string]*ast.File) map[string]string {
	fields := map[string]string{}
	for _, file := range files {
		ast.Inspect(file, func(n ast.Node) bool {
			spec, ok := n.(*ast.TypeSpec)
			if !ok {
				return true
			}
			if st, ok := spec.Type.(*ast.StructType); ok {
				for _, field := range st.Fields.List {
					if typ, ok := field.Type.(*ast.Ident); ok && typ.Name == "structureNoun" && len(field.Names) == 1 {
						fields[spec.Name.Name] = field.Names[0].Name
					}
				}
			}
			return true
		})
	}
	return fields
}

// findUnnamedKinds returns "file:line: what" for each place a non-test
// writer_core*.go file in dir writes the word tree in a string, or writes a
// literal of a type that has a structureNoun field without setting it.
func findUnnamedKinds(dir string) ([]string, error) {
	fset := token.NewFileSet()
	all, err := parseSources(fset, dir, "*.go")
	if err != nil {
		return nil, err
	}
	core, err := parseSources(fset, dir, "writer_core*.go")
	if err != nil {
		return nil, err
	}
	nouns := nounFields(all)
	var found []string
	for _, path := range slices.Sorted(maps.Keys(core)) {
		report := func(n ast.Node, what string) {
			found = append(found, fmt.Sprintf("%s:%d: %s", filepath.Base(path), fset.Position(n.Pos()).Line, what))
		}
		ast.Inspect(core[path], func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BasicLit:
				// The bare word is the noun itself.
				if n.Kind == token.STRING && n.Value != `"tree"` && strings.Contains(strings.ToLower(n.Value), "tree") {
					report(n, n.Value)
				}
			case *ast.CompositeLit:
				if name, ok := n.Type.(*ast.Ident); ok && nouns[name.Name] != "" && !setsField(n, nouns[name.Name]) {
					report(n, name.Name+" without a noun")
				}
			}
			return true
		})
	}
	return found, nil
}

func setsField(lit *ast.CompositeLit, field string) bool {
	for _, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			if key, ok := kv.Key.(*ast.Ident); ok && key.Name == field {
				return true
			}
		}
	}
	return false
}

func TestWriterCore_NamesNoTreeInItsStrings(t *testing.T) {
	found, err := findUnnamedKinds(".")

	require.NoError(t, err)
	assert.Empty(t, found)
}

func TestFindUnnamedKinds_ReportsBothForms(t *testing.T) {
	dir := t.TempDir()
	src := `package p

var a = "load tree %s"
var b = &StreamMovedError{TreeID: "x"}
var c = &StreamMovedError{TreeID: "x", kind: "box"}
var d = "tree"
`
	other := `package p

type StreamMovedError struct {
	TreeID string
	kind   structureNoun
}

var e = "load tree %s"
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "writer_core_x.go"), []byte(src), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "writer_core_x_test.go"), []byte(src), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "other.go"), []byte(other), 0o600))

	found, err := findUnnamedKinds(dir)

	require.NoError(t, err)
	assert.Equal(t, []string{`writer_core_x.go:3: "load tree %s"`, "writer_core_x.go:4: StreamMovedError without a noun"}, found)
}

func TestFindUnnamedKinds_FailsWhenNoCoreFileMatches(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "other.go"), []byte("package p\n"), 0o600))

	_, err := findUnnamedKinds(dir)

	assert.ErrorContains(t, err, "matches writer_core*.go")
}
