package platform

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
	LastError string // Text of the last failure, or empty
}
