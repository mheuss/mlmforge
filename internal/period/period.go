// Package period turns a compensation plan's PeriodConfig into ordered,
// lexicographically sortable period_id labels, and into the moments a period
// starts and ends in the company's time zone. It reads no clock.
package period

import (
	"fmt"
	"time"
)

// Length is a commission period cadence. Mirrors the config "length" strings.
type Length int

const (
	Week Length = iota
	SemiMonth
	Month
	Quarter
)

// Sequence derives period_ids for one plan. anchor is the plan start_date.
type Sequence struct {
	length Length
	anchor Date
}

// NewSequence parses a plan's raw period config. startDate must be "2006-01-02".
// A missing or invalid start date is an error (design BR6).
func NewSequence(length, startDate string) (*Sequence, error) {
	l, err := ParseLength(length)
	if err != nil {
		return nil, err
	}
	if startDate == "" {
		return nil, fmt.Errorf("period: start_date is required")
	}
	anchor, err := ParseDate(startDate)
	if err != nil {
		return nil, fmt.Errorf("period: invalid start_date: %w", err)
	}
	return &Sequence{length: l, anchor: anchor}, nil
}

// monthStart returns the first day of a month. A month past December is in a
// later year, and one before January is in an earlier year.
func monthStart(year int, month time.Month) Date {
	return utcDate(time.Date(year, month, 1, 0, 0, 0, 0, time.UTC))
}

// periodStart returns the first date of the period containing d.
func (s *Sequence) periodStart(d Date) Date {
	switch s.length {
	case Month:
		return Date{d.year, d.month, 1}
	case Quarter:
		return Date{d.year, (d.month-1)/3*3 + 1, 1} // month 1, 4, 7, or 10
	case SemiMonth:
		if d.day <= 15 {
			return Date{d.year, d.month, 1}
		}
		return Date{d.year, d.month, 16}
	case Week:
		const secondsPerDay = 24 * 60 * 60
		days := int((utcMidnight(d).Unix() - utcMidnight(s.anchor).Unix()) / secondsPerDay)
		bucket := days / 7
		if days < 0 && days%7 != 0 {
			bucket-- // floor toward negative infinity for pre-anchor dates
		}
		return s.anchor.AddDays(bucket * 7)
	}
	return d // unreachable: Length is validated in NewSequence
}

// advance returns the start of the period n steps from start (n may be < 0).
// start MUST be a period start (as returned by periodStart).
func (s *Sequence) advance(start Date, n int) Date {
	switch s.length {
	case Month:
		return monthStart(start.year, start.month+time.Month(n))
	case Quarter:
		return monthStart(start.year, start.month+time.Month(3*n))
	case SemiMonth:
		half := 0
		if start.day == 16 {
			half = 1
		}
		total := half + n
		monthDelta := total / 2
		newHalf := total % 2
		if newHalf < 0 { // normalize Go's truncated modulo for negative n
			newHalf += 2
			monthDelta--
		}
		first := monthStart(start.year, start.month+time.Month(monthDelta))
		if newHalf == 1 {
			return Date{first.year, first.month, 16}
		}
		return first
	case Week:
		return start.AddDays(7 * n)
	}
	return start // unreachable
}

// Label returns the period_id for the period containing d. Length-specific,
// zero-padded, lexicographically sortable. Output-only: never parsed back.
func (s *Sequence) Label(d Date) string {
	start := s.periodStart(d)
	switch s.length {
	case Month:
		return fmt.Sprintf("%04d-%02d", start.year, start.month)
	case Quarter:
		return fmt.Sprintf("%04d-Q%d", start.year, (start.month-1)/3+1)
	case SemiMonth:
		half := 1
		if start.day == 16 {
			half = 2
		}
		return fmt.Sprintf("%04d-%02d-H%d", start.year, start.month, half)
	case Week:
		isoYear, isoWeek := utcMidnight(start).ISOWeek()
		return fmt.Sprintf("%04d-W%02d", isoYear, isoWeek)
	}
	return "" // unreachable
}

// PriorLabels returns the labels of the n periods immediately before the period
// containing d, most-recent-first (DESC). Returns nil when n <= 0. Pure date math:
// labels for periods before the anchor are produced normally.
func (s *Sequence) PriorLabels(d Date, n int) []string {
	if n <= 0 {
		return nil
	}
	start := s.periodStart(d)
	labels := make([]string, 0, n)
	for i := 1; i <= n; i++ {
		labels = append(labels, s.Label(s.advance(start, -i)))
	}
	return labels
}

// PeriodStartsInRange returns the start of each period from the one containing
// from to the one containing to, inclusive, ascending. Returns nil when from is
// after to, so an inverted range within a single period is nil too (not a
// one-element slice).
func (s *Sequence) PeriodStartsInRange(from, to Date) []Date {
	// Compare the dates, not their period starts. Those are equal for an inverted
	// range within one period.
	if from.Compare(to) > 0 {
		return nil
	}
	end := s.periodStart(to)
	var starts []Date
	for cur := s.periodStart(from); cur.Compare(end) <= 0; cur = s.advance(cur, 1) {
		starts = append(starts, cur)
	}
	return starts
}

// Bounds returns the moment the period that holds d starts, and the moment the
// next period starts. The period does not hold end.
func (s *Sequence) Bounds(d Date, z *Zones) (start, end time.Time) {
	first := s.periodStart(d)
	return z.Start(first), z.Start(s.advance(first, 1))
}

// IsBeforeStart reports whether d's period falls before the plan's start period.
func (s *Sequence) IsBeforeStart(d Date) bool {
	return s.periodStart(d).Compare(s.periodStart(s.anchor)) < 0
}

// ParseLength maps a config length string to a Length.
func ParseLength(s string) (Length, error) {
	switch s {
	case "week":
		return Week, nil
	case "semi_month":
		return SemiMonth, nil
	case "month":
		return Month, nil
	case "quarter":
		return Quarter, nil
	default:
		return 0, fmt.Errorf("period: unknown length %q", s)
	}
}
