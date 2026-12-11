package networkengine

import (
	"context"
	"errors"
)

// changeApplier is the engine call the seed helpers make.
type changeApplier interface {
	ApplyChange(ctx context.Context, structure string, steps []ChangeStep, eventID string) (ApplyChangeResult, error)
}

const seedEvent = "seed"

// seedRoot places a tree's root.
func seedRoot(ctx context.Context, e changeApplier, structure, userID string, enrolledAt int64) error {
	_, err := e.ApplyChange(ctx, structure, NewChangeSet().Root(userID, enrolledAt).Steps(), seedEvent)
	return err
}

// seedNode places a user with no position.
func seedNode(ctx context.Context, e changeApplier, structure, userID, parentID, sponsorID string, enrolledAt int64) error {
	_, err := e.ApplyChange(ctx, structure, NewChangeSet().Place(userID, parentID, nil, sponsorID, enrolledAt).Steps(), seedEvent)
	return err
}

// seedNodeAt places a user in a slot.
func seedNodeAt(ctx context.Context, e changeApplier, structure, userID, parentID, sponsorID string, position int,
	enrolledAt int64) error {
	_, err := e.ApplyChange(ctx, structure, NewChangeSet().Place(userID, parentID, &position, sponsorID, enrolledAt).Steps(), seedEvent)
	return err
}

// seedDetach gives the recruits to heir, then removes a leaf.
func seedDetach(ctx context.Context, e changeApplier, structure, userID, heir string, recruits ...string) error {
	set := NewChangeSet()
	for _, recruit := range recruits {
		set = set.SetSponsor(recruit, heir)
	}
	_, err := e.ApplyChange(ctx, structure, set.DetachLeaf(userID).Steps(), seedEvent)
	return err
}

// engineCodeOf renders an error as the engine code it carries.
func engineCodeOf(err error) string {
	if err == nil {
		return ""
	}
	var e *EngineError
	if errors.As(err, &e) {
		return e.Code
	}
	return "not an engine error: " + err.Error()
}

// engineErrorOf renders an error as the engine code and message it carries.
func engineErrorOf(err error) string {
	var e *EngineError
	if errors.As(err, &e) {
		return e.Code + ": " + e.Message
	}
	return engineCodeOf(err)
}
