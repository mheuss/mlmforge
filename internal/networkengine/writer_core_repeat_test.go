package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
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
	res, err := c.write(ctx, itemRequest(t, item))
	return res, engine, err
}

// itemRequest is the write that adds item to the box for boxRequest.
func itemRequest(t *testing.T, item string) structureWrite[string] {
	t.Helper()
	repeat, err := newRepeatCheck(boxRequest, func(saved platform.Event) (string, error) {
		var p boxPayload
		err := json.Unmarshal(saved.Payload, &p)
		return firstDifference(requestField{"item", p.Item, item}), err
	})
	require.NoError(t, err)
	return structureWrite[string]{
		id: uuid.MustParse(boxID),
		build: func(string) (platform.NewEvent, writeCheck, error) {
			return boxEvent(t, boxChanged, boxPayload{Item: item}), func(context.Context) error { return nil }, nil
		},
		repeat: repeat,
	}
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
	assert.Empty(t, engine.boxes, "the engine holds a box")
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
	var savedErr *SavedEventError
	assert.ErrorAs(t, err, &savedErr)
	assert.Equal(t, WriteResult{Stream: boxStream}, res)
	assert.Equal(t, rejection, lastEvent(t, env.events, boxStream))
}

func TestWriterCore_ARepeatIsAnsweredBeforeTheWriteCanBeRefused(t *testing.T) {
	for name, projected := range map[string]int64{"the store is level": 3, "the store is behind": 2} {
		t.Run(name, func(t *testing.T) {
			env := newBoxEnv()
			env.fill(t, "a")
			env.saveRequest(t, boxStream, 2, "b")
			env.store.version = projected
			op := itemRequest(t, "b")
			op.underLock = func(context.Context) (string, error) { return "", errors.New("underLock ran") }
			op.build = func(string) (platform.NewEvent, writeCheck, error) {
				return platform.NewEvent{}, nil, errors.New("build ran")
			}
			c, _ := env.core()

			res, err := c.write(context.Background(), op)

			require.NoError(t, errors.Join(err, res.ProjectionErr))
			assert.True(t, res.AlreadySaved)
			assert.Equal(t, int64(3), env.store.version)
		})
	}
}

func TestWriterCore_ARepeatWaitsForTheLock(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")
	env.saveRequest(t, boxStream, 2, "b")
	reads := &eventReads{EventStore: env.events, good: 1}
	env.events = reads
	unlock, err := env.locker.Lock(context.Background(), uuid.MustParse(boxID))
	require.NoError(t, err)
	defer func() { require.NoError(t, unlock()) }()

	res, _, err := requestItem(t, env, "b")

	var waited *TreeLockWaitError
	require.ErrorAs(t, err, &waited)
	assert.Equal(t, WriteResult{Stream: boxStream}, res)
	assert.Zero(t, reads.count)
}

// nextReadFails fails a read of a stream that starts at version from.
type nextReadFails struct {
	platform.EventStore
	from int64
}

func (e *nextReadFails) ReadStream(ctx context.Context, stream string, from, limit int64) ([]platform.Event, error) {
	if from == e.from {
		return nil, errStopped
	}
	return e.EventStore.ReadStream(ctx, stream, from, limit)
}

func TestWriterCore_ARepeatThatCannotBeCheckedIsNotCalledSaved(t *testing.T) {
	seen := "request ID " + boxRequest + " saved event " + boxRequestEvent + " at version 3 of stream " + boxStream
	for name, tc := range map[string]struct {
		breakIt func(env *boxEnv, op *structureWrite[string])
		saved   bool // whether the error reports a saved event
		want    string
	}{
		"the event after it cannot be read": {func(env *boxEnv, _ *structureWrite[string]) {
			env.events = &nextReadFails{EventStore: env.events, from: 4}
		}, true, seen + ", and reading the event after it returned: " + errStopped.Error() + "; whether that event was rejected is unknown; nothing was appended"},
		"the requests cannot be compared": {func(_ *boxEnv, op *structureWrite[string]) {
			op.repeat.differs = func(platform.Event) (string, error) { return "", errStopped }
		}, false, seen + ", and comparing the two requests returned: " + errStopped.Error() + "; nothing was appended"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newBoxEnv()
			env.fill(t, "a")
			saved := env.saveRequest(t, boxStream, 2, "b")
			op := itemRequest(t, "b")
			events := env.events
			tc.breakIt(env, &op)
			c, _ := env.core()

			res, err := c.write(context.Background(), op)

			requireCode(t, err, "")
			require.ErrorIs(t, err, errStopped)
			require.ErrorContains(t, err, tc.want)
			var savedErr *SavedEventError
			assert.Equal(t, tc.saved, errors.As(err, &savedErr))
			assert.Equal(t, WriteResult{Stream: boxStream}, res)
			assert.Equal(t, saved, lastEvent(t, events, boxStream))
		})
	}
}

func TestWriterCore_ARepeatKeepsTheWarningsOfItsLoad(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")
	env.snapshot(t, 2, boxShape, `["z"]`)
	env.saveRequest(t, boxStream, 2, "b")

	res, _, err := requestItem(t, env, "b")

	require.NoError(t, errors.Join(err, res.ProjectionErr))
	assert.True(t, res.AlreadySaved)
	assert.Len(t, res.Warnings, 1)
}

func TestWriterCore_BeforeAppendSeesTheRequestsEventID(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")
	op := itemRequest(t, "b")
	var seen string
	op.beforeAppend = func(event platform.NewEvent) error {
		seen = event.ID
		return nil
	}
	c, _ := env.core()

	res, err := c.write(context.Background(), op)

	require.NoError(t, errors.Join(err, res.ProjectionErr))
	assert.Equal(t, boxRequestEvent, seen)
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

// raced runs before ahead of the append of boxRequest for item b.
func raced(t *testing.T, env *boxEnv, before func()) (WriteResult, error) {
	t.Helper()
	inner := env.events
	env.events = &interruptedEvents{EventStore: inner, before: before}
	res, _, err := requestItem(t, env, "b")
	env.events = inner
	return res, err
}

func TestWriterCore_AWriteThatLosesToItsOwnRepeatIsAlreadySaved(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")
	inner := env.events

	res, err := raced(t, env, func() {
		// The first write has lost its lock, so the second gets one.
		second := &boxEnv{events: inner, store: env.store, snapshots: env.snapshots, locker: NewMemoryTreeLocker()}
		saved, _, err := requestItem(t, second, "b")
		require.NoError(t, errors.Join(err, saved.ProjectionErr))
	})

	require.NoError(t, err)
	assert.Equal(t, WriteResult{Stream: boxStream, EventID: boxRequestEvent, Version: 3, AlreadySaved: true}, res)
	assert.Equal(t, []string{"a", "b"}, env.store.items)
	assert.Len(t, streamEvents(t, env.events, boxStream), 3)
}

func TestWriterCore_AWriteThatLosesToItsOwnRepeatAppliesNothing(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")
	winner := &boxEnv{events: env.events}

	res, err := raced(t, env, func() { winner.saveRequest(t, boxStream, 2, "b") })

	require.NoError(t, err)
	assert.True(t, res.AlreadySaved)
	assert.Equal(t, int64(3), res.Version)
	require.ErrorContains(t, res.ProjectionErr, "event "+boxRequestEvent+" at version 3 of stream "+boxStream+" was not seen in the store")
	assert.Equal(t, &ProjectionObservation{Version: 2, Found: true}, res.Observed)
	assert.Empty(t, env.store.projectionCalls)
}

func TestWriterCore_ALostRaceDependsOnWhichRequestWon(t *testing.T) {
	other := "box-" + testUserUUID(1)
	for name, tc := range map[string]struct {
		before func(t *testing.T, env *boxEnv)
		want   func(t *testing.T, err error)
	}{
		"the same request ID on another box": {func(t *testing.T, env *boxEnv) { env.saveRequest(t, other, 0, "b") },
			func(t *testing.T, err error) { requireCode(t, err, RefusalRequestIDReused) }},
		"the same request ID with another item": {func(t *testing.T, env *boxEnv) { env.saveRequest(t, boxStream, 2, "x") },
			func(t *testing.T, err error) { requireCode(t, err, RefusalRequestIDReused) }},
		"the same request, and it was rejected": {func(t *testing.T, env *boxEnv) {
			env.save(t, boxRejected, boxRejectionOf(env.saveRequest(t, boxStream, 2, "b")))
		}, func(t *testing.T, err error) {
			requireCode(t, err, RefusalRequestRejected)
			assert.True(t, strings.HasPrefix(err.Error(), "request ID "+boxRequest+" saved event "), err.Error())
		}},
		"another request": {func(t *testing.T, env *boxEnv) { env.save(t, boxChanged, boxPayload{Item: "x"}) },
			func(t *testing.T, err error) {
				var conflict *appendConflictError
				require.ErrorAs(t, err, &conflict)
			}},
	} {
		t.Run(name, func(t *testing.T) {
			env := newBoxEnv()
			env.fill(t, "a")
			winner := &boxEnv{events: env.events}

			res, err := raced(t, env, func() { tc.before(t, winner) })

			tc.want(t, err)
			assert.Equal(t, WriteResult{Stream: boxStream}, res)
			assert.Equal(t, []string{"a"}, env.store.items)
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
	require.EqualError(t, err, "read event "+boxRequestEvent+", which request "+boxRequest+" would have saved: "+errStopped.Error()+"; nothing was appended")
	assert.Equal(t, WriteResult{Stream: boxStream}, res)
	assert.Len(t, streamEvents(t, env.events, boxStream), 2)
}

func TestWriterCore_AFailedReadAfterALostRaceNamesTheIDAndBothErrors(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")
	winner := &boxEnv{events: env.events}
	env.events = &eventReads{EventStore: env.events, good: 1}

	res, err := raced(t, env, func() { winner.saveRequest(t, "box-"+testUserUUID(1), 0, "b") })

	var duplicate *platform.DuplicateEventIDError
	require.ErrorAs(t, err, &duplicate)
	assert.Equal(t, boxRequestEvent, duplicate.EventID)
	require.ErrorIs(t, err, errStopped)
	require.ErrorContains(t, err, "; whether another try of the request was saved and not rejected is unknown")
	assert.Equal(t, WriteResult{Stream: boxStream}, res)
}

// failingAppends runs before ahead of each append, saves nothing itself, and returns answer's error.
type failingAppends struct {
	platform.EventStore
	before func()
	answer func(eventID string) error
}

func (e *failingAppends) Append(_ context.Context, _ string, _ int64, events []platform.NewEvent) error {
	e.before()
	return e.answer(events[0].ID)
}

func TestWriterCore_AnotherRequestsEventIsNotTakenForThisOnes(t *testing.T) {
	for name, answer := range map[string]func(eventID string) error{
		"the ID is taken":   func(id string) error { return &platform.DuplicateEventIDError{EventID: id} },
		"the reply is lost": func(string) error { return errLostReply },
	} {
		t.Run(name, func(t *testing.T) {
			env := newBoxEnv()
			env.fill(t, "a")
			winner := &boxEnv{events: env.events}
			env.events = &failingAppends{EventStore: env.events, answer: answer,
				before: func() { winner.saveRequest(t, boxStream, 2, "x") }}

			res, _, err := requestItem(t, env, "b")

			requireCode(t, err, RefusalRequestIDReused)
			assert.Equal(t, WriteResult{Stream: boxStream}, res)
			assert.Equal(t, []string{"a"}, env.store.items)
		})
	}
}

func TestWriterCore_ALostReplyAtATakenVersionLooksForTheRequest(t *testing.T) {
	for name, saved := range map[string]bool{"another try saved the request": true, "no try saved the request": false} {
		t.Run(name, func(t *testing.T) {
			env := newBoxEnv()
			env.fill(t, "a")
			winner := &boxEnv{events: env.events}
			env.events = &failingAppends{EventStore: env.events, answer: func(string) error { return errLostReply },
				before: func() {
					winner.save(t, boxChanged, boxPayload{Item: "x"})
					if saved {
						winner.saveRequest(t, boxStream, 3, "b")
					}
				}}

			res, _, err := requestItem(t, env, "b")

			assert.Equal(t, []string{"a"}, env.store.items)
			if !saved {
				require.ErrorIs(t, err, errLostReply)
				require.ErrorContains(t, err, "at version 3 returned: ")
				require.ErrorContains(t, err, "; a read of that version found event "+lastEvent(t, winner.events, boxStream).ID)
				assert.NotContains(t, err.Error(), "was not appended")
				assert.Equal(t, WriteResult{Stream: boxStream}, res)
				return
			}
			require.NoError(t, err)
			assert.True(t, res.AlreadySaved)
			assert.Equal(t, int64(4), res.Version)
			require.ErrorContains(t, res.ProjectionErr, "was not seen in the store: it was at version 2; this write's append returned: ")
		})
	}
}

func TestWriterCore_ALostReplyWithAFailedLookupDoesNotSayNothingWasAppended(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")
	winner := &boxEnv{events: env.events}
	env.events = &eventReads{good: 1, EventStore: &failingAppends{EventStore: env.events,
		answer: func(string) error { return errLostReply },
		before: func() { winner.save(t, boxChanged, boxPayload{Item: "x"}) }}}

	res, _, err := requestItem(t, env, "b")

	require.ErrorIs(t, err, errLostReply)
	require.ErrorIs(t, err, errStopped)
	require.ErrorContains(t, err, "; whether another try of the request was saved and not rejected is unknown")
	assert.NotContains(t, err.Error(), "nothing was appended")
	assert.Equal(t, WriteResult{Stream: boxStream}, res)
}

func TestWriterCore_ALostRaceSaysWhyTheStoreVersionIsNotKnown(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")
	winner := &boxEnv{events: env.events}

	res, err := raced(t, env, func() {
		winner.saveRequest(t, boxStream, 2, "b")
		env.store.readErr = errStopped
	})

	require.NoError(t, err)
	assert.True(t, res.AlreadySaved)
	require.ErrorIs(t, res.ProjectionErr, errStopped)
	require.ErrorContains(t, res.ProjectionErr, "reading the projected version returned: ")
}

// deadlineEvents records the deadline of each read by ID that has one.
type deadlineEvents struct {
	platform.EventStore
	deadlines
}

func (e *deadlineEvents) ReadEvent(ctx context.Context, id string) (*platform.Event, error) {
	e.record(ctx)
	return e.EventStore.ReadEvent(ctx, id)
}

func TestDetachedDeadline_LostRaceRead(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")
	winner := &boxEnv{events: env.events}
	events := &deadlineEvents{EventStore: env.events}
	env.events = events

	res, err := raced(t, env, func() { winner.saveRequest(t, boxStream, 2, "b") })

	require.NoError(t, err)
	assert.True(t, res.AlreadySaved)
	events.requireOneFlatDeadline(t, "ReadEvent")
}

func TestWriterCore_ALostReplyThatCannotBeComparedIsUnknown(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")
	env.events = &lostReplyEvents{EventStore: env.events}
	op := itemRequest(t, "b")
	op.repeat.differs = func(platform.Event) (string, error) { return "", errStopped }
	c, _ := env.core()

	res, err := c.write(context.Background(), op)

	var unknown *AppendOutcomeUnknownError
	require.ErrorAs(t, err, &unknown)
	assert.Equal(t, boxRequestEvent, unknown.EventID)
	require.ErrorIs(t, err, errLostReply)
	require.ErrorIs(t, err, errStopped)
	assert.NotContains(t, err.Error(), "nothing was appended")
	assert.Equal(t, WriteResult{Stream: boxStream}, res)
	assert.Equal(t, boxRequestEvent, lastEvent(t, env.events, boxStream).ID)
}

func TestWriterCore_ATakenEventIDIsNotReadBackAsThisWrites(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")
	winner := &boxEnv{events: env.events}
	env.events = &failingAppends{EventStore: env.events,
		answer: func(id string) error { return &platform.DuplicateEventIDError{EventID: id} },
		before: func() { winner.saveRequest(t, boxStream, 2, "b") }}

	res, _, err := requestItem(t, env, "b")

	require.NoError(t, err)
	assert.True(t, res.AlreadySaved)
	assert.Equal(t, boxRequestEvent, res.EventID)
	assert.Equal(t, int64(3), res.Version)
	require.Error(t, res.ProjectionErr)
	assert.Equal(t, []string{"a"}, env.store.items)
}

// readsFrom acts on the first read that starts at version from. It calls before
// ahead of that read, or after once it returns. When err is set, every read from
// that version returns it.
type readsFrom struct {
	platform.EventStore
	from          int64
	before, after func()
	err           error
}

func (e *readsFrom) ReadStream(ctx context.Context, stream string, from, limit int64) ([]platform.Event, error) {
	if from == e.from && e.before != nil {
		before := e.before
		e.before = nil
		before()
	}
	if from == e.from && e.err != nil {
		return nil, e.err
	}
	events, err := e.EventStore.ReadStream(ctx, stream, from, limit)
	if from == e.from && e.after != nil {
		after := e.after
		e.after = nil
		after()
	}
	return events, err
}

func TestWriterCore_ARejectionDuringALostRaceDoesNotLookApplied(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")
	other := &boxEnv{events: env.events}
	var saved platform.Event
	rejected := false
	env.events = &readsFrom{EventStore: env.events, from: 4, after: func() {
		other.save(t, boxRejected, boxRejectionOf(saved))
		env.store.version, rejected = 4, true
	}}

	res, err := raced(t, env, func() { saved = other.saveRequest(t, boxStream, 2, "b") })

	require.NoError(t, err)
	require.True(t, rejected)
	assert.Equal(t, boxRequestEvent, res.EventID)
	require.ErrorContains(t, res.ProjectionErr, "was not seen in the store")
	assert.Equal(t, &ProjectionObservation{Version: 2, Found: true}, res.Observed)
}

func TestWriterCore_ALostRaceIsAnsweredAfterTheCallerStops(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")
	winner := &boxEnv{events: env.events}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.events = &failingAppends{EventStore: env.events,
		answer: func(string) error { return &platform.ConcurrencyError{} },
		before: func() {
			winner.saveRequest(t, boxStream, 2, "b")
			cancel()
		}}

	res, _, err := requestItemIn(ctx, t, env, "b")

	require.NoError(t, err)
	assert.True(t, res.AlreadySaved)
	assert.Equal(t, boxRequestEvent, res.EventID)
	assert.Equal(t, &ProjectionObservation{Version: 2, Found: true}, res.Observed)
}

func TestWriterCore_AWriteWhoseEventWasRejectedIsRefused(t *testing.T) {
	const refusal = "request ID " + boxRequest + " saved event " + boxRequestEvent + " at version 3 of stream " + boxStream + ", and event "
	cases := map[string]func(events platform.EventStore, reject func()) platform.EventStore{
		"another try saved it, and the projection works": func(events platform.EventStore, reject func()) platform.EventStore {
			return &failingAppends{EventStore: events, before: reject, answer: func(string) error { return errLostReply }}
		},
		"rejected during the projection": func(events platform.EventStore, reject func()) platform.EventStore {
			return &readsFrom{EventStore: events, from: 3, after: reject}
		},
		"rejected after the projection": func(events platform.EventStore, reject func()) platform.EventStore {
			return &readsFrom{EventStore: events, from: 4, before: reject}
		},
	}
	for name, wrap := range cases {
		t.Run(name, func(t *testing.T) {
			env := newBoxEnv()
			env.fill(t, "a")
			other := &boxEnv{events: env.events}
			env.events = wrap(env.events, func() {
				saved := lastEvent(t, other.events, boxStream)
				if saved.ID != boxRequestEvent {
					saved = other.saveRequest(t, boxStream, 2, "b")
				}
				other.save(t, boxRejected, boxRejectionOf(saved))
			})

			res, _, err := requestItem(t, env, "b")

			requireCode(t, err, RefusalRequestRejected)
			require.EqualError(t, err, refusal+lastEvent(t, other.events, boxStream).ID+" rejected it. Send the request with a new request ID to try again")
			assert.Equal(t, WriteResult{Stream: boxStream}, res)
		})
	}
}

func TestWriterCore_ARejectedWriteAlsoSaysWhyItsProjectionFailed(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a", "b", "c")
	other := &boxEnv{events: env.events}
	env.events = &readsFrom{EventStore: env.events, from: 6, before: func() {
		other.save(t, boxRejected, boxRejectionOf(lastEvent(t, other.events, boxStream)))
	}}

	res, _, err := requestItem(t, env, "d")

	requireCode(t, err, RefusalRequestRejected)
	require.ErrorIs(t, err, errBoxFull)
	require.ErrorContains(t, err, "; the error before that check was: ")
	assert.Equal(t, WriteResult{Stream: boxStream}, res)
}

func TestWriterCore_ASaveThatCannotBeCheckedForARejectionIsUnknown(t *testing.T) {
	const unknown = "; whether that event was rejected is unknown"
	t.Run("the read fails", func(t *testing.T) {
		env := newBoxEnv()
		env.fill(t, "a")
		inner := env.events
		env.events = &readsFrom{EventStore: inner, from: 4, err: errStopped}

		res, _, err := requestItem(t, env, "b")

		require.ErrorIs(t, err, errStopped)
		require.ErrorContains(t, err, "saved event "+boxRequestEvent+" at version 3 of stream "+boxStream+", and reading the event after it returned: ")
		require.ErrorContains(t, err, unknown)
		assert.False(t, isRefusal(err))
		assert.Equal(t, WriteResult{Stream: boxStream}, res)

		env.events = inner
		again, _, err := requestItem(t, env, "b")

		require.NoError(t, errors.Join(err, again.ProjectionErr))
		assert.Equal(t, WriteResult{Stream: boxStream, EventID: boxRequestEvent, Version: 3, AlreadySaved: true}, again)
	})
	t.Run("the rejection names another event", func(t *testing.T) {
		env := newBoxEnv()
		env.fill(t, "a")
		other := &boxEnv{events: env.events}
		env.events = &readsFrom{EventStore: env.events, from: 4, before: func() {
			other.save(t, boxRejected, boxPayload{EventID: testUserUUID(1), Version: 3, Type: boxChanged})
		}}

		res, _, err := requestItem(t, env, "b")

		require.ErrorContains(t, err, ", and checking the rejection after it returned: ")
		require.ErrorContains(t, err, unknown)
		assert.False(t, isRefusal(err))
		assert.Equal(t, WriteResult{Stream: boxStream}, res)
	})
}

func TestWriterCore_ALostReplyToItsOwnAppendIsASave(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")
	env.events = &lostReplyEvents{EventStore: env.events}

	res, _, err := requestItem(t, env, "b")

	require.NoError(t, err)
	assert.Equal(t, WriteResult{Stream: boxStream, EventID: boxRequestEvent, Version: 3}, res)
	assert.Equal(t, []string{"a", "b"}, env.store.items)
}

func TestWriterCore_ACallerThatStopsAfterTheProjectionStillGetsItsSave(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.events = &readsFrom{EventStore: env.events, from: 4, before: cancel}

	res, _, err := requestItemIn(ctx, t, env, "b")

	require.Error(t, ctx.Err())
	require.NoError(t, err)
	assert.Equal(t, WriteResult{Stream: boxStream, EventID: boxRequestEvent, Version: 3}, res)
}

func TestWriterCore_ARejectedWriteTakesNoSnapshot(t *testing.T) {
	for name, rejected := range map[string]bool{"rejected": true, "not rejected": false} {
		t.Run(name, func(t *testing.T) {
			env := newBoxEnv()
			for range snapshotInterval - 1 {
				env.save(t, boxCreated, boxPayload{})
			}
			env.store.version = snapshotInterval - 1
			other := &boxEnv{events: env.events}
			env.events = &readsFrom{EventStore: env.events, from: snapshotInterval + 1, before: func() {
				if rejected {
					other.save(t, boxRejected, boxRejectionOf(lastEvent(t, other.events, boxStream)))
				}
			}}

			_, _, err := requestItem(t, env, "a")

			_, stored, readErr := env.snapshots.Get(context.Background(), boxID)
			require.NoError(t, readErr)
			assert.Equal(t, !rejected, stored)
			if rejected {
				requireCode(t, err, RefusalRequestRejected)
				return
			}
			require.NoError(t, err)
		})
	}
}

// changingVersions runs before ahead of each read of a projected version, and
// after once it returns.
type changingVersions struct {
	projectedVersions
	before, after func()
}

func (v changingVersions) ProjectedVersion(ctx context.Context, id string) (int64, bool, error) {
	if v.before != nil {
		v.before()
	}
	if v.after != nil {
		defer v.after()
	}
	return v.projectedVersions.ProjectedVersion(ctx, id)
}

func TestWriterCore_ARejectionThatRaisesTheObservedVersionIsFound(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a", "b", "c")
	c, _ := env.core()
	c.versions = changingVersions{projectedVersions: env.store, before: func() {
		env.save(t, boxRejected, boxRejectionOf(lastEvent(t, env.events, boxStream)))
		env.store.version = 6
	}}

	res, err := c.write(context.Background(), itemRequest(t, "d"))

	requireCode(t, err, RefusalRequestRejected)
	assert.Equal(t, WriteResult{Stream: boxStream}, res)
}

// lastReads calls after once a read of a stream's last event returns.
type lastReads struct {
	platform.EventStore
	after func()
}

func (e *lastReads) ReadLastEvent(ctx context.Context, stream string) (*platform.Event, error) {
	last, err := e.EventStore.ReadLastEvent(ctx, stream)
	e.after()
	return last, err
}

func TestWriterCore_ARepeatWhoseEventIsRejectedMeanwhileIsRefused(t *testing.T) {
	afterCheck := func(env *boxEnv, _ *writerCore[string, []string], reject func()) {
		env.events.(*readsFrom).after = reject
	}
	afterVersionRead := func(env *boxEnv, c *writerCore[string, []string], reject func()) {
		c.versions = changingVersions{projectedVersions: env.store, after: reject}
	}
	duringCatchUp := func(env *boxEnv, _ *writerCore[string, []string], reject func()) {
		env.events.(*readsFrom).EventStore.(*lastReads).after = reject
	}
	caughtUp := &CaughtUpEvent{EventID: boxRequestEvent, Version: 3, Type: boxChanged}
	for name, tc := range map[string]struct {
		applied   bool // the store holds the saved event before the repeat
		projected bool // the rejection is projected too
		at        func(env *boxEnv, c *writerCore[string, []string], reject func())
		caughtUp  *CaughtUpEvent
		pending   bool
	}{
		"before the version read, and projected":             {projected: true, at: afterCheck},
		"before the version read, and only saved":            {at: afterCheck, pending: true},
		"before the version read of an applied event":        {applied: true, at: afterCheck},
		"after the version read of an applied event":         {applied: true, at: afterVersionRead},
		"after the version read, and projected":              {projected: true, at: afterVersionRead},
		"after the version read, and only saved":             {at: afterVersionRead, pending: true},
		"during catch-up, and only saved":                    {at: duringCatchUp, caughtUp: caughtUp},
		"during catch-up of a store that is already past it": {projected: true, at: duringCatchUp, caughtUp: caughtUp},
	} {
		t.Run(name, func(t *testing.T) {
			env := newBoxEnv()
			env.fill(t, "a")
			saved := env.saveRequest(t, boxStream, 2, "b")
			if tc.applied {
				env.store.version, env.store.items = 3, []string{"a", "b"}
			}
			other := &boxEnv{events: env.events}
			var rejection platform.Event
			reject := func() {
				if rejection.ID != "" {
					return
				}
				rejection = other.save(t, boxRejected, boxRejectionOf(saved))
				if tc.projected {
					env.store.version = rejection.Version
				}
			}
			env.events = &readsFrom{EventStore: &lastReads{EventStore: env.events, after: func() {}}, from: 4}
			c, _ := env.core()
			tc.at(env, c, reject)

			res, err := c.write(context.Background(), itemRequest(t, "b"))

			require.NotEmpty(t, rejection.ID)
			requireCode(t, err, RefusalRequestRejected)
			require.ErrorContains(t, err, "saved event "+boxRequestEvent+" at version 3 of stream "+boxStream+", and event "+rejection.ID+" rejected it")
			assert.Equal(t, WriteResult{Stream: boxStream, CaughtUp: tc.caughtUp}, res)
			var pending *RejectionPendingError
			assert.Equal(t, tc.pending, errors.As(err, &pending))
			var after *SavedEventError
			assert.ErrorAs(t, err, &after)
		})
	}
}

func TestWriterCore_ARepeatWhoseLastCheckFailsIsUnknown(t *testing.T) {
	for name, applied := range map[string]bool{"the event is applied": true, "the event has to be applied": false} {
		t.Run(name, func(t *testing.T) {
			env := newBoxEnv()
			env.fill(t, "a")
			env.saveRequest(t, boxStream, 2, "b")
			want := WriteResult{Stream: boxStream}
			if applied {
				env.store.version, env.store.items = 3, []string{"a", "b"}
			} else {
				want.CaughtUp = &CaughtUpEvent{EventID: boxRequestEvent, Version: 3, Type: boxChanged}
			}
			failing := &readsFrom{EventStore: env.events, from: 4}
			env.events = &readsFrom{EventStore: failing, from: 4, after: func() { failing.err = errStopped }}

			res, _, err := requestItem(t, env, "b")

			require.ErrorIs(t, err, errStopped)
			require.ErrorContains(t, err, "; whether that event was rejected is unknown")
			assert.False(t, isRefusal(err))
			var after *SavedEventError
			assert.ErrorAs(t, err, &after)
			assert.Equal(t, want, res)
		})
	}
}

func TestWriterCore_ARepeatIsAnsweredAfterTheCallerStops(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")
	env.saveRequest(t, boxStream, 2, "b")
	env.store.version, env.store.items = 3, []string{"a", "b"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.events = &readsFrom{EventStore: env.events, from: 4, after: cancel}

	res, _, err := requestItemIn(ctx, t, env, "b")

	require.Error(t, ctx.Err())
	require.NoError(t, err)
	assert.Equal(t, WriteResult{Stream: boxStream, EventID: boxRequestEvent, Version: 3, AlreadySaved: true}, res)
}
