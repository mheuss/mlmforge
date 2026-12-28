package period

import (
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewSequence(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		length      string
		startDate   string
		wantErr     bool
		errContains string
	}{
		{
			name:      "valid month sequence",
			length:    "month",
			startDate: "2026-01-01",
		},
		{
			name:        "empty start date",
			length:      "month",
			startDate:   "",
			wantErr:     true,
			errContains: "start_date",
		},
		{
			name:        "malformed start date",
			length:      "month",
			startDate:   "2026-13-99",
			wantErr:     true,
			errContains: `invalid start_date: "2026-13-99" is not a calendar date`,
		},
		{
			name:      "unknown length",
			length:    "yearly",
			startDate: "2026-01-01",
			wantErr:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := NewSequence(tc.length, tc.startDate)
			if tc.wantErr {
				require.Error(t, err)
				if tc.errContains != "" {
					assert.Contains(t, err.Error(), tc.errContains)
				}
				return
			}
			require.NoError(t, err)
			assert.NotNil(t, got)
		})
	}
}

func TestParseLength(t *testing.T) {
	t.Parallel()

	cases := []struct {
		input   string
		want    Length
		wantErr bool
	}{
		{input: "week", want: Week},
		{input: "semi_month", want: SemiMonth},
		{input: "month", want: Month},
		{input: "quarter", want: Quarter},
		{input: "yearly", wantErr: true},
		{input: "", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.input, func(t *testing.T) {
			t.Parallel()
			got, err := ParseLength(tc.input)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestPeriodStart(t *testing.T) {
	t.Parallel()

	month := &Sequence{length: Month, anchor: date(2026, time.January, 1)}
	quarter := &Sequence{length: Quarter, anchor: date(2026, time.January, 1)}
	semiMonth := &Sequence{length: SemiMonth, anchor: date(2026, time.January, 1)}
	semiMonth2024 := &Sequence{length: SemiMonth, anchor: date(2024, time.January, 1)}
	// Anchor is a Wednesday; week buckets are 7-day blocks off this grid.
	week := &Sequence{length: Week, anchor: date(2026, time.January, 7)}

	cases := []struct {
		name string
		seq  *Sequence
		in   Date
		want Date
	}{
		// Month: calendar-aligned to the 1st.
		{name: "month mid", seq: month, in: date(2026, time.March, 15), want: date(2026, time.March, 1)},
		{name: "month on start", seq: month, in: date(2026, time.March, 1), want: date(2026, time.March, 1)},

		// Quarter: calendar-aligned to Jan/Apr/Jul/Oct 1st.
		{name: "quarter mid Q2", seq: quarter, in: date(2026, time.May, 20), want: date(2026, time.April, 1)},
		{name: "quarter on start Q1", seq: quarter, in: date(2026, time.January, 1), want: date(2026, time.January, 1)},
		{name: "quarter end of year", seq: quarter, in: date(2026, time.December, 31), want: date(2026, time.October, 1)},

		// SemiMonth: H1 is the 1st (days 1-15), H2 is the 16th (days 16-end).
		{name: "semimonth H1", seq: semiMonth, in: date(2026, time.February, 15), want: date(2026, time.February, 1)},
		{name: "semimonth H2 start", seq: semiMonth, in: date(2026, time.February, 16), want: date(2026, time.February, 16)},
		{name: "semimonth H2 non-leap end", seq: semiMonth, in: date(2026, time.February, 28), want: date(2026, time.February, 16)},
		{name: "semimonth H2 leap end", seq: semiMonth2024, in: date(2024, time.February, 29), want: date(2024, time.February, 16)},

		// Week: 7-day buckets off the anchor grid.
		{name: "week on anchor", seq: week, in: date(2026, time.January, 7), want: date(2026, time.January, 7)},
		{name: "week within first bucket", seq: week, in: date(2026, time.January, 13), want: date(2026, time.January, 7)},
		{name: "week next bucket start", seq: week, in: date(2026, time.January, 14), want: date(2026, time.January, 14)},
		{name: "week pre-anchor", seq: week, in: date(2026, time.January, 6), want: date(2025, time.December, 31)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tc.seq.periodStart(tc.in)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestAdvance(t *testing.T) {
	t.Parallel()

	month := &Sequence{length: Month, anchor: date(2026, time.January, 1)}
	quarter := &Sequence{length: Quarter, anchor: date(2026, time.January, 1)}
	semiMonth := &Sequence{length: SemiMonth, anchor: date(2026, time.January, 1)}
	// Anchor is a Wednesday; week buckets are 7-day blocks off this grid.
	week := &Sequence{length: Week, anchor: date(2026, time.January, 7)}

	cases := []struct {
		name  string
		seq   *Sequence
		start Date
		n     int
		want  Date
	}{
		// Month: step whole calendar months, including year rollover.
		{name: "month +1 across year", seq: month, start: date(2026, time.December, 1), n: 1, want: date(2027, time.January, 1)},
		{name: "month -1 across year", seq: month, start: date(2026, time.January, 1), n: -1, want: date(2025, time.December, 1)},

		// Quarter: step 3 months at a time.
		{name: "quarter +1 across year", seq: quarter, start: date(2026, time.October, 1), n: 1, want: date(2027, time.January, 1)},
		{name: "quarter -1 across year", seq: quarter, start: date(2026, time.January, 1), n: -1, want: date(2025, time.October, 1)},

		// SemiMonth: H1 (1st) and H2 (16th) alternate.
		{name: "semimonth H1 +1", seq: semiMonth, start: date(2026, time.May, 1), n: 1, want: date(2026, time.May, 16)},
		{name: "semimonth H2 +1 rolls month", seq: semiMonth, start: date(2026, time.May, 16), n: 1, want: date(2026, time.June, 1)},
		{name: "semimonth H1 +2 rolls month", seq: semiMonth, start: date(2026, time.May, 1), n: 2, want: date(2026, time.June, 1)},
		{name: "semimonth H1 -1 rolls month", seq: semiMonth, start: date(2026, time.May, 1), n: -1, want: date(2026, time.April, 16)},
		{name: "semimonth H2 -1", seq: semiMonth, start: date(2026, time.May, 16), n: -1, want: date(2026, time.May, 1)},
		// Negative N beyond one step exercises the modulo-correction branch (monthDelta--).
		{name: "semimonth H1 -3 rolls month", seq: semiMonth, start: date(2026, time.May, 1), n: -3, want: date(2026, time.March, 16)},
		{name: "semimonth H2 -3 rolls month", seq: semiMonth, start: date(2026, time.May, 16), n: -3, want: date(2026, time.April, 1)},

		// Week: 7-day steps off the anchor grid, including year rollover.
		{name: "week +1", seq: week, start: date(2026, time.January, 7), n: 1, want: date(2026, time.January, 14)},
		{name: "week -1 across year", seq: week, start: date(2026, time.January, 7), n: -1, want: date(2025, time.December, 31)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tc.seq.advance(tc.start, tc.n)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestLabel(t *testing.T) {
	t.Parallel()

	month := &Sequence{length: Month, anchor: date(2026, time.January, 1)}
	quarter := &Sequence{length: Quarter, anchor: date(2026, time.January, 1)}
	semiMonth := &Sequence{length: SemiMonth, anchor: date(2026, time.January, 1)}
	week := &Sequence{length: Week, anchor: date(2026, time.January, 7)}

	// Compute the expected ISO week label for 2026-01-07 using ISOWeek.
	wantISOYear, wantISOWeek := time.Date(2026, 1, 7, 0, 0, 0, 0, time.UTC).ISOWeek()

	cases := []struct {
		name string
		seq  *Sequence
		in   Date
		want string
	}{
		// Month
		{name: "month mid", seq: month, in: date(2026, time.May, 10), want: "2026-05"},

		// Quarter
		{name: "quarter Q2", seq: quarter, in: date(2026, time.May, 10), want: "2026-Q2"},
		{name: "quarter Q1", seq: quarter, in: date(2026, time.January, 1), want: "2026-Q1"},
		{name: "quarter Q4", seq: quarter, in: date(2026, time.December, 31), want: "2026-Q4"},

		// SemiMonth: H1 is days 1-15, H2 is days 16-end
		{name: "semimonth H1", seq: semiMonth, in: date(2026, time.May, 10), want: "2026-05-H1"},
		{name: "semimonth H2 at boundary", seq: semiMonth, in: date(2026, time.May, 16), want: "2026-05-H2"},
		{name: "semimonth H2 mid", seq: semiMonth, in: date(2026, time.May, 20), want: "2026-05-H2"},

		// Week: ISO week-year format
		{
			name: "week on anchor",
			seq:  week,
			in:   date(2026, time.January, 7),
			want: fmt.Sprintf("%04d-W%02d", wantISOYear, wantISOWeek),
		},
		// 2025-12-31 falls in the period starting 2025-12-31; that date's
		// ISOWeek() returns year 2026 (it is the Wednesday of 2026-W01).
		// A regression to start.Year() would produce "2025-W01" instead.
		{
			name: "week ISO year boundary",
			seq:  week,
			in:   date(2025, time.December, 31),
			want: "2026-W01",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tc.seq.Label(tc.in)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestLabelSortable(t *testing.T) {
	t.Parallel()

	// Helper: build n consecutive labels starting from the period containing start.
	labels := func(seq *Sequence, start Date, n int) []string {
		s := seq.periodStart(start)
		out := make([]string, n)
		for i := range out {
			out[i] = seq.Label(seq.advance(s, i))
		}
		return out
	}

	assertSorted := func(t *testing.T, got []string) {
		t.Helper()
		cp := make([]string, len(got))
		copy(cp, got)
		sort.Strings(cp)
		assert.Equal(t, got, cp, "labels are not lexicographically sortable in chronological order")
	}

	t.Run("month across year boundary", func(t *testing.T) {
		t.Parallel()
		seq := &Sequence{length: Month, anchor: date(2025, time.December, 1)}
		got := labels(seq, date(2025, time.December, 1), 14)
		assertSorted(t, got)
	})

	t.Run("week across year boundary", func(t *testing.T) {
		t.Parallel()
		seq := &Sequence{length: Week, anchor: date(2025, time.December, 29)}
		got := labels(seq, date(2025, time.December, 29), 8)
		assertSorted(t, got)
	})

	t.Run("quarter across year boundary", func(t *testing.T) {
		t.Parallel()
		seq := &Sequence{length: Quarter, anchor: date(2025, time.October, 1)}
		got := labels(seq, date(2025, time.October, 1), 6)
		assertSorted(t, got)
	})

	t.Run("semimonth across month and year boundary", func(t *testing.T) {
		t.Parallel()
		seq := &Sequence{length: SemiMonth, anchor: date(2025, time.December, 1)}
		got := labels(seq, date(2025, time.December, 1), 6)
		assertSorted(t, got)
	})
}

func TestPriorLabels(t *testing.T) {
	t.Parallel()

	month := &Sequence{length: Month, anchor: date(2026, time.January, 1)}

	t.Run("three prior months most-recent-first", func(t *testing.T) {
		t.Parallel()
		// June 10 is in 2026-06; prior 3 must be 2026-05, 2026-04, 2026-03 (never 2026-06).
		got := month.PriorLabels(date(2026, time.June, 10), 3)
		assert.Equal(t, []string{"2026-05", "2026-04", "2026-03"}, got)
	})

	t.Run("n=0 returns nil", func(t *testing.T) {
		t.Parallel()
		got := month.PriorLabels(date(2026, time.June, 10), 0)
		assert.Nil(t, got)
	})

	t.Run("n=-1 returns nil", func(t *testing.T) {
		t.Parallel()
		got := month.PriorLabels(date(2026, time.June, 10), -1)
		assert.Nil(t, got)
	})

	t.Run("year crossing", func(t *testing.T) {
		t.Parallel()
		// Jan 10 is in 2026-01; prior 2 must cross into 2025.
		got := month.PriorLabels(date(2026, time.January, 10), 2)
		assert.Equal(t, []string{"2025-12", "2025-11"}, got)
	})

	t.Run("pre-anchor periods produce labels", func(t *testing.T) {
		t.Parallel()
		// Anchor is 2026-06-01; June 10 is in 2026-06 (post-anchor).
		// Prior 3 periods are 2026-05, 2026-04, 2026-03 — all pre-anchor.
		// Labels must still be produced (they simply carry no history later).
		preAnchor := &Sequence{length: Month, anchor: date(2026, time.June, 1)}
		got := preAnchor.PriorLabels(date(2026, time.June, 10), 3)
		assert.Equal(t, []string{"2026-05", "2026-04", "2026-03"}, got)
	})
}

func TestPeriodStartsInRange(t *testing.T) {
	t.Parallel()

	month := &Sequence{length: Month, anchor: date(2026, time.January, 1)}

	t.Run("multi-period range ascending", func(t *testing.T) {
		t.Parallel()
		got := month.PeriodStartsInRange(
			date(2026, time.January, 10),
			date(2026, time.March, 20),
		)
		want := []Date{
			date(2026, time.January, 1),
			date(2026, time.February, 1),
			date(2026, time.March, 1),
		}
		assert.Equal(t, want, got)
	})

	t.Run("same period returns single start", func(t *testing.T) {
		t.Parallel()
		got := month.PeriodStartsInRange(
			date(2026, time.January, 5),
			date(2026, time.January, 25),
		)
		want := []Date{date(2026, time.January, 1)}
		assert.Equal(t, want, got)
	})

	t.Run("inverted range returns nil", func(t *testing.T) {
		t.Parallel()
		got := month.PeriodStartsInRange(
			date(2026, time.March, 1),
			date(2026, time.January, 1),
		)
		assert.Nil(t, got)
	})

	t.Run("inverted range within a single period returns nil", func(t *testing.T) {
		t.Parallel()
		// from and to fall in the same month, so both period starts collapse to
		// 2026-01-01. A period-start comparison would miss the inversion and
		// return one element. Civil-date order is what rejects it.
		got := month.PeriodStartsInRange(
			date(2026, time.January, 25),
			date(2026, time.January, 5),
		)
		assert.Nil(t, got)
	})
}

func TestBounds(t *testing.T) {
	t.Parallel()

	denver := zones(t, ZoneChange{Zone: "America/Denver"})
	cases := []struct {
		length     string
		d          Date
		start, end string
	}{
		{"week", date(2026, time.January, 14), "2026-01-08T07:00:00Z", "2026-01-15T07:00:00Z"},
		{"semi_month", date(2026, time.February, 15), "2026-02-01T07:00:00Z", "2026-02-16T07:00:00Z"},
		{"semi_month", date(2026, time.February, 16), "2026-02-16T07:00:00Z", "2026-03-01T07:00:00Z"},
		{"month", date(2026, time.December, 31), "2026-12-01T07:00:00Z", "2027-01-01T07:00:00Z"},
		// The clocks go forward on 2026-03-08 and back on 2026-11-01.
		{"month", date(2026, time.March, 8), "2026-03-01T07:00:00Z", "2026-04-01T06:00:00Z"},
		{"month", date(2026, time.November, 1), "2026-11-01T06:00:00Z", "2026-12-01T07:00:00Z"},
		{"quarter", date(2026, time.November, 5), "2026-10-01T06:00:00Z", "2027-01-01T07:00:00Z"},
	}
	for _, tc := range cases {
		t.Run(tc.length+" "+tc.d.String(), func(t *testing.T) {
			t.Parallel()
			s, err := NewSequence(tc.length, "2026-01-01")
			require.NoError(t, err)

			start, end := s.Bounds(tc.d, denver)

			assert.Equal(t, tc.start, utcText(start))
			assert.Equal(t, tc.end, utcText(end))
			assert.Equal(t, s.Label(tc.d), s.Label(denver.DateOf(start)))
			assert.Equal(t, s.Label(tc.d), s.Label(denver.DateOf(end.Add(-time.Nanosecond))))
			assert.NotEqual(t, s.Label(tc.d), s.Label(denver.DateOf(end)))
		})
	}
	s, err := NewSequence("month", "2026-01-01")
	require.NoError(t, err)
	assert.Panics(t, func() { s.Bounds(date(2026, time.January, 1), nil) }, "with no zones")
}

func TestIsBeforeStart(t *testing.T) {
	t.Parallel()

	month := &Sequence{length: Month, anchor: date(2026, time.March, 1)}

	t.Run("date before anchor period returns true", func(t *testing.T) {
		t.Parallel()
		assert.True(t, month.IsBeforeStart(date(2026, time.February, 15)))
	})

	t.Run("date after anchor period returns false", func(t *testing.T) {
		t.Parallel()
		assert.False(t, month.IsBeforeStart(date(2026, time.March, 10)))
	})

	t.Run("date within anchor period returns false", func(t *testing.T) {
		t.Parallel()
		assert.False(t, month.IsBeforeStart(date(2026, time.March, 1)))
	})

	t.Run("a plan that starts part-way through a period has that whole period", func(t *testing.T) {
		t.Parallel()
		plan := &Sequence{length: Month, anchor: date(2026, time.March, 10)}
		assert.True(t, plan.IsBeforeStart(date(2026, time.February, 28)))
		assert.False(t, plan.IsBeforeStart(date(2026, time.March, 5)))
		assert.False(t, plan.IsBeforeStart(date(2026, time.March, 20)))
	})
}
