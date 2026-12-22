package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// storedRootWrite runs the write op names against writerTree.
func storedRootWrite(t *testing.T, w *TreeWriter, op, rootEventID string) error {
	t.Helper()
	ctx := context.Background()
	var err error
	switch op {
	case "add root":
		_, err = w.AddRoot(ctx, AddRootRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerOther, SponsorID: writerOther,
			TreeType: treeTypeMatrix, EnrolledAt: writeTime})
	case "place":
		_, err = w.Place(ctx, placeRequest(writerChild, nil))
	case "remove":
		_, err = w.Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerChild, RemovedAt: writeTime})
	case "reject":
		_, err = w.Reject(ctx, RejectRequest{Actor: testActor, TreeID: writerTree, EventID: rootEventID, Reason: "bad root"})
	default:
		t.Fatalf("unknown write %q", op)
	}
	return err
}

func TestTreeWriter_WritesKeepTheirMessageForAnInvalidStoredRoot(t *testing.T) {
	stream := TreeStreamName(writerTree)
	narrow, spillover := 1, "breadth_first"
	roots := []struct {
		name       string
		payload    RootAddedPayload
		want       string
		wantConfig bool
	}{
		{"a width the engine refuses",
			RootAddedPayload{TreeID: writerTree, UserID: writerRoot, SponsorID: writerRoot, EnrolledAt: writeTime,
				TreeType: treeTypeMatrix, MatrixWidth: &narrow, MatrixSpillover: &spillover},
			"root_added at version 1 in stream " + stream + ": tree " + writerTree +
				" has matrix width 1 outside the supported range 2..255", true},
		{"no tree_type",
			RootAddedPayload{TreeID: writerTree, UserID: writerRoot, SponsorID: writerRoot, EnrolledAt: writeTime},
			"root_added at version 1 in stream " + stream + " has no tree_type", false},
	}
	for _, root := range roots {
		for _, op := range []string{"add root", "place", "remove", "reject"} {
			t.Run(root.name+"/"+op, func(t *testing.T) {
				env := newWriterEnv()
				stored := appendDirect(t, env.events, EventTypeRootAdded, root.payload)
				w, engine := env.writer()

				err := storedRootWrite(t, w, op, stored.ID)

				require.EqualError(t, err, root.want)
				var rejected *TreeLoadRejectedError
				if root.wantConfig {
					require.ErrorAs(t, err, &rejected)
					assert.Equal(t, TreeLoadConfigInvalid, rejected.Kind)
				} else {
					assert.False(t, errors.As(err, &rejected), "a write typed an invalid stored root as a load rejection")
				}
				assert.Empty(t, engine.calls, "the fake engine logged calls")
			})
		}
	}
}

func TestTreeWriter_AddRootKeepsItsMessageForAnInvalidRootFoundUnderTheLock(t *testing.T) {
	env := newWriterEnv()
	narrow, width, spillover := 1, 3, "breadth_first"
	locker := &hookLocker{inner: env.locker, before: func() {
		appendDirect(t, env.events, EventTypeRootAdded, RootAddedPayload{
			TreeID: writerTree, UserID: writerRoot, SponsorID: writerRoot, EnrolledAt: writeTime,
			TreeType: treeTypeMatrix, MatrixWidth: &narrow, MatrixSpillover: &spillover,
		})
	}}
	engine := newFakeWriterEngine()
	w := NewTreeWriter(env.events, env.store, env.snapshots, engine, locker)

	_, err := w.AddRoot(context.Background(), AddRootRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerOther,
		SponsorID: writerOther, TreeType: treeTypeMatrix, MatrixWidth: &width, MatrixSpillover: &spillover,
		EnrolledAt: writeTime})

	require.EqualError(t, err, "root_added at version 1 in stream "+TreeStreamName(writerTree)+
		": tree "+writerTree+" has matrix width 1 outside the supported range 2..255")
	var rejected *TreeLoadRejectedError
	require.ErrorAs(t, err, &rejected)
	assert.Equal(t, TreeLoadConfigInvalid, rejected.Kind)
	assert.Empty(t, engine.calls, "the fake engine logged calls")
}

// invalidRoot is one way a stream's version 1 can fail as a stored root.
type invalidRoot struct {
	name      string
	eventType string
	payload   any
	loadType  string
	want      string
}

func invalidRootCases(t *testing.T) []invalidRoot {
	t.Helper()
	decodeErr := json.Unmarshal([]byte(`[1]`), &RootAddedPayload{})
	require.Error(t, decodeErr)
	stream := TreeStreamName(writerTree)
	in := "root_added at version 1 in stream " + stream
	other := testTreeUUID(2)
	width, narrow, wide := 3, 1, 256
	spillover, deep := "breadth_first", "depth_first"
	rootOf := func(treeType string) RootAddedPayload {
		return RootAddedPayload{TreeID: writerTree, UserID: writerRoot, SponsorID: writerRoot,
			EnrolledAt: writeTime, TreeType: treeType}
	}
	matrix := func(w *int, s *string) RootAddedPayload {
		p := rootOf(treeTypeMatrix)
		p.MatrixWidth, p.MatrixSpillover = w, s
		return p
	}
	withWidth := rootOf(treeTypeUnilevel)
	withWidth.MatrixWidth = &width
	ofOther := rootOf(treeTypeUnilevel)
	ofOther.TreeID = other
	return []invalidRoot{
		{"another event type", EventTypeNodePlaced,
			NodePlacedPayload{TreeID: writerTree, UserID: writerChild, ParentID: writerRoot, SponsorID: writerRoot,
				TreeType: treeTypeUnilevel, EnrolledAt: writeTime},
			treeTypeUnilevel, "stream " + stream + ` holds "tree.node_placed" at version 1, not tree.root_added`},
		{"a payload that does not decode", EventTypeRootAdded, json.RawMessage(`[1]`),
			treeTypeUnilevel, "unmarshal " + in + ": " + decodeErr.Error()},
		{"another tree's root", EventTypeRootAdded, ofOther,
			treeTypeUnilevel, in + ` names tree "` + other + `"`},
		{"no tree_type", EventTypeRootAdded, rootOf(""),
			treeTypeUnilevel, in + " has no tree_type"},
		{"an unsupported tree_type", EventTypeRootAdded, rootOf("streamline"),
			treeTypeUnilevel, in + ` has unsupported tree_type "streamline"`},
		{"a unilevel root with a matrix width", EventTypeRootAdded, withWidth,
			treeTypeUnilevel, "unilevel " + in + " carries a matrix width or spillover, which only a matrix root carries"},
		{"a matrix root with no width", EventTypeRootAdded, matrix(nil, &spillover),
			treeTypeMatrix, "matrix " + in + " has no matrix_width"},
		{"a matrix root with no spillover", EventTypeRootAdded, matrix(&width, nil),
			treeTypeMatrix, "matrix " + in + " has no matrix_spillover"},
		{"a width below the range", EventTypeRootAdded, matrix(&narrow, &spillover),
			treeTypeMatrix, in + ": tree " + writerTree + " has matrix width 1 outside the supported range 2..255"},
		{"a width above the range", EventTypeRootAdded, matrix(&wide, &spillover),
			treeTypeMatrix, in + ": tree " + writerTree + " has matrix width 256 outside the supported range 2..255"},
		{"an unsupported spillover", EventTypeRootAdded, matrix(&width, &deep),
			treeTypeMatrix, in + ": tree " + writerTree + ` has unsupported spillover "depth_first"`},
	}
}

func TestTreeWriter_LoadTypesAnInvalidStoredRootAsStoredRootInvalid(t *testing.T) {
	for _, tc := range invalidRootCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			env := newWriterEnv()
			appendDirect(t, env.events, tc.eventType, tc.payload)
			w, engine := env.writer()

			_, err := w.Load(context.Background(), LoadRequest{TreeID: writerTree, TreeType: tc.loadType})

			var rejected *TreeLoadRejectedError
			require.ErrorAs(t, err, &rejected)
			assert.Equal(t, TreeLoadStoredRootInvalid, rejected.Kind)
			assert.Equal(t, writerTree, rejected.TreeID)
			assert.NoError(t, rejected.Err)
			assert.EqualError(t, err, tc.want)
			assert.Empty(t, engine.calls, "the fake engine logged calls")
		})
	}
}

func TestTreeWriter_LoadTypesAnInvalidRootFoundUnderTheLock(t *testing.T) {
	env := newWriterEnv()
	narrow, width, spillover := 1, 3, "breadth_first"
	locker := &hookLocker{inner: env.locker, before: func() {
		appendDirect(t, env.events, EventTypeRootAdded, RootAddedPayload{
			TreeID: writerTree, UserID: writerRoot, SponsorID: writerRoot, EnrolledAt: writeTime,
			TreeType: treeTypeMatrix, MatrixWidth: &narrow, MatrixSpillover: &spillover,
		})
	}}
	engine := newFakeWriterEngine()
	w := NewTreeWriter(env.events, env.store, env.snapshots, engine, locker)

	_, err := w.Load(context.Background(), LoadRequest{TreeID: writerTree, TreeType: treeTypeMatrix,
		MatrixWidth: &width, MatrixSpillover: &spillover})

	var rejected *TreeLoadRejectedError
	require.ErrorAs(t, err, &rejected)
	assert.Equal(t, TreeLoadStoredRootInvalid, rejected.Kind)
	assert.Equal(t, writerTree, rejected.TreeID)
	assert.NoError(t, rejected.Err)
	assert.EqualError(t, err, "root_added at version 1 in stream "+TreeStreamName(writerTree)+
		": tree "+writerTree+" has matrix width 1 outside the supported range 2..255")
	assert.Empty(t, engine.calls, "the fake engine logged calls")
}
