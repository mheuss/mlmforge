package networkengine

import (
	"cmp"
	"fmt"
	"slices"
)

// v1StreamChooser takes the stream the request names, or picks one of the sponsor's open seats.
type v1StreamChooser struct {
	choiceAllowed bool
	pick          func(open []StreamSeat) StreamSeat
}

func (c v1StreamChooser) ChooseStream(sponsor StreamlinePerson, chosen *uint32, held StreamLookup) (uint32, error) {
	if chosen != nil {
		if err := c.checkChosen(sponsor, *chosen, held); err != nil {
			return 0, err
		}
		return *chosen, nil
	}
	seats := slices.DeleteFunc(slices.Clone(sponsor.Streams), StreamSeat.withheld)
	if len(seats) == 0 {
		return 0, refusedAs(RefusalNoStreamAvailable, fmt.Errorf("sponsor %s has no open stream", sponsor.UserID))
	}
	return c.pick(seats).ID, nil
}

// checkChosen refuses a named stream that sponsor cannot recruit into.
func (c v1StreamChooser) checkChosen(sponsor StreamlinePerson, streamID uint32, held StreamLookup) error {
	if !c.choiceAllowed {
		return refusedAs(RefusalStreamChoiceNotAllowed, fmt.Errorf("the request names stream %d; this streamline does not let a request choose", streamID))
	}
	i := slices.IndexFunc(sponsor.Streams, func(s StreamSeat) bool { return s.ID == streamID })
	if i >= 0 {
		if sponsor.Streams[i].withheld() {
			return refusedAs(RefusalStreamFrozenForSponsor, fmt.Errorf("stream %d is frozen for sponsor %s", streamID, sponsor.UserID))
		}
		return nil
	}
	found, err := held.HasStream(streamID)
	switch {
	case err != nil:
		return err
	case !found:
		return refusedAs(RefusalStreamNotFound, fmt.Errorf("stream %d is not in the streamline", streamID))
	}
	return refusedAs(RefusalSponsorNotInStream, fmt.Errorf("sponsor %s is not in stream %d", sponsor.UserID, streamID))
}

// firstSeat returns the seat taken first.
func firstSeat(open []StreamSeat) StreamSeat { return open[0] }

// smallestStream returns the seat in the stream with the fewest people. A tie goes to the seat taken first.
func smallestStream(open []StreamSeat) StreamSeat {
	return slices.MinFunc(open, func(a, b StreamSeat) int { return cmp.Compare(a.MemberCount, b.MemberCount) })
}
