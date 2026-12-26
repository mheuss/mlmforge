package networkengine

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type lockResult struct {
	unlock   func() error
	err      error
	returned time.Time
}

// lockInBackground runs Lock in a goroutine and, at test cleanup, releases a
// lock the caller never received.
func lockInBackground(t *testing.T, ctx context.Context, locker TreeLocker, tree uuid.UUID) <-chan lockResult {
	t.Helper()
	out := make(chan lockResult, 1)
	go func() {
		unlock, err := locker.Lock(ctx, tree)
		out <- lockResult{unlock, err, time.Now()}
	}()
	// A blocking receive here would wait on a tree that a later cleanup has
	// not released yet.
	t.Cleanup(func() {
		go func() {
			select {
			case r := <-out:
				if r.err == nil {
					_ = r.unlock()
				}
			case <-time.After(15 * time.Second):
			}
		}()
	})
	return out
}

// lockTimeout is the wait given to a Lock that must time out.
const lockTimeout = 300 * time.Millisecond

// watchedLockTimeout is the wait given to a Lock that must time out while a
// pollWatcher looks for its refused attempts.
const watchedLockTimeout = time.Second

// waiterHold is how long a held tree keeps a waiting Lock waiting.
const waiterHold = 2 * time.Second

// pollCheckInterval is the pause between two checks of a pollWatcher.
const pollCheckInterval = 20 * time.Millisecond

// pollWatcher reports whether a lock session opened after the watcher was made
// is now sitting refused.
type pollWatcher func() bool

// watchPolls makes a pollWatcher for Locks that start after it.
type watchPolls func(t *testing.T) pollWatcher

// requireLockTimesOut requires a Lock on tree to wait out its context and end
// with context.DeadlineExceeded. With a non-nil watch the context is
// watchedLockTimeout, and a refused attempt must also be seen before the Lock
// returned.
func requireLockTimesOut(t *testing.T, locker TreeLocker, tree uuid.UUID, watch watchPolls, msg string) {
	t.Helper()
	var polled pollWatcher
	timeout := lockTimeout
	if watch != nil {
		polled = watch(t)
		timeout = watchedLockTimeout
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	result := lockInBackground(t, ctx, locker, tree)
	giveUp := time.After(timeout + 2*time.Second)
	tick := time.NewTicker(pollCheckInterval)
	defer tick.Stop()
	seen := polled == nil
	var got lockResult
wait:
	for {
		select {
		case got = <-result:
			break wait
		case <-giveUp:
			t.Fatal("a waiting Lock did not return within 2s of its context ending")
		case <-tick.C:
			seen = seen || polled()
		}
	}
	elapsed := got.returned.Sub(start)
	if got.err == nil {
		_ = got.unlock()
	}
	require.ErrorIs(t, got.err, context.DeadlineExceeded, msg)
	require.GreaterOrEqual(t, elapsed, timeout,
		"a Lock on tree %s returned %v after its %v context was made", tree, elapsed, timeout)
	require.True(t, seen,
		"the poll watcher saw no refused attempt on tree %s before the Lock returned after %v", tree, elapsed)
}

// requireWaitingAfterRefusal requires a Lock to still be waiting after
// lockTimeout and, when polled is non-nil, after polled reports a refused
// attempt.
func requireWaitingAfterRefusal(t *testing.T, waiting <-chan lockResult, polled pollWatcher) {
	t.Helper()
	held := time.After(lockTimeout)
	heldOut, seen := false, polled == nil
	giveUp := time.After(5 * time.Second)
	tick := time.NewTicker(pollCheckInterval)
	defer tick.Stop()
	for {
		select {
		case got := <-waiting:
			if got.err == nil {
				releaseAtCleanup(t, got.unlock)
			}
			t.Fatalf("a waiting Lock on a held tree returned before its context was cancelled, with error %v", got.err)
		case <-held:
			heldOut = true
		case <-giveUp:
			t.Fatal("the poll watcher saw no refused attempt within 5s of the Lock starting")
		case <-tick.C:
			seen = seen || polled()
		}
		if heldOut && seen {
			return
		}
	}
}

// releaseAtCleanup releases a held tree when the test ends.
func releaseAtCleanup(t *testing.T, unlock func() error) {
	t.Helper()
	t.Cleanup(func() { _ = unlock() })
}

// holdTree takes tree with a bounded wait and releases it when the test ends.
func holdTree(t *testing.T, locker TreeLocker, tree uuid.UUID) func() error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	unlock, err := locker.Lock(ctx, tree)
	require.NoError(t, err, "a Lock on tree %s returned an error under a 5s context", tree)
	releaseAtCleanup(t, unlock)
	return unlock
}

// runTreeLockerSuite runs the behaviour every TreeLocker promises against the
// lockers newLocker returns. A nil watch skips the refused-attempt checks.
func runTreeLockerSuite(t *testing.T, newLocker func(t *testing.T) TreeLocker, watch watchPolls) {
	t.Helper()

	t.Run("a second Lock waits until the holder releases", func(t *testing.T) {
		locker := newLocker(t)
		tree := uuid.MustParse(testTreeUUID(11))
		unlock := holdTree(t, locker, tree)

		requireLockTimesOut(t, locker, tree, watch, "a second Lock on a held tree did not time out")

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		waiting := lockInBackground(t, ctx, locker, tree)
		select {
		case got := <-waiting:
			if got.err == nil {
				releaseAtCleanup(t, got.unlock)
			}
			t.Fatal("a waiting Lock on a held tree returned before the release")
		case <-time.After(waiterHold):
		}

		require.NoError(t, unlock())
		var got lockResult
		select {
		case got = <-waiting:
		case <-time.After(2 * time.Second):
			t.Fatal("the waiting Lock did not return within 2s of the release")
		}
		require.NoError(t, got.err)
		releaseAtCleanup(t, got.unlock)
		requireLockTimesOut(t, locker, tree, watch, "a Lock did not end with DeadlineExceeded while the waiting Lock held the tree")
		require.NoError(t, got.unlock())
	})

	t.Run("different trees do not exclude", func(t *testing.T) {
		locker := newLocker(t)
		held, other := uuid.MustParse(testTreeUUID(12)), uuid.MustParse(testTreeUUID(13))
		require.NotEqual(t, treeLockKey(held), treeLockKey(other),
			"treeLockKey returned one key for both trees in the different-trees fixture")

		holdTree(t, locker, held)

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		otherUnlock, err := locker.Lock(ctx, other)
		require.NoError(t, err, "a Lock on the second tree returned an error while the first tree was held")
		releaseAtCleanup(t, otherUnlock)
		require.NoError(t, otherUnlock())
	})

	t.Run("a stale unlock does not free the next holder", func(t *testing.T) {
		locker := newLocker(t)
		tree := uuid.MustParse(testTreeUUID(14))
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		first, err := locker.Lock(ctx, tree)
		require.NoError(t, err)
		releaseAtCleanup(t, first)
		require.NoError(t, first())
		second, err := locker.Lock(ctx, tree)
		require.NoError(t, err)
		releaseAtCleanup(t, second)

		staleErr := first()
		requireLockTimesOut(t, locker, tree, watch, "a third Lock did not end with DeadlineExceeded after the first holder's stale unlock")
		require.Error(t, staleErr, "the first holder's second unlock returned nil")
	})

	t.Run("a waiting Lock gives up when its context ends", func(t *testing.T) {
		locker := newLocker(t)
		tree := uuid.MustParse(testTreeUUID(15))
		holdTree(t, locker, tree)

		requireLockTimesOut(t, locker, tree, watch, "a Lock waiting on a held tree did not end with DeadlineExceeded")
	})

	t.Run("a waiting Lock gives up when its context is cancelled", func(t *testing.T) {
		locker := newLocker(t)
		tree := uuid.MustParse(testTreeUUID(18))
		holdTree(t, locker, tree)

		var polled pollWatcher
		if watch != nil {
			polled = watch(t)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		waiting := lockInBackground(t, ctx, locker, tree)
		requireWaitingAfterRefusal(t, waiting, polled)

		cancel()
		var got lockResult
		select {
		case got = <-waiting:
		case <-time.After(2 * time.Second):
			t.Fatal("a waiting Lock did not return within 2s of its context being cancelled")
		}
		if got.err == nil {
			_ = got.unlock()
		}
		require.ErrorIs(t, got.err, context.Canceled)
	})

	t.Run("an ended context is refused on a free tree and takes no slot", func(t *testing.T) {
		locker := newLocker(t)
		tree := uuid.MustParse(testTreeUUID(16))
		ended, cancelEnded := context.WithCancel(context.Background())
		cancelEnded()

		const attempts = 20
		for attempt := 1; attempt <= attempts; attempt++ {
			refused, err := locker.Lock(ended, tree)
			if err == nil {
				releaseAtCleanup(t, refused)
			}
			require.ErrorIs(t, err, context.Canceled, "attempt %d of %d with an ended context", attempt, attempts)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		next, err := locker.Lock(ctx, tree)
		require.NoError(t, err, "a Lock after the refused calls returned an error")
		releaseAtCleanup(t, next)
		require.NoError(t, next())
	})

	t.Run("a second unlock reports itself", func(t *testing.T) {
		locker := newLocker(t)
		tree := uuid.MustParse(testTreeUUID(17))
		unlock := holdTree(t, locker, tree)

		require.NoError(t, unlock())
		require.EqualError(t, unlock(),
			"unlock of structure "+tree.String()+" was called after the lock was released")
	})
}
