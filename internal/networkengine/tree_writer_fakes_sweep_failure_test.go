package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sweepRecorder stands in for a test, and keeps its failures instead of reporting them.
type sweepRecorder struct {
	testing.TB
	errs     []string
	failed   bool
	cleanups []func()
}

func (r *sweepRecorder) Helper() {}

func (r *sweepRecorder) Errorf(format string, args ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
	r.failed = true
}

func (r *sweepRecorder) Error(args ...any) {
	r.errs = append(r.errs, fmt.Sprint(args...))
	r.failed = true
}

func (r *sweepRecorder) Fatalf(format string, args ...any) {
	r.Errorf(format, args...)
	runtime.Goexit()
}

func (r *sweepRecorder) Fatal(args ...any) {
	r.Error(args...)
	runtime.Goexit()
}

func (r *sweepRecorder) FailNow() {
	r.failed = true
	runtime.Goexit()
}

func (r *sweepRecorder) Fail() { r.failed = true }

func (r *sweepRecorder) Failed() bool { return r.failed }

func (r *sweepRecorder) Cleanup(f func()) { r.cleanups = append(r.cleanups, f) }

// onOwnGoroutine runs f where a Goexit ends only f.
func onOwnGoroutine(f func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	<-done
}

// runSweepSeedRecorded runs one seed of the sweep against client, then its cleanups, and returns what it recorded.
func runSweepSeedRecorded(t *testing.T, client *EngineClient, seed int) (*sweepRecorder, *sweepStats, bool) {
	t.Helper()
	r := &sweepRecorder{TB: t}
	stats := &sweepStats{accepted: map[PruningMode]int{}, nonLeaf: map[PruningMode]int{}}
	stopped := false
	onOwnGoroutine(func() { sweepSeed(r, client, seed, stats, &stopped) })
	for i := len(r.cleanups) - 1; i >= 0; i-- {
		onOwnGoroutine(r.cleanups[i])
	}
	return r, stats, stopped
}

// faultTransport passes each call to a real worker, except that it fails or rewrites the ops it names.
type faultTransport struct {
	inner   EngineTransport
	fail    map[string]error
	rewrite map[string]func(*testing.T, json.RawMessage) json.RawMessage
	t       *testing.T
}

func (f *faultTransport) Call(ctx context.Context, op string, params json.RawMessage) (json.RawMessage, error) {
	if err, ok := f.fail[op]; ok {
		return nil, err
	}
	resp, err := f.inner.Call(ctx, op, params)
	if rw, ok := f.rewrite[op]; ok && err == nil {
		resp = rw(f.t, resp)
	}
	return resp, err
}

func (f *faultTransport) Close() error { return f.inner.Close() }

// startFaultyWorker starts a worker behind f.
func startFaultyWorker(t *testing.T, f *faultTransport) *EngineClient {
	t.Helper()
	inner, err := NewStdioTransport(findWorkerBinary(t))
	require.NoError(t, err)
	f.inner, f.t = inner, t
	client, err := newCheckedClient(context.Background(), f)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Stop() })
	return client
}

func TestSweepSeed_StopsOnADropWithNoEngineCode(t *testing.T) {
	client := startFaultyWorker(t, &faultTransport{fail: map[string]error{"drop_structure": errors.New("injected: pipe closed")}})

	r, _, stopped := runSweepSeedRecorded(t, client, 1)

	assert.True(t, stopped, "stopped")
	assert.Equal(t, []string{"seed 1: the worker's DropStructure returned an error with no engine code: injected: pipe closed"}, r.errs)
}

func TestSweepSeed_ReportsADropThatDroppedNothing(t *testing.T) {
	client := startFaultyWorker(t, &faultTransport{rewrite: map[string]func(*testing.T, json.RawMessage) json.RawMessage{
		"drop_structure": func(*testing.T, json.RawMessage) json.RawMessage { return json.RawMessage(`{"dropped":false}`) },
	}})

	r, _, stopped := runSweepSeedRecorded(t, client, 1)

	assert.False(t, stopped, "stopped")
	assert.Equal(t, []string{"seed 1: the worker's DropStructure returned dropped=false, err=<nil>"}, r.errs)
}

func TestSweepSeed_CountsARemovalOneEngineRefuses(t *testing.T) {
	client := startFaultyWorker(t, &faultTransport{fail: map[string]error{
		"remove_node": &EngineError{Code: "SPONSORLESS_WITH_RECRUITS", Message: "injected refusal"},
	}})

	r, stats, stopped := runSweepSeedRecorded(t, client, 1)

	assert.False(t, stopped, "stopped")
	assert.Equal(t, 1, stats.refused, "refused")
	require.Len(t, r.errs, 1)
	assert.Contains(t, r.errs[0], "seed 1: differences after removal 1 of 6:\n  apply error: worker engine error [SPONSORLESS_WITH_RECRUITS]: injected refusal, fake <nil>")
}

func TestSweepSeed_PrintsBothResultsInFullWhenOnlyTheirTypesDiffer(t *testing.T) {
	client := startFaultyWorker(t, &faultTransport{rewrite: map[string]func(*testing.T, json.RawMessage) json.RawMessage{
		"remove_node": func(t *testing.T, resp json.RawMessage) json.RawMessage {
			var reply map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(resp, &reply))
			if string(reply["repositioned"]) == "[]" {
				reply["repositioned"] = json.RawMessage("null")
			}
			out, err := json.Marshal(reply)
			require.NoError(t, err)
			return out
		},
	}})

	r, _, stopped := runSweepSeedRecorded(t, client, 1)

	assert.False(t, stopped, "stopped")
	require.Len(t, r.errs, 1)
	assert.Contains(t, r.errs[0], "Repositioned:[]string(nil)")
	assert.Contains(t, r.errs[0], "Repositioned:[]string{}")
}

func TestSweepShort_KeepsAShortUser(t *testing.T) {
	short := func(user string) (got string, panicked any) {
		defer func() { panicked = recover() }()
		return sweepShort(user), nil
	}
	for _, row := range []struct{ user, want string }{
		{"abc", "abc"},
		{testUserUUID(7), "000000000007"},
	} {
		got, panicked := short(row.user)
		require.Nil(t, panicked, "sweepShort(%q) panicked", row.user)
		assert.Equal(t, row.want, got, "sweepShort(%q)", row.user)
	}
}

func TestCheckSweepFloors_HoldsOnlyAFullDefaultRun(t *testing.T) {
	for _, row := range []struct {
		name             string
		fromEnv          bool
		ran, first, last int
		failures         int
	}{
		{"a full default run", false, 200, 1, 200, 4},
		{"a default run filtered to one seed", false, 1, 1, 200, 0},
		{"a full run named in the environment", true, 200, 1, 200, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := &sweepRecorder{TB: t}

			checkSweepFloors(r, row.fromEnv, row.ran, row.first, row.last, &sweepStats{})

			assert.Len(t, r.errs, row.failures, "floor failures: %v", r.errs)
		})
	}
}
