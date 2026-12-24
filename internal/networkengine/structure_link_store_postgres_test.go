package networkengine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPostgresStructureLinkStore(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	runStructureLinkStoreSuite(t, func(t *testing.T) StructureLinkStore {
		return NewPostgresStructureLinkStore(pgContainer.NewPool(t))
	})
}

// linkAnswer is what one call to the store returned.
type linkAnswer struct {
	link StructureLink
	err  error
}

// queueBehind runs calls once blocker holds its lock, waits until each one waits
// on a lock, and ends blocker.
func queueBehind(t *testing.T, pool *pgxpool.Pool, app string, blocker pgx.Tx, calls ...func() (StructureLink, error)) []linkAnswer {
	t.Helper()
	answers := make(chan linkAnswer, len(calls))
	for _, call := range calls {
		go func() {
			link, err := call()
			answers <- linkAnswer{link, err}
		}()
	}
	waitForAppLockWaiters(t, pool, app, len(calls))
	require.NoError(t, blocker.Rollback(context.Background()))
	var got []linkAnswer
	for range calls {
		got = append(got, receiveWithin(t, answers, 10*time.Second, "a call queued behind the blocker"))
	}
	return got
}

// openTx begins a transaction the test rolls back when it ends.
func openTx(t *testing.T, pool *pgxpool.Pool) pgx.Tx {
	t.Helper()
	tx, err := pool.Begin(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

// winnerAndLoser returns the answer with no error and the one with an error.
func winnerAndLoser(t *testing.T, answers []linkAnswer) (winner, loser linkAnswer) {
	t.Helper()
	require.Len(t, answers, 2)
	winner, loser = answers[0], answers[1]
	if winner.err != nil {
		winner, loser = loser, winner
	}
	require.NoError(t, winner.err)
	require.Error(t, loser.err)
	return winner, loser
}

func TestPostgresStructureLinkStore_FirstLinksThatRace(t *testing.T) {
	ctx := context.Background()
	race := func(t *testing.T, savedA, savedB uuid.UUID) []linkAnswer {
		pool, app := repeatableReadPool(t)
		s := NewPostgresStructureLinkStore(pool)
		blocker := openTx(t, pool)
		_, err := blocker.Exec(ctx, `INSERT INTO structure_links (id, plan_structure_id, saved_structure_id, saved_kind, metadata, reason, linked_at)
			VALUES (gen_random_uuid(), $1, gen_random_uuid(), 'board', '{}', 'blocker', now())`, string(firstPlanID))
		require.NoError(t, err)
		return queueBehind(t, pool, app, blocker,
			func() (StructureLink, error) { return s.Link(ctx, linkTo(firstPlanID, savedA)) },
			func() (StructureLink, error) { return s.Link(ctx, linkTo(firstPlanID, savedB)) })
	}

	t.Run("to two saved structures", func(t *testing.T) {
		winner, loser := winnerAndLoser(t, race(t, firstTree, secondTree))

		var exists *LinkExistsError
		require.ErrorAs(t, loser.err, &exists)
		assert.Equal(t, winner.link, exists.Current)
	})
	t.Run("to one saved structure", func(t *testing.T) {
		answers := race(t, firstTree, firstTree)

		require.NoError(t, answers[0].err)
		require.NoError(t, answers[1].err)
		assert.Equal(t, answers[0].link, answers[1].link)
	})
}

func TestPostgresStructureLinkStore_LinkNamesTheCurrentLinkWhicheverIndexAnswers(t *testing.T) {
	ctx := context.Background()
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	// Postgres checks the older index first.
	for answers, rebuilt := range map[string]string{
		firstLinkIndex:  activeLinkIndex,
		activeLinkIndex: firstLinkIndex,
	} {
		t.Run(answers, func(t *testing.T) {
			pool := pgContainer.NewPool(t)
			var definition string
			err := pool.QueryRow(ctx, `SELECT indexdef FROM pg_indexes WHERE indexname = $1`, rebuilt).Scan(&definition)
			require.NoError(t, err)
			_, err = pool.Exec(ctx, "DROP INDEX "+rebuilt+"; "+definition)
			require.NoError(t, err)
			s := NewPostgresStructureLinkStore(pool)
			first := mustLink(t, s, linkTo(firstPlanID, firstTree))
			_, err = pool.Exec(ctx, `INSERT INTO structure_links (id, plan_structure_id, saved_structure_id, saved_kind, metadata, reason, linked_at)
				VALUES (gen_random_uuid(), $1, gen_random_uuid(), 'board', '{}', 'r', now())`, string(firstPlanID))
			var refused *pgconn.PgError
			require.ErrorAs(t, err, &refused)
			require.Equal(t, answers, refused.ConstraintName)

			_, err = s.Link(ctx, linkTo(firstPlanID, secondTree))

			var exists *LinkExistsError
			require.ErrorAs(t, err, &exists)
			assert.Equal(t, first, exists.Current)
		})
	}
}

func TestPostgresStructureLinkStore_ReplacementsThatRace(t *testing.T) {
	ctx := context.Background()
	thirdTree, fourthTree := uuid.New(), uuid.New()
	for name, replacedBefore := range map[string]bool{"of a first link": false, "of a later link": true} {
		t.Run(name, func(t *testing.T) {
			pool, app := repeatableReadPool(t)
			s := NewPostgresStructureLinkStore(pool)
			mustLink(t, s, linkTo(firstPlanID, firstTree))
			current := firstTree
			if replacedBefore {
				_, err := s.ReplaceLink(ctx, replaceWith(firstTree, secondTree))
				require.NoError(t, err)
				current = secondTree
			}
			blocker := openTx(t, pool)
			_, err := blocker.Exec(ctx, `SELECT 1 FROM structure_links WHERE plan_structure_id = $1 FOR UPDATE`, string(firstPlanID))
			require.NoError(t, err)

			winner, loser := winnerAndLoser(t, queueBehind(t, pool, app, blocker,
				func() (StructureLink, error) { return s.ReplaceLink(ctx, replaceWith(current, thirdTree)) },
				func() (StructureLink, error) { return s.ReplaceLink(ctx, replaceWith(current, fourthTree)) }))

			var changed *LinkChangedError
			require.ErrorAs(t, loser.err, &changed)
			assert.Equal(t, LinkChangedError{Expected: current, Current: winner.link}, *changed)
			history := historyOf(t, s, firstPlanID)
			assert.Equal(t, winner.link, history[len(history)-1])
		})
	}
}

func TestPostgresStructureLinkStore_AFirstLinkThatWaitsForAReplacementNamesTheNewLink(t *testing.T) {
	ctx := context.Background()
	pool, app := repeatableReadPool(t)
	s := NewPostgresStructureLinkStore(pool)
	first := mustLink(t, s, linkTo(firstPlanID, firstTree))
	replacement := openTx(t, pool)
	_, err := replacement.Exec(ctx, `UPDATE structure_links SET ended_at = now() WHERE id = $1`, first.ID)
	require.NoError(t, err)
	_, err = replacement.Exec(ctx, `INSERT INTO structure_links
		(id, plan_structure_id, saved_structure_id, saved_kind, replaces, metadata, reason, linked_at)
		VALUES (gen_random_uuid(), $1, $2, 'unilevel_tree', $3, '{}', 'moved', now())`, string(firstPlanID), secondTree, first.ID)
	require.NoError(t, err)
	answers := make(chan error, 1)
	go func() {
		_, err := s.Link(ctx, linkTo(firstPlanID, firstTree))
		answers <- err
	}()
	waitForAppLockWaiters(t, pool, app, 1)
	require.NoError(t, replacement.Commit(ctx))

	var exists *LinkExistsError
	require.ErrorAs(t, receiveWithin(t, answers, 10*time.Second, "the first link that waited"), &exists)
	assert.Equal(t, secondTree, exists.Current.SavedID)
	assert.Equal(t, &first.ID, exists.Current.Replaces)
}

func TestPostgresStructureLinkStore_ReadsDoNotDependOnRowOrderOrTheClock(t *testing.T) {
	ctx := context.Background()
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	pool := pgContainer.NewPool(t)
	s := NewPostgresStructureLinkStore(pool)
	first := mustLink(t, s, linkTo(firstPlanID, firstTree))
	second, err := s.ReplaceLink(ctx, replaceWith(firstTree, secondTree))
	require.NoError(t, err)
	// The update moves the first link's row behind the second one's.
	_, err = pool.Exec(ctx, `UPDATE structure_links SET linked_at = linked_at + interval '1 hour' WHERE id = $1`, first.ID)
	require.NoError(t, err)

	history := historyOf(t, s, firstPlanID)
	active, err := s.ActiveLinks(ctx, []config.PlanStructureID{firstPlanID})

	require.NoError(t, err)
	require.Len(t, history, 2)
	assert.Equal(t, []uuid.UUID{first.ID, second.ID}, []uuid.UUID{history[0].ID, history[1].ID})
	assert.Equal(t, map[config.PlanStructureID]StructureLink{firstPlanID: second}, active)
}

func TestPostgresStructureLinkStore_AnEndedLinkWithNoSuccessorGetsAPlainError(t *testing.T) {
	ctx := context.Background()
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	pool := pgContainer.NewPool(t)
	s := NewPostgresStructureLinkStore(pool)
	first := mustLink(t, s, linkTo(firstPlanID, firstTree))
	_, err := pool.Exec(ctx, `UPDATE structure_links SET ended_at = now() WHERE id = $1`, first.ID)
	require.NoError(t, err)

	_, linkErr := s.Link(ctx, linkTo(firstPlanID, firstTree))
	_, replaceErr := s.ReplaceLink(ctx, replaceWith(firstTree, secondTree))

	require.ErrorContains(t, linkErr, "a read then found no active link")
	require.ErrorContains(t, replaceErr, "lock the active link")
	for _, err := range []error{linkErr, replaceErr} {
		var exists *LinkExistsError
		var missing *LinkNotFoundError
		var changed *LinkChangedError
		assert.False(t, errors.As(err, &exists) || errors.As(err, &missing) || errors.As(err, &changed), "typed error: %v", err)
	}
	assert.Len(t, historyOf(t, s, firstPlanID), 1)
}

func TestPostgresStructureLinkStore_AFailedReplacementKeepsTheOldLinkActive(t *testing.T) {
	ctx := context.Background()
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	pool := pgContainer.NewPool(t)
	s := NewPostgresStructureLinkStore(pool)
	first := mustLink(t, s, linkTo(firstPlanID, firstTree))
	_, err := pool.Exec(ctx, `ALTER TABLE structure_links ADD CONSTRAINT refuse_the_second CHECK (replaces IS NULL)`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := pool.Exec(context.Background(), `ALTER TABLE structure_links DROP CONSTRAINT refuse_the_second`)
		require.NoError(t, err)
	})

	_, err = s.ReplaceLink(ctx, replaceWith(firstTree, secondTree))

	require.ErrorContains(t, err, "insert the new link")
	active, err := s.ActiveLinks(ctx, []config.PlanStructureID{firstPlanID})
	require.NoError(t, err)
	assert.Equal(t, map[config.PlanStructureID]StructureLink{firstPlanID: first}, active)
}
