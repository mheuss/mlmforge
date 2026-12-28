package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mlmforge/mlmforge/internal/platform"
)

// storedRows answers every read with the same rows.
type storedRows struct {
	version int64
	rows    *StreamlineRows
	err     error
	onRead  func()
}

func (s storedRows) ProjectedRows(context.Context, string) (int64, *StreamlineRows, error) {
	if s.onRead != nil {
		s.onRead()
	}
	return s.version, s.rows, s.err
}

// streamlineEvents returns a store whose streamline stream ends at last.
func streamlineEvents(t *testing.T, id string, last int) *platform.MemoryEventStore {
	t.Helper()
	events := platform.NewMemoryEventStore()
	for i := range int64(last) {
		saveStreamlineEvents(t, events, id, i)
	}
	return events
}

func saveStreamlineEvents(t *testing.T, events *platform.MemoryEventStore, id string, after int64) {
	t.Helper()
	require.NoError(t, events.Append(t.Context(), StreamlineStreamName(id), after,
		[]platform.NewEvent{{ID: uuid.NewString(), Type: EventTypeStreamlineChanged, Payload: json.RawMessage(`{}`)}}))
}

// twoStreams holds person 1, who owns and sits in both streams, and person 2,
// who sits in the second.
func twoStreams() *StreamlineRows {
	first, second := testUserUUID(1), testUserUUID(2)
	return &StreamlineRows{Settings: streamlineSettings(), NextStreamID: 3,
		Streams: []StreamState{
			{ID: 1, OwnerID: &first, People: []StreamPerson{{UserID: first}}},
			{ID: 2, OwnerID: &first, Frozen: true, People: []StreamPerson{{UserID: first}, {UserID: second}}},
		},
		Members: []StreamlineMember{{UserID: first}, {UserID: second, SponsorID: &first}}}
}

func TestLookUpStreamline_ReturnsTheRowsAndBothVersions(t *testing.T) {
	id, rows := testTreeUUID(1), twoStreams()

	got, err := LookUpStreamline(t.Context(), streamlineEvents(t, id, 4), storedRows{version: 4, rows: rows}, id)

	require.NoError(t, err)
	assert.Equal(t, StoredStreamline{StructureID: id, Versions: TreeVersions{Stored: 4, Last: 4, noun: streamlineNoun}, Rows: rows}, got)
	assert.Empty(t, got.Versions.Note())
}

func TestLookUpStreamline_ReadsAnotherSpellingOfTheID(t *testing.T) {
	id := "abcdefab-cdef-abcd-efab-cdefabcdefab"

	got, err := LookUpStreamline(t.Context(), streamlineEvents(t, id, 1), storedRows{version: 1, rows: twoStreams()}, strings.ToUpper(id))

	require.NoError(t, err)
	assert.Equal(t, id, got.StructureID)
	assert.Equal(t, int64(1), got.Versions.Last)
}

func TestLookUpStreamline_SaysWhenTheVersionsDiffer(t *testing.T) {
	id := testTreeUUID(1)
	for name, tc := range map[string]struct {
		store storedRows
		saved int
		note  string
	}{
		"some rows": {storedRows{version: 2, rows: twoStreams()}, 3,
			"the stored streamline is behind: it is at version 2, and its saved events end at version 3"},
		"no rows": {storedRows{}, 3,
			"the stored streamline may be behind: it records no version, and its saved events end at version 3"},
		"no saved events": {storedRows{version: 2, rows: twoStreams()}, 0,
			"the stored streamline is at version 2, and its saved events end at version 0"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := LookUpStreamline(t.Context(), streamlineEvents(t, id, tc.saved), tc.store, id)

			require.NoError(t, err)
			assert.Equal(t, tc.note, got.Versions.Note())
			_, err = got.Place(testUserUUID(9))
			var absent *PersonNotInStreamlineError
			require.ErrorAs(t, err, &absent)
			assert.ErrorContains(t, err, "; "+tc.note)
		})
	}
}

func TestLookUpStreamline_AnEventSavedAfterTheRowsWereReadShows(t *testing.T) {
	id := testTreeUUID(1)
	events := streamlineEvents(t, id, 1)
	store := storedRows{version: 1, rows: twoStreams(), onRead: func() { saveStreamlineEvents(t, events, id, 1) }}

	got, err := LookUpStreamline(t.Context(), events, store, id)

	require.NoError(t, err)
	assert.True(t, got.Versions.Behind())
}

func TestLookUpStreamline_Refusals(t *testing.T) {
	id := testTreeUUID(1)

	_, err := LookUpStreamline(t.Context(), platform.NewMemoryEventStore(), storedRows{}, id)
	var missing *StreamlineNotFoundError
	require.ErrorAs(t, err, &missing)
	assert.EqualError(t, err, "streamline "+id+" does not exist: it has no saved events and no stored rows")

	_, err = LookUpStreamline(t.Context(), platform.NewMemoryEventStore(), storedRows{}, "s9")
	assert.ErrorContains(t, err, `structure_id "s9" is not a UUID`)
}

func TestLookUpStreamline_AFailedReadReturnsNothing(t *testing.T) {
	id, cause := testTreeUUID(1), errors.New("connection reset")
	for name, tc := range map[string]struct {
		rowsErr, lastErr error
		want             string
	}{
		"the stored rows": {rowsErr: cause, want: "read the stored rows of streamline " + id + ": connection reset"},
		"the stream":      {lastErr: cause, want: "read the last saved event of streamline " + id + ": connection reset"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := LookUpStreamline(t.Context(), &orderedReads{lastErr: tc.lastErr},
				storedRows{version: 1, rows: twoStreams(), err: tc.rowsErr}, id)

			require.ErrorIs(t, err, cause)
			assert.EqualError(t, err, tc.want)
			assert.Equal(t, StoredStreamline{}, got)
		})
	}
}

func TestStoredStreamline_PlaceReadsAnotherSpellingOfTheID(t *testing.T) {
	id := "fedcbafe-dcba-fedc-bafe-dcbafedcbafe"
	stored := StoredStreamline{StructureID: testTreeUUID(1), Rows: &StreamlineRows{
		Streams: []StreamState{{ID: 1, OwnerID: &id, People: []StreamPerson{{UserID: id}}}},
		Members: []StreamlineMember{{UserID: id}}}}

	got, err := stored.Place(strings.ToUpper(id))

	require.NoError(t, err)
	assert.Equal(t, StreamlinePlace{UserID: id, SitsIn: []uint32{1}, Owns: []uint32{1}}, got)
}

func TestStoredStreamline_ASeatWithNoMemberRowIsReportedTheSameWay(t *testing.T) {
	id, rows := testTreeUUID(1), twoStreams()
	rows.Members = rows.Members[:1]
	stored := StoredStreamline{StructureID: id, Versions: TreeVersions{Stored: 4, Last: 4, noun: streamlineNoun}, Rows: rows}
	want := testUserUUID(2) + " has a seat in stream 2 of streamline " + id + ", and the stored rows hold no member with that ID"

	_, _, err := stored.Stream(2)
	assert.EqualError(t, err, want)

	_, err = stored.Place(testUserUUID(2))
	assert.EqualError(t, err, want)
}

func TestStoredStreamline_PlaceSaysWhereAPersonIs(t *testing.T) {
	first, second := testUserUUID(1), testUserUUID(2)
	stored := StoredStreamline{StructureID: testTreeUUID(1), Versions: TreeVersions{Stored: 4, Last: 4, noun: streamlineNoun}, Rows: twoStreams()}

	owner, err := stored.Place(first)
	require.NoError(t, err)
	assert.Equal(t, StreamlinePlace{UserID: first, SitsIn: []uint32{1, 2}, Owns: []uint32{1, 2}}, owner)

	member, err := stored.Place(second)
	require.NoError(t, err)
	assert.Equal(t, StreamlinePlace{UserID: second, SponsorID: &first, SitsIn: []uint32{2}}, member)

	_, err = stored.Place(testUserUUID(9))
	assert.EqualError(t, err, "person "+testUserUUID(9)+" is not in streamline "+testTreeUUID(1)+" at version 4")

	_, err = stored.Place("u")
	assert.ErrorContains(t, err, `user_id "u" is not a UUID`)
}

func TestStoredStreamline_StreamListsItsPeopleFromTheTopDown(t *testing.T) {
	first, second := testUserUUID(1), testUserUUID(2)
	rows := twoStreams()
	rows.Streams[1].People = []StreamPerson{{UserID: second}, {UserID: first}}
	stored := StoredStreamline{StructureID: testTreeUUID(1), Versions: TreeVersions{Stored: 4, Last: 4, noun: streamlineNoun}, Rows: rows}

	stream, people, err := stored.Stream(2)

	require.NoError(t, err)
	assert.Equal(t, rows.Streams[1], stream)
	assert.Equal(t, []StreamlineMember{{UserID: second, SponsorID: &first}, {UserID: first}}, people)
}

func TestStoredStreamline_StreamRefusals(t *testing.T) {
	id := testTreeUUID(1)
	level, late := TreeVersions{Stored: 4, Last: 4, noun: streamlineNoun}, TreeVersions{Last: 1, noun: streamlineNoun}

	_, _, err := StoredStreamline{StructureID: id, Versions: level, Rows: twoStreams()}.Stream(9)
	var absent *StreamNotInStreamlineError
	require.ErrorAs(t, err, &absent)
	assert.EqualError(t, err, "streamline "+id+" has no open stream 9 at version 4")

	_, _, err = StoredStreamline{StructureID: id, Versions: late}.Stream(1)
	assert.EqualError(t, err, "streamline "+id+" has no open stream 1 at version 0; "+late.Note())
}
