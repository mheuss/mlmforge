package networkengine

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// storedRootWrite runs one write that reads version 1 of writerTree's stream.
func storedRootWrite(t *testing.T, w *TreeWriter, op, rootEventID string) error {
	t.Helper()
	ctx := context.Background()
	var err error
	switch op {
	case "add root":
		_, err = w.AddRoot(ctx, AddRootRequest{TreeID: writerTree, UserID: writerOther, SponsorID: writerOther,
			TreeType: treeTypeMatrix, EnrolledAt: writeTime})
	case "place":
		_, err = w.Place(ctx, placeRequest(writerChild, nil))
	case "remove":
		_, err = w.Remove(ctx, RemoveRequest{TreeID: writerTree, UserID: writerChild, RemovedAt: writeTime})
	case "reject":
		_, err = w.Reject(ctx, RejectRequest{TreeID: writerTree, EventID: rootEventID, Reason: "bad root"})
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
				assert.Empty(t, engine.calls, "an engine call ran after the refusal")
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

	_, err := w.AddRoot(context.Background(), AddRootRequest{TreeID: writerTree, UserID: writerOther,
		SponsorID: writerOther, TreeType: treeTypeMatrix, MatrixWidth: &width, MatrixSpillover: &spillover,
		EnrolledAt: writeTime})

	require.EqualError(t, err, "root_added at version 1 in stream "+TreeStreamName(writerTree)+
		": tree "+writerTree+" has matrix width 1 outside the supported range 2..255")
	var rejected *TreeLoadRejectedError
	require.ErrorAs(t, err, &rejected)
	assert.Equal(t, TreeLoadConfigInvalid, rejected.Kind)
	assert.Empty(t, engine.calls, "an engine call ran after the refusal")
}
