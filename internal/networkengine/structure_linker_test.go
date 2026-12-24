package networkengine

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// askFor is a request to link firstPlanID to a saved structure.
func askFor(saved uuid.UUID) LinkRequest {
	return LinkRequest{PlanID: firstPlanID, SavedID: saved, Actor: testActor, Reason: "because"}
}

func TestStructureLinker_StoresTheKindTheTreesEventsRecord(t *testing.T) {
	ctx := context.Background()
	require.Len(t, treeKinds, len(supportedTreeTypes))
	for treeType := range supportedTreeTypes {
		t.Run(treeType, func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, treeType)
			tree := uuid.MustParse(writerTree)

			links := NewMemoryStructureLinkStore()
			linked, err := NewStructureLinker(links, env.events).Link(ctx, askFor(tree))
			require.NoError(t, err)
			assert.Equal(t, SavedKind(treeType+"_tree"), linked.SavedKind)
			assert.Equal(t, askFor(tree), LinkRequest{PlanID: linked.PlanID, SavedID: linked.SavedID, Actor: linked.Actor, Reason: linked.Reason})
			assert.Equal(t, []StructureLink{linked}, historyOf(t, links, firstPlanID))

			links = NewMemoryStructureLinkStore()
			old := mustLink(t, links, linkTo(firstPlanID, firstTree))
			replaced, err := NewStructureLinker(links, env.events).ReplaceLink(ctx, askFor(tree), firstTree)
			require.NoError(t, err)
			assert.Equal(t, SavedKind(treeType+"_tree"), replaced.SavedKind)
			assert.Equal(t, &old.ID, replaced.Replaces)
			assert.Equal(t, tree, replaced.SavedID)
		})
	}
}

func TestStructureLinker_RefusesASavedStructureItCannotRead(t *testing.T) {
	ctx := context.Background()
	env := newWriterEnv()
	appendDirect(t, env.events, EventTypeNodePlaced, NodePlacedPayload{TreeID: writerTree})
	broken := errors.New("connection lost")
	missing := "saved structure " + secondTree.String() + ": stream tree-" + secondTree.String() + " has no events"
	for name, tc := range map[string]struct {
		events platform.EventStore
		saved  uuid.UUID
		want   string
	}{
		"no events": {env.events, secondTree, missing},
		"a stream that does not start with a root": {env.events, uuid.MustParse(writerTree),
			`stream tree-` + writerTree + ` holds "tree.node_placed" at version 1, not tree.root_added`},
		"a read that fails": {unreadableEvents{err: broken}, secondTree,
			"read version 1 of stream tree-" + secondTree.String() + ": connection lost"},
	} {
		t.Run(name, func(t *testing.T) {
			links := NewMemoryStructureLinkStore()
			linker := NewStructureLinker(links, tc.events)

			_, err := linker.Link(ctx, askFor(tc.saved))
			assert.EqualError(t, err, `link plan structure "`+string(firstPlanID)+`": `+tc.want)
			var notFound *SavedStructureNotFoundError
			assert.Equal(t, tc.want == missing, errors.As(err, &notFound))
			assert.Equal(t, name == "a read that fails", errors.Is(err, broken))
			assert.Empty(t, historyOf(t, links, firstPlanID))

			first := mustLink(t, links, linkTo(firstPlanID, firstTree))
			_, err = linker.ReplaceLink(ctx, askFor(tc.saved), firstTree)
			assert.EqualError(t, err, `replace the link of plan structure "`+string(firstPlanID)+`": `+tc.want)
			assert.Equal(t, tc.want == missing, errors.As(err, &notFound))
			assert.Equal(t, name == "a read that fails", errors.Is(err, broken))
			assert.Equal(t, []StructureLink{first}, historyOf(t, links, firstPlanID))
		})
	}
}

// unreadableEvents is an event store whose stream reads fail.
type unreadableEvents struct {
	platform.EventStore
	err error
}

func (e unreadableEvents) ReadStream(context.Context, string, int64, int64) ([]platform.Event, error) {
	return nil, e.err
}
