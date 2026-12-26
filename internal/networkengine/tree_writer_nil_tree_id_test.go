package networkengine

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// nilTreeRequests holds requests that name the nil UUID as the tree ID, keyed by
// method. Each is otherwise well formed.
var nilTreeRequests = map[string]writeOf{
	"AddRoot": addRootOf(func(r *AddRootRequest) { r.TreeID = nilUserID }),
	"Place": func(ctx context.Context, w *TreeWriter) error {
		r := placeRequest(writerChild, nil)
		r.TreeID = nilUserID
		_, err := w.Place(ctx, r)
		return err
	},
	"PlaceFromTank": func(ctx context.Context, w *TreeWriter) error {
		r := fromTank(writerChild, "", nil)
		r.TreeID = nilUserID
		_, err := w.PlaceFromTank(ctx, r)
		return err
	},
	"DropFromTank": func(ctx context.Context, w *TreeWriter) error {
		r := dropRequest(writerChild)
		r.TreeID = nilUserID
		_, err := w.DropFromTank(ctx, r)
		return err
	},
	"Remove": func(ctx context.Context, w *TreeWriter) error {
		r := removeChild()
		r.TreeID = nilUserID
		_, err := w.Remove(ctx, r)
		return err
	},
	"Move": func(ctx context.Context, w *TreeWriter) error {
		r := moveRequest(writerChild, writerRoot, nil)
		r.TreeID = nilUserID
		_, err := w.Move(ctx, r)
		return err
	},
	"HoldingTank": readTankOf(nilUserID, nil),
}

// appendNilTreeRoot saves a tree whose ID is the nil UUID.
func appendNilTreeRoot(t *testing.T, env *writerEnv) {
	t.Helper()
	data, err := json.Marshal(RootAddedPayload{TreeID: nilUserID, UserID: writerRoot, SponsorID: writerRoot,
		TreeType: treeTypeUnilevel, EnrolledAt: writeTime})
	require.NoError(t, err)
	require.NoError(t, env.events.Append(context.Background(), TreeStreamName(nilUserID), 0,
		[]platform.NewEvent{{ID: uuid.NewString(), Type: EventTypeRootAdded, Payload: data}}))
}

func TestTreeWriter_RequestsThatRefuseTheNilTreeIDSaveNothing(t *testing.T) {
	setups := map[string]setupOf{"no such tree": emptyTree, "a saved tree": appendNilTreeRoot}
	for setup, prepare := range setups {
		for method, request := range nilTreeRequests {
			t.Run(method+", "+setup, func(t *testing.T) {
				env := newWriterEnv()
				prepare(t, env)
				before := streamEvents(t, env.events, TreeStreamName(nilUserID))
				w := NewTreeWriter(env.events, env.store, env.snapshots, newFakeWriterEngine(), refusingLocker{t})

				err := request(context.Background(), w)

				requireCode(t, err, "invalid_request")
				assert.EqualError(t, err, "tree_id is the nil UUID")
				assert.Equal(t, before, streamEvents(t, env.events, TreeStreamName(nilUserID)), "the tree's stream")
				assert.Empty(t, streamEvents(t, env.events, RefusalStreamName(nilUserID)), "the tree's refusals")
				rows, err := env.store.GetByTree(context.Background(), nilUserID)
				require.NoError(t, err)
				assert.Empty(t, rows, "the tree's rows")
			})
		}
	}
}

func TestTreeWriter_EveryExportedMethodHasANilTreeIDDecision(t *testing.T) {
	allowed := map[string]bool{"Load": true, "OnReplayProgress": true, "RecordedShape": true, "Reject": true}
	writer := reflect.TypeFor[*TreeWriter]()
	for i := range writer.NumMethod() {
		name := writer.Method(i).Name
		_, refuses := nilTreeRequests[name]
		assert.NotEqual(t, refuses, allowed[name], "%s: in nilTreeRequests=%t, in allowed=%t", name, refuses, allowed[name])
	}
}

func TestTreeWriter_LoadsASavedTreeWithTheNilID(t *testing.T) {
	env := newWriterEnv()
	appendNilTreeRoot(t, env)
	request := loadRequest()
	request.TreeID = nilUserID

	for _, load := range []string{"the load that projects the root", "a load that only replays it"} {
		w, engine := env.writer()

		res, err := w.Load(context.Background(), request)

		require.NoError(t, err, load)
		assert.Equal(t, 1, res.Nodes, load)
		pos, err := engine.GetPosition(context.Background(), nilUserID, writerRoot)
		require.NoError(t, err, load)
		assert.Equal(t, writerRoot, pos.UserID, load)
	}
}

func TestTreeWriter_RejectFindsNoTreeWhenNoneIsSavedWithTheNilID(t *testing.T) {
	env := newWriterEnv()
	w := NewTreeWriter(env.events, env.store, env.snapshots, newFakeWriterEngine(), refusingLocker{t})
	request := rejectRequest(writerChild)
	request.TreeID = nilUserID

	_, err := w.Reject(context.Background(), request)

	requireCode(t, err, "tree_not_found")
	assert.Empty(t, streamEvents(t, env.events, TreeStreamName(nilUserID)), "the tree's stream")
	assert.Empty(t, streamEvents(t, env.events, RefusalStreamName(nilUserID)), "the tree's refusals")
}

func TestTreeWriter_TheHoldingTankReadRefusesTheNilSponsorID(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeMatrix)
	w, _ := env.writer()

	_, err := w.HoldingTank(context.Background(), writerTree, ptr(nilUserID))

	requireCode(t, err, "invalid_request")
	assert.EqualError(t, err, "sponsor_id is the nil UUID")
}
