package networkengine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// SponsorLine is a person's place in a sponsor tree.
type SponsorLine struct {
	InTree    bool
	SponsorID string   // the sponsor the line starts at, or "" when there is none
	Above     []string // the people above them who are in the tree, nearest first
}

// SponsorLines gives people's sponsor lines for one change.
type SponsorLines interface {
	// JoinerLine returns the line of a person who is joining. It starts at the sponsor the tree holds.
	// It is an error for a person whose line LinesOf gave from their recorded sponsor. The ID must be canonical.
	JoinerLine(ctx context.Context, person string) (SponsorLine, error)
	// LinesOf returns each person's line, in the order given. A line starts at the recorded sponsor.
	// Anyone with no recorded entry is an error, unless JoinerLine gave their line first. IDs must be canonical.
	LinesOf(ctx context.Context, people ...string) ([]SponsorLine, error)
	// Close ends the reads. A read after it is an error.
	Close(ctx context.Context)
	// MissingSponsors returns the people whose line starts at a sponsor the tree
	// never held. A rejected placement does not count. It can be called after Close.
	MissingSponsors() []MissingSponsor
}

// MissingSponsor is a person whose line starts at a sponsor the tree never held.
type MissingSponsor struct {
	UserID    string
	SponsorID string
}

var errSponsorLinesClosed = errors.New("the lines are closed")

// RecordedSponsors returns the sponsor recorded for each of people when they joined, or "" for none.
// It leaves out anyone who is not in the board plan. IDs are canonical.
type RecordedSponsors func(ctx context.Context, people []string) (map[string]string, error)

// sponsorRow is what a sponsor tree records about one person.
type sponsorRow struct {
	userID    string
	sponsorID string // "" for the root, and when none is recorded
	inTree    bool
}

// sponsorRows reads a sponsor tree as it stood at the first read.
type sponsorRows interface {
	// readUp returns the rows of people, and of everyone on the climb above them. The climb stops at
	// anyone in known, whose rows it leaves out. Someone the tree never held has no row.
	readUp(ctx context.Context, people, known []string) ([]sponsorRow, error)
	close(ctx context.Context)
}

// cachedSponsorLines is a SponsorLines that reads each person once.
type cachedSponsorLines struct {
	source   sponsorRows
	recorded RecordedSponsors
	starts   map[string]string // the sponsor each person's line starts at
	joiners  map[string]bool   // the people whose start came from the tree
	rows     map[string]sponsorRow
	outside  map[string]bool // the people read who are not in the tree
	closed   bool
	absent   map[string]bool // the people the tree has no row for
	missing  []MissingSponsor
}

func newCachedSponsorLines(source sponsorRows, recorded RecordedSponsors) *cachedSponsorLines {
	return &cachedSponsorLines{source: source, recorded: recorded, starts: map[string]string{}, joiners: map[string]bool{}, rows: map[string]sponsorRow{}, outside: map[string]bool{}, absent: map[string]bool{}}
}

func (c *cachedSponsorLines) JoinerLine(ctx context.Context, person string) (SponsorLine, error) {
	if c.closed {
		return SponsorLine{}, fmt.Errorf("read sponsor lines: %w", errSponsorLinesClosed)
	}
	if _, started := c.starts[person]; started && !c.joiners[person] {
		return SponsorLine{}, fmt.Errorf("read sponsor lines: person %s already has a line from their recorded sponsor", person)
	}
	if err := c.readRows(ctx, []string{person}); err != nil {
		return SponsorLine{}, fmt.Errorf("read sponsor lines: %w", err)
	}
	c.start(person, c.rows[person].sponsorID)
	c.joiners[person] = true
	return c.line(person)
}

func (c *cachedSponsorLines) LinesOf(ctx context.Context, people ...string) ([]SponsorLine, error) {
	if c.closed {
		return nil, fmt.Errorf("read sponsor lines: %w", errSponsorLinesClosed)
	}
	if err := c.readSeated(ctx, people); err != nil {
		return nil, fmt.Errorf("read sponsor lines: %w", err)
	}
	lines := make([]SponsorLine, 0, len(people))
	for _, person := range people {
		line, err := c.line(person)
		if err != nil {
			return nil, err
		}
		lines = append(lines, line)
	}
	return lines, nil
}

func (c *cachedSponsorLines) line(person string) (SponsorLine, error) {
	above, err := c.above(person)
	if err != nil {
		return SponsorLine{}, err
	}
	return SponsorLine{InTree: c.rows[person].inTree, SponsorID: c.starts[person], Above: above}, nil
}

func (c *cachedSponsorLines) Close(ctx context.Context) {
	c.closed = true
	c.source.close(ctx)
}

// readSeated finds where each line starts, and reads whoever is on it and has not been read.
func (c *cachedSponsorLines) readSeated(ctx context.Context, people []string) error {
	var starting []string
	for _, person := range people {
		if _, known := c.starts[person]; !known && !slices.Contains(starting, person) {
			starting = append(starting, person)
		}
	}
	if len(starting) == 0 {
		return nil
	}
	recorded, err := c.recorded(ctx, starting)
	if err != nil {
		return err
	}
	ids := slices.Clone(starting)
	for _, person := range starting {
		sponsor, found := recorded[person]
		if !found {
			return fmt.Errorf("person %s has no recorded sponsor entry", person)
		}
		if sponsor != "" {
			ids = append(ids, sponsor)
		}
	}
	if err := c.readRows(ctx, ids); err != nil {
		return err
	}
	for _, person := range starting {
		c.start(person, recorded[person])
	}
	return nil
}

// readRows reads the rows of people, and of everyone above them, that have not been read.
func (c *cachedSponsorLines) readRows(ctx context.Context, people []string) error {
	var missing []string
	for _, person := range people {
		if _, known := c.rows[person]; !known && !slices.Contains(missing, person) {
			missing = append(missing, person)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	rows, err := c.source.readUp(ctx, missing, slices.Collect(maps.Keys(c.rows)))
	if err != nil {
		return err
	}
	for _, row := range rows {
		c.keep(row)
	}
	for _, person := range missing {
		c.keepAbsent(person)
	}
	for _, row := range rows {
		if row.sponsorID != "" {
			c.keepAbsent(row.sponsorID)
		}
	}
	return nil
}

func (c *cachedSponsorLines) keep(row sponsorRow) {
	c.rows[row.userID] = row
	if !row.inTree {
		c.outside[row.userID] = true
	}
}

func (c *cachedSponsorLines) MissingSponsors() []MissingSponsor {
	return slices.Clone(c.missing)
}

// start begins person's line at sponsor. The first time, it notes a sponsor the tree has no row for.
func (c *cachedSponsorLines) start(person, sponsor string) {
	if _, started := c.starts[person]; !started && c.absent[sponsor] {
		c.missing = append(c.missing, MissingSponsor{UserID: person, SponsorID: sponsor})
	}
	c.starts[person] = sponsor
}

// keepAbsent records that the tree has no row for person, unless one was read.
func (c *cachedSponsorLines) keepAbsent(person string) {
	if _, known := c.rows[person]; !known {
		c.absent[person] = true
		c.keep(sponsorRow{userID: person})
	}
}

// above climbs from the start of person's line to the top of the tree. It leaves out person and
// everyone who is not in the tree.
func (c *cachedSponsorLines) above(person string) ([]string, error) {
	sponsorOf := func(id string) (string, bool) {
		row, found := c.rows[id]
		return row.sponsorID, found
	}
	var above []string
	seen := map[string]bool{}
	for from, first := "the start", c.starts[person]; ; {
		next, _, err := nearestSurvivor(from, first, c.outside, sponsorOf)
		if err != nil {
			return nil, fmt.Errorf("the sponsor line of %s: %w", person, err)
		}
		if next == "" {
			return above, nil
		}
		if seen[next] {
			return nil, fmt.Errorf("the sponsor line of %s reaches %s twice", person, next)
		}
		seen[next] = true
		// The recorded sponsor can now be below person, so the climb can reach person.
		if next != person {
			above = append(above, next)
		}
		from, first = next, c.rows[next].sponsorID
	}
}
