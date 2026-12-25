package networkengine

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mlmforge/mlmforge/internal/platform"
)

var errStopped = errors.New("stopped by the test")

func TestStreamlineKind_WhatShowsAnEventCannotApply(t *testing.T) {
	last := platform.Event{ID: testNodeUUID(1), Version: 3, Type: EventTypeStreamlineChanged}
	failed := func(eventID string, err error) error { return &CatchUpFailedError{EventID: eventID, Err: err} }
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"a refused step":              {failed(last.ID, &EngineError{Code: engineCodeChangeStepRefused}), true},
		"a refused final state":       {failed(last.ID, &EngineError{Code: engineCodeChangeFinalStateRefused}), true},
		"an event it cannot read":     {failed(last.ID, unprojectable(errStopped)), true},
		"another event's refusal":     {failed(testNodeUUID(2), &EngineError{Code: engineCodeChangeStepRefused}), false},
		"another engine error":        {failed(last.ID, &EngineError{Code: engineCodeTreeUnusable}), false},
		"a failed projection":         {failed(last.ID, errStopped), false},
		"a refusal during the replay": {&TreeReplayError{FailedEventID: last.ID, Err: &EngineError{Code: engineCodeChangeStepRefused}}, false},
	} {
		got, err := streamlineKind{}.cannotApply(context.Background(), historyStructure, streamlineSettings(), last, tc.err)
		require.NoError(t, err)
		assert.Equal(t, tc.want, got, name)
	}
}

func TestStreamlineReplay_RefusesARejectionOfCreatedDirectlyAfterIt(t *testing.T) {
	ctx := context.Background()
	events := platform.NewMemoryEventStore()
	created := appendStreamlineEvent(t, events, EventTypeStreamlineCreated, createdPayload())
	appendStreamlineEvent(t, events, EventTypeStreamlineEventRejected, streamlineRejectionOf(created))

	_, err := streamlineKind{events: events}.replay(ctx, historyStructure, streamlineSettings(), 1, 2)

	require.ErrorContains(t, err, `expected a rejection of a streamline event type that can be rejected; observed a rejection of type "streamline.created"`)
}
