package period

import (
	"cmp"
	"fmt"
	"time"
)

// Date is a calendar day with no clock time. The zero Date is not a real day.
type Date struct {
	year  int
	month time.Month
	day   int
}

// NewDate returns a date. It refuses a day that is not on the calendar.
func NewDate(year int, month time.Month, day int) (Date, error) {
	d := Date{year, month, day}
	if utcDate(utcMidnight(d)) != d {
		return Date{}, fmt.Errorf("%s is not a calendar date", d)
	}
	return d, nil
}

// ParseDate reads a date written as YYYY-MM-DD.
func ParseDate(text string) (Date, error) {
	t, err := time.Parse(time.DateOnly, text)
	if err != nil {
		return Date{}, fmt.Errorf("%q is not a calendar date in the form YYYY-MM-DD", text)
	}
	return utcDate(t), nil
}

// String returns d as YYYY-MM-DD.
func (d Date) String() string {
	return fmt.Sprintf("%04d-%02d-%02d", d.year, d.month, d.day)
}

// IsZero reports whether d is the zero Date.
func (d Date) IsZero() bool { return d == Date{} }

// Compare returns -1 when d is before other, 0 when they are equal and 1 when
// d is after it.
func (d Date) Compare(other Date) int {
	return cmp.Or(cmp.Compare(d.year, other.year), cmp.Compare(d.month, other.month), cmp.Compare(d.day, other.day))
}

// AddDays returns the date n days after d. n can be negative.
func (d Date) AddDays(n int) Date {
	return utcDate(utcMidnight(d).AddDate(0, 0, n))
}

// utcMidnight returns midnight UTC on d, for calendar arithmetic.
func utcMidnight(d Date) time.Time {
	return time.Date(d.year, d.month, d.day, 0, 0, 0, 0, time.UTC)
}

// utcDate returns the date that t falls on in UTC.
func utcDate(t time.Time) Date {
	year, month, day := t.UTC().Date()
	return Date{year, month, day}
}
