package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingTransport records all calls and returns configurable responses.
type recordingTransport struct {
	calls    []transportCall
	response json.RawMessage
	err      error
	closed   bool
}

type transportCall struct {
	op     string
	params json.RawMessage
}

func (r *recordingTransport) Call(_ context.Context, op string, params json.RawMessage) (json.RawMessage, error) {
	r.calls = append(r.calls, transportCall{op: op, params: params})
	return r.response, r.err
}

func (r *recordingTransport) Close() error {
	r.closed = true
	return nil
}

func newRecordingTransport() *recordingTransport {
	return &recordingTransport{
		response: json.RawMessage(`{"ok":true}`),
	}
}

var (
	userRoot      = testUserUUID(901)
	userChild     = testUserUUID(902)
	userNew       = testUserUUID(903)
	userLeaf      = testUserUUID(904)
	userSponsor   = testUserUUID(905)
	userRecruit   = testUserUUID(906)
	missingParent = testUserUUID(907)
)

// unitEventCounter gives every makeEvent a distinct ID. A fixed ID would
// trip MemoryTreeStore's tree_nodes_pkey mirror the moment a test pushes
// two events through one store.
var unitEventCounter uint64

func makeEvent(eventType string, payload any) platform.Event {
	data, err := json.Marshal(payload)
	if err != nil {
		panic(fmt.Errorf("makeEvent: marshal payload: %w", err))
	}
	n := atomic.AddUint64(&unitEventCounter, 1)
	return platform.Event{
		ID:      fmt.Sprintf("dddddddd-dddd-dddd-dddd-%012d", n),
		Stream:  "tree-" + consumerTree,
		Type:    eventType,
		Version: 1,
		Payload: data,
	}
}

// deliver hands ev to c from a stream that records the tree type ev's
// payload names.
func deliver(ctx context.Context, c *TreeEventConsumer, ev platform.Event) error {
	var p struct {
		TreeType string `json:"tree_type"`
	}
	// An undecodable payload is still delivered, as written.
	_ = json.Unmarshal(ev.Payload, &p)
	return c.HandleEvent(ctx, treeShape{treeType: p.TreeType}, ev)
}

func TestTreeConsumer_HandleRootAdded(t *testing.T) {
	store := NewMemoryTreeStore()
	transport := newRecordingTransport()
	engine := newEngineClientWithTransport(transport)
	consumer := NewTreeEventConsumer(store, engine)

	payload := RootAddedPayload{
		TreeID:     consumerTree,
		UserID:     userRoot,
		SponsorID:  userRoot,
		EnrolledAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	event := makeEvent(EventTypeRootAdded, payload)

	err := deliver(context.Background(), consumer, event)
	require.NoError(t, err)

	// Verify store projection.
	node, err := store.GetNode(context.Background(), consumerTree, userRoot)
	require.NoError(t, err)
	require.NotNil(t, node)
	assert.Equal(t, 0, node.Depth)
	assert.Nil(t, node.ParentID)

	// Verify engine call (add_root).
	require.Len(t, transport.calls, 1)
	assert.Equal(t, "add_root", transport.calls[0].op)
}

func TestTreeConsumer_RootAddedRejectsWrongStream(t *testing.T) {
	store := NewMemoryTreeStore()
	transport := newRecordingTransport()
	engine := newEngineClientWithTransport(transport)
	consumer := NewTreeEventConsumer(store, engine)

	payload := RootAddedPayload{
		TreeID:     consumerTree,
		UserID:     userRoot,
		SponsorID:  userRoot,
		EnrolledAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	event := makeEvent(EventTypeRootAdded, payload)
	event.Stream = "tree-other"

	err := deliver(context.Background(), consumer, event)
	require.Error(t, err)
	assert.EqualError(t, err,
		`root_added for `+userRoot+` in tree `+consumerTree+` arrived on stream "tree-other", want "tree-`+consumerTree+`"`,
		"the message names the event, the node, the tree, and both streams")

	rows, storeErr := store.GetByTree(context.Background(), consumerTree)
	require.NoError(t, storeErr)
	assert.Empty(t, rows, "no store projection for a rejected event")
	assert.Empty(t, transport.calls, "no engine call for a rejected event")
}

func TestTreeConsumer_RootAddedRejectsEmptyUserID(t *testing.T) {
	store := NewMemoryTreeStore()
	transport := newRecordingTransport()
	engine := newEngineClientWithTransport(transport)
	consumer := NewTreeEventConsumer(store, engine)

	event := makeEvent(EventTypeRootAdded, RootAddedPayload{
		TreeID:     consumerTree,
		UserID:     "",
		SponsorID:  userRoot,
		EnrolledAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	})

	err := deliver(context.Background(), consumer, event)
	require.ErrorIs(t, err, ErrUnprojectableEvent)
	assert.EqualError(t, err, `root_added in tree `+consumerTree+` has user_id "", which is not a canonical UUID`)

	rows, storeErr := store.GetByTree(context.Background(), consumerTree)
	require.NoError(t, storeErr)
	assert.Empty(t, rows, "no store projection for a rejected event")
	assert.Empty(t, transport.calls, "no engine call for a rejected event")
}

func TestTreeConsumer_HandleNodePlaced(t *testing.T) {
	store := NewMemoryTreeStore()
	transport := newRecordingTransport()
	engine := newEngineClientWithTransport(transport)
	consumer := NewTreeEventConsumer(store, engine)

	// Set up parent in store so depth can be derived.
	parent := makeNode(consumerTree, userRoot, 0, nil, nil, nil)
	require.NoError(t, store.insertNode(context.Background(), parent))

	payload := NodePlacedPayload{
		TreeID:     consumerTree,
		UserID:     userChild,
		ParentID:   userRoot,
		SponsorID:  userRoot,
		TreeType:   treeTypeUnilevel,
		EnrolledAt: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
	}
	event := makeEvent(EventTypeNodePlaced, payload)

	err := deliver(context.Background(), consumer, event)
	require.NoError(t, err)

	// Verify store projection.
	node, err := store.GetNode(context.Background(), consumerTree, userChild)
	require.NoError(t, err)
	require.NotNil(t, node)
	assert.Equal(t, userRoot, *node.ParentID)
	assert.Equal(t, 1, node.Depth)

	// Verify engine call (add_node).
	require.Len(t, transport.calls, 1)
	assert.Equal(t, "add_node", transport.calls[0].op)
}

// insertRecordingStore records the rows passed to ProjectInsert.
type insertRecordingStore struct {
	TreeStore
	inserted []TreeNodeRow
}

func (s *insertRecordingStore) ProjectInsert(ctx context.Context, node TreeNodeRow, eventVersion int64) error {
	s.inserted = append(s.inserted, node)
	return s.TreeStore.ProjectInsert(ctx, node, eventVersion)
}

func TestTreeConsumer_LeavesStoreOwnedTimestampsUnset(t *testing.T) {
	t.Run("root_added", func(t *testing.T) {
		store := &insertRecordingStore{TreeStore: NewMemoryTreeStore()}
		consumer := NewTreeEventConsumer(store, newEngineClientWithTransport(newRecordingTransport()))

		event := makeEvent(EventTypeRootAdded, RootAddedPayload{
			TreeID:     consumerTree,
			UserID:     userRoot,
			SponsorID:  userRoot,
			EnrolledAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		})
		require.NoError(t, deliver(context.Background(), consumer, event))

		require.Len(t, store.inserted, 1)
		row := store.inserted[0]
		assert.True(t, row.CreatedAt.IsZero(), "CreatedAt passed to ProjectInsert: %v", row.CreatedAt)
		assert.True(t, row.UpdatedAt.IsZero(), "UpdatedAt passed to ProjectInsert: %v", row.UpdatedAt)
	})

	t.Run("node_placed", func(t *testing.T) {
		mem := NewMemoryTreeStore()
		require.NoError(t, mem.insertNode(context.Background(),
			makeNode(consumerTree, userRoot, 0, nil, nil, nil)))
		store := &insertRecordingStore{TreeStore: mem}
		consumer := NewTreeEventConsumer(store, newEngineClientWithTransport(newRecordingTransport()))

		event := makeEvent(EventTypeNodePlaced, NodePlacedPayload{
			TreeID:     consumerTree,
			UserID:     userChild,
			ParentID:   userRoot,
			SponsorID:  userRoot,
			TreeType:   treeTypeUnilevel,
			EnrolledAt: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
		})
		require.NoError(t, deliver(context.Background(), consumer, event))

		require.Len(t, store.inserted, 1)
		row := store.inserted[0]
		assert.True(t, row.CreatedAt.IsZero(), "CreatedAt passed to ProjectInsert: %v", row.CreatedAt)
		assert.True(t, row.UpdatedAt.IsZero(), "UpdatedAt passed to ProjectInsert: %v", row.UpdatedAt)
	})
}

func TestTreeConsumer_NodePlacedRejectsWrongStream(t *testing.T) {
	store := NewMemoryTreeStore()
	transport := newRecordingTransport()
	engine := newEngineClientWithTransport(transport)
	consumer := NewTreeEventConsumer(store, engine)

	parent := makeNode(consumerTree, userRoot, 0, nil, nil, nil)
	require.NoError(t, store.insertNode(context.Background(), parent))

	payload := NodePlacedPayload{
		TreeID:     consumerTree,
		UserID:     userChild,
		ParentID:   userRoot,
		SponsorID:  userRoot,
		TreeType:   treeTypeUnilevel,
		EnrolledAt: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
	}
	event := makeEvent(EventTypeNodePlaced, payload)
	event.Stream = "tree-other"

	err := deliver(context.Background(), consumer, event)
	require.Error(t, err)
	assert.EqualError(t, err,
		`node_placed for `+userChild+` in tree `+consumerTree+` arrived on stream "tree-other", want "tree-`+consumerTree+`"`,
		"the message names the event, the node, the tree, and both streams")

	assert.Empty(t, transport.calls, "no engine call for a rejected event")
}

func TestTreeConsumer_NodePlacedRejectsEmptyUserID(t *testing.T) {
	store := NewMemoryTreeStore()
	transport := newRecordingTransport()
	engine := newEngineClientWithTransport(transport)
	consumer := NewTreeEventConsumer(store, engine)

	parent := makeNode(consumerTree, userRoot, 0, nil, nil, nil)
	require.NoError(t, store.insertNode(context.Background(), parent))

	event := makeEvent(EventTypeNodePlaced, NodePlacedPayload{
		TreeID:     consumerTree,
		UserID:     "",
		ParentID:   userRoot,
		SponsorID:  userRoot,
		TreeType:   treeTypeUnilevel,
		EnrolledAt: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
	})

	err := deliver(context.Background(), consumer, event)
	require.ErrorIs(t, err, ErrUnprojectableEvent)
	assert.EqualError(t, err, `node_placed in tree `+consumerTree+` has user_id "", which is not a canonical UUID`)

	rows, storeErr := store.GetByTree(context.Background(), consumerTree)
	require.NoError(t, storeErr)
	assert.Len(t, rows, 1, "only the seeded parent is stored")
	assert.Empty(t, transport.calls, "no engine call for a rejected event")
}

func TestTreeConsumer_HandleNodeRemoved(t *testing.T) {
	store := NewMemoryTreeStore()
	transport := newRecordingTransport()
	transport.response = json.RawMessage(`{"removed":true,"responsored":[]}`)
	engine := newEngineClientWithTransport(transport)
	consumer := NewTreeEventConsumer(store, engine)

	// Insert node first.
	node := makeNode(consumerTree, userLeaf, 1, ptr(userRoot), ptr(userRoot), nil)
	require.NoError(t, store.insertNode(context.Background(), node))

	payload := NodeRemovedPayload{
		TreeID:    consumerTree,
		UserID:    userLeaf,
		RemovedAt: time.Now(),
	}
	event := makeEvent(EventTypeNodeRemoved, payload)

	err := deliver(context.Background(), consumer, event)
	require.NoError(t, err)

	// Verify store projection (soft-deleted).
	got, err := store.GetNode(context.Background(), consumerTree, userLeaf)
	require.NoError(t, err)
	assert.Nil(t, got, "node should be soft-deleted")

	// Verify engine call (remove_node).
	require.Len(t, transport.calls, 1)
	assert.Equal(t, "remove_node", transport.calls[0].op)
}

func TestTreeConsumer_NodeRemovedRejectsWrongStream(t *testing.T) {
	store := NewMemoryTreeStore()
	transport := newRecordingTransport()
	transport.response = json.RawMessage(`{"removed":true,"responsored":[]}`)
	engine := newEngineClientWithTransport(transport)
	consumer := NewTreeEventConsumer(store, engine)

	node := makeNode(consumerTree, userLeaf, 1, ptr(userRoot), ptr(userRoot), nil)
	require.NoError(t, store.insertNode(context.Background(), node))

	payload := NodeRemovedPayload{
		TreeID:    consumerTree,
		UserID:    userLeaf,
		RemovedAt: time.Now(),
	}
	event := makeEvent(EventTypeNodeRemoved, payload)
	event.Stream = "tree-other"

	err := deliver(context.Background(), consumer, event)
	require.Error(t, err)
	assert.EqualError(t, err,
		`node_removed for `+userLeaf+` in tree `+consumerTree+` arrived on stream "tree-other", want "tree-`+consumerTree+`"`,
		"the message names the event, the node, the tree, and both streams")

	assert.Empty(t, transport.calls, "no engine call for a rejected event")

	got, storeErr := store.GetNode(context.Background(), consumerTree, userLeaf)
	require.NoError(t, storeErr)
	assert.NotNil(t, got, "the existing row must survive a rejected removal")
}

func TestTreeConsumer_NodePlacedMissingParent(t *testing.T) {
	store := NewMemoryTreeStore()
	transport := newRecordingTransport()
	engine := newEngineClientWithTransport(transport)
	consumer := NewTreeEventConsumer(store, engine)

	// No parent in store — should error, not silently default to depth 0.
	payload := NodePlacedPayload{
		TreeID:     consumerTree,
		UserID:     userChild,
		ParentID:   missingParent,
		SponsorID:  missingParent,
		TreeType:   treeTypeUnilevel,
		EnrolledAt: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
	}
	event := makeEvent(EventTypeNodePlaced, payload)

	err := deliver(context.Background(), consumer, event)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "parent node "+missingParent+" not found")
	assert.Empty(t, transport.calls, "engine should not be called when parent is missing")
}

func TestTreeConsumer_NodePlacedGateRejections(t *testing.T) {
	valid := func() NodePlacedPayload {
		pos := 1
		return NodePlacedPayload{
			TreeID:     consumerTree,
			UserID:     userChild,
			ParentID:   userRoot,
			SponsorID:  userRoot,
			Position:   &pos,
			TreeType:   treeTypeMatrix,
			EnrolledAt: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
		}
	}
	neg := -1
	two := 2
	big := 256

	cases := []struct {
		name    string
		mutate  func(*NodePlacedPayload)
		stream  string // non-empty overrides the event's stream
		shape   string // non-empty is the tree type the stream records
		wantErr string
	}{
		{name: "missing tree_type", mutate: func(p *NodePlacedPayload) { p.TreeType = "" }, shape: treeTypeMatrix,
			wantErr: `has tree_type "", and the stream records tree type matrix`},
		{name: "unknown tree_type", mutate: func(p *NodePlacedPayload) { p.TreeType = "boardplan" }, shape: treeTypeMatrix,
			wantErr: `has tree_type "boardplan", and the stream records tree type matrix`},
		{name: "wrong-case tree_type", mutate: func(p *NodePlacedPayload) { p.TreeType = "Matrix" }, shape: treeTypeMatrix,
			wantErr: `has tree_type "Matrix", and the stream records tree type matrix`},
		{name: "matrix nil position", mutate: func(p *NodePlacedPayload) { p.Position = nil }, wantErr: "has no position"},
		{name: "matrix negative position", mutate: func(p *NodePlacedPayload) { p.Position = &neg }, wantErr: "negative position -1"},
		{name: "matrix position above u8 ceiling", mutate: func(p *NodePlacedPayload) { p.Position = &big }, wantErr: "above the 255 slot ceiling"},
		{name: "binary nil position", mutate: func(p *NodePlacedPayload) { p.TreeType = treeTypeBinary; p.Position = nil }, wantErr: "needs position 0 or 1"},
		{name: "binary negative position", mutate: func(p *NodePlacedPayload) { p.TreeType = treeTypeBinary; p.Position = &neg }, wantErr: "negative position -1"},
		{name: "binary position 2", mutate: func(p *NodePlacedPayload) { p.TreeType = treeTypeBinary; p.Position = &two }, wantErr: "needs position 0 or 1"},
		{name: "unilevel negative position", mutate: func(p *NodePlacedPayload) { p.TreeType = treeTypeUnilevel; p.Position = &neg }, wantErr: "negative position -1"},
		{name: "unilevel non-nil position", mutate: func(p *NodePlacedPayload) { p.TreeType = treeTypeUnilevel; p.Position = &two }, wantErr: "unilevel trees have no slots"},
		{name: "stream mismatch", mutate: func(p *NodePlacedPayload) {}, stream: "tree-other", wantErr: `arrived on stream "tree-other"`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := NewMemoryTreeStore()
			transport := newRecordingTransport()
			engine := newEngineClientWithTransport(transport)
			consumer := NewTreeEventConsumer(store, engine)

			payload := valid()
			tc.mutate(&payload)
			event := makeEvent(EventTypeNodePlaced, payload)
			if tc.stream != "" {
				event.Stream = tc.stream
			}

			var err error
			if tc.shape != "" {
				err = consumer.HandleEvent(context.Background(), treeShape{treeType: tc.shape}, event)
			} else {
				err = deliver(context.Background(), consumer, event)
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
			assert.Contains(t, err.Error(), payload.UserID, "error names the node")
			assert.Contains(t, err.Error(), "in tree "+payload.TreeID, "error names the tree")

			rows, storeErr := store.GetByTree(context.Background(), consumerTree)
			require.NoError(t, storeErr)
			assert.Empty(t, rows, "no store projection for a rejected event")
			assert.Empty(t, transport.calls, "no engine call for a rejected event")
		})
	}
}

func TestTreeConsumer_NodePlacedGateAccepts(t *testing.T) {
	// The reject table above pins what the gate refuses. This pins what it
	// lets through, so a botched bound (e.g. >= for >) fails a test instead
	// of silently rejecting every valid placement. No engine-op assertions:
	// dispatch shape is covered by the routing tests, not the gate.
	zero, one := 0, 1
	cases := []struct {
		name     string
		treeType string
		position *int
	}{
		{name: "unilevel without position", treeType: treeTypeUnilevel, position: nil},
		{name: "binary at position 0", treeType: treeTypeBinary, position: &zero},
		{name: "binary at position 1", treeType: treeTypeBinary, position: &one},
		{name: "matrix at position 0", treeType: treeTypeMatrix, position: &zero},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := NewMemoryTreeStore()
			transport := newRecordingTransport()
			engine := newEngineClientWithTransport(transport)
			consumer := NewTreeEventConsumer(store, engine)

			parent := makeNode(consumerTree, userRoot, 0, nil, nil, nil)
			require.NoError(t, store.insertNode(context.Background(), parent))

			payload := NodePlacedPayload{
				TreeID: consumerTree, UserID: userChild,
				ParentID: userRoot, SponsorID: userRoot,
				Position: tc.position, TreeType: tc.treeType,
				EnrolledAt: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
			}
			require.NoError(t, deliver(context.Background(), consumer, makeEvent(EventTypeNodePlaced, payload)))

			node, err := store.GetNode(context.Background(), consumerTree, userChild)
			require.NoError(t, err)
			require.NotNil(t, node, "accepted event projects to the store")
			require.Len(t, transport.calls, 1, "accepted event reaches the engine")
		})
	}
}

func TestTreeConsumer_MatrixNodePlacedRoutesThroughAddNodeAt(t *testing.T) {
	store := NewMemoryTreeStore()
	transport := newRecordingTransport()
	engine := newEngineClientWithTransport(transport)
	consumer := NewTreeEventConsumer(store, engine)

	parent := makeNode(consumerTree, userRoot, 0, nil, nil, nil)
	require.NoError(t, store.insertNode(context.Background(), parent))

	pos := 2
	payload := NodePlacedPayload{
		TreeID:     consumerTree,
		UserID:     userChild,
		ParentID:   userRoot,
		SponsorID:  userSponsor, // differs from parent so a transposition is visible
		Position:   &pos,
		TreeType:   treeTypeMatrix,
		EnrolledAt: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
	}
	require.NoError(t, deliver(context.Background(), consumer, makeEvent(EventTypeNodePlaced, payload)))

	// Store projection carries the event's placement.
	node, err := store.GetNode(context.Background(), consumerTree, userChild)
	require.NoError(t, err)
	require.NotNil(t, node)
	assert.Equal(t, userRoot, *node.ParentID)
	assert.Equal(t, userSponsor, *node.SponsorID)
	assert.Equal(t, 2, *node.Position)

	// Engine got add_node_at with the same values, at the wire level.
	// Asserting raw params is the transposition catch: parent and sponsor
	// are both strings, so a swap compiles and only this notices.
	require.Len(t, transport.calls, 1)
	assert.Equal(t, "add_node_at", transport.calls[0].op)

	var params map[string]any
	require.NoError(t, json.Unmarshal(transport.calls[0].params, &params))
	assert.Equal(t, consumerTree, params["structure"])
	assert.Equal(t, userChild, params["user_id"])
	assert.Equal(t, userRoot, params["parent_id"])
	assert.Equal(t, userSponsor, params["sponsor_id"])
	assert.Equal(t, float64(2), params["position"])
	assert.Equal(t, float64(payload.EnrolledAt.Unix()), params["enrolled_at"])
}

func TestTreeConsumer_UnilevelAndBinaryDispatchUnchanged(t *testing.T) {
	cases := []struct {
		name         string
		treeType     string
		position     *int
		wantPosition bool
	}{
		{name: "unilevel has no position", treeType: treeTypeUnilevel, position: nil, wantPosition: false},
		{name: "binary carries its position", treeType: treeTypeBinary, position: intPtr(1), wantPosition: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := NewMemoryTreeStore()
			transport := newRecordingTransport()
			engine := newEngineClientWithTransport(transport)
			consumer := NewTreeEventConsumer(store, engine)

			parent := makeNode(consumerTree, userRoot, 0, nil, nil, nil)
			require.NoError(t, store.insertNode(context.Background(), parent))

			// Sponsor differs from parent so a transposition at the AddNode
			// call site is visible in the wire params, mirroring the matrix
			// routing test. EngineClient pins its internal mapping; call
			// sites need their own assertion (engine_client.go).
			payload := NodePlacedPayload{
				TreeID: consumerTree, UserID: userChild,
				ParentID: userRoot, SponsorID: userSponsor,
				Position: tc.position, TreeType: tc.treeType,
				EnrolledAt: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
			}
			require.NoError(t, deliver(context.Background(), consumer, makeEvent(EventTypeNodePlaced, payload)))

			require.Len(t, transport.calls, 1)
			assert.Equal(t, "add_node", transport.calls[0].op)

			var params map[string]any
			require.NoError(t, json.Unmarshal(transport.calls[0].params, &params))
			assert.Equal(t, userRoot, params["parent_id"])
			assert.Equal(t, userSponsor, params["sponsor_id"])
			_, hasPosition := params["position"]
			assert.Equal(t, tc.wantPosition, hasPosition)
			if tc.wantPosition {
				assert.Equal(t, float64(1), params["position"])
			}
		})
	}
}

func TestTreeConsumer_MatrixStoreProjectionPrecedesEngine(t *testing.T) {
	store := NewMemoryTreeStore()
	transport := newFailNTransport(10) // engine always fails
	engine := newEngineClientWithTransport(transport)
	consumer := NewTreeEventConsumer(store, engine)
	consumer.retryDelay = 0 // ordering is the behavior under test, not retry pacing

	parent := makeNode(consumerTree, userRoot, 0, nil, nil, nil)
	require.NoError(t, store.insertNode(context.Background(), parent))

	pos := 0
	payload := NodePlacedPayload{
		TreeID: consumerTree, UserID: userChild,
		ParentID: userRoot, SponsorID: userRoot,
		Position: &pos, TreeType: treeTypeMatrix,
		EnrolledAt: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
	}
	err := deliver(context.Background(), consumer, makeEvent(EventTypeNodePlaced, payload))
	require.Error(t, err, "engine failure surfaces after retries")

	node, storeErr := store.GetNode(context.Background(), consumerTree, userChild)
	require.NoError(t, storeErr)
	require.NotNil(t, node, "store projection lands before the engine call (ADR-021)")

	// Retry exhaustion counts are TestTreeConsumer_EngineRetriesExhausted's
	// behavior; this test owns ordering, plus the fact that the matrix arm
	// is wrapped in withRetry at all (more than one call proves the wrapper
	// without pinning its arithmetic).
	require.NotEmpty(t, transport.calls)
	assert.Equal(t, "add_node_at", transport.calls[0].op)
	assert.Greater(t, len(transport.calls), 1, "matrix dispatch goes through withRetry")
}

func TestTreeConsumer_ContextCancellation(t *testing.T) {
	store := NewMemoryTreeStore()
	transport := newFailNTransport(10) // Fail all attempts.
	engine := newEngineClientWithTransport(transport)
	consumer := NewTreeEventConsumer(store, engine)
	consumer.retryDelay = 500 * time.Millisecond // Slow enough to cancel during wait.

	payload := RootAddedPayload{
		TreeID:     consumerTree,
		UserID:     userRoot,
		SponsorID:  userRoot,
		EnrolledAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	event := makeEvent(EventTypeRootAdded, payload)

	ctx, cancel := context.WithCancel(context.Background())
	// Cancel after a short delay so we interrupt the retry wait.
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()

	err := deliver(ctx, consumer, event)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cancelled")

	// Should have been interrupted before exhausting all retries.
	assert.Less(t, len(transport.calls), 3, "should not exhaust all retries when cancelled")
}

func TestTreeConsumer_UnknownEventType(t *testing.T) {
	store := NewMemoryTreeStore()
	transport := newRecordingTransport()
	engine := newEngineClientWithTransport(transport)
	consumer := NewTreeEventConsumer(store, engine)

	event := makeEvent("tree.unknown", map[string]string{"foo": "bar"})

	err := deliver(context.Background(), consumer, event)
	require.NoError(t, err, "unknown event types should be silently ignored")
	assert.Empty(t, transport.calls)
}

// failNTransport fails the first N calls, then succeeds.
type failNTransport struct {
	failCount int
	maxFails  int
	response  json.RawMessage
	calls     []transportCall
}

func newFailNTransport(maxFails int) *failNTransport {
	return &failNTransport{
		maxFails: maxFails,
		response: json.RawMessage(`{"ok":true}`),
	}
}

func (f *failNTransport) Call(_ context.Context, op string, params json.RawMessage) (json.RawMessage, error) {
	f.calls = append(f.calls, transportCall{op: op, params: params})
	f.failCount++
	if f.failCount <= f.maxFails {
		return nil, fmt.Errorf("simulated engine failure %d", f.failCount)
	}
	return f.response, nil
}

func (f *failNTransport) Close() error { return nil }

func TestTreeConsumer_EngineRetry(t *testing.T) {
	store := NewMemoryTreeStore()
	transport := newFailNTransport(1) // Fail first call, succeed on retry.
	engine := newEngineClientWithTransport(transport)
	consumer := NewTreeEventConsumer(store, engine)

	payload := RootAddedPayload{
		TreeID:     consumerTree,
		UserID:     userRoot,
		SponsorID:  userRoot,
		EnrolledAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	event := makeEvent(EventTypeRootAdded, payload)

	err := deliver(context.Background(), consumer, event)
	require.NoError(t, err)

	// Store should have been written (happens before engine call).
	node, err := store.GetNode(context.Background(), consumerTree, userRoot)
	require.NoError(t, err)
	require.NotNil(t, node)

	// Engine should have been called twice (initial + 1 retry).
	assert.Len(t, transport.calls, 2)
}

func TestTreeConsumer_EngineRetriesExhausted(t *testing.T) {
	store := NewMemoryTreeStore()
	transport := newFailNTransport(10) // Fail all retries.
	engine := newEngineClientWithTransport(transport)
	consumer := NewTreeEventConsumer(store, engine)

	payload := RootAddedPayload{
		TreeID:     consumerTree,
		UserID:     userRoot,
		SponsorID:  userRoot,
		EnrolledAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	event := makeEvent(EventTypeRootAdded, payload)

	err := deliver(context.Background(), consumer, event)
	require.Error(t, err, "should return error when retries exhausted")

	// Store should have been written despite engine failure.
	node, err := store.GetNode(context.Background(), consumerTree, userRoot)
	require.NoError(t, err)
	require.NotNil(t, node, "store projection should succeed even when engine fails")

	// Engine should have been called maxRetries+1 times (initial + retries).
	assert.Len(t, transport.calls, 3, "1 initial + 2 retries = 3 calls")
}

// --- Malformed payload tests ---

func TestTreeConsumer_MalformedRootAdded(t *testing.T) {
	store := NewMemoryTreeStore()
	transport := newRecordingTransport()
	engine := newEngineClientWithTransport(transport)
	consumer := NewTreeEventConsumer(store, engine)

	event := platform.Event{
		ID:      "00000000-0000-0000-0000-000000000001",
		Stream:  "tree-" + consumerTree,
		Type:    EventTypeRootAdded,
		Version: 1,
		Payload: json.RawMessage(`{not json}`),
	}

	err := deliver(context.Background(), consumer, event)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unmarshal root_added payload")
	assert.Empty(t, transport.calls, "engine should not be called on bad payload")
}

func TestTreeConsumer_MalformedNodePlaced(t *testing.T) {
	store := NewMemoryTreeStore()
	transport := newRecordingTransport()
	engine := newEngineClientWithTransport(transport)
	consumer := NewTreeEventConsumer(store, engine)

	event := platform.Event{
		ID:      "00000000-0000-0000-0000-000000000001",
		Stream:  "tree-" + consumerTree,
		Type:    EventTypeNodePlaced,
		Version: 1,
		Payload: json.RawMessage(`{not json}`),
	}

	err := deliver(context.Background(), consumer, event)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unmarshal node_placed payload")
	assert.Empty(t, transport.calls, "engine should not be called on bad payload")
}

func TestTreeConsumer_MalformedNodeRemoved(t *testing.T) {
	store := NewMemoryTreeStore()
	transport := newRecordingTransport()
	engine := newEngineClientWithTransport(transport)
	consumer := NewTreeEventConsumer(store, engine)

	event := platform.Event{
		ID:      "00000000-0000-0000-0000-000000000001",
		Stream:  "tree-" + consumerTree,
		Type:    EventTypeNodeRemoved,
		Version: 1,
		Payload: json.RawMessage(`{not json}`),
	}

	err := deliver(context.Background(), consumer, event)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unmarshal node_removed payload")
	assert.Empty(t, transport.calls, "engine should not be called on bad payload")
}

func TestTreeConsumer_NilPayload(t *testing.T) {
	store := NewMemoryTreeStore()
	transport := newRecordingTransport()
	engine := newEngineClientWithTransport(transport)
	consumer := NewTreeEventConsumer(store, engine)

	event := platform.Event{
		ID:      "00000000-0000-0000-0000-000000000001",
		Stream:  "tree-" + consumerTree,
		Type:    EventTypeRootAdded,
		Version: 1,
		Payload: nil,
	}

	err := deliver(context.Background(), consumer, event)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unmarshal root_added payload")
	assert.Empty(t, transport.calls, "engine should not be called on nil payload")
}

// newRetryTestConsumer builds a consumer with no retry delay, so the retry
// tests do not spend maxRetries * retryDelay sleeping.
func newRetryTestConsumer() *TreeEventConsumer {
	c := NewTreeEventConsumer(NewMemoryTreeStore(), &stubMutator{})
	c.retryDelay = 0
	return c
}

func TestWithRetry_DoesNotReconcileOnFirstSuccess(t *testing.T) {
	c := newRetryTestConsumer()
	reconcileCalls := 0

	err := c.withRetry(context.Background(), "add_node", "tree-42", "user-99",
		func() error { return nil },
		func(context.Context, error) (reconcileOutcome, error) {
			reconcileCalls++
			return reconcileNotApplicable, nil
		})

	require.NoError(t, err)
	assert.Equal(t, 0, reconcileCalls, "reconcile must not run when fn succeeds")
}

func TestWithRetry_ConvergedStopsAndSucceeds(t *testing.T) {
	c := newRetryTestConsumer()
	attempts := 0

	err := c.withRetry(context.Background(), "add_node", "tree-42", "user-99",
		func() error { attempts++; return errors.New("USER_ALREADY_EXISTS") },
		func(context.Context, error) (reconcileOutcome, error) {
			return reconcileConverged, nil
		})

	require.NoError(t, err, "a mutation the engine already applied is not a failure")
	assert.Equal(t, 1, attempts, "converged must not retry")
}

func TestWithRetry_DivergedReturnsTheReconcileError(t *testing.T) {
	c := newRetryTestConsumer()
	attempts := 0
	divergence := errors.New("engine holds a different parent")

	err := c.withRetry(context.Background(), "add_node", "tree-42", "user-99",
		func() error { attempts++; return errors.New("USER_ALREADY_EXISTS") },
		func(context.Context, error) (reconcileOutcome, error) {
			return reconcileDiverged, divergence
		})

	require.ErrorIs(t, err, divergence)
	assert.Equal(t, 1, attempts, "divergence is not retryable")
}

// A handler returning diverged with no error would otherwise make withRetry
// return nil, so the consumer would report success for the one outcome that
// means the store and the engine disagree.
func TestWithRetry_DivergedWithoutAnErrorStillFails(t *testing.T) {
	c := newRetryTestConsumer()
	attempts := 0

	err := c.withRetry(context.Background(), "add_node", "tree-42", "user-99",
		func() error { attempts++; return errors.New("USER_ALREADY_EXISTS") },
		func(context.Context, error) (reconcileOutcome, error) {
			return reconcileDiverged, nil
		})

	assert.Equal(t, 1, attempts, "divergence is not retryable, synthesised error or not")
	require.Error(t, err, "diverged must never read as success")
	assert.Contains(t, err.Error(), "add_node")
	assert.Contains(t, err.Error(), "tree-42")
	assert.Contains(t, err.Error(), "user-99")
}

func TestWithRetry_UnrecognisedOutcomeStopsAndFails(t *testing.T) {
	c := newRetryTestConsumer()
	attempts := 0
	engineErr := errors.New("USER_ALREADY_EXISTS")

	err := c.withRetry(context.Background(), "add_node", "tree-42", "user-99",
		func() error { attempts++; return engineErr },
		func(context.Context, error) (reconcileOutcome, error) {
			return reconcileOutcome(99), errors.New("closure reason")
		})

	require.ErrorIs(t, err, engineErr)
	assert.Contains(t, err.Error(), "unrecognised outcome 99")
	assert.Contains(t, err.Error(), "closure reason", "the closure's own error is kept")
	assert.Equal(t, 1, attempts, "an unrecognised outcome is not retried")
}

func TestWithRetry_NotApplicableRetriesAndReportsTheEngineError(t *testing.T) {
	c := newRetryTestConsumer()
	attempts := 0
	engineErr := errors.New("PIPE_DESYNC")

	err := c.withRetry(context.Background(), "add_node", "tree-42", "user-99",
		func() error { attempts++; return engineErr },
		func(context.Context, error) (reconcileOutcome, error) {
			return reconcileNotApplicable, nil
		})

	require.ErrorIs(t, err, engineErr)
	assert.Equal(t, c.maxRetries+1, attempts)
}

// The inconclusive case is why there are four outcomes rather than three. An
// inspection that could not answer must not be read as divergence, and the
// error the caller sees has to name the mutation that failed rather than the
// inspection that could not check it.
func TestWithRetry_InconclusiveRetriesAndReportsTheEngineError(t *testing.T) {
	c := newRetryTestConsumer()
	attempts := 0
	engineErr := errors.New("USER_ALREADY_EXISTS")
	inspectErr := errors.New("get_position timed out")

	err := c.withRetry(context.Background(), "add_node", "tree-42", "user-99",
		func() error { attempts++; return engineErr },
		func(context.Context, error) (reconcileOutcome, error) {
			return reconcileInconclusive, inspectErr
		})

	assert.Equal(t, c.maxRetries+1, attempts, "an inconclusive inspection retries")
	require.ErrorIs(t, err, engineErr, "the caller is told what failed to apply")
	assert.NotErrorIs(t, err, inspectErr, "not what failed to inspect")
}

func TestWithRetry_ReconcileSeesTheEngineError(t *testing.T) {
	c := newRetryTestConsumer()
	engineErr := errors.New("USER_ALREADY_EXISTS")
	var seen error

	_ = c.withRetry(context.Background(), "add_node", "tree-42", "user-99",
		func() error { return engineErr },
		func(_ context.Context, err error) (reconcileOutcome, error) {
			seen = err
			return reconcileDiverged, errors.New("x")
		})

	assert.ErrorIs(t, seen, engineErr, "reconcile decides from the error fn returned")
}

func TestWithRetry_NilReconcileKeepsTheOldBehavior(t *testing.T) {
	c := newRetryTestConsumer()
	attempts := 0
	engineErr := errors.New("boom")

	err := c.withRetry(context.Background(), "add_node", "tree-42", "user-99",
		func() error { attempts++; return engineErr }, nil)

	require.ErrorIs(t, err, engineErr)
	assert.Equal(t, c.maxRetries+1, attempts)
}

// Gating the reconcile call to the first attempt leaves every other test in
// this file green, so nothing else observes that it runs on later ones.
func TestWithRetry_ReconcileRunsOnEveryFailedAttempt(t *testing.T) {
	c := newRetryTestConsumer()
	reconcileCalls := 0

	err := c.withRetry(context.Background(), "add_node", "tree-42", "user-99",
		func() error { return errors.New("PIPE_DESYNC") },
		func(context.Context, error) (reconcileOutcome, error) {
			reconcileCalls++
			return reconcileNotApplicable, nil
		})

	require.Error(t, err)
	assert.Equal(t, c.maxRetries+1, reconcileCalls, "every failed attempt is inspected, not just the first")
}

// The lost-reply case the ticket exists for. Attempt 0 fails in transit and
// reconcile cannot speak to it; attempt 1 reports USER_ALREADY_EXISTS because
// attempt 0 actually landed, and reconcile converges.
func TestWithRetry_ConvergesOnALaterAttempt(t *testing.T) {
	c := newRetryTestConsumer()
	attempts := 0

	err := c.withRetry(context.Background(), "add_node", "tree-42", "user-99",
		func() error {
			attempts++
			if attempts == 1 {
				return errors.New("PIPE_DESYNC")
			}
			return errors.New("USER_ALREADY_EXISTS")
		},
		func(_ context.Context, err error) (reconcileOutcome, error) {
			if err.Error() == "USER_ALREADY_EXISTS" {
				return reconcileConverged, nil
			}
			return reconcileNotApplicable, nil
		})

	require.NoError(t, err, "the mutation landed; the reply was lost")
	assert.Equal(t, 2, attempts)
}

// A cancelled context cannot carry an inspection RPC, and consulting reconcile
// anyway fills the ERROR log on every clean shutdown.
func TestWithRetry_DoesNotReconcileOnACancelledContext(t *testing.T) {
	c := newRetryTestConsumer()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	reconcileCalls := 0

	err := c.withRetry(ctx, "add_node", "tree-42", "user-99",
		func() error { return errors.New("PIPE_DESYNC") },
		func(context.Context, error) (reconcileOutcome, error) {
			reconcileCalls++
			return reconcileNotApplicable, nil
		})

	require.Error(t, err)
	assert.Equal(t, 0, reconcileCalls, "nothing is inspected once the context is done")
}

func TestIsEngineCode(t *testing.T) {
	tests := []struct {
		name string
		err  error
		code string
		want bool
	}{
		{
			name: "bare EngineError with the code",
			err:  &EngineError{Code: engineCodeUserNotFound, Message: "no such user"},
			code: engineCodeUserNotFound,
			want: true,
		},
		{
			name: "bare EngineError with a different code",
			err:  &EngineError{Code: engineCodeUserAlreadyExists, Message: "taken"},
			code: engineCodeUserNotFound,
			want: false,
		},
		{
			// The transport returns a bare EngineError and nothing between it
			// and reconcile wraps it, so the first row is the live shape. This
			// row exists so a caller need not know that. A type assertion in
			// place of errors.As passes every other row and fails this one.
			name: "wrapped EngineError with the code",
			err:  fmt.Errorf("engine add_node failed after 2 retries: %w", &EngineError{Code: engineCodeUserAlreadyExists}),
			code: engineCodeUserAlreadyExists,
			want: true,
		},
		{
			name: "twice-wrapped EngineError with the code",
			err: fmt.Errorf("handle node_placed: %w",
				fmt.Errorf("engine add_node failed: %w", &EngineError{Code: engineCodeRootAlreadyExists})),
			code: engineCodeRootAlreadyExists,
			want: true,
		},
		{
			name: "wrapped EngineError with a different code",
			err:  fmt.Errorf("engine add_node failed: %w", &EngineError{Code: engineCodeUserAlreadyExists}),
			code: engineCodeUserNotFound,
			want: false,
		},
		{
			// The message carries the code text, so a Contains-style check
			// would say true here.
			name: "plain error whose text names the code",
			err:  errors.New("engine error [USER_NOT_FOUND]: no such user"),
			code: engineCodeUserNotFound,
			want: false,
		},
		{
			name: "nil error",
			err:  nil,
			code: engineCodeUserNotFound,
			want: false,
		},
		{
			name: "empty code matches nothing",
			err:  &EngineError{Code: engineCodeUserNotFound},
			code: "",
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, isEngineCode(tt.err, tt.code))
		})
	}
}

const (
	// Hex letters, not just digits. strings.ToUpper on an all-digit uuid is
	// a no-op, so the case-difference row would compare a string with itself.
	posUser    = "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa"
	posParent  = "bbbbbbbb-2222-4222-8222-bbbbbbbbbbbb"
	posSponsor = "cccccccc-3333-4333-8333-cccccccccccc"
	posOther   = "dddddddd-4444-4444-8444-dddddddddddd"
	posTree    = "eeeeeeee-5555-4555-8555-eeeeeeeeeeee"
)

var posEnrolled = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

// enginePos builds the engine's view of a placed node, matching payloadFor.
func enginePos(mutate func(*EnginePosition)) *EnginePosition {
	p := &EnginePosition{
		UserID:        posUser,
		ParentUserID:  ptr(posParent),
		SponsorUserID: ptr(posSponsor),
		Position:      1,
		Depth:         2,
		EnrolledAt:    posEnrolled.Unix(),
	}
	if mutate != nil {
		mutate(p)
	}
	return p
}

// storedRow is the projected row the engine's view is compared against. Only
// the fields that comparison reads are set.
func storedRow(depth int, sponsor *string) *TreeNodeRow {
	return storedAt(depth, sponsor, intPtr(1))
}

// storedAt is storedRow with an explicit position.
func storedAt(depth int, sponsor *string, position *int) *TreeNodeRow {
	return &TreeNodeRow{
		TreeID:    posTree,
		UserID:    posUser,
		ParentID:  ptr(posParent),
		SponsorID: sponsor,
		Position:  position,
		Depth:     depth,
	}
}

func payloadFor(treeType string, position *int) NodePlacedPayload {
	return NodePlacedPayload{
		TreeID:     posTree,
		UserID:     posUser,
		ParentID:   posParent,
		SponsorID:  posSponsor,
		Position:   position,
		TreeType:   treeType,
		EnrolledAt: posEnrolled,
	}
}

func TestPositionMatchesProjection(t *testing.T) {
	tests := []struct {
		name    string
		pos     *EnginePosition
		payload NodePlacedPayload
		stored  *TreeNodeRow
		want    bool
	}{
		{
			// Unilevel events carry no position and the gate in
			// handleNodePlaced refuses one, so the engine's Position, which is
			// an int and always holds a value, has nothing to be compared
			// against. Comparing it would fail every unilevel redelivery.
			name:    "unilevel matches without comparing position",
			pos:     enginePos(func(p *EnginePosition) { p.Position = 7 }),
			payload: payloadFor(treeTypeUnilevel, nil),
			stored:  storedRow(2, ptr(posSponsor)),
			want:    true,
		},
		{
			// Skipping position must not mean skipping the rest. Returning
			// true for unilevel straight after the nil guard passes every
			// other row in this table.
			name:    "unilevel with a different parent does not match",
			pos:     enginePos(func(p *EnginePosition) { p.ParentUserID = ptr(posOther) }),
			payload: payloadFor(treeTypeUnilevel, nil),
			stored:  storedRow(2, ptr(posSponsor)),
			want:    false,
		},
		{
			name:    "unilevel with a different enrolled_at does not match",
			pos:     enginePos(func(p *EnginePosition) { p.EnrolledAt = posEnrolled.Unix() + 1 }),
			payload: payloadFor(treeTypeUnilevel, nil),
			stored:  storedRow(2, ptr(posSponsor)),
			want:    false,
		},
		{
			name:    "unilevel with a different depth does not match",
			pos:     enginePos(nil),
			payload: payloadFor(treeTypeUnilevel, nil),
			stored:  storedRow(9, ptr(posSponsor)),
			want:    false,
		},
		{
			// The position rule names unilevel rather than naming binary and
			// matrix, so a fourth tree type is compared rather than skipped.
			// It then fails for want of a position.
			name:    "an unknown tree type is compared, not skipped",
			pos:     enginePos(nil),
			payload: payloadFor("board", nil),
			stored:  storedAt(2, ptr(posSponsor), nil),
			want:    false,
		},
		{
			// The engine only ever receives EnrolledAt.Unix(), so a second is
			// the finest resolution it holds. Comparing more precisely would
			// make every redelivery diverge.
			name: "sub-second precision is below what the engine holds",
			pos:  enginePos(nil),
			payload: func() NodePlacedPayload {
				p := payloadFor(treeTypeBinary, intPtr(1))
				p.EnrolledAt = posEnrolled.Add(500 * time.Millisecond)
				return p
			}(),
			stored: storedRow(2, ptr(posSponsor)),
			want:   true,
		},
		{
			name:    "binary matches",
			pos:     enginePos(nil),
			payload: payloadFor(treeTypeBinary, intPtr(1)),
			stored:  storedRow(2, ptr(posSponsor)),
			want:    true,
		},
		{
			name:    "matrix matches",
			pos:     enginePos(func(p *EnginePosition) { p.Position = 5 }),
			payload: payloadFor(treeTypeMatrix, intPtr(5)),
			stored:  storedAt(2, ptr(posSponsor), intPtr(5)),
			want:    true,
		},
		{
			name:    "the same uuid spelled in a different case matches",
			pos:     enginePos(func(p *EnginePosition) { p.UserID = strings.ToUpper(posUser) }),
			payload: payloadFor(treeTypeBinary, intPtr(1)),
			stored:  storedRow(2, ptr(posSponsor)),
			want:    true,
		},
		{
			name:    "a different user does not match",
			pos:     enginePos(func(p *EnginePosition) { p.UserID = posOther }),
			payload: payloadFor(treeTypeBinary, intPtr(1)),
			stored:  storedRow(2, ptr(posSponsor)),
			want:    false,
		},
		{
			name:    "a different parent does not match",
			pos:     enginePos(func(p *EnginePosition) { p.ParentUserID = ptr(posOther) }),
			payload: payloadFor(treeTypeBinary, intPtr(1)),
			stored:  storedRow(2, ptr(posSponsor)),
			want:    false,
		},
		{
			name:    "a sponsor the row does not name does not match",
			pos:     enginePos(func(p *EnginePosition) { p.SponsorUserID = ptr(posOther) }),
			payload: payloadFor(treeTypeBinary, intPtr(1)),
			stored:  storedRow(2, ptr(posSponsor)),
			want:    false,
		},
		{
			name:    "a different depth does not match",
			pos:     enginePos(nil),
			payload: payloadFor(treeTypeBinary, intPtr(1)),
			stored:  storedRow(3, ptr(posSponsor)),
			want:    false,
		},
		{
			name:    "a different enrolled_at does not match",
			pos:     enginePos(func(p *EnginePosition) { p.EnrolledAt = posEnrolled.Unix() + 1 }),
			payload: payloadFor(treeTypeBinary, intPtr(1)),
			stored:  storedRow(2, ptr(posSponsor)),
			want:    false,
		},
		{
			name:    "a different position does not match for binary",
			pos:     enginePos(func(p *EnginePosition) { p.Position = 0 }),
			payload: payloadFor(treeTypeBinary, intPtr(0)),
			stored:  storedRow(2, ptr(posSponsor)),
			want:    false,
		},
		{
			name:    "a different position does not match for matrix",
			pos:     enginePos(func(p *EnginePosition) { p.Position = 4 }),
			payload: payloadFor(treeTypeMatrix, intPtr(5)),
			stored:  storedRow(2, ptr(posSponsor)),
			want:    false,
		},
		{
			// Sponsor is read from the row, not the event. Removing a
			// sponsor re-sponsors their recruits in both the engine and the
			// store, and the placing event still names the original.
			// Comparing against the event would call this diverged.
			name:    "a re-sponsored node still matches its row",
			pos:     enginePos(func(p *EnginePosition) { p.SponsorUserID = ptr(posOther) }),
			payload: payloadFor(treeTypeBinary, intPtr(1)),
			stored:  storedRow(2, ptr(posOther)),
			want:    true,
		},
		{
			name:    "no stored row does not match",
			pos:     enginePos(nil),
			payload: payloadFor(treeTypeBinary, intPtr(1)),
			stored:  nil,
			want:    false,
		},
		{
			// Both sides absent agree. This is the only call site that can
			// reach samePtrUUID's nil-nil branch.
			name:    "a sponsor absent from both the engine and the row matches",
			pos:     enginePos(func(p *EnginePosition) { p.SponsorUserID = nil }),
			payload: payloadFor(treeTypeBinary, intPtr(1)),
			stored:  storedRow(2, nil),
			want:    true,
		},
		{
			name:    "a sponsor the engine holds but the row does not does not match",
			pos:     enginePos(nil),
			payload: payloadFor(treeTypeBinary, intPtr(1)),
			stored:  storedRow(2, nil),
			want:    false,
		},
		{
			// The engine holding a root where the event names a parent is a
			// real divergence, not a missing field.
			name:    "the engine holding no parent does not match",
			pos:     enginePos(func(p *EnginePosition) { p.ParentUserID = nil }),
			payload: payloadFor(treeTypeBinary, intPtr(1)),
			stored:  storedRow(2, ptr(posSponsor)),
			want:    false,
		},
		{
			name:    "the engine holding no sponsor does not match",
			pos:     enginePos(func(p *EnginePosition) { p.SponsorUserID = nil }),
			payload: payloadFor(treeTypeBinary, intPtr(1)),
			stored:  storedRow(2, ptr(posSponsor)),
			want:    false,
		},
		{
			name:    "no position at all does not match",
			pos:     nil,
			payload: payloadFor(treeTypeBinary, intPtr(1)),
			stored:  storedRow(2, ptr(posSponsor)),
			want:    false,
		},
		{
			// A binary row with no position cannot be confirmed. The
			// comparison must report that rather than dereferencing the nil.
			name:    "a binary row with no position does not match",
			pos:     enginePos(nil),
			payload: payloadFor(treeTypeBinary, intPtr(1)),
			stored:  storedAt(2, ptr(posSponsor), nil),
			want:    false,
		},
		{
			// Identifiers are compared as parsed UUIDs, so anything that is
			// not one cannot be confirmed equal to anything.
			name:    "an unparseable id from the engine does not match",
			pos:     enginePos(func(p *EnginePosition) { p.UserID = "not-a-uuid" }),
			payload: payloadFor(treeTypeBinary, intPtr(1)),
			stored:  storedRow(2, ptr(posSponsor)),
			want:    false,
		},
		{
			name: "a parent the event no longer names matches the row",
			pos:  enginePos(nil),
			payload: func() NodePlacedPayload {
				p := payloadFor(treeTypeMatrix, intPtr(1))
				p.ParentID = posOther
				return p
			}(),
			stored: storedRow(2, ptr(posSponsor)),
			want:   true,
		},
		{
			name:    "a position the event no longer names matches the row",
			pos:     enginePos(nil),
			payload: payloadFor(treeTypeMatrix, intPtr(0)),
			stored:  storedRow(2, ptr(posSponsor)),
			want:    true,
		},
		{
			name:    "a row parent the engine does not hold does not match",
			pos:     enginePos(func(p *EnginePosition) { p.ParentUserID = ptr(posOther) }),
			payload: payloadFor(treeTypeMatrix, intPtr(1)),
			stored:  storedRow(2, ptr(posSponsor)),
			want:    false,
		},
		{
			name: "an unparseable id in the payload does not match",
			pos:  enginePos(nil),
			payload: func() NodePlacedPayload {
				p := payloadFor(treeTypeBinary, intPtr(1))
				p.UserID = "not-a-uuid"
				return p
			}(),
			stored: storedRow(2, ptr(posSponsor)),
			want:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, positionMatchesProjection(tt.pos, tt.payload, tt.stored))
		})
	}
}

// modeledReply names the engine state a scripted refusal stands for.
type modeledReply struct {
	op    string
	code  string
	state string
}

var (
	modelUserHeldOnAddNode       = modeledReply{"add_node", engineCodeUserAlreadyExists, "the tree already holds the user"}
	modelParentAbsentOnAddNode   = modeledReply{"add_node", engineCodeUserNotFound, "the tree does not hold the parent"}
	modelUserHeldOnAddNodeAt     = modeledReply{"add_node_at", engineCodeUserAlreadyExists, "the tree already holds the user"}
	modelRootHeldOnAddRoot       = modeledReply{"add_root", engineCodeRootAlreadyExists, "the tree already has a root"}
	modelTreeAbsentOnAddRoot     = modeledReply{"add_root", "STRUCTURE_NOT_FOUND", "the worker holds no tree by that name"}
	modelUserAbsentOnRemoveNode  = modeledReply{"remove_node", engineCodeUserNotFound, "the tree does not hold the user"}
	modelParentOnRemoveNode      = modeledReply{"remove_node", "HAS_CHILDREN", "the user has children in the tree"}
	modelUserAbsentOnGetPosition = modeledReply{"get_position", engineCodeUserNotFound, "the tree does not hold the user"}
)

// reconcileTransport scripts the mutation's reply and answers get_position
// separately.
type reconcileTransport struct {
	models           []modeledReply
	mutationErr      error
	mutationErrs     []error
	mutationResponse json.RawMessage
	position         *EnginePosition
	positionErr      error
	mutationOps      []string
	positionOps      int
	positionAsked    []string
	onPosition       func()
	onMutation       func()
}

func (r *reconcileTransport) Call(_ context.Context, op string, params json.RawMessage) (json.RawMessage, error) {
	if op == "get_position" {
		r.positionOps++
		// Answer only for the user actually asked about. A transport that
		// returns the same position whoever is named lets the consumer
		// inspect the wrong user with every test still green.
		var q struct {
			UserID string `json:"user_id"`
		}
		if err := json.Unmarshal(params, &q); err != nil {
			return nil, err
		}
		r.positionAsked = append(r.positionAsked, q.UserID)
		if r.onPosition != nil {
			r.onPosition()
		}
		if r.positionErr != nil {
			return nil, r.requireModeled(op, r.positionErr)
		}
		if r.position == nil || !sameUUID(r.position.UserID, q.UserID) {
			return nil, &EngineError{Code: engineCodeUserNotFound, Message: q.UserID}
		}
		return json.Marshal(r.position)
	}
	r.mutationOps = append(r.mutationOps, op)
	if r.onMutation != nil {
		r.onMutation()
	}
	if n := len(r.mutationOps) - 1; n < len(r.mutationErrs) {
		if e := r.mutationErrs[n]; e != nil {
			return nil, r.requireModeled(op, e)
		}
	} else if r.mutationErr != nil {
		return nil, r.requireModeled(op, r.mutationErr)
	}
	if r.mutationResponse != nil {
		return r.mutationResponse, nil
	}
	return json.RawMessage(`{"ok":true}`), nil
}

func (r *reconcileTransport) Close() error { return nil }

// requireModeled panics when err is an engine refusal whose op and code
// the transport's models list does not hold.
func (r *reconcileTransport) requireModeled(op string, err error) error {
	var refusal *EngineError
	if !errors.As(err, &refusal) {
		return err
	}
	for _, m := range r.models {
		if m.op == op && m.code == refusal.Code {
			return err
		}
	}
	panic(fmt.Sprintf("reconcileTransport scripted %s for %s; its models list holds no entry for that pair", refusal.Code, op))
}

func TestReconcileTransport_AScriptedRefusalNeedsAModeledPair(t *testing.T) {
	refusal := &EngineError{Code: engineCodeRootAlreadyExists}

	t.Run("an unmodeled refusal panics with its op and code", func(t *testing.T) {
		tr := &reconcileTransport{mutationErr: refusal}

		assert.PanicsWithValue(t,
			"reconcileTransport scripted ROOT_ALREADY_EXISTS for add_root; its models list holds no entry for that pair",
			func() { _, _ = tr.Call(context.Background(), "add_root", nil) })
	})
	t.Run("a modeled refusal is returned", func(t *testing.T) {
		tr := &reconcileTransport{models: []modeledReply{modelRootHeldOnAddRoot}, mutationErr: refusal}

		_, err := tr.Call(context.Background(), "add_root", nil)

		assert.Same(t, refusal, err)
	})
	t.Run("a model for another op does not cover the refusal", func(t *testing.T) {
		tr := &reconcileTransport{models: []modeledReply{modelRootHeldOnAddRoot}, mutationErr: refusal}

		assert.Panics(t, func() { _, _ = tr.Call(context.Background(), "add_node", nil) })
	})
	t.Run("an unmodeled refusal in a reply sequence panics", func(t *testing.T) {
		tr := &reconcileTransport{mutationErrs: []error{errors.New("simulated transport failure"), refusal}}

		_, err := tr.Call(context.Background(), "add_root", nil)

		assert.EqualError(t, err, "simulated transport failure")
		assert.Panics(t, func() { _, _ = tr.Call(context.Background(), "add_root", nil) })
	})
	t.Run("a scripted get_position refusal needs a model", func(t *testing.T) {
		tr := &reconcileTransport{positionErr: &EngineError{Code: engineCodeUserNotFound}}

		assert.Panics(t, func() {
			_, _ = tr.Call(context.Background(), "get_position", json.RawMessage(`{"user_id":"u"}`))
		})
	})
	t.Run("a scripted transport failure needs no model", func(t *testing.T) {
		tr := &reconcileTransport{mutationErr: errors.New("simulated transport failure")}

		_, err := tr.Call(context.Background(), "add_root", nil)

		assert.EqualError(t, err, "simulated transport failure")
	})
	t.Run("the transport's own answer for a user it does not hold needs no model", func(t *testing.T) {
		tr := &reconcileTransport{}

		_, err := tr.Call(context.Background(), "get_position", json.RawMessage(`{"user_id":"u"}`))

		assert.True(t, isEngineCode(err, engineCodeUserNotFound))
	})
}

// seedParent puts the parent node_placed needs in the store, at depth 0, so
// the placed child derives depth 1.
func seedParent(t *testing.T, store *MemoryTreeStore) {
	t.Helper()
	require.NoError(t, store.insertNode(context.Background(), TreeNodeRow{
		ID:         "cafe0000-0000-4000-8000-000000000001",
		TreeID:     consumerTree,
		UserID:     posParent,
		Depth:      0,
		EnrolledAt: posEnrolled,
	}))
}

func placedPayload(treeType string, position *int) NodePlacedPayload {
	return NodePlacedPayload{
		TreeID:     consumerTree,
		UserID:     posUser,
		ParentID:   posParent,
		SponsorID:  posSponsor,
		Position:   position,
		TreeType:   treeType,
		EnrolledAt: posEnrolled,
	}
}

// enginePlaced is the engine's view agreeing with placedPayload as projected.
func enginePlaced(mutate func(*EnginePosition)) *EnginePosition {
	p := &EnginePosition{
		UserID:        posUser,
		ParentUserID:  ptr(posParent),
		SponsorUserID: ptr(posSponsor),
		Position:      1,
		Depth:         1,
		EnrolledAt:    posEnrolled.Unix(),
	}
	if mutate != nil {
		mutate(p)
	}
	return p
}

func newReconcileConsumer(t *testing.T, tr *reconcileTransport) (*TreeEventConsumer, *MemoryTreeStore) {
	t.Helper()
	store := NewMemoryTreeStore()
	seedParent(t, store)
	c := NewTreeEventConsumer(store, newEngineClientWithTransport(tr))
	c.retryDelay = 0
	return c, store
}

// The case the ticket exists for: the mutation landed and the reply was lost,
// so the redelivery is told the user already exists.
func TestHandleNodePlaced_ReconcileConverges(t *testing.T) {
	tr := &reconcileTransport{
		models:      []modeledReply{modelUserHeldOnAddNode},
		mutationErr: &EngineError{Code: engineCodeUserAlreadyExists, Message: "taken"},
		position:    enginePlaced(nil),
	}
	c, _ := newReconcileConsumer(t, tr)

	err := deliver(context.Background(), c, makeEvent(EventTypeNodePlaced, placedPayload(treeTypeBinary, intPtr(1))))

	require.NoError(t, err, "the engine already holds exactly what was projected")
	assert.Len(t, tr.mutationOps, 1, "converged does not retry")
}

func TestHandleNodePlaced_ReconcileDivergesOnADifferentPlacement(t *testing.T) {
	tr := &reconcileTransport{
		models:      []modeledReply{modelUserHeldOnAddNode},
		mutationErr: &EngineError{Code: engineCodeUserAlreadyExists},
		position:    enginePlaced(func(p *EnginePosition) { p.ParentUserID = ptr(posOther) }),
	}
	c, _ := newReconcileConsumer(t, tr)

	err := deliver(context.Background(), c, makeEvent(EventTypeNodePlaced, placedPayload(treeTypeBinary, intPtr(1))))

	require.Error(t, err)
	assert.Contains(t, err.Error(), posUser, "the error names the user")
	assert.Contains(t, err.Error(), consumerTree, "and the tree")
	assert.Len(t, tr.mutationOps, 1, "divergence is not retryable")
}

// An inspection that could not answer is not divergence. It retries, and the
// caller is told what failed to apply rather than what failed to inspect.
func TestHandleNodePlaced_ReconcileInconclusiveRetries(t *testing.T) {
	tr := &reconcileTransport{
		models:      []modeledReply{modelUserHeldOnAddNode},
		mutationErr: &EngineError{Code: engineCodeUserAlreadyExists},
		positionErr: errors.New("get_position timed out"),
	}
	c, _ := newReconcileConsumer(t, tr)

	err := deliver(context.Background(), c, makeEvent(EventTypeNodePlaced, placedPayload(treeTypeBinary, intPtr(1))))

	require.Error(t, err)
	assert.Len(t, tr.mutationOps, c.maxRetries+1, "an inconclusive inspection retries")
	assert.Contains(t, err.Error(), engineCodeUserAlreadyExists, "the mutation that failed")
	assert.NotContains(t, err.Error(), "timed out", "not the inspection that could not check it")
}

func TestHandleNodePlaced_ReconcileDivergesWhenThePositionLookupFindsNoUser(t *testing.T) {
	tr := &reconcileTransport{
		models:      []modeledReply{modelUserHeldOnAddNode, modelUserAbsentOnGetPosition},
		mutationErr: &EngineError{Code: engineCodeUserAlreadyExists},
		positionErr: &EngineError{Code: engineCodeUserNotFound, Message: "lookup-marker"},
	}
	c, _ := newReconcileConsumer(t, tr)
	ev := makeEvent(EventTypeNodePlaced, placedPayload(treeTypeBinary, intPtr(1)))

	err := deliver(context.Background(), c, ev)

	require.Error(t, err)
	assert.Len(t, tr.mutationOps, 1, "a not-found answer is not retried")
	assert.Equal(t, 1, tr.positionOps)
	assert.True(t, isEngineCode(err, engineCodeUserAlreadyExists), "the refused mutation is the error carried")
	assert.Contains(t, err.Error(), "lookup-marker", "and the lookup's own error is kept")
	w, _ := newWriterEnv().writer()
	evidence, evErr := w.rejectionEvidence(context.Background(), writerTree, treeShape{treeType: treeTypeBinary}, ev,
		caughtUpFailure(ev, err))
	require.NoError(t, evErr)
	assert.False(t, evidence, "rejectionEvidence returned true for this error wrapped as a catch-up failure")
}

// Any other engine failure is not reconcile's business, and inspecting it
// would cost a round trip on every transport hiccup.
func TestHandleNodePlaced_ReconcileSkipsOtherEngineErrors(t *testing.T) {
	tr := &reconcileTransport{
		models:      []modeledReply{modelParentAbsentOnAddNode},
		mutationErr: &EngineError{Code: engineCodeUserNotFound, Message: "user " + posParent + " not found in tree"},
		position:    enginePlaced(nil),
	}
	c, _ := newReconcileConsumer(t, tr)

	err := deliver(context.Background(), c, makeEvent(EventTypeNodePlaced, placedPayload(treeTypeBinary, intPtr(1))))

	require.Error(t, err)
	assert.Len(t, tr.mutationOps, c.maxRetries+1)
	assert.Equal(t, 0, tr.positionOps, "no inspection for an error reconcile cannot speak to")
}

func TestHandleNodePlaced_ReconcileCoversTheMatrixPath(t *testing.T) {
	tr := &reconcileTransport{
		models:      []modeledReply{modelUserHeldOnAddNodeAt},
		mutationErr: &EngineError{Code: engineCodeUserAlreadyExists},
		position:    enginePlaced(func(p *EnginePosition) { p.Position = 2 }),
	}
	c, _ := newReconcileConsumer(t, tr)

	err := deliver(context.Background(), c, makeEvent(EventTypeNodePlaced, placedPayload(treeTypeMatrix, intPtr(2))))

	require.NoError(t, err, "the matrix path reconciles too")
	assert.Equal(t, []string{"add_node_at"}, tr.mutationOps)
	assert.Equal(t, 1, tr.positionOps)
}

func rootPayload() RootAddedPayload {
	return RootAddedPayload{
		TreeID:     consumerTree,
		UserID:     posUser,
		SponsorID:  posUser,
		EnrolledAt: posEnrolled,
	}
}

func newRootConsumer(tr *reconcileTransport) (*TreeEventConsumer, *MemoryTreeStore) {
	store := NewMemoryTreeStore()
	c := NewTreeEventConsumer(store, newEngineClientWithTransport(tr))
	c.retryDelay = 0
	return c, store
}

func activeRow(t *testing.T, store *MemoryTreeStore, userID string) *TreeNodeRow {
	t.Helper()
	row, err := store.GetNode(context.Background(), consumerTree, userID)
	require.NoError(t, err)
	return row
}

// The root landed and the reply was lost.
func TestHandleRootAdded_ReconcileConverges(t *testing.T) {
	tr := &reconcileTransport{
		models:      []modeledReply{modelRootHeldOnAddRoot},
		mutationErr: &EngineError{Code: engineCodeRootAlreadyExists},
		position:    &EnginePosition{UserID: posUser, Depth: 0, EnrolledAt: posEnrolled.Unix()},
	}
	c, store := newRootConsumer(tr)

	err := deliver(context.Background(), c, makeEvent(EventTypeRootAdded, rootPayload()))

	require.NoError(t, err)
	assert.Len(t, tr.mutationOps, 1, "converged does not retry")
	assert.NotNil(t, activeRow(t, store, posUser), "the row this event wrote stays")
}

// The engine holds this user, but not as the root. The row this call inserted
// claims depth 0, and leaving it there gives the tree two depth-0 rows.
func TestHandleRootAdded_ReconcileCompensatesWhenTheUserIsNotTheRoot(t *testing.T) {
	tr := &reconcileTransport{
		models:      []modeledReply{modelRootHeldOnAddRoot},
		mutationErr: &EngineError{Code: engineCodeRootAlreadyExists},
		position:    &EnginePosition{UserID: posUser, Depth: 3, EnrolledAt: posEnrolled.Unix()},
	}
	c, store := newRootConsumer(tr)

	err := deliver(context.Background(), c, makeEvent(EventTypeRootAdded, rootPayload()))

	require.Error(t, err)
	assert.Nil(t, activeRow(t, store, posUser), "the row this call inserted is undone")
}

// The tree already has a root and it is someone else, so the engine does not
// hold this user at all. get_position answers USER_NOT_FOUND, which is a
// definite answer rather than a failed inspection.
func TestHandleRootAdded_ReconcileCompensatesWhenAnotherUserIsRoot(t *testing.T) {
	tr := &reconcileTransport{
		models:      []modeledReply{modelRootHeldOnAddRoot},
		mutationErr: &EngineError{Code: engineCodeRootAlreadyExists},
		position:    &EnginePosition{UserID: posOther, Depth: 0, EnrolledAt: posEnrolled.Unix()},
	}
	c, store := newRootConsumer(tr)

	err := deliver(context.Background(), c, makeEvent(EventTypeRootAdded, rootPayload()))

	require.Error(t, err)
	assert.Nil(t, activeRow(t, store, posUser),
		"the root row this call inserted is still active")
	assert.Len(t, tr.mutationOps, 1, "a second root is not retryable")
}

// A transient inspection failure must not destroy a root. The row survives and
// the call retries.
func TestHandleRootAdded_ReconcileKeepsTheRowWhenInspectionFails(t *testing.T) {
	tr := &reconcileTransport{
		models:      []modeledReply{modelRootHeldOnAddRoot},
		mutationErr: &EngineError{Code: engineCodeRootAlreadyExists},
		positionErr: errors.New("get_position timed out"),
	}
	c, store := newRootConsumer(tr)

	err := deliver(context.Background(), c, makeEvent(EventTypeRootAdded, rootPayload()))

	require.Error(t, err)
	assert.NotNil(t, activeRow(t, store, posUser), "a timeout is not evidence the root is wrong")
	assert.Len(t, tr.mutationOps, c.maxRetries+1)
}

func TestHandleRootAdded_ReconcileSkipsOtherEngineErrors(t *testing.T) {
	tr := &reconcileTransport{
		models:      []modeledReply{modelTreeAbsentOnAddRoot},
		mutationErr: &EngineError{Code: "STRUCTURE_NOT_FOUND", Message: "structure '" + consumerTree + "' not found"},
		position:    &EnginePosition{UserID: posUser, Depth: 0},
	}
	c, store := newRootConsumer(tr)

	err := deliver(context.Background(), c, makeEvent(EventTypeRootAdded, rootPayload()))

	require.Error(t, err)
	assert.Equal(t, 0, tr.positionOps, "no inspection for an error reconcile cannot speak to")
	assert.NotNil(t, activeRow(t, store, posUser), "and no compensation either")
}

// deleteRecordingStore records which users the compensation deleted, so a test
// can assert the blast radius rather than only that this event's row is gone.
//
// It records each call before its context check, and records the deletion only
// once the undo returns nil, so a refused call and a call that never happened
// read differently.
type deleteRecordingStore struct {
	*MemoryTreeStore
	deleted         []string
	attempts        []string
	responsors      []string
	wroteResponsors []string
	// undoErr, when set, is returned in place of the undo once the context
	// check passes.
	undoErr error
}

func (c *deleteRecordingStore) ProjectRemoval(
	ctx context.Context, treeID string, r RemovalProjection, removalEventID string, eventVersion int64,
) error {
	c.responsors = append(c.responsors, r.Users...)
	if err := ctx.Err(); err != nil {
		return err
	}
	c.wroteResponsors = append(c.wroteResponsors, r.Users...)
	return c.MemoryTreeStore.ProjectRemoval(ctx, treeID, r, removalEventID, eventVersion)
}

func (c *deleteRecordingStore) UndoRootProjection(ctx context.Context, treeID, userID string, eventVersion int64) error {
	c.attempts = append(c.attempts, userID)
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.undoErr != nil {
		return c.undoErr
	}
	if err := c.MemoryTreeStore.UndoRootProjection(ctx, treeID, userID, eventVersion); err != nil {
		return err
	}
	c.deleted = append(c.deleted, userID)
	return nil
}

// The design requires the root's enrolment to match, not just the depth. A
// root re-baselined to a later event's enrolled_at moves every tenure window
// computed from it.
func TestHandleRootAdded_ReconcileDivergesOnADifferentEnrolledAt(t *testing.T) {
	tr := &reconcileTransport{
		models:      []modeledReply{modelRootHeldOnAddRoot},
		mutationErr: &EngineError{Code: engineCodeRootAlreadyExists},
		position: &EnginePosition{
			UserID: posUser, Depth: 0,
			EnrolledAt: posEnrolled.Add(72 * time.Hour).Unix(),
		},
	}
	c, store := newRootConsumer(tr)

	err := deliver(context.Background(), c, makeEvent(EventTypeRootAdded, rootPayload()))

	require.Error(t, err, "the engine's root enrolled at a different time is not this event's root")
	assert.Nil(t, activeRow(t, store, posUser))
}

// The compensation names a user. A delete that ignored it would undo whichever
// row it reached first, and every other test here runs against a store holding
// only this event's row.
// readTrippingStore fails the test if GetNodeIncludingRemoved is called. The
// success and insert-conflict paths must gain no query, and a passing test that
// never asserts the absence would not notice one appearing.
type readTrippingStore struct {
	*MemoryTreeStore
	t *testing.T
}

func (s readTrippingStore) GetNodeIncludingRemoved(context.Context, string, string) (*TreeNodeRow, error) {
	s.t.Helper()
	s.t.Fatal("the cancellation read ran on a path that should not reach it")
	return nil, nil
}

func TestHandleRootAdded_UncancelledPathsDoNotReadBack(t *testing.T) {
	t.Run("the insert succeeds and the engine accepts", func(t *testing.T) {
		store := readTrippingStore{MemoryTreeStore: NewMemoryTreeStore(), t: t}
		c := NewTreeEventConsumer(store, newEngineClientWithTransport(&reconcileTransport{}))
		c.retryDelay = 0

		require.NoError(t, deliver(context.Background(), c, makeEvent(EventTypeRootAdded, rootPayload())))
	})

	t.Run("the engine fails without a cancellation", func(t *testing.T) {
		store := readTrippingStore{MemoryTreeStore: NewMemoryTreeStore(), t: t}
		tr := &reconcileTransport{mutationErr: errors.New("simulated transport failure")}
		c := NewTreeEventConsumer(store, newEngineClientWithTransport(tr))
		c.retryDelay = 0

		err := deliver(context.Background(), c, makeEvent(EventTypeRootAdded, rootPayload()))

		require.Error(t, err)
		assert.NotErrorIs(t, err, context.Canceled)
		assert.NotErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("the insert is refused by the root index", func(t *testing.T) {
		store := readTrippingStore{MemoryTreeStore: NewMemoryTreeStore(), t: t}
		ctx := context.Background()
		require.NoError(t, store.insertNode(ctx, TreeNodeRow{
			ID: "cafe0000-0000-4000-8000-00000000beef", TreeID: consumerTree,
			UserID: posOther, Depth: 0, EnrolledAt: posEnrolled,
		}))
		c := NewTreeEventConsumer(store, newEngineClientWithTransport(&reconcileTransport{}))
		c.retryDelay = 0

		require.ErrorIs(t, deliver(ctx, c, makeEvent(EventTypeRootAdded, rootPayload())), ErrRootConflict)
	})
}

// ctxReadingStore fails a read on a cancelled context, and records every read
// attempt above that check so a refused read and a read that never happened are
// distinguishable.
type ctxReadingStore struct {
	*deleteRecordingStore
	reads []string
}

func (s *ctxReadingStore) GetNodeIncludingRemoved(ctx context.Context, treeID, userID string) (*TreeNodeRow, error) {
	s.reads = append(s.reads, userID)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.deleteRecordingStore.GetNodeIncludingRemoved(ctx, treeID, userID)
}

// expiringContext reports context.DeadlineExceeded once expire is called, so a
// test can place the expiry between two calls. It models Err and Done only.
// Deadline reports no deadline.
type expiringContext struct {
	context.Context
	done chan struct{}
}

func newExpiringContext() *expiringContext {
	return &expiringContext{Context: context.Background(), done: make(chan struct{})}
}

func (c *expiringContext) Done() <-chan struct{} { return c.done }

func (c *expiringContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func (c *expiringContext) expire() {
	select {
	case <-c.done:
	default:
		close(c.done)
	}
}

// A cancellation arriving before reconcile is entered leaves the row this
// delivery inserted. The error names the cancellation. It must also name what
// the store was observed to hold, and must claim nothing about the engine.
func TestHandleRootAdded_CancelledInsertReportsTheRow(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tr := &reconcileTransport{
		models:      []modeledReply{modelRootHeldOnAddRoot},
		mutationErr: &EngineError{Code: engineCodeRootAlreadyExists},
		onMutation:  cancel,
	}
	store := &ctxReadingStore{deleteRecordingStore: &deleteRecordingStore{MemoryTreeStore: NewMemoryTreeStore()}}
	c := NewTreeEventConsumer(store, newEngineClientWithTransport(tr))
	// Not zero: at zero this test reports the cancellation only about half the
	// time. Nothing waits for the value, because ctx is already done.
	c.retryDelay = time.Minute

	// Held rather than inlined, so the assertion can name the event id the
	// row carries.
	event := makeEvent(EventTypeRootAdded, rootPayload())
	err := deliver(ctx, c, event)

	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled, "the cancellation is still the cause")
	assert.Contains(t, err.Error(), "an active row carrying event", "the message says what the read returned")
	assert.Contains(t, err.Error(), event.ID, "and which row it was")
	assert.Equal(t, []string{posUser}, store.reads, "the read was attempted")
}

// An expired deadline must report the stored row the same way a cancellation
// does. The deadline passes during the engine call.
func TestHandleRootAdded_ExpiredDeadlineReportsTheRow(t *testing.T) {
	ctx := newExpiringContext()

	tr := &reconcileTransport{
		models:      []modeledReply{modelRootHeldOnAddRoot},
		mutationErr: &EngineError{Code: engineCodeRootAlreadyExists},
		onMutation:  ctx.expire,
	}
	store := &ctxReadingStore{deleteRecordingStore: &deleteRecordingStore{MemoryTreeStore: NewMemoryTreeStore()}}
	c := NewTreeEventConsumer(store, newEngineClientWithTransport(tr))
	// Not zero: at zero the select races its own timer.
	c.retryDelay = time.Minute

	event := makeEvent(EventTypeRootAdded, rootPayload())
	err := deliver(ctx, c, event)

	require.Error(t, err)
	assert.ErrorIs(t, err, context.DeadlineExceeded, "the deadline is still the cause")
	assert.Contains(t, err.Error(), "an active row carrying event", "the message says what the read returned")
	assert.Contains(t, err.Error(), event.ID, "and which row it was")
	assert.Equal(t, []string{posUser}, store.reads, "the read was attempted")
}

// The defect's own scenario, after migration 000006. The insert is refused, so
// no engine call exists to be cancelled and there is nothing to compensate.
func TestHandleRootAdded_SecondRootRefusedBeforeTheEngine(t *testing.T) {
	tr := &reconcileTransport{}
	store := &deleteRecordingStore{MemoryTreeStore: NewMemoryTreeStore()}
	ctx := context.Background()
	require.NoError(t, store.insertNode(ctx, TreeNodeRow{
		ID: "cafe0000-0000-4000-8000-00000000beef", TreeID: consumerTree,
		UserID: posOther, Depth: 0, EnrolledAt: posEnrolled,
	}))
	c := NewTreeEventConsumer(store, newEngineClientWithTransport(tr))
	c.retryDelay = 0

	err := deliver(ctx, c, makeEvent(EventTypeRootAdded, rootPayload()))

	require.ErrorIs(t, err, ErrRootConflict)
	assert.Empty(t, tr.mutationOps, "no engine call was made")
	assert.Empty(t, store.attempts, "nothing to compensate")
	assert.Nil(t, activeRow(t, store.MemoryTreeStore, posUser), "no row was written")
}

// preIndexStore accepts a second active depth-0 row, so a test can reach code
// that only runs once such a row exists.
type preIndexStore struct {
	*deleteRecordingStore
}

func (s preIndexStore) ProjectInsert(ctx context.Context, node TreeNodeRow, eventVersion int64) error {
	err := s.deleteRecordingStore.ProjectInsert(ctx, node, eventVersion)
	if errors.Is(err, ErrRootConflict) {
		s.advance(node.TreeID, eventVersion)
		return s.appendUnchecked(node)
	}
	return err
}

func TestHandleRootAdded_CompensationTouchesOnlyThisEventsRow(t *testing.T) {
	tr := &reconcileTransport{
		models:      []modeledReply{modelRootHeldOnAddRoot},
		mutationErr: &EngineError{Code: engineCodeRootAlreadyExists},
		position:    &EnginePosition{UserID: posOther, Depth: 0, EnrolledAt: posEnrolled.Unix()},
	}
	store := preIndexStore{deleteRecordingStore: &deleteRecordingStore{MemoryTreeStore: NewMemoryTreeStore()}}
	ctx := context.Background()
	// The root that is really there, which this event must not disturb.
	require.NoError(t, store.insertNode(ctx, TreeNodeRow{
		ID: "cafe0000-0000-4000-8000-00000000beef", TreeID: consumerTree,
		UserID: posOther, Depth: 0, EnrolledAt: posEnrolled,
	}))
	c := NewTreeEventConsumer(store, newEngineClientWithTransport(tr))
	c.retryDelay = 0

	err := deliver(ctx, c, makeEvent(EventTypeRootAdded, rootPayload()))

	require.Error(t, err)
	assert.Equal(t, []string{posUser}, store.deleted, "only this event's user is compensated")

	theirs, gerr := store.GetNode(ctx, consumerTree, posOther)
	require.NoError(t, gerr)
	assert.NotNil(t, theirs, "the root that was already there survives")
}

// Attempt 0 fails in transit, so nothing is inspected or undone.
// Attempt 1 is refused with ROOT_ALREADY_EXISTS by an engine whose root is
// someone else, and compensation runs.
func TestHandleRootAdded_ATransportFailureBeforeTheRefusalStillCompensates(t *testing.T) {
	tr := &reconcileTransport{
		models: []modeledReply{modelRootHeldOnAddRoot},
		mutationErrs: []error{
			errors.New("simulated transport failure"),
			&EngineError{Code: engineCodeRootAlreadyExists},
		},
		position: &EnginePosition{UserID: posOther, Depth: 0, EnrolledAt: posEnrolled.Unix()},
	}
	store := &deleteRecordingStore{MemoryTreeStore: NewMemoryTreeStore()}
	c := NewTreeEventConsumer(store, newEngineClientWithTransport(tr))
	c.retryDelay = 0

	err := deliver(context.Background(), c, makeEvent(EventTypeRootAdded, rootPayload()))

	require.Error(t, err)
	assert.Len(t, tr.mutationOps, 2, "the first failure retried, the second diverged")
	assert.Equal(t, 1, tr.positionOps, "get_position calls")
	assert.Len(t, store.deleted, 1, "undo calls that returned nil")
}

// The first delivery compensates and leaves a tombstone carrying this event.
// The second delivery is refused before the engine, and compensates nothing.
func TestHandleRootAdded_ARedeliveryAfterACompensationDoesNotCompensateAgain(t *testing.T) {
	tr := &reconcileTransport{
		models:      []modeledReply{modelRootHeldOnAddRoot},
		mutationErr: &EngineError{Code: engineCodeRootAlreadyExists, Message: "tree already has a root node"},
		position:    &EnginePosition{UserID: posOther, Depth: 0, EnrolledAt: posEnrolled.Unix()},
	}
	store := &deleteRecordingStore{MemoryTreeStore: NewMemoryTreeStore()}
	c := NewTreeEventConsumer(store, newEngineClientWithTransport(tr))
	c.retryDelay = 0
	ev := makeEvent(EventTypeRootAdded, rootPayload())

	require.Error(t, deliver(context.Background(), c, ev))
	require.Equal(t, []string{posUser}, store.deleted, "the first delivery compensated")
	require.Len(t, tr.mutationOps, 1, "engine calls on the first delivery")

	err := deliver(context.Background(), c, ev)

	assert.ErrorIs(t, err, ErrReplayedPlacement)
	assert.ErrorContains(t, err, "a row carrying event "+ev.ID+", removed at", "the refusal names this event's tombstone")
	assert.Len(t, tr.mutationOps, 1, "the redelivery never reached the engine")
	assert.Equal(t, []string{posUser}, store.attempts, "no second compensation was attempted")
	assert.Equal(t, []string{posUser}, store.deleted, "no second compensation ran")
}

// A compensating action has to outlive the failure that triggered it. On the
// caller's context a shutdown mid-reconcile leaves two active depth-0 rows,
// and nothing later repairs them.
func TestHandleRootAdded_CompensationSurvivesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	tr := &reconcileTransport{
		models:      []modeledReply{modelRootHeldOnAddRoot},
		mutationErr: &EngineError{Code: engineCodeRootAlreadyExists},
		position:    &EnginePosition{UserID: posOther, Depth: 0, EnrolledAt: posEnrolled.Unix()},
		onPosition:  cancel,
	}
	store := &deleteRecordingStore{MemoryTreeStore: NewMemoryTreeStore()}
	c := NewTreeEventConsumer(store, newEngineClientWithTransport(tr))
	c.retryDelay = 0

	err := deliver(ctx, c, makeEvent(EventTypeRootAdded, rootPayload()))

	require.Error(t, err)
	assert.Equal(t, []string{posUser}, store.attempts, "the compensation was attempted")
	assert.Equal(t, []string{posUser}, store.deleted, "and was not refused by the cancelled context")
	assert.Nil(t, activeRow(t, store.MemoryTreeStore, posUser), "so the row is gone")
}

func removedPayload() NodeRemovedPayload {
	return NodeRemovedPayload{TreeID: consumerTree, UserID: posUser, RemovedAt: posEnrolled}
}

// seedRemovable puts an active row in the store for the user the event removes.
func seedRemovable(t *testing.T, store *deleteRecordingStore) {
	t.Helper()
	require.NoError(t, store.insertNode(context.Background(), TreeNodeRow{
		ID: "cafe0000-0000-4000-8000-0000000000aa", TreeID: consumerTree,
		UserID: posUser, Depth: 1, ParentID: ptr(posParent), EnrolledAt: posEnrolled,
	}))
}

func newRemovalConsumer(tr *reconcileTransport) (*TreeEventConsumer, *deleteRecordingStore) {
	store := &deleteRecordingStore{MemoryTreeStore: NewMemoryTreeStore()}
	c := NewTreeEventConsumer(store, newEngineClientWithTransport(tr))
	c.retryDelay = 0
	return c, store
}

func TestHandleNodeRemoved_RefusesWhenOnlyAnUnstampedTombstoneExists(t *testing.T) {
	tr := &reconcileTransport{models: []modeledReply{modelUserAbsentOnRemoveNode}, mutationErr: &EngineError{Code: engineCodeUserNotFound}}
	c, store := newRemovalConsumer(tr)
	ctx := context.Background()
	seedRemovable(t, store)
	require.NoError(t, store.deleteNode(ctx, consumerTree, posUser))
	tomb, err := store.GetNodeIncludingRemoved(ctx, consumerTree, posUser)
	require.NoError(t, err)
	require.NotNil(t, tomb)
	require.NotNil(t, tomb.RemovedAt)
	event := makeEvent(EventTypeNodeRemoved, removedPayload())

	err = deliver(ctx, c, event)

	require.ErrorIs(t, err, ErrUnprojectableEvent)
	assert.EqualError(t, err, "engine remove_node for "+posUser+" in tree "+consumerTree+" returned USER_NOT_FOUND; no row carries removal event "+
		event.ID+", and the read for that user returned a row carrying event cafe0000-0000-4000-8000-0000000000aa, removed at "+
		tomb.RemovedAt.UTC().Format(time.RFC3339Nano)+", with no removal stamp")
	assert.Empty(t, store.responsors, "a refused removal writes nothing")
	assert.Empty(t, store.deleted, "a refused removal writes nothing")
	_, found, verr := store.ProjectedVersion(ctx, consumerTree)
	require.NoError(t, verr)
	assert.False(t, found, "ProjectedVersion found a row for "+consumerTree)
	assert.Len(t, tr.mutationOps, 1, "engine mutation calls")
}

// The engine applied the removal and the store write never landed. The moved
// list is gone with the reply, so this cannot be repaired here.
func TestHandleNodeRemoved_ReconcileFailsWhenAnActiveRowRemains(t *testing.T) {
	tr := &reconcileTransport{models: []modeledReply{modelUserAbsentOnRemoveNode}, mutationErr: &EngineError{Code: engineCodeUserNotFound}}
	c, store := newRemovalConsumer(tr)
	seedRemovable(t, store)

	err := deliver(context.Background(), c, makeEvent(EventTypeNodeRemoved, removedPayload()))

	var target *RemovalNotProjectedError
	require.ErrorAs(t, err, &target)
	assert.Equal(t, posUser, target.UserID)
	assert.Equal(t, consumerTree, target.TreeID)
	assert.NotEmpty(t, target.EventID, "the error carries the event that could not be completed")
	assert.Empty(t, store.responsors, "an unrepairable removal writes nothing")
}

func TestHandleNodeRemoved_RefusesWhenOnlyAnotherRemovalsTombstoneExists(t *testing.T) {
	tr := &reconcileTransport{models: []modeledReply{modelUserAbsentOnRemoveNode}, mutationErr: &EngineError{Code: engineCodeUserNotFound}}
	c, store := newRemovalConsumer(tr)
	ctx := context.Background()
	seedRemovable(t, store)
	earlier := makeEvent(EventTypeNodeRemoved, removedPayload())
	require.NoError(t, stampRemoval(ctx, store.MemoryTreeStore, consumerTree, posUser, earlier.ID, 1))
	tomb, err := store.GetNodeIncludingRemoved(ctx, consumerTree, posUser)
	require.NoError(t, err)
	require.NotNil(t, tomb)
	require.NotNil(t, tomb.RemovedAt)
	event := makeEvent(EventTypeNodeRemoved, removedPayload())

	err = deliver(ctx, c, event)

	require.ErrorIs(t, err, ErrUnprojectableEvent)
	assert.EqualError(t, err, "engine remove_node for "+posUser+" in tree "+consumerTree+" returned USER_NOT_FOUND; no row carries removal event "+
		event.ID+", and the read for that user returned a row carrying event cafe0000-0000-4000-8000-0000000000aa, removed at "+
		tomb.RemovedAt.UTC().Format(time.RFC3339Nano)+", stamped by removal event "+earlier.ID)
	assert.Empty(t, store.responsors, "a refused removal writes nothing")
	assert.Len(t, tr.mutationOps, 1, "engine mutation calls")
}

// staleStampReadStore answers the stamp read with no row, and every other read
// from the embedded store.
type staleStampReadStore struct {
	*MemoryTreeStore
}

func (staleStampReadStore) GetNodeByRemovalEvent(context.Context, string, string) (*TreeNodeRow, error) {
	return nil, nil
}

func TestHandleNodeRemoved_ConvergesWhenTheUserReadFindsThisRemovalsStamp(t *testing.T) {
	for _, tc := range []struct {
		name  string
		spell func(string) string
	}{
		{"the stamp spelled as the event id", func(id string) string { return id }},
		{"the stamp in upper case", strings.ToUpper},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := &reconcileTransport{models: []modeledReply{modelUserAbsentOnRemoveNode}, mutationErr: &EngineError{Code: engineCodeUserNotFound}}
			mem := NewMemoryTreeStore()
			c := NewTreeEventConsumer(staleStampReadStore{mem}, newEngineClientWithTransport(tr))
			c.retryDelay = 0
			ctx := context.Background()
			require.NoError(t, mem.insertNode(ctx, TreeNodeRow{
				ID: "cafe0000-0000-4000-8000-0000000000a0", TreeID: consumerTree, UserID: posParent, EnrolledAt: posEnrolled,
			}))
			require.NoError(t, mem.insertNode(ctx, TreeNodeRow{
				ID: "cafe0000-0000-4000-8000-0000000000aa", TreeID: consumerTree,
				UserID: posUser, Depth: 1, ParentID: ptr(posParent), EnrolledAt: posEnrolled,
			}))
			event := makeEvent(EventTypeNodeRemoved, removedPayload())
			// Keep this above the stamp's version on the next line.
			event.Version = 3
			require.NoError(t, stampRemoval(ctx, mem, consumerTree, posUser, tc.spell(event.ID), 1))
			before, err := mem.GetByTree(ctx, consumerTree)
			require.NoError(t, err)
			require.Len(t, before, 1, "active rows before HandleEvent")
			versionBefore, foundBefore, err := mem.ProjectedVersion(ctx, consumerTree)
			require.NoError(t, err)

			err = deliver(ctx, c, event)

			require.NoError(t, err)
			assert.Len(t, tr.mutationOps, 1, "engine mutation calls")
			after, err := mem.GetByTree(ctx, consumerTree)
			require.NoError(t, err)
			assert.Equal(t, before, after, "active rows after HandleEvent")
			versionAfter, foundAfter, verr := mem.ProjectedVersion(ctx, consumerTree)
			require.NoError(t, verr)
			assert.Equal(t, foundBefore, foundAfter, "found flag of "+consumerTree+"'s projection row, before vs after HandleEvent")
			assert.Equal(t, versionBefore, versionAfter, "projected version of "+consumerTree+", before vs after HandleEvent")
		})
	}
}

func TestHandleNodeRemoved_RefusesWhenTheStoreHoldsNoRow(t *testing.T) {
	tr := &reconcileTransport{models: []modeledReply{modelUserAbsentOnRemoveNode}, mutationErr: &EngineError{Code: engineCodeUserNotFound}}
	c, store := newRemovalConsumer(tr)
	event := makeEvent(EventTypeNodeRemoved, removedPayload())

	err := deliver(context.Background(), c, event)

	require.ErrorIs(t, err, ErrUnprojectableEvent)
	assert.EqualError(t, err, "engine remove_node for "+posUser+" in tree "+consumerTree+" returned USER_NOT_FOUND; no row carries removal event "+
		event.ID+", and the read for that user returned no row")
	assert.Empty(t, store.responsors, "a refused removal writes nothing")
	assert.Empty(t, store.deleted, "a refused removal writes nothing")
	rows, rerr := store.GetByTree(context.Background(), consumerTree)
	require.NoError(t, rerr)
	assert.Empty(t, rows, "a refused removal wrote a row")
	assert.Len(t, tr.mutationOps, 1, "engine mutation calls")
}

func TestHandleNodeRemoved_ReconcileSkipsOtherEngineErrors(t *testing.T) {
	tr := &reconcileTransport{models: []modeledReply{modelParentOnRemoveNode}, mutationErr: &EngineError{Code: "HAS_CHILDREN"}}
	c, store := newRemovalConsumer(tr)
	seedRemovable(t, store)

	err := deliver(context.Background(), c, makeEvent(EventTypeNodeRemoved, removedPayload()))

	require.Error(t, err)
	assert.Len(t, tr.mutationOps, c.maxRetries+1, "an error reconcile cannot speak to still retries")
	assert.Empty(t, store.responsors)
}

// The ordinary path is unchanged: the engine removes, then the store writes.
func TestHandleNodeRemoved_SucceedsAndWritesTheStore(t *testing.T) {
	tr := &reconcileTransport{mutationResponse: json.RawMessage(`{"responsored":[]}`)}
	c, store := newRemovalConsumer(tr)
	seedRemovable(t, store)

	err := deliver(context.Background(), c, makeEvent(EventTypeNodeRemoved, removedPayload()))

	require.NoError(t, err)
	assert.Equal(t, []string{posUser}, store.responsors, "the store write still runs")
	assert.Nil(t, activeRow(t, store.MemoryTreeStore, posUser))
}

func TestHandleNodeRemoved_StampsTheTombstoneWithTheEventID(t *testing.T) {
	tr := &reconcileTransport{mutationResponse: json.RawMessage(`{"responsored":[]}`)}
	c, store := newRemovalConsumer(tr)
	seedRemovable(t, store)
	event := makeEvent(EventTypeNodeRemoved, removedPayload())

	require.NoError(t, deliver(context.Background(), c, event))

	tomb, err := store.GetNodeIncludingRemoved(context.Background(), consumerTree, posUser)
	require.NoError(t, err)
	require.NotNil(t, tomb)
	require.NotNil(t, tomb.RemovedByEventID, "the tombstone carries a removal stamp")
	assert.Equal(t, event.ID, *tomb.RemovedByEventID)
}

// seedReplacement puts a later active placement for the removed user in the
// store, behind whatever tombstone the test already wrote.
func seedReplacement(t *testing.T, store *deleteRecordingStore) string {
	t.Helper()
	id := "cafe0000-0000-4000-8000-0000000000bb"
	require.NoError(t, store.insertNode(context.Background(), TreeNodeRow{
		ID: id, TreeID: consumerTree,
		UserID: posUser, Depth: 1, ParentID: ptr(posParent), EnrolledAt: posEnrolled,
	}))
	return id
}

func TestHandleNodeRemoved_ReconcileConvergesOnItsOwnTombstoneBehindALaterPlacement(t *testing.T) {
	tr := &reconcileTransport{models: []modeledReply{modelUserAbsentOnRemoveNode}, mutationErr: &EngineError{Code: engineCodeUserNotFound}}
	c, store := newRemovalConsumer(tr)
	ctx := context.Background()
	seedRemovable(t, store)
	event := makeEvent(EventTypeNodeRemoved, removedPayload())
	require.NoError(t, stampRemoval(ctx, store.MemoryTreeStore, consumerTree, posUser, event.ID, 1))
	later := seedReplacement(t, store)

	err := deliver(ctx, c, event)

	require.NoError(t, err, "this removal's own tombstone is in the store")
	assert.Empty(t, store.responsors, "the store write must not run a second time")
	assert.Len(t, tr.mutationOps, 1, "converged does not retry")
	active := activeRow(t, store.MemoryTreeStore, posUser)
	require.NotNil(t, active, "no active row for the user after the redelivery")
	assert.Equal(t, later, active.ID, "the active row after the redelivery")
}

func TestHandleNodeRemoved_ReconcileFailsWhenOnlyAnEarlierRemovalsTombstoneExists(t *testing.T) {
	tr := &reconcileTransport{models: []modeledReply{modelUserAbsentOnRemoveNode}, mutationErr: &EngineError{Code: engineCodeUserNotFound}}
	c, store := newRemovalConsumer(tr)
	ctx := context.Background()
	seedRemovable(t, store)
	earlier := makeEvent(EventTypeNodeRemoved, removedPayload())
	require.NoError(t, stampRemoval(ctx, store.MemoryTreeStore, consumerTree, posUser, earlier.ID, 1))
	seedReplacement(t, store)
	event := makeEvent(EventTypeNodeRemoved, removedPayload())

	err := deliver(ctx, c, event)

	var target *RemovalNotProjectedError
	require.ErrorAs(t, err, &target)
	assert.Equal(t, event.ID, target.EventID)
	assert.Empty(t, store.responsors, "an unrepairable removal writes nothing")
	assert.Len(t, tr.mutationOps, 1, "diverged does not retry")
}

// removalReadFailingStore fails the read keyed on the removal event and leaves
// every other method to the embedded store.
type removalReadFailingStore struct {
	*MemoryTreeStore
	err error
}

func (s *removalReadFailingStore) GetNodeByRemovalEvent(_ context.Context, _, _ string) (*TreeNodeRow, error) {
	return nil, s.err
}

func TestHandleNodeRemoved_ReconcileRetriesWhenAReadFails(t *testing.T) {
	cases := map[string]func(*MemoryTreeStore) TreeStore{
		"the removal event read": func(m *MemoryTreeStore) TreeStore {
			return &removalReadFailingStore{MemoryTreeStore: m, err: errors.New("read failed")}
		},
		"the tree and user read": func(m *MemoryTreeStore) TreeStore {
			return &readFailingStore{MemoryTreeStore: m, err: errors.New("read failed")}
		},
	}
	for name, wrap := range cases {
		t.Run(name, func(t *testing.T) {
			tr := &reconcileTransport{models: []modeledReply{modelUserAbsentOnRemoveNode}, mutationErr: &EngineError{Code: engineCodeUserNotFound}}
			mem := NewMemoryTreeStore()
			require.NoError(t, mem.insertNode(context.Background(), TreeNodeRow{
				ID: "cafe0000-0000-4000-8000-0000000000aa", TreeID: consumerTree,
				UserID: posUser, Depth: 1, ParentID: ptr(posParent), EnrolledAt: posEnrolled,
			}))
			c := NewTreeEventConsumer(wrap(mem), newEngineClientWithTransport(tr))
			c.retryDelay = 0

			err := deliver(context.Background(), c, makeEvent(EventTypeNodeRemoved, removedPayload()))

			require.Error(t, err)
			var target *RemovalNotProjectedError
			assert.False(t, errors.As(err, &target), "a failed read reported as a divergence: %v", err)
			assert.Len(t, tr.mutationOps, c.maxRetries+1, "an inconclusive reconcile retries")
		})
	}
}

// The engine has already applied the removal and its reply carried the only
// copy of moved, so giving up on the store write is not a clean abort.
func TestHandleNodeRemoved_StoreWriteSurvivesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	tr := &reconcileTransport{
		mutationResponse: json.RawMessage(`{"responsored":[]}`),
		onMutation:       cancel,
	}
	store := &deleteRecordingStore{MemoryTreeStore: NewMemoryTreeStore()}
	c := NewTreeEventConsumer(store, newEngineClientWithTransport(tr))
	c.retryDelay = 0
	seedRemovable(t, store)

	err := deliver(ctx, c, makeEvent(EventTypeNodeRemoved, removedPayload()))

	require.NoError(t, err, "the removal completes even though the caller gave up")
	assert.Equal(t, []string{posUser}, store.wroteResponsors, "the store write landed")
	assert.Nil(t, activeRow(t, store.MemoryTreeStore, posUser))
}

// The skipped-insert guard.

const supersedingEventID = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"

// seedRow writes a placed row straight into the store, tombstone included.
func seedRow(t *testing.T, store *MemoryTreeStore, id, userID string, removedAt *time.Time) {
	t.Helper()
	require.NoError(t, store.insertNode(context.Background(), TreeNodeRow{
		ID:         id,
		TreeID:     consumerTree,
		UserID:     userID,
		ParentID:   ptr(posParent),
		SponsorID:  ptr(posSponsor),
		Depth:      1,
		EnrolledAt: posEnrolled,
	}))
	// The row above is active, so seed a tombstone before any active row for
	// the same user, or the insert refuses it.
	if removedAt != nil {
		setMemoryRemovedAt(t, store, id, *removedAt)
	}
}

// seedRootRow writes a depth-0 row with no parent, the shape handleRootAdded
// stores.
func seedRootRow(t *testing.T, store *MemoryTreeStore, id, userID string, removedAt *time.Time) {
	t.Helper()
	require.NoError(t, store.insertNode(context.Background(), TreeNodeRow{
		ID:         id,
		TreeID:     consumerTree,
		UserID:     userID,
		SponsorID:  ptr(posSponsor),
		Depth:      0,
		EnrolledAt: posEnrolled,
	}))
	// The row above is active, so seed a tombstone before any active root or
	// any active row for the same user, or the insert refuses it.
	if removedAt != nil {
		setMemoryRemovedAt(t, store, id, *removedAt)
	}
}

// readFailingStore fails the tombstone-aware read and leaves every other
// method to the embedded store.
type readFailingStore struct {
	*MemoryTreeStore
	err error
}

func (s *readFailingStore) GetNodeIncludingRemoved(_ context.Context, _, _ string) (*TreeNodeRow, error) {
	return nil, s.err
}

// Exactly one tombstone, so the read cannot return someone else's row and
// pass this test for the wrong reason.
func TestHandleNodePlaced_ReplayedAfterRemoval(t *testing.T) {
	tr := &reconcileTransport{}
	c, store := newReconcileConsumer(t, tr)
	ev := makeEvent(EventTypeNodePlaced, placedPayload(treeTypeBinary, intPtr(1)))
	removed := posEnrolled.Add(time.Hour)
	seedRow(t, store, ev.ID, posUser, &removed)

	err := deliver(context.Background(), c, ev)

	require.Error(t, err)
	assert.ErrorIs(t, err, ErrReplayedPlacement)
	assert.Contains(t, err.Error(), "removed at", "the read returned a tombstone, not an absent or active row")
	assert.Empty(t, tr.mutationOps, "a replayed placement never reaches the engine")
}

func TestHandleNodePlaced_SkippedInsertOfThisEventsActiveRowReachesTheEngine(t *testing.T) {
	tr := &reconcileTransport{}
	c, store := newReconcileConsumer(t, tr)
	ev := makeEvent(EventTypeNodePlaced, placedPayload(treeTypeBinary, intPtr(1)))
	seedRow(t, store, ev.ID, posUser, nil)

	err := deliver(context.Background(), c, ev)

	require.NoError(t, err)
	assert.Equal(t, []string{"add_node"}, tr.mutationOps, "the lost-reply case still reaches the engine")
}

func TestHandleNodePlaced_SkippedInsertMatchesAnUppercaseEventID(t *testing.T) {
	tr := &reconcileTransport{}
	c, store := newReconcileConsumer(t, tr)
	ev := makeEvent(EventTypeNodePlaced, placedPayload(treeTypeBinary, intPtr(1)))
	seedRow(t, store, ev.ID, posUser, nil)
	ev.ID = strings.ToUpper(ev.ID)

	err := deliver(context.Background(), c, ev)

	require.NoError(t, err)
	assert.Equal(t, []string{"add_node"}, tr.mutationOps)
}

func TestHandleRootAdded_SkippedInsertMatchesAnUppercaseEventID(t *testing.T) {
	tr := &reconcileTransport{}
	c, store := newRootConsumer(tr)
	ev := makeEvent(EventTypeRootAdded, rootPayload())
	require.NoError(t, store.insertNode(context.Background(), TreeNodeRow{
		ID:         ev.ID,
		TreeID:     consumerTree,
		UserID:     posUser,
		SponsorID:  ptr(posUser),
		Depth:      0,
		EnrolledAt: posEnrolled,
	}))
	ev.ID = strings.ToUpper(ev.ID)

	err := deliver(context.Background(), c, ev)

	require.NoError(t, err)
	assert.Equal(t, []string{"add_root"}, tr.mutationOps)
}

// The colliding event ID belongs to another user, so the read for this tree
// and user finds nothing at all.
func TestHandleNodePlaced_SkippedInsertWithNoRowForThisUser(t *testing.T) {
	tr := &reconcileTransport{}
	c, store := newReconcileConsumer(t, tr)
	ev := makeEvent(EventTypeNodePlaced, placedPayload(treeTypeBinary, intPtr(1)))
	seedRow(t, store, ev.ID, posOther, nil)

	err := deliver(context.Background(), c, ev)

	require.Error(t, err)
	assert.ErrorIs(t, err, ErrReplayedPlacement)
	assert.Contains(t, err.Error(), "no row", "the message reports what the read returned")
	assert.Empty(t, tr.mutationOps, "the engine is not called")
}

// A later event placed this user again, so the read returns that row rather
// than the tombstone the insert collided with.
func TestHandleNodePlaced_SupersededByALaterPlacement(t *testing.T) {
	tr := &reconcileTransport{}
	c, store := newReconcileConsumer(t, tr)
	ev := makeEvent(EventTypeNodePlaced, placedPayload(treeTypeBinary, intPtr(1)))
	removed := posEnrolled.Add(time.Hour)
	seedRow(t, store, ev.ID, posUser, &removed)
	seedRow(t, store, supersedingEventID, posUser, nil)

	err := deliver(context.Background(), c, ev)

	require.Error(t, err)
	assert.ErrorIs(t, err, ErrReplayedPlacement)
	assert.Contains(t, err.Error(), supersedingEventID, "the message names the row the read returned")
	assert.Empty(t, tr.mutationOps, "a superseded placement never reaches the engine")
}

// Both rows are tombstones, so the read returns the more recent one and this
// event's own tombstone is invisible.
func TestHandleNodePlaced_SupersededAndRemovedAgain(t *testing.T) {
	tr := &reconcileTransport{}
	c, store := newReconcileConsumer(t, tr)
	ev := makeEvent(EventTypeNodePlaced, placedPayload(treeTypeBinary, intPtr(1)))
	early := posEnrolled.Add(time.Hour)
	late := posEnrolled.Add(2 * time.Hour)
	seedRow(t, store, ev.ID, posUser, &early)
	seedRow(t, store, supersedingEventID, posUser, &late)

	err := deliver(context.Background(), c, ev)

	require.Error(t, err)
	assert.ErrorIs(t, err, ErrReplayedPlacement)
	assert.Contains(t, err.Error(), supersedingEventID, "the message names the row the read returned")
	assert.Empty(t, tr.mutationOps, "the engine is not called")
}

func TestHandleRootAdded_ReplayedAfterRemoval(t *testing.T) {
	tr := &reconcileTransport{}
	c, store := newRootConsumer(tr)
	ev := makeEvent(EventTypeRootAdded, rootPayload())
	removed := posEnrolled.Add(time.Hour)
	seedRootRow(t, store, ev.ID, posUser, &removed)

	err := deliver(context.Background(), c, ev)

	require.Error(t, err)
	assert.ErrorIs(t, err, ErrReplayedPlacement)
	assert.Contains(t, err.Error(), "removed at", "the read returned a tombstone, not an absent or active row")
	assert.Empty(t, tr.mutationOps, "a replayed root never reaches the engine")
}

func TestHandleRootAdded_SkippedInsertOfThisEventsActiveRowReachesTheEngine(t *testing.T) {
	tr := &reconcileTransport{}
	c, store := newRootConsumer(tr)
	ev := makeEvent(EventTypeRootAdded, rootPayload())
	seedRootRow(t, store, ev.ID, posUser, nil)

	err := deliver(context.Background(), c, ev)

	require.NoError(t, err)
	assert.Equal(t, []string{"add_root"}, tr.mutationOps, "the lost-reply case still reaches the engine")
}

// A redelivered root whose row is already stored must not lose that row when
// the engine disagrees. The row is durable and depth 0, and a tree with no
// active depth-0 row stops loading.
func TestHandleRootAdded_ReplayKeepsTheStoredRowWhenTheEngineDisagrees(t *testing.T) {
	tr := &reconcileTransport{
		models:      []modeledReply{modelRootHeldOnAddRoot},
		mutationErr: &EngineError{Code: engineCodeRootAlreadyExists, Message: "tree already has a root node"},
		position:    &EnginePosition{UserID: posUser, Depth: 0, EnrolledAt: posEnrolled.Unix() + 1},
	}
	store := &deleteRecordingStore{MemoryTreeStore: NewMemoryTreeStore()}
	c := NewTreeEventConsumer(store, newEngineClientWithTransport(tr))
	c.retryDelay = 0
	ctx := context.Background()
	ev := makeEvent(EventTypeRootAdded, rootPayload())
	require.NoError(t, store.ProjectInsert(ctx, TreeNodeRow{
		ID: ev.ID, TreeID: consumerTree, UserID: posUser, SponsorID: ptr(posSponsor), Depth: 0, EnrolledAt: posEnrolled,
	}, ev.Version))

	err := deliver(ctx, c, ev)

	require.Error(t, err, "a disagreeing engine is still a divergence")
	assert.ErrorContains(t, err, "this delivery's insert was skipped")
	assert.Empty(t, store.attempts, "undo calls")
	assert.NotNil(t, activeRow(t, store.MemoryTreeStore, posUser), "the stored row survives a replay this call did not insert")
}

func TestHandleNodePlaced_SkippedInsertReportsAFailedRead(t *testing.T) {
	tr := &reconcileTransport{}
	backing := NewMemoryTreeStore()
	seedParent(t, backing)
	store := &readFailingStore{MemoryTreeStore: backing, err: errors.New("read timed out")}
	c := NewTreeEventConsumer(store, newEngineClientWithTransport(tr))
	c.retryDelay = 0
	ev := makeEvent(EventTypeNodePlaced, placedPayload(treeTypeBinary, intPtr(1)))
	seedRow(t, backing, ev.ID, posUser, nil)

	err := deliver(context.Background(), c, ev)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "read timed out", "the read failure reaches the caller")
	assert.NotErrorIs(t, err, ErrReplayedPlacement, "a failed read is not a refusal")
	assert.ErrorIs(t, err, ErrNodeAlreadyProjected, "and it still carries the insert that was skipped")
	assert.Empty(t, tr.mutationOps, "the engine is not called on an unanswered read")
}

// The whole assembled message is pinned, not just the sentinel, because a
// sentinel match survives any rewording. The opening clause has to hold in
// every case, including one where this event's row is active under another
// user. Any change to it or to the wrapper should fail here and be read in
// every case.
//
// The event id is fixed rather than taken from makeEvent, whose counter moves
// with test selection, and RemovedAt is fixed so the rendered timestamp does
// not move between runs. Both are pinned at the fixture so the assertion can
// be on the whole string.
func TestCheckReplayedInsert_MessageText(t *testing.T) {
	const evID = "ffffffff-ffff-4fff-8fff-ffffffffffff"
	early := posEnrolled.Add(time.Hour)
	late := posEnrolled.Add(2 * time.Hour)
	skipped := "(insert affected no rows; a row with this event id exists: id=" + evID + ")"

	cases := []struct {
		name  string
		seed  func(*testing.T, *MemoryTreeStore)
		reads string
	}{
		{
			name:  "this event's row is active under another user",
			seed:  func(t *testing.T, s *MemoryTreeStore) { seedRow(t, s, evID, posOther, nil) },
			reads: "no row",
		},
		{
			name:  "this event's own tombstone",
			seed:  func(t *testing.T, s *MemoryTreeStore) { seedRow(t, s, evID, posUser, &early) },
			reads: "a row carrying event " + evID + ", removed at 2026-03-04T06:06:07Z",
		},
		{
			name: "a later event holds an active row",
			seed: func(t *testing.T, s *MemoryTreeStore) {
				seedRow(t, s, evID, posUser, &early)
				seedRow(t, s, supersedingEventID, posUser, nil)
			},
			reads: "an active row carrying event " + supersedingEventID,
		},
		{
			name: "a later event's tombstone",
			seed: func(t *testing.T, s *MemoryTreeStore) {
				seedRow(t, s, evID, posUser, &early)
				seedRow(t, s, supersedingEventID, posUser, &late)
			},
			reads: "a row carrying event " + supersedingEventID + ", removed at 2026-03-04T07:06:07Z",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := &reconcileTransport{}
			c, store := newReconcileConsumer(t, tr)
			tc.seed(t, store)
			ev := makeEvent(EventTypeNodePlaced, placedPayload(treeTypeBinary, intPtr(1)))
			ev.ID = evID

			err := deliver(context.Background(), c, ev)

			require.Error(t, err)
			assert.Equal(t,
				"no active row for this tree and user carries this event: the read for "+
					posUser+" in tree "+consumerTree+" returned "+tc.reads+" "+skipped,
				err.Error())
		})
	}
}

// The whole assembled message on the Postgres store, for an event whose row is
// active under another user.
func TestCheckReplayedInsert_PostgresMessageText(t *testing.T) {
	store := newTestPostgresTreeStore(t)
	ctx := context.Background()
	const evID = "ffffffff-ffff-4fff-8fff-ffffffffffff"
	tree := testTreeUUID(77)

	require.NoError(t, insertNode(ctx, store.pool, makeUUIDNode(testNodeUUID(1), tree, posParent, 0, nil, nil, nil)))
	require.NoError(t, insertNode(ctx, store.pool, makeUUIDNode(evID, tree, posOther, 1, ptr(posParent), ptr(posSponsor), intPtr(0))))

	c := NewTreeEventConsumer(store, newEngineClientWithTransport(&reconcileTransport{}))
	c.retryDelay = 0
	payload := placedPayload(treeTypeBinary, intPtr(1))
	payload.TreeID = tree
	ev := makeEvent(EventTypeNodePlaced, payload)
	ev.ID = evID
	ev.Stream = TreeStreamName(tree)

	err := deliver(ctx, c, ev)

	require.Error(t, err)
	assert.Equal(t,
		"no active row for this tree and user carries this event: the read for "+posUser+
			" in tree "+tree+" returned no row (insert affected no rows; a row with this event id exists: id="+evID+
			"; this insert was for tree="+tree+" user="+posUser+")",
		err.Error())
}

func TestTreeConsumer_ARemovalTombstonesTheUserOnEveryTreeType(t *testing.T) {
	for _, tc := range []struct {
		treeType string
		mode     PruningMode
		position *int
	}{
		{treeTypeUnilevel, "", nil},
		{treeTypeBinary, "", intPtr(0)},
		{treeTypeMatrix, PruningPromoteEarliest, intPtr(0)},
		{treeTypeMatrix, PruningHoldingTank, intPtr(0)},
	} {
		t.Run(strings.TrimSpace(tc.treeType+" "+string(tc.mode)), func(t *testing.T) {
			ctx := context.Background()
			store := NewMemoryTreeStore()
			engine := newFakeWriterEngine()
			if tc.treeType == treeTypeMatrix {
				require.NoError(t, engine.CreateMatrixTree(ctx, writerTree, 3, "breadth_first"))
			} else {
				require.NoError(t, engine.CreateTree(ctx, writerTree, tc.treeType))
			}
			require.NoError(t, engine.AddRoot(ctx, writerTree, writerRoot, writeTime.Unix()))
			if tc.treeType == treeTypeMatrix {
				require.NoError(t, engine.AddNodeAt(ctx, writerTree, writerChild, writerRoot, writerRoot, 0, writeTime.Unix()))
			} else {
				var opts []AddNodeOption
				if tc.position != nil {
					opts = append(opts, WithPosition(*tc.position))
				}
				require.NoError(t, engine.AddNode(ctx, writerTree, writerChild, writerRoot, writerRoot, writeTime.Unix(), opts...))
			}
			require.NoError(t, store.insertNode(ctx, makeUUIDNode(testNodeUUID(1), writerTree, writerRoot, 0, nil, ptr(writerRoot), nil)))
			require.NoError(t, store.insertNode(ctx, makeUUIDNode(testNodeUUID(2), writerTree, writerChild, 1,
				ptr(writerRoot), ptr(writerRoot), tc.position)))
			consumer := NewTreeEventConsumer(store, engine)

			event := versionedEvent(t, writerTree, 3, EventTypeNodeRemoved, NodeRemovedPayload{
				TreeID: writerTree, UserID: writerChild, RemovedAt: writeTime, TreeType: tc.treeType, PruningMode: tc.mode,
			})

			err := deliver(ctx, consumer, event)

			require.NoError(t, err)
			row, err := store.GetNode(ctx, writerTree, writerChild)
			require.NoError(t, err)
			assert.Nil(t, row, "the removal left %s active", writerChild)
			tomb, err := store.GetNodeIncludingRemoved(ctx, writerTree, writerChild)
			require.NoError(t, err)
			require.NotNil(t, tomb, "no row read back for %s after the removal", writerChild)
			require.NotNil(t, tomb.RemovedByEventID, "no removal stamp read back for %s after the removal", writerChild)
			assert.Equal(t, event.ID, *tomb.RemovedByEventID)
		})
	}
}

func TestTreeConsumer_RefusesARemovalWhoseShapeTheEngineCannotApply(t *testing.T) {
	for _, tc := range []struct {
		name     string
		treeType string
		mode     PruningMode
	}{
		{"a mode on a unilevel removal", treeTypeUnilevel, PruningHoldingTank},
		{"an unknown mode on a matrix removal", treeTypeMatrix, "prune_all"},
		{"an unsupported tree_type", "ternary", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := NewMemoryTreeStore()
			engine := newFakeWriterEngine()
			var position *int
			if tc.treeType == treeTypeMatrix {
				position = intPtr(0)
				require.NoError(t, engine.CreateMatrixTree(ctx, writerTree, 3, "breadth_first"))
				require.NoError(t, engine.AddRoot(ctx, writerTree, writerRoot, writeTime.Unix()))
				require.NoError(t, engine.AddNodeAt(ctx, writerTree, writerChild, writerRoot, writerRoot, 0, writeTime.Unix()))
			} else {
				require.NoError(t, engine.CreateTree(ctx, writerTree, treeTypeUnilevel))
				require.NoError(t, engine.AddRoot(ctx, writerTree, writerRoot, writeTime.Unix()))
				require.NoError(t, engine.AddNode(ctx, writerTree, writerChild, writerRoot, writerRoot, writeTime.Unix()))
			}
			require.NoError(t, store.insertNode(ctx, makeUUIDNode(testNodeUUID(1), writerTree, writerRoot, 0, nil, ptr(writerRoot), nil)))
			require.NoError(t, store.insertNode(ctx, makeUUIDNode(testNodeUUID(2), writerTree, writerChild, 1,
				ptr(writerRoot), ptr(writerRoot), position)))
			consumer := NewTreeEventConsumer(store, engine)

			err := deliver(ctx, consumer, versionedEvent(t, writerTree, 3, EventTypeNodeRemoved, NodeRemovedPayload{
				TreeID: writerTree, UserID: writerChild, RemovedAt: writeTime, TreeType: tc.treeType, PruningMode: tc.mode,
			}))

			require.ErrorIs(t, err, ErrUnprojectableEvent)
			assert.Contains(t, engine.trees[writerTree].nodes, writerChild, "the engine removed %s", writerChild)
			row, err := store.GetNode(ctx, writerTree, writerChild)
			require.NoError(t, err)
			assert.NotNil(t, row, "the store removed %s", writerChild)
		})
	}
}

// lostReplyMatrixEngine passes every matrix removal to its fake. If the first
// removal succeeds, it replaces the reply with an error, as if it was lost.
type lostReplyMatrixEngine struct {
	*fakeWriterEngine
	attempts int
}

func (e *lostReplyMatrixEngine) RemoveMatrixNode(ctx context.Context, structure, userID string, mode PruningMode) (*MatrixRemovalResult, error) {
	e.attempts++
	r, err := e.fakeWriterEngine.RemoveMatrixNode(ctx, structure, userID, mode)
	if err == nil && e.attempts == 1 {
		return nil, errors.New("lostReplyMatrixEngine: the reply to the first removal was lost")
	}
	return r, err
}

// writeSpyStore records each write it overrides before delegating.
type writeSpyStore struct {
	*MemoryTreeStore
	writes []string
}

func (s *writeSpyStore) ProjectInsert(ctx context.Context, n TreeNodeRow, v int64) error {
	s.writes = append(s.writes, "ProjectInsert")
	return s.MemoryTreeStore.ProjectInsert(ctx, n, v)
}

func (s *writeSpyStore) ProjectRemoval(ctx context.Context, treeID string, r RemovalProjection, eventID string, v int64) error {
	s.writes = append(s.writes, "ProjectRemoval")
	return s.MemoryTreeStore.ProjectRemoval(ctx, treeID, r, eventID, v)
}

func (s *writeSpyStore) UndoRootProjection(ctx context.Context, treeID, userID string, v int64) error {
	s.writes = append(s.writes, "UndoRootProjection")
	return s.MemoryTreeStore.UndoRootProjection(ctx, treeID, userID, v)
}

func (s *writeSpyStore) ProjectRejection(ctx context.Context, treeID, eventID, rejectionID string, v int64) error {
	s.writes = append(s.writes, "ProjectRejection")
	return s.MemoryTreeStore.ProjectRejection(ctx, treeID, eventID, rejectionID, v)
}

func TestTreeConsumer_AMatrixRemovalWhoseReplyWasLostRefusesAndWritesNothing(t *testing.T) {
	ctx := context.Background()
	inner := NewMemoryTreeStore()
	require.NoError(t, inner.insertNode(ctx, makeUUIDNode(testNodeUUID(1), writerTree, writerRoot, 0, nil, ptr(writerRoot), nil)))
	require.NoError(t, inner.insertNode(ctx, makeUUIDNode(testNodeUUID(2), writerTree, writerChild, 1,
		ptr(writerRoot), ptr(writerRoot), intPtr(0))))
	store := &writeSpyStore{MemoryTreeStore: inner}
	engine := &lostReplyMatrixEngine{fakeWriterEngine: newFakeWriterEngine()}
	require.NoError(t, engine.CreateMatrixTree(ctx, writerTree, 3, "breadth_first"))
	require.NoError(t, engine.AddRoot(ctx, writerTree, writerRoot, writeTime.Unix()))
	require.NoError(t, engine.AddNodeAt(ctx, writerTree, writerChild, writerRoot, writerRoot, 0, writeTime.Unix()))
	consumer := NewTreeEventConsumer(store, engine)
	consumer.retryDelay = 0
	event := versionedEvent(t, writerTree, 3, EventTypeNodeRemoved, NodeRemovedPayload{TreeID: writerTree,
		UserID: writerChild, RemovedAt: writeTime, TreeType: treeTypeMatrix, PruningMode: PruningPromoteEarliest})
	before := readProjectionState(t, inner, writerTree, writerRoot, writerChild)

	err := deliver(ctx, consumer, event)

	var notProjected *RemovalNotProjectedError
	require.ErrorAs(t, err, &notProjected)
	assert.Equal(t, writerTree, notProjected.TreeID)
	assert.Equal(t, writerChild, notProjected.UserID)
	assert.Equal(t, event.ID, notProjected.EventID)
	assert.Equal(t, 2, engine.attempts)
	assert.Empty(t, store.writes)
	assert.Equal(t, before, readProjectionState(t, inner, writerTree, writerRoot, writerChild))
}

// deadlineRecordingStore records the time left on ProjectRemoval's context. It blocks until the context ends when block is set,
// and otherwise returns nil without writing.
type deadlineRecordingStore struct {
	*deleteRecordingStore
	left  time.Duration
	ok    bool
	block bool
}

func (s *deadlineRecordingStore) ProjectRemoval(ctx context.Context, _ string, _ RemovalProjection, _ string, _ int64) error {
	var dl time.Time
	dl, s.ok = ctx.Deadline()
	s.left = time.Until(dl)
	if s.block {
		<-ctx.Done()
		return fmt.Errorf("blocked write: %w", ctx.Err())
	}
	return nil
}

func TestHandleNodeRemoved_GivesTheStoreADeadlineCountingEveryList(t *testing.T) {
	sponsored := `{"user_id":"` + testUserUUID(31) + `","new_sponsor_id":"` + posSponsor + `"}`
	moved := `{"user_id":"` + testUserUUID(41) + `","parent_id":"` + posParent + `","position":0,"depth":1}`
	matrix := removedPayload()
	matrix.TreeType, matrix.PruningMode = treeTypeMatrix, PruningPromoteEarliest
	cases := []struct {
		name     string
		response string
		payload  NodeRemovedPayload
		rows     int
	}{
		{"the removed user alone", `{"responsored":[]}`, removedPayload(), 1},
		{"three re-sponsored recruits", `{"responsored":[` + sponsored + `,` + sponsored + `,` + sponsored + `]}`, removedPayload(), 4},
		{"two relocated survivors", `{"removed":"` + posUser + `","moved_to_tank":[],"responsored":[],"relocated":[` +
			moved + `,` + moved + `]}`, matrix, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := &reconcileTransport{mutationResponse: json.RawMessage(tc.response)}
			store := &deadlineRecordingStore{deleteRecordingStore: &deleteRecordingStore{MemoryTreeStore: NewMemoryTreeStore()}}
			c := NewTreeEventConsumer(store, newEngineClientWithTransport(tr))
			c.retryDelay = 0
			c.removalFloor, c.removalPerRow = 3*time.Second, time.Second

			require.NoError(t, deliver(context.Background(), c, makeEvent(EventTypeNodeRemoved, tc.payload)))

			want := 3*time.Second + time.Duration(tc.rows)*time.Second
			require.True(t, store.ok, "ProjectRemoval got a context with no deadline")
			assert.LessOrEqual(t, store.left, want)
			assert.Greater(t, store.left, want-500*time.Millisecond)
		})
	}
}

func TestHandleNodeRemoved_DefaultsToAFiveSecondFloorAndAHundredMicrosecondsARow(t *testing.T) {
	c := NewTreeEventConsumer(NewMemoryTreeStore(), nil)
	assert.Equal(t, 5*time.Second, c.removalFloor)
	assert.Equal(t, 100*time.Microsecond, c.removalPerRow)
}

func TestHandleNodeRemoved_ARemovalPastItsDeadlineNamesTheDeadline(t *testing.T) {
	tr := &reconcileTransport{mutationResponse: json.RawMessage(`{"responsored":[]}`)}
	store := &deadlineRecordingStore{deleteRecordingStore: &deleteRecordingStore{MemoryTreeStore: NewMemoryTreeStore()}, block: true}
	c := NewTreeEventConsumer(store, newEngineClientWithTransport(tr))
	c.retryDelay = 0
	c.removalFloor, c.removalPerRow = 20*time.Millisecond, 0

	err := deliver(context.Background(), c, makeEvent(EventTypeNodeRemoved, removedPayload()))

	require.ErrorContains(t, err, "remove node and re-sponsor recruits: the removal projection's 20ms deadline, for 1 rows, ended: context deadline exceeded: blocked write: ")
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}

// opaqueTimeoutStore blocks ProjectRemoval until its context ends, then returns an error that does not wrap the context's.
type opaqueTimeoutStore struct {
	*deleteRecordingStore
}

func (s *opaqueTimeoutStore) ProjectRemoval(ctx context.Context, _ string, _ RemovalProjection, _ string, _ int64) error {
	<-ctx.Done()
	return errors.New("ERROR: canceling statement due to user request (SQLSTATE 57014)")
}

func TestHandleNodeRemoved_ADeadlineStaysReachableWhenTheStoreDropsIt(t *testing.T) {
	tr := &reconcileTransport{mutationResponse: json.RawMessage(`{"responsored":[]}`)}
	store := &opaqueTimeoutStore{deleteRecordingStore: &deleteRecordingStore{MemoryTreeStore: NewMemoryTreeStore()}}
	c := NewTreeEventConsumer(store, newEngineClientWithTransport(tr))
	c.retryDelay = 0
	c.removalFloor, c.removalPerRow = 20*time.Millisecond, 0

	err := deliver(context.Background(), c, makeEvent(EventTypeNodeRemoved, removedPayload()))

	require.ErrorContains(t, err, "the removal projection's 20ms deadline, for 1 rows, ended: ")
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}
