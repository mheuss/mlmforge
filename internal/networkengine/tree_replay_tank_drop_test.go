package networkengine

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// dropStream returns writerTree's stream holding a matrix root at version 1
// and a tank_entry_dropped carrying payload at version 2.
func dropStream(t *testing.T, payload any) *platform.MemoryEventStore {
	t.Helper()
	width, spillover := 3, "breadth_first"
	events := platform.NewMemoryEventStore()
	appendDirect(t, events, EventTypeRootAdded, RootAddedPayload{TreeID: writerTree, UserID: writerRoot,
		SponsorID: writerRoot, EnrolledAt: writeTime, TreeType: treeTypeMatrix,
		MatrixWidth: &width, MatrixSpillover: &spillover})
	appendDirect(t, events, EventTypeTankEntryDropped, payload)
	return events
}

// validDrop is a tank_entry_dropped of writerChild in writerTree.
func validDrop() TankEntryDroppedPayload {
	return TankEntryDroppedPayload{TreeID: writerTree, UserID: writerChild, DroppedAt: writeTime}
}

func TestReplayStream_ADropReachesItsVersionWithNoEngineCall(t *testing.T) {
	events := dropStream(t, validDrop())
	transport := newRecordingTransport()

	res, err := replayStream(context.Background(), events, newEngineClientWithTransport(transport),
		writerTree, matrixShapeOf(3), 2, 2)

	require.NoError(t, err)
	assert.Equal(t, replayResult{reached: 2}, res)
	assert.Empty(t, transport.calls)
}

func TestReplayStream_RefusesADropOnAStreamThatIsNotAMatrix(t *testing.T) {
	for _, shape := range []treeShape{unilevelShape, {treeType: treeTypeBinary}} {
		t.Run(shape.treeType, func(t *testing.T) {
			events := dropStream(t, validDrop())
			transport := newRecordingTransport()

			_, err := replayStream(context.Background(), events, newEngineClientWithTransport(transport),
				writerTree, shape, 2, 2)

			var replay *TreeReplayError
			require.ErrorAs(t, err, &replay)
			assert.Equal(t, int64(2), replay.FailedVersion)
			assert.ErrorContains(t, replay.Err, `records tree type "`+shape.treeType+`"`)
			assert.Empty(t, transport.calls)
		})
	}
}

func TestReplayStream_RefusesADropNamingAnotherTree(t *testing.T) {
	other := validDrop()
	other.TreeID = testTreeUUID(2)
	events := dropStream(t, other)
	transport := newRecordingTransport()

	_, err := replayStream(context.Background(), events, newEngineClientWithTransport(transport),
		writerTree, matrixShapeOf(3), 2, 2)

	requireReplayInvariant(t, err, "tree_id "+writerTree, "tree_id "+testTreeUUID(2))
	var replay *TreeReplayError
	require.ErrorAs(t, err, &replay)
	assert.Equal(t, int64(2), replay.FailedVersion)
	assert.Empty(t, transport.calls)
}

func TestReplayStream_RefusesADropWhosePayloadDoesNotDecode(t *testing.T) {
	events := dropStream(t, json.RawMessage(`{"tree_id":7}`))
	transport := newRecordingTransport()

	_, err := replayStream(context.Background(), events, newEngineClientWithTransport(transport),
		writerTree, matrixShapeOf(3), 2, 2)

	var replay *TreeReplayError
	require.ErrorAs(t, err, &replay)
	assert.Equal(t, int64(2), replay.FailedVersion)
	assert.Empty(t, replay.Expected, "expected side of a tree_id invariant")
	assert.Empty(t, replay.Observed, "observed side of a tree_id invariant")
	assert.ErrorContains(t, replay.Err, "unmarshal tank_entry_dropped payload")
	assert.Empty(t, transport.calls)
}

func TestReplayStream_RefusesAMalformedDropUnlessARejectionNamesIt(t *testing.T) {
	bad := validDrop()
	bad.DroppedAt = time.Time{}

	t.Run("with no rejection", func(t *testing.T) {
		events := dropStream(t, bad)

		_, err := replayStream(context.Background(), events, newEngineClientWithTransport(newRecordingTransport()),
			writerTree, matrixShapeOf(3), 2, 2)

		var replay *TreeReplayError
		require.ErrorAs(t, err, &replay)
		assert.Equal(t, int64(2), replay.FailedVersion)
		assert.ErrorContains(t, replay.Err, "has a zero dropped_at")
	})
	t.Run("with a rejection naming it", func(t *testing.T) {
		events := dropStream(t, bad)
		drop := streamEvents(t, events, TreeStreamName(writerTree))[1]
		appendDirect(t, events, EventTypeEventRejected, EventRejectedPayload{TreeID: writerTree,
			RejectedEventID: drop.ID, RejectedVersion: drop.Version, RejectedType: drop.Type, Reason: "test"})

		res, err := replayStream(context.Background(), events, newEngineClientWithTransport(newRecordingTransport()),
			writerTree, matrixShapeOf(3), 2, 3)

		require.NoError(t, err)
		assert.Equal(t, int64(3), res.reached)
	})
}
