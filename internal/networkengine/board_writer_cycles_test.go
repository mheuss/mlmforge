package networkengine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// heldCycles is a board store that notes whether the lock was held when it read the cycles.
type heldCycles struct {
	BoardStore
	locked, read *bool
}

func (s heldCycles) SavedCycles(ctx context.Context, structureID string, from, to time.Time) ([]SavedBoardCycle, error) {
	*s.read = *s.locked
	return s.BoardStore.SavedCycles(ctx, structureID, from, to)
}

// notingLocker notes whether its lock is held.
type notingLocker struct {
	TreeLocker
	locked *bool
}

func (l notingLocker) Lock(ctx context.Context, id uuid.UUID) (func() error, error) {
	unlock, err := l.TreeLocker.Lock(ctx, id)
	*l.locked = err == nil
	return func() error {
		*l.locked = false
		return unlock()
	}, err
}

// writerAt returns a writer whose clock stands at now.
func (e *boardEnv) writerAt(t *testing.T, now time.Time) *BoardWriter {
	t.Helper()
	w := e.writer(t)
	w.now = func() time.Time { return now }
	return w
}

func TestBoardWriter_SavedCyclesRefusesAnEndThatHasNotPassed(t *testing.T) {
	ctx, env, clock := context.Background(), newCreatedBoards(t, bottomBoards()), writeTime.Add(time.Hour)
	w := env.writerAt(t, clock.Add(2*time.Millisecond))
	for name, end := range map[string]time.Time{"a second later": clock.Add(time.Second), "later in the clock's second": clock.Add(time.Millisecond)} {
		_, err := w.SavedCycles(ctx, boardStructure, writeTime, end)
		requireCode(t, err, RefusalPeriodNotEnded)
		require.EqualError(t, err, "read the cycles of board plan "+boardStructure+": the end "+end.Format(time.RFC3339Nano)+
			" is later than the writer's clock, which reads "+clock.Format(time.RFC3339)+" to the second; no cycles were read", name)
	}

	_, err := w.SavedCycles(ctx, boardStructure, writeTime, clock)
	require.NoError(t, err)
}

func TestBoardWriter_SavedCyclesAreReadUnderTheLock(t *testing.T) {
	ctx, locked, readLocked := context.Background(), false, false
	env := newCreatedBoards(t, bottomBoards())
	saved := env.run(t, joining(1, 2, 3)...).Cycles
	env.store = heldCycles{env.store, &locked, &readLocked}
	env.locker = notingLocker{env.locker, &locked}

	w := env.writer(t)
	w.now = func() time.Time {
		if locked {
			return writeTime.Add(time.Second)
		}
		return writeTime // a clock read before the lock would refuse the end
	}

	cycles, err := w.SavedCycles(ctx, boardStructure, writeTime, writeTime.Add(time.Second))

	require.NoError(t, err)
	require.True(t, readLocked, "expected the lock to be held at the read")
	require.False(t, locked, "the lock is held after the read")
	require.Len(t, cycles, 1)
	require.Equal(t, firstTree, cycles[0].StructureID)
	require.Equal(t, saved[0].BoardID, cycles[0].BoardID)
	require.Equal(t, testUserUUID(1), cycles[0].CycledMember)
	require.Equal(t, CycledMemberReentered, cycles[0].CycledMemberOutcome)
	require.Equal(t, saved[0].ReEntryBoardID, cycles[0].ReEntryBoard)
	require.Len(t, cycles[0].NewBoards, 2)
}

func TestBoardWriter_SavedCyclesReportsAFailedUnlock(t *testing.T) {
	env, broken := newCreatedBoards(t, bottomBoards()), errors.New("unlock failed")
	env.locker = releaseFailingLocker{broken}

	_, err := env.writerAt(t, writeTime.Add(time.Second)).SavedCycles(context.Background(), boardStructure, writeTime, writeTime.Add(time.Second))

	require.ErrorIs(t, err, broken)
}

func TestBoardWriter_SavedCyclesRefusesRowsBehindTheEvents(t *testing.T) {
	env := newCreatedBoards(t, bottomBoards())
	env.run(t, joining(1, 2)...)
	env.saveBoardEvent(t, EventTypeBoardChanged, changedBoardPayload())

	cycles, err := env.writerAt(t, writeTime.Add(time.Hour)).SavedCycles(context.Background(), boardStructure, writeTime, writeTime.Add(time.Hour))

	require.EqualError(t, err, "board plan "+boardStructure+" has projected version 3, and stream "+BoardStreamName(boardStructure)+
		" ends at version 4; no cycles were read")
	require.Empty(t, cycles)
}

func TestBoardWriter_SavedCyclesRefusesABoardPlanWithNoRow(t *testing.T) {
	env := newEmptyBoardEnv(t)
	env.saveBoardEvent(t, EventTypeBoardCreated, createdBoardPayload())

	_, err := env.writerAt(t, writeTime.Add(time.Hour)).SavedCycles(context.Background(), boardStructure, writeTime, writeTime.Add(time.Hour))

	require.EqualError(t, err, "board plan "+boardStructure+" has no board_plans row, and stream "+BoardStreamName(boardStructure)+
		" ends at version 1; no cycles were read")
}

func TestBoardWriter_SavedCyclesRefusesARequestItCannotAnswer(t *testing.T) {
	ctx, w := context.Background(), newCreatedBoards(t, bottomBoards()).writer(t)
	for name, end := range map[string]time.Time{"no time": writeTime, "an end before the start": writeTime.Add(-time.Millisecond)} {
		_, err := w.SavedCycles(ctx, boardStructure, writeTime, end)
		requireCode(t, err, RefusalInvalidRequest)
		require.EqualError(t, err, "read the cycles of board plan "+boardStructure+": the start "+writeTime.Format(time.RFC3339Nano)+
			" is not before the end "+end.Format(time.RFC3339Nano), name)
	}
	_, err := w.SavedCycles(ctx, otherBoardStructure, writeTime, writeTime.Add(time.Hour))
	requireCode(t, err, RefusalBoardPlanNotFound)
}
