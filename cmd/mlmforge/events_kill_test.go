package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stuckDeliveryEnv names the variable holding the database URL for a stuck delivery.
const stuckDeliveryEnv = "MLMFORGE_TEST_STUCK_DELIVERY_DSN"

const (
	stuckSubscriber = "stuck"
	stuckText       = "the subscriber has the event"
)

// runStuckDelivery runs events deliver with a subscriber that ignores its context, and returns the exit code.
func runStuckDelivery(dsn string) int {
	stuck := func(*pgxpool.Pool) platform.Subscriber {
		return platform.Subscriber{Name: stuckSubscriber, Categories: []string{"tree"}, Handle: func(context.Context, platform.Event) error {
			fmt.Println(stuckText)
			time.Sleep(time.Minute) // Ends the process if the test dies first.
			return nil
		}}
	}
	return runArgs(newEventsCmdWith([]subscriberFor{stuck}), []string{"deliver", "--db-url", dsn})
}

func TestEventsDeliver_ASecondSignalEndsARunWhoseSubscriberNeverReturns(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			seedEvents(t, "tree-a")
			cmd := exec.Command(os.Args[0])
			cmd.Env = append(os.Environ(), stuckDeliveryEnv+"="+pgContainer.DSN)
			var stdout, stderr syncBuffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			require.NoError(t, cmd.Start())
			exited := make(chan error, 1)
			go func() { exited <- cmd.Wait() }()
			t.Cleanup(func() { _ = cmd.Process.Kill() })
			awaitText(t, &stdout, stuckText)

			require.NoError(t, cmd.Process.Signal(sig))
			awaitText(t, &stderr, deliveryStoppingText)
			select {
			case err := <-exited:
				t.Fatalf("the process exited after the first %s and before the second: %v", sig, err)
			case <-time.After(200 * time.Millisecond):
			}
			require.NoError(t, cmd.Process.Signal(sig))
			select {
			case <-exited:
			case <-time.After(2 * time.Second):
				t.Fatalf("the process was still running 2s after the second %s", sig)
			}

			status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
			require.True(t, ok)
			require.True(t, status.Signaled(), "exit status %v", cmd.ProcessState)
			assert.Equal(t, sig, status.Signal())
			assert.Equal(t, deliveryStoppingText+"\n", stderr.String())
			accept := answering(stuckSubscriber, func(context.Context, platform.Event) error { return nil })
			var next string
			for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
				out, err := runEventsCmd(t, []subscriberFor{accept}, "deliver", "--db-url", pgContainer.DSN)
				require.NoError(t, err)
				next = out.stdout.String()
				if !strings.Contains(next, "another session holds this subscriber's lock") {
					break
				}
			}
			assert.Contains(t, next, "stuck: 1 new event(s) handled", "the next run")
		})
	}
}
