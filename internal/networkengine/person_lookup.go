package networkengine

import (
	"context"
	"fmt"
	"time"

	"github.com/mlmforge/mlmforge/internal/platform"
)

// TreeVersions pairs the version a structure's stored rows reflect with the
// version its event stream ends at.
type TreeVersions struct {
	Stored int64 // 0 when the store records no version
	Last   int64 // 0 when the stream holds no events
	noun   structureNoun
}

// Behind reports whether the stream ends past the stored version.
func (v TreeVersions) Behind() bool { return v.Last > v.Stored }

// Note says how the two versions differ. It is empty when they are equal.
func (v TreeVersions) Note() string {
	switch {
	case v.Last == v.Stored:
		return ""
	case v.Stored == 0:
		return fmt.Sprintf("the stored %s may be behind: it records no version, and its saved events end at version %d", v.noun, v.Last)
	case v.Behind():
		return fmt.Sprintf("the stored %s is behind: it is at version %d, and its saved events end at version %d", v.noun, v.Stored, v.Last)
	default:
		return fmt.Sprintf("the stored %s is at version %d, and its saved events end at version %d", v.noun, v.Stored, v.Last)
	}
}

// PersonPlace is where one person sits in one tree.
type PersonPlace struct {
	TreeID   string
	UserID   string
	Versions TreeVersions
	Placed   *TreePlace // nil when the person has no place in the tree
	Waiting  *TankWait  // nil when the person is not in the holding tank
}

// TreePlace is a person's place in the tree and the people directly below it.
type TreePlace struct {
	ParentID   *string // nil when the row records none
	Slot       *int    // nil when the row records none
	SponsorID  *string // nil when the row records none
	EnrolledAt time.Time
	Below      []PersonBelow
}

// PersonBelow is one person directly below another.
type PersonBelow struct {
	UserID string
	Slot   *int // nil when the row records none
}

// TreeNotFoundError reports a tree with no saved events and no stored version.
type TreeNotFoundError struct {
	TreeID string
}

func (e *TreeNotFoundError) Error() string {
	return fmt.Sprintf("tree %s does not exist: it has no saved events and no stored version", e.TreeID)
}

// PersonNotInTreeError reports a person with no place in a tree and no
// active holding-tank entry.
type PersonNotInTreeError struct {
	TreeID   string
	UserID   string
	Versions TreeVersions
}

func (e *PersonNotInTreeError) Error() string {
	msg := fmt.Sprintf("person %s is not in tree %s: no place and no active holding-tank entry at tree version %d",
		e.UserID, e.TreeID, e.Versions.Stored)
	if note := e.Versions.Note(); note != "" {
		msg += "; " + note
	}
	return msg
}

type lastEventReader interface {
	ReadLastEvent(ctx context.Context, stream string) (*platform.Event, error)
}

type personReader interface {
	ReadPerson(ctx context.Context, treeID, userID string) (PersonRows, error)
}

// LookUpPerson returns one person's place in one tree.
func LookUpPerson(ctx context.Context, events lastEventReader, store personReader, treeID, userID string) (PersonPlace, error) {
	treeUUID, err := parseRequestID("tree_id", treeID)
	if err != nil {
		return PersonPlace{}, err
	}
	userUUID, err := parseRequestID("user_id", userID)
	if err != nil {
		return PersonPlace{}, err
	}
	tree, user := treeUUID.String(), userUUID.String()

	// The stored rows come first. In the other order, an event saved between
	// the two reads and not yet stored would go unseen.
	rows, err := store.ReadPerson(ctx, tree, user)
	if err != nil {
		return PersonPlace{}, fmt.Errorf("read person %s in tree %s: %w", user, tree, err)
	}
	last, err := events.ReadLastEvent(ctx, TreeStreamName(tree))
	if err != nil {
		return PersonPlace{}, fmt.Errorf("read the last saved event of tree %s: %w", tree, err)
	}
	versions := TreeVersions{Stored: rows.Version}
	if last != nil {
		versions.Last = last.Version
	}

	if versions == (TreeVersions{}) {
		return PersonPlace{}, &TreeNotFoundError{TreeID: tree}
	}
	if rows.Node == nil && rows.Tank == nil {
		return PersonPlace{}, &PersonNotInTreeError{TreeID: tree, UserID: user, Versions: versions}
	}
	return PersonPlace{TreeID: tree, UserID: user, Versions: versions, Placed: treePlace(rows), Waiting: rows.Tank}, nil
}

// treePlace returns the place the person's active row records, or nil without one.
func treePlace(rows PersonRows) *TreePlace {
	if rows.Node == nil {
		return nil
	}
	p := &TreePlace{
		ParentID:   rows.Node.ParentID,
		Slot:       rows.Node.Position,
		SponsorID:  rows.Node.SponsorID,
		EnrolledAt: rows.Node.EnrolledAt.UTC(),
	}
	for _, child := range rows.Children {
		p.Below = append(p.Below, PersonBelow{UserID: child.UserID, Slot: child.Position})
	}
	return p
}
