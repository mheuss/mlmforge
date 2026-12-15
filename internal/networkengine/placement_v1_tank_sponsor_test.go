package networkengine

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mapHistory records one sponsor per user.
type mapHistory map[string]string

func (h mapHistory) SponsorOf(userID string) (string, bool, error) {
	s, ok := h[userID]
	return s, ok, nil
}

// mapMembership lists the users in the tree.
type mapMembership map[string]bool

func (m mapMembership) InTree(userID string) (bool, error) { return m[userID], nil }

// failingHistory fails every read.
type failingHistory struct{ err error }

func (h failingHistory) SponsorOf(string) (string, bool, error) { return "", false, h.err }

// failingAfterHistory answers from known and fails for any other user.
type failingAfterHistory struct {
	known mapHistory
	err   error
}

func (h failingAfterHistory) SponsorOf(userID string) (string, bool, error) {
	if s, ok := h.known[userID]; ok {
		return s, true, nil
	}
	return "", false, h.err
}

// failingMembership fails every read.
type failingMembership struct{ err error }

func (m failingMembership) InTree(string) (bool, error) { return false, m.err }

func TestV1TankSponsors_ReturnsTheRecordedSponsorWhenTheyAreInTheTree(t *testing.T) {
	got, err := v1TankSponsors{}.ChooseTankSponsor(mapMembership{"s": true}, mapHistory{"u": "s"}, "u")

	require.NoError(t, err)
	assert.Equal(t, "s", got)
}

func TestV1TankSponsors_ClimbsPastEverySponsorNotInTheTree(t *testing.T) {
	h := mapHistory{"u": "s", "s": "g", "g": "r"}

	got, err := v1TankSponsors{}.ChooseTankSponsor(mapMembership{"r": true}, h, "u")

	require.NoError(t, err)
	assert.Equal(t, "r", got)
}

func TestV1TankSponsors_RefusesWhenTheClimbReachesAUserWithNoRecordedSponsor(t *testing.T) {
	_, err := v1TankSponsors{}.ChooseTankSponsor(mapMembership{}, mapHistory{"u": "s"}, "u")

	requireRefusal(t, err, policyCodeNoSurvivingSponsor,
		"user u has no sponsor in the tree", "the climb reached s, which has no recorded sponsor", "[u s]")
}

func TestV1TankSponsors_RefusesAUserWithNoRecordedSponsor(t *testing.T) {
	_, err := v1TankSponsors{}.ChooseTankSponsor(mapMembership{"r": true}, mapHistory{}, "u")

	requireRefusal(t, err, policyCodeNoSurvivingSponsor, "the climb reached u, which has no recorded sponsor", "[u]")
}

func TestV1TankSponsors_RefusesASponsorHistoryThatLoops(t *testing.T) {
	for name, tc := range map[string]struct {
		h    mapHistory
		want string
	}{
		"back to an earlier sponsor": {mapHistory{"u": "s", "s": "g", "g": "s"},
			"the recorded sponsor of g is s, which the climb already walked; the users walked were [u s g]"},
		"back to the user": {mapHistory{"u": "u"},
			"the recorded sponsor of u is u, which the climb already walked; the users walked were [u]"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := v1TankSponsors{}.ChooseTankSponsor(mapMembership{}, tc.h, "u")

			require.Error(t, err)
			var refusal *PolicyRefusal
			assert.False(t, errors.As(err, &refusal), "a loop is not a policy refusal")
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

func TestV1TankSponsors_PassesAReadFailureThroughNamingTheUserRead(t *testing.T) {
	boom := errors.New("boom")

	_, histErr := v1TankSponsors{}.ChooseTankSponsor(mapMembership{}, failingHistory{boom}, "u")
	_, memberErr := v1TankSponsors{}.ChooseTankSponsor(failingMembership{boom}, mapHistory{"u": "s"}, "u")

	require.ErrorIs(t, histErr, boom)
	assert.ErrorContains(t, histErr, "read the recorded sponsor of u")
	require.ErrorIs(t, memberErr, boom)
	assert.ErrorContains(t, memberErr, "read whether s is in the tree")
}

func TestV1TankSponsors_AReadFailurePartWayUpNamesTheUserTheClimbReached(t *testing.T) {
	boom := errors.New("boom")
	h := failingAfterHistory{known: mapHistory{"u": "s"}, err: boom}

	_, err := v1TankSponsors{}.ChooseTankSponsor(mapMembership{}, h, "u")

	require.ErrorIs(t, err, boom)
	assert.ErrorContains(t, err, "choose the sponsor of u: read the recorded sponsor of s: boom")
}
