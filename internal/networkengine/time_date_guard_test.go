package networkengine

import (
	"fmt"
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const periodPackageDir = "internal/period"

// timeDateFiles are the non-test files outside periodPackageDir that may use
// time.Date. Add a file only when its times are not the start or end of a period.
var timeDateFiles = []string{
	"internal/networkengine/streamline_events.go",
}

// findTimeDates returns "path:line" for each use of time.Date in a non-test file
// of the module at root, outside periodPackageDir and timeDateFiles. used gives
// the files in timeDateFiles that do use it.
func findTimeDates(root string) (found, used []string, err error) {
	err = walkModuleGoFiles(root, func(rel string, fset *token.FileSet, file *ast.File) error {
		if strings.HasPrefix(rel, periodPackageDir+"/") {
			return nil
		}
		names := timeImportNames(file)
		ast.Inspect(file, func(n ast.Node) bool {
			var uses bool
			switch n := n.(type) {
			case *ast.SelectorExpr:
				pkg, ok := n.X.(*ast.Ident)
				uses = ok && slices.Contains(names, pkg.Name) && n.Sel.Name == "Date"
			case *ast.ImportSpec:
				// A dot import would hide the uses.
				uses = n.Name != nil && n.Name.Name == "." && importsTime(n)
			}
			switch {
			case !uses:
			case !slices.Contains(timeDateFiles, rel):
				found = append(found, fmt.Sprintf("%s:%d", rel, fset.Position(n.Pos()).Line))
			case !slices.Contains(used, rel):
				used = append(used, rel)
			}
			return true
		})
		return nil
	})
	return found, used, err
}

// timeImportNames returns each name that file gives package time.
func timeImportNames(file *ast.File) []string {
	var names []string
	for _, spec := range file.Imports {
		switch {
		case !importsTime(spec):
		case spec.Name != nil:
			names = append(names, spec.Name.Name)
		default:
			names = append(names, "time")
		}
	}
	return names
}

func importsTime(spec *ast.ImportSpec) bool {
	path, err := strconv.Unquote(spec.Path.Value)
	return err == nil && path == "time"
}

func TestFindTimeDates_NamesEachUseOutsideItsFiles(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) {
		path := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
	}
	use := "package x\n\nimport \"time\"\n\nvar at = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)\n"
	write("internal/period/zones.go", use)
	write("internal/periodic/run.go", use)
	write("internal/networkengine/streamline_events.go", use)
	write("internal/networkengine/run_test.go", use)
	write("internal/networkengine/alias.go", "package x\n\nimport clock \"time\"\n\nvar build = clock.Date\n")
	write("internal/networkengine/dot.go", "package x\n\nimport . \"time\"\n\nvar at = Date(2026, 1, 1, 0, 0, 0, 0, UTC)\n")
	write("internal/networkengine/twice.go", "package x\n\nimport (\n\t\"time\"\n\tclock \"time\"\n)\n\nvar now, build = time.Now, clock.Date\n")
	write("internal/networkengine/calendar.go", "package x\n\nimport (\n\t. \"strings\"\n\tcal \"example.com/calendar\"\n)\n\nvar at = cal.Date\n")
	write("internal/networkengine/other.go", "package x\n\nimport \"time\"\n\n// time.Date in a comment is not a use.\nvar y, m, d = time.Now().Date()\n")

	found, used, err := findTimeDates(root)

	require.NoError(t, err)
	assert.Equal(t, []string{
		"internal/networkengine/alias.go:5",
		"internal/networkengine/dot.go:3",
		"internal/networkengine/twice.go:8",
		"internal/periodic/run.go:5",
	}, found)
	assert.Equal(t, []string{"internal/networkengine/streamline_events.go"}, used)
}

func TestOnlyTheListedFilesUseTimeDate(t *testing.T) {
	found, used, err := findTimeDates(moduleRoot(t))

	require.NoError(t, err)
	assert.Empty(t, found, "uses of time.Date outside timeDateFiles; a period's start and end come from period.Sequence.Bounds")
	assert.ElementsMatch(t, timeDateFiles, used, "the listed files that use time.Date")
}
