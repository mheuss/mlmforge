package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// refusedWrite is one write a recorded refusal stops.
type refusedWrite struct {
	run  func(w *TreeWriter, actor Actor) (WriteResult, error)
	want PlacementRefusedPayload // Message aside
}

// refusedWrites holds setups for writes a recorded refusal stops, by name.
var refusedWrites = map[string]func(t *testing.T, env *writerEnv) refusedWrite{
	"place with a parent": func(t *testing.T, env *writerEnv) refusedWrite {
		mustAddRoot(t, env, treeTypeUnilevel)
		return refusedWrite{
			run: func(w *TreeWriter, actor Actor) (WriteResult, error) {
				r := placeRequest(writerChild, nil)
				r.Actor, r.SponsorID = actor, writerAbsentSponsor
				return w.Place(context.Background(), r)
			},
			want: PlacementRefusedPayload{TreeID: writerTree, UserID: writerChild, SponsorID: writerAbsentSponsor,
				EnrolledAt: writeTime, Operation: "place", Code: "SPONSOR_NOT_IN_TREE"},
		}
	},
	"place by spillover": func(t *testing.T, env *writerEnv) refusedWrite {
		mustAddRoot(t, env, treeTypeMatrix)
		return refusedWrite{
			run: func(w *TreeWriter, actor Actor) (WriteResult, error) {
				r := spillRequest(writerChild, writerAbsentSponsor)
				r.Actor = actor
				return w.Place(context.Background(), r)
			},
			want: PlacementRefusedPayload{TreeID: writerTree, UserID: writerChild, SponsorID: writerAbsentSponsor,
				EnrolledAt: writeTime, Operation: "place", Code: "SPONSOR_NOT_IN_TREE"},
		}
	},
	"place into a tree with no root": func(t *testing.T, env *writerEnv) refusedWrite {
		rejectedMatrixRoot(t, env)
		return refusedWrite{
			run: func(w *TreeWriter, actor Actor) (WriteResult, error) {
				r := placeRequest(writerChild, intPtr(0))
				r.Actor = actor
				return w.Place(context.Background(), r)
			},
			want: PlacementRefusedPayload{TreeID: writerTree, UserID: writerChild, SponsorID: writerRoot,
				EnrolledAt: writeTime, Operation: "place", Code: "SPONSOR_NOT_IN_TREE"},
		}
	},
	"place from tank": func(t *testing.T, env *writerEnv) refusedWrite {
		mustAddRoot(t, env, treeTypeMatrix)
		row := makeTankRow(writerTree, fromTankZ, 1, nil)
		row.sponsorID = ptr(fromTankGhost)
		require.NoError(t, insertTank(context.Background(), env.store, row))
		return refusedWrite{
			run: func(w *TreeWriter, actor Actor) (WriteResult, error) {
				r := fromTank(fromTankZ, "", nil)
				r.Actor = actor
				return w.PlaceFromTank(context.Background(), r)
			},
			want: PlacementRefusedPayload{TreeID: writerTree, UserID: fromTankZ, SponsorID: fromTankGhost,
				EnrolledAt: row.enrolledAt.UTC(), Operation: "place_from_tank", Code: "NO_SURVIVING_SPONSOR"},
		}
	},
	"place from tank, past a waiting sponsor": func(t *testing.T, env *writerEnv) refusedWrite {
		mustAddRoot(t, env, treeTypeMatrix)
		waiting := makeTankRow(writerTree, fromTankS, 1, nil)
		waiting.sponsorID = ptr(fromTankGhost)
		require.NoError(t, insertTank(context.Background(), env.store, waiting))
		row := makeTankRow(writerTree, fromTankZ, 1, nil)
		row.sponsorID = ptr(fromTankS)
		require.NoError(t, insertTank(context.Background(), env.store, row))
		return refusedWrite{
			run: func(w *TreeWriter, actor Actor) (WriteResult, error) {
				r := fromTank(fromTankZ, "", nil)
				r.Actor, r.SkipWaitingSponsor = actor, true
				return w.PlaceFromTank(context.Background(), r)
			},
			want: PlacementRefusedPayload{TreeID: writerTree, UserID: fromTankZ, SponsorID: fromTankS,
				EnrolledAt: row.enrolledAt.UTC(), Operation: "place_from_tank", Code: "NO_SURVIVING_SPONSOR"},
		}
	},
	"remove": func(t *testing.T, env *writerEnv) refusedWrite {
		mustAddRoot(t, env, treeTypeBinary)
		mustPlace(t, env, writerChild, intPtr(0))
		for slot, user := range []string{writerOther, writerRemoved} {
			r := placeRequest(user, intPtr(slot))
			r.ParentID = writerChild
			w, _ := env.writer()
			_, err := w.Place(context.Background(), r)
			require.NoError(t, err)
		}
		return refusedWrite{
			run: func(w *TreeWriter, actor Actor) (WriteResult, error) {
				r := removeChild()
				r.Actor = actor
				return w.Remove(context.Background(), r)
			},
			want: PlacementRefusedPayload{TreeID: writerTree, UserID: writerChild, SponsorID: writerRoot,
				EnrolledAt: writeTime, Operation: "remove", Code: "REMOVAL_DOWNLINE_DOES_NOT_FIT"},
		}
	},
}

// requester returns an actor making a new request.
func requester() Actor {
	return Actor{Type: ActorTypeAdmin, ID: uuid.NewString(), Permission: "tree.test", RequestID: uuid.NewString()}
}

// refusalsIn returns the events of writerTree's refusal stream.
func refusalsIn(t *testing.T, events platform.EventStore) []platform.Event {
	t.Helper()
	return streamEvents(t, events, "refusal-"+writerTree)
}

// refusalIn decodes ev as a placement.refused.
func refusalIn(t *testing.T, ev platform.Event) PlacementRefusedPayload {
	t.Helper()
	require.Equal(t, "placement.refused", ev.Type)
	var p PlacementRefusedPayload
	require.NoError(t, json.Unmarshal(ev.Payload, &p))
	return p
}

func TestTreeWriter_ARecordedRefusalIsOneEventOutsideTheTreeStream(t *testing.T) {
	for name, setup := range refusedWrites {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			write := setup(t, env)
			before := readWritten(t, env.events, env.store)
			actor := requester()
			w, _ := env.writer()

			res, err := write.run(w, actor)

			var refusal *PolicyRefusal
			require.ErrorAs(t, err, &refusal)
			require.ErrorContains(t, err, "nothing was appended to stream tree-"+writerTree)
			assert.Equal(t, &RecordedRefusal{Stream: "refusal-" + writerTree, EventID: actor.RequestID}, res.Refusal)
			assert.Empty(t, res.EventID, "the write's own event")
			assert.Equal(t, before, readWritten(t, env.events, env.store), "stream, rows, tank and projected version")
			stored := refusalsIn(t, env.events)
			require.Len(t, stored, 1)
			assert.Equal(t, actor.RequestID, stored[0].ID)
			want := write.want
			want.Message = refusal.Message
			assert.Equal(t, want, refusalIn(t, stored[0]))
			var meta treeEventMetadata
			require.NoError(t, json.Unmarshal(stored[0].Metadata, &meta))
			assert.Equal(t, treeEventMetadata{ActorType: ActorTypeAdmin, ActorID: actor.ID, Permission: actor.Permission,
				RequestID: actor.RequestID, Reason: testReason}, meta)
		})
	}
}

func TestTreeWriter_AnyOtherRefusalIsNotRecorded(t *testing.T) {
	rooted := func(treeType string) func(*testing.T, *writerEnv) {
		return func(t *testing.T, env *writerEnv) { mustAddRoot(t, env, treeType) }
	}
	place := func(edit func(*PlaceRequest)) func(*TreeWriter) (WriteResult, error) {
		return func(w *TreeWriter) (WriteResult, error) {
			r := placeRequest(writerChild, nil)
			edit(&r)
			return w.Place(context.Background(), r)
		}
	}
	for name, tc := range map[string]struct {
		setup func(*testing.T, *writerEnv)
		run   func(*TreeWriter) (WriteResult, error)
		want  string
	}{
		"a tanked user under an absent sponsor": {tankSAndX,
			place(func(r *PlaceRequest) { r.UserID, r.SponsorID, r.ParentID = fromTankS, writerAbsentSponsor, "" }), "USER_IN_HOLDING_TANK"},
		"a placed user under an absent sponsor, with a parent": {rooted(treeTypeUnilevel),
			place(func(r *PlaceRequest) { r.UserID, r.SponsorID = writerRoot, writerAbsentSponsor }), "USER_ALREADY_EXISTS"},
		"a placed user under an absent sponsor, by spillover": {rooted(treeTypeMatrix),
			place(func(r *PlaceRequest) { r.UserID, r.SponsorID, r.ParentID = writerRoot, writerAbsentSponsor, "" }), "USER_NOT_FOUND"},
		"an absent parent": {rooted(treeTypeUnilevel),
			place(func(r *PlaceRequest) { r.ParentID = writerAbsentSponsor }), "USER_NOT_FOUND"},
		"a missing position": {rooted(treeTypeBinary), place(func(*PlaceRequest) {}), "POSITION_REQUIRED"},
		"the root's removal": {rooted(treeTypeUnilevel), func(w *TreeWriter) (WriteResult, error) {
			r := removeChild()
			r.UserID = writerRoot
			return w.Remove(context.Background(), r)
		}, "CANNOT_REMOVE_ROOT"},
		"a user with no tank entry": {rooted(treeTypeMatrix), func(w *TreeWriter) (WriteResult, error) {
			return w.PlaceFromTank(context.Background(), fromTank(writerChild, "", nil))
		}, "USER_NOT_IN_HOLDING_TANK"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			tc.setup(t, env)
			before := readWritten(t, env.events, env.store)
			w, _ := env.writer()

			res, err := tc.run(w)

			require.ErrorContains(t, err, tc.want)
			assert.Nil(t, res.Refusal)
			assert.Empty(t, refusalsIn(t, env.events))
			assert.Equal(t, before, readWritten(t, env.events, env.store))
		})
	}
}

func TestTreeWriter_AnyOtherRefusalCodeIsNotRecorded(t *testing.T) {
	for code, recorded := range map[string]bool{
		policyCodeNoSurvivingSponsor:        true,
		policyCodeSponsorNotInTree:          true,
		policyCodeRemovalDownlineDoesNotFit: true,
		policyCodeCannotRemoveRoot:          false,
		policyCodeSponsorlessWithRecruits:   false,
		policyCodePositionRequired:          false,
		policyCodeUserInHoldingTank:         false,
		policyCodeUserNotInHoldingTank:      false,
		policyCodeSponsorInHoldingTank:      false,
	} {
		t.Run(code, func(t *testing.T) {
			env := newWriterEnv()
			w, _ := env.writer()
			refused := &PolicyRefusal{Code: code, Message: "refused"}

			res, err := w.recordRefusal(context.Background(), writerTree, &refusalRecord{
				operation: RefusedRemove, user: writerChild, requestID: requester().RequestID,
				enrollment: func(context.Context) (string, time.Time, error) { return writerRoot, writeTime, nil },
			}, refused)

			require.Same(t, refused, err)
			assert.Equal(t, recorded, res != nil)
			assert.Equal(t, recorded, len(refusalsIn(t, env.events)) == 1)
		})
	}
}

// lockCheckingEvents asks for tree's lock during each append to its refusal
// stream, for at most wait, and keeps what the locker returned.
type lockCheckingEvents struct {
	platform.EventStore
	locker TreeLocker
	tree   string
	wait   time.Duration
	got    []error
}

func (e *lockCheckingEvents) Append(ctx context.Context, stream string, expected int64, events []platform.NewEvent) error {
	if stream == RefusalStreamName(e.tree) {
		bounded, cancel := context.WithTimeout(ctx, e.wait)
		defer cancel()
		unlock, err := e.locker.Lock(bounded, uuid.MustParse(e.tree))
		if err == nil {
			_ = unlock()
		}
		e.got = append(e.got, err)
	}
	return e.EventStore.Append(ctx, stream, expected, events)
}

func TestTreeWriter_ARefusalIsSavedWhileTheTreeLockIsHeld(t *testing.T) {
	for name, setup := range refusedWrites {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			write := setup(t, env)
			checking := &lockCheckingEvents{EventStore: env.events, locker: env.locker, tree: writerTree, wait: 20 * time.Millisecond}
			env.events = checking
			w, _ := env.writer()

			res, err := write.run(w, requester())

			require.Error(t, err)
			require.NotNil(t, res.Refusal)
			require.Len(t, checking.got, 1, "appends to the refusal stream")
			require.ErrorIs(t, checking.got[0], context.DeadlineExceeded, "a second lock on the tree during the save")
			unlock, err := env.locker.Lock(context.Background(), uuid.MustParse(writerTree))
			require.NoError(t, err)
			require.NoError(t, unlock())
		})
	}
}

func TestTreeWriter_TheSameRequestRefusedTwiceLeavesTheFirstRefusal(t *testing.T) {
	for name, setup := range refusedWrites {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			write := setup(t, env)
			actor := requester()
			w, _ := env.writer()
			first, err := write.run(w, actor)
			require.Error(t, err)
			stored := refusalsIn(t, env.events)
			require.Len(t, stored, 1)
			w, _ = env.writer()

			second, err := write.run(w, actor)

			requireRefusal(t, err, write.want.Code)
			var unrecorded *RefusalNotRecordedError
			require.False(t, errors.As(err, &unrecorded), "%v", err)
			assert.Equal(t, first.Refusal, second.Refusal)
			assert.Equal(t, stored, refusalsIn(t, env.events))
		})
	}
}

func TestTreeWriter_ARetryRefusedForAnotherReasonKeepsTheFirstRefusal(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	actor := requester()
	refuse := func(sponsor string) (WriteResult, error) {
		r := placeRequest(writerChild, nil)
		r.Actor, r.SponsorID = actor, sponsor
		w, _ := env.writer()
		return w.Place(context.Background(), r)
	}
	_, err := refuse(writerAbsentSponsor)
	requireRefusal(t, err, policyCodeSponsorNotInTree, writerAbsentSponsor)

	res, err := refuse(writerOther)

	requireRefusal(t, err, policyCodeSponsorNotInTree, writerOther)
	assert.Equal(t, actor.RequestID, res.Refusal.EventID)
	stored := refusalsIn(t, env.events)
	require.Len(t, stored, 1)
	assert.Equal(t, writerAbsentSponsor, refusalIn(t, stored[0]).SponsorID)
}

func TestTreeWriter_ARetryOfARefusedRequestTriesTheWriteAgain(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	req := placeRequest(writerChild, nil)
	req.Actor, req.SponsorID = requester(), writerOther
	w, _ := env.writer()
	_, err := w.Place(context.Background(), req)
	requireRefusal(t, err, policyCodeSponsorNotInTree)
	mustPlace(t, env, writerOther, nil)
	w, _ = env.writer()

	res, err := w.Place(context.Background(), req)

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	assert.Nil(t, res.Refusal)
	assert.Equal(t, int64(3), res.Version)
	assert.Len(t, refusalsIn(t, env.events), 1)
}

func TestTreeWriter_ARequestIDAnotherEventHoldsIsReportedAsNotRecorded(t *testing.T) {
	for name, setup := range refusedWrites {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			write := setup(t, env)
			actor := requester()
			require.NoError(t, env.events.Append(context.Background(), "order-1", 0,
				[]platform.NewEvent{{ID: actor.RequestID, Type: "OrderPlaced", Payload: json.RawMessage(`{}`)}}))
			w, _ := env.writer()

			res, err := write.run(w, actor)

			requireRefusal(t, err, write.want.Code)
			var unrecorded *RefusalNotRecordedError
			require.ErrorAs(t, err, &unrecorded)
			var taken *platform.DuplicateEventIDError
			require.ErrorAs(t, err, &taken)
			assert.ErrorContains(t, err, "; the refusal was not recorded: append of event "+actor.RequestID+" to stream refusal-"+writerTree+" returned: ")
			assert.ErrorContains(t, err, "; a read of the stream found no such event")
			assert.Nil(t, res.Refusal)
			assert.Empty(t, refusalsIn(t, env.events))
		})
	}
}

func TestTreeWriter_AFailedSaveIsCheckedAgainstTheRefusalStream(t *testing.T) {
	reset, timedOut := errors.New("connection reset by peer"), errors.New("read timed out")
	for name, tc := range map[string]struct {
		commitFirst bool
		readErr     error
		recorded    bool
		want        string
	}{
		"the event is not there": {want: "; the refusal was not confirmed as recorded: append of event "},
		"the event is there":     {commitFirst: true, recorded: true},
		"the read fails":         {commitFirst: true, readErr: timedOut, want: "whether the refusal was recorded is unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			scripted := &scriptedEvents{MemoryEventStore: platform.NewMemoryEventStore()}
			env.events = scripted
			write := refusedWrites["place with a parent"](t, env)
			scripted.appendErr, scripted.commitFirst, scripted.readErr = reset, tc.commitFirst, tc.readErr
			actor := requester()
			w, _ := env.writer()

			res, err := write.run(w, actor)

			requireRefusal(t, err, write.want.Code)
			if tc.recorded {
				require.NotErrorIs(t, err, reset)
				assert.Equal(t, &RecordedRefusal{Stream: "refusal-" + writerTree, EventID: actor.RequestID}, res.Refusal)
				return
			}
			assert.Nil(t, res.Refusal)
			require.ErrorIs(t, err, reset)
			require.ErrorContains(t, err, tc.want)
			require.NotContains(t, err.Error(), "was not recorded")
			if tc.readErr != nil {
				require.ErrorIs(t, err, tc.readErr)
				return
			}
			require.ErrorContains(t, err, " returned: connection reset by peer; a read of the stream found no such event")
		})
	}
}

func TestTreeWriterRemove_ARefusalWhoseEnrollmentCannotBeReadIsReportedAsNotRecorded(t *testing.T) {
	env := newWriterEnv()
	write := refusedWrites["remove"](t, env)
	reset := errors.New("connection reset by peer")
	store := &placeReadFailingStore{MemoryTreeStore: env.store, user: writerChild, err: reset}
	w := NewTreeWriter(env.events, store, env.snapshots, newFakeWriterEngine(), env.locker)

	res, err := write.run(w, requester())

	requireRefusal(t, err, write.want.Code)
	require.ErrorIs(t, err, reset)
	require.ErrorContains(t, err, "; the refusal was not recorded: read the place of "+writerChild+" in tree "+writerTree+": connection reset by peer")
	assert.Nil(t, res.Refusal)
	assert.Empty(t, refusalsIn(t, env.events))
}

// lostSaveEvents commits each append to a refusal stream and returns saveErr
// for it. A read of a refusal stream returns its events with readErr.
type lostSaveEvents struct {
	*platform.MemoryEventStore
	saveErr, readErr error
	saves, reads     deadlines
}

func (s *lostSaveEvents) Append(ctx context.Context, stream string, expected int64, events []platform.NewEvent) error {
	err := s.MemoryEventStore.Append(ctx, stream, expected, events)
	if err != nil || stream != RefusalStreamName(writerTree) {
		return err
	}
	s.saves.record(ctx)
	return s.saveErr
}

func (s *lostSaveEvents) ReadStream(ctx context.Context, stream string, from, limit int64) ([]platform.Event, error) {
	events, err := s.MemoryEventStore.ReadStream(ctx, stream, from, limit)
	if err != nil || stream != RefusalStreamName(writerTree) {
		return events, err
	}
	s.reads.record(ctx)
	return events, s.readErr
}

func TestTreeWriter_AFailedSaveIsNotConfirmedByAReadThatFailsPartway(t *testing.T) {
	env := newWriterEnv()
	events := &lostSaveEvents{MemoryEventStore: platform.NewMemoryEventStore(),
		saveErr: errors.New("connection reset by peer"), readErr: errors.New("read timed out")}
	env.events = events
	write := refusedWrites["place with a parent"](t, env)
	w, _ := env.writer()

	res, err := write.run(w, requester())

	requireRefusal(t, err, write.want.Code)
	assert.Nil(t, res.Refusal)
	require.ErrorIs(t, err, events.saveErr)
	require.ErrorIs(t, err, events.readErr)
	require.ErrorContains(t, err, "whether the refusal was recorded is unknown")
}

func TestTreeWriter_AFailedSaveAndTheReadAfterItEachHaveADeadline(t *testing.T) {
	env := newWriterEnv()
	events := &lostSaveEvents{MemoryEventStore: platform.NewMemoryEventStore(), saveErr: errors.New("connection reset by peer")}
	env.events = events
	write := refusedWrites["place with a parent"](t, env)
	w, _ := env.writer()

	res, err := write.run(w, requester())

	requireRefusal(t, err, write.want.Code)
	require.NotNil(t, res.Refusal)
	events.saves.requireOneFlatDeadline(t, "Append")
	events.reads.requireOneFlatDeadline(t, "ReadStream")
}

func TestTreeWriter_ARecordedRefusalLeavesOutASponsorNobodyRecorded(t *testing.T) {
	env := newWriterEnv()
	w, _ := env.writer()
	refused := &PolicyRefusal{Code: policyCodeNoSurvivingSponsor, Message: "refused"}

	_, err := w.recordRefusal(context.Background(), writerTree, &refusalRecord{
		operation: RefusedPlaceFromTank, user: writerChild, requestID: requester().RequestID,
		enrollment: func(context.Context) (string, time.Time, error) { return "", writeTime, nil },
	}, refused)

	require.Same(t, refused, err)
	stored := refusalsIn(t, env.events)
	require.Len(t, stored, 1)
	var payload map[string]any
	require.NoError(t, json.Unmarshal(stored[0].Payload, &payload))
	assert.NotContains(t, payload, "sponsor_id")
	assert.Equal(t, writerChild, payload["user_id"])
}

// cancellingRemoval cancels a context, then plans as inner does.
type cancellingRemoval struct {
	inner  RemovalPlanner
	cancel context.CancelFunc
}

func (r cancellingRemoval) PlanRemoval(v TreeView, user string, mode RemovalMode, sponsors SponsorChooser) ([]ChangeStep, error) {
	r.cancel()
	return r.inner.PlanRemoval(v, user, mode, sponsors)
}

func TestTreeWriterRemove_ACallerCancelledAtTheRefusalStillHasItRecorded(t *testing.T) {
	for name, saveErr := range map[string]error{
		"the save succeeds":        nil,
		"the save's reply is lost": errors.New("connection reset by peer"),
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			env.events = &lostSaveEvents{MemoryEventStore: platform.NewMemoryEventStore(), saveErr: saveErr}
			refusedWrites["remove"](t, env)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			w, _ := env.writer()
			plannedBy(w, func(p *Policy, _ SponsorHistory) { p.Removal = cancellingRemoval{inner: p.Removal, cancel: cancel} })
			r := removeChild()
			r.Actor = requester()

			res, err := w.Remove(ctx, r)

			requireRefusal(t, err, policyCodeRemovalDownlineDoesNotFit)
			require.ErrorIs(t, ctx.Err(), context.Canceled)
			require.NotNil(t, res.Refusal)
			assert.Len(t, refusalsIn(t, env.events), 1)
		})
	}
}

func TestReplayStream_TheTreeIsTheSameWithRefusalsAndWithout(t *testing.T) {
	build := func(t *testing.T, refuse bool) (*writerEnv, *fakeEngineTree) {
		env := newWriterEnv()
		attempt := func(write func(w *TreeWriter) (WriteResult, error), code string) {
			if !refuse {
				return
			}
			w, _ := env.writer()
			res, err := write(w)
			requireRefusal(t, err, code)
			require.NotNil(t, res.Refusal)
		}
		absent := func(w *TreeWriter) (WriteResult, error) {
			r := spillRequest(writerChild, writerAbsentSponsor)
			r.Actor = requester()
			return w.Place(context.Background(), r)
		}
		mustAddRoot(t, env, treeTypeMatrix)
		attempt(absent, policyCodeSponsorNotInTree)
		mustPlace(t, env, writerChild, intPtr(0))
		for slot, user := range []string{writerOther, writerRemoved} {
			r := placeRequest(user, intPtr(slot))
			r.ParentID = writerChild
			w, _ := env.writer()
			require.NoError(t, writeErr(w.Place(context.Background(), r)))
		}
		attempt(func(w *TreeWriter) (WriteResult, error) {
			r := removeChild()
			r.Actor = requester()
			return w.Remove(context.Background(), r)
		}, policyCodeRemovalDownlineDoesNotFit)
		mustRemoveMatrix(t, env, writerOther, PruningHoldingTank)
		stream := streamEvents(t, env.events, TreeStreamName(writerTree))
		shape, err := readTreeShape(TreeStreamName(writerTree), stream[0])
		require.NoError(t, err)
		return env, replayedTree(t, env.events, shape, int64(len(stream)))
	}
	without, want := build(t, false)
	with, got := build(t, true)

	assert.Equal(t, want, got)
	assert.Empty(t, refusalsIn(t, without.events))
	assert.Len(t, refusalsIn(t, with.events), 2)
	trees, err := with.events.ReadCategory(context.Background(), "tree", 0, 0)
	require.NoError(t, err)
	assert.Equal(t, streamEvents(t, with.events, TreeStreamName(writerTree)), trees, "events in the tree category")
}
