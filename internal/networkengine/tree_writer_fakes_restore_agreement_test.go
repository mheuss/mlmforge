package networkengine

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// restoredTree is the structure an edited snapshot is restored as.
var restoredTree = testTreeUUID(2)

// workerArena is the JSON shape of the arena in a worker tree snapshot.
type workerArena struct {
	Nodes    []workerNode   `json:"nodes"`
	Index    map[string]int `json:"index"`
	FreeList []int          `json:"free_list"`
	Root     *int           `json:"root"`
}

// workerNode is one slot of a worker arena.
type workerNode struct {
	UserID     string `json:"user_id"`
	Parent     *int   `json:"parent"`
	Children   []int  `json:"children"`
	Sponsor    *int   `json:"sponsor"`
	Sponsored  []int  `json:"sponsored"`
	Depth      uint32 `json:"depth"`
	EnrolledAt int64  `json:"enrolled_at"`
}

// slot returns the arena slot the worker's index gives user.
func (a *workerArena) slot(t *testing.T, user string) int {
	t.Helper()
	slot, ok := a.Index[user]
	require.True(t, ok, "the worker's index holds no entry for %s", user)
	return slot
}

// editWorkerSnapshot decodes the arena in a worker snapshot, applies edit, and encodes the result.
func editWorkerSnapshot(t *testing.T, data json.RawMessage, edit func(*workerArena)) json.RawMessage {
	t.Helper()
	var tree map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &tree))
	dec := json.NewDecoder(bytes.NewReader(tree["arena"]))
	dec.DisallowUnknownFields()
	var arena workerArena
	require.NoError(t, dec.Decode(&arena), "the worker's arena")
	edit(&arena)
	encoded, err := json.Marshal(arena)
	require.NoError(t, err)
	tree["arena"] = encoded
	out, err := json.Marshal(tree)
	require.NoError(t, err)
	return out
}

// editFakeSnapshot decodes a fake snapshot, applies edit, and encodes the result.
func editFakeSnapshot(t *testing.T, data json.RawMessage, edit func(*fakeSnapshot)) json.RawMessage {
	t.Helper()
	var snap fakeSnapshot
	require.NoError(t, json.Unmarshal(data, &snap))
	edit(&snap)
	out, err := json.Marshal(snap)
	require.NoError(t, err)
	return out
}

func TestFakeSnapshotEditor_RoundTripsTheFakesSnapshot(t *testing.T) {
	ctx := context.Background()
	for _, treeType := range []string{treeTypeUnilevel, treeTypeBinary, treeTypeMatrix} {
		t.Run(treeType, func(t *testing.T) {
			fake := newFakeWriterEngine()
			restoreSetup(t, fake, treeType)
			taken, err := fake.TakeSnapshot(ctx, writerTree)
			require.NoError(t, err)

			edited := editFakeSnapshot(t, taken.Data, func(*fakeSnapshot) {})

			assert.JSONEq(t, string(taken.Data), string(edited))
		})
	}
}

// restoreSetup places writerChild under the root, sponsored by the root, and
// writerOther under the root, sponsored by writerChild. It then places
// writerRemoved under writerChild and removes it.
func restoreSetup(t *testing.T, e agreementEngine, treeType string) {
	t.Helper()
	agreementRooted(treeType)(t, e)
	placeInSlot(t, e, treeType, writerChild, writerRoot, writerRoot, 0, 200)
	placeInSlot(t, e, treeType, writerOther, writerRoot, writerChild, 1, 300)
	placeInSlot(t, e, treeType, writerRemoved, writerChild, writerRoot, 0, 400)
	mode := PruningMode("")
	if treeType == treeTypeMatrix {
		mode = PruningPromoteEarliest
	}
	_, err := removeUser(e, writerTree, writerRemoved, mode)
	require.NoError(t, err)
}

// removeCheck builds the check for removing user under mode.
func removeCheck(user string, mode PruningMode) Mutation {
	if mode == "" {
		return CheckRemoveNode(user)
	}
	return CheckRemoveMatrixNode(user, mode)
}

func TestWorkerSnapshotEditor_RoundTripsTheWorkersArena(t *testing.T) {
	ctx := context.Background()
	for _, treeType := range []string{treeTypeUnilevel, treeTypeBinary, treeTypeMatrix} {
		t.Run(treeType, func(t *testing.T) {
			client := startWorker(t)
			restoreSetup(t, client, treeType)
			taken, err := client.TakeSnapshot(ctx, writerTree)
			require.NoError(t, err)
			var tree map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(taken.Data, &tree))
			require.Contains(t, tree, "arena", "the worker's snapshot keys")

			var edited workerArena
			data := editWorkerSnapshot(t, taken.Data, func(a *workerArena) { edited = *a })

			require.NotNil(t, edited.Root, "the worker's root slot")
			assert.Equal(t, edited.slot(t, writerRoot), *edited.Root, "the root slot")
			assert.Len(t, edited.FreeList, 1, "the tombstone from removing writerRemoved")
			require.NoError(t, client.RestoreSnapshot(ctx, restoredTree, taken.Format, taken.TreeType, data), "the worker's restore")
		})
	}
}

func TestFakeWriterEngine_RefusesToRemoveASponsorlessUserWithRecruits(t *testing.T) {
	ctx := context.Background()
	for _, tt := range removalTreeTypes {
		t.Run(tt.name, func(t *testing.T) {
			client := startWorker(t)
			fake := newFakeWriterEngine()
			restoreSetup(t, client, tt.treeType)
			restoreSetup(t, fake, tt.treeType)
			workerTaken, err := client.TakeSnapshot(ctx, writerTree)
			require.NoError(t, err)
			fakeTaken, err := fake.TakeSnapshot(ctx, writerTree)
			require.NoError(t, err)
			workerData := editWorkerSnapshot(t, workerTaken.Data, func(a *workerArena) {
				x, r := a.slot(t, writerChild), a.slot(t, writerRoot)
				a.Nodes[x].Sponsor = nil
				a.Nodes[r].Sponsored = slices.DeleteFunc(a.Nodes[r].Sponsored, func(s int) bool { return s == x })
			})
			fakeData := editFakeSnapshot(t, fakeTaken.Data, func(s *fakeSnapshot) {
				n := s.Nodes[writerChild]
				n.SponsorUserID = nil
				s.Nodes[writerChild] = n
				delete(s.Sponsored, writerRoot)
			})
			require.NoError(t, client.RestoreSnapshot(ctx, restoredTree, workerTaken.Format, workerTaken.TreeType, workerData),
				"the worker's restore")
			require.NoError(t, fake.RestoreSnapshot(ctx, restoredTree, fakeTaken.Format, fakeTaken.TreeType, fakeData))

			check := removeCheck(writerChild, tt.mode)
			workerCheck := client.CheckMutation(ctx, restoredTree, check)
			fakeCheck := fake.CheckMutation(ctx, restoredTree, check)
			_, workerApply := removeUser(client, restoredTree, writerChild, tt.mode)
			_, fakeApply := removeUser(fake, restoredTree, writerChild, tt.mode)

			require.Equal(t, "SPONSORLESS_WITH_RECRUITS", engineCodeOf(workerCheck), "the worker's check answer")
			assert.Equal(t, engineErrorOf(workerCheck), engineErrorOf(workerApply), "the worker's apply against its check")
			assert.Equal(t, engineErrorOf(workerCheck), engineErrorOf(fakeCheck), "check")
			assert.Equal(t, engineErrorOf(workerApply), engineErrorOf(fakeApply), "apply")
			for _, e := range []removalAgreementEngine{client, fake} {
				assert.Equal(t, "", sponsorOf(t, e, restoredTree, writerChild), "writerChild's sponsor after the refusals")
				assert.Equal(t, writerChild, sponsorOf(t, e, restoredTree, writerOther),
					"writerOther's sponsor after the refusals")
			}
		})
	}
}

// sponsorlessLayout names where a sponsorless parent's recruits are placed.
type sponsorlessLayout int

const (
	recruitOutside sponsorlessLayout = iota
	recruitUnder
	recruitsMixed
)

// restoreSponsorlessMatrixParent restores a matrix with a sponsorless parent on
// both engines.
func restoreSponsorlessMatrixParent(t *testing.T, client, fake removalAgreementEngine, layout sponsorlessLayout) {
	t.Helper()
	ctx := context.Background()
	removedSponsor, otherParent := writerRoot, writerRoot
	switch layout {
	case recruitUnder:
		otherParent = writerChild
	case recruitsMixed:
		removedSponsor = writerChild
	}
	for _, e := range []removalAgreementEngine{client, fake} {
		agreementRooted(treeTypeMatrix)(t, e)
		placeInSlot(t, e, treeTypeMatrix, writerChild, writerRoot, writerRoot, 0, 200)
		placeInSlot(t, e, treeTypeMatrix, writerRemoved, writerChild, removedSponsor, 0, 300)
		placeInSlot(t, e, treeTypeMatrix, writerOther, otherParent, writerChild, 1, 400)
	}
	workerTaken, err := client.TakeSnapshot(ctx, writerTree)
	require.NoError(t, err)
	fakeTaken, err := fake.TakeSnapshot(ctx, writerTree)
	require.NoError(t, err)
	workerData := editWorkerSnapshot(t, workerTaken.Data, func(a *workerArena) {
		x, r := a.slot(t, writerChild), a.slot(t, writerRoot)
		a.Nodes[x].Sponsor = nil
		a.Nodes[r].Sponsored = slices.DeleteFunc(a.Nodes[r].Sponsored, func(s int) bool { return s == x })
	})
	fakeData := editFakeSnapshot(t, fakeTaken.Data, func(s *fakeSnapshot) {
		n := s.Nodes[writerChild]
		n.SponsorUserID = nil
		s.Nodes[writerChild] = n
		s.Sponsored[writerRoot] = slices.DeleteFunc(s.Sponsored[writerRoot], func(id string) bool { return id == writerChild })
	})
	require.NoError(t, client.RestoreSnapshot(ctx, restoredTree, workerTaken.Format, workerTaken.TreeType, workerData), "the worker's restore")
	require.NoError(t, fake.RestoreSnapshot(ctx, restoredTree, fakeTaken.Format, fakeTaken.TreeType, fakeData))
}

func TestFakeWriterEngine_RefusesASponsorlessMatrixParentBeforeItsChildren(t *testing.T) {
	for _, mode := range []PruningMode{PruningPromoteEarliest, PruningHoldingTank} {
		t.Run(string(mode), func(t *testing.T) {
			ctx := context.Background()
			client := startWorker(t)
			fake := newFakeWriterEngine()
			restoreSponsorlessMatrixParent(t, client, fake, recruitOutside)

			check := removeCheck(writerChild, mode)
			workerCheck := client.CheckMutation(ctx, restoredTree, check)
			fakeCheck := fake.CheckMutation(ctx, restoredTree, check)
			_, workerApply := removeUser(client, restoredTree, writerChild, mode)
			_, fakeApply := removeUser(fake, restoredTree, writerChild, mode)

			require.Equal(t, "SPONSORLESS_WITH_RECRUITS", engineCodeOf(workerCheck), "the worker's check answer")
			assert.Equal(t, engineErrorOf(workerCheck), engineErrorOf(workerApply), "the worker's apply against its check")
			assert.Equal(t, engineErrorOf(workerCheck), engineErrorOf(fakeCheck), "check")
			assert.Equal(t, engineErrorOf(workerApply), engineErrorOf(fakeApply), "apply")
		})
	}
}

func TestFakeWriterEngine_TanksASponsorlessParentWhoseRecruitsAreAllBelowIt(t *testing.T) {
	ctx := context.Background()
	client := startWorker(t)
	fake := newFakeWriterEngine()
	restoreSponsorlessMatrixParent(t, client, fake, recruitUnder)

	check := removeCheck(writerChild, PruningHoldingTank)
	require.NoError(t, client.CheckMutation(ctx, restoredTree, check), "the worker's check answer")
	require.NoError(t, fake.CheckMutation(ctx, restoredTree, check), "the fake's check answer")
	workerRes, err := client.RemoveMatrixNode(ctx, restoredTree, writerChild, PruningHoldingTank)
	require.NoError(t, err, "the worker's answer")
	fakeRes, err := fake.RemoveMatrixNode(ctx, restoredTree, writerChild, PruningHoldingTank)
	require.NoError(t, err)

	require.Equal(t, []string{writerRemoved, writerOther, writerChild}, workerRes.MovedToTank, "the worker's moved_to_tank")
	assert.Equal(t, *workerRes, *fakeRes)

	root, child := writerRoot, writerChild
	workerTank := tankOf(t, client, restoredTree)
	require.Equal(t, []HoldingTankEntryDTO{
		{UserID: writerRemoved, SponsorUserID: &root, EnrolledAt: 300},
		{UserID: writerOther, SponsorUserID: &child, EnrolledAt: 400},
		{UserID: writerChild, EnrolledAt: 200},
	}, workerTank, "the worker's tank")
	assert.Equal(t, workerTank, tankOf(t, fake, restoredTree), "tank")
	assert.Empty(t, workerLists(t, client, restoredTree), "the worker's recruit lists")
	assert.Empty(t, fakeLists(t, fake, restoredTree), "the fake's recruit lists")
}

func TestFakeWriterEngine_CountsOnlyTheRecruitsATankRemovalLeavesBehind(t *testing.T) {
	ctx := context.Background()
	client := startWorker(t)
	fake := newFakeWriterEngine()
	restoreSponsorlessMatrixParent(t, client, fake, recruitsMixed)

	check := removeCheck(writerChild, PruningHoldingTank)
	workerCheck := client.CheckMutation(ctx, restoredTree, check)
	fakeCheck := fake.CheckMutation(ctx, restoredTree, check)
	_, workerApply := removeUser(client, restoredTree, writerChild, PruningHoldingTank)
	_, fakeApply := removeUser(fake, restoredTree, writerChild, PruningHoldingTank)

	require.Equal(t, "SPONSORLESS_WITH_RECRUITS", engineCodeOf(workerCheck), "the worker's check answer")
	require.Contains(t, engineErrorOf(workerCheck), "Recruits that outlive it: 1", "the worker's check answer")
	assert.Equal(t, engineErrorOf(workerCheck), engineErrorOf(workerApply), "the worker's apply against its check")
	assert.Equal(t, engineErrorOf(workerCheck), engineErrorOf(fakeCheck), "check")
	assert.Equal(t, engineErrorOf(workerApply), engineErrorOf(fakeApply), "apply")
}

// tombstone returns the one slot on the worker's free list.
func (a *workerArena) tombstone(t *testing.T) int {
	t.Helper()
	require.Len(t, a.FreeList, 1, "the worker's free list")
	return a.FreeList[0]
}

// requireSlotsInUserIDOrder requires every live slot to hold a higher user ID
// than the live slots before it, and every tombstone to follow every live slot.
func requireSlotsInUserIDOrder(t *testing.T, a *workerArena) {
	t.Helper()
	held := make([]string, len(a.Nodes))
	for i, n := range a.Nodes {
		held[i] = n.UserID
	}
	live := slices.DeleteFunc(slices.Clone(held), func(id string) bool { return id == uuid.Nil.String() })
	require.True(t, slices.IsSorted(live) && slices.Equal(held[:len(live)], live),
		"the worker's arena holds these user IDs, by slot: %v", held)
}

// setFakeSponsor sets user's sponsor in a fake snapshot.
func setFakeSponsor(s *fakeSnapshot, user, sponsor string) {
	n := s.Nodes[user]
	n.SponsorUserID = &sponsor
	s.Nodes[user] = n
}

// setFakeParent sets user's parent in a fake snapshot.
func setFakeParent(s *fakeSnapshot, user, parent string) {
	n := s.Nodes[user]
	n.ParentUserID = &parent
	s.Nodes[user] = n
}

// setFakeDepth sets user's depth in a fake snapshot.
func setFakeDepth(s *fakeSnapshot, user string, depth uint32) {
	n := s.Nodes[user]
	n.Depth = depth
	s.Nodes[user] = n
}

// restoreShape pairs one worker edit with one fake edit.
type restoreShape struct {
	name        string
	editWorker  func(*testing.T, *workerArena)
	editFake    func(*fakeSnapshot)
	workerFault string
	fakeMessage string
}

// restoreShapes lists edits that make a worker or fake snapshot inconsistent.
func restoreShapes() []restoreShape {
	return []restoreShape{
		{
			name: "a sponsor naming an absent node",
			editWorker: func(t *testing.T, a *workerArena) {
				tomb := a.tombstone(t)
				a.Nodes[a.slot(t, writerChild)].Sponsor = &tomb
			},
			editFake:    func(s *fakeSnapshot) { setFakeSponsor(s, writerChild, writerRemoved) },
			workerFault: `^sponsor on node slot \d+ names node slot \d+; that slot is a tombstone$`,
			fakeMessage: "sponsor on node " + writerChild + " names " + writerRemoved + "; the snapshot holds no such node",
		},
		{
			name: "a parent naming an absent node",
			editWorker: func(t *testing.T, a *workerArena) {
				tomb := a.tombstone(t)
				a.Nodes[a.slot(t, writerOther)].Parent = &tomb
			},
			editFake:    func(s *fakeSnapshot) { setFakeParent(s, writerOther, writerRemoved) },
			workerFault: `^parent on node slot \d+ names node slot \d+; that slot is a tombstone$`,
			fakeMessage: "parent on node " + writerOther + " names " + writerRemoved + "; the snapshot holds no such node",
		},
		{
			name: "a sponsor naming an absent node, and a later node's parent naming an absent node",
			editWorker: func(t *testing.T, a *workerArena) {
				tomb := a.tombstone(t)
				a.Nodes[a.slot(t, writerChild)].Sponsor = &tomb
				a.Nodes[a.slot(t, writerOther)].Parent = &tomb
			},
			editFake: func(s *fakeSnapshot) {
				setFakeSponsor(s, writerChild, writerRemoved)
				setFakeParent(s, writerOther, writerRemoved)
			},
			workerFault: `^sponsor on node slot \d+ names node slot \d+; that slot is a tombstone$`,
			fakeMessage: "sponsor on node " + writerChild + " names " + writerRemoved + "; the snapshot holds no such node",
		},
		{
			name: "a recruit list entry naming an absent user, and a later node's parent naming an absent node",
			editWorker: func(t *testing.T, a *workerArena) {
				tomb := a.tombstone(t)
				r := a.slot(t, writerRoot)
				a.Nodes[r].Sponsored = append(a.Nodes[r].Sponsored, tomb)
				a.Nodes[a.slot(t, writerOther)].Parent = &tomb
			},
			editFake: func(s *fakeSnapshot) {
				s.Sponsored[writerRoot] = append(s.Sponsored[writerRoot], writerRemoved)
				setFakeParent(s, writerOther, writerRemoved)
			},
			workerFault: `^sponsored on node slot \d+ names node slot \d+; that slot is a tombstone$`,
			fakeMessage: "the recruit list of " + writerRoot + " names " + writerRemoved + "; the snapshot holds no such node",
		},
		{
			name: "a parent naming an absent node, and a later node's sponsor naming an absent node",
			editWorker: func(t *testing.T, a *workerArena) {
				tomb := a.tombstone(t)
				a.Nodes[a.slot(t, writerChild)].Parent = &tomb
				a.Nodes[a.slot(t, writerOther)].Sponsor = &tomb
			},
			editFake: func(s *fakeSnapshot) {
				setFakeParent(s, writerChild, writerRemoved)
				setFakeSponsor(s, writerOther, writerRemoved)
			},
			workerFault: `^parent on node slot \d+ names node slot \d+; that slot is a tombstone$`,
			fakeMessage: "parent on node " + writerChild + " names " + writerRemoved + "; the snapshot holds no such node",
		},
		{
			name: "a node whose parent and sponsor both name an absent node",
			editWorker: func(t *testing.T, a *workerArena) {
				tomb := a.tombstone(t)
				y := a.slot(t, writerOther)
				a.Nodes[y].Parent = &tomb
				a.Nodes[y].Sponsor = &tomb
			},
			editFake: func(s *fakeSnapshot) {
				setFakeParent(s, writerOther, writerRemoved)
				setFakeSponsor(s, writerOther, writerRemoved)
			},
			workerFault: `^parent on node slot \d+ names node slot \d+; that slot is a tombstone$`,
			fakeMessage: "parent on node " + writerOther + " names " + writerRemoved + "; the snapshot holds no such node",
		},
		{
			name: "a node whose sponsor and recruit list entry both name an absent node",
			editWorker: func(t *testing.T, a *workerArena) {
				tomb := a.tombstone(t)
				x := a.slot(t, writerChild)
				a.Nodes[x].Sponsor = &tomb
				a.Nodes[x].Sponsored = append(a.Nodes[x].Sponsored, tomb)
			},
			editFake: func(s *fakeSnapshot) {
				setFakeSponsor(s, writerChild, writerRemoved)
				s.Sponsored[writerChild] = append(s.Sponsored[writerChild], writerRemoved)
			},
			workerFault: `^sponsor on node slot \d+ names node slot \d+; that slot is a tombstone$`,
			fakeMessage: "sponsor on node " + writerChild + " names " + writerRemoved + "; the snapshot holds no such node",
		},
		{
			name: "a recruit list entry naming an absent user",
			editWorker: func(t *testing.T, a *workerArena) {
				r := a.slot(t, writerRoot)
				a.Nodes[r].Sponsored = append(a.Nodes[r].Sponsored, a.tombstone(t))
			},
			editFake:    func(s *fakeSnapshot) { s.Sponsored[writerRoot] = append(s.Sponsored[writerRoot], writerRemoved) },
			workerFault: `^sponsored on node slot \d+ names node slot \d+; that slot is a tombstone$`,
			fakeMessage: "the recruit list of " + writerRoot + " names " + writerRemoved + "; the snapshot holds no such node",
		},
		{
			name: "a recruit list owned by an absent user",
			editWorker: func(t *testing.T, a *workerArena) {
				a.Nodes[a.tombstone(t)].Sponsored = []int{a.slot(t, writerOther)}
			},
			editFake:    func(s *fakeSnapshot) { s.Sponsored[writerRemoved] = []string{writerOther} },
			workerFault: `^node slot \d+ is a tombstone and still holds a sponsored node$`,
			fakeMessage: "a recruit list belongs to " + writerRemoved + "; the snapshot holds no such node",
		},
		{
			name: "a recruit list owned by an absent user naming an absent user",
			editWorker: func(t *testing.T, a *workerArena) {
				tomb := a.tombstone(t)
				a.Nodes[tomb].Sponsored = []int{tomb}
			},
			editFake:    func(s *fakeSnapshot) { s.Sponsored[writerRemoved] = []string{writerRemoved} },
			workerFault: `^node slot \d+ is a tombstone and still holds a sponsored node$`,
			fakeMessage: "a recruit list belongs to " + writerRemoved + "; the snapshot holds no such node",
		},
		{
			name: "a recruit list owned by an absent user, and a live node's sponsor naming an absent node",
			editWorker: func(t *testing.T, a *workerArena) {
				tomb := a.tombstone(t)
				a.Nodes[tomb].Sponsored = []int{a.slot(t, writerOther)}
				a.Nodes[a.slot(t, writerChild)].Sponsor = &tomb
			},
			editFake: func(s *fakeSnapshot) {
				s.Sponsored[writerRemoved] = []string{writerOther}
				setFakeSponsor(s, writerChild, writerRemoved)
			},
			workerFault: `^sponsor on node slot \d+ names node slot \d+; that slot is a tombstone$`,
			fakeMessage: "sponsor on node " + writerChild + " names " + writerRemoved + "; the snapshot holds no such node",
		},
		{
			name: "a non-root node with no parent",
			editWorker: func(t *testing.T, a *workerArena) {
				y, r := a.slot(t, writerOther), a.slot(t, writerRoot)
				a.Nodes[y].Parent = nil
				a.Nodes[y].Depth = 0
				a.Nodes[r].Children = slices.DeleteFunc(a.Nodes[r].Children, func(c int) bool { return c == y })
			},
			editFake: func(s *fakeSnapshot) {
				n := s.Nodes[writerOther]
				n.ParentUserID = nil
				n.Depth = 0
				s.Nodes[writerOther] = n
			},
			workerFault: `^node slot \d+ holds ` + writerOther + ` and names no parent; root names node slot \d+$`,
			fakeMessage: "node " + writerOther + " names no parent and is not the root " + writerRoot,
		},
		{
			name:        "nodes with no root",
			editWorker:  func(_ *testing.T, a *workerArena) { a.Root = nil },
			editFake:    func(s *fakeSnapshot) { s.Root = "" },
			workerFault: `^the arena names no root; its live node count is 3$`,
			fakeMessage: "the snapshot holds 3 nodes and names no root",
		},
		{
			name: "a recruit list naming another sponsor's recruit",
			editWorker: func(t *testing.T, a *workerArena) {
				r := a.slot(t, writerRoot)
				a.Nodes[r].Sponsored = append(a.Nodes[r].Sponsored, a.slot(t, writerOther))
			},
			editFake:    func(s *fakeSnapshot) { s.Sponsored[writerRoot] = append(s.Sponsored[writerRoot], writerOther) },
			workerFault: `^sponsored on node slot \d+ names node slot \d+; sponsor on node slot \d+ does not name node slot \d+$`,
			fakeMessage: "the recruit list of " + writerRoot + " names " + writerOther + ", whose sponsor is " + writerChild,
		},
		{
			name: "a recruit list naming one user twice",
			editWorker: func(t *testing.T, a *workerArena) {
				y := a.slot(t, writerOther)
				a.Nodes[a.slot(t, writerChild)].Sponsored = []int{y, y}
			},
			editFake:    func(s *fakeSnapshot) { s.Sponsored[writerChild] = []string{writerOther, writerOther} },
			workerFault: `^sponsored on node slot \d+ names node slot \d+ more than once$`,
			fakeMessage: "the recruit list of " + writerChild + " names " + writerOther + " more than once",
		},
		{
			name:        "a node its sponsor's list omits",
			editWorker:  func(t *testing.T, a *workerArena) { a.Nodes[a.slot(t, writerChild)].Sponsored = []int{} },
			editFake:    func(s *fakeSnapshot) { delete(s.Sponsored, writerChild) },
			workerFault: `^sponsor on node slot \d+ names node slot \d+; sponsored on node slot \d+ does not name node slot \d+$`,
			fakeMessage: writerOther + " names sponsor " + writerChild + "; the recruit list of " + writerChild +
				" does not name it",
		},
		{
			name:       "a recruit list naming a user with no sponsor",
			editWorker: func(t *testing.T, a *workerArena) { a.Nodes[a.slot(t, writerChild)].Sponsor = nil },
			editFake: func(s *fakeSnapshot) {
				n := s.Nodes[writerChild]
				n.SponsorUserID = nil
				s.Nodes[writerChild] = n
			},
			workerFault: `^sponsored on node slot \d+ names node slot \d+; sponsor on node slot \d+ does not name node slot \d+$`,
			fakeMessage: "the recruit list of " + writerRoot + " names " + writerChild + ", who has no sponsor",
		},
		{
			name: "a root sponsored by its own recruit",
			editWorker: func(t *testing.T, a *workerArena) {
				r, x := a.slot(t, writerRoot), a.slot(t, writerChild)
				a.Nodes[r].Sponsor = &x
				a.Nodes[x].Sponsored = append(a.Nodes[x].Sponsored, r)
			},
			editFake: func(s *fakeSnapshot) {
				setFakeSponsor(s, writerRoot, writerChild)
				s.Sponsored[writerChild] = append(s.Sponsored[writerChild], writerRoot)
			},
			workerFault: `^the root at node slot \d+ holds ` + writerRoot + `, whose sponsor is node slot \d+$`,
			fakeMessage: "the root " + writerRoot + " names sponsor " + writerChild,
		},
		{
			name: "a root that sponsors itself",
			editWorker: func(t *testing.T, a *workerArena) {
				r := a.slot(t, writerRoot)
				a.Nodes[r].Sponsor = &r
				a.Nodes[r].Sponsored = append(a.Nodes[r].Sponsored, r)
			},
			editFake: func(s *fakeSnapshot) {
				setFakeSponsor(s, writerRoot, writerRoot)
				s.Sponsored[writerRoot] = append(s.Sponsored[writerRoot], writerRoot)
			},
			workerFault: `^the root at node slot \d+ holds ` + writerRoot + `, whose sponsor is node slot \d+$`,
			fakeMessage: "the root " + writerRoot + " names sponsor " + writerRoot,
		},
		{
			name: "a root sponsor whose recruit list omits the root",
			editWorker: func(t *testing.T, a *workerArena) {
				x := a.slot(t, writerChild)
				a.Nodes[a.slot(t, writerRoot)].Sponsor = &x
			},
			editFake:    func(s *fakeSnapshot) { setFakeSponsor(s, writerRoot, writerChild) },
			workerFault: `^the root at node slot \d+ holds ` + writerRoot + `, whose sponsor is node slot \d+$`,
			fakeMessage: "the root " + writerRoot + " names sponsor " + writerChild,
		},
		{
			name: "a root sponsor naming an absent node",
			editWorker: func(t *testing.T, a *workerArena) {
				tomb := a.tombstone(t)
				a.Nodes[a.slot(t, writerRoot)].Sponsor = &tomb
			},
			editFake:    func(s *fakeSnapshot) { setFakeSponsor(s, writerRoot, writerRemoved) },
			workerFault: `^sponsor on node slot \d+ names node slot \d+; that slot is a tombstone$`,
			fakeMessage: "sponsor on node " + writerRoot + " names " + writerRemoved + "; the snapshot holds no such node",
		},
		{
			name: "two non-root nodes that sponsor each other",
			editWorker: func(t *testing.T, a *workerArena) {
				r, x, y := a.slot(t, writerRoot), a.slot(t, writerChild), a.slot(t, writerOther)
				a.Nodes[x].Sponsor = &y
				a.Nodes[y].Sponsored = []int{x}
				a.Nodes[r].Sponsored = slices.DeleteFunc(a.Nodes[r].Sponsored, func(s int) bool { return s == x })
			},
			editFake: func(s *fakeSnapshot) {
				setFakeSponsor(s, writerChild, writerOther)
				s.Sponsored[writerOther] = []string{writerChild}
				delete(s.Sponsored, writerRoot)
			},
			workerFault: `^the sponsor chain from node slot \d+ reaches node slot \d+ twice$`,
			fakeMessage: "the sponsor chain from " + writerChild + " reaches " + writerChild + " twice",
		},
		{
			name: "a non-root node that sponsors itself",
			editWorker: func(t *testing.T, a *workerArena) {
				y := a.slot(t, writerOther)
				a.Nodes[y].Sponsor = &y
				a.Nodes[y].Sponsored = []int{y}
				a.Nodes[a.slot(t, writerChild)].Sponsored = []int{}
			},
			editFake: func(s *fakeSnapshot) {
				setFakeSponsor(s, writerOther, writerOther)
				s.Sponsored[writerOther] = []string{writerOther}
				delete(s.Sponsored, writerChild)
			},
			workerFault: `^the sponsor chain from node slot \d+ reaches node slot \d+ twice$`,
			fakeMessage: "the sponsor chain from " + writerOther + " reaches " + writerOther + " twice",
		},
		{
			name: "a sponsor chain that enters a cycle",
			editWorker: func(t *testing.T, a *workerArena) {
				r, x, y := a.slot(t, writerRoot), a.slot(t, writerChild), a.slot(t, writerOther)
				a.Nodes[x].Sponsor = &y
				a.Nodes[x].Sponsored = []int{}
				a.Nodes[y].Sponsor = &y
				a.Nodes[y].Sponsored = []int{y, x}
				a.Nodes[r].Sponsored = slices.DeleteFunc(a.Nodes[r].Sponsored, func(s int) bool { return s == x })
			},
			editFake: func(s *fakeSnapshot) {
				setFakeSponsor(s, writerChild, writerOther)
				setFakeSponsor(s, writerOther, writerOther)
				s.Sponsored[writerOther] = []string{writerOther, writerChild}
				delete(s.Sponsored, writerChild)
				delete(s.Sponsored, writerRoot)
			},
			workerFault: `^the sponsor chain from node slot \d+ reaches node slot \d+ twice$`,
			fakeMessage: "the sponsor chain from " + writerChild + " reaches " + writerOther + " twice",
		},
		{
			name: "a sponsor cycle whose recruit lists were not updated",
			editWorker: func(t *testing.T, a *workerArena) {
				y := a.slot(t, writerOther)
				a.Nodes[a.slot(t, writerChild)].Sponsor = &y
			},
			editFake:    func(s *fakeSnapshot) { setFakeSponsor(s, writerChild, writerOther) },
			workerFault: `^sponsored on node slot \d+ names node slot \d+; sponsor on node slot \d+ does not name node slot \d+$`,
			fakeMessage: "the recruit list of " + writerRoot + " names " + writerChild + ", whose sponsor is " + writerOther,
		},
		{
			name: "a root parented on its own child",
			editWorker: func(t *testing.T, a *workerArena) {
				r, x := a.slot(t, writerRoot), a.slot(t, writerChild)
				a.Nodes[r].Parent = &x
				a.Nodes[x].Children = append(a.Nodes[x].Children, r)
			},
			editFake:    func(s *fakeSnapshot) { setFakeParent(s, writerRoot, writerChild) },
			workerFault: `^node slot \d+ holds ` + writerRoot + ` at depth 0; its parent at node slot \d+ is at depth 1$`,
			fakeMessage: "node " + writerRoot + " is at depth 0; its parent " + writerChild + " is at depth 1",
		},
		{
			name: "two non-root nodes parented on each other",
			editWorker: func(t *testing.T, a *workerArena) {
				r, x, y := a.slot(t, writerRoot), a.slot(t, writerChild), a.slot(t, writerOther)
				a.Nodes[x].Parent = &y
				a.Nodes[y].Parent = &x
				a.Nodes[x].Children = []int{y}
				a.Nodes[y].Children = []int{x}
				a.Nodes[r].Children = slices.DeleteFunc(a.Nodes[r].Children, func(c int) bool { return c == x || c == y })
				a.Nodes[x].Depth = 2
			},
			editFake: func(s *fakeSnapshot) {
				setFakeParent(s, writerChild, writerOther)
				setFakeParent(s, writerOther, writerChild)
				setFakeDepth(s, writerChild, 2)
			},
			workerFault: `^node slot \d+ holds ` + writerOther + ` at depth 1; its parent at node slot \d+ is at depth 2$`,
			fakeMessage: "node " + writerOther + " is at depth 1; its parent " + writerChild + " is at depth 2",
		},
		{
			name: "a root parented on and sponsored by its own child",
			editWorker: func(t *testing.T, a *workerArena) {
				r, x := a.slot(t, writerRoot), a.slot(t, writerChild)
				a.Nodes[r].Parent = &x
				a.Nodes[x].Children = append(a.Nodes[x].Children, r)
				a.Nodes[r].Sponsor = &x
				a.Nodes[x].Sponsored = append(a.Nodes[x].Sponsored, r)
			},
			editFake: func(s *fakeSnapshot) {
				setFakeParent(s, writerRoot, writerChild)
				setFakeSponsor(s, writerRoot, writerChild)
				s.Sponsored[writerChild] = append(s.Sponsored[writerChild], writerRoot)
			},
			workerFault: `^node slot \d+ holds ` + writerRoot + ` at depth 0; its parent at node slot \d+ is at depth 1$`,
			fakeMessage: "node " + writerRoot + " is at depth 0; its parent " + writerChild + " is at depth 1",
		},
		{
			name: "a root at a depth other than 0",
			editWorker: func(t *testing.T, a *workerArena) {
				a.Nodes[a.slot(t, writerRoot)].Depth = 1
				a.Nodes[a.slot(t, writerChild)].Depth = 2
				a.Nodes[a.slot(t, writerOther)].Depth = 2
			},
			editFake: func(s *fakeSnapshot) {
				setFakeDepth(s, writerRoot, 1)
				setFakeDepth(s, writerChild, 2)
				setFakeDepth(s, writerOther, 2)
			},
			workerFault: `^node slot \d+ holds ` + writerRoot + ` at depth 1 and names no parent$`,
			fakeMessage: "node " + writerRoot + " is at depth 1 and names no parent",
		},
		{
			name:        "a node whose depth skips a level",
			editWorker:  func(t *testing.T, a *workerArena) { a.Nodes[a.slot(t, writerOther)].Depth = 5 },
			editFake:    func(s *fakeSnapshot) { setFakeDepth(s, writerOther, 5) },
			workerFault: `^node slot \d+ holds ` + writerOther + ` at depth 5; its parent at node slot \d+ is at depth 0$`,
			fakeMessage: "node " + writerOther + " is at depth 5; its parent " + writerRoot + " is at depth 0",
		},
		{
			name: "a node under a parent at the largest depth",
			editWorker: func(t *testing.T, a *workerArena) {
				r, x, y := a.slot(t, writerRoot), a.slot(t, writerChild), a.slot(t, writerOther)
				a.Nodes[x].Parent = &y
				a.Nodes[x].Depth = 0
				a.Nodes[y].Depth = math.MaxUint32
				a.Nodes[y].Children = []int{x}
				a.Nodes[r].Children = slices.DeleteFunc(a.Nodes[r].Children, func(c int) bool { return c == x })
			},
			editFake: func(s *fakeSnapshot) {
				setFakeParent(s, writerChild, writerOther)
				setFakeDepth(s, writerChild, 0)
				setFakeDepth(s, writerOther, math.MaxUint32)
			},
			workerFault: `^node slot \d+ holds ` + writerChild + ` at depth 0; its parent at node slot \d+ is at depth 4294967295$`,
			fakeMessage: "node " + writerChild + " is at depth 0; its parent " + writerOther + " is at depth 4294967295",
		},
		{
			name: "a non-root node with no parent at a depth other than 0",
			editWorker: func(t *testing.T, a *workerArena) {
				y, r := a.slot(t, writerOther), a.slot(t, writerRoot)
				a.Nodes[y].Parent = nil
				a.Nodes[r].Children = slices.DeleteFunc(a.Nodes[r].Children, func(c int) bool { return c == y })
			},
			editFake: func(s *fakeSnapshot) {
				n := s.Nodes[writerOther]
				n.ParentUserID = nil
				s.Nodes[writerOther] = n
			},
			workerFault: `^node slot \d+ holds ` + writerOther + ` at depth 1 and names no parent$`,
			fakeMessage: "node " + writerOther + " is at depth 1 and names no parent",
		},
		{
			name: "a root naming an absent node",
			editWorker: func(t *testing.T, a *workerArena) {
				tomb := a.tombstone(t)
				a.Root = &tomb
			},
			editFake:    func(s *fakeSnapshot) { s.Root = writerRemoved },
			workerFault: `^root names node slot \d+; that slot is a tombstone$`,
			fakeMessage: "root names " + writerRemoved + "; the snapshot holds no such node",
		},
		{
			name: "a root naming an absent node, and a node whose depth skips a level",
			editWorker: func(t *testing.T, a *workerArena) {
				tomb := a.tombstone(t)
				a.Root = &tomb
				a.Nodes[a.slot(t, writerOther)].Depth = 5
			},
			editFake: func(s *fakeSnapshot) {
				s.Root = writerRemoved
				setFakeDepth(s, writerOther, 5)
			},
			workerFault: `^node slot \d+ holds ` + writerOther + ` at depth 5; its parent at node slot \d+ is at depth 0$`,
			fakeMessage: "node " + writerOther + " is at depth 5; its parent " + writerRoot + " is at depth 0",
		},
		{
			name: "a root naming an absent node, and a sponsor naming an absent node",
			editWorker: func(t *testing.T, a *workerArena) {
				tomb := a.tombstone(t)
				a.Root = &tomb
				a.Nodes[a.slot(t, writerChild)].Sponsor = &tomb
			},
			editFake: func(s *fakeSnapshot) {
				s.Root = writerRemoved
				setFakeSponsor(s, writerChild, writerRemoved)
			},
			workerFault: `^sponsor on node slot \d+ names node slot \d+; that slot is a tombstone$`,
			fakeMessage: "sponsor on node " + writerChild + " names " + writerRemoved + "; the snapshot holds no such node",
		},
	}
}

func TestFakeWriterEngine_RefusesTheSnapshotsTheWorkerRefuses(t *testing.T) {
	ctx := context.Background()
	for _, shape := range restoreShapes() {
		for _, treeType := range []string{treeTypeUnilevel, treeTypeBinary, treeTypeMatrix} {
			t.Run(shape.name+" "+treeType, func(t *testing.T) {
				client := startWorker(t)
				fake := newFakeWriterEngine()
				restoreSetup(t, client, treeType)
				restoreSetup(t, fake, treeType)
				workerTaken, err := client.TakeSnapshot(ctx, writerTree)
				require.NoError(t, err)
				fakeTaken, err := fake.TakeSnapshot(ctx, writerTree)
				require.NoError(t, err)

				workerErr := client.RestoreSnapshot(ctx, restoredTree, workerTaken.Format, workerTaken.TreeType,
					editWorkerSnapshot(t, workerTaken.Data, func(a *workerArena) {
						requireSlotsInUserIDOrder(t, a)
						shape.editWorker(t, a)
					}))
				fakeErr := fake.RestoreSnapshot(ctx, restoredTree, fakeTaken.Format, fakeTaken.TreeType,
					editFakeSnapshot(t, fakeTaken.Data, shape.editFake))

				var workerRefusal *EngineError
				require.ErrorAs(t, workerErr, &workerRefusal, "the worker's answer")
				require.Equal(t, "INCONSISTENT_SNAPSHOT", workerRefusal.Code, "the worker's code")
				require.Regexp(t, shape.workerFault, workerRefusal.Message, "the worker's fault")
				requireEngineRefusal(t, fakeErr, "INCONSISTENT_SNAPSHOT", shape.fakeMessage)
				assert.NotContains(t, fake.trees, restoredTree)
			})
		}
	}
}

func TestFakeWriterEngine_RestoresAnAbsentOwnersEmptyRecruitListAsTheWorkerDoes(t *testing.T) {
	ctx := context.Background()
	for _, treeType := range []string{treeTypeUnilevel, treeTypeBinary, treeTypeMatrix} {
		t.Run(treeType, func(t *testing.T) {
			client := startWorker(t)
			fake := newFakeWriterEngine()
			restoreSetup(t, client, treeType)
			restoreSetup(t, fake, treeType)
			workerTaken, err := client.TakeSnapshot(ctx, writerTree)
			require.NoError(t, err)
			fakeTaken, err := fake.TakeSnapshot(ctx, writerTree)
			require.NoError(t, err)

			workerErr := client.RestoreSnapshot(ctx, restoredTree, workerTaken.Format, workerTaken.TreeType,
				editWorkerSnapshot(t, workerTaken.Data, func(a *workerArena) {
					tomb := a.tombstone(t)
					require.Empty(t, a.Nodes[tomb].Sponsored, "the tombstone's recruit list")
					a.Nodes[tomb].Sponsored = []int{}
				}))
			fakeErr := fake.RestoreSnapshot(ctx, restoredTree, fakeTaken.Format, fakeTaken.TreeType,
				editFakeSnapshot(t, fakeTaken.Data, func(s *fakeSnapshot) {
					_, held := s.Nodes[writerRemoved]
					require.False(t, held, "the fake snapshot holds the removed user")
					s.Sponsored[writerRemoved] = []string{}
				}))

			require.NoError(t, workerErr, "the worker's answer")
			require.NoError(t, fakeErr, "the fake's answer")
			require.Contains(t, fake.trees, restoredTree)
			kept, held := fake.trees[restoredTree].sponsored[writerRemoved]
			require.True(t, held, "the restored fake tree keeps the removed user's recruit list")
			assert.Empty(t, kept, "the removed user's recruit list in the restored fake tree")
		})
	}
}

func TestFakeWriterEngine_RefusesAnEarlierAbsentOwnersRecruitListFirst(t *testing.T) {
	ctx := context.Background()
	for _, treeType := range []string{treeTypeUnilevel, treeTypeBinary, treeTypeMatrix} {
		t.Run(treeType, func(t *testing.T) {
			client := startWorker(t)
			fake := newFakeWriterEngine()
			mode := PruningMode("")
			if treeType == treeTypeMatrix {
				mode = PruningPromoteEarliest
			}
			for _, e := range []agreementEngine{client, fake} {
				agreementRooted(treeType)(t, e)
				placeInSlot(t, e, treeType, writerChild, writerRoot, writerRoot, 0, 200)
				placeInSlot(t, e, treeType, writerOther, writerRoot, writerRoot, 1, 300)
				_, err := removeUser(e, writerTree, writerChild, mode)
				require.NoError(t, err)
			}
			workerTaken, err := client.TakeSnapshot(ctx, writerTree)
			require.NoError(t, err)
			fakeTaken, err := fake.TakeSnapshot(ctx, writerTree)
			require.NoError(t, err)

			workerErr := client.RestoreSnapshot(ctx, restoredTree, workerTaken.Format, workerTaken.TreeType,
				editWorkerSnapshot(t, workerTaken.Data, func(a *workerArena) {
					tomb, y := a.tombstone(t), a.slot(t, writerOther)
					require.Less(t, tomb, y, "the tombstone's slot against writerOther's slot")
					a.Nodes[tomb].Sponsored = []int{y}
					a.Nodes[y].Sponsor = &tomb
				}))
			fakeErr := fake.RestoreSnapshot(ctx, restoredTree, fakeTaken.Format, fakeTaken.TreeType,
				editFakeSnapshot(t, fakeTaken.Data, func(s *fakeSnapshot) {
					s.Sponsored[writerChild] = []string{writerOther}
					setFakeSponsor(s, writerOther, writerChild)
				}))

			var workerRefusal *EngineError
			require.ErrorAs(t, workerErr, &workerRefusal, "the worker's answer")
			require.Equal(t, "INCONSISTENT_SNAPSHOT", workerRefusal.Code, "the worker's code")
			require.Regexp(t, `^node slot \d+ is a tombstone and still holds a sponsored node$`, workerRefusal.Message,
				"the worker's fault")
			requireEngineRefusal(t, fakeErr, "INCONSISTENT_SNAPSHOT",
				"a recruit list belongs to "+writerChild+"; the snapshot holds no such node")
			assert.NotContains(t, fake.trees, restoredTree)
		})
	}
}

// requireRefusalsAgree requires both refusals to carry one code, and the fake's
// message to equal the worker's up to where the worker reports a JSON position.
func requireRefusalsAgree(t *testing.T, workerErr, fakeErr error) {
	t.Helper()
	var workerRefusal, fakeRefusal *EngineError
	require.ErrorAs(t, workerErr, &workerRefusal, "the worker's answer")
	require.ErrorAs(t, fakeErr, &fakeRefusal, "the fake's answer")
	workerMessage, _, _ := strings.Cut(workerRefusal.Message, " at line ")
	assert.Equal(t, workerRefusal.Code, fakeRefusal.Code, "code")
	assert.Equal(t, workerMessage, fakeRefusal.Message, "message, up to the worker's JSON position")
}

func TestFakeWriterEngine_RefusesANullRecruitListAsTheWorkerDoes(t *testing.T) {
	ctx := context.Background()
	for _, owner := range []string{"a user in the tree", "an absent owner"} {
		for _, treeType := range []string{treeTypeUnilevel, treeTypeBinary, treeTypeMatrix} {
			t.Run(owner+" "+treeType, func(t *testing.T) {
				client := startWorker(t)
				fake := newFakeWriterEngine()
				restoreSetup(t, client, treeType)
				restoreSetup(t, fake, treeType)
				workerTaken, err := client.TakeSnapshot(ctx, writerTree)
				require.NoError(t, err)
				fakeTaken, err := fake.TakeSnapshot(ctx, writerTree)
				require.NoError(t, err)

				workerErr := client.RestoreSnapshot(ctx, restoredTree, workerTaken.Format, workerTaken.TreeType,
					editWorkerSnapshot(t, workerTaken.Data, func(a *workerArena) {
						slot := a.tombstone(t)
						if owner == "a user in the tree" {
							slot = a.slot(t, writerOther)
						}
						a.Nodes[slot].Sponsored = nil
					}))
				fakeErr := fake.RestoreSnapshot(ctx, restoredTree, fakeTaken.Format, fakeTaken.TreeType,
					editFakeSnapshot(t, fakeTaken.Data, func(s *fakeSnapshot) {
						user := writerRemoved
						if owner == "a user in the tree" {
							user = writerOther
						}
						s.Sponsored[user] = nil
					}))

				requireRefusalsAgree(t, workerErr, fakeErr)
				assert.Contains(t, fakeErr.Error(), "invalid type: null, expected a sequence")
				assert.NotContains(t, fake.trees, restoredTree)
			})
		}
	}
}

func TestFakeWriterEngine_RefusesAWholeSnapshotOfAnotherTreeTypeAsTheWorkerDoes(t *testing.T) {
	ctx := context.Background()
	types := []string{treeTypeUnilevel, treeTypeBinary, treeTypeMatrix}
	for _, from := range types {
		for _, to := range types {
			if to == from {
				continue
			}
			t.Run(from+" as "+to, func(t *testing.T) {
				client := startWorker(t)
				fake := newFakeWriterEngine()
				agreementWithChild(from)(t, client)
				agreementWithChild(from)(t, fake)
				workerTaken, err := client.TakeSnapshot(ctx, writerTree)
				require.NoError(t, err)
				fakeTaken, err := fake.TakeSnapshot(ctx, writerTree)
				require.NoError(t, err)

				requireRefusalsAgree(t,
					client.RestoreSnapshot(ctx, restoredTree, testSnapshotFormat, to, workerTaken.Data),
					fake.RestoreSnapshot(ctx, restoredTree, testSnapshotFormat, to, fakeTaken.Data))
				assert.NotContains(t, fake.trees, restoredTree)
			})
		}
	}
}

var snapshotFieldsInDeclarationOrder = map[string][]string{
	treeTypeUnilevel: {"arena"},
	treeTypeBinary:   {"arena", "slots"},
	treeTypeMatrix:   {"arena", "width", "slots"},
}

// workerSnapshotAsArray returns a worker snapshot's field values as a JSON array.
func workerSnapshotAsArray(t *testing.T, treeType string, data json.RawMessage) json.RawMessage {
	t.Helper()
	return snapshotFieldsAsArray(t, data, snapshotFieldsInDeclarationOrder[treeType])
}

// fakeSnapshotAsArray returns a fake snapshot's field values as a JSON array.
func fakeSnapshotAsArray(t *testing.T, data json.RawMessage) json.RawMessage {
	t.Helper()
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &fields))
	return snapshotFieldsAsArray(t, data, slices.Sorted(maps.Keys(fields)))
}

// snapshotFieldsAsArray returns a snapshot object's values as a JSON array, in the given key order.
func snapshotFieldsAsArray(t *testing.T, data json.RawMessage, order []string) json.RawMessage {
	t.Helper()
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &fields))
	require.ElementsMatch(t, order, slices.Collect(maps.Keys(fields)), "snapshot keys differ from the key order given")
	values := make([]json.RawMessage, 0, len(order))
	for _, key := range order {
		values = append(values, fields[key])
	}
	out, err := json.Marshal(values)
	require.NoError(t, err)
	return out
}

func TestFakeWriterEngine_RefusesArraySnapshotDataAsTheWorkerDoes(t *testing.T) {
	ctx := context.Background()
	for _, treeType := range []string{treeTypeUnilevel, treeTypeBinary, treeTypeMatrix} {
		t.Run(treeType, func(t *testing.T) {
			client := startWorker(t)
			fake := newFakeWriterEngine()
			restoreSetup(t, client, treeType)
			restoreSetup(t, fake, treeType)
			workerTaken, err := client.TakeSnapshot(ctx, writerTree)
			require.NoError(t, err)
			fakeTaken, err := fake.TakeSnapshot(ctx, writerTree)
			require.NoError(t, err)

			workerErr := client.RestoreSnapshot(ctx, restoredTree, workerTaken.Format, workerTaken.TreeType,
				workerSnapshotAsArray(t, treeType, workerTaken.Data))
			fakeErr := fake.RestoreSnapshot(ctx, restoredTree, fakeTaken.Format, fakeTaken.TreeType,
				fakeSnapshotAsArray(t, fakeTaken.Data))

			want := treeType + " snapshot data is a JSON array, not an object"
			requireEngineRefusal(t, workerErr, "INVALID_PARAMS", want)
			requireEngineRefusal(t, fakeErr, "INVALID_PARAMS", want)
			assert.NotContains(t, fake.trees, restoredTree)
			_, workerErr = client.TakeSnapshot(ctx, restoredTree)
			requireEngineRefusal(t, workerErr, "STRUCTURE_NOT_FOUND", "structure '"+restoredTree+"' not found")

			padded := func(array json.RawMessage) json.RawMessage {
				return append(json.RawMessage(" \t\r\n"), array...)
			}
			workerErr = client.RestoreSnapshot(ctx, restoredTree, workerTaken.Format, workerTaken.TreeType,
				padded(workerSnapshotAsArray(t, treeType, workerTaken.Data)))
			fakeErr = fake.RestoreSnapshot(ctx, restoredTree, fakeTaken.Format, fakeTaken.TreeType,
				padded(fakeSnapshotAsArray(t, fakeTaken.Data)))
			requireEngineRefusal(t, workerErr, "INVALID_PARAMS", want)
			requireEngineRefusal(t, fakeErr, "INVALID_PARAMS", want)
			assert.NotContains(t, fake.trees, restoredTree)

			workerErr = client.RestoreSnapshot(ctx, writerTree, workerTaken.Format, workerTaken.TreeType,
				workerSnapshotAsArray(t, treeType, workerTaken.Data))
			fakeErr = fake.RestoreSnapshot(ctx, writerTree, fakeTaken.Format, fakeTaken.TreeType,
				fakeSnapshotAsArray(t, fakeTaken.Data))
			taken := "structure '" + writerTree + "' already exists; drop it with drop_structure before restoring"
			requireEngineRefusal(t, workerErr, engineCodeTreeExists, taken)
			requireEngineRefusal(t, fakeErr, engineCodeTreeExists, taken)
		})
	}
}
