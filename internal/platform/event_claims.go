package platform

import "fmt"

// maxClaimKeyBytes is the most bytes a claim key may hold.
const maxClaimKeyBytes = 255

// ClaimTakenError reports an append whose claim key another stream holds.
type ClaimTakenError struct {
	Key    string
	Stream string // the stream that holds the key
}

func (e *ClaimTakenError) Error() string {
	return fmt.Sprintf("eventstore: claim key %q is held by stream %q", e.Key, e.Stream)
}

// claimKeyProblem describes why key cannot be stored, or returns "".
func claimKeyProblem(key string) string {
	if len(key) > maxClaimKeyBytes {
		return fmt.Sprintf("is %d bytes, over the limit of %d", len(key), maxClaimKeyBytes)
	}
	return TextProblem(key)
}

// claimKeyOf returns the one claim key in events, or "" when none has one.
func claimKeyOf(events []NewEvent) (string, error) {
	key := ""
	for i, e := range events {
		if e.ClaimKey == "" {
			continue
		}
		if key != "" {
			return "", fmt.Errorf("%w: event at index %d has ClaimKey %q, and an earlier event has %q; an append takes one",
				ErrInvalidEvent, i, e.ClaimKey, key)
		}
		key = e.ClaimKey
	}
	return key, nil
}
