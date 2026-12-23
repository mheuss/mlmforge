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

// stuckDeliveryEnv holds a database URL for a helper subprocess to run stuckSubscriber's delivery against.
const stuckDeliveryEnv = "MLMFORGE_TEST_STUCK_DELIVERY_DSN"

const (
	stuckSubscriber = "stuck"
	stuckText       = "the subscriber has the event"
)

// runStuckDelivery runs events deliver with a subscriber that never returns, and returns the exit code.
func runStuckDelivery(dsn string) int {
	never := func(*pgxpool.Pool) platform.Subscriber {
		return platform.Subscriber{Name: stuckSubscriber, Categories: []string{"tree"}, Handle: func(context.Context, platform.Event) error {
			fmt.Println(stuckText)
			select {}
		}}
	}
	return runArgs(newEventsCmdWith([]subscriberFor{never}), []string{"deliver", "--db-url", dsn})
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
				t.Fatalf("the first %s ended the process: %v", sig, err)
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
			var last string
			assert.Eventually(t, func() bool {
				out, err := runEventsCmd(t, []subscriberFor{accept}, "deliver", "--db-url", pgContainer.DSN)
				last = out.stdout.String()
				return err == nil && strings.HasPrefix(last, "stuck: 1 new event(s) handled")
			}, 5*time.Second, 50*time.Millisecond, "the next run did not deliver the event again")
			assert.Contains(t, last, "stuck: 1 new event(s) handled")
		})
	}
}
