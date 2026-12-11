package networkengine

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// agreementEngine is the surface the agreement cases drive.
type agreementEngine interface {
	CreateTree(ctx context.Context, structure, treeType string) error
	CreateMatrixTree(ctx context.Context, structure string, width int, spillover string) error
	CheckChange(ctx context.Context, structure string, steps []ChangeStep) error
	ApplyChange(ctx context.Context, structure string, steps []ChangeStep, eventID string) (ApplyChangeResult, error)
}

func agreementTree(treeType string) func(*testing.T, agreementEngine) {
	return func(t *testing.T, e agreementEngine) {
		if treeType == treeTypeMatrix {
			require.NoError(t, e.CreateMatrixTree(context.Background(), writerTree, 3, "breadth_first"))
			return
		}
		require.NoError(t, e.CreateTree(context.Background(), writerTree, treeType))
	}
}

func agreementRooted(treeType string) func(*testing.T, agreementEngine) {
	return func(t *testing.T, e agreementEngine) {
		agreementTree(treeType)(t, e)
		require.NoError(t, seedRoot(context.Background(), e, writerTree, writerRoot, 100))
	}
}

// agreementWithChild places writerChild under writerRoot, at slot 0 where the
// tree has slots.
func agreementWithChild(treeType string) func(*testing.T, agreementEngine) {
	return func(t *testing.T, e agreementEngine) {
		agreementRooted(treeType)(t, e)
		placeInSlot(t, e, treeType, writerChild, writerRoot, writerRoot, 0, 200)
	}
}

// agreementNoTree creates nothing.
func agreementNoTree(*testing.T, agreementEngine) {}

func TestFakeWriterEngine_CreatesMatrixTreesAsTheWorkerDoes(t *testing.T) {
	binary := findWorkerBinary(t)
	ctx := context.Background()
	cases := []struct {
		precreated bool
		width      int
		spillover  string
		code       string
	}{
		{false, 3, "breadth_first", ""},
		{false, 3, "depth_first", "UNSUPPORTED_SPILLOVER"},
		{false, 3, "foo", "INVALID_PARAMS"},
		{false, 3, "", "INVALID_PARAMS"},
		{false, 3, "Depth_First", "INVALID_PARAMS"},
		{false, 1, "breadth_first", "INVALID_WIDTH"},
		{false, 1, "depth_first", "INVALID_WIDTH"},
		{false, 1, "foo", "INVALID_PARAMS"},
		{false, 300, "breadth_first", "MISSING_PARAM"},
		{false, 300, "foo", "MISSING_PARAM"},
		{false, -1, "breadth_first", "MISSING_PARAM"},
		{false, 2, "breadth_first", ""},
		{false, 255, "breadth_first", ""},
		{false, 256, "breadth_first", "MISSING_PARAM"},
		{true, 300, "breadth_first", engineCodeTreeExists},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("precreated %t width %d spillover %q", tc.precreated, tc.width, tc.spillover), func(t *testing.T) {
			client, err := NewEngineClient(ctx, binary)
			require.NoError(t, err)
			defer func() { _ = client.Stop() }()
			fake := newFakeWriterEngine()
			if tc.precreated {
				require.NoError(t, client.CreateMatrixTree(ctx, writerTree, 3, "breadth_first"))
				require.NoError(t, fake.CreateMatrixTree(ctx, writerTree, 3, "breadth_first"))
			}

			workerErr := client.CreateMatrixTree(ctx, writerTree, tc.width, tc.spillover)
			fakeErr := fake.CreateMatrixTree(ctx, writerTree, tc.width, tc.spillover)

			require.Equal(t, tc.code, engineCodeOf(workerErr), "the worker's answer")
			assert.Equal(t, engineErrorOf(workerErr), engineErrorOf(fakeErr))
		})
	}
}
