package networkengine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/mlmforge/mlmforge/internal/platform"
)

// streamlineEnv holds what the streamline writer tests share.
type streamlineEnv struct {
	*writerIntegration
	eventStore platform.EventStore
	store      StreamlineStore
	snapshots  SnapshotStore
	locker     TreeLocker
	// engineOf, when set, wraps the worker each writer gets.
	engineOf func(StreamlineEngine) StreamlineEngine
}

func newStreamlineEnv(t *testing.T) *streamlineEnv {
	t.Helper()
	it := newWriterIntegration(t)
	return &streamlineEnv{writerIntegration: it, eventStore: it.events, store: NewPostgresStreamlineStore(it.pool),
		snapshots: it.snapshots, locker: NewMemoryTreeLocker()}
}

// newCreatedStreamline returns an env whose streamline exists and is empty.
func newCreatedStreamline(t *testing.T, settings StreamlineSettings) *streamlineEnv {
	t.Helper()
	env := newStreamlineEnv(t)
	res, err := env.writer(t).Create(context.Background(), createStreamline(settings))
	requireWritten(t, res, err)
	return env
}

// asking returns testActor with a new request ID.
func asking() Actor {
	actor := testActor
	actor.RequestID = uuid.NewString()
	return actor
}

func createStreamline(settings StreamlineSettings) CreateStreamlineRequest {
	return CreateStreamlineRequest{StructureID: historyStructure, Settings: settings, Actor: asking(), Reason: testReason}
}

// writer builds a writer over a fresh worker. Its clock reads writeTime.
func (e *streamlineEnv) writer(t *testing.T) *StreamlineWriter {
	t.Helper()
	var engine StreamlineEngine = e.engine(t)
	if e.engineOf != nil {
		engine = e.engineOf(engine)
	}
	w := NewStreamlineWriter(e.eventStore, e.store, e.snapshots, engine, e.locker)
	w.now = func() time.Time { return writeTime }
	return w
}

// ask runs r through w, with a request ID no other request has.
func ask(w *StreamlineWriter, r historyRequest) (WriteResult, error) {
	ctx, actor := context.Background(), asking()
	switch r.op {
	case historyJoin:
		return w.Join(ctx, StreamlineJoinRequest{StructureID: historyStructure, UserID: r.user, SponsorID: r.sponsor,
			StreamID: r.stream, EnrolledAt: time.Unix(r.at, 0), Actor: actor, Reason: testReason})
	case historyRemove:
		return w.Remove(ctx, StreamlineRemoveRequest{StructureID: historyStructure, UserID: r.user, Actor: actor, Reason: testReason})
	case historyAllow:
		return w.SetAllowance(ctx, StreamlineAllowanceRequest{StructureID: historyStructure, UserID: r.user, Total: r.total, Actor: actor})
	}
	return WriteResult{}, errors.New("no such operation " + string(r.op))
}

// run saves requests, each through its own writer.
func (e *streamlineEnv) run(t *testing.T, requests ...historyRequest) {
	t.Helper()
	for _, r := range requests {
		res, err := ask(e.writer(t), r)
		requireWritten(t, res, err)
	}
}

// requireWritten requires a write that was saved and projected with nothing to report.
func requireWritten(t *testing.T, res WriteResult, err error) {
	t.Helper()
	require.NoError(t, err)
	require.NoError(t, errors.Join(res.ProjectionErr, res.ReleaseErr))
	require.NotEmpty(t, res.EventID)
	require.Empty(t, res.Warnings)
}

// load loads the streamline into a fresh worker, and returns what that worker
// then holds.
func (e *streamlineEnv) load(t *testing.T) (LoadResult, *StreamlineState) {
	t.Helper()
	w := e.writer(t)
	res, err := w.Load(context.Background(), historyStructure)
	require.NoError(t, err)
	return res, requireStreamline(t, w.engine)
}

// rowText returns every row of the streamline tables as text, by table.
func (e *streamlineEnv) rowText(t *testing.T) map[string]string {
	t.Helper()
	rows := map[string]string{}
	for _, table := range []string{"streamlines", "streamline_streams", "streamline_seats", "streamline_members"} {
		var text string
		require.NoError(t, e.pool.QueryRow(context.Background(),
			`SELECT coalesce(string_agg(r::text, E'\n' ORDER BY r::text), '') FROM `+table+` r`).Scan(&text))
		rows[table] = text
	}
	return rows
}

// noReport fails the test when a rebuild reports differences.
func noReport(t *testing.T) func([]TableDifferences) error {
	return func(tables []TableDifferences) error {
		t.Errorf("the rebuild reported %+v", tables)
		return nil
	}
}

// rebuild rebuilds the streamline's rows, and returns how each table differed.
func (e *streamlineEnv) rebuild(t *testing.T) (RebuildResult, []TableDifferences) {
	t.Helper()
	var differences []TableDifferences
	res, err := e.writer(t).RebuildTables(context.Background(), historyStructure, func(tables []TableDifferences) error {
		differences = tables
		return nil
	})
	require.NoError(t, errors.Join(err, res.ReleaseErr))
	return res, differences
}

// takeSnapshot stores a snapshot of the streamline as it is now.
func (e *streamlineEnv) takeSnapshot(t *testing.T) {
	t.Helper()
	ctx, w := context.Background(), e.writer(t)
	_, settings, err := w.existing(ctx, historyStructure)
	require.NoError(t, err)
	_, err = w.Load(ctx, historyStructure)
	require.NoError(t, err)
	version, _, err := e.store.ProjectedVersion(ctx, historyStructure)
	require.NoError(t, err)
	warning, _, stored := w.takeSnapshot(ctx, historyStructure, settings, version)
	require.True(t, stored, warning)
}

// saveStreamlineEvent appends an event to the streamline's stream without projecting it.
func (e *streamlineEnv) saveStreamlineEvent(t *testing.T, eventType string, payload any) platform.Event {
	t.Helper()
	return appendStreamlineEvent(t, e.eventStore, eventType, payload)
}

// streamJoin, streamLeave and streamTotal are requests in their shortest form.
func streamJoin(user, sponsor int, at int64) historyRequest {
	r := historyRequest{op: historyJoin, user: testUserUUID(user), at: at}
	if sponsor != 0 {
		r.sponsor = testUserUUID(sponsor)
	}
	return r
}

func streamLeave(user int) historyRequest {
	return historyRequest{op: historyRemove, user: testUserUUID(user)}
}

func streamTotal(user int, total uint32) historyRequest {
	return historyRequest{op: historyAllow, user: testUserUUID(user), total: total}
}
