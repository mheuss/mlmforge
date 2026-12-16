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
	if op == "apply_change" && r.err == nil {
		return applyAnswer(params)
	}
	return r.response, r.err
}

// applyAnswer answers an apply_change whose steps place users or detach single
// nodes, with each placed user one level below the root.
func applyAnswer(params json.RawMessage) (json.RawMessage, error) {
	var p struct {
		Steps []ChangeStep `json:"steps"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	moved, gone := []map[string]any{}, []string{}
	for _, step := range p.Steps {
		switch step.Kind {
		case StepPlace:
			moved = append(moved, map[string]any{"user_id": step.UserID, "parent_id": step.ParentID, "position": step.Position, "depth": 1})
		case StepDetachLeaf, StepDetachNode:
			gone = append(gone, step.UserID)
		}
	}
	return json.Marshal(map[string]any{"tombstoned": gone, "moved": moved, "detached_subtrees": []string{}})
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
	userRoot    = testUserUUID(901)
	userChild   = testUserUUID(902)
	userNew     = testUserUUID(903)
	userLeaf    = testUserUUID(904)
	userRecruit = testUserUUID(906)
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

	require.Len(t, transport.calls, 1)
	assert.Equal(t, "apply_change", transport.calls[0].op)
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

	require.Len(t, transport.calls, 1)
	assert.Equal(t, "apply_change", transport.calls[0].op)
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

func TestTreeConsumer_HandleNodesChanged(t *testing.T) {
	store := NewMemoryTreeStore()
	transport := newRecordingTransport()
	engine := newEngineClientWithTransport(transport)
	consumer := NewTreeEventConsumer(store, engine)

	// Insert node first.
	node := makeNode(consumerTree, userLeaf, 1, ptr(userRoot), ptr(userRoot), nil)
	require.NoError(t, store.insertNode(context.Background(), node))

	event := makeEvent(EventTypeNodesChanged, removalIn(consumerTree, treeTypeUnilevel, userLeaf))

	err := deliver(context.Background(), consumer, event)
	require.NoError(t, err)

	// Verify store projection (soft-deleted).
	got, err := store.GetNode(context.Background(), consumerTree, userLeaf)
	require.NoError(t, err)
	assert.Nil(t, got, "node should be soft-deleted")

	require.Len(t, transport.calls, 1)
	assert.Equal(t, "apply_change", transport.calls[0].op)
}

func TestTreeConsumer_RefusesANodeRemovedByName(t *testing.T) {
	store := &writeSpyStore{MemoryTreeStore: NewMemoryTreeStore()}
	transport := newRecordingTransport()
	consumer := NewTreeEventConsumer(store, newEngineClientWithTransport(transport))
	event := makeEvent(EventTypeNodeRemoved, map[string]string{"tree_id": consumerTree, "user_id": userLeaf})

	err := consumer.HandleEvent(context.Background(), treeShape{treeType: treeTypeUnilevel}, event)

	require.EqualError(t, err, "event "+event.ID+" at version 1 in stream tree-"+consumerTree+` has type "tree.node_removed", which is not projected`)
	assert.Empty(t, transport.calls)
	assert.Empty(t, store.writes)
}

func TestTreeConsumer_NodesChangedRejectsWrongStream(t *testing.T) {
	store := NewMemoryTreeStore()
	transport := newRecordingTransport()
	engine := newEngineClientWithTransport(transport)
	consumer := NewTreeEventConsumer(store, engine)

	node := makeNode(consumerTree, userLeaf, 1, ptr(userRoot), ptr(userRoot), nil)
	require.NoError(t, store.insertNode(context.Background(), node))

	event := makeEvent(EventTypeNodesChanged, removalIn(consumerTree, treeTypeUnilevel, userLeaf))
	event.Stream = "tree-other"

	err := deliver(context.Background(), consumer, event)
	require.Error(t, err)
	assert.EqualError(t, err,
		`nodes_changed for `+userLeaf+` in tree `+consumerTree+` arrived on stream "tree-other", want "tree-`+consumerTree+`"`,
		"the message names the event, the node, the tree, and both streams")

	assert.Empty(t, transport.calls, "no engine call for a rejected event")

	got, storeErr := store.GetNode(context.Background(), consumerTree, userLeaf)
	require.NoError(t, storeErr)
	assert.NotNil(t, got, "the existing row must survive a rejected removal")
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

func TestTreeConsumer_UnknownEventType(t *testing.T) {
	store := &writeSpyStore{MemoryTreeStore: NewMemoryTreeStore()}
	transport := newRecordingTransport()
	engine := newEngineClientWithTransport(transport)
	consumer := NewTreeEventConsumer(store, engine)

	event := makeEvent("tree.unknown", map[string]string{"foo": "bar"})
	event.Version = 7

	err := deliver(context.Background(), consumer, event)

	require.EqualError(t, err, fmt.Sprintf(
		"event %s at version %d in stream %s has type %q, which the consumer does not know; nothing was projected",
		event.ID, event.Version, event.Stream, "tree.unknown"))
	assert.Empty(t, transport.calls)
	assert.Empty(t, store.writes)
	projected, found, verr := store.ProjectedVersion(context.Background(), consumerTree)
	require.NoError(t, verr)
	assert.False(t, found, "tree %s has projected version %d", consumerTree, projected)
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

func TestTreeConsumer_MalformedNodesChanged(t *testing.T) {
	store := NewMemoryTreeStore()
	transport := newRecordingTransport()
	engine := newEngineClientWithTransport(transport)
	consumer := NewTreeEventConsumer(store, engine)

	event := platform.Event{
		ID:      "00000000-0000-0000-0000-000000000001",
		Stream:  "tree-" + consumerTree,
		Type:    EventTypeNodesChanged,
		Version: 1,
		Payload: json.RawMessage(`{not json}`),
	}

	err := deliver(context.Background(), consumer, event)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unmarshal nodes_changed payload")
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
			err:  &EngineError{Code: engineCodeChangeStepRefused, Message: "taken"},
			code: engineCodeUserNotFound,
			want: false,
		},
		{
			// A type assertion in place of errors.As fails this row.
			name: "wrapped EngineError with the code",
			err:  fmt.Errorf("engine apply_change failed: %w", &EngineError{Code: engineCodeChangeStepRefused}),
			code: engineCodeChangeStepRefused,
			want: true,
		},
		{
			name: "twice-wrapped EngineError with the code",
			err: fmt.Errorf("handle nodes_changed: %w",
				fmt.Errorf("engine apply_change failed: %w", &EngineError{Code: engineCodeSponsorlessNonRoot})),
			code: engineCodeSponsorlessNonRoot,
			want: true,
		},
		{
			name: "wrapped EngineError with a different code",
			err:  fmt.Errorf("engine apply_change failed: %w", &EngineError{Code: engineCodeChangeStepRefused}),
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

// modeledReply names the engine state a scripted refusal stands for.
type modeledReply struct {
	op    string
	code  string
	state string
}

var modelRefusedStep = modeledReply{"apply_change", engineCodeChangeStepRefused, "the user a detach_leaf names has children"}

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
	if op == "apply_change" {
		return applyAnswer(params)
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
	refusal := &EngineError{Code: engineCodeChangeStepRefused}

	t.Run("an unmodeled refusal panics with its op and code", func(t *testing.T) {
		tr := &reconcileTransport{mutationErr: refusal}

		assert.PanicsWithValue(t,
			"reconcileTransport scripted CHANGE_STEP_REFUSED for apply_change; its models list holds no entry for that pair",
			func() { _, _ = tr.Call(context.Background(), "apply_change", nil) })
	})
	t.Run("a modeled refusal is returned", func(t *testing.T) {
		tr := &reconcileTransport{models: []modeledReply{modelRefusedStep}, mutationErr: refusal}

		_, err := tr.Call(context.Background(), "apply_change", nil)

		assert.Same(t, refusal, err)
	})
	t.Run("a model for another op does not cover the refusal", func(t *testing.T) {
		tr := &reconcileTransport{models: []modeledReply{modelRefusedStep}, mutationErr: refusal}

		assert.Panics(t, func() { _, _ = tr.Call(context.Background(), "check_change", nil) })
	})
	t.Run("an unmodeled refusal in a reply sequence panics", func(t *testing.T) {
		tr := &reconcileTransport{mutationErrs: []error{errors.New("simulated transport failure"), refusal}}

		_, err := tr.Call(context.Background(), "apply_change", nil)

		assert.EqualError(t, err, "simulated transport failure")
		assert.Panics(t, func() { _, _ = tr.Call(context.Background(), "apply_change", nil) })
	})
	t.Run("a scripted get_position refusal needs a model", func(t *testing.T) {
		tr := &reconcileTransport{positionErr: &EngineError{Code: engineCodeUserNotFound}}

		assert.Panics(t, func() {
			_, _ = tr.Call(context.Background(), "get_position", json.RawMessage(`{"user_id":"u"}`))
		})
	})
	t.Run("a scripted transport failure needs no model", func(t *testing.T) {
		tr := &reconcileTransport{mutationErr: errors.New("simulated transport failure")}

		_, err := tr.Call(context.Background(), "apply_change", nil)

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

func newReconcileConsumer(t *testing.T, tr *reconcileTransport) (*TreeEventConsumer, *MemoryTreeStore) {
	t.Helper()
	store := NewMemoryTreeStore()
	seedParent(t, store)
	c := NewTreeEventConsumer(store, newEngineClientWithTransport(tr))
	return c, store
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
	return c, store
}

func activeRow(t *testing.T, store *MemoryTreeStore, userID string) *TreeNodeRow {
	t.Helper()
	row, err := store.GetNode(context.Background(), consumerTree, userID)
	require.NoError(t, err)
	return row
}

// responsorRecordingStore records the users each change gives a new sponsor,
// before and after its context check.
type responsorRecordingStore struct {
	*MemoryTreeStore
	responsors      []string
	wroteResponsors []string
}

func (c *responsorRecordingStore) ProjectChange(
	ctx context.Context, treeID string, r RemovalProjection, removalEventID string, eventVersion int64,
) error {
	c.responsors = append(c.responsors, r.Users...)
	if err := ctx.Err(); err != nil {
		return err
	}
	c.wroteResponsors = append(c.wroteResponsors, r.Users...)
	return c.MemoryTreeStore.ProjectChange(ctx, treeID, r, removalEventID, eventVersion)
}

func removedPayload() NodesChangedPayload {
	return removalIn(consumerTree, treeTypeUnilevel, posUser)
}

// seedRemovable puts an active row in the store for the user the event removes.
func seedRemovable(t *testing.T, store *responsorRecordingStore) {
	t.Helper()
	require.NoError(t, store.insertNode(context.Background(), TreeNodeRow{
		ID: "cafe0000-0000-4000-8000-0000000000aa", TreeID: consumerTree,
		UserID: posUser, Depth: 1, ParentID: ptr(posParent), EnrolledAt: posEnrolled,
	}))
}

func newRemovalConsumer(tr *reconcileTransport) (*TreeEventConsumer, *responsorRecordingStore) {
	store := &responsorRecordingStore{MemoryTreeStore: NewMemoryTreeStore()}
	c := NewTreeEventConsumer(store, newEngineClientWithTransport(tr))
	return c, store
}

func TestHandleNodesChanged_AnEngineRefusalIsNotRetriedAndWritesNothing(t *testing.T) {
	refusal := &EngineError{Code: engineCodeChangeStepRefused, Message: "step 0 (detach_leaf) refused: HAS_CHILDREN: 2 children"}
	tr := &reconcileTransport{models: []modeledReply{modelRefusedStep}, mutationErr: refusal}
	c, store := newRemovalConsumer(tr)
	seedRemovable(t, store)

	err := deliver(context.Background(), c, makeEvent(EventTypeNodesChanged, removedPayload()))

	require.ErrorIs(t, err, refusal)
	assert.Equal(t, []string{"apply_change"}, tr.mutationOps)
	assert.Empty(t, store.responsors)
}

func TestHandleNodesChanged_SucceedsAndWritesTheStore(t *testing.T) {
	tr := &reconcileTransport{}
	c, store := newRemovalConsumer(tr)
	seedRemovable(t, store)

	err := deliver(context.Background(), c, makeEvent(EventTypeNodesChanged, removedPayload()))

	require.NoError(t, err)
	assert.Equal(t, []string{posUser}, store.responsors, "the store write still runs")
	assert.Nil(t, activeRow(t, store.MemoryTreeStore, posUser))
}

func TestHandleNodesChanged_StampsTheTombstoneWithTheEventID(t *testing.T) {
	tr := &reconcileTransport{}
	c, store := newRemovalConsumer(tr)
	seedRemovable(t, store)
	event := makeEvent(EventTypeNodesChanged, removedPayload())

	require.NoError(t, deliver(context.Background(), c, event))

	tomb, err := store.GetNodeIncludingRemoved(context.Background(), consumerTree, posUser)
	require.NoError(t, err)
	require.NotNil(t, tomb)
	require.NotNil(t, tomb.RemovedByEventID, "the tombstone carries a removal stamp")
	assert.Equal(t, event.ID, *tomb.RemovedByEventID)
}

// The engine has already applied the removal and its reply carried the only
// copy of moved, so giving up on the store write is not a clean abort.
func TestHandleNodesChanged_StoreWriteSurvivesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	tr := &reconcileTransport{onMutation: cancel}
	store := &responsorRecordingStore{MemoryTreeStore: NewMemoryTreeStore()}
	c := NewTreeEventConsumer(store, newEngineClientWithTransport(tr))
	seedRemovable(t, store)

	err := deliver(ctx, c, makeEvent(EventTypeNodesChanged, removedPayload()))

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
}

func TestHandleNodePlaced_SkippedInsertOfThisEventsActiveRowSucceeds(t *testing.T) {
	tr := &reconcileTransport{}
	c, store := newReconcileConsumer(t, tr)
	ev := makeEvent(EventTypeNodePlaced, placedPayload(treeTypeBinary, intPtr(1)))
	seedRow(t, store, ev.ID, posUser, nil)

	err := deliver(context.Background(), c, ev)

	require.NoError(t, err)
	assert.Equal(t, []string{"apply_change"}, tr.mutationOps)
}

func TestHandleNodePlaced_SkippedInsertMatchesAnUppercaseEventID(t *testing.T) {
	tr := &reconcileTransport{}
	c, store := newReconcileConsumer(t, tr)
	ev := makeEvent(EventTypeNodePlaced, placedPayload(treeTypeBinary, intPtr(1)))
	seedRow(t, store, ev.ID, posUser, nil)
	ev.ID = strings.ToUpper(ev.ID)

	err := deliver(context.Background(), c, ev)

	require.NoError(t, err)
	assert.Equal(t, []string{"apply_change"}, tr.mutationOps)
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
	assert.Equal(t, []string{"apply_change"}, tr.mutationOps)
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
}

func TestHandleRootAdded_SkippedInsertOfThisEventsActiveRowSucceeds(t *testing.T) {
	tr := &reconcileTransport{}
	c, store := newRootConsumer(tr)
	ev := makeEvent(EventTypeRootAdded, rootPayload())
	seedRootRow(t, store, ev.ID, posUser, nil)

	err := deliver(context.Background(), c, ev)

	require.NoError(t, err)
	assert.Equal(t, []string{"apply_change"}, tr.mutationOps)
}

func TestHandleNodePlaced_SkippedInsertReportsAFailedRead(t *testing.T) {
	tr := &reconcileTransport{}
	backing := NewMemoryTreeStore()
	seedParent(t, backing)
	store := &readFailingStore{MemoryTreeStore: backing, err: errors.New("read timed out")}
	c := NewTreeEventConsumer(store, newEngineClientWithTransport(tr))
	ev := makeEvent(EventTypeNodePlaced, placedPayload(treeTypeBinary, intPtr(1)))
	seedRow(t, backing, ev.ID, posUser, nil)

	err := deliver(context.Background(), c, ev)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "read timed out", "the read failure reaches the caller")
	assert.NotErrorIs(t, err, ErrReplayedPlacement, "a failed read is not a refusal")
	assert.ErrorIs(t, err, ErrNodeAlreadyProjected, "and it still carries the insert that was skipped")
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
	leaf := NewChangeSet().DetachLeaf(writerChild).Steps()
	for _, tc := range []struct {
		name     string
		treeType string
		steps    []ChangeStep
		position *int
	}{
		{"unilevel", treeTypeUnilevel, leaf, nil},
		{"binary", treeTypeBinary, leaf, intPtr(0)},
		{"matrix leaf", treeTypeMatrix, leaf, intPtr(0)},
		{"matrix node", treeTypeMatrix, NewChangeSet().DetachNode(writerChild).Steps(), intPtr(0)},
		{"matrix subtree", treeTypeMatrix, NewChangeSet().DetachSubtree(writerChild, true).Steps(), intPtr(0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := NewMemoryTreeStore()
			engine := newFakeWriterEngine()
			if tc.treeType == treeTypeMatrix {
				require.NoError(t, engine.CreateMatrixTree(ctx, writerTree, 3, "breadth_first"))
			} else {
				require.NoError(t, engine.CreateTree(ctx, writerTree, tc.treeType))
			}
			require.NoError(t, seedRoot(ctx, engine, writerTree, writerRoot, writeTime.Unix()))
			if tc.position != nil {
				require.NoError(t, seedNodeAt(ctx, engine, writerTree, writerChild, writerRoot, writerRoot, *tc.position, writeTime.Unix()))
			} else {
				require.NoError(t, seedNode(ctx, engine, writerTree, writerChild, writerRoot, writerRoot, writeTime.Unix()))
			}
			require.NoError(t, store.insertNode(ctx, makeUUIDNode(testNodeUUID(1), writerTree, writerRoot, 0, nil, ptr(writerRoot), nil)))
			require.NoError(t, store.insertNode(ctx, makeUUIDNode(testNodeUUID(2), writerTree, writerChild, 1,
				ptr(writerRoot), ptr(writerRoot), tc.position)))
			consumer := NewTreeEventConsumer(store, engine)

			payload := removalIn(writerTree, tc.treeType, writerChild)
			payload.Steps = tc.steps
			event := versionedEvent(t, writerTree, 3, EventTypeNodesChanged, payload)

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

func TestTreeConsumer_RefusesANodesChangedWhoseShapeItCannotProject(t *testing.T) {
	for name, mutate := range map[string]func(*NodesChangedPayload){
		"another schema": func(p *NodesChangedPayload) { p.Schema = 2 },
		"a placement": func(p *NodesChangedPayload) {
			p.Steps = append(NewChangeSet().Place(writerOther, writerRoot, nil, writerRoot, 1).Steps(), p.Steps...)
		},
		"no steps":               func(p *NodesChangedPayload) { p.Steps = nil },
		"an unknown reason kind": func(p *NodesChangedPayload) { p.Reason.Kind = "promote" },
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store := NewMemoryTreeStore()
			engine := newFakeWriterEngine()
			require.NoError(t, engine.CreateTree(ctx, writerTree, treeTypeUnilevel))
			require.NoError(t, seedRoot(ctx, engine, writerTree, writerRoot, writeTime.Unix()))
			require.NoError(t, seedNode(ctx, engine, writerTree, writerChild, writerRoot, writerRoot, writeTime.Unix()))
			require.NoError(t, store.insertNode(ctx, makeUUIDNode(testNodeUUID(1), writerTree, writerRoot, 0, nil, ptr(writerRoot), nil)))
			require.NoError(t, store.insertNode(ctx, makeUUIDNode(testNodeUUID(2), writerTree, writerChild, 1,
				ptr(writerRoot), ptr(writerRoot), nil)))
			consumer := NewTreeEventConsumer(store, engine)
			payload := removalOf(writerChild)
			mutate(&payload)

			err := deliver(ctx, consumer, versionedEvent(t, writerTree, 3, EventTypeNodesChanged, payload))

			require.ErrorIs(t, err, ErrUnprojectableEvent)
			assert.Contains(t, engine.trees[writerTree].nodes, writerChild, "the engine removed %s", writerChild)
			row, err := store.GetNode(ctx, writerTree, writerChild)
			require.NoError(t, err)
			assert.NotNil(t, row, "the store removed %s", writerChild)
		})
	}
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

func (s *writeSpyStore) ProjectChange(ctx context.Context, treeID string, r RemovalProjection, eventID string, v int64) error {
	s.writes = append(s.writes, "ProjectChange")
	return s.MemoryTreeStore.ProjectChange(ctx, treeID, r, eventID, v)
}

func (s *writeSpyStore) ProjectRejection(ctx context.Context, treeID, eventID, rejectionID string, v int64) error {
	s.writes = append(s.writes, "ProjectRejection")
	return s.MemoryTreeStore.ProjectRejection(ctx, treeID, eventID, rejectionID, v)
}

func (s *writeSpyStore) ProjectTankDrop(ctx context.Context, treeID, userID, eventID string, v int64) error {
	s.writes = append(s.writes, "ProjectTankDrop")
	return s.MemoryTreeStore.ProjectTankDrop(ctx, treeID, userID, eventID, v)
}

// deadlineRecordingStore records the time left on ProjectChange's context. It blocks until the context ends when block is set,
// and otherwise returns nil without writing.
type deadlineRecordingStore struct {
	*responsorRecordingStore
	left  time.Duration
	ok    bool
	block bool
}

func (s *deadlineRecordingStore) ProjectChange(ctx context.Context, _ string, _ RemovalProjection, _ string, _ int64) error {
	var dl time.Time
	dl, s.ok = ctx.Deadline()
	s.left = time.Until(dl)
	if s.block {
		<-ctx.Done()
		return fmt.Errorf("blocked write: %w", ctx.Err())
	}
	return nil
}

func TestHandleNodesChanged_GivesTheStoreADeadlineCountingEveryList(t *testing.T) {
	one, two, three := testUserUUID(31), testUserUUID(32), testUserUUID(33)
	answer := func(moved, detached string, tombstoned ...string) json.RawMessage {
		return json.RawMessage(`{"tombstoned":["` + strings.Join(tombstoned, `","`) + `"],"moved":[` + moved + `],"detached_subtrees":[` + detached + `]}`)
	}
	move := func(user string) string {
		return `{"user_id":"` + user + `","parent_id":"` + posParent + `","position":null,"depth":1}`
	}
	member := func(user string) string { return `{"user_id":"` + user + `","sponsor_id":null,"enrolled_at":1}` }
	cases := []struct {
		name     string
		response json.RawMessage
		steps    []ChangeStep
		rows     int
	}{
		{"the removed user alone", answer("", "", posUser), NewChangeSet().DetachLeaf(posUser).Steps(), 1},
		{"three re-sponsored recruits", answer("", "", posUser), NewChangeSet().DetachLeaf(posUser).
			SetSponsor(one, posSponsor).SetSponsor(two, posSponsor).SetSponsor(three, posSponsor).Steps(), 4},
		{"two relocated survivors", answer(move(one)+","+move(two), "", posUser), NewChangeSet().DetachNode(posUser).
			Move(one, posParent, nil).Move(two, posParent, nil).Steps(), 3},
		{"two tanked users", answer("", `{"step_index":0,"to_tank":true,"members":[`+member(posUser)+`,`+member(one)+`]}`, posUser, one),
			NewChangeSet().DetachSubtree(posUser, true).Steps(), 4},
		{"two detached users kept out of the tank", answer("", `{"step_index":0,"to_tank":false,"members":[`+member(posUser)+`,`+member(one)+`]}`, posUser, one),
			NewChangeSet().DetachSubtree(posUser, false).Steps(), 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := &reconcileTransport{mutationResponse: tc.response}
			store := &deadlineRecordingStore{responsorRecordingStore: &responsorRecordingStore{MemoryTreeStore: NewMemoryTreeStore()}}
			c := NewTreeEventConsumer(store, newEngineClientWithTransport(tr))
			c.removalFloor, c.removalPerRow = 3*time.Second, time.Second
			payload := removedPayload()
			payload.Steps = tc.steps

			require.NoError(t, deliver(context.Background(), c, makeEvent(EventTypeNodesChanged, payload)))

			want := 3*time.Second + time.Duration(tc.rows)*time.Second
			require.True(t, store.ok, "ProjectChange got a context with no deadline")
			assert.LessOrEqual(t, store.left, want)
			assert.Greater(t, store.left, want-500*time.Millisecond)
		})
	}
}

func TestHandleNodesChanged_DefaultsToAFiveSecondFloorAndAHundredMicrosecondsARow(t *testing.T) {
	c := NewTreeEventConsumer(NewMemoryTreeStore(), nil)
	assert.Equal(t, 5*time.Second, c.removalFloor)
	assert.Equal(t, 100*time.Microsecond, c.removalPerRow)
}

func TestHandleNodesChanged_ARemovalPastItsDeadlineNamesTheDeadline(t *testing.T) {
	tr := &reconcileTransport{}
	store := &deadlineRecordingStore{responsorRecordingStore: &responsorRecordingStore{MemoryTreeStore: NewMemoryTreeStore()}, block: true}
	c := NewTreeEventConsumer(store, newEngineClientWithTransport(tr))
	c.removalFloor, c.removalPerRow = 20*time.Millisecond, 0

	err := deliver(context.Background(), c, makeEvent(EventTypeNodesChanged, removedPayload()))

	require.ErrorContains(t, err, "remove node and re-sponsor recruits: the projection's 20ms deadline, for 1 rows, ended: context deadline exceeded: blocked write: ")
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}

// opaqueTimeoutStore blocks ProjectChange until its context ends, then returns an error that does not wrap the context's.
type opaqueTimeoutStore struct {
	*responsorRecordingStore
}

func (s *opaqueTimeoutStore) ProjectChange(ctx context.Context, _ string, _ RemovalProjection, _ string, _ int64) error {
	<-ctx.Done()
	return errors.New("ERROR: canceling statement due to user request (SQLSTATE 57014)")
}

func TestHandleNodesChanged_ADeadlineStaysReachableWhenTheStoreDropsIt(t *testing.T) {
	tr := &reconcileTransport{}
	store := &opaqueTimeoutStore{responsorRecordingStore: &responsorRecordingStore{MemoryTreeStore: NewMemoryTreeStore()}}
	c := NewTreeEventConsumer(store, newEngineClientWithTransport(tr))
	c.removalFloor, c.removalPerRow = 20*time.Millisecond, 0

	err := deliver(context.Background(), c, makeEvent(EventTypeNodesChanged, removedPayload()))

	require.ErrorContains(t, err, "the projection's 20ms deadline, for 1 rows, ended: ")
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}
