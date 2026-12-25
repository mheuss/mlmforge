package networkengine

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// boxID is the ID of a box, a made-up kind of structure.
const boxID = "7b0c1f64-6a55-4c0e-9f0e-0d4f5a3e2b11"

func TestStructureNoun_TheEmptyNounIsATrees(t *testing.T) {
	assert.Equal(t, "tree", treeNoun.String())
	assert.Equal(t, TreeStreamName(writerTree), treeNoun.stream(writerTree))
	assert.Equal(t, "box-"+writerTree, structureNoun("box").stream(writerTree))
}

func TestStructureErrors_NameTheirKind(t *testing.T) {
	boom := errors.New("boom")
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"catch-up": {&CatchUpFailedError{TreeID: boxID, EventID: "e", Version: 3, Type: "t", Err: boom, noun: "box"},
			"in stream box-" + boxID},
		"lock wait": {&TreeLockWaitError{TreeID: boxID, Waited: time.Second, Err: boom, noun: "box"},
			"for the lock on box " + boxID},
		"missing projection": {&ProjectionMissingError{TreeID: boxID, LastVersion: 3, noun: "box"},
			"box " + boxID + " has no projection row and stream box-" + boxID},
		"moved stream": {&StreamMovedError{TreeID: boxID, LoadedVersion: 1, LastVersion: 3, noun: "box"},
			"box " + boxID + " had projected version 1 before its load, and stream box-" + boxID},
		"moved stream with no load": {&StreamMovedError{TreeID: boxID, LoadedVersion: 1, LastVersion: 3, NoLoad: true, noun: "box"},
			"box " + boxID + " has projected version 1, and stream box-" + boxID},
		"pending rejection": {&RejectionPendingError{TreeID: boxID, RejectionID: "r", Version: 3, RejectedEventID: "e", Projected: 1, Found: true, noun: "box"},
			"Run mlmforge box reject-event --box-id " + boxID},
		"replay": {&TreeReplayError{TreeID: boxID, Stage: TreeReplayStageCreate, Err: boom, noun: "box"},
			"build box " + boxID + " at stage create"},
	} {
		t.Run(name, func(t *testing.T) {
			assert.ErrorContains(t, tc.err, tc.want)
			assert.NotContains(t, tc.err.Error(), "tree")
		})
	}
}
