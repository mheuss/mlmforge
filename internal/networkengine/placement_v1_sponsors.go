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
	var walked []string
	seen := map[string]bool{recruitID: true}
	for cur := recruit.SponsorID; cur != ""; {
		if seen[cur] {
			return "", fmt.Errorf("choose sponsor: the sponsor chain from %s reaches %s twice", recruitID, cur)
		}
		if !leaving[cur] {
			return cur, nil
		}
		seen[cur] = true
		walked = append(walked, cur)
		n, ok := v.Node(cur)
		if !ok {
			return "", fmt.Errorf("choose sponsor: sponsor %s on the chain from %s is not in the view", cur, recruitID)
		}
		cur = n.SponsorID
	}
	return "", &PolicyRefusal{Code: policyCodeSponsorlessWithRecruits,
		Message: fmt.Sprintf("recruit %s has no surviving sponsor; the leaving sponsors walked were %v", recruitID, walked)}
}
