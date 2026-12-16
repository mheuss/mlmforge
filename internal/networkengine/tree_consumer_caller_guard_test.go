package networkengine

import (
	"fmt"
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// handleEventWriterFile is the module-relative path of the one non-test file
// allowed to refer to HandleEvent.
const handleEventWriterFile = writerPackageDir + "/tree_writer.go"

// handleEventWriterReferences is how many references to HandleEvent
// handleEventWriterFile may hold.
const handleEventWriterReferences = 2

// consumerFile is the module-relative path of the one non-test file allowed to
// refer to consumerHandlers.
const consumerFile = writerPackageDir + "/tree_consumer.go"

// consumerType is the type whose methods consumerHandlers names.
const consumerType = "TreeEventConsumer"

// consumerHandlers names the methods only consumerFile may refer to.
var consumerHandlers = map[string]bool{
	"handleRootAdded":        true,
	"handleNodePlaced":       true,
	"handleNodesChanged":     true,
	"handleEventRejected":    true,
	"handleTankEntryDropped": true,
}

// handleEventScan is what findHandleEventReferences saw.
type handleEventScan struct {
	// others holds "path:line: name" for each reference outside the file
	// allowed to make it.
	others []string
	// inWriter counts the references to HandleEvent in handleEventWriterFile.
	inWriter int
	// undeclared names each of consumerHandlers that is not a method of
	// consumerType in consumerFile.
	undeclared []string
}

// findHandleEventReferences reports each selector naming HandleEvent outside
// handleEventWriterFile, or naming a consumer handler outside consumerFile, in
// a non-test Go file of the module at root. A call and a method value count
// alike. It also reports each consumer handler that is not a method of
// consumerType in consumerFile.
func findHandleEventReferences(root string) (handleEventScan, error) {
	var scan handleEventScan
	declared := map[string]bool{}
	err := walkModuleGoFiles(root, func(rel string, fset *token.FileSet, file *ast.File) error {
		if rel == consumerFile {
			for _, d := range file.Decls {
				if fn, ok := d.(*ast.FuncDecl); ok && receiverType(fn) == consumerType {
					declared[fn.Name.Name] = true
				}
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			name := sel.Sel.Name
			switch {
			case name == "HandleEvent" && rel == handleEventWriterFile:
				scan.inWriter++
			case name == "HandleEvent":
				scan.others = append(scan.others, fmt.Sprintf("%s:%d: %s", rel, fset.Position(sel.Pos()).Line, name))
			case consumerHandlers[name] && rel != consumerFile:
				scan.others = append(scan.others, fmt.Sprintf("%s:%d: %s", rel, fset.Position(sel.Pos()).Line, name))
			}
			return true
		})
		return nil
	})
	for name := range consumerHandlers {
		if !declared[name] {
			scan.undeclared = append(scan.undeclared, name)
		}
	}
	slices.Sort(scan.undeclared)
	return scan, err
}

// receiverType returns the name of fn's receiver type, or "" when it has none.
func receiverType(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return ""
	}
	typ := fn.Recv.List[0].Type
	if star, ok := typ.(*ast.StarExpr); ok {
		typ = star.X
	}
	if id, ok := typ.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// handleEventGuardFailures returns one message for each rule scan breaks.
func handleEventGuardFailures(scan handleEventScan) []string {
	var failures []string
	if len(scan.others) > 0 {
		failures = append(failures, fmt.Sprintf(
			"expected HandleEvent only in %s and the consumer handlers only in %s; found:\n%s",
			handleEventWriterFile, consumerFile, strings.Join(scan.others, "\n")))
	}
	if scan.inWriter != handleEventWriterReferences {
		failures = append(failures, fmt.Sprintf("expected %d HandleEvent references in %s; found %d",
			handleEventWriterReferences, handleEventWriterFile, scan.inWriter))
	}
	if len(scan.undeclared) > 0 {
		failures = append(failures, fmt.Sprintf("expected a %s method in %s for each consumer handler; found none named: %s",
			consumerType, consumerFile, strings.Join(scan.undeclared, ", ")))
	}
	return failures
}

func TestFindHandleEventReferences_NamesEachReferenceOutsideItsFile(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) {
		path := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
	}
	write(handleEventWriterFile, `package networkengine

func (w *TreeWriter) project() { _ = w.consumer.HandleEvent(nil, treeShape{}, platform.Event{}) }

func (w *TreeWriter) bypass() { _ = w.consumer.handleNodePlaced() }
`)
	write("internal/networkengine/tree_consumer.go", `package networkengine

// HandleEvent is declared here, and a comment naming it is not a reference.
func (c *TreeEventConsumer) HandleEvent() error { return nil }

func replay(c *TreeEventConsumer) {
	_ = c.HandleEvent()
	f := c.HandleEvent
	_ = f
}

func (c *TreeEventConsumer) dispatch() { _ = c.handleNodePlaced() }

func (c *TreeEventConsumer) handleNodePlaced() error { return nil }

func handleRootAdded() error { return nil }

func (o *otherConsumer) handleEventRejected() error { return nil }
`)
	write("internal/networkengine/tree_replay.go", `package networkengine

func replayAll(c *TreeEventConsumer) {
	_ = c.handleRootAdded()
	_ = c.handleNodePlaced()
	_ = c.handleNodesChanged()
	_ = c.handleEventRejected()
	_ = c.handleOther()
}

func (c *TreeEventConsumer) handleNodesChanged() error { return nil }
`)
	write("cmd/tool/main.go", `package main

func main() { _ = consumer.HandleEvent(ctx, shape, ev) }
`)
	caller := "package x\n\nfunc f() { _ = c.HandleEvent() }\n"
	write("cmd/tool/main_test.go", caller)
	write("internal/x/testdata/fixture.go", caller)
	write(".hidden/y.go", caller)
	write("_skip/y.go", caller)
	write("internal/networkengine/_ignored.go", caller)
	write("internal/networkengine/.dotfile.go", caller)
	write("docs/copy/go.mod", "module copy\n")
	write("docs/copy/internal/networkengine/n.go", caller)

	scan, err := findHandleEventReferences(root)

	require.NoError(t, err)
	assert.Equal(t, []string{
		"cmd/tool/main.go:3: HandleEvent",
		"internal/networkengine/tree_consumer.go:7: HandleEvent",
		"internal/networkengine/tree_consumer.go:8: HandleEvent",
		"internal/networkengine/tree_replay.go:4: handleRootAdded",
		"internal/networkengine/tree_replay.go:5: handleNodePlaced",
		"internal/networkengine/tree_replay.go:6: handleNodesChanged",
		"internal/networkengine/tree_replay.go:7: handleEventRejected",
		"internal/networkengine/tree_writer.go:5: handleNodePlaced",
	}, scan.others)
	assert.Equal(t, 1, scan.inWriter)
	assert.Equal(t, []string{"handleEventRejected", "handleNodesChanged", "handleRootAdded", "handleTankEntryDropped"}, scan.undeclared)
}

func TestHandleEventGuardFailures_EachRuleFailsOnItsOwn(t *testing.T) {
	t.Run("a handler referenced outside the consumer", func(t *testing.T) {
		scan := handleEventScan{
			others:   []string{"internal/networkengine/tree_replay.go:4: handleNodePlaced"},
			inWriter: handleEventWriterReferences,
		}

		assert.Equal(t, []string{
			"expected HandleEvent only in " + handleEventWriterFile + " and the consumer handlers only in " +
				consumerFile + "; found:\ninternal/networkengine/tree_replay.go:4: handleNodePlaced",
		}, handleEventGuardFailures(scan))
	})
	for _, found := range []int{handleEventWriterReferences - 1, handleEventWriterReferences + 1} {
		t.Run(fmt.Sprintf("writer count %d", found), func(t *testing.T) {
			scan := handleEventScan{inWriter: found}

			assert.Equal(t, []string{
				fmt.Sprintf("expected %d HandleEvent references in %s; found %d",
					handleEventWriterReferences, handleEventWriterFile, found),
			}, handleEventGuardFailures(scan))
		})
	}
	t.Run("handlers with no method", func(t *testing.T) {
		scan := handleEventScan{
			inWriter:   handleEventWriterReferences,
			undeclared: []string{"handleNodePlaced", "handleRootAdded"},
		}

		assert.Equal(t, []string{
			"expected a TreeEventConsumer method in " + consumerFile +
				" for each consumer handler; found none named: handleNodePlaced, handleRootAdded",
		}, handleEventGuardFailures(scan))
	})
	t.Run("every rule holds", func(t *testing.T) {
		assert.Empty(t, handleEventGuardFailures(handleEventScan{inWriter: handleEventWriterReferences}))
	})
}

func TestHandleEventGuardHoldsOnTheModule(t *testing.T) {
	scan, err := findHandleEventReferences(moduleRoot(t))

	require.NoError(t, err)
	assert.Empty(t, handleEventGuardFailures(scan))
}
