package networkengine

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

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

// acceptingStreamline accepts every change.
type acceptingStreamline struct{ StreamlineEngine }

func (acceptingStreamline) ApplyStreamChange(context.Context, string, []StreamStep, string) error {
	return nil
}

// slowStreamlineStore records how long ProjectChange may take, and uses all of it.
type slowStreamlineStore struct {
	StreamlineStore
	limit time.Duration
}

func (s *slowStreamlineStore) ProjectChange(ctx context.Context, _ string, _ []StreamStep, _ int64) error {
	if deadline, ok := ctx.Deadline(); ok {
		s.limit = time.Until(deadline)
		<-ctx.Done()
	}
	return errStopped
}

func TestStreamlineKind_AProjectionHasADeadlineThatGrowsWithTheChange(t *testing.T) {
	one := testUserUUID(1)
	for name, tc := range map[string]struct {
		step  StreamStep
		limit time.Duration
		rows  string
	}{
		"a leave":        {StreamStep{Kind: StreamStepLeave, UserID: one}, 5*time.Second + 100*time.Microsecond, "1 rows"},
		"many streams":   {StreamStep{Kind: StreamStepOpenStreams, FirstStreamID: 1, Count: 65_536, OwnerID: &one, CreatedAt: 10}, 18*time.Second + 107300*time.Microsecond, "131073 rows"},
		"listed people":  {StreamStep{Kind: StreamStepSetSponsor, UserIDs: []string{one, testUserUUID(2)}}, 5*time.Second + 300*time.Microsecond, "3 rows"},
		"listed streams": {StreamStep{Kind: StreamStepCloseStreams, StreamIDs: []uint32{1, 2, 3}}, 5*time.Second + 400*time.Microsecond, "4 rows"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store := &slowStreamlineStore{}
				event := savedEvent(t, EventTypeStreamlineChanged, 2, changeOf(tc.step), nil)

				err := streamlineKind{store: store, engine: acceptingStreamline{}}.project(context.Background(), streamlineSettings(), event)

				assert.Equal(t, tc.limit, store.limit)
				require.ErrorContains(t, err, "the projection's "+tc.limit.String()+" deadline, for about "+tc.rows+", ended")
				require.ErrorIs(t, err, context.DeadlineExceeded)
				require.ErrorIs(t, err, errStopped)
			})
		})
	}
}

func TestStreamlineReplay_RefusesARejectionOfCreatedDirectlyAfterIt(t *testing.T) {
	ctx := context.Background()
	events := platform.NewMemoryEventStore()
	created := appendStreamlineEvent(t, events, EventTypeStreamlineCreated, createdPayload())
	appendStreamlineEvent(t, events, EventTypeStreamlineEventRejected, streamlineRejectionOf(created))

	_, err := streamlineKind{events: events}.replay(ctx, historyStructure, streamlineSettings(), 1, 2, nil)

	require.ErrorContains(t, err, `expected a rejection of a streamline event type that can be rejected; observed a rejection of type "streamline.created"`)
}

func TestStreamlineKind_ReportsTheProgressOfAReplay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		events := platform.NewMemoryEventStore()
		appendStreamlineEvent(t, events, EventTypeStreamlineCreated, createdPayload())
		var got []string
		report := func(p ReplayProgress) { got = append(got, p.String()) }

		_, err := streamlineKind{events: slowReadEvents{events}}.replay(context.Background(), historyStructure, streamlineSettings(), 1, 1, report)

		require.NoError(t, err)
		assert.Equal(t, []string{"replaying streamline " + historyStructure + ": reached version 0, target version 1"}, got)
	})
}
