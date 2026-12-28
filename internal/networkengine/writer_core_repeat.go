package networkengine

import (
	"fmt"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// requestEventNamespace must never change. With another value, every request
// saved before the change looks new.
var requestEventNamespace = uuid.MustParse("6d1f3c52-8a0e-4b7d-9c35-2e7a41f0b986")

// repeatCheck tells a request that was saved before from a new one.
type repeatCheck struct {
	requestID string
	eventID   string // the ID of the event the request saves
	// differs returns how the request that saved event differs from this one, or
	// "" when they are the same.
	differs func(event platform.Event) (string, error)
}

// newRepeatCheck returns the check for a request ID. It refuses a version 5
// UUID, which could be the ID of an event a request saved.
func newRepeatCheck(requestID string, differs func(platform.Event) (string, error)) (*repeatCheck, error) {
	id, err := nonNilRequestID("request_id", requestID)
	if err != nil {
		return nil, err
	}
	if id.Version() == 5 {
		return nil, refusedAs(RefusalInvalidRequest,
			fmt.Errorf("request_id %s is a version 5 UUID, which looks like an event ID; nothing was appended", id))
	}
	return &repeatCheck{requestID: id.String(), eventID: requestEventID(id), differs: differs}, nil
}

// requestEventID returns the ID of the event a request saves. The rule must
// never change, for the same reason as the namespace.
func requestEventID(requestID uuid.UUID) string {
	return uuid.NewSHA1(requestEventNamespace, []byte(requestID.String())).String()
}

// requestField is one part of a request, as it was saved and as it is asked now.
type requestField struct{ name, saved, asked string }

// firstDifference names the first field that is not the same in both requests,
// or returns "" when all are.
func firstDifference(fields ...requestField) string {
	for _, f := range fields {
		if f.saved != f.asked {
			return fmt.Sprintf("that request has %s %q and this one has %q", f.name, f.saved, f.asked)
		}
	}
	return ""
}
