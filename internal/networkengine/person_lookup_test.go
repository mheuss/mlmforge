package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lookupEnv is a memory store and event store that a lookup reads.
type lookupEnv struct {
	events *platform.MemoryEventStore
	store  *MemoryTreeStore
}

func newLookupEnv() lookupEnv {
	return lookupEnv{events: platform.NewMemoryEventStore(), store: NewMemoryTreeStore()}
}

// save appends count events to tree's stream.
func (e lookupEnv) save(t *testing.T, tree string, count int) {
	t.Helper()
	stream := TreeStreamName(tree)
	last, err := e.events.ReadLastEvent(t.Context(), stream)
	require.NoError(t, err)
	var version int64
	if last != nil {
		version = last.Version
	}
	for i := range int64(count) {
		require.NoError(t, e.events.Append(t.Context(), stream, version+i, []platform.NewEvent{{
			ID: uuid.NewString(), Type: EventTypeNodePlaced, Payload: json.RawMessage(`{}`),
		}}))
	}
}

func (e lookupEnv) lookUp(t *testing.T, tree, user string) (PersonPlace, error) {
	t.Helper()
	return LookUpPerson(t.Context(), e.events, e.store, tree, user)
}

func TestLookUpPerson_ShowsAPlacedPersonAndThePeopleBelowThem(t *testing.T) {
	e := newLookupEnv()
	tree, root, child, recruit := testTreeUUID(1), testUserUUID(1), testUserUUID(2), testUserUUID(3)
	seedTankTree(t, e.store, tree, root, child, recruit)
	e.save(t, tree, 3)

	p, err := e.lookUp(t, tree, child)

	require.NoError(t, err)
	assert.Equal(t, PersonPlace{
		TreeID: tree, UserID: child, Versions: TreeVersions{Stored: 3, Last: 3},
		Placed: &TreePlace{
			ParentID: ptr(root), Slot: intPtr(0), SponsorID: ptr(root),
			EnrolledAt: makeUUIDNode("", "", "", 0, nil, nil, nil).EnrolledAt.UTC(),
			Below:      []PersonBelow{{UserID: recruit, Slot: intPtr(0)}},
		},
	}, p)
	assert.Empty(t, p.Versions.Note())
}

func TestLookUpPerson_TheRootHasNoParentAndNoSlot(t *testing.T) {
	e := newLookupEnv()
	tree, root := testTreeUUID(1), testUserUUID(1)
	seedTankTree(t, e.store, tree, root, testUserUUID(2), testUserUUID(3))
	e.save(t, tree, 3)

	p, err := e.lookUp(t, tree, root)

	require.NoError(t, err)
	require.NotNil(t, p.Placed)
	assert.Nil(t, p.Placed.ParentID)
	assert.Nil(t, p.Placed.Slot)
	assert.Equal(t, []PersonBelow{{UserID: testUserUUID(2), Slot: intPtr(0)}}, p.Placed.Below)
}

func TestLookUpPerson_ShowsAWaitingPerson(t *testing.T) {
	e := newLookupEnv()
	tree, root, waiting := testTreeUUID(1), testUserUUID(1), testUserUUID(2)
	require.NoError(t, e.store.ProjectInsert(t.Context(), makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
	row := makeTankRow(tree, waiting, 1, nil)
	row.sponsorID = ptr(root)
	require.NoError(t, insertTank(t.Context(), e.store, row))
	e.save(t, tree, 1)

	p, err := e.lookUp(t, tree, waiting)

	require.NoError(t, err)
	assert.Nil(t, p.Placed)
	assert.Equal(t, &TankWait{SponsorID: ptr(root), EnteredAt: tankTime}, p.Waiting)
}

func TestLookUpPerson_TellsAMissingTreeFromAMissingPerson(t *testing.T) {
	e := newLookupEnv()
	tree, absentTree, root, absent := testTreeUUID(1), testTreeUUID(2), testUserUUID(1), testUserUUID(9)
	require.NoError(t, e.store.ProjectInsert(t.Context(), makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
	e.save(t, tree, 1)

	_, err := e.lookUp(t, absentTree, root)

	var noTree *TreeNotFoundError
	require.ErrorAs(t, err, &noTree)
	assert.EqualError(t, err, "tree "+absentTree+" does not exist: it has no saved events and no stored version")

	_, err = e.lookUp(t, tree, absent)

	var noPerson *PersonNotInTreeError
	require.ErrorAs(t, err, &noPerson)
	assert.EqualError(t, err, "person "+absent+" is not in tree "+tree+": no place and no active holding-tank entry at tree version 1")
}

func TestLookUpPerson_AMissingPersonInATreeThatIsBehindSaysSo(t *testing.T) {
	e := newLookupEnv()
	tree, root, unprojected := testTreeUUID(1), testUserUUID(1), testUserUUID(2)
	require.NoError(t, e.store.ProjectInsert(t.Context(), makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
	e.save(t, tree, 2)

	_, err := e.lookUp(t, tree, unprojected)

	assert.EqualError(t, err, "person "+unprojected+" is not in tree "+tree+": no place and no active holding-tank entry at tree version 1; "+
		"the stored tree is behind: it is at version 1, and its saved events end at version 2")
}

func TestLookUpPerson_ATreeWithNoStoredVersionMayBeBehind(t *testing.T) {
	e := newLookupEnv()
	tree, root, absent := testTreeUUID(1), testUserUUID(1), testUserUUID(9)
	require.NoError(t, insertRow(t.Context(), e.store, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil)))
	e.save(t, tree, 2)
	note := "the stored tree may be behind: it records no version, and its saved events end at version 2"

	p, err := e.lookUp(t, tree, root)
	require.NoError(t, err)
	assert.NotNil(t, p.Placed)
	assert.Equal(t, note, p.Versions.Note())

	_, err = e.lookUp(t, tree, absent)
	assert.EqualError(t, err, "person "+absent+" is not in tree "+tree+": no place and no active holding-tank entry at tree version 0; "+note)
}

func TestLookUpPerson_ATreeWithStoredRowsAndNoSavedEventsExists(t *testing.T) {
	e := newLookupEnv()
	tree, root := testTreeUUID(1), testUserUUID(1)
	require.NoError(t, e.store.ProjectInsert(t.Context(), makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))

	p, err := e.lookUp(t, tree, root)
	require.NoError(t, err)
	assert.NotNil(t, p.Placed)
	assert.Equal(t, TreeVersions{Stored: 1}, p.Versions)

	_, err = e.lookUp(t, tree, testUserUUID(9))
	var noPerson *PersonNotInTreeError
	assert.ErrorAs(t, err, &noPerson)
}

func TestLookUpPerson_GivesTheEnrollmentTimeInUTC(t *testing.T) {
	e := newLookupEnv()
	tree, root := testTreeUUID(1), testUserUUID(1)
	row := makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil)
	row.EnrolledAt = time.Date(2026, 9, 21, 23, 0, 0, 0, time.FixedZone("", -5*60*60))
	require.NoError(t, e.store.ProjectInsert(t.Context(), row, 1))

	p, err := e.lookUp(t, tree, root)

	require.NoError(t, err)
	assert.Equal(t, time.Date(2026, 9, 22, 4, 0, 0, 0, time.UTC), p.Placed.EnrolledAt)
}

func TestTreeVersions_NoteNamesBothVersionsWhenTheyDiffer(t *testing.T) {
	for name, tc := range map[string]struct {
		versions TreeVersions
		behind   bool
		note     string
	}{
		"equal":             {TreeVersions{Stored: 4, Last: 4}, false, ""},
		"behind":            {TreeVersions{Stored: 3, Last: 5}, true, "the stored tree is behind: it is at version 3, and its saved events end at version 5"},
		"no stored version": {TreeVersions{Last: 2}, true, "the stored tree may be behind: it records no version, and its saved events end at version 2"},
		"past the stream":   {TreeVersions{Stored: 5, Last: 3}, false, "the stored tree is at version 5, and its saved events end at version 3"},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.behind, tc.versions.Behind())
			assert.Equal(t, tc.note, tc.versions.Note())
		})
	}
}

func TestLookUpPerson_ReadsAnotherSpellingOfTheIDs(t *testing.T) {
	e := newLookupEnv()
	tree, user := "abcdefab-cdef-abcd-efab-cdefabcdefab", "fedcbafe-dcba-fedc-bafe-dcbafedcbafe"
	require.NoError(t, e.store.ProjectInsert(t.Context(), makeUUIDNode(testNodeUUID(1), tree, user, 0, nil, ptr(user), nil), 1))
	e.save(t, tree, 1)

	p, err := e.lookUp(t, strings.ToUpper(tree), strings.ToUpper(user))

	require.NoError(t, err)
	assert.Equal(t, tree, p.TreeID)
	assert.Equal(t, user, p.UserID)
	assert.Equal(t, TreeVersions{Stored: 1, Last: 1}, p.Versions)
}

func TestLookUpPerson_RefusesAnIDThatIsNotAUUID(t *testing.T) {
	e := newLookupEnv()

	_, err := e.lookUp(t, "t9", testUserUUID(1))
	assert.ErrorContains(t, err, `tree_id "t9" is not a UUID`)

	_, err = e.lookUp(t, testTreeUUID(1), "u")
	assert.ErrorContains(t, err, `user_id "u" is not a UUID`)
}

// orderedReads fails a read when its error is set, and records each read.
type orderedReads struct {
	calls              []string
	personErr, lastErr error
}

func (r *orderedReads) ReadPerson(context.Context, string, string) (PersonRows, error) {
	r.calls = append(r.calls, "person")
	return PersonRows{Version: 1, Tank: &TankWait{EnteredAt: time.Unix(0, 0)}}, r.personErr
}

func (r *orderedReads) ReadLastEvent(context.Context, string) (*platform.Event, error) {
	r.calls = append(r.calls, "last event")
	return &platform.Event{Version: 2}, r.lastErr
}

func TestLookUpPerson_ReadsTheStoredRowsBeforeTheStream(t *testing.T) {
	r := &orderedReads{}

	p, err := LookUpPerson(t.Context(), r, r, testTreeUUID(1), testUserUUID(1))

	require.NoError(t, err)
	assert.Equal(t, []string{"person", "last event"}, r.calls)
	assert.True(t, p.Versions.Behind())
}

func TestLookUpPerson_AFailedReadReturnsNoPlace(t *testing.T) {
	cause := errors.New("connection reset")
	for name, tc := range map[string]struct {
		reads *orderedReads
		want  string
	}{
		"the stored rows": {&orderedReads{personErr: cause}, "read person " + testUserUUID(1) + " in tree " + testTreeUUID(1) + ": connection reset"},
		"the stream":      {&orderedReads{lastErr: cause}, "read the last saved event of tree " + testTreeUUID(1) + ": connection reset"},
	} {
		t.Run(name, func(t *testing.T) {
			p, err := LookUpPerson(t.Context(), tc.reads, tc.reads, testTreeUUID(1), testUserUUID(1))

			require.ErrorIs(t, err, cause)
			assert.EqualError(t, err, tc.want)
			assert.Equal(t, PersonPlace{}, p)
		})
	}
}
