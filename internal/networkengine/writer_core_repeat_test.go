package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mlmforge/mlmforge/internal/platform"
)

const (
	boxRequest = "11111111-2222-4333-8444-555555555555"
	// boxRequestEvent is the ID of the event boxRequest saves.
	boxRequestEvent = "dbf7c8ee-17cc-5b47-b857-10aef30170ea"
	boxStream       = "box-" + boxID
)

func TestRequestEventID_NeverChanges(t *testing.T) {
	assert.Equal(t, boxRequestEvent, requestEventID(uuid.MustParse(boxRequest)))
}

func TestNewRepeatCheck_GivesEverySpellingOfARequestIDOneEventID(t *testing.T) {
	const canonical = "abcdef01-2222-4333-8444-555555555555"
	for _, spelling := range []string{
		canonical, "ABCDEF01-2222-4333-8444-555555555555", "{abcdef01-2222-4333-8444-555555555555}",
		"urn:uuid:abcdef01-2222-4333-8444-555555555555", "abcdef01222243338444555555555555",
	} {
		repeat, err := newRepeatCheck(spelling, nil)

		require.NoError(t, err, spelling)
		assert.Equal(t, canonical, repeat.requestID, spelling)
		assert.Equal(t, "8f7b598b-f549-52bb-9d0a-c8fc9e4c792b", repeat.eventID, spelling)
	}
}

func TestNewRepeatCheck_RefusesAnIDItCannotUse(t *testing.T) {
	for id, want := range map[string]string{
		"nope":          `request_id "nope" is not a UUID`,
		nilUserID:       "request_id is the nil UUID",
		boxRequestEvent: "request_id " + boxRequestEvent + " is a version 5 UUID, which looks like an event ID; nothing was appended",
	} {
		_, err := newRepeatCheck(id, nil)

		requireCode(t, err, RefusalInvalidRequest)
		assert.ErrorContains(t, err, want)
	}
}

func TestFirstDifference_NamesTheFirstFieldThatIsNotTheSame(t *testing.T) {
	same := requestField{"item", "a", "a"}

	assert.Empty(t, firstDifference())
	assert.Empty(t, firstDifference(same))
	assert.Equal(t, `that request has size "1" and this one has ""`,
		firstDifference(same, requestField{"size", "1", ""}, requestField{"color", "red", "blue"}))
}

// requestItem adds item to the box through a fresh core, for boxRequest.
func requestItem(t *testing.T, env *boxEnv, item string) (WriteResult, *boxEngine, error) {
	t.Helper()
	return requestItemIn(context.Background(), t, env, item)
}

func requestItemIn(ctx context.Context, t *testing.T, env *boxEnv, item string) (WriteResult, *boxEngine, error) {
	t.Helper()
	c, engine := env.core()
	repeat, err := newRepeatCheck(boxRequest, func(saved platform.Event) (string, error) {
		var p boxPayload
		err := json.Unmarshal(saved.Payload, &p)
		return firstDifference(requestField{"item", p.Item, item}), err
	})
	require.NoError(t, err)
	res, err := c.write(ctx, structureWrite[string]{
		id: uuid.MustParse(boxID),
		build: func(string) (platform.NewEvent, writeCheck, error) {
			return boxEvent(t, boxChanged, boxPayload{Item: item}), func(context.Context) error { return nil }, nil
		},
		repeat: repeat,
	})
	return res, engine, err
}

// saveRequest appends the event boxRequest saves for item, without projecting it.
func (e *boxEnv) saveRequest(t *testing.T, stream string, expected int64, item string) platform.Event {
	t.Helper()
	event := boxEvent(t, boxChanged, boxPayload{Item: item})
	event.ID = boxRequestEvent
	require.NoError(t, e.events.Append(context.Background(), stream, expected, []platform.NewEvent{event}))
	return lastEvent(t, e.events, stream)
}

func TestWriterCore_ARequestIsSavedOnce(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")

	first, _, err := requestItem(t, env, "b")
	require.NoError(t, errors.Join(err, first.ProjectionErr))
	assert.Equal(t, WriteResult{Stream: boxStream, EventID: boxRequestEvent, Version: 3}, first)
	newer, err := writeItem(t, env, "c", nil)
	require.NoError(t, errors.Join(err, newer.ProjectionErr))
	env.store.projectionCalls = nil

	again, engine, err := requestItem(t, env, "b")

	require.NoError(t, err)
	assert.Equal(t, WriteResult{Stream: boxStream, EventID: boxRequestEvent, Version: 3, AlreadySaved: true}, again)
	assert.Len(t, streamEvents(t, env.events, boxStream), 4)
	assert.Equal(t, []string{"a", "b", "c"}, env.store.items)
	assert.Empty(t, env.store.projectionCalls)
	assert.Empty(t, engine.boxes, "the box was loaded")
}

func TestWriterCore_ARequestIDUsedForSomethingElseIsRefused(t *testing.T) {
	other := "box-" + testUserUUID(1)
	for name, tc := range map[string]struct {
		stream   string
		expected int64
		want     string
	}{
		"another item": {boxStream, 2, "request ID " + boxRequest + " saved event " + boxRequestEvent + " at version 3 of stream " + boxStream +
			`, and that request has item "x" and this one has "b"; nothing was appended`},
		"another box": {other, 0, "request ID " + boxRequest + " saved event " + boxRequestEvent + " at version 1 of stream " + other +
			", and this request is for stream " + boxStream + "; nothing was appended"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newBoxEnv()
			env.fill(t, "a")
			saved := env.saveRequest(t, tc.stream, tc.expected, "x")

			res, _, err := requestItem(t, env, "b")

			requireCode(t, err, RefusalRequestIDReused)
			require.EqualError(t, err, tc.want)
			assert.Equal(t, WriteResult{Stream: boxStream}, res)
			assert.Equal(t, saved, lastEvent(t, env.events, tc.stream))
		})
	}
}

func TestWriterCore_ARequestWhoseEventWasRejectedIsRefused(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")
	rejection := env.save(t, boxRejected, boxRejectionOf(env.saveRequest(t, boxStream, 2, "b")))

	res, _, err := requestItem(t, env, "b")

	requireCode(t, err, RefusalRequestRejected)
	require.EqualError(t, err, "request ID "+boxRequest+" saved event "+boxRequestEvent+" at version 3 of stream "+boxStream+
		", and event "+rejection.ID+" rejected it; nothing was appended. Send the request with a new request ID to try again")
	assert.Equal(t, WriteResult{Stream: boxStream}, res)
	assert.Equal(t, rejection, lastEvent(t, env.events, boxStream))
}

func TestWriterCore_ARepeatDoesNotTrustARejectionOfAnotherEvent(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")
	created := streamEvents(t, env.events, boxStream)[0]
	env.saveRequest(t, boxStream, 2, "b")
	env.save(t, boxRejected, boxRejectionOf(created))

	_, _, err := requestItem(t, env, "b")

	requireCode(t, err, "")
	require.ErrorContains(t, err, "names rejected version 1, not 3")
}

func TestWriterCore_ARepeatAppliesAnEventThatWasNotApplied(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")
	env.saveRequest(t, boxStream, 2, "b")

	res, _, err := requestItem(t, env, "b")

	require.NoError(t, err)
	assert.Equal(t, WriteResult{Stream: boxStream, EventID: boxRequestEvent, Version: 3, AlreadySaved: true,
		CaughtUp: &CaughtUpEvent{EventID: boxRequestEvent, Version: 3, Type: boxChanged}}, res)
	assert.Equal(t, []string{"a", "b"}, env.store.items)
	assert.Len(t, streamEvents(t, env.events, boxStream), 3)
}

func TestWriterCore_ARepeatThatCannotApplyItsEventSaysItIsSaved(t *testing.T) {
	for name, tc := range map[string]struct {
		items  []string
		behind func(t *testing.T, env *boxEnv)
		want   func(t *testing.T, err error)
	}{
		"the event does not apply": {[]string{"a", "a", "a"}, func(*testing.T, *boxEnv) {}, func(t *testing.T, err error) {
			require.ErrorIs(t, err, errBoxFull)
		}},
		"the store is several events behind": {[]string{"a"}, func(t *testing.T, env *boxEnv) {
			env.save(t, boxChanged, boxPayload{Item: "c"})
		}, func(t *testing.T, err error) {
			var moved *StreamMovedError
			require.ErrorAs(t, err, &moved)
		}},
		"the rows cannot be read": {[]string{"a"}, func(_ *testing.T, env *boxEnv) { env.store.goodReads, env.store.readErr = 1, errStopped },
			func(t *testing.T, err error) { require.ErrorIs(t, err, errStopped) }},
	} {
		t.Run(name, func(t *testing.T) {
			env := newBoxEnv()
			env.fill(t, tc.items...)
			projected := env.store.version
			env.saveRequest(t, boxStream, projected, "b")
			tc.behind(t, env)
			before := streamEvents(t, env.events, boxStream)

			res, _, err := requestItem(t, env, "b")

			require.NoError(t, err)
			tc.want(t, res.ProjectionErr)
			require.ErrorContains(t, res.ProjectionErr, "bring the store level with event "+boxRequestEvent)
			assert.Equal(t, &ProjectionObservation{Version: projected, Found: true, Err: env.store.readErr}, res.Observed)
			assert.True(t, res.AlreadySaved)
			assert.Equal(t, boxRequestEvent, res.EventID)
			assert.Equal(t, projected+1, res.Version)
			assert.Equal(t, before, streamEvents(t, env.events, boxStream))
		})
	}
}

// eventReads counts the reads by ID, and fails those after the first good ones.
type eventReads struct {
	platform.EventStore
	count, good int
}

func (e *eventReads) ReadEvent(ctx context.Context, id string) (*platform.Event, error) {
	e.count++
	if e.count > e.good {
		return nil, errStopped
	}
	return e.EventStore.ReadEvent(ctx, id)
}

func TestWriterCore_ANewRequestMakesOneReadByID(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")
	reads := &eventReads{EventStore: env.events, good: 1}
	env.events = reads

	res, _, err := requestItem(t, env, "b")

	require.NoError(t, errors.Join(err, res.ProjectionErr))
	assert.Equal(t, 1, reads.count)
}

func TestWriterCore_AWriteWithNoRepeatCheckKeepsItsOwnEventID(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")
	reads := &eventReads{EventStore: env.events}
	env.events = reads
	event := boxEvent(t, boxChanged, boxPayload{Item: "b"})

	res, err := planned(t, env, func() (platform.NewEvent, writeCheck, error) { return event, nil, nil })

	require.NoError(t, errors.Join(err, res.ProjectionErr))
	assert.Equal(t, event.ID, res.EventID)
	assert.Zero(t, reads.count)
}

func TestWriterCore_AFailedReadByIDSavesNothing(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")
	env.events = &eventReads{EventStore: env.events}

	res, _, err := requestItem(t, env, "b")

	require.ErrorIs(t, err, errStopped)
	require.ErrorContains(t, err, "read event "+boxRequestEvent+", which request "+boxRequest+" would have saved; nothing was appended")
	assert.Equal(t, WriteResult{Stream: boxStream}, res)
	assert.Len(t, streamEvents(t, env.events, boxStream), 2)
}
