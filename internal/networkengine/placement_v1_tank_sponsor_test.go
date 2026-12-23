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

// mapTank lists the users in the holding tank.
type mapTank map[string]bool

func (m mapTank) InTank(userID string) (bool, error) { return m[userID], nil }

// failingTank fails every read.
type failingTank struct{ err error }

func (m failingTank) InTank(string) (bool, error) { return false, m.err }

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
	got, err := v1TankSponsors{}.ChooseTankSponsor(mapMembership{"s": true}, mapTank{}, mapHistory{"u": "s"}, "u", false)

	require.NoError(t, err)
	assert.Equal(t, "s", got)
}

func TestV1TankSponsors_ClimbsPastEverySponsorNotInTheTree(t *testing.T) {
	h := mapHistory{"u": "s", "s": "g", "g": "r"}

	got, err := v1TankSponsors{}.ChooseTankSponsor(mapMembership{"r": true}, mapTank{}, h, "u", false)

	require.NoError(t, err)
	assert.Equal(t, "r", got)
}

func TestV1TankSponsors_RefusesAtTheFirstSponsorWaitingInTheTank(t *testing.T) {
	h := mapHistory{"u": "s", "s": "g", "g": "k", "k": "r"}
	for name, tc := range map[string]struct {
		tank mapTank
		want string
	}{
		"the direct sponsor": {mapTank{"s": true, "g": true},
			"the recorded sponsor of user u is s, who has an active holding-tank entry, and the request does not skip a waiting sponsor"},
		"past one departed sponsor": {mapTank{"g": true},
			"the climb up the recorded sponsors started at user u, passed s (not in the tree), and reached sponsor g, " +
				"who has an active holding-tank entry, and the request does not skip a waiting sponsor"},
		"past two departed sponsors": {mapTank{"k": true},
			"the climb up the recorded sponsors started at user u, passed s, g (not in the tree), and reached sponsor k, " +
				"who has an active holding-tank entry, and the request does not skip a waiting sponsor"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := v1TankSponsors{}.ChooseTankSponsor(mapMembership{"r": true}, tc.tank, h, "u", false)

			var refusal *PolicyRefusal
			require.ErrorAs(t, err, &refusal)
			assert.Equal(t, &PolicyRefusal{Code: policyCodeSponsorInHoldingTank, Message: tc.want}, refusal)
		})
	}
}

func TestV1TankSponsors_SkipsEveryWaitingSponsorWhenAsked(t *testing.T) {
	h := mapHistory{"u": "s", "s": "g", "g": "r"}

	got, err := v1TankSponsors{}.ChooseTankSponsor(mapMembership{"r": true}, mapTank{"s": true, "g": true}, h, "u", true)

	require.NoError(t, err)
	assert.Equal(t, "r", got)
}

func TestV1TankSponsors_ASponsorInTheTreeIsChosenBelowAWaitingOne(t *testing.T) {
	h := mapHistory{"u": "s", "s": "g"}

	got, err := v1TankSponsors{}.ChooseTankSponsor(mapMembership{"s": true}, mapTank{"g": true}, h, "u", false)

	require.NoError(t, err)
	assert.Equal(t, "s", got)
}

func TestV1TankSponsors_AFailedTankReadIsNotARefusal(t *testing.T) {
	boom := errors.New("boom")

	_, err := v1TankSponsors{}.ChooseTankSponsor(mapMembership{}, failingTank{boom}, mapHistory{"u": "s"}, "u", false)

	require.ErrorIs(t, err, boom)
	assert.ErrorContains(t, err, "choose the sponsor of u: read whether s is in the holding tank: boom")
	var refusal *PolicyRefusal
	assert.False(t, errors.As(err, &refusal), "a policy refusal in %v", err)
}

func TestV1TankSponsors_RefusesWhenTheClimbReachesAUserWithNoRecordedSponsor(t *testing.T) {
	_, err := v1TankSponsors{}.ChooseTankSponsor(mapMembership{}, mapTank{}, mapHistory{"u": "s"}, "u", false)

	requireRefusal(t, err, policyCodeNoSurvivingSponsor,
		"user u has no sponsor in the tree", "the climb reached s, which has no recorded sponsor", "[u s]")
}

func TestV1TankSponsors_RefusesAUserWithNoRecordedSponsor(t *testing.T) {
	_, err := v1TankSponsors{}.ChooseTankSponsor(mapMembership{"r": true}, mapTank{}, mapHistory{}, "u", false)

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
			_, err := v1TankSponsors{}.ChooseTankSponsor(mapMembership{}, mapTank{}, tc.h, "u", false)

			require.Error(t, err)
			var refusal *PolicyRefusal
			assert.False(t, errors.As(err, &refusal), "a loop is not a policy refusal")
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

func TestV1TankSponsors_PassesAReadFailureThroughNamingTheUserRead(t *testing.T) {
	boom := errors.New("boom")

	_, histErr := v1TankSponsors{}.ChooseTankSponsor(mapMembership{}, mapTank{}, failingHistory{boom}, "u", false)
	_, memberErr := v1TankSponsors{}.ChooseTankSponsor(failingMembership{boom}, mapTank{}, mapHistory{"u": "s"}, "u", false)

	require.ErrorIs(t, histErr, boom)
	assert.ErrorContains(t, histErr, "read the recorded sponsor of u")
	require.ErrorIs(t, memberErr, boom)
	assert.ErrorContains(t, memberErr, "read whether s is in the tree")
}

func TestV1TankSponsors_AReadFailurePartWayUpNamesTheUserTheClimbReached(t *testing.T) {
	boom := errors.New("boom")
	h := failingAfterHistory{known: mapHistory{"u": "s"}, err: boom}

	_, err := v1TankSponsors{}.ChooseTankSponsor(mapMembership{}, mapTank{}, h, "u", false)

	require.ErrorIs(t, err, boom)
	assert.ErrorContains(t, err, "choose the sponsor of u: read the recorded sponsor of s: boom")
}
