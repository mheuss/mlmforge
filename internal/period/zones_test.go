package period

import (
	"go/build"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// zones returns the history that changes describe.
func zones(t *testing.T, changes ...ZoneChange) *Zones {
	t.Helper()
	z, err := NewZones(changes)
	require.NoError(t, err)
	return z
}

// moment returns the time that text gives in RFC 3339.
func moment(t *testing.T, text string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, text)
	require.NoError(t, err)
	return at
}

// utcText returns t in UTC, as RFC 3339.
func utcText(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func TestZones_TheStartOfADateIsItsFirstMoment(t *testing.T) {
	for name, tc := range map[string]struct {
		zone, start string
		date        Date
		// before is the date one second before start.
		before Date
	}{
		"an ordinary date":                    {"America/Denver", "2026-12-31T07:00:00Z", date(2026, 12, 31), date(2026, 12, 30)},
		"UTC":                                 {"UTC", "2026-12-31T00:00:00Z", date(2026, 12, 31), date(2026, 12, 30)},
		"clocks go forward that night":        {"America/Denver", "2026-03-08T07:00:00Z", date(2026, 3, 8), date(2026, 3, 7)},
		"the date after it":                   {"America/Denver", "2026-03-09T06:00:00Z", date(2026, 3, 9), date(2026, 3, 8)},
		"a skipped midnight":                  {"America/Santiago", "2026-09-06T04:00:00Z", date(2026, 9, 6), date(2026, 9, 5)},
		"another skipped midnight":            {"America/Havana", "2026-03-08T05:00:00Z", date(2026, 3, 8), date(2026, 3, 7)},
		"a repeated midnight":                 {"America/Havana", "2025-11-02T04:00:00Z", date(2025, 11, 2), date(2025, 11, 1)},
		"the hour before midnight runs twice": {"America/Santiago", "2026-04-05T04:00:00Z", date(2026, 4, 5), date(2026, 4, 4)},
		"the date after a skipped date":       {"Pacific/Apia", "2011-12-30T10:00:00Z", date(2011, 12, 31), date(2011, 12, 29)},
		"far ahead of UTC":                    {"Pacific/Kiritimati", "2026-06-30T10:00:00Z", date(2026, 7, 1), date(2026, 6, 30)},
		"far behind UTC":                      {"Pacific/Pago_Pago", "2026-07-01T11:00:00Z", date(2026, 7, 1), date(2026, 6, 30)},
	} {
		t.Run(name, func(t *testing.T) {
			z := zones(t, ZoneChange{Zone: tc.zone})

			start := z.Start(tc.date)

			assert.Equal(t, tc.start, utcText(start))
			assert.Equal(t, tc.zone, start.Location().String())
			assert.Equal(t, tc.date, z.DateOf(start), "the date at the start")
			assert.Equal(t, tc.before, z.DateOf(start.Add(-time.Second)), "the date one second before")
		})
	}
	havana := zones(t, ZoneChange{Zone: "America/Havana"})
	repeated := date(2025, 11, 2)
	second := havana.Start(repeated).Add(time.Hour)
	assert.Equal(t, "2025-11-02 00:00:00", second.Format(time.DateTime), "midnight happens again an hour later")
	assert.Equal(t, repeated, havana.DateOf(second), "the date at the second midnight")
	assert.Equal(t, repeated, havana.DateOf(second.Add(-time.Second)), "the date before the second midnight")
	apia := zones(t, ZoneChange{Zone: "Pacific/Apia"})
	assert.Equal(t, apia.Start(date(2011, 12, 31)), apia.Start(date(2011, 12, 30)), "a skipped date starts with the next one")
}

func TestZones_TheLastRecordedChangeThatCoversADateApplies(t *testing.T) {
	z := zones(t, ZoneChange{Zone: "America/Denver"}, ZoneChange{"Asia/Tokyo", date(2027, 3, 1)}, ZoneChange{"Europe/Paris", date(2027, 2, 20)})

	for d, zone := range map[Date]string{
		date(2020, 1, 1): "America/Denver", date(2027, 2, 19): "America/Denver", date(2027, 2, 20): "Europe/Paris",
		date(2027, 3, 1): "Europe/Paris", date(2030, 1, 1): "Europe/Paris",
	} {
		assert.Equal(t, zone, z.Start(d).Location().String(), "%s", d)
	}
}

func TestNewZones_RefusesAHistoryItCannotUse(t *testing.T) {
	first := ZoneChange{Zone: "America/Denver"}
	for want, changes := range map[string][]ZoneChange{
		"the time zone history is empty": nil,
		`the first time zone, "America/Denver", starts on 2026-01-01: it has to apply to all dates, with no start date`: {{"America/Denver", date(2026, 1, 1)}},
		`the change to time zone "Asia/Tokyo" has no start date`:                                                        {first, {Zone: "Asia/Tokyo"}},
		`time zone "EST" is not UTC or an Area/Location name, such as America/Denver`:                                   {first, {"EST", date(2026, 1, 1)}},
	} {
		_, err := NewZones(changes)
		require.EqualError(t, err, want)
	}
}

func TestZones_RefuseANameThatIsNotAPlace(t *testing.T) {
	z := zones(t, ZoneChange{Zone: "UTC"})
	now := moment(t, "2026-12-28T12:00:00Z")
	for problem, names := range map[string][]string{
		"is not UTC or an Area/Location name, such as America/Denver": {"", "Local", "EST", "MST7MDT", "GMT+7", "utc", "posixrules", "America",
			"posix/America/Denver", "right/America/Denver", "./EST", "America//Denver", "America/./Denver", "America/"},
		"is under Etc/, where the sign of an offset is reversed: use UTC, or a place such as America/Phoenix": {"Etc/GMT+7", "Etc/UTC"},
		"does not load": {"America/Dever", "/America/Denver", "../America/Denver", "America/Denver "},
	} {
		for _, name := range names {
			want := `time zone "` + name + `" ` + problem
			_, err := NewZones([]ZoneChange{{Zone: name}})
			require.ErrorContains(t, err, want)
			assert.ErrorContains(t, err, "such as America/")
			_, err = z.Add(ZoneChange{name, date(2027, 6, 1)}, now)
			require.ErrorContains(t, err, want)
		}
	}
}

func TestZones_TakeUTCAndAPlaceWithAFixedOffset(t *testing.T) {
	for _, name := range []string{"UTC", "America/Phoenix"} {
		assert.Equal(t, name, zones(t, ZoneChange{Zone: name}).Start(date(2026, 7, 1)).Location().String())
	}
}

func TestZonesAdd_NeedsTwoDaysNoticeInUTC(t *testing.T) {
	z := zones(t, ZoneChange{Zone: "America/Denver"})
	// 2026-12-28 in UTC, and still 2026-12-27 in Denver.
	now := moment(t, "2026-12-28T00:00:00Z")

	_, err := z.Add(ZoneChange{"Europe/Paris", date(2026, 12, 29)}, now)
	require.EqualError(t, err, "a change on 2026-12-29 starts too soon: today is 2026-12-28 in UTC, and the earliest start is 2026-12-30")
	_, err = z.Add(ZoneChange{"Europe/Paris", date(2026, 12, 29)}, now.Add(-time.Nanosecond))
	require.NoError(t, err)
	_, err = z.Add(ZoneChange{Zone: "Europe/Paris"}, now)
	require.EqualError(t, err, `the change to time zone "Europe/Paris" has no start date: only the first time zone applies to all dates`)
}

func TestZonesAdd_ReplacesAPendingChangeWhileItIsTwoDaysAway(t *testing.T) {
	pending := date(2027, 3, 10)
	z := zones(t, ZoneChange{Zone: "America/Denver"}, ZoneChange{"Asia/Tokyo", pending})
	cancel := ZoneChange{"America/Denver", pending}

	_, err := z.Add(cancel, moment(t, "2027-03-09T00:00:00Z"))
	require.ErrorContains(t, err, "starts too soon")
	cancelled, err := z.Add(cancel, moment(t, "2027-03-08T23:59:59Z"))
	require.NoError(t, err)

	assert.Equal(t, "America/Denver", cancelled.Start(pending).Location().String())
	assert.Equal(t, "Asia/Tokyo", z.Start(pending).Location().String(), "the history that Add was called on")
}

func TestZonesAdd_RefusesADateThatWouldBeginBeforeTheDayBeforeIt(t *testing.T) {
	now, d := moment(t, "2026-12-28T12:00:00Z"), date(2027, 1, 10)

	_, err := zones(t, ZoneChange{Zone: "Pacific/Pago_Pago"}).Add(ZoneChange{"Pacific/Kiritimati", d}, now)
	require.EqualError(t, err, "a change to Pacific/Kiritimati on 2027-01-10 would start that date at 2027-01-09T10:00:00Z, before 2027-01-09 starts at 2027-01-09T11:00:00Z")

	for from, to := range map[string]string{"Pacific/Kiritimati": "Pacific/Pago_Pago", "Pacific/Pago_Pago": "Pacific/Tongatapu"} {
		_, err := zones(t, ZoneChange{Zone: from}).Add(ZoneChange{to, d}, now)
		require.NoError(t, err, "%s to %s", from, to)
	}

	t.Run("a pending change counts", func(t *testing.T) {
		z := zones(t, ZoneChange{Zone: "Asia/Tokyo"}, ZoneChange{"Pacific/Pago_Pago", date(2027, 1, 5)})
		_, err := z.Add(ZoneChange{"Pacific/Kiritimati", d}, now)
		require.ErrorContains(t, err, "before 2027-01-09 starts at 2027-01-09T11:00:00Z")
	})
}

func TestZonesAdd_LeavesAnEarlierResultAlone(t *testing.T) {
	now, d := moment(t, "2026-12-28T12:00:00Z"), date(2027, 6, 1)
	z := zones(t, ZoneChange{Zone: "UTC"}, ZoneChange{"America/Denver", date(2027, 2, 1)}, ZoneChange{"UTC", date(2027, 3, 1)})
	paris, err := z.Add(ZoneChange{"Europe/Paris", d}, now)
	require.NoError(t, err)

	_, err = z.Add(ZoneChange{"Asia/Tokyo", d}, now)
	require.NoError(t, err)

	assert.Equal(t, "Europe/Paris", paris.Start(d).Location().String())
}

func TestThePackageCarriesZoneData(t *testing.T) {
	pkg, err := build.ImportDir(".", 0)
	require.NoError(t, err)

	assert.Contains(t, pkg.Imports, "time/tzdata")
}
