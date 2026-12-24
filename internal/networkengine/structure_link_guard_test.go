package networkengine

import (
	"fmt"
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// linkNames gives each guarded name the non-test files of internal/networkengine
// that may use it.
var linkNames = map[string][]string{
	"NewResolvedStructures": {"resolved_structures.go", "structure_resolver.go"},
	"byPlanID":              {"resolved_structures.go"},
	"NewStructureLink":      {"structure_link_store.go", "structure_link_store_memory.go", "structure_link_store_postgres.go", "structure_linker.go"},
	"LinkReplacement":       {"structure_link_store.go", "structure_link_store_memory.go", "structure_link_store_postgres.go", "structure_linker.go"},
}

// findLinkNames returns "path:line: name" for each guarded name that a non-test
// file of the module at root uses and may not.
func findLinkNames(root string) ([]string, error) {
	var found []string
	err := walkModuleGoFiles(root, func(rel string, fset *token.FileSet, file *ast.File) error {
		ast.Inspect(file, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if !ok {
				return true
			}
			allowed, guarded := linkNames[id.Name]
			if guarded && !slices.ContainsFunc(allowed, func(name string) bool { return rel == writerPackageDir+"/"+name }) {
				found = append(found, fmt.Sprintf("%s:%d: %s", rel, fset.Position(id.Pos()).Line, id.Name))
			}
			return true
		})
		return nil
	})
	return found, err
}

func TestFindLinkNames_NamesEachUseOutsideItsFiles(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) {
		path := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
	}
	write(writerPackageDir+"/structure_resolver.go", `package networkengine

var set, _ = NewResolvedStructures()

var bypass = ResolvedStructures{byPlanID: nil}
`)
	write(writerPackageDir+"/run.go", `package networkengine

// NewResolvedStructures in a comment is not a use.
var build = NewResolvedStructures

func f(s StructureLinkStore) { s.Link(ctx, NewStructureLink{}) }
`)
	write("cmd/tool/main.go", `package main

func main() {
	networkengine.NewResolvedStructures()
	store.ReplaceLink(ctx, networkengine.LinkReplacement{})
}
`)
	write("cmd/tool/structure_resolver.go", "package main\n\nvar set, _ = networkengine.NewResolvedStructures()\n")
	write(writerPackageDir+"/run_test.go", "package networkengine\n\nvar set, _ = NewResolvedStructures()\n")

	found, err := findLinkNames(root)

	require.NoError(t, err)
	assert.Equal(t, []string{
		"cmd/tool/main.go:4: NewResolvedStructures",
		"cmd/tool/main.go:5: LinkReplacement",
		"cmd/tool/structure_resolver.go:3: NewResolvedStructures",
		"internal/networkengine/run.go:4: NewResolvedStructures",
		"internal/networkengine/run.go:6: NewStructureLink",
		"internal/networkengine/structure_resolver.go:5: byPlanID",
	}, found)
}

func TestOnlyTheListedFilesUseTheLinkNames(t *testing.T) {
	found, err := findLinkNames(moduleRoot(t))

	require.NoError(t, err)
	assert.Empty(t, found, "uses outside the files linkNames gives")
}
