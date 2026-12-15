package networkengine

import (
	"fmt"
	"slices"
)

// v1TankSponsors climbs the recorded sponsor history to the first sponsor still in the tree.
type v1TankSponsors struct{}

func (v1TankSponsors) ChooseTankSponsor(m TreeMembership, h SponsorHistory, userID string) (string, error) {
	walked := []string{userID}
	for cur := userID; ; {
		sponsor, found, err := h.SponsorOf(cur)
		if err != nil {
			return "", fmt.Errorf("choose the sponsor of %s: read the recorded sponsor of %s: %w", userID, cur, err)
		}
		if !found {
			return "", &PolicyRefusal{Code: policyCodeNoSurvivingSponsor, Message: fmt.Sprintf(
				"user %s has no sponsor in the tree: the climb reached %s, which has no recorded sponsor; the users walked were %v",
				userID, cur, walked)}
		}
		if slices.Contains(walked, sponsor) {
			return "", fmt.Errorf("choose the sponsor of %s: the recorded sponsor of %s is %s, which the climb already walked; the users walked were %v",
				userID, cur, sponsor, walked)
		}
		in, err := m.InTree(sponsor)
		if err != nil {
			return "", fmt.Errorf("choose the sponsor of %s: read whether %s is in the tree: %w", userID, sponsor, err)
		}
		if in {
			return sponsor, nil
		}
		walked = append(walked, sponsor)
		cur = sponsor
	}
}
