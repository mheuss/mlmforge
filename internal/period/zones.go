package period

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // zone data for a machine that has none
)

// noticeDays is how many days after today's UTC date a later change must start.
const noticeDays = 2

// ZoneChange is one recorded change of the company's time zone.
type ZoneChange struct {
	Zone string
	// From is the first date the zone applies to. It is zero on the first change,
	// which applies to all dates.
	From Date
}

// Zones is the history of the company's time zone. It turns a calendar date
// into the moment that date starts.
type Zones struct {
	changes []loadedChange
}

type loadedChange struct {
	from     Date
	location *time.Location
}

// NewZones returns the history that changes describe, in the order they were
// recorded.
func NewZones(changes []ZoneChange) (*Zones, error) {
	if len(changes) == 0 {
		return nil, errors.New("the time zone history is empty")
	}
	z := &Zones{}
	for i, c := range changes {
		switch {
		case i == 0 && !c.From.IsZero():
			return nil, fmt.Errorf("the first time zone, %q, starts on %s: it has to apply to all dates, with no start date", c.Zone, c.From)
		case i > 0 && c.From.IsZero():
			return nil, fmt.Errorf("the change to time zone %q has no start date", c.Zone)
		}
		location, err := loadZone(c.Zone)
		if err != nil {
			return nil, err
		}
		z.changes = append(z.changes, loadedChange{from: c.From, location: location})
	}
	return z, nil
}

// loadZone loads UTC or the zone of a place.
func loadZone(name string) (*time.Location, error) {
	// LoadLocation reads a name as a file path, so it can load America//Denver on
	// one machine and not on another.
	if name != "UTC" && (!strings.Contains(name, "/") || path.Clean(name) != name || strings.HasPrefix(name, "posix/") || strings.HasPrefix(name, "right/")) {
		return nil, fmt.Errorf("time zone %q is not UTC or an Area/Location name, such as America/Denver", name)
	}
	if strings.HasPrefix(name, "Etc/") {
		return nil, fmt.Errorf("time zone %q is under Etc/, where the sign of an offset is reversed: use UTC, or a place such as America/Phoenix", name)
	}
	location, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("time zone %q does not load (%w): use a name such as America/Denver", name, err)
	}
	return location, nil
}

// Add returns the history with c recorded after the other changes at now. It
// refuses a change that could move a start that has passed, and one whose first
// date would begin before the day before it.
func (z *Zones) Add(c ZoneChange, now time.Time) (*Zones, error) {
	if c.From.IsZero() {
		return nil, fmt.Errorf("the change to time zone %q has no start date: only the first time zone applies to all dates", c.Zone)
	}
	location, err := loadZone(c.Zone)
	if err != nil {
		return nil, err
	}
	today := utcDate(now)
	if earliest := today.AddDays(noticeDays); c.From.Compare(earliest) < 0 {
		return nil, fmt.Errorf("a change on %s starts too soon: today is %s in UTC, and the earliest start is %s", c.From, today, earliest)
	}
	dayBefore := c.From.AddDays(-1)
	if start, before := firstMoment(c.From, location), z.Start(dayBefore); start.Before(before) {
		return nil, fmt.Errorf("a change to %s on %s would start that date at %s, before %s starts at %s",
			c.Zone, c.From, start.UTC().Format(time.RFC3339), dayBefore, before.UTC().Format(time.RFC3339))
	}
	return &Zones{changes: append(slices.Clone(z.changes), loadedChange{from: c.From, location: location})}, nil
}

// Start returns the first moment of d, in the zone that applies on d. A date
// that the zone skipped starts when the next date does.
func (z *Zones) Start(d Date) time.Time {
	for _, c := range slices.Backward(z.changes) {
		if c.from.Compare(d) <= 0 {
			return firstMoment(d, c.location)
		}
	}
	return firstMoment(d, z.changes[0].location)
}

// DateOf returns the latest date that has started by t.
func (z *Zones) DateOf(t time.Time) Date {
	// No zone is two days ahead of UTC, so this date has not started.
	d := utcDate(t).AddDays(2)
	for z.Start(d).After(t) {
		d = d.AddDays(-1)
	}
	return d
}

// firstMoment returns the first moment of d in location. time.Date can return
// another moment when the clocks skip midnight.
func firstMoment(d Date, location *time.Location) time.Time {
	midnight := utcMidnight(d)
	// Walk the spans of time that share one offset, from before d starts anywhere.
	t := midnight.AddDate(0, 0, -1).In(location)
	for {
		_, offset := t.Zone()
		_, end := t.ZoneBounds()
		start := midnight.Add(-time.Duration(offset) * time.Second)
		if end.IsZero() || start.Before(end) {
			if start.Before(t) {
				return t
			}
			return start.In(location)
		}
		t = end
	}
}
