package networkengine

import (
	"context"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTreeConsumer_SeededLeafRemovalsKeepEveryRowOnTheEngine(t *testing.T) {
	store := newTestPostgresTreeStore(t)
	engine, err := NewEngineClient(context.Background(), findWorkerBinary(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = engine.Stop() })
	for variant, treeType := range []string{treeTypeUnilevel, treeTypeBinary} {
		t.Run(treeType, func(t *testing.T) {
			const seeds = 100
			ran, recruiters := 0, 0
			for seed := uint64(1); seed <= seeds; seed++ {
				t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
					ran++
					if runSeededLeafRemoval(t, store, engine, treeType, variant, seed) {
						recruiters++
					}
				})
			}
			if ran == seeds {
				assert.Positive(t, recruiters, "seeds whose removed user had recruits")
			}
		})
	}
}

// runSeededLeafRemoval builds a seeded tree, removes one leaf that is not the
// root, and compares every active row with the engine. It reports whether the
// removed user had recruits.
func runSeededLeafRemoval(t *testing.T, store TreeStore, engine *EngineClient, treeType string, variant int, seed uint64) bool {
	ctx := context.Background()
	rng := rand.New(rand.NewPCG(seed, uint64(variant)))
	nodes := 2 + rng.IntN(39)
	tree := fmt.Sprintf("eeeeeeee-eeee-eeee-%04d-%012d", 5830+variant, seed)
	user := func(i int) string { return fmt.Sprintf("00000000-0000-%04d-%04d-%012d", variant+1, seed, i) }
	require.NoError(t, engine.CreateTree(ctx, tree, treeType))
	consumer := NewTreeEventConsumer(store, engine)
	version := int64(0)
	handle := func(eventType string, payload any) {
		version++
		require.NoError(t, deliver(ctx, consumer, versionedEvent(t, tree, version, eventType, payload)),
			"seed %d, event at version %d", seed, version)
	}
	handle(EventTypeRootAdded, RootAddedPayload{TreeID: tree, UserID: user(0), SponsorID: user(0), EnrolledAt: writeTime,
		TreeType: treeType})
	taken := map[[2]int]bool{}
	children, recruits := map[int]int{}, map[int]int{}
	for i := 1; i < nodes; i++ {
		parent, sponsor := rng.IntN(i), rng.IntN(i)
		var position *int
		if treeType == treeTypeBinary {
			slot := rng.IntN(2)
			for taken[[2]int{parent, slot}] {
				parent, slot = rng.IntN(i), rng.IntN(2)
			}
			taken[[2]int{parent, slot}] = true
			position = &slot
		}
		children[parent]++
		recruits[sponsor]++
		handle(EventTypeNodePlaced, NodePlacedPayload{TreeID: tree, UserID: user(i), ParentID: user(parent),
			SponsorID: user(sponsor), Position: position, TreeType: treeType,
			EnrolledAt: writeTime.Add(time.Duration(rng.IntN(50)) * time.Minute)})
	}
	var leaves []int
	for i := 1; i < nodes; i++ {
		if children[i] == 0 {
			leaves = append(leaves, i)
		}
	}
	removed := leaves[rng.IntN(len(leaves))]
	handle(EventTypeNodesChanged, plannedRemoval(t, engine, tree, treeShape{treeType: treeType}, user(removed), RemovalAttach))

	requireRowsAgree(t, store, engine, tree, treeType == treeTypeBinary)
	rows, err := store.GetByTree(ctx, tree)
	require.NoError(t, err)
	assert.Len(t, rows, nodes-1, "seed %d, removal of node %d", seed, removed)
	return recruits[removed] > 0
}
