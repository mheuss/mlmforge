package networkengine

import (
	"fmt"
	"slices"
	"strings"
)

// v1TankSponsors climbs the recorded sponsor history to the first sponsor still
// in the tree. It refuses at a sponsor in the holding tank unless told to skip them.
type v1TankSponsors struct{}

func (v1TankSponsors) ChooseTankSponsor(m TreeMembership, t TankMembership, h SponsorHistory, userID string,
	skipWaiting bool) (string, error) {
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
		if !skipWaiting {
			waiting, err := t.InTank(sponsor)
			if err != nil {
				return "", fmt.Errorf("choose the sponsor of %s: read whether %s is in the holding tank: %w", userID, sponsor, err)
			}
			if waiting {
				return "", refuseWaitingSponsor(walked, sponsor)
			}
		}
		walked = append(walked, sponsor)
		cur = sponsor
	}
}

// refuseWaitingSponsor returns the refusal for a climb that walked the users in
// walked and then reached waiting. The first user in walked is the one being placed.
func refuseWaitingSponsor(walked []string, waiting string) *PolicyRefusal {
	reached := fmt.Sprintf("the recorded sponsor of user %s is %s", walked[0], waiting)
	if len(walked) > 1 {
		reached = fmt.Sprintf("the climb up the recorded sponsors started at user %s, passed %s (not in the tree), and reached sponsor %s",
			walked[0], strings.Join(walked[1:], ", "), waiting)
	}
	return &PolicyRefusal{Code: policyCodeSponsorInHoldingTank, Message: reached +
		", who has an active holding-tank entry, and the request does not skip a waiting sponsor"}
}
