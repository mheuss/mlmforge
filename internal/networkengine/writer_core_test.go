package networkengine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
			"and box " + boxID + " has projected version 1; nothing was appended. Reject event e again to project it"},
		"replay": {&TreeReplayError{TreeID: boxID, Stage: TreeReplayStageCreate, Err: boom, noun: "box"},
			"build box " + boxID + " at stage create"},
	} {
		t.Run(name, func(t *testing.T) {
			assert.ErrorContains(t, tc.err, tc.want)
			assert.NotContains(t, strings.ToLower(tc.err.Error()), "tree")
		})
	}
}

func TestWriterCore_RebuildsAnotherKindFromItsStream(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a", "b")

	prep, engine, err := env.prepare(t)

	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, engine.boxes[boxID])
	assert.Equal(t, 2, prep.nodes)
	assert.Empty(t, prep.warnings)
}

func TestWriterCore_RestoresASnapshotWhenTheStoreHoldsNoRows(t *testing.T) {
	env := newBoxEnv()
	env.fill(t)
	c, _ := env.core()
	warning, _, stored := c.takeSnapshot(context.Background(), boxID, "", 1)
	require.True(t, stored, warning)

	prep, engine, err := env.prepare(t)

	require.NoError(t, err)
	assert.Equal(t, 1, engine.restored)
	assert.Empty(t, prep.warnings)
}

func TestWriterCore_RedeliversAnEarlierEventAndProjectsItsOwn(t *testing.T) {
	ctx := context.Background()
	env := newBoxEnv()
	env.fill(t, "a")
	earlier := env.save(t, boxChanged, boxPayload{Item: "b"})
	c, engine := env.core()
	prep, err := c.prepare(ctx, boxID, "")
	require.NoError(t, err)

	caught, err := c.catchUp(ctx, boxID, "box-"+boxID, "", *prep.last, prep.loaded, prep.found)

	require.NoError(t, err)
	assert.Equal(t, &CaughtUpEvent{EventID: earlier.ID, Version: 3, Type: boxChanged}, caught)
	assert.Equal(t, []string{"redeliver"}, env.store.projectionCalls)
	own := env.save(t, boxChanged, boxPayload{Item: "c"})
	require.NoError(t, c.project(ctx, "box-"+boxID, "", own.ID, own.Version))
	assert.Equal(t, []string{"redeliver", "project"}, env.store.projectionCalls)
	assert.Equal(t, []string{"a", "b", "c"}, engine.boxes[boxID])
}

func TestWriterCore_MessagesNameItsKind(t *testing.T) {
	boom := errors.New("boom")
	ctx := context.Background()
	requireBoxMessages(t, map[string]messageCase{
		"a lock wait": {func(t *testing.T, env *boxEnv) string {
			unlock, err := env.locker.Lock(ctx, uuid.MustParse(boxID))
			require.NoError(t, err)
			defer func() { require.NoError(t, unlock()) }()
			c, _ := env.core()
			_, err = c.lock(ctx, uuid.MustParse(boxID))
			require.Error(t, err)
			return err.Error()
		}, "waited 50ms for the lock on box " + boxID},
		"a failed lock": {func(t *testing.T, env *boxEnv) string {
			env.locker = immediateErrLocker{boom}
			c, _ := env.core()
			_, err := c.lock(ctx, uuid.MustParse(boxID))
			require.Error(t, err)
			return err.Error()
		}, "lock box " + boxID + ": boom"},
		"a failed store read": {func(t *testing.T, env *boxEnv) string {
			env.store.readErr = boom
			return env.prepareErr(t)
		}, "active rows of box " + boxID},
		"a moved stream": {func(t *testing.T, env *boxEnv) string {
			env.store.version, env.store.items = 1, nil
			env.save(t, boxChanged, boxPayload{Item: "b"})
			return env.prepareErr(t)
		}, "box " + boxID + " had projected version 1 before its load, and stream box-" + boxID},
		"no projection": {func(t *testing.T, env *boxEnv) string {
			env.store.version, env.store.items = 0, nil
			return env.prepareErr(t)
		}, "box " + boxID + " has no projection row and stream box-" + boxID},
		"a pending rejection": {func(t *testing.T, env *boxEnv) string {
			bad := env.save(t, boxChanged, boxPayload{Item: "b"})
			env.save(t, boxRejected, boxRejectionOf(bad))
			return env.prepareErr(t)
		}, "nothing was appended. Reject event "},
		"an applied rejection of another event": {func(t *testing.T, env *boxEnv) string {
			env.save(t, boxRejected, boxPayload{EventID: uuid.NewString(), Version: 1, Type: boxChanged})
			env.store.version = 3
			env.snapshot(t, 3, boxShape, `["a"]`)
			return env.prepareErr(t)
		}, "at version 3 of stream box-" + boxID + " names rejected version 1, not 2"},
		"a failed catch-up": {func(t *testing.T, env *boxEnv) string {
			env.save(t, boxChanged, boxPayload{Item: "b"})
			c, engine := env.core()
			prep, err := c.prepare(ctx, boxID, "")
			require.NoError(t, err)
			engine.boxes[boxID] = []string{"x", "y", "z"}
			_, err = c.catchUp(ctx, boxID, "box-"+boxID, "", *prep.last, prep.loaded, prep.found)
			require.Error(t, err)
			return err.Error()
		}, "in stream box-" + boxID + " returned: the box is full"},
		"catch-up at a rejection of another event": {func(t *testing.T, env *boxEnv) string {
			last := env.save(t, boxRejected, boxPayload{EventID: uuid.NewString(), Version: 1, Type: boxChanged})
			c, _ := env.core()
			_, err := c.catchUp(ctx, boxID, "box-"+boxID, "", last, 3, true)
			require.Error(t, err)
			return err.Error()
		}, "at version 3 of stream box-" + boxID + " names rejected version 1, not 2"},
		"a type catch-up does not know": {func(t *testing.T, env *boxEnv) string {
			last := env.save(t, EventTypeNodePlaced, boxPayload{})
			c, _ := env.core()
			_, err := c.catchUp(ctx, boxID, "box-"+boxID, "", last, 2, true)
			require.Error(t, err)
			return strings.ReplaceAll(err.Error(), EventTypeNodePlaced, "")
		}, "which catch-up does not redeliver; nothing was appended"},
		"a snapshot of another type": {func(t *testing.T, env *boxEnv) string {
			env.snapshot(t, 2, treeTypeBinary, "[]")
			return env.prepareWarning(t)
		}, "the snapshot of box " + boxID + " records box type binary, and version 1 of stream box-" + boxID + " records unilevel"},
		"a snapshot that does not match": {func(t *testing.T, env *boxEnv) string {
			env.snapshot(t, 2, boxShape, `["z"]`)
			return env.prepareWarning(t)
		}, "the snapshot of box " + boxID + " at version 2 could not be used (build box " + boxID + " at stage membership"},
		"a snapshot of a rejected event": {func(t *testing.T, env *boxEnv) string {
			bad := env.save(t, boxChanged, boxPayload{Item: "b"})
			env.save(t, boxRejected, boxRejectionOf(bad))
			env.store.version = 4
			env.snapshot(t, 3, boxShape, `["a","b"]`)
			return env.prepareWarning(t)
		}, "the snapshot of box " + boxID + " is at version 3, and rejection "},
		"a snapshot not taken": {func(t *testing.T, env *boxEnv) string {
			c, engine := env.core()
			engine.fail = boom
			return strings.Join(c.maybeSnapshot(ctx, boxID, "", 2, prepared{}), "\n")
		}, "taking a snapshot of box " + boxID + " at version 2 returned: boom"},
		"a structure not created": {func(t *testing.T, env *boxEnv) string {
			c, engine := env.core()
			engine.fail = boom
			_, err := c.prepare(ctx, boxID, "")
			require.Error(t, err)
			return err.Error()
		}, "create box " + boxID + " in the engine; nothing was appended: build box " + boxID},
	})
}

// boxRefusal records a refused box write.
type boxRefusal struct{ t *testing.T }

func (r boxRefusal) refusalEvent(_ context.Context, id string, refusal storedRefusal) (platform.NewEvent, error) {
	return boxEvent(r.t, "box.refused", boxPayload{BoxID: id, Code: refusal.code, Message: refusal.message}), nil
}

func (r boxRefusal) checkStored(platform.Event) error { return nil }

// writeItem adds item to the box through a fresh core, after check.
func writeItem(t *testing.T, env *boxEnv, item string, check error) (WriteResult, error) {
	t.Helper()
	c, _ := env.core()
	return c.write(context.Background(), structureWrite[string]{
		id: uuid.MustParse(boxID),
		build: func(string) (platform.NewEvent, writeCheck, error) {
			return boxEvent(t, boxChanged, boxPayload{Item: item}), func(context.Context) error { return check }, nil
		},
		refusal: boxRefusal{t},
	})
}

func loadBox(t *testing.T, env *boxEnv) (LoadResult, *boxEngine, error) {
	t.Helper()
	c, engine := env.core()
	res, err := c.load(context.Background(), structureLoad[string]{id: uuid.MustParse(boxID)})
	return res, engine, err
}

func TestWriterCore_WritesAndLoadsAnotherKind(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")

	res, err := writeItem(t, env, "b", nil)

	require.NoError(t, errors.Join(err, res.ProjectionErr, res.ReleaseErr))
	assert.Equal(t, int64(3), res.Version)
	assert.Equal(t, "box-"+boxID, res.Stream)
	saved := env.save(t, boxChanged, boxPayload{Item: "c"})
	loaded, engine, err := loadBox(t, env)
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b", "c"}, engine.boxes[boxID])
	assert.Equal(t, &CaughtUpEvent{EventID: saved.ID, Version: 4, Type: boxChanged}, loaded.CaughtUp)
	assert.Equal(t, 3, loaded.Nodes)
}

// claimRecorder records the claim key of each event it appends.
type claimRecorder struct {
	platform.EventStore
	keys []string
}

func (e *claimRecorder) Append(ctx context.Context, stream string, expected int64, events []platform.NewEvent) error {
	for _, ev := range events {
		e.keys = append(e.keys, ev.ClaimKey)
	}
	return e.EventStore.Append(ctx, stream, expected, events)
}

func TestWriterCore_OnlyAStructuresFirstEventClaimsItsID(t *testing.T) {
	env := newBoxEnv()
	events := &claimRecorder{EventStore: env.events}
	env.events = events
	create := func() (platform.NewEvent, writeCheck, error) {
		event, err := newTreeEvent(boxCreated, boxPayload{BoxID: boxID}, nil)
		return event, nil, err
	}

	created, err := planned(t, env, create)
	require.NoError(t, errors.Join(err, created.ProjectionErr))
	changed, err := writeItem(t, env, "a", nil)
	require.NoError(t, errors.Join(err, changed.ProjectionErr))

	assert.Equal(t, []string{"structure:" + boxID, ""}, events.keys)
}

// planned runs a write of the box through a fresh core, with plan in place of build.
func planned(t *testing.T, env *boxEnv, plan func() (platform.NewEvent, writeCheck, error)) (WriteResult, error) {
	t.Helper()
	c, _ := env.core()
	return c.write(context.Background(), structureWrite[string]{
		id:      uuid.MustParse(boxID),
		plan:    func(context.Context, string) (platform.NewEvent, writeCheck, error) { return plan() },
		refusal: boxRefusal{t},
	})
}

func TestWriterCore_APlanThatChangesNothingCatchesUpAndAppendsNothing(t *testing.T) {
	for name, nothing := range map[string]error{
		"bare":    errNothingToChange,
		"wrapped": fmt.Errorf("plan the box: %w", errNothingToChange),
	} {
		t.Run(name, func(t *testing.T) {
			env := newBoxEnv()
			env.fill(t, "a")
			saved := env.save(t, boxChanged, boxPayload{Item: "b"})

			res, err := planned(t, env, func() (platform.NewEvent, writeCheck, error) {
				return platform.NewEvent{}, nil, nothing
			})

			require.NoError(t, err)
			assert.Equal(t, WriteResult{Stream: "box-" + boxID, Unchanged: true,
				CaughtUp: &CaughtUpEvent{EventID: saved.ID, Version: 3, Type: boxChanged}}, res)
			assert.Equal(t, saved.ID, lastEvent(t, env.events, "box-"+boxID).ID)
			assert.Equal(t, []string{"a", "b"}, env.store.items)
		})
	}
}

func TestWriterCore_ABuiltWriteWithNoCheckIsRefused(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")
	before := lastEvent(t, env.events, "box-"+boxID)
	c, _ := env.core()

	_, err := c.write(context.Background(), structureWrite[string]{
		id: uuid.MustParse(boxID),
		build: func(string) (platform.NewEvent, writeCheck, error) {
			return boxEvent(t, boxChanged, boxPayload{Item: "b"}), nil, nil
		},
	})

	require.EqualError(t, err, fmt.Sprintf("the %q write to stream box-%s has no plan and no check; nothing was appended", boxChanged, boxID))
	assert.Equal(t, before.ID, lastEvent(t, env.events, "box-"+boxID).ID)
	assert.Equal(t, []string{"a"}, env.store.items)
}

func TestWriterCore_APlanWithNoCheckIsAppended(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a")

	res, err := planned(t, env, func() (platform.NewEvent, writeCheck, error) {
		return boxEvent(t, boxChanged, boxPayload{Item: "b"}), nil, nil
	})

	require.NoError(t, errors.Join(err, res.ProjectionErr))
	assert.False(t, res.Unchanged)
	assert.Equal(t, int64(3), res.Version)
	assert.Equal(t, []string{"a", "b"}, env.store.items)
}

func TestTreeWriter_ARefusedWriteWithNoRecordStoresNothing(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	w, _ := env.writer()

	res, err := w.write(context.Background(), writeSpec{
		treeID: uuid.MustParse(writerTree),
		shape:  treeShape{treeType: treeTypeUnilevel},
		build: func(treeShape) (platform.NewEvent, writeCheck, error) {
			return platform.NewEvent{}, func(context.Context) error {
				return &PolicyRefusal{Code: policyCodeSponsorNotInTree}
			}, nil
		},
	})

	requireRefusal(t, err, policyCodeSponsorNotInTree)
	assert.Nil(t, res.Refusal)
	assert.Empty(t, streamEvents(t, env.events, RefusalStreamName(writerTree)))
}

func TestWriterCore_StoresARefusalOnItsKindsStream(t *testing.T) {
	for code, want := range map[RefusalCode]int{"box_closed": 1, "box_missing": 0} {
		t.Run(string(code), func(t *testing.T) {
			env := newBoxEnv()
			env.fill(t)
			refusal := refusedAs(code, errors.New("no"))

			res, err := writeItem(t, env, "a", refusal)

			require.Equal(t, refusal, err)
			stored, readErr := env.events.ReadStream(context.Background(), "box_refusal-"+boxID, 1, 0)
			require.NoError(t, readErr)
			require.Len(t, stored, want)
			if want == 1 {
				assert.Equal(t, &RecordedRefusal{Stream: "box_refusal-" + boxID, EventID: stored[0].ID}, res.Refusal)
				assert.JSONEq(t, `{"box_id":"`+boxID+`","code":"box_closed","message":"no"}`, string(stored[0].Payload))
			}
		})
	}
}

// rejectBoxEvent rejects target through a fresh core.
func rejectBoxEvent(t *testing.T, env *boxEnv, target platform.Event) (RejectResult, error) {
	t.Helper()
	c, _ := env.core()
	return c.reject(context.Background(), structureReject[string]{
		id: uuid.MustParse(boxID), eventID: uuid.MustParse(target.ID),
		build: func(last platform.Event) (platform.NewEvent, error) {
			return boxEvent(t, boxRejected, boxRejectionOf(last)), nil
		},
	})
}

func TestWriterCore_RefusesToRejectWhatItsKindForbids(t *testing.T) {
	env := newBoxEnv()
	created := env.save(t, boxCreated, boxPayload{})

	_, err := rejectBoxEvent(t, env, created)

	require.EqualError(t, err, fmt.Sprintf("stream box-%s ends with event %s at version 1 of type %q, which reject-event does not reject; "+
		"nothing was appended", boxID, created.ID, boxCreated))
}

func TestWriterCore_ResumingARejectionItsKindForbidsDoesNotAdvanceTheStore(t *testing.T) {
	env := newBoxEnv()
	created := env.save(t, boxCreated, boxPayload{})
	env.store.version = 1
	env.save(t, boxRejected, boxRejectionOf(created))

	res, err := rejectBoxEvent(t, env, created)

	require.NoError(t, err)
	assert.Equal(t, RejectOutcomeResumed, res.Outcome)
	require.ErrorContains(t, res.ProjectionErr, fmt.Sprintf("a box event of type %q cannot be rejected", boxCreated))
	assert.Equal(t, int64(1), env.store.version)
}

func TestWriterCore_RulesOutEvidenceBeforeItsKindDecides(t *testing.T) {
	last := platform.Event{ID: uuid.NewString()}
	full := &CatchUpFailedError{EventID: last.ID, Err: errBoxFull}
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"the kind's evidence":           {full, true},
		"a canceled retry":              {errors.Join(full, context.Canceled), false},
		"a retry past its deadline":     {errors.Join(full, context.DeadlineExceeded), false},
		"a refusal with a failed build": {&RefusedAfterFailedBuildError{Refusal: errors.New("moved"), Build: full}, false},
		"a failed drop":                 {&TreeReplayError{Stage: TreeReplayStageDrop, Err: full}, false},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := newBoxEnv().core()

			got, err := c.rejectionEvidence(context.Background(), boxID, "", last, tc.err)

			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestWriterCore_RejectsAnotherKindsStuckEvent(t *testing.T) {
	env := newBoxEnv()
	env.fill(t, "a", "b", "c")
	stuck := env.save(t, boxChanged, boxPayload{Item: "d"})
	_, err := writeItem(t, env, "e", nil)
	require.ErrorIs(t, err, errBoxFull)

	res, err := rejectBoxEvent(t, env, stuck)

	require.NoError(t, errors.Join(err, res.ProjectionErr))
	assert.Equal(t, RejectOutcomeRejected, res.Outcome)
	loaded, engine, err := loadBox(t, env)
	require.NoError(t, err)
	assert.Equal(t, 3, loaded.Nodes)
	assert.Equal(t, []string{"a", "b", "c"}, engine.boxes[boxID])
	again, err := rejectBoxEvent(t, env, stuck)
	require.NoError(t, err)
	assert.Equal(t, RejectOutcomeAlreadyApplied, again.Outcome)
}
