package networkengine

import "fmt"

// nearestSurvivor climbs the sponsor chain above from, starting at first, and
// returns the first sponsor who is not leaving, or "" when there is none. walked
// lists the leaving sponsors it passed.
func nearestSurvivor(from, first string, leaving map[string]bool, sponsorOf func(id string) (sponsor string, found bool)) (sponsor string, walked []string, err error) {
	seen := map[string]bool{from: true}
	for cur := first; cur != ""; {
		if seen[cur] {
			return "", walked, fmt.Errorf("choose sponsor: the sponsor chain from %s reaches %s twice", from, cur)
		}
		if !leaving[cur] {
			return cur, walked, nil
		}
		seen[cur] = true
		walked = append(walked, cur)
		next, found := sponsorOf(cur)
		if !found {
			return "", walked, fmt.Errorf("choose sponsor: sponsor %s on the chain from %s is not in the view", cur, from)
		}
		cur = next
	}
	return "", walked, nil
}
