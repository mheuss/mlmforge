package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// treeCall makes one write as actor for reason, and returns any error it met.
type treeCall func(w *TreeWriter, actor Actor, reason string) error

// writeErr returns a write's error or its projection error.
func writeErr(res WriteResult, err error) error { return errors.Join(err, res.ProjectionErr) }

// treeWrites holds a setup for each write under test, by name.
var treeWrites = map[string]func(t *testing.T, env *writerEnv) treeCall{
	"add root": func(*testing.T, *writerEnv) treeCall {
		return func(w *TreeWriter, actor Actor, reason string) error {
			r := unilevelRootRequest()
			r.Actor, r.Reason = actor, reason
			return writeErr(w.AddRoot(context.Background(), r))
		}
	},
	"place": func(t *testing.T, env *writerEnv) treeCall {
		mustAddRoot(t, env, treeTypeUnilevel)
		return func(w *TreeWriter, actor Actor, reason string) error {
			r := placeRequest(writerChild, nil)
			r.Actor, r.Reason = actor, reason
			return writeErr(w.Place(context.Background(), r))
		}
	},
	"place by spillover": func(t *testing.T, env *writerEnv) treeCall {
		mustAddRoot(t, env, treeTypeMatrix)
		return func(w *TreeWriter, actor Actor, reason string) error {
			r := spillRequest(writerChild, writerRoot)
			r.Actor, r.Reason = actor, reason
			return writeErr(w.Place(context.Background(), r))
		}
	},
	"place from tank": func(t *testing.T, env *writerEnv) treeCall {
		tankSAndX(t, env)
		return func(w *TreeWriter, actor Actor, reason string) error {
			r := fromTank(fromTankS, "", nil)
			r.Actor, r.Reason = actor, reason
			return writeErr(w.PlaceFromTank(context.Background(), r))
		}
	},
	"drop from tank": func(t *testing.T, env *writerEnv) treeCall {
		tankSAndX(t, env)
		return func(w *TreeWriter, actor Actor, reason string) error {
			r := dropRequest(fromTankS)
			r.Actor, r.Reason = actor, reason
			return writeErr(w.DropFromTank(context.Background(), r))
		}
	},
	"remove": func(t *testing.T, env *writerEnv) treeCall {
		mustAddRoot(t, env, treeTypeUnilevel)
		mustPlace(t, env, writerChild, nil)
		return func(w *TreeWriter, actor Actor, reason string) error {
			r := removeChild()
			r.Actor, r.Reason = actor, reason
			return writeErr(w.Remove(context.Background(), r))
		}
	},
	"move": func(t *testing.T, env *writerEnv) treeCall {
		mustAddRoot(t, env, treeTypeUnilevel)
		mustPlace(t, env, writerChild, nil)
		mustPlace(t, env, writerOther, nil)
		return func(w *TreeWriter, actor Actor, reason string) error {
			r := moveRequest(writerOther, writerChild, nil)
			r.Actor, r.Reason = actor, reason
			return writeErr(w.Move(context.Background(), r))
		}
	},
	"reject": func(t *testing.T, env *writerEnv) treeCall {
		stuck := stuckPlacement(t, env)
		return func(w *TreeWriter, actor Actor, reason string) error {
			r := rejectRequest(stuck.ID)
			r.Actor, r.Reason = actor, reason
			res, err := w.Reject(context.Background(), r)
			return errors.Join(err, res.ProjectionErr)
		}
	},
}

func TestTreeWriter_EveryAppendRecordsItsActorAndReason(t *testing.T) {
	for name, setup := range treeWrites {
		for _, verified := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, verified %t", name, verified), func(t *testing.T) {
				env := newWriterEnv()
				call := setup(t, env)
				before := len(streamEvents(t, env.events, TreeStreamName(writerTree)))
				actor := Actor{Type: ActorTypeAdmin, ID: uuid.NewString(), Verified: verified, Permission: "tree." + name, RequestID: uuid.NewString()}
				w, _ := env.writer()

				require.NoError(t, call(w, actor, " because "))

				events := streamEvents(t, env.events, TreeStreamName(writerTree))
				require.Len(t, events, before+1)
				want := treeEventMetadata{ActorType: ActorTypeAdmin, ActorID: actor.ID, ActorVerified: verified, Permission: actor.Permission,
					RequestID: actor.RequestID, Reason: "because"}
				if name == "reject" {
					want.Reason = ""
					_, payload := rejectionIn(t, env)
					assert.Equal(t, "because", payload.Reason)
				}
				var got treeEventMetadata
				require.NoError(t, json.Unmarshal(events[before].Metadata, &got))
				assert.Equal(t, want, got)
			})
		}
	}
}

func TestTreeWriter_ARequestWithNoActorReachesNoStoreLockOrEngine(t *testing.T) {
	for name, setup := range treeWrites {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			call := setup(t, env)
			w, engine := isolatedWriter(t)

			err := call(w, Actor{}, testReason)

			require.EqualError(t, err, "the request has no actor_type")
			assert.Empty(t, engine.calls, "engine calls")
		})
	}
}

// lastPayload decodes the payload of the last event in writerTree's stream.
func lastPayload[T any](t *testing.T, env *writerEnv) T {
	t.Helper()
	events := streamEvents(t, env.events, TreeStreamName(writerTree))
	require.NotEmpty(t, events)
	var p T
	require.NoError(t, json.Unmarshal(events[len(events)-1].Payload, &p))
	return p
}

// eastern is a zone that is not UTC.
var eastern = time.FixedZone("UTC-5", -5*60*60)

// tickingLocker moves the clock to after when it grants a lock.
type tickingLocker struct {
	TreeLocker
	clock *time.Time
	after time.Time
}

func (l tickingLocker) Lock(ctx context.Context, treeID uuid.UUID) (func() error, error) {
	unlock, err := l.TreeLocker.Lock(ctx, treeID)
	*l.clock = l.after
	return unlock, err
}

func TestTreeWriter_ItsClockUnderTheLockTimesARemovalAMoveAndADrop(t *testing.T) {
	granted := time.Date(2026, 12, 22, 14, 30, 0, 0, time.UTC)
	for name, recorded := range map[string]func(t *testing.T, env *writerEnv) time.Time{
		"remove": func(t *testing.T, env *writerEnv) time.Time {
			return lastPayload[NodesChangedPayload](t, env).ChangedAt
		},
		"move": func(t *testing.T, env *writerEnv) time.Time {
			return lastPayload[NodesChangedPayload](t, env).ChangedAt
		},
		"drop from tank": func(t *testing.T, env *writerEnv) time.Time {
			return lastPayload[TankEntryDroppedPayload](t, env).DroppedAt
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			call := treeWrites[name](t, env)
			clock := granted.Add(-time.Minute)
			w := NewTreeWriter(env.events, env.store, env.snapshots, newFakeWriterEngine(),
				tickingLocker{TreeLocker: env.locker, clock: &clock, after: granted.In(eastern)},
				withClock(func() time.Time { return clock }))

			require.NoError(t, call(w, testActor, testReason))

			assert.Equal(t, granted, recorded(t, env))
		})
	}
}

func TestTreeWriter_ARemovalMoveDropOrRejectionWithNoReasonReachesNoStoreLockOrEngine(t *testing.T) {
	subject := map[string]string{
		"remove":         "remove " + writerChild + " from tree " + writerTree,
		"move":           "move " + writerOther + " in tree " + writerTree,
		"drop from tank": "drop " + fromTankS + " from the holding tank of tree " + writerTree,
		"reject":         "reject event ",
	}
	for name, want := range subject {
		for _, reason := range []string{"", " \t\n"} {
			t.Run(fmt.Sprintf("%s with %q", name, reason), func(t *testing.T) {
				env := newWriterEnv()
				call := treeWrites[name](t, env)
				w, engine := isolatedWriter(t)

				err := call(w, testActor, reason)

				require.ErrorContains(t, err, want)
				require.ErrorContains(t, err, ": the reason is empty after trimming whitespace; nothing was appended")
				assert.Empty(t, engine.calls, "engine calls")
			})
		}
	}
}

func TestTreeWriter_APlacementFromTheTankNeedsNoReason(t *testing.T) {
	env := newWriterEnv()
	call := treeWrites["place from tank"](t, env)
	w, _ := env.writer()

	require.NoError(t, call(w, testActor, ""))
}

func TestTreeWriter_ANamedEnrollmentTimeWithNoReasonReachesNoStoreLockOrEngine(t *testing.T) {
	for name, want := range map[string]string{
		"add root":           "add root " + writerRoot + " to tree " + writerTree,
		"place":              "place " + writerChild + " in tree " + writerTree,
		"place by spillover": "place " + writerChild + " in tree " + writerTree,
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			call := treeWrites[name](t, env)
			w, engine := isolatedWriter(t)

			err := call(w, testActor, " ")

			require.EqualError(t, err, want+": the request names enrollment time 2026-09-23T12:00:00Z and gives no reason; nothing was appended")
			assert.Empty(t, engine.calls, "engine calls")
		})
	}
}

func TestTreeWriter_AnUnnamedEnrollmentTimeIsTheWritersClock(t *testing.T) {
	now := time.Date(2026, 12, 22, 9, 30, 0, 0, eastern)
	want := time.Date(2026, 12, 22, 14, 30, 0, 0, time.UTC)

	t.Run("add root", func(t *testing.T) {
		env := newWriterEnv()
		w, _ := env.writer(withClock(at(now)))
		r := unilevelRootRequest()
		r.EnrolledAt, r.Reason = time.Time{}, ""

		require.NoError(t, writeErr(w.AddRoot(context.Background(), r)))

		assert.Equal(t, want, lastPayload[RootAddedPayload](t, env).EnrolledAt)
	})
	for name, tc := range map[string]struct {
		treeType string
		request  PlaceRequest
	}{
		"place":              {treeTypeUnilevel, placeRequest(writerChild, nil)},
		"place by spillover": {treeTypeMatrix, spillRequest(writerChild, writerRoot)},
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, tc.treeType)
			w, _ := env.writer(withClock(at(now)))
			r := tc.request
			r.EnrolledAt, r.Reason = time.Time{}, ""

			require.NoError(t, writeErr(w.Place(context.Background(), r)))

			assert.Equal(t, want, lastPayload[NodePlacedPayload](t, env).EnrolledAt)
		})
	}
}

// replayedTree replays events into a fresh engine and returns the tree it holds.
func replayedTree(t *testing.T, events platform.EventStore, shape treeShape, to int64) *fakeEngineTree {
	t.Helper()
	engine := newFakeWriterEngine()
	require.NoError(t, engine.CreateMatrixTree(context.Background(), writerTree, shape.width, shape.spillover))
	_, err := replayStream(context.Background(), events, engine, writerTree, shape, 1, to)
	require.NoError(t, err)
	return engine.trees[writerTree]
}

func TestReplayStream_TheTreeDoesNotDependOnTheMetadata(t *testing.T) {
	env := newWriterEnv()
	tankSAndX(t, env)
	mustPlace(t, env, writerChild, intPtr(0))
	w, _ := env.writer()
	require.NoError(t, writeErr(w.PlaceFromTank(context.Background(), fromTank(fromTankS, "", nil))))
	drop := mustDrop(t, env, fromTankX)
	stream := TreeStreamName(writerTree)
	refused := absentSponsorPlacement()
	refused.UserID, refused.TreeType, refused.Position = testUserUUID(4), treeTypeMatrix, intPtr(2)
	payload, err := json.Marshal(refused)
	require.NoError(t, err)
	stuck := platform.NewEvent{ID: uuid.NewString(), Type: EventTypeNodePlaced, Payload: payload, Metadata: json.RawMessage(`{}`)}
	require.NoError(t, env.events.Append(context.Background(), stream, drop.Version, []platform.NewEvent{stuck}))
	w, _ = env.writer()
	rejected, err := w.Reject(context.Background(), rejectRequest(stuck.ID))
	require.NoError(t, err)
	require.NoError(t, rejected.ProjectionErr)
	stored := streamEvents(t, env.events, stream)
	require.Equal(t, EventTypeEventRejected, stored[len(stored)-1].Type)
	for _, ev := range stored {
		require.NotNil(t, ev.Metadata, "metadata at version %d", ev.Version)
	}
	shape, err := readTreeShape(stream, stored[0])
	require.NoError(t, err)
	want := replayedTree(t, env.events, shape, int64(len(stored)))
	require.Contains(t, want.nodes, fromTankS)

	for name, metadata := range map[string]json.RawMessage{
		"none":          nil,
		"another actor": json.RawMessage(`{"actor_type":"service","actor_id":"` + writerOther + `","reason":"another reason"}`),
		"not an object": json.RawMessage(`"text"`),
		"payload keys":  json.RawMessage(`{"tree_id":"x","user_id":"y","steps":[],"rejected_event_id":"z"}`),
	} {
		t.Run(name, func(t *testing.T) {
			copied := platform.NewMemoryEventStore()
			for i, ev := range stored {
				require.NoError(t, copied.Append(context.Background(), stream, int64(i),
					[]platform.NewEvent{{ID: ev.ID, Type: ev.Type, Payload: ev.Payload, Metadata: metadata}}))
			}

			assert.Equal(t, want, replayedTree(t, copied, shape, int64(len(stored))))
		})
	}
}
