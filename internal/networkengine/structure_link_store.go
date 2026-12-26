package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// StructureLinkStore keeps the saved structure that serves each plan structure.
// It offers no delete.
type StructureLinkStore interface {
	// Link stores a plan structure's first link. If the plan structure has an
	// active link with the same saved ID and kind, Link returns it. If the ID or
	// the kind differs, Link returns a *LinkExistsError.
	Link(ctx context.Context, link NewStructureLink) (StructureLink, error)

	// ReplaceLink ends the active link and stores the new one, or does neither. It
	// returns a *LinkChangedError when the active link does not name Expected, and
	// a *LinkNotFoundError when the plan structure has no link. It refuses a
	// replacement that names Expected as its own saved structure.
	ReplaceLink(ctx context.Context, replacement LinkReplacement) (StructureLink, error)

	// ActiveLinks returns the active link of each plan structure that has one.
	ActiveLinks(ctx context.Context, ids []config.PlanStructureID) (map[config.PlanStructureID]StructureLink, error)

	// LinkHistory returns every link a plan structure has had, oldest first. With
	// no links, the list is empty and not nil.
	LinkHistory(ctx context.Context, id config.PlanStructureID) ([]StructureLink, error)
}

// LinkRequest names a plan structure and the saved structure that should serve
// it, and says who asks and why.
type LinkRequest struct {
	PlanID config.PlanStructureID
	// PlanType is the plan structure's type. StructureLinker checks the saved
	// structure against it. It is not stored.
	PlanType string
	SavedID  uuid.UUID
	Actor    Actor
	Reason   string
}

// NewStructureLink is a link to store.
type NewStructureLink struct {
	LinkRequest
	SavedKind SavedKind
}

// LinkReplacement is a link to store in place of the active one. Expected is the
// saved structure the active link has to name.
type LinkReplacement struct {
	NewStructureLink
	Expected uuid.UUID
}

// StructureLink is a stored link. Replaces is nil on a plan structure's first
// link. EndedAt is nil while the link is active.
type StructureLink struct {
	ID        uuid.UUID
	PlanID    config.PlanStructureID
	SavedID   uuid.UUID
	SavedKind SavedKind
	Replaces  *uuid.UUID
	Actor     Actor
	Reason    string
	LinkedAt  time.Time
	EndedAt   *time.Time
}

// LinkExistsError reports a first link refused because the plan structure has
// one with another saved ID or kind.
type LinkExistsError struct {
	Current StructureLink
}

func (e *LinkExistsError) Error() string {
	return fmt.Sprintf("plan structure %s is already linked to saved structure %s (%s)",
		e.Current.PlanID, e.Current.SavedID, e.Current.SavedKind)
}

// LinkNotFoundError reports a replacement for a plan structure with no link.
type LinkNotFoundError struct {
	PlanID config.PlanStructureID
}

func (e *LinkNotFoundError) Error() string {
	return fmt.Sprintf("plan structure %s has no link to replace", e.PlanID)
}

// LinkChangedError reports a replacement whose expected saved structure is not
// the one the active link names.
type LinkChangedError struct {
	Expected uuid.UUID
	Current  StructureLink
}

func (e *LinkChangedError) Error() string {
	return fmt.Sprintf("plan structure %s is linked to saved structure %s (%s), and the replacement expected %s",
		e.Current.PlanID, e.Current.SavedID, e.Current.SavedKind, e.Expected)
}

// prepareLink checks a new link and returns it as it will be stored, with its
// actor encoded as metadata. It leaves the ID and the times unset.
func prepareLink(l NewStructureLink) (StructureLink, json.RawMessage, error) {
	if _, err := planStructureUUID(l.PlanID); err != nil {
		return StructureLink{}, nil, err
	}
	if l.SavedID == uuid.Nil {
		return StructureLink{}, nil, errors.New("the saved structure ID is all zeros")
	}
	if !l.SavedKind.known() {
		return StructureLink{}, nil, fmt.Errorf("unknown saved kind %q", l.SavedKind)
	}
	reason := strings.TrimSpace(l.Reason)
	if reason == "" {
		return StructureLink{}, nil, errors.New("the reason is empty after trimming whitespace")
	}
	if problem := platform.TextProblem(reason); problem != "" {
		return StructureLink{}, nil, fmt.Errorf("the reason %q %s", reason, problem)
	}
	metadata, err := encodeMetadata(l.Actor, "")
	if err != nil {
		return StructureLink{}, nil, err
	}
	actor, err := decodeActor(metadata)
	if err != nil {
		return StructureLink{}, nil, err
	}
	return StructureLink{PlanID: l.PlanID, SavedID: l.SavedID, SavedKind: l.SavedKind, Actor: actor, Reason: reason}, metadata, nil
}

// prepareReplacement is prepareLink for a replacement.
func prepareReplacement(r LinkReplacement) (StructureLink, json.RawMessage, error) {
	link, metadata, err := prepareLink(r.NewStructureLink)
	if err != nil {
		return StructureLink{}, nil, err
	}
	if r.Expected == uuid.Nil {
		return StructureLink{}, nil, errors.New("the expected saved structure ID is all zeros")
	}
	if r.Expected == r.SavedID {
		return StructureLink{}, nil, fmt.Errorf("the replacement and the link it expects both name saved structure %s", r.SavedID)
	}
	return link, metadata, nil
}

// planStructureUUID returns id as a UUID. It refuses an ID that is all zeros or
// not in lowercase hyphenated form.
func planStructureUUID(id config.PlanStructureID) (uuid.UUID, error) {
	parsed, err := uuid.Parse(string(id))
	if err != nil || parsed.String() != string(id) {
		return uuid.Nil, fmt.Errorf("plan structure ID %q is not a lowercase hyphenated UUID", id)
	}
	if parsed == uuid.Nil {
		return uuid.Nil, errors.New("the plan structure ID is all zeros")
	}
	return parsed, nil
}

// planStructureUUIDs is planStructureUUID for a list. With no error,
// the list is never nil.
func planStructureUUIDs(ids []config.PlanStructureID) ([]uuid.UUID, error) {
	parsed := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		u, err := planStructureUUID(id)
		if err != nil {
			return nil, err
		}
		parsed = append(parsed, u)
	}
	return parsed, nil
}

// existingLink answers a first link for a plan structure that current serves.
func existingLink(current, asked StructureLink) (StructureLink, error) {
	if current.SavedID != asked.SavedID || current.SavedKind != asked.SavedKind {
		return StructureLink{}, &LinkExistsError{Current: current}
	}
	return current, nil
}

// decodeActor returns the actor that metadata holds.
func decodeActor(metadata json.RawMessage) (Actor, error) {
	var m treeEventMetadata
	if err := json.Unmarshal(metadata, &m); err != nil {
		return Actor{}, fmt.Errorf("unmarshal the metadata: %w", err)
	}
	return m.actor(), nil
}
