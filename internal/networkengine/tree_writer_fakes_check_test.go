package networkengine

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newRootedFakeEngine(t *testing.T, treeType string) *fakeWriterEngine {
	t.Helper()
	engine := newFakeWriterEngine()
	if treeType == treeTypeMatrix {
		require.NoError(t, engine.CreateMatrixTree(context.Background(), writerTree, 3, "breadth_first"))
	} else {
		require.NoError(t, engine.CreateTree(context.Background(), writerTree, treeType))
	}
	require.NoError(t, seedRoot(context.Background(), engine, writerTree, writerRoot, writeTime.Unix()))
	return engine
}

// requireEngineRefusal requires err to be an engine error with code and message.
func requireEngineRefusal(t *testing.T, err error, code, message string) {
	t.Helper()
	var engineErr *EngineError
	require.ErrorAs(t, err, &engineErr)
	assert.Equal(t, code, engineErr.Code)
	assert.Equal(t, message, engineErr.Message)
}

// requirePlaceRefused requires the fake to refuse to check and to apply placing
// user under parent, and to break rule with message. It places at slot 0 where
// the tree has slots.
func requirePlaceRefused(t *testing.T, engine *fakeWriterEngine, user, parent, sponsor, rule, message string) {
	t.Helper()
	ctx := context.Background()
	var position *int
	if engine.trees[writerTree].treeType != treeTypeUnilevel {
		position = intPtr(0)
	}
	steps := NewChangeSet().Place(user, parent, position, sponsor, writeTime.Unix()).Steps()

	checkErr := engine.CheckChange(ctx, writerTree, steps)
	_, applyErr := engine.ApplyChange(ctx, writerTree, steps, seedEvent)

	want := "step 0 (place) refused: " + rule + ": " + message
	requireEngineRefusal(t, checkErr, engineCodeChangeStepRefused, want)
	requireEngineRefusal(t, applyErr, engineCodeChangeStepRefused, want)
}

func TestFakeWriterEngine_RefusesAPlacementWithAnAbsentSponsor(t *testing.T) {
	for _, treeType := range []string{treeTypeUnilevel, treeTypeMatrix} {
		t.Run(treeType, func(t *testing.T) {
			engine := newRootedFakeEngine(t, treeType)

			requirePlaceRefused(t, engine, writerChild, writerRoot, writerAbsentSponsor,
				"SPONSOR_NOT_FOUND", "sponsor "+writerAbsentSponsor+" not found in tree")

			assert.NotContains(t, engine.trees[writerTree].nodes, writerChild)
		})
	}
}

func TestFakeWriterEngine_RefusesAnAbsentParentBeforeAnAbsentSponsor(t *testing.T) {
	engine := newRootedFakeEngine(t, treeTypeUnilevel)

	requirePlaceRefused(t, engine, writerChild, writerOther, writerAbsentSponsor,
		engineCodeUserNotFound, "user "+writerOther+" not found in tree")
}

func TestFakeWriterEngine_RefusesAHeldUserBeforeAnAbsentParentOrSponsor(t *testing.T) {
	for _, treeType := range []string{treeTypeUnilevel, treeTypeMatrix} {
		t.Run(treeType, func(t *testing.T) {
			engine := newRootedFakeEngine(t, treeType)

			requirePlaceRefused(t, engine, writerRoot, writerOther, writerAbsentSponsor,
				engineCodeUserAlreadyExists, "user "+writerRoot+" already exists in tree")
		})
	}
}

func TestFakeWriterEngine_AcceptsAPlacementWhoseSponsorIsHeld(t *testing.T) {
	ctx := context.Background()
	engine := newRootedFakeEngine(t, treeTypeUnilevel)
	steps := NewChangeSet().Place(writerChild, writerRoot, nil, writerRoot, writeTime.Unix()).Steps()

	require.NoError(t, engine.CheckChange(ctx, writerTree, steps))
	_, err := engine.ApplyChange(ctx, writerTree, steps, seedEvent)
	require.NoError(t, err)
	assert.Contains(t, engine.trees[writerTree].nodes, writerChild)
}
