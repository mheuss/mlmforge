package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/mlmforge/mlmforge/internal/networkengine"
)

// maxLoadAttempts bounds the retry loop.
const maxLoadAttempts = 3

// loadRetryDelay is the pause between attempts.
var loadRetryDelay = 250 * time.Millisecond

// treeLoadWriter is the surface runTreeLoad drives.
type treeLoadWriter interface {
	Load(ctx context.Context, r networkengine.LoadRequest) (networkengine.LoadResult, error)
}

// treeLoadRetryable reports whether a load failure can succeed on a retry.
func treeLoadRetryable(err error) bool {
	if err == nil {
		return false
	}
	// Checked first, because either error type can carry it.
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var replay *networkengine.TreeReplayError
	if errors.As(err, &replay) {
		return false
	}
	var rejected *networkengine.TreeLoadRejectedError
	if !errors.As(err, &rejected) {
		return false
	}
	if rejected.Kind != networkengine.TreeLoadStoreReadFailed {
		return false
	}
	return pgconn.SafeToRetry(rejected.Err)
}

// runTreeLoad loads one tree, retrying only what treeLoadRetryable allows.
func runTreeLoad(ctx context.Context, out, warn io.Writer, loader treeLoadWriter, req networkengine.LoadRequest) error {
	var err error
	for attempt := 1; attempt <= maxLoadAttempts; attempt++ {
		var res networkengine.LoadResult
		res, err = loader.Load(ctx, req)
		reportLoad(treeKind, out, warn, res, err, loadedTree(res))
		if err == nil {
			return nil
		}
		if !treeLoadRetryable(err) {
			break
		}
		if attempt < maxLoadAttempts {
			// Checked before the select. Once the backoff timer is also
			// ready a select picks at random, so losing that draw would start
			// another attempt on a context already cancelled.
			if ctxErr := ctx.Err(); ctxErr != nil {
				// The load error goes out too. A bare cancellation tells the
				// operator nothing about what was failing.
				return newLoadFailure(treeKind, errors.Join(err, ctxErr))
			}
			select {
			case <-ctx.Done():
				return newLoadFailure(treeKind, errors.Join(err, ctx.Err()))
			case <-time.After(loadRetryDelay):
			}
		}
	}
	return newLoadFailure(treeKind, err)
}

// loadedTree is the line for a tree load that worked.
func loadedTree(res networkengine.LoadResult) string {
	// Zero rows and a tree that is not in the database are the same read, so
	// this must not claim a load that did not happen.
	if res.Nodes == 0 {
		return fmt.Sprintf("tree %s holds no rows; nothing was loaded", res.TreeID)
	}
	return fmt.Sprintf("loaded tree %s (%d nodes)", res.TreeID, res.Nodes)
}
