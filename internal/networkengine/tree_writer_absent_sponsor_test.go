package networkengine

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTreeWriterPlace_ASponsorNotInTheTreeIsRefusedAfterTheUserIsLookedUp(t *testing.T) {
	rooted := func(treeType string) func(*testing.T, *writerEnv) {
		return func(t *testing.T, env *writerEnv) { mustAddRoot(t, env, treeType) }
	}
	absent := func(user, parent string, position *int) PlaceRequest {
		r := placeRequest(user, position)
		r.ParentID, r.SponsorID = parent, writerAbsentSponsor
		return r
	}
	for name, tc := range map[string]struct {
		setup func(*testing.T, *writerEnv)
		req   PlaceRequest
		want  string
	}{
		"a new user with a parent":                {rooted(treeTypeUnilevel), absent(writerChild, writerRoot, nil), "SPONSOR_NOT_IN_TREE"},
		"a new user by spillover":                 {rooted(treeTypeMatrix), absent(writerChild, "", nil), "SPONSOR_NOT_IN_TREE"},
		"a new user under an absent parent":       {rooted(treeTypeUnilevel), absent(writerChild, writerOther, nil), "SPONSOR_NOT_IN_TREE"},
		"a new user in a tree with no root":       {rejectedMatrixRoot, absent(writerChild, writerRoot, intPtr(0)), "SPONSOR_NOT_IN_TREE"},
		"a new user under a sponsor in the tank":  {tankSAndX, spillRequest(writerChild, fromTankS), "SPONSOR_NOT_IN_TREE"},
		"a new user who names themselves sponsor": {rooted(treeTypeMatrix), spillRequest(writerChild, writerChild), "SPONSOR_NOT_IN_TREE"},
		"a tanked user with a parent":             {tankSAndX, absent(fromTankS, writerRoot, intPtr(0)), "USER_IN_HOLDING_TANK"},
		"a tanked user by spillover":              {tankSAndX, absent(fromTankS, "", nil), "USER_IN_HOLDING_TANK"},
		"a placed user with a parent":             {rooted(treeTypeUnilevel), absent(writerRoot, writerRoot, nil), "USER_ALREADY_EXISTS"},
		"a placed user by spillover":              {rooted(treeTypeMatrix), absent(writerRoot, "", nil), "USER_NOT_FOUND"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			tc.setup(t, env)
			before := readWritten(t, env.events, env.store)
			w, engine := env.writer()

			_, err := w.Place(context.Background(), tc.req)

			require.ErrorContains(t, err, tc.want)
			assert.Equal(t, before, readWritten(t, env.events, env.store), "stream, rows, tank and projected version")
			if tc.want != policyCodeSponsorNotInTree {
				return
			}
			requireRefusal(t, err, policyCodeSponsorNotInTree)
			require.EqualError(t, err, "place "+tc.req.UserID+" in tree "+writerTree+": placement policy refused [SPONSOR_NOT_IN_TREE]: sponsor "+
				tc.req.SponsorID+" is not in the tree; nothing was appended to stream tree-"+writerTree)
			assert.Empty(t, engine.checkedSteps)
		})
	}
}

// placeReadFailingStore fails every GetNode of user with err.
type placeReadFailingStore struct {
	*MemoryTreeStore
	user string
	err  error
}

func (s *placeReadFailingStore) GetNode(ctx context.Context, treeID, userID string) (*TreeNodeRow, error) {
	if userID == s.user {
		return nil, s.err
	}
	return s.MemoryTreeStore.GetNode(ctx, treeID, userID)
}

func TestTreeWriterPlace_AFailedReadOfTheUserOrSponsorIsNotARefusal(t *testing.T) {
	for name, req := range map[string]PlaceRequest{
		"with a parent": placeRequest(writerChild, intPtr(0)),
		"by spillover":  spillRequest(writerChild, writerAbsentSponsor),
	} {
		for _, unread := range []string{writerChild, writerAbsentSponsor} {
			t.Run(name+", "+unread, func(t *testing.T) {
				env := newWriterEnv()
				mustAddRoot(t, env, treeTypeMatrix)
				store := &placeReadFailingStore{MemoryTreeStore: env.store, user: unread, err: errors.New("connection reset by peer")}
				w := NewTreeWriter(env.events, store, env.snapshots, newFakeWriterEngine(), env.locker)
				req.SponsorID = writerAbsentSponsor

				_, err := w.Place(context.Background(), req)

				require.EqualError(t, err, "place "+writerChild+" in tree "+writerTree+": read whether "+unread+
					" is in the tree: connection reset by peer; nothing was appended")
				assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 1)
			})
		}
	}
}
