package networkengine

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mutationRecordingEngine records each change set before delegating it.
type mutationRecordingEngine struct {
	*fakeWriterEngine
	mutations []string
}

func (e *mutationRecordingEngine) ApplyChange(ctx context.Context, structure string, steps []ChangeStep,
	eventID string) (ApplyChangeResult, error) {
	kinds := make([]string, 0, len(steps))
	for _, s := range steps {
		kinds = append(kinds, s.Kind)
	}
	e.mutations = append(e.mutations, "apply_change "+structure+" "+strings.Join(kinds, ","))
	return e.fakeWriterEngine.ApplyChange(ctx, structure, steps, eventID)
}

func TestTreeWriter_ASecondWriterOverOneEngineStopsAtTreeExists(t *testing.T) {
	ops := []struct {
		name    string
		pending bool
		run     func(w *TreeWriter, pendingID string) error
	}{
		{name: "remove", run: func(w *TreeWriter, _ string) error {
			_, err := w.Remove(context.Background(), RemoveRequest{TreeID: writerTree, UserID: writerChild, RemovedAt: writeTime})
			return err
		}},
		{name: "load", pending: true, run: func(w *TreeWriter, _ string) error {
			_, err := w.Load(context.Background(), loadRequest())
			return err
		}},
		{name: "reject", pending: true, run: func(w *TreeWriter, pendingID string) error {
			_, err := w.Reject(context.Background(), RejectRequest{TreeID: writerTree, EventID: pendingID, Reason: "a second writer"})
			return err
		}},
	}
	builds := []struct {
		name     string
		snapshot bool
		call     string
	}{
		{name: "built from the stream", call: "create_tree " + treeTypeUnilevel},
		{name: "built from a snapshot", snapshot: true, call: "restore_snapshot"},
	}
	for _, op := range ops {
		for _, build := range builds {
			t.Run(op.name+" "+build.name, func(t *testing.T) {
				ctx := context.Background()
				env := newWriterEnv()
				mustAddRoot(t, env, treeTypeUnilevel)
				mustPlace(t, env, writerChild, nil)
				if build.snapshot {
					seedSnapshot(t, env, 2)
				}
				engine := newFakeWriterEngine()
				first := NewTreeWriter(env.events, env.store, env.snapshots, engine, env.locker)
				_, err := first.Load(ctx, loadRequest())
				require.NoError(t, err)
				var pendingID string
				if op.pending {
					pendingID = appendDirect(t, env.events, EventTypeNodesChanged, removalOf(writerChild)).ID
				}
				before, err := engine.TakeSnapshot(ctx, writerTree)
				require.NoError(t, err)
				stream := streamEvents(t, env.events, TreeStreamName(writerTree))
				calls := len(engine.calls)
				recording := &mutationRecordingEngine{fakeWriterEngine: engine}
				second := NewTreeWriter(env.events, env.store, env.snapshots, recording, env.locker)

				err = op.run(second, pendingID)

				assert.Empty(t, recording.mutations,
					"the placements and removals the second writer's %s sent, after the first writer built tree %s",
					op.name, writerTree)
				assert.Equal(t, []string{build.call}, engine.calls[calls:],
					"the requests the fake logged for the second writer's %s", op.name)
				assert.Equal(t, stream, streamEvents(t, env.events, TreeStreamName(writerTree)),
					"the stream of tree %s after the second writer's %s", writerTree, op.name)
				assert.Equal(t, engineCodeTreeExists, engineCodeOf(err),
					"the second writer's %s over an engine already holding tree %s returned: %v", op.name, writerTree, err)
				after, takeErr := engine.TakeSnapshot(ctx, writerTree)
				require.NoError(t, takeErr, "take a snapshot of tree %s after the second writer's %s", writerTree, op.name)
				assert.JSONEq(t, string(before.Data), string(after.Data),
					"the engine's copy of tree %s, built by the first writer, after the second writer's %s", writerTree, op.name)
			})
		}
	}
}
