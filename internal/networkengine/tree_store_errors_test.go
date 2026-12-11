package networkengine

import (
	"errors"
	"testing"
)

// Each sentinel below is a branch the consumer picks between. Two holding the
// same text would read as one condition in a log and tell an operator the wrong
// thing about which write was refused.
func TestTreeStoreSentinelsAreDistinct(t *testing.T) {
	sentinels := map[string]error{
		"ErrNodeAlreadyProjected": ErrNodeAlreadyProjected,
		"ErrActiveUserConflict":   ErrActiveUserConflict,
		"ErrSlotConflict":         ErrSlotConflict,
		"ErrReplayedPlacement":    ErrReplayedPlacement,
		"ErrRootConflict":         ErrRootConflict,
		"ErrInsertCarriesRemoval": ErrInsertCarriesRemoval,
		"ErrTankConflict":         ErrTankConflict,
	}

	seen := make(map[string]string, len(sentinels))
	for name, err := range sentinels {
		if err == nil {
			t.Fatalf("%s is nil", name)
		}
		if other, dup := seen[err.Error()]; dup {
			t.Fatalf("%s and %s share the message %q", name, other, err.Error())
		}
		seen[err.Error()] = name
	}

	for name, err := range sentinels {
		for otherName, other := range sentinels {
			if name == otherName {
				continue
			}
			if errors.Is(err, other) {
				t.Fatalf("errors.Is(%s, %s) is true; the branches cannot be told apart", name, otherName)
			}
		}
	}
}
