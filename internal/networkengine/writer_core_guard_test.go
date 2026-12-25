package networkengine

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// nounErrors are the error types whose text names a structure's kind.
var nounErrors = map[string]bool{
	"CatchUpFailedError":     true,
	"ProjectionMissingError": true,
	"RejectionPendingError":  true,
	"StreamMovedError":       true,
	"TreeLockWaitError":      true,
	"TreeReplayError":        true,
}

// findUnnamedKinds returns "file:line: what" for each place a non-test
// writer_core*.go file in dir writes the word tree in a string, or builds one
// of nounErrors without its noun.
func findUnnamedKinds(dir string) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(dir, "writer_core*.go"))
	if err != nil {
		return nil, err
	}
	var found []string
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		report := func(n ast.Node, what string) {
			found = append(found, fmt.Sprintf("%s:%d: %s", filepath.Base(path), fset.Position(n.Pos()).Line, what))
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BasicLit:
				// The bare word is the noun itself.
				if n.Kind == token.STRING && n.Value != `"tree"` && strings.Contains(strings.ToLower(n.Value), "tree") {
					report(n, n.Value)
				}
			case *ast.CompositeLit:
				if name, ok := n.Type.(*ast.Ident); ok && nounErrors[name.Name] && !setsNoun(n) {
					report(n, name.Name+" without a noun")
				}
			}
			return true
		})
	}
	return found, nil
}

func setsNoun(lit *ast.CompositeLit) bool {
	for _, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "noun" {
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
var c = &StreamMovedError{TreeID: "x", noun: "box"}
var d = "tree"
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "writer_core_x.go"), []byte(src), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "writer_core_x_test.go"), []byte(src), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "other.go"), []byte(src), 0o600))

	found, err := findUnnamedKinds(dir)

	require.NoError(t, err)
	assert.Equal(t, []string{`writer_core_x.go:3: "load tree %s"`, "writer_core_x.go:4: StreamMovedError without a noun"}, found)
}
