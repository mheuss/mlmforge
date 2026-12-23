package platform

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrNotReady is what a subscriber's Handle returns for an event it cannot
// handle yet. The error may be wrapped.
var ErrNotReady = errors.New("delivery: the subscriber is not ready for this event")

// deliveryPageSize is the most events one read of new events returns.
const deliveryPageSize = 100

// Subscriber receives stored events, in position order within one stream key.
type Subscriber struct {
	Name       string   // Names the saved position. A new name starts from the first event
	Categories []string // Stream categories to receive. One added later starts from the saved position

	// Handle returns nil once the event is handled. It must accept the same
	// event twice, and must return when ctx ends. It must release every
	// connection it takes before it returns or panics. It must not take one
	// with AcquireAllIdle or keep one with Hijack.
	Handle func(ctx context.Context, e Event) error
}

// ParkedState says why an event is parked, or that it was handled later.
type ParkedState string

const (
	// ParkedNotReady means Handle returned ErrNotReady.
	ParkedNotReady ParkedState = "not_ready"
	// ParkedFailed means the last try failed for any reason but ErrNotReady.
	ParkedFailed ParkedState = "failed"
	// ParkedBlocked means an earlier event with the same key is parked. This one was not tried.
	ParkedBlocked ParkedState = "blocked"
	// ParkedResolved means a retry handled the event.
	ParkedResolved ParkedState = "resolved"
)

// ParkedEvent is one event a subscriber has yet to handle.
type ParkedEvent struct {
	EventID   string
	Key       string // The stream name after its first hyphen
	Position  int64
	State     ParkedState
	LastError string // Text of the last failure, with the stack trace after a panic, or empty
}

// DeliveryReport is what one run did for one subscriber.
type DeliveryReport struct {
	Subscriber string
	LockHeld   bool          // Another session held the subscriber's lock, so nothing ran
	Handled    int           // New events handled
	Parked     int           // New events parked
	Resolved   int           // Events parked by an earlier run and handled by this one
	Open       []ParkedEvent // Unresolved events after the run. Nil when the run did not read them
	ReleaseErr error         // What releasing the subscriber's lock returned
}

// connReleaseWait is how long a run waits for connections to be released once
// a call to Handle ends.
const connReleaseWait = 2 * time.Second

// UnreleasedConnError reports connections of the run's pool that were not
// released after a call to Handle ended.
type UnreleasedConnError struct {
	Subscriber string
	EventID    string
	Count      int           // connections not released at the last look
	Waited     time.Duration // from the end of the call to the last look
	State      ParkedState   // the result of the call
	Text       string        // the error text of that result, or empty
}

// Error names the subscriber, the event and what Handle's result was.
func (e *UnreleasedConnError) Error() string {
	result := "Handle returned nil"
	if e.State != ParkedResolved {
		result = string(e.State)
	}
	if e.Text != "" {
		result += ": " + e.Text
	}
	return fmt.Sprintf("delivery: %s after subscriber %q ended its call for event %s, %d connection(s) of the run's pool had not been released. The run stopped and did not save the call's result: %s",
		e.Waited, e.Subscriber, e.EventID, e.Count, result)
}

// Deliverer hands stored events to subscribers.
type Deliverer struct {
	source      DeliverySource
	state       *deliveryState
	dbURL       string
	conns       *connCounter // Nil when the pool's config has no counter
	releaseWait time.Duration
}

// NewDeliverer creates a deliverer that reads events from source, saves progress through pool and locks on connections to dbURL.
// Only a run and its subscriber may use pool while the run is going. Run refuses a pool that does not count its connections.
func NewDeliverer(source DeliverySource, pool *pgxpool.Pool, dbURL string) *Deliverer {
	return &Deliverer{source: source, state: &deliveryState{pool: pool}, dbURL: dbURL, conns: connCounterOf(pool), releaseWait: connReleaseWait}
}

// Run retries the subscriber's parked events, then delivers its new ones.
func (d *Deliverer) Run(ctx context.Context, sub Subscriber) (report DeliveryReport, err error) {
	report.Subscriber = sub.Name
	if sub.Name == "" || len(sub.Categories) == 0 || sub.Handle == nil {
		return report, fmt.Errorf("delivery: subscriber %q needs a name, a category and a Handle function", sub.Name)
	}
	if d.conns == nil {
		return report, errors.New("delivery: the run's pool does not count its connections, so nothing was run. Pass its config to CountPoolConns before opening it")
	}
	release, granted, err := tryDeliveryLock(ctx, d.dbURL, sub.Name)
	if err != nil {
		return report, err
	}
	if !granted {
		report.LockHeld = true
		return report, nil
	}
	defer func() { report.ReleaseErr = release() }()

	err = d.deliver(ctx, sub, &report)
	// The read below needs a connection from the pool.
	var unreleased *UnreleasedConnError
	if err != nil && (ctx.Err() != nil || errors.As(err, &unreleased)) {
		return report, err
	}
	open, openErr := d.state.open(ctx, sub.Name)
	report.Open = open
	return report, errors.Join(err, openErr)
}

// deliver runs both passes and counts what they did in report.
func (d *Deliverer) deliver(ctx context.Context, sub Subscriber, report *DeliveryReport) error {
	position, err := d.state.start(ctx, sub.Name)
	if err != nil {
		return err
	}
	stuck, err := d.retryParked(ctx, sub, report)
	if err != nil {
		return err
	}
	safe, err := d.source.SafePosition(ctx)
	if err != nil {
		return fmt.Errorf("find the safe position: %w", err)
	}
	for {
		page, err := d.source.ReadRange(ctx, sub.Categories, position, safe, deliveryPageSize)
		if err != nil {
			return fmt.Errorf("read events after position %d: %w", position, err)
		}
		if len(page) == 0 {
			return d.state.finish(ctx, sub.Name)
		}
		for _, e := range page {
			parked, err := d.deliverNew(ctx, sub, e, stuck)
			if err != nil {
				return err
			}
			if err := d.state.advance(ctx, sub.Name, position, e.GlobalPosition, parked); err != nil {
				return err
			}
			position = e.GlobalPosition
			if parked == nil {
				report.Handled++
				continue
			}
			stuck[parked.Key] = true
			report.Parked++
		}
	}
}

// deliverNew hands e to the subscriber unless its key is stuck. It returns the
// row to park e in, or nil when e was handled. An error means the run must stop.
func (d *Deliverer) deliverNew(ctx context.Context, sub Subscriber, e Event, stuck map[string]bool) (*ParkedEvent, error) {
	parked := &ParkedEvent{EventID: e.ID, Key: orderingKey(e.Stream), Position: e.GlobalPosition, State: ParkedBlocked}
	if stuck[parked.Key] {
		return parked, nil
	}
	var err error
	parked.State, parked.LastError, err = d.hand(ctx, sub, e)
	if err != nil || parked.State == ParkedResolved {
		return nil, err
	}
	return parked, nil
}

// retryParked retries each key's parked events in position order until one is
// not handled. It returns the keys that still have a parked event.
func (d *Deliverer) retryParked(ctx context.Context, sub Subscriber, report *DeliveryReport) (map[string]bool, error) {
	open, err := d.state.open(ctx, sub.Name)
	if err != nil {
		return nil, err
	}
	stuck := map[string]bool{}
	for _, p := range open {
		if stuck[p.Key] {
			continue
		}
		state, text, err := d.retry(ctx, sub, p)
		if err != nil {
			return nil, err
		}
		if err := d.state.recordRetry(ctx, sub.Name, p.EventID, state, text); err != nil {
			return nil, err
		}
		if state == ParkedResolved {
			report.Resolved++
		} else {
			stuck[p.Key] = true
		}
	}
	return stuck, nil
}

// retry reads one parked event again and hands it to the subscriber.
func (d *Deliverer) retry(ctx context.Context, sub Subscriber, p ParkedEvent) (ParkedState, string, error) {
	found, err := d.source.ReadRange(ctx, sub.Categories, p.Position-1, p.Position, 1)
	if err != nil {
		return "", "", fmt.Errorf("read parked event %s at position %d: %w", p.EventID, p.Position, err)
	}
	if len(found) == 0 || found[0].ID != p.EventID {
		return ParkedFailed, fmt.Sprintf("a read of position %d in categories %q did not return event %s", p.Position, sub.Categories, p.EventID), nil
	}
	return d.hand(ctx, sub, found[0])
}

// hand calls handle, and then waits for every connection of the run's pool to
// be released. The error is an *UnreleasedConnError when one is not.
func (d *Deliverer) hand(ctx context.Context, sub Subscriber, e Event) (ParkedState, string, error) {
	state, text := handle(ctx, sub, e)
	ended := time.Now()
	for {
		// Read before the count, so a pause between the two cannot end the wait early.
		waited := time.Since(ended)
		held := d.conns.heldFrom(d.state.pool)
		if held == 0 {
			return state, text, nil
		}
		if waited >= d.releaseWait {
			return "", "", &UnreleasedConnError{Subscriber: sub.Name, EventID: e.ID, Count: held, Waited: waited.Round(time.Millisecond), State: state, Text: text}
		}
		time.Sleep(time.Millisecond)
	}
}

// handle hands e to the subscriber. It returns ParkedResolved when e was
// handled, or the state and error text to park it with.
func handle(ctx context.Context, sub Subscriber, e Event) (state ParkedState, text string) {
	returned := false
	// Set in this function before the call, so it also covers a panic in the
	// returned error's own methods.
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		what := "Handle panicked"
		if returned {
			what = "Handle returned an error, and reading that error panicked"
		}
		state, text = ParkedFailed, storableText(fmt.Sprintf("%s: %v\n%s", what, r, debug.Stack()))
	}()
	err := sub.Handle(ctx, e)
	returned = true
	switch {
	case err == nil:
		return ParkedResolved, ""
	case errors.Is(err, ErrNotReady):
		return ParkedNotReady, ""
	}
	return ParkedFailed, storableText(err.Error())
}

// orderingKey returns the part of a stream name after its first hyphen.
func orderingKey(stream string) string {
	_, key, _ := strings.Cut(stream, "-")
	return key
}
