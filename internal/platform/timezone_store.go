package platform

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/period"
)

// PermissionTimeZoneSet is the permission that setting the company's time zone needs.
const PermissionTimeZoneSet = "timezone.set"

// ErrNoTimeZone reports that the company has no time zone.
var ErrNoTimeZone = errors.New("no company time zone is set")

// SettingActor says who asks for a change to a company setting, under which
// permission, and in which request.
type SettingActor struct {
	Type       string
	ID         string
	Verified   bool
	Permission string
	RequestID  string
}

// TimeZoneRequest asks for a change of the company's time zone.
type TimeZoneRequest struct {
	// Change has a zero From when it asks for the company's first zone.
	Change period.ZoneChange
	Actor  SettingActor
	Reason string
}

// TimeZoneRecord is a recorded change.
type TimeZoneRecord struct {
	ID         int64
	Change     period.ZoneChange
	Actor      SettingActor
	Reason     string
	RecordedAt time.Time
	// ReplacedBy is the ID of the change that replaced this one before it
	// applied, or zero.
	ReplacedBy int64
}

// TimeZoneResult is what Set did.
type TimeZoneResult struct {
	// Saved is false when the request repeated the last recorded change.
	Saved  bool
	Record TimeZoneRecord
	// Replaced holds the pending changes that Record replaced, oldest first.
	Replaced []TimeZoneRecord
	// Zones is the history with Record in it.
	Zones *period.Zones
	// CheckedAt is the time the request was checked against.
	CheckedAt time.Time
}

// TimeZoneStore keeps the history of the company's time zone in Postgres. It
// never changes or deletes a recorded change.
type TimeZoneStore struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

// NewTimeZoneStore returns a store that reads and writes through pool.
func NewTimeZoneStore(pool *pgxpool.Pool) *TimeZoneStore {
	return &TimeZoneStore{pool: pool, now: time.Now}
}

const (
	timeZoneHistorySQL = `SELECT id, zone, COALESCE(from_date::text, ''), recorded_at,
		actor_type, actor_id, actor_verified, permission, request_id, reason
		FROM company_time_zones ORDER BY id`

	// Readers do not wait for this lock, and another Set does.
	lockTimeZonesSQL = `LOCK TABLE company_time_zones IN SHARE ROW EXCLUSIVE MODE`

	insertTimeZoneSQL = `INSERT INTO company_time_zones
		(zone, from_date, recorded_at, actor_type, actor_id, actor_verified, permission, request_id, reason)
		VALUES ($1, NULLIF($2, '')::date, $3, $4, $5, $6, $7, $8, $9) RETURNING id`
)

// Load returns the company's time zones. With none set, the error wraps ErrNoTimeZone.
func (s *TimeZoneStore) Load(ctx context.Context) (*period.Zones, error) {
	records, err := readTimeZones(ctx, s.pool)
	if err != nil {
		return nil, fmt.Errorf("load the company's time zones: %w", err)
	}
	if len(records) == 0 {
		return nil, fmt.Errorf("%w: set one with mlmforge timezone set", ErrNoTimeZone)
	}
	zones, err := zonesOf(records)
	if err != nil {
		return nil, fmt.Errorf("load the company's time zones: %w", err)
	}
	return zones, nil
}

// History returns every recorded change, oldest first.
func (s *TimeZoneStore) History(ctx context.Context) ([]TimeZoneRecord, error) {
	records, err := readTimeZones(ctx, s.pool)
	if err != nil {
		return nil, fmt.Errorf("read the company's time zone history: %w", err)
	}
	return records, nil
}

// Set records a change of the company's time zone. A request that repeats the
// last recorded change saves nothing and returns that change.
func (s *TimeZoneStore) Set(ctx context.Context, req TimeZoneRequest) (TimeZoneResult, error) {
	result, err := s.set(ctx, req)
	if err != nil {
		return TimeZoneResult{}, fmt.Errorf("set the company's time zone: %w", err)
	}
	return result, nil
}

func (s *TimeZoneStore) set(ctx context.Context, req TimeZoneRequest) (TimeZoneResult, error) {
	req, err := checkedTimeZoneRequest(req)
	if err != nil {
		return TimeZoneResult{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return TimeZoneResult{}, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, lockTimeZonesSQL); err != nil {
		return TimeZoneResult{}, fmt.Errorf("lock the history: %w", err)
	}
	// Read the clock after the wait for the lock, so that the notice is not
	// measured from a time that has passed.
	now := s.now().UTC().Truncate(time.Microsecond)
	records, err := readTimeZones(ctx, tx)
	if err != nil {
		return TimeZoneResult{}, fmt.Errorf("read the history: %w", err)
	}
	// A retry can arrive when its date is too close for the rules, so look for a
	// repeat before the rules are checked.
	if n := len(records); n > 0 && records[n-1].Change == req.Change {
		zones, err := zonesOf(records)
		if err != nil {
			return TimeZoneResult{}, err
		}
		return timeZoneResult(records, zones, false, now), nil
	}
	zones, err := zonesWith(records, req.Change, now)
	if err != nil {
		return TimeZoneResult{}, err
	}
	record := TimeZoneRecord{Change: req.Change, Actor: req.Actor, Reason: req.Reason, RecordedAt: now}
	from := ""
	if !req.Change.From.IsZero() {
		from = req.Change.From.String()
	}
	if err := tx.QueryRow(ctx, insertTimeZoneSQL, req.Change.Zone, from, now, req.Actor.Type, req.Actor.ID, req.Actor.Verified,
		req.Actor.Permission, req.Actor.RequestID, req.Reason).Scan(&record.ID); err != nil {
		return TimeZoneResult{}, fmt.Errorf("insert the change: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return TimeZoneResult{}, fmt.Errorf("commit: %w", err)
	}
	return timeZoneResult(markReplaced(append(records, record)), zones, true, now), nil
}

// timeZoneResult returns the result whose record is the last of records.
func timeZoneResult(records []TimeZoneRecord, zones *period.Zones, saved bool, now time.Time) TimeZoneResult {
	last := records[len(records)-1]
	result := TimeZoneResult{Saved: saved, Record: last, Zones: zones, CheckedAt: now}
	for _, r := range records {
		if r.ReplacedBy == last.ID {
			result.Replaced = append(result.Replaced, r)
		}
	}
	return result
}

// zonesWith returns the history of records with change added at now.
func zonesWith(records []TimeZoneRecord, change period.ZoneChange, now time.Time) (*period.Zones, error) {
	if len(records) == 0 {
		return period.NewZones([]period.ZoneChange{change})
	}
	zones, err := zonesOf(records)
	if err != nil {
		return nil, err
	}
	return zones.Add(change, now)
}

func zonesOf(records []TimeZoneRecord) (*period.Zones, error) {
	changes := make([]period.ZoneChange, len(records))
	for i, r := range records {
		changes[i] = r.Change
	}
	return period.NewZones(changes)
}

// markReplaced sets ReplacedBy on each record that a later one replaced. The
// first later change with the same or an earlier date replaces a change.
func markReplaced(records []TimeZoneRecord) []TimeZoneRecord {
	for i := range records {
		for _, later := range records[i+1:] {
			if records[i].ReplacedBy == 0 && later.Change.From.Compare(records[i].Change.From) <= 0 {
				records[i].ReplacedBy = later.ID
			}
		}
	}
	return records
}

// readTimeZones returns every recorded change, oldest first.
func readTimeZones(ctx context.Context, db interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}) ([]TimeZoneRecord, error) {
	rows, err := db.Query(ctx, timeZoneHistorySQL)
	if err != nil {
		return nil, err
	}
	records, err := pgx.CollectRows(rows, scanTimeZone)
	if err != nil {
		return nil, err
	}
	return markReplaced(records), nil
}

func scanTimeZone(row pgx.CollectableRow) (TimeZoneRecord, error) {
	var r TimeZoneRecord
	var from string
	if err := row.Scan(&r.ID, &r.Change.Zone, &from, &r.RecordedAt,
		&r.Actor.Type, &r.Actor.ID, &r.Actor.Verified, &r.Actor.Permission, &r.Actor.RequestID, &r.Reason); err != nil {
		return TimeZoneRecord{}, err
	}
	r.RecordedAt = r.RecordedAt.UTC()
	if from == "" {
		return r, nil
	}
	date, err := period.ParseDate(from)
	if err != nil {
		return TimeZoneRecord{}, fmt.Errorf("change %d: %w", r.ID, err)
	}
	r.Change.From = date
	return r, nil
}

// checkedTimeZoneRequest checks who asks and why, and returns the request as it
// will be stored.
func checkedTimeZoneRequest(req TimeZoneRequest) (TimeZoneRequest, error) {
	for _, f := range []struct{ name, value string }{{"actor_type", req.Actor.Type}, {"permission", req.Actor.Permission}} {
		if f.value == "" || strings.TrimSpace(f.value) != f.value {
			return TimeZoneRequest{}, fmt.Errorf("the request's %s %q is blank, or starts or ends with whitespace", f.name, f.value)
		}
		if problem := TextProblem(f.value); problem != "" {
			return TimeZoneRequest{}, fmt.Errorf("the request's %s %q %s", f.name, f.value, problem)
		}
	}
	for _, f := range []struct {
		name  string
		value *string
	}{{"actor_id", &req.Actor.ID}, {"request_id", &req.Actor.RequestID}} {
		// Parse alone accepts text around a UUID.
		if err := uuid.Validate(*f.value); err != nil {
			return TimeZoneRequest{}, fmt.Errorf("%s %q is not a UUID: %w", f.name, *f.value, err)
		}
		id, err := uuid.Parse(*f.value)
		if err != nil {
			return TimeZoneRequest{}, fmt.Errorf("%s %q is not a UUID: %w", f.name, *f.value, err)
		}
		if id == uuid.Nil {
			return TimeZoneRequest{}, fmt.Errorf("%s is the nil UUID", f.name)
		}
		*f.value = id.String()
	}
	req.Reason = strings.TrimSpace(req.Reason)
	if req.Reason == "" {
		return TimeZoneRequest{}, errors.New("the reason is empty after trimming whitespace")
	}
	if problem := TextProblem(req.Reason); problem != "" {
		return TimeZoneRequest{}, fmt.Errorf("the reason %q %s", req.Reason, problem)
	}
	return req, nil
}
