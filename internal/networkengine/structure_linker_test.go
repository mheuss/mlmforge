package networkengine

import (
	"context"
	"errors"
	"strings"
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
			events := unreadableEvents{env.events, "streamline-" + writerTree, errors.New("read after the tree was found")}

			links := NewMemoryStructureLinkStore()
			linked, err := NewStructureLinker(links, events).Link(ctx, askFor(tree))
			require.NoError(t, err)
			assert.Equal(t, SavedKind(treeType+"_tree"), linked.SavedKind)
			assert.Equal(t, askFor(tree), LinkRequest{PlanID: linked.PlanID, SavedID: linked.SavedID, Actor: linked.Actor, Reason: linked.Reason})
			assert.Equal(t, []StructureLink{linked}, historyOf(t, links, firstPlanID))

			links = NewMemoryStructureLinkStore()
			old := mustLink(t, links, linkTo(firstPlanID, firstTree))
			replaced, err := NewStructureLinker(links, events).ReplaceLink(ctx, askFor(tree), firstTree)
			require.NoError(t, err)
			assert.Equal(t, SavedKind(treeType+"_tree"), replaced.SavedKind)
			assert.Equal(t, &old.ID, replaced.Replaces)
			assert.Equal(t, tree, replaced.SavedID)
		})
	}
}

func TestStructureLinker_StoresTheKindOfASavedStreamline(t *testing.T) {
	ctx := context.Background()
	events := platform.NewMemoryEventStore()
	appendStreamlineEvent(t, events, EventTypeStreamlineCreated, createdPayload())
	streamline := uuid.MustParse(historyStructure)
	links := NewMemoryStructureLinkStore()
	linker := NewStructureLinker(links, events)

	linked, err := linker.Link(ctx, askFor(streamline))
	require.NoError(t, err)
	assert.Equal(t, SavedStreamline, linked.SavedKind)
	assert.Equal(t, streamline, linked.SavedID)
	assert.Equal(t, []StructureLink{linked}, historyOf(t, links, firstPlanID))

	old := mustLink(t, links, linkTo(secondPlanID, secondTree))
	ask := askFor(streamline)
	ask.PlanID = secondPlanID
	replaced, err := linker.ReplaceLink(ctx, ask, secondTree)
	require.NoError(t, err)
	assert.Equal(t, SavedStreamline, replaced.SavedKind)
	assert.Equal(t, streamline, replaced.SavedID)
	assert.Equal(t, &old.ID, replaced.Replaces)
}

func TestStructureLinker_RefusesASavedStructureItCannotRead(t *testing.T) {
	ctx := context.Background()
	env := newWriterEnv()
	appendDirect(t, env.events, EventTypeNodePlaced, NodePlacedPayload{TreeID: writerTree})
	appendStreamlineEvent(t, env.events, EventTypeStreamlineChanged, changeOf())
	broken := errors.New("connection lost")
	tree, streamline := "tree-"+secondTree.String(), "streamline-"+secondTree.String()
	missing := "saved structure " + secondTree.String() + ": streams " + tree + " and " + streamline + " have no events"
	for name, tc := range map[string]struct {
		events platform.EventStore
		saved  uuid.UUID
		want   string
	}{
		"no events": {env.events, secondTree, missing},
		"a tree stream that does not start with a root": {env.events, uuid.MustParse(writerTree),
			`stream tree-` + writerTree + ` holds "tree.node_placed" at version 1, not tree.root_added`},
		"a streamline stream that does not start with its creation": {env.events, uuid.MustParse(historyStructure),
			`stream streamline-` + historyStructure + ` holds "streamline.changed" at version 1, not streamline.created`},
		"a tree read that fails": {unreadableEvents{env.events, "tree-" + historyStructure, broken}, uuid.MustParse(historyStructure),
			"read version 1 of stream tree-" + historyStructure + ": connection lost"},
		"a streamline read that fails": {unreadableEvents{env.events, streamline, broken}, secondTree,
			"read version 1 of stream " + streamline + ": connection lost"},
	} {
		t.Run(name, func(t *testing.T) {
			links := NewMemoryStructureLinkStore()
			linker := NewStructureLinker(links, tc.events)

			_, err := linker.Link(ctx, askFor(tc.saved))
			assert.EqualError(t, err, `link plan structure "`+string(firstPlanID)+`": `+tc.want)
			var notFound *SavedStructureNotFoundError
			assert.Equal(t, tc.want == missing, errors.As(err, &notFound))
			assert.Equal(t, strings.HasSuffix(name, "read that fails"), errors.Is(err, broken))
			assert.Empty(t, historyOf(t, links, firstPlanID))

			first := mustLink(t, links, linkTo(firstPlanID, firstTree))
			_, err = linker.ReplaceLink(ctx, askFor(tc.saved), firstTree)
			assert.EqualError(t, err, `replace the link of plan structure "`+string(firstPlanID)+`": `+tc.want)
			assert.Equal(t, tc.want == missing, errors.As(err, &notFound))
			assert.Equal(t, strings.HasSuffix(name, "read that fails"), errors.Is(err, broken))
			assert.Equal(t, []StructureLink{first}, historyOf(t, links, firstPlanID))
		})
	}
}

// unreadableEvents is an event store whose ReadStream fails for one stream.
type unreadableEvents struct {
	platform.EventStore
	stream string
	err    error
}

func (e unreadableEvents) ReadStream(ctx context.Context, stream string, from, to int64) ([]platform.Event, error) {
	if stream == e.stream {
		return nil, e.err
	}
	return e.EventStore.ReadStream(ctx, stream, from, to)
}
