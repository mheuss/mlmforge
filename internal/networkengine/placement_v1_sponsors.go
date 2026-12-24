package networkengine

import "fmt"

// v1Sponsors chooses the nearest surviving sponsor.
type v1Sponsors struct{}

func (v1Sponsors) ChooseSponsor(v TreeView, _ SponsorHistory, recruitID string, leaving map[string]bool) (string, error) {
	recruit, ok := v.Node(recruitID)
	if !ok {
		return "", fmt.Errorf("choose sponsor: recruit %s is not in the view", recruitID)
	}
	if recruit.SponsorID == "" {
		return "", fmt.Errorf("choose sponsor: recruit %s has no sponsor", recruitID)
	}
	sponsor, walked, err := nearestSurvivor(recruitID, recruit.SponsorID, leaving, func(id string) (string, bool) {
		n, ok := v.Node(id)
		return n.SponsorID, ok
	})
	if err != nil {
		return "", err
	}
	if sponsor == "" {
		return "", &PolicyRefusal{Code: policyCodeSponsorlessWithRecruits,
			Message: fmt.Sprintf("recruit %s has no surviving sponsor; the leaving sponsors walked were %v", recruitID, walked)}
	}
	return sponsor, nil
}
