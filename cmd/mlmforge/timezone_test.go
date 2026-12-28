package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/period"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/mlmforge/mlmforge/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// timezoneArgs returns a complete timezone set command line, with each flag
// that set names changed.
func timezoneArgs(set map[string]string) []string {
	flags := map[string]string{"zone": "America/Denver", "admin-id": testAdmin, "reason": testReason}
	for name, value := range set {
		flags[name] = value
	}
	args := []string{"timezone", "set"}
	for name, value := range flags {
		args = append(args, "--"+name, value)
	}
	return args
}

func TestTimezoneCommands_ARefusedConnStringPrintsNoPassword(t *testing.T) {
	ran := 0
	for _, args := range [][]string{timezoneArgs(nil), {"timezone", "show"}} {
		for _, tc := range testutil.ConnStringCases() {
			if tc.PgxStage == "" || tc.ResolveStage != "" {
				continue
			}
			ran++
			t.Run(args[1]+"/"+tc.Name, func(t *testing.T) {
				testutil.IsolatePgxEnv(t)
				want := "open database pool: " + testutil.RefusalText(t, "pgx", tc.PgxStage)

				stdout, stderr, err := executeRootCaptured(append(slices.Clone(args), "--db-url", tc.ConnString)...)

				requireRefusalPrinted(t, tc, want, stdout, stderr, err)
			})
		}
	}
	assert.Positive(t, ran, "connection strings tried")
}

func TestTimezoneSet_RefusesABadRequestBeforeTheDatabase(t *testing.T) {
	for name, tc := range map[string]struct {
		set  map[string]string
		want string
	}{
		"a blank zone":             {map[string]string{"zone": ""}, `--zone: time zone "" is not UTC or an Area/Location name, such as America/Denver`},
		"a zone that is no place":  {map[string]string{"zone": "EST"}, `--zone: time zone "EST" is not UTC or an Area/Location name, such as America/Denver`},
		"an unknown zone":          {map[string]string{"zone": "America/Dever"}, `--zone: time zone "America/Dever" does not load (unknown time zone America/Dever): use a name such as America/Denver`},
		"a blank date":             {map[string]string{"from": ""}, `--from "" is not a calendar date in the form YYYY-MM-DD`},
		"a date off the calendar":  {map[string]string{"from": "2027-02-30"}, `--from "2027-02-30" is not a calendar date in the form YYYY-MM-DD`},
		"a blank reason":           {map[string]string{"reason": " "}, `--reason " " is blank`},
		"an admin that is no UUID": {map[string]string{"admin-id": "mike"}, `--admin-id "mike" is not a UUID`},
		"an admin ID of all zeros": {map[string]string{"admin-id": uuid.Nil.String()}, `--admin-id "` + uuid.Nil.String() + `" is all zeros`},
	} {
		t.Run(name, func(t *testing.T) {
			stdout, _, err := executeRootCaptured(append(timezoneArgs(tc.set), "--db-url", "postgres://x")...)

			require.EqualError(t, err, tc.want)
			assert.Equal(t, 1, exitCode(err))
			assert.Empty(t, stdout)
		})
	}
	_, _, err := executeRootCaptured("timezone", "set", "--db-url", "postgres://x")
	require.EqualError(t, err, `required flag(s) "admin-id", "reason", "zone" not set`)
}

func TestTimeZoneSetText_SaysWhetherTheDateHasBegun(t *testing.T) {
	date, err := period.ParseDate("2027-03-01")
	require.NoError(t, err)
	change := period.ZoneChange{Zone: "Asia/Tokyo", From: date}
	zones, err := period.NewZones([]period.ZoneChange{{Zone: "America/Denver"}, change})
	require.NoError(t, err)
	start := zones.Start(date)
	for checkedAt, want := range map[time.Time]string{
		start.Add(-time.Microsecond): "2027-03-01 begins at 2027-03-01T00:00:00+09:00",
		start:                        "2027-03-01 began at 2027-03-01T00:00:00+09:00",
	} {
		text := timeZoneSetText(platform.TimeZoneResult{Record: platform.TimeZoneRecord{Change: change}, Zones: zones, CheckedAt: checkedAt})

		assert.Contains(t, text, want, "checked at %s", checkedAt)
	}
}

func TestTimeZoneText_ALineBreakInARecordAddsNoLine(t *testing.T) {
	record := platform.TimeZoneRecord{ID: 1, Change: period.ZoneChange{Zone: "UTC\nstate: zone"}, Reason: "launch\nstate: reason"}
	zones, err := period.NewZones([]period.ZoneChange{{Zone: "UTC"}})
	require.NoError(t, err)
	var shown strings.Builder
	require.NoError(t, printTimeZones(&shown, []platform.TimeZoneRecord{record}))
	record.Change.Zone = "UTC"
	replaced := platform.TimeZoneRecord{Change: period.ZoneChange{Zone: "UTC\nstate: replaced"}}

	set := timeZoneSetText(platform.TimeZoneResult{Record: record, Replaced: []platform.TimeZoneRecord{replaced}, Zones: zones})

	for _, text := range []string{shown.String(), set} {
		assert.NotContains(t, text, "\nstate:")
		assert.Contains(t, text, `reason "launch\nstate: reason"`)
	}
	assert.Contains(t, shown.String(), `zone: "UTC\nstate: zone"`)
	assert.Contains(t, set, `replaced before it applied: "UTC\nstate: replaced"`)
}

func TestTimezoneSetHelp_StatesTheLimits(t *testing.T) {
	stdout, _, err := executeRootCaptured("timezone", "set", "--help")
	require.NoError(t, err)

	for _, limit := range []string{
		"The first zone applies to all dates, so check it as soon as it is set.",
		"A later change applies only from its own date, which is at least two days ahead.",
		"A date that has already started keeps the zone it had, even if no pay run has used it.",
		"The period that is running when the zone changes gets longer or shorter once, by the time difference.",
		"One installation serves one company, and it has one time zone.",
		"Rolling back migration 000024 deletes the history, and past periods can then move.",
		"To cancel it, set the zone that applies on the day before that change, from the date of that change.",
		"A new change also replaces every other pending change that starts on or after its date.",
		"A replaced change stays replaced. Set it again if you still need it.",
	} {
		assert.Contains(t, stdout, limit)
	}
}
