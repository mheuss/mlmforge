package networkengine

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	removalA = testUserUUID(31)
	removalB = testUserUUID(32)
	removalC = testUserUUID(33)
)

// removalAgreementEngine adds position, snapshot and drop calls to agreementEngine.
type removalAgreementEngine interface {
	agreementEngine
	GetPosition(ctx context.Context, structure, userID string) (*EnginePosition, error)
	TakeSnapshot(ctx context.Context, structure string) (*SnapshotResultDTO, error)
	RestoreSnapshot(ctx context.Context, structure string, format int, treeType string, data json.RawMessage) error
	DropStructure(ctx context.Context, structure string) (bool, error)
}

// removalTreeTypes lists the tree types a removal runs on.
var removalTreeTypes = []string{treeTypeUnilevel, treeTypeBinary, treeTypeMatrix}

// startWorker starts a worker process for one test.
func startWorker(t *testing.T) *EngineClient {
	t.Helper()
	binary := findWorkerBinary(t)
	client, err := NewEngineClient(context.Background(), binary)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Stop() })
	return client
}

// placeInSlot places user under parent in writerTree, at slot where the tree type has slots.
func placeInSlot(t *testing.T, e agreementEngine, treeType, user, parent, sponsor string, slot int, enrolledAt int64) {
	t.Helper()
	ctx := context.Background()
	if treeType == treeTypeUnilevel {
		require.NoError(t, seedNode(ctx, e, writerTree, user, parent, sponsor, enrolledAt))
		return
	}
	require.NoError(t, seedNodeAt(ctx, e, writerTree, user, parent, sponsor, slot, enrolledAt))
}

// sponsorOf returns user's sponsor in structure, or "" when it has none.
func sponsorOf(t *testing.T, e removalAgreementEngine, structure, user string) string {
	t.Helper()
	pos, err := e.GetPosition(context.Background(), structure, user)
	require.NoError(t, err)
	if pos.SponsorUserID == nil {
		return ""
	}
	return *pos.SponsorUserID
}

// roundTrip takes a snapshot of writerTree, drops it, and restores it.
func roundTrip(t *testing.T, e removalAgreementEngine) {
	t.Helper()
	ctx := context.Background()
	taken, err := e.TakeSnapshot(ctx, writerTree)
	require.NoError(t, err)
	_, err = e.DropStructure(ctx, writerTree)
	require.NoError(t, err)
	require.NoError(t, e.RestoreSnapshot(ctx, writerTree, taken.Format, taken.TreeType, taken.Data))
}

// requireHeldSponsors requires every sponsor in the fake's writerTree to name a node it holds.
func requireHeldSponsors(t *testing.T, fake *fakeWriterEngine) {
	t.Helper()
	nodes := fake.trees[writerTree].nodes
	for _, id := range slices.Sorted(maps.Keys(nodes)) {
		if sponsor := nodes[id].SponsorUserID; sponsor != nil {
			require.Contains(t, nodes, *sponsor, "the sponsor of %s", id)
		}
	}
}

// singleRemovalSetup places A under the root, sponsored by the root, and B and
// C sponsored by A, leaving A with no children.
func singleRemovalSetup(t *testing.T, e agreementEngine, treeType string) {
	t.Helper()
	agreementRooted(treeType)(t, e)
	placeInSlot(t, e, treeType, removalA, writerRoot, writerRoot, 0, 200)
	placeInSlot(t, e, treeType, removalB, writerRoot, removalA, 1, 300)
	if treeType == treeTypeBinary {
		placeInSlot(t, e, treeType, removalC, removalB, removalA, 0, 400)
		return
	}
	placeInSlot(t, e, treeType, removalC, writerRoot, removalA, 2, 400)
}

func TestFakeWriterEngine_ResponsorsAsTheWorkerDoes(t *testing.T) {
	ctx := context.Background()
	steps := NewChangeSet().SetSponsor(removalB, writerRoot).SetSponsor(removalC, writerRoot).DetachLeaf(removalA).Steps()
	for _, treeType := range removalTreeTypes {
		t.Run(treeType, func(t *testing.T) {
			client := startWorker(t)
			fake := newFakeWriterEngine()
			singleRemovalSetup(t, client, treeType)
			singleRemovalSetup(t, fake, treeType)

			workerResult, workerErr := client.ApplyChange(ctx, writerTree, steps, seedEvent)
			fakeResult, fakeErr := fake.ApplyChange(ctx, writerTree, steps, seedEvent)

			require.NoError(t, workerErr, "the worker's answer")
			require.NoError(t, fakeErr)
			assert.Equal(t, workerResult, fakeResult, "result")
			for _, user := range []string{removalB, removalC} {
				require.Equal(t, writerRoot, sponsorOf(t, client, writerTree, user), "the worker's sponsor of %s", user)
			}
			for _, user := range []string{writerRoot, removalB, removalC} {
				assert.Equal(t, sponsorOf(t, client, writerTree, user), sponsorOf(t, fake, writerTree, user),
					"the sponsor of %s", user)
			}
			requireHeldSponsors(t, fake)
			roundTrip(t, fake)
		})
	}
}

var (
	removalM = testUserUUID(34)
	removalP = testUserUUID(35)
	removalF = testUserUUID(36)
)

// orderScenario sponsors M by the root, A by M, B by A and P by M, placed in
// that order, with A and M left without children.
func orderScenario(t *testing.T, e agreementEngine, treeType string) {
	t.Helper()
	agreementRooted(treeType)(t, e)
	switch treeType {
	case treeTypeBinary:
		placeInSlot(t, e, treeType, removalF, writerRoot, writerRoot, 0, 150)
		placeInSlot(t, e, treeType, removalM, writerRoot, writerRoot, 1, 200)
		placeInSlot(t, e, treeType, removalA, removalF, removalM, 0, 300)
		placeInSlot(t, e, treeType, removalB, removalF, removalA, 1, 400)
		placeInSlot(t, e, treeType, removalP, removalB, removalM, 0, 500)
	case treeTypeMatrix:
		placeInSlot(t, e, treeType, removalM, writerRoot, writerRoot, 0, 200)
		placeInSlot(t, e, treeType, removalA, writerRoot, removalM, 1, 300)
		placeInSlot(t, e, treeType, removalB, writerRoot, removalA, 2, 400)
		placeInSlot(t, e, treeType, removalP, removalB, removalM, 0, 500)
	default:
		placeInSlot(t, e, treeType, removalM, writerRoot, writerRoot, 0, 200)
		placeInSlot(t, e, treeType, removalA, writerRoot, removalM, 0, 300)
		placeInSlot(t, e, treeType, removalB, writerRoot, removalA, 0, 400)
		placeInSlot(t, e, treeType, removalP, writerRoot, removalM, 0, 500)
	}
}

// orderScenarioLists is the recruit map expected after A and then M are removed.
func orderScenarioLists(treeType string) map[string][]string {
	if treeType == treeTypeBinary {
		return map[string][]string{writerRoot: {removalF, removalP, removalB}}
	}
	return map[string][]string{writerRoot: {removalP, removalB}}
}

// fakeLists returns the recruit map from the fake's snapshot of structure.
func fakeLists(t *testing.T, fake *fakeWriterEngine, structure string) map[string][]string {
	t.Helper()
	taken, err := fake.TakeSnapshot(context.Background(), structure)
	require.NoError(t, err)
	var snap fakeSnapshot
	require.NoError(t, json.Unmarshal(taken.Data, &snap))
	return snap.Sponsored
}

// workerLists returns the recruit map from the worker's snapshot of structure,
// leaving out users with no recruits.
func workerLists(t *testing.T, client *EngineClient, structure string) map[string][]string {
	t.Helper()
	taken, err := client.TakeSnapshot(context.Background(), structure)
	require.NoError(t, err)
	lists := map[string][]string{}
	editWorkerSnapshot(t, taken.Data, func(a *workerArena) {
		for slot, node := range a.Nodes {
			if slices.Contains(a.FreeList, slot) {
				continue
			}
			for _, recruit := range node.Sponsored {
				lists[node.UserID] = append(lists[node.UserID], a.Nodes[recruit].UserID)
			}
		}
	})
	return lists
}

func TestFakeWriterEngine_KeepsTheWorkersRecruitOrderAcrossTwoRemovals(t *testing.T) {
	ctx := context.Background()
	for _, restore := range []bool{false, true} {
		for _, treeType := range removalTreeTypes {
			name := treeType
			if restore {
				name += " with a restore between"
			}
			t.Run(name, func(t *testing.T) {
				client := startWorker(t)
				fake := newFakeWriterEngine()
				for _, e := range []removalAgreementEngine{client, fake} {
					orderScenario(t, e, treeType)
					require.NoError(t, seedDetach(ctx, e, writerTree, removalA, removalM, removalB), "removing A on %T", e)
					if restore {
						roundTrip(t, e)
					}
					require.NoError(t, seedDetach(ctx, e, writerTree, removalM, writerRoot, removalP, removalB), "removing M on %T", e)
				}

				require.Equal(t, orderScenarioLists(treeType), workerLists(t, client, writerTree), "the worker's recruit lists")
				assert.Equal(t, orderScenarioLists(treeType), fakeLists(t, fake, writerTree), "the fake's recruit lists")
				for _, user := range []string{removalA, removalM} {
					_, workerErr := client.GetPosition(ctx, writerTree, user)
					_, fakeErr := fake.GetPosition(ctx, writerTree, user)
					require.Error(t, workerErr, "the worker's position of removed user %s", user)
					assert.Equal(t, engineErrorOf(workerErr), engineErrorOf(fakeErr), "the position of removed user %s", user)
				}
				survivors := []string{writerRoot, removalB, removalP}
				if treeType == treeTypeBinary {
					survivors = append(survivors, removalF)
				}
				for _, user := range survivors {
					assert.Equal(t, sponsorOf(t, client, writerTree, user), sponsorOf(t, fake, writerTree, user),
						"the sponsor of %s", user)
				}
				requireHeldSponsors(t, fake)
				roundTrip(t, fake)
			})
		}
	}
}
