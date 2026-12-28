package networkengine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mlmforge/mlmforge/internal/platform"
)

// structureCreator creates one kind of structure through its own writer.
type structureCreator struct {
	kind   string
	stream func(id string) string
	create func(t *testing.T, it *writerIntegration, events platform.EventStore, id string, actor Actor) (WriteResult, error)
	// requireRepeat checks the answer to a create that is sent again after it was saved.
	requireRepeat func(t *testing.T, res WriteResult, err error)
}

func structureCreators() []structureCreator {
	ctx := context.Background()
	return []structureCreator{
		{"tree", TreeStreamName, func(t *testing.T, it *writerIntegration, events platform.EventStore, id string, actor Actor) (WriteResult, error) {
			return NewTreeWriter(events, it.store, it.snapshots, it.engine(t), NewPostgresTreeLocker(it.dsn)).AddRoot(ctx, AddRootRequest{
				Actor: actor, Reason: testReason, TreeID: id, UserID: testUserUUID(1), SponsorID: testUserUUID(1),
				TreeType: treeTypeUnilevel, EnrolledAt: writeTime})
		}, func(t *testing.T, res WriteResult, err error) {
			requireStepRefusal(t, err, engineCodeRootAlreadyExists)
			assert.Empty(t, res.EventID)
		}},
		{"streamline", StreamlineStreamName, func(t *testing.T, it *writerIntegration, events platform.EventStore, id string, actor Actor) (WriteResult, error) {
			r := createStreamline(streamlineSettings())
			r.StructureID, r.Actor = id, actor
			return NewStreamlineWriter(events, NewPostgresStreamlineStore(it.pool), it.snapshots, it.engine(t), NewPostgresTreeLocker(it.dsn)).Create(ctx, r)
		}, func(t *testing.T, res WriteResult, err error) {
			requireWritten(t, res, err)
			assert.True(t, res.AlreadySaved)
		}},
		{"board plan", BoardStreamName, func(t *testing.T, it *writerIntegration, events platform.EventStore, id string, actor Actor) (WriteResult, error) {
			r := createBoards(t, bottomBoards(), boardShape{2, 1})
			r.StructureID, r.Actor = id, actor
			return NewBoardWriter(events, NewPostgresBoardStore(it.pool), it.snapshots, it.engine(t), NewPostgresTreeLocker(it.dsn)).Create(ctx, r)
		}, func(t *testing.T, res WriteResult, err error) {
			requireCode(t, err, RefusalBoardPlanAlreadyExists)
			assert.Empty(t, res.EventID)
		}},
	}
}

// interruptedEvents runs before ahead of its first append.
type interruptedEvents struct {
	platform.EventStore
	before func()
}

func (e *interruptedEvents) Append(ctx context.Context, stream string, expected int64, events []platform.NewEvent) error {
	if before := e.before; before != nil {
		e.before = nil
		before()
	}
	return e.EventStore.Append(ctx, stream, expected, events)
}

// claimHolder returns the stream that holds the claim on a structure's ID.
func claimHolder(t *testing.T, it *writerIntegration, id string) string {
	t.Helper()
	var stream string
	require.NoError(t, it.pool.QueryRow(context.Background(),
		"SELECT stream FROM event_claims WHERE claim_key = $1", "structure:"+id).Scan(&stream))
	return stream
}

func TestCreates_OnlyOneOfTwoGetsAnIDWhenTheFirstLosesItsLock(t *testing.T) {
	for _, slow := range structureCreators() {
		for _, fast := range structureCreators() {
			t.Run("a "+fast.kind+" is saved while a "+slow.kind+" is being created", func(t *testing.T) {
				it := newWriterIntegration(t)
				it.addUnilevelRoot(t, writerTree, testUserUUID(1))
				var saved WriteResult
				var savedErr error
				events := &interruptedEvents{EventStore: it.events, before: func() {
					terminateTreeLockHolder(t, it.pool)
					saved, savedErr = fast.create(t, it, it.events, savedTree, asking())
				}}

				lost, err := slow.create(t, it, events, strings.ToUpper(savedTree), asking())

				requireWritten(t, saved, savedErr)
				require.Empty(t, lost.EventID)
				require.ErrorContains(t, lost.ReleaseErr, "the pg_advisory_unlock query for structure "+savedTree+" failed")
				assert.Equal(t, fast.stream(savedTree), claimHolder(t, it, savedTree))
				assert.Len(t, streamEvents(t, it.events, fast.stream(savedTree)), 1)
				if slow.kind == fast.kind {
					var conflict *appendConflictError
					require.ErrorAs(t, err, &conflict)
					return
				}
				requireCode(t, err, RefusalStructureIDInUse)
				require.EqualError(t, err, "append to stream "+slow.stream(savedTree)+` was refused: eventstore: claim key "structure:`+savedTree+
					`" is held by stream "`+fast.stream(savedTree)+`"; nothing was appended`)
				assert.Empty(t, streamEvents(t, it.events, slow.stream(savedTree)))
			})
		}
	}
}

// lostReplyEvents saves its first append and then returns an error for it.
// readErr, when set, is what each later ReadStream returns.
type lostReplyEvents struct {
	platform.EventStore
	readErr error
	lost    bool
}

func (e *lostReplyEvents) Append(ctx context.Context, stream string, expected int64, events []platform.NewEvent) error {
	if err := e.EventStore.Append(ctx, stream, expected, events); err != nil || e.lost {
		return err
	}
	e.lost = true
	return errLostReply
}

func (e *lostReplyEvents) ReadStream(ctx context.Context, stream string, from, limit int64) ([]platform.Event, error) {
	if e.lost && e.readErr != nil {
		return nil, e.readErr
	}
	return e.EventStore.ReadStream(ctx, stream, from, limit)
}

func TestCreates_AnswerARepeatAfterALostReply(t *testing.T) {
	for _, c := range structureCreators() {
		t.Run(c.kind, func(t *testing.T) {
			it := newWriterIntegration(t)
			it.addUnilevelRoot(t, writerTree, testUserUUID(1))

			_, err := c.create(t, it, &lostReplyEvents{EventStore: it.events, readErr: errors.New("read timed out")}, savedTree, testActor)

			var unknown *AppendOutcomeUnknownError
			require.ErrorAs(t, err, &unknown)
			repeat, err := c.create(t, it, it.events, savedTree, testActor)
			c.requireRepeat(t, repeat, err)
			stored := streamEvents(t, it.events, c.stream(savedTree))
			require.Len(t, stored, 1)
			assert.Equal(t, unknown.EventID, stored[0].ID)
		})
	}
}

func TestCreates_OnlyAStreamlinesEventIDComesFromTheRequest(t *testing.T) {
	for _, c := range structureCreators() {
		t.Run(c.kind, func(t *testing.T) {
			it := newWriterIntegration(t)
			it.addUnilevelRoot(t, writerTree, testUserUUID(1))

			res, err := c.create(t, it, it.events, savedTree, testActor)

			requireWritten(t, res, err)
			assert.Equal(t, c.kind == "streamline", res.EventID == requestEventID(uuid.MustParse(testActor.RequestID)))
		})
	}
}

func TestCreates_ConfirmALostReplyByReadingTheStream(t *testing.T) {
	for _, c := range structureCreators() {
		t.Run(c.kind, func(t *testing.T) {
			it := newWriterIntegration(t)
			it.addUnilevelRoot(t, writerTree, testUserUUID(1))

			res, err := c.create(t, it, &lostReplyEvents{EventStore: it.events}, savedTree, testActor)

			requireWritten(t, res, err)
			assert.Equal(t, res.EventID, lastEvent(t, it.events, c.stream(savedTree)).ID)
		})
	}
}
