package main

import (
	"testing"
	"time"

	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/period"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newTimezoneEnv returns a store over an empty test database.
func newTimezoneEnv(t *testing.T) *platform.TimeZoneStore {
	t.Helper()
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	return platform.NewTimeZoneStore(pgContainer.NewPool(t))
}

// timeZones returns every recorded change.
func timeZones(t *testing.T, store *platform.TimeZoneStore) []platform.TimeZoneRecord {
	t.Helper()
	records, err := store.History(t.Context())
	require.NoError(t, err)
	return records
}

func TestTimezone_SetReplaceAndShow(t *testing.T) {
	store := newTimezoneEnv(t)
	run := func(args ...string) string {
		t.Helper()
		stdout, stderr, err := runRoot(args...)
		require.NoError(t, err, stderr)
		return stdout
	}
	assert.Equal(t, "No company time zone is set. Set one with mlmforge timezone set.\n", run("timezone", "show"))

	first := run(timezoneArgs(map[string]string{"reason": "launch"})...)

	made := timeZones(t, store)
	require.Len(t, made, 1)
	assert.Equal(t, platform.TimeZoneRecord{ID: 1, Change: period.ZoneChange{Zone: "America/Denver"}, Reason: "launch", RecordedAt: made[0].RecordedAt,
		Actor: platform.SettingActor{Type: networkengine.ActorTypeAdmin, ID: testAdmin, Permission: "timezone.set", RequestID: made[0].Actor.RequestID}}, made[0])
	zones, err := store.Load(t.Context())
	require.NoError(t, err)
	today := zones.DateOf(made[0].RecordedAt)
	began := zones.Start(today)
	assert.Equal(t, "set the company's time zone to America/Denver\napplies to: all dates\n"+today.String()+" began at "+
		began.Format(time.RFC3339)+", which is "+began.UTC().Format(time.RFC3339)+"\n", first)
	assert.Contains(t, first, "T00:00:00-0")

	repeat := run(timezoneArgs(map[string]string{"admin-id": otherAdmin, "reason": "again"})...)
	assert.Contains(t, repeat, "time zone America/Denver is already the last recorded change\n")
	assert.Contains(t, repeat, "by admin "+testAdmin+" (unverified), reason \"launch\"\nNothing was saved.")
	assert.Equal(t, made, timeZones(t, store))

	assert.Equal(t, `set the company's time zone to Asia/Tokyo
applies from: 2126-03-01
2126-03-01 begins at 2126-03-01T00:00:00+09:00, which is 2126-02-28T15:00:00Z
The period that includes 2126-02-28 gets longer or shorter once, by any time difference between the zones.
`, run(timezoneArgs(map[string]string{"zone": "Asia/Tokyo", "from": "2126-03-01"})...))
	assert.Equal(t, `set the company's time zone to Europe/Paris
applies from: 2126-02-20
2126-02-20 begins at 2126-02-20T00:00:00+01:00, which is 2126-02-19T23:00:00Z
replaced before it applied: Asia/Tokyo from 2126-03-01
The period that includes 2126-02-19 gets longer or shorter once, by any time difference between the zones.
`, run(timezoneArgs(map[string]string{"zone": "Europe/Paris", "from": "2126-02-20", "admin-id": otherAdmin, "reason": "moved"})...))

	records := timeZones(t, store)
	require.Len(t, records, 3)
	at := func(i int) string { return records[i].RecordedAt.Format(time.RFC3339) }
	assert.Equal(t, `time zone changes: 3

change: 1
zone: America/Denver
applies to: all dates
recorded: `+at(0)+`, by admin `+testAdmin+` (unverified), reason "launch"

change: 2
zone: Asia/Tokyo
applies from: 2126-03-01
recorded: `+at(1)+`, by admin `+testAdmin+` (unverified), reason "`+testReason+`"
state: replaced by change 3 before it applied

change: 3
zone: Europe/Paris
applies from: 2126-02-20
recorded: `+at(2)+`, by admin `+otherAdmin+` (unverified), reason "moved"
`, run("timezone", "show"))
}

func TestTimezoneSet_SucceedsWhenItsOutputCannotBeWritten(t *testing.T) {
	store := newTimezoneEnv(t)
	root := newRootCmd()
	root.SetOut(closedOutput{})
	root.SetArgs(append(timezoneArgs(nil), "--db-url", pgContainer.DSN))

	require.NoError(t, root.Execute())

	assert.Len(t, timeZones(t, store), 1)
}

func TestTimezoneSet_ARefusalSavesNothing(t *testing.T) {
	store := newTimezoneEnv(t)
	refuse := func(set map[string]string, want string) {
		t.Helper()
		before := timeZones(t, store)
		stdout, _, err := runRoot(timezoneArgs(set)...)
		require.ErrorContains(t, err, want)
		assert.Equal(t, 1, exitCode(err))
		assert.Empty(t, stdout)
		assert.Equal(t, before, timeZones(t, store))
	}
	for _, name := range []string{"", "Local", "EST", "MST7MDT", "posix/America/Denver", "right/America/Denver", "America/Dever"} {
		refuse(map[string]string{"zone": name}, `--zone: time zone "`+name+`"`)
	}
	refuse(map[string]string{"from": "2126-03-01"}, "it has to apply to all dates, with no start date")
	_, stderr, err := runRoot(timezoneArgs(nil)...)
	require.NoError(t, err, stderr)
	refuse(map[string]string{"zone": "Asia/Tokyo"}, `the change to time zone "Asia/Tokyo" has no start date`)
	refuse(map[string]string{"zone": "Asia/Tokyo", "from": "2026-01-01"}, "a change on 2026-01-01 starts too soon")
}
