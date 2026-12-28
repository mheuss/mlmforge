package platform

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/period"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	zoneActor = SettingActor{Type: "admin", ID: "0000000a-0000-0000-0000-000000000001", Permission: PermissionTimeZoneSet,
		RequestID: "0000000b-0000-0000-0000-000000000001"}
	zoneTime = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
)

// zoneRequest asks for zone from a date written as YYYY-MM-DD, or for all dates
// when from is empty.
func zoneRequest(t *testing.T, zone, from string) TimeZoneRequest {
	t.Helper()
	change := period.ZoneChange{Zone: zone}
	if from != "" {
		date, err := period.ParseDate(from)
		require.NoError(t, err)
		change.From = date
	}
	return TimeZoneRequest{Change: change, Actor: zoneActor, Reason: "launch"}
}

// zoneStoreAt returns a store over pool whose clock reads now.
func zoneStoreAt(pool *pgxpool.Pool, now time.Time) *TimeZoneStore {
	s := NewTimeZoneStore(pool)
	s.now = func() time.Time { return now }
	return s
}

// newZoneStore returns a store over an empty database, and its pool.
func newZoneStore(t *testing.T) (*TimeZoneStore, *pgxpool.Pool) {
	t.Helper()
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	pool := pgContainer.NewPool(t)
	return zoneStoreAt(pool, zoneTime), pool
}

func setZone(t *testing.T, s *TimeZoneStore, zone, from string) TimeZoneResult {
	t.Helper()
	result, err := s.Set(t.Context(), zoneRequest(t, zone, from))
	require.NoError(t, err, "%s from %q", zone, from)
	return result
}

// zoneHistory returns each recorded change as "zone from replacedBy".
func zoneHistory(t *testing.T, s *TimeZoneStore) []string {
	t.Helper()
	records, err := s.History(t.Context())
	require.NoError(t, err)
	out := make([]string, len(records))
	for i, r := range records {
		require.EqualValues(t, i+1, r.ID)
		out[i] = fmt.Sprintf("%s %s %d", r.Change.Zone, r.Change.From, r.ReplacedBy)
	}
	return out
}

const allDates = "0000-00-00"

func TestTimeZoneStore_LoadWithNoZoneNamesTheCommand(t *testing.T) {
	s, _ := newZoneStore(t)

	zones, err := s.Load(t.Context())

	require.ErrorIs(t, err, ErrNoTimeZone)
	require.EqualError(t, err, "no company time zone is set: set one with mlmforge timezone set")
	assert.Nil(t, zones)
	assert.Empty(t, zoneHistory(t, s))
}

// queryLog records the SQL of each query.
type queryLog struct{ queries []string }

func (l *queryLog) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	l.queries = append(l.queries, q.SQL)
	return ctx
}

func (l *queryLog) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestTimeZoneStore_LoadRunsOneQuery(t *testing.T) {
	s, _ := newZoneStore(t)
	setZone(t, s, "America/Denver", "")
	setZone(t, s, "Asia/Tokyo", "2027-03-01")
	log := &queryLog{}
	cfg, err := pgxpool.ParseConfig(pgContainer.DSN)
	require.NoError(t, err)
	cfg.ConnConfig.Tracer = log
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	_, err = NewTimeZoneStore(pool).Load(t.Context())

	require.NoError(t, err)
	assert.Equal(t, []string{timeZoneHistorySQL}, log.queries)
}

func TestTimeZoneStore_SetRecordsWhoAskedAndLoadReadsItBack(t *testing.T) {
	s, _ := newZoneStore(t)
	s.now = func() time.Time { return zoneTime.Add(1999 * time.Nanosecond) }
	req := zoneRequest(t, "America/Denver", "")
	req.Reason = " launch \n"
	req.Actor.ID = "{0000000A-0000-0000-0000-000000000001}"
	req.Actor.RequestID = "0000000B-0000-0000-0000-000000000001"
	req.Actor.Verified = true
	actor := zoneActor
	actor.Verified = true

	result, err := s.Set(t.Context(), req)

	require.NoError(t, err)
	want := TimeZoneRecord{ID: 1, Change: req.Change, Actor: actor, Reason: "launch", RecordedAt: zoneTime.Add(time.Microsecond)}
	assert.True(t, result.Saved)
	assert.Equal(t, want, result.Record)
	assert.Empty(t, result.Replaced)
	assert.Equal(t, want.RecordedAt, result.CheckedAt)
	records, err := s.History(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []TimeZoneRecord{want}, records)
	zones, err := s.Load(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "2026-12-28T07:00:00Z", zones.Start(zones.DateOf(zoneTime)).UTC().Format(time.RFC3339))
}

func TestTimeZoneStore_ADateReadsBackAsItWasSet(t *testing.T) {
	s, _ := newZoneStore(t)
	setZone(t, s, "America/Denver", "")
	req := zoneRequest(t, "Asia/Tokyo", "2027-03-01")
	_, err := s.Set(t.Context(), req)
	require.NoError(t, err)
	far := zoneRequest(t, "UTC", "")
	far.Change.From, err = period.NewDate(20270, time.March, 1)
	require.NoError(t, err)
	_, err = s.Set(t.Context(), far)
	require.NoError(t, err)
	cfg, err := pgxpool.ParseConfig(pgContainer.DSN)
	require.NoError(t, err)
	cfg.ConnConfig.RuntimeParams["datestyle"] = "German"
	german, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(german.Close)

	for name, pool := range map[string]*pgxpool.Pool{"ISO": s.pool, "German": german} {
		t.Run("DateStyle "+name, func(t *testing.T) {
			records, err := NewTimeZoneStore(pool).History(t.Context())
			require.NoError(t, err)
			require.Len(t, records, 3)
			assert.Equal(t, req.Change, records[1].Change)
			assert.Equal(t, far.Change, records[2].Change)
		})
	}
}

func TestTimeZoneStore_AReplacementNamesEachPendingChangeItReplaced(t *testing.T) {
	s, _ := newZoneStore(t)
	setZone(t, s, "America/Denver", "")
	setZone(t, s, "Asia/Tokyo", "2027-03-01")
	setZone(t, s, "UTC", "2027-04-01")

	result := setZone(t, s, "Europe/Paris", "2027-02-20")

	require.Len(t, result.Replaced, 2)
	assert.Equal(t, []string{"Asia/Tokyo", "UTC"}, []string{result.Replaced[0].Change.Zone, result.Replaced[1].Change.Zone})
	again := setZone(t, s, "America/Denver", "2027-02-20")
	require.Len(t, again.Replaced, 1)
	assert.Equal(t, "Europe/Paris", again.Replaced[0].Change.Zone)
	assert.Equal(t, []string{"America/Denver " + allDates + " 0", "Asia/Tokyo 2027-03-01 4", "UTC 2027-04-01 4", "Europe/Paris 2027-02-20 5",
		"America/Denver 2027-02-20 0"}, zoneHistory(t, s))
	zones, err := s.Load(t.Context())
	require.NoError(t, err)
	date, err := period.ParseDate("2027-05-01")
	require.NoError(t, err)
	assert.Equal(t, "America/Denver", zones.Start(date).Location().String())
	assert.Equal(t, zones, again.Zones)
}

func TestTimeZoneStore_ARepeatOfTheLastChangeSavesNothing(t *testing.T) {
	s, pool := newZoneStore(t)
	first := setZone(t, s, "America/Denver", "")

	repeat := setZone(t, zoneStoreAt(pool, zoneTime.AddDate(0, 0, 40)), "America/Denver", "")

	assert.False(t, repeat.Saved)
	assert.Equal(t, first.Record, repeat.Record)
	assert.Equal(t, zoneTime.AddDate(0, 0, 40), repeat.CheckedAt)

	setZone(t, s, "UTC", "2027-01-10")
	dated := setZone(t, s, "Asia/Tokyo", "2027-01-05")
	// The date is now one day away, which a new change could not use.
	late := setZone(t, zoneStoreAt(pool, zoneTime.AddDate(0, 0, 7)), "Asia/Tokyo", "2027-01-05")

	assert.False(t, late.Saved)
	assert.Equal(t, dated.Record, late.Record)
	assert.Equal(t, dated.Replaced, late.Replaced)
	assert.True(t, setZone(t, s, "Asia/Tokyo", "2027-01-20").Saved, "the same zone from another date")
	assert.Equal(t, []string{"America/Denver " + allDates + " 0", "UTC 2027-01-10 3", "Asia/Tokyo 2027-01-05 0", "Asia/Tokyo 2027-01-20 0"},
		zoneHistory(t, s))
}

func TestTimeZoneStore_ARefusedRequestSavesNothing(t *testing.T) {
	s, _ := newZoneStore(t)
	refuse := func(t *testing.T, req TimeZoneRequest, want string) {
		t.Helper()
		before := zoneHistory(t, s)
		result, err := s.Set(t.Context(), req)
		require.ErrorContains(t, err, "set the company's time zone: ")
		require.ErrorContains(t, err, want)
		assert.Zero(t, result)
		assert.Equal(t, before, zoneHistory(t, s))
	}
	badNames := []string{"", "Local", "EST", "MST7MDT", "posix/America/Denver", "right/America/Denver", "America/Dever"}
	for _, name := range badNames {
		refuse(t, zoneRequest(t, name, ""), `time zone "`+name+`"`)
	}
	refuse(t, zoneRequest(t, "America/Denver", "2027-06-01"), "it has to apply to all dates, with no start date")

	setZone(t, s, "Pacific/Pago_Pago", "")

	for _, name := range badNames {
		refuse(t, zoneRequest(t, name, "2027-06-01"), `time zone "`+name+`"`)
	}
	refuse(t, zoneRequest(t, "America/Denver", ""), "has no start date")
	refuse(t, zoneRequest(t, "America/Denver", "2026-12-29"), "starts too soon")
	refuse(t, zoneRequest(t, "Pacific/Kiritimati", "2027-06-01"), "before 2027-05-31 starts")
	for want, edit := range map[string]func(*TimeZoneRequest){
		"the reason is empty":                        func(r *TimeZoneRequest) { r.Reason = " \t" },
		"holds a NUL byte":                           func(r *TimeZoneRequest) { r.Reason = "a\x00b" },
		`actor_type "" is blank`:                     func(r *TimeZoneRequest) { r.Actor.Type = "" },
		`permission " x" is blank, or starts or`:     func(r *TimeZoneRequest) { r.Actor.Permission = " x" },
		`permission "\xff" is not valid UTF-8`:       func(r *TimeZoneRequest) { r.Actor.Permission = "\xff" },
		`actor_id "mike" is not a UUID`:              func(r *TimeZoneRequest) { r.Actor.ID = "mike" },
		"actor_id is the nil UUID":                   func(r *TimeZoneRequest) { r.Actor.ID = uuid.Nil.String() },
		`request_id "x` + zoneActor.RequestID + `y"`: func(r *TimeZoneRequest) { r.Actor.RequestID = "x" + zoneActor.RequestID + "y" },
	} {
		req := zoneRequest(t, "America/Denver", "2027-06-01")
		edit(&req)
		refuse(t, req, want)
	}
	assert.True(t, setZone(t, s, "America/Denver", "2027-06-01").Saved, "the same request with nothing edited")
}

func TestTimeZoneStore_AStoredZoneThatDoesNotLoadIsAnError(t *testing.T) {
	s, pool := newZoneStore(t)
	setZone(t, s, "America/Denver", "")
	_, err := pool.Exec(t.Context(), `UPDATE company_time_zones SET zone = 'America/Dever'`)
	require.NoError(t, err)

	zones, err := s.Load(t.Context())
	require.ErrorContains(t, err, `load the company's time zones: time zone "America/Dever" does not load`)
	assert.Nil(t, zones)
	_, err = s.Set(t.Context(), zoneRequest(t, "America/Denver", "2027-06-01"))
	require.ErrorContains(t, err, `time zone "America/Dever" does not load`)
	assert.Len(t, zoneHistory(t, s), 1)
}
