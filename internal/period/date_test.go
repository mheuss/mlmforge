package period

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// date returns a calendar date that the test knows is real.
func date(year int, month time.Month, day int) Date {
	return Date{year, month, day}
}

func TestParseDate(t *testing.T) {
	d, err := ParseDate("2028-02-29")
	require.NoError(t, err)
	assert.Equal(t, date(2028, time.February, 29), d)
	assert.Equal(t, "2028-02-29", d.String())
	assert.Equal(t, "0026-02-01", date(26, time.February, 1).String())

	for _, text := range []string{"", "2026-02-29", "2026-02-30", "2026-13-01", "2026-2-1", "26-02-01", "2026-02-01T00:00:00Z", " 2026-02-01"} {
		d, err := ParseDate(text)
		require.EqualError(t, err, fmt.Sprintf("%q is not a calendar date in the form YYYY-MM-DD", text))
		assert.True(t, d.IsZero(), text)
	}
}

func TestNewDate(t *testing.T) {
	d, err := NewDate(2028, time.February, 29)
	require.NoError(t, err)
	assert.Equal(t, date(2028, time.February, 29), d)

	for _, bad := range []Date{{2026, 2, 29}, {2026, 13, 1}, {2026, 0, 1}, {2026, 1, 0}, {}} {
		d, err := NewDate(bad.year, bad.month, bad.day)
		require.EqualError(t, err, bad.String()+" is not a calendar date")
		assert.True(t, d.IsZero())
	}
}

func TestDateCompareAndAddDays(t *testing.T) {
	ordered := []Date{{}, date(2025, 12, 31), date(2026, 1, 1), date(2026, 1, 2), date(2026, 2, 1), date(2027, 1, 1)}
	for i, a := range ordered {
		for j, b := range ordered {
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			assert.Equal(t, want, a.Compare(b), "%s against %s", a, b)
		}
		assert.Equal(t, i == 0, a.IsZero(), "%s", a)
	}
	assert.Equal(t, date(2028, 2, 29), date(2028, 3, 1).AddDays(-1))
	assert.Equal(t, date(2027, 1, 1), date(2026, 12, 30).AddDays(2))
}

func TestUTCDate(t *testing.T) {
	evening := time.Date(2026, 12, 31, 20, 0, 0, 0, time.FixedZone("", -7*60*60))

	assert.Equal(t, date(2027, 1, 1), utcDate(evening))
}
