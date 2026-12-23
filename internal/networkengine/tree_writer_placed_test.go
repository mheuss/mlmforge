package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTreeWriterPlaced_AUnilevelPlacementHasAParentAndNoSlot(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)

	res := mustPlace(t, env, writerChild, nil)

	assert.Equal(t, &Placement{ParentID: writerRoot}, res.Placed)
}

func TestTreeWriterPlaced_IsSetWhenTheProjectionFails(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeMatrix)
	w, engine := env.writer()
	engine.failAdd[writerChild] = errors.New("worker gone")

	res, err := w.Place(context.Background(), spillRequest(writerChild, writerRoot))

	require.NoError(t, err)
	require.Error(t, res.ProjectionErr)
	assert.Equal(t, &Placement{ParentID: writerRoot, Slot: intPtr(0)}, res.Placed)
}

func TestTreeWriterPlaced_IsAbsentWhenThePlacementIsRefused(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeMatrix)
	mustPlace(t, env, writerChild, intPtr(0))
	w, _ := env.writer()

	res, err := w.Place(context.Background(), placeRequest(writerOther, intPtr(0)))

	require.Error(t, err)
	assert.Nil(t, res.Placed)
}

func TestTreeWriterPlaced_IsAbsentFromEveryOtherWrite(t *testing.T) {
	width, spillover := 3, "breadth_first"
	members := func(t *testing.T, env *writerEnv) {
		mustAddRoot(t, env, treeTypeMatrix)
		mustPlace(t, env, writerChild, intPtr(0))
	}
	for name, tc := range map[string]struct {
		seed func(*testing.T, *writerEnv)
		run  func(*TreeWriter) (WriteResult, error)
	}{
		"add-root": {
			func(*testing.T, *writerEnv) {},
			func(w *TreeWriter) (WriteResult, error) {
				return w.AddRoot(context.Background(), AddRootRequest{Actor: testActor, Reason: testReason,
					TreeID: writerTree, UserID: writerRoot, SponsorID: writerRoot, TreeType: treeTypeMatrix,
					MatrixWidth: &width, MatrixSpillover: &spillover, EnrolledAt: writeTime})
			},
		},
		"remove": {
			members,
			func(w *TreeWriter) (WriteResult, error) {
				return w.Remove(context.Background(), RemoveRequest{Actor: testActor, Reason: testReason,
					TreeID: writerTree, UserID: writerChild})
			},
		},
		"move": {
			members,
			func(w *TreeWriter) (WriteResult, error) {
				return w.Move(context.Background(), moveRequest(writerChild, writerRoot, intPtr(1)))
			},
		},
		"drop-from-tank": {
			tankSAndX,
			func(w *TreeWriter) (WriteResult, error) {
				return w.DropFromTank(context.Background(), dropRequest(fromTankS))
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			tc.seed(t, env)
			w, _ := env.writer()

			res, err := tc.run(w)

			require.NoError(t, err)
			require.NoError(t, res.ProjectionErr)
			require.NotEmpty(t, res.EventID)
			assert.Nil(t, res.Placed)
		})
	}
}

func TestTreeWriterPlaced_APayloadThatDoesNotDecodeAppendsNothing(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	w, _ := env.writer()

	res, err := w.write(context.Background(), writeSpec{
		treeID: uuid.MustParse(writerTree),
		shape:  treeShape{treeType: treeTypeUnilevel},
		build: func(treeShape) (platform.NewEvent, writeCheck, error) {
			return platform.NewEvent{ID: uuid.NewString(), Type: EventTypeNodePlaced, Payload: json.RawMessage(`{"position":"x"}`)},
				func(context.Context) error { return nil }, nil
		},
	})

	require.ErrorContains(t, err, "nothing was appended")
	assert.Empty(t, res.EventID)
	assert.Nil(t, res.Placed)
	assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 1)
}
