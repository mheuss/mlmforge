package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/mlmforge/mlmforge/internal/dec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	breadthFirstShape = RecordedMatrixShape{tree: savedTree, spillover: "breadth_first"}
	breadthFirstPlan  = MatrixPlanParams{SpilloverDirection: "breadth_first"}
)

func TestEngineClient_CalculateMatrix_RefusesAShapeThatIsNotTheServingTrees(t *testing.T) {
	for _, tc := range []struct {
		name     string
		recorded RecordedMatrixShape
		plan     MatrixPlanParams
		want     string
	}{
		{"another spillover", breadthFirstShape, MatrixPlanParams{SpilloverDirection: "depth_first"},
			`matrix commission for structure "Test": tree ` + savedTree +
				` records spillover "breadth_first", and the plan declares "depth_first"`},
		{"a plan with no spillover", breadthFirstShape, MatrixPlanParams{},
			`matrix commission for structure "Test": tree ` + savedTree +
				` records spillover "breadth_first", and the plan declares ""`},
		{"the shape of another tree", RecordedMatrixShape{tree: writerTree, spillover: "breadth_first"}, breadthFirstPlan,
			`matrix commission for structure "Test": the recorded shape is of tree ` + writerTree +
				`, and the structure is served by tree ` + savedTree},
		{"no recorded shape", RecordedMatrixShape{}, MatrixPlanParams{},
			`matrix commission for structure "Test": the recorded shape names no tree`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock := &mockTransport{response: json.RawMessage(`{"earnings":[]}`)}
			client := newEngineClientWithTransport(mock)

			res, err := client.CalculateMatrix(context.Background(), resolvedAs(t, SavedMatrixTree), firstPlanID, CalculateMatrixRequest{}, tc.recorded, tc.plan)

			require.EqualError(t, err, tc.want)
			assert.Empty(t, res)
			assert.Empty(t, mock.lastOp, "the op sent")
		})
	}
}

func TestEngineClient_CalculateMatrix_SendsTheRequestWhenTheSpilloversMatch(t *testing.T) {
	mock := &mockTransport{response: json.RawMessage(`{"earnings":[],"walks":[],"plan":{"name":"Test","version":2,"hash":"sha256:00"}}`)}
	client := newEngineClientWithTransport(mock)
	req := CalculateMatrixRequest{
		Snapshots: map[string]DistributorSnapshotDTO{writerRoot: {Rank: "member", Status: "active"}},
		Volume:    []VolumeSourceDTO{{SourceID: writerRoot, CVAmount: dec.MustParse("100.0")}},
	}

	_, err := client.CalculateMatrix(context.Background(), resolvedAs(t, SavedMatrixTree), firstPlanID, req, breadthFirstShape, breadthFirstPlan)

	require.NoError(t, err)
	assert.Equal(t, "calculate_matrix", mock.lastOp)
	want, err := json.Marshal(req)
	require.NoError(t, err)
	ref := `{"structure":"` + savedTree + `","plan_structure_id":"` + string(firstPlanID) + `",`
	assert.JSONEq(t, strings.Replace(string(want), "{", ref, 1), string(mock.lastParams))
}

func TestTreeWriter_RecordedShapeIsTheShapeVersionOneRecords(t *testing.T) {
	ctx := context.Background()
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeMatrix)
	w, engine := env.writer()

	got, err := w.RecordedShape(ctx, strings.ToUpper(writerTree))

	require.NoError(t, err)
	assert.Equal(t, RecordedMatrixShape{tree: writerTree, spillover: "breadth_first"}, got)
	assert.Empty(t, engine.calls, "engine calls")
}

func TestTreeWriter_RecordedShapeRefusesATreeWithNoMatrixShape(t *testing.T) {
	ctx := context.Background()
	stream := TreeStreamName(writerTree)
	t.Run("a tree of another type", func(t *testing.T) {
		env := newWriterEnv()
		mustAddRoot(t, env, treeTypeBinary)
		w, _ := env.writer()

		_, err := w.RecordedShape(ctx, writerTree)

		require.EqualError(t, err, "read the matrix shape of tree "+writerTree+": stream "+stream+
			" records tree type binary at version 1")
	})
	t.Run("an empty stream", func(t *testing.T) {
		w, _ := newWriterEnv().writer()

		_, err := w.RecordedShape(ctx, writerTree)

		require.EqualError(t, err, "read the matrix shape of tree "+writerTree+": stream "+stream+" has no events")
	})
	t.Run("a tree ID that is not a UUID", func(t *testing.T) {
		w, _ := newWriterEnv().writer()

		_, err := w.RecordedShape(ctx, "bad")

		require.ErrorContains(t, err, `tree_id "bad" is not a UUID`)
	})
	t.Run("a version 1 that a load refuses", func(t *testing.T) {
		env := newWriterEnv()
		appendDirect(t, env.events, EventTypeRootAdded, RootAddedPayload{TreeID: writerTree, UserID: writerRoot,
			SponsorID: writerRoot, EnrolledAt: writeTime, TreeType: treeTypeMatrix})
		w, _ := env.writer()

		_, err := w.RecordedShape(ctx, writerTree)

		var invalid *storedRootError
		require.True(t, errors.As(err, &invalid), "%v", err)
		require.ErrorContains(t, err, "has no matrix_width")
	})
}
