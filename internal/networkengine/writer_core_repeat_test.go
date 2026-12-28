package networkengine

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	boxRequest = "11111111-2222-4333-8444-555555555555"
	// boxRequestEvent is the ID of the event boxRequest saves.
	boxRequestEvent = "dbf7c8ee-17cc-5b47-b857-10aef30170ea"
	boxStream       = "box-" + boxID
)

func TestRequestEventID_NeverChanges(t *testing.T) {
	assert.Equal(t, boxRequestEvent, requestEventID(uuid.MustParse(boxRequest)))
}

func TestNewRepeatCheck_GivesEverySpellingOfARequestIDOneEventID(t *testing.T) {
	const canonical = "abcdef01-2222-4333-8444-555555555555"
	for _, spelling := range []string{
		canonical, "ABCDEF01-2222-4333-8444-555555555555", "{abcdef01-2222-4333-8444-555555555555}",
		"urn:uuid:abcdef01-2222-4333-8444-555555555555", "abcdef01222243338444555555555555",
	} {
		repeat, err := newRepeatCheck(spelling, nil)

		require.NoError(t, err, spelling)
		assert.Equal(t, canonical, repeat.requestID, spelling)
		assert.Equal(t, "8f7b598b-f549-52bb-9d0a-c8fc9e4c792b", repeat.eventID, spelling)
	}
}

func TestNewRepeatCheck_RefusesAnIDItCannotUse(t *testing.T) {
	for id, want := range map[string]string{
		"nope":          `request_id "nope" is not a UUID`,
		nilUserID:       "request_id is the nil UUID",
		boxRequestEvent: "request_id " + boxRequestEvent + " is a version 5 UUID, which looks like an event ID; nothing was appended",
	} {
		_, err := newRepeatCheck(id, nil)

		requireCode(t, err, RefusalInvalidRequest)
		assert.ErrorContains(t, err, want)
	}
}

func TestFirstDifference_NamesTheFirstFieldThatIsNotTheSame(t *testing.T) {
	same := requestField{"item", "a", "a"}

	assert.Empty(t, firstDifference())
	assert.Empty(t, firstDifference(same))
	assert.Equal(t, `that request has size "1" and this one has ""`,
		firstDifference(same, requestField{"size", "1", ""}, requestField{"color", "red", "blue"}))
}
