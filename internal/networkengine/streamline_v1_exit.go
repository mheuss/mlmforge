package networkengine

// v1StreamExit closes the streams a leaver empties, and releases the others they own.
type v1StreamExit struct{}

func (v1StreamExit) PlanExit(leaver StreamlinePerson) []StreamStep {
	var emptied, released, thawed []uint32
	for _, s := range leaver.Streams {
		if s.MemberCount == 1 {
			emptied = append(emptied, s.ID)
			continue
		}
		if s.Owned {
			released = append(released, s.ID)
		}
		if s.withheld() {
			thawed = append(thawed, s.ID)
		}
	}
	var steps []StreamStep
	if len(emptied) > 0 {
		steps = append(steps, StreamStep{Kind: StreamStepCloseStreams, StreamIDs: emptied})
	}
	if len(released) > 0 {
		steps = append(steps, StreamStep{Kind: StreamStepSetOwner, StreamIDs: released})
	}
	if len(thawed) > 0 {
		steps = append(steps, StreamStep{Kind: StreamStepUnfreeze, StreamIDs: thawed})
	}
	return steps
}

// v1RecruitSponsors gives a leaver's recruits the nearest sponsor who stays.
type v1RecruitSponsors struct{}

func (v1RecruitSponsors) ChooseSponsor(leaver StreamlinePerson) (*string, error) {
	sponsor, _, err := nearestSurvivor(leaver.Recruits[0], leaver.UserID, map[string]bool{leaver.UserID: true},
		func(string) (string, bool) {
			if leaver.SponsorID == nil {
				return "", true
			}
			return *leaver.SponsorID, true
		})
	if err != nil || sponsor == "" {
		return nil, err
	}
	return &sponsor, nil
}
